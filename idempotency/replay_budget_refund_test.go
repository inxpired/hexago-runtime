package idempotency

// replay_budget_refund_test.go — #5430 follow-up (B14a second security
// review, F3). The transports charge a recorded response to the replay
// budget BEFORE TwoPhaseStore.Complete writes it, and Complete can fail:
// ErrLeaseLost after a handler outran its lease and another request took
// the key, or a plain store error. The charge then lived for the whole TTL
// (24h in generated projects) with no record behind it, so a store blip
// during a burst of completions used up the shared total and switched
// replay off for every principal until the charges expired.

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/inxpired/hexago-runtime/intersvcauth"
)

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
