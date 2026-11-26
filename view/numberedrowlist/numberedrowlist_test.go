package numberedrowlist_test

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/htmltmpl"
	"github.com/inxpired/hexago-runtime/view/numberedrowlist"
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

// asLink asserts that n is a view.Link and returns it.
func asLink(t *testing.T, n view.Node) view.Link {
	t.Helper()
	l, ok := n.(view.Link)
	if !ok {
		t.Fatalf("expected view.Link, got %T", n)
	}
	return l
}

// findParagraph finds the first view.Paragraph with the given class inside nodes.
func findParagraph(t *testing.T, nodes []view.Node, class string) view.Paragraph {
	t.Helper()
	for _, n := range nodes {
		if p, ok := n.(view.Paragraph); ok && strings.Contains(p.Class, class) {
			return p
		}
	}
	t.Fatalf("no view.Paragraph with class %q found among %d nodes", class, len(nodes))
	return view.Paragraph{}
}

// findSection finds the first view.Section with the given class inside nodes.
func findSection(t *testing.T, nodes []view.Node, class string) view.Section {
	t.Helper()
	for _, n := range nodes {
		if s, ok := n.(view.Section); ok && strings.Contains(s.Class, class) {
			return s
		}
	}
	t.Fatalf("no view.Section with class %q found among %d nodes", class, len(nodes))
	return view.Section{}
}

// firstText extracts the first view.Text from a slice of nodes.
func firstText(t *testing.T, nodes []view.Node) string {
	t.Helper()
	for _, n := range nodes {
		if txt, ok := n.(view.Text); ok {
			return txt.Value
		}
	}
	t.Fatalf("no view.Text found among %d nodes", len(nodes))
	return ""
}

// unwrapRow asserts that li is a view.Section with tag SectionLi and
// exactly one child (the visual row node), and returns that child.
// Post-#1029 List() wraps every row in an <li> so the surrounding <ol>
// exposes list semantics; the row's own type (Section vs Link) is
// preserved as the <li>'s sole child.
func unwrapRow(t *testing.T, li view.Node) view.Node {
	t.Helper()
	s := asSection(t, li)
	if s.Tag != view.SectionLi {
		t.Fatalf("row wrapper tag = %q, want %q (SectionLi)", s.Tag, view.SectionLi)
	}
	if len(s.Children) != 1 {
		t.Fatalf("<li> wrapper: expected exactly 1 child (the row), got %d", len(s.Children))
	}
	return s.Children[0]
}

// listOl extracts the inner <ol> from the outer <div> wrapper returned by
// numberedrowlist.List(). After #1150 the structure is:
//
//	Section{Tag: SectionDiv}
//	  RawHTML{<style>...</style>}   ← first child
//	  Section{Tag: SectionOl, Class: "numberedrowlist …"}  ← second child
//
// listOl validates the outer-div shape, asserts the <style> is present as
// Children[0], and returns the <ol> Section (Children[1]).
func listOl(t *testing.T, n view.Node) view.Section {
	t.Helper()
	outer := asSection(t, n)
	if outer.Tag != view.SectionDiv {
		t.Fatalf("List() outer tag = %q, want %q (SectionDiv) — HTML5 content-model fix #1150",
			outer.Tag, view.SectionDiv)
	}
	if len(outer.Children) < 2 {
		t.Fatalf("List() outer wrapper has %d children, want ≥2 (style + ol)", len(outer.Children))
	}
	if _, ok := outer.Children[0].(view.RawHTML); !ok {
		t.Fatalf("outer.Children[0] = %T, want view.RawHTML (scoped <style>) — #1150 fix", outer.Children[0])
	}
	ol := asSection(t, outer.Children[1])
	if ol.Tag != view.SectionOl {
		t.Fatalf("outer.Children[1] tag = %q, want %q (SectionOl)", ol.Tag, view.SectionOl)
	}
	return ol
}

// rowChildren returns the <li> children of the <ol> returned by listOl.
// Since #1150 the <ol> no longer contains a <style> child (the <style>
// is in the outer <div>). rowChildren simply returns ol.Children directly.
// The helper is retained so callers stay readable and the contract is clear.
func rowChildren(t *testing.T, ol view.Section) []view.Node {
	t.Helper()
	return ol.Children
}

// TestList_EmptyRows verifies that an empty rows slice still returns the
// correct two-level shape: outer <div> wrapping [<style>, <ol class="numberedrowlist">]
// with no <li> children inside the <ol>.
func TestList_EmptyRows(t *testing.T) {
	n := numberedrowlist.List(nil, numberedrowlist.ListOpts{})
	ol := listOl(t, n)

	if !strings.Contains(ol.Class, "numberedrowlist") {
		t.Errorf("<ol> class %q: want numberedrowlist", ol.Class)
	}
	rows := rowChildren(t, ol)
	if len(rows) != 0 {
		t.Errorf("empty rows: expected 0 <li> children, got %d", len(rows))
	}
}

// TestList_RowCount verifies that the returned <ol> has exactly one <li>
// per RowOpts entry.
func TestList_RowCount(t *testing.T) {
	rows := []numberedrowlist.RowOpts{
		{Name: "Alpha"},
		{Name: "Beta"},
		{Name: "Gamma"},
	}
	n := numberedrowlist.List(rows, numberedrowlist.ListOpts{})
	ol := listOl(t, n)

	rc := rowChildren(t, ol)
	if len(rc) != 3 {
		t.Errorf("expected 3 <li> children (one per row), got %d", len(rc))
	}
}

// TestList_AutoNumeral verifies that rows without an explicit Numeral
// are numbered 1-based ("1", "2", "3", …).
func TestList_AutoNumeral(t *testing.T) {
	rows := []numberedrowlist.RowOpts{
		{Name: "First"},
		{Name: "Second"},
		{Name: "Third"},
	}
	n := numberedrowlist.List(rows, numberedrowlist.ListOpts{})
	ol := listOl(t, n)

	wantLabels := []string{"1", "2", "3"}
	for i, child := range rowChildren(t, ol) {
		row := asSection(t, unwrapRow(t, child))
		numCol := findSection(t, row.Children, "numberedrowlist-numeral")
		label := firstText(t, numCol.Children)
		if label != wantLabels[i] {
			t.Errorf("row[%d] numeral = %q, want %q", i, label, wantLabels[i])
		}
	}
}

// TestList_CustomNumeral verifies that RowOpts.Numeral overrides the
// auto-generated index label.
func TestList_CustomNumeral(t *testing.T) {
	rows := []numberedrowlist.RowOpts{
		{Numeral: "01", Name: "Alpha"},
		{Numeral: "02", Name: "Beta"},
	}
	n := numberedrowlist.List(rows, numberedrowlist.ListOpts{})
	ol := listOl(t, n)

	wantNumerals := []string{"01", "02"}
	for i, child := range rowChildren(t, ol) {
		row := asSection(t, unwrapRow(t, child))
		numCol := findSection(t, row.Children, "numberedrowlist-numeral")
		label := firstText(t, numCol.Children)
		if label != wantNumerals[i] {
			t.Errorf("row[%d] numeral = %q, want %q", i, label, wantNumerals[i])
		}
	}
}

// TestList_NameRendered verifies that RowOpts.Name appears in the content
// column as a paragraph with class "numberedrowlist-name".
func TestList_NameRendered(t *testing.T) {
	rows := []numberedrowlist.RowOpts{
		{Name: "Design Systems"},
	}
	n := numberedrowlist.List(rows, numberedrowlist.ListOpts{})
	ol := listOl(t, n)

	row := asSection(t, unwrapRow(t, rowChildren(t, ol)[0]))
	contentCol := findSection(t, row.Children, "numberedrowlist-content")
	namePara := findParagraph(t, contentCol.Children, "numberedrowlist-name")
	nameText := firstText(t, namePara.Children)

	if nameText != "Design Systems" {
		t.Errorf("name text = %q, want %q", nameText, "Design Systems")
	}
}

// TestList_TaglinePresent verifies that a non-empty Tagline is rendered
// as a "numberedrowlist-tagline" paragraph inside the content column.
func TestList_TaglinePresent(t *testing.T) {
	rows := []numberedrowlist.RowOpts{
		{Name: "Hexago", Tagline: "The substrate framework"},
	}
	n := numberedrowlist.List(rows, numberedrowlist.ListOpts{})
	ol := listOl(t, n)

	row := asSection(t, unwrapRow(t, rowChildren(t, ol)[0]))
	contentCol := findSection(t, row.Children, "numberedrowlist-content")
	taglinePara := findParagraph(t, contentCol.Children, "numberedrowlist-tagline")
	taglineText := firstText(t, taglinePara.Children)

	if taglineText != "The substrate framework" {
		t.Errorf("tagline text = %q, want %q", taglineText, "The substrate framework")
	}
}

// TestList_TaglineAbsent verifies that an empty Tagline produces no
// "numberedrowlist-tagline" paragraph in the content column.
func TestList_TaglineAbsent(t *testing.T) {
	rows := []numberedrowlist.RowOpts{
		{Name: "No tagline row"},
	}
	n := numberedrowlist.List(rows, numberedrowlist.ListOpts{})
	ol := listOl(t, n)

	row := asSection(t, unwrapRow(t, rowChildren(t, ol)[0]))
	contentCol := findSection(t, row.Children, "numberedrowlist-content")

	// Content column should have exactly one child (the name paragraph).
	if len(contentCol.Children) != 1 {
		t.Errorf("expected 1 child (name only), got %d", len(contentCol.Children))
	}
	if _, ok := contentCol.Children[0].(view.Paragraph); !ok {
		t.Errorf("sole content child = %T, want view.Paragraph", contentCol.Children[0])
	}
}

// TestList_ArrowColumn verifies that each row contains a column with
// class "numberedrowlist-arrow" holding the "→" text.
func TestList_ArrowColumn(t *testing.T) {
	rows := []numberedrowlist.RowOpts{
		{Name: "Row with arrow"},
	}
	n := numberedrowlist.List(rows, numberedrowlist.ListOpts{})
	ol := listOl(t, n)

	row := asSection(t, unwrapRow(t, rowChildren(t, ol)[0]))
	arrowCol := findSection(t, row.Children, "numberedrowlist-arrow")
	arrowText := firstText(t, arrowCol.Children)

	if arrowText != "→" {
		t.Errorf("arrow text = %q, want %q", arrowText, "→")
	}
}

// TestList_RowWithHref verifies that when RowOpts.Href is set the row
// is returned as a view.Link (not view.Section) so the entire row area
// is clickable.
func TestList_RowWithHref(t *testing.T) {
	rows := []numberedrowlist.RowOpts{
		{Name: "Clickable", Href: "/services"},
	}
	n := numberedrowlist.List(rows, numberedrowlist.ListOpts{})
	ol := listOl(t, n)

	lnk := asLink(t, unwrapRow(t, rowChildren(t, ol)[0]))
	if lnk.Href != "/services" {
		t.Errorf("link Href = %q, want %q", lnk.Href, "/services")
	}
	if !strings.Contains(lnk.Class, "numberedrowlist-row") {
		t.Errorf("link class %q: want numberedrowlist-row", lnk.Class)
	}
	// Children should still contain the three columns.
	if len(lnk.Children) != 3 {
		t.Errorf("linked row: expected 3 children (numeral+content+arrow), got %d", len(lnk.Children))
	}
}

// TestList_RowWithoutHref verifies that when RowOpts.Href is empty the
// row is a plain view.Section, not a link.
func TestList_RowWithoutHref(t *testing.T) {
	rows := []numberedrowlist.RowOpts{
		{Name: "Static row"},
	}
	n := numberedrowlist.List(rows, numberedrowlist.ListOpts{})
	ol := listOl(t, n)

	if _, ok := unwrapRow(t, rowChildren(t, ol)[0]).(view.Section); !ok {
		t.Errorf("row without Href should be view.Section, got %T", unwrapRow(t, rowChildren(t, ol)[0]))
	}
}

// TestList_NoAnimClass verifies that ListOpts.NoAnim true adds the
// "numberedrowlist-no-anim" class to the inner <ol>.
func TestList_NoAnimClass(t *testing.T) {
	n := numberedrowlist.List(nil, numberedrowlist.ListOpts{NoAnim: true})
	ol := listOl(t, n)

	if !strings.Contains(ol.Class, "numberedrowlist-no-anim") {
		t.Errorf("<ol> class %q: want numberedrowlist-no-anim", ol.Class)
	}
}

// TestList_NoAnimAbsent verifies that ListOpts.NoAnim false (the zero
// value) does NOT add "numberedrowlist-no-anim" to the inner <ol>.
func TestList_NoAnimAbsent(t *testing.T) {
	n := numberedrowlist.List(nil, numberedrowlist.ListOpts{NoAnim: false})
	ol := listOl(t, n)

	if strings.Contains(ol.Class, "numberedrowlist-no-anim") {
		t.Errorf("NoAnim:false should not add no-anim class; got %q", ol.Class)
	}
}

// TestList_ScopedClassNames verifies that all emitted class names on
// the <ol> and each row column carry the "numberedrowlist-" prefix
// to avoid leaking generic names into the consumer's CSS namespace.
func TestList_ScopedClassNames(t *testing.T) {
	rows := []numberedrowlist.RowOpts{
		{Numeral: "01", Name: "Test", Tagline: "Sub"},
	}
	n := numberedrowlist.List(rows, numberedrowlist.ListOpts{})
	ol := listOl(t, n)

	// Check <ol> classes.
	for part := range strings.FieldsSeq(ol.Class) {
		if !strings.HasPrefix(part, "numberedrowlist") {
			t.Errorf("<ol> class part %q does not have numberedrowlist prefix", part)
		}
	}

	// Check row classes. The <li> wrapper itself is intentionally
	// class-free (no CSS hook needed — semantics only); the visual row
	// node it wraps carries the numberedrowlist-* classes.
	row := asSection(t, unwrapRow(t, rowChildren(t, ol)[0]))
	if !strings.HasPrefix(row.Class, "numberedrowlist") {
		t.Errorf("row class %q does not have numberedrowlist prefix", row.Class)
	}

	// Check column classes.
	for _, child := range row.Children {
		sec, ok := child.(view.Section)
		if !ok {
			continue
		}
		for part := range strings.FieldsSeq(sec.Class) {
			if !strings.HasPrefix(part, "numberedrowlist") {
				t.Errorf("column class part %q does not have numberedrowlist prefix", part)
			}
		}
	}
}

// TestList_AdditionalClass verifies that ListOpts.Class is appended to
// the <ol> class string alongside the fixed "numberedrowlist" base.
func TestList_AdditionalClass(t *testing.T) {
	n := numberedrowlist.List(nil, numberedrowlist.ListOpts{Class: "my-extra-class"})
	ol := listOl(t, n)

	if !strings.Contains(ol.Class, "numberedrowlist") {
		t.Errorf("<ol> class %q: want numberedrowlist base class", ol.Class)
	}
	if !strings.Contains(ol.Class, "my-extra-class") {
		t.Errorf("<ol> class %q: want my-extra-class", ol.Class)
	}
}

// TestList_RowThreeColumns verifies that every non-linked row has
// exactly three direct children: numeral, content, and arrow.
func TestList_RowThreeColumns(t *testing.T) {
	rows := []numberedrowlist.RowOpts{
		{Name: "A"},
		{Name: "B", Tagline: "sub-b"},
	}
	n := numberedrowlist.List(rows, numberedrowlist.ListOpts{})
	ol := listOl(t, n)

	for i, child := range rowChildren(t, ol) {
		row := asSection(t, unwrapRow(t, child))
		if len(row.Children) != 3 {
			t.Errorf("row[%d]: expected 3 columns (numeral+content+arrow), got %d", i, len(row.Children))
		}
	}
}

// TestList_WrapperIsOrderedList verifies that List() returns an outer
// <div> (SectionDiv) whose second child is the <ol> (SectionOl) carrying
// the "numberedrowlist" class. This two-level structure satisfies both
// the HTML5 content-model constraint (WCAG 4.1.2, #1150) — <style> is a
// valid child of <div>, not <ol> — and the list-semantics requirement
// (WCAG 1.3.1, #1029).
func TestList_WrapperIsOrderedList(t *testing.T) {
	n := numberedrowlist.List(nil, numberedrowlist.ListOpts{})
	outer := asSection(t, n)

	if outer.Tag != view.SectionDiv {
		t.Errorf("List() outer tag = %q, want %q (SectionDiv) — HTML5 content-model fix #1150",
			outer.Tag, view.SectionDiv)
	}
	ol := listOl(t, n)
	if ol.Tag != view.SectionOl {
		t.Errorf("inner tag = %q, want %q (SectionOl) — WCAG 1.3.1 list semantics #1029",
			ol.Tag, view.SectionOl)
	}
}

// TestList_RowsAreListItems verifies every row is wrapped in an <li>
// (SectionLi) so the surrounding <ol> is a real list — WCAG 1.3.1
// (#1029). Each <li> has exactly one child: the visual row node.
// After #1150 the <ol> carries NO <style> child (the <style> is in the
// outer <div>), so rowChildren() returns ol.Children directly.
func TestList_RowsAreListItems(t *testing.T) {
	rows := []numberedrowlist.RowOpts{
		{Name: "A"},
		{Name: "B", Href: "/b"},
	}
	n := numberedrowlist.List(rows, numberedrowlist.ListOpts{})
	ol := listOl(t, n)

	rc := rowChildren(t, ol)
	if len(rc) != 2 {
		t.Fatalf("expected 2 <li> row children, got %d", len(rc))
	}
	for i, child := range rc {
		li := asSection(t, child)
		if li.Tag != view.SectionLi {
			t.Errorf("child[%d] tag = %q, want %q (SectionLi)", i, li.Tag, view.SectionLi)
		}
		if len(li.Children) != 1 {
			t.Errorf("child[%d] <li>: expected 1 child (the row), got %d", i, len(li.Children))
		}
	}
}

// TestList_MixedHrefRows verifies that a list may mix linked and
// non-linked rows correctly — each row's type depends only on its own
// RowOpts.Href.
func TestList_MixedHrefRows(t *testing.T) {
	rows := []numberedrowlist.RowOpts{
		{Name: "Static"},
		{Name: "Linked", Href: "/linked"},
		{Name: "Also static"},
	}
	n := numberedrowlist.List(rows, numberedrowlist.ListOpts{})
	ol := listOl(t, n)

	rc := rowChildren(t, ol)
	if _, ok := unwrapRow(t, rc[0]).(view.Section); !ok {
		t.Errorf("row 0 (static): expected view.Section, got %T", unwrapRow(t, rc[0]))
	}
	lnk, ok := unwrapRow(t, rc[1]).(view.Link)
	if !ok {
		t.Errorf("row 1 (linked): expected view.Link, got %T", unwrapRow(t, rc[1]))
	} else if lnk.Href != "/linked" {
		t.Errorf("row 1 href = %q, want /linked", lnk.Href)
	}
	if _, ok := unwrapRow(t, rc[2]).(view.Section); !ok {
		t.Errorf("row 2 (static): expected view.Section, got %T", unwrapRow(t, rc[2]))
	}
}

// ── self-emitter tests (closes #1115, #1150) ───────────────────────────

// TestList_StyleNotDirectOlChild verifies WCAG 4.1.2 / HTML5 content-model
// compliance (closes #1150): the self-emitted <style> block must NOT be a
// direct child of the <ol>. The <ol>'s content model only permits <li>,
// <script>, and <template>. After #1150 the <style> is the first child of
// the outer <div> wrapper instead.
//
// This test is the CI hardening gate for #1150: if List() is reverted to
// place <style> inside <ol>, this test fails.
func TestList_StyleNotDirectOlChild(t *testing.T) {
	n := numberedrowlist.List([]numberedrowlist.RowOpts{{Name: "Row"}}, numberedrowlist.ListOpts{})
	outer := asSection(t, n)

	// Outer element must be a <div>.
	if outer.Tag != view.SectionDiv {
		t.Fatalf("outer tag = %q, want SectionDiv — HTML5 content-model fix #1150", outer.Tag)
	}

	// First child of outer must be the <style> block.
	if len(outer.Children) < 1 {
		t.Fatal("outer wrapper has no children")
	}
	raw, ok := outer.Children[0].(view.RawHTML)
	if !ok {
		t.Fatalf("outer.Children[0] = %T, want view.RawHTML (<style>) — #1150", outer.Children[0])
	}
	if !strings.Contains(raw.HTML, "<style>") {
		t.Errorf("outer.Children[0] RawHTML does not contain <style>; got: %s", raw.HTML)
	}

	// Second child of outer must be the <ol>.
	if len(outer.Children) < 2 {
		t.Fatal("outer wrapper has fewer than 2 children; expected [style, ol]")
	}
	ol := asSection(t, outer.Children[1])
	if ol.Tag != view.SectionOl {
		t.Fatalf("outer.Children[1] tag = %q, want SectionOl — #1150", ol.Tag)
	}

	// <ol> must have NO RawHTML children (no <style> directly in <ol>).
	for i, c := range ol.Children {
		if _, isRaw := c.(view.RawHTML); isRaw {
			t.Errorf("<ol>.Children[%d] is view.RawHTML — <style> must not be a direct "+
				"child of <ol> (HTML5 content-model, WCAG 4.1.2, #1150)", i)
		}
	}
}

// TestList_ScopedCSS_Emitted verifies that List emits a scoped <style> block
// as the first child of the outer <div> wrapper (self-emitter contract
// updated by #1150; previously first child of <ol>).
func TestList_ScopedCSS_Emitted(t *testing.T) {
	n := numberedrowlist.List(nil, numberedrowlist.ListOpts{})
	outer := asSection(t, n)

	if len(outer.Children) == 0 {
		t.Fatal("outer <div> has no children; expected at least the style block")
	}
	raw, ok := outer.Children[0].(view.RawHTML)
	if !ok {
		t.Fatalf("outer.Children[0] = %T, want view.RawHTML (scoped <style>) — #1150", outer.Children[0])
	}
	if !strings.Contains(raw.HTML, "<style>") {
		t.Errorf("first child RawHTML does not contain <style>; got: %s", raw.HTML)
	}
}

// TestList_ScopedCSS_ReducedMotion verifies that the self-emitted <style>
// block contains the @media (prefers-reduced-motion: reduce) guard (§6 contract).
func TestList_ScopedCSS_ReducedMotion(t *testing.T) {
	n := numberedrowlist.List(nil, numberedrowlist.ListOpts{})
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

// TestList_ScopedCSS_MobileCollapse verifies that the self-emitted <style>
// block contains the @media (max-width: 767.98px) mobile-collapse rule (closes
// #1115).
func TestList_ScopedCSS_MobileCollapse(t *testing.T) {
	n := numberedrowlist.List(nil, numberedrowlist.ListOpts{})
	outer := asSection(t, n)
	raw := outer.Children[0].(view.RawHTML)

	if !strings.Contains(raw.HTML, "max-width: "+numberedrowlist.MobileCollapseMaxWidth) {
		t.Errorf("scoped CSS missing @media (max-width: %s); got: %s",
			numberedrowlist.MobileCollapseMaxWidth, raw.HTML)
	}
	if !strings.Contains(raw.HTML, ".numberedrowlist-row") {
		t.Errorf("scoped CSS missing .numberedrowlist-row selector; got: %s", raw.HTML)
	}
}

// TestList_ScopedCSS_NoAnimRule verifies the self-emitted CSS contains a
// .numberedrowlist-no-anim programmatic suppression rule.
func TestList_ScopedCSS_NoAnimRule(t *testing.T) {
	n := numberedrowlist.List(nil, numberedrowlist.ListOpts{})
	outer := asSection(t, n)
	raw := outer.Children[0].(view.RawHTML)

	if !strings.Contains(raw.HTML, ".numberedrowlist-no-anim") {
		t.Errorf("scoped CSS missing .numberedrowlist-no-anim rule; got: %s", raw.HTML)
	}
}

// TestNumberedRowList_ScopedCSS_Constant verifies the exported ScopedCSS
// function returns CSS containing both the reduced-motion and mobile-collapse
// rules.
func TestNumberedRowList_ScopedCSS_Constant(t *testing.T) {
	css := numberedrowlist.ScopedCSS()
	if !strings.Contains(css, "prefers-reduced-motion: reduce") {
		t.Errorf("ScopedCSS missing prefers-reduced-motion: reduce; css=%s", css)
	}
	if !strings.Contains(css, numberedrowlist.MobileCollapseMaxWidth) {
		t.Errorf("ScopedCSS missing MobileCollapseMaxWidth %q; css=%s",
			numberedrowlist.MobileCollapseMaxWidth, css)
	}
}

// TestNumberedRowList_MobileCollapseMaxWidth_Constant verifies the exported
// MobileCollapseMaxWidth constant has the expected "767.98px" value.
func TestNumberedRowList_MobileCollapseMaxWidth_Constant(t *testing.T) {
	if numberedrowlist.MobileCollapseMaxWidth != "767.98px" {
		t.Errorf("MobileCollapseMaxWidth = %v, want 767.98px", numberedrowlist.MobileCollapseMaxWidth)
	}
}

// ─────────────────────────── #2917: numeral aria-hidden ─────────────────────

// TestList_AutoNumeralAriaHidden verifies that when no custom Numeral is set
// the numeral column carries aria-hidden="true" so screen readers do not
// double-announce the row position (the <ol>/<li> already conveys it via
// WCAG 1.3.1 semantics — fixes #2917).
func TestList_AutoNumeralAriaHidden(t *testing.T) {
	rows := []numberedrowlist.RowOpts{
		{Name: "First"},
		{Name: "Second"},
	}
	n := numberedrowlist.List(rows, numberedrowlist.ListOpts{})
	ol := listOl(t, n)

	for i, child := range rowChildren(t, ol) {
		row := asSection(t, unwrapRow(t, child))
		numCol := findSection(t, row.Children, "numberedrowlist-numeral")
		if numCol.Attrs == nil || numCol.Attrs["aria-hidden"] != "true" {
			t.Errorf("row[%d] auto-numeral: want aria-hidden=\"true\" on numeral column (fixes #2917 double-announce); got Attrs=%v",
				i, numCol.Attrs)
		}
	}
}

// TestList_CustomNumeralNoAriaHidden verifies that when RowOpts.Numeral is set
// to a custom label the numeral column does NOT carry aria-hidden, because the
// caller has indicated the label carries meaningful content beyond the ordinal
// position (adversarial-verify caveat from #2917).
func TestList_CustomNumeralNoAriaHidden(t *testing.T) {
	rows := []numberedrowlist.RowOpts{
		{Numeral: "A", Name: "Alpha"},
		{Numeral: "01", Name: "Beta"},
	}
	n := numberedrowlist.List(rows, numberedrowlist.ListOpts{})
	ol := listOl(t, n)

	for i, child := range rowChildren(t, ol) {
		row := asSection(t, unwrapRow(t, child))
		numCol := findSection(t, row.Children, "numberedrowlist-numeral")
		if numCol.Attrs != nil && numCol.Attrs["aria-hidden"] == "true" {
			t.Errorf("row[%d] custom-numeral: numeral column must NOT have aria-hidden=\"true\" (custom label may carry meaning); got Attrs=%v",
				i, numCol.Attrs)
		}
	}
}

// TestList_AutoNumeralAriaHidden_Rendered verifies the fix end-to-end by
// rendering to HTML and checking the emitted attribute — guards against a
// renderer that silently drops Attrs entries.
func TestList_AutoNumeralAriaHidden_Rendered(t *testing.T) {
	rows := []numberedrowlist.RowOpts{
		{Name: "Alpha"},
	}
	n := numberedrowlist.List(rows, numberedrowlist.ListOpts{})

	var buf bytes.Buffer
	r := htmltmpl.New()
	if err := r.RenderFragment(context.Background(), &buf, n); err != nil {
		t.Fatalf("RenderFragment failed: %v", err)
	}
	html := buf.String()

	// Skip past the <style> block so we only inspect the DOM element.
	domStart := strings.Index(html, "</style>")
	if domStart < 0 {
		t.Fatalf("</style> not found in rendered HTML=%s", html)
	}
	dom := html[domStart:]

	numeralIdx := strings.Index(dom, "numberedrowlist-numeral")
	if numeralIdx < 0 {
		t.Fatalf("numberedrowlist-numeral element not found in DOM; html=%s", html)
	}
	// Check the opening tag of the numeral element for aria-hidden.
	snippet := dom[numeralIdx:]
	tagEnd := strings.Index(snippet, ">")
	if tagEnd < 0 {
		tagEnd = min(200, len(snippet))
	}
	if !strings.Contains(snippet[:tagEnd], `aria-hidden="true"`) {
		t.Errorf("auto-numeral rendered element: want aria-hidden=\"true\" in opening tag; got %q", snippet[:tagEnd])
	}
}

// ─────────────────────────── #1936: arrow aria-hidden ───────────────────────────

// TestNumberedRowList_ArrowAriaHidden verifies that the "→" arrow column carries
// aria-hidden="true" so it is invisible to screen readers and does not pollute
// the link's accessible name on linked rows (#1936).
func TestNumberedRowList_ArrowAriaHidden(t *testing.T) {
	rows := []numberedrowlist.RowOpts{
		{Name: "View services", Href: "/services"},
	}
	n := numberedrowlist.List(rows, numberedrowlist.ListOpts{})

	var buf bytes.Buffer
	r := htmltmpl.New()
	if err := r.RenderFragment(context.Background(), &buf, n); err != nil {
		t.Fatalf("RenderFragment failed: %v", err)
	}
	html := buf.String()

	// The scoped <style> block also mentions "numberedrowlist-arrow" as a CSS
	// selector. Skip past the closing </style> tag to reach the DOM element.
	domStart := strings.Index(html, "</style>")
	if domStart < 0 {
		t.Fatalf("</style> not found in rendered HTML=%s", html)
	}
	dom := html[domStart:]

	arrowIdx := strings.Index(dom, "numberedrowlist-arrow")
	if arrowIdx < 0 {
		t.Fatalf("numberedrowlist-arrow element not found in DOM portion; html=%s", html)
	}
	arrowSnippet := dom[arrowIdx:]
	snippetEnd := min(200, len(arrowSnippet))
	if !strings.Contains(arrowSnippet[:snippetEnd], `aria-hidden="true"`) {
		t.Errorf("aria-hidden=\"true\" not found on arrow column element; snippet=%q", arrowSnippet[:snippetEnd])
	}
}
