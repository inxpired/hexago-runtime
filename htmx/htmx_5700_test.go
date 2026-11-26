package htmx_test

import (
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/htmx"
)

const multipartCT = "multipart/form-data; boundary=xyz"

// readAll runs a request through MaxBodyBytesMiddleware(global, opts...) and
// returns how many body bytes the handler read and the read error.
func readAll(t *testing.T, global int64, opts []htmx.BodyLimitOption, method, target, contentType string, size int) (int, error) {
	t.Helper()
	var got int
	var readErr error
	h := htmx.MaxBodyBytesMiddleware(global, opts...)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		got, readErr = len(b), err
	}))
	req := httptest.NewRequest(method, target, strings.NewReader(strings.Repeat("a", size)))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	h.ServeHTTP(httptest.NewRecorder(), req)
	return got, readErr
}

func isTooLarge(err error) bool {
	var mbe *http.MaxBytesError
	return errors.As(err, &mbe)
}

// #5700 finding 1: a raise is for multipart uploads only. A urlencoded body is
// buffered whole by net/http (ParseForm), so raising for it would defeat the
// global cap.
func TestRaiseBodyLimit_NonMultipartKeepsGlobalCap(t *testing.T) {
	t.Parallel()
	for name, ct := range map[string]string{
		"urlencoded":             "application/x-www-form-urlencoded",
		"no content type":        "",
		"multipart w/o boundary": "multipart/form-data",
		"json":                   "application/json",
		"garbled":                ";;;",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var raised bool
			var readErr error
			h := htmx.MaxBodyBytesMiddleware(100)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raised = htmx.RaiseBodyLimit(r, 500)
				_, readErr = io.ReadAll(r.Body)
			}))
			req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(strings.Repeat("a", 200)))
			if ct != "" {
				req.Header.Set("Content-Type", ct)
			}
			h.ServeHTTP(httptest.NewRecorder(), req)
			if raised || !isTooLarge(readErr) {
				t.Fatalf("raised=%v err=%v, want false and the global cap enforced", raised, readErr)
			}
		})
	}
}

// #5700 finding 3: a limit of math.MaxInt64 must not wrap remaining+1 negative
// and panic the slice in bodyLimitTracker.Read.
func TestMaxBodyBytesMiddleware_MaxInt64LimitDoesNotPanic(t *testing.T) {
	t.Parallel()
	got, err := readAll(t, math.MaxInt64, nil, http.MethodPost, "/", "", 300)
	if err != nil || got != 300 {
		t.Fatalf("read %d bytes, err=%v, want 300,nil", got, err)
	}
	// RaiseBodyLimit to MaxInt64 takes the same Read path.
	var readErr error
	var n int
	h := htmx.MaxBodyBytesMiddleware(10)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !htmx.RaiseBodyLimit(r, math.MaxInt64) {
			t.Error("RaiseBodyLimit(MaxInt64) did not raise")
		}
		b, err := io.ReadAll(r.Body)
		n, readErr = len(b), err
	}))
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(strings.Repeat("a", 300)))
	req.Header.Set("Content-Type", multipartCT)
	h.ServeHTTP(httptest.NewRecorder(), req)
	if readErr != nil || n != 300 {
		t.Fatalf("after raise: read %d, err=%v, want 300,nil", n, readErr)
	}
}

// #5086: PerPathLimit is the per-route option.
func TestPerPathLimit(t *testing.T) {
	t.Parallel()
	opt := []htmx.BodyLimitOption{htmx.PerPathLimit("/admin/uploads", 500)}
	cases := []struct {
		name, method, target, ct string
		size                     int
		wantTooLarge             bool
	}{
		{"matching multipart above global passes", http.MethodPost, "/admin/uploads", multipartCT, 400, false},
		{"matching multipart above the route cap is cut", http.MethodPost, "/admin/uploads", multipartCT, 600, true},
		{"subtree path matches", http.MethodPut, "/admin/uploads/x", multipartCT, 400, false},
		{"trailing slash matches", http.MethodPost, "/admin/uploads/", multipartCT, 400, false},
		{"other path keeps the global cap", http.MethodPost, "/admin/other", multipartCT, 400, true},
		{"sibling prefix is not a match", http.MethodPost, "/admin/uploads-old", multipartCT, 400, true},
		{"parent path is not a match", http.MethodPost, "/admin", multipartCT, 400, true},
		{"urlencoded on the route keeps the global cap", http.MethodPost, "/admin/uploads", "application/x-www-form-urlencoded", 400, true},
		{"no content type on the route keeps the global cap", http.MethodPost, "/admin/uploads", "", 400, true},
		{"unclean path never matches", http.MethodPost, "/admin/uploads/../other", multipartCT, 400, true},
		{"doubled slash never matches", http.MethodPost, "/admin//uploads", multipartCT, 400, true},
		{"under the global cap always passes (control)", http.MethodPost, "/admin/other", multipartCT, 50, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := readAll(t, 100, opt, tc.method, tc.target, tc.ct, tc.size)
			if tc.wantTooLarge != isTooLarge(err) {
				t.Fatalf("read %d bytes, err=%v, wantTooLarge=%v", got, err, tc.wantTooLarge)
			}
			if !tc.wantTooLarge && got != tc.size {
				t.Fatalf("read %d bytes, want the full %d", got, tc.size)
			}
		})
	}
}

func TestPerPathLimit_IgnoresInvalidAndNonRaisingOptions(t *testing.T) {
	t.Parallel()
	for name, opt := range map[string]htmx.BodyLimitOption{
		"relative prefix":   htmx.PerPathLimit("admin/uploads", 500),
		"root prefix":       htmx.PerPathLimit("/", 500),
		"empty prefix":      htmx.PerPathLimit("", 500),
		"zero bytes":        htmx.PerPathLimit("/up", 0),
		"negative bytes":    htmx.PerPathLimit("/up", -5),
		"not above the cap": htmx.PerPathLimit("/up", 100),
		"nil option":        nil,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := readAll(t, 100, []htmx.BodyLimitOption{opt}, http.MethodPost, "/up", multipartCT, 400)
			if !isTooLarge(err) {
				t.Fatalf("err=%v, want the global cap still enforced", err)
			}
		})
	}
}

func TestPerPathLimit_LongestRaiseWinsAndSafeMethodsPass(t *testing.T) {
	t.Parallel()
	opts := []htmx.BodyLimitOption{htmx.PerPathLimit("/a", 300), htmx.PerPathLimit("/a/b", 900)}
	if _, err := readAll(t, 100, opts, http.MethodPost, "/a/b", multipartCT, 800); err != nil {
		t.Fatalf("/a/b at 800 under a 900 cap: %v", err)
	}
	if _, err := readAll(t, 100, opts, http.MethodPost, "/a/c", multipartCT, 800); !isTooLarge(err) {
		t.Fatalf("/a/c at 800 over a 300 cap: err=%v, want too large", err)
	}
	// Safe methods are not wrapped at all.
	if got, err := readAll(t, 100, opts, http.MethodGet, "/a/b", multipartCT, 800); err != nil || got != 800 {
		t.Fatalf("GET: got=%d err=%v, want untouched body", got, err)
	}
}
