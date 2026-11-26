package images_test

import (
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/images"
)

// ─────────────────────── #2250 — Picture fallback img width/height ───────────

// TestPicture_FallbackImgHasWidthAttribute is a regression guard for issue
// #2250: the fallback <img> in a <picture> element did not emit a width=
// attribute, causing Cumulative Layout Shift (CLS) because the browser cannot
// reserve the correct layout space before the image loads.
//
// Design property: the fallback <img> must carry width="<largest>" so the
// browser can compute the intrinsic aspect ratio and reserve space. The
// "largest" width is slices.Max(p.Widths) — the same value used for the
// src filename.
func TestPicture_FallbackImgHasWidthAttribute(t *testing.T) {
	p := images.Pipeline{
		Source:    "/img/hero.png",
		Widths:    []int{400, 800, 1200},
		Formats:   []images.Format{images.JPEG(80)},
		URLPrefix: "/images/",
	}
	got := renderFragment(t, images.Picture(p, "alt text", "(max-width: 600px) 100vw"))

	// The fallback <img> must include width="1200" (the largest configured width).
	if !strings.Contains(got, `width="1200"`) {
		t.Errorf("#2250: fallback <img> missing width attribute (want width=\"1200\"); got:\n%s", got)
	}
}

// TestPicture_FallbackImgWidthMatchesLargest guards that width= reflects
// slices.Max(p.Widths), not the last element, so descending Widths slices
// still produce the correct layout-hint.
func TestPicture_FallbackImgWidthMatchesLargest(t *testing.T) {
	// Descending order — last element (400) is NOT the largest (1200).
	p := images.Pipeline{
		Source:    "/img/photo.png",
		Widths:    []int{1200, 800, 400},
		Formats:   []images.Format{images.JPEG(80)},
		URLPrefix: "/images/",
	}
	got := renderFragment(t, images.Picture(p, "alt", ""))

	// Must use the actual largest width (1200), not the last element (400).
	if !strings.Contains(got, `width="1200"`) {
		t.Errorf("#2250 (descending): fallback <img> must have width=1200; got:\n%s", got)
	}
	if strings.Contains(got, `width="400"`) {
		t.Errorf("#2250 (descending): fallback <img> must NOT have width=400; got:\n%s", got)
	}
}

// TestPicture_FallbackImgWidthSingleWidth guards the single-width case:
// a Pipeline with one configured width must emit that width on the fallback img.
func TestPicture_FallbackImgWidthSingleWidth(t *testing.T) {
	p := images.Pipeline{
		Source:    "/img/thumb.png",
		Widths:    []int{300},
		Formats:   []images.Format{images.JPEG(80)},
		URLPrefix: "/images/",
	}
	got := renderFragment(t, images.Picture(p, "thumb", ""))
	if !strings.Contains(got, `width="300"`) {
		t.Errorf("#2250 (single width): fallback <img> must have width=300; got:\n%s", got)
	}
}

// TestPicture_FallbackImgWidthDoesNotBreakExistingAttrs guards that adding
// width= does not disturb the existing attributes (src, alt, loading, decoding).
func TestPicture_FallbackImgWidthDoesNotBreakExistingAttrs(t *testing.T) {
	p := images.Pipeline{
		Source:    "/img/card.png",
		Widths:    []int{400, 800},
		Formats:   []images.Format{images.JPEG(80)},
		URLPrefix: "/img/",
	}
	got := renderFragment(t, images.Picture(p, "card image", "100vw"))

	for _, want := range []string{
		`alt="card image"`,
		`loading="lazy"`,
		`decoding="async"`,
		`width="800"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("#2250: expected %q in Picture output; got:\n%s", want, got)
		}
	}
}
