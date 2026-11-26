package idempotency

// Regression tests for issue #3989: [Releaser.Unmark] is a blind
// delete-by-key with no ownership/fencing token, so a stale or late
// release call can clobber an ACTIVE mark held by a different logical
// holder. The design property under test: a non-owner Unmark (one
// presenting a superseded fencing token) must NOT release an active
// mark held by a different, current holder.
//
// Mechanism reproduced (from the filed defect): holder A Marks key K;
// A's recording lapses (TTL elapses) while A is still in-flight; a
// legitimate retry -- holder B -- Marks K fresh (firstTime=true) and
// begins its own processing; A's stale/late Unmark(K) call then fires
// and, before this fix, blindly deleted B's still-active recording. A
// third delivery would then also Mark K and run concurrently with B,
// defeating the single-inner-invocation guarantee Mark exists to
// provide.

import (
	"context"
	"testing"
	"time"
)

// TestMemoryStore_UnmarkFenced_StaleTokenDoesNotReleaseActiveMark pins
// the core design property at the Store layer: presenting a superseded
// holder's token to UnmarkFenced must be a no-op when a different holder
// currently owns the key -- the active mark must survive.
func TestMemoryStore_UnmarkFenced_StaleTokenDoesNotReleaseActiveMark(t *testing.T) {
	now := time.Unix(0, 0)
	s := MemoryStoreWithClock(func() time.Time { return now })
	ctx := context.Background()

	// Holder A marks the key with a short TTL.
	firstA, tokenA, err := s.MarkFenced(ctx, "k1", 100*time.Millisecond)
	if err != nil {
		t.Fatalf("A's MarkFenced: %v", err)
	}
	if !firstA {
		t.Fatal("A's MarkFenced should report firstTime=true")
	}

	// A's recording lapses (TTL elapses) while A is still in-flight -- the
	// exact race in issue #3989's mechanism.
	now = now.Add(101 * time.Millisecond)

	// A legitimate retry -- holder B -- marks the SAME key fresh. Because
	// A's recording has expired, B correctly observes firstTime=true and
	// is issued its OWN token; B is now the current holder.
	firstB, tokenB, err := s.MarkFenced(ctx, "k1", time.Hour)
	if err != nil {
		t.Fatalf("B's MarkFenced: %v", err)
	}
	if !firstB {
		t.Fatal("B's MarkFenced should report firstTime=true (A's recording had expired)")
	}
	if tokenA == tokenB {
		t.Fatal("A and B tokens must differ -- MarkFenced must issue a fresh token per successful call")
	}

	// A's stale/late release now fires, presenting A's ORIGINAL
	// (superseded) token. Design property: this must be a no-op -- B's
	// active mark must survive untouched.
	if err := s.UnmarkFenced(ctx, "k1", tokenA); err != nil {
		t.Fatalf("A's stale UnmarkFenced: %v", err)
	}

	// Prove B's mark is STILL active: a third delivery marking the same
	// key must observe firstTime=false (duplicate) -- NOT true, which
	// would mean A's stale release wrongly cleared B's active recording,
	// letting a third concurrent invocation slip past Mark's
	// single-inner-invocation guarantee (issue #3989).
	firstThird, _, err := s.MarkFenced(ctx, "k1", time.Hour)
	if err != nil {
		t.Fatalf("third MarkFenced: %v", err)
	}
	if firstThird {
		t.Error("A's stale Unmark (superseded token) cleared B's active mark -- " +
			"issue #3989: fencing must reject a non-owner release")
	}

	// Sanity / contrast: B's OWN UnmarkFenced call (the CORRECT, current
	// token) DOES release -- fencing rejects only mismatched tokens, not
	// every release.
	if err := s.UnmarkFenced(ctx, "k1", tokenB); err != nil {
		t.Fatalf("B's UnmarkFenced: %v", err)
	}
	firstAfterB, _, err := s.MarkFenced(ctx, "k1", time.Hour)
	if err != nil {
		t.Fatalf("post-B-release MarkFenced: %v", err)
	}
	if !firstAfterB {
		t.Error("B's own UnmarkFenced (matching token) should have released the key")
	}
}

// TestMemoryStore_UnmarkFenced_EmptyTokenNeverMatches asserts that an
// empty token is always a no-op, even against an entry written by the
// plain (unfenced) Mark -- which stores an empty token internally. This
// guards the boundary between the two contracts: a caller that
// accidentally calls UnmarkFenced with a zero-value token must never
// release an entry it doesn't actually own the token for.
func TestMemoryStore_UnmarkFenced_EmptyTokenNeverMatches(t *testing.T) {
	s := NewMemoryStore()
	ctx := context.Background()

	first, err := s.Mark(ctx, "k1", time.Hour) // plain Mark -- stores token=""
	if err != nil {
		t.Fatalf("Mark: %v", err)
	}
	if !first {
		t.Fatal("first Mark should report firstTime=true")
	}

	if err := s.UnmarkFenced(ctx, "k1", ""); err != nil {
		t.Fatalf("UnmarkFenced with empty token: %v", err)
	}

	// The entry must still be marked -- empty token must not match.
	firstAfter, err := s.Mark(ctx, "k1", time.Hour)
	if err != nil {
		t.Fatalf("Mark after empty-token UnmarkFenced: %v", err)
	}
	if firstAfter {
		t.Error("UnmarkFenced(\"\") released an entry written by plain Mark; empty token must never match")
	}
}

// TestMemoryStore_UnmarkFenced_AbsentKeyIsNoOp mirrors the unfenced
// Unmark contract: releasing a key that was never marked (or already
// evicted) must not error.
func TestMemoryStore_UnmarkFenced_AbsentKeyIsNoOp(t *testing.T) {
	s := NewMemoryStore()
	if err := s.UnmarkFenced(context.Background(), "nonexistent", "some-token"); err != nil {
		t.Errorf("UnmarkFenced of absent key: got err %v, want nil (no-op)", err)
	}
}

// TestFencer_InterfaceContractRuntime is the runtime sibling to the
// compile-time `var _ Fencer = (*MemoryStore)(nil)` check in
// idempotency.go -- pins the constructor's return type against the
// Fencer interface via an actual Mark+Unmark round trip.
func TestFencer_InterfaceContractRuntime(t *testing.T) {
	var f Fencer = NewMemoryStore()
	first, token, err := f.MarkFenced(context.Background(), "smoke", time.Hour)
	if err != nil {
		t.Fatalf("smoke MarkFenced: %v", err)
	}
	if !first {
		t.Fatal("smoke MarkFenced on fresh store: got firstTime=false, want true")
	}
	if token == "" {
		t.Error("smoke MarkFenced returned an empty token")
	}
	if err := f.UnmarkFenced(context.Background(), "smoke", token); err != nil {
		t.Fatalf("smoke UnmarkFenced: %v", err)
	}
}

// unfencedReleaserStore is a Store + Releaser test double that does NOT
// implement Fencer -- pins markKey/releaseKey's documented fallback: a
// Store that only implements the plain Releaser contract must keep
// getting the unfenced Mark/Unmark pair (no regression for custom Store
// implementations that haven't upgraded to Fencer).
type unfencedReleaserStore struct {
	entries     map[string]bool
	unmarkCalls int
	markCalls   int
}

func newUnfencedReleaserStore() *unfencedReleaserStore {
	return &unfencedReleaserStore{entries: make(map[string]bool)}
}

func (u *unfencedReleaserStore) Mark(_ context.Context, key string, _ time.Duration) (bool, error) {
	u.markCalls++
	if u.entries[key] {
		return false, nil
	}
	u.entries[key] = true
	return true, nil
}

func (u *unfencedReleaserStore) Unmark(_ context.Context, key string) error {
	u.unmarkCalls++
	delete(u.entries, key)
	return nil
}

var _ Store = (*unfencedReleaserStore)(nil)
var _ Releaser = (*unfencedReleaserStore)(nil)

// TestMarkKeyReleaseKey_FallsBackToUnfencedReleaser asserts that
// markKey/releaseKey (the shared helper used by HTTPMiddleware,
// ConsumerWrap, UnaryServerInterceptor, and StreamServerInterceptor) use
// the plain Mark/Unmark pair -- not the Fencer methods -- when the
// configured store does not implement Fencer. No behavioral regression
// for Stores that predate this fix.
func TestMarkKeyReleaseKey_FallsBackToUnfencedReleaser(t *testing.T) {
	store := newUnfencedReleaserStore()
	ctx := context.Background()

	first, token, err := markKey(ctx, store, "k1", time.Hour)
	if err != nil {
		t.Fatalf("markKey: %v", err)
	}
	if !first {
		t.Fatal("markKey: got firstTime=false, want true")
	}
	if token != "" {
		t.Errorf("markKey fallback token: got %q, want \"\" (plain Store.Mark doesn't issue tokens)", token)
	}
	if store.markCalls != 1 {
		t.Errorf("Mark call count: got %d, want 1", store.markCalls)
	}

	releaseKey(ctx, store, "k1", token)
	if store.unmarkCalls != 1 {
		t.Errorf("Unmark call count: got %d, want 1 (releaseKey must fall back to plain Releaser.Unmark)", store.unmarkCalls)
	}
	if store.entries["k1"] {
		t.Error("releaseKey did not release the key via the fallback Releaser.Unmark path")
	}
}

// TestMarkKeyReleaseKey_PrefersFencerAndRejectsStaleToken is the
// shared-helper-level sibling of
// TestMemoryStore_UnmarkFenced_StaleTokenDoesNotReleaseActiveMark: it
// exercises markKey/releaseKey directly (the exact call path every one
// of HTTPMiddleware / ConsumerWrap / UnaryServerInterceptor /
// StreamServerInterceptor uses) to confirm the fencing property holds
// through the shared helper, not just at the Store method level.
func TestMarkKeyReleaseKey_PrefersFencerAndRejectsStaleToken(t *testing.T) {
	now := time.Unix(0, 0)
	s := MemoryStoreWithClock(func() time.Time { return now })
	ctx := context.Background()

	firstA, tokenA, err := markKey(ctx, s, "k1", 100*time.Millisecond)
	if err != nil || !firstA {
		t.Fatalf("A's markKey: first=%v err=%v", firstA, err)
	}

	now = now.Add(101 * time.Millisecond) // A's recording lapses

	firstB, tokenB, err := markKey(ctx, s, "k1", time.Hour)
	if err != nil || !firstB {
		t.Fatalf("B's markKey: first=%v err=%v", firstB, err)
	}
	if tokenA == tokenB {
		t.Fatal("A and B tokens must differ")
	}

	releaseKey(ctx, s, "k1", tokenA) // A's stale release

	firstThird, _, err := markKey(ctx, s, "k1", time.Hour)
	if err != nil {
		t.Fatalf("third markKey: %v", err)
	}
	if firstThird {
		t.Error("releaseKey with A's stale token cleared B's active mark via the shared helper (issue #3989)")
	}

	releaseKey(ctx, s, "k1", tokenB) // B's own, correct release

	firstAfter, _, err := markKey(ctx, s, "k1", time.Hour)
	if err != nil {
		t.Fatalf("post-release markKey: %v", err)
	}
	if !firstAfter {
		t.Error("releaseKey with B's own token should have released the key")
	}
}
