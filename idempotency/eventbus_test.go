package idempotency

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/eventbus"
)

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
// test for issue #975 on the eventbus path. When the inner handler
// returns a non-nil error, the key MUST be released (un-marked) so
// that IF the same event is re-published (an app-level retry — the
// shipped NATSBus never redelivers on its own, #2438/#3882), the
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
// #2869 — ConsumerWrap leaks dedup key on handler PANIC
// =============================================================================

// TestConsumerWrap_PanicReleasesKey is the RED-before-GREEN test for issue
// #2869. Before the fix, a handler PANIC in ConsumerWrap left the key marked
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
// #2825 — ConsumerWrap nil-Store / nil-keyFn must panic at construction time
// =============================================================================

// TestConsumerWrap_NilStorePanics pins the fail-fast contract for issue #2825:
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

// TestConsumerWrap_NilKeyFnPanics pins the fail-fast contract for issue #2825:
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
