package idempotency

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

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
// duplicate path (a replay of the completed first response, #5430) never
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
	// authenticated so the record is principal-bound and replayable (#5559).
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
