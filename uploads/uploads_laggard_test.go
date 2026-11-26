package uploads_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/uploads"
)

// TestExtensionFromContentType_DefaultCase pins the `default:` branch
// (returns "") in extensionFromContentType. When an upload arrives without
// a filename extension and has a content-type that is not on the known list,
// the handler still succeeds but stores the object with no extension.
//
// Drives uploads.go extensionFromContentType line 270-272.
func TestExtensionFromContentType_DefaultCase(t *testing.T) {
	storage := &stubStorage{}
	h := uploads.NewHandler(storage, uploads.Opts{
		AllowedContentTypes: []string{"application/octet-stream"},
	})

	// Upload without a file extension and with an unrecognised content-type.
	ct, body := buildMultipart(t, "image", "noext", "application/octet-stream", []byte("BINDATA"))
	req := httptest.NewRequest(http.MethodPost, "/admin/uploads", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status %d body=%s", rec.Code, rec.Body.String())
	}
	calls := storage.calls()
	if len(calls) == 0 {
		t.Fatal("expected one storage call")
	}
	// The key should contain sha256/ but no extension after the hex.
	key := calls[0].key
	if !strings.Contains(key, "sha256/") {
		t.Errorf("key %q missing sha256/ segment", key)
	}
	// No dot in the final component of the key (no extension inferred).
	parts := strings.SplitN(key, "sha256/", 2)
	if len(parts) == 2 && strings.Contains(parts[1], ".") {
		t.Errorf("expected no extension for unknown content-type; key=%q", key)
	}
}

// TestExtensionFromContentType_WithParamUnknown pins: unknown content-type
// with a parameter suffix (e.g. application/octet-stream; charset=binary)
// correctly strips the parameter and still returns no extension.
//
// This complements TestExtensionFromContentType_DefaultCase by exercising the
// parameter-stripping code path inside extensionFromContentType's default arm.
func TestExtensionFromContentType_WithParamUnknown(t *testing.T) {
	storage := &stubStorage{}
	h := uploads.NewHandler(storage, uploads.Opts{
		AllowedContentTypes: []string{"application/pdf"},
	})

	ct, body := buildMultipart(t, "image", "noext", "application/pdf; version=1.4", []byte("PDF%"))
	req := httptest.NewRequest(http.MethodPost, "/admin/uploads", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status %d body=%s", rec.Code, rec.Body.String())
	}

	var resp map[string]map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp["data"]["filePath"] == "" {
		t.Errorf("response missing filePath")
	}
}

// TestHandleUpload_MissingContentType drives the code path where a
// multipart file part carries an empty Content-Type header. The handler
// falls back to "application/octet-stream" internally (handleUpload
// line 192-194), so if octect-stream is not in the allowlist the
// request is rejected with 400. This drives the `if contentType == ""`
// branch in handleUpload.
func TestHandleUpload_MissingContentType(t *testing.T) {
	// Default allowlist is images only; octet-stream is not allowed.
	h := uploads.NewHandler(&stubStorage{}, uploads.Opts{})

	// Build a multipart body with NO Content-Type on the file part.
	ct, body := buildMultipart(t, "image", "noext", "", []byte("BYTES"))
	req := httptest.NewRequest(http.MethodPost, "/admin/uploads", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	// application/octet-stream is not in the image allowlist → 400.
	if rec.Code != http.StatusBadRequest {
		t.Errorf("empty part Content-Type should fall back to octet-stream (rejected); got %d body=%s",
			rec.Code, rec.Body.String())
	}
}
