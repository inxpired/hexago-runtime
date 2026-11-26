package viewhelpers_test

import (
	"testing"

	"github.com/inxpired/hexago-runtime/viewhelpers"
)

// TestTailwindMergeClass_GroupCoverage pins the per-group last-wins
// merge contract across the tailwindBaseGroup arms the existing table
// doesn't reach (display, position, flex-direction, align-items,
// justify-content, rounded, border-width/style, shadow, font-weight,
// text-size) plus the isBorderColor path. Each pair is two classes in
// the same group; the later one must survive and the earlier drop.
func TestTailwindMergeClass_GroupCoverage(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"flex block", "block"},                               // display
		{"absolute relative", "relative"},                     // position
		{"flex-row flex-col", "flex-col"},                     // flex-direction
		{"flex-wrap flex-nowrap", "flex-nowrap"},              // flex-wrap
		{"items-start items-center", "items-center"},          // align-items
		{"justify-start justify-between", "justify-between"},  // justify-content
		{"rounded-sm rounded-lg", "rounded-lg"},               // rounded
		{"border-2 border-4", "border-4"},                     // border-width
		{"border-solid border-dashed", "border-dashed"},       // border-style
		{"shadow-sm shadow-lg", "shadow-lg"},                  // shadow
		{"font-light font-bold", "font-bold"},                 // font-weight
		{"text-sm text-lg", "text-lg"},                        // text-size
		{"border-red-500 border-blue-500", "border-blue-500"}, // border-color (isBorderColor)
	}
	for _, c := range cases {
		if got := viewhelpers.TailwindMergeClass(c.in); got != c.want {
			t.Errorf("TailwindMergeClass(%q) = %q; want %q", c.in, got, c.want)
		}
	}
	// Distinct groups must coexist (no false-positive conflict).
	if got := viewhelpers.TailwindMergeClass("flex items-center justify-between rounded-lg shadow-md"); got != "flex items-center justify-between rounded-lg shadow-md" {
		t.Errorf("distinct groups must coexist; got %q", got)
	}
}
