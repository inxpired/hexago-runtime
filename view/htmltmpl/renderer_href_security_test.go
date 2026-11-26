package htmltmpl_test

// renderer_href_security_test.go — regression guard for issues #824 and #940.
//
// Property under test: the htmltmpl renderer neutralises dangerous URI
// schemes in Link.Href and Image.Src before emitting href="..." / src="..."
// attributes so that javascript:/data:/vbscript: XSS vectors are blocked at
// the single shared rendering chokepoint (safeHref, called from both
// renderLink and renderImage).
//
// Six property axes are verified:
//
//  (a) Dangerous hrefs (javascript:/data:/vbscript:) are replaced with "#"
//      — the page emits a safe inert anchor rather than an executable href.
//  (b) Legitimate hrefs (https:// / mailto: / tel: / /relative / #anchor)
//      pass through unchanged — no false positives for real-world CTA URLs.
//  (c) At least one delegating component (ctastrip.CTAHref) inherits the
//      href protection through the shared view.Link path — components do NOT
//      need their own sanitisation; the renderer is the single gate.
//  (d) Dangerous Image.Src values (javascript:/data:/vbscript:) are replaced
//      with "#" — the page emits src="#" rather than an executable src.
//  (e) Legitimate Image.Src values (https:// / relative paths) pass through
//      unchanged — no false positives for real-world image URLs.
//  (f) At least one delegating component (magazinesplitrow.MagazineSplitRow
//      via MediaSrc) inherits the Image.Src protection through the shared
//      renderImage chokepoint.
//
// These tests must never be deleted or weakened — they are the machine-
// enforced security contract for #824 and #940.

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/ctastrip"
	"github.com/inxpired/hexago-runtime/view/htmltmpl"
	"github.com/inxpired/hexago-runtime/view/magazinesplitrow"
)

// renderLinkFragment renders a single view.Link inside a Fragment and returns
// the HTML string. Fails the test on any render error.
func renderLinkFragment(t *testing.T, l view.Link) string {
	t.Helper()
	var buf bytes.Buffer
	err := htmltmpl.New().RenderFragment(context.Background(), &buf,
		view.Fragment{Children: []view.Node{l}},
	)
	if err != nil {
		t.Fatalf("RenderFragment: %v", err)
	}
	return buf.String()
}

// -----------------------------------------------------------------------------
// (a) Dangerous hrefs are neutralised — issue #824 regression guard
// -----------------------------------------------------------------------------

// TestLinkHrefJavascriptNeutralised guards against the most common XSS
// vector: href="javascript:alert(1)". The renderer must replace the scheme
// with "#" so clicking the link does nothing.
func TestLinkHrefJavascriptNeutralised(t *testing.T) {
	// Property: javascript: URIs in Link.Href are replaced with "#" in the
	// rendered output. This is the primary XSS vector guarded by #824.
	for _, href := range []string{
		"javascript:alert(1)",
		"javascript:void(0)",
		"JAVASCRIPT:alert(1)",     // upper-case bypass attempt
		"Javascript:alert(1)",     // mixed-case bypass attempt
		"javascript: alert(1)",    // scheme with trailing space (rare but valid per RFC)
		"javascript://x;alert(1)", // double-slash variant
	} {
		t.Run(href, func(t *testing.T) {
			got := renderLinkFragment(t, view.Link{Href: href, Label: "click"})
			if strings.Contains(got, "javascript") {
				t.Errorf("javascript: scheme leaked into output\n href: %q\n got:  %s", href, got)
			}
			if !strings.Contains(got, `href="#"`) {
				t.Errorf("expected href=\"#\" fallback\n href: %q\n got:  %s", href, got)
			}
		})
	}
}

// TestLinkHrefDataNeutralised guards against data: URI payloads. Some browsers
// execute data:text/html or data:text/javascript payloads when followed as a
// link href.
func TestLinkHrefDataNeutralised(t *testing.T) {
	// Property: data: URIs in Link.Href are replaced with "#".
	for _, href := range []string{
		"data:text/html,<script>alert(1)</script>",
		"data:text/javascript,alert(1)",
		"DATA:text/html,<h1>x</h1>", // upper-case bypass attempt
		"data:,raw",
	} {
		t.Run(href, func(t *testing.T) {
			got := renderLinkFragment(t, view.Link{Href: href, Label: "click"})
			// The scheme must not reach the rendered href attribute.
			if strings.Contains(got, "data:") {
				t.Errorf("data: scheme leaked into output\n href: %q\n got:  %s", href, got)
			}
			if !strings.Contains(got, `href="#"`) {
				t.Errorf("expected href=\"#\" fallback\n href: %q\n got:  %s", href, got)
			}
		})
	}
}

// TestLinkHrefVbscriptNeutralised guards against vbscript: URIs (legacy IE
// attack vector; still blocked for defence-in-depth).
func TestLinkHrefVbscriptNeutralised(t *testing.T) {
	// Property: vbscript: URIs in Link.Href are replaced with "#".
	for _, href := range []string{
		"vbscript:MsgBox(1)",
		"VBSCRIPT:MsgBox(1)",
	} {
		t.Run(href, func(t *testing.T) {
			got := renderLinkFragment(t, view.Link{Href: href, Label: "click"})
			if strings.Contains(got, "vbscript") {
				t.Errorf("vbscript: scheme leaked into output\n href: %q\n got:  %s", href, got)
			}
			if !strings.Contains(got, `href="#"`) {
				t.Errorf("expected href=\"#\" fallback\n href: %q\n got:  %s", href, got)
			}
		})
	}
}

// -----------------------------------------------------------------------------
// (b) Legitimate hrefs pass through unchanged — no false positives
// -----------------------------------------------------------------------------

// TestLinkHrefLegitimatePassthrough verifies that the security filter does NOT
// block real-world CTA href values. A false positive here would silently break
// navigation links across all components that delegate to view.Link.
func TestLinkHrefLegitimatePassthrough(t *testing.T) {
	// Property: known-safe href values are emitted verbatim (modulo HTML
	// escaping of attribute-injection chars — that's writeAttr's job).
	cases := []struct {
		name string
		href string
		want string // expected href="..." substring in output
	}{
		{
			name: "https absolute",
			href: "https://example.com/path?q=1",
			want: `href="https://example.com/path?q=1"`,
		},
		{
			name: "http absolute",
			href: "http://example.com/",
			want: `href="http://example.com/"`,
		},
		{
			name: "mailto",
			href: "mailto:hello@example.com",
			want: `href="mailto:hello@example.com"`,
		},
		{
			name: "tel",
			href: "tel:+1-800-555-0100",
			want: `href="tel:+1-800-555-0100"`,
		},
		{
			name: "absolute path",
			href: "/products/shoes",
			want: `href="/products/shoes"`,
		},
		{
			name: "anchor",
			href: "#features",
			want: `href="#features"`,
		},
		{
			name: "relative path dot",
			href: "./detail",
			want: `href="./detail"`,
		},
		{
			name: "relative path parent",
			href: "../up",
			want: `href="../up"`,
		},
		{
			name: "root anchor only",
			href: "#",
			want: `href="#"`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := renderLinkFragment(t, view.Link{Href: tc.href, Label: "go"})
			if !strings.Contains(got, tc.want) {
				t.Errorf("legitimate href was filtered or mangled\n href: %q\n want: %s\n got:  %s",
					tc.href, tc.want, got)
			}
		})
	}
}

// -----------------------------------------------------------------------------
// (c) Delegating component inherits protection via the shared path
// -----------------------------------------------------------------------------

// TestCTAStripInheritsHrefProtection demonstrates that the ctastrip component's
// CTAHref field — which delegates to view.Link.Href — is protected by the
// shared sanitisation chokepoint in the renderer. Components do NOT need their
// own per-field sanitisation; one fix at renderLink covers the whole tree.
func TestCTAStripInheritsHrefProtection(t *testing.T) {
	// Property: a ctastrip.Strip with a javascript: CTAHref emits href="#" in
	// the rendered output — the protection propagates from renderLink to all
	// consumers that build a view.Link with a caller-supplied Href.
	node := ctastrip.Strip(ctastrip.CTAStripOpts{
		Heading:  "Join now",
		CTALabel: "Sign up",
		CTAHref:  "javascript:alert('xss')",
	})
	var buf bytes.Buffer
	err := htmltmpl.New().RenderFragment(context.Background(), &buf,
		view.Fragment{Children: []view.Node{node}},
	)
	if err != nil {
		t.Fatalf("RenderFragment: %v", err)
	}
	got := buf.String()
	if strings.Contains(got, "javascript") {
		t.Errorf("javascript: scheme leaked through ctastrip\n got: %s", got)
	}
	if !strings.Contains(got, `href="#"`) {
		t.Errorf("expected href=\"#\" fallback in ctastrip output\n got: %s", got)
	}
}

// =============================================================================
// (d) Dangerous Image.Src values are neutralised — issue #940 regression guard
// =============================================================================

// renderImageFragment renders a single view.Image inside a Fragment and returns
// the HTML string. Fails the test on any render error.
func renderImageFragment(t *testing.T, img view.Image) string {
	t.Helper()
	var buf bytes.Buffer
	err := htmltmpl.New().RenderFragment(context.Background(), &buf,
		view.Fragment{Children: []view.Node{img}},
	)
	if err != nil {
		t.Fatalf("RenderFragment: %v", err)
	}
	return buf.String()
}

// TestImageSrcJavascriptNeutralised guards against javascript: URIs in
// Image.Src — the renderer must replace the scheme with "#" so the browser
// does not execute attacker-supplied JavaScript when the image is fetched.
// This is issue #940: the Image.Src injection sink that was unprotected until
// renderImage was routed through safeHref.
func TestImageSrcJavascriptNeutralised(t *testing.T) {
	// Property: javascript: URIs in Image.Src are replaced with "#" in the
	// rendered src="..." attribute. This is the primary injection sink guarded
	// by #940.
	for _, src := range []string{
		"javascript:alert(1)",
		"javascript:void(0)",
		"JAVASCRIPT:alert(1)",     // upper-case bypass attempt
		"Javascript:alert(1)",     // mixed-case bypass attempt
		"javascript://x;alert(1)", // double-slash variant
	} {
		t.Run(src, func(t *testing.T) {
			got := renderImageFragment(t, view.Image{Src: src, Alt: "x"})
			if strings.Contains(got, "javascript") {
				t.Errorf("javascript: scheme leaked into img src\n src: %q\n got: %s", src, got)
			}
			if !strings.Contains(got, `src="#"`) {
				t.Errorf("expected src=\"#\" fallback\n src: %q\n got: %s", src, got)
			}
		})
	}
}

// TestImageSrcDataNeutralised guards against data: URI payloads in Image.Src.
// Browsers that honour data: URIs as image sources can also execute
// data:text/html payloads through the same vector (e.g. within <object>
// fallback paths); the policy mirrors #824's decision to block all data:
// rather than only data:image subtypes — simpler, consistent, defence-in-depth.
func TestImageSrcDataNeutralised(t *testing.T) {
	// Property: data: URIs in Image.Src are replaced with "#".
	for _, src := range []string{
		"data:text/html,<script>alert(1)</script>",
		"data:text/javascript,alert(1)",
		"DATA:text/html,<h1>x</h1>", // upper-case bypass attempt
		"data:image/png;base64,abc", // image subtype also blocked (consistent policy)
		"data:,raw",
	} {
		t.Run(src, func(t *testing.T) {
			got := renderImageFragment(t, view.Image{Src: src, Alt: "x"})
			if strings.Contains(got, "data:") {
				t.Errorf("data: scheme leaked into img src\n src: %q\n got: %s", src, got)
			}
			if !strings.Contains(got, `src="#"`) {
				t.Errorf("expected src=\"#\" fallback\n src: %q\n got: %s", src, got)
			}
		})
	}
}

// TestImageSrcVbscriptNeutralised guards against vbscript: URIs in Image.Src
// (legacy IE attack vector; still blocked for defence-in-depth).
func TestImageSrcVbscriptNeutralised(t *testing.T) {
	// Property: vbscript: URIs in Image.Src are replaced with "#".
	for _, src := range []string{
		"vbscript:MsgBox(1)",
		"VBSCRIPT:MsgBox(1)",
	} {
		t.Run(src, func(t *testing.T) {
			got := renderImageFragment(t, view.Image{Src: src, Alt: "x"})
			if strings.Contains(got, "vbscript") {
				t.Errorf("vbscript: scheme leaked into img src\n src: %q\n got: %s", src, got)
			}
			if !strings.Contains(got, `src="#"`) {
				t.Errorf("expected src=\"#\" fallback\n src: %q\n got: %s", src, got)
			}
		})
	}
}

// =============================================================================
// (e) Legitimate Image.Src values pass through unchanged — no false positives
// =============================================================================

// TestImageSrcLegitimatePassthrough verifies that the security filter does NOT
// block real-world image src values. A false positive here would silently break
// image rendering across all components that delegate to view.Image.
func TestImageSrcLegitimatePassthrough(t *testing.T) {
	// Property: known-safe src values are emitted verbatim (modulo HTML
	// escaping of attribute-injection chars — that's writeAttr's job).
	cases := []struct {
		name string
		src  string
		want string // expected src="..." substring in output
	}{
		{
			name: "https absolute",
			src:  "https://cdn.example.com/photo.webp",
			want: `src="https://cdn.example.com/photo.webp"`,
		},
		{
			name: "http absolute",
			src:  "http://example.com/img.jpg",
			want: `src="http://example.com/img.jpg"`,
		},
		{
			name: "absolute path",
			src:  "/img/alice.webp",
			want: `src="/img/alice.webp"`,
		},
		{
			name: "relative path dot",
			src:  "./photo.png",
			want: `src="./photo.png"`,
		},
		{
			name: "relative path parent",
			src:  "../assets/img.png",
			want: `src="../assets/img.png"`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := renderImageFragment(t, view.Image{Src: tc.src, Alt: "photo"})
			if !strings.Contains(got, tc.want) {
				t.Errorf("legitimate src was filtered or mangled\n src: %q\n want: %s\n got:  %s",
					tc.src, tc.want, got)
			}
		})
	}
}

// =============================================================================
// (f) Delegating component inherits Image.Src protection via renderImage
// =============================================================================

// =============================================================================
// (g) Image.Srcset URL candidates are sanitised — sec3-C regression guard
// =============================================================================

// TestImageSrcsetNeutralisesDangerousSchemes asserts that a javascript:/data:/
// vbscript: URL injected into any Image.Srcset candidate is neutralised before
// reaching the browser. A srcset attribute is a comma-separated list of
// "<url> <descriptor>" tokens; the URL of each candidate must be validated.
func TestImageSrcsetNeutralisesDangerousSchemes(t *testing.T) {
	payloads := []struct {
		name   string
		srcset string
	}{
		{"single javascript", "javascript:alert(1) 1x"},
		{"single data", "data:text/html,<script>alert(1)</script> 1x"},
		{"single vbscript", "vbscript:msgbox(1) 1x"},
		{"mixed case javascript", "JaVaScRiPt:alert(1) 1x"},
		{"second candidate dangerous", "/good.png 1x, javascript:alert(1) 2x"},
		{"first candidate dangerous", "javascript:alert(1) 1x, /good.png 2x"},
	}
	for _, tc := range payloads {
		t.Run(tc.name, func(t *testing.T) {
			got := renderImageFragment(t, view.Image{Src: "/safe.png", Srcset: tc.srcset, Alt: "x"})
			lower := strings.ToLower(got)
			for _, scheme := range []string{"javascript:", "vbscript:"} {
				if strings.Contains(lower, scheme) {
					t.Errorf("Image.Srcset: %q scheme survived in srcset %q\n got: %s",
						scheme, tc.srcset, got)
				}
			}
			if strings.Contains(lower, "data:") {
				t.Errorf("Image.Srcset: data: scheme survived in srcset %q\n got: %s",
					tc.srcset, got)
			}
		})
	}
}

// TestImageSrcsetLegitimatePassThrough guards against over-blocking: a real
// responsive srcset with https:// and relative URLs must survive unchanged.
func TestImageSrcsetLegitimatePassThrough(t *testing.T) {
	srcset := "https://cdn.example.com/hero.webp 1x, /img/hero@2x.webp 2x"
	got := renderImageFragment(t, view.Image{Src: "/hero.webp", Srcset: srcset, Alt: "hero"})
	if !strings.Contains(got, "https://cdn.example.com/hero.webp") {
		t.Errorf("Image.Srcset: https URL was blocked\n got: %s", got)
	}
	if !strings.Contains(got, "/img/hero@2x.webp") {
		t.Errorf("Image.Srcset: relative URL was blocked\n got: %s", got)
	}
}

// =============================================================================
// (h) Form.Action is sanitised — sec3-C regression guard
// =============================================================================

// renderFormFragment renders a single view.Form inside a Fragment and returns
// the HTML string.
func renderFormFragment(t *testing.T, f view.Form) string {
	t.Helper()
	var buf bytes.Buffer
	err := htmltmpl.New().RenderFragment(context.Background(), &buf,
		view.Fragment{Children: []view.Node{f}},
	)
	if err != nil {
		t.Fatalf("RenderFragment: %v", err)
	}
	return buf.String()
}

// TestFormActionJavascriptNeutralised guards against javascript: URIs in
// Form.Action — a javascript: form action executes when the user submits
// the form. The renderer must replace the scheme with "#".
func TestFormActionJavascriptNeutralised(t *testing.T) {
	for _, action := range []string{
		"javascript:alert(1)",
		"javascript:void(0)",
		"JAVASCRIPT:alert(1)",
		"Javascript:alert(1)",
	} {
		t.Run(action, func(t *testing.T) {
			got := renderFormFragment(t, view.Form{
				Action: action,
				Fields: []view.Node{view.Text{Value: "x"}},
			})
			if strings.Contains(strings.ToLower(got), "javascript") {
				t.Errorf("Form.Action: javascript: scheme leaked\n action: %q\n got: %s", action, got)
			}
		})
	}
}

// TestFormActionDataNeutralised guards against data: URIs in Form.Action.
func TestFormActionDataNeutralised(t *testing.T) {
	got := renderFormFragment(t, view.Form{
		Action: "data:text/html,<form>",
		Fields: []view.Node{view.Text{Value: "x"}},
	})
	if strings.Contains(strings.ToLower(got), "data:") {
		t.Errorf("Form.Action: data: scheme leaked\n got: %s", got)
	}
}

// TestFormActionLegitimatePassThrough guards against over-blocking form actions.
func TestFormActionLegitimatePassThrough(t *testing.T) {
	for _, action := range []string{"/submit", "https://example.com/form", "/api/contact"} {
		t.Run(action, func(t *testing.T) {
			got := renderFormFragment(t, view.Form{
				Action: action,
				Fields: []view.Node{view.Text{Value: "x"}},
			})
			if !strings.Contains(got, `action="`+action+`"`) {
				t.Errorf("Form.Action: legitimate action %q was blocked\n got: %s", action, got)
			}
		})
	}
}

// =============================================================================
// (f) Delegating component inherits Image.Src protection via renderImage
// =============================================================================

// TestMagazineSplitRowInheritsImageSrcProtection demonstrates that the
// magazinesplitrow component's MediaSrc field — which delegates to
// view.Image.Src — is protected by the shared safeHref chokepoint wired into
// renderImage in #940. Components do NOT need their own per-field sanitisation.
func TestMagazineSplitRowInheritsImageSrcProtection(t *testing.T) {
	// Property: a magazinesplitrow.MagazineSplitRow with a javascript: MediaSrc
	// emits src="#" in the rendered output — the protection propagates from
	// renderImage to all consumers that build a view.Image with a caller-supplied
	// Src.
	node := magazinesplitrow.MagazineSplitRow(magazinesplitrow.MagazineSplitRowOpts{
		MediaSrc: "javascript:alert('xss')",
		MediaAlt: "photo",
		Heading:  "Alice",
	})
	var buf bytes.Buffer
	err := htmltmpl.New().RenderFragment(context.Background(), &buf,
		view.Fragment{Children: []view.Node{node}},
	)
	if err != nil {
		t.Fatalf("RenderFragment: %v", err)
	}
	got := buf.String()
	if strings.Contains(got, "javascript") {
		t.Errorf("javascript: scheme leaked through magazinesplitrow MediaSrc\n got: %s", got)
	}
	if !strings.Contains(got, `src="#"`) {
		t.Errorf("expected src=\"#\" fallback in magazinesplitrow output\n got: %s", got)
	}
}
