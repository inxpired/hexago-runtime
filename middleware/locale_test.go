package middleware

import (
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/i18n"
)

// Accept-Language arrives unauthenticated, so the parser's work is bounded by
// a byte cap and an entry cap. These tests assert what is read, not how long
// it takes.

// ascendingQHeader is n distinct tags with strictly ascending q-values, the
// worst order for a naive sort. Each tag is "xNNNNN".
func ascendingQHeader(n int) string {
	parts := make([]string, n)
	for i := range parts {
		parts[i] = "x" + strconv.Itoa(10000+i) + ";q=0." + strconv.Itoa(100000+i)
	}
	return strings.Join(parts, ",")
}

func TestParseAcceptLanguage_HugeHeaderIsCapped(t *testing.T) {
	got := parseAcceptLanguage(ascendingQHeader(60000))
	if len(got) != maxAcceptLanguageTags {
		t.Fatalf("got %d tags, want the cap %d", len(got), maxAcceptLanguageTags)
	}
	// Only the first entries are examined, then ordered by q.
	if first, last := got[0], got[len(got)-1]; first != i18n.Locale("x"+strconv.Itoa(10000+maxAcceptLanguageTags-1)) || last != "x10000" {
		t.Errorf("got first %q, last %q: want the first %d entries in descending q", first, last, maxAcceptLanguageTags)
	}
}

func TestParseAcceptLanguage_EmptyAndWildcardEntriesCountTowardCap(t *testing.T) {
	for _, filler := range []string{"", "*"} {
		inside := strings.Repeat(filler+",", maxAcceptLanguageTags-1) + "id"
		if got := parseAcceptLanguage(inside); !slices.Equal(got, []i18n.Locale{"id"}) {
			t.Errorf("filler %q: entry number %d must be read; got %v", filler, maxAcceptLanguageTags, got)
		}
		outside := strings.Repeat(filler+",", maxAcceptLanguageTags) + "id"
		if got := parseAcceptLanguage(outside); len(got) != 0 {
			t.Errorf("filler %q: entry number %d must be ignored; got %v", filler, maxAcceptLanguageTags+1, got)
		}
	}
}

func TestParseAcceptLanguage_ByteCapNeverReturnsTruncatedTag(t *testing.T) {
	if got := parseAcceptLanguage(strings.Repeat("a", 100000)); len(got) != 0 {
		t.Errorf("one oversized entry: got %d tags (first %d bytes), want none", len(got), len(got[0]))
	}
	// The second entry straddles the limit: dropped whole.
	straddle := "id," + strings.Repeat("a", maxAcceptLanguageBytes)
	if got := parseAcceptLanguage(straddle); !slices.Equal(got, []i18n.Locale{"id"}) {
		t.Errorf("straddling entry: got %d tags, want only id", len(got))
	}
	// An entry that ends exactly at the limit is complete and kept.
	exact := strings.Repeat("a", maxAcceptLanguageBytes-len(",id")) + ",id"
	got := parseAcceptLanguage(exact + ",fr")
	if len(got) != 2 || got[1] != "id" {
		t.Errorf("entry ending at the limit: got %d tags, want 2 ending in id", len(got))
	}
}

func TestParseAcceptLanguage_EqualQKeepsHeaderOrder(t *testing.T) {
	got := parseAcceptLanguage("de;q=0.5,fr,en;q=0.5,id,nl;q=0.5,ja")
	want := []i18n.Locale{"fr", "id", "ja", "de", "en", "nl"}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestLocaleResolver_BrowserHeaderAndOversizedHeader(t *testing.T) {
	resolve := func(header string, supported []i18n.Locale) i18n.Locale {
		h, got := captureHandler()
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("Accept-Language", header)
		LocaleResolver(LocaleResolverOpts{Supported: supported, Fallback: "en"})(h).ServeHTTP(httptest.NewRecorder(), req)
		return *got
	}
	if got := resolve("id-ID,id;q=0.9,en-US;q=0.8,en;q=0.7", []i18n.Locale{"en", "id"}); got != "id" {
		t.Errorf("browser header: got %q, want id", got)
	}
	// A single entry past the byte cap yields nothing, even in open mode.
	if got := resolve(strings.Repeat("a", 100000), nil); got != "en" {
		t.Errorf("oversized header in open mode: got a %d-byte locale, want the fallback", len(got))
	}
}

// Open mode propagates a client tag to the context and, on the switch path,
// into a cookie, so every source is held to maxLocaleTagBytes.
func TestLocaleResolver_TagLengthCapAppliesToEverySource(t *testing.T) {
	atCap := strings.Repeat("a", maxLocaleTagBytes)
	overCap := atCap + "a"
	sources := []struct {
		name  string
		apply func(r *http.Request, opts *LocaleResolverOpts, tag string)
	}{
		{"header", func(r *http.Request, _ *LocaleResolverOpts, tag string) {
			r.Header.Set("Accept-Language", tag+",x")
		}},
		{"query", func(r *http.Request, _ *LocaleResolverOpts, tag string) {
			r.URL.RawQuery = "setlang=" + tag
		}},
		{"cookie", func(r *http.Request, _ *LocaleResolverOpts, tag string) {
			r.AddCookie(&http.Cookie{Name: "lang", Value: tag, HttpOnly: true, Secure: true})
		}},
		{"claim", func(_ *http.Request, opts *LocaleResolverOpts, tag string) {
			opts.ClaimResolver = func(*http.Request) i18n.Locale { return i18n.Locale(tag) }
		}},
		{"fallback", func(_ *http.Request, opts *LocaleResolverOpts, tag string) {
			opts.Fallback = i18n.Locale(tag)
		}},
	}
	for _, src := range sources {
		for _, tag := range []string{atCap, overCap} {
			t.Run(src.name+"/"+strconv.Itoa(len(tag)), func(t *testing.T) {
				opts := LocaleResolverOpts{QueryParam: "setlang", SetCookie: true, CookieName: "lang"}
				req := httptest.NewRequest(http.MethodPost, "/", nil)
				src.apply(req, &opts, tag)
				h, got := captureHandler()
				rec := httptest.NewRecorder()
				LocaleResolver(opts)(h).ServeHTTP(rec, req)

				if tag == atCap {
					if string(*got) != atCap {
						t.Fatalf("tag at the cap: got %q, want it accepted", *got)
					}
				} else if len(*got) > maxLocaleTagBytes || string(*got) == overCap {
					t.Fatalf("tag over the cap reached the context: %d bytes", len(*got))
				}
				cookies := rec.Result().Cookies()
				wantCookie := src.name == "query" && tag == atCap
				if (len(cookies) == 1) != wantCookie {
					t.Fatalf("got %d cookies, want a cookie only for an accepted query switch", len(cookies))
				}
			})
		}
	}
}

// locale_test.go — the D2 teeth.
//
// The declared default used to be wired ONLY to LocaleResolverOpts.Fallback,
// the last rung of the chain, so a project declaring `locales: {default: id}`
// still served English to any browser sending `Accept-Language: en-US`. The
// docs promised "the locale a first, un-cookied visit resolves to"; the code
// delivered "the locale we use once the browser has had its say".
//
// The contract these teeth pin:
//
//	setlang param > cookie > Default > Accept-Language > ClaimResolver > Fallback
//
// with the whole `Default` rung disappearing when Default is empty, so a
// project that declares no `locales:` keeps today's exact behavior.

// resolveWith runs the middleware over a request built from the given cookie
// and Accept-Language header and returns the locale it stamped on the context.
func resolveWith(t *testing.T, opts LocaleResolverOpts, cookie, acceptLang string) i18n.Locale {
	t.Helper()
	var got i18n.Locale
	h := LocaleResolver(opts)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got = i18n.FromContext(r.Context())
	}))
	req := httptest.NewRequest(http.MethodGet, "/invoices", nil)
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: "lang", Value: cookie})
	}
	if acceptLang != "" {
		req.Header.Set("Accept-Language", acceptLang)
	}
	h.ServeHTTP(httptest.NewRecorder(), req)
	return got
}

// TestLocaleResolver_DeclaredDefaultPrecedence is the D2 table: every
// combination of (cookie, Accept-Language, declared default) that distinguishes
// the old chain from the new one.
//
// The `id`-declared rows are the motivating case — an Indonesian-first
// product must open in Indonesian for a first-time visitor on an English
// browser, and must still honour that visitor's explicit switch (the cookie).
func TestLocaleResolver_DeclaredDefaultPrecedence(t *testing.T) {
	supported := []i18n.Locale{"id", "en"}
	cases := []struct {
		name       string
		declared   i18n.Locale // LocaleResolverOpts.Default
		fallback   i18n.Locale
		cookie     string
		acceptLang string
		want       i18n.Locale
		why        string
	}{
		{
			name: "declared id beats en Accept-Language", declared: "id", fallback: "id",
			acceptLang: "en-US,en;q=0.9", want: "id",
			why: "THE defect: the operator declared an Indonesian-first product; the browser's advertised language must not override that on a first visit",
		},
		{
			name: "cookie beats declared default", declared: "id", fallback: "id",
			cookie: "en", acceptLang: "id-ID", want: "en",
			why: "the visitor switched languages in-app; their explicit choice outranks the operator's opening default",
		},
		{
			name: "declared id with no Accept-Language at all", declared: "id", fallback: "id",
			want: "id",
			why:  "un-cookied, header-less visit resolves to the declared default",
		},
		{
			name: "declared en serves English to an Indonesian browser", declared: "en", fallback: "en",
			acceptLang: "id-ID,id;q=0.9", want: "en",
			why: "symmetry — the rule is 'declared default wins', not 'Indonesian wins'",
		},
		{
			name: "no declared default falls through to Accept-Language", declared: "", fallback: "id",
			acceptLang: "en-US,en;q=0.9", want: "en",
			why: "empty Default removes the rung entirely: this is the historical chain, byte-for-byte",
		},
		{
			name: "no declared default, no header, lands on Fallback", declared: "", fallback: "id",
			want: "id",
			why:  "Fallback stays the terminal answer when nothing else resolves",
		},
		{
			name: "declared default outside Supported degrades to Accept-Language", declared: "fr", fallback: "id",
			acceptLang: "en-US", want: "en",
			why: "a misconfigured Default must not pin every request to a locale the project ships no translations for",
		},
		{
			name: "declared default outside Supported, no header, lands on Fallback", declared: "fr", fallback: "id",
			want: "id",
			why:  "the unsupported Default is skipped, not promoted past the rest of the chain",
		},
		{
			name: "malformed POSIX default is ignored", declared: "id_ID.UTF-8", fallback: "en",
			acceptLang: "id-ID", want: "id",
			why: "a non-BCP-47 Default never reaches <html lang>; resolution continues",
		},
		{
			name: "region-qualified declared default matches its base language", declared: "id-ID", fallback: "en",
			acceptLang: "en-US", want: "id",
			why: "Supported carries the generic tag, so a region-qualified declaration resolves through the prefix match",
		},
		{
			name: "cookie outside Supported does not shadow the declared default", declared: "id", fallback: "id",
			cookie: "de", acceptLang: "en-US", want: "id",
			why: "a stale/hostile cookie is rejected by the Supported filter, and the NEXT rung is now the declared default",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opts := LocaleResolverOpts{
				CookieName: "lang",
				Supported:  supported,
				Default:    tc.declared,
				Fallback:   tc.fallback,
			}
			if got := resolveWith(t, opts, tc.cookie, tc.acceptLang); got != tc.want {
				t.Errorf("locale = %q, want %q\ncookie=%q accept-language=%q declared-default=%q fallback=%q\nwhy: %s",
					got, tc.want, tc.cookie, tc.acceptLang, tc.declared, tc.fallback, tc.why)
			}
		})
	}
}

// TestLocaleResolver_EmptyDefaultIsTheHistoricalChain is the byte-stability
// companion: for every input in the table above, an opts value with Default
// unset must resolve EXACTLY as the same opts did before the rung existed. The
// pre-rung behavior is reconstructed here from its definition (cookie →
// Accept-Language → claim → fallback) rather than trusted, so this is a genuine
// equivalence check and not a restatement of the implementation.
func TestLocaleResolver_EmptyDefaultIsTheHistoricalChain(t *testing.T) {
	supported := []i18n.Locale{"id", "en"}
	claimed := i18n.Locale("")
	opts := LocaleResolverOpts{
		CookieName: "lang",
		Supported:  supported,
		Fallback:   "id",
		ClaimResolver: func(*http.Request) i18n.Locale {
			return claimed
		},
	}
	inputs := []struct{ cookie, acceptLang string }{
		{"", ""},
		{"", "en-US,en;q=0.9"},
		{"", "id-ID"},
		{"en", "id-ID"},
		{"id", "en-US"},
		{"de", "en-US"},
		{"", "*"},
		{"", "xx"},
	}
	for _, claim := range []i18n.Locale{"", "en"} {
		claimed = claim
		for _, in := range inputs {
			got := resolveWith(t, opts, in.cookie, in.acceptLang)
			want := historicalResolve(in.cookie, in.acceptLang, claim, supported, "id")
			if got != want {
				t.Errorf("cookie=%q accept=%q claim=%q: got %q, want %q (historical chain)",
					in.cookie, in.acceptLang, claim, got, want)
			}
		}
	}
}

// historicalResolve is an independent restatement of the PRE-Default chain:
// cookie → Accept-Language → claim → fallback, each filtered by the supported
// set. It exists so the equivalence test above compares the implementation
// against a specification rather than against itself.
func historicalResolve(cookie, acceptLang string, claim i18n.Locale, supported []i18n.Locale, fallback i18n.Locale) i18n.Locale {
	set := normalizeLocaleSet(supported)
	if cookie != "" {
		if loc, ok := acceptLocale(i18n.Locale(cookie), set); ok {
			return loc
		}
	}
	if acceptLang != "" {
		for _, tag := range parseAcceptLanguage(acceptLang) {
			if loc, ok := acceptLocale(tag, set); ok {
				return loc
			}
		}
	}
	if claim != "" {
		if loc, ok := acceptLocale(claim, set); ok {
			return loc
		}
	}
	return fallback
}

// TestLocaleResolver_SwitchParamStillOutranksDeclaredDefault pins that the new
// rung slotted in BELOW the in-app switch: a `?setlang=` choice must still win,
// or the toggle would be inert on a project with a declared default (clicking
// EN would 303 back and re-resolve to the default forever).
func TestLocaleResolver_SwitchParamStillOutranksDeclaredDefault(t *testing.T) {
	var got i18n.Locale
	opts := LocaleResolverOpts{
		CookieName: "lang",
		QueryParam: "setlang",
		SetCookie:  true,
		Supported:  []i18n.Locale{"id", "en"},
		Default:    "id",
		Fallback:   "id",
	}
	h := LocaleResolver(opts)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got = i18n.FromContext(r.Context())
	}))
	// POST so the middleware sets the cookie and CONTINUES to the handler
	// (a GET would 303 before the handler could observe the locale).
	req := httptest.NewRequest(http.MethodPost, "/invoices?setlang=en", nil)
	req.Header.Set("Accept-Language", "id-ID")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if got != "en" {
		t.Errorf("switch param must outrank the declared default: got %q, want %q", got, "en")
	}
	var persisted string
	for _, c := range rec.Result().Cookies() {
		if c.Name == "lang" {
			persisted = c.Value
		}
	}
	if persisted != "en" {
		t.Errorf("switch must persist the choice so the NEXT request outranks the declared default; cookie = %q", persisted)
	}
}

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

// --- Regression tests ---

// TestParseQ_OverflowQValueRejected pins the overflow case:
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

// TestParseAcceptLanguage_QAfterNonQParam pins the non-q param case:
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

// TestIsBCP47Tag pins the BCP-47 grammar guard:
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

// TestAcceptLocale_BCP47ValidationRejectsPostixLocale pins the POSIX-locale rejection:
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

// TestLocaleResolver_FallbackNormalized pins the fallback normalization:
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

// TestNormalizeTerminalLocale pins the terminal-locale normalizer (used for both opts.Fallback and the process default) lowercases +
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

// captureHandler records the locale present on the request context at
// the moment the wrapped handler runs. Tests inspect *got after
// ServeHTTP returns.
func captureHandler() (http.Handler, *i18n.Locale) {
	var got i18n.Locale
	h := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got = i18n.FromContext(r.Context())
	})
	return h, &got
}

func TestLocaleResolver_FallbackWhenNothingSet(t *testing.T) {
	h, got := captureHandler()
	// Fallback is normalized to lowercase, matching the all-locales-lowercased
	// contract that every other resolution path (cookie / Accept-Language /
	// claim) already honors. Before the fix this test expected "id-ID" verbatim,
	// masking the normalization gap.
	mw := LocaleResolver(LocaleResolverOpts{Fallback: "id-ID"})
	mw(h).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	if *got != "id-id" {
		t.Errorf("locale = %q, want id-id (fallback must be lowercased)", *got)
	}
}

func TestLocaleResolver_FallbackEmptyUsesPackageDefault(t *testing.T) {
	prev := i18n.CurrentDefault()
	i18n.SetDefaultLocale("fr")
	t.Cleanup(func() { i18n.SetDefaultLocale(prev) })

	h, got := captureHandler()
	mw := LocaleResolver(LocaleResolverOpts{})
	mw(h).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	if *got != "fr" {
		t.Errorf("locale = %q, want fr", *got)
	}
}

func TestLocaleResolver_AcceptLanguageHeader(t *testing.T) {
	h, got := captureHandler()
	mw := LocaleResolver(LocaleResolverOpts{Fallback: "en"})
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Accept-Language", "id-ID,en;q=0.8")
	mw(h).ServeHTTP(httptest.NewRecorder(), req)
	if *got != "id-id" {
		t.Errorf("locale = %q, want id-id (lowercased)", *got)
	}
}

func TestLocaleResolver_AcceptLanguageQValueOrdering(t *testing.T) {
	h, got := captureHandler()
	mw := LocaleResolver(LocaleResolverOpts{Fallback: "en"})
	req := httptest.NewRequest("GET", "/", nil)
	// Lower q on the first listed tag — resolver must pick the higher-q
	// "fr" even though it appears second.
	req.Header.Set("Accept-Language", "de;q=0.3, fr;q=0.9, en;q=0.5")
	mw(h).ServeHTTP(httptest.NewRecorder(), req)
	if *got != "fr" {
		t.Errorf("locale = %q, want fr (highest q)", *got)
	}
}

func TestLocaleResolver_CookieBeatsHeader(t *testing.T) {
	h, got := captureHandler()
	mw := LocaleResolver(LocaleResolverOpts{
		CookieName: "lang",
		Fallback:   "en",
	})
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Accept-Language", "fr")
	req.AddCookie(&http.Cookie{Name: "lang", Value: "id-ID"})
	mw(h).ServeHTTP(httptest.NewRecorder(), req)
	if *got != "id-id" {
		t.Errorf("locale = %q, want id-id (cookie wins)", *got)
	}
}

func TestLocaleResolver_SupportedFiltersUnsupported(t *testing.T) {
	h, got := captureHandler()
	mw := LocaleResolver(LocaleResolverOpts{
		Supported: []i18n.Locale{"en", "id"},
		Fallback:  "en",
	})
	req := httptest.NewRequest("GET", "/", nil)
	// "fr" is not in Supported → falls back.
	req.Header.Set("Accept-Language", "fr")
	mw(h).ServeHTTP(httptest.NewRecorder(), req)
	if *got != "en" {
		t.Errorf("locale = %q, want en (unsupported fr)", *got)
	}
}

func TestLocaleResolver_SupportedAcceptsLanguagePrefix(t *testing.T) {
	h, got := captureHandler()
	mw := LocaleResolver(LocaleResolverOpts{
		Supported: []i18n.Locale{"en", "id"},
		Fallback:  "en",
	})
	req := httptest.NewRequest("GET", "/", nil)
	// "id-ID" not in supported but its language prefix "id" is.
	req.Header.Set("Accept-Language", "id-ID")
	mw(h).ServeHTTP(httptest.NewRecorder(), req)
	if *got != "id" {
		t.Errorf("locale = %q, want id (prefix match)", *got)
	}
}

func TestLocaleResolver_ClaimRunsLast(t *testing.T) {
	h, got := captureHandler()
	called := false
	mw := LocaleResolver(LocaleResolverOpts{
		CookieName: "lang",
		Fallback:   "en",
		ClaimResolver: func(_ *http.Request) i18n.Locale {
			called = true
			return "fr"
		},
	})
	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(&http.Cookie{Name: "lang", Value: "id"})
	mw(h).ServeHTTP(httptest.NewRecorder(), req)
	if *got != "id" {
		t.Errorf("locale = %q, want id (cookie still wins over claim)", *got)
	}
	if called {
		t.Errorf("ClaimResolver should NOT have been called when cookie matched")
	}
}

func TestLocaleResolver_ClaimUsedWhenOthersAbsent(t *testing.T) {
	h, got := captureHandler()
	mw := LocaleResolver(LocaleResolverOpts{
		Fallback: "en",
		ClaimResolver: func(_ *http.Request) i18n.Locale {
			return "id-ID"
		},
	})
	req := httptest.NewRequest("GET", "/", nil)
	mw(h).ServeHTTP(httptest.NewRecorder(), req)
	if *got != "id-id" {
		t.Errorf("locale = %q, want id-id (from claim)", *got)
	}
}

func TestLocaleResolver_ClaimEmptyFallsThrough(t *testing.T) {
	h, got := captureHandler()
	mw := LocaleResolver(LocaleResolverOpts{
		Fallback:      "en",
		ClaimResolver: func(_ *http.Request) i18n.Locale { return "" },
	})
	mw(h).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	if *got != "en" {
		t.Errorf("locale = %q, want en (fallback)", *got)
	}
}

func TestLocaleResolver_AcceptLanguageWildcardSkipped(t *testing.T) {
	h, got := captureHandler()
	mw := LocaleResolver(LocaleResolverOpts{Fallback: "en"})
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Accept-Language", "*")
	mw(h).ServeHTTP(httptest.NewRecorder(), req)
	if *got != "en" {
		t.Errorf("locale = %q, want en (wildcard skipped)", *got)
	}
}

func TestLocaleResolver_AcceptLanguageMalformedQTreatedAsZero(t *testing.T) {
	h, got := captureHandler()
	mw := LocaleResolver(LocaleResolverOpts{Fallback: "en"})
	req := httptest.NewRequest("GET", "/", nil)
	// Bad q-value drops the tag (q=0); fr survives at q=0.5.
	req.Header.Set("Accept-Language", "de;q=garbage, fr;q=0.5")
	mw(h).ServeHTTP(httptest.NewRecorder(), req)
	if *got != "fr" {
		t.Errorf("locale = %q, want fr (de dropped on bad q)", *got)
	}
}

func TestLocaleResolver_NoSupportedAllowsAnything(t *testing.T) {
	h, got := captureHandler()
	mw := LocaleResolver(LocaleResolverOpts{Fallback: "en"})
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Accept-Language", "xx-YY")
	mw(h).ServeHTTP(httptest.NewRecorder(), req)
	if *got != "xx-yy" {
		t.Errorf("locale = %q, want xx-yy (no Supported filter)", *got)
	}
}

func TestLocaleResolver_CookieEmptyValueIgnored(t *testing.T) {
	h, got := captureHandler()
	mw := LocaleResolver(LocaleResolverOpts{
		CookieName: "lang",
		Fallback:   "en",
	})
	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(&http.Cookie{Name: "lang", Value: ""})
	req.Header.Set("Accept-Language", "fr")
	mw(h).ServeHTTP(httptest.NewRecorder(), req)
	if *got != "fr" {
		t.Errorf("locale = %q, want fr (empty cookie should fall through)", *got)
	}
}

func TestLocaleResolver_NoCookieNameSkipsCookieStrategy(t *testing.T) {
	h, got := captureHandler()
	mw := LocaleResolver(LocaleResolverOpts{Fallback: "en"})
	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(&http.Cookie{Name: "lang", Value: "id"})
	req.Header.Set("Accept-Language", "fr")
	mw(h).ServeHTTP(httptest.NewRecorder(), req)
	if *got != "fr" {
		t.Errorf("locale = %q, want fr (cookie strategy disabled)", *got)
	}
}

// TestLocaleResolver_PosixLocaleRejectedInOpenMode pins the POSIX-locale rejection:
// A POSIX-style locale (en_US.UTF-8) in the Accept-Language header must
// NOT reach <html lang> as "en_us.utf-8". In open-mode (Supported empty),
// the BCP-47 grammar check must reject it and the resolver falls back.
func TestLocaleResolver_PosixLocaleRejectedInOpenMode(t *testing.T) {
	h, got := captureHandler()
	mw := LocaleResolver(LocaleResolverOpts{Fallback: "en"})
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Accept-Language", "en_US.UTF-8")
	mw(h).ServeHTTP(httptest.NewRecorder(), req)
	if *got != "en" {
		t.Errorf("locale = %q, want en (POSIX locale must be rejected, not stored as en_us.utf-8)", *got)
	}
}

// TestLocaleResolver_PosixLocaleInCookieRejected pins the POSIX-locale rejection:
// Same rejection applies when the POSIX locale arrives via cookie.
func TestLocaleResolver_PosixLocaleInCookieRejected(t *testing.T) {
	h, got := captureHandler()
	mw := LocaleResolver(LocaleResolverOpts{
		CookieName: "lang",
		Fallback:   "en",
	})
	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(&http.Cookie{Name: "lang", Value: "en_US.UTF-8"})
	mw(h).ServeHTTP(httptest.NewRecorder(), req)
	if *got != "en" {
		t.Errorf("locale = %q, want en (POSIX locale in cookie must be rejected)", *got)
	}
}

// TestLocaleResolver_PosixFallbackRejected pins the POSIX-fallback rejection:
// A mis-configured POSIX-style Fallback ("en_US.UTF-8") must NOT reach
// <html lang> as "en_us.utf-8". Because the Fallback fails BCP-47
// validation, the resolver ignores it and falls through to the (valid)
// process default instead of propagating the malformed value.
func TestLocaleResolver_PosixFallbackRejected(t *testing.T) {
	prev := i18n.CurrentDefault()
	i18n.SetDefaultLocale("de")
	t.Cleanup(func() { i18n.SetDefaultLocale(prev) })

	h, got := captureHandler()
	mw := LocaleResolver(LocaleResolverOpts{Fallback: "en_US.UTF-8"})
	mw(h).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	if *got != "de" {
		t.Errorf("locale = %q, want de (POSIX fallback rejected → falls through to valid default)", *got)
	}
}

// TestLocaleResolver_PosixDefaultRejected pins the POSIX-default rejection:
// A mis-configured POSIX-style process default (set via SetDefaultLocale)
// with an empty Fallback must NOT reach <html lang>. The resolver returns
// the guaranteed-valid package constant i18n.DefaultLocale — and crucially
// never "" (WithLocale would treat "" as a no-op, re-leaking the invalid
// process default back through FromContext).
func TestLocaleResolver_PosixDefaultRejected(t *testing.T) {
	prev := i18n.CurrentDefault()
	i18n.SetDefaultLocale("en_US.UTF-8")
	t.Cleanup(func() { i18n.SetDefaultLocale(prev) })

	h, got := captureHandler()
	mw := LocaleResolver(LocaleResolverOpts{}) // empty Fallback
	mw(h).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	if *got != i18n.DefaultLocale {
		t.Errorf("locale = %q, want %q (POSIX default rejected → guaranteed-valid constant)", *got, i18n.DefaultLocale)
	}
	if *got == "en_US.UTF-8" || *got == "en_us.utf-8" {
		t.Errorf("locale = %q — malformed POSIX default leaked to <html lang>", *got)
	}
}

// TestLocaleResolver_PosixFallbackFallsToPackageConstantWhenDefaultAlsoBad
// pins the case where BOTH the Fallback and the process default are malformed,
// the resolver still yields the guaranteed-valid package constant, never a
// POSIX value and never "".
func TestLocaleResolver_PosixFallbackFallsToPackageConstantWhenDefaultAlsoBad(t *testing.T) {
	prev := i18n.CurrentDefault()
	i18n.SetDefaultLocale("de_DE.UTF-8")
	t.Cleanup(func() { i18n.SetDefaultLocale(prev) })

	h, got := captureHandler()
	mw := LocaleResolver(LocaleResolverOpts{Fallback: "en_US.UTF-8"})
	mw(h).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	if *got != i18n.DefaultLocale {
		t.Errorf("locale = %q, want %q (both fallback + default malformed → package constant)", *got, i18n.DefaultLocale)
	}
}

func TestLocaleResolver_ChainsWithDownstreamHandler(t *testing.T) {
	// Smoke test: resolver does not write to the response or block the
	// downstream handler from doing so.
	mw := LocaleResolver(LocaleResolverOpts{Fallback: "en"})
	h := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != http.StatusTeapot {
		t.Errorf("status = %d, want %d", rec.Code, http.StatusTeapot)
	}
}

func TestLocaleResolver_TCRoundTrip(t *testing.T) {
	// End-to-end: resolver attaches locale → handler calls TC →
	// installed translator sees the resolved locale.
	prevTrans := func(loc i18n.Locale, key string) string { return string(loc) + ":" + key }
	i18n.SetTranslator(prevTrans)
	t.Cleanup(func() { i18n.SetTranslator(nil) })

	var rendered string
	h := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		rendered = i18n.TC(r.Context(), "common.search")
	})
	mw := LocaleResolver(LocaleResolverOpts{
		CookieName: "lang",
		Fallback:   "en",
	})
	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(&http.Cookie{Name: "lang", Value: "id-ID"})
	mw(h).ServeHTTP(httptest.NewRecorder(), req)

	if rendered != "id-id:common.search" {
		t.Errorf("TC output = %q, want id-id:common.search", rendered)
	}
}
