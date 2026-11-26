package sectionhead_test

import (
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/sectionhead"
)

// renderSection extracts the outer Section from n and returns a
// representation for assertion. Because the package returns view.Node
// (typed as view.Section), we inspect the returned struct directly
// without going through the HTML renderer.
func asSection(t *testing.T, n view.Node) view.Section {
	t.Helper()
	s, ok := n.(view.Section)
	if !ok {
		t.Fatalf("expected view.Section, got %T", n)
	}
	return s
}

// TestBandHead_DefaultsToLeft verifies that a zero-value Side ("") is
// normalized to left, producing "sectionhead-head--left" on the wrapper
// and "sectionhead-title--left" on the heading.
func TestBandHead_DefaultsToLeft(t *testing.T) {
	n := sectionhead.BandHead(sectionhead.BandHeadOpts{
		Title: "Our Services",
	})
	s := asSection(t, n)

	if !strings.Contains(s.Class, "sectionhead-head--left") {
		t.Errorf("wrapper class %q: want sectionhead-head--left", s.Class)
	}

	// Find the heading child.
	heading := findHeading(t, s.Children)
	if !strings.Contains(heading.Class, "sectionhead-title--left") {
		t.Errorf("heading class %q: want sectionhead-title--left", heading.Class)
	}
}

// TestBandHead_RightSide verifies that Side "right" produces
// "sectionhead-head--right" and "sectionhead-title--right".
func TestBandHead_RightSide(t *testing.T) {
	n := sectionhead.BandHead(sectionhead.BandHeadOpts{
		Title: "Featured Work",
		Side:  "right",
	})
	s := asSection(t, n)

	if !strings.Contains(s.Class, "sectionhead-head--right") {
		t.Errorf("wrapper class %q: want sectionhead-head--right", s.Class)
	}
	heading := findHeading(t, s.Children)
	if !strings.Contains(heading.Class, "sectionhead-title--right") {
		t.Errorf("heading class %q: want sectionhead-title--right", heading.Class)
	}
}

// TestBandHead_TitleAs3 verifies that TitleAs 3 renders as heading level 3.
func TestBandHead_TitleAs3(t *testing.T) {
	n := sectionhead.BandHead(sectionhead.BandHeadOpts{
		Title:   "Solutions",
		TitleAs: 3,
	})
	s := asSection(t, n)
	heading := findHeading(t, s.Children)
	if heading.Level != 3 {
		t.Errorf("heading.Level = %d, want 3", heading.Level)
	}
}

// TestBandHead_DefaultTitleAs2 verifies that the zero value of TitleAs
// produces heading level 2.
func TestBandHead_DefaultTitleAs2(t *testing.T) {
	n := sectionhead.BandHead(sectionhead.BandHeadOpts{
		Title: "About Us",
	})
	s := asSection(t, n)
	heading := findHeading(t, s.Children)
	if heading.Level != 2 {
		t.Errorf("heading.Level = %d, want 2 (default)", heading.Level)
	}
}

// TestBandHead_WithEyebrow verifies that a non-empty Eyebrow is rendered
// as the first child paragraph with class "sectionhead-eyebrow".
func TestBandHead_WithEyebrow(t *testing.T) {
	n := sectionhead.BandHead(sectionhead.BandHeadOpts{
		Eyebrow: "What we do",
		Title:   "Services",
	})
	s := asSection(t, n)

	if len(s.Children) < 2 {
		t.Fatalf("expected at least 2 children (eyebrow + heading), got %d", len(s.Children))
	}

	p, ok := s.Children[0].(view.Paragraph)
	if !ok {
		t.Fatalf("first child = %T, want view.Paragraph", s.Children[0])
	}
	if p.Class != "sectionhead-eyebrow" {
		t.Errorf("eyebrow class = %q, want sectionhead-eyebrow", p.Class)
	}

	// Verify the eyebrow text is inside the paragraph.
	if len(p.Children) == 0 {
		t.Fatalf("eyebrow paragraph has no children")
	}
	txt, ok := p.Children[0].(view.Text)
	if !ok {
		t.Fatalf("eyebrow child = %T, want view.Text", p.Children[0])
	}
	if txt.Value != "What we do" {
		t.Errorf("eyebrow text = %q, want %q", txt.Value, "What we do")
	}
}

// TestBandHead_EmptyEyebrow verifies that an empty Eyebrow produces only
// a heading child (no eyebrow paragraph).
func TestBandHead_EmptyEyebrow(t *testing.T) {
	n := sectionhead.BandHead(sectionhead.BandHeadOpts{
		Title: "Work",
	})
	s := asSection(t, n)

	// With no eyebrow, there should be exactly one child: the heading.
	if len(s.Children) != 1 {
		t.Errorf("expected 1 child (heading only), got %d", len(s.Children))
	}
	if _, ok := s.Children[0].(view.Heading); !ok {
		t.Errorf("sole child = %T, want view.Heading", s.Children[0])
	}
}

// TestBandFoot_SideLeft verifies that a zero-value Side ("") produces
// "sectionhead-foot--left" on the wrapper.
func TestBandFoot_SideLeft(t *testing.T) {
	n := sectionhead.BandFoot(sectionhead.BandFootOpts{
		Label: "View all projects",
		Href:  "/projects",
	})
	s := asSection(t, n)

	if !strings.Contains(s.Class, "sectionhead-foot--left") {
		t.Errorf("wrapper class %q: want sectionhead-foot--left", s.Class)
	}
}

// TestBandFoot_SideRight verifies that Side "right" produces
// "sectionhead-foot--right" on the wrapper.
func TestBandFoot_SideRight(t *testing.T) {
	n := sectionhead.BandFoot(sectionhead.BandFootOpts{
		Label: "See all services",
		Href:  "/services",
		Side:  "right",
	})
	s := asSection(t, n)

	if !strings.Contains(s.Class, "sectionhead-foot--right") {
		t.Errorf("wrapper class %q: want sectionhead-foot--right", s.Class)
	}
}

// TestBandFoot_CTAGhostClass verifies that the CTA link carries the
// ghost class regardless of side.
func TestBandFoot_CTAGhostClass(t *testing.T) {
	for _, side := range []string{"", "left", "right"} {
		n := sectionhead.BandFoot(sectionhead.BandFootOpts{
			Label: "CTA",
			Href:  "/cta",
			Side:  side,
		})
		s := asSection(t, n)

		if len(s.Children) != 1 {
			t.Errorf("side=%q: expected 1 child, got %d", side, len(s.Children))
			continue
		}
		lnk, ok := s.Children[0].(view.Link)
		if !ok {
			t.Errorf("side=%q: child = %T, want view.Link", side, s.Children[0])
			continue
		}
		if !strings.Contains(lnk.Class, "sectionhead-cta--ghost") {
			t.Errorf("side=%q: link class %q: want sectionhead-cta--ghost", side, lnk.Class)
		}
	}
}

// TestBandFoot_SideMatchesHead verifies that when BandHead.Side and
// BandFoot.Side are both "right", both wrappers carry the "--right"
// modifier so the anatomy visually aligns.
func TestBandFoot_SideMatchesHead(t *testing.T) {
	head := asSection(t, sectionhead.BandHead(sectionhead.BandHeadOpts{
		Title: "Work",
		Side:  "right",
	}))
	foot := asSection(t, sectionhead.BandFoot(sectionhead.BandFootOpts{
		Label: "See all",
		Href:  "/work",
		Side:  "right",
	}))

	if !strings.Contains(head.Class, "--right") {
		t.Errorf("head class %q: want --right", head.Class)
	}
	if !strings.Contains(foot.Class, "--right") {
		t.Errorf("foot class %q: want --right", foot.Class)
	}
}

// TestBandHead_InvalidTitleAsFallsBackTo2 verifies that out-of-range
// TitleAs values (0, 1, 7, 99) all fall back to heading level 2.
func TestBandHead_InvalidTitleAsFallsBackTo2(t *testing.T) {
	for _, level := range []int{0, 1, 7, 99} {
		n := sectionhead.BandHead(sectionhead.BandHeadOpts{
			Title:   "Heading",
			TitleAs: level,
		})
		s := asSection(t, n)
		h := findHeading(t, s.Children)
		if h.Level != 2 {
			t.Errorf("TitleAs=%d: level = %d, want 2 (fallback)", level, h.Level)
		}
	}
}

// TestBandHead_ScopedClassNames verifies that the emitted class names
// all carry the "sectionhead-" prefix to avoid leaking generic names.
func TestBandHead_ScopedClassNames(t *testing.T) {
	n := sectionhead.BandHead(sectionhead.BandHeadOpts{
		Eyebrow: "eyebrow",
		Title:   "title",
		Side:    "left",
		TitleAs: 2,
	})
	s := asSection(t, n)

	for part := range strings.FieldsSeq(s.Class) {
		if !strings.HasPrefix(part, "sectionhead-") {
			t.Errorf("wrapper class part %q does not have sectionhead- prefix", part)
		}
	}

	h := findHeading(t, s.Children)
	for part := range strings.FieldsSeq(h.Class) {
		if !strings.HasPrefix(part, "sectionhead-") {
			t.Errorf("heading class part %q does not have sectionhead- prefix", part)
		}
	}
}

// findHeading is a helper that returns the first view.Heading found in
// nodes, failing the test if none is found.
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
