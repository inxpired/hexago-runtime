package editorialtoc_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/editorialtoc"
)

// asSection asserts that n is a view.Section and returns it, failing loud.
func asSection(t *testing.T, n view.Node) view.Section {
	t.Helper()
	s, ok := n.(view.Section)
	if !ok {
		t.Fatalf("expected view.Section, got %T", n)
	}
	return s
}

// findSectionByTag finds the first view.Section with the given tag among nodes.
func findSectionByTag(t *testing.T, nodes []view.Node, tag view.SectionTag) view.Section {
	t.Helper()
	for _, n := range nodes {
		if s, ok := n.(view.Section); ok && s.Tag == tag {
			return s
		}
	}
	t.Fatalf("no view.Section with tag %q found among %d nodes", tag, len(nodes))
	return view.Section{}
}

// findOL finds the first <ol> Section in nodes. The editorialtoc list is
// emitted as an ordered list (SectionOl) so that screen readers convey item
// position and total count per WCAG 1.3.1.
func findOL(t *testing.T, nodes []view.Node) view.Section {
	t.Helper()
	return findSectionByTag(t, nodes, view.SectionOl)
}

// findLink finds the first view.Link among nodes.
func findLink(t *testing.T, nodes []view.Node) view.Link {
	t.Helper()
	for _, n := range nodes {
		if l, ok := n.(view.Link); ok {
			return l
		}
	}
	t.Fatalf("no view.Link found among %d nodes", len(nodes))
	return view.Link{}
}

// TestEditorialTOC_OuterNodeIsNav verifies that EditorialTOC returns a
// view.Section with SectionNav tag carrying the "editorialtoc" class prefix.
func TestEditorialTOC_OuterNodeIsNav(t *testing.T) {
	n := editorialtoc.EditorialTOC(editorialtoc.EditorialTOCOpts{
		Items: []editorialtoc.Item{
			{Number: 1, Label: "Introduction", Href: "/intro"},
		},
	})
	s := asSection(t, n)

	if s.Tag != view.SectionNav {
		t.Errorf("outer Tag = %q, want %q", s.Tag, view.SectionNav)
	}
	if !strings.HasPrefix(s.Class, "editorialtoc") {
		t.Errorf("outer class %q: want editorialtoc prefix", s.Class)
	}
}

// TestEditorialTOC_AriaLabelDefault verifies that an empty AriaLabel
// defaults to "Table of contents" on the outer <nav>.
func TestEditorialTOC_AriaLabelDefault(t *testing.T) {
	n := editorialtoc.EditorialTOC(editorialtoc.EditorialTOCOpts{
		Items: []editorialtoc.Item{{Number: 1, Label: "Intro", Href: "/"}},
	})
	s := asSection(t, n)

	got := s.Attrs["aria-label"]
	if got != "Table of contents" {
		t.Errorf("aria-label = %q, want %q", got, "Table of contents")
	}
}

// TestEditorialTOC_AriaLabelCustom verifies that a custom AriaLabel is
// forwarded verbatim to the outer <nav>.
func TestEditorialTOC_AriaLabelCustom(t *testing.T) {
	const custom = "Chapter index"
	n := editorialtoc.EditorialTOC(editorialtoc.EditorialTOCOpts{
		Items:     []editorialtoc.Item{{Number: 1, Label: "Ch1", Href: "/ch1"}},
		AriaLabel: custom,
	})
	s := asSection(t, n)

	if s.Attrs["aria-label"] != custom {
		t.Errorf("aria-label = %q, want %q", s.Attrs["aria-label"], custom)
	}
}

// TestEditorialTOC_NoAnimFalse verifies that NoAnim:false does not add any
// "no-anim" or "editorialtoc-no-anim" modifier to the outer class.
func TestEditorialTOC_NoAnimFalse(t *testing.T) {
	n := editorialtoc.EditorialTOC(editorialtoc.EditorialTOCOpts{
		Items:  []editorialtoc.Item{{Number: 1, Label: "A", Href: "/a"}},
		NoAnim: false,
	})
	s := asSection(t, n)

	if strings.Contains(s.Class, "no-anim") {
		t.Errorf("class %q should not contain any 'no-anim' token when NoAnim is false", s.Class)
	}
}

// TestEditorialTOC_NoAnimTrue verifies that NoAnim:true adds the scoped
// "editorialtoc-no-anim" class (not the unscoped "no-anim") to the outer
// wrapper — fixing issue #881.
func TestEditorialTOC_NoAnimTrue(t *testing.T) {
	n := editorialtoc.EditorialTOC(editorialtoc.EditorialTOCOpts{
		Items:  []editorialtoc.Item{{Number: 1, Label: "A", Href: "/a"}},
		NoAnim: true,
	})
	s := asSection(t, n)

	// Must carry the scoped token.
	if !strings.Contains(s.Class, "editorialtoc-no-anim") {
		t.Errorf("class %q: want 'editorialtoc-no-anim' when NoAnim is true (issue #881)", s.Class)
	}
	// Must NOT carry the bare unscoped token.
	for tok := range strings.FieldsSeq(s.Class) {
		if tok == "no-anim" {
			t.Errorf("class %q: bare 'no-anim' token must not appear; use 'editorialtoc-no-anim' (issue #881)", s.Class)
		}
	}
}

// TestEditorialTOC_ExtraClass verifies that opts.Class is appended to the
// outer wrapper's class string.
func TestEditorialTOC_ExtraClass(t *testing.T) {
	n := editorialtoc.EditorialTOC(editorialtoc.EditorialTOCOpts{
		Items: []editorialtoc.Item{{Number: 1, Label: "A", Href: "/a"}},
		Class: "mt-8 max-w-prose",
	})
	s := asSection(t, n)

	if !strings.Contains(s.Class, "mt-8") {
		t.Errorf("class %q: want 'mt-8'", s.Class)
	}
	if !strings.Contains(s.Class, "max-w-prose") {
		t.Errorf("class %q: want 'max-w-prose'", s.Class)
	}
	if !strings.HasPrefix(s.Class, "editorialtoc") {
		t.Errorf("class %q: 'editorialtoc' must be first token", s.Class)
	}
}

// TestEditorialTOC_ScopedClassPrefix verifies that all tokens in the outer
// class string carry the "editorialtoc-" prefix (or are consumer-supplied
// extra classes). The "no-anim" bare token is no longer accepted — it must
// appear as "editorialtoc-no-anim" (issue #881).
func TestEditorialTOC_ScopedClassPrefix(t *testing.T) {
	n := editorialtoc.EditorialTOC(editorialtoc.EditorialTOCOpts{
		Items:  []editorialtoc.Item{{Number: 1, Label: "A", Href: "/a"}},
		NoAnim: true,
	})
	outer := asSection(t, n)

	for part := range strings.FieldsSeq(outer.Class) {
		if part == "no-anim" {
			// bare "no-anim" must never appear — it is now scoped as
			// "editorialtoc-no-anim" (issue #881).
			t.Errorf("outer class token %q: bare 'no-anim' must not appear; use 'editorialtoc-no-anim'", part)
			continue
		}
		if !strings.HasPrefix(part, "editorialtoc") {
			t.Errorf("outer class token %q does not carry editorialtoc prefix", part)
		}
	}

	// After #1115: first child is the scoped <style> block, second is the <ol>.
	// findOL scans linearly so it still finds the list.
	if len(outer.Children) < 2 {
		t.Fatalf("outer has %d children, want at least 2 (style + ol)", len(outer.Children))
	}
	// First child must be the scoped <style> RawHTML block.
	if _, ok := outer.Children[0].(view.RawHTML); !ok {
		t.Errorf("Children[0] = %T, want view.RawHTML (scoped <style>)", outer.Children[0])
	}
	list := findOL(t, outer.Children)
	if !strings.HasPrefix(list.Class, "editorialtoc-") {
		t.Errorf("list class %q: want editorialtoc- prefix", list.Class)
	}
}

// TestEditorialTOC_ListIsOrderedList verifies that the inner list is emitted
// as SectionOl (<ol>), not SectionUl (<ul>), satisfying ordered-list semantics
// for screen readers (WCAG 1.3.1) — fixing issue #872.
func TestEditorialTOC_ListIsOrderedList(t *testing.T) {
	n := editorialtoc.EditorialTOC(editorialtoc.EditorialTOCOpts{
		Items: []editorialtoc.Item{
			{Number: 1, Label: "Alpha", Href: "/alpha"},
		},
	})
	outer := asSection(t, n)

	// After #1115: Children[0] = scoped <style>, Children[1] = <ol>.
	if len(outer.Children) < 2 {
		t.Fatalf("outer has %d children, want at least 2 (style + ol)", len(outer.Children))
	}

	list := asSection(t, outer.Children[1])
	if list.Tag != view.SectionOl {
		t.Errorf("inner list Tag = %q, want %q (SectionOl) — issue #872", list.Tag, view.SectionOl)
	}
	// Belt-and-suspenders: must NOT be an unordered list.
	if list.Tag == view.SectionUl {
		t.Errorf("inner list must not be SectionUl; editorialtoc is an ordered list (issue #872)")
	}
}

// TestEditorialTOC_ItemCount verifies that the number of <li> children in
// the <ol> matches the number of items supplied.
func TestEditorialTOC_ItemCount(t *testing.T) {
	items := []editorialtoc.Item{
		{Number: 1, Label: "Alpha", Href: "/alpha"},
		{Number: 2, Label: "Beta", Href: "/beta"},
		{Number: 3, Label: "Gamma", Href: "/gamma"},
	}
	n := editorialtoc.EditorialTOC(editorialtoc.EditorialTOCOpts{Items: items})
	outer := asSection(t, n)
	list := findOL(t, outer.Children)

	if len(list.Children) != len(items) {
		t.Errorf("list has %d children, want %d", len(list.Children), len(items))
	}
}

// TestEditorialTOC_EmptyItems verifies that zero items produces an outer
// <nav> with an inner <ol> containing no children (not a nil node).
func TestEditorialTOC_EmptyItems(t *testing.T) {
	n := editorialtoc.EditorialTOC(editorialtoc.EditorialTOCOpts{Items: nil})
	outer := asSection(t, n)
	list := findOL(t, outer.Children)

	if len(list.Children) != 0 {
		t.Errorf("expected 0 children for empty Items, got %d", len(list.Children))
	}
}

// TestEditorialTOC_ItemLinkHref verifies that each item's Href and Label are
// wired to the view.Link inside the <li>.
func TestEditorialTOC_ItemLinkHref(t *testing.T) {
	n := editorialtoc.EditorialTOC(editorialtoc.EditorialTOCOpts{
		Items: []editorialtoc.Item{
			{Number: 1, Label: "Getting Started", Href: "/getting-started"},
		},
	})
	outer := asSection(t, n)
	list := findOL(t, outer.Children)

	if len(list.Children) == 0 {
		t.Fatal("no <li> children")
	}
	li := asSection(t, list.Children[0])
	lnk := findLink(t, li.Children)

	if lnk.Href != "/getting-started" {
		t.Errorf("link Href = %q, want %q", lnk.Href, "/getting-started")
	}
	if lnk.Label != "Getting Started" {
		t.Errorf("link Label = %q, want %q", lnk.Label, "Getting Started")
	}
}

// TestEditorialTOC_ItemLinkClass verifies that the link carries the
// scoped "editorialtoc-label" class.
func TestEditorialTOC_ItemLinkClass(t *testing.T) {
	n := editorialtoc.EditorialTOC(editorialtoc.EditorialTOCOpts{
		Items: []editorialtoc.Item{
			{Number: 1, Label: "Intro", Href: "/"},
		},
	})
	outer := asSection(t, n)
	list := findOL(t, outer.Children)
	li := asSection(t, list.Children[0])
	lnk := findLink(t, li.Children)

	if lnk.Class != "editorialtoc-label" {
		t.Errorf("link Class = %q, want %q", lnk.Class, "editorialtoc-label")
	}
}

// TestEditorialTOC_NoThumbnailWhenSrcEmpty verifies that when ThumbnailSrc
// is empty, the <li> has no thumbnail child (exactly 2 children: number span
// and label link).
func TestEditorialTOC_NoThumbnailWhenSrcEmpty(t *testing.T) {
	n := editorialtoc.EditorialTOC(editorialtoc.EditorialTOCOpts{
		Items: []editorialtoc.Item{
			{Number: 1, Label: "No thumb", Href: "/no-thumb"},
		},
	})
	outer := asSection(t, n)
	list := findOL(t, outer.Children)
	li := asSection(t, list.Children[0])

	// Exactly 2 children: number span + link.
	if len(li.Children) != 2 {
		t.Errorf("<li> children = %d, want 2 (number + link only)", len(li.Children))
	}
}

// TestEditorialTOC_ThumbnailPresent verifies that when ThumbnailSrc is set,
// a thumbnail sub-tree is present as the third <li> child.
func TestEditorialTOC_ThumbnailPresent(t *testing.T) {
	n := editorialtoc.EditorialTOC(editorialtoc.EditorialTOCOpts{
		Items: []editorialtoc.Item{
			{
				Number:       1,
				Label:        "With thumb",
				Href:         "/with-thumb",
				ThumbnailSrc: "/img/thumb.webp",
				ThumbnailAlt: "Preview thumbnail",
			},
		},
	})
	outer := asSection(t, n)
	list := findOL(t, outer.Children)
	li := asSection(t, list.Children[0])

	// Exactly 3 children: number span + link + thumbnail div.
	if len(li.Children) != 3 {
		t.Errorf("<li> children = %d, want 3 (number + link + thumb)", len(li.Children))
	}

	thumb := asSection(t, li.Children[2])
	if thumb.Class != "editorialtoc-thumb" {
		t.Errorf("thumb class = %q, want %q", thumb.Class, "editorialtoc-thumb")
	}
	if thumb.Attrs["aria-hidden"] != "true" {
		t.Errorf("thumb aria-hidden = %q, want %q", thumb.Attrs["aria-hidden"], "true")
	}
}

// TestEditorialTOC_ThumbnailImage verifies that the thumbnail wraps a
// view.Image with the correct Src, Alt, and loading hint.
func TestEditorialTOC_ThumbnailImage(t *testing.T) {
	const src = "/img/article-thumb.webp"
	const alt = "Article preview"
	n := editorialtoc.EditorialTOC(editorialtoc.EditorialTOCOpts{
		Items: []editorialtoc.Item{
			{Number: 1, Label: "Article", Href: "/article", ThumbnailSrc: src, ThumbnailAlt: alt},
		},
	})
	outer := asSection(t, n)
	list := findOL(t, outer.Children)
	li := asSection(t, list.Children[0])
	thumb := asSection(t, li.Children[2])

	if len(thumb.Children) == 0 {
		t.Fatal("thumb has no children")
	}
	img, ok := thumb.Children[0].(view.Image)
	if !ok {
		t.Fatalf("thumb child = %T, want view.Image", thumb.Children[0])
	}

	if img.Src != src {
		t.Errorf("img.Src = %q, want %q", img.Src, src)
	}
	if img.Alt != alt {
		t.Errorf("img.Alt = %q, want %q", img.Alt, alt)
	}
	if img.Loading != "lazy" {
		t.Errorf("img.Loading = %q, want %q", img.Loading, "lazy")
	}
	if img.Attrs["decoding"] != "async" {
		t.Errorf("img.Attrs[decoding] = %q, want %q", img.Attrs["decoding"], "async")
	}
}

// TestEditorialTOC_ReducedMotionPath_NoAnim verifies that NoAnim:true adds the
// scoped "editorialtoc-no-anim" class — this is the IR-level signal for the
// reduced-motion / headless path. The CSS consumer uses
// .editorialtoc.editorialtoc-no-anim to suppress all hover float/fade
// transitions (issue #881).
func TestEditorialTOC_ReducedMotionPath_NoAnim(t *testing.T) {
	n := editorialtoc.EditorialTOC(editorialtoc.EditorialTOCOpts{
		Items: []editorialtoc.Item{
			{Number: 1, Label: "A", Href: "/a", ThumbnailSrc: "/img/a.webp", ThumbnailAlt: "A"},
		},
		NoAnim: true,
	})
	outer := asSection(t, n)

	if !strings.Contains(outer.Class, "editorialtoc-no-anim") {
		t.Errorf("class %q: want 'editorialtoc-no-anim' for reduced-motion path (issue #881)", outer.Class)
	}
	// Thumbnail is still present in the DOM under no-anim (CSS hides the
	// animation, not the element); the list structure must be complete.
	list := findOL(t, outer.Children)
	li := asSection(t, list.Children[0])
	if len(li.Children) != 3 {
		t.Errorf("under no-anim: <li> children = %d, want 3", len(li.Children))
	}
}

// TestEditorialTOC_NumberSpanAriaHidden verifies that the numeral span carries
// aria-hidden="true" so screen readers do NOT double-announce row position.
// The <ol>/<li> structure already conveys ordinal position per WCAG 1.3.1;
// without aria-hidden the visible numeral text causes a second announcement.
// Regression test for issue #3001 (closes the a11y parity gap with
// numberedrowlist which already had this attribute).
func TestEditorialTOC_NumberSpanAriaHidden(t *testing.T) {
	items := []editorialtoc.Item{
		{Number: 1, Label: "First", Href: "/first"},
		{Number: 2, Label: "Second", Href: "/second"},
	}
	n := editorialtoc.EditorialTOC(editorialtoc.EditorialTOCOpts{Items: items})
	outer := asSection(t, n)
	list := findOL(t, outer.Children)

	for i := range items {
		li := asSection(t, list.Children[i])
		// First child of each <li> is the numeral span.
		numSpan := asSection(t, li.Children[0])
		if numSpan.Class != "editorialtoc-number" {
			t.Errorf("item[%d]: expected editorialtoc-number span as first child, got class %q", i, numSpan.Class)
			continue
		}
		got := numSpan.Attrs["aria-hidden"]
		if got != "true" {
			t.Errorf("item[%d]: numeral span aria-hidden = %q, want \"true\" (issue #3001: "+
				"<ol>/<li> already conveys ordinal position per WCAG 1.3.1; "+
				"visible numeral must be hidden from SR to prevent double-announcement)", i, got)
		}
	}
}

// TestEditorialTOC_NumberOrdinal verifies that the number span contains the
// correct ordinal text for each item.
func TestEditorialTOC_NumberOrdinal(t *testing.T) {
	items := []editorialtoc.Item{
		{Number: 1, Label: "First", Href: "/first"},
		{Number: 2, Label: "Second", Href: "/second"},
		{Number: 10, Label: "Tenth", Href: "/tenth"},
	}
	n := editorialtoc.EditorialTOC(editorialtoc.EditorialTOCOpts{Items: items})
	outer := asSection(t, n)
	list := findOL(t, outer.Children)

	for i, item := range items {
		li := asSection(t, list.Children[i])
		// First child should be the number span.
		numSpan := asSection(t, li.Children[0])
		if numSpan.Class != "editorialtoc-number" {
			t.Errorf("item %d: number span class = %q, want %q", i, numSpan.Class, "editorialtoc-number")
		}
		if len(numSpan.Children) == 0 {
			t.Errorf("item %d: number span has no children", i)
			continue
		}
		txt, ok := numSpan.Children[0].(view.Text)
		if !ok {
			t.Errorf("item %d: number span child = %T, want view.Text", i, numSpan.Children[0])
			continue
		}
		want := fmt.Sprintf("%d", item.Number)
		if txt.Value != want {
			t.Errorf("item %d: ordinal text = %q, want %q", i, txt.Value, want)
		}
	}
}

// TestEditorialTOC_MobileCollapseClass verifies that the outer <nav> retains
// the "editorialtoc" prefix class regardless of NoAnim / extra Class so the
// consumer's mobile-collapse CSS rule (@media max-width:767.98px) can target
// .editorialtoc .editorialtoc-thumb without risk of class-name drift.
func TestEditorialTOC_MobileCollapseClass(t *testing.T) {
	cases := []struct {
		name   string
		noAnim bool
		class  string
	}{
		{"plain", false, ""},
		{"no-anim", true, ""},
		{"extra-class", false, "my-section"},
		{"no-anim+extra", true, "my-section"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			n := editorialtoc.EditorialTOC(editorialtoc.EditorialTOCOpts{
				Items:  []editorialtoc.Item{{Number: 1, Label: "A", Href: "/a"}},
				NoAnim: tc.noAnim,
				Class:  tc.class,
			})
			s := asSection(t, n)
			if !strings.HasPrefix(s.Class, "editorialtoc") {
				t.Errorf("class %q: must start with 'editorialtoc' for mobile-collapse targeting", s.Class)
			}
		})
	}
}

// TestEditorialTOC_DataItemAttribute verifies that each <li> carries a
// data-item attribute whose value matches the item's Number string — fixing
// issue #877 (anatomy comment documented data-item="N" but buildItem never
// emitted it).
func TestEditorialTOC_DataItemAttribute(t *testing.T) {
	items := []editorialtoc.Item{
		{Number: 1, Label: "First", Href: "/first"},
		{Number: 2, Label: "Second", Href: "/second"},
		{Number: 7, Label: "Seventh", Href: "/seventh"},
	}
	n := editorialtoc.EditorialTOC(editorialtoc.EditorialTOCOpts{Items: items})
	outer := asSection(t, n)
	list := findOL(t, outer.Children)

	for i, item := range items {
		li := asSection(t, list.Children[i])
		want := fmt.Sprintf("%d", item.Number)
		got := li.Attrs["data-item"]
		if got != want {
			t.Errorf("item[%d] data-item = %q, want %q (issue #877)", i, got, want)
		}
	}
}

// TestEditorialTOC_KeyboardFocusPath verifies that each <li> contains a
// view.Link — the naturally focusable element whose focus triggers the parent's
// :focus-within pseudo-class, making the hover thumbnail reachable by keyboard
// (WCAG 2.1 SC 1.4.13 — issue #874). No tabindex injection is needed: <a>
// elements are focusable by default, and :focus-within on .editorialtoc-item
// fires when the user tabs to the inner <a>.
func TestEditorialTOC_KeyboardFocusPath(t *testing.T) {
	items := []editorialtoc.Item{
		{Number: 1, Label: "Intro", Href: "/intro", ThumbnailSrc: "/img/intro.webp", ThumbnailAlt: "Intro thumb"},
		{Number: 2, Label: "Body", Href: "/body"},
	}
	n := editorialtoc.EditorialTOC(editorialtoc.EditorialTOCOpts{Items: items})
	outer := asSection(t, n)
	list := findOL(t, outer.Children)

	for i := range items {
		li := asSection(t, list.Children[i])
		// Must contain a naturally-focusable view.Link (no tabindex=-1 or
		// similar that would remove it from the tab order).
		var hasLink bool
		for _, child := range li.Children {
			if lnk, ok := child.(view.Link); ok {
				hasLink = true
				// The link must have a non-empty Href so it is included in the
				// tab order (href="" or absent removes <a> from tab order).
				if lnk.Href == "" {
					t.Errorf("item[%d]: link has empty Href — not keyboard reachable (issue #874)", i)
				}
			}
		}
		if !hasLink {
			t.Errorf("item[%d]: no view.Link found — keyboard focus path broken (issue #874)", i)
		}
	}
}

// ── self-emitter tests (closes #1115) ──────────────────────────────────

// TestEditorialTOC_ScopedCSS_Emitted verifies that EditorialTOC emits a
// scoped <style> block as the first child of the outer <nav> (self-emitter
// contract, closes #1115).
func TestEditorialTOC_ScopedCSS_Emitted(t *testing.T) {
	n := editorialtoc.EditorialTOC(editorialtoc.EditorialTOCOpts{
		Items: []editorialtoc.Item{{Number: 1, Label: "A", Href: "/a"}},
	})
	outer := asSection(t, n)

	if len(outer.Children) == 0 {
		t.Fatal("outer has no children; expected at least the style block")
	}
	raw, ok := outer.Children[0].(view.RawHTML)
	if !ok {
		t.Fatalf("Children[0] = %T, want view.RawHTML (scoped <style>)", outer.Children[0])
	}
	if !strings.Contains(raw.HTML, "<style>") {
		t.Errorf("first child RawHTML does not contain <style>; got: %s", raw.HTML)
	}
}

// TestEditorialTOC_ScopedCSS_ReducedMotion verifies that the self-emitted
// <style> block contains the @media (prefers-reduced-motion: reduce) guard
// that zeroes BOTH animation AND transition on .editorialtoc-item (§6 contract).
func TestEditorialTOC_ScopedCSS_ReducedMotion(t *testing.T) {
	n := editorialtoc.EditorialTOC(editorialtoc.EditorialTOCOpts{
		Items: []editorialtoc.Item{{Number: 1, Label: "A", Href: "/a"}},
	})
	outer := asSection(t, n)
	raw := outer.Children[0].(view.RawHTML)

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

// TestEditorialTOC_ScopedCSS_MobileCollapse verifies that the self-emitted
// <style> block contains the @media (max-width: 767.98px) mobile-collapse
// rule that hides .editorialtoc-thumb on narrow viewports (closes #1115).
func TestEditorialTOC_ScopedCSS_MobileCollapse(t *testing.T) {
	n := editorialtoc.EditorialTOC(editorialtoc.EditorialTOCOpts{
		Items: []editorialtoc.Item{{Number: 1, Label: "A", Href: "/a"}},
	})
	outer := asSection(t, n)
	raw := outer.Children[0].(view.RawHTML)

	if !strings.Contains(raw.HTML, "max-width: "+editorialtoc.MobileCollapseMaxWidth) {
		t.Errorf("scoped CSS missing @media (max-width: %s); got: %s",
			editorialtoc.MobileCollapseMaxWidth, raw.HTML)
	}
	if !strings.Contains(raw.HTML, ".editorialtoc-thumb") {
		t.Errorf("scoped CSS missing .editorialtoc-thumb selector; got: %s", raw.HTML)
	}
}

// TestEditorialTOC_ScopedCSS_NoAnimRule verifies that the self-emitted
// <style> block contains a .editorialtoc-no-anim programmatic suppression rule.
func TestEditorialTOC_ScopedCSS_NoAnimRule(t *testing.T) {
	n := editorialtoc.EditorialTOC(editorialtoc.EditorialTOCOpts{
		Items: []editorialtoc.Item{{Number: 1, Label: "A", Href: "/a"}},
	})
	outer := asSection(t, n)
	raw := outer.Children[0].(view.RawHTML)

	if !strings.Contains(raw.HTML, ".editorialtoc-no-anim") {
		t.Errorf("scoped CSS missing .editorialtoc-no-anim rule; got: %s", raw.HTML)
	}
}

// TestEditorialTOC_ScopedCSS_Constant verifies the exported ScopedCSS
// function returns CSS containing both the reduced-motion and mobile-collapse
// rules.
func TestEditorialTOC_ScopedCSS_Constant(t *testing.T) {
	css := editorialtoc.ScopedCSS()
	if !strings.Contains(css, "prefers-reduced-motion: reduce") {
		t.Errorf("ScopedCSS missing prefers-reduced-motion: reduce; css=%s", css)
	}
	if !strings.Contains(css, editorialtoc.MobileCollapseMaxWidth) {
		t.Errorf("ScopedCSS missing MobileCollapseMaxWidth %q; css=%s",
			editorialtoc.MobileCollapseMaxWidth, css)
	}
}

// TestEditorialTOC_MobileCollapseMaxWidth_Constant verifies the exported
// MobileCollapseMaxWidth constant has the expected "767.98px" value.
func TestEditorialTOC_MobileCollapseMaxWidth_Constant(t *testing.T) {
	if editorialtoc.MobileCollapseMaxWidth != "767.98px" {
		t.Errorf("MobileCollapseMaxWidth = %v, want 767.98px", editorialtoc.MobileCollapseMaxWidth)
	}
}
