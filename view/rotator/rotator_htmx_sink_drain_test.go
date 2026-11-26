package rotator_test

// rotator_htmx_sink_drain_test.go — regression guards for the rotator's share
// of the htmx JS-attribute drain (issues #3226 #3295).
//
// The rotator renders view.Section.Attrs on its slides through the same
// blocklist/sanitiser vocabulary mirrored from htmltmpl. This file pins the two
// drain fixes for that path: hx-vars is name-blocked (its entire value is
// JS-eval'd with no gate) and hx-request "js:" is value-neutralised; and the
// hx-vals/hx-headers sanitiser strips a leading Cf-category BOM/ZWSP before the
// "js:" check so a BOM-prefixed payload cannot survive.
//
// NEGATIVE-CONTROL: these FAIL on pre-fix code and PASS with the fix. Reuses the
// slideSectionHTML helper from rotator_htmx_value_xss_3221_test.go.

import (
	"strings"
	"testing"
)

// =============================================================================
// #3226 — hx-vars name-blocked; hx-request "js:" value-sanitised
// =============================================================================

func TestRotatorHxVarsDropped(t *testing.T) {
	for _, key := range []string{"hx-vars", "HX-VARS", "data-hx-vars"} {
		t.Run(key, func(t *testing.T) {
			got := slideSectionHTML(t, map[string]string{key: "alert(document.cookie)"})
			if strings.Contains(strings.ToLower(got), "hx-vars") {
				t.Errorf("hx-vars survived in rotator Section Attrs (issue #3226); got: %s", got)
			}
			if strings.Contains(got, "alert(") {
				t.Errorf("hx-vars JS payload survived (issue #3226); got: %s", got)
			}
		})
	}
}

func TestRotatorHxRequestJSPrefixNeutralised(t *testing.T) {
	got := slideSectionHTML(t, map[string]string{"hx-request": "js:{timeout: steal()}"})
	if strings.Contains(strings.ToLower(got), "js:") {
		t.Errorf("hx-request js: prefix survived (issue #3226); got: %s", got)
	}
	if !strings.Contains(got, `hx-request="{}"`) {
		t.Errorf("hx-request not neutralised to {} (issue #3226); got: %s", got)
	}
	// Positive control: a plain JSON hx-request config passes through.
	got2 := slideSectionHTML(t, map[string]string{"hx-request": `{"timeout": 100}`})
	if !strings.Contains(got2, "100") {
		t.Errorf("plain JSON hx-request value not preserved (issue #3226); got: %s", got2)
	}
}

// =============================================================================
// #3295 — BOM / zero-width prefixed "js:" in hx-vals neutralised (Cf strip)
// =============================================================================

func TestRotatorHxValsBOMPrefixNeutralised(t *testing.T) {
	cases := []struct {
		name string
		val  string
	}{
		{"BOM + js:", "\ufeffjs:alert(1)"},
		{"ZWSP + js:", "\u200bjs:alert(1)"},
		{"BOM + javascript:", "\ufeffjavascript:alert(1)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := slideSectionHTML(t, map[string]string{"hx-vals": tc.val})
			lower := strings.ToLower(got)
			if strings.Contains(lower, "js:alert") || strings.Contains(lower, "javascript:alert") {
				t.Errorf("BOM/ZWSP-prefixed js: survived (issue #3295); got: %q", got)
			}
			if !strings.Contains(got, "{}") {
				t.Errorf("BOM/ZWSP-prefixed value not neutralised to {} (issue #3295); got: %q", got)
			}
		})
	}
}
