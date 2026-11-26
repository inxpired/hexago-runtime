// Package richtext converts user-authored Markdown source into a
// safe-to-render view.Node.
//
// Pipeline: goldmark (CommonMark + GFM tables/strikethrough/autolink +
// Footnote + GitHub-flavored hard line breaks + raw-HTML pass-through)
// → bluemonday's UGCPolicy (sanitizes the resulting HTML, allows the
// typical user-content tag set, rejects scripts / iframes / on-event
// handlers / unsafe URL schemes) → view.RawHTML.
//
// Inputs are operator-authored (the Markdown editor is admin-gated).
// Bluemonday is the second line of defense: even if an admin pastes
// raw HTML directly into the Markdown source, the sanitizer strips
// anything that could XSS a public visitor.
//
// Why both: goldmark on its own is a parser, not a sanitizer; the
// `WithUnsafe()` renderer option lets embedded HTML through verbatim
// (a feature operators often want for the rare cases Markdown can't
// express — `<details>`, `<sub>`, `<kbd>`, etc.). The sanitizer is
// what makes that safe.
//
// What the package commits to (type-stable across releases): the
// Render function signature and the RawHTML output shape. The exact
// HTML bytes for a given input may shift across goldmark / bluemonday
// upgrades — pin those in your project's golden tests if byte-stable
// output matters to you.
package richtext

import (
	"bytes"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"unicode"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/microcosm-cc/bluemonday"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
	gmparser "github.com/yuin/goldmark/parser"
	gmHTML "github.com/yuin/goldmark/renderer/html"
)

// headingIDRe mirrors the id-value constraint from bluemonday's
// AllowStandardAttributes (helpers.go: [a-zA-Z0-9:\-_.]+) but uses a
// fully-anchored form. AllowStandardAttributes applies the pattern via
// an unanchored MatchString, which admits values like "bad id" because
// the substring "bad" matches. Anchoring tightens the element-level
// rule: the entire value must consist of safe identifier characters so
// that id values with spaces or other disallowed characters are stripped
// rather than passed through (issue #2028).
//
// Goldmark's AutoHeadingID always produces URL-safe slugs (lowercase
// alphanumeric + hyphens), so legitimate heading ids always satisfy
// this pattern.
var headingIDRe = regexp.MustCompile(`^[a-zA-Z0-9\:\-_\.]+$`)

// headingIDStripRE matches an id="..." attribute in the opening tag of
// an h1–h6 element. Bluemonday's AllowStandardAttributes registers a
// GLOBAL id allowlist with an unanchored regexp; element-level rules
// with Matching() do not prevent the global rule from passing unsafe
// values through when the element-level rule rejects them. This regexp
// is used in a post-sanitization pass (sanitizeHeadingIDs) to strip id
// attributes whose values contain characters outside the safe set
// (issue #2288).
var headingIDStripRE = regexp.MustCompile(`(<h[1-6](?:\s+[^>]*)?) id="([^"]*)"`)

// loadingRe constrains the img loading attribute to the two HTML-spec
// values. Without a Matching constraint any string passes through the
// sanitizer (issue #2245).
var loadingRe = regexp.MustCompile(`^(lazy|eager)$`)

// targetRe constrains the anchor target attribute to the only value
// legitimate for operator-authored Markdown: _blank (open in a new tab).
// Other values (_self, _parent, _top, frame names) serve no legitimate
// content purpose and may be abused for clickjacking / framebusting
// (issue #2244).
var targetRe = regexp.MustCompile(`^_blank$`)

// inputRE matches any self-closing <input …> element in the sanitized
// output. It is used by stripNonDisabledInputs to remove any <input>
// elements that do not carry the disabled attribute — i.e., any
// interactive form input that should not appear in operator-authored
// Markdown (issue #2243).
var inputRE = regexp.MustCompile(`<input\b[^>]*>`)

// sectionAnchorRE matches an opening <h2> tag with an id attribute so
// that injectSectionAnchors can inject a real <a href="#id">§</a>
// permalink anchor inside each heading. The capture groups are:
//
//	[1] the full opening tag including any trailing attributes before id,
//	    the id attribute itself, and any attributes after it — e.g.
//	    `<h2 id="first-section">`
//	[2] the id value — e.g. `first-section`
//
// Only headings with an id are eligible; headings without an id (produced
// when HeadingIDs is false) are left untouched.
//
// This is only used in the SectionedH2 render path (issue #3034).
var sectionAnchorRE = regexp.MustCompile(`(<h2\b[^>]*\bid="([^"]+)"[^>]*>)`)

var (
	mdOnce sync.Once
	md     goldmark.Markdown

	mdIDOnce sync.Once
	mdID     goldmark.Markdown

	sanitizerOnce sync.Once
	sanitizer     *bluemonday.Policy
)

// parser returns the package-singleton goldmark.Markdown configured
// with GFM + Footnote extensions, hard line breaks, and the
// `WithUnsafe()` raw-HTML pass-through. The sanitizer downstream is
// the safety net.
func parser() goldmark.Markdown {
	mdOnce.Do(func() {
		md = goldmark.New(
			goldmark.WithExtensions(
				extension.GFM,
				extension.Footnote,
			),
			goldmark.WithRendererOptions(
				gmHTML.WithHardWraps(),
				gmHTML.WithUnsafe(),
			),
		)
	})
	return md
}

// parserWithIDs returns the package-singleton goldmark.Markdown configured
// identically to parser() but with parser.WithAutoHeadingID() enabled so
// every rendered heading carries a deterministic, de-duplicated id attribute
// (GitHub-style slug). Used when RenderOpts.HeadingIDs is true (implied by
// RenderOpts.SectionedH2 since that mode exists specifically for navigable
// sectioned content with in-page TOC / § anchor links).
func parserWithIDs() goldmark.Markdown {
	mdIDOnce.Do(func() {
		mdID = goldmark.New(
			goldmark.WithExtensions(
				extension.GFM,
				extension.Footnote,
			),
			goldmark.WithParserOptions(
				gmparser.WithAutoHeadingID(),
			),
			goldmark.WithRendererOptions(
				gmHTML.WithHardWraps(),
				gmHTML.WithUnsafe(),
			),
		)
	})
	return mdID
}

// policy returns the package-singleton bluemonday.Policy used to
// sanitize the rendered HTML. Built on UGCPolicy with the following
// additive allowances and constraints:
//
//   - `loading` on `<img>`: constrained to "lazy" or "eager" (the two
//     HTML-spec values). Without Matching any value passed through,
//     including non-spec strings (issue #2245).
//
//   - `target` on `<a>`: constrained to "_blank". Without Matching any
//     value passed through (issue #2244); other target values (_self,
//     _parent, _top, frame names) serve no legitimate content purpose
//     and can be used for clickjacking / framebusting.
//
//   - `rel` on `<a>`: uses SpaceSeparatedTokens so that multi-token
//     values like "noopener noreferrer" are validated properly (issue #2244).
//
//   - `id` on h1–h6: constrained to headingIDRe so AutoHeadingID output
//     (RenderOpts.HeadingIDs / SectionedH2) survives sanitization and
//     id values with spaces or other disallowed chars are stripped.
//     NOTE: bluemonday's global id rule (from AllowStandardAttributes) is
//     unanchored and passes values with spaces; the element-level rule here
//     alone is not sufficient — the post-sanitization sanitizeHeadingIDs pass
//     handles the residual cases (issue #2028, #2288).
//
//   - `<input type="checkbox" disabled [checked]>`: goldmark's GFM
//     TaskList extension renders task-list items as disabled checkboxes.
//     UGCPolicy strips <input> entirely; we allow the constrained read-only
//     shape (type=checkbox, disabled required, checked optional) so task-list
//     checkboxes survive sanitization (issue #2243).
//
//   - `kbd`, `sub`, `sup`, `details`, `summary`, `mark`: inline semantic
//     tags admins commonly want for blog content; none carry script-execution
//     semantics.
func policy() *bluemonday.Policy {
	sanitizerOnce.Do(func() {
		p := bluemonday.UGCPolicy()
		// img loading: constrain to the two HTML-spec values (issue #2245).
		p.AllowAttrs("loading").Matching(loadingRe).OnElements("img")
		// a target: constrain to _blank only (issue #2244).
		p.AllowAttrs("target").Matching(targetRe).OnElements("a")
		// a rel: use SpaceSeparatedTokens for proper multi-token validation (issue #2244).
		p.AllowAttrs("rel").Matching(bluemonday.SpaceSeparatedTokens).OnElements("a")
		// Allow id on heading elements so AutoHeadingID-generated anchors
		// survive sanitization (issue #1070). id values must match the same
		// [a-zA-Z0-9:\-_.] constraint that AllowStandardAttributes applies
		// globally — without .Matching() the element-level rule bypasses the
		// global constraint and admits any id value (issue #2028).
		// NOTE: the global unanchored id rule (from AllowStandardAttributes)
		// can still pass id values with spaces; sanitizeHeadingIDs handles
		// the residual gap (issue #2288).
		p.AllowAttrs("id").Matching(headingIDRe).OnElements("h1", "h2", "h3", "h4", "h5", "h6")
		// GFM task-list checkboxes: allow the read-only disabled checkbox
		// shape that goldmark's TaskList extension emits (issue #2243).
		// Constraints: type must be "checkbox", disabled is required (the
		// element is read-only), checked is optional (checked items).
		// No other input types or non-disabled checkboxes are permitted.
		p.AllowElements("input")
		p.AllowAttrs("type").Matching(regexp.MustCompile(`^checkbox$`)).OnElements("input")
		p.AllowAttrs("disabled").Matching(regexp.MustCompile(`^(|disabled)$`)).OnElements("input")
		p.AllowAttrs("checked").Matching(regexp.MustCompile(`^(|checked)$`)).OnElements("input")
		// UGCPolicy is conservative on inline semantic tags admins
		// commonly want for blog content; whitelist the safe shapes
		// (no attributes — just the element wrapper). Adding these
		// tags does NOT introduce new XSS vectors because none of
		// them carry script-execution semantics.
		p.AllowElements("kbd", "sub", "sup", "details", "summary", "mark")
		sanitizer = p
	})
	return sanitizer
}

// sanitizeHeadingIDs is a post-sanitization pass that strips id attributes
// on h1–h6 elements whose values contain characters outside the safe set
// [a-zA-Z0-9:\-_.]. bluemonday's AllowStandardAttributes registers a global
// id allowlist with an unanchored regexp; element-level rules with Matching()
// do not prevent the global rule from passing through values the element-level
// rule rejects (the global check runs as a fallback). This function removes
// the residual unsafe ids after bluemonday has done its pass (issue #2288).
//
// Only heading elements are affected — non-heading id attributes are left as
// bluemonday decided (the global unanchored rule applies to them normally, which
// is the pre-existing behavior).
func sanitizeHeadingIDs(html string) string {
	return headingIDStripRE.ReplaceAllStringFunc(html, func(m string) string {
		sub := headingIDStripRE.FindStringSubmatch(m)
		if len(sub) < 3 {
			return m
		}
		idVal := sub[2]
		if headingIDRe.MatchString(idVal) {
			return m // safe — keep as-is
		}
		// Unsafe id: remove the ` id="..."` substring from the match.
		idAttr := ` id="` + idVal + `"`
		// m is guaranteed to contain exactly one occurrence of idAttr
		// (the regexp matched it); replace the first occurrence.
		for i := 0; i+len(idAttr) <= len(m); i++ {
			if m[i:i+len(idAttr)] == idAttr {
				return m[:i] + m[i+len(idAttr):]
			}
		}
		return m
	})
}

// checkboxInputRE matches the exact shape goldmark's GFM TaskList extension
// emits for a task-list checkbox: an <input> element carrying the attribute
// type="checkbox". Both type="checkbox" AND a disabled attribute must be
// present for the element to be kept; a typeless disabled <input> would
// otherwise survive and HTML5 defaults it to type=text — a visible disabled
// text box injected into prose (issue #2692).
//
// The pattern is case-insensitive on attribute values to tolerate edge-case
// HTML (though goldmark always emits lowercase). Note: \b after `"` is not
// used because `"` is not a word character; \b before `type` provides the
// word-boundary guard at the attribute name start.
var checkboxInputRE = regexp.MustCompile(`(?i)\btype="checkbox"`)

// stripNonDisabledInputs removes any <input> elements that do not carry
// BOTH the disabled attribute AND type="checkbox". Goldmark's GFM task-list
// extension emits only read-only disabled checkboxes
// (`<input disabled="" type="checkbox">`); any other <input> — including a
// non-disabled checkbox, or a disabled input without type="checkbox" (which
// HTML5 defaults to type=text, producing a visible disabled text box in
// prose) — must not appear in operator-authored Markdown. bluemonday allows
// the element once AllowElements("input") is called; we cannot express
// "required attribute combination" in bluemonday's policy model, so this
// post-sanitization pass enforces the constraint (issue #2243, #2692).
func stripNonDisabledInputs(html string) string {
	return inputRE.ReplaceAllStringFunc(html, func(m string) string {
		// bluemonday normalises attribute names to lowercase and always
		// quotes values; a disabled attribute always appears as ` disabled`
		// (space before) since attributes are space-separated. We accept
		// both ` disabled` (attribute with no value) and ` disabled="` (with
		// value) to handle both the empty-value and boolean forms.
		//
		// BOTH conditions must hold:
		//   1. The element carries a disabled attribute (read-only).
		//   2. The element is explicitly type="checkbox" (issue #2692:
		//      a typeless disabled <input> defaults to type=text → visible
		//      disabled text box in prose).
		hasDisabled := strings.Contains(m, " disabled")
		hasCheckboxType := checkboxInputRE.MatchString(m)
		if hasDisabled && hasCheckboxType {
			return m // read-only checkbox — keep
		}
		return "" // interactive or non-checkbox input — strip
	})
}

// injectSectionAnchors rewrites every <h2 id="slug"> opening tag in the
// HTML by prepending a real <a href="#slug" class="section-anchor"
// aria-hidden="true" tabindex="-1">§</a> anchor immediately after the
// opening tag. The anchor makes the § glyph clickable and keyboard-
// focusable, fulfilling the permalink contract stated in RenderWith's
// godoc (issue #3034).
//
// aria-hidden="true" prevents screen readers from announcing "section
// sign" on every heading. tabindex="-1" keeps the anchor in the DOM
// (and therefore reachable via programmatic focus / URL fragment) without
// adding an extra tab stop that sighted keyboard users must traverse.
//
// Only h2 elements with an id attribute are modified; h2 elements
// without an id and all other heading levels are left untouched. This
// function is only called in the SectionedH2 render path.
func injectSectionAnchors(html string) string {
	return sectionAnchorRE.ReplaceAllStringFunc(html, func(m string) string {
		sub := sectionAnchorRE.FindStringSubmatch(m)
		if len(sub) < 3 {
			return m
		}
		openTag := sub[1]
		id := sub[2]
		anchor := `<a href="#` + id + `" class="section-anchor" aria-hidden="true" tabindex="-1">§</a>`
		return openTag + anchor
	})
}

// Render converts the Markdown source `src` into a view.Node holding
// the sanitized HTML. The returned node is always a view.RawHTML,
// except when the parser fails — in which case it returns a flash
// error Section instead of leaking the raw bytes (which might contain
// HTML the operator inadvertently typed) into the output.
//
// Empty input returns an empty RawHTML — the renderer emits nothing
// for it.
//
// Goroutine-safe; the package singletons are initialized once via
// sync.Once.
func Render(src string) view.Node {
	return RenderWith(src, RenderOpts{})
}

// RenderOpts controls opt-in rendering behaviors for RenderWith.
// The zero value is identical to calling Render — no opt-in features
// are active.
type RenderOpts struct {
	// SectionedH2, when true, wraps the rendered HTML in a
	// <div class="prose-sectioned"> element and activates the § permalink
	// anchor + hairline-divider treatment for every ## H2 heading:
	//
	//   - Each <h2 id="slug"> receives a real <a href="#slug"
	//     class="section-anchor" aria-hidden="true" tabindex="-1">§</a>
	//     anchor injected immediately after the opening tag, making the §
	//     glyph clickable and keyboard-focusable (issue #3034).
	//   - The companion CSS from SectionedH2CSS() styles the anchor and
	//     adds the hairline border-top divider between sections.
	//
	// The first H2 in the body is reset (no top rule, no extra spacing)
	// so the section treatment only appears between sections, never at
	// the very top of the content. This uses h2:first-of-type so a
	// leading prose lede paragraph before the first ## heading does not
	// prevent the reset from matching (closes issue #1067).
	//
	// Empty or whitespace-only H2 headings are stripped from the output
	// when SectionedH2 is true, preventing semantically-empty section
	// markers from reaching screen readers (closes issue #1072, WCAG
	// 2.4.6 / 1.3.1).
	//
	// SectionedH2 implies HeadingIDs: true — headings in sectioned
	// long-form content must carry id attributes so in-page TOC links
	// (e.g. editorialtoc) and § permalink anchors resolve correctly
	// (closes issue #1070).
	//
	// Caller responsibility: include SectionedH2CSS() (or equivalent
	// CSS) in the page head before the content renders.
	SectionedH2 bool

	// HeadingIDs, when true, enables goldmark's AutoHeadingID parser
	// option so every rendered heading carries a deterministic,
	// de-duplicated id attribute (GitHub-style slug: lowercase,
	// non-alphanumeric → hyphen, duplicate titles get -1 / -2 suffix).
	//
	// The id attributes survive the bluemonday sanitizer — the policy
	// explicitly allows id on h1–h6 elements (issue #1070).
	//
	// Implied by SectionedH2: true. Callers that want heading ids
	// without the section wrapper can set HeadingIDs: true alone.
	//
	// Pass RenderOpts{} or leave HeadingIDs false for byte-stable
	// back-compat output identical to Render.
	HeadingIDs bool
}

// RenderWith is the opt-in entry point for RenderOpts-controlled
// rendering. Pass RenderOpts{} (or call Render) for byte-stable
// back-compat output.
//
// When opts.SectionedH2 is true the sanitized HTML is wrapped in a
// <div class="prose-sectioned"> element, activating the § glyph +
// hairline-divider treatment defined by SectionedH2CSS. SectionedH2
// implies HeadingIDs: true and strips empty/whitespace-only H2 headings.
// Each H2 heading with an id receives a real <a href="#id"
// class="section-anchor" aria-hidden="true" tabindex="-1">§</a>
// permalink anchor injected immediately after the opening tag, making
// the § glyph clickable (issue #3034). The companion CSS from
// SectionedH2CSS() styles the anchor; callers that supply their own CSS
// should target `.section-anchor`.
//
// When opts.HeadingIDs is true (or implied by SectionedH2) goldmark's
// AutoHeadingID is used so every heading carries a stable id attribute
// (GitHub-style slug).
//
// All other semantics — empty-input shortcut, parser-error flash, XSS
// sanitization — are identical to Render.
//
// Goroutine-safe.
func RenderWith(src string, opts RenderOpts) view.Node {
	if src == "" {
		return view.RawHTML{}
	}

	// SectionedH2 implies HeadingIDs: heading ids are required for
	// TOC links and § permalink anchors to work.
	useIDs := opts.HeadingIDs || opts.SectionedH2

	p := parser()
	if useIDs {
		p = parserWithIDs()
	}

	var buf bytes.Buffer
	if err := p.Convert([]byte(src), &buf); err != nil {
		return view.Section{Tag: view.SectionDiv, Class: "flash flash-error", Children: []view.Node{
			view.Text{Value: "Markdown render error: " + err.Error()},
		}}
	}
	clean := policy().SanitizeBytes(buf.Bytes())
	// Post-sanitization passes:
	//
	// 1. Strip unsafe heading ids: bluemonday's global id rule
	//    (AllowStandardAttributes) uses an unanchored regexp that passes id
	//    values with spaces through the element-level rule's fallback check
	//    (issue #2288).
	//
	// 2. Strip non-disabled <input> elements: policy() allows <input> so
	//    goldmark's task-list checkboxes survive sanitization; this pass
	//    removes any <input> that lacks the disabled attribute, preventing
	//    interactive form elements from reaching the DOM (issue #2243).
	html := stripNonDisabledInputs(sanitizeHeadingIDs(string(clean)))

	if opts.SectionedH2 {
		// Strip semantically-empty H2 headings before sectioning:
		// an empty, whitespace-only, or nbsp-only <h2> produces a
		// nameless navigable heading that breaks screen-reader outlines
		// (WCAG 2.4.6 / 1.3.1). Strip them so they never reach the DOM.
		// The §-only case (##  §) is also degenerate — strip it too.
		html = stripEmptyH2(html)
		// Inject a real <a href="#id">§</a> permalink anchor inside every
		// <h2 id="..."> element so the § glyph is clickable and keyboard-
		// focusable (issue #3034). Done after stripEmptyH2 so we never
		// inject anchors into headings that are about to be removed.
		html = injectSectionAnchors(html)
		return view.RawHTML{HTML: fmt.Sprintf(`<div class="prose-sectioned">%s</div>`, html)}
	}

	return view.RawHTML{HTML: html}
}

// emptyH2RE matches any <h2> element (with or without attributes) and
// captures its full inner content so stripEmptyH2 can decide whether the
// heading is semantically empty by testing the rendered text. The pattern
// deliberately matches ALL h2 elements — the empty/non-empty decision is
// made in stripEmptyH2's callback, not by the regex.
//
// Breakdown:
//
//	(?s)             — . matches newlines too (defensive)
//	<h2              — opening tag
//	(?:[^>]*)>       — optional attributes (id, class, ...), then >
//	(.*?)            — inner content, non-greedy (stops at the first </h2>)
//	</h2>            — closing tag
//
// The inner content is captured raw (not constrained to a whitespace /
// separator / format / § character class as an earlier form was) so that
// stripEmptyH2 can test the *visible text* — markup removed, then trimmed.
// The earlier class-constrained form caught bare `## `-style empty headings
// (issues #1072, #2029, #2435) but MISSED a heading whose inner content is
// markup that renders no visible text — e.g. a raw-HTML `<h2><br></h2>`
// (permitted by goldmark's WithUnsafe() pass-through + bluemonday's
// UGCPolicy, which keeps <br>). The `<br>` contains `<` / `>`, outside that
// class, so the old regex did not match and the visually-blank heading
// survived to the DOM as a nameless navigable heading — the exact WCAG
// 2.4.6 / 1.3.1 defect SectionedH2 empty-h2 stripping exists to prevent
// (issue #3325). The (?s) flag lets the content span newlines (defensive;
// goldmark emits h2 on one line, but do not depend on that).
var emptyH2RE = regexp.MustCompile(`(?s)<h2(?:[^>]*)>(.*?)</h2>`)

// h2InnerTagRE strips HTML tags from an h2's captured inner content so
// stripEmptyH2 can test the remaining visible text. The content has already
// passed through bluemonday, so the residual tags are a known-safe subset
// (e.g. <br>, <em>, <span>, <img>).
var h2InnerTagRE = regexp.MustCompile(`<[^>]*>`)

// h2ImgWithAltRE detects an <img> element inside an h2's inner content that
// carries a non-empty alt attribute value. An image with a non-empty alt
// carries an accessible name, so a heading whose only content is such an
// image is NOT semantically empty and is preserved even though stripping
// its tags would leave no text (issue #3325).
//
// The alt value must be non-empty: an <img alt=""> (or an <img> with no
// alt attribute at all) is decorative/nameless in the accessibility tree
// and must NOT by itself save the heading from stripping (issue #4264).
// goldmark always emits alt="..." for markdown images — writing alt=""
// when the author supplies no alt text — and bluemonday's UGCPolicy `alt`
// rule keeps that empty attribute through sanitization, so presence-only
// detection let `## ![](logo.png)` survive as a nameless heading.
var h2ImgWithAltRE = regexp.MustCompile(`(?i)<img\b[^>]*\balt="([^"]+)"`)

// stripEmptyH2 removes <h2> elements whose visible text content is
// semantically empty: empty, whitespace-only, nbsp-only, § (section-sign)-
// only, Unicode format-character-only (U+200B/200C/200D/FEFF/2060 etc.), or
// markup that renders no text (e.g. `<h2><br></h2>`, `<h2><span></span></h2>`
// — issue #3325). It is called only in the SectionedH2 path.
//
// A heading containing an <img> with a non-empty alt attribute is preserved
// regardless: the image's alt attribute supplies an accessible name, so the
// heading is not nameless. An <img> with alt="" (or no alt at all) does NOT
// save the heading — it is decorative/nameless and falls through to the
// same empty-text stripping logic as any other markup (issue #4264).
func stripEmptyH2(html string) string {
	return emptyH2RE.ReplaceAllStringFunc(html, func(match string) string {
		// Extract the content between <h2...> and </h2>.
		sub := emptyH2RE.FindStringSubmatch(match)
		if len(sub) < 2 {
			return match
		}
		content := sub[1]
		// A heading whose content includes an <img alt="..."> with a
		// non-empty (post-trim) alt value has an accessible name via that
		// alt attribute; never treat it as empty (#3325). alt="" (goldmark's
		// output for a markdown image with no alt text) does not count
		// (#4264).
		if altSub := h2ImgWithAltRE.FindStringSubmatch(content); altSub != nil && strings.TrimSpace(altSub[1]) != "" {
			return match
		}
		// Remove markup that renders no visible text (<br>, empty inline
		// elements, etc.), then trim standard whitespace + nbsp + § (U+00A7)
		// + Unicode Cf format chars (U+200B zero-width space, U+200C/200D
		// zero-width non-joiner/joiner, U+FEFF BOM, U+2060 word-joiner, and
		// any other Cf char). A heading whose rendered content consists
		// entirely of these characters — or of only such markup — is visually
		// blank and must be stripped to avoid empty nav anchors (a11y/WCAG
		// 2.4.6 / 1.3.1, issues #2435, #3325).
		content = h2InnerTagRE.ReplaceAllString(content, "")
		trimmed := strings.TrimFunc(content, func(r rune) bool {
			return unicode.IsSpace(r) || r == ' ' || r == '§' ||
				unicode.Is(unicode.Cf, r)
		})
		if trimmed == "" {
			return "" // remove the entire element
		}
		return match
	})
}

// sectionedH2CSS is the scoped stylesheet for the SectionedH2 prose
// treatment. All selectors are prefixed with `.prose-sectioned` to
// avoid leaking generic h2 styles into any other part of the page.
//
// The reset rule uses `h2:first-of-type` (not `h2:first-child`) so
// that a leading prose lede paragraph before the first ## heading does
// not prevent the reset from matching: `:first-of-type` selects the
// first h2 among its siblings regardless of what other element types
// precede it (closes issue #1067).
//
// The `.section-anchor` rule styles the real <a href="#id">§</a>
// permalink anchor injected by RenderWith into each heading. The anchor
// is rendered instead of the previous CSS content:"§" ::before
// pseudo-element so that the § glyph is clickable and keyboard-
// focusable (issue #3034).
const sectionedH2CSS = `<style>
.prose-sectioned h2 {
  position: relative;
  margin-top: var(--space-7);
  padding-top: var(--space-5);
  border-top: 1px solid var(--border);
}
.prose-sectioned h2:first-of-type {
  margin-top: 0;
  padding-top: 0;
  border-top: none;
}
.prose-sectioned .section-anchor {
  margin-right: var(--space-2);
  color: var(--accent-strong);
  text-decoration: none;
}
.prose-sectioned .section-anchor:hover {
  text-decoration: underline;
}
</style>`

// SectionedH2CSS returns a view.Node containing the scoped <style>
// block for the SectionedH2 prose treatment. Include it in Page.Head
// (or anywhere in the document before the prose body) when rendering
// content with RenderWith(src, RenderOpts{SectionedH2: true}).
//
// Selectors are scoped to .prose-sectioned — the wrapper class emitted
// by RenderWith when SectionedH2 is true — so the styles never leak to
// unrelated h2 elements on the same page.
//
// Design properties:
//   - Every ## H2 in the body gets a hairline border-top divider and a
//     clickable § permalink anchor (issue #3034). The anchor is a real
//     <a class="section-anchor"> element injected by RenderWith — not a
//     CSS ::before pseudo-element — so it is keyboard-focusable and
//     copyable. The anchor is styled by the `.section-anchor` rule here.
//   - The first H2 in the body is reset (no top rule, no extra spacing)
//     so the section treatment only appears between sections, never at
//     the very top of the content. The reset uses h2:first-of-type so
//     a leading prose lede paragraph before the first ## heading does
//     not defeat the reset (issue #1067).
//   - CSS custom properties (--space-7, --space-5, --space-2, --border,
//     --accent-strong) are consumed from the host page's design-token
//     layer; the package does not define them.
func SectionedH2CSS() view.Node {
	return view.RawHTML{HTML: sectionedH2CSS}
}
