// Package images_test — regression tests for P2 batch-5 fixes.
package images_test

import (
	"bytes"
	"image"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/images"
)

// ─────────────────────── #2012 — global mutex not held across I/O ───────────────────────

// blockingResponseWriter is a ResponseWriter whose Write blocks until
// unblocked, simulating a slow TCP client whose send buffer is full.
type blockingResponseWriter struct {
	*httptest.ResponseRecorder
	unblock   <-chan struct{}
	started   chan<- struct{}
	startOnce sync.Once
}

func (b *blockingResponseWriter) Write(p []byte) (int, error) {
	b.startOnce.Do(func() { close(b.started) })
	select {
	case <-b.unblock:
	case <-time.After(5 * time.Second):
	}
	return b.ResponseRecorder.Write(p)
}

// TestHandler_ConcurrentRequestsNotSerialized asserts that two concurrent
// requests to the same handler can make forward progress simultaneously —
// i.e. the global mutex is NOT held across writeImage I/O.
//
// Design: Request A uses a blockingResponseWriter so its w.Write blocks
// while it holds the lock (the bug). While A is blocked, Request B is sent.
// If the mutex is held across writeImage, B cannot proceed at all. We assert
// that B completes successfully before A's write unblocks.
//
// This tests the writeImage serialization half of the bug. Transform
// serialization is also fixed (lock not held across transform) but harder
// to isolate from the writeImage path in a race-free way.
//
// RED before fix: A holds mu during writeImage → B blocks on mu.Lock()
// until A's write unblocks → B cannot make progress while A is blocked.
// The test detects this because B's response never arrives (it times out).
//
// After fix: mu is released before writeImage → B can acquire mu, hit the
// cache, and complete its writeImage independently of A.
//
// Closes #2012.
func TestHandler_ConcurrentRequestsNotSerialized(t *testing.T) {
	dir := t.TempDir()
	src := makeSourcePNG(t, dir, 20, 20)
	cacheDir := t.TempDir()

	p := images.Pipeline{
		Source:    src,
		Widths:    []int{10},
		Formats:   []images.Format{images.JPEG(80)},
		CacheDir:  cacheDir,
		URLPrefix: "/img/",
	}
	h := images.Handler(p)
	req := httptest.NewRequest(http.MethodGet, "/img/src.png.10.jpeg", nil)

	// Warm the cache so the second request hits the fast cache-read path.
	warm := httptest.NewRecorder()
	h.ServeHTTP(warm, req)
	if warm.Code != http.StatusOK {
		t.Fatalf("cache warm failed: %d", warm.Code)
	}

	// Request A: uses a blocking writer that holds during w.Write.
	unblockA := make(chan struct{})
	aStarted := make(chan struct{})
	aRec := httptest.NewRecorder()
	bw := &blockingResponseWriter{
		ResponseRecorder: aRec,
		unblock:          unblockA,
		started:          aStarted,
	}

	var aWg sync.WaitGroup
	aWg.Go(func() {
		h.ServeHTTP(bw, req)
	})

	// Wait until A has entered w.Write (it now holds the lock if bug is present).
	select {
	case <-aStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("request A never started writing — test setup failure")
	}

	// While A is blocked in w.Write, serve Request B. If the lock is held
	// during writeImage, B will block indefinitely; the channel receive times out.
	bDone := make(chan int, 1)
	go func() {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		bDone <- rec.Code
	}()

	select {
	case code := <-bDone:
		if code != http.StatusOK {
			t.Errorf("request B (concurrent cache hit): status = %d, want 200", code)
		}
	case <-time.After(5 * time.Second):
		t.Error("request B timed out — it appears to be serialized behind request A's writeImage " +
			"(global mutex held across w.Write)")
	}

	// Unblock A so the goroutine can exit cleanly.
	close(unblockA)
	aWg.Wait()
}

// ─────────────────────── #2013 — Picture fallback uses largest width ───────────────────────

// TestPicture_FallbackUsesLargestWidth asserts that the fallback <img> src
// uses the numerically largest width, not the last element of the Widths
// slice. A descending Widths slice (e.g. {1200, 800, 400}) must produce a
// fallback pointing at 1200, not 400.
//
// RED before fix: `largest := p.Widths[len(p.Widths)-1]` returns 400 for
// {1200, 800, 400}; the fallback would incorrectly point at 400.
//
// Closes #2013.
func TestPicture_FallbackUsesLargestWidth(t *testing.T) {
	// Descending order: last element (400) is NOT the largest (1200).
	p := images.Pipeline{
		Source:    "/img/hero.png",
		Widths:    []int{1200, 800, 400},
		Formats:   []images.Format{images.JPEG(80)},
		URLPrefix: "/images/",
	}
	got := renderFragment(t, images.Picture(p, "alt", ""))

	// The fallback <img src="..."> must point at the LARGEST width (1200).
	if !strings.Contains(got, "hero.png.1200.jpeg") {
		t.Errorf("fallback img does not use largest width (1200):\n got: %s", got)
	}

	// Parse the <img src="..."> value and verify it does NOT use width 400.
	_, afterSrc, foundSrc := strings.Cut(got, `<img src="`)
	if !foundSrc {
		t.Fatalf("no <img src= found: %s", got)
	}
	srcVal, _, foundEnd := strings.Cut(afterSrc, `"`)
	if !foundEnd {
		t.Fatalf("malformed img src in: %s", afterSrc)
	}
	if strings.Contains(srcVal, ".400.") {
		t.Errorf("fallback img src points at width 400 (smallest), want largest (1200):\n src=%q\n full: %s", srcVal, got)
	}
}

// TestPicture_FallbackUsesLargestWidth_Ascending confirms ascending order
// still works (last element == largest; no regression for the common case).
func TestPicture_FallbackUsesLargestWidth_Ascending(t *testing.T) {
	p := images.Pipeline{
		Source:    "/img/photo.png",
		Widths:    []int{400, 800, 1200},
		Formats:   []images.Format{images.JPEG(80)},
		URLPrefix: "/images/",
	}
	got := renderFragment(t, images.Picture(p, "alt", ""))
	if !strings.Contains(got, "photo.png.1200.jpeg") {
		t.Errorf("ascending widths: fallback must use 1200:\n got: %s", got)
	}
}

// ─────────────────────── #2014 — MIMEType / Name escaped in Picture ───────────────────────

// maliciousFormat is a Format whose MIMEType and Name return strings
// containing HTML injection payloads, used to verify escaping is applied.
type maliciousFormat struct{}

func (maliciousFormat) Name() string     { return `jpeg" onload="alert(1)` }
func (maliciousFormat) MIMEType() string { return `image/jpeg"><script>bad()` }
func (maliciousFormat) Encode(w io.Writer, _ image.Image) error {
	_, err := w.Write([]byte("fake"))
	return err
}

// TestPicture_MIMETypeAndNameAreEscaped asserts that Format.MIMEType() and
// Format.Name() values are HTML-attribute-escaped before being written into
// the <source type="…"> and srcset/src "….<name>" attributes. An unescaped
// value allows a custom Format implementation to inject into the surrounding
// HTML attribute context.
//
// RED before fix: raw strings are written with b.WriteString(f.MIMEType())
// and b.WriteString(f.Name()), so injected payloads survive verbatim.
//
// Closes #2014.
func TestPicture_MIMETypeAndNameAreEscaped(t *testing.T) {
	p := images.Pipeline{
		Source:    "/img/test.png",
		Widths:    []int{400},
		Formats:   []images.Format{maliciousFormat{}},
		URLPrefix: "/images/",
	}
	got := renderFragment(t, images.Picture(p, "alt", ""))

	if strings.Contains(got, `onload="alert(1)`) {
		t.Errorf("Format.Name() injection payload survived into Picture output:\n got: %s", got)
	}
	if strings.Contains(got, `<script>bad()`) {
		t.Errorf("Format.MIMEType() injection payload survived into Picture output:\n got: %s", got)
	}
}

// TestPicture_LegitimateFormatNotMangled guards against over-escaping:
// well-formed MIME type and name must reach the output intact (no spurious
// escaping of safe characters).
func TestPicture_LegitimateFormatNotMangled(t *testing.T) {
	p := images.Pipeline{
		Source:    "/img/photo.png",
		Widths:    []int{400},
		Formats:   []images.Format{images.JPEG(80)},
		URLPrefix: "/images/",
	}
	got := renderFragment(t, images.Picture(p, "alt", ""))
	if !strings.Contains(got, `type="image/jpeg"`) {
		t.Errorf("legitimate MIMEType was mangled:\n got: %s", got)
	}
	if !strings.Contains(got, `.jpeg`) {
		t.Errorf("legitimate format Name was mangled:\n got: %s", got)
	}
}

// ─────────────────────── #2015 — empty CacheDir read guard ───────────────────────

// TestHandler_EmptyCacheDirNoRelativeRead asserts that Handler does NOT
// attempt an os.ReadFile on a relative path when CacheDir is empty.
//
// When CacheDir is "", filepath.Join("", name) yields a relative path.
// Without the read guard, Handler issues os.ReadFile(name) from the process
// working directory — a file matching the cache key pattern that exists in cwd
// would be served with image MIME + 1-year immutable Cache-Control headers,
// even though caching is disabled (CacheDir="").
//
// Design: we change cwd to a temp directory, plant a JPEG-named sentinel file
// there with distinctive bytes that differ from a real transform, then issue a
// request with CacheDir="". If the read guard is absent the sentinel is served
// (Content-Length matches the sentinel); if the guard is present the transform
// loader is called and the response differs from the sentinel.
//
// We derive the cache-key filename via a first request with a real CacheDir
// (which writes the file), then copy that file to the cwd-based temp dir.
//
// RED before fix: os.ReadFile(name) reads the sentinel; loader is never called.
//
// Closes #2015.
func TestHandler_EmptyCacheDirNoRelativeRead(t *testing.T) {
	// Step 1: run with a real CacheDir to discover the cache filename.
	realCacheDir := t.TempDir()
	srcDir := t.TempDir()
	src := makeSourcePNG(t, srcDir, 20, 20)

	primeP := images.Pipeline{
		Source:    src,
		Widths:    []int{10},
		Formats:   []images.Format{images.JPEG(80)},
		CacheDir:  realCacheDir,
		URLPrefix: "/img/",
	}
	primeH := images.Handler(primeP)
	req := httptest.NewRequest(http.MethodGet, "/img/src.png.10.jpeg", nil)
	primeRec := httptest.NewRecorder()
	primeH.ServeHTTP(primeRec, req)
	if primeRec.Code != http.StatusOK {
		t.Fatalf("prime request failed: %d", primeRec.Code)
	}

	// Find the cache file written by the prime request.
	entries, err := filepath.Glob(filepath.Join(realCacheDir, "*-10.jpeg"))
	if err != nil || len(entries) == 0 {
		t.Fatalf("no cache file found after prime request: err=%v entries=%v", err, entries)
	}
	cacheFile := entries[0]
	cacheFileName := filepath.Base(cacheFile) // e.g. "abcd1234abcd1234-10.jpeg"

	// Step 2: change cwd to a fresh temp dir and plant the sentinel there.
	sentinelDir := t.TempDir()
	const sentinel = "SENTINEL_CACHE_POISON_BYTES"

	if err := writeFile(filepath.Join(sentinelDir, cacheFileName), []byte(sentinel)); err != nil {
		t.Fatalf("write sentinel: %v", err)
	}

	orig, err := filepath.Abs(".")
	if err != nil {
		t.Fatalf("abs cwd: %v", err)
	}
	if err := os.Chdir(sentinelDir); err != nil {
		t.Skipf("cannot chdir in test environment: %v", err)
	}
	t.Cleanup(func() { _ = os.Chdir(orig) })

	// Read the actual source file bytes so the custom loader returns the same
	// bytes as the filesystem loader — this ensures cacheKey computes the same
	// key, meaning the relative path we plant in cwd is the one the handler tries.
	srcBytes, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("read src: %v", err)
	}

	// Step 3: issue a request with CacheDir="".
	var loaderCalled atomic.Bool

	testP := images.Pipeline{
		Source:    src, // same source → same cache key → same filename
		Widths:    []int{10},
		Formats:   []images.Format{images.JPEG(80)},
		CacheDir:  "", // disabled — should NOT read from cwd
		URLPrefix: "/img/",
		Loader: func(_ string) (io.ReadCloser, error) {
			loaderCalled.Store(true)
			return io.NopCloser(bytes.NewReader(srcBytes)), nil
		},
	}
	testH := images.Handler(testP)
	testRec := httptest.NewRecorder()
	testH.ServeHTTP(testRec, req)

	if testRec.Code != http.StatusOK {
		t.Fatalf("status = %d want 200", testRec.Code)
	}

	// With the bug: loader is never called (sentinel served).
	// With the fix: loader IS called (transform ran).
	if !loaderCalled.Load() {
		t.Error("loader was not called with CacheDir='' — the handler may have read " +
			"the sentinel file from cwd via a relative os.ReadFile, bypassing the transform")
	}

	// Additionally: the response must NOT be the sentinel bytes.
	body := testRec.Body.String()
	if strings.Contains(body, sentinel) {
		t.Errorf("response body contains sentinel bytes — the relative-path os.ReadFile served the sentinel file:\n body (first 64 bytes): %q", body[:min(64, len(body))])
	}
}

func writeFile(name string, data []byte) error {
	return os.WriteFile(name, data, 0o600)
}
