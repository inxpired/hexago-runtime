package idempotency

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestMemoryStore_FirstCallReturnsTrue is the bedrock contract: a
// Mark on a never-seen key returns firstTime=true.
func TestMemoryStore_FirstCallReturnsTrue(t *testing.T) {
	s := NewMemoryStore()
	first, err := s.Mark(context.Background(), "k1", time.Hour)
	if err != nil {
		t.Fatalf("Mark: %v", err)
	}
	if !first {
		t.Errorf("first Mark: got firstTime=false, want true")
	}
}

// TestMemoryStore_DuplicateWithinTTLReturnsFalse asserts the dedup
// contract. The second Mark on the same key within TTL returns
// firstTime=false — the signal callers use to skip re-processing.
func TestMemoryStore_DuplicateWithinTTLReturnsFalse(t *testing.T) {
	s := NewMemoryStore()
	if _, err := s.Mark(context.Background(), "k1", time.Hour); err != nil {
		t.Fatalf("first Mark: %v", err)
	}
	first, err := s.Mark(context.Background(), "k1", time.Hour)
	if err != nil {
		t.Fatalf("second Mark: %v", err)
	}
	if first {
		t.Errorf("second Mark within TTL: got firstTime=true, want false")
	}
}

// TestMemoryStore_RefreshAfterExpiryReturnsTrue uses an injected
// clock to advance simulated time past TTL; the same key then
// returns firstTime=true again. This is the recovery path for
// keys that genuinely refer to a new operation after the budget
// window passed.
func TestMemoryStore_RefreshAfterExpiryReturnsTrue(t *testing.T) {
	now := time.Unix(0, 0)
	s := MemoryStoreWithClock(func() time.Time { return now })

	first, _ := s.Mark(context.Background(), "k1", 100*time.Millisecond)
	if !first {
		t.Fatal("first Mark should return firstTime=true")
	}

	// Advance past TTL.
	now = now.Add(101 * time.Millisecond)

	first, _ = s.Mark(context.Background(), "k1", 100*time.Millisecond)
	if !first {
		t.Errorf("Mark after TTL expiry: got firstTime=false, want true")
	}
}

// TestMemoryStore_NoTTLPersists asserts that ttl=0 means "no expiry":
// even after long simulated-time advance, the key remains marked.
// Use case: idempotency keys for one-shot bootstrap operations
// (initial admin user, schema initialization, etc.) where the
// "first time only" guarantee is permanent.
func TestMemoryStore_NoTTLPersists(t *testing.T) {
	now := time.Unix(0, 0)
	s := MemoryStoreWithClock(func() time.Time { return now })

	first, _ := s.Mark(context.Background(), "bootstrap", 0)
	if !first {
		t.Fatal("first Mark should return firstTime=true")
	}

	now = now.Add(100 * 365 * 24 * time.Hour) // 100 years

	first, _ = s.Mark(context.Background(), "bootstrap", 0)
	if first {
		t.Errorf("Mark with ttl=0 should persist forever; got firstTime=true after 100yr")
	}
}

// TestMemoryStore_ConcurrentMark stresses the lock. 100 goroutines
// each call Mark for the same key, and exactly one should observe
// firstTime=true. Validates the check-and-set is atomic under
// contention.
func TestMemoryStore_ConcurrentMark(t *testing.T) {
	s := NewMemoryStore()

	const goroutines = 100
	var firstCount atomic.Int32
	var wg sync.WaitGroup
	wg.Add(goroutines)
	start := make(chan struct{})

	for range goroutines {
		go func() {
			defer wg.Done()
			<-start // synchronize start so contention is real
			first, err := s.Mark(context.Background(), "shared-key", time.Hour)
			if err != nil {
				t.Errorf("Mark: %v", err)
				return
			}
			if first {
				firstCount.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()

	if got := firstCount.Load(); got != 1 {
		t.Errorf("firstTime=true count: got %d, want exactly 1 (atomic CAS broken)", got)
	}
}

// TestMemoryStore_DistinctKeysIndependent asserts that Mark on one
// key doesn't dedup another. Each unique key gets its own
// firstTime=true on first call.
func TestMemoryStore_DistinctKeysIndependent(t *testing.T) {
	s := NewMemoryStore()
	for _, k := range []string{"a", "b", "c"} {
		first, err := s.Mark(context.Background(), k, time.Hour)
		if err != nil {
			t.Fatalf("Mark(%q): %v", k, err)
		}
		if !first {
			t.Errorf("Mark(%q): got firstTime=false on first call", k)
		}
	}
}

// TestMemoryStore_CtxCancelledReturnsErr asserts the cancellation
// contract: Mark called with an already-cancelled ctx returns
// ctx.Err() and does NOT record the key.
func TestMemoryStore_CtxCancelledReturnsErr(t *testing.T) {
	s := NewMemoryStore()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	first, err := s.Mark(ctx, "k1", time.Hour)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Mark with cancelled ctx: got err=%v, want context.Canceled", err)
	}
	if first {
		t.Errorf("Mark with cancelled ctx: got firstTime=true; should not record on error path")
	}

	// Confirm the key was NOT recorded — a fresh Mark with an
	// uncancelled ctx should observe firstTime=true.
	first, _ = s.Mark(context.Background(), "k1", time.Hour)
	if !first {
		t.Errorf("post-cancellation Mark: got firstTime=false; cancellation should have skipped recording")
	}
}

// TestMemoryStore_Sweep_RemovesExpired pins the explicit-GC hook.
// Sweep removes entries past their expiry and returns the count;
// non-expired entries stay.
func TestMemoryStore_Sweep_RemovesExpired(t *testing.T) {
	now := time.Unix(0, 0)
	s := MemoryStoreWithClock(func() time.Time { return now })

	_, _ = s.Mark(context.Background(), "expired", 100*time.Millisecond)
	_, _ = s.Mark(context.Background(), "live", time.Hour)
	_, _ = s.Mark(context.Background(), "permanent", 0)

	now = now.Add(101 * time.Millisecond) // expire only the first

	removed := s.Sweep()
	if removed != 1 {
		t.Errorf("Sweep removed: got %d, want 1", removed)
	}
	if got := s.Len(); got != 2 {
		t.Errorf("Len after sweep: got %d, want 2 (live + permanent)", got)
	}
}

// TestMemoryStore_Sweep_NoExpiriesReturnsZero asserts the no-op
// case: when nothing is expired, Sweep returns 0 and the map is
// unchanged.
func TestMemoryStore_Sweep_NoExpiriesReturnsZero(t *testing.T) {
	s := NewMemoryStore()
	_, _ = s.Mark(context.Background(), "live", time.Hour)
	if removed := s.Sweep(); removed != 0 {
		t.Errorf("Sweep with no expirations: got removed=%d, want 0", removed)
	}
	if got := s.Len(); got != 1 {
		t.Errorf("Len: got %d, want 1", got)
	}
}

// TestMemoryStore_StartSweep_EvictsExpired pins the auto-wired sweep-
// goroutine contract (issue #4198): Sweep is documented as caller-owned
// and is never invoked automatically, and Mark's lazy eviction only
// reclaims a key when THAT SAME key is re-Marked after expiry — a
// steady stream of distinct one-shot keys (the normal payment/webhook/
// RPC-dedup case) never triggers it, so s.entries would grow without
// bound absent an explicit sweep loop. StartSweep closes that gap: an
// expired entry is reclaimed within an interval, while a live entry
// survives.
func TestMemoryStore_StartSweep_EvictsExpired(t *testing.T) {
	s := NewMemoryStore()
	ctx := t.Context()

	if _, err := s.Mark(ctx, "stale", 20*time.Millisecond); err != nil {
		t.Fatalf("Mark stale: %v", err)
	}
	if _, err := s.Mark(ctx, "fresh", time.Hour); err != nil {
		t.Fatalf("Mark fresh: %v", err)
	}

	s.StartSweep(ctx, 5*time.Millisecond)

	// Poll until the sweep reclaims the stale entry (bounded so a hung
	// sweep fails the test instead of hanging it).
	deadline := time.Now().Add(2 * time.Second)
	for s.Len() != 1 {
		if time.Now().After(deadline) {
			t.Fatalf("StartSweep did not reclaim the expired entry within deadline; Len=%d", s.Len())
		}
		time.Sleep(2 * time.Millisecond)
	}

	// The live entry must survive the sweep — a duplicate Mark within TTL
	// still reports firstTime=false.
	if first, err := s.Mark(ctx, "fresh", time.Hour); err != nil || first {
		t.Errorf("StartSweep evicted a non-expired entry; got firstTime=%v err=%v, want false/nil", first, err)
	}
}

// TestMemoryStore_StartSweep_NonPositiveNoop pins the opt-out: a
// non-positive interval spawns no goroutine and leaves entries in place.
func TestMemoryStore_StartSweep_NonPositiveNoop(t *testing.T) {
	s := NewMemoryStore()
	ctx := context.Background()
	if _, err := s.Mark(ctx, "stale", time.Millisecond); err != nil {
		t.Fatalf("Mark: %v", err)
	}
	time.Sleep(5 * time.Millisecond) // let the TTL lapse
	s.StartSweep(ctx, 0)
	// Give any (erroneously-spawned) goroutine a beat — it must NOT reclaim.
	time.Sleep(20 * time.Millisecond)
	if got := s.Len(); got != 1 {
		t.Errorf("StartSweep(0) reclaimed an entry; non-positive interval must be a no-op, Len=%d", got)
	}
}

// TestMemoryStore_StartSweepDefault_HonorsCancel pins the boot entry
// point the generated composition root calls at the @hexago:wire:
// idempotency marker (issue #4198): StartSweepDefault returns
// immediately (non-blocking) and the goroutine it spawns stops when ctx
// is cancelled — the shutdown path main.go relies on. The default
// interval is minutes, so we can't observe a reclaim here; we assert the
// lifecycle contract instead, mirroring the generated auth refresh-token
// repository's sibling test (repository_test.go.tmpl).
func TestMemoryStore_StartSweepDefault_HonorsCancel(t *testing.T) {
	s := NewMemoryStore()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		s.StartSweepDefault(ctx) // must not block
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatalf("StartSweepDefault blocked; want non-blocking spawn")
	}
	// Cancelling must let the sweep goroutine exit (no leak). There is
	// nothing to directly observe from the test, but exercising the path
	// under `go test -race` catches a future regression where the
	// goroutine ignores ctx.Done.
	cancel()
}

// TestMemoryStore_Len_TracksEntries confirms Len matches the
// recorded entry count, including non-yet-swept expired entries
// (Len is documented as "current entry count, including
// expired-but-not-yet-evicted").
func TestMemoryStore_Len_TracksEntries(t *testing.T) {
	s := NewMemoryStore()
	if got := s.Len(); got != 0 {
		t.Errorf("empty Len: got %d, want 0", got)
	}
	_, _ = s.Mark(context.Background(), "a", time.Hour)
	_, _ = s.Mark(context.Background(), "b", time.Hour)
	if got := s.Len(); got != 2 {
		t.Errorf("Len after 2 Marks: got %d, want 2", got)
	}
	// Duplicate Mark on existing key — Len unchanged.
	_, _ = s.Mark(context.Background(), "a", time.Hour)
	if got := s.Len(); got != 2 {
		t.Errorf("Len after dup Mark: got %d, want 2", got)
	}
}

// TestStore_InterfaceContract asserts MemoryStore satisfies the
// Store interface -- compile-time interface check pinned via a
// package-level var so a future API tweak doesn't silently
// invalidate the contract.
var _ Store = (*MemoryStore)(nil)

// TestReleaser_InterfaceContract asserts MemoryStore satisfies the
// Releaser interface -- compile-time check so a future API tweak
// surfaces here rather than at runtime.
var _ Releaser = (*MemoryStore)(nil)

// TestStore_InterfaceContractRuntime is the runtime sibling to the
// compile-time check above. Pins the constructor's return type
// against the interface so a future signature change (e.g.
// NewMemoryStore returning a different concrete shape) surfaces
// here as a smoke that uses the interface method.
func TestStore_InterfaceContractRuntime(t *testing.T) {
	var s Store = NewMemoryStore()
	first, err := s.Mark(context.Background(), "smoke", time.Hour)
	if err != nil {
		t.Fatalf("smoke Mark: %v", err)
	}
	if !first {
		t.Errorf("smoke Mark on fresh store: got firstTime=false, want true")
	}
}

// TestMemoryStore_Unmark_ReleasesKey pins the core contract of
// [Releaser.Unmark]: after Unmark, a subsequent Mark on the same key
// returns firstTime=true again, as if the key was never recorded.
func TestMemoryStore_Unmark_ReleasesKey(t *testing.T) {
	s := NewMemoryStore()

	first, _ := s.Mark(context.Background(), "k1", time.Hour)
	if !first {
		t.Fatal("first Mark should return firstTime=true")
	}

	// Unmark -- key should be gone.
	if err := s.Unmark(context.Background(), "k1"); err != nil {
		t.Fatalf("Unmark: %v", err)
	}
	if got := s.Len(); got != 0 {
		t.Errorf("Len after Unmark: got %d, want 0", got)
	}

	// Re-Mark on the same key: must return firstTime=true (fresh).
	first, _ = s.Mark(context.Background(), "k1", time.Hour)
	if !first {
		t.Errorf("Mark after Unmark: got firstTime=false, want true")
	}
}

// TestMemoryStore_Unmark_AbsentKeyIsNoOp asserts that Unmark on a
// key that was never marked (or already expired) is not an error.
func TestMemoryStore_Unmark_AbsentKeyIsNoOp(t *testing.T) {
	s := NewMemoryStore()
	if err := s.Unmark(context.Background(), "nonexistent"); err != nil {
		t.Errorf("Unmark of absent key: got err %v, want nil (no-op)", err)
	}
}

// TestMemoryStore_Unmark_CancelledCtxReturnsErr asserts ctx
// cancellation is honored on Unmark entry.
// TestMemoryStore_Unmark_CancelledCtxStillReleasesKey pins the #1984
// contract: a cancelled caller ctx must NOT prevent the release. Unmark is
// invoked from the transient-failure path (5xx defer / deadline) where the
// caller ctx is frequently already Done — honoring cancellation there would
// leave the key marked for the full TTL and the client's retry would get a
// stale 409 instead of re-executing. (Previously this test asserted the
// opposite — the buggy early-exit behavior; #1984 inverted it to match the
// redisstore fix and the Releaser contract.)
func TestMemoryStore_Unmark_CancelledCtxStillReleasesKey(t *testing.T) {
	s := NewMemoryStore()
	_, _ = s.Mark(context.Background(), "k1", time.Hour)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := s.Unmark(ctx, "k1"); err != nil {
		t.Errorf("Unmark with cancelled ctx: got err=%v, want nil (release must not honor cancellation)", err)
	}
	// Key must be released so a retry within the TTL re-executes.
	if got := s.Len(); got != 0 {
		t.Errorf("Len after cancelled Unmark: got %d, want 0 (key must be released)", got)
	}
	// And a re-Mark must report first-time (the slot is genuinely free).
	if firstTime, _ := s.Mark(context.Background(), "k1", time.Hour); !firstTime {
		t.Error("re-Mark after cancelled Unmark should report firstTime=true (key was released)")
	}
}
