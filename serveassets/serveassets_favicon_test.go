package serveassets

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestFavicon_ServesSVG200 pins the I5 default-favicon fix: Favicon() serves a
// same-origin SVG icon with 200 + image/svg+xml + nosniff, so a fresh hexago app
// shows a browser-tab icon instead of a bare favicon 404.
func TestFavicon_ServesSVG200(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/favicon.svg", nil)
	Favicon().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("Favicon() GET /favicon.svg = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "image/svg+xml") {
		t.Errorf("Content-Type = %q, want image/svg+xml prefix", ct)
	}
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want nosniff (defense in depth)", got)
	}
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "max-age=") {
		t.Errorf("Cache-Control = %q, want a max-age directive", cc)
	}
	if body := rec.Body.String(); !strings.Contains(body, "<svg") {
		t.Errorf("body is not an SVG mark:\n%s", body)
	}
}

// TestFavicon_ServesForIcoPathToo pins that the SAME handler (mounted at both
// /favicon.svg and /favicon.ico in generated main.go) answers a legacy
// /favicon.ico request with 200 — the path a real app hit and saw 404 on.
func TestFavicon_ServesForIcoPathToo(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/favicon.ico", nil)
	Favicon().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("Favicon() GET /favicon.ico = %d, want 200 (no more 404)", rec.Code)
	}
	if body := rec.Body.String(); !strings.Contains(body, "<svg") {
		t.Errorf("/favicon.ico body is not the SVG mark:\n%s", body)
	}
}
