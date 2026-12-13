package idempotency

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/eventbus"
)

// eventbus_test.go — ConsumerWrapNamed: two handlers on one
// event that share a store and a key function must each run once per
// event. Plain ConsumerWrap keys carry no handler identity, so the first
// sibling to run suppresses the second; the named wrap namespaces each
// sibling's key while ConsumerWrap's own keys stay byte-identical.

// siblingCounts subscribes two handlers ("read-model", "welcome-email")
// to user.registered on a LocalBus through wrap, publishes the same
// event twice, and returns how often each inner handler ran.
func siblingCounts(t *testing.T, wrap func(name string, h eventbus.Handler) eventbus.Handler) map[string]int {
	t.Helper()
	bus := eventbus.New(nil)
	counts := map[string]int{}
	for _, name := range []string{"read-model", "welcome-email"} {
		bus.Subscribe("user.registered", wrap(name, func(context.Context, eventbus.DomainEvent) error {
			counts[name]++
			return nil
		}))
	}
	for i := range 2 {
		if err := bus.Publish(context.Background(), fakeEvent{UserID: "u1"}); err != nil {
			t.Fatalf("publish %d: %v", i, err)
		}
	}
	return counts
}

// TestConsumerWrapNamed_TwoHandlersSameEventBothRunOnce is the
// regression: both sibling handlers run on the first delivery, and the
// duplicate runs neither. It covers the two-phase path (MemoryStore) and
// the legacy mark-before-run path (a Fencer-only store).
func TestConsumerWrapNamed_TwoHandlersSameEventBothRunOnce(t *testing.T) {
	stores := map[string]func() Store{
		"two-phase MemoryStore": func() Store { return NewMemoryStore() },
		"legacy fenced store":   func() Store { return legacyFencedStore{inner: NewMemoryStore()} },
	}
	for label, mk := range stores {
		t.Run(label, func(t *testing.T) {
			store := mk()
			counts := siblingCounts(t, func(name string, h eventbus.Handler) eventbus.Handler {
				return ConsumerWrapNamed(name, store, userKeyFn(), time.Hour, h)
			})
			for _, name := range []string{"read-model", "welcome-email"} {
				if counts[name] != 1 {
					t.Errorf("%s ran %d times over a first delivery + a duplicate; want exactly 1 (counts=%v)", name, counts[name], counts)
				}
			}
		})
	}
}

// TestConsumerWrap_SharedKeySuppressesSecondHandler pins the documented
// single-handler limitation of plain ConsumerWrap (the shared-key failure
// mode): two siblings sharing a store and key function share ONE
// recording, so the second never runs. ConsumerWrapNamed is the fix; this
// test keeps the godoc's warning honest.
func TestConsumerWrap_SharedKeySuppressesSecondHandler(t *testing.T) {
	store := NewMemoryStore()
	counts := siblingCounts(t, func(_ string, h eventbus.Handler) eventbus.Handler {
		return ConsumerWrap(store, userKeyFn(), time.Hour, h)
	})
	if counts["read-model"] != 1 || counts["welcome-email"] != 0 {
		t.Fatalf("counts = %v; want read-model=1, welcome-email=0 (plain ConsumerWrap siblings share one key)", counts)
	}
}

// keyRecordingStore records every key the wraps present to the store,
// on both the two-phase path (Begin) and the legacy path (MarkFenced).
type keyRecordingStore struct {
	*MemoryStore
	mu   sync.Mutex
	keys []string
}

func (s *keyRecordingStore) record(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keys = append(s.keys, key)
}

func (s *keyRecordingStore) Begin(ctx context.Context, key string, lease time.Duration) (BeginResult, error) {
	s.record(key)
	return s.MemoryStore.Begin(ctx, key, lease)
}

func (s *keyRecordingStore) MarkFenced(ctx context.Context, key string, ttl time.Duration) (bool, string, error) {
	s.record(key)
	return s.MemoryStore.MarkFenced(ctx, key, ttl)
}

// legacyKeyRecordingStore hides TwoPhaseStore so the wrap takes the
// legacy MarkFenced path.
type legacyKeyRecordingStore struct{ rec *keyRecordingStore }

func (l legacyKeyRecordingStore) Mark(ctx context.Context, key string, ttl time.Duration) (bool, error) {
	return l.rec.Mark(ctx, key, ttl)
}

func (l legacyKeyRecordingStore) MarkFenced(ctx context.Context, key string, ttl time.Duration) (bool, string, error) {
	return l.rec.MarkFenced(ctx, key, ttl)
}

func (l legacyKeyRecordingStore) UnmarkFenced(ctx context.Context, key, token string) error {
	return l.rec.UnmarkFenced(ctx, key, token)
}

// storeKeysFor runs one delivery of user.registered/u1 through wrap over a
// recording store (two-phase or legacy) and returns the keys the store saw.
func storeKeysFor(t *testing.T, legacy bool, wrap func(Store) eventbus.Handler) []string {
	t.Helper()
	rec := &keyRecordingStore{MemoryStore: NewMemoryStore()}
	var store Store = rec
	if legacy {
		store = legacyKeyRecordingStore{rec: rec}
	}
	if err := wrap(store)(context.Background(), fakeEvent{UserID: "u1"}); err != nil {
		t.Fatalf("delivery: %v", err)
	}
	return rec.keys
}

// TestConsumerWrapNamed_StoreKeyNamespaced pins the named key shape:
// name + NUL + the keyFn result, on both store paths.
func TestConsumerWrapNamed_StoreKeyNamespaced(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		keys := storeKeysFor(t, legacy, func(s Store) eventbus.Handler {
			return ConsumerWrapNamed("read-model", s, userKeyFn(), time.Hour, func(context.Context, eventbus.DomainEvent) error { return nil })
		})
		if want := "read-model\x00user.registered:u1"; len(keys) != 1 || keys[0] != want {
			t.Errorf("legacy=%v: store keys = %q; want [%q]", legacy, keys, want)
		}
	}
}

// TestConsumerWrap_KeyByteIdenticalToLegacy pins that plain ConsumerWrap
// still presents exactly the keyFn result (no prefix, no separator), so
// recordings written before the upgrade keep deduping after it.
func TestConsumerWrap_KeyByteIdenticalToLegacy(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		keys := storeKeysFor(t, legacy, func(s Store) eventbus.Handler {
			return ConsumerWrap(s, userKeyFn(), time.Hour, func(context.Context, eventbus.DomainEvent) error { return nil })
		})
		if want := "user.registered:u1"; len(keys) != 1 || keys[0] != want {
			t.Errorf("legacy=%v: store keys = %q; want [%q]", legacy, keys, want)
		}
	}
}

// TestConsumerWrapNamed_EmptyKeyPassesThrough: an empty keyFn result is
// the per-event opt-out and is never namespaced into a real key.
func TestConsumerWrapNamed_EmptyKeyPassesThrough(t *testing.T) {
	rec := &keyRecordingStore{MemoryStore: NewMemoryStore()}
	calls := 0
	wrapped := ConsumerWrapNamed("read-model", rec, EventNamePlusFn(func(eventbus.DomainEvent) string { return "" }), time.Hour,
		func(context.Context, eventbus.DomainEvent) error { calls++; return nil })
	for range 3 {
		if err := wrapped(context.Background(), fakeEvent{}); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 3 || len(rec.keys) != 0 {
		t.Fatalf("calls=%d store keys=%q; want 3 pass-through calls and no store traffic", calls, rec.keys)
	}
}

// TestConsumerWrapNamed_InvalidArgumentsPanic: an empty or NUL-bearing
// name, a nil store and a nil keyFn are programming errors caught at
// construction, never at the first delivery.
func TestConsumerWrapNamed_InvalidArgumentsPanic(t *testing.T) {
	noop := func(context.Context, eventbus.DomainEvent) error { return nil }
	cases := map[string]func(){
		"empty name": func() { ConsumerWrapNamed("", NewMemoryStore(), userKeyFn(), time.Hour, noop) },
		"NUL name":   func() { ConsumerWrapNamed("read\x00model", NewMemoryStore(), userKeyFn(), time.Hour, noop) },
		"nil store":  func() { ConsumerWrapNamed("read-model", nil, userKeyFn(), time.Hour, noop) },
		"nil keyFn":  func() { ConsumerWrapNamed("read-model", NewMemoryStore(), nil, time.Hour, noop) },
	}
	for label, build := range cases {
		t.Run(label, func(t *testing.T) {
			defer func() {
				r := recover()
				if r == nil {
					t.Fatalf("%s: want a construction-time panic", label)
					return
				}
				if msg, _ := r.(string); !strings.HasPrefix(msg, "idempotency.ConsumerWrapNamed: ") {
					t.Errorf("%s: panic %v; want an idempotency.ConsumerWrapNamed message", label, r)
				}
			}()
			build()
		})
	}
}

// TestConsumerWrapNamed_OptionsApply: the ConsumerOptions reach the named
// wrap too (the in-flight lease is the one handed to Begin).
func TestConsumerWrapNamed_OptionsApply(t *testing.T) {
	clk := newFakeClock()
	store := MemoryStoreWithClock(clk.now)
	release := make(chan struct{})
	started := make(chan struct{})
	wrapped := ConsumerWrapNamed("read-model", store, userKeyFn(), time.Hour, func(context.Context, eventbus.DomainEvent) error {
		close(started)
		<-release
		return nil
	}, WithInFlightLease(7*time.Second))
	done := make(chan error, 1)
	go func() { done <- wrapped(context.Background(), fakeEvent{UserID: "u1"}) }()
	<-started
	res, err := store.Begin(context.Background(), "read-model\x00user.registered:u1", time.Minute)
	close(release)
	if err != nil || res.State != StateInFlight || res.RetryAfter != 7*time.Second {
		t.Fatalf("Begin on the named key during the run = %+v, %v; want in-flight with the 7s WithInFlightLease", res, err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// fakeEvent is a minimal eventbus.DomainEvent for the consumer-wrap
// tests. Carries an entity ID so the dedup helpers have a concrete
// field to extract.
type fakeEvent struct {
	UserID string
	at     time.Time
}

func (e fakeEvent) EventName() string     { return "user.registered" }
func (e fakeEvent) OccurredAt() time.Time { return e.at }

// TestConsumerWrap_FirstDeliveryCallsHandler asserts the happy path:
// a fresh event reaches the inner handler exactly once, and the
// handler's return value flows back unchanged.
func TestConsumerWrap_FirstDeliveryCallsHandler(t *testing.T) {
	store := NewMemoryStore()
	calls := 0
	innerErr := errors.New("inner-handler-fired")
	wrapped := ConsumerWrap(
		store,
		EventNamePlusFn(func(e eventbus.DomainEvent) string {
			return e.(fakeEvent).UserID
		}),
		time.Hour,
		func(ctx context.Context, e eventbus.DomainEvent) error {
			calls++
			return innerErr
		},
	)

	got := wrapped(context.Background(), fakeEvent{UserID: "u1"})
	if !errors.Is(got, innerErr) {
		t.Errorf("first delivery: got err %v, want innerErr (handler return must propagate)", got)
	}
	if calls != 1 {
		t.Errorf("handler calls: got %d, want 1", calls)
	}
}

// TestConsumerWrap_SuccessCachesDuplicate pins the 2xx/success path:
// after a successful (nil-error) handler invocation, the key is
// permanently recorded; same-key re-deliveries within TTL are
// silently skipped (nil returned, handler not called).
func TestConsumerWrap_SuccessCachesDuplicate(t *testing.T) {
	store := NewMemoryStore()
	calls := 0
	wrapped := ConsumerWrap(
		store,
		EventNamePlusFn(func(e eventbus.DomainEvent) string {
			return e.(fakeEvent).UserID
		}),
		time.Hour,
		func(ctx context.Context, e eventbus.DomainEvent) error {
			calls++
			return nil // success
		},
	)

	for i := range 5 {
		if err := wrapped(context.Background(), fakeEvent{UserID: "u1"}); err != nil {
			t.Errorf("delivery %d: unexpected err %v", i, err)
		}
	}
	if calls != 1 {
		t.Errorf("handler calls: got %d, want 1 (5 duplicate deliveries after success)", calls)
	}
	// Key must remain recorded (success = cached).
	if got := store.Len(); got != 1 {
		t.Errorf("store.Len after success: got %d, want 1 (key must stay)", got)
	}
}

// TestConsumerWrap_TransientErrorReleasesKey is the critical regression
// test for the transient-error release on the eventbus path. When the inner handler
// returns a non-nil error, the key MUST be released (un-marked) so
// that IF the same event is re-published (an app-level retry — the
// shipped NATSBus never redelivers on its own), the
// handler will re-execute.
func TestConsumerWrap_TransientErrorReleasesKey(t *testing.T) {
	store := NewMemoryStore()
	calls := 0
	transientErr := errors.New("transient db timeout")
	wrapped := ConsumerWrap(
		store,
		EventNamePlusFn(func(e eventbus.DomainEvent) string {
			return e.(fakeEvent).UserID
		}),
		time.Hour,
		func(ctx context.Context, e eventbus.DomainEvent) error {
			calls++
			if calls == 1 {
				return transientErr // first call: transient failure
			}
			return nil // second call: success
		},
	)

	// First delivery: handler returns transient error.
	err := wrapped(context.Background(), fakeEvent{UserID: "u1"})
	if !errors.Is(err, transientErr) {
		t.Errorf("first delivery: got err %v, want transientErr", err)
	}
	// Key MUST be released -- store should be empty.
	if got := store.Len(); got != 0 {
		t.Errorf("store.Len after transient error: got %d, want 0 (key must be released for retry)", got)
	}

	// Second delivery (simulated app-level re-publish, same key): must reach handler again.
	err = wrapped(context.Background(), fakeEvent{UserID: "u1"})
	if err != nil {
		t.Errorf("retry after transient error: got err %v, want nil (handler must re-execute)", err)
	}
	if calls != 2 {
		t.Errorf("handler calls: got %d, want 2 (initial failure + one retry)", calls)
	}
	// Key must now be recorded (second call succeeded).
	if got := store.Len(); got != 1 {
		t.Errorf("store.Len after successful retry: got %d, want 1 (key must be cached)", got)
	}

	// Third delivery: must be deduped (key is recorded from successful retry).
	err = wrapped(context.Background(), fakeEvent{UserID: "u1"})
	if err != nil {
		t.Errorf("third delivery: got err %v, want nil (dedup path returns nil)", err)
	}
	if calls != 2 {
		t.Errorf("handler calls after dedup: got %d, want 2 (third must be skipped)", calls)
	}
}

// TestConsumerWrap_DuplicateSkips asserts the dedup contract: a
// second delivery of the same key (within TTL) does NOT call the
// inner handler and returns nil.
func TestConsumerWrap_DuplicateSkips(t *testing.T) {
	store := NewMemoryStore()
	calls := 0
	wrapped := ConsumerWrap(
		store,
		EventNamePlusFn(func(e eventbus.DomainEvent) string {
			return e.(fakeEvent).UserID
		}),
		time.Hour,
		func(ctx context.Context, e eventbus.DomainEvent) error {
			calls++
			return nil
		},
	)

	for i := range 5 {
		if err := wrapped(context.Background(), fakeEvent{UserID: "u1"}); err != nil {
			t.Errorf("delivery %d: unexpected err %v", i, err)
		}
	}
	if calls != 1 {
		t.Errorf("handler calls: got %d, want 1 (5 duplicate deliveries)", calls)
	}
}

// TestConsumerWrap_DistinctKeysIndependent asserts that different
// event keys don't dedup against each other.
func TestConsumerWrap_DistinctKeysIndependent(t *testing.T) {
	store := NewMemoryStore()
	calls := 0
	wrapped := ConsumerWrap(
		store,
		EventNamePlusFn(func(e eventbus.DomainEvent) string {
			return e.(fakeEvent).UserID
		}),
		time.Hour,
		func(ctx context.Context, e eventbus.DomainEvent) error {
			calls++
			return nil
		},
	)

	for _, uid := range []string{"u1", "u2", "u3"} {
		if err := wrapped(context.Background(), fakeEvent{UserID: uid}); err != nil {
			t.Errorf("delivery for %s: %v", uid, err)
		}
	}
	if calls != 3 {
		t.Errorf("handler calls: got %d, want 3", calls)
	}
}

// TestConsumerWrap_EmptyKeyPassesThrough asserts the opt-out
// contract: keyFn returning "" routes the event to the handler
// unconditionally.
func TestConsumerWrap_EmptyKeyPassesThrough(t *testing.T) {
	store := NewMemoryStore()
	calls := 0
	wrapped := ConsumerWrap(
		store,
		func(_ context.Context, _ eventbus.DomainEvent) string { return "" },
		time.Hour,
		func(ctx context.Context, e eventbus.DomainEvent) error {
			calls++
			return nil
		},
	)

	for range 3 {
		_ = wrapped(context.Background(), fakeEvent{UserID: "u1"})
	}
	if calls != 3 {
		t.Errorf("handler calls: got %d, want 3 (empty-key path should skip dedup)", calls)
	}
	if got := store.Len(); got != 0 {
		t.Errorf("store should not record empty-key events; Len=%d", got)
	}
}

// TestConsumerWrap_StoreErrorReturnsErrSkipsHandler asserts the
// fail-closed contract: a Store.Mark failure causes the wrap to
// return the error WITHOUT calling the inner handler. Phantom
// "yes-I-processed-this" recordings are far less recoverable than
// a duplicate dispatch, so failing closed is the safer side.
func TestConsumerWrap_StoreErrorReturnsErrSkipsHandler(t *testing.T) {
	wrapped := ConsumerWrap(
		errStore{},
		EventNamePlusFn(func(e eventbus.DomainEvent) string {
			return e.(fakeEvent).UserID
		}),
		time.Hour,
		func(ctx context.Context, e eventbus.DomainEvent) error {
			t.Errorf("inner handler should NOT be called on store error")
			return nil
		},
	)
	err := wrapped(context.Background(), fakeEvent{UserID: "u1"})
	if err == nil {
		t.Errorf("expected error from failing store; got nil")
	}
}

// TestConsumerWrap_RefreshAfterTTL pins the recovery path: after
// the TTL window expires, a duplicate-key event reaches the handler
// again. Use case: a periodic event that legitimately recurs after
// a known cooldown.
func TestConsumerWrap_RefreshAfterTTL(t *testing.T) {
	now := time.Unix(0, 0)
	store := MemoryStoreWithClock(func() time.Time { return now })

	calls := 0
	wrapped := ConsumerWrap(
		store,
		EventNamePlusFn(func(e eventbus.DomainEvent) string {
			return e.(fakeEvent).UserID
		}),
		100*time.Millisecond,
		func(ctx context.Context, e eventbus.DomainEvent) error {
			calls++
			return nil
		},
	)

	if err := wrapped(context.Background(), fakeEvent{UserID: "u1"}); err != nil {
		t.Fatalf("first: %v", err)
	}
	if err := wrapped(context.Background(), fakeEvent{UserID: "u1"}); err != nil {
		t.Fatalf("dup: %v", err)
	}
	now = now.Add(101 * time.Millisecond)
	if err := wrapped(context.Background(), fakeEvent{UserID: "u1"}); err != nil {
		t.Fatalf("post-TTL: %v", err)
	}
	if calls != 2 {
		t.Errorf("handler calls: got %d, want 2 (first + post-TTL)", calls)
	}
}

// TestEventNamePlusFn_BuildsExpectedKey pins the helper's output
// format: "<EventName>:<field>". A future refactor that changes
// the separator silently could break operator's pre-recorded
// idempotency state in production; pinning the format here makes
// the regression visible.
func TestEventNamePlusFn_BuildsExpectedKey(t *testing.T) {
	fn := EventNamePlusFn(func(e eventbus.DomainEvent) string {
		return e.(fakeEvent).UserID
	})
	got := fn(context.Background(), fakeEvent{UserID: "u1"})
	if got != "user.registered:u1" {
		t.Errorf("EventNamePlusFn key: got %q, want %q", got, "user.registered:u1")
	}
}

// TestEventNamePlusFn_EmptyFieldReturnsEmpty pins the
// empty-field passthrough: when the field extractor returns "",
// the helper returns "" too -- which ConsumerWrap interprets as
// opt-out. Protects against silently dedup'ing on the EventName
// alone, which would collapse all events of a given type into
// one-and-only-one delivery (catastrophic).
func TestEventNamePlusFn_EmptyFieldReturnsEmpty(t *testing.T) {
	fn := EventNamePlusFn(func(e eventbus.DomainEvent) string {
		return ""
	})
	got := fn(context.Background(), fakeEvent{UserID: "u1"})
	if got != "" {
		t.Errorf("EventNamePlusFn with empty field: got %q, want \"\"", got)
	}
}

// =============================================================================
// ConsumerWrap leaks dedup key on handler PANIC
// =============================================================================

// TestConsumerWrap_PanicReleasesKey is the RED-before-GREEN test for the
// panic-release fix. Before the fix, a handler PANIC in ConsumerWrap left the key marked
// for the full TTL; a same-key re-publish was silently skipped (deduped as
// already-processed). The fix wraps the handler invocation with a
// defer+recover+re-panic, mirroring the gRPC (grpc.go) and HTTP (http.go) fixes.
//
// Design property: when a ConsumerWrap handler panics, the idempotency key
// MUST be released so that IF the event is re-published, the handler will
// re-execute. The wrap MUST re-panic so the bus's own goroutine boundary or
// recovery layer surfaces the panic as a fatal delivery failure, not absorbs
// it silently.
//
// RED before fix: store.Len() == 1 after the panic (key burned); a same-key
// re-publish is silently skipped rather than reaching the handler again.
// GREEN after fix: store.Len() == 0 after the panic (key released).
func TestConsumerWrap_PanicReleasesKey(t *testing.T) {
	store := NewMemoryStore()

	calls := 0
	wrapped := ConsumerWrap(
		store,
		EventNamePlusFn(func(e eventbus.DomainEvent) string {
			return e.(fakeEvent).UserID
		}),
		time.Hour,
		func(_ context.Context, _ eventbus.DomainEvent) error {
			calls++
			panic("handler panicked")
		},
	)

	// Deliver the event; catch the re-panic.
	func() {
		defer func() { recover() }()
		_ = wrapped(context.Background(), fakeEvent{UserID: "u1"})
	}()

	// Key MUST be released — store should be empty after the panic.
	if got := store.Len(); got != 0 {
		t.Errorf("store.Len after handler panic: got %d, want 0 (key must be released for retry, #2869)", got)
	}
	if calls != 1 {
		t.Errorf("handler calls before panic: got %d, want 1", calls)
	}

	// A same-key re-publish must reach the handler again (not silently skipped).
	calls = 0
	normalWrapped := ConsumerWrap(
		store,
		EventNamePlusFn(func(e eventbus.DomainEvent) string {
			return e.(fakeEvent).UserID
		}),
		time.Hour,
		func(_ context.Context, _ eventbus.DomainEvent) error {
			calls++
			return nil
		},
	)
	if err := normalWrapped(context.Background(), fakeEvent{UserID: "u1"}); err != nil {
		t.Errorf("retry after panic: got error %v; want nil (key must be released)", err)
	}
	if calls != 1 {
		t.Errorf("retry after panic: handler calls=%d, want 1 (must not be deduplicated)", calls)
	}
}

// =============================================================================
// ConsumerWrap nil-Store / nil-keyFn must panic at construction time
// =============================================================================

// TestConsumerWrap_NilStorePanics pins the fail-fast contract:
// passing a nil Store to ConsumerWrap must panic immediately at call time, not
// defer a nil-dereference panic to the first delivered event. The pattern is
// consistent with uploads.NewHandler which also fails fast on nil Storage.
func TestConsumerWrap_NilStorePanics(t *testing.T) {
	didPanic := false
	func() {
		defer func() {
			if r := recover(); r != nil {
				didPanic = true
			}
		}()
		_ = ConsumerWrap(
			nil, // nil store — must panic here
			EventNamePlusFn(func(e eventbus.DomainEvent) string { return "k" }),
			time.Hour,
			func(_ context.Context, _ eventbus.DomainEvent) error { return nil },
		)
	}()
	if !didPanic {
		t.Errorf("ConsumerWrap(nil store, ...) should panic at construction time, not at first delivery (#2825)")
	}
}

// TestConsumerWrap_NilKeyFnPanics pins the fail-fast contract:
// passing a nil EventKeyFn to ConsumerWrap must panic immediately at call time,
// not defer a nil-function-call panic to the first delivered event.
func TestConsumerWrap_NilKeyFnPanics(t *testing.T) {
	didPanic := false
	func() {
		defer func() {
			if r := recover(); r != nil {
				didPanic = true
			}
		}()
		_ = ConsumerWrap(
			NewMemoryStore(),
			nil, // nil keyFn — must panic here
			time.Hour,
			func(_ context.Context, _ eventbus.DomainEvent) error { return nil },
		)
	}()
	if !didPanic {
		t.Errorf("ConsumerWrap(..., nil keyFn, ...) should panic at construction time, not at first delivery (#2825)")
	}
}

// eventbus_test.go — ConsumerWrap over a TwoPhaseStore:
// an in-flight duplicate is deferred with eventbus.RetryLater instead of
// being reported done, a crashed holder's lease expires and the handler
// then runs, and stores without the contract keep the old
// behaviour.

func userKeyFn() EventKeyFn {
	return EventNamePlusFn(func(e eventbus.DomainEvent) string { return e.(fakeEvent).UserID })
}

// TestConsumerWrap_TwoPhase_InFlightDuplicateReturnsRetryLater: a
// duplicate that arrives while the first delivery is still running must
// NOT be reported as processed (nil → JetStream Ack → the event is gone
// if the first attempt then fails or its pod dies).
func TestConsumerWrap_TwoPhase_InFlightDuplicateReturnsRetryLater(t *testing.T) {
	clk := newFakeClock()
	var mu sync.Mutex
	store := MemoryStoreWithClock(func() time.Time { mu.Lock(); defer mu.Unlock(); return clk.now() })

	var inner atomic.Int32
	release := make(chan struct{})
	started := make(chan struct{})
	wrapped := ConsumerWrap(store, userKeyFn(), time.Hour, func(context.Context, eventbus.DomainEvent) error {
		inner.Add(1)
		close(started)
		<-release
		return nil
	}, WithInFlightLease(2*time.Minute))

	firstErr := make(chan error, 1)
	go func() { firstErr <- wrapped(context.Background(), fakeEvent{UserID: "u1"}) }()
	<-started

	mu.Lock()
	clk.add(30 * time.Second)
	mu.Unlock()
	err := wrapped(context.Background(), fakeEvent{UserID: "u1"})
	if !errors.Is(err, eventbus.ErrRetryLater) {
		t.Fatalf("in-flight duplicate returned %v; want eventbus.ErrRetryLater (nil would ack an unfinished event)", err)
	}
	var rl *eventbus.RetryLaterError
	if !errors.As(err, &rl) || rl.Delay != 90*time.Second {
		t.Fatalf("retry-later delay = %+v; want the remaining lease 90s", rl)
	}

	close(release)
	if err := <-firstErr; err != nil {
		t.Fatalf("first delivery: %v", err)
	}
	if err := wrapped(context.Background(), fakeEvent{UserID: "u1"}); err != nil {
		t.Fatalf("duplicate after completion = %v; want nil (skipped)", err)
	}
	if got := inner.Load(); got != 1 {
		t.Fatalf("inner handler ran %d times, want 1", got)
	}
}

// TestConsumerWrap_TwoPhase_CrashedHolderRetriedAfterLease: a first
// attempt that died mid-handler (lease planted, never completed) must
// not suppress the event for the whole TTL — once the lease expires a
// redelivery runs the handler, and the one after that is skipped.
func TestConsumerWrap_TwoPhase_CrashedHolderRetriedAfterLease(t *testing.T) {
	clk := newFakeClock()
	store := MemoryStoreWithClock(clk.now)
	key := userKeyFn()(context.Background(), fakeEvent{UserID: "u1"})
	if _, err := store.Begin(context.Background(), key, time.Minute); err != nil {
		t.Fatal(err)
	}

	var inner atomic.Int32
	wrapped := ConsumerWrap(store, userKeyFn(), time.Hour, func(context.Context, eventbus.DomainEvent) error {
		inner.Add(1)
		return nil
	}, WithInFlightLease(time.Minute))

	if err := wrapped(context.Background(), fakeEvent{UserID: "u1"}); !errors.Is(err, eventbus.ErrRetryLater) {
		t.Fatalf("redelivery inside the crashed holder's lease = %v; want RetryLater", err)
	}
	clk.add(61 * time.Second)
	if err := wrapped(context.Background(), fakeEvent{UserID: "u1"}); err != nil {
		t.Fatalf("redelivery after the lease expired = %v; want the handler to run", err)
	}
	if err := wrapped(context.Background(), fakeEvent{UserID: "u1"}); err != nil {
		t.Fatalf("redelivery after completion = %v; want nil", err)
	}
	if got := inner.Load(); got != 1 {
		t.Fatalf("inner handler ran %d times, want exactly 1 (after the lease expired)", got)
	}
}

func TestConsumerWrap_TwoPhase_FailureAndPanicAbortTheLease(t *testing.T) {
	store := NewMemoryStore()
	var calls atomic.Int32
	boom := errors.New("transient")
	wrapped := ConsumerWrap(store, userKeyFn(), time.Hour, func(context.Context, eventbus.DomainEvent) error {
		switch calls.Add(1) {
		case 1:
			return boom
		case 2:
			panic("handler bug")
		default:
			return nil
		}
	})
	if err := wrapped(context.Background(), fakeEvent{UserID: "u1"}); !errors.Is(err, boom) {
		t.Fatalf("first attempt = %v, want the handler error", err)
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("handler panic was absorbed; it must be re-raised")
				return
			}
		}()
		_ = wrapped(context.Background(), fakeEvent{UserID: "u1"})
	}()
	if err := wrapped(context.Background(), fakeEvent{UserID: "u1"}); err != nil {
		t.Fatalf("third attempt after error+panic = %v; the lease must have been aborted each time", err)
	}
	if got := calls.Load(); got != 3 {
		t.Fatalf("handler ran %d times, want 3", got)
	}
}

// TestDefaultConsumerLease_OutlivesTheBusHandlerTimeout pins the
// co-designed ordering: the NATS bus cancels a handler after
// eventbus.DefaultHandlerTimeout, so the default in-flight lease must be
// longer — otherwise a redelivery could re-acquire the key while the first
// attempt is still legitimately running and run the handler twice.
func TestDefaultConsumerLease_OutlivesTheBusHandlerTimeout(t *testing.T) {
	if eventbus.DefaultHandlerTimeout >= DefaultConsumerLease {
		t.Fatalf("eventbus.DefaultHandlerTimeout %s must be below DefaultConsumerLease %s",
			eventbus.DefaultHandlerTimeout, DefaultConsumerLease)
	}
}

func TestConsumerWrap_LeaseSizing(t *testing.T) {
	cases := []struct {
		name string
		cfg  consumerConfig
		ttl  time.Duration
		want time.Duration
	}{
		{"default", consumerConfig{}, time.Hour, DefaultConsumerLease},
		{"no ttl", consumerConfig{}, 0, DefaultConsumerLease},
		{"capped at a short ttl", consumerConfig{}, time.Minute, time.Minute},
		{"explicit option wins", consumerConfig{lease: 10 * time.Minute}, time.Minute, 10 * time.Minute},
	}
	for _, tc := range cases {
		if got := consumerLease(tc.cfg, tc.ttl); got != tc.want {
			t.Errorf("%s: consumerLease = %s, want %s", tc.name, got, tc.want)
		}
	}
	var cfg consumerConfig
	WithInFlightLease(-time.Second)(&cfg)
	if cfg.lease != 0 {
		t.Fatalf("WithInFlightLease(<=0) changed the lease to %s; want the default kept", cfg.lease)
	}
}

// legacyFencedStore implements Store + Fencer but NOT TwoPhaseStore.
type legacyFencedStore struct{ inner *MemoryStore }

func (l legacyFencedStore) Mark(ctx context.Context, key string, ttl time.Duration) (bool, error) {
	return l.inner.Mark(ctx, key, ttl)
}

func (l legacyFencedStore) MarkFenced(ctx context.Context, key string, ttl time.Duration) (bool, string, error) {
	return l.inner.MarkFenced(ctx, key, ttl)
}

func (l legacyFencedStore) UnmarkFenced(ctx context.Context, key, token string) error {
	return l.inner.UnmarkFenced(ctx, key, token)
}

// TestConsumerWrap_LegacyStoreUnchanged pins backward compatibility: a
// custom store that predates TwoPhaseStore keeps the mark-before-run
// contract, so an in-flight duplicate still returns nil.
func TestConsumerWrap_LegacyStoreUnchanged(t *testing.T) {
	store := legacyFencedStore{inner: NewMemoryStore()}
	release := make(chan struct{})
	started := make(chan struct{})
	wrapped := ConsumerWrap(store, userKeyFn(), time.Hour, func(context.Context, eventbus.DomainEvent) error {
		close(started)
		<-release
		return nil
	})
	done := make(chan error, 1)
	go func() { done <- wrapped(context.Background(), fakeEvent{UserID: "u1"}) }()
	<-started
	if err := wrapped(context.Background(), fakeEvent{UserID: "u1"}); err != nil {
		t.Fatalf("legacy store in-flight duplicate = %v; want nil (pre-#5116 contract)", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// unknownRemainingStore reports every live lease with RetryAfter 0, which
// the TwoPhaseStore contract allows ("0 = unknown").
type unknownRemainingStore struct{ *MemoryStore }

func (s unknownRemainingStore) Begin(ctx context.Context, key string, lease time.Duration) (BeginResult, error) {
	res, err := s.MemoryStore.Begin(ctx, key, lease)
	if res.State == StateInFlight {
		res.RetryAfter = 0
	}
	return res, err
}

// TestConsumerWrap_TwoPhase_UnknownRemainingLeaseHintsTheWrapLease: a store
// that cannot report the remaining lease must not turn the deferral into
// a short fallback re-check, which would spend a JetStream delivery every
// few seconds for the whole lease. The wrap's own lease, an upper
// bound of the remaining one, is the hint.
func TestConsumerWrap_TwoPhase_UnknownRemainingLeaseHintsTheWrapLease(t *testing.T) {
	t.Parallel()
	store := unknownRemainingStore{NewMemoryStore()}
	release := make(chan struct{})
	started := make(chan struct{})
	const lease = 3 * time.Minute
	wrapped := ConsumerWrap(store, userKeyFn(), time.Hour, func(context.Context, eventbus.DomainEvent) error {
		close(started)
		<-release
		return nil
	}, WithInFlightLease(lease))
	done := make(chan error, 1)
	go func() { done <- wrapped(context.Background(), fakeEvent{UserID: "u9"}) }()
	<-started
	defer func() { close(release); <-done }()

	err := wrapped(context.Background(), fakeEvent{UserID: "u9"})
	var rl *eventbus.RetryLaterError
	if !errors.As(err, &rl) || rl.Delay != lease {
		t.Fatalf("retry-later = %v; want a hint of the wrap's lease %s", err, lease)
	}
}
