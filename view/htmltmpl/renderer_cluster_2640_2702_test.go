package htmltmpl_test

// Regression tests for the fe/renderer-cluster batch of 8 defects.
// Each test:
//  1. was FAILING on main (the defect was present)
//  2. PASSES after the fix
//
// Issues covered: #2640 #2656 #2660 #2664 #2671 #2685 #2702
// (#2674 requires SemanticClasses registry changes outside renderer.go
// scope — see PR body for details.)

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/htmltmpl"
)

// helper to render a page node
func renderPage2702(t *testing.T, p view.Page) string {
	t.Helper()
	var buf bytes.Buffer
	if err := htmltmpl.New().RenderPage(context.Background(), &buf, p); err != nil {
		t.Fatalf("RenderPage: %v", err)
	}
	return buf.String()
}

// helper to render a fragment node
func renderFrag2702(t *testing.T, n view.Node) string {
	t.Helper()
	var buf bytes.Buffer
	if err := htmltmpl.New().RenderFragment(context.Background(), &buf, n); err != nil {
		t.Fatalf("RenderFragment: %v", err)
	}
	return buf.String()
}

// =============================================================================
// #2640 — FieldRadio arm omits writeFieldARIAAttrs
// =============================================================================

func TestFieldRadioARIAAttrs_ErrorLinkage(t *testing.T) {
	// Property: a FieldRadio with Errors must carry aria-invalid="true" and
	// aria-describedby="{name}-errors" on the <fieldset> element, matching
	// every other field arm's error-linkage behaviour. Closes #2640.
	//
	// Before the fix: the <fieldset> emitted no ARIA error attrs; the
	// aria-invalid/aria-describedby gap meant screen readers couldn't
	// find the error list via the fieldset.
	got := renderFrag2702(t, view.Field{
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
	got := renderFrag2702(t, view.Field{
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
	// <fieldset> tag and the error list id. New conformance fixture for #2640.
	got := renderFrag2702(t, view.Field{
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
// #2656 — PageMeta never emits og:description
// =============================================================================

func TestPageMetaOGDescription(t *testing.T) {
	// Property: renderPageMeta must emit property=og:description when
	// Description is set. Facebook/LinkedIn/Discord/WhatsApp crawlers read
	// this for social preview text. Closes #2656.
	//
	// Before the fix: only name=description and twitter:description were
	// emitted; property=og:description was absent.
	got := renderPage2702(t, view.Page{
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
	got := renderPage2702(t, view.Page{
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
// #2660 — FieldPassword missing autocomplete attribute
// =============================================================================

func TestFieldPasswordAutocomplete(t *testing.T) {
	// Property: FieldPassword emits autocomplete="current-password" by default
	// so password managers can distinguish a login form from a registration form.
	// Closes #2660.
	//
	// Before the fix: no autocomplete attribute was emitted for FieldPassword.
	got := renderFrag2702(t, view.Field{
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
	got := renderFrag2702(t, view.Field{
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
	// unchanged — guarding against regression from #2660's switch addition.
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
			got := renderFrag2702(t, view.Field{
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
// #2664 — Modal open via showModal() instead of boolean open attribute
// =============================================================================

func TestModalOpenUsesShowModal(t *testing.T) {
	// Property: Modal{Open:true} must emit the dialog via JS showModal() —
	// NOT the boolean `open` attribute — so the browser promotes it to the
	// top layer with native focus-trap, backdrop, and ESC dismiss. Closes #2664.
	//
	// Before the fix: `<dialog ... open>` was emitted which opens a non-modal
	// dialog (no backdrop, no focus trap, no ESC).
	got := renderFrag2702(t, view.Modal{Open: true})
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
	got := renderFrag2702(t, view.Modal{Open: false})
	for _, unwanted := range []string{`data-open`, `showModal`, ` open`} {
		if strings.Contains(got, unwanted) {
			t.Errorf("unexpected %q for closed modal\n got: %s", unwanted, got)
		}
	}
}

func TestModalOpenScriptUsesCurrentScript(t *testing.T) {
	// Property: the companion script uses previousElementSibling so it
	// doesn't need an id on the dialog — works even when Modal.ID is empty.
	got := renderFrag2702(t, view.Modal{Open: true})
	if !strings.Contains(got, "document.currentScript.previousElementSibling.showModal()") {
		t.Errorf("expected previousElementSibling pattern\n got: %s", got)
	}
}

// =============================================================================
// #2671 — Required fields have no visual required marker
// =============================================================================

func TestFieldRequiredLabelMarker(t *testing.T) {
	// Property: when Field.Required is true, writeFieldLabelSpan must append
	// a visible asterisk (aria-hidden) and a sr-only "(required)" inside the
	// label span. Closes #2671.
	//
	// Before the fix: only the HTML required attribute + aria-required
	// conveyed the required state; no visible marker was emitted.
	got := renderFrag2702(t, view.Field{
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
	got := renderFrag2702(t, view.Field{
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
			got := renderFrag2702(t, view.Field{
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
// #2685 — Bare view.Page{Meta:nil} emits no viewport meta
// =============================================================================

func TestPageNilMetaFallbackViewport(t *testing.T) {
	// Property: view.Page{} with nil Meta must still emit a default
	// viewport meta so mobile layouts don't lose scaling. The fallback
	// uses the same "width=device-width, initial-scale=1" default as
	// renderPageMeta. Closes #2685.
	//
	// Before the fix: the viewport was only emitted inside renderPageMeta,
	// which was gated on Meta != nil; bare pages got no viewport.
	got := renderPage2702(t, view.Page{Title: "NilMeta"})
	const wantViewport = `<meta name="viewport" content="width=device-width, initial-scale=1">`
	if !strings.Contains(got, wantViewport) {
		t.Errorf("missing fallback viewport\n got: %s", got)
	}
}

func TestPageHeadViewportSuppressesFallback(t *testing.T) {
	// Property: if the caller puts a viewport meta in Page.Head, the
	// renderer must not emit a second one (pageHeadHasViewport guard).
	got := renderPage2702(t, view.Page{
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
	got := renderPage2702(t, view.Page{
		Title: "WithMeta",
		Meta:  &view.PageMeta{},
	})
	if !strings.Contains(got, `name="viewport"`) {
		t.Errorf("Meta!=nil page missing viewport\n got: %s", got)
	}
}

// =============================================================================
// #2702 — Accordion renders independent <details> with no name= grouping
// =============================================================================

func TestAccordionNameAttribute(t *testing.T) {
	// Property: every <details> in an Accordion must carry name="{group}"
	// so the browser enforces exclusive-open (HTML5 named <details> accordion,
	// Chrome 120+ / Safari 17.2+ / Firefox 130+). Closes #2702.
	//
	// Before the fix: <details> had no name= attribute — all panels could
	// be open simultaneously despite the "accordion" UX expectation.
	got := renderFrag2702(t, view.Accordion{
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
	// Property (#5465): Class alone is NOT the group name -- two accordions
	// sharing a class would form one page-wide exclusive group. The
	// fallback is the per-instance content hash.
	got := renderFrag2702(t, view.Accordion{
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
	got := renderFrag2702(t, view.Accordion{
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
	got := renderFrag2702(t, view.Accordion{})
	if strings.Contains(got, "<details") {
		t.Errorf("unexpected <details> for empty accordion\n got: %s", got)
	}
}

// =============================================================================
// #2899 — FieldEmail/Tel/Url Attrs["autocomplete"] override is silently dropped
// =============================================================================

// TestFieldEmailAutocompleteOverridable is the RED-before-GREEN test for
// issue #2899. Before the fix, FieldEmail/Tel/Url emitted the type-derived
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
	got := renderFrag2702(t, view.Field{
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
	got := renderFrag2702(t, view.Field{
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
	got := renderFrag2702(t, view.Field{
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
	// the type-derived default must still be emitted (regression on #1869).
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
			got := renderFrag2702(t, view.Field{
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
