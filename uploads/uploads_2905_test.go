package uploads_test

// =============================================================================
// #2905: sanitizeSVG re-emits input <!DOCTYPE...[<!ENTITY>]> directive
//   verbatim — inert today only because Go's xml encoder &amp;-escapes entity
//   references, a latent sanitizer fragility.
//
// Mechanism: the token-stream loop in sanitizeSVG matched xml.Directive in the
// same case arm as xml.CharData, xml.Comment, and xml.ProcInst, and called
// enc.EncodeToken(t) on it. An xml.Directive for a DOCTYPE declaration with an
// internal entity subset (e.g. <!DOCTYPE svg [<!ENTITY xxe SYSTEM
// "file:///etc/passwd">]>) was therefore re-emitted verbatim into the output
// SVG. Go's xml encoder currently entity-escapes references (&xxe; →
// &amp;xxe;), making the leak inert for browsers parsing the SVG output — but
// the DOCTYPE with SYSTEM/PUBLIC entity declarations is still stored and could
// be processed by downstream XML parsers (CDN transformation pipelines, image
// processing tools) that expand SYSTEM entities before escaping, producing a
// full XXE read.
//
// Fix: split xml.Directive into its own case arm that drops the token
// unconditionally. Sanitized SVG never requires a DOCTYPE; stripping it
// eliminates the fragility at its root.
// =============================================================================

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/uploads"
)

// TestSanitizeSVG_DoctypeWithEntityStripped asserts that a <!DOCTYPE svg
// [<!ENTITY xxe SYSTEM "file:///etc/passwd">]> declaration is stripped from
// the stored SVG output (#2905 reproduce-first vector).
//
// RED-before: stored bytes contain "DOCTYPE" and "ENTITY" and "file:///".
// GREEN-after: stored bytes contain neither "DOCTYPE" nor "ENTITY" nor any
// SYSTEM/PUBLIC URI reference.
func TestSanitizeSVG_DoctypeWithEntityStripped(t *testing.T) {
	// Minimal SVG that carries a DOCTYPE with an internal entity subset
	// referencing a local file — the canonical XXE probe payload.
	svgWithDoctype := []byte(`<?xml version="1.0"?>` +
		`<!DOCTYPE svg [<!ENTITY xxe SYSTEM "file:///etc/passwd">]>` +
		`<svg xmlns="http://www.w3.org/2000/svg"><text>&xxe;</text></svg>`)

	stored, status := uploadSVGBody(t, svgWithDoctype)
	if status != http.StatusOK {
		t.Fatalf("#2905 DOCTYPE strip: want 200; got %d", status)
	}
	if strings.Contains(stored, "DOCTYPE") {
		t.Errorf("#2905: DOCTYPE declaration survived sanitization; stored=%s", stored)
	}
	if strings.Contains(stored, "ENTITY") {
		t.Errorf("#2905: ENTITY declaration survived sanitization; stored=%s", stored)
	}
	if strings.Contains(stored, "file:///") {
		t.Errorf("#2905: SYSTEM URI (file:///) survived sanitization; stored=%s", stored)
	}
}

// TestSanitizeSVG_DoctypePublicEntityStripped asserts that a DOCTYPE with a
// PUBLIC entity declaration is also stripped (#2905 PUBLIC variant).
func TestSanitizeSVG_DoctypePublicEntityStripped(t *testing.T) {
	svgWithPublic := []byte(`<?xml version="1.0"?>` +
		`<!DOCTYPE svg PUBLIC "-//W3C//DTD SVG 1.1//EN" "http://www.w3.org/Graphics/SVG/1.1/DTD/svg11.dtd">` +
		`<svg xmlns="http://www.w3.org/2000/svg"><circle r="10"/></svg>`)

	stored, status := uploadSVGBody(t, svgWithPublic)
	if status != http.StatusOK {
		t.Fatalf("#2905 PUBLIC DOCTYPE strip: want 200; got %d", status)
	}
	if strings.Contains(stored, "DOCTYPE") {
		t.Errorf("#2905: PUBLIC DOCTYPE declaration survived sanitization; stored=%s", stored)
	}
	if strings.Contains(stored, "w3.org/Graphics/SVG") {
		t.Errorf("#2905: PUBLIC external DTD URI survived sanitization; stored=%s", stored)
	}
	// The circle element must still be present — DOCTYPE strip is non-destructive.
	if !strings.Contains(stored, "circle") {
		t.Errorf("#2905: <circle> lost after DOCTYPE-only sanitization; stored=%s", stored)
	}
}

// TestSanitizeSVG_DoctypeWithInternalEntityInjection asserts that an SVG
// carrying a DOCTYPE that defines an entity whose value is a javascript: URI
// is sanitized so that neither the DOCTYPE nor the javascript: value appears
// in stored bytes (#2905 entity-value injection variant).
func TestSanitizeSVG_DoctypeWithInternalEntityInjection(t *testing.T) {
	// An internal entity definition whose expansion value contains javascript:.
	// If the DOCTYPE were preserved and expanded by a downstream parser the
	// javascript: URI would appear in the rendered document.
	svgWithJSEntity := []byte(`<?xml version="1.0"?>` +
		`<!DOCTYPE svg [<!ENTITY payload "javascript:alert(document.cookie)">]>` +
		`<svg xmlns="http://www.w3.org/2000/svg"><a href="&payload;"><text>click</text></a></svg>`)

	stored, status := uploadSVGBody(t, svgWithJSEntity)
	if status != http.StatusOK {
		t.Fatalf("#2905 entity-value injection: want 200; got %d", status)
	}
	if strings.Contains(stored, "DOCTYPE") {
		t.Errorf("#2905: DOCTYPE survived; stored=%s", stored)
	}
	// The entity reference &payload; is entity-escaped by the Go encoder, but
	// the javascript: string must not appear in the stored bytes at all.
	if strings.Contains(stored, "javascript:") {
		t.Errorf("#2905: javascript: entity-value survived sanitization; stored=%s", stored)
	}
}

// TestSanitizeSVG_NoDoctypeInputUnchangedStructure asserts that an SVG with no
// DOCTYPE is unaffected by the DOCTYPE-strip change — a regression guard for
// the happy path (#2905 non-regression).
func TestSanitizeSVG_NoDoctypeInputUnchangedStructure(t *testing.T) {
	cleanSVG := []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="200" height="200">` +
		`<rect x="10" y="10" width="100" height="100" fill="green"/>` +
		`</svg>`)

	st := &stubStorage{}
	h := uploads.NewHandler(st, uploads.Opts{
		AllowedContentTypes: []string{"image/svg+xml"},
	})
	ct, body := buildMultipart(t, "image", "x.svg", "image/svg+xml", cleanSVG)
	req := httptest.NewRequest(http.MethodPost, "/admin/uploads", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("#2905 non-regression: want 200; got %d body=%s", rec.Code, rec.Body.String())
	}
	calls := st.calls()
	if len(calls) != 1 {
		t.Fatalf("#2905 non-regression: expected 1 storage call; got %d", len(calls))
	}
	stored := string(calls[0].body)
	if !strings.Contains(stored, "rect") {
		t.Errorf("#2905 non-regression: <rect> element lost; stored=%s", stored)
	}
	if strings.Contains(stored, "DOCTYPE") {
		t.Errorf("#2905 non-regression: DOCTYPE appeared in output (was not in input); stored=%s", stored)
	}
}
