package htmx_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/htmx"
)

// csrfFormRequest builds a no-JS form POST (no HX-CSRF-Token header) carrying
// the valid cookie and a csrf_token field, padded with filler bytes.
func csrfFormRequest(pad int) *http.Request {
	form := url.Values{}
	form.Set(htmx.FormFieldCSRFToken, "tok")
	form.Set("filler", strings.Repeat("x", pad))
	req := httptest.NewRequest("POST", "/widgets", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: "csrf", Value: "tok"})
	return req
}

// TestCSRFMiddleware_NoJSOversizeForm413 guards #5426: a no-JS form larger than
// the 1 MiB parse cap carries a valid token, so it must be answered 413 and
// never reach the handler, not misreported as 403 "missing token".
func TestCSRFMiddleware_NoJSOversizeForm413(t *testing.T) {
	called := false
	h := htmx.CSRFMiddleware("csrf")(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, csrfFormRequest(2<<20))

	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("status = %d, want 413 (body over the CSRF form cap)", rec.Code)
	}
	if called {
		t.Error("handler must not run for an over-cap body")
	}
}

// TestCSRFMiddleware_NoJSUnderCapStillPasses pins the unchanged siblings: an
// in-cap form with a valid token passes, a wrong token is a 403 mismatch, and
// an in-cap form without the field is still the 403 missing-token reject.
func TestCSRFMiddleware_NoJSUnderCapStillPasses(t *testing.T) {
	h := htmx.CSRFMiddleware("csrf")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.PostFormValue("filler"); got != "xx" {
			t.Errorf("downstream PostFormValue(filler) = %q, want xx (parsed form must stay readable)", got)
		}
		w.WriteHeader(http.StatusNoContent)
	}))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, csrfFormRequest(2))
	if rec.Code != http.StatusNoContent {
		t.Errorf("valid in-cap form: status = %d, want 204", rec.Code)
	}

	bad := csrfFormRequest(2)
	bad.Header.Set("Cookie", "csrf=other")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, bad)
	if rec.Code != http.StatusForbidden {
		t.Errorf("mismatched token: status = %d, want 403", rec.Code)
	}

	missing := httptest.NewRequest("POST", "/widgets", strings.NewReader("a=b"))
	missing.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	missing.AddCookie(&http.Cookie{Name: "csrf", Value: "tok"})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, missing)
	if rec.Code != http.StatusForbidden {
		t.Errorf("missing field: status = %d, want 403", rec.Code)
	}
}
