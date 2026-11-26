package resilience

import (
	"context"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// A call whose caller budget is spent carries no information about the peer:
// it must neither close a HalfOpen breaker nor wipe the Closed failure
// history (#5616 follow-up). The lagging ctx models the window where the
// deadline has passed but the ctx timer has not fired (Err() still nil).

func downServer(t *testing.T) *testServer {
	t.Helper()
	ts := newTestServer(t)
	ts.echo.behavior.Store(func() (string, error) { return "", status.Error(codes.Unavailable, "down") })
	return ts
}

func lagCtx() context.Context {
	return laggingDeadlineCtx{Context: context.Background(), deadline: time.Now().Add(-time.Second)}
}

func TestBreaker_LaggingDeadlineProbeDoesNotCloseHalfOpen_Unary(t *testing.T) {
	ts := downServer(t)
	b, _ := NewBreaker(BreakerConfig{FailureThreshold: 1, RollingWindow: time.Minute, Cooldown: 20 * time.Millisecond})
	conn := ts.dial(t, generatedShapeDialOpts(b, 30*time.Second)...)
	waitReady(t, conn)
	_, _ = echoUnary(context.Background(), conn, "x") // trips Open
	time.Sleep(40 * time.Millisecond)
	before := ts.echo.unaryCalls.Load()
	_, err := echoUnary(lagCtx(), conn, "probe")
	if status.Code(err) != codes.DeadlineExceeded {
		t.Fatalf("err=%v, want DeadlineExceeded", err)
	}
	if ts.echo.unaryCalls.Load() != before {
		t.Fatal("peer reached")
	}
	if b.State() == StateClosed {
		t.Fatalf("breaker CLOSED on a probe that never touched the peer (err=%v)", err)
	}
	// The probe slot must still be available for a real probe.
	if _, err := echoUnary(context.Background(), conn, "real"); err == nil || ts.echo.unaryCalls.Load() != before+1 {
		t.Fatalf("a real probe must still be admitted afterwards: err=%v hits=%d", err, ts.echo.unaryCalls.Load()-before)
	}
}

func TestBreaker_LaggingDeadlineProbeDoesNotCloseHalfOpen_Stream(t *testing.T) {
	ts := downServer(t)
	b, _ := NewBreaker(BreakerConfig{FailureThreshold: 1, RollingWindow: time.Minute, Cooldown: 20 * time.Millisecond})
	opts := append(generatedShapeDialOpts(b, 30*time.Second), grpc.WithChainStreamInterceptor(StreamClientInterceptor(b, nil)))
	conn := ts.dial(t, opts...)
	waitReady(t, conn)
	_, _ = echoUnary(context.Background(), conn, "x")
	time.Sleep(40 * time.Millisecond)
	before := ts.echo.unaryCalls.Load()
	_, err := echoStream(lagCtx(), conn, "probe")
	if err == nil {
		t.Fatal("want an error")
	}
	if ts.echo.unaryCalls.Load() != before {
		t.Fatal("peer reached")
	}
	if b.State() == StateClosed {
		t.Fatalf("breaker CLOSED on a stream probe that never touched the peer (err=%v)", err)
	}
}

func TestBreaker_LaggingDeadlineKeepsClosedFailureHistory(t *testing.T) {
	ts := downServer(t)
	b, _ := NewBreaker(BreakerConfig{FailureThreshold: 2, RollingWindow: time.Minute, Cooldown: time.Minute})
	conn := ts.dial(t, generatedShapeDialOpts(b, 30*time.Second)...)
	waitReady(t, conn)
	_, _ = echoUnary(context.Background(), conn, "a")
	if got := failureCount(b); got != 1 {
		t.Fatalf("failures=%d, want 1", got)
	}
	_, _ = echoUnary(lagCtx(), conn, "lag")
	if got := failureCount(b); got != 1 {
		t.Fatalf("a lagging call changed the failure history: failures=%d, want 1", got)
	}
	_, _ = echoUnary(context.Background(), conn, "b")
	if got := b.State(); got != StateOpen {
		t.Fatalf("two genuine consecutive failures must trip: state=%v", got)
	}
}

// The budget runs out DURING the call (peer reached, slow): the HalfOpen
// probe is released with no verdict, so the breaker neither closes nor re-opens.
func TestBreaker_BudgetSpentDuringProbeReleasesTheToken(t *testing.T) {
	ts := downServer(t)
	b, _ := NewBreaker(BreakerConfig{FailureThreshold: 1, RollingWindow: time.Minute, Cooldown: 20 * time.Millisecond})
	conn := ts.dial(t, generatedShapeDialOpts(b, 30*time.Second)...)
	waitReady(t, conn)
	_, _ = echoUnary(context.Background(), conn, "x")
	time.Sleep(40 * time.Millisecond)
	ts.echo.behavior.Store(func() (string, error) { time.Sleep(300 * time.Millisecond); return "late", nil })
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := echoUnary(ctx, conn, "slow")
	if status.Code(err) != codes.DeadlineExceeded {
		t.Fatalf("err=%v, want DeadlineExceeded", err)
	}
	if got := b.State(); got != StateHalfOpen {
		t.Fatalf("state=%v, want HalfOpen (released, no verdict)", got)
	}
}
