package htmltmpl_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/conformancetest"
	"github.com/inxpired/hexago-runtime/view/htmltmpl"
)

// renderer_test.go — UX-B: the FieldCheckbox wrapper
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

// Regression tests for the fe/renderer-cluster batch of 8 defects.
// Each test:
//  1. was FAILING on main (the defect was present)
//  2. PASSES after the fix
//
// Issues covered: the radio, og:description, password autocomplete, modal, required-marker, viewport and accordion defects.
// (One defect needs SemanticClasses registry changes outside renderer.go
// scope — see PR body for details.)

// helper to render a page node
func renderFullPage(t *testing.T, p view.Page) string {
	t.Helper()
	var buf bytes.Buffer
	if err := htmltmpl.New().RenderPage(context.Background(), &buf, p); err != nil {
		t.Fatalf("RenderPage: %v", err)
	}
	return buf.String()
}

// helper to render a fragment node
func renderViewFragment(t *testing.T, n view.Node) string {
	t.Helper()
	var buf bytes.Buffer
	if err := htmltmpl.New().RenderFragment(context.Background(), &buf, n); err != nil {
		t.Fatalf("RenderFragment: %v", err)
	}
	return buf.String()
}

// =============================================================================
// FieldRadio arm omits writeFieldARIAAttrs
// =============================================================================

func TestFieldRadioARIAAttrs_ErrorLinkage(t *testing.T) {
	// Property: a FieldRadio with Errors must carry aria-invalid="true" and
	// aria-describedby="{name}-errors" on the <fieldset> element, matching
	// every other field arm's error-linkage behaviour. Closes the radio ARIA gap.
	//
	// Before the fix: the <fieldset> emitted no ARIA error attrs; the
	// aria-invalid/aria-describedby gap meant screen readers couldn't
	// find the error list via the fieldset.
	got := renderViewFragment(t, view.Field{
		Name:   "plan",
		Label:  "Plan",
		Type:   view.FieldRadio,
		Errors: []string{"Please choose a plan"},
		Options: []view.SelectOption{
			{Value: "free", Label: "Free"},
			{Value: "pro", Label: "Pro"},
		},
	})
	for _, want := range []string{
		`aria-invalid="true"`,
		`aria-describedby="plan-errors"`,
		`id="plan-errors"`,     // the error list carries the matching id
		`Please choose a plan`, // the error message itself
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q\n got: %s", want, got)
		}
	}
	// ARIA attrs must be on the <fieldset>, before the closing >.
	fieldsetClose := strings.Index(got, ">")
	if fieldsetClose == -1 {
		t.Fatalf("no > found\n got: %s", got)
	}
	fieldsetOpen := got[:fieldsetClose]
	if !strings.Contains(fieldsetOpen, `aria-invalid="true"`) {
		t.Errorf("aria-invalid must be on <fieldset>, not elsewhere\n fieldset-open: %s", fieldsetOpen)
	}
}

func TestFieldRadioARIAAttrs_NoErrorNoARIA(t *testing.T) {
	// Property: no Errors → no aria-invalid/aria-describedby on the <fieldset>.
	// (aria-required is intentionally absent from the fieldset — it belongs
	// on the individual radio inputs, which already carry the HTML required attr.)
	got := renderViewFragment(t, view.Field{
		Name:     "plan",
		Label:    "Plan",
		Type:     view.FieldRadio,
		Required: true, // required but no errors
		Options: []view.SelectOption{
			{Value: "free", Label: "Free"},
		},
	})
	// fieldset should NOT carry aria-invalid or aria-describedby when there are no errors
	fieldsetClose := strings.Index(got, ">")
	fieldsetOpen := got[:fieldsetClose]
	for _, unwanted := range []string{`aria-invalid`, `aria-describedby`} {
		if strings.Contains(fieldsetOpen, unwanted) {
			t.Errorf("unexpected %q on error-free <fieldset>\n fieldset-open: %s", unwanted, fieldsetOpen)
		}
	}
}

func TestFieldRadioARIAAttrs_ConformanceFixture(t *testing.T) {
	// Property: the full radio+error fixture byte-pins the expected output,
	// confirming the aria-invalid/aria-describedby position inside the
	// <fieldset> tag and the error list id. New conformance fixture for the radio ARIA gap.
	got := renderViewFragment(t, view.Field{
		Name:   "tier",
		Label:  "Tier",
		Type:   view.FieldRadio,
		Errors: []string{"Required"},
		Options: []view.SelectOption{
			{Value: "basic", Label: "Basic"},
		},
	})
	const wantAria = `<fieldset class="field border-0 p-0 m-0 inline-flex flex-wrap gap-3" aria-invalid="true" aria-describedby="tier-errors">`
	if !strings.Contains(got, wantAria) {
		t.Errorf("missing fieldset ARIA attrs\n want (contains): %s\n got: %s", wantAria, got)
	}
}

// =============================================================================
// PageMeta never emits og:description
// =============================================================================

func TestPageMetaOGDescription(t *testing.T) {
	// Property: renderPageMeta must emit property=og:description when
	// Description is set. Facebook/LinkedIn/Discord/WhatsApp crawlers read
	// this for social preview text. Closes the og:description gap.
	//
	// Before the fix: only name=description and twitter:description were
	// emitted; property=og:description was absent.
	got := renderFullPage(t, view.Page{
		Title: "T",
		Meta:  &view.PageMeta{Description: "A great product."},
	})
	for _, want := range []string{
		`<meta name="description" content="A great product.">`,
		`<meta property="og:description" content="A great product.">`,
		`<meta name="twitter:description" content="A great product.">`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q\n got: %s", want, got)
		}
	}
}

func TestPageMetaOGDescriptionAbsentWhenEmpty(t *testing.T) {
	// Property: when Description is empty, no description meta of any kind is emitted.
	got := renderFullPage(t, view.Page{
		Title: "T",
		Meta:  &view.PageMeta{},
	})
	for _, unwanted := range []string{`name="description"`, `og:description`, `twitter:description`} {
		if strings.Contains(got, unwanted) {
			t.Errorf("unexpected %q for empty Description\n got: %s", unwanted, got)
		}
	}
}

// =============================================================================
// FieldPassword missing autocomplete attribute
// =============================================================================

func TestFieldPasswordAutocomplete(t *testing.T) {
	// Property: FieldPassword emits autocomplete="current-password" by default
	// so password managers can distinguish a login form from a registration form.
	// Closes the password autocomplete gap.
	//
	// Before the fix: no autocomplete attribute was emitted for FieldPassword.
	got := renderViewFragment(t, view.Field{
		Name:  "pwd",
		Label: "Password",
		Type:  view.FieldPassword,
	})
	if !strings.Contains(got, `autocomplete="current-password"`) {
		t.Errorf("missing autocomplete=current-password\n got: %s", got)
	}
}

func TestFieldPasswordAutocompleteOverridable(t *testing.T) {
	// Property: callers can override the default via Attrs["autocomplete"]
	// (e.g. "new-password" for registration forms). The override wins.
	got := renderViewFragment(t, view.Field{
		Name:  "pwd",
		Label: "Password",
		Type:  view.FieldPassword,
		Attrs: map[string]string{"autocomplete": "new-password"},
	})
	// Attrs override must appear; "current-password" must not duplicate it.
	if !strings.Contains(got, `autocomplete="new-password"`) {
		t.Errorf("attrs override not present\n got: %s", got)
	}
}

func TestFieldPasswordEmailTelUrlStillHaveAutocomplete(t *testing.T) {
	// Property: pre-existing autocomplete behaviour for email/tel/url is
	// unchanged — guarding against regression from the switch addition.
	cases := []struct {
		kind view.FieldType
		want string
	}{
		{view.FieldEmail, `autocomplete="email"`},
		{view.FieldTel, `autocomplete="tel"`},
		{view.FieldUrl, `autocomplete="url"`},
	}
	for _, tc := range cases {
		t.Run(string(tc.kind), func(t *testing.T) {
			got := renderViewFragment(t, view.Field{
				Name:  "f",
				Label: "F",
				Type:  tc.kind,
			})
			if !strings.Contains(got, tc.want) {
				t.Errorf("missing %q\n got: %s", tc.want, got)
			}
		})
	}
}

// =============================================================================
// Modal open via showModal() instead of boolean open attribute
// =============================================================================

func TestModalOpenUsesShowModal(t *testing.T) {
	// Property: Modal{Open:true} must emit the dialog via JS showModal() —
	// NOT the boolean `open` attribute — so the browser promotes it to the
	// top layer with native focus-trap, backdrop, and ESC dismiss. Closes the Modal showModal gap.
	//
	// Before the fix: `<dialog ... open>` was emitted which opens a non-modal
	// dialog (no backdrop, no focus trap, no ESC).
	got := renderViewFragment(t, view.Modal{Open: true})
	if strings.Contains(got, " open>") || strings.Contains(got, " open\n") {
		t.Errorf("must NOT emit boolean open attribute\n got: %s", got)
	}
	if !strings.Contains(got, `data-open="true"`) {
		t.Errorf("missing data-open marker\n got: %s", got)
	}
	if !strings.Contains(got, "showModal()") {
		t.Errorf("missing showModal() companion script\n got: %s", got)
	}
}

func TestModalClosedNoScript(t *testing.T) {
	// Property: Modal{Open:false} emits no open marker and no companion script.
	got := renderViewFragment(t, view.Modal{Open: false})
	for _, unwanted := range []string{`data-open`, `showModal`, ` open`} {
		if strings.Contains(got, unwanted) {
			t.Errorf("unexpected %q for closed modal\n got: %s", unwanted, got)
		}
	}
}

func TestModalOpenScriptUsesCurrentScript(t *testing.T) {
	// Property: the companion script uses previousElementSibling so it
	// doesn't need an id on the dialog — works even when Modal.ID is empty.
	got := renderViewFragment(t, view.Modal{Open: true})
	if !strings.Contains(got, "document.currentScript.previousElementSibling.showModal()") {
		t.Errorf("expected previousElementSibling pattern\n got: %s", got)
	}
}

// =============================================================================
// Required fields have no visual required marker
// =============================================================================

func TestFieldRequiredLabelMarker(t *testing.T) {
	// Property: when Field.Required is true, writeFieldLabelSpan must append
	// a visible asterisk (aria-hidden) and a sr-only "(required)" inside the
	// label span. Closes the required-marker gap.
	//
	// Before the fix: only the HTML required attribute + aria-required
	// conveyed the required state; no visible marker was emitted.
	got := renderViewFragment(t, view.Field{
		Name:     "email",
		Label:    "Email",
		Type:     view.FieldEmail,
		Required: true,
	})
	if !strings.Contains(got, `aria-hidden="true" class="ml-0.5 text-red-500">*</span>`) {
		t.Errorf("missing required asterisk\n got: %s", got)
	}
	if !strings.Contains(got, `class="sr-only"> (required)</span>`) {
		t.Errorf("missing sr-only required text\n got: %s", got)
	}
}

func TestFieldNotRequiredNoMarker(t *testing.T) {
	// Property: when Required is false, no asterisk or sr-only marker is emitted.
	got := renderViewFragment(t, view.Field{
		Name:  "name",
		Label: "Name",
		Type:  view.FieldText,
	})
	for _, unwanted := range []string{`ml-0.5 text-red-500`, `sr-only`} {
		if strings.Contains(got, unwanted) {
			t.Errorf("unexpected required marker for non-required field: %q\n got: %s", unwanted, got)
		}
	}
}

func TestFieldRequiredMarkerAllTypes(t *testing.T) {
	// Property: the required marker appears on all field types that use
	// writeFieldLabelSpan (not FieldCheckbox which has its own span helper).
	types := []view.FieldType{
		view.FieldText, view.FieldEmail, view.FieldPassword,
		view.FieldDate, view.FieldTextarea, view.FieldFile,
	}
	for _, ft := range types {
		t.Run(string(ft), func(t *testing.T) {
			got := renderViewFragment(t, view.Field{
				Name:     "f",
				Label:    "F",
				Type:     ft,
				Required: true,
			})
			if !strings.Contains(got, `aria-hidden="true" class="ml-0.5 text-red-500">*</span>`) {
				t.Errorf("missing required marker for type %s\n got: %s", ft, got)
			}
		})
	}
}

// =============================================================================
// Bare view.Page{Meta:nil} emits no viewport meta
// =============================================================================

func TestPageNilMetaFallbackViewport(t *testing.T) {
	// Property: view.Page{} with nil Meta must still emit a default
	// viewport meta so mobile layouts don't lose scaling. The fallback
	// uses the same "width=device-width, initial-scale=1" default as
	// renderPageMeta. Closes the viewport gap.
	//
	// Before the fix: the viewport was only emitted inside renderPageMeta,
	// which was gated on Meta != nil; bare pages got no viewport.
	got := renderFullPage(t, view.Page{Title: "NilMeta"})
	const wantViewport = `<meta name="viewport" content="width=device-width, initial-scale=1">`
	if !strings.Contains(got, wantViewport) {
		t.Errorf("missing fallback viewport\n got: %s", got)
	}
}

func TestPageHeadViewportSuppressesFallback(t *testing.T) {
	// Property: if the caller puts a viewport meta in Page.Head, the
	// renderer must not emit a second one (pageHeadHasViewport guard).
	got := renderFullPage(t, view.Page{
		Title: "CustomVP",
		Head: []view.Node{
			view.Meta{Name: "viewport", Content: "width=device-width, initial-scale=1, viewport-fit=cover"},
		},
	})
	const standard = `content="width=device-width, initial-scale=1"`
	// The custom viewport must appear exactly once.
	if n := strings.Count(got, "viewport-fit=cover"); n != 1 {
		t.Errorf("expected custom viewport exactly once, got %d\n got: %s", n, got)
	}
	// The standard fallback must not be appended after the custom one.
	if strings.Count(got, standard) > 1 {
		t.Errorf("duplicate viewport meta\n got: %s", got)
	}
}

func TestPageWithMetaStillEmitsViewport(t *testing.T) {
	// Property: Meta != nil path still emits viewport (regression guard).
	got := renderFullPage(t, view.Page{
		Title: "WithMeta",
		Meta:  &view.PageMeta{},
	})
	if !strings.Contains(got, `name="viewport"`) {
		t.Errorf("Meta!=nil page missing viewport\n got: %s", got)
	}
}

// =============================================================================
// Accordion renders independent <details> with no name= grouping
// =============================================================================

func TestAccordionNameAttribute(t *testing.T) {
	// Property: every <details> in an Accordion must carry name="{group}"
	// so the browser enforces exclusive-open (HTML5 named <details> accordion,
	// Chrome 120+ / Safari 17.2+ / Firefox 130+). Closes the accordion gap.
	//
	// Before the fix: <details> had no name= attribute — all panels could
	// be open simultaneously despite the "accordion" UX expectation.
	got := renderViewFragment(t, view.Accordion{
		Items: []view.AccordionItem{
			{Title: "A", Body: []view.Node{view.Text{Value: "1"}}},
			{Title: "B", Body: []view.Node{view.Text{Value: "2"}}},
		},
	})
	const name = `name="accordion-7775bd0e"`
	if !strings.Contains(got, name) {
		t.Errorf("missing %s on <details>\n got: %s", name, got)
	}
	// Both items share the SAME name (required for exclusive-open).
	if n := strings.Count(got, name); n != 2 {
		t.Errorf("expected exactly 2 %s attrs, got %d\n got: %s", name, n, got)
	}
}

func TestAccordionNameFromClass(t *testing.T) {
	// Property: Class alone is NOT the group name -- two accordions
	// sharing a class would form one page-wide exclusive group. The
	// fallback is the per-instance content hash.
	got := renderViewFragment(t, view.Accordion{
		Class: "faq-panel divide-y",
		Items: []view.AccordionItem{
			{Title: "Q1", Body: []view.Node{view.Text{Value: "A1"}}},
		},
	})
	if strings.Contains(got, `name="faq-panel"`) {
		t.Errorf("group name must not be the shared class token\n got: %s", got)
	}
	if !strings.Contains(got, `name="accordion-2b184147"`) {
		t.Errorf("missing hashed group name\n got: %s", got)
	}
}

func TestAccordionNameFromAttrsID(t *testing.T) {
	// Property: Attrs["id"] takes priority over Class as the group name.
	got := renderViewFragment(t, view.Accordion{
		Class: "panel",
		Attrs: map[string]string{"id": "my-accordion"},
		Items: []view.AccordionItem{
			{Title: "X", Body: []view.Node{view.Text{Value: "y"}}},
		},
	})
	if !strings.Contains(got, `name="my-accordion"`) {
		t.Errorf("missing name=my-accordion from Attrs[id]\n got: %s", got)
	}
}

func TestAccordionEmptyStillRenders(t *testing.T) {
	// Property: an Accordion with no Items emits just the wrapper div —
	// regression guard that the name-derivation doesn't panic on empty input.
	got := renderViewFragment(t, view.Accordion{})
	if strings.Contains(got, "<details") {
		t.Errorf("unexpected <details> for empty accordion\n got: %s", got)
	}
}

// =============================================================================
// FieldEmail/Tel/Url Attrs["autocomplete"] override is silently dropped
// =============================================================================

// TestFieldEmailAutocompleteOverridable is the RED-before-GREEN test for
// the autocomplete override. Before the fix, FieldEmail/Tel/Url emitted the type-derived
// autocomplete UNCONDITIONALLY, then writeExtraAttrs emitted any
// Attrs["autocomplete"] a second time. Per the HTML5 parser the FIRST
// duplicate wins, so the caller's override was silently dropped. FieldPassword
// already guarded with `if _, ok := f.Attrs["autocomplete"]; !ok` — Email/Tel/
// Url had no such guard: an unintended asymmetry.
//
// Design property: Attrs["autocomplete"] MUST override the type-derived default
// for FieldEmail, FieldTel, and FieldUrl, symmetric with FieldPassword.
//
// RED before fix: got contains duplicate autocomplete attrs; HTML5 parser
// honors the first (type-derived), so the caller's override is silently
// dropped — the rendered output does NOT contain autocomplete="off".
// GREEN after fix: exactly one autocomplete attribute, with the caller's value.
func TestFieldEmailAutocompleteOverridable(t *testing.T) {
	got := renderViewFragment(t, view.Field{
		Name:  "email",
		Label: "Email",
		Type:  view.FieldEmail,
		Attrs: map[string]string{"autocomplete": "off"},
	})
	// Must contain exactly one autocomplete attribute with the caller's value.
	if !strings.Contains(got, `autocomplete="off"`) {
		t.Errorf("FieldEmail: Attrs[autocomplete=off] override not honored\n got: %s", got)
	}
	// The type-derived default must NOT be present alongside the override.
	if strings.Contains(got, `autocomplete="email"`) {
		t.Errorf("FieldEmail: type-derived autocomplete=email emitted alongside caller override — duplicate attribute (#2899)\n got: %s", got)
	}
}

func TestFieldTelAutocompleteOverridable(t *testing.T) {
	// Design property: same as FieldEmail — Attrs["autocomplete"] must override
	// the type-derived "tel" default, symmetric with FieldPassword.
	got := renderViewFragment(t, view.Field{
		Name:  "phone",
		Label: "Phone",
		Type:  view.FieldTel,
		Attrs: map[string]string{"autocomplete": "off"},
	})
	if !strings.Contains(got, `autocomplete="off"`) {
		t.Errorf("FieldTel: Attrs[autocomplete=off] override not honored\n got: %s", got)
	}
	if strings.Contains(got, `autocomplete="tel"`) {
		t.Errorf("FieldTel: type-derived autocomplete=tel emitted alongside caller override — duplicate attribute (#2899)\n got: %s", got)
	}
}

func TestFieldUrlAutocompleteOverridable(t *testing.T) {
	// Design property: same as FieldEmail — Attrs["autocomplete"] must override
	// the type-derived "url" default, symmetric with FieldPassword.
	got := renderViewFragment(t, view.Field{
		Name:  "website",
		Label: "Website",
		Type:  view.FieldUrl,
		Attrs: map[string]string{"autocomplete": "off"},
	})
	if !strings.Contains(got, `autocomplete="off"`) {
		t.Errorf("FieldUrl: Attrs[autocomplete=off] override not honored\n got: %s", got)
	}
	if strings.Contains(got, `autocomplete="url"`) {
		t.Errorf("FieldUrl: type-derived autocomplete=url emitted alongside caller override — duplicate attribute (#2899)\n got: %s", got)
	}
}

func TestFieldEmailTelUrlDefaultAutocompleteUnaffected(t *testing.T) {
	// Guard against over-correction: when NO Attrs["autocomplete"] is provided,
	// the type-derived default must still be emitted (regression guard).
	cases := []struct {
		kind view.FieldType
		want string
	}{
		{view.FieldEmail, `autocomplete="email"`},
		{view.FieldTel, `autocomplete="tel"`},
		{view.FieldUrl, `autocomplete="url"`},
	}
	for _, tc := range cases {
		t.Run(string(tc.kind), func(t *testing.T) {
			got := renderViewFragment(t, view.Field{
				Name:  "f",
				Label: "F",
				Type:  tc.kind,
				// No Attrs — type-derived default must appear.
			})
			if !strings.Contains(got, tc.want) {
				t.Errorf("%s: type-derived %q missing when no Attrs override supplied\n got: %s", tc.kind, tc.want, got)
			}
		})
	}
}

// Regression tests: renderField returned ErrUnsupportedNode
// for FieldRadio / FieldRange / FieldSearch, so any page or fragment carrying
// one of those field kinds failed to render (HTTP 500). These tests pin the
// rendered markup shape, the escaping invariants, and — load-bearing for the
// bug — that a Form/Field tree containing all three renders WITHOUT
// ErrUnsupportedNode.
//
// The byte-exact happy-path output for each kind is additionally pinned by the
// shared conformance fixtures (view/conformance.go); this file pins the
// per-kind properties, the option-checked / required / escaping edges, and the
// combined-tree regression.

// -----------------------------------------------------------------------------
// FieldSearch
// -----------------------------------------------------------------------------

func TestRenderFieldSearch(t *testing.T) {
	// Property: FieldSearch emits <input type="search"> — the browser's
	// native search box — wrapped in the same <label><span>…</span> shell
	// as the other text-shaped fields, with the field-input semantic hook.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:        "q",
		Label:       "Search",
		Type:        view.FieldSearch,
		Value:       "go",
		Placeholder: "Find a record",
		Required:    true,
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	for _, want := range []string{
		`type="search"`,
		`name="q"`,
		`value="go"`,
		`placeholder="Find a record"`,
		` required`,
		`aria-required="true"`,
		`<span class="field-label block text-sm font-medium text-zinc-700 dark:text-zinc-300">Search<span aria-hidden="true" class="ml-0.5 text-red-500">*</span>`,
		`class="field-input `,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q\n got: %s", want, got)
		}
	}
}

func TestRenderFieldSearchEscapesValue(t *testing.T) {
	// Property: a hostile Value can't break out of the double-quoted
	// attribute context — html/template escaping closes the XSS vector.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:  "q",
		Label: "Search",
		Type:  view.FieldSearch,
		Value: `"><script>alert(1)</script>`,
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if strings.Contains(got, "<script>") {
		t.Errorf("unescaped <script> leaked into output\n got: %s", got)
	}
	if !strings.Contains(got, "&lt;script&gt;") {
		t.Errorf("expected escaped script payload\n got: %s", got)
	}
}

// -----------------------------------------------------------------------------
// FieldRange
// -----------------------------------------------------------------------------

func TestRenderFieldRange(t *testing.T) {
	// Property: FieldRange emits <input type="range"> with the Min/Max/Step
	// bounds and an initial Value (the thumb position), wrapped in the
	// standard label shell.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:  "size",
		Label: "Size",
		Type:  view.FieldRange,
		Value: "5",
		Min:   "0",
		Max:   "10",
		Step:  "1",
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	for _, want := range []string{
		`type="range"`,
		`name="size"`,
		`value="5"`,
		`min="0"`,
		`max="10"`,
		`step="1"`,
		`<span class="field-label block text-sm font-medium text-zinc-700 dark:text-zinc-300">Size</span>`,
		`class="field-input `,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q\n got: %s", want, got)
		}
	}
}

func TestRenderFieldRangeOmitsUnsetBounds(t *testing.T) {
	// Property: Min/Max/Step are emitted only when non-empty — an
	// unbounded range carries none of them (browser defaults 0..100).
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:  "vol",
		Label: "Volume",
		Type:  view.FieldRange,
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, `type="range"`) {
		t.Errorf("missing type=range\n got: %s", got)
	}
	for _, unwanted := range []string{`min=`, `max=`, `step=`, `value=`} {
		if strings.Contains(got, unwanted) {
			t.Errorf("unexpected %q on unbounded range\n got: %s", unwanted, got)
		}
	}
}

// -----------------------------------------------------------------------------
// FieldRadio
// -----------------------------------------------------------------------------

func TestRenderFieldRadio(t *testing.T) {
	// Property: FieldRadio emits a <fieldset> grouping one
	// <label><input type="radio">{OptionLabel}</label> per Option, all
	// sharing Field.Name so the browser enforces mutual exclusion. The
	// group Label is the <legend>; the option whose Value equals
	// Field.Value is pre-checked.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:  "plan",
		Label: "Plan",
		Type:  view.FieldRadio,
		Value: "pro",
		Options: []view.SelectOption{
			{Value: "free", Label: "Free"},
			{Value: "pro", Label: "Pro"},
		},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	for _, want := range []string{
		`<fieldset class="field `,
		`<legend class="field-label block text-sm font-medium text-zinc-700 dark:text-zinc-300">Plan</legend>`,
		`<input type="radio" name="plan" value="free" class=`,
		`<input type="radio" name="plan" value="pro" checked class=`,
		`<span class="field-label text-sm font-medium text-zinc-700 dark:text-zinc-300">Free</span>`,
		`<span class="field-label text-sm font-medium text-zinc-700 dark:text-zinc-300">Pro</span>`,
		`</fieldset>`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q\n got: %s", want, got)
		}
	}
	// Exactly one option is checked (the one matching Field.Value).
	if n := strings.Count(got, " checked"); n != 1 {
		t.Errorf("expected exactly one checked radio, got %d\n out: %s", n, got)
	}
	// All radios share the same name (mutual exclusion).
	if n := strings.Count(got, `name="plan"`); n != 2 {
		t.Errorf("expected 2 inputs sharing name=plan, got %d\n out: %s", n, got)
	}
}

func TestRenderFieldRadioRequiredOnEveryOption(t *testing.T) {
	// Property: Required on the Field marks every radio `required` so the
	// browser enforces that one option in the group is chosen.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:     "tier",
		Label:    "Tier",
		Type:     view.FieldRadio,
		Required: true,
		Options: []view.SelectOption{
			{Value: "a", Label: "A"},
			{Value: "b", Label: "B"},
		},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if n := strings.Count(got, " required"); n != 2 {
		t.Errorf("expected required on both radios, got %d\n out: %s", n, got)
	}
}

func TestRenderFieldRadioEscapesOptions(t *testing.T) {
	// Property: option Value (attribute context) and Label (element-text
	// context) are both escaped — a hostile option can't inject markup.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:  "x",
		Label: "X",
		Type:  view.FieldRadio,
		Options: []view.SelectOption{
			{Value: `"><img src=x onerror=alert(1)>`, Label: `<b>bold</b>`},
		},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if strings.Contains(got, "<img") || strings.Contains(got, "<b>bold</b>") {
		t.Errorf("unescaped option markup leaked\n got: %s", got)
	}
	if !strings.Contains(got, "&lt;b&gt;bold&lt;/b&gt;") {
		t.Errorf("expected escaped option label\n got: %s", got)
	}
}

func TestRenderFieldRadioNoLabelOmitsLegend(t *testing.T) {
	// Property: an empty group Label emits no <legend> (back-compat with
	// the visually-implicit-grouping idiom; callers that want AT grouping
	// supply a Label).
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name: "x",
		Type: view.FieldRadio,
		Options: []view.SelectOption{
			{Value: "a", Label: "A"},
		},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	if strings.Contains(buf.String(), "<legend") {
		t.Errorf("unexpected <legend> for empty Label\n got: %s", buf.String())
	}
}

// -----------------------------------------------------------------------------
// Regression: the combined tree must render without ErrUnsupportedNode
// -----------------------------------------------------------------------------

func TestRenderFormWithRadioRangeSearch_NoUnsupportedNode(t *testing.T) {
	// The bug: a Form/Field tree containing FieldRadio, FieldRange,
	// and FieldSearch returned ErrUnsupportedNode, so the whole page 500'd.
	// This is the load-bearing regression — assert the tree renders cleanly
	// and that all three inputs appear in the output.
	form := view.Form{
		Method: "POST",
		Action: "/prefs",
		Fields: []view.Node{
			view.Field{Name: "q", Label: "Search", Type: view.FieldSearch, Placeholder: "Find"},
			view.Field{Name: "size", Label: "Size", Type: view.FieldRange, Value: "3", Min: "1", Max: "5"},
			view.Field{Name: "plan", Label: "Plan", Type: view.FieldRadio, Value: "pro", Options: []view.SelectOption{
				{Value: "free", Label: "Free"},
				{Value: "pro", Label: "Pro"},
			}},
		},
		Submit: &view.Button{Label: "Save", Kind: view.ButtonSubmit},
	}

	var buf bytes.Buffer
	err := htmltmpl.New().RenderFragment(context.Background(), &buf, form)
	if err != nil {
		t.Fatalf("combined tree must render without error, got: %v", err)
	}
	if errors.Is(err, view.ErrUnsupportedNode) {
		t.Fatalf("regression: ErrUnsupportedNode returned for radio/range/search tree")
	}
	got := buf.String()
	for _, want := range []string{
		`type="search"`,
		`type="range"`,
		`type="radio"`,
		`<form method="POST" action="/prefs"`,
		`<button type="submit"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("combined tree missing %q\n got: %s", want, got)
		}
	}
}

// TestRenderFieldRequiredMarker_MarkerWithoutAttr pins the PR-D2 #7 contract:
// view.Field.RequiredMarker shows the VISUAL required asterisk in the label
// span WITHOUT emitting the HTML `required` attribute or aria-required on the
// input. This is what lets the typeahead ref-picker's visible search input show
// as required (matching the spec `required:` the server enforces) while staying
// submittable without JS (it is display:none pre-Alpine; a real `required`
// attribute there triggers the browser "not focusable" native-submit block).
func TestRenderFieldRequiredMarker_MarkerWithoutAttr(t *testing.T) {
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:           "q",
		Label:          "Customer",
		Type:           view.FieldSearch,
		RequiredMarker: true,
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	// The asterisk + sr-only "(required)" marker IS present in the label span.
	if want := `Customer<span aria-hidden="true" class="ml-0.5 text-red-500">*</span><span class="sr-only"> (required)</span>`; !strings.Contains(got, want) {
		t.Errorf("RequiredMarker must render the visual asterisk marker; missing %q\n got: %s", want, got)
	}
	// But the input carries NEITHER the required attribute NOR aria-required —
	// marker-only, so no native constraint validation blocks the no-JS submit.
	if strings.Contains(got, ` required`) {
		t.Errorf("RequiredMarker must NOT emit the `required` attribute on the input\n got: %s", got)
	}
	if strings.Contains(got, `aria-required`) {
		t.Errorf("RequiredMarker must NOT emit aria-required on the input\n got: %s", got)
	}
}

// TestRenderFieldRequiredImpliesMarker pins that Required alone still renders
// the marker (RequiredMarker is the marker-only half, never a prerequisite):
// setting Required emits both the marker AND the attribute, unchanged.
func TestRenderFieldRequiredImpliesMarker(t *testing.T) {
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:     "title",
		Label:    "Title",
		Type:     view.FieldText,
		Required: true,
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if want := `Title<span aria-hidden="true" class="ml-0.5 text-red-500">*</span>`; !strings.Contains(got, want) {
		t.Errorf("Required must still render the marker; missing %q\n got: %s", want, got)
	}
	if !strings.Contains(got, ` required`) {
		t.Errorf("Required must still emit the `required` attribute\n got: %s", got)
	}
}

// TestRenderFieldStillRejectsUnknownType pins that the whitelist expansion
// did NOT open the gate to arbitrary types — an unknown FieldType still
// returns a wrapped ErrUnsupportedNode.
func TestRenderFieldStillRejectsUnknownType(t *testing.T) {
	err := renderFragmentVia(t, &bytes.Buffer{}, view.Field{
		Name: "x",
		Type: view.FieldType("color-picker-3000"),
	})
	if !errors.Is(err, view.ErrUnsupportedNode) {
		t.Fatalf("got %v, want ErrUnsupportedNode", err)
	}
}

// Regression tests for the P3 batch.
// Each test names the exact broken property, then asserts it post-fix.

// =============================================================================
// renderForm hx-encoding auto-inject not stripped from Attrs —
//          double hx-encoding attribute when Attrs["hx-encoding"] also set
// =============================================================================

func TestFormHxEncodingNoDoubleWhenAttrsAlsoSet(t *testing.T) {
	// Property: when Form.Enctype="multipart/form-data" (or auto-detected via
	// file field) AND Attrs["hx-encoding"] is also set, hx-encoding must
	// appear exactly once — the auto-injected value wins, Attrs copy is dropped.
	// Before the fix, writeExtraAttrs emitted Attrs["hx-encoding"] unconditionally
	// after the auto-injected one (no attrsWithoutKey guard).
	got := renderViewFragment(t, view.Form{
		Enctype:  "multipart/form-data",
		Behavior: view.HTMXBehavior{Target: "#result"},
		Attrs: map[string]string{
			"hx-encoding": "multipart/form-data",
		},
	})
	if n := strings.Count(got, "hx-encoding="); n != 1 {
		t.Errorf("#2829 double hx-encoding: expected exactly 1, got %d\n got: %s", n, got)
	}
	if !strings.Contains(got, `hx-encoding="multipart/form-data"`) {
		t.Errorf("#2829 hx-encoding not emitted\n got: %s", got)
	}
}

func TestFormHxEncodingAutoInjectWithFileField(t *testing.T) {
	// Property: when a file field triggers auto-detection AND Attrs["hx-encoding"]
	// is set, still only one hx-encoding is emitted (auto-detect path).
	got := renderViewFragment(t, view.Form{
		Behavior: view.HTMXBehavior{Target: "#result"},
		Fields: []view.Node{
			view.Field{Name: "upload", Label: "Upload", Type: view.FieldFile},
		},
		Attrs: map[string]string{
			"hx-encoding": "multipart/form-data",
		},
	})
	if n := strings.Count(got, "hx-encoding="); n != 1 {
		t.Errorf("#2829 auto-detect + Attrs: expected exactly 1 hx-encoding, got %d\n got: %s", n, got)
	}
}

func TestFormHxEncodingNoDuplicateWhenHTMXEncodingSet(t *testing.T) {
	// Property: when HTMXBehavior.Encoding is non-empty, writeBehavior emits
	// hx-encoding via writeHTMXAttrs. If Attrs["hx-encoding"] is also set,
	// only one copy must appear — Attrs is deduped the same way as the
	// auto-inject path. Closes the hx-encoding dedupe gap.
	got := renderViewFragment(t, view.Form{
		Enctype:  "multipart/form-data",
		Behavior: view.HTMXBehavior{Encoding: "multipart/form-data"},
		Attrs: map[string]string{
			"hx-encoding": "multipart/form-data",
		},
	})
	// writeBehavior emits hx-encoding (Encoding != ""); Attrs copy must be dropped.
	if n := strings.Count(got, "hx-encoding="); n != 1 {
		t.Errorf("#2829 HTMXBehavior.Encoding + Attrs: expected exactly 1 hx-encoding, got %d\n got: %s", n, got)
	}
}

func TestFormHxEncodingNotEmittedForNonMultipart(t *testing.T) {
	// Property: for a non-multipart form, hx-encoding must not be auto-injected
	// (regression guard — auto-inject is conditional on multipart/form-data).
	got := renderViewFragment(t, view.Form{
		Enctype:  "application/x-www-form-urlencoded",
		Behavior: view.HTMXBehavior{Target: "#result"},
	})
	if strings.Contains(got, "hx-encoding=") {
		t.Errorf("#2829 regression: hx-encoding must not appear for non-multipart form\n got: %s", got)
	}
}

// =============================================================================
// Table{} zero-value emits <thead><tr></tr></thead> with no <th> cells
//          — structurally invalid HTML
// =============================================================================

func TestTableZeroValueNoEmptyThead(t *testing.T) {
	// Property: Table{} (no Columns, no HeaderNodes, no Rows) must NOT emit
	// <thead>. An empty <thead><tr></tr></thead> with no <th> cells is invalid
	// per the HTML table model. The fix gates thead emission on cols > 0.
	got := renderViewFragment(t, view.Table{})
	if strings.Contains(got, "<thead>") {
		t.Errorf("#2830 zero-value Table: <thead> must not be emitted\n got: %s", got)
	}
	if strings.Contains(got, "<th") {
		t.Errorf("#2830 zero-value Table: <th> must not be emitted\n got: %s", got)
	}
	// <tbody> and </table> must still be present (valid empty table structure).
	if !strings.Contains(got, "<tbody>") {
		t.Errorf("#2830 zero-value Table: <tbody> missing\n got: %s", got)
	}
	if !strings.Contains(got, "</table>") {
		t.Errorf("#2830 zero-value Table: </table> missing\n got: %s", got)
	}
}

func TestTableWithColumnsEmitsThead(t *testing.T) {
	// Property: a Table with Columns set must still emit a valid <thead>
	// (regression guard — the fix must not suppress a real header).
	got := renderViewFragment(t, view.Table{
		Columns: []string{"Name", "Status"},
		Rows: [][]view.Node{
			{view.Text{Value: "Alice"}, view.Text{Value: "active"}},
		},
	})
	if !strings.Contains(got, "<thead>") {
		t.Errorf("#2830 regression: <thead> missing when Columns set\n got: %s", got)
	}
	if !strings.Contains(got, "<th") {
		t.Errorf("#2830 regression: <th> missing when Columns set\n got: %s", got)
	}
	if n := strings.Count(got, "<th "); n != 2 {
		t.Errorf("#2830 regression: expected 2 <th> cells, got %d\n got: %s", n, got)
	}
}

func TestTableWithHeaderNodesEmitsThead(t *testing.T) {
	// Property: a Table with HeaderNodes must still emit a valid <thead>
	// (regression guard — HeaderNodes path must also be unaffected by the fix).
	got := renderViewFragment(t, view.Table{
		HeaderNodes: []view.Node{view.Text{Value: "ID"}, view.Text{Value: "Email"}},
	})
	if !strings.Contains(got, "<thead>") {
		t.Errorf("#2830 regression: <thead> missing when HeaderNodes set\n got: %s", got)
	}
	if n := strings.Count(got, "<th "); n != 2 {
		t.Errorf("#2830 regression: expected 2 <th> cells, got %d\n got: %s", n, got)
	}
}

// =============================================================================
// Icon.Size negative value emits width="-5" height="-5" — invalid SVG
// =============================================================================

func TestIconNegativeSizeDefaultsTo20(t *testing.T) {
	// Property: Icon{Size:-5} must emit width="20" height="20", not
	// width="-5" height="-5". The fix extends the existing ==0 guard to <=0,
	// mirroring Canvas{Width > 0} at line 1760.
	got := renderViewFragment(t, view.Icon{Name: "check", Size: -5})
	if strings.Contains(got, `width="-5"`) || strings.Contains(got, `height="-5"`) {
		t.Errorf("#2831 negative size: must not emit negative dimensions\n got: %s", got)
	}
	if !strings.Contains(got, `width="20"`) || !strings.Contains(got, `height="20"`) {
		t.Errorf("#2831 negative size: must default to 20\n got: %s", got)
	}
}

func TestIconZeroSizeDefaultsTo20(t *testing.T) {
	// Property: Icon{Size:0} must default to 20 (regression guard — the
	// existing ==0 path must still work after widening to <=0).
	got := renderViewFragment(t, view.Icon{Name: "check", Size: 0})
	if !strings.Contains(got, `width="20"`) || !strings.Contains(got, `height="20"`) {
		t.Errorf("#2831 regression: zero size must default to 20\n got: %s", got)
	}
}

func TestIconPositiveSizeRespected(t *testing.T) {
	// Property: Icon{Size:32} must emit width="32" height="32" —
	// positive explicit sizes must not be overridden.
	got := renderViewFragment(t, view.Icon{Name: "check", Size: 32})
	if !strings.Contains(got, `width="32"`) || !strings.Contains(got, `height="32"`) {
		t.Errorf("#2831 regression: explicit size 32 not respected\n got: %s", got)
	}
}

// Regression teeth for the row-action baseline stagger; an earlier fix only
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

// TestForm_SpaceY0_DisplacesDefaultSpaceY4 pins the end-to-end mechanism the
// row-action fix depends on: a view.Form whose Class carries "space-y-0" (the
// same shape deleteControlForm now emits) must render WITHOUT the default
// "space-y-4" token — TailwindMergeClass treats space-y-0/space-y-4 as the
// same conflict group ("space-y"), so the caller's override wins.
func TestForm_SpaceY0_DisplacesDefaultSpaceY4(t *testing.T) {
	got := renderViewFragment(t, view.Form{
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
	got := renderViewFragment(t, view.Form{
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

func TestConformance(t *testing.T) {
	conformancetest.Run(t, htmltmpl.New())
}

func TestConformanceNegative(t *testing.T) {
	conformancetest.RunNegative(t, htmltmpl.New())
}

func TestRenderFragmentRejectsPage(t *testing.T) {
	r := htmltmpl.New()
	err := r.RenderFragment(context.Background(), &bytes.Buffer{}, view.Page{})
	if !errors.Is(err, view.ErrWrongRootKind) {
		t.Fatalf("got %v, want ErrWrongRootKind", err)
	}
}

func TestRenderPageRejectsFragment(t *testing.T) {
	r := htmltmpl.New()
	err := r.RenderPage(context.Background(), &bytes.Buffer{}, view.Fragment{})
	if !errors.Is(err, view.ErrWrongRootKind) {
		t.Fatalf("got %v, want ErrWrongRootKind", err)
	}
}

func TestUnsupportedNodeError(t *testing.T) {
	r := htmltmpl.New()
	err := r.RenderFragment(context.Background(), &bytes.Buffer{}, view.Section{Tag: "video"})
	if !errors.Is(err, view.ErrUnsupportedNode) {
		t.Fatalf("got %v, want ErrUnsupportedNode", err)
	}
}

// The LoadingState self-emitter regression tests moved to
// view/loadingstate (the LoadingState builder package) — LoadingState
// was demoted out of the IR in the IR-tier tidy-up (Phase 2).
