package resilience

// H6: the breaker verdict is three-way (success / failure / neutral). A call
// the CALLER ended (cancel, own deadline) is no verdict on the peer: it
// releases the token instead of recording. These are the behaviour tests
// that drive the real interceptors / transport; the classifier tables and
// the settle source-scan guard are in outcome_test.go.

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// h6Breaker builds a breaker with a fast cooldown so a tripped one reaches
// HalfOpen after h6Trip's sleep.
func h6Breaker(t *testing.T, threshold int, cooldown time.Duration) *Breaker {
	t.Helper()
	b, err := NewBreaker(BreakerConfig{FailureThreshold: threshold, RollingWindow: time.Minute, Cooldown: cooldown})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// h6Trip records one failure on a threshold-1 breaker and waits out its
// 20ms cooldown, so the next admission is the HalfOpen probe.
func h6Trip(t *testing.T, b *Breaker) {
	t.Helper()
	tok, err := b.AllowToken()
	if err != nil {
		t.Fatal(err)
	}
	b.RecordToken(tok, false)
	if b.State() != StateOpen {
		t.Fatalf("fixture: state=%v, want open", b.State())
	}
	time.Sleep(40 * time.Millisecond)
}

// h6WantNeutralProbe asserts the HalfOpen probe was released with no verdict:
// still HalfOpen, and the next admission is a fresh probe.
func h6WantNeutralProbe(t *testing.T, b *Breaker, what string) {
	t.Helper()
	if got := b.State(); got != StateHalfOpen {
		t.Fatalf("%s: state=%v, want half_open (probe released, no verdict)", what, got)
	}
	// Check the slot BEFORE asking for a new token: after a real-clock
	// cooldown AllowToken re-issues a stale probe (#5445), which would hide a
	// leaked token.
	if h6ProbeHeld(b) {
		t.Fatalf("%s: the probe slot is still held (leaked, not released)", what)
	}
	tok, err := b.AllowToken()
	if err != nil || !tok.Probe() {
		t.Fatalf("%s: the probe slot was not freed (tok.Probe=%v err=%v)", what, tok.Probe(), err)
	}
	b.ReleaseToken(tok)
}

func h6GRPCOpts(b *Breaker, r *Retry, extra ...grpc.DialOption) []grpc.DialOption {
	opts := []grpc.DialOption{
		grpc.WithChainUnaryInterceptor(UnaryClientInterceptor(b, r)),
		grpc.WithChainUnaryInterceptor(UnaryClientDeadlineInterceptor(DefaultRPCTimeout)),
		grpc.WithChainStreamInterceptor(StreamClientInterceptor(b, nil)),
	}
	return append(opts, extra...)
}

func h6Release(t *testing.T) chan struct{} {
	ch := make(chan struct{})
	t.Cleanup(func() { close(ch) }) // runs before the server's Stop (LIFO)
	return ch
}

// h6OnRecv is a stream interceptor that calls hook as each RecvMsg starts.
func h6OnRecv(hook func()) grpc.StreamClientInterceptor {
	return func(ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string, streamer grpc.Streamer, opts ...grpc.CallOption) (grpc.ClientStream, error) {
		cs, err := streamer(ctx, desc, cc, method, opts...)
		if err != nil {
			return nil, err
		}
		return h6HookedStream{ClientStream: cs, hook: hook}, nil
	}
}

type h6HookedStream struct {
	grpc.ClientStream
	hook func()
}

func (s h6HookedStream) RecvMsg(m any) error {
	s.hook()
	return s.ClientStream.RecvMsg(m)
}

func h6Unavailable() (string, error) { return "", status.Error(codes.Unavailable, "down") }

// ---- gRPC (T4, T5, T13, T14, T10, T16, T18) ----

// T4 U: the caller cancels the HalfOpen probe while the peer is stalled.
func TestH6_GRPC_CallerCancelOfProbeIsNeutral(t *testing.T) {
	ts := newTestServer(t)
	rel := h6Release(t)
	b := h6Breaker(t, 1, 20*time.Millisecond)
	conn := ts.dial(t, h6GRPCOpts(b, nil)...)
	waitReady(t, conn)
	h6Trip(t, b)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := &h6Wire{b: b, end: cancel}
	ts.echo.behavior.Store(w.unary(rel))
	_, err := echoUnary(ctx, conn, "probe")
	if status.Code(err) != codes.Canceled {
		t.Fatalf("err=%v, want Canceled", err)
	}
	w.wantProbeOnWire(t)
	h6WantNeutralProbe(t, b, "cancelled unary probe")
}

// T4 U, Closed twin: a cancel must not wipe the failure history.
func TestH6_GRPC_CallerCancelKeepsClosedHistory(t *testing.T) {
	ts := newTestServer(t)
	rel := h6Release(t)
	b := h6Breaker(t, 2, time.Minute)
	conn := ts.dial(t, h6GRPCOpts(b, nil)...)
	waitReady(t, conn)
	ts.echo.behavior.Store(h6Unavailable)
	_, _ = echoUnary(context.Background(), conn, "a")
	if failureCount(b) != 1 {
		t.Fatalf("fixture failures=%d", failureCount(b))
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := &h6Wire{b: b, end: cancel}
	ts.echo.behavior.Store(w.unary(rel))
	_, err := echoUnary(ctx, conn, "cancelled")
	w.wantReached(t)
	if got := failureCount(b); got != 1 {
		t.Fatalf("a cancelled call changed the failure history: failures=%d want 1 (err=%v)", got, err)
	}
}

// T4 S: a stream probe opened and never used, then cancelled: the watcher
// releases it.
func TestH6_GRPC_CancelledNeverUsedStreamProbeIsNeutral(t *testing.T) {
	ts := newTestServer(t)
	rel := h6Release(t)
	ts.echo.streamBehavior.Store(func() error { <-rel; return nil })
	b := h6Breaker(t, 1, 20*time.Millisecond)
	conn := ts.dial(t, h6GRPCOpts(b, nil)...)
	waitReady(t, conn)
	h6Trip(t, b)
	ctx, cancel := context.WithCancel(context.Background())
	desc := &grpc.StreamDesc{StreamName: echoStreamMethodName, ServerStreams: true, ClientStreams: true}
	if _, err := conn.NewStream(ctx, desc, echoFullStreamMethod, grpc.ForceCodec(rawCodec{})); err != nil {
		t.Fatalf("NewStream: %v", err)
	}
	if b.State() != StateHalfOpen {
		t.Fatalf("fixture: state=%v want half_open", b.State())
	}
	cancel()
	h6WaitProbeReleased(t, b, "cancelled never-used stream probe")
}

// T4 S: the cancel lands during RecvMsg against a stalled stream.
func TestH6_GRPC_CancelDuringRecvIsNeutral(t *testing.T) {
	ts := newTestServer(t)
	rel := h6Release(t)
	ts.echo.streamBehavior.Store(func() error { <-rel; return nil })
	b := h6Breaker(t, 1, 20*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := &h6Wire{b: b, end: cancel}
	// The inner interceptor ends the context as RecvMsg starts, under the
	// breaker's wrapper.
	conn := ts.dial(t, h6GRPCOpts(b, nil, grpc.WithChainStreamInterceptor(h6OnRecv(w.hit)))...)
	waitReady(t, conn)
	h6Trip(t, b)
	_, err := echoStream(ctx, conn, "x")
	if err == nil {
		t.Fatal("want an error")
	}
	w.wantProbeOnWire(t)
	// The ctx watcher releases the slot a few microseconds after RecvMsg
	// returns (it can lose the record-once race), so poll rather than
	// assert instantly. The poll never calls AllowToken (see helper).
	h6WaitProbeReleased(t, b, "stream probe cancelled during Recv")
	// Slot confirmed free, so asking for a token is now safe: it must be a
	// fresh probe.
	tok, err := b.AllowToken()
	if err != nil || !tok.Probe() {
		t.Fatalf("stream probe cancelled during Recv: the probe slot was not freed (tok.Probe=%v err=%v)", tok.Probe(), err)
	}
	b.ReleaseToken(tok)
}

// T5 S: control, the stream's own deadline runs out.
func TestH6_GRPC_DeadlineAbandonedStreamProbeIsNeutral(t *testing.T) {
	ts := newTestServer(t)
	rel := h6Release(t)
	ts.echo.streamBehavior.Store(func() error { <-rel; return nil })
	b := h6Breaker(t, 1, 20*time.Millisecond)
	conn := ts.dial(t, h6GRPCOpts(b, nil)...)
	waitReady(t, conn)
	h6Trip(t, b)
	ctx, expire := h6NewExpiring(t, nil)
	desc := &grpc.StreamDesc{StreamName: echoStreamMethodName, ServerStreams: true, ClientStreams: true}
	if _, err := conn.NewStream(ctx, desc, echoFullStreamMethod, grpc.ForceCodec(rawCodec{})); err != nil {
		t.Fatalf("NewStream: %v", err)
	}
	if !h6ProbeHeld(b) {
		t.Fatal("fixture: the opened stream does not hold the probe")
	}
	expire()
	h6WaitProbeReleased(t, b, "deadline-abandoned stream probe")
	h6WantNeutralProbe(t, b, "deadline-abandoned stream probe")
}

// T5 U: the caller's own deadline runs out mid-call, in HalfOpen and Closed.
func TestH6_GRPC_CallerDeadlineMidCallIsNeutral(t *testing.T) {
	ts := newTestServer(t)
	rel := h6Release(t)
	b := h6Breaker(t, 1, 20*time.Millisecond)
	conn := ts.dial(t, h6GRPCOpts(b, nil)...)
	waitReady(t, conn)
	h6Trip(t, b)
	ctx, expire := h6NewExpiring(t, nil)
	w := &h6Wire{b: b, end: expire}
	ts.echo.behavior.Store(w.unary(rel))
	if _, err := echoUnary(ctx, conn, "probe"); status.Code(err) != codes.DeadlineExceeded {
		t.Fatalf("err=%v, want DeadlineExceeded", err)
	}
	w.wantProbeOnWire(t)
	h6WantNeutralProbe(t, b, "caller deadline mid-call")
}

// T9 twin of TestUnaryClientDeadline_StalledPeerFailsFastAndTripsBreaker:
// the stall is bounded by the CALLER's deadline (shorter than the owned
// per-attempt budget d), so the deadline interceptor stands aside and the
// outcome is neutral, not a failure. The owned budget is a failure only when
// the caller has no deadline of its own.
func TestH6_GRPC_StallBoundedByCallerDeadlineIsNeutral(t *testing.T) {
	ts := newTestServer(t)
	rel := h6Release(t)
	b := h6Breaker(t, 1, 20*time.Millisecond)
	// The owned budget is far longer than the caller's one-minute deadline.
	conn := ts.dial(t, generatedShapeDialOpts(b, time.Hour)...)
	waitReady(t, conn)
	h6Trip(t, b)
	ctx, expire := h6NewExpiring(t, nil)
	w := &h6Wire{b: b, end: expire}
	ts.echo.behavior.Store(w.unary(rel))
	if _, err := echoUnary(ctx, conn, "probe"); status.Code(err) != codes.DeadlineExceeded {
		t.Fatalf("err=%v, want DeadlineExceeded", err)
	}
	w.wantProbeOnWire(t)
	h6WantNeutralProbe(t, b, "stall bounded by the caller's own deadline")
}

// T10: a peer that answers Canceled while the caller's ctx is alive is a
// failure (Q1 ruling), not a caller error.
func TestH6_GRPC_PeerCanceledWhileCallerAliveIsFailure(t *testing.T) {
	ts := newTestServer(t)
	b := h6Breaker(t, 2, time.Minute)
	conn := ts.dial(t, h6GRPCOpts(b, nil)...)
	waitReady(t, conn)
	ts.echo.behavior.Store(h6Unavailable)
	_, _ = echoUnary(context.Background(), conn, "a")
	ts.echo.behavior.Store(func() (string, error) { return "", status.Error(codes.Canceled, "peer hung up") })
	_, err := echoUnary(context.Background(), conn, "b")
	if status.Code(err) != codes.Canceled {
		t.Fatalf("err=%v, want Canceled", err)
	}
	if got := b.State(); got != StateOpen {
		t.Fatalf("a peer-sent Canceled with a live caller ctx must count as a failure: state=%v failures=%d", got, failureCount(b))
	}
}

// T8 U: a peer-returned DeadlineExceeded with no caller deadline is a failure.
func TestH6_GRPC_PeerDeadlineExceededWhileCallerAliveIsFailure(t *testing.T) {
	ts := newTestServer(t)
	b := h6Breaker(t, 1, time.Minute)
	conn := ts.dial(t, h6GRPCOpts(b, nil)...)
	waitReady(t, conn)
	ts.echo.behavior.Store(func() (string, error) { return "", status.Error(codes.DeadlineExceeded, "slow") })
	_, _ = echoUnary(context.Background(), conn, "x")
	if got := b.State(); got != StateOpen {
		t.Fatalf("state=%v, want open", got)
	}
}

// T14: attempt 1 Unavailable, attempt 2 stalls to the caller deadline: the
// breaker keeps attempt 1's failure verdict.
func TestH6_GRPC_RetryThenCallerDeadlineKeepsPeerFailure(t *testing.T) {
	ts := newTestServer(t)
	rel := h6Release(t)
	b := h6Breaker(t, 1, 20*time.Millisecond)
	r, err := NewRetry(RetryConfig{Retryable: GRPCRetryable, MaxAttempts: 3, BaseBackoff: time.Millisecond, BackoffCap: 2 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	conn := ts.dial(t, h6GRPCOpts(b, r)...)
	waitReady(t, conn)
	h6Trip(t, b)
	var n atomic.Int64
	base, expire := h6NewExpiring(t, nil)
	ts.echo.behavior.Store(func() (string, error) {
		if n.Add(1) == 1 {
			return "", status.Error(codes.Unavailable, "down")
		}
		expire() // the deadline passes with attempt 2 on the wire
		<-rel
		return "late", nil
	})
	ctx := metadata.AppendToOutgoingContext(base, "idempotency-key", "k1")
	_, err = echoUnary(ctx, conn, "probe")
	if got := n.Load(); got != 2 {
		t.Fatalf("peer hits=%d, want 2: the deadline did not cut attempt 2 (err=%v)", got, err)
	}
	if got := b.State(); got != StateOpen {
		t.Fatalf("the probe saw Unavailable from the peer; want breaker re-opened, got %v (err=%v hits=%d)", got, err, n.Load())
	}
}

// T15: attempt 1 Unavailable, attempt 2 OK: success.
func TestH6_GRPC_RetryThenOKIsSuccess(t *testing.T) {
	ts := newTestServer(t)
	b := h6Breaker(t, 2, time.Minute)
	r, err := NewRetry(RetryConfig{Retryable: GRPCRetryable, MaxAttempts: 3, BaseBackoff: time.Millisecond, BackoffCap: 2 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	conn := ts.dial(t, h6GRPCOpts(b, r)...)
	waitReady(t, conn)
	ts.echo.behavior.Store(h6Unavailable)
	_, _ = echoUnary(context.Background(), conn, "a")
	var n atomic.Int64
	ts.echo.behavior.Store(func() (string, error) {
		if n.Add(1) == 1 {
			return "", status.Error(codes.Unavailable, "down")
		}
		return "ok", nil
	})
	ctx := metadata.AppendToOutgoingContext(context.Background(), "idempotency-key", "k")
	if _, err := echoUnary(ctx, conn, "b"); err != nil {
		t.Fatalf("err=%v", err)
	}
	if got := failureCount(b); got != 0 {
		t.Fatalf("a successful retry must reset the failure history: failures=%d", got)
	}
	if b.State() != StateClosed {
		t.Fatalf("state=%v, want closed: a FAILURE verdict trips this threshold-2 breaker and clears the count too", b.State())
	}
}

// T16: a cancel during the backoff keeps attempt 1's failure.
func TestH6_GRPC_CancelDuringBackoffIsFailure(t *testing.T) {
	ts := newTestServer(t)
	ts.echo.behavior.Store(h6Unavailable)
	b := h6Breaker(t, 5, time.Minute)
	r, err := NewRetry(RetryConfig{Retryable: GRPCRetryable, MaxAttempts: 3, BaseBackoff: 5 * time.Second, BackoffCap: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	r.jitter = func() float64 { return 0.999 }
	conn := ts.dial(t, h6GRPCOpts(b, r)...)
	waitReady(t, conn)
	ctx, cancel := context.WithCancel(metadata.AppendToOutgoingContext(context.Background(), "idempotency-key", "k"))
	defer cancel()
	var inBackoff atomic.Bool
	sleep := r.sleep
	r.sleep = func(c context.Context, d time.Duration) error {
		inBackoff.Store(true)
		cancel() // the cancel lands in the 5s backoff
		return sleep(c, d)
	}
	_, err = echoUnary(ctx, conn, "x")
	if status.Code(err) != codes.Unavailable {
		t.Fatalf("err=%v, want attempt 1's Unavailable", err)
	}
	if !inBackoff.Load() {
		t.Fatal("the retry never reached its backoff")
	}
	if got := failureCount(b); got != 1 {
		t.Fatalf("failures=%d, want 1", got)
	}
}

// zzLagCtx models a caller deadline that is passed by the wall clock while
// the ctx timer has not fired (Err stays nil).
type h6LagCtx struct {
	context.Context
	dl time.Time
}

func (c h6LagCtx) Deadline() (time.Time, bool) { return c.dl, true }

// h6WindowCtx lets the deadline pass BETWEEN Retry.Do's own check and the
// transport's attempt guard (#5632 closed the wider window in Retry.Do, so
// this is the way left to reach the guard). A retry sleep sets *reads to 2:
// the second Err() read after it, the transport's, moves the deadline into
// the past. Err stays nil, as in the timer lag.
type h6WindowCtx struct {
	context.Context
	dl    *time.Time
	reads *int
}

func newH6WindowCtx() h6WindowCtx {
	dl := time.Now().Add(time.Hour)
	return h6WindowCtx{Context: context.Background(), dl: &dl, reads: new(int)}
}

func (c h6WindowCtx) Deadline() (time.Time, bool) { return *c.dl, true }

func (c h6WindowCtx) Err() error {
	if *c.reads > 0 {
		if *c.reads--; *c.reads == 0 {
			*c.dl = time.Now().Add(-time.Millisecond)
		}
	}
	return nil
}

// T13 U: attempt 1 gets Unavailable; the backoff wakes after the deadline
// with ctx.Err()==nil. The peer failure must survive.
func TestH6_GRPC_RetryLagKeepsPeerFailure(t *testing.T) {
	ts := newTestServer(t)
	ts.echo.behavior.Store(h6Unavailable)
	b := h6Breaker(t, 2, time.Minute)
	r, err := NewRetry(RetryConfig{Retryable: GRPCRetryable})
	if err != nil {
		t.Fatal(err)
	}
	conn := ts.dial(t, h6GRPCOpts(b, r)...)
	waitReady(t, conn)
	_, _ = echoUnary(context.Background(), conn, "a")
	if failureCount(b) != 1 {
		t.Fatalf("fixture failures=%d", failureCount(b))
	}
	r.jitter = func() float64 { return 0 } // always reach the backoff sleep
	dl := time.Now().Add(50 * time.Millisecond)
	r.sleep = func(context.Context, time.Duration) error { time.Sleep(time.Until(dl) + time.Millisecond); return nil }
	ctx := metadata.AppendToOutgoingContext(h6LagCtx{Context: context.Background(), dl: dl}, "idempotency-key", "k")
	before := ts.echo.unaryCalls.Load()
	_, err = echoUnary(ctx, conn, "b")
	if hits := ts.echo.unaryCalls.Load() - before; hits != 1 {
		t.Fatalf("peer hits=%d, want 1 (no zero-I/O attempt after the budget)", hits)
	}
	if status.Code(err) != codes.Unavailable {
		t.Fatalf("err=%v, want the attempt-1 Unavailable", err)
	}
	if b.State() != StateOpen {
		t.Fatalf("two consecutive calls got Unavailable; want Open, got %v (failures=%d)", b.State(), failureCount(b))
	}
}

// T18: an always-Unavailable peer with a caller deadline inside the retry
// backoff. Every call whose attempts saw Unavailable adds exactly one
// failure; calls cut off before any verdict change nothing; none is success.
func TestH6_GRPC_RetryRateAccounting(t *testing.T) {
	ts := newTestServer(t)
	ts.echo.behavior.Store(h6Unavailable)
	b := h6Breaker(t, 1<<30, time.Hour)
	r, err := NewRetry(RetryConfig{Retryable: GRPCRetryable, MaxAttempts: 3, BaseBackoff: 200 * time.Millisecond, BackoffCap: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var seen []codes.Code
	rec := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		err := invoker(ctx, method, req, reply, cc, opts...)
		mu.Lock()
		seen = append(seen, status.Code(err))
		mu.Unlock()
		return err
	}
	conn := ts.dial(t, h6GRPCOpts(b, r, grpc.WithChainUnaryInterceptor(rec))...)
	waitReady(t, conn)
	var failures, neutral int
	for i := range 200 {
		if failureCount(b) == 0 {
			tok, _ := b.AllowToken()
			b.RecordToken(tok, false)
		}
		f0 := failureCount(b)
		mu.Lock()
		seen = seen[:0]
		mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Millisecond)
		ctx = metadata.AppendToOutgoingContext(ctx, "idempotency-key", "k")
		_, _ = echoUnary(ctx, conn, "x")
		cancel()
		mu.Lock()
		sawUnavailable := false
		for _, c := range seen {
			if c == codes.Unavailable {
				sawUnavailable = true
			}
		}
		mu.Unlock()
		f1 := failureCount(b)
		switch {
		case f1 < f0:
			t.Fatalf("call %d recorded a SUCCESS (failures %d -> %d, codes %v)", i, f0, f1, seen)
		case sawUnavailable && f1 != f0+1:
			t.Fatalf("call %d: an attempt returned Unavailable but failures %d -> %d (codes %v)", i, f0, f1, seen)
		case !sawUnavailable && f1 != f0:
			t.Fatalf("call %d: no peer verdict but failures %d -> %d (codes %v)", i, f0, f1, seen)
		case sawUnavailable:
			failures++
		default:
			neutral++
		}
	}
	t.Logf("failure=%d neutral=%d", failures, neutral)
}
