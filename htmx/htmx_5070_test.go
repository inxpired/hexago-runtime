package htmx_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/inxpired/hexago-runtime/htmx"
)

// TestHTMLErrorMiddleware_401KeepsDownstreamHXRedirect guards #5070: when a
// downstream layer (peersession.Gate on a peer service) already answered the
// 401 with its own prefixed HX-Redirect, the outer middleware must keep it
// instead of overwriting it with the literal loginURL.
func TestHTMLErrorMiddleware_401KeepsDownstreamHXRedirect(t *testing.T) {
	mw := htmx.HTMLErrorMiddleware("/auth/login")
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("HX-Redirect", "/identity/auth/login")
		w.WriteHeader(http.StatusUnauthorized)
	})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/widgets", nil)
	req.Header.Set("HX-Request", "true")
	mw(inner).ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("#5070: status = %d, want 200", rec.Code)
	}
	if got := rec.Header().Values("HX-Redirect"); len(got) != 1 || got[0] != "/identity/auth/login" {
		t.Errorf("#5070: HX-Redirect = %q, want exactly [/identity/auth/login] (downstream prefixed login kept)", got)
	}
}
