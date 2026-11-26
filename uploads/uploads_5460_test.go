package uploads_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/uploads"
)

// #5460: an over-cap upload must answer 413 with a fixed "file too large"
// message instead of the generic 400 "could not read upload".
func TestHandler_OverCapUploadAnswers413(t *testing.T) {
	storage := &stubStorage{}
	h := uploads.NewHandler(storage, uploads.Opts{MaxBytes: 1 << 20})

	big := bytes.Repeat([]byte("a"), 2<<20)
	ct, mp := buildMultipart(t, "image", "x.png", "image/png", big)
	req := httptest.NewRequest(http.MethodPost, "/admin/uploads", mp)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413; body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "file too large (max 1 MB)") {
		t.Errorf("body = %s, want fixed 'file too large (max 1 MB)'", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "http: request body too large") {
		t.Errorf("body leaks raw MaxBytesError text: %s", rec.Body.String())
	}
	if n := len(storage.calls()); n != 0 {
		t.Errorf("storage called %d times for a rejected upload", n)
	}
}

// A within-cap malformed body keeps the generic 400.
func TestHandler_MalformedMultipartStays400(t *testing.T) {
	h := uploads.NewHandler(&stubStorage{}, uploads.Opts{MaxBytes: 1 << 20})
	req := httptest.NewRequest(http.MethodPost, "/admin/uploads", strings.NewReader("not multipart"))
	req.Header.Set("Content-Type", "multipart/form-data; boundary=xyz")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}
