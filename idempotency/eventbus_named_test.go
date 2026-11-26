package idempotency

// eventbus_named_test.go — ConsumerWrapNamed (#5429): two handlers on one
// event that share a store and a key function must each run once per
// event. Plain ConsumerWrap keys carry no handler identity, so the first
// sibling to run suppresses the second; the named wrap namespaces each
// sibling's key while ConsumerWrap's own keys stay byte-identical.

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/eventbus"
)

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

// TestConsumerWrapNamed_TwoHandlersSameEventBothRunOnce is the #5429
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
// single-handler limitation of plain ConsumerWrap (the #5429 failure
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
