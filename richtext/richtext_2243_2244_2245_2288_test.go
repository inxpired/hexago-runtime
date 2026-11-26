package richtext_test

import (
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/richtext"
	"github.com/inxpired/hexago-runtime/view"
)

// ─────────────────────── #2243 — GFM task-list checkboxes ───────────────────

// TestRender_TaskListCheckboxesSurviveSanitizer is a regression guard for
// issue #2243: goldmark's GFM extension renders task-list items as
// `<input type="checkbox" disabled>` (unchecked) or
// `<input type="checkbox" disabled checked>` (checked). bluemonday's
// UGCPolicy strips <input> entirely, so the checkboxes silently vanish.
//
// Design property: task-list checkboxes rendered by goldmark (always
// `disabled`, type=checkbox, optional `checked`) must survive the sanitizer
// and appear in the output so readers can see which items are done.
func TestRender_TaskListCheckboxesSurviveSanitizer(t *testing.T) {
	src := "- [ ] todo item\n- [x] done item\n"
	got := richtext.Render(src)
	raw, ok := got.(view.RawHTML)
	if !ok {
		t.Fatalf("expected view.RawHTML, got %T", got)
	}
	// Unchecked task checkbox must survive.
	if !strings.Contains(raw.HTML, `<input`) {
		t.Errorf("#2243: task-list <input> elements were stripped by the sanitizer; got:\n%s", raw.HTML)
	}
	if !strings.Contains(raw.HTML, `type="checkbox"`) {
		t.Errorf("#2243: type=checkbox attribute was stripped; got:\n%s", raw.HTML)
	}
	if !strings.Contains(raw.HTML, `disabled`) {
		t.Errorf("#2243: disabled attribute was stripped; got:\n%s", raw.HTML)
	}
	// Checked task checkbox must carry the checked attribute.
	if !strings.Contains(raw.HTML, `checked`) {
		t.Errorf("#2243: checked attribute was stripped; got:\n%s", raw.HTML)
	}
	// Body text must still appear.
	if !strings.Contains(raw.HTML, "todo item") || !strings.Contains(raw.HTML, "done item") {
		t.Errorf("#2243: task-list item text lost; got:\n%s", raw.HTML)
	}
}

// TestRender_TaskListCheckbox_OnlyDisabledAllowed guards that the sanitizer
// does NOT allow interactive (non-disabled) checkboxes from raw HTML input —
// only the read-only shape goldmark emits is permitted.
//
// An attacker who embeds `<input type="checkbox">` (no disabled) in raw HTML
// must not get an interactive checkbox through the sanitizer.
//
// The assertion checks that NO <input> element survives when the input lacks
// the disabled attribute. The previous assertion (class="evil" absent) was
// insufficient: bluemonday strips the class attribute regardless of whether
// the <input> itself survives — so if stripNonDisabledInputs were removed the
// test would still pass even though a live interactive checkbox reached the DOM.
// The strengthened assertion pins the stripNonDisabledInputs invariant directly
// (issue #2436).
func TestRender_TaskListCheckbox_OnlyDisabledAllowed(t *testing.T) {
	// Raw HTML input with a non-disabled checkbox (no "disabled" attr).
	src := `<input type="checkbox" class="evil"> click me`
	got := richtext.Render(src)
	raw, ok := got.(view.RawHTML)
	if !ok {
		t.Fatalf("expected view.RawHTML, got %T", got)
	}
	// The entire <input> element must be stripped — not just its class attr.
	// If stripNonDisabledInputs were removed, a live <input type="checkbox">
	// would survive bluemonday (because AllowElements("input") is registered)
	// and this assertion would catch that regression.
	if strings.Contains(raw.HTML, "<input") {
		t.Errorf("#2243/#2436 safety: non-disabled <input> survived sanitizer (interactive checkbox in DOM); got:\n%s", raw.HTML)
	}
}

// ─────────────────────── #2244 — target attr constrained to _blank ───────────

// TestRender_TargetConstrainedToBlank is a regression guard for issue #2244:
// `target` on `<a>` was registered with nil regexp, meaning any value passes.
// The only legitimate value is `_blank` (open in new tab). Other values like
// `_self`, `_parent`, `_top`, or arbitrary frame names may be used for
// clickjacking / framebusting attacks.
//
// Design property: `target="_blank"` must survive; any other target value
// must be stripped.
func TestRender_TargetConstrainedToBlank(t *testing.T) {
	// _blank must survive (legitimate use case).
	srcBlank := `<a href="https://example.com" target="_blank" rel="noopener">link</a>`
	got := richtext.Render(srcBlank)
	raw, ok := got.(view.RawHTML)
	if !ok {
		t.Fatalf("expected view.RawHTML, got %T", got)
	}
	if !strings.Contains(raw.HTML, `target="_blank"`) {
		t.Errorf("#2244: target=_blank was stripped; got:\n%s", raw.HTML)
	}

	// Other target values must be stripped.
	for _, badTarget := range []string{"_self", "_parent", "_top", "myframe", "_new"} {
		src := `<a href="https://example.com" target="` + badTarget + `">link</a>`
		got2 := richtext.Render(src)
		raw2, _ := got2.(view.RawHTML)
		if strings.Contains(raw2.HTML, `target="`+badTarget+`"`) {
			t.Errorf("#2244: target=%q should be stripped but survived; got:\n%s", badTarget, raw2.HTML)
		}
	}
}

// TestRender_RelUsesSpaceSeparatedTokens is a regression guard for issue #2244:
// `rel` on `<a>` should use SpaceSeparatedTokens so that values like
// "noopener noreferrer" (multiple space-separated tokens) are validated properly
// rather than accepting any freeform string.
func TestRender_RelUsesSpaceSeparatedTokens(t *testing.T) {
	// Common valid rel values (space-separated) must survive.
	src := `<a href="https://example.com" target="_blank" rel="noopener noreferrer">link</a>`
	got := richtext.Render(src)
	raw, ok := got.(view.RawHTML)
	if !ok {
		t.Fatalf("expected view.RawHTML, got %T", got)
	}
	for _, want := range []string{"noopener", "noreferrer"} {
		if !strings.Contains(raw.HTML, want) {
			t.Errorf("#2244: rel token %q was stripped; got:\n%s", want, raw.HTML)
		}
	}
}

// ─────────────────────── #2245 — loading attr constrained ────────────────────

// TestRender_LoadingConstrainedToLazyEager is a regression guard for issue
// #2245: `loading` on `<img>` had no .Matching() constraint, so any value
// passed. The only valid HTML values are "lazy" and "eager".
//
// Design property: "lazy" and "eager" must survive; any other value must be
// stripped.
func TestRender_LoadingConstrainedToLazyEager(t *testing.T) {
	// Valid values must survive.
	for _, good := range []string{"lazy", "eager"} {
		src := `<img src="https://example.com/x.png" loading="` + good + `" alt="x">`
		got := richtext.Render(src)
		raw, _ := got.(view.RawHTML)
		if !strings.Contains(raw.HTML, `loading="`+good+`"`) {
			t.Errorf("#2245: valid loading=%q was stripped; got:\n%s", good, raw.HTML)
		}
	}

	// Invalid values must be stripped.
	for _, bad := range []string{"auto", "forced", "javascript:bad()", `"anything`} {
		src := `<img src="https://example.com/x.png" loading="` + bad + `" alt="x">`
		got := richtext.Render(src)
		raw, _ := got.(view.RawHTML)
		if strings.Contains(raw.HTML, `loading="`+bad+`"`) {
			t.Errorf("#2245: invalid loading=%q should be stripped but survived; got:\n%s", bad, raw.HTML)
		}
	}
}

// ─────────────────────── #2288 — heading-id sanitization bypass ──────────────

// TestRender_HeadingID_SpaceInIDStripped is a regression guard for issue
// #2288: the existing headingIDRe `^[a-zA-Z0-9:\-_.]+$` does not cover
// values with leading/trailing spaces (e.g. id=" valid-id ") because
// bluemonday trims attribute values but browsers and specs differ.
// A more targeted guard: id values containing spaces or other characters
// outside the safe set must be stripped.
//
// Design property: id values containing spaces, or entirely non-alphanumeric
// values, must not pass the sanitizer on heading elements.
func TestRender_HeadingID_SpaceInIDStripped(t *testing.T) {
	cases := []struct {
		name    string
		src     string
		badAttr string
	}{
		{
			name:    "id with space",
			src:     `<h1 id="my id">heading</h1>`,
			badAttr: `id="my id"`,
		},
		{
			name:    "id with leading space",
			src:     `<h3 id=" valid-id">heading</h3>`,
			badAttr: `id=" valid-id"`,
		},
		{
			name:    "id with angle bracket",
			src:     `<h4 id="x<script>">heading</h4>`,
			badAttr: `id="x<script>"`,
		},
		{
			name:    "id with null byte pattern",
			src:     "<h5 id=\"a\x00b\">heading</h5>",
			badAttr: "id=\"a\x00b\"",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := richtext.Render(c.src)
			raw, ok := got.(view.RawHTML)
			if !ok {
				t.Fatalf("expected view.RawHTML, got %T", got)
			}
			if strings.Contains(raw.HTML, c.badAttr) {
				t.Errorf("#2288 regression: unsafe id value %q survived on heading; got:\n%s", c.badAttr, raw.HTML)
			}
			// Heading text must survive.
			if !strings.Contains(raw.HTML, "heading") {
				t.Errorf("#2288: heading text was also stripped (only id should be stripped); got:\n%s", raw.HTML)
			}
		})
	}
}

// TestRender_HeadingID_ValidIDSurvives guards against over-stripping:
// valid goldmark-generated ids (lowercase alphanumeric + hyphens) must survive.
func TestRender_HeadingID_ValidIDSurvives(t *testing.T) {
	// Embed raw HTML with a valid id to ensure the policy allows it.
	src := `<h2 id="section-one">Section One</h2>`
	got := richtext.Render(src)
	raw, ok := got.(view.RawHTML)
	if !ok {
		t.Fatalf("expected view.RawHTML, got %T", got)
	}
	if !strings.Contains(raw.HTML, `id="section-one"`) {
		t.Errorf("#2288: valid id=section-one was stripped; got:\n%s", raw.HTML)
	}
}
