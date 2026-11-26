package rotator_test

import (
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/rotator"
)

// TestSection_HostileAttrKeyDropped asserts that a Section's Attrs map
// with a key containing characters that can break out of HTML
// attribute-name position (spaces, quotes, =, /) is silently dropped
// rather than emitted verbatim.
//
// Before the fix: a key like `onclick="alert(1)" data-x` was written
// directly into the output, enabling stored-XSS via the Attrs escape
// hatch (issue #1082 pattern, but in rotator's renderNode which lacked
// the safeAttrName guard that htmltmpl and filterbar already had).
//
// RED before fix: the hostile key appears in the HTML output.
// GREEN after fix: the hostile key is absent from the HTML output.
func TestSection_HostileAttrKeyDropped(t *testing.T) {
	hostileKey := `onclick="alert(1)" data-x`
	slides := []rotator.SlideOpts{
		{
			Content: view.Section{
				Attrs: map[string]string{
					hostileKey:  "evil",
					"data-safe": "ok",
				},
				Children: []view.Node{view.Text{Value: "hello"}},
			},
		},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	if strings.Contains(html, hostileKey) {
		t.Errorf("hostile attr key %q was emitted verbatim into HTML; want it dropped\nHTML:\n%s", hostileKey, html)
	}
	// Safe key must still be present.
	if !strings.Contains(html, "data-safe") {
		t.Errorf("safe attr key %q was unexpectedly dropped\nHTML:\n%s", "data-safe", html)
	}
}

// TestSection_AttrKeyWithEqualsDropped asserts that a key containing
// '=' is dropped — '=' is the canonical breakout byte for attribute
// injection (e.g. `x=" y="z` injects a second attribute).
func TestSection_AttrKeyWithEqualsDropped(t *testing.T) {
	slides := []rotator.SlideOpts{
		{
			Content: view.Section{
				Attrs: map[string]string{
					`data-x="injected" data-y`: "payload",
					"data-ok":                  "value",
				},
				Children: []view.Node{view.Text{Value: "x"}},
			},
		},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	if strings.Contains(html, "injected") {
		t.Errorf("injection payload appeared in output: %s", html)
	}
	if strings.Contains(html, `="injected"`) {
		t.Errorf("attr injection string appeared in output: %s", html)
	}
	if !strings.Contains(html, "data-ok") {
		t.Errorf("safe key data-ok was unexpectedly dropped: %s", html)
	}
}

// TestSection_EmptyAttrKeyDropped asserts that an empty key is dropped
// (an empty attribute name is invalid HTML and signals a bug).
func TestSection_EmptyAttrKeyDropped(t *testing.T) {
	slides := []rotator.SlideOpts{
		{
			Content: view.Section{
				Attrs:    map[string]string{"": "empty-key-value"},
				Children: []view.Node{view.Text{Value: "x"}},
			},
		},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	if strings.Contains(html, "empty-key-value") {
		t.Errorf("empty-key attr value appeared in output: %s", html)
	}
}

// =============================================================================
// Image.Src URL sanitisation in renderNode (sec3-C regression guard)
// =============================================================================

// TestRenderNode_ImageSrcDangerousSchemeNeutralised asserts that a javascript:/
// data:/vbscript: URL injected into view.Image.Src inside a rotator slide is
// neutralised by the local safeURL filter before reaching the output.
//
// The rotator package has its own renderNode path that bypasses the htmltmpl
// renderer — before the fix, the src was written via attrEscape(v.Src) with
// no scheme guard, allowing javascript: to pass through unchanged.
func TestRenderNode_ImageSrcDangerousSchemeNeutralised(t *testing.T) {
	payloads := []string{
		"javascript:alert(1)",
		"JaVaScRiPt:alert(1)",
		"data:text/html,<script>alert(1)</script>",
		"vbscript:msgbox(1)",
	}
	for _, payload := range payloads {
		t.Run(payload, func(t *testing.T) {
			slides := []rotator.SlideOpts{
				{Content: view.Image{Src: payload, Alt: "x"}},
			}
			html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))
			lower := strings.ToLower(html)
			for _, scheme := range []string{"javascript:", "vbscript:", "data:"} {
				if strings.Contains(lower, scheme) {
					t.Errorf("dangerous scheme %q survived in rendered Image.Src for payload %q\n HTML: %s",
						scheme, payload, html)
				}
			}
		})
	}
}

// TestRenderNode_ImageSrcLegitimatePassThrough guards against over-blocking:
// a real https:// or relative src must survive the safeURL guard.
func TestRenderNode_ImageSrcLegitimatePassThrough(t *testing.T) {
	for _, src := range []string{"/img/photo.webp", "https://cdn.example.com/img.jpg", "./hero.png"} {
		t.Run(src, func(t *testing.T) {
			slides := []rotator.SlideOpts{
				{Content: view.Image{Src: src, Alt: "photo"}},
			}
			html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))
			if !strings.Contains(html, src) {
				t.Errorf("legitimate src %q was blocked in rotator renderNode\n HTML: %s", src, html)
			}
		})
	}
}

// TestSection_LegitimateDirectiveAttrsPreserved asserts that
// framework-directive attribute names (Alpine @click, htmx hx-get,
// data-*, aria-*) survive the guard. The guard uses a reject-list, not
// a strict allowlist, so these should always pass through.
func TestSection_LegitimateDirectiveAttrsPreserved(t *testing.T) {
	slides := []rotator.SlideOpts{
		{
			Content: view.Section{
				Attrs: map[string]string{
					"@click":       "doSomething()",
					"hx-get":       "/api/data",
					"data-rotator": "true",
					"aria-live":    "polite",
					":class":       "isActive",
				},
				Children: []view.Node{view.Text{Value: "x"}},
			},
		},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	for _, key := range []string{"@click", "hx-get", "data-rotator", "aria-live", ":class"} {
		if !strings.Contains(html, key) {
			t.Errorf("legitimate directive attr key %q was unexpectedly dropped\nHTML:\n%s", key, html)
		}
	}
}

// TestSection_InlineEventHandlerDropped is the regression guard for issue #2971:
// a Section.Attrs key matching the HTML intrinsic event-handler pattern
// (on[a-zA-Z]+, e.g. onclick, onerror) must be dropped even when it contains
// no breakout characters. Before the fix, a key like "onclick" passed the
// breakout-character check and was emitted verbatim into the rotator's RawHTML
// output, executing the attacker-supplied value as JavaScript on user interaction.
//
// Property: any Section.Attrs key matching on[a-zA-Z]+ is dropped; the payload
// value must never appear in the rendered output.
func TestSection_InlineEventHandlerDropped(t *testing.T) {
	eventHandlers := []string{
		"onclick",
		"onerror",
		"onload",
		"onmouseover",
		"ONCLICK", // upper-case bypass attempt
		"OnError", // mixed-case bypass attempt
	}
	for _, key := range eventHandlers {
		t.Run(key, func(t *testing.T) {
			slides := []rotator.SlideOpts{
				{
					Content: view.Section{
						Attrs:    map[string]string{key: "alert(document.cookie)"},
						Children: []view.Node{view.Text{Value: "x"}},
					},
				},
			}
			html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))
			if strings.Contains(strings.ToLower(html), strings.ToLower(key)+"=") {
				t.Errorf("event-handler attr key %q leaked into rotator output; want dropped\nHTML: %s", key, html)
			}
			if strings.Contains(html, "alert(document.cookie)") {
				t.Errorf("event-handler payload for key %q appeared in rotator output\nHTML: %s", key, html)
			}
		})
	}
}

// TestSection_HxOnAttrsDropped is the regression guard for issue #3197
// (hx-on attribute-name XSS class): Section.Attrs in a Rotator slide must
// reject all hx-on:*, hx-on::*, hx-on-* names and their data- prefixed
// equivalents (data-hx-on:*, data-hx-on-*).
//
// htmx evaluates hx-on attribute values as JavaScript. Before the rotator fix,
// isHTMXOnAttrName was not called from rotator.safeAttrName, so these names
// passed the character-set check and were emitted verbatim.
//
// NEGATIVE-CONTROL: each case FAILS against pre-fix rotator code.
func TestSection_HxOnAttrsDropped(t *testing.T) {
	cases := []struct {
		name    string
		attrKey string
	}{
		// bare hx-on forms
		{"hx-on:click", "hx-on:click"},
		{"hx-on:htmx:after-request", "hx-on:htmx:after-request"},
		{"hx-on::after-request (double-colon)", "hx-on::after-request"},
		{"hx-on-click (dash form)", "hx-on-click"},
		{"HX-ON:click (uppercase)", "HX-ON:click"},
		// data- prefix variants
		{"data-hx-on:click", "data-hx-on:click"},
		{"data-hx-on:htmx:after-request", "data-hx-on:htmx:after-request"},
		{"data-hx-on::after-request", "data-hx-on::after-request"},
		{"data-hx-on-click", "data-hx-on-click"},
		{"DATA-HX-ON:click (uppercase)", "DATA-HX-ON:click"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			slides := []rotator.SlideOpts{
				{
					Content: view.Section{
						Attrs:    map[string]string{tc.attrKey: "alert(document.cookie)"},
						Children: []view.Node{view.Text{Value: "content"}},
					},
				},
			}
			html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))
			lower := strings.ToLower(html)
			if strings.Contains(lower, "hx-on:") || strings.Contains(lower, "hx-on-") {
				t.Errorf("hx-on key %q was not dropped in rotator; got: %s",
					tc.attrKey, html)
			}
			if strings.Contains(html, "alert(") {
				t.Errorf("hx-on payload not blocked for key %q in rotator; got: %s",
					tc.attrKey, html)
			}
		})
	}
}

// TestSection_URLBearingAttrsSchemeNeutralised is the regression guard for
// issue #3241: URL-bearing Section.Attrs keys (href, src, action, hx-get,
// hx-post, hx-put, hx-delete, hx-patch, hx-push-url, and the HTML4-legacy set)
// must have a javascript:/data:/vbscript: value neutralised to "#" — the same
// safeURL chokepoint htmltmpl.writeExtraAttrs applies via isURLBearingAttrName.
//
// Before the fix, rotator's Attrs loop applied only safeAttrName + the htmx
// JS-sink sanitisers, so a URL-bearing key emitted its value via attrEscape
// (HTML-escape only), letting a live javascript: scheme reach the DOM.
//
// Property: the dangerous scheme literal must NOT survive in the rendered
// output; the attribute name itself is preserved (the key is legitimate).
// NEGATIVE-CONTROL: each case FAILS against pre-fix rotator code.
func TestSection_URLBearingAttrsSchemeNeutralised(t *testing.T) {
	urlAttrs := []string{
		"href", "src", "action",
		"hx-get", "hx-post", "hx-put", "hx-delete", "hx-patch", "hx-push-url",
		"xlink:href", "ping", "poster", "cite", "longdesc", "background",
		"data", "codebase",
		"HX-GET", // case-insensitivity bypass attempt
	}
	dangerous := []string{
		"javascript:alert(document.cookie)",
		"vbscript:msgbox(1)",
		"data:text/html,<script>alert(1)</script>",
	}
	for _, key := range urlAttrs {
		for _, payload := range dangerous {
			t.Run(key+"="+payload, func(t *testing.T) {
				slides := []rotator.SlideOpts{
					{
						Content: view.Section{
							Attrs:    map[string]string{key: payload},
							Children: []view.Node{view.Text{Value: "x"}},
						},
					},
				}
				html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))
				for _, scheme := range []string{"javascript:", "vbscript:", "data:"} {
					if strings.Contains(strings.ToLower(html), scheme) {
						t.Errorf("URL-bearing attr %q leaked scheme %q into rotator output\nHTML: %s",
							key, scheme, html)
					}
				}
				// The neutralised placeholder must be present for the key.
				if !strings.Contains(html, `="#"`) {
					t.Errorf("expected neutralised value #= for URL-bearing attr %q; got: %s",
						key, html)
				}
			})
		}
	}
}

// TestSection_URLBearingAttrsLegitimatePassThrough guards against over-blocking:
// a benign relative/absolute URL in a URL-bearing Attrs key must survive
// unchanged (issue #3241 — the guard is scheme-block, not value-strip).
func TestSection_URLBearingAttrsLegitimatePassThrough(t *testing.T) {
	cases := map[string]string{
		"hx-get": "/api/data?page=2",
		"href":   "https://example.com/path",
		"src":    "/static/img.png",
	}
	for key, val := range cases {
		t.Run(key, func(t *testing.T) {
			slides := []rotator.SlideOpts{
				{
					Content: view.Section{
						Attrs:    map[string]string{key: val},
						Children: []view.Node{view.Text{Value: "x"}},
					},
				},
			}
			html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))
			// attrEscape turns & into &amp; etc.; these values have no such
			// chars, so they must appear verbatim.
			want := key + `="` + val + `"`
			if !strings.Contains(html, want) {
				t.Errorf("legitimate URL-bearing attr %q=%q did not survive\nwant substring %q\nHTML: %s",
					key, val, want, html)
			}
		})
	}
}

// TestSection_DangerousAttrNamesDropped is the regression guard for issue #3242:
// the formaction and srcdoc Section.Attrs keys must be dropped wholesale —
// formaction is a per-button form-action override carrying a javascript: URL
// that bypasses the Form.Action guard; srcdoc is a raw-HTML <iframe> injection.
// Mirrors htmltmpl.safeAttrName's isDangerousAttrName block.
//
// NEGATIVE-CONTROL: each case FAILS against pre-fix rotator code (safeAttrName
// lacked isDangerousAttrName, so both keys passed through).
func TestSection_DangerousAttrNamesDropped(t *testing.T) {
	cases := []struct {
		name    string
		attrKey string
		payload string
	}{
		{"formaction", "formaction", "javascript:alert(1)"},
		{"formaction uppercase", "FORMACTION", "javascript:alert(1)"},
		{"srcdoc", "srcdoc", "<script>alert(document.cookie)</script>"},
		{"srcdoc mixed-case", "SrcDoc", "<script>alert(1)</script>"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			slides := []rotator.SlideOpts{
				{
					Content: view.Section{
						Attrs:    map[string]string{tc.attrKey: tc.payload},
						Children: []view.Node{view.Text{Value: "content"}},
					},
				},
			}
			html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))
			lower := strings.ToLower(html)
			if strings.Contains(lower, strings.ToLower(tc.attrKey)+"=") {
				t.Errorf("dangerous attr key %q was not dropped in rotator; got: %s",
					tc.attrKey, html)
			}
			if strings.Contains(html, "alert(") {
				t.Errorf("dangerous attr payload leaked for key %q; got: %s",
					tc.attrKey, html)
			}
		})
	}
}

// TestSection_SrcsetPerCandidateSanitised is the regression guard for issue
// #3243: a srcset Section.Attrs value is a comma-separated candidate list; each
// candidate's URL must be routed through the shared safeSrcset scheme-block, not
// merely HTML-escaped. Mirrors htmltmpl.writeExtraAttrs's srcset special case.
//
// Before the fix, rotator's Attrs loop had no srcset branch, so a
// "javascript:alert(1) 1x" candidate emitted its scheme verbatim.
//
// NEGATIVE-CONTROL: fails against pre-fix rotator code.
func TestSection_SrcsetPerCandidateSanitised(t *testing.T) {
	cases := []struct {
		name   string
		srcset string
	}{
		{"single js candidate", "javascript:alert(1) 1x"},
		{"js candidate among safe", "/img/a.png 1x, javascript:alert(1) 2x"},
		{"tab-obfuscated js", "java\tscript:alert(1) 1x"},
		{"data candidate", "data:text/html,<script>1</script> 1x"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			slides := []rotator.SlideOpts{
				{
					Content: view.Section{
						Attrs:    map[string]string{"srcset": tc.srcset},
						Children: []view.Node{view.Text{Value: "x"}},
					},
				},
			}
			html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))
			for _, scheme := range []string{"javascript:", "vbscript:", "data:"} {
				if strings.Contains(strings.ToLower(html), scheme) {
					t.Errorf("srcset candidate leaked scheme %q into rotator output\nHTML: %s",
						scheme, html)
				}
			}
		})
	}
}

// TestSection_SrcsetLegitimatePassThrough guards against over-blocking a benign
// srcset: safe candidate URLs and their descriptors must survive (issue #3243).
func TestSection_SrcsetLegitimatePassThrough(t *testing.T) {
	slides := []rotator.SlideOpts{
		{
			Content: view.Section{
				Attrs:    map[string]string{"srcset": "/img/hero.webp 1x, /img/hero@2x.webp 2x"},
				Children: []view.Node{view.Text{Value: "x"}},
			},
		},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))
	for _, want := range []string{"/img/hero.webp 1x", "/img/hero@2x.webp 2x"} {
		if !strings.Contains(html, want) {
			t.Errorf("legitimate srcset candidate %q did not survive\nHTML: %s", want, html)
		}
	}
}
