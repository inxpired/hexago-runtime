package idempotency

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestWriteJSONError_SetsNosniffHeader asserts that writeJSONError sets
// X-Content-Type-Options: nosniff alongside Content-Type: application/json.
// Without nosniff, browsers may sniff the JSON body as HTML and execute
// embedded script content — a stored-XSS vector on error responses.
//
// RED before fix: header absent, assertion fails.
// GREEN after fix: writeJSONError sets the header explicitly.
func TestWriteJSONError_SetsNosniffHeader(t *testing.T) {
	rec := httptest.NewRecorder()
	writeJSONError(rec, http.StatusConflict, "test error")

	got := rec.Header().Get("X-Content-Type-Options")
	if got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want %q", got, "nosniff")
	}
	ct := rec.Header().Get("Content-Type")
	if ct != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	if rec.Code != http.StatusConflict {
		t.Errorf("status = %d, want 409", rec.Code)
	}
}

// TestHTTPMiddleware_ConflictResponseHasNosniff asserts that the
// X-Content-Type-Options: nosniff header is present on the 409
// conflict response emitted by the middleware for a duplicate key — here
// the key reused for a different request by the same authenticated user
// (#5430: a same-request retry of a completed, principal-bound key is
// replayed rather than answered with 409).
func TestHTTPMiddleware_ConflictResponseHasNosniff(t *testing.T) {
	store := NewMemoryStore()
	ttl := time.Hour
	mw := HTTPMiddleware(store, ttl)
	key := "nosniff-conflict-key"

	// First request: store the key as completed.
	firstHandler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	req1 := asTestUser(httptest.NewRequest(http.MethodPost, "/api/test", nil))
	req1.Header.Set("Idempotency-Key", key)
	rec1 := httptest.NewRecorder()
	firstHandler.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("first request: status=%d", rec1.Code)
	}

	// Same key on another endpoint: should get 409 with nosniff.
	req2 := asTestUser(httptest.NewRequest(http.MethodPost, "/api/other", nil))
	req2.Header.Set("Idempotency-Key", key)
	rec2 := httptest.NewRecorder()
	firstHandler.ServeHTTP(rec2, req2)

	if rec2.Code != http.StatusConflict || !strings.Contains(rec2.Body.String(), "different request") {
		t.Fatalf("second request: status=%d body=%q want the 409 for a different request", rec2.Code, rec2.Body.String())
	}
	got := rec2.Header().Get("X-Content-Type-Options")
	if got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
	}
}

// TestHTTPMiddleware_StoreErrorResponseHasNosniff asserts that the
// X-Content-Type-Options: nosniff header is present on 500 store-error
// responses too (the other writeJSONError call site in HTTPMiddleware).
func TestHTTPMiddleware_StoreErrorResponseHasNosniff(t *testing.T) {
	store := &failStore{}
	mw := HTTPMiddleware(store, time.Hour)
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest(http.MethodPost, "/api/test", nil)
	req.Header.Set("Idempotency-Key", "some-key")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status=%d want 500", rec.Code)
	}
	got := rec.Header().Get("X-Content-Type-Options")
	if got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
	}
}

// failStore is a Store that always returns an error from Mark.
type failStore struct{}

func (f *failStore) Mark(ctx context.Context, key string, ttl time.Duration) (bool, error) {
	return false, errStoreAlwaysFails
}

var errStoreAlwaysFails = &storeFailError{}

type storeFailError struct{}

func (e *storeFailError) Error() string { return "store always fails" }

// TestWriteJSONError_SafeEncoding is the RED-before-GREEN test for issue
// #2441 (idem-http-02). Before the fix, writeJSONError built the JSON body via
// raw string concatenation: `{"error":"` + msg + `"}`. A message containing a
// double-quote or backslash would produce syntactically invalid (or injected)
// JSON — for example, msg=`the "real" error` produces:
//
//	{"error":"the "real" error"}   ← invalid JSON (unescaped quotes)
//
// Design property: writeJSONError must always produce valid JSON regardless of
// the msg content. The fix uses json.Marshal to encode the string value.
//
// RED before fix: json.Unmarshal fails on a msg with embedded quotes.
// GREEN after fix: the output is valid JSON with the message properly escaped.
func TestWriteJSONError_SafeEncoding(t *testing.T) {
	cases := []struct {
		name string
		msg  string
	}{
		{"plain", "idempotency store error"},
		{"double-quote", `the "real" error`},
		{"backslash", `path\to\something`},
		{"both", `failed: "foo\bar"`},
		{"newline", "error: detail"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			writeJSONError(rec, http.StatusConflict, tc.msg)

			body := rec.Body.Bytes()
			// Body MUST be valid JSON.
			var out map[string]any
			if err := json.Unmarshal(body, &out); err != nil {
				t.Fatalf("writeJSONError(%q): body %q is not valid JSON: %v", tc.msg, body, err)
			}
			// The "error" field must equal the original message (no injection).
			got, ok := out["error"].(string)
			if !ok {
				t.Fatalf("writeJSONError(%q): body missing 'error' string field: %v", tc.msg, out)
			}
			if got != tc.msg {
				t.Errorf("writeJSONError(%q): error field = %q, want %q", tc.msg, got, tc.msg)
			}
		})
	}
}
