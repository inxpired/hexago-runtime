package seo_test

// Regression tests for issue #3996: SitemapHandler built every absolute
// `<loc>` URL from the raw, unvalidated r.Host request header — an
// attacker setting `Host: evil.com` made the sitemap advertise
// evil.com URLs to crawlers (SEO poisoning / cache-poisoning), the same
// class of defect the og:url / canonical-link fixes (#3436, #3338) were
// hardened against.
//
// Design property under test: a spoofed Host header must NOT appear in
// the sitemap `<loc>` output when the handler is configured with
// [seo.WithBaseURL] — the fixed, operator-configured base is used for
// every request regardless of what Host (or X-Forwarded-Host) the
// client sends.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/seo"
)

// TestSitemapHandler_WithBaseURL_SpoofedHostNeverAppearsInLoc is the
// primary regression: with WithBaseURL configured, an attacker-supplied
// Host header must never leak into the emitted <loc> values, and the
// configured base must be used instead.
func TestSitemapHandler_WithBaseURL_SpoofedHostNeverAppearsInLoc(t *testing.T) {
	routes := []seo.Route{{Loc: "/blog"}, {Loc: "/"}}
	req := httptest.NewRequest(http.MethodGet, "/sitemap.xml", nil)
	req.Host = "evil.com" // attacker-controlled Host header
	req.Header.Set("X-Forwarded-Host", "also-evil.com")

	rec := httptest.NewRecorder()
	seo.SitemapHandler(routes, seo.WithBaseURL("https://trusted.example.com")).ServeHTTP(rec, req)

	body := rec.Body.String()
	if strings.Contains(body, "evil.com") {
		t.Errorf("spoofed Host leaked into sitemap output with WithBaseURL configured (#3996):\n%s", body)
	}
	for _, want := range []string{
		"<loc>https://trusted.example.com/blog</loc>",
		"<loc>https://trusted.example.com/</loc>",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("expected configured base in <loc> output: %q not found in:\n%s", want, body)
		}
	}
}

// TestSitemapHandler_WithBaseURL_IgnoresXForwardedProtoToo asserts that
// once WithBaseURL is configured, spoofed scheme-related headers
// (X-Forwarded-Proto) are ALSO ignored -- the configured base is used
// verbatim, not just the host portion.
func TestSitemapHandler_WithBaseURL_IgnoresXForwardedProtoToo(t *testing.T) {
	routes := []seo.Route{{Loc: "/page"}}
	req := httptest.NewRequest(http.MethodGet, "/sitemap.xml", nil)
	req.Host = "attacker.example"
	req.Header.Set("X-Forwarded-Proto", "javascript") // would be rejected by the fallback path too, but prove it's not even consulted

	rec := httptest.NewRecorder()
	seo.SitemapHandler(routes, seo.WithBaseURL("https://trusted.example.com")).ServeHTTP(rec, req)

	body := rec.Body.String()
	if !strings.Contains(body, "<loc>https://trusted.example.com/page</loc>") {
		t.Errorf("expected configured base verbatim regardless of request headers:\n%s", body)
	}
	if strings.Contains(body, "attacker.example") {
		t.Errorf("attacker-controlled Host leaked into output:\n%s", body)
	}
}

// TestSitemapHandler_NoBaseURLOption_PreservesPreFixRequestDerivedBehavior
// asserts that omitting WithBaseURL preserves SitemapHandler's original,
// pre-existing behavior EXACTLY (issue #2690's request-derived-base
// contract) — SitemapOption is purely additive and must not change
// default behavior for existing callers that haven't adopted
// WithBaseURL yet.
func TestSitemapHandler_NoBaseURLOption_PreservesPreFixRequestDerivedBehavior(t *testing.T) {
	routes := []seo.Route{{Loc: "/blog"}}
	req := httptest.NewRequest(http.MethodGet, "http://example.com/sitemap.xml", nil)
	req.Host = "example.com"

	rec := httptest.NewRecorder()
	seo.SitemapHandler(routes).ServeHTTP(rec, req) // zero options

	body := rec.Body.String()
	if !strings.Contains(body, "<loc>http://example.com/blog</loc>") {
		t.Errorf("zero-option SitemapHandler must keep deriving base from the request (#2690 contract):\n%s", body)
	}
}

// TestWithBaseURL_EmptyStringFallsBackToRequestDerived asserts that
// explicitly passing WithBaseURL("") behaves identically to omitting the
// option entirely — an empty configured base falls back to the
// request-derived path rather than emitting a malformed "<loc>" (empty
// scheme+host prefix).
func TestWithBaseURL_EmptyStringFallsBackToRequestDerived(t *testing.T) {
	routes := []seo.Route{{Loc: "/blog"}}
	req := httptest.NewRequest(http.MethodGet, "http://example.com/sitemap.xml", nil)
	req.Host = "example.com"

	rec := httptest.NewRecorder()
	seo.SitemapHandler(routes, seo.WithBaseURL("")).ServeHTTP(rec, req)

	body := rec.Body.String()
	if !strings.Contains(body, "<loc>http://example.com/blog</loc>") {
		t.Errorf("WithBaseURL(\"\") should fall back to request-derived base:\n%s", body)
	}
}
