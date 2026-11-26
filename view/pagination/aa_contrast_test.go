package pagination

import (
	"strings"
	"testing"
)

// TestPaginationActive_NoWhiteOnPrimary600 guards the white-on-green WCAG AA fix
// (UX Fix-Wave-B, item 15). Since the Nocturne re-skin (#4943) the active page
// is a primary-800-on-tint treatment (a 55% primary-300 tint, dark primary-900),
// not a white-on-primary fill; neither the flat nor the windowed active class
// may reintroduce a bg-primary-600 fill — it is the 3.77:1 (WCAG 1.4.3 fail)
// white-on-green shade. A future default-class edit that regresses this trips
// here rather than only surfacing in a consumer app's rendered HTML.
func TestPaginationActive_NoWhiteOnPrimary600(t *testing.T) {
	for name, cls := range map[string]string{
		"defaultPaginationFlatActiveClass":     defaultPaginationFlatActiveClass,
		"defaultPaginationWindowedActiveClass": defaultPaginationWindowedActiveClass,
	} {
		if strings.Contains(cls, "bg-primary-600") {
			t.Errorf("%s uses bg-primary-600 (white-on-green 3.77:1, WCAG 1.4.3 fail); use the Nocturne tint (bg-primary-300/[.55] text-primary-800)", name)
		}
	}
}
