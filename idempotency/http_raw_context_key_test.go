package idempotency

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/authn"
)

// TestHTTPMiddleware_StampsRawKeyNotScopedKey is the regression test for
// issue #2009: HTTPMiddleware must stamp the RAW client key into context,
// not the server-internal uid+"\x00"+rawKey storage composite.
//
// Design property: IdempotencyKeyFromContext returns the original
// Idempotency-Key header value regardless of whether the request is
// authenticated. The scoped key is for storage dedup only; the raw key
// is what propagates across transport boundaries (a receiving service
// scopes independently with its own principal).
func TestHTTPMiddleware_StampsRawKeyNotScopedKey(t *testing.T) {
	const rawKey = "order-12345"
	const uid = "user-abc"

	store := NewMemoryStore()
	mw := HTTPMiddleware(store, time.Hour)

	var gotKey string
	handler := mw(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		gotKey = IdempotencyKeyFromContext(r.Context())
	}))

	req := httptest.NewRequest(http.MethodPost, "/orders", nil)
	req.Header.Set(HTTPHeader, rawKey)
	req = req.WithContext(authn.WithUserID(req.Context(), uid))

	handler.ServeHTTP(httptest.NewRecorder(), req)

	if gotKey != rawKey {
		t.Errorf("context key = %q, want raw key %q (got scoped composite or wrong value)",
			gotKey, rawKey)
	}
}

// TestHTTPMiddleware_ContextKeyContainsNoUserID asserts that the key
// stamped into context does NOT contain the user-ID separator "\x00",
// i.e. the uid+"\x00"+rawKey composite is NOT forwarded downstream.
// Forwarding it would leak PII in plaintext gRPC metadata and cause
// double-prefixing on the receiving service.
func TestHTTPMiddleware_ContextKeyContainsNoUserID(t *testing.T) {
	const rawKey = "payment-key-789"
	const uid = "user-xyz"

	store := NewMemoryStore()
	mw := HTTPMiddleware(store, time.Hour)

	var gotKey string
	handler := mw(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		gotKey = IdempotencyKeyFromContext(r.Context())
	}))

	req := httptest.NewRequest(http.MethodPost, "/pay", nil)
	req.Header.Set(HTTPHeader, rawKey)
	req = req.WithContext(authn.WithUserID(req.Context(), uid))

	handler.ServeHTTP(httptest.NewRecorder(), req)

	if strings.Contains(gotKey, "\x00") {
		t.Errorf("context key %q contains null-byte separator: user-ID is leaking into context key", gotKey)
	}
	if strings.Contains(gotKey, uid) {
		t.Errorf("context key %q contains uid %q: user-ID must not be in the context key", gotKey, uid)
	}
}

// TestHTTPMiddleware_ScopedDedup_RawKeyInContext asserts that principal
// scoping still provides per-user dedup (store uses scoped key) while
// context carries the raw key for cross-transport propagation.
//
// The sub-tests verify the full invariant:
//  1. Authenticated user A: first call executes; context gets rawKey.
//  2. Authenticated user A: duplicate call deduped (replayed, handler not run);
//     proves scoping works.
//  3. Authenticated user B with same rawKey: first call executes (different principal);
//     context gets rawKey (not prefixed with B's UID).
func TestHTTPMiddleware_ScopedDedup_RawKeyInContext(t *testing.T) {
	const rawKey = "shared-raw-key"

	store := NewMemoryStore()
	mw := HTTPMiddleware(store, time.Hour)

	type outcome struct {
		status int
		ctxKey string
	}
	var outcomes []outcome

	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		outcomes = append(outcomes, outcome{
			status: http.StatusOK,
			ctxKey: IdempotencyKeyFromContext(r.Context()),
		})
		w.WriteHeader(http.StatusOK)
	}))

	runReq := func(uid string) int {
		req := httptest.NewRequest(http.MethodPost, "/op", nil)
		req.Header.Set(HTTPHeader, rawKey)
		if uid != "" {
			req = req.WithContext(authn.WithUserID(req.Context(), uid))
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Code
	}

	// user-A first call: handler fires.
	if code := runReq("user-A"); code != http.StatusOK {
		t.Fatalf("user-A first: status=%d want 200", code)
	}
	if len(outcomes) != 1 || outcomes[0].ctxKey != rawKey {
		t.Fatalf("user-A first: context key = %q, want %q; outcomes=%v", func() string {
			if len(outcomes) > 0 {
				return outcomes[0].ctxKey
			}
			return "<no call>"
		}(), rawKey, outcomes)
	}

	// user-A duplicate: deduped — the handler does not run again (the
	// recorded 200 is replayed, #5430; the call count below pins it).
	if code := runReq("user-A"); code != http.StatusOK {
		t.Errorf("user-A duplicate: status=%d want the replayed 200", code)
	}
	if len(outcomes) != 1 {
		t.Errorf("user-A duplicate re-ran the handler: %d invocations, want 1", len(outcomes))
	}

	// user-B same raw key: should execute (different scoped store key).
	if code := runReq("user-B"); code != http.StatusOK {
		t.Fatalf("user-B first: status=%d want 200 (different principal)", code)
	}
	if len(outcomes) != 2 {
		t.Fatalf("expected 2 handler invocations (A-first + B-first), got %d", len(outcomes))
	}
	if outcomes[1].ctxKey != rawKey {
		t.Errorf("user-B context key = %q, want raw key %q", outcomes[1].ctxKey, rawKey)
	}
	if strings.Contains(outcomes[1].ctxKey, "user-B") {
		t.Errorf("user-B context key %q contains UID: raw key must not include the principal", outcomes[1].ctxKey)
	}
}
