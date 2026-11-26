package images

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"testing"
)

// Regression tests for issue #3327: transform() must apply the JPEG EXIF
// orientation tag before resizing, so phone/camera portrait photos that
// store pixels in sensor (landscape) order come out upright rather than
// sideways. Go's image/jpeg decoder does not apply the tag itself.
//
// These are white-box unit tests for the two internal halves of the fix:
// the EXIF parser (exifOrientation / exifOrientationFromAPP1) and the pixel
// reorientation (applyOrientation). The end-to-end Handler path is covered
// by images_3327_test.go.

// buildEXIFJPEG encodes a w×h solid-red JPEG and splices in an APP1 EXIF
// segment carrying the given orientation tag, returning the full JPEG bytes.
// The APP1 uses little-endian ("II") TIFF byte order.
func buildEXIFJPEG(t *testing.T, w, h int, orientation uint16) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{R: 220, G: 30, B: 30, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	base := buf.Bytes()
	app1 := buildEXIFAPP1(orientation)
	// Splice APP1 immediately after the SOI marker (first two bytes 0xFFD8).
	out := make([]byte, 0, len(base)+len(app1))
	out = append(out, base[:2]...)
	out = append(out, app1...)
	out = append(out, base[2:]...)
	return out
}

// buildEXIFAPP1 builds a minimal APP1 EXIF segment (marker + length +
// "Exif\0\0" + TIFF/IFD0 with a single Orientation entry).
func buildEXIFAPP1(orientation uint16) []byte {
	tiff := []byte{
		'I', 'I', // little-endian byte order
		0x2A, 0x00, // TIFF magic 42
		0x08, 0x00, 0x00, 0x00, // offset to IFD0 = 8
		0x01, 0x00, // 1 directory entry
		0x12, 0x01, // tag 0x0112 (Orientation)
		0x03, 0x00, // type SHORT
		0x01, 0x00, 0x00, 0x00, // count 1
		byte(orientation), 0x00, 0x00, 0x00, // value (first 2 bytes) + padding
		0x00, 0x00, 0x00, 0x00, // next-IFD offset = 0
	}
	payload := append([]byte("Exif\x00\x00"), tiff...)
	segLen := len(payload) + 2 // +2 for the 2-byte length field itself
	seg := []byte{0xFF, 0xE1, byte(segLen >> 8), byte(segLen)}
	return append(seg, payload...)
}

func TestExifOrientation_ParsesTag_3327(t *testing.T) {
	for want := 1; want <= 8; want++ {
		raw := buildEXIFJPEG(t, 4, 2, uint16(want))
		if got := exifOrientation(raw); got != want {
			t.Errorf("exifOrientation(orientation=%d) = %d, want %d", want, got, want)
		}
	}
}

func TestExifOrientation_BigEndianTIFF_3327(t *testing.T) {
	// Big-endian ("MM") TIFF with Orientation=6.
	tiff := []byte{
		'M', 'M',
		0x00, 0x2A,
		0x00, 0x00, 0x00, 0x08, // IFD0 offset = 8
		0x00, 0x01, // 1 entry
		0x01, 0x12, // tag 0x0112
		0x00, 0x03, // type SHORT
		0x00, 0x00, 0x00, 0x01, // count 1
		0x00, 0x06, 0x00, 0x00, // value = 6
		0x00, 0x00, 0x00, 0x00, // next-IFD offset
	}
	payload := append([]byte("Exif\x00\x00"), tiff...)
	segLen := len(payload) + 2
	seg := append([]byte{0xFF, 0xE1, byte(segLen >> 8), byte(segLen)}, payload...)
	// Wrap in a minimal JPEG: SOI + APP1 + EOI.
	raw := append([]byte{0xFF, 0xD8}, seg...)
	raw = append(raw, 0xFF, 0xD9)
	if got := exifOrientation(raw); got != 6 {
		t.Errorf("big-endian exifOrientation = %d, want 6", got)
	}
}

func TestExifOrientation_NoEXIFReturnsUpright_3327(t *testing.T) {
	// A plain JPEG with no APP1 EXIF must be treated as upright (1) so it is
	// resized exactly as decoded — the pre-fix behaviour for tag-less sources.
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 4, 4)), nil); err != nil {
		t.Fatalf("encode: %v", err)
	}
	if got := exifOrientation(buf.Bytes()); got != 1 {
		t.Errorf("no-EXIF exifOrientation = %d, want 1 (upright)", got)
	}
}

func TestExifOrientation_MalformedReturnsUpright_3327(t *testing.T) {
	cases := map[string][]byte{
		"empty":            {},
		"not-jpeg":         {0x00, 0x01, 0x02, 0x03},
		"soi-only":         {0xFF, 0xD8},
		"truncated-app1":   {0xFF, 0xD8, 0xFF, 0xE1, 0x00, 0x20, 'E', 'x'},
		"app1-not-exif":    append([]byte{0xFF, 0xD8, 0xFF, 0xE1, 0x00, 0x08}, []byte("XXXX\x00\x00")...),
		"orientation-zero": buildEXIFJPEG(t, 4, 4, 0),
		"orientation-nine": buildEXIFJPEG(t, 4, 4, 9),
	}
	for name, raw := range cases {
		if got := exifOrientation(raw); got != 1 {
			t.Errorf("%s: exifOrientation = %d, want 1 (upright fallback)", name, got)
		}
	}
}

func TestApplyOrientation_IdentityForOne_3327(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 3, 2))
	if got := applyOrientation(src, 1); got != image.Image(src) {
		t.Errorf("orientation 1 must return src unchanged")
	}
	if got := applyOrientation(src, 0); got != image.Image(src) {
		t.Errorf("out-of-range orientation must return src unchanged")
	}
}

func TestApplyOrientation_SwapsAxesOnQuarterTurns_3327(t *testing.T) {
	// Orientations 5–8 involve a 90° turn and must swap width/height.
	src := image.NewRGBA(image.Rect(0, 0, 20, 10)) // landscape
	for _, o := range []int{5, 6, 7, 8} {
		got := applyOrientation(src, o)
		b := got.Bounds()
		if b.Dx() != 10 || b.Dy() != 20 {
			t.Errorf("orientation %d: bounds = %dx%d, want 10x20 (axes swapped)", o, b.Dx(), b.Dy())
		}
	}
	// Orientations 2–4 keep the axes.
	for _, o := range []int{2, 3, 4} {
		got := applyOrientation(src, o)
		b := got.Bounds()
		if b.Dx() != 20 || b.Dy() != 10 {
			t.Errorf("orientation %d: bounds = %dx%d, want 20x10 (axes preserved)", o, b.Dx(), b.Dy())
		}
	}
}

func TestApplyOrientation_PixelPlacement_3327(t *testing.T) {
	red := color.RGBA{R: 255, A: 255}
	blue := color.RGBA{B: 255, A: 255}
	// Horizontal 2×1 strip: left=red, right=blue.
	src := image.NewRGBA(image.Rect(0, 0, 2, 1))
	src.Set(0, 0, red)
	src.Set(1, 0, blue)

	// Rotate 90° clockwise (orientation 6): left edge -> top edge.
	// Expect a 1×2 strip: top=red, bottom=blue.
	cw := applyOrientation(src, 6)
	assertRGBAEq(t, "o6 top", cw.At(0, 0), red)
	assertRGBAEq(t, "o6 bottom", cw.At(0, 1), blue)

	// Rotate 90° counter-clockwise (orientation 8): left edge -> bottom edge.
	// Expect a 1×2 strip: top=blue, bottom=red.
	ccw := applyOrientation(src, 8)
	assertRGBAEq(t, "o8 top", ccw.At(0, 0), blue)
	assertRGBAEq(t, "o8 bottom", ccw.At(0, 1), red)

	// Mirror horizontal (orientation 2): left/right swap, axes unchanged.
	fh := applyOrientation(src, 2)
	assertRGBAEq(t, "o2 left", fh.At(0, 0), blue)
	assertRGBAEq(t, "o2 right", fh.At(1, 0), red)
}

func assertRGBAEq(t *testing.T, where string, got color.Color, want color.RGBA) {
	t.Helper()
	r, g, b, a := got.RGBA()
	wr, wg, wb, wa := want.RGBA()
	if r != wr || g != wg || b != wb || a != wa {
		t.Errorf("%s: got RGBA(%d,%d,%d,%d), want (%d,%d,%d,%d)", where, r>>8, g>>8, b>>8, a>>8, wr>>8, wg>>8, wb>>8, wa>>8)
	}
}
