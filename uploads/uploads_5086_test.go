package uploads_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/htmx"
	"github.com/inxpired/hexago-runtime/uploads"
)

// #5086: the generated htmx muxes sit behind htmx.MaxBodyBytesMiddleware
// (default 1 MiB). The upload route must get its OWN cap (Opts.MaxBytes), while
// every other route on the same mux keeps the global cap.
func newCappedMux(t *testing.T) (http.Handler, *stubStorage) {
	t.Helper()
	storage := &stubStorage{}
	mux := http.NewServeMux()
	uploads.NewHandler(storage, uploads.Opts{MaxBytes: 4 << 20}).RegisterRoutes(mux, "/admin")
	mux.HandleFunc("POST /plain", func(w http.ResponseWriter, r *http.Request) {
		var buf bytes.Buffer
		if _, err := buf.ReadFrom(r.Body); err != nil {
			http.Error(w, "too large", http.StatusRequestEntityTooLarge)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	return htmx.MaxBodyBytesMiddleware(1 << 20)(mux), storage
}

func TestUploadRoute_ExemptFromGlobalBodyCap(t *testing.T) {
	t.Parallel()
	h, storage := newCappedMux(t)
	ct, mp := buildMultipart(t, "image", "x.png", "image/png", bytes.Repeat([]byte("a"), 2<<20))
	req := httptest.NewRequest(http.MethodPost, "/admin/uploads", mp)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK && rec.Code != http.StatusCreated {
		t.Fatalf("2 MiB upload through a 1 MiB global cap: status = %d, want 2xx; body=%s", rec.Code, rec.Body.String())
	}
	if n := len(storage.calls()); n != 1 {
		t.Errorf("storage calls = %d, want 1", n)
	}
}

func TestUploadRoute_RejectsBeyondItsOwnCap(t *testing.T) {
	t.Parallel()
	h, storage := newCappedMux(t)
	ct, mp := buildMultipart(t, "image", "x.png", "image/png", bytes.Repeat([]byte("a"), 5<<20))
	req := httptest.NewRequest(http.MethodPost, "/admin/uploads", mp)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("5 MiB upload over a 4 MiB route cap: status = %d, want 413; body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "file too large (max 4 MB)") {
		t.Errorf("body = %s, want fixed 'file too large (max 4 MB)'", rec.Body.String())
	}
	if n := len(storage.calls()); n != 0 {
		t.Errorf("storage called %d times for a rejected upload", n)
	}
}

func TestNonUploadRoute_KeepsGlobalCap(t *testing.T) {
	t.Parallel()
	h, _ := newCappedMux(t)
	req := httptest.NewRequest(http.MethodPost, "/plain", bytes.NewReader(bytes.Repeat([]byte("a"), 2<<20)))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("2 MiB on a non-upload route: status = %d, want 413", rec.Code)
	}
	small := httptest.NewRequest(http.MethodPost, "/plain", strings.NewReader("ok"))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, small)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("positive control: small body status = %d, want 204", rec.Code)
	}
}

// An upload that raised its own cap must not leak that cap to a later request
// on another route (the tracker is per request).
func TestUploadRoute_RaiseDoesNotLeakAcrossRequests(t *testing.T) {
	t.Parallel()
	h, _ := newCappedMux(t)
	ct, mp := buildMultipart(t, "image", "x.png", "image/png", bytes.Repeat([]byte("a"), 2<<20))
	up := httptest.NewRequest(http.MethodPost, "/admin/uploads", mp)
	up.Header.Set("Content-Type", ct)
	h.ServeHTTP(httptest.NewRecorder(), up)
	req := httptest.NewRequest(http.MethodPost, "/plain", bytes.NewReader(bytes.Repeat([]byte("a"), 2<<20)))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", rec.Code)
	}
}
