package htmltmpl_test

// action_hierarchy_test.go — runtime-level regression teeth for the admin-UX
// action-hierarchy fixes. The generator's views.go template
// composes these exact Class overrides; these tests pin that the RENDERED
// HTML actually reflects the intended emphasis — i.e. that
// viewhelpers.TailwindMergeClass genuinely drops the superseded default
// tokens rather than merely losing a CSS cascade fight. Mirrors the
// TestButtonClass* precedent in renderer_option_a_test.go.

import (
	"bytes"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
)

// TestActionHierarchy_ExplicitClassOverridesPrimaryDefault pins the
// "+ New" button's fix: Kind stays view.ButtonAction (the global Kind→class
// default is untouched — every OTHER ButtonAction on the page keeps its
// neutral/secondary look), but an explicit Class carrying the primary
// color/shadow tokens displaces ButtonAction's neutral defaults in the
// MERGED, rendered class attribute — not merely alongside them.
func TestActionHierarchy_ExplicitClassOverridesPrimaryDefault(t *testing.T) {
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Button{
		Label: "+ New Widget",
		Kind:  view.ButtonAction,
		Class: "widget-new-button bg-primary-700 text-white shadow-sm hover:bg-primary-800 dark:bg-primary-700 dark:text-white dark:hover:bg-primary-800",
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	for _, want := range []string{"bg-primary-700", "text-white", "hover:bg-primary-800"} {
		if !strings.Contains(got, want) {
			t.Errorf("the primary override %q must appear in the rendered class attribute; got:\n%s", want, got)
		}
	}
	// The neutral defaults ButtonAction normally carries (bg-zinc-100,
	// text-zinc-900) must be GONE from the output — TailwindMergeClass drops
	// the superseded default token per conflict group, it doesn't just append
	// a competing one.
	for _, gone := range []string{"bg-zinc-100", "text-zinc-900"} {
		if strings.Contains(got, gone) {
			t.Errorf("ButtonAction's neutral default token %q must be displaced by the explicit override, not coexist; got:\n%s", gone, got)
		}
	}
}

// TestActionHierarchy_DeleteClassSuppressesPrimaryDefault pins the Delete
// button's fix: Kind stays view.ButtonSubmit (a real submit), but the
// explicit Class overrides on the neutralized conflict groups (bg-color,
// text-color, shadow, padding, rounded, display, hover:bg-color) drop
// ButtonSubmit's primary Tier-2 defaults from the rendered class attribute
// entirely, so no primary-CTA utility competes with row-action-delete's own
// danger styling.
//
// Cascade-fix correction: the text-color token is
// row-action-delete's OWN declared colors (text-red-700 dark:text-red-400),
// not text-inherit. text-inherit was itself a Tailwind utility class
// (.text-inherit{color:inherit}) that — exactly like the primary default it
// replaced — still lands in the utilities layer and still outranks
// row-action-delete's component-layer color, defeating the danger styling to
// the row's ambient zinc text instead of red. Restating row-action-delete's
// own color as the override means it no longer matters which layer wins:
// both resolve to the same red.
func TestActionHierarchy_DeleteClassSuppressesPrimaryDefault(t *testing.T) {
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Button{
		Label: "Delete",
		Kind:  view.ButtonSubmit,
		Class: "row-action-delete inline-block px-0 py-0 rounded-none shadow-none bg-transparent text-red-700 dark:text-red-400 hover:bg-transparent",
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, "row-action-delete") {
		t.Errorf("the danger atom row-action-delete must still be present; got:\n%s", got)
	}
	if strings.Contains(got, "text-inherit") {
		t.Errorf("the Delete button's rendered class list must NOT contain text-inherit — it is itself a Tailwind utility that defeats row-action-delete's danger color exactly like the primary default it was meant to suppress; got:\n%s", got)
	}
	for _, want := range []string{"text-red-700", "dark:text-red-400"} {
		if !strings.Contains(got, want) {
			t.Errorf("the Delete button must carry row-action-delete's own color %q so the danger red wins regardless of which layer TailwindMergeClass resolves; got:\n%s", want, got)
		}
	}
	// The Nocturne (#4943) outlined submit default: every token in a
	// conflict group the suppression override restates must be displaced.
	// (The override restates no border colour, so a frozen pre-#4145
	// submit-shaped Delete keeps the 1px outline until `hexago gen`'s
	// delete-control migrator rewrites it to the current link shape.)
	for _, gone := range []string{"text-primary-700", "dark:text-primary-400", "hover:bg-primary-500/[.12]", "px-4", "py-2", "rounded-lg", "inline-flex"} {
		if strings.Contains(got, gone) {
			t.Errorf("ButtonSubmit's primary default token %q must be displaced by the explicit suppression override, not coexist; got:\n%s", gone, got)
		}
	}
	// The outline's hover / press state inks deepen only the DEFAULT label.
	// The override recolours the label in both modes, so neither mode's inks
	// may ride along: their variant-scoped groups would survive the merge and
	// paint the red label primary on hover and press.
	for _, gone := range []string{"hover:text-primary-800", "active:text-primary-800", "disabled:hover:text-primary-700", "dark:hover:text-primary-300", "dark:active:text-primary-300", "dark:disabled:hover:text-primary-400"} {
		if strings.Contains(got, gone) {
			t.Errorf("the Delete override recolours the label, so the default state ink %q must be left out; got:\n%s", gone, got)
		}
	}
}
