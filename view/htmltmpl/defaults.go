// Tier-2 design-language defaults for the html/template renderer.
//
// These are the renderer-default class strings every interactive /
// visible primitive composes (via `viewhelpers.TailwindMergeClass`) with
// the caller's `.Class` field. The defaults encode Hexago's Tier-2 design
// language — emerald primary palette, zinc neutral palette, Inter typography
// (loaded by the chrome kit), `rounded-lg` cards/inputs/buttons, subtle
// `shadow-sm` rests, and `duration-150` state transitions.
//
// # Three-tier framing
//
//  1. Substrate opinions (Tier 1, hard) — already baked into the IR:
//     `<button>` is always a button; focus-visible ring is non-negotiable;
//     `alt` required on `view.Image`; label semantics preserved when
//     visually hidden.
//
//  2. Chrome-kit defaults (Tier 2, soft, one-line overridable) — the
//     class strings in THIS file. Consumers override via the IR's `Class`
//     field; the merge picks the consumer's value when both target the
//     same Tailwind property group.
//
//  3. Consumer concerns (Tier 3) — brand identity beyond tokens, page
//     composition, business logic. The renderer stays out.
//
// # Why constants, not inline strings
//
// Each default is named (`defaultButtonSubmitClass`, `defaultLinkClass`,
// …) so the surface is greppable from across the codebase and one place
// to audit the design language. Adding a new design token = add a named
// constant here + a `viewhelpers.TailwindMergeClass(...)` site in the
// renderer.
//
// # Tailwind safelist
//
// Class strings are literal, so a Tailwind JIT compiler emits their CSS
// once its `content` globs cover this file (the module's view/ directory;
// see the module README), and
// emits the corresponding CSS. Variant-suffixed tokens
// (`hover:bg-primary-700`, `focus-visible:ring-2`) appear as literals so
// no safelist entry is needed.
//
// # Token references (chrome kit)
//
// The default strings reference colors `primary-*`, `zinc-*` and `red-*`
// (the field error list). The Alert defaults carry no colour at all: since
// #4961 the level's colour lives in the UI kit's stylesheet, keyed on the
// `alert alert-<level>` hooks (see defaultAlertStructureClass). The generator's chrome UI kit
// wires `primary` to `emerald` via CSS custom properties:
//
//	:root {
//	    --color-primary-50:  236 253 245;
//	    --color-primary-600:  16 185 129;
//	    ...
//	}
//
// and references the vars in `tailwind.config.js`:
//
//	colors: {
//	    primary: { 50: 'rgb(var(--color-primary-50) / <alpha-value>)', ... },
//	}
//
// Consumers who want a different brand color override only the CSS
// custom properties — no Go code changes, no Tailwind config fork.

package htmltmpl

import (
	"slices"
	"strings"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/viewhelpers"
)

// --- Semantic-class vocabulary (issue #1478) ---------------------------------
//
// Every visible/interactive primitive co-emits a SEMANTIC class
// (framework-agnostic, lowercase-hyphen) FIRST, then its Tier-2
// Tailwind utility default. The semantic class gives the no-build
// `studio` scaffold (hand-authored CSS) a selector to hook; the
// Tailwind tokens keep the `chrome` scaffold (Tailwind build) working
// unchanged. Both scaffolds style the same vocabulary in their own
// idiom — studio via hand CSS, chrome via `@apply`.
//
// The closed vocabulary is owned by the code generator, which checks it
// against both scaffolds' CSS. These constants are the runtime-side
// mirror; a sibling test pins their values.
//
// Semantic class names are kept as named constants (not inline string
// literals) so the surface is greppable and the Tailwind JIT scanner
// still sees the utility tokens that follow them.
const (
	semanticClassField         = "field"
	semanticClassFieldInput    = "field-input"
	semanticClassFieldLabel    = "field-label"
	semanticClassFieldSelect   = "field-select"
	semanticClassFieldTextarea = "field-textarea"
	semanticClassFieldCheckbox = "field-checkbox"
	semanticClassForm          = "form"
	semanticClassBtn           = "btn"
	semanticClassBtnPrimary    = "btn-primary"
	semanticClassBtnSecondary  = "btn-secondary"
	semanticClassBtnIcon       = "btn-icon"
	semanticClassEntityList    = "entity-list"
	semanticClassEntityTable   = "entity-table"
	semanticClassEntityRecord  = "entity-record"
	semanticClassAlert         = "alert"
)

// mergeSemantic composes the class attribute for a primitive: the
// semantic hook ALWAYS leads, followed by the Tailwind-merged default +
// caller override. Centralizing the order here guarantees the semantic
// class is the first token everywhere, so studio's hand-CSS selectors
// match consistently and the chrome `@apply` rules line up.
//
// The semantic token is prepended verbatim (not run through
// TailwindMergeClass) — it is not a Tailwind utility and must never be
// merged/dropped by the conflict resolver. The default + caller tokens
// are merged as before, preserving the existing Tier-2 override
// semantics (a caller's `Class` still displaces conflicting default
// utilities).
func mergeSemantic(semantic, defaultClass, caller string) string {
	merged := viewhelpers.TailwindMergeClass(defaultClass, caller)
	switch {
	case semantic == "":
		return merged
	case merged == "":
		return semantic
	default:
		return semantic + " " + merged
	}
}

// --- Button -----------------------------------------------------------------
//
// Submit / Action / Link kinds share the same outer shape (rounded-lg,
// px-4 py-2, focus-visible ring, transition) and differ only in the
// color treatment. Submit uses the primary palette (high-emphasis CTA);
// Action and Link use the neutral palette (medium-emphasis controls).
//
// `disabled:*` variants give every button a distinct visually-disabled
// state: muted background, muted text, not-allowed cursor, hover/shadow
// neutralized so the button doesn't react to user input. Without these,
// a `<button disabled>` looks identical to an enabled one (the browser's
// default disabled styling is overridden by our background/text classes).
//
// `dark:*` variants (#2665) keep Action / Link buttons legible on dark-mode
// pages (shell.go.tmpl installs class-based dark mode; body gets
// dark:bg-zinc-900). Submit buttons are the primary action in the Nocturne
// style: a 1px accent OUTLINE on transparent, never an accent flood. Border
// and label ride the accent-strong shade (primary-700 light, ≈6:1 on the
// Nocturne card; primary-400 dark, ≈7.4:1), with a 12% accent tint on hover
// and 22% when pressed. Because there is no fill to mute, the outlined
// primary dims to 50% opacity when disabled instead of taking the neutral
// disabled fill the Action/Link pills use.
//
// The washes darken the ground under an unchanged label, so on hover and
// press the label deepens one ramp step (primary-800 light, primary-300
// dark — the view.LinkClass hover shades): see
// defaultButtonSubmitStateInkLight / -Dark below.
const (
	buttonDisabledSuffix     = " disabled:bg-zinc-200 disabled:text-zinc-400 disabled:shadow-none disabled:cursor-not-allowed disabled:hover:bg-zinc-200 dark:disabled:bg-zinc-700 dark:disabled:text-zinc-500 dark:disabled:hover:bg-zinc-700"
	defaultButtonSubmitClass = "inline-flex items-center justify-center px-4 py-2 text-sm font-medium rounded-lg border border-primary-700 bg-transparent text-primary-700 dark:border-primary-400 dark:text-primary-400 hover:bg-primary-500/[.12] active:bg-primary-500/[.22] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 focus-visible:ring-offset-2 transition-colors duration-150 disabled:opacity-50 disabled:cursor-not-allowed disabled:hover:bg-transparent"
	defaultButtonActionClass = "inline-flex items-center justify-center px-4 py-2 text-sm font-medium rounded-lg bg-zinc-100 text-zinc-900 dark:bg-zinc-700 dark:text-zinc-100 shadow-sm hover:bg-zinc-200 dark:hover:bg-zinc-600 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 focus-visible:ring-offset-2 transition-colors duration-150" + buttonDisabledSuffix
	defaultButtonLinkClass   = "inline-flex items-center justify-center px-4 py-2 text-sm font-medium rounded-lg bg-zinc-100 text-zinc-900 dark:bg-zinc-700 dark:text-zinc-100 shadow-sm hover:bg-zinc-200 dark:hover:bg-zinc-600 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 focus-visible:ring-offset-2 transition-colors duration-150" + buttonDisabledSuffix
	// defaultButtonIconClass — the ButtonIcon Tier-2 default: a square ≥44px
	// centered tap target (WCAG 2.5.5) with muted foreground, foreground-only
	// hover, the shared opaque primary focus ring (#4963: at 40% it measured
	// 1.6-1.9:1, under WCAG 1.4.11's 3:1), and NO pill treatment (no
	// background fill, no px-4/py-2, no shadow) — so a caller's plain-icon
	// Class never fights the Kind→class merge (W11 adoption r3: the chrome
	// theme toggle rendered as a bg-zinc-100 pill because the ButtonAction
	// defaults survived TailwindMergeClass). Disabled state is foreground-only
	// too: there is no background to mute on an icon button.
	defaultButtonIconClass = "inline-flex items-center justify-center min-h-[44px] min-w-[44px] rounded-lg text-zinc-500 dark:text-zinc-400 hover:text-zinc-800 dark:hover:text-zinc-200 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150 disabled:text-zinc-300 disabled:cursor-not-allowed dark:disabled:text-zinc-600"
)

// The outlined submit's STATE INKS: on hover and press the label deepens one
// ramp step, so the 12% / 22% washes never cost it contrast. Measured on a
// re-branded ramp the label kept at primary-700 lost AA (orange: 4.41:1 on
// the hover wash, 3.98:1 pressed, against 5.18:1 for the pre-Nocturne white
// on primary-700), and even the Nocturne ramp's pressed wash over the page
// sat at 4.38:1 (#4968). One step deeper clears AA on the washes of every
// Tailwind ramp whose accent-strong shade is itself an AA text colour on
// that surface (TestNocturne_StateInksHoldAAOnRebrandedRamps). A DISABLED
// button does not react to hover, so its hovered label stays at the rest
// ink, like its wash (disabled:hover:bg-transparent).
//
// They are kept apart from defaultButtonSubmitClass because they must only
// ever deepen the DEFAULT label: buttonSubmitDefault adds each mode's inks
// only when the caller's Class leaves that mode's label colour alone.
const (
	defaultButtonSubmitInkLight      = "text-primary-700"
	defaultButtonSubmitInkDark       = "dark:text-primary-400"
	defaultButtonSubmitStateInkLight = "hover:text-primary-800 active:text-primary-800 disabled:hover:text-primary-700"
	defaultButtonSubmitStateInkDark  = "dark:hover:text-primary-300 dark:active:text-primary-300 dark:disabled:hover:text-primary-400"
)

// buttonSubmitDefault returns the ButtonSubmit Tier-2 default for a caller
// Class: the outline plus the state inks of each mode whose label colour the
// caller did not restate. A caller that recolours the label (the filled
// danger confirm's text-white, "Save & add another"'s text-zinc-900, a
// frozen views.go's own overrides) owns that label in every state:
// TailwindMergeClass partitions conflict groups by variant, so a hover ink
// left in the default would survive the caller's base text colour and
// repaint its label primary on hover and press. Whether the caller restates
// the colour is decided by the same merge the renderer runs — the default
// ink survives TailwindMergeClass(ink, caller) exactly when no caller token
// shares its conflict group.
func buttonSubmitDefault(caller string) string {
	parts := []string{defaultButtonSubmitClass}
	for _, m := range [...]struct{ ink, state string }{
		{defaultButtonSubmitInkLight, defaultButtonSubmitStateInkLight},
		{defaultButtonSubmitInkDark, defaultButtonSubmitStateInkDark},
	} {
		if slices.Contains(strings.Fields(viewhelpers.TailwindMergeClass(m.ink, caller)), m.ink) {
			parts = append(parts, m.state)
		}
	}
	return strings.Join(parts, " ")
}

// semanticButtonClasses returns the space-joined semantic hooks for the
// given ButtonKind: pill buttons carry `btn`, plus a kind suffix
// (`btn-primary` for the high-emphasis submit CTA, `btn-secondary` for
// the neutral Action / Link controls). Co-emitted FIRST, before the
// Tier-2 Tailwind defaults, so the studio scaffold can style buttons by
// these stable hooks (issue #1478). ButtonIcon carries `btn-icon`
// ALONE — deliberately without `btn`, so the chrome scaffold's `.btn`
// pill rule (h-9 px-4 shadow-sm) never reaches icon buttons (the W11
// adoption-r3 escape the icon Kind exists for). Unknown kinds return
// the empty string so the renderer's existing error-path validation is
// unchanged.
func semanticButtonClasses(kind view.ButtonKind) string {
	switch kind {
	case view.ButtonSubmit:
		return semanticClassBtn + " " + semanticClassBtnPrimary
	case view.ButtonAction, view.ButtonLink:
		return semanticClassBtn + " " + semanticClassBtnSecondary
	case view.ButtonIcon:
		return semanticClassBtnIcon
	}
	return ""
}

// defaultButtonClass returns the Tier-2 default for the given ButtonKind and
// caller Class (only the submit default depends on the caller — see
// buttonSubmitDefault). Unknown kinds return the empty string so the
// renderer falls through to its existing error-path validation (an unknown
// kind is a renderer error, not a class-string concern).
func defaultButtonClass(kind view.ButtonKind, caller string) string {
	switch kind {
	case view.ButtonSubmit:
		return buttonSubmitDefault(caller)
	case view.ButtonAction:
		return defaultButtonActionClass
	case view.ButtonLink:
		return defaultButtonLinkClass
	case view.ButtonIcon:
		return defaultButtonIconClass
	}
	return ""
}

// --- Link -------------------------------------------------------------------
//
// Canonical inline anchor styling — primary-colored text, underline on
// hover, ring on keyboard focus. Distinct from `ButtonLink` (which renders
// a <button> with link semantics for in-form Cancel buttons etc.).
//
// Issue #625: this constant is NO LONGER auto-injected onto every <a> by
// the renderer. It is the backing value for view.LinkClass() — callers
// that want the standard inline-link appearance opt in explicitly with
//
//	view.Link{Class: view.LinkClass(), ...}
//
// The constant is kept here (rather than only in view/ir.go) so the
// Tailwind JIT compiler can scan this file's content glob and emit the
// CSS. Moving it solely to ir.go would require updating the tailwind
// content config for every scaffolded project.
const defaultLinkClass = "text-primary-700 hover:text-primary-800 dark:text-primary-400 dark:hover:text-primary-300 underline-offset-4 hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 rounded transition-colors duration-150"

// --- Form / Field ----------------------------------------------------------

// defaultFormClass — stacks form children with 4 design-grid steps of
// vertical space. Matches the typical form layout (label + input + error
// list per row, rows separated by a comfortable rhythm).
const defaultFormClass = "space-y-4"

// defaultFieldInputClass — text-shaped inputs (text/email/number/
// password/date/month/textarea). Block-level, full-width, rounded-lg,
// zinc border, primary focus ring.
//
// `dark:*` variants (#2665): inputs use zinc-800 background and zinc-100
// text so form fields don't render as blinding white boxes on dark-mode pages
// (shell.go.tmpl installs class-based dark mode; body gets dark:bg-zinc-900).
//
// Placeholder ink (#4962): zinc-500 in light mode (6.0:1 on the Nocturne
// near-white input, 4.8:1 on a stock white one); zinc-400 was 2.6:1, under
// WCAG 1.4.3's 4.5:1. The dark zinc-400 measures 5.3:1 / 5.8:1 on the
// zinc-800 input and stays. The code generator's compiled Tailwind class
// list carries both tokens so a non-vendored app's compiled CSS keeps them.
//
// Boundary and focus ring (#4963, WCAG 1.4.11's 3:1): the border is
// zinc-500 / dark zinc-400, at least 4.4:1 against the input, page, card and
// overlay surfaces on the Nocturne ramp and on stock zinc (zinc-300 measured
// 1.3-1.9:1 and dark zinc-600 1.8-2.7:1; no ramp step sits between 400 and
// 500 in light mode). The focus ring is the OPAQUE accent, primary-500 (at
// least 3.6:1 on every surface); at 30% it measured 1.4-1.6:1. The chrome
// fence's .field-input / .field-textarea / .field-select mirror these.
const defaultFieldInputClass = "block w-full rounded-lg border border-zinc-500 dark:border-zinc-400 bg-white dark:bg-zinc-800 text-zinc-900 dark:text-zinc-100 placeholder:text-zinc-500 dark:placeholder:text-zinc-400 px-3 py-2 text-sm shadow-sm focus-visible:border-primary-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150"

// defaultFieldCheckboxInputClass — the <input type="checkbox">
// element. Inline-sized native widget (not the block/full-width text
// input shape) with a small right-margin so the label text reads
// inline next to it. Primary focus ring matches the text input
// default (opaque since #4963). Closes #1485.
const defaultFieldCheckboxInputClass = "inline-block align-middle h-4 w-4 rounded border-zinc-300 text-primary-600 mr-2 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500"

// defaultFieldCheckboxWrapperClass — the wrapping <label> on a
// FieldCheckbox row. Uses a BLOCK-level `flex` (not `inline-flex`) so the
// checkbox + label sit on a single row (via items-center gap-2) while the
// wrapper itself still occupies its own line — the same block-box discipline
// as defaultFieldWrapperClass (`field block`). `inline-flex` left the wrapper
// an inline box, so (a) a trailing checkbox row and the form's Submit button
// collided on one line, and (b) the form's `space-y-4` margin-top was silently
// dropped (margin-top is ignored on inline boxes). Block-level `flex` clears
// both. Closes #1485; UX-B block-clear fix for the checkbox+submit collision.
const defaultFieldCheckboxWrapperClass = "field flex items-center gap-2"

// defaultFieldCheckboxLabelClass — the <span> wrapping the visible
// label text on a FieldCheckbox row. Drops the `block` from the
// generic label default so the text reads inline with the checkbox.
// Closes #1485.
const defaultFieldCheckboxLabelClass = "field-label text-sm font-medium text-zinc-700 dark:text-zinc-300"

// defaultFieldSelectClass — <select> inputs. Same shape as the text
// input default, but `appearance-none` hides the native browser chevron
// (whose position is browser-controlled and not CSS-positionable) and
// `pr-9` reserves room for the custom chevron rendered by the chrome
// kit's CSS (`select` rule with the inline-SVG background-image at
// `right 0.75rem center`). Consumers without the chrome kit get a
// padded-but-chevronless <select> until they add the CSS rule
// themselves.
//
// `dark:*` variants (#2665), the 3:1 border and the opaque focus ring
// (#4963): same rationale as defaultFieldInputClass.
const defaultFieldSelectClass = "block w-full rounded-lg border border-zinc-500 dark:border-zinc-400 bg-white dark:bg-zinc-800 text-zinc-900 dark:text-zinc-100 px-3 py-2 pr-9 text-sm shadow-sm appearance-none focus-visible:border-primary-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150"

// defaultFieldRadioGroupClass — the wrapping <fieldset> on a FieldRadio
// group. Drops native fieldset chrome (border/padding) and lays the
// options out as an inline-flex wrapping row with a small gap, matching
// the FilterBar radio-group treatment. Reuses the `field` semantic hook
// (no new closed-vocabulary class) so studio/chrome CSS can target it.
const defaultFieldRadioGroupClass = "border-0 p-0 m-0 inline-flex flex-wrap gap-3"

// defaultFieldRadioItemClass — the per-option <label> wrapping one
// radio <input> and its text. Inline-flex so the control and label read
// on a single row; pointer cursor signals it is clickable.
const defaultFieldRadioItemClass = "inline-flex items-center gap-1.5 cursor-pointer text-sm text-zinc-700 dark:text-zinc-300"

// defaultFieldRadioInputClass — the <input type="radio"> element.
// Native-sized inline widget with the primary focus ring, matching the
// checkbox input treatment (radio and checkbox are the same widget
// family; opaque since #4963).
const defaultFieldRadioInputClass = "h-4 w-4 border-zinc-300 text-primary-600 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500"

// defaultFieldRadioOptionLabelClass — the <span> wrapping each option's
// visible text inside its per-option <label>. Inline (no `block`) so it
// reads next to its radio button.
const defaultFieldRadioOptionLabelClass = "field-label text-sm font-medium text-zinc-700 dark:text-zinc-300"

// defaultFieldLabelClass — the <span> that wraps the visible Label text.
// Renderer applies this only when the caller hasn't set `LabelClass` or
// `LabelHidden` (those override entirely). Block-level so the label sits
// on its own row above the input.
//
// `dark:text-zinc-300` (#2665): label text must be legible on dark-mode pages.
const defaultFieldLabelClass = "field-label block text-sm font-medium text-zinc-700 dark:text-zinc-300"

// defaultFieldWrapperClass — the wrapping `<label>` element on every
// text-shaped / select / textarea / checkbox Field. Default is `block`
// so the form's `space-y-4` (margin-top on consecutive children) is
// actually honored — `<label>` defaults to `display: inline` in browsers,
// and `margin-top` on a non-replaced inline element is silently ignored.
// Without this, multi-field forms render with their rows stacked tight
// against each other.
const defaultFieldWrapperClass = "field block"

// defaultFieldErrorListClass — the <ul> that wraps server-side validation
// messages under a field.
const defaultFieldErrorListClass = "mt-1 text-sm text-red-700 dark:text-red-400 list-disc list-inside space-y-0.5"

// defaultFieldHelperTextClass — the <p> that wraps Field.HelperText (a
// muted hint rendered below the input, above any Errors). Uses `field-helper-text`
// as its semantic hook so scaffold CSS can target it, followed by muted
// zinc styling that reads clearly without competing with error messages.
const defaultFieldHelperTextClass = "mt-1 text-xs text-zinc-500 dark:text-zinc-400"

// --- Table -----------------------------------------------------------------

// defaultTableClass — full-width data table with subtle row dividers and
// the standard text size. Matches Linear/Stripe-feeling dashboard
// density.
const defaultTableClass = "w-full divide-y divide-zinc-200 text-sm"

// --- Icon -----------------------------------------------------------------
//
// The Pagination, EmptyState, FilterBar, and LoadingState default-class
// constants were removed in the IR-tier tidy-up (Phase 2): those four
// components were demoted out of the IR to Tier-2 builders, and each builder
// package (view/pagination, .../emptystate, .../filterbar,
// .../loadingstate) now carries its own default-class strings — both for
// rendering and for the Tailwind JIT content scanner.

// defaultIconClass — inline display with the size attributes already
// emitted by the renderer. Color is `currentColor`-stroke (Lucide
// convention) so the icon inherits the parent's text color.
const defaultIconClass = "inline-block"

// --- Alert ----------------------------------------------------------------

// Per-level alert defaults: STRUCTURE ONLY (rounded-lg, a 1px border,
// padding, text size) since #4961. The colour of each level lives in the UI
// kit's stylesheet, keyed on the `alert alert-<level>` hooks renderAlert
// co-emits: the chrome fence's .alert-info / -success / -warn / -error ride
// its self-switching --tone-* tokens (a tone wash, the tone as text and as a
// 25% border, light and dark), and the studio admin.css styles the same
// hooks. The pre-#4961 defaults painted sky / emerald / amber / red utilities
// inline; a utility beats the fence's component rule, so those inline colours
// kept every chrome alert on the pre-Nocturne palette.
//
// Compatibility: a vendored app that bumps the runtime without running
// `hexago upgrade` has no .alert-<level> rule yet and renders its alerts
// uncoloured until it upgrades. A non-vendored app never
// compiled the old utilities (its content globs do not scan the runtime
// module), so its alerts were already uncoloured and gain colour on upgrade.
//
// The four levels share one string; they stay four constants so the level
// switch (and the exports the tests read) keep one name per level.
const (
	defaultAlertStructureClass = "rounded-lg border px-4 py-3 text-sm"
	defaultAlertInfoClass      = defaultAlertStructureClass
	defaultAlertSuccessClass   = defaultAlertStructureClass
	defaultAlertWarnClass      = defaultAlertStructureClass
	defaultAlertErrorClass     = defaultAlertStructureClass
)

// defaultAlertClass returns the Tier-2 default for the given AlertLevel.
func defaultAlertClass(level view.AlertLevel) string {
	switch level {
	case view.AlertInfo:
		return defaultAlertInfoClass
	case view.AlertSuccess:
		return defaultAlertSuccessClass
	case view.AlertWarn:
		return defaultAlertWarnClass
	case view.AlertError:
		return defaultAlertErrorClass
	}
	return ""
}

// --- Modal ---------------------------------------------------------------

// `dark:bg-zinc-800` (#2665): modal surface uses zinc-800 on dark pages,
// matching the sidebar and card surfaces in the chrome kit.
const defaultModalClass = "rounded-xl bg-white dark:bg-zinc-800 shadow-xl p-6 max-w-md mx-auto"

// The LoadingState skeleton default class and scoped CSS were removed in the
// IR-tier tidy-up (Phase 2): LoadingState is now a Tier-2 builder and
// view/loadingstate carries its own defaultClass + ScopedCSS.
