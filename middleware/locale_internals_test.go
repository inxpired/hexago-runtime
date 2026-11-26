package middleware

import (
	"math"
	"net/http/httptest"
	"testing"

	"github.com/inxpired/hexago-runtime/i18n"
)

// TestParseQ pins the hand-rolled RFC-7231 q-value parser: empty,
// integer, fractional, and non-numeric inputs. q is constrained to
// [0,1]; a leading '-' yields 0 (negative q is invalid per the grammar).
func TestParseQ(t *testing.T) {
	cases := map[string]float64{
		"":      0,
		"1":     1,
		"0":     0,
		"0.8":   0.8,
		"0.333": 0.333,
		"1.0":   1,
		"abc":   0, // no digits → 0
		"-0.5":  0, // negative q invalid → 0
	}
	for in, want := range cases {
		if got := parseQ(in); math.Abs(got-want) > 1e-9 {
			t.Errorf("parseQ(%q) = %v; want %v", in, got, want)
		}
	}
}

// TestNormalizeLocaleSet pins: empty input → nil; entries are
// lower-cased + trimmed; blank entries dropped.
func TestNormalizeLocaleSet(t *testing.T) {
	if got := normalizeLocaleSet(nil); got != nil {
		t.Errorf("empty input must return nil; got %v", got)
	}
	got := normalizeLocaleSet([]i18n.Locale{" EN ", "", "  ", "Fr"})
	if len(got) != 2 {
		t.Fatalf("want 2 normalized entries; got %v", got)
	}
	if _, ok := got["en"]; !ok {
		t.Errorf("expected lower-cased trimmed 'en' in %v", got)
	}
	if _, ok := got["fr"]; !ok {
		t.Errorf("expected lower-cased 'fr' in %v", got)
	}
}

// TestAcceptLocale pins the three resolution branches: no supported
// set (accept as-is), exact match, and region→language prefix
// fallback ("id-ID" → "id").
func TestAcceptLocale(t *testing.T) {
	// acceptLocale normalizes the candidate to lower-case.
	if loc, ok := acceptLocale("id-ID", nil); !ok || loc != "id-id" {
		t.Errorf("nil supported set must accept (normalized); got (%q,%v)", loc, ok)
	}
	sup := normalizeLocaleSet([]i18n.Locale{"en", "id"})
	if loc, ok := acceptLocale("en", sup); !ok || loc != "en" {
		t.Errorf("exact match expected; got (%q,%v)", loc, ok)
	}
	if loc, ok := acceptLocale("id-ID", sup); !ok || loc != "id" {
		t.Errorf("region tag must fall back to language prefix 'id'; got (%q,%v)", loc, ok)
	}
	if _, ok := acceptLocale("de-DE", sup); ok {
		t.Errorf("unsupported language must not resolve")
	}
}

// TestParseAcceptLanguage pins q-ordering, the '*' / blank skips, and
// the q<=0 drop.
func TestParseAcceptLanguage(t *testing.T) {
	got := parseAcceptLanguage("id-ID,en;q=0.8,fr;q=0,*;q=0.1")
	// fr (q=0) dropped; order by descending q: id-ID (1) > en (0.8).
	if len(got) < 2 || got[0] != "id-ID" || got[1] != "en" {
		t.Errorf("parseAcceptLanguage ordering wrong; got %v", got)
	}
	for _, l := range got {
		if l == "fr" {
			t.Errorf("q=0 tag must be dropped; got %v", got)
		}
	}
	if res := parseAcceptLanguage(""); len(res) != 0 {
		t.Errorf("empty header → no locales; got %v", res)
	}
}

// --- Regression tests for #2024, #2025, #2026 ---

// TestParseQ_OverflowQValueRejected pins #2024:
// A q-value whose whole-number part overflows int (e.g. 20+ digit value)
// must be rejected (return 0), not pass as a value in [0,1] via wrapping.
func TestParseQ_OverflowQValueRejected(t *testing.T) {
	// 2^64 as a decimal string; on 64-bit, whole*10+digit wraps to 0, so
	// 0 + 0.5 = 0.5 passes the v<=1 check — that's the bug.
	overflow := "18446744073709551616.5" // > 2^64
	got := parseQ(overflow)
	if got != 0 {
		t.Errorf("parseQ(%q) = %v, want 0 (overflow whole-part must be rejected)", overflow, got)
	}

	// Also test a simpler large integer like "2.0" which is > 1 and should return 0.
	got2 := parseQ("2.0")
	if got2 != 0 {
		t.Errorf("parseQ(\"2.0\") = %v, want 0 (q > 1 must be rejected)", got2)
	}

	// And "10" which is obviously > 1.
	got3 := parseQ("10")
	if got3 != 0 {
		t.Errorf("parseQ(\"10\") = %v, want 0 (q > 1 must be rejected)", got3)
	}
}

// TestParseAcceptLanguage_QAfterNonQParam pins #2025:
// When a non-q param precedes q in the same tag (e.g. "en;ext=foo;q=0.5"),
// parseAcceptLanguage must still honor the q value. Pre-fix, only the first
// ';'-param was inspected, so "ext=foo" was the key — q=0.5 was ignored and
// en got q=1.0.
func TestParseAcceptLanguage_QAfterNonQParam(t *testing.T) {
	// "fr;q=0.9, en;ext=foo;q=0.5" — fr should win (0.9 > 0.5).
	got := parseAcceptLanguage("fr;q=0.9, en;ext=foo;q=0.5")
	if len(got) < 2 {
		t.Fatalf("expected 2 locales, got %v", got)
	}
	if got[0] != "fr" {
		t.Errorf("expected fr first (q=0.9 > en's q=0.5); got %v", got)
	}
	if got[1] != "en" {
		t.Errorf("expected en second; got %v", got)
	}

	// Reverse: en;ext=foo;q=0.9 should beat fr;q=0.5.
	got2 := parseAcceptLanguage("en;ext=foo;q=0.9, fr;q=0.5")
	if len(got2) < 2 {
		t.Fatalf("expected 2 locales, got %v", got2)
	}
	if got2[0] != "en" {
		t.Errorf("expected en first (q=0.9); got %v", got2)
	}
}

// TestIsBCP47Tag pins the BCP-47 grammar guard (#2839):
// valid tags (alpha, digits, hyphens) pass; POSIX-style tags with
// underscores, dots, or other non-BCP-47 characters are rejected.
func TestIsBCP47Tag(t *testing.T) {
	valid := []string{"en", "en-US", "id-ID", "zh-Hans-CN", "x-private", "en-001", "und"}
	for _, v := range valid {
		if !isBCP47Tag(v) {
			t.Errorf("isBCP47Tag(%q) = false, want true (valid BCP-47)", v)
		}
	}
	invalid := []string{"", "en_US", "en_US.UTF-8", "fr.UTF-8", "de@euro", "en.utf-8", "en_us.utf-8"}
	for _, v := range invalid {
		if isBCP47Tag(v) {
			t.Errorf("isBCP47Tag(%q) = true, want false (invalid BCP-47)", v)
		}
	}
}

// TestAcceptLocale_BCP47ValidationRejectsPostixLocale pins #2839:
// acceptLocale must return ok=false for POSIX-style locale strings even
// in open-mode (nil supported set), so they never reach <html lang>.
func TestAcceptLocale_BCP47ValidationRejectsPosixLocale(t *testing.T) {
	posixLocales := []i18n.Locale{"en_US.UTF-8", "de_DE.UTF-8", "fr_FR.ISO-8859-1", "zh_CN"}
	for _, loc := range posixLocales {
		if _, ok := acceptLocale(loc, nil); ok {
			t.Errorf("acceptLocale(%q, nil) = ok, want rejected (POSIX locale is not BCP-47)", loc)
		}
	}
}

// TestLocaleResolver_FallbackNormalized pins #2026:
// opts.Fallback must be lowercased (and trimmed) before being returned.
// Pre-fix, "en-US" was returned as-is; downstream translators keyed on
// lowercase would miss.
func TestLocaleResolver_FallbackNormalized(t *testing.T) {
	h, got := captureHandler()
	// Uppercase fallback — must arrive at handler as lowercase.
	mw := LocaleResolver(LocaleResolverOpts{Fallback: "en-US"})
	mw(h).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	if *got != "en-us" {
		t.Errorf("fallback locale = %q, want en-us (must be lowercased)", *got)
	}
}

// TestLocaleResolver_FallbackTrimmed pins that whitespace in Fallback is also stripped.
func TestLocaleResolver_FallbackTrimmed(t *testing.T) {
	h, got := captureHandler()
	mw := LocaleResolver(LocaleResolverOpts{Fallback: "  ID-ID  "})
	mw(h).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	if *got != "id-id" {
		t.Errorf("fallback locale = %q, want id-id (trimmed + lowercased)", *got)
	}
}

// TestNormalizeTerminalLocale pins #3324: the terminal-locale normalizer
// (used for both opts.Fallback and the process default) lowercases +
// trims AND enforces BCP-47 grammar. Valid tags pass (normalized);
// POSIX-style values ("en_US.UTF-8"), other non-BCP-47 characters, and
// the empty string are rejected so they never reach <html lang>.
func TestNormalizeTerminalLocale(t *testing.T) {
	valid := map[i18n.Locale]i18n.Locale{
		"en":       "en",
		"EN-US":    "en-us", // lowercased
		"  Id-ID ": "id-id", // trimmed + lowercased
		"zh-Hans":  "zh-hans",
	}
	for in, want := range valid {
		if got, ok := normalizeTerminalLocale(in); !ok || got != want {
			t.Errorf("normalizeTerminalLocale(%q) = (%q,%v); want (%q,true)", in, got, ok, want)
		}
	}
	invalid := []i18n.Locale{"", "  ", "en_US.UTF-8", "en_US", "de@euro", "fr.UTF-8"}
	for _, in := range invalid {
		if got, ok := normalizeTerminalLocale(in); ok {
			t.Errorf("normalizeTerminalLocale(%q) = (%q,true); want rejected (not BCP-47)", in, got)
		}
	}
}
