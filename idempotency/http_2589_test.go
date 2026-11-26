package idempotency

// Regression tests for #2589: capturingResponseWriter.WriteHeader must
// not latch on 1xx informational codes — only the final (≥200) status
// should be captured so that a subsequent 5xx correctly releases the
// idempotency key rather than caching the failed request as if it
// succeeded.

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// TestCapturingResponseWriter_1xxDoesNotLatch pins the fix for #2589:
// a 1xx informational WriteHeader call must NOT set wroteHeader to true.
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
// for #2589: a handler that sends a 1xx informational header followed by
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
// gets the recorded 200 replayed (#5430), never the 1xx.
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
