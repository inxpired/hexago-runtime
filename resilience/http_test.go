package resilience

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// roundTripperFunc adapts a function to http.RoundTripper for tests.
type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

// countingCloser wraps an io.Reader to track Close() invocations —
// used by the 5xx-body-close test to assert intermediate responses
// from retries don't leak connections.
type countingCloser struct {
	r      io.Reader
	closes *atomic.Int32
}

func (c *countingCloser) Read(p []byte) (int, error) { return c.r.Read(p) }
func (c *countingCloser) Close() error {
	c.closes.Add(1)
	return nil
}

// makeBaseTransport returns a roundTripperFunc that counts
// invocations + drives the response sequence pinned by `responses`
// (and `errs` for nil-resp / non-nil-err entries). Out of the
// sequence, the final entry repeats.
func makeBaseTransport(t *testing.T, responses []*http.Response, errs []error) (http.RoundTripper, *atomic.Int32) {
	t.Helper()
	if len(responses) != len(errs) {
		t.Fatalf("makeBaseTransport: len(responses)=%d != len(errs)=%d", len(responses), len(errs))
	}
	var calls atomic.Int32
	return roundTripperFunc(func(_ *http.Request) (*http.Response, error) {
		i := int(calls.Load())
		calls.Add(1)
		if i >= len(responses) {
			i = len(responses) - 1
		}
		return responses[i], errs[i]
	}), &calls
}

// newOKResp returns a fresh 200 response with the given body. Each
// call returns a new io.NopCloser so multi-attempt sequences don't
// share read state.
func newOKResp(body string) *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader(body)),
		Header:     make(http.Header),
	}
}

// new5xxResp returns a fresh 503 response. Same per-call freshness
// note as newOKResp.
func new5xxResp(body string) *http.Response {
	return &http.Response{
		StatusCode: http.StatusServiceUnavailable,
		Body:       io.NopCloser(strings.NewReader(body)),
		Header:     make(http.Header),
	}
}

// new4xxResp returns a fresh 404 response.
func new4xxResp(body string) *http.Response {
	return &http.Response{
		StatusCode: http.StatusNotFound,
		Body:       io.NopCloser(strings.NewReader(body)),
		Header:     make(http.Header),
	}
}

// newRetry constructs a Retry with deterministic zero-sleep + zero-
// jitter so tests never wait on real backoff. The Retry helper still
// drives the loop exactly N times.
func newRetry(t *testing.T, max int) *Retry {
	t.Helper()
	r, err := NewRetry(RetryConfig{MaxAttempts: max})
	if err != nil {
		t.Fatalf("NewRetry: %v", err)
	}
	r.sleep = func(_ context.Context, _ time.Duration) error { return nil }
	r.jitter = func() float64 { return 0 }
	return r
}

// newBreaker constructs a Breaker with the supplied threshold + a
// reasonably large window/cooldown. Tests that need tighter timing
// override directly.
func newBreaker(t *testing.T, threshold int) *Breaker {
	t.Helper()
	b, err := NewBreaker(BreakerConfig{
		FailureThreshold: threshold,
		RollingWindow:    time.Hour, // never expires within a test
		Cooldown:         time.Hour,
	})
	if err != nil {
		t.Fatalf("NewBreaker: %v", err)
	}
	return b
}

// TestHTTPTransport_HappyPath asserts a 200 from base flows through
// to the caller, the breaker stays Closed, and base is called exactly
// once.
func TestHTTPTransport_HappyPath(t *testing.T) {
	base, calls := makeBaseTransport(t,
		[]*http.Response{newOKResp("ok")}, //nolint:bodyclose // closed via defer resp.Body.Close() below
		[]error{nil},
	)
	b := newBreaker(t, 5)
	r := newRetry(t, 3)

	rt := HTTPTransport(b, r, base)
	req := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		t.Errorf("status: got %d, want 200", resp.StatusCode)
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("base calls: got %d, want 1", got)
	}
	if got := b.State(); got != StateClosed {
		t.Errorf("breaker: got %v, want Closed", got)
	}
}

// TestHTTPTransport_5xxSingleAttempt asserts MaxAttempts=1 surfaces
// the 5xx unmolested and increments the breaker counter once.
func TestHTTPTransport_5xxSingleAttempt(t *testing.T) {
	base, calls := makeBaseTransport(t,
		[]*http.Response{new5xxResp("svc-down")}, //nolint:bodyclose // closed via defer resp.Body.Close() below
		[]error{nil},
	)
	b := newBreaker(t, 5)
	r := newRetry(t, 1) // no retries

	rt := HTTPTransport(b, r, base)
	req := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip: unexpected err=%v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != 503 {
		t.Errorf("status: got %d, want 503", resp.StatusCode)
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("base calls: got %d, want 1 (no retries)", got)
	}
	// Threshold is 5, this is 1 failure, so still Closed.
	if got := b.State(); got != StateClosed {
		t.Errorf("breaker: got %v, want Closed", got)
	}
}

// TestHTTPTransport_5xxThenSuccess covers the retry-recovery path:
// 503 → 503 → 200 returns the 200 to the caller; breaker resets
// (single Record(true) at the boundary).
func TestHTTPTransport_5xxThenSuccess(t *testing.T) {
	base, calls := makeBaseTransport(t,
		//nolint:bodyclose // intermediate 5xx bodies are closed by the transport's closeLast(); final 200 closed below.
		[]*http.Response{new5xxResp("blip"), new5xxResp("blip"), newOKResp("recovered")},
		[]error{nil, nil, nil},
	)
	b := newBreaker(t, 5)
	r := newRetry(t, 3)

	rt := HTTPTransport(b, r, base)
	req := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		t.Errorf("status: got %d, want 200", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "recovered" {
		t.Errorf("body: got %q, want %q", string(body), "recovered")
	}
	if got := calls.Load(); got != 3 {
		t.Errorf("base calls: got %d, want 3", got)
	}
	if got := b.State(); got != StateClosed {
		t.Errorf("breaker: got %v, want Closed", got)
	}
}

// TestHTTPTransport_AllRetries5xxTripsBreaker hits the 5xx ceiling
// enough times to trip the breaker, then asserts subsequent calls
// short-circuit to ErrBreakerOpen WITHOUT touching base.
func TestHTTPTransport_AllRetries5xxTripsBreaker(t *testing.T) {
	// Each RoundTrip = 3 attempts = 1 breaker-failure tick (single
	// Record(false) per RoundTrip). To trip threshold=2 we need 2
	// RoundTrips. Use a counter-driven base that always returns 503.
	var baseCalls atomic.Int32
	base := roundTripperFunc(func(_ *http.Request) (*http.Response, error) {
		baseCalls.Add(1)
		return new5xxResp("down"), nil
	})
	b := newBreaker(t, 2)
	r := newRetry(t, 3)

	rt := HTTPTransport(b, r, base)

	// Drive 2 RoundTrips → 6 base calls → breaker trips.
	for i := range 2 {
		req := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
		resp, err := rt.RoundTrip(req)
		if err != nil {
			t.Fatalf("RoundTrip #%d: %v", i, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != 503 {
			t.Errorf("RoundTrip #%d status: got %d, want 503", i, resp.StatusCode)
		}
	}
	if got := b.State(); got != StateOpen {
		t.Fatalf("breaker after 2 failures: got %v, want Open", got)
	}
	preTripCalls := baseCalls.Load()
	if preTripCalls != 6 {
		t.Errorf("base calls before trip: got %d, want 6", preTripCalls)
	}

	// Now the breaker is Open — next RoundTrip MUST NOT hit base.
	req := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
	resp, err := rt.RoundTrip(req) //nolint:bodyclose // resp is nil when breaker is open
	if !errors.Is(err, ErrBreakerOpen) {
		t.Errorf("RoundTrip when Open: err=%v, want ErrBreakerOpen", err)
	}
	if resp != nil {
		t.Errorf("RoundTrip when Open: resp=%v, want nil", resp)
	}
	if got := baseCalls.Load(); got != preTripCalls {
		t.Errorf("base calls after trip: got %d, want %d (no wire calls when Open)", got, preTripCalls)
	}
}

// TestHTTPTransport_NetworkError_Retried asserts a network-level error
// from base counts as a failure and is retried per the Retry config.
func TestHTTPTransport_NetworkError_Retried(t *testing.T) {
	netErr := errors.New("simulated dial failure")
	base, calls := makeBaseTransport(t,
		[]*http.Response{nil, nil, nil},
		[]error{netErr, netErr, netErr},
	)
	b := newBreaker(t, 5)
	r := newRetry(t, 3)

	rt := HTTPTransport(b, r, base)
	req := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
	resp, err := rt.RoundTrip(req) //nolint:bodyclose // resp is nil on persistent network error
	if err == nil {
		t.Fatalf("RoundTrip: got nil err, want network failure")
	}
	if !errors.Is(err, netErr) {
		t.Errorf("err: got %v, want wrap of netErr", err)
	}
	if resp != nil {
		t.Errorf("resp: got %v, want nil", resp)
	}
	if got := calls.Load(); got != 3 {
		t.Errorf("base calls: got %d, want 3", got)
	}
}

// TestHTTPTransport_NetworkErrorThenSuccess covers the
// recovery-from-network-error path: dial failure → success returns
// the 200 to the caller and resets the breaker.
func TestHTTPTransport_NetworkErrorThenSuccess(t *testing.T) {
	netErr := errors.New("simulated dial failure")
	base, calls := makeBaseTransport(t,
		//nolint:bodyclose // 200's body closed via defer below; nil entry has nothing to close.
		[]*http.Response{nil, newOKResp("recovered")},
		[]error{netErr, nil},
	)
	b := newBreaker(t, 5)
	r := newRetry(t, 3)

	rt := HTTPTransport(b, r, base)
	req := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("status: got %d, want 200", resp.StatusCode)
	}
	if got := calls.Load(); got != 2 {
		t.Errorf("base calls: got %d, want 2", got)
	}
	if got := b.State(); got != StateClosed {
		t.Errorf("breaker: got %v, want Closed", got)
	}
}

// TestHTTPTransport_OpenBreakerShortCircuits pre-trips the breaker
// then asserts HTTPTransport returns ErrBreakerOpen WITHOUT calling
// base.
func TestHTTPTransport_OpenBreakerShortCircuits(t *testing.T) {
	var baseCalls atomic.Int32
	base := roundTripperFunc(func(_ *http.Request) (*http.Response, error) {
		baseCalls.Add(1)
		return newOKResp("never-reached"), nil
	})

	b := newBreaker(t, 1)
	// Pre-trip: 1 failure → Open.
	_ = b.Allow()
	b.Record(false)
	if got := b.State(); got != StateOpen {
		t.Fatalf("pre-trip: state=%v, want Open", got)
	}

	r := newRetry(t, 3)
	rt := HTTPTransport(b, r, base)
	req := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
	resp, err := rt.RoundTrip(req) //nolint:bodyclose // resp is nil when breaker is open

	if !errors.Is(err, ErrBreakerOpen) {
		t.Errorf("err: got %v, want ErrBreakerOpen", err)
	}
	if resp != nil {
		t.Errorf("resp: got %v, want nil", resp)
	}
	if got := baseCalls.Load(); got != 0 {
		t.Errorf("base calls: got %d, want 0 (fail-fast)", got)
	}
}

// TestHTTPTransport_CtxCancelledBeforeCall asserts the ctx pre-check
// short-circuits before touching the breaker — a pre-cancelled call
// should not burn breaker state.
func TestHTTPTransport_CtxCancelledBeforeCall(t *testing.T) {
	var baseCalls atomic.Int32
	base := roundTripperFunc(func(_ *http.Request) (*http.Response, error) {
		baseCalls.Add(1)
		return newOKResp("never-reached"), nil
	})
	b := newBreaker(t, 5)
	r := newRetry(t, 3)
	rt := HTTPTransport(b, r, base)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://example.test/", nil)
	resp, err := rt.RoundTrip(req) //nolint:bodyclose // resp is nil on ctx pre-cancel

	if !errors.Is(err, context.Canceled) {
		t.Errorf("err: got %v, want context.Canceled", err)
	}
	if resp != nil {
		t.Errorf("resp: got %v, want nil", resp)
	}
	if got := baseCalls.Load(); got != 0 {
		t.Errorf("base calls: got %d, want 0", got)
	}
	// Breaker state untouched — no Allow / Record fired.
	if got := b.State(); got != StateClosed {
		t.Errorf("breaker: got %v, want Closed (untouched)", got)
	}
}

// TestHTTPTransport_CtxCancelMidRetry asserts a ctx-cancel between
// attempts terminates the retry loop and surfaces ctx.Err()-shaped
// behavior.
func TestHTTPTransport_CtxCancelMidRetry(t *testing.T) {
	netErr := errors.New("simulated network error")
	var baseCalls atomic.Int32

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	base := roundTripperFunc(func(*http.Request) (*http.Response, error) {
		baseCalls.Add(1)
		// Cancel the ctx after the first attempt; the retry helper
		// will short-circuit on the next ctx-check.
		cancel()
		return nil, netErr
	})

	b := newBreaker(t, 5)
	r := newRetry(t, 3)
	rt := HTTPTransport(b, r, base)

	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://example.test/", nil)
	resp, err := rt.RoundTrip(req) //nolint:bodyclose // resp is nil on ctx-cancel
	if err == nil {
		t.Fatalf("RoundTrip: got nil err, want network err or ctx error")
	}
	_ = resp
	// Only 1 base call — the retry loop saw ctx cancelled before
	// firing attempt 2.
	if got := baseCalls.Load(); got != 1 {
		t.Errorf("base calls: got %d, want 1 (ctx cancelled before retry)", got)
	}
}

// TestHTTPTransport_BodyGetBodyRoundTrip asserts a PUT (idempotent
// method — see #4002) with a bytes.Reader body (which http.NewRequest
// auto-sets GetBody for) is replayed faithfully on retry — attempt 2
// sees the same bytes.
func TestHTTPTransport_BodyGetBodyRoundTrip(t *testing.T) {
	var (
		seen     []string
		baseCall atomic.Int32
	)
	base := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(r.Body)
		_ = r.Body.Close()
		seen = append(seen, string(body))
		i := baseCall.Add(1)
		if i == 1 {
			return new5xxResp("blip"), nil
		}
		return newOKResp("ok"), nil
	})
	b := newBreaker(t, 5)
	r := newRetry(t, 3)
	rt := HTTPTransport(b, r, base)

	const payload = "hello-world-body"
	req, err := http.NewRequest(http.MethodPut, "http://example.test/", bytes.NewReader([]byte(payload)))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	if req.GetBody == nil {
		t.Fatalf("expected http.NewRequest to set GetBody for *bytes.Reader body")
		return
	}

	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		t.Errorf("status: got %d, want 200", resp.StatusCode)
	}
	if len(seen) != 2 {
		t.Fatalf("attempts: got %d, want 2", len(seen))
	}
	for i, got := range seen {
		if got != payload {
			t.Errorf("attempt %d body: got %q, want %q", i+1, got, payload)
		}
	}
}

// TestHTTPTransport_POST_NotRetriedOn5xxWithoutOptIn is the
// regression test for issue #4002: a POST with a perfectly replayable
// body (GetBody set) that hits a 5xx must NOT be retried by default —
// retrying a non-idempotent method risks double-executing the
// mutation at the peer if attempt 1 actually landed and only the
// response was lost. Exactly 1 base call; the first attempt's 503
// surfaces to the caller.
func TestHTTPTransport_POST_NotRetriedOn5xxWithoutOptIn(t *testing.T) {
	var baseCalls atomic.Int32
	base := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		baseCalls.Add(1)
		_, _ = io.ReadAll(r.Body)
		_ = r.Body.Close()
		return new5xxResp("blip"), nil
	})
	b := newBreaker(t, 5)
	r := newRetry(t, 3)
	rt := HTTPTransport(b, r, base)

	req, err := http.NewRequest(http.MethodPost, "http://example.test/", bytes.NewReader([]byte("create-me")))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	if req.GetBody == nil {
		t.Fatalf("expected http.NewRequest to set GetBody for *bytes.Reader body")
		return
	}

	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != 503 {
		t.Errorf("status: got %d, want 503 (first attempt's outcome, not retried)", resp.StatusCode)
	}
	if got := baseCalls.Load(); got != 1 {
		t.Errorf("base calls: got %d, want 1 (POST without opt-in must not be retried, #4002)", got)
	}
}

// TestHTTPTransport_POST_NotRetriedOnNetworkErrorWithoutOptIn covers
// the mechanism issue #4002 actually describes: attempt 1's network
// error could mean the peer durably committed the mutation and only
// the RESPONSE was lost. A POST without an idempotency opt-in must
// surface that network error rather than blindly replay the body.
func TestHTTPTransport_POST_NotRetriedOnNetworkErrorWithoutOptIn(t *testing.T) {
	var baseCalls atomic.Int32
	wireErr := errors.New("simulated connection reset after peer processed the request")
	base := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		baseCalls.Add(1)
		_, _ = io.ReadAll(r.Body)
		_ = r.Body.Close()
		return nil, wireErr
	})
	b := newBreaker(t, 5)
	r := newRetry(t, 3)
	rt := HTTPTransport(b, r, base)

	req, err := http.NewRequest(http.MethodPost, "http://example.test/", bytes.NewReader([]byte("create-me")))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}

	resp, roundErr := rt.RoundTrip(req) //nolint:bodyclose // resp is nil on network error with no opt-in retry
	if resp != nil {
		t.Errorf("expected nil response, got %+v", resp)
	}
	if !errors.Is(roundErr, wireErr) {
		t.Errorf("RoundTrip err: got %v, want wrapping %v", roundErr, wireErr)
	}
	if got := baseCalls.Load(); got != 1 {
		t.Errorf("base calls: got %d, want 1 (POST without opt-in must not be retried after a network error, #4002)", got)
	}
}

// TestHTTPTransport_POST_RetriedWithIdempotencyKeyOptIn asserts the
// opt-in escape hatch (#4002): a POST that carries a non-empty
// Idempotency-Key header IS retried and its body replayed — the
// caller has established peer-side dedup by that key, so a blind
// replay is safe.
func TestHTTPTransport_POST_RetriedWithIdempotencyKeyOptIn(t *testing.T) {
	var (
		seen     []string
		baseCall atomic.Int32
	)
	base := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(r.Body)
		_ = r.Body.Close()
		seen = append(seen, string(body))
		i := baseCall.Add(1)
		if i == 1 {
			return new5xxResp("blip"), nil
		}
		return newOKResp("ok"), nil
	})
	b := newBreaker(t, 5)
	r := newRetry(t, 3)
	rt := HTTPTransport(b, r, base)

	const payload = "create-me-once"
	req, err := http.NewRequest(http.MethodPost, "http://example.test/", bytes.NewReader([]byte(payload)))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set(retryIdempotencyHeader, "order-42-create")

	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		t.Errorf("status: got %d, want 200", resp.StatusCode)
	}
	if len(seen) != 2 {
		t.Fatalf("attempts: got %d, want 2 (Idempotency-Key opt-in should allow retry)", len(seen))
	}
	for i, got := range seen {
		if got != payload {
			t.Errorf("attempt %d body: got %q, want %q", i+1, got, payload)
		}
	}
}

// TestHTTPTransport_BodyWithoutGetBody covers the at-most-once
// contract: a non-replayable body short-circuits retry and surfaces
// the FIRST attempt's outcome (the 503).
func TestHTTPTransport_BodyWithoutGetBody(t *testing.T) {
	var baseCalls atomic.Int32
	base := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		baseCalls.Add(1)
		// Drain so we don't leak the pipe.
		if r.Body != nil {
			_, _ = io.Copy(io.Discard, r.Body)
			_ = r.Body.Close()
		}
		return new5xxResp("svc-down"), nil
	})
	b := newBreaker(t, 5)
	r := newRetry(t, 3)
	rt := HTTPTransport(b, r, base)

	// io.Pipe → ReadCloser. http.NewRequest does NOT set GetBody for
	// arbitrary readers — so this is the non-replayable shape. Uses
	// PUT (idempotent — see #4002) so the method gate does NOT
	// preempt this test's target mechanism (body-replayability).
	pr, pw := io.Pipe()
	go func() {
		_, _ = pw.Write([]byte("streamed"))
		_ = pw.Close()
	}()
	req, err := http.NewRequest(http.MethodPut, "http://example.test/", pr)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	if req.GetBody != nil {
		t.Fatalf("io.Pipe body unexpectedly got GetBody set; test premise broken")
	}

	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	defer resp.Body.Close()

	// Pinned behavior: attempt 1 returned 503, then the retry loop
	// detected the non-replayable body and bailed. The 503 surfaces
	// to the caller.
	if resp.StatusCode != 503 {
		t.Errorf("status: got %d, want 503 (first attempt's outcome)", resp.StatusCode)
	}
	// Exactly 1 base call — attempt 2's body-replay-check fires
	// BEFORE base.RoundTrip.
	if got := baseCalls.Load(); got != 1 {
		t.Errorf("base calls: got %d, want 1 (no retry past non-replayable body)", got)
	}
}

// TestHTTPTransport_BodyWithoutGetBody_NoWastedBackoffSleep_2168 is
// the regression test for issue #2168. It asserts that a PUT with a
// non-replayable body that hits a 5xx does NOT incur an extra backoff
// sleep between "attempt 1 returns errBodyNotRetryable" and the retry
// loop terminating.
//
// Before the fix, DefaultRetryable classified errBodyNotRetryable as
// retryable. The retry loop would sleep (~≤200ms) before attempt 3,
// at which point doAttempt returned the same sentinel immediately. The
// existing TestHTTPTransport_BodyWithoutGetBody did not catch this
// because its sleep stub has zero observable cost.
//
// This test injects a sleep-counting stub so that the extra sleep IS
// observable — if the fix regresses, sleepCount > 1.
func TestHTTPTransport_BodyWithoutGetBody_NoWastedBackoffSleep_2168(t *testing.T) {
	base := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		if r.Body != nil {
			_, _ = io.Copy(io.Discard, r.Body)
			_ = r.Body.Close()
		}
		return new5xxResp("svc-down"), nil
	})

	b := newBreaker(t, 5)

	// Build a Retry with a counting sleep stub. We use a low but
	// non-zero base backoff so that a sleep call IS observable.
	r, err := NewRetry(RetryConfig{
		MaxAttempts: 3,
		BaseBackoff: 10 * time.Millisecond,
		BackoffCap:  100 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewRetry: %v", err)
	}
	var sleepCount int
	r.sleep = func(_ context.Context, _ time.Duration) error {
		sleepCount++
		return nil // zero actual wall-clock cost
	}
	r.jitter = func() float64 { return 0 }

	rt := HTTPTransport(b, r, base)

	// PUT (idempotent — see #4002) so the method gate does not
	// preempt the GetBody-nil mechanism under test.
	pr, pw := io.Pipe()
	go func() {
		_, _ = pw.Write([]byte("streamed"))
		_ = pw.Close()
	}()
	req, newErr := http.NewRequest(http.MethodPut, "http://example.test/", pr)
	if newErr != nil {
		t.Fatalf("NewRequest: %v", newErr)
	}
	if req.GetBody != nil {
		t.Fatalf("io.Pipe body unexpectedly got GetBody set; test premise broken")
	}

	resp, roundErr := rt.RoundTrip(req)
	if roundErr != nil {
		t.Fatalf("RoundTrip: %v", roundErr)
	}
	defer resp.Body.Close()

	// Response must be the first attempt's 503 — at-most-once contract.
	if resp.StatusCode != 503 {
		t.Errorf("status: got %d, want 503", resp.StatusCode)
	}

	// The retry loop must have slept exactly once: the legitimate sleep
	// after the first 5xx attempt.  A second sleep (between the
	// errBodyNotRetryable return and the loop terminating) is the
	// wasted backoff that #2168 fixes.  Any value > 1 here indicates
	// the fix has regressed.
	if sleepCount != 1 {
		t.Errorf("sleep calls = %d, want 1 (one legitimate sleep after first 5xx, zero wasted sleep after errBodyNotRetryable)", sleepCount)
	}
}

// TestHTTPTransport_5xxBodyClose_OnRetry asserts intermediate-5xx
// response bodies are closed before retrying (no connection leaks).
func TestHTTPTransport_5xxBodyClose_OnRetry(t *testing.T) {
	var (
		baseCall atomic.Int32
		closes   atomic.Int32
	)
	base := roundTripperFunc(func(_ *http.Request) (*http.Response, error) {
		i := baseCall.Add(1)
		if i == 1 {
			// First attempt: 503 with a counting closer.
			return &http.Response{
				StatusCode: 503,
				Body: &countingCloser{
					r:      strings.NewReader("blip"),
					closes: &closes,
				},
				Header: make(http.Header),
			}, nil
		}
		return newOKResp("ok"), nil
	})
	b := newBreaker(t, 5)
	r := newRetry(t, 3)
	rt := HTTPTransport(b, r, base)

	req := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		t.Errorf("status: got %d, want 200", resp.StatusCode)
	}
	// The 5xx body MUST have been closed before attempt 2 fired.
	if got := closes.Load(); got != 1 {
		t.Errorf("intermediate-5xx body closes: got %d, want 1 (no connection leak)", got)
	}
}

// TestHTTPTransport_NilBase_FallsBackToDefault asserts the
// nil-base contract via httptest.Server.
func TestHTTPTransport_NilBase_FallsBackToDefault(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("default-transport-ok"))
	}))
	defer srv.Close()

	b := newBreaker(t, 5)
	r := newRetry(t, 1)
	rt := HTTPTransport(b, r, nil /* nil base → http.DefaultTransport */)

	client := &http.Client{Transport: rt, Timeout: 5 * time.Second}
	resp, err := client.Get(srv.URL)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("status: got %d, want 200", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "default-transport-ok" {
		t.Errorf("body: got %q, want default-transport-ok", string(body))
	}
}

// TestHTTPTransport_CallerTimeoutDoesNotIncrementBreakerFailure_1987
// asserts that a context.DeadlineExceeded caused by the CALLER's own
// timeout (e.g. http.Client.Timeout) does NOT count as a peer failure
// for the circuit breaker.
//
// Before the fix, any non-nil retryErr — including a caller-budget
// deadline — set success=false and called breaker.Record(false), so a
// tight http.Client.Timeout against a healthy-but-slow peer would
// poison the breaker. Since H6 such a call is NEUTRAL (the token is
// released, neither success nor failure); the HalfOpen twin is
// TestH6_HTTP_CallerDeadlineOfProbeIsNeutral.
func TestHTTPTransport_CallerTimeoutDoesNotIncrementBreakerFailure_1987(t *testing.T) {
	// Base transport blocks until it receives a signal — simulates a
	// slow-but-healthy peer. The signal lets the test tear down cleanly.
	unblock := make(chan struct{})
	base := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		// Block until either the request context fires (caller timeout)
		// or the test sends the unblock signal.
		select {
		case <-r.Context().Done():
			return nil, r.Context().Err()
		case <-unblock:
			return newOKResp("ok"), nil
		}
	})
	defer close(unblock)

	b := newBreaker(t, 2) // tight threshold to amplify any false failures
	r := newRetry(t, 1)   // no retries (one attempt)
	rt := HTTPTransport(b, r, base)

	// Issue 3 requests that all timeout due to the caller's ctx — the
	// peer is healthy (just slow), so no failures should be recorded.
	for i := range 3 {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://example.test/", nil)
		resp, err := rt.RoundTrip(req) //nolint:bodyclose // resp is nil on ctx timeout
		cancel()
		if resp != nil {
			_ = resp.Body.Close()
		}
		if err == nil {
			t.Fatalf("RoundTrip #%d: got nil err, want timeout error", i)
		}
		if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
			t.Fatalf("RoundTrip #%d: got %v, want context deadline/canceled", i, err)
		}
	}

	// The breaker must still be Closed — caller timeouts are NOT peer
	// failures.  Before the fix, threshold=2 would have been breached
	// after the second request and State() would be Open.
	if got := b.State(); got != StateClosed {
		t.Errorf("breaker after 3 caller-timeout requests: got %v, want Closed (caller timeouts are not peer failures)", got)
	}
	if got := failureCount(b); got != 0 {
		t.Errorf("breaker failure count after 3 caller-timeout requests: got %d, want 0", got)
	}
}

// TestHTTPTransport_4xxIsSuccess asserts 4xx responses do NOT count
// as failure for the breaker — caller errors are not downstream
// sickness.
func TestHTTPTransport_4xxIsSuccess(t *testing.T) {
	var baseCalls atomic.Int32
	base := roundTripperFunc(func(_ *http.Request) (*http.Response, error) {
		baseCalls.Add(1)
		return new4xxResp("not-found"), nil
	})
	b := newBreaker(t, 2) // tight threshold to amplify failures
	r := newRetry(t, 3)
	rt := HTTPTransport(b, r, base)

	for i := range 5 {
		req := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
		resp, err := rt.RoundTrip(req)
		if err != nil {
			t.Fatalf("RoundTrip #%d: %v", i, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != 404 {
			t.Errorf("status: got %d, want 404", resp.StatusCode)
		}
	}

	if got := b.State(); got != StateClosed {
		t.Errorf("breaker after 5×404: got %v, want Closed (4xx is not failure)", got)
	}
	// Each RoundTrip = 1 base call — 4xx is a success outcome, no retry.
	if got := baseCalls.Load(); got != 5 {
		t.Errorf("base calls: got %d, want 5", got)
	}
}

// TestHTTPTransport_NilBreakerNilRetry asserts the transport degrades
// gracefully when one or both primitives are nil — useful for callers
// that opt into one half (e.g., retry-only without a breaker).
func TestHTTPTransport_NilBreakerNilRetry(t *testing.T) {
	var calls atomic.Int32
	base := roundTripperFunc(func(_ *http.Request) (*http.Response, error) {
		calls.Add(1)
		return newOKResp("ok"), nil
	})
	rt := HTTPTransport(nil, nil, base)

	req := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("status: got %d, want 200", resp.StatusCode)
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("base calls: got %d, want 1 (single attempt, no retry)", got)
	}
}

// TestHTTPTransport_Composes_Tracing_Auth_Style is a smoke test that
// HTTPTransport composes correctly when wrapped around a chain that
// mutates headers — proves the inner transport sees the request as
// the caller intended (no double-wrapping mishaps).
func TestHTTPTransport_Composes_Tracing_Auth_Style(t *testing.T) {
	var seen string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Get("X-Inner-Stamp")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	// "Inner" transport that stamps a header — stand-in for what
	// intersvcauth.Transport / tracing.Transport do at the dial site.
	inner := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		r.Header.Set("X-Inner-Stamp", "stamped-once")
		return http.DefaultTransport.RoundTrip(r)
	})

	b := newBreaker(t, 5)
	r := newRetry(t, 1)
	rt := HTTPTransport(b, r, inner)

	client := &http.Client{Transport: rt, Timeout: 5 * time.Second}
	resp, err := client.Get(srv.URL)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		t.Errorf("status: got %d, want 200", resp.StatusCode)
	}
	if seen != "stamped-once" {
		t.Errorf("inner stamp: got %q, want stamped-once", seen)
	}
}

// TestErrStatus5xx_Error_DescribesStatus pins the internal sentinel's
// Error() string for any debug-print path. The string is human-
// readable; callers don't depend on it but go vet / golangci-lint
// might flag the unused method without a smoke test.
func TestErrStatus5xx_Error_DescribesStatus(t *testing.T) {
	cases := []struct {
		status int
		want   string
	}{
		{500, "Internal Server Error"},
		{503, "Service Unavailable"},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("status-%d", tc.status), func(t *testing.T) {
			e := errStatus5xx{status: tc.status}
			if got := e.Error(); got != tc.want {
				t.Errorf("Error(): got %q, want %q", got, tc.want)
			}
		})
	}
}

// ===== Transport-level per-peer isolation =====
//
// These tests assert that two HTTPTransport instances wired to distinct
// Breakers have no cross-talk: tripping the "billing" transport to Open
// must not affect the "inventory" transport's Breaker state or its
// ability to serve requests.

// TestHTTPTransport_GetBodyFailOnRetry_ClosesLastResp_2218 is the
// regression test for issue #2218. When GetBody() returns an error on
// attempt >= 2, doAttempt must close any prior 5xx response body
// before returning so the TCP connection is not leaked.
//
// Before the fix, the early return at "return err" (line 224) exited
// without calling closeLast(), leaking lastResp (a prior 5xx body)
// across all remaining MaxAttempts retries.
func TestHTTPTransport_GetBodyFailOnRetry_ClosesLastResp_2218(t *testing.T) {
	var (
		baseCall atomic.Int32
		closes   atomic.Int32
	)
	getBodyErr := errors.New("simulated GetBody failure")

	base := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		i := baseCall.Add(1)
		if i == 1 {
			// First attempt: 503 with a counting closer. The transport
			// stashes this in lastResp.
			return &http.Response{
				StatusCode: 503,
				Body: &countingCloser{
					r:      strings.NewReader("blip"),
					closes: &closes,
				},
				Header: make(http.Header),
			}, nil
		}
		// Attempt 2 would rebuild the body via GetBody before calling
		// base — but GetBody fails, so base is never reached here.
		t.Errorf("base called %d times; expected only 1 (GetBody failure short-circuits)", i)
		return newOKResp("unexpected"), nil
	})

	b := newBreaker(t, 5)
	r := newRetry(t, 3)
	rt := HTTPTransport(b, r, base)

	// Build a request that has Body AND GetBody, but GetBody errors.
	// PUT (idempotent — see #4002) so the method gate does not
	// preempt the GetBody-failure mechanism under test.
	pr, pw := io.Pipe()
	go func() {
		_, _ = pw.Write([]byte("payload"))
		_ = pw.Close()
	}()
	req, err := http.NewRequest(http.MethodPut, "http://example.test/", pr)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	// Inject a GetBody that always fails (simulates e.g. an unseekable stream
	// whose GetBody constructor errors on rewind).
	req.GetBody = func() (io.ReadCloser, error) {
		return nil, getBodyErr
	}

	resp, roundErr := rt.RoundTrip(req)
	if roundErr == nil {
		t.Fatalf("RoundTrip: expected error, got nil")
	}
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}

	// The prior 5xx response body MUST have been closed before doAttempt
	// returned the GetBody error. Before the fix this was 0 (leaked).
	if got := closes.Load(); got != 1 {
		t.Errorf("prior 5xx body closes after GetBody fail: got %d, want 1 (no connection leak, #2218)", got)
	}
}

// TestHTTPTransport_PanicInBase_ReleasesProbeSlot_2453 is the regression test
// for issue #2453. If base.RoundTrip (or a composed transport inside it)
// panics after the breaker granted a HalfOpen probe slot, Record must still be
// called so the probe slot is released. Without the fix, probeInFlight stays
// true and the breaker can never escape HalfOpen — a permanent outbound DoS.
//
// Before the fix: the breaker remains in HalfOpen with probeInFlight=true after
// the panic is recovered outside RoundTrip, causing every subsequent Allow to
// return ErrBreakerOpen forever.
//
// After the fix: a deferred Record(false) clears the probe slot before the
// panic propagates, so the breaker re-opens for the next cooldown window.
func TestHTTPTransport_PanicInBase_ReleasesProbeSlot_2453(t *testing.T) {
	const (
		failThreshold = 3
		cooldown      = 500 * time.Millisecond
	)

	// Build a breaker with a short cooldown so we can advance past it.
	b, clk := newTestBreaker(t, BreakerConfig{
		FailureThreshold: failThreshold,
		RollingWindow:    time.Second,
		Cooldown:         cooldown,
	})

	// Trip the breaker to Open via failThreshold failures.
	tripToOpen(t, b, failThreshold)

	// Advance past cooldown so the next Allow grants the HalfOpen probe.
	clk.advance(600 * time.Millisecond)

	if got := b.State(); got != StateOpen {
		t.Fatalf("expected Open before probe, got %v", got)
	}

	// base panics — simulating a buggy custom RoundTripper / codec.
	panicBase := roundTripperFunc(func(_ *http.Request) (*http.Response, error) {
		panic("simulated RoundTripper panic")
	})

	rt := HTTPTransport(b, nil, panicBase)

	// Call RoundTrip and recover the panic — mimics the behavior of the
	// gRPC RecoveryInterceptor or an http.Server handler recover above the
	// transport call. The process survives; the probe slot MUST be released.
	req := httptest.NewRequest(http.MethodGet, "http://downstream.internal/api", nil)
	func() {
		defer func() {
			if r := recover(); r == nil {
				t.Fatal("expected panic from panicBase; got none")
				return
			}
		}()
		resp, _ := rt.RoundTrip(req) //nolint:errcheck // panic path
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
	}()

	// After the probe-slot-leaking panic, the breaker should NOT be wedged
	// in HalfOpen with probeInFlight=true. Instead the deferred Record(false)
	// should have fired, transitioning back to Open (probe failed = re-open).
	// Subsequent Allow calls MUST NOT return ErrBreakerOpen forever — a new
	// cooldown window should eventually allow another probe.
	//
	// Immediately after the panic the breaker is back to Open (Record(false)
	// on a HalfOpen probe re-opens it). Another cooldown advance should grant
	// a new probe slot (not wedged HalfOpen).
	stateAfter := b.State()
	if stateAfter == StateHalfOpen {
		// HalfOpen after a panic = probeInFlight was never cleared = wedged.
		t.Fatalf("breaker wedged in HalfOpen after panic in base; probe slot leaked (issue #2453)")
	}
	// We expect StateOpen (Record(false) re-opens the breaker). Advance
	// past the new cooldown to confirm the breaker can issue a fresh probe.
	clk.advance(600 * time.Millisecond)
	if err := b.Allow(); err != nil {
		t.Errorf("Allow after panic+cooldown: %v; breaker should be able to probe again (not permanently wedged)", err)
	}
	// Clean up the probe slot we just took.
	b.Record(true) // simulate a successful probe → close the breaker
	if got := b.State(); got != StateClosed {
		t.Errorf("breaker state after successful probe: got %v, want Closed", got)
	}
}

// TestHTTPTransport_TwoPeerIsolation_AOpenDoesNotAffectB verifies the
// transport-layer view of per-peer isolation: tripping the billing
// breaker to Open (via consecutive 503s) must leave the inventory
// breaker Closed and must not block inventory requests from completing.
func TestHTTPTransport_TwoPeerIsolation_AOpenDoesNotAffectB(t *testing.T) {
	// billing peer always returns 503.
	var billingCalls int32
	billingBase := roundTripperFunc(func(_ *http.Request) (*http.Response, error) {
		billingCalls++
		return new5xxResp("billing-down"), nil
	})
	// inventory peer always returns 200.
	var inventoryCalls int32
	inventoryBase := roundTripperFunc(func(_ *http.Request) (*http.Response, error) {
		inventoryCalls++
		return newOKResp("inventory-ok"), nil
	})

	// Two independent breakers — one per peer. Threshold=2 so we can trip
	// quickly. No retry so each RoundTrip = exactly 1 breaker failure tick.
	breakerBilling := newBreaker(t, 2)
	breakerInventory := newBreaker(t, 2)
	retryNone := newRetry(t, 1)

	rtBilling := HTTPTransport(breakerBilling, retryNone, billingBase)
	rtInventory := HTTPTransport(breakerInventory, retryNone, inventoryBase)

	// Trip billing breaker: 2 failing requests → breakerBilling Open.
	for i := range 2 {
		req := httptest.NewRequest(http.MethodGet, "http://billing.internal/invoice", nil)
		resp, err := rtBilling.RoundTrip(req)
		if err != nil {
			t.Fatalf("billing RoundTrip #%d: %v", i, err)
		}
		_ = resp.Body.Close()
	}
	if got := breakerBilling.State(); got != StateOpen {
		t.Fatalf("breakerBilling: state=%v, want Open after 2 failures", got)
	}

	// Inventory breaker MUST still be Closed — no shared state with billing.
	if got := breakerInventory.State(); got != StateClosed {
		t.Errorf("breakerInventory: state=%v, want Closed (isolation violated)", got)
	}

	// An inventory request MUST succeed (breaker Closed, base returns 200).
	req := httptest.NewRequest(http.MethodGet, "http://inventory.internal/items", nil)
	resp, err := rtInventory.RoundTrip(req)
	if err != nil {
		t.Fatalf("inventory RoundTrip: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("inventory status: got %d, want 200", resp.StatusCode)
	}

	// billing transport MUST fail-fast (breaker Open, base never reached).
	billingCallsBefore := billingCalls
	req2 := httptest.NewRequest(http.MethodGet, "http://billing.internal/invoice", nil)
	resp2, err2 := rtBilling.RoundTrip(req2) //nolint:bodyclose // resp is nil when breaker is open
	if !errors.Is(err2, ErrBreakerOpen) {
		t.Errorf("billing post-trip: got err=%v, want ErrBreakerOpen", err2)
	}
	if resp2 != nil {
		t.Errorf("billing post-trip: resp=%v, want nil", resp2)
	}
	if billingCalls != billingCallsBefore {
		t.Errorf("billing base called after trip: calls went from %d to %d, want no change", billingCallsBefore, billingCalls)
	}
}

// TestHTTPTransport_Stashed5xxBodyClosedOnPanicPath_2961 is the
// regression test for issue #2961. When a 5xx response is stashed in
// lastResp and the NEXT attempt's GetBody panics before closeLast()
// runs at the top of that attempt, the stashed body must still be
// closed — otherwise the underlying TCP connection leaks.
//
// Scenario:
//   - Attempt 1: base returns 503 with a counting-closer body → stashed
//     in lastResp.
//   - Attempt 2: GetBody panics before closeLast() fires at the top of
//     doAttempt.
//   - The panic propagates (the caller recovers it, process survives).
//   - The stashed 503 body MUST have been closed via the deferred
//     closeLast() (panic-path guard added in #2961).
//
// Before the fix: the only defer in RoundTrip was the breaker-probe
// guard (Record(false)); closeLast was never deferred, so the stashed
// body leaked. After the fix: a `defer closeLast()` is added after the
// closeLast closure is defined, covering both the panic path and the
// normal return paths (normal paths nil out lastResp before returning so
// the defer is a no-op for caller-owned responses).
func TestHTTPTransport_Stashed5xxBodyClosedOnPanicPath_2961(t *testing.T) {
	var (
		baseCall atomic.Int32
		closes   atomic.Int32
	)

	base := roundTripperFunc(func(_ *http.Request) (*http.Response, error) {
		i := baseCall.Add(1)
		if i == 1 {
			// First attempt: 503 with a counting-closer body. The transport
			// stashes this in lastResp.
			return &http.Response{
				StatusCode: 503,
				Body: &countingCloser{
					r:      strings.NewReader("blip"),
					closes: &closes,
				},
				Header: make(http.Header),
			}, nil
		}
		// Should not be reached: the panic fires in GetBody before attempt 2
		// ever calls base.
		t.Errorf("base called %d times; expected only 1 (GetBody panic fires first)", i)
		return newOKResp("unexpected"), nil
	})

	b := newBreaker(t, 5)
	r := newRetry(t, 3)
	rt := HTTPTransport(b, r, base)

	// Build a request with Body + GetBody that panics on replay.
	// PUT (idempotent — see #4002) so the method gate does not
	// preempt the GetBody-panic mechanism under test.
	pr, pw := io.Pipe()
	go func() {
		_, _ = pw.Write([]byte("payload"))
		_ = pw.Close()
	}()
	req, err := http.NewRequest(http.MethodPut, "http://example.test/", pr)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	// Inject a GetBody that panics — simulates a caller-supplied GetBody
	// that was written incorrectly and panics on the retry path.
	req.GetBody = func() (io.ReadCloser, error) {
		panic("simulated panicking GetBody")
	}

	// Call RoundTrip and recover the panic — mimics the behavior of the
	// gRPC RecoveryInterceptor or an http.Server handler recover above
	// the transport call. The process survives; the stashed 5xx body
	// MUST have been closed by the deferred closeLast() (#2961).
	func() {
		defer func() {
			if rec := recover(); rec == nil {
				t.Fatal("expected panic from GetBody; got none")
				return
			}
		}()
		resp, _ := rt.RoundTrip(req) //nolint:errcheck // panic path
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
	}()

	// The stashed 503 body MUST have been closed by the deferred
	// closeLast() before the panic propagated. Before the fix this was
	// 0 (leaked), causing a TCP connection-pool leak per panicking call.
	if got := closes.Load(); got != 1 {
		t.Errorf("stashed 5xx body closes on panic path: got %d, want 1 (no connection leak, #2961)", got)
	}
}
