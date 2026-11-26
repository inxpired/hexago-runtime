package emptystate_test

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/emptystate"
	"github.com/inxpired/hexago-runtime/view/htmltmpl"
)

// renderNode renders n via the htmltmpl renderer into a string. Tests call
// this instead of duplicating the renderer-setup boilerplate.
func renderNode(t *testing.T, n view.Node) string {
	t.Helper()
	var buf bytes.Buffer
	if err := htmltmpl.New().RenderFragment(context.Background(), &buf, n); err != nil {
		t.Fatalf("RenderFragment: %v", err)
	}
	return buf.String()
}

// ─────────────────────────── golden / byte-identical tests ────────────────────

// TestEmptyState_Minimal_GoldenOutput is the golden test for the minimal
// EmptyState case: Title + Description, no Icon, no Action, no Class.
// Want string is derived from the conformance fixture
// "EmptyState minimal" (conformance.go) by removing the outer
// <div>…</div> Fragment wrapper.  The output must be byte-identical.
func TestEmptyState_Minimal_GoldenOutput(t *testing.T) {
	got := renderNode(t, emptystate.EmptyState(emptystate.EmptyStateOpts{
		Title:       "No projects yet",
		Description: "Create your first project to get started.",
	}))
	want := `<div class="empty-state flex items-center gap-2.5 text-left px-4 py-3 rounded-lg border border-dashed border-zinc-300 dark:border-zinc-700 bg-zinc-50 dark:bg-zinc-800/30"><h2 class="text-sm font-medium text-zinc-700 dark:text-zinc-300 empty-state-title">No projects yet</h2><p class="text-sm text-zinc-500 dark:text-zinc-400 empty-state-description">Create your first project to get started.</p></div>`
	if got != want {
		t.Errorf("output is not byte-identical to conformance fixture\n got:  %s\n want: %s", got, want)
	}
}

// TestEmptyState_WithIconAndAction_GoldenOutput is the golden test for the
// full EmptyState case: Icon + Title + Description + Action + custom Class.
// Want string is derived from the conformance fixture
// "EmptyState with icon and action" (conformance.go) by removing the outer
// <div>…</div> Fragment wrapper.  The output must be byte-identical.
func TestEmptyState_WithIconAndAction_GoldenOutput(t *testing.T) {
	got := renderNode(t, emptystate.EmptyState(emptystate.EmptyStateOpts{
		Title:       "No results",
		Description: "Try a different search.",
		Icon:        view.Icon{Name: view.IconSearch, Size: 32},
		Action: view.Button{
			Label: "Clear filters",
			Kind:  view.ButtonAction,
		},
		Class: "py-12",
	}))
	want := `<div class="empty-state flex items-center gap-2.5 text-left px-4 py-12 rounded-lg border border-dashed border-zinc-300 dark:border-zinc-700 bg-zinc-50 dark:bg-zinc-800/30"><div class="text-zinc-400 shrink-0 empty-state-icon"><svg class="inline-block" width="32" height="32" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="11" cy="11" r="8"/><path d="m21 21-4.3-4.3"/></svg></div><h2 class="text-sm font-medium text-zinc-700 dark:text-zinc-300 empty-state-title">No results</h2><p class="text-sm text-zinc-500 dark:text-zinc-400 empty-state-description">Try a different search.</p><div class="ml-auto shrink-0 text-sm empty-state-action"><button type="button" class="btn btn-secondary inline-flex items-center justify-center px-4 py-2 text-sm font-medium rounded-lg bg-zinc-100 text-zinc-900 dark:bg-zinc-700 dark:text-zinc-100 shadow-sm hover:bg-zinc-200 dark:hover:bg-zinc-600 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 focus-visible:ring-offset-2 transition-colors duration-150 disabled:bg-zinc-200 disabled:text-zinc-400 disabled:shadow-none disabled:cursor-not-allowed disabled:hover:bg-zinc-200 dark:disabled:bg-zinc-700 dark:disabled:text-zinc-500 dark:disabled:hover:bg-zinc-700">Clear filters</button></div></div>`
	if got != want {
		t.Errorf("output is not byte-identical to conformance fixture\n got:  %s\n want: %s", got, want)
	}
}

// TestEmptyState_FilteredVariantDefaultCopy_GoldenOutput is the golden test
// for the filtered-variant path.  No Title/Description supplied; the package
// must supply "No results found" / "Try adjusting your filters…".
// Want string is derived from the conformance fixture
// "EmptyState filtered variant default copy" (conformance.go) by removing
// the outer <div>…</div> Fragment wrapper.
func TestEmptyState_FilteredVariantDefaultCopy_GoldenOutput(t *testing.T) {
	got := renderNode(t, emptystate.EmptyState(emptystate.EmptyStateOpts{
		Variant: emptystate.VariantFiltered,
	}))
	want := `<div class="empty-state flex items-center gap-2.5 text-left px-4 py-3 rounded-lg border border-dashed border-zinc-300 dark:border-zinc-700 bg-zinc-50 dark:bg-zinc-800/30"><h2 class="text-sm font-medium text-zinc-700 dark:text-zinc-300 empty-state-title">No results found</h2><p class="text-sm text-zinc-500 dark:text-zinc-400 empty-state-description">Try adjusting your filters or clearing your search.</p></div>`
	if got != want {
		t.Errorf("output is not byte-identical to conformance fixture\n got:  %s\n want: %s", got, want)
	}
}

// TestEmptyState_NoDataVariantDefaultCopy_GoldenOutput is the golden test
// for the no-data-variant path.  No Title/Description supplied; the package
// must supply "No data yet" / "Create your first item to get started.".
// Want string is derived from the conformance fixture
// "EmptyState no-data variant default copy" (conformance.go) by removing
// the outer <div>…</div> Fragment wrapper.
func TestEmptyState_NoDataVariantDefaultCopy_GoldenOutput(t *testing.T) {
	got := renderNode(t, emptystate.EmptyState(emptystate.EmptyStateOpts{
		Variant: emptystate.VariantNoData,
	}))
	want := `<div class="empty-state flex items-center gap-2.5 text-left px-4 py-3 rounded-lg border border-dashed border-zinc-300 dark:border-zinc-700 bg-zinc-50 dark:bg-zinc-800/30"><h2 class="text-sm font-medium text-zinc-700 dark:text-zinc-300 empty-state-title">No data yet</h2><p class="text-sm text-zinc-500 dark:text-zinc-400 empty-state-description">Create your first item to get started.</p></div>`
	if got != want {
		t.Errorf("output is not byte-identical to conformance fixture\n got:  %s\n want: %s", got, want)
	}
}

// ─────────────────────────── dark-mode a11y tests ────────────────────────────

// TestEmptyState_DarkModeVariantClassesPresent is the RED-before tooth for the
// dark-mode contrast fix. Before the fix
// the builder emitted light-only utility tokens (text-zinc-900, text-zinc-500,
// bg-zinc-50) with NO dark: variant, so in dark mode the title rendered
// text-zinc-900 on the effectively-dark panel — measured contrast ≈1.0, an
// invisible heading (WCAG 1.4.3 fail). The light utility also overrode the
// chrome kit's `.empty-state*` @apply dark rules from the utilities layer, so
// darking only the semantic classes (#2928) could not win. The fix darks the
// UTILITY tokens themselves; this test asserts each dark: variant is emitted on
// the correct element so a future edit that drops one re-reds here.
//
// N>=2: asserted across two variants (explicit copy + default no-data copy) so
// the dark: emission is pinned on more than a single shape.
func TestEmptyState_DarkModeVariantClassesPresent(t *testing.T) {
	cases := []emptystate.EmptyStateOpts{
		{Title: "No projects yet", Description: "Create your first project."},
		{Variant: emptystate.VariantNoData}, // default no-data copy
	}
	for i, opts := range cases {
		got := renderNode(t, emptystate.EmptyState(opts))
		// Title heading: dark:text-zinc-300 (light text in dark mode) sits on the
		// same element as the light text-zinc-700 so it wins the cascade.
		if !strings.Contains(got, `text-zinc-700 dark:text-zinc-300 empty-state-title`) {
			t.Errorf("case %d: empty-state title missing dark:text-zinc-300 (dark-mode contrast fix)\n got: %s", i, got)
		}
		// Description paragraph: dark:text-zinc-400 lifts the muted copy to AA.
		if !strings.Contains(got, `text-zinc-500 dark:text-zinc-400 empty-state-description`) {
			t.Errorf("case %d: empty-state description missing dark:text-zinc-400 (dark-mode contrast fix)\n got: %s", i, got)
		}
		// Wrapper: dark:bg-zinc-800/30 panel + dark:border-zinc-700 so the dark
		// panel wins over the light bg-zinc-50 utility (else a light panel would
		// make the now-light title invisible again).
		if !strings.Contains(got, `dark:border-zinc-700`) || !strings.Contains(got, `dark:bg-zinc-800/30`) {
			t.Errorf("case %d: empty-state wrapper missing dark:border-zinc-700 / dark:bg-zinc-800/30\n got: %s", i, got)
		}
	}
}

// ─────────────────────────── escaping / XSS tests ────────────────────────────

// TestEmptyState_TitleAndDescriptionAreHTMLEscaped verifies that Title and
// Description are HTML-escaped, preventing XSS through user-supplied content.
// Ported from TestRenderEmptyStateEscaped (renderer_branches_test.go).
func TestEmptyState_TitleAndDescriptionAreHTMLEscaped(t *testing.T) {
	got := renderNode(t, emptystate.EmptyState(emptystate.EmptyStateOpts{
		Title:       "a <b>",
		Description: "& 'c'",
	}))
	if !strings.Contains(got, "a &lt;b&gt;") {
		t.Errorf("Title not HTML-escaped\n got: %s", got)
	}
	if !strings.Contains(got, "&amp; &#39;c&#39;") {
		t.Errorf("Description not HTML-escaped\n got: %s", got)
	}
}

// ─────────────────────────── variant semantic tests ───────────────────────────

// TestEmptyState_FilteredVariantContainsCopy verifies that
// VariantFiltered with no explicit Title/Description renders the
// package-supplied filtered copy (issue #602 behaviour).
func TestEmptyState_FilteredVariantContainsCopy(t *testing.T) {
	got := renderNode(t, emptystate.EmptyState(emptystate.EmptyStateOpts{
		Variant: emptystate.VariantFiltered,
	}))
	if !strings.Contains(got, emptystate.DefaultFilteredTitle) {
		t.Errorf("expected filtered title %q\n got: %s", emptystate.DefaultFilteredTitle, got)
	}
	if !strings.Contains(got, emptystate.DefaultFilteredDescription) {
		t.Errorf("expected filtered description %q\n got: %s", emptystate.DefaultFilteredDescription, got)
	}
	if !strings.Contains(got, "empty-state-title") {
		t.Errorf("missing empty-state-title class\n got: %s", got)
	}
}

// TestEmptyState_FilteredVariantExplicitTitleOverridesDefault verifies that
// an explicit Title on VariantFiltered wins over the default copy.
func TestEmptyState_FilteredVariantExplicitTitleOverridesDefault(t *testing.T) {
	got := renderNode(t, emptystate.EmptyState(emptystate.EmptyStateOpts{
		Title:   "Custom empty",
		Variant: emptystate.VariantFiltered,
	}))
	if !strings.Contains(got, "Custom empty") {
		t.Errorf("expected custom title\n got: %s", got)
	}
	if strings.Contains(got, emptystate.DefaultFilteredTitle) {
		t.Errorf("default filtered title leaked through explicit Title\n got: %s", got)
	}
}

// TestEmptyState_FilteredVariantExplicitDescriptionOverridesDefault verifies
// that an explicit Description on VariantFiltered wins over the default copy.
func TestEmptyState_FilteredVariantExplicitDescriptionOverridesDefault(t *testing.T) {
	got := renderNode(t, emptystate.EmptyState(emptystate.EmptyStateOpts{
		Description: "Custom description.",
		Variant:     emptystate.VariantFiltered,
	}))
	if !strings.Contains(got, "Custom description.") {
		t.Errorf("expected custom description\n got: %s", got)
	}
	if strings.Contains(got, emptystate.DefaultFilteredDescription) {
		t.Errorf("default filtered description leaked through explicit Description\n got: %s", got)
	}
}

// TestEmptyState_NoDataVariantIsBackCompatWithZeroVariant verifies that
// VariantNoData and the zero Variant both supply the same "no-data" copy
// when Title is set explicitly — byte-identical to each other.
func TestEmptyState_NoDataVariantIsBackCompatWithZeroVariant(t *testing.T) {
	withVariant := renderNode(t, emptystate.EmptyState(emptystate.EmptyStateOpts{
		Title:   "X",
		Variant: emptystate.VariantNoData,
	}))
	withoutVariant := renderNode(t, emptystate.EmptyState(emptystate.EmptyStateOpts{
		Title: "X",
	}))
	if withVariant != withoutVariant {
		t.Fatalf("VariantNoData must be byte-identical to the zero-Variant case when Title is explicit\n"+
			" with:    %s\n without: %s", withVariant, withoutVariant)
	}
}

// TestEmptyState_NoDataVariantDefaultCopy verifies that VariantNoData with
// no explicit Title/Description supplies the documented no-data copy.
func TestEmptyState_NoDataVariantDefaultCopy(t *testing.T) {
	got := renderNode(t, emptystate.EmptyState(emptystate.EmptyStateOpts{
		Variant: emptystate.VariantNoData,
	}))
	if !strings.Contains(got, emptystate.DefaultNoDataTitle) {
		t.Errorf("expected no-data title %q\n got: %s", emptystate.DefaultNoDataTitle, got)
	}
	if !strings.Contains(got, emptystate.DefaultNoDataDescription) {
		t.Errorf("expected no-data description %q\n got: %s", emptystate.DefaultNoDataDescription, got)
	}
	// Verify the title heading is not empty (the WCAG defect from issue #985).
	emptyH2 := `<h2 class="text-sm font-medium text-zinc-700 dark:text-zinc-300 empty-state-title"></h2>`
	if strings.Contains(got, emptyH2) {
		t.Errorf("no-data variant emitted an empty <h2> (WCAG empty-heading defect)\n got: %s", got)
	}
}

// TestEmptyState_ZeroValueDefaultCopy verifies that EmptyState{} (zero Variant,
// zero Title/Description) renders the "no-data" copy — zero Variant maps to
// VariantNoData.
func TestEmptyState_ZeroValueDefaultCopy(t *testing.T) {
	got := renderNode(t, emptystate.EmptyState(emptystate.EmptyStateOpts{}))
	if !strings.Contains(got, emptystate.DefaultNoDataTitle) {
		t.Errorf("expected no-data title %q for zero-Variant EmptyState\n got: %s", emptystate.DefaultNoDataTitle, got)
	}
}

// TestEmptyState_NoDataVariantExplicitTitleOverridesDefault verifies that
// an explicit Title on VariantNoData wins over the default "no-data" copy.
func TestEmptyState_NoDataVariantExplicitTitleOverridesDefault(t *testing.T) {
	const customTitle = "My custom empty state"
	got := renderNode(t, emptystate.EmptyState(emptystate.EmptyStateOpts{
		Title:   customTitle,
		Variant: emptystate.VariantNoData,
	}))
	if !strings.Contains(got, customTitle) {
		t.Errorf("expected explicit title %q\n got: %s", customTitle, got)
	}
	if strings.Contains(got, emptystate.DefaultNoDataTitle) {
		t.Errorf("default no-data title leaked through when explicit Title set\n got: %s", got)
	}
}

// TestEmptyState_NoDataVariantExplicitDescriptionOverridesDefault verifies
// that an explicit Description on VariantNoData wins over the default.
func TestEmptyState_NoDataVariantExplicitDescriptionOverridesDefault(t *testing.T) {
	const customDesc = "Get started by clicking the button below."
	got := renderNode(t, emptystate.EmptyState(emptystate.EmptyStateOpts{
		Title:       "Something",
		Description: customDesc,
		Variant:     emptystate.VariantNoData,
	}))
	if !strings.Contains(got, customDesc) {
		t.Errorf("expected explicit description %q\n got: %s", customDesc, got)
	}
	if strings.Contains(got, emptystate.DefaultNoDataDescription) {
		t.Errorf("default no-data description leaked through when explicit Description set\n got: %s", got)
	}
}

// TestEmptyState_FilteredDistinctFromNoData verifies that VariantFiltered
// renders distinct copy from VariantNoData when neither has explicit
// Title/Description.
func TestEmptyState_FilteredDistinctFromNoData(t *testing.T) {
	filtered := renderNode(t, emptystate.EmptyState(emptystate.EmptyStateOpts{
		Variant: emptystate.VariantFiltered,
	}))
	noData := renderNode(t, emptystate.EmptyState(emptystate.EmptyStateOpts{
		Variant: emptystate.VariantNoData,
	}))
	if filtered == noData {
		t.Fatalf("filtered and no-data variants must produce distinct output\n got: %s", filtered)
	}
}

// ─────────────────────────── TitleAs heading level tests ─────────────────────

// TestEmptyState_DefaultTitleAsH2 verifies that TitleAs zero value produces
// an <h2> (composition-safe default, issue #1136).
func TestEmptyState_DefaultTitleAsH2(t *testing.T) {
	got := renderNode(t, emptystate.EmptyState(emptystate.EmptyStateOpts{
		Title: "Some title",
	}))
	if !strings.Contains(got, "<h2 ") {
		t.Errorf("expected <h2> for zero TitleAs\n got: %s", got)
	}
	if strings.Contains(got, "<h1 ") || strings.Contains(got, "<h3 ") {
		t.Errorf("unexpected heading level\n got: %s", got)
	}
}

// TestEmptyState_TitleAs3 verifies that TitleAs=3 renders the title as <h3>.
func TestEmptyState_TitleAs3(t *testing.T) {
	got := renderNode(t, emptystate.EmptyState(emptystate.EmptyStateOpts{
		Title:   "Some title",
		TitleAs: 3,
	}))
	if !strings.Contains(got, "<h3 ") {
		t.Errorf("expected <h3> for TitleAs=3\n got: %s", got)
	}
}

// TestEmptyState_InvalidTitleAsFallsBackTo2 verifies that out-of-range TitleAs
// values (0, -1, 7, 99) all fall back to heading level 2.
func TestEmptyState_InvalidTitleAsFallsBackTo2(t *testing.T) {
	for _, level := range []int{0, -1, 7, 99} {
		got := renderNode(t, emptystate.EmptyState(emptystate.EmptyStateOpts{
			Title:   "Hero",
			TitleAs: level,
		}))
		if !strings.Contains(got, "<h2 ") {
			t.Errorf("TitleAs=%d: expected <h2> fallback\n got: %s", level, got)
		}
	}
}

// TestEmptyState_EmbeddedDefaultsToH3 pins the design property behind the
// embedded-child-section outline fix: an EmptyState marked Embedded (parent
// section already owns an <h2>) with TitleAs left at its zero value must render
// its heading at <h3>, NOT a second sibling <h2> that corrupts the outline.
// N>=2: exercised across two variants (explicit title + default no-data copy)
// so the embedded default is asserted on more than a single shape.
func TestEmptyState_EmbeddedDefaultsToH3(t *testing.T) {
	cases := []emptystate.EmptyStateOpts{
		{Title: "No appointments yet", Embedded: true},
		{Embedded: true}, // default no-data copy, still embedded
	}
	for i, opts := range cases {
		got := renderNode(t, emptystate.EmptyState(opts))
		if !strings.Contains(got, "<h3 ") {
			t.Errorf("case %d: Embedded empty state must nest its heading at <h3>\n got: %s", i, got)
		}
		if strings.Contains(got, "<h2 ") {
			t.Errorf("case %d: Embedded empty state must NOT emit an <h2> (would be a sibling of the parent section's own <h2>)\n got: %s", i, got)
		}
	}
}

// TestEmptyState_NonEmbeddedStaysH2 is the control: without Embedded the
// composition-safe <h2> default is unchanged, so top-level list-page empty
// states keep their valid h1 → h2 outline and no existing call site regresses.
func TestEmptyState_NonEmbeddedStaysH2(t *testing.T) {
	got := renderNode(t, emptystate.EmptyState(emptystate.EmptyStateOpts{
		Title: "No data",
	}))
	if !strings.Contains(got, "<h2 ") {
		t.Errorf("non-embedded empty state must keep the <h2> default\n got: %s", got)
	}
	if strings.Contains(got, "<h3 ") {
		t.Errorf("non-embedded empty state must NOT drop to <h3>\n got: %s", got)
	}
}

// TestEmptyState_ExplicitTitleAsWinsOverEmbedded pins that an explicit non-zero
// TitleAs always overrides the Embedded default — Embedded only supplies the
// default level when TitleAs is unset.
func TestEmptyState_ExplicitTitleAsWinsOverEmbedded(t *testing.T) {
	got := renderNode(t, emptystate.EmptyState(emptystate.EmptyStateOpts{
		Title:    "Explicit",
		Embedded: true,
		TitleAs:  4,
	}))
	if !strings.Contains(got, "<h4 ") {
		t.Errorf("explicit TitleAs=4 must win over Embedded's h3 default\n got: %s", got)
	}
}

// ─────────────────────────── optional-field tests ────────────────────────────

// TestEmptyState_NoIconOmitsIconWrapper verifies that nil Icon does not emit
// any "empty-state-icon" wrapper.
func TestEmptyState_NoIconOmitsIconWrapper(t *testing.T) {
	got := renderNode(t, emptystate.EmptyState(emptystate.EmptyStateOpts{
		Title: "No icon",
	}))
	if strings.Contains(got, "empty-state-icon") {
		t.Errorf("nil Icon should not emit empty-state-icon wrapper\n got: %s", got)
	}
}

// TestEmptyState_IconPresent verifies that a non-nil Icon emits the
// "empty-state-icon" wrapper containing the icon node.
func TestEmptyState_IconPresent(t *testing.T) {
	got := renderNode(t, emptystate.EmptyState(emptystate.EmptyStateOpts{
		Title: "With icon",
		Icon:  view.Icon{Name: view.IconSearch, Size: 24},
	}))
	if !strings.Contains(got, "empty-state-icon") {
		t.Errorf("non-nil Icon should emit empty-state-icon wrapper\n got: %s", got)
	}
	if !strings.Contains(got, "<svg") {
		t.Errorf("expected <svg> from Icon node\n got: %s", got)
	}
}

// TestEmptyState_NoActionOmitsActionWrapper verifies that nil Action does not
// emit any "empty-state-action" wrapper.
func TestEmptyState_NoActionOmitsActionWrapper(t *testing.T) {
	got := renderNode(t, emptystate.EmptyState(emptystate.EmptyStateOpts{
		Title: "No action",
	}))
	if strings.Contains(got, "empty-state-action") {
		t.Errorf("nil Action should not emit empty-state-action wrapper\n got: %s", got)
	}
}

// TestEmptyState_ActionPresent verifies that a non-nil Action emits the
// "empty-state-action" wrapper containing the action node.
func TestEmptyState_ActionPresent(t *testing.T) {
	got := renderNode(t, emptystate.EmptyState(emptystate.EmptyStateOpts{
		Title:  "With action",
		Action: view.Button{Label: "Go", Kind: view.ButtonAction},
	}))
	if !strings.Contains(got, "empty-state-action") {
		t.Errorf("non-nil Action should emit empty-state-action wrapper\n got: %s", got)
	}
	if !strings.Contains(got, "<button") {
		t.Errorf("expected <button> from Button action node\n got: %s", got)
	}
}

// TestEmptyState_DescriptionPresentWhenResolved pins the both-empty default
// rule (compact empty states): variant default copy fills in only when
// NEITHER Title nor Description is set explicitly. An explicit Title alone
// renders a title-only row — the package no longer back-fills the generic
// "Create your first item to get started." beside it (previously call sites
// had to suppress it with filler description text).
func TestEmptyState_DescriptionPresentWhenResolved(t *testing.T) {
	// Both empty → variant defaults supply title AND description.
	got := renderNode(t, emptystate.EmptyState(emptystate.EmptyStateOpts{}))
	if !strings.Contains(got, "<p ") {
		t.Errorf("expected <p> for the both-empty variant-default description\n got: %s", got)
	}
	// Explicit Title alone → title-only, no default description injected.
	got = renderNode(t, emptystate.EmptyState(emptystate.EmptyStateOpts{
		Title: "Resolved title only",
	}))
	if strings.Contains(got, "<p ") {
		t.Errorf("explicit Title alone must render title-only (no default description)\n got: %s", got)
	}
	// Explicit Description alone → description-only; the empty resolved title
	// omits the heading entirely (never an empty <hN> — the #985 defect).
	got = renderNode(t, emptystate.EmptyState(emptystate.EmptyStateOpts{
		Description: "Only a description.",
	}))
	if strings.Contains(got, "<h2") || strings.Contains(got, "<h3") {
		t.Errorf("explicit Description alone must not emit an empty heading\n got: %s", got)
	}
	if !strings.Contains(got, "Only a description.") {
		t.Errorf("explicit Description alone must still render the paragraph\n got: %s", got)
	}
}

// ─────────────────────────── Class-merge tests ────────────────────────────────

// TestEmptyState_ClassApplied verifies that the caller's Class is reflected
// in the outer wrapper's class string.
func TestEmptyState_ClassApplied(t *testing.T) {
	got := renderNode(t, emptystate.EmptyState(emptystate.EmptyStateOpts{
		Title: "Classed",
		Class: "my-custom-class",
	}))
	if !strings.Contains(got, "my-custom-class") {
		t.Errorf("expected caller Class 'my-custom-class' in output\n got: %s", got)
	}
}

// TestEmptyState_DefaultClassPresent verifies that the base "empty-state"
// hook class is always present on the outer wrapper.
func TestEmptyState_DefaultClassPresent(t *testing.T) {
	got := renderNode(t, emptystate.EmptyState(emptystate.EmptyStateOpts{
		Title: "Base class check",
	}))
	if !strings.Contains(got, "empty-state") {
		t.Errorf("expected 'empty-state' base class in outer wrapper\n got: %s", got)
	}
}

// TestEmptyState_DuplicatePyTokenNotEmitted verifies that TailwindMergeClass
// deduplicates a py-* token that conflicts with the base class.  When the
// caller passes py-12 (same as the base), the output should contain py-12
// exactly once — not twice.
func TestEmptyState_DuplicatePyTokenNotEmitted(t *testing.T) {
	got := renderNode(t, emptystate.EmptyState(emptystate.EmptyStateOpts{
		Title: "Dedup check",
		Class: "py-12",
	}))
	count := strings.Count(got, "py-12")
	if count != 1 {
		t.Errorf("expected py-12 exactly once (TailwindMergeClass dedup), got %d occurrences\n got: %s", count, got)
	}
}

// ─────────────────────────── returned-node type tests ────────────────────────

// TestEmptyState_ReturnsSectionDiv verifies that EmptyState returns a
// view.Section with Tag == SectionDiv (renders as <div>).
func TestEmptyState_ReturnsSectionDiv(t *testing.T) {
	n := emptystate.EmptyState(emptystate.EmptyStateOpts{Title: "T"})
	s, ok := n.(view.Section)
	if !ok {
		t.Fatalf("EmptyState returned %T, want view.Section", n)
	}
	if s.Tag != view.SectionDiv {
		t.Errorf("Tag = %q, want SectionDiv (%q)", s.Tag, view.SectionDiv)
	}
}
