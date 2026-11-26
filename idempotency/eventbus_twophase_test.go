package idempotency

// eventbus_twophase_test.go — ConsumerWrap over a TwoPhaseStore (#5116):
// an in-flight duplicate is deferred with eventbus.RetryLater instead of
// being reported done, a crashed holder's lease expires and the handler
// then runs, and stores without the contract keep the pre-#5116
// behaviour.

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/eventbus"
)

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
// co-designed ordering (#5116/#5420): the NATS bus cancels a handler after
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
// few seconds for the whole lease (#5419). The wrap's own lease, an upper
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
