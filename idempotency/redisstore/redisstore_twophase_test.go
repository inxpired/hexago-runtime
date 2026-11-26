package redisstore_test

// redisstore_twophase_test.go — the Redis half of the TwoPhaseStore
// contract (#5116), against miniredis: the L:/C: encoding, the atomic
// Lua compare-and-set/delete, and rolling-deploy interop with legacy
// Mark / MarkFenced values.

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/eventbus"
	"github.com/inxpired/hexago-runtime/idempotency"
)

func TestStore_TwoPhase_LeaseInFlightCompleteCompleted(t *testing.T) {
	s, mr, _ := newTestStore(t)
	ctx := context.Background()

	res, err := s.Begin(ctx, "k", time.Minute)
	if err != nil || res.State != idempotency.StateAcquired || res.Token == "" {
		t.Fatalf("Begin = %+v, %v; want acquired with a token", res, err)
	}
	raw, _ := mr.Get("idem:k")
	if raw != "L:"+res.Token {
		t.Fatalf("stored value = %q, want the L:<token> lease encoding", raw)
	}
	if ttl := mr.TTL("idem:k"); ttl <= 0 || ttl > time.Minute {
		t.Fatalf("lease TTL = %s, want (0, 1m]", ttl)
	}

	dup, err := s.Begin(ctx, "k", time.Minute)
	if err != nil || dup.State != idempotency.StateInFlight || dup.RetryAfter <= 0 {
		t.Fatalf("Begin during lease = %+v, %v; want in-flight with RetryAfter > 0", dup, err)
	}

	if err := s.Complete(ctx, "k", res.Token, []byte("resp"), time.Hour); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if raw, _ := mr.Get("idem:k"); raw != "C:resp" {
		t.Fatalf("stored value after Complete = %q, want C:resp", raw)
	}
	if ttl := mr.TTL("idem:k"); ttl <= time.Minute || ttl > time.Hour {
		t.Fatalf("completed TTL = %s, want the dedup ttl (1h)", ttl)
	}
	done, err := s.Begin(ctx, "k", time.Minute)
	if err != nil || done.State != idempotency.StateCompleted || string(done.Result) != "resp" {
		t.Fatalf("Begin after Complete = %+v, %v; want completed with the payload", done, err)
	}
}

func TestStore_TwoPhase_StaleHolderLosesAfterReacquire(t *testing.T) {
	s, mr, _ := newTestStore(t)
	ctx := context.Background()

	first, _ := s.Begin(ctx, "k", time.Second)
	mr.FastForward(2 * time.Second) // lease expired, holder presumed dead
	second, err := s.Begin(ctx, "k", time.Second)
	if err != nil || second.State != idempotency.StateAcquired {
		t.Fatalf("Begin after expiry = %+v, %v; want acquired", second, err)
	}
	if err := s.Abort(ctx, "k", first.Token); err != nil {
		t.Fatalf("stale Abort: %v", err)
	}
	if raw, _ := mr.Get("idem:k"); raw != "L:"+second.Token {
		t.Fatalf("a stale Abort removed the new holder's lease (value %q)", raw)
	}
	if err := s.Complete(ctx, "k", first.Token, nil, time.Hour); !errors.Is(err, idempotency.ErrLeaseLost) {
		t.Fatalf("stale Complete = %v, want ErrLeaseLost", err)
	}
	if err := s.Abort(ctx, "k", second.Token); err != nil {
		t.Fatalf("Abort: %v", err)
	}
	if mr.Exists("idem:k") {
		t.Fatal("the holder's Abort left the lease behind")
	}
}

func TestStore_TwoPhase_CompleteAbsentKeyAndEmptyAbort(t *testing.T) {
	s, mr, _ := newTestStore(t)
	ctx := context.Background()

	res, _ := s.Begin(ctx, "k", time.Second)
	mr.FastForward(2 * time.Second)
	if err := s.Complete(ctx, "k", res.Token, nil, 0); err != nil {
		t.Fatalf("Complete of an expired, un-reacquired lease = %v; want success", err)
	}
	if raw, _ := mr.Get("idem:k"); raw != "C:" {
		t.Fatalf("value = %q, want C: (completed, no payload)", raw)
	}
	if ttl := mr.TTL("idem:k"); ttl != 0 {
		t.Fatalf("ttl=0 Complete set an expiry %s", ttl)
	}
	if got, _ := s.Begin(ctx, "k", time.Second); got.State != idempotency.StateCompleted || got.Result != nil {
		t.Fatalf("Begin = %+v, want completed with nil Result", got)
	}
	if err := s.Abort(ctx, "k", ""); err != nil {
		t.Fatalf("empty-token Abort: %v", err)
	}
	if !mr.Exists("idem:k") {
		t.Fatal("an empty-token Abort deleted the key")
	}
}

func TestStore_TwoPhase_LegacyValuesReadAsCompletedAndLegacyMarkSeesNewValues(t *testing.T) {
	s, mr, _ := newTestStore(t)
	ctx := context.Background()

	// An old replica's plain Mark ("1") and fenced mark (raw 32-hex token).
	if _, err := s.Mark(ctx, "plain", time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.MarkFenced(ctx, "fenced", time.Hour); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"plain", "fenced"} {
		res, err := s.Begin(ctx, key, time.Minute)
		if err != nil || res.State != idempotency.StateCompleted || res.Result != nil {
			t.Fatalf("Begin over legacy %q = %+v, %v; want completed with nil Result", key, res, err)
		}
	}

	// An old replica's Mark against a new lease / completed value.
	lease, _ := s.Begin(ctx, "new", time.Minute)
	if first, err := s.Mark(ctx, "new", time.Hour); err != nil || first {
		t.Fatalf("legacy Mark over an L: value = %v, %v; want firstTime=false", first, err)
	}
	if err := s.Complete(ctx, "new", lease.Token, nil, time.Hour); err != nil {
		t.Fatal(err)
	}
	if first, err := s.Mark(ctx, "new", time.Hour); err != nil || first {
		t.Fatalf("legacy Mark over a C: value = %v, %v; want firstTime=false", first, err)
	}
	if v, _ := mr.Get("idem:new"); !strings.HasPrefix(v, "C:") {
		t.Fatalf("legacy Mark overwrote the completed value: %q", v)
	}
}

func TestStore_TwoPhase_SubMillisecondLeaseStillExpires(t *testing.T) {
	s, mr, _ := newTestStore(t)
	if _, err := s.Begin(context.Background(), "k", 100*time.Microsecond); err != nil {
		t.Fatal(err)
	}
	if ttl := mr.TTL("idem:k"); ttl <= 0 {
		t.Fatalf("a positive sub-millisecond lease was stored without expiry (ttl %s)", ttl)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.Begin(ctx, "other", time.Minute); !errors.Is(err, context.Canceled) {
		t.Fatalf("Begin on a cancelled ctx = %v, want context.Canceled", err)
	}
}

type twoPhaseEvent struct{}

func (twoPhaseEvent) EventName() string     { return "user.registered" }
func (twoPhaseEvent) OccurredAt() time.Time { return time.Time{} }

// TestStore_TwoPhase_ConsumerWrapDefersThenRuns drives ConsumerWrap over
// the Redis store: the shared store is what makes another replica's
// in-flight lease visible, so a redelivery during it is deferred (not
// acked as done) and runs once the lease is gone.
func TestStore_TwoPhase_ConsumerWrapDefersThenRuns(t *testing.T) {
	s, mr, _ := newTestStore(t)
	const key = "user.registered:u1"
	if _, err := s.Begin(context.Background(), key, time.Second); err != nil {
		t.Fatal(err)
	}
	calls := 0
	wrapped := idempotency.ConsumerWrap(s,
		func(context.Context, eventbus.DomainEvent) string { return key },
		time.Hour,
		func(context.Context, eventbus.DomainEvent) error { calls++; return nil },
		idempotency.WithInFlightLease(time.Second),
	)
	if err := wrapped(context.Background(), twoPhaseEvent{}); !errors.Is(err, eventbus.ErrRetryLater) {
		t.Fatalf("delivery during another replica's lease = %v; want eventbus.ErrRetryLater", err)
	}
	mr.FastForward(2 * time.Second)
	if err := wrapped(context.Background(), twoPhaseEvent{}); err != nil {
		t.Fatalf("delivery after the lease expired = %v", err)
	}
	if err := wrapped(context.Background(), twoPhaseEvent{}); err != nil {
		t.Fatalf("delivery after completion = %v", err)
	}
	if calls != 1 {
		t.Fatalf("handler ran %d times, want 1", calls)
	}
	if v, _ := mr.Get("idem:" + key); !strings.HasPrefix(v, "C:") {
		t.Fatalf("stored value %q, want a completed C: record", v)
	}
}
