package images

import (
	"bytes"
	"image/color"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

// Regression tests for issue #5434: the variant cache was written in place
// with os.WriteFile and any readable file (including zero-byte or truncated)
// was served as a hit forever. Writes are now temp-file + rename, and an
// empty cache file is a miss.

func srcFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "src.png")
	if err := os.WriteFile(path, solidPNG(t, 40, 30, color.RGBA{R: 5, G: 90, B: 200, A: 255}), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestHandler_EmptyCacheFileIsMiss_5434(t *testing.T) {
	cache := filepath.Join(t.TempDir(), "cache")
	p := Pipeline{Source: srcFile(t), Widths: []int{16}, Formats: []Format{JPEG(80)}, CacheDir: cache, URLPrefix: "/images/"}
	h := Handler(p)
	want := get(h, "/images/src.16.jpeg")
	if want.Code != http.StatusOK || want.Body.Len() == 0 {
		t.Fatalf("seed request: status %d len %d", want.Code, want.Body.Len())
	}
	files, _ := filepath.Glob(filepath.Join(cache, "*-16.jpeg"))
	if len(files) != 1 {
		t.Fatalf("cache files = %v, want exactly one variant", files)
	}
	// Simulate a crashed/partial write: zero-byte variant on disk. A fresh
	// handler (cold key memo) and the warm one (memo fast path) must both
	// treat it as a miss and repair it.
	for name, hh := range map[string]http.Handler{"warm": h, "cold": Handler(p)} {
		if err := os.WriteFile(files[0], nil, 0o600); err != nil {
			t.Fatal(err)
		}
		got := get(hh, "/images/src.16.jpeg")
		if got.Code != http.StatusOK || !bytes.Equal(got.Body.Bytes(), want.Body.Bytes()) {
			t.Errorf("%s: status %d, body len %d (want %d): empty cache file was served as a hit", name, got.Code, got.Body.Len(), want.Body.Len())
		}
		if fi, err := os.Stat(files[0]); err != nil || fi.Size() == 0 {
			t.Errorf("%s: empty cache file was not repaired (stat %v, err %v)", name, fi, err)
		}
	}
}

func TestHandler_CacheWriteLeavesNoTempFiles_5434(t *testing.T) {
	cache := filepath.Join(t.TempDir(), "cache")
	p := Pipeline{Source: srcFile(t), Widths: []int{8, 16}, Formats: []Format{JPEG(80)}, CacheDir: cache, URLPrefix: "/images/"}
	h := Handler(p)
	for _, path := range []string{"/images/src.8.jpeg", "/images/src.16.jpeg"} {
		if rec := get(h, path); rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d", path, rec.Code)
		}
	}
	tmp, _ := filepath.Glob(filepath.Join(cache, ".tmp-*"))
	if len(tmp) != 0 {
		t.Errorf("leftover temp files: %v", tmp)
	}
	entries, _ := os.ReadDir(cache)
	if len(entries) != 2 {
		t.Errorf("cache entries = %d, want 2", len(entries))
	}
}

func TestWriteFileAtomic_FailureLeavesNothing_5434(t *testing.T) {
	dir := t.TempDir()
	// Rename onto an existing non-empty directory fails.
	target := filepath.Join(dir, "target")
	if err := os.MkdirAll(filepath.Join(target, "child"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomic(target, []byte("data")); err == nil {
		t.Fatal("expected rename onto a directory to fail")
	}
	tmp, _ := filepath.Glob(filepath.Join(dir, ".tmp-*"))
	if len(tmp) != 0 {
		t.Errorf("temp file not cleaned up after failure: %v", tmp)
	}
	// Missing parent dir: error, no panic.
	if err := writeFileAtomic(filepath.Join(dir, "nope", "x"), []byte("d")); err == nil {
		t.Error("expected error for missing parent directory")
	}
	// Success path writes complete content with 0600.
	ok := filepath.Join(dir, "ok.bin")
	if err := writeFileAtomic(ok, []byte("hello")); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(ok); string(b) != "hello" {
		t.Errorf("content = %q", b)
	}
	if fi, _ := os.Stat(ok); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, want 0600", fi.Mode().Perm())
	}
}
