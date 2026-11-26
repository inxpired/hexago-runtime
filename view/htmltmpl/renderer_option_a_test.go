package htmltmpl_test

// Regression tests for the Option A primitives landed in #394:
//
//   - Canvas, SVG, Select / SelectOption — new node types.
//   - Field.Type expansion — FieldDate / FieldMonth / FieldFile / FieldSelect.
//   - Button.Attrs + Section.Attrs — the Alpine / data-* / aria-* escape hatch.
//   - SectionTag expansion — ul / li / table / tr / td / th / tbody / thead /
//     tfoot / span.
//   - Class fields on Heading / Paragraph / List / Table.
//
// Conformance fixtures (view/conformance.go) pin happy-path bytes-out
// shape; this file pins the security-relevant edges (escaping in the attribute
// path, intentional passthrough in SVG.Markup), validation errors, optional-
// attribute negative branches, and writer-error propagation for the new
// render branches.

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
// Canvas
// -----------------------------------------------------------------------------

func TestCanvasMinimal(t *testing.T) {
	// Property: Canvas with only an ID emits <canvas id="..."></canvas>.
	// Width/Height are optional — zero values must skip the attribute,
	// not emit `width="0"` (which would force a 0-pixel canvas the
	// browser collapses).
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Canvas{ID: "rev"}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, `<canvas id="rev"></canvas>`) {
		t.Fatalf("missing minimal canvas\n got: %s", got)
	}
	for _, unwanted := range []string{`width=`, `height=`, `class=`, `hx-`} {
		if strings.Contains(got, unwanted) {
			t.Errorf("unexpected %q in minimal canvas\n got: %s", unwanted, got)
		}
	}
}

func TestCanvasFull(t *testing.T) {
	// Property: every optional field renders when set.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Canvas{
		ID:       "rev",
		Class:    "h-64 w-full",
		Width:    600,
		Height:   200,
		Behavior: view.HTMXBehavior{Get: "/data"},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	for _, want := range []string{
		`id="rev"`,
		`class="h-64 w-full"`,
		`width="600"`,
		`height="200"`,
		`hx-get="/data"`,
		`</canvas>`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q\n got: %s", want, got)
		}
	}
}

func TestCanvasEscapesAttacks(t *testing.T) {
	// Property: ID and Class are escaped for the double-quoted attr
	// context. Same break-out attempt as Stylesheet.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Canvas{
		ID:    `x" onerror="alert(1)`,
		Class: `<script>`,
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if strings.Contains(got, `onerror="alert(1)`) {
		t.Errorf("attribute break-out leaked through ID\n got: %s", got)
	}
	if strings.Contains(got, `<script>`) {
		t.Errorf("class leaked unescaped\n got: %s", got)
	}
	for _, want := range []string{`&#34;`, `&lt;`} {
		if !strings.Contains(got, want) {
			t.Errorf("expected escaped %q in output\n got: %s", want, got)
		}
	}
}

func TestCanvasOmitsZeroDimensions(t *testing.T) {
	// Property: Width=0 / Height=0 skip emission. Negative values are
	// also skipped (the > 0 guard). This pins both halves of the
	// renderer's `if c.Width > 0` branch.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Canvas{
		ID:     "x",
		Width:  -1,
		Height: 0,
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if strings.Contains(got, `width=`) || strings.Contains(got, `height=`) {
		t.Errorf("unexpected width/height attr on zero/negative\n got: %s", got)
	}
}

func TestCanvasOmitsEmptyOptionals(t *testing.T) {
	// Property: empty Class / empty ID do not emit attributes.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Canvas{}); err != nil {
		t.Fatalf("render: %v", err)
	}
	if buf.String() != "<canvas></canvas>" {
		t.Fatalf("got %q want <canvas></canvas>", buf.String())
	}
}

// -----------------------------------------------------------------------------
// SVG
// -----------------------------------------------------------------------------

func TestSVGPassthrough(t *testing.T) {
	// Property: SVG.Markup is written verbatim inside the <svg> wrapper,
	// no escaping. Same security model as RawHTML.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.SVG{
		Class:  "w-4 h-4",
		Markup: `<path d="M3 12h18"/><circle cx="5" cy="5" r="4"/>`,
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	want := `<svg class="w-4 h-4"><path d="M3 12h18"/><circle cx="5" cy="5" r="4"/></svg>`
	if !strings.Contains(buf.String(), want) {
		t.Fatalf("missing %q\n got: %s", want, buf.String())
	}
}

func TestSVGDoesNotEscapeMarkupIntentionally(t *testing.T) {
	// Property: SVG.Markup intentionally bypasses HTML escaping.
	// Mirrors TestRawHTMLDoesNotEscapeIntentionally — if a future
	// change adds escaping to Markup, this test catches the regression.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.SVG{
		Markup: `<script>alert(1)</script><path d="M0 0"/>`,
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	if !strings.Contains(buf.String(), `<script>alert(1)</script>`) {
		t.Fatalf("SVG.Markup unexpectedly escaped\n got: %s", buf.String())
	}
}

func TestSVGEscapesClassAttribute(t *testing.T) {
	// Property: SVG.Class IS escaped for the double-quoted attribute
	// context (only Markup is the unescaped path).
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.SVG{
		Class:  `x" onload="alert(1)`,
		Markup: `<path d="M0 0"/>`,
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if strings.Contains(got, `onload="alert(1)`) {
		t.Errorf("attribute break-out leaked through Class\n got: %s", got)
	}
	if !strings.Contains(got, `&#34;`) {
		t.Errorf("expected escaped quote in class\n got: %s", got)
	}
}

func TestSVGEmptyMarkup(t *testing.T) {
	// Property: SVG with no Markup still emits a well-formed empty
	// <svg></svg>. Degenerate but should not panic.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.SVG{}); err != nil {
		t.Fatalf("render: %v", err)
	}
	if buf.String() != "<svg></svg>" {
		t.Fatalf("got %q want <svg></svg>", buf.String())
	}
}

func TestSVGOmitsEmptyClass(t *testing.T) {
	// Property: empty Class skips the class attribute.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.SVG{Markup: `<path/>`}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if strings.Contains(got, `class=`) {
		t.Errorf("unexpected class attribute\n got: %s", got)
	}
	if !strings.Contains(got, `<svg><path/></svg>`) {
		t.Errorf("missing well-formed svg\n got: %s", got)
	}
}

// -----------------------------------------------------------------------------
// Select + SelectOption
// -----------------------------------------------------------------------------

func TestSelectMinimal(t *testing.T) {
	// Property: Select with Name + one Option emits the standard markup.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Select{
		Name: "tier",
		Options: []view.SelectOption{
			{Value: "gold", Label: "Gold"},
		},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	// Renderer composes defaultFieldSelectClass on the standalone view.Select
	// node too — assert structural shape (name + options) rather than verbatim.
	if !strings.Contains(buf.String(), `<select name="tier"`) {
		t.Fatalf("missing select open\n got: %s", buf.String())
	}
	if !strings.Contains(buf.String(), `><option value="gold">Gold</option></select>`) {
		t.Fatalf("missing options close\n got: %s", buf.String())
	}
}

func TestSelectMarksSelectedOption(t *testing.T) {
	// Property: option whose Value equals Select.Selected gets the
	// `selected` attribute; others do not.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Select{
		Name: "status",
		Options: []view.SelectOption{
			{Value: "all", Label: "All"},
			{Value: "paid", Label: "Paid"},
			{Value: "rejected", Label: "Rejected"},
		},
		Selected: "paid",
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	for _, want := range []string{
		`<option value="all">All</option>`,
		`<option value="paid" selected>Paid</option>`,
		`<option value="rejected">Rejected</option>`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q\n got: %s", want, got)
		}
	}
}

func TestSelectWithHTMX(t *testing.T) {
	// Property: HTMX attrs render on the <select> element, in the
	// renderer's stable order.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Select{
		Name:  "filter",
		Class: "form-select",
		Behavior: view.HTMXBehavior{
			Get:    "/list",
			Target: "#out",
			Swap:   "innerHTML",
		},
		Options: []view.SelectOption{
			{Value: "x", Label: "X"},
		},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	for _, want := range []string{
		`<select`,
		`name="filter"`,
		`form-select`, // user's class composed with the renderer's defaultFieldSelectClass
		`hx-get="/list"`,
		`hx-target="#out"`,
		`hx-swap="innerHTML"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q\n got: %s", want, got)
		}
	}
}

func TestSelectEscapesAttacks(t *testing.T) {
	// Property: Name/Class/Selected and every Option.Value/Option.Label
	// are escaped. SVG.Markup is the ONLY unescaped path; everything
	// else funnels through writeAttr or template.HTMLEscapeString.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Select{
		Name:     `x" onfocus="alert(1)`,
		Class:    `<script>`,
		Selected: `evil"`,
		Options: []view.SelectOption{
			{Value: `evil"`, Label: `<script>alert(1)</script>`},
		},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if strings.Contains(got, `onfocus="alert(1)`) {
		t.Errorf("name break-out leaked through\n got: %s", got)
	}
	if strings.Contains(got, `<script>alert(1)</script>`) {
		t.Errorf("option label leaked unescaped\n got: %s", got)
	}
}

func TestSelectEmptyOptionsEmitsBareSelect(t *testing.T) {
	// Property: Select with no Options still emits a well-formed
	// (empty) <select></select>. Degenerate but should not panic.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Select{Name: "n"}); err != nil {
		t.Fatalf("render: %v", err)
	}
	if !strings.Contains(buf.String(), `<select name="n"`) || !strings.Contains(buf.String(), `></select>`) {
		t.Fatalf("missing empty select\n got: %s", buf.String())
	}
}

func TestSelectOmitsEmptyName(t *testing.T) {
	// Property: empty Name skips the name attribute (rather than
	// emitting `name=""` which would post the field as an empty key).
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Select{}); err != nil {
		t.Fatalf("render: %v", err)
	}
	if strings.Contains(buf.String(), `name=`) {
		t.Errorf("unexpected name attr\n got: %s", buf.String())
	}
}

// -----------------------------------------------------------------------------
// Field.Type expansion — date / month / file / select
// -----------------------------------------------------------------------------

func TestRenderFieldDate(t *testing.T) {
	// Property: FieldDate emits type="date" and supports Value
	// (ISO-8601 yyyy-mm-dd). Required + Placeholder must also work.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:        "starts",
		Label:       "Starts",
		Type:        view.FieldDate,
		Value:       "2026-05-04",
		Placeholder: "yyyy-mm-dd",
		Required:    true,
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	for _, want := range []string{
		`type="date"`,
		`name="starts"`,
		`value="2026-05-04"`,
		`placeholder="yyyy-mm-dd"`,
		` required`,
		`<span class="field-label block text-sm font-medium text-zinc-700 dark:text-zinc-300">Starts<span aria-hidden="true" class="ml-0.5 text-red-500">*</span>`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q\n got: %s", want, got)
		}
	}
}

func TestRenderFieldMonth(t *testing.T) {
	// Property: FieldMonth emits type="month" — distinct from date,
	// browsers render a month-picker for it.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:  "period",
		Label: "Period",
		Type:  view.FieldMonth,
		Value: "2026-05",
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, `type="month"`) {
		t.Errorf("missing type=month\n got: %s", got)
	}
	if !strings.Contains(got, `value="2026-05"`) {
		t.Errorf("missing value\n got: %s", got)
	}
}

func TestRenderFieldFile(t *testing.T) {
	// Property: FieldFile emits type="file" with NO value attribute
	// (file paths don't roundtrip per browser security model). Required
	// flag must still propagate.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:     "avatar",
		Label:    "Avatar",
		Type:     view.FieldFile,
		Value:    "ignored",
		Required: true,
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	for _, want := range []string{
		`type="file"`,
		`name="avatar"`,
		` required`,
		`<span class="field-label block text-sm font-medium text-zinc-700 dark:text-zinc-300">Avatar<span aria-hidden="true" class="ml-0.5 text-red-500">*</span>`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q\n got: %s", want, got)
		}
	}
	if strings.Contains(got, `value=`) {
		t.Errorf("file input must not emit value attribute\n got: %s", got)
	}
}

func TestRenderFieldFileOmitsRequired(t *testing.T) {
	// Property: Required=false on a file input skips the attribute.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:  "f",
		Label: "F",
		Type:  view.FieldFile,
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	if strings.Contains(buf.String(), ` required`) {
		t.Errorf("unexpected required\n got: %s", buf.String())
	}
}

func TestRenderFieldSelect(t *testing.T) {
	// Property: FieldSelect emits a <select> wrapped in a label, with
	// the Field.Value matching SelectOption.Value getting `selected`.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:  "tier",
		Label: "Tier",
		Type:  view.FieldSelect,
		Value: "gold",
		Options: []view.SelectOption{
			{Value: "silver", Label: "Silver"},
			{Value: "gold", Label: "Gold"},
		},
		Required: true,
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	for _, want := range []string{
		`<span class="field-label block text-sm font-medium text-zinc-700 dark:text-zinc-300">Tier<span aria-hidden="true" class="ml-0.5 text-red-500">*</span>`,
		// required HTML attribute followed by class; aria-required appears after class
		`required class="field-select ` + htmltmpl.DefaultFieldSelectClass + `" aria-required="true"`,
		`<option value="silver">Silver</option>`,
		`<option value="gold" selected>Gold</option>`,
		`</select>`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q\n got: %s", want, got)
		}
	}
}

func TestRenderFieldSelectEmptyOptions(t *testing.T) {
	// Property: FieldSelect with no Options renders an empty <select>.
	// Degenerate; no panic.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:  "tier",
		Label: "Tier",
		Type:  view.FieldSelect,
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	want := `<select name="tier" class="field-select ` + htmltmpl.DefaultFieldSelectClass + `"></select>`
	if !strings.Contains(buf.String(), want) {
		t.Fatalf("missing empty select\n got: %s", buf.String())
	}
}

// -----------------------------------------------------------------------------
// Button.Attrs + Section.Attrs — Alpine / data-* / aria-* escape hatch
// -----------------------------------------------------------------------------

func TestButtonWithAttrs(t *testing.T) {
	// Property: Button.Attrs entries render as ` key="value"` after
	// the standard attributes. Keys emit in alphabetical order so
	// fixture diffs are stable.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Button{
		Label: "Toggle",
		Kind:  view.ButtonAction,
		Attrs: map[string]string{
			"@click":     "open=!open",
			"x-data":     "{open:false}",
			"data-id":    "42",
			"aria-label": "Toggle sidebar",
		},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	for _, want := range []string{
		`@click="open=!open"`,
		`x-data="{open:false}"`,
		`data-id="42"`,
		`aria-label="Toggle sidebar"`,
		`type="button"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q\n got: %s", want, got)
		}
	}
	// Stable key order: alphabetical. `@` < `a` < `d` < `x` in ASCII.
	order := []string{"@click", "aria-label", "data-id", "x-data"}
	last := -1
	for _, attr := range order {
		idx := strings.Index(got, attr+"=")
		if idx < 0 {
			t.Fatalf("%s missing\n got: %s", attr, got)
		}
		if idx <= last {
			t.Fatalf("%s out of order at idx=%d, last=%d\n got: %s", attr, idx, last, got)
		}
		last = idx
	}
}

func TestButtonAttrsValueEscaping(t *testing.T) {
	// Property: Attrs values are HTML-escaped for the double-quoted
	// attribute context. Keys are NOT escaped (caller's responsibility
	// to choose valid attribute names) — that's documented on the
	// Button godoc.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Button{
		Label: "X",
		Kind:  view.ButtonAction,
		Attrs: map[string]string{
			"@click": `alert("&xss")`,
		},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if strings.Contains(got, `"&xss"`) {
		t.Errorf("attr value not escaped\n got: %s", got)
	}
	for _, want := range []string{`&#34;`, `&amp;`} {
		if !strings.Contains(got, want) {
			t.Errorf("expected escaped %q\n got: %s", want, got)
		}
	}
}

func TestButtonAttrsNilOmitsEmission(t *testing.T) {
	// Property: nil/empty Attrs is a no-op — no extra attributes
	// beyond the Tier-2 default class. Pins writeExtraAttrs's len==0
	// short-circuit; with the design-language refresh, the class
	// attribute always carries the per-kind default (submit → primary
	// palette CTA shape).
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Button{
		Label: "x",
		Kind:  view.ButtonSubmit,
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	want := `<button type="submit" class="btn btn-primary ` + htmltmpl.DefaultButtonSubmitClass + `">x</button>`
	if buf.String() != want {
		t.Fatalf("got %q want %q", buf.String(), want)
	}
}

func TestSectionWithAttrs(t *testing.T) {
	// Property: Section.Attrs entries render after the standard
	// attributes (class, id), in alphabetical key order.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Section{
		Tag:   view.SectionDiv,
		Class: "panel",
		ID:    "p1",
		Attrs: map[string]string{
			"x-data":     "{open:false}",
			"aria-label": "Filters",
		},
		Children: []view.Node{view.Text{Value: "x"}},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	for _, want := range []string{
		`<div`,
		`class="panel"`,
		`id="p1"`,
		`aria-label="Filters"`,
		`x-data="{open:false}"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q\n got: %s", want, got)
		}
	}
	// Standard attrs (class, id) come BEFORE Attrs.
	classIdx := strings.Index(got, `class=`)
	ariaIdx := strings.Index(got, `aria-label=`)
	if classIdx > ariaIdx {
		t.Errorf("Attrs leaked before standard attrs\n got: %s", got)
	}
}

// -----------------------------------------------------------------------------
// SectionTag expansion — semantic ul/ol/li/table/tr/td/th/tbody/thead/tfoot/span
// -----------------------------------------------------------------------------

func TestSectionTagExpansion(t *testing.T) {
	// Property: each newly-allowed SectionTag renders as the
	// corresponding HTML element.
	cases := []struct {
		tag  view.SectionTag
		want string
	}{
		{view.SectionUl, "<ul"},
		{view.SectionOl, "<ol"},
		{view.SectionLi, "<li"},
		{view.SectionTable, "<table"},
		{view.SectionTr, "<tr"},
		{view.SectionTd, "<td"},
		{view.SectionTh, "<th"},
		{view.SectionTbody, "<tbody"},
		{view.SectionThead, "<thead"},
		{view.SectionTfoot, "<tfoot"},
		{view.SectionSpan, "<span"},
		{view.SectionFigure, "<figure"},
		{view.SectionFigcaption, "<figcaption"},
	}
	for _, tc := range cases {
		var buf bytes.Buffer
		if err := renderFragmentVia(t, &buf, view.Section{
			Tag:      tc.tag,
			Children: []view.Node{view.Text{Value: "x"}},
		}); err != nil {
			t.Fatalf("tag=%s: render: %v", tc.tag, err)
		}
		got := buf.String()
		if !strings.Contains(got, tc.want) {
			t.Errorf("tag=%s missing %q\n got: %s", tc.tag, tc.want, got)
		}
	}
}

func TestSectionTagRejectsUnknownStillFails(t *testing.T) {
	// Property: an unknown SectionTag is still rejected with
	// ErrUnsupportedNode. The whitelist expansion didn't widen to
	// "any string".
	err := renderFragmentVia(t, &bytes.Buffer{}, view.Section{Tag: "video"})
	if !errors.Is(err, view.ErrUnsupportedNode) {
		t.Fatalf("got %v, want ErrUnsupportedNode", err)
	}
}

// -----------------------------------------------------------------------------
// Class fields on Heading / Paragraph / List / Table
// -----------------------------------------------------------------------------

func TestHeadingClass(t *testing.T) {
	// Property: Heading emits class="..." when set; empty Class skips
	// the attribute entirely (no extra whitespace).
	var withClass bytes.Buffer
	if err := renderFragmentVia(t, &withClass, view.Heading{
		Level: 2, Text: "Hi", Class: "text-xl font-bold",
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	if !strings.Contains(withClass.String(), `<h2 class="text-xl font-bold">Hi</h2>`) {
		t.Fatalf("missing class\n got: %s", withClass.String())
	}

	var noClass bytes.Buffer
	if err := renderFragmentVia(t, &noClass, view.Heading{Level: 2, Text: "Hi"}); err != nil {
		t.Fatalf("render: %v", err)
	}
	if noClass.String() != "<h2>Hi</h2>" {
		t.Fatalf("backward-compat regressed\n got: %q", noClass.String())
	}
}

func TestParagraphClass(t *testing.T) {
	// Property: Paragraph emits class="..." when set; empty stays
	// backward-compat.
	var withClass bytes.Buffer
	if err := renderFragmentVia(t, &withClass, view.Paragraph{
		Class:    "muted",
		Children: []view.Node{view.Text{Value: "x"}},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	if !strings.Contains(withClass.String(), `<p class="muted">x</p>`) {
		t.Fatalf("missing class\n got: %s", withClass.String())
	}

	var noClass bytes.Buffer
	if err := renderFragmentVia(t, &noClass, view.Paragraph{
		Children: []view.Node{view.Text{Value: "x"}},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	if noClass.String() != "<p>x</p>" {
		t.Fatalf("backward-compat regressed\n got: %q", noClass.String())
	}
}

func TestListClass(t *testing.T) {
	// Property: List emits class="..." on the wrapping ul/ol when set.
	var ul bytes.Buffer
	if err := renderFragmentVia(t, &ul, view.List{
		Class: "menu",
		Items: []view.Node{view.Text{Value: "a"}},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	if !strings.Contains(ul.String(), `<ul class="entity-list menu">`) {
		t.Fatalf("missing class on ul\n got: %s", ul.String())
	}

	var ol bytes.Buffer
	if err := renderFragmentVia(t, &ol, view.List{
		Ordered: true, Class: "ranked",
		Items: []view.Node{view.Text{Value: "a"}},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	if !strings.Contains(ol.String(), `<ol class="entity-list ranked">`) {
		t.Fatalf("missing class on ol\n got: %s", ol.String())
	}

	// Backward-compat: empty Class -> no class attr.
	var noClass bytes.Buffer
	if err := renderFragmentVia(t, &noClass, view.List{
		Items: []view.Node{view.Text{Value: "a"}},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	if !strings.HasPrefix(noClass.String(), `<ul class="entity-list">`) {
		t.Fatalf("expected entity-list hook even with empty Class\n got: %s", noClass.String())
	}
}

func TestTableHeaderNodes_OverridesColumns(t *testing.T) {
	// Property: when HeaderNodes is non-empty, the renderer emits the
	// rendered child node inside each <th> instead of the escaped
	// Columns label. Enables sortable header links (and any other rich
	// header content) without touching every Table call site.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Table{
		HeaderNodes: []view.Node{
			view.Link{Href: "/x?sort=name", Label: "Name ↑"},
			view.Link{Href: "/x?sort=date", Label: "Date ↕"},
		},
		Rows: [][]view.Node{{view.Text{Value: "alice"}, view.Text{Value: "2026-05-09"}}},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	// Issue #625: bare Link renders without a class attribute.
	// #1016: every <th> carries scope="col" for WCAG 1.3.1 header
	// association.
	wantFirst := `<th scope="col"><a href="/x?sort=name">Name ↑</a></th>`
	wantSecond := `<th scope="col"><a href="/x?sort=date">Date ↕</a></th>`
	if !strings.Contains(got, wantFirst) {
		t.Fatalf("expected first <th> to contain the link node, got: %s", got)
	}
	if !strings.Contains(got, wantSecond) {
		t.Fatalf("expected second <th> to contain the link node, got: %s", got)
	}
}

func TestTableHeaderNodes_RowLengthValidatedAgainstHeaderNodes(t *testing.T) {
	// Property: when HeaderNodes is set, len(HeaderNodes) is the
	// authoritative column count (NOT len(Columns)). A 2-cell row
	// against 2 HeaderNodes + 0 Columns must validate, while a 1-cell
	// row against 2 HeaderNodes must error.
	ok := view.Table{
		HeaderNodes: []view.Node{view.Text{Value: "a"}, view.Text{Value: "b"}},
		Rows:        [][]view.Node{{view.Text{Value: "1"}, view.Text{Value: "2"}}},
	}
	if err := renderFragmentVia(t, &bytes.Buffer{}, ok); err != nil {
		t.Fatalf("len(row)==len(HeaderNodes) must validate, got: %v", err)
	}
	bad := view.Table{
		HeaderNodes: []view.Node{view.Text{Value: "a"}, view.Text{Value: "b"}},
		Rows:        [][]view.Node{{view.Text{Value: "1"}}},
	}
	if err := renderFragmentVia(t, &bytes.Buffer{}, bad); err == nil {
		t.Fatalf("expected error for 1-cell row against 2 HeaderNodes")
	}
}

func TestTableHeaderNodes_FallsBackToColumnsWhenNil(t *testing.T) {
	// Property: HeaderNodes nil/empty → Columns is used as before.
	// Pure back-compat assertion so existing call sites keep working.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Table{
		Columns: []string{"OnlyColumn"},
		Rows:    [][]view.Node{{view.Text{Value: "x"}}},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	if !strings.Contains(buf.String(), `<th scope="col">OnlyColumn</th>`) {
		t.Fatalf("Columns fallback regressed, got: %s", buf.String())
	}
}

func TestTableClass(t *testing.T) {
	// Property: Table emits class="..." on the wrapping <table>; the
	// renderer composes its Tier-2 default with the consumer's Class
	// via TailwindMergeClass. Empty consumer Class falls back to the
	// default alone.
	var withClass bytes.Buffer
	if err := renderFragmentVia(t, &withClass, view.Table{
		Class:   "data",
		Columns: []string{"A"},
		Rows:    [][]view.Node{{view.Text{Value: "1"}}},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	wantWith := `<table class="entity-table ` + htmltmpl.DefaultTableClass + ` data">`
	if !strings.Contains(withClass.String(), wantWith) {
		t.Fatalf("missing class %q\n got: %s", wantWith, withClass.String())
	}

	var noClass bytes.Buffer
	if err := renderFragmentVia(t, &noClass, view.Table{
		Columns: []string{"A"},
		Rows:    [][]view.Node{{view.Text{Value: "1"}}},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	wantWithout := `<table class="entity-table ` + htmltmpl.DefaultTableClass + `">`
	if !strings.HasPrefix(noClass.String(), wantWithout) {
		t.Fatalf("default-only output regressed\n got: %s", noClass.String())
	}
}

func TestClassFieldEscapesAttacks(t *testing.T) {
	// Property: Class fields on Heading/Paragraph/List/Table are HTML-
	// escaped (they go through writeAttr). Attribute break-out in any
	// of them must be neutralized.
	cases := []struct {
		name string
		node view.Node
	}{
		{"Heading", view.Heading{Level: 1, Text: "x", Class: `x" onclick="alert(1)`}},
		{"Paragraph", view.Paragraph{Class: `x" onclick="alert(1)`, Children: []view.Node{view.Text{Value: "x"}}}},
		{"List", view.List{Class: `x" onclick="alert(1)`, Items: []view.Node{view.Text{Value: "x"}}}},
		{"Table", view.Table{Class: `x" onclick="alert(1)`, Columns: []string{"A"}, Rows: [][]view.Node{{view.Text{Value: "1"}}}}},
	}
	for _, tc := range cases {
		var buf bytes.Buffer
		if err := renderFragmentVia(t, &buf, tc.node); err != nil {
			t.Fatalf("%s: render: %v", tc.name, err)
		}
		if strings.Contains(buf.String(), `onclick="alert(1)`) {
			t.Errorf("%s: attribute break-out leaked\n got: %s", tc.name, buf.String())
		}
		if !strings.Contains(buf.String(), `&#34;`) {
			t.Errorf("%s: expected escaped quote\n got: %s", tc.name, buf.String())
		}
	}
}

// -----------------------------------------------------------------------------
// Head dispatch rejects new body-only nodes
// -----------------------------------------------------------------------------

func TestHeadRejectsCanvasSVGSelect(t *testing.T) {
	// Property: Canvas / SVG / Select are body-level only. Putting any
	// of them in Page.Head returns a wrapped ErrUnsupportedNode. Same
	// shape as Stylesheet/Meta head-only enforcement (but inverse —
	// these are body-only).
	cases := []view.Node{
		view.Canvas{ID: "c"},
		view.SVG{Markup: `<path/>`},
		view.Select{Name: "n"},
	}
	for _, n := range cases {
		err := htmltmpl.New().RenderPage(context.Background(), &bytes.Buffer{}, view.Page{
			Title: "T",
			Head:  []view.Node{n},
		})
		if !errors.Is(err, view.ErrUnsupportedNode) {
			t.Errorf("%T in Head: got %v, want ErrUnsupportedNode", n, err)
		}
	}
}

// -----------------------------------------------------------------------------
// Writer-error propagation for the new render branches
// -----------------------------------------------------------------------------

func TestWriterFailurePropagation_Canvas(t *testing.T) {
	c := view.Canvas{
		ID:       "rev",
		Class:    "h-64",
		Width:    600,
		Height:   200,
		Behavior: view.HTMXBehavior{Get: "/d"},
	}
	tripped := false
	for i := range 16 {
		fw := &failingWriter{failAt: i}
		err := renderFragmentVia(t, fw, c)
		if err == nil {
			continue
		}
		if !errors.Is(err, errBoom) {
			t.Fatalf("failAt=%d: got %v, want errBoom", i, err)
		}
		if fw.Tripped() {
			tripped = true
		}
	}
	if !tripped {
		t.Fatalf("no failAt value in [0, %d) ever observed errBoom — loop bound too small to exercise the write path (#4390)", 16)
	}
}

func TestWriterFailurePropagation_SVG(t *testing.T) {
	s := view.SVG{
		Class:  "icon",
		Markup: `<path d="M0 0"/>`,
	}
	tripped := false
	for i := range 8 {
		fw := &failingWriter{failAt: i}
		err := renderFragmentVia(t, fw, s)
		if err == nil {
			continue
		}
		if !errors.Is(err, errBoom) {
			t.Fatalf("failAt=%d: got %v, want errBoom", i, err)
		}
		if fw.Tripped() {
			tripped = true
		}
	}
	if !tripped {
		t.Fatalf("no failAt value in [0, %d) ever observed errBoom — loop bound too small to exercise the write path (#4390)", 8)
	}
}

func TestWriterFailurePropagation_Select(t *testing.T) {
	s := view.Select{
		Name:     "n",
		Class:    "c",
		Behavior: view.HTMXBehavior{Get: "/g"},
		Options: []view.SelectOption{
			{Value: "a", Label: "A"},
			{Value: "b", Label: "B"},
		},
		Selected: "a",
	}
	tripped := false
	for i := range 24 {
		fw := &failingWriter{failAt: i}
		err := renderFragmentVia(t, fw, s)
		if err == nil {
			continue
		}
		if !errors.Is(err, errBoom) {
			t.Fatalf("failAt=%d: got %v, want errBoom", i, err)
		}
		if fw.Tripped() {
			tripped = true
		}
	}
	if !tripped {
		t.Fatalf("no failAt value in [0, %d) ever observed errBoom — loop bound too small to exercise the write path (#4390)", 24)
	}
}

func TestWriterFailurePropagation_FieldDate(t *testing.T) {
	f := view.Field{
		Name: "d", Label: "D", Type: view.FieldDate, Value: "2026-05-04",
		Placeholder: "p", Required: true,
	}
	tripped := false
	for i := range 20 {
		fw := &failingWriter{failAt: i}
		err := renderFragmentVia(t, fw, f)
		if err == nil {
			continue
		}
		if !errors.Is(err, errBoom) {
			t.Fatalf("failAt=%d: got %v, want errBoom", i, err)
		}
		if fw.Tripped() {
			tripped = true
		}
	}
	if !tripped {
		t.Fatalf("no failAt value in [0, %d) ever observed errBoom — loop bound too small to exercise the write path (#4390)", 20)
	}
}

func TestWriterFailurePropagation_FieldFile(t *testing.T) {
	f := view.Field{
		Name: "u", Label: "U", Type: view.FieldFile, Required: true,
	}
	tripped := false
	for i := range 14 {
		fw := &failingWriter{failAt: i}
		err := renderFragmentVia(t, fw, f)
		if err == nil {
			continue
		}
		if !errors.Is(err, errBoom) {
			t.Fatalf("failAt=%d: got %v, want errBoom", i, err)
		}
		if fw.Tripped() {
			tripped = true
		}
	}
	if !tripped {
		t.Fatalf("no failAt value in [0, %d) ever observed errBoom — loop bound too small to exercise the write path (#4390)", 14)
	}
}

func TestWriterFailurePropagation_FieldSelect(t *testing.T) {
	f := view.Field{
		Name: "t", Label: "T", Type: view.FieldSelect, Value: "a", Required: true,
		Options: []view.SelectOption{
			{Value: "a", Label: "A"},
			{Value: "b", Label: "B"},
		},
	}
	tripped := false
	for i := range 24 {
		fw := &failingWriter{failAt: i}
		err := renderFragmentVia(t, fw, f)
		if err == nil {
			continue
		}
		if !errors.Is(err, errBoom) {
			t.Fatalf("failAt=%d: got %v, want errBoom", i, err)
		}
		if fw.Tripped() {
			tripped = true
		}
	}
	if !tripped {
		t.Fatalf("no failAt value in [0, %d) ever observed errBoom — loop bound too small to exercise the write path (#4390)", 24)
	}
}

func TestWriterFailurePropagation_ButtonAttrs(t *testing.T) {
	b := view.Button{
		Kind:     view.ButtonAction,
		Label:    "x",
		Behavior: view.HTMXBehavior{Post: "/p"},
		Attrs: map[string]string{
			"@click":  "open=!open",
			"x-data":  "{open:false}",
			"data-id": "1",
		},
	}
	tripped := false
	for i := range 24 {
		fw := &failingWriter{failAt: i}
		err := renderFragmentVia(t, fw, b)
		if err == nil {
			continue
		}
		if !errors.Is(err, errBoom) {
			t.Fatalf("failAt=%d: got %v, want errBoom", i, err)
		}
		if fw.Tripped() {
			tripped = true
		}
	}
	if !tripped {
		t.Fatalf("no failAt value in [0, %d) ever observed errBoom — loop bound too small to exercise the write path (#4390)", 24)
	}
}

func TestWriterFailurePropagation_SectionAttrs(t *testing.T) {
	s := view.Section{
		Tag:   view.SectionDiv,
		Class: "c",
		ID:    "i",
		Attrs: map[string]string{
			"x-data":     "{open:false}",
			"aria-label": "X",
		},
		Children: []view.Node{view.Text{Value: "x"}},
	}
	tripped := false
	for i := range 24 {
		fw := &failingWriter{failAt: i}
		err := renderFragmentVia(t, fw, s)
		if err == nil {
			continue
		}
		if !errors.Is(err, errBoom) {
			t.Fatalf("failAt=%d: got %v, want errBoom", i, err)
		}
		if fw.Tripped() {
			tripped = true
		}
	}
	if !tripped {
		t.Fatalf("no failAt value in [0, %d) ever observed errBoom — loop bound too small to exercise the write path (#4390)", 24)
	}
}

func TestWriterFailurePropagation_HeadingClass(t *testing.T) {
	h := view.Heading{Level: 2, Text: "x", Class: "c"}
	tripped := false
	for i := range 8 {
		fw := &failingWriter{failAt: i}
		err := renderFragmentVia(t, fw, h)
		if err == nil {
			continue
		}
		if !errors.Is(err, errBoom) {
			t.Fatalf("failAt=%d: got %v, want errBoom", i, err)
		}
		if fw.Tripped() {
			tripped = true
		}
	}
	if !tripped {
		t.Fatalf("no failAt value in [0, %d) ever observed errBoom — loop bound too small to exercise the write path (#4390)", 8)
	}
}

func TestWriterFailurePropagation_ParagraphClass(t *testing.T) {
	p := view.Paragraph{Class: "muted", Children: []view.Node{view.Text{Value: "x"}}}
	tripped := false
	for i := range 8 {
		fw := &failingWriter{failAt: i}
		err := renderFragmentVia(t, fw, p)
		if err == nil {
			continue
		}
		if !errors.Is(err, errBoom) {
			t.Fatalf("failAt=%d: got %v, want errBoom", i, err)
		}
		if fw.Tripped() {
			tripped = true
		}
	}
	if !tripped {
		t.Fatalf("no failAt value in [0, %d) ever observed errBoom — loop bound too small to exercise the write path (#4390)", 8)
	}
}

func TestWriterFailurePropagation_ListClass(t *testing.T) {
	l := view.List{Ordered: true, Class: "ranked", Items: []view.Node{view.Text{Value: "x"}}}
	tripped := false
	for i := range 12 {
		fw := &failingWriter{failAt: i}
		err := renderFragmentVia(t, fw, l)
		if err == nil {
			continue
		}
		if !errors.Is(err, errBoom) {
			t.Fatalf("failAt=%d: got %v, want errBoom", i, err)
		}
		if fw.Tripped() {
			tripped = true
		}
	}
	if !tripped {
		t.Fatalf("no failAt value in [0, %d) ever observed errBoom — loop bound too small to exercise the write path (#4390)", 12)
	}
}

func TestWriterFailurePropagation_TableClass(t *testing.T) {
	tbl := view.Table{
		Class:   "data",
		Columns: []string{"A"},
		Rows:    [][]view.Node{{view.Text{Value: "1"}}},
	}
	tripped := false
	for i := range 16 {
		fw := &failingWriter{failAt: i}
		err := renderFragmentVia(t, fw, tbl)
		if err == nil {
			continue
		}
		if !errors.Is(err, errBoom) {
			t.Fatalf("failAt=%d: got %v, want errBoom", i, err)
		}
		if fw.Tripped() {
			tripped = true
		}
	}
	if !tripped {
		t.Fatalf("no failAt value in [0, %d) ever observed errBoom — loop bound too small to exercise the write path (#4390)", 16)
	}
}

// -----------------------------------------------------------------------------
// End-to-end integration: a realistic admin-portal dashboard page
// -----------------------------------------------------------------------------

func TestDashboardPageEndToEnd(t *testing.T) {
	// Property: a realistic dashboard page composing every Option A
	// primitive renders cleanly and contains all expected pieces in
	// the right positions. This is the integration test that replaces
	// the RawHTML workaround used in real-world template usage.
	var buf bytes.Buffer
	err := htmltmpl.New().RenderPage(context.Background(), &buf, view.Page{
		Title: "Dashboard",
		Head: []view.Node{
			view.Stylesheet{Href: "/assets/css/app.css"},
			view.Script{Src: "https://cdn.example.com/chart.js", Defer: true},
		},
		Body: []view.Node{
			// Sidebar nav with SVG icons.
			view.Section{Tag: view.SectionAside, Class: "sidebar", Children: []view.Node{
				view.Section{Tag: view.SectionUl, Children: []view.Node{
					view.Section{Tag: view.SectionLi, Children: []view.Node{
						view.SVG{Class: "icon", Markup: `<path d="M3 12h18"/>`},
						view.Link{Href: "/", Label: "Home"},
					}},
				}},
			}},
			// Main with chart canvas and filter dropdown.
			view.Section{Tag: view.SectionMain, Class: "content", Children: []view.Node{
				view.Heading{Level: 1, Text: "Revenue", Class: "text-2xl"},
				view.Select{
					Name:     "period",
					Class:    "form-select",
					Options:  []view.SelectOption{{Value: "monthly", Label: "Monthly"}, {Value: "yearly", Label: "Yearly"}},
					Selected: "monthly",
				},
				view.Canvas{ID: "rev", Class: "h-64", Width: 600, Height: 200},
				view.Script{Body: `new Chart(document.getElementById('rev'), {});`},
				// Status badge via Section span.
				view.Section{Tag: view.SectionSpan, Class: "badge", Children: []view.Node{view.Text{Value: "OK"}}},
				// Toggle button with Alpine.
				view.Button{
					Label: "Filter",
					Kind:  view.ButtonAction,
					Attrs: map[string]string{"@click": "open=!open"},
				},
			}},
		},
	})
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	wantFilterBtn := `<button type="button" class="btn btn-secondary ` + htmltmpl.DefaultButtonActionClass + `" @click="open=!open">Filter</button>`
	for _, want := range []string{
		`<link rel="stylesheet" href="/assets/css/app.css">`,
		`<script src="https://cdn.example.com/chart.js" defer></script>`,
		`<aside class="sidebar">`,
		`<svg class="icon"><path d="M3 12h18"/></svg>`,
		`<main class="content">`,
		`<h1 class="text-2xl">Revenue</h1>`,
		`<select name="period" class=`, // user's "form-select" merged into defaultFieldSelectClass
		`form-select"><option value="monthly" selected>Monthly</option>`,
		`<option value="monthly" selected>Monthly</option>`,
		`<canvas id="rev" class="h-64" width="600" height="200"></canvas>`,
		`<script>new Chart(document.getElementById('rev'), {});</script>`,
		`<span class="badge">OK</span>`,
		wantFilterBtn,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q\n got: %s", want, got)
		}
	}
}

// -----------------------------------------------------------------------------
// Button.Class — typed class field with Attrs["class"] composition (#449)
// -----------------------------------------------------------------------------

func TestButtonClassEmitsClassAttribute(t *testing.T) {
	// Property: Button.Class renders as `class="..."` on the <button>.
	// Mirrors the Class field on Link / Section / Form / Field. Empty
	// Class skips the attribute entirely (covered by the existing
	// TestButtonAttrsNilOmitsEmission).
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Button{
		Label: "Save",
		Kind:  view.ButtonSubmit,
		Class: "btn btn-primary",
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	want := `<button type="submit" class="btn btn-primary ` + htmltmpl.DefaultButtonSubmitClass + ` btn btn-primary">Save</button>`
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestButtonClassConcatenatesWithAttrsClass(t *testing.T) {
	// Property: when both Class and Attrs["class"] are set, the
	// renderer emits a single `class="..."` attribute concatenating
	// Class first, then Attrs["class"], with a single-space separator.
	// Keeps the typed field composable with the escape hatch (per the
	// Button godoc and issue #449).
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Button{
		Label: "Save",
		Kind:  view.ButtonSubmit,
		Class: "btn btn-primary",
		Attrs: map[string]string{"class": "ml-2"},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	want := `<button type="submit" class="btn btn-primary ` + htmltmpl.DefaultButtonSubmitClass + ` btn btn-primary ml-2">Save</button>`
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	// Defensive: the rendered output must contain exactly ONE class=
	// attribute. A double-emission would slip past substring asserts
	// like the one above only via byte-equality, but spell it out as
	// a separate property so a future change can't regress it under
	// looser assertions.
	if n := strings.Count(got, ` class="`); n != 1 {
		t.Fatalf("expected exactly 1 class= attr, got %d in %s", n, got)
	}
}

func TestButtonAttrsClassOnlyStillEmits(t *testing.T) {
	// Property: pre-#449 callers that style buttons via Attrs["class"]
	// alone (with empty Class) keep working — the renderer absorbs the
	// Attrs["class"] entry into the single `class="..."` attribute.
	// Pins the back-compat path so existing escape-hatch call sites
	// don't regress.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Button{
		Label: "Save",
		Kind:  view.ButtonSubmit,
		Attrs: map[string]string{"class": "btn btn-primary"},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	want := `<button type="submit" class="btn btn-primary ` + htmltmpl.DefaultButtonSubmitClass + ` btn btn-primary">Save</button>`
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestButtonClassWithOtherAttrsCoexist(t *testing.T) {
	// Property: the class extraction doesn't disturb other Attrs
	// entries — they still emit in alphabetical order after the
	// standard attributes (type, class, behavior).
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Button{
		Label: "Toggle",
		Kind:  view.ButtonAction,
		Class: "btn",
		Attrs: map[string]string{
			"class":      "ml-2",
			"@click":     "open=!open",
			"data-id":    "42",
			"aria-label": "Toggle sidebar",
		},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	for _, want := range []string{
		`type="button"`,
		// Default (ButtonAction) class merged with the consumer's
		// `btn` + Attrs["class"]="ml-2"; the consumer's tokens append
		// to the default (no group-key conflicts).
		`class="btn btn-secondary ` + htmltmpl.DefaultButtonActionClass + ` btn ml-2"`,
		`@click="open=!open"`,
		`aria-label="Toggle sidebar"`,
		`data-id="42"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q\n got: %s", want, got)
		}
	}
	// Exactly one class= attribute (no duplication from the Attrs
	// pass).
	if n := strings.Count(got, ` class="`); n != 1 {
		t.Fatalf("expected exactly 1 class= attr, got %d in %s", n, got)
	}
}

func TestButtonClassValueEscaped(t *testing.T) {
	// Property: Class values are HTML-escaped for the double-quoted
	// attribute context, matching every other class-emitting primitive.
	// Pins the writeAttrValue path against a future shortcut that
	// would write Class through io.WriteString directly.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Button{
		Label: "x",
		Kind:  view.ButtonAction,
		Class: `btn "primary"`,
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if strings.Contains(got, `"primary"`) {
		t.Errorf("class value not escaped\n got: %s", got)
	}
	if !strings.Contains(got, `&#34;primary&#34;`) {
		t.Errorf("expected escaped quote in class\n got: %s", got)
	}
}
