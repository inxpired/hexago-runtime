package redisstore_test

// Regression test for issue #3989 (redisstore side): the redis-backed
// [idempotency.Releaser.Unmark] is a blind DEL-by-key with no ownership
// check, so a stale/late release call can clobber an ACTIVE recording
// held by a different logical holder. The design property under test:
// a non-owner UnmarkFenced call (one presenting a superseded fencing
// token) must NOT release an active mark held by a different, current
// holder -- mirrors the MemoryStore-side regression in
// idempotency_3989_test.go, exercised here against a real Redis
// protocol (miniredis) to pin the Lua compare-and-delete script.

import (
	"context"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/idempotency"
	"github.com/inxpired/hexago-runtime/idempotency/redisstore"
)

// TestStore_UnmarkFenced_StaleTokenDoesNotReleaseActiveMark reproduces
// the #3989 sequence: holder A marks a key with a short TTL; A's
// recording lapses while A is still in-flight; a legitimate retry --
// holder B -- marks the same key fresh and becomes the current holder;
// A's stale/late release (presenting A's now-superseded token) must be
// a no-op -- B's active mark must survive.
func TestStore_UnmarkFenced_StaleTokenDoesNotReleaseActiveMark(t *testing.T) {
	s, mr, _ := newTestStore(t)
	ctx := context.Background()

	firstA, tokenA, err := s.MarkFenced(ctx, "k1", 100*time.Millisecond)
	if err != nil {
		t.Fatalf("A's MarkFenced: %v", err)
	}
	if !firstA {
		t.Fatal("A's MarkFenced should report firstTime=true")
	}

	// A's recording lapses (TTL elapses) while A is still in-flight.
	mr.FastForward(time.Second)

	firstB, tokenB, err := s.MarkFenced(ctx, "k1", time.Hour)
	if err != nil {
		t.Fatalf("B's MarkFenced: %v", err)
	}
	if !firstB {
		t.Fatal("B's MarkFenced should report firstTime=true (A's recording had expired)")
	}
	if tokenA == tokenB {
		t.Fatal("A and B tokens must differ")
	}

	// A's stale/late release fires, presenting A's ORIGINAL (superseded)
	// token. Design property: this must be a no-op.
	if err := s.UnmarkFenced(ctx, "k1", tokenA); err != nil {
		t.Fatalf("A's stale UnmarkFenced: %v", err)
	}

	// Prove B's mark is STILL active in Redis.
	if !mr.Exists("idem:k1") {
		t.Fatal("A's stale UnmarkFenced deleted the Redis key outright -- B's active mark must survive")
	}
	firstThird, _, err := s.MarkFenced(ctx, "k1", time.Hour)
	if err != nil {
		t.Fatalf("third MarkFenced: %v", err)
	}
	if firstThird {
		t.Error("A's stale UnmarkFenced (superseded token) cleared B's active mark -- " +
			"issue #3989: fencing must reject a non-owner release")
	}

	// Sanity: B's OWN UnmarkFenced call (the correct, current token) DOES
	// release.
	if err := s.UnmarkFenced(ctx, "k1", tokenB); err != nil {
		t.Fatalf("B's UnmarkFenced: %v", err)
	}
	if mr.Exists("idem:k1") {
		t.Error("B's own UnmarkFenced (matching token) should have deleted the Redis key")
	}
}

// TestStore_UnmarkFenced_EmptyTokenNeverMatches asserts UnmarkFenced
// rejects an empty token before ever touching Redis -- it must not
// clobber a key whose value happens to be empty or match by accident.
func TestStore_UnmarkFenced_EmptyTokenNeverMatches(t *testing.T) {
	s, mr, _ := newTestStore(t)
	ctx := context.Background()

	if _, _, err := s.MarkFenced(ctx, "k1", time.Hour); err != nil {
		t.Fatalf("MarkFenced: %v", err)
	}
	if err := s.UnmarkFenced(ctx, "k1", ""); err != nil {
		t.Fatalf("UnmarkFenced with empty token: %v", err)
	}
	if !mr.Exists("idem:k1") {
		t.Error("UnmarkFenced(\"\") deleted the key; empty token must never match")
	}
}

// TestStore_UnmarkFenced_AbsentKeyIsNoOp mirrors the plain Unmark
// contract: releasing a key that was never marked is not an error.
func TestStore_UnmarkFenced_AbsentKeyIsNoOp(t *testing.T) {
	s, _, _ := newTestStore(t)
	if err := s.UnmarkFenced(context.Background(), "nonexistent", "some-token"); err != nil {
		t.Errorf("UnmarkFenced of absent key: got err %v, want nil (no-op)", err)
	}
}

// TestStore_SatisfiesFencer is the runtime sibling to the compile-time
// `var _ idempotency.Fencer = (*Store)(nil)` check in redisstore.go.
func TestStore_SatisfiesFencer(t *testing.T) {
	s, _, _ := newTestStore(t)

	var f idempotency.Fencer = s
	first, token, err := f.MarkFenced(context.Background(), "smoke", time.Hour)
	if err != nil {
		t.Fatalf("smoke MarkFenced via interface: %v", err)
	}
	if !first {
		t.Fatal("smoke MarkFenced via interface: got firstTime=false, want true")
	}
	if err := f.UnmarkFenced(context.Background(), "smoke", token); err != nil {
		t.Fatalf("smoke UnmarkFenced via interface: %v", err)
	}
}

// TestStore_MarkFenced_RespectsKeyPrefix verifies MarkFenced applies the
// configured key prefix, same as plain Mark.
func TestStore_MarkFenced_RespectsKeyPrefix(t *testing.T) {
	s, mr, _ := newTestStore(t, redisstore.WithKeyPrefix("tenant:"))

	if _, _, err := s.MarkFenced(context.Background(), "k1", time.Hour); err != nil {
		t.Fatalf("MarkFenced: %v", err)
	}
	if !mr.Exists("tenant:k1") {
		t.Errorf("expected tenant:k1 in miniredis; keys=%v", mr.Keys())
	}
}

// TestStore_MarkFenced_CtxCancelledReturnsErr mirrors Mark's
// cancellation contract: an already-cancelled ctx returns ctx.Err()
// without contacting Redis.
func TestStore_MarkFenced_CtxCancelledReturnsErr(t *testing.T) {
	s, mr, _ := newTestStore(t)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	first, token, err := s.MarkFenced(ctx, "k1", time.Hour)
	if err == nil {
		t.Error("MarkFenced with cancelled ctx: got err=nil, want non-nil")
	}
	if first {
		t.Error("MarkFenced with cancelled ctx: got firstTime=true; should not record on error path")
	}
	if token != "" {
		t.Errorf("MarkFenced with cancelled ctx: got token=%q, want empty", token)
	}
	if mr.Exists("idem:k1") {
		t.Error("cancelled-ctx MarkFenced wrote idem:k1 to Redis")
	}
}
