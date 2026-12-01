package httperr_test

// Regression tests for JSONErrors where its flush reporting (#5931) meets its
// status handling (#5933): a flush that did not happen commits nothing, and a
// pending replacement is written before a flush is attempted.

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/inxpired/hexago-runtime/httperr"
)

// A response that could not be flushed is still undecided: the status that
// follows is the final one, and a 404 is still rewritten.
func TestJSONErrors_FailedFlushCommitsNothing_5933(t *testing.T) {
	var flushErr error
	h := httperr.JSONErrors(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		flushErr = http.NewResponseController(w).Flush()
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, "handler bytes")
	}))
	rec := httptest.NewRecorder()
	// The embedded interface promotes no Flush and no Unwrap.
	h.ServeHTTP(struct{ http.ResponseWriter }{rec}, httptest.NewRequest(http.MethodGet, "/", nil))

	if !errors.Is(flushErr, http.ErrNotSupported) {
		t.Errorf("flush error = %v, want http.ErrNotSupported", flushErr)
	}
	if rec.Code != http.StatusNotFound || rec.Body.String() != notFoundReplacement {
		t.Errorf("response = %d %q, want 404 %q", rec.Code, rec.Body.String(), notFoundReplacement)
	}
}

// unwrapOnly offers a Flusher only through Unwrap.
type unwrapOnly struct{ inner http.ResponseWriter }

func (u unwrapOnly) Header() http.Header         { return u.inner.Header() }
func (u unwrapOnly) Write(b []byte) (int, error) { return u.inner.Write(b) }
func (u unwrapOnly) WriteHeader(code int)        { u.inner.WriteHeader(code) }
func (u unwrapOnly) Unwrap() http.ResponseWriter { return u.inner }

// A flush that reaches the writer only through Unwrap sends the replacement
// first, so no implicit 200 goes out and no JSON follows a streamed body.
func TestJSONErrors_FlushThroughUnwrap_5933(t *testing.T) {
	cases := []struct {
		name       string
		first      int // status written before the flush; 0 for none
		wantStatus int
		wantBody   string
	}{
		{name: "404 then Flush", first: http.StatusNotFound, wantStatus: http.StatusNotFound, wantBody: notFoundReplacement},
		{name: "Flush then 404", wantStatus: http.StatusOK, wantBody: "stream"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := httperr.JSONErrors(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.first != 0 {
					w.WriteHeader(tc.first)
				}
				w.(http.Flusher).Flush()
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, "stream")
			}))
			rec := httptest.NewRecorder()
			h.ServeHTTP(unwrapOnly{rec}, httptest.NewRequest(http.MethodGet, "/", nil))

			if !rec.Flushed {
				t.Error("the underlying writer was not flushed")
			}
			if rec.Code != tc.wantStatus || rec.Body.String() != tc.wantBody {
				t.Errorf("response = %d %q, want %d %q", rec.Code, rec.Body.String(), tc.wantStatus, tc.wantBody)
			}
		})
	}
}
