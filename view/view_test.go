package view

import (
	"reflect"
	"strings"
	"testing"
)

func TestHTMXBehavior_IsZero(t *testing.T) {
	t.Run("zero value", func(t *testing.T) {
		var a HTMXBehavior
		if !a.IsZero() {
			t.Errorf("zero HTMXBehavior.IsZero() = false, want true")
		}
	})

	cases := []struct {
		name string
		set  func(*HTMXBehavior)
	}{
		{"Get set", func(a *HTMXBehavior) { a.Get = "/x" }},
		{"Post set", func(a *HTMXBehavior) { a.Post = "/x" }},
		{"Put set", func(a *HTMXBehavior) { a.Put = "/x" }},
		{"Delete set", func(a *HTMXBehavior) { a.Delete = "/x" }},
		{"Target set", func(a *HTMXBehavior) { a.Target = "#x" }},
		{"Swap set", func(a *HTMXBehavior) { a.Swap = "outerHTML" }},
		{"Trigger set", func(a *HTMXBehavior) { a.Trigger = "click" }},
		{"PushURL set", func(a *HTMXBehavior) { a.PushURL = "/x" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var a HTMXBehavior
			tc.set(&a)
			if a.IsZero() {
				t.Errorf("HTMXBehavior.IsZero() = true after %s, want false", tc.name)
			}
		})
	}
}

func TestNormalizeHTML(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "empty string",
			in:   "",
			want: "",
		},
		{
			name: "trims leading and trailing whitespace",
			in:   "  <div>x</div>  ",
			want: "<div>x</div>",
		},
		{
			name: "collapses spaces between tags",
			in:   "<div>  <span>x</span>  </div>",
			want: "<div><span>x</span></div>",
		},
		{
			name: "collapses newlines and tabs between tags",
			in:   "<ul>\n\t<li>a</li>\n\t<li>b</li>\n</ul>",
			want: "<ul><li>a</li><li>b</li></ul>",
		},
		{
			name: "leaves text content untouched",
			in:   "<p>hello   world</p>",
			want: "<p>hello   world</p>",
		},
		{
			name: "noop on already tight HTML",
			in:   "<div><span>x</span></div>",
			want: "<div><span>x</span></div>",
		},
		{
			name: "preserves attribute order and case",
			in:   `<a HREF="/x" data-y="Z">  <B>hi</B>  </a>`,
			want: `<a HREF="/x" data-y="Z"><B>hi</B></a>`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := NormalizeHTML(tc.in)
			if got != tc.want {
				t.Errorf("NormalizeHTML(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestFixtures_ReturnsByValue(t *testing.T) {
	first := Fixtures()
	if len(first) == 0 {
		t.Fatal("Fixtures() returned empty slice")
	}
	originalName := first[0].Name

	// Mutate the returned slice — a second call must be unaffected.
	first[0].Name = "MUTATED"
	first[0].Want = "MUTATED"

	second := Fixtures()
	if second[0].Name != originalName {
		t.Errorf("second call Name = %q, want %q (mutation leaked across calls)",
			second[0].Name, originalName)
	}
	if second[0].Want == "MUTATED" {
		t.Error("second call Want bled through from mutated first call")
	}
}

func TestFixtures_AllFieldsPopulated(t *testing.T) {
	fixtures := Fixtures()
	if len(fixtures) == 0 {
		t.Fatal("Fixtures() returned empty slice")
	}
	seen := map[string]bool{}
	for i, f := range fixtures {
		if f.Name == "" {
			t.Errorf("fixture %d has empty Name", i)
		}
		if seen[f.Name] {
			t.Errorf("fixture %d (%q) duplicates an earlier name", i, f.Name)
		}
		seen[f.Name] = true
		if f.Node == nil {
			t.Errorf("fixture %q has nil Node", f.Name)
		}
		if f.Want == "" {
			t.Errorf("fixture %q has empty Want", f.Name)
		}
		if f.Mode != ModeFragment && f.Mode != ModePage {
			t.Errorf("fixture %q has unknown Mode %v", f.Name, f.Mode)
		}
	}
}

func TestFixtures_CoverBothModes(t *testing.T) {
	// Drift backstop: the conformance suite must keep exercising both
	// page and fragment paths, otherwise renderers can lose page-shell
	// coverage silently.
	var pages, fragments int
	for _, f := range Fixtures() {
		switch f.Mode {
		case ModePage:
			pages++
		case ModeFragment:
			fragments++
		}
	}
	if pages == 0 {
		t.Error("Fixtures() has no ModePage cases")
	}
	if fragments == 0 {
		t.Error("Fixtures() has no ModeFragment cases")
	}
}

func TestFixtures_PageWantHasDoctype(t *testing.T) {
	// Page fixtures must emit a full document shell — the whole point
	// of the Page/Fragment split. If a Page fixture forgets the
	// doctype, the type-level distinction stops being enforced by
	// the canonical table.
	for _, f := range Fixtures() {
		if f.Mode != ModePage {
			continue
		}
		if !strings.Contains(strings.ToLower(f.Want), "<!doctype html>") {
			t.Errorf("Page fixture %q Want missing <!doctype html>: %s", f.Name, f.Want)
		}
	}
}

// TestEveryNodeKindHasConformanceFixture is the dual-backend parity backstop
// introduced to close #778 / #1043 and hardened in #1107. It asserts that
// each first-class, standalone Node kind has at least one entry in Fixtures()
// — meaning every conformancetest.Run backend must produce byte-identical
// output for that kind. Adding a new kind without a fixture causes this test
// to fail immediately, preventing the silent-drift scenario that #778 described.
//
// The set covers ALL sealed kinds that are independently renderable (every
// type implementing node() except Page and Fragment). Page is covered by the
// ModePage fixtures; Fragment is the wrapper every fixture already uses.
// Composite sub-types that do NOT implement node() themselves
// (DatalistOption, AccordionItem) are excluded.
//
// The scan function recurses into all container types — Fragment, Section,
// Paragraph, Heading, List, Form, Link, Button, and Modal — so that
// depth-≥2 kinds like Inline (which lives as a child of Paragraph.Children)
// are detected and marked as covered even if no fixture puts them at
// depth 1. Closes #1107.
func TestEveryNodeKindHasConformanceFixture(t *testing.T) {
	// Build a set of every Go type that appears anywhere in the fixture tree.
	// scan recurses into all container node types so depth-≥2 kinds are found.
	covered := map[reflect.Type]bool{}
	var scan func(n Node)
	scan = func(n Node) {
		if n == nil {
			return
		}
		covered[reflect.TypeOf(n)] = true
		// Recurse into all known container types.
		// This ensures kinds that only appear as children of other kinds
		// (e.g. Inline inside Paragraph.Children) are still detected.
		// Page is included so Head-only kinds (Stylesheet, Meta, Script)
		// are covered by the existing ModePage fixtures.
		switch v := n.(type) {
		case Page:
			for _, c := range v.Head {
				scan(c)
			}
			for _, c := range v.Body {
				scan(c)
			}
		case Fragment:
			for _, c := range v.Children {
				scan(c)
			}
		case Section:
			for _, c := range v.Children {
				scan(c)
			}
		case Paragraph:
			for _, c := range v.Children {
				scan(c)
			}
		case Heading:
			for _, c := range v.Children {
				scan(c)
			}
		case List:
			for _, c := range v.Items {
				scan(c)
			}
		case Form:
			for _, c := range v.Fields {
				scan(c)
			}
			for _, c := range v.Buttons {
				scan(c)
			}
		case Link:
			for _, c := range v.Children {
				scan(c)
			}
		case Button:
			for _, c := range v.Children {
				scan(c)
			}
		case Modal:
			for _, c := range v.Children {
				scan(c)
			}
		}
	}
	for _, fix := range Fixtures() {
		scan(fix.Node)
	}

	// Complete enumeration of all standalone first-class kinds — every
	// type implementing node() except Page (covered by ModePage fixtures) and
	// Fragment (the fixture wrapper itself). Generated from ir.go by
	// reflect.TypeFor; extend this list when a new kind is added to ir.go.
	// Closes #1107: replaces the prior 17-kind partial list.
	//
	// Pagination / FilterBar / EmptyState / LoadingState are intentionally
	// absent: those four were demoted out of the IR to Tier-2 builders
	// (IR-tier tidy-up Phase 2) and their byte-identity coverage lives in the
	// builder packages' golden tests.
	mustHave := []struct {
		kind     reflect.Type
		kindName string // for error message clarity
	}{
		// Basic inline/text kinds:
		{reflect.TypeFor[Text](), "Text"},
		{reflect.TypeFor[Inline](), "Inline"},
		// Block layout:
		{reflect.TypeFor[Section](), "Section"},
		{reflect.TypeFor[Heading](), "Heading"},
		{reflect.TypeFor[Paragraph](), "Paragraph"},
		{reflect.TypeFor[List](), "List"},
		// Interactive / form:
		{reflect.TypeFor[Field](), "Field"},
		{reflect.TypeFor[Button](), "Button"},
		{reflect.TypeFor[Link](), "Link"},
		{reflect.TypeFor[Form](), "Form"},
		{reflect.TypeFor[Select](), "Select"},
		// Data display:
		{reflect.TypeFor[Table](), "Table"},
		{reflect.TypeFor[Alert](), "Alert"},
		{reflect.TypeFor[Image](), "Image"},
		{reflect.TypeFor[Avatar](), "Avatar"},
		{reflect.TypeFor[Icon](), "Icon"},
		// Rich components:
		{reflect.TypeFor[Accordion](), "Accordion"},
		{reflect.TypeFor[Modal](), "Modal"},
		{reflect.TypeFor[Datalist](), "Datalist"},
		// Head / raw emission:
		{reflect.TypeFor[Stylesheet](), "Stylesheet"},
		{reflect.TypeFor[Script](), "Script"},
		{reflect.TypeFor[Meta](), "Meta"},
		{reflect.TypeFor[RawHTML](), "RawHTML"},
		// Canvas / vector:
		{reflect.TypeFor[Canvas](), "Canvas"},
		{reflect.TypeFor[SVG](), "SVG"},
	}

	for _, m := range mustHave {
		if !covered[m.kind] {
			t.Errorf("node kind %s has no conformance fixture in Fixtures() — "+
				"add at least one entry so dual-backend parity is enforced: "+
				"see runtime/view/conformance.go", m.kindName)
		}
	}
}
