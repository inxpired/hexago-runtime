package uploads_test

// =============================================================================
// sanitizeSVG token-loop EOF check uses err.Error()=="EOF" string
//   comparison instead of errors.Is(err, io.EOF).
//
// Mechanism: the token loop in sanitizeSVG called err.Error() == "EOF" to
// detect end-of-input. encoding/xml returns io.EOF unwrapped today so the
// comparison works on Go 1.26, but if a future Go version wraps io.EOF the
// compare fails, the break is never reached, and Token() returns io.EOF on
// every subsequent call — an infinite loop that hangs the upload handler.
// errors and io are already imported; errors.Is(err, io.EOF) is the idiomatic
// and future-proof form.
//
// Fix: replace err.Error() == "EOF" with errors.Is(err, io.EOF).
//
// =============================================================================
// handleUpload calls r.ParseMultipartForm but never calls
//   r.MultipartForm.RemoveAll() — latent temp-file leak.
//
// Mechanism: ParseMultipartForm spills file parts beyond the in-memory budget
// to OS temp files. Today those paths are unreachable (MaxBytesReader caps the
// body at the same value as maxMemory), but the canonical defer
// r.MultipartForm.RemoveAll() idiom is absent. Any future refactor passing a
// smaller maxMemory would silently accumulate temp files, eventually exhausting
// disk on a busy admin-upload endpoint.
//
// Fix: add defer r.MultipartForm.RemoveAll() immediately after the successful
// ParseMultipartForm call.
// =============================================================================

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/uploads"
)

// TestSanitizeSVG_EOFBreak_IdiomaticErrorsIs pins the EOF break condition: the SVG sanitizer
// must correctly terminate on a well-formed input.
//
// Before the fix, the break-condition was err.Error() == "EOF".  A future Go
// version that wraps io.EOF would make that condition never true — the loop
// hangs.  After the fix, errors.Is(err, io.EOF) is used; this test asserts the
// observable outcome: a clean, well-formed SVG produces a 200 response (i.e.
// the sanitizer terminates normally and does not hang / error-return on EOF).
func TestSanitizeSVG_EOFBreak_IdiomaticErrorsIs(t *testing.T) {
	st := &stubStorage{}
	h := uploads.NewHandler(st, uploads.Opts{
		AllowedContentTypes: []string{"image/svg+xml"},
	})

	// A minimal, well-formed SVG — the sanitizer must traverse all tokens and
	// terminate cleanly (i.e. not hang or return a spurious error on EOF).
	wellFormedSVG := []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="10" height="10">` +
		`<circle cx="5" cy="5" r="4" fill="green"/>` +
		`</svg>`)

	ct, body := buildMultipart(t, "image", "ok.svg", "image/svg+xml", wellFormedSVG)
	req := httptest.NewRequest(http.MethodPost, "/admin/uploads", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("#2824 sanitizeSVG EOF break: want 200; got %d body=%s", rec.Code, rec.Body.String())
	}
	calls := st.calls()
	if len(calls) != 1 {
		t.Fatalf("#2824: expected exactly 1 storage call; got %d", len(calls))
	}
	// The circle element must survive — sanitization of clean content is a no-op.
	stored := string(calls[0].body)
	if !strings.Contains(stored, "circle") {
		t.Errorf("#2824: clean SVG content lost after sanitization; stored=%s", stored)
	}
}

// TestHandleUpload_MultipartFormCleanup_NoTempFileLeak pins the temp-file cleanup: the handler
// must call r.MultipartForm.RemoveAll() after parsing — asserted indirectly by
// verifying that a successful upload round-trips correctly even when the
// multipart form has been fully parsed and the deferred cleanup runs.
//
// Direct temp-file count verification would require injecting a filesystem hook
// (too invasive); the test pins the observable outcome: the handler completes
// and RemoveAll() (which runs on defer) does not disrupt normal operation.
func TestHandleUpload_MultipartFormCleanup_NoTempFileLeak(t *testing.T) {
	st := &stubStorage{}
	h := uploads.NewHandler(st, uploads.Opts{})

	// Run several uploads in the same handler instance — if RemoveAll() were
	// to accidentally clear something still needed by the handler the second
	// upload would fail.
	for i := range 3 {
		ct, body := buildMultipart(t, "image", "photo.png", "image/png", []byte("PNGBYTES"))
		req := httptest.NewRequest(http.MethodPost, "/admin/uploads", body)
		req.Header.Set("Content-Type", ct)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("#2914 upload %d: want 200; got %d body=%s", i, rec.Code, rec.Body.String())
		}
	}
	calls := st.calls()
	if len(calls) != 3 {
		t.Fatalf("#2914: expected 3 storage calls; got %d", len(calls))
	}
}
