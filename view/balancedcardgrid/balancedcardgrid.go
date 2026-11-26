// Package balancedcardgrid provides an orphan-avoiding card-grid layout
// primitive for marketing pages.
//
// The core concern: a naive three-column card grid leaves one card alone on
// the last row whenever n%3==1. BalancedCardGrid eliminates that case by
// splitting the last few items into two balanced rows instead of one
// over-wide row and one lone card:
//
//   - n%3==0: rows of 3 (no adjustment needed)
//   - n%3==2: rows of 3…, then one row of 2
//   - n%3==1 (n>=4): rows of 3…, then two rows of 2
//   - n==1: single row of 1 (degenerate — can't be balanced further)
//
// Each card receives a data-row="N" attribute (1-indexed) driven by
// per-card row membership computed by [RowAssignments]. Consumer CSS
// targets data-row to vary the width, column-span, or alignment per
// row. The grid itself is expressed as a [view.Section] tree using IR
// node types only — no raw-HTML concatenation.
//
// # CSS contract
//
// The package is self-contained: [Grid] emits an inline <style> block as
// its first child so consumers do not need to load an external stylesheet.
// All selectors are namespaced to the balancedcardgrid- prefix. Consumer
// CSS may extend or override them as needed.
//
// The emitted block covers:
//   - A hover-lift transition on .balancedcardgrid-card (translateY -4px,
//     box-shadow).
//   - Suppression of that transition when the OS reports
//     prefers-reduced-motion: reduce (@media guard).
//   - Suppression via the .no-anim class on the outer container (headless /
//     programmatic opt-out without JavaScript — matching bentogrid's contract).
//   - A mobile-collapse @media (max-width: [view.MobileCollapseMaxWidth]) rule
//     that sets flex-direction: column on .balancedcardgrid-row, collapsing the
//     multi-column desktop layout to a single-column stack (closes #1147).
//
// Consumer CSS must still supply the layout rules (display, gap, etc.):
//
//	.balancedcardgrid { /* outer container — e.g. display:flex;flex-wrap:wrap */ }
//	.balancedcardgrid-row { /* row wrapper — e.g. display:flex;gap:1rem */ }
//	.balancedcardgrid-card { /* individual card — e.g. border-radius, background */ }
//
// # Mobile collapse
//
// Below [view.MobileCollapseMaxWidth] the row structure collapses to a
// single-column stack. This is self-emitted by the package — consumers do not
// need to add the rule manually (closes #1147). The breakpoint is sourced from
// [view.MobileCollapseMaxWidth] so a future breakpoint change propagates from
// a single edit (TestNoHandTyped767_98InEmissionCode gate).
//
// # Heading-level contract (WCAG 1.3.1)
//
// BalancedCardGrid is a generic container: it accepts any [view.Node] as
// [CardOpts.Content] and applies no heading-level enforcement. Callers
// are responsible for maintaining a valid heading outline:
//
//   - When the grid is embedded under an <h2> section header, card
//     headings must be <h3> (Level: 3).
//   - When the grid is embedded under an <h3> section header, card
//     headings must be <h4> (Level: 4).
//
// WCAG 2.1 SC 1.3.1 requires heading levels to not skip. A grid embedded
// under an h2 that supplies h4 card headings produces an h2→h4 skip,
// which is a structural accessibility violation (issue #1038).
//
// # Usage
//
//	// Correct: grid embedded under an <h2>; card headings are <h3>.
//	cards := []balancedcardgrid.CardOpts{
//	    {Content: view.Heading{Level: 3, Text: "Card Title"}},
//	    {Content: view.Section{Tag: view.SectionDiv, Children: []view.Node{
//	        view.Heading{Level: 3, Text: "Card 2"},
//	        view.Paragraph{Children: []view.Node{view.Text{Value: "Body text."}}},
//	    }}},
//	}
//	node := balancedcardgrid.Grid(balancedcardgrid.BalancedCardGridOpts{
//	    Cards: cards,
//	})
package balancedcardgrid

import (
	"fmt"

	"github.com/inxpired/hexago-runtime/view"
)

// CardOpts configures one card in the grid.
//
// Content is the body-level view.Node rendered inside the card wrapper. It
// may be any node valid in a Section.Children position (Section, Image,
// Heading, Paragraph, etc.). Nil Content renders an empty card wrapper —
// harmless but a call-site smell.
//
// Class is an optional additional CSS class string applied to the card
// wrapper div alongside the default "balancedcardgrid-card" class. Use this
// to add per-card variant modifiers (e.g. a highlighted or featured card).
// Empty Class emits only the default class.
//
// # Heading-level discipline (WCAG 1.3.1)
//
// When Content contains a heading, the heading level must be one below the
// enclosing section's heading. [BalancedCardGrid] is typically embedded under
// an <h2> section header; card headings should therefore be <h3> (level 3).
//
// To make this explicit, callers may use a [view.Heading] with Level: 3 (or
// whatever is appropriate for their page outline) as the Content root. The
// TitleLevel field is a documentation anchor: it does not wrap or alter
// Content — the caller retains full control over what node Content contains.
//
// Example composition under an <h2> section:
//
//	balancedcardgrid.Grid(balancedcardgrid.BalancedCardGridOpts{
//	    Cards: []balancedcardgrid.CardOpts{
//	        {Content: view.Heading{Level: 3, Text: "Card Title"}}, // h3 under h2
//	    },
//	})
type CardOpts struct {
	// Content is the view.Node rendered inside the card wrapper. When Content
	// contains a heading, the heading level must follow the document outline
	// — typically Level: 3 when the grid is embedded under an <h2> section.
	Content view.Node

	// Class is an optional extra CSS class appended to "balancedcardgrid-card"
	// on the card wrapper. Empty Class omits any additional class tokens.
	Class string
}

// BalancedCardGridOpts configures the BalancedCardGrid widget.
//
// Zero-value defaults:
//   - Cards: empty (renders an empty outer container).
//   - Class: "" (only "balancedcardgrid" is emitted on the outer container).
//
// Entrance animations (hover-lift) are self-emitted by [Grid] as an inline
// <style> block and are gated on the OS-level "prefers-reduced-motion: reduce"
// media query. Add "no-anim" to Class to disable the hover-lift regardless of
// OS preference — useful for above-the-fold grids where motion is
// inappropriate. The .no-anim suppression is headless (no JavaScript required).
type BalancedCardGridOpts struct {
	// Cards is the ordered list of cards to render. The orphan-avoidance
	// row-split arithmetic is applied to the full slice length. An empty
	// Cards slice renders a bare outer container with the scoped <style> block.
	Cards []CardOpts

	// Class is an optional extra CSS class appended to the outer container's
	// "balancedcardgrid" class. Pass "no-anim" here to disable the self-emitted
	// hover-lift animation on this specific grid instance without JavaScript.
	Class string
}

// RowAssignments returns a slice of row numbers (1-indexed) for each card in
// an n-card grid, applying the orphan-avoiding row-split arithmetic:
//
//   - n%3==0: every card belongs to a row of 3.
//   - n%3==2: cards are grouped into rows of 3, then one final row of 2.
//   - n%3==1 (n>=4): cards are grouped into rows of 3, then two rows of 2.
//   - n==1: single card in row 1 (degenerate case — unavoidable).
//
// The returned slice always has length n. Row numbers are contiguous
// starting from 1. The function is exported so consumers and tests can
// inspect row membership independently of the rendered view.Node.
func RowAssignments(n int) []int {
	if n <= 0 {
		return []int{}
	}
	rows := make([]int, n)

	switch {
	case n == 1:
		// Degenerate: a single card. No balanced split is possible.
		rows[0] = 1

	case n%3 == 0:
		// Perfect multiple of 3: rows of 3.
		for i := range rows {
			rows[i] = i/3 + 1
		}

	case n%3 == 2:
		// Last 2 cards form a row of 2; everything before is rows of 3.
		// Example: n=5 → rows 1,1,1 | 2,2  (row 1 has 3 cards, row 2 has 2).
		leadCount := n - 2 // cards in the rows-of-3 section
		leadRows := leadCount / 3
		for i := range rows {
			if i < leadCount {
				rows[i] = i/3 + 1
			} else {
				rows[i] = leadRows + 1
			}
		}

	default:
		// n%3 == 1 and n >= 4: last 4 cards split into two rows of 2.
		// Example: n=7 → rows 1,1,1 | 2,2 | 3,3
		leadCount := n - 4 // cards before the final 2+2 split
		var leadRows int
		if leadCount > 0 {
			leadRows = leadCount / 3
		}
		for i := range rows {
			switch {
			case i < leadCount:
				rows[i] = i/3 + 1
			case i < leadCount+2:
				rows[i] = leadRows + 1
			default:
				rows[i] = leadRows + 2
			}
		}
	}

	return rows
}

// cardClass returns the CSS class string for a card wrapper, combining the
// default "balancedcardgrid-card" with any caller-supplied extra class.
func cardClass(extra string) string {
	if extra == "" {
		return "balancedcardgrid-card"
	}
	return "balancedcardgrid-card " + extra
}

// outerClass returns the CSS class string for the outer grid container,
// combining "balancedcardgrid" with any caller-supplied extra class.
func outerClass(extra string) string {
	if extra == "" {
		return "balancedcardgrid"
	}
	return "balancedcardgrid " + extra
}

// rowClass returns the CSS class string for a row wrapper, incorporating the
// 1-indexed row number as "balancedcardgrid-row balancedcardgrid-row--N".
func rowClass(row int) string {
	return fmt.Sprintf("balancedcardgrid-row balancedcardgrid-row--%d", row)
}

// buildRows groups cards by their row assignment and returns an ordered slice
// of row groups. Each group is a []CardOpts slice for all cards in that row,
// paired with the 1-indexed row number.
func buildRows(cards []CardOpts, assignments []int) []struct {
	row   int
	cards []CardOpts
} {
	if len(cards) == 0 {
		return nil
	}

	// Determine the total number of distinct rows.
	maxRow := 0
	for _, r := range assignments {
		if r > maxRow {
			maxRow = r
		}
	}

	// Group cards by row in a slice indexed by (row-1).
	groups := make([][]CardOpts, maxRow)
	for i, c := range cards {
		r := assignments[i]
		groups[r-1] = append(groups[r-1], c)
	}

	result := make([]struct {
		row   int
		cards []CardOpts
	}, 0, maxRow)
	for i, g := range groups {
		if g != nil {
			result = append(result, struct {
				row   int
				cards []CardOpts
			}{row: i + 1, cards: g})
		}
	}
	return result
}

// Grid returns a [view.Node] rendering the balanced card grid.
//
// The outer container is a [view.Section] with tag div and class
// "balancedcardgrid" (plus any BalancedCardGridOpts.Class suffix). Its first
// child is always a [view.RawHTML] node carrying a scoped <style> block (so
// consumers do not need an external stylesheet). Each row is a [view.Section]
// with tag div and class "balancedcardgrid-row balancedcardgrid-row--N"
// (N = 1-indexed row number). Each card wrapper is a [view.Section] with tag
// div, class "balancedcardgrid-card" (plus any CardOpts.Class suffix), and a
// data-row="N" attribute carrying the row number.
//
// The emitted <style> block provides a hover-lift transition on
// .balancedcardgrid-card, suppressed under prefers-reduced-motion: reduce and
// suppressed headlessly when the outer container carries the "no-anim" class
// (set via BalancedCardGridOpts.Class: "no-anim"). The block also contains a
// @media (max-width: view.MobileCollapseMaxWidth) rule that sets
// flex-direction: column on .balancedcardgrid-row, collapsing the multi-column
// desktop layout to a single-column stack on mobile (closes #1147).
//
// An empty Cards slice returns an outer container with only the <style> child.
func Grid(opts BalancedCardGridOpts) view.Node {
	n := len(opts.Cards)
	assignments := RowAssignments(n)
	rowGroups := buildRows(opts.Cards, assignments)

	children := make([]view.Node, 0, len(rowGroups)+1)
	children = append(children, view.RawHTML{HTML: scopedCSS()})

	for _, rg := range rowGroups {
		cardNodes := make([]view.Node, 0, len(rg.cards))
		for _, c := range rg.cards {
			var cardChildren []view.Node
			if c.Content != nil {
				cardChildren = []view.Node{c.Content}
			}
			cardNodes = append(cardNodes, view.Section{
				Tag:   view.SectionDiv,
				Class: cardClass(c.Class),
				Attrs: map[string]string{
					"data-row": fmt.Sprintf("%d", rg.row),
				},
				Children: cardChildren,
			})
		}
		children = append(children, view.Section{
			Tag:      view.SectionDiv,
			Class:    rowClass(rg.row),
			Children: cardNodes,
		})
	}

	return view.Section{
		Tag:      view.SectionDiv,
		Class:    outerClass(opts.Class),
		Children: children,
	}
}

// scopedCSS returns the inline <style> block for .balancedcardgrid-card
// elements. All selectors are namespaced to the balancedcardgrid- prefix.
// The block covers:
//
//   - hover-lift transition on .balancedcardgrid-card (translateY -4px, box-shadow)
//   - @media (prefers-reduced-motion: reduce) suppresses the transition for
//     users who have requested reduced motion at the OS level
//   - .no-anim .balancedcardgrid-card and .no-anim.balancedcardgrid-card
//     suppress the transition headlessly when the outer container carries the
//     "no-anim" class — no JavaScript required (mirrors bentogrid's contract)
//   - @media (max-width: view.MobileCollapseMaxWidth): sets flex-direction:column
//     on .balancedcardgrid-row, collapsing the multi-column desktop layout to a
//     single-column stack on mobile (closes #1147; breakpoint from canonical
//     view.MobileCollapseMaxWidth — TestNoHandTyped767_98InEmissionCode gate).
func scopedCSS() string {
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
		"/* Mobile collapse at ≤" + view.MobileCollapseMaxWidth + ": stack rows vertically (closes #1147). */\n" +
		"@media (max-width: " + view.MobileCollapseMaxWidth + ") {\n" +
		"  .balancedcardgrid-row {\n" +
		"    flex-direction: column;\n" +
		"  }\n" +
		"}\n" +
		"</style>"
}
