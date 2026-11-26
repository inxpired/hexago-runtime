package view

// Conformance fixtures: every Renderer implementation must produce the
// Want bytes for the given Node. The fixtures serve three purposes:
//
//  1. Lock the wire shape of IR. When a node's emitted HTML changes,
//     every backend sees the same change at the same time.
//  2. Catch drift between backends. If html/template and Templ
//     disagree, one of them fails the same table.
//  3. Document the expected rendering for humans reading the code.
//
// The *testing.T driver lives in the conformancetest subpackage so
// the main view package stays free of the testing import.

import (
	"fmt"
	"regexp"
	"strings"
)

// Fixture is one conformance case.
type Fixture struct {
	Name string
	Mode RenderMode
	Node Node
	Want string
}

// RenderMode selects which Renderer method the fixture exercises.
type RenderMode int

const (
	// ModeFragment selects the Fragment render path, exercising the renderer's partial-page output.
	ModeFragment RenderMode = iota
	// ModePage selects the full-page render path, exercising the renderer's complete HTML document output.
	ModePage
)

// balancedcardgridScopedCSS returns the inline <style> block emitted by
// balancedcardgrid.Grid() as its first child. The mobile-breakpoint value is
// sourced from [MobileCollapseMaxWidth] so the fixture stays in sync with the
// canonical constant — no hand-typed 767.98 literal appears in this file.
// Used by the balancedcardgrid conformance fixtures. Closes #1147.
func balancedcardgridScopedCSS() string {
	return "<style>\n" +
		".balancedcardgrid-card {\n" +
		"  transition: transform 0.22s ease, box-shadow 0.22s ease;\n" +
		"}\n" +
		".balancedcardgrid-card:hover {\n" +
		"  transform: translateY(-4px);\n" +
		"  box-shadow: 0 8px 24px rgba(0,0,0,0.14);\n" +
		"}\n" +
		"/* prefers-reduced-motion: suppress hover lift */\n" +
		"@media (prefers-reduced-motion: reduce) {\n" +
		"  .balancedcardgrid-card {\n" +
		"    transition: none;\n" +
		"  }\n" +
		"  .balancedcardgrid-card:hover {\n" +
		"    transform: none;\n" +
		"    box-shadow: none;\n" +
		"  }\n" +
		"}\n" +
		"/* .no-anim class: headless programmatic suppression */\n" +
		".no-anim .balancedcardgrid-card,\n" +
		".no-anim.balancedcardgrid-card {\n" +
		"  transition: none;\n" +
		"}\n" +
		".no-anim .balancedcardgrid-card:hover,\n" +
		".no-anim.balancedcardgrid-card:hover {\n" +
		"  transform: none;\n" +
		"  box-shadow: none;\n" +
		"}\n" +
		"/* Mobile collapse at ≤" + MobileCollapseMaxWidth + ": stack rows vertically (closes #1147). */\n" +
		"@media (max-width: " + MobileCollapseMaxWidth + ") {\n" +
		"  .balancedcardgrid-row {\n" +
		"    flex-direction: column;\n" +
		"  }\n" +
		"}\n" +
		"</style>"
}

// bentogridScopedCSS returns the inline <style> block emitted by
// bentogrid.BentoGrid() as its first child. The mobile-breakpoint value is
// sourced from [MobileCollapseMaxWidth] so the fixture stays in sync with the
// canonical constant — no hand-typed 767.98 literal appears in this file.
// Used by the bentogrid conformance fixtures below.
func bentogridScopedCSS() string {
	return fmt.Sprintf(`<style>
.bentogrid-tile {
  border-radius: 0.5rem;
  overflow: hidden;
  background: var(--surface-overlay, #f3f4f6);
  min-height: 200px;
  transition: transform 0.22s ease, box-shadow 0.22s ease;
}
.bentogrid-tile:hover {
  transform: translateY(-4px);
  box-shadow: 0 8px 24px rgba(0,0,0,0.14);
}
.bentogrid-tile-img-wrap {
  position: absolute;
  inset: 0;
  width: 100%%;
  height: 100%%;
}
/* imagefade wrapper inside the tile: stretch to fill */
.bentogrid-tile-img-wrap > div {
  width: 100%%;
  height: 100%%;
}
.bentogrid-tile-img {
  width: 100%%;
  height: 100%%;
  object-fit: cover;
  display: block;
}
.bentogrid-tile-body {
  position: relative;
  z-index: 1;
  padding: 1rem;
  display: flex;
  flex-direction: column;
  justify-content: center;
  align-items: flex-start;
  height: 100%%;
}
.bentogrid-tile-body--overlay {
  position: absolute;
  bottom: 0;
  left: 0;
  right: 0;
  height: auto;
  justify-content: flex-end;
  background: transparent;
  z-index: 2;
}
/* prefers-reduced-motion: suppress hover lift.
   Both animation and transition are zeroed per view-patterns.md §6 contract.
   !important overrides possible consumer stylesheet specificity (issue #1023). */
@media (prefers-reduced-motion: reduce) {
  .bentogrid-tile {
    animation: none !important;
    transition: none !important;
  }
  .bentogrid-tile:hover {
    transform: none;
    box-shadow: none;
  }
}
/* .no-anim class: headless programmatic suppression.
   Mirrors the prefers-reduced-motion rule without requiring a media query.
   !important ensures the suppression wins over consumer stylesheet rules. */
.no-anim .bentogrid-tile,
.no-anim.bentogrid-tile {
  animation: none !important;
  transition: none !important;
}
.no-anim .bentogrid-tile:hover,
.no-anim.bentogrid-tile:hover {
  transform: none;
  box-shadow: none;
}
/* mobile collapse: single column at ≤%s */
@media (max-width: %s) {
  .bentogrid {
    grid-template-columns: 1fr !important;
  }
  .bentogrid-tile {
    grid-column: span 1 !important;
    grid-row: span 1 !important;
  }
}
</style>`, MobileCollapseMaxWidth, MobileCollapseMaxWidth)
}

// Fixtures returns the canonical table. Renderers call this from
// their own tests via conformancetest.Run. The slice is returned by
// value so callers cannot mutate the shared set.
func Fixtures() []Fixture {
	// bentogrid, stickyscroll, alternatingrows, and balancedcardgrid fixtures
	// are appended separately because they embed the scoped CSS string which
	// must reference [MobileCollapseMaxWidth] rather than a hardcoded 767.98
	// literal (enforced by TestNoHandTyped767_98InEmissionCode). magazinesplitrow,
	// rotator, and testimonialspotlight fixtures close the Wave-4 conformance
	// gap (#932, #942, #953). modalFixtures, datalistFixtures, and avatarFixtures
	// close the Wave-6 conformance gap (#778, #1043). alternatingrowsFixtures
	// closes the #1115 conformance gap for the alternatingrows package.
	// balancedcardgridFixtures closes the #1147 mobile-collapse gap.
	//
	// Pagination / FilterBar / EmptyState / LoadingState fixtures are NOT here:
	// those four were demoted out of the IR to Tier-2 builders (IR-tier tidy-up
	// Phase 2). Their byte-identity coverage now lives in the builder packages'
	// golden tests (view/pagination, .../filterbar, .../emptystate,
	// .../loadingstate).
	out := coreFixtures()
	out = append(out, bentogridFixtures()...)
	out = append(out, stickyscrollFixtures()...)
	out = append(out, alternatingrowsFixtures()...)
	out = append(out, balancedcardgridFixtures()...)
	out = append(out, magazinesplitrowFixtures()...)
	out = append(out, rotatorFixtures()...)
	out = append(out, testimonialspotlightFixtures()...)
	out = append(out, modalFixtures()...)
	out = append(out, datalistFixtures()...)
	out = append(out, avatarFixtures()...)
	return out
}

// coreFixtures returns all conformance fixtures except the bentogrid group.
// Split out so Fixtures() can append the bentogrid slice (which uses
// bentogridScopedCSS() to avoid hand-typed 767.98 literals).
func coreFixtures() []Fixture {
	return []Fixture{
		{
			Name: "Text escaped",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{Text{Value: "a <b> & 'c'"}}},
			Want: `<div>a &lt;b&gt; &amp; &#39;c&#39;</div>`,
		},
		{
			Name: "Heading levels",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Heading{Level: 1, Text: "T1"},
				Heading{Level: 3, Text: "T3"},
			}},
			Want: `<div><h1>T1</h1><h3>T3</h3></div>`,
		},
		{
			Name: "Inline styles",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Paragraph{Children: []Node{
					Text{Value: "Hello "},
					Inline{Style: InlineStrong, Value: "bold"},
					Text{Value: " "},
					Inline{Style: InlineEm, Value: "it"},
					Text{Value: " "},
					Inline{Style: InlineCode, Value: "c()"},
				}},
			}},
			Want: `<div><p>Hello <strong>bold</strong> <em>it</em> <code>c()</code></p></div>`,
		},
		{
			Name: "Alert success",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{Alert{Level: AlertSuccess, Message: "Saved!"}}},
			Want: `<div><div class="alert alert-success rounded-lg border px-4 py-3 text-sm" role="alert">Saved!</div></div>`,
		},
		{
			Name: "Fragment id",
			Mode: ModeFragment,
			Node: Fragment{ID: "books", Children: []Node{Text{Value: "x"}}},
			Want: `<div id="books">x</div>`,
		},
		{
			// Closes #3331. Fragment.Attrs is the escape hatch on the
			// wrapping <div>: the htmx list-swap target carries aria-live
			// so screen readers announce create/update/delete list
			// refreshes (WCAG 4.1.3). An id key in Attrs is deduped
			// against the typed ID field so the wrapper never emits two
			// id attributes; the id= comes first, then Attrs keys in
			// alphabetical order.
			Name: "Fragment with attrs and id dedup",
			Mode: ModeFragment,
			Node: Fragment{ID: "books", Attrs: map[string]string{"aria-live": "polite", "id": "ignored"}, Children: []Node{Text{Value: "x"}}},
			Want: `<div id="books" aria-live="polite">x</div>`,
		},
		{
			// Fragment.Attrs without a typed ID: keys emit in alphabetical
			// order after the bare <div, no dedup involved.
			Name: "Fragment with attrs no id",
			Mode: ModeFragment,
			Node: Fragment{Attrs: map[string]string{"aria-live": "polite", "role": "status"}, Children: []Node{Text{Value: "x"}}},
			Want: `<div aria-live="polite" role="status">x</div>`,
		},
		{
			Name: "Section tag",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Section{Tag: SectionArticle, Class: "card", ID: "c1", Children: []Node{
					Heading{Level: 2, Text: "Hi"},
				}},
			}},
			Want: `<div><article class="card" id="c1"><h2>Hi</h2></article></div>`,
		},
		{
			Name: "List unordered",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				List{Items: []Node{Text{Value: "a"}, Text{Value: "b"}}},
			}},
			Want: `<div><ul class="entity-list"><li>a</li><li>b</li></ul></div>`,
		},
		{
			Name: "List ordered",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				List{Ordered: true, Items: []Node{Text{Value: "x"}}},
			}},
			Want: `<div><ol class="entity-list"><li>x</li></ol></div>`,
		},
		{
			Name: "Table basic",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Table{
					Columns: []string{"A", "B"},
					Rows: [][]Node{
						{Text{Value: "1"}, Text{Value: "2"}},
						{Text{Value: "3"}, Text{Value: "4"}},
					},
				},
			}},
			Want: `<div><table class="entity-table w-full divide-y divide-zinc-200 text-sm"><thead><tr><th scope="col">A</th><th scope="col">B</th></tr></thead><tbody><tr><td>1</td><td>2</td></tr><tr><td>3</td><td>4</td></tr></tbody></table></div>`,
		},
		{
			// Issue #625: bare Link renders without any class attribute.
			// Callers opt in to the canonical inline-anchor styling via
			// view.LinkClass(); the default <a> is unstyled.
			Name: "Link plain",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{Link{Href: "/books", Label: "All books"}}},
			Want: `<div><a href="/books">All books</a></div>`,
		},
		{
			// Issue #625: bare Link with HTMX attrs renders without a class.
			Name: "Link htmx",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Link{Href: "/books", Label: "Refresh", Behavior: HTMXBehavior{Get: "/books", Target: "#books", Swap: "outerHTML"}},
			}},
			Want: `<div><a href="/books" hx-get="/books" hx-target="#books" hx-swap="outerHTML">Refresh</a></div>`,
		},
		{
			// Explicit opt-in via LinkClass() — the canonical inline-anchor
			// styling flows through unchanged.
			Name: "Link with explicit LinkClass",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{Link{Href: "/books", Label: "All books", Class: LinkClass()}}},
			Want: `<div><a href="/books" class="text-primary-700 hover:text-primary-800 dark:text-primary-400 dark:hover:text-primary-300 underline-offset-4 hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 rounded transition-colors duration-150">All books</a></div>`,
		},
		{
			Name: "Button submit",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{Button{Label: "Save", Kind: ButtonSubmit}}},
			Want: `<div><button type="submit" class="btn btn-primary inline-flex items-center justify-center px-4 py-2 text-sm font-medium rounded-lg border border-primary-700 bg-transparent text-primary-700 dark:border-primary-400 dark:text-primary-400 hover:bg-primary-500/[.12] active:bg-primary-500/[.22] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 focus-visible:ring-offset-2 transition-colors duration-150 disabled:opacity-50 disabled:cursor-not-allowed disabled:hover:bg-transparent hover:text-primary-800 active:text-primary-800 disabled:hover:text-primary-700 dark:hover:text-primary-300 dark:active:text-primary-300 dark:disabled:hover:text-primary-400">Save</button></div>`,
		},
		{
			Name: "Button action htmx",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Button{Label: "Delete", Kind: ButtonAction, Behavior: HTMXBehavior{Delete: "/books/1", Target: "closest tr", Swap: "delete"}},
			}},
			Want: `<div><button type="button" class="btn btn-secondary inline-flex items-center justify-center px-4 py-2 text-sm font-medium rounded-lg bg-zinc-100 text-zinc-900 dark:bg-zinc-700 dark:text-zinc-100 shadow-sm hover:bg-zinc-200 dark:hover:bg-zinc-600 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 focus-visible:ring-offset-2 transition-colors duration-150 disabled:bg-zinc-200 disabled:text-zinc-400 disabled:shadow-none disabled:cursor-not-allowed disabled:hover:bg-zinc-200 dark:disabled:bg-zinc-700 dark:disabled:text-zinc-500 dark:disabled:hover:bg-zinc-700" hx-delete="/books/1" hx-target="closest tr" hx-swap="delete">Delete</button></div>`,
		},
		{
			// ButtonIcon (W11 adoption r3): the icon Kind's Tier-2 defaults are
			// icon-shaped — a ≥44px centered tap target, muted foreground,
			// focus ring — and carry NO pill treatment (no bg fill, no
			// px-4/py-2, no shadow), so plain-icon chrome controls never fight
			// the Kind→class merge the way ButtonAction's bg-zinc-100 defaults
			// do. The semantic hook is `btn-icon` ALONE (not `btn`), keeping
			// the chrome scaffold's `.btn` pill rule off icon buttons.
			Name: "Button icon",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Button{Label: "X", Kind: ButtonIcon, AriaLabel: "Close dialog"},
			}},
			Want: `<div><button type="button" class="btn-icon inline-flex items-center justify-center min-h-[44px] min-w-[44px] rounded-lg text-zinc-500 dark:text-zinc-400 hover:text-zinc-800 dark:hover:text-zinc-200 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150 disabled:text-zinc-300 disabled:cursor-not-allowed dark:disabled:text-zinc-600" aria-label="Close dialog">X</button></div>`,
		},
		{
			// The sanctioned topbar-cluster layout (W11 adoption r3): a
			// Fragment renders a <div> wrapper, and in a flex row that WRAPPER
			// is the effective flex child — layout-affecting utilities on the
			// inner button (ml-auto) are inert. The contract: hoist layout
			// classes onto the wrapper via Fragment.Attrs["class"]; the icon
			// button inside keeps only its own hooks (here the delegation
			// class `theme-toggle`, appended after the Tier-2 icon defaults).
			Name: "Button icon in class-hoisted fragment wrapper",
			Mode: ModeFragment,
			Node: Fragment{Attrs: map[string]string{"class": "ml-auto"}, Children: []Node{
				Button{Label: "X", Kind: ButtonIcon, Class: "theme-toggle", AriaLabel: "Toggle dark mode", Attrs: map[string]string{"aria-pressed": "false"}},
			}},
			Want: `<div class="ml-auto"><button type="button" class="btn-icon inline-flex items-center justify-center min-h-[44px] min-w-[44px] rounded-lg text-zinc-500 dark:text-zinc-400 hover:text-zinc-800 dark:hover:text-zinc-200 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150 disabled:text-zinc-300 disabled:cursor-not-allowed dark:disabled:text-zinc-600 theme-toggle" aria-label="Toggle dark mode" aria-pressed="false">X</button></div>`,
		},
		{
			Name: "Form with fields",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Form{
					Method:   "POST",
					Action:   "/books",
					Behavior: HTMXBehavior{Post: "/books", Target: "#books", Swap: "beforeend"},
					Fields: []Node{
						Field{Name: "title", Label: "Title", Type: FieldText, Required: true, Placeholder: "e.g. Dune"},
						Field{Name: "pages", Label: "Pages", Type: FieldNumber, Value: "0"},
					},
					Submit: &Button{Label: "Create", Kind: ButtonSubmit},
				},
			}},
			Want: `<div><form method="POST" action="/books" class="form space-y-4" hx-post="/books" hx-target="#books" hx-swap="beforeend"><label class="field block"><span class="field-label block text-sm font-medium text-zinc-700 dark:text-zinc-300">Title<span aria-hidden="true" class="ml-0.5 text-red-500">*</span><span class="sr-only"> (required)</span></span><input type="text" name="title" placeholder="e.g. Dune" required class="field-input block w-full rounded-lg border border-zinc-500 dark:border-zinc-400 bg-white dark:bg-zinc-800 text-zinc-900 dark:text-zinc-100 placeholder:text-zinc-500 dark:placeholder:text-zinc-400 px-3 py-2 text-sm shadow-sm focus-visible:border-primary-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150" aria-required="true"></label><label class="field block"><span class="field-label block text-sm font-medium text-zinc-700 dark:text-zinc-300">Pages</span><input type="number" name="pages" value="0" class="field-input block w-full rounded-lg border border-zinc-500 dark:border-zinc-400 bg-white dark:bg-zinc-800 text-zinc-900 dark:text-zinc-100 placeholder:text-zinc-500 dark:placeholder:text-zinc-400 px-3 py-2 text-sm shadow-sm focus-visible:border-primary-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150"></label><button type="submit" class="btn btn-primary inline-flex items-center justify-center px-4 py-2 text-sm font-medium rounded-lg border border-primary-700 bg-transparent text-primary-700 dark:border-primary-400 dark:text-primary-400 hover:bg-primary-500/[.12] active:bg-primary-500/[.22] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 focus-visible:ring-offset-2 transition-colors duration-150 disabled:opacity-50 disabled:cursor-not-allowed disabled:hover:bg-transparent hover:text-primary-800 active:text-primary-800 disabled:hover:text-primary-700 dark:hover:text-primary-300 dark:active:text-primary-300 dark:disabled:hover:text-primary-400">Create</button></form></div>`,
		},
		{
			Name: "Field textarea",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Field{Name: "bio", Label: "Bio", Type: FieldTextarea, Value: "hi"},
			}},
			Want: `<div><label class="field block"><span class="field-label block text-sm font-medium text-zinc-700 dark:text-zinc-300">Bio</span><textarea name="bio" class="field-textarea block w-full rounded-lg border border-zinc-500 dark:border-zinc-400 bg-white dark:bg-zinc-800 text-zinc-900 dark:text-zinc-100 placeholder:text-zinc-500 dark:placeholder:text-zinc-400 px-3 py-2 text-sm shadow-sm focus-visible:border-primary-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150">hi</textarea></label></div>`,
		},
		{
			Name: "Field checkbox checked",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Field{Name: "active", Label: "Active", Type: FieldCheckbox, Value: "true"},
			}},
			// value="true" is emitted so the handler's r.FormValue(field)=="true" decode
			// reads a checked checkbox correctly. Without it the browser submits field=on
			// (HTML default), which the handler reads as false. Closes #1421.
			//
			// The checkbox uses its own default-class trio (block-level flex
			// wrapper + native-sized inline input + non-block label span)
			// so it renders as a checkbox row on its own line, not a
			// full-width bordered box stacked on top of the label, and does
			// not collide with a trailing Submit button. Closes #1485 (CSS
			// half); block-clear via `flex` instead of `inline-flex` (UX-B).
			Want: `<div><label class="field flex items-center gap-2"><input type="checkbox" name="active" value="true" checked class="field-checkbox inline-block align-middle h-4 w-4 rounded border-zinc-300 text-primary-600 mr-2 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500"><span class="field-label text-sm font-medium text-zinc-700 dark:text-zinc-300">Active</span></label></div>`,
		},
		{
			Name: "Field search",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Field{Name: "q", Label: "Search", Type: FieldSearch, Placeholder: "Find\xe2\x80\xa6"},
			}},
			// FieldSearch renders <input type="search"> — the browser's
			// native search box (with a clear button). Otherwise identical
			// to FieldText: same field-input semantic hook, same label
			// wrapper, full placeholder/value support. Closes #1839.
			Want: `<div><label class="field block"><span class="field-label block text-sm font-medium text-zinc-700 dark:text-zinc-300">Search</span><input type="search" name="q" placeholder="Find…" class="field-input block w-full rounded-lg border border-zinc-500 dark:border-zinc-400 bg-white dark:bg-zinc-800 text-zinc-900 dark:text-zinc-100 placeholder:text-zinc-500 dark:placeholder:text-zinc-400 px-3 py-2 text-sm shadow-sm focus-visible:border-primary-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150"></label></div>`,
		},
		{
			Name: "Field range",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Field{Name: "size", Label: "Size", Type: FieldRange, Value: "5", Min: "0", Max: "10", Step: "1"},
			}},
			// FieldRange renders <input type="range"> with the Min/Max/Step
			// bounds and an initial Value (the thumb position). Range carries
			// no placeholder. Same label wrapper + field-input hook as the
			// other inputs. Closes #1839.
			Want: `<div><label class="field block"><span class="field-label block text-sm font-medium text-zinc-700 dark:text-zinc-300">Size</span><input type="range" name="size" value="5" min="0" max="10" step="1" class="field-input block w-full rounded-lg border border-zinc-500 dark:border-zinc-400 bg-white dark:bg-zinc-800 text-zinc-900 dark:text-zinc-100 placeholder:text-zinc-500 dark:placeholder:text-zinc-400 px-3 py-2 text-sm shadow-sm focus-visible:border-primary-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150"></label></div>`,
		},
		{
			Name: "Field radio group",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Field{Name: "plan", Label: "Plan", Type: FieldRadio, Value: "pro", Options: []SelectOption{
					{Value: "free", Label: "Free"},
					{Value: "pro", Label: "Pro"},
				}},
			}},
			// FieldRadio renders a <fieldset> grouping one
			// <label><input type="radio">{OptionLabel}</label> per Option,
			// all sharing the Field.Name so the browser enforces mutual
			// exclusion. The group Label is the <legend> (the WCAG-correct
			// group label for a radio set); the option whose Value equals
			// Field.Value is pre-checked. Closes #1839.
			Want: `<div><fieldset class="field border-0 p-0 m-0 inline-flex flex-wrap gap-3"><legend class="field-label block text-sm font-medium text-zinc-700 dark:text-zinc-300">Plan</legend><label class="inline-flex items-center gap-1.5 cursor-pointer text-sm text-zinc-700 dark:text-zinc-300"><input type="radio" name="plan" value="free" class="h-4 w-4 border-zinc-300 text-primary-600 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500"><span class="field-label text-sm font-medium text-zinc-700 dark:text-zinc-300">Free</span></label><label class="inline-flex items-center gap-1.5 cursor-pointer text-sm text-zinc-700 dark:text-zinc-300"><input type="radio" name="plan" value="pro" checked class="h-4 w-4 border-zinc-300 text-primary-600 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500"><span class="field-label text-sm font-medium text-zinc-700 dark:text-zinc-300">Pro</span></label></fieldset></div>`,
		},
		{
			Name: "Page minimal",
			Mode: ModePage,
			Node: Page{
				Title: "Books",
				Lang:  "en",
				Body: []Node{
					Heading{Level: 1, Text: "Books"},
					Fragment{ID: "books", Children: []Node{Text{Value: "(empty)"}}},
				},
			},
			Want: `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Books</title><meta name="viewport" content="width=device-width, initial-scale=1"></head><body><h1>Books</h1><div id="books">(empty)</div></body></html>`,
		},
		{
			Name: "Stylesheet basic",
			Mode: ModePage,
			Node: Page{
				Title: "Styled",
				Head: []Node{
					Stylesheet{Href: "/assets/app.css"},
				},
			},
			Want: `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Styled</title><link rel="stylesheet" href="/assets/app.css"><meta name="viewport" content="width=device-width, initial-scale=1"></head><body></body></html>`,
		},
		{
			Name: "Stylesheet with integrity",
			Mode: ModePage,
			Node: Page{
				Title: "SRI",
				Head: []Node{
					Stylesheet{
						Href:        "https://cdn.example.com/style.css",
						Integrity:   "sha384-abc",
						CrossOrigin: "anonymous",
					},
				},
			},
			Want: `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>SRI</title><link rel="stylesheet" href="https://cdn.example.com/style.css" integrity="sha384-abc" crossorigin="anonymous"><meta name="viewport" content="width=device-width, initial-scale=1"></head><body></body></html>`,
		},
		{
			Name: "Script external defer",
			Mode: ModePage,
			Node: Page{
				Title: "JS",
				Head: []Node{
					Script{Src: "/assets/app.js", Defer: true},
				},
			},
			Want: `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>JS</title><script src="/assets/app.js" defer></script><meta name="viewport" content="width=device-width, initial-scale=1"></head><body></body></html>`,
		},
		{
			Name: "Script inline body",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Script{Body: "console.log('hello');"},
			}},
			Want: `<div><script>console.log('hello');</script></div>`,
		},
		{
			// Closes #2646. Nonce emits nonce="..." after crossorigin,
			// enabling per-request CSP nonce-based tightening. The value
			// is HTML-escaped for the double-quoted attribute context.
			Name: "Script with Nonce emits nonce attribute",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Script{Body: "init();", Nonce: "abc123=="},
			}},
			Want: `<div><script nonce="abc123==">init();</script></div>`,
		},
		{
			// Closes #2646. Nonce on an external script (Src path).
			// The viewport fallback (#2685) injects <meta name="viewport">
			// after Page.Head scripts when PageMeta is nil.
			Name: "Script external with Nonce",
			Mode: ModePage,
			Node: Page{
				Title: "CSP",
				Head: []Node{
					Script{Src: "/app.js", Nonce: "r4nd0m=="},
				},
			},
			Want: `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>CSP</title><script src="/app.js" nonce="r4nd0m=="></script><meta name="viewport" content="width=device-width, initial-scale=1"></head><body></body></html>`,
		},
		{
			Name: "Meta charset",
			Mode: ModePage,
			Node: Page{
				Title: "Meta",
				Head: []Node{
					Meta{Charset: "utf-8"},
				},
			},
			Want: `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Meta</title><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"></head><body></body></html>`,
		},
		{
			Name: "Meta name viewport",
			Mode: ModePage,
			Node: Page{
				Title: "Mobile",
				Head: []Node{
					Meta{Name: "viewport", Content: "width=device-width, initial-scale=1"},
				},
			},
			Want: `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Mobile</title><meta name="viewport" content="width=device-width, initial-scale=1"></head><body></body></html>`,
		},
		{
			Name: "Meta property opengraph",
			Mode: ModePage,
			Node: Page{
				Title: "Social",
				Head: []Node{
					Meta{Property: "og:title", Content: "Hello"},
				},
			},
			Want: `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Social</title><meta property="og:title" content="Hello"><meta name="viewport" content="width=device-width, initial-scale=1"></head><body></body></html>`,
		},
		{
			Name: "RawHTML body passthrough",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				RawHTML{HTML: `<custom-element data-x="1"/>`},
			}},
			Want: `<div><custom-element data-x="1"/></div>`,
		},
		{
			Name: "Canvas basic",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Canvas{ID: "rev", Class: "h-64", Width: 600, Height: 200},
			}},
			Want: `<div><canvas id="rev" class="h-64" width="600" height="200"></canvas></div>`,
		},
		{
			Name: "Canvas without dimensions",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Canvas{ID: "noop"},
			}},
			Want: `<div><canvas id="noop"></canvas></div>`,
		},
		{
			Name: "SVG inline icon",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				SVG{Class: "w-4 h-4", Markup: `<path d="M3 12h18"/>`},
			}},
			Want: `<div><svg class="w-4 h-4"><path d="M3 12h18"/></svg></div>`,
		},
		{
			Name: "Select standalone",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Select{
					Name:  "status",
					Class: "form-select",
					Options: []SelectOption{
						{Value: "all", Label: "All"},
						{Value: "submitted", Label: "Submitted"},
						{Value: "paid", Label: "Paid"},
					},
					Selected: "submitted",
				},
			}},
			Want: `<div><select name="status" class="field-select block w-full rounded-lg border border-zinc-500 dark:border-zinc-400 bg-white dark:bg-zinc-800 text-zinc-900 dark:text-zinc-100 px-3 py-2 pr-9 text-sm shadow-sm appearance-none focus-visible:border-primary-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150 form-select"><option value="all">All</option><option value="submitted" selected>Submitted</option><option value="paid">Paid</option></select></div>`,
		},
		{
			// Select with AriaLabel — WCAG 4.1.2 regression fixture (closes #1166).
			// A standalone <select> without an enclosing <label> must have an
			// aria-label so AT can announce the control's purpose.
			Name: "Select with AriaLabel",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Select{
					Name:      "currency",
					AriaLabel: "Currency",
					Options: []SelectOption{
						{Value: "IDR", Label: "IDR"},
						{Value: "USD", Label: "USD"},
					},
					Selected: "IDR",
				},
			}},
			Want: `<div><select name="currency" class="field-select block w-full rounded-lg border border-zinc-500 dark:border-zinc-400 bg-white dark:bg-zinc-800 text-zinc-900 dark:text-zinc-100 px-3 py-2 pr-9 text-sm shadow-sm appearance-none focus-visible:border-primary-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150" aria-label="Currency"><option value="IDR" selected>IDR</option><option value="USD">USD</option></select></div>`,
		},
		{
			// Select with AriaLabelledBy — references an external visible label
			// by id (WCAG 4.1.2 id-pairing pattern; closes #1166).
			// AriaLabelledBy is used when AriaLabel is empty.
			Name: "Select with AriaLabelledBy",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Select{
					Name:           "per_page",
					AriaLabelledBy: "rows-label",
					Options: []SelectOption{
						{Value: "10", Label: "10"},
						{Value: "25", Label: "25"},
					},
					Selected: "25",
				},
			}},
			Want: `<div><select name="per_page" class="field-select block w-full rounded-lg border border-zinc-500 dark:border-zinc-400 bg-white dark:bg-zinc-800 text-zinc-900 dark:text-zinc-100 px-3 py-2 pr-9 text-sm shadow-sm appearance-none focus-visible:border-primary-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150" aria-labelledby="rows-label"><option value="10">10</option><option value="25" selected>25</option></select></div>`,
		},
		{
			Name: "Field date",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Field{Name: "starts_on", Label: "Starts on", Type: FieldDate, Value: "2026-05-04"},
			}},
			Want: `<div><label class="field block"><span class="field-label block text-sm font-medium text-zinc-700 dark:text-zinc-300">Starts on</span><input type="date" name="starts_on" value="2026-05-04" class="field-input block w-full rounded-lg border border-zinc-500 dark:border-zinc-400 bg-white dark:bg-zinc-800 text-zinc-900 dark:text-zinc-100 placeholder:text-zinc-500 dark:placeholder:text-zinc-400 px-3 py-2 text-sm shadow-sm focus-visible:border-primary-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150"></label></div>`,
		},
		{
			Name: "Field month",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Field{Name: "period", Label: "Period", Type: FieldMonth, Value: "2026-05"},
			}},
			Want: `<div><label class="field block"><span class="field-label block text-sm font-medium text-zinc-700 dark:text-zinc-300">Period</span><input type="month" name="period" value="2026-05" class="field-input block w-full rounded-lg border border-zinc-500 dark:border-zinc-400 bg-white dark:bg-zinc-800 text-zinc-900 dark:text-zinc-100 placeholder:text-zinc-500 dark:placeholder:text-zinc-400 px-3 py-2 text-sm shadow-sm focus-visible:border-primary-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150"></label></div>`,
		},
		{
			Name: "Field file",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Field{Name: "avatar", Label: "Avatar", Type: FieldFile, Required: true},
			}},
			Want: `<div><label class="field block"><span class="field-label block text-sm font-medium text-zinc-700 dark:text-zinc-300">Avatar<span aria-hidden="true" class="ml-0.5 text-red-500">*</span><span class="sr-only"> (required)</span></span><input type="file" name="avatar" required class="field-input block w-full rounded-lg border border-zinc-500 dark:border-zinc-400 bg-white dark:bg-zinc-800 text-zinc-900 dark:text-zinc-100 placeholder:text-zinc-500 dark:placeholder:text-zinc-400 px-3 py-2 text-sm shadow-sm focus-visible:border-primary-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150" aria-required="true"></label></div>`,
		},
		{
			// Closes #2698. Accept emits accept="..." on <input type="file">
			// so the native file picker shows only matching files.
			Name: "Field file with Accept image/*",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Field{Name: "photo", Label: "Photo", Type: FieldFile, Accept: "image/*"},
			}},
			Want: `<div><label class="field block"><span class="field-label block text-sm font-medium text-zinc-700 dark:text-zinc-300">Photo</span><input type="file" name="photo" accept="image/*" class="field-input block w-full rounded-lg border border-zinc-500 dark:border-zinc-400 bg-white dark:bg-zinc-800 text-zinc-900 dark:text-zinc-100 placeholder:text-zinc-500 dark:placeholder:text-zinc-400 px-3 py-2 text-sm shadow-sm focus-visible:border-primary-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150"></label></div>`,
		},
		{
			// Closes #2698. Multiple Accept values with extension filter.
			Name: "Field file with Accept extension list",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Field{Name: "doc", Label: "Document", Type: FieldFile, Accept: ".pdf,.docx"},
			}},
			Want: `<div><label class="field block"><span class="field-label block text-sm font-medium text-zinc-700 dark:text-zinc-300">Document</span><input type="file" name="doc" accept=".pdf,.docx" class="field-input block w-full rounded-lg border border-zinc-500 dark:border-zinc-400 bg-white dark:bg-zinc-800 text-zinc-900 dark:text-zinc-100 placeholder:text-zinc-500 dark:placeholder:text-zinc-400 px-3 py-2 text-sm shadow-sm focus-visible:border-primary-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150"></label></div>`,
		},
		{
			Name: "Field select",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Field{
					Name:  "tier",
					Label: "Tier",
					Type:  FieldSelect,
					Value: "gold",
					Options: []SelectOption{
						{Value: "silver", Label: "Silver"},
						{Value: "gold", Label: "Gold"},
					},
				},
			}},
			Want: `<div><label class="field block"><span class="field-label block text-sm font-medium text-zinc-700 dark:text-zinc-300">Tier</span><select name="tier" class="field-select block w-full rounded-lg border border-zinc-500 dark:border-zinc-400 bg-white dark:bg-zinc-800 text-zinc-900 dark:text-zinc-100 px-3 py-2 pr-9 text-sm shadow-sm appearance-none focus-visible:border-primary-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150"><option value="silver">Silver</option><option value="gold" selected>Gold</option></select></label></div>`,
		},
		{
			Name: "Button with Alpine attrs",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Button{
					Label: "Toggle",
					Kind:  ButtonAction,
					Attrs: map[string]string{
						"@click":  "open=!open",
						"x-data":  "{open:false}",
						"data-id": "42",
					},
				},
			}},
			Want: `<div><button type="button" class="btn btn-secondary inline-flex items-center justify-center px-4 py-2 text-sm font-medium rounded-lg bg-zinc-100 text-zinc-900 dark:bg-zinc-700 dark:text-zinc-100 shadow-sm hover:bg-zinc-200 dark:hover:bg-zinc-600 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 focus-visible:ring-offset-2 transition-colors duration-150 disabled:bg-zinc-200 disabled:text-zinc-400 disabled:shadow-none disabled:cursor-not-allowed disabled:hover:bg-zinc-200 dark:disabled:bg-zinc-700 dark:disabled:text-zinc-500 dark:disabled:hover:bg-zinc-700" @click="open=!open" data-id="42" x-data="{open:false}">Toggle</button></div>`,
		},
		{
			Name: "Section with attrs",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Section{
					Tag:   SectionDiv,
					Class: "panel",
					Attrs: map[string]string{
						"x-data":     "{open:false}",
						"aria-label": "Filters",
					},
					Children: []Node{Text{Value: "x"}},
				},
			}},
			Want: `<div><div class="panel" aria-label="Filters" x-data="{open:false}">x</div></div>`,
		},
		{
			Name: "Section semantic ul li",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Section{Tag: SectionUl, Class: "menu", Children: []Node{
					Section{Tag: SectionLi, Children: []Node{Text{Value: "a"}}},
					Section{Tag: SectionLi, Children: []Node{Text{Value: "b"}}},
				}},
			}},
			Want: `<div><ul class="menu"><li>a</li><li>b</li></ul></div>`,
		},
		{
			Name: "Section semantic table tr td",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Section{Tag: SectionTable, Class: "data", Children: []Node{
					Section{Tag: SectionThead, Children: []Node{
						Section{Tag: SectionTr, Children: []Node{
							Section{Tag: SectionTh, Children: []Node{Text{Value: "A"}}},
						}},
					}},
					Section{Tag: SectionTbody, Children: []Node{
						Section{Tag: SectionTr, Class: "ok", Children: []Node{
							Section{Tag: SectionTd, Children: []Node{Text{Value: "1"}}},
						}},
					}},
					Section{Tag: SectionTfoot, Children: []Node{
						Section{Tag: SectionTr, Children: []Node{
							Section{Tag: SectionTd, Children: []Node{Text{Value: "z"}}},
						}},
					}},
				}},
			}},
			Want: `<div><table class="data"><thead><tr><th>A</th></tr></thead><tbody><tr class="ok"><td>1</td></tr></tbody><tfoot><tr><td>z</td></tr></tfoot></table></div>`,
		},
		{
			Name: "Section span inline",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Section{Tag: SectionSpan, Class: "badge badge-ok", Children: []Node{Text{Value: "OK"}}},
			}},
			Want: `<div><span class="badge badge-ok">OK</span></div>`,
		},
		{
			Name: "Heading with class",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{Heading{Level: 2, Text: "Hi", Class: "text-xl font-bold"}}},
			Want: `<div><h2 class="text-xl font-bold">Hi</h2></div>`,
		},
		{
			Name: "Paragraph with class",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{Paragraph{Class: "muted", Children: []Node{Text{Value: "x"}}}}},
			Want: `<div><p class="muted">x</p></div>`,
		},
		{
			// Closes #485. <p> may legitimately wrap <a> per HTML5
			// phrasing-content rules; before this fixture, every
			// renderer rejected Link-as-Paragraph-child and authors
			// hit it writing perfectly normal copy with embedded
			// links (e.g. brand footer "© 2026 Acme. <Link>.").
			Name: "Paragraph wrapping a Link",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Paragraph{Children: []Node{
					Text{Value: "© 2026 Acme. "},
					// Issue #625: callers that want inline-anchor styling opt in
					// via LinkClass(); bare Link renders without a class attribute.
					Link{Href: "https://github.com/acme", Label: "GitHub", Class: LinkClass()},
					Text{Value: "."},
				}},
			}},
			Want: `<div><p>© 2026 Acme. <a href="https://github.com/acme" class="text-primary-700 hover:text-primary-800 dark:text-primary-400 dark:hover:text-primary-300 underline-offset-4 hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 rounded transition-colors duration-150">GitHub</a>.</p></div>`,
		},
		{
			Name: "List with class",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				List{Class: "menu", Items: []Node{Text{Value: "a"}}},
			}},
			Want: `<div><ul class="entity-list menu"><li>a</li></ul></div>`,
		},
		{
			Name: "Table with class",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Table{
					Class:   "data",
					Columns: []string{"A"},
					Rows:    [][]Node{{Text{Value: "1"}}},
				},
			}},
			Want: `<div><table class="entity-table w-full divide-y divide-zinc-200 text-sm data"><thead><tr><th scope="col">A</th></tr></thead><tbody><tr><td>1</td></tr></tbody></table></div>`,
		},
		{
			Name: "Form with class",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Form{
					Method: "GET",
					Action: "/search",
					Class:  "inline-flex gap-2",
					Fields: []Node{
						Field{Name: "q", Label: "Search", Type: FieldText, Placeholder: "Cari"},
					},
					Submit: &Button{Label: "Cari", Kind: ButtonSubmit},
				},
			}},
			Want: `<div><form method="GET" action="/search" class="form space-y-4 inline-flex gap-2"><label class="field block"><span class="field-label block text-sm font-medium text-zinc-700 dark:text-zinc-300">Search</span><input type="text" name="q" placeholder="Cari" class="field-input block w-full rounded-lg border border-zinc-500 dark:border-zinc-400 bg-white dark:bg-zinc-800 text-zinc-900 dark:text-zinc-100 placeholder:text-zinc-500 dark:placeholder:text-zinc-400 px-3 py-2 text-sm shadow-sm focus-visible:border-primary-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150"></label><button type="submit" class="btn btn-primary inline-flex items-center justify-center px-4 py-2 text-sm font-medium rounded-lg border border-primary-700 bg-transparent text-primary-700 dark:border-primary-400 dark:text-primary-400 hover:bg-primary-500/[.12] active:bg-primary-500/[.22] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 focus-visible:ring-offset-2 transition-colors duration-150 disabled:opacity-50 disabled:cursor-not-allowed disabled:hover:bg-transparent hover:text-primary-800 active:text-primary-800 disabled:hover:text-primary-700 dark:hover:text-primary-300 dark:active:text-primary-300 dark:disabled:hover:text-primary-400">Cari</button></form></div>`,
		},
		{
			Name: "Form with multiple buttons",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Form{
					Method: "POST",
					Action: "/books/1",
					Fields: []Node{
						Field{Name: "title", Label: "Title", Type: FieldText, Value: "Dune"},
					},
					Submit: &Button{Label: "Save", Kind: ButtonSubmit},
					Buttons: []Node{
						Button{Label: "Reset", Kind: ButtonAction},
						Link{Href: "/books", Label: "Cancel", Class: "btn btn-link"},
					},
				},
			}},
			// Issue #625: Link emits only the caller's Class — no auto-injected
			// Tier-2 default. "btn btn-link" renders verbatim.
			Want: `<div><form method="POST" action="/books/1" class="form space-y-4"><label class="field block"><span class="field-label block text-sm font-medium text-zinc-700 dark:text-zinc-300">Title</span><input type="text" name="title" value="Dune" class="field-input block w-full rounded-lg border border-zinc-500 dark:border-zinc-400 bg-white dark:bg-zinc-800 text-zinc-900 dark:text-zinc-100 placeholder:text-zinc-500 dark:placeholder:text-zinc-400 px-3 py-2 text-sm shadow-sm focus-visible:border-primary-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150"></label><button type="submit" class="btn btn-primary inline-flex items-center justify-center px-4 py-2 text-sm font-medium rounded-lg border border-primary-700 bg-transparent text-primary-700 dark:border-primary-400 dark:text-primary-400 hover:bg-primary-500/[.12] active:bg-primary-500/[.22] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 focus-visible:ring-offset-2 transition-colors duration-150 disabled:opacity-50 disabled:cursor-not-allowed disabled:hover:bg-transparent hover:text-primary-800 active:text-primary-800 disabled:hover:text-primary-700 dark:hover:text-primary-300 dark:active:text-primary-300 dark:disabled:hover:text-primary-400">Save</button><button type="button" class="btn btn-secondary inline-flex items-center justify-center px-4 py-2 text-sm font-medium rounded-lg bg-zinc-100 text-zinc-900 dark:bg-zinc-700 dark:text-zinc-100 shadow-sm hover:bg-zinc-200 dark:hover:bg-zinc-600 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 focus-visible:ring-offset-2 transition-colors duration-150 disabled:bg-zinc-200 disabled:text-zinc-400 disabled:shadow-none disabled:cursor-not-allowed disabled:hover:bg-zinc-200 dark:disabled:bg-zinc-700 dark:disabled:text-zinc-500 dark:disabled:hover:bg-zinc-700">Reset</button><a href="/books" class="btn btn-link">Cancel</a></form></div>`,
		},
		{
			Name: "Form with attrs",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Form{
					Method: "POST",
					Action: "/save",
					Attrs: map[string]string{
						"x-data":          "{open:false}",
						"@submit.prevent": "save()",
					},
					Submit: &Button{Label: "OK", Kind: ButtonSubmit},
				},
			}},
			Want: `<div><form method="POST" action="/save" class="form space-y-4" @submit.prevent="save()" x-data="{open:false}"><button type="submit" class="btn btn-primary inline-flex items-center justify-center px-4 py-2 text-sm font-medium rounded-lg border border-primary-700 bg-transparent text-primary-700 dark:border-primary-400 dark:text-primary-400 hover:bg-primary-500/[.12] active:bg-primary-500/[.22] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 focus-visible:ring-offset-2 transition-colors duration-150 disabled:opacity-50 disabled:cursor-not-allowed disabled:hover:bg-transparent hover:text-primary-800 active:text-primary-800 disabled:hover:text-primary-700 dark:hover:text-primary-300 dark:active:text-primary-300 dark:disabled:hover:text-primary-400">OK</button></form></div>`,
		},
		{
			Name: "Field with attrs",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Field{
					Name:  "project_id",
					Label: "Project",
					Type:  FieldText,
					Attrs: map[string]string{
						"x-model": "projectId",
						"@input":  "loadTerms()",
					},
				},
			}},
			Want: `<div><label class="field block"><span class="field-label block text-sm font-medium text-zinc-700 dark:text-zinc-300">Project</span><input type="text" name="project_id" class="field-input block w-full rounded-lg border border-zinc-500 dark:border-zinc-400 bg-white dark:bg-zinc-800 text-zinc-900 dark:text-zinc-100 placeholder:text-zinc-500 dark:placeholder:text-zinc-400 px-3 py-2 text-sm shadow-sm focus-visible:border-primary-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150" @input="loadTerms()" x-model="projectId"></label></div>`,
		},
		{
			Name: "Field LabelHidden sr-only",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Field{
					Name:        "q",
					Label:       "Search",
					Type:        FieldText,
					Placeholder: "Cari",
					LabelHidden: true,
				},
			}},
			Want: `<div><label class="field block"><span class="sr-only">Search</span><input type="text" name="q" placeholder="Cari" class="field-input block w-full rounded-lg border border-zinc-500 dark:border-zinc-400 bg-white dark:bg-zinc-800 text-zinc-900 dark:text-zinc-100 placeholder:text-zinc-500 dark:placeholder:text-zinc-400 px-3 py-2 text-sm shadow-sm focus-visible:border-primary-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150"></label></div>`,
		},
		{
			Name: "Field LabelClass override",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Field{
					Name:       "title",
					Label:      "Title",
					Type:       FieldText,
					LabelClass: "text-sm font-medium",
				},
			}},
			Want: `<div><label class="field block"><span class="text-sm font-medium">Title</span><input type="text" name="title" class="field-input block w-full rounded-lg border border-zinc-500 dark:border-zinc-400 bg-white dark:bg-zinc-800 text-zinc-900 dark:text-zinc-100 placeholder:text-zinc-500 dark:placeholder:text-zinc-400 px-3 py-2 text-sm shadow-sm focus-visible:border-primary-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150"></label></div>`,
		},
		{
			Name: "Field LabelClass overrides LabelHidden",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Field{
					Name:        "q",
					Label:       "Search",
					Type:        FieldText,
					LabelHidden: true,
					LabelClass:  "visually-hidden",
				},
			}},
			Want: `<div><label class="field block"><span class="visually-hidden">Search</span><input type="text" name="q" class="field-input block w-full rounded-lg border border-zinc-500 dark:border-zinc-400 bg-white dark:bg-zinc-800 text-zinc-900 dark:text-zinc-100 placeholder:text-zinc-500 dark:placeholder:text-zinc-400 px-3 py-2 text-sm shadow-sm focus-visible:border-primary-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150"></label></div>`,
		},
		{
			Name: "Page with mixed head primitives",
			Mode: ModePage,
			Node: Page{
				Title: "All",
				Head: []Node{
					Meta{Charset: "utf-8"},
					Meta{Name: "viewport", Content: "width=device-width, initial-scale=1"},
					Stylesheet{Href: "/assets/app.css"},
					Script{Src: "/assets/app.js", Defer: true},
				},
				Body: []Node{
					Heading{Level: 1, Text: "Hi"},
					Script{Body: "init();"},
				},
			},
			Want: `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>All</title><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="stylesheet" href="/assets/app.css"><script src="/assets/app.js" defer></script></head><body><h1>Hi</h1><script>init();</script></body></html>`,
		},
		{
			Name: "Accordion empty",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{Accordion{}}},
			Want: `<div><div></div></div>`,
		},
		{
			Name: "Accordion single item closed",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Accordion{Items: []AccordionItem{
					{Title: "Vendor A", Body: []Node{Text{Value: "line 1"}}},
				}},
			}},
			Want: `<div><div><details name="accordion-9aefb194"><summary>Vendor A</summary>line 1</details></div></div>`,
		},
		{
			Name: "Accordion item open by default",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Accordion{Items: []AccordionItem{
					{Title: "Open one", Body: []Node{Text{Value: "shown"}}, OpenByDefault: true},
				}},
			}},
			Want: `<div><div><details name="accordion-92ad165c" open><summary>Open one</summary>shown</details></div></div>`,
		},
		{
			Name: "Accordion nested children",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Accordion{
					Class: "divide-y",
					Items: []AccordionItem{
						{
							Title: "Group 1",
							Body: []Node{
								Heading{Level: 4, Text: "subhead"},
								List{Items: []Node{Text{Value: "x"}, Text{Value: "y"}}},
							},
						},
					},
				},
			}},
			Want: `<div><div class="divide-y"><details name="accordion-96dad904"><summary>Group 1</summary><h4>subhead</h4><ul class="entity-list"><li>x</li><li>y</li></ul></details></div></div>`,
		},
		{
			Name: "Accordion title escaped",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Accordion{Items: []AccordionItem{
					{Title: "a <b> & 'c'", Body: []Node{Text{Value: "ok"}}},
				}},
			}},
			Want: `<div><div><details name="accordion-ded6207d"><summary>a &lt;b&gt; &amp; &#39;c&#39;</summary>ok</details></div></div>`,
		},
		{
			Name: "Accordion with attrs",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Accordion{
					Class: "panel",
					Attrs: map[string]string{
						"x-data":     "{open:false}",
						"aria-label": "Vendor breakdown",
					},
					Items: []AccordionItem{
						{Title: "T", Body: []Node{Text{Value: "b"}}},
					},
				},
			}},
			Want: `<div><div class="panel" aria-label="Vendor breakdown" x-data="{open:false}"><details name="accordion-c5529a40"><summary>T</summary>b</details></div></div>`,
		},
		{
			Name: "Accordion multiple items mixed open",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Accordion{Items: []AccordionItem{
					{Title: "A", Body: []Node{Text{Value: "1"}}, OpenByDefault: true},
					{Title: "B", Body: []Node{Text{Value: "2"}}},
				}},
			}},
			Want: `<div><div><details name="accordion-7775bd0e" open><summary>A</summary>1</details><details name="accordion-7775bd0e"><summary>B</summary>2</details></div></div>`,
		},
		{
			// Field.Errors renders below the input as
			// <ul class="field-errors"><li>...</li>...</ul>. Empty
			// Errors emits nothing — back-compat with pre-#447 callers.
			Name: "Field with errors",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Field{
					Name:   "email",
					Label:  "Email",
					Type:   FieldEmail,
					Value:  "not-an-email",
					Errors: []string{"Invalid email format", "Already taken"},
				},
			}},
			Want: `<div><label class="field block"><span class="field-label block text-sm font-medium text-zinc-700 dark:text-zinc-300">Email</span><input type="email" name="email" autocomplete="email" value="not-an-email" class="field-input block w-full rounded-lg border border-zinc-500 dark:border-zinc-400 bg-white dark:bg-zinc-800 text-zinc-900 dark:text-zinc-100 placeholder:text-zinc-500 dark:placeholder:text-zinc-400 px-3 py-2 text-sm shadow-sm focus-visible:border-primary-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150" aria-invalid="true" aria-describedby="email-errors"><ul id="email-errors" class="field-errors mt-1 text-sm text-red-700 dark:text-red-400 list-disc list-inside space-y-0.5"><li>Invalid email format</li><li>Already taken</li></ul></label></div>`,
		},
		{
			// FieldTel emits <input type="tel"> with autocomplete="tel"
			// for mobile numeric keyboard + WCAG SC 1.3.5. Closes #1869.
			Name: "Field tel input",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Field{
					Name:  "phone",
					Label: "Phone",
					Type:  FieldTel,
				},
			}},
			Want: `<div><label class="field block"><span class="field-label block text-sm font-medium text-zinc-700 dark:text-zinc-300">Phone</span><input type="tel" name="phone" autocomplete="tel" class="field-input block w-full rounded-lg border border-zinc-500 dark:border-zinc-400 bg-white dark:bg-zinc-800 text-zinc-900 dark:text-zinc-100 placeholder:text-zinc-500 dark:placeholder:text-zinc-400 px-3 py-2 text-sm shadow-sm focus-visible:border-primary-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150"></label></div>`,
		},
		{
			// FieldUrl emits <input type="url"> with autocomplete="url"
			// for browser-native URL validation + WCAG SC 1.3.5. Closes #1869.
			Name: "Field url input",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Field{
					Name:  "website",
					Label: "Website",
					Type:  FieldUrl,
				},
			}},
			Want: `<div><label class="field block"><span class="field-label block text-sm font-medium text-zinc-700 dark:text-zinc-300">Website</span><input type="url" name="website" autocomplete="url" class="field-input block w-full rounded-lg border border-zinc-500 dark:border-zinc-400 bg-white dark:bg-zinc-800 text-zinc-900 dark:text-zinc-100 placeholder:text-zinc-500 dark:placeholder:text-zinc-400 px-3 py-2 text-sm shadow-sm focus-visible:border-primary-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150"></label></div>`,
		},
		{
			// Button.AriaLabel emits aria-label="..." on the button.
			// Use case: icon-only buttons.
			Name: "Button with aria-label",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Button{
					Label:     "X",
					Kind:      ButtonAction,
					AriaLabel: "Close dialog",
				},
			}},
			Want: `<div><button type="button" class="btn btn-secondary inline-flex items-center justify-center px-4 py-2 text-sm font-medium rounded-lg bg-zinc-100 text-zinc-900 dark:bg-zinc-700 dark:text-zinc-100 shadow-sm hover:bg-zinc-200 dark:hover:bg-zinc-600 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 focus-visible:ring-offset-2 transition-colors duration-150 disabled:bg-zinc-200 disabled:text-zinc-400 disabled:shadow-none disabled:cursor-not-allowed disabled:hover:bg-zinc-200 dark:disabled:bg-zinc-700 dark:disabled:text-zinc-500 dark:disabled:hover:bg-zinc-700" aria-label="Close dialog">X</button></div>`,
		},
		{
			// Link.AriaLabel emits aria-label="..." on the anchor.
			// Use case: icon-only links (external-link icon, etc.).
			// Issue #625: bare Link renders without a class attribute.
			Name: "Link with aria-label",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Link{
					Href:      "/help",
					Label:     "?",
					AriaLabel: "Open help in new tab",
				},
			}},
			Want: `<div><a href="/help" aria-label="Open help in new tab">?</a></div>`,
		},
		{
			// Section.Role emits role="..." for ARIA-landmark
			// decoration. Use case: SectionDiv used as a search
			// landmark.
			Name: "Section with role",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Section{
					Tag:      SectionDiv,
					Class:    "search-bar",
					Role:     RoleSearch,
					Children: []Node{Text{Value: "x"}},
				},
			}},
			Want: `<div><div class="search-bar" role="search">x</div></div>`,
		},
		{
			// Image.Srcset emits a single srcset attribute; the typed
			// field wins when both Srcset and Attrs["srcset"] are set
			// (no double-emission).
			Name: "Image with typed srcset",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Image{
					Src:    "/img/hero.jpg",
					Alt:    "Hero",
					Srcset: "/img/hero.jpg 1x, /img/hero@2x.jpg 2x",
				},
			}},
			// Note: safeSrcset always tokenises candidates (no fast-path — issue
			// #2949), which normalises inter-candidate whitespace. The space after
			// the comma separator is consumed by TrimSpace; semantics are preserved.
			Want: `<div><img src="/img/hero.jpg" alt="Hero" srcset="/img/hero.jpg 1x,/img/hero@2x.jpg 2x"></div>`,
		},
		{
			// Image.Srcset wins over Attrs["srcset"] — single
			// srcset attribute in output, no double-emission.
			Name: "Image typed Srcset wins over Attrs",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Image{
					Src:    "/img/hero.jpg",
					Alt:    "Hero",
					Srcset: "/img/typed.jpg 1x",
					Attrs:  map[string]string{"srcset": "/img/attrs.jpg 1x", "sizes": "100vw"},
				},
			}},
			Want: `<div><img src="/img/hero.jpg" alt="Hero" srcset="/img/typed.jpg 1x" sizes="100vw"></div>`,
		},
		{
			// Icon renders inline Lucide SVG with default size 20.
			// aria-hidden="true" hides the decorative glyph from AT — the
			// surrounding button/link carries the accessible name (#1916).
			Name: "Icon home default size",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Icon{Name: IconHome},
			}},
			Want: `<div><svg class="inline-block" width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M3 9l9-7 9 7v11a2 2 0 0 1-2 2h-4a2 2 0 0 1-2-2v-5a2 2 0 0 0-2-2h0a2 2 0 0 0-2 2v5a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z"/></svg></div>`,
		},
		{
			// Icon with custom size + class appended.
			Name: "Icon search with size and class",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Icon{Name: IconSearch, Size: 16, Class: "text-emerald-600"},
			}},
			Want: `<div><svg class="inline-block text-emerald-600" width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="11" cy="11" r="8"/><path d="m21 21-4.3-4.3"/></svg></div>`,
		},
		{
			// PageMeta exercises each field: Viewport (default), Description,
			// Canonical, OGImage, OGType, NoIndex, JSONLD. og:title always
			// emits when Meta != nil; here Meta.Title is set so it wins over
			// Page.Title for og:title (page <title> still uses Page.Title).
			// twitter:* tags mirror OG fields; twitter:card is
			// "summary_large_image" because OGImage is set.
			Name: "Page with full PageMeta",
			Mode: ModePage,
			Node: Page{
				Title: "Books — Acme",
				Meta: &PageMeta{
					Title:       "Books library",
					Description: "Browse our curated book library.",
					Canonical:   "https://example.com/books",
					OGImage:     "https://example.com/og/books.png",
					OGType:      "website",
					NoIndex:     false,
					JSONLD: map[string]any{
						"@context": "https://schema.org",
						"@type":    "WebPage",
						"name":     "Books library",
					},
				},
			},
			Want: `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Books — Acme</title><meta name="viewport" content="width=device-width, initial-scale=1"><meta name="description" content="Browse our curated book library."><meta property="og:description" content="Browse our curated book library."><link rel="canonical" href="https://example.com/books"><meta property="og:title" content="Books library"><meta property="og:image" content="https://example.com/og/books.png"><meta property="og:type" content="website"><meta name="twitter:card" content="summary_large_image"><meta name="twitter:title" content="Books library"><meta name="twitter:description" content="Browse our curated book library."><meta name="twitter:image" content="https://example.com/og/books.png"><script type="application/ld+json">{"@context":"https://schema.org","@type":"WebPage","name":"Books library"}</script></head><body></body></html>`,
		},
		{
			// PageMeta with NoIndex + minimum fields (just Title fallback
			// to Page.Title for og:title). robots meta emits.
			// viewport always emits (default); twitter:card is "summary"
			// (no OGImage); twitter:title mirrors og:title.
			Name: "Page with PageMeta NoIndex",
			Mode: ModePage,
			Node: Page{
				Title: "Internal admin",
				Meta:  &PageMeta{NoIndex: true},
			},
			Want: `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Internal admin</title><meta name="viewport" content="width=device-width, initial-scale=1"><meta property="og:title" content="Internal admin"><meta name="twitter:card" content="summary"><meta name="twitter:title" content="Internal admin"><meta name="robots" content="noindex"></head><body></body></html>`,
		},
		{
			// PageMeta.NoFollow alone emits a robots tag with content="nofollow".
			// Completes the NoFollow residual of issue #2656 (og:description half
			// shipped in #2711; NoFollow companion added later).
			Name: "Page with PageMeta NoFollow",
			Mode: ModePage,
			Node: Page{
				Title: "Internal",
				Meta:  &PageMeta{NoFollow: true},
			},
			Want: `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Internal</title><meta name="viewport" content="width=device-width, initial-scale=1"><meta property="og:title" content="Internal"><meta name="twitter:card" content="summary"><meta name="twitter:title" content="Internal"><meta name="robots" content="nofollow"></head><body></body></html>`,
		},
		{
			// PageMeta.NoIndex + NoFollow together emit a single consolidated
			// robots tag with content="noindex,nofollow" — one tag, not two.
			Name: "Page with PageMeta NoIndex+NoFollow",
			Mode: ModePage,
			Node: Page{
				Title: "Internal",
				Meta:  &PageMeta{NoIndex: true, NoFollow: true},
			},
			Want: `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Internal</title><meta name="viewport" content="width=device-width, initial-scale=1"><meta property="og:title" content="Internal"><meta name="twitter:card" content="summary"><meta name="twitter:title" content="Internal"><meta name="robots" content="noindex,nofollow"></head><body></body></html>`,
		},
		{
			// PageMeta.OGURL emits <meta property="og:url" content="..."> and
			// routes through the #2289 safeHref guard. This fixture pins the
			// og:url emission path so a second renderer backend cannot silently
			// drop or un-sanitise OGURL while still passing the conformance suite.
			// Closes #2769.
			Name: "Page with PageMeta OGURL",
			Mode: ModePage,
			Node: Page{
				Title: "Books — Example",
				Meta: &PageMeta{
					Title:       "Books library",
					Description: "Browse our curated book library.",
					OGURL:       "https://example.com/books",
					OGImage:     "https://example.com/og/books.png",
					OGType:      "website",
				},
			},
			Want: `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Books — Example</title><meta name="viewport" content="width=device-width, initial-scale=1"><meta name="description" content="Browse our curated book library."><meta property="og:description" content="Browse our curated book library."><meta property="og:title" content="Books library"><meta property="og:url" content="https://example.com/books"><meta property="og:image" content="https://example.com/og/books.png"><meta property="og:type" content="website"><meta name="twitter:card" content="summary_large_image"><meta name="twitter:title" content="Books library"><meta name="twitter:description" content="Browse our curated book library."><meta name="twitter:image" content="https://example.com/og/books.png"></head><body></body></html>`,
		},

		// ------------------------------------------------------------------
		// Conformance coverage gap fixtures — closes #2699
		//
		// These fixtures pin the rendered output of IR features that had
		// unit tests (branches_test.go / renderer.go) but no byte-stable
		// cross-renderer fixture:  Heading.Children, Heading.Attrs,
		// Field.HelperText, Page.Dir, FieldDateTimeLocal, and FieldFile
		// with an Accept attr. A second renderer backend could mishandle
		// any of these and still pass the existing coverage gate (which
		// keys on reflect.TypeOf, not sub-field paths). These fixtures
		// close that defense-in-depth gap.
		// ------------------------------------------------------------------
		{
			// Heading.Children: when set, the renderer emits each child inside
			// the <hN> element and IGNORES the Text field. This fixture pins
			// the mixed-content case: plain text node + inline-strong wrapper.
			Name: "Heading with Children",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Heading{Level: 2, Children: []Node{
					Text{Value: "Hello "},
					Inline{Style: InlineStrong, Value: "world"},
				}},
			}},
			Want: `<div><h2>Hello <strong>world</strong></h2></div>`,
		},
		{
			// Heading.Attrs: the escape hatch for arbitrary attributes the IR
			// doesn't model (data-*, aria-*, id, etc.). Attrs are emitted after
			// the class attribute in alphabetical key order for byte-stability.
			Name: "Heading with Attrs",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Heading{Level: 1, Text: "Title", Attrs: map[string]string{
					"id":           "my-title",
					"data-section": "main",
				}},
			}},
			Want: `<div><h1 data-section="main" id="my-title">Title</h1></div>`,
		},
		{
			// Page.Dir: when non-empty the renderer emits dir="..." on the
			// <html> element. "rtl" pins right-to-left layout; empty dir is
			// byte-stable (omitted). LTR is the HTML default so callers only
			// set Dir when they need explicit direction control.
			Name: "Page with Dir rtl",
			Mode: ModePage,
			Node: Page{
				Title: "Test",
				Dir:   "rtl",
				Body:  []Node{Text{Value: "x"}},
			},
			Want: `<!doctype html><html lang="en" dir="rtl"><head><meta charset="utf-8"><title>Test</title><meta name="viewport" content="width=device-width, initial-scale=1"></head><body>x</body></html>`,
		},
		{
			// FieldDateTimeLocal: renders <input type="datetime-local"> for
			// date+time input without timezone. Closes #1926 gap in cross-
			// renderer coverage.
			Name: "Field datetime-local",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Field{Name: "scheduled_at", Label: "Scheduled At", Type: FieldDateTimeLocal, Value: "2026-06-19T10:00"},
			}},
			Want: `<div><label class="field block"><span class="field-label block text-sm font-medium text-zinc-700 dark:text-zinc-300">Scheduled At</span><input type="datetime-local" name="scheduled_at" value="2026-06-19T10:00" class="field-input block w-full rounded-lg border border-zinc-500 dark:border-zinc-400 bg-white dark:bg-zinc-800 text-zinc-900 dark:text-zinc-100 placeholder:text-zinc-500 dark:placeholder:text-zinc-400 px-3 py-2 text-sm shadow-sm focus-visible:border-primary-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150"></label></div>`,
		},
		{
			// Field.HelperText: an optional hint paragraph rendered below the
			// field input (and above Errors). Emitted with the field-helper-text
			// semantic class so scaffold CSS can target it (closes #2674).
			Name: "Field with HelperText",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Field{Name: "tags", Label: "Tags", Type: FieldText, HelperText: "Separate tags with commas."},
			}},
			Want: `<div><label class="field block"><span class="field-label block text-sm font-medium text-zinc-700 dark:text-zinc-300">Tags</span><input type="text" name="tags" class="field-input block w-full rounded-lg border border-zinc-500 dark:border-zinc-400 bg-white dark:bg-zinc-800 text-zinc-900 dark:text-zinc-100 placeholder:text-zinc-500 dark:placeholder:text-zinc-400 px-3 py-2 text-sm shadow-sm focus-visible:border-primary-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150"><p class="field-helper-text mt-1 text-xs text-zinc-500 dark:text-zinc-400">Separate tags with commas.</p></label></div>`,
		},
		{
			// FieldFile with Accept attr: the Attrs escape hatch carries the
			// HTML accept attribute for file-type filtering (e.g. "image/*").
			// Attrs on FieldFile are emitted after the standard attributes in
			// alphabetical key order.
			Name: "FieldFile with accept attr",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Field{Name: "photo", Label: "Photo", Type: FieldFile, Attrs: map[string]string{
					"accept": "image/*",
				}},
			}},
			Want: `<div><label class="field block"><span class="field-label block text-sm font-medium text-zinc-700 dark:text-zinc-300">Photo</span><input type="file" name="photo" class="field-input block w-full rounded-lg border border-zinc-500 dark:border-zinc-400 bg-white dark:bg-zinc-800 text-zinc-900 dark:text-zinc-100 placeholder:text-zinc-500 dark:placeholder:text-zinc-400 px-3 py-2 text-sm shadow-sm focus-visible:border-primary-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150" accept="image/*"></label></div>`,
		},

		// ------------------------------------------------------------------
		// ctastrip — Closes #823, #828
		// Byte-stable render fixtures for the ctastrip CTA-band primitive.
		// IR nodes are built directly from view.* types to avoid a circular
		// import — ctastrip.Strip() produces this exact shape.
		// ------------------------------------------------------------------
		{
			// ctastrip basic: no body, no modifiers.
			// Outer band is a <section class="ctastrip">; inner wrapper is
			// a <div class="ctastrip-inner">. Section{Tag:SectionSection}
			// is the load-bearing case for this fixture group — it pins
			// that the htmltmpl renderer handles SectionSection correctly
			// and that the NormalizeHTML pass doesn't strip the semantic
			// tag name.
			Name: "CTAStrip basic",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Section{
					Tag:   SectionSection,
					Class: "ctastrip",
					Children: []Node{
						Section{
							Tag:   SectionDiv,
							Class: "ctastrip-inner",
							Children: []Node{
								Heading{Level: 2, Text: "Ready to get started?", Class: "ctastrip-heading"},
								Link{Href: "/contact", Label: "Contact us", Class: "ctastrip-cta ctastrip-cta--primary"},
							},
						},
					},
				},
			}},
			Want: `<div><section class="ctastrip"><div class="ctastrip-inner"><h2 class="ctastrip-heading">Ready to get started?</h2><a href="/contact" class="ctastrip-cta ctastrip-cta--primary">Contact us</a></div></section></div>`,
		},
		{
			// ctastrip with body and mobile-stack modifier.
			// Body is rendered as <p class="ctastrip-body"> between the
			// heading and the CTA link. ctastrip--mobile-stack is the
			// second class on the outer <section>. Text with an apostrophe
			// ("We'd") verifies that the fragment renderer HTML-escapes
			// inline text correctly (&#39;).
			Name: "CTAStrip with body and mobile-stack modifier",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Section{
					Tag:   SectionSection,
					Class: "ctastrip ctastrip--mobile-stack",
					Children: []Node{
						Section{
							Tag:   SectionDiv,
							Class: "ctastrip-inner",
							Children: []Node{
								Heading{Level: 2, Text: "Join us today", Class: "ctastrip-heading"},
								Paragraph{
									Class:    "ctastrip-body",
									Children: []Node{Text{Value: "We'd love to hear from you."}},
								},
								Link{Href: "/start", Label: "Get started", Class: "ctastrip-cta ctastrip-cta--primary"},
							},
						},
					},
				},
			}},
			Want: `<div><section class="ctastrip ctastrip--mobile-stack"><div class="ctastrip-inner"><h2 class="ctastrip-heading">Join us today</h2><p class="ctastrip-body">We&#39;d love to hear from you.</p><a href="/start" class="ctastrip-cta ctastrip-cta--primary">Get started</a></div></section></div>`,
		},

		// ------------------------------------------------------------------
		// iconcard — Closes #823, #828
		// Byte-stable render fixtures for the iconcard icon-card primitive.
		// IR nodes are built directly from view.* types to avoid a circular
		// import — iconcard.IconCard() produces this exact shape.
		//
		// The SVG glyph uses the built-in fallback markup (a 24×24 diamond
		// outline) so the fixture is independent of the process-wide
		// GlyphRegistry state. SVG.Attrs are emitted in alphabetical key
		// order by writeExtraAttrs — the Want strings reflect that order:
		// aria-hidden, fill, stroke, stroke-width, style, viewBox.
		// ------------------------------------------------------------------
		{
			// iconcard minimal: fallback glyph, title only, no tagline, no CTA.
			// The outer wrapper is a <div class="iconcard iconcard-animated">;
			// the icon slot is <div class="iconcard-icon"> containing the SVG;
			// the body slot is <div class="iconcard-body"> containing the h3.
			Name: "IconCard minimal with fallback glyph",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Section{
					Tag:   SectionDiv,
					Class: "iconcard iconcard-animated",
					Children: []Node{
						Section{
							Tag:   SectionDiv,
							Class: "iconcard-icon",
							Children: []Node{
								SVG{
									Class:  "iconcard-glyph",
									Markup: `<path d="M12 2 L22 12 L12 22 L2 12 Z" stroke="currentColor" stroke-width="2" fill="none" stroke-linejoin="round" vector-effect="non-scaling-stroke"/>`,
									Attrs: map[string]string{
										"viewBox":      "0 0 24 24",
										"fill":         "none",
										"stroke":       "currentColor",
										"stroke-width": "2",
										"style":        "vector-effect: non-scaling-stroke;",
										"aria-hidden":  "true",
									},
								},
							},
						},
						Section{
							Tag:   SectionDiv,
							Class: "iconcard-body",
							Children: []Node{
								Heading{Level: 3, Text: "Security", Class: "iconcard-title"},
							},
						},
					},
				},
			}},
			Want: `<div><div class="iconcard iconcard-animated"><div class="iconcard-icon"><svg class="iconcard-glyph" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="2" style="vector-effect: non-scaling-stroke;" viewBox="0 0 24 24"><path d="M12 2 L22 12 L12 22 L2 12 Z" stroke="currentColor" stroke-width="2" fill="none" stroke-linejoin="round" vector-effect="non-scaling-stroke"/></svg></div><div class="iconcard-body"><h3 class="iconcard-title">Security</h3></div></div></div>`,
		},
		{
			// iconcard full: fallback glyph, title + tagline + CTA link.
			// Exercises the optional tagline <p class="iconcard-tagline">
			// and the CTA <a class="iconcard-cta"> in one shot.
			Name: "IconCard full with tagline and CTA",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Section{
					Tag:   SectionDiv,
					Class: "iconcard iconcard-animated",
					Children: []Node{
						Section{
							Tag:   SectionDiv,
							Class: "iconcard-icon",
							Children: []Node{
								SVG{
									Class:  "iconcard-glyph",
									Markup: `<path d="M12 2 L22 12 L12 22 L2 12 Z" stroke="currentColor" stroke-width="2" fill="none" stroke-linejoin="round" vector-effect="non-scaling-stroke"/>`,
									Attrs: map[string]string{
										"viewBox":      "0 0 24 24",
										"fill":         "none",
										"stroke":       "currentColor",
										"stroke-width": "2",
										"style":        "vector-effect: non-scaling-stroke;",
										"aria-hidden":  "true",
									},
								},
							},
						},
						Section{
							Tag:   SectionDiv,
							Class: "iconcard-body",
							Children: []Node{
								Heading{Level: 3, Text: "Security", Class: "iconcard-title"},
								Paragraph{
									Class:    "iconcard-tagline",
									Children: []Node{Text{Value: "Built in from day one."}},
								},
								Link{Href: "/security", Label: "Learn more", Class: "iconcard-cta"},
							},
						},
					},
				},
			}},
			Want: `<div><div class="iconcard iconcard-animated"><div class="iconcard-icon"><svg class="iconcard-glyph" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="2" style="vector-effect: non-scaling-stroke;" viewBox="0 0 24 24"><path d="M12 2 L22 12 L12 22 L2 12 Z" stroke="currentColor" stroke-width="2" fill="none" stroke-linejoin="round" vector-effect="non-scaling-stroke"/></svg></div><div class="iconcard-body"><h3 class="iconcard-title">Security</h3><p class="iconcard-tagline">Built in from day one.</p><a href="/security" class="iconcard-cta">Learn more</a></div></div></div>`,
		},

		// ------------------------------------------------------------------
		// editorialtoc — Closes #879
		// Byte-stable render fixtures for the editorialtoc TOC primitive.
		// IR nodes are built directly from editorialtoc.EditorialTOC() output
		// shape: outer <nav class="editorialtoc">, inner <ol class="editorialtoc-list">,
		// each item is <li class="editorialtoc-item" data-item="N">.
		// The href-sanitisation case exercises the #824 inheritance: Link.Href
		// inside editorialtoc items passes through the same safeHref gate.
		// ------------------------------------------------------------------
		{
			// editorialtoc basic: two items, no thumbnails. Verifies the <ol>
			// (not <ul>) list tag (post-#922), the data-item attribute per <li>,
			// the default aria-label "Table of contents", and the link rendering.
			// After #1115: first child of <nav> is the self-emitted scoped <style>.
			Name: "EditorialTOC basic two items",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Section{
					Tag:   SectionNav,
					Class: "editorialtoc",
					Attrs: map[string]string{"aria-label": "Table of contents"},
					Children: []Node{
						RawHTML{HTML: editorialtocScopedCSSStr()},
						Section{
							Tag:   SectionOl,
							Class: "editorialtoc-list",
							Children: []Node{
								Section{
									Tag:   SectionLi,
									Class: "editorialtoc-item",
									Attrs: map[string]string{"data-item": "1"},
									Children: []Node{
										Section{Tag: SectionSpan, Class: "editorialtoc-number", Children: []Node{Text{Value: "1"}}},
										Link{Href: "/posts/one", Label: "First post", Class: "editorialtoc-label"},
									},
								},
								Section{
									Tag:   SectionLi,
									Class: "editorialtoc-item",
									Attrs: map[string]string{"data-item": "2"},
									Children: []Node{
										Section{Tag: SectionSpan, Class: "editorialtoc-number", Children: []Node{Text{Value: "2"}}},
										Link{Href: "/posts/two", Label: "Second post", Class: "editorialtoc-label"},
									},
								},
							},
						},
					},
				},
			}},
			Want: `<div><nav class="editorialtoc" aria-label="Table of contents">` + editorialtocScopedCSSStr() + `<ol class="editorialtoc-list"><li class="editorialtoc-item" data-item="1"><span class="editorialtoc-number">1</span><a href="/posts/one" class="editorialtoc-label">First post</a></li><li class="editorialtoc-item" data-item="2"><span class="editorialtoc-number">2</span><a href="/posts/two" class="editorialtoc-label">Second post</a></li></ol></nav></div>`,
		},
		{
			// editorialtoc with thumbnail: one item with a hover-reveal thumb.
			// Verifies the <div class="editorialtoc-thumb" aria-hidden="true">
			// wrapper and the lazy-decoded <img> node inside it.
			// After #1115: first child of <nav> is the self-emitted scoped <style>.
			Name: "EditorialTOC item with thumbnail",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Section{
					Tag:   SectionNav,
					Class: "editorialtoc",
					Attrs: map[string]string{"aria-label": "Table of contents"},
					Children: []Node{
						RawHTML{HTML: editorialtocScopedCSSStr()},
						Section{
							Tag:   SectionOl,
							Class: "editorialtoc-list",
							Children: []Node{
								Section{
									Tag:   SectionLi,
									Class: "editorialtoc-item",
									Attrs: map[string]string{"data-item": "1"},
									Children: []Node{
										Section{Tag: SectionSpan, Class: "editorialtoc-number", Children: []Node{Text{Value: "1"}}},
										Link{Href: "/posts/one", Label: "First post", Class: "editorialtoc-label"},
										Section{
											Tag:   SectionDiv,
											Class: "editorialtoc-thumb",
											Attrs: map[string]string{"aria-hidden": "true"},
											Children: []Node{
												Image{Src: "/img/one.webp", Alt: "Post 1", Loading: "lazy", Attrs: map[string]string{"decoding": "async"}},
											},
										},
									},
								},
							},
						},
					},
				},
			}},
			Want: `<div><nav class="editorialtoc" aria-label="Table of contents">` + editorialtocScopedCSSStr() + `<ol class="editorialtoc-list"><li class="editorialtoc-item" data-item="1"><span class="editorialtoc-number">1</span><a href="/posts/one" class="editorialtoc-label">First post</a><div class="editorialtoc-thumb" aria-hidden="true"><img src="/img/one.webp" alt="Post 1" loading="lazy" decoding="async"></div></li></ol></nav></div>`,
		},
		{
			// editorialtoc no-anim: NoAnim:true adds "editorialtoc-no-anim"
			// (scoped token, post-#922/#881). Custom AriaLabel replaces the
			// default "Table of contents".
			// After #1115: first child of <nav> is the self-emitted scoped <style>.
			Name: "EditorialTOC no-anim with custom aria-label",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Section{
					Tag:   SectionNav,
					Class: "editorialtoc editorialtoc-no-anim",
					Attrs: map[string]string{"aria-label": "Article index"},
					Children: []Node{
						RawHTML{HTML: editorialtocScopedCSSStr()},
						Section{
							Tag:   SectionOl,
							Class: "editorialtoc-list",
							Children: []Node{
								Section{
									Tag:   SectionLi,
									Class: "editorialtoc-item",
									Attrs: map[string]string{"data-item": "1"},
									Children: []Node{
										Section{Tag: SectionSpan, Class: "editorialtoc-number", Children: []Node{Text{Value: "1"}}},
										Link{Href: "/a", Label: "A", Class: "editorialtoc-label"},
									},
								},
							},
						},
					},
				},
			}},
			Want: `<div><nav class="editorialtoc editorialtoc-no-anim" aria-label="Article index">` + editorialtocScopedCSSStr() + `<ol class="editorialtoc-list"><li class="editorialtoc-item" data-item="1"><span class="editorialtoc-number">1</span><a href="/a" class="editorialtoc-label">A</a></li></ol></nav></div>`,
		},

		// ------------------------------------------------------------------
		// numberedrowlist — Closes #879
		// Byte-stable render fixtures for the numberedrowlist row-list primitive.
		// IR nodes built from numberedrowlist.List() output shape.
		// The javascript: href case exercises the #824 inheritance: Link.Href
		// inside row links passes through the safeHref gate identically.
		// ------------------------------------------------------------------
		{
			// numberedrowlist basic: two rows, no tagline, no href.
			// After #1115: scoped <style> is self-emitted.
			// After #1150: the <style> is emitted as the first child of an
			// outer <div> wrapper — NOT as a direct child of the <ol>.
			// HTML5's <ol> content model permits only <li>/<script>/<template>;
			// a <style> there is invalid markup (WCAG 4.1.2). The outer <div>
			// carries no extra class; the "numberedrowlist" class is on the <ol>.
			// The <ol> exposes count + position to AT (WCAG 1.3.1, #1029).
			Name: "NumberedRowList basic two rows",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Section{
					Tag: SectionDiv,
					Children: []Node{
						RawHTML{HTML: numberedrowlistScopedCSSStr()},
						Section{
							Tag:   SectionOl,
							Class: "numberedrowlist",
							Children: []Node{
								Section{Tag: SectionLi, Children: []Node{
									Section{
										Tag:   SectionDiv,
										Class: "numberedrowlist-row",
										Children: []Node{
											Section{Tag: SectionDiv, Class: "numberedrowlist-numeral", Children: []Node{Text{Value: "1"}}},
											Section{
												Tag:   SectionDiv,
												Class: "numberedrowlist-content",
												Children: []Node{
													Paragraph{Class: "numberedrowlist-name", Children: []Node{Text{Value: "Design"}}},
												},
											},
											Section{Tag: SectionDiv, Class: "numberedrowlist-arrow", Children: []Node{Text{Value: "→"}}},
										},
									},
								}},
								Section{Tag: SectionLi, Children: []Node{
									Section{
										Tag:   SectionDiv,
										Class: "numberedrowlist-row",
										Children: []Node{
											Section{Tag: SectionDiv, Class: "numberedrowlist-numeral", Children: []Node{Text{Value: "2"}}},
											Section{
												Tag:   SectionDiv,
												Class: "numberedrowlist-content",
												Children: []Node{
													Paragraph{Class: "numberedrowlist-name", Children: []Node{Text{Value: "Engineering"}}},
												},
											},
											Section{Tag: SectionDiv, Class: "numberedrowlist-arrow", Children: []Node{Text{Value: "→"}}},
										},
									},
								}},
							},
						},
					},
				},
			}},
			Want: `<div><div>` + numberedrowlistScopedCSSStr() + `<ol class="numberedrowlist"><li><div class="numberedrowlist-row"><div class="numberedrowlist-numeral">1</div><div class="numberedrowlist-content"><p class="numberedrowlist-name">Design</p></div><div class="numberedrowlist-arrow">→</div></div></li><li><div class="numberedrowlist-row"><div class="numberedrowlist-numeral">2</div><div class="numberedrowlist-content"><p class="numberedrowlist-name">Engineering</p></div><div class="numberedrowlist-arrow">→</div></div></li></ol></div></div>`,
		},
		{
			// numberedrowlist with tagline + href: the row link is the sole
			// child of an <li> inside the <ol> wrapper (#1029).
			// After #1150: <style> is first child of outer <div>, not of <ol>.
			Name: "NumberedRowList with tagline and href",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Section{
					Tag: SectionDiv,
					Children: []Node{
						RawHTML{HTML: numberedrowlistScopedCSSStr()},
						Section{
							Tag:   SectionOl,
							Class: "numberedrowlist",
							Children: []Node{
								Section{Tag: SectionLi, Children: []Node{
									Link{
										Href:  "/strategy",
										Class: "numberedrowlist-row numberedrowlist-row--linked",
										Children: []Node{
											Section{Tag: SectionDiv, Class: "numberedrowlist-numeral", Children: []Node{Text{Value: "1"}}},
											Section{
												Tag:   SectionDiv,
												Class: "numberedrowlist-content",
												Children: []Node{
													Paragraph{Class: "numberedrowlist-name", Children: []Node{Text{Value: "Strategy"}}},
													Paragraph{Class: "numberedrowlist-tagline", Children: []Node{Text{Value: "Where it all starts"}}},
												},
											},
											Section{Tag: SectionDiv, Class: "numberedrowlist-arrow", Children: []Node{Text{Value: "→"}}},
										},
									},
								}},
							},
						},
					},
				},
			}},
			Want: `<div><div>` + numberedrowlistScopedCSSStr() + `<ol class="numberedrowlist"><li><a href="/strategy" class="numberedrowlist-row numberedrowlist-row--linked"><div class="numberedrowlist-numeral">1</div><div class="numberedrowlist-content"><p class="numberedrowlist-name">Strategy</p><p class="numberedrowlist-tagline">Where it all starts</p></div><div class="numberedrowlist-arrow">→</div></a></li></ol></div></div>`,
		},
		{
			// numberedrowlist no-anim: NoAnim:true adds "numberedrowlist-no-anim"
			// to the <ol> class. Custom Numeral overrides auto-numbering.
			// After #1150: <style> is first child of outer <div>, not of <ol>.
			Name: "NumberedRowList no-anim with custom numerals",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Section{
					Tag: SectionDiv,
					Children: []Node{
						RawHTML{HTML: numberedrowlistScopedCSSStr()},
						Section{
							Tag:   SectionOl,
							Class: "numberedrowlist numberedrowlist-no-anim",
							Children: []Node{
								Section{Tag: SectionLi, Children: []Node{
									Section{
										Tag:   SectionDiv,
										Class: "numberedrowlist-row",
										Children: []Node{
											Section{Tag: SectionDiv, Class: "numberedrowlist-numeral", Children: []Node{Text{Value: "01"}}},
											Section{
												Tag:   SectionDiv,
												Class: "numberedrowlist-content",
												Children: []Node{
													Paragraph{Class: "numberedrowlist-name", Children: []Node{Text{Value: "Discover"}}},
												},
											},
											Section{Tag: SectionDiv, Class: "numberedrowlist-arrow", Children: []Node{Text{Value: "→"}}},
										},
									},
								}},
								Section{Tag: SectionLi, Children: []Node{
									Section{
										Tag:   SectionDiv,
										Class: "numberedrowlist-row",
										Children: []Node{
											Section{Tag: SectionDiv, Class: "numberedrowlist-numeral", Children: []Node{Text{Value: "02"}}},
											Section{
												Tag:   SectionDiv,
												Class: "numberedrowlist-content",
												Children: []Node{
													Paragraph{Class: "numberedrowlist-name", Children: []Node{Text{Value: "Build"}}},
												},
											},
											Section{Tag: SectionDiv, Class: "numberedrowlist-arrow", Children: []Node{Text{Value: "→"}}},
										},
									},
								}},
							},
						},
					},
				},
			}},
			Want: `<div><div>` + numberedrowlistScopedCSSStr() + `<ol class="numberedrowlist numberedrowlist-no-anim"><li><div class="numberedrowlist-row"><div class="numberedrowlist-numeral">01</div><div class="numberedrowlist-content"><p class="numberedrowlist-name">Discover</p></div><div class="numberedrowlist-arrow">→</div></div></li><li><div class="numberedrowlist-row"><div class="numberedrowlist-numeral">02</div><div class="numberedrowlist-content"><p class="numberedrowlist-name">Build</p></div><div class="numberedrowlist-arrow">→</div></div></li></ol></div></div>`,
		},

		// ------------------------------------------------------------------
		// WCAG 1.3.1 / 4.1.2 a11y contract — Closes #1016 #1022 #1028 #1025
		// #1036 #1033. Locks: <th scope="col">, <caption>, table aria-label,
		// aria-sort, flat-pager aria-label + custom label, form aria-label /
		// aria-labelledby. Byte-stable so every backend stays in lockstep.
		// ------------------------------------------------------------------
		{
			// Table with Caption + SortDirs: <caption> is the first
			// child of <table>; each <th> carries scope="col"; the
			// sorted column carries aria-sort; SortNone columns carry
			// no aria-sort (terse partial annotation).
			Name: "Table caption + scope + aria-sort",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Table{
					Caption:  "Recent orders",
					Columns:  []string{"Order", "Customer", "Total"},
					SortDirs: []SortDirection{SortAscending, SortNone, SortOther},
					Rows:     [][]Node{{Text{Value: "#1"}, Text{Value: "Ada"}, Text{Value: "$9"}}},
				},
			}},
			Want: `<div><table class="entity-table w-full divide-y divide-zinc-200 text-sm"><caption>Recent orders</caption><thead><tr><th scope="col" aria-sort="ascending">Order</th><th scope="col">Customer</th><th scope="col" aria-sort="none">Total</th></tr></thead><tbody><tr><td>#1</td><td>Ada</td><td>$9</td></tr></tbody></table></div>`,
		},
		{
			// Table with AriaLabel (no visible caption): aria-label on
			// <table> after class; no <caption> child.
			Name: "Table aria-label no caption",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Table{
					AriaLabel: "Invoices",
					Columns:   []string{"No"},
					Rows:      [][]Node{{Text{Value: "1"}}},
				},
			}},
			Want: `<div><table class="entity-table w-full divide-y divide-zinc-200 text-sm" aria-label="Invoices"><thead><tr><th scope="col">No</th></tr></thead><tbody><tr><td>1</td></tr></tbody></table></div>`,
		},
		{
			// Form with AriaLabel → aria-label on <form> (named
			// landmark, WCAG 1.3.1). AriaLabel wins over AriaLabelledBy.
			Name: "Form with aria-label",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Form{
					Method:         "POST",
					Action:         "/signup",
					AriaLabel:      "Sign up",
					AriaLabelledBy: "ignored-when-arialabel-set",
				},
			}},
			Want: `<div><form method="POST" action="/signup" class="form space-y-4" aria-label="Sign up"></form></div>`,
		},
		{
			// Form with only AriaLabelledBy → aria-labelledby on <form>.
			Name: "Form with aria-labelledby",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Form{
					Method:         "POST",
					Action:         "/x",
					AriaLabelledBy: "form-heading",
				},
			}},
			Want: `<div><form method="POST" action="/x" class="form space-y-4" aria-labelledby="form-heading"></form></div>`,
		},

		// ------------------------------------------------------------------
		// Cross-renderer conformance gap fixtures — closes #2769, #2801, #2832
		//
		// These fixtures pin three IR features that were covered by htmltmpl
		// unit tests but had no entry in Fixtures():
		//   - PageMeta.OGURL (#2769) — og:url + safeHref guard (moved above,
		//     next to the other PageMeta fixtures for readability).
		//   - Table.HeaderNodes (#2832) — rich-content <th> override.
		//   - Select.Multiple + SelectedValues (#2801).
		//   - FieldPassword autocomplete="current-password" default (#2801).
		//   - FieldPassword autocomplete Attrs override (new-password) (#2801).
		//   - FieldSelect SelectSize (#2801).
		// A second renderer backend could pass Fixtures() while silently
		// dropping any of these; these fixtures close that latent gap.
		// ------------------------------------------------------------------

		{
			// Table.HeaderNodes: when set, each entry is rendered as the <th>
			// inner content (rich nodes, not escaped text). This fixture pins
			// the mixed-content header case — one inline-strong + one plain text
			// node — so that a future Templ renderer cannot pass the suite while
			// silently falling back to Columns. Closes #2832.
			Name: "Table with HeaderNodes",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Table{
					HeaderNodes: []Node{
						Inline{Style: InlineStrong, Value: "Name"},
						Text{Value: "Status"},
					},
					Rows: [][]Node{
						{Text{Value: "Alice"}, Text{Value: "Active"}},
					},
				},
			}},
			Want: `<div><table class="entity-table w-full divide-y divide-zinc-200 text-sm"><thead><tr><th scope="col"><strong>Name</strong></th><th scope="col">Status</th></tr></thead><tbody><tr><td>Alice</td><td>Active</td></tr></tbody></table></div>`,
		},
		{
			// Select.Multiple + SelectedValues: when Multiple is true the
			// <select multiple> attribute is emitted and each option whose
			// value appears in SelectedValues carries selected. A second
			// renderer that emits multiple but ignores SelectedValues, or
			// vice-versa, would fail this fixture. Closes #2801.
			Name: "Select multi-select with SelectedValues",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Select{
					Name:     "genres",
					Multiple: true,
					Options: []SelectOption{
						{Value: "fiction", Label: "Fiction"},
						{Value: "history", Label: "History"},
						{Value: "science", Label: "Science"},
					},
					SelectedValues: []string{"fiction", "science"},
					AriaLabel:      "Genres",
				},
			}},
			Want: `<div><select name="genres" multiple class="field-select block w-full rounded-lg border border-zinc-500 dark:border-zinc-400 bg-white dark:bg-zinc-800 text-zinc-900 dark:text-zinc-100 px-3 py-2 pr-9 text-sm shadow-sm appearance-none focus-visible:border-primary-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150" aria-label="Genres"><option value="fiction" selected>Fiction</option><option value="history">History</option><option value="science" selected>Science</option></select></div>`,
		},
		{
			// FieldPassword defaults to autocomplete="current-password" (#2660)
			// so password managers can distinguish a login form from a
			// registration form. A second renderer that hard-codes autocomplete=off
			// or omits the attribute would fail this fixture. Closes #2801.
			Name: "Field password autocomplete current-password",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Field{Name: "password", Label: "Password", Type: FieldPassword},
			}},
			Want: `<div><label class="field block"><span class="field-label block text-sm font-medium text-zinc-700 dark:text-zinc-300">Password</span><input type="password" name="password" autocomplete="current-password" class="field-input block w-full rounded-lg border border-zinc-500 dark:border-zinc-400 bg-white dark:bg-zinc-800 text-zinc-900 dark:text-zinc-100 placeholder:text-zinc-500 dark:placeholder:text-zinc-400 px-3 py-2 text-sm shadow-sm focus-visible:border-primary-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150"></label></div>`,
		},
		{
			// FieldPassword with Attrs["autocomplete"] override: the caller-
			// supplied value (here "new-password" for a registration form) wins;
			// the default "current-password" must not be emitted. Closes #2801.
			Name: "Field password autocomplete override new-password",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Field{
					Name:  "password",
					Label: "Password",
					Type:  FieldPassword,
					Attrs: map[string]string{"autocomplete": "new-password"},
				},
			}},
			Want: `<div><label class="field block"><span class="field-label block text-sm font-medium text-zinc-700 dark:text-zinc-300">Password</span><input type="password" name="password" class="field-input block w-full rounded-lg border border-zinc-500 dark:border-zinc-400 bg-white dark:bg-zinc-800 text-zinc-900 dark:text-zinc-100 placeholder:text-zinc-500 dark:placeholder:text-zinc-400 px-3 py-2 text-sm shadow-sm focus-visible:border-primary-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150" autocomplete="new-password"></label></div>`,
		},
		{
			// FieldSelect with SelectSize: size="N" on the <select> element
			// enables a listbox (N visible rows) instead of a dropdown. A second
			// renderer that drops the size attribute would fail this fixture.
			// Closes #2801.
			Name: "Field select with SelectSize",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Field{
					Name:       "tier",
					Label:      "Tier",
					Type:       FieldSelect,
					Value:      "gold",
					SelectSize: 4,
					Options: []SelectOption{
						{Value: "bronze", Label: "Bronze"},
						{Value: "silver", Label: "Silver"},
						{Value: "gold", Label: "Gold"},
						{Value: "platinum", Label: "Platinum"},
					},
				},
			}},
			Want: `<div><label class="field block"><span class="field-label block text-sm font-medium text-zinc-700 dark:text-zinc-300">Tier</span><select name="tier" size="4" class="field-select block w-full rounded-lg border border-zinc-500 dark:border-zinc-400 bg-white dark:bg-zinc-800 text-zinc-900 dark:text-zinc-100 px-3 py-2 pr-9 text-sm shadow-sm appearance-none focus-visible:border-primary-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150"><option value="bronze">Bronze</option><option value="silver">Silver</option><option value="gold" selected>Gold</option><option value="platinum">Platinum</option></select></label></div>`,
		},
	}
}

// bentogridFixtures returns the two bentogrid conformance fixtures.
// They are separated from coreFixtures() because the Want strings embed the
// full scoped CSS block, which references [MobileCollapseMaxWidth] via
// [bentogridScopedCSS] to avoid a hard-typed 767.98 literal in emission code
// (enforced by TestNoHandTyped767_98InEmissionCode). Closes #886.
func bentogridFixtures() []Fixture {
	// bgCSS is the full scoped <style> block emitted by bentogrid.BentoGrid()
	// as its first child. Using the helper keeps the 767.98 breakpoint in one
	// place — the MobileCollapseMaxWidth constant — consistent with all other
	// emission code in view/*.
	bgCSS := bentogridScopedCSS()

	// bentogridWant builds the normalised expected HTML for a bentogrid
	// fixture by sandwiching the CSS block and tile nodes between the outer
	// <div class="bentogrid"> wrapper. gridStyle must match bentogrid.scopedCSS
	// output exactly (no trailing space, exact quote style).
	bentogridWrap := func(tiles string) string {
		return `<div><div class="bentogrid" style="display: grid; grid-template-columns: repeat(3, 1fr); gap: 1rem;">` +
			bgCSS + tiles + `</div></div>`
	}

	return []Fixture{
		{
			// bentogrid minimal: one content tile (no image), default 3-column
			// grid. Verifies the inline grid style on the outer wrapper, the
			// tile span style, the tile-body wrapper, and the full scoped CSS.
			Name: "BentoGrid minimal one content tile",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Section{
					Tag:   SectionDiv,
					Class: "bentogrid",
					Attrs: map[string]string{
						"style": "display: grid; grid-template-columns: repeat(3, 1fr); gap: 1rem;",
					},
					Children: []Node{
						RawHTML{HTML: bgCSS},
						Section{
							Tag:   SectionDiv,
							Class: "bentogrid-tile",
							Attrs: map[string]string{
								"style": "grid-column: span 1; grid-row: span 1; position: relative; overflow: hidden;",
							},
							Children: []Node{
								Section{
									Tag:   SectionDiv,
									Class: "bentogrid-tile-body",
									Children: []Node{
										Heading{Level: 2, Text: "Featured"},
									},
								},
							},
						},
					},
				},
			}},
			Want: bentogridWrap(`<div class="bentogrid-tile" style="grid-column: span 1; grid-row: span 1; position: relative; overflow: hidden;"><div class="bentogrid-tile-body"><h2>Featured</h2></div></div>`),
		},
		{
			// bentogrid image tile (no overlay): a tile with an <img> inside
			// bentogrid-tile-img-wrap (no imagefade overlay). Verifies the plain
			// image path and the CSS object-fit cover markup.
			Name: "BentoGrid image tile no overlay",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Section{
					Tag:   SectionDiv,
					Class: "bentogrid",
					Attrs: map[string]string{
						"style": "display: grid; grid-template-columns: repeat(3, 1fr); gap: 1rem;",
					},
					Children: []Node{
						RawHTML{HTML: bgCSS},
						Section{
							Tag:   SectionDiv,
							Class: "bentogrid-tile",
							Attrs: map[string]string{
								"style": "grid-column: span 1; grid-row: span 1; position: relative; overflow: hidden;",
							},
							Children: []Node{
								Section{
									Tag:   SectionDiv,
									Class: "bentogrid-tile-img-wrap",
									Children: []Node{
										RawHTML{HTML: `<img class="bentogrid-tile-img" src="/img/hero.webp" alt="Hero" loading="lazy" decoding="async">`},
									},
								},
							},
						},
					},
				},
			}},
			Want: bentogridWrap(`<div class="bentogrid-tile" style="grid-column: span 1; grid-row: span 1; position: relative; overflow: hidden;"><div class="bentogrid-tile-img-wrap"><img class="bentogrid-tile-img" src="/img/hero.webp" alt="Hero" loading="lazy" decoding="async"></div></div>`),
		},
	}
}

// balancedcardgridFixtures returns the three balancedcardgrid conformance
// fixtures. They are separated from coreFixtures() because the Want strings
// embed the full scoped CSS block, which references [MobileCollapseMaxWidth]
// via [balancedcardgridScopedCSS] to avoid a hard-typed 767.98 literal
// (enforced by TestNoHandTyped767_98InEmissionCode). Closes #886, #889, #1147.
func balancedcardgridFixtures() []Fixture {
	// bcgCSS is the full scoped <style> block emitted by balancedcardgrid.Grid()
	// as its first child. Using the helper keeps the 767.98 breakpoint in one
	// place — the MobileCollapseMaxWidth constant — consistent with all other
	// emission code in view/*.
	bcgCSS := balancedcardgridScopedCSS()

	// bcgWrap builds the normalised expected HTML for a balancedcardgrid fixture
	// by wrapping the CSS block and content inside the outer <div class="balancedcardgrid">
	// wrapper and the Fragment <div> wrapper.
	bcgWrap := func(outerClass, inner string) string {
		return "<div><div class=\"" + outerClass + "\">" + bcgCSS + inner + "</div></div>"
	}

	return []Fixture{
		{
			// balancedcardgrid 3 cards: one row of 3 (n%3==0). Verifies the
			// scoped <style> block (first child), outer class, row class
			// "balancedcardgrid-row balancedcardgrid-row--1", card data-row,
			// and mobile-collapse @media rule (closes #1147).
			Name: "BalancedCardGrid 3 cards one row",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Section{
					Tag:   SectionDiv,
					Class: "balancedcardgrid",
					Children: []Node{
						RawHTML{HTML: bcgCSS},
						Section{
							Tag:   SectionDiv,
							Class: "balancedcardgrid-row balancedcardgrid-row--1",
							Children: []Node{
								Section{Tag: SectionDiv, Class: "balancedcardgrid-card", Attrs: map[string]string{"data-row": "1"}, Children: []Node{Text{Value: "Card A"}}},
								Section{Tag: SectionDiv, Class: "balancedcardgrid-card", Attrs: map[string]string{"data-row": "1"}, Children: []Node{Text{Value: "Card B"}}},
								Section{Tag: SectionDiv, Class: "balancedcardgrid-card", Attrs: map[string]string{"data-row": "1"}, Children: []Node{Text{Value: "Card C"}}},
							},
						},
					},
				},
			}},
			Want: bcgWrap("balancedcardgrid", "<div class=\"balancedcardgrid-row balancedcardgrid-row--1\"><div class=\"balancedcardgrid-card\" data-row=\"1\">Card A</div><div class=\"balancedcardgrid-card\" data-row=\"1\">Card B</div><div class=\"balancedcardgrid-card\" data-row=\"1\">Card C</div></div>"),
		},
		{
			// balancedcardgrid 4 cards (2+2): n%3==1 orphan-avoidance splits
			// the four cards into two rows of 2, never leaving a lone last card.
			// Verifies the two-row structure and correct data-row values.
			Name: "BalancedCardGrid 4 cards orphan-avoidance two rows",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Section{
					Tag:   SectionDiv,
					Class: "balancedcardgrid",
					Children: []Node{
						RawHTML{HTML: bcgCSS},
						Section{
							Tag:   SectionDiv,
							Class: "balancedcardgrid-row balancedcardgrid-row--1",
							Children: []Node{
								Section{Tag: SectionDiv, Class: "balancedcardgrid-card", Attrs: map[string]string{"data-row": "1"}, Children: []Node{Text{Value: "A"}}},
								Section{Tag: SectionDiv, Class: "balancedcardgrid-card", Attrs: map[string]string{"data-row": "1"}, Children: []Node{Text{Value: "B"}}},
							},
						},
						Section{
							Tag:   SectionDiv,
							Class: "balancedcardgrid-row balancedcardgrid-row--2",
							Children: []Node{
								Section{Tag: SectionDiv, Class: "balancedcardgrid-card", Attrs: map[string]string{"data-row": "2"}, Children: []Node{Text{Value: "C"}}},
								Section{Tag: SectionDiv, Class: "balancedcardgrid-card", Attrs: map[string]string{"data-row": "2"}, Children: []Node{Text{Value: "D"}}},
							},
						},
					},
				},
			}},
			Want: bcgWrap("balancedcardgrid", "<div class=\"balancedcardgrid-row balancedcardgrid-row--1\"><div class=\"balancedcardgrid-card\" data-row=\"1\">A</div><div class=\"balancedcardgrid-card\" data-row=\"1\">B</div></div><div class=\"balancedcardgrid-row balancedcardgrid-row--2\"><div class=\"balancedcardgrid-card\" data-row=\"2\">C</div><div class=\"balancedcardgrid-card\" data-row=\"2\">D</div></div>"),
		},
		{
			// balancedcardgrid no-anim: Class:"no-anim" propagates to the outer
			// container class. The self-emitted CSS contains the .no-anim
			// suppression rule so the hover-lift is disabled without JavaScript
			// (issue #889 fix). Verifies the "balancedcardgrid no-anim" class
			// on the outer div and the CSS block presence.
			Name: "BalancedCardGrid no-anim class suppresses hover-lift",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Section{
					Tag:   SectionDiv,
					Class: "balancedcardgrid no-anim",
					Children: []Node{
						RawHTML{HTML: bcgCSS},
						Section{
							Tag:   SectionDiv,
							Class: "balancedcardgrid-row balancedcardgrid-row--1",
							Children: []Node{
								Section{Tag: SectionDiv, Class: "balancedcardgrid-card", Attrs: map[string]string{"data-row": "1"}, Children: []Node{Text{Value: "X"}}},
								Section{Tag: SectionDiv, Class: "balancedcardgrid-card", Attrs: map[string]string{"data-row": "1"}, Children: []Node{Text{Value: "Y"}}},
								Section{Tag: SectionDiv, Class: "balancedcardgrid-card", Attrs: map[string]string{"data-row": "1"}, Children: []Node{Text{Value: "Z"}}},
							},
						},
					},
				},
			}},
			Want: bcgWrap("balancedcardgrid no-anim", "<div class=\"balancedcardgrid-row balancedcardgrid-row--1\"><div class=\"balancedcardgrid-card\" data-row=\"1\">X</div><div class=\"balancedcardgrid-card\" data-row=\"1\">Y</div><div class=\"balancedcardgrid-card\" data-row=\"1\">Z</div></div>"),
		},
	}
}

// stickyscrollScopedCSSStr returns the inline <style> block that stickyscroll
// emits as the first child of its <nav> element. The breakpoint value is
// sourced from [MobileCollapseMaxWidth] so this helper stays in sync with the
// stickyscroll package without importing it (which would be a circular dep).
// Used by the stickyscroll conformance fixtures below. Closes #932.
func stickyscrollScopedCSSStr() string {
	return "<style>\n" +
		"/* mobile collapse: unstick and reflow to horizontal chip strip at ≤" + MobileCollapseMaxWidth + " */\n" +
		"@media (max-width: " + MobileCollapseMaxWidth + ") {\n" +
		"  .stickyscroll {\n" +
		"    position: static !important;\n" +
		"  }\n" +
		"  .stickyscroll__list {\n" +
		"    display: flex;\n" +
		"    flex-wrap: wrap;\n" +
		"    gap: 8px;\n" +
		"  }\n" +
		"  .stickyscroll__item {\n" +
		"    display: inline-flex;\n" +
		"  }\n" +
		"}\n" +
		"/* prefers-reduced-motion: zero scroll-behavior so instant jump is guaranteed */\n" +
		"@media (prefers-reduced-motion: reduce) {\n" +
		"  .stickyscroll {\n" +
		"    scroll-behavior: auto !important;\n" +
		"  }\n" +
		"}\n" +
		"/* .no-anim / .stickyscroll--no-anim: programmatic suppression without media query */\n" +
		".no-anim .stickyscroll,\n" +
		".no-anim.stickyscroll,\n" +
		".stickyscroll--no-anim .stickyscroll,\n" +
		".stickyscroll--no-anim.stickyscroll {\n" +
		"  scroll-behavior: auto !important;\n" +
		"}\n" +
		"</style>"
}

// testimonialspotlightScopedCSSStr returns the inline <style> block that
// testimonialspotlight emits as the first child of its wrapper element. Used by
// the testimonialspotlight conformance fixtures below. Closes #953.
const testimonialspotlightScopedCSSStr = "<style>\n" +
	"/* prefers-reduced-motion: suppress entrance animation and transition */\n" +
	"@media (prefers-reduced-motion: reduce) {\n" +
	"  .testimonialspotlight-wrap--anim {\n" +
	"    animation: none !important;\n" +
	"    transition: none !important;\n" +
	"  }\n" +
	"}\n" +
	"/* .no-anim: headless programmatic suppression (no media query required) */\n" +
	".no-anim.testimonialspotlight-wrap,\n" +
	".no-anim .testimonialspotlight-wrap {\n" +
	"  animation: none !important;\n" +
	"  transition: none !important;\n" +
	"}\n" +
	"</style>"

// rotatorScopedCSSStr returns the inline <style> block that rotator emits as
// the first element inside its [data-rotator] container. Used by the rotator
// conformance fixtures below. Closes #953.
const rotatorScopedCSSStr = "<style>\n" +
	"/* prefers-reduced-motion: suppress CSS opacity cross-fade and ring animation.\n" +
	"   opacity:1 !important ensures all slides are revealed as a static list —\n" +
	"   the JS layer mirrors this by calling showAll() on init and on MQL change\n" +
	"   (WCAG 2.3.3 / issue #948). */\n" +
	"@media (prefers-reduced-motion: reduce) {\n" +
	"  .rotator-slide {\n" +
	"    animation: none !important;\n" +
	"    transition: none !important;\n" +
	"    opacity: 1 !important;\n" +
	"  }\n" +
	"  .rotator-ring-fill {\n" +
	"    animation: none !important;\n" +
	"    transition: none !important;\n" +
	"  }\n" +
	"}\n" +
	"/* .no-anim: headless programmatic suppression (no media query required) */\n" +
	".no-anim .rotator-slide,\n" +
	".no-anim.rotator-slide {\n" +
	"  animation: none !important;\n" +
	"  transition: none !important;\n" +
	"  opacity: 1 !important;\n" +
	"}\n" +
	".no-anim .rotator-ring-fill,\n" +
	".no-anim.rotator-ring-fill {\n" +
	"  animation: none !important;\n" +
	"  transition: none !important;\n" +
	"}\n" +
	"</style>"

// stickyscrollFixtures returns the stickyscroll conformance fixtures.
// IR nodes mirror what stickyscroll.StickyScroll() emits to avoid a circular
// import — the package returns view.Section{SectionNav} with a RawHTML CSS
// first child and a <ul> Section with <li>/<a> children. Closes #932.
//
// The scoped CSS embeds [MobileCollapseMaxWidth] via [stickyscrollScopedCSSStr]
// so the 767.98px literal is never hard-typed here
// (enforced by TestNoHandTyped767_98InEmissionCode).
func stickyscrollFixtures() []Fixture {
	css := stickyscrollScopedCSSStr()

	// anchorHTML builds the <a> RawHTML that stickyscroll.buildAnchor emits.
	anchorHTML := func(targetID, label string) string {
		return `<a href="#` + targetID + `" class="stickyscroll__link"` +
			` data-stickyscroll-link` +
			` data-stickyscroll-target="` + targetID + `"` +
			` aria-current="false">` + label + `</a>`
	}

	// navAttrs returns the standard Attrs map for a <nav> element.
	navAttrs := func(ariaLabel string, scrollMargin int) map[string]string {
		return map[string]string{
			"aria-label":                      ariaLabel,
			"data-stickyscroll":               "",
			"data-stickyscroll-scroll-margin": fmt.Sprintf("%d", scrollMargin),
		}
	}

	// li returns one stickyscroll__item <li> with an embedded anchor.
	li := func(targetID, label string) Node {
		return Section{
			Tag:      SectionLi,
			Class:    "stickyscroll__item",
			Children: []Node{RawHTML{HTML: anchorHTML(targetID, label)}},
		}
	}

	return []Fixture{
		{
			// stickyscroll basic: two nav items, default AriaLabel "Page sections",
			// zero scroll-margin, no ID. Pins the full <nav> → <style> → <ul> →
			// <li>/<a> shape. Closes #932.
			Name: "StickyScroll basic two items",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Section{
					Tag:   SectionNav,
					Class: "stickyscroll",
					Attrs: navAttrs("Page sections", 0),
					Children: []Node{
						RawHTML{HTML: css},
						Section{
							Tag:   SectionUl,
							Class: "stickyscroll__list",
							Attrs: map[string]string{"role": "list"},
							Children: []Node{
								li("section-overview", "Overview"),
								li("section-details", "Details"),
							},
						},
					},
				},
			}},
			Want: `<div><nav class="stickyscroll" aria-label="Page sections" data-stickyscroll="" data-stickyscroll-scroll-margin="0">` +
				css +
				`<ul class="stickyscroll__list" role="list">` +
				`<li class="stickyscroll__item">` + anchorHTML("section-overview", "Overview") + `</li>` +
				`<li class="stickyscroll__item">` + anchorHTML("section-details", "Details") + `</li>` +
				`</ul></nav></div>`,
		},
		{
			// stickyscroll no-anim: NoAnim:true adds the stickyscroll--no-anim
			// modifier class; custom AriaLabel replaces the default. Closes #932.
			Name: "StickyScroll no-anim with custom aria-label",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Section{
					Tag:   SectionNav,
					Class: "stickyscroll stickyscroll--no-anim",
					Attrs: navAttrs("Article sections", 0),
					Children: []Node{
						RawHTML{HTML: css},
						Section{
							Tag:   SectionUl,
							Class: "stickyscroll__list",
							Attrs: map[string]string{"role": "list"},
							Children: []Node{
								li("section-overview", "Overview"),
							},
						},
					},
				},
			}},
			Want: `<div><nav class="stickyscroll stickyscroll--no-anim" aria-label="Article sections" data-stickyscroll="" data-stickyscroll-scroll-margin="0">` +
				css +
				`<ul class="stickyscroll__list" role="list">` +
				`<li class="stickyscroll__item">` + anchorHTML("section-overview", "Overview") + `</li>` +
				`</ul></nav></div>`,
		},
		{
			// stickyscroll with scroll-margin + ID: ScrollMarginPx=80 emits
			// data-stickyscroll-scroll-margin="80"; ID emits as the id attr on
			// the <nav> (before Attrs in htmltmpl rendering order). Closes #932.
			Name: "StickyScroll with scroll-margin and ID",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Section{
					Tag:   SectionNav,
					Class: "stickyscroll",
					ID:    "page-nav",
					Attrs: navAttrs("Page sections", 80),
					Children: []Node{
						RawHTML{HTML: css},
						Section{
							Tag:   SectionUl,
							Class: "stickyscroll__list",
							Attrs: map[string]string{"role": "list"},
							Children: []Node{
								li("s-intro", "Intro"),
							},
						},
					},
				},
			}},
			Want: `<div><nav class="stickyscroll" id="page-nav" aria-label="Page sections" data-stickyscroll="" data-stickyscroll-scroll-margin="80">` +
				css +
				`<ul class="stickyscroll__list" role="list">` +
				`<li class="stickyscroll__item">` + anchorHTML("s-intro", "Intro") + `</li>` +
				`</ul></nav></div>`,
		},
	}
}

// magazinesplitrowScopedCSSStr returns the inline <style> block that
// magazinesplitrow.MagazineSplitRow() now self-emits as its first child.
// After issue #1027, the package emits a prefers-reduced-motion guard and a
// .no-anim / .magazinesplitrow--no-anim programmatic suppression rule.
// After issue #1075, the package also emits the mobile-collapse @media rule
// so consumers no longer need to supply it. This helper keeps the CSS string
// in sync with the package without importing it (circular dep).
// The mobile-collapse breakpoint is sourced from [MobileCollapseMaxWidth] to
// avoid hand-typed literals (issue #827 gate).
func magazinesplitrowScopedCSSStr() string {
	return "<style>\n" +
		"/* Mobile collapse at ≤" + MobileCollapseMaxWidth + ": stack columns vertically, media on top.\n" +
		"   Mirrors bentogrid / iconcard / stickyscroll self-emitter contract (issue #1075). */\n" +
		"@media (max-width: " + MobileCollapseMaxWidth + ") {\n" +
		"  .magazinesplitrow {\n" +
		"    flex-direction: column;\n" +
		"  }\n" +
		"  .magazinesplitrow__media {\n" +
		"    width: 100%;\n" +
		"    max-width: 320px;\n" +
		"    margin: 0 auto;\n" +
		"  }\n" +
		"  .magazinesplitrow__prose {\n" +
		"    width: 100%;\n" +
		"  }\n" +
		"}\n" +
		"/* prefers-reduced-motion: suppress any consumer-layered entry animation.\n" +
		"   Both animation and transition are zeroed per view-patterns.md §6 contract.\n" +
		"   !important overrides possible consumer stylesheet specificity (issue #1027). */\n" +
		"@media (prefers-reduced-motion: reduce) {\n" +
		"  .magazinesplitrow {\n" +
		"    animation: none !important;\n" +
		"    transition: none !important;\n" +
		"  }\n" +
		"}\n" +
		"/* .no-anim / .magazinesplitrow--no-anim: programmatic suppression without media query */\n" +
		".no-anim .magazinesplitrow,\n" +
		".no-anim.magazinesplitrow,\n" +
		".magazinesplitrow--no-anim .magazinesplitrow,\n" +
		".magazinesplitrow--no-anim.magazinesplitrow {\n" +
		"  animation: none !important;\n" +
		"  transition: none !important;\n" +
		"}\n" +
		"</style>"
}

// editorialtocScopedCSSStr returns the inline <style> block that
// editorialtoc.EditorialTOC() now self-emits as the first child of the outer
// <nav> element. The mobile-collapse breakpoint is sourced from
// [MobileCollapseMaxWidth] to avoid hand-typed 767.98 literals (issue #827
// gate: TestNoHandTyped767_98InEmissionCode). Closes issue #1115.
func editorialtocScopedCSSStr() string {
	return "<style>\n" +
		"/* Mobile collapse at ≤" + MobileCollapseMaxWidth + ": hide absolutely-positioned thumbnail overlay\n" +
		"   on narrow viewports where it is disruptive. Closes #1115. */\n" +
		"@media (max-width: " + MobileCollapseMaxWidth + ") {\n" +
		"  .editorialtoc-thumb {\n" +
		"    display: none;\n" +
		"  }\n" +
		"}\n" +
		"/* prefers-reduced-motion: suppress hover float/fade animations.\n" +
		"   Both animation and transition are zeroed per view-patterns.md §6 contract.\n" +
		"   !important overrides possible consumer stylesheet specificity. */\n" +
		"@media (prefers-reduced-motion: reduce) {\n" +
		"  .editorialtoc-item {\n" +
		"    animation: none !important;\n" +
		"    transition: none !important;\n" +
		"  }\n" +
		"}\n" +
		"/* .editorialtoc-no-anim: programmatic suppression without media query */\n" +
		".editorialtoc-no-anim .editorialtoc-item,\n" +
		".editorialtoc-no-anim.editorialtoc .editorialtoc-item {\n" +
		"  animation: none !important;\n" +
		"  transition: none !important;\n" +
		"}\n" +
		"</style>"
}

// alternatingrowsScopedCSSStr returns the inline <style> block that
// alternatingrows.Row() now self-emits as the first child of each row element.
// The mobile-collapse breakpoint is sourced from [MobileCollapseMaxWidth].
// Closes issue #1115.
func alternatingrowsScopedCSSStr() string {
	return "<style>\n" +
		"/* Mobile collapse at ≤" + MobileCollapseMaxWidth + ": stack media above text.\n" +
		"   Closes #1115. */\n" +
		"@media (max-width: " + MobileCollapseMaxWidth + ") {\n" +
		"  .alternatingrows-row {\n" +
		"    flex-direction: column;\n" +
		"  }\n" +
		"  .alternatingrows-media,\n" +
		"  .alternatingrows-text {\n" +
		"    width: 100%;\n" +
		"  }\n" +
		"}\n" +
		"/* prefers-reduced-motion: suppress consumer-layered entrance animations.\n" +
		"   Both animation and transition are zeroed per view-patterns.md §6 contract.\n" +
		"   !important overrides possible consumer stylesheet specificity. */\n" +
		"@media (prefers-reduced-motion: reduce) {\n" +
		"  .alternatingrows-row {\n" +
		"    animation: none !important;\n" +
		"    transition: none !important;\n" +
		"  }\n" +
		"}\n" +
		"/* .no-anim: programmatic suppression without media query */\n" +
		".no-anim .alternatingrows-row,\n" +
		".no-anim.alternatingrows-row {\n" +
		"  animation: none !important;\n" +
		"  transition: none !important;\n" +
		"}\n" +
		"</style>"
}

// numberedrowlistScopedCSSStr returns the inline <style> block that
// numberedrowlist.List() now self-emits as the first child of the <ol> wrapper.
// The mobile-collapse breakpoint is sourced from [MobileCollapseMaxWidth].
// Closes issue #1115.
func numberedrowlistScopedCSSStr() string {
	return "<style>\n" +
		"/* Mobile collapse at ≤" + MobileCollapseMaxWidth + ": stack columns vertically.\n" +
		"   Closes #1115. */\n" +
		"@media (max-width: " + MobileCollapseMaxWidth + ") {\n" +
		"  .numberedrowlist-row {\n" +
		"    flex-direction: column;\n" +
		"  }\n" +
		"  .numberedrowlist-arrow {\n" +
		"    display: none;\n" +
		"  }\n" +
		"}\n" +
		"/* prefers-reduced-motion: suppress hover-lift transform.\n" +
		"   Both animation and transition are zeroed per view-patterns.md §6 contract.\n" +
		"   !important overrides possible consumer stylesheet specificity. */\n" +
		"@media (prefers-reduced-motion: reduce) {\n" +
		"  .numberedrowlist-row {\n" +
		"    animation: none !important;\n" +
		"    transition: none !important;\n" +
		"  }\n" +
		"}\n" +
		"/* .numberedrowlist-no-anim: programmatic suppression without media query */\n" +
		".numberedrowlist-no-anim .numberedrowlist-row,\n" +
		".numberedrowlist-no-anim.numberedrowlist .numberedrowlist-row {\n" +
		"  animation: none !important;\n" +
		"  transition: none !important;\n" +
		"}\n" +
		"</style>"
}

// alternatingrowsFixtures returns the alternatingrows conformance fixtures.
// After issue #1115, alternatingrows.Row() self-emits a scoped <style> block
// as the first child of the row wrapper, so fixtures include that CSS via
// [alternatingrowsScopedCSSStr] to pin the full byte-stable contract.
// Closes #1115. The mobile-collapse breakpoint references [MobileCollapseMaxWidth]
// so no hand-typed 767.98 literal appears (enforced by
// TestNoHandTyped767_98InEmissionCode).
func alternatingrowsFixtures() []Fixture {
	css := alternatingrowsScopedCSSStr()

	return []Fixture{
		{
			// alternatingrows basic row: media on left (flip=false), h2 title,
			// body paragraph. Verifies the outer class "alternatingrows-row no-anim",
			// the self-emitted scoped CSS as first child, media column class, and
			// text column class. Closes #1115.
			Name: "AlternatingRows basic row media-left",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Section{
					Tag:   SectionDiv,
					Class: "alternatingrows-row no-anim",
					Children: []Node{
						RawHTML{HTML: css},
						Section{
							Tag:   SectionDiv,
							Class: "alternatingrows-media",
							Children: []Node{
								Image{Src: "/img/hero.webp", Alt: "Hero"},
							},
						},
						Section{
							Tag:   SectionDiv,
							Class: "alternatingrows-text",
							Children: []Node{
								Heading{Level: 2, Text: "Our Approach", Class: "alternatingrows-title"},
								Paragraph{
									Class:    "alternatingrows-body",
									Children: []Node{Text{Value: "We build with care."}},
								},
							},
						},
					},
				},
			}},
			Want: `<div><div class="alternatingrows-row no-anim">` + css + `<div class="alternatingrows-media"><img src="/img/hero.webp" alt="Hero"></div><div class="alternatingrows-text"><h2 class="alternatingrows-title">Our Approach</h2><p class="alternatingrows-body">We build with care.</p></div></div></div>`,
		},
		{
			// alternatingrows flipped row: Flip:true adds "alternatingrows-row--flip"
			// to the wrapper. DOM order stays media-before-text for accessibility;
			// the CSS visual flip is expressed through the class only.
			// Closes #1115.
			Name: "AlternatingRows flipped row with CTA",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Section{
					Tag:   SectionDiv,
					Class: "alternatingrows-row no-anim alternatingrows-row--flip",
					Children: []Node{
						RawHTML{HTML: css},
						Section{
							Tag:      SectionDiv,
							Class:    "alternatingrows-media",
							Children: []Node{},
						},
						Section{
							Tag:   SectionDiv,
							Class: "alternatingrows-text",
							Children: []Node{
								Heading{Level: 3, Text: "Delivery", Class: "alternatingrows-title"},
								Link{Href: "/delivery", Label: "Learn more", Class: "alternatingrows-cta alternatingrows-cta--ghost"},
							},
						},
					},
				},
			}},
			Want: `<div><div class="alternatingrows-row no-anim alternatingrows-row--flip">` + css + `<div class="alternatingrows-media"></div><div class="alternatingrows-text"><h3 class="alternatingrows-title">Delivery</h3><a href="/delivery" class="alternatingrows-cta alternatingrows-cta--ghost">Learn more</a></div></div></div>`,
		},
	}
}

// magazinesplitrowFixtures returns the magazinesplitrow conformance fixtures.
// After issue #1027, MagazineSplitRow() now self-emits a scoped <style> block
// as its first child, so the fixtures include that CSS block (via
// [magazinesplitrowScopedCSSStr]) to pin the full byte-stable contract.
// Closes #942, #1027.
func magazinesplitrowFixtures() []Fixture {
	css := magazinesplitrowScopedCSSStr()

	return []Fixture{
		{
			// magazinesplitrow circle-left: default MediaShape (circle), default
			// MediaSide (left), heading level 3, prose body paragraph. Now emits
			// the scoped <style> block as first child (issue #1027). Verifies the
			// outer class "magazinesplitrow magazinesplitrow--media-left", the media
			// column class "magazinesplitrow__media magazinesplitrow__media--circle",
			// the lazy-loaded <img>, the heading class "magazinesplitrow__heading",
			// and the prose column class "magazinesplitrow__prose". Closes #942.
			Name: "MagazineSplitRow circle left heading body",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Section{
					Tag:   SectionDiv,
					Class: "magazinesplitrow magazinesplitrow--media-left",
					Children: []Node{
						// scoped style block (first child — issue #1027)
						RawHTML{HTML: css},
						// media column (left — first column in DOM)
						Section{
							Tag:   SectionDiv,
							Class: "magazinesplitrow__media magazinesplitrow__media--circle",
							Children: []Node{
								Image{Src: "/img/team/maya.webp", Alt: "Portrait of Maya", Class: "magazinesplitrow__img", Loading: "lazy"},
							},
						},
						// prose column
						Section{
							Tag:   SectionDiv,
							Class: "magazinesplitrow__prose",
							Children: []Node{
								Heading{Level: 3, Text: "Maya Sutanto", Class: "magazinesplitrow__heading"},
								Paragraph{Children: []Node{Text{Value: "Engineering lead."}}},
							},
						},
					},
				},
			}},
			Want: `<div><div class="magazinesplitrow magazinesplitrow--media-left">` + css + `<div class="magazinesplitrow__media magazinesplitrow__media--circle"><img src="/img/team/maya.webp" alt="Portrait of Maya" class="magazinesplitrow__img" loading="lazy"></div><div class="magazinesplitrow__prose"><h3 class="magazinesplitrow__heading">Maya Sutanto</h3><p>Engineering lead.</p></div></div></div>`,
		},
		{
			// magazinesplitrow rounded-right: MediaShape=rounded, MediaSide=right.
			// With right-side media the prose column comes FIRST in DOM order so
			// tab order matches visual order. Heading level 2. Now emits the scoped
			// <style> block as first child (issue #1027). Closes #942.
			Name: "MagazineSplitRow rounded right prose-first DOM order",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Section{
					Tag:   SectionDiv,
					Class: "magazinesplitrow magazinesplitrow--media-right",
					Children: []Node{
						// scoped style block (first child — issue #1027)
						RawHTML{HTML: css},
						// prose column (right-media: prose is first column in DOM)
						Section{
							Tag:   SectionDiv,
							Class: "magazinesplitrow__prose",
							Children: []Node{
								Heading{Level: 2, Text: "Editorial Feature", Class: "magazinesplitrow__heading"},
								Paragraph{Children: []Node{Text{Value: "A deep dive."}}},
							},
						},
						// media column (second column in DOM for right-media)
						Section{
							Tag:   SectionDiv,
							Class: "magazinesplitrow__media magazinesplitrow__media--rounded",
							Children: []Node{
								Image{Src: "/img/editorial.webp", Alt: "Editorial image", Class: "magazinesplitrow__img", Loading: "lazy"},
							},
						},
					},
				},
			}},
			Want: `<div><div class="magazinesplitrow magazinesplitrow--media-right">` + css + `<div class="magazinesplitrow__prose"><h2 class="magazinesplitrow__heading">Editorial Feature</h2><p>A deep dive.</p></div><div class="magazinesplitrow__media magazinesplitrow__media--rounded"><img src="/img/editorial.webp" alt="Editorial image" class="magazinesplitrow__img" loading="lazy"></div></div></div>`,
		},
		{
			// magazinesplitrow no-anim typed field: NoAnim: true emits the
			// "magazinesplitrow--no-anim" modifier on the outer wrapper. The
			// scoped <style> block is also emitted as the first child.
			// Closes #942, #1027.
			Name: "MagazineSplitRow no-anim typed field on outer wrapper",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Section{
					Tag:   SectionDiv,
					Class: "magazinesplitrow magazinesplitrow--media-left magazinesplitrow--no-anim",
					Children: []Node{
						RawHTML{HTML: css},
						Section{
							Tag:   SectionDiv,
							Class: "magazinesplitrow__media magazinesplitrow__media--circle",
							Children: []Node{
								Image{Src: "/img/team/adi.webp", Alt: "Portrait of Adi", Class: "magazinesplitrow__img", Loading: "lazy"},
							},
						},
						Section{
							Tag:      SectionDiv,
							Class:    "magazinesplitrow__prose",
							Children: []Node{},
						},
					},
				},
			}},
			Want: `<div><div class="magazinesplitrow magazinesplitrow--media-left magazinesplitrow--no-anim">` + css + `<div class="magazinesplitrow__media magazinesplitrow__media--circle"><img src="/img/team/adi.webp" alt="Portrait of Adi" class="magazinesplitrow__img" loading="lazy"></div><div class="magazinesplitrow__prose"></div></div></div>`,
		},
	}
}

// rotatorFixtures returns the rotator conformance fixtures.
// The rotator package returns view.RawHTML{HTML: fullHTML} so the fixtures use
// RawHTML directly — no circular import risk. The scoped CSS is embedded via
// [rotatorScopedCSSStr]. Ring circumference is 2π×10 = 62.8318... formatted
// to 4dp: "62.8319". Closes #953.
func rotatorFixtures() []Fixture {
	css := rotatorScopedCSSStr

	// ringCirc is 2π×10 formatted to 4 decimal places, matching the
	// rotator package's fmt.Sprintf("%.4f", ringCircumference(10.0)).
	const ringCirc = "62.8319"

	// dotBtn returns one dot button SVG for a slide at 1-based position pos,
	// with aria-current="true" for the first slide and "false" for others.
	dotBtn := func(pos int, current bool) string {
		cur := "false"
		if current {
			cur = "true"
		}
		return fmt.Sprintf(
			`<button type="button" data-rotator-dot aria-current="%s" aria-label="Slide %d">`+
				`<svg width="24" height="24" viewBox="0 0 24 24" aria-hidden="true">`+
				`<circle cx="12" cy="12" r="10" fill="none" stroke-width="2" class="rotator-ring-track"/>`+
				`<circle cx="12" cy="12" r="10" fill="none" stroke-width="2"`+
				` stroke-dasharray="%s" stroke-dashoffset="%s"`+
				` data-rotator-ring data-circumference="%s" class="rotator-ring-fill"/>`+
				`</svg></button>`,
			cur, pos, ringCirc, ringCirc, ringCirc,
		)
	}

	return []Fixture{
		{
			// rotator single slide: one slide suppresses the dot-pagination group
			// entirely (issue #952: a single-dot goTo(0) is a no-op; the role="group"
			// container is pointless for screen readers). The scoped <style> block is
			// emitted as the first element. Aria-label is forwarded to the container.
			// Slide AriaLabel appears as aria-label on the slide div. Closes #953.
			Name: "Rotator single slide no dots",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				RawHTML{HTML: `<div data-rotator data-rotator-duration="5000" data-rotator-orientation="horizontal" aria-label="Featured work carousel">` +
					css +
					`<div class="rotator-slides"><div data-rotator-slide aria-hidden="false" aria-label="Slide one">Featured work</div></div>` +
					`</div>`},
			}},
			Want: `<div><div data-rotator data-rotator-duration="5000" data-rotator-orientation="horizontal" aria-label="Featured work carousel">` +
				css +
				`<div class="rotator-slides"><div data-rotator-slide aria-hidden="false" aria-label="Slide one">Featured work</div></div>` +
				`</div></div>`,
		},
		{
			// rotator two slides: two slides emit the dot-pagination group with
			// two buttons. First slide has aria-current="true" on its dot; the second
			// has aria-current="false". Each button carries a progress-ring SVG.
			// Closes #953.
			Name: "Rotator two slides with dot pagination",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				RawHTML{HTML: `<div data-rotator data-rotator-duration="5000" data-rotator-orientation="horizontal" aria-label="Gallery">` +
					css +
					`<div class="rotator-slides">` +
					`<div data-rotator-slide aria-hidden="false">Slide A</div>` +
					`<div data-rotator-slide aria-hidden="true">Slide B</div>` +
					`</div>` +
					`<div role="group" aria-label="Slide controls" class="rotator-dots">` +
					dotBtn(1, true) +
					dotBtn(2, false) +
					`</div>` +
					`</div>`},
			}},
			Want: `<div><div data-rotator data-rotator-duration="5000" data-rotator-orientation="horizontal" aria-label="Gallery">` +
				css +
				`<div class="rotator-slides">` +
				`<div data-rotator-slide aria-hidden="false">Slide A</div>` +
				`<div data-rotator-slide aria-hidden="true">Slide B</div>` +
				`</div>` +
				`<div role="group" aria-label="Slide controls" class="rotator-dots">` +
				dotBtn(1, true) +
				dotBtn(2, false) +
				`</div>` +
				`</div></div>`,
		},
		{
			// rotator NoInlineCSS: the scoped <style> block is suppressed when
			// NoInlineCSS is true. DurationMs=0 normalises to 8000 (the default).
			// No AriaLabel → no aria-label attr on the container. Single slide
			// suppresses the dot group. Closes #953.
			Name: "Rotator NoInlineCSS suppresses style block",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				RawHTML{HTML: `<div data-rotator data-rotator-duration="8000" data-rotator-orientation="horizontal">` +
					`<div class="rotator-slides"><div data-rotator-slide aria-hidden="false">Slide A</div></div>` +
					`</div>`},
			}},
			Want: `<div><div data-rotator data-rotator-duration="8000" data-rotator-orientation="horizontal"><div class="rotator-slides"><div data-rotator-slide aria-hidden="false">Slide A</div></div></div></div>`,
		},
	}
}

// testimonialspotlightFixtures returns the testimonialspotlight conformance
// fixtures. IR nodes mirror what testimonialspotlight.Spotlight() emits — a
// view.Section{SectionDiv} with a RawHTML CSS first child. Closes #953.
func testimonialspotlightFixtures() []Fixture {
	css := testimonialspotlightScopedCSSStr

	return []Fixture{
		{
			// testimonialspotlight full: quote + name + role + avatar.
			// The wrapper class is "testimonialspotlight-wrap
			// testimonialspotlight-wrap--anim" (NoAnim:false is the default).
			// Avatar emits before the attr-text block; role emits as a second <p>
			// inside attr-text. Closes #953.
			Name: "TestimonialSpotlight full quote name role avatar",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Section{
					Tag:   SectionDiv,
					Class: "testimonialspotlight-wrap testimonialspotlight-wrap--anim",
					Children: []Node{
						RawHTML{HTML: css},
						Paragraph{
							Class:    "testimonialspotlight-quote",
							Children: []Node{Text{Value: "Hexago cut our service bootstrap from two weeks to a single afternoon."}},
						},
						Section{
							Tag:   SectionDiv,
							Class: "testimonialspotlight-attr",
							Children: []Node{
								Image{Src: "/img/team/maya.webp", Alt: "Portrait of Maya Sutanto", Class: "testimonialspotlight-avatar", Loading: "lazy"},
								Section{
									Tag:   SectionDiv,
									Class: "testimonialspotlight-attr-text",
									Children: []Node{
										Paragraph{Class: "testimonialspotlight-name", Children: []Node{Text{Value: "Maya Sutanto"}}},
										Paragraph{Class: "testimonialspotlight-role", Children: []Node{Text{Value: "CTO, Arka Digital"}}},
									},
								},
							},
						},
					},
				},
			}},
			Want: `<div><div class="testimonialspotlight-wrap testimonialspotlight-wrap--anim">` +
				css +
				`<p class="testimonialspotlight-quote">Hexago cut our service bootstrap from two weeks to a single afternoon.</p>` +
				`<div class="testimonialspotlight-attr">` +
				`<img src="/img/team/maya.webp" alt="Portrait of Maya Sutanto" class="testimonialspotlight-avatar" loading="lazy">` +
				`<div class="testimonialspotlight-attr-text">` +
				`<p class="testimonialspotlight-name">Maya Sutanto</p>` +
				`<p class="testimonialspotlight-role">CTO, Arka Digital</p>` +
				`</div></div></div></div>`,
		},
		{
			// testimonialspotlight no-anim: NoAnim:true changes the wrapper class
			// to "testimonialspotlight-wrap no-anim" (drops --anim, adds no-anim).
			// No avatar, no role — only quote + name. Closes #953.
			Name: "TestimonialSpotlight no-anim quote and name only",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Section{
					Tag:   SectionDiv,
					Class: "testimonialspotlight-wrap no-anim",
					Children: []Node{
						RawHTML{HTML: css},
						Paragraph{
							Class:    "testimonialspotlight-quote",
							Children: []Node{Text{Value: "Simple quote."}},
						},
						Section{
							Tag:   SectionDiv,
							Class: "testimonialspotlight-attr",
							Children: []Node{
								Section{
									Tag:   SectionDiv,
									Class: "testimonialspotlight-attr-text",
									Children: []Node{
										Paragraph{Class: "testimonialspotlight-name", Children: []Node{Text{Value: "Adi Prabowo"}}},
									},
								},
							},
						},
					},
				},
			}},
			Want: `<div><div class="testimonialspotlight-wrap no-anim">` +
				css +
				`<p class="testimonialspotlight-quote">Simple quote.</p>` +
				`<div class="testimonialspotlight-attr">` +
				`<div class="testimonialspotlight-attr-text">` +
				`<p class="testimonialspotlight-name">Adi Prabowo</p>` +
				`</div></div></div></div>`,
		},
		{
			// testimonialspotlight minimal: quote + name only, anim class active.
			// No avatar and no role produces an attr block with only attr-text.
			// Closes #953.
			Name: "TestimonialSpotlight minimal quote and name",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Section{
					Tag:   SectionDiv,
					Class: "testimonialspotlight-wrap testimonialspotlight-wrap--anim",
					Children: []Node{
						RawHTML{HTML: css},
						Paragraph{
							Class:    "testimonialspotlight-quote",
							Children: []Node{Text{Value: "Short quote."}},
						},
						Section{
							Tag:   SectionDiv,
							Class: "testimonialspotlight-attr",
							Children: []Node{
								Section{
									Tag:   SectionDiv,
									Class: "testimonialspotlight-attr-text",
									Children: []Node{
										Paragraph{Class: "testimonialspotlight-name", Children: []Node{Text{Value: "Anonymous"}}},
									},
								},
							},
						},
					},
				},
			}},
			Want: `<div><div class="testimonialspotlight-wrap testimonialspotlight-wrap--anim">` +
				css +
				`<p class="testimonialspotlight-quote">Short quote.</p>` +
				`<div class="testimonialspotlight-attr">` +
				`<div class="testimonialspotlight-attr-text">` +
				`<p class="testimonialspotlight-name">Anonymous</p>` +
				`</div></div></div></div>`,
		},
	}
}

// -----------------------------------------------------------------------
// Wave-6 conformance gap fixtures — Modal, Datalist, Avatar (#778, #1043).
// Golden strings generated from the current htmltmpl renderer post-#1050;
// dual-backend parity is enforced because conformancetest.Run iterates
// Fixtures() against every registered backend.
// -----------------------------------------------------------------------

// modalFixtures covers the <dialog> node kind. Three cases:
//  1. empty dialog (no ID, no class, closed) — verifies default class injection
//  2. dialog with ID + open attr — verifies id= and the boolean open attr
//  3. dialog with child content — verifies children render inside <dialog>
func modalFixtures() []Fixture {
	return []Fixture{
		{
			// Closes #1043 / #778. Default class is injected even when the
			// caller sets no Class — the renderer always emits defaultModalClass.
			// aria-modal="true" is always emitted for legacy AT belt-and-suspenders
			// (Closes #2800).
			Name: "Modal empty dialog default class",
			Mode: ModeFragment,
			Node: Modal{},
			Want: `<dialog class="rounded-xl bg-white dark:bg-zinc-800 shadow-xl p-6 max-w-md mx-auto" aria-modal="true"></dialog>`,
		},
		{
			// Closes #1043 / #778. ID attribute emits before class; Open bool
			// emits as data-open="true" after class; aria-modal="true" follows.
			Name: "Modal with ID and open attribute",
			Mode: ModeFragment,
			Node: Modal{ID: "my-modal", Open: true},
			Want: `<dialog id="my-modal" class="rounded-xl bg-white dark:bg-zinc-800 shadow-xl p-6 max-w-md mx-auto" data-open="true" aria-modal="true"></dialog><script>document.currentScript.previousElementSibling.showModal()</script>`,
		},
		{
			// Closes #1043 / #778. Child nodes render inside the <dialog>;
			// Modal wraps Fragment children recursively (same render dispatch
			// as Section/Fragment).
			Name: "Modal with child content",
			Mode: ModeFragment,
			Node: Modal{
				ID:       "confirm-delete",
				Children: []Node{Paragraph{Children: []Node{Text{Value: "Are you sure?"}}}},
			},
			Want: `<dialog id="confirm-delete" class="rounded-xl bg-white dark:bg-zinc-800 shadow-xl p-6 max-w-md mx-auto" aria-modal="true"><p>Are you sure?</p></dialog>`,
		},
		{
			// Closes #2669. AriaLabel emits aria-label="..." after the
			// open attribute; gives the <dialog> a programmatic accessible
			// name (WCAG 4.1.2) without requiring a heading child.
			Name: "Modal with AriaLabel",
			Mode: ModeFragment,
			Node: Modal{ID: "confirm", AriaLabel: "Confirm deletion"},
			Want: `<dialog id="confirm" class="rounded-xl bg-white dark:bg-zinc-800 shadow-xl p-6 max-w-md mx-auto" aria-label="Confirm deletion" aria-modal="true"></dialog>`,
		},
		{
			// Closes #2669. AriaLabelledBy emits aria-labelledby="..." when
			// AriaLabel is empty; references the id of a visible heading
			// inside the dialog (preferred form — avoids text duplication).
			Name: "Modal with AriaLabelledBy",
			Mode: ModeFragment,
			Node: Modal{ID: "info", AriaLabelledBy: "info-heading"},
			Want: `<dialog id="info" class="rounded-xl bg-white dark:bg-zinc-800 shadow-xl p-6 max-w-md mx-auto" aria-labelledby="info-heading" aria-modal="true"></dialog>`,
		},
		{
			// Closes #2669. AriaLabel takes precedence over AriaLabelledBy
			// when both are set — mirrors Select/Form precedence rule.
			Name: "Modal AriaLabel takes precedence over AriaLabelledBy",
			Mode: ModeFragment,
			Node: Modal{ID: "d", AriaLabel: "Delete item", AriaLabelledBy: "ignored"},
			Want: `<dialog id="d" class="rounded-xl bg-white dark:bg-zinc-800 shadow-xl p-6 max-w-md mx-auto" aria-label="Delete item" aria-modal="true"></dialog>`,
		},
		{
			// Closes #2745. Attrs escape hatch on Modal emits extra attributes
			// on the <dialog> element (Alpine x-data, data-controller, etc.).
			// Keys follow alphabetical order (byte-stable). Attrs["id"] is
			// deduped when Modal.ID is also set (typed field wins).
			Name: "Modal with Attrs escape hatch",
			Mode: ModeFragment,
			Node: Modal{
				Attrs: map[string]string{
					"data-controller": "modal",
					"x-data":          "{}",
				},
			},
			Want: `<dialog class="rounded-xl bg-white dark:bg-zinc-800 shadow-xl p-6 max-w-md mx-auto" aria-modal="true" data-controller="modal" x-data="{}"></dialog>`,
		},
	}
}

// datalistFixtures covers the <datalist> node kind. Two cases:
//  1. empty datalist — verifies id= emits and body is empty
//  2. datalist with options — verifies value= and optional label= attributes
func datalistFixtures() []Fixture {
	return []Fixture{
		{
			// Closes #1043 / #778. ID emits on the <datalist>; no options
			// means an empty element body (no text, no children).
			Name: "Datalist empty with ID",
			Mode: ModeFragment,
			Node: Datalist{ID: "suggestions"},
			Want: `<datalist id="suggestions"></datalist>`,
		},
		{
			// Closes #1043 / #778. Options emit as <option value="..."> or
			// <option value="..." label="..."> — label= is omitted when empty.
			// The Label attribute is the human-readable hint in the browser
			// autocomplete dropdown; it is NOT inner text (datalist semantics).
			Name: "Datalist with value-only and value+label options",
			Mode: ModeFragment,
			Node: Datalist{
				ID: "banks",
				Options: []DatalistOption{
					{Value: "bca", Label: "Bank BCA"},
					{Value: "bni"},
				},
			},
			Want: `<datalist id="banks"><option value="bca" label="Bank BCA"></option><option value="bni"></option></datalist>`,
		},
	}
}

// avatarFixtures covers the Avatar node kind. Two cases:
//  1. initials fallback (<div> with circle styling + HTML-escaped initials)
//  2. image variant (<img> with rounded-full sizing)
func avatarFixtures() []Fixture {
	return []Fixture{
		{
			// Closes #1043 / #778 / #1917. Initials variant emits a <div>
			// with the circle utility chain; initials are HTML-escaped
			// (XSS-safe). role="img" + aria-label expose the avatar as a
			// labelled image to AT (#1917).
			Name: "Avatar initials fallback",
			Mode: ModeFragment,
			Node: Avatar{Initials: "JD"},
			Want: `<div class="rounded-full inline-flex items-center justify-center w-10 h-10 bg-gray-300 text-gray-700 font-semibold" role="img" aria-label="JD">JD</div>`,
		},
		{
			// Closes #1043 / #778. Image variant emits an <img> with rounded-
			// full + size classes; Initials becomes the alt attribute for
			// screen-reader accessibility (WCAG 1.1.1).
			Name: "Avatar image URL variant",
			Mode: ModeFragment,
			Node: Avatar{ImageURL: "/avatars/user.jpg", Initials: "JD"},
			Want: `<img class="rounded-full w-10 h-10" src="/avatars/user.jpg" alt="JD">`,
		},
	}
}

var reBetweenTags = regexp.MustCompile(`>\s+<`)

// NormalizeHTML strips inter-tag whitespace and trims leading/trailing
// space. It is not a full HTML normalizer — attribute order is
// significant, and so is case. Renderers must therefore emit
// attributes in the order the fixtures expect.
func NormalizeHTML(s string) string {
	s = strings.TrimSpace(s)
	s = reBetweenTags.ReplaceAllString(s, "><")
	return s
}

// NegativeFixture is one error-path conformance case. Every Renderer
// implementation must return an error wrapping WantErr for the given
// Mode + Node combination.
type NegativeFixture struct {
	// Name is a short human-readable description of the invariant being
	// tested, used as the t.Run subtest label.
	Name string
	// Mode selects which Renderer method is called.
	Mode RenderMode
	// Node is the root node (or a wrapper containing the offending node)
	// passed to the renderer.
	Node Node
	// WantErr is the sentinel the returned error must satisfy via
	// errors.Is. All renderers must use the same sentinel values so the
	// test is backend-agnostic.
	WantErr error
}

// NegativeFixtures returns the canonical table of error-path cases.
// The set covers three invariant classes that every Renderer must
// enforce identically:
//
//  1. Routing guards — RenderPage/RenderFragment cross-kind rejection.
//     Each call with the wrong root kind must return ErrWrongRootKind.
//
//  2. Head-only placement guards — Stylesheet and Meta placed in a body
//     context (RenderFragment / Page.Body) must return ErrUnsupportedNode.
//
//  3. Escaping-safety invariants for Script — a Body that contains the
//     literal `</script>` terminator must be rejected (ErrUnsupportedNode),
//     and setting both Src and Body simultaneously must be rejected
//     (ErrUnsupportedNode). These are XSS-prevention contracts that every
//     renderer backend must honour regardless of template engine.
//
// The slice is returned by value so callers cannot mutate the shared set.
func NegativeFixtures() []NegativeFixture {
	return []NegativeFixture{
		// ------------------------------------------------------------------
		// 1. Routing guards
		// ------------------------------------------------------------------
		{
			// RenderPage refuses any non-Page root. Handlers that
			// accidentally pass a Fragment instead of a Page receive an
			// error rather than a silently broken doctype-less response.
			Name:    "RenderPage rejects Fragment root",
			Mode:    ModePage,
			Node:    Fragment{Children: []Node{Text{Value: "x"}}},
			WantErr: ErrWrongRootKind,
		},
		{
			// RenderFragment refuses a Page root. This prevents htmx
			// partial responses from accidentally shipping a full
			// <!doctype html> shell.
			Name:    "RenderFragment rejects Page root",
			Mode:    ModeFragment,
			Node:    Page{Title: "oops"},
			WantErr: ErrWrongRootKind,
		},

		// ------------------------------------------------------------------
		// 2. Head-only placement guards
		// ------------------------------------------------------------------
		{
			// Stylesheet placed in body context (inside a Fragment) must
			// return ErrUnsupportedNode. Stylesheet outside <head> is
			// invalid HTML; the IR enforces the constraint at render time
			// rather than silently emitting broken markup.
			Name:    "Stylesheet rejected in body",
			Mode:    ModeFragment,
			Node:    Fragment{Children: []Node{Stylesheet{Href: "/app.css"}}},
			WantErr: ErrUnsupportedNode,
		},
		{
			// Meta placed in body context must return ErrUnsupportedNode.
			// Same head-only rule as Stylesheet — <meta> is a head element
			// per the HTML5 spec.
			Name:    "Meta rejected in body",
			Mode:    ModeFragment,
			Node:    Fragment{Children: []Node{Meta{Name: "viewport", Content: "width=device-width"}}},
			WantErr: ErrUnsupportedNode,
		},
		{
			// A body-shaped node (Heading) placed in Page.Head must return
			// ErrUnsupportedNode. The head dispatch is intentionally narrow.
			Name:    "Body node rejected in Page.Head",
			Mode:    ModePage,
			Node:    Page{Title: "T", Head: []Node{Heading{Level: 1, Text: "h"}}},
			WantErr: ErrUnsupportedNode,
		},

		// ------------------------------------------------------------------
		// 3. Escaping-safety invariants — Script
		// ------------------------------------------------------------------
		{
			// A Script.Body that contains the literal "</script>" sequence
			// must be rejected with ErrUnsupportedNode. Without this guard,
			// a hand-rolled string could close the script element early and
			// inject attacker-controlled markup into the page — even an
			// "innocent" snippet that merely references the closing tag
			// inside a JS string literal.
			Name: "Script Body with </script> terminator rejected",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Script{Body: "var s = '</script>';"},
			}},
			WantErr: ErrUnsupportedNode,
		},
		{
			// Script with both Src and Body set must be rejected. Setting
			// both is ambiguous (browsers ignore Body when Src is present);
			// the IR refuses the ambiguity rather than silently picking one.
			Name: "Script with both Src and Body rejected",
			Mode: ModeFragment,
			Node: Fragment{Children: []Node{
				Script{Src: "/app.js", Body: "init();"},
			}},
			WantErr: ErrUnsupportedNode,
		},

		// ------------------------------------------------------------------
		// 4. ctastrip + iconcard routing guards — Closes #823, #828
		//
		// ctastrip.Strip() returns Section{Tag:SectionSection} and
		// iconcard.IconCard() returns Section{Tag:SectionDiv}. Both are
		// body-context nodes — neither is a Page root. RenderPage must
		// reject them with ErrWrongRootKind so that a handler that
		// accidentally passes a component node instead of a Page gets an
		// error rather than a silently broken doctype-less response.
		// These cases are distinct from the generic Fragment/Page guard
		// above because they exercise the component-output shapes
		// specifically.
		// ------------------------------------------------------------------
		{
			// ctastrip.Strip() produces Section{Tag:SectionSection}.
			// Passing it directly to RenderPage must return ErrWrongRootKind.
			Name:    "RenderPage rejects ctastrip Section root",
			Mode:    ModePage,
			Node:    Section{Tag: SectionSection, Class: "ctastrip"},
			WantErr: ErrWrongRootKind,
		},
		{
			// iconcard.IconCard() produces Section{Tag:SectionDiv}.
			// Passing it directly to RenderPage must return ErrWrongRootKind.
			Name:    "RenderPage rejects iconcard Section root",
			Mode:    ModePage,
			Node:    Section{Tag: SectionDiv, Class: "iconcard iconcard-animated"},
			WantErr: ErrWrongRootKind,
		},

		// ------------------------------------------------------------------
		// 5. editorialtoc routing guard — Closes #879
		//
		// editorialtoc.EditorialTOC() returns Section{Tag:SectionNav}. This is
		// a body-context node — not a Page root. RenderPage must reject it with
		// ErrWrongRootKind so a handler that accidentally passes the component
		// node instead of a Page gets an error rather than a doctype-less
		// response.
		// ------------------------------------------------------------------
		{
			// editorialtoc.EditorialTOC() produces Section{Tag:SectionNav}.
			// Passing it directly to RenderPage must return ErrWrongRootKind.
			Name:    "RenderPage rejects editorialtoc Section root",
			Mode:    ModePage,
			Node:    Section{Tag: SectionNav, Class: "editorialtoc"},
			WantErr: ErrWrongRootKind,
		},

		// ------------------------------------------------------------------
		// 6. numberedrowlist routing guard — Closes #879
		//
		// numberedrowlist.List() returns Section{Tag:SectionDiv}. Same body-
		// context node rule as above.
		// ------------------------------------------------------------------
		{
			// numberedrowlist.List() produces Section{Tag:SectionDiv}.
			// Passing it directly to RenderPage must return ErrWrongRootKind.
			Name:    "RenderPage rejects numberedrowlist Section root",
			Mode:    ModePage,
			Node:    Section{Tag: SectionDiv, Class: "numberedrowlist"},
			WantErr: ErrWrongRootKind,
		},

		// ------------------------------------------------------------------
		// 7. bentogrid routing guard — Closes #886
		//
		// bentogrid.BentoGrid() returns Section{Tag:SectionDiv, Class:"bentogrid"}.
		// RenderPage must reject it with ErrWrongRootKind.
		// ------------------------------------------------------------------
		{
			// bentogrid.BentoGrid() produces Section{Tag:SectionDiv}.
			// Passing it directly to RenderPage must return ErrWrongRootKind.
			Name:    "RenderPage rejects bentogrid Section root",
			Mode:    ModePage,
			Node:    Section{Tag: SectionDiv, Class: "bentogrid"},
			WantErr: ErrWrongRootKind,
		},

		// ------------------------------------------------------------------
		// 8. balancedcardgrid routing guard — Closes #886
		//
		// balancedcardgrid.Grid() returns Section{Tag:SectionDiv, Class:"balancedcardgrid"}.
		// RenderPage must reject it with ErrWrongRootKind.
		// ------------------------------------------------------------------
		{
			// balancedcardgrid.Grid() produces Section{Tag:SectionDiv}.
			// Passing it directly to RenderPage must return ErrWrongRootKind.
			Name:    "RenderPage rejects balancedcardgrid Section root",
			Mode:    ModePage,
			Node:    Section{Tag: SectionDiv, Class: "balancedcardgrid"},
			WantErr: ErrWrongRootKind,
		},

		// ------------------------------------------------------------------
		// 9. href-sanitisation inheritance (#824) for editorialtoc and
		//    numberedrowlist — Closes #879
		//
		// Both packages delegate link rendering to view.Link, so the
		// safeHref gate applies automatically. These negative fixtures
		// verify that javascript: hrefs are NOT let through (they map to
		// ErrWrongRootKind when accidentally placed as a page root, but
		// for the href-sanitisation contract we verify it via the Fixtures()
		// positive table where the sanitised output is "#"). The routing-guard
		// cases above are the NegativeFixtures contribution; the href-
		// sanitisation evidence lives in the positive fixture table above
		// ("EditorialTOC javascript href" and "NumberedRowList javascript href").
		// ------------------------------------------------------------------

		// ------------------------------------------------------------------
		// 10. stickyscroll routing guard — Closes #932
		//
		// stickyscroll.StickyScroll() returns Section{Tag:SectionNav}.
		// RenderPage must reject it with ErrWrongRootKind.
		// ------------------------------------------------------------------
		{
			// stickyscroll.StickyScroll() produces Section{Tag:SectionNav}.
			// Passing it directly to RenderPage must return ErrWrongRootKind.
			Name:    "RenderPage rejects stickyscroll Section root",
			Mode:    ModePage,
			Node:    Section{Tag: SectionNav, Class: "stickyscroll"},
			WantErr: ErrWrongRootKind,
		},

		// ------------------------------------------------------------------
		// 11. magazinesplitrow routing guard — Closes #942
		//
		// magazinesplitrow.MagazineSplitRow() returns Section{Tag:SectionDiv}.
		// RenderPage must reject it with ErrWrongRootKind.
		// ------------------------------------------------------------------
		{
			// magazinesplitrow.MagazineSplitRow() produces Section{Tag:SectionDiv}.
			// Passing it directly to RenderPage must return ErrWrongRootKind.
			Name:    "RenderPage rejects magazinesplitrow Section root",
			Mode:    ModePage,
			Node:    Section{Tag: SectionDiv, Class: "magazinesplitrow magazinesplitrow--media-left"},
			WantErr: ErrWrongRootKind,
		},

		// ------------------------------------------------------------------
		// 12. rotator routing guard — Closes #953
		//
		// rotator.Rotator() returns RawHTML (not a Page). RenderPage must
		// reject it with ErrWrongRootKind.
		// ------------------------------------------------------------------
		{
			// rotator.Rotator() produces view.RawHTML{HTML: fullHTML}.
			// Passing it directly to RenderPage must return ErrWrongRootKind.
			Name:    "RenderPage rejects rotator RawHTML root",
			Mode:    ModePage,
			Node:    RawHTML{HTML: `<div data-rotator></div>`},
			WantErr: ErrWrongRootKind,
		},

		// ------------------------------------------------------------------
		// 13. testimonialspotlight routing guard — Closes #953
		//
		// testimonialspotlight.Spotlight() returns Section{Tag:SectionDiv}.
		// RenderPage must reject it with ErrWrongRootKind.
		// ------------------------------------------------------------------
		{
			// testimonialspotlight.Spotlight() produces Section{Tag:SectionDiv}.
			// Passing it directly to RenderPage must return ErrWrongRootKind.
			Name:    "RenderPage rejects testimonialspotlight Section root",
			Mode:    ModePage,
			Node:    Section{Tag: SectionDiv, Class: "testimonialspotlight-wrap"},
			WantErr: ErrWrongRootKind,
		},
	}
}
