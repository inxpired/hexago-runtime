package urlsafe_test

// urlsafe_test.go — full corpus regression guard for view/urlsafe.
//
// Issue #1793: SIX copy-paste safeHref/safeURL functions all used a naive
// HasPrefix check on un-normalised input. Browsers strip ASCII control chars
// and whitespace when normalising a URL scheme, so "java<TAB>script:" becomes
// "javascript:" after normalisation — a bypass of the raw-string check.
//
// This file asserts:
//   (A) ALL three blocked schemes are neutralised to "#" when expressed
//       normally, in upper-case, in mixed-case, and with embedded control
//       chars or leading whitespace that a browser would strip.
//   (B) Legitimate URLs — https://, http://, /path, #anchor, mailto:, tel:,
//       and unknown deep-link schemes — pass through unchanged.
//   (C) SanitizeHref and SanitizeURL produce identical results for all inputs
//       (they share the same internal body).
//   (D) Empty string is returned as-is (no null/empty-placeholder noise).

import (
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view/urlsafe"
)

// dangerousInputs covers the control-char and whitespace bypass vectors plus
// the normal and case-variant forms. Every entry must be neutralised to "#".
var dangerousInputs = []struct {
	name  string
	input string
}{
	// --- javascript: normal and case variants ---
	{"javascript plain", "javascript:alert(1)"},
	{"javascript upper", "JAVASCRIPT:alert(1)"},
	{"javascript mixed", "JaVaScRiPt:alert(1)"},
	{"javascript void", "javascript:void(0)"},

	// --- control-char bypass vectors (issue #1793) ---
	{"tab before javascript:", "\tjavascript:alert(1)"},
	{"tab inside javascript:", "java\tscript:alert(1)"},
	{"NUL before javascript:", "\x00javascript:alert(1)"},
	{"NUL inside javascript:", "java\x00script:alert(1)"},
	{"CR before javascript:", "\rjavascript:alert(1)"},
	{"LF before javascript:", "\njavascript:alert(1)"},
	{"CR inside javascript:", "java\rscript:alert(1)"},
	{"LF inside javascript:", "java\nscript:alert(1)"},
	{"FF inside javascript:", "java\x0Cscript:alert(1)"},
	{"VT inside javascript:", "java\x0Bscript:alert(1)"},
	{"DEL inside javascript:", "java\x7Fscript:alert(1)"},

	// --- leading whitespace (browser-stripped) ---
	{"space before javascript:", " javascript:alert(1)"},
	{"two spaces before javascript:", "  javascript:alert(1)"},
	{"tab+space before javascript:", "\t javascript:alert(1)"},

	// --- data: ---
	{"data: plain", "data:text/html,<script>alert(1)</script>"},
	{"data: upper", "DATA:text/html,<h1>x</h1>"},
	{"data: image", "data:image/png;base64,abc"},
	{"data: comma only", "data:,raw"},
	{"tab before data:", "\tdata:text/html,x"},
	{"NUL before data:", "\x00data:text/html,x"},
	{"space before data:", " data:text/html,x"},

	// --- vbscript: ---
	{"vbscript plain", "vbscript:msgbox(1)"},
	{"vbscript upper", "VBSCRIPT:MsgBox(1)"},
	{"vbscript mixed", "VbScRiPt:msgbox(1)"},
	{"tab before vbscript:", "\tvbscript:msgbox(1)"},
	{"NUL inside vbscript:", "vbs\x00cript:msgbox(1)"},
	{"space before vbscript:", " vbscript:msgbox(1)"},

	// --- Unicode format/zero-width bypass (issue #3196) ---
	// strings.TrimSpace does NOT strip Cf runes; browsers do strip them during
	// URL normalisation, so "\ufeffjavascript:" normalises to "javascript:" in
	// the browser but defeats a TrimSpace+HasPrefix check on the raw string.
	{"BOM before javascript:", "\ufeffjavascript:alert(1)"},
	{"ZWSP before javascript:", "\u200bjavascript:alert(1)"},
	{"ZWJ before javascript:", "\u200djavascript:alert(1)"},
	{"BOM before vbscript:", "\ufeffvbscript:msgbox(1)"},
	{"ZWSP before data:", "\u200bdata:text/html,x"},
	{"soft-hyphen before javascript:", "\u00adjavascript:alert(1)"},
	{"multi-BOM before javascript:", "\ufeff\ufeffjavascript:alert(1)"},
	{"BOM+space before javascript:", "\ufeff javascript:alert(1)"},
}

// legitimateInputs covers real-world URLs that must pass through unchanged.
var legitimateInputs = []struct {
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
	{"empty", ""},
	{"root anchor only", "#"},
}

// TestSanitizeHrefBlocksDangerousSchemes asserts every dangerous input is
// neutralised to "#" by SanitizeHref (issue #1793 regression guard).
func TestSanitizeHrefBlocksDangerousSchemes(t *testing.T) {
	for _, tc := range dangerousInputs {
		t.Run("SanitizeHref/"+tc.name, func(t *testing.T) {
			got := urlsafe.SanitizeHref(tc.input)
			if got != urlsafe.Placeholder {
				t.Errorf("SanitizeHref(%q) = %q; want %q (Placeholder)",
					tc.input, got, urlsafe.Placeholder)
			}
		})
	}
}

// TestSanitizeURLBlocksDangerousSchemes asserts every dangerous input is
// neutralised to "#" by SanitizeURL (issue #1793 regression guard).
func TestSanitizeURLBlocksDangerousSchemes(t *testing.T) {
	for _, tc := range dangerousInputs {
		t.Run("SanitizeURL/"+tc.name, func(t *testing.T) {
			got := urlsafe.SanitizeURL(tc.input)
			if got != urlsafe.Placeholder {
				t.Errorf("SanitizeURL(%q) = %q; want %q (Placeholder)",
					tc.input, got, urlsafe.Placeholder)
			}
		})
	}
}

// TestSanitizeHrefPassesThroughLegitimate asserts that safe URLs are returned
// unchanged (no false positives).
func TestSanitizeHrefPassesThroughLegitimate(t *testing.T) {
	for _, tc := range legitimateInputs {
		t.Run("SanitizeHref/"+tc.name, func(t *testing.T) {
			got := urlsafe.SanitizeHref(tc.input)
			if got != tc.input {
				t.Errorf("SanitizeHref(%q) = %q; want input unchanged",
					tc.input, got)
			}
		})
	}
}

// TestSanitizeURLPassesThroughLegitimate asserts that safe URLs are returned
// unchanged (no false positives).
func TestSanitizeURLPassesThroughLegitimate(t *testing.T) {
	for _, tc := range legitimateInputs {
		t.Run("SanitizeURL/"+tc.name, func(t *testing.T) {
			got := urlsafe.SanitizeURL(tc.input)
			if got != tc.input {
				t.Errorf("SanitizeURL(%q) = %q; want input unchanged",
					tc.input, got)
			}
		})
	}
}

// TestSanitizeHrefAndURLAreEquivalent asserts that SanitizeHref and
// SanitizeURL produce identical results for every dangerous and legitimate
// input — they share one internal body and must never diverge.
func TestSanitizeHrefAndURLAreEquivalent(t *testing.T) {
	all := make([]struct{ name, input string }, 0, len(dangerousInputs)+len(legitimateInputs))
	for _, tc := range dangerousInputs {
		all = append(all, struct{ name, input string }{tc.name, tc.input})
	}
	for _, tc := range legitimateInputs {
		all = append(all, struct{ name, input string }{tc.name, tc.input})
	}
	for _, tc := range all {
		t.Run(tc.name, func(t *testing.T) {
			h := urlsafe.SanitizeHref(tc.input)
			u := urlsafe.SanitizeURL(tc.input)
			if h != u {
				t.Errorf("SanitizeHref(%q)=%q != SanitizeURL(%q)=%q — functions diverged",
					tc.input, h, tc.input, u)
			}
		})
	}
}

// TestSanitizeSrcsetNeutralisesDangerousCandidates asserts that each
// comma-separated candidate URL is scheme-blocked (issue #3243). A dangerous
// scheme in ANY candidate — including one hidden behind an ASCII control char
// that a browser strips during normalisation — must be replaced by "#", while
// the width/density descriptor after the URL survives.
func TestSanitizeSrcsetNeutralisesDangerousCandidates(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"single js candidate", "javascript:alert(1) 1x", "# 1x"},
		{"js among safe", "/a.png 1x, javascript:alert(1) 2x", "/a.png 1x,# 2x"},
		{"tab-obfuscated js", "java\tscript:alert(1) 1x", "# 1x"},
		// The naive comma tokeniser splits "data:text/html,x" into two
		// candidates ("data:text/html" and "x"); the scheme-bearing half is
		// neutralised to "#". Same behaviour as htmltmpl's safeSrcset.
		{"data candidate", "data:text/html,x", "#,x"},
		{"vbscript candidate", "vbscript:msgbox(1) 2x", "# 2x"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := urlsafe.SanitizeSrcset(tc.in)
			if got != tc.want {
				t.Errorf("SanitizeSrcset(%q) = %q; want %q", tc.in, got, tc.want)
			}
			if strings.Contains(strings.ToLower(got), "javascript:") ||
				strings.Contains(strings.ToLower(got), "vbscript:") ||
				strings.Contains(strings.ToLower(got), "data:") {
				t.Errorf("SanitizeSrcset(%q) = %q still carries a dangerous scheme", tc.in, got)
			}
		})
	}
}

// TestSanitizeSrcsetPassesThroughLegitimate asserts safe candidate URLs and
// their descriptors survive (issue #3243 — scheme-block, not strip). The comma
// tokeniser trims inter-candidate whitespace, so each safe "url descriptor"
// token must survive as a substring; empty input round-trips byte-identically.
func TestSanitizeSrcsetPassesThroughLegitimate(t *testing.T) {
	if got := urlsafe.SanitizeSrcset(""); got != "" {
		t.Errorf("SanitizeSrcset(\"\") = %q; want empty", got)
	}
	cases := []struct {
		in     string
		tokens []string
	}{
		{"/only-url.png", []string{"/only-url.png"}},
		{"/img/hero.webp 1x, /img/hero@2x.webp 2x", []string{"/img/hero.webp 1x", "/img/hero@2x.webp 2x"}},
		{"https://cdn.example.com/a.png 480w, https://cdn.example.com/b.png 800w",
			[]string{"https://cdn.example.com/a.png 480w", "https://cdn.example.com/b.png 800w"}},
	}
	for _, tc := range cases {
		t.Run(tc.in, func(t *testing.T) {
			got := urlsafe.SanitizeSrcset(tc.in)
			if strings.Contains(got, "#") {
				t.Errorf("SanitizeSrcset(%q) = %q; a safe candidate was wrongly neutralised", tc.in, got)
			}
			for _, tok := range tc.tokens {
				if !strings.Contains(got, tok) {
					t.Errorf("SanitizeSrcset(%q) = %q; safe token %q did not survive", tc.in, got, tok)
				}
			}
		})
	}
}

// TestPlaceholderIsHash documents and pins the value of the Placeholder
// constant. Any change to this value would break the "<a href='#'>" contract
// that callers and tests rely on.
func TestPlaceholderIsHash(t *testing.T) {
	if urlsafe.Placeholder != "#" {
		t.Errorf("Placeholder = %q; want \"#\"", urlsafe.Placeholder)
	}
}

// TestStripSchemeBypassPrefix pins the exported leading-edge normalisation used
// by the view builder packages' hx-vals/hx-headers JS-sink sanitisers
// (issue #3295). It must strip leading Unicode whitespace AND Cf-category
// format/zero-width runes (U+FEFF BOM, U+200B ZWSP, U+200D ZWJ, U+00AD soft
// hyphen) so a scheme/prefix check operates on the browser-normalised string —
// but must NOT strip interior runes or non-Cf leading characters.
func TestStripSchemeBypassPrefix(t *testing.T) {
	const (
		bom  = "\uFEFF"
		zwsp = "\u200b"
		zwj  = "\u200d"
		shy  = "\u00ad"
	)
	cases := []struct {
		name  string
		input string
		want  string
	}{
		{"plain unchanged", "js:x", "js:x"},
		{"empty", "", ""},
		{"leading ASCII space", "   js:x", "js:x"},
		{"leading tab/newline", "\t\njs:x", "js:x"},
		{"BOM stripped", bom + "js:x", "js:x"},
		{"ZWSP stripped", zwsp + "js:x", "js:x"},
		{"ZWJ stripped", zwj + "js:x", "js:x"},
		{"soft hyphen stripped", shy + "js:x", "js:x"},
		{"mixed ws+Cf stripped", " " + bom + "\t" + zwsp + "js:x", "js:x"},
		{"interior Cf preserved", "js:" + bom + "x", "js:" + bom + "x"},
		{"non-Cf leading preserved", "{\"a\":1}", "{\"a\":1}"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := urlsafe.StripSchemeBypassPrefix(tc.input); got != tc.want {
				t.Errorf("StripSchemeBypassPrefix(%q) = %q; want %q", tc.input, got, tc.want)
			}
		})
	}
}
