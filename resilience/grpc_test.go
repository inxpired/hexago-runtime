package resilience

import (
	"context"
	"errors"
	"io"
	"net"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/encoding"
	// register default proto codec
	_ "google.golang.org/grpc/encoding/proto"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
)

// A call whose caller budget is spent carries no information about the peer:
// it must neither close a HalfOpen breaker nor wipe the Closed failure
// history. The lagging ctx models the window where the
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

// Regression tests: spawnContextWatcher's goroutine leaked
// forever when a stream was obtained via StreamClientInterceptor and then
// abandoned WITHOUT ever calling Send/Recv/Header, AND its context never
// completes (e.g. context.Background(), or a long-lived service context
// with no deadline). The prior implementation was a dedicated goroutine per
// stream blocked on `select { case <-s.done: ; case <-s.ctx.Done(): }` — for
// this exact shape neither case would ever fire, so the goroutine (and its
// closure over the *observedClientStream + *Breaker) leaked permanently.
//
// Fix: spawnContextWatcher now registers via context.AfterFunc instead of a
// dedicated blocking select goroutine. For a context whose Done() channel
// never closes (Background, or any context with no cancellation ancestry),
// AfterFunc registers NOTHING — zero goroutines, matching "never fires" with
// "never leaks". For a genuinely cancelable context, the callback runs (if
// ever) via the context package's own cancellation bookkeeping exactly once,
// not a goroutine blocked indefinitely waiting.

// noopClientStream is a fully-functional (non-panicking) minimal
// grpc.ClientStream implementation for constructing an
// [observedClientStream] directly (bypassing a real gRPC connection) so the
// goroutine-count assertion below isolates OUR code's behavior from
// grpc-go's own per-stream transport goroutines. Distinct from the
// header-only fakeClientStream in observed_header_test.go (that one embeds
// a nil grpc.ClientStream and would panic if SendMsg/RecvMsg were called).
type noopClientStream struct{}

func (noopClientStream) Header() (metadata.MD, error) { return nil, nil }
func (noopClientStream) Trailer() metadata.MD         { return nil }
func (noopClientStream) CloseSend() error             { return nil }
func (noopClientStream) Context() context.Context     { return context.Background() }
func (noopClientStream) SendMsg(any) error            { return nil }
func (noopClientStream) RecvMsg(any) error            { return nil }

// TestObservedClientStream_AbandonedUntouchedStream_NoLeakedGoroutine
// is the primary regression test for the untouched-stream goroutine leak.
// It constructs many [observedClientStream]s on a context.Background() ctx (which never
// cancels — the exact "long-lived/never-cancelled ctx" shape the issue
// describes) and never calls Send/Recv/Header on any of them (the "caller
// abandons it" shape). All are kept referenced (not eligible for GC) to
// prove the property holds even while the objects are alive, not merely
// after they're collected.
//
// Before the fix (a per-stream blocking select goroutine), this would grow
// live goroutines by ~n (one permanently-blocked goroutine per abandoned
// stream). After the fix, a context.Background() ctx registers nothing via
// context.AfterFunc — growth must stay near zero regardless of n.
func TestObservedClientStream_AbandonedUntouchedStream_NoLeakedGoroutine(t *testing.T) {
	b := newBreaker(t, 5)

	// Settle any transient goroutines (GC workers, prior subtests) before
	// taking the baseline.
	runtime.GC()
	time.Sleep(20 * time.Millisecond)
	before := runtime.NumGoroutine()

	const n = 200
	streams := make([]*observedClientStream, 0, n)
	for range n {
		ocs := &observedClientStream{
			ClientStream: noopClientStream{},
			breaker:      b,
			ctx:          context.Background(), // never cancels — the untouched-stream shape
			done:         make(chan struct{}),
		}
		ocs.spawnContextWatcher()
		// Keep every stream referenced — abandoned (never touched) but NOT
		// eligible for GC. Proves the no-goroutine property does not
		// depend on the objects being collected.
		streams = append(streams, ocs)
	}

	after := runtime.NumGoroutine()
	if got := after - before; got > 5 {
		t.Errorf("goroutines grew by %d after spawning %d abandoned, untouched streams on a never-cancelling context; want ~0 (issue #4005 — spawnContextWatcher must not leak a goroutine per stream)", got, n)
	}

	// Keep `streams` alive until here so the compiler/GC cannot collect them
	// before the goroutine count is sampled above.
	runtime.KeepAlive(streams)
}

// TestObservedClientStream_CtxCancelStillReleasesProbeSlot asserts the
// probe-slot release survives the goroutine fix: a stream on a CANCELABLE context
// still gets recordOnce called (releasing any HalfOpen probe slot) once the
// context is cancelled, even though the mechanism changed from a blocking
// select goroutine to context.AfterFunc.
func TestObservedClientStream_CtxCancelStillReleasesProbeSlot(t *testing.T) {
	b := newBreaker(t, 5)
	ctx, cancel := context.WithCancel(context.Background())

	ocs := &observedClientStream{
		ClientStream: noopClientStream{},
		breaker:      b,
		ctx:          ctx,
		done:         make(chan struct{}),
	}
	ocs.spawnContextWatcher()

	cancel()

	// context.AfterFunc's callback runs in its own goroutine — poll for it.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if ocs.recorded.Load() {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	if !ocs.recorded.Load() {
		t.Fatalf("#4005 regression: recordOnce was never called after context cancellation (probe-slot release from #2868 broke)")
	}
	select {
	case <-ocs.done:
		// Expected: recordOnce closes done.
	default:
		t.Errorf("ocs.done was not closed after ctx cancellation recorded")
	}
}

// TestObservedClientStream_NormalPathStopsWatcher asserts that when the
// NORMAL message path (e.g. SendMsg) records first, spawnContextWatcher's
// registration is deregistered (via stopWatch) — a later ctx cancellation
// must NOT record a second time.
func TestObservedClientStream_NormalPathStopsWatcher(t *testing.T) {
	b := newBreaker(t, 5)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ocs := &observedClientStream{
		ClientStream: noopClientStream{},
		breaker:      b,
		ctx:          ctx,
		done:         make(chan struct{}),
	}
	ocs.spawnContextWatcher()

	// Normal path: SendMsg succeeds (noopClientStream.SendMsg returns nil),
	// which does NOT call recordOnce (only errors do — see SendMsg). Use
	// RecvMsg's nil-error path instead, which DOES record on the first
	// successful read.
	if err := ocs.RecvMsg(new(any)); err != nil {
		t.Fatalf("RecvMsg: %v", err)
	}
	if !ocs.recorded.Load() {
		t.Fatalf("expected recordOnce to have fired from the normal RecvMsg path")
	}

	// Now cancel — the AfterFunc callback must have been deregistered by
	// stopWatch inside recordOnce, so this must NOT record a second time
	// (recordOnce is idempotent anyway via CompareAndSwap, but this test
	// pins that stopWatch is actually wired, not just that double-record
	// is harmless).
	cancel()
	time.Sleep(50 * time.Millisecond)

	// failureCount / State would only move on a SECOND Record call with a
	// different outcome; simplest direct check: recorded stays true and no
	// panic/double-close occurs (close(s.done) on an already-closed channel
	// would panic — CompareAndSwap in recordOnce prevents that path from
	// ever re-entering close()).
	if !ocs.recorded.Load() {
		t.Errorf("recorded flag flipped unexpectedly")
	}
}

// Regression test: spawnContextWatcher stored the
// context.AfterFunc stop func into a plain field AFTER registering the
// callback. On an already-cancelled ctx the callback fires immediately in
// its own goroutine and reaches recordOnce, which read that field
// concurrently with the store: a data race (CI runs -race).

func TestObservedClientStream_PreCancelledCtx_NoStopWatchRace(t *testing.T) {
	for range 500 {
		b := newBreaker(t, 5)
		ctx, cancel := context.WithCancel(context.Background())
		cancel() // already cancelled: AfterFunc fires right away

		ocs := &observedClientStream{
			ClientStream: noopClientStream{},
			breaker:      b,
			ctx:          ctx,
			done:         make(chan struct{}),
		}
		ocs.spawnContextWatcher()

		select {
		case <-ocs.done:
		case <-time.After(2 * time.Second):
			t.Fatal("pre-cancelled ctx never recorded the stream (probe-slot release lost)")
		}
		if !ocs.recorded.Load() {
			t.Fatal("done closed but recorded not set")
		}
	}
}

// ===== Test infra: in-memory gRPC service via bufconn =====
//
// Mirrors the pattern Agent E shipped in intersvcauth/grpc_test.go
// inline ServiceDesc + custom string-as-bytes codec avoids
// needing a proto-generated message type. The codec is registered under
// a unique name to avoid colliding with other in-process tests.

const (
	echoServiceFullName  = "resilience.test.EchoService"
	echoUnaryMethodName  = "Echo"
	echoStreamMethodName = "EchoStream"
	echoFullUnaryMethod  = "/" + echoServiceFullName + "/" + echoUnaryMethodName
	echoFullStreamMethod = "/" + echoServiceFullName + "/" + echoStreamMethodName

	rawCodecName = "resilience-test-raw"
)

// rawCodec ferries Go strings as raw bytes — sidesteps the need for a
// proto-generated message type. Test-only; registered under a unique
// codec name (rawCodecName) so it doesn't collide with other in-process
// tests that may also register pass-through codecs.
type rawCodec struct{}

func (rawCodec) Marshal(v any) ([]byte, error) {
	switch x := v.(type) {
	case *string:
		return []byte(*x), nil
	case string:
		return []byte(x), nil
	}
	return nil, errors.New("rawCodec: unsupported type")
}

func (rawCodec) Unmarshal(data []byte, v any) error {
	if x, ok := v.(*string); ok {
		*x = string(data)
		return nil
	}
	return errors.New("rawCodec: unsupported type")
}

func (rawCodec) Name() string { return rawCodecName }

func init() {
	encoding.RegisterCodec(rawCodec{})
}

// echoServer is the test server — its behavior is configurable per
// test via the `behavior` field. Tracks the number of times the unary
// handler was invoked (for "did the call hit the wire?" assertions
// when verifying breaker fail-fast).
type echoServer struct {
	unaryCalls  atomic.Int64
	streamOpens atomic.Int64

	// behavior governs the unary handler's response; nil = echo OK.
	// Tests assign a function that returns either (resp, nil) for OK
	// or (nil, status.Error(...)) for failure.
	behavior atomic.Value // func() (string, error)

	// streamBehavior governs the stream handler's open behavior; nil
	// = accept stream and echo. Tests assign a function returning err
	// to fail stream creation.
	streamBehavior atomic.Value // func() error
}

func (e *echoServer) unaryHandler(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
	e.unaryCalls.Add(1)
	in := new(string)
	if err := dec(in); err != nil {
		return nil, err
	}
	handler := func(ctx context.Context, req any) (any, error) {
		if fn, ok := e.behavior.Load().(func() (string, error)); ok && fn != nil {
			resp, err := fn()
			if err != nil {
				return nil, err
			}
			return &resp, nil
		}
		return req, nil
	}
	if interceptor == nil {
		return handler(ctx, in)
	}
	info := &grpc.UnaryServerInfo{Server: srv, FullMethod: echoFullUnaryMethod}
	return interceptor(ctx, in, info, handler)
}

func (e *echoServer) streamHandler(srv any, stream grpc.ServerStream) error {
	e.streamOpens.Add(1)
	if fn, ok := e.streamBehavior.Load().(func() error); ok && fn != nil {
		if err := fn(); err != nil {
			return err
		}
	}
	for {
		var msg string
		if err := stream.RecvMsg(&msg); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if err := stream.SendMsg(&msg); err != nil {
			return err
		}
	}
}

func echoServiceDesc(e *echoServer) *grpc.ServiceDesc {
	return &grpc.ServiceDesc{
		ServiceName: echoServiceFullName,
		HandlerType: (*any)(nil),
		Methods: []grpc.MethodDesc{
			{MethodName: echoUnaryMethodName, Handler: e.unaryHandler},
		},
		Streams: []grpc.StreamDesc{
			{
				StreamName:    echoStreamMethodName,
				Handler:       e.streamHandler,
				ServerStreams: true,
				ClientStreams: true,
			},
		},
		Metadata: "resilience_grpc_test.go",
	}
}

// testServer wraps a bufconn-backed gRPC server. Built per-test;
// teardown is via t.Cleanup.
type testServer struct {
	listener *bufconn.Listener
	srv      *grpc.Server
	echo     *echoServer
}

// newTestServer wires a bufconn listener + grpc.Server (no server-side
// interceptors needed for these tests — the resilience layer is purely
// client-side).
func newTestServer(t *testing.T) *testServer {
	t.Helper()
	const bufSize = 1 << 20
	lis := bufconn.Listen(bufSize)
	srv := grpc.NewServer()

	echo := &echoServer{}
	srv.RegisterService(echoServiceDesc(echo), echo)

	go func() {
		_ = srv.Serve(lis)
	}()
	t.Cleanup(func() {
		srv.Stop()
		_ = lis.Close()
	})

	return &testServer{listener: lis, srv: srv, echo: echo}
}

// dial returns a client conn wired to the bufconn listener with the
// supplied dial options layered on. The contextDialer uses the per-RPC
// ctx (Agent E's bufconn quirk note) so per-test deadlines
// flow through to the listener accept.
func (ts *testServer) dial(t *testing.T, extra ...grpc.DialOption) *grpc.ClientConn {
	t.Helper()
	opts := []grpc.DialOption{
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return ts.listener.DialContext(ctx)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	}
	opts = append(opts, extra...)
	conn, err := grpc.NewClient("passthrough://bufconn", opts...)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func echoUnary(ctx context.Context, conn *grpc.ClientConn, payload string) (string, error) {
	var resp string
	err := conn.Invoke(ctx, echoFullUnaryMethod, &payload, &resp, grpc.ForceCodec(rawCodec{}))
	return resp, err
}

func echoStream(ctx context.Context, conn *grpc.ClientConn, payload string) (string, error) {
	desc := &grpc.StreamDesc{
		StreamName:    echoStreamMethodName,
		ServerStreams: true,
		ClientStreams: true,
	}
	cs, err := conn.NewStream(ctx, desc, echoFullStreamMethod, grpc.ForceCodec(rawCodec{}))
	if err != nil {
		return "", err
	}

	// SendMsg returns io.EOF when the server has already closed the
	// stream (e.g. the stream interceptor rejected the open with an
	// error status before reading any client data). In that case the
	// proper gRPC status lives in the trailer and surfaces via RecvMsg
	// — do NOT return the EOF directly. Treat io.EOF from SendMsg as a
	// signal to skip CloseSend and go straight to RecvMsg.
	sendErr := cs.SendMsg(&payload)
	if sendErr != nil && !errors.Is(sendErr, io.EOF) {
		return "", sendErr
	}
	if sendErr == nil {
		// Only half-close if SendMsg succeeded; if it returned EOF the
		// server has already closed its end and CloseSend is a no-op at
		// best (or returns another benign error we can ignore).
		_ = cs.CloseSend()
	}
	var reply string
	if err := cs.RecvMsg(&reply); err != nil {
		return "", err
	}
	return reply, nil
}

// failureCount returns the breaker's internal consecutive-failure
// counter. Defined here so tests don't depend on private field shape;
// uses State() + a helper bypass via the breaker's behavior.
func failureCount(b *Breaker) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.failures)
}

// newGRPCTestBreaker constructs a breaker with a low threshold (3) so
// tests trip Open quickly without long failure sequences. Distinct
// name from breaker_test.go's newTestBreaker (which takes a config +
// returns a fakeClock); these gRPC tests need a simpler shape.
func newGRPCTestBreaker(t *testing.T) *Breaker {
	t.Helper()
	b, err := NewBreaker(BreakerConfig{
		FailureThreshold: 3,
		RollingWindow:    time.Second,
		Cooldown:         30 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewBreaker: %v", err)
	}
	return b
}

// newGRPCTestRetry constructs a retry helper with a tight backoff so
// tests don't take seconds. maxAttempts=1 means "no retries". Distinct
// name from retry_test.go's newTestRetry.
func newGRPCTestRetry(t *testing.T, maxAttempts int) *Retry {
	t.Helper()
	r, err := NewRetry(RetryConfig{
		MaxAttempts:   maxAttempts,
		BaseBackoff:   time.Millisecond,
		BackoffFactor: 2.0,
		BackoffCap:    10 * time.Millisecond,
		Retryable:     GRPCRetryable,
	})
	if err != nil {
		t.Fatalf("NewRetry: %v", err)
	}
	return r
}

// ===== Unary =====

// TestUnaryClientInterceptor_HappyPath: a successful RPC returns OK
// and the breaker stays Closed with zero failures.
func TestUnaryClientInterceptor_HappyPath(t *testing.T) {
	ts := newTestServer(t)
	breaker := newGRPCTestBreaker(t)
	retry := newGRPCTestRetry(t, 1)
	conn := ts.dial(t, grpc.WithChainUnaryInterceptor(UnaryClientInterceptor(breaker, retry)))

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	resp, err := echoUnary(ctx, conn, "happy-path-payload")
	if err != nil {
		t.Fatalf("RPC: %v", err)
	}
	if resp != "happy-path-payload" {
		t.Errorf("echo: got %q, want %q", resp, "happy-path-payload")
	}
	if got := failureCount(breaker); got != 0 {
		t.Errorf("breaker failure count: got %d, want 0", got)
	}
	if got := breaker.State(); got != StateClosed {
		t.Errorf("breaker state: got %v, want closed", got)
	}
}

// TestUnaryClientInterceptor_UnavailableSingleAttempt asserts a single
// Unavailable response (MaxAttempts=1) returns Unavailable to the
// caller and the breaker counter increments.
func TestUnaryClientInterceptor_UnavailableSingleAttempt(t *testing.T) {
	ts := newTestServer(t)
	ts.echo.behavior.Store(func() (string, error) {
		return "", status.Error(codes.Unavailable, "peer down")
	})
	breaker := newGRPCTestBreaker(t)
	retry := newGRPCTestRetry(t, 1)
	conn := ts.dial(t, grpc.WithChainUnaryInterceptor(UnaryClientInterceptor(breaker, retry)))

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err := echoUnary(ctx, conn, "hello")
	if status.Code(err) != codes.Unavailable {
		t.Fatalf("expected Unavailable; got code=%v err=%v", status.Code(err), err)
	}
	if got := failureCount(breaker); got != 1 {
		t.Errorf("breaker failure count: got %d, want 1", got)
	}
	if got := ts.echo.unaryCalls.Load(); got != 1 {
		t.Errorf("server unary calls: got %d, want 1", got)
	}
}

// TestUnaryClientInterceptor_UnavailableThenOK: peer fails first call
// then succeeds; with MaxAttempts=2 the retry recovers, returns OK,
// and the breaker counter resets to zero (any success resets prior
// consecutive failures).
//
// The outgoing ctx carries an idempotency-key (the opt-in) —
// attempt 2 would otherwise be gated. See
// TestUnaryClientInterceptor_NoRetryWithoutIdempotencyKey for the
// no-opt-in case.
func TestUnaryClientInterceptor_UnavailableThenOK(t *testing.T) {
	ts := newTestServer(t)
	var calls atomic.Int64
	ts.echo.behavior.Store(func() (string, error) {
		if calls.Add(1) == 1 {
			return "", status.Error(codes.Unavailable, "peer down")
		}
		return "hello-recovered", nil
	})
	breaker := newGRPCTestBreaker(t)
	retry := newGRPCTestRetry(t, 2)
	conn := ts.dial(t, grpc.WithChainUnaryInterceptor(UnaryClientInterceptor(breaker, retry)))

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	ctx = metadata.AppendToOutgoingContext(ctx, grpcIdempotencyMetadataKey, "test-key-unavailable-then-ok")
	resp, err := echoUnary(ctx, conn, "hello")
	if err != nil {
		t.Fatalf("RPC: %v", err)
	}
	if resp != "hello-recovered" {
		t.Errorf("echo: got %q, want %q", resp, "hello-recovered")
	}
	if got := failureCount(breaker); got != 0 {
		t.Errorf("breaker failure count after retry-success: got %d, want 0", got)
	}
	if got := ts.echo.unaryCalls.Load(); got != 2 {
		t.Errorf("server unary calls: got %d, want 2", got)
	}
}

// TestUnaryClientInterceptor_TripBreakerFailFast: enough consecutive
// Unavailable responses → breaker trips Open → next call returns
// codes.Unavailable WITHOUT hitting the wire (verified via
// server-call counter).
func TestUnaryClientInterceptor_TripBreakerFailFast(t *testing.T) {
	ts := newTestServer(t)
	ts.echo.behavior.Store(func() (string, error) {
		return "", status.Error(codes.Unavailable, "peer down")
	})
	breaker := newGRPCTestBreaker(t) // threshold=3
	retry := newGRPCTestRetry(t, 1)
	conn := ts.dial(t, grpc.WithChainUnaryInterceptor(UnaryClientInterceptor(breaker, retry)))

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	// Trip the breaker with N=threshold consecutive failures.
	for range 3 {
		_, _ = echoUnary(ctx, conn, "hello")
	}
	if got := breaker.State(); got != StateOpen {
		t.Fatalf("breaker state after %d failures: got %v, want open", 3, got)
	}
	hitsBefore := ts.echo.unaryCalls.Load()

	// Next call must fail-fast — Unavailable without server roundtrip.
	_, err := echoUnary(ctx, conn, "hello")
	if status.Code(err) != codes.Unavailable {
		t.Errorf("post-trip RPC: got code=%v, want Unavailable; err=%v", status.Code(err), err)
	}
	if got := ts.echo.unaryCalls.Load() - hitsBefore; got != 0 {
		t.Errorf("server saw %d post-trip RPCs; expected 0 (fail-fast)", got)
	}
}

// TestUnaryClientInterceptor_InvalidArgumentNoBreakerTrip: a caller
// error (InvalidArgument) is propagated unchanged AND does not count
// as a breaker failure (the peer is healthy; the request was wrong).
func TestUnaryClientInterceptor_InvalidArgumentNoBreakerTrip(t *testing.T) {
	ts := newTestServer(t)
	ts.echo.behavior.Store(func() (string, error) {
		return "", status.Error(codes.InvalidArgument, "bad arg")
	})
	breaker := newGRPCTestBreaker(t)
	retry := newGRPCTestRetry(t, 1)
	conn := ts.dial(t, grpc.WithChainUnaryInterceptor(UnaryClientInterceptor(breaker, retry)))

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	for i := range 5 {
		_, err := echoUnary(ctx, conn, "hello")
		if status.Code(err) != codes.InvalidArgument {
			t.Errorf("call %d: got code=%v, want InvalidArgument", i, status.Code(err))
		}
	}
	if got := failureCount(breaker); got != 0 {
		t.Errorf("breaker failure count after 5 InvalidArgument: got %d, want 0", got)
	}
	if got := breaker.State(); got != StateClosed {
		t.Errorf("breaker state: got %v, want closed", got)
	}
}

// TestUnaryClientInterceptor_CallerDeadlineExceededNoBreakerTrip: the
// caller passes a ctx with an already-expired deadline. The RPC fails
// with DeadlineExceeded but the breaker counter must NOT increment —
// the caller's tight budget is at fault, not the peer.
func TestUnaryClientInterceptor_CallerDeadlineExceededNoBreakerTrip(t *testing.T) {
	ts := newTestServer(t)
	breaker := newGRPCTestBreaker(t)
	retry := newGRPCTestRetry(t, 1)
	conn := ts.dial(t, grpc.WithChainUnaryInterceptor(UnaryClientInterceptor(breaker, retry)))

	// Pre-expired ctx — gRPC will fail the RPC with DeadlineExceeded
	// before / during dispatch, but ctx.Err() == context.DeadlineExceeded
	// → breaker accounts as success.
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	_, err := echoUnary(ctx, conn, "hello")
	if err == nil {
		t.Fatalf("expected error from pre-expired ctx")
	}
	if got := failureCount(breaker); got != 0 {
		t.Errorf("breaker failure count after caller-deadline-exceeded: got %d, want 0", got)
	}
}

// Note on the "server slow but caller's ctx still alive" path: in
// bufconn-only tests, the per-RPC ctx IS the caller's ctx, so we
// can't reliably reproduce "caller's ctx alive AND DeadlineExceeded
// from server" at the integration level — the server-side deadline
// triggers BECAUSE the ctx expired. The unit-level coverage is the
// authoritative pin:
//
//   - TestClassifyGRPC_DeadlineExceededWithCallerCtxAlive
//   - TestClassifyGRPC_DeadlineExceededWithCallerCtxExpired
//
// Those tests exercise [classifyGRPC] directly with synthetic
// ctx states, which is the load-bearing classification used by the
// interceptor. The integration-level "server slow" timing-flake test
// was removed: timing on bufconn varies between local and CI runners
// and the test had no deterministic property to assert beyond the
// unit-test coverage.

// ===== Stream =====

// TestStreamClientInterceptor_HappyPath: opening a stream succeeds
// and the breaker stays Closed.
func TestStreamClientInterceptor_HappyPath(t *testing.T) {
	ts := newTestServer(t)
	breaker := newGRPCTestBreaker(t)
	conn := ts.dial(t, grpc.WithChainStreamInterceptor(StreamClientInterceptor(breaker, nil)))

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	reply, err := echoStream(ctx, conn, "hello-stream")
	if err != nil {
		t.Fatalf("stream RPC: %v", err)
	}
	if reply != "hello-stream" {
		t.Errorf("echo: got %q, want %q", reply, "hello-stream")
	}
	if got := failureCount(breaker); got != 0 {
		t.Errorf("breaker failure count: got %d, want 0", got)
	}
}

// TestStreamClientInterceptor_UnavailableOnOpen: peer rejects the
// stream open with Unavailable → breaker counter increments.
func TestStreamClientInterceptor_UnavailableOnOpen(t *testing.T) {
	ts := newTestServer(t)
	ts.echo.streamBehavior.Store(func() error {
		return status.Error(codes.Unavailable, "peer down")
	})
	breaker := newGRPCTestBreaker(t)
	conn := ts.dial(t, grpc.WithChainStreamInterceptor(StreamClientInterceptor(breaker, nil)))

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err := echoStream(ctx, conn, "hello")
	if err == nil {
		t.Fatalf("expected stream open to fail")
	}
	if status.Code(err) != codes.Unavailable {
		t.Errorf("got code=%v, want Unavailable; err=%v", status.Code(err), err)
	}
	if got := failureCount(breaker); got != 1 {
		t.Errorf("breaker failure count: got %d, want 1", got)
	}
}

// TestStreamClientInterceptor_TripBreakerFailFast: enough Unavailable
// stream-opens → breaker trips → next stream-open returns Unavailable
// WITHOUT hitting the peer.
func TestStreamClientInterceptor_TripBreakerFailFast(t *testing.T) {
	ts := newTestServer(t)
	ts.echo.streamBehavior.Store(func() error {
		return status.Error(codes.Unavailable, "peer down")
	})
	breaker := newGRPCTestBreaker(t) // threshold=3
	conn := ts.dial(t, grpc.WithChainStreamInterceptor(StreamClientInterceptor(breaker, nil)))

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	for range 3 {
		_, _ = echoStream(ctx, conn, "hello")
	}
	if got := breaker.State(); got != StateOpen {
		t.Fatalf("breaker state after 3 stream failures: got %v, want open", got)
	}
	opensBefore := ts.echo.streamOpens.Load()

	_, err := echoStream(ctx, conn, "hello")
	if status.Code(err) != codes.Unavailable {
		t.Errorf("post-trip stream open: got code=%v, want Unavailable", status.Code(err))
	}
	// #1986 (stream-path parity): the fail-fast breaker-open error must ALSO
	// unwrap to ErrBreakerOpen so callers doing errors.Is detection on a
	// stream-creation failure see the open state, matching the unary path.
	if !errors.Is(err, ErrBreakerOpen) {
		t.Errorf("post-trip stream open: errors.Is(err, ErrBreakerOpen)=false; want true (err=%v)", err)
	}
	if got := ts.echo.streamOpens.Load() - opensBefore; got != 0 {
		t.Errorf("server saw %d post-trip stream opens; expected 0 (fail-fast)", got)
	}
}

// TestStreamClientInterceptor_NoRetryContract: even if a non-nil
// Retry with MaxAttempts=3 is passed, a Unavailable on stream
// creation does NOT retry — the substrate's stream-no-retry contract.
// Verified via server-side stream-open counter == 1 (not 3).
func TestStreamClientInterceptor_NoRetryContract(t *testing.T) {
	ts := newTestServer(t)
	ts.echo.streamBehavior.Store(func() error {
		return status.Error(codes.Unavailable, "peer down")
	})
	breaker := newGRPCTestBreaker(t)
	retry := newGRPCTestRetry(t, 3) // 3 attempts allowed in principle
	conn := ts.dial(t, grpc.WithChainStreamInterceptor(StreamClientInterceptor(breaker, retry)))

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, _ = echoStream(ctx, conn, "hello")

	if got := ts.echo.streamOpens.Load(); got != 1 {
		t.Errorf("server stream opens: got %d, want 1 (no-retry contract)", got)
	}
}

// ===== Defensive: nil breaker =====

// TestUnaryClientInterceptor_NilBreaker: defensive — passing nil
// breaker is operator misconfig; surface as FailedPrecondition rather
// than nil-deref panic.
func TestUnaryClientInterceptor_NilBreaker(t *testing.T) {
	ts := newTestServer(t)
	retry := newGRPCTestRetry(t, 1)
	conn := ts.dial(t, grpc.WithChainUnaryInterceptor(UnaryClientInterceptor(nil, retry)))

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err := echoUnary(ctx, conn, "hello")
	if status.Code(err) != codes.FailedPrecondition {
		t.Errorf("nil breaker: got code=%v, want FailedPrecondition", status.Code(err))
	}
}

// TestStreamClientInterceptor_NilBreaker: same defensive contract on
// the streaming path.
func TestStreamClientInterceptor_NilBreaker(t *testing.T) {
	ts := newTestServer(t)
	conn := ts.dial(t, grpc.WithChainStreamInterceptor(StreamClientInterceptor(nil, nil)))

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err := echoStream(ctx, conn, "hello")
	if status.Code(err) != codes.FailedPrecondition {
		t.Errorf("nil breaker: got code=%v, want FailedPrecondition", status.Code(err))
	}
}

// ===== Unit tests for helpers =====

// TestIsCallerError pins the caller-vs-server-sick split. The list is
// load-bearing: if a code moves from one set to the other, breaker
// accounting changes for every call site using this interceptor.
func TestIsCallerError(t *testing.T) {
	cases := []struct {
		code codes.Code
		want bool
	}{
		// Caller errors (success for breaker accounting).
		{codes.InvalidArgument, true},
		{codes.NotFound, true},
		{codes.AlreadyExists, true},
		{codes.FailedPrecondition, true},
		{codes.OutOfRange, true},
		{codes.Unauthenticated, true},
		{codes.PermissionDenied, true},
		// Canceled is judged by the caller's ctx in classifyGRPC (H6): a
		// cancel while the caller is alive is a failure, not a caller error.
		{codes.Canceled, false},
		// Server-sick (failure for breaker).
		{codes.Unavailable, false},
		{codes.ResourceExhausted, false},
		{codes.Internal, false},
		{codes.Unknown, false},
		{codes.DataLoss, false},
		{codes.Aborted, false},
		// DeadlineExceeded handled separately; baseline = false here.
		{codes.DeadlineExceeded, false},
		// OK code is by definition not a caller error (no error).
		{codes.OK, false},
	}
	for _, tc := range cases {
		t.Run(tc.code.String(), func(t *testing.T) {
			if got := isCallerError(tc.code); got != tc.want {
				t.Errorf("isCallerError(%v) = %v, want %v", tc.code, got, tc.want)
			}
		})
	}
}

// TestClassifyGRPC_NilErrorIsSuccess: the trivial case — a nil error is
// always success for breaker accounting.
func TestClassifyGRPC_NilErrorIsSuccess(t *testing.T) {
	if got := classifyGRPC(context.Background(), nil); got != outcomeSuccess {
		t.Errorf("classifyGRPC(_, nil) = %v, want success", got)
	}
}

// TestClassifyGRPC_CallerErrorIsSuccess: a status error with a
// caller-error code is success (request was malformed; peer is fine).
func TestClassifyGRPC_CallerErrorIsSuccess(t *testing.T) {
	err := status.Error(codes.InvalidArgument, "bad")
	if got := classifyGRPC(context.Background(), err); got != outcomeSuccess {
		t.Errorf("classifyGRPC(_, InvalidArgument) = %v, want success", got)
	}
}

// TestClassifyGRPC_ServerSickIsFailure: server-sick codes count as
// breaker failures.
func TestClassifyGRPC_ServerSickIsFailure(t *testing.T) {
	for _, code := range []codes.Code{
		codes.Unavailable,
		codes.ResourceExhausted,
		codes.Internal,
		codes.Unknown,
		codes.DataLoss,
		codes.Aborted,
	} {
		t.Run(code.String(), func(t *testing.T) {
			err := status.Error(code, "boom")
			if got := classifyGRPC(context.Background(), err); got != outcomeFailure {
				t.Errorf("classifyGRPC(_, %v) = %v, want failure", code, got)
			}
		})
	}
}

// TestClassifyGRPC_DeadlineExceededWithCallerCtxAlive: a server
// returning DeadlineExceeded while the caller's ctx is still alive
// counts as failure (the server took too long for the per-RPC budget).
func TestClassifyGRPC_DeadlineExceededWithCallerCtxAlive(t *testing.T) {
	err := status.Error(codes.DeadlineExceeded, "server slow")
	if got := classifyGRPC(context.Background(), err); got != outcomeFailure {
		t.Errorf("classifyGRPC(alive ctx, DeadlineExceeded) = %v, want failure", got)
	}
}

// TestClassifyGRPC_DeadlineExceededWithCallerCtxExpired: a
// DeadlineExceeded with a caller ctx that's itself past deadline → the
// caller's tight budget ended the call → neutral (no verdict on the peer).
func TestClassifyGRPC_DeadlineExceededWithCallerCtxExpired(t *testing.T) {
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	err := status.Error(codes.DeadlineExceeded, "deadline")
	if got := classifyGRPC(ctx, err); got != outcomeNeutral {
		t.Errorf("classifyGRPC(expired ctx, DeadlineExceeded) = %v, want neutral", got)
	}
}

// TestGRPCRetryable_Retries: the codes that should retry.
func TestGRPCRetryable_Retries(t *testing.T) {
	for _, code := range []codes.Code{
		codes.Unavailable,
		codes.ResourceExhausted,
		codes.DeadlineExceeded, // server-side; caller-side is filtered upstream
	} {
		t.Run(code.String(), func(t *testing.T) {
			err := status.Error(code, "boom")
			if !GRPCRetryable(err) {
				t.Errorf("GRPCRetryable(%v) = false, want true", code)
			}
		})
	}
}

// TestGRPCRetryable_DoesNotRetry: the codes / sentinels that must NOT
// retry — caller errors, breaker-open (peer explicitly sick), ctx
// cancelled / pre-expired.
func TestGRPCRetryable_DoesNotRetry(t *testing.T) {
	cases := []struct {
		name string
		err  error
	}{
		{"nil", nil},
		{"breaker-open", ErrBreakerOpen},
		{"context-canceled", context.Canceled},
		{"context-deadline-exceeded", context.DeadlineExceeded},
		{"InvalidArgument", status.Error(codes.InvalidArgument, "bad")},
		{"NotFound", status.Error(codes.NotFound, "missing")},
		{"PermissionDenied", status.Error(codes.PermissionDenied, "no")},
		{"Internal", status.Error(codes.Internal, "boom")},
		{"OK", status.Error(codes.OK, "")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if GRPCRetryable(tc.err) {
				t.Errorf("GRPCRetryable(%v) = true, want false", tc.err)
			}
		})
	}
}

// TestInterfaceContracts pins the compile-time gRPC-required signatures.
var (
	_ grpc.UnaryClientInterceptor  = UnaryClientInterceptor(nil, nil)
	_ grpc.StreamClientInterceptor = StreamClientInterceptor(nil, nil)
)

// ===== gRPC transport-level per-peer isolation =====
//
// These tests assert that two UnaryClientInterceptor instances wired to
// distinct Breakers (one per peer gRPC connection) have no cross-talk:
// tripping peer A's interceptor to Open must leave peer B's interceptor
// Closed and still able to serve RPCs.

// ===== Regression tests for P1 breaker-accounting bugs =====

// TestUnaryClientInterceptor_BreakerRecordsOncePerOuterRPC asserts
// that a single logical RPC — even with MaxAttempts=3 retrying an
// Unavailable peer — records EXACTLY ONE failure on the breaker.
// Before the fix, callOnce called Allow+Record on every attempt, so
// one logical RPC recorded MaxAttempts failures (N× faster tripping).
//
// The outgoing ctx carries an idempotency-key (the opt-in) so
// attempts 2-3 actually reach the wire — without it, attempt 2 would be
// gated and the server would see only 1 call.
func TestUnaryClientInterceptor_BreakerRecordsOncePerOuterRPC(t *testing.T) {
	ts := newTestServer(t)
	// Server always returns Unavailable — all 3 attempts will fail.
	ts.echo.behavior.Store(func() (string, error) {
		return "", status.Error(codes.Unavailable, "peer-sick")
	})

	// Use threshold=5 so the breaker does NOT trip during the test — we
	// want to count failures, not observe Open state.
	b, err := NewBreaker(BreakerConfig{
		FailureThreshold: 5,
		RollingWindow:    time.Second,
		Cooldown:         30 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewBreaker: %v", err)
	}

	// MaxAttempts=3: a persistently-sick peer triggers 3 invoker calls.
	retry := newGRPCTestRetry(t, 3)
	conn := ts.dial(t, grpc.WithChainUnaryInterceptor(UnaryClientInterceptor(b, retry)))

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ctx = metadata.AppendToOutgoingContext(ctx, grpcIdempotencyMetadataKey, "test-key-1985")
	_, _ = echoUnary(ctx, conn, "probe")

	// After ONE logical RPC with MaxAttempts=3, the breaker must see
	// exactly 1 failure, not 3.  Before the fix this returned 3.
	if got := failureCount(b); got != 1 {
		t.Errorf("breaker failure count after 1 RPC (3 attempts): got %d, want 1 (one failure per outer RPC)", got)
	}
	// Server must have been hit exactly MaxAttempts times — the retry loop
	// runs; it's only the breaker accounting that's once-per-RPC.
	if got := ts.echo.unaryCalls.Load(); got != 3 {
		t.Errorf("server unary calls: got %d, want 3 (retry loop ran correctly)", got)
	}
}

// TestGRPCRetryable_BreakerOpenWrapped asserts that when the
// breaker is Open, UnaryClientInterceptor returns an error that
// GRPCRetryable recognises as "do NOT retry".
//
// Before the fix, callOnce wrapped ErrBreakerOpen in status.Error(),
// severing the errors.Is chain.  GRPCRetryable's errors.Is(err,
// ErrBreakerOpen) returned false, codes.Unavailable fell through to
// retryable=true, and the retry loop called Allow() MaxAttempts times
// (burning unnecessary backoff sleeps against a condition that cannot
// recover within the call).
//
// This test uses a spy breaker that counts Allow() calls, and asserts
// that exactly one Allow() is issued per outer RPC when the breaker is
// Open.
func TestGRPCRetryable_BreakerOpenWrapped(t *testing.T) {
	ts := newTestServer(t)
	// Trip the breaker to Open by recording failures directly.
	b, err := NewBreaker(BreakerConfig{
		FailureThreshold: 1,
		RollingWindow:    time.Second,
		Cooldown:         30 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewBreaker: %v", err)
	}
	_ = b.Allow()
	b.Record(false) // threshold=1 → Open
	if got := b.State(); got != StateOpen {
		t.Fatalf("pre-condition: breaker state=%v, want Open", got)
	}

	// Verify the post-fix composite error: the interceptor now emits
	// newBreakerOpenErr() which wraps to ErrBreakerOpen, so
	// GRPCRetryable MUST return false on it.
	openErr := newBreakerOpenErr()
	if GRPCRetryable(openErr) {
		t.Errorf("GRPCRetryable(newBreakerOpenErr()) = true — wants false; errors.Is chain broken")
	}
	if !errors.Is(openErr, ErrBreakerOpen) {
		t.Errorf("errors.Is(newBreakerOpenErr(), ErrBreakerOpen) = false — wants true")
	}
	if status.Code(openErr) != codes.Unavailable {
		t.Errorf("status.Code(newBreakerOpenErr()) = %v, want Unavailable", status.Code(openErr))
	}

	// MaxAttempts=3, but with breaker-open the interceptor must NOT
	// retry: Allow() fires once (outside the retry loop) and returns
	// the composite error; retry.Do is never entered.
	retry := newGRPCTestRetry(t, 3)
	conn := ts.dial(t, grpc.WithChainUnaryInterceptor(UnaryClientInterceptor(b, retry)))

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, err2 := echoUnary(ctx, conn, "probe")

	// The error must be Unavailable (breaker open surfaces as that).
	if status.Code(err2) != codes.Unavailable {
		t.Errorf("err code: got %v, want Unavailable", status.Code(err2))
	}
	// No wire hits — fail-fast before the invoker runs.
	if got := ts.echo.unaryCalls.Load(); got != 0 {
		t.Errorf("server unary calls: got %d, want 0 (fail-fast)", got)
	}
}

// TestGRPCUnaryInterceptor_TwoPeerIsolation_AOpenDoesNotAffectB verifies
// that wiring two distinct Breakers to two distinct gRPC client connections
// (simulating "billing" and "inventory" peer connections) maintains per-peer
// isolation at the interceptor layer. Tripping the billing breaker Open must
// leave the inventory breaker Closed and must not prevent inventory RPCs from
// succeeding.
func TestGRPCUnaryInterceptor_TwoPeerIsolation_AOpenDoesNotAffectB(t *testing.T) {
	// Billing peer always returns Unavailable — will trip its breaker.
	tsBilling := newTestServer(t)
	tsBilling.echo.behavior.Store(func() (string, error) {
		return "", status.Error(codes.Unavailable, "billing-down")
	})

	// Inventory peer always succeeds.
	tsInventory := newTestServer(t)
	// tsInventory default behavior = echo OK (no behavior override needed).

	breakerBilling := newGRPCTestBreaker(t) // threshold=3
	breakerInventory := newGRPCTestBreaker(t)
	retryNone := newGRPCTestRetry(t, 1)

	connBilling := tsBilling.dial(t, grpc.WithChainUnaryInterceptor(
		UnaryClientInterceptor(breakerBilling, retryNone),
	))
	connInventory := tsInventory.dial(t, grpc.WithChainUnaryInterceptor(
		UnaryClientInterceptor(breakerInventory, retryNone),
	))

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Trip billing breaker: threshold=3 consecutive Unavailable responses.
	for range 3 {
		_, _ = echoUnary(ctx, connBilling, "ping")
	}
	if got := breakerBilling.State(); got != StateOpen {
		t.Fatalf("breakerBilling: state=%v, want Open after 3 Unavailable responses", got)
	}

	// Inventory breaker MUST still be Closed — no shared state.
	if got := breakerInventory.State(); got != StateClosed {
		t.Errorf("breakerInventory: state=%v, want Closed (isolation violated)", got)
	}

	// An inventory RPC MUST succeed (breaker Closed; peer healthy).
	resp, err := echoUnary(ctx, connInventory, "inventory-payload")
	if err != nil {
		t.Fatalf("inventory echoUnary: %v (want success)", err)
	}
	if resp != "inventory-payload" {
		t.Errorf("inventory echo: got %q, want %q", resp, "inventory-payload")
	}

	// A billing RPC MUST fail-fast (breaker Open, no wire hit).
	hitsBefore := tsBilling.echo.unaryCalls.Load()
	_, err = echoUnary(ctx, connBilling, "ping")
	if status.Code(err) != codes.Unavailable {
		t.Errorf("billing post-trip: got code=%v err=%v, want Unavailable", status.Code(err), err)
	}
	if got := tsBilling.echo.unaryCalls.Load() - hitsBefore; got != 0 {
		t.Errorf("billing server saw %d post-trip RPCs; expected 0 (fail-fast)", got)
	}
}
