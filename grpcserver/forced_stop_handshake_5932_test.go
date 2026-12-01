package grpcserver

// A connection still in its HTTP/2 handshake holds gRPC's Stop before it
// closes any transport, so on its own a forced stop cancels no RPC (#5932).
//
// Not parallel: it uses startHeldRun.

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"strconv"
	"testing"
	"time"
)

// silentDial opens a TCP connection that never sends anything and returns once
// the server's first bytes arrive, so the server is inside that connection's
// handshake.
func silentDial(t *testing.T, port int) net.Conn {
	t.Helper()
	var d net.Dialer
	ctx, cancel := context.WithTimeout(context.Background(), forcedStopWait)
	defer cancel()
	conn, err := d.DialContext(ctx, "tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		t.Fatalf("DialContext: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := conn.SetReadDeadline(time.Now().Add(forcedStopWait)); err != nil {
		t.Fatalf("SetReadDeadline: %v", err)
	}
	if _, err := io.ReadFull(conn, make([]byte, 1)); err != nil {
		t.Fatalf("reading the server's first byte: %v", err)
	}
	return conn
}

// A silent connection must not keep the forced stop from cancelling and joining
// a handler that honours its context.
func TestRun_ForcedStop_SilentConnection_5932(t *testing.T) {
	for _, tc := range stopOptions {
		t.Run(tc.name, func(t *testing.T) {
			run := startHeldRun(t, 30*time.Millisecond, func(ctx context.Context, release <-chan struct{}) {
				select {
				case <-ctx.Done():
				case <-release:
				}
			}, tc.opts...)
			conn := silentDial(t, run.port)
			run.shutdown()

			if err := run.wait(t); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("Run returned %v after a forced stop, want an error wrapping context.DeadlineExceeded", err)
			}
			select {
			case <-run.returned:
			default:
				t.Error("Run returned before the handler: the silent connection kept Stop from cancelling it")
			}
			// The forced stop closed the silent connection too.
			if _, err := io.Copy(io.Discard, conn); errors.Is(err, os.ErrDeadlineExceeded) {
				t.Error("the silent connection is still open after the forced stop")
			}
		})
	}
}
