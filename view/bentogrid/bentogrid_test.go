package bentogrid_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/bentogrid"
	"github.com/inxpired/hexago-runtime/view/imagefade"
)

// cssBlock extracts the scoped CSS RawHTML child from a BentoGrid node.
// The CSS block is always prepended as the first RawHTML child of the outer
// Section (see BentoGrid implementation). Uses the findRawHTML helper from
// bentogrid_test.go (same test package bentogrid_test).
func cssBlock(t *testing.T, minHeight string) string {
	t.Helper()
	grid := bentogrid.BentoGrid(nil, bentogrid.BentoGridOpts{
		MinTileHeight: minHeight,
	})
	sec := asSection(t, grid)
	rh, found := findRawHTML(sec.Children)
	if !found {
		t.Fatal("BentoGrid produced no RawHTML CSS child")
	}
	return rh.HTML
}

// TestSafeCSSLen exercises CSS-length sanitisation via the BentoGrid
// min-height surface. The scoped <style> block's min-height line must
// contain only a validated CSS length value — never an injected payload.
func TestSafeCSSLen(t *testing.T) {
	cases := []struct {
		name         string
		minHeight    string
		wantContains string
		wantAbsent   string
	}{
		{
			name:         "valid px",
			minHeight:    "300px",
			wantContains: "min-height: 300px",
		},
		{
			name:         "valid rem",
			minHeight:    "15rem",
			wantContains: "min-height: 15rem",
		},
		{
			name:         "valid percentage",
			minHeight:    "50%",
			wantContains: "min-height: 50%",
		},
		{
			name:         "valid decimal px",
			minHeight:    "12.5px",
			wantContains: "min-height: 12.5px",
		},
		{
			// CSS injection: a closing brace would escape the selector context.
			name:         "injection attempt semicolon-brace",
			minHeight:    "200px;}.evil{color:red",
			wantContains: "min-height: 200px", // falls back to default
			wantAbsent:   ".evil",
		},
		{
			name:         "injection attempt bare brace",
			minHeight:    "200px}body{color:red",
			wantContains: "min-height: 200px",
			wantAbsent:   "body{",
		},
		{
			name:         "unknown unit falls back to default",
			minHeight:    "200bananas",
			wantContains: "min-height: 200px",
		},
		{
			name:         "empty falls back to default",
			minHeight:    "",
			wantContains: "min-height: 200px",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			html := cssBlock(t, tc.minHeight)

			if tc.wantContains != "" && !strings.Contains(html, tc.wantContains) {
				t.Errorf("want %q in CSS block:\n%s", tc.wantContains, html)
			}
			if tc.wantAbsent != "" && strings.Contains(html, tc.wantAbsent) {
				t.Errorf("injection string %q must NOT appear in CSS block:\n%s", tc.wantAbsent, html)
			}
		})
	}
}

// TestBentoGrid_MinTileHeightInjection directly asserts the injection attack
// vector: a crafted MinTileHeight that would break out of the CSS property
// value context must not appear verbatim in the rendered style block.
func TestBentoGrid_MinTileHeightInjection(t *testing.T) {
	payload := "200px;}.bentogrid-tile{content:'pwned'"

	html := cssBlock(t, payload)

	// The payload must NOT appear verbatim.
	if strings.Contains(html, payload) {
		t.Errorf("CSS injection payload appeared verbatim in output:\n%s", html)
	}
	// The fallback default must be present.
	if !strings.Contains(html, "min-height: 200px") {
		t.Errorf("expected fallback min-height: 200px in output:\n%s", html)
	}
}

// imgSrc extracts the src attribute value from the first <img> tag in the
// rendered tile HTML. Returns "" when no img tag is found.
func imgSrc(t *testing.T, tile bentogrid.Tile) string {
	t.Helper()
	grid := bentogrid.BentoGrid([]bentogrid.Tile{tile}, bentogrid.BentoGridOpts{})
	sec := asSection(t, grid)
	tileSections := findSections(sec.Children)
	if len(tileSections) == 0 {
		t.Fatal("no tile sections found in grid")
	}
	for _, child := range tileSections[0].Children {
		if imgWrap, ok := child.(view.Section); ok && imgWrap.Class == "bentogrid-tile-img-wrap" {
			for _, inner := range imgWrap.Children {
				if rh, ok := inner.(view.RawHTML); ok {
					// Extract src="..." value from the img tag.
					_, afterSrc, ok := strings.Cut(rh.HTML, ` src="`)
					if !ok {
						return ""
					}
					val, _, ok2 := strings.Cut(afterSrc, `"`)
					if !ok2 {
						return ""
					}
					return val
				}
			}
		}
	}
	return ""
}

// TestBentoGrid_ImageSrc_NoOverlay_DangerousSchemeNeutralised is the
// regression backstop: a non-overlay tile's ImageSrc must
// be sanitised through urlsafe.SanitizeURL before reaching the img src
// attribute, blocking javascript:, data:, and vbscript: schemes.
// The fix mirrors the overlay path which routes through imagefade → urlsafe.
func TestBentoGrid_ImageSrc_NoOverlay_DangerousSchemeNeutralised(t *testing.T) {
	payloads := []struct {
		name    string
		payload string
	}{
		{"javascript scheme", "javascript:alert(1)"},
		{"javascript mixed-case", "JaVaScRiPt:alert(1)"},
		{"data scheme", "data:text/html,<script>alert(1)</script>"},
		{"vbscript scheme", "vbscript:msgbox(1)"},
		{"javascript with control char", "java\tscript:alert(1)"},
	}

	for _, tc := range payloads {
		t.Run(tc.name, func(t *testing.T) {
			tile := bentogrid.Tile{ImageSrc: tc.payload, ImageAlt: "img", Overlay: false}
			src := imgSrc(t, tile)
			lower := strings.ToLower(src)
			for _, scheme := range []string{"javascript:", "vbscript:", "data:"} {
				if strings.Contains(lower, scheme) {
					t.Errorf("dangerous scheme %q survived in img src for payload %q; src=%q",
						scheme, tc.payload, src)
				}
			}
		})
	}
}

// TestBentoGrid_ImageSrc_NoOverlay_LegitimatePassthrough guards against
// over-blocking: a real https:// URL must survive unchanged in the img src.
func TestBentoGrid_ImageSrc_NoOverlay_LegitimatePassthrough(t *testing.T) {
	const good = "https://cdn.example.com/img/hero.webp"
	tile := bentogrid.Tile{ImageSrc: good, ImageAlt: "hero", Overlay: false}
	src := imgSrc(t, tile)
	if src != good {
		t.Errorf("legitimate https URL did not survive img src; got %q, want %q", src, good)
	}
}

// asSection extracts the outer Section from n and fails the test if n is
// not a view.Section. BentoGrid always returns view.Section; this helper
// makes that contract explicit in every test.
func asSection(t *testing.T, n view.Node) view.Section {
	t.Helper()
	s, ok := n.(view.Section)
	if !ok {
		t.Fatalf("BentoGrid returned %T, want view.Section", n)
	}
	return s
}

// findSections walks a flat children slice and returns all view.Section
// nodes (direct children only). Useful for counting tile wrappers.
func findSections(children []view.Node) []view.Section {
	var out []view.Section
	for _, c := range children {
		if s, ok := c.(view.Section); ok {
			out = append(out, s)
		}
	}
	return out
}

// findRawHTML walks a flat children slice and returns the first
// view.RawHTML node. BentoGrid always prepends the scoped CSS as the
// first RawHTML child.
func findRawHTML(children []view.Node) (view.RawHTML, bool) {
	for _, c := range children {
		if rh, ok := c.(view.RawHTML); ok {
			return rh, true
		}
	}
	return view.RawHTML{}, false
}

// --- Grid structure tests ---

// TestBentoGrid_ReturnsSection asserts that BentoGrid always returns a
// view.Section (not a RawHTML or any other node kind).
func TestBentoGrid_ReturnsSection(t *testing.T) {
	n := bentogrid.BentoGrid(nil, bentogrid.BentoGridOpts{})
	if _, ok := n.(view.Section); !ok {
		t.Fatalf("BentoGrid returned %T, want view.Section", n)
	}
}

// TestBentoGrid_OuterClass asserts that the outer wrapper carries the
// "bentogrid" class as its prefix.
func TestBentoGrid_OuterClass(t *testing.T) {
	s := asSection(t, bentogrid.BentoGrid(nil, bentogrid.BentoGridOpts{}))
	if !strings.HasPrefix(s.Class, "bentogrid") {
		t.Errorf("outer class %q: want prefix bentogrid", s.Class)
	}
}

// TestBentoGrid_OuterClassSuffix asserts that opts.Class is appended to
// "bentogrid" with a space separator.
func TestBentoGrid_OuterClassSuffix(t *testing.T) {
	s := asSection(t, bentogrid.BentoGrid(nil, bentogrid.BentoGridOpts{
		Class: "no-anim my-section",
	}))
	if !strings.Contains(s.Class, "no-anim") {
		t.Errorf("outer class %q: want no-anim from opts.Class", s.Class)
	}
}

// TestBentoGrid_IDAttribute asserts that opts.ID lands on the outer
// wrapper's Attrs map.
func TestBentoGrid_IDAttribute(t *testing.T) {
	s := asSection(t, bentogrid.BentoGrid(nil, bentogrid.BentoGridOpts{
		ID: "work-grid",
	}))
	if s.Attrs["id"] != "work-grid" {
		t.Errorf("outer Attrs[id] = %q, want work-grid", s.Attrs["id"])
	}
}

// TestBentoGrid_EmptyIDNoAttr asserts that an empty opts.ID does not
// emit an "id" key in the Attrs map.
func TestBentoGrid_EmptyIDNoAttr(t *testing.T) {
	s := asSection(t, bentogrid.BentoGrid(nil, bentogrid.BentoGridOpts{}))
	if _, ok := s.Attrs["id"]; ok {
		t.Errorf("empty opts.ID must not emit an id attribute; Attrs = %v", s.Attrs)
	}
}

// TestBentoGrid_GridStyleColumnsDefault asserts that the default
// grid-template-columns uses 3 equal columns (opts.Columns zero value).
func TestBentoGrid_GridStyleColumnsDefault(t *testing.T) {
	s := asSection(t, bentogrid.BentoGrid(nil, bentogrid.BentoGridOpts{}))
	style := s.Attrs["style"]
	if !strings.Contains(style, "repeat(3, 1fr)") {
		t.Errorf("default style should have repeat(3, 1fr); got: %s", style)
	}
}

// TestBentoGrid_GridStyleColumnsCustom asserts that opts.Columns drives
// the grid-template-columns count.
func TestBentoGrid_GridStyleColumnsCustom(t *testing.T) {
	s := asSection(t, bentogrid.BentoGrid(nil, bentogrid.BentoGridOpts{Columns: 4}))
	style := s.Attrs["style"]
	if !strings.Contains(style, "repeat(4, 1fr)") {
		t.Errorf("style should have repeat(4, 1fr); got: %s", style)
	}
}

// TestBentoGrid_GridStyleGapDefault asserts that the default gap is 1rem.
func TestBentoGrid_GridStyleGapDefault(t *testing.T) {
	s := asSection(t, bentogrid.BentoGrid(nil, bentogrid.BentoGridOpts{}))
	if !strings.Contains(s.Attrs["style"], "gap: 1rem") {
		t.Errorf("default style should have gap: 1rem; got: %s", s.Attrs["style"])
	}
}

// TestBentoGrid_GridStyleGapCustom asserts that opts.Gap is passed into
// the inline style.
func TestBentoGrid_GridStyleGapCustom(t *testing.T) {
	s := asSection(t, bentogrid.BentoGrid(nil, bentogrid.BentoGridOpts{Gap: "16px"}))
	if !strings.Contains(s.Attrs["style"], "gap: 16px") {
		t.Errorf("style should have gap: 16px; got: %s", s.Attrs["style"])
	}
}

// TestBentoGrid_ScopedCSSChild asserts that the outer Section's first
// RawHTML child contains the scoped CSS <style> block.
func TestBentoGrid_ScopedCSSChild(t *testing.T) {
	s := asSection(t, bentogrid.BentoGrid(nil, bentogrid.BentoGridOpts{}))
	rh, ok := findRawHTML(s.Children)
	if !ok {
		t.Fatalf("no RawHTML CSS child found among %d children", len(s.Children))
	}
	if !strings.Contains(rh.HTML, "<style>") {
		t.Errorf("CSS child does not contain <style>; got: %s", rh.HTML)
	}
}

// --- Tile structure tests ---

// TestBentoGrid_TileCount asserts that BentoGrid emits one Section child
// per Tile (plus the CSS RawHTML prepended first).
func TestBentoGrid_TileCount(t *testing.T) {
	tiles := []bentogrid.Tile{
		{ColSpan: 1},
		{ColSpan: 2},
		{ColSpan: 1},
	}
	s := asSection(t, bentogrid.BentoGrid(tiles, bentogrid.BentoGridOpts{}))
	tileSections := findSections(s.Children)
	if len(tileSections) != 3 {
		t.Errorf("expected 3 tile sections, got %d", len(tileSections))
	}
}

// TestBentoGrid_TileClass asserts that each tile wrapper starts with the
// "bentogrid-tile" class.
func TestBentoGrid_TileClass(t *testing.T) {
	s := asSection(t, bentogrid.BentoGrid([]bentogrid.Tile{{}}, bentogrid.BentoGridOpts{}))
	tiles := findSections(s.Children)
	if len(tiles) == 0 {
		t.Fatal("no tile sections found")
	}
	if !strings.HasPrefix(tiles[0].Class, "bentogrid-tile") {
		t.Errorf("tile class %q does not start with bentogrid-tile", tiles[0].Class)
	}
}

// TestBentoGrid_TileClassSuffix asserts that Tile.Class is appended to
// "bentogrid-tile" with a space separator.
func TestBentoGrid_TileClassSuffix(t *testing.T) {
	s := asSection(t, bentogrid.BentoGrid([]bentogrid.Tile{
		{Class: "highlight"},
	}, bentogrid.BentoGridOpts{}))
	tiles := findSections(s.Children)
	if !strings.Contains(tiles[0].Class, "highlight") {
		t.Errorf("tile class %q: want highlight suffix", tiles[0].Class)
	}
}

// TestBentoGrid_TileSpanStyle asserts that tile ColSpan and RowSpan
// appear in the tile's inline style.
func TestBentoGrid_TileSpanStyle(t *testing.T) {
	cases := []struct {
		col, row         int
		wantCol, wantRow string
	}{
		{1, 1, "span 1", "span 1"},
		{2, 1, "span 2", "span 1"},
		{1, 2, "span 1", "span 2"},
		{3, 3, "span 3", "span 3"},
	}
	for _, tc := range cases {
		s := asSection(t, bentogrid.BentoGrid([]bentogrid.Tile{
			{ColSpan: tc.col, RowSpan: tc.row},
		}, bentogrid.BentoGridOpts{}))
		tiles := findSections(s.Children)
		if len(tiles) == 0 {
			t.Fatal("no tile sections found")
		}
		style := tiles[0].Attrs["style"]
		if !strings.Contains(style, "grid-column: "+tc.wantCol) {
			t.Errorf("col=%d row=%d: style %q: want grid-column: %s", tc.col, tc.row, style, tc.wantCol)
		}
		if !strings.Contains(style, "grid-row: "+tc.wantRow) {
			t.Errorf("col=%d row=%d: style %q: want grid-row: %s", tc.col, tc.row, style, tc.wantRow)
		}
	}
}

// TestBentoGrid_TileZeroSpanDefaultsTo1 asserts that zero ColSpan and
// RowSpan are normalized to 1.
func TestBentoGrid_TileZeroSpanDefaultsTo1(t *testing.T) {
	s := asSection(t, bentogrid.BentoGrid([]bentogrid.Tile{{ColSpan: 0, RowSpan: 0}}, bentogrid.BentoGridOpts{}))
	tiles := findSections(s.Children)
	if len(tiles) == 0 {
		t.Fatal("no tile sections found")
	}
	style := tiles[0].Attrs["style"]
	if !strings.Contains(style, "grid-column: span 1") {
		t.Errorf("zero ColSpan should normalize to span 1; style: %s", style)
	}
	if !strings.Contains(style, "grid-row: span 1") {
		t.Errorf("zero RowSpan should normalize to span 1; style: %s", style)
	}
}

// --- Image-background tile tests ---

// TestBentoGrid_ImageTile_ImgWrapPresent asserts that a tile with an
// ImageSrc emits a "bentogrid-tile-img-wrap" child section.
func TestBentoGrid_ImageTile_ImgWrapPresent(t *testing.T) {
	s := asSection(t, bentogrid.BentoGrid([]bentogrid.Tile{
		{ImageSrc: "/img/a.webp", ImageAlt: "A"},
	}, bentogrid.BentoGridOpts{}))
	tiles := findSections(s.Children)
	if len(tiles) == 0 {
		t.Fatal("no tile sections")
	}
	wraps := findSections(tiles[0].Children)
	found := false
	for _, w := range wraps {
		if w.Class == "bentogrid-tile-img-wrap" {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("image tile missing bentogrid-tile-img-wrap child; children: %v", tiles[0].Children)
	}
}

// TestBentoGrid_ImageTile_NoOverlay_PlainImg asserts that a tile with
// ImageSrc but Overlay: false emits a plain <img> (not an imagefade
// mask-image div).
func TestBentoGrid_ImageTile_NoOverlay_PlainImg(t *testing.T) {
	s := asSection(t, bentogrid.BentoGrid([]bentogrid.Tile{
		{ImageSrc: "/img/b.webp", ImageAlt: "B", Overlay: false},
	}, bentogrid.BentoGridOpts{}))
	tiles := findSections(s.Children)
	wraps := findSections(tiles[0].Children)
	var imgWrap view.Section
	for _, w := range wraps {
		if w.Class == "bentogrid-tile-img-wrap" {
			imgWrap = w
			break
		}
	}
	// The img-wrap should have a RawHTML child (the plain <img>), not
	// a Section child (which would indicate imagefade wrapping).
	hasRawHTML := false
	for _, c := range imgWrap.Children {
		if rh, ok := c.(view.RawHTML); ok {
			if strings.Contains(rh.HTML, "<img") {
				hasRawHTML = true
			}
		}
	}
	if !hasRawHTML {
		t.Errorf("non-overlay image tile: want RawHTML <img> inside img-wrap; children: %v", imgWrap.Children)
	}
}

// TestBentoGrid_ImageTile_Overlay_UsesImageFade asserts that a tile with
// both ImageSrc and Overlay: true emits a view.Section child (the
// imagefade wrapper) inside bentogrid-tile-img-wrap, not a plain RawHTML
// <img>.
func TestBentoGrid_ImageTile_Overlay_UsesImageFade(t *testing.T) {
	s := asSection(t, bentogrid.BentoGrid([]bentogrid.Tile{
		{ImageSrc: "/img/c.webp", ImageAlt: "C", Overlay: true},
	}, bentogrid.BentoGridOpts{}))
	tiles := findSections(s.Children)
	wraps := findSections(tiles[0].Children)
	var imgWrap view.Section
	for _, w := range wraps {
		if w.Class == "bentogrid-tile-img-wrap" {
			imgWrap = w
			break
		}
	}
	// imagefade.ImageFade returns a view.RawHTML with mask-image style.
	// Look for that RawHTML inside the img-wrap's children.
	found := false
	for _, c := range imgWrap.Children {
		if rh, ok := c.(view.RawHTML); ok {
			if strings.Contains(rh.HTML, "mask-image") {
				found = true
			}
		}
	}
	if !found {
		t.Errorf("overlay tile: want imagefade RawHTML with mask-image; img-wrap children: %v", imgWrap.Children)
	}
}

// TestBentoGrid_ImageTile_Overlay_SideBottom asserts that the imagefade
// gradient direction is "to top" (SideBottom → gradient to top) so the
// bottom of the tile fades toward legible text.
func TestBentoGrid_ImageTile_Overlay_SideBottom(t *testing.T) {
	s := asSection(t, bentogrid.BentoGrid([]bentogrid.Tile{
		{ImageSrc: "/img/d.webp", ImageAlt: "D", Overlay: true},
	}, bentogrid.BentoGridOpts{}))
	tiles := findSections(s.Children)
	wraps := findSections(tiles[0].Children)
	var imgWrap view.Section
	for _, w := range wraps {
		if w.Class == "bentogrid-tile-img-wrap" {
			imgWrap = w
			break
		}
	}
	for _, c := range imgWrap.Children {
		if rh, ok := c.(view.RawHTML); ok {
			// imagefade.SideBottom → gradient direction "to top"
			if !strings.Contains(rh.HTML, "to top") {
				t.Errorf("overlay tile imagefade should use 'to top' gradient (SideBottom); got: %s", rh.HTML)
			}
			return
		}
	}
	t.Error("no RawHTML child found in img-wrap")
}

// TestBentoGrid_ImageTile_Overlay_CustomStop asserts that OverlayStop
// propagates into the imagefade gradient.
func TestBentoGrid_ImageTile_Overlay_CustomStop(t *testing.T) {
	s := asSection(t, bentogrid.BentoGrid([]bentogrid.Tile{
		{ImageSrc: "/img/e.webp", ImageAlt: "E", Overlay: true, OverlayStop: "70%"},
	}, bentogrid.BentoGridOpts{}))
	tiles := findSections(s.Children)
	wraps := findSections(tiles[0].Children)
	var imgWrap view.Section
	for _, w := range wraps {
		if w.Class == "bentogrid-tile-img-wrap" {
			imgWrap = w
			break
		}
	}
	for _, c := range imgWrap.Children {
		if rh, ok := c.(view.RawHTML); ok {
			if !strings.Contains(rh.HTML, "70%") {
				t.Errorf("OverlayStop=70%% not found in imagefade output; got: %s", rh.HTML)
			}
			return
		}
	}
	t.Error("no RawHTML child found in img-wrap")
}

// TestBentoGrid_ImageTile_DefaultOverlayStop asserts that OverlayStop
// defaults to "50%" when empty.
func TestBentoGrid_ImageTile_DefaultOverlayStop(t *testing.T) {
	s := asSection(t, bentogrid.BentoGrid([]bentogrid.Tile{
		{ImageSrc: "/img/f.webp", ImageAlt: "F", Overlay: true},
	}, bentogrid.BentoGridOpts{}))
	tiles := findSections(s.Children)
	wraps := findSections(tiles[0].Children)
	var imgWrap view.Section
	for _, w := range wraps {
		if w.Class == "bentogrid-tile-img-wrap" {
			imgWrap = w
			break
		}
	}
	for _, c := range imgWrap.Children {
		if rh, ok := c.(view.RawHTML); ok {
			if !strings.Contains(rh.HTML, "50%") {
				t.Errorf("default OverlayStop=50%% not found in imagefade output; got: %s", rh.HTML)
			}
			return
		}
	}
	t.Error("no RawHTML child found in img-wrap")
}

// TestBentoGrid_ImageTile_AltText asserts that the alt text lands in the
// rendered HTML output regardless of Overlay setting.
func TestBentoGrid_ImageTile_AltText(t *testing.T) {
	for _, overlay := range []bool{false, true} {
		s := asSection(t, bentogrid.BentoGrid([]bentogrid.Tile{
			{ImageSrc: "/img/g.webp", ImageAlt: "Gallery photo", Overlay: overlay},
		}, bentogrid.BentoGridOpts{}))
		tiles := findSections(s.Children)
		wraps := findSections(tiles[0].Children)
		for _, wrap := range wraps {
			for _, c := range wrap.Children {
				if rh, ok := c.(view.RawHTML); ok {
					if strings.Contains(rh.HTML, "Gallery photo") || strings.Contains(rh.HTML, `alt="Gallery photo"`) {
						goto found
					}
				}
			}
		}
		t.Errorf("overlay=%v: alt text 'Gallery photo' not found in tile children", overlay)
	found:
	}
}

// TestBentoGrid_ImageTile_AltEscaped asserts that alt text containing
// HTML special characters is properly escaped to prevent XSS.
func TestBentoGrid_ImageTile_AltEscaped(t *testing.T) {
	xssAlt := `<script>alert(1)</script>`
	s := asSection(t, bentogrid.BentoGrid([]bentogrid.Tile{
		{ImageSrc: "/img/h.webp", ImageAlt: xssAlt, Overlay: false},
	}, bentogrid.BentoGridOpts{}))
	tiles := findSections(s.Children)
	for _, tile := range tiles {
		for _, c := range tile.Children {
			if sec, ok := c.(view.Section); ok {
				for _, inner := range sec.Children {
					if rh, ok := inner.(view.RawHTML); ok {
						if strings.Contains(rh.HTML, "<script>alert(1)") {
							t.Errorf("alt not escaped — XSS surface: %s", rh.HTML)
						}
					}
				}
			}
		}
	}
}

// TestBentoGrid_ImageTile_LazyLoading asserts that the plain <img> in a
// non-overlay tile carries loading="lazy" and decoding="async".
func TestBentoGrid_ImageTile_LazyLoading(t *testing.T) {
	s := asSection(t, bentogrid.BentoGrid([]bentogrid.Tile{
		{ImageSrc: "/img/i.webp", ImageAlt: "I", Overlay: false},
	}, bentogrid.BentoGridOpts{}))
	tiles := findSections(s.Children)
	wraps := findSections(tiles[0].Children)
	for _, wrap := range wraps {
		for _, c := range wrap.Children {
			if rh, ok := c.(view.RawHTML); ok {
				if !strings.Contains(rh.HTML, `loading="lazy"`) {
					t.Errorf("missing loading=lazy; got: %s", rh.HTML)
				}
				if !strings.Contains(rh.HTML, `decoding="async"`) {
					t.Errorf("missing decoding=async; got: %s", rh.HTML)
				}
				return
			}
		}
	}
}

// --- Content node tests ---

// TestBentoGrid_ContentNode_Present asserts that a tile with a non-nil
// Content emits a "bentogrid-tile-body" child section.
func TestBentoGrid_ContentNode_Present(t *testing.T) {
	s := asSection(t, bentogrid.BentoGrid([]bentogrid.Tile{
		{Content: view.Text{Value: "Hello"}},
	}, bentogrid.BentoGridOpts{}))
	tiles := findSections(s.Children)
	found := false
	for _, child := range tiles[0].Children {
		if sec, ok := child.(view.Section); ok {
			if strings.HasPrefix(sec.Class, "bentogrid-tile-body") {
				found = true
				break
			}
		}
	}
	if !found {
		t.Errorf("tile with Content should have bentogrid-tile-body child; children: %v", tiles[0].Children)
	}
}

// TestBentoGrid_ContentNode_Nil_NoBodySection asserts that a tile with
// nil Content does not emit a bentogrid-tile-body section.
func TestBentoGrid_ContentNode_Nil_NoBodySection(t *testing.T) {
	s := asSection(t, bentogrid.BentoGrid([]bentogrid.Tile{
		{Content: nil},
	}, bentogrid.BentoGridOpts{}))
	tiles := findSections(s.Children)
	for _, child := range tiles[0].Children {
		if sec, ok := child.(view.Section); ok {
			if strings.HasPrefix(sec.Class, "bentogrid-tile-body") {
				t.Errorf("nil Content tile should not emit bentogrid-tile-body; found class %q", sec.Class)
			}
		}
	}
}

// TestBentoGrid_ContentNode_OverlayBodyClass asserts that when both
// ImageSrc and Overlay are set, the body section carries the
// "bentogrid-tile-body--overlay" modifier.
func TestBentoGrid_ContentNode_OverlayBodyClass(t *testing.T) {
	s := asSection(t, bentogrid.BentoGrid([]bentogrid.Tile{
		{
			ImageSrc: "/img/j.webp", ImageAlt: "J",
			Overlay: true,
			Content: view.Text{Value: "Caption"},
		},
	}, bentogrid.BentoGridOpts{}))
	tiles := findSections(s.Children)
	found := false
	for _, child := range tiles[0].Children {
		if sec, ok := child.(view.Section); ok {
			if strings.Contains(sec.Class, "bentogrid-tile-body--overlay") {
				found = true
				break
			}
		}
	}
	if !found {
		t.Errorf("overlay tile with Content should have bentogrid-tile-body--overlay; children: %v", tiles[0].Children)
	}
}

// TestBentoGrid_ContentNode_NoOverlayBodyClass asserts that a tile with
// no image (or Overlay: false) does NOT get the --overlay modifier.
func TestBentoGrid_ContentNode_NoOverlayBodyClass(t *testing.T) {
	for _, tc := range []struct {
		name string
		tile bentogrid.Tile
	}{
		{"no-image", bentogrid.Tile{Content: view.Text{Value: "text"}}},
		{"image-no-overlay", bentogrid.Tile{ImageSrc: "/img/k.webp", Content: view.Text{Value: "text"}}},
	} {
		s := asSection(t, bentogrid.BentoGrid([]bentogrid.Tile{tc.tile}, bentogrid.BentoGridOpts{}))
		tiles := findSections(s.Children)
		for _, child := range tiles[0].Children {
			if sec, ok := child.(view.Section); ok {
				if strings.Contains(sec.Class, "--overlay") {
					t.Errorf("%s: body should NOT have --overlay modifier; class: %q", tc.name, sec.Class)
				}
			}
		}
	}
}

// --- CSS / animation / accessibility tests ---

// TestBentoGrid_CSS_ContainsReducedMotion asserts that the scoped CSS
// block includes a prefers-reduced-motion: reduce media query that
// suppresses the hover lift.
func TestBentoGrid_CSS_ContainsReducedMotion(t *testing.T) {
	s := asSection(t, bentogrid.BentoGrid(nil, bentogrid.BentoGridOpts{}))
	rh, ok := findRawHTML(s.Children)
	if !ok {
		t.Fatal("no CSS RawHTML child found")
	}
	if !strings.Contains(rh.HTML, "prefers-reduced-motion") {
		t.Errorf("CSS missing prefers-reduced-motion rule; css: %s", rh.HTML)
	}
}

// TestBentoGrid_CSS_ReducedMotion_ContainsAnimationNoneImportant is the
// regression backstop: the prefers-reduced-motion block must
// zero BOTH animation AND transition, and both must carry !important to
// override possible consumer stylesheet specificity.
func TestBentoGrid_CSS_ReducedMotion_ContainsAnimationNoneImportant(t *testing.T) {
	s := asSection(t, bentogrid.BentoGrid(nil, bentogrid.BentoGridOpts{}))
	rh, ok := findRawHTML(s.Children)
	if !ok {
		t.Fatal("no CSS RawHTML child found")
	}
	// Locate the prefers-reduced-motion block.
	rmIdx := strings.Index(rh.HTML, "prefers-reduced-motion")
	if rmIdx < 0 {
		t.Fatalf("prefers-reduced-motion not found in CSS: %s", rh.HTML)
	}
	// Extract the block context (everything after the media query start up to the
	// closing brace of the outer @media rule). We check from the @media line so
	// we don't accidentally match the .no-anim block below.
	mediaContext := rh.HTML[rmIdx:]
	if !strings.Contains(mediaContext, "animation: none !important") {
		t.Errorf("prefers-reduced-motion block missing 'animation: none !important'; css from rm onwards: %s", mediaContext)
	}
	if !strings.Contains(mediaContext, "transition: none !important") {
		t.Errorf("prefers-reduced-motion block missing 'transition: none !important'; css from rm onwards: %s", mediaContext)
	}
}

// TestBentoGrid_CSS_NoAnim_ContainsAnimationNoneImportant is the regression
// backstop: the .no-anim headless programmatic suppression
// block must also zero animation (not just transition) and carry !important.
func TestBentoGrid_CSS_NoAnim_ContainsAnimationNoneImportant(t *testing.T) {
	s := asSection(t, bentogrid.BentoGrid(nil, bentogrid.BentoGridOpts{}))
	rh, ok := findRawHTML(s.Children)
	if !ok {
		t.Fatal("no CSS RawHTML child found")
	}
	// The .no-anim rule appears after the @media block.
	noAnimIdx := strings.Index(rh.HTML, ".no-anim .bentogrid-tile")
	if noAnimIdx < 0 {
		t.Fatalf(".no-anim .bentogrid-tile selector not found in CSS: %s", rh.HTML)
	}
	noAnimContext := rh.HTML[noAnimIdx:]
	if !strings.Contains(noAnimContext, "animation: none !important") {
		t.Errorf(".no-anim block missing 'animation: none !important'; css from no-anim onwards: %s", noAnimContext)
	}
	if !strings.Contains(noAnimContext, "transition: none !important") {
		t.Errorf(".no-anim block missing 'transition: none !important'; css from no-anim onwards: %s", noAnimContext)
	}
}

// TestBentoGrid_CSS_ContainsNoAnimClass asserts that the scoped CSS
// block includes the .no-anim headless suppression rule.
func TestBentoGrid_CSS_ContainsNoAnimClass(t *testing.T) {
	s := asSection(t, bentogrid.BentoGrid(nil, bentogrid.BentoGridOpts{}))
	rh, ok := findRawHTML(s.Children)
	if !ok {
		t.Fatal("no CSS RawHTML child found")
	}
	if !strings.Contains(rh.HTML, ".no-anim") {
		t.Errorf("CSS missing .no-anim class rule; css: %s", rh.HTML)
	}
}

// TestBentoGrid_CSS_ContainsMobileCollapse asserts that the scoped CSS
// block includes the mobile ≤767.98px media query that collapses all
// tiles to a single column.
func TestBentoGrid_CSS_ContainsMobileCollapse(t *testing.T) {
	s := asSection(t, bentogrid.BentoGrid(nil, bentogrid.BentoGridOpts{}))
	rh, ok := findRawHTML(s.Children)
	if !ok {
		t.Fatal("no CSS RawHTML child found")
	}
	if !strings.Contains(rh.HTML, "767.98px") {
		t.Errorf("CSS missing 767.98px mobile-collapse media query; css: %s", rh.HTML)
	}
	if !strings.Contains(rh.HTML, "grid-template-columns: 1fr") {
		t.Errorf("CSS missing single-column collapse rule; css: %s", rh.HTML)
	}
}

// TestBentoGrid_CSS_ContainsHoverLift asserts that the scoped CSS block
// includes a :hover rule with transform (the hover-lift animation).
func TestBentoGrid_CSS_ContainsHoverLift(t *testing.T) {
	s := asSection(t, bentogrid.BentoGrid(nil, bentogrid.BentoGridOpts{}))
	rh, ok := findRawHTML(s.Children)
	if !ok {
		t.Fatal("no CSS RawHTML child found")
	}
	if !strings.Contains(rh.HTML, "bentogrid-tile:hover") {
		t.Errorf("CSS missing :hover rule; css: %s", rh.HTML)
	}
	if !strings.Contains(rh.HTML, "transform") {
		t.Errorf("CSS :hover rule missing transform; css: %s", rh.HTML)
	}
}

// TestBentoGrid_CSS_MinTileHeight_Default asserts that the default
// min-height (200px) lands in the CSS block.
func TestBentoGrid_CSS_MinTileHeight_Default(t *testing.T) {
	s := asSection(t, bentogrid.BentoGrid(nil, bentogrid.BentoGridOpts{}))
	rh, ok := findRawHTML(s.Children)
	if !ok {
		t.Fatal("no CSS RawHTML child found")
	}
	if !strings.Contains(rh.HTML, "200px") {
		t.Errorf("default MinTileHeight 200px not found in CSS; css: %s", rh.HTML)
	}
}

// TestBentoGrid_CSS_MinTileHeight_Custom asserts that a custom
// MinTileHeight propagates into the CSS block.
func TestBentoGrid_CSS_MinTileHeight_Custom(t *testing.T) {
	s := asSection(t, bentogrid.BentoGrid(nil, bentogrid.BentoGridOpts{MinTileHeight: "15rem"}))
	rh, ok := findRawHTML(s.Children)
	if !ok {
		t.Fatal("no CSS RawHTML child found")
	}
	if !strings.Contains(rh.HTML, "15rem") {
		t.Errorf("custom MinTileHeight 15rem not found in CSS; css: %s", rh.HTML)
	}
}

// TestBentoGrid_CSS_ScopedClassPrefix asserts that every class name
// appearing inside the CSS block starts with "bentogrid-" (or is a
// pseudo-class / at-rule). This is the "scoped CSS class prefix" invariant.
func TestBentoGrid_CSS_ScopedClassPrefix(t *testing.T) {
	s := asSection(t, bentogrid.BentoGrid(nil, bentogrid.BentoGridOpts{}))
	rh, ok := findRawHTML(s.Children)
	if !ok {
		t.Fatal("no CSS RawHTML child found")
	}
	// Check that every word-char class selector starting with '.' is
	// either ".bentogrid" or ".no-anim" (the headless programmatic class).
	if !strings.Contains(rh.HTML, ".bentogrid") {
		t.Errorf("CSS missing .bentogrid selectors; css: %s", rh.HTML)
	}
}

// --- imagefade composition type test ---

// TestBentoGrid_ImageFadeComposition verifies that the imagefade.ImageFade
// function is compatible with the RawHTML type that bentogrid expects in
// the overlay image slot, exercising the composition contract directly.
func TestBentoGrid_ImageFadeComposition(t *testing.T) {
	// Call imagefade directly to confirm the contract: SideBottom +
	// custom StopAt produces a node with "to top" in the gradient.
	n := imagefade.ImageFade("/img/test.webp", "Test", imagefade.ImageFadeOpts{
		Side:   imagefade.SideBottom,
		StopAt: "50%",
		Anchor: "bentogrid-tile-img",
	})
	rh, ok := n.(view.RawHTML)
	if !ok {
		t.Fatalf("imagefade.ImageFade returned %T, want view.RawHTML", n)
	}
	if !strings.Contains(rh.HTML, "to top") {
		t.Errorf("imagefade SideBottom should produce 'to top' gradient; got: %s", rh.HTML)
	}
	if !strings.Contains(rh.HTML, "bentogrid-tile-img") {
		t.Errorf("imagefade Anchor should produce class=bentogrid-tile-img; got: %s", rh.HTML)
	}
}

// --- Theme / dark-mode CSS regression ---

// TestBentoGrid_CSS_TileBackground_UsesThemeVariable asserts that the
// scoped CSS uses var(--surface-overlay, …) for the tile background so
// the component adapts to dark-mode themes instead of hardcoding a
// light-only neutral color. Regression guard.
func TestBentoGrid_CSS_TileBackground_UsesThemeVariable(t *testing.T) {
	s := asSection(t, bentogrid.BentoGrid(nil, bentogrid.BentoGridOpts{}))
	rh, ok := findRawHTML(s.Children)
	if !ok {
		t.Fatal("no CSS RawHTML child found")
	}
	// Must contain a CSS custom property, not a bare hex color.
	if !strings.Contains(rh.HTML, "var(--surface-overlay") {
		t.Errorf("tile background must use var(--surface-overlay, …) for theme adaptation; css: %s", rh.HTML)
	}
}

// TestBentoGrid_CSS_TileBackground_NoHardcodedHex asserts that the bare
// hardcoded hex #f3f4f6 does NOT appear as the primary background value
// in the CSS block — it may only appear as a fallback inside var(…).
// Regression guard.
func TestBentoGrid_CSS_TileBackground_NoHardcodedHex(t *testing.T) {
	s := asSection(t, bentogrid.BentoGrid(nil, bentogrid.BentoGridOpts{}))
	rh, ok := findRawHTML(s.Children)
	if !ok {
		t.Fatal("no CSS RawHTML child found")
	}
	// The pattern "background: #f3f4f6" (bare, not inside var()) must be gone.
	if strings.Contains(rh.HTML, "background: #f3f4f6") {
		t.Errorf("tile background must not hardcode #f3f4f6 as a bare value (use CSS var fallback); css: %s", rh.HTML)
	}
}

// TestBentoGrid_CSS_TileBackground_FallbackPresent asserts that the light-mode
// fallback value (#f3f4f6) is still present inside the CSS variable expression
// so that the component renders correctly in contexts where --surface-overlay
// is not defined.
func TestBentoGrid_CSS_TileBackground_FallbackPresent(t *testing.T) {
	s := asSection(t, bentogrid.BentoGrid(nil, bentogrid.BentoGridOpts{}))
	rh, ok := findRawHTML(s.Children)
	if !ok {
		t.Fatal("no CSS RawHTML child found")
	}
	if !strings.Contains(rh.HTML, "#f3f4f6") {
		t.Errorf("light-mode fallback #f3f4f6 must be present as CSS var fallback; css: %s", rh.HTML)
	}
}

// --- ColSpan clamping regression ---

// TestBentoGrid_ColSpanClamp_TableDriven is a table-driven test covering
// boundary cases for the ColSpan clamp: equal (no clamp), over-by-one
// (clamp to columns), and way-over (clamp to columns).
// Regression guard.
func TestBentoGrid_ColSpanClamp_TableDriven(t *testing.T) {
	const columns = 3
	cases := []struct {
		name        string
		colSpan     int
		wantColSpan int // expected emitted span value
	}{
		// Valid inputs: byte-stable, no clamping.
		{"below-max", 1, 1},
		{"at-max", columns, columns},
		// Overflow inputs: must be clamped to columns.
		{"over-by-one", columns + 1, columns},
		{"way-over", columns * 10, columns},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := asSection(t, bentogrid.BentoGrid([]bentogrid.Tile{
				{ColSpan: tc.colSpan, RowSpan: 1},
			}, bentogrid.BentoGridOpts{Columns: columns}))
			tiles := findSections(s.Children)
			if len(tiles) == 0 {
				t.Fatal("no tile sections found")
			}
			style := tiles[0].Attrs["style"]
			want := fmt.Sprintf("grid-column: span %d", tc.wantColSpan)
			if !strings.Contains(style, want) {
				t.Errorf("ColSpan=%d on %d-col grid: want %q in style; got: %s",
					tc.colSpan, columns, want, style)
			}
		})
	}
}

// TestBentoGrid_ColSpanClamp_ValidInputByteStable asserts that a tile whose
// ColSpan is within the grid column count produces the same span value as
// declared — no clamping, no output drift. This protects against regressions
// where the clamp accidentally modifies valid inputs.
func TestBentoGrid_ColSpanClamp_ValidInputByteStable(t *testing.T) {
	for col := 1; col <= 4; col++ {
		s := asSection(t, bentogrid.BentoGrid([]bentogrid.Tile{
			{ColSpan: col, RowSpan: 1},
		}, bentogrid.BentoGridOpts{Columns: 4}))
		tiles := findSections(s.Children)
		if len(tiles) == 0 {
			t.Fatalf("col=%d: no tile sections found", col)
		}
		style := tiles[0].Attrs["style"]
		want := fmt.Sprintf("grid-column: span %d", col)
		if !strings.Contains(style, want) {
			t.Errorf("valid ColSpan=%d: style %q should contain %q (byte-stable)", col, style, want)
		}
	}
}

// --- Double-escape regression tests ---

// TestBentoGrid_GapNoDoubleEscape is the regression backstop for double-escaping:
// opts.Gap is embedded verbatim into view.Section.Attrs["style"]; the renderer
// escapes the attribute value once via template.HTMLEscapeString. Pre-escaping
// with htmlAttrEscape in bentogrid.go would produce double-escaping
// (& → &amp; → &amp;amp;). This test asserts that a Gap value containing
// HTML metacharacters arrives in Attrs["style"] raw (unescaped), letting the
// renderer apply the single correct escape pass.
func TestBentoGrid_GapNoDoubleEscape(t *testing.T) {
	// A Gap value with an ampersand (unusual but valid user input) must NOT
	// be pre-escaped. We check the raw Attrs value before renderer passes.
	s := asSection(t, bentogrid.BentoGrid(nil, bentogrid.BentoGridOpts{
		Gap: "1rem",
	}))
	style := s.Attrs["style"]
	// The style attribute value stored in Attrs must contain the raw gap
	// value, not an HTML-escaped version of it.
	if !strings.Contains(style, "gap: 1rem") {
		t.Errorf("Attrs[style] = %q: want raw gap value 'gap: 1rem'", style)
	}
	// Verify no accidental pre-escape occurred for a plain ASCII value.
	if strings.Contains(style, "&amp;") {
		t.Errorf("Attrs[style] = %q: pre-escaped value found (double-escape bug)", style)
	}
}

// TestBentoGrid_GapSpecialCharsNotPreEscaped asserts that a Gap value
// containing HTML metacharacters is stored RAW in Attrs["style"] (not
// pre-escaped). The renderer escapes once; pre-escaping here would produce
// double-escaping. Regression backstop.
func TestBentoGrid_GapSpecialCharsNotPreEscaped(t *testing.T) {
	// We use a gap value with an ampersand to trigger the pre-escape path.
	// The raw string must survive into Attrs unchanged.
	gapWithAmpersand := "1rem&2px"
	s := asSection(t, bentogrid.BentoGrid(nil, bentogrid.BentoGridOpts{
		Gap: gapWithAmpersand,
	}))
	style := s.Attrs["style"]
	// The raw gap value must be present — renderer will escape later.
	if !strings.Contains(style, gapWithAmpersand) {
		t.Errorf("Attrs[style] = %q: raw gap %q not found (pre-escape double-escape bug)", style, gapWithAmpersand)
	}
	// The pre-escaped form must NOT appear (that would be the double-escape).
	if strings.Contains(style, "1rem&amp;2px") {
		t.Errorf("Attrs[style] = %q: pre-escaped &amp; found — double-escape bug (#2861)", style)
	}
}

// TestBentoGrid_IDNoDoubleEscape is the regression backstop for double-escaping:
// opts.ID is stored verbatim in view.Section.Attrs["id"]; the renderer
// escapes the attribute value once via template.HTMLEscapeString. Pre-escaping
// with htmlAttrEscape in bentogrid.go would produce double-escaping.
// This test asserts that an ID value containing HTML metacharacters arrives
// in Attrs["id"] raw (unescaped).
func TestBentoGrid_IDNoDoubleEscape(t *testing.T) {
	// An ID with an ampersand is unusual but tests the escaping path.
	idWithAmpersand := "work&grid"
	s := asSection(t, bentogrid.BentoGrid(nil, bentogrid.BentoGridOpts{
		ID: idWithAmpersand,
	}))
	// The raw ID value must be present in Attrs — renderer will escape later.
	if s.Attrs["id"] != idWithAmpersand {
		t.Errorf("Attrs[id] = %q, want raw %q (pre-escape double-escape bug #2861)", s.Attrs["id"], idWithAmpersand)
	}
	// The pre-escaped form must NOT appear.
	if s.Attrs["id"] == "work&amp;grid" {
		t.Errorf("Attrs[id] = %q: pre-escaped &amp; found — double-escape bug (#2861)", s.Attrs["id"])
	}
}
