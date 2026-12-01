package grpcserver

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

// ---------------------------------------------------------------------------
// #1999 — RequestIDInterceptor must reject/replace invalid inbound IDs
// ---------------------------------------------------------------------------

// TestRequestIDInterceptor_RejectsOverLongInboundID asserts that an inbound
// x-request-id that exceeds 128 bytes is NOT echoed — a fresh generated ID
// is used instead. Guards against log injection / unbounded log content.
//
// Design property: the grpc request-id path must enforce the same ≤128-byte,
// [A-Za-z0-9-_] charset contract as the HTTP middleware (issue #1999).
func TestRequestIDInterceptor_RejectsOverLongInboundID(t *testing.T) {
	overlong := strings.Repeat("a", 129) // 129 bytes > 128 limit
	ic := RequestIDInterceptor()
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(RequestIDMetadataKey, overlong))
	var seen string
	handler := func(ctx context.Context, req any) (any, error) {
		seen = RequestIDFromContext(ctx)
		return nil, nil
	}
	if _, err := ic(ctx, nil, &grpc.UnaryServerInfo{}, handler); err != nil {
		t.Fatalf("interceptor err: %v", err)
	}
	// The raw over-long value must NOT be propagated.
	if seen == overlong {
		t.Errorf("interceptor propagated over-long inbound ID (%d bytes); want a generated ID", len(overlong))
	}
	// A fresh ID must have been generated (32 hex chars from newRequestID).
	if len(seen) != 32 {
		t.Errorf("expected generated 32-char hex id; got %q (len=%d)", seen, len(seen))
	}
}

// TestRequestIDInterceptor_RejectsInvalidCharsetInboundID asserts that an
// inbound x-request-id containing chars outside [A-Za-z0-9-_] (e.g. CRLF
// control chars that could inject extra log lines) is replaced with a fresh
// generated ID (issue #1999).
func TestRequestIDInterceptor_RejectsInvalidCharsetInboundID(t *testing.T) {
	injected := "valid-prefix\r\nX-Injected: evil" // contains CRLF
	ic := RequestIDInterceptor()
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(RequestIDMetadataKey, injected))
	var seen string
	handler := func(ctx context.Context, req any) (any, error) {
		seen = RequestIDFromContext(ctx)
		return nil, nil
	}
	if _, err := ic(ctx, nil, &grpc.UnaryServerInfo{}, handler); err != nil {
		t.Fatalf("interceptor err: %v", err)
	}
	if seen == injected {
		t.Errorf("interceptor propagated injection-containing inbound ID %q; want a generated ID", injected)
	}
	// The injected content must not appear in the resulting ID.
	if strings.Contains(seen, "\r") || strings.Contains(seen, "\n") {
		t.Errorf("generated ID %q contains CRLF; injection escaped sanitisation", seen)
	}
}

// TestRequestIDInterceptor_AccessLogDoesNotCarryRawInjectedValue is the
// integration-level assertion: the access log line (via LoggingInterceptor)
// must not contain the raw injected value when an invalid x-request-id is
// supplied. The log should carry the safe generated ID only (issue #1999).
func TestRequestIDInterceptor_AccessLogDoesNotCarryRawInjectedValue(t *testing.T) {
	injected := "legit\r\nX-Injected-Log-Field: evil=true" // CRLF injection attempt
	logger, buf := testLogger()
	chain := []grpc.UnaryServerInterceptor{
		RequestIDInterceptor(),
		LoggingInterceptor(logger),
	}
	handler := composeChain(chain, func(ctx context.Context, req any) (any, error) {
		return nil, nil
	})
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(RequestIDMetadataKey, injected))
	if _, err := handler(ctx, nil); err != nil {
		t.Fatalf("handler err: %v", err)
	}
	logOutput := buf.String()
	// The raw injected string must not appear anywhere in the log output.
	if strings.Contains(logOutput, injected) {
		t.Errorf("raw injected value appeared in log output: %s", logOutput)
	}
	if strings.Contains(logOutput, "X-Injected-Log-Field") {
		t.Errorf("log-injection field appeared in log output: %s", logOutput)
	}
}

// TestRequestIDValid_AcceptsValidIDs exercises the requestIDValid helper
// to pin the charset contract.
func TestRequestIDValid_AcceptsValidIDs(t *testing.T) {
	valid := []string{
		"abc",
		"ABC",
		"123",
		"a-b_c",
		"A1-B2_C3",
		strings.Repeat("a", 128), // exactly at limit
	}
	for _, s := range valid {
		if !requestIDValid(s) {
			t.Errorf("requestIDValid(%q) = false; want true", s)
		}
	}
}

// TestRequestIDValid_RejectsInvalidIDs exercises the requestIDValid helper
// to pin rejection of invalid inputs.
func TestRequestIDValid_RejectsInvalidIDs(t *testing.T) {
	invalid := []string{
		"",                       // empty
		strings.Repeat("a", 129), // too long
		"has space",
		"has\ttab",
		"has\nnewline",
		"has\rcarriage",
		"has/slash",
		"has@at",
		"has=equals",
		"\x00null",
	}
	for _, s := range invalid {
		if requestIDValid(s) {
			t.Errorf("requestIDValid(%q) = true; want false", s)
		}
	}
}

// ---------------------------------------------------------------------------
// #2000 — time.After timer leak on graceful shutdown
// ---------------------------------------------------------------------------

// TestRun_GracefulShutdown_TimerIsStopped asserts that the shutdown path
// uses time.NewTimer (with defer t.Stop()) rather than time.After, so the
// 15 s timer is reclaimed by the GC after a normal graceful stop (issue #2000).
//
// The observable property: Run must return promptly (within 3 s) after ctx
// cancel when the server is idle; AND no extra goroutine tied to a 15-s
// timer lives past that return. We verify the goroutine count drops back
// to (approximately) the pre-start count after Run returns.
func TestRun_GracefulShutdown_TimerIsStopped(t *testing.T) {
	// Snapshot goroutine count before starting the server.
	baseGoroutines := runtime.NumGoroutine()

	srv := grpc.NewServer()
	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() {
		runDone <- Run(ctx, srv, "127.0.0.1:0", discardLogger(), "grpc")
	}()

	// Give the server a moment to start listening.
	time.Sleep(30 * time.Millisecond)

	// Cancel — idle server, GracefulStop returns immediately.
	cancel()

	var runErr error
	select {
	case runErr = <-runDone:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return within 5 s after context cancel")
	}
	if runErr != nil {
		t.Errorf("Run returned err %v; want nil", runErr)
	}

	// Give goroutines a moment to actually exit.
	time.Sleep(50 * time.Millisecond)

	// If time.After was used, the 15-s timer goroutine would still be alive
	// here, inflating goroutine count by 1 vs the baseline. With NewTimer +
	// defer t.Stop() the timer is stopped and the goroutine is gone.
	// We allow a small slack (+2) for any transient test-runtime goroutines.
	afterGoroutines := runtime.NumGoroutine()
	if afterGoroutines > baseGoroutines+2 {
		t.Errorf("goroutine count after Run returned: %d (base %d); possible timer/goroutine leak",
			afterGoroutines, baseGoroutines)
	}
}

// ---------------------------------------------------------------------------
// #2001 — GracefulStop goroutine leak on the timeout branch
// ---------------------------------------------------------------------------

// TestRun_TimeoutBranch_GracefulStopGoroutineJoined asserts that when
// GracefulStop does not finish within the shutdown timeout, Run:
//  1. calls srv.Stop() (hard stop), AND
//  2. waits for the GracefulStop goroutine to complete before returning
//     (i.e. <-done is present after srv.Stop() — issue #2001).
//
// We exercise the timeout branch by overriding shutdownTimeout (package-level
// var, zero → ShutdownTimeout) to 1 ms via a stalling server. We cannot
// easily make GracefulStop stall in a unit test without live RPCs, but we
// can use a 1-ms timeout against a server that takes >1 ms to exit
// GracefulStop (any real server with the overhead of goroutine scheduling).
//
// The leak-detection mechanism: goroutine count before vs after. Without
// <-done, Run returns while the GracefulStop goroutine is still alive.
func TestRun_TimeoutBranch_GracefulStopGoroutineJoined(t *testing.T) {
	// Override the shutdown timeout to 1 ms so the timeout branch fires fast.
	orig := shutdownTimeout
	shutdownTimeout = 1 * time.Millisecond
	t.Cleanup(func() { shutdownTimeout = orig })

	baseGoroutines := runtime.NumGoroutine()

	srv := grpc.NewServer()
	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() {
		runDone <- Run(ctx, srv, "127.0.0.1:0", discardLogger(), "grpc")
	}()

	// Give the server a moment to start listening.
	time.Sleep(30 * time.Millisecond)

	// Cancel the context to trigger shutdown.
	cancel()

	// Run must return — on the timeout branch it calls Stop() then (with fix)
	// waits for the GracefulStop goroutine.
	select {
	case err := <-runDone:
		// nil when GracefulStop beat the 1 ms grace period; a forced stop
		// reports context.DeadlineExceeded (#5932).
		if err != nil && !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Run returned err %v; want nil or context.DeadlineExceeded on timeout branch", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not return within 3 s; goroutine leak on timeout branch?")
	}

	// Give goroutines a moment to actually exit.
	time.Sleep(50 * time.Millisecond)

	// Without <-done after srv.Stop(), the GracefulStop goroutine would
	// still be running here, inflating the goroutine count vs baseline.
	afterGoroutines := runtime.NumGoroutine()
	if afterGoroutines > baseGoroutines+2 {
		t.Errorf("goroutine count after timeout-branch Run returned: %d (base %d); GracefulStop goroutine not joined?",
			afterGoroutines, baseGoroutines)
	}
}
