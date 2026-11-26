package richtext_test

import (
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/richtext"
	"github.com/inxpired/hexago-runtime/view"
)

// ─────────────────────── #2692 — typeless disabled <input> stripping ─────────

// TestRender_TypelessDisabledInputStripped is the primary regression guard for
// issue #2692: a <input disabled> without type= survives bluemonday (which
// strips non-checkbox type but keeps disabled) and stripNonDisabledInputs (which
// only checked for " disabled"). HTML5 defaults a typeless input to type=text —
// a visible disabled text box injected into prose.
//
// Design property: an <input> without type="checkbox" must be stripped even
// when it carries the disabled attribute. Only the exact goldmark GFM shape
// (<input type="checkbox" disabled ...>) is allowed through.
func TestRender_TypelessDisabledInputStripped(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "typeless disabled input",
			// HTML5 defaults: <input disabled> → type=text → visible disabled text box.
			src: `<input disabled>`,
		},
		{
			name: "typeless disabled input with empty value",
			src:  `<input disabled="">`,
		},
		{
			name: "type=text disabled input",
			// Explicitly type=text with disabled — must be stripped (not a checkbox).
			src: `<input type="text" disabled>`,
		},
		{
			name: "type=text disabled input (quoted empty)",
			src:  `<input type="text" disabled="">`,
		},
		{
			name: "type=number disabled input",
			src:  `<input type="number" disabled value="42">`,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := richtext.Render(c.src)
			raw, ok := got.(view.RawHTML)
			if !ok {
				t.Fatalf("expected view.RawHTML, got %T", got)
			}
			// The entire <input> element must be stripped.
			if strings.Contains(raw.HTML, "<input") {
				t.Errorf("#2692: typeless/non-checkbox disabled <input> survived sanitizer "+
					"(would render as visible text box); src=%q got:\n%s", c.src, raw.HTML)
			}
		})
	}
}

// TestRender_TypelessDisabledInputInProse guards that surrounding prose content
// is not stripped when a typeless disabled input is removed (issue #2692).
// The fix must only strip the <input> element itself, not adjacent text.
func TestRender_TypelessDisabledInputInProse(t *testing.T) {
	// Typeless disabled input embedded in prose — the input must be stripped but
	// the surrounding text must survive.
	src := `<p>before text</p><input disabled><p>after text</p>`
	got := richtext.Render(src)
	raw, ok := got.(view.RawHTML)
	if !ok {
		t.Fatalf("expected view.RawHTML, got %T", got)
	}
	if strings.Contains(raw.HTML, "<input") {
		t.Errorf("#2692: <input disabled> survived; got:\n%s", raw.HTML)
	}
	if !strings.Contains(raw.HTML, "before text") {
		t.Errorf("#2692: prose before input was stripped; got:\n%s", raw.HTML)
	}
	if !strings.Contains(raw.HTML, "after text") {
		t.Errorf("#2692: prose after input was stripped; got:\n%s", raw.HTML)
	}
}

// TestRender_TaskListCheckbox_TypeCheckboxDisabledSurvives is a positive-case
// guard for issue #2692: the fix must NOT strip GFM task-list checkboxes that
// are both type="checkbox" AND disabled. The goldmark GFM shape must still pass.
func TestRender_TaskListCheckbox_TypeCheckboxDisabledSurvives(t *testing.T) {
	// GFM task list — goldmark emits <input type="checkbox" disabled> and
	// <input type="checkbox" disabled checked>.
	src := "- [ ] unchecked item\n- [x] checked item\n"
	got := richtext.Render(src)
	raw, ok := got.(view.RawHTML)
	if !ok {
		t.Fatalf("expected view.RawHTML, got %T", got)
	}
	// Both checkboxes must survive after the #2692 fix.
	if !strings.Contains(raw.HTML, `type="checkbox"`) {
		t.Errorf("#2692 regression: type=\"checkbox\" was stripped (GFM task-list broken); got:\n%s", raw.HTML)
	}
	if !strings.Contains(raw.HTML, "disabled") {
		t.Errorf("#2692 regression: disabled attribute was stripped (GFM task-list broken); got:\n%s", raw.HTML)
	}
	// Checked item must carry checked= attribute.
	if !strings.Contains(raw.HTML, "checked") {
		t.Errorf("#2692 regression: checked attribute missing from done task-list item; got:\n%s", raw.HTML)
	}
}

// TestRender_TypeTextInputWithoutDisabledStripped guards that a non-disabled
// type=text input — the interactive form element case — is also stripped
// (this was already covered by the existing #2243 test for non-disabled
// checkboxes, but this variant exercises the type=text path explicitly).
func TestRender_TypeTextInputWithoutDisabledStripped(t *testing.T) {
	src := `<input type="text" placeholder="enter text here">`
	got := richtext.Render(src)
	raw, ok := got.(view.RawHTML)
	if !ok {
		t.Fatalf("expected view.RawHTML, got %T", got)
	}
	if strings.Contains(raw.HTML, "<input") {
		t.Errorf("#2692: non-disabled type=text <input> survived sanitizer; got:\n%s", raw.HTML)
	}
}
