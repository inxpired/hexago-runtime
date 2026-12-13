package imagefade_test

import (
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/imagefade"
)

// imagefade_test.go — sec3-C regression guard for the safeURL
// chokepoint in imgTag / pictureTag (the URL-sink class).
//
// Before the fix, imgTag and pictureTag wrote the src / srcset URL through
// htmlAttrEscape only — no scheme guard — so a caller-supplied
// javascript:/data:/vbscript: src would reach the browser's image-fetch
// pipeline. This file enumerates the dangerous cases and the legitimate
// pass-through cases for both code paths (img and picture).

var dangerousURLPayloads = []string{
	"javascript:alert(1)",
	"JaVaScRiPt:alert(1)",
	"data:text/html,<script>alert(1)</script>",
	"vbscript:msgbox(1)",
}

// TestImageFade_ImgSrcDangerousSchemeNeutralised asserts that a dangerous URL
// passed as the src argument to ImageFade does not appear in the rendered HTML
// output. Both the img path (Picture: false) and the picture path
// (Picture: true) must neutralise the scheme.
func TestImageFade_ImgSrcDangerousSchemeNeutralised(t *testing.T) {
	for _, payload := range dangerousURLPayloads {
		for _, usePicture := range []bool{false, true} {
			name := payload
			if usePicture {
				name += "/picture"
			} else {
				name += "/img"
			}
			t.Run(name, func(t *testing.T) {
				got := renderHTML(t, imagefade.ImageFade(payload, "alt", imagefade.ImageFadeOpts{
					Picture: usePicture,
				}))
				lower := strings.ToLower(got)
				for _, scheme := range []string{"javascript:", "vbscript:", "data:"} {
					if strings.Contains(lower, scheme) {
						t.Errorf("dangerous scheme %q survived for payload %q (usePicture=%v)\n HTML: %s",
							scheme, payload, usePicture, got)
					}
				}
			})
		}
	}
}

// TestImageFade_ImgSrcLegitimatePassThrough guards against over-blocking: a
// real /absolute or https:// URL must pass through the safeURL filter
// unchanged in both render paths.
func TestImageFade_ImgSrcLegitimatePassThrough(t *testing.T) {
	for _, src := range []string{"/img/hero.webp", "https://cdn.example.com/photo.jpg", "./hero.png"} {
		for _, usePicture := range []bool{false, true} {
			name := src
			if usePicture {
				name += "/picture"
			} else {
				name += "/img"
			}
			t.Run(name, func(t *testing.T) {
				got := renderHTML(t, imagefade.ImageFade(src, "alt", imagefade.ImageFadeOpts{
					Picture: usePicture,
				}))
				if !strings.Contains(got, src) {
					t.Errorf("legitimate src %q was blocked (usePicture=%v)\n HTML: %s",
						src, usePicture, got)
				}
			})
		}
	}
}

// renderHTML extracts the HTML string from a RawHTML node. ImageFade
// always returns view.RawHTML; the test helper fails loud if the
// contract changes.
func renderHTML(t *testing.T, n view.Node) string {
	t.Helper()
	rh, ok := n.(view.RawHTML)
	if !ok {
		t.Fatalf("ImageFade returned %T, want view.RawHTML", n)
	}
	return rh.HTML
}

// TestImageFade_DefaultOpts asserts that zero-value opts produce the
// canonical defaults: Side "right" (gradient to-left), StopAt "40%",
// no explicit width, no Anchor class.
func TestImageFade_DefaultOpts(t *testing.T) {
	got := renderHTML(t, imagefade.ImageFade("/img/hero.jpg", "Hero", imagefade.ImageFadeOpts{}))

	if !strings.Contains(got, `<div`) {
		t.Fatalf("no <div> wrapper: %s", got)
	}
	if !strings.Contains(got, "to left") {
		t.Errorf("default Side should produce 'to left' gradient direction; got: %s", got)
	}
	if !strings.Contains(got, "40%") {
		t.Errorf("default StopAt should be 40%%; got: %s", got)
	}
	if !strings.Contains(got, `-webkit-mask-image`) {
		t.Errorf("missing -webkit-mask-image vendor prefix; got: %s", got)
	}
	if !strings.Contains(got, `mask-image`) {
		t.Errorf("missing standard mask-image; got: %s", got)
	}
	if !strings.Contains(got, `<img`) {
		t.Errorf("missing <img> element; got: %s", got)
	}
	if strings.Contains(got, `width:`) {
		t.Errorf("width should not be emitted when Width is empty; got: %s", got)
	}
	// No Anchor → no class attribute on wrapper.
	if strings.Contains(got, ` class=`) {
		t.Errorf("no Anchor → no class attribute expected; got: %s", got)
	}
}

// TestImageFade_SideLeft checks that SideLeft produces a "to right"
// gradient (the image fades from the left edge toward the right).
func TestImageFade_SideLeft(t *testing.T) {
	got := renderHTML(t, imagefade.ImageFade("/img/a.jpg", "alt", imagefade.ImageFadeOpts{
		Side: imagefade.SideLeft,
	}))
	if !strings.Contains(got, "to right") {
		t.Errorf("SideLeft should produce 'to right' gradient direction; got: %s", got)
	}
}

// TestImageFade_SideRight checks that SideRight produces "to left".
func TestImageFade_SideRight(t *testing.T) {
	got := renderHTML(t, imagefade.ImageFade("/img/a.jpg", "alt", imagefade.ImageFadeOpts{
		Side: imagefade.SideRight,
	}))
	if !strings.Contains(got, "to left") {
		t.Errorf("SideRight should produce 'to left' gradient direction; got: %s", got)
	}
}

// TestImageFade_SideTop checks that SideTop produces "to bottom".
func TestImageFade_SideTop(t *testing.T) {
	got := renderHTML(t, imagefade.ImageFade("/img/a.jpg", "alt", imagefade.ImageFadeOpts{
		Side: imagefade.SideTop,
	}))
	if !strings.Contains(got, "to bottom") {
		t.Errorf("SideTop should produce 'to bottom' gradient direction; got: %s", got)
	}
}

// TestImageFade_SideBottom checks that SideBottom produces "to top".
func TestImageFade_SideBottom(t *testing.T) {
	got := renderHTML(t, imagefade.ImageFade("/img/a.jpg", "alt", imagefade.ImageFadeOpts{
		Side: imagefade.SideBottom,
	}))
	if !strings.Contains(got, "to top") {
		t.Errorf("SideBottom should produce 'to top' gradient direction; got: %s", got)
	}
}

// TestImageFade_CustomStopAt asserts that a non-default StopAt value
// propagates into the gradient.
func TestImageFade_CustomStopAt(t *testing.T) {
	got := renderHTML(t, imagefade.ImageFade("/img/a.jpg", "alt", imagefade.ImageFadeOpts{
		StopAt: "60%",
	}))
	if !strings.Contains(got, "60%") {
		t.Errorf("custom StopAt 60%% not found in output; got: %s", got)
	}
}

// TestImageFade_Width asserts that when Width is set the wrapper carries a
// scoped imagefade-w-* class (not an inline style="width:...") and that a
// paired <style> block sets the width for normal viewports.
// This is the regression test for the inline-style width bug — inline style="width:NN%" had
// higher specificity than @media rules and pinned the element width at mobile.
func TestImageFade_Width(t *testing.T) {
	got := renderHTML(t, imagefade.ImageFade("/img/a.jpg", "alt", imagefade.ImageFadeOpts{
		Width: "45%",
	}))
	// The scoped class must be present on the wrapper div.
	if !strings.Contains(got, "imagefade-w-45pct") {
		t.Errorf("scoped width class imagefade-w-45pct not found; got: %s", got)
	}
	// The <style> block must set the width for normal breakpoints.
	if !strings.Contains(got, "width:45%") && !strings.Contains(got, "width: 45%") {
		t.Errorf("width declaration not found in style block; got: %s", got)
	}
	// Width must NOT appear as an inline style on the wrapper (inline style
	// specificity beats @media rules and would break mobile layouts).
	// We detect inline style by checking for the pattern inside style="..."
	// on the <div> wrapper. The style attribute should contain mask-image but
	// NOT a width declaration.
	if strings.Contains(got, `style="width`) {
		t.Errorf("width must not be emitted as inline style; got: %s", got)
	}
}

// TestImageFade_WidthMobileReset is the regression test for the mobile width reset.
// It asserts that when Width is set, the emitted output includes a
// ≤767.98px media reset so the width returns to 100% on mobile viewports
// without requiring !important overrides from the consumer.
func TestImageFade_WidthMobileReset(t *testing.T) {
	got := renderHTML(t, imagefade.ImageFade("/img/a.jpg", "alt", imagefade.ImageFadeOpts{
		Width: "45%",
	}))
	if !strings.Contains(got, "767.98px") {
		t.Errorf("mobile breakpoint 767.98px not found in output; got: %s", got)
	}
	if !strings.Contains(got, "width:100%") && !strings.Contains(got, "width: 100%") {
		t.Errorf("mobile width reset to 100%% not found; got: %s", got)
	}
}

// TestImageFade_WidthAbsentWhenEmpty asserts that when Width is empty, no
// width-related class or style is emitted (back-compat with existing
// consumers who let the parent grid control the column width).
func TestImageFade_WidthAbsentWhenEmpty(t *testing.T) {
	got := renderHTML(t, imagefade.ImageFade("/img/a.jpg", "alt", imagefade.ImageFadeOpts{}))
	if strings.Contains(got, "imagefade-w-") {
		t.Errorf("no Width set — imagefade-w-* class must not appear; got: %s", got)
	}
	if strings.Contains(got, "width:") || strings.Contains(got, "width: ") {
		t.Errorf("no Width set — width declaration must not appear; got: %s", got)
	}
}

// TestImageFade_Anchor asserts the Anchor value lands as the class
// attribute on the wrapper div.
func TestImageFade_Anchor(t *testing.T) {
	got := renderHTML(t, imagefade.ImageFade("/img/a.jpg", "alt", imagefade.ImageFadeOpts{
		Anchor: "relative overflow-hidden",
	}))
	if !strings.Contains(got, `class="relative overflow-hidden"`) {
		t.Errorf("Anchor class not found; got: %s", got)
	}
}

// TestImageFade_PictureOff asserts that Picture:false emits a plain
// <img> with no <picture> wrapper.
func TestImageFade_PictureOff(t *testing.T) {
	got := renderHTML(t, imagefade.ImageFade("/img/a.jpg", "alt", imagefade.ImageFadeOpts{
		Picture: false,
	}))
	if strings.Contains(got, "<picture>") {
		t.Errorf("Picture:false must not emit <picture>; got: %s", got)
	}
	if !strings.Contains(got, "<img") {
		t.Errorf("expected <img>; got: %s", got)
	}
}

// TestImageFade_PictureOn asserts that Picture:true wraps the <img> in
// a <picture> element and adds a <source type="image/webp">.
func TestImageFade_PictureOn(t *testing.T) {
	got := renderHTML(t, imagefade.ImageFade("/img/hero.webp", "Hero", imagefade.ImageFadeOpts{
		Picture: true,
	}))
	if !strings.Contains(got, "<picture>") {
		t.Fatalf("Picture:true must emit <picture>; got: %s", got)
	}
	if !strings.Contains(got, `type="image/webp"`) {
		t.Errorf("missing <source type=image/webp>; got: %s", got)
	}
	if !strings.Contains(got, "<img") {
		t.Errorf("missing fallback <img> inside <picture>; got: %s", got)
	}
	if !strings.Contains(got, "</picture>") {
		t.Errorf("missing </picture> close tag; got: %s", got)
	}
}

// TestImageFade_AltRendered asserts that the alt text appears in the
// rendered <img> element.
func TestImageFade_AltRendered(t *testing.T) {
	got := renderHTML(t, imagefade.ImageFade("/img/a.jpg", "Portrait of Alice", imagefade.ImageFadeOpts{}))
	if !strings.Contains(got, `alt="Portrait of Alice"`) {
		t.Errorf("alt text missing; got: %s", got)
	}
}

// TestImageFade_AltEscaped asserts that alt text containing HTML
// special characters is properly escaped to prevent XSS.
func TestImageFade_AltEscaped(t *testing.T) {
	got := renderHTML(t, imagefade.ImageFade("/img/a.jpg", `<script>alert(1)</script>`, imagefade.ImageFadeOpts{}))
	if strings.Contains(got, `<script>alert(1)`) {
		t.Errorf("alt not escaped — XSS surface: %s", got)
	}
	if !strings.Contains(got, `&lt;script&gt;`) {
		t.Errorf("expected escaped alt; got: %s", got)
	}
}

// TestImageFade_SrcRendered asserts the src URL appears in the <img>.
func TestImageFade_SrcRendered(t *testing.T) {
	got := renderHTML(t, imagefade.ImageFade("/img/portrait.jpg", "alt", imagefade.ImageFadeOpts{}))
	if !strings.Contains(got, `src="/img/portrait.jpg"`) {
		t.Errorf("src missing; got: %s", got)
	}
}

// TestImageFade_LazyLoadingAttrs asserts the <img> carries
// loading="lazy" and decoding="async" for performance.
func TestImageFade_LazyLoadingAttrs(t *testing.T) {
	got := renderHTML(t, imagefade.ImageFade("/img/a.jpg", "alt", imagefade.ImageFadeOpts{}))
	if !strings.Contains(got, `loading="lazy"`) {
		t.Errorf("missing loading=lazy; got: %s", got)
	}
	if !strings.Contains(got, `decoding="async"`) {
		t.Errorf("missing decoding=async; got: %s", got)
	}
}

// TestImageFade_BothMaskDeclarations asserts that both the vendor-
// prefixed and the standard mask-image declarations are always emitted
// in the inline style, regardless of the Side value.
func TestImageFade_BothMaskDeclarations(t *testing.T) {
	for _, side := range []imagefade.Side{
		imagefade.SideLeft, imagefade.SideRight,
		imagefade.SideTop, imagefade.SideBottom,
	} {
		got := renderHTML(t, imagefade.ImageFade("/img/a.jpg", "alt", imagefade.ImageFadeOpts{Side: side}))
		if !strings.Contains(got, "-webkit-mask-image") {
			t.Errorf("Side %q missing -webkit-mask-image; got: %s", side, got)
		}
		if !strings.Contains(got, "mask-image:") {
			t.Errorf("Side %q missing standard mask-image; got: %s", side, got)
		}
	}
}

// TestImageFade_PictureWithSrc asserts that when Picture is true, the
// same src appears in both the <source srcset> and the <img> fallback.
func TestImageFade_PictureWithSrc(t *testing.T) {
	src := "/img/banner.webp"
	got := renderHTML(t, imagefade.ImageFade(src, "Banner", imagefade.ImageFadeOpts{Picture: true}))
	srcEscaped := src // no special chars to escape
	if count := strings.Count(got, srcEscaped); count < 2 {
		t.Errorf("expected src to appear at least twice (srcset + img src), got %d; output: %s", count, got)
	}
}

// TestImageFade_PictureSourceMIMEType is the regression test for the picture MIME type.
// pictureTag previously hardcoded type="image/webp" regardless of the actual
// source extension, so a JPEG or PNG src was mislabelled as WebP. The fix
// derives the type from the file extension.
func TestImageFade_PictureSourceMIMEType(t *testing.T) {
	cases := []struct {
		src      string
		wantMIME string // expected type= attribute value; empty means attribute absent
	}{
		{"/img/hero.webp", "image/webp"},
		{"/img/hero.jpg", "image/jpeg"},
		{"/img/hero.jpeg", "image/jpeg"},
		{"/img/hero.png", "image/png"},
		{"/img/hero.gif", "image/gif"},
		{"/img/hero.avif", "image/avif"},
		// Unknown extension: type attribute must be absent (no false MIME label).
		{"/img/hero.tiff", ""},
		{"/img/hero.bmp", ""},
	}
	for _, tc := range cases {
		t.Run(tc.src, func(t *testing.T) {
			got := renderHTML(t, imagefade.ImageFade(tc.src, "alt", imagefade.ImageFadeOpts{Picture: true}))
			if !strings.Contains(got, "<picture>") {
				t.Fatalf("Picture:true must emit <picture>; got: %s", got)
			}
			if tc.wantMIME != "" {
				wantAttr := `type="` + tc.wantMIME + `"`
				if !strings.Contains(got, wantAttr) {
					t.Errorf("src %q: expected source type=%q; got: %s", tc.src, tc.wantMIME, got)
				}
				// Regression guard: must NOT emit the wrong MIME type.
				if tc.wantMIME != "image/webp" && strings.Contains(got, `type="image/webp"`) {
					t.Errorf("src %q: source must not be mislabelled as image/webp; got: %s", tc.src, got)
				}
			} else {
				// No known MIME type → type attribute must be absent entirely.
				if strings.Contains(got, `type="`) {
					t.Errorf("src %q with unknown extension must not emit type= attribute; got: %s", tc.src, got)
				}
			}
		})
	}
}

// TestImageFade_WidthCSSInjectionRejected is the regression test for CSS injection via Width.
// widthStyleBlock used htmlAttrEscape (HTML-attribute context: escapes
// <>"&) but the width value is embedded in a CSS <style> block where
// "{" and "}" are the dangerous metacharacters. A Width like
// "45%}body{color:red" would inject CSS without being stopped by the
// HTML-attribute escaper. safeCSSWidth now validates that Width matches
// a numeric+unit pattern and rejects anything that does not.
func TestImageFade_WidthCSSInjectionRejected(t *testing.T) {
	injections := []string{
		"45%}body{color:red",
		"100px; background:url(evil)",
		"}*{display:none}",
		"1em; --x:1",
		"calc(100% - 20px)", // contains parentheses — not in safe set
		"100% 200px",        // two values — not valid single width
		"red",               // keyword — not numeric+unit
		"",                  // empty — no width emitted (already covered)
	}
	for _, bad := range injections {
		got := renderHTML(t, imagefade.ImageFade("/img/a.jpg", "alt", imagefade.ImageFadeOpts{
			Width: bad,
		}))
		// The injection payload must not appear verbatim in the output.
		if bad != "" && strings.Contains(got, bad) {
			t.Errorf("CSS injection not rejected for Width=%q; found in output: %s", bad, got)
		}
		// No <style> block should be emitted when width is invalid.
		if bad != "" && strings.Contains(got, "<style>") {
			t.Errorf("invalid Width=%q should suppress <style> block; got: %s", bad, got)
		}
		// No width class should appear on the wrapper when width is invalid.
		if bad != "" && strings.Contains(got, "imagefade-w-") {
			t.Errorf("invalid Width=%q should suppress imagefade-w-* class; got: %s", bad, got)
		}
	}
}

// TestImageFade_WidthValidUnits verifies that common CSS length units
// are accepted by safeCSSWidth and produce the expected style block.
func TestImageFade_WidthValidUnits(t *testing.T) {
	validWidths := []string{
		"45%", "300px", "50vw", "20em", "10rem", "30vh",
		"5vmin", "5vmax", "10ch", "1fr", "100svh", "80svw",
		"100dvh", "100dvw",
	}
	for _, w := range validWidths {
		got := renderHTML(t, imagefade.ImageFade("/img/a.jpg", "alt", imagefade.ImageFadeOpts{
			Width: w,
		}))
		if !strings.Contains(got, "<style>") {
			t.Errorf("valid Width=%q should produce <style> block; got: %s", w, got)
		}
		if !strings.Contains(got, "imagefade-w-") {
			t.Errorf("valid Width=%q should produce imagefade-w-* class; got: %s", w, got)
		}
	}
}

// TestImageFade_StopAtCSSInjectionRejected verifies that a StopAt value
// containing CSS metacharacters (parentheses, semicolons, braces) is
// rejected and replaced with the safe default "40%". This guards the
// inline style="..." context where htmlAttrEscape does NOT escape CSS
// metacharacters like ")" and ";".
func TestImageFade_StopAtCSSInjectionRejected(t *testing.T) {
	injections := []string{
		"40%);x:y",                  // paren + semicolon after valid prefix
		"60%; background:url(evil)", // semicolon — second CSS declaration
		");color:red",               // starts with paren
		"calc(100% - 20px)",         // calc() — parens not in safe set
		"red",                       // keyword — not numeric+unit
		"40% 60%",                   // two values — not a single length
		"100px; --x:1",              // semicolon
	}
	for _, bad := range injections {
		got := renderHTML(t, imagefade.ImageFade("/img/a.jpg", "alt", imagefade.ImageFadeOpts{
			StopAt: bad,
		}))
		// The raw injection payload must not appear in the output.
		if strings.Contains(got, bad) {
			t.Errorf("CSS injection not rejected for StopAt=%q; found verbatim in output: %s", bad, got)
		}
		// The gradient must still use the safe fallback "40%" (not a broken value).
		if !strings.Contains(got, "40%") {
			t.Errorf("StopAt=%q should fall back to safe default 40%%; got: %s", bad, got)
		}
	}
}

// TestImageFade_StopAtValidValues verifies that valid CSS length/percentage
// values accepted by safeCSSStop are rendered verbatim in the gradient.
func TestImageFade_StopAtValidValues(t *testing.T) {
	validStops := []string{"40%", "60%", "12px", "2em", "1.5rem"}
	for _, s := range validStops {
		got := renderHTML(t, imagefade.ImageFade("/img/a.jpg", "alt", imagefade.ImageFadeOpts{
			StopAt: s,
		}))
		if !strings.Contains(got, s) {
			t.Errorf("valid StopAt=%q not found in output: %s", s, got)
		}
	}
}

// TestSideConstants asserts the bounded Side constants have the expected
// string values so call sites that compare Side values by string work
// correctly.
func TestSideConstants(t *testing.T) {
	cases := []struct {
		constant imagefade.Side
		want     string
	}{
		{imagefade.SideLeft, "left"},
		{imagefade.SideRight, "right"},
		{imagefade.SideTop, "top"},
		{imagefade.SideBottom, "bottom"},
	}
	for _, tc := range cases {
		if string(tc.constant) != tc.want {
			t.Errorf("Side constant %q = %q, want %q", tc.constant, string(tc.constant), tc.want)
		}
	}
}
