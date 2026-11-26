package seo_test

import (
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/seo"
)

// ─────────────────── #3436 — CanonicalLink absolute-URL contract ─────────────
//
// CanonicalLink's godoc always required an absolute URL ("for the given
// absolute URL"; the parameter is named absoluteURL) but the body emitted
// its argument verbatim — a relative canonical could silently ship.
// Google's canonical-URL specification requires absolute canonicals: a
// relative href is re-anchored by each crawler against whatever URL it
// fetched, which is precisely the ambiguity a canonical exists to remove.
// The fix enforces the documented contract: emit absolute-or-nothing.
//
// Design fork interrogated: "return an error" vs "skip-with-empty". The
// package posture is that a page-level SEO hint never fails a page render
// (every helper returns view.Node, never error; jsonLDScript swallows
// marshal failures; CanonicalLink itself already suppresses dangerous
// schemes to empty rather than emitting "#"). Skip-with-empty is the only
// shape consistent with that posture.

// TestCanonicalLink_RelativeURLSuppressed is the RED-before-fix assertion:
// a site-relative path must not ship as a canonical href.
func TestCanonicalLink_RelativeURLSuppressed(t *testing.T) {
	cases := []struct {
		name string
		url  string
	}{
		{"site-rooted path", "/blog/post"},
		{"bare relative path", "blog/post"},
		{"dot-relative path", "./blog/post"},
		{"query-only", "?page=2"},
		{"fragment-only", "#section"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := renderHead(t, seo.CanonicalLink(tc.url))
			if strings.Contains(got, "canonical") {
				t.Errorf("CanonicalLink(%q): relative URL emitted a canonical link (#3436);\nrendered:\n%s",
					tc.url, got)
			}
		})
	}
}

// TestCanonicalLink_ProtocolRelativeSuppressed: "//example.com/x" carries a
// host but no scheme — not the fully-qualified form Google's spec requires,
// so it is suppressed too (scheme AND host are both mandatory).
func TestCanonicalLink_ProtocolRelativeSuppressed(t *testing.T) {
	got := renderHead(t, seo.CanonicalLink("//example.com/blog/post"))
	if strings.Contains(got, "canonical") {
		t.Errorf("protocol-relative canonical must be suppressed (#3436);\nrendered:\n%s", got)
	}
}

// TestCanonicalLink_OpaqueURINoHostSuppressed: URIs with a scheme but no
// host (mailto:, tel:) can never be a page's canonical location — the
// scheme+host requirement rejects them as a pair.
func TestCanonicalLink_OpaqueURINoHostSuppressed(t *testing.T) {
	for _, u := range []string{"mailto:hi@example.com", "tel:+15551234567"} {
		if got := renderHead(t, seo.CanonicalLink(u)); strings.Contains(got, "canonical") {
			t.Errorf("CanonicalLink(%q): host-less URI emitted a canonical link (#3436);\nrendered:\n%s", u, got)
		}
	}
}

// TestCanonicalLink_UnparseableURLSuppressed: input net/url cannot parse
// (control characters) cannot be validated as absolute, so it is
// suppressed rather than emitted on faith.
func TestCanonicalLink_UnparseableURLSuppressed(t *testing.T) {
	got := renderHead(t, seo.CanonicalLink("https://exa\x00mple.com/x"))
	if strings.Contains(got, "canonical") {
		t.Errorf("unparseable URL emitted a canonical link (#3436);\nrendered:\n%s", got)
	}
}

// TestCanonicalLink_AbsoluteURLStillEmits is the over-suppression guard:
// the validation must not reject the documented happy path — absolute
// http(s) URLs, including ones with ports, query strings, and fragments.
func TestCanonicalLink_AbsoluteURLStillEmits(t *testing.T) {
	cases := []struct {
		name string
		url  string
		want string
	}{
		{
			"https",
			"https://example.com/blog/post",
			`<link rel="canonical" href="https://example.com/blog/post">`,
		},
		{
			"http",
			"http://example.com/",
			`<link rel="canonical" href="http://example.com/">`,
		},
		{
			"host with port",
			"https://example.com:8443/page",
			`<link rel="canonical" href="https://example.com:8443/page">`,
		},
		{
			"query string survives (escaped)",
			"https://example.com/search?q=go&page=2",
			`href="https://example.com/search?q=go&amp;page=2"`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := renderHead(t, seo.CanonicalLink(tc.url))
			if !strings.Contains(got, tc.want) {
				t.Errorf("CanonicalLink(%q): expected %q in output;\nrendered:\n%s", tc.url, tc.want, got)
			}
		})
	}
}

// TestCanonicalLink_AbsolutizeIsTheDocumentedEscapeHatch pins the caller
// guidance the godoc gives for relative paths: resolve via Absolutize
// first, and the resolved URL then round-trips through the validation.
func TestCanonicalLink_AbsolutizeIsTheDocumentedEscapeHatch(t *testing.T) {
	got := renderHead(t, seo.CanonicalLink(seo.Absolutize("https://example.com", "/blog/post")))
	want := `<link rel="canonical" href="https://example.com/blog/post">`
	if !strings.Contains(got, want) {
		t.Errorf("Absolutize→CanonicalLink round-trip broken; want %q in:\n%s", want, got)
	}
}
