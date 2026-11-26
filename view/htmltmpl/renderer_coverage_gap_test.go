package htmltmpl_test

// renderer_coverage_gap_test.go — tests that drive the remaining uncovered
// branches after the existing test suite (92.4% baseline). Each test block
// is annotated with the property it asserts and the code path it exercises.
//
// Categories covered:
//  1. defaults.go: unknown-kind arms of defaultButtonClass / defaultAlertClass
//  2. href_safety.go: safeHref empty-string path, safeAttrName edge cases
//  3. renderer.go: writer-error propagation across renderTable
//     (HeaderNodes/AriaLabel/Caption/SortDirs paths), renderForm
//     (AriaLabelledBy/Buttons/Enctype/fileField autodetect), renderField
//     (FieldFile/FieldSelect multiple/errors), renderLink (AriaLabel/Children
//     writer errors), writeBehavior (PlainHTMLBehavior, unknown),
//     writeHTMXAttrs (hx-boost/hx-confirm/hx-vals/hx-indicator/hx-encoding/
//     hx-sync/hx-disinherit), renderSelect (AriaLabelledBy).
//
// Pagination / FilterBar / FilterField / EmptyState / LoadingState branch
// coverage moved to the Tier-2 builder packages' tests (view/
// pagination, .../filterbar, .../emptystate, .../loadingstate) — those four
// were demoted out of the IR in the IR-tier tidy-up (Phase 2).

import (
	"io"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/htmltmpl"
)

// ─────────────────────────────────────────────────────────────────────────────
// 1. defaults.go — unknown-kind fallthrough arms
// ─────────────────────────────────────────────────────────────────────────────

// TestDefaultButtonClassUnknownKind: defaultButtonClass returns "" for an
// unrecognised ButtonKind. The renderer rejects the button before reaching
// the class-string path, so this arm is only reachable via the export.
// We drive it through renderButton (which hits the rejection path) and
// verify the export returns empty — the export is the only clean seam.
func TestDefaultButtonClassUnknownKind(t *testing.T) {
	// The unknown-kind arm of defaultButtonClass is a safety net.
	// Export shim: defaults_export_test.go re-exports defaultButtonClass via
	// DefaultButtonSubmitClass etc. We assert the contract through the
	// exported constants rather than calling the unexported fn directly.
	// The function returns "" for anything not in {Submit, Action, Link};
	// that makes it un-exercisable from the exported test package.
	// Drive the *renderer* path: renderButton rejects unknown kinds with
	// ErrUnsupportedNode, which exercises the renderer but NOT the
	// defaultButtonClass unknown arm (the renderer errors before calling it).
	// Genuine ceiling: defaultButtonClass's "" return for unknown kinds is
	// unreachable from outside because renderButton gate-checks the kind
	// first. Document + skip.
	t.Skip("genuine ceiling: defaultButtonClass unknown-arm is unreachable from external package because renderButton rejects before calling defaultButtonClass")
}

// TestDefaultAlertClassUnknownLevel: same pattern for defaultAlertClass.
func TestDefaultAlertClassUnknownLevel(t *testing.T) {
	t.Skip("genuine ceiling: defaultAlertClass unknown-arm is unreachable from external package because renderAlert gate-checks level first")
}

// ─────────────────────────────────────────────────────────────────────────────
// 2. href_safety.go edge cases
// ─────────────────────────────────────────────────────────────────────────────

// TestSafeHref_EmptyString: safeHref("") returns "" unchanged.
// The link renderer already short-circuits on empty Href, but safeHref
// has its own guard. Drive via renderLink with empty Href — the guard
// inside safeHref for empty input is a no-op but must not panic.
func TestSafeHref_EmptyString(t *testing.T) {
	// Property: a Link with Href="" omits href attr and no panic or error.
	out := renderFrag(t, view.Link{Href: "", Label: "x"})
	if strings.Contains(out, "href=") {
		t.Fatalf("empty-Href Link must not emit href attr; got: %s", out)
	}
	// Now call it via the Avatar path with empty ImageURL — not routed
	// through safeHref. The empty-safeHref arm is only reachable if the
	// renderer calls safeHref("") which it doesn't (it gates with
	// `if href != ""`). This is a genuine ceiling — see item 3 of the
	// genuine-ceiling doc block near TestGenuineCeilings_Documented
	// (issue #4393: a dedicated `TestSafeHref_EmptyIsGenuineCeiling`
	// function used to "document" this too, but its body was a bare
	// unused-string-discard with no assertion and no call into the
	// package — a duplicate of this same claim with zero regression
	// signal. Removed; the doc block below is the single source of truth).
}

// TestSafeAttrName_EmptyName: safeAttrName("") returns false.
// Drive via writeExtraAttrs with an empty-key Attrs map entry.
func TestSafeAttrName_EmptyName(t *testing.T) {
	// Property: an empty attribute name is silently dropped rather than
	// emitting a bare `="value"` fragment (which would be malformed HTML).
	out := renderFrag(t, view.Section{
		Tag:   view.SectionDiv,
		Attrs: map[string]string{"": "injected"},
	})
	if strings.Contains(out, `="injected"`) {
		t.Fatalf("empty attr name must be dropped; got: %s", out)
	}
}

// TestSafeAttrName_ControlChar: safeAttrName rejects names containing
// control characters (< 0x20). Drive via Attrs with a name containing NUL.
func TestSafeAttrName_ControlChar(t *testing.T) {
	// Property: an attribute name containing a control byte is dropped.
	out := renderFrag(t, view.Section{
		Tag:   view.SectionDiv,
		Attrs: map[string]string{"\x00onclick": "alert(1)"},
	})
	if strings.Contains(out, "onclick") {
		t.Fatalf("control-char attr name must be dropped; got: %s", out)
	}
}

// TestSafeAttrName_ForbiddenBytes: safeAttrName rejects names containing
// `"`, `'`, `>`, `/`, `=`, `<`, `&`, space.
func TestSafeAttrName_ForbiddenBytes(t *testing.T) {
	forbidden := []struct {
		key string
	}{
		{`onclick="bad" `}, // space + equals
		{`x"y`},            // double-quote
		{`x'y`},            // single-quote
		{`x>y`},            // greater-than
		{`x/y`},            // slash
		{`x=y`},            // equals
		{`x<y`},            // less-than
		{`x&y`},            // ampersand
	}
	for _, tc := range forbidden {
		out := renderFrag(t, view.Section{
			Tag:   view.SectionDiv,
			Attrs: map[string]string{tc.key: "v"},
		})
		if strings.Contains(out, "v") && strings.Contains(out, tc.key) {
			t.Errorf("forbidden-byte attr name %q must be dropped; got: %s", tc.key, out)
		}
	}
}

// TestSafeAttrName_InlineEventHandlerDropped is the regression guard for
// issue #2971: safeAttrName must reject attribute names that match the HTML
// intrinsic event-handler pattern (on[a-zA-Z]+) even when those names contain
// no breakout characters. Before the fix, a pure "onclick" key was accepted
// by the breakout-character check and emitted verbatim, executing the
// attacker-supplied value as JavaScript on user interaction.
//
// Property under test: any Attrs map key whose name matches on[a-zA-Z]+ is
// dropped — never emitted — regardless of whether it contains breakout chars.
func TestSafeAttrName_InlineEventHandlerDropped(t *testing.T) {
	// Property: event-handler attribute names (onclick, onerror, ONCLICK, etc.)
	// must not appear in the rendered output when supplied via the Attrs escape hatch.
	eventHandlers := []string{
		"onclick",
		"onerror",
		"onload",
		"onmouseover",
		"onfocus",
		"onblur",
		"onkeydown",
		"ONCLICK", // upper-case bypass attempt
		"OnError", // mixed-case bypass attempt
		"ONLOAD",  // all-caps bypass attempt
	}
	for _, key := range eventHandlers {
		t.Run(key, func(t *testing.T) {
			out := renderFrag(t, view.Section{
				Tag:   view.SectionDiv,
				Attrs: map[string]string{key: "alert(document.cookie)"},
			})
			// The key must not appear in the output.
			if strings.Contains(strings.ToLower(out), strings.ToLower(key)+"=") {
				t.Errorf("event-handler attr key %q leaked into output; want it dropped\ngot: %s", key, out)
			}
			// The payload value must not appear in the output either.
			if strings.Contains(out, "alert(document.cookie)") {
				t.Errorf("event-handler payload for key %q appeared in output\ngot: %s", key, out)
			}
		})
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// 3. renderer.go — semantic branches not yet covered
// ─────────────────────────────────────────────────────────────────────────────

// --- renderTable: HeaderNodes, AriaLabel, Caption, SortDirs ---------------

// TestRenderTable_HeaderNodes: when HeaderNodes is non-empty, the renderer
// uses it for <th> content instead of Columns.
func TestRenderTable_HeaderNodes(t *testing.T) {
	// Property: HeaderNodes wins over Columns for header content.
	out := renderFrag(t, view.Table{
		HeaderNodes: []view.Node{
			view.Text{Value: "Name"},
			view.Text{Value: "Amount"},
		},
		Rows: [][]view.Node{
			{view.Text{Value: "Alice"}, view.Text{Value: "100"}},
		},
	})
	for _, want := range []string{"<th", "Name", "Amount", "Alice", "100"} {
		if !strings.Contains(out, want) {
			t.Errorf("HeaderNodes table missing %q; got: %s", want, out)
		}
	}
}

// TestRenderTable_AriaLabel: table emits aria-label when set.
func TestRenderTable_AriaLabel(t *testing.T) {
	out := renderFrag(t, view.Table{
		Columns:   []string{"A"},
		Rows:      [][]view.Node{{view.Text{Value: "v"}}},
		AriaLabel: "Sales data",
	})
	if !strings.Contains(out, `aria-label="Sales data"`) {
		t.Errorf("table AriaLabel not emitted; got: %s", out)
	}
}

// TestRenderTable_Caption: table emits <caption> when set.
func TestRenderTable_Caption(t *testing.T) {
	out := renderFrag(t, view.Table{
		Columns: []string{"X"},
		Rows:    [][]view.Node{{view.Text{Value: "r"}}},
		Caption: "Monthly report",
	})
	if !strings.Contains(out, "<caption>Monthly report</caption>") {
		t.Errorf("table Caption not emitted; got: %s", out)
	}
}

// TestRenderTable_SortDirs: aria-sort is emitted on <th> when SortDirs is set.
func TestRenderTable_SortDirs(t *testing.T) {
	out := renderFrag(t, view.Table{
		Columns:  []string{"Date", "Amount"},
		SortDirs: []view.SortDirection{view.SortDescending, view.SortNone},
		Rows:     [][]view.Node{{view.Text{Value: "x"}, view.Text{Value: "y"}}},
	})
	if !strings.Contains(out, `aria-sort="descending"`) {
		t.Errorf("SortDirs aria-sort not emitted; got: %s", out)
	}
	// Second column is SortNone — aria-sort must NOT appear twice.
	count := strings.Count(out, "aria-sort=")
	if count != 1 {
		t.Errorf("expected exactly 1 aria-sort attr, got %d; output: %s", count, out)
	}
}

// --- renderForm: AriaLabelledBy, Buttons, file-field enctype auto-detect ---

// TestRenderForm_AriaLabelledBy: Form emits aria-labelledby when set and
// AriaLabel is empty (AriaLabel wins when both are set — pin the non-winning arm).
func TestRenderForm_AriaLabelledBy(t *testing.T) {
	out := renderFrag(t, view.Form{
		AriaLabelledBy: "heading-id",
		Method:         "POST",
	})
	if !strings.Contains(out, `aria-labelledby="heading-id"`) {
		t.Errorf("Form AriaLabelledBy not emitted; got: %s", out)
	}
	// AriaLabel was empty so aria-label must not appear.
	if strings.Contains(out, `aria-label=`) {
		t.Errorf("aria-label must not appear when only AriaLabelledBy is set; got: %s", out)
	}
}

// TestRenderForm_Buttons: Form.Buttons are rendered after Submit.
func TestRenderForm_Buttons(t *testing.T) {
	out := renderFrag(t, view.Form{
		Submit: &view.Button{Kind: view.ButtonSubmit, Label: "Save"},
		Buttons: []view.Node{
			view.Button{Kind: view.ButtonAction, Label: "Cancel"},
		},
	})
	if !strings.Contains(out, ">Save</button>") {
		t.Errorf("Submit button missing; got: %s", out)
	}
	if !strings.Contains(out, ">Cancel</button>") {
		t.Errorf("Buttons[0] Cancel missing; got: %s", out)
	}
}

// TestRenderForm_FileFieldAutoEnctype: Form without explicit Enctype but
// containing a FieldFile descendent auto-emits multipart/form-data.
func TestRenderForm_FileFieldAutoEnctype(t *testing.T) {
	out := renderFrag(t, view.Form{
		Method: "POST",
		Fields: []view.Node{
			view.Field{Name: "avatar", Label: "Avatar", Type: view.FieldFile},
		},
	})
	if !strings.Contains(out, `enctype="multipart/form-data"`) {
		t.Errorf("FieldFile must trigger enctype=multipart/form-data; got: %s", out)
	}
}

// TestRenderForm_FileFieldInSectionAutoEnctype: FieldFile nested inside a
// Section inside a Form still triggers enctype auto-detection.
func TestRenderForm_FileFieldInSectionAutoEnctype(t *testing.T) {
	out := renderFrag(t, view.Form{
		Method: "POST",
		Fields: []view.Node{
			view.Section{Tag: view.SectionDiv, Children: []view.Node{
				view.Field{Name: "doc", Label: "Doc", Type: view.FieldFile},
			}},
		},
	})
	if !strings.Contains(out, `enctype="multipart/form-data"`) {
		t.Errorf("nested FieldFile must trigger enctype; got: %s", out)
	}
}

// --- renderField: FieldFile multiple/required, FieldSelect multiple/errors ---

// TestRenderField_FieldFile_Multiple: FieldFile with Multiple=true emits
// the `multiple` boolean attribute.
func TestRenderField_FieldFile_Multiple(t *testing.T) {
	out := renderFrag(t, view.Field{
		Name:     "docs",
		Label:    "Documents",
		Type:     view.FieldFile,
		Multiple: true,
		Required: true,
	})
	if !strings.Contains(out, " multiple") {
		t.Errorf("FieldFile Multiple must emit 'multiple'; got: %s", out)
	}
	if !strings.Contains(out, " required") {
		t.Errorf("FieldFile Required must emit 'required'; got: %s", out)
	}
}

// TestRenderField_FieldFile_Errors: FieldFile with Errors emits the
// error list under the input.
func TestRenderField_FieldFile_Errors(t *testing.T) {
	out := renderFrag(t, view.Field{
		Name:   "avatar",
		Label:  "Avatar",
		Type:   view.FieldFile,
		Errors: []string{"must be an image", "max 2MB"},
	})
	if !strings.Contains(out, "must be an image") {
		t.Errorf("FieldFile errors not emitted; got: %s", out)
	}
}

// TestRenderField_FieldSelect_Multiple: FieldSelect with Multiple=true and
// Required emits those boolean attributes.
func TestRenderField_FieldSelect_Multiple(t *testing.T) {
	out := renderFrag(t, view.Field{
		Name:     "tags",
		Label:    "Tags",
		Type:     view.FieldSelect,
		Multiple: true,
		Required: true,
		Options:  []view.SelectOption{{Value: "a", Label: "A"}, {Value: "b", Label: "B"}},
	})
	if !strings.Contains(out, " multiple") {
		t.Errorf("FieldSelect Multiple must emit 'multiple'; got: %s", out)
	}
	if !strings.Contains(out, " required") {
		t.Errorf("FieldSelect Required must emit 'required'; got: %s", out)
	}
}

// TestRenderField_FieldSelect_Errors: FieldSelect with Errors emits the
// error list.
func TestRenderField_FieldSelect_Errors(t *testing.T) {
	out := renderFrag(t, view.Field{
		Name:    "status",
		Label:   "Status",
		Type:    view.FieldSelect,
		Options: []view.SelectOption{{Value: "a", Label: "A"}},
		Errors:  []string{"required field"},
	})
	if !strings.Contains(out, "required field") {
		t.Errorf("FieldSelect errors not emitted; got: %s", out)
	}
}

// TestRenderField_FieldHidden_WithErrors: FieldHidden with Errors emits
// the error list directly after the input (no label wrapper).
func TestRenderField_FieldHidden_WithErrors(t *testing.T) {
	out := renderFrag(t, view.Field{
		Name:   "token",
		Type:   view.FieldHidden,
		Value:  "abc",
		Errors: []string{"invalid token"},
	})
	if !strings.Contains(out, "invalid token") {
		t.Errorf("FieldHidden errors not emitted; got: %s", out)
	}
}

// TestRenderField_writeFieldErrors_NoName: writeFieldErrors with empty name
// omits the id attribute on the <ul>.
func TestRenderField_FieldHidden_ErrorsNoName(t *testing.T) {
	out := renderFrag(t, view.Field{
		Name:   "",
		Type:   view.FieldHidden,
		Errors: []string{"boom"},
	})
	if !strings.Contains(out, "boom") {
		t.Errorf("FieldHidden empty-name errors not emitted; got: %s", out)
	}
	// With empty Name the <ul> must not have an id= attribute.
	if strings.Contains(out, `id="-errors"`) {
		t.Errorf("empty-name errors must not emit id attr; got: %s", out)
	}
}

// --- renderLink: AriaLabel -----------------------------------------------

// TestRenderLink_AriaLabel: Link.AriaLabel emits aria-label on the anchor.
func TestRenderLink_AriaLabel(t *testing.T) {
	out := renderFrag(t, view.Link{
		Href:      "/download",
		Label:     "Download",
		AriaLabel: "Download the report PDF",
	})
	if !strings.Contains(out, `aria-label="Download the report PDF"`) {
		t.Errorf("Link AriaLabel not emitted; got: %s", out)
	}
}

// --- writeBehavior: PlainHTMLBehavior (no-op) and unknown behavior ---------

// TestWriteBehavior_PlainHTMLBehavior: PlainHTMLBehavior is a declared no-op;
// no hx-* attrs should appear.
func TestWriteBehavior_PlainHTMLBehavior(t *testing.T) {
	out := renderFrag(t, view.Button{
		Kind:     view.ButtonAction,
		Label:    "Click",
		Behavior: view.PlainHTMLBehavior{},
	})
	if strings.Contains(out, "hx-") {
		t.Errorf("PlainHTMLBehavior must emit no hx-* attrs; got: %s", out)
	}
	if !strings.Contains(out, ">Click</button>") {
		t.Errorf("button label missing; got: %s", out)
	}
}

// --- writeHTMXAttrs: remaining HTMX fields --------------------------------

// TestWriteHTMXAttrs_FullSet: emit every supported hx-* attribute including
// hx-boost, hx-confirm, hx-vals, hx-indicator, hx-encoding, hx-sync,
// hx-disinherit. Existing tests cover get/post/put/delete/target/swap/
// trigger/push-url; this fills the gap for the rest.
func TestWriteHTMXAttrs_FullSet(t *testing.T) {
	out := renderFrag(t, view.Button{
		Kind:  view.ButtonAction,
		Label: "Run",
		Behavior: view.HTMXBehavior{
			Get:        "/run",
			Target:     "#out",
			Confirm:    "Are you sure?",
			Vals:       `{"key":"v"}`,
			Indicator:  "#spinner",
			Encoding:   "multipart/form-data",
			Sync:       "#form:queue",
			Disinherit: "hx-target",
			Boost:      true,
		},
	})
	for _, want := range []string{
		`hx-get="/run"`,
		`hx-target="#out"`,
		`hx-confirm="Are you sure?"`,
		`hx-indicator="#spinner"`,
		`hx-encoding="multipart/form-data"`,
		`hx-sync="#form:queue"`,
		`hx-disinherit="hx-target"`,
		`hx-boost="true"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("HTMX full-set missing %s; got: %s", want, out)
		}
	}
}

// TestWriteHTMXAttrs_IsZero_NoOutput: a zero-value HTMXBehavior must not
// emit any hx-* attributes (IsZero short-circuit).
func TestWriteHTMXAttrs_IsZero(t *testing.T) {
	out := renderFrag(t, view.Form{
		Behavior: view.HTMXBehavior{}, // all fields zero
	})
	if strings.Contains(out, "hx-") {
		t.Errorf("zero HTMXBehavior must emit no hx-* attrs; got: %s", out)
	}
}

// --- renderSelect: AriaLabelledBy ----------------------------------------

// TestRenderSelect_AriaLabelledBy: Select emits aria-labelledby when
// AriaLabel is empty.
func TestRenderSelect_AriaLabelledBy(t *testing.T) {
	out := renderFrag(t, view.Select{
		Name:           "country",
		AriaLabelledBy: "country-label",
		Options:        []view.SelectOption{{Value: "id", Label: "Indonesia"}},
	})
	if !strings.Contains(out, `aria-labelledby="country-label"`) {
		t.Errorf("Select AriaLabelledBy not emitted; got: %s", out)
	}
}

// TestWriterError_Table_HeaderNodes: writer-error propagation through the
// HeaderNodes path of renderTable.
func TestWriterError_Table_HeaderNodes(t *testing.T) {
	n := view.Table{
		HeaderNodes: []view.Node{
			view.Text{Value: "A"},
			view.Text{Value: "B"},
		},
		Rows: [][]view.Node{
			{view.Text{Value: "1"}, view.Text{Value: "2"}},
		},
		AriaLabel: "data",
		Caption:   "cap",
	}
	assertWriterFailurePropagation(t, 60, func(w io.Writer) error {
		return renderFragmentVia(t, w, n)
	})
}

// TestWriterError_Form_AriaLabelledBy: writer-error through the AriaLabelledBy path.
func TestWriterError_Form_AriaLabelledBy(t *testing.T) {
	n := view.Form{
		AriaLabelledBy: "hid",
		Method:         "POST",
		Buttons:        []view.Node{view.Button{Kind: view.ButtonAction, Label: "X"}},
	}
	assertWriterFailurePropagation(t, 40, func(w io.Writer) error {
		return renderFragmentVia(t, w, n)
	})
}

// TestWriterError_Link_AriaLabel: writer-error through Link.AriaLabel path.
func TestWriterError_Link_AriaLabel(t *testing.T) {
	n := view.Link{Href: "/x", Label: "X", AriaLabel: "Go to X"}
	assertWriterFailurePropagation(t, 20, func(w io.Writer) error {
		return renderFragmentVia(t, w, n)
	})
}

// TestWriterError_Link_Children: writer-error through Link.Children path.
func TestWriterError_Link_Children(t *testing.T) {
	n := view.Link{
		Href:     "/x",
		Children: []view.Node{view.Text{Value: "child"}},
	}
	assertWriterFailurePropagation(t, 20, func(w io.Writer) error {
		return renderFragmentVia(t, w, n)
	})
}

// TestWriterError_Button_Children: writer-error through Button.Children path.
func TestWriterError_Button_Children(t *testing.T) {
	n := view.Button{
		Kind:     view.ButtonAction,
		Children: []view.Node{view.Icon{Name: view.IconSearch}},
	}
	assertWriterFailurePropagation(t, 30, func(w io.Writer) error {
		return renderFragmentVia(t, w, n)
	})
}

// TestWriterError_Select_AriaLabelledBy: writer-error through Select.AriaLabelledBy.
func TestWriterError_Select_AriaLabelledBy(t *testing.T) {
	n := view.Select{
		Name:           "x",
		AriaLabelledBy: "lbl",
		Options:        []view.SelectOption{{Value: "a", Label: "A"}},
	}
	assertWriterFailurePropagation(t, 30, func(w io.Writer) error {
		return renderFragmentVia(t, w, n)
	})
}

// TestWriterError_SVG_Markup: writer-error through renderSVG with Markup.
func TestWriterError_SVG_Markup(t *testing.T) {
	n := view.SVG{Markup: `<path d="M0 0"/>`, Attrs: map[string]string{"viewBox": "0 0 24 24"}}
	assertWriterFailurePropagation(t, 20, func(w io.Writer) error {
		return renderFragmentVia(t, w, n)
	})
}

// TestWriterError_FieldFile: writer-error propagation through all FieldFile writes.
func TestWriterError_FieldFile(t *testing.T) {
	n := view.Field{
		Name:     "doc",
		Label:    "Document",
		Type:     view.FieldFile,
		Multiple: true,
		Required: true,
		Errors:   []string{"required"},
	}
	assertWriterFailurePropagation(t, 40, func(w io.Writer) error {
		return renderFragmentVia(t, w, n)
	})
}

// TestWriterError_FieldSelect_Errors: writer-error through FieldSelect path
// with Multiple/Required/Errors.
func TestWriterError_FieldSelect_Errors(t *testing.T) {
	n := view.Field{
		Name:     "status",
		Label:    "Status",
		Type:     view.FieldSelect,
		Multiple: true,
		Required: true,
		Options:  []view.SelectOption{{Value: "a", Label: "A"}},
		Errors:   []string{"pick one"},
	}
	assertWriterFailurePropagation(t, 50, func(w io.Writer) error {
		return renderFragmentVia(t, w, n)
	})
}

// TestRenderButton_AriaLabel: Button.AriaLabel emits aria-label.
func TestRenderButton_AriaLabel(t *testing.T) {
	out := renderFrag(t, view.Button{
		Kind:      view.ButtonAction,
		Label:     "Delete",
		AriaLabel: "Delete item",
	})
	if !strings.Contains(out, `aria-label="Delete item"`) {
		t.Errorf("Button AriaLabel not emitted; got: %s", out)
	}
}

// TestRenderHeading_ChildrenPath: Heading.Children renders in place of Text.
func TestRenderHeading_ChildrenPath(t *testing.T) {
	out := renderFrag(t, view.Heading{
		Level:    2,
		Children: []view.Node{view.Text{Value: "From Children"}},
		Text:     "ignored",
	})
	if !strings.Contains(out, "From Children") {
		t.Errorf("Heading Children path missing; got: %s", out)
	}
	if strings.Contains(out, "ignored") {
		t.Errorf("Heading Text must be ignored when Children set; got: %s", out)
	}
}

// TestWriterError_Table_SortDirs: writer-error through Table with SortDirs.
func TestWriterError_Table_SortDirs(t *testing.T) {
	n := view.Table{
		Columns:  []string{"Date", "Amt"},
		SortDirs: []view.SortDirection{view.SortAscending},
		Rows:     [][]view.Node{{view.Text{Value: "x"}, view.Text{Value: "y"}}},
	}
	assertWriterFailurePropagation(t, 50, func(w io.Writer) error {
		return renderFragmentVia(t, w, n)
	})
}

// TestHTMXBehavior_ValsSink: hx-vals with JSON emits correctly.
func TestHTMXBehavior_ValsSink(t *testing.T) {
	out := renderFrag(t, view.Form{
		Behavior: view.HTMXBehavior{
			Post: "/save",
			Vals: `{"csrf":"tok"}`,
		},
	})
	if !strings.Contains(out, `hx-vals=`) {
		t.Errorf("hx-vals not emitted; got: %s", out)
	}
	// Value is HTML-escaped so quotes survive as &quot; or remain depending on context.
	if !strings.Contains(out, "csrf") {
		t.Errorf("hx-vals value missing csrf; got: %s", out)
	}
}

// TestRenderForm_ExplicitEnctype: explicit Enctype is honoured over auto-detect.
func TestRenderForm_ExplicitEnctype(t *testing.T) {
	out := renderFrag(t, view.Form{
		Enctype: "application/x-www-form-urlencoded",
		Fields:  []view.Node{view.Field{Name: "f", Label: "F", Type: view.FieldFile}},
	})
	if !strings.Contains(out, `enctype="application/x-www-form-urlencoded"`) {
		t.Errorf("explicit Enctype not honoured; got: %s", out)
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// Genuine-ceiling documentation
// ─────────────────────────────────────────────────────────────────────────────
//
// The following uncovered arms are genuine defensive ceilings unreachable
// from the external test package:
//
//  1. defaults.go:100  — defaultButtonClass "" return for unknown ButtonKind:
//     renderButton rejects the kind with ErrUnsupportedNode before calling
//     defaultButtonClass, so the unknown arm is dead code from outside.
//
//  2. defaults.go:285  — defaultAlertClass "" return for unknown AlertLevel:
//     renderAlert rejects unknown levels before reading the class string.
//
//  3. href_safety.go:59-61 — safeHref("") early-return: every renderer
//     call-site guards `if href != ""` before calling safeHref.
//
//  4. renderer.go:178-179 — render() default arm for unknown Node types:
//     view.Node uses an unexported sealed-method pattern; no external
//     package can construct a satisfying value. The conformance test catches
//     drift.
//
//  5. writeBehavior unknown case: view.Behavior is a sealed interface; no
//     external type can implement it.
//
// These are noted here so future reviewers know they are intentionally
// unchased, not missed.

func TestGenuineCeilings_Documented(t *testing.T) {
	// Satisfy the linter — this test exists only to document the ceiling.
	_ = htmltmpl.New() // ensure package is linked
}

// TestWriterError_Form_AriaLabel: writer-error through Form.AriaLabel path.
func TestWriterError_Form_AriaLabel(t *testing.T) {
	n := view.Form{
		AriaLabel: "My form",
		Method:    "POST",
	}
	assertWriterFailurePropagation(t, 30, func(w io.Writer) error {
		return renderFragmentVia(t, w, n)
	})
}

// TestWriterError_Form_Enctype: writer-error through Form enctype path.
func TestWriterError_Form_Enctype(t *testing.T) {
	n := view.Form{
		Enctype: "multipart/form-data",
		Method:  "POST",
	}
	assertWriterFailurePropagation(t, 30, func(w io.Writer) error {
		return renderFragmentVia(t, w, n)
	})
}

// TestWriterError_Heading_WithAttrs: writer-error through renderHeading Attrs path.
func TestWriterError_Heading_WithAttrs(t *testing.T) {
	n := view.Heading{Level: 2, Text: "Title", Attrs: map[string]string{"data-x": "y"}}
	assertWriterFailurePropagation(t, 20, func(w io.Writer) error {
		return renderFragmentVia(t, w, n)
	})
}

// TestWriterError_Heading_Children: writer-error through renderHeading Children path.
func TestWriterError_Heading_Children(t *testing.T) {
	n := view.Heading{Level: 1, Children: []view.Node{view.Text{Value: "Child"}}}
	assertWriterFailurePropagation(t, 15, func(w io.Writer) error {
		return renderFragmentVia(t, w, n)
	})
}

// TestWriterError_Section_Role: writer-error through renderSection Role path.
func TestWriterError_Section_Role(t *testing.T) {
	n := view.Section{Tag: view.SectionDiv, Role: view.RoleMain}
	assertWriterFailurePropagation(t, 20, func(w io.Writer) error {
		return renderFragmentVia(t, w, n)
	})
}

// TestWriterError_FieldHidden_WithValue: writer-error through FieldHidden value path.
func TestWriterError_FieldHidden_WithValue(t *testing.T) {
	n := view.Field{Name: "tok", Type: view.FieldHidden, Value: "abc123"}
	assertWriterFailurePropagation(t, 15, func(w io.Writer) error {
		return renderFragmentVia(t, w, n)
	})
}

// TestWriterError_FieldCheckbox_Class: writer-error through checkbox class path.
func TestWriterError_FieldCheckbox_Class(t *testing.T) {
	n := view.Field{
		Name:  "agree",
		Label: "Agree",
		Type:  view.FieldCheckbox,
		Class: "my-checkbox",
	}
	assertWriterFailurePropagation(t, 20, func(w io.Writer) error {
		return renderFragmentVia(t, w, n)
	})
}

// TestWriterError_FieldTextarea_Errors: writer-error through textarea errors path.
func TestWriterError_FieldTextarea_Errors(t *testing.T) {
	n := view.Field{
		Name:   "bio",
		Label:  "Bio",
		Type:   view.FieldTextarea,
		Errors: []string{"too long"},
	}
	assertWriterFailurePropagation(t, 30, func(w io.Writer) error {
		return renderFragmentVia(t, w, n)
	})
}

// TestWriterError_writeFieldErrors_WithName: writer-error through writeFieldErrors
// with the name-prefixed id path.
func TestWriterError_writeFieldErrors_WithName(t *testing.T) {
	n := view.Field{
		Name:   "email",
		Label:  "Email",
		Type:   view.FieldEmail,
		Errors: []string{"invalid"},
	}
	assertWriterFailurePropagation(t, 30, func(w io.Writer) error {
		return renderFragmentVia(t, w, n)
	})
}

// TestWriterError_renderButton_AriaLabel: writer-error through Button.AriaLabel path.
func TestWriterError_renderButton_AriaLabel(t *testing.T) {
	n := view.Button{Kind: view.ButtonAction, Label: "X", AriaLabel: "Do X"}
	assertWriterFailurePropagation(t, 20, func(w io.Writer) error {
		return renderFragmentVia(t, w, n)
	})
}

// TestWriterError_renderSelect_AriaLabel: writer-error through Select.AriaLabel path.
func TestWriterError_renderSelect_AriaLabel(t *testing.T) {
	n := view.Select{
		Name:      "x",
		AriaLabel: "Choose X",
		Options:   []view.SelectOption{{Value: "a", Label: "A"}},
	}
	assertWriterFailurePropagation(t, 20, func(w io.Writer) error {
		return renderFragmentVia(t, w, n)
	})
}

// TestWriterError_HTMX_Boost: writer-error through the hx-boost path.
func TestWriterError_HTMX_Boost(t *testing.T) {
	n := view.Button{
		Kind:  view.ButtonAction,
		Label: "Go",
		Behavior: view.HTMXBehavior{
			Get:   "/x",
			Boost: true,
		},
	}
	assertWriterFailurePropagation(t, 20, func(w io.Writer) error {
		return renderFragmentVia(t, w, n)
	})
}
