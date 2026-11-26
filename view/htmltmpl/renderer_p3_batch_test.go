package htmltmpl_test

// Regression tests for the P3 batch: #2742 #2743 #2745 #2799 #2800 #2883 #2962 #2963.
// Each test:
//  1. names the exact property that was broken before the fix
//  2. asserts it after the fix

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/htmltmpl"
)

func renderFragP3(t *testing.T, n view.Node) string {
	t.Helper()
	var buf bytes.Buffer
	if err := htmltmpl.New().RenderFragment(context.Background(), &buf, n); err != nil {
		t.Fatalf("RenderFragment: %v", err)
	}
	return buf.String()
}

func renderPageP3(t *testing.T, p view.Page) string {
	t.Helper()
	var buf bytes.Buffer
	if err := htmltmpl.New().RenderPage(context.Background(), &buf, p); err != nil {
		t.Fatalf("RenderPage: %v", err)
	}
	return buf.String()
}

// =============================================================================
// #2742 — FieldRadio <legend> and FieldCheckbox label omit the required marker
// =============================================================================

func TestFieldRadioRequiredLegend(t *testing.T) {
	// Property: when Required=true, FieldRadio's <legend> must carry the same
	// aria-hidden asterisk + sr-only "(required)" that writeFieldLabelSpan
	// appends for every other field type (WCAG 3.3.2 advisory). Before the
	// fix, the <legend> was emitted via raw fmt.Fprintf with no suffix.
	got := renderFragP3(t, view.Field{
		Name:     "plan",
		Label:    "Plan",
		Type:     view.FieldRadio,
		Required: true,
		Options: []view.SelectOption{
			{Value: "free", Label: "Free"},
			{Value: "pro", Label: "Pro"},
		},
	})
	if !strings.Contains(got, `<legend`) {
		t.Fatalf("no <legend> emitted\n got: %s", got)
	}
	if !strings.Contains(got, `aria-hidden="true" class="ml-0.5 text-red-500">*</span>`) {
		t.Errorf("#2742 FieldRadio Required: missing asterisk in <legend>\n got: %s", got)
	}
	if !strings.Contains(got, `<span class="sr-only"> (required)</span>`) {
		t.Errorf("#2742 FieldRadio Required: missing sr-only text in <legend>\n got: %s", got)
	}
}

func TestFieldRadioNotRequiredLegendNoMarker(t *testing.T) {
	// Property: when Required=false the required marker must not appear
	// in the <legend>.
	got := renderFragP3(t, view.Field{
		Name:  "plan",
		Label: "Plan",
		Type:  view.FieldRadio,
		Options: []view.SelectOption{
			{Value: "free", Label: "Free"},
		},
	})
	if strings.Contains(got, `ml-0.5 text-red-500`) {
		t.Errorf("#2742 FieldRadio not-required: unexpected asterisk\n got: %s", got)
	}
}

func TestFieldCheckboxRequiredLabelMarker(t *testing.T) {
	// Property: when Required=true, FieldCheckbox's label span must carry
	// the required marker. Before the fix, writeFieldCheckboxLabelSpan
	// omitted it in all three LabelClass/LabelHidden/default branches.
	got := renderFragP3(t, view.Field{
		Name:     "agree",
		Label:    "I agree",
		Type:     view.FieldCheckbox,
		Required: true,
	})
	if !strings.Contains(got, `aria-hidden="true" class="ml-0.5 text-red-500">*</span>`) {
		t.Errorf("#2742 FieldCheckbox Required: missing asterisk in label\n got: %s", got)
	}
	if !strings.Contains(got, `<span class="sr-only"> (required)</span>`) {
		t.Errorf("#2742 FieldCheckbox Required: missing sr-only text in label\n got: %s", got)
	}
}

func TestFieldCheckboxNotRequiredNoMarker(t *testing.T) {
	// Property: when Required=false, the required marker must not appear
	// in the checkbox label.
	got := renderFragP3(t, view.Field{
		Name:  "agree",
		Label: "I agree",
		Type:  view.FieldCheckbox,
	})
	if strings.Contains(got, `ml-0.5 text-red-500`) {
		t.Errorf("#2742 FieldCheckbox not-required: unexpected asterisk\n got: %s", got)
	}
}

// =============================================================================
// #2743 — renderPageMeta double-emits <meta name="viewport"> when caller
//          also supplied one via Page.Head
// =============================================================================

func TestPageMetaAndHeadViewportNoDuplicate(t *testing.T) {
	// Property: when p.Meta != nil AND Page.Head already contains a
	// <meta name="viewport">, only one viewport meta must appear in the
	// output. Before the fix, both renderPageMeta (which unconditionally
	// emits viewport) and the hand-declared head entry fired.
	got := renderPageP3(t, view.Page{
		Title: "Dupe",
		Meta:  &view.PageMeta{Description: "hello"},
		Head: []view.Node{
			view.Meta{Name: "viewport", Content: "width=device-width, initial-scale=1, viewport-fit=cover"},
		},
	})
	if n := strings.Count(got, `name="viewport"`); n != 1 {
		t.Errorf("#2743 double viewport: expected exactly 1 viewport meta, got %d\n got: %s", n, got)
	}
	// The custom viewport must be present (from Head).
	if !strings.Contains(got, "viewport-fit=cover") {
		t.Errorf("#2743: custom viewport from Page.Head missing\n got: %s", got)
	}
}

func TestPageMetaNoHeadViewportStillEmits(t *testing.T) {
	// Property: when p.Meta != nil and Page.Head has NO viewport, the
	// renderer must still emit one (regression guard — meta path unchanged).
	got := renderPageP3(t, view.Page{
		Title: "MetaNoHead",
		Meta:  &view.PageMeta{Description: "world"},
	})
	if !strings.Contains(got, `name="viewport"`) {
		t.Errorf("#2743 regression: Meta set but no Head viewport — viewport not emitted\n got: %s", got)
	}
}

// =============================================================================
// #2745 — Modal IR lacks Attrs escape hatch
// =============================================================================

func TestModalAttrsEscapeHatch(t *testing.T) {
	// Property: Modal.Attrs entries must be emitted on the <dialog> element
	// so callers can wire Alpine @click.outside, data-controller, etc.
	got := renderFragP3(t, view.Modal{
		Attrs: map[string]string{
			"data-controller": "modal",
			"x-data":          "{}",
		},
	})
	if !strings.Contains(got, `data-controller="modal"`) {
		t.Errorf("#2745 Modal.Attrs: data-controller not emitted\n got: %s", got)
	}
	if !strings.Contains(got, `x-data="{}"`) {
		t.Errorf("#2745 Modal.Attrs: x-data not emitted\n got: %s", got)
	}
}

func TestModalAttrsNoDoubleID(t *testing.T) {
	// Property: when both Modal.ID and Attrs["id"] are set, the id
	// attribute must appear exactly once (typed field wins, Attrs["id"]
	// is dropped). Closes #2963 for Modal.
	got := renderFragP3(t, view.Modal{
		ID: "typed-id",
		Attrs: map[string]string{
			"id": "attrs-id",
		},
	})
	if n := strings.Count(got, `id=`); n != 1 {
		t.Errorf("#2745/#2963 Modal id dedup: expected exactly 1 id= attr, got %d\n got: %s", n, got)
	}
	if !strings.Contains(got, `id="typed-id"`) {
		t.Errorf("#2745/#2963 Modal id dedup: typed id not present\n got: %s", got)
	}
}

// =============================================================================
// #2799 — Avatar with empty Initials emits role=img aria-label="" (WCAG 1.1.1)
// =============================================================================

func TestAvatarEmptyInitialsAriaHidden(t *testing.T) {
	// Property: Avatar{Initials:"",ImageURL:""} must emit aria-hidden="true"
	// instead of role="img" aria-label="" — empty accessible name on role=img
	// violates WCAG 1.1.1. Before the fix, the initials path always emitted
	// role="img" aria-label="{Initials}" regardless of whether Initials was empty.
	got := renderFragP3(t, view.Avatar{})
	if strings.Contains(got, `role="img"`) {
		t.Errorf("#2799 empty avatar: must not emit role=img when Initials empty\n got: %s", got)
	}
	if strings.Contains(got, `aria-label=""`) {
		t.Errorf("#2799 empty avatar: must not emit empty aria-label\n got: %s", got)
	}
	if !strings.Contains(got, `aria-hidden="true"`) {
		t.Errorf("#2799 empty avatar: must emit aria-hidden=true as decorative fallback\n got: %s", got)
	}
}

func TestAvatarNonEmptyInitialsRoleImg(t *testing.T) {
	// Property: Avatar with non-empty Initials must still emit
	// role="img" aria-label="{Initials}" (regression guard — #1917).
	got := renderFragP3(t, view.Avatar{Initials: "AB"})
	if !strings.Contains(got, `role="img"`) {
		t.Errorf("#2799 regression: non-empty avatar missing role=img\n got: %s", got)
	}
	if !strings.Contains(got, `aria-label="AB"`) {
		t.Errorf("#2799 regression: non-empty avatar missing aria-label\n got: %s", got)
	}
}

// =============================================================================
// #2800 — view.Modal omits aria-modal="true" on <dialog>
// =============================================================================

func TestModalAriaModalAttribute(t *testing.T) {
	// Property: every rendered <dialog> must carry aria-modal="true" as
	// belt-and-suspenders for legacy JAWS/NVDA that predates native
	// <dialog>+showModal() semantics. Before the fix, the attribute was
	// never emitted.
	for _, tc := range []struct {
		name string
		m    view.Modal
	}{
		{"closed", view.Modal{}},
		{"open", view.Modal{Open: true}},
		{"with-id", view.Modal{ID: "dlg"}},
		{"with-aria-label", view.Modal{AriaLabel: "Delete"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := renderFragP3(t, tc.m)
			if !strings.Contains(got, `aria-modal="true"`) {
				t.Errorf("#2800 %s: missing aria-modal=true\n got: %s", tc.name, got)
			}
		})
	}
}

// =============================================================================
// #2883 — FieldSelect / Select marks multiple options selected when Multiple=false
// =============================================================================

func TestFieldSelectSingleSelectNoMultiSelected(t *testing.T) {
	// Property: Field{Type:FieldSelect, Multiple:false} with Values set must
	// NOT mark multiple <option> elements as selected — only the one matching
	// Value (single-select string) may carry `selected`. Before the fix,
	// writeSelectOptions used selectedAll whenever len(Values)>0, regardless
	// of Multiple.
	got := renderFragP3(t, view.Field{
		Name:     "status",
		Label:    "Status",
		Type:     view.FieldSelect,
		Value:    "active",
		Values:   []string{"active", "pending"}, // Multiple=false but Values set
		Multiple: false,
		Options: []view.SelectOption{
			{Value: "active", Label: "Active"},
			{Value: "pending", Label: "Pending"},
			{Value: "closed", Label: "Closed"},
		},
	})
	// Only "active" should be selected; "pending" must NOT be.
	if n := strings.Count(got, " selected"); n != 1 {
		t.Errorf("#2883 FieldSelect single: expected exactly 1 selected option, got %d\n got: %s", n, got)
	}
	// Verify the correct option is selected.
	if !strings.Contains(got, `value="active" selected`) {
		t.Errorf("#2883 FieldSelect single: expected value=active to be selected\n got: %s", got)
	}
}

func TestFieldSelectMultipleSelectAllSelected(t *testing.T) {
	// Property: Field{Type:FieldSelect, Multiple:true} with Values set
	// must mark all matching options selected (regression guard — multi-select
	// still works).
	got := renderFragP3(t, view.Field{
		Name:     "tags",
		Label:    "Tags",
		Type:     view.FieldSelect,
		Values:   []string{"a", "b"},
		Multiple: true,
		Options: []view.SelectOption{
			{Value: "a", Label: "A"},
			{Value: "b", Label: "B"},
			{Value: "c", Label: "C"},
		},
	})
	if n := strings.Count(got, " selected"); n != 2 {
		t.Errorf("#2883 FieldSelect multiple: expected 2 selected options, got %d\n got: %s", n, got)
	}
}

func TestSelectSingleSelectNoMultiSelected(t *testing.T) {
	// Property: view.Select{Multiple:false} with SelectedValues set must NOT
	// mark multiple options selected. The standalone Select path shares
	// writeSelectOptions with FieldSelect; the fix must guard both.
	got := renderFragP3(t, view.Select{
		Name:           "size",
		Multiple:       false,
		Selected:       "m",
		SelectedValues: []string{"m", "l"}, // Multiple=false but SelectedValues set
		Options: []view.SelectOption{
			{Value: "s", Label: "S"},
			{Value: "m", Label: "M"},
			{Value: "l", Label: "L"},
		},
	})
	if n := strings.Count(got, " selected"); n != 1 {
		t.Errorf("#2883 Select single: expected exactly 1 selected option, got %d\n got: %s", n, got)
	}
}

// =============================================================================
// #2962 — Accordion always emits shared name= group, silently breaking
//          per-item OpenByDefault when 2+ items are open
// =============================================================================

func TestAccordionSingleOpenKeepsName(t *testing.T) {
	// Property: when only one item has OpenByDefault=true, the exclusive-open
	// name= attribute must still be emitted on every <details> (regression
	// guard — #2702 behaviour preserved for the common single-open case).
	got := renderFragP3(t, view.Accordion{
		Items: []view.AccordionItem{
			{Title: "A", OpenByDefault: true},
			{Title: "B"},
			{Title: "C"},
		},
	})
	if strings.Count(got, " name=") != 3 {
		t.Errorf("#2962 single-open: expected 3 name= attrs (one per <details>)\n got: %s", got)
	}
}

func TestAccordionMultiOpenSuppressesName(t *testing.T) {
	// Property: when ≥2 items have OpenByDefault=true, the shared name=
	// attribute must be suppressed so each <details> is independent and
	// both items remain open. Before the fix, name= was unconditional so
	// the browser closed all-but-last at parse, silently breaking the
	// per-item contract.
	got := renderFragP3(t, view.Accordion{
		Items: []view.AccordionItem{
			{Title: "A", OpenByDefault: true},
			{Title: "B", OpenByDefault: true},
			{Title: "C"},
		},
	})
	if strings.Contains(got, " name=") {
		t.Errorf("#2962 multi-open: name= must be suppressed when 2+ items open\n got: %s", got)
	}
	// Both open items must still have the `open` attribute.
	if n := strings.Count(got, " open"); n != 2 {
		t.Errorf("#2962 multi-open: expected 2 `open` attrs, got %d\n got: %s", n, got)
	}
}

func TestAccordionNoOpenPreservesName(t *testing.T) {
	// Property: an Accordion with no open items must still emit name=
	// on all <details> (exclusive-open enforced even for all-closed starts).
	got := renderFragP3(t, view.Accordion{
		Items: []view.AccordionItem{
			{Title: "A"},
			{Title: "B"},
		},
	})
	if strings.Count(got, " name=") != 2 {
		t.Errorf("#2962 no-open: expected 2 name= attrs\n got: %s", got)
	}
}

// =============================================================================
// #2963 — Attrs escape-hatch keys colliding with typed attrs double-emitted
// =============================================================================

func TestSectionAttrsDedupRole(t *testing.T) {
	// Property: Section with both s.Role and Attrs["role"] must emit
	// role= exactly once (typed field wins). Before the fix, writeExtraAttrs
	// emitted the Attrs entry unconditionally after the typed attrs.
	got := renderFragP3(t, view.Section{
		Tag:  view.SectionDiv,
		Role: "navigation",
		Attrs: map[string]string{
			"role": "banner", // conflicts with typed Role
		},
	})
	if n := strings.Count(got, `role=`); n != 1 {
		t.Errorf("#2963 Section role dedup: expected exactly 1 role= attr, got %d\n got: %s", n, got)
	}
	if !strings.Contains(got, `role="navigation"`) {
		t.Errorf("#2963 Section role dedup: typed role not present\n got: %s", got)
	}
}

func TestSectionAttrsDedupID(t *testing.T) {
	// Property: Section with both s.ID and Attrs["id"] must emit
	// id= exactly once.
	got := renderFragP3(t, view.Section{
		Tag: view.SectionDiv,
		ID:  "typed-id",
		Attrs: map[string]string{
			"id": "attrs-id",
		},
	})
	if n := strings.Count(got, `id=`); n != 1 {
		t.Errorf("#2963 Section id dedup: expected exactly 1 id= attr, got %d\n got: %s", n, got)
	}
}

func TestLinkAttrsDedupAriaLabel(t *testing.T) {
	// Property: Link with both l.AriaLabel and Attrs["aria-label"] must
	// emit aria-label= exactly once (typed field wins).
	got := renderFragP3(t, view.Link{
		Href:      "/home",
		AriaLabel: "typed-label",
		Attrs: map[string]string{
			"aria-label": "attrs-label",
		},
	})
	if n := strings.Count(got, `aria-label=`); n != 1 {
		t.Errorf("#2963 Link aria-label dedup: expected exactly 1, got %d\n got: %s", n, got)
	}
	if !strings.Contains(got, `aria-label="typed-label"`) {
		t.Errorf("#2963 Link aria-label dedup: typed value not present\n got: %s", got)
	}
}

func TestFormAttrsDedupAriaLabel(t *testing.T) {
	// Property: Form with both f.AriaLabel and Attrs["aria-label"] must
	// emit aria-label= exactly once.
	got := renderFragP3(t, view.Form{
		AriaLabel: "typed-form-label",
		Attrs: map[string]string{
			"aria-label": "attrs-form-label",
		},
	})
	if n := strings.Count(got, `aria-label=`); n != 1 {
		t.Errorf("#2963 Form aria-label dedup: expected exactly 1, got %d\n got: %s", n, got)
	}
}

func TestSectionAttrsUntypedKeyPassThrough(t *testing.T) {
	// Property: Attrs keys that do NOT conflict with typed fields must still
	// be emitted (dedup must not drop non-conflicting entries).
	got := renderFragP3(t, view.Section{
		Tag: view.SectionDiv,
		Attrs: map[string]string{
			"data-testid": "sidebar",
		},
	})
	if !strings.Contains(got, `data-testid="sidebar"`) {
		t.Errorf("#2963 Section non-conflicting Attrs: data-testid missing\n got: %s", got)
	}
}
