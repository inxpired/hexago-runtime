package htmltmpl_test

// Regression tests for issues #2282 and #2289.

import (
	"bytes"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
)

// =============================================================================
// #2282: view.Select.SelectedValues silently inoperative — renderSelect never
// emits HTML 'multiple', and view.Select has no Multiple field.
//
// Mechanism: view.Select.SelectedValues documents multi-select pre-selection
// but view.Select has no Multiple bool, so renderSelect never emits the
// `multiple` attribute on <select>. Without `multiple`, browsers enforce
// single-selection regardless of how many <option>s carry `selected`; the last
// selected option wins and the others are silently dropped on form submit.
// =============================================================================

// TestRenderSelect_MultipleFieldExists is the compile-time + runtime guard for
// #2282. view.Select must have a Multiple field so callers can opt in to
// multi-select behaviour.
//
// RED before fix: view.Select has no Multiple field → compilation error here.
// GREEN after fix: Multiple exists and the test body runs.
func TestRenderSelect_MultipleFieldExists(t *testing.T) {
	// This test is primarily a compile-time check: if view.Select gains the
	// Multiple field, this file compiles. If it doesn't, the compiler rejects
	// the struct literal below.
	n := view.Select{
		Name:     "colors",
		Multiple: true,
		Options: []view.SelectOption{
			{Value: "red", Label: "Red"},
			{Value: "blue", Label: "Blue"},
		},
		SelectedValues: []string{"red", "blue"},
	}

	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, n); err != nil {
		t.Fatalf("renderSelect with Multiple=true: %v", err)
	}
	got := buf.String()

	// The <select> element must carry the `multiple` attribute.
	if !strings.Contains(got, " multiple") {
		t.Errorf("#2282 renderSelect Multiple=true: `multiple` attribute missing from <select>\n got: %s", got)
	}
}

// TestRenderSelect_MultipleEmitsAttribute verifies that setting Multiple=true
// on view.Select produces a <select multiple> element.
//
// RED before fix: `multiple` absent (no such field, or field ignored).
// GREEN after fix: `multiple` attribute present.
func TestRenderSelect_MultipleEmitsAttribute(t *testing.T) {
	n := view.Select{
		Name:     "tags",
		Multiple: true,
		Options: []view.SelectOption{
			{Value: "a", Label: "A"},
		},
	}

	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, n); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()

	if !strings.Contains(got, " multiple") {
		t.Errorf("#2282 Select{Multiple:true}: `multiple` attribute absent\n got: %s", got)
	}
}

// TestRenderSelect_MultipleAbsentByDefault verifies that Multiple=false (the
// zero value) does NOT emit `multiple`, preserving backward-compat for all
// pre-#2282 call sites.
func TestRenderSelect_MultipleAbsentByDefault(t *testing.T) {
	n := view.Select{
		Name: "size",
		Options: []view.SelectOption{
			{Value: "s", Label: "S"},
			{Value: "l", Label: "L"},
		},
	}

	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, n); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()

	if strings.Contains(got, " multiple") {
		t.Errorf("#2282 Select{Multiple:false}: `multiple` attribute should be absent\n got: %s", got)
	}
}

// TestRenderSelect_MultipleWithSelectedValues verifies that Multiple=true
// combined with SelectedValues correctly pre-selects multiple <option>s.
func TestRenderSelect_MultipleWithSelectedValues(t *testing.T) {
	n := view.Select{
		Name:     "fruits",
		Multiple: true,
		Options: []view.SelectOption{
			{Value: "apple", Label: "Apple"},
			{Value: "banana", Label: "Banana"},
			{Value: "cherry", Label: "Cherry"},
		},
		SelectedValues: []string{"apple", "cherry"},
	}

	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, n); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()

	if !strings.Contains(got, " multiple") {
		t.Errorf("#2282 <select> missing `multiple` attribute\n got: %s", got)
	}
	// Both pre-selected options must carry `selected`.
	if strings.Count(got, " selected") < 2 {
		t.Errorf("#2282 expected at least 2 `selected` attributes (apple, cherry)\n got: %s", got)
	}
}

// =============================================================================
// #2289: PageMeta.OGURL/OGImage bypass safeHref — javascript:/data: in
// OG/Twitter meta content.
//
// Mechanism: renderPageMeta routes m.Canonical through safeHref, but m.OGURL
// (renderer.go:2208), m.OGImage (2219), and the twitter:image repeat (2278)
// use plain writeAttr with no scheme validation. A javascript:/data: payload
// in those fields passes through unfiltered, violating the renderer's own
// sanitization policy and enabling open-redirect/phishing for bots/scrapers.
// =============================================================================

// TestRenderPageMeta_OGURLRejectsDangerousScheme is the regression test for
// #2289 (og:url side).
//
// RED before the #2289 fix: javascript: passed through unfiltered.
// RED before the #3934 fix: javascript: was neutralised to content="#" —
// which itself misleads scrapers more than omitting the tag (the exact
// anti-pattern seo.OGMetaWithURL's docs call out, #3338).
// GREEN after #3934: og:url is suppressed entirely — none of these three
// inputs carry a host, so they also fail the absolute-URL gate.
func TestRenderPageMeta_OGURLRejectsDangerousScheme(t *testing.T) {
	cases := []struct {
		scheme string
		input  string
	}{
		{"javascript", "javascript:alert(1)"},
		{"data", "data:text/html,<h1>phish</h1>"},
		{"vbscript", "vbscript:msgbox(1)"},
	}

	for _, tc := range cases {
		t.Run(tc.scheme, func(t *testing.T) {
			var buf bytes.Buffer
			if err := renderPageVia(t, &buf, view.Page{
				Title: "t",
				Meta:  &view.PageMeta{OGURL: tc.input},
			}); err != nil {
				t.Fatalf("render: %v", err)
			}
			got := buf.String()

			// The dangerous scheme must not appear verbatim in the output.
			if strings.Contains(got, tc.input) {
				t.Errorf("#2289 og:url: dangerous scheme %q passed through unfiltered\n got: %s",
					tc.input, got)
			}
			// #3934: the tag must be suppressed entirely, not emitted as
			// content="#" — a "#" og:url misleads scrapers more than no
			// og:url at all (same policy as seo.OGMetaWithURL, #3338).
			if strings.Contains(got, `property="og:url"`) {
				t.Errorf("#3934 og:url: expected tag suppressed for dangerous/non-absolute input, but it was emitted\n got: %s", got)
			}
		})
	}
}

// TestRenderPageMeta_OGURLDangerousAbsoluteSchemeSuppressed covers a
// dangerous scheme that DOES carry a host (so it clears the #3934
// absolute-URL gate) and must still be caught by the safeHref scheme
// check and suppressed — not emitted as content="#".
func TestRenderPageMeta_OGURLDangerousAbsoluteSchemeSuppressed(t *testing.T) {
	input := "javascript://evil.example/%0aalert(1)"
	var buf bytes.Buffer
	if err := renderPageVia(t, &buf, view.Page{
		Title: "t",
		Meta:  &view.PageMeta{OGURL: input},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if strings.Contains(got, `property="og:url"`) {
		t.Errorf("#3934 og:url: expected tag suppressed for dangerous absolute-shaped scheme, but it was emitted\n got: %s", got)
	}
}

// TestRenderPageMeta_CanonicalNonAbsoluteSuppressed is the regression test
// for #3934's Canonical half: a relative canonical must be suppressed
// entirely, mirroring seo.CanonicalLink's enforced absolute-URL contract
// (#3436) — a relative canonical is re-anchored by each crawler to
// whatever URL it fetched, worse than omitting the tag.
func TestRenderPageMeta_CanonicalNonAbsoluteSuppressed(t *testing.T) {
	cases := []string{
		"/catalog/books",      // site-relative path
		"//example.com/x",     // protocol-relative
		"javascript:alert(1)", // dangerous, also non-absolute
	}
	for _, in := range cases {
		t.Run(in, func(t *testing.T) {
			var buf bytes.Buffer
			if err := renderPageVia(t, &buf, view.Page{
				Title: "t",
				Meta:  &view.PageMeta{Canonical: in},
			}); err != nil {
				t.Fatalf("render: %v", err)
			}
			got := buf.String()
			if strings.Contains(got, `rel="canonical"`) {
				t.Errorf("#3934 canonical: expected tag suppressed for non-absolute input %q, but it was emitted\n got: %s", in, got)
			}
		})
	}
}

// TestRenderPageMeta_CanonicalAbsoluteUnchanged verifies the common case —
// a normal absolute https: canonical — still emits, unaffected by the
// #3934 absolute-URL gate.
func TestRenderPageMeta_CanonicalAbsoluteUnchanged(t *testing.T) {
	absolute := "https://example.com/catalog/books"
	var buf bytes.Buffer
	if err := renderPageVia(t, &buf, view.Page{
		Title: "t",
		Meta:  &view.PageMeta{Canonical: absolute},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, `rel="canonical"`) || !strings.Contains(got, absolute) {
		t.Errorf("#3934 canonical: expected absolute canonical to be emitted unchanged\n got: %s", got)
	}
}

// TestRenderPageMeta_OGImageRejectsDangerousScheme is the regression test for
// #2289 (og:image side).
//
// og:image and the mirrored twitter:image must both be sanitised.
// RED before fix: javascript: passes through.
// GREEN after fix: neutralised to "#".
func TestRenderPageMeta_OGImageRejectsDangerousScheme(t *testing.T) {
	cases := []struct {
		scheme string
		input  string
	}{
		{"javascript", "javascript:void(0)"},
		{"data", "data:image/svg+xml,<svg/>"},
	}

	for _, tc := range cases {
		t.Run(tc.scheme, func(t *testing.T) {
			var buf bytes.Buffer
			if err := renderPageVia(t, &buf, view.Page{
				Title: "t",
				Meta:  &view.PageMeta{OGImage: tc.input},
			}); err != nil {
				t.Fatalf("render: %v", err)
			}
			got := buf.String()

			// og:image
			if strings.Contains(got, `property="og:image"`) && strings.Contains(got, tc.input) {
				t.Errorf("#2289 og:image: dangerous scheme %q passed through\n got: %s", tc.input, got)
			}
			// twitter:image mirrors OGImage — must be sanitised too
			if strings.Contains(got, `name="twitter:image"`) && strings.Contains(got, tc.input) {
				t.Errorf("#2289 twitter:image: dangerous scheme %q passed through\n got: %s", tc.input, got)
			}
		})
	}
}

// TestRenderPageMeta_SafeOGURLUnchanged verifies that valid https: URLs pass
// through safeHref intact — no regression for the common case.
func TestRenderPageMeta_SafeOGURLUnchanged(t *testing.T) {
	safeURL := "https://example.com/page?a=1&b=2"
	var buf bytes.Buffer
	if err := renderPageVia(t, &buf, view.Page{
		Title: "t",
		Meta:  &view.PageMeta{OGURL: safeURL},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	// & must appear as &amp; in attribute context; the rest must be unchanged.
	if !strings.Contains(got, "https://example.com/page?a=1") {
		t.Errorf("safe og:url URL not preserved after safeHref\n got: %s", got)
	}
}

// TestRenderPageMeta_SafeOGImageUnchanged verifies that valid https: image
// URLs pass through unmodified.
func TestRenderPageMeta_SafeOGImageUnchanged(t *testing.T) {
	safeURL := "https://cdn.example.com/img.png"
	var buf bytes.Buffer
	if err := renderPageVia(t, &buf, view.Page{
		Title: "t",
		Meta:  &view.PageMeta{OGImage: safeURL},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, safeURL) {
		t.Errorf("safe og:image URL not preserved after safeHref\n got: %s", got)
	}
}
