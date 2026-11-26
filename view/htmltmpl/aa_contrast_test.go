package htmltmpl

import (
	"strings"
	"testing"
)

// TestButtonSubmit_NoWhiteOnPrimary600 guards the white-on-green WCAG AA fix
// (UX Fix-Wave-B, item 15): the default submit button is a white-on-primary
// fill, so its class must not reintroduce bg-primary-600 — white-on-emerald-600
// is 3.77:1 (WCAG 1.4.3 fail). It must use the darkened bg-primary-700 (5.48:1).
// A future default-class edit that regresses the fill trips here rather than
// only surfacing in a consumer app's rendered HTML.
func TestButtonSubmit_NoWhiteOnPrimary600(t *testing.T) {
	if strings.Contains(defaultButtonSubmitClass, "bg-primary-600") {
		t.Errorf("defaultButtonSubmitClass uses bg-primary-600 (white-on-green 3.77:1, WCAG 1.4.3 fail); use bg-primary-700")
	}
}
