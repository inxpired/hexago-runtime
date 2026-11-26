package images_test

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/inxpired/hexago-runtime/images"
)

// TestHandler_RejectsExtremeAspectRatioOutputAllocation is the regression
// test for issue #4203. transform()'s decompression-bomb guard bounds only
// the DECODED SOURCE image's dimensions/pixel count (maxImageDimension,
// maxImagePixels). A 1-pixel-wide x 20000-pixel-tall source comfortably
// clears both source-side checks (20000 total pixels, each side <=
// maxImageDimension) — but resizing to any ordinary target width scales the
// output height by the source's extreme (20000:1) aspect ratio with no cap
// of its own, forcing an unbounded image.NewRGBA allocation (tens of GB at a
// realistic target width). Handler must reject the request (500, mirroring
// the existing source-side guard's error path) instead of attempting the
// allocation.
func TestHandler_RejectsExtremeAspectRatioOutputAllocation(t *testing.T) {
	dir := t.TempDir()
	// 1x20000 source: 20000 total pixels and each side within
	// maxImageDimension, so it passes the source-side guard outright.
	src := makeSourcePNG(t, dir, 1, 20000)
	p := images.Pipeline{
		Source:    src,
		Widths:    []int{1920}, // an entirely ordinary target width
		Formats:   []images.Format{images.JPEG(80)},
		CacheDir:  filepath.Join(dir, "cache"),
		URLPrefix: "/images/",
	}
	h := images.Handler(p)

	req := httptest.NewRequest(http.MethodGet, "/images/src.png.1920.jpeg", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500 — the extreme-aspect-ratio output allocation must be rejected, not attempted; body: %s",
			rec.Code, rec.Body.String())
	}
}

// TestHandler_ModestAspectRatioOutputStillServed is a control alongside
// TestHandler_RejectsExtremeAspectRatioOutputAllocation: an ordinary source
// resized to an ordinary width must still succeed after the #4203 fix — the
// new output-side guard must not reject legitimate resizes.
func TestHandler_ModestAspectRatioOutputStillServed(t *testing.T) {
	dir := t.TempDir()
	src := makeSourcePNG(t, dir, 800, 600)
	p := images.Pipeline{
		Source:    src,
		Widths:    []int{400},
		Formats:   []images.Format{images.JPEG(80)},
		CacheDir:  filepath.Join(dir, "cache"),
		URLPrefix: "/images/",
	}
	h := images.Handler(p)

	req := httptest.NewRequest(http.MethodGet, "/images/src.png.400.jpeg", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 for an ordinary resize; body: %s", rec.Code, rec.Body.String())
	}
}
