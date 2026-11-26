// Package server provides an http.Server builder and a lifecycle helper
// that ties ListenAndServe to a context for graceful shutdown.
package server

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"time"
)

// ShutdownTimeout is the maximum time RunHTTP waits for in-flight
// requests to finish before forcing srv.Shutdown to return.
const ShutdownTimeout = 15 * time.Second

// IdleTimeout bounds how long a keep-alive connection may sit idle
// between requests before the server closes it. 120s is safe for both
// REST and streaming transports — it governs the gap *between* requests,
// not the duration of an in-flight request or SSE stream — and closes
// the slow-loris keep-alive variant where idle connections accumulate
// without ever timing out.
const IdleTimeout = 120 * time.Second

// ServerConfig holds optional per-server timeout overrides. The zero value is
// valid and produces the same server as [New] — ReadHeaderTimeout=10s,
// IdleTimeout=120s, ReadTimeout=0 (unbounded), WriteTimeout=0 (unbounded).
//
// # Streaming incompatibility warning
//
// ReadTimeout and WriteTimeout MUST remain at zero (unbounded) for any
// service that uses streaming (SSE / chunked-transfer responses) or
// accepts large uploads:
//
//   - A non-zero ReadTimeout is applied to the entire request lifecycle —
//     header read AND body read. It kills large-body uploads mid-transfer the
//     moment the deadline expires, with no way to distinguish "slow upload" from
//     "adversarial slow-loris body". Set it ONLY for REST-only services where
//     every request body is small and bounded.
//   - A non-zero WriteTimeout kills open SSE streams or chunked responses at
//     the configured deadline. A long-lived SSE connection that is legitimately
//     open for minutes will be abruptly closed. Set it ONLY for REST-only
//     services where no response outlives the deadline.
//
// To opt in, operators wire [NewWithConfig] in their transport setup:
//
//	srv := server.NewWithConfig(addr, mux, server.ServerConfig{
//	    ReadTimeout:  30 * time.Second,
//	    WriteTimeout: 30 * time.Second,
//	})
//
// Generated defaults and the generated cmd/app/main.go use [New] and are
// unaffected by this struct.
type ServerConfig struct {
	// ReadHeaderTimeout overrides the default 10s slow-header defence.
	// Zero means keep the 10s default. Negative values are clamped to zero
	// (default restored) — a negative duration would disable the protection.
	ReadHeaderTimeout time.Duration

	// IdleTimeout overrides the default 120s idle keep-alive bound.
	// Zero means keep the 120s default. Negative values are clamped to zero
	// (default restored) — a negative duration would disable the protection.
	IdleTimeout time.Duration

	// ReadTimeout bounds the total time to read an entire request, including
	// the body. Zero (the default) leaves it unbounded — required for
	// streaming and large uploads. Set only for REST-only services.
	//
	// WARNING: incompatible with streaming (SSE/chunked) and large
	// uploads. See the ServerConfig godoc for details.
	ReadTimeout time.Duration

	// WriteTimeout bounds the total time to write a response. Zero (the
	// default) leaves it unbounded — required for streaming.
	// Set only for REST-only services.
	//
	// WARNING: incompatible with streaming (SSE/chunked).
	// See the ServerConfig godoc for details.
	WriteTimeout time.Duration
}

// New builds an http.Server with sensible defaults. ReadHeaderTimeout
// defends against the slow-header Slowloris and IdleTimeout bounds idle
// keep-alive connections; ReadTimeout and WriteTimeout are deliberately
// left at Go's zero-value (unbounded) so streaming's long-lived
// SSE / chunked responses and large uploads are not killed mid-stream —
// the caller tunes those per-transport. Slow request BODIES are bounded one
// layer up: [github.com/inxpired/hexago-runtime/middleware.Default] includes BodyReadDeadline, a
// per-request read deadline that is cleared once the body is consumed (#5307).
//
// New is equivalent to NewWithConfig(addr, h, ServerConfig{}).
func New(addr string, h http.Handler) *http.Server {
	return NewWithConfig(addr, h, ServerConfig{})
}

// NewWithConfig builds an http.Server starting from the same safe defaults as
// [New] and applies non-zero fields from cfg as overrides:
//
//   - cfg.ReadHeaderTimeout: overrides the default 10s; zero keeps the default.
//     Negative values are treated as zero (default restored) — a negative
//     duration would disable the slow-header Slowloris defence.
//   - cfg.IdleTimeout: overrides the default 120s; zero keeps the default.
//     Negative values are treated as zero (default restored) — a negative
//     duration would disable idle keep-alive protection.
//   - cfg.ReadTimeout: applied only when non-zero (default stays unbounded).
//   - cfg.WriteTimeout: applied only when non-zero (default stays unbounded).
//
// See [ServerConfig] for the streaming-incompatibility warning that applies to
// ReadTimeout and WriteTimeout.
func NewWithConfig(addr string, h http.Handler, cfg ServerConfig) *http.Server {
	readHeaderTimeout := 10 * time.Second
	if cfg.ReadHeaderTimeout > 0 {
		readHeaderTimeout = cfg.ReadHeaderTimeout
	}

	idleTimeout := IdleTimeout
	if cfg.IdleTimeout > 0 {
		idleTimeout = cfg.IdleTimeout
	}

	return &http.Server{
		Addr:              addr,
		Handler:           h,
		ReadHeaderTimeout: readHeaderTimeout,
		IdleTimeout:       idleTimeout,
		ReadTimeout:       cfg.ReadTimeout,
		WriteTimeout:      cfg.WriteTimeout,
	}
}

// RunHTTP starts srv in a goroutine and blocks until ctx is cancelled
// or the server exits on its own. On cancellation it performs a bounded
// graceful shutdown (see ShutdownTimeout). The label is included in
// structured log lines so multiple transports are distinguishable.
//
// The listener is created up-front (before the serve goroutine launches)
// so the "listening" log line reports the **actually-bound** address,
// not the requested intent. With srv.Addr=":0", that lets callers
// (CI scripts, dev tooling) parse the kernel-assigned port from the log
// — eliminating port-collision flakes that arise when many concurrent
// jobs hardcode :8080. Bind errors surface as RunHTTP's return value
// rather than as an async error after the optimistic "listening" log,
// so a failed bind no longer looks like a successful start.
//
// If the graceful shutdown exceeds [ShutdownTimeout], RunHTTP calls
// srv.Close() to forcibly drop the remaining connections (cancelling the
// in-flight requests' contexts) and returns the shutdown deadline error, so a
// hung handler cannot outlive the process's teardown (#5450).
//
// If srv.Serve returns a genuine (non-ErrServerClosed) error at the same
// time as ctx is cancelled, RunHTTP surfaces the Serve error — not the
// shutdown error — so a real failure is never masked by the ctx-cancel
// path. The Serve error is checked after Shutdown completes to avoid a
// race where the goroutine hasn't written to errCh yet.
func RunHTTP(ctx context.Context, srv *http.Server, logger *slog.Logger, label string) error {
	return RunHTTPBarrier(ctx, srv, logger, label, nil)
}

// RunHTTPBarrier is [RunHTTP] with an added bind barrier. When onBind is
// non-nil it is invoked exactly once with the outcome of the net.Listen
// attempt: nil on a successful bind (before the serve loop starts) or the
// bind error on failure (immediately before that same error is returned).
// Serve behaviour is otherwise byte-for-byte identical to RunHTTP — the
// listener is still created here, then handed to the unchanged
// runHTTPOnListener serve loop.
//
// A caller that launches several transports concurrently (the generated
// cmd/app/main.go) uses onBind as a synchronization barrier: it counts down
// a WaitGroup once per transport when that transport reports its bind result,
// and waits on the group before flipping the shared /readyz gate to ready.
// Go provides no happens-before edge between spawning a goroutine and a later
// atomic Load in the parent, so without this barrier a fast-failing bind
// races the readiness check — the spawned goroutine may not have reached
// net.Listen when the parent decides readiness, and /readyz briefly advertises
// 200 while a sibling transport failed to bind (the partial-bind half-up state
// #2994/#3306 exist to prevent). onBind closes that window: the failing
// transport's bind result is observed by the parent before it can set ready
// (#3991).
func RunHTTPBarrier(ctx context.Context, srv *http.Server, logger *slog.Logger, label string, onBind func(error)) error {
	listener, err := net.Listen("tcp", srv.Addr)
	if err != nil {
		if onBind != nil {
			onBind(err)
		}
		return err
	}
	if onBind != nil {
		onBind(nil)
	}
	return runHTTPOnListener(ctx, listener, srv, logger, label)
}

// runHTTPOnListener is the internal implementation of RunHTTP that accepts
// a pre-created listener. Separating listener creation from the serve loop
// lets tests eliminate the TOCTOU window that arises when a test helper
// allocates a port, closes the listener, and re-binds in RunHTTP.
func runHTTPOnListener(ctx context.Context, listener net.Listener, srv *http.Server, logger *slog.Logger, label string) error {
	return runHTTPOnListenerTimeout(ctx, listener, srv, logger, label, ShutdownTimeout)
}

// runHTTPOnListenerTimeout is runHTTPOnListener with an injectable graceful
// shutdown budget so tests can exercise the deadline-exceeded path without
// waiting out [ShutdownTimeout].
func runHTTPOnListenerTimeout(ctx context.Context, listener net.Listener, srv *http.Server, logger *slog.Logger, label string, shutdownTimeout time.Duration) error {
	logger.Info("listening", "transport", label, "addr", listener.Addr().String())
	writePortFile(listener, logger, label)
	// The goroutine ALWAYS sends exactly one value to the buffered channel
	// after Serve returns — the real error, or nil when Serve ended via the
	// normal ErrServerClosed shutdown. Sending unconditionally (rather than
	// only on a real error) lets the ctx-cancel path below do a BLOCKING
	// receive to deterministically JOIN the goroutine, instead of racing it
	// with a non-blocking select. (#2034: Shutdown only waits for Serve to
	// RETURN, not for the goroutine to run its post-Serve statement, so a
	// non-blocking drain could miss a genuine Serve error under load.)
	errCh := make(chan error, 1)
	go func() {
		err := srv.Serve(listener)
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		errCh <- err
	}()
	select {
	case serveErr := <-errCh:
		// Serve returned before ctx was cancelled — a real failure (or nil
		// if it was closed via another path). Return it directly.
		return serveErr
	case <-ctx.Done():
	}
	logger.Info("shutting down", "transport", label)
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	shutdownErr := srv.Shutdown(shutdownCtx)
	if shutdownErr != nil {
		// Shutdown gave up (deadline exceeded) with handlers still running:
		// it does NOT interrupt them. Close forcibly drops the remaining
		// connections (cancelling their request contexts) so a hung handler
		// cannot outlive SIGTERM and run underneath the caller's deferred
		// resource teardown (db.Close, ...) — symmetric with the gRPC
		// server's Stop() after its graceful-stop timeout (#5450).
		logger.Warn("graceful shutdown timed out, forcing close", "transport", label, "error", shutdownErr)
		if closeErr := srv.Close(); closeErr != nil {
			logger.Warn("forced close failed", "transport", label, "error", closeErr)
		}
	}
	// Blocking join: the goroutine sends exactly once after Serve returns
	// (Shutdown forces Serve to return), so this never hangs and never races.
	// A genuine Serve error (e.g. the listener was closed externally at the
	// same instant ctx was cancelled) takes precedence over the shutdown outcome.
	serveErr := <-errCh
	if serveErr != nil {
		return serveErr
	}
	return shutdownErr
}
