package htmltmpl

import (
	"testing"

	"github.com/inxpired/hexago-runtime/view"
)

// TestMergeSemantic_Ordering pins that the semantic class always leads and
// covers the empty-semantic / empty-merged edge arms.
func TestMergeSemantic_Ordering(t *testing.T) {
	cases := []struct {
		name                  string
		semantic, def, caller string
		want                  string
	}{
		{"semantic leads default", "field-input", "block w-full", "", "field-input block w-full"},
		{"semantic leads default+caller", "form", "space-y-4", "my-x", "form space-y-4 my-x"},
		// #4086: a caller Class carrying space-y-0 (deleteControlForm's shape)
		// is the SAME TailwindMergeClass conflict group ("space-y") as the
		// space-y-4 default, so it displaces rather than appends — the
		// mechanism deleteControlForm's fix depends on.
		{"space-y-0 caller displaces space-y-4 default", "form", "space-y-4", "widget-delete-form space-y-0", "form space-y-0 widget-delete-form"},
		{"empty semantic falls back to merged", "", "space-y-4", "", "space-y-4"},
		{"empty semantic with caller", "", "p-2", "p-4", "p-4"},
		{"semantic only (empty default+caller)", "entity-list", "", "", "entity-list"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := mergeSemantic(tc.semantic, tc.def, tc.caller); got != tc.want {
				t.Errorf("mergeSemantic(%q,%q,%q) = %q; want %q",
					tc.semantic, tc.def, tc.caller, got, tc.want)
			}
		})
	}
}

// TestSemanticButtonClasses pins the per-kind button semantic hooks,
// including the unknown-kind empty-string arm.
func TestSemanticButtonClasses(t *testing.T) {
	cases := []struct {
		kind view.ButtonKind
		want string
	}{
		{view.ButtonSubmit, "btn btn-primary"},
		{view.ButtonAction, "btn btn-secondary"},
		{view.ButtonLink, "btn btn-secondary"},
		{view.ButtonKind("bogus"), ""},
	}
	for _, tc := range cases {
		if got := semanticButtonClasses(tc.kind); got != tc.want {
			t.Errorf("semanticButtonClasses(%q) = %q; want %q", tc.kind, got, tc.want)
		}
	}
}
