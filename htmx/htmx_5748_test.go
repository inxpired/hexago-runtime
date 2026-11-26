package htmx_test

import (
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"
)

// #5748: MaxBodyBytesMiddleware's godoc listed POST/PUT/DELETE, but the code
// wraps every method except the safe ones, so PATCH is capped too. Pin the
// behaviour per method and the godoc to it.
func TestMaxBodyBytesMiddleware_CapsEveryUnsafeMethod_5748(t *testing.T) {
	t.Parallel()
	const limit, size = 10, 100
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		got, err := readAll(t, limit, nil, m, "/x", "application/octet-stream", size)
		if !isTooLarge(err) || got > limit {
			t.Errorf("%s: read %d bytes, err %v; want the body capped at %d with a *http.MaxBytesError", m, got, err, limit)
		}
	}
	for _, m := range []string{http.MethodGet, http.MethodHead, http.MethodOptions} {
		got, err := readAll(t, limit, nil, m, "/x", "application/octet-stream", size)
		if err != nil || got != size {
			t.Errorf("%s: read %d bytes, err %v; want %d bytes read uncapped (safe methods pass through)", m, got, err, size)
		}
	}

	src, err := os.ReadFile("htmx.go")
	if err != nil {
		t.Fatal(err)
	}
	doc := regexp.MustCompile(`(?s)// MaxBodyBytesMiddleware wraps.*?\nfunc MaxBodyBytesMiddleware`).FindString(string(src))
	if doc == "" {
		t.Fatal("positive control: the MaxBodyBytesMiddleware godoc was not found")
	}
	flat := strings.Join(strings.Fields(strings.ReplaceAll(doc, "//", "")), " ")
	if !strings.Contains(flat, "every method except GET/HEAD/OPTIONS (so POST, PUT, PATCH and DELETE)") {
		t.Errorf("the MaxBodyBytesMiddleware godoc does not say it wraps every method except GET/HEAD/OPTIONS, PATCH included:\n%s", doc)
	}
}
