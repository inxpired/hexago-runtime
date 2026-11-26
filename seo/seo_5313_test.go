package seo_test

// Regression tests for issue #5313: Absolutize and WithBaseURL stored and used
// the base verbatim, so a base with a trailing slash (the usual way to write
// CANONICAL_BASE_URL) produced a double slash in every absolute URL.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/seo"
)

func TestAbsolutize_TrailingSlashBase_5313(t *testing.T) {
	t.Parallel()
	cases := []struct{ base, url, want string }{
		{"https://shop.example.com/", "/assets/img/og.png", "https://shop.example.com/assets/img/og.png"},
		{"https://shop.example.com//", "/blog", "https://shop.example.com/blog"},
		{"https://shop.example.com", "/blog", "https://shop.example.com/blog"},
		{"https://shop.example.com/", "https://cdn.example.com/x.png", "https://cdn.example.com/x.png"},
		{"", "/blog", "/blog"},
	}
	for _, c := range cases {
		if got := seo.Absolutize(c.base, c.url); got != c.want {
			t.Errorf("Absolutize(%q, %q) = %q, want %q", c.base, c.url, got, c.want)
		}
	}
}

func TestSitemapHandler_WithBaseURL_TrailingSlash_5313(t *testing.T) {
	t.Parallel()
	h := seo.SitemapHandler([]seo.Route{{Loc: "/"}, {Loc: "/blog"}}, seo.WithBaseURL("https://shop.example.com/"))
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodGet, "/sitemap.xml", nil))
	body := rec.Body.String()
	if strings.Contains(body, "example.com//") {
		t.Errorf("a trailing-slash base must not yield a double slash; got:\n%s", body)
	}
	for _, want := range []string{"<loc>https://shop.example.com/</loc>", "<loc>https://shop.example.com/blog</loc>"} {
		if !strings.Contains(body, want) {
			t.Errorf("sitemap must contain %s; got:\n%s", want, body)
		}
	}
}
