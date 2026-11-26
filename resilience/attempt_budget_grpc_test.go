package resilience

// #5631: UnaryClientDeadlineInterceptor stood aside whenever the caller
// carried any deadline, so a caller with a long deadline against a stalled
// peer waited the whole deadline on every attempt and ended with its own
// DeadlineExceeded, which the breaker reads as NEUTRAL: it never tripped for
// such callers. Each unary attempt now gets min(budget, the caller's
// remaining time), and the budget's expiry is a breaker FAILURE.

import (
	"context"
	"errors"
	"net"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
)

// wantOwnedGRPC5631 asserts err is the budget's DeadlineExceeded status
// naming budget.
func wantOwnedGRPC5631(t *testing.T, err error, budget time.Duration) {
	t.Helper()
	if got := status.Code(err); got != codes.DeadlineExceeded {
		t.Fatalf("code=%v err=%v, want DeadlineExceeded", got, err)
	}
	if want := budget.String() + " attempt budget"; !strings.Contains(err.Error(), want) {
		t.Fatalf("err=%v: want it to name the %s", err, want)
	}
}

// stallInvoker5631 waits for the attempt ctx to end and returns its error,
// as a raw invoker would.
func stallInvoker5631(ctx context.Context, _ string, _, _ any, _ *grpc.ClientConn, _ ...grpc.CallOption) error {
	<-ctx.Done()
	return ctx.Err()
}

// G1: a stalled peer under a long caller deadline fails fast as a FAILURE.
func TestGRPCAttemptBudget_StalledPeerTripsUnderCallerDeadline_5631(t *testing.T) {
	ts := stallingServer(t)
	b := budgetBreaker5630(t, 1)
	conn := ts.dial(t, generatedShapeDialOpts(b, 50*time.Millisecond)...)
	waitReady(t, conn)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	start := time.Now()
	_, err := echoUnary(ctx, conn, "hi")
	elapsed := time.Since(start)
	wantOwnedGRPC5631(t, err, 50*time.Millisecond)
	if elapsed >= time.Second {
		t.Fatalf("the stalled call took %v under a 50ms budget", elapsed)
	}
	if got := b.State(); got != StateOpen {
		t.Fatalf("a stall past the owned budget is a peer failure: state=%v, want Open", got)
	}
}

// G3: ContextWithAttemptTimeout(ctx, 0) switches the budget off for the call.
func TestGRPCAttemptBudget_ContextOverrideZeroDisables_5631(t *testing.T) {
	t.Run("no cap without a caller deadline", func(t *testing.T) {
		var sawDeadline bool
		invoker := func(ctx context.Context, _ string, _, _ any, _ *grpc.ClientConn, _ ...grpc.CallOption) error {
			_, sawDeadline = ctx.Deadline()
			return nil
		}
		if err := UnaryClientDeadlineInterceptor(50*time.Millisecond)(ContextWithAttemptTimeout(context.Background(), 0), "/m", nil, nil, nil, invoker); err != nil {
			t.Fatal(err)
		}
		if sawDeadline {
			t.Fatal("an override of 0 must switch the budget off")
		}
	})
	t.Run("a stall under the caller's deadline is neutral", func(t *testing.T) {
		ts := stallingServer(t)
		b := withFailure5630(t, budgetBreaker5630(t, 2))
		conn := ts.dial(t, generatedShapeDialOpts(b, 20*time.Millisecond)...)
		waitReady(t, conn)
		ctx, cancel := context.WithTimeout(ContextWithAttemptTimeout(context.Background(), 0), 150*time.Millisecond)
		defer cancel()
		_, err := echoUnary(ctx, conn, "hi")
		if status.Code(err) != codes.DeadlineExceeded || strings.Contains(err.Error(), "attempt budget") {
			t.Fatalf("err=%v, want the caller's own DeadlineExceeded", err)
		}
		if got := failureCount(b); got != 1 || b.State() != StateClosed {
			t.Fatalf("history changed: state=%v failures=%d, want closed/1", b.State(), got)
		}
	})
}

// G4: a peer answer that lands as the budget expires is kept, not replaced
// by the budget's DeadlineExceeded.
func TestGRPCAttemptBudget_PeerAnswerAtExpiryIsKept_5631(t *testing.T) {
	b := h6Breaker(t, 1, 20*time.Millisecond)
	h6Trip(t, b)
	raw := func(ctx context.Context, _ string, _, _ any, _ *grpc.ClientConn, _ ...grpc.CallOption) error {
		<-ctx.Done()
		return status.Error(codes.InvalidArgument, "bad request, answered at the bell")
	}
	deadline := UnaryClientDeadlineInterceptor(20 * time.Millisecond)
	inner := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, opts ...grpc.CallOption) error {
		return deadline(ctx, method, req, reply, cc, raw, opts...)
	}
	err := UnaryClientInterceptor(b, nil)(context.Background(), "/m", nil, nil, nil, inner)
	if got := status.Code(err); got != codes.InvalidArgument {
		t.Fatalf("code=%v err=%v, want the peer's InvalidArgument", got, err)
	}
	if got := b.State(); got != StateClosed {
		t.Fatalf("the peer answered, so the probe is a SUCCESS: state=%v, want Closed", got)
	}
}

// G5: with an idempotency key and a long caller deadline, each retry attempt
// gets its own budget, and the call is ONE breaker failure.
func TestGRPCAttemptBudget_RetriedAttemptsEachBudgeted_5631(t *testing.T) {
	const d = 50 * time.Millisecond
	ts := stallingServer(t)
	b := budgetBreaker5630(t, 2)
	conn := ts.dial(t,
		grpc.WithChainUnaryInterceptor(UnaryClientInterceptor(b, newGRPCTestRetry(t, 3))),
		grpc.WithChainUnaryInterceptor(UnaryClientDeadlineInterceptor(d)),
	)
	waitReady(t, conn)
	ctx, cancel := context.WithTimeout(metadata.AppendToOutgoingContext(context.Background(), grpcIdempotencyMetadataKey, "k-5631"), 2*time.Second)
	defer cancel()
	start := time.Now()
	_, err := echoUnary(ctx, conn, "hi")
	elapsed := time.Since(start)
	wantOwnedGRPC5631(t, err, d)
	if got := ts.echo.unaryCalls.Load(); got != 3 {
		t.Fatalf("attempts reaching the peer = %d, want 3", got)
	}
	if elapsed < 3*d || elapsed >= time.Second {
		t.Fatalf("three budgeted attempts took %v, want about %v", elapsed, 3*d)
	}
	if got := failureCount(b); got != 1 || b.State() != StateClosed {
		t.Fatalf("the stall must be ONE counted failure per outer RPC: state=%v failures=%d, want closed/1", b.State(), got)
	}
}

// G6: the budget's error is a DeadlineExceeded STATUS that GRPCRetryable
// retries; it deliberately does not satisfy errors.Is(context.DeadlineExceeded),
// which would stop the retry loop as the caller's own budget.
func TestGRPCAttemptBudget_OwnedErrorIsRetryable_5631(t *testing.T) {
	err := UnaryClientDeadlineInterceptor(20*time.Millisecond)(context.Background(), "/m", nil, nil, nil, stallInvoker5631)
	wantOwnedGRPC5631(t, err, 20*time.Millisecond)
	if errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err=%v must not satisfy errors.Is(context.DeadlineExceeded)", err)
	}
	if !GRPCRetryable(err) {
		t.Fatalf("GRPCRetryable(%v) = false, want true", err)
	}
	if got := classifyGRPC(context.Background(), err); got != outcomeFailure {
		t.Fatalf("classifyGRPC with the caller alive = %v, want failure", got)
	}
}

// A server reset of the expired grpc-timeout can reach the client before the
// attempt ctx's own timer fires: grpc-go reports it as DeadlineExceeded once
// the deadline is not after time.Now() (#5616). It is still the budget's
// expiry, named as such. The invoker returns that reset the moment the
// attempt deadline passes, usually before the timer has fired.
func TestGRPCAttemptBudget_ResetBeforeTheTimerIsOwned_5631(t *testing.T) {
	reset := func(ctx context.Context, _ string, _, _ any, _ *grpc.ClientConn, _ ...grpc.CallOption) error {
		dl, ok := ctx.Deadline()
		if !ok {
			return errors.New("fixture: the attempt ctx has no deadline")
		}
		for !time.Now().After(dl) {
			runtime.Gosched()
		}
		return status.Error(codes.DeadlineExceeded, "stream terminated by RST_STREAM with error code: CANCEL")
	}
	for range 20 {
		err := UnaryClientDeadlineInterceptor(20*time.Millisecond)(context.Background(), "/m", nil, nil, nil, reset)
		wantOwnedGRPC5631(t, err, 20*time.Millisecond)
	}
}

// G7: the budget is a real deadline on the attempt ctx, so it rides
// grpc-timeout and the server's handler ctx is bounded by it too.
func TestGRPCAttemptBudget_ServerSeesTheBudget_5631(t *testing.T) {
	const d = 2 * time.Second
	var remaining atomic.Int64
	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer(grpc.UnaryInterceptor(func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		if dl, ok := ctx.Deadline(); ok {
			remaining.Store(int64(time.Until(dl)))
		}
		return handler(ctx, req)
	}))
	echo := &echoServer{}
	srv.RegisterService(echoServiceDesc(echo), echo)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(func() { srv.Stop(); _ = lis.Close() })

	b := budgetBreaker5630(t, 1)
	opts := append([]grpc.DialOption{
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	}, generatedShapeDialOpts(b, d)...)
	conn, err := grpc.NewClient("passthrough://bufconn", opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	if _, err := echoUnary(ctx, conn, "hi"); err != nil {
		t.Fatalf("call: %v", err)
	}
	got := time.Duration(remaining.Load())
	if got <= 0 || got > d {
		t.Fatalf("the handler's ctx had %v left, want at most the %v budget (the caller allowed 10m)", got, d)
	}
}
