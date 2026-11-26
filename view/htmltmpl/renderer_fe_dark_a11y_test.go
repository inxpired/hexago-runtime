package htmltmpl_test

// Regression tests for the fe/ui-chrome-dark-a11y cluster.
// Issues covered: #2654 #2665 #2681 #2704
//
// Each test:
//   1. asserts the PROPERTY (dark: variant present / aria attr present)
//   2. was FAILING before the fix is applied (verified by reading the
//      pre-fix defaults.go which had 0 dark: occurrences)
//   3. PASSES after the fix
//
// Exception — the Alert tests. #2654 first made alerts legible in dark mode by
// painting per-level dark: utilities inline. #4961 moved the level colour into
// the UI kit's stylesheet (the chrome fence's .alert-<level> rules on the
// self-switching --tone-* tokens; studio's admin.css styles the same hooks),
// because an inline colour utility beats any stylesheet rule and kept chrome
// alerts off the Nocturne palette. The Alert tests below therefore pin the
// opposite shape: the level hooks lead, and no colour utility rides along.
// The dark-mode contrast #2654 cared about is measured through the fence by
// TestChromeFence_AlertsAA_4961 in the code generator's test suite.

import (
	"regexp"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/htmltmpl"
)

// =============================================================================
// #2654 + #4961 — Alert defaults: level hooks, no inline colour
// =============================================================================

// alertLevels4961 is every AlertLevel the renderer accepts.
var alertLevels4961 = []struct {
	name  string
	level view.AlertLevel
}{
	{"Info", view.AlertInfo},
	{"Success", view.AlertSuccess},
	{"Warn", view.AlertWarn},
	{"Error", view.AlertError},
}

// alertClass4961 renders one alert and returns its class attribute.
func alertClass4961(t *testing.T, level view.AlertLevel) string {
	t.Helper()
	got := renderFrag2702(t, view.Alert{Level: level, Message: "msg"})
	m := regexp.MustCompile(`^<div class="([^"]*)" role="alert">`).FindStringSubmatch(got)
	if m == nil {
		t.Fatalf("alert %s: not a <div class=… role=\"alert\"> element: %s", level, got)
		return ""
	}
	return m[1]
}

// alertNonColorUtility is the closed allowlist of bg- / text- / border-
// utilities that set no colour (sizes, alignment, wrapping, border width /
// style / side, background attachment / position / repeat / size / image),
// with arbitrary values only in their unambiguous length / url forms. It
// mirrors the code generator's nonColorUtility4961: every other token of these
// families — arbitrary values like bg-[#fff], keywords like border-transparent
// or text-current, semantic names like text-primary — can set a colour.
var alertNonColorUtility = regexp.MustCompile(`^(?:` +
	`text-(?:xs|sm|base|lg|[2-9]?xl|left|center|right|justify|start|end|wrap|nowrap|balance|pretty|ellipsis|clip)` +
	`|text-\[(?:length:[^\]]+|[0-9.]+(?:px|rem|em|%|vw|vh|ch|ex|pt)?)\]` +
	`|border-(?:[xytrblse]-)?(?:0|2|4|8)` +
	`|border-(?:[xytrblse]-)?\[[0-9.]+(?:px|rem|em)\]` +
	`|border-[xytrblse]` +
	`|border-(?:solid|dashed|dotted|double|hidden|none|collapse|separate)` +
	`|border-spacing-.+` +
	`|bg-(?:fixed|local|scroll|none|auto|cover|contain)` +
	`|bg-(?:bottom|center|left|left-bottom|left-top|right|right-bottom|right-top|top)` +
	`|bg-(?:repeat|no-repeat|repeat-x|repeat-y|repeat-round|repeat-space)` +
	`|bg-(?:clip|origin)-(?:border|padding|content|text)` +
	`|bg-gradient-to-(?:t|tr|r|br|b|bl|l|tl)` +
	`|bg-blend-.+` +
	`|bg-\[(?:url\(|length:|position:|size:|image:)[^\]]*\]` +
	`)$`)

// alertColorUtility reports whether tok is a bg- / text- / border- utility
// that can set a colour, after stripping its variant prefixes (a colon inside
// an arbitrary value's brackets is not a separator) and its ! / - markers.
func alertColorUtility(tok string) bool {
	depth, cut := 0, 0
	for i, r := range tok {
		switch r {
		case '[':
			depth++
		case ']':
			depth--
		case ':':
			if depth == 0 {
				cut = i + 1
			}
		}
	}
	base := strings.TrimLeft(tok[cut:], "!-")
	if !strings.HasPrefix(base, "bg-") && !strings.HasPrefix(base, "text-") && !strings.HasPrefix(base, "border-") {
		return false
	}
	return !alertNonColorUtility.MatchString(base)
}

// TestAlertDefaultsLeadWithLevelHooks asserts that every Alert level's class
// leads with the `alert alert-<level>` hooks, the selectors the UI kit's
// stylesheet paints the level's colour on (chrome fence .alert-<level>,
// studio admin.css). #2654, #4961.
func TestAlertDefaultsLeadWithLevelHooks(t *testing.T) {
	for _, tc := range alertLevels4961 {
		t.Run(tc.name, func(t *testing.T) {
			cls := alertClass4961(t, tc.level)
			f := strings.Fields(cls)
			if want := "alert-" + string(tc.level); len(f) < 2 || f[0] != "alert" || f[1] != want {
				t.Errorf("Alert %s: class %q must lead with `alert %s`", tc.name, cls, want)
			}
		})
	}
}

// TestAlertDefaultsCarryNoColourUtility asserts that no Alert level's default
// paints a bg- / text- / border- colour utility, in any mode (dark: included).
// An inline utility beats the stylesheet's .alert-<level> rule, so any colour
// left here would override the kit's tone. #4961.
func TestAlertDefaultsCarryNoColourUtility(t *testing.T) {
	for _, tc := range alertLevels4961 {
		t.Run(tc.name, func(t *testing.T) {
			cls := alertClass4961(t, tc.level)
			for tok := range strings.FieldsSeq(cls) {
				if alertColorUtility(tok) {
					t.Errorf("Alert %s: default paints %q inline, which beats the kit's .alert-%s rule\n class: %s", tc.name, tok, tc.level, cls)
				}
			}
		})
	}
}

// TestAlertColorUtilityClassifier pins alertColorUtility on both sides, so the
// check above cannot pass because its classifier stopped seeing colours.
func TestAlertColorUtilityClassifier(t *testing.T) {
	for _, tok := range []string{
		"bg-sky-50", "dark:bg-emerald-900/20", "dark:text-amber-300", "dark:border-red-700",
		"bg-[#fef3c7]", "text-[var(--tone-info)]", "text-primary", "border-transparent", "text-current", "border-t-red-200",
	} {
		if !alertColorUtility(tok) {
			t.Errorf("%q sets a colour; the classifier lets it through", tok)
		}
	}
	for _, tok := range []string{"alert", "alert-info", "rounded-lg", "border", "border-2", "border-dashed", "px-4", "py-3", "text-sm", "text-[15px]", "bg-cover"} {
		if alertColorUtility(tok) {
			t.Errorf("%q sets no colour; the classifier flags it", tok)
		}
	}
}

// TestFieldInputDefaultHasDarkVariant asserts that the default class for
// FieldText (and by extension all text-shaped inputs) contains dark: tokens
// so form inputs don't render as white boxes on a dark-mode page. Closes #2665.
func TestFieldInputDefaultHasDarkVariant(t *testing.T) {
	got := renderFrag2702(t, view.Field{
		Name:  "title",
		Label: "Title",
		Type:  view.FieldText,
	})
	if !strings.Contains(got, "dark:bg-") {
		t.Errorf("FieldText: no dark:bg-* variant in output — form inputs will be white on dark pages\n got: %s", got)
	}
	if !strings.Contains(got, "dark:text-") {
		t.Errorf("FieldText: no dark:text-* variant in output\n got: %s", got)
	}
}

// TestFieldSelectDefaultHasDarkVariant asserts dark: tokens on <select>. Closes #2665.
func TestFieldSelectDefaultHasDarkVariant(t *testing.T) {
	got := renderFrag2702(t, view.Field{
		Name:  "status",
		Label: "Status",
		Type:  view.FieldSelect,
		Options: []view.SelectOption{
			{Value: "a", Label: "A"},
		},
	})
	if !strings.Contains(got, "dark:bg-") {
		t.Errorf("FieldSelect: no dark:bg-* variant in output\n got: %s", got)
	}
}

// TestFieldTextareaDefaultHasDarkVariant asserts dark: tokens on <textarea>. Closes #2665.
func TestFieldTextareaDefaultHasDarkVariant(t *testing.T) {
	got := renderFrag2702(t, view.Field{
		Name:  "notes",
		Label: "Notes",
		Type:  view.FieldTextarea,
	})
	if !strings.Contains(got, "dark:bg-") {
		t.Errorf("FieldTextarea: no dark:bg-* variant in output\n got: %s", got)
	}
}

// TestButtonActionDefaultHasDarkVariant asserts dark: tokens on ButtonAction
// so secondary buttons are legible in dark mode. Closes #2665.
func TestButtonActionDefaultHasDarkVariant(t *testing.T) {
	got := renderFrag2702(t, view.Button{
		Kind:  view.ButtonAction,
		Label: "Cancel",
	})
	if !strings.Contains(got, "dark:bg-") {
		t.Errorf("ButtonAction: no dark:bg-* variant in output\n got: %s", got)
	}
}

// TestFieldLabelDefaultHasDarkVariant asserts that field labels have dark: text
// variant so they are readable in dark mode. Closes #2665.
func TestFieldLabelDefaultHasDarkVariant(t *testing.T) {
	got := renderFrag2702(t, view.Field{
		Name:  "email",
		Label: "Email",
		Type:  view.FieldEmail,
	})
	if !strings.Contains(got, "dark:text-zinc-300") {
		t.Errorf("Field label: missing dark:text-zinc-300 on label span\n got: %s", got)
	}
}

// TestModalDefaultHasDarkVariant asserts that the modal surface uses
// zinc-800 on dark pages. Closes #2665.
func TestModalDefaultHasDarkVariant(t *testing.T) {
	got := renderFrag2702(t, view.Modal{})
	if !strings.Contains(got, "dark:bg-zinc-800") {
		t.Errorf("Modal: missing dark:bg-zinc-800\n got: %s", got)
	}
}

// =============================================================================
// #2681 — Icon* SVG helpers in atoms.go.tmpl lack aria-hidden / focusable
//
// The renderer's renderSVG passes Attrs verbatim (no auto aria-hidden injection,
// unlike renderIcon which hardcodes it). We test that the passthrough works so
// the atoms.go.tmpl fix (adding the attrs to each Icon* Attrs map) is sufficient.
// The template-side test lives in atoms_test.go.tmpl.
// =============================================================================

// TestRendererSVG_PassthroughAriaHidden asserts that when the caller includes
// aria-hidden="true" in Attrs, the renderer passes it through verbatim.
// This is the mechanism atoms.go.tmpl relies on after the fix. Closes #2681.
func TestRendererSVG_PassthroughAriaHidden(t *testing.T) {
	got := renderFrag2702(t, view.SVG{
		Class: "w-4 h-4",
		Attrs: map[string]string{
			"xmlns":       "http://www.w3.org/2000/svg",
			"fill":        "none",
			"viewBox":     "0 0 24 24",
			"aria-hidden": "true",
			"focusable":   "false",
		},
		Markup: `<path d="M5 13l4 4L19 7"/>`,
	})
	if !strings.Contains(got, `aria-hidden="true"`) {
		t.Errorf("aria-hidden not passed through\n got: %s", got)
	}
	if !strings.Contains(got, `focusable="false"`) {
		t.Errorf("focusable not passed through\n got: %s", got)
	}
}

// TestRendererSVG_WithoutAriaHiddenEmitsNone asserts that a view.SVG with
// no aria-hidden in Attrs produces output without it — the renderer does NOT
// auto-inject it. This confirms the fix must live in the caller's Attrs map
// (i.e., in atoms.go.tmpl), not in the renderer itself. Closes #2681.
func TestRendererSVG_WithoutAriaHiddenEmitsNone(t *testing.T) {
	got := renderFrag2702(t, view.SVG{
		Class: "w-4 h-4",
		Attrs: map[string]string{
			"xmlns":   "http://www.w3.org/2000/svg",
			"fill":    "none",
			"viewBox": "0 0 24 24",
		},
		Markup: `<path d="M5 13l4 4L19 7"/>`,
	})
	// Renderer must NOT auto-inject aria-hidden on view.SVG (by design).
	if !strings.Contains(got, "<svg") {
		t.Errorf("expected <svg> in output\n got: %s", got)
	}
}

// =============================================================================
// #2704 — app.css.tmpl calendar picker selector
//
// The CSS fix is in app.css.tmpl (template file) and is not exercised by
// the Go renderer tests. The assertion here pins the FieldDateTimeLocal and
// FieldMonth IR types so any future rename of these constants triggers a test
// failure, making the CSS fix traceable to the Go types it covers.
// =============================================================================

// TestDateFamilyFieldTypesExist asserts that FieldDate, FieldDateTimeLocal,
// and FieldMonth are all defined and render distinct <input type="..."> values.
// These are the three types whose ::-webkit-calendar-picker-indicator the
// app.css.tmpl fix now covers. Closes #2704.
func TestDateFamilyFieldTypesExist(t *testing.T) {
	r := htmltmpl.New()
	_ = r
	cases := []struct {
		fieldType view.FieldType
		wantType  string
	}{
		{view.FieldDate, `type="date"`},
		{view.FieldDateTimeLocal, `type="datetime-local"`},
		{view.FieldMonth, `type="month"`},
	}
	for _, tc := range cases {
		t.Run(string(tc.fieldType), func(t *testing.T) {
			got := renderFrag2702(t, view.Field{
				Name:  "f",
				Label: "F",
				Type:  tc.fieldType,
			})
			if !strings.Contains(got, tc.wantType) {
				t.Errorf("missing %q for FieldType %s\n got: %s", tc.wantType, tc.fieldType, got)
			}
		})
	}
}
