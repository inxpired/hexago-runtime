package resilience

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// grpc_deadline_5096_test.go — #5096: the generated gRPC dial blocks chained
// only the breaker/retry interceptor, so a peer that accepts the connection
// and never answers hung every caller forever and the breaker never saw an
// outcome. UnaryClientDeadlineInterceptor bounds each attempt whose ctx has
// no deadline; chained INSIDE the breaker, its expiry is a peer failure.

// stallingServer returns a test server whose unary handler blocks until the
// test ends.
func stallingServer(t *testing.T) *testServer {
	t.Helper()
	ts := newTestServer(t)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) }) // runs before the server's Stop (LIFO)
	ts.echo.behavior.Store(func() (string, error) {
		<-release
		return "late", nil
	})
	return ts
}

// generatedShapeDialOpts is the option shape the generator emits (#5096):
// breaker/retry first (outermost), the deadline interceptor in a LATER
// WithChainUnaryInterceptor option (innermost).
func generatedShapeDialOpts(b *Breaker, d time.Duration) []grpc.DialOption {
	return []grpc.DialOption{
		grpc.WithChainUnaryInterceptor(UnaryClientInterceptor(b, nil)),
		grpc.WithChainUnaryInterceptor(UnaryClientDeadlineInterceptor(d)),
	}
}

func TestUnaryClientDeadline_StalledPeerFailsFastAndTripsBreaker(t *testing.T) {
	ts := stallingServer(t)
	b, err := NewBreaker(BreakerConfig{FailureThreshold: 1, Cooldown: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	conn := ts.dial(t, generatedShapeDialOpts(b, 50*time.Millisecond)...)

	start := time.Now()
	_, callErr := echoUnary(context.Background(), conn, "hi") // the caller sets NO deadline
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("a stalled peer held the caller for %v", elapsed)
	}
	if got := status.Code(callErr); got != codes.DeadlineExceeded {
		t.Fatalf("stalled peer: code=%v err=%v, want DeadlineExceeded", got, callErr)
	}
	if got := b.State(); got != StateOpen {
		t.Fatalf("a stalled peer must count as a peer failure: breaker state=%v, want Open", got)
	}
	// The open breaker now fail-fasts without touching the wire.
	before := ts.echo.unaryCalls.Load()
	if _, err := echoUnary(context.Background(), conn, "again"); !errors.Is(err, ErrBreakerOpen) {
		t.Fatalf("after the trip: err=%v, want ErrBreakerOpen", err)
	}
	if ts.echo.unaryCalls.Load() != before {
		t.Error("an open breaker must not reach the peer")
	}
}

// TestUnaryClientDeadline_WithoutItAStalledPeerHangs pins the defect the
// generated dial blocks had: breaker+retry alone never bound the call.
func TestUnaryClientDeadline_WithoutItAStalledPeerHangs(t *testing.T) {
	ts := stallingServer(t)
	b, err := NewBreaker(BreakerConfig{FailureThreshold: 1})
	if err != nil {
		t.Fatal(err)
	}
	conn := ts.dial(t, grpc.WithChainUnaryInterceptor(UnaryClientInterceptor(b, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = echoUnary(ctx, conn, "hi")
	}()
	select {
	case <-done:
		t.Fatal("without a deadline interceptor the stalled call returned — the fixture no longer models #5096")
	case <-time.After(300 * time.Millisecond):
	}
	if got := b.State(); got != StateClosed {
		t.Errorf("no outcome was recorded, so the breaker is still %v (the #5096 symptom)", got)
	}
	cancel()
	<-done
}

// TestUnaryClientDeadline_OutsideTheBreakerNeverTrips pins why the placement
// is load-bearing: chained OUTSIDE the breaker, the expiry cancels the
// caller-visible context and is classified as the caller's budget.
//
// It is timing-independent (#5616): the connection is READY before the
// 50ms budget starts, so the budget is spent only on the stalled call, and
// the assertion is the breaker's recorded outcome (no failure), which the
// classifier now derives from the caller's deadline itself rather than
// from whether that deadline's timer has fired. Swapping the two chain
// options (the deadline inside the breaker, the generated shape) makes it
// fail: the breaker's ctx then has no deadline and the stall is a failure.
// The threshold is 2 so one recorded failure stays visible (a trip clears
// the failure list) rather than only as an Open state.
func TestUnaryClientDeadline_OutsideTheBreakerNeverTrips(t *testing.T) {
	ts := stallingServer(t)
	b, err := NewBreaker(BreakerConfig{FailureThreshold: 2, RollingWindow: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	conn := ts.dial(t,
		grpc.WithChainUnaryInterceptor(UnaryClientDeadlineInterceptor(50*time.Millisecond)),
		grpc.WithChainUnaryInterceptor(UnaryClientInterceptor(b, nil)),
	)
	waitReady(t, conn)
	if _, err := echoUnary(context.Background(), conn, "hi"); status.Code(err) != codes.DeadlineExceeded {
		t.Fatalf("err=%v, want DeadlineExceeded", err)
	}
	if got := failureCount(b); got != 0 {
		t.Fatalf("outer placement: the breaker recorded %d failure(s) — expected none (caller-budget classification); the generated shape must chain it inside", got)
	}
	if got := b.State(); got != StateClosed {
		t.Fatalf("outer placement: state=%v — expected Closed (caller-budget classification); the generated shape must chain it inside", got)
	}
}

// waitReady connects conn and waits until it is READY, so a test's
// deadline budget is not spent on dialling.
func waitReady(t *testing.T, conn *grpc.ClientConn) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn.Connect()
	for s := conn.GetState(); s != connectivity.Ready; s = conn.GetState() {
		if !conn.WaitForStateChange(ctx, s) {
			t.Fatalf("connection never became READY (last state %v)", s)
		}
	}
}

// laggingDeadlineCtx is a context whose deadline has passed by the wall
// clock but whose timer has not fired yet (Err still nil): the state a
// loaded process is in when grpc-go reports DeadlineExceeded first (#5616).
// grpc-go's server resets the stream when its copy of the deadline
// expires, and the client turns that RST_STREAM(CANCEL) into
// DeadlineExceeded as soon as the deadline is not after time.Now(),
// before the caller's ctx timer runs.
type laggingDeadlineCtx struct {
	context.Context
	deadline time.Time
}

func (c laggingDeadlineCtx) Deadline() (time.Time, bool) { return c.deadline, true }

// TestClassifyGRPC_CallerDeadlinePassedBeforeItsTimerFired_5616: a
// DeadlineExceeded for a call whose own deadline has passed is the
// caller's budget even while ctx.Err() is still nil (neutral, no verdict on
// the peer); a deadline still in the future keeps it a peer failure.
func TestClassifyGRPC_CallerDeadlinePassedBeforeItsTimerFired_5616(t *testing.T) {
	err := status.Error(codes.DeadlineExceeded, "stream terminated by RST_STREAM with error code: CANCEL")
	passed := laggingDeadlineCtx{Context: context.Background(), deadline: time.Now().Add(-time.Second)}
	if passed.Err() != nil {
		t.Fatal("fixture: the lagging ctx must report no error yet")
	}
	if got := classifyGRPC(passed, err); got != outcomeNeutral {
		t.Errorf("caller deadline passed (timer not yet fired): got %v, want neutral (the caller's budget)", got)
	}
	live := laggingDeadlineCtx{Context: context.Background(), deadline: time.Now().Add(time.Hour)}
	if got := classifyGRPC(live, err); got != outcomeFailure {
		t.Errorf("DeadlineExceeded while the caller's deadline is an hour away: got %v, want failure", got)
	}
	if got := classifyGRPC(context.Background(), err); got != outcomeFailure {
		t.Errorf("DeadlineExceeded with no caller deadline (the per-attempt bound inside the breaker): got %v, want failure", got)
	}
}

// TestUnaryClientDeadline_CallerDeadlineRespected pinned the stand-aside
// (any caller deadline disabled the bound), which was the #5631 defect: a
// caller with a long deadline against a stalled peer waited it out, and the
// breaker read the expiry as the caller's own budget. Each attempt now gets
// min(d, the caller's remaining time): a caller deadline shorter than d
// reaches the invoker unchanged, and a longer one (or none) is capped to d.
func TestUnaryClientDeadline_CallerDeadlineRespected(t *testing.T) {
	const d = 200 * time.Millisecond
	record := func(seen *context.Context) grpc.UnaryInvoker {
		return func(ctx context.Context, _ string, _, _ any, _ *grpc.ClientConn, _ ...grpc.CallOption) error {
			*seen = ctx
			return nil
		}
	}
	t.Run("a caller deadline shorter than d passes through unchanged", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		var seen context.Context
		if err := UnaryClientDeadlineInterceptor(d)(ctx, "/m", nil, nil, nil, record(&seen)); err != nil {
			t.Fatal(err)
		}
		if seen != ctx {
			t.Fatal("a caller deadline shorter than d must reach the invoker as the caller's own ctx")
		}
	})
	for _, tc := range []struct {
		name   string
		caller time.Duration // 0: no caller deadline
	}{
		{"a 10-minute caller deadline is capped to about d", 10 * time.Minute},
		{"no caller deadline is capped to about d", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			if tc.caller > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, tc.caller)
				defer cancel()
			}
			var seen context.Context
			start := time.Now()
			if err := UnaryClientDeadlineInterceptor(d)(ctx, "/m", nil, nil, nil, record(&seen)); err != nil {
				t.Fatal(err)
			}
			dl, ok := seen.Deadline()
			if !ok || dl.Before(start) || dl.After(time.Now().Add(d)) {
				t.Fatalf("attempt deadline %v after the call started (ok=%v), want about d=%v", dl.Sub(start), ok, d)
			}
		})
	}
}

func TestUnaryClientDeadline_NonPositiveDisables(t *testing.T) {
	for _, d := range []time.Duration{0, -time.Second} {
		var sawDeadline bool
		invoker := func(ctx context.Context, _ string, _, _ any, _ *grpc.ClientConn, _ ...grpc.CallOption) error {
			_, sawDeadline = ctx.Deadline()
			return nil
		}
		if err := UnaryClientDeadlineInterceptor(d)(context.Background(), "/m", nil, nil, nil, invoker); err != nil {
			t.Fatal(err)
		}
		if sawDeadline {
			t.Errorf("d=%v must pass through without a deadline", d)
		}
	}
}

// TestUnaryClientDeadline_RawContextErrorBecomesStatus: an invoker that
// surfaces the raw context error (not grpc-go's status) is normalised, so
// the breaker counts it as a peer timeout instead of the caller's budget.
func TestUnaryClientDeadline_RawContextErrorBecomesStatus(t *testing.T) {
	invoker := func(ctx context.Context, _ string, _, _ any, _ *grpc.ClientConn, _ ...grpc.CallOption) error {
		<-ctx.Done()
		return ctx.Err()
	}
	err := UnaryClientDeadlineInterceptor(10*time.Millisecond)(context.Background(), "/m", nil, nil, nil, invoker)
	if status.Code(err) != codes.DeadlineExceeded {
		t.Fatalf("err=%v, want a codes.DeadlineExceeded status", err)
	}
	if got := classifyGRPC(context.Background(), err); got != outcomeFailure {
		t.Errorf("a per-attempt timeout with a live caller ctx must be a breaker failure, got %v", got)
	}
	// A caller that cancels its own ctx keeps the raw error (its budget).
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cancelled := func(ctx context.Context, _ string, _, _ any, _ *grpc.ClientConn, _ ...grpc.CallOption) error {
		return ctx.Err()
	}
	if err := UnaryClientDeadlineInterceptor(time.Second)(ctx, "/m", nil, nil, nil, cancelled); !errors.Is(err, context.Canceled) {
		t.Errorf("caller cancellation must surface unchanged: %v", err)
	}
}

// TestUnaryClientDeadline_GeneratedShapeWithRetry_BoundedPerAttempt drives the
// EXACT shape the generator emits — a non-nil GRPCRetryable retry in the
// breaker interceptor, the deadline interceptor in a later option — against a
// stalled peer. Without an idempotency key the #4204 gate allows ONE attempt,
// so the caller waits one deadline. With the opt-in, each retry attempt gets
// its own fresh deadline (the deadline is per attempt, inside the retry loop),
// and the breaker still records exactly ONE failure per outer RPC: with a
// threshold of 2 the breaker stays Closed holding one failure.
func TestUnaryClientDeadline_GeneratedShapeWithRetry_BoundedPerAttempt(t *testing.T) {
	const d = 50 * time.Millisecond
	for _, tc := range []struct {
		name         string
		ctx          func() context.Context
		wantAttempts int64
	}{
		{"no idempotency key: one attempt", context.Background, 1},
		{"idempotency key: every attempt bounded", func() context.Context {
			return metadata.AppendToOutgoingContext(context.Background(), grpcIdempotencyMetadataKey, "k-5096")
		}, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ts := stallingServer(t)
			b, err := NewBreaker(BreakerConfig{FailureThreshold: 2, RollingWindow: time.Minute, Cooldown: time.Minute})
			if err != nil {
				t.Fatal(err)
			}
			// An innermost probe (below the deadline interceptor) sees every
			// attempt the retry loop makes and the ctx deadline that attempt
			// carries. Counting here is load-proof: the peer-side counter
			// races the 50ms deadline (a starved client can cancel before
			// its request reaches the server), the probe does not.
			var (
				mu        sync.Mutex
				remaining []time.Duration // each attempt's budget at entry; huge = no deadline
				deadlines []time.Time
			)
			probe := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
				dl, ok := ctx.Deadline()
				rem := time.Duration(1 << 62)
				if ok {
					rem = time.Until(dl)
				}
				mu.Lock()
				remaining = append(remaining, rem)
				deadlines = append(deadlines, dl)
				mu.Unlock()
				return invoker(ctx, method, req, reply, cc, opts...)
			}
			conn := ts.dial(t,
				grpc.WithChainUnaryInterceptor(UnaryClientInterceptor(b, newGRPCTestRetry(t, 3))),
				grpc.WithChainUnaryInterceptor(UnaryClientDeadlineInterceptor(d)),
				grpc.WithChainUnaryInterceptor(probe),
			)
			start := time.Now()
			_, callErr := echoUnary(tc.ctx(), conn, "hi") // the caller sets NO deadline
			if elapsed := time.Since(start); elapsed > 30*time.Second {
				t.Fatalf("a stalled peer held the caller for %v", elapsed)
			}
			if got := status.Code(callErr); got != codes.DeadlineExceeded {
				t.Fatalf("code=%v err=%v, want DeadlineExceeded", got, callErr)
			}
			mu.Lock()
			gotRem := append([]time.Duration(nil), remaining...)
			gotDl := append([]time.Time(nil), deadlines...)
			mu.Unlock()
			if int64(len(gotRem)) != tc.wantAttempts {
				t.Fatalf("attempts made = %d, want %d", len(gotRem), tc.wantAttempts)
			}
			for i, rem := range gotRem {
				// Per-attempt bound: every attempt carries a deadline of at
				// most d from its own start, and it is fresh, not the
				// previous attempt's.
				if rem > d {
					t.Errorf("attempt %d budget = %v, want <= %v (a missing deadline reads as huge)", i, rem, d)
				}
				// Lower bound, load-proof: an attempt's deadline is armed no
				// earlier than the call start (attempt 0) or the previous
				// attempt's deadline (a stalled peer ends an attempt only
				// when its deadline passes), and it is d from that moment.
				prev := start
				if i > 0 {
					prev = gotDl[i-1]
				}
				if gap := gotDl[i].Sub(prev); gap < d {
					t.Errorf("attempt %d deadline only %v after the previous bound, want >= %v (shrunk or reused)", i, gap, d)
				}
			}
			// The peer can never see MORE attempts than were made. Fewer is
			// legal under load: the client may time out before sending.
			if got := ts.echo.unaryCalls.Load(); got > tc.wantAttempts {
				t.Errorf("attempts reaching the peer = %d, want <= %d", got, tc.wantAttempts)
			}
			if got := failureCount(b); got != 1 || b.State() != StateClosed {
				t.Errorf("the stall must be ONE counted peer failure per outer RPC: state=%v failures=%d, want closed/1", b.State(), got)
			}
		})
	}
}
