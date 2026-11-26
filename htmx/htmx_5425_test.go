package htmx_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/inxpired/hexago-runtime/htmx"
)

// readBodyThroughLimit runs body through MaxBodyBytesMiddleware(limit) and
// returns what the downstream handler read, its read error, and whether
// BodyLimitExceeded reported over-limit.
func readBodyThroughLimit(t *testing.T, limit int64, body io.Reader) (got []byte, exceeded bool, readErr error) {
	t.Helper()
	h := htmx.MaxBodyBytesMiddleware(limit)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got, readErr = io.ReadAll(r.Body)
		exceeded = htmx.BodyLimitExceeded(r.Context())
	}))
	req := httptest.NewRequest("POST", "/x", body).WithContext(context.Background())
	h.ServeHTTP(httptest.NewRecorder(), req)
	return got, exceeded, readErr
}

// TestBodyLimitTracker_ExactLimitIsNotExceeded guards #5425: a body of exactly
// limit bytes, delivered one byte per Read (the chunked shape), reaches a
// natural EOF and must not be flagged over-limit; limit+1 bytes must be.
func TestBodyLimitTracker_ExactLimitIsNotExceeded(t *testing.T) {
	const limit = 16
	exact := strings.Repeat("a", limit)

	for name, wrap := range map[string]func(io.Reader) io.Reader{
		"whole":     func(r io.Reader) io.Reader { return r },
		"one-byte":  iotest.OneByteReader,
		"data+eof":  iotest.DataErrReader,
		"half-read": iotest.HalfReader,
	} {
		t.Run("exact/"+name, func(t *testing.T) {
			got, exceeded, err := readBodyThroughLimit(t, limit, wrap(strings.NewReader(exact)))
			if err != nil {
				t.Fatalf("read error = %v, want nil (exactly-limit body is within the limit)", err)
			}
			if exceeded {
				t.Errorf("BodyLimitExceeded = true for a body of exactly %d bytes", limit)
			}
			if string(got) != exact {
				t.Errorf("read %d bytes, want %d", len(got), limit)
			}
		})
		t.Run("over/"+name, func(t *testing.T) {
			got, exceeded, err := readBodyThroughLimit(t, limit, wrap(strings.NewReader(exact+"b")))
			if err == nil {
				t.Fatalf("read error = nil, want MaxBytesError for limit+1 bytes")
			}
			if !exceeded {
				t.Errorf("BodyLimitExceeded = false for a body of %d bytes", limit+1)
			}
			if len(got) > limit {
				t.Errorf("delivered %d bytes, must not exceed the limit %d", len(got), limit)
			}
		})
	}
}
