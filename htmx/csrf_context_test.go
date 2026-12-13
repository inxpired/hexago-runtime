package htmx_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/htmx"
)

// TestCSRFMiddleware_PublishesValidatedTokenToContext pins the publish-to-context contract: once
// CSRFMiddleware accepts a header or form-field token, the downstream handler
// sees it via CSRFTokenFromContext, so a page answered to a native POST can
// re-render its hidden csrf_token field with the live token.
func TestCSRFMiddleware_PublishesValidatedTokenToContext(t *testing.T) {
	cases := []struct {
		name string
		req  func() *http.Request
	}{
		{"header", func() *http.Request {
			r := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader("a=b"))
			r.Header.Set(htmx.HeaderCSRFToken, "tok-5275")
			return r
		}},
		{"form field", func() *http.Request {
			r := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(url.Values{htmx.FormFieldCSRFToken: {"tok-5275"}}.Encode()))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			return r
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var seen string
			h := htmx.CSRFMiddleware("htmx-csrf")(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				seen = htmx.CSRFTokenFromContext(r.Context())
			}))
			r := tc.req()
			r.AddCookie(&http.Cookie{Name: "htmx-csrf", Value: "tok-5275"})
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, r)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", rec.Code)
			}
			if seen != "tok-5275" {
				t.Fatalf("CSRFTokenFromContext after a valid POST = %q, want %q", seen, "tok-5275")
			}
		})
	}
}
