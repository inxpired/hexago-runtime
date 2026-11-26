package resilience

// #5635: grpc-go turns any non-status error from DIAL-level per-RPC
// credentials into a client-synthesized codes.Unauthenticated inside
// NewStream, before a transport stream exists, so the peer sees nothing.
// With the caller's ctx alive, classifyGRPC read that as a peer answer
// (SUCCESS): a down token source closed a HalfOpen breaker and wiped a
// Closed breaker's failure history. The verdict is now structural: an
// Unauthenticated attempt that never reached a peer (grpc.Peer left empty)
// is NEUTRAL. Nothing matches the error text.

import (
	"context"
	"errors"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	"github.com/inxpired/hexago-runtime/intersvcauth"
)

// downCreds5635 is a dial-level token source that fails with a plain,
// non-status error while the caller's ctx is alive (a token service that is
// down). grpc-go reports it as codes.Unauthenticated.
type downCreds5635 struct{ msg string }

func (c downCreds5635) GetRequestMetadata(context.Context, ...string) (map[string]string, error) {
	return nil, errors.New(c.msg)
}
func (downCreds5635) RequireTransportSecurity() bool { return false }

// okCreds5635 is a healthy dial-level credential.
type okCreds5635 struct{}

func (okCreds5635) GetRequestMetadata(context.Context, ...string) (map[string]string, error) {
	return map[string]string{"authorization": "Bearer ok"}, nil
}
func (okCreds5635) RequireTransportSecurity() bool { return false }

// probeConn5635 dials ts with the h6 interceptor chain plus extra, trips the
// threshold-1 breaker b to HalfOpen, and returns the conn.
func probeConn5635(t *testing.T, ts *testServer, b *Breaker, extra ...grpc.DialOption) *grpc.ClientConn {
	t.Helper()
	conn := ts.dial(t, h6GRPCOpts(b, nil, extra...)...)
	waitReady(t, conn)
	h6Trip(t, b)
	return conn
}

// TestPeerAddrEmptyWhenCredsFail_5635 pins the grpc-go mechanism the fix
// rests on, without any resilience interceptor: per-RPC credentials that
// fail in NewStream leave a grpc.Peer call option empty (no transport
// stream, so its after hook never runs), and a call that reached the peer
// fills it, even when the peer itself answers Unauthenticated.
func TestPeerAddrEmptyWhenCredsFail_5635(t *testing.T) {
	ts := newTestServer(t)
	down := ts.dial(t, grpc.WithPerRPCCredentials(downCreds5635{msg: "token source down"}))
	waitReady(t, down)
	var p peer.Peer
	payload, resp := "x", ""
	err := down.Invoke(context.Background(), echoFullUnaryMethod, &payload, &resp, grpc.ForceCodec(rawCodec{}), grpc.Peer(&p))
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("fixture: err=%v, want the creds layer's Unauthenticated", err)
	}
	if p.Addr != nil {
		t.Fatalf("per-RPC creds failed before any stream, yet grpc.Peer was filled with %v: the #5635 design does not apply", p.Addr)
	}
	if got := ts.echo.unaryCalls.Load(); got != 0 {
		t.Fatalf("fixture: peer hits=%d, want 0", got)
	}

	ts.echo.behavior.Store(func() (string, error) { return "", status.Error(codes.Unauthenticated, "peer says no") })
	ok := ts.dial(t)
	waitReady(t, ok)
	var q peer.Peer
	err = ok.Invoke(context.Background(), echoFullUnaryMethod, &payload, &resp, grpc.ForceCodec(rawCodec{}), grpc.Peer(&q))
	if status.Code(err) != codes.Unauthenticated || q.Addr == nil {
		t.Fatalf("a peer-returned Unauthenticated must fill grpc.Peer: err=%v addr=%v", err, q.Addr)
	}
}

// TestCredsFailureLiveCtx_HalfOpenNotClosed_5635 (C1): a down token source
// under a live caller ctx releases the HalfOpen probe instead of closing the
// breaker.
func TestCredsFailureLiveCtx_HalfOpenNotClosed_5635(t *testing.T) {
	ts := newTestServer(t)
	b := h6Breaker(t, 1, 20*time.Millisecond)
	conn := probeConn5635(t, ts, b, grpc.WithPerRPCCredentials(downCreds5635{msg: "token source down"}))
	_, err := echoUnary(context.Background(), conn, "probe")
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("fixture: err=%v, want Unauthenticated", err)
	}
	if got := ts.echo.unaryCalls.Load(); got != 0 {
		t.Fatalf("fixture: peer hits=%d, want 0", got)
	}
	h6WantNeutralProbe(t, b, "a down token source that never reached the peer (#5635)")
}

// TestCredsFailureLiveCtx_ClosedHistoryKept_5635 (C2): a creds failure does
// not wipe a Closed breaker's failures, so the next real failure still trips
// it at the threshold.
func TestCredsFailureLiveCtx_ClosedHistoryKept_5635(t *testing.T) {
	ts := newTestServer(t)
	b := h6Breaker(t, 2, time.Minute)
	real := ts.dial(t, h6GRPCOpts(b, nil)...)
	waitReady(t, real)
	down := ts.dial(t, h6GRPCOpts(b, nil, grpc.WithPerRPCCredentials(downCreds5635{msg: "token source down"}))...)
	waitReady(t, down)
	ts.echo.behavior.Store(h6Unavailable)
	_, _ = echoUnary(context.Background(), real, "a")
	if failureCount(b) != 1 {
		t.Fatalf("fixture failures=%d, want 1", failureCount(b))
	}
	_, err := echoUnary(context.Background(), down, "creds")
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("fixture: err=%v, want Unauthenticated", err)
	}
	if got := failureCount(b); got != 1 {
		t.Fatalf("a creds failure that never reached the peer changed the history: failures=%d, want 1 (#5635)", got)
	}
	_, _ = echoUnary(context.Background(), real, "b")
	if got := b.State(); got != StateOpen {
		t.Fatalf("the second real failure must trip the breaker: state=%v, want Open", got)
	}
}

// TestSignerEmptyCallee_HalfOpenNotClosed_5635 (C3): hexago's own signer
// refusing an empty callee (a status Unauthenticated minted client-side)
// takes the same path.
func TestSignerEmptyCallee_HalfOpenNotClosed_5635(t *testing.T) {
	signer, err := intersvcauth.NewJWTSigner([]byte("0123456789abcdef0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	creds := intersvcauth.PerRPCCredentials(signer, "caller", func(string) string { return "" })
	ts := newTestServer(t)
	b := h6Breaker(t, 1, 20*time.Millisecond)
	conn := probeConn5635(t, ts, b, grpc.WithPerRPCCredentials(creds))
	_, err = echoUnary(context.Background(), conn, "probe")
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("fixture: err=%v, want the signer's Unauthenticated", err)
	}
	if got := ts.echo.unaryCalls.Load(); got != 0 {
		t.Fatalf("fixture: peer hits=%d, want 0", got)
	}
	h6WantNeutralProbe(t, b, "the signer's empty-callee refusal (#5635)")
}

// TestPeerVerdictControls_5635 (C4): a peer that answers Unauthenticated is
// still a SUCCESS that closes a HalfOpen breaker, and healthy credentials
// with a normal reply are a SUCCESS too.
func TestPeerVerdictControls_5635(t *testing.T) {
	t.Run("a peer-returned Unauthenticated closes HalfOpen", func(t *testing.T) {
		ts := newTestServer(t)
		b := h6Breaker(t, 1, 20*time.Millisecond)
		conn := probeConn5635(t, ts, b)
		ts.echo.behavior.Store(func() (string, error) { return "", status.Error(codes.Unauthenticated, "peer says no") })
		_, err := echoUnary(context.Background(), conn, "probe")
		if status.Code(err) != codes.Unauthenticated || ts.echo.unaryCalls.Load() != 1 {
			t.Fatalf("fixture: err=%v hits=%d, want the peer's Unauthenticated", err, ts.echo.unaryCalls.Load())
		}
		if got := b.State(); got != StateClosed {
			t.Fatalf("the peer answered, so its Unauthenticated is a success: state=%v, want Closed", got)
		}
	})
	t.Run("healthy credentials and a normal reply close HalfOpen", func(t *testing.T) {
		ts := newTestServer(t)
		b := h6Breaker(t, 1, 20*time.Millisecond)
		conn := probeConn5635(t, ts, b, grpc.WithPerRPCCredentials(okCreds5635{}))
		if _, err := echoUnary(context.Background(), conn, "probe"); err != nil {
			t.Fatalf("control call failed: %v", err)
		}
		if got := b.State(); got != StateClosed {
			t.Fatalf("a normal reply is a success: state=%v, want Closed", got)
		}
	})
}

// TestCredsFailureAnyText_IsNeutral_5635 (C5): a creds error with entirely
// different text is still neutral, so the verdict does not match the
// message.
func TestCredsFailureAnyText_IsNeutral_5635(t *testing.T) {
	ts := newTestServer(t)
	b := h6Breaker(t, 1, 20*time.Millisecond)
	conn := probeConn5635(t, ts, b, grpc.WithPerRPCCredentials(downCreds5635{msg: "zq: 42 kittens"}))
	_, err := echoUnary(context.Background(), conn, "probe")
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("fixture: err=%v, want Unauthenticated", err)
	}
	h6WantNeutralProbe(t, b, "a creds failure with unrelated text (#5635)")
}
