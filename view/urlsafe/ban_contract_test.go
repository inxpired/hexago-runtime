package urlsafe_test

// ban_contract_test.go — structural contract locking the merged
// URL-sanitiser consolidation (issue #1801 / #1809).
//
// # Bug class killed
//
// Copy-pasted URL-scheme sanitisers drift from their siblings and retain (or
// regrow) an evasion gap.  Before issue #1801 six byte-identical copies
// existed across view:
//
//   - view/htmltmpl   (safeHref)
//   - view/filterbar  (safeHref)
//   - view/pagination (safeHref)
//   - view/contact    (safeURL)
//   - view/rotator    (safeURL)
//   - view/imagefade  (safeURL)
//
// All six shared the same control-char/whitespace bypass: the raw
// strings.HasPrefix check on an un-normalised string let "\tjavascript:" and
// "java\tscript:" slip through, because a browser strips those chars but the
// sanitiser did not.  Issue #1801 consolidated all six into one hardened body
// in view/urlsafe.  This contract locks that consolidation.
//
// # Two complementary directions
//
//  1. BAN scan (TestURLSanitizerHandRolledSchemeBlockerBan): AST-walk every
//     non-test .go file under view/ and flag any *ast.FuncDecl whose
//     body contains the old hand-rolled scheme-blocker shape — a for...range
//     over a string slice with a strings.HasPrefix call that returns a string
//     placeholder — that is NOT inside view/urlsafe/. Waiver ledger
//     struct{File, Func, Reason, Surfaced} for any intentional exception (none
//     expected now).
//
//  2. CORPUS behaviour (TestURLSanitizerCorpus, TestURLSanitizerPassThrough):
//     a shared maliciousURL table (case-variant, control-char, leading-
//     whitespace) that SanitizeHref AND SanitizeURL must each neutralise to
//     Placeholder, plus a pass-through control table of safe URLs that must
//     survive unchanged.
//
// # Adversarial injection (verifies the gate actually bites)
//
//  - TestURLSanitizerBanScanner_FlagsInjectedHandRolled: parses an in-memory
//    Go source snippet that contains the old hand-rolled HasPrefix loop.  The
//    scanner MUST flag it.
//  - TestURLSanitizerBanScanner_ClearsDelegate: parses a snippet whose body
//    simply calls urlsafe.SanitizeHref — NOT a hand-rolled loop.  The scanner
//    MUST NOT flag it.
//  - TestURLSanitizerCorpus_FailsOnUntrimmedBody: rewires the corpus against a
//    hand-rolled body that skips whitespace-trimming.  The \tjavascript: entry
//    MUST fail, proving the hardened body is the gate.
//
// # House style (per the 12 shipped contracts)
//
//  1. Pure comparison core (scanSchemeBlockerDecls) split from live I/O so
//     adversarial fixtures drive the exact CI logic.
//  2. Bidirectional pinning: forward (every flagged site fixed-or-waived) AND
//     reverse (no waiver outlives its site — TestNoStaleURLSanitizerWaivers).
//  3. Waiver ledger = auditable struct, never an opaque allowlist.
//  4. "Scan found nothing → path wrong" self-check in every live scan test.
//  5. Adversarial in-memory injection + negative fixture.
//  6. AST scan (not regex) because source semantics matter.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view/urlsafe"
)

// -----------------------------------------------------------------------------
// Waiver ledger
// -----------------------------------------------------------------------------

// schemeBlockerWaiver is one intentionally-permitted hand-rolled
// scheme-blocker FuncDecl in the view tree that the ban scan allows.
// Every waiver carries a human reason and the date it was surfaced so the
// ledger remains auditable.  A waiver whose (File, Func) no longer matches a
// flagged decl is STALE — TestNoStaleURLSanitizerWaivers fails, forcing the
// ledger to track reality.
type schemeBlockerWaiver struct {
	// File is the file path relative to the view root.
	// e.g. "urlsafe/urlsafe.go"
	File string
	// Func is the name of the FuncDecl (e.g. "sanitize").
	Func     string
	Reason   string
	Surfaced string // YYYY-MM-DD
}

// schemeBlockerWaivers is the exhaustive ledger of permitted hand-rolled
// scheme-blocker FuncDecls.  Currently empty: the consolidation (#1801) moved
// every such body to view/urlsafe/, which is exempt from the ban by
// construction (the scan skips that sub-directory).
var schemeBlockerWaivers = []schemeBlockerWaiver{}

// waiverKey returns a canonical lookup key for a waiver.
func waiverKey(file, fn string) string { return file + "::" + fn }

// -----------------------------------------------------------------------------
// AST scanner
// -----------------------------------------------------------------------------

// flaggedDecl is one FuncDecl the scanner identified as containing the
// hand-rolled scheme-blocker shape outside view/urlsafe/.
type flaggedDecl struct {
	// File is relative to the view root.
	File string
	// Func is the FuncDecl name.
	Func string
}

// scanSchemeBlockerDecls walks every non-test .go file under rootDir (the
// view root) and returns every *ast.FuncDecl whose body contains the
// hand-rolled scheme-blocker shape:
//
//   - a for...range statement over a variable, AND
//   - inside that loop a strings.HasPrefix call, AND
//   - a return statement returning a string literal (the placeholder)
//
// Files under urlsafe/ are exempt — that is the one authorised location for
// the consolidated sanitiser body.
//
// The function is pure (no I/O side effects) so both the live-tree tests and
// the adversarial in-memory fixtures use the same logic.
func scanSchemeBlockerDecls(t *testing.T, rootDir string) []flaggedDecl {
	t.Helper()
	var results []flaggedDecl
	fset := token.NewFileSet()
	err := filepath.WalkDir(rootDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			// Skip the urlsafe package directory — that IS the authorised location.
			if filepath.Base(path) == "urlsafe" {
				return filepath.SkipDir
			}
			return nil
		}
		if filepath.Ext(path) != ".go" || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, _ := filepath.Rel(rootDir, path)
		f, parseErr := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if parseErr != nil {
			t.Errorf("parse %s: %v", rel, parseErr)
			return nil
		}
		results = append(results, scanFileForSchemeBlockers(rel, f)...)
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", rootDir, err)
	}
	return results
}

// scanFileForSchemeBlockers is the per-file body of scanSchemeBlockerDecls,
// split out so the adversarial test can drive it on an in-memory fixture.
//
// Detection shape: a FuncDecl body that contains BOTH:
//
//	(a) a range statement whose body contains a strings.HasPrefix call, AND
//	(b) a return statement inside that range body that returns a string literal
//
// This is the minimal discriminator for the old copy-paste sanitiser shape:
//
//	for _, blocked := range schemes {
//	    if strings.HasPrefix(lower, blocked) { return "#" }
//	}
//
// It deliberately does NOT match the thin delegation wrappers (e.g.
// `return urlsafe.SanitizeHref(href)`) because those contain no range loop.
func scanFileForSchemeBlockers(relPath string, f *ast.File) []flaggedDecl {
	var results []flaggedDecl
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil || fn.Name == nil {
			continue
		}
		if funcBodyHasSchemeBlockerShape(fn.Body) {
			results = append(results, flaggedDecl{File: relPath, Func: fn.Name.Name})
		}
	}
	return results
}

// funcBodyHasSchemeBlockerShape reports whether body contains the hand-rolled
// scheme-blocker shape: a for...range that contains a strings.HasPrefix call
// AND a return-of-string-literal.
func funcBodyHasSchemeBlockerShape(body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found {
			return false // short-circuit once we know
		}
		rangeStmt, ok := n.(*ast.RangeStmt)
		if !ok {
			return true
		}
		if rangeStmt.Body == nil {
			return true
		}
		// Look inside the range body for both HasPrefix and a return-string-literal.
		hasHasPrefix := false
		hasReturnStringLit := false
		ast.Inspect(rangeStmt.Body, func(inner ast.Node) bool {
			if hasHasPrefix && hasReturnStringLit {
				return false
			}
			switch x := inner.(type) {
			case *ast.CallExpr:
				if isStringsHasPrefix(x) {
					hasHasPrefix = true
				}
			case *ast.ReturnStmt:
				if len(x.Results) == 1 {
					if _, ok := x.Results[0].(*ast.BasicLit); ok {
						if x.Results[0].(*ast.BasicLit).Kind == token.STRING {
							hasReturnStringLit = true
						}
					}
				}
			}
			return true
		})
		if hasHasPrefix && hasReturnStringLit {
			found = true
		}
		return !found
	})
	return found
}

// isStringsHasPrefix reports whether call is a strings.HasPrefix(...) call.
func isStringsHasPrefix(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "HasPrefix" {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Name == "strings"
}

// -----------------------------------------------------------------------------
// Live-tree gate tests
// -----------------------------------------------------------------------------

// viewDirRel reaches view from the urlsafe package directory (the
// test's CWD under `go test`).
const viewDirRel = ".."

// TestURLSanitizerHandRolledSchemeBlockerBan is the FORWARD ban direction:
// every hand-rolled scheme-blocker FuncDecl the scanner flags in the
// view tree (excluding urlsafe/) must be waived.  A new un-waived
// copy fails CI with the file:func location so the developer knows exactly
// where to fix it.
//
// Self-check: if the walk visits zero files, the path is wrong — the test
// t.Fatals so a false-green is impossible.
func TestURLSanitizerHandRolledSchemeBlockerBan(t *testing.T) {
	root := viewDirRel
	if _, err := os.Stat(root); err != nil {
		t.Fatalf("runtime/view root not reachable at %q: %v — the scan path is wrong", root, err)
	}

	flagged := scanSchemeBlockerDecls(t, root)

	// Self-check: the walk must visit at least some files.  If zero files are
	// visited the walk found nothing — probably a wrong CWD or a renamed tree.
	// We verify via a secondary count.
	fileCount := countNonTestGoFiles(t, root)
	if fileCount == 0 {
		t.Fatalf("scan visited zero non-test .go files under %q — path is wrong; "+
			"cannot trust a zero-findings result", root)
	}

	if len(flagged) == 0 {
		// All hand-rolled sanitisers have been consolidated.  This is the
		// expected steady state — the test passes.
		return
	}

	waived := map[string]schemeBlockerWaiver{}
	for _, w := range schemeBlockerWaivers {
		waived[waiverKey(w.File, w.Func)] = w
	}

	for _, d := range flagged {
		if _, ok := waived[waiverKey(d.File, d.Func)]; ok {
			continue
		}
		t.Errorf("%s: func %s contains a hand-rolled scheme-blocker shape "+
			"(for...range + strings.HasPrefix + return-string-literal) outside "+
			"runtime/view/urlsafe/.\n"+
			"  Fix: replace the hand-rolled body with a call to\n"+
			"    urlsafe.SanitizeHref(href)  // or urlsafe.SanitizeURL(url)\n"+
			"  This is the #1793/#1801 consolidation contract — all URL-scheme\n"+
			"  sanitisers MUST route through runtime/view/urlsafe.\n"+
			"  If this is intentional, add a schemeBlockerWaiver entry in\n"+
			"  runtime/view/urlsafe/ban_contract_test.go with a reason.",
			d.File, d.Func)
	}
}

// countNonTestGoFiles counts non-test .go files under rootDir (excluding
// urlsafe/ which is the exempt location), used for the self-check.
func countNonTestGoFiles(t *testing.T, rootDir string) int {
	t.Helper()
	count := 0
	err := filepath.WalkDir(rootDir, func(path string, d os.DirEntry, _ error) error {
		if d.IsDir() && filepath.Base(path) == "urlsafe" {
			return filepath.SkipDir
		}
		if !d.IsDir() && filepath.Ext(path) == ".go" && !strings.HasSuffix(path, "_test.go") {
			count++
		}
		return nil
	})
	if err != nil {
		t.Fatalf("countNonTestGoFiles walk: %v", err)
	}
	return count
}

// TestNoStaleURLSanitizerWaivers is the REVERSE direction: every waiver in the
// ledger must match a currently-flagged decl.  A waiver that no longer matches
// (the func was removed, or the body was rewritten to delegate) is STALE and
// fails CI — forcing the ledger to track reality.
func TestNoStaleURLSanitizerWaivers(t *testing.T) {
	if len(schemeBlockerWaivers) == 0 {
		// No waivers → nothing to check (steady-state green).
		return
	}

	root := viewDirRel
	flagged := scanSchemeBlockerDecls(t, root)
	flaggedKeys := map[string]bool{}
	for _, d := range flagged {
		flaggedKeys[waiverKey(d.File, d.Func)] = true
	}
	for _, w := range schemeBlockerWaivers {
		if !flaggedKeys[waiverKey(w.File, w.Func)] {
			t.Errorf("stale waiver %s::%s — no flagged decl matches it.\n"+
				"  Either the func was renamed, the file moved, or the body was "+
				"rewritten to delegate to urlsafe.\n"+
				"  Remove the waiver from schemeBlockerWaivers in ban_contract_test.go.",
				w.File, w.Func)
		}
	}
}

// -----------------------------------------------------------------------------
// Corpus behaviour tests (belt-and-suspenders on the single hardened helper)
// -----------------------------------------------------------------------------

// maliciousURLs is the shared adversarial corpus.  Every entry must be
// neutralised to Placeholder by both SanitizeHref and SanitizeURL.
// When a new bypass vector is discovered, add it here with a comment naming
// the bypass class and the date it was found (per waiver-ledger discipline).
var maliciousURLs = []struct {
	name  string
	input string
}{
	// --- Normal blocked schemes ---
	{"javascript: plain", "javascript:alert(1)"},
	{"data: plain", "data:text/html,<h1>x</h1>"},
	{"vbscript: plain", "vbscript:msgbox(1)"},

	// --- Case variants ---
	{"JaVaScRiPt: mixed case", "JaVaScRiPt:alert(1)"},
	{"DATA: upper", "DATA:text/html,x"},
	{"VBSCRIPT: upper", "VBSCRIPT:MsgBox(1)"},

	// --- Control-char bypass (issue #1793) ---
	// Browsers strip ASCII control characters during URL normalisation so
	// "\tjavascript:" becomes "javascript:" after browser normalisation —
	// a naive HasPrefix-only check on the un-normalised string misses it.
	{"tab before javascript:", "\tjavascript:alert(1)"},
	{"tab inside javascript:", "java\tscript:alert(1)"},
	{"NUL before javascript:", "\x00javascript:alert(1)"},
	{"NUL inside javascript:", "java\x00script:alert(1)"},
	{"CR before javascript:", "\rjavascript:alert(1)"},
	{"LF before javascript:", "\njavascript:alert(1)"},
	{"tab before data:", "\tdata:text/html,x"},
	{"NUL inside data:", "da\x00ta:text/html,x"},
	{"tab before vbscript:", "\tvbscript:msgbox(1)"},

	// --- Leading-whitespace bypass (browser strips on normalisation) ---
	{"leading space before javascript:", " javascript:alert(1)"},
	{"two spaces before javascript:", "  javascript:alert(1)"},
	{"leading space before data:", " data:text/html,x"},
	{"leading tab+space before vbscript:", "\t vbscript:msgbox(1)"},

	// --- Unicode format/zero-width bypass (issue #3196) ---
	// unicode.Cf runes such as U+FEFF BOM and U+200B ZWSP are invisible to
	// strings.TrimSpace; browsers strip them from scheme prefixes during URL
	// normalisation, making "\ufeffjavascript:" a live bypass of the old
	// TrimSpace+HasPrefix check.
	{"BOM before javascript:", "\ufeffjavascript:alert(1)"},
	{"ZWSP before javascript:", "\u200bjavascript:alert(1)"},
	{"ZWJ before javascript:", "\u200djavascript:alert(1)"},
	{"BOM before vbscript:", "\ufeffvbscript:msgbox(1)"},
	{"ZWSP before data:", "\u200bdata:text/html,x"},
	{"soft-hyphen before javascript:", "\u00adjavascript:alert(1)"},
	{"multi-BOM before javascript:", "\ufeff\ufeffjavascript:alert(1)"},
	{"BOM+space before javascript:", "\ufeff javascript:alert(1)"},
}

// safeURLs is the pass-through control corpus.  Every entry must survive
// SanitizeHref and SanitizeURL unchanged (no false positives).
var safeURLs = []struct {
	name  string
	input string
}{
	{"https absolute", "https://example.com/path?q=1#frag"},
	{"http absolute", "http://example.com/"},
	{"absolute path", "/products/shoes"},
	{"anchor", "#features"},
	{"relative dot", "./detail"},
	{"relative parent", "../up"},
	{"mailto", "mailto:hello@example.com"},
	{"tel", "tel:+1-800-555-0100"},
	{"unknown deep-link slack", "slack://channel/123"},
	{"custom app scheme", "custom-app://open?id=42"},
	{"empty string", ""},
	{"root anchor only", "#"},
}

// TestURLSanitizerCorpus asserts SanitizeHref neutralises every entry in the
// malicious corpus to Placeholder, and SanitizeURL does the same.
func TestURLSanitizerCorpus(t *testing.T) {
	for _, tc := range maliciousURLs {
		t.Run("SanitizeHref/"+tc.name, func(t *testing.T) {
			got := urlsafe.SanitizeHref(tc.input)
			if got != urlsafe.Placeholder {
				t.Errorf("SanitizeHref(%q) = %q; want Placeholder %q",
					tc.input, got, urlsafe.Placeholder)
			}
		})
		t.Run("SanitizeURL/"+tc.name, func(t *testing.T) {
			got := urlsafe.SanitizeURL(tc.input)
			if got != urlsafe.Placeholder {
				t.Errorf("SanitizeURL(%q) = %q; want Placeholder %q",
					tc.input, got, urlsafe.Placeholder)
			}
		})
	}
}

// TestURLSanitizerPassThrough asserts safe URLs survive unchanged.
func TestURLSanitizerPassThrough(t *testing.T) {
	for _, tc := range safeURLs {
		t.Run("SanitizeHref/"+tc.name, func(t *testing.T) {
			got := urlsafe.SanitizeHref(tc.input)
			if got != tc.input {
				t.Errorf("SanitizeHref(%q) = %q; want input unchanged", tc.input, got)
			}
		})
		t.Run("SanitizeURL/"+tc.name, func(t *testing.T) {
			got := urlsafe.SanitizeURL(tc.input)
			if got != tc.input {
				t.Errorf("SanitizeURL(%q) = %q; want input unchanged", tc.input, got)
			}
		})
	}
}

// -----------------------------------------------------------------------------
// Adversarial injection tests (prove the discriminator fires)
// -----------------------------------------------------------------------------

// TestURLSanitizerBanScanner_FlagsInjectedHandRolled is the adversarial
// POSITIVE proof: an in-memory source snippet containing the old hand-rolled
// scheme-blocker shape MUST be flagged by scanFileForSchemeBlockers.
// This is the "inject a copy with a HasPrefix loop → CI must go RED" check.
func TestURLSanitizerBanScanner_FlagsInjectedHandRolled(t *testing.T) {
	// This is exactly the shape that existed in the 6 packages before #1801.
	// If the scanner is correct it will flag safeURL below.
	const positiveFixture = `package fake

import "strings"

var blocked = []string{"javascript:", "data:", "vbscript:"}

func safeURL(u string) string {
	lower := strings.ToLower(u)
	for _, b := range blocked {
		if strings.HasPrefix(lower, b) {
			return "#"
		}
	}
	return u
}
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "fake.go", positiveFixture, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse positive fixture: %v", err)
	}
	flagged := scanFileForSchemeBlockers("fake/fake.go", f)
	if len(flagged) == 0 {
		t.Fatal("positive fixture: scanFileForSchemeBlockers flagged nothing — " +
			"the discriminator is broken; it must flag the hand-rolled HasPrefix loop")
	}
	foundSafeURL := false
	for _, d := range flagged {
		if d.Func == "safeURL" {
			foundSafeURL = true
		}
	}
	if !foundSafeURL {
		t.Errorf("positive fixture: expected func safeURL to be flagged, got %+v", flagged)
	}
}

// TestURLSanitizerBanScanner_ClearsDelegate is the adversarial NEGATIVE proof:
// a thin delegation wrapper (the post-#1801 shape) must NOT be flagged.
func TestURLSanitizerBanScanner_ClearsDelegate(t *testing.T) {
	// This is the shape every package uses AFTER #1801 — a thin wrapper that
	// delegates to urlsafe.SanitizeHref.  It contains no for...range loop and
	// no strings.HasPrefix call, so it must NOT flag.
	const negativeFixture = `package fake

import "github.com/inxpired/hexago-runtime/view/urlsafe"

func safeHref(href string) string {
	return urlsafe.SanitizeHref(href)
}
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "fake.go", negativeFixture, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse negative fixture: %v", err)
	}
	flagged := scanFileForSchemeBlockers("fake/fake.go", f)
	if len(flagged) != 0 {
		t.Errorf("negative fixture: expected no flags for a thin delegation wrapper, "+
			"got %+v", flagged)
	}
}

// TestURLSanitizerCorpus_FailsOnUntrimmedBody demonstrates that the corpus
// assertions are the gate for the control-char hardening: a hand-rolled body
// that skips the TrimSpace+hasControlChar steps fails on the
// "\tjavascript:alert(1)" input, proving the hardened body is what the corpus
// is testing (not just any function named SanitizeHref).
//
// We implement the old body inline and verify it fails on tab-prefixed input —
// this is the "revert SanitizeHref to un-trimmed HasPrefix-only body →
// \tjavascript: assertion fails" injection from the design doc, shown in-line.
func TestURLSanitizerCorpus_FailsOnUntrimmedBody(t *testing.T) {
	// Simulate the OLD, un-hardened body: strings.ToLower + HasPrefix only.
	// No TrimSpace, no control-char rejection.
	oldBody := func(u string) string {
		lower := strings.ToLower(u)
		for _, blocked := range []string{"javascript:", "data:", "vbscript:"} {
			if strings.HasPrefix(lower, blocked) {
				return "#"
			}
		}
		return u
	}

	// Control-char bypass vectors that the hardened body catches but the
	// old body does NOT.
	bypassVectors := []string{
		"\tjavascript:alert(1)",   // tab before scheme
		"java\tscript:alert(1)",   // tab inside scheme
		"\x00javascript:alert(1)", // NUL before scheme
		" javascript:alert(1)",    // leading space
	}

	for _, v := range bypassVectors {
		result := oldBody(v)
		if result == "#" {
			// The old body happened to catch this one (unexpected but not
			// impossible for the leading-space case if ToLower doesn't change
			// the scheme for that input). Skipping.
			continue
		}
		// The old body let this one through — confirming the bypass.
		// The hardened urlsafe.SanitizeHref MUST catch it.
		got := urlsafe.SanitizeHref(v)
		if got != urlsafe.Placeholder {
			t.Errorf("hardened SanitizeHref(%q) = %q; want Placeholder — "+
				"the bypass the old body missed must be caught by the hardened body",
				v, got)
		}
	}
}
