package htmx_test

import (
	"bytes"
	"context"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/inxpired/hexago-runtime/htmx"
	"github.com/inxpired/hexago-runtime/view"
)

// readBodyThroughLimit runs body through MaxBodyBytesMiddleware(limit) and
// returns what the downstream handler read, its read error, and whether
// BodyLimitExceeded reported over-limit.
func readBodyThroughLimit(t *testing.T, limit int64, body io.Reader) (got []byte, exceeded bool, readErr error) {
	t.Helper()
	h := htmx.MaxBodyBytesMiddleware(limit)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got, readErr = io.ReadAll(r.Body)
		exceeded = htmx.BodyLimitExceeded(r.Context())
	}))
	req := httptest.NewRequest("POST", "/x", body).WithContext(context.Background())
	h.ServeHTTP(httptest.NewRecorder(), req)
	return got, exceeded, readErr
}

// TestBodyLimitTracker_ExactLimitIsNotExceeded guards the exact-limit boundary: a body of exactly
// limit bytes, delivered one byte per Read (the chunked shape), reaches a
// natural EOF and must not be flagged over-limit; limit+1 bytes must be.
func TestBodyLimitTracker_ExactLimitIsNotExceeded(t *testing.T) {
	const limit = 16
	exact := strings.Repeat("a", limit)

	for name, wrap := range map[string]func(io.Reader) io.Reader{
		"whole":     func(r io.Reader) io.Reader { return r },
		"one-byte":  iotest.OneByteReader,
		"data+eof":  iotest.DataErrReader,
		"half-read": iotest.HalfReader,
	} {
		t.Run("exact/"+name, func(t *testing.T) {
			got, exceeded, err := readBodyThroughLimit(t, limit, wrap(strings.NewReader(exact)))
			if err != nil {
				t.Fatalf("read error = %v, want nil (exactly-limit body is within the limit)", err)
			}
			if exceeded {
				t.Errorf("BodyLimitExceeded = true for a body of exactly %d bytes", limit)
			}
			if string(got) != exact {
				t.Errorf("read %d bytes, want %d", len(got), limit)
			}
		})
		t.Run("over/"+name, func(t *testing.T) {
			got, exceeded, err := readBodyThroughLimit(t, limit, wrap(strings.NewReader(exact+"b")))
			if err == nil {
				t.Fatalf("read error = nil, want MaxBytesError for limit+1 bytes")
			}
			if !exceeded {
				t.Errorf("BodyLimitExceeded = false for a body of %d bytes", limit+1)
			}
			if len(got) > limit {
				t.Errorf("delivered %d bytes, must not exceed the limit %d", len(got), limit)
			}
		})
	}
}

// TestCSRFIssueMiddlewareWithOpts_InvalidCIDRPanics guards the invalid-CIDR panic: an invalid
// TrustedProxyCIDRs entry must fail loudly at wire time, never be dropped
// (which would leave an empty list that trusts X-Forwarded-Proto from anyone).
func TestCSRFIssueMiddlewareWithOpts_InvalidCIDRPanics(t *testing.T) {
	cases := map[string][]string{
		"all invalid":        {"10.0.0/8"},
		"one of several bad": {"127.0.0.1/32", "not-a-cidr", "10.0.0.0/8"},
		"bare ip":            {"10.0.0.1"},
	}
	for name, cidrs := range cases {
		t.Run(name, func(t *testing.T) {
			defer func() {
				r := recover()
				msg, ok := r.(string)
				if !ok {
					t.Errorf("expected a string panic for an invalid CIDR entry, got %v", r)
					return
				}
				if !strings.Contains(msg, "TrustedProxyCIDRs") {
					t.Errorf("panic message %q should name TrustedProxyCIDRs", msg)
				}
			}()
			_ = htmx.CSRFIssueMiddlewareWithOpts("csrf", htmx.CSRFIssueOpts{TrustedProxyCIDRs: cidrs})
		})
	}
}

// TestCSRFIssueMiddlewareWithOpts_ValidAndEmptyDoNotPanic pins that the
// existing valid and empty configurations still wire cleanly.
func TestCSRFIssueMiddlewareWithOpts_ValidAndEmptyDoNotPanic(t *testing.T) {
	_ = htmx.CSRFIssueMiddlewareWithOpts("csrf", htmx.CSRFIssueOpts{})
	_ = htmx.CSRFIssueMiddlewareWithOpts("csrf", htmx.CSRFIssueOpts{TrustedProxyCIDRs: []string{"127.0.0.1/32", "::1/128", "10.0.0.0/8"}})
}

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

// TestCSRFMiddleware_NoJSOversizeForm413 guards the no-JS oversize case: a no-JS form larger than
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

func serveHX(t *testing.T, inner http.HandlerFunc) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/widgets", nil)
	req.Header.Set("HX-Request", "true")
	htmx.HTMLErrorMiddleware("/auth/login")(inner).ServeHTTP(rec, req)
	return rec
}

// TestHTMLErrorMiddleware_3xxWithLocationBecomesHXRedirect guards the redirect case: the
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

// TestHTMLErrorMiddleware_401KeepsDownstreamHXRedirect guards the downstream-redirect case: when a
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

// ─────────────────────── HTMLErrorMiddleware ─────────────────────────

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
// sub-mechanism, updated for the 403 pass-through fix: a 403 from a htmx
// partial request keeps its real status (it is no longer rewritten to 200).
// The original 403→200+fragment behavior destroyed 403 observability for
// CSRF rejects and diverged from the generated writeError's
// documented 401+403 carve-out; the pass-through below restores
// parity while 404/500 (see the tests below) still get the visible-fragment
// treatment for the same reason the rewrite was introduced.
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
// (404/500 sub-mechanism): a 404 on a htmx partial must be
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
// (500 sub-mechanism).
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
// (401 sub-mechanism): a 401 on a htmx partial must be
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

// TestIsPartial_HistoryRestoreIsNotPartial guards the history-restore case: htmx re-GETs the URL
// with HX-Request AND HX-History-Restore-Request on a history cache miss and
// expects a full document, so IsPartial must report false for it.
func TestIsPartial_HistoryRestoreIsNotPartial(t *testing.T) {
	cases := []struct {
		name    string
		headers map[string]string
		want    bool
	}{
		{"plain navigation", nil, false},
		{"htmx xhr", map[string]string{htmx.HeaderRequest: "true"}, true},
		{"history restore", map[string]string{htmx.HeaderRequest: "true", htmx.HeaderHistoryRestoreRequest: "true"}, false},
		{"history restore header only", map[string]string{htmx.HeaderHistoryRestoreRequest: "true"}, false},
		{"restore header not true", map[string]string{htmx.HeaderRequest: "true", htmx.HeaderHistoryRestoreRequest: "false"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/widgets/42", nil)
			for k, v := range tc.headers {
				r.Header.Set(k, v)
			}
			if got := htmx.IsPartial(r); got != tc.want {
				t.Errorf("IsPartial = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestRenderListResponse_HistoryRestoreRendersFullPage guards the history-restore
// consequence: the shared render shim must answer a history-restore re-GET
// with the full page, not the fragment.
func TestRenderListResponse_HistoryRestoreRendersFullPage(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/foos", nil)
	req.Header.Set(htmx.HeaderRequest, "true")
	req.Header.Set(htmx.HeaderHistoryRestoreRequest, "true")
	rend := &stubRenderer{pageBody: "<!doctype html><body>page</body>", fragmentBody: "<div>fragment</div>"}

	htmx.RenderListResponse(rec, req, rend,
		func() view.Node { return view.Fragment{ID: "frag"} },
		func() view.Node { return view.Page{Title: "Foos"} },
		func(http.ResponseWriter, error) { t.Fatalf("onErr should not be called") })

	if rend.pageCalls != 1 || rend.fragmentCalls != 0 {
		t.Fatalf("page/fragment calls = %d/%d, want 1/0", rend.pageCalls, rend.fragmentCalls)
	}
	if got := rec.Body.String(); got != "<!doctype html><body>page</body>" {
		t.Fatalf("body = %q, want the full page", got)
	}
}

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

func TestIsPartial(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	if htmx.IsPartial(r) {
		t.Fatal("expected non-htmx request to be full page")
	}
	r.Header.Set("HX-Request", "true")
	if !htmx.IsPartial(r) {
		t.Fatal("expected HX-Request: true to mark partial")
	}
}

func TestTriggerAppends(t *testing.T) {
	w := httptest.NewRecorder()
	htmx.Trigger(w, "a")
	htmx.Trigger(w, "b")
	if got := w.Header().Get("HX-Trigger"); got != "a, b" {
		t.Fatalf("HX-Trigger = %q, want %q", got, "a, b")
	}
}

func TestRedirectRefresh(t *testing.T) {
	w := httptest.NewRecorder()
	htmx.Redirect(w, "/next")
	if got := w.Header().Get("HX-Redirect"); got != "/next" {
		t.Fatalf("HX-Redirect = %q", got)
	}
	w2 := httptest.NewRecorder()
	htmx.Refresh(w2)
	if got := w2.Header().Get("HX-Refresh"); got != "true" {
		t.Fatalf("HX-Refresh = %q", got)
	}
}

func TestCSRFMiddleware(t *testing.T) {
	mw := htmx.CSRFMiddleware("csrf")
	ok := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	// Safe method passes without token.
	w := httptest.NewRecorder()
	mw(http.NotFoundHandler()).ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("GET should pass through, got %d", w.Code)
	}

	// POST without cookie → 403
	w = httptest.NewRecorder()
	ok.ServeHTTP(w, httptest.NewRequest("POST", "/", nil))
	if w.Code != http.StatusForbidden {
		t.Fatalf("POST without cookie = %d, want 403", w.Code)
	}

	// POST with matching cookie + header → 204
	w = httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/", nil)
	r.AddCookie(&http.Cookie{Name: "csrf", Value: "tok"})
	r.Header.Set("HX-CSRF-Token", "tok")
	ok.ServeHTTP(w, r)
	if w.Code != http.StatusNoContent {
		t.Fatalf("POST with matching token = %d, want 204", w.Code)
	}

	// Mismatch → 403
	w = httptest.NewRecorder()
	r = httptest.NewRequest("POST", "/", nil)
	r.AddCookie(&http.Cookie{Name: "csrf", Value: "tok"})
	r.Header.Set("HX-CSRF-Token", "other")
	ok.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("POST with mismatched token = %d, want 403", w.Code)
	}
}

// TestCSRFMiddleware_ConstantTimeCompare verifies the constant-time comparison
// contract for the CSRF token check: a valid token passes, an
// invalid token fails, and an empty header is rejected before the compare
// (guarding against a zero-length match in ConstantTimeCompare).
func TestCSRFMiddleware_ConstantTimeCompare(t *testing.T) {
	mw := htmx.CSRFMiddleware("csrf")
	ok := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	// Valid token: cookie + matching header → 204.
	t.Run("valid token → 204", func(t *testing.T) {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/", nil)
		r.AddCookie(&http.Cookie{Name: "csrf", Value: "validtoken"})
		r.Header.Set("HX-CSRF-Token", "validtoken")
		ok.ServeHTTP(w, r)
		if w.Code != http.StatusNoContent {
			t.Fatalf("valid token: got %d, want 204", w.Code)
		}
	})

	// Invalid (mismatched) token → 403.
	t.Run("mismatched token → 403", func(t *testing.T) {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/", nil)
		r.AddCookie(&http.Cookie{Name: "csrf", Value: "validtoken"})
		r.Header.Set("HX-CSRF-Token", "wrongtoken")
		ok.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Fatalf("mismatched token: got %d, want 403", w.Code)
		}
	})

	// Empty header token: must be rejected before ConstantTimeCompare
	// (empty slice always "matches" a length-0 slice — guard is non-negotiable).
	t.Run("empty header token → 403", func(t *testing.T) {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/", nil)
		r.AddCookie(&http.Cookie{Name: "csrf", Value: "validtoken"})
		// Deliberately omit the HX-CSRF-Token header.
		ok.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Fatalf("empty header: got %d, want 403", w.Code)
		}
	})
}

// TestCSRFMiddleware_AcceptsFormField pins the no-JS double-submit fallback
// when the HX-CSRF-Token header is absent, CSRFMiddleware accepts the
// token from the csrf_token form field of a native (no-JS) POST. This is what
// lets a JavaScript-disabled user authenticate — the login/register pages
// render the token as a hidden input matching the htmx-csrf cookie.
func TestCSRFMiddleware_AcceptsFormField(t *testing.T) {
	var reached bool
	mw := htmx.CSRFMiddleware("csrf")
	ok := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The handler must still see the parsed form (the middleware's
		// PostFormValue parse is cached on r).
		if got := r.FormValue("email"); got != "a@b.com" {
			t.Errorf("handler r.FormValue(email) = %q, want a@b.com (form must survive middleware parse)", got)
		}
		reached = true
		w.WriteHeader(http.StatusNoContent)
	}))

	t.Run("matching form-field token, no header → 204", func(t *testing.T) {
		reached = false
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/", strings.NewReader("email=a@b.com&csrf_token=tok"))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(&http.Cookie{Name: "csrf", Value: "tok"})
		ok.ServeHTTP(w, r)
		if w.Code != http.StatusNoContent {
			t.Fatalf("form-field token: got %d, want 204", w.Code)
		}
		if !reached {
			t.Fatal("handler not reached on valid form-field token")
		}
	})

	t.Run("mismatched form-field token → 403", func(t *testing.T) {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/", strings.NewReader("csrf_token=wrong"))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(&http.Cookie{Name: "csrf", Value: "tok"})
		ok.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Fatalf("mismatched form-field token: got %d, want 403", w.Code)
		}
	})

	t.Run("no header and no form field → 403", func(t *testing.T) {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/", strings.NewReader("email=a@b.com"))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(&http.Cookie{Name: "csrf", Value: "tok"})
		ok.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Fatalf("no token anywhere: got %d, want 403", w.Code)
		}
	})

	t.Run("header still preferred over form field", func(t *testing.T) {
		// Header present + valid; form field absent. Body must NOT be parsed
		// on the header hot path.
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/", strings.NewReader("email=a@b.com&csrf_token=tok"))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("HX-CSRF-Token", "tok")
		r.AddCookie(&http.Cookie{Name: "csrf", Value: "tok"})
		ok.ServeHTTP(w, r)
		if w.Code != http.StatusNoContent {
			t.Fatalf("header token: got %d, want 204", w.Code)
		}
	})
}

// TestCSRFIssueMiddleware_ExposesTokenInContext pins the token-in-context contract: CSRFIssueMiddleware
// stashes the active double-submit token in the request context so a downstream
// page handler can render it into a hidden form field that matches the cookie.
// Both the freshly-minted case and the existing-cookie case must expose a
// token equal to the cookie value.
func TestCSRFIssueMiddleware_ExposesTokenInContext(t *testing.T) {
	t.Run("minted token matches cookie", func(t *testing.T) {
		var ctxTok string
		h := htmx.CSRFIssueMiddleware("csrf")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctxTok = htmx.CSRFTokenFromContext(r.Context())
		}))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
		var cookieTok string
		for _, c := range w.Result().Cookies() {
			if c.Name == "csrf" {
				cookieTok = c.Value
			}
		}
		if cookieTok == "" {
			t.Fatal("no csrf cookie minted on GET")
		}
		if ctxTok != cookieTok {
			t.Fatalf("context token %q != cookie token %q (#1841): hidden form field would not match", ctxTok, cookieTok)
		}
	})

	t.Run("existing cookie value exposed", func(t *testing.T) {
		var ctxTok string
		h := htmx.CSRFIssueMiddleware("csrf")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctxTok = htmx.CSRFTokenFromContext(r.Context())
		}))
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "/", nil)
		r.AddCookie(&http.Cookie{Name: "csrf", Value: "existing-token"})
		h.ServeHTTP(w, r)
		if ctxTok != "existing-token" {
			t.Fatalf("context token = %q, want existing-token (repeat GET reuse, #1841)", ctxTok)
		}
	})
}

// headerCommitDetector wraps http.ResponseWriter and panics if any header is
// set after WriteHeader is called — mirroring the real net/http contract that
// httptest.Recorder does not enforce (Recorder still accepts header mutations
// post-WriteHeader). This lets unit tests catch the header-after-WriteHeader pattern without
// needing a full round-trip through net/http.
type headerCommitDetector struct {
	http.ResponseWriter
	committed bool
}

func (d *headerCommitDetector) Header() http.Header {
	if d.committed {
		// Real net/http drops mutations silently; we panic to make tests
		// deterministically red rather than relying on the caller to notice
		// the absence of the header.
		panic("Header() called after WriteHeader — header mutation will be dropped")
	}
	return d.ResponseWriter.Header()
}

func (d *headerCommitDetector) WriteHeader(code int) {
	d.committed = true
	d.ResponseWriter.WriteHeader(code)
}

// TestTriggerAfterRedirect is a regression test: Redirect used to
// call WriteHeader(200) which committed the response headers so a subsequent
// Trigger call's HX-Trigger header was silently dropped. After the fix,
// Redirect no longer calls WriteHeader so Trigger can still set headers.
func TestTriggerAfterRedirect(t *testing.T) {
	rec := httptest.NewRecorder()
	w := &headerCommitDetector{ResponseWriter: rec}

	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("Trigger after Redirect caused a header mutation after WriteHeader (#2004): %v", r)
		}
	}()

	htmx.Redirect(w, "/next")
	htmx.Trigger(w, "reload")

	if got := rec.Header().Get("HX-Trigger"); got != "reload" {
		t.Fatalf("HX-Trigger after Redirect = %q, want %q (#2004)", got, "reload")
	}
	if got := rec.Header().Get("HX-Redirect"); got != "/next" {
		t.Fatalf("HX-Redirect = %q, want /next", got)
	}
}

// TestTriggerAfterRefresh is a regression test: Refresh used to
// call WriteHeader(200) which committed the response headers so a subsequent
// Trigger call's HX-Trigger header was silently dropped.
func TestTriggerAfterRefresh(t *testing.T) {
	rec := httptest.NewRecorder()
	w := &headerCommitDetector{ResponseWriter: rec}

	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("Trigger after Refresh caused a header mutation after WriteHeader (#2004): %v", r)
		}
	}()

	htmx.Refresh(w)
	htmx.Trigger(w, "reload")

	if got := rec.Header().Get("HX-Trigger"); got != "reload" {
		t.Fatalf("HX-Trigger after Refresh = %q, want %q (#2004)", got, "reload")
	}
	if got := rec.Header().Get("HX-Refresh"); got != "true" {
		t.Fatalf("HX-Refresh = %q, want true", got)
	}
}

// TestCSRFConfigScript_RegexpEscapesCookieName is a regression test for
// cookieName is embedded in a JS new RegExp(...) literal. Without
// regex-metacharacter escaping a cookie name like "my.session+v2" corrupts
// the pattern (a dot matches any char, a plus quantifies the previous). The
// helper must escape all JS regex metacharacters before embedding.
//
// The expected embedded form is the JS string literal that appears in the
// emitted <script> source. Because the cookie name is embedded inside a
// single-quoted JS string literal, every regex escape backslash is itself
// backslash-escaped: a JS RegExp dot-escape becomes \. in the regex, which
// in a JS single-quoted string literal is written as \\. — so the emitted
// source contains two backslashes for each escaped metacharacter.
// For example, "my.session" → regex \. → JS literal \\. → emitted: c('my\\.session')
func TestCSRFConfigScript_RegexpEscapesCookieName(t *testing.T) {
	// wantEscaped is what we expect to find verbatim in the emitted script source
	// (two backslashes in the Go string = two actual backslash bytes in the
	// script, which is the correct JS single-quoted-string encoding of \<meta>).
	cases := []struct {
		name        string
		cookieName  string
		wantEscaped string
	}{
		{"dot", "my.session", `my\\.session`},
		{"plus", "tok+v2", `tok\\+v2`},
		{"parens", "tok(v2)", `tok\\(v2\\)`},
		{"caret", "^tok", `\\^tok`},
		{"dollar", "tok$", `tok\\$`},
		{"pipe", "a|b", `a\\|b`},
		{"question", "tok?", `tok\\?`},
		{"star", "tok*", `tok\\*`},
		{"braces", "tok{2}", `tok\\{2\\}`},
		{"brackets", "tok[1]", `tok\\[1\\]`},
		{"backslash", `tok\v2`, `tok\\\\v2`},
		{"complex", "my.session+v2", `my\\.session\\+v2`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			script := htmx.CSRFConfigScript(tc.cookieName)
			if !strings.Contains(script, tc.wantEscaped) {
				t.Errorf("cookie name %q: script does not contain escaped form %q (#2005)\nscript: %s", tc.cookieName, tc.wantEscaped, script)
			}
		})
	}
}

// TestCSRFTokenFromContext_Empty pins the nil-safe / absent behavior.
func TestCSRFTokenFromContext_Empty(t *testing.T) {
	var nilCtx context.Context // typed nil — exercises the nil-safe path without tripping staticcheck SA1012
	if got := htmx.CSRFTokenFromContext(nilCtx); got != "" {
		t.Errorf("CSRFTokenFromContext(nil) = %q, want empty", got)
	}
	if got := htmx.CSRFTokenFromContext(context.Background()); got != "" {
		t.Errorf("CSRFTokenFromContext(empty ctx) = %q, want empty", got)
	}
	if got := htmx.CSRFTokenFromContext(htmx.WithCSRFToken(context.Background(), "abc")); got != "abc" {
		t.Errorf("CSRFTokenFromContext(WithCSRFToken) = %q, want abc", got)
	}
}

// TestMaxBodyBytesMiddleware_BodyLimitExceeded pins the body-limit tracking: the middleware
// must record body-limit state in context so downstream handlers can detect an
// over-limit body even after CSRFMiddleware's no-JS r.PostFormValue call has
// consumed the body and made r.ParseForm a no-op.
//
// Safe methods pass through unconditionally; a zero limit disables the
// middleware.  The negative-control case sends a chunked POST with
// empty-pair padding ("a=b&&&&&…") — PostForm.Encode() on the parsed form
// returns "a=b" (3 bytes << limit), demonstrating the bypass shape this
// middleware closes by tracking the ACTUAL wire bytes read.
func TestMaxBodyBytesMiddleware_BodyLimitExceeded(t *testing.T) {
	const limit int64 = 20

	// inner records its own ctx so sub-tests can call htmx.BodyLimitExceeded.
	var capturedCtx context.Context
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedCtx = r.Context()
		w.WriteHeader(http.StatusOK)
	})

	t.Run("GET passes through, BodyLimitExceeded false", func(t *testing.T) {
		capturedCtx = nil
		handler := htmx.MaxBodyBytesMiddleware(limit)(inner)
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, "/", strings.NewReader(strings.Repeat("x", 200)))
		handler.ServeHTTP(w, r)
		if capturedCtx == nil {
			t.Fatal("GET: inner handler not called")
			return
		}
		if htmx.BodyLimitExceeded(capturedCtx) {
			t.Error("GET: BodyLimitExceeded should be false (safe method passes through)")
		}
	})

	t.Run("POST within limit: BodyLimitExceeded false after body is read", func(t *testing.T) {
		capturedCtx = nil
		readBodyInner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			capturedCtx = r.Context()
			_ = r.ParseForm() // reads body; within limit → no error
			w.WriteHeader(http.StatusOK)
		})
		handler := htmx.MaxBodyBytesMiddleware(limit)(readBodyInner)
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("a=b"))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		handler.ServeHTTP(w, r)
		if htmx.BodyLimitExceeded(capturedCtx) {
			t.Error("POST within limit: BodyLimitExceeded should be false")
		}
	})

	// Negative-control regression for the PostForm.Encode() bypass:
	// the wire body is "a=b" + 200 "&" empty pairs = 203 bytes (>> limit=20),
	// but after ParseForm the PostForm.Encode() returns "a=b" (3 bytes).
	// MaxBodyBytesMiddleware must record the over-limit state in context so
	// the downstream handler can reject the request via BodyLimitExceeded —
	// even after the body has been pre-parsed into PostForm (making ParseForm
	// a no-op that returns nil, hiding the MaxBytesError).
	// Content-Length is explicitly -1 (chunked) so the r.ContentLength guard
	// in the handler is NOT triggered — this is the pure bypass path.
	t.Run("POST with chunked padded body: BodyLimitExceeded true after pre-parse (negative-control, #2964-ext)", func(t *testing.T) {
		capturedCtx = nil
		body := "a=b" + strings.Repeat("&", 200) // 203 bytes on wire; Encode() = "a=b" = 3 bytes
		// preParseSim simulates CSRFMiddleware's no-JS r.PostFormValue call:
		// it reads/parses the body and caches the result in r.PostForm, so
		// the handler's own r.ParseForm() becomes a no-op.
		preParseSim := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = r.PostFormValue("x") // triggers body read; CSRFMiddleware does the same
			inner.ServeHTTP(w, r)    // handler sees PostForm != nil; ParseForm no-op
		})
		handler := htmx.MaxBodyBytesMiddleware(limit)(preParseSim)
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		r.ContentLength = -1 // chunked — defeats r.ContentLength > maxBodyBytes guard
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		handler.ServeHTTP(w, r)
		if capturedCtx == nil {
			t.Fatal("inner not called")
			return
		}
		// BodyLimitExceeded MUST be true: the tracker recorded that > limit bytes
		// were read during the pre-parse, even though ParseForm (when called again
		// in the inner handler) would return nil (PostForm is already set).
		// If this assertion FAILS it means the tracker did not record the excess —
		// i.e. the bypass described above is still open.
		if !htmx.BodyLimitExceeded(capturedCtx) {
			t.Error("BodyLimitExceeded should be true after oversized chunked+padded pre-parse (#2964-ext bypass not closed)")
		}
	})

	t.Run("zero limit disables middleware: BodyLimitExceeded always false", func(t *testing.T) {
		capturedCtx = nil
		passThrough := htmx.MaxBodyBytesMiddleware(0)(inner)
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(strings.Repeat("x", 500)))
		passThrough.ServeHTTP(w, r)
		if htmx.BodyLimitExceeded(capturedCtx) {
			t.Error("zero limit: BodyLimitExceeded should be false (pass-through)")
		}
	})
}

// TestMaxBodyBytesMiddleware_ComposesWithCSRF pins the composition: when
// MaxBodyBytesMiddleware is wired OUTSIDE (before) CSRFMiddleware, the
// body-limit tracker in context reflects the actual wire bytes consumed by
// CSRFMiddleware's no-JS PostFormValue call.  This lets a downstream HTMX
// handler call htmx.BodyLimitExceeded(r.Context()) to detect an over-limit
// body even when r.ParseForm() is a no-op (PostForm already set).
func TestMaxBodyBytesMiddleware_ComposesWithCSRF(t *testing.T) {
	const limit int64 = 20

	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Simulate what the generated HTMX handler does: check BodyLimitExceeded
		// BEFORE calling ParseForm (which would be a no-op here).
		if htmx.BodyLimitExceeded(r.Context()) {
			http.Error(w, "body too large", http.StatusRequestEntityTooLarge)
			return
		}
		_ = r.ParseForm() // no-op: PostForm already set by preParseSim
		w.WriteHeader(http.StatusOK)
	})

	// Build: MaxBodyBytesMiddleware (outer) → preParseSim (inner, simulating
	// CSRFMiddleware no-JS path) → inner handler.
	preParseSim := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.PostFormValue("csrf_token") // simulates CSRFMiddleware no-JS path
		inner.ServeHTTP(w, r)
	})
	handler := htmx.MaxBodyBytesMiddleware(limit)(preParseSim)

	// Padded body: "csrf_token=X" + many "&" empty pairs; total >> limit.
	// Encode() after parsing = "csrf_token=X" ≈ 13 bytes (< limit of 20) —
	// this is the exact bypass shape the original PostForm.Encode() check missed.
	paddedBody := "csrf_token=X" + strings.Repeat("&", 200) // wire = 212 bytes

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(paddedBody))
	r.ContentLength = -1 // chunked — no Content-Length header
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	handler.ServeHTTP(w, r)

	// The inner handler was reached (PostFormValue only ignored the error;
	// it still called inner). But BodyLimitExceeded must be true in context,
	// and the inner handler must have responded with 413 (not 200).
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("response status = %d, want 413 — inner handler should detect BodyLimitExceeded and reject (#2964-ext)", w.Code)
	}
}

// TestCSRFConfigScript_NewlineEscapesCookieName is a regression test:
// jsSingleQuote did not escape \n or \r, both of which terminate a JS
// single-quoted string literal. A cookieName containing a newline would produce
// a syntax-broken or token-injectable inline script. The fix adds \n→\\n and
// \r→\\r escaping in jsSingleQuote, mirroring the existing \\ and \' escapes.
//
// Although cookie names with raw newlines are invalid per HTTP (CTL chars are
// rejected; the value could never round-trip), the escape function's own
// contract (defence-in-depth for future non-default callers) requires it to
// be correct for all inputs.
func TestCSRFConfigScript_NewlineEscapesCookieName(t *testing.T) {
	cases := []struct {
		name           string
		cookieName     string
		mustContain    string // expected substring in the emitted script
		mustNotContain string // literal unescaped byte sequence that must be absent
	}{
		{
			name:           "newline in name",
			cookieName:     "tok\nv2",
			mustContain:    `tok\nv2`,
			mustNotContain: "tok\nv2",
		},
		{
			name:           "carriage-return in name",
			cookieName:     "tok\rv2",
			mustContain:    `tok\rv2`,
			mustNotContain: "tok\rv2",
		},
		{
			name:           "crlf in name",
			cookieName:     "tok\r\nv2",
			mustContain:    `tok\r\nv2`,
			mustNotContain: "tok\r\nv2",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			script := htmx.CSRFConfigScript(tc.cookieName)
			if !strings.Contains(script, tc.mustContain) {
				t.Errorf("cookie name %q: script missing escaped form %q (#2796)\nscript: %s", tc.cookieName, tc.mustContain, script)
			}
			if strings.Contains(script, tc.mustNotContain) {
				t.Errorf("cookie name %q: script contains literal unescaped bytes %q — script would be JS-broken (#2796)\nscript: %s", tc.cookieName, tc.mustNotContain, script)
			}
		})
	}
}

// TestHTMLErrorMiddleware_HTMLFragmentBodyNotDoubleEscaped pins the fragment fix:
// a downstream handler that declares Content-Type: text/html and writes an
// already-escaped fragment (the generated writeError's
// `<div class="error" role="alert">…</div>`) must be embedded VERBATIM, not
// re-escaped. Before the fix the whole fragment was run through
// html.EscapeString, turning its own tags into visible `&lt;div…&gt;` text.
//
// Uses 422 (not 403) because the 403 carve-out removed 403 from this rewrite path
// entirely (see TestHTMLErrorMiddleware_ForbiddenPassesThrough) — 422 still
// exercises the generic non-2xx rewrite this test is pinning.
func TestHTMLErrorMiddleware_HTMLFragmentBodyNotDoubleEscaped(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte(`<div class="error" role="alert">access denied</div>`))
	})
	h := htmx.HTMLErrorMiddleware("/login")(next)

	r := httptest.NewRequest("GET", "/orders/1", nil)
	r.Header.Set("HX-Request", "true")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (htmx swaps 2xx bodies only)", w.Code)
	}
	body := w.Body.String()
	if strings.Contains(body, "&lt;div") {
		t.Errorf("body double-escaped the HTML fragment (#3289 regression):\n%s", body)
	}
	if !strings.Contains(body, `<div class="error" role="alert">access denied</div>`) {
		t.Errorf("HTML fragment not embedded verbatim:\n%s", body)
	}
	if !strings.Contains(body, `data-status="422"`) {
		t.Errorf("htmx-error wrapper missing data-status:\n%s", body)
	}
	if got := w.Header().Get("HX-Reswap"); got != "innerHTML" {
		t.Errorf("HX-Reswap = %q, want innerHTML", got)
	}
}

// TestHTMLErrorMiddleware_ForbiddenPassesThrough is the 403 pass-through regression
// guard: a 403 (e.g. the CSRF reject) must NOT be rewritten to 200 like
// other non-2xx statuses. It must pass through with its real status, real
// body, and no HX-Reswap rewrite — mirroring the generated writeError's
// 401+403 carve-out. Before this fix, HTMLErrorMiddleware's switch
// only special-cased 401, so a 403 fell into the generic rewrite arm and was
// silently turned into a 200, destroying 403 observability for CSRF rejects.
func TestHTMLErrorMiddleware_ForbiddenPassesThrough(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`<div class="error" role="alert">csrf: token mismatch</div>`))
	})
	h := htmx.HTMLErrorMiddleware("/login")(next)

	r := httptest.NewRequest("POST", "/submit", nil)
	r.Header.Set("HX-Request", "true")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)

	if w.Code != http.StatusForbidden {
		t.Fatalf("#4243: status = %d, want 403 (must pass through, not rewrite to 200)", w.Code)
	}
	if got := w.Header().Get("HX-Reswap"); got != "" {
		t.Errorf("#4243: HX-Reswap = %q, want unset (403 is not rewritten as an error fragment)", got)
	}
	body := w.Body.String()
	if !strings.Contains(body, "csrf: token mismatch") {
		t.Errorf("#4243: downstream body not preserved verbatim:\n%s", body)
	}
	if strings.Contains(body, "htmx-error") {
		t.Errorf("#4243: body must not be wrapped in the htmx-error fragment:\n%s", body)
	}
}

// TestHTMLErrorMiddleware_PlainTextBodyEscaped confirms the escape path is
// preserved for a plain-text (non-HTML) downstream body: raw markup in a
// text/plain body must still be neutralised so it cannot inject DOM.
func TestHTMLErrorMiddleware_PlainTextBodyEscaped(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// Go's default http.Error emits text/plain; here we write raw markup.
		http.Error(w, "<script>alert(1)</script>", http.StatusInternalServerError)
	})
	h := htmx.HTMLErrorMiddleware("/login")(next)

	r := httptest.NewRequest("GET", "/orders", nil)
	r.Header.Set("HX-Request", "true")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	body := w.Body.String()
	if strings.Contains(body, "<script>") {
		t.Errorf("plain-text body was NOT escaped — XSS risk:\n%s", body)
	}
	if !strings.Contains(body, "&lt;script&gt;") {
		t.Errorf("expected escaped markup in wrapped error:\n%s", body)
	}
	if !strings.Contains(body, `data-status="500"`) {
		t.Errorf("htmx-error wrapper missing data-status:\n%s", body)
	}
}

// TestHTMLErrorMiddleware_FullDocumentBodyNotEmbedded pins the full-document case: a downstream
// handler that answers an htmx request with a complete HTML document (a full
// styled 404 page, an app shell) must not have that document embedded in the
// htmx-error div — it would swap a nested second <html>/app shell into the
// target. The wrapper falls back to the status text; a fragment still embeds
// verbatim, and a document inside a fragment's text is left alone.
func TestHTMLErrorMiddleware_FullDocumentBodyNotEmbedded(t *testing.T) {
	for name, body := range map[string]string{
		"doctype":        "<!doctype html><html><body><nav>app shell</nav></body></html>",
		"DOCTYPE upper":  "\n  <!DOCTYPE html>\n<html><body>shell</body></html>",
		"bare html root": "<html lang=\"en\"><body>shell</body></html>",
	} {
		t.Run(name, func(t *testing.T) {
			next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(body))
			})
			h := htmx.HTMLErrorMiddleware("/login")(next)
			r := httptest.NewRequest("GET", "/stale", nil)
			r.Header.Set("HX-Request", "true")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)

			got := w.Body.String()
			if strings.Contains(strings.ToLower(got), "<!doctype") || strings.Contains(strings.ToLower(got), "<html") || strings.Contains(got, "shell") {
				t.Errorf("a full HTML document was embedded in the swap target:\n%s", got)
			}
			if !strings.Contains(got, `data-status="404"`) || !strings.Contains(got, "Not Found") {
				t.Errorf("expected the 404 status-text fallback in the htmx-error wrapper:\n%s", got)
			}
		})
	}
}

// TestHTMLErrorMiddleware_EmptyBodyUsesStatusText covers the empty-body branch:
// a bare WriteHeader with no body falls back to the status text (escaped).
func TestHTMLErrorMiddleware_EmptyBodyUsesStatusText(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	h := htmx.HTMLErrorMiddleware("/login")(next)

	r := httptest.NewRequest("GET", "/missing", nil)
	r.Header.Set("HX-Request", "true")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if body := w.Body.String(); !strings.Contains(body, "Not Found") || !strings.Contains(body, `data-status="404"`) {
		t.Errorf("expected status-text fallback body, got:\n%s", body)
	}
}

// TestHTMLErrorMiddleware_UnauthorizedRedirects pins the 401 → HX-Redirect path.
func TestHTMLErrorMiddleware_UnauthorizedRedirects(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`<div class="error">unauthenticated</div>`))
	})
	h := htmx.HTMLErrorMiddleware("/login")(next)

	r := httptest.NewRequest("GET", "/orders", nil)
	r.Header.Set("HX-Request", "true")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 with HX-Redirect", w.Code)
	}
	if got := w.Header().Get("HX-Redirect"); got != "/login" {
		t.Errorf("HX-Redirect = %q, want /login", got)
	}
	if body := w.Body.String(); body != "" {
		t.Errorf("401 body should be empty, got %q", body)
	}
}

// TestHTMLErrorMiddleware_PassThrough covers the 2xx verbatim copy and the
// non-HX bypass.
func TestHTMLErrorMiddleware_PassThrough(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("<p>ok</p>"))
	})
	h := htmx.HTMLErrorMiddleware("/login")(next)

	t.Run("2xx copied verbatim", func(t *testing.T) {
		r := httptest.NewRequest("GET", "/orders", nil)
		r.Header.Set("HX-Request", "true")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusOK || w.Body.String() != "<p>ok</p>" {
			t.Fatalf("2xx passthrough broken: code=%d body=%q", w.Code, w.Body.String())
		}
	})

	t.Run("non-HX request untouched", func(t *testing.T) {
		errNext := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "boom", http.StatusInternalServerError)
		})
		hh := htmx.HTMLErrorMiddleware("/login")(errNext)
		r := httptest.NewRequest("GET", "/orders", nil) // no HX-Request header
		w := httptest.NewRecorder()
		hh.ServeHTTP(w, r)
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("non-HX request should keep real status, got %d", w.Code)
		}
	})
}
