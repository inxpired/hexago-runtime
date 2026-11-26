package idempotency

// replay_budget_test.go — the bytes a caller can make the store retain
// as replay records are bounded (#5430 follow-up from the B14 security
// review). Before #5430 a recorded key cost ~400 bytes; #5430 records the
// whole response (up to MaxReplayBodyBytes) for the TTL, and no budget
// bounded how many such records one authenticated caller could leave
// behind: fresh keys with ~1 MiB responses filled a MemoryStore until the
// process was OOM-killed, or filled Redis until every Begin failed.

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/inxpired/hexago-runtime/intersvcauth"
)

// withReplayBudget makes b the process-wide replay budget for the rest of
// the test: an HTTPMiddleware or UnaryServerInterceptor built afterwards
// captures it. Never call it from a parallel test.
func withReplayBudget(t *testing.T, b *replayBudget) {
	t.Helper()
	prev := defaultReplayBudget
	defaultReplayBudget = b
	t.Cleanup(func() { defaultReplayBudget = prev })
}

// freshReplayBudget is a production-sized budget no other test has drawn on.
func freshReplayBudget(t *testing.T) {
	t.Helper()
	withReplayBudget(t, newReplayBudget(replayBudgetTotal, replayBudgetPerPrincipal, time.Now))
}

// retainedResultBytes sums the completion payloads s holds.
func retainedResultBytes(s *MemoryStore) int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	total := 0
	for _, e := range s.entries {
		total += len(e.result)
	}
	return total
}

// TestHTTPMiddleware_RecordedReplayBytesAreBudgeted: one authenticated
// principal sending fresh keys with maximum-size responses must not make
// the store retain unbounded replay bytes. Degrading must never skip the
// completion itself: every key still dedupes, and the handler never runs
// twice for one key.
func TestHTTPMiddleware_RecordedReplayBytesAreBudgeted(t *testing.T) {
	freshReplayBudget(t)
	store := NewMemoryStore()
	body := bytes.Repeat([]byte("x"), MaxReplayBodyBytes) // at the cap: still recordable
	var calls atomic.Int32
	h := HTTPMiddleware(store, 24*time.Hour)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/octet-stream")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write(body)
	}))

	const n = 64
	for i := range n {
		if rec := doIdemAs(h, "budget-attacker", http.MethodPost, "/orders", fmt.Sprintf("k-%d", i)); rec.Code != http.StatusCreated {
			t.Fatalf("request %d: status %d", i, rec.Code)
		}
	}
	if total, budget := retainedResultBytes(store), 8<<20; total > budget {
		t.Fatalf("one principal left %d bytes of replay records across %d keys; want <= %d", total, n, budget)
	}

	replayed := 0
	for i := range n {
		rec := doIdemAs(h, "budget-attacker", http.MethodPost, "/orders", fmt.Sprintf("k-%d", i))
		switch {
		case rec.Code == http.StatusCreated && rec.Header().Get(HTTPReplayedHeader) == "true":
			replayed++
		case rec.Code == http.StatusConflict:
		default:
			t.Fatalf("retry %d: status %d (replayed=%q); want a replay or the duplicate 409", i, rec.Code, rec.Header().Get(HTTPReplayedHeader))
		}
	}
	if got := calls.Load(); got != n {
		t.Fatalf("handler ran %d times for %d keys: an over-budget completion must still complete the key", got, n)
	}
	if replayed == 0 {
		t.Fatal("no key replayed at all: the budget must leave room for real replays")
	}
}

// TestUnaryServerInterceptor_RecordedReplayBytesAreBudgeted is the gRPC
// mirror: one calling service forwarding fresh keys with large replies.
func TestUnaryServerInterceptor_RecordedReplayBytesAreBudgeted(t *testing.T) {
	freshReplayBudget(t)
	store := NewMemoryStore()
	server := UnaryServerInterceptor(store, 24*time.Hour)
	reply := wrapperspb.Bytes(make([]byte, MaxReplayBodyBytes-64))
	var calls atomic.Int32
	handler := grpc.UnaryHandler(func(context.Context, any) (any, error) {
		calls.Add(1)
		return reply, nil
	})
	call := func(i int) error {
		md := metadata.Pairs(GRPCMetadataKey, fmt.Sprintf("k-%d", i), GRPCUserScopeMetadataKey, fmt.Sprintf("scope-%d", i))
		ctx := metadata.NewIncomingContext(intersvcauth.WithCallerContext(context.Background(), "svc-budget"), md)
		_, err := server(ctx, wrapperspb.String("x"), &grpc.UnaryServerInfo{FullMethod: protoUpperMethod}, handler)
		return err
	}

	const n = 32
	for i := range n {
		if err := call(i); err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
	}
	if total, budget := retainedResultBytes(store), 8<<20; total > budget {
		t.Fatalf("one calling service left %d bytes of replay records across %d keys; want <= %d", total, n, budget)
	}
	for i := range n {
		_ = call(i) // a replay or AlreadyExists; either way not a re-run
	}
	if got := calls.Load(); got != n {
		t.Fatalf("handler ran %d times for %d keys: an over-budget completion must still complete the key", got, n)
	}
}

// TestReplayBudget_PrincipalShareTotalAndExpiry pins the accounting: a
// principal's share and the total both bound what fits, charges come
// back when their record's TTL ends (in expiry order, whatever the order
// they were taken in), and a never-expiring record is never released.
func TestReplayBudget_PrincipalShareTotalAndExpiry(t *testing.T) {
	t.Parallel()
	clk := newFakeClock()
	const share, total = 10_000, 21_000
	b := newReplayBudget(total, share, clk.now)
	payload := 4_000 - replayChargeOverhead // charges exactly 4000
	fits := func(principal string, ttl time.Duration) bool { return b.reserve(principal, payload, ttl) != nil }

	if !fits("alice", time.Hour) || !fits("alice", time.Minute) {
		t.Fatal("two charges inside alice's share were refused")
	}
	if fits("alice", time.Hour) {
		t.Fatal("a third charge (12000 > share 10000) was accepted")
	}
	// #5614: bob is new, so his first charge may use the share held back
	// for principals with no live record (total 21000 - share 10000 =
	// 11000 is all an established principal may reach together).
	if !fits("bob", time.Hour) {
		t.Fatal("bob's first charge was refused although his share is untouched")
	}
	if fits("bob", time.Hour) {
		t.Fatal("bob's second charge (16000 > 11000) took the share held back for new principals")
	}
	if !fits("carol", 0) { // never expires: 12000 -> 16000 used
		t.Fatal("carol's first charge was refused below the total")
	}
	if !fits("dave", time.Hour) { // 20000 used
		t.Fatal("dave's first charge was refused below the total")
	}
	if fits("erin", time.Hour) {
		t.Fatal("a charge past the total (24000 > 21000) was accepted")
	}

	clk.add(time.Minute) // alice's one-minute charge expires
	if !fits("erin", time.Hour) {
		t.Fatal("the total did not recover when alice's shorter-lived record expired")
	}
	clk.add(time.Hour) // every timed charge expires; carol's stays
	b.mu.Lock()
	b.releaseExpired(clk.now()) // release is lazy: it runs on the next reserve
	used, live := b.used, len(b.usage)
	b.mu.Unlock()
	if used != 4_000 || live != 1 {
		t.Fatalf("after expiry: used=%d principals=%d; want carol's never-expiring 4000 only", used, live)
	}
}

// TestHTTPMiddleware_ReplayBudgetRecoversAfterTTL: a principal that used
// up its share keeps exactly-once execution (the 409) and gets replay
// back once its earlier records expire; steady traffic must not switch
// replay off for good.
func TestHTTPMiddleware_ReplayBudgetRecoversAfterTTL(t *testing.T) {
	clk := newFakeClock()
	withReplayBudget(t, newReplayBudget(replayBudgetTotal, replayBudgetPerPrincipal, clk.now))
	store := MemoryStoreWithClock(clk.now)
	body := bytes.Repeat([]byte("y"), MaxReplayBodyBytes)
	var calls atomic.Int32
	h := HTTPMiddleware(store, time.Hour)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write(body)
	}))
	isReplay := func(key string) bool {
		rec := doIdemAs(h, "budget-user", http.MethodPost, "/orders", key)
		return rec.Code == http.StatusCreated && rec.Header().Get(HTTPReplayedHeader) == "true"
	}

	var recorded int
	for i := range 8 {
		key := fmt.Sprintf("a-%d", i)
		doIdemAs(h, "budget-user", http.MethodPost, "/orders", key)
		if isReplay(key) {
			recorded++
		}
	}
	if recorded == 0 || recorded == 8 {
		t.Fatalf("%d of 8 maximum-size responses recorded; want the share to hold some and refuse the rest", recorded)
	}
	clk.add(time.Hour + time.Second)
	doIdemAs(h, "budget-user", http.MethodPost, "/orders", "after-expiry")
	if !isReplay("after-expiry") {
		t.Fatal("no replay after every earlier record expired: the budget never recovered")
	}
	if got := calls.Load(); got != 9 {
		t.Fatalf("handler ran %d times for 9 keys", got)
	}
}
