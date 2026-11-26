package htmltmpl

// Rendered-LAYOUT regression for the W11 adoption-r3 topbar bug: the chrome
// theme toggle emitted `view.Button{Kind: ButtonAction, Class: "… ml-auto …"}`
// wrapped in a bare `view.Fragment` — but a Fragment renders a `<div>`
// wrapper, and in the topbar's flex row that WRAPPER is the effective flex
// child, so `ml-auto` on the inner button was inert and the whole right-hand
// cluster sat glued to the h1. On top of that, ButtonAction's Tier-2 pill
// defaults (bg-zinc-100 px-4 py-2 shadow-sm) survived TailwindMergeClass and
// defeated the plain-icon styling.
//
// The sanctioned shape these tests pin (asserted against the parsed DOM, not
// class-string substrings):
//
//  1. layout-affecting utilities land on the EFFECTIVE flex child — the
//     Fragment wrapper — via Fragment.Attrs["class"] (the hoist contract);
//  2. the control uses view.ButtonIcon, whose kind-defaults are icon-shaped
//     and never reintroduce the pill treatment.

import (
	"context"
	"slices"
	"strings"
	"testing"

	xhtml "golang.org/x/net/html"

	"github.com/inxpired/hexago-runtime/view"
)

// topbarCluster builds the W11 pageHeader topbar row the chrome shell
// scaffolds: title on the left, then the theme-toggle cluster (Fragment
// wrapper carrying ml-auto) and the identity chip on the right.
func topbarCluster(toggle view.Node) view.Node {
	return view.Section{
		Tag:   view.SectionDiv,
		Class: "max-w-full mx-auto py-4 px-4 flex items-center",
		Children: []view.Node{
			view.Heading{Level: 1, Text: "Customers", Class: "text-2xl font-semibold tracking-tight ml-4"},
			toggle,
			view.Section{
				Tag:      view.SectionDiv,
				Class:    "ml-2 flex items-center flex-shrink-0",
				Children: []view.Node{view.Text{Value: "AB"}},
			},
		},
	}
}

// iconToggle is the sanctioned toggle shape: layout class hoisted onto the
// Fragment wrapper, ButtonIcon control inside.
func iconToggle() view.Node {
	return view.Fragment{
		Attrs: map[string]string{"class": "ml-auto"},
		Children: []view.Node{
			view.Button{
				Kind:      view.ButtonIcon,
				AriaLabel: "Toggle dark mode",
				Class:     "theme-toggle",
				Attrs:     map[string]string{"aria-pressed": "false"},
				Children:  []view.Node{view.Text{Value: "◐"}},
			},
			view.Script{Body: "/* delegation wiring */"},
		},
	}
}

// renderToDOM renders n in fragment mode and parses the bytes into a DOM.
func renderToDOM(t *testing.T, n view.Node) *xhtml.Node {
	t.Helper()
	var sb strings.Builder
	if err := New().RenderFragment(context.Background(), &sb, n); err != nil {
		t.Fatalf("RenderFragment: %v", err)
	}
	doc, err := xhtml.Parse(strings.NewReader(sb.String()))
	if err != nil {
		t.Fatalf("parse rendered HTML: %v", err)
	}
	return doc
}

// attrVal returns the value of the named attribute on an element node.
func attrVal(n *xhtml.Node, name string) string {
	for _, a := range n.Attr {
		if a.Key == name {
			return a.Val
		}
	}
	return ""
}

// hasClassToken reports whether the node's class attribute carries the exact
// space-delimited token.
func hasClassToken(n *xhtml.Node, token string) bool {
	return slices.Contains(strings.Fields(attrVal(n, "class")), token)
}

// findElement walks the DOM depth-first for the first element matching pred.
func findElement(n *xhtml.Node, pred func(*xhtml.Node) bool) *xhtml.Node {
	if n.Type == xhtml.ElementNode && pred(n) {
		return n
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if found := findElement(c, pred); found != nil {
			return found
		}
	}
	return nil
}

// containsElement reports whether root's subtree (root included) has an
// element matching pred.
func containsElement(root *xhtml.Node, pred func(*xhtml.Node) bool) bool {
	return findElement(root, pred) != nil
}

func isThemeToggleButton(n *xhtml.Node) bool {
	return n.Data == "button" && hasClassToken(n, "theme-toggle")
}

// TestIconButtonCluster_LayoutClassOnEffectiveFlexChild pins the hoist
// contract at the DOM level: in the rendered topbar row, the DIRECT flex
// child that contains the theme-toggle button must itself carry ml-auto —
// only then does the browser right-align the cluster. This is a layout
// assertion (parsed tree shape), not a class-substring grep: ml-auto
// appearing anywhere (e.g. on the inert inner button, the pre-fix bug) does
// not pass it.
func TestIconButtonCluster_LayoutClassOnEffectiveFlexChild(t *testing.T) {
	doc := renderToDOM(t, topbarCluster(iconToggle()))
	row := findElement(doc, func(n *xhtml.Node) bool {
		return n.Data == "div" && hasClassToken(n, "flex") && hasClassToken(n, "max-w-full")
	})
	if row == nil {
		t.Fatal("rendered topbar flex row not found")
		return
	}
	var carrier *xhtml.Node
	for c := row.FirstChild; c != nil; c = c.NextSibling {
		if c.Type != xhtml.ElementNode {
			continue
		}
		if isThemeToggleButton(c) || containsElement(c, isThemeToggleButton) {
			carrier = c
			break
		}
	}
	if carrier == nil {
		t.Fatal("no direct flex child of the topbar row contains the theme-toggle button")
		return
	}
	if !hasClassToken(carrier, "ml-auto") {
		t.Errorf("the effective flex child containing the theme toggle must carry ml-auto (got class %q) — layout utilities on a nested button are inert (W11 adoption r3)", attrVal(carrier, "class"))
	}
}

// TestIconButtonCluster_NoPillDefaultsOnIconButton pins the ButtonIcon escape:
// the rendered toggle button must carry the btn-icon semantic hook and none of
// the ButtonAction pill tokens that defeated the plain-icon styling (and not
// the `btn` hook either — the chrome `.btn` rule is the pill shape).
func TestIconButtonCluster_NoPillDefaultsOnIconButton(t *testing.T) {
	doc := renderToDOM(t, topbarCluster(iconToggle()))
	btn := findElement(doc, isThemeToggleButton)
	if btn == nil {
		t.Fatal("theme-toggle button not rendered")
		return
	}
	if got := attrVal(btn, "type"); got != "button" {
		t.Errorf("ButtonIcon must render type=button, got %q", got)
	}
	if !hasClassToken(btn, "btn-icon") {
		t.Errorf("icon button must carry the btn-icon semantic hook; class=%q", attrVal(btn, "class"))
	}
	for _, pill := range []string{"btn", "btn-secondary", "bg-zinc-100", "px-4", "py-2", "shadow-sm"} {
		if hasClassToken(btn, pill) {
			t.Errorf("icon button must not carry the pill token %q (kind-defaults fighting the plain-icon styling); class=%q", pill, attrVal(btn, "class"))
		}
	}
}

// TestIconButtonCluster_NestedLayoutClassIsNotOnFlexChild documents the bug
// mechanism the hoist contract exists for: with the PRE-FIX shape (ml-auto on
// the button inside a classless Fragment), the effective flex child carries NO
// ml-auto — proving a class-substring grep on the full markup ("ml-auto is
// present somewhere") would green-light broken layout.
func TestIconButtonCluster_NestedLayoutClassIsNotOnFlexChild(t *testing.T) {
	preFix := view.Fragment{Children: []view.Node{
		view.Button{
			Kind:      view.ButtonAction,
			AriaLabel: "Toggle dark mode",
			Class:     "theme-toggle ml-auto inline-flex items-center justify-center",
			Children:  []view.Node{view.Text{Value: "◐"}},
		},
		view.Script{Body: "/* delegation wiring */"},
	}}
	doc := renderToDOM(t, topbarCluster(preFix))
	row := findElement(doc, func(n *xhtml.Node) bool {
		return n.Data == "div" && hasClassToken(n, "flex") && hasClassToken(n, "max-w-full")
	})
	if row == nil {
		t.Fatal("rendered topbar flex row not found")
		return
	}
	for c := row.FirstChild; c != nil; c = c.NextSibling {
		if c.Type != xhtml.ElementNode || !containsElement(c, isThemeToggleButton) {
			continue
		}
		if isThemeToggleButton(c) {
			return // button IS the flex child — ml-auto would be effective
		}
		if hasClassToken(c, "ml-auto") {
			t.Errorf("pre-fix shape unexpectedly puts ml-auto on the effective flex child — the negative control no longer models the bug")
		}
		return
	}
	t.Fatal("no direct flex child contains the theme-toggle button")
}
