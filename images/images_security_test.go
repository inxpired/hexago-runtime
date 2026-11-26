// Package images_test — security regression tests.
package images_test

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/inxpired/hexago-runtime/images"
)

// countingReadCloser wraps an io.ReadCloser and counts the bytes read
// so the test can assert the read was bounded.
type countingReadCloser struct {
	rc    io.ReadCloser
	total *atomic.Int64
}

func (c *countingReadCloser) Read(p []byte) (int, error) {
	n, err := c.rc.Read(p)
	c.total.Add(int64(n))
	return n, err
}

func (c *countingReadCloser) Close() error { return c.rc.Close() }

// TestCacheKey_ReadIsBounded asserts that cacheKey (exercised via Handler)
// reads at most maxImageBytes+1 bytes from the loader — matching the
// LimitReader cap already applied in transform. Before the fix, cacheKey
// used an unbounded io.Copy which could consume unlimited bytes from an
// oversized or adversary-controlled source.
//
// RED before fix: the countingReadCloser would record more than
// maxImageBytes+1 bytes if the source exceeds that limit, because the
// old code read the full stream. After the fix, reading stops at the cap.
//
// The test exercises the cap indirectly: we supply a loader that provides
// exactly (maxImageBytes + 1024) bytes and verify the handler does not
// consume more than (maxImageBytes + 1). We use a small valid PNG for
// the first "source" call that determines cache-key bytes, paired with
// an oversized reader to observe the cap in cacheKey's copy.
//
// Because cacheKey and the Loader are called per-request, we wire two
// readers into the same loader call: the first Open returns a bounded
// valid PNG for the transform path, and the second call (cacheKey) is
// the oversized reader we measure.
func TestCacheKey_ReadIsBounded(t *testing.T) {
	// Build a minimal valid PNG to satisfy the transform path.
	var validPNG bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	img.Set(0, 0, color.RGBA{R: 128, G: 64, B: 32, A: 255})
	if err := png.Encode(&validPNG, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	validBytes := validPNG.Bytes()

	// maxImageBytes is 32 MiB — we use a smaller value in the test
	// to avoid allocating 32 MiB. We supply "maxImageBytes + 1024"
	// bytes by building a buffer of that size and wrapping it in a
	// countingReadCloser. We know from package docs that maxImageBytes=32<<20;
	// we use a counting reader over that same limit plus a small excess
	// to prove the excess is not consumed.
	const maxImageBytes = 32 << 20 // mirrors the package constant

	var (
		callCount int
		readBytes atomic.Int64
	)
	// oversizedData is maxImageBytes+1024 zero bytes (not a valid image,
	// but cacheKey only hashes — it doesn't decode). We prepend the valid
	// PNG bytes at the start so the hash is stable; the rest is padding.
	oversizedData := make([]byte, maxImageBytes+1024)
	copy(oversizedData, validBytes)

	loader := func(source string) (io.ReadCloser, error) {
		callCount++
		// cacheKey calls loader once; transform calls loader once.
		// Both should be bounded. Use a fresh reader each call.
		rc := io.NopCloser(bytes.NewReader(oversizedData))
		return &countingReadCloser{rc: rc, total: &readBytes}, nil
	}

	dir := t.TempDir()
	// Source file must exist for the default OS loader path check,
	// but we supply a custom Loader so the actual file is never opened.
	srcPath := filepath.Join(dir, "src.png")
	if err := os.WriteFile(srcPath, validBytes, 0o600); err != nil {
		t.Fatalf("write src: %v", err)
	}

	p := images.Pipeline{
		Source:    srcPath,
		Loader:    loader,
		Widths:    []int{4},
		Formats:   []images.Format{images.JPEG(80)},
		CacheDir:  "",
		URLPrefix: "/img/",
	}

	handler := images.Handler(p)
	req := httptest.NewRequest(http.MethodGet, "/img/src.png.4.jpeg", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	// The handler may 500 because the oversized data isn't a valid JPEG/PNG
	// after the limit — that's fine; we only care about the byte-read count.
	total := readBytes.Load()
	// With the cap: each loader call reads at most maxImageBytes+1 bytes.
	// We may have 2 loader calls (cacheKey + transform), each capped.
	maxExpected := int64(maxImageBytes+1) * int64(callCount)
	if total > maxExpected {
		t.Errorf("loader read %d bytes across %d calls; expected at most %d (cap=%d per call)",
			total, callCount, maxExpected, maxImageBytes+1)
	}
}
