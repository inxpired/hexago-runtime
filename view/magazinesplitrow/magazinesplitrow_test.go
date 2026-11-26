package magazinesplitrow_test

import (
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/magazinesplitrow"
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

// asImage asserts that n is a view.Image and returns it.
func asImage(t *testing.T, n view.Node) view.Image {
	t.Helper()
	img, ok := n.(view.Image)
	if !ok {
		t.Fatalf("expected view.Image, got %T", n)
	}
	return img
}

// asHeading asserts that n is a view.Heading and returns it.
func asHeading(t *testing.T, n view.Node) view.Heading {
	t.Helper()
	h, ok := n.(view.Heading)
	if !ok {
		t.Fatalf("expected view.Heading, got %T", n)
	}
	return h
}

// columnNodes returns the two column children of the outer section, skipping
// the leading RawHTML <style> child that MagazineSplitRow now self-emits as
// its first child (issue #1027).
func columnNodes(t *testing.T, outer view.Section) []view.Node {
	t.Helper()
	// Skip leading RawHTML nodes (the scoped <style> block).
	start := 0
	for start < len(outer.Children) {
		if _, ok := outer.Children[start].(view.RawHTML); ok {
			start++
		} else {
			break
		}
	}
	cols := outer.Children[start:]
	if len(cols) != 2 {
		t.Fatalf("outer: expected 2 column children (after style block), got %d", len(cols))
	}
	return cols
}

// mediaColumn finds the media column child of the outer section. For
// left-media, it is the first column child; for right-media, it is the second.
func mediaColumn(t *testing.T, outer view.Section, side string) view.Section {
	t.Helper()
	cols := columnNodes(t, outer)
	idx := 0
	if side == "right" {
		idx = 1
	}
	return asSection(t, cols[idx])
}

// proseColumn finds the prose column child of the outer section.
func proseColumn(t *testing.T, outer view.Section, side string) view.Section {
	t.Helper()
	cols := columnNodes(t, outer)
	idx := 1
	if side == "right" {
		idx = 0
	}
	return asSection(t, cols[idx])
}

// ─────────────────────────── outer container ───────────────────────────

// TestMagazineSplitRow_OuterTag verifies that the outer element is a
// view.Section with SectionDiv tag.
func TestMagazineSplitRow_OuterTag(t *testing.T) {
	n := magazinesplitrow.MagazineSplitRow(magazinesplitrow.MagazineSplitRowOpts{
		MediaSrc: "/img/alice.webp",
		MediaAlt: "Alice",
	})
	s := asSection(t, n)
	if s.Tag != view.SectionDiv {
		t.Errorf("outer tag = %q, want %q", s.Tag, view.SectionDiv)
	}
}

// TestMagazineSplitRow_OuterBaseClass verifies that the outer element always
// carries the "magazinesplitrow" base class.
func TestMagazineSplitRow_OuterBaseClass(t *testing.T) {
	n := magazinesplitrow.MagazineSplitRow(magazinesplitrow.MagazineSplitRowOpts{
		MediaSrc: "/img/alice.webp",
		MediaAlt: "Alice",
	})
	s := asSection(t, n)
	if !strings.Contains(s.Class, "magazinesplitrow") {
		t.Errorf("outer class %q: want magazinesplitrow", s.Class)
	}
}

// TestMagazineSplitRow_DefaultSide_IsLeft verifies that a zero MediaSide
// produces the "magazinesplitrow--media-left" modifier.
func TestMagazineSplitRow_DefaultSide_IsLeft(t *testing.T) {
	n := magazinesplitrow.MagazineSplitRow(magazinesplitrow.MagazineSplitRowOpts{
		MediaSrc: "/img/alice.webp",
		MediaAlt: "Alice",
	})
	s := asSection(t, n)
	if !strings.Contains(s.Class, "magazinesplitrow--media-left") {
		t.Errorf("class %q: want magazinesplitrow--media-left", s.Class)
	}
}

// TestMagazineSplitRow_RightSide verifies that MediaSide "right" produces
// "magazinesplitrow--media-right" on the outer wrapper.
func TestMagazineSplitRow_RightSide(t *testing.T) {
	n := magazinesplitrow.MagazineSplitRow(magazinesplitrow.MagazineSplitRowOpts{
		MediaSrc:  "/img/bob.webp",
		MediaAlt:  "Bob",
		MediaSide: "right",
	})
	s := asSection(t, n)
	if !strings.Contains(s.Class, "magazinesplitrow--media-right") {
		t.Errorf("class %q: want magazinesplitrow--media-right", s.Class)
	}
}

// TestMagazineSplitRow_ExtraClass_Appended verifies that a non-empty Class is
// appended to the outer class string with a space separator.
func TestMagazineSplitRow_ExtraClass_Appended(t *testing.T) {
	n := magazinesplitrow.MagazineSplitRow(magazinesplitrow.MagazineSplitRowOpts{
		MediaSrc: "/img/alice.webp",
		MediaAlt: "Alice",
		Class:    "my-custom",
	})
	s := asSection(t, n)
	if !strings.Contains(s.Class, "magazinesplitrow") {
		t.Errorf("class %q: missing magazinesplitrow base", s.Class)
	}
	if !strings.Contains(s.Class, "my-custom") {
		t.Errorf("class %q: want my-custom appended", s.Class)
	}
}

// TestMagazineSplitRow_ID_Emitted verifies that a non-empty ID is forwarded to
// the outer element.
func TestMagazineSplitRow_ID_Emitted(t *testing.T) {
	n := magazinesplitrow.MagazineSplitRow(magazinesplitrow.MagazineSplitRowOpts{
		MediaSrc: "/img/alice.webp",
		MediaAlt: "Alice",
		ID:       "team-alice",
	})
	s := asSection(t, n)
	if s.ID != "team-alice" {
		t.Errorf("ID = %q, want %q", s.ID, "team-alice")
	}
}

// TestMagazineSplitRow_EmptyID_Omitted verifies that an empty ID produces an
// empty ID field on the outer element.
func TestMagazineSplitRow_EmptyID_Omitted(t *testing.T) {
	n := magazinesplitrow.MagazineSplitRow(magazinesplitrow.MagazineSplitRowOpts{
		MediaSrc: "/img/alice.webp",
		MediaAlt: "Alice",
	})
	s := asSection(t, n)
	if s.ID != "" {
		t.Errorf("ID = %q, want empty", s.ID)
	}
}

// ─────────────────────────── two-column structure ───────────────────────────

// TestMagazineSplitRow_TwoChildren verifies that the outer section always has
// exactly three children: the scoped <style> block + two column sections.
func TestMagazineSplitRow_TwoChildren(t *testing.T) {
	n := magazinesplitrow.MagazineSplitRow(magazinesplitrow.MagazineSplitRowOpts{
		MediaSrc: "/img/alice.webp",
		MediaAlt: "Alice",
	})
	s := asSection(t, n)
	// After #1027: 3 children = style block + media column + prose column.
	if len(s.Children) != 3 {
		t.Errorf("outer children = %d, want 3 (style + media + prose)", len(s.Children))
	}
	// First child must be the scoped <style> RawHTML.
	if _, ok := s.Children[0].(view.RawHTML); !ok {
		t.Errorf("Children[0] = %T, want view.RawHTML (scoped <style>)", s.Children[0])
	}
}

// TestMagazineSplitRow_LeftSide_ColumnOrder verifies that for left-media the
// DOM order is [style, media, prose] so tab order matches visual order.
func TestMagazineSplitRow_LeftSide_ColumnOrder(t *testing.T) {
	n := magazinesplitrow.MagazineSplitRow(magazinesplitrow.MagazineSplitRowOpts{
		MediaSrc:  "/img/alice.webp",
		MediaAlt:  "Alice",
		MediaSide: "left",
	})
	s := asSection(t, n)
	if len(s.Children) != 3 {
		t.Fatalf("outer children = %d, want 3 (style + media + prose)", len(s.Children))
	}
	// Children[0] must be the scoped <style> RawHTML.
	if _, ok := s.Children[0].(view.RawHTML); !ok {
		t.Errorf("left-media children[0] = %T, want view.RawHTML (style)", s.Children[0])
	}
	// Children[1] must be the media column (has magazinesplitrow__media class).
	col1 := asSection(t, s.Children[1])
	if !strings.Contains(col1.Class, "magazinesplitrow__media") {
		t.Errorf("left-media children[1] class %q: want magazinesplitrow__media", col1.Class)
	}
	// Children[2] must be the prose column.
	col2 := asSection(t, s.Children[2])
	if !strings.Contains(col2.Class, "magazinesplitrow__prose") {
		t.Errorf("left-media children[2] class %q: want magazinesplitrow__prose", col2.Class)
	}
}

// TestMagazineSplitRow_RightSide_ColumnOrder verifies that for right-media the
// DOM order is [style, prose, media] so tab order matches visual order.
func TestMagazineSplitRow_RightSide_ColumnOrder(t *testing.T) {
	n := magazinesplitrow.MagazineSplitRow(magazinesplitrow.MagazineSplitRowOpts{
		MediaSrc:  "/img/alice.webp",
		MediaAlt:  "Alice",
		MediaSide: "right",
	})
	s := asSection(t, n)
	if len(s.Children) != 3 {
		t.Fatalf("outer children = %d, want 3 (style + prose + media)", len(s.Children))
	}
	// Children[0] must be the scoped <style> RawHTML.
	if _, ok := s.Children[0].(view.RawHTML); !ok {
		t.Errorf("right-media children[0] = %T, want view.RawHTML (style)", s.Children[0])
	}
	// Children[1] must be the prose column for right-media.
	col1 := asSection(t, s.Children[1])
	if !strings.Contains(col1.Class, "magazinesplitrow__prose") {
		t.Errorf("right-media children[1] class %q: want magazinesplitrow__prose", col1.Class)
	}
	// Children[2] must be the media column.
	col2 := asSection(t, s.Children[2])
	if !strings.Contains(col2.Class, "magazinesplitrow__media") {
		t.Errorf("right-media children[2] class %q: want magazinesplitrow__media", col2.Class)
	}
}

// ─────────────────────────── media column: shapes ───────────────────────────

// TestMagazineSplitRow_DefaultShape_IsCircle verifies that a zero MediaShape
// produces the "magazinesplitrow__media--circle" modifier on the media column.
func TestMagazineSplitRow_DefaultShape_IsCircle(t *testing.T) {
	n := magazinesplitrow.MagazineSplitRow(magazinesplitrow.MagazineSplitRowOpts{
		MediaSrc: "/img/alice.webp",
		MediaAlt: "Alice",
	})
	s := asSection(t, n)
	media := mediaColumn(t, s, "left")
	if !strings.Contains(media.Class, "magazinesplitrow__media--circle") {
		t.Errorf("media class %q: want magazinesplitrow__media--circle", media.Class)
	}
}

// TestMagazineSplitRow_ShapeCircle verifies that MediaShapeCircle produces the
// circle modifier.
func TestMagazineSplitRow_ShapeCircle(t *testing.T) {
	n := magazinesplitrow.MagazineSplitRow(magazinesplitrow.MagazineSplitRowOpts{
		MediaSrc:   "/img/alice.webp",
		MediaAlt:   "Alice",
		MediaShape: magazinesplitrow.MediaShapeCircle,
	})
	s := asSection(t, n)
	media := mediaColumn(t, s, "left")
	if !strings.Contains(media.Class, "magazinesplitrow__media--circle") {
		t.Errorf("media class %q: want magazinesplitrow__media--circle", media.Class)
	}
}

// TestMagazineSplitRow_ShapeRounded verifies that MediaShapeRounded produces
// the "magazinesplitrow__media--rounded" modifier.
func TestMagazineSplitRow_ShapeRounded(t *testing.T) {
	n := magazinesplitrow.MagazineSplitRow(magazinesplitrow.MagazineSplitRowOpts{
		MediaSrc:   "/img/alice.webp",
		MediaAlt:   "Alice",
		MediaShape: magazinesplitrow.MediaShapeRounded,
	})
	s := asSection(t, n)
	media := mediaColumn(t, s, "left")
	if !strings.Contains(media.Class, "magazinesplitrow__media--rounded") {
		t.Errorf("media class %q: want magazinesplitrow__media--rounded", media.Class)
	}
}

// TestMagazineSplitRow_MediaColumn_HasBaseClass verifies that the media column
// always carries the "magazinesplitrow__media" base class regardless of shape.
func TestMagazineSplitRow_MediaColumn_HasBaseClass(t *testing.T) {
	for _, shape := range []magazinesplitrow.MediaShape{
		magazinesplitrow.MediaShapeCircle,
		magazinesplitrow.MediaShapeRounded,
	} {
		n := magazinesplitrow.MagazineSplitRow(magazinesplitrow.MagazineSplitRowOpts{
			MediaSrc:   "/img/alice.webp",
			MediaAlt:   "Alice",
			MediaShape: shape,
		})
		s := asSection(t, n)
		media := mediaColumn(t, s, "left")
		if !strings.Contains(media.Class, "magazinesplitrow__media") {
			t.Errorf("shape %q: media class %q: want magazinesplitrow__media", shape, media.Class)
		}
	}
}

// ─────────────────────────── media image ───────────────────────────

// TestMagazineSplitRow_Image_Src verifies that the MediaSrc URL appears in
// the view.Image node inside the media column.
func TestMagazineSplitRow_Image_Src(t *testing.T) {
	n := magazinesplitrow.MagazineSplitRow(magazinesplitrow.MagazineSplitRowOpts{
		MediaSrc: "/img/alice.webp",
		MediaAlt: "Portrait of Alice",
	})
	s := asSection(t, n)
	media := mediaColumn(t, s, "left")
	if len(media.Children) != 1 {
		t.Fatalf("media children = %d, want 1", len(media.Children))
	}
	img := asImage(t, media.Children[0])
	if img.Src != "/img/alice.webp" {
		t.Errorf("img.Src = %q, want /img/alice.webp", img.Src)
	}
}

// TestMagazineSplitRow_Image_Alt verifies that the MediaAlt text is forwarded
// to the view.Image node.
func TestMagazineSplitRow_Image_Alt(t *testing.T) {
	n := magazinesplitrow.MagazineSplitRow(magazinesplitrow.MagazineSplitRowOpts{
		MediaSrc: "/img/alice.webp",
		MediaAlt: "Portrait of Alice",
	})
	s := asSection(t, n)
	media := mediaColumn(t, s, "left")
	img := asImage(t, media.Children[0])
	if img.Alt != "Portrait of Alice" {
		t.Errorf("img.Alt = %q, want Portrait of Alice", img.Alt)
	}
}

// TestMagazineSplitRow_Image_LazyLoading verifies that the view.Image node
// carries Loading: "lazy" for performance.
func TestMagazineSplitRow_Image_LazyLoading(t *testing.T) {
	n := magazinesplitrow.MagazineSplitRow(magazinesplitrow.MagazineSplitRowOpts{
		MediaSrc: "/img/alice.webp",
		MediaAlt: "Alice",
	})
	s := asSection(t, n)
	media := mediaColumn(t, s, "left")
	img := asImage(t, media.Children[0])
	if img.Loading != "lazy" {
		t.Errorf("img.Loading = %q, want lazy", img.Loading)
	}
}

// TestMagazineSplitRow_EmptyMediaSrc_NoImage verifies that an empty MediaSrc
// emits the media column wrapper but with no children (no <img> element).
func TestMagazineSplitRow_EmptyMediaSrc_NoImage(t *testing.T) {
	n := magazinesplitrow.MagazineSplitRow(magazinesplitrow.MagazineSplitRowOpts{
		MediaSrc: "",
		MediaAlt: "",
	})
	s := asSection(t, n)
	media := mediaColumn(t, s, "left")
	if len(media.Children) != 0 {
		t.Errorf("empty MediaSrc: media children = %d, want 0", len(media.Children))
	}
}

// TestMagazineSplitRow_EmptyMediaSrc_ColumnStillPresent verifies that the two-
// column layout is preserved even when MediaSrc is empty.
func TestMagazineSplitRow_EmptyMediaSrc_ColumnStillPresent(t *testing.T) {
	n := magazinesplitrow.MagazineSplitRow(magazinesplitrow.MagazineSplitRowOpts{
		MediaSrc: "",
		MediaAlt: "",
	})
	s := asSection(t, n)
	// After #1027: style block + 2 columns = 3 children.
	if len(s.Children) != 3 {
		t.Errorf("empty MediaSrc: outer children = %d, want 3 (style + media + prose)", len(s.Children))
	}
}

// ─────────────────────────── prose column: heading ───────────────────────────

// TestMagazineSplitRow_Heading_Rendered verifies that a non-empty Heading
// appears as a view.Heading node in the prose column.
func TestMagazineSplitRow_Heading_Rendered(t *testing.T) {
	n := magazinesplitrow.MagazineSplitRow(magazinesplitrow.MagazineSplitRowOpts{
		MediaSrc: "/img/alice.webp",
		MediaAlt: "Alice",
		Heading:  "Alice Smith",
	})
	s := asSection(t, n)
	prose := proseColumn(t, s, "left")
	if len(prose.Children) == 0 {
		t.Fatal("prose column has no children; expected heading")
	}
	h := asHeading(t, prose.Children[0])
	if h.Text != "Alice Smith" {
		t.Errorf("heading text = %q, want Alice Smith", h.Text)
	}
}

// TestMagazineSplitRow_Heading_DefaultLevel3 verifies that HeadingLevel 0
// produces a heading level 3.
func TestMagazineSplitRow_Heading_DefaultLevel3(t *testing.T) {
	n := magazinesplitrow.MagazineSplitRow(magazinesplitrow.MagazineSplitRowOpts{
		MediaSrc: "/img/alice.webp",
		MediaAlt: "Alice",
		Heading:  "Alice Smith",
	})
	s := asSection(t, n)
	prose := proseColumn(t, s, "left")
	h := asHeading(t, prose.Children[0])
	if h.Level != 3 {
		t.Errorf("heading level = %d, want 3 (default)", h.Level)
	}
}

// TestMagazineSplitRow_Heading_CustomLevel verifies that HeadingLevel 2
// produces an <h2>.
func TestMagazineSplitRow_Heading_CustomLevel(t *testing.T) {
	n := magazinesplitrow.MagazineSplitRow(magazinesplitrow.MagazineSplitRowOpts{
		MediaSrc:     "/img/alice.webp",
		MediaAlt:     "Alice",
		Heading:      "Team Lead",
		HeadingLevel: 2,
	})
	s := asSection(t, n)
	prose := proseColumn(t, s, "left")
	h := asHeading(t, prose.Children[0])
	if h.Level != 2 {
		t.Errorf("heading level = %d, want 2", h.Level)
	}
}

// TestMagazineSplitRow_Heading_InvalidLevelFallsBack verifies that out-of-range
// HeadingLevel values (0, 7, 99) all fall back to level 3.
func TestMagazineSplitRow_Heading_InvalidLevelFallsBack(t *testing.T) {
	for _, level := range []int{0, 7, 99} {
		n := magazinesplitrow.MagazineSplitRow(magazinesplitrow.MagazineSplitRowOpts{
			MediaSrc:     "/img/alice.webp",
			MediaAlt:     "Alice",
			Heading:      "Alice Smith",
			HeadingLevel: level,
		})
		s := asSection(t, n)
		prose := proseColumn(t, s, "left")
		h := asHeading(t, prose.Children[0])
		if h.Level != 3 {
			t.Errorf("HeadingLevel=%d: got level %d, want 3 (fallback)", level, h.Level)
		}
	}
}

// TestMagazineSplitRow_Heading_Class verifies that the heading carries the
// "magazinesplitrow__heading" scoped class.
func TestMagazineSplitRow_Heading_Class(t *testing.T) {
	n := magazinesplitrow.MagazineSplitRow(magazinesplitrow.MagazineSplitRowOpts{
		MediaSrc: "/img/alice.webp",
		MediaAlt: "Alice",
		Heading:  "Alice Smith",
	})
	s := asSection(t, n)
	prose := proseColumn(t, s, "left")
	h := asHeading(t, prose.Children[0])
	if !strings.Contains(h.Class, "magazinesplitrow__heading") {
		t.Errorf("heading class %q: want magazinesplitrow__heading", h.Class)
	}
}

// TestMagazineSplitRow_EmptyHeading_Omitted verifies that when Heading is
// empty, no view.Heading node is added to the prose column.
func TestMagazineSplitRow_EmptyHeading_Omitted(t *testing.T) {
	body := view.Paragraph{Children: []view.Node{view.Text{Value: "Bio text"}}}
	n := magazinesplitrow.MagazineSplitRow(magazinesplitrow.MagazineSplitRowOpts{
		MediaSrc: "/img/alice.webp",
		MediaAlt: "Alice",
		Heading:  "",
		Body:     body,
	})
	s := asSection(t, n)
	prose := proseColumn(t, s, "left")
	for _, child := range prose.Children {
		if _, ok := child.(view.Heading); ok {
			t.Error("empty Heading must not produce a view.Heading in the prose column")
		}
	}
}

// ─────────────────────────── prose column: body ───────────────────────────

// TestMagazineSplitRow_Body_Rendered verifies that a non-nil Body node
// appears in the prose column.
func TestMagazineSplitRow_Body_Rendered(t *testing.T) {
	body := view.Paragraph{Children: []view.Node{view.Text{Value: "Alice leads our engineering team."}}}
	n := magazinesplitrow.MagazineSplitRow(magazinesplitrow.MagazineSplitRowOpts{
		MediaSrc: "/img/alice.webp",
		MediaAlt: "Alice",
		Heading:  "Alice Smith",
		Body:     body,
	})
	s := asSection(t, n)
	prose := proseColumn(t, s, "left")
	// With heading + body, prose should have 2 children.
	if len(prose.Children) != 2 {
		t.Fatalf("prose children = %d, want 2 (heading + body)", len(prose.Children))
	}
	// Second child should be the Paragraph body.
	if _, ok := prose.Children[1].(view.Paragraph); !ok {
		t.Errorf("prose children[1] = %T, want view.Paragraph", prose.Children[1])
	}
}

// TestMagazineSplitRow_NilBody_Omitted verifies that a nil Body produces
// a prose column with only the heading (when Heading is set).
func TestMagazineSplitRow_NilBody_Omitted(t *testing.T) {
	n := magazinesplitrow.MagazineSplitRow(magazinesplitrow.MagazineSplitRowOpts{
		MediaSrc: "/img/alice.webp",
		MediaAlt: "Alice",
		Heading:  "Alice Smith",
		Body:     nil,
	})
	s := asSection(t, n)
	prose := proseColumn(t, s, "left")
	if len(prose.Children) != 1 {
		t.Errorf("prose children = %d, want 1 (heading only)", len(prose.Children))
	}
}

// TestMagazineSplitRow_ProseColumn_HasClass verifies that the prose column
// carries the "magazinesplitrow__prose" class.
func TestMagazineSplitRow_ProseColumn_HasClass(t *testing.T) {
	n := magazinesplitrow.MagazineSplitRow(magazinesplitrow.MagazineSplitRowOpts{
		MediaSrc: "/img/alice.webp",
		MediaAlt: "Alice",
	})
	s := asSection(t, n)
	prose := proseColumn(t, s, "left")
	if !strings.Contains(prose.Class, "magazinesplitrow__prose") {
		t.Errorf("prose class %q: want magazinesplitrow__prose", prose.Class)
	}
}

// ─────────────────────────── scoped class names ───────────────────────────

// TestMagazineSplitRow_ScopedClassNames_Outer verifies that every token in
// the outer element's class string has the "magazinesplitrow" prefix (the
// optional extra Class field is excluded from this check).
func TestMagazineSplitRow_ScopedClassNames_Outer(t *testing.T) {
	n := magazinesplitrow.MagazineSplitRow(magazinesplitrow.MagazineSplitRowOpts{
		MediaSrc: "/img/alice.webp",
		MediaAlt: "Alice",
	})
	s := asSection(t, n)
	// Only check the first two tokens (base + side modifier); extra Class may not have the prefix.
	for part := range strings.FieldsSeq(s.Class) {
		if !strings.HasPrefix(part, "magazinesplitrow") {
			t.Errorf("outer class part %q does not have magazinesplitrow prefix", part)
		}
	}
}

// TestMagazineSplitRow_ScopedClassNames_MediaColumn verifies that the media
// column's class tokens all have the "magazinesplitrow" prefix.
func TestMagazineSplitRow_ScopedClassNames_MediaColumn(t *testing.T) {
	n := magazinesplitrow.MagazineSplitRow(magazinesplitrow.MagazineSplitRowOpts{
		MediaSrc: "/img/alice.webp",
		MediaAlt: "Alice",
	})
	s := asSection(t, n)
	media := mediaColumn(t, s, "left")
	for part := range strings.FieldsSeq(media.Class) {
		if !strings.HasPrefix(part, "magazinesplitrow") {
			t.Errorf("media class part %q does not have magazinesplitrow prefix", part)
		}
	}
}

// ─────────────────────────── mobile collapse ───────────────────────────

// TestMagazineSplitRow_MobileCollapse_ClassNames verifies that the widget
// emits the scoped class names that consumer CSS targets for the ≤767.98px
// stacked layout.
func TestMagazineSplitRow_MobileCollapse_ClassNames(t *testing.T) {
	n := magazinesplitrow.MagazineSplitRow(magazinesplitrow.MagazineSplitRowOpts{
		MediaSrc: "/img/alice.webp",
		MediaAlt: "Alice",
	})
	s := asSection(t, n)

	if !strings.Contains(s.Class, "magazinesplitrow") {
		t.Errorf("outer class %q: want magazinesplitrow for mobile-collapse targeting", s.Class)
	}

	media := mediaColumn(t, s, "left")
	if !strings.Contains(media.Class, "magazinesplitrow__media") {
		t.Errorf("media class %q: want magazinesplitrow__media for mobile-collapse targeting", media.Class)
	}

	prose := proseColumn(t, s, "left")
	if !strings.Contains(prose.Class, "magazinesplitrow__prose") {
		t.Errorf("prose class %q: want magazinesplitrow__prose for mobile-collapse targeting", prose.Class)
	}
}

// TestMagazineSplitRow_MobileCollapseMaxWidth_ConstantValue verifies the
// breakpoint constant has the expected "767.98px" value. The constant is
// sourced from view.MobileCollapseMaxWidth to ensure a single definition
// across all substrate view primitives (issue #827).
func TestMagazineSplitRow_MobileCollapseMaxWidth_ConstantValue(t *testing.T) {
	if magazinesplitrow.MobileCollapseMaxWidth != "767.98px" {
		t.Errorf("MobileCollapseMaxWidth = %v, want 767.98px", magazinesplitrow.MobileCollapseMaxWidth)
	}
}

// ─────────────────────────── no-anim / reduced-motion ───────────────────────────

// TestMagazineSplitRow_NoAnimClass_Constant verifies the exported constant
// value is "no-anim".
func TestMagazineSplitRow_NoAnimClass_Constant(t *testing.T) {
	if magazinesplitrow.NoAnimClass != "no-anim" {
		t.Errorf("NoAnimClass = %q, want no-anim", magazinesplitrow.NoAnimClass)
	}
}

// TestMagazineSplitRow_NoAnimClass_AppendedViaOpts verifies that passing
// NoAnimClass via MagazineSplitRowOpts.Class includes it in the outer element.
func TestMagazineSplitRow_NoAnimClass_AppendedViaOpts(t *testing.T) {
	n := magazinesplitrow.MagazineSplitRow(magazinesplitrow.MagazineSplitRowOpts{
		MediaSrc: "/img/alice.webp",
		MediaAlt: "Alice",
		Class:    magazinesplitrow.NoAnimClass,
	})
	s := asSection(t, n)
	if !strings.Contains(s.Class, magazinesplitrow.NoAnimClass) {
		t.Errorf("class %q: want %q appended", s.Class, magazinesplitrow.NoAnimClass)
	}
}

// TestMagazineSplitRow_ReducedMotionQuery_Constant verifies the exported
// constant contains the expected CSS media query string.
func TestMagazineSplitRow_ReducedMotionQuery_Constant(t *testing.T) {
	if !strings.Contains(magazinesplitrow.ReducedMotionQuery, "prefers-reduced-motion") {
		t.Errorf("ReducedMotionQuery = %q: want prefers-reduced-motion", magazinesplitrow.ReducedMotionQuery)
	}
}

// ─────────────────────────── MediaShape constants ───────────────────────────

// TestMagazineSplitRow_MediaShapeConstants verifies the bounded MediaShape
// constants have the expected string values.
func TestMagazineSplitRow_MediaShapeConstants(t *testing.T) {
	cases := []struct {
		constant magazinesplitrow.MediaShape
		want     string
	}{
		{magazinesplitrow.MediaShapeCircle, "circle"},
		{magazinesplitrow.MediaShapeRounded, "rounded"},
	}
	for _, tc := range cases {
		if string(tc.constant) != tc.want {
			t.Errorf("MediaShape %q = %q, want %q", tc.constant, string(tc.constant), tc.want)
		}
	}
}

// ─────────────────────────── table-driven: shape × side ───────────────────────────

// TestMagazineSplitRow_ShapeAndSideCombinations exercises all four
// shape × side permutations to verify the modifier class always matches.
func TestMagazineSplitRow_ShapeAndSideCombinations(t *testing.T) {
	tests := []struct {
		name           string
		shape          magazinesplitrow.MediaShape
		side           string
		wantShapeClass string
		wantSideClass  string
	}{
		{
			name:           "circle left",
			shape:          magazinesplitrow.MediaShapeCircle,
			side:           "left",
			wantShapeClass: "magazinesplitrow__media--circle",
			wantSideClass:  "magazinesplitrow--media-left",
		},
		{
			name:           "circle right",
			shape:          magazinesplitrow.MediaShapeCircle,
			side:           "right",
			wantShapeClass: "magazinesplitrow__media--circle",
			wantSideClass:  "magazinesplitrow--media-right",
		},
		{
			name:           "rounded left",
			shape:          magazinesplitrow.MediaShapeRounded,
			side:           "left",
			wantShapeClass: "magazinesplitrow__media--rounded",
			wantSideClass:  "magazinesplitrow--media-left",
		},
		{
			name:           "rounded right",
			shape:          magazinesplitrow.MediaShapeRounded,
			side:           "right",
			wantShapeClass: "magazinesplitrow__media--rounded",
			wantSideClass:  "magazinesplitrow--media-right",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			n := magazinesplitrow.MagazineSplitRow(magazinesplitrow.MagazineSplitRowOpts{
				MediaSrc:   "/img/subject.webp",
				MediaAlt:   "Subject",
				MediaShape: tc.shape,
				MediaSide:  tc.side,
			})
			s := asSection(t, n)

			if !strings.Contains(s.Class, tc.wantSideClass) {
				t.Errorf("outer class %q: want %q", s.Class, tc.wantSideClass)
			}

			media := mediaColumn(t, s, tc.side)
			if !strings.Contains(media.Class, tc.wantShapeClass) {
				t.Errorf("media class %q: want %q", media.Class, tc.wantShapeClass)
			}
		})
	}
}

// ─────────────────────────── table-driven: heading levels ───────────────────────────

// TestMagazineSplitRow_HeadingLevels exercises heading levels 1 through 6.
func TestMagazineSplitRow_HeadingLevels(t *testing.T) {
	for level := 1; level <= 6; level++ {
		n := magazinesplitrow.MagazineSplitRow(magazinesplitrow.MagazineSplitRowOpts{
			MediaSrc:     "/img/alice.webp",
			MediaAlt:     "Alice",
			Heading:      "Alice Smith",
			HeadingLevel: level,
		})
		s := asSection(t, n)
		prose := proseColumn(t, s, "left")
		if len(prose.Children) == 0 {
			t.Fatalf("level %d: prose has no children", level)
		}
		h := asHeading(t, prose.Children[0])
		if h.Level != level {
			t.Errorf("HeadingLevel=%d: got level %d", level, h.Level)
		}
	}
}

// ─────────────────────────── complete row: all fields ───────────────────────────

// TestMagazineSplitRow_FullRow verifies a fully-populated row with all fields
// set: body, heading, custom class, ID, right-media, rounded shape.
func TestMagazineSplitRow_FullRow(t *testing.T) {
	body := view.Section{
		Tag: view.SectionDiv,
		Children: []view.Node{
			view.Paragraph{Children: []view.Node{view.Text{Value: "Lead engineer and architect."}}},
			view.Paragraph{Children: []view.Node{view.Text{Value: "10 years of experience."}}},
		},
	}

	n := magazinesplitrow.MagazineSplitRow(magazinesplitrow.MagazineSplitRowOpts{
		MediaSrc:     "/img/bob.webp",
		MediaAlt:     "Bob portrait",
		MediaShape:   magazinesplitrow.MediaShapeRounded,
		MediaSide:    "right",
		Heading:      "Bob Jones",
		HeadingLevel: 2,
		Body:         body,
		Class:        "my-team-row",
		ID:           "team-bob",
	})

	s := asSection(t, n)

	if s.ID != "team-bob" {
		t.Errorf("ID = %q, want team-bob", s.ID)
	}
	if !strings.Contains(s.Class, "magazinesplitrow--media-right") {
		t.Errorf("class %q: want magazinesplitrow--media-right", s.Class)
	}
	if !strings.Contains(s.Class, "my-team-row") {
		t.Errorf("class %q: want my-team-row", s.Class)
	}

	// For right-media, children are [prose, media].
	prose := proseColumn(t, s, "right")
	if !strings.Contains(prose.Class, "magazinesplitrow__prose") {
		t.Errorf("prose class %q: want magazinesplitrow__prose", prose.Class)
	}
	// Heading + body = 2 prose children.
	if len(prose.Children) != 2 {
		t.Errorf("prose children = %d, want 2 (heading + body)", len(prose.Children))
	}
	h := asHeading(t, prose.Children[0])
	if h.Text != "Bob Jones" {
		t.Errorf("heading text = %q, want Bob Jones", h.Text)
	}
	if h.Level != 2 {
		t.Errorf("heading level = %d, want 2", h.Level)
	}

	media := mediaColumn(t, s, "right")
	if !strings.Contains(media.Class, "magazinesplitrow__media--rounded") {
		t.Errorf("media class %q: want magazinesplitrow__media--rounded", media.Class)
	}
	img := asImage(t, media.Children[0])
	if img.Src != "/img/bob.webp" {
		t.Errorf("img.Src = %q, want /img/bob.webp", img.Src)
	}
}

// ─────────────────────────── #1027 self-emitted CSS regressions ───────────────────────────

// TestMagazineSplitRow_ScopedCSS_Emitted verifies that MagazineSplitRow emits
// a scoped <style> block as its first child (issue #1027).
func TestMagazineSplitRow_ScopedCSS_Emitted(t *testing.T) {
	n := magazinesplitrow.MagazineSplitRow(magazinesplitrow.MagazineSplitRowOpts{
		MediaSrc: "/img/alice.webp",
		MediaAlt: "Alice",
	})
	s := asSection(t, n)
	if len(s.Children) == 0 {
		t.Fatal("outer has no children; expected at least the style block")
	}
	raw, ok := s.Children[0].(view.RawHTML)
	if !ok {
		t.Fatalf("Children[0] = %T, want view.RawHTML (scoped <style>)", s.Children[0])
	}
	if !strings.Contains(raw.HTML, "<style>") {
		t.Errorf("first child RawHTML does not contain <style>; got: %s", raw.HTML)
	}
}

// TestMagazineSplitRow_ScopedCSS_ReducedMotion verifies that the self-emitted
// <style> block contains the @media (prefers-reduced-motion: reduce) guard that
// zeroes BOTH animation AND transition (issue #1027).
func TestMagazineSplitRow_ScopedCSS_ReducedMotion(t *testing.T) {
	n := magazinesplitrow.MagazineSplitRow(magazinesplitrow.MagazineSplitRowOpts{
		MediaSrc: "/img/alice.webp",
		MediaAlt: "Alice",
	})
	s := asSection(t, n)
	raw := s.Children[0].(view.RawHTML)

	if !strings.Contains(raw.HTML, "prefers-reduced-motion") {
		t.Errorf("scoped CSS missing prefers-reduced-motion rule; got: %s", raw.HTML)
	}
	if !strings.Contains(raw.HTML, "animation: none !important") {
		t.Errorf("scoped CSS missing 'animation: none !important' in reduced-motion block; got: %s", raw.HTML)
	}
	if !strings.Contains(raw.HTML, "transition: none !important") {
		t.Errorf("scoped CSS missing 'transition: none !important' in reduced-motion block; got: %s", raw.HTML)
	}
}

// TestMagazineSplitRow_ScopedCSS_NoAnimRule verifies that the self-emitted
// <style> block contains a .no-anim / .magazinesplitrow--no-anim rule that
// provides headless programmatic suppression (issue #1027).
func TestMagazineSplitRow_ScopedCSS_NoAnimRule(t *testing.T) {
	n := magazinesplitrow.MagazineSplitRow(magazinesplitrow.MagazineSplitRowOpts{
		MediaSrc: "/img/alice.webp",
		MediaAlt: "Alice",
	})
	s := asSection(t, n)
	raw := s.Children[0].(view.RawHTML)

	if !strings.Contains(raw.HTML, ".no-anim") {
		t.Errorf("scoped CSS missing .no-anim rule; got: %s", raw.HTML)
	}
	if !strings.Contains(raw.HTML, ".magazinesplitrow--no-anim") {
		t.Errorf("scoped CSS missing .magazinesplitrow--no-anim rule; got: %s", raw.HTML)
	}
}

// TestMagazineSplitRow_NoAnim_TypedField verifies that setting NoAnim: true
// emits the "magazinesplitrow--no-anim" modifier on the outer wrapper. This is
// the typed-field form added in issue #1027 for parity with peer packages
// (bentogrid, balancedcardgrid, sectionhero, stickyscroll).
func TestMagazineSplitRow_NoAnim_TypedField(t *testing.T) {
	n := magazinesplitrow.MagazineSplitRow(magazinesplitrow.MagazineSplitRowOpts{
		MediaSrc: "/img/alice.webp",
		MediaAlt: "Alice",
		NoAnim:   true,
	})
	s := asSection(t, n)
	if !strings.Contains(s.Class, "magazinesplitrow--no-anim") {
		t.Errorf("NoAnim: true: outer class %q: want magazinesplitrow--no-anim modifier", s.Class)
	}
}

// TestMagazineSplitRow_NoAnim_False_NoModifier verifies that NoAnim: false
// (the default) does not add the no-anim modifier to the outer wrapper.
func TestMagazineSplitRow_NoAnim_False_NoModifier(t *testing.T) {
	n := magazinesplitrow.MagazineSplitRow(magazinesplitrow.MagazineSplitRowOpts{
		MediaSrc: "/img/alice.webp",
		MediaAlt: "Alice",
		NoAnim:   false,
	})
	s := asSection(t, n)
	if strings.Contains(s.Class, "magazinesplitrow--no-anim") {
		t.Errorf("NoAnim: false: outer class %q should not contain magazinesplitrow--no-anim", s.Class)
	}
}

// TestMagazineSplitRow_ScopedCSS_Constant verifies the exported ScopedCSS
// function returns CSS containing both the reduced-motion and the no-anim rules.
func TestMagazineSplitRow_ScopedCSS_Constant(t *testing.T) {
	css := magazinesplitrow.ScopedCSS()
	if !strings.Contains(css, "prefers-reduced-motion: reduce") {
		t.Errorf("ScopedCSS missing prefers-reduced-motion: reduce; css=%s", css)
	}
	if !strings.Contains(css, "animation: none !important") {
		t.Errorf("ScopedCSS missing animation: none !important; css=%s", css)
	}
	if !strings.Contains(css, "transition: none !important") {
		t.Errorf("ScopedCSS missing transition: none !important; css=%s", css)
	}
}

// ─────────────────────────── #1075 mobile-collapse self-emit ───────────────────────────

// TestMagazineSplitRow_ScopedCSS_MobileCollapse verifies that the self-emitted
// <style> block contains the @media (max-width: 767.98px) mobile-collapse rule
// (issue #1075 — #829-class consistency gap vs bentogrid/iconcard/stickyscroll).
func TestMagazineSplitRow_ScopedCSS_MobileCollapse(t *testing.T) {
	n := magazinesplitrow.MagazineSplitRow(magazinesplitrow.MagazineSplitRowOpts{
		MediaSrc: "/img/alice.webp",
		MediaAlt: "Alice",
	})
	s := asSection(t, n)
	raw := s.Children[0].(view.RawHTML)

	if !strings.Contains(raw.HTML, "max-width: 767.98px") {
		t.Errorf("scoped CSS missing @media (max-width: 767.98px) mobile-collapse rule; got: %s", raw.HTML)
	}
	if !strings.Contains(raw.HTML, "flex-direction: column") {
		t.Errorf("scoped CSS missing flex-direction: column in mobile-collapse block; got: %s", raw.HTML)
	}
	if !strings.Contains(raw.HTML, ".magazinesplitrow__media") {
		t.Errorf("scoped CSS missing .magazinesplitrow__media selector in mobile-collapse block; got: %s", raw.HTML)
	}
}

// TestMagazineSplitRow_ScopedCSS_MobileCollapse_BreakpointValue verifies that
// the mobile-collapse breakpoint matches the canonical view.MobileCollapseMaxWidth
// constant ("767.98px") — not a hand-rolled value.
func TestMagazineSplitRow_ScopedCSS_MobileCollapse_BreakpointValue(t *testing.T) {
	n := magazinesplitrow.MagazineSplitRow(magazinesplitrow.MagazineSplitRowOpts{
		MediaSrc: "/img/alice.webp",
		MediaAlt: "Alice",
	})
	s := asSection(t, n)
	raw := s.Children[0].(view.RawHTML)

	want := magazinesplitrow.MobileCollapseMaxWidth // "767.98px"
	if !strings.Contains(raw.HTML, want) {
		t.Errorf("scoped CSS breakpoint does not contain %q; got: %s", want, raw.HTML)
	}
}

// TestMagazineSplitRow_ScopedCSS_Constant_MobileCollapse verifies the exported
// ScopedCSS function also returns CSS containing the mobile-collapse rule (issue #1075).
func TestMagazineSplitRow_ScopedCSS_Constant_MobileCollapse(t *testing.T) {
	css := magazinesplitrow.ScopedCSS()
	if !strings.Contains(css, magazinesplitrow.MobileCollapseMaxWidth) {
		t.Errorf("ScopedCSS missing @media (max-width: %s); css=%s", magazinesplitrow.MobileCollapseMaxWidth, css)
	}
	if !strings.Contains(css, "flex-direction: column") {
		t.Errorf("ScopedCSS missing flex-direction: column in mobile-collapse block; css=%s", css)
	}
}
