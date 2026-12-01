package idempotency

// #5931: a successful Flush before any WriteHeader sends net/http's
// implicit 200. HTTPMiddleware must record that 200: a 503 the handler
// writes afterwards never reaches the client, and releasing the key for it
// let the same key run twice.

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/httperr"
	"github.com/inxpired/hexago-runtime/middleware"
)

// flushStyles are the two ways a handler reaches the wrapper's flush.
var flushStyles = map[string]func(http.ResponseWriter) error{
	"http.Flusher": func(w http.ResponseWriter) error {
		f, ok := w.(http.Flusher)
		if !ok {
			return errors.New("writer is not an http.Flusher")
		}
		f.Flush()
		return nil
	},
	"ResponseController": func(w http.ResponseWriter) error {
		return http.NewResponseController(w).Flush()
	},
}

// countingFlushHandler counts its runs in calls, flushes with flush,
// requires the flush to answer wantErr (nil = success) and then writes 503.
func countingFlushHandler(t *testing.T, calls *int, flush func(http.ResponseWriter) error, wantErr error) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		*calls++
		if err := flush(w); !errors.Is(err, wantErr) {
			t.Errorf("flush error = %v, want %v", err, wantErr)
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	})
}

func TestHTTPMiddleware_FlushThen503KeepsKey(t *testing.T) {
	for name, flush := range flushStyles {
		t.Run("two-phase/"+name, func(t *testing.T) {
			calls := 0
			h := HTTPMiddleware(NewMemoryStore(), time.Hour)(countingFlushHandler(t, &calls, flush, nil))
			if rec := doBound(h, http.MethodPost, "/orders", "k-flush"); rec.Code != http.StatusOK {
				t.Fatalf("first status = %d, want the flushed 200", rec.Code)
			}
			// A flushed response completes the key and is not replayed.
			assertConflict(t, doBound(h, http.MethodPost, "/orders", "k-flush"), "duplicate idempotency key")
			if calls != 1 {
				t.Errorf("handler calls = %d, want 1", calls)
			}
		})
		t.Run("legacy/"+name, func(t *testing.T) {
			store := newLegacyMarkStore()
			calls := 0
			h := HTTPMiddleware(store, time.Hour)(countingFlushHandler(t, &calls, flush, nil))
			if rec := doIdem(h, http.MethodPost, "/orders", "k-flush"); rec.Code != http.StatusOK {
				t.Fatalf("first status = %d, want the flushed 200", rec.Code)
			}
			if n := store.Len(); n != 1 {
				t.Errorf("store.Len after the flushed 200 = %d, want 1 (key kept)", n)
			}
			assertConflict(t, doIdem(h, http.MethodPost, "/orders", "k-flush"), "duplicate idempotency key")
			if calls != 1 {
				t.Errorf("handler calls = %d, want 1", calls)
			}
		})
	}
}

// The issue's reproduction: a real server, two same-key POSTs.
func TestHTTPMiddleware_FlushThen503RunsOnceOverLoopback(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(HTTPMiddleware(NewMemoryStore(), time.Hour)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Errorf("flush: %v", err)
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	})))
	defer srv.Close()
	// post reads the body to its end, which the server sends only after
	// the middleware has settled the key.
	post := func() int {
		req, err := http.NewRequest(http.MethodPost, srv.URL+"/orders", nil)
		if err != nil {
			t.Fatalf("new request: %v", err)
		}
		req.Header.Set(HTTPHeader, "k-flush-loopback")
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatalf("request: %v", err)
		}
		defer func() { _ = resp.Body.Close() }()
		if _, err := io.ReadAll(resp.Body); err != nil {
			t.Fatalf("read body: %v", err)
		}
		return resp.StatusCode
	}
	if code := post(); code != http.StatusOK {
		t.Fatalf("first status = %d, want the flushed 200", code)
	}
	if code := post(); code != http.StatusConflict {
		t.Errorf("retry status = %d, want 409", code)
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("handler calls = %d, want 1", n)
	}
}

// unwrapOnlyWriter hides every optional interface of the writer it wraps
// and exposes it through Unwrap only.
type unwrapOnlyWriter struct{ http.ResponseWriter }

func (u unwrapOnlyWriter) Unwrap() http.ResponseWriter { return u.ResponseWriter }

// failingFlushWriter reports err from every flush and sends nothing.
type failingFlushWriter struct {
	http.ResponseWriter
	err error
}

func (f failingFlushWriter) FlushError() error { return f.err }

// serveBound sends one authenticated POST with key through h onto w.
func serveBound(h http.Handler, w http.ResponseWriter, key string) {
	req := httptest.NewRequest(http.MethodPost, "/orders", nil)
	req.Header.Set(HTTPHeader, key)
	h.ServeHTTP(w, asTestUser(req))
}

// A flush that did not happen commits nothing, so the later 503 reaches
// the client and releases the key.
func TestHTTPMiddleware_UnflushedThen503Releases(t *testing.T) {
	errRefused := errors.New("flush refused")
	cases := []struct {
		name    string
		wrap    func(http.ResponseWriter) http.ResponseWriter
		wantErr error
	}{
		{
			name: "no writer underneath can flush",
			// The embedded interface promotes no Flush.
			wrap:    func(w http.ResponseWriter) http.ResponseWriter { return struct{ http.ResponseWriter }{w} },
			wantErr: http.ErrNotSupported,
		},
		{
			name: "the flush fails",
			wrap: func(w http.ResponseWriter) http.ResponseWriter {
				return failingFlushWriter{ResponseWriter: w, err: errRefused}
			},
			wantErr: errRefused,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			flush := func(w http.ResponseWriter) error { return http.NewResponseController(w).Flush() }
			h := HTTPMiddleware(NewMemoryStore(), time.Hour)(countingFlushHandler(t, &calls, flush, tc.wantErr))
			for i := range 2 {
				rec := httptest.NewRecorder()
				serveBound(h, tc.wrap(rec), "k-unflushed")
				if rec.Code != http.StatusServiceUnavailable {
					t.Errorf("call %d status = %d, want 503", i+1, rec.Code)
				}
			}
			if calls != 2 {
				t.Errorf("handler calls = %d, want 2 (key released)", calls)
			}
		})
	}
}

// A Flusher reachable only through Unwrap is flushed, and the 200 that
// flush sends is recorded.
func TestHTTPMiddleware_FlushReachesUnwrapOnlyWriter(t *testing.T) {
	for name, flush := range flushStyles {
		t.Run(name, func(t *testing.T) {
			calls := 0
			h := HTTPMiddleware(NewMemoryStore(), time.Hour)(countingFlushHandler(t, &calls, flush, nil))
			first := httptest.NewRecorder()
			serveBound(h, unwrapOnlyWriter{first}, "k-unwrap")
			if !first.Flushed || first.Code != http.StatusOK {
				t.Errorf("first call: flushed=%v status=%d, want true and 200", first.Flushed, first.Code)
			}
			second := httptest.NewRecorder()
			serveBound(h, unwrapOnlyWriter{second}, "k-unwrap")
			assertConflict(t, second, "duplicate idempotency key")
			if calls != 1 {
				t.Errorf("handler calls = %d, want 1", calls)
			}
		})
	}
}

// The module's own wrapping writers report what the writer under them did.
// Over one that cannot flush (as under http.TimeoutHandler) nothing is
// recorded and the later 503 releases the key; over a flushable one the
// flush goes through them and its 200 keeps the key.
func TestHTTPMiddleware_FlushBehindModuleWrappers(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)
	wrappers := map[string]middleware.Middleware{
		"recover":                 middleware.Recover(logger),
		"access log":              middleware.SlogLogger(logger),
		"json errors":             httperr.JSONErrors,
		"default and json errors": middleware.Chain(middleware.Default(logger), httperr.JSONErrors),
	}
	for name, wrap := range wrappers {
		for style, flush := range flushStyles {
			t.Run("unflushable/"+name+"/"+style, func(t *testing.T) {
				// http.Flusher has no error to report.
				var wantErr error
				if style == "ResponseController" {
					wantErr = http.ErrNotSupported
				}
				calls := 0
				h := wrap(HTTPMiddleware(NewMemoryStore(), time.Hour)(countingFlushHandler(t, &calls, flush, wantErr)))
				for i := range 2 {
					rec := httptest.NewRecorder()
					// The embedded interface promotes no Flush and no Unwrap.
					serveBound(h, struct{ http.ResponseWriter }{rec}, "k-wrapped")
					if rec.Code != http.StatusServiceUnavailable {
						t.Errorf("call %d status = %d, want 503", i+1, rec.Code)
					}
				}
				if calls != 2 {
					t.Errorf("handler calls = %d, want 2 (key released)", calls)
				}
			})
			t.Run("flushable/"+name+"/"+style, func(t *testing.T) {
				calls := 0
				h := wrap(HTTPMiddleware(NewMemoryStore(), time.Hour)(countingFlushHandler(t, &calls, flush, nil)))
				first := httptest.NewRecorder()
				serveBound(h, first, "k-wrapped")
				if !first.Flushed || first.Code != http.StatusOK {
					t.Errorf("first call: flushed=%v status=%d, want true and 200", first.Flushed, first.Code)
				}
				second := httptest.NewRecorder()
				serveBound(h, second, "k-wrapped")
				assertConflict(t, second, "duplicate idempotency key")
				if calls != 1 {
					t.Errorf("handler calls = %d, want 1", calls)
				}
			})
		}
	}
}
