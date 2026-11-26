// Package detailpage provides a reusable content-detail page composition
// that any Hexago content type (services, solutions, case studies, blog
// posts, docs) can fill by slots. The composition follows the
// hero → prose → figure → engagement → cta skeleton common to content
// detail pages.
//
// # Heading level (TitleAs) and composition safety (WCAG 1.3.1)
//
// The zero value of [DetailPageOpts.TitleAs] defaults to 2, not 1, so
// that embedding a detailpage inside a page shell that already supplies
// an <h1> (the common case — a substrate-rendered document, the preview
// gallery, or any multi-section page) produces a valid heading outline
// with at most one <h1>. Callers building a standalone detail page
// where the detail title IS the document's sole primary heading must
// opt in explicitly with TitleAs: 1. This mirrors the
// [github.com/inxpired/hexago-runtime/view/sectionhero.SectionHeroOpts]
// TitleAs precedent (issue #1014); the detailpage gap was issue #1110.
//
// # Section landmark labeling (WCAG 1.3.1)
//
// The optional engagement slot self-emits a <section> landmark. A
// <section> is exposed as a "region" landmark by assistive technology
// ONLY when it has an accessible name; without one it is a generic
// container invisible to landmark navigation. detailpage gives the
// engagement <section> an accessible name via aria-label set to the
// SectionOpts.Heading text, so it is a navigable, distinctly-named
// region even when several detailpages are composed into one document.
// (aria-label rather than aria-labelledby because a detailpage may be
// composed many times per document — a static heading id would produce
// duplicate-id defects; an aria-label carrying the heading is an
// equivalent, collision-free accessible name.) The sibling-sink gap
// this closed was issue #1111.
//
// Anatomy:
//
//	<header class="detail-hero">
//	  <div class="detail-hero-text">
//	    (eyebrow + title hN + lede + optional facts strip + action buttons)
//	  </div>
//	  <div class="detail-hero-media">
//	    (imagefade-masked hero image; collapses to in-flow 16/9 on mobile)
//	  </div>
//	</header>
//	<div class="detail-prose">
//	  (rich-text body slot)
//	</div>
//	[<div class="detail-figure">]    (optional)
//	  (<img> + optional figcaption)
//	[</div>]
//	[<section class="detail-engagement">]  (optional)
//	  (<header class="detail-section-head"> h2 + lede </header>)
//	  (section content)
//	[</section>]
//	<aside class="detail-cta">
//	  (h2 + paragraph + buttons)
//	</aside>
//
// Optional slots (Figure and Engagement) are nil-safe: when the
// corresponding pointer is nil the slot is omitted entirely from the
// output.
//
// The hero media delegates the masked-image rendering to
// [github.com/inxpired/hexago-runtime/view/imagefade.ImageFade] —
// callers do not need to configure the mask manually. HeroImage is the
// image src URL; pass an empty string to omit the hero media entirely.
//
// All emitted class names carry the "detail-" prefix to avoid leaking
// generic names into the consuming project's CSS namespace.
//
// Build IR via [github.com/inxpired/hexago-runtime/view] node types
// only — no raw-HTML string concatenation. See the package-level
// constants for the stable CSS class names each slot emits.
//
// Usage:
//
//	node := detailpage.Page(detailpage.DetailPageOpts{
//	    Eyebrow:      "Case Study",
//	    Title:        "How Acme cut delivery time by 40%",
//	    Lede:         "A six-week engagement that reshaped their order pipeline.",
//	    HeroImage:    "/img/acme-hero.webp",
//	    HeroImageAlt: "Photo of the Acme warehouse floor", // distinct from Title
//	    Facts: []detailpage.Fact{
//	        {Label: "Industry", Value: "Logistics"},
//	        {Label: "Duration", Value: "6 weeks"},
//	    },
//	    Actions: []detailpage.ActionButton{
//	        {Label: "Get in touch", Href: "/contact"},
//	    },
//	    Body: richtext.Render(markdownSource),
//	    Figure: &detailpage.FigureOpts{
//	        Src:     "/img/acme-diagram.webp",
//	        Alt:     "Order-pipeline before/after diagram",
//	        Caption: "Throughput delta across a 30-day window.",
//	    },
//	    Engagement: &detailpage.SectionOpts{
//	        Heading: "Related services",
//	        Lede:    "Other ways we can help.",
//	        Content: view.Section{...},
//	    },
//	    CTA: detailpage.CTAOpts{
//	        Heading: "Ready to get started?",
//	        Body:    "Let's talk about your project.",
//	        Primary: detailpage.ActionButton{Label: "Book a call", Href: "/contact"},
//	        Secondary: &detailpage.ActionButton{Label: "View all work", Href: "/work"},
//	    },
//	    Meta: view.PageMeta{
//	        Description: "Case study: Acme logistics delivery-time reduction.",
//	        OGImage:     "/img/acme-og.webp",
//	    },
//	})
//
// To wire the SEO/OG metadata into the enclosing page document, pass
// [ExtractPageMeta] to view.Page.Meta — Page() returns a body Section
// and cannot emit <head> tags directly:
//
//	body := detailpage.Page(opts)
//	pg := view.Page{
//	    Title: opts.Title,
//	    Body:  []view.Node{body},
//	    Meta:  detailpage.ExtractPageMeta(opts),
//	}
package detailpage

import (
	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/imagefade"
)

// normalizedTitleAs returns a heading level in [1,6], defaulting to 2
// (h2) for the zero value and out-of-range values. The default is 2,
// not 1, to make composition safe: embedding a detailpage in a page
// shell that already supplies an <h1> produces a valid heading outline
// (at most one <h1>) without any configuration. Callers building a
// standalone detail page set TitleAs: 1 explicitly. See issue #1110.
func normalizedTitleAs(level int) int {
	if level >= 1 && level <= 6 {
		return level
	}
	return 2
}

// Fact is a key/value pair rendered as one cell in the facts strip
// inside the hero text column. The strip is a horizontal row of
// (Label, Value) pairs — a case-study style "metrics at a glance"
// display.
//
// Both Label and Value are plain text; the renderer HTML-escapes them.
// When Facts is empty (nil or zero-length slice) the strip is omitted.
type Fact struct {
	// Label is the metric name (e.g. "Industry", "Duration", "Team size").
	Label string
	// Value is the metric reading (e.g. "Logistics", "6 weeks", "12").
	Value string
}

// ActionButton is a labelled anchor rendered as a primary CTA button
// inside the hero text column or the closing CTA block.
//
// Label is the visible button text; Href is the destination URL.
// Both are HTML-escaped by the renderer. An empty Href renders a
// button with an empty href — the caller should validate that Href
// is non-empty before constructing an ActionButton.
type ActionButton struct {
	// Label is the visible button text.
	Label string
	// Href is the destination URL the button navigates to.
	Href string
}

// FigureOpts configures the optional mid-page figure slot. When the
// Figure pointer on DetailPageOpts is nil this slot is omitted.
//
// Src is the image URL; Alt is the accessibility alternative text (pass
// alt="" for a purely decorative figure). Caption, when non-empty, is
// rendered as a <figcaption> below the image.
type FigureOpts struct {
	// Src is the URL of the figure image.
	Src string
	// Alt is the accessibility alternative text for the figure image.
	Alt string
	// Caption, when non-empty, renders as a <figcaption> below the image.
	Caption string
}

// SectionOpts configures the optional engagement section. When the
// Engagement pointer on DetailPageOpts is nil this slot is omitted.
//
// Heading and Lede are the section-head anatomy: the heading is
// rendered as an <h2> inside the section header; Lede is an optional
// short paragraph below the heading. Content is the arbitrary body of
// the section — any view.Node is accepted.
type SectionOpts struct {
	// Heading is the <h2> text for the section header.
	Heading string
	// Lede is a short paragraph below the heading. Omitted when empty.
	Lede string
	// Content is the body of the engagement section.
	Content view.Node
}

// CTAOpts configures the closing call-to-action block that every detail
// page renders at the bottom.
//
// Heading is the <h2> text; Body is a short paragraph; Primary is the
// mandatory primary action button; Secondary, when non-nil, adds a
// secondary ghost-style button alongside Primary.
type CTAOpts struct {
	// Heading is the <h2> text of the CTA block.
	Heading string
	// Body is the short paragraph below the heading.
	Body string
	// Primary is the mandatory primary action button.
	Primary ActionButton
	// Secondary, when non-nil, adds a secondary button alongside Primary.
	Secondary *ActionButton
}

// DetailPageOpts configures the full content-detail page composition.
// Every field maps to one anatomical slot; optional slots (Figure,
// Engagement) are nil-safe pointers.
type DetailPageOpts struct {
	// Eyebrow is a short category label rendered above the hero title
	// in accent-strong color. Omitted when empty.
	Eyebrow string

	// Title is the main page heading rendered as an <hN> element where
	// N is controlled by TitleAs (default 2 for composition safety).
	Title string

	// TitleAs selects the detail-title heading level: 2 (default, zero
	// value) renders <h2>, which is correct when the detailpage is
	// embedded inside a page shell that already supplies an <h1>. Set
	// TitleAs: 1 explicitly when this detail title IS the document's
	// sole primary heading (a standalone detail page). Values outside
	// [1,6] fall back to 2 silently so a misconfigured call site never
	// produces invalid HTML. See the package doc and issue #1110.
	TitleAs int

	// Lede is the sub-heading paragraph below the title.
	Lede string

	// HeroImage is the URL of the hero image passed to imagefade.ImageFade.
	// When empty the hero media column is omitted.
	HeroImage string

	// HeroImageAlt is the accessibility alternative text for the hero
	// image. When empty, the page Title is used as the alt text (backward-
	// compatible default). Pass HeroImageAlt: "" only when HeroImage is
	// also empty (i.e. no media column). To mark a decorative hero photo
	// as presentational and suppress the redundant alt (WCAG 1.1.1), set
	// HeroImageAlt to a single space (" ") — the renderer will emit
	// alt=" " which screen readers treat as decorative. Most callers
	// supplying an informative hero should set a short description distinct
	// from the page title (e.g. "Photo of the Acme warehouse floor").
	// Compare [FigureOpts.Alt] which follows the same contract.
	HeroImageAlt string

	// Facts is the optional key/value strip below the lede. Omitted
	// (the strip element is not emitted) when nil or empty.
	Facts []Fact

	// Actions are the CTA buttons in the hero text column, rendered
	// after the facts strip (or after the lede when Facts is empty).
	Actions []ActionButton

	// Body is the rendered rich-text content (e.g. from richtext).
	// It is placed directly inside the detail-prose block.
	Body view.Node

	// Figure, when non-nil, renders the optional mid-page wide figure
	// with caption.
	Figure *FigureOpts

	// Engagement, when non-nil, renders the optional titled, hairline-
	// bordered engagement section.
	Engagement *SectionOpts

	// CTA configures the mandatory closing call-to-action block.
	CTA CTAOpts

	// Meta carries OG / JSON-LD / SEO metadata for the page. The zero
	// value produces no extra metadata.
	//
	// IMPORTANT: Page() returns a view.Section (body content only) — it
	// structurally cannot emit <head> tags. Meta is NOT consumed inside
	// Page(); it must be wired to the enclosing view.Page explicitly:
	//
	//	body := detailpage.Page(opts)
	//	pg := view.Page{
	//	    Title: opts.Title,
	//	    Body:  []view.Node{body},
	//	    Meta:  detailpage.ExtractPageMeta(opts),
	//	}
	//
	// Use [ExtractPageMeta] to obtain a *view.PageMeta pointer suitable
	// for view.Page.Meta. When Meta is the zero value, ExtractPageMeta
	// returns nil (back-compat with callers that never set Meta).
	Meta view.PageMeta
}

// ExtractPageMeta returns a *view.PageMeta pointer from opts.Meta so
// callers can wire it to view.Page.Meta. When opts.Meta is the zero
// value (all fields empty / false, including NoIndex and NoFollow) nil
// is returned, which is the back-compat no-op that tells the renderer
// to skip PageMeta-derived head tags.
//
// Usage pattern:
//
//	body := detailpage.Page(opts)
//	pg := view.Page{
//	    Title: opts.Title,
//	    Body:  []view.Node{body},
//	    Meta:  detailpage.ExtractPageMeta(opts),
//	}
//
// Page() cannot emit <head> tags because it returns a view.Section
// (body content only). ExtractPageMeta is the bridge between the
// detailpage slot-filling API and the renderer's head-assembly path.
func ExtractPageMeta(opts DetailPageOpts) *view.PageMeta {
	m := opts.Meta
	if m.Viewport == "" && m.Title == "" && m.Description == "" &&
		m.Canonical == "" && m.OGURL == "" && m.OGImage == "" &&
		m.OGType == "" && !m.NoIndex && !m.NoFollow && m.JSONLD == nil {
		return nil
	}
	return &m
}

// Page composes a full content-detail page from opts and returns it as
// a view.Node (backed by view.Section). The returned node is
// ready to embed in a view.Page.Body slice or a view.Fragment.Children
// slice.
//
// The hero media column composes [imagefade.ImageFade] for the masked
// hero image. Callers that do not supply a HeroImage get the hero text
// column only (no media column is emitted).
//
// Optional slots (Figure, Engagement) are guarded by nil checks so
// callers can omit them without special-casing.
//
// Note: opts.Meta is NOT consumed by Page() — use [ExtractPageMeta]
// to wire the SEO/OG metadata to the enclosing view.Page.Meta field.
func Page(opts DetailPageOpts) view.Node {
	var sections []view.Node

	// --- hero ---
	sections = append(sections, buildHero(opts))

	// --- prose ---
	if opts.Body != nil {
		sections = append(sections, view.Section{
			Tag:      view.SectionDiv,
			Class:    "detail-prose",
			Children: []view.Node{opts.Body},
		})
	}

	// --- figure (optional) ---
	if opts.Figure != nil {
		sections = append(sections, buildFigure(opts.Figure))
	}

	// --- engagement (optional) ---
	if opts.Engagement != nil {
		sections = append(sections, buildEngagement(opts.Engagement))
	}

	// --- cta ---
	sections = append(sections, buildCTA(opts.CTA))

	return view.Section{
		Tag:      view.SectionDiv,
		Class:    "detail-page",
		Children: sections,
	}
}

// buildHero constructs the header.detail-hero node. The two-column
// layout is: hero text column on the LEFT, hero media column on the
// RIGHT. imagefade.SideLeft is used for the media column, which
// generates a "to right" CSS gradient — the image fades from its left
// edge rightward, dissolving into the text column at the left boundary
// of the media column. This produces a seamless blend with no hard
// border between the image and the body background.
//
// The alt text for the hero image is resolved from opts.HeroImageAlt
// (when non-empty) or opts.Title as a backward-compatible fallback.
// Callers should set HeroImageAlt to a description distinct from the
// page heading; pass a space (" ") to mark a decorative hero as
// presentational (WCAG 1.1.1, issue #2862).
func buildHero(opts DetailPageOpts) view.Node {
	var heroChildren []view.Node

	// Hero text column.
	heroChildren = append(heroChildren, buildHeroText(opts))

	// Hero media column — only when HeroImage is provided.
	if opts.HeroImage != "" {
		// heroAlt resolves the alt text for the hero image. When
		// HeroImageAlt is set by the caller it is used as-is (the caller
		// may pass a distinct description or a space for decorative intent
		// per WCAG 1.1.1). When HeroImageAlt is empty (the zero value) the
		// page Title is used as a reasonable fallback for backward compat.
		heroAlt := opts.HeroImageAlt
		if heroAlt == "" {
			heroAlt = opts.Title
		}
		media := imagefade.ImageFade(opts.HeroImage, heroAlt, imagefade.ImageFadeOpts{
			Side:    imagefade.SideLeft,
			StopAt:  "60%",
			Picture: true,
		})
		heroChildren = append(heroChildren, view.Section{
			Tag:      view.SectionDiv,
			Class:    "detail-hero-media",
			Children: []view.Node{media},
		})
	}

	return view.Section{
		Tag:      view.SectionHeader,
		Class:    "detail-hero",
		Children: heroChildren,
	}
}

// buildHeroText constructs the div.detail-hero-text node: eyebrow →
// title (hN, level = normalized TitleAs) → lede → facts strip →
// action buttons.
func buildHeroText(opts DetailPageOpts) view.Node {
	var children []view.Node

	// Eyebrow.
	if opts.Eyebrow != "" {
		children = append(children, view.Paragraph{
			Class:    "detail-eyebrow",
			Children: []view.Node{view.Text{Value: opts.Eyebrow}},
		})
	}

	// Title heading. Level is TitleAs, normalized to [1,6] with a
	// composition-safe default of 2 (issue #1110) so a detailpage
	// embedded under a page-shell <h1> does not produce a second h1.
	children = append(children, view.Heading{
		Level: normalizedTitleAs(opts.TitleAs),
		Text:  opts.Title,
		Class: "detail-title",
	})

	// Lede.
	if opts.Lede != "" {
		children = append(children, view.Paragraph{
			Class:    "detail-lede",
			Children: []view.Node{view.Text{Value: opts.Lede}},
		})
	}

	// Facts strip.
	if len(opts.Facts) > 0 {
		children = append(children, buildFacts(opts.Facts))
	}

	// Action buttons.
	if len(opts.Actions) > 0 {
		children = append(children, buildActions(opts.Actions))
	}

	return view.Section{
		Tag:      view.SectionDiv,
		Class:    "detail-hero-text",
		Children: children,
	}
}

// buildFacts constructs the div.detail-facts node: a horizontal strip
// of (Label, Value) cells. Each fact renders as a small dl-shaped div
// carrying a dt (label) and a dd (value).
func buildFacts(facts []Fact) view.Node {
	var cells []view.Node
	for _, f := range facts {
		cells = append(cells, view.Section{
			Tag:   view.SectionDiv,
			Class: "detail-fact",
			Children: []view.Node{
				view.Paragraph{
					Class:    "detail-fact-label",
					Children: []view.Node{view.Text{Value: f.Label}},
				},
				view.Paragraph{
					Class:    "detail-fact-value",
					Children: []view.Node{view.Text{Value: f.Value}},
				},
			},
		})
	}
	return view.Section{
		Tag:      view.SectionDiv,
		Class:    "detail-facts",
		Children: cells,
	}
}

// buildActions constructs the div.detail-actions node: a row of anchor
// buttons. Each ActionButton becomes a view.Link with class
// "detail-action".
func buildActions(actions []ActionButton) view.Node {
	var links []view.Node
	for _, a := range actions {
		links = append(links, view.Link{
			Href:  a.Href,
			Label: a.Label,
			Class: "detail-action",
		})
	}
	return view.Section{
		Tag:      view.SectionDiv,
		Class:    "detail-actions",
		Children: links,
	}
}

// buildFigure constructs the div.detail-figure node: a wide mid-page
// figure carrying an image and an optional caption.
func buildFigure(f *FigureOpts) view.Node {
	var children []view.Node

	children = append(children, view.Image{
		Src:     f.Src,
		Alt:     f.Alt,
		Loading: "lazy",
		Class:   "detail-figure-img",
	})

	if f.Caption != "" {
		children = append(children, view.Section{
			Tag:      view.SectionFigcaption,
			Class:    "detail-figure-caption",
			Children: []view.Node{view.Text{Value: f.Caption}},
		})
	}

	return view.Section{
		Tag:      view.SectionFigure,
		Class:    "detail-figure",
		Children: children,
	}
}

// buildEngagement constructs the section.detail-engagement node: a
// titled, hairline-bordered section with an optional lede paragraph and
// arbitrary content. The self-emitted <section> carries aria-label set
// to the heading text so it is exposed as a named region landmark
// (WCAG 1.3.1, issue #1111).
func buildEngagement(s *SectionOpts) view.Node {
	// Section head: heading + optional lede.
	var headChildren []view.Node
	headChildren = append(headChildren, view.Heading{
		Level: 2,
		Text:  s.Heading,
		Class: "detail-section-heading",
	})
	if s.Lede != "" {
		headChildren = append(headChildren, view.Paragraph{
			Class:    "detail-section-lede",
			Children: []view.Node{view.Text{Value: s.Lede}},
		})
	}

	sectionChildren := []view.Node{
		view.Section{
			Tag:      view.SectionHeader,
			Class:    "detail-section-head",
			Children: headChildren,
		},
	}
	if s.Content != nil {
		sectionChildren = append(sectionChildren, s.Content)
	}

	// aria-label gives the self-emitted <section> an accessible name so
	// it is exposed as a navigable region landmark (WCAG 1.3.1, #1111).
	// Use the Heading text; when empty, no label is emitted (an unnamed
	// region beats a blank-named one).
	var attrs map[string]string
	if s.Heading != "" {
		attrs = map[string]string{"aria-label": s.Heading}
	}

	return view.Section{
		Tag:      view.SectionSection,
		Class:    "detail-engagement",
		Attrs:    attrs,
		Children: sectionChildren,
	}
}

// buildCTA constructs the aside.detail-cta node: a closing
// call-to-action block with heading, body paragraph, and one or two
// action buttons.
func buildCTA(c CTAOpts) view.Node {
	var children []view.Node

	children = append(children, view.Heading{
		Level: 2,
		Text:  c.Heading,
		Class: "detail-cta-heading",
	})

	if c.Body != "" {
		children = append(children, view.Paragraph{
			Class:    "detail-cta-body",
			Children: []view.Node{view.Text{Value: c.Body}},
		})
	}

	// Button row.
	var buttons []view.Node
	buttons = append(buttons, view.Link{
		Href:  c.Primary.Href,
		Label: c.Primary.Label,
		Class: "detail-cta-primary",
	})
	if c.Secondary != nil {
		buttons = append(buttons, view.Link{
			Href:  c.Secondary.Href,
			Label: c.Secondary.Label,
			Class: "detail-cta-secondary",
		})
	}

	children = append(children, view.Section{
		Tag:      view.SectionDiv,
		Class:    "detail-cta-actions",
		Children: buttons,
	})

	return view.Section{
		Tag:      view.SectionAside,
		Class:    "detail-cta",
		Children: children,
	}
}
