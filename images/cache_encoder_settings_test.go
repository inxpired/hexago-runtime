package images_test

import (
	"bytes"
	"image"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/inxpired/hexago-runtime/images"
)

// The disk-cache file name carries the encoder settings of a Format that
// implements images.CacheKeyer, so pipelines sharing a CacheDir do not read
// each other's variants (issue #5921).

// serveVariant returns the body of one successful request on a fresh Handler.
func serveVariant(t *testing.T, p images.Pipeline, path string) []byte {
	t.Helper()
	rec := httptest.NewRecorder()
	images.Handler(p).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s: status %d, body %q", path, rec.Code, rec.Body.String())
	}
	return rec.Body.Bytes()
}

func TestHandler_SharedCacheDirKeepsEncoderSettingsApart(t *testing.T) {
	dir := t.TempDir()
	high := images.Pipeline{
		Source:    makeSourcePNG(t, dir, 200, 150),
		Widths:    []int{100},
		Formats:   []images.Format{images.JPEG(95)},
		CacheDir:  filepath.Join(dir, "cache"),
		URLPrefix: "/images/",
	}
	low := high
	low.Formats = []images.Format{images.JPEG(10)}
	uncached := low
	uncached.CacheDir = ""
	const path = "/images/src.png.100.jpeg"

	highBytes := serveVariant(t, high, path)
	want := serveVariant(t, uncached, path)
	if bytes.Equal(highBytes, want) {
		t.Fatal("test premise: quality 95 and quality 10 encode to the same bytes")
	}
	if got := serveVariant(t, low, path); !bytes.Equal(got, want) {
		t.Errorf("JPEG(10) on the shared cache served %d bytes, want its own %d (got the JPEG(95) file: %t)",
			len(got), len(want), bytes.Equal(got, highBytes))
	}
	if got := serveVariant(t, high, path); !bytes.Equal(got, highBytes) {
		t.Errorf("JPEG(95) no longer serves its own variant after JPEG(10) used the cache")
	}
	files, err := filepath.Glob(filepath.Join(high.CacheDir, "*-100.jpeg"))
	if err != nil || len(files) != 2 {
		t.Errorf("cache files = %v (err %v), want one per quality", files, err)
	}
}

// namedFormat is a custom Format without a CacheKey method.
type namedFormat struct{}

func (namedFormat) Name() string     { return "raw" }
func (namedFormat) MIMEType() string { return "application/octet-stream" }
func (namedFormat) Encode(w io.Writer, _ image.Image) error {
	_, err := w.Write([]byte("variant"))
	return err
}

// keyedFormat is namedFormat with a CacheKey.
type keyedFormat struct {
	namedFormat
	settings string
}

func (f keyedFormat) CacheKey() string { return f.settings }

func TestHandler_CacheFileNameFollowsCacheKeyer(t *testing.T) {
	const (
		untagged = `^[0-9a-f]{16}-8\.raw$`
		tagged   = `^[0-9a-f]{16}-[0-9a-f]{8}-8\.raw$`
	)
	for name, tc := range map[string]struct {
		format images.Format
		want   string
	}{
		"no CacheKeyer":                    {namedFormat{}, untagged},
		"empty CacheKey":                   {keyedFormat{}, untagged},
		"CacheKey with path-like settings": {keyedFormat{settings: "../a/b c"}, tagged},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			p := images.Pipeline{
				Source:    makeSourcePNG(t, dir, 16, 16),
				Widths:    []int{8},
				Formats:   []images.Format{tc.format},
				CacheDir:  filepath.Join(dir, "cache"),
				URLPrefix: "/images/",
			}
			serveVariant(t, p, "/images/src.png.8.raw")
			entries, err := os.ReadDir(p.CacheDir)
			if err != nil || len(entries) != 1 {
				t.Fatalf("cache entries = %v (err %v), want exactly one", entries, err)
			}
			if got := entries[0].Name(); !regexp.MustCompile(tc.want).MatchString(got) {
				t.Errorf("cache file %q does not match %s", got, tc.want)
			}
		})
	}
}
