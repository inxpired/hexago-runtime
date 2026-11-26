package htmltmpl_test

// Regression tests for issue #5465: <details> elements sharing a name= form
// ONE exclusive group page-wide, so the constant fallback "accordion" (or a
// shared class token) made two FAQ accordions close each other's open item.

import (
	"regexp"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
)

var accordionNameRE5465 = regexp.MustCompile(`<details name="([^"]*)"`)

func accordionNames5465(t *testing.T, html string) []string {
	t.Helper()
	var out []string
	for _, m := range accordionNameRE5465.FindAllStringSubmatch(html, -1) {
		out = append(out, m[1])
	}
	if len(out) == 0 {
		t.Fatalf("no named <details> in %s", html)
	}
	return out
}

func TestAccordionDistinctInstancesGetDistinctGroupNames_5465(t *testing.T) {
	mk := func(class string, titles ...string) view.Accordion {
		a := view.Accordion{Class: class}
		for _, ti := range titles {
			a.Items = append(a.Items, view.AccordionItem{Title: ti, Body: []view.Node{view.Text{Value: "x"}}})
		}
		return a
	}
	cases := map[string]view.Accordion{
		"no class, FAQ one":      mk("", "Q1", "Q2"),
		"no class, FAQ two":      mk("", "Q3", "Q4"),
		"same class, other qs":   mk("faq", "Q5"),
		"same class, other qs 2": mk("faq", "Q6"),
	}
	seen := map[string]string{}
	for label, a := range cases {
		names := accordionNames5465(t, renderFrag2702(t, a))
		for _, n := range names[1:] {
			if n != names[0] {
				t.Errorf("%s: items of one accordion must share a name, got %v", label, names)
			}
		}
		if names[0] == "accordion" || names[0] == "faq" {
			t.Errorf("%s: group name %q is a shared constant/class token", label, names[0])
		}
		if prev, dup := seen[names[0]]; dup {
			t.Errorf("%s and %s share group name %q", label, prev, names[0])
		}
		seen[names[0]] = label
	}
}

func TestAccordionGroupNameDeterministicAndExplicitWins_5465(t *testing.T) {
	a := view.Accordion{Items: []view.AccordionItem{{Title: "Q"}}}
	first := renderFrag2702(t, a)
	if second := renderFrag2702(t, a); first != second {
		t.Errorf("render not byte-stable:\n%s\n%s", first, second)
	}
	a.Attrs = map[string]string{"data-group": "billing"}
	if got := renderFrag2702(t, a); !strings.Contains(got, `name="billing"`) {
		t.Errorf("data-group must win over the derived name: %s", got)
	}
}
