package earlyhints_test

// Regression tests for issue #5414: the middleware gated only on
// ProtoMajor >= 2, so POSTs, htmx fragment XHRs and asset fetches all got a
// 103 and a preload Link header.

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/inxpired/hexago-runtime/earlyhints"
)

func TestMiddleware_OnlyDocumentNavigationsGetHints(t *testing.T) {
	cases := []struct {
		name   string
		method string
		hdr    map[string]string
		want   bool
	}{
		{"GET no Accept", http.MethodGet, nil, true},
		{"GET browser navigation", http.MethodGet, map[string]string{"Accept": "text/html,application/xhtml+xml,*/*;q=0.8"}, true},
		{"HEAD document", http.MethodHead, map[string]string{"Accept": "text/html"}, true},
		{"POST", http.MethodPost, map[string]string{"Accept": "text/html"}, false},
		{"PUT", http.MethodPut, nil, false},
		{"GET htmx fragment", http.MethodGet, map[string]string{"HX-Request": "true", "Accept": "text/html"}, false},
		{"GET htmx fragment mixed case", http.MethodGet, map[string]string{"HX-Request": "TRUE"}, false},
		{"GET stylesheet fetch", http.MethodGet, map[string]string{"Accept": "text/css,*/*;q=0.1"}, false},
		{"GET image fetch", http.MethodGet, map[string]string{"Accept": "image/avif,image/webp,*/*"}, false},
		{"GET json XHR", http.MethodGet, map[string]string{"Accept": "application/json"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
			mw := earlyhints.Middleware(earlyhints.Hints{
				Static: []earlyhints.Hint{{Href: "/app.css", As: "style"}},
			}, inner)
			req := httptest.NewRequest(tc.method, "/", nil)
			req.ProtoMajor, req.ProtoMinor, req.Proto = 2, 0, "HTTP/2.0"
			for k, v := range tc.hdr {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			mw.ServeHTTP(rec, req)
			gotLink := rec.Header().Get("Link") != ""
			if gotLink != tc.want {
				t.Errorf("Link present = %v, want %v (Link=%q)", gotLink, tc.want, rec.Header().Get("Link"))
			}
		})
	}
}
