package server

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Regression test: after Shutdown returned a deadline error,
// RunHTTP left the hung handler running (no srv.Close()), so it outlived
// SIGTERM and ran underneath the caller's deferred resource teardown.
func TestRunHTTP_ForcesCloseAfterShutdownDeadline(t *testing.T) {
	entered := make(chan struct{})
	observed := make(chan error, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("/hang", func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		select {
		case <-r.Context().Done():
			observed <- r.Context().Err()
		case <-time.After(10 * time.Second):
			observed <- errors.New("handler outlived RunHTTP: connection was never force-closed")
		}
	})
	srv := New("127.0.0.1:0", mux)
	l := bindListener(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- runHTTPOnListenerTimeout(ctx, l, srv, newTestLogger(), "test", 100*time.Millisecond)
	}()

	go func() {
		resp, err := http.Get("http://" + l.Addr().String() + "/hang")
		if err == nil {
			_ = resp.Body.Close()
		}
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("handler never entered")
	}

	cancel() // simulate SIGTERM; Shutdown cannot drain the hung handler
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("RunHTTP err = %v, want the shutdown deadline error", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("RunHTTP did not return after the shutdown deadline")
	}

	select {
	case err := <-observed:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("handler outcome = %v, want its request context cancelled by srv.Close()", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("hung handler still running after RunHTTP returned: srv.Close() was not called")
	}
}

func newTestLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// bindListener opens a TCP listener on 127.0.0.1:0 and returns it.
// The caller is responsible for closing the listener. Prefer passing the
// listener directly to runHTTPOnListener to avoid the TOCTOU window that
// arises from closing it and then re-binding the same address.
func bindListener(t *testing.T) net.Listener {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	return l
}

func TestNew_SetsReadHeaderTimeout(t *testing.T) {
	srv := New(":0", http.NewServeMux())
	if srv.ReadHeaderTimeout != 10*time.Second {
		t.Errorf("ReadHeaderTimeout = %v, want 10s", srv.ReadHeaderTimeout)
	}
	if srv.Addr != ":0" {
		t.Errorf("Addr = %q", srv.Addr)
	}
}

// TestNew_SetsIdleTimeout pins the slow-loris keep-alive defence: idle
// keep-alive connections are bounded at 120s, while ReadTimeout/WriteTimeout
// stay zero so streaming (SSE/chunked) and large uploads aren't killed
// mid-request. RED before the IdleTimeout default landed (was zero).
func TestNew_SetsIdleTimeout(t *testing.T) {
	srv := New(":0", http.NewServeMux())
	if srv.IdleTimeout != 120*time.Second {
		t.Errorf("IdleTimeout = %v, want 120s", srv.IdleTimeout)
	}
	if srv.IdleTimeout != IdleTimeout {
		t.Errorf("IdleTimeout = %v, want exported const %v", srv.IdleTimeout, IdleTimeout)
	}
	// ReadTimeout/WriteTimeout MUST stay zero — a non-zero value here would
	// kill long-lived SSE streams and large uploads mid-flight.
	if srv.ReadTimeout != 0 {
		t.Errorf("ReadTimeout = %v, want 0 (streaming-safe)", srv.ReadTimeout)
	}
	if srv.WriteTimeout != 0 {
		t.Errorf("WriteTimeout = %v, want 0 (streaming-safe)", srv.WriteTimeout)
	}
}

// TestNew_EquivalentToNewWithConfigZero asserts that New and
// NewWithConfig(addr, h, ServerConfig{}) produce byte-equivalent servers —
// the zero-value ServerConfig must be a no-op. RED before NewWithConfig
// existed (no symbol to call).
func TestNew_EquivalentToNewWithConfigZero(t *testing.T) {
	mux := http.NewServeMux()
	plain := New(":0", mux)
	withCfg := NewWithConfig(":0", mux, ServerConfig{})

	if plain.ReadHeaderTimeout != withCfg.ReadHeaderTimeout {
		t.Errorf("ReadHeaderTimeout mismatch: New=%v NewWithConfig=%v",
			plain.ReadHeaderTimeout, withCfg.ReadHeaderTimeout)
	}
	if plain.IdleTimeout != withCfg.IdleTimeout {
		t.Errorf("IdleTimeout mismatch: New=%v NewWithConfig=%v",
			plain.IdleTimeout, withCfg.IdleTimeout)
	}
	if plain.ReadTimeout != withCfg.ReadTimeout {
		t.Errorf("ReadTimeout mismatch: New=%v NewWithConfig=%v",
			plain.ReadTimeout, withCfg.ReadTimeout)
	}
	if plain.WriteTimeout != withCfg.WriteTimeout {
		t.Errorf("WriteTimeout mismatch: New=%v NewWithConfig=%v",
			plain.WriteTimeout, withCfg.WriteTimeout)
	}
	if plain.Addr != withCfg.Addr {
		t.Errorf("Addr mismatch: New=%q NewWithConfig=%q",
			plain.Addr, withCfg.Addr)
	}
}

// TestNewWithConfig_AppliesReadWriteTimeouts asserts that non-zero
// ReadTimeout and WriteTimeout in ServerConfig are applied to the server.
// These are intentionally NOT set by New (streaming-incompatible).
// RED before NewWithConfig existed.
func TestNewWithConfig_AppliesReadWriteTimeouts(t *testing.T) {
	cfg := ServerConfig{
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 45 * time.Second,
	}
	srv := NewWithConfig(":0", http.NewServeMux(), cfg)

	if srv.ReadTimeout != 30*time.Second {
		t.Errorf("ReadTimeout = %v, want 30s", srv.ReadTimeout)
	}
	if srv.WriteTimeout != 45*time.Second {
		t.Errorf("WriteTimeout = %v, want 45s", srv.WriteTimeout)
	}
	// Defaults unchanged by non-zero Read/WriteTimeout.
	if srv.ReadHeaderTimeout != 10*time.Second {
		t.Errorf("ReadHeaderTimeout = %v, want default 10s", srv.ReadHeaderTimeout)
	}
	if srv.IdleTimeout != IdleTimeout {
		t.Errorf("IdleTimeout = %v, want default %v", srv.IdleTimeout, IdleTimeout)
	}
}

// TestNewWithConfig_ZeroValueKeepsDefaults asserts that a zero ServerConfig
// leaves ReadHeaderTimeout=10s and IdleTimeout=120s, while Read/WriteTimeout
// stay zero (unbounded, streaming-safe). RED before NewWithConfig existed.
func TestNewWithConfig_ZeroValueKeepsDefaults(t *testing.T) {
	srv := NewWithConfig(":0", http.NewServeMux(), ServerConfig{})

	if srv.ReadHeaderTimeout != 10*time.Second {
		t.Errorf("ReadHeaderTimeout = %v, want 10s", srv.ReadHeaderTimeout)
	}
	if srv.IdleTimeout != IdleTimeout {
		t.Errorf("IdleTimeout = %v, want %v", srv.IdleTimeout, IdleTimeout)
	}
	if srv.ReadTimeout != 0 {
		t.Errorf("ReadTimeout = %v, want 0 (streaming-safe zero default)", srv.ReadTimeout)
	}
	if srv.WriteTimeout != 0 {
		t.Errorf("WriteTimeout = %v, want 0 (streaming-safe zero default)", srv.WriteTimeout)
	}
}

// TestNewWithConfig_OverridesReadHeaderAndIdleTimeout asserts that non-zero
// ReadHeaderTimeout and IdleTimeout in ServerConfig override the package
// defaults. RED before NewWithConfig existed.
func TestNewWithConfig_OverridesReadHeaderAndIdleTimeout(t *testing.T) {
	cfg := ServerConfig{
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	srv := NewWithConfig(":0", http.NewServeMux(), cfg)

	if srv.ReadHeaderTimeout != 5*time.Second {
		t.Errorf("ReadHeaderTimeout = %v, want 5s", srv.ReadHeaderTimeout)
	}
	if srv.IdleTimeout != 60*time.Second {
		t.Errorf("IdleTimeout = %v, want 60s", srv.IdleTimeout)
	}
	// Read/WriteTimeout still zero — not touched by this config.
	if srv.ReadTimeout != 0 {
		t.Errorf("ReadTimeout = %v, want 0", srv.ReadTimeout)
	}
	if srv.WriteTimeout != 0 {
		t.Errorf("WriteTimeout = %v, want 0", srv.WriteTimeout)
	}
}

// TestRunHTTP_ShutsDownOnContextCancel uses bindListener+runHTTPOnListener
// to eliminate the TOCTOU window: the listener is held open until RunHTTP
// takes ownership, so there is no free-then-rebind race.
//
// Regression: freeAddr closed the listener and re-bound in
// RunHTTP; under parallel CI the OS could hand the address to another
// process in the window between Close and Listen, causing spurious
// bind-error failures.
func TestRunHTTP_ShutsDownOnContextCancel(t *testing.T) {
	l := bindListener(t)
	addr := l.Addr().String()
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	srv := New(addr, mux)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- runHTTPOnListener(ctx, l, srv, newTestLogger(), "test")
	}()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if resp, err := http.Get("http://" + addr + "/"); err == nil {
			_ = resp.Body.Close()
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("RunHTTP returned %v, want nil", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("RunHTTP did not return after ctx cancel")
	}
}

func TestRunHTTP_ReturnsListenError(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer l.Close() // #nosec G307 -- test cleanup; return error not actionable.

	srv := New(l.Addr().String(), http.NewServeMux())

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err = RunHTTP(ctx, srv, newTestLogger(), "test")
	if err == nil {
		t.Fatal("expected bind error, got nil")
	}
}

// readPortFileWait polls the path until it contains a non-empty integer
// or the deadline expires. Mirrors the wait-port-file helper in CI.
func readPortFileWait(t *testing.T, path string, deadline time.Duration) int {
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

// TestRunHTTP_PortFile_Uppercase asserts the canonical
// HEXAGO_PORT_FILE_<UPPER_LABEL> contract: the actually-bound port is
// written to the file shortly after RunHTTP starts.
func TestRunHTTP_PortFile_Uppercase(t *testing.T) {
	dir := t.TempDir()
	pf := filepath.Join(dir, "rest.port")
	t.Setenv("HEXAGO_PORT_FILE_REST", pf)

	srv := New("127.0.0.1:0", http.NewServeMux())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- RunHTTP(ctx, srv, newTestLogger(), "rest")
	}()

	port := readPortFileWait(t, pf, 2*time.Second)
	conn, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), 500*time.Millisecond)
	if err != nil {
		t.Fatalf("dial port %d from port-file: %v", port, err)
	}
	_ = conn.Close()
	cancel()
	<-done
}

// TestRunHTTP_PortFile_LowercaseFallback asserts the lowercase fallback
// works (env-var lookups are case-sensitive on Linux,
// so HEXAGO_PORT_FILE_rest used to silently no-op).
func TestRunHTTP_PortFile_LowercaseFallback(t *testing.T) {
	dir := t.TempDir()
	pf := filepath.Join(dir, "rest.port")
	// Set ONLY the lowercase form; the uppercase canonical form must
	// remain unset so we exercise the fallback path.
	t.Setenv("HEXAGO_PORT_FILE_rest", pf)
	t.Setenv("HEXAGO_PORT_FILE_REST", "")

	srv := New("127.0.0.1:0", http.NewServeMux())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- RunHTTP(ctx, srv, newTestLogger(), "rest")
	}()
	_ = readPortFileWait(t, pf, 2*time.Second)
	cancel()
	<-done
}

// TestRunHTTP_PortFile_AtomicRename asserts that a concurrent reader
// tailing the port file in a tight loop never observes a torn read.
// Each successful read must be either non-existent OR a fully-formed
// integer that parses cleanly. The temp-file + rename pattern in
// writePortFile guarantees this — without it, a reader catching the
// write between the open(O_TRUNC) and the write(2) would see an empty
// or partial file.
//
// We exercise the property by spawning a reader goroutine that polls
// at sub-millisecond cadence while the server boot races to write the
// file, then asserting every observation is well-formed.
func TestRunHTTP_PortFile_AtomicRename(t *testing.T) {
	dir := t.TempDir()
	pf := filepath.Join(dir, "rest.port")
	t.Setenv("HEXAGO_PORT_FILE_REST", pf)

	stop := make(chan struct{})
	var torn atomic.Int32
	var observed atomic.Int32
	go func() {
		for {
			select {
			case <-stop:
				return
			default:
			}
			b, err := os.ReadFile(pf) // #nosec G304 -- test-controlled path under t.TempDir().
			if err != nil {
				// Non-existent before write — that's fine.
				continue
			}
			observed.Add(1)
			s := strings.TrimSpace(string(b))
			if s == "" {
				torn.Add(1)
				continue
			}
			if _, perr := strconv.Atoi(s); perr != nil {
				torn.Add(1)
			}
		}
	}()

	srv := New("127.0.0.1:0", http.NewServeMux())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- RunHTTP(ctx, srv, newTestLogger(), "rest")
	}()
	_ = readPortFileWait(t, pf, 2*time.Second)

	// Hold the reader running for a short window after the file
	// appears to give it a chance to catch repeated writes (e.g. if
	// a future change accidentally re-writes on each request).
	time.Sleep(50 * time.Millisecond)
	close(stop)
	cancel()
	<-done

	if torn.Load() > 0 {
		t.Fatalf("observed %d torn reads of port file (out of %d total reads)", torn.Load(), observed.Load())
	}
}

// TestRunHTTP_PortFile_BareLabelNoOp asserts that a bare
// HEXAGO_PORT_FILE (no label suffix) is a no-op — labels disambiguate
// transports in mixed REST + htmx + grpc deployments and accepting a
// bare form would invite ambiguity. Documented in the writePortFile
// godoc.
func TestRunHTTP_PortFile_BareLabelNoOp(t *testing.T) {
	dir := t.TempDir()
	pf := filepath.Join(dir, "bare.port")
	t.Setenv("HEXAGO_PORT_FILE", pf)
	t.Setenv("HEXAGO_PORT_FILE_REST", "")
	t.Setenv("HEXAGO_PORT_FILE_rest", "")

	srv := New("127.0.0.1:0", http.NewServeMux())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- RunHTTP(ctx, srv, newTestLogger(), "rest")
	}()
	time.Sleep(200 * time.Millisecond)
	if _, err := os.Stat(pf); !os.IsNotExist(err) {
		t.Fatalf("bare HEXAGO_PORT_FILE should NOT produce a file; stat err: %v", err)
	}
	cancel()
	<-done
}

// --- Regression tests ---

// signalingListener wraps a net.Listener and closes accepted exactly once,
// synchronously with (immediately before) returning a non-nil error from
// Accept — letting a test observe "the wrapped Accept call has already
// produced its error" deterministically, instead of guessing via a fixed
// time.Sleep. See TestRunHTTP_ServeErrorSurfacedOnCtxCancel for why this
// closes the -covermode=atomic timing race in that test.
type signalingListener struct {
	net.Listener
	once     sync.Once
	accepted chan struct{}
}

func (s *signalingListener) Accept() (net.Conn, error) {
	conn, err := s.Listener.Accept()
	if err != nil {
		s.once.Do(func() { close(s.accepted) })
	}
	return conn, err
}

// TestRunHTTP_ServeErrorSurfacedOnCtxCancel is the regression test for a masked Serve error.
//
// When ctx is cancelled at the same time as srv.Serve returns a genuine
// (non-ErrServerClosed) error, the ctx-cancel path used to win the select
// and the Serve error was silently discarded — leaving the process with a
// nil return despite a real failure.
//
// After the fix, RunHTTP drains errCh after Shutdown completes and returns
// the Serve error when one is present, so a genuine failure is never masked
// by the cancellation path.
func TestRunHTTP_ServeErrorSurfacedOnCtxCancel(t *testing.T) {
	// a genuine Serve error must be surfaced even when ctx is cancelled
	// at the same instant. The fix makes runHTTPOnListener's goroutine ALWAYS
	// send exactly one value after Serve returns and the ctx-cancel path do a
	// BLOCKING join — so the real-error outcome is the same regardless of which
	// select branch wins the race (no non-blocking drop).
	//
	// A second, subtler race sits underneath net/http itself: Server.Serve's
	// Accept-error branch returns ErrServerClosed instead of the real error
	// whenever Server.shuttingDown() is already true at the instant it checks
	// — and Server.Shutdown sets that flag as its very first statement, before
	// this test's ctx-cancel path even calls Shutdown. Closing the listener
	// and cancelling ctx back-to-back (the previous time.Sleep-then-both
	// approach) raced "the netpoller waking Serve's blocked Accept" against
	// "this goroutine's ctx.Done() firing and calling Shutdown" — a genuine
	// coin flip whose bias shifted under -covermode=atomic instrumentation
	// (a CI flake). We close that race deterministically: wait for
	// signalingListener to confirm Serve's Accept call has ALREADY returned
	// its error (so Serve's shuttingDown() check is the very next instruction
	// in that goroutine, no scheduling hop required) before calling cancel,
	// which itself needs two goroutine wakeups (this goroutine, then
	// runHTTPOnListener's select) before Shutdown can ever run. That ordering
	// guarantees Serve observes shuttingDown()==false and returns the genuine
	// error every time, while still exercising the ctx-cancel-races-Serve-error
	// path (Serve already errored; runHTTPOnListener still cancels/shuts down
	// around it) that the fix regressed on. We assert the real error surfaces
	// AND the serve goroutine is joined (no leak).
	baseGoroutines := runtime.NumGoroutine()

	l := bindListener(t)
	sl := &signalingListener{Listener: l, accepted: make(chan struct{})}
	srv := New(l.Addr().String(), http.NewServeMux())

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- runHTTPOnListener(ctx, sl, srv, newTestLogger(), "test")
	}()

	// Close the listener to force a genuine (non-ErrServerClosed) Accept
	// error, then wait for confirmation that it has already happened before
	// cancelling ctx (see the deterministic-ordering rationale above).
	_ = l.Close()
	select {
	case <-sl.accepted:
	case <-time.After(3 * time.Second):
		t.Fatal("Accept on the closed listener never returned an error within 3s")
	}
	cancel()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("RunHTTP returned nil; want the genuine Serve error (listener closed externally)")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("RunHTTP did not return within 3s after listener close + ctx cancel")
	}
	// The serve goroutine must have been joined (errCh received), not leaked.
	time.Sleep(20 * time.Millisecond)
	if leaked := runtime.NumGoroutine() - baseGoroutines; leaked > 2 {
		t.Errorf("serve goroutine appears leaked: %d goroutines above baseline (want <=2)", leaked)
	}
}

// TestRunHTTP_CleanShutdownReturnsNil pins that the "always send a value"
// change did NOT introduce a spurious error on the normal graceful path: a
// plain ctx-cancel (no external listener close) makes Serve return
// ErrServerClosed → normalized to nil → the blocking join yields nil → RunHTTP
// returns the (nil) shutdown outcome, not a phantom error.
func TestRunHTTP_CleanShutdownReturnsNil(t *testing.T) {
	l := bindListener(t)
	srv := New(l.Addr().String(), http.NewServeMux())

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- runHTTPOnListener(ctx, l, srv, newTestLogger(), "test")
	}()
	time.Sleep(20 * time.Millisecond)
	cancel() // graceful shutdown only — no external close

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("clean graceful shutdown returned %v; want nil", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("RunHTTP did not return within 3s after ctx cancel")
	}
}

// TestNewWithConfig_NegativeTimeoutsClamped is the regression test for negative durations passed as timeouts.
//
// Negative durations passed as ReadHeaderTimeout or IdleTimeout previously
// satisfied the `!= 0` guard and were applied verbatim, silently disabling
// the Slowloris / idle-connection protections (a negative net/http timeout
// means "no timeout" in practice).
//
// After the fix, NewWithConfig clamps negatives back to the safe package
// defaults (ReadHeaderTimeout=10s, IdleTimeout=120s).
func TestNewWithConfig_NegativeTimeoutsClamped(t *testing.T) {
	srv := NewWithConfig(":0", http.NewServeMux(), ServerConfig{
		ReadHeaderTimeout: -1 * time.Second,
		IdleTimeout:       -5 * time.Second,
	})

	if srv.ReadHeaderTimeout <= 0 {
		t.Errorf("ReadHeaderTimeout = %v after negative cfg; want positive safe default (10s)", srv.ReadHeaderTimeout)
	}
	if srv.IdleTimeout <= 0 {
		t.Errorf("IdleTimeout = %v after negative cfg; want positive safe default (120s)", srv.IdleTimeout)
	}
	// Specifically: clamped to the package defaults, not some other value.
	if srv.ReadHeaderTimeout != 10*time.Second {
		t.Errorf("ReadHeaderTimeout = %v; want 10s (package default)", srv.ReadHeaderTimeout)
	}
	if srv.IdleTimeout != IdleTimeout {
		t.Errorf("IdleTimeout = %v; want %v (package default)", srv.IdleTimeout, IdleTimeout)
	}
}

// TestBindListener_NoTOCTOU is the regression test for a TOCTOU race on the bound address.
//
// The old freeAddr helper closed the listener and returned the address
// string; RunHTTP then called net.Listen again on the same address.
// Between the Close and the second Listen the OS could hand the ephemeral
// port to another process, causing spurious "address already in use" errors
// under parallel CI.
//
// The fix replaces freeAddr with bindListener: the listener stays open and
// is passed directly to runHTTPOnListener. This test asserts the contract —
// the listener returned by bindListener is open (Accept-able) and can be
// passed straight to runHTTPOnListener without an intervening Close.
func TestBindListener_NoTOCTOU(t *testing.T) {
	l := bindListener(t)
	addr := l.Addr().String()

	// Confirm the listener is still open by dialing it.
	// (If bindListener had closed it this dial would fail.)
	conn, err := net.DialTimeout("tcp", addr, 500*time.Millisecond)
	if err != nil {
		t.Fatalf("listener from bindListener not open: %v", err)
	}
	_ = conn.Close()

	// Now hand the open listener to runHTTPOnListener — no re-bind, no TOCTOU.
	srv := New(addr, http.NewServeMux())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- runHTTPOnListener(ctx, l, srv, newTestLogger(), "test")
	}()

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("runHTTPOnListener returned %v, want nil", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("runHTTPOnListener did not return after ctx cancel")
	}
}

// TestRunHTTPBarrier_OnBindSuccess pins the barrier contract on the
// happy path: RunHTTPBarrier must invoke onBind exactly once with a nil error
// on a successful bind, BEFORE it starts serving, so a caller coordinating
// several transports can wait for every bind result before flipping /readyz.
func TestRunHTTPBarrier_OnBindSuccess(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	srv := New("127.0.0.1:0", mux)

	var calls atomic.Int32
	bindResult := make(chan error, 4)
	onBind := func(err error) {
		calls.Add(1)
		bindResult <- err
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- RunHTTPBarrier(ctx, srv, newTestLogger(), "test", onBind)
	}()

	// onBind must fire (nil, on success) — and it fires before the serve loop.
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
			t.Errorf("RunHTTPBarrier returned %v after ctx cancel, want nil", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("RunHTTPBarrier did not return after ctx cancel")
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("onBind fired %d times on a successful bind, want exactly 1", n)
	}
}

// TestRunHTTPBarrier_OnBindFailure pins the barrier contract on the
// failure path: when net.Listen fails (port already bound), RunHTTPBarrier
// must invoke onBind exactly once with the bind error and return that same
// error WITHOUT starting the serve loop — the failure the readiness barrier
// exists to observe.
func TestRunHTTPBarrier_OnBindFailure(t *testing.T) {
	// Pre-bind a port so RunHTTPBarrier's net.Listen fails on the same addr.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer l.Close() // #nosec G307 -- test cleanup; return error not actionable.
	srv := New(l.Addr().String(), http.NewServeMux())

	bindResult := make(chan error, 4)
	onBind := func(err error) { bindResult <- err }

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	// On a bind failure the whole call is synchronous (no serve goroutine).
	runErr := RunHTTPBarrier(ctx, srv, newTestLogger(), "test", onBind)
	if runErr == nil {
		t.Fatal("RunHTTPBarrier returned nil on a failed bind, want the bind error")
	}
	if len(bindResult) != 1 {
		t.Fatalf("onBind fired %d times on a failed bind, want exactly 1", len(bindResult))
	}
	if got := <-bindResult; got == nil {
		t.Fatal("onBind got nil on a failed bind, want the bind error")
		return
	}
}

// TestRunHTTP_NilOnBindStillServes confirms RunHTTP (which delegates to
// RunHTTPBarrier with a nil onBind) is unchanged — a nil hook must not panic
// and serving must work exactly as before the barrier was added.
func TestRunHTTP_NilOnBindStillServes(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	srv := New("127.0.0.1:0", mux)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- RunHTTP(ctx, srv, newTestLogger(), "test")
	}()

	// Give the serve loop a moment to come up, then cancel for a clean stop.
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("RunHTTP returned %v after ctx cancel, want nil", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("RunHTTP did not return after ctx cancel")
	}
}
