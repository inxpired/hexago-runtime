package htmltmpl_test

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/htmltmpl"
)

// renderer_checkbox_blockclear_uxb_test.go — UX-B: the FieldCheckbox wrapper
// must be a BLOCK-level box so a trailing checkbox row and the form's Submit
// button do not collide on one line (and the form's space-y-4 margin-top is
// honored — margin-top is ignored on inline boxes). The wrapper uses `flex`
// (block-level flex) with items-center gap-2 to keep the checkbox and its
// label on one row while the wrapper itself occupies its own line.
//
// Design property, not current-shape: the wrapper must NOT be `inline-flex`
// (the pre-fix shape that caused the checkbox+submit collision). This is the
// negative guard that pins the block-clear regardless of the exact class list.
func TestFieldCheckbox_WrapperIsBlockLevel_NotInlineFlex(t *testing.T) {
	var buf bytes.Buffer
	if err := htmltmpl.New().RenderFragment(context.Background(), &buf, view.Field{
		Name:  "active",
		Label: "Active",
		Type:  view.FieldCheckbox,
		Value: "true",
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()

	// The wrapping <label> must exist and carry a block-level `flex`.
	if !strings.Contains(got, `<label class="field flex items-center`) {
		t.Errorf("checkbox wrapper must be a block-level `field flex` box so it clears/blocks; got:\n%s", got)
	}
	// It must NOT regress to `inline-flex` (the collision shape) — a trailing
	// checkbox row + Submit button would render on one line, and space-y-4
	// margin-top would be silently dropped on the inline box.
	if strings.Contains(got, "inline-flex") {
		t.Errorf("checkbox wrapper must not use `inline-flex` (block-clear regression: checkbox+submit collide on one line); got:\n%s", got)
	}
}
