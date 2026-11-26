package httperr

// Direct unit tooth for captureWriter.Unwrap — the http.ResponseController
// traversal hook (#2198): it must return the exact embedded
// http.ResponseWriter, never a copy or a differently-wrapped value.

import (
	"net/http/httptest"
	"testing"
)

func TestCaptureWriter_Unwrap(t *testing.T) {
	rec := httptest.NewRecorder()
	cw := &captureWriter{ResponseWriter: rec}
	if got := cw.Unwrap(); got != rec {
		t.Errorf("Unwrap() returned a different ResponseWriter than the one embedded")
	}
}
