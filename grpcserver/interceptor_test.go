package grpcserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// withInMemoryTracing installs an in-memory span recorder as the global tracer
// provider for the duration of the test, restoring the prior provider on cleanup.
func withInMemoryTracing(t *testing.T) {
	t.Helper()
	recorder := tracetest.NewSpanRecorder()
	// AlwaysSample overrides OTEL_TRACES_SAMPLER, which the SDK would
	// otherwise apply: these tests need recording spans (#5925).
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
// defense-in-depth for hand-wired streaming RPCs (issue #2452, sec-grpc-01).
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
// on panic (#1682).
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
// with distributed traces (#1682).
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
// for issue #2754. Before the fix, LoggingInterceptor(nil) panicked at the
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
// for issue #2754. Before the fix, RecoveryInterceptor(nil) panicked inside its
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

// --- Regression tests for #3456: panic ERROR log carries trace correlation ---

// TestRecoveryInterceptor_PanicLogIncludesTraceCorrelation is the regression
// test for issue #3456. Before the fix, RecoveryInterceptor's ERROR panic log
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
// counterpart of the #3456 fix: the stream panic ERROR line must carry the same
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

// --- Regression tests for #3457: access-log level branches on server-fault code ---

// TestLevelForCode_ServerFaultCodesAreError pins the code→level mapping: the
// gRPC equivalents of HTTP 5xx surface at ERROR; OK and client-fault codes stay
// at INFO. This is the unit-level design property behind #3457.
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
// test for #3457. A handler returning codes.Internal must produce an access-log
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
