package htmltmpl_test

// Regression teeth for #4086 — the row-action baseline stagger #4082 only
// partially fixed. deleteControlForm's <form> (Class:
// "<entity>-delete-form space-y-0") inherits view/htmltmpl's
// defaultFormClass ("space-y-4"); without a same-conflict-group override,
// Tailwind's `.space-y-4 > :not([hidden]) ~ :not([hidden])` selector counts
// the hidden csrf_token input as a sibling (it lacks the `hidden` ATTRIBUTE
// even though type="hidden" makes it display:none), giving the Delete
// <button> a phantom margin-top:1rem. This pins that a caller's `space-y-0`
// Class token actually displaces the rendered space-y-4 default — the
// mechanism the template fix (inbound_htmx_views.go.tmpl's deleteControlForm)
// depends on.

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/htmltmpl"
)

func renderFrag4086(t *testing.T, n view.Node) string {
	t.Helper()
	var buf bytes.Buffer
	if err := htmltmpl.New().RenderFragment(context.Background(), &buf, n); err != nil {
		t.Fatalf("RenderFragment: %v", err)
	}
	return buf.String()
}

// TestForm_SpaceY0_DisplacesDefaultSpaceY4 pins the end-to-end mechanism the
// #4086 fix depends on: a view.Form whose Class carries "space-y-0" (the
// same shape deleteControlForm now emits) must render WITHOUT the default
// "space-y-4" token — TailwindMergeClass treats space-y-0/space-y-4 as the
// same conflict group ("space-y"), so the caller's override wins.
func TestForm_SpaceY0_DisplacesDefaultSpaceY4(t *testing.T) {
	got := renderFrag4086(t, view.Form{
		Method: "POST",
		Action: "/widgets/1/delete",
		Class:  "widget-delete-form space-y-0",
		Fields: []view.Node{
			view.Field{Name: "csrf_token", Type: view.FieldHidden, Value: "tok"},
		},
	})
	if !strings.Contains(got, `class="form space-y-0 widget-delete-form"`) {
		t.Errorf("expected the merged form class to carry space-y-0 in place of the default, got: %s", got)
	}
	if strings.Contains(got, "space-y-4") {
		t.Errorf("#4086 regressed: rendered form class still carries the phantom-margin-inducing space-y-4\ngot: %s", got)
	}
}

// TestForm_NoClassOverride_StillDefaultsToSpaceY4 is the negative control:
// a Form with NO caller Class override still gets the plain default
// space-y-4 (proving the displacement above is caused by the override, not
// by some unrelated change to the default itself).
func TestForm_NoClassOverride_StillDefaultsToSpaceY4(t *testing.T) {
	got := renderFrag4086(t, view.Form{
		Method: "POST",
		Action: "/widgets/1/delete",
		Fields: []view.Node{
			view.Field{Name: "csrf_token", Type: view.FieldHidden, Value: "tok"},
		},
	})
	if !strings.Contains(got, `class="form space-y-4"`) {
		t.Errorf("expected the plain default form class (no override), got: %s", got)
	}
}
