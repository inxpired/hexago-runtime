package middleware

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/server"
)

// Regression tests for issue #5564: BodyReadDeadline re-armed the
// connection read deadline before every body Read. On a server built with
// a non-zero ReadTimeout (server.NewWithConfig + ServerConfig.ReadTimeout)
// that overwrote the server's whole-request bound: a drip-fed body was held
// for up to 10 minutes instead of the app's ReadTimeout, and a pause the
// app's bound allowed got cut at the 30 s idle gap.

// readTimeoutServer serves mw(body reader) on a real listener through
// server.NewWithConfig with the given ReadTimeout, and reports how reading
// the body ended and when, measured from the handler's start.
func readTimeoutServer(t *testing.T, readTimeout time.Duration, mw Middleware) (addr string, result chan string) {
	t.Helper()
	result = make(chan string, 1)
	h := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		n, err := io.Copy(io.Discard, r.Body)
		if err != nil {
			result <- fmt.Sprintf("err after %d bytes in %s: %v", n, time.Since(start).Round(100*time.Millisecond), err)
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		result <- fmt.Sprintf("ok %d", n)
		w.WriteHeader(http.StatusNoContent)
	}))
	srv := server.NewWithConfig("127.0.0.1:0", h, server.ServerConfig{ReadTimeout: readTimeout})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return ln.Addr().String(), result
}

// TestDefault_HonoursServerReadTimeoutOnADripFedBody_5564: Default on a
// server with ReadTimeout 2s; the body drips one byte every 1.5s. The
// server's bound must stop it at about 2s. Before the fix every Read pushed
// the deadline to now+30s, so the read was still running at 5s.
func TestDefault_HonoursServerReadTimeoutOnADripFedBody_5564(t *testing.T) {
	addr, result := readTimeoutServer(t, 2*time.Second, Default(slog.New(slog.NewTextHandler(io.Discard, nil))))
	c := dial(t, addr)
	postHeaders(c, 100)
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for range 4 {
			if _, err := c.Write([]byte("x")); err != nil {
				return
			}
			select {
			case <-stop:
				return
			case <-time.After(1500 * time.Millisecond):
			}
		}
	}()
	got := waitResult(t, result, 5*time.Second)
	if !strings.HasPrefix(got, "err after") {
		t.Fatalf("result = %q, want the body read to fail at the server's ReadTimeout", got)
	}
}

// TestBodyReadDeadline_DoesNotTightenServerReadTimeout_5564: a pause the
// app's own ReadTimeout allows (600ms of 2s) is not cut by the shorter
// idle gap (200ms): a server with ReadTimeout set keeps its own bound.
func TestBodyReadDeadline_DoesNotTightenServerReadTimeout_5564(t *testing.T) {
	addr, result := readTimeoutServer(t, 2*time.Second, BodyReadDeadline(200*time.Millisecond, 0))
	c := dial(t, addr)
	postHeaders(c, 10)
	_, _ = c.Write([]byte("hello"))
	time.Sleep(600 * time.Millisecond)
	_, _ = c.Write([]byte("world"))
	if got := waitResult(t, result, 3*time.Second); got != "ok 10" {
		t.Fatalf("result = %q, want the whole body: the server's ReadTimeout (2s) allows the 600ms pause", got)
	}
}

// TestBodyReadDeadline_StillBoundsWithoutServerReadTimeout_5564: the
// positive control — on a server with ReadTimeout 0 (server.New's
// default) the middleware still enforces its idle gap.
func TestBodyReadDeadline_StillBoundsWithoutServerReadTimeout_5564(t *testing.T) {
	addr, result := readTimeoutServer(t, 0, BodyReadDeadline(200*time.Millisecond, 0))
	c := dial(t, addr)
	postHeaders(c, 10)
	_, _ = c.Write([]byte("hello"))
	got := waitResult(t, result, 3*time.Second)
	if !strings.HasPrefix(got, "err after 5 bytes") {
		t.Fatalf("result = %q, want the idle gap to stop the stalled body", got)
	}
}

// TestServerReadTimeout_ReadsTheRequestServer: the lookup the middleware
// keys on — the *http.Server net/http stores on every request context.
func TestServerReadTimeout_ReadsTheRequestServer(t *testing.T) {
	t.Parallel()
	r, _ := http.NewRequest(http.MethodPost, "/", nil)
	if got := serverReadTimeout(r); got != 0 {
		t.Errorf("no server on the context: %s, want 0", got)
	}
	r = r.WithContext(context.WithValue(r.Context(), http.ServerContextKey, &http.Server{ReadTimeout: 3 * time.Second}))
	if got := serverReadTimeout(r); got != 3*time.Second {
		t.Errorf("server ReadTimeout = %s, want 3s", got)
	}
}
