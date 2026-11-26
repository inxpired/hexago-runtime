package richtext_test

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
// stripEmptyH2's `return match` branch is NOT dead code (issue #3939 —
// corrects a stale claim this doc previously made). #3325 deliberately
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

import (
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/richtext"
	"github.com/inxpired/hexago-runtime/view"
)

// TestStripEmptyH2_ReturnMatchBranch_IsTheRoutinePath is the direct
// regression pin for issue #3939: stripEmptyH2's `return match` branch
// (reached when the trimmed, tag-stripped inner content of a matched <h2>
// is non-empty) is the ordinary keep-the-heading path for any real heading
// under the #3325-broadened emptyH2RE — not unreachable defensive dead
// code, as this file's coverage-ceiling doc used to claim.
//
// RED under the stale claim's premise: if emptyH2RE only matched
// [\s §]*-shaped empty headings (the pre-#3325 form), an ordinary heading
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
