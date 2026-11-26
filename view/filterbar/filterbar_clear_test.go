package filterbar

// filterbar_clear_test.go — teeth for the filter-reset control: while a
// filter is active (a field carries a sticky Value/Values) and the form has
// an Action to return to, FilterBar renders a plain no-JS `<a>` back to the
// unfiltered list after the submit button. Unfiltered renders stay
// byte-identical (no link), and the href rides the same protocol allow-list
// as the form action.

import (
	"context"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
)

func renderClearFixture(value string) string {
	node := FilterBar(FilterBarOpts{
		Action: "/projects",
		Fields: []FilterField{
			{Name: "q", Label: "Search", Type: view.FieldText, Value: value},
			{Name: "status", Label: "Status", Type: view.FieldSelect,
				Options: []view.SelectOption{{Value: "active", Label: "Active"}}},
		},
	})
	return node.(view.RawHTML).HTML
}

// TestFilterBar_ClearLinkWhileFilterActive pins the affirmative case: an
// active text value renders the Clear link — a plain anchor to the base path
// (no-JS friendly), carrying the filterbar-clear hook class, placed after
// the submit button, labeled "Clear" by default.
func TestFilterBar_ClearLinkWhileFilterActive(t *testing.T) {
	t.Parallel()
	got := renderClearFixture("needle")
	if !strings.Contains(got, `<a href="/projects"`) {
		t.Fatalf("active filter must render a plain Clear anchor to the base path:\n%s", got)
	}
	if !strings.Contains(got, "filterbar-clear") {
		t.Errorf("the Clear link must carry the filterbar-clear hook class:\n%s", got)
	}
	if !strings.Contains(got, ">Clear</a>") {
		t.Errorf("the Clear link must default its label to \"Clear\":\n%s", got)
	}
	submitAt := strings.Index(got, "filterbar-submit")
	clearAt := strings.Index(got, "filterbar-clear")
	if clearAt < submitAt {
		t.Errorf("the Clear link must follow the submit button (submit leads the action pair):\n%s", got)
	}
	if !strings.HasSuffix(got, "</a></form>") {
		t.Errorf("the Clear link must be the form's last child:\n%s", got)
	}
}

// TestFilterBar_NoClearLinkWhenInactive pins byte-stability for the
// unfiltered baseline: with every field value empty, no Clear link (and no
// filterbar-clear class) is emitted.
func TestFilterBar_NoClearLinkWhenInactive(t *testing.T) {
	t.Parallel()
	got := renderClearFixture("")
	if strings.Contains(got, "filterbar-clear") || strings.Contains(got, ">Clear</a>") {
		t.Fatalf("no active filter → no Clear link (unfiltered render must stay byte-identical):\n%s", got)
	}
}

// TestFilterBar_ClearLinkOnMultiValues pins the Values (multi-select) form of
// filter activity: a populated Values slice alone renders the link.
func TestFilterBar_ClearLinkOnMultiValues(t *testing.T) {
	t.Parallel()
	node := FilterBar(FilterBarOpts{
		Action: "/projects",
		Fields: []FilterField{
			{Name: "tags", Label: "Tags", Type: view.FieldSelect, Multiple: true,
				Values:  []string{"a"},
				Options: []view.SelectOption{{Value: "a", Label: "A"}}},
		},
	})
	got := node.(view.RawHTML).HTML
	if !strings.Contains(got, "filterbar-clear") {
		t.Fatalf("a populated Values slice is an active filter — Clear link required:\n%s", got)
	}
}

// TestFilterBar_NoClearLinkWithoutAction pins the guard: with no Action there
// is no base path to return to, so no link is emitted even while a filter is
// active (the form posts to the current URL; a bare `<a href="">` would
// reload the FILTERED url and clear nothing).
func TestFilterBar_NoClearLinkWithoutAction(t *testing.T) {
	t.Parallel()
	node := FilterBar(FilterBarOpts{
		Fields: []FilterField{{Name: "q", Type: view.FieldText, Value: "needle"}},
	})
	got := node.(view.RawHTML).HTML
	if strings.Contains(got, "filterbar-clear") {
		t.Fatalf("no Action → no Clear link:\n%s", got)
	}
}

// TestFilterBar_ClearHrefSanitised pins security parity with the form
// action: a javascript: Action is neutralised to "#" on the Clear href too
// (the same safeHref allow-list — issue #1086 family).
func TestFilterBar_ClearHrefSanitised(t *testing.T) {
	t.Parallel()
	node := FilterBar(FilterBarOpts{
		Action: "javascript:alert(1)",
		Fields: []FilterField{{Name: "q", Type: view.FieldText, Value: "needle"}},
	})
	got := node.(view.RawHTML).HTML
	if strings.Contains(got, `href="javascript:`) {
		t.Fatalf("a javascript: Action must never reach the Clear href:\n%s", got)
	}
	if !strings.Contains(got, `<a href="#"`) {
		t.Errorf("the sanitised Clear href must degrade to the placeholder:\n%s", got)
	}
}

// TestFilterBar_ClearLabelOverrideEscaped pins that an explicit Clear label
// wins over the default and is HTML-escaped on the way out.
func TestFilterBar_ClearLabelOverrideEscaped(t *testing.T) {
	t.Parallel()
	node := FilterBar(FilterBarOpts{
		Action: "/projects",
		Clear:  `Reset <b>now</b>`,
		Fields: []FilterField{{Name: "q", Type: view.FieldText, Value: "needle"}},
	})
	got := node.(view.RawHTML).HTML
	if !strings.Contains(got, "Reset &lt;b&gt;now&lt;/b&gt;</a>") {
		t.Fatalf("explicit Clear label must render escaped:\n%s", got)
	}
}

// TestFilterBarCtx_ClearLabelFallback pins the i18n path: with no translator
// wired (nil ctx → identity translator), the "filterbar.clear" lookup falls
// back to the English literal "Clear" — never the raw key.
func TestFilterBarCtx_ClearLabelFallback(t *testing.T) {
	t.Parallel()
	node := FilterBarCtx(context.Background(), FilterBarOpts{
		Action: "/projects",
		Fields: []FilterField{{Name: "q", Type: view.FieldText, Value: "needle"}},
	})
	got := node.(view.RawHTML).HTML
	if strings.Contains(got, "filterbar.clear") {
		t.Fatalf("the raw i18n key must never leak into the UI:\n%s", got)
	}
	if !strings.Contains(got, ">Clear</a>") {
		t.Fatalf("unwired translator must fall back to the English \"Clear\":\n%s", got)
	}
}
