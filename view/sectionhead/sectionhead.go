// Package sectionhead provides the shared band-head and band-foot anatomy
// used by content-band sections (featured work, services, solutions, etc.)
// on marketing home pages.
//
// Anatomy:
//
//   - Band head: vertical stack of optional eyebrow paragraph → display
//     heading → short accent separator. The separator is expressed as a
//     scoped CSS class so it targets the heading's ::after pseudo-element.
//   - Band foot: a single ghost-styled call-to-action Link aligned to the
//     same horizontal side as the head.
//
// Side alignment controls which edge the accent separator anchors to
// (separator follows the text edge: left-aligned text gets a
// left-hanging separator; right-aligned text gets a right-hanging one).
//
// Build IR via [github.com/inxpired/hexago-runtime/view] node types
// only — no raw-HTML string concatenation. Scoped class names use the
// "sectionhead-" prefix to avoid leaking generic names into the
// consuming project's CSS namespace.
package sectionhead

import (
	"fmt"

	"github.com/inxpired/hexago-runtime/view"
)

// BandHeadOpts configures the content and alignment of a band head.
//
// Zero-value defaults:
//   - Side defaults to "left" (left-aligned text, left-anchored separator).
//   - TitleAs defaults to 2 (renders as an <h2> element).
//
// Eyebrow is optional — when empty the eyebrow paragraph is omitted and
// the heading sits at the top of the band head slot. Title is the
// display heading; empty Title still renders the separator slot (useful
// when the caller supplies only an eyebrow + separator as a divider).
type BandHeadOpts struct {
	// Eyebrow is a short label rendered above the display title in the
	// accent-strong color. Omitted when empty.
	Eyebrow string

	// Title is the display heading text. Rendered as an <hN> element
	// where N is controlled by TitleAs.
	Title string

	// Side controls the horizontal alignment of the block and the
	// anchor edge of the accent separator. "left" (default, zero value)
	// aligns text left and hangs the separator left; "right" aligns
	// text right and hangs the separator right.
	Side string

	// TitleAs selects the heading level: 2 (default) renders <h2>,
	// 3 renders <h3>. Values outside [2,6] fall back to 2 silently
	// so a misconfigured call site doesn't produce invalid HTML.
	TitleAs int
}

// BandFootOpts configures the content and alignment of a band foot.
//
// Zero-value defaults mirror BandHeadOpts: Side defaults to "left".
type BandFootOpts struct {
	// Label is the visible text of the ghost CTA link.
	Label string

	// Href is the destination of the ghost CTA link.
	Href string

	// Side controls the horizontal alignment of the CTA. "left"
	// (default, zero value) aligns left; "right" aligns right.
	// Should match the BandHeadOpts.Side used for the same section
	// so the head and foot appear visually balanced.
	Side string
}

// normalizedSide returns "left" or "right", defaulting to "left" for
// any unrecognized value. This is the single point of Side normalization
// used by both BandHead and BandFoot.
func normalizedSide(side string) string {
	if side == "right" {
		return "right"
	}
	return "left"
}

// normalizedTitleAs returns a heading level in [2,6], defaulting to 2.
func normalizedTitleAs(level int) int {
	if level >= 2 && level <= 6 {
		return level
	}
	return 2
}

// BandHead returns a [view.Node] rendering the three-part band-head
// anatomy: optional eyebrow → display heading → accent separator.
//
// The returned node is a [view.Section] with tag div and class
// "sectionhead-head sectionhead-head--{side}" carrying:
//
//   - When Eyebrow is non-empty: a [view.Paragraph] with class
//     "sectionhead-eyebrow" containing a [view.Text].
//   - A [view.Heading] at level TitleAs (default 2) with class
//     "sectionhead-title sectionhead-title--{side}".
//
// The accent separator is a CSS ::after pseudo-element scoped to
// "sectionhead-title--{side}". Consumers must load the matching CSS
// (or inline equivalent) to see the separator. The class name is
// intentionally namespaced so it does not collide with generic
// application class names.
func BandHead(opts BandHeadOpts) view.Node {
	side := normalizedSide(opts.Side)
	level := normalizedTitleAs(opts.TitleAs)

	titleClass := fmt.Sprintf("sectionhead-title sectionhead-title--%s", side)

	var children []view.Node

	if opts.Eyebrow != "" {
		children = append(children, view.Paragraph{
			Class:    "sectionhead-eyebrow",
			Children: []view.Node{view.Text{Value: opts.Eyebrow}},
		})
	}

	children = append(children, view.Heading{
		Level: level,
		Text:  opts.Title,
		Class: titleClass,
	})

	return view.Section{
		Tag:      view.SectionDiv,
		Class:    fmt.Sprintf("sectionhead-head sectionhead-head--%s", side),
		Children: children,
	}
}

// BandFoot returns a [view.Node] rendering the band-foot anatomy: a
// single ghost-styled CTA [view.Link] aligned to the configured side.
//
// The returned node is a [view.Section] with tag div and class
// "sectionhead-foot sectionhead-foot--{side}" containing a [view.Link]
// with class "sectionhead-cta sectionhead-cta--ghost". The ghost CTA
// styling (transparent background, accent border) is the consumer's
// CSS responsibility — the class names are scoped to the sectionhead
// namespace so they do not collide with other CTA styles.
//
// When Label is empty the link text is blank (renders an empty anchor);
// when Href is empty the link renders with an empty href. Neither
// condition is treated as an error — callers drive content from data
// that may be partially populated.
func BandFoot(opts BandFootOpts) view.Node {
	side := normalizedSide(opts.Side)

	return view.Section{
		Tag:   view.SectionDiv,
		Class: fmt.Sprintf("sectionhead-foot sectionhead-foot--%s", side),
		Children: []view.Node{
			view.Link{
				Href:  opts.Href,
				Label: opts.Label,
				Class: "sectionhead-cta sectionhead-cta--ghost",
			},
		},
	}
}
