package resilience

// #5630 (runtime half): the HTTP resilience transport had no breaker-owned
// stall budget, so a peer that accepts the connection and never answers
// ended in the caller's own deadline (NEUTRAL) and never tripped the breaker
// for callers that carry a deadline. WithAttemptTimeout gives each attempt
// min(budget, the caller's remaining time) up to the response headers, and
// its expiry is a breaker FAILURE. The body read is never cut.

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// budgetBreaker5630 is a breaker with the given threshold and a window and
// cooldown no test outlives.
func budgetBreaker5630(t *testing.T, threshold int) *Breaker {
	t.Helper()
	b, err := NewBreaker(BreakerConfig{FailureThreshold: threshold, RollingWindow: time.Minute, Cooldown: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// withFailure5630 records one failure on b, so a later change to its history
// is visible.
func withFailure5630(t *testing.T, b *Breaker) *Breaker {
	t.Helper()
	tok, err := b.AllowToken()
	if err != nil {
		t.Fatal(err)
	}
	b.RecordToken(tok, false)
	return b
}

// wantOwned5630 asserts err is the breaker-owned budget expiry for budget.
func wantOwned5630(t *testing.T, err error, budget time.Duration) {
	t.Helper()
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v: want the owned budget expiry (Is DeadlineExceeded, not Canceled)", err)
	}
	if want := budget.String() + " attempt budget"; !strings.Contains(err.Error(), want) {
		t.Fatalf("err=%v: want it to name the %s", err, want)
	}
}

// wantNotOwned5630 asserts err is not a budget expiry: the budget never armed.
func wantNotOwned5630(t *testing.T, err error) {
	t.Helper()
	if err == nil || strings.Contains(err.Error(), "attempt budget") {
		t.Fatalf("err=%v: want the caller's own error, not an attempt-budget expiry", err)
	}
}

// causeOf5630 is the error a ctx-honouring base returns: the ctx's cause, as
// http.Transport does.
func causeOf5630(c context.Context) error { return context.Cause(c) }

// watchdog5630 is a caller ctx with NO deadline that is cancelled after d, so
// a test against the unbudgeted stub ends instead of hanging.
func watchdog5630(t *testing.T, d time.Duration) context.Context {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stop := time.AfterFunc(d, cancel)
	t.Cleanup(func() { stop.Stop(); cancel() })
	return ctx
}

// Test 1: a stalled peer under a long caller deadline fails fast as a FAILURE.
func TestHTTPAttemptBudget_StalledPeerTripsUnderCallerDeadline_5630(t *testing.T) {
	srv := h6StalledServer(t)
	tr := &http.Transport{}
	t.Cleanup(tr.CloseIdleConnections)
	b := budgetBreaker5630(t, 1)
	client := &http.Client{Transport: HTTPTransport(b, nil, tr, WithAttemptTimeout(50*time.Millisecond))}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	resp, err := client.Do(req)
	elapsed := time.Since(start)
	if resp != nil {
		_ = resp.Body.Close()
	}
	wantOwned5630(t, err, 50*time.Millisecond)
	var ue *url.Error
	if !errors.As(err, &ue) || !ue.Timeout() {
		t.Fatalf("err=%v: want a *url.Error whose Timeout() is true", err)
	}
	if elapsed >= time.Second {
		t.Fatalf("the stalled call took %v under a 50ms budget", elapsed)
	}
	if got := b.State(); got != StateOpen {
		t.Fatalf("a stall past the owned budget is a peer failure: state=%v, want Open", got)
	}
}

// Test 2: the generated client shape. Client.Timeout above the budget lets
// it arm; equal to the budget, the caller always binds first.
func TestHTTPAttemptBudget_GeneratedClientShape_5630(t *testing.T) {
	const budget = 50 * time.Millisecond
	t.Run("Client.Timeout twice the budget trips the breaker", func(t *testing.T) {
		srv := h6StalledServer(t)
		tr := &http.Transport{}
		t.Cleanup(tr.CloseIdleConnections)
		b := budgetBreaker5630(t, 1)
		client := &http.Client{Transport: HTTPTransport(b, nil, tr, WithAttemptTimeout(budget)), Timeout: 2 * budget}
		resp, err := client.Get(srv.URL)
		if resp != nil {
			_ = resp.Body.Close()
		}
		wantOwned5630(t, err, budget)
		if got := b.State(); got != StateOpen {
			t.Fatalf("state=%v, want Open", got)
		}
	})
	t.Run("Client.Timeout equal to the budget stays neutral", func(t *testing.T) {
		// The base honours the request ctx only. A real *http.Transport
		// also watches the legacy Request.Cancel timer that http.Client
		// sets for a wrapped transport, which can surface the expiry as
		// "net/http: request canceled" (TestH6_HTTP_ClientTimeoutIsNeverSuccess);
		// that race is not what this control pins.
		b := withFailure5630(t, budgetBreaker5630(t, 2))
		client := &http.Client{Transport: HTTPTransport(b, nil, h6Stalled(causeOf5630), WithAttemptTimeout(budget)), Timeout: budget}
		resp, err := client.Get("http://example.test/")
		if resp != nil {
			_ = resp.Body.Close()
		}
		wantNotOwned5630(t, err)
		if got := failureCount(b); got != 1 || b.State() != StateClosed {
			t.Fatalf("a caller-bound stall changed the history: state=%v failures=%d, want closed/1", b.State(), got)
		}
	})
}

// Test 3: the budget stops at the response headers. A body far slower than
// the budget is read to the end, the call is a SUCCESS, and the attempt ctx
// lives until EOF or Close. A context.WithTimeoutCause budget fails this.
func TestHTTPAttemptBudget_LongBodyIsNotCut_5630(t *testing.T) {
	const budget = 10 * time.Millisecond
	const gap = 4 * budget
	for _, closeEarly := range []bool{false, true} {
		name := "read to EOF"
		if closeEarly {
			name = "closed after three chunks"
		}
		t.Run(name, func(t *testing.T) {
			b := h6Breaker(t, 1, 20*time.Millisecond)
			h6Trip(t, b)
			pr, pw := io.Pipe()
			go func() {
				for i := range 10 {
					time.Sleep(gap)
					if _, err := fmt.Fprintf(pw, "chunk%d;", i); err != nil {
						return
					}
				}
				_ = pw.Close()
			}()
			var attemptCtx context.Context
			base := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
				attemptCtx = r.Context()
				return &http.Response{StatusCode: http.StatusOK, Body: pr, Header: make(http.Header)}, nil
			})
			rt := HTTPTransport(b, nil, base, WithAttemptTimeout(budget))
			resp, err := rt.RoundTrip(h6HTTPReq(t, context.Background(), http.MethodGet))
			if err != nil {
				t.Fatalf("headers arrived at once, yet err=%v", err)
			}
			var got strings.Builder
			buf := make([]byte, 64)
			for {
				n, rerr := resp.Body.Read(buf)
				got.Write(buf[:n])
				if rerr == io.EOF {
					break
				}
				if rerr != nil {
					t.Fatalf("the body read was cut after %q: %v", got.String(), rerr)
				}
				if attemptCtx.Err() != nil {
					t.Fatalf("the attempt ctx ended mid-read (cause %v) after %q", context.Cause(attemptCtx), got.String())
				}
				if closeEarly && strings.Count(got.String(), ";") == 3 {
					break
				}
			}
			if closeEarly {
				if attemptCtx.Err() != nil {
					t.Fatal("the attempt ctx ended before Close")
				}
				_ = resp.Body.Close()
			} else {
				_ = resp.Body.Close()
				if want := "chunk0;chunk1;chunk2;chunk3;chunk4;chunk5;chunk6;chunk7;chunk8;chunk9;"; got.String() != want {
					t.Fatalf("body=%q, want all ten chunks", got.String())
				}
			}
			if attemptCtx.Err() == nil {
				t.Fatal("the attempt ctx was not released at EOF / Close")
				return
			}
			if s := b.State(); s != StateClosed {
				t.Fatalf("a 200 whose body outlasts the budget is a SUCCESS: state=%v, want Closed", s)
			}
		})
	}
}

// Test 4: every off switch leaves the call to the caller's own deadline.
func TestHTTPAttemptBudget_OffSwitches_5630(t *testing.T) {
	keep := func(c context.Context) context.Context { return c }
	for _, tc := range []struct {
		name string
		opts []HTTPTransportOption
		ctx  func(context.Context) context.Context
	}{
		{"option omitted", nil, keep},
		{"a nil option is skipped", []HTTPTransportOption{nil}, keep},
		{"WithAttemptTimeout(0)", []HTTPTransportOption{WithAttemptTimeout(0)}, keep},
		{"WithAttemptTimeout(-1)", []HTTPTransportOption{WithAttemptTimeout(-1)}, keep},
		{"ContextWithAttemptTimeout(ctx, 0) over a configured budget", []HTTPTransportOption{WithAttemptTimeout(20 * time.Millisecond)},
			func(c context.Context) context.Context { return ContextWithAttemptTimeout(c, 0) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := withFailure5630(t, budgetBreaker5630(t, 2))
			ctx, cancel := context.WithTimeout(tc.ctx(context.Background()), 150*time.Millisecond)
			defer cancel()
			var sawCallerCtx atomic.Bool
			base := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
				sawCallerCtx.Store(r.Context() == ctx)
				<-r.Context().Done()
				return nil, context.Cause(r.Context())
			})
			err := h6Do(HTTPTransport(b, nil, base, tc.opts...), h6HTTPReq(t, ctx, http.MethodGet))
			wantNotOwned5630(t, err)
			if !sawCallerCtx.Load() {
				t.Fatal("the base did not receive the caller's own ctx")
			}
			if got := failureCount(b); got != 1 || b.State() != StateClosed {
				t.Fatalf("history changed: state=%v failures=%d, want closed/1", b.State(), got)
			}
		})
	}
}

// Test 5: a caller with no more time than the budget binds; nothing arms.
func TestHTTPAttemptBudget_CallerBinds_5630(t *testing.T) {
	for _, tc := range []struct {
		name             string
		deadline, budget time.Duration
	}{
		{"a 40ms caller deadline under a 5s budget", 40 * time.Millisecond, 5 * time.Second},
		{"a caller deadline equal to the budget", 60 * time.Millisecond, 60 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := h6Breaker(t, 1, 20*time.Millisecond)
			h6Trip(t, b)
			ctx, cancel := context.WithTimeout(context.Background(), tc.deadline)
			defer cancel()
			var sawCallerCtx atomic.Bool
			base := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
				sawCallerCtx.Store(r.Context() == ctx)
				<-r.Context().Done()
				return nil, context.Cause(r.Context())
			})
			err := h6Do(HTTPTransport(b, nil, base, WithAttemptTimeout(tc.budget)), h6HTTPReq(t, ctx, http.MethodGet))
			wantNotOwned5630(t, err)
			if !sawCallerCtx.Load() {
				t.Fatal("a binding caller deadline must reach the base as the caller's own ctx")
			}
			h6WantNeutralProbe(t, b, tc.name)
		})
	}
}

// Test 6: who ended the attempt first decides the verdict.
func TestHTTPAttemptBudget_CallerCancelVersusLatch_5630(t *testing.T) {
	t.Run("a caller cancel mid-stall is neutral", func(t *testing.T) {
		b := h6Breaker(t, 1, 20*time.Millisecond)
		h6Trip(t, b)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		w := &h6Wire{b: b, end: cancel}
		err := h6Do(HTTPTransport(b, nil, w.stalled(causeOf5630), WithAttemptTimeout(5*time.Second)), h6HTTPReq(t, ctx, http.MethodGet))
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err=%v, want the caller's Canceled", err)
		}
		w.wantProbeOnWire(t)
		h6WantNeutralProbe(t, b, "caller cancel before the budget")
	})
	t.Run("a caller cancel after the budget latched stays a failure", func(t *testing.T) {
		b := budgetBreaker5630(t, 1)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		base := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
			<-r.Context().Done()
			cancel() // the caller hangs up after the budget fired
			return nil, context.Cause(r.Context())
		})
		err := h6Do(HTTPTransport(b, nil, base, WithAttemptTimeout(30*time.Millisecond)), h6HTTPReq(t, ctx, http.MethodGet))
		wantOwned5630(t, err, 30*time.Millisecond)
		if got := b.State(); got != StateOpen {
			t.Fatalf("the latched budget expiry was laundered by a later cancel: state=%v, want Open", got)
		}
	})
}

// Test 7: headers that arrive the instant the timer fires lose,
// deterministically: the response is discarded and the call is a FAILURE.
func TestHTTPAttemptBudget_HeadersRacingTheTimer_5630(t *testing.T) {
	b := budgetBreaker5630(t, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var closes atomic.Int32
	base := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done() // the budget's cause is latched
		return &http.Response{StatusCode: http.StatusOK, Body: &countingCloser{r: strings.NewReader("late"), closes: &closes}, Header: make(http.Header)}, nil
	})
	resp, err := HTTPTransport(b, nil, base, WithAttemptTimeout(20*time.Millisecond)).RoundTrip(h6HTTPReq(t, ctx, http.MethodGet))
	if resp != nil {
		_ = resp.Body.Close()
		t.Fatalf("a response that lost the race was returned: status=%d", resp.StatusCode)
	}
	wantOwned5630(t, err, 20*time.Millisecond)
	if got := closes.Load(); got != 1 {
		t.Fatalf("the discarded response body was closed %d times, want 1", got)
	}
	if got := b.State(); got != StateOpen {
		t.Fatalf("state=%v, want Open", got)
	}
}

// Test 8: a caller ctx whose cause merely LOOKS like the budget's (the same
// type, a different value) is still the caller ending the call.
func TestHTTPAttemptBudget_ForgedCauseIsNeutral_5630(t *testing.T) {
	forged := &attemptTimeoutError{d: 5 * time.Second}
	t.Run("WithCancelCause", func(t *testing.T) {
		b := h6Breaker(t, 1, 20*time.Millisecond)
		h6Trip(t, b)
		ctx, cancel := context.WithCancelCause(context.Background())
		defer cancel(nil)
		w := &h6Wire{b: b, end: func() { cancel(forged) }}
		_ = h6Do(HTTPTransport(b, nil, w.stalled(causeOf5630), WithAttemptTimeout(5*time.Second)), h6HTTPReq(t, ctx, http.MethodGet))
		w.wantProbeOnWire(t)
		h6WantNeutralProbe(t, b, "a WithCancelCause caller with a forged cause")
	})
	t.Run("WithTimeoutCause", func(t *testing.T) {
		b := h6Breaker(t, 1, 20*time.Millisecond)
		h6Trip(t, b)
		ctx, expire := h6NewExpiring(t, forged)
		w := &h6Wire{b: b, end: expire}
		// The budget is far longer than the caller's one-minute deadline.
		_ = h6Do(HTTPTransport(b, nil, w.stalled(causeOf5630), WithAttemptTimeout(time.Hour)), h6HTTPReq(t, ctx, http.MethodGet))
		w.wantProbeOnWire(t)
		h6WantNeutralProbe(t, b, "a WithTimeoutCause caller with a forged cause")
	})
}

// Test 9: an inner transport that inherits the outer attempt's ctx sees the
// outer budget as its caller ending the call: inner NEUTRAL, outer FAILURE.
func TestHTTPAttemptBudget_NestedTransport_5630(t *testing.T) {
	inner := h6Breaker(t, 1, 20*time.Millisecond)
	h6Trip(t, inner)
	outer := budgetBreaker5630(t, 1)
	innerRT := HTTPTransport(inner, nil, h6Stalled(causeOf5630), WithAttemptTimeout(10*time.Second))
	outerBase := roundTripperFunc(func(r *http.Request) (*http.Response, error) { return innerRT.RoundTrip(r) })
	err := h6Do(HTTPTransport(outer, nil, outerBase, WithAttemptTimeout(30*time.Millisecond)), h6HTTPReq(t, watchdog5630(t, 2*time.Second), http.MethodGet))
	wantOwned5630(t, err, 30*time.Millisecond)
	if got := outer.State(); got != StateOpen {
		t.Fatalf("outer: state=%v, want Open", got)
	}
	h6WantNeutralProbe(t, inner, "the inner transport under the outer budget")
}

// Test 10: a streaming request body cannot be replayed, so no budget arms.
func TestHTTPAttemptBudget_StreamingBodyIsNotBudgeted_5630(t *testing.T) {
	b := h6Breaker(t, 1, 20*time.Millisecond)
	h6Trip(t, b)
	pr, pw := io.Pipe()
	t.Cleanup(func() { _ = pw.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://example.test/", pr)
	if err != nil {
		t.Fatal(err)
	}
	if req.GetBody != nil {
		t.Fatal("fixture: an io.Pipe body must have no GetBody")
	}
	var sawCallerCtx atomic.Bool
	base := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		sawCallerCtx.Store(r.Context() == ctx)
		<-r.Context().Done()
		return nil, context.Cause(r.Context())
	})
	err = h6Do(HTTPTransport(b, nil, base, WithAttemptTimeout(20*time.Millisecond)), req)
	wantNotOwned5630(t, err)
	if !sawCallerCtx.Load() {
		t.Fatal("a non-replayable body must reach the base under the caller's own ctx")
	}
	h6WantNeutralProbe(t, b, "a streaming body stalled to the caller's deadline")
}

// Test 11: attempt 1's 5xx body is closed and its ctx released before
// attempt 2 arms a fresh budget, which then expires as the FAILURE.
func TestHTTPAttemptBudget_FreshBudgetPerAttempt_5630(t *testing.T) {
	b := budgetBreaker5630(t, 2)
	var calls, closes atomic.Int32
	var firstCtx context.Context
	var firstReleased, firstClosed, secondFresh atomic.Bool
	base := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		if calls.Add(1) == 1 {
			firstCtx = r.Context()
			return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: &countingCloser{r: strings.NewReader("busy"), closes: &closes}, Header: make(http.Header)}, nil
		}
		firstReleased.Store(firstCtx.Err() != nil)
		firstClosed.Store(closes.Load() == 1)
		secondFresh.Store(r.Context().Err() == nil && r.Context() != firstCtx)
		<-r.Context().Done()
		return nil, context.Cause(r.Context())
	})
	err := h6Do(HTTPTransport(b, newRetry(t, 2), base, WithAttemptTimeout(30*time.Millisecond)), h6HTTPReq(t, watchdog5630(t, 2*time.Second), http.MethodGet))
	wantOwned5630(t, err, 30*time.Millisecond)
	if got := calls.Load(); got != 2 {
		t.Fatalf("attempts=%d, want 2 (an owned expiry is not retried)", got)
	}
	if !firstClosed.Load() || !firstReleased.Load() {
		t.Fatalf("before attempt 2: attempt 1 body closed=%v, ctx released=%v; want both", firstClosed.Load(), firstReleased.Load())
	}
	if !secondFresh.Load() {
		t.Fatal("attempt 2 did not get a fresh, live attempt ctx")
	}
	if got := failureCount(b); got != 1 {
		t.Fatalf("the call must be ONE breaker failure, got %d", got)
	}
}

// Test 12: a 101 upgrade body keeps io.Writer through the wrapper, and the
// attempt ctx is released when it is closed.
func TestHTTPAttemptBudget_UpgradeBodyStaysWritable_5630(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, brw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = brw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: echo5630\r\n\r\n")
		_ = brw.Flush()
		for {
			line, err := brw.ReadString('\n')
			if err != nil {
				return
			}
			_, _ = brw.WriteString(line)
			_ = brw.Flush()
		}
	}))
	t.Cleanup(srv.Close)
	tr := &http.Transport{}
	t.Cleanup(tr.CloseIdleConnections)
	b := h6Breaker(t, 1, 20*time.Millisecond)
	h6Trip(t, b)
	var attemptCtx context.Context
	base := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		attemptCtx = r.Context()
		return tr.RoundTrip(r)
	})
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "echo5630")
	resp, err := HTTPTransport(b, nil, base, WithAttemptTimeout(5*time.Second)).RoundTrip(req)
	if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("upgrade: resp=%v err=%v", resp, err)
	}
	rwc, ok := resp.Body.(io.ReadWriteCloser)
	if !ok {
		_ = resp.Body.Close()
		t.Fatalf("the 101 body lost io.Writer: %T", resp.Body)
	}
	if _, err := io.WriteString(rwc, "ping5630\n"); err != nil {
		t.Fatalf("write over the upgraded conn: %v", err)
	}
	line, err := bufio.NewReader(rwc).ReadString('\n')
	if err != nil || line != "ping5630\n" {
		t.Fatalf("echo over the upgraded conn: %q, %v", line, err)
	}
	if attemptCtx.Err() != nil {
		t.Fatal("the attempt ctx ended while the upgraded conn was in use")
	}
	_ = rwc.Close()
	if attemptCtx.Err() == nil {
		t.Fatal("Close did not release the attempt ctx")
		return
	}
	if got := b.State(); got != StateClosed {
		t.Fatalf("a 101 is a peer answer: state=%v, want Closed", got)
	}
}

// Test 13: a panic in the base releases the attempt ctx (the timer is
// stopped) and settles FAILURE exactly once.
func TestHTTPAttemptBudget_PanicInBase_5630(t *testing.T) {
	b := budgetBreaker5630(t, 2)
	var attemptCtx context.Context
	base := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		attemptCtx = r.Context()
		panic("boom5630")
	})
	rt := HTTPTransport(b, nil, base, WithAttemptTimeout(5*time.Second))
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("the base's panic must propagate")
				return
			}
		}()
		_ = h6Do(rt, h6HTTPReq(t, context.Background(), http.MethodGet))
	}()
	if attemptCtx.Err() == nil {
		t.Fatal("the attempt ctx leaked past the panic")
		return
	}
	if c := context.Cause(attemptCtx); !errors.Is(c, context.Canceled) {
		t.Fatalf("attempt ctx cause=%v, want the panic path's release (Canceled), not the timer", c)
	}
	if got := failureCount(b); got != 1 {
		t.Fatalf("the panic settled %d failures, want exactly 1", got)
	}
}

// Test 14: ContextWithAttemptTimeout raises the budget, and a value below the
// client's budget is ignored.
func TestHTTPAttemptBudget_ContextOverrideRaisesOnly_5630(t *testing.T) {
	const configured = 50 * time.Millisecond
	for _, tc := range []struct {
		name               string
		override, wantBudg time.Duration
	}{
		{"a longer override raises the budget", 200 * time.Millisecond, 200 * time.Millisecond},
		{"a shorter override is ignored", 10 * time.Millisecond, configured},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := budgetBreaker5630(t, 1)
			ctx, cancel := context.WithTimeout(ContextWithAttemptTimeout(context.Background(), tc.override), 2*time.Second)
			defer cancel()
			start := time.Now()
			err := h6Do(HTTPTransport(b, nil, h6Stalled(causeOf5630), WithAttemptTimeout(configured)), h6HTTPReq(t, ctx, http.MethodGet))
			elapsed := time.Since(start)
			wantOwned5630(t, err, tc.wantBudg)
			if elapsed < tc.wantBudg || elapsed >= time.Second {
				t.Fatalf("expired after %v, want about %v", elapsed, tc.wantBudg)
			}
			if got := b.State(); got != StateOpen {
				t.Fatalf("state=%v, want Open", got)
			}
		})
	}
}
