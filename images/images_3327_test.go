package images_test

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/inxpired/hexago-runtime/images"
)

// TestHandler_AppliesEXIFOrientation_3327 is the end-to-end regression test
// for issue #3327: a source JPEG whose pixels are stored landscape but whose
// EXIF orientation tag says "display as portrait" (orientation=6, a 90°
// clockwise turn — the common phone-camera case) must be resized and served
// UPRIGHT. Before the fix, transform() called image.Decode (which does not
// apply the EXIF tag) and resized the raw landscape pixels, producing a
// sideways, permanently-cached result.
//
// Design property pinned: the served output's aspect orientation follows the
// EXIF-directed display orientation, not the raw sensor pixel order. The
// stored source is 200×100 (landscape 2:1). Orientation 6 means it displays
// as 100×200 (portrait 1:2). Requested at width=100, a correct pipeline emits
// 100×200 (portrait). The buggy pipeline would emit 100×50 (landscape).
func TestHandler_AppliesEXIFOrientation_3327(t *testing.T) {
	dir := t.TempDir()
	// Stored landscape 200×100 JPEG carrying EXIF orientation=6.
	raw := jpegWithEXIFOrientation(t, 200, 100, 6)
	src := filepath.Join(dir, "portrait.jpg")
	if err := os.WriteFile(src, raw, 0o644); err != nil {
		t.Fatalf("write source: %v", err)
	}
	cacheDir := filepath.Join(dir, "cache")
	p := images.Pipeline{
		Source:    src,
		Widths:    []int{100},
		Formats:   []images.Format{images.JPEG(80)},
		CacheDir:  cacheDir,
		URLPrefix: "/images/",
	}
	h := images.Handler(p)

	req := httptest.NewRequest(http.MethodGet, "/images/portrait.jpg.100.jpeg", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d want 200; body: %s", rec.Code, rec.Body.String())
	}

	img, _, err := image.Decode(bytes.NewReader(rec.Body.Bytes()))
	if err != nil {
		t.Fatalf("decode served jpeg: %v", err)
	}
	b := img.Bounds()
	if b.Dx() != 100 || b.Dy() != 200 {
		t.Errorf("served bounds = %dx%d, want 100x200 (EXIF orientation=6 must display portrait; got landscape means the tag was ignored)", b.Dx(), b.Dy())
	}
	if b.Dy() <= b.Dx() {
		t.Errorf("served image is not portrait (Dy=%d <= Dx=%d): EXIF orientation was not applied", b.Dy(), b.Dx())
	}

	// The cached bytes must also be upright — a sideways image must never be
	// permanently cached.
	files, err := os.ReadDir(cacheDir)
	if err != nil {
		t.Fatalf("readdir cache: %v", err)
	}
	if len(files) == 0 {
		t.Fatal("no cached file after transform")
	}
	cached, err := os.ReadFile(filepath.Join(cacheDir, files[0].Name()))
	if err != nil {
		t.Fatalf("read cache: %v", err)
	}
	cimg, _, err := image.Decode(bytes.NewReader(cached))
	if err != nil {
		t.Fatalf("decode cached jpeg: %v", err)
	}
	if cb := cimg.Bounds(); cb.Dx() != 100 || cb.Dy() != 200 {
		t.Errorf("cached bounds = %dx%d, want 100x200 (sideways image was cached)", cb.Dx(), cb.Dy())
	}
}

// TestHandler_NoEXIFUnchanged_3327 guards the fallback: a JPEG with no EXIF
// orientation must resize exactly as decoded (landscape stays landscape),
// proving orientation handling does not disturb tag-less sources.
func TestHandler_NoEXIFUnchanged_3327(t *testing.T) {
	dir := t.TempDir()
	var buf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 200, 100))
	for y := range 100 {
		for x := range 200 {
			img.Set(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: 120, A: 255})
		}
	}
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatalf("encode: %v", err)
	}
	src := filepath.Join(dir, "plain.jpg")
	if err := os.WriteFile(src, buf.Bytes(), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	p := images.Pipeline{
		Source:    src,
		Widths:    []int{100},
		Formats:   []images.Format{images.JPEG(80)},
		CacheDir:  filepath.Join(dir, "cache"),
		URLPrefix: "/images/",
	}
	h := images.Handler(p)
	req := httptest.NewRequest(http.MethodGet, "/images/plain.jpg.100.jpeg", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d want 200; body: %s", rec.Code, rec.Body.String())
	}
	out, _, err := image.Decode(bytes.NewReader(rec.Body.Bytes()))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	// 200×100 landscape at width 100 -> 100×50 landscape, unchanged by the fix.
	if b := out.Bounds(); b.Dx() != 100 || b.Dy() != 50 {
		t.Errorf("no-EXIF served bounds = %dx%d, want 100x50 (tag-less source must resize as decoded)", b.Dx(), b.Dy())
	}
}

// jpegWithEXIFOrientation encodes a w×h solid JPEG and splices in an APP1
// EXIF segment (little-endian TIFF) carrying the given orientation tag.
func jpegWithEXIFOrientation(t *testing.T, w, h int, orientation uint16) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{R: 40, G: 160, B: 220, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	base := buf.Bytes()

	tiff := []byte{
		'I', 'I',
		0x2A, 0x00,
		0x08, 0x00, 0x00, 0x00,
		0x01, 0x00,
		0x12, 0x01,
		0x03, 0x00,
		0x01, 0x00, 0x00, 0x00,
		byte(orientation), 0x00, 0x00, 0x00,
		0x00, 0x00, 0x00, 0x00,
	}
	payload := append([]byte("Exif\x00\x00"), tiff...)
	segLen := len(payload) + 2
	app1 := append([]byte{0xFF, 0xE1, byte(segLen >> 8), byte(segLen)}, payload...)

	out := make([]byte, 0, len(base)+len(app1))
	out = append(out, base[:2]...)
	out = append(out, app1...)
	out = append(out, base[2:]...)
	return out
}
