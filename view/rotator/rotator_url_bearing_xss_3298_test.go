package rotator_test

// rotator_url_bearing_xss_3298_test.go — regression guards for issue #3298
// (and the broader URL-bearing Attrs gap #2836 / #3095) in the rotator package.
//
// VULNERABILITY: a view.Section rendered by the rotator carries an Attrs
// escape-hatch map. Before this fix, rotator's Section.Attrs loop applied
// value-side sanitisation only to the htmx JS-evaluation sinks (hx-vals /
// hx-headers / hx-trigger) — it did NOT route URL-bearing attribute values
// (href / src / action / hx-get / … / hx-push-url / hx-replace-url) through
// safeURL. A caller supplying Attrs["hx-replace-url"] = "javascript:alert(1)"
// therefore emitted the dangerous scheme verbatim. hx-replace-url is the
// history.replaceState sibling of hx-push-url and has no typed HTMXBehavior
// field, so the Attrs path was the only path — and it was unguarded.
//
// REMEDIATION: rotator's Section.Attrs loop now routes any isURLBearingAttrName
// key through safeURL before emission.
//
// NEGATIVE-CONTROL: these tests FAIL on pre-fix code and PASS with the fix.

import (
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/rotator"
)

// rotatorURLBearingAttrNames is the set of URL-bearing attribute names that
// must be scheme-sanitised when supplied via Section.Attrs (issues #2836 /
// #3095 / #3298). hx-replace-url is the issue-#3298 addition.
var rotatorURLBearingAttrNames = []string{
	"href", "src", "action",
	"hx-get", "hx-post", "hx-put", "hx-delete", "hx-patch",
	"hx-push-url", "hx-replace-url",
}

// rotatorDangerousSchemePayloads — javascript:/data:/vbscript: with case and
// control-char obfuscation variants.
var rotatorDangerousSchemePayloads = []string{
	"javascript:alert(1)",
	"JaVaScRiPt:alert(1)",
	"data:text/html,<script>alert(1)</script>",
	"vbscript:msgbox(1)",
	"\tjavascript:alert(1)",
	"\x00javascript:alert(1)",
	" javascript:alert(1)",
}

// rotatorSectionAttrsHTML renders a single-slide Rotator whose slide content is
// a view.Section carrying the supplied Attrs, and returns the raw HTML.
func rotatorSectionAttrsHTML(t *testing.T, attrs map[string]string) string {
	t.Helper()
	slides := []rotator.SlideOpts{
		{
			Content: view.Section{
				Attrs:    attrs,
				Children: []view.Node{view.Text{Value: "x"}},
			},
		},
	}
	return htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))
}

// TestRotatorSectionURLBearingAttrsNeutralisesDangerousSchemes is the primary
// NEGATIVE-CONTROL for issue #3298: for every URL-bearing attribute name, a
// dangerous scheme injected via Section.Attrs must be neutralised to "#".
func TestRotatorSectionURLBearingAttrsNeutralisesDangerousSchemes(t *testing.T) {
	for _, attrName := range rotatorURLBearingAttrNames {
		for _, payload := range rotatorDangerousSchemePayloads {
			t.Run(attrName+"/"+payload, func(t *testing.T) {
				got := rotatorSectionAttrsHTML(t, map[string]string{attrName: payload})
				lower := strings.ToLower(got)
				for _, scheme := range []string{"javascript:", "vbscript:", "data:"} {
					if strings.Contains(lower, scheme) {
						t.Errorf("rotator: Section.Attrs[%q]=%q: scheme %q survived (issue #3298 URL-bearing bypass);\n got: %s",
							attrName, payload, scheme, got)
					}
				}
			})
		}
	}
}

// TestRotatorSectionHxReplaceURLCaseInsensitive confirms the case-insensitive
// match covers upper/mixed-case hx-replace-url attribute names.
func TestRotatorSectionHxReplaceURLCaseInsensitive(t *testing.T) {
	for _, attrName := range []string{"HX-REPLACE-URL", "Hx-Replace-Url", "hX-rEpLaCe-UrL"} {
		t.Run(attrName, func(t *testing.T) {
			got := rotatorSectionAttrsHTML(t, map[string]string{attrName: "javascript:alert(1)"})
			if strings.Contains(strings.ToLower(got), "javascript:") {
				t.Errorf("rotator: Section.Attrs[%q]=javascript:alert(1): scheme survived for case-variant name;\n got: %s",
					attrName, got)
			}
		})
	}
}

// TestRotatorSectionURLBearingAttrsLegitimatePassthrough is the POSITIVE
// CONTROL: real-world path / relative / https values must pass through unchanged.
func TestRotatorSectionURLBearingAttrsLegitimatePassthrough(t *testing.T) {
	cases := []struct {
		attr string
		val  string
		want string
	}{
		{"hx-replace-url", "/gallery?page=2", `hx-replace-url="/gallery?page=2"`},
		{"hx-push-url", "/gallery", `hx-push-url="/gallery"`},
		{"hx-get", "/htmx/gallery", `hx-get="/htmx/gallery"`},
	}
	for _, tc := range cases {
		t.Run(tc.attr+"/"+tc.val, func(t *testing.T) {
			got := rotatorSectionAttrsHTML(t, map[string]string{tc.attr: tc.val})
			if !strings.Contains(got, tc.want) {
				t.Errorf("rotator: Section.Attrs[%q]=%q: legitimate URL was blocked or mangled\n want substring: %s\n got: %s",
					tc.attr, tc.val, tc.want, got)
			}
		})
	}
}
