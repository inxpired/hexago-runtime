package images

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"path/filepath"
	"testing"
)

// Regression tests for issue #5435: transparent PNG/GIF sources were served
// as JPEG with a black background (jpeg.Encode drops alpha over a
// zero-initialised canvas).

func transparentLogoPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 40, 40)) // fully transparent
	for y := 10; y < 30; y++ {
		for x := 10; x < 30; x++ {
			img.Set(x, y, color.RGBA{R: 200, A: 255}) // opaque red square
		}
	}
	return pngBytes(t, img)
}

func TestHandler_TransparentSourceFlattensToWhiteJPEG_5435(t *testing.T) {
	src := transparentLogoPNG(t)
	p := Pipeline{
		Source:    "mem://logo.png",
		Widths:    []int{40},
		Formats:   []Format{JPEG(95)},
		CacheDir:  filepath.Join(t.TempDir(), "cache"),
		URLPrefix: "/images/",
		Loader:    func(string) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(src)), nil },
	}
	rec := get(Handler(p), "/images/logo.40.jpeg")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	out, err := jpeg.Decode(rec.Body)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	corner := color.RGBAModel.Convert(out.At(2, 2)).(color.RGBA)
	if corner.R < 240 || corner.G < 240 || corner.B < 240 {
		t.Errorf("transparent corner = %+v, want ~white (was black before #5435)", corner)
	}
	centre := color.RGBAModel.Convert(out.At(20, 20)).(color.RGBA)
	if centre.R < 150 || centre.G > 80 || centre.B > 80 {
		t.Errorf("opaque centre = %+v, want red", centre)
	}
}

func pngBytes(t *testing.T, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png encode: %v", err)
	}
	return buf.Bytes()
}

// A custom (alpha-capable) Format still receives the transparent canvas.
type alphaProbeFormat struct{ corner *color.RGBA }

func (alphaProbeFormat) Name() string     { return "probe" }
func (alphaProbeFormat) MIMEType() string { return "image/x-probe" }
func (f alphaProbeFormat) Encode(w io.Writer, img image.Image) error {
	*f.corner = color.RGBAModel.Convert(img.At(1, 1)).(color.RGBA)
	_, err := w.Write([]byte("x"))
	return err
}

func TestHandler_CustomFormatKeepsAlpha_5435(t *testing.T) {
	src := transparentLogoPNG(t)
	var corner color.RGBA
	p := Pipeline{
		Source:    "mem://logo.png",
		Widths:    []int{40},
		Formats:   []Format{alphaProbeFormat{corner: &corner}},
		URLPrefix: "/images/",
		Loader:    func(string) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(src)), nil },
	}
	if rec := get(Handler(p), "/images/logo.40.probe"); rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if corner.A != 0 {
		t.Errorf("custom format saw corner alpha %d, want 0 (transparency preserved)", corner.A)
	}
}
