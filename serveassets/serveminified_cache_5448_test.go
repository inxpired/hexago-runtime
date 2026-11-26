package serveassets_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/serveassets"
	"github.com/tdewolff/minify/v2"
	"github.com/tdewolff/minify/v2/css"
)

// TestServeMinified_CachesByModtimeAndSize_5448 pins that revalidations do
// not re-read/minify the file: with (modtime, size) unchanged the cached
// body is served even though the on-disk bytes differ, and a size or
// modtime change invalidates it.
func TestServeMinified_CachesByModtimeAndSize_5448(t *testing.T) {
	m := minify.New()
	m.AddFunc("text/css", css.Minify)
	p := filepath.Join(t.TempDir(), "a.css")
	h := serveassets.ServeMinified(m, "text/css", p)
	mt := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, mt, mt); err != nil {
			t.Fatal(err)
		}
	}
	get := func(inm string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/a.css", nil)
		if inm != "" {
			req.Header.Set("If-None-Match", inm)
		}
		h(rec, req)
		return rec
	}

	write("a { color: red; }")
	first := get("")
	etag := first.Header().Get("ETag")
	if first.Code != http.StatusOK || etag == "" || !strings.Contains(first.Body.String(), "color:red") {
		t.Fatalf("first = %d %q etag=%q", first.Code, first.Body.String(), etag)
	}

	// Same size + same mtime, different bytes: the cache key is unchanged,
	// so the original body/ETag are still served (no re-minify).
	write("a { color: blue;}")
	if rec := get(etag); rec.Code != http.StatusNotModified {
		t.Fatalf("revalidation = %d etag=%q/%q body=%q", rec.Code, etag, rec.Header().Get("ETag"), rec.Body.String())
	}

	// A size change invalidates the cache.
	write("a { color: green; margin: 0; }")
	rec := get(etag)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "green") || rec.Header().Get("ETag") == etag {
		t.Fatalf("after size change = %d etag=%q body=%q", rec.Code, rec.Header().Get("ETag"), rec.Body.String())
	}

	// A modtime change at identical size also invalidates it.
	etag2 := rec.Header().Get("ETag")
	if err := os.WriteFile(p, []byte("a { color: green; margin: 1; }"), 0o600); err != nil {
		t.Fatal(err)
	}
	mt = mt.Add(time.Hour)
	if err := os.Chtimes(p, mt, mt); err != nil {
		t.Fatal(err)
	}
	if rec := get(etag2); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "margin:1") {
		t.Fatalf("after modtime change = %d body=%q", rec.Code, rec.Body.String())
	}

	// A removed file is a 404, not a stale cached 200.
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if rec := get(""); rec.Code != http.StatusNotFound {
		t.Fatalf("removed file = %d, want 404", rec.Code)
	}
}
