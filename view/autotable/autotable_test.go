package autotable_test

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/autotable"
	"github.com/inxpired/hexago-runtime/view/htmltmpl"
)

type boolDateRow struct {
	Active bool   `json:"active"`
	Born   string `json:"born" view:"date"`
	Epoch  int64  `json:"epoch" view:"datetime"`
}

// TestRender_UntaggedBoolAndNonTimeDate pins the untagged-bool case: false renders "No" (not an
// em dash) and a date-tagged non-time field shows its own text.
func TestRender_UntaggedBoolAndNonTimeDate(t *testing.T) {
	t.Parallel()
	got := renderNode(t, autotable.Render([]boolDateRow{{true, "2026-01-02", 5}, {false, "2026-02-03", 6}}, autotable.Opts{}))
	for _, want := range []string{"<td>Yes</td>", "<td>No</td>", "<td>2026-01-02</td>", "<td>2026-02-03</td>", "<td>5</td>"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q\n%s", want, got)
		}
	}
	if strings.Contains(got, "<td>—</td>") || strings.Contains(got, "<td>true</td>") {
		t.Errorf("unexpected em dash / true\n%s", got)
	}
}

type ptrRow struct {
	Amount *int64     `json:"amount" view:"money,IDR"`
	Plain  *int64     `json:"plain"`
	When   *time.Time `json:"when" view:"date"`
	Label  *string    `json:"label" view:"badge"`
}

// TestRender_PointerCells pins the pointer-cell case: pointer-typed cells deref (non-nil) or
// show the empty display (nil) under every renderer, never a fake zero.
func TestRender_PointerCells(t *testing.T) {
	t.Parallel()
	amt, plain := int64(150000), int64(3)
	when := time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC)
	label := "paid"
	full := renderNode(t, autotable.Render([]ptrRow{{&amt, &plain, &when, &label}}, autotable.Opts{}))
	if strings.Contains(full, "Rp 0") || !strings.Contains(full, "150") || !strings.Contains(full, "<td>3</td>") {
		t.Errorf("non-nil pointers must deref\n%s", full)
	}
	nilRow := renderNode(t, autotable.Render([]ptrRow{{}}, autotable.Opts{}))
	if strings.Count(nilRow, "<td>—</td>") != 4 {
		t.Errorf("nil pointers must all be em dash, got\n%s", nilRow)
	}
}

// renderNode renders n via the htmltmpl renderer into a string so the
// assertions can inspect the emitted markup.
func renderNode(t *testing.T, n view.Node) string {
	t.Helper()
	if n == nil {
		t.Fatal("autotable.Render returned a nil view.Node")
		return "" // unreachable: t.Fatal halts; explicit for staticcheck SA5011
	}
	var buf bytes.Buffer
	if err := htmltmpl.New().RenderFragment(context.Background(), &buf, n); err != nil {
		t.Fatalf("RenderFragment: %v", err)
	}
	return buf.String()
}

// reportRow is a report element shape: a per-region row
// declared WITHOUT a spec element: block, so the generator never sees these
// fields — autotable derives the columns by reflection at runtime.
type reportRow struct {
	RegionName string `json:"region_name"`
	OrderCount int64  `json:"order_count"`
	RevenueIDR int64  `json:"revenue_idr" view:"money,IDR"`
	TierSlug   string `json:"tier_slug" view:"badge"`
}

// TestRender_RowsProducingAggregate is the core BUG 5 backstop: a
// rows-producing aggregate's slice renders a real TABLE — humanized headers
// derived from the row fields, one <tr> per row — instead of a discarded
// `_ = resp.Rows`.
func TestRender_RowsProducingAggregate(t *testing.T) {
	t.Parallel()
	rows := []reportRow{
		{RegionName: "North", OrderCount: 12, RevenueIDR: 1350000, TierSlug: "top_performer"},
		{RegionName: "South", OrderCount: 7, RevenueIDR: 640000, TierSlug: "new_region"},
	}
	got := renderNode(t, autotable.Render(rows, autotable.Opts{
		Class:     "sales-by-region-rows",
		AriaLabel: "Sales by region",
	}))

	// A real table wrapped in the chrome .table-wrapper styling, with the
	// caller's class + accessible name (WCAG 1.3.1) on the <table>.
	for _, want := range []string{
		`class="table-wrapper overflow-x-auto"`,
		`<table class="sales-by-region-rows"`,
		`aria-label="Sales by region"`,
		"<thead>", "<tbody>",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("rows table missing %q\n%s", want, got)
		}
	}
	// Humanized headers derived from the json-tag field names.
	for _, hdr := range []string{"Region Name", "Order Count", "Revenue Idr", "Tier Slug"} {
		if !strings.Contains(got, "<th>"+hdr+"</th>") {
			t.Errorf("missing humanized header %q\n%s", hdr, got)
		}
	}
	// One data row per element, values rendered.
	for _, cell := range []string{"North", "South", "<td>12</td>", "<td>7</td>"} {
		if !strings.Contains(got, cell) {
			t.Errorf("missing row cell %q\n%s", cell, got)
		}
	}
	// The view:"money,IDR" tag routes the revenue column through RenderMoney.
	if !strings.Contains(got, "Rp 1.350.000") {
		t.Errorf("money column did not render via RenderMoney (view:\"money,IDR\")\n%s", got)
	}
	// The view:"badge" tag humanizes the enum slug.
	if !strings.Contains(got, "Top Performer") {
		t.Errorf("badge column did not render via RenderBadge\n%s", got)
	}
}

// TestRender_EmptyRows_EmptyState pins that a nil/empty slice collapses to a
// proper empty-state card — never a bare blank grid (the "renders
// nothing" symptom).
func TestRender_EmptyRows_EmptyState(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		rows any
	}{
		{"nil typed slice", []reportRow(nil)},
		{"empty slice", []reportRow{}},
		{"nil pointer to slice", (*[]reportRow)(nil)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := renderNode(t, autotable.Render(tc.rows, autotable.Opts{
				EmptyTitle:       "No regions",
				EmptyDescription: "This report returned no regions.",
			}))
			if !strings.Contains(got, "empty-state-title") {
				t.Errorf("empty rows did not render an empty-state card\n%s", got)
			}
			if !strings.Contains(got, "No regions") {
				t.Errorf("empty-state used default copy instead of the Opts title\n%s", got)
			}
			if strings.Contains(got, "<thead>") {
				t.Errorf("empty rows rendered a table thead — expected only the empty state\n%s", got)
			}
		})
	}
}

// TestRender_EmptyRows_DefaultCopy pins the package-default empty copy when
// Opts leaves the empty-state strings unset.
func TestRender_EmptyRows_DefaultCopy(t *testing.T) {
	t.Parallel()
	got := renderNode(t, autotable.Render([]reportRow{}, autotable.Opts{}))
	if !strings.Contains(got, autotable.DefaultEmptyTitle) {
		t.Errorf("missing default empty title %q\n%s", autotable.DefaultEmptyTitle, got)
	}
	if !strings.Contains(got, autotable.DefaultEmptyDescription) {
		t.Errorf("missing default empty description\n%s", got)
	}
}

// TestRender_NonSliceArg_EmptyState pins the defensive path: a non-slice or
// non-struct-element argument renders the empty state rather than panicking.
func TestRender_NonSliceArg_EmptyState(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		arg  any
	}{
		{"nil interface", nil},
		{"scalar", 42},
		{"slice of scalars", []int{1, 2, 3}},
		{"struct with no exported fields", []struct{ x int }{{1}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := renderNode(t, autotable.Render(tc.arg, autotable.Opts{}))
			if !strings.Contains(got, "empty-state-title") {
				t.Errorf("non-renderable arg %v did not collapse to empty state\n%s", tc.arg, got)
			}
		})
	}
}

// TestRender_JSONDashSkipped pins that a `json:"-"` field is omitted from the
// derived columns.
func TestRender_JSONDashSkipped(t *testing.T) {
	t.Parallel()
	type row struct {
		Name   string `json:"name"`
		Secret string `json:"-"`
	}
	got := renderNode(t, autotable.Render([]row{{Name: "shown", Secret: "hidden"}}, autotable.Opts{}))
	if !strings.Contains(got, "<th>Name</th>") {
		t.Errorf("expected Name column\n%s", got)
	}
	if strings.Contains(got, "hidden") {
		t.Errorf("json:\"-\" field leaked into the table\n%s", got)
	}
}

// TestRender_DateAndPointerElem pins date-tag rendering and a slice-of-pointer
// element type (both hit reflection-deref paths).
func TestRender_DateAndPointerElem(t *testing.T) {
	t.Parallel()
	type row struct {
		Label string    `json:"label"`
		When  time.Time `json:"when" view:"date"`
	}
	when := time.Date(2026, 7, 20, 0, 0, 0, 0, time.UTC)
	got := renderNode(t, autotable.Render([]*row{{Label: "opening", When: when}}, autotable.Opts{}))
	if !strings.Contains(got, "opening") {
		t.Errorf("slice-of-pointer element did not render\n%s", got)
	}
	// RenderDateShort formats the time (exact locale format is viewrender's
	// concern; assert the year is present so we know the date rendered).
	if !strings.Contains(got, "2026") {
		t.Errorf("view:\"date\" column did not render the date\n%s", got)
	}
}

// TestRender_ViewTagRenderers exercises every `view:` renderer branch and the
// reflect-coercion edge cases (uint money, currency-less money, badge on a
// non-string, the RenderDate* family, bool, and a date tag on a non-time
// field) so the tag dispatch is fully covered.
func TestRender_ViewTagRenderers(t *testing.T) {
	t.Parallel()
	type row struct {
		PriceUSD  uint64    `json:"price_usd" view:"money,USD"` // uint → int64 coercion + money
		RawAmount int64     `json:"raw_amount" view:"money"`    // money with no currency → RenderInt64
		Kind      string    `json:"kind" view:"badge"`          // badge on a string
		Score     int64     `json:"score" view:"badge"`         // badge on a non-string → RenderText fallback
		OpenedOn  time.Time `json:"opened_on" view:"date-long"` // RenderDateLong
		SeenAt    time.Time `json:"seen_at" view:"datetime"`    // RenderDateTime
		Active    bool      `json:"active" view:"bool"`         // RenderBoolYesNo
		NotADate  string    `json:"not_a_date" view:"date"`     // date tag on a non-time field → its own text
	}
	when := time.Date(2026, 3, 4, 9, 30, 0, 0, time.UTC)
	got := renderNode(t, autotable.Render([]row{{
		PriceUSD:  8500,
		RawAmount: 4200,
		Kind:      "in_progress",
		Score:     99,
		OpenedOn:  when,
		SeenAt:    when,
		Active:    true,
		NotADate:  "nope",
	}}, autotable.Opts{}))
	for _, want := range []string{
		"$85.00",        // money,USD via RenderMoney (8500 minor units)
		"<td>4200</td>", // money with no currency → bare integer via RenderInt64
		"In Progress",   // badge on string → humanized
		"<td>99</td>",   // badge on non-string → RenderText fallback
		"2026",          // date-long + datetime both render the year
		"Yes",           // bool → RenderBoolYesNo
	} {
		if !strings.Contains(got, want) {
			t.Errorf("view-tag renderer output missing %q\n%s", want, got)
		}
	}
	// A `view:"date"` tag on a non-time field falls back to the field's own
	// text rather than an em dash.
	if !strings.Contains(got, "<td>nope</td>") {
		t.Errorf("date tag on a non-time field must show its text\n%s", got)
	}
}

// TestRender_UintOverflowClamps pins the uint64→int64 overflow guard: a
// uint64 above math.MaxInt64 clamps rather than wrapping negative.
func TestRender_UintOverflowClamps(t *testing.T) {
	t.Parallel()
	type row struct {
		Huge uint64 `json:"huge" view:"money,USD"`
	}
	// Above math.MaxInt64 → clamps to MaxInt64 (a large positive money value),
	// never a negative wrap. Inspect the <td> cell, not the whole document
	// (the wrapper's `overflow-x-auto` class carries a hyphen of its own).
	got := renderNode(t, autotable.Render([]row{{Huge: 1 << 63}}, autotable.Opts{}))
	if strings.Contains(got, "<td>-") || strings.Contains(got, "$-") {
		t.Errorf("uint64 overflow wrapped negative instead of clamping\n%s", got)
	}
	if !strings.Contains(got, "$92,233,720,368,547,758.07") {
		t.Errorf("uint64 overflow did not clamp to math.MaxInt64\n%s", got)
	}
}

// TestRender_NoJSONTag_UsesFieldName pins the header fallback: a field with no
// json tag humanizes its Go field name.
func TestRender_NoJSONTag_UsesFieldName(t *testing.T) {
	t.Parallel()
	type row struct {
		AccountName string
		Balance     int64
	}
	got := renderNode(t, autotable.Render([]row{{AccountName: "Cash", Balance: 500}}, autotable.Opts{}))
	for _, hdr := range []string{"<th>Account Name</th>", "<th>Balance</th>"} {
		if !strings.Contains(got, hdr) {
			t.Errorf("missing header %q from Go field name\n%s", hdr, got)
		}
	}
}
