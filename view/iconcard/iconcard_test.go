package iconcard_test

import (
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/iconcard"
)

// asSection asserts that n is a view.Section and returns it.
func asSection(t *testing.T, n view.Node) view.Section {
	t.Helper()
	s, ok := n.(view.Section)
	if !ok {
		t.Fatalf("expected view.Section, got %T", n)
	}
	return s
}

// findSection returns the first view.Section found in nodes whose Class
// contains the given substring, failing the test if none is found.
func findSectionByClass(t *testing.T, nodes []view.Node, classSubstr string) view.Section {
	t.Helper()
	for _, n := range nodes {
		if s, ok := n.(view.Section); ok && strings.Contains(s.Class, classSubstr) {
			return s
		}
	}
	t.Fatalf("no view.Section with class containing %q found among %d children", classSubstr, len(nodes))
	return view.Section{}
}

// findHeading returns the first view.Heading found in nodes, failing if none.
func findHeading(t *testing.T, nodes []view.Node) view.Heading {
	t.Helper()
	for _, n := range nodes {
		if h, ok := n.(view.Heading); ok {
			return h
		}
	}
	t.Fatalf("no view.Heading found among %d children", len(nodes))
	return view.Heading{}
}

// findParagraph returns the first view.Paragraph found in nodes, failing if none.
func findParagraph(t *testing.T, nodes []view.Node) view.Paragraph {
	t.Helper()
	for _, n := range nodes {
		if p, ok := n.(view.Paragraph); ok {
			return p
		}
	}
	t.Fatalf("no view.Paragraph found among %d children", len(nodes))
	return view.Paragraph{}
}

// findLink returns the first view.Link found in nodes, failing if none.
func findLink(t *testing.T, nodes []view.Node) view.Link {
	t.Helper()
	for _, n := range nodes {
		if l, ok := n.(view.Link); ok {
			return l
		}
	}
	t.Fatalf("no view.Link found among %d children", len(nodes))
	return view.Link{}
}

// --- Card rendering ---

// TestIconCard_WrapperClass verifies that the outer wrapper carries the
// canonical "iconcard" and "iconcard-animated" classes.
func TestIconCard_WrapperClass(t *testing.T) {
	n := iconcard.IconCard(iconcard.IconCardOpts{
		Title: "Speed",
	})
	s := asSection(t, n)

	if !strings.Contains(s.Class, "iconcard") {
		t.Errorf("wrapper class %q: want iconcard", s.Class)
	}
	if !strings.Contains(s.Class, "iconcard-animated") {
		t.Errorf("wrapper class %q: want iconcard-animated", s.Class)
	}
}

// TestIconCard_ExtraClass verifies that opts.Class is appended to the wrapper
// class without clobbering the scoped classes.
func TestIconCard_ExtraClass(t *testing.T) {
	n := iconcard.IconCard(iconcard.IconCardOpts{
		Title: "Speed",
		Class: "my-project-class",
	})
	s := asSection(t, n)

	if !strings.Contains(s.Class, "iconcard") {
		t.Errorf("wrapper class %q: want iconcard prefix", s.Class)
	}
	if !strings.Contains(s.Class, "my-project-class") {
		t.Errorf("wrapper class %q: want my-project-class", s.Class)
	}
}

// TestIconCard_NoExtraClassNoTrailingSpace verifies that when opts.Class is
// empty the wrapper class string has no trailing space.
func TestIconCard_NoExtraClassNoTrailingSpace(t *testing.T) {
	n := iconcard.IconCard(iconcard.IconCardOpts{Title: "Speed"})
	s := asSection(t, n)

	if strings.HasSuffix(s.Class, " ") {
		t.Errorf("wrapper class %q has unexpected trailing space", s.Class)
	}
}

// TestIconCard_TwoTopLevelChildren verifies that the card has exactly two
// direct children: the icon slot and the body slot.
func TestIconCard_TwoTopLevelChildren(t *testing.T) {
	n := iconcard.IconCard(iconcard.IconCardOpts{Title: "Speed"})
	s := asSection(t, n)

	if len(s.Children) != 2 {
		t.Errorf("expected 2 children (icon + body), got %d", len(s.Children))
	}
}

// TestIconCard_IconSlotClass verifies that the first child carries the
// "iconcard-icon" class.
func TestIconCard_IconSlotClass(t *testing.T) {
	n := iconcard.IconCard(iconcard.IconCardOpts{GlyphSlug: "star", Title: "Feature"})
	s := asSection(t, n)

	iconSlot := findSectionByClass(t, s.Children, "iconcard-icon")
	if iconSlot.Tag != view.SectionDiv {
		t.Errorf("icon slot tag = %q, want div", iconSlot.Tag)
	}
}

// TestIconCard_BodySlotClass verifies that the second child carries the
// "iconcard-body" class.
func TestIconCard_BodySlotClass(t *testing.T) {
	n := iconcard.IconCard(iconcard.IconCardOpts{Title: "Feature"})
	s := asSection(t, n)

	bodySlot := findSectionByClass(t, s.Children, "iconcard-body")
	if bodySlot.Tag != view.SectionDiv {
		t.Errorf("body slot tag = %q, want div", bodySlot.Tag)
	}
}

// TestIconCard_TitleDefaultLevel verifies that the default TitleAs (zero) is
// normalized to heading level 3.
func TestIconCard_TitleDefaultLevel(t *testing.T) {
	n := iconcard.IconCard(iconcard.IconCardOpts{Title: "Speed"})
	s := asSection(t, n)
	bodySlot := findSectionByClass(t, s.Children, "iconcard-body")
	h := findHeading(t, bodySlot.Children)

	if h.Level != 3 {
		t.Errorf("default TitleAs: level = %d, want 3", h.Level)
	}
}

// TestIconCard_TitleAs2 verifies that TitleAs 2 renders an <h2>.
func TestIconCard_TitleAs2(t *testing.T) {
	n := iconcard.IconCard(iconcard.IconCardOpts{Title: "Speed", TitleAs: 2})
	s := asSection(t, n)
	bodySlot := findSectionByClass(t, s.Children, "iconcard-body")
	h := findHeading(t, bodySlot.Children)

	if h.Level != 2 {
		t.Errorf("TitleAs 2: level = %d, want 2", h.Level)
	}
}

// TestIconCard_TitleInvalidFallsBackTo3 verifies that out-of-range TitleAs
// values (0, 1, 7, 99) fall back to heading level 3.
func TestIconCard_TitleInvalidFallsBackTo3(t *testing.T) {
	for _, level := range []int{0, 1, 7, 99} {
		n := iconcard.IconCard(iconcard.IconCardOpts{Title: "Speed", TitleAs: level})
		s := asSection(t, n)
		bodySlot := findSectionByClass(t, s.Children, "iconcard-body")
		h := findHeading(t, bodySlot.Children)
		if h.Level != 3 {
			t.Errorf("TitleAs=%d: level = %d, want 3 (fallback)", level, h.Level)
		}
	}
}

// TestIconCard_TitleClass verifies that the title heading carries the
// "iconcard-title" class.
func TestIconCard_TitleClass(t *testing.T) {
	n := iconcard.IconCard(iconcard.IconCardOpts{Title: "Speed"})
	s := asSection(t, n)
	bodySlot := findSectionByClass(t, s.Children, "iconcard-body")
	h := findHeading(t, bodySlot.Children)

	if h.Class != "iconcard-title" {
		t.Errorf("title class = %q, want iconcard-title", h.Class)
	}
}

// TestIconCard_WithTagline verifies that a non-empty Tagline produces a
// paragraph with class "iconcard-tagline" inside the body slot.
func TestIconCard_WithTagline(t *testing.T) {
	n := iconcard.IconCard(iconcard.IconCardOpts{
		Title:   "Speed",
		Tagline: "Deliver faster",
	})
	s := asSection(t, n)
	bodySlot := findSectionByClass(t, s.Children, "iconcard-body")
	p := findParagraph(t, bodySlot.Children)

	if p.Class != "iconcard-tagline" {
		t.Errorf("tagline class = %q, want iconcard-tagline", p.Class)
	}
	if len(p.Children) == 0 {
		t.Fatalf("tagline paragraph has no children")
	}
	txt, ok := p.Children[0].(view.Text)
	if !ok {
		t.Fatalf("tagline child = %T, want view.Text", p.Children[0])
	}
	if txt.Value != "Deliver faster" {
		t.Errorf("tagline text = %q, want %q", txt.Value, "Deliver faster")
	}
}

// TestIconCard_EmptyTaglineOmitted verifies that an empty Tagline produces
// no paragraph in the body slot.
func TestIconCard_EmptyTaglineOmitted(t *testing.T) {
	n := iconcard.IconCard(iconcard.IconCardOpts{Title: "Speed"})
	s := asSection(t, n)
	bodySlot := findSectionByClass(t, s.Children, "iconcard-body")

	for _, child := range bodySlot.Children {
		if _, ok := child.(view.Paragraph); ok {
			t.Error("empty Tagline should produce no view.Paragraph in the body slot")
		}
	}
}

// TestIconCard_WithCTA verifies that a non-empty CTALabel produces a
// view.Link with class "iconcard-cta" and the correct Href.
func TestIconCard_WithCTA(t *testing.T) {
	n := iconcard.IconCard(iconcard.IconCardOpts{
		Title:    "Speed",
		CTALabel: "Learn more",
		CTAHref:  "/speed",
	})
	s := asSection(t, n)
	bodySlot := findSectionByClass(t, s.Children, "iconcard-body")
	lnk := findLink(t, bodySlot.Children)

	if lnk.Class != "iconcard-cta" {
		t.Errorf("CTA class = %q, want iconcard-cta", lnk.Class)
	}
	if lnk.Href != "/speed" {
		t.Errorf("CTA href = %q, want /speed", lnk.Href)
	}
	if lnk.Label != "Learn more" {
		t.Errorf("CTA label = %q, want Learn more", lnk.Label)
	}
}

// TestIconCard_EmptyCTAOmitted verifies that an empty CTALabel produces no
// view.Link in the body slot.
func TestIconCard_EmptyCTAOmitted(t *testing.T) {
	n := iconcard.IconCard(iconcard.IconCardOpts{Title: "Speed"})
	s := asSection(t, n)
	bodySlot := findSectionByClass(t, s.Children, "iconcard-body")

	for _, child := range bodySlot.Children {
		if _, ok := child.(view.Link); ok {
			t.Error("empty CTALabel should produce no view.Link in the body slot")
		}
	}
}

// --- Registry: register + lookup ---

// TestRegistry_RegisterAndLookup verifies that a registered slug is returned
// by Lookup and the ok flag is true.
func TestRegistry_RegisterAndLookup(t *testing.T) {
	const slug = "test-register-lookup"
	const markup = `<path d="M0 0 L24 24" stroke="currentColor" stroke-width="2" fill="none"/>`

	iconcard.Register(slug, markup)
	got, ok := iconcard.Lookup(slug)

	if !ok {
		t.Errorf("Lookup(%q) ok = false, want true after Register", slug)
	}
	if got != markup {
		t.Errorf("Lookup(%q) = %q, want %q", slug, got, markup)
	}
}

// TestRegistry_FallbackOnUnknownSlug verifies that Lookup returns false and
// a non-empty fallback markup for an unregistered slug.
func TestRegistry_FallbackOnUnknownSlug(t *testing.T) {
	slug := "definitely-not-registered-xzy9182"
	markup, ok := iconcard.Lookup(slug)

	if ok {
		t.Errorf("Lookup(%q) ok = true for unregistered slug, want false", slug)
	}
	if markup == "" {
		t.Errorf("Lookup(%q) returned empty fallback markup, want non-empty glyph", slug)
	}
}

// TestRegistry_OverwriteRegistration verifies that registering the same slug
// twice overwrites the first value.
func TestRegistry_OverwriteRegistration(t *testing.T) {
	const slug = "test-overwrite"
	iconcard.Register(slug, `<path d="M1 1"/>`)
	iconcard.Register(slug, `<path d="M2 2"/>`)

	got, ok := iconcard.Lookup(slug)
	if !ok {
		t.Errorf("Lookup(%q) ok = false after overwrite", slug)
	}
	if !strings.Contains(got, "M2 2") {
		t.Errorf("Lookup(%q) = %q, want overwritten M2 2 value", slug, got)
	}
}

// TestRegistry_EmptySlugIsNoOp verifies that Register("", ...) does not
// produce a registration that could be looked up with an empty slug.
func TestRegistry_EmptySlugIsNoOp(t *testing.T) {
	iconcard.Register("", `<path d="M0 0"/>`)
	_, ok := iconcard.Lookup("")
	if ok {
		t.Error("Register with empty slug must be a no-op; Lookup(\"\") returned ok=true")
	}
}

// TestRegistry_DefaultRegistry verifies that DefaultRegistry returns the same
// singleton that Register / Lookup operate on.
func TestRegistry_DefaultRegistry(t *testing.T) {
	const slug = "test-default-registry"
	const markup = `<circle cx="12" cy="12" r="10" stroke="currentColor" stroke-width="2" fill="none"/>`

	iconcard.DefaultRegistry().Register(slug, markup)
	got, ok := iconcard.Lookup(slug)

	if !ok {
		t.Errorf("Lookup(%q) ok = false after DefaultRegistry().Register", slug)
	}
	if got != markup {
		t.Errorf("Lookup(%q) = %q, want %q", slug, got, markup)
	}
}

// --- Fallback glyph on card with unknown slug ---

// TestIconCard_FallbackGlyphForUnknownSlug verifies that a card with an
// unregistered GlyphSlug still renders an icon slot with a non-empty SVG
// (the fallback glyph, not an empty node).
func TestIconCard_FallbackGlyphForUnknownSlug(t *testing.T) {
	n := iconcard.IconCard(iconcard.IconCardOpts{
		GlyphSlug: "slug-that-will-never-exist-abc123",
		Title:     "Card",
	})
	s := asSection(t, n)
	iconSlot := findSectionByClass(t, s.Children, "iconcard-icon")

	if len(iconSlot.Children) == 0 {
		t.Fatalf("icon slot has no children for unknown slug — fallback glyph expected")
	}
	svg, ok := iconSlot.Children[0].(view.SVG)
	if !ok {
		t.Fatalf("icon slot child = %T, want view.SVG", iconSlot.Children[0])
	}
	if svg.Markup == "" {
		t.Error("fallback glyph SVG markup is empty, want non-empty fallback path")
	}
}

// --- Style-baseline invariants ---

// TestIconCard_GlyphSVGAttrs verifies that the SVG node in the icon slot
// carries the style-baseline attributes: viewBox, fill, stroke, stroke-width,
// and the vector-effect inline style.
func TestIconCard_GlyphSVGAttrs(t *testing.T) {
	iconcard.Register("baseline-test-slug", `<path d="M0 0"/>`)
	n := iconcard.IconCard(iconcard.IconCardOpts{
		GlyphSlug: "baseline-test-slug",
		Title:     "Baseline",
	})
	s := asSection(t, n)
	iconSlot := findSectionByClass(t, s.Children, "iconcard-icon")

	if len(iconSlot.Children) == 0 {
		t.Fatalf("icon slot has no children")
	}
	svg, ok := iconSlot.Children[0].(view.SVG)
	if !ok {
		t.Fatalf("icon slot child = %T, want view.SVG", iconSlot.Children[0])
	}

	wantAttrs := map[string]string{
		"viewBox":      "0 0 24 24",
		"fill":         "none",
		"stroke":       "currentColor",
		"stroke-width": "2",
	}
	for k, want := range wantAttrs {
		got, found := svg.Attrs[k]
		if !found {
			t.Errorf("SVG Attrs missing %q", k)
			continue
		}
		if got != want {
			t.Errorf("SVG Attrs[%q] = %q, want %q", k, got, want)
		}
	}

	// vector-effect must appear in the inline style.
	style, found := svg.Attrs["style"]
	if !found || !strings.Contains(style, "vector-effect") {
		t.Errorf("SVG Attrs[style] = %q, want it to contain vector-effect", style)
	}
}

// TestIconCard_GlyphClass verifies the SVG node carries "iconcard-glyph" as
// its Class field so it can be targeted by scoped CSS.
func TestIconCard_GlyphClass(t *testing.T) {
	iconcard.Register("glyph-class-test", `<path d="M0 0"/>`)
	n := iconcard.IconCard(iconcard.IconCardOpts{
		GlyphSlug: "glyph-class-test",
		Title:     "Class test",
	})
	s := asSection(t, n)
	iconSlot := findSectionByClass(t, s.Children, "iconcard-icon")
	svg, ok := iconSlot.Children[0].(view.SVG)
	if !ok {
		t.Fatalf("icon slot child = %T, want view.SVG", iconSlot.Children[0])
	}
	if svg.Class != "iconcard-glyph" {
		t.Errorf("glyph SVG Class = %q, want iconcard-glyph", svg.Class)
	}
}

// --- Scoped class names ---

// TestIconCard_ScopedClassNames verifies that every class part in the outer
// wrapper and the title heading carries the "iconcard-" prefix.
func TestIconCard_ScopedClassNames(t *testing.T) {
	n := iconcard.IconCard(iconcard.IconCardOpts{
		GlyphSlug: "scoped-test",
		Title:     "Classes",
		Tagline:   "Tagline",
		CTALabel:  "Go",
		CTAHref:   "/go",
	})
	s := asSection(t, n)

	// Outer wrapper — all parts must be iconcard-prefixed.
	for part := range strings.FieldsSeq(s.Class) {
		if !strings.HasPrefix(part, "iconcard-") && part != "iconcard" {
			t.Errorf("wrapper class part %q does not have iconcard- prefix", part)
		}
	}

	// Body slot children: heading class, paragraph class, link class.
	bodySlot := findSectionByClass(t, s.Children, "iconcard-body")
	for _, child := range bodySlot.Children {
		switch v := child.(type) {
		case view.Heading:
			if !strings.HasPrefix(v.Class, "iconcard-") {
				t.Errorf("heading class %q: want iconcard- prefix", v.Class)
			}
		case view.Paragraph:
			if !strings.HasPrefix(v.Class, "iconcard-") {
				t.Errorf("paragraph class %q: want iconcard- prefix", v.Class)
			}
		case view.Link:
			if !strings.HasPrefix(v.Class, "iconcard-") {
				t.Errorf("link class %q: want iconcard- prefix", v.Class)
			}
		}
	}
}

// --- Mobile layout ---

// TestStyleBaselineCSS_MobileCollapse verifies that StyleBaselineCSS emits a
// media query that changes the card to column layout at ≤767.98 px.
func TestStyleBaselineCSS_MobileCollapse(t *testing.T) {
	n := iconcard.StyleBaselineCSS()
	rh, ok := n.(view.RawHTML)
	if !ok {
		t.Fatalf("StyleBaselineCSS() returned %T, want view.RawHTML", n)
	}

	if !strings.Contains(rh.HTML, "767.98px") {
		t.Errorf("StyleBaselineCSS HTML missing 767.98px breakpoint; got: %s", rh.HTML)
	}
	if !strings.Contains(rh.HTML, "flex-direction:column") {
		t.Errorf("StyleBaselineCSS HTML missing flex-direction:column for mobile; got: %s", rh.HTML)
	}
}

// --- Reduced-motion ---

// TestStyleBaselineCSS_ReducedMotion verifies that StyleBaselineCSS emits a
// prefers-reduced-motion: reduce media query that suppresses animations.
func TestStyleBaselineCSS_ReducedMotion(t *testing.T) {
	n := iconcard.StyleBaselineCSS()
	rh, ok := n.(view.RawHTML)
	if !ok {
		t.Fatalf("StyleBaselineCSS() returned %T, want view.RawHTML", n)
	}

	if !strings.Contains(rh.HTML, "prefers-reduced-motion:reduce") {
		t.Errorf("StyleBaselineCSS HTML missing prefers-reduced-motion:reduce; got: %s", rh.HTML)
	}
	if !strings.Contains(rh.HTML, "animation:none") {
		t.Errorf("StyleBaselineCSS HTML missing animation:none; got: %s", rh.HTML)
	}
}

// TestStyleBaselineCSS_NoAnimClass verifies that StyleBaselineCSS emits the
// .no-anim headless variant that disables animations without a media query.
func TestStyleBaselineCSS_NoAnimClass(t *testing.T) {
	n := iconcard.StyleBaselineCSS()
	rh, ok := n.(view.RawHTML)
	if !ok {
		t.Fatalf("StyleBaselineCSS() returned %T, want view.RawHTML", n)
	}

	if !strings.Contains(rh.HTML, ".no-anim") {
		t.Errorf("StyleBaselineCSS HTML missing .no-anim class; got: %s", rh.HTML)
	}
}

// TestStyleBaselineCSS_IsStyle verifies that StyleBaselineCSS wraps the CSS
// in a <style> tag (not a <link rel="stylesheet">).
func TestStyleBaselineCSS_IsStyle(t *testing.T) {
	n := iconcard.StyleBaselineCSS()
	rh, ok := n.(view.RawHTML)
	if !ok {
		t.Fatalf("StyleBaselineCSS() returned %T, want view.RawHTML", n)
	}

	if !strings.HasPrefix(rh.HTML, "<style>") {
		t.Errorf("StyleBaselineCSS HTML must start with <style>; got: %s", rh.HTML)
	}
	if !strings.HasSuffix(rh.HTML, "</style>") {
		t.Errorf("StyleBaselineCSS HTML must end with </style>; got: %s", rh.HTML)
	}
}

// --- #825: outer-SVG wrapper stripping ---

// TestRegister_StripsSVGOuterWrapper verifies that calling Register with a full
// <svg …>…</svg> string stores only the inner markup, not the wrapper.  This
// prevents the nested-SVG defect (#825) where the gallery passed full
// <svg>…</svg> strings, producing <svg class="iconcard-glyph"><svg …>…</svg></svg>
// in the rendered output.
func TestRegister_StripsSVGOuterWrapper(t *testing.T) {
	const slug = "test-strip-svg-wrapper"
	const inner = `<path d="M13 2 3 14h9l-1 8 10-12h-9l1-8z" stroke="currentColor" stroke-width="2" fill="none"/>`
	full := `<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2">` + inner + `</svg>`

	iconcard.Register(slug, full)
	got, ok := iconcard.Lookup(slug)

	if !ok {
		t.Fatalf("Lookup(%q) ok = false after Register with full SVG wrapper", slug)
	}
	if strings.Contains(got, "<svg") {
		t.Errorf("Register stripped to inner: stored markup still contains <svg; got: %s", got)
	}
	if !strings.Contains(got, `<path`) {
		t.Errorf("Register stripped to inner: expected <path element in stored markup; got: %s", got)
	}
}

// TestRegister_StripsSVGWrapperCaseInsensitive verifies that the outer-SVG
// stripping is case-insensitive (<SVG>, <Svg>, etc.).
func TestRegister_StripsSVGWrapperCaseInsensitive(t *testing.T) {
	const slug = "test-strip-svg-wrapper-case"
	const inner = `<path d="M0 0"/>`
	full := `<SVG viewBox="0 0 24 24">` + inner + `</SVG>`

	iconcard.Register(slug, full)
	got, ok := iconcard.Lookup(slug)
	if !ok {
		t.Fatalf("Lookup(%q) ok = false", slug)
	}
	if strings.Contains(strings.ToLower(got), "<svg") {
		t.Errorf("case-insensitive SVG strip: stored markup still contains <svg; got: %s", got)
	}
}

// TestRegister_InnerMarkupPassedThrough verifies that markup without an outer
// <svg> wrapper is stored verbatim (no double-stripping or other mutation).
func TestRegister_InnerMarkupPassedThrough(t *testing.T) {
	const slug = "test-inner-passthrough"
	const markup = `<path d="M12 2 L22 12 L12 22 L2 12 Z" stroke="currentColor" stroke-width="2" fill="none"/>`

	iconcard.Register(slug, markup)
	got, ok := iconcard.Lookup(slug)
	if !ok {
		t.Fatalf("Lookup(%q) ok = false", slug)
	}
	if got != markup {
		t.Errorf("inner markup mutated:\n  got:  %s\n  want: %s", got, markup)
	}
}

// TestIconCard_NoNestedSVGWhenFullWrapperRegistered verifies the end-to-end
// rendering invariant: even if a caller mistakenly passes a full <svg>…</svg>
// string to Register, the rendered card's icon slot contains a view.SVG node
// whose Markup field does NOT start with <svg — proving no nested-SVG nesting
// in the IR.
func TestIconCard_NoNestedSVGWhenFullWrapperRegistered(t *testing.T) {
	const slug = "test-no-nested-svg"
	full := `<svg viewBox="0 0 24 24"><path d="M0 0 L24 24"/></svg>`

	iconcard.Register(slug, full)
	n := iconcard.IconCard(iconcard.IconCardOpts{
		GlyphSlug: slug,
		Title:     "No nested SVG",
	})
	s := asSection(t, n)
	iconSlot := findSectionByClass(t, s.Children, "iconcard-icon")
	if len(iconSlot.Children) == 0 {
		t.Fatalf("icon slot has no children")
	}
	svg, ok := iconSlot.Children[0].(view.SVG)
	if !ok {
		t.Fatalf("icon slot child = %T, want view.SVG", iconSlot.Children[0])
	}
	if strings.HasPrefix(strings.TrimSpace(svg.Markup), "<svg") {
		t.Errorf("icon slot SVG.Markup starts with <svg — nested SVG defect not fixed; Markup: %s", svg.Markup)
	}
}

// --- #826: trusted-input / XSS passthrough contract ---

// TestRegister_MarkupPassthroughContract pins the SECURITY contract documented
// on GlyphRegistry.Register: markup from a registered glyph is stored and
// returned verbatim (subject to outer-SVG stripping), without any additional
// HTML escaping or sanitisation.  Hexago trusts the caller to supply safe,
// developer-authored markup.  This test pins that behaviour so any future
// change to the passthrough contract is a deliberate, visible diff.
//
// This is NOT a statement that the passthrough is safe for untrusted input.
// It documents the contract: developer-authored glyphs only.  For untrusted
// SVG, sanitise before Register (see GlyphRegistry.Register godoc).
func TestRegister_MarkupPassthroughContract(t *testing.T) {
	// A script tag is injected to pin that the registry stores it verbatim.
	// In production this MUST NOT happen with untrusted input; this test exists
	// to make the passthrough behaviour an explicit, reviewed contract.
	const slug = "test-xss-contract"
	const dangerousMarkup = `<path d="M0 0"/><script>alert(1)</script>`

	iconcard.Register(slug, dangerousMarkup)
	got, ok := iconcard.Lookup(slug)
	if !ok {
		t.Fatalf("Lookup(%q) ok = false; contract test requires the slug to exist", slug)
	}
	// Contract: the script tag is preserved as-is (trusted-input passthrough).
	// If this test breaks after adding a sanitiser, update this test to assert
	// the sanitised form and document the escaping decision in the PR body.
	if got != dangerousMarkup {
		t.Errorf("Register passthrough contract broken: Lookup returned %q, want verbatim %q", got, dangerousMarkup)
	}
}
