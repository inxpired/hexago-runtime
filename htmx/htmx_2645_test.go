package htmx_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/htmx"
)

// ─────────────────────── #2645 — HTMLErrorMiddleware ─────────────────────────

// TestHTMLErrorMiddleware_PassThroughNonHtmx guards that direct navigation
// requests (no HX-Request header) pass through untouched regardless of status
// code. HTMLErrorMiddleware must not interfere with full-page error rendering.
func TestHTMLErrorMiddleware_PassThroughNonHtmx(t *testing.T) {
	mw := htmx.HTMLErrorMiddleware("/login")

	for _, code := range []int{http.StatusForbidden, http.StatusNotFound, http.StatusInternalServerError, http.StatusUnauthorized} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, "plain error body", code)
			})
			rec := httptest.NewRecorder()
			req := httptest.NewRequest("GET", "/", nil) // no HX-Request header
			mw(inner).ServeHTTP(rec, req)

			if rec.Code != code {
				t.Errorf("non-htmx request: status = %d, want %d (must pass through)", rec.Code, code)
			}
			// The original body must be forwarded untouched.
			if !strings.Contains(rec.Body.String(), "plain error body") {
				t.Errorf("non-htmx request: body = %q, want original body forwarded", rec.Body.String())
			}
		})
	}
}

// TestHTMLErrorMiddleware_PassThrough2xx guards that 2xx htmx responses are
// forwarded verbatim (headers and body). The middleware must not rewrite
// successful responses.
func TestHTMLErrorMiddleware_PassThrough2xx(t *testing.T) {
	mw := htmx.HTMLErrorMiddleware("/login")
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("HX-Trigger", "listRefreshed")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`<ul><li>item</li></ul>`))
	})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/list", nil)
	req.Header.Set("HX-Request", "true")
	mw(inner).ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("2xx passthrough: status = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "<ul>") {
		t.Errorf("2xx passthrough: body was rewritten; got %q", rec.Body.String())
	}
	if got := rec.Header().Get("HX-Trigger"); got != "listRefreshed" {
		t.Errorf("2xx passthrough: HX-Trigger = %q, want listRefreshed (response header forwarded)", got)
	}
}

// TestHTMLErrorMiddleware_403PassesThroughVerbatim guards the CSRF
// sub-mechanism of issue #2645, updated for the #4243 fix: a 403 from a htmx
// partial request keeps its real status (it is no longer rewritten to 200).
// #2645's original 403→200+fragment behavior destroyed 403 observability for
// CSRF rejects (#4243) and diverged from the generated writeError's
// documented 401+403 carve-out (#2835); the pass-through below restores
// parity while 404/500 (see the tests below) still get the visible-fragment
// treatment for the same reason #2645 introduced it.
//
// Design property: HX-Request: true + 403 → 403 passed through verbatim
// (real status, real body, no HX-Reswap rewrite).
func TestHTMLErrorMiddleware_403PassesThroughVerbatim(t *testing.T) {
	mw := htmx.HTMLErrorMiddleware("/login")
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "csrf: token mismatch", http.StatusForbidden)
	})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/submit", nil)
	req.Header.Set("HX-Request", "true")
	mw(inner).ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Errorf("#4243 CSRF-403: status = %d, want 403 (must pass through)", rec.Code)
	}
	if got := rec.Header().Get("HX-Reswap"); got != "" {
		t.Errorf("#4243 CSRF-403: HX-Reswap = %q, want unset (no fragment rewrite)", got)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "csrf: token mismatch") {
		t.Errorf("#4243 CSRF-403: original error body missing; got: %s", body)
	}
}

// TestHTMLErrorMiddleware_404ToHTMLFragment guards the unmatched-route case
// (issue #2645, 404/500 sub-mechanism): a 404 on a htmx partial must be
// visible to the user as an HTML fragment rather than raw Go plain-text.
func TestHTMLErrorMiddleware_404ToHTMLFragment(t *testing.T) {
	mw := htmx.HTMLErrorMiddleware("/login")
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/no-such-route", nil)
	req.Header.Set("HX-Request", "true")
	mw(inner).ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("#2645 404: status = %d, want 200", rec.Code)
	}
	if got := rec.Header().Get("HX-Reswap"); got != "innerHTML" {
		t.Errorf("#2645 404: HX-Reswap = %q, want innerHTML", got)
	}
}

// TestHTMLErrorMiddleware_500ToHTMLFragment guards the server-error case
// (issue #2645, 500 sub-mechanism).
func TestHTMLErrorMiddleware_500ToHTMLFragment(t *testing.T) {
	mw := htmx.HTMLErrorMiddleware("/login")
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "internal server error", http.StatusInternalServerError)
	})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("HX-Request", "true")
	mw(inner).ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("#2645 500: status = %d, want 200", rec.Code)
	}
	if got := rec.Header().Get("HX-Reswap"); got != "innerHTML" {
		t.Errorf("#2645 500: HX-Reswap = %q, want innerHTML", got)
	}
}

// TestHTMLErrorMiddleware_401ToHXRedirect guards the session-expiry case
// (issue #2645, 401 sub-mechanism): a 401 on a htmx partial must be
// converted to HX-Redirect so the user is sent to the login page rather
// than seeing an inline "unauthenticated" error fragment with no way to log in.
//
// Design property: HX-Request: true + 401 → 200 + HX-Redirect: /login.
// htmx follows HX-Redirect as a full browser navigation.
func TestHTMLErrorMiddleware_401ToHXRedirect(t *testing.T) {
	mw := htmx.HTMLErrorMiddleware("/login")
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
	})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/protected", nil)
	req.Header.Set("HX-Request", "true")
	mw(inner).ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("#2645 401: status = %d, want 200 (htmx must see 2xx to process HX-Redirect)", rec.Code)
	}
	if got := rec.Header().Get("HX-Redirect"); got != "/login" {
		t.Errorf("#2645 401: HX-Redirect = %q, want /login (full-page login navigation)", got)
	}
	// Body must be empty — htmx ignores it on HX-Redirect.
	if body := rec.Body.String(); body != "" {
		t.Errorf("#2645 401: body must be empty on HX-Redirect, got: %q", body)
	}
}

// TestHTMLErrorMiddleware_CustomLoginURL guards that loginURL is honoured.
func TestHTMLErrorMiddleware_CustomLoginURL(t *testing.T) {
	mw := htmx.HTMLErrorMiddleware("/auth/sign-in")
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("HX-Request", "true")
	mw(inner).ServeHTTP(rec, req)

	if got := rec.Header().Get("HX-Redirect"); got != "/auth/sign-in" {
		t.Errorf("#2645 custom loginURL: HX-Redirect = %q, want /auth/sign-in", got)
	}
}
