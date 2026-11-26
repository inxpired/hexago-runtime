package detailpage_test

import (
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/detailpage"
	"github.com/inxpired/hexago-runtime/view/imagefade"
)

// asSection asserts that n is a view.Section and returns it, failing the
// test loudly if the type assertion fails.
func asSection(t *testing.T, n view.Node) view.Section {
	t.Helper()
	s, ok := n.(view.Section)
	if !ok {
		t.Fatalf("expected view.Section, got %T", n)
	}
	return s
}

// findSection returns the first view.Section child with the given class
// substring, or fails the test.
func findSection(t *testing.T, nodes []view.Node, classSubstr string) view.Section {
	t.Helper()
	for _, n := range nodes {
		if s, ok := n.(view.Section); ok && strings.Contains(s.Class, classSubstr) {
			return s
		}
	}
	t.Fatalf("no view.Section with class %q among %d nodes", classSubstr, len(nodes))
	return view.Section{}
}

// findHeading returns the first view.Heading in nodes, failing the test
// if none is found.
func findHeading(t *testing.T, nodes []view.Node) view.Heading {
	t.Helper()
	for _, n := range nodes {
		if h, ok := n.(view.Heading); ok {
			return h
		}
	}
	t.Fatalf("no view.Heading found among %d nodes", len(nodes))
	return view.Heading{}
}

// findParagraph returns the first view.Paragraph in nodes with the given
// class substring, failing if none is found.
func findParagraph(t *testing.T, nodes []view.Node, classSubstr string) view.Paragraph {
	t.Helper()
	for _, n := range nodes {
		if p, ok := n.(view.Paragraph); ok && strings.Contains(p.Class, classSubstr) {
			return p
		}
	}
	t.Fatalf("no view.Paragraph with class %q among %d nodes", classSubstr, len(nodes))
	return view.Paragraph{}
}

// paragraphText extracts the concatenated Text values from a Paragraph's
// children.
func paragraphText(p view.Paragraph) string {
	var b strings.Builder
	for _, n := range p.Children {
		if txt, ok := n.(view.Text); ok {
			b.WriteString(txt.Value)
		}
	}
	return b.String()
}

// rawHTML extracts the HTML string from a view.RawHTML node. The helper
// also accepts view.Section and searches its first child RawHTML — used
// to inspect the imagefade node inside the hero media column.
func firstRawHTMLIn(nodes []view.Node) (string, bool) {
	for _, n := range nodes {
		if r, ok := n.(view.RawHTML); ok {
			return r.HTML, true
		}
		if s, ok := n.(view.Section); ok {
			if html, found := firstRawHTMLIn(s.Children); found {
				return html, true
			}
		}
	}
	return "", false
}

// minimalOpts returns a DetailPageOpts with the required fields filled
// and all optional slots nil/empty — the smallest valid call.
func minimalOpts() detailpage.DetailPageOpts {
	return detailpage.DetailPageOpts{
		Title:     "Service Detail",
		HeroImage: "/img/hero.webp",
		Body:      view.RawHTML{HTML: "<p>Body content.</p>"},
		CTA: detailpage.CTAOpts{
			Heading: "Start now",
			Primary: detailpage.ActionButton{Label: "Contact", Href: "/contact"},
		},
	}
}

// fullOpts returns a DetailPageOpts with all slots populated.
func fullOpts() detailpage.DetailPageOpts {
	return detailpage.DetailPageOpts{
		Eyebrow:   "Case Study",
		Title:     "Acme Logistics",
		Lede:      "How Acme cut delivery time by 40%.",
		HeroImage: "/img/acme-hero.webp",
		Facts: []detailpage.Fact{
			{Label: "Industry", Value: "Logistics"},
			{Label: "Duration", Value: "6 weeks"},
		},
		Actions: []detailpage.ActionButton{
			{Label: "Get in touch", Href: "/contact"},
			{Label: "View all work", Href: "/work"},
		},
		Body: view.RawHTML{HTML: "<p>Rich text body.</p>"},
		Figure: &detailpage.FigureOpts{
			Src:     "/img/diagram.webp",
			Alt:     "Pipeline diagram",
			Caption: "Throughput delta over 30 days.",
		},
		Engagement: &detailpage.SectionOpts{
			Heading: "Related services",
			Lede:    "Other ways we can help.",
			Content: view.Section{Tag: view.SectionDiv, Class: "engagement-content"},
		},
		CTA: detailpage.CTAOpts{
			Heading:   "Ready to start?",
			Body:      "Let's talk about your project.",
			Primary:   detailpage.ActionButton{Label: "Book a call", Href: "/contact"},
			Secondary: &detailpage.ActionButton{Label: "See our work", Href: "/work"},
		},
		Meta: view.PageMeta{
			Description: "Acme case study.",
			OGImage:     "/img/acme-og.webp",
		},
	}
}

// --- root structure ---

// TestPage_ReturnsSection verifies that Page returns a view.Section
// (not a RawHTML or any other Node type).
func TestPage_ReturnsSection(t *testing.T) {
	n := detailpage.Page(minimalOpts())
	if _, ok := n.(view.Section); !ok {
		t.Fatalf("Page returned %T, want view.Section", n)
	}
}

// TestPage_RootClass verifies that the outer wrapper carries the
// "detail-page" CSS class.
func TestPage_RootClass(t *testing.T) {
	s := asSection(t, detailpage.Page(minimalOpts()))
	if !strings.Contains(s.Class, "detail-page") {
		t.Errorf("root class = %q, want to contain detail-page", s.Class)
	}
}

// TestPage_HeroPresent verifies that the hero section is always emitted.
func TestPage_HeroPresent(t *testing.T) {
	s := asSection(t, detailpage.Page(minimalOpts()))
	_ = findSection(t, s.Children, "detail-hero")
}

// TestPage_CTAPresent verifies that the CTA aside is always emitted.
func TestPage_CTAPresent(t *testing.T) {
	s := asSection(t, detailpage.Page(minimalOpts()))
	_ = findSection(t, s.Children, "detail-cta")
}

// --- all slots present ---

// TestPage_AllSlots verifies that when all optional slots are provided
// (Figure, Engagement) they are all rendered.
func TestPage_AllSlots(t *testing.T) {
	s := asSection(t, detailpage.Page(fullOpts()))

	_ = findSection(t, s.Children, "detail-hero")
	_ = findSection(t, s.Children, "detail-prose")
	_ = findSection(t, s.Children, "detail-figure")
	_ = findSection(t, s.Children, "detail-engagement")
	_ = findSection(t, s.Children, "detail-cta")
}

// --- optional slots nil ---

// TestPage_NilFigureOmitted verifies that a nil Figure pointer produces
// no detail-figure section.
func TestPage_NilFigureOmitted(t *testing.T) {
	opts := fullOpts()
	opts.Figure = nil
	s := asSection(t, detailpage.Page(opts))
	for _, n := range s.Children {
		if sec, ok := n.(view.Section); ok && strings.Contains(sec.Class, "detail-figure") {
			t.Errorf("nil Figure should omit detail-figure section; got class %q", sec.Class)
		}
	}
}

// TestPage_NilEngagementOmitted verifies that a nil Engagement pointer
// produces no detail-engagement section.
func TestPage_NilEngagementOmitted(t *testing.T) {
	opts := fullOpts()
	opts.Engagement = nil
	s := asSection(t, detailpage.Page(opts))
	for _, n := range s.Children {
		if sec, ok := n.(view.Section); ok && strings.Contains(sec.Class, "detail-engagement") {
			t.Errorf("nil Engagement should omit detail-engagement section; got class %q", sec.Class)
		}
	}
}

// TestPage_NilBodyOmitted verifies that a nil Body produces no
// detail-prose section.
func TestPage_NilBodyOmitted(t *testing.T) {
	opts := minimalOpts()
	opts.Body = nil
	s := asSection(t, detailpage.Page(opts))
	for _, n := range s.Children {
		if sec, ok := n.(view.Section); ok && strings.Contains(sec.Class, "detail-prose") {
			t.Errorf("nil Body should omit detail-prose section; got class %q", sec.Class)
		}
	}
}

// --- hero text anatomy ---

// TestHero_Title verifies that the page title appears as the hero
// heading inside the hero text column, and that its level follows the
// composition-safe TitleAs contract (issue #1110): the zero value
// defaults to h2 (safe to embed under a page-shell <h1>), TitleAs: 1
// opts into a standalone-page h1, and out-of-range values fall back
// to h2.
func TestHero_Title(t *testing.T) {
	// Default (TitleAs unset) → h2 for composition safety.
	s := asSection(t, detailpage.Page(minimalOpts()))
	hero := findSection(t, s.Children, "detail-hero")
	heroText := findSection(t, hero.Children, "detail-hero-text")
	h := findHeading(t, heroText.Children)
	if h.Level != 2 {
		t.Errorf("default hero heading level = %d, want 2 (composition-safe)", h.Level)
	}
	if h.Text != "Service Detail" {
		t.Errorf("hero heading text = %q, want Service Detail", h.Text)
	}

	// Explicit TitleAs: 1 → h1 (standalone-page opt-in).
	o := minimalOpts()
	o.TitleAs = 1
	s = asSection(t, detailpage.Page(o))
	hero = findSection(t, s.Children, "detail-hero")
	heroText = findSection(t, hero.Children, "detail-hero-text")
	if h := findHeading(t, heroText.Children); h.Level != 1 {
		t.Errorf("TitleAs:1 hero heading level = %d, want 1", h.Level)
	}

	// Explicit TitleAs: 3 → h3 (passthrough in [1,6]).
	o = minimalOpts()
	o.TitleAs = 3
	s = asSection(t, detailpage.Page(o))
	hero = findSection(t, s.Children, "detail-hero")
	heroText = findSection(t, hero.Children, "detail-hero-text")
	if h := findHeading(t, heroText.Children); h.Level != 3 {
		t.Errorf("TitleAs:3 hero heading level = %d, want 3", h.Level)
	}

	// Out-of-range TitleAs: 9 → falls back to h2.
	o = minimalOpts()
	o.TitleAs = 9
	s = asSection(t, detailpage.Page(o))
	hero = findSection(t, s.Children, "detail-hero")
	heroText = findSection(t, hero.Children, "detail-hero-text")
	if h := findHeading(t, heroText.Children); h.Level != 2 {
		t.Errorf("out-of-range TitleAs:9 hero heading level = %d, want 2 (fallback)", h.Level)
	}
}

// TestHero_Eyebrow verifies that the eyebrow paragraph is emitted when
// non-empty.
func TestHero_Eyebrow(t *testing.T) {
	s := asSection(t, detailpage.Page(fullOpts()))
	hero := findSection(t, s.Children, "detail-hero")
	heroText := findSection(t, hero.Children, "detail-hero-text")
	p := findParagraph(t, heroText.Children, "detail-eyebrow")
	if got := paragraphText(p); got != "Case Study" {
		t.Errorf("eyebrow text = %q, want Case Study", got)
	}
}

// TestHero_EyebrowOmitted verifies that an empty Eyebrow produces no
// eyebrow paragraph.
func TestHero_EyebrowOmitted(t *testing.T) {
	opts := minimalOpts()
	opts.Eyebrow = ""
	s := asSection(t, detailpage.Page(opts))
	hero := findSection(t, s.Children, "detail-hero")
	heroText := findSection(t, hero.Children, "detail-hero-text")
	for _, n := range heroText.Children {
		if p, ok := n.(view.Paragraph); ok && strings.Contains(p.Class, "detail-eyebrow") {
			t.Errorf("empty Eyebrow should omit eyebrow paragraph; got class %q", p.Class)
		}
	}
}

// TestHero_Lede verifies the lede paragraph is emitted.
func TestHero_Lede(t *testing.T) {
	s := asSection(t, detailpage.Page(fullOpts()))
	hero := findSection(t, s.Children, "detail-hero")
	heroText := findSection(t, hero.Children, "detail-hero-text")
	p := findParagraph(t, heroText.Children, "detail-lede")
	if got := paragraphText(p); got != "How Acme cut delivery time by 40%." {
		t.Errorf("lede text = %q, want expected lede", got)
	}
}

// --- facts strip ---

// TestFacts_Strip verifies that a non-empty Facts slice renders a
// detail-facts section with one detail-fact per entry.
func TestFacts_Strip(t *testing.T) {
	s := asSection(t, detailpage.Page(fullOpts()))
	hero := findSection(t, s.Children, "detail-hero")
	heroText := findSection(t, hero.Children, "detail-hero-text")
	facts := findSection(t, heroText.Children, "detail-facts")
	if len(facts.Children) != 2 {
		t.Errorf("facts strip children = %d, want 2", len(facts.Children))
	}
	for i, n := range facts.Children {
		cell := asSection(t, n)
		if !strings.Contains(cell.Class, "detail-fact") {
			t.Errorf("fact[%d] class = %q, want detail-fact", i, cell.Class)
		}
		if len(cell.Children) != 2 {
			t.Errorf("fact[%d] has %d children, want 2 (label + value)", i, len(cell.Children))
		}
	}
}

// TestFacts_Labels verifies that the fact label and value text appear
// correctly in the first fact cell.
func TestFacts_Labels(t *testing.T) {
	s := asSection(t, detailpage.Page(fullOpts()))
	hero := findSection(t, s.Children, "detail-hero")
	heroText := findSection(t, hero.Children, "detail-hero-text")
	facts := findSection(t, heroText.Children, "detail-facts")

	cell := asSection(t, facts.Children[0])
	labelP := findParagraph(t, cell.Children, "detail-fact-label")
	valueP := findParagraph(t, cell.Children, "detail-fact-value")

	if got := paragraphText(labelP); got != "Industry" {
		t.Errorf("fact[0] label = %q, want Industry", got)
	}
	if got := paragraphText(valueP); got != "Logistics" {
		t.Errorf("fact[0] value = %q, want Logistics", got)
	}
}

// TestFacts_StripOmittedWhenEmpty verifies that an empty Facts slice
// produces no detail-facts section inside the hero text.
func TestFacts_StripOmittedWhenEmpty(t *testing.T) {
	opts := minimalOpts()
	opts.Facts = nil
	s := asSection(t, detailpage.Page(opts))
	hero := findSection(t, s.Children, "detail-hero")
	heroText := findSection(t, hero.Children, "detail-hero-text")
	for _, n := range heroText.Children {
		if sec, ok := n.(view.Section); ok && strings.Contains(sec.Class, "detail-facts") {
			t.Errorf("empty Facts should omit detail-facts; got class %q", sec.Class)
		}
	}
}

// --- mobile structure ---

// TestMobile_HeroMediaPresent verifies that the hero media column is
// present when HeroImage is set. The mobile-collapse is a CSS concern;
// we assert the DOM element is emitted.
func TestMobile_HeroMediaPresent(t *testing.T) {
	s := asSection(t, detailpage.Page(minimalOpts()))
	hero := findSection(t, s.Children, "detail-hero")
	_ = findSection(t, hero.Children, "detail-hero-media")
}

// TestMobile_HeroMediaOmittedWhenNoImage verifies that the hero media
// column is omitted when HeroImage is empty.
func TestMobile_HeroMediaOmittedWhenNoImage(t *testing.T) {
	opts := minimalOpts()
	opts.HeroImage = ""
	s := asSection(t, detailpage.Page(opts))
	hero := findSection(t, s.Children, "detail-hero")
	for _, n := range hero.Children {
		if sec, ok := n.(view.Section); ok && strings.Contains(sec.Class, "detail-hero-media") {
			t.Errorf("empty HeroImage should omit detail-hero-media; got class %q", sec.Class)
		}
	}
}

// --- imagefade composition ---

// TestImagefade_ComposedInHeroMedia verifies that the hero media column
// contains a node produced by imagefade.ImageFade (a RawHTML node) and
// that it carries the mask-image CSS property, confirming the imagefade
// package is being used rather than a reinvented mask.
func TestImagefade_ComposedInHeroMedia(t *testing.T) {
	s := asSection(t, detailpage.Page(minimalOpts()))
	hero := findSection(t, s.Children, "detail-hero")
	media := findSection(t, hero.Children, "detail-hero-media")

	html, found := firstRawHTMLIn(media.Children)
	if !found {
		t.Fatal("detail-hero-media contains no RawHTML node; imagefade.ImageFade not composed")
	}
	if !strings.Contains(html, "mask-image") {
		t.Errorf("imagefade node missing mask-image; got: %s", html)
	}
	if !strings.Contains(html, "-webkit-mask-image") {
		t.Errorf("imagefade node missing -webkit-mask-image vendor prefix; got: %s", html)
	}
	if !strings.Contains(html, "/img/hero.webp") {
		t.Errorf("imagefade node missing hero image src; got: %s", html)
	}
}

// TestImagefade_SideLeft verifies that Page uses imagefade.SideLeft for
// the hero media. In the two-column hero layout the text column sits on
// the LEFT and the media column sits on the RIGHT. SideLeft produces a
// "to right" gradient: the image fades from its left edge rightward,
// so the left boundary of the hero image dissolves into the text column
// at its right side — a seamless blend with no hard border.
func TestImagefade_SideLeft(t *testing.T) {
	s := asSection(t, detailpage.Page(minimalOpts()))
	hero := findSection(t, s.Children, "detail-hero")
	media := findSection(t, hero.Children, "detail-hero-media")

	html, found := firstRawHTMLIn(media.Children)
	if !found {
		t.Fatal("no RawHTML in hero media")
	}
	// imagefade.SideLeft generates "to right" gradient direction.
	if !strings.Contains(html, "to right") {
		t.Errorf("hero media imagefade should use SideLeft (to right gradient); got: %s", html)
	}
}

// TestImagefade_PictureEnabled verifies that Page enables the Picture
// option on imagefade so the browser receives a <picture><source webp>
// wrapper for optimised image delivery.
func TestImagefade_PictureEnabled(t *testing.T) {
	s := asSection(t, detailpage.Page(minimalOpts()))
	hero := findSection(t, s.Children, "detail-hero")
	media := findSection(t, hero.Children, "detail-hero-media")

	html, found := firstRawHTMLIn(media.Children)
	if !found {
		t.Fatal("no RawHTML in hero media")
	}
	if !strings.Contains(html, "<picture>") {
		t.Errorf("hero media imagefade should enable Picture mode; got: %s", html)
	}
	if !strings.Contains(html, `type="image/webp"`) {
		t.Errorf("imagefade Picture mode should emit <source type=image/webp>; got: %s", html)
	}
}

// TestImagefade_SideConstantValue asserts that imagefade.SideLeft has
// the string value "left" so the composition is consistent with
// callers that compare the Side constant by value.
func TestImagefade_SideConstantValue(t *testing.T) {
	if string(imagefade.SideLeft) != "left" {
		t.Errorf("imagefade.SideLeft = %q, want left", imagefade.SideLeft)
	}
}

// --- figure slot ---

// TestFigure_ImageRendered verifies that a non-nil Figure renders an
// Image node with the correct src inside detail-figure.
func TestFigure_ImageRendered(t *testing.T) {
	s := asSection(t, detailpage.Page(fullOpts()))
	fig := findSection(t, s.Children, "detail-figure")

	var found bool
	for _, n := range fig.Children {
		if img, ok := n.(view.Image); ok {
			found = true
			if img.Src != "/img/diagram.webp" {
				t.Errorf("figure image src = %q, want /img/diagram.webp", img.Src)
			}
			if img.Alt != "Pipeline diagram" {
				t.Errorf("figure image alt = %q, want Pipeline diagram", img.Alt)
			}
		}
	}
	if !found {
		t.Error("detail-figure contains no view.Image node")
	}
}

// TestFigure_CaptionRendered verifies that a non-empty Caption renders
// a figcaption section with class "detail-figure-caption".
func TestFigure_CaptionRendered(t *testing.T) {
	s := asSection(t, detailpage.Page(fullOpts()))
	fig := findSection(t, s.Children, "detail-figure")
	sec := findSection(t, fig.Children, "detail-figure-caption")
	if sec.Tag != view.SectionFigcaption {
		t.Errorf("figure caption tag = %q, want figcaption", sec.Tag)
	}
	var text string
	for _, n := range sec.Children {
		if txt, ok := n.(view.Text); ok {
			text = txt.Value
		}
	}
	if text != "Throughput delta over 30 days." {
		t.Errorf("figure caption text = %q, want Throughput delta over 30 days.", text)
	}
}

// TestFigure_NoCaptionOmitted verifies that when Caption is empty no
// figcaption section is emitted.
func TestFigure_NoCaptionOmitted(t *testing.T) {
	opts := fullOpts()
	opts.Figure.Caption = ""
	s := asSection(t, detailpage.Page(opts))
	fig := findSection(t, s.Children, "detail-figure")
	for _, n := range fig.Children {
		if sec, ok := n.(view.Section); ok && sec.Tag == view.SectionFigcaption {
			t.Errorf("empty Caption should omit figcaption section; got class %q", sec.Class)
		}
	}
}

// --- engagement slot ---

// TestEngagement_HeadingRendered verifies that the engagement heading
// appears as an h2 inside the section head.
func TestEngagement_HeadingRendered(t *testing.T) {
	s := asSection(t, detailpage.Page(fullOpts()))
	eng := findSection(t, s.Children, "detail-engagement")
	head := findSection(t, eng.Children, "detail-section-head")
	h := findHeading(t, head.Children)
	if h.Level != 2 {
		t.Errorf("engagement heading level = %d, want 2", h.Level)
	}
	if h.Text != "Related services" {
		t.Errorf("engagement heading text = %q, want Related services", h.Text)
	}
}

// TestEngagement_SectionHasAccessibleName verifies that the
// self-emitted <section class="detail-engagement"> carries an
// aria-label set to the heading text so it is exposed as a named
// region landmark (WCAG 1.3.1, issue #1111). It also verifies the
// label is omitted when the heading is empty (an unnamed region beats
// a blank-named one).
func TestEngagement_SectionHasAccessibleName(t *testing.T) {
	s := asSection(t, detailpage.Page(fullOpts()))
	eng := findSection(t, s.Children, "detail-engagement")
	if eng.Tag != view.SectionSection {
		t.Fatalf("engagement tag = %v, want SectionSection", eng.Tag)
	}
	if got := eng.Attrs["aria-label"]; got != "Related services" {
		t.Errorf("engagement aria-label = %q, want %q", got, "Related services")
	}

	// Empty heading → no aria-label attribute.
	o := fullOpts()
	o.Engagement.Heading = ""
	s = asSection(t, detailpage.Page(o))
	eng = findSection(t, s.Children, "detail-engagement")
	if _, present := eng.Attrs["aria-label"]; present {
		t.Errorf("empty engagement heading should omit aria-label; got %q", eng.Attrs["aria-label"])
	}
}

// TestEngagement_LedeRendered verifies that a non-empty Lede renders a
// paragraph inside the engagement section head.
func TestEngagement_LedeRendered(t *testing.T) {
	s := asSection(t, detailpage.Page(fullOpts()))
	eng := findSection(t, s.Children, "detail-engagement")
	head := findSection(t, eng.Children, "detail-section-head")
	p := findParagraph(t, head.Children, "detail-section-lede")
	if got := paragraphText(p); got != "Other ways we can help." {
		t.Errorf("engagement lede = %q, want Other ways we can help.", got)
	}
}

// TestEngagement_ContentRendered verifies that the Content node is
// included inside the engagement section.
func TestEngagement_ContentRendered(t *testing.T) {
	s := asSection(t, detailpage.Page(fullOpts()))
	eng := findSection(t, s.Children, "detail-engagement")

	var found bool
	for _, n := range eng.Children {
		if sec, ok := n.(view.Section); ok && strings.Contains(sec.Class, "engagement-content") {
			found = true
			break
		}
	}
	if !found {
		t.Error("engagement content node not found inside detail-engagement")
	}
}

// --- CTA slot ---

// TestCTA_HeadingAndBody verifies the CTA heading and body paragraph.
func TestCTA_HeadingAndBody(t *testing.T) {
	s := asSection(t, detailpage.Page(fullOpts()))
	cta := findSection(t, s.Children, "detail-cta")

	h := findHeading(t, cta.Children)
	if h.Level != 2 {
		t.Errorf("CTA heading level = %d, want 2", h.Level)
	}
	if h.Text != "Ready to start?" {
		t.Errorf("CTA heading = %q, want Ready to start?", h.Text)
	}

	body := findParagraph(t, cta.Children, "detail-cta-body")
	if got := paragraphText(body); got != "Let's talk about your project." {
		t.Errorf("CTA body = %q, want Let's talk about your project.", got)
	}
}

// TestCTA_PrimaryButton verifies the primary CTA button is rendered.
func TestCTA_PrimaryButton(t *testing.T) {
	s := asSection(t, detailpage.Page(fullOpts()))
	cta := findSection(t, s.Children, "detail-cta")
	actions := findSection(t, cta.Children, "detail-cta-actions")

	var found bool
	for _, n := range actions.Children {
		if lnk, ok := n.(view.Link); ok && strings.Contains(lnk.Class, "detail-cta-primary") {
			found = true
			if lnk.Label != "Book a call" {
				t.Errorf("primary CTA label = %q, want Book a call", lnk.Label)
			}
			if lnk.Href != "/contact" {
				t.Errorf("primary CTA href = %q, want /contact", lnk.Href)
			}
		}
	}
	if !found {
		t.Error("detail-cta-primary link not found in detail-cta-actions")
	}
}

// TestCTA_SecondaryButtonPresent verifies the secondary CTA button is
// rendered when non-nil.
func TestCTA_SecondaryButtonPresent(t *testing.T) {
	s := asSection(t, detailpage.Page(fullOpts()))
	cta := findSection(t, s.Children, "detail-cta")
	actions := findSection(t, cta.Children, "detail-cta-actions")

	var found bool
	for _, n := range actions.Children {
		if lnk, ok := n.(view.Link); ok && strings.Contains(lnk.Class, "detail-cta-secondary") {
			found = true
			if lnk.Label != "See our work" {
				t.Errorf("secondary CTA label = %q, want See our work", lnk.Label)
			}
		}
	}
	if !found {
		t.Error("detail-cta-secondary link not found when Secondary is non-nil")
	}
}

// TestCTA_NilSecondaryOmitted verifies that a nil Secondary produces
// only one button in the CTA actions.
func TestCTA_NilSecondaryOmitted(t *testing.T) {
	opts := fullOpts()
	opts.CTA.Secondary = nil
	s := asSection(t, detailpage.Page(opts))
	cta := findSection(t, s.Children, "detail-cta")
	actions := findSection(t, cta.Children, "detail-cta-actions")

	var count int
	for _, n := range actions.Children {
		if _, ok := n.(view.Link); ok {
			count++
		}
	}
	if count != 1 {
		t.Errorf("nil Secondary: expected 1 CTA button, got %d", count)
	}
}

// --- class prefix discipline ---

// TestClassPrefix_DetailPrefix verifies that every section directly
// inside the root detail-page wrapper carries a "detail-" class prefix,
// enforcing the namespace discipline documented in the package.
func TestClassPrefix_DetailPrefix(t *testing.T) {
	s := asSection(t, detailpage.Page(fullOpts()))
	for _, n := range s.Children {
		if sec, ok := n.(view.Section); ok {
			for part := range strings.FieldsSeq(sec.Class) {
				if !strings.HasPrefix(part, "detail-") {
					t.Errorf("top-level section class part %q does not have detail- prefix", part)
				}
			}
		}
	}
}

// TestCTA_EmptyBodyOmitted verifies that an empty CTA Body produces no
// detail-cta-body paragraph. The if c.Body != "" guard in buildCTA
// must omit the paragraph entirely when Body is empty so callers that
// only set a heading (no supporting copy) get clean markup.
func TestCTA_EmptyBodyOmitted(t *testing.T) {
	opts := fullOpts()
	opts.CTA.Body = ""
	s := asSection(t, detailpage.Page(opts))
	cta := findSection(t, s.Children, "detail-cta")
	for _, n := range cta.Children {
		if p, ok := n.(view.Paragraph); ok && strings.Contains(p.Class, "detail-cta-body") {
			t.Errorf("empty CTA Body should omit detail-cta-body paragraph; got class %q", p.Class)
		}
	}
}

// TestEngagement_EmptyLedeOmitted verifies that an empty engagement
// Lede produces no detail-section-lede paragraph inside the section
// head. The if s.Lede != "" guard in buildEngagement must omit the
// paragraph entirely when Lede is empty.
func TestEngagement_EmptyLedeOmitted(t *testing.T) {
	opts := fullOpts()
	opts.Engagement.Lede = ""
	s := asSection(t, detailpage.Page(opts))
	eng := findSection(t, s.Children, "detail-engagement")
	head := findSection(t, eng.Children, "detail-section-head")
	for _, n := range head.Children {
		if p, ok := n.(view.Paragraph); ok && strings.Contains(p.Class, "detail-section-lede") {
			t.Errorf("empty Engagement Lede should omit detail-section-lede paragraph; got class %q", p.Class)
		}
	}
}

// TestCTA_IsAside verifies that the CTA block uses view.SectionAside
// for semantic landmark correctness.
func TestCTA_IsAside(t *testing.T) {
	s := asSection(t, detailpage.Page(minimalOpts()))
	cta := findSection(t, s.Children, "detail-cta")
	if cta.Tag != view.SectionAside {
		t.Errorf("detail-cta tag = %q, want aside", cta.Tag)
	}
}

// TestEngagement_IsSection verifies that the engagement block uses
// view.SectionSection for semantic landmark correctness.
func TestEngagement_IsSection(t *testing.T) {
	s := asSection(t, detailpage.Page(fullOpts()))
	eng := findSection(t, s.Children, "detail-engagement")
	if eng.Tag != view.SectionSection {
		t.Errorf("detail-engagement tag = %q, want section", eng.Tag)
	}
}

// --- Meta / ExtractPageMeta (#929) ---

// TestExtractPageMeta_ZeroValueReturnsNil verifies that ExtractPageMeta
// returns nil when the Meta field is the zero value (all empty/false).
// This preserves back-compat: callers who never set Meta get nil which
// tells the renderer to skip PageMeta-derived head tags.
func TestExtractPageMeta_ZeroValueReturnsNil(t *testing.T) {
	opts := minimalOpts() // Meta not set → zero value
	if pm := detailpage.ExtractPageMeta(opts); pm != nil {
		t.Errorf("ExtractPageMeta on zero Meta should return nil; got %+v", pm)
	}
}

// TestExtractPageMeta_NonZeroReturnsPointer verifies that ExtractPageMeta
// returns a non-nil *view.PageMeta when at least one Meta field is set,
// and that the returned value carries the fields from opts.Meta.
// This is the regression test for #929: setting opts.Meta previously had
// no effect because Page() never read it; ExtractPageMeta is the fix.
func TestExtractPageMeta_NonZeroReturnsPointer(t *testing.T) {
	opts := fullOpts() // fullOpts sets Description + OGImage on Meta
	pm := detailpage.ExtractPageMeta(opts)
	if pm == nil {
		t.Fatal("ExtractPageMeta with non-zero Meta returned nil")
		return
	}
	if pm.Description != "Acme case study." {
		t.Errorf("ExtractPageMeta Description = %q, want Acme case study.", pm.Description)
	}
	if pm.OGImage != "/img/acme-og.webp" {
		t.Errorf("ExtractPageMeta OGImage = %q, want /img/acme-og.webp", pm.OGImage)
	}
}

// TestExtractPageMeta_WiresIntoPage verifies the end-to-end contract:
// a view.Page built with Meta = ExtractPageMeta(opts) carries the correct
// PageMeta pointer, so the renderer will emit the OG/viewport head block.
// Before #929 fix, this wiring was never described in the API and callers
// setting opts.Meta got a silent no-op because Page() discarded it.
func TestExtractPageMeta_WiresIntoPage(t *testing.T) {
	opts := fullOpts()
	body := detailpage.Page(opts)
	pg := view.Page{
		Title: opts.Title,
		Body:  []view.Node{body},
		Meta:  detailpage.ExtractPageMeta(opts),
	}
	if pg.Meta == nil {
		t.Fatal("view.Page.Meta is nil after wiring with ExtractPageMeta; renderer will skip head block")
		return
	}
	if pg.Meta.OGImage != "/img/acme-og.webp" {
		t.Errorf("wired page Meta.OGImage = %q, want /img/acme-og.webp", pg.Meta.OGImage)
	}
}

// TestExtractPageMeta_NoIndexOnly verifies that a Meta with only NoIndex
// true (boolean field, not a string) is considered non-zero and returns
// a non-nil pointer.
func TestExtractPageMeta_NoIndexOnly(t *testing.T) {
	opts := minimalOpts()
	opts.Meta = view.PageMeta{NoIndex: true}
	pm := detailpage.ExtractPageMeta(opts)
	if pm == nil {
		t.Fatal("ExtractPageMeta with NoIndex:true should return non-nil")
		return
	}
	if !pm.NoIndex {
		t.Error("returned PageMeta.NoIndex should be true")
	}
}

// TestHero_IsHeader verifies that the hero block uses view.SectionHeader.
func TestHero_IsHeader(t *testing.T) {
	s := asSection(t, detailpage.Page(minimalOpts()))
	hero := findSection(t, s.Children, "detail-hero")
	if hero.Tag != view.SectionHeader {
		t.Errorf("detail-hero tag = %q, want header", hero.Tag)
	}
}

// TestExtractPageMeta_NoFollowOnly verifies that a PageMeta whose ONLY
// set field is NoFollow: true is treated as non-zero and returns a
// non-nil pointer. This is the regression test for issue #2860 where
// the zero-check in ExtractPageMeta omitted the NoFollow field, causing
// a NoFollow-only PageMeta to be silently dropped (the robots nofollow
// directive was never emitted).
func TestExtractPageMeta_NoFollowOnly(t *testing.T) {
	opts := minimalOpts()
	opts.Meta = view.PageMeta{NoFollow: true}
	pm := detailpage.ExtractPageMeta(opts)
	if pm == nil {
		t.Fatal("ExtractPageMeta with NoFollow:true should return non-nil; robots nofollow directive would be silently dropped")
		return
	}
	if !pm.NoFollow {
		t.Error("returned PageMeta.NoFollow should be true")
	}
}

// TestHero_ImageAltOverride verifies that when HeroImageAlt is set on
// DetailPageOpts the hero image uses that alt text rather than the page
// title. This is the regression test for issue #2862, where the alt
// was hardcoded to opts.Title with no override path — a decorative
// masked-fade hero photo produced redundant alt that duplicated the
// page heading, violating WCAG 1.1.1.
//
// Three cases are asserted:
//   - HeroImageAlt non-empty: the supplied alt appears in the rendered HTML.
//   - HeroImageAlt empty (zero value): falls back to Title (backward-compat).
//   - HeroImageAlt is a space (" "): emitted as-is so callers can mark the
//     image as decorative (the WCAG pattern for alt=" ").
func TestHero_ImageAltOverride(t *testing.T) {
	// Case 1: explicit distinct alt text.
	opts := minimalOpts()
	opts.HeroImageAlt = "Photo of the Acme warehouse"
	s := asSection(t, detailpage.Page(opts))
	hero := findSection(t, s.Children, "detail-hero")
	media := findSection(t, hero.Children, "detail-hero-media")
	html, found := firstRawHTMLIn(media.Children)
	if !found {
		t.Fatal("no RawHTML in hero media")
	}
	if !strings.Contains(html, "Photo of the Acme warehouse") {
		t.Errorf("hero image should carry the supplied HeroImageAlt; got: %s", html)
	}
	// The page title (fallback) must NOT appear as the alt when HeroImageAlt is set.
	// We check by looking for 'alt="Service Detail"' — the title in minimalOpts.
	if strings.Contains(html, `alt="Service Detail"`) {
		t.Errorf("hero image alt should use HeroImageAlt not Title when HeroImageAlt is set; got: %s", html)
	}

	// Case 2: HeroImageAlt empty — fallback to Title.
	opts2 := minimalOpts() // HeroImageAlt is "" (zero value)
	s2 := asSection(t, detailpage.Page(opts2))
	hero2 := findSection(t, s2.Children, "detail-hero")
	media2 := findSection(t, hero2.Children, "detail-hero-media")
	html2, found2 := firstRawHTMLIn(media2.Children)
	if !found2 {
		t.Fatal("no RawHTML in hero media (case 2)")
	}
	if !strings.Contains(html2, "Service Detail") {
		t.Errorf("hero image alt should fall back to Title when HeroImageAlt is empty; got: %s", html2)
	}

	// Case 3: HeroImageAlt is a single space — decorative marker, emitted as-is.
	opts3 := minimalOpts()
	opts3.HeroImageAlt = " "
	s3 := asSection(t, detailpage.Page(opts3))
	hero3 := findSection(t, s3.Children, "detail-hero")
	media3 := findSection(t, hero3.Children, "detail-hero-media")
	html3, found3 := firstRawHTMLIn(media3.Children)
	if !found3 {
		t.Fatal("no RawHTML in hero media (case 3)")
	}
	// The space alt should be emitted; the page title must not appear as alt.
	if strings.Contains(html3, `alt="Service Detail"`) {
		t.Errorf("hero image alt should be the space (decorative) not the Title; got: %s", html3)
	}
}
