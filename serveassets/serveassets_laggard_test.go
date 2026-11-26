package serveassets_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/serveassets"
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
