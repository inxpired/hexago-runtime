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

// TestScript_NilPathsMarshalToEmptyArray is the regression for
// issue #1989. When any of HTMLPaths / AssetPaths / ExcludePaths is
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
// provides the stricter regression guard for issue #1989.
func TestScript_NilPathsBecomeEmptyJSON(t *testing.T) {
	body := sw.Script(sw.Config{BuildVersion: "v1"})
	if !bytes.Contains(body, []byte(`HTML_PATHS = []`)) {
		t.Errorf("nil HTMLPaths should marshal to [], got:\n%s", body)
	}
}

// TestHandler_DefaultScopeIsRoot verifies that when Config.Scope is empty, the
// Service-Worker-Allowed header defaults to "/" — the scope is now carried
// exclusively by the handler header and RegisterScript, not a constant in the
// generated sw.js (#2249: the SCOPE constant was dead code and has been removed).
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
	// too, so it cannot discriminate, #5456).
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
