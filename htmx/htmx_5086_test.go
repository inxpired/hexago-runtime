package htmx_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/htmx"
)

// #5086: RaiseBodyLimit lifts the middleware's cap for one request only.
// #5700: it raises only for a multipart/form-data request with a boundary, so
// run sends one (the contract was narrowed in the same draft that introduced
// the function; the "non-multipart" subtest below is the matching negative).
func TestRaiseBodyLimit(t *testing.T) {
	t.Parallel()
	body := strings.Repeat("a", 200)
	run := func(t *testing.T, global int64, raiseTo int64, method string) (raised bool, readErr error) {
		t.Helper()
		h := htmx.MaxBodyBytesMiddleware(global)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raised = htmx.RaiseBodyLimit(r, raiseTo)
			_, readErr = io.ReadAll(r.Body)
		}))
		req := httptest.NewRequest(method, "/", strings.NewReader(body))
		req.Header.Set("Content-Type", "multipart/form-data; boundary=xyz")
		h.ServeHTTP(httptest.NewRecorder(), req)
		return raised, readErr
	}

	t.Run("raise lets a larger body through", func(t *testing.T) {
		t.Parallel()
		raised, err := run(t, 100, 500, http.MethodPost)
		if !raised || err != nil {
			t.Fatalf("raised=%v err=%v, want true,nil", raised, err)
		}
	})
	t.Run("raised cap is still enforced", func(t *testing.T) {
		t.Parallel()
		raised, err := run(t, 100, 150, http.MethodPost)
		if !raised || err == nil {
			t.Fatalf("raised=%v err=%v, want true and a MaxBytesError", raised, err)
		}
	})
	t.Run("never lowers", func(t *testing.T) {
		t.Parallel()
		raised, err := run(t, 100, 50, http.MethodPost)
		if raised || err == nil {
			t.Fatalf("raised=%v err=%v, want false and the global cap still enforced", raised, err)
		}
	})
	t.Run("no tracker is a no-op", func(t *testing.T) {
		t.Parallel()
		if htmx.RaiseBodyLimit(httptest.NewRequest(http.MethodPost, "/", nil), 1<<30) {
			t.Fatal("raised without a tracker")
		}
		if raised, _ := run(t, 0, 500, http.MethodPost); raised {
			t.Fatal("raised with the global cap disabled")
		}
		if raised, _ := run(t, 100, 500, http.MethodGet); raised {
			t.Fatal("raised on a safe method")
		}
	})
}
