package seo_test

// Regression tests for issue #2690: SitemapHandler godoc promises
// relative-URL joining that the implementation never performed —
// emitting bare site-rooted paths as <loc> values, which are invalid
// per sitemaps.org §2.1 (must begin with protocol).  After the fix,
// SitemapHandler derives a base URL from the incoming request and
// joins site-relative Loc values via Absolutize.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/seo"
)

// TestSitemapHandler_RelativeLocJoinedWithRequestBase asserts that a
// site-rooted Loc ("/blog") is joined with the request's derived base
// ("http://example.com") to produce a valid absolute <loc> value
// ("http://example.com/blog").  Before the fix, the handler emitted
// the bare "/blog" verbatim, violating sitemaps.org §2.1.
func TestSitemapHandler_RelativeLocJoinedWithRequestBase(t *testing.T) {
	routes := []seo.Route{
		{Loc: "/"},
		{Loc: "/blog"},
		{Loc: "/about"},
	}
	req := httptest.NewRequest(http.MethodGet, "http://example.com/sitemap.xml", nil)
	req.Host = "example.com"
	rec := httptest.NewRecorder()
	seo.SitemapHandler(routes).ServeHTTP(rec, req)

	body := rec.Body.String()

	// Relative paths must NOT appear verbatim in the output.
	for _, rel := range []string{"<loc>/</loc>", "<loc>/blog</loc>", "<loc>/about</loc>"} {
		if strings.Contains(body, rel) {
			t.Errorf("bare site-relative Loc leaked into sitemap output (#2690): found %q in:\n%s", rel, body)
		}
	}

	// Absolute forms must be present instead.
	for _, abs := range []string{
		"<loc>http://example.com/</loc>",
		"<loc>http://example.com/blog</loc>",
		"<loc>http://example.com/about</loc>",
	} {
		if !strings.Contains(body, abs) {
			t.Errorf("expected absolute Loc %q in sitemap output (#2690):\n%s", abs, body)
		}
	}
}

// TestSitemapHandler_AbsoluteLocPassesThroughUnchanged asserts that
// Loc values that are already absolute (starting with "https://" or
// "http://") are emitted verbatim — Absolutize only prepends the base
// when the path starts with "/".
func TestSitemapHandler_AbsoluteLocPassesThroughUnchanged(t *testing.T) {
	routes := []seo.Route{
		{Loc: "https://acme.example/"},
		{Loc: "https://cdn.example.com/page"},
	}
	req := httptest.NewRequest(http.MethodGet, "http://other.com/sitemap.xml", nil)
	req.Host = "other.com"
	rec := httptest.NewRecorder()
	seo.SitemapHandler(routes).ServeHTTP(rec, req)

	body := rec.Body.String()

	if !strings.Contains(body, "<loc>https://acme.example/</loc>") {
		t.Errorf("absolute Loc was modified — want passthrough (#2690):\n%s", body)
	}
	if !strings.Contains(body, "<loc>https://cdn.example.com/page</loc>") {
		t.Errorf("absolute Loc was modified — want passthrough (#2690):\n%s", body)
	}
}

// TestSitemapHandler_HTTPSSchemeFromTLS asserts that when the request
// was received over TLS (r.TLS != nil), the derived base scheme is
// "https", not "http".
func TestSitemapHandler_HTTPSSchemeFromTLS(t *testing.T) {
	routes := []seo.Route{{Loc: "/page"}}
	req := httptest.NewRequest(http.MethodGet, "https://secure.example.com/sitemap.xml", nil)
	req.Host = "secure.example.com"
	// httptest.NewRequest does not set r.TLS; simulate HTTPS via the
	// X-Forwarded-Proto header, which is the standard reverse-proxy signal.
	req.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()
	seo.SitemapHandler(routes).ServeHTTP(rec, req)

	body := rec.Body.String()
	if !strings.Contains(body, "<loc>https://secure.example.com/page</loc>") {
		t.Errorf("HTTPS scheme not derived via X-Forwarded-Proto (#2690):\n%s", body)
	}
}

// TestSitemapHandler_EmptyHostRelativeLocVerbatim asserts that when
// the request has an explicitly empty Host, relative Locs are emitted
// verbatim rather than producing a malformed base.  This ensures the
// existing byte-stable tests (which use absolute Locs) continue to pass.
func TestSitemapHandler_EmptyHostRelativeLocVerbatim(t *testing.T) {
	routes := []seo.Route{{Loc: "/a"}}
	req := httptest.NewRequest(http.MethodGet, "/sitemap.xml", nil)
	// Explicitly clear the host that httptest.NewRequest sets to "example.com".
	req.Host = ""
	rec := httptest.NewRecorder()
	seo.SitemapHandler(routes).ServeHTTP(rec, req)

	body := rec.Body.String()
	// No host → Absolutize receives empty base → returns Loc verbatim.
	if !strings.Contains(body, "<loc>/a</loc>") {
		t.Errorf("empty-host path: expected verbatim <loc>/a</loc> (#2690):\n%s", body)
	}
}
