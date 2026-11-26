package htmx_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/htmx"
)

func serveHX(t *testing.T, inner http.HandlerFunc) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/widgets", nil)
	req.Header.Set("HX-Request", "true")
	htmx.HTMLErrorMiddleware("/auth/login")(inner).ServeHTTP(rec, req)
	return rec
}

// TestHTMLErrorMiddleware_3xxWithLocationBecomesHXRedirect guards #5114: the
// expired-session 302 (and a post-mutation 303) must navigate, not render an
// htmx-error "Found" box.
func TestHTMLErrorMiddleware_3xxWithLocationBecomesHXRedirect(t *testing.T) {
	for _, code := range []int{http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		rec := serveHX(t, func(w http.ResponseWriter, r *http.Request) {
			http.SetCookie(w, &http.Cookie{Name: "flash", Value: "saved"})
			http.Redirect(w, r, "/auth/login?next=%2Fwidgets", code)
		})
		if rec.Code != http.StatusOK {
			t.Errorf("%d: status = %d, want 200 so htmx processes HX-Redirect", code, rec.Code)
		}
		if got := rec.Header().Get("HX-Redirect"); got != "/auth/login?next=%2Fwidgets" {
			t.Errorf("%d: HX-Redirect = %q, want the Location", code, got)
		}
		if rec.Header().Get("Location") != "" {
			t.Errorf("%d: Location must be dropped (XHR would follow it invisibly)", code)
		}
		if strings.Contains(rec.Body.String(), "htmx-error") || strings.Contains(rec.Body.String(), "Found") || rec.Body.Len() != 0 {
			t.Errorf("%d: body must be empty, got %q", code, rec.Body.String())
		}
		if rec.Header().Get("HX-Reswap") != "" {
			t.Errorf("%d: must not set HX-Reswap (not an error rewrite)", code)
		}
		if !strings.Contains(rec.Header().Get("Set-Cookie"), "flash=saved") {
			t.Errorf("%d: Set-Cookie dropped: %q", code, rec.Header().Get("Set-Cookie"))
		}
	}
}

// TestHTMLErrorMiddleware_304PassesThrough guards that a conditional-GET 304
// is not rewritten into an error box.
func TestHTMLErrorMiddleware_304PassesThrough(t *testing.T) {
	rec := serveHX(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("ETag", `"abc"`)
		w.WriteHeader(http.StatusNotModified)
	})
	if rec.Code != http.StatusNotModified {
		t.Errorf("status = %d, want 304 verbatim", rec.Code)
	}
	if rec.Header().Get("ETag") != `"abc"` {
		t.Errorf("ETag not forwarded: %v", rec.Header())
	}
	if rec.Header().Get("HX-Redirect") != "" || rec.Body.Len() != 0 {
		t.Errorf("304 must carry no HX-Redirect/body, got %q / %q", rec.Header().Get("HX-Redirect"), rec.Body.String())
	}
}

// TestHTMLErrorMiddleware_3xxWithoutLocationPassesThrough pins that a 3xx with
// no Location (e.g. 300 Multiple Choices) is neither an error nor a redirect.
func TestHTMLErrorMiddleware_3xxWithoutLocationPassesThrough(t *testing.T) {
	rec := serveHX(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusMultipleChoices)
		_, _ = w.Write([]byte("pick one"))
	})
	if rec.Code != http.StatusMultipleChoices || rec.Body.String() != "pick one" {
		t.Errorf("got %d %q, want 300 verbatim", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("HX-Redirect") != "" {
		t.Error("no Location, so no HX-Redirect")
	}
}

// TestHTMLErrorMiddleware_3xxKeepsDownstreamHXRedirect pins that a redirect
// already carrying HX-Redirect keeps it rather than being overwritten.
func TestHTMLErrorMiddleware_3xxKeepsDownstreamHXRedirect(t *testing.T) {
	rec := serveHX(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("HX-Redirect", "/identity/auth/login")
		w.Header().Set("Location", "/auth/login")
		w.WriteHeader(http.StatusFound)
	})
	if got := rec.Header().Values("HX-Redirect"); len(got) != 1 || got[0] != "/identity/auth/login" {
		t.Errorf("HX-Redirect = %q, want [/identity/auth/login]", got)
	}
}

// TestHTMLErrorMiddleware_ErrorArmStillCoversClientAndServerErrors pins the
// narrowed >=400 arm: 404/422/500 still become the visible error fragment.
func TestHTMLErrorMiddleware_ErrorArmStillCoversClientAndServerErrors(t *testing.T) {
	for _, code := range []int{http.StatusNotFound, http.StatusUnprocessableEntity, http.StatusInternalServerError} {
		rec := serveHX(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) })
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `class="htmx-error"`) {
			t.Errorf("%d: got %d %q, want 200 + htmx-error fragment", code, rec.Code, rec.Body.String())
		}
	}
}
