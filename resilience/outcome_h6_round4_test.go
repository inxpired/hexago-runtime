package resilience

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

// H6 round 4: call-level (grpc.PerRPCCredentials CallOption) credentials.
// grpc-go wraps a non-status creds error as codes.Internal, so hexago's own
// signer must return a status-coded ctx error to be seen as a caller-ended
// call. A third-party credential that wraps a ctx error as Internal stays a
// documented FAILURE residual (pinned below).

type h6r4RawCreds struct{ hook func() }

func (c h6r4RawCreds) GetRequestMetadata(ctx context.Context, _ ...string) (map[string]string, error) {
	c.hook()
	return nil, ctx.Err()
}
func (h6r4RawCreds) RequireTransportSecurity() bool { return false }

func h6r4SignerCreds(t *testing.T, hook func()) grpc.CallOption {
	t.Helper()
	signer, err := intersvcauth.NewJWTSigner([]byte("0123456789abcdef0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	return grpc.PerRPCCredentials(intersvcauth.PerRPCCredentials(signer, "caller", func(string) string {
		hook()
		return "peer"
	}))
}

func h6r4Invoke(conn *grpc.ClientConn, ctx context.Context, opt grpc.CallOption) error {
	payload, resp := "x", ""
	return conn.Invoke(ctx, echoFullUnaryMethod, &payload, &resp, grpc.ForceCodec(rawCodec{}), opt)
}

func TestH6R4_CallCredsCancelClosedIsNotAFailure(t *testing.T) {
	ts := newTestServer(t)
	b := h6Breaker(t, 2, time.Minute)
	conn := ts.dial(t, h6GRPCOpts(b, nil)...)
	waitReady(t, conn)
	ts.echo.behavior.Store(h6Unavailable)
	_, _ = echoUnary(context.Background(), conn, "a")
	if failureCount(b) != 1 {
		t.Fatalf("fixture failures=%d", failureCount(b))
	}
	hits := ts.echo.unaryCalls.Load()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	err := h6r4Invoke(conn, ctx, h6r4SignerCreds(t, cancel))
	if got := ts.echo.unaryCalls.Load() - hits; got != 0 {
		t.Fatalf("fixture: peer hits=%d, want 0", got)
	}
	if status.Code(err) != codes.Canceled {
		t.Fatalf("caller err=%v code=%v, want Canceled", err, status.Code(err))
	}
	if b.State() != StateClosed || failureCount(b) != 1 {
		t.Fatalf("a caller cancel that never reached the peer was recorded: state=%v failures=%d", b.State(), failureCount(b))
	}
}

func TestH6R4_CallCredsCancelHalfOpenIsNeutral(t *testing.T) {
	ts := newTestServer(t)
	b := h6Breaker(t, 1, 20*time.Millisecond)
	conn := ts.dial(t, h6GRPCOpts(b, nil)...)
	waitReady(t, conn)
	h6Trip(t, b)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_ = h6r4Invoke(conn, ctx, h6r4SignerCreds(t, cancel))
	if got := ts.echo.unaryCalls.Load(); got != 0 {
		t.Fatalf("fixture: peer hits=%d, want 0", got)
	}
	h6WantNeutralProbe(t, b, "caller-cancelled probe in call-level creds")
}

// Control: the same call-level creds with a live caller reach the peer.
func TestH6R4_CallCredsControl(t *testing.T) {
	ts := newTestServer(t)
	b := h6Breaker(t, 2, time.Minute)
	conn := ts.dial(t, h6GRPCOpts(b, nil)...)
	waitReady(t, conn)
	if err := h6r4Invoke(conn, context.Background(), h6r4SignerCreds(t, func() {})); err != nil {
		t.Fatalf("control: %v", err)
	}
	if got := ts.echo.unaryCalls.Load(); got != 1 {
		t.Fatalf("control: hits=%d", got)
	}
}

// Residual pin: a third-party call-level credential that returns a raw ctx
// error is wrapped by grpc-go as Internal and stays a FAILURE. It can only
// push the breaker toward Open, never close it.
func TestH6R4_ThirdPartyCallCredsInternalStaysFailure(t *testing.T) {
	ts := newTestServer(t)
	b := h6Breaker(t, 3, time.Minute)
	conn := ts.dial(t, h6GRPCOpts(b, nil)...)
	waitReady(t, conn)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	err := h6r4Invoke(conn, ctx, grpc.PerRPCCredentials(h6r4RawCreds{hook: cancel}))
	if status.Code(err) != codes.Internal {
		t.Fatalf("code=%v err=%v, want Internal", status.Code(err), err)
	}
	if failureCount(b) != 1 {
		t.Fatalf("failures=%d, want 1 (documented residual)", failureCount(b))
	}
}

// flipErrCtx reports a live ctx on its first Err read and Canceled afterwards.
type flipErrCtx struct {
	context.Context
	n *atomic.Int32
}

func (c flipErrCtx) Err() error {
	if c.n.Add(1) == 1 {
		return nil
	}
	return context.Canceled
}

// callerBudgetErr must read ctx.Err() once: a cancel landing between two
// reads must not surface as a synthesized DeadlineExceeded.
func TestH6R4_CallerBudgetErrReadsErrOnce(t *testing.T) {
	var n atomic.Int32
	if err := callerBudgetErr(flipErrCtx{context.Background(), &n}); status.Code(err) == codes.DeadlineExceeded {
		t.Fatalf("a cancel surfaced as DeadlineExceeded: %v", err)
	}
}
