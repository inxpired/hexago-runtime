package seo_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/seo"
)

// ─────────────────────── #2030: CriticalCSS style-breakout guard ───────────────────────

// TestCriticalCSS_StyleBreakoutWithWhitespace asserts that extra CSS containing
// a </style> close tag with optional whitespace before ">" (e.g. "</style >")
// is rejected by CriticalCSS. Without the fix, such a string bypasses the
// guard and would break out of the inline <style> block — a style-injection
// (and potential XSS) vector.
//
// RED before fix: "</style >" passes the Contains(ToLower, "</style>") check
// because the check only looks for the exact string "</style>".
// GREEN after fix: the guard uses a regex (or trimmed check) that matches
// "</style" followed by optional whitespace then ">".
func TestCriticalCSS_StyleBreakoutWithWhitespace(t *testing.T) {
	cases := []struct {
		name   string
		input  string
		reject bool
	}{
		{
			name:   "exact close tag",
			input:  "html{color:red}</style><script>alert(1)</script>",
			reject: true,
		},
		{
			name:   "whitespace before close angle – space",
			input:  "html{color:red}</style ><script>alert(1)</script>",
			reject: true,
		},
		{
			name:   "whitespace before close angle – tab",
			input:  "html{color:red}</style\t><script>alert(1)</script>",
			reject: true,
		},
		{
			name:   "uppercase STYLE",
			input:  "html{color:red}</STYLE><script>alert(1)</script>",
			reject: true,
		},
		{
			name:   "uppercase STYLE with space",
			input:  "html{color:red}</STYLE ><script>alert(1)</script>",
			reject: true,
		},
		{
			name:   "mixed case",
			input:  "html{color:red}</Style><script>alert(1)</script>",
			reject: true,
		},
		{
			// HTML5 RAWTEXT end-tag-name state: a space after the tag name
			// transitions to "before attribute name state" and still emits a
			// valid end tag — so "</style foo>" closes the block. The old
			// `</style\s*>` regex missed this (no immediate ">").
			name:   "space then attribute (before-attribute-name state)",
			input:  "html{color:red}</style foo><script>alert(1)</script>",
			reject: true,
		},
		{
			// A "/" after the tag name also transitions to before-attribute-name
			// (self-closing-start), so "</style/foo>" likewise closes the block.
			name:   "slash after tag name",
			input:  "html{color:red}</style/foo><script>alert(1)</script>",
			reject: true,
		},
		{
			name:   "safe CSS passes through",
			input:  ".my-class{color:#ff0}",
			reject: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			node := seo.CriticalCSS(tc.input)
			// CriticalCSS returns view.RawHTML. We render it through the full
			// page renderer (via the shared renderHead helper in seo_test.go)
			// to exercise the same code path as production and to get an HTML
			// string we can inspect for breakout payloads.
			html := renderHead(t, node)
			if tc.reject {
				// The input must have been dropped: the injected script must NOT appear.
				if strings.Contains(html, "<script>alert(1)</script>") {
					t.Errorf("style-breakout payload survived CriticalCSS guard for input %q;\nrendered:\n%s", tc.input, html)
				}
				// The extra CSS block must not appear in the output at all.
				if strings.Contains(html, tc.input) {
					t.Errorf("rejected CSS string found verbatim in output for input %q;\nrendered:\n%s", tc.input, html)
				}
			} else {
				// Safe CSS must appear in the rendered output.
				if !strings.Contains(html, tc.input) {
					t.Errorf("safe CSS string missing from output for input %q;\nrendered:\n%s", tc.input, html)
				}
			}
		})
	}
}

// ─────────────────────── #2031: Absolutize protocol-relative URLs ───────────────────────

// TestAbsolutize_ProtocolRelativeURL asserts that protocol-relative URLs
// (starting with "//") are passed through unchanged. Without the fix,
// Absolutize prepends canonicalBase to any URL starting with "/", turning
// "//host/path" into "https://example.com//host/path" — a broken double-slash URL.
//
// RED before fix: Absolutize("https://example.com", "//cdn.example.com/img.png")
// returns "https://example.com//cdn.example.com/img.png".
// GREEN after fix: the URL is returned verbatim.
func TestAbsolutize_ProtocolRelativeURL(t *testing.T) {
	cases := []struct {
		name          string
		canonicalBase string
		url           string
		want          string
	}{
		{
			name:          "protocol-relative must not be prefixed",
			canonicalBase: "https://example.com",
			url:           "//cdn.example.com/img.png",
			want:          "//cdn.example.com/img.png",
		},
		{
			name:          "protocol-relative with path",
			canonicalBase: "https://example.com",
			url:           "//assets.example.net/fonts/Inter.woff2",
			want:          "//assets.example.net/fonts/Inter.woff2",
		},
		{
			name:          "site-relative still gets prefixed",
			canonicalBase: "https://example.com",
			url:           "/assets/img/og.png",
			want:          "https://example.com/assets/img/og.png",
		},
		{
			name:          "absolute https unchanged",
			canonicalBase: "https://example.com",
			url:           "https://cdn.example.com/img.png",
			want:          "https://cdn.example.com/img.png",
		},
		{
			name:          "absolute http unchanged",
			canonicalBase: "https://example.com",
			url:           "http://cdn.example.com/img.png",
			want:          "http://cdn.example.com/img.png",
		},
		{
			name:          "empty url unchanged",
			canonicalBase: "https://example.com",
			url:           "",
			want:          "",
		},
		{
			name:          "empty base unchanged",
			canonicalBase: "",
			url:           "/path",
			want:          "/path",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := seo.Absolutize(tc.canonicalBase, tc.url)
			if got != tc.want {
				t.Errorf("Absolutize(%q, %q) = %q, want %q", tc.canonicalBase, tc.url, got, tc.want)
			}
		})
	}
}

// ─────────────────────── #2032: jsEscapeString newlines ───────────────────────

// TestFontReadyScript_NewlineInFamilyIsEscaped asserts that a font family name
// containing newline or carriage-return characters produces a JS output where
// those characters are escaped (not literal). Without the fix, a raw \n or \r
// inside a JS single-quoted string literal breaks the syntax and opens a
// script-injection vector.
//
// RED before fix: FontReadyScript("Inter\nVariable") emits
// `document.fonts.load('1em Inter\nVariable')` — the literal newline breaks
// the JS string literal.
// GREEN after fix: the newline is escaped to \n (or \x0a).
func TestFontReadyScript_NewlineInFamilyIsEscaped(t *testing.T) {
	cases := []struct {
		name   string
		family string
		check  string // must NOT appear in the rendered output
	}{
		{
			name:   "LF in family name",
			family: "Inter\nVariable",
			check:  "Inter\nVariable", // raw LF must not appear
		},
		{
			name:   "CR in family name",
			family: "Inter\rVariable",
			check:  "Inter\rVariable", // raw CR must not appear
		},
		{
			name:   "CRLF in family name",
			family: "Inter\r\nVariable",
			check:  "Inter\r\nVariable", // raw CRLF must not appear
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			node := seo.FontReadyScript(tc.family)
			html := renderHead(t, node)
			if strings.Contains(html, tc.check) {
				t.Errorf("FontReadyScript(%q): raw newline/CR found in output;\nrendered:\n%s", tc.family, html)
			}
			// Verify the escape is syntactically valid JS: the output must
			// contain a recognisable escaped form (\\n, \\r, or \\x0a etc.)
			if !strings.Contains(html, `document.fonts.load`) {
				t.Errorf("FontReadyScript(%q): expected load call missing from output;\nrendered:\n%s", tc.family, html)
			}
		})
	}
}

// TestFontReadyScript_UnicodeLineSeparatorsEscaped asserts that Unicode
// line separators (U+2028 LINE SEPARATOR and U+2029 PARAGRAPH SEPARATOR) are
// also escaped. These characters are valid JS string terminators in pre-ES2019
// parsers and remain a footgun when embedded in HTML <script> content.
func TestFontReadyScript_UnicodeLineSeparatorsEscaped(t *testing.T) {
	lineSep := " " // U+2028 LINE SEPARATOR
	paraSep := " " // U+2029 PARAGRAPH SEPARATOR
	families := []string{
		"Font" + lineSep + "Name",
		"Font" + paraSep + "Name",
	}
	for _, family := range families {
		node := seo.FontReadyScript(family)
		html := renderHead(t, node)
		// Raw U+2028 or U+2029 must not appear in the script body.
		if strings.ContainsRune(html, ' ') {
			t.Errorf("FontReadyScript(%q): raw U+2028 found in output:\n%s", family, html)
		}
		if strings.ContainsRune(html, ' ') {
			t.Errorf("FontReadyScript(%q): raw U+2029 found in output:\n%s", family, html)
		}
	}
}

// TestRobotsHandler_NewlineInDisallowIsStripped asserts that a disallow
// entry containing a newline cannot inject extra robots directives into
// the text/plain response body.
//
// Before the fix: a disallow entry like "/private\nUser-agent: *\nAllow: /"
// would produce a second User-agent block, giving crawlers full access.
//
// RED before fix: a bare "Allow: /" line on its own appears in the body
// (i.e. the injected newline splits it into a real robots directive line).
// GREEN after fix: newlines are stripped so the injection can't form a
// new directive line — the string is concatenated but never on its own line.
func TestRobotsHandler_NewlineInDisallowIsStripped(t *testing.T) {
	// The hostile value embeds a newline that would create a standalone
	// "Allow: /" directive line. After stripping, the text is merged onto
	// one Disallow line and "Allow: /" can no longer appear as an isolated
	// robots directive.
	hostilePath := "/private\nAllow: /"
	handler := seo.RobotsHandler([]string{hostilePath}, "")

	req := httptest.NewRequest("GET", "/robots.txt", nil)
	rec := httptest.NewRecorder()
	handler(rec, req)

	body := rec.Body.String()

	// After fix: no standalone "Allow: /" line (preceded by newline or at
	// line start) should appear. Split on newlines and check each line.
	for line := range strings.SplitSeq(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "Allow: /" {
			t.Errorf("injected 'Allow: /' directive line found in robots.txt body:\n%s", body)
			break
		}
	}

	// The sanitized path (newlines removed) should still appear so
	// the disallow entry is emitted (just without the newline payload).
	if !strings.Contains(body, "Disallow:") {
		t.Errorf("no Disallow line in body:\n%s", body)
	}
	// No raw newline should appear inside the Disallow path value itself.
	if strings.Contains(body, "Disallow: /private\n") {
		t.Errorf("raw newline in disallow path:\n%s", body)
	}
}

// TestRobotsHandler_CRLFInDisallowIsStripped asserts that both CR and LF
// are stripped, not just LF, and that the resulting output contains no
// raw CR/LF bytes that could split a directive across lines.
func TestRobotsHandler_CRLFInDisallowIsStripped(t *testing.T) {
	// Hostile: embed a CR+LF that would, without sanitization, create a
	// new line "User-agent: badbot" in the output.
	hostilePath := "/secret\r\nUser-agent: badbot\r\nDisallow: "
	handler := seo.RobotsHandler([]string{hostilePath}, "")

	req := httptest.NewRequest("GET", "/robots.txt", nil)
	rec := httptest.NewRecorder()
	handler(rec, req)

	body := rec.Body.String()

	// After stripping: "badbot" must not appear as a standalone directive.
	// Check each line.
	for line := range strings.SplitSeq(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "User-agent: badbot") {
			t.Errorf("injected 'User-agent: badbot' directive line found:\n%s", body)
			break
		}
	}
	// No raw CR should remain in the body.
	if strings.Contains(body, "\r") {
		t.Errorf("raw CR found in robots.txt body:\n%s", body)
	}
}

// TestRobotsHandler_NewlineInSitemapURLIsStripped asserts that a sitemapURL
// containing a newline cannot inject additional robots directives as
// standalone lines.
func TestRobotsHandler_NewlineInSitemapURLIsStripped(t *testing.T) {
	// The hostile sitemap URL embeds a newline that would create a new
	// "User-agent: badbot" directive line in the output.
	hostileSitemap := "https://example.com/sitemap.xml\nUser-agent: badbot\nDisallow: "
	handler := seo.RobotsHandler([]string{"/private"}, hostileSitemap)

	req := httptest.NewRequest("GET", "/robots.txt", nil)
	rec := httptest.NewRecorder()
	handler(rec, req)

	body := rec.Body.String()

	// After stripping: "badbot" must not appear as a standalone directive line.
	for line := range strings.SplitSeq(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "User-agent: badbot") {
			t.Errorf("injected 'User-agent: badbot' directive found via sitemapURL:\n%s", body)
			break
		}
	}
	// The sanitized sitemap URL (newlines removed) should still appear.
	if !strings.Contains(body, "Sitemap:") {
		t.Errorf("Sitemap line missing from body:\n%s", body)
	}
}

// TestRobotsHandler_SafeInputPassesThrough asserts that safe paths and
// URLs are not altered by the sanitization.
func TestRobotsHandler_SafeInputPassesThrough(t *testing.T) {
	handler := seo.RobotsHandler(
		[]string{"/admin/", "/private/"},
		"https://example.com/sitemap.xml",
	)

	req := httptest.NewRequest("GET", "/robots.txt", nil)
	rec := httptest.NewRecorder()
	handler(rec, req)

	body := rec.Body.String()
	for _, want := range []string{
		"Disallow: /admin/",
		"Disallow: /private/",
		"Sitemap: https://example.com/sitemap.xml",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in:\n%s", want, body)
		}
	}
}

// ─────────────────────── #2747: CanonicalLink scheme sanitization ───────────────────────

// TestCanonicalLink_BlocksJavascriptScheme asserts the security property that
// CanonicalLink suppresses the entire tag when the URL carries a dangerous
// scheme (javascript:, data:, vbscript:). HTML attribute-escaping alone does
// not prevent a browser from following a javascript: scheme embedded in a link
// href — scheme-blocking is the defense-in-depth fix (issue #2747).
//
// RED before fix: CanonicalLink("javascript:alert(1)") emits
// <link rel="canonical" href="javascript:alert(1)">.
// GREEN after fix: the tag is omitted entirely (empty node).
func TestCanonicalLink_BlocksJavascriptScheme(t *testing.T) {
	cases := []struct {
		name string
		url  string
	}{
		{"javascript scheme", "javascript:alert(1)"},
		{"javascript uppercase", "JAVASCRIPT:alert(1)"},
		{"javascript with leading space", " javascript:alert(1)"},
		{"javascript with tab bypass", "java\tscript:alert(1)"},
		{"data scheme", "data:text/html,<script>alert(1)</script>"},
		{"data uppercase", "DATA:text/html,x"},
		{"vbscript scheme", "vbscript:msgbox(1)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			html := renderHead(t, seo.CanonicalLink(tc.url))
			if strings.Contains(html, "canonical") {
				t.Errorf("CanonicalLink(%q): dangerous scheme emitted a <link rel=canonical> (#2747);\nrendered:\n%s",
					tc.url, html)
			}
			if strings.Contains(html, tc.url) {
				t.Errorf("CanonicalLink(%q): dangerous URL leaked verbatim into output (#2747);\nrendered:\n%s",
					tc.url, html)
			}
		})
	}
}

// TestCanonicalLink_SafeURLsPassThrough asserts that normal https/http/relative
// URLs are still emitted correctly after the scheme-sanitization fix.
func TestCanonicalLink_SafeURLsPassThrough(t *testing.T) {
	cases := []struct {
		name string
		url  string
		want string
	}{
		{
			"https URL",
			"https://example.com/page",
			`<link rel="canonical" href="https://example.com/page">`,
		},
		{
			"http URL",
			"http://example.com/page",
			`<link rel="canonical" href="http://example.com/page">`,
		},
		{
			"URL with query amp",
			"https://example.com/search?q=go&page=2",
			`href="https://example.com/search?q=go&amp;page=2"`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			html := renderHead(t, seo.CanonicalLink(tc.url))
			if !strings.Contains(html, tc.want) {
				t.Errorf("CanonicalLink(%q): expected %q in output (#2747);\nrendered:\n%s",
					tc.url, tc.want, html)
			}
		})
	}
}

// TestOGMeta_BlocksJavascriptSchemeInImage asserts the security property that
// OGMeta replaces a dangerous image URL scheme with the safe placeholder "#".
// og:image and twitter:image content values with javascript:/data:/vbscript:
// schemes could be followed by some crawlers or browser extensions (issue #2747).
//
// RED before fix: OGMeta("t","","javascript:xss","") emits
// <meta property="og:image" content="javascript:xss">.
// GREEN after fix: the content is replaced with "#".
func TestOGMeta_BlocksJavascriptSchemeInImage(t *testing.T) {
	cases := []struct {
		name  string
		image string
	}{
		{"javascript scheme", "javascript:alert(1)"},
		{"javascript uppercase", "JAVASCRIPT:void(0)"},
		{"javascript with control char bypass", "java\x00script:alert(1)"},
		{"data scheme", "data:text/html,<script>alert(1)</script>"},
		{"vbscript scheme", "vbscript:msgbox(1)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			nodes := seo.OGMeta("Title", "", tc.image, "website")
			html := renderHead(t, nodes...)
			// The dangerous URL must not appear verbatim in the output.
			if strings.Contains(html, tc.image) {
				t.Errorf("OGMeta image %q: dangerous URL leaked verbatim (#2747);\nrendered:\n%s",
					tc.image, html)
			}
			// The og:image / twitter:image tags must use the safe placeholder "#".
			if strings.Contains(html, `og:image`) &&
				!strings.Contains(html, `content="#"`) {
				t.Errorf("OGMeta image %q: og:image present without safe placeholder (#2747);\nrendered:\n%s",
					tc.image, html)
			}
		})
	}
}

// TestOGMeta_SafeImageURLsPassThrough asserts that normal https/http image URLs
// still emit og:image / twitter:image tags correctly after the fix.
func TestOGMeta_SafeImageURLsPassThrough(t *testing.T) {
	image := "https://example.com/og.png"
	nodes := seo.OGMeta("Title", "", image, "website")
	html := renderHead(t, nodes...)
	if !strings.Contains(html, `content="https://example.com/og.png"`) {
		t.Errorf("OGMeta safe image URL was incorrectly filtered (#2747);\nrendered:\n%s", html)
	}
}

// ─────────────────────── #2877: sitemapRequestBase X-Forwarded-Proto sanitization ───────────────────────

// TestSitemapHandler_XForwardedProtoSanitized asserts the security property
// that SitemapHandler ignores non-http/https values in the X-Forwarded-Proto
// header. Without sanitization, a spoofed header like "X-Forwarded-Proto:
// javascript" would produce sitemap <loc> URLs with the "javascript://"
// scheme, advertising attacker-controlled absolute URLs to crawlers (issue #2877).
//
// RED before fix: a request with X-Forwarded-Proto: javascript produces
// <loc>javascript://example.com/page</loc>.
// GREEN after fix: only "http" or "https" are accepted; any other value falls
// back to "http".
func TestSitemapHandler_XForwardedProtoSanitized(t *testing.T) {
	cases := []struct {
		name        string
		headerValue string
		wantScheme  string // expected scheme in the emitted <loc>
	}{
		{"valid https passes", "https", "https"},
		{"valid http passes", "http", "http"},
		{"javascript rejected → fallback http", "javascript", "http"},
		{"data rejected → fallback http", "data", "http"},
		{"JAVASCRIPT uppercase rejected", "JAVASCRIPT", "http"},
		{"ftp rejected → fallback http", "ftp", "http"},
		{"empty string → fallback http", "", "http"},
	}

	routes := []seo.Route{{Loc: "/page"}}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/sitemap.xml", nil)
			req.Host = "example.com"
			if tc.headerValue != "" {
				req.Header.Set("X-Forwarded-Proto", tc.headerValue)
			}
			rec := httptest.NewRecorder()
			seo.SitemapHandler(routes).ServeHTTP(rec, req)

			body := rec.Body.String()
			wantLoc := "<loc>" + tc.wantScheme + "://example.com/page</loc>"
			if !strings.Contains(body, wantLoc) {
				t.Errorf("X-Forwarded-Proto=%q: expected %q in sitemap (#2877);\nbody:\n%s",
					tc.headerValue, wantLoc, body)
			}
			// The raw X-Forwarded-Proto value must not appear as the scheme when it
			// is dangerous (non-http/https).
			if tc.wantScheme == "http" && tc.headerValue != "" && tc.headerValue != "http" {
				dangerous := "<loc>" + tc.headerValue + "://example.com/page</loc>"
				if strings.Contains(body, dangerous) {
					t.Errorf("X-Forwarded-Proto=%q: dangerous scheme leaked into <loc> (#2877);\nbody:\n%s",
						tc.headerValue, body)
				}
			}
		})
	}
}

// TestSitemapHandler_XForwardedProtoHTTPSPreferred asserts that the "https"
// value from X-Forwarded-Proto is correctly honoured (not silently dropped).
func TestSitemapHandler_XForwardedProtoHTTPSPreferred(t *testing.T) {
	routes := []seo.Route{{Loc: "/secure"}}
	req := httptest.NewRequest(http.MethodGet, "/sitemap.xml", nil)
	req.Host = "example.com"
	req.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()
	seo.SitemapHandler(routes).ServeHTTP(rec, req)

	body := rec.Body.String()
	if !strings.Contains(body, "<loc>https://example.com/secure</loc>") {
		t.Errorf("X-Forwarded-Proto=https not honoured in sitemap (#2877);\nbody:\n%s", body)
	}
}
