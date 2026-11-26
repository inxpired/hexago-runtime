package resilience

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// transport_token_5446_test.go — #5446 at the call sites. Every substrate
// caller (HTTPTransport, the unary and stream gRPC interceptors) used the
// uncorrelated Allow/Record pair, so a slow call admitted while Closed that
// completed after the breaker had tripped and entered HalfOpen recorded its
// success against the HalfOpen state and closed the breaker before the real
// probe reported. Each test parks a slow call inside the transport, trips the
// breaker with other calls, waits out the cooldown, parks a probe, then lets
// the slow call finish: the breaker must stay HalfOpen until the probe
// itself reports.

const tokenTestCooldown = 500 * time.Millisecond

// waitEntered blocks until ch delivers or the test times out.
func waitEntered(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s to reach the transport", what)
	}
}

func TestHTTPTransport_SlowPreTripCallDoesNotCloseHalfOpen(t *testing.T) {
	b, clk := newTestBreaker(t, BreakerConfig{FailureThreshold: 1, Cooldown: tokenTestCooldown})

	slowIn, slowGo := make(chan struct{}), make(chan struct{})
	probeIn, probeGo := make(chan struct{}), make(chan struct{})
	base := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/slow":
			close(slowIn)
			<-slowGo
			return newOKResp("late"), nil
		case "/probe":
			close(probeIn)
			<-probeGo
			return new5xxResp("still sick"), nil
		default: // "/fail": trips the breaker
			return new5xxResp("sick"), nil
		}
	})
	client := &http.Client{Transport: HTTPTransport(b, nil, base)}
	get := func(path string) {
		resp, err := client.Get("http://peer.test" + path)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
	}

	slowDone := make(chan struct{})
	go func() { defer close(slowDone); get("/slow") }() // admitted while Closed
	waitEntered(t, slowIn, "the slow call")

	get("/fail") // trips (threshold 1)
	if got := b.State(); got != StateOpen {
		t.Fatalf("after the failing call state=%v, want Open", got)
	}
	clk.advance(tokenTestCooldown + time.Millisecond)

	probeDone := make(chan struct{})
	go func() { defer close(probeDone); get("/probe") }()
	waitEntered(t, probeIn, "the probe call")

	close(slowGo) // the pre-trip call returns 200 now
	<-slowDone
	if got := b.State(); got != StateHalfOpen {
		t.Fatalf("a slow pre-trip success moved the breaker to %v; it must stay HalfOpen until the probe reports (#5446)", got)
	}

	close(probeGo) // the real probe fails
	<-probeDone
	if got := b.State(); got != StateOpen {
		t.Fatalf("probe 5xx: state=%v, want Open", got)
	}
}

func TestUnaryClientInterceptor_SlowPreTripCallDoesNotCloseHalfOpen(t *testing.T) {
	b, clk := newTestBreaker(t, BreakerConfig{FailureThreshold: 1, Cooldown: tokenTestCooldown})
	ic := UnaryClientInterceptor(b, nil)

	slowIn, slowGo := make(chan struct{}), make(chan struct{})
	probeIn, probeGo := make(chan struct{}), make(chan struct{})
	invoker := func(_ context.Context, method string, _, _ any, _ *grpc.ClientConn, _ ...grpc.CallOption) error {
		switch method {
		case "/svc/Slow":
			close(slowIn)
			<-slowGo
			return nil
		case "/svc/Probe":
			close(probeIn)
			<-probeGo
			return status.Error(codes.Unavailable, "still sick")
		default:
			return status.Error(codes.Unavailable, "sick")
		}
	}
	call := func(method string) error {
		return ic(context.Background(), method, nil, nil, nil, invoker)
	}

	slowDone := make(chan struct{})
	go func() { defer close(slowDone); _ = call("/svc/Slow") }()
	waitEntered(t, slowIn, "the slow RPC")

	_ = call("/svc/Fail")
	if got := b.State(); got != StateOpen {
		t.Fatalf("after the failing RPC state=%v, want Open", got)
	}
	clk.advance(tokenTestCooldown + time.Millisecond)

	probeDone := make(chan struct{})
	go func() { defer close(probeDone); _ = call("/svc/Probe") }()
	waitEntered(t, probeIn, "the probe RPC")

	close(slowGo)
	<-slowDone
	if got := b.State(); got != StateHalfOpen {
		t.Fatalf("a slow pre-trip RPC success moved the breaker to %v; want HalfOpen (#5446)", got)
	}
	close(probeGo)
	<-probeDone
	if got := b.State(); got != StateOpen {
		t.Fatalf("probe Unavailable: state=%v, want Open", got)
	}
}

// tokenFakeStream is a minimal grpc.ClientStream whose RecvMsg result the
// test controls.
type tokenFakeStream struct {
	ctx     context.Context
	recvErr error
}

func (f *tokenFakeStream) Header() (metadata.MD, error) { return nil, nil }
func (f *tokenFakeStream) Trailer() metadata.MD         { return nil }
func (f *tokenFakeStream) CloseSend() error             { return nil }
func (f *tokenFakeStream) Context() context.Context     { return f.ctx }
func (f *tokenFakeStream) SendMsg(any) error            { return nil }
func (f *tokenFakeStream) RecvMsg(any) error            { return f.recvErr }

// TestStreamClientInterceptor_PreTripStreamDoesNotCloseHalfOpen covers the
// observedClientStream sibling path: a stream opened while Closed whose
// first RecvMsg succeeds only after the breaker has tripped and handed the
// probe slot to someone else.
func TestStreamClientInterceptor_PreTripStreamDoesNotCloseHalfOpen(t *testing.T) {
	b, clk := newTestBreaker(t, BreakerConfig{FailureThreshold: 1, Cooldown: tokenTestCooldown})
	ic := StreamClientInterceptor(b, nil)
	ctx := context.Background()
	streamer := func(ctx context.Context, _ *grpc.StreamDesc, _ *grpc.ClientConn, _ string, _ ...grpc.CallOption) (grpc.ClientStream, error) {
		return &tokenFakeStream{ctx: ctx}, nil
	}
	cs, err := ic(ctx, &grpc.StreamDesc{ServerStreams: true}, nil, "/svc/Watch", streamer)
	if err != nil {
		t.Fatalf("open stream while Closed: %v", err)
	}

	// Trip the breaker and take the probe slot through the token API.
	trip, _ := b.AllowToken()
	b.RecordToken(trip, false)
	clk.advance(tokenTestCooldown + time.Millisecond)
	probe, err := b.AllowToken()
	if err != nil || !probe.Probe() {
		t.Fatalf("probe grant: tok=%+v err=%v", probe, err)
	}

	if err := cs.RecvMsg(new(struct{})); err != nil { // first message → recordOnce(nil)
		t.Fatalf("RecvMsg: %v", err)
	}
	if got := b.State(); got != StateHalfOpen {
		t.Fatalf("a pre-trip stream's first message moved the breaker to %v; want HalfOpen (#5446)", got)
	}
	b.RecordToken(probe, true)
	if got := b.State(); got != StateClosed {
		t.Fatalf("probe success: state=%v, want Closed", got)
	}
}

// TestStreamClientInterceptor_ProbeStreamRecordsWithItsToken: the stream
// that DOES hold the probe slot still closes the breaker on a clean first
// message (the token is carried into observedClientStream).
func TestStreamClientInterceptor_ProbeStreamRecordsWithItsToken(t *testing.T) {
	b, clk := newTestBreaker(t, BreakerConfig{FailureThreshold: 1, Cooldown: tokenTestCooldown})
	trip, _ := b.AllowToken()
	b.RecordToken(trip, false)
	clk.advance(tokenTestCooldown + time.Millisecond)

	ic := StreamClientInterceptor(b, nil)
	streamer := func(ctx context.Context, _ *grpc.StreamDesc, _ *grpc.ClientConn, _ string, _ ...grpc.CallOption) (grpc.ClientStream, error) {
		return &tokenFakeStream{ctx: ctx, recvErr: io.EOF}, nil
	}
	cs, err := ic(context.Background(), &grpc.StreamDesc{ServerStreams: true}, nil, "/svc/Watch", streamer)
	if err != nil {
		t.Fatalf("probe stream open: %v", err)
	}
	if got := b.State(); got != StateHalfOpen {
		t.Fatalf("stream open after cooldown: state=%v, want HalfOpen", got)
	}
	if err := cs.RecvMsg(new(struct{})); err == nil || !strings.Contains(err.Error(), "EOF") {
		t.Fatalf("RecvMsg = %v, want io.EOF", err)
	}
	if got := b.State(); got != StateClosed {
		t.Fatalf("probe stream clean close: state=%v, want Closed", got)
	}
}
