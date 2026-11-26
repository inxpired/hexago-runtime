package middleware

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/i18n"
)

// switchOpts is the canonical opt-in configuration the generator will
// emit for a `locales: [en, id]` project (PR-2). Tests that exercise
// the locale-switch write path use it verbatim.
func switchOpts() LocaleResolverOpts {
	return LocaleResolverOpts{
		CookieName: "lang",
		QueryParam: "setlang",
		SetCookie:  true,
		Supported:  []i18n.Locale{"en", "id"},
		Fallback:   "en",
	}
}

// recordResponse renders a handler's full observable response —
// status, every header (sorted, canonical form), and body — into one
// deterministic string for byte-identity comparison.
func recordResponse(t *testing.T, h http.Handler, r *http.Request) string {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	res := rec.Result()
	defer res.Body.Close()

	var b strings.Builder
	fmt.Fprintf(&b, "%d\n", res.StatusCode)
	keys := make([]string, 0, len(res.Header))
	for k := range res.Header {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		for _, v := range res.Header[k] {
			fmt.Fprintf(&b, "%s: %s\n", k, v)
		}
	}
	b.WriteString("\n")
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	b.Write(body)
	return b.String()
}

// testPage is a deterministic handler standing in for a generated
// page: explicit Content-Type, fixed body.
func testPage() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("X-Test", "1")
		_, _ = io.WriteString(w, "hello")
	})
}

// TestLocaleResolver_ZeroValueOptsByteIdenticalResponse pins the R5
// byte-stability contract: with zero-value opts the middleware writes
// NOTHING to the response — the wrapped response is byte-identical to
// the bare handler's, and byte-identical to the recorded golden of
// the pre-switch (HEAD) behavior. Any Vary / Set-Cookie / Location
// leak on the non-opt-in path fails this test.
func TestLocaleResolver_ZeroValueOptsByteIdenticalResponse(t *testing.T) {
	const golden = "200\nContent-Type: text/plain; charset=utf-8\nX-Test: 1\n\nhello"

	for _, target := range []string{
		"/billing/invoices?q=ACME&page=3",
		// Even with a setlang param on the wire: zero-value opts have
		// no QueryParam, so the param is inert (no resolution, no
		// write, no redirect).
		"/billing/invoices?q=ACME&page=3&setlang=id",
	} {
		bare := recordResponse(t, testPage(), httptest.NewRequest("GET", target, nil))
		wrapped := recordResponse(t, LocaleResolver(LocaleResolverOpts{})(testPage()), httptest.NewRequest("GET", target, nil))
		if wrapped != bare {
			t.Errorf("%s: zero-value opts response diverged from bare handler:\nbare:\n%s\nwrapped:\n%s", target, bare, wrapped)
		}
		if wrapped != golden {
			t.Errorf("%s: zero-value opts response diverged from recorded HEAD golden:\ngolden:\n%s\ngot:\n%s", target, golden, wrapped)
		}
	}
}

func TestLocaleSwitch_SetlangSetsCookieAnd303PreservingOtherParams(t *testing.T) {
	handlerRan := false
	h := http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) { handlerRan = true })
	rec := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/billing/invoices?q=ACME&page=3&setlang=id", nil)
	LocaleResolver(switchOpts())(h).ServeHTTP(rec, r)

	if handlerRan {
		t.Fatal("handler must not run on the 303 strip-redirect path")
	}
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", rec.Code)
	}
	if loc := rec.Header().Get("Location"); loc != "/billing/invoices?q=ACME&page=3" {
		t.Fatalf("Location = %q, want other params preserved and ONLY setlang removed", loc)
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("got %d cookies, want 1", len(cookies))
	}
	c := cookies[0]
	if c.Name != "lang" || c.Value != "id" {
		t.Fatalf("cookie = %s=%s, want lang=id", c.Name, c.Value)
	}
	if c.Path != "/" || c.MaxAge != 31536000 || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode {
		t.Fatalf("cookie attrs = Path=%q Max-Age=%d HttpOnly=%v SameSite=%v, want Path=/ Max-Age=31536000 HttpOnly SameSite=Lax", c.Path, c.MaxAge, c.HttpOnly, c.SameSite)
	}
	if c.Secure {
		t.Fatal("Secure must NOT be set on a plain-HTTP request")
	}
	vary := rec.Header().Values("Vary")
	if len(vary) != 2 || vary[0] != "Cookie" || vary[1] != "Accept-Language" {
		t.Fatalf("Vary = %v, want [Cookie Accept-Language] on the opt-in path", vary)
	}
}

func TestLocaleSwitch_ParamMidQueryStrippedInPlace(t *testing.T) {
	rec := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/x?a=1&setlang=id&b=2", nil)
	LocaleResolver(switchOpts())(testPage()).ServeHTTP(rec, r)
	if loc := rec.Header().Get("Location"); loc != "/x?a=1&b=2" {
		t.Fatalf("Location = %q, want /x?a=1&b=2 (order preserved, param excised)", loc)
	}
}

func TestLocaleSwitch_HeadAlsoRedirects(t *testing.T) {
	rec := httptest.NewRecorder()
	LocaleResolver(switchOpts())(testPage()).ServeHTTP(rec, httptest.NewRequest("HEAD", "/x?setlang=id", nil))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("HEAD status = %d, want 303", rec.Code)
	}
	if loc := rec.Header().Get("Location"); loc != "/x" {
		t.Fatalf("Location = %q, want /x (empty query drops the '?')", loc)
	}
}

// TestLocaleSwitch_HostileValuesIgnoredBeforeAnyHeaderWrite covers
// the injection/validation acceptance: unsupported tags, POSIX
// locales, empties, and CR/LF/";" header-injection payloads are all
// rejected by the BCP-47 + Supported validation BEFORE any Set-Cookie
// or Location header is written. The response is a plain 200 — no
// redirect is possible, so no redirect loop is possible.
func TestLocaleSwitch_HostileValuesIgnoredBeforeAnyHeaderWrite(t *testing.T) {
	cases := []struct {
		name   string
		target string
	}{
		{"unsupported tag", "/x?setlang=xx"},
		{"posix locale", "/x?setlang=en_US.UTF-8"},
		{"empty value", "/x?setlang="},
		{"crlf injection", "/x?setlang=id%0d%0aSet-Cookie:%20evil%3D1"},
		{"semicolon injection", "/x?setlang=id%3BPath%3D%2Fevil"},
		{"whitespace", "/x?setlang=%20%20"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, got := captureHandler()
			rec := httptest.NewRecorder()
			LocaleResolver(switchOpts())(h).ServeHTTP(rec, httptest.NewRequest("GET", tc.target, nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200 (handler ran; no redirect ⇒ no loop)", rec.Code)
			}
			if sc := rec.Header().Get("Set-Cookie"); sc != "" {
				t.Fatalf("Set-Cookie = %q, want none for a rejected value", sc)
			}
			if loc := rec.Header().Get("Location"); loc != "" {
				t.Fatalf("Location = %q, want none for a rejected value", loc)
			}
			if *got != "en" {
				t.Fatalf("resolved locale = %q, want fallback en", *got)
			}
		})
	}
}

func TestLocaleSwitch_PostSetsCookieAndContinuesWithBodyIntact(t *testing.T) {
	var gotBody string
	var gotLoc i18n.Locale
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body in handler: %v", err)
		}
		gotBody = string(b)
		gotLoc = i18n.FromContext(r.Context())
		w.WriteHeader(http.StatusCreated)
	})
	rec := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/invoices?setlang=id", strings.NewReader("name=Jane&total=100"))
	LocaleResolver(switchOpts())(h).ServeHTTP(rec, r)

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want the handler's 201 (no redirect on unsafe methods)", rec.Code)
	}
	if gotBody != "name=Jane&total=100" {
		t.Fatalf("handler body = %q, want it intact", gotBody)
	}
	if gotLoc != "id" {
		t.Fatalf("handler locale = %q, want id (param wins for this request)", gotLoc)
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != "lang" || cookies[0].Value != "id" {
		t.Fatalf("cookies = %v, want lang=id persisted", cookies)
	}
}

func TestLocaleSwitch_HXRequestGetsHXRefreshInsteadOf303(t *testing.T) {
	handlerRan := false
	h := http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) { handlerRan = true })
	rec := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/x?setlang=id", nil)
	r.Header.Set("HX-Request", "true")
	LocaleResolver(switchOpts())(h).ServeHTTP(rec, r)

	if handlerRan {
		t.Fatal("handler must not run on the HX-Refresh path")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (htmx reloads on HX-Refresh; a 303 would swap into the fragment target)", rec.Code)
	}
	if rec.Header().Get("HX-Refresh") != "true" {
		t.Fatal("HX-Refresh: true missing")
	}
	if loc := rec.Header().Get("Location"); loc != "" {
		t.Fatalf("Location = %q, want none on the htmx path", loc)
	}
	if cookies := rec.Result().Cookies(); len(cookies) != 1 || cookies[0].Value != "id" {
		t.Fatalf("cookies = %v, want lang=id set before the refresh", cookies)
	}
}

func TestLocaleSwitch_SecureAttribute(t *testing.T) {
	boolPtr := func(b bool) *bool { return &b }
	cases := []struct {
		name       string
		url        string
		xfp        string
		override   *bool
		wantSecure bool
	}{
		{"plain http", "http://example.com/x?setlang=id", "", nil, false},
		{"direct tls", "https://example.com/x?setlang=id", "", nil, true},
		{"x-forwarded-proto https", "http://example.com/x?setlang=id", "https", nil, true},
		{"x-forwarded-proto chain", "http://example.com/x?setlang=id", "https, http", nil, true},
		{"x-forwarded-proto http", "http://example.com/x?setlang=id", "http", nil, false},
		{"override false beats xfp", "http://example.com/x?setlang=id", "https", boolPtr(false), false},
		{"override true on plain", "http://example.com/x?setlang=id", "", boolPtr(true), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opts := switchOpts()
			opts.CookieSecure = tc.override
			r := httptest.NewRequest("GET", tc.url, nil)
			if tc.xfp != "" {
				r.Header.Set("X-Forwarded-Proto", tc.xfp)
			}
			rec := httptest.NewRecorder()
			LocaleResolver(opts)(testPage()).ServeHTTP(rec, r)
			cookies := rec.Result().Cookies()
			if len(cookies) != 1 {
				t.Fatalf("got %d cookies, want 1", len(cookies))
			}
			if cookies[0].Secure != tc.wantSecure {
				t.Fatalf("Secure = %v, want %v", cookies[0].Secure, tc.wantSecure)
			}
		})
	}
}

func TestLocaleSwitch_CookiePathAndMaxAgeOverrides(t *testing.T) {
	opts := switchOpts()
	opts.CookiePath = "/app"
	opts.CookieMaxAge = 60
	rec := httptest.NewRecorder()
	LocaleResolver(opts)(testPage()).ServeHTTP(rec, httptest.NewRequest("GET", "/x?setlang=id", nil))
	c := rec.Result().Cookies()[0]
	if c.Path != "/app" || c.MaxAge != 60 {
		t.Fatalf("cookie Path=%q Max-Age=%d, want /app and 60", c.Path, c.MaxAge)
	}
}

func TestLocaleSwitch_CtxStashSupportedAndSwitchHrefs(t *testing.T) {
	var supported []i18n.Locale
	var hrefID, hrefEN string
	h := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		supported = i18n.SupportedFromContext(r.Context())
		hrefID, _ = i18n.SwitchHref(r.Context(), "id")
		hrefEN, _ = i18n.SwitchHref(r.Context(), "en")
	})
	rec := httptest.NewRecorder()
	LocaleResolver(switchOpts())(h).ServeHTTP(rec, httptest.NewRequest("GET", "/billing/invoices?q=ACME&page=3", nil))

	if len(supported) != 2 || supported[0] != "en" || supported[1] != "id" {
		t.Fatalf("SupportedFromContext = %v, want [en id] in declared order", supported)
	}
	if hrefID != "/billing/invoices?q=ACME&page=3&setlang=id" {
		t.Fatalf("SwitchHref(id) = %q, want existing params preserved + setlang appended", hrefID)
	}
	if hrefEN != "/billing/invoices?q=ACME&page=3&setlang=en" {
		t.Fatalf("SwitchHref(en) = %q", hrefEN)
	}
}

func TestLocaleSwitch_SwitchHrefReplacesExistingSetlang(t *testing.T) {
	var hrefID string
	h := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		hrefID, _ = i18n.SwitchHref(r.Context(), "id")
	})
	rec := httptest.NewRecorder()
	// setlang=zz is rejected (unsupported) so the handler runs — and
	// the stale param must be REPLACED in the built href, not appended.
	LocaleResolver(switchOpts())(h).ServeHTTP(rec, httptest.NewRequest("GET", "/x?setlang=zz&q=1", nil))
	if hrefID != "/x?q=1&setlang=id" {
		t.Fatalf("SwitchHref(id) = %q, want existing setlang replaced not appended", hrefID)
	}
}

func TestLocaleSwitch_NoStashWithoutQueryParam(t *testing.T) {
	var supported []i18n.Locale
	var ok bool
	h := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		supported = i18n.SupportedFromContext(r.Context())
		_, ok = i18n.SwitchHref(r.Context(), "id")
	})
	rec := httptest.NewRecorder()
	LocaleResolver(LocaleResolverOpts{Supported: []i18n.Locale{"en", "id"}})(h).ServeHTTP(rec, httptest.NewRequest("GET", "/x", nil))
	if supported != nil || ok {
		t.Fatalf("stash leaked without QueryParam: supported=%v href-ok=%v (toggle must self-suppress)", supported, ok)
	}
}

func TestLocaleSwitch_ParamBeatsCookie(t *testing.T) {
	h, got := captureHandler()
	rec := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/x?setlang=id", nil)
	r.AddCookie(&http.Cookie{Name: "lang", Value: "en"})
	LocaleResolver(switchOpts())(h).ServeHTTP(rec, r)
	if *got != "id" {
		t.Fatalf("resolved = %q, want the switch param to beat the persisted cookie", *got)
	}
}

func TestLocaleSwitch_RegionParamNarrowsToSupportedBase(t *testing.T) {
	// ?setlang=id-ID with Supported [en id]: the language-prefix match
	// accepts it as "id" — same rule the cookie/header paths use.
	rec := httptest.NewRecorder()
	LocaleResolver(switchOpts())(testPage()).ServeHTTP(rec, httptest.NewRequest("GET", "/x?setlang=id-ID", nil))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", rec.Code)
	}
	if c := rec.Result().Cookies()[0]; c.Value != "id" {
		t.Fatalf("cookie value = %q, want the normalized supported base id", c.Value)
	}
}

func TestLocaleSwitch_QueryParamWithoutSetCookieIsStatelessOverride(t *testing.T) {
	// SetCookie=false: the param may steer THIS request's locale but
	// the write path (cookie/redirect/Vary) stays unreachable.
	opts := switchOpts()
	opts.SetCookie = false
	h, got := captureHandler()
	rec := httptest.NewRecorder()
	LocaleResolver(opts)(h).ServeHTTP(rec, httptest.NewRequest("GET", "/x?setlang=id", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (no redirect without SetCookie)", rec.Code)
	}
	if *got != "id" {
		t.Fatalf("resolved = %q, want id (stateless per-URL override)", *got)
	}
	if sc := rec.Header().Get("Set-Cookie"); sc != "" {
		t.Fatalf("Set-Cookie = %q, want none", sc)
	}
	if v := rec.Header().Get("Vary"); v != "" {
		t.Fatalf("Vary = %q, want none without the full opt-in", v)
	}
}

func TestLocaleSwitch_ProtocolRelativePathHardenedInRedirect(t *testing.T) {
	// A raw request path of //evil.example/x would otherwise emit a
	// scheme-relative Location (open redirect). The path is collapsed
	// to a same-origin path instead.
	rec := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "http://example.com/x?setlang=id", nil)
	r.URL.Path = "//evil.example/x"
	r.URL.RawPath = ""
	LocaleResolver(switchOpts())(testPage()).ServeHTTP(rec, r)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", rec.Code)
	}
	loc := rec.Header().Get("Location")
	if strings.HasPrefix(loc, "//") {
		t.Fatalf("Location = %q — scheme-relative open redirect", loc)
	}
	if loc != "/evil.example/x" {
		t.Fatalf("Location = %q, want the collapsed same-origin path /evil.example/x", loc)
	}
}
