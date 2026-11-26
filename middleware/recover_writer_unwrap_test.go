package middleware

// Direct unit tooth for recoverWriter.Unwrap — the http.ResponseController
// traversal hook: it must return the exact embedded http.ResponseWriter.

import (
	"net/http/httptest"
	"testing"
)

func TestRecoverWriter_Unwrap(t *testing.T) {
	rec := httptest.NewRecorder()
	rw := &recoverWriter{ResponseWriter: rec}
	if got := rw.Unwrap(); got != rec {
		t.Error("Unwrap() returned a different ResponseWriter than the one embedded")
	}
}
