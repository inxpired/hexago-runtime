package htmltmpl_test

// renderer_htmx_attrs_bypass_2836_test.go — regression guard for the
// generated-code Attrs bypass of the #2836 htmx URL-sink fix.
//
// BYPASS MECHANISM:
//
// The #2836 fix routed the TYPED HTMXBehavior fields (Get/Post/Put/Delete/
// PushURL) through safeHref in writeHTMXAttrs. However, the generated code
// path (inbound_htmx_views.go.tmpl) sets hx-* URL attributes via the dynamic
// Attrs escape hatch — e.g.:
//
//	view.Section{
//	    Attrs: map[string]string{
//	        "hx-get":     prefix + id,
//	        "hx-trigger": "...",
//	        ...
//	    },
//	}
//
// This Attrs path flows through writeExtraAttrs, which only called safeHref
// for "href"/"src"/"action" (the #3095 set). The hx-* URL attributes were
// NOT in isURLBearingAttrName, so a javascript: value in Attrs["hx-get"]
// rendered verbatim — a bypass of the #2836 security fix.
//
// ROOT FIX: isURLBearingAttrName now includes hx-get, hx-post, hx-put,
// hx-delete, hx-patch, hx-push-url so writeExtraAttrs routes them through
// safeHref, matching the protection already in writeHTMXAttrs for the typed
// path.
//
// NEGATIVE-CONTROL PROPERTY: these tests FAIL against the pre-fix code
// (isURLBearingAttrName without hx-* entries) and PASS with the fix.
//
// These tests must never be deleted or weakened — they are the machine-
// enforced security contract for the #2836 Attrs bypass.

import (
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
)

// htmxURLBearingAttrs is the set of hx-* attribute names whose values are
// URLs and must be sanitised through safeHref in the dynamic Attrs path.
var htmxURLBearingAttrs = []string{
	"hx-get",
	"hx-post",
	"hx-put",
	"hx-delete",
	"hx-patch",
	"hx-push-url",
	// #3298: hx-replace-url is the history.replaceState sibling of
	// hx-push-url; a javascript: value via Attrs is a URL-injection sink.
	"hx-replace-url",
}

// htmxURLBearingAttrsCaseVariants is the same set but with case variants to
// confirm the check is case-insensitive (HTML attribute names are
// case-insensitive; callers could supply "HX-Get" or "Hx-GET").
var htmxURLBearingAttrsCaseVariants = []string{
	"HX-GET",
	"Hx-Post",
	"HX-PUT",
	"hx-DELETE",
	"HX-Patch",
	"HX-PUSH-URL",
	"Hx-Replace-Url",
}

// dangerousHTMXSchemePayloads mirrors the subset of dangerousSchemePayloads
// (from renderer_security_sinks_test.go) that are directly applicable to
// the htmx URL sink — javascript:/data:/vbscript: with case and control
// variants.
var dangerousHTMXSchemePayloads = []string{
	"javascript:alert(1)",
	"JaVaScRiPt:alert(1)",
	"data:text/html,<script>alert(1)</script>",
	"vbscript:msgbox(1)",
	"\tjavascript:alert(1)",
	"\x00javascript:alert(1)",
	" javascript:alert(1)",
}

// TestHTMXURLAttrsInAttrsMapeNeutralisesDangerousSchemes is the negative-
// control regression test for the #2836 Attrs bypass. For every hx-* URL
// attribute name, injecting a dangerous scheme via the dynamic Attrs map must
// be neutralised to "#" — not rendered verbatim.
//
// NEGATIVE CONTROL: this test FAILS on the pre-fix code (before
// isURLBearingAttrName included the hx-* set) because writeExtraAttrs would
// not call safeHref on hx-get/hx-post/etc. values, so "javascript:alert(1)"
// would pass through as the literal attribute value. It PASSES after the fix.
func TestHTMXURLAttrsInAttrsMapNeutralisesDangerousSchemes(t *testing.T) {
	for _, attrName := range htmxURLBearingAttrs {
		for _, payload := range dangerousHTMXSchemePayloads {
			t.Run(attrName+"/"+payload, func(t *testing.T) {
				got := renderFragmentStr(t, view.Section{
					Tag: view.SectionDiv,
					Attrs: map[string]string{
						attrName:    payload,
						"hx-target": "#out",
					},
					Children: []view.Node{view.Text{Value: "content"}},
				})
				lower := strings.ToLower(got)
				for _, scheme := range []string{"javascript:", "vbscript:", "data:"} {
					if strings.Contains(lower, scheme) {
						t.Errorf("Attrs[%q]=%q: scheme %q survived in output (pre-fix bypass);\n got: %s",
							attrName, payload, scheme, got)
					}
				}
			})
		}
	}
}

// TestHTMXURLAttrsInAttrsMapCaseInsensitive confirms that the case-
// insensitive check in isURLBearingAttrName covers upper-case and mixed-case
// hx-* attribute names.
func TestHTMXURLAttrsInAttrsMapCaseInsensitive(t *testing.T) {
	for _, attrName := range htmxURLBearingAttrsCaseVariants {
		t.Run(attrName, func(t *testing.T) {
			got := renderFragmentStr(t, view.Section{
				Tag:      view.SectionDiv,
				Attrs:    map[string]string{attrName: "javascript:alert(1)"},
				Children: []view.Node{view.Text{Value: "x"}},
			})
			lower := strings.ToLower(got)
			if strings.Contains(lower, "javascript:") {
				t.Errorf("Attrs[%q]=javascript:alert(1): scheme survived for case-variant attr name;\n got: %s",
					attrName, got)
			}
		})
	}
}

// TestHTMXURLAttrsInAttrsMapLegitimatePassthrough guards against
// over-blocking: real-world path / relative / https values in hx-get/hx-post/
// etc. Attrs entries must pass through unchanged. These are the patterns
// actually emitted by the generated code (inbound_htmx_views.go.tmpl).
func TestHTMXURLAttrsInAttrsMapLegitimatePassthrough(t *testing.T) {
	cases := []struct {
		attr string
		val  string
		want string
	}{
		{"hx-get", "/htmx/books", `hx-get="/htmx/books"`},
		{"hx-get", "/htmx/books/123", `hx-get="/htmx/books/123"`},
		{"hx-get", "/prefix/items?offset=20", `hx-get="/prefix/items?offset=20"`},
		{"hx-post", "/htmx/books", `hx-post="/htmx/books"`},
		{"hx-put", "/htmx/books/456", `hx-put="/htmx/books/456"`},
		{"hx-delete", "/htmx/books/789", `hx-delete="/htmx/books/789"`},
		{"hx-patch", "/htmx/books/1", `hx-patch="/htmx/books/1"`},
		{"hx-push-url", "/htmx/books", `hx-push-url="/htmx/books"`},
		{"hx-replace-url", "/htmx/books/1", `hx-replace-url="/htmx/books/1"`},
		// Absolute https URLs (unusual but legal for cross-origin htmx requests).
		{"hx-get", "https://api.example.com/rows", `hx-get="https://api.example.com/rows"`},
	}
	for _, tc := range cases {
		t.Run(tc.attr+"/"+tc.val, func(t *testing.T) {
			got := renderFragmentStr(t, view.Section{
				Tag:      view.SectionDiv,
				Attrs:    map[string]string{tc.attr: tc.val},
				Children: []view.Node{view.Text{Value: "x"}},
			})
			if !strings.Contains(got, tc.want) {
				t.Errorf("Attrs[%q]=%q: legitimate URL was blocked or mangled\n want substring: %s\n got: %s",
					tc.attr, tc.val, tc.want, got)
			}
		})
	}
}

// TestGeneratedCodePatternHTMXGetJavascriptNeutralised is a direct simulation
// of the #2836 generated-code bypass vector. The template
// inbound_htmx_views.go.tmpl emits:
//
//	view.Section{
//	    Tag: view.SectionDiv,
//	    ID:  "<entity>-detail",
//	    Attrs: map[string]string{
//	        "hx-get":     prefix + id,
//	        "hx-trigger": "...",
//	        "hx-target":  "#<entity>-detail",
//	        "hx-swap":    "outerHTML",
//	    },
//	}
//
// If `prefix + id` is user-controlled and evaluates to "javascript:alert(1)",
// the pre-fix code rendered it verbatim. This test asserts the fix closes
// that path.
func TestGeneratedCodePatternHTMXGetJavascriptNeutralised(t *testing.T) {
	// Simulate the generated view.Section from DetailPage with a hostile id.
	// In the real generated code, prefix="/htmx/books/" and id is an int,
	// but if prefix were somehow tainted the bypass would trigger.
	hostileGet := "javascript:alert(1)"
	got := renderFragmentStr(t, view.Section{
		Tag:   view.SectionDiv,
		ID:    "book-detail",
		Class: "book-detail-region",
		Attrs: map[string]string{
			"hx-get":     hostileGet,
			"hx-trigger": "book-updated from:body",
			"hx-target":  "#book-detail",
			"hx-swap":    "outerHTML",
		},
		Children: []view.Node{view.Text{Value: "detail content"}},
	})
	lower := strings.ToLower(got)
	if strings.Contains(lower, "javascript:") {
		t.Errorf("generated-code pattern: javascript: in hx-get Attrs value was not neutralised;\n got: %s", got)
	}
	// The attribute must still be present (neutralised to "#").
	if !strings.Contains(got, `hx-get="#"`) {
		t.Errorf("generated-code pattern: hx-get Attrs was dropped instead of neutralised to #;\n got: %s", got)
	}
	// Non-URL htmx attrs (hx-trigger, hx-target, hx-swap) must pass through.
	if !strings.Contains(got, "hx-trigger=") {
		t.Errorf("hx-trigger was unexpectedly dropped; got: %s", got)
	}
	if !strings.Contains(got, "hx-target=") {
		t.Errorf("hx-target was unexpectedly dropped; got: %s", got)
	}
}

// TestListRegionPatternHTMXGetLegitimatePassthrough is the positive-control
// sibling to TestGeneratedCodePatternHTMXGetJavascriptNeutralised. The
// listRegion pattern with a legitimate basePath must render without
// alteration.
func TestListRegionPatternHTMXGetLegitimatePassthrough(t *testing.T) {
	basePath := "/htmx/books"
	got := renderFragmentStr(t, view.Section{
		Tag: view.SectionDiv,
		ID:  "books-body",
		Attrs: map[string]string{
			"hx-get":     basePath,
			"hx-trigger": "book-created from:body, book-updated from:body, book-deleted from:body",
			"hx-target":  "#books",
			"hx-swap":    "outerHTML",
		},
		Children: []view.Node{view.Text{Value: "list content"}},
	})
	if !strings.Contains(got, `hx-get="/htmx/books"`) {
		t.Errorf("listRegion pattern: legitimate hx-get was mangled;\n got: %s", got)
	}
}
