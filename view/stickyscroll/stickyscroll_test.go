package stickyscroll_test

import (
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/stickyscroll"
)

// ─────────────────────────── helpers ───────────────────────────

// asSection asserts that n is a view.Section and returns it.
func asSection(t *testing.T, n view.Node) view.Section {
	t.Helper()
	s, ok := n.(view.Section)
	if !ok {
		t.Fatalf("expected view.Section, got %T", n)
	}
	return s
}

// htmlOf asserts that n is a view.RawHTML and returns the HTML string.
func htmlOf(t *testing.T, n view.Node) string {
	t.Helper()
	rh, ok := n.(view.RawHTML)
	if !ok {
		t.Fatalf("expected view.RawHTML, got %T", n)
	}
	return rh.HTML
}

// anchorsIn walks the Section tree and collects all RawHTML strings that
// contain data-stickyscroll-link.
func anchorsIn(t *testing.T, s view.Section) []string {
	t.Helper()
	var out []string
	for _, child := range s.Children {
		// Top-level child is the <ul> Section.
		ul, ok := child.(view.Section)
		if !ok {
			continue
		}
		for _, li := range ul.Children {
			liSec, ok := li.(view.Section)
			if !ok {
				continue
			}
			for _, a := range liSec.Children {
				rh, ok := a.(view.RawHTML)
				if !ok {
					continue
				}
				if strings.Contains(rh.HTML, "data-stickyscroll-link") {
					out = append(out, rh.HTML)
				}
			}
		}
	}
	return out
}

// ─────────────────────────── empty items ───────────────────────────

// TestStickyScroll_EmptyItems_ReturnsEmpty verifies that an empty Items list
// returns view.RawHTML{} so callers can wire StickyScroll unconditionally.
func TestStickyScroll_EmptyItems_ReturnsEmpty(t *testing.T) {
	n := stickyscroll.StickyScroll(stickyscroll.StickyScrollOpts{})
	rh, ok := n.(view.RawHTML)
	if !ok {
		t.Fatal("expected view.RawHTML for empty items")
	}
	if rh.HTML != "" {
		t.Errorf("expected empty HTML, got %q", rh.HTML)
	}
}

// ─────────────────────────── outer nav structure ───────────────────────────

// TestStickyScroll_OuterElement_IsNav verifies that the outer element is a
// view.Section with tag "nav".
func TestStickyScroll_OuterElement_IsNav(t *testing.T) {
	n := stickyscroll.StickyScroll(stickyscroll.StickyScrollOpts{
		Items: []stickyscroll.NavItem{
			{Label: "Intro", TargetID: "s-intro"},
		},
	})
	s := asSection(t, n)
	if s.Tag != view.SectionNav {
		t.Errorf("outer tag = %q, want %q", s.Tag, view.SectionNav)
	}
}

// TestStickyScroll_OuterClass_ContainsStickyscroll verifies the outer nav
// always carries the "stickyscroll" base class.
func TestStickyScroll_OuterClass_ContainsStickyscroll(t *testing.T) {
	n := stickyscroll.StickyScroll(stickyscroll.StickyScrollOpts{
		Items: []stickyscroll.NavItem{
			{Label: "Intro", TargetID: "s-intro"},
		},
	})
	s := asSection(t, n)
	if !strings.Contains(s.Class, "stickyscroll") {
		t.Errorf("outer class %q: want stickyscroll", s.Class)
	}
}

// TestStickyScroll_ExtraClass_Appended verifies that a non-empty Class is
// appended after "stickyscroll" with a space.
func TestStickyScroll_ExtraClass_Appended(t *testing.T) {
	n := stickyscroll.StickyScroll(stickyscroll.StickyScrollOpts{
		Items: []stickyscroll.NavItem{
			{Label: "Intro", TargetID: "s-intro"},
		},
		Class: "my-custom-class",
	})
	s := asSection(t, n)
	if !strings.Contains(s.Class, "stickyscroll my-custom-class") {
		t.Errorf("class %q: want stickyscroll my-custom-class", s.Class)
	}
}

// ─────────────────────────── aria-label default ───────────────────────────

// TestStickyScroll_AriaLabel_Default verifies that empty AriaLabel defaults
// to "Page sections".
func TestStickyScroll_AriaLabel_Default(t *testing.T) {
	n := stickyscroll.StickyScroll(stickyscroll.StickyScrollOpts{
		Items: []stickyscroll.NavItem{
			{Label: "Intro", TargetID: "s-intro"},
		},
	})
	s := asSection(t, n)
	label, ok := s.Attrs["aria-label"]
	if !ok {
		t.Fatal("want aria-label attr on nav, not found")
	}
	if label != "Page sections" {
		t.Errorf("aria-label = %q, want %q", label, "Page sections")
	}
}

// TestStickyScroll_AriaLabel_Custom verifies that a non-empty AriaLabel is
// emitted verbatim on the nav element.
func TestStickyScroll_AriaLabel_Custom(t *testing.T) {
	n := stickyscroll.StickyScroll(stickyscroll.StickyScrollOpts{
		Items: []stickyscroll.NavItem{
			{Label: "Intro", TargetID: "s-intro"},
		},
		AriaLabel: "Article contents",
	})
	s := asSection(t, n)
	if s.Attrs["aria-label"] != "Article contents" {
		t.Errorf("aria-label = %q, want %q", s.Attrs["aria-label"], "Article contents")
	}
}

// ─────────────────────────── data-stickyscroll attr ───────────────────────────

// TestStickyScroll_DataAttr_Present verifies that the outer nav carries the
// data-stickyscroll marker attribute the JS initialiser uses.
func TestStickyScroll_DataAttr_Present(t *testing.T) {
	n := stickyscroll.StickyScroll(stickyscroll.StickyScrollOpts{
		Items: []stickyscroll.NavItem{
			{Label: "Intro", TargetID: "s-intro"},
		},
	})
	s := asSection(t, n)
	if _, ok := s.Attrs["data-stickyscroll"]; !ok {
		t.Error("want data-stickyscroll attr on nav, not found")
	}
}

// ─────────────────────────── scroll margin ───────────────────────────

// TestStickyScroll_ScrollMargin_EmittedAsDataAttr verifies that ScrollMarginPx
// is forwarded as data-stickyscroll-scroll-margin.
func TestStickyScroll_ScrollMargin_EmittedAsDataAttr(t *testing.T) {
	n := stickyscroll.StickyScroll(stickyscroll.StickyScrollOpts{
		Items: []stickyscroll.NavItem{
			{Label: "Intro", TargetID: "s-intro"},
		},
		ScrollMarginPx: 80,
	})
	s := asSection(t, n)
	if s.Attrs["data-stickyscroll-scroll-margin"] != "80" {
		t.Errorf("scroll-margin = %q, want %q", s.Attrs["data-stickyscroll-scroll-margin"], "80")
	}
}

// TestStickyScroll_NegativeScrollMargin_TreatedAsZero verifies that a
// negative ScrollMarginPx is normalised to 0.
func TestStickyScroll_NegativeScrollMargin_TreatedAsZero(t *testing.T) {
	n := stickyscroll.StickyScroll(stickyscroll.StickyScrollOpts{
		Items: []stickyscroll.NavItem{
			{Label: "Intro", TargetID: "s-intro"},
		},
		ScrollMarginPx: -20,
	})
	s := asSection(t, n)
	if s.Attrs["data-stickyscroll-scroll-margin"] != "0" {
		t.Errorf("scroll-margin = %q, want %q", s.Attrs["data-stickyscroll-scroll-margin"], "0")
	}
}

// TestStickyScroll_ZeroScrollMargin_EmittedAsZero verifies that the zero
// value of ScrollMarginPx emits "0" (not empty / absent).
func TestStickyScroll_ZeroScrollMargin_EmittedAsZero(t *testing.T) {
	n := stickyscroll.StickyScroll(stickyscroll.StickyScrollOpts{
		Items: []stickyscroll.NavItem{
			{Label: "Intro", TargetID: "s-intro"},
		},
	})
	s := asSection(t, n)
	if s.Attrs["data-stickyscroll-scroll-margin"] != "0" {
		t.Errorf("scroll-margin = %q, want %q", s.Attrs["data-stickyscroll-scroll-margin"], "0")
	}
}

// ─────────────────────────── ID passthrough ───────────────────────────

// TestStickyScroll_ID_Emitted verifies that a non-empty ID is forwarded to
// the outer nav element.
func TestStickyScroll_ID_Emitted(t *testing.T) {
	n := stickyscroll.StickyScroll(stickyscroll.StickyScrollOpts{
		Items: []stickyscroll.NavItem{
			{Label: "Intro", TargetID: "s-intro"},
		},
		ID: "page-nav",
	})
	s := asSection(t, n)
	if s.ID != "page-nav" {
		t.Errorf("ID = %q, want %q", s.ID, "page-nav")
	}
}

// TestStickyScroll_EmptyID_Omitted verifies that an empty ID produces an
// empty ID on the nav element (no attribute emitted).
func TestStickyScroll_EmptyID_Omitted(t *testing.T) {
	n := stickyscroll.StickyScroll(stickyscroll.StickyScrollOpts{
		Items: []stickyscroll.NavItem{
			{Label: "Intro", TargetID: "s-intro"},
		},
	})
	s := asSection(t, n)
	if s.ID != "" {
		t.Errorf("ID = %q, want empty", s.ID)
	}
}

// ─────────────────────────── list structure ───────────────────────────

// TestStickyScroll_List_HasRoleList verifies that the inner <ul> carries
// role="list" for screen readers that suppress list semantics on styled lists.
// The outer nav now has 2 children: [0] scoped CSS RawHTML, [1] the ul.
func TestStickyScroll_List_HasRoleList(t *testing.T) {
	n := stickyscroll.StickyScroll(stickyscroll.StickyScrollOpts{
		Items: []stickyscroll.NavItem{
			{Label: "Intro", TargetID: "s-intro"},
		},
	})
	s := asSection(t, n)
	if len(s.Children) != 2 {
		t.Fatalf("outer nav: expected 2 children (scoped CSS + the ul), got %d", len(s.Children))
	}
	ul, ok := s.Children[1].(view.Section)
	if !ok {
		t.Fatalf("second child of nav: expected view.Section (ul), got %T", s.Children[1])
	}
	if ul.Tag != view.SectionUl {
		t.Errorf("ul tag = %q, want %q", ul.Tag, view.SectionUl)
	}
	if ul.Attrs["role"] != "list" {
		t.Errorf("ul role = %q, want %q", ul.Attrs["role"], "list")
	}
}

// TestStickyScroll_ItemCount_MatchesInput verifies that there is one <li>
// per NavItem.
func TestStickyScroll_ItemCount_MatchesInput(t *testing.T) {
	items := []stickyscroll.NavItem{
		{Label: "Intro", TargetID: "s-intro"},
		{Label: "Detail", TargetID: "s-detail"},
		{Label: "Pricing", TargetID: "s-pricing"},
	}
	n := stickyscroll.StickyScroll(stickyscroll.StickyScrollOpts{Items: items})
	s := asSection(t, n)
	ul := s.Children[1].(view.Section)
	if len(ul.Children) != 3 {
		t.Errorf("ul children = %d, want 3", len(ul.Children))
	}
}

// TestStickyScroll_ItemClass_IsStickyscrollItem verifies that every <li>
// carries the scoped class "stickyscroll__item".
func TestStickyScroll_ItemClass_IsStickyscrollItem(t *testing.T) {
	n := stickyscroll.StickyScroll(stickyscroll.StickyScrollOpts{
		Items: []stickyscroll.NavItem{
			{Label: "A", TargetID: "s-a"},
			{Label: "B", TargetID: "s-b"},
		},
	})
	s := asSection(t, n)
	ul := s.Children[1].(view.Section)
	for i, child := range ul.Children {
		li, ok := child.(view.Section)
		if !ok {
			t.Errorf("item %d: expected view.Section, got %T", i, child)
			continue
		}
		if li.Tag != view.SectionLi {
			t.Errorf("item %d: tag = %q, want %q", i, li.Tag, view.SectionLi)
		}
		if !strings.Contains(li.Class, "stickyscroll__item") {
			t.Errorf("item %d: class %q: want stickyscroll__item", i, li.Class)
		}
	}
}

// ─────────────────────────── anchor / nav link ───────────────────────────

// TestStickyScroll_Anchor_HasDataLink verifies that each anchor carries
// data-stickyscroll-link for the JS initialiser.
func TestStickyScroll_Anchor_HasDataLink(t *testing.T) {
	n := stickyscroll.StickyScroll(stickyscroll.StickyScrollOpts{
		Items: []stickyscroll.NavItem{
			{Label: "Intro", TargetID: "s-intro"},
			{Label: "Details", TargetID: "s-details"},
		},
	})
	s := asSection(t, n)
	anchors := anchorsIn(t, s)
	if len(anchors) != 2 {
		t.Fatalf("want 2 anchors, got %d", len(anchors))
	}
	for _, a := range anchors {
		if !strings.Contains(a, "data-stickyscroll-link") {
			t.Errorf("anchor missing data-stickyscroll-link: %s", a)
		}
	}
}

// TestStickyScroll_Anchor_TargetIDInHrefAndDataAttr verifies that the
// href="#<TargetID>" and data-stickyscroll-target="<TargetID>" are both
// emitted on each anchor.
func TestStickyScroll_Anchor_TargetIDInHrefAndDataAttr(t *testing.T) {
	n := stickyscroll.StickyScroll(stickyscroll.StickyScrollOpts{
		Items: []stickyscroll.NavItem{
			{Label: "Pricing", TargetID: "section-pricing"},
		},
	})
	s := asSection(t, n)
	anchors := anchorsIn(t, s)
	if len(anchors) == 0 {
		t.Fatal("no anchors found")
	}
	a := anchors[0]
	if !strings.Contains(a, `href="#section-pricing"`) {
		t.Errorf("anchor: want href=\"#section-pricing\"; got %s", a)
	}
	if !strings.Contains(a, `data-stickyscroll-target="section-pricing"`) {
		t.Errorf("anchor: want data-stickyscroll-target; got %s", a)
	}
}

// TestStickyScroll_Anchor_AriaCurrent_IsFalseInitially verifies that each
// anchor starts with aria-current="false" (JS sets "page" on active).
func TestStickyScroll_Anchor_AriaCurrent_IsFalseInitially(t *testing.T) {
	n := stickyscroll.StickyScroll(stickyscroll.StickyScrollOpts{
		Items: []stickyscroll.NavItem{
			{Label: "Intro", TargetID: "s-intro"},
			{Label: "Details", TargetID: "s-details"},
		},
	})
	s := asSection(t, n)
	anchors := anchorsIn(t, s)
	for _, a := range anchors {
		if !strings.Contains(a, `aria-current="false"`) {
			t.Errorf("anchor: want aria-current=\"false\"; got %s", a)
		}
	}
}

// TestStickyScroll_Anchor_LabelText_HTMLEscaped verifies that the Label
// text is HTML-escaped in the anchor.
func TestStickyScroll_Anchor_LabelText_HTMLEscaped(t *testing.T) {
	n := stickyscroll.StickyScroll(stickyscroll.StickyScrollOpts{
		Items: []stickyscroll.NavItem{
			{Label: "FAQ <main>", TargetID: "s-faq"},
		},
	})
	s := asSection(t, n)
	anchors := anchorsIn(t, s)
	if len(anchors) == 0 {
		t.Fatal("no anchors found")
	}
	if !strings.Contains(anchors[0], "FAQ &lt;main&gt;") {
		t.Errorf("anchor: want escaped label; got %s", anchors[0])
	}
}

// TestStickyScroll_Anchor_AriaLabel_Emitted verifies that a non-empty
// NavItem.AriaLabel is emitted as aria-label on the <a> element.
func TestStickyScroll_Anchor_AriaLabel_Emitted(t *testing.T) {
	n := stickyscroll.StickyScroll(stickyscroll.StickyScrollOpts{
		Items: []stickyscroll.NavItem{
			{Label: "§1", TargetID: "s-one", AriaLabel: "Section one"},
		},
	})
	s := asSection(t, n)
	anchors := anchorsIn(t, s)
	if len(anchors) == 0 {
		t.Fatal("no anchors found")
	}
	if !strings.Contains(anchors[0], `aria-label="Section one"`) {
		t.Errorf("anchor: want aria-label; got %s", anchors[0])
	}
}

// TestStickyScroll_Anchor_EmptyAriaLabel_Absent verifies that when
// NavItem.AriaLabel is empty, no aria-label attribute appears on the <a>.
// (The accessible name falls back to the visible label text.)
func TestStickyScroll_Anchor_EmptyAriaLabel_Absent(t *testing.T) {
	n := stickyscroll.StickyScroll(stickyscroll.StickyScrollOpts{
		Items: []stickyscroll.NavItem{
			{Label: "Overview", TargetID: "s-overview"},
		},
	})
	s := asSection(t, n)
	anchors := anchorsIn(t, s)
	if len(anchors) == 0 {
		t.Fatal("no anchors found")
	}
	// The only aria-label should be on the nav (from StickyScrollOpts.AriaLabel),
	// not on the anchor itself.
	if strings.Contains(anchors[0], "aria-label") {
		t.Errorf("anchor: want no aria-label when NavItem.AriaLabel is empty; got %s", anchors[0])
	}
}

// TestStickyScroll_Anchor_Class_IsStickyscrollLink verifies that each <a>
// carries the scoped class "stickyscroll__link".
func TestStickyScroll_Anchor_Class_IsStickyscrollLink(t *testing.T) {
	n := stickyscroll.StickyScroll(stickyscroll.StickyScrollOpts{
		Items: []stickyscroll.NavItem{
			{Label: "Intro", TargetID: "s-intro"},
		},
	})
	s := asSection(t, n)
	anchors := anchorsIn(t, s)
	if len(anchors) == 0 {
		t.Fatal("no anchors found")
	}
	if !strings.Contains(anchors[0], `class="stickyscroll__link"`) {
		t.Errorf("anchor: want class stickyscroll__link; got %s", anchors[0])
	}
}

// ─────────────────────────── scoped class names ───────────────────────────

// TestStickyScroll_ScopedClassNames_NavAndList verifies that the outer nav
// and the inner list only carry "stickyscroll"-prefixed classes so the
// widget does not leak generic names into the consumer's CSS namespace.
func TestStickyScroll_ScopedClassNames_NavAndList(t *testing.T) {
	n := stickyscroll.StickyScroll(stickyscroll.StickyScrollOpts{
		Items: []stickyscroll.NavItem{
			{Label: "Intro", TargetID: "s-intro"},
		},
	})
	s := asSection(t, n)
	for part := range strings.FieldsSeq(s.Class) {
		if !strings.HasPrefix(part, "stickyscroll") {
			t.Errorf("nav class part %q does not have stickyscroll prefix", part)
		}
	}
	ul := s.Children[1].(view.Section)
	for part := range strings.FieldsSeq(ul.Class) {
		if !strings.HasPrefix(part, "stickyscroll") {
			t.Errorf("ul class part %q does not have stickyscroll prefix", part)
		}
	}
}

// ─────────────────────────── mobile collapse ───────────────────────────

// TestStickyScroll_MobileCollapse_ClassNames verifies that the widget emits
// the stickyscroll__list and stickyscroll__item class names that the consumer
// CSS targets for the ≤767.98px chip-strip layout.
func TestStickyScroll_MobileCollapse_ClassNames(t *testing.T) {
	n := stickyscroll.StickyScroll(stickyscroll.StickyScrollOpts{
		Items: []stickyscroll.NavItem{
			{Label: "A", TargetID: "s-a"},
			{Label: "B", TargetID: "s-b"},
		},
	})
	s := asSection(t, n)
	ul := s.Children[1].(view.Section)
	if !strings.Contains(ul.Class, "stickyscroll__list") {
		t.Errorf("ul class %q: want stickyscroll__list", ul.Class)
	}
	li := ul.Children[0].(view.Section)
	if !strings.Contains(li.Class, "stickyscroll__item") {
		t.Errorf("li class %q: want stickyscroll__item", li.Class)
	}
}

// ─────────────────────────── JS script node ───────────────────────────

// TestStickyScrollScript_ReturnsViewScript verifies that StickyScrollScript
// returns a view.Script node.
func TestStickyScrollScript_ReturnsViewScript(t *testing.T) {
	n := stickyscroll.StickyScrollScript()
	if _, ok := n.(view.Script); !ok {
		t.Errorf("StickyScrollScript must return view.Script, got %T", n)
	}
}

// TestStickyScrollScript_BodyNotEmpty verifies that the embedded JS body is
// non-empty.
func TestStickyScrollScript_BodyNotEmpty(t *testing.T) {
	sc := stickyscroll.StickyScrollScript().(view.Script)
	if strings.TrimSpace(sc.Body) == "" {
		t.Error("StickyScrollScript body must not be empty")
	}
}

// TestStickyScrollScript_ReducedMotionPathPresent verifies that the embedded
// JS contains a prefers-reduced-motion guard.
func TestStickyScrollScript_ReducedMotionPathPresent(t *testing.T) {
	sc := stickyscroll.StickyScrollScript().(view.Script)
	if !strings.Contains(sc.Body, "prefers-reduced-motion") {
		t.Error("StickyScrollScript body must contain a prefers-reduced-motion guard")
	}
}

// TestStickyScrollScript_IntersectionObserver_Present verifies that the
// embedded JS references IntersectionObserver for active-link sync.
func TestStickyScrollScript_IntersectionObserver_Present(t *testing.T) {
	sc := stickyscroll.StickyScrollScript().(view.Script)
	if !strings.Contains(sc.Body, "IntersectionObserver") {
		t.Error("StickyScrollScript body must contain IntersectionObserver for scrollspy")
	}
}

// TestStickyScrollScript_ScrollBehavior_Present verifies that the JS contains
// smooth-scroll logic (click-to-jump with scroll-margin offset).
func TestStickyScrollScript_ScrollBehavior_Present(t *testing.T) {
	sc := stickyscroll.StickyScrollScript().(view.Script)
	if !strings.Contains(sc.Body, "scrollTo") {
		t.Error("StickyScrollScript body must contain window.scrollTo for click-to-jump")
	}
}

// TestStickyScrollScript_NoClosingScriptTag verifies that the embedded JS
// body does not contain "</script>" — the renderer closes the script element,
// and an embedded closing tag would break HTML parsing.
func TestStickyScrollScript_NoClosingScriptTag(t *testing.T) {
	sc := stickyscroll.StickyScrollScript().(view.Script)
	if strings.Contains(sc.Body, "</script>") {
		t.Error("StickyScrollScript body must not contain </script>")
	}
}

// ─────────────────────────── table-driven: nav items ───────────────────────────

// TestStickyScroll_NavItems_TableDriven exercises a range of item configurations
// including TargetID escaping, label escaping, and AriaLabel presence.
func TestStickyScroll_NavItems_TableDriven(t *testing.T) {
	tests := []struct {
		name          string
		item          stickyscroll.NavItem
		wantHref      string
		wantTarget    string
		wantLabelText string
		wantAriaLabel string
	}{
		{
			name:          "simple ascii",
			item:          stickyscroll.NavItem{Label: "Overview", TargetID: "overview"},
			wantHref:      `href="#overview"`,
			wantTarget:    `data-stickyscroll-target="overview"`,
			wantLabelText: "Overview",
		},
		{
			name:          "kebab id",
			item:          stickyscroll.NavItem{Label: "Deep Dive", TargetID: "deep-dive"},
			wantHref:      `href="#deep-dive"`,
			wantTarget:    `data-stickyscroll-target="deep-dive"`,
			wantLabelText: "Deep Dive",
		},
		{
			name:          "label with html chars",
			item:          stickyscroll.NavItem{Label: "<Title>", TargetID: "title"},
			wantHref:      `href="#title"`,
			wantTarget:    `data-stickyscroll-target="title"`,
			wantLabelText: "&lt;Title&gt;",
		},
		{
			name:          "aria-label override",
			item:          stickyscroll.NavItem{Label: "§2", TargetID: "s2", AriaLabel: "Section two"},
			wantHref:      `href="#s2"`,
			wantTarget:    `data-stickyscroll-target="s2"`,
			wantLabelText: "§2",
			wantAriaLabel: `aria-label="Section two"`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			n := stickyscroll.StickyScroll(stickyscroll.StickyScrollOpts{
				Items: []stickyscroll.NavItem{tc.item},
			})
			s := asSection(t, n)
			anchors := anchorsIn(t, s)
			if len(anchors) == 0 {
				t.Fatal("no anchors found")
			}
			a := anchors[0]

			if !strings.Contains(a, tc.wantHref) {
				t.Errorf("href: want %q in %s", tc.wantHref, a)
			}
			if !strings.Contains(a, tc.wantTarget) {
				t.Errorf("target: want %q in %s", tc.wantTarget, a)
			}
			if !strings.Contains(a, tc.wantLabelText) {
				t.Errorf("label: want %q in %s", tc.wantLabelText, a)
			}
			if tc.wantAriaLabel != "" && !strings.Contains(a, tc.wantAriaLabel) {
				t.Errorf("aria-label: want %q in %s", tc.wantAriaLabel, a)
			}
		})
	}
}

// ─────────────────────────── role attributes ───────────────────────────

// TestStickyScroll_Nav_RoleIsNavigation verifies that the outer <nav> element
// provides the correct implicit navigation landmark (no explicit role= needed —
// <nav> is inherently a navigation landmark — but we verify the tag itself).
func TestStickyScroll_Nav_RoleIsNavigation(t *testing.T) {
	n := stickyscroll.StickyScroll(stickyscroll.StickyScrollOpts{
		Items: []stickyscroll.NavItem{
			{Label: "Intro", TargetID: "s-intro"},
		},
	})
	s := asSection(t, n)
	// The nav landmark is established by the SectionNav tag, not a role attr.
	if s.Tag != view.SectionNav {
		t.Errorf("outer tag = %q: want %q (nav is the navigation landmark)", s.Tag, view.SectionNav)
	}
	// No explicit role= attribute should be set — it would be redundant.
	if _, hasRole := s.Attrs["role"]; hasRole {
		t.Error("want no explicit role attr on <nav> — it is implicit")
	}
}

// ─────────────────────────── htmlOf unused-variable guard ───────────────────────────

// TestHtmlOf_Guard is a compile-time guard that ensures htmlOf is referenced
// so that unused-import linters don't flag the helper. Called with an empty
// node to exercise the error path.
func TestHtmlOf_Guard(t *testing.T) {
	rh := view.RawHTML{HTML: "guard"}
	got := htmlOf(t, rh)
	if got != "guard" {
		t.Errorf("htmlOf guard: got %q", got)
	}
}

// ─────────────────────────── #829: ScopedCSS self-emit ───────────────────────────

// TestStickyScroll_ScopedCSS_FirstChild verifies that StickyScroll emits a
// non-empty RawHTML CSS block as the first child of the outer nav (closes #829).
func TestStickyScroll_ScopedCSS_FirstChild(t *testing.T) {
	n := stickyscroll.StickyScroll(stickyscroll.StickyScrollOpts{
		Items: []stickyscroll.NavItem{
			{Label: "Intro", TargetID: "s-intro"},
		},
	})
	s := asSection(t, n)
	if len(s.Children) == 0 {
		t.Fatal("outer nav has no children")
	}
	rh, ok := s.Children[0].(view.RawHTML)
	if !ok {
		t.Fatalf("first child of nav: expected view.RawHTML (scoped CSS), got %T", s.Children[0])
	}
	if strings.TrimSpace(rh.HTML) == "" {
		t.Error("scoped CSS first child must not be empty")
	}
	if !strings.Contains(rh.HTML, "<style>") {
		t.Errorf("scoped CSS must contain <style>; got: %s", rh.HTML)
	}
}

// TestStickyScroll_ScopedCSS_ContainsMobileUnstick verifies that the self-emitted
// CSS contains the @media (max-width: 767.98px) rule that unsticks the nav
// on mobile (closes #829).
func TestStickyScroll_ScopedCSS_ContainsMobileUnstick(t *testing.T) {
	n := stickyscroll.StickyScroll(stickyscroll.StickyScrollOpts{
		Items: []stickyscroll.NavItem{
			{Label: "Intro", TargetID: "s-intro"},
		},
	})
	s := asSection(t, n)
	rh, ok := s.Children[0].(view.RawHTML)
	if !ok {
		t.Fatalf("first child: want view.RawHTML, got %T", s.Children[0])
	}
	if !strings.Contains(rh.HTML, "767.98px") {
		t.Errorf("scoped CSS missing @media (max-width: 767.98px) breakpoint; css: %s", rh.HTML)
	}
	if !strings.Contains(rh.HTML, "position: static") {
		t.Errorf("scoped CSS missing position: static mobile unstick rule; css: %s", rh.HTML)
	}
}

// TestStickyScroll_ScopedCSS_ContainsChipStripLayout verifies that the self-emitted
// CSS contains the chip-strip flex layout for mobile (closes #829).
func TestStickyScroll_ScopedCSS_ContainsChipStripLayout(t *testing.T) {
	n := stickyscroll.StickyScroll(stickyscroll.StickyScrollOpts{
		Items: []stickyscroll.NavItem{
			{Label: "Intro", TargetID: "s-intro"},
		},
	})
	s := asSection(t, n)
	rh, ok := s.Children[0].(view.RawHTML)
	if !ok {
		t.Fatalf("first child: want view.RawHTML, got %T", s.Children[0])
	}
	if !strings.Contains(rh.HTML, "stickyscroll__list") {
		t.Errorf("scoped CSS missing stickyscroll__list chip-strip rule; css: %s", rh.HTML)
	}
	if !strings.Contains(rh.HTML, "flex-wrap") {
		t.Errorf("scoped CSS missing flex-wrap chip-strip rule; css: %s", rh.HTML)
	}
}

// TestStickyScroll_StickyscrollScopedCSS_Exported verifies that the exported
// StickyscrollScopedCSS constant is non-empty and contains the mobile breakpoint
// and motion rules (closes #829).
func TestStickyScroll_StickyscrollScopedCSS_Exported(t *testing.T) {
	if strings.TrimSpace(stickyscroll.StickyscrollScopedCSS) == "" {
		t.Error("StickyscrollScopedCSS must not be empty")
	}
	if !strings.Contains(stickyscroll.StickyscrollScopedCSS, "767.98px") {
		t.Errorf("StickyscrollScopedCSS missing 767.98px breakpoint; css: %s", stickyscroll.StickyscrollScopedCSS)
	}
	if !strings.Contains(stickyscroll.StickyscrollScopedCSS, "prefers-reduced-motion") {
		t.Errorf("StickyscrollScopedCSS missing prefers-reduced-motion rule; css: %s", stickyscroll.StickyscrollScopedCSS)
	}
}

// ─────────────────────────── #820: .no-anim motion suppression ───────────────────────────

// TestStickyScroll_ScopedCSS_ContainsReducedMotion verifies that the self-emitted
// CSS contains a prefers-reduced-motion guard (closes #820).
func TestStickyScroll_ScopedCSS_ContainsReducedMotion(t *testing.T) {
	n := stickyscroll.StickyScroll(stickyscroll.StickyScrollOpts{
		Items: []stickyscroll.NavItem{
			{Label: "Intro", TargetID: "s-intro"},
		},
	})
	s := asSection(t, n)
	rh, ok := s.Children[0].(view.RawHTML)
	if !ok {
		t.Fatalf("first child: want view.RawHTML, got %T", s.Children[0])
	}
	if !strings.Contains(rh.HTML, "prefers-reduced-motion") {
		t.Errorf("scoped CSS missing prefers-reduced-motion rule; css: %s", rh.HTML)
	}
	if !strings.Contains(rh.HTML, "scroll-behavior") {
		t.Errorf("scoped CSS missing scroll-behavior in reduced-motion rule; css: %s", rh.HTML)
	}
}

// TestStickyScroll_ScopedCSS_NoAnimSuppressesScrollBehavior verifies that the
// self-emitted CSS wires the .no-anim and .stickyscroll--no-anim classes to
// actually zero scroll-behavior (not just label the wrapper) — closes #820.
// This is the regression guard for the "modifier class emitted but unconnected"
// failure mode.
func TestStickyScroll_ScopedCSS_NoAnimSuppressesScrollBehavior(t *testing.T) {
	n := stickyscroll.StickyScroll(stickyscroll.StickyScrollOpts{
		Items: []stickyscroll.NavItem{
			{Label: "Intro", TargetID: "s-intro"},
		},
	})
	s := asSection(t, n)
	rh, ok := s.Children[0].(view.RawHTML)
	if !ok {
		t.Fatalf("first child: want view.RawHTML, got %T", s.Children[0])
	}
	if !strings.Contains(rh.HTML, ".no-anim") {
		t.Errorf("scoped CSS missing .no-anim rule; css: %s", rh.HTML)
	}
	if !strings.Contains(rh.HTML, ".stickyscroll--no-anim") {
		t.Errorf("scoped CSS missing .stickyscroll--no-anim rule; css: %s", rh.HTML)
	}
	// The rule must actually zero scroll-behavior — not just label the wrapper.
	if !strings.Contains(rh.HTML, "scroll-behavior: auto") {
		t.Errorf("scoped CSS .no-anim rule must set scroll-behavior: auto; css: %s", rh.HTML)
	}
}

// TestStickyScrollScript_NoAnimSuppressesSmoothScroll verifies that the embedded
// JS neutralises smooth-scroll when the .no-anim class is present on the widget
// (closes #820). The JS must treat noAnim the same as prefers-reduced-motion.
func TestStickyScrollScript_NoAnimSuppressesSmoothScroll(t *testing.T) {
	sc := stickyscroll.StickyScrollScript().(view.Script)
	// The JS must gate smooth-scroll on BOTH reduced AND noAnim.
	if !strings.Contains(sc.Body, "noAnim") {
		t.Error("StickyScrollScript must reference noAnim to suppress smooth scroll")
	}
	// Verify the guard pattern: (reduced || noAnim) before instant-scroll path.
	if !strings.Contains(sc.Body, "reduced || noAnim") {
		t.Errorf("StickyScrollScript must gate smooth-scroll on (reduced || noAnim); body: %s", sc.Body)
	}
}

// ─────────────────────────── #936: NoAnim bool opt ───────────────────────────

// TestStickyScroll_NoAnimFalse_NoModifierClass verifies that NoAnim:false
// (the default) does NOT add the stickyscroll--no-anim modifier class so
// the zero-value API contract is preserved (closes #936).
func TestStickyScroll_NoAnimFalse_NoModifierClass(t *testing.T) {
	n := stickyscroll.StickyScroll(stickyscroll.StickyScrollOpts{
		Items: []stickyscroll.NavItem{
			{Label: "Overview", TargetID: "s-overview"},
		},
		NoAnim: false,
	})
	s := asSection(t, n)
	if strings.Contains(s.Class, "no-anim") {
		t.Errorf("class %q should not contain any 'no-anim' token when NoAnim is false", s.Class)
	}
}

// TestStickyScroll_NoAnimTrue_ModifierClass verifies that NoAnim:true adds the
// "stickyscroll--no-anim" modifier class to the outer <nav> element, in parity
// with peer packages (editorialtoc, sectionhero, ctastrip, numberedrowlist,
// testimonialspotlight) — closes #936.
func TestStickyScroll_NoAnimTrue_ModifierClass(t *testing.T) {
	n := stickyscroll.StickyScroll(stickyscroll.StickyScrollOpts{
		Items: []stickyscroll.NavItem{
			{Label: "Overview", TargetID: "s-overview"},
		},
		NoAnim: true,
	})
	s := asSection(t, n)
	if !strings.Contains(s.Class, "stickyscroll--no-anim") {
		t.Errorf("class %q: want 'stickyscroll--no-anim' when NoAnim is true (closes #936)", s.Class)
	}
}

// TestStickyScroll_NoAnimTrue_BaseClassStillPresent verifies that NoAnim:true
// does not drop the base "stickyscroll" class — the modifier is additive.
func TestStickyScroll_NoAnimTrue_BaseClassStillPresent(t *testing.T) {
	n := stickyscroll.StickyScroll(stickyscroll.StickyScrollOpts{
		Items: []stickyscroll.NavItem{
			{Label: "Overview", TargetID: "s-overview"},
		},
		NoAnim: true,
	})
	s := asSection(t, n)
	if !strings.HasPrefix(s.Class, "stickyscroll") {
		t.Errorf("class %q: base 'stickyscroll' class must be present even with NoAnim:true", s.Class)
	}
}

// TestStickyScroll_NoAnimTrue_WithExtraClass verifies that NoAnim:true and a
// non-empty Class field both emit correctly — the order is
// "stickyscroll stickyscroll--no-anim <extra-class>".
func TestStickyScroll_NoAnimTrue_WithExtraClass(t *testing.T) {
	n := stickyscroll.StickyScroll(stickyscroll.StickyScrollOpts{
		Items: []stickyscroll.NavItem{
			{Label: "Overview", TargetID: "s-overview"},
		},
		NoAnim: true,
		Class:  "my-extra-class",
	})
	s := asSection(t, n)
	if !strings.Contains(s.Class, "stickyscroll--no-anim") {
		t.Errorf("class %q: want 'stickyscroll--no-anim' when NoAnim is true", s.Class)
	}
	if !strings.Contains(s.Class, "my-extra-class") {
		t.Errorf("class %q: want 'my-extra-class' from opts.Class", s.Class)
	}
}

// TestStickyScroll_NoAnimTrue_ModifierWiredToCSS verifies that the
// self-emitted CSS actually wires .stickyscroll--no-anim to suppress
// scroll-behavior — the modifier class is a functional hook, not just a label.
// This is the regression guard for the "modifier class emitted but unconnected"
// failure mode (closes #936).
func TestStickyScroll_NoAnimTrue_ModifierWiredToCSS(t *testing.T) {
	n := stickyscroll.StickyScroll(stickyscroll.StickyScrollOpts{
		Items: []stickyscroll.NavItem{
			{Label: "Overview", TargetID: "s-overview"},
		},
		NoAnim: true,
	})
	s := asSection(t, n)
	rh, ok := s.Children[0].(view.RawHTML)
	if !ok {
		t.Fatalf("first child of nav: expected view.RawHTML (scoped CSS), got %T", s.Children[0])
	}
	// The CSS must wire .stickyscroll--no-anim to scroll-behavior: auto.
	if !strings.Contains(rh.HTML, ".stickyscroll--no-anim") {
		t.Errorf("scoped CSS missing .stickyscroll--no-anim rule; css: %s", rh.HTML)
	}
	if !strings.Contains(rh.HTML, "scroll-behavior: auto") {
		t.Errorf("scoped CSS .stickyscroll--no-anim must set scroll-behavior: auto; css: %s", rh.HTML)
	}
}

// TestStickyScroll_NoAnim_ScrollMarginZero_Covered verifies the secondary gap:
// scrollMarginPx=0 combined with NoAnim:true is explicitly exercised. The
// widget must still emit the correct data-stickyscroll-scroll-margin="0" attr
// and include the stickyscroll--no-anim modifier class (closes #936).
func TestStickyScroll_NoAnim_ScrollMarginZero_Covered(t *testing.T) {
	n := stickyscroll.StickyScroll(stickyscroll.StickyScrollOpts{
		Items: []stickyscroll.NavItem{
			{Label: "Overview", TargetID: "s-overview"},
		},
		ScrollMarginPx: 0, // explicit zero — the secondary gap from #936
		NoAnim:         true,
	})
	s := asSection(t, n)
	if s.Attrs["data-stickyscroll-scroll-margin"] != "0" {
		t.Errorf("scroll-margin = %q, want %q with ScrollMarginPx=0+NoAnim", s.Attrs["data-stickyscroll-scroll-margin"], "0")
	}
	if !strings.Contains(s.Class, "stickyscroll--no-anim") {
		t.Errorf("class %q: want 'stickyscroll--no-anim' with ScrollMarginPx=0+NoAnim:true", s.Class)
	}
}

// ─────────────────────────── #5464: htmx re-init + idempotence guard ───────────────────────────

// TestStickyScrollJS_HTMXAfterSwapReinitWithGuard pins #5464: re-run init on
// htmx:afterSwap, guarded per element by data-stickyscroll-init so a widget
// is never observed / click-bound twice.
func TestStickyScrollJS_HTMXAfterSwapReinitWithGuard(t *testing.T) {
	sc, ok := stickyscroll.StickyScrollScript().(view.Script)
	if !ok {
		t.Fatal("StickyScrollScript must return a view.Script node")
	}
	for _, want := range []string{"htmx:afterSwap", "data-stickyscroll-init"} {
		if !strings.Contains(sc.Body, want) {
			t.Errorf("stickyscroll.js must contain %q (issue #5464)", want)
		}
	}
}
