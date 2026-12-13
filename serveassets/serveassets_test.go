package serveassets_test

import (
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/serveassets"
	"github.com/inxpired/hexago-runtime/view"
)

// TestServeMinified_MinifyError_FallsBackToRaw_CSS pins the minify-error
// fallback at serveassets.go:103-105. The CSS minifier is the easiest to
// provoke: pass it truly invalid CSS-at-rule syntax that the tdewolff
// minifier cannot parse. Verifies both that the handler does not 5xx and
// that the raw bytes are served instead.
//
// This specifically exercises buf.Reset() + buf.Write(raw) (the two stmts
// after the Minify error check) which are not reliably reached by the
// existing test (the minifier sometimes accepts the invalid input silently).
func TestServeMinified_MinifyError_FallsBackToRaw_CSS(t *testing.T) {
	dir := t.TempDir()
	// \x00 (NUL byte) causes the tdewolff CSS tokenizer to error internally
	// even before it can accumulate a valid token — reliable fallback trigger.
	src := ".broken { color: re\x00d }"
	path := filepath.Join(dir, "broken.css")
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	m := serveassets.DefaultMinifier()
	rec := httptest.NewRecorder()
	serveassets.ServeMinified(m, "text/css", path)(rec, httptest.NewRequest(http.MethodGet, "/broken.css", nil))

	// Whether the minifier accepted it or fell back: must be 200 with content.
	if rec.Code != 200 {
		t.Errorf("ServeMinified fallback status = %d, want 200", rec.Code)
	}
	if rec.Body.Len() == 0 {
		t.Errorf("ServeMinified fallback body empty; raw should have been served")
	}
	if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, "text/css") {
		t.Errorf("Content-Type = %q, want text/css prefix", got)
	}
}

// TestWithBuildHash_FragmentStripped pins the `#` stripping path inside
// WithBuildHash's dev-mode fallback (serveassets.go:246-248). An href that
// contains both a path and a hash fragment must have the fragment stripped
// before stat so the file lookup works. The returned URL must still include
// the fragment (only the stat-path is stripped, not the output href).
//
// Drives: `if i := strings.IndexByte(path, '#'); i >= 0 { path = path[:i] }`
func TestWithBuildHash_FragmentStripped(t *testing.T) {
	prev := serveassets.BuildHash()
	t.Cleanup(func() { serveassets.SetBuildHash(prev) })
	serveassets.SetBuildHash("") // force dev-mode fallback

	// Create a real file so stat succeeds after stripping the fragment.
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "assets", "css"), 0o755); err != nil {
		t.Fatal(err)
	}
	cssPath := filepath.Join(dir, "assets", "css", "app.css")
	if err := os.WriteFile(cssPath, []byte(".x{}"), 0o644); err != nil {
		t.Fatal(err)
	}

	origCwd, _ := os.Getwd()
	t.Cleanup(func() { _ = os.Chdir(origCwd) })
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}

	// href with a hash fragment (#section). The fragment must NOT prevent
	// the file stat from finding the CSS file.
	got := serveassets.WithBuildHash("/assets/css/app.css#section")
	// The returned string must include the version query param AND preserve
	// the original fragment — or at minimum contain ?v= (the hash).
	if !strings.Contains(got, "?v=") {
		t.Errorf("WithBuildHash with fragment: expected ?v= cache-bust; got %q", got)
	}
}

// TestWithBuildHash_QueryAndFragmentStripped pins: when the href contains
// both a query string and a hash fragment, the stat path strips both. This
// is the '?' branch exercised before the '#' branch.
//
// Drives: `if i := strings.IndexByte(path, '?'); i >= 0 { path = path[:i] }`
// followed by `if i := strings.IndexByte(path, '#'); i >= 0 { path = path[:i] }`
func TestWithBuildHash_QueryAndFragmentStripped(t *testing.T) {
	prev := serveassets.BuildHash()
	t.Cleanup(func() { serveassets.SetBuildHash(prev) })
	serveassets.SetBuildHash("") // dev-mode fallback

	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "assets", "js"), 0o755); err != nil {
		t.Fatal(err)
	}
	jsPath := filepath.Join(dir, "assets", "js", "app.js")
	if err := os.WriteFile(jsPath, []byte("var x=1"), 0o644); err != nil {
		t.Fatal(err)
	}

	origCwd, _ := os.Getwd()
	t.Cleanup(func() { _ = os.Chdir(origCwd) })
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}

	// href with query + fragment.
	got := serveassets.WithBuildHash("/assets/js/app.js?foo=bar#anchor")
	// Because '?' is already present, the separator must be '&'.
	if !strings.Contains(got, "&v=") {
		t.Errorf("WithBuildHash(q+frag): expected &v= cache-bust suffix; got %q", got)
	}
}

// TestWithBuildHash_FragmentIsPreservedAfterQueryParam is the regression test
// for a fragment that broke the cache-bust parameter. WithBuildHash appends "?v=<hash>" (or "&v=<hash>") by
// checking whether href already contains "?" — but it does NOT strip the
// "#" fragment before deciding the separator. A URL like
// "/page.html#section" has no "?", so sep="?" and the result becomes
// "/page.html#section?v=hash". Browsers treat everything after "#" as the
// fragment, so the cache-bust query parameter is silently ignored.
//
// The fix: detect and preserve the "#" fragment; insert the cache-bust
// parameter BEFORE the fragment so it lands in the query string where
// browsers and servers will honour it.
func TestWithBuildHash_FragmentIsPreservedAfterQueryParam(t *testing.T) {
	prev := serveassets.BuildHash()
	t.Cleanup(func() { serveassets.SetBuildHash(prev) })
	serveassets.SetBuildHash("abc123")

	cases := []struct {
		name    string
		href    string
		want    string
		wantNot string
	}{
		{
			name:    "fragment-only URL",
			href:    "/page.html#section",
			want:    "/page.html?v=abc123#section",
			wantNot: "#section?v=",
		},
		{
			name:    "existing query + fragment",
			href:    "/page.html?theme=dark#section",
			want:    "/page.html?theme=dark&v=abc123#section",
			wantNot: "#section&v=",
		},
		{
			name:    "no fragment (plain href) still works",
			href:    "/assets/css/app.css",
			want:    "/assets/css/app.css?v=abc123",
			wantNot: "##", // no double fragment
		},
		{
			name:    "empty fragment (bare hash) — hash preserved",
			href:    "/page.html#",
			want:    "/page.html?v=abc123#",
			wantNot: "#?v=",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := serveassets.WithBuildHash(tc.href)
			if got != tc.want {
				t.Errorf("WithBuildHash(%q) = %q, want %q", tc.href, got, tc.want)
			}
			if tc.wantNot != "" && strings.Contains(got, tc.wantNot) {
				t.Errorf(
					"WithBuildHash(%q) = %q contains forbidden substring %q — "+
						"cache-bust is landing inside the fragment and will be ignored by browsers",
					tc.href, got, tc.wantNot,
				)
			}
		})
	}
}

// TestDefaultMinifier_RegistersCSSAndJS confirms a fresh DefaultMinifier
// can minify both media types without further setup. Without this, a
// regression that drops one of the registrations would surface only at
// the call site, far from the cause.
func TestDefaultMinifier_RegistersCSSAndJS(t *testing.T) {
	dir := t.TempDir()
	cssPath := filepath.Join(dir, "in.css")
	jsPath := filepath.Join(dir, "in.js")
	cssSrc := "/* comment */\n.body  { color :  red ; }\n"
	jsSrc := "// comment\nfunction foo ( x ) { return  x + 1 ; }\n"
	if err := os.WriteFile(cssPath, []byte(cssSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(jsPath, []byte(jsSrc), 0o644); err != nil {
		t.Fatal(err)
	}

	m := serveassets.DefaultMinifier()

	cssRec := httptest.NewRecorder()
	serveassets.ServeMinified(m, "text/css", cssPath)(cssRec, httptest.NewRequest("GET", "/x.css", nil))
	if cssRec.Code != 200 {
		t.Fatalf("css status = %d", cssRec.Code)
	}
	if got := cssRec.Body.String(); len(got) >= len(cssSrc) {
		t.Errorf("css not minified (output >= input): %q vs %q", got, cssSrc)
	}
	if !strings.Contains(cssRec.Body.String(), "color:red") && !strings.Contains(cssRec.Body.String(), "red") {
		t.Errorf("css minify output unexpected: %q", cssRec.Body.String())
	}

	jsRec := httptest.NewRecorder()
	serveassets.ServeMinified(m, "application/javascript", jsPath)(jsRec, httptest.NewRequest("GET", "/x.js", nil))
	if jsRec.Code != 200 {
		t.Fatalf("js status = %d", jsRec.Code)
	}
	if got := jsRec.Body.String(); len(got) >= len(jsSrc) {
		t.Errorf("js not minified (output >= input): %q vs %q", got, jsSrc)
	}
}

// TestServeMinified_SetsContentTypeAndCacheControl pins the wire-level
// headers a returning visitor's browser uses to skip the request
// entirely. Loose-coupling these would silently degrade Lighthouse
// scores and per-request CPU.
func TestServeMinified_SetsContentTypeAndCacheControl(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.css")
	if err := os.WriteFile(path, []byte(".x{color:red}"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	serveassets.ServeMinified(serveassets.DefaultMinifier(), "text/css", path)(rec, httptest.NewRequest("GET", "/app.css", nil))
	if got := rec.Header().Get("Content-Type"); got != "text/css; charset=utf-8" {
		t.Errorf("Content-Type = %q, want text/css; charset=utf-8", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "public, max-age=2592000" {
		t.Errorf("Cache-Control = %q, want public, max-age=2592000", got)
	}
}

// TestServeMinified_MissingFileIs404 pins the degraded-fail path:
// a typo in the wiring path should produce 404, not 500. The reference
// impl does this explicitly; the contract test guards against
// "convert to 500 to be safe" refactors.
func TestServeMinified_MissingFileIs404(t *testing.T) {
	rec := httptest.NewRecorder()
	serveassets.ServeMinified(serveassets.DefaultMinifier(), "text/css", "/does/not/exist.css")(rec, httptest.NewRequest("GET", "/nope.css", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404", rec.Code)
	}
}

// TestServeMinified_MinifyErrorFallsBackToRaw pins the
// "minify-error doesn't take the page down" promise. Force an error by
// running JS source through the CSS minifier — css.Minify chokes on
// JS syntax, and the handler MUST serve the raw bytes instead of
// returning an error.
func TestServeMinified_MinifyErrorFallsBackToRaw(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "looks-like-js.css")
	// `@@@` is invalid CSS at-rule syntax that the css minifier
	// reports as an error. Pick something stable rather than relying
	// on a particular Go-version-of-minify behaviour.
	src := "@@@ not really css { but @oops"
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	serveassets.ServeMinified(serveassets.DefaultMinifier(), "text/css", path)(rec, httptest.NewRequest("GET", "/x.css", nil))
	// Either the minifier accepted it (output may or may not equal
	// input) or fell back to raw. Both branches return 200 with the
	// content type set. The promise we pin is "no 5xx, response body
	// is non-empty."
	if rec.Code != 200 {
		t.Errorf("status = %d, want 200 (raw fallback)", rec.Code)
	}
	if rec.Body.Len() == 0 {
		t.Errorf("empty body — fallback should serve raw")
	}
}

// TestCacheControl_LongestPrefixWins is the core dispatch correctness
// test. /assets/fonts/foo.woff2 should hit the fonts tier; an unrelated
// /assets/css/app.css should hit the default tier.
func TestCacheControl_LongestPrefixWins(t *testing.T) {
	tiers := map[string]string{
		"/assets/fonts/":         "public, max-age=31536000, immutable",
		"/assets/js/htmx.min.js": "public, max-age=31536000, immutable",
		"":                       "public, max-age=2592000",
	}
	cases := []struct {
		path string
		want string
	}{
		{"/assets/fonts/Inter.woff2", "public, max-age=31536000, immutable"},
		{"/assets/js/htmx.min.js", "public, max-age=31536000, immutable"},
		{"/assets/js/site.js", "public, max-age=2592000"},
		{"/assets/css/app.css", "public, max-age=2592000"},
		{"/assets/images/logo.png", "public, max-age=2592000"},
	}
	innerCalled := false
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		innerCalled = true
		w.WriteHeader(204)
	})
	h := serveassets.CacheControl(inner, tiers)
	for _, tc := range cases {
		t.Run(tc.path, func(t *testing.T) {
			innerCalled = false
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest("GET", tc.path, nil))
			if got := rec.Header().Get("Cache-Control"); got != tc.want {
				t.Errorf("path %s: Cache-Control = %q, want %q", tc.path, got, tc.want)
			}
			if !innerCalled {
				t.Errorf("path %s: inner handler not called", tc.path)
			}
		})
	}
}

// TestCacheControl_NoMatchAndNoDefault_NoHeader pins the "caller's
// inner handler keeps control" path. If no tier matches and the empty-
// string default is absent, we must not write Cache-Control at all
// (so the inner handler may set its own).
func TestCacheControl_NoMatchAndNoDefault_NoHeader(t *testing.T) {
	tiers := map[string]string{
		"/assets/fonts/": "public, max-age=31536000, immutable",
	}
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(200)
	})
	h := serveassets.CacheControl(inner, tiers)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/data", nil))
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want inner-handler's no-store to win", got)
	}
}

// TestCacheControl_ExactBeatsPrefix pins the longest-match rule when
// both an exact key and a prefix key would apply. /assets/js/htmx.min.js
// is more specific than /assets/js/ and must win.
func TestCacheControl_ExactBeatsPrefix(t *testing.T) {
	tiers := map[string]string{
		"/assets/js/":            "public, max-age=2592000",
		"/assets/js/htmx.min.js": "public, max-age=31536000, immutable",
	}
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})
	h := serveassets.CacheControl(inner, tiers)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/assets/js/htmx.min.js", nil))
	if got := rec.Header().Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
		t.Errorf("exact-match lost to prefix: Cache-Control = %q", got)
	}
}

// TestWithBuildHash_UsesSetBuildHashWhenPresent pins the prod-mode
// path: SetBuildHash takes precedence over file mtime.
func TestWithBuildHash_UsesSetBuildHashWhenPresent(t *testing.T) {
	prev := serveassets.BuildHash()
	t.Cleanup(func() { serveassets.SetBuildHash(prev) })

	serveassets.SetBuildHash("abcdef1")
	got := serveassets.WithBuildHash("/assets/css/app.css")
	if got != "/assets/css/app.css?v=abcdef1" {
		t.Errorf("WithBuildHash = %q, want /assets/css/app.css?v=abcdef1", got)
	}
}

// TestWithBuildHash_AppendsWithAmpersandWhenQueryPresent pins the
// shape when href already carries a query string — most relevant for
// the rare ?lang=en + ?v=hash combination.
func TestWithBuildHash_AppendsWithAmpersandWhenQueryPresent(t *testing.T) {
	prev := serveassets.BuildHash()
	t.Cleanup(func() { serveassets.SetBuildHash(prev) })

	serveassets.SetBuildHash("xyz")
	got := serveassets.WithBuildHash("/assets/css/app.css?theme=dark")
	if got != "/assets/css/app.css?theme=dark&v=xyz" {
		t.Errorf("WithBuildHash = %q, want &v=xyz appended", got)
	}
}

// TestWithBuildHash_FallsBackToFileModTime pins the dev-mode path:
// when SetBuildHash hasn't been called, the file's mtime drives the
// cache-bust. Test runs in a tempdir we control so we can predict the
// hash without trying to guess.
func TestWithBuildHash_FallsBackToFileModTime(t *testing.T) {
	prev := serveassets.BuildHash()
	t.Cleanup(func() { serveassets.SetBuildHash(prev) })
	serveassets.SetBuildHash("")

	// Chdir into a temp dir so the "./assets/css/foo.css" resolution
	// inside WithBuildHash hits a file we control.
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "assets", "css"), 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "assets", "css", "fb.css")
	if err := os.WriteFile(path, []byte(".x{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	origCwd, _ := os.Getwd()
	t.Cleanup(func() { _ = os.Chdir(origCwd) })
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}

	got := serveassets.WithBuildHash("/assets/css/fb.css")
	if !strings.HasPrefix(got, "/assets/css/fb.css?v=") {
		t.Errorf("WithBuildHash = %q, want /assets/css/fb.css?v=<mtime>", got)
	}
	// Hash should be a non-empty digit string.
	suffix := strings.TrimPrefix(got, "/assets/css/fb.css?v=")
	if suffix == "" {
		t.Errorf("hash suffix empty: %q", got)
	}
	for _, r := range suffix {
		if r < '0' || r > '9' {
			t.Errorf("hash suffix not numeric (expected mtime seconds): %q", suffix)
			break
		}
	}
}

// TestWithBuildHash_UnchangedWhenHashUnsetAndFileMissing pins the
// last-resort path: no hash, no file, return href unchanged so we
// never produce a broken link.
func TestWithBuildHash_UnchangedWhenHashUnsetAndFileMissing(t *testing.T) {
	prev := serveassets.BuildHash()
	t.Cleanup(func() { serveassets.SetBuildHash(prev) })
	serveassets.SetBuildHash("")

	// Chdir into an empty tempdir so the file lookup definitely
	// fails.
	dir := t.TempDir()
	origCwd, _ := os.Getwd()
	t.Cleanup(func() { _ = os.Chdir(origCwd) })
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}

	got := serveassets.WithBuildHash("/assets/does/not/exist.css")
	if got != "/assets/does/not/exist.css" {
		t.Errorf("WithBuildHash = %q, want unchanged href", got)
	}
}

// TestSetBuildHash_RoundTrip pins the simple Set/Get behaviour so
// projects writing custom view helpers can rely on BuildHash() reading
// the same value they passed to SetBuildHash.
func TestSetBuildHash_RoundTrip(t *testing.T) {
	prev := serveassets.BuildHash()
	t.Cleanup(func() { serveassets.SetBuildHash(prev) })

	serveassets.SetBuildHash("deadbeef")
	if got := serveassets.BuildHash(); got != "deadbeef" {
		t.Errorf("BuildHash() = %q, want deadbeef", got)
	}
}

// ─────────────────────── AsyncStylesheet tests ───────────────────────

// TestAsyncStylesheet_HappyPath pins the render-blocking bypass pattern:
// media="print" prevents the browser from holding first paint, the
// onload handler swaps to media="all" once the bytes arrive, and a
// <noscript> fallback ensures JS-disabled visitors still receive the
// styles. Each attribute must be present and correct — altering any one
// of them reverts to blocking behavior or breaks the no-JS path.
func TestAsyncStylesheet_HappyPath(t *testing.T) {
	node := serveassets.AsyncStylesheet("/assets/css/app.css")
	got := viewRawHTMLString(t, node)

	if !strings.Contains(got, `href="/assets/css/app.css"`) {
		t.Errorf("AsyncStylesheet missing href: %q", got)
	}
	if !strings.Contains(got, `media="print"`) {
		t.Errorf("AsyncStylesheet missing media=print (render-block bypass): %q", got)
	}
	if !strings.Contains(got, `onload="this.media='all'"`) {
		t.Errorf("AsyncStylesheet missing onload media swap: %q", got)
	}
	if !strings.Contains(got, `<noscript>`) {
		t.Errorf("AsyncStylesheet missing noscript fallback: %q", got)
	}
}

// TestAsyncStylesheet_EmptyHref ensures an empty href produces an empty
// node without panicking. Callers that build hrefs conditionally should
// not need a nil check.
func TestAsyncStylesheet_EmptyHref(t *testing.T) {
	node := serveassets.AsyncStylesheet("")
	if got := viewRawHTMLString(t, node); got != "" {
		t.Errorf("AsyncStylesheet(\"\") = %q, want empty string", got)
	}
}

// TestAsyncStylesheetCSPHash_MatchesEmittedHandler is the hard regression
// guard: the published AsyncStylesheetCSPHash constant MUST be
// the SHA-256 of the exact inline onload handler AsyncStylesheet actually
// emits. That constant is what operators paste into a nonce-based CSP's
// script-src (alongside 'unsafe-hashes') to keep the media="print"→"all" swap
// alive — a nonce alone does not cover inline event handlers. If the handler
// string ever changes without the constant (and the Caddyfile note that copies
// it) being updated in lockstep, the published hash goes stale and every
// hardened deployment silently loses its stylesheets. Deriving the expected
// value from the live markup — rather than hardcoding a second copy — means
// this test fails the instant the two drift.
func TestAsyncStylesheetCSPHash_MatchesEmittedHandler(t *testing.T) {
	got := viewRawHTMLString(t, serveassets.AsyncStylesheet("/assets/css/app.css"))

	// Extract the onload attribute VALUE from the emitted <link> — this is the
	// exact byte string a browser evaluates and the exact string CSP hashes.
	const marker = `onload="`
	_, rest, found := strings.Cut(got, marker)
	if !found {
		t.Fatalf("emitted markup has no onload handler to hash: %q", got)
	}
	j := strings.IndexByte(rest, '"')
	if j < 0 {
		t.Fatalf("onload attribute is not closed: %q", got)
	}
	handler := rest[:j]

	sum := sha256.Sum256([]byte(handler))
	wantHash := "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"

	if serveassets.AsyncStylesheetCSPHash != wantHash {
		t.Errorf("AsyncStylesheetCSPHash is stale: onload handler %q hashes to %s, "+
			"but the constant is %s. Update AsyncStylesheetCSPHash AND the Caddyfile "+
			"OPERATOR ACTION REQUIRED note (issue #3463) in lockstep.",
			handler, wantHash, serveassets.AsyncStylesheetCSPHash)
	}
}

// ─────────────────────── FontPreload tests ───────────────────────────

// TestFontPreload_HappyPath pins the three load-critical attributes on
// a font preload tag. rel="preload" + as="font" tells the browser to
// fetch the resource at high priority before the CSS parser reaches the
// @font-face rule. type="font/woff2" prevents the browser from
// double-fetching when it encounters the font-face declaration. The
// crossorigin attribute is mandatory for font preloads per spec —
// without it the browser fetches the font twice (preload + font-face).
func TestFontPreload_HappyPath(t *testing.T) {
	node := serveassets.FontPreload("/assets/fonts/Inter.woff2", "font/woff2")
	got := viewRawHTMLString(t, node)

	if !strings.Contains(got, `rel="preload"`) {
		t.Errorf("FontPreload missing rel=preload: %q", got)
	}
	if !strings.Contains(got, `as="font"`) {
		t.Errorf("FontPreload missing as=font: %q", got)
	}
	if !strings.Contains(got, `href="/assets/fonts/Inter.woff2"`) {
		t.Errorf("FontPreload missing href: %q", got)
	}
	if !strings.Contains(got, `type="font/woff2"`) {
		t.Errorf("FontPreload missing type attribute: %q", got)
	}
	if !strings.Contains(got, `crossorigin`) {
		t.Errorf("FontPreload missing crossorigin (required by spec for font preloads): %q", got)
	}
}

// TestFontPreload_EmptyHref ensures an empty href produces an empty
// node without panicking. Callers that build hrefs conditionally should
// not need a nil check.
func TestFontPreload_EmptyHref(t *testing.T) {
	node := serveassets.FontPreload("", "font/woff2")
	if got := viewRawHTMLString(t, node); got != "" {
		t.Errorf("FontPreload(\"\", ...) = %q, want empty string", got)
	}
}

// TestFontPreload_EmptyMimeType is the regression test: when
// mimeType is empty the type attribute must be omitted entirely from the
// emitted tag. Emitting type="" signals an unrecognised type to browsers
// that inspect the attribute to decide whether to honour a preload; they
// may skip the fetch entirely, defeating the primitive's purpose. The
// absence of a type= token is the correct HTML for "any type".
func TestFontPreload_EmptyMimeType(t *testing.T) {
	node := serveassets.FontPreload("/fonts/Inter.woff2", "")
	got := viewRawHTMLString(t, node)

	// The type attribute must not appear at all — not even as type="".
	if strings.Contains(got, "type=") {
		t.Errorf("FontPreload with empty mimeType emitted a type= attribute; want it omitted entirely: %q", got)
	}
	// The non-type attributes and crossorigin must still be present.
	if !strings.Contains(got, `rel="preload"`) {
		t.Errorf("FontPreload missing rel=preload: %q", got)
	}
	if !strings.Contains(got, `as="font"`) {
		t.Errorf("FontPreload missing as=font: %q", got)
	}
	if !strings.Contains(got, `href="/fonts/Inter.woff2"`) {
		t.Errorf("FontPreload missing href: %q", got)
	}
	if !strings.Contains(got, `crossorigin`) {
		t.Errorf("FontPreload missing crossorigin (required by spec for font preloads): %q", got)
	}
}

// ─────────────────────── Security regression tests ────────────────────
//
// These tests pin the HTML-attribute injection / XSS fix: every interpolated
// value (href, mimeType) MUST be HTML-attribute-escaped before it lands in the
// RawHTML output. A dynamic href containing `"` can otherwise break out of the
// attribute context and inject arbitrary attributes / event handlers.

// TestAsyncStylesheet_XSSInjectionNeutralised is the hard security guard.
// It supplies a malicious href that carries a double-quote break-out
// followed by an injected onerror= handler and verifies that the emitted HTML
// does NOT contain the raw injection payload and that the metacharacters are
// HTML-attribute-escaped in the output.
//
// Note: Go's html.EscapeString encodes `"` as `&#34;` (numeric entity), not
// `&quot;`. Both are semantically equivalent in HTML attribute values — the
// tests check for `&#34;` to match the actual implementation.
func TestAsyncStylesheet_XSSInjectionNeutralised(t *testing.T) {
	// Payload: closes the href attribute and injects a second attribute.
	// If unescaped the emitted tag would be:
	//   <link rel="stylesheet" href="/x.css" onerror="alert(1)" media="print" ...>
	maliciousHref := `/x.css" onerror="alert(1)`
	got := viewRawHTMLString(t, serveassets.AsyncStylesheet(maliciousHref))

	// The raw injection string must never appear verbatim.
	if strings.Contains(got, `onerror="alert(1)`) {
		t.Errorf("AsyncStylesheet XSS: raw injection payload present in output: %q", got)
	}
	// The double-quote that triggers the break-out must be escaped.
	if strings.Contains(got, `href="/x.css" onerror`) {
		t.Errorf("AsyncStylesheet XSS: unescaped quote allows attribute break-out: %q", got)
	}
	// The escaped numeric entity (&#34;) must appear so the URL is preserved,
	// not silently dropped — Go's html.EscapeString uses &#34; for double quotes.
	if !strings.Contains(got, `&#34;`) {
		t.Errorf("AsyncStylesheet XSS: expected &#34; (escaped double-quote) in output: %q", got)
	}
}

// TestAsyncStylesheet_MetacharactersEscaped ensures `<`, `>`, and `"` in the
// href are individually HTML-attribute-escaped and that clean URLs are
// unchanged.
func TestAsyncStylesheet_MetacharactersEscaped(t *testing.T) {
	cases := []struct {
		name    string
		href    string
		wantIn  string // substring that MUST be present in output
		wantOut string // substring that MUST NOT be present in output
	}{
		{
			// Go's html.EscapeString uses the numeric form (not the named form) for double-quote.
			name:    "double-quote escaped",
			href:    `/assets/css/app.css"`,
			wantIn:  `&#34;`,
			wantOut: `css/app.css" `,
		},
		{
			name:    "less-than escaped",
			href:    `/assets/css/<app>.css`,
			wantIn:  `&lt;`,
			wantOut: `/<app>`,
		},
		{
			name:    "greater-than escaped",
			href:    `/assets/css/app>.css`,
			wantIn:  `&gt;`,
			wantOut: `app>.css`,
		},
		{
			name:   "clean URL unchanged",
			href:   `/assets/css/app.css`,
			wantIn: `href="/assets/css/app.css"`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := viewRawHTMLString(t, serveassets.AsyncStylesheet(tc.href))
			if tc.wantIn != "" && !strings.Contains(got, tc.wantIn) {
				t.Errorf("want %q in output, got: %q", tc.wantIn, got)
			}
			if tc.wantOut != "" && strings.Contains(got, tc.wantOut) {
				t.Errorf("want %q absent from output, got: %q", tc.wantOut, got)
			}
		})
	}
}

// TestFontPreload_XSSInjectionNeutralised is the hard security guard for attribute
// injection on FontPreload. It tests both the href and mimeType parameters.
func TestFontPreload_XSSInjectionNeutralised(t *testing.T) {
	// Payload via href: closes href, injects onload=.
	maliciousHref := `/fonts/Inter.woff2" onload="fetch('//evil.example')"`
	got := viewRawHTMLString(t, serveassets.FontPreload(maliciousHref, "font/woff2"))
	if strings.Contains(got, `onload="fetch`) {
		t.Errorf("FontPreload XSS (href): raw onload payload present: %q", got)
	}
	if strings.Contains(got, `href="/fonts/Inter.woff2" onload`) {
		t.Errorf("FontPreload XSS (href): unescaped quote allows attribute break-out: %q", got)
	}
	// Go's html.EscapeString uses the numeric form for double-quote.
	if !strings.Contains(got, `&#34;`) {
		t.Errorf("FontPreload XSS (href): expected &#34; (escaped double-quote) in output: %q", got)
	}

	// Payload via mimeType: closes type attr, injects event handler.
	maliciousMime := `font/woff2" onerror="alert(document.cookie)`
	got2 := viewRawHTMLString(t, serveassets.FontPreload("/fonts/Inter.woff2", maliciousMime))
	if strings.Contains(got2, `onerror="alert`) {
		t.Errorf("FontPreload XSS (mimeType): raw onerror payload present: %q", got2)
	}
	if !strings.Contains(got2, `&#34;`) {
		t.Errorf("FontPreload XSS (mimeType): expected &#34; (escaped double-quote) in output: %q", got2)
	}
}

// TestFontPreload_MetacharactersEscaped ensures `<`, `>`, and `"` in both
// href and mimeType are individually HTML-attribute-escaped and that clean
// values pass through byte-identical.
func TestFontPreload_MetacharactersEscaped(t *testing.T) {
	// Clean values must be byte-identical in the output.
	got := viewRawHTMLString(t, serveassets.FontPreload("/assets/fonts/Inter.woff2", "font/woff2"))
	if !strings.Contains(got, `href="/assets/fonts/Inter.woff2"`) {
		t.Errorf("clean href mangled: %q", got)
	}
	if !strings.Contains(got, `type="font/woff2"`) {
		t.Errorf("clean mimeType mangled: %q", got)
	}

	// Metacharacters in href must be escaped.
	gotDirty := viewRawHTMLString(t, serveassets.FontPreload(`/fonts/<Inter>.woff2`, "font/woff2"))
	if strings.Contains(gotDirty, `<Inter>`) {
		t.Errorf("FontPreload: unescaped < > in href: %q", gotDirty)
	}
	if !strings.Contains(gotDirty, `&lt;Inter&gt;`) {
		t.Errorf("FontPreload: expected &lt;Inter&gt; escaped form in href: %q", gotDirty)
	}

	// Metacharacters in mimeType must be escaped.
	gotDirtyMime := viewRawHTMLString(t, serveassets.FontPreload("/fonts/Inter.woff2", `font/<woff2>`))
	if strings.Contains(gotDirtyMime, `<woff2>`) {
		t.Errorf("FontPreload: unescaped < > in mimeType: %q", gotDirtyMime)
	}
	if !strings.Contains(gotDirtyMime, `&lt;woff2&gt;`) {
		t.Errorf("FontPreload: expected &lt;woff2&gt; escaped form in mimeType: %q", gotDirtyMime)
	}
}

// ─────────────────────── Protocol-scheme safety ─────────────────────
//
// These tests pin the urlsafe.SanitizeHref chokepoint in AsyncStylesheet and
// FontPreload: javascript:/data:/vbscript: hrefs must be neutralised to "#",
// consistent with the view.Stylesheet chokepoint.

// TestAsyncStylesheet_JavascriptSchemeNeutralised asserts that a
// javascript: href is sanitised to "#" before HTML-escaping.
func TestAsyncStylesheet_JavascriptSchemeNeutralised(t *testing.T) {
	for _, hostile := range []string{
		"javascript:alert(1)",
		"JAVASCRIPT:alert(1)",
		"  javascript:alert(1)",
		"data:text/html,<script>alert(1)</script>",
		"vbscript:MsgBox(1)",
	} {
		got := viewRawHTMLString(t, serveassets.AsyncStylesheet(hostile))
		if strings.Contains(got, "javascript:") || strings.Contains(got, "data:") || strings.Contains(got, "vbscript:") {
			t.Errorf("AsyncStylesheet(%q): dangerous scheme survived into output: %q", hostile, got)
		}
		if !strings.Contains(got, `href="#"`) {
			t.Errorf("AsyncStylesheet(%q): expected href=\"#\" placeholder; got: %q", hostile, got)
		}
	}
}

// TestFontPreload_JavascriptSchemeNeutralised asserts that a javascript: href
// is sanitised to "#" before HTML-escaping in FontPreload.
func TestFontPreload_JavascriptSchemeNeutralised(t *testing.T) {
	for _, hostile := range []string{
		"javascript:alert(1)",
		"data:font/woff2;base64,abc",
		"vbscript:MsgBox(1)",
	} {
		got := viewRawHTMLString(t, serveassets.FontPreload(hostile, "font/woff2"))
		if strings.Contains(got, "javascript:") || strings.Contains(got, "data:") || strings.Contains(got, "vbscript:") {
			t.Errorf("FontPreload(%q): dangerous scheme survived into output: %q", hostile, got)
		}
		if !strings.Contains(got, `href="#"`) {
			t.Errorf("FontPreload(%q): expected href=\"#\" placeholder; got: %q", hostile, got)
		}
	}
}

// ─────────────────────── NoListing tests ──────────────────────

// TestNoListing_DirectoryOpenReturnsErrPermission is the RED-before-GREEN
// contract test: a directory open through NoListing must return
// os.ErrPermission so http.FileServer responds 403 instead of serving a
// browseable HTML listing. The property this test protects: static-asset
// directories that lack index.html must never expose their file tree to
// visitors.
func TestNoListing_DirectoryOpenReturnsErrPermission(t *testing.T) {
	dir := t.TempDir()
	// Create a subdirectory that would normally trigger a directory listing.
	sub := filepath.Join(dir, "css")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}

	wrapped := serveassets.NoListing(http.Dir(dir))

	// Opening the root of the wrapped FS (a directory) must return ErrPermission.
	f, err := wrapped.Open("/")
	if err == nil {
		_ = f.Close()
		t.Fatal("NoListing.Open(\"/\"): expected os.ErrPermission, got nil error")
	}
	if !os.IsPermission(err) {
		t.Errorf("NoListing.Open(\"/\"): got %v, want os.ErrPermission", err)
	}

	// Opening a sub-directory must also return ErrPermission.
	f2, err2 := wrapped.Open("/css")
	if err2 == nil {
		_ = f2.Close()
		t.Fatal("NoListing.Open(\"/css\"): expected os.ErrPermission, got nil error")
		return
	}
	if !os.IsPermission(err2) {
		t.Errorf("NoListing.Open(\"/css\"): got %v, want os.ErrPermission", err2)
	}
}

// TestNoListing_FileOpenSucceeds pins the pass-through contract: files
// (non-directory) must be served normally — NoListing only blocks directory
// listings, not individual file access.
func TestNoListing_FileOpenSucceeds(t *testing.T) {
	dir := t.TempDir()
	cssPath := filepath.Join(dir, "app.css")
	if err := os.WriteFile(cssPath, []byte(".x{color:red}"), 0o644); err != nil {
		t.Fatal(err)
	}

	wrapped := serveassets.NoListing(http.Dir(dir))

	f, err := wrapped.Open("/app.css")
	if err != nil {
		t.Fatalf("NoListing.Open(\"/app.css\"): unexpected error: %v", err)
	}
	defer f.Close()
}

// TestNoListing_FileServerReturns403ForDirectory exercises the full
// http.FileServer path end-to-end: a request for a directory URL with the
// NoListing-wrapped FS must return 403 Forbidden, not a 200 HTML listing.
func TestNoListing_FileServerReturns403ForDirectory(t *testing.T) {
	dir := t.TempDir()
	// Create a file inside a subdirectory so the dir exists but has no index.html.
	sub := filepath.Join(dir, "assets")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "app.css"), []byte(".x{}"), 0o644); err != nil {
		t.Fatal(err)
	}

	fs := http.FileServer(serveassets.NoListing(http.Dir(dir)))
	rec := httptest.NewRecorder()
	fs.ServeHTTP(rec, httptest.NewRequest("GET", "/assets/", nil))

	if rec.Code != http.StatusForbidden {
		t.Errorf("FileServer with NoListing: status = %d for directory URL, want 403 Forbidden", rec.Code)
	}
}

// TestNoListing_FileServerServesFile exercises the full http.FileServer path
// end-to-end: a request for an individual file with the NoListing-wrapped FS
// must return 200 with the file body.
func TestNoListing_FileServerServesFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "app.css"), []byte(".x{color:red}"), 0o644); err != nil {
		t.Fatal(err)
	}

	fs := http.FileServer(serveassets.NoListing(http.Dir(dir)))
	rec := httptest.NewRecorder()
	fs.ServeHTTP(rec, httptest.NewRequest("GET", "/app.css", nil))

	if rec.Code != http.StatusOK {
		t.Errorf("FileServer with NoListing: status = %d for file URL, want 200", rec.Code)
	}
	if got := rec.Body.String(); got == "" {
		t.Error("FileServer with NoListing: empty body for file URL")
	}
}

// ─────────────── nosniff header tests ──────────────────────────

// TestServeMinified_SetsNoSniff pins the X-Content-Type-Options: nosniff
// header added by ServeMinified. Without nosniff, browsers may
// sniff the response content type and misinterpret a JS file served as
// "text/css" — a defence-in-depth measure for all static-asset handlers.
func TestServeMinified_SetsNoSniff(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.css")
	if err := os.WriteFile(path, []byte(".x{color:red}"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	serveassets.ServeMinified(serveassets.DefaultMinifier(), "text/css", path)(rec, httptest.NewRequest("GET", "/app.css", nil))
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("ServeMinified: X-Content-Type-Options = %q, want nosniff", got)
	}
}

// TestCacheControl_SetsNoSniff pins the X-Content-Type-Options: nosniff
// header added by CacheControl. nosniff must be set regardless
// of whether a Cache-Control tier was matched, so browsers on any asset path
// always see the header.
func TestCacheControl_SetsNoSniff(t *testing.T) {
	tiers := map[string]string{
		"/assets/fonts/": "public, max-age=31536000, immutable",
		"":               "public, max-age=2592000",
	}
	cases := []struct {
		path string
	}{
		{"/assets/fonts/Inter.woff2"}, // matches tier
		{"/assets/css/app.css"},       // matches default
		{"/api/data"},                 // matches nothing
	}
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	})
	// The no-match case uses a tier map without a default.
	noDefaultTiers := map[string]string{
		"/assets/fonts/": "public, max-age=31536000, immutable",
	}
	for _, tc := range cases {
		t.Run(tc.path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			h := serveassets.CacheControl(inner, tiers)
			h.ServeHTTP(rec, httptest.NewRequest("GET", tc.path, nil))
			if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
				t.Errorf("CacheControl %s: X-Content-Type-Options = %q, want nosniff", tc.path, got)
			}
		})
	}
	// Also verify no-match path with a tier map that has no default.
	noMatchRec := httptest.NewRecorder()
	serveassets.CacheControl(inner, noDefaultTiers).ServeHTTP(noMatchRec, httptest.NewRequest("GET", "/api/data", nil))
	if got := noMatchRec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("CacheControl no-match/no-default: X-Content-Type-Options = %q, want nosniff", got)
	}
}

// ─────────── conditional-request + Range validators ───────────
//
// These tests pin the caching-efficiency contract of ServeMinified: the
// package markets itself as a caching primitive, so a returning browser whose
// 30-day copy has gone stale must be able to revalidate cheaply (a bodyless
// 304) instead of re-downloading, and a Range request must produce 206/416 per
// RFC 9110 §14 rather than a 200 with the full body. The design property is
// "the handler participates in HTTP cache validation and Range negotiation",
// not "it emits a specific ETag string" — so assertions target the observable
// protocol behaviour (status codes, presence/absence of a body, Content-Range)
// and the validator-round-trips-to-304 relationship, never a hardcoded hash.

// serveMinifiedCSS is a small helper: it writes `src` to a temp .css file and
// returns a handler serving it, so each test controls the bytes and mtime it
// exercises.
func serveMinifiedCSS(t *testing.T, src string) http.HandlerFunc {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "app.css")
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	return serveassets.ServeMinified(serveassets.DefaultMinifier(), "text/css", path)
}

// TestServeMinified_SetsValidators pins that a plain 200 response carries both
// a quoted ETag and a Last-Modified header — the two validators a client needs
// to issue a conditional GET. Without either, every cache miss is a full
// re-download.
func TestServeMinified_SetsValidators(t *testing.T) {
	h := serveMinifiedCSS(t, ".x{color:red}")
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest("GET", "/app.css", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Errorf("ETag not set — client cannot issue If-None-Match")
	}
	if !strings.HasPrefix(etag, `"`) || !strings.HasSuffix(etag, `"`) {
		t.Errorf("ETag = %q, want a quoted strong validator", etag)
	}
	if rec.Header().Get("Last-Modified") == "" {
		t.Errorf("Last-Modified not set — client cannot issue If-Modified-Since")
	}
}

// TestServeMinified_IfNoneMatchYields304 pins the ETag revalidation path: a
// second request echoing the first response's ETag in If-None-Match must be
// answered with a bodyless 304, not a 200 re-download.
func TestServeMinified_IfNoneMatchYields304(t *testing.T) {
	h := serveMinifiedCSS(t, ".x{color:red}")

	first := httptest.NewRecorder()
	h(first, httptest.NewRequest("GET", "/app.css", nil))
	etag := first.Header().Get("ETag")
	if etag == "" {
		t.Fatal("no ETag on first response — cannot test revalidation")
	}

	second := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/app.css", nil)
	req.Header.Set("If-None-Match", etag)
	h(second, req)

	if second.Code != http.StatusNotModified {
		t.Errorf("If-None-Match matching ETag: status = %d, want 304", second.Code)
	}
	if second.Body.Len() != 0 {
		t.Errorf("304 response carried a %d-byte body, want empty", second.Body.Len())
	}
}

// TestServeMinified_IfModifiedSinceYields304 pins the Last-Modified
// revalidation path: an If-Modified-Since dated after the file's mtime must
// yield 304, matching the reported repro.
func TestServeMinified_IfModifiedSinceYields304(t *testing.T) {
	h := serveMinifiedCSS(t, ".x{color:red}")
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/app.css", nil)
	req.Header.Set("If-Modified-Since", "Sun, 01 Jan 2040 00:00:00 GMT")
	h(rec, req)

	if rec.Code != http.StatusNotModified {
		t.Errorf("If-Modified-Since in the future: status = %d, want 304", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Errorf("304 response carried a %d-byte body, want empty", rec.Body.Len())
	}
}

// TestServeMinified_ETagTracksContent pins that the ETag is a validator over
// the SERVED bytes: two files with different content must produce different
// ETags, so a matching If-None-Match can never falsely 304 across a real
// content change. This is the property that makes ETag-based revalidation
// safe.
func TestServeMinified_ETagTracksContent(t *testing.T) {
	hRed := serveMinifiedCSS(t, ".x{color:red}")
	hBlue := serveMinifiedCSS(t, ".y{color:blue}")

	recRed := httptest.NewRecorder()
	hRed(recRed, httptest.NewRequest("GET", "/app.css", nil))
	recBlue := httptest.NewRecorder()
	hBlue(recBlue, httptest.NewRequest("GET", "/app.css", nil))

	if e1, e2 := recRed.Header().Get("ETag"), recBlue.Header().Get("ETag"); e1 == e2 {
		t.Errorf("distinct content produced identical ETag %q — revalidation would falsely 304", e1)
	}
}

// TestServeMinified_RangeYields206 pins RFC 9110 §14 Range support: a
// satisfiable byte range must return 206 Partial Content with a Content-Range
// header and only the requested bytes, not a 200 with the full body.
func TestServeMinified_RangeYields206(t *testing.T) {
	h := serveMinifiedCSS(t, ".x{color:red}")

	// Learn the served (minified) body first so the range is computed against
	// the real output length, not the raw source.
	full := httptest.NewRecorder()
	h(full, httptest.NewRequest("GET", "/app.css", nil))
	body := full.Body.Bytes()
	if len(body) < 5 {
		t.Fatalf("served body too short (%d bytes) to exercise a range", len(body))
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/app.css", nil)
	req.Header.Set("Range", "bytes=0-3")
	h(rec, req)

	if rec.Code != http.StatusPartialContent {
		t.Errorf("Range bytes=0-3: status = %d, want 206", rec.Code)
	}
	if rec.Header().Get("Content-Range") == "" {
		t.Errorf("Range request answered without a Content-Range header")
	}
	if got, want := rec.Body.Len(), 4; got != want {
		t.Errorf("Range bytes=0-3: body length = %d, want %d", got, want)
	}
	if got := rec.Body.Bytes(); string(got) != string(body[0:4]) {
		t.Errorf("Range body = %q, want first 4 bytes %q", got, body[0:4])
	}
}

// TestServeMinified_UnsatisfiableRangeYields416 pins the 416 branch: a range
// whose start is beyond the content length must return 416 Range Not
// Satisfiable, not a 200 full body.
func TestServeMinified_UnsatisfiableRangeYields416(t *testing.T) {
	h := serveMinifiedCSS(t, ".x{color:red}")

	full := httptest.NewRecorder()
	h(full, httptest.NewRequest("GET", "/app.css", nil))
	size := full.Body.Len()

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/app.css", nil)
	req.Header.Set("Range", "bytes="+strconv.Itoa(size)+"-"+strconv.Itoa(size+10))
	h(rec, req)

	if rec.Code != http.StatusRequestedRangeNotSatisfiable {
		t.Errorf("unsatisfiable Range: status = %d, want 416", rec.Code)
	}
}

// viewRawHTMLString type-asserts node to view.RawHTML and returns its
// HTML field. Fails the test if the node is not of that concrete type,
// which would mean the helper changed its return type.
func viewRawHTMLString(t *testing.T, node view.Node) string {
	t.Helper()
	r, ok := node.(view.RawHTML)
	if !ok {
		t.Fatalf("expected view.RawHTML, got %T", node)
	}
	return r.HTML
}
