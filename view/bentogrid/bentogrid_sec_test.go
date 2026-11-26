package bentogrid_test

import (
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/bentogrid"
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
// regression backstop for issue #2648: a non-overlay tile's ImageSrc must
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
