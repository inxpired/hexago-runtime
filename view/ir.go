// Package view defines the Intermediate Representation (IR) that HTMX
// handlers build and renderers emit as HTML.
//
// IR is the single source of truth for rendering: handlers never touch
// html/template, never concatenate markup strings, never embed raw HTML.
// They construct typed node values and hand them to a Renderer. That is
// what lets the same builders drive both the runtime html/template
// backend (shipped) and a future compiled Templ backend with no changes
// to handler code or builders.
//
// v0 is intentionally small. New node kinds require a coordinated change
// across every renderer plus a conformance fixture. That cost is the
// price of dual-backend parity — accept it before adding.
//
// # The tier principle
//
// The IR carries exactly two tiers, and a component belongs in Tier 1
// only if it cannot be built from Tier 1:
//
//   - Tier 1 (IR node, defined in this file) — an irreducible primitive
//     the renderer dispatches natively: 1:1 with an HTML element or
//     backed by an irreducible native-element semantic (Modal's
//     <dialog> focus-trap, Accordion's <details>/<summary> disclosure).
//   - Tier 2 (builder subpackage under view/) — anything
//     expressible as a composition of Tier-1 atomics. Pagination,
//     FilterBar, EmptyState, and LoadingState are Tier-2 builders
//     (view/pagination, .../filterbar, .../emptystate,
//     .../loadingstate) — they were demoted out of the IR in the
//     IR-tier tidy-up because each is pure atomic composition with no
//     irreducible native semantics. The 16 marketing builders
//     (sectionhero, bentogrid, …) are Tier 2 by the same rule.
//
// A new component is Tier 1 only if it cannot be built from Tier 1.
// When in doubt it is Tier 2 — adding an IR node is a coordinated
// change across every renderer and is reserved for genuine primitives.
//
// Issue #427 (the real-world template gap catalog) closed the long-tail
// of common workarounds with one wave of additions: Link.Attrs,
// Button.Children, Form.Enctype + auto-detect, Field.Multiple/Pattern/
// MinLength/MaxLength/ListID, SVG.Attrs, HTMXBehavior extensions
// (Confirm/Vals/Boost/Indicator/Encoding/Sync/Disinherit), the
// SectionButton tag entry, plus the new Modal/Datalist/Image/Avatar
// primitives.
package view

// Node is the sealed marker implemented by every IR type. The method is
// unexported so the set of node kinds can only grow from inside this
// package; downstream code cannot introduce new node types.
type Node interface {
	node()
}

// Page is the root of a full HTML document. Renderers emit <!doctype
// html> and a complete <html><head><body> shell.
//
// Meta, when non-nil, instructs the renderer to emit a typed set of
// `<meta>` and `<link rel="canonical">` tags inside the document head
// AFTER the user's Page.Head nodes — the user's manually-declared head
// content wins by appearing first. nil Meta is the back-compat default
// for all pre-existing callers (no extra metadata emitted, byte-stable).
//
// See PageMeta for the field-level contract.
type Page struct {
	Title string
	Lang  string
	// Dir is the text direction. When non-empty the renderer emits dir="..." on
	// the <html> element ("rtl", "ltr", "auto"). Empty omits the attribute — LTR
	// default stays byte-stable for all existing callers.
	Dir  string
	Head []Node
	Body []Node
	Meta *PageMeta
}

func (Page) node() {}

// PageMeta is the typed SEO / OpenGraph / JSON-LD metadata block for a
// Page. Wire it as `Page.Meta = &view.PageMeta{...}` to opt in; nil
// keeps the back-compat shape (no extra meta).
//
// Field semantics:
//
//   - Viewport: controls the `<meta name="viewport" content="...">` tag.
//     When PageMeta is set and Viewport is empty, the default
//     "width=device-width, initial-scale=1" is emitted automatically.
//     Pass an explicit value to override (e.g. "width=device-width,
//     initial-scale=1, viewport-fit=cover"). To suppress the viewport
//     meta entirely, add `view.Meta{Name:"viewport", Content:"..."}` to
//     Page.Head instead of using PageMeta (Page.Head tags appear before
//     PageMeta-derived tags, so the hand-declared tag wins by position).
//   - Title: when non-empty, used as the `og:title` content (overrides
//     Page.Title for the OpenGraph tag only — the `<title>` element
//     still reflects Page.Title). When empty, `og:title` falls back to
//     Page.Title. og:title is ALWAYS emitted when Meta != nil so an
//     opt-in metadata block reliably advertises a title to crawlers.
//   - Description: when non-empty, emits `<meta name="description"
//     content="...">` and `<meta name="twitter:description" content="...">`.
//   - Canonical: when non-empty, emits `<link rel="canonical" href="...">`.
//   - OGURL: when non-empty, emits `<meta property="og:url" content="...">`.
//     Use the canonical page URL here; Canonical and OGURL are independent
//     (canonical is a hint to crawlers about the preferred URL for
//     deduplication; og:url is the URL shared in the social-graph object).
//   - OGImage: when non-empty, emits `<meta property="og:image"
//     content="...">` and `<meta name="twitter:image" content="...">`.
//   - OGType: when non-empty, emits `<meta property="og:type" content="...">`.
//   - NoIndex: when true, emits `<meta name="robots" content="noindex">`.
//   - NoFollow: when true, adds "nofollow" to the robots meta content. Combined
//     with NoIndex the renderer emits one
//     `<meta name="robots" content="noindex,nofollow">` tag; alone it emits
//     `<meta name="robots" content="nofollow">`. Completes the NoFollow residual
//     of issue #2656 (og:description half shipped in #2711).
//   - JSONLD: when non-nil, emits `<script type="application/ld+json">{json}</script>`
//     by marshalling the value with encoding/json. Map keys are sorted
//     by encoding/json; struct fields render in declaration order.
//     Marshal errors are silently skipped — the renderer never fails a
//     page render because of bad JSON-LD shape; the rest of the head
//     still emits.
//
// Twitter card tags are always emitted when PageMeta is set:
// twitter:card is "summary_large_image" when OGImage is non-empty and
// "summary" otherwise; twitter:title mirrors the resolved og:title
// value. twitter:description and twitter:image are emitted only when
// the corresponding fields are non-empty.
//
// Emission order is fixed (viewport → description → canonical →
// og:title → og:url → og:image → og:type → twitter:card →
// twitter:title → twitter:description → twitter:image → robots →
// JSON-LD) for byte-stable output. The robots meta consolidates
// NoIndex and NoFollow into a single tag.
// PageMeta-derived tags are emitted AFTER the user's Page.Head nodes,
// so a user who hand-declared the same meta in Page.Head wins by
// appearing first. In practice consumers shouldn't double-declare —
// the typed PageMeta block IS the documented place for these tags;
// callers who pass Meta != nil should not also wire raw Meta nodes
// for the same axes.
type PageMeta struct {
	Viewport    string
	Title       string
	Description string
	Canonical   string
	OGURL       string
	OGImage     string
	OGType      string
	NoIndex     bool
	NoFollow    bool
	JSONLD      any
}

// Fragment is the root of an htmx partial response: bare inner markup,
// no document shell. ID becomes the wrapping element's id attribute
// when non-empty; htmx swaps into that id on the client.
//
// Attrs is the optional escape hatch for arbitrary attributes the IR
// doesn't model on the wrapping <div>. The load-bearing use case is a
// swap region that must announce its content changes to assistive
// technology: an htmx list-mutation target (hx-swap="outerHTML" on the
// Fragment's id) carries `aria-live="polite"` here so screen readers
// hear create/update/delete list refreshes without receiving focus
// (WCAG 4.1.3 Status Messages). `data-*`, Alpine bindings, and `role`
// are equally valid. Each entry renders as ` key="value"` after the id,
// in alphabetical key order (deterministic byte-stable output). Values
// are HTML-escaped for the double-quoted attribute context; keys are
// validated (issue #1082) — a key carrying an attribute-name-breakout
// byte (whitespace, quote, `=`, `>`, `<`, `/`, `&`, control) is dropped,
// not emitted. An `id` key in Attrs is dropped when ID is also set, so
// the wrapper never emits two id attributes (mirrors Section). Closes
// #3331.
type Fragment struct {
	ID       string
	Attrs    map[string]string
	Children []Node
}

func (Fragment) node() {}

// SectionTag is the bounded set of semantic containers. Free-form tag
// strings are refused on purpose: adding a new tag is an IR change, not
// a call-site decision.
//
// The set covers two families: full-block layout containers
// (div/section/article/aside/nav/main/header/footer) and the structural
// tags inside lists and tables (ul/ol/li/table/tr/td/th/tbody/thead/tfoot)
// plus the inline-grouping span. The list/table family lets apps emit
// semantic markup with custom Class hooks (e.g. a status-colored row)
// outside the closed-shape view.List / view.Table primitives.
type SectionTag string

const (
	// SectionDiv renders the section as a <div> block container.
	SectionDiv SectionTag = "div"
	// SectionSection renders the section as a <section> landmark element.
	SectionSection SectionTag = "section"
	// SectionArticle renders the section as an <article> self-contained content element.
	SectionArticle SectionTag = "article"
	// SectionAside renders the section as an <aside> complementary content element.
	SectionAside SectionTag = "aside"
	// SectionNav renders the section as a <nav> navigation landmark element.
	SectionNav SectionTag = "nav"
	// SectionMain renders the section as a <main> primary content landmark element.
	SectionMain SectionTag = "main"
	// SectionHeader renders the section as a <header> introductory content element.
	SectionHeader SectionTag = "header"
	// SectionFooter renders the section as a <footer> contentinfo element.
	SectionFooter SectionTag = "footer"
	// SectionUl renders the section as an unordered list <ul> element.
	SectionUl SectionTag = "ul"
	// SectionOl renders the section as an ordered list <ol> element.
	// Use this when list items carry inherent sequential meaning (e.g. a
	// numbered table-of-contents, a ranked list, a step sequence) so that
	// screen readers convey item position and total count — satisfying
	// WCAG 1.3.1 (Info and Relationships).
	SectionOl SectionTag = "ol"
	// SectionLi renders the section as a list item <li> element.
	SectionLi SectionTag = "li"
	// SectionTable renders the section as a <table> element.
	SectionTable SectionTag = "table"
	// SectionTr renders the section as a table row <tr> element.
	SectionTr SectionTag = "tr"
	// SectionTd renders the section as a table data cell <td> element.
	SectionTd SectionTag = "td"
	// SectionTh renders the section as a table header cell <th> element.
	SectionTh SectionTag = "th"
	// SectionTbody renders the section as a <tbody> table body group element.
	SectionTbody SectionTag = "tbody"
	// SectionThead renders the section as a <thead> table header group element.
	SectionThead SectionTag = "thead"
	// SectionTfoot renders the section as a <tfoot> table footer group element.
	SectionTfoot SectionTag = "tfoot"
	// SectionSpan renders the section as an inline <span> grouping element.
	SectionSpan SectionTag = "span"
	// SectionButton lets the Section escape-hatch render a `<button>`
	// with arbitrary `Attrs` — Alpine `@click`, custom data-* — without
	// dropping into RawHTML. Use the closed-shape `view.Button` when
	// the IR can model the button shape directly; reach for
	// SectionButton only when Button's Behavior + Attrs combination
	// can't carry the intent (e.g. an Alpine-driven dropdown trigger
	// that has no submit/htmx semantics).
	SectionButton SectionTag = "button"
	// SectionFigure renders the section as a semantic <figure> element.
	SectionFigure SectionTag = "figure"
	// SectionFigcaption renders the section as a <figcaption> element inside a <figure>.
	SectionFigcaption SectionTag = "figcaption"
	// SectionDl renders the section as a definition list <dl> element.
	// The generated detail pages use it for the 2-column label/value
	// field grid — a <dl> conveys the
	// term/description relationship to assistive technology (WCAG 1.3.1)
	// where a div-only grid would not.
	SectionDl SectionTag = "dl"
	// SectionDt renders the section as a definition term <dt> element
	// (the label half of a SectionDl pair).
	SectionDt SectionTag = "dt"
	// SectionDd renders the section as a definition description <dd>
	// element (the value half of a SectionDl pair). <dl> permits a
	// wrapping <div> around each dt/dd group, so a SectionDiv child of
	// SectionDl carrying one SectionDt + SectionDd is valid markup.
	SectionDd SectionTag = "dd"
)

// SectionRole is the bounded set of ARIA landmark / widget roles that
// can decorate a Section. Use this when the chosen `SectionTag`'s
// implicit semantic doesn't carry the right meaning — for example, a
// `SectionDiv` styled as a search landmark needs `Role: RoleSearch` so
// screen readers announce it correctly; an `aside` that hosts the
// page's primary navigation needs `Role: RoleNav`.
//
// Constants cover the standard ARIA landmark roles plus the handful of
// document-structure roles that legitimately overlay a generic tag.
// Empty SectionRole emits no `role` attribute (back-compat).
type SectionRole string

const (
	// RoleNav is the ARIA "navigation" landmark role for a primary navigation section.
	RoleNav SectionRole = "navigation"
	// RoleAside is the ARIA "complementary" landmark role for sidebar or supporting content.
	RoleAside SectionRole = "complementary"
	// RoleArticle is the ARIA "article" document-structure role for a self-contained composition.
	RoleArticle SectionRole = "article"
	// RoleMain is the ARIA "main" landmark role for the primary page content.
	RoleMain SectionRole = "main"
	// RoleHeader is the ARIA "banner" landmark role for a page-level header element.
	RoleHeader SectionRole = "banner"
	// RoleFooter is the ARIA "contentinfo" landmark role for a page-level footer element.
	RoleFooter SectionRole = "contentinfo"
	// RoleSection is the ARIA "region" landmark role for a named region of a page.
	RoleSection SectionRole = "region"
	// RoleBanner is the ARIA "banner" landmark role, equivalent to RoleHeader.
	RoleBanner SectionRole = "banner"
	// RoleContentinfo is the ARIA "contentinfo" landmark role, equivalent to RoleFooter.
	RoleContentinfo SectionRole = "contentinfo"
	// RoleSearch is the ARIA "search" landmark role for a site-wide or section-level search widget.
	RoleSearch SectionRole = "search"
	// RoleForm is the ARIA "form" landmark role for a region containing a form.
	RoleForm SectionRole = "form"
	// RoleNone removes any implicit ARIA role from the element, suppressing screen-reader announcements.
	RoleNone SectionRole = "none"
)

// Section groups children under a semantic container. Tag must be one
// of the SectionTag constants; Class and ID are plain strings the
// application's CSS owns.
//
// Role, when non-empty, emits an `role="..."` attribute carrying the
// ARIA landmark / widget role. Use this when the chosen SectionTag's
// implicit semantic doesn't carry the right meaning by itself (e.g.
// a SectionDiv used as a landmark gets `Role: RoleSearch`).
//
// Attrs is the optional escape hatch for arbitrary attributes the IR
// doesn't model (Alpine `x-data`, `data-*`, `aria-*`, etc.). Each
// key/value pair is emitted after the standard attributes; values are
// HTML-escaped. Keys are validated (issue #1082): a key containing a
// byte that would break out of attribute-name position — ASCII
// whitespace, `"`, `'`, `=`, `>`, `<`, `/`, `&`, or a control char —
// is dropped entirely rather than emitted (legitimate directive names
// like `@click` / `:class` / `hx-get` are unaffected).
type Section struct {
	Tag      SectionTag
	Class    string
	ID       string
	Role     SectionRole
	Attrs    map[string]string
	Children []Node
}

func (Section) node() {}

// Heading is h1–h6. Level outside [1,6] is a renderer error.
//
// Class is an optional CSS class string (e.g. Tailwind utility classes).
// Empty Class emits no class attribute (no extra whitespace).
//
// Children is the composition seam when the heading needs to wrap
// multiple nodes (icon SVG + label text, badge + label, etc.). When
// Children is non-empty the renderer emits each child inside the
// `<hN>` in order and IGNORES Text; when Children is empty the
// renderer falls back to Text (backward-compatible). Mixing both is
// a call-site smell — the renderer prefers Children silently.
//
// Attrs is the optional escape hatch for arbitrary attributes the IR
// doesn't model (data-*, aria-*, etc.). Each entry renders as
// ` key="value"` after the standard attributes, in alphabetical key
// order. Values are HTML-escaped; keys are validated (issue #1082) —
// a key carrying an attribute-name-breakout byte (whitespace, quote,
// `=`, `>`, `<`, `/`, `&`, control) is dropped, not emitted.
type Heading struct {
	Level    int
	Text     string
	Class    string
	Children []Node
	Attrs    map[string]string
}

func (Heading) node() {}

// Paragraph wraps inline content. Allowed children are Text, Inline,
// and Link — these are HTML5's phrasing-content kinds that legitimately
// appear inside `<p>`. Block-level children (Section, Heading, Form,
// Table, Card, List, etc.) are a renderer error: a real browser parser
// would auto-close the `<p>` before the block element, silently
// producing markup the IR never described — exactly the drift this
// whitelist exists to prevent.
//
// Link inside Paragraph is the supported pattern for prose with
// embedded anchors (e.g. brand footers, marketing copy with one
// inline reference). Use `Section{Tag: SectionDiv}` when you need a
// container that can hold genuinely block-level content.
//
// Class is an optional CSS class string. Empty Class emits no class
// attribute.
type Paragraph struct {
	Children []Node
	Class    string
}

func (Paragraph) node() {}

// Text is literal content. Always HTML-escaped by the renderer; never
// treated as markup.
type Text struct {
	Value string
}

func (Text) node() {}

// InlineStyle is the bounded set of inline formatters. No <mark>,
// <u>, <small>, etc. — add via an IR version bump, not ad-hoc.
type InlineStyle string

const (
	// InlineStrong renders the inline value wrapped in <strong> (bold emphasis).
	InlineStrong InlineStyle = "strong"
	// InlineEm renders the inline value wrapped in <em> (italic emphasis).
	InlineEm InlineStyle = "em"
	// InlineCode renders the inline value wrapped in <code> (monospace code span).
	InlineCode InlineStyle = "code"
)

// Inline is a bounded inline formatter around a plain string. Nesting
// arbitrary inline trees is out of scope for v0.
type Inline struct {
	Style InlineStyle
	Value string
}

func (Inline) node() {}

// List is ordered (<ol>) or unordered (<ul>). Items are rendered as
// <li>; each item may itself be any Node.
//
// Class is an optional CSS class on the wrapping <ul>/<ol>. Empty Class
// emits no class attribute.
type List struct {
	Ordered bool
	Items   []Node
	Class   string
}

func (List) node() {}

// Table is a rectangular grid. Columns are header labels (plain text);
// Rows are equal-length slices of cell Nodes. Ragged rows are a
// renderer error.
//
// Class is an optional CSS class on the wrapping <table>. Empty Class
// emits no class attribute.
//
// HeaderNodes overrides Columns when non-empty: each entry renders as
// the inner content of one <th>, allowing rich header content (sortable
// links with ↕/↑/↓ indicators, badge-decorated labels, etc.) instead of
// the default escaped-text label. When set, len(HeaderNodes) is the
// authoritative column count for row-length validation. Columns is kept
// for the common label-only case so existing call sites are unchanged.
//
// Caption, when non-empty, emits a <caption>...</caption> child as the
// first element inside the <table> — the WCAG 1.3.1 / 4.1.2 accessible
// name for a data table. Screen readers announce the caption when the
// user enters the table, so AT users know what the grid contains.
// Empty Caption emits no <caption> (backward compatible).
//
// AriaLabel, when non-empty, emits aria-label="..." on the <table>
// element. Use this instead of Caption when the table's accessible
// name should NOT be visible (Caption renders visibly; aria-label does
// not). When both are set the renderer emits both — valid HTML, but a
// call-site smell; prefer one. Empty AriaLabel emits no attribute.
//
// SortDirs, when non-empty, declares per-column sort state so the
// renderer emits aria-sort="ascending|descending|none" on the matching
// <th> (WCAG 4.1.2 — the chevron icon alone is invisible to AT). The
// slice is positional: SortDirs[i] decorates the i-th header cell
// (Columns[i] or HeaderNodes[i]). A shorter slice leaves later columns
// un-decorated; SortNone (the zero value) emits no attribute so a
// table with one sorted column only annotates that column. Empty
// SortDirs is fully backward compatible.
type Table struct {
	Columns     []string
	HeaderNodes []Node
	Rows        [][]Node
	Class       string
	Caption     string
	AriaLabel   string
	SortDirs    []SortDirection
}

func (Table) node() {}

// SortDirection is the bounded set of column sort states a Table can
// declare via Table.SortDirs. It maps to the WAI-ARIA aria-sort
// attribute so assistive technology can announce whether a column is
// sorted ascending, descending, or not sorted — information that is
// otherwise conveyed only by a visual chevron and is invisible to
// screen readers (WCAG 2.1 SC 4.1.2 Name, Role, Value).
//
// SortNone is the zero value: a column with SortNone emits NO aria-sort
// attribute at all (not aria-sort="none"). This keeps tables that
// declare a sort state for only the active column from spamming
// aria-sort="none" on every other <th>, and keeps pre-SortDirs callers
// byte-stable.
type SortDirection string

const (
	// SortNone is the zero-value sort state: the column is not sorted
	// and the renderer emits no aria-sort attribute on its <th>.
	SortNone SortDirection = ""
	// SortAscending marks a column sorted in ascending order; the
	// renderer emits aria-sort="ascending" on its <th>.
	SortAscending SortDirection = "ascending"
	// SortDescending marks a column sorted in descending order; the
	// renderer emits aria-sort="descending" on its <th>.
	SortDescending SortDirection = "descending"
	// SortOther marks a column the user can sort but which is not the
	// current sort key; the renderer emits aria-sort="none" so AT
	// announces the column as sortable-but-not-sorted (distinct from
	// SortNone, which emits nothing).
	SortOther SortDirection = "none"
)

// FieldType is the bounded set of input kinds. The set matches what
// generators can derive from spec field types without guesswork.
//
// FieldDate / FieldMonth render the corresponding HTML5 date pickers.
// FieldFile renders an `<input type="file">` — note that Value is
// ignored for file inputs (file paths don't roundtrip through the
// browser for security reasons).
//
// FieldSelect renders a `<select>` element; populate Options to
// supply the choices, and set Value to mark the matching option as
// selected. FieldSelect is the form-context companion to the
// standalone Select node — same render shape, different ergonomics
// (FieldSelect inherits the <label><span>...</span> wrapper that
// other Field kinds use).
//
// FieldRadio renders a group of `<input type="radio">` elements from
// Options; the option whose Value matches Field.Value is pre-selected.
// Use for mutually-exclusive choices with ≤ 5–6 options; prefer
// FieldSelect for longer lists.
//
// FieldRange renders an `<input type="range">` slider. Min / Max / Step
// (from the Field struct) set the slider bounds; Value is the initial
// position.
//
// FieldSearch renders an `<input type="search">` element with the
// browser's native clear button. Semantically equivalent to FieldText
// but communicates search intent to assistive technologies and allows
// browsers to apply search-specific input-method hints.
type FieldType string

const (
	// FieldText renders an <input type="text"> element.
	FieldText FieldType = "text"
	// FieldEmail renders an <input type="email"> element with browser-native email validation.
	FieldEmail FieldType = "email"
	// FieldTel renders an <input type="tel"> element for telephone numbers. Triggers
	// the numeric/phone keyboard on mobile and accepts autocomplete="tel". Closes #1869.
	FieldTel FieldType = "tel"
	// FieldUrl renders an <input type="url"> element with browser-native URL validation.
	// Accepts autocomplete="url". Closes #1869.
	FieldUrl FieldType = "url"
	// FieldDateTimeLocal renders an <input type="datetime-local"> element for
	// date+time input without timezone. Used for spec fields whose type alias
	// implies a full timestamp (datetime, timestamp). Closes #1926.
	FieldDateTimeLocal FieldType = "datetime-local"
	// FieldNumber renders an <input type="number"> element.
	FieldNumber FieldType = "number"
	// FieldPassword renders an <input type="password"> element with masked input.
	FieldPassword FieldType = "password"
	// FieldCheckbox renders an <input type="checkbox"> element; Value "true" marks it checked.
	FieldCheckbox FieldType = "checkbox"
	// FieldTextarea renders a <textarea> element for multi-line text input.
	FieldTextarea FieldType = "textarea"
	// FieldDate renders an <input type="date"> HTML5 date picker.
	FieldDate FieldType = "date"
	// FieldMonth renders an <input type="month"> HTML5 month picker.
	FieldMonth FieldType = "month"
	// FieldFile renders an <input type="file"> element; Value is ignored by the browser for security.
	FieldFile FieldType = "file"
	// FieldSelect renders a <select> element populated from Options; Value marks the matching option as selected.
	FieldSelect FieldType = "select"
	// FieldHidden renders <input type="hidden" name="..." value="...">
	// with NO surrounding <label> — hidden inputs are binding payloads,
	// not user-facing controls. Use for synthetic form fields like CSRF
	// tokens, URL-derived ids carried into POST handlers, or anything
	// the user shouldn't see or tab to. `Label` and `Placeholder` are
	// ignored; `Value` is required (an empty hidden field is a smell —
	// the binding either has data or shouldn't be in the form).
	FieldHidden FieldType = "hidden"
	// FieldRadio renders a group of <input type="radio"> elements derived
	// from Options. The option whose Value equals Field.Value is
	// pre-selected. Suitable for mutually-exclusive choices with a small
	// option count (≤ 5–6); prefer FieldSelect for longer lists.
	FieldRadio FieldType = "radio"
	// FieldRange renders an <input type="range"> slider. Min / Max / Step
	// set the slider bounds; Value is the initial thumb position.
	FieldRange FieldType = "range"
	// FieldSearch renders an <input type="search"> element with the
	// browser's native clear button. Semantically equivalent to FieldText
	// but communicates search intent to assistive technologies.
	FieldSearch FieldType = "search"
)

// Field is one form input. Label becomes the associated <label>; for
// checkbox, Value is treated as the checked state when truthy.
//
// Options is consumed only when Type == FieldSelect; the matching
// option (Option.Value == Field.Value) is marked selected.
//
// Class is a CSS class applied to the input element itself (NOT the
// surrounding <label>). Tailwind utility chains for borders, sizing,
// dark-mode background, and toggleable state (e.g. `hidden`) live
// here. Empty Class emits no class attribute.
//
// Min, Max, Step apply to the underlying input element when the
// browser honors them (number, date, month, week, range, time,
// datetime-local). The field is a string so a single API covers all
// input types: numbers (`"0"` / `"100"` / `"any"`), dates
// (`"2020-01-01"` / `"2099-12-31"`), and months (`"2020-01"`). The
// renderer emits each only when non-empty; for input types that
// ignore them (text/email/password/checkbox/textarea/file/select)
// the attributes are still written but silently ignored by the
// browser per the HTML spec.
//
// Attrs is the optional escape hatch for arbitrary attributes the IR
// doesn't model — Alpine bindings (`x-model`, `@input`, `@change`),
// `data-*`, `aria-*`, etc. — applied to the input element (NOT the
// surrounding <label>). Each entry renders as ` key="value"` after the
// standard attributes, in alphabetical key order (deterministic byte-
// stable output). Values are HTML-escaped for the double-quoted
// attribute context; keys are validated (issue #1082) — a key carrying
// an attribute-name-breakout byte (whitespace, quote, `=`, `>`, `<`,
// `/`, `&`, control) is dropped, not emitted. The guard is
// defence-in-depth; still prefer HTML/JS scaffolding you control and
// never derive an attribute key from user input.
//
// LabelHidden, when true, hides the label visually while keeping it
// in the DOM for screen readers. The renderer emits the standard
// <label><span class="sr-only">{Label}</span><input ...></label>
// shape — `sr-only` is a Tailwind / common utility that visually hides
// the element. Use this for placeholder-only inputs (search bars,
// inline filters) where the label would be visual noise but is still
// required for accessibility. No-op on FieldHidden (no label wrapper
// to begin with).
//
// LabelClass overrides the default span class entirely when non-empty.
// Useful when the project's design system uses a different sr-only
// utility name, or when the label needs additional visual treatment
// beyond the default. When LabelClass is set the renderer emits
// `<span class="{LabelClass}">` regardless of LabelHidden's value;
// when LabelClass is empty and LabelHidden is true, `sr-only` is
// emitted; when both are empty/false the existing visible-label
// `<span>` (no class) is emitted unchanged.
//
// Errors carries server-side validation messages to render under the
// input. When non-empty, the renderer emits
// `<ul class="field-errors"><li>...</li>...</ul>` after the input
// element (still inside the `<label>` wrapper for non-hidden field
// types; after the `<input>` for hidden fields — but a hidden field
// with Errors is a smell, since the user can't see them). Each entry
// is HTML-escaped. Empty Errors emits nothing — back-compat with all
// pre-#447 callers.
type Field struct {
	Name  string
	Label string
	Type  FieldType
	Value string
	// Values pre-selects multiple options for FieldSelect{Multiple:true}.
	// When non-empty, writeSelectOptions marks each option whose Value is in
	// this set; takes precedence over the single Value field for multi-selects.
	Values   []string
	Required bool
	// RequiredMarker requests the VISUAL required marker (the red asterisk +
	// sr-only " (required)" in the label span) WITHOUT emitting the HTML
	// `required` attribute on the input. Use it when a control must display as
	// required but native constraint validation must not block submit — e.g.
	// the typeahead ref-picker's visible search input, which is a
	// progressive-enhancement proxy over a hidden id-carrier <select> and is
	// display:none without JS (a `required` attribute on a display:none input
	// makes browsers refuse to submit with "not focusable"). Setting Required
	// already renders the marker, so the two are never both needed;
	// RequiredMarker is the marker-only half. It lets a form derive the marker
	// from the SAME spec `required:` the server enforces rather than a separate
	// drifted flag.
	RequiredMarker bool
	Placeholder    string
	Options        []SelectOption
	Class          string
	Min            string
	Max            string
	Step           string
	// Multiple emits the `multiple` attribute on FieldFile / FieldSelect
	// inputs when set. No-op on other Field types — the attribute is
	// silently skipped rather than rejected so a future caller adding
	// Multiple to a non-applicable type doesn't trip a render error.
	Multiple bool
	// Pattern, MinLength, MaxLength are HTML5 form-validation
	// attributes that apply to the text-shaped Field types
	// (text/email/password/textarea). Pattern is a regex string the
	// browser validates the input against; MinLength / MaxLength bound
	// the character count. Each is emitted only when non-empty / > 0;
	// they're silently ignored on non-text-shaped types (date/month
	// have their own min/max semantics via the Min/Max string fields).
	Pattern   string
	MinLength int
	MaxLength int
	// ListID references a `view.Datalist.ID` to provide browser-native
	// autocomplete suggestions. Renders as `list="..."` when non-empty.
	ListID string
	// Attrs is the arbitrary-attribute escape hatch on the input
	// element. See the type doc for emission rules.
	Attrs map[string]string
	// LabelHidden visually hides the label while keeping it in the DOM
	// for screen readers (sr-only span). See the type doc.
	LabelHidden bool
	// LabelClass overrides the span class entirely when non-empty.
	// See the type doc.
	LabelClass string
	// Errors lists server-side validation messages rendered below the
	// input. See the type doc for emission shape.
	Errors []string
	// HelperText is an optional hint string rendered below the field
	// input (and above Errors) as a small muted paragraph. Useful for
	// "Hold Ctrl to select multiple" instructions on FieldSelect
	// Multiple, or any other field-level guidance that is not an error.
	// HTML-escaped by the renderer. Empty HelperText emits nothing.
	HelperText string
	// SelectSize sets the visible row count on a FieldSelect element via
	// the HTML `size` attribute. Non-zero values are forwarded verbatim;
	// zero (the default) omits the attribute so browsers use their own
	// default (1 for a single-select dropdown, 4 for a multi-select
	// listbox). Meaningful mainly with Multiple=true where a size >= 2
	// turns the <select> from a collapsed dropdown into a visible
	// scrollable listbox. No-op on non-select Field types.
	SelectSize int
	// Accept restricts the native file picker to specific MIME types or
	// extensions on FieldFile inputs, emitted as `accept="..."`.
	// Common values: "image/*", "application/pdf", ".png,.jpg,.jpeg".
	// Empty Accept omits the attribute (no restriction — back-compat
	// with all pre-#2698 FieldFile callers). No-op on non-file Field
	// types (closes #2698).
	Accept string
}

func (Field) node() {}

// ButtonKind selects semantics: Submit closes a form; Action runs an
// htmx request; Link navigates. Kind gates which HTMX attrs make
// sense — renderers may elide irrelevant ones.
type ButtonKind string

const (
	// ButtonSubmit renders a <button type="submit"> that closes and submits the enclosing form.
	ButtonSubmit ButtonKind = "submit"
	// ButtonAction renders a <button type="button"> intended for htmx requests or JavaScript handlers.
	ButtonAction ButtonKind = "action"
	// ButtonLink renders a <button type="button"> styled as a navigation link.
	ButtonLink ButtonKind = "link"
	// ButtonIcon renders a <button type="button"> shaped as a square plain-icon
	// control (chrome theme toggle, hamburger, dialog close). Its Tier-2
	// kind-defaults are icon-shaped — a ≥44px centered tap target (WCAG 2.5.5)
	// with a muted foreground, hover foreground shift and the shared focus
	// ring — and deliberately carry NO pill treatment (no background fill, no
	// px-4/py-2 padding, no shadow), so a caller's plain-icon Class never
	// fights the Kind→class merge the way it does on ButtonAction (whose
	// bg-zinc-100 pill defaults persist through TailwindMergeClass when the
	// custom Class sets no competing tokens — the W11 adoption-r3 topbar bug).
	// Semantic hook: `btn-icon` alone — NOT `btn`, so the chrome scaffold's
	// `.btn` pill rule (h-9 px-4 shadow-sm) never reaches icon buttons.
	ButtonIcon ButtonKind = "icon"
)

// Button is a clickable element. HTMX attrs are applied verbatim;
// empty fields are omitted by the renderer.
//
// Class is an optional CSS class string (e.g. Tailwind utility classes
// for primary/secondary CTA styling, sizing, dark-mode variants).
// Empty Class emits no class attribute (no extra whitespace). Mirrors
// the `Class` field on Link / Section / Form / Field. When BOTH Class
// and Attrs["class"] are set, the renderer concatenates them with a
// single space separator — Class first, then Attrs["class"] — so the
// escape hatch can compose with the typed field instead of clobbering
// it (issue #449).
//
// Attrs is the optional escape hatch for arbitrary attributes the IR
// doesn't model — Alpine handlers (`@click`, `x-data`), data-attributes,
// ARIA labels, etc. Each key/value pair is emitted after the standard
// attributes; values are HTML-escaped for the double-quoted attribute
// context. Keys are validated (issue #1082) — a key carrying an
// attribute-name-breakout byte (whitespace, quote, `=`, `>`, `<`, `/`,
// `&`, control) is dropped, not emitted. The guard is defence-in-depth;
// still prefer HTML/JS scaffolding you control and never derive an
// attribute key from user input.
type Button struct {
	Label    string
	Kind     ButtonKind
	Class    string
	Behavior Behavior
	Attrs    map[string]string
	// Children is the composition seam when the button needs to wrap
	// multiple nodes (icon SVG + label text, badge + label, etc.).
	// When Children is non-empty the renderer emits each child inside
	// the `<button>` in order and IGNORES Label; when Children is
	// empty the renderer falls back to Label (backward-compatible).
	// Mirrors Link.Children added in #401.
	Children []Node
	// AriaLabel, when non-empty, emits `aria-label="..."` on the
	// button. The load-bearing use case is icon-only buttons whose
	// visible content is an SVG / Icon node — screen readers need the
	// AriaLabel string to announce the control. Empty AriaLabel emits
	// no aria-label attribute (back-compat). The string is HTML-escaped
	// for the double-quoted attribute context.
	AriaLabel string
}

func (Button) node() {}

// Link is an <a href>. HTMX attrs, when set, turn it into an
// htmx-powered navigation; otherwise it's a plain hyperlink.
//
// Class is an optional CSS class string (e.g. Tailwind utility classes
// for active/hover/transition styling on sidebar nav links). Empty
// Class emits no class attribute (no extra whitespace).
//
// Label is the fast-path for plain-text links; Children is the
// composition seam when the anchor needs to wrap multiple nodes
// (icon SVG + label text, badge + label, etc.). When Children is
// non-empty the renderer emits each child inside the <a> in order
// and IGNORES Label; when Children is empty the renderer falls back
// to Label (backward-compatible). Mixing both in the same Link is
// a call-site smell — the renderer prefers Children silently.
type Link struct {
	Href     string
	Label    string
	Class    string
	Behavior Behavior
	Children []Node
	// Attrs is the optional escape hatch for arbitrary attributes the
	// IR doesn't model — `title` (tooltip), `target="_blank"`, `rel`,
	// `download`, etc. Each entry renders as ` key="value"` after the
	// standard attributes, in alphabetical key order (deterministic
	// byte-stable output across runs). Values are HTML-escaped for
	// the double-quoted attribute context; keys are validated (issue
	// #1082) — a key carrying an attribute-name-breakout byte
	// (whitespace, quote, `=`, `>`, `<`, `/`, `&`, control) is
	// dropped, not emitted. For `aria-label` specifically, prefer the
	// typed AriaLabel field below.
	Attrs map[string]string
	// AriaLabel, when non-empty, emits `aria-label="..."` on the
	// anchor. Use this for icon-only links whose visible content is an
	// SVG / Icon node — screen readers need the AriaLabel string to
	// announce the link's purpose. Empty AriaLabel emits no aria-label
	// attribute (back-compat). The string is HTML-escaped for the
	// double-quoted attribute context.
	AriaLabel string
}

func (Link) node() {}

// LinkOrText returns a click-through Link when href is non-empty, otherwise
// a plain Text node carrying label. Both branches show the same label.
//
// Generated list/detail views use it to render a resolvable cross-entity
// reference cell as an anchor to the target record's detail page (with its
// human display label) while degrading gracefully to plain text when the
// reference is unset or its target has no detail route — the caller passes
// href == "" in those cases. This keeps a ref cell from ever emitting a
// dangling anchor to a missing record.
func LinkOrText(href, label string) Node {
	if href == "" {
		return Text{Value: label}
	}
	return Link{Href: href, Label: label}
}

// ShowIf returns n when show is true, and a node that renders to nothing
// otherwise. It lets a generated view drop a single child conditionally
// without the caller rebuilding the surrounding slice by hand.
//
// The generated list table uses it to omit the parent-back-ref column inside a
// parent's embedded child section: on a parent detail page the embedded
// by-parent table shows the child's ref back to THIS parent in every row — a
// constant value (always this parent), pure noise — so both the header cell
// and each row cell for that column are wrapped in ShowIf(false, …) when the
// list is rendered under the by-parent route. The same column stays on the
// child's own standalone list page (ShowIf(true, …)), where the ref varies.
//
// The false branch is an empty Text node, which the renderer emits as zero
// bytes, so a dropped table cell leaves the row's remaining cells contiguous
// and — because the matching header cell is dropped the same way — the columns
// stay aligned.
func ShowIf(show bool, n Node) Node {
	if show {
		return n
	}
	return Text{}
}

// Form is the outer <form> element. Method is "GET" or "POST"; other
// verbs route through HTMX attrs. Fields is a flat list of Field
// nodes; Submit is optional — if nil, no submit button is emitted.
//
// Enctype emits the `enctype="..."` attribute when non-empty
// (typically `multipart/form-data` for file uploads or
// `application/x-www-form-urlencoded` to be explicit). When Enctype
// is empty AND any descendant Field has Type == FieldFile, the
// renderer auto-emits `enctype="multipart/form-data"` — belt-and-
// suspenders so a file-upload form can never silently submit empty
// bodies. Set Enctype explicitly to override the auto-detection.
//
// Class is an optional CSS class on the wrapping <form>. Empty Class
// emits no class attribute. Drives inline-flex `[input | button]`
// search bars and other form-level layout where the form itself needs
// styling, not just its children.
//
// Attrs is the optional escape hatch for arbitrary attributes the IR
// doesn't model — Alpine state on the form (`x-data`, `@submit.prevent`),
// `data-*`, `aria-*`, etc. Each entry renders as ` key="value"` after
// the standard attributes, in alphabetical key order (deterministic
// byte-stable output). Values are HTML-escaped; keys are validated
// (issue #1082) — a key carrying an attribute-name-breakout byte
// (whitespace, quote, `=`, `>`, `<`, `/`, `&`, control) is dropped.
//
// Buttons is the additional-actions slot. After Fields and Submit
// (when non-nil), each entry in Buttons is rendered in order. Use it
// for Cancel buttons, Reset buttons, secondary actions, or any
// view.Node that should sit alongside the primary Submit. Submit is
// kept as a separate field for back-compat — pre-#448 callers with
// only a Submit value emit byte-identical HTML.
//
// AriaLabel and AriaLabelledBy give the <form> an accessible name so
// it becomes a "form" landmark (WCAG 1.3.1 / ARIA APG). A <form> with
// no accessible name is NOT exposed as a landmark and cannot be
// targeted by AT landmark navigation. AriaLabel emits
// aria-label="...". AriaLabelledBy emits aria-labelledby="..." (an
// id-reference to a visible heading). AriaLabel takes precedence when
// both are set — mirrors the contact.HandoffOpts convention. Both
// empty → unlabelled form (backward compatible).
type Form struct {
	Method         string
	Action         string
	Enctype        string
	Class          string
	Behavior       Behavior
	Fields         []Node
	Submit         *Button
	Buttons        []Node
	Attrs          map[string]string
	AriaLabel      string
	AriaLabelledBy string
}

func (Form) node() {}

// AlertLevel is the bounded set of signal levels. Maps to CSS classes
// the app defines (e.g. `alert alert-success`).
type AlertLevel string

const (
	// AlertInfo is the informational signal level, rendered with info-styled CSS classes.
	AlertInfo AlertLevel = "info"
	// AlertSuccess is the success signal level, rendered with success-styled CSS classes.
	AlertSuccess AlertLevel = "success"
	// AlertWarn is the warning signal level, rendered with warn-styled CSS classes.
	AlertWarn AlertLevel = "warn"
	// AlertError is the error signal level, rendered with error-styled CSS classes.
	AlertError AlertLevel = "error"
)

// Alert surfaces a one-line user-facing signal. Message is plain text,
// always escaped.
type Alert struct {
	Level   AlertLevel
	Message string
}

func (Alert) node() {}

// Stylesheet declares an external CSS dependency. It emits
// `<link rel="stylesheet" href="..." integrity="..." crossorigin="...">`
// — Integrity and CrossOrigin are optional and omitted when empty.
//
// Where it renders: head-only. Putting Stylesheet inside Page.Body or
// Section.Children is a renderer error (ErrUnsupportedNode); the
// constraint is enforced so projects cannot accidentally ship CSS
// declarations outside <head>, where the browser's behavior is
// implementation-defined.
//
// What gets escaped: Href, Integrity, and CrossOrigin are all
// HTML-escaped for the double-quoted attribute context. Callers do
// NOT need to pre-escape values they pass in. Href is additionally
// routed through the protocol allow-list (issue #1083, the #824/#940
// chokepoint): `javascript:`/`data:`/`vbscript:` schemes are
// neutralised to "#" (case-insensitive), consistent with Link.Href
// and Image.Src.
//
// What the caller is responsible for: choosing trustworthy URLs.
// Hexago doesn't validate that Href points to a real stylesheet or
// that Integrity matches the resource's actual SRI hash.
type Stylesheet struct {
	Href        string
	Integrity   string
	CrossOrigin string
}

func (Stylesheet) node() {}

// Script declares either an external JS dependency (when Src is set)
// or an inline script block (when Body is set). Setting both is a
// renderer error: the IR forces a single intent per node.
//
// External form (Src non-empty):
// `<script src="..." defer async type="..." integrity="..." crossorigin="..."></script>`.
// Inline form (Body non-empty, Src empty):
// `<script type="..." defer async>BODY</script>` — Body is written
// verbatim into the script element.
//
// Where it renders: valid in Page.Head AND as a body-level child
// (Section.Children, Fragment.Children). Inline scripts for chart
// initializers, Alpine x-data setup, and other page-local JS are a
// common pattern; head-only would force every project to pull a
// trivial helper into a separate file.
//
// What gets escaped: Src, Type, Integrity, and CrossOrigin are all
// HTML-escaped for the double-quoted attribute context. Src is
// additionally routed through the protocol allow-list (issue #1083):
// `javascript:`/`data:`/`vbscript:` are neutralised to "#" — a
// `data:` script-src is executed in some configurations, so this is a
// genuine defence-in-depth XSS guard. Body is NOT escaped — it's a
// JavaScript source body, and HTML-escaping it would break the script.
// The renderer rejects Body containing any HTML5 RAWTEXT end-tag-open
// form for the script element: `</script` followed by `>`, whitespace,
// or `/` (case-insensitive) — so a hand-rolled string can't terminate
// the element early via `</script>`, `</SCRIPT>`, `</script >`, or
// `</script/>` (#2189, #2744).
//
// What the caller is responsible for: the JavaScript source. Inline
// Body bypasses HTML escaping by design; that means the caller must
// trust whatever they assign to Body. Never assign user-supplied
// strings to Body without first proving they're safe.
//
// Nonce, when non-empty, emits `nonce="..."` on the <script> element.
// Pair with a per-request CSP `script-src 'nonce-<value>'` header to
// enable nonce-based Content Security Policy tightening — the nonce
// allows this specific inline script while the CSP header can drop the
// broader 'unsafe-inline' directive (closes #2646). The value is
// HTML-escaped for the double-quoted attribute context; supply a
// cryptographically random, base64-encoded value per request (never a
// static string, which negates the CSP benefit).
type Script struct {
	Src         string
	Body        string
	Type        string
	Integrity   string
	CrossOrigin string
	Defer       bool
	Async       bool
	// Nonce is the per-request CSP nonce emitted as `nonce="..."`.
	// Empty Nonce omits the attribute (back-compat). See the type doc.
	Nonce string
}

func (Script) node() {}

// Meta declares one `<meta>` tag. The four common shapes are:
//
//   - Charset alone: `<meta charset="utf-8">`. The renderer emits
//     a charset meta when Charset is non-empty.
//   - Name + Content: `<meta name="viewport" content="width=device-width, initial-scale=1">`.
//   - Property + Content: OpenGraph and similar
//     (`<meta property="og:title" content="...">`).
//   - HTTPEquiv + Content:
//     `<meta http-equiv="X-UA-Compatible" content="IE=edge">`.
//
// Exactly one "axis" should be set per Meta — Charset, or Name, or
// Property, or HTTPEquiv. The renderer doesn't enforce which axes
// you pick (so combinations like Name+Property remain expressible),
// but mixing axes produces ambiguous markup that downstream parsers
// may handle inconsistently.
//
// Where it renders: head-only. Body-level <meta> is allowed by
// modern HTML but the IR rejects it (ErrUnsupportedNode) so the
// canonical place to find document metadata stays the head.
//
// What gets escaped: Name, Property, Content, Charset, and HTTPEquiv
// are all HTML-escaped for the double-quoted attribute context.
type Meta struct {
	Name      string
	Property  string
	Content   string
	Charset   string
	HTTPEquiv string
}

func (Meta) node() {}

// RawHTML is the explicit "the IR doesn't cover this case yet, drop
// down to raw HTML" escape hatch. The HTML field is written to the
// output verbatim — no escaping, no validation, no DOM inspection.
//
// SECURITY: RawHTML deliberately bypasses all escaping. Whatever
// string you pass in is rendered as-is into the resulting page. Never
// pass user-supplied input through RawHTML — that's how stored XSS
// happens. Use RawHTML only for HTML you control completely (a
// hand-written SVG sprite, a third-party widget snippet you've
// audited, a custom-element tag that the IR doesn't yet wrap).
//
// Where it renders: anywhere a Node is accepted — head, body,
// Section children, Fragment children, table cells. Same render path
// in every position; bytes-out is identical.
//
// Why it exists: the v0 IR is small by design (see ir.go's package
// comment). RawHTML is the safety valve that lets projects ship while
// the IR's first-class coverage grows. Each use of RawHTML is a
// candidate for promotion to a typed primitive — file an issue when
// you see the same RawHTML payload land in three or more places.
type RawHTML struct {
	HTML string
}

func (RawHTML) node() {}

// Canvas declares an HTML5 `<canvas>` element. The body is empty —
// Chart.js, Three.js, and similar libraries attach to the element by
// ID via JavaScript, so the IR doesn't try to model children. Pair a
// Canvas with a body-level inline Script (or external Script that
// finds the canvas by ID after DOMContentLoaded) to drive it.
//
// Where it renders: body-level only (Section.Children, Fragment.Children,
// Page.Body). Putting Canvas in Page.Head returns a wrapped
// ErrUnsupportedNode — `<canvas>` outside `<body>` is invalid HTML.
//
// What gets escaped: ID and Class are HTML-escaped for the double-quoted
// attribute context; HTMX attribute values are escaped by writeHTMXAttrs.
//
// Width and Height are emitted as integer pixel values when non-zero
// (matching the HTML5 default behavior for a canvas with no width/height
// attributes — the browser falls back to its 300×150 default). They map
// to the canvas's coordinate system, NOT the rendered CSS size; if the
// stylesheet sets a different `width`/`height`, the canvas is stretched.
type Canvas struct {
	ID       string
	Class    string
	Width    int
	Height   int
	Behavior Behavior
}

func (Canvas) node() {}

// SVG embeds inline SVG markup. The Markup field is written to the
// output verbatim inside an `<svg class="...">…</svg>` wrapper — no
// escaping, no validation, no DOM inspection.
//
// SECURITY: SVG.Markup deliberately bypasses HTML escaping (same model
// as RawHTML). Whatever string you pass in lands in the page as-is.
// Never pass user-supplied input through SVG.Markup — that's how
// stored XSS happens (SVG can carry `<script>` and `<foreignObject>`
// elements that browsers execute). Use SVG only for icons and graphics
// you control completely (a hand-written sprite, an audited
// third-party icon set, codegen-derived markup).
//
// Where it renders: body-level (Section.Children, Fragment.Children,
// Page.Body). The wrapper element is `<svg>` itself — the Markup
// payload is the inner content (paths, circles, gradients, etc.).
//
// What gets escaped: Class is HTML-escaped for the double-quoted
// attribute context; Markup is NOT escaped.
//
// Why the simple form: structured `SVGPath{D, Stroke, Fill}` /
// `SVGCircle{...}` etc. would balloon the IR for a rare-and-static
// use case. The Markup-string form covers icon sprites without that
// cost. If you find yourself emitting the same SVG payload from three
// or more places, file an issue to promote the shape to a typed
// primitive.
type SVG struct {
	Class  string
	Markup string
	// Attrs is the optional escape hatch for arbitrary attributes the
	// IR doesn't model — `viewBox`, `xmlns`, `width`/`height`,
	// `fill`, `stroke`, `aria-hidden`, etc. Each entry renders as
	// ` key="value"` after Class, in alphabetical key order
	// (deterministic byte-stable output). Values are HTML-escaped for
	// the double-quoted attribute context; keys are validated (issue
	// #1082) — a key carrying an attribute-name-breakout byte
	// (whitespace, quote, `=`, `>`, `<`, `/`, `&`, control) is
	// dropped, not emitted.
	Attrs map[string]string
}

func (SVG) node() {}

// SelectOption is one `<option>` inside a Select (or Field of type
// FieldSelect). Value becomes the option's value attribute; Label is
// the visible text. Both are HTML-escaped.
//
// SelectOption is not a Node — it appears only inside Select.Options
// and Field.Options.
type SelectOption struct {
	Value string
	Label string
}

// Select renders a `<select>` dropdown. Options is the list of
// `<option>` entries to emit; the option whose Value matches Selected
// gets the `selected` attribute.
//
// Where it renders: body-level only. Putting Select in Page.Head
// returns a wrapped ErrUnsupportedNode.
//
// What gets escaped: Name, Class, Selected, and every Option.Value /
// Option.Label are HTML-escaped for their respective attribute /
// element-text contexts; HTMX attribute values are escaped by
// writeHTMXAttrs.
//
// Use Select for free-standing filter dropdowns ("All | Submitted |
// Paid"). For dropdowns inside a form, prefer Field with Type ==
// FieldSelect — it inherits the `<label><span>...</span>` wrapper that
// other Field kinds use.
//
// Accessible name: a standalone <select> without an enclosing <label>
// has no programmatically-determinable name, violating WCAG 4.1.2
// (Name, Role, Value). Supply AriaLabel or AriaLabelledBy to give the
// control an accessible name. AriaLabel emits aria-label="…" directly;
// AriaLabelledBy emits aria-labelledby="…" pointing at an id of a
// visible label element. AriaLabel takes precedence when both are set.
// Both empty → no labeling attribute emitted (closes #1166).
type Select struct {
	Name     string
	Class    string
	Options  []SelectOption
	Selected string
	// SelectedValues pre-selects multiple options (companion to Selected for
	// Multiple selects). Requires Multiple=true; without it browsers enforce
	// single-selection and only the last selected option is submitted (#2282).
	SelectedValues []string
	// Multiple emits the `multiple` attribute on the <select> element,
	// enabling the browser to submit more than one selected option. Must be
	// set to true when SelectedValues carries more than one entry; otherwise
	// browsers silently drop all but the last selected option (#2282).
	Multiple bool
	Behavior Behavior
	// AriaLabel, when non-empty, emits aria-label="…" on the <select>
	// element, giving it an accessible name (WCAG 4.1.2). Use this for
	// standalone selects not wrapped by a visible <label> element.
	// AriaLabel takes precedence over AriaLabelledBy when both are set.
	AriaLabel string
	// AriaLabelledBy, when non-empty, emits aria-labelledby="…" on the
	// <select> element, referencing the id of a visible label element
	// (WCAG 4.1.2). Ignored when AriaLabel is also set.
	AriaLabelledBy string
}

func (Select) node() {}

// Modal is a body-level overlay using the HTML5 `<dialog>` element.
// Children are emitted between `<dialog>...</dialog>`; ID and Class
// are optional. Open, when true, emits data-open="true" on the
// <dialog> and inlines a showModal() script immediately after it —
// the bare HTML `open` attribute is NOT used because it produces a
// non-modal (no backdrop, no focus-trap, no ESC) while showModal()
// gives the full modal-UX guarantees. Closes #2664.
//
// Why `<dialog>` and not a div+backdrop pair: HTML5 `<dialog>` is
// natively focus-trapped, ESC-dismissable, and accessible without
// extra ARIA wiring. Browser support is universal among the targets
// Hexago projects ship to. If a project needs IE-or-bust shape, use
// `RawHTML` for the legacy markup until the IR grows a fallback.
//
// AriaLabel and AriaLabelledBy give the <dialog> an accessible name
// (WCAG 4.1.2). A <dialog> without an accessible name announces only
// its role ("dialog") with no purpose. AriaLabel emits
// aria-label="..." directly; AriaLabelledBy emits
// aria-labelledby="..." pointing at the id of a visible heading
// element inside or near the dialog. AriaLabel takes precedence when
// both are set — mirrors the Select/Form convention. Both empty →
// no labeling attribute emitted (back-compat; closes #2669). For
// modals that already contain a heading child, AriaLabelledBy
// referencing that heading's id is the preferred approach as it
// avoids duplicating the visible text.
type Modal struct {
	ID       string
	Class    string
	Open     bool
	Children []Node
	// AriaLabel, when non-empty, emits aria-label="..." on the <dialog>
	// element. Takes precedence over AriaLabelledBy when both are set.
	AriaLabel string
	// AriaLabelledBy, when non-empty, emits aria-labelledby="..." on
	// the <dialog> element. Ignored when AriaLabel is also set.
	AriaLabelledBy string
	// Attrs is the optional escape hatch for arbitrary attributes the IR
	// doesn't model — Alpine x-data, @click.outside, data-controller,
	// aria-* etc. — applied to the <dialog> element. Each entry renders
	// as ` key="value"` after the standard attributes, in alphabetical
	// key order (deterministic byte-stable output). Values are
	// HTML-escaped; keys are validated (issue #1082) — a key carrying an
	// attribute-name-breakout byte is dropped, not emitted. Closes #2745.
	Attrs map[string]string
}

func (Modal) node() {}

// DatalistOption is one entry in a Datalist. Value becomes the
// option's value attribute; Label is the optional human-readable
// hint emitted as a `label` attribute (not as element text — that's
// how `<datalist>` works, distinct from `<select>`). Both are
// HTML-escaped for the double-quoted attribute context.
//
// DatalistOption is not a Node — it appears only inside
// Datalist.Options.
type DatalistOption struct {
	Value string
	Label string
}

// Datalist is a body-level `<datalist>` element supplying browser-
// native autocomplete suggestions to a Field via `Field.ListID`.
// Each Options entry is emitted as `<option value="..."[ label="..."]>`.
//
// Datalist does not render a visible widget on its own — it pairs
// with one or more Fields whose ListID matches Datalist.ID. This is
// the IR shape for the legacy `<input list="...">` autocomplete
// idiom (vendor names, bank names, specialty fields).
type Datalist struct {
	ID      string
	Options []DatalistOption
}

func (Datalist) node() {}

// Image is a body-level `<img>` element. Src and Alt are the
// load-bearing attributes (Alt is mandatory for accessibility — an
// empty Alt should be set explicitly when the image is decorative).
// Class, Width, Height, Loading, Srcset are optional and emitted only
// when non-empty / > 0.
//
// Loading accepts the HTML5 lazy-loading hint values: "lazy" (defer
// load until near viewport) or "eager" (load immediately). Empty
// Loading omits the attribute entirely (browser-default behavior).
//
// Srcset, when non-empty, emits `srcset="..."` for responsive image
// loading (`/img.png 1x, /img@2x.png 2x` or width-descriptor sets like
// `/img-320.png 320w, /img-640.png 640w`). The typed field replaces
// the older `Attrs["srcset"]` escape hatch — when both are set the
// typed Srcset wins and the `Attrs["srcset"]` entry is dropped from
// the rendered output. Pre-#451 callers that wired srcset via Attrs
// still emit the same output.
//
// Attrs is the optional escape hatch for arbitrary attributes the
// IR doesn't model — `sizes`, `decoding`, `referrerpolicy`,
// data-*, aria-*, etc. Each entry renders as ` key="value"` after
// the standard attributes, in alphabetical key order. Values are
// HTML-escaped; keys are validated (issue #1082) — a key carrying
// an attribute-name-breakout byte (whitespace, quote, `=`, `>`,
// `<`, `/`, `&`, control) is dropped, not emitted.
type Image struct {
	Src     string
	Alt     string
	Class   string
	Width   int
	Height  int
	Loading string
	Srcset  string
	Attrs   map[string]string
}

func (Image) node() {}

// Avatar is a body-level user-avatar primitive. When ImageURL is
// non-empty the renderer emits an `<img>` with the standard
// rounded-full circle styling; when ImageURL is empty it emits a
// `<div>` containing Initials with the same circle styling (the
// initials-fallback pattern most apps hand-rolled before this IR).
//
// Class is appended to the default class set
// (`rounded-full inline-flex items-center justify-center w-10 h-10
// bg-gray-300 text-gray-700 font-semibold` for the initials variant;
// `rounded-full w-10 h-10` for the image variant). Use Class to
// override sizing (e.g. `w-8 h-8` for a list cell, `w-16 h-16` for
// a profile header).
//
// ImageURL is routed through the protocol allow-list (issue #1084, the
// #824/#940 chokepoint): `javascript:`/`data:`/`vbscript:` schemes are
// neutralised to "#" before emitting `src="..."`, consistent with
// Image.Src — a profile-photo URL is a common stored, attacker-
// influenceable value.
type Avatar struct {
	Initials string
	ImageURL string
	Class    string
}

func (Avatar) node() {}

// AccordionItem is one collapsible disclosure entry inside an Accordion.
// Title is the visible heading rendered in `<summary>`; Body is the
// content revealed when the item is expanded. OpenByDefault controls
// whether the item is rendered open at page load via the HTML5
// `<details open>` attribute.
//
// AccordionItem is not a Node — it appears only inside Accordion.Items.
//
// Title is plain text and HTML-escaped by the renderer. Apps that need
// icon+label or otherwise-rich summary content should compose with a
// `Section` wrapper around the Accordion (or wait until enough call
// sites motivate promoting Title to `Header []Node`).
type AccordionItem struct {
	Title         string
	Body          []Node
	OpenByDefault bool
}

// Accordion is a body-level collapsible disclosure-group primitive
// using the native HTML5 `<details>/<summary>` pattern. Each Items
// entry renders as a `<details>` element with its Title in `<summary>`
// and its Body nodes as the revealed content.
//
// Why `<details>/<summary>` and not div+script: the native pattern is
// keyboard-accessible by default, ESC- and click-toggleable, and
// requires zero JavaScript. Apps that want fancier transitions or
// Alpine-driven coordination can wrap the Accordion in a `Section`
// with `Attrs` carrying `x-data` etc., or override Class.
//
// Class is an optional CSS class on the wrapping `<div>`; the wrapper
// element is always emitted so apps can target the group as a whole
// (e.g. `divide-y` between items). Empty Class emits no class
// attribute.
//
// Attrs is the optional escape hatch for arbitrary attributes the IR
// doesn't model — Alpine `x-data`, `data-*`, `aria-*`, etc. — applied
// to the outer wrapper. Each entry renders as ` key="value"` after the
// standard attributes, in alphabetical key order (deterministic
// byte-stable output across runs). Values are HTML-escaped; keys are
// validated (issue #1082) — a key carrying an attribute-name-breakout
// byte (whitespace, quote, `=`, `>`, `<`, `/`, `&`, control) is
// dropped, not emitted.
//
// Empty Items emits a bare `<div></div>` wrapper (or just nothing
// inside, when Class and Attrs are also empty); callers can wire
// Accordion unconditionally and rely on the renderer to skip the
// `<details>` markup when there's nothing to show.
type Accordion struct {
	Items []AccordionItem
	Class string
	Attrs map[string]string
}

func (Accordion) node() {}

// IconName is the bounded enum of Lucide icon names the IR knows how
// to render inline. The set covers the chrome-kit needs first; new
// icons require an IR change (extending the enum + adding the path
// data to the renderer's iconPaths table).
type IconName string

const (
	// IconHome is the Lucide "home" icon, typically used for a dashboard or home navigation link.
	IconHome IconName = "home"
	// IconUser is the Lucide "user" icon, typically used for profile or account links.
	IconUser IconName = "user"
	// IconSettings is the Lucide "settings" icon, typically used for configuration or preferences links.
	IconSettings IconName = "settings"
	// IconSearch is the Lucide "search" icon, typically used for search inputs or buttons.
	IconSearch IconName = "search"
	// IconPlus is the Lucide "plus" icon, typically used for create or add actions.
	IconPlus IconName = "plus"
	// IconEdit is the Lucide "edit" icon, typically used for edit or modify actions.
	IconEdit IconName = "edit"
	// IconTrash is the Lucide "trash" icon, typically used for delete or remove actions.
	IconTrash IconName = "trash"
	// IconCheck is the Lucide "check" icon, typically used for confirm or success indicators.
	IconCheck IconName = "check"
	// IconX is the Lucide "x" icon, typically used for close or dismiss actions.
	IconX IconName = "x"
	// IconChevronDown is the Lucide "chevron-down" icon, typically used for expandable sections or dropdowns.
	IconChevronDown IconName = "chevron-down"
	// IconChevronUp is the Lucide "chevron-up" icon, typically used for collapsible sections.
	IconChevronUp IconName = "chevron-up"
	// IconChevronLeft is the Lucide "chevron-left" icon, typically used for previous navigation.
	IconChevronLeft IconName = "chevron-left"
	// IconChevronRight is the Lucide "chevron-right" icon, typically used for next navigation.
	IconChevronRight IconName = "chevron-right"
	// IconMenu is the Lucide "menu" icon (hamburger), typically used for mobile navigation toggles.
	IconMenu IconName = "menu"
	// IconFilter is the Lucide "filter" icon, typically used for filter controls on list pages.
	IconFilter IconName = "filter"
	// IconCalendar is the Lucide "calendar" icon, typically used for date fields or scheduling links.
	IconCalendar IconName = "calendar"
	// IconClock is the Lucide "clock" icon, typically used for time fields or timestamps.
	IconClock IconName = "clock"
	// IconAlertCircle is the Lucide "alert-circle" icon, typically used for warnings or error indicators.
	IconAlertCircle IconName = "alert-circle"
	// IconInfo is the Lucide "info" icon, typically used for informational tooltips or help links.
	IconInfo IconName = "info"
	// IconExternalLink is the Lucide "external-link" icon, typically used to indicate a link opens in a new tab.
	IconExternalLink IconName = "external-link"
	// IconArrowUp is the Lucide "arrow-up" icon, typically used for ascending sort indicators.
	IconArrowUp IconName = "arrow-up"
	// IconArrowDown is the Lucide "arrow-down" icon, typically used for descending sort indicators.
	IconArrowDown IconName = "arrow-down"
	// IconDownload is the Lucide "download" icon, typically used for file download actions.
	IconDownload IconName = "download"
	// IconUpload is the Lucide "upload" icon, typically used for file upload actions.
	IconUpload IconName = "upload"
	// IconLogOut is the Lucide "log-out" icon, typically used for sign-out actions.
	IconLogOut IconName = "log-out"
	// IconBell is the Lucide "bell" icon, typically used for notifications.
	IconBell IconName = "bell"
)

// Icon renders one inline Lucide-style SVG icon. The set of names is
// the IconName enum; unknown names render an empty `<svg>` element
// (silent fallback — a typo doesn't break the page).
//
// Size sets the width/height in pixels. Defaults to 20 (Lucide's
// medium standard) when zero or negative; pass 16 for the compact alternative,
// 24 for the comfortable default-button size, etc. Class is appended
// to the renderer's default `inline-block` class string with a single
// space separator for additional Tailwind utility classes
// (`text-emerald-600`, `mr-2`, etc.).
//
// The renderer emits `<svg>` with Lucide's standard attribute set
// (`stroke="currentColor" stroke-width="1.5" fill="none"` …) followed
// by the matching `<path>` payload. SVG path data is embedded in the
// renderer's iconPaths table; sourced from https://lucide.dev.
type Icon struct {
	Name  IconName
	Size  int
	Class string
}

func (Icon) node() {}

// LinkClass returns the canonical Tailwind class string for inline
// anchor links — the same string the renderer applied automatically
// before v0 issue #625 removed the auto-injection.
//
// Usage: callers that want the standard inline-link appearance (primary
// color, hover underline, focus ring) should set
//
//	view.Link{Class: view.LinkClass(), ...}
//
// Callers that want a different style — sidebar nav pills, breadcrumb
// entries, icon-action tiles — should set their own Class string and
// omit this call. The canonical string is returned by this helper (not
// hard-coded in each call site) so a single change here propagates to
// all opt-in callers when the design language evolves.
func LinkClass() string {
	return "text-primary-700 hover:text-primary-800 dark:text-primary-400 dark:hover:text-primary-300 underline-offset-4 hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 rounded transition-colors duration-150"
}
