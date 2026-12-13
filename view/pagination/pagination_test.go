package pagination_test

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/htmltmpl"
	"github.com/inxpired/hexago-runtime/view/pagination"
)

// render renders a single node via the htmltmpl Fragment path and returns
// the HTML string. Fails the test on any render error.
func render(t *testing.T, n view.Node) string {
	t.Helper()
	var buf bytes.Buffer
	if err := htmltmpl.New().RenderFragment(context.Background(), &buf,
		view.Fragment{Children: []view.Node{n}},
	); err != nil {
		t.Fatalf("RenderFragment: %v", err)
	}
	// Strip the <div>...</div> wrapper that Fragment adds.
	s := buf.String()
	s = strings.TrimPrefix(s, "<div>")
	s = strings.TrimSuffix(s, "</div>")
	return s
}

// ─────────────────────────── golden / byte-identical tests ───────────────────

// TestPagination_FlatCurrentOf3 ports the "PaginationFlat current=2 of 3"
// conformance fixture from view.paginationFixtures() — the primary golden test
// for the flat style. Verifies active/inactive link styling and the mandatory
// aria-label="Pagination" accessibility attribute.
func TestPagination_FlatCurrentOf3(t *testing.T) {
	got := render(t, pagination.Pagination(pagination.PaginationOpts{
		Current:  2,
		Total:    3,
		BaseHref: "/items?page=",
	}))

	want := `<nav class="pagination inline-flex flex-wrap items-center gap-1" aria-label="Pagination">` +
		`<a href="/items?page=1" class="px-3 py-1 rounded-lg text-sm text-zinc-700 dark:text-zinc-200 hover:bg-zinc-100 dark:hover:bg-zinc-700 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150">1</a>` +
		`<a href="/items?page=2" class="px-3 py-1 rounded-lg text-sm font-semibold bg-primary-300/[.55] text-primary-800 dark:bg-primary-900 dark:text-primary-300" aria-current="page">2</a>` +
		`<a href="/items?page=3" class="px-3 py-1 rounded-lg text-sm text-zinc-700 dark:text-zinc-200 hover:bg-zinc-100 dark:hover:bg-zinc-700 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150">3</a>` +
		`</nav>`

	if got != want {
		t.Errorf("Flat current=2 of 3:\ngot:  %s\nwant: %s", got, want)
	}
}

// TestPagination_FlatDefaultAriaLabel ports the "PaginationFlat default
// aria-label" conformance fixture from view.Fixtures(). Verifies that
// aria-label="Pagination" is emitted (the default, back-compat).
func TestPagination_FlatDefaultAriaLabel(t *testing.T) {
	got := render(t, pagination.Pagination(pagination.PaginationOpts{
		Current:  2,
		Total:    3,
		BaseHref: "/p?page=",
	}))

	want := `<nav class="pagination inline-flex flex-wrap items-center gap-1" aria-label="Pagination">` +
		`<a href="/p?page=1" class="px-3 py-1 rounded-lg text-sm text-zinc-700 dark:text-zinc-200 hover:bg-zinc-100 dark:hover:bg-zinc-700 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150">1</a>` +
		`<a href="/p?page=2" class="px-3 py-1 rounded-lg text-sm font-semibold bg-primary-300/[.55] text-primary-800 dark:bg-primary-900 dark:text-primary-300" aria-current="page">2</a>` +
		`<a href="/p?page=3" class="px-3 py-1 rounded-lg text-sm text-zinc-700 dark:text-zinc-200 hover:bg-zinc-100 dark:hover:bg-zinc-700 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150">3</a>` +
		`</nav>`

	if got != want {
		t.Errorf("Flat default aria-label:\ngot:  %s\nwant: %s", got, want)
	}
}

// TestPagination_FlatCustomAriaLabel ports the "PaginationFlat custom
// aria-label" conformance fixture from view.Fixtures(). Verifies that
// a caller-supplied AriaLabel overrides the "Pagination" default.
func TestPagination_FlatCustomAriaLabel(t *testing.T) {
	got := render(t, pagination.Pagination(pagination.PaginationOpts{
		Current:   1,
		Total:     2,
		BaseHref:  "/r?page=",
		AriaLabel: "Customer reviews",
	}))

	want := `<nav class="pagination inline-flex flex-wrap items-center gap-1" aria-label="Customer reviews">` +
		`<a href="/r?page=1" class="px-3 py-1 rounded-lg text-sm font-semibold bg-primary-300/[.55] text-primary-800 dark:bg-primary-900 dark:text-primary-300" aria-current="page">1</a>` +
		`<a href="/r?page=2" class="px-3 py-1 rounded-lg text-sm text-zinc-700 dark:text-zinc-200 hover:bg-zinc-100 dark:hover:bg-zinc-700 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150">2</a>` +
		`</nav>`

	if got != want {
		t.Errorf("Flat custom aria-label:\ngot:  %s\nwant: %s", got, want)
	}
}

// TestPagination_WindowedCurrent5Of10 ports the "PaginationWindowed
// current=5 of 10 window=5" conformance fixture from view.paginationFixtures().
// Verifies Prev/Next, leading ellipsis, active <span aria-current="page">,
// trailing ellipsis, and last-page link.
func TestPagination_WindowedCurrent5Of10(t *testing.T) {
	got := render(t, pagination.Pagination(pagination.PaginationOpts{
		Current:  5,
		Total:    10,
		BaseHref: "/items?page=",
		Style:    pagination.StyleWindowed,
		Window:   5,
	}))

	want := `<nav class="inline-flex flex-wrap items-center gap-1" aria-label="Pagination">` +
		`<a href="/items?page=4" class="px-3 py-1 rounded-lg border border-zinc-500 dark:border-zinc-400 text-sm text-zinc-700 dark:text-zinc-200 hover:bg-zinc-100 dark:hover:bg-zinc-700 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150">Prev</a>` +
		`<a href="/items?page=1" class="px-3 py-1 rounded-lg border border-zinc-500 dark:border-zinc-400 text-sm text-zinc-700 dark:text-zinc-200 hover:bg-zinc-100 dark:hover:bg-zinc-700 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150">1</a>` +
		`<span class="px-2 py-1 text-sm text-zinc-500 dark:text-zinc-400" aria-hidden="true">…</span>` +
		`<a href="/items?page=3" class="px-3 py-1 rounded-lg border border-zinc-500 dark:border-zinc-400 text-sm text-zinc-700 dark:text-zinc-200 hover:bg-zinc-100 dark:hover:bg-zinc-700 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150">3</a>` +
		`<a href="/items?page=4" class="px-3 py-1 rounded-lg border border-zinc-500 dark:border-zinc-400 text-sm text-zinc-700 dark:text-zinc-200 hover:bg-zinc-100 dark:hover:bg-zinc-700 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150">4</a>` +
		`<span class="px-3 py-1 rounded-lg border border-primary-700 bg-primary-300/[.55] text-sm text-primary-800 font-semibold dark:border-primary-400 dark:bg-primary-900 dark:text-primary-300" aria-current="page">5</span>` +
		`<a href="/items?page=6" class="px-3 py-1 rounded-lg border border-zinc-500 dark:border-zinc-400 text-sm text-zinc-700 dark:text-zinc-200 hover:bg-zinc-100 dark:hover:bg-zinc-700 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150">6</a>` +
		`<a href="/items?page=7" class="px-3 py-1 rounded-lg border border-zinc-500 dark:border-zinc-400 text-sm text-zinc-700 dark:text-zinc-200 hover:bg-zinc-100 dark:hover:bg-zinc-700 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150">7</a>` +
		`<span class="px-2 py-1 text-sm text-zinc-500 dark:text-zinc-400" aria-hidden="true">…</span>` +
		`<a href="/items?page=10" class="px-3 py-1 rounded-lg border border-zinc-500 dark:border-zinc-400 text-sm text-zinc-700 dark:text-zinc-200 hover:bg-zinc-100 dark:hover:bg-zinc-700 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150">10</a>` +
		`<a href="/items?page=6" class="px-3 py-1 rounded-lg border border-zinc-500 dark:border-zinc-400 text-sm text-zinc-700 dark:text-zinc-200 hover:bg-zinc-100 dark:hover:bg-zinc-700 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150">Next</a>` +
		`</nav>`

	if got != want {
		t.Errorf("Windowed current=5 of 10 window=5:\ngot:  %s\nwant: %s", got, want)
	}
}

// TestPagination_TotalLeOne verifies the zero-output contract: when
// Total <= 1, Pagination emits nothing (ports the documented contract from
// paginationFixtures and renderer).
func TestPagination_TotalLeOne(t *testing.T) {
	for _, total := range []int{0, 1, -5} {
		got := render(t, pagination.Pagination(pagination.PaginationOpts{
			Current:  1,
			Total:    total,
			BaseHref: "/items?page=",
		}))
		if got != "" {
			t.Errorf("Total=%d: expected empty output, got: %s", total, got)
		}
	}
}

// ─────────────────────────── XSS / security tests ────────────────────────────

// dangerousSchemePayloads mirrors the set from renderer_security_sinks_test.go.
var dangerousSchemePayloads = []string{
	"javascript:alert(1)",
	"JaVaScRiPt:alert(1)",
	"data:text/html,<script>alert(1)</script>",
	"vbscript:msgbox(1)",
}

// TestPagination_FlatBaseHrefXSS ports the "Pagination.BaseHref flat"
// URL-sink XSS cases from renderer_security_sinks_test.go. Every dangerous
// scheme payload in BaseHref must be neutralised in the output (scheme does
// not survive into any href attribute).
func TestPagination_FlatBaseHrefXSS(t *testing.T) {
	for _, payload := range dangerousSchemePayloads {
		t.Run("flat/"+payload, func(t *testing.T) {
			got := render(t, pagination.Pagination(pagination.PaginationOpts{
				Current:  2,
				Total:    3,
				BaseHref: payload,
			}))
			lower := strings.ToLower(got)
			for _, scheme := range []string{"javascript:", "vbscript:"} {
				if strings.Contains(lower, scheme) {
					t.Errorf("BaseHref flat: %q scheme survived for payload %q\n got: %s",
						scheme, payload, got)
				}
			}
			if strings.Contains(lower, "data:") {
				t.Errorf("BaseHref flat: data: scheme survived for payload %q\n got: %s",
					payload, got)
			}
		})
	}
}

// TestPagination_WindowedBaseHrefXSS ports the "Pagination.BaseHref windowed
// " URL-sink XSS cases from renderer_security_sinks_test.go. Every
// dangerous scheme payload in BaseHref must be neutralised in the output.
func TestPagination_WindowedBaseHrefXSS(t *testing.T) {
	for _, payload := range dangerousSchemePayloads {
		t.Run("windowed/"+payload, func(t *testing.T) {
			got := render(t, pagination.Pagination(pagination.PaginationOpts{
				Current:  5,
				Total:    20,
				BaseHref: payload,
				Style:    pagination.StyleWindowed,
			}))
			lower := strings.ToLower(got)
			for _, scheme := range []string{"javascript:", "vbscript:"} {
				if strings.Contains(lower, scheme) {
					t.Errorf("BaseHref windowed: %q scheme survived for payload %q\n got: %s",
						scheme, payload, got)
				}
			}
			if strings.Contains(lower, "data:") {
				t.Errorf("BaseHref windowed: data: scheme survived for payload %q\n got: %s",
					payload, got)
			}
		})
	}
}

// TestPagination_LegitimateBaseHrefPassThrough guards against over-blocking:
// a real https:// BaseHref must survive into every href attribute unchanged.
func TestPagination_LegitimateBaseHrefPassThrough(t *testing.T) {
	const base = "https://example.com/items?page="
	for _, style := range []pagination.Style{pagination.StyleFlat, pagination.StyleWindowed} {
		t.Run(string(style), func(t *testing.T) {
			got := render(t, pagination.Pagination(pagination.PaginationOpts{
				Current:  2,
				Total:    3,
				BaseHref: base,
				Style:    style,
			}))
			if !strings.Contains(got, "https://example.com/items?page=") {
				t.Errorf("%s: legitimate https BaseHref did not pass through\n got: %s", style, got)
			}
		})
	}
}

// ─────────────────────────── edge-case / boundary tests ──────────────────────

// TestPagination_WindowedWindowNormalization verifies that zero and even Window
// values fall back to the default 5 — mirrors the normalization in
// renderPaginationWindowed.
func TestPagination_WindowedWindowNormalization(t *testing.T) {
	// With window=5, current=3, total=10:
	// half=2, start=1, end=5 → no leading ellipsis (start==1)
	// trailing ellipsis + page 10 appear (end < total-1).
	for _, w := range []int{0, 4, -1} {
		t.Run("window="+func() string {
			if w == 0 {
				return "0"
			}
			if w == 4 {
				return "4"
			}
			return "-1"
		}(), func(t *testing.T) {
			got := render(t, pagination.Pagination(pagination.PaginationOpts{
				Current:  3,
				Total:    10,
				BaseHref: "/p?page=",
				Style:    pagination.StyleWindowed,
				Window:   w,
			}))
			// With window=5 (normalized), current=3, half=2 → start=1, end=5.
			// Prev link (current > 1): href to page 2.
			// Pages 1..5 in window (no leading ellipsis because start==1).
			// Trailing ellipsis then page 10 (end < total-1 → 5 < 9).
			// Next link: href to page 4.
			if !strings.Contains(got, `<span class="px-3 py-1 rounded-lg border border-primary-700 bg-primary-300/[.55] text-sm text-primary-800 font-semibold dark:border-primary-400 dark:bg-primary-900 dark:text-primary-300" aria-current="page">3</span>`) {
				t.Errorf("window=%d: active page span not found in:\n%s", w, got)
			}
			// Page 5 should be in the window.
			if !strings.Contains(got, `href="/p?page=5"`) {
				t.Errorf("window=%d: page 5 link not found in:\n%s", w, got)
			}
			// Page 1 should be in the window (start==1 → no leading ellipsis).
			if !strings.Contains(got, `href="/p?page=1"`) {
				t.Errorf("window=%d: page 1 link not found in window\n%s", w, got)
			}
		})
	}
}

// TestPagination_WindowedCurrentClampedToTotal verifies the boundary clamping:
// when Current > Total, it is clamped to Total.
func TestPagination_WindowedCurrentClampedToTotal(t *testing.T) {
	got := render(t, pagination.Pagination(pagination.PaginationOpts{
		Current:  99,
		Total:    5,
		BaseHref: "/p?page=",
		Style:    pagination.StyleWindowed,
	}))
	// Current is clamped to 5 → disabled Next, disabled Prev absent (current > 1).
	if !strings.Contains(got, ">Next</span>") {
		t.Errorf("clamped current: expected disabled Next span\n got: %s", got)
	}
}

// TestPagination_WindowedCurrentClampedToOne verifies that Current < 1 is
// clamped to 1 — disabled Prev span and Next link should appear.
func TestPagination_WindowedCurrentClampedToOne(t *testing.T) {
	got := render(t, pagination.Pagination(pagination.PaginationOpts{
		Current:  -5,
		Total:    5,
		BaseHref: "/p?page=",
		Style:    pagination.StyleWindowed,
	}))
	if !strings.Contains(got, ">Prev</span>") {
		t.Errorf("clamped current: expected disabled Prev span\n got: %s", got)
	}
}

// TestPagination_WindowedOnFirstPage verifies the boundary: when current==1,
// Prev is a disabled <span>.
func TestPagination_WindowedOnFirstPage(t *testing.T) {
	got := render(t, pagination.Pagination(pagination.PaginationOpts{
		Current:  1,
		Total:    5,
		BaseHref: "/p?page=",
		Style:    pagination.StyleWindowed,
	}))
	if !strings.Contains(got, ">Prev</span>") {
		t.Errorf("first page: expected disabled Prev span\n got: %s", got)
	}
	if strings.Contains(got, `href="/p?page=0"`) {
		t.Errorf("first page: unexpected href to page 0\n got: %s", got)
	}
}

// TestPagination_WindowedOnLastPage verifies the boundary: when current==total,
// Next is a disabled <span>.
func TestPagination_WindowedOnLastPage(t *testing.T) {
	got := render(t, pagination.Pagination(pagination.PaginationOpts{
		Current:  5,
		Total:    5,
		BaseHref: "/p?page=",
		Style:    pagination.StyleWindowed,
	}))
	if !strings.Contains(got, ">Next</span>") {
		t.Errorf("last page: expected disabled Next span\n got: %s", got)
	}
}

// TestPagination_FlatReturnedNodeType verifies that the returned node is a
// view.RawHTML, confirming the composition contract.
func TestPagination_FlatReturnedNodeType(t *testing.T) {
	n := pagination.Pagination(pagination.PaginationOpts{
		Current:  1,
		Total:    3,
		BaseHref: "/p?page=",
	})
	if _, ok := n.(view.RawHTML); !ok {
		t.Errorf("Pagination returned %T, want view.RawHTML", n)
	}
}

// ──────────── regression: aria-current on flat active page ─────────────

// TestPagination_FlatAriaCurrent asserts that buildFlat emits
// aria-current="page" on the active page link (WCAG 2.4.3 / APG).
// This test MUST fail on main (before fix) and pass after the fix.
func TestPagination_FlatAriaCurrent(t *testing.T) {
	got := render(t, pagination.Pagination(pagination.PaginationOpts{
		Current:  2,
		Total:    4,
		BaseHref: "/p?page=",
	}))
	const want = `aria-current="page"`
	if !strings.Contains(got, want) {
		t.Errorf("#2642 flat active page: %q not found in output:\n%s", want, got)
	}
	// The aria-current must appear on the active-page element only — check it
	// doesn't bleed onto an inactive page.
	if strings.Count(got, want) != 1 {
		t.Errorf("#2642 flat active page: expected exactly 1 aria-current occurrence, got %d in:\n%s",
			strings.Count(got, want), got)
	}
}

// ──────────── regression: mobile overflow wrap ─────────────────────────

// TestPagination_FlatMobileWrap asserts that buildFlat's nav
// wrapper includes flex-wrap so content doesn't overflow on narrow viewports
func TestPagination_FlatMobileWrap(t *testing.T) {
	got := render(t, pagination.Pagination(pagination.PaginationOpts{
		Current:  5,
		Total:    15,
		BaseHref: "/p?page=",
	}))
	if !strings.Contains(got, "flex-wrap") {
		t.Errorf("#2643 flat nav: flex-wrap not found in output:\n%s", got)
	}
}

// TestPagination_WindowedMobileWrap asserts that buildWindowed's
// nav wrapper includes flex-wrap so content doesn't overflow on narrow viewports
func TestPagination_WindowedMobileWrap(t *testing.T) {
	got := render(t, pagination.Pagination(pagination.PaginationOpts{
		Current:  5,
		Total:    15,
		BaseHref: "/p?page=",
		Style:    pagination.StyleWindowed,
	}))
	if !strings.Contains(got, "flex-wrap") {
		t.Errorf("#2643 windowed nav: flex-wrap not found in output:\n%s", got)
	}
}

// TestPagination_FlatClass_VerbatimAppend pins the corrected
// PaginationOpts.Class godoc: StyleFlat composes Class with
// the Tier-2 default via a verbatim space-append, NOT TailwindMergeClass
// conflict-resolution. A Class utility targeting the same Tailwind group as
// the Tier-2 default's "gap-1" (e.g. "gap-4") must appear ALONGSIDE the
// default in the output, not merged/deduped in the default's favor.
func TestPagination_FlatClass_VerbatimAppend(t *testing.T) {
	got := render(t, pagination.Pagination(pagination.PaginationOpts{
		Current:  1,
		Total:    3,
		BaseHref: "/p?page=",
		Class:    "gap-4",
	}))
	if !strings.Contains(got, "gap-1") {
		t.Errorf("#4391: expected Tier-2 default \"gap-1\" to survive verbatim-append; got:\n%s", got)
	}
	if !strings.Contains(got, "gap-4") {
		t.Errorf("#4391: expected caller Class \"gap-4\" to survive verbatim-append; got:\n%s", got)
	}
	if !strings.Contains(got, "gap-1 gap-4") {
		t.Errorf("#4391: expected \"gap-1 gap-4\" (verbatim append, both present, no conflict-resolution); got:\n%s", got)
	}
}

// ──────────── regression: aria-disabled on disabled Prev/Next ──────────

// TestPagination_WindowedDisabledPrevAriaDisabled asserts that
// the disabled Prev span carries aria-disabled="true".
func TestPagination_WindowedDisabledPrevAriaDisabled(t *testing.T) {
	got := render(t, pagination.Pagination(pagination.PaginationOpts{
		Current:  1,
		Total:    5,
		BaseHref: "/p?page=",
		Style:    pagination.StyleWindowed,
	}))
	// Disabled Prev must carry aria-disabled="true".
	if !strings.Contains(got, `aria-disabled="true"`) {
		t.Errorf("#2673 disabled Prev: aria-disabled=\"true\" not found in output:\n%s", got)
	}
}

// TestPagination_WindowedDisabledNextAriaDisabled asserts that
// the disabled Next span carries aria-disabled="true".
func TestPagination_WindowedDisabledNextAriaDisabled(t *testing.T) {
	got := render(t, pagination.Pagination(pagination.PaginationOpts{
		Current:  5,
		Total:    5,
		BaseHref: "/p?page=",
		Style:    pagination.StyleWindowed,
	}))
	if !strings.Contains(got, `aria-disabled="true"`) {
		t.Errorf("#2673 disabled Next: aria-disabled=\"true\" not found in output:\n%s", got)
	}
}

// ──────────── regression: aria-hidden on ellipsis span ─────────────────

// TestPagination_WindowedEllipsisAriaHidden asserts that the
// ellipsis span carries aria-hidden="true" so screen readers skip it.
func TestPagination_WindowedEllipsisAriaHidden(t *testing.T) {
	got := render(t, pagination.Pagination(pagination.PaginationOpts{
		Current:  5,
		Total:    15,
		BaseHref: "/p?page=",
		Style:    pagination.StyleWindowed,
		Window:   5,
	}))
	// Both leading and trailing ellipsis should carry aria-hidden="true".
	if !strings.Contains(got, `aria-hidden="true"`) {
		t.Errorf("#2682 ellipsis: aria-hidden=\"true\" not found in output:\n%s", got)
	}
}

// TestPagination_TotalLeOneReturnedNodeType verifies that the zero-output case
// returns a view.RawHTML node with an empty HTML field, not nil.
func TestPagination_TotalLeOneReturnedNodeType(t *testing.T) {
	n := pagination.Pagination(pagination.PaginationOpts{
		Current:  1,
		Total:    1,
		BaseHref: "/p?page=",
	})
	r, ok := n.(view.RawHTML)
	if !ok {
		t.Fatalf("Total=1: Pagination returned %T, want view.RawHTML", n)
	}
	if r.HTML != "" {
		t.Errorf("Total=1: expected empty HTML, got: %q", r.HTML)
	}
}

// TestPagination_ByteIdenticalToGolden is the primary byte-identity assertion.
// For each case the builder output must match the byte-stable golden string
// — the historical view.Pagination IR wire shape (the IR type was removed in
// Phase 2 of the IR-tier tidy-up; these golden strings are now the sole oracle).
func TestPagination_ByteIdenticalToGolden(t *testing.T) {
	const flatLink = `class="px-3 py-1 rounded-lg text-sm text-zinc-700 dark:text-zinc-200 hover:bg-zinc-100 dark:hover:bg-zinc-700 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150"`
	const flatActive = `class="px-3 py-1 rounded-lg text-sm font-semibold bg-primary-300/[.55] text-primary-800 dark:bg-primary-900 dark:text-primary-300" aria-current="page"`
	const winLink = `class="px-3 py-1 rounded-lg border border-zinc-500 dark:border-zinc-400 text-sm text-zinc-700 dark:text-zinc-200 hover:bg-zinc-100 dark:hover:bg-zinc-700 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150"`
	const winActive = `class="px-3 py-1 rounded-lg border border-primary-700 bg-primary-300/[.55] text-sm text-primary-800 font-semibold dark:border-primary-400 dark:bg-primary-900 dark:text-primary-300"`
	const winEllipsis = `class="px-2 py-1 text-sm text-zinc-500 dark:text-zinc-400" aria-hidden="true"`

	cases := []struct {
		name        string
		builderOpts pagination.PaginationOpts
		want        string
	}{
		{
			name: "flat current=2 of 3",
			builderOpts: pagination.PaginationOpts{
				Current:  2,
				Total:    3,
				BaseHref: "/items?page=",
			},
			want: `<nav class="pagination inline-flex flex-wrap items-center gap-1" aria-label="Pagination">` +
				`<a href="/items?page=1" ` + flatLink + `>1</a>` +
				`<a href="/items?page=2" ` + flatActive + `>2</a>` +
				`<a href="/items?page=3" ` + flatLink + `>3</a>` +
				`</nav>`,
		},
		{
			name: "flat custom aria-label",
			builderOpts: pagination.PaginationOpts{
				Current:   1,
				Total:     2,
				BaseHref:  "/r?page=",
				AriaLabel: "Customer reviews",
			},
			want: `<nav class="pagination inline-flex flex-wrap items-center gap-1" aria-label="Customer reviews">` +
				`<a href="/r?page=1" ` + flatActive + `>1</a>` +
				`<a href="/r?page=2" ` + flatLink + `>2</a>` +
				`</nav>`,
		},
		{
			name: "windowed current=5 of 10 window=5",
			builderOpts: pagination.PaginationOpts{
				Current:  5,
				Total:    10,
				BaseHref: "/items?page=",
				Style:    pagination.StyleWindowed,
				Window:   5,
			},
			want: `<nav class="inline-flex flex-wrap items-center gap-1" aria-label="Pagination">` +
				`<a href="/items?page=4" ` + winLink + `>Prev</a>` +
				`<a href="/items?page=1" ` + winLink + `>1</a>` +
				`<span ` + winEllipsis + `>…</span>` +
				`<a href="/items?page=3" ` + winLink + `>3</a>` +
				`<a href="/items?page=4" ` + winLink + `>4</a>` +
				`<span ` + winActive + ` aria-current="page">5</span>` +
				`<a href="/items?page=6" ` + winLink + `>6</a>` +
				`<a href="/items?page=7" ` + winLink + `>7</a>` +
				`<span ` + winEllipsis + `>…</span>` +
				`<a href="/items?page=10" ` + winLink + `>10</a>` +
				`<a href="/items?page=6" ` + winLink + `>Next</a>` +
				`</nav>`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			builderOut := render(t, pagination.Pagination(tc.builderOpts))
			if builderOut != tc.want {
				t.Errorf("byte-identity failure:\n got:  %s\n want: %s",
					builderOut, tc.want)
			}
		})
	}
}

// ──────────── regression: self-contained helpers (no stale mirror) ─────

// TestPagination_SelfContainedHelpers asserts that the pagination
// package's helper functions (resolvedAriaLabel, windowedLink,
// windowedNumberLink, windowedEllipsis) produce the correct output
// independently — without relying on any counterpart in htmltmpl/renderer.go
// (stale "Mirrors writeWindowedLink" etc. comments removed).
//
// These helpers are now the sole pagination abstraction; this test documents
// the expected outputs so a future maintainer can verify them without hunting
// for a non-existent mirror.
func TestPagination_SelfContainedHelpers(t *testing.T) {
	// resolvedAriaLabel: empty AriaLabel → default "Pagination"; non-empty → passthrough.
	t.Run("resolvedAriaLabel_default", func(t *testing.T) {
		got := render(t, pagination.Pagination(pagination.PaginationOpts{
			Current:  1,
			Total:    2,
			BaseHref: "/p?page=",
		}))
		if !strings.Contains(got, `aria-label="Pagination"`) {
			t.Errorf("#2916 resolvedAriaLabel default: aria-label=\"Pagination\" not found in:\n%s", got)
		}
	})

	t.Run("resolvedAriaLabel_custom", func(t *testing.T) {
		got := render(t, pagination.Pagination(pagination.PaginationOpts{
			Current:   1,
			Total:     2,
			BaseHref:  "/p?page=",
			AriaLabel: "Search results",
		}))
		if !strings.Contains(got, `aria-label="Search results"`) {
			t.Errorf("#2916 resolvedAriaLabel custom: aria-label=\"Search results\" not found in:\n%s", got)
		}
		if strings.Contains(got, `aria-label="Pagination"`) {
			t.Errorf("#2916 resolvedAriaLabel custom: default aria-label leaked into output:\n%s", got)
		}
	})

	// windowedLink (Prev/Next labels): verify the href and label appear correctly.
	t.Run("windowedLink_prev", func(t *testing.T) {
		got := render(t, pagination.Pagination(pagination.PaginationOpts{
			Current:  3,
			Total:    10,
			BaseHref: "/items?page=",
			Style:    pagination.StyleWindowed,
		}))
		if !strings.Contains(got, `href="/items?page=2"`) {
			t.Errorf("#2916 windowedLink Prev: href to page 2 not found in:\n%s", got)
		}
		if !strings.Contains(got, ">Prev</a>") {
			t.Errorf("#2916 windowedLink Prev: >Prev</a> label not found in:\n%s", got)
		}
	})

	t.Run("windowedLink_next", func(t *testing.T) {
		got := render(t, pagination.Pagination(pagination.PaginationOpts{
			Current:  3,
			Total:    10,
			BaseHref: "/items?page=",
			Style:    pagination.StyleWindowed,
		}))
		if !strings.Contains(got, `href="/items?page=4"`) {
			t.Errorf("#2916 windowedLink Next: href to page 4 not found in:\n%s", got)
		}
		if !strings.Contains(got, ">Next</a>") {
			t.Errorf("#2916 windowedLink Next: >Next</a> label not found in:\n%s", got)
		}
	})

	// windowedNumberLink: numeric page links appear within the window.
	t.Run("windowedNumberLink", func(t *testing.T) {
		got := render(t, pagination.Pagination(pagination.PaginationOpts{
			Current:  5,
			Total:    15,
			BaseHref: "/items?page=",
			Style:    pagination.StyleWindowed,
			Window:   3,
		}))
		// Window=3 around current=5: pages 4,5,6 in window.
		for _, page := range []int{4, 6} {
			href := fmt.Sprintf(`href="/items?page=%d"`, page)
			if !strings.Contains(got, href) {
				t.Errorf("#2916 windowedNumberLink: %q not found in:\n%s", href, got)
			}
		}
	})

	// windowedEllipsis: aria-hidden="true" prevents verbatim announcement by AT.
	t.Run("windowedEllipsis_aria_hidden", func(t *testing.T) {
		got := render(t, pagination.Pagination(pagination.PaginationOpts{
			Current:  7,
			Total:    20,
			BaseHref: "/items?page=",
			Style:    pagination.StyleWindowed,
			Window:   3,
		}))
		// Both leading and trailing ellipsis should carry aria-hidden="true".
		count := strings.Count(got, `aria-hidden="true"`)
		if count < 2 {
			t.Errorf("#2916 windowedEllipsis: expected ≥2 aria-hidden occurrences, got %d in:\n%s", count, got)
		}
	})
}

// Prev/Next copy is caller-supplied, defaults stay English.
func TestWindowed_LocalizedPrevNextLabels(t *testing.T) {
	opts := pagination.PaginationOpts{
		Current: 3, Total: 9, BaseHref: "/x?page=",
		Style: pagination.StyleWindowed, PrevLabel: "Sebelumnya", NextLabel: "Berikutnya <&>",
	}
	got := render(t, pagination.Pagination(opts))
	if !strings.Contains(got, ">Sebelumnya</a>") {
		t.Errorf("missing localized Prev link: %s", got)
	}
	if !strings.Contains(got, ">Berikutnya &lt;&amp;&gt;</a>") {
		t.Errorf("Next label missing or not escaped: %s", got)
	}
	if strings.Contains(got, ">Prev<") || strings.Contains(got, ">Next<") {
		t.Errorf("English defaults leaked: %s", got)
	}
}

// Disabled boundary spans carry the localized label too.
func TestWindowed_LocalizedLabelsOnDisabledBoundaries(t *testing.T) {
	first := render(t, pagination.Pagination(pagination.PaginationOpts{
		Current: 1, Total: 5, Style: pagination.StyleWindowed, PrevLabel: "Sebelumnya", NextLabel: "Berikutnya",
	}))
	if !strings.Contains(first, ">Sebelumnya</span>") {
		t.Errorf("disabled Prev span not localized: %s", first)
	}
	last := render(t, pagination.Pagination(pagination.PaginationOpts{
		Current: 5, Total: 5, Style: pagination.StyleWindowed, PrevLabel: "Sebelumnya", NextLabel: "Berikutnya",
	}))
	if !strings.Contains(last, ">Berikutnya</span>") {
		t.Errorf("disabled Next span not localized: %s", last)
	}
}

func TestWindowed_DefaultLabelsUnchanged(t *testing.T) {
	got := render(t, pagination.Pagination(pagination.PaginationOpts{
		Current: 2, Total: 5, Style: pagination.StyleWindowed,
	}))
	if !strings.Contains(got, ">Prev</a>") || !strings.Contains(got, ">Next</a>") {
		t.Errorf("default Prev/Next labels changed: %s", got)
	}
}

// a huge flat Total is bounded; at the threshold it is unchanged.
func TestFlat_LargeTotalIsWindowed(t *testing.T) {
	got := render(t, pagination.Pagination(pagination.PaginationOpts{
		Current: 25000, Total: 50000, BaseHref: "/x?page=", PrevLabel: "Sebelumnya",
	}))
	if n := strings.Count(got, "<a "); n > 20 {
		t.Errorf("Total=50000 emitted %d anchors, want a bounded strip", n)
	}
	if !strings.Contains(got, "?page=50000") || !strings.Contains(got, "?page=25001") {
		t.Errorf("windowed strip lost the last page or the neighbour link: %s", got)
	}
	if !strings.Contains(got, "Sebelumnya") {
		t.Errorf("localized label not honoured on the large-flat path: %s", got)
	}
}

func TestFlat_AtThresholdStaysFlat(t *testing.T) {
	got := render(t, pagination.Pagination(pagination.PaginationOpts{
		Current: 1, Total: pagination.FlatMaxPages, BaseHref: "/x?page=",
	}))
	if n := strings.Count(got, "<a "); n != pagination.FlatMaxPages {
		t.Errorf("flat strip at the threshold emitted %d anchors, want %d", n, pagination.FlatMaxPages)
	}
	if strings.Contains(got, "Prev") {
		t.Errorf("flat strip at the threshold must stay Prev/Next-free: %s", got)
	}
}
