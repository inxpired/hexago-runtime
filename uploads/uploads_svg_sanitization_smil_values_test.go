package uploads_test

// =============================================================================
// SMIL values=/to=/from=/by= scheme check is prefix-only, missing
// semicolon-delimited mid-string javascript: payloads.
//
// sanitizeSVG's non-href SMIL branch neutralized values=/to=/from=/by= via
// isDangerousURIScheme, a strings.HasPrefix check (after a single leading
// url(...) unwrap). SMIL values= is a semicolon-delimited keyframe list per
// spec, so a payload like:
//
//	<animate attributeName="fill" values="0;javascript:alert(1);0" begin="0s"/>
//
// placed the dangerous scheme at a non-zero offset and survived sanitization
// unmodified — the same "not at position zero" obfuscation the style=""
// path's cssHasDangerousScheme substring scan was built to catch.
//
// Fix: route values=/to=/from=/by= through smilValueHasDangerousScheme, a
// substring scan (mirroring cssHasDangerousScheme) instead of the
// prefix-only isDangerousURIScheme.
// =============================================================================

import (
	"net/http"
	"strings"
	"testing"
)

// TestSVGSanitization_SMILValuesMidStringJavascript_Neutralized pins the mid-string values case: a
// semicolon-delimited values= list with javascript: at a non-zero offset (not
// url()-wrapped, not at the start of the string) must be neutralized.
//
// RED-before: isDangerousURIScheme's HasPrefix check against the whole value
// fails ("0;javascript:alert(1);0" does not start with "javascript:"), so the
// attribute survives unmodified.
// GREEN-after: smilValueHasDangerousScheme's substring scan catches the
// mid-string javascript: token and the value is neutralized to "#".
func TestSVGSanitization_SMILValuesMidStringJavascript_Neutralized(t *testing.T) {
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg">` +
		`<rect id="r"/>` +
		`<animate attributeName="fill" values="0;javascript:alert(1);0" begin="0s"/>` +
		`</svg>`)

	stored, status := uploadSVGBody(t, svg)
	if status != http.StatusOK {
		t.Fatalf("SMIL values=0;javascript:alert(1);0: want 200; got %d", status)
	}
	if strings.Contains(stored, "javascript:") {
		t.Errorf("#4266: mid-string SMIL values= javascript: payload survived sanitization; stored=%s", stored)
	}
	// The target <rect> must be preserved — the neutralization is surgical
	// (attribute value replaced with "#", not the element stripped).
	if !strings.Contains(stored, "<rect") {
		t.Errorf("#4266: target <rect> lost while neutralizing values=; stored=%s", stored)
	}
}

// TestSVGSanitization_SMILValuesMidStringUrlJavascript_Neutralized covers the
// sibling obfuscation: javascript: wrapped in a mid-string CSS url(...) inside
// a semicolon-delimited values= list (not the whole-value-is-the-wrapper case
// already covered elsewhere).
func TestSVGSanitization_SMILValuesMidStringUrlJavascript_Neutralized(t *testing.T) {
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg">` +
		`<rect id="r"/>` +
		`<animate attributeName="fill" values="red;url(javascript:alert(1))" begin="0s"/>` +
		`</svg>`)

	stored, status := uploadSVGBody(t, svg)
	if status != http.StatusOK {
		t.Fatalf("SMIL values=red;url(javascript:...): want 200; got %d", status)
	}
	if strings.Contains(stored, "javascript:") {
		t.Errorf("#4266: mid-string SMIL values= url(javascript:) payload survived sanitization; stored=%s", stored)
	}
}

// TestSVGSanitization_SMILToFromByMidStringJavascript_Neutralized covers the
// to=/from=/by= siblings of values= — issue #4266 names all four SMIL
// mutation attributes.
func TestSVGSanitization_SMILToFromByMidStringJavascript_Neutralized(t *testing.T) {
	cases := []struct {
		name string
		attr string
	}{
		{"to", `<animate attributeName="fill" from="red" to="0;javascript:alert(1)" begin="0s"/>`},
		{"from", `<animate attributeName="fill" from="0;javascript:alert(1)" to="blue" begin="0s"/>`},
		{"by", `<animate attributeName="fill" by="0;javascript:alert(1)" begin="0s"/>`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><rect id="r"/>` + tc.attr + `</svg>`)
			stored, status := uploadSVGBody(t, svg)
			if status != http.StatusOK {
				t.Fatalf("SMIL %s= mid-string javascript:: want 200; got %d", tc.name, status)
			}
			if strings.Contains(stored, "javascript:") {
				t.Errorf("#4266: mid-string SMIL %s= javascript: payload survived sanitization; stored=%s", tc.name, stored)
			}
		})
	}
}

// TestSVGSanitization_SMILValuesBenign_Preserved is the green-path guard: a
// safe, multi-keyframe values= list with no dangerous scheme must NOT be
// neutralized, so the fix does not neuter legitimate animations.
func TestSVGSanitization_SMILValuesBenign_Preserved(t *testing.T) {
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg">` +
		`<rect id="r"/>` +
		`<animate attributeName="fill" values="red;blue;green" begin="0s"/>` +
		`</svg>`)

	stored, status := uploadSVGBody(t, svg)
	if status != http.StatusOK {
		t.Fatalf("benign values=: want 200; got %d", status)
	}
	if !strings.Contains(stored, "red;blue;green") {
		t.Errorf("#4266: benign multi-keyframe values= was neutralized; stored=%s", stored)
	}
}
