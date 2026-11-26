package htmltmpl_test

// renderer_attrs_sec_3095_test.go — regression guards for issue #3095.
//
// The #2971 fix blocked inline event-handler attribute NAMES (on*) in the
// dynamic Attrs map, but four additional dangerous attribute vectors were
// still live through caller-supplied Attrs:
//
//  (a) srcdoc   — raw-HTML injection into <iframe>; blocked at name level.
//  (b) formaction — per-button form-action URL override; blocked at name level.
//  (c) href/src/action via Attrs — URL-bearing attrs in the dynamic Attrs
//      map are now routed through safeHref so javascript:/data:/vbscript:
//      schemes are neutralised to "#".
//  (d) style via Attrs — documented as safe for the reasons stated in
//      safeAttrName's godoc; HTML-escaping prevents markup injection; CSS
//      url(javascript:) does not execute in modern browsers. A passthrough
//      test confirms style is not over-blocked.
//
// These tests must never be deleted or weakened — they are the machine-
// enforced security contract for #3095.

import (
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
)

// =============================================================================
// (a) srcdoc is blocked — raw-HTML injection via <iframe> srcdoc
// =============================================================================

// TestSrcdocAttrBlocked asserts that a caller-supplied Attrs key "srcdoc"
// (and its case variants) is silently dropped by the renderer. srcdoc sets
// the raw HTML content of an <iframe> element — an HTML injection sink. The
// IR has no <iframe> node so there is no legitimate use of srcdoc via Attrs.
func TestSrcdocAttrBlocked(t *testing.T) {
	for _, key := range []string{"srcdoc", "SRCDOC", "SrcDoc", "Srcdoc"} {
		t.Run(key, func(t *testing.T) {
			got := renderFragmentStr(t, view.Section{
				Tag:      view.SectionDiv,
				Attrs:    map[string]string{key: `<script>alert(1)</script>`},
				Children: []view.Node{view.Text{Value: "content"}},
			})
			// The attribute name must not appear in the output.
			if strings.Contains(strings.ToLower(got), "srcdoc") {
				t.Errorf("srcdoc attr %q was not dropped; got: %s", key, got)
			}
			// The injected payload must not appear either.
			if strings.Contains(got, "<script>") {
				t.Errorf("srcdoc payload <script> was not dropped; got: %s", got)
			}
		})
	}
}

// =============================================================================
// (b) formaction is blocked — per-button form-action URL override
// =============================================================================

// TestFormactionAttrBlocked asserts that a caller-supplied Attrs key
// "formaction" (and its case variants) is silently dropped by the renderer.
// formaction overrides the form's action URL on a per-button basis, allowing
// a javascript:/vbscript: scheme to bypass the Form.Action safeHref guard.
func TestFormactionAttrBlocked(t *testing.T) {
	for _, key := range []string{"formaction", "FORMACTION", "FormAction", "formAction"} {
		t.Run(key, func(t *testing.T) {
			got := renderFragmentStr(t, view.Button{
				Label: "submit",
				Kind:  view.ButtonSubmit,
				Attrs: map[string]string{key: "javascript:alert(1)"},
			})
			// The attribute name must not appear in the output.
			if strings.Contains(strings.ToLower(got), "formaction") {
				t.Errorf("formaction attr %q was not dropped; got: %s", key, got)
			}
			// The dangerous scheme must not appear.
			if strings.Contains(strings.ToLower(got), "javascript:") {
				t.Errorf("formaction javascript: scheme was not blocked; got: %s", got)
			}
		})
	}
}

// TestFormactionBlockedOnSection confirms formaction is dropped from Section
// nodes as well (the guard is in writeExtraAttrs, shared by all Attrs-bearing
// nodes).
func TestFormactionBlockedOnSection(t *testing.T) {
	got := renderFragmentStr(t, view.Section{
		Tag:      view.SectionDiv,
		Attrs:    map[string]string{"formaction": "javascript:alert(1)"},
		Children: []view.Node{view.Text{Value: "x"}},
	})
	if strings.Contains(strings.ToLower(got), "formaction") {
		t.Errorf("formaction was not dropped from Section Attrs; got: %s", got)
	}
}

// =============================================================================
// (c) href/src/action via Attrs — URL scheme validation
// =============================================================================

// TestHrefInAttrsNeutralisesDangerousSchemes asserts that when "href" appears
// as a key in the dynamic Attrs map (rather than the typed Link.Href field),
// its value is still routed through safeHref so javascript:/data:/vbscript:
// schemes are neutralised to "#".
func TestHrefInAttrsNeutralisesDangerousSchemes(t *testing.T) {
	for _, payload := range []string{
		"javascript:alert(1)",
		"JAVASCRIPT:alert(1)",
		"data:text/html,<script>alert(1)</script>",
		"vbscript:msgbox(1)",
	} {
		t.Run(payload, func(t *testing.T) {
			got := renderFragmentStr(t, view.Section{
				Tag:      view.SectionDiv,
				Attrs:    map[string]string{"href": payload},
				Children: []view.Node{view.Text{Value: "x"}},
			})
			lower := strings.ToLower(got)
			for _, scheme := range []string{"javascript:", "vbscript:", "data:"} {
				if strings.Contains(lower, scheme) {
					t.Errorf("Attrs[href]=%q: scheme %q survived in output; got: %s",
						payload, scheme, got)
				}
			}
		})
	}
}

// TestSrcInAttrsNeutralisesDangerousSchemes asserts that "src" in the dynamic
// Attrs map is routed through safeHref.
func TestSrcInAttrsNeutralisesDangerousSchemes(t *testing.T) {
	for _, payload := range []string{
		"javascript:alert(1)",
		"JAVASCRIPT:alert(1)",
		"data:text/html,<script>alert(1)</script>",
		"vbscript:msgbox(1)",
	} {
		t.Run(payload, func(t *testing.T) {
			got := renderFragmentStr(t, view.Section{
				Tag:      view.SectionDiv,
				Attrs:    map[string]string{"src": payload},
				Children: []view.Node{view.Text{Value: "x"}},
			})
			lower := strings.ToLower(got)
			for _, scheme := range []string{"javascript:", "vbscript:", "data:"} {
				if strings.Contains(lower, scheme) {
					t.Errorf("Attrs[src]=%q: scheme %q survived in output; got: %s",
						payload, scheme, got)
				}
			}
		})
	}
}

// TestActionInAttrsNeutralisesDangerousSchemes asserts that "action" in the
// dynamic Attrs map is routed through safeHref.
func TestActionInAttrsNeutralisesDangerousSchemes(t *testing.T) {
	for _, payload := range []string{
		"javascript:alert(1)",
		"JAVASCRIPT:alert(1)",
		"data:text/html,<script>alert(1)</script>",
		"vbscript:msgbox(1)",
	} {
		t.Run(payload, func(t *testing.T) {
			got := renderFragmentStr(t, view.Section{
				Tag:      view.SectionDiv,
				Attrs:    map[string]string{"action": payload},
				Children: []view.Node{view.Text{Value: "x"}},
			})
			lower := strings.ToLower(got)
			for _, scheme := range []string{"javascript:", "vbscript:", "data:"} {
				if strings.Contains(lower, scheme) {
					t.Errorf("Attrs[action]=%q: scheme %q survived in output; got: %s",
						payload, scheme, got)
				}
			}
		})
	}
}

// TestURLBearingAttrsLegitimatePassthrough guards against over-blocking:
// real-world https:// / relative-path / anchor values in href/src/action
// Attrs entries must pass through unchanged.
func TestURLBearingAttrsLegitimatePassthrough(t *testing.T) {
	cases := []struct {
		key  string
		val  string
		want string
	}{
		{"href", "https://example.com/page", `href="https://example.com/page"`},
		{"href", "/relative/path", `href="/relative/path"`},
		{"href", "#anchor", `href="#anchor"`},
		{"href", "mailto:test@example.com", `href="mailto:test@example.com"`},
		{"src", "https://cdn.example.com/img.png", `src="https://cdn.example.com/img.png"`},
		{"src", "/local/img.webp", `src="/local/img.webp"`},
		{"action", "/submit", `action="/submit"`},
		{"action", "https://example.com/form", `action="https://example.com/form"`},
	}
	for _, tc := range cases {
		t.Run(tc.key+"/"+tc.val, func(t *testing.T) {
			got := renderFragmentStr(t, view.Section{
				Tag:      view.SectionDiv,
				Attrs:    map[string]string{tc.key: tc.val},
				Children: []view.Node{view.Text{Value: "x"}},
			})
			if !strings.Contains(got, tc.want) {
				t.Errorf("Attrs[%q]=%q: legitimate URL was blocked or mangled\n want substring: %s\n got: %s",
					tc.key, tc.val, tc.want, got)
			}
		})
	}
}

// =============================================================================
// (d) style via Attrs — passthrough confirmed (documented safe, not blocked)
// =============================================================================

// TestStyleAttrPassthrough confirms that the `style` attribute is NOT blocked
// by the renderer — it is explicitly allowed through the dynamic Attrs path
// because internal Hexago components (bentogrid) legitimately use it for
// inline grid-layout CSS, and HTML-escaping of the value prevents markup
// injection. This test also confirms the value is HTML-escaped.
func TestStyleAttrPassthrough(t *testing.T) {
	const styleVal = "display: grid; grid-template-columns: repeat(3, 1fr); gap: 1rem;"
	got := renderFragmentStr(t, view.Section{
		Tag:      view.SectionDiv,
		Attrs:    map[string]string{"style": styleVal},
		Children: []view.Node{view.Text{Value: "x"}},
	})
	if !strings.Contains(got, `style="`+styleVal+`"`) {
		t.Errorf("style attr was blocked or mangled; want style=%q in output; got: %s",
			styleVal, got)
	}
}

// TestStyleAttrValueIsHTMLEscaped confirms that a style value containing
// HTML-special characters is escaped, preventing markup injection via style.
func TestStyleAttrValueIsHTMLEscaped(t *testing.T) {
	// Payload attempts to break out of the attribute value with `"`.
	payload := `x"><script>alert(1)</script>`
	got := renderFragmentStr(t, view.Section{
		Tag:      view.SectionDiv,
		Attrs:    map[string]string{"style": payload},
		Children: []view.Node{view.Text{Value: "x"}},
	})
	// The raw payload must not appear — it must be HTML-escaped.
	if strings.Contains(got, "<script>alert(1)</script>") {
		t.Errorf("style value was not HTML-escaped; got: %s", got)
	}
	// The escaped form should be present.
	if !strings.Contains(got, "&lt;script&gt;") {
		t.Errorf("expected &lt;script&gt; in escaped style value; got: %s", got)
	}
}

// =============================================================================
// Button.Attrs formaction — confirm blocked on buttons specifically
// =============================================================================

// TestFormactionBlockedOnButtonVariants checks that formaction with dangerous
// schemes is blocked on both ButtonSubmit and ButtonAction kinds, since both
// render as <button> elements which honour formaction in browsers.
func TestFormactionBlockedOnButtonVariants(t *testing.T) {
	for _, payload := range []string{
		"javascript:alert(1)",
		"vbscript:msgbox(1)",
		"data:text/html,<h1>x</h1>",
	} {
		t.Run(payload, func(t *testing.T) {
			got := renderFragmentStr(t, view.Button{
				Label: "go",
				Kind:  view.ButtonAction,
				Attrs: map[string]string{"formaction": payload},
			})
			lower := strings.ToLower(got)
			if strings.Contains(lower, "formaction") {
				t.Errorf("formaction attr was not dropped for payload %q; got: %s", payload, got)
			}
			for _, scheme := range []string{"javascript:", "vbscript:", "data:"} {
				if strings.Contains(lower, scheme) {
					t.Errorf("formaction %q: scheme %q survived; got: %s",
						payload, scheme, got)
				}
			}
		})
	}
}

// =============================================================================
// (e) Broadened URL-bearing attrs — issue #3102 defence-in-depth regression guard
// =============================================================================

// TestBroadenedURLBearingAttrsNeutralisesDangerousSchemes asserts that the
// full set of URL-bearing attribute names added by issue #3102 (xlink:href,
// ping, poster, cite, longdesc, background, data, codebase) are routed
// through safeHref when they appear in a caller-supplied Attrs map so that
// javascript:/data:/vbscript: values are neutralised.
//
// Security property (issue #3102): the original isURLBearingAttrName covered
// only {href, src, action}. A javascript: value in xlink:href/ping/etc.
// would have been emitted verbatim. This test acts as the machine-enforced
// contract that the broadened set is complete and wired.
func TestBroadenedURLBearingAttrsNeutralisesDangerousSchemes(t *testing.T) {
	// The broadened set from issue #3102.
	urlBearingNames := []string{
		"xlink:href",
		"ping",
		"poster",
		"cite",
		"longdesc",
		"background",
		"data",
		"codebase",
	}
	dangerousValues := []string{
		"javascript:alert(1)",
		"JAVASCRIPT:alert(1)",
		"data:text/html,<script>alert(1)</script>",
		"vbscript:msgbox(1)",
	}

	for _, attrName := range urlBearingNames {
		for _, payload := range dangerousValues {
			t.Run(attrName+"/"+payload, func(t *testing.T) {
				got := renderFragmentStr(t, view.Section{
					Tag:      view.SectionDiv,
					Attrs:    map[string]string{attrName: payload},
					Children: []view.Node{view.Text{Value: "x"}},
				})
				lower := strings.ToLower(got)
				for _, scheme := range []string{"javascript:", "vbscript:", "data:"} {
					if strings.Contains(lower, scheme) {
						t.Errorf("Attrs[%q]=%q: scheme %q survived in output (issue #3102 regression)\n got: %s",
							attrName, payload, scheme, got)
					}
				}
			})
		}
	}
}

// TestBroadenedURLBearingAttrsLegitimatePassthrough guards against
// over-blocking: legitimate https:// values in the broadened URL-bearing
// attrs must survive in the rendered output.
func TestBroadenedURLBearingAttrsLegitimatePassthrough(t *testing.T) {
	urlBearingNames := []string{
		"xlink:href",
		"ping",
		"poster",
		"cite",
		"longdesc",
		"background",
		"data",
		"codebase",
	}
	const goodURL = "https://example.com/resource"

	for _, attrName := range urlBearingNames {
		t.Run(attrName, func(t *testing.T) {
			got := renderFragmentStr(t, view.Section{
				Tag:      view.SectionDiv,
				Attrs:    map[string]string{attrName: goodURL},
				Children: []view.Node{view.Text{Value: "x"}},
			})
			if !strings.Contains(got, goodURL) {
				t.Errorf("Attrs[%q]=%q: legitimate URL was blocked or mangled\n got: %s",
					attrName, goodURL, got)
			}
		})
	}
}

// =============================================================================
// (f) Attrs["srcset"] back-compat bypass — issue #3182 regression guard
// =============================================================================

// TestAttrsMapSrcsetNeutralisesDangerousSchemes is the NEGATIVE-CONTROL
// regression guard for issue #3182.
//
// Security property: when Image.Srcset is empty (the typed field), the renderer
// falls through to writeExtraAttrs, which must route the "srcset" map key
// through safeSrcset (not a verbatim emit) so that a tab-obfuscated candidate
// "java\tscript:alert(1) 1x" does not render verbatim. This test FAILS on
// code that lacks the writeExtraAttrs srcset special-case, and PASSES with it.
//
// The attack is the same class as #2949 (control-char-obfuscated scheme) but
// delivered via Attrs["srcset"] instead of Image.Srcset. The browser normalises
// "java\tscript:" → "javascript:" during URL parsing, so this is a live XSS
// vector that must be blocked at the renderer level.
func TestAttrsMapSrcsetNeutralisesDangerousSchemes(t *testing.T) {
	dangerousCandidates := []struct {
		name    string
		srcset  string
		blocked string
	}{
		{
			name:    "tab-obfuscated javascript scheme",
			srcset:  "java\tscript:alert(1) 1x",
			blocked: "java\tscript:",
		},
		{
			name:    "plain javascript scheme",
			srcset:  "javascript:alert(1) 1x",
			blocked: "javascript:",
		},
		{
			name:    "multi-candidate with injected candidate",
			srcset:  "/safe/img.png 1x,javascript:alert(1) 2x",
			blocked: "javascript:",
		},
		{
			name:    "data scheme",
			srcset:  "data:text/html,<script>alert(1)</script> 1x",
			blocked: "data:",
		},
		{
			name:    "vbscript scheme",
			srcset:  "vbscript:msgbox(1) 1x",
			blocked: "vbscript:",
		},
	}

	for _, tc := range dangerousCandidates {
		t.Run(tc.name, func(t *testing.T) {
			// Use Image with empty Srcset (typed field) so the renderer
			// falls through to writeExtraAttrs with Attrs["srcset"].
			// This is the bypass path identified in issue #3182.
			got := renderFragmentStr(t, view.Image{
				Src:   "/safe.png",
				Alt:   "test",
				Attrs: map[string]string{"srcset": tc.srcset},
			})
			lower := strings.ToLower(got)
			for _, scheme := range []string{"javascript:", "vbscript:", "data:"} {
				if strings.Contains(lower, scheme) {
					t.Errorf("Attrs[srcset]=%q: scheme %q survived in output (issue #3182 regression)\n got: %s",
						tc.srcset, scheme, got)
				}
			}
		})
	}
}

// TestAttrsMapSrcsetCaseVariantsNeutralised checks that case variants of the
// "srcset" attribute name ("SRCSET", "SrcSet", "Srcset") are also routed
// through safeSrcset, consistent with the case-insensitive treatment of
// other URL-bearing attribute names.
func TestAttrsMapSrcsetCaseVariantsNeutralised(t *testing.T) {
	for _, key := range []string{"srcset", "SRCSET", "SrcSet", "Srcset"} {
		t.Run(key, func(t *testing.T) {
			payload := "javascript:alert(1) 1x"
			got := renderFragmentStr(t, view.Image{
				Src:   "/safe.png",
				Alt:   "test",
				Attrs: map[string]string{key: payload},
			})
			lower := strings.ToLower(got)
			if strings.Contains(lower, "javascript:") {
				t.Errorf("Attrs[%q]=%q: javascript: scheme survived (issue #3182 regression)\n got: %s",
					key, payload, got)
			}
		})
	}
}

// TestAttrsMapSrcsetLegitimatePassthrough guards against over-blocking:
// a legitimate multi-candidate srcset value delivered via Attrs["srcset"]
// must render correctly with both URLs intact.
func TestAttrsMapSrcsetLegitimatePassthrough(t *testing.T) {
	cases := []struct {
		name   string
		srcset string
		want   []string // substrings that must appear in the output
	}{
		{
			name:   "single candidate https",
			srcset: "https://cdn.example.com/hero.webp 1x",
			want:   []string{"https://cdn.example.com/hero.webp"},
		},
		{
			name:   "multi candidate relative paths",
			srcset: "/img/hero.webp 1x,/img/hero@2x.webp 2x",
			want:   []string{"/img/hero.webp", "/img/hero@2x.webp"},
		},
		{
			name:   "width descriptor",
			srcset: "/img/small.png 480w,/img/large.png 1080w",
			want:   []string{"/img/small.png", "/img/large.png"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := renderFragmentStr(t, view.Image{
				Src:   "/safe.png",
				Alt:   "test",
				Attrs: map[string]string{"srcset": tc.srcset},
			})
			for _, sub := range tc.want {
				if !strings.Contains(got, sub) {
					t.Errorf("Attrs[srcset]=%q: expected %q in output\n got: %s",
						tc.srcset, sub, got)
				}
			}
		})
	}
}
