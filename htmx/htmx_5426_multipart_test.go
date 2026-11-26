package htmx_test

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/htmx"
)

// multipartCSRFRequest builds a no-JS multipart/form-data POST (no
// HX-CSRF-Token header) with the valid cookie. token "" omits the field.
func multipartCSRFRequest(t *testing.T, token string, pad int) *http.Request {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if token != "" {
		if err := mw.WriteField(htmx.FormFieldCSRFToken, token); err != nil {
			t.Fatal(err)
		}
	}
	if err := mw.WriteField("filler", strings.Repeat("x", pad)); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "/widgets", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.AddCookie(&http.Cookie{Name: "csrf", Value: "tok"})
	return req
}

// TestCSRFMiddleware_NoJSMultipart guards the multipart half of the no-JS
// fallback: ParseForm leaves PostForm non-nil for multipart so PostFormValue
// never parses the body; the middleware must parse it explicitly.
func TestCSRFMiddleware_NoJSMultipart(t *testing.T) {
	called := false
	h := htmx.CSRFMiddleware("csrf")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		if got := r.PostFormValue("filler"); got != "xx" {
			t.Errorf("downstream PostFormValue(filler) = %q, want xx", got)
		}
		w.WriteHeader(http.StatusNoContent)
	}))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, multipartCSRFRequest(t, "tok", 2))
	if rec.Code != http.StatusNoContent || !called {
		t.Errorf("valid multipart token: status = %d called=%v, want 204 + handler", rec.Code, called)
	}

	called = false
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, multipartCSRFRequest(t, "", 2))
	if rec.Code != http.StatusForbidden || called {
		t.Errorf("multipart without token: status = %d called=%v, want 403", rec.Code, called)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, multipartCSRFRequest(t, "wrong", 2))
	if rec.Code != http.StatusForbidden || called {
		t.Errorf("multipart wrong token: status = %d called=%v, want 403", rec.Code, called)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, multipartCSRFRequest(t, "tok", 2<<20))
	if rec.Code != http.StatusRequestEntityTooLarge || called {
		t.Errorf("over-cap multipart: status = %d called=%v, want 413", rec.Code, called)
	}
}
