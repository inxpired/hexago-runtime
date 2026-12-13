package resilience

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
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

// UnaryClientDeadlineInterceptor stood aside whenever the caller
// carried any deadline, so a caller with a long deadline against a stalled
// peer waited the whole deadline on every attempt and ended with its own
// DeadlineExceeded, which the breaker reads as NEUTRAL: it never tripped for
// such callers. Each unary attempt now gets min(budget, the caller's
// remaining time), and the budget's expiry is a breaker FAILURE.

// wantOwnedGRPC asserts err is the budget's DeadlineExceeded status
// naming budget.
func wantOwnedGRPC(t *testing.T, err error, budget time.Duration) {
	t.Helper()
	if got := status.Code(err); got != codes.DeadlineExceeded {
		t.Fatalf("code=%v err=%v, want DeadlineExceeded", got, err)
	}
	if want := budget.String() + " attempt budget"; !strings.Contains(err.Error(), want) {
		t.Fatalf("err=%v: want it to name the %s", err, want)
	}
}

// stallInvoker waits for the attempt ctx to end and returns its error,
// as a raw invoker would.
func stallInvoker(ctx context.Context, _ string, _, _ any, _ *grpc.ClientConn, _ ...grpc.CallOption) error {
	<-ctx.Done()
	return ctx.Err()
}

// G1: a stalled peer under a long caller deadline fails fast as a FAILURE.
func TestGRPCAttemptBudget_StalledPeerTripsUnderCallerDeadline(t *testing.T) {
	ts := stallingServer(t)
	b := budgetBreaker(t, 1)
	conn := ts.dial(t, generatedShapeDialOpts(b, 50*time.Millisecond)...)
	waitReady(t, conn)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	start := time.Now()
	_, err := echoUnary(ctx, conn, "hi")
	elapsed := time.Since(start)
	wantOwnedGRPC(t, err, 50*time.Millisecond)
	if elapsed >= time.Second {
		t.Fatalf("the stalled call took %v under a 50ms budget", elapsed)
	}
	if got := b.State(); got != StateOpen {
		t.Fatalf("a stall past the owned budget is a peer failure: state=%v, want Open", got)
	}
}

// G3: ContextWithAttemptTimeout(ctx, 0) switches the budget off for the call.
func TestGRPCAttemptBudget_ContextOverrideZeroDisables(t *testing.T) {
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
		b := withFailure(t, budgetBreaker(t, 2))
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
func TestGRPCAttemptBudget_PeerAnswerAtExpiryIsKept(t *testing.T) {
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
func TestGRPCAttemptBudget_RetriedAttemptsEachBudgeted(t *testing.T) {
	const d = 50 * time.Millisecond
	ts := stallingServer(t)
	b := budgetBreaker(t, 2)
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
	wantOwnedGRPC(t, err, d)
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
func TestGRPCAttemptBudget_OwnedErrorIsRetryable(t *testing.T) {
	err := UnaryClientDeadlineInterceptor(20*time.Millisecond)(context.Background(), "/m", nil, nil, nil, stallInvoker)
	wantOwnedGRPC(t, err, 20*time.Millisecond)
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
// the deadline is not after time.Now(). It is still the budget's
// expiry, named as such. The invoker returns that reset the moment the
// attempt deadline passes, usually before the timer has fired.
func TestGRPCAttemptBudget_ResetBeforeTheTimerIsOwned(t *testing.T) {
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
		wantOwnedGRPC(t, err, 20*time.Millisecond)
	}
}

// G7: the budget is a real deadline on the attempt ctx, so it rides
// grpc-timeout and the server's handler ctx is bounded by it too.
func TestGRPCAttemptBudget_ServerSeesTheBudget(t *testing.T) {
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

	b := budgetBreaker(t, 1)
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

// Runtime half: the HTTP resilience transport had no breaker-owned
// stall budget, so a peer that accepts the connection and never answers
// ended in the caller's own deadline (NEUTRAL) and never tripped the breaker
// for callers that carry a deadline. WithAttemptTimeout gives each attempt
// min(budget, the caller's remaining time) up to the response headers, and
// its expiry is a breaker FAILURE. The body read is never cut.

// budgetBreaker is a breaker with the given threshold and a window and
// cooldown no test outlives.
func budgetBreaker(t *testing.T, threshold int) *Breaker {
	t.Helper()
	b, err := NewBreaker(BreakerConfig{FailureThreshold: threshold, RollingWindow: time.Minute, Cooldown: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// withFailure records one failure on b, so a later change to its history
// is visible.
func withFailure(t *testing.T, b *Breaker) *Breaker {
	t.Helper()
	tok, err := b.AllowToken()
	if err != nil {
		t.Fatal(err)
	}
	b.RecordToken(tok, false)
	return b
}

// wantOwned asserts err is the breaker-owned budget expiry for budget.
func wantOwned(t *testing.T, err error, budget time.Duration) {
	t.Helper()
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v: want the owned budget expiry (Is DeadlineExceeded, not Canceled)", err)
	}
	if want := budget.String() + " attempt budget"; !strings.Contains(err.Error(), want) {
		t.Fatalf("err=%v: want it to name the %s", err, want)
	}
}

// wantNotOwned asserts err is not a budget expiry: the budget never armed.
func wantNotOwned(t *testing.T, err error) {
	t.Helper()
	if err == nil || strings.Contains(err.Error(), "attempt budget") {
		t.Fatalf("err=%v: want the caller's own error, not an attempt-budget expiry", err)
	}
}

// causeOf is the error a ctx-honouring base returns: the ctx's cause, as
// http.Transport does.
func causeOf(c context.Context) error { return context.Cause(c) }

// watchdog is a caller ctx with NO deadline that is cancelled after d, so
// a test against the unbudgeted stub ends instead of hanging.
func watchdog(t *testing.T, d time.Duration) context.Context {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stop := time.AfterFunc(d, cancel)
	t.Cleanup(func() { stop.Stop(); cancel() })
	return ctx
}

// Test 1: a stalled peer under a long caller deadline fails fast as a FAILURE.
func TestHTTPAttemptBudget_StalledPeerTripsUnderCallerDeadline(t *testing.T) {
	srv := h6StalledServer(t)
	tr := &http.Transport{}
	t.Cleanup(tr.CloseIdleConnections)
	b := budgetBreaker(t, 1)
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
	wantOwned(t, err, 50*time.Millisecond)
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
func TestHTTPAttemptBudget_GeneratedClientShape(t *testing.T) {
	const budget = 50 * time.Millisecond
	t.Run("Client.Timeout twice the budget trips the breaker", func(t *testing.T) {
		srv := h6StalledServer(t)
		tr := &http.Transport{}
		t.Cleanup(tr.CloseIdleConnections)
		b := budgetBreaker(t, 1)
		client := &http.Client{Transport: HTTPTransport(b, nil, tr, WithAttemptTimeout(budget)), Timeout: 2 * budget}
		resp, err := client.Get(srv.URL)
		if resp != nil {
			_ = resp.Body.Close()
		}
		wantOwned(t, err, budget)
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
		b := withFailure(t, budgetBreaker(t, 2))
		client := &http.Client{Transport: HTTPTransport(b, nil, h6Stalled(causeOf), WithAttemptTimeout(budget)), Timeout: budget}
		resp, err := client.Get("http://example.test/")
		if resp != nil {
			_ = resp.Body.Close()
		}
		wantNotOwned(t, err)
		if got := failureCount(b); got != 1 || b.State() != StateClosed {
			t.Fatalf("a caller-bound stall changed the history: state=%v failures=%d, want closed/1", b.State(), got)
		}
	})
}

// Test 3: the budget stops at the response headers. A body far slower than
// the budget is read to the end, the call is a SUCCESS, and the attempt ctx
// lives until EOF or Close. A context.WithTimeoutCause budget fails this.
func TestHTTPAttemptBudget_LongBodyIsNotCut(t *testing.T) {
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
func TestHTTPAttemptBudget_OffSwitches(t *testing.T) {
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
			b := withFailure(t, budgetBreaker(t, 2))
			ctx, cancel := context.WithTimeout(tc.ctx(context.Background()), 150*time.Millisecond)
			defer cancel()
			var sawCallerCtx atomic.Bool
			base := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
				sawCallerCtx.Store(r.Context() == ctx)
				<-r.Context().Done()
				return nil, context.Cause(r.Context())
			})
			err := h6Do(HTTPTransport(b, nil, base, tc.opts...), h6HTTPReq(t, ctx, http.MethodGet))
			wantNotOwned(t, err)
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
func TestHTTPAttemptBudget_CallerBinds(t *testing.T) {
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
			wantNotOwned(t, err)
			if !sawCallerCtx.Load() {
				t.Fatal("a binding caller deadline must reach the base as the caller's own ctx")
			}
			h6WantNeutralProbe(t, b, tc.name)
		})
	}
}

// Test 6: who ended the attempt first decides the verdict.
func TestHTTPAttemptBudget_CallerCancelVersusLatch(t *testing.T) {
	t.Run("a caller cancel mid-stall is neutral", func(t *testing.T) {
		b := h6Breaker(t, 1, 20*time.Millisecond)
		h6Trip(t, b)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		w := &h6Wire{b: b, end: cancel}
		err := h6Do(HTTPTransport(b, nil, w.stalled(causeOf), WithAttemptTimeout(5*time.Second)), h6HTTPReq(t, ctx, http.MethodGet))
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err=%v, want the caller's Canceled", err)
		}
		w.wantProbeOnWire(t)
		h6WantNeutralProbe(t, b, "caller cancel before the budget")
	})
	t.Run("a caller cancel after the budget latched stays a failure", func(t *testing.T) {
		b := budgetBreaker(t, 1)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		base := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
			<-r.Context().Done()
			cancel() // the caller hangs up after the budget fired
			return nil, context.Cause(r.Context())
		})
		err := h6Do(HTTPTransport(b, nil, base, WithAttemptTimeout(30*time.Millisecond)), h6HTTPReq(t, ctx, http.MethodGet))
		wantOwned(t, err, 30*time.Millisecond)
		if got := b.State(); got != StateOpen {
			t.Fatalf("the latched budget expiry was laundered by a later cancel: state=%v, want Open", got)
		}
	})
}

// Test 7: headers that arrive the instant the timer fires lose,
// deterministically: the response is discarded and the call is a FAILURE.
func TestHTTPAttemptBudget_HeadersRacingTheTimer(t *testing.T) {
	b := budgetBreaker(t, 1)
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
	wantOwned(t, err, 20*time.Millisecond)
	if got := closes.Load(); got != 1 {
		t.Fatalf("the discarded response body was closed %d times, want 1", got)
	}
	if got := b.State(); got != StateOpen {
		t.Fatalf("state=%v, want Open", got)
	}
}

// Test 8: a caller ctx whose cause merely LOOKS like the budget's (the same
// type, a different value) is still the caller ending the call.
func TestHTTPAttemptBudget_ForgedCauseIsNeutral(t *testing.T) {
	forged := &attemptTimeoutError{d: 5 * time.Second}
	t.Run("WithCancelCause", func(t *testing.T) {
		b := h6Breaker(t, 1, 20*time.Millisecond)
		h6Trip(t, b)
		ctx, cancel := context.WithCancelCause(context.Background())
		defer cancel(nil)
		w := &h6Wire{b: b, end: func() { cancel(forged) }}
		_ = h6Do(HTTPTransport(b, nil, w.stalled(causeOf), WithAttemptTimeout(5*time.Second)), h6HTTPReq(t, ctx, http.MethodGet))
		w.wantProbeOnWire(t)
		h6WantNeutralProbe(t, b, "a WithCancelCause caller with a forged cause")
	})
	t.Run("WithTimeoutCause", func(t *testing.T) {
		b := h6Breaker(t, 1, 20*time.Millisecond)
		h6Trip(t, b)
		ctx, expire := h6NewExpiring(t, forged)
		w := &h6Wire{b: b, end: expire}
		// The budget is far longer than the caller's one-minute deadline.
		_ = h6Do(HTTPTransport(b, nil, w.stalled(causeOf), WithAttemptTimeout(time.Hour)), h6HTTPReq(t, ctx, http.MethodGet))
		w.wantProbeOnWire(t)
		h6WantNeutralProbe(t, b, "a WithTimeoutCause caller with a forged cause")
	})
}

// Test 9: an inner transport that inherits the outer attempt's ctx sees the
// outer budget as its caller ending the call: inner NEUTRAL, outer FAILURE.
func TestHTTPAttemptBudget_NestedTransport(t *testing.T) {
	inner := h6Breaker(t, 1, 20*time.Millisecond)
	h6Trip(t, inner)
	outer := budgetBreaker(t, 1)
	innerRT := HTTPTransport(inner, nil, h6Stalled(causeOf), WithAttemptTimeout(10*time.Second))
	outerBase := roundTripperFunc(func(r *http.Request) (*http.Response, error) { return innerRT.RoundTrip(r) })
	err := h6Do(HTTPTransport(outer, nil, outerBase, WithAttemptTimeout(30*time.Millisecond)), h6HTTPReq(t, watchdog(t, 2*time.Second), http.MethodGet))
	wantOwned(t, err, 30*time.Millisecond)
	if got := outer.State(); got != StateOpen {
		t.Fatalf("outer: state=%v, want Open", got)
	}
	h6WantNeutralProbe(t, inner, "the inner transport under the outer budget")
}

// Test 10: a streaming request body cannot be replayed, so no budget arms.
func TestHTTPAttemptBudget_StreamingBodyIsNotBudgeted(t *testing.T) {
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
	wantNotOwned(t, err)
	if !sawCallerCtx.Load() {
		t.Fatal("a non-replayable body must reach the base under the caller's own ctx")
	}
	h6WantNeutralProbe(t, b, "a streaming body stalled to the caller's deadline")
}

// Test 11: attempt 1's 5xx body is closed and its ctx released before
// attempt 2 arms a fresh budget, which then expires as the FAILURE.
func TestHTTPAttemptBudget_FreshBudgetPerAttempt(t *testing.T) {
	b := budgetBreaker(t, 2)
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
	err := h6Do(HTTPTransport(b, newRetry(t, 2), base, WithAttemptTimeout(30*time.Millisecond)), h6HTTPReq(t, watchdog(t, 2*time.Second), http.MethodGet))
	wantOwned(t, err, 30*time.Millisecond)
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
func TestHTTPAttemptBudget_UpgradeBodyStaysWritable(t *testing.T) {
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
func TestHTTPAttemptBudget_PanicInBase(t *testing.T) {
	b := budgetBreaker(t, 2)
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
func TestHTTPAttemptBudget_ContextOverrideRaisesOnly(t *testing.T) {
	const configured = 50 * time.Millisecond
	for _, tc := range []struct {
		name               string
		override, wantBudg time.Duration
	}{
		{"a longer override raises the budget", 200 * time.Millisecond, 200 * time.Millisecond},
		{"a shorter override is ignored", 10 * time.Millisecond, configured},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := budgetBreaker(t, 1)
			ctx, cancel := context.WithTimeout(ContextWithAttemptTimeout(context.Background(), tc.override), 2*time.Second)
			defer cancel()
			start := time.Now()
			err := h6Do(HTTPTransport(b, nil, h6Stalled(causeOf), WithAttemptTimeout(configured)), h6HTTPReq(t, ctx, http.MethodGet))
			elapsed := time.Since(start)
			wantOwned(t, err, tc.wantBudg)
			if elapsed < tc.wantBudg || elapsed >= time.Second {
				t.Fatalf("expired after %v, want about %v", elapsed, tc.wantBudg)
			}
			if got := b.State(); got != StateOpen {
				t.Fatalf("state=%v, want Open", got)
			}
		})
	}
}
