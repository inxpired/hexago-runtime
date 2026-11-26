package images_test

// Regression tests for issue #3926: Pipeline.SourceWidth/SourceHeight are
// documented as "the pixel dimensions of the original source image", but
// transform() reorients pixels per EXIF orientation AFTER computing raw
// (pre-orientation) dimensions and BEFORE resizing. For orientation values
// 5-8 (a 90° turn), the served bytes carry the SWAPPED, post-orientation
// aspect ratio — a raw image.DecodeConfig result passed straight through
// disagrees with what is actually served, reintroducing the Cumulative
// Layout Shift (CLS) bug SourceWidth/SourceHeight exist to prevent.
// images.SourceDimensions is the fix: it applies the identical swap so a
// caller populating Pipeline.SourceWidth/SourceHeight from a raw
// image.DecodeConfig call gets dimensions that agree with the served
// aspect ratio.

import (
	"bytes"
	"image"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/images"
)

// TestSourceDimensions_SwapsForNinetyDegreeOrientations pins the core
// contract: for EXIF orientation values 5-8 (a 90° turn), SourceDimensions
// swaps the raw width/height; for 1-4 (and for non-JPEG / EXIF-less
// sources, which report orientation 1), it returns them unchanged.
func TestSourceDimensions_SwapsForNinetyDegreeOrientations(t *testing.T) {
	// Deliberately a different size than the other fixtures in this file
	// (240x120, not 200x100) so this table-driven case doesn't collapse
	// jpegWithEXIFOrientation's width argument to a single always-200
	// literal across the package's test callers.
	const rawW, rawH = 240, 120 // pre-orientation, as image.DecodeConfig would report

	cases := []struct {
		orientation uint16
		wantW       int
		wantH       int
	}{
		{1, rawW, rawH}, // upright — no swap
		{2, rawW, rawH}, // mirror horizontal — no swap
		{3, rawW, rawH}, // rotate 180 — no swap
		{4, rawW, rawH}, // mirror vertical — no swap
		{5, rawH, rawW}, // transpose — swap
		{6, rawH, rawW}, // rotate 90 CW — swap
		{7, rawH, rawW}, // transverse — swap
		{8, rawH, rawW}, // rotate 90 CCW — swap
	}
	for _, tc := range cases {
		raw := jpegWithEXIFOrientation(t, rawW, rawH, tc.orientation)
		gotW, gotH := images.SourceDimensions(raw, rawW, rawH)
		if gotW != tc.wantW || gotH != tc.wantH {
			t.Errorf("orientation=%d: SourceDimensions(raw, %d, %d) = (%d, %d), want (%d, %d)",
				tc.orientation, rawW, rawH, gotW, gotH, tc.wantW, tc.wantH)
		}
	}
}

// TestSourceDimensions_NoEXIF_Unchanged guards the fallback: a JPEG with no
// EXIF block (orientation resolves to 1, upright) must return the raw
// dimensions unchanged, matching the "no EXIF" behaviour transform() itself
// falls back to.
func TestSourceDimensions_NoEXIF_Unchanged(t *testing.T) {
	// A tiny non-JPEG byte sequence — exifOrientation must treat this as
	// upright (no SOI marker), so SourceDimensions is a no-op.
	raw := []byte("not a jpeg")
	gotW, gotH := images.SourceDimensions(raw, 300, 150)
	if gotW != 300 || gotH != 150 {
		t.Errorf("non-JPEG source: SourceDimensions = (%d, %d), want (300, 150) unchanged", gotW, gotH)
	}
}

// TestSourceDimensions_MatchesActualDecodeConfig proves SourceDimensions
// composes correctly with a REAL image.DecodeConfig call — the exact
// call site pattern the godoc recommends (issue #3926): decode raw
// dimensions, then swap via SourceDimensions before populating
// Pipeline.SourceWidth/SourceHeight.
func TestSourceDimensions_MatchesActualDecodeConfig(t *testing.T) {
	raw := jpegWithEXIFOrientation(t, 200, 100, 6) // 90° CW — the common phone case
	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("DecodeConfig: %v", err)
	}
	if cfg.Width != 200 || cfg.Height != 100 {
		t.Fatalf("test fixture sanity: DecodeConfig = %dx%d, want 200x100 (pre-orientation)", cfg.Width, cfg.Height)
	}
	gotW, gotH := images.SourceDimensions(raw, cfg.Width, cfg.Height)
	if gotW != 100 || gotH != 200 {
		t.Errorf("SourceDimensions(raw, %d, %d) = (%d, %d), want (100, 200) — post-orientation portrait", cfg.Width, cfg.Height, gotW, gotH)
	}
}

// TestPicture_HeightHintMatchesServedAspectRatio_3926 is the end-to-end
// regression proof: when Pipeline.SourceWidth/SourceHeight are populated
// via SourceDimensions (the documented, correct call pattern) for a source
// with a 90°-turn EXIF orientation, the height= attribute Picture emits on
// the fallback <img> must match the ACTUAL served image's aspect ratio —
// not the pre-orientation one a naive DecodeConfig-only caller would get.
func TestPicture_HeightHintMatchesServedAspectRatio_3926(t *testing.T) {
	dir := t.TempDir()
	// Stored landscape 200×100 JPEG carrying EXIF orientation=6 (displays
	// as 100×200 portrait) — the same fixture shape as issue #3327.
	raw := jpegWithEXIFOrientation(t, 200, 100, 6)
	src := filepath.Join(dir, "portrait.jpg")
	if err := os.WriteFile(src, raw, 0o644); err != nil {
		t.Fatalf("write source: %v", err)
	}

	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("DecodeConfig: %v", err)
	}
	sw, sh := images.SourceDimensions(raw, cfg.Width, cfg.Height)

	cacheDir := filepath.Join(dir, "cache")
	p := images.Pipeline{
		Source:       src,
		Widths:       []int{100},
		Formats:      []images.Format{images.JPEG(80)},
		CacheDir:     cacheDir,
		URLPrefix:    "/images/",
		SourceWidth:  sw,
		SourceHeight: sh,
	}

	// Confirm the served bytes really do carry the post-orientation
	// (portrait) aspect ratio, exactly as issue #3327 established.
	h := images.Handler(p)
	req := httptest.NewRequest(http.MethodGet, "/images/portrait.jpg.100.jpeg", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d want 200; body: %s", rec.Code, rec.Body.String())
	}
	served, _, err := image.Decode(bytes.NewReader(rec.Body.Bytes()))
	if err != nil {
		t.Fatalf("decode served jpeg: %v", err)
	}
	servedB := served.Bounds()
	if servedB.Dx() != 100 || servedB.Dy() != 200 {
		t.Fatalf("test fixture sanity: served bounds = %dx%d, want 100x200 portrait", servedB.Dx(), servedB.Dy())
	}

	// The fallback <img>'s height= must agree: with SourceDimensions
	// applying the same swap transform() does internally, height= must be
	// computed from the POST-orientation aspect ratio (100:200), yielding
	// height="200" at width="100" — matching the actually-served image.
	htmlStr := renderFragment(t, images.Picture(p, "x", ""))
	if !strings.Contains(htmlStr, `width="100"`) {
		t.Errorf("expected width=\"100\" in fallback <img>; got: %s", htmlStr)
	}
	if !strings.Contains(htmlStr, `height="200"`) {
		t.Errorf("#3926: expected height=\"200\" (post-orientation aspect) in fallback <img>, matching the actually-served 100x200 image; got: %s", htmlStr)
	}
}
