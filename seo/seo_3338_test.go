package seo_test

import (
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/seo"
)

// ─────────────────────── #3338 — og:url via OGMetaWithURL ────────────────────
//
// The OpenGraph Protocol (ogp.me) marks four properties REQUIRED for every
// page: og:title, og:type, og:image, og:url. OGMeta/OGMetaAbsolute emit the
// first three but had no og:url path at all — social crawlers then
// canonicalize the OG object to whatever URL they fetched (UTM variants,
// pagination query strings, trailing-slash variants), splitting share counts
// across URL variants. OGMetaWithURL closes the gap additively (the package
// convention set by OGMetaAbsolute in #1292: new strict-superset variant,
// never a breaking signature change).

// TestOGMetaWithURL_EmitsAllFourRequiredProperties pins the design property
// the helper exists for: a single call can now produce ALL FOUR
// OGP-required tags. This is the assertion that was impossible to write
// against OGMeta/OGMetaAbsolute (the #3338 defect).
func TestOGMetaWithURL_EmitsAllFourRequiredProperties(t *testing.T) {
	nodes := seo.OGMetaWithURL(
		"https://example.com",
		"/blog/post",
		"Post Title",
		"A description.",
		"/assets/og.png",
		"article",
	)
	got := renderHead(t, nodes...)
	for _, required := range []string{
		`<meta property="og:title" content="Post Title">`,
		`<meta property="og:type" content="article">`,
		`<meta property="og:image" content="https://example.com/assets/og.png">`,
		`<meta property="og:url" content="https://example.com/blog/post">`,
	} {
		if !strings.Contains(got, required) {
			t.Errorf("OGP-required tag missing: %q in\n%s", required, got)
		}
	}
}

// TestOGMetaWithURL_AbsolutePageURLPassThrough asserts an already-absolute
// pageURL is emitted verbatim, not double-prefixed — the same Absolutize
// pass-through property og:image relies on.
func TestOGMetaWithURL_AbsolutePageURLPassThrough(t *testing.T) {
	nodes := seo.OGMetaWithURL(
		"https://example.com",
		"https://example.com/blog/post",
		"T", "", "", "website",
	)
	got := renderHead(t, nodes...)
	if !strings.Contains(got, `<meta property="og:url" content="https://example.com/blog/post">`) {
		t.Errorf("absolute pageURL not emitted verbatim:\n%s", got)
	}
	if strings.Contains(got, "example.com/https://") {
		t.Errorf("absolute pageURL was double-prefixed:\n%s", got)
	}
}

// TestOGMetaWithURL_RelativeURLWithoutBaseSkipsOGURL pins the
// absolute-or-nothing contract: a relative pageURL that cannot be resolved
// (empty canonicalBase — local dev, tests) must NOT ship a relative og:url.
// A relative og:url is invalid OGP markup and reproduces the exact
// fetched-URL ambiguity og:url exists to remove — emitting nothing is
// strictly better. Same contract as CanonicalLink (#3436).
func TestOGMetaWithURL_RelativeURLWithoutBaseSkipsOGURL(t *testing.T) {
	nodes := seo.OGMetaWithURL("", "/blog/post", "T", "", "", "website")
	got := renderHead(t, nodes...)
	if strings.Contains(got, "og:url") {
		t.Errorf("relative og:url must be suppressed, not emitted:\n%s", got)
	}
	// The rest of the OG set must be unaffected by the skip.
	if !strings.Contains(got, `og:title`) {
		t.Errorf("og:title missing when og:url is skipped:\n%s", got)
	}
}

// TestOGMetaWithURL_ProtocolRelativePageURLSkipsOGURL: protocol-relative
// URLs ("//example.com/x") carry a host but no scheme — crawlers resolving
// the OG object need a fully-qualified URL, so these are also suppressed.
func TestOGMetaWithURL_ProtocolRelativePageURLSkipsOGURL(t *testing.T) {
	nodes := seo.OGMetaWithURL("", "//example.com/blog/post", "T", "", "", "website")
	got := renderHead(t, nodes...)
	if strings.Contains(got, "og:url") {
		t.Errorf("protocol-relative og:url must be suppressed:\n%s", got)
	}
}

// TestOGMetaWithURL_EmptyPageURLSkipsOGURL: empty pageURL emits no og:url
// tag (no content="" placeholder leaked to crawlers) — matching the
// omit-when-empty guard every other OGMeta axis applies (#2246).
func TestOGMetaWithURL_EmptyPageURLSkipsOGURL(t *testing.T) {
	nodes := seo.OGMetaWithURL("https://example.com", "", "T", "", "", "website")
	got := renderHead(t, nodes...)
	if strings.Contains(got, "og:url") {
		t.Errorf("empty pageURL must emit no og:url tag:\n%s", got)
	}
}

// TestOGMetaWithURL_SupersetOfOGMetaAbsolute pins the migration contract
// promised by the godoc: with an empty pageURL the output is byte-identical
// to OGMetaAbsolute — callers upgrade by inserting one argument, nothing
// else about their emitted head changes.
func TestOGMetaWithURL_SupersetOfOGMetaAbsolute(t *testing.T) {
	viaWithURL := renderHead(t,
		seo.OGMetaWithURL("https://example.com", "", "T", "D", "/og.png", "website")...)
	viaAbsolute := renderHead(t,
		seo.OGMetaAbsolute("https://example.com", "T", "D", "/og.png", "website")...)
	if viaWithURL != viaAbsolute {
		t.Errorf("OGMetaWithURL with empty pageURL must match OGMetaAbsolute byte-for-byte:\nWithURL:  %s\nAbsolute: %s",
			viaWithURL, viaAbsolute)
	}
}

// TestOGMetaWithURL_DangerousPageURLSuppressed asserts the chokepoint
// policy (#2289/#2747) extends to og:url: dangerous schemes never reach
// the emitted head — and unlike og:image (which downgrades to the "#"
// placeholder), og:url is suppressed entirely, because a "#" og:url would
// mislead crawlers more than no og:url at all (the CanonicalLink posture).
func TestOGMetaWithURL_DangerousPageURLSuppressed(t *testing.T) {
	cases := []struct {
		name    string
		pageURL string
	}{
		{"javascript scheme", "javascript:alert(1)"},
		{"data scheme", "data:text/html,<script>alert(1)</script>"},
		{"vbscript scheme", "vbscript:msgbox(1)"},
		{"control-char bypass", "java\tscript:alert(1)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			nodes := seo.OGMetaWithURL("", tc.pageURL, "T", "", "", "website")
			got := renderHead(t, nodes...)
			if strings.Contains(got, "og:url") {
				t.Errorf("dangerous pageURL %q emitted an og:url tag:\n%s", tc.pageURL, got)
			}
			if strings.Contains(got, "alert(1)") || strings.Contains(got, "msgbox(1)") {
				t.Errorf("dangerous pageURL %q leaked into output:\n%s", tc.pageURL, got)
			}
		})
	}
}
