package seo_test

// godoc_symbol_test.go — regression guard for godoc-rot in seo.
//
// History: issues #876 and #878 surfaced that seo.go godoc examples
// referenced a non-existent seo.AsyncStylesheet symbol (real location:
// serveassets.AsyncStylesheet) and omitted the mandatory companion
// serveassets.FontPreload cross-reference. The compile-time and
// source-scan checks below ensure these specific mis-attributions cannot
// quietly recur.

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/serveassets"
	"github.com/inxpired/hexago-runtime/view"
)

// ---------------------------------------------------------------------------
// Compile-time existence checks (issues #876, #878)
//
// These blank-identifier assignments fail to compile if the symbols are ever
// moved or deleted from serveassets. They pin the package location
// of AsyncStylesheet and FontPreload so a future refactor that silently
// removes them from serveassets would be caught at build time rather than at
// runtime or by a user copy-pasting the godoc example.
// ---------------------------------------------------------------------------

var (
	// serveassets.AsyncStylesheet must compile — it is the symbol referenced
	// in seo godoc examples (not the non-existent seo.AsyncStylesheet).
	_ func(string) view.Node = serveassets.AsyncStylesheet

	// serveassets.FontPreload must compile — it is the cross-referenced
	// companion for FOUT mitigation documented in the seo package godoc.
	_ func(string, string) view.Node = serveassets.FontPreload
)

// ---------------------------------------------------------------------------
// Source-scan checks — seo.go must not claim these symbols live in seo
// ---------------------------------------------------------------------------

// scanNonTestGoFiles returns a map of filename → line-numbered lines for all
// non-test .go files in the given directory. Used by the source-scan tests.
func scanNonTestGoFiles(t *testing.T, dir string) map[string][]string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatalf("filepath.Glob: %v", err)
	}
	out := make(map[string][]string, len(matches))
	for _, path := range matches {
		if strings.HasSuffix(path, "_test.go") {
			continue // skip test files — they may legitimately name bad patterns in error strings
		}
		f, err := os.Open(path)
		if err != nil {
			t.Fatalf("open %s: %v", path, err)
		}
		var lines []string
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			lines = append(lines, sc.Text())
		}
		_ = f.Close()
		if sc.Err() != nil {
			t.Fatalf("scan %s: %v", path, sc.Err())
		}
		out[filepath.Base(path)] = lines
	}
	return out
}

// TestGodoc_SeoDoesNotClaimAsyncStylesheet verifies that the seo package
// source (non-test files only) never uses the pattern "seo.AsyncStylesheet"
// in any line — which would imply a non-existent symbol in the seo package.
// The correct reference in all examples is serveassets.AsyncStylesheet.
//
// This protects against godoc rot: a future editor copying an old example
// would be caught before the docs ship (issues #876, #878).
func TestGodoc_SeoDoesNotClaimAsyncStylesheet(t *testing.T) {
	for filename, lines := range scanNonTestGoFiles(t, ".") {
		for i, line := range lines {
			if strings.Contains(line, "seo.AsyncStylesheet") {
				t.Errorf("%s:%d: line uses seo.AsyncStylesheet which does not exist in runtime/seo; "+
					"use serveassets.AsyncStylesheet instead: %q",
					filename, i+1, line)
			}
		}
	}
}

// TestGodoc_SeoDoesNotClaimFontPreload verifies that the seo package source
// (non-test files only) never uses the pattern "seo.FontPreload" in any
// line — which would imply a non-existent symbol. FontPreload lives in
// serveassets (issues #876, #878).
func TestGodoc_SeoDoesNotClaimFontPreload(t *testing.T) {
	for filename, lines := range scanNonTestGoFiles(t, ".") {
		for i, line := range lines {
			if strings.Contains(line, "seo.FontPreload") {
				t.Errorf("%s:%d: line uses seo.FontPreload which does not exist in runtime/seo; "+
					"FontPreload lives in runtime/serveassets — use serveassets.FontPreload: %q",
					filename, i+1, line)
			}
		}
	}
}
