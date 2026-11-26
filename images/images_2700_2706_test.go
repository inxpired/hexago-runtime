package images_test

import (
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/images"
)

// ─────────────────────── #2700 — sizes="" omitted when empty ─────────────────

// TestPicture_SizesOmittedWhenEmpty is the primary regression guard for issue
// #2700: Picture used to emit sizes="" unconditionally even when the caller
// passed an empty string. An explicit empty sizes="" attribute defaults
// to 100vw (same as omitting it), but the spurious attribute is misleading
// to tooling and lint checkers.
//
// Design property: when Sizes is empty, the sizes= attribute must not appear
// in the rendered HTML at all.
func TestPicture_SizesOmittedWhenEmpty(t *testing.T) {
	p := images.Pipeline{
		Source:    "/img/hero.png",
		Widths:    []int{400, 800},
		Formats:   []images.Format{images.JPEG(80)},
		URLPrefix: "/images/",
	}
	// Pass empty sizes — should be omitted from output.
	got := renderFragment(t, images.Picture(p, "hero image", ""))

	if strings.Contains(got, `sizes=`) {
		t.Errorf("#2700: sizes= attribute must be omitted when Sizes is empty; got:\n%s", got)
	}
}

// TestPicture_SizesEmittedWhenNonEmpty guards that a non-empty sizes= value
// is still emitted correctly after the #2700 fix (don't over-strip).
func TestPicture_SizesEmittedWhenNonEmpty(t *testing.T) {
	p := images.Pipeline{
		Source:    "/img/hero.png",
		Widths:    []int{400, 800},
		Formats:   []images.Format{images.JPEG(80)},
		URLPrefix: "/images/",
	}
	got := renderFragment(t, images.Picture(p, "hero", "(max-width: 600px) 100vw, 50vw"))

	want := `sizes="(max-width: 600px) 100vw, 50vw"`
	if !strings.Contains(got, want) {
		t.Errorf("#2700: non-empty sizes= must be emitted; want %q in:\n%s", want, got)
	}
}

// ─────────────────────── #2706 — Picture fallback <img> width + height ───────

// TestPicture_FallbackImgHasBothWidthAndHeightWhenSourceDimsSet is the primary
// regression guard for issue #2706: the fallback <img> previously emitted
// width= but not height=. Without height=, the browser cannot derive the
// intrinsic aspect ratio and reserves no vertical space before the image
// loads, so layout still shifts — defeating the CLS fix from #2250.
//
// Design property: when Pipeline.SourceWidth and Pipeline.SourceHeight are
// both set (> 0), the fallback <img> must carry BOTH width= and height= so
// the browser can compute aspect-ratio and prevent CLS.
func TestPicture_FallbackImgHasBothWidthAndHeightWhenSourceDimsSet(t *testing.T) {
	p := images.Pipeline{
		Source:       "/img/hero.png",
		Widths:       []int{400, 800, 1200},
		Formats:      []images.Format{images.JPEG(80)},
		URLPrefix:    "/images/",
		SourceWidth:  1600,
		SourceHeight: 900,
	}
	got := renderFragment(t, images.Picture(p, "hero", ""))

	// Width must be the largest configured width.
	if !strings.Contains(got, `width="1200"`) {
		t.Errorf("#2706: fallback <img> must carry width=1200 (largest width); got:\n%s", got)
	}
	// Height must be computed proportionally:
	// ceil(1200 * 900 / 1600) = ceil(675.0) = 675.
	if !strings.Contains(got, `height="675"`) {
		t.Errorf("#2706: fallback <img> must carry height=675 (ceil(1200*900/1600)); got:\n%s", got)
	}
}

// TestPicture_FallbackImgHeightUseCeilingDivision guards that height computation
// uses ceiling division so extreme aspect ratios (e.g. a tall banner) never
// produce height=0 (issue #2706, same formula as transform() at images.go:525).
func TestPicture_FallbackImgHeightUseCeilingDivision(t *testing.T) {
	// Source is 1000 wide, 1 tall (extreme aspect ratio).
	// Target width = 400 → ceil(400 * 1 / 1000) = ceil(0.4) = 1 (not 0).
	p := images.Pipeline{
		Source:       "/img/banner.png",
		Widths:       []int{400},
		Formats:      []images.Format{images.JPEG(80)},
		URLPrefix:    "/images/",
		SourceWidth:  1000,
		SourceHeight: 1,
	}
	got := renderFragment(t, images.Picture(p, "banner", ""))

	if !strings.Contains(got, `height="1"`) {
		t.Errorf("#2706 (ceiling division): height must be 1 for extreme aspect ratio; got:\n%s", got)
	}
}

// TestPicture_FallbackImgNoHeightWhenSourceDimsNotSet guards backward
// compatibility: when SourceWidth or SourceHeight is zero (the default),
// height= must NOT be emitted. Callers who don't set source dimensions
// get the existing behavior (width= only). This prevents a regression on
// the existing #2250 tests which check for width= without height=.
func TestPicture_FallbackImgNoHeightWhenSourceDimsNotSet(t *testing.T) {
	// No SourceWidth / SourceHeight — backward compat mode.
	p := images.Pipeline{
		Source:    "/img/card.png",
		Widths:    []int{400, 800},
		Formats:   []images.Format{images.JPEG(80)},
		URLPrefix: "/images/",
		// SourceWidth: 0, SourceHeight: 0 (zero value — default)
	}
	got := renderFragment(t, images.Picture(p, "card", ""))

	// width= must still be emitted (existing #2250 behavior).
	if !strings.Contains(got, `width="800"`) {
		t.Errorf("#2706 backward compat: width= must still be present without source dims; got:\n%s", got)
	}
	// height= must NOT be emitted when source dims are unknown.
	if strings.Contains(got, `height=`) {
		t.Errorf("#2706 backward compat: height= must NOT be emitted when SourceWidth/SourceHeight are zero; got:\n%s", got)
	}
}

// TestPicture_FallbackImgHeightReflectsLargestWidth guards that height is
// computed for the largest width (slices.Max), not the last element —
// matching the same contract as the existing #2250 width test.
func TestPicture_FallbackImgHeightReflectsLargestWidth(t *testing.T) {
	// Descending order — last element (400) is NOT the largest (1200).
	p := images.Pipeline{
		Source:       "/img/photo.png",
		Widths:       []int{1200, 800, 400},
		Formats:      []images.Format{images.JPEG(80)},
		URLPrefix:    "/images/",
		SourceWidth:  2400,
		SourceHeight: 1600,
	}
	got := renderFragment(t, images.Picture(p, "photo", ""))

	// Height for width=1200 from 2400×1600 source:
	// ceil(1200 * 1600 / 2400) = ceil(800) = 800.
	if !strings.Contains(got, `height="800"`) {
		t.Errorf("#2706 (descending Widths): height must be 800 for largest width; got:\n%s", got)
	}
}
