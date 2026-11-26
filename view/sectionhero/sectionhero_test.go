package sectionhero_test

import (
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/sectionhero"
)

// asSection extracts the outer Section from n and returns it. Because
// SectionHero always returns a view.Section, this helper fails loud if
// the contract changes.
func asSection(t *testing.T, n view.Node) view.Section {
	t.Helper()
	s, ok := n.(view.Section)
	if !ok {
		t.Fatalf("SectionHero returned %T, want view.Section", n)
	}
	return s
}

// findParagraph returns the first view.Paragraph found in nodes.
func findParagraph(t *testing.T, nodes []view.Node) (view.Paragraph, bool) {
	t.Helper()
	for _, n := range nodes {
		if p, ok := n.(view.Paragraph); ok {
			return p, true
		}
	}
	return view.Paragraph{}, false
}

// findRawHTML returns all view.RawHTML nodes in nodes.
func findRawHTMLNodes(nodes []view.Node) []view.RawHTML {
	var out []view.RawHTML
	for _, n := range nodes {
		if r, ok := n.(view.RawHTML); ok {
			out = append(out, r)
		}
	}
	return out
}

// findSection returns the first view.Section child in nodes.
func findSectionChild(nodes []view.Node) (view.Section, bool) {
	for _, n := range nodes {
		if s, ok := n.(view.Section); ok {
			return s, true
		}
	}
	return view.Section{}, false
}

// TestSectionHero_WrapperTag verifies that the returned node is a
// view.Section with Tag == SectionSection (i.e. renders as <section>).
func TestSectionHero_WrapperTag(t *testing.T) {
	n := sectionhero.SectionHero(sectionhero.SectionHeroOpts{
		Title: "Hero Heading",
	})
	s := asSection(t, n)
	if s.Tag != view.SectionSection {
		t.Errorf("Tag = %q, want %q (SectionSection)", s.Tag, view.SectionSection)
	}
}

// TestSectionHero_SectionHasAccessibleName verifies that the
// self-emitted <section class="sectionhero"> carries an aria-label set
// to the Title text so it is exposed as a named region landmark
// (WCAG 1.3.1, issue #1111), and that an empty Title omits the label
// entirely (an unnamed region beats a blank-named one).
func TestSectionHero_SectionHasAccessibleName(t *testing.T) {
	n := sectionhero.SectionHero(sectionhero.SectionHeroOpts{
		Title: "Build microservices in an afternoon",
	})
	s := asSection(t, n)
	if got := s.Attrs["aria-label"]; got != "Build microservices in an afternoon" {
		t.Errorf("aria-label = %q, want %q", got, "Build microservices in an afternoon")
	}

	empty := asSection(t, sectionhero.SectionHero(sectionhero.SectionHeroOpts{}))
	if _, present := empty.Attrs["aria-label"]; present {
		t.Errorf("empty Title should omit aria-label; got %q", empty.Attrs["aria-label"])
	}
}

// TestSectionHero_WrapperClassPrefix verifies that the wrapper class
// carries the "sectionhero" prefix and does NOT carry the "--no-anim"
// modifier when NoAnim is false.
func TestSectionHero_WrapperClassPrefix(t *testing.T) {
	n := sectionhero.SectionHero(sectionhero.SectionHeroOpts{
		Title: "My Hero",
	})
	s := asSection(t, n)
	if !strings.Contains(s.Class, "sectionhero") {
		t.Errorf("wrapper class %q: want sectionhero prefix", s.Class)
	}
	if strings.Contains(s.Class, "--no-anim") {
		t.Errorf("wrapper class %q: NoAnim:false should not include --no-anim", s.Class)
	}
}

// TestSectionHero_NoAnimModifier verifies that NoAnim:true adds the
// "sectionhero--no-anim" modifier on the wrapper and removes "sectionhero-anim"
// from child classes.
func TestSectionHero_NoAnimModifier(t *testing.T) {
	n := sectionhero.SectionHero(sectionhero.SectionHeroOpts{
		Title:  "No Anim Hero",
		Lede:   "A lede line",
		NoAnim: true,
	})
	s := asSection(t, n)

	if !strings.Contains(s.Class, "sectionhero--no-anim") {
		t.Errorf("wrapper class %q: want sectionhero--no-anim modifier", s.Class)
	}

	// Neither the lede paragraph nor the divider should carry "sectionhero-anim".
	p, found := findParagraph(t, s.Children)
	if !found {
		t.Fatalf("lede paragraph not found in children")
	}
	if strings.Contains(p.Class, "sectionhero-anim") {
		t.Errorf("NoAnim:true: lede class %q should not contain sectionhero-anim", p.Class)
	}

	rawNodes := findRawHTMLNodes(s.Children)
	for _, r := range rawNodes {
		if strings.Contains(r.HTML, "sectionhero-divider") && strings.Contains(r.HTML, "sectionhero-anim") {
			t.Errorf("NoAnim:true: divider HTML %q should not contain sectionhero-anim", r.HTML)
		}
	}
}

// TestSectionHero_AnimClassPresentByDefault verifies that when NoAnim is
// false (the default), "sectionhero-anim" appears on the lede paragraph
// and the hairline divider.
func TestSectionHero_AnimClassPresentByDefault(t *testing.T) {
	n := sectionhero.SectionHero(sectionhero.SectionHeroOpts{
		Title: "Animated Hero",
		Lede:  "A lede",
	})
	s := asSection(t, n)

	p, found := findParagraph(t, s.Children)
	if !found {
		t.Fatalf("lede paragraph not found")
	}
	if !strings.Contains(p.Class, "sectionhero-anim") {
		t.Errorf("lede class %q: want sectionhero-anim when NoAnim is false", p.Class)
	}

	rawNodes := findRawHTMLNodes(s.Children)
	hasDividerAnim := false
	for _, r := range rawNodes {
		if strings.Contains(r.HTML, "sectionhero-divider") && strings.Contains(r.HTML, "sectionhero-anim") {
			hasDividerAnim = true
		}
	}
	if !hasDividerAnim {
		t.Errorf("divider HTML: want sectionhero-anim class when NoAnim is false")
	}
}

// TestSectionHero_DefaultTitleAsH2 verifies that the zero value of
// TitleAs produces heading level 2, not 1. The default changed from h1
// to h2 (issue #1014) to make composition safe: embedding SectionHero
// inside a page that already has an <h1> in its shell no longer produces
// a duplicate-h1 violation (WCAG 1.3.1). Callers who want h1 must set
// TitleAs: 1 explicitly.
func TestSectionHero_DefaultTitleAsH2(t *testing.T) {
	n := sectionhero.SectionHero(sectionhero.SectionHeroOpts{
		Title: "Primary Heading",
	})
	s := asSection(t, n)

	// The BandHead node is a view.Section child; its children include the heading.
	bandHead, found := findSectionChild(s.Children)
	if !found {
		t.Fatalf("BandHead Section child not found")
	}
	h := findHeadingIn(t, bandHead.Children)
	if h.Level != 2 {
		t.Errorf("heading level = %d, want 2 (composition-safe default — issue #1014)", h.Level)
	}
}

// TestSectionHero_TitleAs2 verifies that TitleAs 2 renders as heading level 2.
func TestSectionHero_TitleAs2(t *testing.T) {
	n := sectionhero.SectionHero(sectionhero.SectionHeroOpts{
		Title:   "Section Hero",
		TitleAs: 2,
	})
	s := asSection(t, n)
	bandHead, found := findSectionChild(s.Children)
	if !found {
		t.Fatalf("BandHead Section child not found")
	}
	h := findHeadingIn(t, bandHead.Children)
	if h.Level != 2 {
		t.Errorf("heading level = %d, want 2", h.Level)
	}
}

// TestSectionHero_InvalidTitleAsFallsBackTo2 verifies that out-of-range
// TitleAs values (0, -1, 7, 99) all fall back to heading level 2. The
// fallback is 2 (not 1) because the composition-safe default must apply to
// misconfigured call sites too — silently producing multiple <h1>s from
// out-of-range inputs would be equally bad (issue #1014).
func TestSectionHero_InvalidTitleAsFallsBackTo2(t *testing.T) {
	for _, level := range []int{0, -1, 7, 99} {
		n := sectionhero.SectionHero(sectionhero.SectionHeroOpts{
			Title:   "Hero",
			TitleAs: level,
		})
		s := asSection(t, n)
		bandHead, found := findSectionChild(s.Children)
		if !found {
			t.Fatalf("TitleAs=%d: BandHead Section child not found", level)
		}
		h := findHeadingIn(t, bandHead.Children)
		if h.Level != 2 {
			t.Errorf("TitleAs=%d: heading level = %d, want 2 (composition-safe fallback — issue #1014)", level, h.Level)
		}
	}
}

// TestSectionHero_WithEyebrow verifies that a non-empty Eyebrow is
// passed through to the BandHead and rendered as a paragraph with class
// "sectionhead-eyebrow".
func TestSectionHero_WithEyebrow(t *testing.T) {
	n := sectionhero.SectionHero(sectionhero.SectionHeroOpts{
		Eyebrow: "Our Mission",
		Title:   "Hero",
	})
	s := asSection(t, n)
	bandHead, found := findSectionChild(s.Children)
	if !found {
		t.Fatalf("BandHead Section child not found")
	}

	// BandHead renders eyebrow as first child paragraph with "sectionhead-eyebrow".
	if len(bandHead.Children) < 2 {
		t.Fatalf("BandHead should have at least 2 children (eyebrow + heading), got %d", len(bandHead.Children))
	}
	p, ok := bandHead.Children[0].(view.Paragraph)
	if !ok {
		t.Fatalf("first BandHead child = %T, want view.Paragraph", bandHead.Children[0])
	}
	if p.Class != "sectionhead-eyebrow" {
		t.Errorf("eyebrow class = %q, want sectionhead-eyebrow", p.Class)
	}
	if len(p.Children) == 0 {
		t.Fatalf("eyebrow paragraph has no children")
	}
	txt, ok := p.Children[0].(view.Text)
	if !ok {
		t.Fatalf("eyebrow child = %T, want view.Text", p.Children[0])
	}
	if txt.Value != "Our Mission" {
		t.Errorf("eyebrow text = %q, want %q", txt.Value, "Our Mission")
	}
}

// TestSectionHero_EmptyEyebrow verifies that an empty Eyebrow produces
// only one child in BandHead (the heading, no eyebrow paragraph).
func TestSectionHero_EmptyEyebrow(t *testing.T) {
	n := sectionhero.SectionHero(sectionhero.SectionHeroOpts{
		Title: "Plain Hero",
	})
	s := asSection(t, n)
	bandHead, found := findSectionChild(s.Children)
	if !found {
		t.Fatalf("BandHead Section child not found")
	}
	if len(bandHead.Children) != 1 {
		t.Errorf("BandHead should have 1 child (heading only) when Eyebrow is empty, got %d", len(bandHead.Children))
	}
	if _, ok := bandHead.Children[0].(view.Heading); !ok {
		t.Errorf("sole BandHead child = %T, want view.Heading", bandHead.Children[0])
	}
}

// TestSectionHero_WithLede verifies that a non-empty Lede produces a
// paragraph child with class "sectionhero-lede".
func TestSectionHero_WithLede(t *testing.T) {
	n := sectionhero.SectionHero(sectionhero.SectionHeroOpts{
		Title: "Hero",
		Lede:  "Building world-class software.",
	})
	s := asSection(t, n)
	p, found := findParagraph(t, s.Children)
	if !found {
		t.Fatalf("lede paragraph not found in hero children")
	}
	if !strings.Contains(p.Class, "sectionhero-lede") {
		t.Errorf("lede class %q: want sectionhero-lede", p.Class)
	}
	if len(p.Children) == 0 {
		t.Fatalf("lede paragraph has no children")
	}
	txt, ok := p.Children[0].(view.Text)
	if !ok {
		t.Fatalf("lede child = %T, want view.Text", p.Children[0])
	}
	if txt.Value != "Building world-class software." {
		t.Errorf("lede text = %q, want %q", txt.Value, "Building world-class software.")
	}
}

// TestSectionHero_EmptyLede verifies that an empty Lede produces no
// paragraph child in the hero wrapper (the paragraph is omitted).
func TestSectionHero_EmptyLede(t *testing.T) {
	n := sectionhero.SectionHero(sectionhero.SectionHeroOpts{
		Title: "Hero",
	})
	s := asSection(t, n)
	_, found := findParagraph(t, s.Children)
	if found {
		t.Errorf("empty Lede should not produce a lede paragraph child")
	}
}

// TestSectionHero_HairlineDividerPresent verifies that a hairline <hr>
// with class "sectionhero-divider" is always emitted as the last child.
func TestSectionHero_HairlineDividerPresent(t *testing.T) {
	n := sectionhero.SectionHero(sectionhero.SectionHeroOpts{
		Title: "Hero",
	})
	s := asSection(t, n)

	rawNodes := findRawHTMLNodes(s.Children)
	hasDivider := false
	for _, r := range rawNodes {
		if strings.Contains(r.HTML, "sectionhero-divider") && strings.Contains(r.HTML, "<hr") {
			hasDivider = true
		}
	}
	if !hasDivider {
		t.Errorf("hero children should include a <hr class=\"sectionhero-divider\">")
	}
}

// TestSectionHero_DividerIsLastChild verifies that the hairline divider
// is the last child of the hero section (per the anatomy spec).
func TestSectionHero_DividerIsLastChild(t *testing.T) {
	n := sectionhero.SectionHero(sectionhero.SectionHeroOpts{
		Title: "Hero",
		Lede:  "Some lede",
	})
	s := asSection(t, n)

	if len(s.Children) == 0 {
		t.Fatalf("hero has no children")
	}
	last := s.Children[len(s.Children)-1]
	r, ok := last.(view.RawHTML)
	if !ok {
		t.Fatalf("last child = %T, want view.RawHTML (the <hr>)", last)
	}
	if !strings.Contains(r.HTML, "sectionhero-divider") {
		t.Errorf("last child HTML %q: want sectionhero-divider", r.HTML)
	}
}

// TestSectionHero_ScopedStyleBlock verifies that the <style> block is
// emitted as the first child RawHTML node and contains both the
// reduced-motion rule and the mobile-collapse rule.
func TestSectionHero_ScopedStyleBlock(t *testing.T) {
	n := sectionhero.SectionHero(sectionhero.SectionHeroOpts{
		Title: "Hero",
	})
	s := asSection(t, n)

	rawNodes := findRawHTMLNodes(s.Children)
	if len(rawNodes) == 0 {
		t.Fatalf("no RawHTML children found; expected scoped <style>")
	}

	// The first RawHTML node should be the <style> block.
	style := rawNodes[0]
	if !strings.Contains(style.HTML, "<style>") {
		t.Errorf("first RawHTML child %q: want <style> tag", style.HTML)
	}
	if !strings.Contains(style.HTML, "prefers-reduced-motion") {
		t.Errorf("scoped style missing prefers-reduced-motion rule; got: %s", style.HTML)
	}
	if !strings.Contains(style.HTML, "767.98px") {
		t.Errorf("scoped style missing mobile-collapse rule (767.98px); got: %s", style.HTML)
	}
}

// TestSectionHero_ReducedMotionRule verifies that the ScopedCSS constant
// exported from the package contains the expected @media reduced-motion
// rule so callers can extract and bundle it themselves.
func TestSectionHero_ReducedMotionRule(t *testing.T) {
	if !strings.Contains(sectionhero.ScopedCSS, "prefers-reduced-motion: reduce") {
		t.Errorf("ScopedCSS constant missing prefers-reduced-motion: reduce")
	}
	if !strings.Contains(sectionhero.ScopedCSS, "animation: none") {
		t.Errorf("ScopedCSS constant missing animation: none in reduced-motion rule")
	}
}

// TestSectionHero_MobileCollapseRule verifies that the ScopedCSS constant
// contains a max-width: 767.98px rule for mobile font-size collapse.
func TestSectionHero_MobileCollapseRule(t *testing.T) {
	if !strings.Contains(sectionhero.ScopedCSS, "max-width: 767.98px") {
		t.Errorf("ScopedCSS constant missing mobile-collapse rule (max-width: 767.98px)")
	}
	if !strings.Contains(sectionhero.ScopedCSS, "font-size") {
		t.Errorf("ScopedCSS constant missing font-size in mobile-collapse rule")
	}
}

// TestSectionHero_ScopedClassNames verifies that all class names emitted
// on the wrapper and top-level lede/divider carry the "sectionhero-"
// prefix, preventing generic name leakage into the consumer's CSS namespace.
func TestSectionHero_ScopedClassNames(t *testing.T) {
	n := sectionhero.SectionHero(sectionhero.SectionHeroOpts{
		Eyebrow: "eyebrow",
		Title:   "title",
		Lede:    "lede text",
	})
	s := asSection(t, n)

	// Check the wrapper class.
	for part := range strings.FieldsSeq(s.Class) {
		if !strings.HasPrefix(part, "sectionhero-") && part != "sectionhero" {
			t.Errorf("wrapper class part %q does not have sectionhero- prefix", part)
		}
	}

	// Check lede paragraph class.
	p, found := findParagraph(t, s.Children)
	if found {
		for part := range strings.FieldsSeq(p.Class) {
			if !strings.HasPrefix(part, "sectionhero-") {
				t.Errorf("lede class part %q does not have sectionhero- prefix", part)
			}
		}
	}
}

// TestSectionHero_ComposesSectionHead verifies that the inner BandHead
// node uses the sectionhead package (its class carries "sectionhead-head"),
// confirming composition rather than duplication.
func TestSectionHero_ComposesSectionHead(t *testing.T) {
	n := sectionhero.SectionHero(sectionhero.SectionHeroOpts{
		Title: "Composed Hero",
	})
	s := asSection(t, n)
	bandHead, found := findSectionChild(s.Children)
	if !found {
		t.Fatalf("BandHead Section child not found")
	}
	if !strings.Contains(bandHead.Class, "sectionhead-head") {
		t.Errorf("inner BandHead class %q: want sectionhead-head (proving composition)", bandHead.Class)
	}
}

// TestSectionHero_FullStack verifies a fully populated hero (eyebrow +
// title + lede + NoAnim:false) produces the expected child anatomy in order:
// [0] RawHTML <style>, [1] Section (BandHead), [2] Paragraph (lede), [3] RawHTML (<hr>).
func TestSectionHero_FullStack(t *testing.T) {
	n := sectionhero.SectionHero(sectionhero.SectionHeroOpts{
		Eyebrow: "Our Work",
		Title:   "What We Build",
		Lede:    "Crafting resilient Go services.",
		TitleAs: 1,
	})
	s := asSection(t, n)

	if len(s.Children) != 4 {
		t.Fatalf("expected 4 children (style + bandhead + lede + divider), got %d", len(s.Children))
	}

	// [0] must be RawHTML <style>
	raw0, ok0 := s.Children[0].(view.RawHTML)
	if !ok0 {
		t.Errorf("[0] = %T, want view.RawHTML (<style>)", s.Children[0])
	} else if !strings.Contains(raw0.HTML, "<style>") {
		t.Errorf("[0] RawHTML %q: want <style>", raw0.HTML)
	}

	// [1] must be Section (BandHead)
	if _, ok := s.Children[1].(view.Section); !ok {
		t.Errorf("[1] = %T, want view.Section (BandHead)", s.Children[1])
	}

	// [2] must be Paragraph (lede)
	if _, ok := s.Children[2].(view.Paragraph); !ok {
		t.Errorf("[2] = %T, want view.Paragraph (lede)", s.Children[2])
	}

	// [3] must be RawHTML <hr>
	raw3, ok3 := s.Children[3].(view.RawHTML)
	if !ok3 {
		t.Errorf("[3] = %T, want view.RawHTML (<hr>)", s.Children[3])
	} else if !strings.Contains(raw3.HTML, "<hr") {
		t.Errorf("[3] RawHTML %q: want <hr>", raw3.HTML)
	}
}

// TestSectionHero_MinimalStack verifies a minimal hero (title only, no
// eyebrow, no lede) produces 3 children (style + bandhead + divider).
func TestSectionHero_MinimalStack(t *testing.T) {
	n := sectionhero.SectionHero(sectionhero.SectionHeroOpts{
		Title: "Minimal Hero",
	})
	s := asSection(t, n)

	if len(s.Children) != 3 {
		t.Fatalf("expected 3 children (style + bandhead + divider), got %d", len(s.Children))
	}
}

// ─────────────────────────── no-anim modifier wiring (#819) ───────────────────────────

// TestSectionHero_NoAnimModifierWired asserts that the scoped CSS block
// includes a .sectionhero--no-anim rule that zeroes motion on
// .sectionhero-anim children — i.e. the modifier is actually wired to
// disable transitions and animations, not just emit a label class.
// This is the regression backstop for issue #819.
func TestSectionHero_NoAnimModifierWired(t *testing.T) {
	n := sectionhero.SectionHero(sectionhero.SectionHeroOpts{
		Title:  "No-Anim Hero",
		NoAnim: true,
	})
	s := asSection(t, n)

	rawNodes := findRawHTMLNodes(s.Children)
	if len(rawNodes) == 0 {
		t.Fatal("no RawHTML children; expected scoped <style> block")
	}
	// The first RawHTML node should be the <style> block.
	styleHTML := rawNodes[0].HTML
	if !strings.Contains(styleHTML, "sectionhero--no-anim") {
		t.Errorf("scoped CSS missing .sectionhero--no-anim rule; style=%s", styleHTML)
	}
	// The rule must zero both transition and animation (not just label the wrapper).
	noAnimIdx := strings.Index(styleHTML, "sectionhero--no-anim")
	if noAnimIdx < 0 {
		t.Fatal("sectionhero--no-anim not found in style block")
	}
	ruleContext := styleHTML[noAnimIdx:]
	if !strings.Contains(ruleContext, "transition") {
		t.Errorf(".sectionhero--no-anim rule must zero transition; rule context=%s", ruleContext)
	}
	if !strings.Contains(ruleContext, "animation") {
		t.Errorf(".sectionhero--no-anim rule must zero animation; rule context=%s", ruleContext)
	}
}

// TestSectionHero_ScopedCSS_ReducedMotion_GuardsTransitionAndAnimation asserts
// that the ScopedCSS constant contains the prefers-reduced-motion: reduce media
// query that neutralises BOTH transition AND animation on .sectionhero-anim.
// This is the regression backstop for issue #819.
func TestSectionHero_ScopedCSS_ReducedMotion_GuardsTransitionAndAnimation(t *testing.T) {
	css := sectionhero.ScopedCSS
	if !strings.Contains(css, "prefers-reduced-motion: reduce") {
		t.Errorf("ScopedCSS missing prefers-reduced-motion: reduce; css=%s", css)
	}
	if !strings.Contains(css, "transition") {
		t.Errorf("ScopedCSS prefers-reduced-motion block must zero transition; css=%s", css)
	}
	if !strings.Contains(css, "animation") {
		t.Errorf("ScopedCSS prefers-reduced-motion block must zero animation; css=%s", css)
	}
}

// TestSectionHero_ScopedCSS_NoAnimModifierIncluded asserts that the
// exported ScopedCSS constant contains the .sectionhero--no-anim rule
// that wires the modifier to actually disable motion.
func TestSectionHero_ScopedCSS_NoAnimModifierIncluded(t *testing.T) {
	css := sectionhero.ScopedCSS
	if !strings.Contains(css, "sectionhero--no-anim") {
		t.Errorf("ScopedCSS missing .sectionhero--no-anim rule; css=%s", css)
	}
}

// findHeadingIn is a test helper that returns the first view.Heading
// found in nodes, failing the test if none is found.
func findHeadingIn(t *testing.T, nodes []view.Node) view.Heading {
	t.Helper()
	for _, n := range nodes {
		if h, ok := n.(view.Heading); ok {
			return h
		}
	}
	t.Fatalf("no view.Heading found among %d children", len(nodes))
	return view.Heading{}
}

// ─────────────────────────── #1014 composition safety regressions ───────────────────────────

// TestSectionHero_TitleAs1_ExplicitOpt verifies that TitleAs: 1 still
// produces a heading level 1 when the caller explicitly opts in. The
// composition-safe default (2) must not prevent standalone-page heroes
// from using h1 when that is the caller's intent.
func TestSectionHero_TitleAs1_ExplicitOpt(t *testing.T) {
	n := sectionhero.SectionHero(sectionhero.SectionHeroOpts{
		Title:   "Standalone Landing Page Hero",
		TitleAs: 1,
	})
	s := asSection(t, n)
	bandHead, found := findSectionChild(s.Children)
	if !found {
		t.Fatalf("BandHead Section child not found")
	}
	h := findHeadingIn(t, bandHead.Children)
	if h.Level != 1 {
		t.Errorf("heading level = %d, want 1 (TitleAs: 1 explicit opt-in)", h.Level)
	}
}

// TestSectionHero_CompositionNoDuplicateH1 is the regression backstop for
// issue #1014: composing two SectionHero calls with zero-value TitleAs must
// not produce duplicate <h1> elements. With TitleAs=0 (default→2), both
// heroes produce <h2>, which is a valid heading hierarchy.
//
// This simulates the "composed page" scenario: two SectionHero nodes embedded
// in a page that already has an <h1> banner. The test inspects the BandHead
// heading level of both heroes and asserts neither is 1.
func TestSectionHero_CompositionNoDuplicateH1(t *testing.T) {
	// Both heroes use zero-value TitleAs (default).
	hero1 := sectionhero.SectionHero(sectionhero.SectionHeroOpts{Title: "Hero One"})
	hero2 := sectionhero.SectionHero(sectionhero.SectionHeroOpts{Title: "Hero Two"})

	for i, n := range []view.Node{hero1, hero2} {
		s := asSection(t, n)
		bandHead, found := findSectionChild(s.Children)
		if !found {
			t.Fatalf("hero %d: BandHead Section child not found", i+1)
		}
		h := findHeadingIn(t, bandHead.Children)
		if h.Level == 1 {
			t.Errorf("hero %d: heading level is 1 — zero-value TitleAs must default to 2 for composition safety (issue #1014)", i+1)
		}
	}
}
