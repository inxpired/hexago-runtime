package middleware

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Regression tests for issue #5307: nothing bounded how long a handler could
// spend reading a request body, so drip-fed or stalled POSTs pinned
// goroutines/fds indefinitely (server ReadTimeout is deliberately 0).

// bodyServer starts a real server (SetReadDeadline needs a real conn) whose
// handler reports how reading the body ended.
func bodyServer(t *testing.T, mw Middleware, after func(http.ResponseWriter, *http.Request)) (addr string, result chan string) {
	t.Helper()
	result = make(chan string, 1)
	h := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n, err := io.Copy(io.Discard, r.Body)
		if err != nil {
			result <- fmt.Sprintf("err after %d bytes: %v", n, err)
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		if after != nil {
			after(w, r)
		}
		result <- fmt.Sprintf("ok %d", n)
		w.WriteHeader(http.StatusNoContent)
	}))
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv.Listener.Addr().String(), result
}

func dial(t *testing.T, addr string) net.Conn {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func postHeaders(c net.Conn, contentLength int) {
	fmt.Fprintf(c, "POST /x HTTP/1.1\r\nHost: t\r\nContent-Length: %d\r\n\r\n", contentLength)
}

func waitResult(t *testing.T, ch chan string, within time.Duration) string {
	t.Helper()
	select {
	case s := <-ch:
		return s
	case <-time.After(within):
		t.Fatalf("handler still blocked reading the body after %v", within)
		return ""
	}
}

func TestBodyReadDeadline_StalledBodyTimesOut_5307(t *testing.T) {
	addr, result := bodyServer(t, BodyReadDeadline(150*time.Millisecond, 0), nil)
	c := dial(t, addr)
	postHeaders(c, 100)
	_, _ = c.Write([]byte("hello")) // 5 of 100 bytes, then stall
	got := waitResult(t, result, 3*time.Second)
	if !strings.HasPrefix(got, "err after 5 bytes") {
		t.Errorf("result = %q, want a read error after the 5 delivered bytes", got)
	}
}

func TestBodyReadDeadline_TotalCapStopsDripFeed_5307(t *testing.T) {
	// Each gap (50ms) is well inside idle (400ms), so only the total cap
	// (300ms) can stop this drip.
	addr, result := bodyServer(t, BodyReadDeadline(400*time.Millisecond, 300*time.Millisecond), nil)
	c := dial(t, addr)
	postHeaders(c, 1000)
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(50 * time.Millisecond):
				if _, err := c.Write([]byte("x")); err != nil {
					return
				}
			}
		}
	}()
	got := waitResult(t, result, 3*time.Second)
	if !strings.HasPrefix(got, "err after") {
		t.Errorf("result = %q, want the drip-feed cut off by the total cap", got)
	}
}

func TestBodyReadDeadline_SteadyBodyAndLongHandlerUnaffected_5307(t *testing.T) {
	// The handler keeps running 400ms AFTER the body is consumed, longer than
	// idle (150ms): the deadline must have been cleared at EOF, otherwise
	// net/http's background connection read would time out and cancel r.Context().
	var ctxErr error
	addr, result := bodyServer(t, BodyReadDeadline(150*time.Millisecond, 0), func(_ http.ResponseWriter, r *http.Request) {
		time.Sleep(400 * time.Millisecond)
		ctxErr = r.Context().Err()
	})
	c := dial(t, addr)
	postHeaders(c, 10)
	for _, ch := range "0123456789" {
		_, _ = c.Write([]byte(string(ch)))
		time.Sleep(20 * time.Millisecond)
	}
	if got := waitResult(t, result, 3*time.Second); got != "ok 10" {
		t.Errorf("result = %q, want ok 10", got)
	}
	if ctxErr != nil {
		t.Errorf("request context cancelled after the body was read: %v (deadline not cleared)", ctxErr)
	}
}

func TestBodyReadDeadline_NoBodyAndDisabledPassThrough_5307(t *testing.T) {
	called := 0
	h := BodyReadDeadline(time.Second, time.Second)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called++
		if _, ok := r.Body.(*deadlineBody); ok {
			t.Error("bodyless request must not be wrapped")
		}
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	if called != 1 {
		t.Fatalf("handler called %d times", called)
	}

	// Both bounds zero: the very same handler is returned.
	inner := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	if got := BodyReadDeadline(0, 0)(inner); fmt.Sprintf("%p", got) != fmt.Sprintf("%p", http.Handler(inner)) {
		t.Error("BodyReadDeadline(0,0) should return next unchanged")
	}

	// A writer without read-deadline support (httptest recorder): pass through.
	var wrapped bool
	h = BodyReadDeadline(time.Second, time.Second)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, wrapped = r.Body.(*deadlineBody)
		b, _ := io.ReadAll(r.Body)
		if string(b) != "payload" {
			t.Errorf("body = %q", b)
		}
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", strings.NewReader("payload")))
	if wrapped {
		t.Error("unsupported writer: request body should pass through unwrapped")
	}
}

func TestDefault_IncludesBodyReadDeadline_5307(t *testing.T) {
	if DefaultBodyIdleTimeout <= 0 || DefaultBodyTotalTimeout < DefaultBodyIdleTimeout {
		t.Fatalf("bad defaults: idle %v total %v", DefaultBodyIdleTimeout, DefaultBodyTotalTimeout)
	}
	var wrapped bool
	srv := httptest.NewServer(Default(discardLogger())(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, wrapped = r.Body.(*deadlineBody)
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusNoContent)
	})))
	defer srv.Close()
	resp, err := http.Post(srv.URL, "text/plain", strings.NewReader("abc"))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Errorf("status %d", resp.StatusCode)
	}
	if !wrapped {
		t.Error("Default chain does not apply BodyReadDeadline to a request body")
	}
}
