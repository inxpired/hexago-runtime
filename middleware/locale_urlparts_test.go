package middleware

// locale_urlparts_test.go — the URL-surgery primitives behind the locale
// switch's 303 redirect and its per-locale switch hrefs.
//
// These four helpers decide the exact bytes that end up in a `Location` header
// and in every toggle `<a href>`, so their edge behaviour is a security and a
// correctness surface at once:
//
//   - The redirect target must stay SAME-ORIGIN. A request path of
//     "//evil.example/x" would otherwise surface in Location as a
//     scheme-relative URL — an open redirect.
//   - The "same URL minus the switch param" contract is BYTE-preserving.
//     url.Values.Encode() would re-sort and re-encode every remaining pair,
//     which breaks filters/page/sort that depend on their original form.
//   - The strip must agree with what Query() DECODES, or a percent-encoded
//     "set%6Cang=..." would survive the strip and cause a redirect loop.

import (
	"net/url"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/i18n"
)

// TestSafeRedirectPath_StaysSameOrigin pins the open-redirect guard and the
// empty-path default.
func TestSafeRedirectPath_StaysSameOrigin(t *testing.T) {
	cases := []struct{ raw, want string }{
		{"/invoices", "/invoices"},
		{"", "/"},
		{"//evil.example/x", "/evil.example/x"},
		{"///evil.example/x", "/evil.example/x"},
	}
	for _, tc := range cases {
		t.Run("path="+tc.raw, func(t *testing.T) {
			u := &url.URL{Path: tc.raw}
			got := safeRedirectPath(u)
			if got != tc.want {
				t.Errorf("safeRedirectPath(%q) = %q, want %q", tc.raw, got, tc.want)
			}
			if strings.HasPrefix(got, "//") {
				t.Errorf("safeRedirectPath(%q) = %q — a scheme-relative Location is an open redirect", tc.raw, got)
			}
		})
	}
}

// TestRemoveQueryParam_PreservesEveryOtherPairByteForByte pins the strip: the
// switch param goes (in every encoding Query() would decode to it), and
// everything else survives in its original order and original bytes.
func TestRemoveQueryParam_PreservesEveryOtherPairByteForByte(t *testing.T) {
	cases := []struct {
		name, rawQuery, param, want string
	}{
		{"empty query", "", "setlang", ""},
		{"only the switch param", "setlang=id", "setlang", ""},
		{"order and encoding preserved", "q=a%20b&page=2&setlang=id&sort=-name", "setlang", "q=a%20b&page=2&sort=-name"},
		{"every occurrence removed", "setlang=id&q=x&setlang=en", "setlang", "q=x"},
		{"percent-encoded key still stripped", "q=x&set%6Cang=id", "setlang", "q=x"},
		{"a different param is untouched", "q=x&other=1", "setlang", "q=x&other=1"},
		{"valueless pair survives", "debug&q=x", "setlang", "debug&q=x"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := removeQueryParam(tc.rawQuery, tc.param); got != tc.want {
				t.Errorf("removeQueryParam(%q, %q) = %q, want %q", tc.rawQuery, tc.param, got, tc.want)
			}
		})
	}
}

// TestStripSwitchParam_BuildsTheRedirectTarget pins the composition the 303
// uses: the hardened path, plus the surviving query only when there is one.
func TestStripSwitchParam_BuildsTheRedirectTarget(t *testing.T) {
	cases := []struct {
		name, path, rawQuery, want string
	}{
		{"query survives", "/invoices", "page=2&setlang=id", "/invoices?page=2"},
		{"no query left — no trailing ?", "/invoices", "setlang=id", "/invoices"},
		{"no query at all", "/invoices", "", "/invoices"},
		{"scheme-relative path collapsed", "//evil.example/x", "setlang=id", "/evil.example/x"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			u := &url.URL{Path: tc.path, RawQuery: tc.rawQuery}
			if got := stripSwitchParam(u, "setlang"); got != tc.want {
				t.Errorf("stripSwitchParam = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestSwitchHrefs_OneHrefPerSupportedLocale pins the toggle's link set: one
// entry per supported locale, each the CURRENT URL with the switch param
// REPLACED (never appended twice), and nothing at all when the project declares
// no supported set — the self-suppression that keeps a monolingual project
// byte-identical.
func TestSwitchHrefs_OneHrefPerSupportedLocale(t *testing.T) {
	t.Run("no supported locales — no control", func(t *testing.T) {
		u := &url.URL{Path: "/invoices", RawQuery: "page=2"}
		if got := switchHrefs(u, "setlang", nil); got != nil {
			t.Errorf("switchHrefs = %v, want nil so the toggle renders nothing", got)
		}
		if got := switchHrefs(u, "setlang", []i18n.Locale{}); got != nil {
			t.Errorf("switchHrefs = %v, want nil for an empty supported set", got)
		}
	})

	t.Run("existing params preserved, switch param replaced", func(t *testing.T) {
		u := &url.URL{Path: "/invoices", RawQuery: "q=a%20b&page=2&setlang=en"}
		got := switchHrefs(u, "setlang", []i18n.Locale{"en", "id"})
		if len(got) != 2 {
			t.Fatalf("switchHrefs = %v, want one href per supported locale", got)
		}
		for loc, href := range got {
			if strings.Count(href, "setlang=") != 1 {
				t.Errorf("href for %q = %q — the existing switch param must be replaced, not appended", loc, href)
			}
			if !strings.HasPrefix(href, "/invoices?q=a%20b&page=2&") {
				t.Errorf("href for %q = %q — the surviving params lost their order/encoding", loc, href)
			}
			if !strings.HasSuffix(href, "setlang="+string(loc)) {
				t.Errorf("href for %q = %q — it does not target that locale", loc, href)
			}
		}
	})

	t.Run("a path-only URL still gets a query", func(t *testing.T) {
		u := &url.URL{Path: "/invoices"}
		got := switchHrefs(u, "setlang", []i18n.Locale{"id"})
		if got["id"] != "/invoices?setlang=id" {
			t.Errorf("href = %q, want /invoices?setlang=id", got["id"])
		}
	})
}

// TestNormalizeLocaleList_KeepsDeclaredOrderAndDropsNoise pins the ordered
// sibling of normalizeLocaleSet. The toggle renders one control per entry IN
// DECLARED ORDER (a map cannot preserve that), and blank/duplicate entries in
// a hand-edited `locales:` list must not produce a blank or doubled control.
func TestNormalizeLocaleList_KeepsDeclaredOrderAndDropsNoise(t *testing.T) {
	got := normalizeLocaleList([]i18n.Locale{"EN", "  ", "id", "EN", " ID ", "", "pt-BR"})
	want := []i18n.Locale{"en", "id", "pt-br"}
	if len(got) != len(want) {
		t.Fatalf("normalizeLocaleList = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("normalizeLocaleList[%d] = %q, want %q (declared order must survive)", i, got[i], want[i])
		}
	}
	if got := normalizeLocaleList(nil); got != nil {
		t.Errorf("normalizeLocaleList(nil) = %v, want nil", got)
	}
}

// TestParseQ_HonorsTheConstrainedGrammar pins the hand-rolled q-value parser
// against the shapes real proxies and hostile clients emit. Anything outside
// [0,1] — or anything malformed — is 0, which drops the tag rather than letting
// it outrank a legitimate one.
func TestParseQ_HonorsTheConstrainedGrammar(t *testing.T) {
	cases := []struct {
		in   string
		want float64
	}{
		{"1", 1},
		{"1.0", 1},
		{"0", 0},
		{"0.5", 0.5},
		{"0.001", 0.001},
		{"", 0},
		{"abc", 0},       // no digits at all
		{"0.5x", 0.5},    // trailing junk after a valid fraction
		{"0x9", 0},       // trailing junk after a valid whole part
		{"2", 0},         // out of range
		{"1.5", 0},       // out of range
		{"-0.5", 0},      // negative
		{"999999999", 0}, // overflow guard: any whole part > 1 is invalid
	}
	for _, tc := range cases {
		t.Run("q="+tc.in, func(t *testing.T) {
			if got := parseQ(tc.in); got != tc.want {
				t.Errorf("parseQ(%q) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}
