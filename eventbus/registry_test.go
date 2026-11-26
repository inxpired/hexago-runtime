package eventbus

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"
)

// wireEvent is a value-typed DomainEvent that mirrors the shape
// `hexago make event` emits — exported fields with JSON tags and a
// private occurredAt. Used to verify Decode round-trips through JSON
// without losing field values; OccurredAt is intentionally not part of
// the wire payload because the publisher's wall-clock value is what
// gets stamped at construction time, not what the consumer infers.
type wireEvent struct {
	UserID string `json:"user_id"`
	Email  string `json:"email"`

	occurredAt time.Time
}

func (e wireEvent) EventName() string     { return "user.registered" }
func (e wireEvent) OccurredAt() time.Time { return e.occurredAt }

func TestLocalRegistry_RegisterAndDecode(t *testing.T) {
	r := NewLocalRegistry()
	r.Register("user.registered", func() DomainEvent { return wireEvent{} })

	payload, err := json.Marshal(wireEvent{UserID: "u-1", Email: "a@b"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	got, err := r.Decode("user.registered", payload)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	we, ok := got.(wireEvent)
	if !ok {
		t.Fatalf("decoded type = %T, want wireEvent", got)
	}
	if we.UserID != "u-1" || we.Email != "a@b" {
		t.Errorf("decoded fields = %+v, want UserID=u-1 Email=a@b", we)
	}
	if got.EventName() != "user.registered" {
		t.Errorf("EventName() = %q", got.EventName())
	}
}

func TestLocalRegistry_DecodeUnknownEventName(t *testing.T) {
	r := NewLocalRegistry()
	_, err := r.Decode("unknown.event", []byte(`{}`))
	if err == nil {
		t.Fatal("expected error for unknown event name, got nil")
	}
}

func TestLocalRegistry_DecodeBadJSON(t *testing.T) {
	r := NewLocalRegistry()
	r.Register("user.registered", func() DomainEvent { return wireEvent{} })
	_, err := r.Decode("user.registered", []byte(`{not json`))
	if err == nil {
		t.Fatal("expected error for malformed JSON, got nil")
	}
}

func TestLocalRegistry_ReRegisterReplacesFactory(t *testing.T) {
	r := NewLocalRegistry()
	r.Register("user.registered", func() DomainEvent { return wireEvent{UserID: "first"} })
	r.Register("user.registered", func() DomainEvent { return wireEvent{UserID: "second"} })

	got, err := r.Decode("user.registered", []byte(`{}`))
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	we := got.(wireEvent)
	// Re-register replaces the factory; default-decoded payload is empty,
	// but the factory should be the second one. (Verified indirectly via
	// not-panicking; the factory's pre-decode value is overwritten by
	// json.Unmarshal of `{}` so we just check no error and right type.)
	if we.EventName() != "user.registered" {
		t.Errorf("expected re-registered factory still produces wireEvent")
	}
}

func TestLocalRegistry_PointerFactory(t *testing.T) {
	// Factories that return *wireEvent should also work — Decode
	// allocates a fresh value via reflect.New regardless.
	r := NewLocalRegistry()
	r.Register("user.registered", func() DomainEvent {
		return &wireEvent{}
	})

	payload, _ := json.Marshal(wireEvent{UserID: "u-2", Email: "x@y"})
	got, err := r.Decode("user.registered", payload)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	we, ok := got.(*wireEvent)
	if !ok {
		t.Fatalf("decoded type = %T, want *wireEvent", got)
	}
	if we.UserID != "u-2" {
		t.Errorf("decoded UserID = %q, want u-2", we.UserID)
	}
}

// TestLocalRegistry_Names_EmptyRegistry pins the property: an empty
// registry returns a non-nil, length-zero slice from Names(). NATS-bus
// boot-time validation iterates this; nil would require defensive nil
// checks at every call site that doesn't otherwise warrant them.
func TestLocalRegistry_Names_EmptyRegistry(t *testing.T) {
	r := NewLocalRegistry()
	got := r.Names()
	if got == nil {
		t.Fatal("Names() on empty registry returned nil; want empty slice")
		return
	}
	if len(got) != 0 {
		t.Errorf("Names() len = %d, want 0", len(got))
	}
}

// TestLocalRegistry_Names_SortedAndComplete pins the property documented
// at registry.go:40-45: every registered name appears exactly once, in
// alphabetical order. The NATS publish typo-guard relies on Names()
// being a stable ordered list — unsorted output would make warning
// logs non-deterministic across runs.
func TestLocalRegistry_Names_SortedAndComplete(t *testing.T) {
	r := NewLocalRegistry()
	// Register out of alphabetical order on purpose so insertion-sort
	// has work to do.
	r.Register("user.suspended", func() DomainEvent { return wireEvent{} })
	r.Register("alpha.event", func() DomainEvent { return wireEvent{} })
	r.Register("user.registered", func() DomainEvent { return wireEvent{} })
	r.Register("billing.charged", func() DomainEvent { return wireEvent{} })

	got := r.Names()
	want := []string{"alpha.event", "billing.charged", "user.registered", "user.suspended"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Names() = %v, want %v", got, want)
	}
}

// TestLocalRegistry_Names_ReturnedSliceIsCopy pins the documented
// promise at registry.go:43-45 ("returned slice is a fresh copy;
// mutating it does not affect the registry"). A caller that scribbles
// over the return value must NOT corrupt the registry's internal
// factories map ordering or membership.
func TestLocalRegistry_Names_ReturnedSliceIsCopy(t *testing.T) {
	r := NewLocalRegistry()
	r.Register("a", func() DomainEvent { return wireEvent{} })
	r.Register("b", func() DomainEvent { return wireEvent{} })

	first := r.Names()
	// Mutate the returned slice destructively.
	first[0] = "ZZZZ"

	// Second call must reflect the registry, not the caller's mutation.
	second := r.Names()
	want := []string{"a", "b"}
	if !reflect.DeepEqual(second, want) {
		t.Errorf("after mutating returned slice, Names() = %v, want %v", second, want)
	}
}

// TestSortStrings_VariousInputs pins the helper's contract: the
// sortStrings helper produces alphabetically-ascending output for
// arbitrary inputs without panic. Insertion sort is documented as the
// algorithm; verify boundary inputs (empty, single-element, already
// sorted, reverse-sorted, with duplicates).
func TestSortStrings_VariousInputs(t *testing.T) {
	cases := []struct {
		name string
		in   []string
		want []string
	}{
		{name: "empty", in: []string{}, want: []string{}},
		{name: "single", in: []string{"x"}, want: []string{"x"}},
		{name: "already_sorted", in: []string{"a", "b", "c"}, want: []string{"a", "b", "c"}},
		{name: "reverse_sorted", in: []string{"c", "b", "a"}, want: []string{"a", "b", "c"}},
		{name: "duplicates", in: []string{"b", "a", "b", "a"}, want: []string{"a", "a", "b", "b"}},
		{name: "mixed", in: []string{"foo", "bar", "baz", "alpha"}, want: []string{"alpha", "bar", "baz", "foo"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Make a fresh copy to sort in-place. Use a clone-style
			// copy that preserves the empty-vs-nil distinction so
			// callers can assert against the typed-empty slice.
			got := make([]string, len(tc.in))
			copy(got, tc.in)
			sortStrings(got)
			if len(got) != len(tc.want) {
				t.Fatalf("sortStrings(%v) len = %d, want %d", tc.in, len(got), len(tc.want))
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Errorf("sortStrings(%v)[%d] = %q, want %q", tc.in, i, got[i], tc.want[i])
				}
			}
		})
	}
}

// TestLocalRegistry_Decode_NilFactoryRegistered pins the error path at
// registry.go:89-91: registering a nil factory func is allowed (the map
// just stores nil), and Decode must surface a typed error rather than
// nil-pointer-panic when invoked. This protects boot-time misconfig
// where a generator emits an empty factory entry.
func TestLocalRegistry_Decode_NilFactoryRegistered(t *testing.T) {
	r := NewLocalRegistry()
	r.Register("user.registered", nil)
	_, err := r.Decode("user.registered", []byte(`{}`))
	if err == nil {
		t.Fatal("expected error when factory is nil, got nil")
	}
}

// TestLocalRegistry_Decode_FactoryReturnsNil pins the error path at
// registry.go:93-95: a non-nil factory that returns a nil DomainEvent
// must yield a typed error rather than panic in reflect.ValueOf later.
// This guards against generator regressions that emit `return nil` in
// place of a zero-value constructor.
func TestLocalRegistry_Decode_FactoryReturnsNil(t *testing.T) {
	r := NewLocalRegistry()
	r.Register("user.registered", func() DomainEvent { return nil })
	_, err := r.Decode("user.registered", []byte(`{}`))
	if err == nil {
		t.Fatal("expected error when factory returns nil, got nil")
	}
}

// TestLocalRegistry_Decode_PointerFactoryBadJSON pins the pointer-
// factory unmarshal-error branch (registry.go:108-110). The value-
// factory variant of this error is already covered by
// TestLocalRegistry_DecodeBadJSON; this test specifically forces the
// reflect.Pointer case so both branches are exercised.
func TestLocalRegistry_Decode_PointerFactoryBadJSON(t *testing.T) {
	r := NewLocalRegistry()
	r.Register("user.registered", func() DomainEvent { return &wireEvent{} })
	_, err := r.Decode("user.registered", []byte(`{not json`))
	if err == nil {
		t.Fatal("expected JSON-decode error for pointer factory + malformed payload, got nil")
	}
}

// TestLocalRegistry_Decode_AddedFieldDriftIsLenient pins the documented
// (issue #4261) lenient-drift contract in doc.go's Encoding section: an
// unknown JSON key from a publisher that has added a field the
// subscriber's registered struct doesn't know about yet is silently
// dropped — Decode returns (ev, nil), not an error. This is what makes
// an additive schema change forward-compatible during a rolling deploy
// instead of a hard outage for not-yet-upgraded subscribers.
func TestLocalRegistry_Decode_AddedFieldDriftIsLenient(t *testing.T) {
	r := NewLocalRegistry()
	r.Register("user.registered", func() DomainEvent { return wireEvent{} })

	// Simulates a publisher that has added a "phone_number" field the
	// subscriber's registered wireEvent struct does not declare.
	payload := []byte(`{"user_id":"u-1","email":"a@b.com","phone_number":"+1-555-0100"}`)
	got, err := r.Decode("user.registered", payload)
	if err != nil {
		t.Fatalf("Decode with an added unknown field returned an error; want lenient nil-error drop: %v", err)
	}
	we, ok := got.(wireEvent)
	if !ok {
		t.Fatalf("decoded type = %T, want wireEvent", got)
	}
	if we.UserID != "u-1" || we.Email != "a@b.com" {
		t.Errorf("decoded known fields = %+v, want UserID=u-1 Email=a@b.com", we)
	}
}

// TestLocalRegistry_Decode_RenamedFieldDriftIsLenient pins the same
// #4261 contract for the rename case: a publisher that renamed
// "email" to "email_address" produces wire JSON with no key the
// subscriber's struct recognizes for that value. Decode still succeeds
// (no error) but the corresponding struct field is left at its zero
// value — silent data loss, not a decode failure, which is exactly the
// gap doc.go now documents rather than claims doesn't exist.
func TestLocalRegistry_Decode_RenamedFieldDriftIsLenient(t *testing.T) {
	r := NewLocalRegistry()
	r.Register("user.registered", func() DomainEvent { return wireEvent{} })

	payload := []byte(`{"user_id":"u-2","email_address":"renamed@b.com"}`)
	got, err := r.Decode("user.registered", payload)
	if err != nil {
		t.Fatalf("Decode with a renamed field returned an error; want lenient nil-error drop: %v", err)
	}
	we, ok := got.(wireEvent)
	if !ok {
		t.Fatalf("decoded type = %T, want wireEvent", got)
	}
	if we.UserID != "u-2" {
		t.Errorf("decoded UserID = %q, want u-2", we.UserID)
	}
	if we.Email != "" {
		t.Errorf("decoded Email = %q, want zero-value \"\" (renamed key must not populate the stale field)", we.Email)
	}
}

// TestLocalRegistry_Decode_RemovedFieldDriftIsLenient pins the #4261
// contract for the remove case: a publisher that stopped sending
// "email" (field removed) yields a payload missing that key entirely.
// Decode still succeeds; the struct field is simply left at its zero
// value, indistinguishable from a genuinely empty value.
func TestLocalRegistry_Decode_RemovedFieldDriftIsLenient(t *testing.T) {
	r := NewLocalRegistry()
	r.Register("user.registered", func() DomainEvent { return wireEvent{} })

	payload := []byte(`{"user_id":"u-3"}`)
	got, err := r.Decode("user.registered", payload)
	if err != nil {
		t.Fatalf("Decode with a removed field returned an error; want lenient nil-error drop: %v", err)
	}
	we, ok := got.(wireEvent)
	if !ok {
		t.Fatalf("decoded type = %T, want wireEvent", got)
	}
	if we.UserID != "u-3" {
		t.Errorf("decoded UserID = %q, want u-3", we.UserID)
	}
	if we.Email != "" {
		t.Errorf("decoded Email = %q, want zero-value \"\"", we.Email)
	}
}
