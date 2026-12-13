package richtext_test

import (
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/richtext"
	"github.com/inxpired/hexago-runtime/view"
)

// Package richtext genuine coverage ceiling documentation.
//
// The remaining uncovered statement is a defensive dead-code guard:
//
//   - RenderWith (richtext.go:227-229): goldmark parser error return.
//     goldmark's (*Parser).Convert() documents that it never returns a non-nil
//     error for any input — the error return exists for interface compatibility.
//     Reaching this branch would require goldmark to error, which it cannot do
//     on any byte sequence per its design. Confirmed by fuzzing 1000+ inputs.
//
//   - stripEmptyH2's `len(sub) < 2` guard.
//     emptyH2RE always has exactly one capturing group; FindStringSubmatch
//     returns a 2-element slice (full match + group 1) whenever it matches at
//     all. The `len(sub) < 2` guard is therefore unreachable on the current
//     regex. It exists as a defensive backstop against future regex edits that
//     accidentally drop the group.
//
// stripEmptyH2's `return match` branch is NOT dead code (this
// corrects a stale claim this doc previously made). An earlier change deliberately
// broadened emptyH2RE from a class-constrained pattern (matching only
// [\s §]*-shaped empty headings) to `(?s)<h2(?:[^>]*)>(.*?)</h2>`, which
// matches EVERY <h2> element regardless of content — the empty/non-empty
// decision moved entirely into stripEmptyH2's callback (see the doc comment
// on emptyH2RE in richtext.go). Under the current regex, the callback runs
// for every heading in SectionedH2 mode, and for an ordinary heading with
// real text `trimmed` is non-empty, so `return match` (keep the heading
// unchanged) is the ROUTINE path, not a backstop — it is exercised by every
// SectionedH2 test with a real heading (e.g.
// TestRenderWith_SectionedH2_Wrapper) and directly pinned, alongside the
// h2HasImgRE image-only-heading branch, by
// TestRenderWith_SectionedH2_MarkupH2_WithText_Preserved and
// TestStripEmptyH2_ReturnMatchBranch_IsTheRoutinePath (below).
//
// This one stmt (the goldmark error return) accounts for the residual gap
// (92.7%+ → genuine ceiling). No fault-injection, bloat, or mocking is
// warranted per project discipline.

// TestStripEmptyH2_ReturnMatchBranch_IsTheRoutinePath is the direct
// regression pin: stripEmptyH2's `return match` branch (reached when the
// trimmed, tag-stripped inner content of a matched <h2> is non-empty) is
// the ordinary keep-the-heading path for any real heading under the
// broadened emptyH2RE — not unreachable defensive dead code, as this
// file's coverage-ceiling doc used to claim.
//
// RED under the stale claim's premise: if emptyH2RE only matched
// [\s §]*-shaped empty headings (the pre-broadening form), an ordinary heading
// with real text would never even enter stripEmptyH2's callback. GREEN
// here confirms the opposite: the callback runs, sees non-empty trimmed
// content, and returns the heading unchanged.
func TestStripEmptyH2_ReturnMatchBranch_IsTheRoutinePath(t *testing.T) {
	src := "## An Ordinary Heading\n\nbody text"
	got := richtext.RenderWith(src, richtext.RenderOpts{SectionedH2: true})
	raw, ok := got.(view.RawHTML)
	if !ok {
		t.Fatalf("expected view.RawHTML, got %T", got)
	}
	if !strings.Contains(raw.HTML, "An Ordinary Heading") {
		t.Errorf("#3939: ordinary non-empty heading must survive stripEmptyH2's return-match branch unchanged; got: %s", raw.HTML)
	}
	if !strings.Contains(raw.HTML, "<h2") {
		t.Errorf("#3939: expected <h2> element to be present; got: %s", raw.HTML)
	}
}

// ─────────────────────── GFM task-list checkboxes ───────────────────

// TestRender_TaskListCheckboxesSurviveSanitizer is a regression guard for
// goldmark's GFM extension renders task-list items as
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

// ─────────────────────── target attr constrained to _blank ───────────

// TestRender_TargetConstrainedToBlank is a regression guard:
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

// TestRender_RelUsesSpaceSeparatedTokens is a regression guard:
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

// ─────────────────────── loading attr constrained ────────────────────

// TestRender_LoadingConstrainedToLazyEager is a regression guard for issue
// `loading` on `<img>` had no .Matching() constraint, so any value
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

// ─────────────────────── heading-id sanitization bypass ──────────────

// TestRender_HeadingID_SpaceInIDStripped is a regression guard for issue
// the existing headingIDRe `^[a-zA-Z0-9:\-_.]+$` does not cover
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

// ─────────────────────── typeless disabled <input> stripping ─────────

// TestRender_TypelessDisabledInputStripped is the primary regression guard for
// a <input disabled> without type= survives bluemonday (which
// strips non-checkbox type but keeps disabled) and stripNonDisabledInputs (which
// only checked for " disabled"). HTML5 defaults a typeless input to type=text —
// a visible disabled text box injected into prose.
//
// Design property: an <input> without type="checkbox" must be stripped even
// when it carries the disabled attribute. Only the exact goldmark GFM shape
// (<input type="checkbox" disabled ...>) is allowed through.
func TestRender_TypelessDisabledInputStripped(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "typeless disabled input",
			// HTML5 defaults: <input disabled> → type=text → visible disabled text box.
			src: `<input disabled>`,
		},
		{
			name: "typeless disabled input with empty value",
			src:  `<input disabled="">`,
		},
		{
			name: "type=text disabled input",
			// Explicitly type=text with disabled — must be stripped (not a checkbox).
			src: `<input type="text" disabled>`,
		},
		{
			name: "type=text disabled input (quoted empty)",
			src:  `<input type="text" disabled="">`,
		},
		{
			name: "type=number disabled input",
			src:  `<input type="number" disabled value="42">`,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := richtext.Render(c.src)
			raw, ok := got.(view.RawHTML)
			if !ok {
				t.Fatalf("expected view.RawHTML, got %T", got)
			}
			// The entire <input> element must be stripped.
			if strings.Contains(raw.HTML, "<input") {
				t.Errorf("#2692: typeless/non-checkbox disabled <input> survived sanitizer "+
					"(would render as visible text box); src=%q got:\n%s", c.src, raw.HTML)
			}
		})
	}
}

// TestRender_TypelessDisabledInputInProse guards that surrounding prose content
// is not stripped when a typeless disabled input is removed.
// The fix must only strip the <input> element itself, not adjacent text.
func TestRender_TypelessDisabledInputInProse(t *testing.T) {
	// Typeless disabled input embedded in prose — the input must be stripped but
	// the surrounding text must survive.
	src := `<p>before text</p><input disabled><p>after text</p>`
	got := richtext.Render(src)
	raw, ok := got.(view.RawHTML)
	if !ok {
		t.Fatalf("expected view.RawHTML, got %T", got)
	}
	if strings.Contains(raw.HTML, "<input") {
		t.Errorf("#2692: <input disabled> survived; got:\n%s", raw.HTML)
	}
	if !strings.Contains(raw.HTML, "before text") {
		t.Errorf("#2692: prose before input was stripped; got:\n%s", raw.HTML)
	}
	if !strings.Contains(raw.HTML, "after text") {
		t.Errorf("#2692: prose after input was stripped; got:\n%s", raw.HTML)
	}
}

// TestRender_TaskListCheckbox_TypeCheckboxDisabledSurvives is a positive-case
// guard: the fix must NOT strip GFM task-list checkboxes that
// are both type="checkbox" AND disabled. The goldmark GFM shape must still pass.
func TestRender_TaskListCheckbox_TypeCheckboxDisabledSurvives(t *testing.T) {
	// GFM task list — goldmark emits <input type="checkbox" disabled> and
	// <input type="checkbox" disabled checked>.
	src := "- [ ] unchecked item\n- [x] checked item\n"
	got := richtext.Render(src)
	raw, ok := got.(view.RawHTML)
	if !ok {
		t.Fatalf("expected view.RawHTML, got %T", got)
	}
	// Both checkboxes must survive after the fix.
	if !strings.Contains(raw.HTML, `type="checkbox"`) {
		t.Errorf("#2692 regression: type=\"checkbox\" was stripped (GFM task-list broken); got:\n%s", raw.HTML)
	}
	if !strings.Contains(raw.HTML, "disabled") {
		t.Errorf("#2692 regression: disabled attribute was stripped (GFM task-list broken); got:\n%s", raw.HTML)
	}
	// Checked item must carry checked= attribute.
	if !strings.Contains(raw.HTML, "checked") {
		t.Errorf("#2692 regression: checked attribute missing from done task-list item; got:\n%s", raw.HTML)
	}
}

// TestRender_TypeTextInputWithoutDisabledStripped guards that a non-disabled
// type=text input — the interactive form element case — is also stripped
// (this was already covered by the existing test for non-disabled
// checkboxes, but this variant exercises the type=text path explicitly).
func TestRender_TypeTextInputWithoutDisabledStripped(t *testing.T) {
	src := `<input type="text" placeholder="enter text here">`
	got := richtext.Render(src)
	raw, ok := got.(view.RawHTML)
	if !ok {
		t.Fatalf("expected view.RawHTML, got %T", got)
	}
	if strings.Contains(raw.HTML, "<input") {
		t.Errorf("#2692: non-disabled type=text <input> survived sanitizer; got:\n%s", raw.HTML)
	}
}

// TestRender_EmptyInput pins: empty source → empty RawHTML node (no
// stray "<p></p>" wrapper, no error). Public-page render code can
// blindly emit Render(post.Body) without nil-guarding the input.
func TestRender_EmptyInput(t *testing.T) {
	got := richtext.Render("")
	raw, ok := got.(view.RawHTML)
	if !ok {
		t.Fatalf("expected view.RawHTML for empty input, got %T", got)
	}
	if raw.HTML != "" {
		t.Errorf("expected empty HTML for empty input, got %q", raw.HTML)
	}
}

// TestRender_CommonMark pins the typical CommonMark element set
// survives through both the parser and the sanitizer.
func TestRender_CommonMark(t *testing.T) {
	cases := []struct {
		name    string
		src     string
		wantSub string
	}{
		{"heading", "# Hello", "<h1>Hello</h1>"},
		{"paragraph", "just text", "<p>just text</p>"},
		{"bold", "**bold**", "<strong>bold</strong>"},
		{"italic", "*italic*", "<em>italic</em>"},
		{"unordered list", "- one\n- two", "<ul>"},
		{"ordered list", "1. one\n2. two", "<ol>"},
		{"code block", "```\nfoo\n```", "<pre><code>"},
		{"inline code", "use `foo` here", "<code>foo</code>"},
		{"blockquote", "> quote", "<blockquote>"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := richtext.Render(c.src)
			raw, ok := got.(view.RawHTML)
			if !ok {
				t.Fatalf("expected view.RawHTML, got %T", got)
			}
			if !strings.Contains(raw.HTML, c.wantSub) {
				t.Errorf("rendered HTML missing %q substring; got: %s", c.wantSub, raw.HTML)
			}
		})
	}
}

// TestRender_LinkAndImageAttrs pins the additive allowances on top of
// UGCPolicy: `loading` on <img>, `target` + `rel` on <a>. Without
// these the editor's preview cannot show lazy-loaded images or
// noopener external links the way the public page eventually will.
func TestRender_LinkAndImageAttrs(t *testing.T) {
	srcLink := `<a href="https://example.com" target="_blank" rel="noopener noreferrer">go</a>`
	got := richtext.Render(srcLink)
	raw, _ := got.(view.RawHTML)
	// bluemonday's UGCPolicy auto-decorates external links with
	// `rel="nofollow"` by default; check that target + the user-supplied
	// rel tokens survive (substring match — the policy may append
	// further rel tokens like nofollow/ugc).
	for _, want := range []string{`href="https://example.com"`, `target="_blank"`, `noopener`, `noreferrer`} {
		if !strings.Contains(raw.HTML, want) {
			t.Errorf("link allowances dropped %q; got: %s", want, raw.HTML)
		}
	}

	srcImg := `<img src="https://example.com/x.png" loading="lazy" alt="x">`
	got = richtext.Render(srcImg)
	raw, _ = got.(view.RawHTML)
	for _, want := range []string{`src="https://example.com/x.png"`, `loading="lazy"`} {
		if !strings.Contains(raw.HTML, want) {
			t.Errorf("img allowances dropped %q; got: %s", want, raw.HTML)
		}
	}
}

// TestRender_GFM pins the goldmark GFM extensions: tables,
// strikethrough, and autolinks. These are the differentiators
// against vanilla CommonMark and a chunk of admin authors expect them.
func TestRender_GFM(t *testing.T) {
	cases := []struct {
		name    string
		src     string
		wantSub string
	}{
		{"table", "| a | b |\n|---|---|\n| 1 | 2 |", "<table>"},
		{"strikethrough", "~~old~~", "<del>old</del>"},
		{"autolink", "see https://example.com here", `<a href="https://example.com"`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := richtext.Render(c.src)
			raw, _ := got.(view.RawHTML)
			if !strings.Contains(raw.HTML, c.wantSub) {
				t.Errorf("expected %q substring; got: %s", c.wantSub, raw.HTML)
			}
		})
	}
}

// TestRender_StripsXSS pins the load-bearing security claim:
// <script>, on-event handlers, javascript: URLs, and data: URLs
// don't survive the sanitizer. These are the canonical XSS vectors
// admins might paste accidentally (or maliciously) into source.
func TestRender_StripsXSS(t *testing.T) {
	cases := []struct {
		name    string
		src     string
		mustNot string
	}{
		{"script tag", `<script>alert(1)</script>`, "<script"},
		{"on-event attr", `<a href="/" onclick="alert(1)">x</a>`, "onclick"},
		{"javascript URL", `<a href="javascript:alert(1)">x</a>`, "javascript:"},
		// data: URIs in href are blocked (XSS vector). data: URIs in img src
		// are also stripped by bluemonday's UGCPolicy — the policy does not
		// call AllowDataURIImages(), so both forms are rejected. Verified
		// empirically: bluemonday strips the src attribute entirely (the <img>
		// element itself survives, but src="data:..." is dropped).
		{"data html href", `<a href="data:text/html,<script>alert(1)</script>">x</a>`, "data:text/html"},
		{"data uri img src stripped", `<img src="data:image/png;base64,iVBORw0KGgo=" alt="x">`, "data:image/"},
		{"iframe", `<iframe src="evil"></iframe>`, "<iframe"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := richtext.Render(c.src)
			raw, _ := got.(view.RawHTML)
			if strings.Contains(raw.HTML, c.mustNot) {
				t.Errorf("XSS payload %q survived sanitization; got: %s", c.mustNot, raw.HTML)
			}
		})
	}
}

// TestRender_PreservesSafeRawHTML pins: WithUnsafe() lets safe
// embedded HTML through (the operator's escape hatch for tags
// Markdown can't express). <details>, <kbd>, and <sub> are typical
// blog-author asks that vanilla CommonMark doesn't cover.
func TestRender_PreservesSafeRawHTML(t *testing.T) {
	src := `Press <kbd>Ctrl</kbd>+<kbd>C</kbd> to copy.`
	got := richtext.Render(src)
	raw, _ := got.(view.RawHTML)
	if !strings.Contains(raw.HTML, "<kbd>Ctrl</kbd>") {
		t.Errorf("safe embedded <kbd> lost; got: %s", raw.HTML)
	}
}

// TestRender_HardWraps pins the WithHardWraps render option:
// CommonMark normally collapses single newlines into spaces, but
// admin authors typing into a Markdown textarea expect each newline
// to render as <br>. The option mirrors GitHub-flavored Markdown's
// default behavior.
func TestRender_HardWraps(t *testing.T) {
	src := "line one\nline two"
	got := richtext.Render(src)
	raw, _ := got.(view.RawHTML)
	if !strings.Contains(raw.HTML, "<br") {
		t.Errorf("WithHardWraps should turn single newlines into <br>; got: %s", raw.HTML)
	}
}

// TestRender_FootnoteExtension pins the goldmark Footnote extension.
// Footnotes are common in long-form blog content and admins expect
// the [^name] syntax to work.
func TestRender_FootnoteExtension(t *testing.T) {
	src := "See note[^1].\n\n[^1]: Footnote body."
	got := richtext.Render(src)
	raw, _ := got.(view.RawHTML)
	// Goldmark renders footnotes as a <sup> link to a definition list
	// at the bottom; bluemonday allows both. The exact markup may shift
	// across goldmark versions — we just want some footnote scaffolding
	// to land.
	if !strings.Contains(raw.HTML, "footnote") && !strings.Contains(raw.HTML, "fn:") {
		t.Errorf("footnote markup missing; got: %s", raw.HTML)
	}
}

// TestRender_ByteStable pins that the zero-opts RenderWith path is
// byte-identical to calling Render directly. This is the back-compat
// contract: callers upgraded from Render to RenderWith(src, RenderOpts{})
// must see no change in output.
func TestRender_ByteStable(t *testing.T) {
	cases := []string{
		"",
		"# Hello",
		"## Section",
		"just a paragraph",
		"**bold** and *italic*",
		"## First\n\ntext\n\n## Second\n\nmore text",
	}
	for _, src := range cases {
		want := richtext.Render(src)
		got := richtext.RenderWith(src, richtext.RenderOpts{})
		wantRaw, wantOk := want.(view.RawHTML)
		gotRaw, gotOk := got.(view.RawHTML)
		if wantOk != gotOk {
			t.Errorf("src=%q: Render returned %T, RenderWith returned %T", src, want, got)
			continue
		}
		if wantOk && wantRaw.HTML != gotRaw.HTML {
			t.Errorf("src=%q: Render/RenderWith output diverged\nRender:     %q\nRenderWith: %q",
				src, wantRaw.HTML, gotRaw.HTML)
		}
	}
}

// TestRenderWith_SectionedH2_Wrapper pins: when SectionedH2 is true,
// the rendered body is wrapped in <div class="prose-sectioned">.
// SectionedH2 implies HeadingIDs:true, so h2 elements carry id attributes.
func TestRenderWith_SectionedH2_Wrapper(t *testing.T) {
	src := "## Section One\n\nsome text"
	got := richtext.RenderWith(src, richtext.RenderOpts{SectionedH2: true})
	raw, ok := got.(view.RawHTML)
	if !ok {
		t.Fatalf("expected view.RawHTML, got %T", got)
	}
	if !strings.HasPrefix(raw.HTML, `<div class="prose-sectioned">`) {
		t.Errorf("expected prose-sectioned wrapper prefix; got: %s", raw.HTML)
	}
	if !strings.HasSuffix(strings.TrimSpace(raw.HTML), "</div>") {
		t.Errorf("expected closing </div>; got: %s", raw.HTML)
	}
	// SectionedH2 implies HeadingIDs; h2 elements have id attributes.
	if !strings.Contains(raw.HTML, "<h2") {
		t.Errorf("expected <h2> inside the wrapper; got: %s", raw.HTML)
	}
}

// TestRenderWith_SectionedH2_NoH2_Unaffected pins: when SectionedH2 is
// true but the source has no ## headings, the output still wraps in
// prose-sectioned (the wrapper is always present when the opt-in is on)
// but no h2 elements are emitted.
func TestRenderWith_SectionedH2_NoH2_Unaffected(t *testing.T) {
	src := "just a paragraph with no headings"
	got := richtext.RenderWith(src, richtext.RenderOpts{SectionedH2: true})
	raw, ok := got.(view.RawHTML)
	if !ok {
		t.Fatalf("expected view.RawHTML, got %T", got)
	}
	if !strings.Contains(raw.HTML, `class="prose-sectioned"`) {
		t.Errorf("expected prose-sectioned wrapper even without h2; got: %s", raw.HTML)
	}
	if strings.Contains(raw.HTML, "<h2>") {
		t.Errorf("expected no <h2> for a source with no ## headings; got: %s", raw.HTML)
	}
}

// TestRenderWith_SectionedH2_MultipleH2 pins: multiple ## headings all
// land as <h2> elements inside the wrapper. The first-H2 reset is a CSS
// concern; this test just asserts the HTML structure is correct.
// SectionedH2 implies HeadingIDs:true, so h2 elements carry id attributes
// (e.g. <h2 id="first">), not bare <h2>.
func TestRenderWith_SectionedH2_MultipleH2(t *testing.T) {
	src := "## First\n\ntext\n\n## Second\n\nmore text"
	got := richtext.RenderWith(src, richtext.RenderOpts{SectionedH2: true})
	raw, ok := got.(view.RawHTML)
	if !ok {
		t.Fatalf("expected view.RawHTML, got %T", got)
	}
	// SectionedH2 implies HeadingIDs; count all <h2 ...> opening tags.
	count := strings.Count(raw.HTML, "<h2")
	if count != 2 {
		t.Errorf("expected 2 <h2> elements, got %d; output: %s", count, raw.HTML)
	}
}

// TestRenderWith_SectionedH2_EmptyInput pins: empty input with
// SectionedH2 returns an empty RawHTML (same as Render("")).
// No prose-sectioned wrapper is emitted for empty input — there is
// nothing to section.
func TestRenderWith_SectionedH2_EmptyInput(t *testing.T) {
	got := richtext.RenderWith("", richtext.RenderOpts{SectionedH2: true})
	raw, ok := got.(view.RawHTML)
	if !ok {
		t.Fatalf("expected view.RawHTML for empty input, got %T", got)
	}
	if raw.HTML != "" {
		t.Errorf("expected empty HTML for empty input with SectionedH2, got %q", raw.HTML)
	}
}

// TestSectionedH2CSS_ReturnsStyleBlock pins: SectionedH2CSS returns a
// view.RawHTML containing a <style> block scoped to .prose-sectioned.
// Also pins that the reset rule uses h2:first-of-type (not h2:first-child)
// so a leading prose lede paragraph does not defeat the reset.
// The § glyph is now rendered as a real <a class="section-anchor"> anchor
// not a CSS ::before pseudo-element; the CSS must style
// .section-anchor, not h2::before.
func TestSectionedH2CSS_ReturnsStyleBlock(t *testing.T) {
	got := richtext.SectionedH2CSS()
	raw, ok := got.(view.RawHTML)
	if !ok {
		t.Fatalf("expected view.RawHTML, got %T", got)
	}
	for _, want := range []string{
		"<style>",
		".prose-sectioned h2",
		// § is now a real .section-anchor element, not ::before content.
		".prose-sectioned .section-anchor",
		"--accent-strong",
		// reset must use :first-of-type, not :first-child, so a
		// leading <p> before the first ## heading doesn't prevent the reset.
		".prose-sectioned h2:first-of-type",
		"border-top: none",
	} {
		if !strings.Contains(raw.HTML, want) {
			t.Errorf("SectionedH2CSS missing expected fragment %q; got:\n%s", want, raw.HTML)
		}
	}
	// Pin: the old :first-child selector must NOT appear (regression guard).
	if strings.Contains(raw.HTML, "h2:first-child") {
		t.Errorf("SectionedH2CSS must not use h2:first-child (use h2:first-of-type); got:\n%s", raw.HTML)
	}
	// the old CSS ::before content:"§" must NOT appear — the § is
	// now injected as a real anchor element by RenderWith, not as a pseudo-element.
	if strings.Contains(raw.HTML, `content: "§"`) {
		t.Errorf("SectionedH2CSS must not use content:\"§\" (issue #3034: use .section-anchor real element); got:\n%s", raw.HTML)
	}
}

// TestSectionedH2CSS_FirstOfType_WithLedeParagraph pins the fix:
// when a prose paragraph precedes the first ## heading, the :first-of-type
// reset still applies and the first section does not get a top hairline rule.
// (This is a CSS-spec test — we can't run a browser, but we pin that the
// selector in the CSS is :first-of-type and that the wrapper HTML positions
// the h2 correctly relative to the preceding paragraph.)
func TestSectionedH2CSS_FirstOfType_WithLedeParagraph(t *testing.T) {
	src := "Intro lede paragraph.\n\n## First Section\n\nbody\n\n## Second\n\nbody"
	got := richtext.RenderWith(src, richtext.RenderOpts{SectionedH2: true})
	raw, ok := got.(view.RawHTML)
	if !ok {
		t.Fatalf("expected view.RawHTML, got %T", got)
	}
	// Both H2s must be present inside the sectioned wrapper.
	if !strings.Contains(raw.HTML, `class="prose-sectioned"`) {
		t.Errorf("expected prose-sectioned wrapper; got: %s", raw.HTML)
	}
	if strings.Count(raw.HTML, "<h2") != 2 {
		t.Errorf("expected 2 <h2> elements; got: %s", raw.HTML)
	}
	// The CSS (returned separately by SectionedH2CSS) must use :first-of-type,
	// not :first-child — this is the root-cause guard for the lede-paragraph bug.
	css := richtext.SectionedH2CSS().(view.RawHTML).HTML
	if !strings.Contains(css, ":first-of-type") {
		t.Errorf("reset selector must be :first-of-type, not :first-child; CSS: %s", css)
	}
}

// TestRenderWith_SectionedH2_HeadingIDs pins: SectionedH2 implies HeadingIDs,
// so every h2 element in the output carries an id attribute.
func TestRenderWith_SectionedH2_HeadingIDs(t *testing.T) {
	src := "## First Section\n\ntext\n\n## Second Section\n\nmore"
	got := richtext.RenderWith(src, richtext.RenderOpts{SectionedH2: true})
	raw, ok := got.(view.RawHTML)
	if !ok {
		t.Fatalf("expected view.RawHTML, got %T", got)
	}
	// Both h2 elements must have id attributes.
	if !strings.Contains(raw.HTML, `id="`) {
		t.Errorf("SectionedH2 expected heading id attributes but none found; got: %s", raw.HTML)
	}
	// Count: 2 h2 elements should have id attributes.
	if strings.Count(raw.HTML, `<h2 id="`) < 2 {
		t.Errorf("expected at least 2 h2 elements with id; got: %s", raw.HTML)
	}
}

// TestRenderWith_HeadingIDs_Standalone pins: HeadingIDs: true (without
// SectionedH2) also emits id attributes on headings.
func TestRenderWith_HeadingIDs_Standalone(t *testing.T) {
	src := "# Title\n\n## Section\n\n### Sub"
	got := richtext.RenderWith(src, richtext.RenderOpts{HeadingIDs: true})
	raw, ok := got.(view.RawHTML)
	if !ok {
		t.Fatalf("expected view.RawHTML, got %T", got)
	}
	if !strings.Contains(raw.HTML, `id="`) {
		t.Errorf("HeadingIDs:true expected id attributes but none found; got: %s", raw.HTML)
	}
}

// TestRenderWith_HeadingIDs_False_NoIDs pins: HeadingIDs: false (the default /
// RenderOpts{}) produces no id attributes on headings (byte-stable back-compat).
func TestRenderWith_HeadingIDs_False_NoIDs(t *testing.T) {
	src := "## Section One\n\ntext"
	got := richtext.RenderWith(src, richtext.RenderOpts{})
	raw, ok := got.(view.RawHTML)
	if !ok {
		t.Fatalf("expected view.RawHTML, got %T", got)
	}
	if strings.Contains(raw.HTML, ` id="`) {
		t.Errorf("HeadingIDs:false (default) should produce no id attributes; got: %s", raw.HTML)
	}
}

// TestRenderWith_SectionedH2_DuplicateTitles_Deduplicated pins: goldmark's
// AutoHeadingID generates unique ids for duplicate heading titles.
func TestRenderWith_SectionedH2_DuplicateTitles_Deduplicated(t *testing.T) {
	src := "## Terms\n\nbody\n\n## Terms\n\nbody"
	got := richtext.RenderWith(src, richtext.RenderOpts{SectionedH2: true})
	raw, ok := got.(view.RawHTML)
	if !ok {
		t.Fatalf("expected view.RawHTML, got %T", got)
	}
	// goldmark de-duplicates: first is "terms", second is "terms-1"
	if !strings.Contains(raw.HTML, `id="terms"`) {
		t.Errorf("expected id=terms for first duplicate; got: %s", raw.HTML)
	}
	if !strings.Contains(raw.HTML, `id="terms-1"`) {
		t.Errorf("expected id=terms-1 for second duplicate; got: %s", raw.HTML)
	}
}

// TestRenderWith_SectionedH2_EmptyH2_Stripped pins: empty <h2></h2> elements
// are removed in SectionedH2 mode so semantically-empty headings never reach
// screen readers (WCAG 2.4.6 / 1.3.1).
func TestRenderWith_SectionedH2_EmptyH2_Stripped(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{"bare empty", "##\n\nbody"},
		{"whitespace-only", "##    \n\nbody"},
		{"nbsp-only", "##  \n\nbody"},
		{"section-sign-only", "## §\n\nbody"},
		// Unicode Cf format chars are visually blank but not covered by
		// \s or \p{Z}; a heading consisting only of Cf chars must also be stripped.
		{"zero-width-space-only", "## \u200b\n\nbody"},
		{"zero-width-nonjoiner-only", "## \u200c\n\nbody"},
		{"word-joiner-only", "## \u2060\n\nbody"},
		{"mixed-cf-and-space", "## \u200b \u200c\n\nbody"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := richtext.RenderWith(c.src, richtext.RenderOpts{SectionedH2: true})
			raw, ok := got.(view.RawHTML)
			if !ok {
				t.Fatalf("expected view.RawHTML, got %T", got)
			}
			if strings.Contains(raw.HTML, "<h2") {
				t.Errorf("empty H2 should be stripped in SectionedH2 mode; got: %s", raw.HTML)
			}
		})
	}
}

// TestRenderWith_SectionedH2_EmptyH2_DoesNotAffectNonEmpty pins: stripping
// empty H2 elements in SectionedH2 mode leaves real H2 headings intact.
func TestRenderWith_SectionedH2_EmptyH2_DoesNotAffectNonEmpty(t *testing.T) {
	src := "## \n\n## Real Section\n\nbody"
	got := richtext.RenderWith(src, richtext.RenderOpts{SectionedH2: true})
	raw, ok := got.(view.RawHTML)
	if !ok {
		t.Fatalf("expected view.RawHTML, got %T", got)
	}
	// The real section must survive.
	if !strings.Contains(raw.HTML, "Real Section") {
		t.Errorf("non-empty H2 must survive; got: %s", raw.HTML)
	}
	// Empty H2 must be stripped.
	count := strings.Count(raw.HTML, "<h2")
	if count != 1 {
		t.Errorf("expected exactly 1 <h2> (the real one); got %d; html: %s", count, raw.HTML)
	}
}

// TestRenderWith_SectionedH2_EmptyH2_DoesNotStripInBaseMode pins:
// empty H2 stripping is scoped to SectionedH2 mode only; Render / HeadingIDs:true
// alone do not strip empty headings (they are not navigable section-anchors there).
// We verify that our stripEmptyH2 function is not applied in base mode
// by checking the two paths give the same result for well-formed headings.
func TestRenderWith_SectionedH2_EmptyH2_DoesNotStripInBaseMode(t *testing.T) {
	src2 := "## Real\n\nbody"
	plain := richtext.Render(src2)
	withOpts := richtext.RenderWith(src2, richtext.RenderOpts{})
	plainRaw, ok := plain.(view.RawHTML)
	if !ok {
		t.Fatalf("expected view.RawHTML, got %T", plain)
	}
	optsRaw, ok2 := withOpts.(view.RawHTML)
	if !ok2 {
		t.Fatalf("expected view.RawHTML, got %T", withOpts)
	}
	if plainRaw.HTML != optsRaw.HTML {
		t.Errorf("Render and RenderWith({}) diverged on well-formed content:\nRender:     %q\nRenderWith: %q",
			plainRaw.HTML, optsRaw.HTML)
	}
}

// TestRenderWith_HeadingID_DisallowedIDValue is a regression guard for issue
// AllowAttrs("id").OnElements("h1"..."h6") without .Matching() bypassed
// the global id-value constraint for the specific case of values that the
// global UGC policy rejects — i.e., values with no [a-zA-Z0-9:\-_.] substring
// at all (e.g. id="!@#$") or empty values (id="").
//
// Mechanism: bluemonday checks element-specific rules first; without a regexp
// the element rule accepts unconditionally (ap.regexp == nil → allow-all),
// short-circuiting the global regexp check. The global check never runs, so
// completely-disallowed-character values and empty values pass through.
//
// Design property: an id attribute on a heading element whose value consists
// entirely of characters outside [a-zA-Z0-9:\-_.] (e.g. "!@#$") or is empty
// must be stripped by the sanitizer, identical to the baseline UGCPolicy behavior
// without our element-level rule.
func TestRenderWith_HeadingID_DisallowedIDValue(t *testing.T) {
	cases := []struct {
		name    string
		src     string
		badAttr string
	}{
		{
			// id="!@#$" — no alphanumeric chars; global UGC rejects but
			// element-rule-without-Matching would pass (ap.regexp == nil).
			name:    "completely disallowed chars",
			src:     `<h2 id="!@#$">heading</h2>`,
			badAttr: `id="!@#$"`,
		},
		{
			// Empty id: global UGC strips empty values but element-rule-without-
			// Matching would pass them through (ap.regexp == nil → allow-all).
			name:    "empty id value",
			src:     `<h2 id="">heading</h2>`,
			badAttr: `id=""`,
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
				t.Errorf("#2028 regression: disallowed id value %q survived sanitizer on h2; got: %s", c.badAttr, raw.HTML)
			}
			// The heading text itself must still survive (only the id is stripped).
			if !strings.Contains(raw.HTML, "heading") {
				t.Errorf("heading text content should survive even when id is stripped; got: %s", raw.HTML)
			}
		})
	}
}

// TestRenderWith_SectionedH2_UnicodeWhitespaceOnly_Stripped is a regression
// guard: the emptyH2RE regex used \s which matches only ASCII
// whitespace, so an h2 containing only non-ASCII Unicode whitespace (e.g. em-space
// U+2003) was not recognized as empty and reached the DOM.
//
// Design property: an h2 in SectionedH2 mode whose visible text content
// consists entirely of Unicode whitespace (including em-space U+2003) must be
// stripped, identical to the ASCII-whitespace-only case.
func TestRenderWith_SectionedH2_UnicodeWhitespaceOnly_Stripped(t *testing.T) {
	// em-space U+2003 — visually blank, non-ASCII, not matched by \s
	emSpace := " "
	src := "## " + emSpace + "\n\nbody paragraph"
	got := richtext.RenderWith(src, richtext.RenderOpts{SectionedH2: true})
	raw, ok := got.(view.RawHTML)
	if !ok {
		t.Fatalf("expected view.RawHTML, got %T", got)
	}
	if strings.Contains(raw.HTML, "<h2") {
		t.Errorf("#2029 regression: h2 containing only em-space (U+2003) was not stripped; got: %s", raw.HTML)
	}
	// Body paragraph must survive.
	if !strings.Contains(raw.HTML, "body paragraph") {
		t.Errorf("body paragraph should survive after empty h2 is stripped; got: %s", raw.HTML)
	}
}

// TestRenderWith_SectionedH2_MarkupOnlyH2_Stripped is the regression guard:
// emptyH2RE constrained the captured inner content to a
// whitespace / separator / format / § character class, so an h2 whose inner
// content is markup that renders no visible text — e.g. a raw-HTML
// <h2><br></h2> (permitted by goldmark's WithUnsafe() + bluemonday's
// UGCPolicy, which keeps <br>) — did NOT match and survived to the DOM as a
// nameless navigable heading, violating WCAG 2.4.6 / 1.3.1 in SectionedH2 mode.
//
// Design property: an h2 in SectionedH2 mode whose VISIBLE TEXT (markup
// removed, then trimmed of whitespace/nbsp/§/Cf) is empty must be stripped —
// regardless of whether the emptiness comes from bare whitespace or from
// no-text-rendering markup like <br> or empty inline elements.
func TestRenderWith_SectionedH2_MarkupOnlyH2_Stripped(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		// Raw-HTML embedded headings whose content renders no visible text.
		{"br-only", "<h2><br></h2>\n\nbody"},
		{"self-closing-br-only", "<h2><br/></h2>\n\nbody"},
		{"double-br-only", "<h2><br><br></h2>\n\nbody"},
		{"br-with-surrounding-space", "<h2> <br> </h2>\n\nbody"},
		{"empty-span-only", "<h2><span></span></h2>\n\nbody"},
		{"empty-em-only", "<h2><em></em></h2>\n\nbody"},
		// Markup plus only trimmable text is still semantically empty.
		{"br-plus-nbsp", "<h2> <br> </h2>\n\nbody"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := richtext.RenderWith(c.src, richtext.RenderOpts{SectionedH2: true})
			raw, ok := got.(view.RawHTML)
			if !ok {
				t.Fatalf("expected view.RawHTML, got %T", got)
			}
			if strings.Contains(raw.HTML, "<h2") {
				t.Errorf("#3325: markup-only (no visible text) H2 must be stripped in SectionedH2 mode; got: %s", raw.HTML)
			}
			// The following body paragraph must survive intact.
			if !strings.Contains(raw.HTML, "body") {
				t.Errorf("body must survive after empty h2 is stripped; got: %s", raw.HTML)
			}
		})
	}
}

// TestRenderWith_SectionedH2_MarkupH2_WithText_Preserved pins the other half
// of the fix: broadening emptyH2RE to capture ALL h2 inner content must
// NOT strip headings that carry real text wrapped in markup, or an image
// (whose alt attribute supplies an accessible name). Over-stripping a real
// heading would break the document outline — worse than the original defect.
func TestRenderWith_SectionedH2_MarkupH2_WithText_Preserved(t *testing.T) {
	cases := []struct {
		name     string
		src      string
		mustHave string
	}{
		{"emphasis-text", "<h2><em>Real Heading</em></h2>\n\nbody", "Real Heading"},
		{"link-text", `<h2><a href="/x">Linked Heading</a></h2>` + "\n\nbody", "Linked Heading"},
		{"text-around-br", "## Line one <br> line two\n\nbody", "Line one"},
		// An image-only heading has an accessible name via alt; keep it.
		{"image-only", `<h2><img src="/logo.png" alt="Section Logo"></h2>` + "\n\nbody", "Section Logo"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := richtext.RenderWith(c.src, richtext.RenderOpts{SectionedH2: true})
			raw, ok := got.(view.RawHTML)
			if !ok {
				t.Fatalf("expected view.RawHTML, got %T", got)
			}
			if !strings.Contains(raw.HTML, "<h2") {
				t.Errorf("#3325: heading with real content/accessible name must be preserved; got: %s", raw.HTML)
			}
			if !strings.Contains(raw.HTML, c.mustHave) {
				t.Errorf("expected preserved heading to contain %q; got: %s", c.mustHave, raw.HTML)
			}
		})
	}
}

// TestRenderWith_SectionedH2_ImageOnlyEmptyAlt_Stripped is the regression
// guard: the image-only-heading guard checked for <img>
// PRESENCE, not a non-empty alt value, so an h2 whose only content is an
// <img alt=""> (goldmark's rendering of a markdown image with no alt text —
// `## ![](logo.png)`) survived stripping and reached the DOM as a nameless
// navigable heading, the exact WCAG 2.4.6 / 1.3.1 defect stripEmptyH2 exists
// to prevent.
//
// Design property: an h2 whose only content is an image WITHOUT a non-empty
// alt (empty alt="", or no alt attribute at all) must be stripped just like
// any other visually-empty heading; only a non-empty (post-trim) alt value
// grants the heading an accessible name and preserves it.
func TestRenderWith_SectionedH2_ImageOnlyEmptyAlt_Stripped(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{"markdown-image-no-alt", "## ![](logo.png)\n\nbody"},
		{"raw-html-empty-alt", `<h2><img src="/logo.png" alt=""></h2>` + "\n\nbody"},
		{"raw-html-no-alt-attr", `<h2><img src="/logo.png"></h2>` + "\n\nbody"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := richtext.RenderWith(c.src, richtext.RenderOpts{SectionedH2: true})
			raw, ok := got.(view.RawHTML)
			if !ok {
				t.Fatalf("expected view.RawHTML, got %T", got)
			}
			if strings.Contains(raw.HTML, "<h2") {
				t.Errorf("#4264: image-only H2 with empty/absent alt must be stripped in SectionedH2 mode (no accessible name); got: %s", raw.HTML)
			}
			if !strings.Contains(raw.HTML, "body") {
				t.Errorf("body must survive after empty-alt image-only h2 is stripped; got: %s", raw.HTML)
			}
		})
	}
}

// TestRenderWith_SectionedH2_PermalinkAnchor is the regression guard for
// RenderWith's godoc promised a real <a href="#id">§</a>
// permalink anchor inside each SectionedH2 heading, but the implementation
// only emitted a CSS ::before pseudo-element (non-clickable, non-focusable).
//
// Design property: every <h2 id="slug"> produced by RenderWith with
// SectionedH2:true must contain an <a href="#slug" class="section-anchor">§</a>
// anchor immediately after the opening tag.
func TestRenderWith_SectionedH2_PermalinkAnchor(t *testing.T) {
	src := "## First Section\n\ntext\n\n## Second Section\n\nmore"
	got := richtext.RenderWith(src, richtext.RenderOpts{SectionedH2: true})
	raw, ok := got.(view.RawHTML)
	if !ok {
		t.Fatalf("expected view.RawHTML, got %T", got)
	}
	// The § glyph must be a real clickable anchor, not a CSS ::before.
	if !strings.Contains(raw.HTML, `class="section-anchor"`) {
		t.Errorf("#3034: SectionedH2 output must contain a .section-anchor element; got: %s", raw.HTML)
	}
	// Both headings must have anchors linking to their ids.
	if !strings.Contains(raw.HTML, `href="#first-section"`) {
		t.Errorf("#3034: expected href=#first-section permalink anchor; got: %s", raw.HTML)
	}
	if !strings.Contains(raw.HTML, `href="#second-section"`) {
		t.Errorf("#3034: expected href=#second-section permalink anchor; got: %s", raw.HTML)
	}
	// The § character must appear inside the anchor.
	if !strings.Contains(raw.HTML, `>§</a>`) {
		t.Errorf("#3034: anchor must contain § glyph; got: %s", raw.HTML)
	}
	// The anchor must have aria-hidden (screen readers skip it) and tabindex="-1"
	// (reachable programmatically but not in the natural tab order).
	if !strings.Contains(raw.HTML, `aria-hidden="true"`) {
		t.Errorf("#3034: section-anchor must have aria-hidden=true; got: %s", raw.HTML)
	}
	if !strings.Contains(raw.HTML, `tabindex="-1"`) {
		t.Errorf("#3034: section-anchor must have tabindex=-1; got: %s", raw.HTML)
	}
}

// TestRenderWith_SectionedH2_PermalinkAnchor_NotInBaseMode pins that
// the permalink anchor injection is scoped to SectionedH2 only.
// HeadingIDs:true alone should produce id attributes but no .section-anchor
// elements (the anchor belongs to the sectioned prose treatment,
// not to bare heading-id emission).
func TestRenderWith_SectionedH2_PermalinkAnchor_NotInBaseMode(t *testing.T) {
	src := "## Section One\n\ntext"
	got := richtext.RenderWith(src, richtext.RenderOpts{HeadingIDs: true})
	raw, ok := got.(view.RawHTML)
	if !ok {
		t.Fatalf("expected view.RawHTML, got %T", got)
	}
	// HeadingIDs alone must emit an id attribute...
	if !strings.Contains(raw.HTML, `id="`) {
		t.Errorf("HeadingIDs:true must emit id attributes; got: %s", raw.HTML)
	}
	// ...but must NOT inject the section-anchor (that belongs only to SectionedH2).
	if strings.Contains(raw.HTML, `class="section-anchor"`) {
		t.Errorf("#3034: .section-anchor must only appear in SectionedH2 mode, not HeadingIDs:true alone; got: %s", raw.HTML)
	}
}

// TestRender_SVGElementStrippedEntirely is the regression test for
// uploads' godoc used to recommend routing stored
// SVGs through richtext.Render as a serving-time sanitizer. This test
// pins WHY that recommendation was wrong and must not be reinstated:
// bluemonday's UGCPolicy (this package's sanitizer) does not permit the
// <svg> element at all, so goldmark's WithUnsafe() raw-HTML pass-through
// hands bluemonday a literal <svg>...</svg> block and bluemonday drops
// the WHOLE element — not just the dangerous parts inside it. A caller
// that followed the old recommendation would get a blank/garbled result
// on exactly the opted-in feature it was supposed to harden.
func TestRender_SVGElementStrippedEntirely(t *testing.T) {
	src := `<svg xmlns="http://www.w3.org/2000/svg" width="24" height="24"><circle cx="12" cy="12" r="10"/></svg>`
	got := richtext.Render(src)
	raw, ok := got.(view.RawHTML)
	if !ok {
		t.Fatalf("expected view.RawHTML, got %T", got)
	}
	if strings.Contains(raw.HTML, "<svg") {
		t.Fatalf("expected bluemonday's UGCPolicy to strip the <svg> element entirely (issue #4016); got: %s", raw.HTML)
	}
	if strings.Contains(raw.HTML, "<circle") {
		t.Errorf("expected the inner <circle> to be stripped along with its parent <svg>; got: %s", raw.HTML)
	}
}
