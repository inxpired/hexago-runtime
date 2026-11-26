// Package emptystate provides the Tier-2 builder for the EmptyState UI
// component: a compact single-line row used for "no data yet" and "no filter
// results" placeholder regions.
//
// # Usage
//
// Call [EmptyState] with an [EmptyStateOpts] value to get a [view.Node]:
//
//	import "github.com/inxpired/hexago-runtime/view/emptystate"
//
//	node := emptystate.EmptyState(emptystate.EmptyStateOpts{
//	    Title:       "No projects yet",
//	    Description: "Create your first project to get started.",
//	})
//
// The returned node is a [view.Section] tree composed from Tier-1 atomics
// ([view.Section], [view.Heading], [view.Paragraph], [view.Text]) — an
// empty-state card is pure Tier-1-atomic composition, so per the tier
// principle (see the [github.com/inxpired/hexago-runtime/view] package
// doc) it belongs in a Tier-2 builder, not the IR.
//
// # Variant semantics
//
// [EmptyStateOpts.Variant] distinguishes two semantically distinct empty
// states.  When [VariantNoData] (the zero value) or [VariantFiltered] is set
// and neither Title nor Description is provided explicitly, the package
// supplies variant-appropriate default copy.  Explicit Title/Description
// always win over the variant defaults.
//
// # Composition and class merging
//
// The outer wrapper class is computed with
// [github.com/inxpired/hexago-runtime/viewhelpers.TailwindMergeClass]
// so that caller-supplied [EmptyStateOpts.Class] tokens that conflict with
// the base set (e.g. py-12 overriding py-3) win without duplication.
//
// # The sole EmptyState abstraction
//
// The historical view.EmptyState IR type was removed in Phase 2 of the
// IR-tier tidy-up; this package is now the sole EmptyState abstraction.
// Byte-identity with the historical IR wire shape is verified by the golden
// tests in emptystate_test.go.
package emptystate

import (
	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/viewhelpers"
)

// Variant distinguishes the two semantically distinct empty states a list
// page can be in.  VariantNoData is the zero value for back-compatibility
// with call sites that do not set a Variant explicitly.
type Variant string

const (
	// VariantNoData is the first-time-empty variant: no items exist in the
	// system yet.  When neither [EmptyStateOpts.Title] nor
	// [EmptyStateOpts.Description] is set the package supplies the default
	// "No data yet" / "Create your first item to get started." copy.
	// This is the zero value so pre-existing call sites that omit Variant
	// implicitly select this path.
	VariantNoData Variant = "no-data"

	// VariantFiltered is the filter-results-empty variant: data exists but
	// the active filter returned nothing.  When neither
	// [EmptyStateOpts.Title] nor [EmptyStateOpts.Description] is set the
	// package supplies the default "No results found" / "Try adjusting your
	// filters or clearing your search." copy.
	VariantFiltered Variant = "filtered"
)

// Default copy strings supplied by the package when the caller does not
// provide explicit Title or Description values.  Exported so that test code
// can construct expected-output strings without duplicating the literals.
const (
	// DefaultNoDataTitle is the title rendered for [VariantNoData] when
	// [EmptyStateOpts.Title] is empty.
	DefaultNoDataTitle = "No data yet"
	// DefaultNoDataDescription is the description rendered for [VariantNoData]
	// when [EmptyStateOpts.Description] is empty.
	DefaultNoDataDescription = "Create your first item to get started."
	// DefaultFilteredTitle is the title rendered for [VariantFiltered] when
	// [EmptyStateOpts.Title] is empty.
	DefaultFilteredTitle = "No results found"
	// DefaultFilteredDescription is the description rendered for
	// [VariantFiltered] when [EmptyStateOpts.Description] is empty.
	DefaultFilteredDescription = "Try adjusting your filters or clearing your search."
)

// base CSS strings — kept package-private; consumers style via the
// "empty-state*" class family that the public constants above expose.
//
// The layout is a COMPACT SINGLE-LINE ROW — muted icon · title
// (· description) · action pushed to the right edge — not a ~180px stacked
// dashed card, which turns a sparse record page into a stack of giant empty
// boxes. The row keeps the "nothing here yet" affordance at ~44px. The dashed border
// is retained as the placeholder cue, slimmed to the row.
//
// Each visible string carries its dark: variant inline (right after the
// light-mode token) so the emitted UTILITY class wins over the chrome kit's
// `.empty-state*` @apply component rules in dark mode. Without the dark:
// utility the light-only token (e.g. text-zinc-700) — which always applies —
// overrides the semantic class's dark rule from the utilities layer, producing
// a dark-on-dark WCAG 1.4.3 failure (invisible title, ~1.0 contrast). The dark
// palette (zinc-300 title, zinc-400 description, zinc-700 border, zinc-800/30
// panel) matches the chrome shell (scaffold/ui_chrome/.../shell.go.tmpl). These
// literals are scanned by the chrome kit's `view/**` content glob, so
// every dark: utility survives Tailwind's purge — the wrapper's dark:bg-zinc-800/30
// is emitted from here (it is not otherwise referenced as a standalone utility).
const (
	baseWrapperClass     = "flex items-center gap-2.5 text-left px-4 py-3 rounded-lg border border-dashed border-zinc-300 dark:border-zinc-700 bg-zinc-50 dark:bg-zinc-800/30"
	baseTitleClass       = "text-sm font-medium text-zinc-700 dark:text-zinc-300"
	baseDescriptionClass = "text-sm text-zinc-500 dark:text-zinc-400"
	baseIconClass        = "text-zinc-400 shrink-0"
	baseActionClass      = "ml-auto shrink-0 text-sm"
)

// EmptyStateOpts configures the content and layout of an EmptyState card.
//
// Zero-value defaults:
//   - [Variant] defaults to [VariantNoData]: supplies "No data yet" copy when
//     Title and Description are both empty.
//   - [TitleAs] defaults to 2: the title is rendered as an <h2> element, which
//     keeps a generated list page's h1 → h2 heading outline valid when the
//     collection is empty.  Set TitleAs explicitly when the EmptyState is
//     composed under a deeper heading context.  Values outside [1,6] fall back
//     to 2 silently.
//   - [Embedded] defaults to false.  Set it true (leaving TitleAs zero) when
//     the empty state renders inside a parent section that already owns an
//     <h2>, so the heading nests at <h3> instead of emitting a second sibling
//     <h2>.
type EmptyStateOpts struct {
	// Title is the headline text.  When BOTH Title and Description are
	// empty, the package supplies variant-appropriate default copy for both
	// (see [Variant]).  Setting either field explicitly disables the
	// defaults entirely — an explicit Title with an empty Description
	// renders a title-only empty state (the compact embed-section shape).
	Title string

	// Description is the supporting paragraph text.  Defaulting follows the
	// both-empty rule described on [EmptyStateOpts.Title].  The paragraph is
	// omitted entirely when the resolved description is empty.
	Description string

	// Icon is an optional node rendered above the title — typically a
	// [view.Icon] or [view.SVG].  Nil omits the icon wrapper.
	Icon view.Node

	// Action is an optional node rendered below the description — typically a
	// [view.Button] or [view.Link], or a [view.Section] wrapping multiple
	// actions.  Nil omits the action wrapper.
	Action view.Node

	// Class is appended to the default wrapper class set via
	// [viewhelpers.TailwindMergeClass] so conflicting tokens (e.g. py-24
	// overriding the base py-3) win without duplication.  Empty Class leaves
	// the default wrapper class unchanged.
	Class string

	// TitleAs selects the title heading level.  2 (default, zero value) renders
	// <h2>, keeping the h1 → h2 heading outline valid on a generated list page.
	// Set TitleAs explicitly when the EmptyState is inside a section that
	// already has an h2.  Values outside [1,6] fall back to 2 silently
	// (issue #1136).
	//
	// [Embedded] is the declarative shorthand for the common "one level deeper"
	// case: an EmptyState rendered inside a parent section that already owns an
	// <h2> heading (e.g. an entity detail page's embedded child-section) must
	// nest its own heading at <h3> so the outline reads h1 → h2 → h3 rather than
	// emitting a second sibling <h2>.  When Embedded is true and TitleAs is left
	// at its zero value the heading defaults to level 3; an explicit non-zero
	// TitleAs still wins over Embedded.
	TitleAs int

	// Embedded marks this EmptyState as nested inside a parent section that
	// already carries an <h2> heading — the entity detail page's embedded
	// child-section case.  A top-level list page has an <h1> page title, so its
	// empty state's default <h2> keeps the outline valid; but the SAME list
	// fragment reused inside a parent's <h2> child-section must drop one level
	// to <h3> or it emits a second sibling <h2>, corrupting the heading outline
	// (WCAG 1.3.1 / heading-order).  When Embedded is true and [TitleAs] is the
	// zero value the resolved heading level is 3; an explicit TitleAs always
	// wins.  Non-embedded (the zero value) keeps the composition-safe <h2>
	// default so no existing call site changes.
	Embedded bool

	// Variant selects the semantic variant.  [VariantNoData] (zero value,
	// back-compat) for first-time-empty; [VariantFiltered] for
	// filter-results-empty.  See [Variant] for default-copy semantics.
	Variant Variant
}

// EmptyState returns a [view.Node] rendering a compact single-line
// empty-state row composed from Tier-1 atomics.  The returned node is a
// [view.Section] with tag <div> whose child anatomy is:
//
//  1. [optional] <div class="text-zinc-400 shrink-0 empty-state-icon">{Icon}</div>
//  2. [omitted when the resolved Title is empty] <hN class="text-sm font-medium text-zinc-700 dark:text-zinc-300 empty-state-title">{Title}</hN>
//  3. [optional] <p class="text-sm text-zinc-500 dark:text-zinc-400 empty-state-description">{Description}</p>
//  4. [optional] <div class="ml-auto shrink-0 text-sm empty-state-action">{Action}</div>
//
// The outer wrapper class is computed by merging the base class set with
// [EmptyStateOpts.Class] via [viewhelpers.TailwindMergeClass].
//
// The heading level N is [EmptyStateOpts.TitleAs] normalized to [1,6];
// zero and out-of-range values default to 2 (h2), or to 3 (h3) when
// [EmptyStateOpts.Embedded] is set and TitleAs is left at its zero value.
//
// When [EmptyStateOpts.Variant] is set and neither Title nor Description is
// explicitly provided, variant-appropriate default copy is used.  Explicit
// Title/Description always take precedence.
func EmptyState(opts EmptyStateOpts) view.Node {
	// --- resolve copy ---
	// Variant default copy applies only when NEITHER Title nor Description is
	// provided explicitly — exactly the documented contract ("when … neither
	// Title nor Description is provided explicitly, the package supplies
	// variant-appropriate default copy"). A caller that sets Title alone gets
	// a title-only empty state (the compact single-line row for embed
	// sections); previously the package back-filled the generic
	// "Create your first item to get started." beside an explicit Title,
	// which call sites had to suppress with filler description text.
	title := opts.Title
	description := opts.Description
	if title == "" && description == "" {
		switch opts.Variant {
		case VariantFiltered:
			title = DefaultFilteredTitle
			description = DefaultFilteredDescription
		default:
			// VariantNoData and the zero value both map to the no-data path.
			title = DefaultNoDataTitle
			description = DefaultNoDataDescription
		}
	}

	// --- resolve heading level ---
	// Zero TitleAs means "use the default": <h2> for a top-level empty state
	// (h1 → h2 on a list page), or <h3> when Embedded flags a parent section
	// that already owns an <h2> (h1 → h2 → h3 on a detail page's child
	// section). An explicit non-zero TitleAs always wins over Embedded.
	titleLevel := opts.TitleAs
	if titleLevel == 0 && opts.Embedded {
		titleLevel = 3
	}
	if titleLevel < 1 || titleLevel > 6 {
		titleLevel = 2
	}

	// --- outer wrapper class (TailwindMerge so caller Class can override base tokens) ---
	wrapperClass := viewhelpers.TailwindMergeClass("empty-state "+baseWrapperClass, opts.Class)

	// --- build children ---
	var children []view.Node

	if opts.Icon != nil {
		children = append(children, view.Section{
			Tag:      view.SectionDiv,
			Class:    baseIconClass + " empty-state-icon",
			Children: []view.Node{opts.Icon},
		})
	}

	// A resolved-empty title (a caller that sets Description alone under the
	// both-empty default rule) omits the heading entirely — an empty <hN> is
	// the WCAG empty-heading defect (#985), never emitted.
	if title != "" {
		children = append(children, view.Heading{
			Level: titleLevel,
			Class: baseTitleClass + " empty-state-title",
			Text:  title,
		})
	}

	if description != "" {
		children = append(children, view.Paragraph{
			Class:    baseDescriptionClass + " empty-state-description",
			Children: []view.Node{view.Text{Value: description}},
		})
	}

	if opts.Action != nil {
		children = append(children, view.Section{
			Tag:      view.SectionDiv,
			Class:    baseActionClass + " empty-state-action",
			Children: []view.Node{opts.Action},
		})
	}

	return view.Section{
		Tag:      view.SectionDiv,
		Class:    wrapperClass,
		Children: children,
	}
}
