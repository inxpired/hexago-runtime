package idempotency

// replay_followups_5614_test.go — #5614 (H1 follow-ups):
//
//   - budget headroom: principals that already hold live records cannot
//     together use the last perPrincipal share of the total, so a principal
//     with no live record still gets its first response recorded;
//   - WithReplayPrincipalErrorHook reports a failing replay-principal
//     extractor, once per failure, without changing what the request gets.

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/inxpired/hexago-runtime/authn"
)

// --- budget headroom ------------------------------------------------------

// fillGreedy round-robins small charges over principals until a full round
// charges nothing, as N busy principals saturating the budget would.
func fillGreedy(b *replayBudget, principals []string, size int) {
	for {
		progressed := false
		for _, p := range principals {
			if b.reserve(p, size, time.Hour) != nil {
				progressed = true
			}
		}
		if !progressed {
			return
		}
	}
}

// TestReplayBudget_NewPrincipalIsNotStarvedByNExistingOnes_5614 is the
// N+1 case: total/perPrincipal = 4 principals that each keep charging
// until refused cannot use the whole total; the 5th principal's first
// charge, up to a full share, still fits.
func TestReplayBudget_NewPrincipalIsNotStarvedByNExistingOnes_5614(t *testing.T) {
	t.Parallel()
	const total, share = 4000, 1000
	b := newReplayBudget(total, share, time.Now)
	fillGreedy(b, []string{"p0", "p1", "p2", "p3"}, 244) // 500 bytes with overhead

	if b.used > total-share {
		t.Fatalf("4 established principals hold %d of %d; want at most %d (one share kept free)", b.used, total, total-share)
	}
	// A new principal's first charge: a full share fits.
	c := b.reserve("late", share-replayChargeOverhead, time.Hour)
	if c == nil {
		t.Fatalf("the 5th principal's first charge was refused with %d of %d used", b.used, total)
		return
	}
	if b.used > total {
		t.Fatalf("used %d exceeds the total %d", b.used, total)
	}
	// It is still only one share: its second charge past perPrincipal and
	// anything past the total is refused.
	if b.reserve("late", 1, time.Hour) != nil {
		t.Error("the new principal exceeded its own share")
	}
	for _, p := range []string{"p0", "p1", "p2", "p3"} {
		if b.usage[p] != nil && b.usage[p].bytes > share {
			t.Errorf("%s holds %d, above its share %d", p, b.usage[p].bytes, share)
		}
	}
}

// TestReplayBudget_HeadroomRefillsOnExpiryAndIsPerShare_5614: once the
// held-back share is used, the next newcomer waits for expiry like any
// other principal (the total stays a hard bound), and released bytes make
// the headroom available again.
func TestReplayBudget_HeadroomRefillsOnExpiryAndIsPerShare_5614(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_800_000_000, 0)
	b := newReplayBudget(2000, 1000, func() time.Time { return now })
	if b.reserve("a", 744, time.Minute) == nil { // 1000
		t.Fatal("a refused on an empty budget")
		return
	}
	// a is established: it may not take the held-back share.
	if b.reserve("a", 1, time.Minute) != nil {
		t.Error("a exceeded its share")
	}
	if b.reserve("b", 744, time.Minute) == nil { // newcomer uses the headroom
		t.Fatal("b (new principal) refused although a full share is free")
		return
	}
	if b.reserve("c", 1, time.Minute) != nil {
		t.Fatal("total exceeded")
	}
	now = now.Add(2 * time.Minute)
	if b.reserve("c", 744, time.Minute) == nil {
		t.Error("c refused after every record expired")
	}
}

// TestReplayBudget_NoHeadroomWhenTotalBelowTwoShares_5614: a budget that
// cannot hold two shares keeps the pre-#5614 rule, so a lone principal
// can still use the whole of a total == perPrincipal budget.
func TestReplayBudget_NoHeadroomWhenTotalBelowTwoShares_5614(t *testing.T) {
	t.Parallel()
	b := newReplayBudget(1000, 1000, time.Now)
	for i := range 4 {
		if b.reserve("solo", 244, time.Hour) == nil { // 500
			if i < 2 {
				t.Fatalf("charge %d of a lone principal refused with %d of 1000 used", i, b.used)
			}
		}
	}
	if b.used != 1000 {
		t.Errorf("lone principal holds %d, want the full 1000", b.used)
	}
	b = newReplayBudget(1500, 1000, time.Now)
	first, second := b.reserve("a", 244, time.Hour), b.reserve("a", 244, time.Hour)
	if first == nil || second == nil || b.used != 1000 {
		t.Errorf("total 1500 / share 1000: a lone principal should reach its full share, got %d", b.used)
	}
}

// TestReplayBudget_LimitForIsOverflowSafeAtTheInt64Edges_5614: limitFor
// must not compute 2*perPrincipal, which wraps negative for
// perPrincipal >= 2^62, skips the no-headroom branch and leaves an
// established principal a limit of total - perPrincipal (0 for an
// "unbounded" MaxInt64 pair), so every second record was refused.
func TestReplayBudget_LimitForIsOverflowSafeAtTheInt64Edges_5614(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		total, per, wantLimit int64
	}{
		{math.MaxInt64, math.MaxInt64, math.MaxInt64},       // no room for two shares
		{1 << 62, 1 << 62, 1 << 62},                         // no room for two shares
		{math.MaxInt64, 1 << 62, math.MaxInt64},             // 2*per = 2^63 > total: no headroom
		{math.MaxInt64, 1 << 61, math.MaxInt64 - (1 << 61)}, // room for two shares: hold one back
		{1 << 62, 1 << 61, 1 << 61},                         // exactly two shares: hold one back
	} {
		t.Run(fmt.Sprintf("total=%d/per=%d", tc.total, tc.per), func(t *testing.T) {
			b := newReplayBudget(tc.total, tc.per, time.Now)
			if got := b.limitFor(0); got != tc.total {
				t.Errorf("limitFor(0) = %d; want the total %d for a new principal", got, tc.total)
			}
			if got := b.limitFor(1); got != tc.wantLimit {
				t.Errorf("limitFor(1) = %d; want %d", got, tc.wantLimit)
			}
			if b.reserve("alice", 100, time.Hour) == nil {
				t.Fatal("first charge refused")
				return
			}
			if b.reserve("alice", 100, time.Hour) == nil {
				t.Errorf("second charge refused with %d used (limitFor=%d)", b.used, b.limitFor(1))
			}
		})
	}
}

// TestHTTPMiddleware_UnboundedReplayBudgetKeepsReplaying_5614 is the
// end-to-end form: WithReplayBudget(MaxInt64, MaxInt64), meant as "no
// practical cap", must record every response, so alice's retry of her
// second request is replayed instead of answered 409.
func TestHTTPMiddleware_UnboundedReplayBudgetKeepsReplaying_5614(t *testing.T) {
	frozenReplayBudget(t)
	h := HTTPMiddleware(NewMemoryStore(), time.Hour, WithReplayBudget(math.MaxInt64, math.MaxInt64))(http.HandlerFunc(kibBodyHandler))
	for _, k := range []string{"k1", "k2"} {
		if rec := doIdemAs(h, "alice", http.MethodPost, "/orders", k); rec.Code != http.StatusCreated {
			t.Fatalf("alice %s = %d", k, rec.Code)
		}
	}
	for _, k := range []string{"k1", "k2"} {
		if rec := doIdemAs(h, "alice", http.MethodPost, "/orders", k); rec.Code != http.StatusCreated || rec.Header().Get(HTTPReplayedHeader) != "true" {
			t.Errorf("alice retry %s = %d replayed=%q; want the replay", k, rec.Code, rec.Header().Get(HTTPReplayedHeader))
		}
	}
}

// TestHTTPMiddleware_NewUserRecordedWhenOthersFillTheBudget_5614 is the
// end-to-end N+1 negative: two users keep recording until the budget
// refuses; a third user's response is still recorded, replayed to that user
// only, and no user receives another's response.
func TestHTTPMiddleware_NewUserRecordedWhenOthersFillTheBudget_5614(t *testing.T) {
	frozenReplayBudget(t)
	h := HTTPMiddleware(NewMemoryStore(), time.Hour, WithReplayBudget(8<<10, 4<<10))(http.HandlerFunc(kibBodyHandler))
	for _, k := range []string{"1", "2", "3"} {
		for _, u := range []string{"alice", "bob"} {
			if rec := doIdemAs(h, u, http.MethodPost, "/orders", u+"-"+k); rec.Code != http.StatusCreated {
				t.Fatalf("%s %s = %d", u, k, rec.Code)
			}
		}
	}
	if rec := doIdemAs(h, "carol", http.MethodPost, "/orders", "carol-1"); rec.Code != http.StatusCreated {
		t.Fatalf("carol = %d", rec.Code)
	}
	if rec := doIdemAs(h, "carol", http.MethodPost, "/orders", "carol-1"); rec.Header().Get(HTTPReplayedHeader) != "true" || rec.Code != http.StatusCreated {
		t.Errorf("carol's retry = %d replayed=%q; want her response replayed although alice and bob filled the budget", rec.Code, rec.Header().Get(HTTPReplayedHeader))
	}
	// Cross-principal negatives: alice and bob presenting carol's key run
	// their own request (their keys are user-scoped) and never receive hers.
	for _, u := range []string{"alice", "bob"} {
		rec := doIdemAs(h, u, http.MethodPost, "/orders", "carol-1")
		if rec.Header().Get(HTTPReplayedHeader) == "true" && rec.Body.String()[:6] == "carol:" {
			t.Errorf("%s received carol's recorded response", u)
		}
	}
	// And carol never receives alice's.
	if rec := doIdemAs(h, "carol", http.MethodPost, "/orders", "alice-1"); rec.Header().Get(HTTPReplayedHeader) == "true" {
		t.Errorf("carol was replayed a response for alice's key: %q", rec.Body.String())
	}
}

// --- extractor error hook --------------------------------------------------

type hookCall struct {
	err error
}

// recordingHook returns a hook and the calls it saw.
func recordingHook() (func(context.Context, error), *[]hookCall, *atomic.Int32) {
	var calls []hookCall
	var n atomic.Int32
	return func(_ context.Context, err error) {
		n.Add(1)
		calls = append(calls, hookCall{err: err})
	}, &calls, &n
}

var errBrokenExtractor = errors.New("principal lookup failed")

func TestHTTPMiddleware_ReplayPrincipalErrorHookCalledOncePerFailure_5614(t *testing.T) {
	t.Parallel()
	hook, calls, n := recordingHook()
	failing := func(context.Context) (string, error) { return "svc-a", errBrokenExtractor }
	store := NewMemoryStore()
	h := asCaller("svc-a", HTTPMiddleware(store, time.Hour, WithReplayPrincipal(failing), WithReplayPrincipalErrorHook(hook))(secretForCaller(map[string]int{})))

	first := doIdem(h, http.MethodPost, "/internal/settle", "k-1")
	if first.Code != http.StatusCreated {
		t.Fatalf("first = %d; the failure must not change what the request gets", first.Code)
	}
	if n.Load() != 1 || !errors.Is((*calls)[0].err, errBrokenExtractor) {
		t.Fatalf("hook calls = %d (%v); want exactly one carrying the extractor's error", n.Load(), *calls)
	}
	// The retry is a request of its own: one more failure, one more call,
	// and still the fail-closed 409 with no leaked response.
	assertNoLeak(t, doIdem(h, http.MethodPost, "/internal/settle", "k-1"), "secret-of-svc-a")
	if n.Load() != 2 {
		t.Errorf("hook calls after the retry = %d, want 2", n.Load())
	}
}

func TestHTTPMiddleware_ReplayPrincipalErrorHookQuietWhenNoFailure_5614(t *testing.T) {
	t.Parallel()
	hook, _, n := recordingHook()
	empty := func(context.Context) (string, error) { return "", nil }
	h := asCaller("svc-a", HTTPMiddleware(NewMemoryStore(), time.Hour, WithReplayPrincipal(empty), WithReplayPrincipalErrorHook(hook))(secretForCaller(map[string]int{})))
	_ = doIdem(h, http.MethodPost, "/internal/settle", "k-1")
	ok := HTTPMiddleware(NewMemoryStore(), time.Hour, WithReplayPrincipal(callerPrincipal), WithReplayPrincipalErrorHook(hook))(secretForCaller(map[string]int{}))
	_ = doIdem(asCaller("svc-a", ok), http.MethodPost, "/internal/settle", "k-2")
	// A request that has a user never consults the extractor.
	failing := func(context.Context) (string, error) { return "", errBrokenExtractor }
	withUser := HTTPMiddleware(NewMemoryStore(), time.Hour, WithReplayPrincipal(failing), WithReplayPrincipalErrorHook(hook))(http.HandlerFunc(kibBodyHandler))
	_ = doIdemAs(withUser, "alice", http.MethodPost, "/orders", "k-3")
	if n.Load() != 0 {
		t.Errorf("hook called %d time(s) with no extractor failure", n.Load())
	}
	// Without the extractor option the hook has nothing to report, and a
	// nil hook is the same as none.
	_ = doIdem(HTTPMiddleware(NewMemoryStore(), time.Hour, WithReplayPrincipalErrorHook(hook))(secretForCaller(map[string]int{})), http.MethodPost, "/x", "k-4")
	nilHook := HTTPMiddleware(NewMemoryStore(), time.Hour, WithReplayPrincipal(failing), WithReplayPrincipalErrorHook(nil))(secretForCaller(map[string]int{}))
	if rec := doIdem(nilHook, http.MethodPost, "/x", "k-5"); rec.Code != http.StatusCreated {
		t.Errorf("nil hook: %d", rec.Code)
	}
	if n.Load() != 0 {
		t.Errorf("hook called %d time(s) unexpectedly", n.Load())
	}
}

func TestUnaryServerInterceptor_ReplayPrincipalErrorHookCalledOncePerFailure_5614(t *testing.T) {
	t.Parallel()
	hook, calls, n := recordingHook()
	failing := func(context.Context) (string, error) { return "svc-a", errBrokenExtractor }
	server := UnaryServerInterceptor(NewMemoryStore(), time.Hour, WithReplayPrincipal(failing), WithReplayPrincipalErrorHook(hook))
	var ran atomic.Int32
	h := func(context.Context, any) (any, error) { ran.Add(1); return wrapperspb.String("secret"), nil }

	if err := callerlessUnary(server, h, GRPCMetadataKey, "k-1"); err != nil {
		t.Fatalf("first = %v; the failure must not change what the call gets", err)
	}
	if n.Load() != 1 || !errors.Is((*calls)[0].err, errBrokenExtractor) {
		t.Fatalf("hook calls = %d (%v); want exactly one carrying the extractor's error", n.Load(), *calls)
	}
	if err := callerlessUnary(server, h, GRPCMetadataKey, "k-1"); status.Code(err) != codes.AlreadyExists || ran.Load() != 1 {
		t.Errorf("retry = %v (ran %d); want the fail-closed AlreadyExists and no re-run", err, ran.Load())
	}
	if n.Load() != 2 {
		t.Errorf("hook calls after the retry = %d, want 2", n.Load())
	}
}

func TestUnaryServerInterceptor_ReplayPrincipalErrorHookSkippedForBoundCalls_5614(t *testing.T) {
	t.Parallel()
	hook, _, n := recordingHook()
	failing := func(context.Context) (string, error) { return "", errBrokenExtractor }
	server := UnaryServerInterceptor(NewMemoryStore(), time.Hour, WithReplayPrincipal(failing), WithReplayPrincipalErrorHook(hook))
	h := func(context.Context, any) (any, error) { return wrapperspb.String("ok"), nil }
	for i := range 2 {
		ctx := metadata.NewIncomingContext(authn.WithUserID(context.Background(), "u1"), metadata.Pairs(GRPCMetadataKey, fmt.Sprintf("k-%d", i)))
		if _, err := server(ctx, wrapperspb.String("x"), &grpc.UnaryServerInfo{FullMethod: protoUpperMethod}, h); err != nil {
			t.Fatal(err)
		}
	}
	if n.Load() != 0 {
		t.Errorf("hook called %d time(s) for calls bound to an authenticated user", n.Load())
	}
}
