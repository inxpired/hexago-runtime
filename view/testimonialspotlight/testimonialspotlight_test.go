package testimonialspotlight_test

import (
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/testimonialspotlight"
)

// asSection unwraps n as a view.Section, failing the test if the
// underlying type differs. Spotlight always returns view.Section at the
// outermost level; this helper makes the type assertion noise-free.
func asSection(t *testing.T, n view.Node) view.Section {
	t.Helper()
	s, ok := n.(view.Section)
	if !ok {
		t.Fatalf("expected view.Section, got %T", n)
	}
	return s
}

// findSection returns the first view.Section found in nodes whose Class
// contains the given substring, or fails the test if none is found.
func findSection(t *testing.T, nodes []view.Node, classSubstr string) view.Section {
	t.Helper()
	for _, n := range nodes {
		if s, ok := n.(view.Section); ok {
			if strings.Contains(s.Class, classSubstr) {
				return s
			}
		}
	}
	t.Fatalf("no view.Section with class %q found among %d children", classSubstr, len(nodes))
	return view.Section{}
}

// findParagraph returns the first view.Paragraph found in nodes whose
// Class contains the given substring, or fails the test if none is found.
func findParagraph(t *testing.T, nodes []view.Node, classSubstr string) view.Paragraph {
	t.Helper()
	for _, n := range nodes {
		if p, ok := n.(view.Paragraph); ok {
			if strings.Contains(p.Class, classSubstr) {
				return p
			}
		}
	}
	t.Fatalf("no view.Paragraph with class %q found among %d children", classSubstr, len(nodes))
	return view.Paragraph{}
}

// paragraphText extracts the concatenated text values from a
// view.Paragraph's children.
func paragraphText(t *testing.T, p view.Paragraph) string {
	t.Helper()
	var b strings.Builder
	for _, c := range p.Children {
		if txt, ok := c.(view.Text); ok {
			b.WriteString(txt.Value)
		}
	}
	return b.String()
}

// TestSpotlight_WrapperClass_DefaultAnim verifies that a zero-value
// NoAnim produces the animation modifier class on the outer wrapper.
func TestSpotlight_WrapperClass_DefaultAnim(t *testing.T) {
	n := testimonialspotlight.Spotlight(testimonialspotlight.SpotlightOpts{
		Quote: "Great product.",
		Name:  "Alice",
	})
	s := asSection(t, n)

	if !strings.Contains(s.Class, "testimonialspotlight-wrap") {
		t.Errorf("wrapper class %q: want testimonialspotlight-wrap", s.Class)
	}
	if !strings.Contains(s.Class, "testimonialspotlight-wrap--anim") {
		t.Errorf("wrapper class %q: want testimonialspotlight-wrap--anim (default NoAnim=false)", s.Class)
	}
	if strings.Contains(s.Class, "no-anim") {
		t.Errorf("wrapper class %q: must NOT contain no-anim when NoAnim=false", s.Class)
	}
}

// TestSpotlight_WrapperClass_NoAnim verifies that NoAnim:true suppresses
// the --anim modifier and adds the .no-anim utility class.
func TestSpotlight_WrapperClass_NoAnim(t *testing.T) {
	n := testimonialspotlight.Spotlight(testimonialspotlight.SpotlightOpts{
		Quote:  "Great product.",
		Name:   "Alice",
		NoAnim: true,
	})
	s := asSection(t, n)

	if !strings.Contains(s.Class, "testimonialspotlight-wrap") {
		t.Errorf("wrapper class %q: want testimonialspotlight-wrap", s.Class)
	}
	if strings.Contains(s.Class, "--anim") {
		t.Errorf("wrapper class %q: must NOT contain --anim when NoAnim=true", s.Class)
	}
	if !strings.Contains(s.Class, "no-anim") {
		t.Errorf("wrapper class %q: want no-anim when NoAnim=true", s.Class)
	}
}

// TestSpotlight_QuoteText verifies that the pull-quote body renders as a
// view.Paragraph with class "testimonialspotlight-quote" containing the
// supplied text.
func TestSpotlight_QuoteText(t *testing.T) {
	const wantQuote = "Hexago cut our service bootstrap from two weeks to a single afternoon."
	n := testimonialspotlight.Spotlight(testimonialspotlight.SpotlightOpts{
		Quote: wantQuote,
		Name:  "Maya Sutanto",
	})
	s := asSection(t, n)

	p := findParagraph(t, s.Children, "testimonialspotlight-quote")
	got := paragraphText(t, p)
	if got != wantQuote {
		t.Errorf("quote text = %q, want %q", got, wantQuote)
	}
}

// TestSpotlight_AttributionName verifies that the Name field renders
// inside a "testimonialspotlight-name" paragraph within the attribution
// block.
func TestSpotlight_AttributionName(t *testing.T) {
	const wantName = "Maya Sutanto"
	n := testimonialspotlight.Spotlight(testimonialspotlight.SpotlightOpts{
		Quote: "A quote.",
		Name:  wantName,
	})
	s := asSection(t, n)

	attrBlock := findSection(t, s.Children, "testimonialspotlight-attr")
	attrTextBlock := findSection(t, attrBlock.Children, "testimonialspotlight-attr-text")
	namePara := findParagraph(t, attrTextBlock.Children, "testimonialspotlight-name")
	got := paragraphText(t, namePara)
	if got != wantName {
		t.Errorf("name text = %q, want %q", got, wantName)
	}
}

// TestSpotlight_AttributionRole_Present verifies that a non-empty Role
// renders as a "testimonialspotlight-role" paragraph inside the
// attribution text block.
func TestSpotlight_AttributionRole_Present(t *testing.T) {
	const wantRole = "CTO, Arka Digital"
	n := testimonialspotlight.Spotlight(testimonialspotlight.SpotlightOpts{
		Quote: "A quote.",
		Name:  "Maya Sutanto",
		Role:  wantRole,
	})
	s := asSection(t, n)

	attrBlock := findSection(t, s.Children, "testimonialspotlight-attr")
	attrTextBlock := findSection(t, attrBlock.Children, "testimonialspotlight-attr-text")
	rolePara := findParagraph(t, attrTextBlock.Children, "testimonialspotlight-role")
	got := paragraphText(t, rolePara)
	if got != wantRole {
		t.Errorf("role text = %q, want %q", got, wantRole)
	}
}

// TestSpotlight_AttributionRole_Absent verifies that an empty Role
// produces no "testimonialspotlight-role" paragraph in the attribution
// text block.
func TestSpotlight_AttributionRole_Absent(t *testing.T) {
	n := testimonialspotlight.Spotlight(testimonialspotlight.SpotlightOpts{
		Quote: "A quote.",
		Name:  "Alice",
		Role:  "", // empty — omitted
	})
	s := asSection(t, n)

	attrBlock := findSection(t, s.Children, "testimonialspotlight-attr")
	attrTextBlock := findSection(t, attrBlock.Children, "testimonialspotlight-attr-text")

	for _, c := range attrTextBlock.Children {
		if p, ok := c.(view.Paragraph); ok {
			if strings.Contains(p.Class, "testimonialspotlight-role") {
				t.Errorf("empty Role must not emit a role paragraph; got class %q", p.Class)
			}
		}
	}
}

// TestSpotlight_Avatar_Present verifies that a non-empty AvatarSrc
// renders a view.Image with class "testimonialspotlight-avatar" and the
// correct Src and Alt inside the attribution block.
func TestSpotlight_Avatar_Present(t *testing.T) {
	const wantSrc = "/img/maya.webp"
	const wantAlt = "Portrait of Maya Sutanto"
	n := testimonialspotlight.Spotlight(testimonialspotlight.SpotlightOpts{
		Quote:     "A quote.",
		Name:      "Maya Sutanto",
		AvatarSrc: wantSrc,
		AvatarAlt: wantAlt,
	})
	s := asSection(t, n)

	attrBlock := findSection(t, s.Children, "testimonialspotlight-attr")

	var img view.Image
	var found bool
	for _, c := range attrBlock.Children {
		if i, ok := c.(view.Image); ok {
			if strings.Contains(i.Class, "testimonialspotlight-avatar") {
				img = i
				found = true
				break
			}
		}
	}
	if !found {
		t.Fatalf("no view.Image with class testimonialspotlight-avatar in attr block")
	}
	if img.Src != wantSrc {
		t.Errorf("avatar Src = %q, want %q", img.Src, wantSrc)
	}
	if img.Alt != wantAlt {
		t.Errorf("avatar Alt = %q, want %q", img.Alt, wantAlt)
	}
}

// TestSpotlight_Avatar_Absent verifies that an empty AvatarSrc produces
// no view.Image node in the attribution block.
func TestSpotlight_Avatar_Absent(t *testing.T) {
	n := testimonialspotlight.Spotlight(testimonialspotlight.SpotlightOpts{
		Quote:     "A quote.",
		Name:      "Bob",
		AvatarSrc: "", // omitted
	})
	s := asSection(t, n)

	attrBlock := findSection(t, s.Children, "testimonialspotlight-attr")
	for _, c := range attrBlock.Children {
		if _, ok := c.(view.Image); ok {
			t.Errorf("empty AvatarSrc must not emit a view.Image node")
		}
	}
}

// TestSpotlight_Avatar_LazyLoading verifies that the avatar image carries
// loading="lazy" for performance.
func TestSpotlight_Avatar_LazyLoading(t *testing.T) {
	n := testimonialspotlight.Spotlight(testimonialspotlight.SpotlightOpts{
		Quote:     "A quote.",
		Name:      "Maya",
		AvatarSrc: "/img/maya.webp",
		AvatarAlt: "Portrait",
	})
	s := asSection(t, n)

	attrBlock := findSection(t, s.Children, "testimonialspotlight-attr")
	for _, c := range attrBlock.Children {
		if img, ok := c.(view.Image); ok {
			if img.Loading != "lazy" {
				t.Errorf("avatar loading = %q, want \"lazy\"", img.Loading)
			}
			return
		}
	}
	t.Fatalf("no view.Image found in attr block")
}

// TestSpotlight_ScopedClassNames verifies that every emitted class name
// on the outer wrapper and its immediate Section children carries the
// "testimonialspotlight-" prefix (scoping invariant).
func TestSpotlight_ScopedClassNames(t *testing.T) {
	n := testimonialspotlight.Spotlight(testimonialspotlight.SpotlightOpts{
		Quote:     "A quote.",
		Name:      "Maya",
		Role:      "CTO",
		AvatarSrc: "/img/maya.webp",
		AvatarAlt: "Portrait",
		NoAnim:    false,
	})
	outer := asSection(t, n)

	// Check outer wrapper: every non-utility class must be scoped.
	for part := range strings.FieldsSeq(outer.Class) {
		if part == "no-anim" {
			continue // utility class allowed
		}
		if !strings.HasPrefix(part, "testimonialspotlight-") {
			t.Errorf("outer class part %q does not have testimonialspotlight- prefix", part)
		}
	}

	// Check immediate Section children.
	for _, c := range outer.Children {
		if sec, ok := c.(view.Section); ok {
			for part := range strings.FieldsSeq(sec.Class) {
				if !strings.HasPrefix(part, "testimonialspotlight-") {
					t.Errorf("child section class part %q does not have testimonialspotlight- prefix", part)
				}
			}
		}
	}
}

// TestSpotlight_MaxWidthClass verifies that the outer wrapper carries the
// "testimonialspotlight-wrap" class which consumer CSS maps to a
// max-width prose constraint.
func TestSpotlight_MaxWidthClass(t *testing.T) {
	n := testimonialspotlight.Spotlight(testimonialspotlight.SpotlightOpts{
		Quote: "A quote.",
		Name:  "Alice",
	})
	s := asSection(t, n)

	if !strings.Contains(s.Class, "testimonialspotlight-wrap") {
		t.Errorf("wrapper class %q: want testimonialspotlight-wrap (max-width prose constraint hook)", s.Class)
	}
}

// TestSpotlight_IRNodesOnly verifies that Spotlight returns typed IR nodes
// for content composition. The package contract is: the scoped <style>
// block (depth 1, first child) is the ONLY allowed view.RawHTML; all
// content children (quote paragraph, attr block, name, role, avatar) must
// be typed IR nodes. This allows the package to self-emit reduced-motion
// CSS while still prohibiting ad-hoc raw-HTML content injection.
func TestSpotlight_IRNodesOnly(t *testing.T) {
	n := testimonialspotlight.Spotlight(testimonialspotlight.SpotlightOpts{
		Quote:     "A quote.",
		Name:      "Alice",
		Role:      "Engineer",
		AvatarSrc: "/img/alice.webp",
		AvatarAlt: "Portrait",
	})

	outer := asSection(t, n)

	// The first child must be the scoped <style> RawHTML block.
	if len(outer.Children) == 0 {
		t.Fatal("outer has no children; expected at least the scoped <style> block")
	}
	styleNode, ok := outer.Children[0].(view.RawHTML)
	if !ok {
		t.Fatalf("outer.Children[0] = %T, want view.RawHTML (scoped <style>)", outer.Children[0])
	}
	if !strings.Contains(styleNode.HTML, "<style>") {
		t.Errorf("first child RawHTML %q: want scoped <style> block", styleNode.HTML)
	}

	// All remaining children (indices 1+) must be typed IR nodes — no raw HTML.
	var checkNoRawHTML func(nodes []view.Node, depth int)
	checkNoRawHTML = func(nodes []view.Node, depth int) {
		for _, node := range nodes {
			if _, ok := node.(view.RawHTML); ok {
				t.Errorf("depth %d: found view.RawHTML in content tree — only the scoped <style> at depth-1 is allowed", depth)
			}
			switch v := node.(type) {
			case view.Section:
				checkNoRawHTML(v.Children, depth+1)
			case view.Paragraph:
				checkNoRawHTML(v.Children, depth+1)
			}
		}
	}
	checkNoRawHTML(outer.Children[1:], 1)
}

// TestSpotlight_ReducedMotion_NoAnimClass verifies the no-anim class
// allows CSS prefers-reduced-motion rules to suppress animation without
// requiring a media query in test environments.
func TestSpotlight_ReducedMotion_NoAnimClass(t *testing.T) {
	n := testimonialspotlight.Spotlight(testimonialspotlight.SpotlightOpts{
		Quote:  "A quote.",
		Name:   "Alice",
		NoAnim: true,
	})
	s := asSection(t, n)

	if !strings.Contains(s.Class, "no-anim") {
		t.Errorf("wrapper class %q: want no-anim when NoAnim=true for reduced-motion headless contexts", s.Class)
	}
}

// TestSpotlight_MobileCollapseHook verifies the wrapper carries the
// "testimonialspotlight-wrap" hook which consumer CSS uses for the
// ≤767.98px mobile-collapse rule (padding / font-size reduction).
func TestSpotlight_MobileCollapseHook(t *testing.T) {
	// The mobile collapse is a CSS rule; the Go layer only needs to
	// ensure the hook class is present so the rule can attach.
	n := testimonialspotlight.Spotlight(testimonialspotlight.SpotlightOpts{
		Quote: "A quote.",
		Name:  "Alice",
	})
	s := asSection(t, n)

	if !strings.Contains(s.Class, "testimonialspotlight-wrap") {
		t.Errorf("wrapper class %q missing testimonialspotlight-wrap mobile-collapse hook", s.Class)
	}
}

// TestSpotlight_SectionTag_IsDiv verifies that the outer wrapper is a
// SectionDiv (not section/article/etc.) per the anatomy spec.
func TestSpotlight_SectionTag_IsDiv(t *testing.T) {
	n := testimonialspotlight.Spotlight(testimonialspotlight.SpotlightOpts{
		Quote: "A quote.",
		Name:  "Alice",
	})
	s := asSection(t, n)

	if s.Tag != view.SectionDiv {
		t.Errorf("outer tag = %q, want SectionDiv", s.Tag)
	}
}

// TestSpotlight_FullComposition runs the canonical usage example from the
// package godoc and verifies the full structural shape: wrapper → quote
// paragraph → attr block (avatar + attr-text (name + role)).
func TestSpotlight_FullComposition(t *testing.T) {
	n := testimonialspotlight.Spotlight(testimonialspotlight.SpotlightOpts{
		Quote:     "Hexago cut our service bootstrap from two weeks to a single afternoon.",
		Name:      "Maya Sutanto",
		Role:      "CTO, Arka Digital",
		AvatarSrc: "/img/team/maya.webp",
		AvatarAlt: "Portrait of Maya Sutanto",
	})

	outer := asSection(t, n)

	// Should have exactly 3 children: scoped <style> + quote paragraph + attr block.
	if len(outer.Children) != 3 {
		t.Fatalf("outer children = %d, want 3 (style + quote + attr block)", len(outer.Children))
	}

	// First child: scoped <style> RawHTML block.
	styleNode, ok := outer.Children[0].(view.RawHTML)
	if !ok {
		t.Fatalf("first child = %T, want view.RawHTML (scoped <style>)", outer.Children[0])
	}
	if !strings.Contains(styleNode.HTML, "<style>") {
		t.Errorf("first child RawHTML %q: want scoped <style> block", styleNode.HTML)
	}

	// Second child: quote paragraph.
	quotePara, ok := outer.Children[1].(view.Paragraph)
	if !ok {
		t.Fatalf("second child = %T, want view.Paragraph", outer.Children[1])
	}
	if !strings.Contains(quotePara.Class, "testimonialspotlight-quote") {
		t.Errorf("quote paragraph class = %q, want testimonialspotlight-quote", quotePara.Class)
	}

	// Third child: attr block (Section).
	attrBlock, ok := outer.Children[2].(view.Section)
	if !ok {
		t.Fatalf("third child = %T, want view.Section", outer.Children[2])
	}
	if !strings.Contains(attrBlock.Class, "testimonialspotlight-attr") {
		t.Errorf("attr block class = %q, want testimonialspotlight-attr", attrBlock.Class)
	}

	// Attr block: avatar + attr-text.
	if len(attrBlock.Children) != 2 {
		t.Fatalf("attr block children = %d, want 2 (avatar + attr-text)", len(attrBlock.Children))
	}
	if _, ok := attrBlock.Children[0].(view.Image); !ok {
		t.Errorf("first attr child = %T, want view.Image (avatar)", attrBlock.Children[0])
	}
	attrText, ok := attrBlock.Children[1].(view.Section)
	if !ok {
		t.Fatalf("second attr child = %T, want view.Section (attr-text)", attrBlock.Children[1])
	}

	// Attr-text: name + role.
	if len(attrText.Children) != 2 {
		t.Fatalf("attr-text children = %d, want 2 (name + role)", len(attrText.Children))
	}
}

// ─────────────────────── wrapper semantics regression backstop (#950) ─────────────────────────

// TestSpotlight_WrapperRole_None is the regression backstop for issue #950.
// The package godoc previously claimed the outer wrapper carried
// ARIA role="blockquote" (via [view.SectionDiv] + [view.RoleSection]).
// This was triply wrong: no Role was set, RoleSection resolves to "region"
// (not "blockquote"), and "blockquote" is not a valid WAI-ARIA role.
//
// The outer wrapper is a plain <div> with no role attribute.
// This test pins that invariant so godoc-rot of this kind cannot recur:
// if code ever sets a role on the outer wrapper, this test fails and the
// godoc must be updated to match — never the other way around.
func TestSpotlight_WrapperRole_None(t *testing.T) {
	n := testimonialspotlight.Spotlight(testimonialspotlight.SpotlightOpts{
		Quote: "A quote.",
		Name:  "Alice",
	})
	s := asSection(t, n)

	if s.Role != "" {
		t.Errorf("outer wrapper Role = %q, want empty (no ARIA role emitted on the wrapper — see godoc #Accessibility)", s.Role)
	}
	if s.Tag != view.SectionDiv {
		t.Errorf("outer wrapper Tag = %q, want view.SectionDiv", s.Tag)
	}
}

// ─────────────────────────── reduced-motion CSS guard (#817) ───────────────────────────

// TestSpotlight_CSS_ReducedMotion_GuardsTransitionAndAnimation asserts that
// the scoped <style> block emitted by Spotlight contains a
// prefers-reduced-motion: reduce media query that neutralises BOTH
// transition AND animation on the --anim modifier class.
// This is the regression backstop for issue #817.
func TestSpotlight_CSS_ReducedMotion_GuardsTransitionAndAnimation(t *testing.T) {
	n := testimonialspotlight.Spotlight(testimonialspotlight.SpotlightOpts{
		Quote: "A quote.",
		Name:  "Alice",
	})
	outer := asSection(t, n)

	if len(outer.Children) == 0 {
		t.Fatal("outer has no children; expected scoped <style> block")
	}
	styleNode, ok := outer.Children[0].(view.RawHTML)
	if !ok {
		t.Fatalf("outer.Children[0] = %T, want view.RawHTML (scoped <style>)", outer.Children[0])
	}
	if !strings.Contains(styleNode.HTML, "prefers-reduced-motion") {
		t.Errorf("scoped style missing prefers-reduced-motion; style=%s", styleNode.HTML)
	}
	// Both transition and animation must be zeroed — not just animation.
	if !strings.Contains(styleNode.HTML, "transition") {
		t.Errorf("prefers-reduced-motion block must zero transition; style=%s", styleNode.HTML)
	}
	if !strings.Contains(styleNode.HTML, "animation") {
		t.Errorf("prefers-reduced-motion block must zero animation; style=%s", styleNode.HTML)
	}
}

// TestSpotlight_CSS_NoAnimHook_ZeroesMotion asserts that the scoped CSS
// emitted by Spotlight contains a .no-anim rule that zeroes motion on
// the wrapper — the hook must be wired, not just named as a class.
func TestSpotlight_CSS_NoAnimHook_ZeroesMotion(t *testing.T) {
	n := testimonialspotlight.Spotlight(testimonialspotlight.SpotlightOpts{
		Quote:  "A quote.",
		Name:   "Alice",
		NoAnim: true,
	})
	outer := asSection(t, n)

	if len(outer.Children) == 0 {
		t.Fatal("outer has no children; expected scoped <style> block")
	}
	styleNode, ok := outer.Children[0].(view.RawHTML)
	if !ok {
		t.Fatalf("outer.Children[0] = %T, want view.RawHTML (scoped <style>)", outer.Children[0])
	}
	if !strings.Contains(styleNode.HTML, ".no-anim") {
		t.Errorf("scoped style missing .no-anim rule; style=%s", styleNode.HTML)
	}
	// The .no-anim rule must zero both transition and animation.
	noAnimIdx := strings.Index(styleNode.HTML, ".no-anim")
	if noAnimIdx < 0 {
		t.Fatalf(".no-anim not found in style block: %s", styleNode.HTML)
	}
	noAnimRule := styleNode.HTML[noAnimIdx:]
	if !strings.Contains(noAnimRule, "transition") {
		t.Errorf(".no-anim rule must zero transition; rule context=%s", noAnimRule)
	}
	if !strings.Contains(noAnimRule, "animation") {
		t.Errorf(".no-anim rule must zero animation; rule context=%s", noAnimRule)
	}
}

// TestSpotlight_SpotlightScopedCSS_ContainsReducedMotion asserts that the
// exported SpotlightScopedCSS constant (for global-stylesheet callers)
// contains the prefers-reduced-motion guard with both transition and animation.
func TestSpotlight_SpotlightScopedCSS_ContainsReducedMotion(t *testing.T) {
	css := testimonialspotlight.SpotlightScopedCSS
	if !strings.Contains(css, "prefers-reduced-motion") {
		t.Errorf("SpotlightScopedCSS missing prefers-reduced-motion; css=%s", css)
	}
	if !strings.Contains(css, "transition") {
		t.Errorf("SpotlightScopedCSS missing transition in reduced-motion block; css=%s", css)
	}
	if !strings.Contains(css, "animation") {
		t.Errorf("SpotlightScopedCSS missing animation in reduced-motion block; css=%s", css)
	}
}

// TestSpotlight_FullComposition_NoRoleNoAvatar verifies the structure
// when both Role and AvatarSrc are empty: the attr-text has only the
// name paragraph and the attr block has only the attr-text child.
func TestSpotlight_FullComposition_NoRoleNoAvatar(t *testing.T) {
	n := testimonialspotlight.Spotlight(testimonialspotlight.SpotlightOpts{
		Quote: "Simple quote.",
		Name:  "Alice",
	})
	outer := asSection(t, n)

	attrBlock := findSection(t, outer.Children, "testimonialspotlight-attr")

	// Only one child in attr block: the attr-text section (no avatar).
	if len(attrBlock.Children) != 1 {
		t.Fatalf("attr block children = %d, want 1 (no avatar)", len(attrBlock.Children))
	}
	attrText, ok := attrBlock.Children[0].(view.Section)
	if !ok {
		t.Fatalf("attr child = %T, want view.Section (attr-text)", attrBlock.Children[0])
	}

	// Only one child in attr-text: the name paragraph (no role).
	if len(attrText.Children) != 1 {
		t.Fatalf("attr-text children = %d, want 1 (no role)", len(attrText.Children))
	}
	namePara, ok := attrText.Children[0].(view.Paragraph)
	if !ok {
		t.Fatalf("attr-text child = %T, want view.Paragraph (name)", attrText.Children[0])
	}
	if !strings.Contains(namePara.Class, "testimonialspotlight-name") {
		t.Errorf("name para class = %q, want testimonialspotlight-name", namePara.Class)
	}
}

// ─────────────────────────── §6 mobile-collapse ledger pin (#2676) ───────────────────────────

// TestSpotlight_ScopedCSS_NoMobileCollapseRule is the regression backstop for
// issue #2676 (mobile-collapse half REFUTED by adversarial verify). The package
// does not self-emit a mobile-collapse rule; the
// consumer's stylesheet owns that rule. This test pins the invariant that the
// self-emitted <style> block does NOT include a max-width mobile-collapse rule —
// if it ever does, the test fails and this n/a ledger entry must be revisited.
func TestSpotlight_ScopedCSS_NoMobileCollapseRule(t *testing.T) {
	n := testimonialspotlight.Spotlight(testimonialspotlight.SpotlightOpts{
		Quote: "A quote.",
		Name:  "Alice",
	})
	outer := asSection(t, n)

	if len(outer.Children) == 0 {
		t.Fatal("outer has no children; expected scoped <style> block")
	}
	styleNode, ok := outer.Children[0].(view.RawHTML)
	if !ok {
		t.Fatalf("outer.Children[0] = %T, want view.RawHTML (scoped <style>)", outer.Children[0])
	}
	// The self-emitted block must cover only reduced-motion and .no-anim
	// (the self-emitter duties for this component). A max-width mobile-collapse rule
	// here would contradict that contract.
	if strings.Contains(styleNode.HTML, "max-width") {
		t.Errorf("spotlightScopedCSS must NOT emit a max-width mobile-collapse rule "+
			"(§6 ledger marks this component n/a — consumer CSS owns it); "+
			"style=%s", styleNode.HTML)
	}
}

// TestSpotlight_SpotlightScopedCSS_ExportedConstantNoMobileCollapse verifies
// that the exported SpotlightScopedCSS constant (for global-stylesheet callers)
// also excludes the mobile-collapse rule, consistent with the §6 n/a entry.
func TestSpotlight_SpotlightScopedCSS_ExportedConstantNoMobileCollapse(t *testing.T) {
	if strings.Contains(testimonialspotlight.SpotlightScopedCSS, "max-width") {
		t.Errorf("SpotlightScopedCSS must not contain a max-width mobile-collapse rule (§6 n/a)")
	}
}
