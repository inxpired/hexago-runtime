package idempotency

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/authn"
)

// TestHTTPMiddleware_PrincipalScoped_CrossUserReplayBlocked asserts the
// User B cannot replay user A's Idempotency-Key.
//
// Design property: when an authenticated user ID is present in ctx
// (stamped via authn.WithUserID), the idempotency store key is prefixed
// with that user ID, so the same raw Idempotency-Key header value
// maps to distinct store entries per principal.
func TestHTTPMiddleware_PrincipalScoped_CrossUserReplayBlocked(t *testing.T) {
	store := NewMemoryStore()
	ttl := time.Hour
	mw := HTTPMiddleware(store, ttl)

	sharedKey := "order-key-xyz"

	// Simulate user A's request: mark the key as processed.
	handlerCallCount := 0
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		handlerCallCount++
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))

	// User A submits the request first.
	reqA := httptest.NewRequest(http.MethodPost, "/orders", nil)
	reqA.Header.Set(HTTPHeader, sharedKey)
	reqA = reqA.WithContext(authn.WithUserID(reqA.Context(), "user-A"))
	rec1 := httptest.NewRecorder()
	handler.ServeHTTP(rec1, reqA)
	if rec1.Code != http.StatusCreated {
		t.Fatalf("user A first request: status=%d want 201", rec1.Code)
	}
	if handlerCallCount != 1 {
		t.Fatalf("user A first request: handler call count = %d, want 1", handlerCallCount)
	}

	// User A retries with the same key — deduped: A's own recorded
	// response is replayed (#5430).
	reqA2 := httptest.NewRequest(http.MethodPost, "/orders", nil)
	reqA2.Header.Set(HTTPHeader, sharedKey)
	reqA2 = reqA2.WithContext(authn.WithUserID(reqA2.Context(), "user-A"))
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, reqA2)
	assertReplayed(t, rec2, http.StatusCreated, `{"ok":true}`)
	if handlerCallCount != 1 {
		t.Errorf("user A retry: handler call count = %d, want 1 (handler must not re-execute)", handlerCallCount)
	}

	// User B sends the SAME Idempotency-Key value — must NOT be blocked.
	// Before the fix, user B would receive 409 because the store saw the
	// same raw key value. After the fix, user B's scoped key is distinct.
	reqB := httptest.NewRequest(http.MethodPost, "/orders", nil)
	reqB.Header.Set(HTTPHeader, sharedKey)
	reqB = reqB.WithContext(authn.WithUserID(reqB.Context(), "user-B"))
	rec3 := httptest.NewRecorder()
	handler.ServeHTTP(rec3, reqB)
	if rec3.Code != http.StatusCreated {
		t.Errorf("user B first request with same key: status=%d want 201 (different principal, must not be blocked)", rec3.Code)
	}
	if got := rec3.Header().Get(HTTPReplayedHeader); got != "" {
		t.Errorf("user B first request was answered from user A's record (%s=%q); a replay must never cross principals", HTTPReplayedHeader, got)
	}
	if handlerCallCount != 2 {
		t.Errorf("user B first request: handler call count = %d, want 2 (handler must execute for user B)", handlerCallCount)
	}

	// User B's key is now recorded — the retry is deduped (replayed).
	reqB2 := httptest.NewRequest(http.MethodPost, "/orders", nil)
	reqB2.Header.Set(HTTPHeader, sharedKey)
	reqB2 = reqB2.WithContext(authn.WithUserID(reqB2.Context(), "user-B"))
	rec4 := httptest.NewRecorder()
	handler.ServeHTTP(rec4, reqB2)
	assertReplayed(t, rec4, http.StatusCreated, `{"ok":true}`)
	if handlerCallCount != 2 {
		t.Errorf("user B retry: handler call count = %d, want 2 (handler must not re-execute)", handlerCallCount)
	}
}

// TestHTTPMiddleware_PrincipalScoped_UnauthenticatedKeepsRawBehavior asserts
// that unauthenticated requests (no user ID in ctx) continue to use the
// raw Idempotency-Key value — no behavioral regression for services that
// don't use auth middleware or for public endpoints. That raw key is
// shared by every anonymous caller, so a completed duplicate is never
// answered with the recorded response: it gets the pre-#5430 409 (#5559).
func TestHTTPMiddleware_PrincipalScoped_UnauthenticatedKeepsRawBehavior(t *testing.T) {
	store := NewMemoryStore()
	ttl := time.Hour
	mw := HTTPMiddleware(store, ttl)

	key := "anon-key-1"
	handlerCalled := 0
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		handlerCalled++
		w.WriteHeader(http.StatusOK)
	}))

	// First unauthenticated request — should proceed.
	req1 := httptest.NewRequest(http.MethodPost, "/foo", nil)
	req1.Header.Set(HTTPHeader, key)
	rec1 := httptest.NewRecorder()
	handler.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("anon first: status=%d want 200", rec1.Code)
	}
	if handlerCalled != 1 {
		t.Fatalf("anon first: handler count=%d want 1", handlerCalled)
	}

	// Second unauthenticated request with same key — deduped with the 409,
	// never a replay: the key is not bound to any principal (#5559).
	req2 := httptest.NewRequest(http.MethodPost, "/foo", nil)
	req2.Header.Set(HTTPHeader, key)
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)
	assertConflict(t, rec2, "duplicate idempotency key")
	if handlerCalled != 1 {
		t.Errorf("anon retry: handler count=%d want 1 (not re-executed)", handlerCalled)
	}
}

// TestHTTPMiddleware_PrincipalScoped_AuthenticatedAndAnonymousDisjoint asserts
// that an authenticated user and an unauthenticated request with the same
// Idempotency-Key value have disjoint store entries — neither blocks the other.
func TestHTTPMiddleware_PrincipalScoped_AuthenticatedAndAnonymousDisjoint(t *testing.T) {
	store := NewMemoryStore()
	ttl := time.Hour
	mw := HTTPMiddleware(store, ttl)

	key := "shared-anon-auth-key"
	calls := 0
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.WriteHeader(http.StatusOK)
	}))

	// Authenticated user marks the key.
	reqAuth := httptest.NewRequest(http.MethodPost, "/foo", nil)
	reqAuth.Header.Set(HTTPHeader, key)
	reqAuth = reqAuth.WithContext(authn.WithUserID(reqAuth.Context(), "user-C"))
	recAuth := httptest.NewRecorder()
	handler.ServeHTTP(recAuth, reqAuth)
	if recAuth.Code != http.StatusOK {
		t.Fatalf("auth request: status=%d want 200", recAuth.Code)
	}

	// Unauthenticated request with same raw key should NOT be blocked.
	reqAnon := httptest.NewRequest(http.MethodPost, "/foo", nil)
	reqAnon.Header.Set(HTTPHeader, key)
	recAnon := httptest.NewRecorder()
	handler.ServeHTTP(recAnon, reqAnon)
	if recAnon.Code != http.StatusOK {
		t.Errorf("anon request after auth mark: status=%d want 200 (disjoint keys)", recAnon.Code)
	}
	if calls != 2 {
		t.Errorf("calls=%d want 2 (both auth and anon should execute)", calls)
	}
}
