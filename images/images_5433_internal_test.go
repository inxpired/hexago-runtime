package images

import (
	"bytes"
	"fmt"
	"image/color"
	"io"
	"io/fs"
	"net/http"
	"path/filepath"
	"testing"
)

// Regression tests for issue #5433: a missing source (fs.ErrNotExist) was
// answered 500 "source unreadable", reading as an origin outage to monitoring
// and CDNs. It is now 404; other I/O errors stay 500.

func TestHandler_MissingSource404_5433(t *testing.T) {
	dir := t.TempDir()
	cases := map[string]Pipeline{
		"default loader, file absent": {
			Source: filepath.Join(dir, "deleted-hero.png"),
		},
		"custom loader, wrapped ErrNotExist": {
			Source: "s3://bucket/gone.png",
			Loader: func(string) (io.ReadCloser, error) {
				return nil, fmt.Errorf("s3 get: %w", fs.ErrNotExist)
			},
		},
	}
	for name, p := range cases {
		t.Run(name, func(t *testing.T) {
			p.Widths = []int{16}
			p.Formats = []Format{JPEG(80)}
			p.CacheDir = filepath.Join(dir, "cache")
			p.URLPrefix = "/images/"
			rec := get(Handler(p), "/images/x.16.jpeg")
			if rec.Code != http.StatusNotFound {
				t.Errorf("status = %d, want 404 for a missing source", rec.Code)
			}
		})
	}
}

// The source vanishes between the key read and the transform read: still 404.
func TestHandler_SourceVanishesDuringTransform404_5433(t *testing.T) {
	src := solidPNG(t, 8, 8, color.RGBA{R: 1, A: 255})
	calls := 0
	p := Pipeline{
		Source:    "mem://racy.png",
		Widths:    []int{4},
		Formats:   []Format{JPEG(80)},
		CacheDir:  filepath.Join(t.TempDir(), "cache"),
		URLPrefix: "/images/",
		Loader: func(string) (io.ReadCloser, error) {
			calls++
			if calls > 1 {
				return nil, fs.ErrNotExist
			}
			return io.NopCloser(bytes.NewReader(src)), nil
		},
	}
	if rec := get(Handler(p), "/images/racy.4.jpeg"); rec.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404", rec.Code)
	}
}

// Genuine I/O failures remain 500.
func TestHandler_OtherLoaderErrorStill500_5433(t *testing.T) {
	p := Pipeline{
		Source:    "mem://boom.png",
		Widths:    []int{4},
		Formats:   []Format{JPEG(80)},
		CacheDir:  filepath.Join(t.TempDir(), "cache"),
		URLPrefix: "/images/",
		Loader: func(string) (io.ReadCloser, error) {
			return nil, fs.ErrPermission
		},
	}
	if rec := get(Handler(p), "/images/boom.4.jpeg"); rec.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", rec.Code)
	}
}
