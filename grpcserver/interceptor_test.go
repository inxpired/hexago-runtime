package grpcserver

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// TestNewRequestID_NonZeroOnSuccess asserts that newRequestID normally
// returns a non-zero (non-all-zeros) hex string under normal conditions.
// Before the fix: crypto/rand errors were silenced with `_, _ = rand.Read`
// and the function returned hex.EncodeToString of all-zero bytes — two
// concurrent requests could share the same predictable ID.
//
// RED before fix: under a mocked rand failure, the function would return
// the all-zero ID "00000000000000000000000000000000".
// GREEN after fix: the non-rand fallback uses a nanosecond timestamp so
// the result is not the constant zero string.
//
// This test validates the normal (non-error) path: newRequestID must
// never return all-zero under normal crypto/rand operation.
func TestNewRequestID_GrpcNonZeroOnSuccess(t *testing.T) {
	const zeroID = "00000000000000000000000000000000"
	for i := range 20 {
		id := newRequestID()
		if id == zeroID {
			t.Errorf("iteration %d: newRequestID returned all-zero ID", i)
		}
		if len(id) != 32 {
			t.Errorf("iteration %d: ID length = %d, want 32 hex chars", i, len(id))
		}
		// Verify it is a valid hex string (only [0-9a-f]).
		for j, c := range id {
			if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
				t.Errorf("iteration %d: non-hex char %q at position %d in ID %q", i, c, j, id)
				break
			}
		}
	}
}

// TestNewRequestID_GrpcUniqueness asserts that multiple consecutive calls
// produce distinct IDs — a predictable or constant ID would mean all
// requests share the same identifier, breaking tracing / log correlation.
func TestNewRequestID_GrpcUniqueness(t *testing.T) {
	const n = 50
	seen := make(map[string]bool, n)
	for i := range n {
		id := newRequestID()
		if seen[id] {
			t.Errorf("duplicate ID %q at iteration %d", id, i)
		}
		seen[id] = true
	}
	if len(seen) < n {
		t.Errorf("only %d unique IDs out of %d calls — IDs are not sufficiently unique", len(seen), n)
	}
}

// TestNewRequestID_GrpcNotAllZeros asserts that the zero ID is never
// produced — before the fix, a silenced rand.Read error would cause
// the all-zero ID to be returned.
func TestNewRequestID_GrpcNotAllZeros(t *testing.T) {
	zeroID := strings.Repeat("0", 32)
	for i := range 100 {
		if id := newRequestID(); id == zeroID {
			t.Errorf("iteration %d: newRequestID returned all-zero ID %q", i, id)
		}
	}
}

// TestNewRequestIDFallback_FillsBothHalves is the RED-before-GREEN test for
// the upper-half fill. Before the fix, newRequestIDFallback only wrote
// the nanosecond timestamp into b[:8], leaving b[8:16] as zero bytes — two
// goroutines calling at the same UnixNano would produce the same 32-char hex
// ID, contradicting the uniqueness guarantee in the function comment.
//
// Design property: the fallback ID must have non-zero bytes in the UPPER half
// (b[8:16]) so that same-nanosecond calls produce distinct IDs. After the fix,
// the upper half is populated with a per-process atomic counter.
//
// RED before fix: upper 8 bytes are all zero → IDs share the same suffix.
// GREEN after fix: upper 8 bytes carry an incrementing counter → suffix differs.
func TestNewRequestIDFallback_FillsBothHalves(t *testing.T) {
	// Collect 8 fallback IDs. Each is 32 hex chars = 16 bytes.
	// Verify the upper half (chars 16-31) is not constant across all calls:
	// if it were constant zero (the pre-fix behavior), all IDs would share
	// the same suffix and concurrent same-nanosecond callers would collide.
	const n = 8
	ids := make([]string, n)
	for i := range n {
		ids[i] = newRequestIDFallback()
	}
	// All IDs must be 32 hex chars long and valid hex.
	for i, id := range ids {
		if len(id) != 32 {
			t.Errorf("fallback id[%d] length = %d, want 32", i, len(id))
		}
		if _, err := hex.DecodeString(id); err != nil {
			t.Errorf("fallback id[%d] = %q is not valid hex: %v", i, id, err)
		}
	}
	// Upper half (hex chars 16-31) must NOT be identical across all calls.
	// Pre-fix: all upper halves are "0000000000000000". Post-fix: they differ
	// because the counter increments on each call.
	upperHalves := make(map[string]bool)
	for _, id := range ids {
		upperHalves[id[16:]] = true
	}
	if len(upperHalves) < 2 {
		t.Errorf("fallback upper halves are all identical (%v) — b[8:16] not populated; concurrent same-nanosecond callers would collide", upperHalves)
	}
}

// TestNewRequestIDFallback_ConcurrentUniqueness is the concurrent regression
// test for the same-nanosecond collision. Spawns 200 goroutines all calling newRequestIDFallback
// simultaneously and asserts no two IDs are equal. Pre-fix, goroutines that
// raced to the same UnixNano would all produce the same 32-char ID.
//
// RED before fix: duplicate IDs expected when multiple goroutines hit the same
// nanosecond timestamp. GREEN after fix: the atomic counter differentiates
// same-nanosecond calls.
func TestNewRequestIDFallback_ConcurrentUniqueness(t *testing.T) {
	const goroutines = 200
	results := make([]string, goroutines)
	var wg sync.WaitGroup
	wg.Add(goroutines)
	for i := range goroutines {
		go func(idx int) {
			defer wg.Done()
			results[idx] = newRequestIDFallback()
		}(i)
	}
	wg.Wait()

	seen := make(map[string]struct{}, goroutines)
	for i, id := range results {
		if _, dup := seen[id]; dup {
			t.Errorf("goroutine %d produced duplicate fallback ID %q", i, id)
		}
		seen[id] = struct{}{}
	}
}

// TestDefaultStreamInterceptors_HasRecoveryInterceptor is the RED-before-GREEN
// test for the stream panic-recovery gap. Before the fix, DefaultStreamInterceptors
// returned nil (empty chain), leaving streaming RPCs without panic recovery —
// a panic in any hand-wired stream handler would propagate unrecovered (no
// codes.Internal to client, no structured log). The unary chain already has
// RecoveryInterceptor; the stream chain must be at parity.
//
// Design property: DefaultStreamInterceptors must return a non-empty chain
// that includes a stream panic-recovery interceptor.
//
// RED before fix: len == 0 → assertion "want >= 1" fails.
// GREEN after fix: chain contains at least one interceptor (stream recovery).
func TestDefaultStreamInterceptors_HasRecoveryInterceptor(t *testing.T) {
	logger, _ := testLogger()
	chain := DefaultStreamInterceptors(logger)
	if len(chain) < 1 {
		t.Fatalf("DefaultStreamInterceptors: got %d interceptors, want >= 1 (stream recovery must be present)", len(chain))
	}
}

// TestStreamRecoveryInterceptor_ConvertsPanicToInternal is the primary
// behavioral test for the stream panic-recovery gap. The stream recovery interceptor must
// convert a panic in a stream handler into a codes.Internal gRPC status —
// exactly the same guarantee RecoveryInterceptor provides on the unary chain.
//
// Design property: a panic in a streaming handler must NOT crash the goroutine
// or leave the client waiting; it must return codes.Internal.
//
// RED before fix: no stream recovery interceptor exists to call.
// GREEN after fix: StreamRecoveryInterceptor converts panic to Internal + logs.
func TestStreamRecoveryInterceptor_ConvertsPanicToInternal(t *testing.T) {
	logger, buf := testLogger()
	ic := StreamRecoveryInterceptor(logger)

	ss := &noopServerStream{}
	panicHandler := func(_ any, _ grpc.ServerStream) error {
		panic("stream-boom")
	}
	info := &grpc.StreamServerInfo{FullMethod: "/test.Service/StreamPanic"}

	err := ic(nil, ss, info, panicHandler)
	if err == nil {
		t.Fatalf("stream panic: expected error, got nil")
	}
	if status.Code(err) != codes.Internal {
		t.Errorf("stream panic: got code %s, want Internal", status.Code(err))
	}

	// Recovery must log the panic.
	logOut := buf.String()
	if logOut == "" {
		t.Errorf("stream panic: no log line emitted; recovery interceptor must log panics")
	}
}

// TestDefaultStreamInterceptors_ChainRecoversPanic verifies end-to-end that
// the chain returned by DefaultStreamInterceptors actually recovers a panic
// in a stream handler and returns codes.Internal.
//
// Design property: a panic in any hand-wired stream handler is caught by the
// recovery interceptor wired via DefaultStreamInterceptors.
func TestDefaultStreamInterceptors_ChainRecoversPanic(t *testing.T) {
	logger, _ := testLogger()
	chain := DefaultStreamInterceptors(logger)

	ss := &noopServerStream{}
	panicHandler := func(_ any, _ grpc.ServerStream) error {
		panic("chain-stream-boom")
	}
	info := &grpc.StreamServerInfo{FullMethod: "/test.Service/ChainStreamPanic"}

	// Walk the chain in order (first interceptor is outermost).
	handler := panicHandler
	for _, v := range slices.Backward(chain) {
		next := handler
		ic := v
		handler = func(srv any, ss grpc.ServerStream) error {
			return ic(srv, ss, info, next)
		}
	}

	err := handler(nil, ss)
	if status.Code(err) != codes.Internal {
		t.Errorf("chain stream panic: got code %s, want Internal", status.Code(err))
	}
}

// TestStreamRequestIDInterceptor_HonorsIncomingMetadata is the regression test
// for stream parity. StreamRequestIDInterceptor must honor a
// valid x-request-id from incoming metadata, mirroring the unary behavior.
//
// Design property: stream interceptors must provide the same request-ID
// propagation as the unary chain.
func TestStreamRequestIDInterceptor_HonorsIncomingMetadata(t *testing.T) {
	ic := StreamRequestIDInterceptor()
	ss := &metadataServerStream{
		noopServerStream: noopServerStream{},
		md:               metadata.Pairs(RequestIDMetadataKey, "stream-rid"),
	}
	info := &grpc.StreamServerInfo{FullMethod: "/test.Service/StreamMethod"}

	var gotID string
	handler := func(_ any, stream grpc.ServerStream) error {
		gotID = RequestIDFromContext(stream.Context())
		return nil
	}
	if err := ic(nil, ss, info, handler); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotID != "stream-rid" {
		t.Errorf("stream request ID = %q, want stream-rid", gotID)
	}
}

// TestStreamRequestIDInterceptor_GeneratesWhenAbsent asserts that
// StreamRequestIDInterceptor generates a fresh ID when no x-request-id is
// present in incoming metadata, mirroring the unary behavior.
func TestStreamRequestIDInterceptor_GeneratesWhenAbsent(t *testing.T) {
	ic := StreamRequestIDInterceptor()
	ss := &noopServerStream{}
	info := &grpc.StreamServerInfo{FullMethod: "/test.Service/StreamMethod"}

	var gotID string
	handler := func(_ any, stream grpc.ServerStream) error {
		gotID = RequestIDFromContext(stream.Context())
		return nil
	}
	if err := ic(nil, ss, info, handler); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(gotID) != 32 {
		t.Errorf("generated stream ID len = %d, want 32 hex chars; got %q", len(gotID), gotID)
	}
}

// TestStreamLoggingInterceptor_EmitsAccessLog is the regression test for
// the missing stream access log. Before the fix there was no StreamLoggingInterceptor; streaming
// RPCs produced no access log. After the fix, one "grpc_stream" log line is
// emitted per RPC.
//
// Design property: every streaming RPC must produce an access log line with
// method, status, and duration_ms, mirroring unary LoggingInterceptor behavior.
func TestStreamLoggingInterceptor_EmitsAccessLog(t *testing.T) {
	logger, buf := testLogger()
	ic := StreamLoggingInterceptor(logger)
	ss := &noopServerStream{}
	info := &grpc.StreamServerInfo{FullMethod: "/test.Service/StreamLog"}

	handler := func(_ any, _ grpc.ServerStream) error { return nil }
	if err := ic(nil, ss, info, handler); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	m := readJSONLine(t, buf)
	if m["method"] != "/test.Service/StreamLog" {
		t.Errorf("method = %v", m["method"])
	}
	if m["msg"] != "grpc_stream" {
		t.Errorf("msg = %v, want grpc_stream", m["msg"])
	}
	if m["status"] != codes.OK.String() {
		t.Errorf("status = %v, want OK", m["status"])
	}
	if _, ok := m["duration_ms"]; !ok {
		t.Errorf("duration_ms missing")
	}
}

// TestStreamLoggingInterceptor_NilLoggerFallsBackToSlogDefault is the regression
// test for issue #2754 (stream logging half). StreamLoggingInterceptor(nil) must
// not panic — nil falls back to slog.Default().
func TestStreamLoggingInterceptor_NilLoggerFallsBackToSlogDefault(t *testing.T) {
	ic := StreamLoggingInterceptor(nil)
	ss := &noopServerStream{}
	info := &grpc.StreamServerInfo{FullMethod: "/test.Service/StreamLogNil"}

	defer func() {
		if r := recover(); r != nil {
			t.Errorf("StreamLoggingInterceptor(nil) panicked: %v — nil logger must fall back to slog.Default()", r)
		}
	}()
	if err := ic(nil, ss, info, func(_ any, _ grpc.ServerStream) error { return nil }); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestDefaultStreamInterceptors_HasThreeInterceptors is the RED-before-GREEN
// regression test for stream parity. Before the fix, DefaultStreamInterceptors
// returned only [StreamRecoveryInterceptor] (len == 1). After the fix it returns
// [StreamRequestIDInterceptor, StreamLoggingInterceptor, StreamRecoveryInterceptor]
// (len == 3), bringing the stream chain to parity with the unary chain.
func TestDefaultStreamInterceptors_HasThreeInterceptors(t *testing.T) {
	logger, _ := testLogger()
	chain := DefaultStreamInterceptors(logger)
	if len(chain) != 3 {
		t.Fatalf("DefaultStreamInterceptors: got %d interceptors, want 3 (RequestID + Logging + Recovery; issue #2791)", len(chain))
	}
}

// TestDefaultStreamInterceptors_FullChainPropagatesRequestID verifies
// end-to-end that a streaming RPC under the full DefaultStreamInterceptors chain
// receives a request ID in its context. This tests the chain wiring (RequestID
// outermost → enriches ctx → Logging reads from enriched ctx → Recovery handles panics).
func TestDefaultStreamInterceptors_FullChainPropagatesRequestID(t *testing.T) {
	logger, buf := testLogger()
	chain := DefaultStreamInterceptors(logger)
	ss := &metadataServerStream{
		noopServerStream: noopServerStream{},
		md:               metadata.Pairs(RequestIDMetadataKey, "e2e-stream-rid"),
	}
	info := &grpc.StreamServerInfo{FullMethod: "/test.Service/E2EStream"}

	var gotID string
	// Typed as grpc.StreamHandler: the error return is required by the
	// interceptor-chain signature even though this probe never fails.
	var handler grpc.StreamHandler = func(_ any, stream grpc.ServerStream) error {
		gotID = RequestIDFromContext(stream.Context())
		return nil
	}

	// Apply chain outermost-first (index 0 = outermost).
	h := handler
	for _, v := range slices.Backward(chain) {
		next := h
		ic := v
		h = func(srv any, s grpc.ServerStream) error {
			return ic(srv, s, info, next)
		}
	}
	if err := h(nil, ss); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotID != "e2e-stream-rid" {
		t.Errorf("stream context request_id = %q, want e2e-stream-rid", gotID)
	}
	// Logging must emit a log line containing request_id.
	m := readJSONLine(t, buf)
	if m["request_id"] != "e2e-stream-rid" {
		t.Errorf("log request_id = %v, want e2e-stream-rid", m["request_id"])
	}
}

// metadataServerStream is a noopServerStream that injects metadata into the
// context, allowing StreamRequestIDInterceptor tests to supply inbound
// x-request-id values.
type metadataServerStream struct {
	noopServerStream
	md metadata.MD
}

func (m *metadataServerStream) Context() context.Context {
	return metadata.NewIncomingContext(context.Background(), m.md)
}

// noopServerStream is a minimal grpc.ServerStream for testing the stream
// interceptors. None of its methods are called by the recovery interceptor —
// it only needs to satisfy the interface.
type noopServerStream struct{}

func (noopServerStream) SetHeader(metadata.MD) error  { return nil }
func (noopServerStream) SendHeader(metadata.MD) error { return nil }
func (noopServerStream) SetTrailer(metadata.MD)       {}
func (noopServerStream) Context() context.Context     { return context.Background() }
func (noopServerStream) SendMsg(any) error            { return nil }
func (noopServerStream) RecvMsg(any) error            { return nil }

// withInMemoryTracing installs an in-memory span recorder as the global tracer
// provider for the duration of the test, restoring the prior provider on cleanup.
func withInMemoryTracing(t *testing.T) {
	t.Helper()
	recorder := tracetest.NewSpanRecorder()
	// AlwaysSample overrides OTEL_TRACES_SAMPLER, which the SDK would
	// otherwise apply: these tests need recording spans.
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithSpanProcessor(recorder),
		sdktrace.WithSampler(sdktrace.AlwaysSample()),
	)
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() {
		_ = tp.Shutdown(context.Background())
		otel.SetTracerProvider(prev)
	})
}

func testLogger() (*slog.Logger, *bytes.Buffer) {
	var buf bytes.Buffer
	return slog.New(slog.NewJSONHandler(&buf, nil)), &buf
}

func readJSONLine(t *testing.T, buf *bytes.Buffer) map[string]any {
	t.Helper()
	line := strings.TrimSpace(buf.String())
	if line == "" {
		t.Fatalf("no log line emitted")
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(line), &m); err != nil {
		t.Fatalf("unmarshal log line %q: %v", line, err)
	}
	return m
}

func TestLoggingInterceptor_StampsMethodStatusDuration(t *testing.T) {
	logger, buf := testLogger()
	ic := LoggingInterceptor(logger)
	info := &grpc.UnaryServerInfo{FullMethod: "/test.Service/Method"}
	handler := func(ctx context.Context, req any) (any, error) { return "ok", nil }

	if _, err := ic(context.Background(), nil, info, handler); err != nil {
		t.Fatalf("handler err: %v", err)
	}
	m := readJSONLine(t, buf)
	if m["method"] != "/test.Service/Method" {
		t.Errorf("method = %v", m["method"])
	}
	if m["status"] != codes.OK.String() {
		t.Errorf("status = %v, want %s", m["status"], codes.OK.String())
	}
	if _, ok := m["duration_ms"]; !ok {
		t.Errorf("duration_ms missing")
	}
	if m["msg"] != "grpc" {
		t.Errorf("msg = %v", m["msg"])
	}
}

func TestLoggingInterceptor_LogsErrorStatus(t *testing.T) {
	logger, buf := testLogger()
	ic := LoggingInterceptor(logger)
	info := &grpc.UnaryServerInfo{FullMethod: "/test.Service/Method"}
	handler := func(ctx context.Context, req any) (any, error) {
		return nil, status.Errorf(codes.NotFound, "nope")
	}
	if _, err := ic(context.Background(), nil, info, handler); err == nil {
		t.Fatalf("expected err")
	}
	m := readJSONLine(t, buf)
	if m["status"] != codes.NotFound.String() {
		t.Errorf("status = %v, want NotFound", m["status"])
	}
}

func TestRequestIDInterceptor_HonorsIncomingMetadata(t *testing.T) {
	ic := RequestIDInterceptor()
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(RequestIDMetadataKey, "preset-id"))
	var seen string
	handler := func(ctx context.Context, req any) (any, error) {
		seen = RequestIDFromContext(ctx)
		return nil, nil
	}
	if _, err := ic(ctx, nil, &grpc.UnaryServerInfo{}, handler); err != nil {
		t.Fatalf("err: %v", err)
	}
	if seen != "preset-id" {
		t.Errorf("request id = %q, want preset-id", seen)
	}
}

func TestRequestIDInterceptor_GeneratesWhenAbsent(t *testing.T) {
	ic := RequestIDInterceptor()
	var seen string
	handler := func(ctx context.Context, req any) (any, error) {
		seen = RequestIDFromContext(ctx)
		return nil, nil
	}
	if _, err := ic(context.Background(), nil, &grpc.UnaryServerInfo{}, handler); err != nil {
		t.Fatalf("err: %v", err)
	}
	if len(seen) != 32 {
		t.Errorf("expected 32-char hex id, got %q", seen)
	}
}

func TestRecoveryInterceptor_ConvertsPanicToInternal(t *testing.T) {
	logger, buf := testLogger()
	ic := RecoveryInterceptor(logger)
	handler := func(ctx context.Context, req any) (any, error) { panic("boom") }
	_, err := ic(context.Background(), nil, &grpc.UnaryServerInfo{FullMethod: "/test.Service/Panic"}, handler)
	if err == nil {
		t.Fatalf("expected err")
	}
	if status.Code(err) != codes.Internal {
		t.Errorf("status = %v, want Internal", status.Code(err))
	}
	m := readJSONLine(t, buf)
	if m["msg"] != "panic" {
		t.Errorf("log msg = %v, want panic", m["msg"])
	}
}

func TestDefaultInterceptors_ReturnsExpectedChain(t *testing.T) {
	logger, _ := testLogger()
	chain := DefaultInterceptors(logger)
	if len(chain) != 3 {
		t.Fatalf("got %d interceptors, want 3", len(chain))
	}
}

// TestDefaultInterceptors_ChainProducesLoggedPanic verifies end-to-end that
// a panicking handler under the full chain still produces a log line
// (because Recovery is outermost) AND returns Internal.
func TestDefaultInterceptors_ChainProducesLoggedPanic(t *testing.T) {
	logger, buf := testLogger()
	chain := DefaultInterceptors(logger)
	// Manually compose like grpc.ChainUnaryInterceptor does — outermost first.
	wrapped := func(ctx context.Context, req any) (any, error) { panic("x") }
	handler := wrapped
	for _, v := range slices.Backward(chain) {
		next := handler
		ic := v
		handler = func(ctx context.Context, req any) (any, error) {
			return ic(ctx, req, &grpc.UnaryServerInfo{FullMethod: "/m"}, next)
		}
	}
	_, err := handler(context.Background(), nil)
	if !errors.Is(err, err) || status.Code(err) != codes.Internal {
		t.Errorf("expected Internal err, got %v", err)
	}
	// Expect two log lines: panic (from Recovery) + grpc (from Logging).
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 log lines, got %d:\n%s", len(lines), buf.String())
	}
	var panicLine, grpcLine map[string]any
	_ = json.Unmarshal([]byte(lines[0]), &panicLine)
	_ = json.Unmarshal([]byte(lines[1]), &grpcLine)
	if panicLine["msg"] != "panic" {
		t.Errorf("first line msg = %v", panicLine["msg"])
	}
	if grpcLine["msg"] != "grpc" || grpcLine["status"] != codes.Internal.String() {
		t.Errorf("grpc line wrong: %v", grpcLine)
	}
}

// TestDefaultStreamInterceptors_HasAtLeastOneInterceptor asserts that
// DefaultStreamInterceptors returns a non-empty chain. It previously returned
// nil (empty, no recovery) but now includes StreamRecoveryInterceptor as
// defense-in-depth for hand-wired streaming RPCs (sec-grpc-01).
func TestDefaultStreamInterceptors_HasAtLeastOneInterceptor(t *testing.T) {
	logger, _ := testLogger()
	if chain := DefaultStreamInterceptors(logger); len(chain) < 1 {
		t.Errorf("DefaultStreamInterceptors: got %d interceptors, want >= 1 (stream recovery must be present)", len(chain))
	}
}

// TestRecoveryInterceptor_LogsPanicTypeNotRawValue asserts that RecoveryInterceptor
// logs the Go type name of the panicked value under "panic_type" and does NOT log
// the raw value (which would leak exported struct fields into error logs).
// Design property: PII-bearing domain structs must not serialize into ERROR logs
// on panic.
func TestRecoveryInterceptor_LogsPanicTypeNotRawValue(t *testing.T) {
	type secretUser struct {
		Email    string
		Password string
	}
	panicVal := secretUser{Email: "admin@example.com", Password: "hunter2"}

	logger, buf := testLogger()
	ic := RecoveryInterceptor(logger)
	handler := func(ctx context.Context, req any) (any, error) {
		panic(panicVal)
	}
	_, err := ic(context.Background(), nil, &grpc.UnaryServerInfo{FullMethod: "/test.Service/PanicPII"}, handler)
	if err == nil {
		t.Fatalf("expected error from panicking handler")
	}
	if status.Code(err) != codes.Internal {
		t.Errorf("status = %v, want Internal", status.Code(err))
	}

	logLine := buf.String()
	// Raw PII field values must NOT appear in the log.
	if strings.Contains(logLine, "admin@example.com") {
		t.Errorf("PII email leaked into panic log: %s", logLine)
	}
	if strings.Contains(logLine, "hunter2") {
		t.Errorf("PII password leaked into panic log: %s", logLine)
	}

	// Type name must appear under panic_type.
	m := readJSONLine(t, buf)
	pt, _ := m["panic_type"].(string)
	if !strings.Contains(pt, "secretUser") {
		t.Errorf("panic_type = %q, want it to contain 'secretUser'", pt)
	}
	// "value" key must not be present.
	if _, hasValue := m["value"]; hasValue {
		t.Errorf("log entry must not contain raw 'value' key; entry: %v", m)
	}
}

// TestLoggingInterceptor_StampsTraceIDSpanIDWhenSpanValid asserts that
// LoggingInterceptor appends trace_id and span_id to the RPC log line when the
// context carries a valid OTEL span. Design property: correlate gRPC access logs
// with distributed traces.
func TestLoggingInterceptor_StampsTraceIDSpanIDWhenSpanValid(t *testing.T) {
	withInMemoryTracing(t)

	ctx, span := otel.Tracer("test").Start(context.Background(), "test-rpc")
	defer span.End()
	wantTraceID := span.SpanContext().TraceID().String()
	wantSpanID := span.SpanContext().SpanID().String()

	logger, buf := testLogger()
	ic := LoggingInterceptor(logger)
	info := &grpc.UnaryServerInfo{FullMethod: "/test.Service/Traced"}
	handler := func(ctx context.Context, req any) (any, error) { return nil, nil }

	if _, err := ic(ctx, nil, info, handler); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	m := readJSONLine(t, buf)
	if m["trace_id"] != wantTraceID {
		t.Errorf("trace_id = %v, want %s", m["trace_id"], wantTraceID)
	}
	if m["span_id"] != wantSpanID {
		t.Errorf("span_id = %v, want %s", m["span_id"], wantSpanID)
	}
}

// TestLoggingInterceptor_NilLoggerFallsBackToSlogDefault is the regression test
// for the nil-logger panic. Before the fix, LoggingInterceptor(nil) panicked at the
// logger.LogAttrs call inside its deferred closure on every RPC, converting
// requests into TCP closes. After the fix, nil falls back to slog.Default()
// so the call succeeds without panic.
//
// Design property: nil-logger public APIs must not panic (API robustness;
// consistent with the eventbus nil-fallback convention).
func TestLoggingInterceptor_NilLoggerFallsBackToSlogDefault(t *testing.T) {
	ic := LoggingInterceptor(nil)
	info := &grpc.UnaryServerInfo{FullMethod: "/test.Service/Method"}
	handler := func(ctx context.Context, req any) (any, error) { return "ok", nil }

	defer func() {
		if r := recover(); r != nil {
			t.Errorf("LoggingInterceptor(nil) panicked: %v — nil logger must fall back to slog.Default()", r)
		}
	}()
	if _, err := ic(context.Background(), nil, info, handler); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestRecoveryInterceptor_NilLoggerFallsBackToSlogDefault is the regression test
// for the nil-logger panic. Before the fix, RecoveryInterceptor(nil) panicked inside its
// recover'd defer when a downstream handler panicked, converting the panic into
// an unrecovered secondary panic (TCP close). After the fix, nil falls back to
// slog.Default().
func TestRecoveryInterceptor_NilLoggerFallsBackToSlogDefault(t *testing.T) {
	ic := RecoveryInterceptor(nil)
	handler := func(ctx context.Context, req any) (any, error) { panic("boom") }

	defer func() {
		if r := recover(); r != nil {
			t.Errorf("RecoveryInterceptor(nil) panicked: %v — nil logger must fall back to slog.Default()", r)
		}
	}()
	_, err := ic(context.Background(), nil, &grpc.UnaryServerInfo{FullMethod: "/test.Service/Panic"}, handler)
	if err == nil {
		t.Fatalf("expected Internal error from panicking handler")
	}
	if status.Code(err) != codes.Internal {
		t.Errorf("status = %v, want Internal", status.Code(err))
	}
}

// TestStreamRecoveryInterceptor_NilLoggerFallsBackToSlogDefault is the regression
// test for issue #2754 (stream interceptor half). Before the fix,
// StreamRecoveryInterceptor(nil) panicked inside its recover'd defer, converting
// stream panics into unrecovered secondary panics (TCP close).
func TestStreamRecoveryInterceptor_NilLoggerFallsBackToSlogDefault(t *testing.T) {
	ic := StreamRecoveryInterceptor(nil)
	ss := &noopServerStream{}
	handler := func(_ any, _ grpc.ServerStream) error { panic("stream-boom") }
	info := &grpc.StreamServerInfo{FullMethod: "/test.Service/StreamPanic"}

	defer func() {
		if r := recover(); r != nil {
			t.Errorf("StreamRecoveryInterceptor(nil) panicked: %v — nil logger must fall back to slog.Default()", r)
		}
	}()
	err := ic(nil, ss, info, handler)
	if err == nil {
		t.Fatalf("expected Internal error from panicking stream handler")
	}
	if status.Code(err) != codes.Internal {
		t.Errorf("status = %v, want Internal", status.Code(err))
	}
}

// TestLoggingInterceptor_NoTraceIDWhenNoSpan asserts that LoggingInterceptor does
// NOT emit trace_id/span_id when the context has no active OTEL span (zero-value
// span context IsValid() == false). Guards against junk zero-value IDs in logs.
func TestLoggingInterceptor_NoTraceIDWhenNoSpan(t *testing.T) {
	logger, buf := testLogger()
	ic := LoggingInterceptor(logger)
	info := &grpc.UnaryServerInfo{FullMethod: "/test.Service/Plain"}
	handler := func(ctx context.Context, req any) (any, error) { return nil, nil }

	if _, err := ic(context.Background(), nil, info, handler); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	m := readJSONLine(t, buf)
	if _, hasTrace := m["trace_id"]; hasTrace {
		t.Errorf("trace_id must not appear when no span active; entry: %v", m)
	}
	if _, hasSpan := m["span_id"]; hasSpan {
		t.Errorf("span_id must not appear when no span active; entry: %v", m)
	}
}

// --- Regression tests: panic ERROR log carries trace correlation ---

// TestRecoveryInterceptor_PanicLogIncludesTraceCorrelation is the regression
// test for panic-log trace correlation. Before the fix, RecoveryInterceptor's ERROR panic log
// carried only panic_type/stack/method — a panic filtered by level=ERROR was
// not trace-correlatable. After the fix it stamps request_id/trace_id/span_id,
// matching the LoggingInterceptor access line.
//
// Design property: the panic ERROR line must be trace-correlatable.
func TestRecoveryInterceptor_PanicLogIncludesTraceCorrelation(t *testing.T) {
	withInMemoryTracing(t)
	ctx, span := otel.Tracer("test").Start(context.Background(), "panic-rpc")
	defer span.End()
	wantTraceID := span.SpanContext().TraceID().String()
	wantSpanID := span.SpanContext().SpanID().String()
	ctx = context.WithValue(ctx, requestIDKey{}, "rid-grpc")

	logger, buf := testLogger()
	ic := RecoveryInterceptor(logger)
	handler := func(ctx context.Context, req any) (any, error) { panic("boom") }
	_, err := ic(ctx, nil, &grpc.UnaryServerInfo{FullMethod: "/test.Service/Panic"}, handler)
	if status.Code(err) != codes.Internal {
		t.Fatalf("status = %v, want Internal", status.Code(err))
	}
	m := readJSONLine(t, buf)
	if m["msg"] != "panic" {
		t.Fatalf("expected panic log line, got: %v", m)
	}
	if m["level"] != "ERROR" {
		t.Errorf("panic log level = %v, want ERROR", m["level"])
	}
	if m["request_id"] != "rid-grpc" {
		t.Errorf("panic log request_id = %v, want rid-grpc", m["request_id"])
	}
	if m["trace_id"] != wantTraceID {
		t.Errorf("panic log trace_id = %v, want %s", m["trace_id"], wantTraceID)
	}
	if m["span_id"] != wantSpanID {
		t.Errorf("panic log span_id = %v, want %s", m["span_id"], wantSpanID)
	}
}

// TestStreamRecoveryInterceptor_PanicLogIncludesTraceCorrelation is the stream
// counterpart of the trace-correlation fix: the stream panic ERROR line must carry the same
// trace-correlation fields as StreamLoggingInterceptor's access line.
func TestStreamRecoveryInterceptor_PanicLogIncludesTraceCorrelation(t *testing.T) {
	withInMemoryTracing(t)
	ctx, span := otel.Tracer("test").Start(context.Background(), "panic-stream")
	defer span.End()
	wantTraceID := span.SpanContext().TraceID().String()
	wantSpanID := span.SpanContext().SpanID().String()
	ctx = context.WithValue(ctx, requestIDKey{}, "rid-stream")

	logger, buf := testLogger()
	ic := StreamRecoveryInterceptor(logger)
	// streamWithContext (production wrapper) lets the interceptor read our ctx
	// via ss.Context().
	ss := &streamWithContext{ServerStream: noopServerStream{}, ctx: ctx}
	handler := func(_ any, _ grpc.ServerStream) error { panic("stream-boom") }
	err := ic(nil, ss, &grpc.StreamServerInfo{FullMethod: "/test.Service/StreamPanic"}, handler)
	if status.Code(err) != codes.Internal {
		t.Fatalf("status = %v, want Internal", status.Code(err))
	}
	m := readJSONLine(t, buf)
	if m["msg"] != "panic" {
		t.Fatalf("expected panic log line, got: %v", m)
	}
	if m["level"] != "ERROR" {
		t.Errorf("stream panic log level = %v, want ERROR", m["level"])
	}
	if m["request_id"] != "rid-stream" {
		t.Errorf("stream panic log request_id = %v, want rid-stream", m["request_id"])
	}
	if m["trace_id"] != wantTraceID {
		t.Errorf("stream panic log trace_id = %v, want %s", m["trace_id"], wantTraceID)
	}
	if m["span_id"] != wantSpanID {
		t.Errorf("stream panic log span_id = %v, want %s", m["span_id"], wantSpanID)
	}
}

// --- Regression tests: access-log level branches on server-fault code ---

// TestLevelForCode_ServerFaultCodesAreError pins the code→level mapping: the
// gRPC equivalents of HTTP 5xx surface at ERROR; OK and client-fault codes stay
// at INFO. This is the unit-level design property behind the ERROR-level access log.
func TestLevelForCode_ServerFaultCodesAreError(t *testing.T) {
	errorCodes := []codes.Code{
		codes.Unknown, codes.DeadlineExceeded, codes.Unimplemented,
		codes.Internal, codes.Unavailable, codes.DataLoss,
	}
	for _, c := range errorCodes {
		if got := levelForCode(c); got != slog.LevelError {
			t.Errorf("levelForCode(%v) = %v, want ERROR", c, got)
		}
	}
	infoCodes := []codes.Code{
		codes.OK, codes.Canceled, codes.InvalidArgument, codes.NotFound,
		codes.AlreadyExists, codes.PermissionDenied, codes.Unauthenticated,
		codes.ResourceExhausted, codes.FailedPrecondition, codes.Aborted,
		codes.OutOfRange,
	}
	for _, c := range infoCodes {
		if got := levelForCode(c); got != slog.LevelInfo {
			t.Errorf("levelForCode(%v) = %v, want INFO", c, got)
		}
	}
}

// TestLoggingInterceptor_InternalLogsAtErrorLevel is the end-to-end regression
// test for the Internal-at-ERROR change. A handler returning codes.Internal must produce an access-log
// line at ERROR level so severity-routed pipelines surface non-panic Internal
// responses (which would otherwise be indistinguishable from OK at INFO).
func TestLoggingInterceptor_InternalLogsAtErrorLevel(t *testing.T) {
	logger, buf := testLogger()
	ic := LoggingInterceptor(logger)
	info := &grpc.UnaryServerInfo{FullMethod: "/test.Service/Method"}
	handler := func(ctx context.Context, req any) (any, error) {
		return nil, status.Errorf(codes.Internal, "boom")
	}
	if _, err := ic(context.Background(), nil, info, handler); err == nil {
		t.Fatalf("expected err")
	}
	m := readJSONLine(t, buf)
	if m["level"] != "ERROR" {
		t.Errorf("access log level for codes.Internal = %v, want ERROR (#3457)", m["level"])
	}
	if m["status"] != codes.Internal.String() {
		t.Errorf("status = %v, want Internal", m["status"])
	}
}

// TestLoggingInterceptor_ClientErrorStaysInfoLevel pins that a client-fault code
// (NotFound) stays at INFO — only server faults escalate to ERROR.
func TestLoggingInterceptor_ClientErrorStaysInfoLevel(t *testing.T) {
	logger, buf := testLogger()
	ic := LoggingInterceptor(logger)
	info := &grpc.UnaryServerInfo{FullMethod: "/test.Service/Method"}
	handler := func(ctx context.Context, req any) (any, error) {
		return nil, status.Errorf(codes.NotFound, "nope")
	}
	if _, err := ic(context.Background(), nil, info, handler); err == nil {
		t.Fatalf("expected err")
	}
	m := readJSONLine(t, buf)
	if m["level"] != "INFO" {
		t.Errorf("access log level for codes.NotFound = %v, want INFO (only server faults escalate, #3457)", m["level"])
	}
}

// TestLoggingInterceptor_OKLogsAtInfoLevel pins that a successful RPC stays at
// INFO.
func TestLoggingInterceptor_OKLogsAtInfoLevel(t *testing.T) {
	logger, buf := testLogger()
	ic := LoggingInterceptor(logger)
	info := &grpc.UnaryServerInfo{FullMethod: "/test.Service/Method"}
	handler := func(ctx context.Context, req any) (any, error) { return "ok", nil }
	if _, err := ic(context.Background(), nil, info, handler); err != nil {
		t.Fatalf("handler err: %v", err)
	}
	m := readJSONLine(t, buf)
	if m["level"] != "INFO" {
		t.Errorf("access log level for codes.OK = %v, want INFO", m["level"])
	}
}
