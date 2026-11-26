package alternatingrows_test

import (
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/alternatingrows"
)

// asSection extracts the view.Section from n, failing the test if n is
// not a view.Section.
func asSection(t *testing.T, n view.Node) view.Section {
	t.Helper()
	s, ok := n.(view.Section)
	if !ok {
		t.Fatalf("expected view.Section, got %T", n)
	}
	return s
}

// findSection returns the first view.Section child whose Class contains
// classFragment, failing the test if none is found.
func findSection(t *testing.T, children []view.Node, classFragment string) view.Section {
	t.Helper()
	for _, c := range children {
		s, ok := c.(view.Section)
		if ok && strings.Contains(s.Class, classFragment) {
			return s
		}
	}
	t.Fatalf("no Section with class containing %q among %d children", classFragment, len(children))
	return view.Section{}
}

// findHeading returns the first view.Heading found in nodes.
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

// findLink returns the first view.Link found in nodes, failing the test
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

// TestRow_DefaultFlipFalse verifies that a Row with zero-value Flip
// (false) carries "alternatingrows-row" but NOT "alternatingrows-row--flip".
func TestRow_DefaultFlipFalse(t *testing.T) {
	n := alternatingrows.Row(alternatingrows.RowOpts{
		Title: "Our Services",
	})
	s := asSection(t, n)

	if !strings.Contains(s.Class, "alternatingrows-row") {
		t.Errorf("class %q: want alternatingrows-row", s.Class)
	}
	if strings.Contains(s.Class, "alternatingrows-row--flip") {
		t.Errorf("class %q: must NOT contain alternatingrows-row--flip when Flip=false", s.Class)
	}
}

// TestRow_FlipTrue verifies that a Row with Flip=FlipTrue carries
// "alternatingrows-row--flip" on the wrapper.
func TestRow_FlipTrue(t *testing.T) {
	n := alternatingrows.Row(alternatingrows.RowOpts{
		Title: "Feature Right",
		Flip:  alternatingrows.FlipTrue,
	})
	s := asSection(t, n)

	if !strings.Contains(s.Class, "alternatingrows-row--flip") {
		t.Errorf("class %q: want alternatingrows-row--flip when Flip=FlipTrue", s.Class)
	}
}

// TestRow_FlipNilDefaultsToLeft verifies that a Row with Flip=nil (zero value)
// does not carry "alternatingrows-row--flip" (media on the left by default).
func TestRow_FlipNilDefaultsToLeft(t *testing.T) {
	n := alternatingrows.Row(alternatingrows.RowOpts{
		Title: "Default Left",
		Flip:  nil,
	})
	s := asSection(t, n)

	if strings.Contains(s.Class, "alternatingrows-row--flip") {
		t.Errorf("class %q: must NOT contain alternatingrows-row--flip when Flip=nil", s.Class)
	}
}

// TestRow_FlipFalseExplicitLeft verifies that a Row with Flip=FlipFalse also
// does not carry "alternatingrows-row--flip" (explicit force-left).
func TestRow_FlipFalseExplicitLeft(t *testing.T) {
	n := alternatingrows.Row(alternatingrows.RowOpts{
		Title: "Explicit Left",
		Flip:  alternatingrows.FlipFalse,
	})
	s := asSection(t, n)

	if strings.Contains(s.Class, "alternatingrows-row--flip") {
		t.Errorf("class %q: must NOT contain alternatingrows-row--flip when Flip=FlipFalse", s.Class)
	}
}

// TestRow_NoAnimClass verifies that the "no-anim" class is always present
// on the row wrapper (reduced-motion headless variant contract).
func TestRow_NoAnimClass(t *testing.T) {
	for _, flip := range []*bool{nil, alternatingrows.FlipFalse, alternatingrows.FlipTrue} {
		n := alternatingrows.Row(alternatingrows.RowOpts{
			Title: "Row",
			Flip:  flip,
		})
		s := asSection(t, n)
		if !strings.Contains(s.Class, "no-anim") {
			t.Errorf("flip=%v: class %q: want no-anim (reduced-motion headless variant)", flip, s.Class)
		}
	}
}

// TestRow_ScopedClassNames verifies that all alternatingrows-specific
// class parts carry the "alternatingrows-" prefix.
func TestRow_ScopedClassNames(t *testing.T) {
	n := alternatingrows.Row(alternatingrows.RowOpts{
		Title: "Scoped",
		Body:  "Body text",
		CTA:   &alternatingrows.CTAOpts{Label: "Learn more", Href: "/more"},
	})
	s := asSection(t, n)

	for part := range strings.FieldsSeq(s.Class) {
		if part == "no-anim" {
			continue // the headless variant class is intentionally generic
		}
		if !strings.HasPrefix(part, "alternatingrows-") {
			t.Errorf("wrapper class part %q does not have alternatingrows- prefix", part)
		}
	}
}

// TestRow_TwoColumns verifies that a Row has the self-emitted <style> block
// plus two child sections: one media column and one text column.
// After #1115: Children[0]=style, Children[1]=media, Children[2]=text.
func TestRow_TwoColumns(t *testing.T) {
	n := alternatingrows.Row(alternatingrows.RowOpts{
		Title: "Two Columns",
		Media: view.Image{Src: "/img/a.webp", Alt: "Image"},
	})
	s := asSection(t, n)

	// After #1115: 3 children = style block + media column + text column.
	if len(s.Children) != 3 {
		t.Fatalf("expected 3 children (style+media+text), got %d", len(s.Children))
	}
	// First child must be the scoped <style> RawHTML block.
	if _, ok := s.Children[0].(view.RawHTML); !ok {
		t.Errorf("Children[0] = %T, want view.RawHTML (scoped <style>)", s.Children[0])
	}

	media := findSection(t, s.Children, "alternatingrows-media")
	text := findSection(t, s.Children, "alternatingrows-text")

	if len(media.Children) != 1 {
		t.Errorf("media column: expected 1 child, got %d", len(media.Children))
	}
	if len(text.Children) == 0 {
		t.Errorf("text column: expected at least 1 child")
	}
}

// TestRow_NilMediaEmitsEmptyMediaColumn verifies that a nil Media
// produces a media column wrapper with no children.
// After #1115: Row has style + media + text children (findSection still works).
func TestRow_NilMediaEmitsEmptyMediaColumn(t *testing.T) {
	n := alternatingrows.Row(alternatingrows.RowOpts{
		Title: "No Media",
		Media: nil,
	})
	s := asSection(t, n)
	media := findSection(t, s.Children, "alternatingrows-media")

	if len(media.Children) != 0 {
		t.Errorf("nil Media: expected 0 children in media column, got %d", len(media.Children))
	}
}

// TestRow_HeadingLevelDefault verifies that a zero TitleAs renders
// as heading level 2.
func TestRow_HeadingLevelDefault(t *testing.T) {
	n := alternatingrows.Row(alternatingrows.RowOpts{
		Title: "Default Heading",
	})
	s := asSection(t, n)
	text := findSection(t, s.Children, "alternatingrows-text")
	h := findHeading(t, text.Children)

	if h.Level != 2 {
		t.Errorf("default TitleAs: Level = %d, want 2", h.Level)
	}
}

// TestRow_HeadingLevel3 verifies that TitleAs=3 renders as heading level 3.
func TestRow_HeadingLevel3(t *testing.T) {
	n := alternatingrows.Row(alternatingrows.RowOpts{
		Title:   "H3 Heading",
		TitleAs: 3,
	})
	s := asSection(t, n)
	text := findSection(t, s.Children, "alternatingrows-text")
	h := findHeading(t, text.Children)

	if h.Level != 3 {
		t.Errorf("TitleAs=3: Level = %d, want 3", h.Level)
	}
}

// TestRow_HeadingLevelOutOfRangeFallsBackTo2 verifies that out-of-range
// TitleAs values (0, 1, 7, 100) all fall back to heading level 2.
func TestRow_HeadingLevelOutOfRangeFallsBackTo2(t *testing.T) {
	for _, level := range []int{0, 1, 7, 100} {
		n := alternatingrows.Row(alternatingrows.RowOpts{
			Title:   "Heading",
			TitleAs: level,
		})
		s := asSection(t, n)
		text := findSection(t, s.Children, "alternatingrows-text")
		h := findHeading(t, text.Children)
		if h.Level != 2 {
			t.Errorf("TitleAs=%d: Level = %d, want 2 (fallback)", level, h.Level)
		}
	}
}

// TestRow_BodyRendered verifies that a non-empty Body produces a
// paragraph child with class "alternatingrows-body" in the text column.
func TestRow_BodyRendered(t *testing.T) {
	n := alternatingrows.Row(alternatingrows.RowOpts{
		Title: "With Body",
		Body:  "Rich body copy goes here.",
	})
	s := asSection(t, n)
	text := findSection(t, s.Children, "alternatingrows-text")

	var found bool
	for _, c := range text.Children {
		p, ok := c.(view.Paragraph)
		if !ok {
			continue
		}
		if p.Class == "alternatingrows-body" {
			found = true
			// Verify the text node inside.
			if len(p.Children) == 0 {
				t.Fatalf("body paragraph has no children")
			}
			txt, ok := p.Children[0].(view.Text)
			if !ok {
				t.Fatalf("body paragraph child = %T, want view.Text", p.Children[0])
			}
			if txt.Value != "Rich body copy goes here." {
				t.Errorf("body text = %q, want %q", txt.Value, "Rich body copy goes here.")
			}
		}
	}
	if !found {
		t.Errorf("expected a paragraph with class alternatingrows-body in text column")
	}
}

// TestRow_EmptyBodyOmitted verifies that an empty Body produces no
// paragraph child in the text column (only the heading).
func TestRow_EmptyBodyOmitted(t *testing.T) {
	n := alternatingrows.Row(alternatingrows.RowOpts{
		Title: "No Body",
	})
	s := asSection(t, n)
	text := findSection(t, s.Children, "alternatingrows-text")

	// Should be exactly 1 child: the heading.
	if len(text.Children) != 1 {
		t.Errorf("empty Body: expected 1 child (heading only), got %d", len(text.Children))
	}
	if _, ok := text.Children[0].(view.Heading); !ok {
		t.Errorf("sole child = %T, want view.Heading", text.Children[0])
	}
}

// TestRow_CTARendered verifies that a non-nil CTA produces a ghost-styled
// link in the text column.
func TestRow_CTARendered(t *testing.T) {
	n := alternatingrows.Row(alternatingrows.RowOpts{
		Title: "With CTA",
		CTA:   &alternatingrows.CTAOpts{Label: "Learn more", Href: "/learn"},
	})
	s := asSection(t, n)
	text := findSection(t, s.Children, "alternatingrows-text")
	lnk := findLink(t, text.Children)

	if lnk.Href != "/learn" {
		t.Errorf("CTA Href = %q, want /learn", lnk.Href)
	}
	if lnk.Label != "Learn more" {
		t.Errorf("CTA Label = %q, want Learn more", lnk.Label)
	}
	if !strings.Contains(lnk.Class, "alternatingrows-cta--ghost") {
		t.Errorf("CTA class %q: want alternatingrows-cta--ghost", lnk.Class)
	}
}

// TestRow_NilCTAOmitted verifies that nil CTA produces no link in the
// text column.
func TestRow_NilCTAOmitted(t *testing.T) {
	n := alternatingrows.Row(alternatingrows.RowOpts{
		Title: "No CTA",
		Body:  "Body",
		CTA:   nil,
	})
	s := asSection(t, n)
	text := findSection(t, s.Children, "alternatingrows-text")

	for _, c := range text.Children {
		if _, ok := c.(view.Link); ok {
			t.Errorf("nil CTA: unexpected view.Link in text column")
		}
	}
}

// TestRow_ExtraClass verifies that a non-empty Class is appended to the
// row wrapper class list.
func TestRow_ExtraClass(t *testing.T) {
	n := alternatingrows.Row(alternatingrows.RowOpts{
		Title: "Extra Class",
		Class: "my-custom-class",
	})
	s := asSection(t, n)
	if !strings.Contains(s.Class, "my-custom-class") {
		t.Errorf("class %q: want my-custom-class in the row wrapper", s.Class)
	}
	// Scoped base classes must still be present.
	if !strings.Contains(s.Class, "alternatingrows-row") {
		t.Errorf("class %q: want alternatingrows-row still present with extra class", s.Class)
	}
}

// TestRows_AutoAlternatesFlip verifies that even-indexed rows (0, 2) are
// not flipped and odd-indexed rows (1, 3) carry "alternatingrows-row--flip".
func TestRows_AutoAlternatesFlip(t *testing.T) {
	rows := []alternatingrows.RowOpts{
		{Title: "Row 0"},
		{Title: "Row 1"},
		{Title: "Row 2"},
		{Title: "Row 3"},
	}
	stack := alternatingrows.Rows(rows, "")
	s := asSection(t, stack)

	if len(s.Children) != 4 {
		t.Fatalf("expected 4 row children, got %d", len(s.Children))
	}

	for i, child := range s.Children {
		row := asSection(t, child)
		wantFlip := i%2 == 1
		hasFlip := strings.Contains(row.Class, "alternatingrows-row--flip")
		if wantFlip != hasFlip {
			t.Errorf("row[%d]: flip want %v, got %v (class=%q)", i, wantFlip, hasFlip, row.Class)
		}
	}
}

// TestRows_ExplicitFlipOverridesAutoRhythm is the regression test for issue
// #2948: Rows() must honor a non-nil RowOpts.Flip in BOTH directions.
// Previously an explicit Flip=false on an odd row was silently overridden to
// true by the automatic L-R-L-R rhythm, making the override one-directional.
func TestRows_ExplicitFlipOverridesAutoRhythm(t *testing.T) {
	rows := []alternatingrows.RowOpts{
		// Row 0 (even): default nil → no flip.
		{Title: "Row 0"},
		// Row 1 (odd): explicit FlipFalse forces media-left (override auto-flip).
		{Title: "Row 1", Flip: alternatingrows.FlipFalse},
		// Row 2 (even): explicit FlipTrue forces media-right (override auto-no-flip).
		{Title: "Row 2", Flip: alternatingrows.FlipTrue},
		// Row 3 (odd): default nil → auto-flip to media-right.
		{Title: "Row 3"},
	}
	stack := alternatingrows.Rows(rows, "")
	s := asSection(t, stack)

	if len(s.Children) != 4 {
		t.Fatalf("expected 4 row children, got %d", len(s.Children))
	}

	type wantCase struct {
		wantFlip bool
		desc     string
	}
	wants := []wantCase{
		{false, "row[0] nil on even → no flip"},
		{false, "row[1] explicit FlipFalse on odd → no flip (was broken in #2948)"},
		{true, "row[2] explicit FlipTrue on even → flip"},
		{true, "row[3] nil on odd → auto-flip"},
	}

	for i, child := range s.Children {
		row := asSection(t, child)
		hasFlip := strings.Contains(row.Class, "alternatingrows-row--flip")
		if hasFlip != wants[i].wantFlip {
			t.Errorf("%s: hasFlip=%v, wantFlip=%v (class=%q)",
				wants[i].desc, hasFlip, wants[i].wantFlip, row.Class)
		}
	}
}

// TestRows_EmptyProducesWrapper verifies that Rows with empty input
// emits a stack wrapper with no children.
func TestRows_EmptyProducesWrapper(t *testing.T) {
	stack := alternatingrows.Rows(nil, "")
	s := asSection(t, stack)

	if !strings.Contains(s.Class, "alternatingrows-stack") {
		t.Errorf("class %q: want alternatingrows-stack", s.Class)
	}
	if len(s.Children) != 0 {
		t.Errorf("empty rows: expected 0 children, got %d", len(s.Children))
	}
}

// TestRows_StackClass verifies that a non-empty stackClass is appended
// to the wrapping section's class alongside "alternatingrows-stack".
func TestRows_StackClass(t *testing.T) {
	stack := alternatingrows.Rows(nil, "section-band")
	s := asSection(t, stack)

	if !strings.Contains(s.Class, "alternatingrows-stack") {
		t.Errorf("class %q: want alternatingrows-stack", s.Class)
	}
	if !strings.Contains(s.Class, "section-band") {
		t.Errorf("class %q: want section-band appended", s.Class)
	}
}

// TestRows_RowCount verifies that Rows produces exactly one Section
// child per RowOpts entry.
func TestRows_RowCount(t *testing.T) {
	for _, n := range []int{1, 3, 5} {
		opts := make([]alternatingrows.RowOpts, n)
		for i := range opts {
			opts[i].Title = "Row"
		}
		stack := alternatingrows.Rows(opts, "")
		s := asSection(t, stack)
		if len(s.Children) != n {
			t.Errorf("Rows(%d): expected %d children, got %d", n, n, len(s.Children))
		}
	}
}

// TestRow_MobileCollapseClass verifies that the row wrapper carries the
// "alternatingrows-row" class, which the self-emitted CSS targets for the
// max-width:767.98px stack media-over-text rule (closes #1115).
func TestRow_MobileCollapseClass(t *testing.T) {
	n := alternatingrows.Row(alternatingrows.RowOpts{Title: "Mobile"})
	s := asSection(t, n)

	// The mobile-collapse CSS rule targets "alternatingrows-row" at ≤767.98px;
	// after #1115 the rule is self-emitted (no consumer CSS required).
	if !strings.Contains(s.Class, "alternatingrows-row") {
		t.Errorf("class %q: want alternatingrows-row (mobile-collapse CSS hook)", s.Class)
	}
}

// TestRow_ReducedMotionVariant verifies that the "no-anim" class is
// always present regardless of other options, satisfying the
// `prefers-reduced-motion: reduce` + headless-variant contract.
func TestRow_ReducedMotionVariant(t *testing.T) {
	cases := []alternatingrows.RowOpts{
		{Title: "A"},
		{Title: "B", Flip: alternatingrows.FlipTrue},
		{Title: "C", Body: "body", CTA: &alternatingrows.CTAOpts{Label: "Go", Href: "/go"}},
		{Title: "D", Class: "extra"},
	}
	for _, tc := range cases {
		n := alternatingrows.Row(tc)
		s := asSection(t, n)
		if !strings.Contains(s.Class, "no-anim") {
			t.Errorf("title=%q: class %q: want no-anim for reduced-motion / headless variant", tc.Title, s.Class)
		}
	}
}

// ── self-emitter tests (closes #1115) ──────────────────────────────────

// TestRow_ScopedCSS_Emitted verifies that Row emits a scoped <style> block as
// the first child of the returned wrapper element (self-emitter contract,
// closes #1115).
func TestRow_ScopedCSS_Emitted(t *testing.T) {
	n := alternatingrows.Row(alternatingrows.RowOpts{Title: "Style Test"})
	s := asSection(t, n)

	if len(s.Children) == 0 {
		t.Fatal("row has no children; expected at least the style block")
	}
	raw, ok := s.Children[0].(view.RawHTML)
	if !ok {
		t.Fatalf("Children[0] = %T, want view.RawHTML (scoped <style>)", s.Children[0])
	}
	if !strings.Contains(raw.HTML, "<style>") {
		t.Errorf("first child RawHTML does not contain <style>; got: %s", raw.HTML)
	}
}

// TestRow_ScopedCSS_ReducedMotion verifies that the self-emitted <style>
// block contains the @media (prefers-reduced-motion: reduce) guard (§6 contract).
func TestRow_ScopedCSS_ReducedMotion(t *testing.T) {
	n := alternatingrows.Row(alternatingrows.RowOpts{Title: "RM Test"})
	s := asSection(t, n)
	raw := s.Children[0].(view.RawHTML)

	if !strings.Contains(raw.HTML, "prefers-reduced-motion") {
		t.Errorf("scoped CSS missing prefers-reduced-motion rule; got: %s", raw.HTML)
	}
	if !strings.Contains(raw.HTML, "animation: none !important") {
		t.Errorf("scoped CSS missing 'animation: none !important'; got: %s", raw.HTML)
	}
	if !strings.Contains(raw.HTML, "transition: none !important") {
		t.Errorf("scoped CSS missing 'transition: none !important'; got: %s", raw.HTML)
	}
}

// TestRow_ScopedCSS_MobileCollapse verifies that the self-emitted <style>
// block contains the @media (max-width: 767.98px) mobile-collapse rule
// (closes #1115).
func TestRow_ScopedCSS_MobileCollapse(t *testing.T) {
	n := alternatingrows.Row(alternatingrows.RowOpts{Title: "MC Test"})
	s := asSection(t, n)
	raw := s.Children[0].(view.RawHTML)

	if !strings.Contains(raw.HTML, "max-width: "+alternatingrows.MobileCollapseMaxWidth) {
		t.Errorf("scoped CSS missing @media (max-width: %s); got: %s",
			alternatingrows.MobileCollapseMaxWidth, raw.HTML)
	}
	if !strings.Contains(raw.HTML, ".alternatingrows-row") {
		t.Errorf("scoped CSS missing .alternatingrows-row selector; got: %s", raw.HTML)
	}
}

// TestRow_ScopedCSS_NoAnimRule verifies the self-emitted CSS contains a
// .no-anim .alternatingrows-row programmatic suppression rule.
func TestRow_ScopedCSS_NoAnimRule(t *testing.T) {
	n := alternatingrows.Row(alternatingrows.RowOpts{Title: "NoAnim Test"})
	s := asSection(t, n)
	raw := s.Children[0].(view.RawHTML)

	if !strings.Contains(raw.HTML, ".no-anim") {
		t.Errorf("scoped CSS missing .no-anim rule; got: %s", raw.HTML)
	}
}

// TestAlternatingRows_ScopedCSS_Constant verifies the exported ScopedCSS
// function returns CSS containing both the reduced-motion and mobile-collapse
// rules.
func TestAlternatingRows_ScopedCSS_Constant(t *testing.T) {
	css := alternatingrows.ScopedCSS()
	if !strings.Contains(css, "prefers-reduced-motion: reduce") {
		t.Errorf("ScopedCSS missing prefers-reduced-motion: reduce; css=%s", css)
	}
	if !strings.Contains(css, alternatingrows.MobileCollapseMaxWidth) {
		t.Errorf("ScopedCSS missing MobileCollapseMaxWidth %q; css=%s",
			alternatingrows.MobileCollapseMaxWidth, css)
	}
}

// TestAlternatingRows_MobileCollapseMaxWidth_Constant verifies the exported
// MobileCollapseMaxWidth constant has the expected "767.98px" value.
func TestAlternatingRows_MobileCollapseMaxWidth_Constant(t *testing.T) {
	if alternatingrows.MobileCollapseMaxWidth != "767.98px" {
		t.Errorf("MobileCollapseMaxWidth = %v, want 767.98px", alternatingrows.MobileCollapseMaxWidth)
	}
}
