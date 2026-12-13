package intersvcauth

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestTenantFromHTTPHeader_StampsContextOnPresence is the happy path:
// a request with the named header present stamps the tenant ID onto the
// request context so downstream handlers see it via TenantFromContext.
//
// Property: TenantFromHTTPHeader("X-Tenant-ID") + header value "t42"
// → TenantFromContext(r.Context()) == "t42".
func TestTenantFromHTTPHeader_StampsContextOnPresence(t *testing.T) {
	var gotTenantID string
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotTenantID = TenantFromContext(r.Context())
		w.WriteHeader(http.StatusOK)
	})

	handler := TenantFromHTTPHeader("X-Tenant-ID")(inner)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Tenant-ID", "t42")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("status: got %d, want 200", rec.Code)
	}
	if gotTenantID != "t42" {
		t.Errorf("TenantFromContext: got %q, want %q", gotTenantID, "t42")
	}
}

// TestTenantFromHTTPHeader_PassesThroughOnAbsentHeader asserts that when
// the header is absent the inner handler is still called, and
// TenantFromContext returns "" (no tenant claim).
func TestTenantFromHTTPHeader_PassesThroughOnAbsentHeader(t *testing.T) {
	called := false
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		if got := TenantFromContext(r.Context()); got != "" {
			t.Errorf("TenantFromContext: got %q, want empty string (header absent)", got)
		}
		w.WriteHeader(http.StatusOK)
	})

	handler := TenantFromHTTPHeader("X-Tenant-ID")(inner)

	req := httptest.NewRequest(http.MethodGet, "/", nil) // no X-Tenant-ID header
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if !called {
		t.Error("inner handler should be called even when header is absent")
	}
	if rec.Code != http.StatusOK {
		t.Errorf("status: got %d, want 200", rec.Code)
	}
}

// TestTenantFromHTTPHeader_PassesThroughOnEmptyHeaderValue asserts that
// an empty `X-Tenant-ID:` header value is treated as absent — the context
// key is not stamped, and TenantFromContextOK reports ok==false.
//
// This preserves the [WithTenantContext] invariant: an empty tenant ID is
// not stamped so "no claim" is detectable via TenantFromContextOK.
func TestTenantFromHTTPHeader_PassesThroughOnEmptyHeaderValue(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := TenantFromContextOK(r.Context()); ok {
			t.Error("TenantFromContextOK: got ok=true, want false for empty header value")
		}
		w.WriteHeader(http.StatusOK)
	})

	handler := TenantFromHTTPHeader("X-Tenant-ID")(inner)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Tenant-ID", "") // explicit empty value
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("status: got %d, want 200", rec.Code)
	}
}

// TestTenantFromHTTPHeader_CaseInsensitiveHeaderName asserts that the
// middleware works with lowercase header names (HTTP/1.1 headers are
// case-insensitive per RFC 7230; net/http normalises them at the server
// boundary, so both `x-tenant-id` and `X-Tenant-ID` hit the same slot).
func TestTenantFromHTTPHeader_CaseInsensitiveHeaderName(t *testing.T) {
	var gotTenantID string
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotTenantID = TenantFromContext(r.Context())
		w.WriteHeader(http.StatusOK)
	})

	// Build middleware with lowercased name.
	handler := TenantFromHTTPHeader("x-tenant-id")(inner)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	// net/http CanonicalHeaderKey normalises this before storage.
	req.Header.Set("X-Tenant-ID", "org-99")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if gotTenantID != "org-99" {
		t.Errorf("TenantFromContext: got %q, want %q", gotTenantID, "org-99")
	}
}

// TestTenantFromHTTPHeader_DoesNotAffectOtherContextValues asserts that
// the middleware only modifies the tenant context key — other values
// present in the context before the middleware runs are preserved.
func TestTenantFromHTTPHeader_DoesNotAffectOtherContextValues(t *testing.T) {
	// Stamp a caller identity into ctx before the request hits the middleware.
	// (Simulates HTTPMiddleware already running on this request.)
	preCtx := WithTenantContext(httptest.NewRequest(http.MethodGet, "/", nil).Context(), "")
	preCtx = withClaims(preCtx, JWTClaims{Caller: "orders"})

	var (
		gotTenantID string
		gotCaller   string
	)
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotTenantID = TenantFromContext(r.Context())
		gotCaller = CallerFromContext(r.Context())
		w.WriteHeader(http.StatusOK)
	})

	handler := TenantFromHTTPHeader("X-Tenant-ID")(inner)

	req := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(preCtx)
	req.Header.Set("X-Tenant-ID", "acme")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if gotTenantID != "acme" {
		t.Errorf("TenantFromContext: got %q, want %q", gotTenantID, "acme")
	}
	// Caller identity stamped by the pre-existing ctx must survive.
	if gotCaller != "orders" {
		t.Errorf("CallerFromContext: got %q, want %q (must not be cleared by TenantFromHTTPHeader)", gotCaller, "orders")
	}
}

// TestTenantFromHTTPHeader_CannotOverrideVerifiedTenant pins the rule that a
// tenant already in ctx (verified claim) must not be replaced by a
// caller-controlled header; a mismatch is a 403, a match passes.
func TestTenantFromHTTPHeader_CannotOverrideVerifiedTenant(t *testing.T) {
	cases := []struct {
		name       string
		header     string
		wantStatus int
		wantCalled bool
		wantTenant string
	}{
		{"mismatch rejected", "B", http.StatusForbidden, false, ""},
		{"match passes", "A", http.StatusOK, true, "A"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			var got string
			inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				called = true
				got = TenantFromContext(r.Context())
				w.WriteHeader(http.StatusOK)
			})
			ctx := WithTenantContext(httptest.NewRequest(http.MethodGet, "/", nil).Context(), "A")
			req := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx)
			req.Header.Set("X-Tenant-ID", tc.header)
			rec := httptest.NewRecorder()
			TenantFromHTTPHeader("X-Tenant-ID")(inner).ServeHTTP(rec, req)
			if rec.Code != tc.wantStatus {
				t.Errorf("status = %d, want %d", rec.Code, tc.wantStatus)
			}
			if called != tc.wantCalled {
				t.Errorf("inner called = %v, want %v", called, tc.wantCalled)
			}
			if got != tc.wantTenant {
				t.Errorf("tenant = %q, want %q", got, tc.wantTenant)
			}
		})
	}
}
