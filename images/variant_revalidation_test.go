package images_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/images"
)

// A variant URL does not change with the bytes behind it, so a variant is
// served for revalidation with a strong ETag, never as immutable
// (issue #5920).

func TestHandler_VariantRevalidatesUnderStableURL(t *testing.T) {
	for _, mode := range []string{"disk cache", "no cache"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			src := makeSourcePNG(t, dir, 100, 80)
			p := images.Pipeline{
				Source:    src,
				Widths:    []int{50},
				Formats:   []images.Format{images.JPEG(80)},
				URLPrefix: "/images/",
			}
			if mode == "disk cache" {
				p.CacheDir = filepath.Join(dir, "cache")
			}
			h := images.Handler(p)
			do := func(h http.Handler, method, ifNoneMatch string) *httptest.ResponseRecorder {
				req := httptest.NewRequest(method, "/images/src.png.50.jpeg", nil)
				if ifNoneMatch != "" {
					req.Header.Set("If-None-Match", ifNoneMatch)
				}
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				return rec
			}

			first := do(h, http.MethodGet, "")
			etag := first.Header().Get("ETag")
			if first.Code != http.StatusOK || first.Body.Len() == 0 {
				t.Fatalf("first: status %d, %d bytes", first.Code, first.Body.Len())
			}
			if len(etag) < 3 || !strings.HasPrefix(etag, `"`) || !strings.HasSuffix(etag, `"`) {
				t.Fatalf("first: ETag %q, want a quoted strong validator", etag)
			}

			// The warm handler and a fresh one (cold key memo) cover every
			// path that serves a variant: transform, memo hit and disk hit.
			for name, hh := range map[string]http.Handler{"warm": h, "fresh": images.Handler(p)} {
				full := do(hh, http.MethodGet, "")
				if got := full.Header().Get("Cache-Control"); got != "public, max-age=0, must-revalidate" {
					t.Errorf("%s: Cache-Control = %q", name, got)
				}
				if full.Header().Get("ETag") != etag || !bytes.Equal(full.Body.Bytes(), first.Body.Bytes()) {
					t.Errorf("%s: ETag %q or body differs from the first response", name, full.Header().Get("ETag"))
				}
				cond := do(hh, http.MethodGet, etag)
				if cond.Code != http.StatusNotModified || cond.Body.Len() != 0 || cond.Header().Get("ETag") != etag {
					t.Errorf("%s: conditional GET: status %d, %d bytes, ETag %q; want an empty 304 with %q",
						name, cond.Code, cond.Body.Len(), cond.Header().Get("ETag"), etag)
				}
			}

			head := do(h, http.MethodHead, "")
			if head.Code != http.StatusOK || head.Body.Len() != 0 || head.Header().Get("Content-Length") != strconv.Itoa(first.Body.Len()) {
				t.Errorf("HEAD: status %d, %d body bytes, Content-Length %q; want 200, 0, %d",
					head.Code, head.Body.Len(), head.Header().Get("Content-Length"), first.Body.Len())
			}

			// Edit the source in place: the old validator must stop matching.
			makeSourcePNG(t, dir, 200, 80)
			later := time.Now().Add(2 * time.Second)
			if err := os.Chtimes(src, later, later); err != nil {
				t.Fatal(err)
			}
			edited := do(h, http.MethodGet, etag)
			if edited.Code != http.StatusOK {
				t.Fatalf("after the edit: status %d, want 200 with the new bytes", edited.Code)
			}
			if bytes.Equal(edited.Body.Bytes(), first.Body.Bytes()) {
				t.Error("after the edit: the body is still the old variant")
			}
			if got := edited.Header().Get("ETag"); got == "" || got == etag {
				t.Errorf("after the edit: ETag = %q, want a new one (old %q)", got, etag)
			}
		})
	}
}
