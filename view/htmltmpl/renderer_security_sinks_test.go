package htmltmpl_test

// renderer_security_sinks_test.go — the Wave-7 security-cluster regression
// backstop (issues #1082 #1083 #1084 #1085 #1086 #1096).
//
// Root theme: a security chokepoint (safeHref / the writeAttr attr-name
// guard) is only as good as the SET of sinks routed through it. #824/#940
// fixed Link.Href / Image.Src; this file enumerates EVERY URL-bearing
// attribute sink and EVERY Attrs-map-key sink so that a future un-routed
// sink — a new node that writes a caller-supplied URL into href/src/action
// without safeHref, or a new Attrs escape hatch that doesn't reach
// writeExtraAttrs — fails CI here.
//
// Two enumerated tables drive the assertions:
//
//   - urlSinks:  one entry per (node, URL field). Each is rendered with a
//     javascript:/data:/vbscript:/mixed-case payload and the output is
//     asserted to be neutralised (scheme does not survive).
//   - attrsSinks: one entry per node exposing the caller-controlled
//     Attrs map[string]string escape hatch. Each is rendered with a
//     hostile attribute-NAME breakout key and the output is asserted to
//     NOT contain a live injected handler.
//
// These tests must never be deleted or weakened — they are the machine-
// enforced security contract for the Wave-7 cluster.

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/htmltmpl"
)

// renderFragmentStr renders a single node inside a Fragment and returns the
// HTML. Fails the test on any render error.
func renderFragmentStr(t *testing.T, n view.Node) string {
	t.Helper()
	var buf bytes.Buffer
	if err := htmltmpl.New().RenderFragment(context.Background(), &buf,
		view.Fragment{Children: []view.Node{n}},
	); err != nil {
		t.Fatalf("RenderFragment: %v", err)
	}
	return buf.String()
}

// renderHeadStr renders head-only nodes (Stylesheet / Script) inside a
// Page's Head and returns the full document HTML.
func renderHeadStr(t *testing.T, head ...view.Node) string {
	t.Helper()
	var buf bytes.Buffer
	if err := htmltmpl.New().RenderPage(context.Background(), &buf,
		view.Page{Title: "t", Head: head, Body: []view.Node{view.Text{Value: "x"}}},
	); err != nil {
		t.Fatalf("RenderPage: %v", err)
	}
	return buf.String()
}

// dangerousSchemePayloads is the set of URI-scheme payloads every URL sink
// must neutralise. Mixed-case JaVaScRiPt: guards the case-insensitivity of
// safeHref (a lower-casing bypass is a classic regression). The
// control-char and whitespace entries guard issue #1793: browsers strip C0
// control chars and leading whitespace during URL normalisation, so a naive
// HasPrefix check on the un-normalised string would be bypassed.
var dangerousSchemePayloads = []string{
	"javascript:alert(1)",
	"JaVaScRiPt:alert(1)",
	"data:text/html,<script>alert(1)</script>",
	"vbscript:msgbox(1)",
	// #1793 — control-char bypass vectors.
	"\tjavascript:alert(1)",   // TAB before scheme
	"java\tscript:alert(1)",   // TAB inside scheme
	"\x00javascript:alert(1)", // NUL before scheme
	"java\x00script:alert(1)", // NUL inside scheme
	" javascript:alert(1)",    // leading space
	"  data:text/html,x",      // two leading spaces before data:
	"\tvbscript:msgbox(1)",    // TAB before vbscript:
}

// urlSink names a node + the rendered HTML of that node with the given URL
// payload threaded into its URL-bearing field. Adding a new node with a
// caller-supplied URL field WITHOUT adding it here (and routing it through
// safeHref) is the failure mode this table is designed to catch — the
// reviewer checklist is "new URL field → new urlSinks entry".
type urlSink struct {
	name   string
	render func(payload string) view.Node
	// headOnly nodes (Stylesheet/Script) render via RenderPage's Head.
	headOnly bool
}

var urlSinks = []urlSink{
	{
		name:   "Link.Href (#824)",
		render: func(p string) view.Node { return view.Link{Href: p, Label: "x"} },
	},
	{
		name:   "Image.Src (#940)",
		render: func(p string) view.Node { return view.Image{Src: p, Alt: "x"} },
	},
	{
		name:     "Stylesheet.Href (#1083)",
		render:   func(p string) view.Node { return view.Stylesheet{Href: p} },
		headOnly: true,
	},
	{
		name:     "Script.Src (#1083)",
		render:   func(p string) view.Node { return view.Script{Src: p} },
		headOnly: true,
	},
	{
		name:   "Avatar.ImageURL (#1084)",
		render: func(p string) view.Node { return view.Avatar{ImageURL: p, Initials: "AB"} },
	},
	// Cluster-C (sec3) — previously unguarded sinks now routed through safeHref.
	{
		name: "Form.Action (sec3-C)",
		render: func(p string) view.Node {
			return view.Form{Action: p, Fields: []view.Node{view.Text{Value: "x"}}}
		},
	},
	{
		name: "Image.Srcset (sec3-C)",
		render: func(p string) view.Node {
			// p is the URL payload; thread it through a srcset candidate so the
			// sanitiser must strip the dangerous scheme from the candidate URL.
			return view.Image{Src: "/safe.png", Srcset: p + " 1x", Alt: "x"}
		},
	},
	// HTMXBehavior URL fields (#2836) — hx-get/post/put/delete/push-url must
	// pass through safeHref in writeHTMXAttrs, consistent with Form.Action /
	// Link.Href. Wrapped in a Link so the node is renderable as a fragment.
	{
		name: "HTMXBehavior.Get (#2836)",
		render: func(p string) view.Node {
			return view.Link{Href: "/safe", Label: "x",
				Behavior: view.HTMXBehavior{Get: p, Target: "#out", Swap: "outerHTML"}}
		},
	},
	{
		name: "HTMXBehavior.Post (#2836)",
		render: func(p string) view.Node {
			return view.Button{Label: "x", Kind: view.ButtonAction,
				Behavior: view.HTMXBehavior{Post: p, Target: "#out"}}
		},
	},
	{
		name: "HTMXBehavior.Put (#2836)",
		render: func(p string) view.Node {
			return view.Button{Label: "x", Kind: view.ButtonAction,
				Behavior: view.HTMXBehavior{Put: p, Target: "#out"}}
		},
	},
	{
		name: "HTMXBehavior.Delete (#2836)",
		render: func(p string) view.Node {
			return view.Button{Label: "x", Kind: view.ButtonAction,
				Behavior: view.HTMXBehavior{Delete: p, Target: "#out"}}
		},
	},
	{
		name: "HTMXBehavior.PushURL (#2834)",
		render: func(p string) view.Node {
			return view.Link{Href: "/safe", Label: "x",
				Behavior: view.HTMXBehavior{Get: "/data", Target: "#out", PushURL: p}}
		},
	},
	// Pagination.BaseHref and FilterBar.Action URL-sink cases moved to the
	// Tier-2 builder packages' XSS tests (view/pagination,
	// view/filterbar) — Pagination and FilterBar were demoted out of
	// the IR in the IR-tier tidy-up (Phase 2).
}

// TestEveryURLSinkNeutralisesDangerousSchemes is the enumerated URL-sink
// backstop. Every entry in urlSinks, crossed with every payload in
// dangerousSchemePayloads, must produce output that does NOT carry an
// executable scheme into an href/src/action attribute.
func TestEveryURLSinkNeutralisesDangerousSchemes(t *testing.T) {
	for _, s := range urlSinks {
		for _, payload := range dangerousSchemePayloads {
			t.Run(s.name+"/"+payload, func(t *testing.T) {
				var got string
				if s.headOnly {
					got = renderHeadStr(t, s.render(payload))
				} else {
					got = renderFragmentStr(t, s.render(payload))
				}
				lower := strings.ToLower(got)
				// The neutralised value is "#" (safeHref's placeholder);
				// the dangerous scheme token must not appear anywhere in
				// the emitted markup. Checking the lower-cased output also
				// catches the mixed-case JaVaScRiPt: bypass.
				for _, scheme := range []string{"javascript:", "vbscript:"} {
					if strings.Contains(lower, scheme) {
						t.Errorf("%s: %q scheme survived for payload %q\n got: %s",
							s.name, scheme, payload, got)
					}
				}
				// data: is blocked by policy on every URL sink (#940's
				// decision, extended cluster-wide). The string "data:"
				// must not survive into the markup.
				if strings.Contains(lower, "data:") {
					t.Errorf("%s: data: scheme survived for payload %q\n got: %s",
						s.name, payload, got)
				}
			})
		}
	}
}

// TestURLSinkLegitimateValuesPassThrough guards against over-blocking: a
// real https:// / relative-path / anchor value must survive every sink
// unchanged (no false positives on the security guard).
func TestURLSinkLegitimateValuesPassThrough(t *testing.T) {
	const good = "https://example.com/page"
	for _, s := range urlSinks {
		t.Run(s.name, func(t *testing.T) {
			var got string
			if s.headOnly {
				got = renderHeadStr(t, s.render(good))
			} else {
				got = renderFragmentStr(t, s.render(good))
			}
			if !strings.Contains(got, "https://example.com/page") {
				t.Errorf("%s: legitimate https URL did not pass through\n got: %s",
					s.name, got)
			}
		})
	}
}

// attrsBreakoutKeys is the set of hostile Attrs map KEYS that must NOT
// reach attribute-name position as a live attribute. Each carries a
// breakout character (space / quote / `=`) that, written verbatim, would
// inject a working event handler — the #1082 stored-XSS vector.
var attrsBreakoutKeys = []string{
	`onclick="alert(1)" data-x`,
	`x" onload="alert(1)`,
	`a=b onmouseover=alert(1)`,
	`title=x onfocus=alert(1) autofocus`,
}

// attrsSink names a node exposing the caller-controlled Attrs escape hatch
// and renders it with the given Attrs map. Every IR node with an
// `Attrs map[string]string` field must appear here — a new Attrs-bearing
// node not listed (and not routed through writeExtraAttrs) is the failure
// mode this table catches.
type attrsSink struct {
	name   string
	render func(attrs map[string]string) view.Node
}

var attrsSinks = []attrsSink{
	{"Section", func(a map[string]string) view.Node {
		return view.Section{Tag: view.SectionDiv, Attrs: a, Children: []view.Node{view.Text{Value: "x"}}}
	}},
	{"Heading", func(a map[string]string) view.Node { return view.Heading{Level: 1, Text: "x", Attrs: a} }},
	{"Field", func(a map[string]string) view.Node {
		return view.Form{Action: "/", Fields: []view.Node{view.Field{Name: "n", Label: "L", Type: view.FieldText, Attrs: a}}}
	}},
	{"Button", func(a map[string]string) view.Node { return view.Button{Label: "x", Kind: view.ButtonAction, Attrs: a} }},
	{"Link", func(a map[string]string) view.Node { return view.Link{Href: "/", Label: "x", Attrs: a} }},
	{"Form", func(a map[string]string) view.Node {
		return view.Form{Action: "/", Attrs: a, Fields: []view.Node{view.Text{Value: "x"}}}
	}},
	{"SVG", func(a map[string]string) view.Node { return view.SVG{Markup: "<path/>", Attrs: a} }},
	{"Image", func(a map[string]string) view.Node { return view.Image{Src: "/x.png", Alt: "x", Attrs: a} }},
	// FilterBar Attrs-sink case moved to view/filterbar's XSS tests —
	// FilterBar was demoted out of the IR in the IR-tier tidy-up (Phase 2).
	{"Accordion", func(a map[string]string) view.Node {
		return view.Accordion{Attrs: a, Items: []view.AccordionItem{{Title: "T", Body: []view.Node{view.Text{Value: "x"}}}}}
	}},
	// Modal.Attrs added by #2745 — escape hatch on the <dialog> element for
	// Alpine @click.outside, data-controller, aria-* etc.
	{"Modal", func(a map[string]string) view.Node {
		return view.Modal{Attrs: a}
	}},
}

// TestEveryAttrsSinkRejectsNameBreakout is the enumerated Attrs-key
// backstop for #1082. Every Attrs-bearing node, crossed with every hostile
// key, must produce output with NO injected live handler — the breakout
// key is dropped by writeExtraAttrs's safeAttrName guard.
func TestEveryAttrsSinkRejectsNameBreakout(t *testing.T) {
	for _, s := range attrsSinks {
		for _, key := range attrsBreakoutKeys {
			t.Run(s.name+"/"+key, func(t *testing.T) {
				got := renderFragmentStr(t, s.render(map[string]string{key: "v"}))
				// The hostile key MUST be dropped wholesale. No fragment
				// of the breakout (the injected handler attribute or the
				// quote+space sequence) may appear in the markup.
				for _, bad := range []string{
					`onclick="alert(1)"`,
					`onload="alert(1)"`,
					"onmouseover=alert(1)",
					"onfocus=alert(1)",
					"autofocus",
				} {
					if strings.Contains(got, bad) {
						t.Errorf("%s: attribute-name breakout %q survived (found %q)\n got: %s",
							s.name, key, bad, got)
					}
				}
			})
		}
	}
}

// TestAttrsLegitimateDirectiveNamesPassThrough guards against over-blocking
// the Attrs escape hatch: Alpine `@click`, Vue `:class` / `v-on:click`,
// htmx `hx-get`, `data-*`, `aria-*` are documented first-class uses and
// MUST survive (the conformance suite also pins a subset; this is the
// explicit security-side assertion that the #1082 guard is rejection-based,
// not a strict identifier allow-list).
func TestAttrsLegitimateDirectiveNamesPassThrough(t *testing.T) {
	legit := map[string]string{
		"@click":          "open=!open",
		"@submit.prevent": "save()",
		":class":          "{active:on}",
		"v-on:click":      "go()",
		"hx-get":          "/rows",
		"data-id":         "42",
		"aria-label":      "Toggle",
		"x-data":          "{open:false}",
	}
	got := renderFragmentStr(t, view.Button{Label: "x", Kind: view.ButtonAction, Attrs: legit})
	for name := range legit {
		if !strings.Contains(got, name+`="`) {
			t.Errorf("legitimate directive attribute %q was wrongly dropped\n got: %s", name, got)
		}
	}
}

// TestAttrsValueStillEscaped is a non-regression guard: the #1082 key fix
// must not have weakened the pre-existing value-escaping (a hostile Attrs
// VALUE must still be HTML-escaped, not just the key validated).
func TestAttrsValueStillEscaped(t *testing.T) {
	got := renderFragmentStr(t, view.Section{
		Tag:      view.SectionDiv,
		Attrs:    map[string]string{"data-x": `"><script>alert(1)</script>`},
		Children: []view.Node{view.Text{Value: "x"}},
	})
	if strings.Contains(got, "<script>alert(1)</script>") {
		t.Errorf("Attrs value was not HTML-escaped\n got: %s", got)
	}
	if !strings.Contains(got, "&lt;script&gt;") {
		t.Errorf("expected escaped &lt;script&gt; in Attrs value output\n got: %s", got)
	}
}

// The LoadingState Width/Height CSS-injection backstop (#1085) and the
// FilterBar sticky-background opacity backstop (#1096) moved to the Tier-2
// builder packages' security tests (view/loadingstate,
// view/filterbar) — LoadingState and FilterBar were demoted out of
// the IR in the IR-tier tidy-up (Phase 2).

// =============================================================================
// Cluster-C (sec3): PageMeta.Canonical — URL sink that is not a view.Node and
// therefore cannot be entered into urlSinks. Rendered via RenderPage instead.
// =============================================================================

// renderPageCanonical renders a Page with the given PageMeta.Canonical value
// and returns the full HTML output. Used by the security tests below to
// inspect the <link rel="canonical"> tag emitted into <head>.
func renderPageCanonical(t *testing.T, canonical string) string {
	t.Helper()
	var buf bytes.Buffer
	if err := htmltmpl.New().RenderPage(context.Background(), &buf, view.Page{
		Title: "t",
		Meta:  &view.PageMeta{Canonical: canonical},
		Body:  []view.Node{view.Text{Value: "x"}},
	}); err != nil {
		t.Fatalf("RenderPage: %v", err)
	}
	return buf.String()
}

// TestPageMetaCanonicalNeutralisesDangerousSchemes asserts that dangerous URI
// schemes in PageMeta.Canonical are replaced with "#" before emission — the
// same property the urlSinks table enforces for every view.Node URL field.
// PageMeta.Canonical is a special case: it is not a view.Node so cannot be
// entered into the urlSinks table; this function covers the gap.
func TestPageMetaCanonicalNeutralisesDangerousSchemes(t *testing.T) {
	for _, payload := range dangerousSchemePayloads {
		t.Run(payload, func(t *testing.T) {
			got := renderPageCanonical(t, payload)
			lower := strings.ToLower(got)
			for _, scheme := range []string{"javascript:", "vbscript:"} {
				if strings.Contains(lower, scheme) {
					t.Errorf("PageMeta.Canonical: %q scheme survived for payload %q\n got: %s",
						scheme, payload, got)
				}
			}
			if strings.Contains(lower, "data:") {
				t.Errorf("PageMeta.Canonical: data: scheme survived for payload %q\n got: %s",
					payload, got)
			}
		})
	}
}

// TestPageMetaCanonicalLegitimatePassThrough guards against over-blocking:
// a real https:// canonical URL must survive unchanged.
func TestPageMetaCanonicalLegitimatePassThrough(t *testing.T) {
	const good = "https://example.com/page"
	got := renderPageCanonical(t, good)
	if !strings.Contains(got, good) {
		t.Errorf("PageMeta.Canonical: legitimate https URL did not pass through\n got: %s", got)
	}
}

// =============================================================================
// #2189: Script.Body end-tag guard must be case-insensitive.
//
// The HTML5 RAWTEXT tokenizer closes a <script> element on ANY capitalisation
// of the end tag — </SCRIPT>, </Script>, </sCrIpT> are all equivalent.
// The previous guard used a case-sensitive strings.Contains, so a Body
// containing </SCRIPT> bypassed the guard and the following text was
// parsed by the browser as raw HTML — an XSS vector.
// =============================================================================

// scriptBodyEndTagPayloads lists the end-tag variants that must be rejected.
var scriptBodyEndTagPayloads = []string{
	"</script>",   // original lowercase — must stay rejected
	"</SCRIPT>",   // all-caps bypass vector (#2189)
	"</Script>",   // mixed-case bypass vector (#2189)
	"</sCrIpT>",   // random-case bypass vector (#2189)
	"x</SCRIPT>y", // surrounded by content
	// #2744: HTML5 RAWTEXT end-tag-open rule — whitespace/solidus before '>'.
	"</script >",   // space before '>'
	"</script\t>",  // TAB before '>'
	"</script\n>",  // LF before '>'
	"</script\r>",  // CR before '>'
	"</script\f>",  // form-feed before '>'
	"</script/>",   // solidus (self-closing form)
	"</SCRIPT >",   // all-caps + space (#2744)
	"</Script\t>",  // mixed-case + TAB (#2744)
	"x</script >y", // surrounded by content + space (#2744)
}

// TestScriptBodyRejectsEndTagCaseInsensitive asserts that every capitalisation
// of the </script> end-tag AND every HTML5 RAWTEXT end-tag-open form
// (whitespace/solidus before '>') in Script.Body causes renderScript to return
// an error. Pre-fix, only the exact lowercase form was caught (#2189 bypass for
// case; #2744 bypass for whitespace/solidus forms).
func TestScriptBodyRejectsEndTagCaseInsensitive(t *testing.T) {
	for _, payload := range scriptBodyEndTagPayloads {
		t.Run(payload, func(t *testing.T) {
			var buf bytes.Buffer
			err := htmltmpl.New().RenderPage(context.Background(), &buf, view.Page{
				Title: "t",
				Head:  []view.Node{view.Script{Body: payload}},
				Body:  []view.Node{view.Text{Value: "x"}},
			})
			if err == nil {
				t.Errorf("Script.Body %q: expected rejection error, got nil (XSS bypass possible)", payload)
			}
		})
	}
}

// TestScriptBodyLegitimateContentPassThrough guards against over-blocking:
// a Body that contains the word "script" (but no RAWTEXT end-tag-open form)
// must render fine. This also guards the #2744 fix: strings like
// "</scripting>" contain "</script" but NOT followed by a terminator — they
// must NOT be rejected (the browser does not close the element on them).
func TestScriptBodyLegitimateContentPassThrough(t *testing.T) {
	legitimate := []string{
		`console.log("hello")`,
		`var x = "script";`,
		`alert("no end tag here")`,
		// #2744: these contain '</script' but the next char is NOT a terminator,
		// so they do NOT close the script element and must NOT be rejected.
		`</scripting>`,
		`</scriptx>`,
		`</scriptXXX>`,
	}
	for _, body := range legitimate {
		t.Run(body, func(t *testing.T) {
			var buf bytes.Buffer
			err := htmltmpl.New().RenderPage(context.Background(), &buf, view.Page{
				Title: "t",
				Head:  []view.Node{view.Script{Body: body}},
				Body:  []view.Node{view.Text{Value: "x"}},
			})
			if err != nil {
				t.Errorf("Script.Body %q: unexpected error %v", body, err)
			}
		})
	}
}
