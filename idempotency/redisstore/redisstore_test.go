package redisstore_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/inxpired/hexago-runtime/idempotency"
	"github.com/inxpired/hexago-runtime/idempotency/redisstore"
)

// newTestStore wires a fresh miniredis + go-redis client + Store
// for one test. miniredis emulates Redis SET/GET/EXPIRE/NX
// semantics in-process — same pattern as eventbus's
// in-process NATS test server.
func newTestStore(t *testing.T, opts ...redisstore.Option) (*redisstore.Store, *miniredis.Miniredis, *redis.Client) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	return redisstore.New(rdb, opts...), mr, rdb
}

// TestStore_FirstCallReturnsTrue is the bedrock contract: a Mark
// on a never-seen key returns firstTime=true and the key now
// exists in Redis with the expected TTL.
func TestStore_FirstCallReturnsTrue(t *testing.T) {
	s, mr, _ := newTestStore(t)

	first, err := s.Mark(context.Background(), "k1", time.Hour)
	if err != nil {
		t.Fatalf("Mark: %v", err)
	}
	if !first {
		t.Errorf("first Mark: got firstTime=false, want true")
	}

	// Default prefix "idem:" + key.
	if !mr.Exists("idem:k1") {
		t.Errorf("expected key idem:k1 in miniredis after first Mark; keys=%v", mr.Keys())
	}

	// TTL should match what we set (within miniredis's tick
	// resolution).
	got := mr.TTL("idem:k1")
	if got <= 0 || got > time.Hour {
		t.Errorf("TTL on idem:k1: got %v, want (0, 1h]", got)
	}
}

// TestStore_DuplicateWithinTTLReturnsFalse asserts the dedup
// contract: the second Mark on the same key within TTL returns
// firstTime=false and the original TTL is preserved (NX semantics
// — Redis must NOT overwrite the existing recording).
func TestStore_DuplicateWithinTTLReturnsFalse(t *testing.T) {
	s, mr, _ := newTestStore(t)

	if _, err := s.Mark(context.Background(), "k1", time.Hour); err != nil {
		t.Fatalf("first Mark: %v", err)
	}
	originalTTL := mr.TTL("idem:k1")

	// Advance simulated time slightly so we can observe TTL
	// preservation (NOT refreshed = the second Mark didn't
	// overwrite).
	mr.FastForward(5 * time.Minute)

	first, err := s.Mark(context.Background(), "k1", time.Hour)
	if err != nil {
		t.Fatalf("second Mark: %v", err)
	}
	if first {
		t.Errorf("second Mark within TTL: got firstTime=true, want false")
	}

	// Second Mark must NOT have refreshed the TTL — NX semantics
	// guarantee the original recording is preserved.
	currentTTL := mr.TTL("idem:k1")
	if currentTTL >= originalTTL {
		t.Errorf("TTL after duplicate Mark: got %v, want < original %v (NX should not refresh)", currentTTL, originalTTL)
	}
}

// TestStore_RefreshAfterExpiryReturnsTrue uses miniredis's
// FastForward to advance time past TTL; the same key then returns
// firstTime=true again. Recovery path for keys that genuinely
// refer to a new operation after the budget window passed.
func TestStore_RefreshAfterExpiryReturnsTrue(t *testing.T) {
	s, mr, _ := newTestStore(t)

	first, err := s.Mark(context.Background(), "k1", 100*time.Millisecond)
	if err != nil {
		t.Fatalf("first Mark: %v", err)
	}
	if !first {
		t.Fatal("first Mark should return firstTime=true")
	}

	// Advance well past TTL — miniredis honors EXPIRE under
	// FastForward.
	mr.FastForward(time.Second)

	first, err = s.Mark(context.Background(), "k1", 100*time.Millisecond)
	if err != nil {
		t.Fatalf("Mark after expiry: %v", err)
	}
	if !first {
		t.Errorf("Mark after TTL expiry: got firstTime=false, want true")
	}
}

// TestStore_DistinctKeysIndependent asserts that Mark on one key
// doesn't dedup another. Each unique key gets its own
// firstTime=true on first call.
func TestStore_DistinctKeysIndependent(t *testing.T) {
	s, _, _ := newTestStore(t)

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

// TestStore_KeyPrefixHonored sets a custom prefix via
// WithKeyPrefix and verifies the resulting Redis key uses it.
// Multi-tenant deployments rely on this for namespace isolation.
func TestStore_KeyPrefixHonored(t *testing.T) {
	s, mr, _ := newTestStore(t, redisstore.WithKeyPrefix("test:"))

	if _, err := s.Mark(context.Background(), "k1", time.Hour); err != nil {
		t.Fatalf("Mark: %v", err)
	}

	if !mr.Exists("test:k1") {
		t.Errorf("expected key test:k1 in miniredis; keys=%v", mr.Keys())
	}
	if mr.Exists("idem:k1") {
		t.Errorf("default prefix idem:k1 should NOT exist when WithKeyPrefix(\"test:\") used")
	}
}

// TestStore_ZeroTTLPersistsForever asserts ttl=0 means "no expiry":
// the key is set without EX, so subsequent Marks for the same key
// keep returning firstTime=false even after long simulated-time
// advance. Use case: bootstrap markers that should fire exactly
// once for the lifetime of the Redis instance.
func TestStore_ZeroTTLPersistsForever(t *testing.T) {
	s, mr, _ := newTestStore(t)

	first, err := s.Mark(context.Background(), "bootstrap", 0)
	if err != nil {
		t.Fatalf("Mark: %v", err)
	}
	if !first {
		t.Fatal("first Mark should return firstTime=true")
	}

	// miniredis reports TTL of 0 (no expiry) for keys set without
	// EX. Confirm.
	if got := mr.TTL("idem:bootstrap"); got != 0 {
		t.Errorf("TTL on ttl=0 key: got %v, want 0 (no expiry)", got)
	}

	// Advance simulated time absurdly far. The key must still be
	// considered a duplicate.
	mr.FastForward(100 * 365 * 24 * time.Hour)

	first, err = s.Mark(context.Background(), "bootstrap", 0)
	if err != nil {
		t.Fatalf("Mark after long advance: %v", err)
	}
	if first {
		t.Errorf("Mark with ttl=0 should persist forever; got firstTime=true after 100yr")
	}
}

// TestStore_NegativeTTLTreatedAsZero pins the documented behavior
// that ttl<0 maps to "no expiry" (consistent with MemoryStore).
func TestStore_NegativeTTLTreatedAsZero(t *testing.T) {
	s, mr, _ := newTestStore(t)

	if _, err := s.Mark(context.Background(), "neg", -1*time.Second); err != nil {
		t.Fatalf("Mark: %v", err)
	}
	if got := mr.TTL("idem:neg"); got != 0 {
		t.Errorf("TTL on negative-ttl key: got %v, want 0 (no expiry)", got)
	}
}

// TestStore_CtxCancelledReturnsErr asserts the cancellation
// contract: Mark called with an already-cancelled ctx returns
// ctx.Err() WITHOUT touching Redis. Verified by passing a
// stub-cancel-only client wrapper... actually simpler: pre-cancel
// the ctx, observe error, then prove no key was written.
func TestStore_CtxCancelledReturnsErr(t *testing.T) {
	s, mr, _ := newTestStore(t)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	first, err := s.Mark(ctx, "k1", time.Hour)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Mark with cancelled ctx: got err=%v, want context.Canceled", err)
	}
	if first {
		t.Errorf("Mark with cancelled ctx: got firstTime=true; should not record on error path")
	}

	// Confirm no key was set. The cancellation guard runs BEFORE
	// any Redis call.
	if mr.Exists("idem:k1") {
		t.Errorf("cancelled-ctx Mark wrote idem:k1 to Redis; should have skipped before contacting server")
	}

	// Sanity: a fresh ctx + same key sees firstTime=true.
	first, err = s.Mark(context.Background(), "k1", time.Hour)
	if err != nil {
		t.Fatalf("post-cancel Mark: %v", err)
	}
	if !first {
		t.Errorf("post-cancel Mark: got firstTime=false; cancellation should have skipped recording")
	}
}

// TestStore_RedisErrorSurfaces forces a Redis-side failure by
// closing the underlying client and verifies the error surfaces
// (Mark must not silently swallow it — fail-closed is the documented
// behavior).
func TestStore_RedisErrorSurfaces(t *testing.T) {
	s, _, rdb := newTestStore(t)

	// Close the client so the next call fails. miniredis can also
	// be closed instead, but closing the *redis.Client is more
	// deterministic across go-redis versions.
	if err := rdb.Close(); err != nil {
		t.Fatalf("close client: %v", err)
	}

	first, err := s.Mark(context.Background(), "k1", time.Hour)
	if err == nil {
		t.Errorf("Mark with closed client: got err=nil, want non-nil")
	}
	if first {
		t.Errorf("Mark with closed client: got firstTime=true; error path should not claim success")
	}
}

// TestStore_SatisfiesInterface is the runtime sibling to the
// compile-time `var _ idempotency.Store = (*Store)(nil)` in
// redisstore.go. Pins constructor's return type against the
// interface so a future signature change surfaces here as a smoke
// test that uses the interface method.
func TestStore_SatisfiesInterface(t *testing.T) {
	s, _, _ := newTestStore(t)

	var iface idempotency.Store = s
	first, err := iface.Mark(context.Background(), "smoke", time.Hour)
	if err != nil {
		t.Fatalf("smoke Mark via interface: %v", err)
	}
	if !first {
		t.Errorf("smoke Mark via interface: got firstTime=false, want true")
	}
}

// TestStore_SubSecondTTL_UsesPXNotRoundedEX is the regression test for
// issue #2011. The previous docstring incorrectly claimed that sub-second
// TTLs were rounded up to the nearest whole second via Redis EX. In
// go-redis v9, SetNX selects between EX (whole-second multiples ≥1s) and
// PX (millisecond precision) via its usePrecise heuristic:
// usePrecise(dur) = dur < time.Second || dur%time.Second != 0.
//
// This test verifies the ACTUAL behavior:
//  1. A 500ms TTL produces a ~500ms key — NOT rounded up to 1 second.
//  2. A non-whole-second TTL (e.g. 1500ms) also uses PX.
//  3. A whole-second TTL (e.g. 2s) uses EX and produces a ~2s key.
//
// miniredis records PX (millisecond) TTLs at millisecond resolution, so
// we can observe the sub-second value directly via mr.TTL.
func TestStore_SubSecondTTL_UsesPXNotRoundedEX(t *testing.T) {
	// Sub-second: 500ms → PX 500 → should be < 1s in miniredis.
	t.Run("500ms_stays_sub_second", func(t *testing.T) {
		s, mr, _ := newTestStore(t)
		if _, err := s.Mark(context.Background(), "k1", 500*time.Millisecond); err != nil {
			t.Fatalf("Mark: %v", err)
		}
		got := mr.TTL("idem:k1")
		if got <= 0 {
			t.Errorf("TTL = %v, want > 0 (must be set with some TTL)", got)
		}
		if got >= time.Second {
			t.Errorf("TTL = %v, want < 1s (go-redis v9 uses PX for sub-second, does NOT round up to EX)", got)
		}
	})

	// Non-whole-second: 1500ms → PX 1500 → should be between 1s and 2s.
	t.Run("1500ms_non_whole_second_uses_px", func(t *testing.T) {
		s, mr, _ := newTestStore(t)
		if _, err := s.Mark(context.Background(), "k1", 1500*time.Millisecond); err != nil {
			t.Fatalf("Mark: %v", err)
		}
		got := mr.TTL("idem:k1")
		if got <= time.Second || got > 2*time.Second {
			t.Errorf("TTL = %v, want (1s, 2s] (1500ms uses PX, not rounded to 2s EX)", got)
		}
	})

	// Whole second: 2s → EX 2 → should be ~2s.
	t.Run("2s_whole_second_uses_ex", func(t *testing.T) {
		s, mr, _ := newTestStore(t)
		if _, err := s.Mark(context.Background(), "k1", 2*time.Second); err != nil {
			t.Fatalf("Mark: %v", err)
		}
		got := mr.TTL("idem:k1")
		if got <= 0 || got > 2*time.Second {
			t.Errorf("TTL = %v, want (0s, 2s] (whole-second uses EX)", got)
		}
	})
}

// TestStore_Unmark_ReleasesKey pins the Releaser.Unmark contract:
// after Unmark, a subsequent Mark on the same key returns
// firstTime=true again (key removed from Redis).
func TestStore_Unmark_ReleasesKey(t *testing.T) {
	s, mr, _ := newTestStore(t)

	if _, err := s.Mark(context.Background(), "k1", time.Hour); err != nil {
		t.Fatalf("Mark: %v", err)
	}
	if !mr.Exists("idem:k1") {
		t.Fatal("expected key to exist before Unmark")
	}

	if err := s.Unmark(context.Background(), "k1"); err != nil {
		t.Fatalf("Unmark: %v", err)
	}
	if mr.Exists("idem:k1") {
		t.Errorf("key idem:k1 must not exist after Unmark; keys=%v", mr.Keys())
	}

	// Re-Mark: must return firstTime=true.
	first, err := s.Mark(context.Background(), "k1", time.Hour)
	if err != nil {
		t.Fatalf("Mark after Unmark: %v", err)
	}
	if !first {
		t.Errorf("Mark after Unmark: got firstTime=false, want true")
	}
}

// TestStore_Unmark_AbsentKeyIsNoOp asserts that Unmark on a key
// that was never marked (or already expired) is not an error.
func TestStore_Unmark_AbsentKeyIsNoOp(t *testing.T) {
	s, _, _ := newTestStore(t)
	if err := s.Unmark(context.Background(), "nonexistent"); err != nil {
		t.Errorf("Unmark of absent key: got err %v, want nil (no-op)", err)
	}
}

// TestStore_Unmark_RespectsKeyPrefix verifies that Unmark applies
// the same prefix as Mark, so custom-prefixed stores correctly
// target the right Redis key.
func TestStore_Unmark_RespectsKeyPrefix(t *testing.T) {
	s, mr, _ := newTestStore(t, redisstore.WithKeyPrefix("tenant:"))

	if _, err := s.Mark(context.Background(), "k1", time.Hour); err != nil {
		t.Fatalf("Mark: %v", err)
	}
	if !mr.Exists("tenant:k1") {
		t.Fatal("expected tenant:k1 to exist")
	}

	if err := s.Unmark(context.Background(), "k1"); err != nil {
		t.Fatalf("Unmark: %v", err)
	}
	if mr.Exists("tenant:k1") {
		t.Errorf("tenant:k1 must not exist after Unmark; keys=%v", mr.Keys())
	}
}

// TestStore_Unmark_CancelledCtxStillReleasesKey is the regression test
// for the bug where Unmark returned early on ctx.Err()!=nil, leaving
// the idempotency key marked for the full TTL. The fix scenario is the
// 5xx / deadline case: the handler ctx is already Done when Unmark is
// called from the transient-failure release path, but the key MUST still
// be released so the client's same-key retry within TTL re-executes
// the handler rather than receiving a spurious 409 / AlreadyExists.
//
// After the fix, Unmark uses a detached (background + timeout) ctx for
// the DEL, so the caller's cancelled ctx doesn't prevent the release.
// The method should return nil (not the caller's ctx error).
func TestStore_Unmark_CancelledCtxStillReleasesKey(t *testing.T) {
	s, mr, _ := newTestStore(t)
	if _, err := s.Mark(context.Background(), "k1", time.Hour); err != nil {
		t.Fatalf("Mark: %v", err)
	}
	if !mr.Exists("idem:k1") {
		t.Fatal("key must exist before Unmark")
	}

	// Simulate a cancelled request ctx — the exact scenario that was broken.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := s.Unmark(ctx, "k1")
	// Unmark on a cancelled ctx must NOT fail — the release MUST happen.
	if err != nil {
		t.Errorf("Unmark with cancelled ctx: got err=%v, want nil (release must succeed)", err)
	}
	// The key must be gone — this is the whole point of the fix.
	if mr.Exists("idem:k1") {
		t.Errorf("key idem:k1 still exists after Unmark with cancelled ctx; release failed")
	}

	// Confirm re-Mark now returns firstTime=true (key is free for retry).
	first, err := s.Mark(context.Background(), "k1", time.Hour)
	if err != nil {
		t.Fatalf("re-Mark after cancelled-ctx Unmark: %v", err)
	}
	if !first {
		t.Errorf("re-Mark after cancelled-ctx Unmark: got firstTime=false, want true (key should be free)")
	}
}

// TestStore_SatisfiesReleaser is the runtime sibling to the
// compile-time var _ idempotency.Releaser = (*Store)(nil) check.
// Pins constructor's return type against the Releaser interface.
func TestStore_SatisfiesReleaser(t *testing.T) {
	s, _, _ := newTestStore(t)

	var rel idempotency.Releaser = s
	if _, err := s.Mark(context.Background(), "smoke", time.Hour); err != nil {
		t.Fatalf("Mark: %v", err)
	}
	if err := rel.Unmark(context.Background(), "smoke"); err != nil {
		t.Fatalf("Unmark via Releaser interface: %v", err)
	}
}

// TestNew_NilClientPanics is the regression test for issue #2787.
// New(nil) previously stored a nil client without any guard; Mark and
// Unmark then panicked at the nil-interface method call site with an
// opaque runtime error. After the fix, New panics immediately with a
// descriptive message so operators learn about the misconfiguration at
// construction time — the point where they have a useful stack trace —
// rather than from a buried nil-deref inside middleware or an eventbus
// consumer.
func TestNew_NilClientPanics(t *testing.T) {
	defer func() {
		r := recover()
		if r == nil {
			t.Error("New(nil) did not panic; want a panic with a descriptive message")
			return
		}
		msg, ok := r.(string)
		if !ok {
			t.Errorf("New(nil) panic value is not a string: %T %v", r, r)
			return
		}
		const want = "redisstore.New: client must not be nil"
		if msg != want {
			t.Errorf("New(nil) panic message = %q, want %q", msg, want)
		}
	}()
	redisstore.New(nil)
}
