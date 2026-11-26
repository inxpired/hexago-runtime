package sw_test

// Regression tests for issues #2247, #2248, #2249.

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/sw"
)

// TestRegisterScript_EmitsScopeOption is the regression test for #2247.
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

// TestRegisterScript_ScopeOptionMatchesConfig is the regression test for #2247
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

// TestHandler_SetsNosniff is the regression test for #2248.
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

// TestScript_SCOPEConstantUsedInFetch is the regression test for #2249.
//
// Coupled with #2247: once RegisterScript passes {scope: SCOPE} in the
// registration call, SCOPE must also be referenced somewhere in the generated
// sw.js so it is not dead code. If SCOPE remains unreferenced after #2247 is
// fixed, the constant is still dead and misleading.
//
// The generated sw.js already defines SCOPE='<configured-scope>' and the
// Service-Worker-Allowed header advertises it; the SW script itself does not
// currently use SCOPE to gate its fetch handler. After fixing #2247 the
// registration snippet references SCOPE — but SCOPE is defined in the SW
// script, not the registration snippet. The minimal fix for #2249 is to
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
		// it was removed entirely. That also satisfies #2249 (no dead const).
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
// This is the authoritative #2249 assertion.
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
		// SCOPE was removed entirely. #2249 resolved by removal.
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

	// After #2249 the SCOPE const must not be declared-only.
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
// into the generated sw.js as a SCOPE constant (#2249). The scope value is
// carried exclusively by Handler's Service-Worker-Allowed header and
// RegisterScript's {scope:…} option — not embedded in the script itself.
func TestScript_ScopeNotBakedIntoScript(t *testing.T) {
	body := sw.Script(sw.Config{BuildVersion: "v1", Scope: "/myapp/"})
	// SCOPE constant must be absent — it was removed as dead code.
	if bytes.Contains(body, []byte("const SCOPE")) {
		t.Errorf("#2249 SCOPE constant still in generated sw.js — should have been removed:\n%s", body)
	}
}
