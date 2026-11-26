package filterbar

import (
	"strings"
	"testing"
)

// TestFilterBarSubmit_NoWhiteOnPrimary600 guards the white-on-green WCAG AA fix
// (UX Fix-Wave-B, item 15): if a future edit reintroduces a primary fill on
// the FilterBar submit button, it must not regress to bg-primary-600 — white-
// on-emerald-600 is 3.77:1 (WCAG 1.4.3 fail); bg-primary-700 clears at 5.48:1.
// A future default-class edit that regresses the fill trips here rather than
// only surfacing in a consumer app's rendered HTML.
func TestFilterBarSubmit_NoWhiteOnPrimary600(t *testing.T) {
	if strings.Contains(defaultFilterBarSubmitClass, "bg-primary-600") {
		t.Errorf("defaultFilterBarSubmitClass uses bg-primary-600 (white-on-green 3.77:1, WCAG 1.4.3 fail); use bg-primary-700")
	}
}

// TestFilterBarSubmit_IsNotPrimary guards the admin-UX action-hierarchy
// fix: the FilterBar submit is a low-stakes,
// secondary list-page control — it must render with the neutral/secondary
// palette (mirrors htmltmpl.defaultButtonActionClass), never the primary
// palette that competes with the page's actual primary action ("+ New"). A
// future edit that reintroduces bg-primary-* / text-white on this default
// trips here rather than only surfacing in a consumer app's rendered HTML.
func TestFilterBarSubmit_IsNotPrimary(t *testing.T) {
	if strings.Contains(defaultFilterBarSubmitClass, "bg-primary") {
		t.Errorf("defaultFilterBarSubmitClass must not carry a primary bg-* fill (admin-UX action-hierarchy fix); the filter submit is a secondary control, not the page's primary CTA")
	}
	if strings.Contains(defaultFilterBarSubmitClass, "text-white") {
		t.Errorf("defaultFilterBarSubmitClass must not carry text-white (a primary-fill signature); the filter submit uses the neutral/secondary palette")
	}
}
