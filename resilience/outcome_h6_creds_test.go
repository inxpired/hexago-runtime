package resilience

// H6 round 3: a caller cancel or deadline inside gRPC per-RPC credentials
// surfaces as a client-synthesized Unauthenticated and must not count as a
// peer success (no byte reached the peer).

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/inxpired/hexago-runtime/intersvcauth"
)

// h6r3CredsHook runs inside the real intersvcauth PerRPCCredentials, in its
// calleeFn, i.e. immediately before JWTSigner.mint checks ctx.Err(). It
// models the caller's cancel (or its deadline timer) landing between the
// breaker's pre-check and grpc-go's per-RPC credentials step.
var h6r3CredsHook atomic.Pointer[func()]

func h6r3RealCreds(t *testing.T) grpc.DialOption {
	t.Helper()
	signer, err := intersvcauth.NewJWTSigner([]byte("0123456789abcdef0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	creds := intersvcauth.PerRPCCredentials(signer, "caller", func(string) string {
		if h := h6r3CredsHook.Load(); h != nil {
			(*h)()
		}
		return "peer"
	})
	return grpc.WithPerRPCCredentials(creds)
}

// h6r3ThirdPartyCreds is a dial-level credential that, like a third-party
// token source, returns the raw ctx error. grpc-go wraps it as a
// client-synthesized Unauthenticated (hexago's own signer returns a
// status-coded Canceled instead, since H6 round 4).
func h6r3ThirdPartyCreds(t *testing.T) grpc.DialOption {
	t.Helper()
	return grpc.WithPerRPCCredentials(h6r4RawCreds{hook: func() {
		if h := h6r3CredsHook.Load(); h != nil {
			(*h)()
		}
	}})
}

func h6r3Arm(t *testing.T, f func()) {
	h6r3CredsHook.Store(&f)
	t.Cleanup(func() { h6r3CredsHook.Store(nil) })
}

// Unary, HalfOpen: the caller's cancel lands before the creds step. No byte
// reaches the peer, so the probe must be released (neutral).
func TestH6R3_CredsCancelClosesHalfOpenUnary(t *testing.T) {
	ts := newTestServer(t)
	b := h6Breaker(t, 1, 20*time.Millisecond)
	conn := ts.dial(t, h6GRPCOpts(b, nil, h6r3ThirdPartyCreds(t))...)
	waitReady(t, conn)
	h6Trip(t, b)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h6r3Arm(t, cancel)
	_, err := echoUnary(ctx, conn, "probe")
	t.Logf("caller err = %v (code %v)", err, status.Code(err))
	if got := ts.echo.unaryCalls.Load(); got != 0 {
		t.Fatalf("fixture: peer hits=%d, want 0", got)
	}
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("fixture: err=%v, want the creds layer's Unauthenticated", err)
	}
	h6WantNeutralProbe(t, b, "caller-cancelled probe that never reached the peer")
}

// Unary, Closed: the same cancel must not wipe the failure history.
func TestH6R3_CredsCancelWipesClosedHistoryUnary(t *testing.T) {
	ts := newTestServer(t)
	b := h6Breaker(t, 2, time.Minute)
	conn := ts.dial(t, h6GRPCOpts(b, nil, h6r3ThirdPartyCreds(t))...)
	waitReady(t, conn)
	ts.echo.behavior.Store(h6Unavailable)
	_, _ = echoUnary(context.Background(), conn, "a")
	if failureCount(b) != 1 {
		t.Fatalf("fixture failures=%d", failureCount(b))
	}
	hits := ts.echo.unaryCalls.Load()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h6r3Arm(t, cancel)
	_, err := echoUnary(ctx, conn, "cancelled")
	if got := ts.echo.unaryCalls.Load() - hits; got != 0 {
		t.Fatalf("fixture: peer hits=%d, want 0", got)
	}
	if got := failureCount(b); got != 1 {
		t.Fatalf("a caller-cancelled call that never reached the peer wiped the history: failures=%d want 1 (err=%v)", got, err)
	}
}

// Unary, HalfOpen, deadline variant: the caller's deadline timer fires while
// the credentials step runs (a slow token source, or the timer landing in
// the window). mint returns DeadlineExceeded, grpc-go reports Unauthenticated.
func TestH6R3_CredsDeadlineClosesHalfOpenUnary(t *testing.T) {
	ts := newTestServer(t)
	b := h6Breaker(t, 1, 20*time.Millisecond)
	conn := ts.dial(t, h6GRPCOpts(b, nil, h6r3ThirdPartyCreds(t))...)
	waitReady(t, conn)
	h6Trip(t, b)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	h6r3Arm(t, func() { <-ctx.Done() })
	_, err := echoUnary(ctx, conn, "probe")
	t.Logf("caller err = %v (code %v)", err, status.Code(err))
	if got := ts.echo.unaryCalls.Load(); got != 0 {
		t.Fatalf("fixture: peer hits=%d, want 0", got)
	}
	h6WantNeutralProbe(t, b, "caller-deadline probe that never reached the peer")
}

// Stream creation, HalfOpen: the same cancel, on the stream path
// (StreamClientInterceptor's synchronous creation-error branch).
func TestH6R3_CredsCancelClosesHalfOpenStream(t *testing.T) {
	ts := newTestServer(t)
	b := h6Breaker(t, 1, 20*time.Millisecond)
	conn := ts.dial(t, h6GRPCOpts(b, nil, h6r3ThirdPartyCreds(t))...)
	waitReady(t, conn)
	h6Trip(t, b)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h6r3Arm(t, cancel)
	_, err := conn.NewStream(ctx, &grpc.StreamDesc{StreamName: echoStreamMethodName, ServerStreams: true, ClientStreams: true}, echoFullStreamMethod, grpc.ForceCodec(rawCodec{}))
	t.Logf("stream open err = %v (code %v)", err, status.Code(err))
	if got := ts.echo.streamOpens.Load(); got != 0 {
		t.Fatalf("fixture: stream opens=%d, want 0", got)
	}
	h6WantNeutralProbe(t, b, "caller-cancelled stream probe that never reached the peer")
}

// Control: the same creds with a live caller reach the peer and succeed, so
// the fixture is not failing for an unrelated reason.
func TestH6R3_CredsControlLiveCallerSucceeds(t *testing.T) {
	ts := newTestServer(t)
	b := h6Breaker(t, 2, time.Minute)
	conn := ts.dial(t, h6GRPCOpts(b, nil, h6r3RealCreds(t))...)
	waitReady(t, conn)
	if _, err := echoUnary(context.Background(), conn, "ok"); err != nil {
		t.Fatalf("control call failed: %v", err)
	}
	if got := ts.echo.unaryCalls.Load(); got != 1 {
		t.Fatalf("control: peer hits=%d, want 1", got)
	}
}

// hexago's own signer at dial level: the cancel surfaces as Canceled (not
// Unauthenticated), still neutral, with no peer I/O.
func TestH6R4_SignerDialCredsCancelIsCanceledAndNeutral(t *testing.T) {
	ts := newTestServer(t)
	b := h6Breaker(t, 1, 20*time.Millisecond)
	conn := ts.dial(t, h6GRPCOpts(b, nil, h6r3RealCreds(t))...)
	waitReady(t, conn)
	h6Trip(t, b)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h6r3Arm(t, cancel)
	_, err := echoUnary(ctx, conn, "probe")
	if status.Code(err) != codes.Canceled {
		t.Fatalf("err=%v, want Canceled from hexago's signer", err)
	}
	if got := ts.echo.unaryCalls.Load(); got != 0 {
		t.Fatalf("fixture: peer hits=%d, want 0", got)
	}
	h6WantNeutralProbe(t, b, "caller-cancelled probe, hexago signer at dial level")
}
