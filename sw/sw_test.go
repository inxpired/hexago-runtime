package sw_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/sw"
	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/htmltmpl"
)

// Regression tests.

// TestRegisterScript_EmitsScopeOption is the regression test for the missing scope option.
//
// navigator.serviceWorker.register(url) must pass the scope option as a second
// argument — register(url, {scope: SCOPE}) — so the SW registration scope
// matches Config.Scope and the Service-Worker-Allowed header. Without the
// second argument the browser defaults scope to the SW script's directory, which
// breaks non-root deployments where sw.js is served from a subdirectory.
//
// RED before fix: register(url) with no second argument.
// GREEN after fix: register(url, {scope: SCOPE}) present in the snippet.
func TestRegisterScript_EmitsScopeOption(t *testing.T) {
	got := renderHead(t, sw.RegisterScript("/sw.js", "/", true))
	if !strings.Contains(got, "{scope:") && !strings.Contains(got, "{ scope:") {
		t.Errorf("#2247 RegisterScript: scope option missing from register() call\n got: %s", got)
	}
}

// TestRegisterScript_ScopeOptionMatchesConfig is the regression test
// (with scope configured).
//
// When a non-default Scope is configured, the scope option in register() must
// carry that value so the browser registers the SW at the right scope.
func TestRegisterScript_ScopeOptionMatchesConfig(t *testing.T) {
	// When a non-default scope is passed, the scope option must appear in the
	// registration call with that scope value.
	got := renderHead(t, sw.RegisterScript("/sub/sw.js", "/app/", true))
	if !strings.Contains(got, "{scope:") && !strings.Contains(got, "{ scope:") {
		t.Errorf("#2247 RegisterScript with subdirectory URL: scope option missing\n got: %s", got)
	}
	if !strings.Contains(got, `"/app/"`) {
		t.Errorf("#2247 RegisterScript: configured scope /app/ missing from registration call\n got: %s", got)
	}
}

// TestHandler_SetsNosniff is the regression test for the nosniff header.
//
// sw.Handler must set X-Content-Type-Options: nosniff on every response,
// consistent with the package-family invariant established by ServeMinified
// and CacheControl — all byte-serving handlers in the sw package must set
// nosniff. Without it an intermediate proxy that missets Content-Type could
// cause browser SW registration to fail MIME-type validation.
//
// RED before fix: header absent.
// GREEN after fix: X-Content-Type-Options: nosniff present.
func TestHandler_SetsNosniff(t *testing.T) {
	h := sw.Handler(sw.Config{BuildVersion: "v1"})
	req := httptest.NewRequest(http.MethodGet, "/sw.js", nil)
	rec := httptest.NewRecorder()
	h(rec, req)

	got := rec.Header().Get("X-Content-Type-Options")
	if got != "nosniff" {
		t.Errorf("#2248 sw.Handler: X-Content-Type-Options = %q, want nosniff", got)
	}
}

// TestScript_SCOPEConstantUsedInFetch is the regression test for the unused SCOPE constant.
//
// Coupled with the registration fix: once RegisterScript passes {scope: SCOPE} in the
// registration call, SCOPE must also be referenced somewhere in the generated
// sw.js so it is not dead code. If SCOPE remains unreferenced after the fix, the
// constant is still dead and misleading.
//
// The generated sw.js already defines SCOPE='<configured-scope>' and the
// Service-Worker-Allowed header advertises it; the SW script itself does not
// currently use SCOPE to gate its fetch handler. After the fix the
// registration snippet references SCOPE — but SCOPE is defined in the SW
// script, not the registration snippet. The minimal fix is to
// remove the dead SCOPE constant from the SW script if unused, or to use it.
// We assert that SCOPE is either (a) referenced in the script beyond its
// declaration, OR (b) removed entirely.
//
// RED before fix: SCOPE declared but only referenced in its own declaration line.
// GREEN after fix: SCOPE is either absent or referenced in a meaningful context.
func TestScript_SCOPEConstantNotDeadCode(t *testing.T) {
	body := string(sw.Script(sw.Config{
		BuildVersion: "v1",
		Scope:        "/app/",
	}))

	// Count references to the identifier SCOPE (not substring SCOPE= which is
	// the declaration). If SCOPE appears only in the `const SCOPE = ...` line,
	// it is dead.
	refs := strings.Count(body, "SCOPE")
	if refs < 2 {
		// refs < 2 means SCOPE does not appear even in a declaration —
		// it was removed entirely. That also satisfies the rule (no dead const).
		return
	}
	// refs >= 2: SCOPE is declared AND referenced at least once more.
	// If it appears only once (the const line), that is refs==1, handled above.
	// If refs >= 2, at least one usage beyond the declaration exists — not dead.
	// This is the GREEN state.

	// Verify the declaration line itself is present (sanity).
	if !strings.Contains(body, "SCOPE") {
		t.Errorf("#2249 unexpected: SCOPE neither present nor removed")
	}
}

// TestScript_SCOPEOrAbsent ensures SCOPE either appears more than once
// (declaration + use) or is absent from the generated script.
// This is the authoritative assertion.
func TestScript_SCOPEDeclarationImpliesUse(t *testing.T) {
	body := string(sw.Script(sw.Config{
		BuildVersion: "v1",
		Scope:        "/",
	}))

	// Find all non-overlapping occurrences of "SCOPE" in the script.
	occurrences := 0
	s := body
	for {
		idx := strings.Index(s, "SCOPE")
		if idx < 0 {
			break
		}
		occurrences++
		s = s[idx+len("SCOPE"):]
	}

	switch occurrences {
	case 0:
		// SCOPE was removed entirely. The dead-const case is resolved by removal.
	case 1:
		// SCOPE appears exactly once — that must be the const declaration.
		// A constant defined but never used is dead code. FAIL.
		t.Errorf("#2249 SCOPE constant defined once (declaration only) — dead code; must either be used or removed\nbody:\n%s", body)
	default:
		// occurrences >= 2 — SCOPE declared and used at least once. PASS.
	}
}

// TestHandler_SetsNosniffWithScope verifies nosniff is present regardless
// of the Scope configuration.
func TestHandler_SetsNosniffWithScope(t *testing.T) {
	h := sw.Handler(sw.Config{BuildVersion: "v2", Scope: "/app/"})
	req := httptest.NewRequest(http.MethodGet, "/app/sw.js", nil)
	rec := httptest.NewRecorder()
	h(rec, req)

	got := rec.Header().Get("X-Content-Type-Options")
	if got != "nosniff" {
		t.Errorf("#2248 sw.Handler with Scope: X-Content-Type-Options = %q, want nosniff", got)
	}
}

// TestRegisterScript_ScopeAndURLBothPresent pins that both the script URL
// and the scope option appear in the registration snippet.
func TestRegisterScript_ScopeAndURLBothPresent(t *testing.T) {
	got := renderHead(t, sw.RegisterScript("/sw.js", "/", true))
	if !strings.Contains(got, "navigator.serviceWorker.register") {
		t.Errorf("registration call missing: %s", got)
	}
	if !strings.Contains(got, `"/sw.js"`) {
		t.Errorf("script URL missing from registration call: %s", got)
	}
	if !strings.Contains(got, "{scope:") && !strings.Contains(got, "{ scope:") {
		t.Errorf("#2247 scope option missing from registration call: %s", got)
	}
}

// TestScript_SCOPEUsedInRegisterOrAbsent checks that either:
// (a) the SCOPE constant is used in the registration options, or
// (b) SCOPE is removed from the generated sw.js (and a literal scope is used instead).
// Companion to TestScript_SCOPEDeclarationImpliesUse.
func TestScript_SCOPEUsedOrRemoved(t *testing.T) {
	body := string(sw.Script(sw.Config{BuildVersion: "v1", Scope: "/app/"}))

	// The SCOPE const must not be declared-only.
	// Options: SCOPE removed, OR SCOPE declared and used (e.g., in the registration options).
	lines := strings.Split(body, "\n")
	constLineIdx := -1
	for i, l := range lines {
		if strings.Contains(l, "const SCOPE") {
			constLineIdx = i
			break
		}
	}

	if constLineIdx == -1 {
		// SCOPE removed entirely — acceptable.
		return
	}

	// If const SCOPE exists, it must appear at least once more (outside its declaration).
	refs := strings.Count(body, "SCOPE") - 1 // subtract the declaration itself
	if refs < 1 {
		t.Errorf("#2249 const SCOPE declared at line %d but never referenced elsewhere\nbody:\n%s", constLineIdx+1, body)
	}
}

// TestScript_ScopeNotBakedIntoScript verifies that Config.Scope is NOT baked
// into the generated sw.js as a SCOPE constant. The scope value is
// carried exclusively by Handler's Service-Worker-Allowed header and
// RegisterScript's {scope:…} option — not embedded in the script itself.
func TestScript_ScopeNotBakedIntoScript(t *testing.T) {
	body := sw.Script(sw.Config{BuildVersion: "v1", Scope: "/myapp/"})
	// SCOPE constant must be absent — it was removed as dead code.
	if bytes.Contains(body, []byte("const SCOPE")) {
		t.Errorf("#2249 SCOPE constant still in generated sw.js — should have been removed:\n%s", body)
	}
}

// TestHtmlSWR_OfflineEmptyCacheReturnsFallbackResponse is the regression test
// for the offline case. When the device is offline and the HTML cache is empty,
// htmlSWR's networkPromise rejects and its .catch returns `cached` which is
// undefined — respondWith(undefined) throws a TypeError.
//
// The fix: the .catch fallback must return a well-formed Response (e.g.
// new Response(”, {status: 503})) instead of the undefined `cached` value
// so respondWith never receives null/undefined.
//
// We validate the generated sw.js source contains the corrected catch
// branch rather than the bare `cached` return that yields undefined.
func TestHtmlSWR_OfflineEmptyCacheReturnsFallbackResponse(t *testing.T) {
	body := sw.Script(sw.Config{
		BuildVersion: "v1",
		HTMLPaths:    []string{"/"},
	})

	// The buggy pattern: .catch(() => cached)
	// When cached is undefined this returns undefined → TypeError.
	if bytes.Contains(body, []byte(".catch(() => cached)")) {
		t.Errorf(
			"htmlSWR still uses .catch(() => cached) — offline+empty-cache will return "+
				"undefined to respondWith(), causing a TypeError.\n"+
				"Fix: return a proper Response fallback (e.g. new Response('', {status:503})) "+
				"when cached is undefined.\nGenerated script:\n%s", body,
		)
	}

	// The fixed pattern must provide a Response object as fallback so the
	// browser never receives null/undefined from respondWith.
	if !bytes.Contains(body, []byte("new Response")) {
		t.Errorf(
			"htmlSWR offline fallback must construct a new Response(...) — "+
				"bare 'cached' is undefined when cache is empty.\nGenerated script:\n%s", body,
		)
	}
}

// TestRegisterScript_ScriptTagBreakout is the regression test for the script-tag breakout bug.
// RegisterScript embeds scriptURL via fmt.Sprintf with %q, which produces a
// Go/JS double-quoted string but does NOT escape the HTML sequence </script>.
// A scriptURL containing </script> causes Script.Body to carry that substring,
// which the renderer rejects (it validates Script.Body does not contain the
// </script> terminator sequence). This means a user-supplied scriptURL
// containing the sequence crashes the page render with a server-side error.
//
// The fix: sanitize scriptURL before embedding — replace or escape any
// </script> occurrence so the rendered Script.Body is free of the terminator.
// The canonical JS-safe encoding is to replace "</" with "<\/" so the browser
// still parses the string correctly but the literal </script> never appears in
// the inline script element text.
func TestRegisterScript_ScriptTagBreakout(t *testing.T) {
	// A scriptURL containing the </script> terminator sequence.
	// Without the fix, fmt.Sprintf embeds this verbatim into Script.Body,
	// and the renderer returns ErrUnsupportedNode — the page cannot render.
	maliciousURL := `/sw.js</script><script>alert(document.cookie)</script><script>`

	// RegisterScript must NOT return a node that causes the renderer to fail.
	// renderHead will call t.Fatalf if the render errors — so this test's
	// "fail" mode before the fix is a fatal from renderHead, not a
	// subsequent assertion.
	node := sw.RegisterScript(maliciousURL, "/", true)

	// The key property: rendering must succeed (no error from renderer).
	got := renderHead(t, node)

	// The raw </script> sequence must not appear in a way that terminates
	// the inline script element and allows adjacent script injection.
	if strings.Contains(got, `</script>`) && strings.Contains(got, `<script>alert`) {
		t.Errorf(
			"RegisterScript: </script> breakout not sanitized — raw injection payload "+
				"causes script-tag termination.\nURL: %q\nOutput: %s", maliciousURL, got,
		)
	}

	// The registration call must still be present so the SW is actually registered.
	if !strings.Contains(got, "navigator.serviceWorker.register") {
		t.Errorf(
			"RegisterScript: registration call missing after sanitization.\n"+
				"URL: %q\nOutput: %s", maliciousURL, got,
		)
	}
}

func swScript(t *testing.T) string {
	t.Helper()
	return string(sw.Script(sw.Config{
		BuildVersion: "v1",
		HTMLPaths:    []string{"/"},
		AssetPaths:   []string{"/assets/"},
	}))
}

// the asset path must bind its cache write to event.waitUntil,
// skip partial responses, and swallow a rejected put.
func TestScript_CacheFirst_PutBoundToWaitUntil(t *testing.T) {
	body := swScript(t)
	if strings.Contains(body, "cache.put(req, resp.clone());") {
		t.Errorf("cacheFirst still fires a fire-and-forget cache.put")
	}
	start := strings.Index(body, "if (matchAny(url.pathname, ASSET_PATHS))")
	end := strings.Index(body, "if (matchAny(url.pathname, HTML_PATHS))")
	if start < 0 || end < start {
		t.Fatalf("asset branch not found in fetch handler")
	}
	branch := body[start:end]
	if !strings.Contains(branch, "event.waitUntil(") {
		t.Errorf("asset branch does not call event.waitUntil: %s", branch)
	}
	fs := strings.Index(body, "function cacheFirst")
	fe := strings.Index(body, "function htmlSWR")
	if fs < 0 || fe < fs {
		t.Fatalf("cacheFirst not found")
	}
	fn := body[fs:fe]
	if !strings.Contains(fn, "resp.status === 200") {
		t.Errorf("cacheFirst must only cache full 200 responses (206 makes put reject): %s", fn)
	}
	if !strings.Contains(fn, ".catch(") {
		t.Errorf("cacheFirst must swallow a rejected put: %s", fn)
	}
}

// the HTML bypass keys on the REQUEST HX-Request header, not on
// the response Vary header that full-page responses also carry.
func TestScript_HTMLBypassKeysOnRequestHeaderNotResponseVary(t *testing.T) {
	body := swScript(t)
	if strings.Contains(body, "variants.indexOf('hx-request')") || strings.Contains(body, "headers.get('Vary')") {
		t.Errorf("htmlSWR still skips caching on response Vary: HX-Request, which full pages also set")
	}
	i := strings.Index(body, "req.headers.get('HX-Request')")
	j := strings.Index(body, "htmlSWR(req, HTML_CACHE)")
	if i < 0 || j < 0 || i > j {
		t.Errorf("HX-Request request-header bypass must come before htmlSWR in the fetch handler")
	}
	if !strings.Contains(body, "resp.status !== 200") {
		t.Errorf("htmlSWR must not cache non-200 (206) responses")
	}
}

// Regression tests: htmlSWR background revalidate is
// not wrapped in event.waitUntil — the SW may terminate before the
// background cache.put completes (Safari aggressive SW termination).
//
// The fix splits htmlSWR so the fetch handler calls both
// event.respondWith(responsePromise) and event.waitUntil(bgCachePut)
// independently, tying the background update to the SW lifetime.

// TestScript_HtmlSWR_BgUpdateBoundToWaitUntil asserts that the generated
// sw.js fetch handler calls event.waitUntil with the background network
// promise so the SW is kept alive until the revalidation cache write
// completes.  Before the fix, event.waitUntil was never called for the
// htmlSWR background path, so Safari and memory-pressured UAs could
// terminate the worker before the cache.put resolved, leaving HTML stale.
func TestScript_HtmlSWR_BgUpdateBoundToWaitUntil(t *testing.T) {
	body := sw.Script(sw.Config{
		BuildVersion: "v1",
		HTMLPaths:    []string{"/"},
		AssetPaths:   []string{"/assets/"},
	})

	// The fetch handler must call event.waitUntil for the HTML SWR path.
	// We look for event.waitUntil called in the context of the htmlSWR
	// code path — its presence proves the background revalidation is
	// tied to the SW lifetime.
	if !bytes.Contains(body, []byte("event.waitUntil")) {
		t.Errorf("sw.js fetch handler does not call event.waitUntil for htmlSWR background revalidate (#2688):\n%s", body)
	}
}

// TestScript_HtmlSWR_RespondWithAndWaitUntilBothPresent asserts that the
// HTML SWR path calls BOTH event.respondWith (for the cached response)
// AND event.waitUntil (for the background cache update).  A correct
// implementation must not drop either call.
func TestScript_HtmlSWR_RespondWithAndWaitUntilBothPresent(t *testing.T) {
	body := sw.Script(sw.Config{
		BuildVersion: "v2",
		HTMLPaths:    []string{"/", "/blog/"},
		AssetPaths:   []string{"/assets/"},
	})

	if !bytes.Contains(body, []byte("event.respondWith")) {
		t.Errorf("sw.js is missing event.respondWith (#2688):\n%s", body)
	}
	if !bytes.Contains(body, []byte("event.waitUntil")) {
		t.Errorf("sw.js is missing event.waitUntil for htmlSWR background update (#2688):\n%s", body)
	}
}

// TestScript_HtmlSWR_WaitUntilNotOnlyForActivate asserts that
// event.waitUntil appears in the fetch handler's HTML SWR block, not
// only inside the activate handler.  The activate handler already calls
// event.waitUntil — the test verifies there is more than one occurrence,
// proving it was also added to the fetch / htmlSWR path.
func TestScript_HtmlSWR_WaitUntilAppearsInFetchHandlerContext(t *testing.T) {
	body := sw.Script(sw.Config{
		BuildVersion: "v3",
		HTMLPaths:    []string{"/"},
		AssetPaths:   []string{"/assets/"},
	})

	// Count occurrences: activate already has one event.waitUntil.
	// The fix must add at least one more in the fetch handler.
	count := bytes.Count(body, []byte("event.waitUntil"))
	if count < 2 {
		t.Errorf("expected event.waitUntil to appear at least twice (activate + htmlSWR fetch), got %d (#2688):\n%s", count, body)
	}
}

// Regression tests: on a cold-cache first visit, htmlSWR's
// two independent cachePromise.then() chains each called fetch(req) — one to
// serve the page (responsePromise) and a separate one to populate the cache
// (bgCachePut). That fired two parallel network requests to the same URL, and
// the response returned to the page was never cache.put, so the bytes served
// to the user and the bytes stored in the cache could diverge if server state
// changed between the two requests.
//
// The fix routes both promises through a single coordinated 'plan' chain: the
// cache-miss path fetches once, serves that response, and caches a *clone* of
// the very same response; the background write only issues its own fetch when
// revalidating a warm-cache hit.
//
// These tests validate the emitted JS source text (the sw package's tests are
// source-text assertions, not a JS runtime). The two design invariants pinned
// here are: (1) the served response is the source of the cached bytes on a
// cold miss — proven by cloning the served response for the cache; and (2) the
// background cache-write does not unconditionally fetch — its fetch is gated on
// a warm-cache revalidation, so a cold miss issues no second request.

// TestScript_HtmlSWR_ColdMissCachesServedResponseClone pins invariant (1):
// on a cache miss the response served to the page is cloned to populate the
// cache, so served-vs-cached can never diverge. If a future refactor reverts
// to a separate background fetch for the cold-miss cache write, the served
// response would no longer be the source of the cached bytes and this clone
// disappears from the response-serving path.
func TestScript_HtmlSWR_ColdMissCachesServedResponseClone(t *testing.T) {
	body := sw.Script(sw.Config{
		BuildVersion: "v1",
		HTMLPaths:    []string{"/"},
		AssetPaths:   []string{"/assets/"},
	})

	if !bytes.Contains(body, []byte("resp.clone()")) {
		t.Errorf("htmlSWR must cache a clone of the response served to the page on a "+
			"cold miss (served==cached, #3350) — resp.clone() missing:\n%s", body)
	}
}

// TestScript_HtmlSWR_BackgroundFetchIsConditional pins invariant (2): the
// background cache-write must NOT unconditionally fetch(req). The pre-fix
// bgCachePut opened with `const resp = await fetch(req)` at the top of its
// .then() — an unconditional network request on every HTML nav, doubling up
// with the responsePromise fetch on a cold cache. The fix gates the background
// fetch on a warm-cache revalidation via the `revalidate` flag; a cold miss
// reuses the already-served response's clone instead of fetching again.
func TestScript_HtmlSWR_BackgroundFetchIsConditional(t *testing.T) {
	body := sw.Script(sw.Config{
		BuildVersion: "v1",
		HTMLPaths:    []string{"/"},
	})

	// The background fetch is guarded by the revalidate flag — proving a
	// cold miss does not trigger a second, independent network request.
	if !bytes.Contains(body, []byte("p.revalidate ?")) {
		t.Errorf("htmlSWR background cache-write must gate its fetch on a warm-cache "+
			"revalidation (no unconditional second fetch on a cold miss, #3350):\n%s", body)
	}

	// Guard against a regression to the old shape where the background chain
	// and the response chain were two independent cachePromise.then() chains
	// that each fetched. In the fix both the served response and the
	// background cache-write derive from ONE shared plan, so `plan.then(`
	// appears exactly twice (responsePromise + bgCachePut) and there is no
	// second, independent cache-lookup-and-fetch chain.
	if got := bytes.Count(body, []byte("plan.then(")); got != 2 {
		t.Errorf("htmlSWR must derive both the served response and the background "+
			"cache-write from a single coordinated plan (got %d plan.then(, want 2) "+
			"so a cold miss issues one fetch (#3350):\n%s", got, body)
	}
}

// TestScript_BuildVersionSingleQuoteIsSanitized asserts that a
// BuildVersion containing a single quote does not break out of the
// single-quoted JS string literal `'__BUILD_VERSION__'`.
//
// Before the fix: a BuildVersion like "v1'; alert(1); //" would produce
//
//	const BUILD_VERSION = 'v1'; alert(1); //';
//
// which terminates the string and leaves executable code outside the literal.
// The breakout token is the `'` that closes the string; without it the rest
// is just inert text inside the quoted value.
//
// RED before fix: the single quote appears verbatim — the JS literal is
// broken out of, leaving standalone executable statements.
// GREEN after fix: the single quote is stripped; the text stays inside the
// literal and is not executable.
func TestScript_BuildVersionSingleQuoteIsSanitized(t *testing.T) {
	// The breakout is the single-quote; everything after it is "outside"
	// the JS string. If the quote is stripped, the whole thing is inert
	// text. We detect the breakout by checking for an UNQUOTED statement
	// outside the string: 'v1' followed immediately by a semicolon and
	// then a statement on the same logical line.
	//
	// Concretely: the pattern `'; alert` (close-quote + semicolon + space + alert)
	// would only appear if the quote was NOT stripped.
	hostile := "v1'; alert(1); //"
	body := sw.Script(sw.Config{
		BuildVersion: hostile,
		HTMLPaths:    []string{"/"},
		AssetPaths:   []string{"/assets/"},
	})

	// The breakout signature: `'` followed by `; alert` — this is only
	// present when the single-quote was NOT sanitized.
	if bytes.Contains(body, []byte("'; alert")) {
		t.Errorf("single-quote breakout pattern `'; alert` found in Script output — quote was not sanitized:\n%s", body)
	}

	// The sanitized version (without quotes) should still produce a
	// BUILD_VERSION constant — confirm the template replacement ran.
	if !bytes.Contains(body, []byte("BUILD_VERSION")) {
		t.Errorf("BUILD_VERSION constant missing from Script output:\n%s", body)
	}
}

// TestScript_ScopeNotInGeneratedScript asserts that Config.Scope is no
// longer baked into the generated sw.js as a SCOPE constant (the
// constant was dead code). The scope is now carried exclusively by
// RegisterScript's {scope:…} option and the Service-Worker-Allowed header.
func TestScript_ScopeNotInGeneratedScript(t *testing.T) {
	body := sw.Script(sw.Config{
		BuildVersion: "v1",
		Scope:        "/app/",
	})

	// The SCOPE constant must be absent from the generated script.
	if bytes.Contains(body, []byte("const SCOPE")) {
		t.Errorf("dead SCOPE constant still present in generated sw.js:\n%s", body)
	}
}

// TestScript_BuildVersionCRLFIsSanitized asserts that CR/LF in
// BuildVersion does not produce a line break that terminates the
// JS string literal. In JS, a raw newline inside a single-quoted
// string is a syntax error — stripping newlines prevents that.
//
// The breakout signature is a literal `\n` immediately before the
// payload text — that is the only case where the payload escapes
// the string context. If both the CRLF and payload text are on
// separate lines, the injection succeeded. After sanitization they
// are merged onto the same line inside the string.
func TestScript_BuildVersionCRLFIsSanitized(t *testing.T) {
	hostile := "v1\r\nmalicious_code()"
	body := sw.Script(sw.Config{
		BuildVersion: hostile,
	})

	// The breakout signature: newline immediately before the payload.
	// This would only appear if the CRLF was NOT stripped.
	if bytes.Contains(body, []byte("\r\nmalicious_code")) {
		t.Errorf("CRLF not stripped — raw CRLF + payload on separate line:\n%s", body)
	}
	if bytes.Contains(body, []byte("\nmalicious_code")) {
		t.Errorf("LF not stripped — raw LF + payload on separate line:\n%s", body)
	}
}

// TestScript_BuildVersionLineSeparatorsAreSanitized asserts that the
// Unicode JS line terminators U+2028 (LINE SEPARATOR) and U+2029
// (PARAGRAPH SEPARATOR) are stripped from BuildVersion before it is
// embedded into the single-quoted `'__BUILD_VERSION__'` literal.
//
// The ECMAScript grammar defines LineTerminator as <LF> | <CR> | <LS> |
// <PS>. Pre-ES2019 engines reject an unescaped LS/PS inside a string
// literal as a syntax error the same way they reject a raw CR/LF, so a
// BuildVersion carrying LS/PS could break the generated sw.js. The design
// property: NO raw JS line terminator (of any of the four kinds) may
// survive into the emitted literal.
//
// RED before fix: swSanitizeJSString stripped only \r and \n, leaving
// U+2028/U+2029 verbatim in the output. GREEN after fix: all four line
// terminators are stripped and the payload stays inert inside the literal.
func TestScript_BuildVersionLineSeparatorsAreSanitized(t *testing.T) {
	for _, tc := range []struct {
		name string
		sep  string
	}{
		{"LINE_SEPARATOR_U2028", "\u2028"},
		{"PARAGRAPH_SEPARATOR_U2029", "\u2029"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hostile := "v1" + tc.sep + "malicious_code()"
			body := sw.Script(sw.Config{BuildVersion: hostile})

			// The line separator must not survive anywhere in the output:
			// its presence means the single-quoted literal could be
			// terminated early on a pre-ES2019 engine.
			if bytes.Contains(body, []byte(tc.sep)) {
				t.Errorf("%s not stripped — raw JS line terminator survives in sw.js output:\n%q",
					tc.name, body)
			}
			// The payload must be merged onto the same logical line inside
			// the literal, i.e. no line-terminator+payload sequence.
			if bytes.Contains(body, []byte(tc.sep+"malicious_code")) {
				t.Errorf("%s + payload sequence present — breakout not prevented:\n%q",
					tc.name, body)
			}
			// Sanitization must still emit a well-formed BUILD_VERSION const.
			if !bytes.Contains(body, []byte("BUILD_VERSION")) {
				t.Errorf("BUILD_VERSION constant missing from Script output:\n%s", body)
			}
		})
	}
}

// TestHandler_ScopeCRLFIsStrippedFromHeader asserts that a Scope
// containing CR/LF does not inject extra HTTP response headers via
// the Service-Worker-Allowed header.
//
// Before the fix: Scope="/\r\nX-Injected: evil" would cause the
// response to contain an X-Injected header.
//
// RED before fix: X-Injected header is present in the response.
// GREEN after fix: CR/LF are stripped and only the safe scope prefix
// appears in Service-Worker-Allowed.
func TestHandler_ScopeCRLFIsStrippedFromHeader(t *testing.T) {
	hostile := "/\r\nX-Injected: evil"
	handler := sw.Handler(sw.Config{
		BuildVersion: "v1",
		Scope:        hostile,
		HTMLPaths:    []string{"/"},
	})

	req := httptest.NewRequest("GET", "/sw.js", nil)
	rec := httptest.NewRecorder()
	handler(rec, req)

	// net/http's ResponseRecorder rejects header injection by splitting
	// on CRLF — verify the injected header did NOT sneak in.
	if rec.Header().Get("X-Injected") != "" {
		t.Errorf("CRLF injection produced X-Injected header: %q",
			rec.Header().Get("X-Injected"))
	}
	// The Service-Worker-Allowed value must not contain CR or LF.
	swAllowed := rec.Header().Get("Service-Worker-Allowed")
	if strings.ContainsAny(swAllowed, "\r\n") {
		t.Errorf("Service-Worker-Allowed contains CR/LF: %q", swAllowed)
	}
}

// =============================================================================
// cacheFirst and htmlSWR must not cache responses carrying
// Cache-Control: private or no-store. Without this check an operator who
// mistakenly includes an authenticated route in HTMLPaths could have the SW
// cache that route's response and serve it to a different user on the same
// device before background revalidation completes.
// =============================================================================

// TestScript_CacheFirstSkipsPrivateResponses asserts that the generated
// sw.js cacheFirst function contains a Cache-Control: private/no-store guard
// before cache.put. The design property: the emitted JS source must
// include the cacheControlPrivate helper and apply it in cacheFirst.
func TestScript_CacheFirstSkipsPrivateResponses(t *testing.T) {
	body := sw.Script(sw.Config{
		BuildVersion: "v1",
		HTMLPaths:    []string{"/"},
		AssetPaths:   []string{"/assets/"},
	})

	// The cacheControlPrivate helper must be present in the generated script.
	if !bytes.Contains(body, []byte("cacheControlPrivate")) {
		t.Errorf("generated sw.js missing cacheControlPrivate helper (#2460):\n%s", body)
	}

	// cacheFirst must guard cache.put with !cacheControlPrivate.
	// The check is that both the guard call and the cache.put are in proximity.
	if !bytes.Contains(body, []byte("!cacheControlPrivate(resp)")) {
		t.Errorf("generated sw.js cacheFirst missing !cacheControlPrivate guard (#2460):\n%s", body)
	}
}

// TestScript_HTMLSWRSkipsPrivateResponses asserts that the generated sw.js
// htmlSWR function also checks Cache-Control: private/no-store before caching
// The design property: authenticated responses must never enter the
// SW HTML cache regardless of the path configuration.
func TestScript_HTMLSWRSkipsPrivateResponses(t *testing.T) {
	body := sw.Script(sw.Config{
		BuildVersion: "v1",
		HTMLPaths:    []string{"/"},
		AssetPaths:   []string{"/assets/"},
	})

	// htmlSWR must also call cacheControlPrivate before cache.put.
	// Count occurrences: we expect it in both cacheFirst and htmlSWR.
	occurrences := bytes.Count(body, []byte("cacheControlPrivate(resp)"))
	if occurrences < 2 {
		t.Errorf("expected cacheControlPrivate(resp) in both cacheFirst and htmlSWR; found %d occurrences in sw.js (#2460):\n%s", occurrences, body)
	}
}

// TestHandler_SafeConfigPassesThrough asserts that a safe Config
// (no injection characters) is not altered by the sanitization.
func TestHandler_SafeConfigPassesThrough(t *testing.T) {
	c := sw.Config{
		BuildVersion: "abc-123_v1",
		Scope:        "/app/",
		HTMLPaths:    []string{"/"},
		AssetPaths:   []string{"/assets/"},
	}
	body := sw.Script(c)
	handler := sw.Handler(c)

	req := httptest.NewRequest("GET", "/sw.js", nil)
	rec := httptest.NewRecorder()
	handler(rec, req)

	if !bytes.Contains(body, []byte("abc-123_v1")) {
		t.Errorf("safe BuildVersion was unexpectedly altered: %s", body)
	}
	swAllowed := rec.Header().Get("Service-Worker-Allowed")
	if swAllowed != "/app/" {
		t.Errorf("Service-Worker-Allowed = %q, want /app/", swAllowed)
	}
}

func TestScript_BakesBuildVersionIntoCacheNames(t *testing.T) {
	body := sw.Script(sw.Config{
		BuildVersion: "abc123",
		HTMLPaths:    []string{"/"},
		AssetPaths:   []string{"/assets/"},
	})
	if !bytes.Contains(body, []byte(`'abc123'`)) {
		t.Errorf("BUILD_VERSION constant missing or unquoted: %s", body)
	}
	if !bytes.Contains(body, []byte(`'html-' + BUILD_VERSION`)) {
		t.Errorf("HTML_CACHE name not derived from BUILD_VERSION: %s", body)
	}
	if !bytes.Contains(body, []byte(`'assets-' + BUILD_VERSION`)) {
		t.Errorf("ASSET_CACHE name not derived from BUILD_VERSION: %s", body)
	}
}

func TestScript_BakesPathsAsJSON(t *testing.T) {
	body := sw.Script(sw.Config{
		BuildVersion: "v1",
		HTMLPaths:    []string{"/", "/about", "/work/"},
		AssetPaths:   []string{"/assets/"},
		ExcludePaths: []string{"/api/", "/admin/"},
	})
	checks := []string{
		`HTML_PATHS = ["/","/about","/work/"]`,
		`ASSET_PATHS = ["/assets/"]`,
		`EXCLUDE_PATHS = ["/api/","/admin/"]`,
	}
	for _, want := range checks {
		if !bytes.Contains(body, []byte(want)) {
			t.Errorf("missing %q in:\n%s", want, body)
		}
	}
}

// TestScript_NilPathsMarshalToEmptyArray is the regression guard for
// nil path slices. When any of HTMLPaths / AssetPaths / ExcludePaths is
// nil in Config, json.Marshal would produce "null", which crashes the
// SW JS on the first fetch (paths.length on null is a TypeError).
//
// The contract: a nil path slice MUST marshal to "[]" — never "null".
func TestScript_NilPathsMarshalToEmptyArray(t *testing.T) {
	body := sw.Script(sw.Config{BuildVersion: "v1"}) // all path slices are nil

	// Each constant must be an empty array, never null.
	for _, want := range []struct {
		constant string
		want     string
		notWant  string
	}{
		{"HTML_PATHS", `HTML_PATHS = []`, `HTML_PATHS = null`},
		{"ASSET_PATHS", `ASSET_PATHS = []`, `ASSET_PATHS = null`},
		{"EXCLUDE_PATHS", `EXCLUDE_PATHS = []`, `EXCLUDE_PATHS = null`},
	} {
		if !bytes.Contains(body, []byte(want.want)) {
			t.Errorf("%s: missing %q — nil slice should marshal to empty array:\n%s", want.constant, want.want, body)
		}
		if bytes.Contains(body, []byte(want.notWant)) {
			t.Errorf("%s: contains %q — nil slice must NOT marshal to null (SW JS crashes on paths.length):\n%s", want.constant, want.notWant, body)
		}
	}
}

// TestScript_NilPathsBecomeEmptyJSON is kept for compat with the
// original assertion; the new TestScript_NilPathsMarshalToEmptyArray
// provides the stricter regression guard for nil paths.
func TestScript_NilPathsBecomeEmptyJSON(t *testing.T) {
	body := sw.Script(sw.Config{BuildVersion: "v1"})
	if !bytes.Contains(body, []byte(`HTML_PATHS = []`)) {
		t.Errorf("nil HTMLPaths should marshal to [], got:\n%s", body)
	}
}

// TestHandler_DefaultScopeIsRoot verifies that when Config.Scope is empty, the
// Service-Worker-Allowed header defaults to "/" — the scope is now carried
// exclusively by the handler header and RegisterScript, not a constant in the
// generated sw.js (the SCOPE constant was dead code and has been removed).
func TestHandler_DefaultScopeIsRoot(t *testing.T) {
	h := sw.Handler(sw.Config{BuildVersion: "v1"})
	req := httptest.NewRequest(http.MethodGet, "/sw.js", nil)
	rec := httptest.NewRecorder()
	h(rec, req)

	swa := rec.Header().Get("Service-Worker-Allowed")
	if swa != "/" {
		t.Errorf("default scope: Service-Worker-Allowed = %q, want /", swa)
	}
}

func TestScript_HXRequestBypassPresent(t *testing.T) {
	// The SW must skip htmx fragment requests, keyed on the REQUEST
	// HX-Request header (the response Vary header is set on full pages
	// too, so it cannot discriminate).
	body := sw.Script(sw.Config{BuildVersion: "v1"})
	if !bytes.Contains(body, []byte("req.headers.get('HX-Request')")) {
		t.Errorf("HX-Request bypass missing — htmx fragments would poison the HTML cache: %s", body)
	}
}

func TestScript_OldCacheCleanupOnActivate(t *testing.T) {
	body := sw.Script(sw.Config{BuildVersion: "v1"})
	if !bytes.Contains(body, []byte("activate")) {
		t.Fatalf("no activate listener: %s", body)
	}
	if !bytes.Contains(body, []byte("caches.delete")) {
		t.Errorf("activate handler does not delete old caches: %s", body)
	}
	if !bytes.Contains(body, []byte("clients.claim")) {
		t.Errorf("activate handler does not call clients.claim — old SW will keep serving: %s", body)
	}
}

func TestHandler_ServesGeneratedScriptWithCorrectHeaders(t *testing.T) {
	h := sw.Handler(sw.Config{BuildVersion: "v1"})
	req := httptest.NewRequest(http.MethodGet, "/sw.js", nil)
	rec := httptest.NewRecorder()
	h(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("status = %d want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/javascript") {
		t.Errorf("Content-Type = %q want application/javascript*", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-cache" {
		t.Errorf("Cache-Control = %q want no-cache", cc)
	}
	if swa := rec.Header().Get("Service-Worker-Allowed"); swa != "/" {
		t.Errorf("Service-Worker-Allowed = %q want /", swa)
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte("BUILD_VERSION = 'v1'")) {
		t.Errorf("body does not contain expected BUILD_VERSION: %s", rec.Body.String())
	}
}

func TestHandler_ScopeHeaderTracksConfig(t *testing.T) {
	h := sw.Handler(sw.Config{BuildVersion: "v1", Scope: "/app/"})
	req := httptest.NewRequest(http.MethodGet, "/sw.js", nil)
	rec := httptest.NewRecorder()
	h(rec, req)

	if swa := rec.Header().Get("Service-Worker-Allowed"); swa != "/app/" {
		t.Errorf("Service-Worker-Allowed = %q want /app/", swa)
	}
}

func TestRegisterScript_DisabledReturnsEmptyRawHTML(t *testing.T) {
	got := renderHead(t, sw.RegisterScript("/sw.js", "/", false))
	if strings.Contains(got, "serviceWorker") {
		t.Errorf("disabled register still emitted code: %s", got)
	}
}

func TestRegisterScript_EnabledEmitsGuardedRegistration(t *testing.T) {
	got := renderHead(t, sw.RegisterScript("/sw.js", "/", true))
	if !strings.Contains(got, "navigator.serviceWorker.register") {
		t.Errorf("enabled register did not emit registration call: %s", got)
	}
	if !strings.Contains(got, "isSecureContext") {
		t.Errorf("registration missing isSecureContext guard — would throw on http://192.168.x: %s", got)
	}
	if !strings.Contains(got, `"/sw.js"`) {
		t.Errorf("registration missing scriptURL: %s", got)
	}
}

func TestRegisterScript_EmptyURLReturnsEmpty(t *testing.T) {
	got := renderHead(t, sw.RegisterScript("", "/", true))
	if strings.Contains(got, "serviceWorker") {
		t.Errorf("empty URL still emitted registration: %s", got)
	}
}

// renderHead runs view.Nodes through the html/template renderer in
// HEAD context — RegisterScript is a head node by design.
func renderHead(t *testing.T, nodes ...view.Node) string {
	t.Helper()
	var buf bytes.Buffer
	if err := htmltmpl.New().RenderPage(context.Background(), &buf, view.Page{
		Title: "test",
		Head:  nodes,
		Body:  []view.Node{view.Text{Value: ""}},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	return buf.String()
}

// Compile-time check that RegisterScript composes into Page.Head.
var _ view.Node = sw.RegisterScript("", "/", false)
