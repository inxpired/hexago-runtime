package filterbar_test

// filterbar_url_bearing_xss_3298_test.go — regression guards for issue #3298
// (and the broader URL-bearing Attrs gap #2836 / #3095) in the filterbar package.
//
// VULNERABILITY: FilterBarOpts.Attrs is the arbitrary-attribute escape hatch on
// the <form> element. Before this fix, filterbar.writeExtraAttrs applied
// value-side sanitisation only to the htmx JS-evaluation sinks (hx-vals /
// hx-headers / hx-trigger) — it did NOT route URL-bearing attribute values
// (href / src / action / hx-get / … / hx-push-url / hx-replace-url) through
// safeHref. A caller supplying Attrs["hx-replace-url"] = "javascript:alert(1)"
// therefore emitted the dangerous scheme verbatim (markup-safe but
// scheme-unsanitised). hx-replace-url is the history.replaceState sibling of
// hx-push-url and had no typed HTMXBehavior field, so the Attrs path was the
// only path — and it was unguarded.
//
// REMEDIATION: filterbar.writeExtraAttrs now routes any isURLBearingAttrName
// key through safeHref before emission.
//
// NEGATIVE-CONTROL: these tests FAIL on pre-fix code (no URL-bearing value
// check) and PASS with the fix. Must never be deleted or weakened.

import (
	"strings"
	"testing"
)

// urlBearingAttrNames is the set of URL-bearing attribute names that must be
// scheme-sanitised when supplied via FilterBarOpts.Attrs (issues #2836 /
// #3095 / #3298). hx-replace-url is the issue-#3298 addition.
var urlBearingAttrNames = []string{
	"href", "src", "action",
	"hx-get", "hx-post", "hx-put", "hx-delete", "hx-patch",
	"hx-push-url", "hx-replace-url",
}

// dangerousSchemePayloads mirrors the htmltmpl renderer's scheme test set —
// javascript:/data:/vbscript: with case and control-char obfuscation variants.
var dangerousSchemePayloads = []string{
	"javascript:alert(1)",
	"JaVaScRiPt:alert(1)",
	"data:text/html,<script>alert(1)</script>",
	"vbscript:msgbox(1)",
	"\tjavascript:alert(1)",
	"\x00javascript:alert(1)",
	" javascript:alert(1)",
}

// TestFilterBarURLBearingAttrsNeutralisesDangerousSchemes is the primary
// NEGATIVE-CONTROL for issue #3298: for every URL-bearing attribute name, a
// dangerous scheme injected via FilterBarOpts.Attrs must be neutralised to "#"
// — not rendered verbatim.
func TestFilterBarURLBearingAttrsNeutralisesDangerousSchemes(t *testing.T) {
	for _, attrName := range urlBearingAttrNames {
		for _, payload := range dangerousSchemePayloads {
			t.Run(attrName+"/"+payload, func(t *testing.T) {
				got := filterBarHTML(t, map[string]string{attrName: payload})
				lower := strings.ToLower(got)
				for _, scheme := range []string{"javascript:", "vbscript:", "data:"} {
					if strings.Contains(lower, scheme) {
						t.Errorf("filterbar: Attrs[%q]=%q: scheme %q survived in output (issue #3298 URL-bearing bypass);\n got: %s",
							attrName, payload, scheme, got)
					}
				}
			})
		}
	}
}

// TestFilterBarHxReplaceURLCaseInsensitive confirms the case-insensitive match
// covers upper/mixed-case hx-replace-url attribute names.
func TestFilterBarHxReplaceURLCaseInsensitive(t *testing.T) {
	for _, attrName := range []string{"HX-REPLACE-URL", "Hx-Replace-Url", "hX-rEpLaCe-UrL"} {
		t.Run(attrName, func(t *testing.T) {
			got := filterBarHTML(t, map[string]string{attrName: "javascript:alert(1)"})
			if strings.Contains(strings.ToLower(got), "javascript:") {
				t.Errorf("filterbar: Attrs[%q]=javascript:alert(1): scheme survived for case-variant name;\n got: %s",
					attrName, got)
			}
		})
	}
}

// TestFilterBarURLBearingAttrsLegitimatePassthrough is the POSITIVE CONTROL:
// real-world path / relative / https values in URL-bearing Attrs entries must
// pass through unchanged (no over-blocking).
func TestFilterBarURLBearingAttrsLegitimatePassthrough(t *testing.T) {
	cases := []struct {
		attr string
		val  string
		want string
	}{
		{"hx-replace-url", "/projects?status=active", `hx-replace-url="/projects?status=active"`},
		{"hx-push-url", "/projects", `hx-push-url="/projects"`},
		{"hx-get", "/htmx/projects", `hx-get="/htmx/projects"`},
		{"hx-get", "https://api.example.com/rows", `hx-get="https://api.example.com/rows"`},
	}
	for _, tc := range cases {
		t.Run(tc.attr+"/"+tc.val, func(t *testing.T) {
			got := filterBarHTML(t, map[string]string{tc.attr: tc.val})
			if !strings.Contains(got, tc.want) {
				t.Errorf("filterbar: Attrs[%q]=%q: legitimate URL was blocked or mangled\n want substring: %s\n got: %s",
					tc.attr, tc.val, tc.want, got)
			}
		})
	}
}
