package htmltmpl_test

// Regression tests for issue #1839: renderField returned ErrUnsupportedNode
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

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/htmltmpl"
)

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
	// The bug (#1839): a Form/Field tree containing FieldRadio, FieldRange,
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
