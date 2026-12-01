// Package grpcserver provides a lifecycle helper that ties a *grpc.Server's
// Serve loop to a context for graceful shutdown, mirroring server.RunHTTP.
//
// Lives in its own subpackage so generated projects that don't enable
// the grpc transport never pull google.golang.org/grpc — server
// has no grpc imports and does not import this package.
package grpcserver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"time"

	"google.golang.org/grpc"
)

// ShutdownTimeout is the maximum duration Run waits for GracefulStop to complete before calling Stop.
// The forced stop that follows is bounded too, by 2 s, so Run returns about
// 17 s after ctx is cancelled at the latest.
const ShutdownTimeout = 15 * time.Second

// hardStopGrace bounds the forced stop: how long Run waits, once the grace
// period has passed, for Stop, GracefulStop and Serve to return.
const hardStopGrace = 2 * time.Second

// shutdownTimeout is the effective timeout used by Run. Tests may override
// this to a shorter duration to exercise the forced-stop path without
// waiting 15 s. The zero value falls back to ShutdownTimeout.
var shutdownTimeout time.Duration

// Run starts srv on addr in a goroutine and blocks until ctx is cancelled
// or the server exits on its own. On cancellation it calls GracefulStop
// and waits up to ShutdownTimeout for it, then calls Stop as a hard
// fallback. label is included in structured log lines so multiple
// transports remain distinguishable in mixed REST+gRPC deployments.
//
// A forced stop returns an error wrapping context.DeadlineExceeded, like
// server.RunHTTP (#5932). Run closes every connection it accepted, including
// one still in its handshake, and calls Stop, which cancels the context of
// every RPC still running; Run waits up to 2 s more for those handlers to
// return. It cannot interrupt a handler that ignores its context: Run then returns
// while that handler is still running, and its goroutine and gRPC's stop
// goroutines stay until it returns. This holds with grpc.WaitForHandlers
// too. After this error the caller must not assume every handler has
// finished.
//
// The listener is created up-front (before the serve goroutine launches)
// so the "listening" log line reports the **actually-bound** address
// (lis.Addr()) instead of the requested intent (addr). With addr=":0",
// that lets callers parse the kernel-assigned port from the log —
// mirroring server.RunHTTP.
//
// HEXAGO_PORT_FILE_<UPPER_LABEL>: same convention as server
// (writePortFile mirrored locally so this package stays grpc-only and
// generated projects without grpc never pull this code path). See
// server.writePortFile for the full contract (lowercase
// fallback, atomic rename, Warn on failure, no-op on bare label).
//
// If srv.Serve returns a genuine (non-nil) error at the same time as ctx
// is cancelled, Run surfaces the Serve error — not nil — so a real
// failure is never masked by the ctx-cancel path. grpc.ErrServerStopped
// is NOT such a failure: Serve returns it when the shutdown wins the
// race against Serve's own startup (the serve goroutine scheduled only
// after GracefulStop completed), so the ctx-cancel path does not treat it
// as one. The goroutine always sends exactly one value to errCh (the
// error, or nil on normal stop) and the ctx-cancel arm receives it to
// join the goroutine and retrieve the error, mirroring
// server.runHTTPOnListener (#2034, #2144). After a forced stop that
// receive shares the 2 s bound.
func Run(ctx context.Context, srv *grpc.Server, addr string, logger *slog.Logger, label string) error {
	return RunBarrier(ctx, srv, addr, logger, label, nil)
}

// RunBarrier is [Run] with an added bind barrier, mirroring
// server.RunHTTPBarrier. When onBind is non-nil it is invoked exactly once
// with the outcome of the net.Listen attempt: nil on a successful bind
// (before the serve loop starts) or the bind error on failure (immediately
// before that same error is returned). Serve behaviour is otherwise identical
// to Run.
//
// The generated cmd/app/main.go uses onBind as a synchronization barrier
// across all transports so the shared /readyz gate is not flipped to ready
// until every transport's net.Listen has completed — closing the race where
// a fast-failing bind lets /readyz advertise 200 on a surviving sibling
// transport during a partial-bind failure (#3991).
func RunBarrier(ctx context.Context, srv *grpc.Server, addr string, logger *slog.Logger, label string, onBind func(error)) error {
	lis, err := net.Listen("tcp", addr)
	if err != nil {
		if onBind != nil {
			onBind(err)
		}
		return err
	}
	if onBind != nil {
		onBind(nil)
	}
	logger.Info("listening", "transport", label, "addr", lis.Addr().String())
	writePortFile(lis, logger, label)
	// The goroutine ALWAYS sends exactly one value to the buffered channel
	// after Serve returns — the real error, or nil when Serve ended via the
	// normal GracefulStop/Stop path. Sending unconditionally (rather than
	// only on a real error) lets the ctx-cancel path below do a BLOCKING
	// receive to deterministically JOIN the goroutine, instead of racing it
	// with a non-blocking select. (#2144: GracefulStop only waits for Serve
	// to RETURN, not for the goroutine to run its post-Serve statement, so a
	// non-blocking drain could miss a genuine Serve error under load.)
	errCh := make(chan error, 1)
	served, closeConns := trackConns(lis)
	go func() {
		errCh <- srv.Serve(served)
	}()
	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}
	logger.Info("shutting down", "transport", label)
	done := make(chan struct{})
	go func() {
		// defer close(done) guarantees the channel is always closed even if
		// GracefulStop panics internally (e.g. nil-deref on the forced-stop
		// path when Stop() races with GracefulStop() in older gRPC builds),
		// preventing <-done from deadlocking. (#2277)
		defer close(done)
		srv.GracefulStop()
	}()
	to := shutdownTimeout
	if to == 0 {
		to = ShutdownTimeout
	}
	t := time.NewTimer(to)
	defer t.Stop()
	select {
	case <-done:
	case <-t.C:
		select {
		case <-done: // it finished as the grace period ended: still graceful
		default:
			return forceStop(srv, closeConns, done, errCh, logger, label, to)
		}
	}
	// Blocking join: the goroutine sends exactly once after Serve returns
	// (GracefulStop has completed, so Serve returns), so this never hangs and
	// never races. A genuine Serve error racing with shutdown takes
	// precedence over nil so a real failure is never dropped (#2144).
	return serveFailure(<-errCh)
}

// serveFailure maps what Serve returned on the shutdown path.
// grpc.ErrServerStopped is Serve's sentinel for "the stop won the race against
// Serve's own startup": on a loaded machine the Serve goroutine can be
// scheduled only AFTER ctx-cancel has already driven GracefulStop to
// completion, and Serve then returns ErrServerStopped immediately. On the
// ctx-cancel path a stopped server IS the requested outcome, so it maps to nil
// (the intermittent CI red first pinned on PR #3546).
func serveFailure(err error) error {
	if errors.Is(err, grpc.ErrServerStopped) {
		return nil
	}
	return err
}

// forceStop closes the accepted connections (closeConns), calls Stop and waits,
// for hardStopGrace at most, until Stop, the
// GracefulStop goroutine (done) and Serve (errCh) have all returned, so
// handlers that honour their cancelled context are joined (#2001). Stop runs in
// its own goroutine and none of the three is waited for without the bound: a
// stalled handler holds GracefulStop, and with grpc.WaitForHandlers it holds
// Stop and Serve as well (#5932). A genuine Serve error takes precedence
// (#2144); otherwise the result wraps context.DeadlineExceeded.
func forceStop(srv *grpc.Server, closeConns func(), done <-chan struct{}, errCh <-chan error, logger *slog.Logger, label string, grace time.Duration) error {
	logger.Warn("graceful shutdown timed out, forcing stop", "transport", label)
	// A connection still in its handshake would hold Stop before it cancels
	// any RPC.
	closeConns()
	stopReturned := make(chan struct{})
	go func() {
		defer close(stopReturned)
		srv.Stop()
	}()
	var stopped <-chan struct{} = stopReturned
	bound := time.NewTimer(hardStopGrace)
	defer bound.Stop()
	var serveErr error
	// A received channel is set to nil, which takes its case out of the select.
wait:
	for done != nil || stopped != nil || errCh != nil {
		select {
		case <-done:
			done = nil
		case <-stopped:
			stopped = nil
		case err := <-errCh:
			serveErr, errCh = serveFailure(err), nil
		case <-bound.C:
			logger.Warn("forced stop did not finish, a handler may still be running", "transport", label)
			select {
			case err := <-errCh: // a result that is already there still counts
				serveErr = serveFailure(err)
			default:
			}
			break wait
		}
	}
	if serveErr != nil {
		return serveErr
	}
	return fmt.Errorf("grpcserver: %s: graceful stop did not finish within %v, stopped by force: %w",
		label, grace, context.DeadlineExceeded)
}
