package ctastrip_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/ctastrip"
)

// findRawHTML returns the first view.RawHTML node found among the given nodes,
// or ("", false) when none is present.
func findRawHTML(nodes []view.Node) (view.RawHTML, bool) {
	for _, n := range nodes {
		if r, ok := n.(view.RawHTML); ok {
			return r, true
		}
	}
	return view.RawHTML{}, false
}

// asSection asserts that n is a view.Section and returns it, failing the
// test if the type does not match. Mirrors the helper in sectionhead_test.
func asSection(t *testing.T, n view.Node) view.Section {
	t.Helper()
	s, ok := n.(view.Section)
	if !ok {
		t.Fatalf("expected view.Section, got %T", n)
	}
	return s
}

// innerSection extracts the ctastrip-inner child Section from a band wrapper.
// Strip emits two children: [0] is the defensive mobile-overflow style guard
// (view.RawHTML) and [1] is the "ctastrip-inner" div. This helper skips over
// any leading RawHTML children and returns the first Section it finds, failing
// loud if none is present.
func innerSection(t *testing.T, outer view.Section) view.Section {
	t.Helper()
	for _, child := range outer.Children {
		if s, ok := child.(view.Section); ok {
			return s
		}
	}
	t.Fatalf("band wrapper has no Section child (expected ctastrip-inner div among %d children)", len(outer.Children))
	return view.Section{}
}

// findHeading returns the first view.Heading found among nodes, failing the
// test if none is found.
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

// findLink returns the first view.Link found among nodes, failing the test
// if none is found.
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

// findParagraph returns the first view.Paragraph found among nodes, or
// (view.Paragraph{}, false) when none is present.
func findParagraph(nodes []view.Node) (view.Paragraph, bool) {
	for _, n := range nodes {
		if p, ok := n.(view.Paragraph); ok {
			return p, true
		}
	}
	return view.Paragraph{}, false
}

// --- Band wrapper structure ---

// TestStrip_BandWrapperIsSection verifies that the outer element returned by
// Strip is a view.Section with tag SectionSection (renders as <section>).
// The full-width band sits between page sections; a landmark <section>
// element is semantically correct.
func TestStrip_BandWrapperIsSection(t *testing.T) {
	n := ctastrip.Strip(ctastrip.CTAStripOpts{
		Heading:  "Ready to get started?",
		CTALabel: "Contact us",
		CTAHref:  "/contact",
	})
	outer := asSection(t, n)
	if outer.Tag != view.SectionSection {
		t.Errorf("outer.Tag = %q, want SectionSection", outer.Tag)
	}
}

// TestStrip_SectionHasAccessibleName verifies that the self-emitted
// <section class="ctastrip"> carries an aria-label set to the Heading
// text so it is exposed as a named region landmark (WCAG 1.3.1, issue
// #1111), and that an empty Heading omits the label entirely (an
// unnamed region beats a blank-named one).
func TestStrip_SectionHasAccessibleName(t *testing.T) {
	n := ctastrip.Strip(ctastrip.CTAStripOpts{
		Heading:  "Ready to ship faster?",
		CTALabel: "Get started",
		CTAHref:  "/get-started",
	})
	outer := asSection(t, n)
	if got := outer.Attrs["aria-label"]; got != "Ready to ship faster?" {
		t.Errorf("aria-label = %q, want %q", got, "Ready to ship faster?")
	}

	empty := asSection(t, ctastrip.Strip(ctastrip.CTAStripOpts{
		CTALabel: "Go",
		CTAHref:  "/go",
	}))
	if _, present := empty.Attrs["aria-label"]; present {
		t.Errorf("empty Heading should omit aria-label; got %q", empty.Attrs["aria-label"])
	}
}

// TestStrip_BandWrapperBaseClass verifies that the band wrapper always
// carries the "ctastrip" base class.
func TestStrip_BandWrapperBaseClass(t *testing.T) {
	n := ctastrip.Strip(ctastrip.CTAStripOpts{
		Heading:  "Join us",
		CTALabel: "Sign up",
		CTAHref:  "/signup",
	})
	outer := asSection(t, n)
	if !slices.Contains(strings.Fields(outer.Class), "ctastrip") {
		t.Errorf("wrapper class %q: want 'ctastrip' base class", outer.Class)
	}
}

// TestStrip_ScopedClassNames verifies that every class token emitted on the
// band wrapper carries the "ctastrip-" prefix or is exactly "ctastrip",
// confirming that no generic names leak into the consumer's CSS namespace.
func TestStrip_ScopedClassNames(t *testing.T) {
	n := ctastrip.Strip(ctastrip.CTAStripOpts{
		Heading:     "headline",
		CTALabel:    "CTA",
		CTAHref:     "/cta",
		MobileStack: true,
		NoAnim:      true,
	})
	outer := asSection(t, n)
	for part := range strings.FieldsSeq(outer.Class) {
		if !strings.HasPrefix(part, "ctastrip") {
			t.Errorf("wrapper class part %q does not have ctastrip prefix", part)
		}
	}
}

// TestStrip_InnerDivClass verifies that the inner wrapper is a div with
// class "ctastrip-inner".
func TestStrip_InnerDivClass(t *testing.T) {
	n := ctastrip.Strip(ctastrip.CTAStripOpts{
		Heading:  "Ready?",
		CTALabel: "Start",
		CTAHref:  "/start",
	})
	outer := asSection(t, n)
	inner := innerSection(t, outer)

	if inner.Tag != view.SectionDiv {
		t.Errorf("inner.Tag = %q, want SectionDiv", inner.Tag)
	}
	if inner.Class != "ctastrip-inner" {
		t.Errorf("inner.Class = %q, want ctastrip-inner", inner.Class)
	}
}

// --- Heading rendering ---

// TestStrip_HeadingDefault verifies that a zero-value HeadingAs produces
// an h2 element (default level 2).
func TestStrip_HeadingDefault(t *testing.T) {
	n := ctastrip.Strip(ctastrip.CTAStripOpts{
		Heading:  "Our Story",
		CTALabel: "Read more",
		CTAHref:  "/story",
	})
	outer := asSection(t, n)
	inner := innerSection(t, outer)
	h := findHeading(t, inner.Children)
	if h.Level != 2 {
		t.Errorf("heading.Level = %d, want 2 (default)", h.Level)
	}
}

// TestStrip_HeadingAs3 verifies that HeadingAs 3 renders as heading level 3.
func TestStrip_HeadingAs3(t *testing.T) {
	n := ctastrip.Strip(ctastrip.CTAStripOpts{
		Heading:   "Solutions",
		CTALabel:  "Explore",
		CTAHref:   "/solutions",
		HeadingAs: 3,
	})
	outer := asSection(t, n)
	inner := innerSection(t, outer)
	h := findHeading(t, inner.Children)
	if h.Level != 3 {
		t.Errorf("heading.Level = %d, want 3", h.Level)
	}
}

// TestStrip_HeadingAsInvalidFallsBackTo2 verifies that out-of-range
// HeadingAs values (0, 1, 7, 99) all fall back to heading level 2.
func TestStrip_HeadingAsInvalidFallsBackTo2(t *testing.T) {
	for _, level := range []int{0, 1, 7, 99} {
		n := ctastrip.Strip(ctastrip.CTAStripOpts{
			Heading:   "Heading",
			CTALabel:  "CTA",
			CTAHref:   "/cta",
			HeadingAs: level,
		})
		outer := asSection(t, n)
		inner := innerSection(t, outer)
		h := findHeading(t, inner.Children)
		if h.Level != 2 {
			t.Errorf("HeadingAs=%d: level = %d, want 2 (fallback)", level, h.Level)
		}
	}
}

// TestStrip_HeadingText verifies that the heading text propagates to the
// view.Heading.Text field.
func TestStrip_HeadingText(t *testing.T) {
	const want = "Ready to get started?"
	n := ctastrip.Strip(ctastrip.CTAStripOpts{
		Heading:  want,
		CTALabel: "Start",
		CTAHref:  "/start",
	})
	outer := asSection(t, n)
	inner := innerSection(t, outer)
	h := findHeading(t, inner.Children)
	if h.Text != want {
		t.Errorf("heading.Text = %q, want %q", h.Text, want)
	}
}

// TestStrip_HeadingClass verifies that the heading carries the scoped
// "ctastrip-heading" class.
func TestStrip_HeadingClass(t *testing.T) {
	n := ctastrip.Strip(ctastrip.CTAStripOpts{
		Heading:  "Headline",
		CTALabel: "Go",
		CTAHref:  "/go",
	})
	outer := asSection(t, n)
	inner := innerSection(t, outer)
	h := findHeading(t, inner.Children)
	if !strings.Contains(h.Class, "ctastrip-heading") {
		t.Errorf("heading.Class = %q, want ctastrip-heading", h.Class)
	}
}

// --- Body paragraph rendering ---

// TestStrip_BodyOmittedWhenEmpty verifies that an empty Body field produces
// no Paragraph child — the inner wrapper has exactly heading + link.
func TestStrip_BodyOmittedWhenEmpty(t *testing.T) {
	n := ctastrip.Strip(ctastrip.CTAStripOpts{
		Heading:  "Heading",
		CTALabel: "CTA",
		CTAHref:  "/cta",
		// Body intentionally empty.
	})
	outer := asSection(t, n)
	inner := innerSection(t, outer)

	if _, ok := findParagraph(inner.Children); ok {
		t.Errorf("empty Body: expected no Paragraph child, but found one")
	}
	// Exactly 2 children: heading + link.
	if len(inner.Children) != 2 {
		t.Errorf("empty Body: inner.Children count = %d, want 2 (heading + link)", len(inner.Children))
	}
}

// TestStrip_BodyRenderedWhenNonEmpty verifies that a non-empty Body field
// produces a Paragraph child with class "ctastrip-body" containing the
// body text as a view.Text node.
func TestStrip_BodyRenderedWhenNonEmpty(t *testing.T) {
	const bodyText = "We'd love to hear from you."
	n := ctastrip.Strip(ctastrip.CTAStripOpts{
		Heading:  "Get in touch",
		Body:     bodyText,
		CTALabel: "Contact",
		CTAHref:  "/contact",
	})
	outer := asSection(t, n)
	inner := innerSection(t, outer)

	p, ok := findParagraph(inner.Children)
	if !ok {
		t.Fatalf("non-empty Body: expected a Paragraph child, found none")
	}
	if p.Class != "ctastrip-body" {
		t.Errorf("body paragraph class = %q, want ctastrip-body", p.Class)
	}
	if len(p.Children) == 0 {
		t.Fatalf("body paragraph has no children")
	}
	txt, ok := p.Children[0].(view.Text)
	if !ok {
		t.Fatalf("body paragraph child = %T, want view.Text", p.Children[0])
	}
	if txt.Value != bodyText {
		t.Errorf("body text = %q, want %q", txt.Value, bodyText)
	}
}

// TestStrip_BodyNonEmptyYields3Children verifies that a non-empty Body
// produces 3 inner children: heading + body paragraph + CTA link.
func TestStrip_BodyNonEmptyYields3Children(t *testing.T) {
	n := ctastrip.Strip(ctastrip.CTAStripOpts{
		Heading:  "Headline",
		Body:     "Supporting copy.",
		CTALabel: "Go",
		CTAHref:  "/go",
	})
	outer := asSection(t, n)
	inner := innerSection(t, outer)
	if len(inner.Children) != 3 {
		t.Errorf("inner.Children count = %d, want 3 (heading + body + link)", len(inner.Children))
	}
}

// --- CTA link rendering ---

// TestStrip_CTAPrimaryClass verifies that the CTA link always carries the
// "ctastrip-cta--primary" modifier class regardless of other opts.
func TestStrip_CTAPrimaryClass(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts ctastrip.CTAStripOpts
	}{
		{"no-body", ctastrip.CTAStripOpts{Heading: "H", CTALabel: "CTA", CTAHref: "/"}},
		{"with-body", ctastrip.CTAStripOpts{Heading: "H", Body: "B", CTALabel: "CTA", CTAHref: "/"}},
		{"mobile-stack", ctastrip.CTAStripOpts{Heading: "H", CTALabel: "CTA", CTAHref: "/", MobileStack: true}},
		{"no-anim", ctastrip.CTAStripOpts{Heading: "H", CTALabel: "CTA", CTAHref: "/", NoAnim: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			outer := asSection(t, ctastrip.Strip(tc.opts))
			inner := innerSection(t, outer)
			lnk := findLink(t, inner.Children)
			if !strings.Contains(lnk.Class, "ctastrip-cta--primary") {
				t.Errorf("link class %q: want ctastrip-cta--primary", lnk.Class)
			}
		})
	}
}

// TestStrip_CTAHrefAndLabel verifies that CTAHref and CTALabel propagate
// to the view.Link.Href and view.Link.Label fields respectively.
func TestStrip_CTAHrefAndLabel(t *testing.T) {
	const href = "/get-started"
	const label = "Get started today"
	n := ctastrip.Strip(ctastrip.CTAStripOpts{
		Heading:  "Join thousands of teams",
		CTALabel: label,
		CTAHref:  href,
	})
	outer := asSection(t, n)
	inner := innerSection(t, outer)
	lnk := findLink(t, inner.Children)
	if lnk.Href != href {
		t.Errorf("link.Href = %q, want %q", lnk.Href, href)
	}
	if lnk.Label != label {
		t.Errorf("link.Label = %q, want %q", lnk.Label, label)
	}
}

// --- Mobile-collapse modifier ---

// TestStrip_MobileStackAddsModifier verifies that MobileStack: true adds
// "ctastrip--mobile-stack" to the band wrapper class.
func TestStrip_MobileStackAddsModifier(t *testing.T) {
	n := ctastrip.Strip(ctastrip.CTAStripOpts{
		Heading:     "Go mobile",
		CTALabel:    "Download",
		CTAHref:     "/download",
		MobileStack: true,
	})
	outer := asSection(t, n)
	if !strings.Contains(outer.Class, "ctastrip--mobile-stack") {
		t.Errorf("wrapper class %q: want ctastrip--mobile-stack", outer.Class)
	}
}

// TestStrip_MobileStackAbsentByDefault verifies that MobileStack: false
// (zero value) does NOT add "ctastrip--mobile-stack".
func TestStrip_MobileStackAbsentByDefault(t *testing.T) {
	n := ctastrip.Strip(ctastrip.CTAStripOpts{
		Heading:  "No mobile modifier",
		CTALabel: "CTA",
		CTAHref:  "/cta",
	})
	outer := asSection(t, n)
	if strings.Contains(outer.Class, "ctastrip--mobile-stack") {
		t.Errorf("wrapper class %q: ctastrip--mobile-stack must not appear when MobileStack is false", outer.Class)
	}
}

// TestStrip_MobileOverflowGuardAlwaysPresent is the regression test for #832.
// It asserts that Strip always emits a defensive mobile overflow-safe style
// block regardless of MobileStack, so a fixed-row layout (MobileStack: false)
// cannot produce horizontal scroll at ≤767.98px.
func TestStrip_MobileOverflowGuardAlwaysPresent(t *testing.T) {
	for _, tc := range []struct {
		name        string
		mobileStack bool
	}{
		{"MobileStack false (default)", false},
		{"MobileStack true", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			outer := asSection(t, ctastrip.Strip(ctastrip.CTAStripOpts{
				Heading:     "Headline",
				CTALabel:    "CTA",
				CTAHref:     "/cta",
				MobileStack: tc.mobileStack,
			}))
			rh, ok := findRawHTML(outer.Children)
			if !ok {
				t.Fatalf("no RawHTML child found — defensive mobile style guard is missing")
			}
			if !strings.Contains(rh.HTML, "767.98px") {
				t.Errorf("mobile guard HTML %q: expected 767.98px breakpoint", rh.HTML)
			}
			if !strings.Contains(rh.HTML, "overflow-x:hidden") {
				t.Errorf("mobile guard HTML %q: expected overflow-x:hidden rule", rh.HTML)
			}
			if !strings.Contains(rh.HTML, "flex-wrap:wrap") {
				t.Errorf("mobile guard HTML %q: expected flex-wrap:wrap rule", rh.HTML)
			}
			if !strings.Contains(rh.HTML, "ctastrip-inner") {
				t.Errorf("mobile guard HTML %q: expected .ctastrip-inner selector", rh.HTML)
			}
		})
	}
}

// --- Reduced-motion / no-anim modifier ---

// TestStrip_NoAnimAddsModifier verifies that NoAnim: true adds
// "ctastrip--no-anim" to the band wrapper class.
func TestStrip_NoAnimAddsModifier(t *testing.T) {
	n := ctastrip.Strip(ctastrip.CTAStripOpts{
		Heading:  "Quiet mode",
		CTALabel: "Enter",
		CTAHref:  "/enter",
		NoAnim:   true,
	})
	outer := asSection(t, n)
	if !strings.Contains(outer.Class, "ctastrip--no-anim") {
		t.Errorf("wrapper class %q: want ctastrip--no-anim", outer.Class)
	}
}

// TestStrip_NoAnimAbsentByDefault verifies that NoAnim: false (zero value)
// does NOT add "ctastrip--no-anim".
func TestStrip_NoAnimAbsentByDefault(t *testing.T) {
	n := ctastrip.Strip(ctastrip.CTAStripOpts{
		Heading:  "Animated mode",
		CTALabel: "CTA",
		CTAHref:  "/cta",
	})
	outer := asSection(t, n)
	if strings.Contains(outer.Class, "ctastrip--no-anim") {
		t.Errorf("wrapper class %q: ctastrip--no-anim must not appear when NoAnim is false", outer.Class)
	}
}

// TestStrip_NoAnimAndMobileStackCombine verifies that NoAnim and MobileStack
// can both be true simultaneously, producing both modifier classes.
func TestStrip_NoAnimAndMobileStackCombine(t *testing.T) {
	n := ctastrip.Strip(ctastrip.CTAStripOpts{
		Heading:     "Both modifiers",
		CTALabel:    "CTA",
		CTAHref:     "/cta",
		MobileStack: true,
		NoAnim:      true,
	})
	outer := asSection(t, n)
	if !strings.Contains(outer.Class, "ctastrip--mobile-stack") {
		t.Errorf("wrapper class %q: want ctastrip--mobile-stack", outer.Class)
	}
	if !strings.Contains(outer.Class, "ctastrip--no-anim") {
		t.Errorf("wrapper class %q: want ctastrip--no-anim", outer.Class)
	}
}

// --- Additional Class suffix ---

// TestStrip_ExtraClassAppended verifies that a non-empty CTAStripOpts.Class
// value is appended to the wrapper's class string.
func TestStrip_ExtraClassAppended(t *testing.T) {
	n := ctastrip.Strip(ctastrip.CTAStripOpts{
		Heading:  "Headline",
		CTALabel: "CTA",
		CTAHref:  "/cta",
		Class:    "my-spacing-override",
	})
	outer := asSection(t, n)
	if !strings.Contains(outer.Class, "my-spacing-override") {
		t.Errorf("wrapper class %q: want extra class 'my-spacing-override'", outer.Class)
	}
	// Base class must still be present.
	if !strings.Contains(outer.Class, "ctastrip") {
		t.Errorf("wrapper class %q: base 'ctastrip' class lost after extra class appended", outer.Class)
	}
}

// --- Helper functions ---

// TestHeadingClass verifies HeadingClass() returns the expected scoped name.
func TestHeadingClass(t *testing.T) {
	got := ctastrip.HeadingClass()
	if got != "ctastrip-heading" {
		t.Errorf("HeadingClass() = %q, want ctastrip-heading", got)
	}
}

// TestCTAClass verifies CTAClass() returns the expected scoped names.
func TestCTAClass(t *testing.T) {
	got := ctastrip.CTAClass()
	if !strings.Contains(got, "ctastrip-cta") {
		t.Errorf("CTAClass() = %q: want ctastrip-cta", got)
	}
	if !strings.Contains(got, "ctastrip-cta--primary") {
		t.Errorf("CTAClass() = %q: want ctastrip-cta--primary", got)
	}
}
