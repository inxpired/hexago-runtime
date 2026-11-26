package images

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// Regression tests for issue #5432: a custom Loader's source was fully
// re-read and SHA-256'd on EVERY request, even on-disk cache hits. The key
// is now memoised for customKeyTTL.

// solidPNG returns a w×h opaque PNG.
func solidPNG(t *testing.T, w, h int, c color.Color) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png encode: %v", err)
	}
	return buf.Bytes()
}

func get(h http.Handler, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

func TestHandler_CustomLoaderKeyMemoised_5432(t *testing.T) {
	src := solidPNG(t, 64, 48, color.RGBA{R: 10, G: 200, B: 30, A: 255})
	var loads atomic.Int32
	now := time.Unix(1_700_000_000, 0)
	clock := func() time.Time { return now }
	p := Pipeline{
		Source:    "s3://bucket/hero.png",
		Widths:    []int{16, 32},
		Formats:   []Format{JPEG(80)},
		CacheDir:  filepath.Join(t.TempDir(), "cache"),
		URLPrefix: "/images/",
		Loader: func(string) (io.ReadCloser, error) {
			loads.Add(1)
			return io.NopCloser(bytes.NewReader(src)), nil
		},
	}
	h := newHandler(p, clock)

	// First variant: key (1 load) + transform (1 load).
	if rec := get(h, "/images/hero.png.16.jpeg"); rec.Code != http.StatusOK {
		t.Fatalf("first: status %d", rec.Code)
	}
	if got := loads.Load(); got != 2 {
		t.Fatalf("after first request loads = %d, want 2 (key + transform)", got)
	}
	// Cache hit for the same variant: ZERO loader calls.
	before := loads.Load()
	for range 5 {
		if rec := get(h, "/images/hero.png.16.jpeg"); rec.Code != http.StatusOK {
			t.Fatalf("hit: status %d", rec.Code)
		}
	}
	if got := loads.Load() - before; got != 0 {
		t.Errorf("cache hits re-read the source %d times, want 0", got)
	}
	// A sibling variant reuses the memoised key: only the transform load.
	before = loads.Load()
	if rec := get(h, "/images/hero.png.32.jpeg"); rec.Code != http.StatusOK {
		t.Fatalf("sibling: status %d", rec.Code)
	}
	if got := loads.Load() - before; got != 1 {
		t.Errorf("sibling variant loads = %d, want 1 (transform only; key memoised)", got)
	}

	// After the TTL the key is recomputed (one hash read) and a hit is served.
	now = now.Add(customKeyTTL + time.Second)
	before = loads.Load()
	if rec := get(h, "/images/hero.png.16.jpeg"); rec.Code != http.StatusOK {
		t.Fatalf("post-ttl: status %d", rec.Code)
	}
	if got := loads.Load() - before; got != 1 {
		t.Errorf("post-TTL loads = %d, want 1 (key recompute only)", got)
	}
}

// An in-place source edit is picked up once the TTL lapses: the new bytes
// hash to a new key, so a fresh variant is rendered rather than the stale one.
func TestHandler_CustomLoaderKeyRefreshesAfterTTL_5432(t *testing.T) {
	red := solidPNG(t, 32, 32, color.RGBA{R: 255, A: 255})
	blue := solidPNG(t, 32, 32, color.RGBA{B: 255, A: 255})
	var cur atomic.Pointer[[]byte]
	cur.Store(&red)
	now := time.Unix(1_700_000_000, 0)
	p := Pipeline{
		Source:    "mem://x.png",
		Widths:    []int{16},
		Formats:   []Format{JPEG(95)},
		CacheDir:  filepath.Join(t.TempDir(), "cache"),
		URLPrefix: "/images/",
		Loader: func(string) (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(*cur.Load())), nil
		},
	}
	h := newHandler(p, func() time.Time { return now })
	first := get(h, "/images/x.png.16.jpeg").Body.Bytes()
	cur.Store(&blue)
	if same := get(h, "/images/x.png.16.jpeg").Body.Bytes(); !bytes.Equal(first, same) {
		t.Fatal("within TTL the memoised (old) variant should still be served")
	}
	now = now.Add(customKeyTTL + time.Second)
	after := get(h, "/images/x.png.16.jpeg").Body.Bytes()
	if bytes.Equal(first, after) {
		t.Fatal("after TTL the edited source must produce a new variant")
	}
}

// A loader error is never memoised: a transient failure must not poison the
// key for the next TTL.
func TestHandler_CustomLoaderKeyErrorNotMemoised_5432(t *testing.T) {
	src := solidPNG(t, 16, 16, color.RGBA{G: 255, A: 255})
	var fail atomic.Bool
	fail.Store(true)
	p := Pipeline{
		Source:    "mem://y.png",
		Widths:    []int{8},
		Formats:   []Format{JPEG(80)},
		CacheDir:  filepath.Join(t.TempDir(), "cache"),
		URLPrefix: "/images/",
		Loader: func(string) (io.ReadCloser, error) {
			if fail.Load() {
				return nil, io.ErrUnexpectedEOF
			}
			return io.NopCloser(bytes.NewReader(src)), nil
		},
	}
	h := Handler(p)
	if rec := get(h, "/images/y.png.8.jpeg"); rec.Code != http.StatusInternalServerError {
		t.Fatalf("failing loader: status %d, want 500", rec.Code)
	}
	fail.Store(false)
	if rec := get(h, "/images/y.png.8.jpeg"); rec.Code != http.StatusOK {
		t.Fatalf("recovered loader: status %d, want 200", rec.Code)
	}
}
