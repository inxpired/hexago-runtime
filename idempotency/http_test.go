package idempotency

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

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
// the duplicate is replayed instead (#5430, http_replay_test.go).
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
// instead (#5430).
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
// issue #975. A handler that returns 5xx MUST NOT permanently burn the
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
		// is recorded: a third call gets it replayed (#5430), without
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

	// Same-key retry receives the recorded implicit 200 replayed (#5430).
	req2 := asTestUser(httptest.NewRequest(http.MethodPost, "/foo", nil))
	req2.Header.Set(HTTPHeader, "implicit-key")
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)
	assertReplayed(t, rec2, http.StatusOK, "implicit-200")
}

// TestHTTPMiddleware_PanicReleasesKey is the critical regression test
// for issue #1672. A handler that PANICS must be treated like a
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
// SSE/WebSocket handlers behind idempotency lose streaming (#1672 P3).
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
// #2825 — HTTPMiddleware nil-Store must panic at construction time
// =============================================================================

// TestHTTPMiddleware_NilStorePanics pins the fail-fast contract for issue #2825:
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

// TestHTTPMiddleware_RetryLater4xxReleasesKey pins issue #5431: 408, 425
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
