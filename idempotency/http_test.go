package idempotency

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/httperr"
	"github.com/inxpired/hexago-runtime/middleware"
)

// Regression tests: capturingResponseWriter.WriteHeader must
// not latch on 1xx informational codes — only the final (≥200) status
// should be captured so that a subsequent 5xx correctly releases the
// idempotency key rather than caching the failed request as if it
// succeeded.

// TestCapturingResponseWriter_1xxDoesNotLatch pins the fix for a
// 1xx informational WriteHeader call must NOT set wroteHeader to true.
// A subsequent 5xx call must still latch as the final status.
//
// Before the fix, WriteHeader(100) set wroteHeader=true and status=100.
// A later WriteHeader(500) was ignored (wroteHeader already true), so
// crw.status remained 100. The release check (status >= 500) was false
// → the key was never released → the failed request was cached.
func TestCapturingResponseWriter_1xxDoesNotLatch(t *testing.T) {
	rec := httptest.NewRecorder()
	crw := &capturingResponseWriter{ResponseWriter: rec}

	crw.WriteHeader(http.StatusContinue)            // 100 — informational; must NOT latch
	crw.WriteHeader(http.StatusInternalServerError) // 500 — final status

	if crw.status != http.StatusInternalServerError {
		t.Errorf("status: got %d, want %d (1xx must not latch as final status)",
			crw.status, http.StatusInternalServerError)
	}
	if !crw.wroteHeader {
		t.Errorf("wroteHeader: got false, want true after final ≥200 WriteHeader")
	}
}

// TestCapturingResponseWriter_1xxAllStatusCodes verifies all 1xx codes
// (100–199) are forwarded but do not latch the status.
func TestCapturingResponseWriter_1xxAllStatusCodes(t *testing.T) {
	for _, code := range []int{
		http.StatusContinue,           // 100
		http.StatusSwitchingProtocols, // 101
		102,                           // Processing (WebDAV)
		103,                           // Early Hints
	} {
		rec := httptest.NewRecorder()
		crw := &capturingResponseWriter{ResponseWriter: rec}

		crw.WriteHeader(code) // informational — must not latch

		if crw.wroteHeader {
			t.Errorf("code %d: wroteHeader latched on 1xx; want false", code)
		}
		if crw.status != 0 {
			t.Errorf("code %d: status=%d; want 0 (not latched)", code, crw.status)
		}
		// 1xx must still be forwarded to the underlying ResponseWriter.
		if rec.Code != code {
			t.Errorf("code %d: underlying recorder got %d, want %d (1xx must be forwarded)", code, rec.Code, code)
		}
	}
}

// TestHTTPMiddleware_1xxThen5xxReleasesKey is the end-to-end regression
// for a handler that sends a 1xx informational header followed by
// a 5xx final status must cause the idempotency key to be released so
// the same key can be retried.
//
// Before the fix, the key was permanently burned after the 5xx because
// WriteHeader(100) latched the status, and WriteHeader(500) was
// ignored — crw.status == 100, the release condition (status >= 500)
// was false.
func TestHTTPMiddleware_1xxThen5xxReleasesKey(t *testing.T) {
	store := NewMemoryStore()
	mw := HTTPMiddleware(store, time.Hour)

	const key = "1xx-then-5xx-test-key"

	// Handler that sends 100 Continue then 500.
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusContinue)            // 100 — informational
		w.WriteHeader(http.StatusInternalServerError) // 500 — final
	}))

	// First call — should invoke the handler.
	req1 := asTestUser(httptest.NewRequest(http.MethodPost, "/op", nil))
	req1.Header.Set(HTTPHeader, key)
	rec1 := httptest.NewRecorder()
	handler.ServeHTTP(rec1, req1)

	// Second call with the SAME key. If the key was properly released
	// (because 500 is a transient server failure), this must NOT return
	// 409 Conflict — it must re-execute the handler (indicated by a 500
	// response from the handler, not a 409 from the middleware).
	//
	// Before the fix: first call latched status=100, release condition
	// failed, key stayed marked → second call got 409.
	req2 := asTestUser(httptest.NewRequest(http.MethodPost, "/op", nil))
	req2.Header.Set(HTTPHeader, key)
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)

	// 409 Conflict means the key was NOT released (the bug).
	if rec2.Code == http.StatusConflict {
		t.Errorf("second call with same key after 1xx+5xx returned 409 Conflict; " +
			"want key released (handler re-executed) — 1xx latching bug (#2589)")
	}
}

// TestHTTPMiddleware_2xxAfter1xxCachesKey asserts that a 1xx followed by
// a 2xx final response leaves the key recorded (cached), as expected — the
// 2xx is a successful result and should be deduped on retry: the retry
// gets the recorded 200 replayed, never the 1xx.
func TestHTTPMiddleware_2xxAfter1xxCachesKey(t *testing.T) {
	store := NewMemoryStore()
	mw := HTTPMiddleware(store, time.Hour)

	const key = "1xx-then-2xx-test-key"

	calls := 0
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.WriteHeader(http.StatusContinue) // 100
		w.WriteHeader(http.StatusOK)       // 200 — success
	}))

	req1 := asTestUser(httptest.NewRequest(http.MethodPost, "/op", nil))
	req1.Header.Set(HTTPHeader, key)
	rec1 := httptest.NewRecorder()
	handler.ServeHTTP(rec1, req1)

	// Second call — the cached 200 is replayed; the handler does not run.
	req2 := asTestUser(httptest.NewRequest(http.MethodPost, "/op", nil))
	req2.Header.Set(HTTPHeader, key)
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)

	assertReplayed(t, rec2, http.StatusOK, "")
	if calls != 1 {
		t.Errorf("handler calls after 1xx+2xx and a same-key retry = %d, want 1 (success should be cached)", calls)
	}
}

// TestHTTPMiddleware_StampsKeyOntoContext asserts the new behaviour
// introduced by issue #1358: on a first-call request (i.e. one whose
// Idempotency-Key header is fresh), [HTTPMiddleware] stamps the key
// onto the request context via [ContextWithIdempotencyKey] so downstream
// code (outbound gRPC interceptors, service layer) can propagate it
// across transport boundaries.
func TestHTTPMiddleware_StampsKeyOntoContext(t *testing.T) {
	const wantKey = "ctx-propagation-test-key"

	store := NewMemoryStore()
	mw := HTTPMiddleware(store, time.Hour)

	var gotKey string
	handler := mw(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		gotKey = IdempotencyKeyFromContext(r.Context())
	}))

	req := httptest.NewRequest(http.MethodPost, "/foo", nil)
	req.Header.Set(HTTPHeader, wantKey)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if gotKey != wantKey {
		t.Errorf("context key propagation: got %q, want %q", gotKey, wantKey)
	}
}

// TestHTTPMiddleware_NoKeyNotStampedOntoContext asserts that when the
// Idempotency-Key header is absent (opt-out-per-request path), no key
// is stamped onto the context — [IdempotencyKeyFromContext] returns "".
func TestHTTPMiddleware_NoKeyNotStampedOntoContext(t *testing.T) {
	store := NewMemoryStore()
	mw := HTTPMiddleware(store, time.Hour)

	var gotKey string
	handler := mw(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		gotKey = IdempotencyKeyFromContext(r.Context())
	}))

	req := httptest.NewRequest(http.MethodPost, "/foo", nil)
	// No Idempotency-Key header.
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if gotKey != "" {
		t.Errorf("absent header: expected empty key in context; got %q", gotKey)
	}
}

// TestHTTPMiddleware_DuplicateKeyNotStampedOntoContext asserts that the
// duplicate path (a replay of the completed first response) never
// calls the handler, so there is no context to assert on — but confirms
// the request short-circuits before reaching the handler (handler's
// context access never fires).
func TestHTTPMiddleware_DuplicateKeyNotStampedOntoContext(t *testing.T) {
	const key = "dup-ctx-key"
	store := NewMemoryStore()
	mw := HTTPMiddleware(store, time.Hour)

	handlerCalls := 0
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		handlerCalls++
	}))

	// First call — handler runs, key is stamped. The requests are
	// authenticated so the record is principal-bound and replayable.
	req1 := asTestUser(httptest.NewRequest(http.MethodPost, "/foo", nil))
	req1.Header.Set(HTTPHeader, key)
	handler.ServeHTTP(httptest.NewRecorder(), req1)

	// Duplicate — handler must NOT run; the recorded response is replayed.
	req2 := asTestUser(httptest.NewRequest(http.MethodPost, "/foo", nil))
	req2.Header.Set(HTTPHeader, key)
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)

	assertReplayed(t, rec2, http.StatusOK, "")
	if handlerCalls != 1 {
		t.Errorf("handler calls: got %d, want 1 (duplicate must be short-circuited)", handlerCalls)
	}
}

// a successful Flush before any WriteHeader sends net/http's
// implicit 200. HTTPMiddleware must record that 200: a 503 the handler
// writes afterwards never reaches the client, and releasing the key for it
// let the same key run twice.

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

// TestIsValidKey_AcceptsLegalKeys asserts that well-formed idempotency keys
// (UUID, ULID, short ASCII, printable Unicode) pass validation.
//
// Design property: isValidKey must not reject any key a well-behaved client
// would generate under normal use.
func TestIsValidKey_AcceptsLegalKeys(t *testing.T) {
	cases := []struct {
		name string
		key  string
	}{
		{"uuid-v4", "550e8400-e29b-41d4-a716-446655440000"},
		{"ulid", "01ARZ3NDEKTSV4RRFFQ69G5FAV"},
		{"short-ascii", "abc123"},
		{"255-bytes", strings.Repeat("a", 255)},
		{"stripe-like", "idem_01234567890abcdef"},
		{"with-hyphens", "order-abc-def-xyz"},
		{"printable-symbols", "key!@#$%^&*()"},
		{"printable-unicode", "café-key"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if !isValidKey(tc.key) {
				t.Errorf("isValidKey(%q) = false, want true (must accept well-formed key)", tc.key)
			}
		})
	}
}

// TestIsValidKey_RejectsLongKeys is the RED-before-GREEN regression test for
// issue #2753 (store-fill DoS via oversized Idempotency-Key). Before the fix,
// r.Header.Get(HTTPHeader) was used verbatim — a 256-byte (or 1 MB) key was
// stored without any length check, enabling an authenticated caller to fill
// the backing store.
//
// Design property: keys longer than maxKeyLen (255 bytes) MUST be rejected.
func TestIsValidKey_RejectsLongKeys(t *testing.T) {
	cases := []struct {
		name string
		key  string
	}{
		{"256-bytes", strings.Repeat("a", 256)},
		{"1kb", strings.Repeat("x", 1024)},
		{"1mb", strings.Repeat("z", 1<<20)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if isValidKey(tc.key) {
				t.Errorf("isValidKey(len=%d) = true, want false (must reject oversized key)", len(tc.key))
			}
		})
	}
}

// TestIsValidKey_RejectsControlChars is the RED-before-GREEN regression test
// for issue #2753 (binary-key footgun). Before the fix, control bytes
// (NUL, LF, CR, etc.) were stored verbatim and could:
//   - Confuse Redis key semantics (NUL is a key terminator in some clients)
//   - Craft collisions with the principal-scope separator (uid+"\x00"+key)
//   - Break SQL LIKE/equality comparisons in DB-backed stores
//
// Design property: any key containing a control character MUST be rejected.
func TestIsValidKey_RejectsControlChars(t *testing.T) {
	cases := []struct {
		name string
		key  string
	}{
		{"nul-byte", "key\x00value"},
		{"nul-only", "\x00"},
		{"newline", "key\nvalue"},
		{"carriage-return", "key\rvalue"},
		{"tab", "key\tvalue"},
		{"bel", "key\x07value"},
		{"del", "key\x7fvalue"},
		{"c1-control", "key\x80value"},
		{"c1-range-top", "key\x9fvalue"},
		{"nul-prefix-collision", "\x00collision"},
		{"nul-uid-separator", "user-A\x00order-123"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if isValidKey(tc.key) {
				t.Errorf("isValidKey(%q) = true, want false (must reject control chars)", tc.key)
			}
		})
	}
}

// TestIsValidKey_RejectsFormatChars is the RED-before-GREEN regression test
// for issue #3303 (silent idempotency-key dedup divergence via invisible
// Unicode Cf-category format characters). Before the fix, isValidKey only
// rejected C0/C1 control characters and DEL — format characters such as
// U+FEFF (BOM), U+200B (zero-width space), and U+00AD (soft hyphen) passed
// utf8.ValidRune and were accepted. A client that accidentally prepended a
// UTF-8 BOM to "order-123" produced a byte-distinct key that mapped to a
// SEPARATE store entry — both nominally-identical requests received
// firstTime=true and both executed, silently defeating dedup.
//
// Keys are constructed from explicit code points so the source stays pure
// ASCII: an invisible literal in source is unreviewable and easily mangled
// by editors/gofmt.
//
// Design property: any key containing a Unicode Cf-category (format) rune —
// invisible characters that cannot legitimately appear in an idempotency key —
// MUST be rejected so two keys differing only by an unseen format rune cannot
// diverge into distinct store entries.
func TestIsValidKey_RejectsFormatChars(t *testing.T) {
	cases := []struct {
		name string
		r    rune
	}{
		{"bom U+FEFF", 0xFEFF},
		{"zero-width-space U+200B", 0x200B},
		{"zero-width-joiner U+200D", 0x200D},
		{"soft-hyphen U+00AD", 0x00AD},
		{"left-to-right-mark U+200E", 0x200E},
		{"word-joiner U+2060", 0x2060},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Same defect whether the format rune is a prefix, an interior
			// character, or a suffix — assert all three positions.
			for _, key := range []string{
				string(tc.r) + "order-123",
				"order" + string(tc.r) + "123",
				"order-123" + string(tc.r),
			} {
				if isValidKey(key) {
					t.Errorf("isValidKey(%q) [U+%04X] = true, want false (must reject invisible Cf-category format chars, #3303)", key, tc.r)
				}
			}
		})
	}
}

// TestIsValidKey_RejectsInvalidUTF8 asserts that keys with invalid UTF-8
// byte sequences are rejected. Invalid UTF-8 can cause unpredictable
// behavior in backends that assume valid string encoding.
func TestIsValidKey_RejectsInvalidUTF8(t *testing.T) {
	cases := []struct {
		name string
		key  string
	}{
		{"lone-continuation-byte", "key\x80value"},
		{"overlong-encoding", "key\xc0\x80value"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if isValidKey(tc.key) {
				t.Errorf("isValidKey(%q) = true, want false (must reject invalid UTF-8)", tc.key)
			}
		})
	}
}

// TestHTTPMiddleware_LongKeyRejectedWith400 is the end-to-end regression test
// for an oversized-key rejection. The middleware must return 400 Bad Request for an
// oversized Idempotency-Key header value and must NOT forward the request to
// the wrapped handler or record the key in the store.
//
// Design property: a key longer than maxKeyLen (255 bytes) MUST be rejected
// at the middleware boundary — the store MUST remain empty.
func TestHTTPMiddleware_LongKeyRejectedWith400(t *testing.T) {
	store := NewMemoryStore()
	mw := HTTPMiddleware(store, time.Hour)
	handlerCalled := false
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		handlerCalled = true
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodPost, "/api/test", nil)
	req.Header.Set(HTTPHeader, strings.Repeat("a", 256)) // one byte over the limit
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("oversized key: status=%d want 400", rec.Code)
	}
	if handlerCalled {
		t.Errorf("handler must NOT be called for an oversized key")
	}
	if got := store.Len(); got != 0 {
		t.Errorf("store must remain empty for an oversized key; Len=%d", got)
	}
	// Response must be the documented JSON error shape.
	body := rec.Body.String()
	if !strings.Contains(body, `"error":"invalid idempotency key"`) {
		t.Errorf("body = %q, want JSON with 'invalid idempotency key'", body)
	}
}

// TestHTTPMiddleware_ControlCharKeyRejectedWith400 asserts that the middleware
// returns 400 for a key containing a NUL byte and does NOT store the key.
// A NUL byte in the raw Idempotency-Key could craft a collision with the
// principal-scope separator (uid+"\x00"+key) used by the auth-scoped path.
func TestHTTPMiddleware_ControlCharKeyRejectedWith400(t *testing.T) {
	store := NewMemoryStore()
	mw := HTTPMiddleware(store, time.Hour)
	handlerCalled := false
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		handlerCalled = true
		w.WriteHeader(http.StatusOK)
	}))

	cases := []struct {
		name string
		key  string
	}{
		{"nul-byte", "order\x00inject"},
		{"newline", "order\ninjected-header: value"},
		{"carriage-return", "order\r\ninject"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			handlerCalled = false
			req := httptest.NewRequest(http.MethodPost, "/api/test", nil)
			req.Header.Set(HTTPHeader, tc.key)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			if rec.Code != http.StatusBadRequest {
				t.Errorf("[%s] status=%d want 400", tc.name, rec.Code)
			}
			if handlerCalled {
				t.Errorf("[%s] handler must NOT be called for a control-char key", tc.name)
			}
			if got := store.Len(); got != 0 {
				t.Errorf("[%s] store must remain empty; Len=%d", tc.name, got)
			}
		})
	}
}

// TestHTTPMiddleware_ExactMaxLenKeyAccepted asserts the boundary: a key of
// exactly maxKeyLen (255) bytes is accepted and processed normally.
func TestHTTPMiddleware_ExactMaxLenKeyAccepted(t *testing.T) {
	store := NewMemoryStore()
	mw := HTTPMiddleware(store, time.Hour)
	handlerCalled := false
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		handlerCalled = true
		w.WriteHeader(http.StatusCreated)
	}))

	req := httptest.NewRequest(http.MethodPost, "/api/test", nil)
	req.Header.Set(HTTPHeader, strings.Repeat("b", maxKeyLen)) // exactly at the limit
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Errorf("key at max len: status=%d want 201", rec.Code)
	}
	if !handlerCalled {
		t.Errorf("handler must be called for a key at exactly maxKeyLen")
	}
	if got := store.Len(); got != 1 {
		t.Errorf("store.Len=%d want 1 (key must be recorded)", got)
	}
}

// TestHTTPMiddleware_InvalidKeyResponseHasNosniff asserts that the 400
// response for an invalid key also carries X-Content-Type-Options: nosniff,
// consistent with the other error responses from the middleware.
func TestHTTPMiddleware_InvalidKeyResponseHasNosniff(t *testing.T) {
	store := NewMemoryStore()
	mw := HTTPMiddleware(store, time.Hour)
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodPost, "/api/test", nil)
	req.Header.Set(HTTPHeader, strings.Repeat("a", 256))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	got := rec.Header().Get("X-Content-Type-Options")
	if got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
	}
	ct := rec.Header().Get("Content-Type")
	if ct != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
}

func okHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
}

// TestHTTPMiddleware_NoHeaderPassesThrough asserts the opt-in-per-
// request contract: a request without Idempotency-Key flows
// through the middleware unchanged, no Mark call.
func TestHTTPMiddleware_NoHeaderPassesThrough(t *testing.T) {
	store := NewMemoryStore()
	mw := HTTPMiddleware(store, time.Hour)
	handler := mw(okHandler())

	req := httptest.NewRequest(http.MethodPost, "/foo", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("status: got %d, want 200", rec.Code)
	}
	if got := store.Len(); got != 0 {
		t.Errorf("store should not record without header; Len=%d", got)
	}
}

// TestHTTPMiddleware_FirstCallProceeds asserts the happy path:
// a request with a fresh Idempotency-Key gets passed to the
// wrapped handler.
func TestHTTPMiddleware_FirstCallProceeds(t *testing.T) {
	store := NewMemoryStore()
	mw := HTTPMiddleware(store, time.Hour)
	handlerCalled := false
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		handlerCalled = true
		w.WriteHeader(http.StatusCreated)
	}))

	req := httptest.NewRequest(http.MethodPost, "/foo", nil)
	req.Header.Set(HTTPHeader, "key-abc")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if !handlerCalled {
		t.Errorf("first-call request should reach the wrapped handler")
	}
	if rec.Code != http.StatusCreated {
		t.Errorf("status: got %d, want 201", rec.Code)
	}
	if got := store.Len(); got != 1 {
		t.Errorf("store should record the key after 2xx; Len=%d", got)
	}
}

// TestHTTPMiddleware_LegacyStore_2xxCachedDuplicateReturns409 pins the
// full success path for a custom store WITHOUT TwoPhaseStore: a 2xx
// response permanently records the key for the TTL window; same-key
// retries within TTL receive 409 (no replay). Over the built-in stores
// the duplicate is replayed instead (http_replay_test.go).
func TestHTTPMiddleware_LegacyStore_2xxCachedDuplicateReturns409(t *testing.T) {
	store := newLegacyMarkStore()
	mw := HTTPMiddleware(store, time.Hour)
	handlerCalls := 0
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		handlerCalls++
		w.WriteHeader(http.StatusCreated)
	}))

	for i := range 2 {
		req := httptest.NewRequest(http.MethodPost, "/foo", nil)
		req.Header.Set(HTTPHeader, "dup-key")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		if i == 0 {
			if rec.Code != http.StatusCreated {
				t.Errorf("first call: got %d, want 201", rec.Code)
			}
		} else {
			if rec.Code != http.StatusConflict {
				t.Errorf("duplicate after 2xx: got %d, want 409", rec.Code)
			}
			body := rec.Body.String()
			if !strings.Contains(body, `"error":"duplicate idempotency key"`) {
				t.Errorf("duplicate body: got %q, want JSON with 'duplicate idempotency key'", body)
			}
			if got := rec.Header().Get("Content-Type"); got != "application/json" {
				t.Errorf("duplicate Content-Type: got %q, want application/json", got)
			}
		}
	}
	if handlerCalls != 1 {
		t.Errorf("handler calls: got %d, want 1 (2xx response should cache + dedup)", handlerCalls)
	}
}

// TestHTTPMiddleware_LegacyStore_4xxCachedDuplicateReturns409 pins the
// client-error path for a custom store WITHOUT TwoPhaseStore: a 4xx
// response permanently records the key; same-key retries within TTL
// receive 409. Client sent a bad request; retrying the same bad inputs
// is pointless. Over the built-in stores the recorded 4xx is replayed
// instead.
func TestHTTPMiddleware_LegacyStore_4xxCachedDuplicateReturns409(t *testing.T) {
	store := newLegacyMarkStore()
	mw := HTTPMiddleware(store, time.Hour)
	handlerCalls := 0
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		handlerCalls++
		w.WriteHeader(http.StatusBadRequest)
	}))

	// First call -- handler returns 400.
	req1 := httptest.NewRequest(http.MethodPost, "/foo", nil)
	req1.Header.Set(HTTPHeader, "bad-key")
	rec1 := httptest.NewRecorder()
	handler.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusBadRequest {
		t.Errorf("first call: got %d, want 400", rec1.Code)
	}
	// Key must remain marked (4xx does NOT release).
	if got := store.Len(); got != 1 {
		t.Errorf("store.Len after 4xx: got %d, want 1 (key must stay recorded)", got)
	}

	// Same-key retry -- should receive 409, NOT re-invoke the handler.
	req2 := httptest.NewRequest(http.MethodPost, "/foo", nil)
	req2.Header.Set(HTTPHeader, "bad-key")
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusConflict {
		t.Errorf("retry after 4xx: got %d, want 409", rec2.Code)
	}
	if handlerCalls != 1 {
		t.Errorf("handler calls: got %d, want 1 (4xx should be cached)", handlerCalls)
	}
}

// TestHTTPMiddleware_5xxReleasesKey is the critical regression test for
// a handler that returns 5xx MUST NOT permanently burn the
// idempotency key. The key must be released so the client can retry
// with the same Idempotency-Key within the TTL and the handler will
// re-execute (not receive a 409).
func TestHTTPMiddleware_5xxReleasesKey(t *testing.T) {
	store := NewMemoryStore()
	mw := HTTPMiddleware(store, time.Hour)
	handlerCalls := 0
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		handlerCalls++
		if handlerCalls == 1 {
			// First invocation: simulate a transient 500.
			w.WriteHeader(http.StatusInternalServerError)
		} else {
			// Subsequent invocations: success.
			w.WriteHeader(http.StatusCreated)
		}
	}))

	doRequest := func() int {
		req := asTestUser(httptest.NewRequest(http.MethodPost, "/foo", nil))
		req.Header.Set(HTTPHeader, "retry-key")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Code
	}

	// First call: handler returns 500.
	if got := doRequest(); got != http.StatusInternalServerError {
		t.Errorf("first call: got %d, want 500", got)
	}
	// Key MUST be released -- store should be empty.
	if got := store.Len(); got != 0 {
		t.Errorf("store.Len after 5xx: got %d, want 0 (key must be released)", got)
	}

	// Same-key retry: must reach the handler again, NOT get 409.
	if got := doRequest(); got == http.StatusConflict {
		t.Errorf("retry after 5xx: got 409 (key was burned); key must be released for retry")
	}
	if got := doRequest(); got != http.StatusCreated {
		// After the retry succeeds (2nd handler call = 201), the response
		// is recorded: a third call gets it replayed, without
		// re-running the handler (asserted by the call count below).
		t.Errorf("third call after successful retry: got %d, want the replayed 201 (2xx must be cached)", got)
	}
	if handlerCalls != 2 {
		t.Errorf("handler calls: got %d, want 2 (initial 5xx + one retry; third must be deduped)", handlerCalls)
	}
}

// TestHTTPMiddleware_5xxReleasesKey_AllCodes verifies release for all
// 5xx status codes, not just 500. 502, 503, 504 etc. are transient
// failures that must also release the key.
func TestHTTPMiddleware_5xxReleasesKey_AllCodes(t *testing.T) {
	for _, code5xx := range []int{500, 502, 503, 504} {
		t.Run(http.StatusText(code5xx), func(t *testing.T) {
			store := NewMemoryStore()
			mw := HTTPMiddleware(store, time.Hour)
			handlerCalls := 0
			handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				handlerCalls++
				w.WriteHeader(code5xx)
			}))

			req := httptest.NewRequest(http.MethodPost, "/foo", nil)
			req.Header.Set(HTTPHeader, "key-x")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			if got := rec.Code; got != code5xx {
				t.Errorf("handler status: got %d, want %d", got, code5xx)
			}
			if got := store.Len(); got != 0 {
				t.Errorf("store.Len after %d: got %d, want 0 (key must be released)", code5xx, got)
			}
		})
	}
}

// TestHTTPMiddleware_DistinctKeysIndependent confirms that a
// duplicate on one key doesn't dedup another. Each unique
// Idempotency-Key gets its own first-call pass-through.
func TestHTTPMiddleware_DistinctKeysIndependent(t *testing.T) {
	store := NewMemoryStore()
	mw := HTTPMiddleware(store, time.Hour)
	handlerCalls := 0
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		handlerCalls++
	}))

	for _, key := range []string{"a", "b", "c"} {
		req := httptest.NewRequest(http.MethodPost, "/foo", nil)
		req.Header.Set(HTTPHeader, key)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code == http.StatusConflict {
			t.Errorf("key %q: unexpected 409 on first call", key)
		}
	}
	if handlerCalls != 3 {
		t.Errorf("handler calls: got %d, want 3", handlerCalls)
	}
}

// errStore is a Store whose Mark always returns an error. Used to
// verify the middleware's 500-on-store-error path without needing
// a real failing backend.
type errStore struct{}

func (errStore) Mark(ctx context.Context, key string, ttl time.Duration) (bool, error) {
	return false, errors.New("simulated store failure")
}

// TestHTTPMiddleware_StoreErrorReturns500 asserts that a Store
// failure surfaces as 500 + the documented JSON shape, and the
// wrapped handler is NOT invoked.
func TestHTTPMiddleware_StoreErrorReturns500(t *testing.T) {
	mw := HTTPMiddleware(errStore{}, time.Hour)
	handlerCalled := false
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		handlerCalled = true
	}))

	req := httptest.NewRequest(http.MethodPost, "/foo", nil)
	req.Header.Set(HTTPHeader, "any-key")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Errorf("store error: got %d, want 500", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"error":"idempotency store error"`) {
		t.Errorf("body: got %q, want JSON with 'idempotency store error'", rec.Body.String())
	}
	if handlerCalled {
		t.Errorf("handler should NOT be called when store errors")
	}
}

// TestHTTPMiddleware_RefreshAfterTTL asserts that a duplicate key
// after TTL expiry is treated as a fresh first call. Uses an
// injected clock so the test doesn't depend on real time.
func TestHTTPMiddleware_RefreshAfterTTL(t *testing.T) {
	now := time.Unix(0, 0)
	store := MemoryStoreWithClock(func() time.Time { return now })

	mw := HTTPMiddleware(store, 100*time.Millisecond)
	handlerCalls := 0
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		handlerCalls++
		w.WriteHeader(http.StatusOK)
	}))

	doRequest := func() *httptest.ResponseRecorder {
		req := asTestUser(httptest.NewRequest(http.MethodPost, "/foo", nil))
		req.Header.Set(HTTPHeader, "refresh-key")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	if got := doRequest(); got.Code != http.StatusOK || got.Header().Get(HTTPReplayedHeader) != "" {
		t.Errorf("first call: got %d replayed=%q, expected a fresh pass-through", got.Code, got.Header().Get(HTTPReplayedHeader))
	}
	if got := doRequest(); got.Header().Get(HTTPReplayedHeader) != "true" {
		t.Errorf("duplicate within TTL: got %d without %s, want the replayed response", got.Code, HTTPReplayedHeader)
	}
	now = now.Add(101 * time.Millisecond) // expire
	if got := doRequest(); got.Code != http.StatusOK || got.Header().Get(HTTPReplayedHeader) != "" {
		t.Errorf("after TTL expiry: got %d replayed=%q, expected a fresh first call", got.Code, got.Header().Get(HTTPReplayedHeader))
	}
	if handlerCalls != 2 {
		t.Errorf("handler calls: got %d, want 2 (first + post-expiry)", handlerCalls)
	}
}

// TestHTTPMiddleware_ConcurrentInFlightDeduped asserts the in-flight
// deduplication property: when multiple concurrent requests arrive
// with the same idempotency key, exactly one reaches the handler
// and the rest receive 409. This tests the lock behavior of
// MemoryStore.Mark under concurrent load.
func TestHTTPMiddleware_ConcurrentInFlightDeduped(t *testing.T) {
	store := NewMemoryStore()
	// Use a barrier so all goroutines start simultaneously.
	start := make(chan struct{})
	var handlerCalls atomic.Int32

	mw := HTTPMiddleware(store, time.Hour)
	// Handler writes 201 and records the call.
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		handlerCalls.Add(1)
		w.WriteHeader(http.StatusCreated)
	}))

	const goroutines = 50
	var wg sync.WaitGroup
	wg.Add(goroutines)
	for range goroutines {
		go func() {
			defer wg.Done()
			<-start
			req := httptest.NewRequest(http.MethodPost, "/foo", nil)
			req.Header.Set(HTTPHeader, "concurrent-key")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
		}()
	}
	close(start)
	wg.Wait()

	if got := handlerCalls.Load(); got != 1 {
		t.Errorf("handler calls under concurrent load: got %d, want 1", got)
	}
}

// TestHTTPMiddleware_HandlerNoExplicitWriteHeader covers the case
// where the handler calls Write() without calling WriteHeader() first.
// The capturingResponseWriter must treat that as an implicit 200 and
// correctly keep the key (2xx path, not 5xx release).
func TestHTTPMiddleware_HandlerNoExplicitWriteHeader(t *testing.T) {
	store := NewMemoryStore()
	mw := HTTPMiddleware(store, time.Hour)
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// Deliberately skip WriteHeader -- net/http defaults to 200.
		_, _ = w.Write([]byte("implicit-200"))
	}))

	req := asTestUser(httptest.NewRequest(http.MethodPost, "/foo", nil))
	req.Header.Set(HTTPHeader, "implicit-key")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("status: got %d, want 200", rec.Code)
	}
	// Key must remain recorded (implicit 200 = 2xx = cache).
	if got := store.Len(); got != 1 {
		t.Errorf("store.Len after implicit 200: got %d, want 1 (key must be cached)", got)
	}

	// Same-key retry receives the recorded implicit 200 replayed.
	req2 := asTestUser(httptest.NewRequest(http.MethodPost, "/foo", nil))
	req2.Header.Set(HTTPHeader, "implicit-key")
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)
	assertReplayed(t, rec2, http.StatusOK, "implicit-200")
}

// TestHTTPMiddleware_PanicReleasesKey is the critical regression test
// for a handler that PANICS must be treated like a
// 5xx transient failure: the idempotency key is RELEASED so a same-key
// retry within the TTL re-executes the handler. Before the fix the
// panic unwound past next.ServeHTTP before any WriteHeader, so
// crw.status stayed 0, the release branch never ran, and the key was
// burned for the full TTL — client retries got 409 forever. The fix
// also re-panics so the outer Recover middleware still emits the 500.
func TestHTTPMiddleware_PanicReleasesKey(t *testing.T) {
	store := NewMemoryStore()
	mw := HTTPMiddleware(store, time.Hour)
	handler := mw(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		panic("boom")
	}))

	req := httptest.NewRequest(http.MethodPost, "/foo", nil)
	req.Header.Set(HTTPHeader, "panic-key")
	rec := httptest.NewRecorder()

	// The panic MUST propagate out of the middleware (so the outer
	// Recover middleware can convert it to a 500). Assert that here.
	func() {
		defer func() {
			if r := recover(); r == nil {
				t.Errorf("panic did not propagate; middleware swallowed it (outer Recover would never emit 500)")
			} else if r != "boom" {
				t.Errorf("propagated panic value: got %v, want \"boom\"", r)
			}
		}()
		handler.ServeHTTP(rec, req)
	}()

	// Key MUST be released — a panic is a transient server failure,
	// equivalent to a 5xx. The store must be empty.
	if got := store.Len(); got != 0 {
		t.Errorf("store.Len after panic: got %d, want 0 (key must be released)", got)
	}
}

// TestHTTPMiddleware_PanicThenRetrySucceeds confirms the end-to-end
// retry contract: after a panic releases the key, the same-key retry
// reaches the handler again (not a 409). Composes HTTPMiddleware under
// a Recover-style defer to mirror the real middleware stack where the
// outer Recover converts the re-panic into a 500.
func TestHTTPMiddleware_PanicThenRetrySucceeds(t *testing.T) {
	store := NewMemoryStore()
	mw := HTTPMiddleware(store, time.Hour)
	handlerCalls := 0
	inner := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		handlerCalls++
		if handlerCalls == 1 {
			panic("transient")
		}
		w.WriteHeader(http.StatusCreated)
	}))

	// Outer Recover-style wrapper: converts the re-panic into a 500
	// written to the original ResponseWriter (mirrors middleware.Recover).
	recoverWrap := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				w.WriteHeader(http.StatusInternalServerError)
			}
		}()
		inner.ServeHTTP(w, r)
	})

	doRequest := func() int {
		req := httptest.NewRequest(http.MethodPost, "/foo", nil)
		req.Header.Set(HTTPHeader, "panic-retry-key")
		rec := httptest.NewRecorder()
		recoverWrap.ServeHTTP(rec, req)
		return rec.Code
	}

	// First call panics → outer Recover converts to 500.
	if got := doRequest(); got != http.StatusInternalServerError {
		t.Errorf("first call (panic): got %d, want 500 (outer Recover converts re-panic)", got)
	}
	if got := store.Len(); got != 0 {
		t.Errorf("store.Len after panic: got %d, want 0 (key released for retry)", got)
	}
	// Same-key retry: must reach the handler again, NOT 409.
	if got := doRequest(); got == http.StatusConflict {
		t.Errorf("retry after panic: got 409 (key was burned); panic must release the key")
	}
	if handlerCalls != 2 {
		t.Errorf("handler calls: got %d, want 2 (panic + one successful retry)", handlerCalls)
	}
}

// TestHTTPMiddleware_PreservesFlusher verifies that a handler behind
// HTTPMiddleware can still stream via http.ResponseController (Go 1.20+).
// capturingResponseWriter must expose Unwrap() so ResponseController can
// traverse the wrapper down to the underlying Flusher — without it,
// SSE/WebSocket handlers behind idempotency lose streaming (P3).
func TestHTTPMiddleware_PreservesFlusher(t *testing.T) {
	store := NewMemoryStore()
	mw := HTTPMiddleware(store, time.Hour)

	var flushErr error
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("chunk"))
		// ResponseController.Flush traverses Unwrap to find the Flusher.
		flushErr = http.NewResponseController(w).Flush()
	}))

	req := httptest.NewRequest(http.MethodPost, "/stream", nil)
	req.Header.Set(HTTPHeader, "stream-key")
	rec := httptest.NewRecorder() // httptest.ResponseRecorder implements http.Flusher
	handler.ServeHTTP(rec, req)

	if flushErr != nil {
		t.Errorf("ResponseController.Flush via capturingResponseWriter: got error %v, want nil (Unwrap must expose the Flusher)", flushErr)
	}
	if !rec.Flushed {
		t.Errorf("underlying recorder was not Flushed; Unwrap pass-through failed")
	}
}

// =============================================================================
// HTTPMiddleware nil-Store must panic at construction time
// =============================================================================

// TestHTTPMiddleware_NilStorePanics pins the fail-fast contract for a nil Store:
// passing a nil Store to HTTPMiddleware must panic immediately at call time, not
// defer a nil-dereference panic to the first incoming request. The pattern is
// consistent with uploads.NewHandler which also fails fast on nil Storage.
func TestHTTPMiddleware_NilStorePanics(t *testing.T) {
	didPanic := false
	func() {
		defer func() {
			if r := recover(); r != nil {
				didPanic = true
			}
		}()
		_ = HTTPMiddleware(nil, time.Hour)
	}()
	if !didPanic {
		t.Errorf("HTTPMiddleware(nil, ...) should panic at construction time, not at first request (#2825)")
	}
}

// TestHTTPMiddleware_RetryLater4xxReleasesKey pins this: 408, 425
// and 429 are retry-later statuses, so the key is released and a same-key
// retry re-executes; an ordinary 4xx (400, 422, 409) stays recorded.
func TestHTTPMiddleware_RetryLater4xxReleasesKey(t *testing.T) {
	cases := []struct {
		code        int
		wantRelease bool
	}{
		{http.StatusRequestTimeout, true},
		{http.StatusTooEarly, true},
		{http.StatusTooManyRequests, true},
		{http.StatusBadRequest, false},
		{http.StatusUnprocessableEntity, false},
		{http.StatusConflict, false},
	}
	for _, tc := range cases {
		t.Run(http.StatusText(tc.code), func(t *testing.T) {
			store := NewMemoryStore()
			mw := HTTPMiddleware(store, time.Hour)
			calls := 0
			handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls++
				w.WriteHeader(tc.code)
			}))
			for range 2 {
				req := httptest.NewRequest(http.MethodPost, "/foo", nil)
				req.Header.Set(HTTPHeader, "key-5431")
				handler.ServeHTTP(httptest.NewRecorder(), req)
			}
			wantCalls := 1
			if tc.wantRelease {
				wantCalls = 2
			}
			if calls != wantCalls {
				t.Errorf("handler calls = %d, want %d", calls, wantCalls)
			}
		})
	}
}
