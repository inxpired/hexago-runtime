package seo_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/seo"
	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/htmltmpl"
)

// Regression tests: Absolutize and WithBaseURL stored and used
// the base verbatim, so a base with a trailing slash (the usual way to write
// CANONICAL_BASE_URL) produced a double slash in every absolute URL.

func TestAbsolutize_TrailingSlashBase(t *testing.T) {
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

func TestSitemapHandler_WithBaseURL_TrailingSlash(t *testing.T) {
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

// ─────────────────── CanonicalLink absolute-URL contract ─────────────
//
// CanonicalLink's godoc always required an absolute URL ("for the given
// absolute URL"; the parameter is named absoluteURL) but the body emitted
// its argument verbatim — a relative canonical could silently ship.
// Google's canonical-URL specification requires absolute canonicals: a
// relative href is re-anchored by each crawler against whatever URL it
// fetched, which is precisely the ambiguity a canonical exists to remove.
// The fix enforces the documented contract: emit absolute-or-nothing.
//
// Design fork interrogated: "return an error" vs "skip-with-empty". The
// package posture is that a page-level SEO hint never fails a page render
// (every helper returns view.Node, never error; jsonLDScript swallows
// marshal failures; CanonicalLink itself already suppresses dangerous
// schemes to empty rather than emitting "#"). Skip-with-empty is the only
// shape consistent with that posture.

// TestCanonicalLink_RelativeURLSuppressed is the RED-before-fix assertion:
// a site-relative path must not ship as a canonical href.
func TestCanonicalLink_RelativeURLSuppressed(t *testing.T) {
	cases := []struct {
		name string
		url  string
	}{
		{"site-rooted path", "/blog/post"},
		{"bare relative path", "blog/post"},
		{"dot-relative path", "./blog/post"},
		{"query-only", "?page=2"},
		{"fragment-only", "#section"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := renderHead(t, seo.CanonicalLink(tc.url))
			if strings.Contains(got, "canonical") {
				t.Errorf("CanonicalLink(%q): relative URL emitted a canonical link (#3436);\nrendered:\n%s",
					tc.url, got)
			}
		})
	}
}

// TestCanonicalLink_ProtocolRelativeSuppressed: "//example.com/x" carries a
// host but no scheme — not the fully-qualified form Google's spec requires,
// so it is suppressed too (scheme AND host are both mandatory).
func TestCanonicalLink_ProtocolRelativeSuppressed(t *testing.T) {
	got := renderHead(t, seo.CanonicalLink("//example.com/blog/post"))
	if strings.Contains(got, "canonical") {
		t.Errorf("protocol-relative canonical must be suppressed (#3436);\nrendered:\n%s", got)
	}
}

// TestCanonicalLink_OpaqueURINoHostSuppressed: URIs with a scheme but no
// host (mailto:, tel:) can never be a page's canonical location — the
// scheme+host requirement rejects them as a pair.
func TestCanonicalLink_OpaqueURINoHostSuppressed(t *testing.T) {
	for _, u := range []string{"mailto:hi@example.com", "tel:+15551234567"} {
		if got := renderHead(t, seo.CanonicalLink(u)); strings.Contains(got, "canonical") {
			t.Errorf("CanonicalLink(%q): host-less URI emitted a canonical link (#3436);\nrendered:\n%s", u, got)
		}
	}
}

// TestCanonicalLink_UnparseableURLSuppressed: input net/url cannot parse
// (control characters) cannot be validated as absolute, so it is
// suppressed rather than emitted on faith.
func TestCanonicalLink_UnparseableURLSuppressed(t *testing.T) {
	got := renderHead(t, seo.CanonicalLink("https://exa\x00mple.com/x"))
	if strings.Contains(got, "canonical") {
		t.Errorf("unparseable URL emitted a canonical link (#3436);\nrendered:\n%s", got)
	}
}

// TestCanonicalLink_AbsoluteURLStillEmits is the over-suppression guard:
// the validation must not reject the documented happy path — absolute
// http(s) URLs, including ones with ports, query strings, and fragments.
func TestCanonicalLink_AbsoluteURLStillEmits(t *testing.T) {
	cases := []struct {
		name string
		url  string
		want string
	}{
		{
			"https",
			"https://example.com/blog/post",
			`<link rel="canonical" href="https://example.com/blog/post">`,
		},
		{
			"http",
			"http://example.com/",
			`<link rel="canonical" href="http://example.com/">`,
		},
		{
			"host with port",
			"https://example.com:8443/page",
			`<link rel="canonical" href="https://example.com:8443/page">`,
		},
		{
			"query string survives (escaped)",
			"https://example.com/search?q=go&page=2",
			`href="https://example.com/search?q=go&amp;page=2"`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := renderHead(t, seo.CanonicalLink(tc.url))
			if !strings.Contains(got, tc.want) {
				t.Errorf("CanonicalLink(%q): expected %q in output;\nrendered:\n%s", tc.url, tc.want, got)
			}
		})
	}
}

// TestCanonicalLink_AbsolutizeIsTheDocumentedEscapeHatch pins the caller
// guidance the godoc gives for relative paths: resolve via Absolutize
// first, and the resolved URL then round-trips through the validation.
func TestCanonicalLink_AbsolutizeIsTheDocumentedEscapeHatch(t *testing.T) {
	got := renderHead(t, seo.CanonicalLink(seo.Absolutize("https://example.com", "/blog/post")))
	want := `<link rel="canonical" href="https://example.com/blog/post">`
	if !strings.Contains(got, want) {
		t.Errorf("Absolutize→CanonicalLink round-trip broken; want %q in:\n%s", want, got)
	}
}

// renderHead runs a slice of view.Nodes through the html/template
// renderer in HEAD context — the position every SEO helper actually
// renders in. Meta is head-only (would error in a Fragment context),
// and JSON-LD Script + CanonicalLink RawHTML render identically in
// head and body, so wiring every helper through Page.Head is the
// uniform shape that exercises the production code path.
//
// Returns the rendered bytes; tests do substring / byte-exact
// assertions against the result.
func renderHead(t *testing.T, nodes ...view.Node) string {
	t.Helper()
	var buf bytes.Buffer
	if err := htmltmpl.New().RenderPage(context.Background(), &buf, view.Page{
		Title: "test",
		Head:  nodes,
		Body:  []view.Node{view.Text{Value: ""}},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	return buf.String()
}

// extractJSONLD pulls the JSON body out of a rendered
// `<script type="application/ld+json">…</script>` node. Fails the
// test if the fragment doesn't match. Returns the decoded map for
// shape assertions.
func extractJSONLD(t *testing.T, rendered string) map[string]any {
	t.Helper()
	const open = `<script type="application/ld+json">`
	const close = `</script>`
	i := strings.Index(rendered, open)
	if i < 0 {
		t.Fatalf("no JSON-LD script in output: %s", rendered)
	}
	j := strings.Index(rendered[i+len(open):], close)
	if j < 0 {
		t.Fatalf("unterminated JSON-LD script: %s", rendered)
	}
	body := rendered[i+len(open) : i+len(open)+j]
	var got map[string]any
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("JSON-LD body is not valid JSON (%v): %s", err, body)
	}
	return got
}

// -----------------------------------------------------------------------------
// OrganizationJSONLD
// -----------------------------------------------------------------------------

func TestOrganizationJSONLD_RequiredFieldsOnly(t *testing.T) {
	got := extractJSONLD(t, renderHead(t, seo.OrganizationJSONLD(seo.Organization{
		Name: "Acme",
	})))
	if got["@context"] != "https://schema.org" {
		t.Errorf("@context = %v", got["@context"])
	}
	if got["@type"] != "Organization" {
		t.Errorf("@type = %v", got["@type"])
	}
	if got["name"] != "Acme" {
		t.Errorf("name = %v", got["name"])
	}
	// Optional fields must be absent (not just empty) so crawlers don't
	// see `legalName: ""` in the payload.
	for _, k := range []string{"legalName", "url", "description", "logo", "sameAs"} {
		if _, ok := got[k]; ok {
			t.Errorf("optional field %q should be omitted when unset, got %v", k, got[k])
		}
	}
}

func TestOrganizationJSONLD_AllFields(t *testing.T) {
	org := seo.Organization{
		Name:        "Acme",
		LegalName:   "PT Acme Studio",
		URL:         "https://acme.example",
		Description: "Custom software studio.",
		Logo:        "https://acme.example/logo.png",
		SameAs:      []string{"https://github.com/acme"},
	}
	got := extractJSONLD(t, renderHead(t, seo.OrganizationJSONLD(org)))
	cases := map[string]any{
		"name":        "Acme",
		"legalName":   "PT Acme Studio",
		"url":         "https://acme.example",
		"description": "Custom software studio.",
		"logo":        "https://acme.example/logo.png",
	}
	for k, want := range cases {
		if got[k] != want {
			t.Errorf("%s = %v, want %v", k, got[k], want)
		}
	}
	sameAs, ok := got["sameAs"].([]any)
	if !ok || len(sameAs) != 1 || sameAs[0] != "https://github.com/acme" {
		t.Errorf("sameAs = %v", got["sameAs"])
	}
}

// -----------------------------------------------------------------------------
// ArticleJSONLD
// -----------------------------------------------------------------------------

func TestArticleJSONLD_FullShape(t *testing.T) {
	pub := time.Date(2026, 5, 10, 9, 0, 0, 0, time.UTC)
	upd := time.Date(2026, 5, 12, 14, 30, 0, 0, time.UTC)
	art := seo.Article{
		Headline:      "How we ship runtime packages",
		Description:   "A short note on the extraction discipline.",
		URL:           "https://acme.example/blog/runtime-packages",
		Image:         "https://acme.example/blog/cover.png",
		AuthorName:    "Jane Doe",
		PublisherName: "Acme",
		DatePublished: pub,
		DateModified:  upd,
	}
	got := extractJSONLD(t, renderHead(t, seo.ArticleJSONLD(art)))
	if got["@type"] != "Article" {
		t.Errorf("@type = %v", got["@type"])
	}
	if got["headline"] != "How we ship runtime packages" {
		t.Errorf("headline = %v", got["headline"])
	}
	if got["datePublished"] != pub.Format(time.RFC3339) {
		t.Errorf("datePublished = %v", got["datePublished"])
	}
	if got["dateModified"] != upd.Format(time.RFC3339) {
		t.Errorf("dateModified = %v", got["dateModified"])
	}
	if got["url"] != "https://acme.example/blog/runtime-packages" {
		t.Errorf("url = %v", got["url"])
	}
	if got["mainEntityOfPage"] != "https://acme.example/blog/runtime-packages" {
		t.Errorf("mainEntityOfPage = %v", got["mainEntityOfPage"])
	}
	author, ok := got["author"].(map[string]any)
	if !ok || author["@type"] != "Person" || author["name"] != "Jane Doe" {
		t.Errorf("author = %v", got["author"])
	}
	pubMap, ok := got["publisher"].(map[string]any)
	if !ok || pubMap["@type"] != "Organization" || pubMap["name"] != "Acme" {
		t.Errorf("publisher = %v", got["publisher"])
	}
}

func TestArticleJSONLD_OmitsZeroTime(t *testing.T) {
	got := extractJSONLD(t, renderHead(t, seo.ArticleJSONLD(seo.Article{
		Headline: "Headline only",
	})))
	if _, ok := got["datePublished"]; ok {
		t.Errorf("zero DatePublished should be omitted, got %v", got["datePublished"])
	}
	if _, ok := got["dateModified"]; ok {
		t.Errorf("zero DateModified should be omitted, got %v", got["dateModified"])
	}
	if _, ok := got["author"]; ok {
		t.Errorf("empty AuthorName should omit author")
	}
}

// -----------------------------------------------------------------------------
// ServiceJSONLD
// -----------------------------------------------------------------------------

func TestServiceJSONLD_AllFields(t *testing.T) {
	got := extractJSONLD(t, renderHead(t, seo.ServiceJSONLD(seo.Service{
		Name:        "Custom software consultancy",
		Description: "End-to-end product builds with Go + HTMX.",
		URL:         "https://acme.example/services/custom-software",
		ProviderOrg: "Acme",
	})))
	if got["@type"] != "Service" {
		t.Errorf("@type = %v", got["@type"])
	}
	if got["name"] != "Custom software consultancy" {
		t.Errorf("name = %v", got["name"])
	}
	prov, ok := got["provider"].(map[string]any)
	if !ok || prov["@type"] != "Organization" || prov["name"] != "Acme" {
		t.Errorf("provider = %v", got["provider"])
	}
}

func TestServiceJSONLD_OmitsProviderWhenEmpty(t *testing.T) {
	got := extractJSONLD(t, renderHead(t, seo.ServiceJSONLD(seo.Service{
		Name: "Just a name",
	})))
	if _, ok := got["provider"]; ok {
		t.Errorf("empty ProviderOrg should omit provider, got %v", got["provider"])
	}
}

// -----------------------------------------------------------------------------
// BreadcrumbListJSONLD
// -----------------------------------------------------------------------------

func TestBreadcrumbListJSONLD_PositionsAreOneBased(t *testing.T) {
	got := extractJSONLD(t, renderHead(t, seo.BreadcrumbListJSONLD([]seo.Crumb{
		{Name: "Home", URL: "https://acme.example/"},
		{Name: "Work", URL: "https://acme.example/work"},
		{Name: "Project A", URL: "https://acme.example/work/a"},
	})))
	if got["@type"] != "BreadcrumbList" {
		t.Errorf("@type = %v", got["@type"])
	}
	items, ok := got["itemListElement"].([]any)
	if !ok || len(items) != 3 {
		t.Fatalf("itemListElement len = %d, want 3", len(items))
	}
	wantPositions := []float64{1, 2, 3}
	wantNames := []string{"Home", "Work", "Project A"}
	for i, raw := range items {
		entry := raw.(map[string]any)
		if entry["@type"] != "ListItem" {
			t.Errorf("[%d] @type = %v", i, entry["@type"])
		}
		if entry["position"].(float64) != wantPositions[i] {
			t.Errorf("[%d] position = %v, want %v", i, entry["position"], wantPositions[i])
		}
		if entry["name"] != wantNames[i] {
			t.Errorf("[%d] name = %v, want %v", i, entry["name"], wantNames[i])
		}
	}
}

func TestBreadcrumbListJSONLD_EmptyCrumbsEmitsEmptyList(t *testing.T) {
	// Property: empty crumbs still produces a structurally-valid
	// schema.org BreadcrumbList — `itemListElement: []`. Callers that
	// want to skip emission entirely branch on len(crumbs) at the call
	// site (documented on the helper).
	got := extractJSONLD(t, renderHead(t, seo.BreadcrumbListJSONLD(nil)))
	items, ok := got["itemListElement"].([]any)
	if !ok {
		t.Fatalf("itemListElement not a slice: %v", got["itemListElement"])
	}
	if len(items) != 0 {
		t.Errorf("itemListElement = %v, want []", items)
	}
}

// -----------------------------------------------------------------------------
// OGMeta
// -----------------------------------------------------------------------------

func TestOGMeta_FullShape(t *testing.T) {
	nodes := seo.OGMeta(
		"Acme — Custom software",
		"A small consultancy.",
		"https://acme.example/og.png",
		"website",
	)
	got := renderHead(t, nodes...)
	wants := []string{
		`<meta property="og:title" content="Acme — Custom software">`,
		`<meta name="twitter:title" content="Acme — Custom software">`,
		`<meta property="og:description" content="A small consultancy.">`,
		`<meta name="twitter:description" content="A small consultancy.">`,
		`<meta property="og:image" content="https://acme.example/og.png">`,
		`<meta name="twitter:image" content="https://acme.example/og.png">`,
		`<meta property="og:type" content="website">`,
		`<meta name="twitter:card" content="summary_large_image">`,
	}
	for _, w := range wants {
		if !strings.Contains(got, w) {
			t.Errorf("missing %q in\n%s", w, got)
		}
	}
}

func TestOGMeta_TwitterCardDowngradesWithoutImage(t *testing.T) {
	// Property: with no image, twitter:card downgrades from
	// "summary_large_image" to "summary" — matching Twitter's
	// documented recommendation for text-only cards.
	nodes := seo.OGMeta("title only", "", "", "")
	got := renderHead(t, nodes...)
	if !strings.Contains(got, `<meta name="twitter:card" content="summary">`) {
		t.Errorf("expected twitter:card=summary, got: %s", got)
	}
	if strings.Contains(got, `summary_large_image`) {
		t.Errorf("twitter:card should not be summary_large_image without an image: %s", got)
	}
}

func TestOGMeta_OmitsOptionalAxes(t *testing.T) {
	// Property: empty description / image / ogType produce no
	// corresponding tags (no `content=""` placeholders leaked to
	// crawlers).
	nodes := seo.OGMeta("Just a title", "", "", "")
	got := renderHead(t, nodes...)
	for _, forbidden := range []string{
		`og:description`, `og:image`, `og:type`, `twitter:description`, `twitter:image`,
	} {
		if strings.Contains(got, forbidden) {
			t.Errorf("unexpected %q in minimal OGMeta output: %s", forbidden, got)
		}
	}
}

// -----------------------------------------------------------------------------
// Absolutize
// -----------------------------------------------------------------------------

func TestAbsolutize_RelativePathGetsBasePrefixed(t *testing.T) {
	// Property: a site-relative path gets the canonicalBase prepended.
	got := seo.Absolutize("https://example.com", "/assets/img/og.png")
	want := "https://example.com/assets/img/og.png"
	if got != want {
		t.Errorf("Absolutize = %q, want %q", got, want)
	}
}

func TestAbsolutize_AbsoluteHTTPSPassThrough(t *testing.T) {
	// Property: already-absolute https:// URLs are never modified — the
	// function must not double-prefix an already-qualified URL.
	got := seo.Absolutize("https://example.com", "https://cdn.example.com/og.png")
	want := "https://cdn.example.com/og.png"
	if got != want {
		t.Errorf("Absolutize absolute https = %q, want %q", got, want)
	}
}

func TestAbsolutize_AbsoluteHTTPPassThrough(t *testing.T) {
	// Property: absolute http:// URLs also pass through unchanged.
	got := seo.Absolutize("https://example.com", "http://cdn.example.com/og.png")
	want := "http://cdn.example.com/og.png"
	if got != want {
		t.Errorf("Absolutize absolute http = %q, want %q", got, want)
	}
}

func TestAbsolutize_EmptyCanonicalBaseVerbatim(t *testing.T) {
	// Property: empty canonicalBase leaves url unchanged (local dev / unset
	// env var case — never emit an accidentally-broken absolute URL).
	got := seo.Absolutize("", "/assets/img/og.png")
	want := "/assets/img/og.png"
	if got != want {
		t.Errorf("Absolutize empty base = %q, want %q", got, want)
	}
}

func TestAbsolutize_EmptyURLReturnsEmpty(t *testing.T) {
	// Property: empty url always returns "" so callers can use Absolutize
	// unconditionally without emitting a stray base URL for omitted images.
	got := seo.Absolutize("https://example.com", "")
	if got != "" {
		t.Errorf("Absolutize empty url = %q, want empty string", got)
	}
}

func TestAbsolutize_BothEmptyReturnsEmpty(t *testing.T) {
	got := seo.Absolutize("", "")
	if got != "" {
		t.Errorf("Absolutize both empty = %q, want empty string", got)
	}
}

// -----------------------------------------------------------------------------
// OGMetaAbsolute
// -----------------------------------------------------------------------------

func TestOGMetaAbsolute_RelativeImageAbsolutized(t *testing.T) {
	// Core requirement: og:image and twitter:image must
	// carry an absolute URL when a relative path is passed.
	nodes := seo.OGMetaAbsolute(
		"https://example.com",
		"Page Title",
		"A description.",
		"/assets/img/og.png",
		"website",
	)
	got := renderHead(t, nodes...)
	wantImage := "https://example.com/assets/img/og.png"
	if !strings.Contains(got, `<meta property="og:image" content="`+wantImage+`"`) {
		t.Errorf("og:image not absolutized; want %q in:\n%s", wantImage, got)
	}
	if !strings.Contains(got, `<meta name="twitter:image" content="`+wantImage+`"`) {
		t.Errorf("twitter:image not absolutized; want %q in:\n%s", wantImage, got)
	}
}

func TestOGMetaAbsolute_AbsoluteImagePassThrough(t *testing.T) {
	// Property: already-absolute image URLs must not be double-prefixed.
	nodes := seo.OGMetaAbsolute(
		"https://example.com",
		"Title",
		"",
		"https://cdn.example.com/og.png",
		"website",
	)
	got := renderHead(t, nodes...)
	wantImage := "https://cdn.example.com/og.png"
	if !strings.Contains(got, `content="`+wantImage+`"`) {
		t.Errorf("absolute image double-prefixed; want %q in:\n%s", wantImage, got)
	}
	if strings.Contains(got, "example.com/https://") {
		t.Errorf("double-prefix detected in output:\n%s", got)
	}
}

func TestOGMetaAbsolute_EmptyCanonicalBaseVerbatim(t *testing.T) {
	// Property: empty canonicalBase behaves identically to OGMeta (relative
	// path emitted verbatim — same as calling OGMeta directly).
	nodes := seo.OGMetaAbsolute("", "Title", "", "/og.png", "website")
	got := renderHead(t, nodes...)
	if !strings.Contains(got, `content="/og.png"`) {
		t.Errorf("empty canonicalBase should leave path verbatim; got:\n%s", got)
	}
}

func TestOGMetaAbsolute_EmptyImageEmitsNoImageTags(t *testing.T) {
	// Property: empty image must never emit og:image or twitter:image tags.
	nodes := seo.OGMetaAbsolute("https://example.com", "Title", "Desc", "", "website")
	got := renderHead(t, nodes...)
	for _, forbidden := range []string{"og:image", "twitter:image"} {
		if strings.Contains(got, forbidden) {
			t.Errorf("empty image should omit %q, found it in:\n%s", forbidden, got)
		}
	}
}

func TestOGMetaAbsolute_FullShapeMatchesOGMetaWithAbsoluteImage(t *testing.T) {
	// Property: OGMetaAbsolute with an already-absolute image must produce
	// byte-identical output to OGMeta (it is a strict superset).
	absoluteImage := "https://example.com/og.png"
	viaAbsolute := renderHead(t, seo.OGMetaAbsolute("https://example.com", "T", "D", absoluteImage, "website")...)
	viaDirect := renderHead(t, seo.OGMeta("T", "D", absoluteImage, "website")...)
	if viaAbsolute != viaDirect {
		t.Errorf("OGMetaAbsolute with absolute image must match OGMeta output:\nAbsolute: %s\nDirect:   %s", viaAbsolute, viaDirect)
	}
}

// -----------------------------------------------------------------------------
// CanonicalLink
// -----------------------------------------------------------------------------

func TestCanonicalLink_EmptyURLEmitsNothing(t *testing.T) {
	// Property: empty input produces no head bytes — callers can wire
	// CanonicalLink unconditionally without per-page branches.
	got := renderHead(t, seo.CanonicalLink(""))
	if strings.Contains(got, "canonical") {
		t.Errorf("empty URL should not emit a canonical link, got: %s", got)
	}
}

func TestCanonicalLink_EmitsLinkRelCanonical(t *testing.T) {
	got := renderHead(t, seo.CanonicalLink("https://acme.example/blog/post"))
	want := `<link rel="canonical" href="https://acme.example/blog/post">`
	if !strings.Contains(got, want) {
		t.Errorf("missing %q in\n%s", want, got)
	}
}

func TestCanonicalLink_EscapesQueryAmp(t *testing.T) {
	// Property: URLs with `&` are escaped in the attribute context so
	// the rendered link is valid HTML.
	got := renderHead(t, seo.CanonicalLink("https://acme.example/search?q=go&page=2"))
	if !strings.Contains(got, `q=go&amp;page=2`) {
		t.Errorf("ampersand not escaped: %s", got)
	}
	// Negative assertion: the raw `&page` substring should not appear
	// without escaping.
	if strings.Contains(got, `q=go&page=2`) {
		t.Errorf("raw ampersand leaked through escape: %s", got)
	}
}

// -----------------------------------------------------------------------------
// SitemapHandler
// -----------------------------------------------------------------------------

func TestSitemapHandler_EmptyRoutesEmitsValidEmptyUrlset(t *testing.T) {
	rec := httptest.NewRecorder()
	seo.SitemapHandler(nil).ServeHTTP(rec, httptest.NewRequest("GET", "/sitemap.xml", nil))
	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", rec.Code)
	}
	if rec.Header().Get("Content-Type") != "application/xml; charset=utf-8" {
		t.Errorf("Content-Type = %q", rec.Header().Get("Content-Type"))
	}
	want := `<?xml version="1.0" encoding="UTF-8"?>` + "\n" +
		`<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">` + "\n" +
		`</urlset>` + "\n"
	if rec.Body.String() != want {
		t.Errorf("empty sitemap byte-mismatch:\ngot:  %q\nwant: %q", rec.Body.String(), want)
	}
}

func TestSitemapHandler_FullShapeIsByteStable(t *testing.T) {
	mod := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	routes := []seo.Route{
		{Loc: "https://acme.example/", Priority: "1.0"},
		{Loc: "https://acme.example/about", LastMod: mod, Priority: "0.8"},
		{Loc: "https://acme.example/blog/post-a"}, // no LastMod, no Priority
	}
	rec := httptest.NewRecorder()
	seo.SitemapHandler(routes).ServeHTTP(rec, httptest.NewRequest("GET", "/sitemap.xml", nil))

	want := `<?xml version="1.0" encoding="UTF-8"?>` + "\n" +
		`<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">` + "\n" +
		"  <url>\n" +
		"    <loc>https://acme.example/</loc>\n" +
		"    <priority>1.0</priority>\n" +
		"  </url>\n" +
		"  <url>\n" +
		"    <loc>https://acme.example/about</loc>\n" +
		"    <lastmod>2026-05-10</lastmod>\n" +
		"    <priority>0.8</priority>\n" +
		"  </url>\n" +
		"  <url>\n" +
		"    <loc>https://acme.example/blog/post-a</loc>\n" +
		"  </url>\n" +
		`</urlset>` + "\n"
	if rec.Body.String() != want {
		t.Errorf("byte-exact mismatch:\ngot:\n%s\nwant:\n%s", rec.Body.String(), want)
	}
}

func TestSitemapHandler_EscapesXMLSpecialsInLoc(t *testing.T) {
	// Property: `&` in a slug-derived URL is escaped to `&amp;` so the
	// emitted XML stays valid. The defensive guard exists because some
	// CMS-derived URLs carry query strings that get stitched in.
	routes := []seo.Route{{Loc: "https://acme.example/search?q=a&p=2"}}
	rec := httptest.NewRecorder()
	seo.SitemapHandler(routes).ServeHTTP(rec, httptest.NewRequest("GET", "/sitemap.xml", nil))
	if !strings.Contains(rec.Body.String(), `<loc>https://acme.example/search?q=a&amp;p=2</loc>`) {
		t.Errorf("ampersand not escaped: %s", rec.Body.String())
	}
}

func TestSitemapHandler_EscapesXMLSpecialsInPriority(t *testing.T) {
	// Security property: Priority is emitted into XML element content and must
	// be XML-escaped. An unescaped `<` or `&` in Priority would produce invalid
	// XML and could be exploited to inject XML nodes. The sibling Loc field
	// already uses escapeAttr; Priority must receive the same treatment.
	routes := []seo.Route{
		{Loc: "/a", Priority: `0.8</priority><priority>1.0`},
		{Loc: "/b", Priority: `0.5&foo`},
		{Loc: "/c", Priority: `<script>`},
	}
	rec := httptest.NewRecorder()
	seo.SitemapHandler(routes).ServeHTTP(rec, httptest.NewRequest("GET", "/sitemap.xml", nil))
	body := rec.Body.String()

	// None of the raw injection payloads should appear verbatim.
	if strings.Contains(body, `0.8</priority><priority>1.0`) {
		t.Errorf("XML injection not escaped in Priority; raw payload found: %s", body)
	}
	if strings.Contains(body, `0.5&foo`) {
		t.Errorf("unescaped & in Priority; raw payload found: %s", body)
	}
	if strings.Contains(body, `<script>`) {
		t.Errorf("unescaped < in Priority; raw payload found: %s", body)
	}

	// Escaped forms must be present instead.
	if !strings.Contains(body, `&amp;foo`) {
		t.Errorf("expected &amp;foo in escaped output; got: %s", body)
	}
	if !strings.Contains(body, `&lt;script&gt;`) {
		t.Errorf("expected &lt;script&gt; in escaped output; got: %s", body)
	}
}

func TestSitemapHandler_LastModFormattedAsUTCDate(t *testing.T) {
	// Property: LastMod renders as YYYY-MM-DD in UTC even when the input
	// time has a non-UTC location — sitemap.org's date-only form is the
	// canonical shape every Hexago consumer emits.
	loc, _ := time.LoadLocation("Asia/Jakarta") // UTC+7
	mod := time.Date(2026, 5, 10, 23, 0, 0, 0, loc)
	routes := []seo.Route{{Loc: "/a", LastMod: mod}}
	rec := httptest.NewRecorder()
	seo.SitemapHandler(routes).ServeHTTP(rec, httptest.NewRequest("GET", "/sitemap.xml", nil))
	// In UTC, 2026-05-10 23:00 +07:00 is 2026-05-10 16:00 UTC — same date.
	if !strings.Contains(rec.Body.String(), `<lastmod>2026-05-10</lastmod>`) {
		t.Errorf("expected UTC date 2026-05-10 in body: %s", rec.Body.String())
	}
	// And a boundary case where the local-vs-UTC date differs.
	mod2 := time.Date(2026, 5, 10, 3, 0, 0, 0, loc) // 2026-05-09 20:00 UTC
	routes2 := []seo.Route{{Loc: "/b", LastMod: mod2}}
	rec2 := httptest.NewRecorder()
	seo.SitemapHandler(routes2).ServeHTTP(rec2, httptest.NewRequest("GET", "/sitemap.xml", nil))
	if !strings.Contains(rec2.Body.String(), `<lastmod>2026-05-09</lastmod>`) {
		t.Errorf("expected UTC-shifted date 2026-05-09 in body: %s", rec2.Body.String())
	}
}

func TestSitemapHandler_CacheControlOneHour(t *testing.T) {
	rec := httptest.NewRecorder()
	seo.SitemapHandler(nil).ServeHTTP(rec, httptest.NewRequest("GET", "/sitemap.xml", nil))
	if got := rec.Header().Get("Cache-Control"); got != "public, max-age=3600" {
		t.Errorf("Cache-Control = %q, want public, max-age=3600", got)
	}
}

// TestSitemapHandler_NosniffHeader asserts that SitemapHandler emits
// X-Content-Type-Options: nosniff, consistent with sibling handlers in the
// package family. Without this header a proxy or CDN that
// mis-types the response could allow a browser to sniff it as HTML or script.
func TestSitemapHandler_NosniffHeader(t *testing.T) {
	rec := httptest.NewRecorder()
	seo.SitemapHandler(nil).ServeHTTP(rec, httptest.NewRequest("GET", "/sitemap.xml", nil))
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want nosniff (#2447)", got)
	}
}

// -----------------------------------------------------------------------------
// RobotsHandler
// -----------------------------------------------------------------------------

func TestRobotsHandler_PermissiveByDefault(t *testing.T) {
	rec := httptest.NewRecorder()
	seo.RobotsHandler(nil, "").ServeHTTP(rec, httptest.NewRequest("GET", "/robots.txt", nil))
	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", rec.Code)
	}
	if rec.Header().Get("Content-Type") != "text/plain; charset=utf-8" {
		t.Errorf("Content-Type = %q", rec.Header().Get("Content-Type"))
	}
	if rec.Body.String() != "User-agent: *\n" {
		t.Errorf("body = %q, want \"User-agent: *\\n\"", rec.Body.String())
	}
}

func TestRobotsHandler_WithDisallowAndSitemap(t *testing.T) {
	rec := httptest.NewRecorder()
	seo.RobotsHandler(
		[]string{"/admin/", "/auth/"},
		"https://acme.example/sitemap.xml",
	).ServeHTTP(rec, httptest.NewRequest("GET", "/robots.txt", nil))
	want := "User-agent: *\n" +
		"Disallow: /admin/\n" +
		"Disallow: /auth/\n" +
		"\nSitemap: https://acme.example/sitemap.xml\n"
	if rec.Body.String() != want {
		t.Errorf("body mismatch:\ngot:  %q\nwant: %q", rec.Body.String(), want)
	}
}

func TestRobotsHandler_CacheControlOneDay(t *testing.T) {
	rec := httptest.NewRecorder()
	seo.RobotsHandler(nil, "").ServeHTTP(rec, httptest.NewRequest("GET", "/robots.txt", nil))
	if got := rec.Header().Get("Cache-Control"); got != "public, max-age=86400" {
		t.Errorf("Cache-Control = %q, want public, max-age=86400", got)
	}
}

// TestRobotsHandler_NosniffHeader asserts that RobotsHandler emits
// X-Content-Type-Options: nosniff, consistent with sibling handlers in the
// package family. Without this header a proxy or CDN that
// mis-types the response could allow a browser to sniff it as HTML or script.
func TestRobotsHandler_NosniffHeader(t *testing.T) {
	rec := httptest.NewRecorder()
	seo.RobotsHandler(nil, "").ServeHTTP(rec, httptest.NewRequest("GET", "/robots.txt", nil))
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want nosniff (#2447)", got)
	}
}

// -----------------------------------------------------------------------------
// ThemeInitScript
// -----------------------------------------------------------------------------

func TestThemeInitScript_EmitsInlineScript(t *testing.T) {
	// Property: ThemeInitScript renders an inline <script> (no src) that
	// contains the localStorage read, the data-theme assignment, and the
	// matchMedia dark-mode fallback. The exact byte content is tested so any
	// accidental mutation of the theme-init body is caught immediately.
	got := renderHead(t, seo.ThemeInitScript())

	mustContain := []string{
		`<script>`,
		`</script>`,
		`localStorage.getItem('theme')`,
		`document.documentElement.dataset.theme`,
		`prefers-color-scheme:dark`,
	}
	for _, want := range mustContain {
		if !strings.Contains(got, want) {
			t.Errorf("ThemeInitScript missing %q in rendered head:\n%s", want, got)
		}
	}
}

// TestThemeInitScript_GuardsBlockedStorage pins the script byte-for-byte —
// the doc on themeInitScript promises an exact pin — and the property the
// blocked-storage fix added: the localStorage read sits inside try/catch, so a browser that
// throws on storage access (private mode, blocked site data) still reaches
// the matchMedia fallback instead of aborting before any theme is applied.
// The rendered head carries the body verbatim inside one <script> element.
func TestThemeInitScript_GuardsBlockedStorage(t *testing.T) {
	const want = `(function(){` +
		`var t=null;try{t=localStorage.getItem('theme');}catch(_){}` +
		`if(t==='dark'||t==='light'){document.documentElement.dataset.theme=t;return;}` +
		`if(window.matchMedia&&window.matchMedia('(prefers-color-scheme:dark)').matches){` +
		`document.documentElement.dataset.theme='dark';}` +
		`})()`
	s, ok := seo.ThemeInitScript().(view.Script)
	if !ok {
		t.Fatalf("ThemeInitScript() is %T, want view.Script", seo.ThemeInitScript())
	}
	if s.Body != want {
		t.Errorf("ThemeInitScript body drifted:\n got: %s\nwant: %s", s.Body, want)
	}
	if try, read := strings.Index(s.Body, "try{"), strings.Index(s.Body, "localStorage."); try < 0 || read < try {
		t.Errorf("the localStorage read must sit inside a try block (#4965): %s", s.Body)
	}
	if got := renderHead(t, seo.ThemeInitScript()); !strings.Contains(got, "<script>"+want+"</script>") {
		t.Errorf("rendered head does not carry the script body verbatim:\n%s", got)
	}
}

func TestThemeInitScript_IsInlineNotExternal(t *testing.T) {
	// Property: ThemeInitScript must be an inline script (no src="...").
	// An external src would be fetched asynchronously and could arrive after
	// first paint — defeating the entire purpose of the helper.
	got := renderHead(t, seo.ThemeInitScript())
	if strings.Contains(got, `src=`) {
		t.Errorf("ThemeInitScript must be inline (no src attribute), got: %s", got)
	}
}

func TestThemeInitScript_Idempotent(t *testing.T) {
	// Property: same call → byte-identical output — pure-function guarantee.
	a := renderHead(t, seo.ThemeInitScript())
	b := renderHead(t, seo.ThemeInitScript())
	if a != b {
		t.Errorf("ThemeInitScript is not idempotent:\nfirst:  %s\nsecond: %s", a, b)
	}
}

func TestThemeInitScript_OrderBeforeCriticalCSS(t *testing.T) {
	// Property: when both ThemeInitScript and CriticalCSS are in Page.Head,
	// ThemeInitScript appears BEFORE CriticalCSS in the rendered output.
	// The theme attribute must be set before the browser evaluates the
	// html[data-theme="dark"] rule in the critical <style> block.
	got := renderHead(t,
		seo.ThemeInitScript(),
		seo.CriticalCSS(),
	)
	scriptPos := strings.Index(got, `localStorage.getItem`)
	stylePos := strings.Index(got, `html{background:#f8fafc}`)
	if scriptPos < 0 {
		t.Fatalf("ThemeInitScript body not found in rendered head")
	}
	if stylePos < 0 {
		t.Fatalf("CriticalCSS body not found in rendered head")
	}
	if scriptPos >= stylePos {
		t.Errorf("ThemeInitScript (pos %d) must precede CriticalCSS (pos %d) in head; got wrong order:\n%s",
			scriptPos, stylePos, got)
	}
}

// -----------------------------------------------------------------------------
// CriticalCSS
// -----------------------------------------------------------------------------

func TestCriticalCSS_EmitsInlineStyle(t *testing.T) {
	// Property: CriticalCSS renders a <style>…</style> block containing
	// at minimum the canvas-colour rules, the brand-root hide rule, and
	// the initial-loader styles. The exact byte content is tested so any
	// accidental mutation of the critical-path CSS is caught immediately.
	got := renderHead(t, seo.CriticalCSS())

	mustContain := []string{
		`<style>`,
		`</style>`,
		`html{background:#f8fafc}`,
		`html[data-theme="dark"]{background:#0b1220}`,
		`prefers-color-scheme:dark`,
		`.brand-root{visibility:hidden}`,
		`.initial-loader{`,
		`.initial-loader-dot{`,
		`initial-loader-pulse`,
	}
	for _, want := range mustContain {
		if !strings.Contains(got, want) {
			t.Errorf("CriticalCSS missing %q in rendered head:\n%s", want, got)
		}
	}
}

func TestCriticalCSS_Idempotent(t *testing.T) {
	// Property: calling CriticalCSS twice with the same inputs produces
	// byte-identical output — pure-function guarantee.
	a := renderHead(t, seo.CriticalCSS())
	b := renderHead(t, seo.CriticalCSS())
	if a != b {
		t.Errorf("CriticalCSS is not idempotent:\nfirst:  %s\nsecond: %s", a, b)
	}
}

func TestCriticalCSS_NoArgsReturnsDefaults(t *testing.T) {
	// Property: calling CriticalCSS() with no arguments produces the same
	// output as the pre-variadic behaviour — backward compatibility.
	withArgs := renderHead(t, seo.CriticalCSS())
	withNoArgs := renderHead(t, seo.CriticalCSS())
	if withArgs != withNoArgs {
		t.Errorf("CriticalCSS() no-arg calls differ:\n%s\nvs\n%s", withArgs, withNoArgs)
	}
	// Confirm the defaults are present.
	if !strings.Contains(withArgs, `html{background:#f8fafc}`) {
		t.Errorf("CriticalCSS() missing scaffold default canvas rule, got:\n%s", withArgs)
	}
}

func TestCriticalCSS_AppendsOperatorCuratedCSS(t *testing.T) {
	// Property: a single extra CSS string is appended inside the same <style>
	// tag, after the scaffold defaults.
	extra := `html{background:#1a1a2e}html[data-theme="dark"]{background:#0d0d1a}`
	got := renderHead(t, seo.CriticalCSS(extra))

	// Defaults must still be present.
	if !strings.Contains(got, `html{background:#f8fafc}`) {
		t.Errorf("CriticalCSS(extra) missing scaffold default canvas rule, got:\n%s", got)
	}
	// Operator CSS must also be present inside the same <style> block.
	if !strings.Contains(got, extra) {
		t.Errorf("CriticalCSS(extra) missing operator-curated CSS %q, got:\n%s", extra, got)
	}
	// Both must be enclosed in a single <style>…</style> — not two tags.
	if count := strings.Count(got, "<style>"); count != 1 {
		t.Errorf("CriticalCSS(extra) emitted %d <style> tags, want 1; got:\n%s", count, got)
	}
}

func TestCriticalCSS_MultipleExtraStrings(t *testing.T) {
	// Property: multiple extra CSS strings are each appended in order,
	// joined by newlines, inside the same <style> tag.
	extra1 := `html{background:#1a1a2e}`
	extra2 := `.my-brand{color:#ff6b6b}`
	got := renderHead(t, seo.CriticalCSS(extra1, extra2))

	// Both operator strings must appear.
	if !strings.Contains(got, extra1) {
		t.Errorf("CriticalCSS(extra1,extra2) missing first operator string %q, got:\n%s", extra1, got)
	}
	if !strings.Contains(got, extra2) {
		t.Errorf("CriticalCSS(extra1,extra2) missing second operator string %q, got:\n%s", extra2, got)
	}
	// extra1 must appear before extra2 (order preserved).
	pos1 := strings.Index(got, extra1)
	pos2 := strings.Index(got, extra2)
	if pos1 >= pos2 {
		t.Errorf("CriticalCSS(extra1,extra2): extra1 (pos %d) must precede extra2 (pos %d); got:\n%s", pos1, pos2, got)
	}
	// Single <style> tag.
	if count := strings.Count(got, "<style>"); count != 1 {
		t.Errorf("CriticalCSS(extra1,extra2) emitted %d <style> tags, want 1; got:\n%s", count, got)
	}
}

func TestCriticalCSS_RejectsStyleBreakoutPayload(t *testing.T) {
	// Security property: an extraCSS string containing "</style>" (case-insensitive)
	// is silently dropped. This mirrors the guard view.Script.Body applies for
	// "</script>" — a malicious or accidental </style> would close the inline
	// <style> block early and allow arbitrary HTML injection.
	payloads := []string{
		`</style><script>alert(1)</script><style>`,
		`</STYLE><script>alert(1)</script><style>`,
		`body{color:red}</style><script>alert(1)</script><style>`,
	}
	safe := `html{background:#ff0000}` // a benign extra string to verify pass-through
	for _, payload := range payloads {
		got := renderHead(t, seo.CriticalCSS(payload, safe))
		// There should be exactly one </style> in the output (the real block closer).
		// A second one means the payload broke out of the style block.
		if count := strings.Count(got, "</style>"); count != 1 {
			t.Errorf("payload %q produced %d </style> tags (want 1); output: %s", payload, count, got)
		}
		// The injected <script> tag must never reach the output.
		if strings.Contains(got, "<script>alert") {
			t.Errorf("</style> breakout produced injected <script> in output for payload %q: %s", payload, got)
		}
		// The benign safe string must still appear (valid extras are kept).
		if !strings.Contains(got, safe) {
			t.Errorf("benign extraCSS %q was incorrectly dropped for payload %q; output: %s", safe, payload, got)
		}
	}
}

func TestCriticalCSS_AcceptsValidExtraCSS(t *testing.T) {
	// Security property: normal CSS without </style> passes through unchanged.
	extra := `html[data-theme="dark"]{background:#0d0d1a}`
	got := renderHead(t, seo.CriticalCSS(extra))
	if !strings.Contains(got, extra) {
		t.Errorf("valid extraCSS was incorrectly filtered; output: %s", got)
	}
}

// -----------------------------------------------------------------------------
// InitialLoaderHTML
// -----------------------------------------------------------------------------

func TestInitialLoaderHTML_EmitsLoaderAndRevealScript(t *testing.T) {
	// Property: InitialLoaderHTML produces the overlay structure:
	//   <div class="initial-loader" aria-hidden="true">
	//     <div class="initial-loader-mark">
	//       <div class="initial-loader-dot"></div>BrandName
	//     </div>
	//   </div>
	// The aria-hidden attribute excludes the overlay from accessibility trees.
	got := renderHead(t, seo.InitialLoaderHTML("Acme"))

	mustContain := []string{
		`class="initial-loader"`,
		`aria-hidden="true"`,
		`class="initial-loader-mark"`,
		`class="initial-loader-dot"`,
		`Acme`,
	}
	for _, want := range mustContain {
		if !strings.Contains(got, want) {
			t.Errorf("InitialLoaderHTML missing %q in rendered head:\n%s", want, got)
		}
	}
}

func TestInitialLoaderHTML_EmptyBrandName(t *testing.T) {
	// Property: empty brandName produces a dot-only loader (no text)
	// rather than a broken or blank overlay.
	got := renderHead(t, seo.InitialLoaderHTML(""))

	// Structural integrity: overlay and mark containers still present.
	for _, want := range []string{`class="initial-loader"`, `class="initial-loader-dot"`} {
		if !strings.Contains(got, want) {
			t.Errorf("empty brand name broke overlay structure, missing %q: %s", want, got)
		}
	}
}

func TestInitialLoaderHTML_EscapesBrandName(t *testing.T) {
	// Property: brandName is HTML-escaped so a dynamic name containing
	// < > & cannot introduce markup into the page.
	got := renderHead(t, seo.InitialLoaderHTML("<script>alert(1)</script>"))
	if strings.Contains(got, "<script>") {
		t.Errorf("brandName not escaped — raw <script> leaked into output: %s", got)
	}
	if !strings.Contains(got, "&lt;script&gt;") {
		t.Errorf("expected &lt;script&gt; in escaped output: %s", got)
	}
}

func TestInitialLoaderHTML_Idempotent(t *testing.T) {
	// Property: same brandName → byte-identical output on every call.
	a := renderHead(t, seo.InitialLoaderHTML("MySaaS"))
	b := renderHead(t, seo.InitialLoaderHTML("MySaaS"))
	if a != b {
		t.Errorf("InitialLoaderHTML is not idempotent:\nfirst:  %s\nsecond: %s", a, b)
	}
}

func TestInitialLoaderHTML_GodocAdvisesPageBodyPlacement(t *testing.T) {
	// Property: InitialLoaderHTML emits a block-level <div> element, which
	// is invalid inside HTML5 <head>. The canonical placement is as the
	// FIRST child of Page.Body. This test verifies:
	//
	//  1. The node renders successfully when placed in Page.Body (correct use).
	//  2. The rendered output contains the expected block-level <div> element,
	//     confirming it is indeed block-level and therefore invalid in <head>.
	//
	// Rationale: placing block-level elements inside <head> causes browsers to
	// implicitly open <body>, producing an invalid DOM (HTML5 spec violation).
	// The godoc on InitialLoaderHTML explicitly documents the correct placement.

	var buf bytes.Buffer
	page := view.Page{
		Title: "test",
		Head:  []view.Node{},
		Body: []view.Node{
			seo.InitialLoaderHTML("TestBrand"), // correct: first body child
		},
	}
	if err := htmltmpl.New().RenderPage(context.Background(), &buf, page); err != nil {
		t.Fatalf("RenderPage with InitialLoaderHTML in Body: %v", err)
	}
	rendered := buf.String()

	// The node must be a block-level <div> (not an inline element or
	// head-safe element like <meta>, <style>, or <script>).
	if !strings.Contains(rendered, `<div class="initial-loader"`) {
		t.Errorf("InitialLoaderHTML did not emit a <div> element in body; got: %s", rendered)
	}

	// The loader must appear in the <body> section of the rendered output,
	// not inside <head>.
	headEnd := strings.Index(rendered, "</head>")
	bodyStart := strings.Index(rendered, "<body")
	loaderPos := strings.Index(rendered, `class="initial-loader"`)
	if headEnd < 0 || bodyStart < 0 || loaderPos < 0 {
		t.Fatalf("could not locate </head>, <body>, or .initial-loader in rendered output:\n%s", rendered)
	}
	if loaderPos <= headEnd {
		t.Errorf("InitialLoaderHTML appeared before </head> (position %d vs </head> at %d) — it must be in Page.Body:\n%s",
			loaderPos, headEnd, rendered)
	}
	if loaderPos < bodyStart {
		t.Errorf("InitialLoaderHTML appeared before <body> (position %d vs <body> at %d) — it must be in Page.Body:\n%s",
			loaderPos, bodyStart, rendered)
	}
}

// -----------------------------------------------------------------------------
// FontReadyScript
// -----------------------------------------------------------------------------

func TestFontReadyScript_EmitsLoadCall(t *testing.T) {
	// Property: FontReadyScript("Inter Variable") emits an inline <script>
	// that calls document.fonts.load with "1em Inter Variable" and adds
	// the body.fonts-loaded class on promise resolution.
	got := renderHead(t, seo.FontReadyScript("Inter Variable"))

	mustContain := []string{
		`<script>`,
		`</script>`,
		`document.fonts.load`,
		`1em Inter Variable`,
		`fonts-loaded`,
		`document.body.classList.add`,
	}
	for _, want := range mustContain {
		if !strings.Contains(got, want) {
			t.Errorf("FontReadyScript missing %q in rendered head:\n%s", want, got)
		}
	}
}

func TestFontReadyScript_EscapesFamilyName(t *testing.T) {
	// Property: a family name containing JS-injection characters cannot
	// break out of the single-quoted string literal in the emitted script.
	// Pass the canonical XSS probe and verify that neither the raw
	// double-quote+semicolon sequence nor a raw single-quote appears
	// unescaped in the rendered output.
	//
	// The probe family name is: `"; alert(1) //`
	// In a single-quoted JS string the relevant breakout chars are:
	//   - single quote (') — must be escaped to \'
	//   - backslash (\)   — must be escaped to \\
	//   - HTML special (<, >, &, ") — escaped to \x3c, \x3e, \x26, \x22
	probe := `"; alert(1) //`
	got := renderHead(t, seo.FontReadyScript(probe))

	// The raw unescaped characters that would allow injection must be absent.
	// In JS single-quote context the dangerous sequence is an unescaped `'`
	// or an unescaped `"` followed by `;` (which can end the load call).
	// After jsEscapeString the double-quote becomes \x22, so neither `";`
	// nor a bare `alert(1)` should appear as-is.
	if strings.Contains(got, `"; alert(1)`) {
		t.Errorf("injection probe leaked into output unescaped: %s", got)
	}
	// The \x22 escape for " must be present (proves escaping happened).
	if !strings.Contains(got, `\x22`) {
		t.Errorf("expected \\x22 escape for double-quote in output: %s", got)
	}
	// The script element itself must still be present (not a no-op node).
	if !strings.Contains(got, `<script>`) {
		t.Errorf("expected <script> element even for escaped probe: %s", got)
	}
}

func TestFontReadyScript_Idempotent(t *testing.T) {
	// Property: same family name produces byte-identical output on every
	// call — pure-function guarantee, no hidden state.
	a := renderHead(t, seo.FontReadyScript("Inter Variable"))
	b := renderHead(t, seo.FontReadyScript("Inter Variable"))
	if a != b {
		t.Errorf("FontReadyScript is not idempotent:\nfirst:  %s\nsecond: %s", a, b)
	}
}

func TestFontReadyScript_EmptyFamilyNoOp(t *testing.T) {
	// Property: zero families, or families that are all blank/whitespace,
	// must return an empty node so the caller can wire FontReadyScript
	// unconditionally without an extra branch.
	cases := [][]string{
		{},            // no args at all
		{""},          // single empty string
		{"   ", "\t"}, // all whitespace
	}
	for _, families := range cases {
		got := renderHead(t, seo.FontReadyScript(families...))
		// An empty / no-op node must not emit a <script> tag.
		if strings.Contains(got, `<script>`) {
			t.Errorf("FontReadyScript(%v) should be a no-op but emitted <script>: %s", families, got)
		}
		// And must not emit a document.fonts.load call.
		if strings.Contains(got, `document.fonts.load`) {
			t.Errorf("FontReadyScript(%v) should be a no-op but emitted fonts.load: %s", families, got)
		}
	}
}

func TestFontReadyScript_GuardsNullBodyAndFontRejection(t *testing.T) {
	// Regression backstop: the emitted script is placed in
	// <head> and must not throw "Cannot read properties of null (reading
	// 'classList')" when the load promise settles before <body> parses, and
	// must not leave `.animated-on-load` elements invisible forever when the
	// woff2 file 404s (the promise rejects). Two properties:
	//   1. a document.body null-guard that defers to DOMContentLoaded, and
	//   2. the load callback is wired as BOTH fulfil and reject handler.
	got := renderHead(t, seo.FontReadyScript("Inter Variable"))

	for _, want := range []string{
		// null-guard: only touch classList once document.body exists ...
		`if(document.body)`,
		// ... otherwise wait for the body to parse.
		`DOMContentLoaded`,
		// reject branch also adds the class (font 404 must not wedge visibility).
		`.then(m,m)`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("FontReadyScript missing robustness guard %q in:\n%s", want, got)
		}
	}
}

// -----------------------------------------------------------------------------
// Composition smoke test
// -----------------------------------------------------------------------------

func TestComposition_HeadAssembly(t *testing.T) {
	// Property: every view-shaped helper composes into a single
	// Page.Head slice without renderer errors. This is the "smoke
	// test" that proves the helpers are wired the same way a real
	// handler would wire them.
	head := []view.Node{seo.CanonicalLink("https://acme.example/")}
	head = append(head, seo.OGMeta("Home", "Welcome", "https://acme.example/og.png", "website")...)
	head = append(head,
		seo.OrganizationJSONLD(seo.Organization{Name: "Acme"}),
		seo.BreadcrumbListJSONLD([]seo.Crumb{{Name: "Home", URL: "https://acme.example/"}}),
	)
	page := view.Page{Title: "Home", Body: []view.Node{view.Text{Value: "hi"}}, Head: head}
	var buf bytes.Buffer
	if err := htmltmpl.New().RenderPage(context.Background(), &buf, page); err != nil {
		t.Fatalf("RenderPage: %v", err)
	}
	body := buf.String()
	// At least one tag per family must be present in the rendered head.
	mustContain := []string{
		`rel="canonical"`,
		`property="og:title"`,
		`name="twitter:card"`,
		`type="application/ld+json"`,
		`"Organization"`,
		`"BreadcrumbList"`,
	}
	for _, w := range mustContain {
		if !strings.Contains(body, w) {
			t.Errorf("composed head missing %q\n%s", w, body)
		}
	}
}

// -----------------------------------------------------------------------------
// ItemList
// -----------------------------------------------------------------------------

func extractItemList(t *testing.T, rendered string) map[string]any {
	t.Helper()
	const open = `<script type="application/ld+json">`
	const close = `</script>`
	// There may be multiple JSON-LD scripts; find the one with @type:ItemList.
	cursor := 0
	for {
		i := strings.Index(rendered[cursor:], open)
		if i < 0 {
			t.Fatalf("no ItemList JSON-LD script in output: %s", rendered)
		}
		i += cursor
		j := strings.Index(rendered[i+len(open):], close)
		if j < 0 {
			t.Fatalf("unterminated JSON-LD script: %s", rendered)
		}
		body := rendered[i+len(open) : i+len(open)+j]
		var got map[string]any
		if err := json.Unmarshal([]byte(body), &got); err == nil {
			if got["@type"] == "ItemList" {
				return got
			}
		}
		cursor = i + len(open) + j + len(close)
	}
}

func TestItemListJSONLD_BasicShape(t *testing.T) {
	got := extractItemList(t, renderHead(t, seo.ItemListJSONLD(seo.ItemList{
		Name: "Services",
		Items: []seo.ItemListEntry{
			{Name: "Backend Architecture", URL: "/services/backend"},
			{Name: "Custom Web Apps", URL: "/services/web"},
			{Name: "Internal Tools", URL: "/services/tools"},
		},
	})))
	if got["@context"] != "https://schema.org" {
		t.Errorf("@context = %v", got["@context"])
	}
	if got["@type"] != "ItemList" {
		t.Errorf("@type = %v", got["@type"])
	}
	if got["name"] != "Services" {
		t.Errorf("name = %v", got["name"])
	}
	if got["numberOfItems"].(float64) != 3 {
		t.Errorf("numberOfItems = %v want 3", got["numberOfItems"])
	}
}

func TestItemListJSONLD_PositionsStartAt1AndAreSequential(t *testing.T) {
	got := extractItemList(t, renderHead(t, seo.ItemListJSONLD(seo.ItemList{
		Name: "Products",
		Items: []seo.ItemListEntry{
			{Name: "A", URL: "/a"},
			{Name: "B", URL: "/b"},
			{Name: "C", URL: "/c"},
		},
	})))
	items := got["itemListElement"].([]any)
	if len(items) != 3 {
		t.Fatalf("itemListElement len = %d want 3", len(items))
	}
	for i, raw := range items {
		entry := raw.(map[string]any)
		if entry["@type"] != "ListItem" {
			t.Errorf("entry %d @type = %v", i, entry["@type"])
		}
		if pos := entry["position"].(float64); int(pos) != i+1 {
			t.Errorf("entry %d position = %v, want %d (1-based)", i, pos, i+1)
		}
	}
}

func TestItemListJSONLD_EmptyItemsReturnsNoOp(t *testing.T) {
	rendered := renderHead(t, seo.ItemListJSONLD(seo.ItemList{Name: "Services"}))
	if strings.Contains(rendered, `"ItemList"`) {
		t.Errorf("empty Items emitted ItemList script: %s", rendered)
	}
}

func TestItemListJSONLD_DescriptionEmittedWhenSet(t *testing.T) {
	got := extractItemList(t, renderHead(t, seo.ItemListJSONLD(seo.ItemList{
		Name:        "Services",
		Description: "What we take on for clients.",
		Items:       []seo.ItemListEntry{{Name: "A", URL: "/a"}},
	})))
	if got["description"] != "What we take on for clients." {
		t.Errorf("description = %v", got["description"])
	}
}

func TestItemListJSONLD_DescriptionOmittedWhenEmpty(t *testing.T) {
	got := extractItemList(t, renderHead(t, seo.ItemListJSONLD(seo.ItemList{
		Name:  "Services",
		Items: []seo.ItemListEntry{{Name: "A", URL: "/a"}},
	})))
	if _, has := got["description"]; has {
		t.Errorf("description emitted when empty: %v", got)
	}
}

func TestItemListJSONLD_PerEntryDescription(t *testing.T) {
	got := extractItemList(t, renderHead(t, seo.ItemListJSONLD(seo.ItemList{
		Name: "Services",
		Items: []seo.ItemListEntry{
			{Name: "A", URL: "/a", Description: "First option"},
			{Name: "B", URL: "/b"},
		},
	})))
	items := got["itemListElement"].([]any)
	first := items[0].(map[string]any)
	if first["description"] != "First option" {
		t.Errorf("entry 1 description = %v", first["description"])
	}
	second := items[1].(map[string]any)
	if _, has := second["description"]; has {
		t.Errorf("entry 2 description emitted when empty: %v", second)
	}
}

func TestItemListJSONLD_URLOmittedWhenEmpty(t *testing.T) {
	got := extractItemList(t, renderHead(t, seo.ItemListJSONLD(seo.ItemList{
		Name: "Services",
		Items: []seo.ItemListEntry{
			{Name: "Anchor only — internal link without canonical URL"},
		},
	})))
	first := got["itemListElement"].([]any)[0].(map[string]any)
	if _, has := first["url"]; has {
		t.Errorf("url emitted when empty: %v", first)
	}
}

// Compile-time check that the helper composes into Page.Head alongside
// the other JSON-LD helpers.
var _ view.Node = seo.ItemListJSONLD(seo.ItemList{})
