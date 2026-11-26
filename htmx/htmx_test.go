package htmx_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/htmx"
)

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
// contract for the CSRF token check (#1671 P3): a valid token passes, an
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
// (#1841): when the HX-CSRF-Token header is absent, CSRFMiddleware accepts the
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

// TestCSRFIssueMiddleware_ExposesTokenInContext pins #1841: CSRFIssueMiddleware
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
// post-WriteHeader). This lets unit tests catch the #2004 pattern without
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

// TestTriggerAfterRedirect is a regression test for #2004: Redirect used to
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

// TestTriggerAfterRefresh is a regression test for #2004: Refresh used to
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
// #2005: cookieName is embedded in a JS new RegExp(...) literal. Without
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

// TestMaxBodyBytesMiddleware_BodyLimitExceeded pins #2964-ext: the middleware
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

	// Negative-control regression for the PostForm.Encode() bypass (#2964-ext):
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
		// i.e. the bypass described in #2964-ext is still open.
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

// TestMaxBodyBytesMiddleware_ComposesWithCSRF pins #2964-ext: when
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

// TestCSRFConfigScript_NewlineEscapesCookieName is a regression test for #2796:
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

// TestHTMLErrorMiddleware_HTMLFragmentBodyNotDoubleEscaped pins the #3289 fix:
// a downstream handler that declares Content-Type: text/html and writes an
// already-escaped fragment (the generated writeError's
// `<div class="error" role="alert">…</div>`) must be embedded VERBATIM, not
// re-escaped. Before the fix the whole fragment was run through
// html.EscapeString, turning its own tags into visible `&lt;div…&gt;` text.
//
// Uses 422 (not 403) because #4243 carved 403 out of this rewrite path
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

// TestHTMLErrorMiddleware_ForbiddenPassesThrough is the #4243 regression
// guard: a 403 (e.g. the CSRF reject) must NOT be rewritten to 200 like
// other non-2xx statuses. It must pass through with its real status, real
// body, and no HX-Reswap rewrite — mirroring the generated writeError's
// 401+403 carve-out (#2835). Before this fix, HTMLErrorMiddleware's switch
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

// TestHTMLErrorMiddleware_FullDocumentBodyNotEmbedded pins #5299: a downstream
// handler that answers an htmx request with a complete HTML document (a full
// styled 404 page, an app shell) must not have that document embedded in the
// htmx-error div — it would swap a nested second <html>/app shell into the
// target. The wrapper falls back to the status text; a fragment still embeds
// verbatim (#3289), and a document inside a fragment's text is left alone.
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
