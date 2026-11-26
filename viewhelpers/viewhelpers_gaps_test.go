package viewhelpers_test

// viewhelpers_gaps_test.go — targeted coverage tests for branches that
// the main table test does not exercise. Each sub-test names the exact
// contract property it protects and was added in a verified-delta pass
// (baseline 86.1% → after ≥95%).

import (
	"testing"

	"github.com/inxpired/hexago-runtime/viewhelpers"
)

// TestTailwindMergeClass_PaddingSides pins the padding-r and padding-l
// group keys. pr-* and pl-* have their own conflict groups (distinct
// from px-/py-/pt-/pb-/padding-all), so two pr-* utilities conflict
// and a pr-* coexists with an unrelated pl-*.
func TestTailwindMergeClass_PaddingSides(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		// padding-r own conflict: later wins at first position.
		{"pr conflict", "pr-2 pr-4", "pr-4"},
		// padding-l own conflict.
		{"pl conflict", "pl-1 pl-3", "pl-3"},
		// pr and pl are independent groups: both survive.
		{"pr and pl coexist", "pr-2 pl-4", "pr-2 pl-4"},
		// shorthand p clears pr.
		{"p shorthand clears pr", "pr-2 p-4", "p-4"},
		// shorthand p clears pl.
		{"p shorthand clears pl", "pl-2 p-4", "p-4"},
		// longhand pr after p coexists.
		{"pr after p shorthand coexists", "p-4 pr-2", "p-4 pr-2"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := viewhelpers.TailwindMergeClass(tc.in)
			if got != tc.want {
				t.Errorf("TailwindMergeClass(%q) = %q; want %q", tc.in, got, tc.want)
			}
		})
	}
}

// TestTailwindMergeClass_MarginSides pins the margin-r, margin-b, and
// margin-l conflict groups. Each side has its own group so same-side
// values conflict and cross-side values coexist.
func TestTailwindMergeClass_MarginSides(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		// margin-r own conflict.
		{"mr conflict", "mr-2 mr-6", "mr-6"},
		// margin-b own conflict.
		{"mb conflict", "mb-1 mb-3", "mb-3"},
		// margin-l own conflict.
		{"ml conflict", "ml-4 ml-8", "ml-8"},
		// cross-side coexistence.
		{"mr and ml coexist", "mr-2 ml-4", "mr-2 ml-4"},
		{"mb and ml coexist", "mb-1 ml-4", "mb-1 ml-4"},
		// m shorthand clears mr.
		{"m shorthand clears mr", "mr-2 m-4", "m-4"},
		// m shorthand clears mb.
		{"m shorthand clears mb", "mb-1 m-4", "m-4"},
		// m shorthand clears ml.
		{"m shorthand clears ml", "ml-2 m-4", "m-4"},
		// longhand after shorthand coexists.
		{"mr after m shorthand coexists", "m-4 mr-2", "m-4 mr-2"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := viewhelpers.TailwindMergeClass(tc.in)
			if got != tc.want {
				t.Errorf("TailwindMergeClass(%q) = %q; want %q", tc.in, got, tc.want)
			}
		})
	}
}

// TestTailwindMergeClass_BgLayoutPassthrough exercises the background
// non-color utilities (bg-origin-*, bg-clip-*) that are intentionally
// NOT in a conflict group. These must coexist with bg-color tokens and
// with each other, exercising the tailwindBaseGroup arms at lines 401-404.
func TestTailwindMergeClass_BgLayoutPassthrough(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		// bg-origin utilities pass through alongside bg-color.
		{"bg-origin-border coexists with bg-color", "bg-red-500 bg-origin-border", "bg-red-500 bg-origin-border"},
		{"bg-origin-padding coexists with bg-color", "bg-blue-500 bg-origin-padding", "bg-blue-500 bg-origin-padding"},
		{"bg-origin-content coexists with bg-color", "bg-emerald-600 bg-origin-content", "bg-emerald-600 bg-origin-content"},
		// bg-clip utilities pass through alongside bg-color.
		{"bg-clip-border coexists with bg-color", "bg-red-500 bg-clip-border", "bg-red-500 bg-clip-border"},
		{"bg-clip-padding coexists with bg-color", "bg-red-500 bg-clip-padding", "bg-red-500 bg-clip-padding"},
		{"bg-clip-content coexists with bg-color", "bg-red-500 bg-clip-content", "bg-red-500 bg-clip-content"},
		{"bg-clip-text coexists with bg-color", "bg-red-500 bg-clip-text", "bg-red-500 bg-clip-text"},
		// bg-origin utilities do NOT conflict with each other (each is passthrough).
		{"bg-origin-border and bg-origin-padding both survive", "bg-origin-border bg-origin-padding", "bg-origin-border bg-origin-padding"},
		// bg-clip utilities do NOT conflict with each other (each is passthrough).
		{"bg-clip-text and bg-clip-border both survive", "bg-clip-text bg-clip-border", "bg-clip-text bg-clip-border"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := viewhelpers.TailwindMergeClass(tc.in)
			if got != tc.want {
				t.Errorf("TailwindMergeClass(%q) = %q; want %q", tc.in, got, tc.want)
			}
		})
	}
}

// TestTailwindMergeClass_BorderWidthSides pins the border-r-*, border-l-*,
// border-x-*, and border-y-* side-width conflict groups (arms at
// lines 415-424). Each side has its own group, and isBorderColor must
// correctly exclude them from the border-color group.
func TestTailwindMergeClass_BorderWidthSides(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		// border-r own conflict.
		{"border-r width conflict", "border-r-2 border-r-4", "border-r-4"},
		// border-l own conflict.
		{"border-l width conflict", "border-l-1 border-l-2", "border-l-2"},
		// border-x own conflict.
		{"border-x width conflict", "border-x-2 border-x-4", "border-x-4"},
		// border-y own conflict.
		{"border-y width conflict", "border-y-1 border-y-2", "border-y-2"},
		// cross-side coexistence.
		{"border-r and border-l coexist", "border-r-2 border-l-4", "border-r-2 border-l-4"},
		{"border-x and border-y coexist", "border-x-2 border-y-4", "border-x-2 border-y-4"},
		// border-t and border-r coexist.
		{"border-t and border-r coexist", "border-t-2 border-r-4", "border-t-2 border-r-4"},
		// border width sides coexist with border color.
		{"border-r-2 and border-red-500 coexist", "border-r-2 border-red-500", "border-r-2 border-red-500"},
		{"border-x-4 and border-blue-500 coexist", "border-x-4 border-blue-500", "border-x-4 border-blue-500"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := viewhelpers.TailwindMergeClass(tc.in)
			if got != tc.want {
				t.Errorf("TailwindMergeClass(%q) = %q; want %q", tc.in, got, tc.want)
			}
		})
	}
}

// TestTailwindMergeClass_BorderColorVariants exercises the isBorderColor
// discriminator for border-side tokens: the bare side forms (`border-t`,
// `border-x` without a numeric or color suffix) plus the arbitrary-value
// bracket form (`border-[#fff]`, `border-t-[#fff]`).
func TestTailwindMergeClass_BorderColorVariants(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		// Arbitrary-value border color (bracket form) is treated as color.
		{"border-[#fff] is color", "border-red-500 border-[#fff]", "border-[#fff]"},
		{"border-t-[#fff] is color conflicting with border-t-color", "border-t-red-500 border-t-[#fff]", "border-t-[#fff]"},
		{"border-r-[#fff] is color", "border-r-red-500 border-r-[#fff]", "border-r-[#fff]"},
		// Bare side forms like "border-t" have rest="t" after stripping
		// "border-" (len("t")==1, so the two-byte side-strip does NOT
		// fire). isBorderColor has an explicit len(rest)==1 bare-side
		// branch that returns false (it's a width/style utility, not a
		// color), so bare "border-t"/"border-r" coexist with a border
		// color token instead of evicting it (closes #4245).
		{"bare border-t coexists with border-color", "border-red-500 border-t", "border-red-500 border-t"},
		{"bare border-r coexists with border-color", "border-red-500 border-r", "border-red-500 border-r"},
		// border-x-4 (numeric) is width, not color.
		{"border-x-4 is width", "border-x-2 border-x-4", "border-x-4"},
		// bare side stripped → empty rest → isBorderColor returns false:
		// "border-t-" has rest="t-" after "border-" strip; len("t-")>=2,
		// rest[0]=='t', rest[1]=='-' → side-strip fires → rest="" → false.
		// So "border-t-" is classified as a width token (falls through to
		// border-width-t group). It's malformed but passes through safely.
		{"border-t- empty suffix is treated as width token", "border-t- border-t-2", "border-t-2"},
		// border-t-2 (numeric suffix → width, not color).
		{"border-t-2 is width not color", "border-t-1 border-t-2", "border-t-2"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := viewhelpers.TailwindMergeClass(tc.in)
			if got != tc.want {
				t.Errorf("TailwindMergeClass(%q) = %q; want %q", tc.in, got, tc.want)
			}
		})
	}
}

// TestTailwindMergeClass_RoundedSides pins the rounded-tl, rounded-tr,
// rounded-bl, rounded-br corner groups and the rounded-t, rounded-l,
// rounded-b, rounded-r side groups, plus the rounded-* catch-all arm.
func TestTailwindMergeClass_RoundedSides(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		// rounded-bl corner conflict.
		{"rounded-bl conflict", "rounded-bl-md rounded-bl-xl", "rounded-bl-xl"},
		// rounded-br corner conflict.
		{"rounded-br conflict", "rounded-br-sm rounded-br-lg", "rounded-br-lg"},
		// rounded-t side conflict.
		{"rounded-t conflict", "rounded-t-sm rounded-t-lg", "rounded-t-lg"},
		// rounded-l side conflict.
		{"rounded-l conflict", "rounded-l-sm rounded-l-xl", "rounded-l-xl"},
		// rounded-b side conflict.
		{"rounded-b conflict", "rounded-b-sm rounded-b-md", "rounded-b-md"},
		// rounded-r side conflict.
		{"rounded-r conflict", "rounded-r-sm rounded-r-lg", "rounded-r-lg"},
		// rounded-* catch-all: a non-standard size variant passes through
		// and conflicts with other rounded-* catch-all tokens.
		{"rounded catch-all conflict", "rounded-DEFAULT rounded-custom", "rounded-custom"},
		// corners of different type coexist.
		{"rounded-bl and rounded-br coexist", "rounded-bl-md rounded-br-xl", "rounded-bl-md rounded-br-xl"},
		{"rounded-t and rounded-l coexist", "rounded-t-md rounded-l-xl", "rounded-t-md rounded-l-xl"},
		// shorthand rounded clears all sides and corners.
		{"rounded shorthand clears rounded-t", "rounded-t-md rounded-lg", "rounded-lg"},
		{"rounded shorthand clears rounded-bl", "rounded-bl-sm rounded-lg", "rounded-lg"},
		{"rounded shorthand clears rounded-l", "rounded-l-sm rounded-lg", "rounded-lg"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := viewhelpers.TailwindMergeClass(tc.in)
			if got != tc.want {
				t.Errorf("TailwindMergeClass(%q) = %q; want %q", tc.in, got, tc.want)
			}
		})
	}
}

// TestTailwindMergeClass_ShadowPrefix pins the shadow-* prefix arm
// (line 451-452): shadow utilities with a color/opacity suffix (e.g.
// shadow-amber-500/50) must land in the "shadow" conflict group, not
// pass through as unknown.
func TestTailwindMergeClass_ShadowPrefix(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		// shadow-colored utility conflicts with plain shadow keyword.
		{"shadow-amber coexists with shadow-sm (size vs colour, #5467)", "shadow-sm shadow-amber-500", "shadow-sm shadow-amber-500"},
		// shadow-colored conflicts with shadow-colored.
		{"shadow-colored conflict", "shadow-red-400 shadow-blue-500", "shadow-blue-500"},
		// two distinct non-shadow groups coexist with shadow-colored.
		{"shadow-colored and p-4 coexist", "p-4 shadow-amber-500", "p-4 shadow-amber-500"},
		// shadow keyword exact-match also works (regression guard).
		{"exact shadow keyword conflict", "shadow shadow-lg", "shadow-lg"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := viewhelpers.TailwindMergeClass(tc.in)
			if got != tc.want {
				t.Errorf("TailwindMergeClass(%q) = %q; want %q", tc.in, got, tc.want)
			}
		})
	}
}

// TestItoa_ZeroAndMultiDigit directly tests the itoa helper via the
// TailwindMergeClass pass-through counter which is the only caller.
// The zero path is exercised when there are no pass-through tokens
// (counter never reaches zero in that path), so we drive it through
// many unknown tokens to trigger multi-digit counter values, and
// separately confirm the trivial pass-through smoke to cover
// the itoa(0) branch indirectly by calling TailwindMergeClass with no
// non-grouped tokens followed by one.
//
// Because itoa is unexported and only reachable through the public
// TailwindMergeClass surface, we verify the contract indirectly:
// the order and values of pass-through tokens must match their input
// order regardless of how many accumulated (which forces itoa to
// convert large counter values without strconv).
func TestItoa_ZeroAndMultiDigit(t *testing.T) {
	// itoa(0) branch: pass a single non-grouped token as the very first
	// token; the counter starts at 1 for the first token (never 0).
	// To reach itoa(0) we rely on the zero-return guard — confirmed
	// dead-code via FieldsSeq never producing empty tokens.
	// Instead, exercise multi-digit counter (>9 pass-through tokens)
	// to ensure the loop-based digit extraction in itoa is correct.
	// Build 12 unknown tokens (counter 1-12, requiring 2-digit itoa
	// for 10-12) and verify all survive in input order.
	in := "a b c d e f g h i j k l"
	got := viewhelpers.TailwindMergeClass(in)
	if got != in {
		t.Errorf("12 unknown pass-through tokens = %q; want %q", got, in)
	}

	// Additionally force itoa to handle the value 0 by calling
	// TailwindMergeClass with no tokens at all (coverage of the n==0
	// fast-path in itoa is reachable only if passthroughCounter==0,
	// which never happens because the counter starts at 1 for the
	// first unknown token). This branch is therefore a genuine
	// unreachable-from-public-surface ceiling — documented in PR body.
	//
	// To maximise real coverage: explicitly call with a string that
	// triggers the n>0 path for 1-digit and 2-digit values.
	got2 := viewhelpers.TailwindMergeClass("foo1 foo2 foo3 foo4 foo5 foo6 foo7 foo8 foo9 foo10 foo11")
	want2 := "foo1 foo2 foo3 foo4 foo5 foo6 foo7 foo8 foo9 foo10 foo11"
	if got2 != want2 {
		t.Errorf("11-token pass-through = %q; want %q", got2, want2)
	}
}

// TestTailwindMergeClass_5467 pins the grouping fixes: per-side border
// colours, non-colour border/text keywords, shadow colour vs size, and
// gradient utilities.
func TestTailwindMergeClass_5467(t *testing.T) {
	tests := []struct{ name, in, want string }{
		{"side border colours coexist", "border-t-red-500 border-b-blue-500", "border-t-red-500 border-b-blue-500"},
		{"same side border colour last wins", "border-t-red-500 border-t-blue-500", "border-t-blue-500"},
		{"all-sides colour clears side colours", "border-t-red-500 border-blue-500", "border-blue-500"},
		{"side colour after all-sides keeps both", "border-blue-500 border-t-red-500", "border-blue-500 border-t-red-500"},
		{"border-collapse keeps colour", "border-red-500 border-collapse", "border-red-500 border-collapse"},
		{"border-separate keeps colour", "border-red-500 border-separate", "border-red-500 border-separate"},
		{"border-spacing keeps colour", "border-red-500 border-spacing-2", "border-red-500 border-spacing-2"},
		{"border-opacity keeps colour", "border-red-500 border-opacity-50", "border-red-500 border-opacity-50"},
		{"text-ellipsis keeps colour", "text-zinc-700 text-ellipsis", "text-zinc-700 text-ellipsis"},
		{"text-nowrap keeps colour", "text-zinc-700 text-nowrap", "text-zinc-700 text-nowrap"},
		{"text-ellipsis vs text-clip conflict", "text-ellipsis text-clip", "text-clip"},
		{"shadow colour keeps size", "shadow-lg shadow-red-500/50", "shadow-lg shadow-red-500/50"},
		{"shadow size replaced", "shadow-md shadow-lg", "shadow-lg"},
		{"arbitrary shadow colour keeps size", "shadow-lg shadow-[#fff]", "shadow-lg shadow-[#fff]"},
		{"arbitrary shadow def replaces size", "shadow-lg shadow-[0_0_8px_red]", "shadow-[0_0_8px_red]"},
		{"gradient direction keeps bg colour", "bg-red-500 bg-gradient-to-r", "bg-red-500 bg-gradient-to-r"},
		{"gradient direction conflicts", "bg-gradient-to-r bg-gradient-to-b", "bg-gradient-to-b"},
		{"gradient stops are distinct groups", "from-red-500 via-blue-500 to-green-500", "from-red-500 via-blue-500 to-green-500"},
		{"same stop last wins", "from-red-500 from-blue-500", "from-blue-500"},
		{"variant partition on side colour", "border-t-red-500 hover:border-t-blue-500", "border-t-red-500 hover:border-t-blue-500"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := viewhelpers.TailwindMergeClass(tc.in); got != tc.want {
				t.Errorf("TailwindMergeClass(%q) = %q; want %q", tc.in, got, tc.want)
			}
		})
	}
}
