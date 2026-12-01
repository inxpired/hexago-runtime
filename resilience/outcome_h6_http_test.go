package resilience

// H6 HTTP behaviour tests: see outcome_h6_test.go for the design summary.

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/status"
)

// ---- HTTP (T4, T5, T6, T13, T14, T19, T20) ----

func h6HTTPReq(t *testing.T, ctx context.Context, method string) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, method, "http://example.test/", nil)
	if err != nil {
		t.Fatal(err)
	}
	return req
}

// h6Stalled is a base transport that blocks until the request ctx ends and
// then returns errOf(ctx).
func h6Stalled(errOf func(context.Context) error) http.RoundTripper {
	return roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, errOf(r.Context())
	})
}

// h6StalledServer is an httptest server whose handler never answers. Its
// release is registered after srv.Close so it runs first (LIFO).
func h6StalledServer(t *testing.T) *httptest.Server {
	t.Helper()
	rel := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-rel }))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(rel) })
	return srv
}

func h6Do(rt http.RoundTripper, req *http.Request) error {
	resp, err := rt.RoundTrip(req)
	if resp != nil {
		_ = resp.Body.Close()
	}
	return err
}

// T4 H: the caller cancels mid-call against a stalled peer, HalfOpen probe.
func TestH6_HTTP_CallerCancelOfProbeIsNeutral(t *testing.T) {
	b := h6Breaker(t, 1, 20*time.Millisecond)
	h6Trip(t, b)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := &h6Wire{b: b, end: cancel}
	rt := HTTPTransport(b, nil, w.stalled(func(c context.Context) error { return c.Err() }))
	if err := h6Do(rt, h6HTTPReq(t, ctx, http.MethodGet)); !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v", err)
	}
	w.wantProbeOnWire(t)
	h6WantNeutralProbe(t, b, "cancelled http probe")
}

// T4 H, Closed twin.
func TestH6_HTTP_CallerCancelKeepsClosedHistory(t *testing.T) {
	b := h6Breaker(t, 2, time.Minute)
	tok, _ := b.AllowToken()
	b.RecordToken(tok, false)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := &h6Wire{b: b, end: cancel}
	rt := HTTPTransport(b, nil, w.stalled(func(c context.Context) error { return c.Err() }))
	_ = h6Do(rt, h6HTTPReq(t, ctx, http.MethodGet))
	w.wantReached(t)
	if got := failureCount(b); got != 1 {
		t.Fatalf("a cancelled call changed the failure history: failures=%d want 1", got)
	}
}

// T5 H: the caller's deadline mid-call, HalfOpen.
func TestH6_HTTP_CallerDeadlineOfProbeIsNeutral(t *testing.T) {
	b := h6Breaker(t, 1, 20*time.Millisecond)
	h6Trip(t, b)
	ctx, expire := h6NewExpiring(t, nil)
	w := &h6Wire{b: b, end: expire}
	rt := HTTPTransport(b, nil, w.stalled(func(c context.Context) error { return c.Err() }))
	if err := h6Do(rt, h6HTTPReq(t, ctx, http.MethodGet)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err=%v", err)
	}
	w.wantProbeOnWire(t)
	h6WantNeutralProbe(t, b, "deadline http probe")
}

// T4 H through a real http.Transport against a stalled httptest server.
func TestH6_HTTP_RealTransportCancelIsNeutral(t *testing.T) {
	tr := &http.Transport{}
	t.Cleanup(tr.CloseIdleConnections)
	b := h6Breaker(t, 1, 20*time.Millisecond)
	h6Trip(t, b)
	rt := HTTPTransport(b, nil, tr)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := &h6Wire{b: b, end: cancel}
	srv := w.server(t)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
	if err := h6Do(rt, req); err == nil {
		t.Fatal("want an error")
	}
	w.wantProbeOnWire(t)
	h6WantNeutralProbe(t, b, "real transport cancelled probe")
}

// T6 H: a caller deadline passed at entry, timer not fired: no token, no
// wire, and a plain context error (not a gRPC status).
func TestH6_HTTP_LaggingDeadlineAtEntry(t *testing.T) {
	b := h6Breaker(t, 1, 20*time.Millisecond)
	h6Trip(t, b)
	var calls atomic.Int32
	rt := HTTPTransport(b, nil, roundTripperFunc(func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		return newOKResp("x"), nil
	}))
	ctx := laggingDeadlineCtx{Context: context.Background(), deadline: time.Now().Add(-time.Second)}
	err := h6Do(rt, h6HTTPReq(t, ctx, http.MethodGet))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err=%v, want errors.Is DeadlineExceeded", err)
	}
	if _, isStatus := status.FromError(err); isStatus {
		t.Fatalf("err=%v is a gRPC status; HTTP callers want a plain context error", err)
	}
	if calls.Load() != 0 {
		t.Fatal("base reached")
	}
	// No token was taken, so the breaker was never asked: still Open (the
	// cooldown elapsed but nothing moved it), and the next real admission is
	// the probe.
	if got := b.State(); got != StateOpen {
		t.Fatalf("state=%v, want open (untouched)", got)
	}
	tok, aerr := b.AllowToken()
	if aerr != nil || !tok.Probe() {
		t.Fatalf("the probe was consumed by a call that never reached the peer (probe=%v err=%v)", tok.Probe(), aerr)
	}
	b.ReleaseToken(tok)
}

// T19: a caller ctx with a custom cancellation cause. net/http returns
// context.Cause(ctx), which is not a context sentinel.
func TestH6_HTTP_CustomCauseIsNeutral(t *testing.T) {
	errX := errors.New("handler timed out")
	b := h6Breaker(t, 1, 20*time.Millisecond)
	h6Trip(t, b)
	ctx, expire := h6NewExpiring(t, errX)
	w := &h6Wire{b: b, end: expire}
	rt := HTTPTransport(b, nil, w.stalled(context.Cause))
	if err := h6Do(rt, h6HTTPReq(t, ctx, http.MethodGet)); !errors.Is(err, errX) {
		t.Fatalf("err=%v", err)
	}
	w.wantProbeOnWire(t)
	h6WantNeutralProbe(t, b, "custom cause probe")
}

// T19 through a real http.Transport.
func TestH6_HTTP_CustomCauseRealTransportIsNeutral(t *testing.T) {
	errX := errors.New("handler timed out")
	tr := &http.Transport{}
	t.Cleanup(tr.CloseIdleConnections)
	b := h6Breaker(t, 1, 20*time.Millisecond)
	h6Trip(t, b)
	rt := HTTPTransport(b, nil, tr)
	ctx, expire := h6NewExpiring(t, errX)
	w := &h6Wire{b: b, end: expire}
	srv := w.server(t)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
	if err := h6Do(rt, req); err == nil {
		t.Fatal("want an error")
	}
	w.wantProbeOnWire(t)
	h6WantNeutralProbe(t, b, "custom cause, real transport")
}

// T8 H: net/http's own ResponseHeaderTimeout is a stall past a budget the
// transport owns, while the caller is alive: a failure.
func TestH6_HTTP_ResponseHeaderTimeoutIsFailure(t *testing.T) {
	srv := h6StalledServer(t)
	tr := &http.Transport{ResponseHeaderTimeout: 20 * time.Millisecond}
	t.Cleanup(tr.CloseIdleConnections)
	b := h6Breaker(t, 1, time.Minute)
	rt := HTTPTransport(b, nil, tr)
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, nil)
	if err := h6Do(rt, req); err == nil {
		t.Fatal("want an error")
	}
	if got := b.State(); got != StateOpen {
		t.Fatalf("a header timeout while the caller is alive is a peer failure: state=%v", got)
	}
}

// T10 H: context.Canceled from the base while the caller ctx is alive.
func TestH6_HTTP_CanceledWhileCallerAliveIsFailure(t *testing.T) {
	b := h6Breaker(t, 1, time.Minute)
	rt := HTTPTransport(b, nil, roundTripperFunc(func(*http.Request) (*http.Response, error) {
		return nil, context.Canceled
	}))
	_ = h6Do(rt, h6HTTPReq(t, context.Background(), http.MethodGet))
	if got := b.State(); got != StateOpen {
		t.Fatalf("state=%v, want open", got)
	}
}

// T13 H: attempt 1 is a 503; the backoff wakes after the deadline with
// ctx.Err()==nil. The caller still gets the 503 (body readable), the peer is
// hit once and the failure verdict stands.
func TestH6_HTTP_RetryLagKeepsPeerFailure(t *testing.T) {
	b := h6Breaker(t, 1, 20*time.Millisecond)
	h6Trip(t, b)
	var calls atomic.Int32
	base := roundTripperFunc(func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		return new5xxResp("sick"), nil
	})
	r := newRetry(t, 3)
	dl := time.Now().Add(50 * time.Millisecond)
	r.sleep = func(context.Context, time.Duration) error { time.Sleep(time.Until(dl) + time.Millisecond); return nil }
	rt := HTTPTransport(b, r, base)
	ctx := h6LagCtx{Context: context.Background(), dl: dl}
	resp, err := rt.RoundTrip(h6HTTPReq(t, ctx, http.MethodGet))
	if err != nil {
		t.Fatalf("err=%v, want the attempt-1 503 with a nil error", err)
	}
	body, rerr := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable || rerr != nil || string(body) != "sick" {
		t.Fatalf("status=%d body=%q readErr=%v", resp.StatusCode, body, rerr)
	}
	if calls.Load() != 1 {
		t.Fatalf("peer hits=%d, want 1", calls.Load())
	}
	if got := b.State(); got != StateOpen {
		t.Fatalf("state=%v, want open (probe failed)", got)
	}
}

// T14 H: attempt 1 is a 503, attempt 2 is cut mid-flight by the caller's
// deadline: the 503 verdict stands.
func TestH6_HTTP_RetryThenCallerDeadlineKeepsPeerFailure(t *testing.T) {
	b := h6Breaker(t, 1, 20*time.Millisecond)
	h6Trip(t, b)
	var calls atomic.Int32
	ctx, expire := h6NewExpiring(t, nil)
	base := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		if calls.Add(1) == 1 {
			return new5xxResp("sick"), nil
		}
		expire() // the deadline passes with attempt 2 on the wire
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	rt := HTTPTransport(b, newRetry(t, 3), base)
	_ = h6Do(rt, h6HTTPReq(t, ctx, http.MethodGet))
	if got := calls.Load(); got != 2 {
		t.Fatalf("peer hits=%d, want 2: the deadline did not cut attempt 2", got)
	}
	if got := b.State(); got != StateOpen {
		t.Fatalf("state=%v, want open (attempt 1 was a peer failure)", got)
	}
}

// T15 H: a 503 then a 200 is a success.
func TestH6_HTTP_RetryThenOKIsSuccess(t *testing.T) {
	b := h6Breaker(t, 2, time.Minute)
	tok, _ := b.AllowToken()
	b.RecordToken(tok, false)
	var calls atomic.Int32
	base := roundTripperFunc(func(*http.Request) (*http.Response, error) {
		if calls.Add(1) == 1 {
			return new5xxResp("sick"), nil
		}
		return newOKResp("ok"), nil
	})
	rt := HTTPTransport(b, newRetry(t, 3), base)
	if err := h6Do(rt, h6HTTPReq(t, context.Background(), http.MethodGet)); err != nil {
		t.Fatal(err)
	}
	if got := failureCount(b); got != 0 {
		t.Fatalf("failures=%d, want 0", got)
	}
	if b.State() != StateClosed {
		t.Fatalf("state=%v, want closed: a FAILURE verdict trips this threshold-2 breaker and clears the count too", b.State())
	}
}

// T20: http.Client.Timeout reaches a non-*http.Transport RoundTripper chain
// as a caller deadline AND (via the legacy Request.Cancel timer) sometimes as
// "net/http: request canceled". The outcome is NEUTRAL or FAILURE depending
// on which timer wins; it must never be SUCCESS.
type h6PassThrough struct{ next http.RoundTripper }

func (p h6PassThrough) RoundTrip(r *http.Request) (*http.Response, error) { return p.next.RoundTrip(r) }

func TestH6_HTTP_ClientTimeoutIsNeverSuccess(t *testing.T) {
	srv := h6StalledServer(t)
	tr := &http.Transport{}
	t.Cleanup(tr.CloseIdleConnections)
	b := h6Breaker(t, 1<<30, time.Hour)
	tok, _ := b.AllowToken()
	b.RecordToken(tok, false)
	client := &http.Client{Timeout: 30 * time.Millisecond, Transport: h6PassThrough{HTTPTransport(b, nil, tr)}}
	for i := range 50 {
		f0 := failureCount(b)
		resp, err := client.Get(srv.URL)
		if resp != nil {
			_ = resp.Body.Close()
		}
		if err == nil {
			t.Fatal("want a timeout error")
		}
		if f1 := failureCount(b); f1 < f0 {
			t.Fatalf("iteration %d: a Client.Timeout call recorded a SUCCESS (failures %d -> %d, err=%v)", i, f0, f1, err)
		}
	}
}
