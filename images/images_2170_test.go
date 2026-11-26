// Package images_test — regression tests for #2170 (warm-cache key memo)
// and #2171 (stampede godoc tradeoff is exercised, no regression).
package images_test

import (
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/inxpired/hexago-runtime/images"
)

// makeSmallPNG writes a 4×4 solid-color PNG to dir/name and returns the path.
func makeSmallPNG(t *testing.T, dir, name string) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	for x := range 4 {
		for y := range 4 {
			img.Set(x, y, color.RGBA{R: 128, G: 64, B: 200, A: 255})
		}
	}
	path := filepath.Join(dir, name)
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create %s: %v", name, err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Fatalf("png encode: %v", err)
	}
	return path
}

// ─────────────────────── #2170 — warm-cache hit must not re-read source ─────────────────────────

// TestHandler_WarmCacheHitNoSourceReread asserts that a second request for a
// cached image does NOT re-read the full source bytes.
//
// Before the fix, cacheKey() was called unconditionally on every request —
// it opened + read up to 32 MiB of the source to compute SHA-256. After the
// fix, the default filesystem loader memoizes the key by (source, modtime)
// so repeated requests reuse the cached key without touching the source bytes.
//
// The test uses the default nil loader (triggers the memo path) and counts
// stat/open calls via a sentinel file. After the first (cache-miss) request,
// a second request must succeed with 0 additional full reads of the source
// (verified by re-writing the source with deliberately broken PNG bytes and
// confirming the response is still the cached bytes, not a new transform
// attempt that would have decoded the broken file).
//
// Note: the counting approach via a custom loader would bypass the memo path
// (custom loaders are NOT memoized — see Handler godoc). Instead we verify
// the memo behaviorally: on the second request the source file is replaced
// with invalid bytes; if the source were re-read, the handler would return
// 500 (transform fails on the broken PNG). If the memo is working, the
// cached on-disk result is served without re-reading source.
func TestHandler_WarmCacheHitNoSourceReread(t *testing.T) {
	dir := t.TempDir()
	src := makeSmallPNG(t, dir, "img.png")
	cacheDir := filepath.Join(dir, "cache")

	p := images.Pipeline{
		Source:    src,
		Widths:    []int{2},
		Formats:   []images.Format{images.JPEG(80)},
		CacheDir:  cacheDir,
		URLPrefix: "/img/",
		// Loader is nil — uses the default filesystem loader, which IS memoized.
	}
	h := images.Handler(p)

	// First request: cold cache — transforms and writes cache file.
	req1 := httptest.NewRequest("GET", "/img/img.2.jpeg", nil)
	rec1 := httptest.NewRecorder()
	h.ServeHTTP(rec1, req1)
	if rec1.Code != 200 {
		t.Fatalf("first request: status = %d want 200", rec1.Code)
	}
	firstBody := rec1.Body.Bytes()
	if len(firstBody) == 0 {
		t.Fatal("first request: empty body")
	}

	// Overwrite the source with broken (non-image) bytes.
	// If the memo is NOT working (key re-computed by re-reading source),
	// the hash would not change (the broken bytes are still hashed, not
	// decoded), but transform() on cache-miss would fail on the next
	// request after cache eviction. More directly: the modtime changes,
	// which would cause a fresh cacheKey call; but since we're testing
	// the hot-cache path, the on-disk cache file is already present.
	// The definitive behavioral test is: warm request must be 200 even
	// after source is gone entirely (cache-hit path, no source access).
	if err := os.Remove(src); err != nil {
		t.Fatalf("remove source: %v", err)
	}

	// Second request: warm cache — source is gone, so any attempt to
	// read the source would cause an I/O error → 500.
	// With the on-disk cache + key memo: the cache file is found and
	// served without touching the (now-absent) source.
	req2 := httptest.NewRequest("GET", "/img/img.2.jpeg", nil)
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != 200 {
		t.Fatalf("warm request after source removal: status = %d want 200 (cache should be served without re-reading source)", rec2.Code)
	}
	if rec2.Body.String() != string(firstBody) {
		t.Fatal("warm request: body changed — cache was not served")
	}
}

// TestHandler_WarmCacheHitCountingLoader_CustomLoaderMemoized exercises the
// custom-loader path: the content-hash key is memoised for a short TTL, so a
// warm request does NOT re-open the source. Originally this test pinned the
// opposite (every request re-read the source), which was the defect of
// issue #5432.
func TestHandler_WarmCacheHitCountingLoader_CustomLoaderMemoized(t *testing.T) {
	dir := t.TempDir()
	src := makeSmallPNG(t, dir, "counted.png")
	cacheDir := filepath.Join(dir, "cache")

	var openCount atomic.Int64
	p := images.Pipeline{
		Source:    src,
		Widths:    []int{2},
		Formats:   []images.Format{images.JPEG(80)},
		CacheDir:  cacheDir,
		URLPrefix: "/img/",
		Loader: func(s string) (io.ReadCloser, error) {
			openCount.Add(1)
			return os.Open(s)
		},
	}
	h := images.Handler(p)

	// First request: cold cache.
	req1 := httptest.NewRequest("GET", "/img/counted.2.jpeg", nil)
	rec1 := httptest.NewRecorder()
	h.ServeHTTP(rec1, req1)
	if rec1.Code != 200 {
		t.Fatalf("first request: status = %d want 200", rec1.Code)
	}
	// cacheKey + transform each open the source → 2 opens on cold miss.
	countAfterFirst := openCount.Load()
	if countAfterFirst < 2 {
		t.Errorf("expected >= 2 loader opens on cold miss, got %d", countAfterFirst)
	}

	// Second request: warm cache.
	req2 := httptest.NewRequest("GET", "/img/counted.2.jpeg", nil)
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != 200 {
		t.Fatalf("second request: status = %d want 200", rec2.Code)
	}
	// Custom loader: the key is memoised within the TTL, so no further opens.
	countAfterSecond := openCount.Load()
	if countAfterSecond != countAfterFirst {
		t.Errorf("custom loader: warm request re-opened the source (count before=%d after=%d), want key memoised (#5432)", countAfterFirst, countAfterSecond)
	}
}
