package grpcserver

import (
	"context"
	"encoding/hex"
	"slices"
	"strings"
	"sync"
	"testing"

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
// issue #2439 (obs-grpc-01). Before the fix, newRequestIDFallback only wrote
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
// test for issue #2439. Spawns 200 goroutines all calling newRequestIDFallback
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
// test for issue #2452 (sec-grpc-01). Before the fix, DefaultStreamInterceptors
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
// behavioral test for issue #2452. The stream recovery interceptor must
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
// for issue #2791 (stream parity). StreamRequestIDInterceptor must honor a
// valid x-request-id from incoming metadata, mirroring the unary behavior.
//
// Design property: stream interceptors must provide the same request-ID
// propagation as the unary chain (issue #2791).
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
// issue #2791. Before the fix there was no StreamLoggingInterceptor; streaming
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

// TestDefaultStreamInterceptors_HasThreeInterceptors_2791 is the RED-before-GREEN
// regression test for issue #2791. Before the fix, DefaultStreamInterceptors
// returned only [StreamRecoveryInterceptor] (len == 1). After the fix it returns
// [StreamRequestIDInterceptor, StreamLoggingInterceptor, StreamRecoveryInterceptor]
// (len == 3), bringing the stream chain to parity with the unary chain.
func TestDefaultStreamInterceptors_HasThreeInterceptors_2791(t *testing.T) {
	logger, _ := testLogger()
	chain := DefaultStreamInterceptors(logger)
	if len(chain) != 3 {
		t.Fatalf("DefaultStreamInterceptors: got %d interceptors, want 3 (RequestID + Logging + Recovery; issue #2791)", len(chain))
	}
}

// TestDefaultStreamInterceptors_FullChainPropagatesRequestID_2791 verifies
// end-to-end that a streaming RPC under the full DefaultStreamInterceptors chain
// receives a request ID in its context. This tests the chain wiring (RequestID
// outermost → enriches ctx → Logging reads from enriched ctx → Recovery handles panics).
func TestDefaultStreamInterceptors_FullChainPropagatesRequestID_2791(t *testing.T) {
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
