package loadingstate_test

// loadingstate_test.go — golden output tests for the loadingstate builder.
//
// Two test groups:
//
//  1. Golden output tests (TestLoadingState_GoldenOutputs): byte-exact
//     assertions against the historical LoadingState wire shape. These golden
//     strings are now the sole oracle — the view.LoadingState IR type was
//     removed in Phase 2 of the IR-tier tidy-up.
//
//  2. CSS-injection / legitimate-length tests (ported from
//     renderer_security_sinks_test.go): the Width/Height CSS-length
//     validation guard (issue #1085) must behave identically.
//
// All tests use the htmltmpl renderer via a fragment render, matching the
// shape of the historical conformance golden fixtures.

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/htmltmpl"
	"github.com/inxpired/hexago-runtime/view/loadingstate"
)

// renderBuilderFragmentStr renders the node returned by LoadingState inside a
// Fragment and returns the full HTML string. Fails the test on render error.
func renderBuilderFragmentStr(t *testing.T, opts loadingstate.LoadingStateOpts) string {
	t.Helper()
	node := loadingstate.LoadingState(opts)
	var buf bytes.Buffer
	if err := htmltmpl.New().RenderFragment(context.Background(), &buf,
		view.Fragment{Children: []view.Node{node}},
	); err != nil {
		t.Fatalf("RenderFragment: %v", err)
	}
	return buf.String()
}

// TestLoadingState_GoldenOutputs verifies byte-exact output of the loadingstate
// builder for every historical conformance fixture shape. The Want strings are
// the byte-stable golden values from the historical view.loadingStateFixtures()
// — a divergence fails CI immediately.
//
// Fixture inventory:
//
//   - rect single with Width+Height
//   - line single (no size style)
//   - circle single with Width+Height
//   - multiple lines (Count 3)
func TestLoadingState_GoldenOutputs(t *testing.T) {
	css := loadingstate.ScopedCSS
	cases := []struct {
		name string
		opts loadingstate.LoadingStateOpts
		want string
	}{
		{
			// LoadingState rect single — card/table-row placeholder.
			name: "rect single Width+Height",
			opts: loadingstate.LoadingStateOpts{Shape: loadingstate.LoadingRect, Width: "100%", Height: "40px"},
			want: `<div>` + css + `<div class="animate-pulse bg-zinc-200 rounded loading-rect" style="width:100%;height:40px;" role="status" aria-busy="true"></div></div>`,
		},
		{
			// LoadingState line single — text-line placeholder; no size style.
			name: "line single no size",
			opts: loadingstate.LoadingStateOpts{Shape: loadingstate.LoadingLine},
			want: `<div>` + css + `<div class="animate-pulse bg-zinc-200 rounded loading-line" role="status" aria-busy="true"></div></div>`,
		},
		{
			// LoadingState circle single — avatar placeholder.
			name: "circle single Width+Height",
			opts: loadingstate.LoadingStateOpts{Shape: loadingstate.LoadingCircle, Width: "40px", Height: "40px"},
			want: `<div>` + css + `<div class="animate-pulse bg-zinc-200 rounded loading-circle" style="width:40px;height:40px;" role="status" aria-busy="true"></div></div>`,
		},
		{
			// LoadingState multiple — 3 line skeletons wrapped in role=status div.
			name: "multiple lines Count 3",
			opts: loadingstate.LoadingStateOpts{Shape: loadingstate.LoadingLine, Count: 3},
			want: `<div>` + css + `<div class="space-y-2" role="status" aria-busy="true"><div class="animate-pulse bg-zinc-200 rounded loading-line"></div><div class="animate-pulse bg-zinc-200 rounded loading-line"></div><div class="animate-pulse bg-zinc-200 rounded loading-line"></div></div></div>`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := renderBuilderFragmentStr(t, tc.opts)
			if got != tc.want {
				t.Errorf("builder output is NOT byte-identical to the golden fixture:\n got:  %s\n want: %s", got, tc.want)
			}
		})
	}
}

// TestLoadingState_ScopedCSSIsPresent verifies that the returned node's
// rendered output contains the scoped <style> block for every shape variant.
func TestLoadingState_ScopedCSSIsPresent(t *testing.T) {
	for _, shape := range []loadingstate.LoadingShape{
		loadingstate.LoadingRect,
		loadingstate.LoadingLine,
		loadingstate.LoadingCircle,
	} {
		t.Run(string(shape), func(t *testing.T) {
			got := renderBuilderFragmentStr(t, loadingstate.LoadingStateOpts{Shape: shape})
			if !strings.Contains(got, "<style>") {
				t.Errorf("shape %q: rendered output missing <style> block", shape)
			}
			if !strings.Contains(got, "prefers-reduced-motion") {
				t.Errorf("shape %q: scoped CSS missing prefers-reduced-motion rule", shape)
			}
			if !strings.Contains(got, "prefers-color-scheme: dark") {
				t.Errorf("shape %q: scoped CSS missing dark-mode rule", shape)
			}
		})
	}
}

// TestLoadingState_AriaAttributes verifies that role="status" and
// aria-busy="true" are present in all rendered variants.
func TestLoadingState_AriaAttributes(t *testing.T) {
	cases := []struct {
		name   string
		opts   loadingstate.LoadingStateOpts
		wantOn string // "outer" (wrapper for Count>1) or "single"
	}{
		{name: "single element", opts: loadingstate.LoadingStateOpts{}},
		{name: "multiple elements", opts: loadingstate.LoadingStateOpts{Count: 3}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := renderBuilderFragmentStr(t, tc.opts)
			if !strings.Contains(got, `role="status"`) {
				t.Errorf("opts=%+v: rendered output missing role=\"status\";\n got: %s", tc.opts, got)
			}
			if !strings.Contains(got, `aria-busy="true"`) {
				t.Errorf("opts=%+v: rendered output missing aria-busy=\"true\";\n got: %s", tc.opts, got)
			}
		})
	}
}

// TestLoadingState_CountWrapperShape verifies:
//   - Count ≤ 1: single element, no outer space-y-2 wrapper.
//   - Count > 1: outer space-y-2 wrapper present, inner elements have no aria.
func TestLoadingState_CountWrapperShape(t *testing.T) {
	t.Run("single (Count 0)", func(t *testing.T) {
		got := renderBuilderFragmentStr(t, loadingstate.LoadingStateOpts{Count: 0})
		if strings.Contains(got, `class="space-y-2"`) {
			t.Errorf("Count 0 should not emit outer space-y-2 wrapper;\n got: %s", got)
		}
	})

	t.Run("single (Count 1)", func(t *testing.T) {
		got := renderBuilderFragmentStr(t, loadingstate.LoadingStateOpts{Count: 1})
		if strings.Contains(got, `class="space-y-2"`) {
			t.Errorf("Count 1 should not emit outer space-y-2 wrapper;\n got: %s", got)
		}
	})

	t.Run("multiple (Count 3)", func(t *testing.T) {
		got := renderBuilderFragmentStr(t, loadingstate.LoadingStateOpts{Count: 3})
		if !strings.Contains(got, `class="space-y-2"`) {
			t.Errorf("Count 3 should emit outer space-y-2 wrapper;\n got: %s", got)
		}
	})
}

// TestLoadingState_ShapeClassEmission verifies that each shape variant
// emits the correct shape-specific CSS class.
func TestLoadingState_ShapeClassEmission(t *testing.T) {
	cases := []struct {
		shape     loadingstate.LoadingShape
		wantClass string
	}{
		{loadingstate.LoadingRect, "loading-rect"},
		{loadingstate.LoadingLine, "loading-line"},
		{loadingstate.LoadingCircle, "loading-circle"},
	}

	for _, tc := range cases {
		t.Run(string(tc.shape), func(t *testing.T) {
			got := renderBuilderFragmentStr(t, loadingstate.LoadingStateOpts{Shape: tc.shape})
			if !strings.Contains(got, tc.wantClass) {
				t.Errorf("shape %q: rendered output missing class %q;\n got: %s", tc.shape, tc.wantClass, got)
			}
		})
	}
}

// ─────────────────────────── CSS-injection / length guard (issue #1085) ───────────

// TestLoadingState_WidthHeightRejectCSSInjection is the #1085 backstop for
// the builder package: every CSS-injection payload in Width/Height must be
// dropped, while a legitimate length token survives.
// Ported from view/htmltmpl/renderer_security_sinks_test.go.
func TestLoadingState_WidthHeightRejectCSSInjection(t *testing.T) {
	payloads := []string{
		`1px;background:url(javascript:alert(1))`,
		`1px}</style><script>alert(1)</script><style>`,
		`expression(alert(1))`,
		`100px;position:fixed;z-index:9999`,
		`url(http://evil/x)`,
		`calc(100% - 0px)`,
	}

	for _, payload := range payloads {
		t.Run("Width/"+payload, func(t *testing.T) {
			got := renderBuilderFragmentStr(t, loadingstate.LoadingStateOpts{Width: payload})
			if strings.Contains(got, "background:") || strings.Contains(got, "position:fixed") ||
				strings.Contains(got, "expression(") || strings.Contains(got, "url(") ||
				strings.Contains(got, "calc(") || strings.Contains(got, "z-index") {
				t.Errorf("CSS injection survived in Width style for %q\n got: %s", payload, got)
			}
		})
		t.Run("Height/"+payload, func(t *testing.T) {
			got := renderBuilderFragmentStr(t, loadingstate.LoadingStateOpts{Height: payload})
			if strings.Contains(got, "background:") || strings.Contains(got, "position:fixed") ||
				strings.Contains(got, "expression(") || strings.Contains(got, "url(") ||
				strings.Contains(got, "calc(") || strings.Contains(got, "z-index") {
				t.Errorf("CSS injection survived in Height style for %q\n got: %s", payload, got)
			}
		})
	}
}

// TestLoadingState_LegitimateLengthsPassThrough guards against over-blocking
// the CSS-length validator: documented valid units must survive into the style
// attribute. Ported from renderer_security_sinks_test.go.
func TestLoadingState_LegitimateLengthsPassThrough(t *testing.T) {
	for _, good := range []string{"200px", "100%", "12rem", "1.5em", "40vh", "0"} {
		t.Run(good, func(t *testing.T) {
			got := renderBuilderFragmentStr(t, loadingstate.LoadingStateOpts{Width: good, Height: good})
			if !strings.Contains(got, "width:"+good+";") {
				t.Errorf("legitimate Width %q did not reach style attribute\n got: %s", good, got)
			}
			if !strings.Contains(got, "height:"+good+";") {
				t.Errorf("legitimate Height %q did not reach style attribute\n got: %s", good, got)
			}
		})
	}
}

// TestLoadingState_CSSLengthGrammarEdgeCases pins the CSS-length grammar edges
// of safeCSSLength (issue #1085): signed lengths pass, a trailing-dot value is
// rejected, a unitless non-zero value is rejected, and a bare "0" is accepted.
// Ported from the historical renderer_coverage_gap_test.go TestSafeCSSLength_*
// suite when LoadingState was demoted to a Tier-2 builder.
func TestLoadingState_CSSLengthGrammarEdgeCases(t *testing.T) {
	t.Run("empty omits style attr", func(t *testing.T) {
		got := renderBuilderFragmentStr(t, loadingstate.LoadingStateOpts{Width: "", Height: ""})
		if strings.Contains(got, "style=") {
			t.Fatalf("empty Width/Height must not emit a style attr;\n got: %s", got)
		}
	})
	t.Run("leading + sign accepted", func(t *testing.T) {
		got := renderBuilderFragmentStr(t, loadingstate.LoadingStateOpts{Width: "+10px"})
		if !strings.Contains(got, "width:+10px") {
			t.Fatalf("signed CSS length +10px must be emitted;\n got: %s", got)
		}
	})
	t.Run("leading - sign accepted", func(t *testing.T) {
		got := renderBuilderFragmentStr(t, loadingstate.LoadingStateOpts{Height: "-5rem"})
		if !strings.Contains(got, "height:-5rem") {
			t.Fatalf("signed CSS length -5rem must be emitted;\n got: %s", got)
		}
	})
	t.Run("trailing dot rejected", func(t *testing.T) {
		got := renderBuilderFragmentStr(t, loadingstate.LoadingStateOpts{Width: "10.px"})
		if strings.Contains(got, "width:10.px") {
			t.Fatalf("trailing-dot CSS length must be rejected;\n got: %s", got)
		}
	})
	t.Run("unitless non-zero rejected", func(t *testing.T) {
		got := renderBuilderFragmentStr(t, loadingstate.LoadingStateOpts{Width: "5"})
		if strings.Contains(got, "width:5;") {
			t.Fatalf("unitless non-zero CSS length must be rejected;\n got: %s", got)
		}
	})
	t.Run("unitless zero accepted", func(t *testing.T) {
		got := renderBuilderFragmentStr(t, loadingstate.LoadingStateOpts{Width: "0"})
		if !strings.Contains(got, "width:0;") {
			t.Fatalf("unitless zero must be accepted;\n got: %s", got)
		}
	})
}

// ───────────────── Class XSS regression (#2999) ───────────────────────────

// TestLoadingState_ClassXSSEscaped is the regression backstop for issue #2999:
// the user-controlled Class field must be HTML-escaped at the sink so that an
// attacker cannot inject additional HTML attributes (e.g. event handlers) by
// embedding quote characters in the Class string.
//
// The security property being asserted: unescaped double-quote characters in
// opts.Class must NOT appear in the rendered output. Specifically, no literal
// `"` may appear between the opening `class="` and the closing `"` that ends
// the attribute — the whole value must be HTML-entity-encoded, preventing
// attribute breakout. The strings `onmouseover=`, `onerror=`, `<script>` etc.
// appearing inside the entity-encoded class value are harmless text content;
// what is dangerous is an UNESCAPED double-quote that lets the injected payload
// terminate the attribute and start a new one.
func TestLoadingState_ClassXSSEscaped(t *testing.T) {
	payloads := []struct {
		name  string
		class string
		// mustNotLiteral: these strings must NOT appear as literal bytes (unescaped);
		// they should only ever appear after HTML encoding (as &#34;, &lt;, etc.).
		mustNotLiteral []string
		mustHave       []string // HTML-encoded forms that MUST appear in the output
	}{
		{
			// Attacker injects a double-quote followed by attribute-breakout payload.
			// After escaping, the `"` becomes `&#34;` and cannot terminate the attribute.
			name:           "onmouseover injection via double-quote breakout",
			class:          `" onmouseover="alert(document.cookie)" x="`,
			mustNotLiteral: []string{`" onmouseover="`},    // literal unescaped " that would break out
			mustHave:       []string{`&#34; onmouseover=`}, // entity-encoded form is safe
		},
		{
			// angle-bracket breakout attempt: `"><img src=x onerror=alert(1)>`
			// After escaping: &#34;&gt;&lt;img … — cannot inject elements.
			name:           "onerror injection via quote+angle-bracket breakout",
			class:          `"><img src=x onerror=alert(1)>`,
			mustNotLiteral: []string{`"><img`, `<img src=x`}, // literal angle-bracket breakout
			mustHave:       []string{`&#34;&gt;&lt;img`},     // entity-encoded form
		},
		{
			name:           "script tag injection via quote and angle bracket",
			class:          `"><script>alert(1)</script><div class="`,
			mustNotLiteral: []string{`"><script>`, `<script>`, `</script>`},
			mustHave:       []string{`&#34;&gt;&lt;script&gt;`},
		},
		{
			// Legitimate extra classes must pass through unchanged.
			name:     "legitimate extra class passes through",
			class:    "extra-shimmer custom-bg",
			mustHave: []string{"extra-shimmer", "custom-bg"},
		},
	}

	for _, tc := range payloads {
		t.Run(tc.name, func(t *testing.T) {
			got := renderBuilderFragmentStr(t, loadingstate.LoadingStateOpts{
				Class: tc.class,
			})
			for _, forbidden := range tc.mustNotLiteral {
				if strings.Contains(got, forbidden) {
					t.Errorf("XSS: unescaped literal %q found in output for class=%q — attribute breakout not neutralised\n got: %s",
						forbidden, tc.class, got)
				}
			}
			for _, required := range tc.mustHave {
				if !strings.Contains(got, required) {
					t.Errorf("class=%q: expected HTML-encoded form %q absent from output\n got: %s",
						tc.class, required, got)
				}
			}
		})
	}
}

// TestLoadingState_ClassXSSEscaped_MultiCount verifies the XSS fix (#2999)
// also holds for the multi-element (Count > 1) rendering path where the class
// is written on each inner <div>.
func TestLoadingState_ClassXSSEscaped_MultiCount(t *testing.T) {
	// The critical property: after HTML-escaping, no literal unescaped double-quote
	// from the payload may appear between the class attribute's opening `class="`
	// and its closing `"`. The `" ` sequence (quote followed by space) is the
	// canonical attribute-breakout signature.
	payload := `" onmouseover="alert(1)" x="`
	got := renderBuilderFragmentStr(t, loadingstate.LoadingStateOpts{
		Class: payload,
		Count: 3,
	})
	// The literal sequence `" onmouseover="` would mean the double-quote broke out
	// of the class attribute. It must not appear.
	if strings.Contains(got, `" onmouseover="`) {
		t.Errorf("XSS attribute breakout survived in multi-count path for Class=%q\n got: %s", payload, got)
	}
	// The entity-encoded form must appear (confirming the value was HTML-escaped).
	if !strings.Contains(got, `&#34; onmouseover=`) {
		t.Errorf("expected HTML-entity-encoded form of payload in multi-count output for Class=%q\n got: %s", payload, got)
	}
}

// ─────────────────────────── ScopedCSS constant ───────────────────────────

// TestLoadingState_ScopedCSSConstantMatchesEmitted verifies that the exported
// [loadingstate.ScopedCSS] constant is byte-identical to what the builder
// actually emits in its rendered output.
func TestLoadingState_ScopedCSSConstantMatchesEmitted(t *testing.T) {
	got := renderBuilderFragmentStr(t, loadingstate.LoadingStateOpts{})
	if !strings.Contains(got, loadingstate.ScopedCSS) {
		t.Errorf("ScopedCSS constant does not appear in rendered output;\n got: %s", got)
	}
}

// TestLoadingState_ScopedCSSContainsReducedMotionAndDark verifies the
// exported ScopedCSS constant carries the required rules.
func TestLoadingState_ScopedCSSContainsReducedMotionAndDark(t *testing.T) {
	css := loadingstate.ScopedCSS
	if !strings.Contains(css, "prefers-reduced-motion: reduce") {
		t.Errorf("ScopedCSS missing prefers-reduced-motion: reduce")
	}
	if !strings.Contains(css, "animation: none !important") {
		t.Errorf("ScopedCSS missing animation: none !important in reduced-motion rule")
	}
	if !strings.Contains(css, "prefers-color-scheme: dark") {
		t.Errorf("ScopedCSS missing prefers-color-scheme: dark")
	}
	if !strings.Contains(css, `[data-theme="dark"]`) {
		t.Errorf("ScopedCSS missing [data-theme=\"dark\"] override")
	}
	if !strings.Contains(css, ".no-anim .animate-pulse") {
		t.Errorf("ScopedCSS missing .no-anim programmatic suppression hook")
	}
}

// ─────────────────────── LoadingLabel accessible name (#2680) ─────────────────────

// TestLoadingState_LoadingLabel_SingleElement is the regression backstop for
// issue #2680: when LoadingLabel is non-empty it must be emitted as
// aria-label="..." on the role=status element so screen readers can announce
// what is loading. This covers the single-element (Count ≤ 1) path.
func TestLoadingState_LoadingLabel_SingleElement(t *testing.T) {
	got := renderBuilderFragmentStr(t, loadingstate.LoadingStateOpts{
		LoadingLabel: "Loading search results",
	})
	if !strings.Contains(got, `aria-label="Loading search results"`) {
		t.Errorf("LoadingLabel single: expected aria-label in output\n got: %s", got)
	}
	// Must appear on the same element as role=status.
	if !strings.Contains(got, `role="status"`) {
		t.Errorf("LoadingLabel single: role=status must still be present\n got: %s", got)
	}
}

// TestLoadingState_LoadingLabel_MultipleElements verifies that LoadingLabel is
// emitted on the outer wrapper element (role=status) when Count > 1.
func TestLoadingState_LoadingLabel_MultipleElements(t *testing.T) {
	got := renderBuilderFragmentStr(t, loadingstate.LoadingStateOpts{
		Count:        3,
		LoadingLabel: "Loading comments",
	})
	if !strings.Contains(got, `aria-label="Loading comments"`) {
		t.Errorf("LoadingLabel multiple: expected aria-label on wrapper\n got: %s", got)
	}
	// Must appear on the outer space-y-2 wrapper.
	if !strings.Contains(got, `class="space-y-2" role="status" aria-busy="true" aria-label="Loading comments"`) {
		t.Errorf("LoadingLabel multiple: aria-label must be on the space-y-2 wrapper\n got: %s", got)
	}
}

// TestLoadingState_LoadingLabel_EmptyOmitsAttr verifies that an empty
// LoadingLabel does NOT emit an aria-label attribute (back-compat invariant:
// no aria-label for decorative skeleton shimmers to avoid SR noise).
func TestLoadingState_LoadingLabel_EmptyOmitsAttr(t *testing.T) {
	got := renderBuilderFragmentStr(t, loadingstate.LoadingStateOpts{})
	if strings.Contains(got, `aria-label=`) {
		t.Errorf("empty LoadingLabel: must not emit aria-label attribute\n got: %s", got)
	}
}

// TestLoadingState_LoadingLabel_HTMLEscaped verifies that a LoadingLabel
// containing HTML special characters is HTML-escaped before emission.
func TestLoadingState_LoadingLabel_HTMLEscaped(t *testing.T) {
	got := renderBuilderFragmentStr(t, loadingstate.LoadingStateOpts{
		LoadingLabel: `Loading "results" for <query>`,
	})
	// Must not contain literal quotes or angle brackets unescaped.
	if strings.Contains(got, `aria-label="Loading "results"`) {
		t.Errorf("LoadingLabel: unescaped quote in aria-label\n got: %s", got)
	}
	if strings.Contains(got, `<query>`) {
		t.Errorf("LoadingLabel: unescaped angle brackets in aria-label\n got: %s", got)
	}
	// Must contain the escaped version.
	if !strings.Contains(got, `aria-label=`) {
		t.Errorf("LoadingLabel: aria-label missing from output\n got: %s", got)
	}
}
