package httperr

// Regression tests for issue #3997.
//
// Mechanism: JSONErrors wraps the ResponseWriter in *captureWriter, which
// defined WriteHeader/Unwrap/Write/finalize but no Flush. Go does not
// promote Flush from the embedded http.ResponseWriter field through a
// type assertion once the wrapper shadows enough of the interface — the
// same class of bug statusWriter/recoverWriter had before #2960.
// streaming.Shell gates on `w.(http.Flusher)` and returns
// ErrNoFlusher on failure, so every SSE handler behind the generated
// REST stack's default `mw(httperr.JSONErrors(restMux))` wiring silently
// lost streaming support.

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// flushRecorder wraps httptest.ResponseRecorder and additionally
// implements http.Flusher, recording whether Flush was called — the
// ResponseRecorder itself does not implement http.Flusher.
type flushRecorder struct {
	*httptest.ResponseRecorder
	flushed bool
}

func (f *flushRecorder) Flush() { f.flushed = true }

// TestCaptureWriter_SatisfiesHTTPFlusher_3997 is the direct unit-level
// regression test: captureWriter must not erase the http.Flusher
// interface of the writer it wraps.
//
// RED before fix: w.(http.Flusher) fails (ok == false).
// GREEN after fix: the assertion succeeds and Flush forwards to the
// embedded ResponseWriter.
func TestCaptureWriter_SatisfiesHTTPFlusher_3997(t *testing.T) {
	inner := &flushRecorder{ResponseRecorder: httptest.NewRecorder()}
	cw := &captureWriter{ResponseWriter: inner}

	f, ok := any(cw).(http.Flusher)
	if !ok {
		t.Fatal("captureWriter must satisfy http.Flusher (#3997): SSE/streaming handlers behind httperr.JSONErrors get ErrNoFlusher without this")
	}
	f.Flush()
	if !inner.flushed {
		t.Error("captureWriter.Flush must forward to the underlying Flusher (#3997)")
	}
}

// TestCaptureWriter_FlushNoopOnNonFlusherInner ensures that when the
// embedded ResponseWriter does not implement http.Flusher, captureWriter's
// Flush is a safe no-op rather than a panic — some test recorders and
// exotic middleware do not implement Flusher.
func TestCaptureWriter_FlushNoopOnNonFlusherInner(t *testing.T) {
	type plainWriter struct{ http.ResponseWriter }
	cw := &captureWriter{ResponseWriter: plainWriter{httptest.NewRecorder()}}

	defer func() {
		if r := recover(); r != nil {
			t.Errorf("captureWriter.Flush on non-Flusher inner panicked: %v", r)
		}
	}()
	cw.Flush() // must not panic
}
