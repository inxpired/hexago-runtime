package idempotency

// replay_budget_test.go — the bytes a caller can make the store retain
// as replay records are bounded (follow-up from the B14 security
// review). Before replay existed a recorded key cost ~400 bytes; replay records the
// whole response (up to MaxReplayBodyBytes) for the TTL, and no budget
// bounded how many such records one authenticated caller could leave
// behind: fresh keys with ~1 MiB responses filled a MemoryStore until the
// process was OOM-killed, or filled Redis until every Begin failed.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/intersvcauth"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// replay_budget_test.go — follow-up (B14a second security
// review, F3). The transports charge a recorded response to the replay
// budget BEFORE TwoPhaseStore.Complete writes it, and Complete can fail:
// ErrLeaseLost after a handler outran its lease and another request took
// the key, or a plain store error. The charge then lived for the whole TTL
// (24h in generated projects) with no record behind it, so a store blip
// during a burst of completions used up the shared total and switched
// replay off for every principal until the charges expired.

// frozenReplayBudget installs a production-sized budget whose clock never
// moves, so no charge expires during the test and `used` reads only what
// the transports charged and refunded.
func frozenReplayBudget(t *testing.T) *replayBudget {
	t.Helper()
	frozen := time.Unix(1_700_000_000, 0)
	b := newReplayBudget(replayBudgetTotal, replayBudgetPerPrincipal, func() time.Time { return frozen })
	withReplayBudget(t, b)
	return b
}

// budgetUsed reads the budget's live total.
func budgetUsed(b *replayBudget) int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.used
}

// TestHTTPMiddleware_LostLeaseRefundsTheReplayCharge: the first request's
// handler outlives its 1s lease (the store clock moves 2s) and a retry
// with the same key takes the key while it is still writing. The first
// request's Complete then fails with ErrLeaseLost, so no record holds its
// response — and its replay charge must not outlive it. The control runs
// the same handler without the lease loss and must leave a charge.
func TestHTTPMiddleware_LostLeaseRefundsTheReplayCharge(t *testing.T) {
	body := bytes.Repeat([]byte("z"), 64<<10)

	t.Run("control: a completed record keeps its charge", func(t *testing.T) {
		budget := frozenReplayBudget(t)
		h := HTTPMiddleware(MemoryStoreWithClock(newFakeClock().now), time.Second)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(body)
		}))
		if rec := doIdemAs(h, "alice", http.MethodPost, "/orders", "k-1"); rec.Code != http.StatusOK {
			t.Fatalf("status %d", rec.Code)
		}
		if used := budgetUsed(budget); used <= int64(len(body)) {
			t.Fatalf("budget used=%d after a recorded %d-byte response; want the record charged", used, len(body))
		}
	})

	t.Run("lease lost", func(t *testing.T) {
		budget := frozenReplayBudget(t)
		clk := newFakeClock()
		var (
			calls        atomic.Int32
			retryRan     = make(chan struct{})
			releaseRetry = make(chan struct{})
			retryDone    = make(chan int, 1)
			h            http.Handler
		)
		h = HTTPMiddleware(MemoryStoreWithClock(clk.now), time.Second)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if calls.Add(1) == 2 {
				// The retry: it holds the key's new lease until released.
				close(retryRan)
				<-releaseRetry
				w.WriteHeader(http.StatusOK)
				return
			}
			clk.add(2 * time.Second) // the 1s lease has expired
			go func() { retryDone <- doIdemAs(h, "alice", http.MethodPost, "/orders", "k-1").Code }()
			select {
			case <-retryRan: // the retry took the key: this request's lease is lost
			case <-time.After(5 * time.Second):
				t.Error("the same-key retry never ran its handler: the first lease was not lost, so this test proves nothing")
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(body)
		}))

		if rec := doIdemAs(h, "alice", http.MethodPost, "/orders", "k-1"); rec.Code != http.StatusOK {
			t.Fatalf("status %d", rec.Code)
		}
		used := budgetUsed(budget)
		close(releaseRetry)
		if code := <-retryDone; code != http.StatusOK {
			t.Fatalf("retry status %d", code)
		}
		if used != 0 {
			t.Fatalf("budget used=%d after a Complete that lost its lease; want 0 (no record holds the response, so its charge must be refunded)", used)
		}
	})
}

// TestReplayBudget_RefundReleasesItsChargeOnce pins the accounting of a
// refund: it gives back exactly that charge (timed or never-expiring),
// once; the expiry of a refunded charge subtracts nothing more; the other
// charges keep expiring in order after a charge is removed from the middle
// of the queue; and refunding nil or an expired charge is a no-op.
func TestReplayBudget_RefundReleasesItsChargeOnce(t *testing.T) {
	t.Parallel()
	clk := newFakeClock()
	b := newReplayBudget(1<<20, 1<<20, clk.now)
	payload := 1_000 - replayChargeOverhead // charges exactly 1000
	used := func() (int64, int) {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.releaseExpired(clk.now())
		return b.used, len(b.usage)
	}

	short := b.reserve("alice", payload, time.Minute)
	mid := b.reserve("alice", payload, 2*time.Minute)
	long := b.reserve("bob", payload, 3*time.Minute)
	forever := b.reserve("carol", payload, 0)
	if short == nil || mid == nil || long == nil || forever == nil {
		t.Fatal("setup: a charge was refused")
	}

	b.refund(mid)
	b.refund(mid) // a second refund of the same charge
	b.refund(nil) // nothing was charged
	if u, n := used(); u != 3_000 || n != 3 {
		t.Fatalf("after refunding alice's 2m charge: used=%d principals=%d; want 3000 / 3", u, n)
	}
	b.refund(forever)
	if u, n := used(); u != 2_000 || n != 2 {
		t.Fatalf("after refunding carol's never-expiring charge: used=%d principals=%d; want 2000 / 2", u, n)
	}

	clk.add(time.Minute) // short expires
	if u, _ := used(); u != 1_000 {
		t.Fatalf("after 1m: used=%d, want bob's 1000", u)
	}
	b.refund(short)      // already released by expiry
	clk.add(time.Minute) // mid's expiry passes: it was refunded, nothing more
	if u, n := used(); u != 1_000 || n != 1 {
		t.Fatalf("after 2m: used=%d principals=%d; want bob's 1000 only", u, n)
	}
	clk.add(time.Minute)
	if u, n := used(); u != 0 || n != 0 {
		t.Fatalf("after 3m: used=%d principals=%d; want 0 / 0", u, n)
	}
}

// completeFailingStore is a MemoryStore whose Complete fails, as a Redis
// blip would: the record is never written.
type completeFailingStore struct{ *MemoryStore }

func (completeFailingStore) Complete(context.Context, string, string, []byte, time.Duration) error {
	return errors.New("store unavailable")
}

// TestUnaryServerInterceptor_FailedCompleteRefundsTheReplayCharge is the
// gRPC mirror, on a store error. The control uses a store whose Complete
// succeeds.
func TestUnaryServerInterceptor_FailedCompleteRefundsTheReplayCharge(t *testing.T) {
	reply := wrapperspb.Bytes(make([]byte, 64<<10))
	call := func(store Store) {
		t.Helper()
		server := UnaryServerInterceptor(store, 24*time.Hour)
		md := metadata.Pairs(GRPCMetadataKey, "k-1", GRPCUserScopeMetadataKey, "scope-1")
		ctx := metadata.NewIncomingContext(intersvcauth.WithCallerContext(context.Background(), "svc-refund"), md)
		if _, err := server(ctx, wrapperspb.String("x"), &grpc.UnaryServerInfo{FullMethod: protoUpperMethod},
			func(context.Context, any) (any, error) { return reply, nil }); err != nil {
			t.Fatalf("call: %v", err)
		}
	}

	budget := frozenReplayBudget(t)
	call(NewMemoryStore())
	if used := budgetUsed(budget); used <= int64(len(reply.GetValue())) {
		t.Fatalf("control: budget used=%d after a recorded reply; want it charged", used)
	}

	budget = frozenReplayBudget(t)
	call(completeFailingStore{NewMemoryStore()})
	if used := budgetUsed(budget); used != 0 {
		t.Fatalf("budget used=%d after a failed Complete; want 0 (no record holds the reply, so its charge must be refunded)", used)
	}
}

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
	// bob is new, so his first charge may use the share held back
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
