package htmltmpl_test

// renderer_hxon_xss_test.go — regression guards.
//
// VULNERABILITY:
//
// htmx evaluates hx-on:* / hx-on::* / hx-on-* attribute VALUES as JavaScript
// in the browser. When these attribute names were accepted through the dynamic
// Attrs escape hatch (view.Section.Attrs, view.Form.Attrs, etc.), an attacker
// who can influence the Attrs map key "hx-on:click" → "alert(1)" has an
// active XSS vector: htmx fires the JS body on the matching event.
//
// For example:
//
//	view.Section{Attrs: map[string]string{
//	    "hx-on:click": "alert(document.cookie)",
//	}}
//
// rendered as `<div hx-on:click="alert(document.cookie)">`, and htmx would
// execute `alert(document.cookie)` on click.
//
// REMEDIATION (4 parts):
//
//  1. HTMXBehavior.On map[string]string (typed field) — the ONLY supported
//     path for hx-on handlers; framework/trusted-author-controlled; emitted
//     by writeHTMXAttrs as hx-on:<key>="<HTML-escaped value>".
//
//  2. writeHTMXAttrs emits On as sorted hx-on:<event>="<value>" attrs.
//
//  3. inbound_htmx_views.go.tmpl migrated its Attrs["hx-on:htmx:after-request"]
//     to the typed On["htmx:after-request"] field.
//
//  4. safeAttrName / isHTMXOnAttrName blocks all hx-on:* / hx-on::* /
//     hx-on-* attribute names in caller-supplied Attrs maps.
//
// NEGATIVE-CONTROL PROPERTY: tests (a)–(d) below FAIL against pre-fix code
// that has not wired isHTMXOnAttrName, and PASS with the fix.
//
// These tests must never be deleted or weakened — they are the machine-
// enforced security contract for the hx-on XSS class.

import (
	"sort"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
)

// =============================================================================
// (a) hx-on:* colon form is blocked in Attrs
// =============================================================================

// TestHxOnColonFormBlocked asserts that caller-supplied Attrs keys matching
// the "hx-on:<event>" pattern are silently dropped. htmx evaluates these
// values as JavaScript — they are an XSS sink in caller-controlled Attrs.
func TestHxOnColonFormBlocked(t *testing.T) {
	cases := []struct {
		name    string
		attrKey string
	}{
		{"hx-on:click", "hx-on:click"},
		{"hx-on:htmx:after-request", "hx-on:htmx:after-request"},
		{"hx-on:htmx:before-send", "hx-on:htmx:before-send"},
		{"HX-ON:click (uppercase)", "HX-ON:click"},
		{"Hx-On:htmx:after-request (mixed case)", "Hx-On:htmx:after-request"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := renderFragmentStr(t, view.Section{
				Tag:      view.SectionDiv,
				Attrs:    map[string]string{tc.attrKey: "alert(document.cookie)"},
				Children: []view.Node{view.Text{Value: "content"}},
			})
			lower := strings.ToLower(got)
			// The hx-on attribute name must not appear in the output.
			if strings.Contains(lower, "hx-on:") {
				t.Errorf("hx-on: colon form Attrs key %q was not blocked; got: %s", tc.attrKey, got)
			}
			// The injected payload must not appear.
			if strings.Contains(got, "alert(") {
				t.Errorf("hx-on: payload 'alert(' was not blocked for key %q; got: %s", tc.attrKey, got)
			}
		})
	}
}

// =============================================================================
// (b) hx-on::* double-colon htmx shorthand form is blocked in Attrs
// =============================================================================

// TestHxOnDoubleColonFormBlocked asserts that the htmx shorthand
// "hx-on::<event>" double-colon form is also dropped from caller Attrs.
func TestHxOnDoubleColonFormBlocked(t *testing.T) {
	cases := []struct {
		name    string
		attrKey string
	}{
		{"hx-on::after-request", "hx-on::after-request"},
		{"hx-on::before-send", "hx-on::before-send"},
		{"HX-ON::after-request (uppercase)", "HX-ON::after-request"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := renderFragmentStr(t, view.Section{
				Tag:      view.SectionDiv,
				Attrs:    map[string]string{tc.attrKey: "alert(1)"},
				Children: []view.Node{view.Text{Value: "content"}},
			})
			lower := strings.ToLower(got)
			// The hx-on attribute name must not appear in the output.
			if strings.Contains(lower, "hx-on:") {
				t.Errorf("hx-on:: double-colon form Attrs key %q was not blocked; got: %s", tc.attrKey, got)
			}
			// The injected payload must not appear.
			if strings.Contains(got, "alert(") {
				t.Errorf("hx-on:: payload 'alert(' was not blocked for key %q; got: %s", tc.attrKey, got)
			}
		})
	}
}

// =============================================================================
// (c) hx-on-* legacy dash form is blocked in Attrs
// =============================================================================

// TestHxOnDashFormBlocked asserts that the legacy "hx-on-<event>" dash form
// (deprecated in htmx 2.x but still recognised) is dropped from caller Attrs.
func TestHxOnDashFormBlocked(t *testing.T) {
	cases := []struct {
		name    string
		attrKey string
	}{
		{"hx-on-click", "hx-on-click"},
		{"hx-on-htmx-after-request", "hx-on-htmx-after-request"},
		{"HX-ON-click (uppercase)", "HX-ON-click"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := renderFragmentStr(t, view.Section{
				Tag:      view.SectionDiv,
				Attrs:    map[string]string{tc.attrKey: "alert(1)"},
				Children: []view.Node{view.Text{Value: "content"}},
			})
			lower := strings.ToLower(got)
			// The hx-on-* attribute name must not appear in the output.
			if strings.Contains(lower, "hx-on-") {
				t.Errorf("hx-on- legacy dash form Attrs key %q was not blocked; got: %s", tc.attrKey, got)
			}
			// The injected payload must not appear.
			if strings.Contains(got, "alert(") {
				t.Errorf("hx-on- payload 'alert(' was not blocked for key %q; got: %s", tc.attrKey, got)
			}
		})
	}
}

// =============================================================================
// (d) hx-on:* blocked on multiple Attrs-bearing node types
// =============================================================================

// TestHxOnBlockedAcrossAttrsBearingNodes confirms that the hx-on block applies
// uniformly across all IR nodes that expose the Attrs escape hatch — not just
// Section nodes (where the fix is registered via safeAttrName / writeExtraAttrs).
func TestHxOnBlockedAcrossAttrsBearingNodes(t *testing.T) {
	payload := "alert(document.cookie)"

	t.Run("Button.Attrs", func(t *testing.T) {
		got := renderFragmentStr(t, view.Button{
			Label: "click me",
			Kind:  view.ButtonAction,
			Attrs: map[string]string{"hx-on:click": payload},
		})
		if strings.Contains(strings.ToLower(got), "hx-on:") {
			t.Errorf("hx-on: not blocked in Button.Attrs; got: %s", got)
		}
		if strings.Contains(got, "alert(") {
			t.Errorf("hx-on payload not dropped from Button.Attrs; got: %s", got)
		}
	})

	t.Run("Form.Attrs", func(t *testing.T) {
		got := renderFragmentStr(t, view.Form{
			Method: "POST",
			Action: "/submit",
			Attrs:  map[string]string{"hx-on:htmx:after-request": payload},
		})
		if strings.Contains(strings.ToLower(got), "hx-on:") {
			t.Errorf("hx-on: not blocked in Form.Attrs; got: %s", got)
		}
		if strings.Contains(got, "alert(") {
			t.Errorf("hx-on payload not dropped from Form.Attrs; got: %s", got)
		}
	})

	t.Run("Link.Attrs", func(t *testing.T) {
		got := renderFragmentStr(t, view.Link{
			Href:  "/page",
			Label: "link",
			Attrs: map[string]string{"hx-on:click": payload},
		})
		if strings.Contains(strings.ToLower(got), "hx-on:") {
			t.Errorf("hx-on: not blocked in Link.Attrs; got: %s", got)
		}
		if strings.Contains(got, "alert(") {
			t.Errorf("hx-on payload not dropped from Link.Attrs; got: %s", got)
		}
	})
}

// =============================================================================
// (e) Typed HTMXBehavior.On field DOES emit hx-on:* correctly (positive control)
// =============================================================================

// TestHTMXBehaviorOnFieldEmitsHxOn is the POSITIVE CONTROL: the typed
// HTMXBehavior.On field must still emit hx-on:<event>="<HTML-escaped value>"
// correctly. This confirms the block is surgical (Attrs path only) and does not
// prevent the legitimate framework-authored hx-on usage via the typed field.
func TestHTMXBehaviorOnFieldEmitsHxOn(t *testing.T) {
	// The typed On field is wired into HTMXBehavior and emitted by writeHTMXAttrs.
	// We use a Canvas node (simple Behavior carrier) to verify the emit path.
	got := renderFragmentStr(t, view.Canvas{
		ID: "mycanvas",
		Behavior: view.HTMXBehavior{
			Post: "/save",
			On: map[string]string{
				"htmx:after-request": "if(event.detail.xhr.getResponseHeader('HX-Trigger'))this.reset()",
				"click":              "doSomething()",
			},
		},
	})
	// Both On entries must appear as hx-on:<key>="<value>" in the output.
	// Values are HTML-escaped (single quotes → &#39;).
	if !strings.Contains(got, `hx-on:htmx:after-request=`) {
		t.Errorf("typed On[htmx:after-request] was not emitted; got: %s", got)
	}
	if !strings.Contains(got, `hx-on:click=`) {
		t.Errorf("typed On[click] was not emitted; got: %s", got)
	}
	// The JS body must be present (HTML-escaped single quotes).
	if !strings.Contains(got, "getResponseHeader(") {
		t.Errorf("typed On value not present in output; got: %s", got)
	}
}

// TestHTMXBehaviorOnFieldEmitOrder confirms byte-stable sorted output across
// multiple On entries — the renderer sorts keys before emission.
func TestHTMXBehaviorOnFieldEmitOrder(t *testing.T) {
	got := renderFragmentStr(t, view.Canvas{
		ID: "sortcheck",
		Behavior: view.HTMXBehavior{
			Post: "/save",
			On: map[string]string{
				"htmx:after-request":  "afterReq()",
				"htmx:before-request": "beforeReq()",
				"click":               "onClick()",
			},
		},
	})
	// All three attributes must appear.
	for _, key := range []string{"htmx:after-request", "htmx:before-request", "click"} {
		if !strings.Contains(got, "hx-on:"+key) {
			t.Errorf("typed On[%q] not found in output; got: %s", key, got)
		}
	}
	// Verify sorted order: "click" < "htmx:after-request" < "htmx:before-request".
	wantOrder := []string{
		"hx-on:click=",
		"hx-on:htmx:after-request=",
		"hx-on:htmx:before-request=",
	}
	// Confirm sort.Strings("click","htmx:after-request","htmx:before-request")
	// gives us the expected order.
	keys := []string{"htmx:after-request", "htmx:before-request", "click"}
	sort.Strings(keys)
	if keys[0] != "click" || keys[1] != "htmx:after-request" || keys[2] != "htmx:before-request" {
		t.Fatalf("sort order assumption wrong: %v", keys)
	}
	idx := func(s string) int { return strings.Index(got, s) }
	for i := 0; i < len(wantOrder)-1; i++ {
		if idx(wantOrder[i]) >= idx(wantOrder[i+1]) {
			t.Errorf("hx-on attrs not in sorted order; expected %q before %q\n got: %s",
				wantOrder[i], wantOrder[i+1], got)
		}
	}
}

// =============================================================================
// (f) IsZero behaviour with On field
// =============================================================================

// TestHTMXBehaviorIsZeroWithOn confirms that HTMXBehavior.IsZero returns false
// when only On is set (non-empty), and true when On is nil/empty. This guards
// the map-based IsZero implementation (struct comparison no longer works with a
// map field in HTMXBehavior).
func TestHTMXBehaviorIsZeroWithOn(t *testing.T) {
	zero := view.HTMXBehavior{}
	if !zero.IsZero() {
		t.Error("empty HTMXBehavior should be IsZero=true")
	}

	withOn := view.HTMXBehavior{
		On: map[string]string{"click": "doSomething()"},
	}
	if withOn.IsZero() {
		t.Error("HTMXBehavior with On entry should be IsZero=false")
	}

	// Empty map (not nil) also zero.
	emptyMap := view.HTMXBehavior{On: map[string]string{}}
	if !emptyMap.IsZero() {
		t.Error("HTMXBehavior with empty (non-nil) On map should be IsZero=true")
	}
}

// =============================================================================
// (g) Regression: hx-on Attrs block does not affect plain hx-* attrs (positive)
// =============================================================================

// TestHxOnBlockDoesNotAffectOtherHxAttrs confirms that the hx-on block is
// surgical: other htmx attributes like hx-get, hx-post, hx-trigger, hx-target,
// hx-boost are NOT affected by the hx-on block. Only the hx-on family is
// blocked.
func TestHxOnBlockDoesNotAffectOtherHxAttrs(t *testing.T) {
	cases := []struct {
		key   string
		value string
	}{
		{"hx-get", "/safe-path"},
		{"hx-post", "/safe-path"},
		{"hx-trigger", "click"},
		{"hx-target", "#my-div"},
		{"hx-swap", "innerHTML"},
	}
	for _, tc := range cases {
		t.Run(tc.key, func(t *testing.T) {
			got := renderFragmentStr(t, view.Section{
				Tag:      view.SectionDiv,
				Attrs:    map[string]string{tc.key: tc.value},
				Children: []view.Node{view.Text{Value: "x"}},
			})
			if !strings.Contains(got, tc.key+"=") {
				t.Errorf("legitimate hx-* attr %q was incorrectly blocked; got: %s", tc.key, got)
			}
		})
	}
}

// =============================================================================
// (h) data-hx-on:* / data-hx-on-* data- prefix variants are blocked
// =============================================================================

// TestDataHxOnPrefixVariantsBlocked asserts that the "data-" prefix variants
// of hx-on are also dropped from caller Attrs (an extension of the hx-on
// XSS guard).
//
// htmx treats data-hx-on:click / data-hx-on-click as identical to
// hx-on:click / hx-on-click. Without this block the data- form bypasses the
// isHTMXOnAttrName guard that only matched the bare "hx-on" root.
//
// NEGATIVE-CONTROL: these cases FAIL against pre-fix code that checked only
// lower[:5]=="hx-on" without stripping a leading "data-".
func TestDataHxOnPrefixVariantsBlocked(t *testing.T) {
	cases := []struct {
		name    string
		attrKey string
		// poison is the marker string that must NOT appear in the output.
		poison string
	}{
		{"data-hx-on:click (colon form)", "data-hx-on:click", "hx-on:click"},
		{"data-hx-on:htmx:after-request", "data-hx-on:htmx:after-request", "hx-on:htmx"},
		{"data-hx-on::after-request (double-colon)", "data-hx-on::after-request", "hx-on::"},
		{"data-hx-on-click (dash form)", "data-hx-on-click", "hx-on-click"},
		{"data-hx-on-htmx-after-request", "data-hx-on-htmx-after-request", "hx-on-htmx"},
		{"DATA-HX-ON:click (uppercase)", "DATA-HX-ON:click", "hx-on:click"},
		{"Data-Hx-On-click (mixed case)", "Data-Hx-On-click", "hx-on-click"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := renderFragmentStr(t, view.Section{
				Tag:      view.SectionDiv,
				Attrs:    map[string]string{tc.attrKey: "alert(document.cookie)"},
				Children: []view.Node{view.Text{Value: "content"}},
			})
			lower := strings.ToLower(got)
			if strings.Contains(lower, strings.ToLower(tc.poison)) {
				t.Errorf("data-hx-on Attrs key %q was not blocked (found %q); got: %s",
					tc.attrKey, tc.poison, got)
			}
			if strings.Contains(got, "alert(") {
				t.Errorf("data-hx-on payload 'alert(' not blocked for key %q; got: %s",
					tc.attrKey, got)
			}
		})
	}
}
