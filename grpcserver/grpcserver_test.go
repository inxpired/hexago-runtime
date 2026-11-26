package grpcserver

import (
	"context"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
)

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// readPortFile polls the path until it contains a non-empty integer or
// the deadline expires. Mirrors the wait-port-file helper in CI so the
// test reproduces the same coordination protocol that production callers
// (CI scripts, dev tooling) use.
func readPortFile(t *testing.T, path string, deadline time.Duration) int {
	t.Helper()
	until := time.Now().Add(deadline)
	for time.Now().Before(until) {
		b, err := os.ReadFile(path) // #nosec G304 -- test-controlled path under t.TempDir().
		if err == nil && len(b) > 0 {
			if p, perr := strconv.Atoi(strings.TrimSpace(string(b))); perr == nil && p > 0 {
				return p
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("port file %s not populated within %v", path, deadline)
	return 0
}

// TestRun_WritesPortFile_Uppercase asserts the canonical
// HEXAGO_PORT_FILE_<UPPER_LABEL> contract: the actually-bound kernel
// port appears in the file shortly after Run starts. Mirrors the server
// package's port-file regression: grpcserver once had no port-file
// implementation at all.
func TestRun_WritesPortFile_Uppercase(t *testing.T) {
	dir := t.TempDir()
	pf := filepath.Join(dir, "grpc.port")
	t.Setenv("HEXAGO_PORT_FILE_GRPC", pf)

	srv := grpc.NewServer()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, srv, "127.0.0.1:0", discardLogger(), "grpc")
	}()

	port := readPortFile(t, pf, 2*time.Second)
	// Confirm the listener is genuinely on that port (defends against
	// stale-file false-pass scenarios).
	conn, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), 500*time.Millisecond)
	if err != nil {
		t.Fatalf("dial port %d from port-file: %v", port, err)
	}
	_ = conn.Close()

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Run returned %v, want nil", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not return after ctx cancel")
	}
}

// TestRun_PreCancelledCtx_StopBeforeServeIsNil pins the ctx-cancel
// contract under the stop-wins-the-startup-race ordering: with a
// pre-cancelled ctx, GracefulStop can complete BEFORE the srv.Serve
// goroutine is ever scheduled, making Serve return grpc.ErrServerStopped
// immediately. A stopped server is exactly the outcome the cancelled ctx
// requested, so Run must map it to nil — pre-fix this surfaced as an
// intermittent "Run returned grpc: the server has been stopped, want nil"
// red on loaded CI runners (first pinned on PR #3546). The loop drives
// both race orderings; every iteration must yield nil.
func TestRun_PreCancelledCtx_StopBeforeServeIsNil(t *testing.T) {
	for i := range 50 {
		srv := grpc.NewServer()
		ctx, cancel := context.WithCancel(context.Background())
		cancel() // cancelled BEFORE Run: shutdown races Serve's startup
		if err := Run(ctx, srv, "127.0.0.1:0", discardLogger(), "grpc"); err != nil {
			t.Fatalf("iteration %d: Run with pre-cancelled ctx returned %v, want nil (a stopped server is the requested outcome)", i, err)
		}
	}
}

// TestRun_WritesPortFile_LowercaseFallback asserts the lowercase
// fallback works — env-var lookups are case-sensitive on Linux, so
// without the fallback HEXAGO_PORT_FILE_grpc would silently no-op.
func TestRun_WritesPortFile_LowercaseFallback(t *testing.T) {
	dir := t.TempDir()
	pf := filepath.Join(dir, "grpc.port")
	// Note: lowercase suffix; uppercase variant intentionally NOT set.
	t.Setenv("HEXAGO_PORT_FILE_grpc", pf)

	srv := grpc.NewServer()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, srv, "127.0.0.1:0", discardLogger(), "grpc")
	}()

	_ = readPortFile(t, pf, 2*time.Second)

	cancel()
	<-done
}

// TestRun_NoPortFileWhenEnvUnset asserts that no file is written when
// neither env-var form is set — confirms the env-var-driven contract,
// not a bug-prone always-on side effect.
func TestRun_NoPortFileWhenEnvUnset(t *testing.T) {
	dir := t.TempDir()
	pf := filepath.Join(dir, "grpc.port")
	// Explicitly clear both forms so an inherited env doesn't leak in.
	t.Setenv("HEXAGO_PORT_FILE_GRPC", "")
	t.Setenv("HEXAGO_PORT_FILE_grpc", "")

	srv := grpc.NewServer()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, srv, "127.0.0.1:0", discardLogger(), "grpc")
	}()

	// Give the listener a fair chance to start; port file should NOT
	// appear because the env var is empty.
	time.Sleep(200 * time.Millisecond)
	if _, err := os.Stat(pf); !os.IsNotExist(err) {
		t.Fatalf("port file %s should NOT exist when env unset, stat err: %v", pf, err)
	}
	cancel()
	<-done
}

// TestRun_ForcedStop_ReturnsAfterGracefulStopTimeout_2277 is the failing-first
// regression test for issue #2277. When graceful-stop times out (timer fires
// before GracefulStop completes), Run must call Stop() and return. Before the
// fix, the GracefulStop goroutine used a naked `close(done)` — if GracefulStop
// panicked or blocked after Stop() was issued concurrently, <-done could
// deadlock forever. The fix uses `defer close(done)` to guarantee done is
// always closed.
//
// This test exercises the forced-stop code path by configuring a very short
// shutdownTimeout so the timer fires before GracefulStop finishes, and asserts
// that Run returns within a reasonable deadline (verifying no deadlock).
func TestRun_ForcedStop_ReturnsAfterGracefulStopTimeout_2277(t *testing.T) {
	// Set a very short shutdown timeout to force the timer path.
	// Restore the original value when done (package-level var).
	old := shutdownTimeout
	shutdownTimeout = 5 * time.Millisecond
	defer func() { shutdownTimeout = old }()

	srv := grpc.NewServer()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, srv, "127.0.0.1:0", discardLogger(), "grpc")
	}()

	// Give the server a moment to start, then cancel.
	time.Sleep(50 * time.Millisecond)
	cancel()

	// Run must complete within a generous deadline — not deadlock.
	select {
	case err := <-done:
		// nil or an error are both acceptable; the key property is that
		// Run returned at all (no deadlock on the forced-stop path).
		_ = err
	case <-time.After(3 * time.Second):
		t.Fatal("Run deadlocked on forced-stop path (#2277): did not return within 3s")
	}
}

// TestRun_ReturnsListenError asserts that bind failure surfaces as
// Run's return value (not as an async error after a bogus "listening"
// log line). Mirrors server_test.go's same-named test.
func TestRun_ReturnsListenError(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer l.Close() // #nosec G307 -- test cleanup, return error not actionable.

	srv := grpc.NewServer()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err = Run(ctx, srv, l.Addr().String(), discardLogger(), "grpc")
	if err == nil {
		t.Fatal("expected bind error, got nil")
	}
}

// TestRunBarrier_OnBindSuccess pins the #3991 barrier contract on the happy
// path: RunBarrier must invoke onBind exactly once with a nil error on a
// successful bind, before it starts serving — mirroring
// server.RunHTTPBarrier so the generated main.go can coordinate a mixed
// REST+gRPC readiness barrier.
func TestRunBarrier_OnBindSuccess(t *testing.T) {
	srv := grpc.NewServer()

	bindResult := make(chan error, 4)
	onBind := func(err error) { bindResult <- err }

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- RunBarrier(ctx, srv, "127.0.0.1:0", discardLogger(), "grpc", onBind)
	}()

	select {
	case err := <-bindResult:
		if err != nil {
			t.Fatalf("onBind got %v on a successful bind, want nil", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("onBind never fired on a successful bind")
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("RunBarrier returned %v after ctx cancel, want nil", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("RunBarrier did not return after ctx cancel")
	}
	if len(bindResult) != 0 {
		t.Errorf("onBind fired more than once on a successful bind (extra=%d)", len(bindResult))
	}
}

// TestRunBarrier_OnBindFailure pins the #3991 barrier contract on the failure
// path: when net.Listen fails, RunBarrier must invoke onBind exactly once
// with the bind error and return that same error without serving.
func TestRunBarrier_OnBindFailure(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer l.Close() // #nosec G307 -- test cleanup, return error not actionable.

	srv := grpc.NewServer()
	bindResult := make(chan error, 4)
	onBind := func(err error) { bindResult <- err }

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	runErr := RunBarrier(ctx, srv, l.Addr().String(), discardLogger(), "grpc", onBind)
	if runErr == nil {
		t.Fatal("RunBarrier returned nil on a failed bind, want the bind error")
	}
	if len(bindResult) != 1 {
		t.Fatalf("onBind fired %d times on a failed bind, want exactly 1", len(bindResult))
	}
	if got := <-bindResult; got == nil {
		t.Fatal("onBind got nil on a failed bind, want the bind error")
		return
	}
}
