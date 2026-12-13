package idempotency

// twophase_test.go — the MemoryStore half of the TwoPhaseStore contract
// lease → in-flight → completed, compare-and-set Complete,
// compare-and-delete Abort, lease expiry, and interop with legacy
// Mark/MarkFenced recordings.

import (
	"context"
	"errors"
	"testing"
	"time"
)

// fakeClock is a manually-advanced clock for MemoryStoreWithClock.
type fakeClock struct{ t time.Time }

func newFakeClock() *fakeClock           { return &fakeClock{t: time.Unix(1_700_000_000, 0)} }
func (c *fakeClock) now() time.Time      { return c.t }
func (c *fakeClock) add(d time.Duration) { c.t = c.t.Add(d) }

func TestMemoryStore_TwoPhase_LeaseThenCompleteThenCompleted(t *testing.T) {
	t.Parallel()
	clk := newFakeClock()
	s := MemoryStoreWithClock(clk.now)
	ctx := context.Background()

	res, err := s.Begin(ctx, "k", time.Minute)
	if err != nil || res.State != StateAcquired || res.Token == "" {
		t.Fatalf("first Begin = %+v, %v; want acquired with a token", res, err)
	}

	clk.add(10 * time.Second)
	dup, err := s.Begin(ctx, "k", time.Minute)
	if err != nil || dup.State != StateInFlight {
		t.Fatalf("Begin during lease = %+v, %v; want in-flight", dup, err)
	}
	if dup.RetryAfter != 50*time.Second {
		t.Fatalf("RetryAfter = %s, want the remaining lease 50s", dup.RetryAfter)
	}
	if dup.Token != "" {
		t.Fatal("an in-flight Begin must not hand out a token")
	}

	if err := s.Complete(ctx, "k", res.Token, []byte("payload"), time.Hour); err != nil {
		t.Fatalf("Complete by the holder: %v", err)
	}
	done, err := s.Begin(ctx, "k", time.Minute)
	if err != nil || done.State != StateCompleted || string(done.Result) != "payload" {
		t.Fatalf("Begin after Complete = %+v, %v; want completed with the payload", done, err)
	}
	// The returned payload must not alias the store.
	done.Result[0] = 'X'
	again, _ := s.Begin(ctx, "k", time.Minute)
	if string(again.Result) != "payload" {
		t.Fatalf("Result aliases the store: now %q", again.Result)
	}

	// The completed recording lives for ttl, then a fresh Begin acquires.
	clk.add(time.Hour)
	if fresh, _ := s.Begin(ctx, "k", time.Minute); fresh.State != StateAcquired {
		t.Fatalf("Begin after the completed ttl = %s, want acquired", fresh.State)
	}
}

func TestMemoryStore_TwoPhase_ExpiredLeaseIsReacquiredAndOldHolderLosesIt(t *testing.T) {
	t.Parallel()
	clk := newFakeClock()
	s := MemoryStoreWithClock(clk.now)
	ctx := context.Background()

	first, _ := s.Begin(ctx, "k", time.Second)
	clk.add(2 * time.Second) // the holder crashed or overran its lease
	second, err := s.Begin(ctx, "k", time.Second)
	if err != nil || second.State != StateAcquired || second.Token == first.Token {
		t.Fatalf("Begin after lease expiry = %+v, %v; want a NEW acquired lease", second, err)
	}
	if err := s.Complete(ctx, "k", first.Token, nil, time.Hour); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("stale holder Complete = %v, want ErrLeaseLost", err)
	}
	if err := s.Abort(ctx, "k", first.Token); err != nil {
		t.Fatalf("stale Abort: %v", err)
	}
	if res, _ := s.Begin(ctx, "k", time.Second); res.State != StateInFlight {
		t.Fatalf("a stale Abort released the new holder's lease (state %s)", res.State)
	}
	if err := s.Complete(ctx, "k", second.Token, nil, time.Hour); err != nil {
		t.Fatalf("new holder Complete: %v", err)
	}
}

func TestMemoryStore_TwoPhase_CompleteAfterExpiryWithoutReacquire(t *testing.T) {
	t.Parallel()
	clk := newFakeClock()
	s := MemoryStoreWithClock(clk.now)
	ctx := context.Background()

	res, _ := s.Begin(ctx, "k", time.Second)
	clk.add(5 * time.Second)
	if err := s.Complete(ctx, "k", res.Token, nil, time.Hour); err != nil {
		t.Fatalf("Complete of an expired, un-reacquired lease = %v; want success", err)
	}
	if got, _ := s.Begin(ctx, "k", time.Second); got.State != StateCompleted {
		t.Fatalf("state after late Complete = %s, want completed", got.State)
	}
	if err := s.Complete(ctx, "k", res.Token, nil, time.Hour); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("Complete over a completed recording = %v, want ErrLeaseLost", err)
	}
}

func TestMemoryStore_TwoPhase_AbortReleasesOnlyTheOwnLease(t *testing.T) {
	t.Parallel()
	s := NewMemoryStore()
	ctx := context.Background()

	res, _ := s.Begin(ctx, "k", time.Minute)
	if err := s.Abort(ctx, "k", ""); err != nil {
		t.Fatalf("empty-token Abort: %v", err)
	}
	if got, _ := s.Begin(ctx, "k", time.Minute); got.State != StateInFlight {
		t.Fatalf("an empty-token Abort released the lease (state %s)", got.State)
	}
	if err := s.Abort(ctx, "k", res.Token); err != nil {
		t.Fatalf("Abort: %v", err)
	}
	if got, _ := s.Begin(ctx, "k", time.Minute); got.State != StateAcquired {
		t.Fatalf("Begin after Abort = %s, want acquired", got.State)
	}
}

func TestMemoryStore_TwoPhase_LegacyInterop(t *testing.T) {
	t.Parallel()
	s := NewMemoryStore()
	ctx := context.Background()

	if _, err := s.Mark(ctx, "legacy", time.Hour); err != nil {
		t.Fatal(err)
	}
	if res, _ := s.Begin(ctx, "legacy", time.Minute); res.State != StateCompleted || res.Result != nil {
		t.Fatalf("Begin over a legacy Mark = %+v; want completed with nil Result", res)
	}
	if _, _, err := s.MarkFenced(ctx, "fenced", time.Hour); err != nil {
		t.Fatal(err)
	}
	if res, _ := s.Begin(ctx, "fenced", time.Minute); res.State != StateCompleted {
		t.Fatalf("Begin over a MarkFenced recording = %s; want completed", res.State)
	}

	// A legacy replica's Mark must see the new records as already marked.
	if _, err := s.Begin(ctx, "lease", time.Minute); err != nil {
		t.Fatal(err)
	}
	if first, _ := s.Mark(ctx, "lease", time.Hour); first {
		t.Fatal("legacy Mark over a live lease returned firstTime=true")
	}
	res, _ := s.Begin(ctx, "done", time.Minute)
	if err := s.Complete(ctx, "done", res.Token, nil, time.Hour); err != nil {
		t.Fatal(err)
	}
	if first, _ := s.Mark(ctx, "done", time.Hour); first {
		t.Fatal("legacy Mark over a completed recording returned firstTime=true")
	}
}

func TestMemoryStore_TwoPhase_ZeroLeaseNeverExpiresAndCancelledCtxFailsBegin(t *testing.T) {
	t.Parallel()
	clk := newFakeClock()
	s := MemoryStoreWithClock(clk.now)

	if _, err := s.Begin(context.Background(), "k", 0); err != nil {
		t.Fatal(err)
	}
	clk.add(1000 * time.Hour)
	res, _ := s.Begin(context.Background(), "k", 0)
	if res.State != StateInFlight || res.RetryAfter != 0 {
		t.Fatalf("zero lease = %+v; want in-flight forever with RetryAfter 0 (unknown)", res)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.Begin(ctx, "other", time.Minute); !errors.Is(err, context.Canceled) {
		t.Fatalf("Begin on a cancelled ctx = %v, want context.Canceled", err)
	}
	if s.Len() != 1 {
		t.Fatalf("a cancelled Begin recorded a key (Len=%d)", s.Len())
	}
	// Complete ignores caller cancellation (the cancellation rule).
	other, _ := s.Begin(context.Background(), "other", time.Minute)
	if err := s.Complete(ctx, "other", other.Token, nil, time.Hour); err != nil {
		t.Fatalf("Complete on a cancelled ctx = %v; must still record", err)
	}
}

func TestKeyState_String(t *testing.T) {
	t.Parallel()
	for s, want := range map[KeyState]string{
		StateAcquired:  "acquired",
		StateInFlight:  "in-flight",
		StateCompleted: "completed",
		KeyState(0):    "KeyState(0)",
	} {
		if got := s.String(); got != want {
			t.Errorf("KeyState(%d).String() = %q, want %q", int(s), got, want)
		}
	}
}

func TestMemoryStore_Sweep_EvictsExpiredTwoPhaseEntries(t *testing.T) {
	t.Parallel()
	clk := newFakeClock()
	s := MemoryStoreWithClock(clk.now)
	ctx := context.Background()
	if _, err := s.Begin(ctx, "lease", time.Second); err != nil {
		t.Fatal(err)
	}
	res, _ := s.Begin(ctx, "done", time.Second)
	if err := s.Complete(ctx, "done", res.Token, []byte("x"), time.Second); err != nil {
		t.Fatal(err)
	}
	clk.add(2 * time.Second)
	if n := s.Sweep(); n != 2 {
		t.Fatalf("Sweep removed %d entries, want 2 (expired lease + expired completed)", n)
	}
}
