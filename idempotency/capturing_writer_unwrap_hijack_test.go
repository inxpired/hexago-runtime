package idempotency

// Direct unit teeth for capturingResponseWriter.Unwrap and .Hijack: Unwrap
// must return the exact embedded http.ResponseWriter (the
// http.ResponseController traversal contract); Hijack must forward to the
// embedded writer when it implements http.Hijacker, and otherwise report
// http.ErrNotSupported rather than panicking.

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCapturingResponseWriter_Unwrap(t *testing.T) {
	rec := httptest.NewRecorder()
	c := &capturingResponseWriter{ResponseWriter: rec}
	if got := c.Unwrap(); got != rec {
		t.Error("Unwrap() returned a different ResponseWriter than the one embedded")
	}
}

func TestCapturingResponseWriter_Hijack_NotSupported(t *testing.T) {
	// httptest.NewRecorder() does not implement http.Hijacker.
	rec := httptest.NewRecorder()
	c := &capturingResponseWriter{ResponseWriter: rec}
	_, _, err := c.Hijack()
	if !errors.Is(err, http.ErrNotSupported) {
		t.Errorf("got err=%v, want http.ErrNotSupported", err)
	}
}
