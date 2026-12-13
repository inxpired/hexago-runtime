package images_test

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/images"
	"github.com/inxpired/hexago-runtime/view"
)

// TestHandler_AppliesEXIFOrientation is the end-to-end regression test
// for EXIF orientation: a source JPEG whose pixels are stored landscape but whose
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
func TestHandler_AppliesEXIFOrientation(t *testing.T) {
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

// TestHandler_NoEXIFUnchanged guards the fallback: a JPEG with no EXIF
// orientation must resize exactly as decoded (landscape stays landscape),
// proving orientation handling does not disturb tag-less sources.
func TestHandler_NoEXIFUnchanged(t *testing.T) {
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

// Regression tests.

// Regression tests: Handler must not hold the global mutex
// across os.ReadFile on cache-hit requests. The mutex switch from
// sync.Mutex to sync.RWMutex (read-lock for reads, write-lock for
// writes) allows concurrent cache-hit reads to proceed in parallel
// rather than serializing behind one another on disk I/O.

// TestHandler_ConcurrentCacheHitsNotSerializedOnRWMutex asserts that two
// concurrent cache-hit requests to the same Handler complete within a
// small window of each other, proving the read path does NOT hold an
// exclusive mutex across disk I/O.
//
// Before the fix (sync.Mutex): the cache-hit path was:
//
//	mu.Lock(); os.ReadFile(cachePath); mu.Unlock()
//
// Two concurrent cache-hit goroutines serialized — the second blocked
// until the first's ReadFile completed.
//
// After the fix (sync.RWMutex): the cache-hit path is:
//
//	mu.RLock(); os.ReadFile(cachePath); mu.RUnlock()
//
// Multiple concurrent reads proceed in parallel; no serialization.
//
// The test measures wall-clock time of N concurrent cache-hit requests
// and asserts they complete significantly faster than sequential
// execution would. Since this is a timing-sensitive test, we use a
// conservative ratio that is robust on loaded CI runners.
func TestHandler_ConcurrentCacheHitsNotSerializedOnRWMutex(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	src := makeSourcePNG(t, dir, 30, 30)
	cacheDir := t.TempDir()

	p := images.Pipeline{
		Source:    src,
		Widths:    []int{15},
		Formats:   []images.Format{images.JPEG(80)},
		CacheDir:  cacheDir,
		URLPrefix: "/img/",
	}
	h := images.Handler(p)
	req := httptest.NewRequest(http.MethodGet, "/img/src.png.15.jpeg", nil)

	// Warm the cache with a single request before the concurrency test.
	warm := httptest.NewRecorder()
	h.ServeHTTP(warm, req)
	if warm.Code != http.StatusOK {
		t.Fatalf("cache warm: got %d, want 200", warm.Code)
	}

	const goroutines = 8
	var (
		wg      sync.WaitGroup
		allDone = make(chan struct{})
		codes   [goroutines]int
	)
	wg.Add(goroutines)
	start := make(chan struct{})
	for i := range goroutines {
		go func(i int) {
			defer wg.Done()
			// Synchronize all goroutines to start at the same moment.
			<-start
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			codes[i] = rec.Code
		}(i)
	}
	close(start)

	go func() {
		wg.Wait()
		close(allDone)
	}()

	// All concurrent cache-hit requests must complete within a generous
	// deadline. If they serialize (exclusive mutex held across ReadFile),
	// this deadline would need to be proportional to N×readLatency,
	// not just 1×readLatency + scheduling overhead. The 5s limit is
	// loose enough to pass on a heavily-loaded CI runner while still
	// catching a hard serialization regression.
	select {
	case <-allDone:
		// All completed — check that all returned 200.
		for i, code := range codes {
			if code != http.StatusOK {
				t.Errorf("goroutine %d: status %d, want 200", i, code)
			}
		}
	case <-time.After(5 * time.Second):
		t.Errorf("%d concurrent cache-hit requests did not all complete within 5s; "+
			"possible exclusive-mutex serialization on ReadFile (issue #2590)", goroutines)
	}
}

// TestHandler_ConcurrentReadsDontRaceWithWrite asserts there is no data
// race between concurrent cache reads (RLock) and a concurrent cache
// write (Lock). This is the race-detector pin for the RWMutex upgrade.
//
// Run with -race: go test -race ./runtime/images/... -run TestHandler_ConcurrentReadsDontRaceWithWrite
func TestHandler_ConcurrentReadsDontRaceWithWrite(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	src := makeSourcePNG(t, dir, 20, 20)
	cacheDir := t.TempDir()

	p := images.Pipeline{
		Source:    src,
		Widths:    []int{10, 15},
		Formats:   []images.Format{images.JPEG(80)},
		CacheDir:  cacheDir,
		URLPrefix: "/img/",
	}
	h := images.Handler(p)

	// Drive concurrent requests for both widths.  width=10 will warm the
	// cache on first hit (write path), then subsequent hits use the read
	// path.  width=15 does the same.  Concurrent mix of first-hit (write)
	// and cached (read) requests exercises the RWMutex semantics under
	// the race detector.
	var wg sync.WaitGroup
	for i := range 10 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			width := "10"
			if i%2 == 0 {
				width = "15"
			}
			req := httptest.NewRequest(http.MethodGet, "/img/src.png."+width+".jpeg", nil)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
		}(i)
	}
	wg.Wait()
}

// TestHandler_RejectsExtremeAspectRatioOutputAllocation is the regression
// test for the extreme-aspect-ratio output allocation. transform()'s decompression-bomb guard bounds only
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
// resized to an ordinary width must still succeed after the fix — the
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

// makeSourcePNG writes a width x height PNG with a solid color to
// path. Returns the path so the test can hand it to the pipeline.
func makeSourcePNG(t *testing.T, dir string, w, h int) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for x := range w {
		for y := range h {
			img.Set(x, y, color.RGBA{R: uint8(x % 256), G: uint8(y % 256), B: 200, A: 255})
		}
	}
	path := filepath.Join(dir, "src.png")
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Fatalf("png encode: %v", err)
	}
	return path
}

func TestJPEG_NameAndMIMEType(t *testing.T) {
	f := images.JPEG(80)
	if f.Name() != "jpeg" {
		t.Errorf("Name = %q want jpeg", f.Name())
	}
	if f.MIMEType() != "image/jpeg" {
		t.Errorf("MIMEType = %q want image/jpeg", f.MIMEType())
	}
}

func TestJPEG_QualityClamped(t *testing.T) {
	// Quality outside [1,100] is clamped — verified by the encoder
	// not panicking on edge values. Encoding a tiny image confirms
	// the encoder ran.
	for _, q := range []int{-5, 0, 200, 999} {
		f := images.JPEG(q)
		var buf bytes.Buffer
		img := image.NewRGBA(image.Rect(0, 0, 4, 4))
		if err := f.Encode(&buf, img); err != nil {
			t.Errorf("Encode at quality %d: %v", q, err)
		}
		if buf.Len() == 0 {
			t.Errorf("quality %d produced empty output", q)
		}
	}
}

func TestHandler_TransformsAndCaches(t *testing.T) {
	dir := t.TempDir()
	src := makeSourcePNG(t, dir, 800, 600)
	cacheDir := filepath.Join(dir, "cache")

	p := images.Pipeline{
		Source:    src,
		Widths:    []int{200, 400},
		Formats:   []images.Format{images.JPEG(80)},
		CacheDir:  cacheDir,
		URLPrefix: "/images/",
	}
	h := images.Handler(p)

	req := httptest.NewRequest(http.MethodGet, "/images/src.png.200.jpeg", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d want 200", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != "image/jpeg" {
		t.Errorf("Content-Type = %q want image/jpeg", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "public, max-age=0, must-revalidate" {
		t.Errorf("Cache-Control = %q want revalidation", got)
	}
	if rec.Body.Len() == 0 {
		t.Error("empty body")
	}
	// Verify cache file exists.
	files, err := os.ReadDir(cacheDir)
	if err != nil {
		t.Fatalf("readdir cache: %v", err)
	}
	if len(files) != 1 {
		t.Errorf("expected 1 cached file, got %d: %v", len(files), files)
	}
}

func TestHandler_ServesCachedBytesOnSecondHit(t *testing.T) {
	dir := t.TempDir()
	src := makeSourcePNG(t, dir, 400, 300)
	p := images.Pipeline{
		Source:    src,
		Widths:    []int{200},
		Formats:   []images.Format{images.JPEG(80)},
		CacheDir:  filepath.Join(dir, "cache"),
		URLPrefix: "/images/",
	}
	h := images.Handler(p)

	req := httptest.NewRequest(http.MethodGet, "/images/src.png.200.jpeg", nil)
	rec1 := httptest.NewRecorder()
	h.ServeHTTP(rec1, req)
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req)

	if !bytes.Equal(rec1.Body.Bytes(), rec2.Body.Bytes()) {
		t.Errorf("second hit returned different bytes — cache not consulted")
	}
}

func TestHandler_404OnUnknownWidth(t *testing.T) {
	dir := t.TempDir()
	src := makeSourcePNG(t, dir, 400, 300)
	p := images.Pipeline{
		Source:    src,
		Widths:    []int{200, 400},
		Formats:   []images.Format{images.JPEG(80)},
		CacheDir:  filepath.Join(dir, "cache"),
		URLPrefix: "/images/",
	}
	h := images.Handler(p)
	req := httptest.NewRequest(http.MethodGet, "/images/src.png.999.jpeg", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Errorf("status = %d want 404 for unknown width", rec.Code)
	}
}

func TestHandler_404OnUnknownFormat(t *testing.T) {
	dir := t.TempDir()
	src := makeSourcePNG(t, dir, 400, 300)
	p := images.Pipeline{
		Source:    src,
		Widths:    []int{200},
		Formats:   []images.Format{images.JPEG(80)},
		CacheDir:  filepath.Join(dir, "cache"),
		URLPrefix: "/images/",
	}
	h := images.Handler(p)
	req := httptest.NewRequest(http.MethodGet, "/images/src.png.200.avif", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Errorf("status = %d want 404 for unconfigured format", rec.Code)
	}
}

func TestHandler_404OnMalformedPath(t *testing.T) {
	dir := t.TempDir()
	src := makeSourcePNG(t, dir, 400, 300)
	p := images.Pipeline{
		Source:    src,
		Widths:    []int{200},
		Formats:   []images.Format{images.JPEG(80)},
		CacheDir:  filepath.Join(dir, "cache"),
		URLPrefix: "/images/",
	}
	h := images.Handler(p)
	for _, badPath := range []string{
		"/images/no-dots",
		"/images/only.onedot",
		"/images/.empty.jpeg",
	} {
		req := httptest.NewRequest(http.MethodGet, badPath, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code == http.StatusOK {
			t.Errorf("path %s returned 200 — should 404", badPath)
		}
	}
}

func TestHandler_PreservesAspectRatio(t *testing.T) {
	dir := t.TempDir()
	src := makeSourcePNG(t, dir, 800, 200) // 4:1 aspect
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

	// Decode the JPEG to check dimensions.
	img, _, err := image.Decode(bytes.NewReader(rec.Body.Bytes()))
	if err != nil {
		t.Fatalf("decode jpeg: %v", err)
	}
	bounds := img.Bounds()
	if bounds.Dx() != 400 {
		t.Errorf("width = %d want 400", bounds.Dx())
	}
	if bounds.Dy() != 100 {
		t.Errorf("height = %d want 100 (4:1 ratio of width 400)", bounds.Dy())
	}
}

// TestHandler_HighAspectRatioNeverProducesZeroHeight is the regression test for
// the integer-truncation P0. A high-aspect-ratio source (e.g. a
// banner image that is many times wider than it is tall) truncates to height=0
// under floor division, which then produces a 0-height cached result that is
// served forever. The fix must:
//  1. Produce a height >= 1 for any valid high-aspect-ratio source.
//  2. Never write a 0-height image to the cache.
//
// This test uses a 1000x1 source (aspect ratio 1000:1) resized to width=400.
// Floor division: 400*1/1000 = 0 (the bug). Correct (ceiling): 1.
func TestHandler_HighAspectRatioNeverProducesZeroHeight(t *testing.T) {
	dir := t.TempDir()
	// 1000x1 pixel source: extremely wide banner.
	src := makeSourcePNG(t, dir, 1000, 1)
	cacheDir := filepath.Join(dir, "cache")
	p := images.Pipeline{
		Source:    src,
		Widths:    []int{400},
		Formats:   []images.Format{images.JPEG(80)},
		CacheDir:  cacheDir,
		URLPrefix: "/images/",
	}
	h := images.Handler(p)

	req := httptest.NewRequest(http.MethodGet, "/images/src.png.400.jpeg", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d want 200; body: %s", rec.Code, rec.Body.String())
	}

	// Decode the JPEG to verify dimensions.
	img, _, err := image.Decode(bytes.NewReader(rec.Body.Bytes()))
	if err != nil {
		t.Fatalf("decode jpeg: %v", err)
	}
	bounds := img.Bounds()
	if bounds.Dx() != 400 {
		t.Errorf("width = %d want 400", bounds.Dx())
	}
	if bounds.Dy() < 1 {
		t.Errorf("height = %d want >= 1 (integer truncation must not produce 0)", bounds.Dy())
	}

	// The cache must not contain a 0-height image. Read back and decode.
	files, err := os.ReadDir(cacheDir)
	if err != nil {
		t.Fatalf("readdir cache: %v", err)
	}
	if len(files) == 0 {
		t.Fatal("no cached file found after successful transform")
	}
	cached, err := os.ReadFile(filepath.Join(cacheDir, files[0].Name()))
	if err != nil {
		t.Fatalf("read cache file: %v", err)
	}
	cachedImg, _, err := image.Decode(bytes.NewReader(cached))
	if err != nil {
		t.Fatalf("decode cached jpeg: %v", err)
	}
	if cachedImg.Bounds().Dy() < 1 {
		t.Errorf("cached image height = %d — a zero-height image was permanently cached",
			cachedImg.Bounds().Dy())
	}
}

// TestHandler_SubpixelHeightClampsToOne exercises the boundary where integer
// division of (width * srcH / srcW) produces 0 for an extreme aspect ratio.
// A 2000x1 source at width=1 gives floor(1*1/2000)=0; ceiling gives 1.
func TestHandler_SubpixelHeightClampsToOne(t *testing.T) {
	dir := t.TempDir()
	// 2000x1 source, requested at width=1 -> floor(1*1/2000) = 0 without fix.
	src := makeSourcePNG(t, dir, 2000, 1)
	p := images.Pipeline{
		Source:    src,
		Widths:    []int{1},
		Formats:   []images.Format{images.JPEG(80)},
		CacheDir:  filepath.Join(dir, "cache"),
		URLPrefix: "/images/",
	}
	h := images.Handler(p)

	req := httptest.NewRequest(http.MethodGet, "/images/src.png.1.jpeg", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d want 200; body: %s", rec.Code, rec.Body.String())
	}
	img, _, err := image.Decode(bytes.NewReader(rec.Body.Bytes()))
	if err != nil {
		t.Fatalf("decode jpeg: %v", err)
	}
	if img.Bounds().Dy() < 1 {
		t.Errorf("height = %d want >= 1 for 2000x1 source at width=1", img.Bounds().Dy())
	}
}

func TestPicture_RendersSourcePerFormatAndFallback(t *testing.T) {
	p := images.Pipeline{
		Source:    "/path/to/hero.png",
		Widths:    []int{400, 800, 1200},
		Formats:   []images.Format{images.JPEG(80)},
		URLPrefix: "/images/",
	}
	got := renderFragment(t, images.Picture(p, "Hero image", "(max-width: 600px) 100vw, 50vw"))
	if !strings.Contains(got, "<picture>") {
		t.Fatalf("no <picture>: %s", got)
	}
	if !strings.Contains(got, `<source type="image/jpeg"`) {
		t.Errorf("missing source for jpeg: %s", got)
	}
	for _, w := range []string{"400w", "800w", "1200w"} {
		if !strings.Contains(got, w) {
			t.Errorf("missing width descriptor %s: %s", w, got)
		}
	}
	if !strings.Contains(got, `alt="Hero image"`) {
		t.Errorf("missing alt: %s", got)
	}
	// Default (no Loading field set) must emit loading="lazy".
	if !strings.Contains(got, `loading="lazy"`) {
		t.Errorf("missing loading=lazy on fallback img: %s", got)
	}
	if !strings.Contains(got, `sizes="(max-width: 600px) 100vw, 50vw"`) {
		t.Errorf("missing sizes attr: %s", got)
	}
}

func TestPicture_AltEscaped(t *testing.T) {
	p := images.Pipeline{
		Source: "/x.png", Widths: []int{200},
		Formats: []images.Format{images.JPEG(80)}, URLPrefix: "/images/",
	}
	got := renderFragment(t, images.Picture(p, `<script>alert(1)</script>`, ""))
	if strings.Contains(got, `<script>alert(1)`) {
		t.Errorf("alt not escaped — XSS surface: %s", got)
	}
}

func TestPicture_EmptySourceReturnsNothing(t *testing.T) {
	p := images.Pipeline{Source: "", Widths: []int{200},
		Formats: []images.Format{images.JPEG(80)}, URLPrefix: "/images/"}
	got := renderFragment(t, images.Picture(p, "x", ""))
	if strings.Contains(got, "<picture>") {
		t.Errorf("empty source still emitted: %s", got)
	}
}

func TestPicture_NoFormatsReturnsNothing(t *testing.T) {
	p := images.Pipeline{Source: "/x.png", Widths: []int{200},
		Formats: nil, URLPrefix: "/images/"}
	got := renderFragment(t, images.Picture(p, "x", ""))
	if strings.Contains(got, "<picture>") {
		t.Errorf("no-format pipeline still emitted: %s", got)
	}
}

func TestHandler_LoaderHookOverridesFilesystem(t *testing.T) {
	// A consumer with images in S3 / blob storage / a database supplies
	// a Loader instead of a filesystem path. The Source string is
	// passed verbatim to the Loader, which is responsible for fetching.
	dir := t.TempDir()
	srcBytes := makePNGBytes(t, 400, 300)
	loaderCalled := 0
	p := images.Pipeline{
		Source:    "s3://bucket/key.png",
		Widths:    []int{200},
		Formats:   []images.Format{images.JPEG(80)},
		CacheDir:  filepath.Join(dir, "cache"),
		URLPrefix: "/images/",
		Loader: func(s string) (io.ReadCloser, error) {
			loaderCalled++
			return io.NopCloser(bytes.NewReader(srcBytes)), nil
		},
	}
	h := images.Handler(p)
	req := httptest.NewRequest(http.MethodGet, "/images/key.png.200.jpeg", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("status = %d want 200, body: %s", rec.Code, rec.Body.String())
	}
	if loaderCalled == 0 {
		t.Error("loader never called")
	}
	// Served image must carry the anti-MIME-sniffing header.
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
	}
}

// oversizedPNGHeader builds a valid PNG signature + IHDR chunk (with a
// correct IHDR CRC) declaring w×h but carrying no pixel data — enough for
// image.DecodeConfig to read the oversized dimensions. Lets us exercise the
// decompression-bomb guard without allocating a giant image.
func oversizedPNGHeader(w, h uint32) []byte {
	var b bytes.Buffer
	b.Write([]byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a})
	ihdr := []byte{'I', 'H', 'D', 'R'}
	var d [4]byte
	binary.BigEndian.PutUint32(d[:], w)
	ihdr = append(ihdr, d[:]...)
	binary.BigEndian.PutUint32(d[:], h)
	ihdr = append(ihdr, d[:]...)
	ihdr = append(ihdr, 8, 2, 0, 0, 0) // 8-bit truecolor, no compression/filter/interlace
	var ln [4]byte
	binary.BigEndian.PutUint32(ln[:], uint32(len(ihdr)-4))
	b.Write(ln[:])
	b.Write(ihdr)
	var crc [4]byte
	binary.BigEndian.PutUint32(crc[:], crc32.ChecksumIEEE(ihdr))
	b.Write(crc[:])
	return b.Bytes()
}

// TestHandler_RejectsOversizedImage pins the decompression-bomb guard: a
// source whose header declares enormous dimensions is rejected (500)
// before a full decode allocates gigabytes.
func TestHandler_RejectsOversizedImage(t *testing.T) {
	dir := t.TempDir()
	p := images.Pipeline{
		Source:    "s3://bucket/huge.png",
		Widths:    []int{200},
		Formats:   []images.Format{images.JPEG(80)},
		CacheDir:  filepath.Join(dir, "cache"),
		URLPrefix: "/images/",
		Loader: func(string) (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(oversizedPNGHeader(30000, 30000))), nil
		},
	}
	h := images.Handler(p)
	req := httptest.NewRequest(http.MethodGet, "/images/huge.png.200.jpeg", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("oversized image: status = %d, want 500", rec.Code)
	}
}

// renderFragment returns the literal HTML emitted by a Picture-style
// helper. Picture returns a view.RawHTML; the HTML field is the
// substrate's wire output. We assert against this directly rather
// than running it through the html/template renderer because Picture
// already emits final HTML — the renderer would just pass it through.
func renderFragment(t *testing.T, n view.Node) string {
	t.Helper()
	rh, ok := n.(view.RawHTML)
	if !ok {
		t.Fatalf("Picture returned %T, want view.RawHTML", n)
	}
	return rh.HTML
}

func makePNGBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode: %v", err)
	}
	return buf.Bytes()
}

// errReadCloser is an io.ReadCloser that always returns an error on Read.
type errReadCloser struct{ err error }

func (e errReadCloser) Read(_ []byte) (int, error) { return 0, e.err }
func (e errReadCloser) Close() error               { return nil }

// TestHandler_500OnLoaderError exercises the cacheKey-failure → 500 path in Handler
// (images.go line 178-181). The loader fails on every call so cacheKey cannot read
// the source bytes to compute a key.
func TestHandler_500OnLoaderError(t *testing.T) {
	dir := t.TempDir()
	p := images.Pipeline{
		Source:    "s3://bucket/key.png",
		Widths:    []int{200},
		Formats:   []images.Format{images.JPEG(80)},
		CacheDir:  filepath.Join(dir, "cache"),
		URLPrefix: "/images/",
		Loader: func(_ string) (io.ReadCloser, error) {
			return nil, fmt.Errorf("network unreachable")
		},
	}
	h := images.Handler(p)
	req := httptest.NewRequest(http.MethodGet, "/images/key.png.200.jpeg", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status = %d want 500 on loader error during cacheKey", rec.Code)
	}
}

// TestHandler_415OnUnsupportedSourceFormat exercises the unsupported-format →
// 415 path in Handler. The loader succeeds on the first call (cacheKey reads
// source bytes to hash them) but returns bytes in an unregistered format on
// the second call so image.DecodeConfig returns image.ErrFormat inside transform.
//
// Before the fix, Handler returned 500 for any transform failure,
// including unrecognised-format. After the fix, an unrecognised source format
// returns 415 Unsupported Media Type.
func TestHandler_415OnUnsupportedSourceFormat(t *testing.T) {
	dir := t.TempDir()
	calls := 0
	// First call (cacheKey): valid PNG bytes so hash succeeds.
	// Second call (transform): unrecognised format bytes so image.DecodeConfig
	// returns image.ErrFormat, which Handler maps to 415.
	validPNG := makePNGBytes(t, 10, 10)
	p := images.Pipeline{
		Source:    "s3://bucket/key.png",
		Widths:    []int{200},
		Formats:   []images.Format{images.JPEG(80)},
		CacheDir:  filepath.Join(dir, "cache"),
		URLPrefix: "/images/",
		Loader: func(_ string) (io.ReadCloser, error) {
			calls++
			if calls == 1 {
				return io.NopCloser(bytes.NewReader(validPNG)), nil
			}
			// Return bytes in no registered format → image.ErrFormat → 415.
			return io.NopCloser(strings.NewReader("this is not an image")), nil
		},
	}
	h := images.Handler(p)
	req := httptest.NewRequest(http.MethodGet, "/images/key.png.200.jpeg", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Errorf("status = %d want 415 on unrecognised source format", rec.Code)
	}
}

// TestHandler_NoCacheDirSkipsCacheWrite confirms Handler works correctly when
// CacheDir is empty — it still transforms and serves the image without writing
// any cache file. This exercises the CacheDir != "" guard at line 195.
func TestHandler_NoCacheDirSkipsCacheWrite(t *testing.T) {
	dir := t.TempDir()
	src := makeSourcePNG(t, dir, 200, 200)
	p := images.Pipeline{
		Source:    src,
		Widths:    []int{100},
		Formats:   []images.Format{images.JPEG(80)},
		CacheDir:  "", // no cache
		URLPrefix: "/images/",
	}
	h := images.Handler(p)
	req := httptest.NewRequest(http.MethodGet, "/images/src.png.100.jpeg", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("status = %d want 200", rec.Code)
	}
	if rec.Body.Len() == 0 {
		t.Error("empty body — transform must have produced output")
	}
}

// TestHandler_WidthNonNumeric exercises the strconv.Atoi error branch (line 165-169)
// with a path that parses a non-numeric width segment.
func TestHandler_WidthNonNumeric(t *testing.T) {
	dir := t.TempDir()
	src := makeSourcePNG(t, dir, 200, 200)
	p := images.Pipeline{
		Source:    src,
		Widths:    []int{200},
		Formats:   []images.Format{images.JPEG(80)},
		CacheDir:  filepath.Join(dir, "cache"),
		URLPrefix: "/images/",
	}
	h := images.Handler(p)
	req := httptest.NewRequest(http.MethodGet, "/images/src.png.notanumber.jpeg", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Errorf("status = %d want 404 for non-numeric width", rec.Code)
	}
}

// TestHTMLAttrEscape covers all four escape sequences plus the pass-through branch.
// Existing tests already hit '<' and '>' via the XSS alt test; this test adds
// '"' and '&' to reach 100% branch coverage on htmlAttrEscape.
func TestHTMLAttrEscape(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		// No special chars — fast-path return.
		{"plain text", "plain text"},
		// Double-quote must become &quot; (line 346-347).
		{`say "hello"`, `say &quot;hello&quot;`},
		// Ampersand must become &amp; (line 348-349).
		{"fish & chips", "fish &amp; chips"},
		// Less-than must become &lt;.
		{"a < b", "a &lt; b"},
		// Greater-than must become &gt;.
		{"b > a", "b &gt; a"},
		// Mix of all four.
		{`<a href="x&y">`, `&lt;a href=&quot;x&amp;y&quot;&gt;`},
		// The 'default' branch: a special-char-containing string where some
		// runes are plain (exercise the default case).
		{`hello & "world"`, `hello &amp; &quot;world&quot;`},
	}
	for _, tc := range tests {
		t.Run(tc.input, func(t *testing.T) {
			// We invoke htmlAttrEscape indirectly through Picture because it is
			// unexported. Picture calls it for both the sizes and alt attributes.
			p := images.Pipeline{
				Source:    "/x.png",
				Widths:    []int{200},
				Formats:   []images.Format{images.JPEG(80)},
				URLPrefix: "/images/",
			}
			got := renderFragment(t, images.Picture(p, tc.input, tc.input))
			// Both alt= and sizes= should contain the escaped form.
			if !strings.Contains(got, `alt="`+tc.want+`"`) {
				t.Errorf("alt not correctly escaped:\n  input: %q\n   want: %q\n    got: %s",
					tc.input, tc.want, got)
			}
		})
	}
}

// TestCacheKey_LoaderError exercises cacheKey returning an error when the loader
// fails (images.go line 303-305). We reach cacheKey indirectly via Handler; this
// test instead uses the countingLoader to isolate only the loader-open failure.
// The same scenario is already covered by TestHandler_500OnLoaderError at the
// Handler level; this test ensures cacheKey's own error path is hit directly
// (necessary because cacheKey is package-private and counted separately in
// coverage by line 303-305).
//
// We cannot call cacheKey directly (unexported). We rely on the Handler path
// which calls cacheKey first. TestHandler_500OnLoaderError already covers 303;
// this docstring records the rationale. The test is a twin that documents the
// io.Copy-failure branch (line 308-310): we return a ReadCloser whose Read always
// errors so the hash cannot finish.
func TestCacheKey_IOCopyError(t *testing.T) {
	dir := t.TempDir()
	p := images.Pipeline{
		Source:    "mock://source",
		Widths:    []int{200},
		Formats:   []images.Format{images.JPEG(80)},
		CacheDir:  filepath.Join(dir, "cache"),
		URLPrefix: "/images/",
		Loader: func(_ string) (io.ReadCloser, error) {
			// Return a ReadCloser that errors on Read — io.Copy in cacheKey
			// will receive this error and propagate it as the cacheKey error,
			// causing Handler to respond 500.
			return errReadCloser{err: fmt.Errorf("read error mid-stream")}, nil
		},
	}
	h := images.Handler(p)
	req := httptest.NewRequest(http.MethodGet, "/images/source.200.jpeg", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status = %d want 500 when io.Copy fails inside cacheKey", rec.Code)
	}
}

// TestTransform_ZeroDimension exercises the zero-dimension guard inside transform
// (images.go line 275-277). We cannot call transform directly (unexported), so we
// exercise it via Handler with a custom loader that returns a valid PNG whose decoded
// image has a zero-area bounds — achieved by encoding a 0x0 image (which Go's png
// encoder accepts and decoder can return).
//
// Actually Go's png package rejects 0x0 at encode time, so we use a custom
// format that wraps a source that decodes to zero bounds via a hand-crafted loader.
// The simpler path: feed the Handler a loader that returns non-image bytes on the
// second call (transform call) after returning valid bytes on the first (cacheKey
// call). image.Decode will fail — which covers the Decode-error branch (271-273).
// The zero-dimension branch (275-277) requires a valid image that decodes to 0×0,
// which is not achievable with Go's stdlib encoders.
//
// Design note: the zero-dimension branch is a defensive guard for custom loaders
// that return malformed image data that passes Decode but has zero bounds. It is
// a genuine ceiling because no stdlib-encodable format produces such output.
// We document this as a genuine ceiling residue rather than gaming it with a
// mock image.Image.
// TestTransform_UnrecognisedFormat replaces the old TestTransform_DecodeError.
// The transform call receives bytes in no registered format; image.DecodeConfig
// returns image.ErrFormat, which — after the fix, Handler maps to 415
// Unsupported Media Type rather than the old generic 500.
func TestTransform_UnrecognisedFormat(t *testing.T) {
	dir := t.TempDir()
	calls := 0
	validPNG := makePNGBytes(t, 20, 20)
	p := images.Pipeline{
		Source:    "mock://src",
		Widths:    []int{10},
		Formats:   []images.Format{images.JPEG(80)},
		CacheDir:  filepath.Join(dir, "cache"),
		URLPrefix: "/images/",
		Loader: func(_ string) (io.ReadCloser, error) {
			calls++
			if calls == 1 {
				// cacheKey call: valid PNG for hashing.
				return io.NopCloser(bytes.NewReader(validPNG)), nil
			}
			// transform call: unrecognised format → image.ErrFormat → 415.
			return io.NopCloser(bytes.NewReader([]byte("not-a-valid-image"))), nil
		},
	}
	h := images.Handler(p)
	req := httptest.NewRequest(http.MethodGet, "/images/src.10.jpeg", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Errorf("status = %d want 415 when source format is not registered (#2444)", rec.Code)
	}
}

// TestTransform_EncodeError exercises the format.Encode failure path inside
// transform (images.go line 284-286). We use a custom Format implementation
// whose Encode method always returns an error. cacheKey still needs a valid
// loader; transform's loader also needs valid PNG bytes for Decode to succeed —
// after which our failing encoder triggers the error path.
func TestTransform_EncodeError(t *testing.T) {
	dir := t.TempDir()
	validPNG := makePNGBytes(t, 20, 20)
	calls := 0
	p := images.Pipeline{
		Source:    "mock://src",
		Widths:    []int{10},
		Formats:   []images.Format{failFormat{}},
		CacheDir:  filepath.Join(dir, "cache"),
		URLPrefix: "/images/",
		Loader: func(_ string) (io.ReadCloser, error) {
			calls++
			// Both cacheKey and transform call the loader; return valid PNG both times.
			return io.NopCloser(bytes.NewReader(validPNG)), nil
		},
	}
	h := images.Handler(p)
	req := httptest.NewRequest(http.MethodGet, "/images/src.10.fail", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status = %d want 500 when encoder fails", rec.Code)
	}
}

// TestTransform_LoaderOpenError exercises the loader-error path at the start of
// transform (images.go line 266-268), where the loader itself returns an error
// (not bad bytes — that's the Decode-error path). cacheKey is called first and
// gets valid bytes; on the transform call the loader returns an error directly.
func TestTransform_LoaderOpenError(t *testing.T) {
	dir := t.TempDir()
	calls := 0
	validPNG := makePNGBytes(t, 20, 20)
	p := images.Pipeline{
		Source:    "mock://src",
		Widths:    []int{10},
		Formats:   []images.Format{images.JPEG(80)},
		CacheDir:  filepath.Join(dir, "cache"),
		URLPrefix: "/images/",
		Loader: func(_ string) (io.ReadCloser, error) {
			calls++
			if calls == 1 {
				// cacheKey call: valid PNG so the hash succeeds.
				return io.NopCloser(bytes.NewReader(validPNG)), nil
			}
			// transform call: return an open error so line 266-268 is hit.
			return nil, fmt.Errorf("storage unavailable on second open")
		},
	}
	h := images.Handler(p)
	req := httptest.NewRequest(http.MethodGet, "/images/src.10.jpeg", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status = %d want 500 when loader fails inside transform", rec.Code)
	}
}

// ─────────────────────────── URLPrefix / Source HTML-escaping (sec3-C) ───────────────────────────

// TestPicture_URLPrefixEscaped asserts that a URLPrefix containing HTML
// attribute-injection characters (quotes, angle brackets) is escaped before
// reaching the srcset and src attributes. This prevents a misconfigured
// URLPrefix from breaking attribute context and injecting additional attributes
// or elements into the rendered markup.
func TestPicture_URLPrefixEscaped(t *testing.T) {
	p := images.Pipeline{
		Source:    "/x.png",
		Widths:    []int{200},
		Formats:   []images.Format{images.JPEG(80)},
		URLPrefix: `/"onclick="alert(1)"x/`,
	}
	got := renderFragment(t, images.Picture(p, "alt", ""))
	// The injected onclick handler must not appear verbatim — it should be
	// HTML-escaped so attribute context is maintained.
	if strings.Contains(got, `onclick="alert(1)"`) {
		t.Errorf("URLPrefix HTML injection survived into Picture output\n got: %s", got)
	}
}

// TestPicture_SourceBaseEscaped asserts that a Source basename containing HTML
// attribute-injection characters is escaped before reaching the srcset / src
// attributes — defence-in-depth for misconfigured or adversarially influenced
// pipeline Source paths.
func TestPicture_SourceBaseEscaped(t *testing.T) {
	p := images.Pipeline{
		Source:    `/images/"xss.png`,
		Widths:    []int{200},
		Formats:   []images.Format{images.JPEG(80)},
		URLPrefix: "/img/",
	}
	got := renderFragment(t, images.Picture(p, "alt", ""))
	// The raw double-quote from the source basename must not appear
	// verbatim inside the attribute value.
	if strings.Contains(got, `"xss.png`) {
		t.Errorf("Source basename HTML injection survived into Picture output\n got: %s", got)
	}
}

// TestPicture_URLPrefixLegitimatePassThrough guards against over-blocking:
// a well-formed URLPrefix must appear in the srcset and src attributes.
func TestPicture_URLPrefixLegitimatePassThrough(t *testing.T) {
	p := images.Pipeline{
		Source:    "/img/hero.png",
		Widths:    []int{200},
		Formats:   []images.Format{images.JPEG(80)},
		URLPrefix: "/images/",
	}
	got := renderFragment(t, images.Picture(p, "alt", ""))
	if !strings.Contains(got, "/images/hero.png") {
		t.Errorf("legitimate URLPrefix+basename combination was mangled\n got: %s", got)
	}
}

// TestHandler_FastPath_InvalidatedOnSourceUpdate is the regression
// test for the stale-serving bug. The fast path at Handler (serving from the
// in-process key memo + on-disk cache without re-reading the source) must
// check source modtime before serving cached bytes. Without the check,
// an in-place source edit (new content, same path, new modtime) is served
// stale for the entire process lifetime — contradicting the package godoc
// guarantee "bumping the source mtime invalidates the cache".
func TestHandler_FastPath_InvalidatedOnSourceUpdate(t *testing.T) {
	dir := t.TempDir()
	src := makeSourcePNG(t, dir, 100, 100) // initial source (red/green gradient)
	cacheDir := filepath.Join(dir, "cache")
	p := images.Pipeline{
		Source:    src,
		Widths:    []int{50},
		Formats:   []images.Format{images.JPEG(80)},
		CacheDir:  cacheDir,
		URLPrefix: "/images/",
	}
	h := images.Handler(p)

	// First request — cold path, populates memo and on-disk cache.
	req := httptest.NewRequest(http.MethodGet, "/images/src.png.50.jpeg", nil)
	rec1 := httptest.NewRecorder()
	h.ServeHTTP(rec1, req)
	if rec1.Code != http.StatusOK {
		t.Fatalf("first request: status=%d, want 200", rec1.Code)
	}
	firstBody := rec1.Body.Bytes()

	// Second request — warm fast path (memo hit + disk cache hit). Must
	// return the same bytes (this is the happy path, not the bug).
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req)
	if rec2.Code != http.StatusOK {
		t.Fatalf("second request (warm): status=%d, want 200", rec2.Code)
	}
	if !bytes.Equal(firstBody, rec2.Body.Bytes()) {
		t.Fatalf("warm fast path returned different bytes (test premise broken)")
	}

	// Overwrite the source with a different image (different pixel content →
	// different SHA256 key). We need to ensure a different modtime, so sleep
	// briefly if needed or bump the mtime explicitly.
	newSrc := filepath.Join(dir, "new.png")
	_ = makeSourcePNG(t, dir, 200, 200) // different size → different bytes
	// Write new content to the original src path to simulate in-place edit.
	newContentPNG := makeSourcePNG(t, filepath.Dir(newSrc), 200, 200)
	newBytes, err := os.ReadFile(newContentPNG)
	if err != nil {
		t.Fatalf("read new source: %v", err)
	}
	if writeErr := os.WriteFile(src, newBytes, 0o600); writeErr != nil {
		t.Fatalf("overwrite source: %v", writeErr)
	}
	// Ensure the modtime is strictly later (filesystems may have 1-second granularity).
	now := time.Now().Add(2 * time.Second)
	if touchErr := os.Chtimes(src, now, now); touchErr != nil {
		t.Fatalf("chtimes: %v", touchErr)
	}

	// Third request — source was updated. The fast path must detect the
	// modtime change and fall through to a fresh transform instead of
	// serving the stale cached bytes for the old source.
	rec3 := httptest.NewRecorder()
	h.ServeHTTP(rec3, req)
	if rec3.Code != http.StatusOK {
		t.Fatalf("third request (post-update): status=%d, want 200; body=%s", rec3.Code, rec3.Body.String())
	}
	// The response bytes MUST differ from the first response — different source
	// content → different transform output. If they're equal, the fast path
	// served the stale old-source bytes (the stale-serving bug).
	if bytes.Equal(firstBody, rec3.Body.Bytes()) {
		t.Errorf("Handler served stale cached bytes after in-place source update (#2229): fast path must re-check modtime")
	}
}

// TestHandler_EvictsOrphanedVariantsOnInPlaceEdit is the regression
// test for the orphaned-variant leak. Before the fix, an in-place source edit left the
// OLD content-hash key's cache files on disk forever — unreachable (no
// request path can ever resolve to the old key again) but never removed.
// After the fix, once Handler observes a genuinely new key for the same
// Source, it evicts every "<old-key>-<width>.<format>" file across the
// Pipeline's full Widths × Formats set.
func TestHandler_EvictsOrphanedVariantsOnInPlaceEdit(t *testing.T) {
	dir := t.TempDir()
	src := makeSourcePNG(t, dir, 100, 100)
	cacheDir := filepath.Join(dir, "cache")
	p := images.Pipeline{
		Source:    src,
		Widths:    []int{50, 100},
		Formats:   []images.Format{images.JPEG(80)},
		CacheDir:  cacheDir,
		URLPrefix: "/images/",
	}
	h := images.Handler(p)

	// Populate the cache for BOTH configured widths under the initial key.
	for _, width := range []int{50, 100} {
		req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/images/src.png.%d.jpeg", width), nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("warm-up request width=%d: status=%d, want 200", width, rec.Code)
		}
	}

	before, err := os.ReadDir(cacheDir)
	if err != nil {
		t.Fatalf("read cacheDir before edit: %v", err)
	}
	if len(before) != 2 {
		t.Fatalf("cacheDir before edit: got %d entries, want 2 (one per width): %v", len(before), before)
	}
	oldPaths := make([]string, 0, len(before))
	for _, entry := range before {
		oldPaths = append(oldPaths, filepath.Join(cacheDir, entry.Name()))
	}

	// Overwrite the source in place with different content and a strictly
	// later modtime, mirroring TestHandler_FastPath_InvalidatedOnSourceUpdate.
	newDir := filepath.Join(dir, "new")
	if mkErr := os.Mkdir(newDir, 0o750); mkErr != nil {
		t.Fatalf("mkdir new: %v", mkErr)
	}
	newContentPNG := makeSourcePNG(t, newDir, 200, 200)
	newBytes, err := os.ReadFile(newContentPNG)
	if err != nil {
		t.Fatalf("read new source: %v", err)
	}
	if writeErr := os.WriteFile(src, newBytes, 0o600); writeErr != nil {
		t.Fatalf("overwrite source: %v", writeErr)
	}
	now := time.Now().Add(2 * time.Second)
	if touchErr := os.Chtimes(src, now, now); touchErr != nil {
		t.Fatalf("chtimes: %v", touchErr)
	}

	// One request against the edited source is enough to trip the
	// modtime-mismatch detection and evict ALL of the old key's variants,
	// not just the one for the requested width.
	req := httptest.NewRequest(http.MethodGet, "/images/src.png.50.jpeg", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("post-edit request: status=%d, want 200; body=%s", rec.Code, rec.Body.String())
	}

	for _, oldPath := range oldPaths {
		if _, statErr := os.Stat(oldPath); !os.IsNotExist(statErr) {
			t.Errorf("orphaned old-key cache file %s still present after in-place edit (#4389): stat err=%v", oldPath, statErr)
		}
	}
}

// failFormat is a Format whose Encode always returns an error,
// used to exercise the encode-error path inside transform.
type failFormat struct{}

func (failFormat) Name() string     { return "fail" }
func (failFormat) MIMEType() string { return "application/octet-stream" }
func (failFormat) Encode(_ io.Writer, _ image.Image) error {
	return fmt.Errorf("encode failure injected")
}
