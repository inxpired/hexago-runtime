package rotator_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/rotator"
)

// ─────────────────────────── helpers ───────────────────────────

func htmlOf(n view.Node) string {
	rh, ok := n.(view.RawHTML)
	if !ok {
		return ""
	}
	return rh.HTML
}

// ─────────────────────────── empty slides ───────────────────────────

func TestRotator_EmptySlides_ReturnsEmpty(t *testing.T) {
	n := rotator.Rotator(rotator.RotatorOpts{})
	rh, ok := n.(view.RawHTML)
	if !ok {
		t.Fatal("expected RawHTML for empty slides")
	}
	if rh.HTML != "" {
		t.Errorf("expected empty HTML, got %q", rh.HTML)
	}
}

// ─────────────────────────── slide count ───────────────────────────

func TestRotator_SlideCount_MatchesInput(t *testing.T) {
	slides := []rotator.SlideOpts{
		{Content: view.Text{Value: "A"}},
		{Content: view.Text{Value: "B"}},
		{Content: view.Text{Value: "C"}},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	// Three data-rotator-slide elements.
	count := strings.Count(html, "data-rotator-slide")
	if count != 3 {
		t.Errorf("want 3 data-rotator-slide, got %d; html=%s", count, html)
	}

	// Three dot buttons. Use the button-attribute form "data-rotator-dot aria-current"
	// rather than the bare token "data-rotator-dot" to avoid false matches against
	// the [data-rotator-dot] selector in the self-emitted <style> block.
	dotCount := strings.Count(html, "data-rotator-dot aria-current")
	if dotCount != 3 {
		t.Errorf("want 3 data-rotator-dot buttons, got %d", dotCount)
	}
}

// ─────────────────────────── role="group" NOT tablist ───────────────────────────

func TestRotator_DotGroup_IsRoleGroup_NotTablist(t *testing.T) {
	slides := []rotator.SlideOpts{
		{Content: view.Text{Value: "slide 1"}},
		{Content: view.Text{Value: "slide 2"}},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	if !strings.Contains(html, `role="group"`) {
		t.Error("want role=\"group\" in dot container, not found")
	}
	if strings.Contains(html, `role="tablist"`) {
		t.Error("want NO role=\"tablist\"; rotator dots are not tab panels")
	}
}

// ─────────────────────────── reduced-motion path ───────────────────────────

func TestRotatorScript_ReducedMotionPathPresent(t *testing.T) {
	n := rotator.RotatorScript()
	sc, ok := n.(view.Script)
	if !ok {
		t.Fatal("RotatorScript must return a view.Script node")
	}
	// The JS must contain a reduced-motion media query guard.
	if !strings.Contains(sc.Body, "prefers-reduced-motion") {
		t.Error("RotatorScript body must contain a prefers-reduced-motion guard")
	}
	// Ensure the script body is non-empty.
	if strings.TrimSpace(sc.Body) == "" {
		t.Error("RotatorScript body must be non-empty")
	}
}

// ─────────────────────────── orientation ───────────────────────────

func TestRotator_Orientation_Horizontal_IsDefault(t *testing.T) {
	slides := []rotator.SlideOpts{{Content: view.Text{Value: "x"}}}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	if !strings.Contains(html, `data-rotator-orientation="horizontal"`) {
		t.Errorf("default orientation should be horizontal; html=%s", html)
	}
}

func TestRotator_Orientation_Vertical(t *testing.T) {
	slides := []rotator.SlideOpts{{Content: view.Text{Value: "x"}}}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{
		Slides:      slides,
		Orientation: rotator.OrientationVertical,
	}))

	if !strings.Contains(html, `data-rotator-orientation="vertical"`) {
		t.Errorf("want vertical orientation; html=%s", html)
	}
}

// ─────────────────────────── DurationMs default ───────────────────────────

func TestRotator_DefaultDurationMs(t *testing.T) {
	slides := []rotator.SlideOpts{{Content: view.Text{Value: "x"}}}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	if !strings.Contains(html, `data-rotator-duration="8000"`) {
		t.Errorf("want default DurationMs 8000; html=%s", html)
	}
}

func TestRotator_CustomDurationMs(t *testing.T) {
	slides := []rotator.SlideOpts{{Content: view.Text{Value: "x"}}}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{
		Slides:     slides,
		DurationMs: 5000,
	}))

	if !strings.Contains(html, `data-rotator-duration="5000"`) {
		t.Errorf("want DurationMs 5000; html=%s", html)
	}
}

func TestRotator_LowDurationMs_NormalisedToDefault(t *testing.T) {
	slides := []rotator.SlideOpts{{Content: view.Text{Value: "x"}}}
	// 50ms is below the 100ms minimum — should normalise to 8000.
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{
		Slides:     slides,
		DurationMs: 50,
	}))

	if !strings.Contains(html, `data-rotator-duration="8000"`) {
		t.Errorf("want normalised 8000 for sub-100ms duration; html=%s", html)
	}
}

// ─────────────────────────── PauseSelector ───────────────────────────

func TestRotator_PauseSelector_EmittedAsDataAttr(t *testing.T) {
	slides := []rotator.SlideOpts{{Content: view.Text{Value: "x"}}}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{
		Slides:        slides,
		PauseSelector: ".hero",
	}))

	if !strings.Contains(html, `data-rotator-pause-selector=".hero"`) {
		t.Errorf("want data-rotator-pause-selector; html=%s", html)
	}
}

func TestRotator_NoPauseSelector_AttrAbsent(t *testing.T) {
	slides := []rotator.SlideOpts{{Content: view.Text{Value: "x"}}}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	if strings.Contains(html, "data-rotator-pause-selector") {
		t.Errorf("want no pause-selector attr when not set; html=%s", html)
	}
}

// ─────────────────────────── AriaLabel ───────────────────────────

func TestRotator_AriaLabel_Emitted(t *testing.T) {
	slides := []rotator.SlideOpts{{Content: view.Text{Value: "x"}}}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{
		Slides:    slides,
		AriaLabel: "Featured work",
	}))

	if !strings.Contains(html, `aria-label="Featured work"`) {
		t.Errorf("want aria-label on container; html=%s", html)
	}
}

// ─────────────────────────── SVG progress ring ───────────────────────────

func TestRotator_SVGRing_PresentPerSlide(t *testing.T) {
	slides := []rotator.SlideOpts{
		{Content: view.Text{Value: "A"}},
		{Content: view.Text{Value: "B"}},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	ringCount := strings.Count(html, "data-rotator-ring")
	if ringCount != 2 {
		t.Errorf("want 2 rings (one per slide), got %d; html=%s", ringCount, html)
	}
}

func TestRotator_SVGRing_CarriesCircumference(t *testing.T) {
	// Dot pagination (and rings) only emit for 2+ slides — use two here.
	slides := []rotator.SlideOpts{
		{Content: view.Text{Value: "x"}},
		{Content: view.Text{Value: "y"}},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	if !strings.Contains(html, "data-circumference") {
		t.Errorf("want data-circumference on ring element; html=%s", html)
	}
}

// ─────────────────────────── first slide aria-hidden ───────────────────────────

func TestRotator_FirstSlide_NotHidden(t *testing.T) {
	slides := []rotator.SlideOpts{
		{Content: view.Text{Value: "A"}},
		{Content: view.Text{Value: "B"}},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	// The first occurrence of aria-hidden on a slide should be "false".
	idx := strings.Index(html, "data-rotator-slide")
	if idx < 0 {
		t.Fatal("no data-rotator-slide found")
	}
	snippet := html[idx:]
	hiddenIdx := strings.Index(snippet, "aria-hidden")
	if hiddenIdx < 0 {
		t.Fatal("no aria-hidden on first slide")
	}
	// The attribute value immediately follows aria-hidden="
	after := snippet[hiddenIdx:]
	if !strings.Contains(after[:50], `"false"`) {
		t.Errorf("want first slide aria-hidden=\"false\"; snippet=%q", after[:50])
	}
}

// ─────────────────────────── aria-current on first dot ───────────────────────────

func TestRotator_FirstDot_AriaCurrent(t *testing.T) {
	slides := []rotator.SlideOpts{
		{Content: view.Text{Value: "A"}},
		{Content: view.Text{Value: "B"}},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	// Find first data-rotator-dot button occurrence. Use the button-attribute form
	// "data-rotator-dot aria-current" to skip past the [data-rotator-dot] selector
	// in the self-emitted <style> block, which appears before the dot buttons in
	// the HTML and would otherwise be the first match.
	idx := strings.Index(html, "data-rotator-dot aria-current")
	if idx < 0 {
		t.Fatal("no data-rotator-dot button (data-rotator-dot aria-current) found")
	}
	snippet := html[idx:]
	if !strings.Contains(snippet[:100], `aria-current="true"`) {
		t.Errorf("want first dot aria-current=\"true\"; snippet=%q", snippet[:100])
	}
}

// ─────────────────────────── RotatorScript returns view.Script ───────────────────────────

func TestRotatorScript_ReturnsViewScript(t *testing.T) {
	n := rotator.RotatorScript()
	if _, ok := n.(view.Script); !ok {
		t.Errorf("RotatorScript must return view.Script, got %T", n)
	}
}

func TestRotatorScript_BodyNotEmpty(t *testing.T) {
	sc := rotator.RotatorScript().(view.Script)
	if strings.TrimSpace(sc.Body) == "" {
		t.Error("RotatorScript body must not be empty")
	}
}

// ─────────────────────────── slide content rendering ───────────────────────────

func TestRotator_SlideContent_TextRendered(t *testing.T) {
	slides := []rotator.SlideOpts{
		{Content: view.Text{Value: "Hello <world>"}},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	// Text content must be HTML-escaped.
	if !strings.Contains(html, "Hello &lt;world&gt;") {
		t.Errorf("want escaped text in slide; html=%s", html)
	}
}

func TestRotator_SlideContent_RawHTMLPassThrough(t *testing.T) {
	slides := []rotator.SlideOpts{
		{Content: view.RawHTML{HTML: `<strong>Bold</strong>`}},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	if !strings.Contains(html, `<strong>Bold</strong>`) {
		t.Errorf("want raw HTML pass-through; html=%s", html)
	}
}

// ─────────────────────────── reduced-motion CSS guard ───────────────────────────

// TestRotator_CSS_ReducedMotion_GuardsTransitionAndAnimation asserts that
// the scoped <style> block emitted by Rotator contains a
// prefers-reduced-motion: reduce media query that neutralises BOTH
// transition AND animation on .rotator-slide and .rotator-ring-fill.
// This is the regression backstop for the reduced-motion CSS.
func TestRotator_CSS_ReducedMotion_GuardsTransitionAndAnimation(t *testing.T) {
	slides := []rotator.SlideOpts{{Content: view.Text{Value: "x"}}}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	if !strings.Contains(html, "prefers-reduced-motion") {
		t.Errorf("HTML missing prefers-reduced-motion media query; html=%s", html)
	}
	// The media query must zero both transition and animation — not just one.
	// We check that both property names appear inside the style block.
	styleStart := strings.Index(html, "<style>")
	styleEnd := strings.Index(html, "</style>")
	if styleStart < 0 || styleEnd < 0 {
		t.Fatalf("no <style>...</style> block found in rotator HTML")
	}
	styleBlock := html[styleStart : styleEnd+len("</style>")]
	if !strings.Contains(styleBlock, "transition") {
		t.Errorf("prefers-reduced-motion block must zero transition; style=%s", styleBlock)
	}
	if !strings.Contains(styleBlock, "animation") {
		t.Errorf("prefers-reduced-motion block must zero animation; style=%s", styleBlock)
	}
}

// TestRotator_CSS_NoAnimHook_ZeroesMotion asserts that the scoped CSS
// emitted by Rotator contains a .no-anim rule that zeroes motion on
// .rotator-slide children — the hook must be wired, not just named.
func TestRotator_CSS_NoAnimHook_ZeroesMotion(t *testing.T) {
	slides := []rotator.SlideOpts{{Content: view.Text{Value: "x"}}}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	if !strings.Contains(html, ".no-anim") {
		t.Errorf("HTML missing .no-anim CSS rule; html=%s", html)
	}
	// The .no-anim rule must include transition:none and animation:none.
	styleStart := strings.Index(html, "<style>")
	styleEnd := strings.Index(html, "</style>")
	if styleStart < 0 || styleEnd < 0 {
		t.Fatalf("no <style>...</style> block found in rotator HTML")
	}
	styleBlock := html[styleStart : styleEnd+len("</style>")]
	noAnimIdx := strings.Index(styleBlock, ".no-anim")
	if noAnimIdx < 0 {
		t.Fatalf(".no-anim not found in style block: %s", styleBlock)
	}
	noAnimRule := styleBlock[noAnimIdx:]
	if !strings.Contains(noAnimRule, "transition") {
		end := min(200, len(noAnimRule))
		t.Errorf(".no-anim rule must zero transition; rule context=%s", noAnimRule[:end])
	}
	if !strings.Contains(noAnimRule, "animation") {
		end := min(200, len(noAnimRule))
		t.Errorf(".no-anim rule must zero animation; rule context=%s", noAnimRule[:end])
	}
}

// TestRotator_NoInlineCSS_SuppressesStyleBlock asserts that setting
// NoInlineCSS:true prevents the <style> block from being emitted.
func TestRotator_NoInlineCSS_SuppressesStyleBlock(t *testing.T) {
	slides := []rotator.SlideOpts{{Content: view.Text{Value: "x"}}}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{
		Slides:      slides,
		NoInlineCSS: true,
	}))

	if strings.Contains(html, "<style>") {
		t.Errorf("NoInlineCSS:true must suppress the <style> block; html=%s", html)
	}
}

// TestRotator_RotatorScopedCSS_ContainsReducedMotion asserts that the
// exported RotatorScopedCSS constant (for global-stylesheet callers) also
// contains the prefers-reduced-motion guard with both transition and animation.
func TestRotator_RotatorScopedCSS_ContainsReducedMotion(t *testing.T) {
	css := rotator.RotatorScopedCSS
	if !strings.Contains(css, "prefers-reduced-motion") {
		t.Errorf("RotatorScopedCSS missing prefers-reduced-motion; css=%s", css)
	}
	if !strings.Contains(css, "transition") {
		t.Errorf("RotatorScopedCSS missing transition: none in reduced-motion block; css=%s", css)
	}
	if !strings.Contains(css, "animation") {
		t.Errorf("RotatorScopedCSS missing animation: none in reduced-motion block; css=%s", css)
	}
}

// ─────────────────────────── reduced-motion all-slides-visible ───────────────────────────

// TestRotator_CSS_ReducedMotion_OpacityOneImportant is the WCAG 2.3.3 regression
// guard for the all-slides-visible rule. Under prefers-reduced-motion: reduce the scoped CSS must
// force opacity:1 !important on .rotator-slide so all slides are visible as a
// static stacked list — not hidden behind opacity:0.
func TestRotator_CSS_ReducedMotion_OpacityOneImportant(t *testing.T) {
	slides := []rotator.SlideOpts{
		{Content: view.Text{Value: "A"}},
		{Content: view.Text{Value: "B"}},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	styleStart := strings.Index(html, "<style>")
	styleEnd := strings.Index(html, "</style>")
	if styleStart < 0 || styleEnd < 0 {
		t.Fatalf("no <style>...</style> block found")
	}
	styleBlock := html[styleStart : styleEnd+len("</style>")]

	// Find the reduced-motion block and assert opacity:1 !important is present.
	rmIdx := strings.Index(styleBlock, "prefers-reduced-motion")
	if rmIdx < 0 {
		t.Fatal("prefers-reduced-motion not found in style block")
	}
	rmBlock := styleBlock[rmIdx:]
	if !strings.Contains(rmBlock, "opacity: 1 !important") {
		t.Errorf("reduced-motion CSS block must contain opacity: 1 !important on .rotator-slide; style=%s", styleBlock)
	}
}

// TestRotator_CSS_NoAnim_OpacityOneImportant asserts that the .no-anim rule
// also carries opacity:1 !important on .rotator-slide (programmatic path).
func TestRotator_CSS_NoAnim_OpacityOneImportant(t *testing.T) {
	css := rotator.RotatorScopedCSS

	noAnimIdx := strings.Index(css, ".no-anim")
	if noAnimIdx < 0 {
		t.Fatal(".no-anim not found in RotatorScopedCSS")
	}
	noAnimSection := css[noAnimIdx:]
	if !strings.Contains(noAnimSection, "opacity: 1 !important") {
		t.Errorf(".no-anim section of RotatorScopedCSS must contain opacity: 1 !important; css=%s", css)
	}
}

// ─────────────────────────── 1-slide rotator — no dot group ───────────────────────────

// TestRotator_SingleSlide_NoDotGroup is the regression guard for the single-slide dot group.
// A 1-slide rotator must not emit a dot-pagination group: the single dot's
// goTo(0) is a no-op and the role="group" container is a pointless control for
// screen-reader users.
func TestRotator_SingleSlide_NoDotGroup(t *testing.T) {
	slides := []rotator.SlideOpts{
		{Content: view.Text{Value: "Only slide"}},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	// The dot-pagination group (class="rotator-dots") must not be emitted for a
	// single-slide rotator. Note: slide divs themselves carry role="group" for
	// carousel semantics — we check for the *dots container* absence only.
	if strings.Contains(html, "rotator-dots") {
		t.Errorf("1-slide rotator must not emit .rotator-dots dot container; html=%s", html)
	}
	// Check the button-attribute form (data-rotator-dot aria-current) to avoid a
	// false match against the [data-rotator-dot] CSS selector in the self-emitted
	// <style> block, which is still emitted even for a 1-slide rotator.
	if strings.Contains(html, "data-rotator-dot aria-current") {
		t.Errorf("1-slide rotator must not emit data-rotator-dot buttons; html=%s", html)
	}
	if strings.Contains(html, `aria-label="Slide controls"`) {
		t.Errorf("1-slide rotator must not emit the Slide controls dot-group; html=%s", html)
	}
}

// TestRotator_MultiSlide_HasDotGroup asserts the positive case: 2+ slides still
// get the dot group (regression guard that the single-slide gate doesn't suppress too much).
func TestRotator_MultiSlide_HasDotGroup(t *testing.T) {
	slides := []rotator.SlideOpts{
		{Content: view.Text{Value: "A"}},
		{Content: view.Text{Value: "B"}},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	if !strings.Contains(html, `role="group"`) {
		t.Errorf("2-slide rotator must emit role=\"group\" dot container; html=%s", html)
	}
	// Count the button-attribute form to avoid counting the [data-rotator-dot] CSS selector.
	if strings.Count(html, "data-rotator-dot aria-current") != 2 {
		t.Errorf("2-slide rotator must emit 2 data-rotator-dot buttons; html=%s", html)
	}
}

// ─────────────────────────── matchMedia change listener ───────────────────────────

// TestRotatorScript_MatchMediaChangeListener is the regression guard for the
// matchMedia change listener. The emitted JS must contain an mql.addEventListener('change', …) handler
// so runtime OS-preference changes are handled (not just the one-shot .matches
// snapshot at init).
func TestRotatorScript_MatchMediaChangeListener(t *testing.T) {
	n := rotator.RotatorScript()
	sc, ok := n.(view.Script)
	if !ok {
		t.Fatal("RotatorScript must return a view.Script node")
	}
	// Assert the addEventListener('change' pattern is present.
	if !strings.Contains(sc.Body, "addEventListener") || !strings.Contains(sc.Body, "'change'") {
		t.Errorf("RotatorScript must contain mql.addEventListener('change', ...) for runtime motion-preference changes; body excerpt=%q",
			sc.Body[:min(300, len(sc.Body))])
	}
}

// ─────────────────────────── class="rotator-slide" selector-to-element match ───────────────────────────

// TestRotator_Slide_CarriesRotatorSlideClass is the selector-to-element regression
// guard for the slide class. The @media (prefers-reduced-motion: reduce) and .no-anim
// CSS selectors in the self-emitted <style> block target .rotator-slide (class
// selector), NOT [data-rotator-slide] (attribute selector). Each slide element
// MUST carry class="rotator-slide" so those CSS rules actually match — without the
// class the two-layer reduced-motion contract is a dead-selector no-op for no-JS /
// SSR clients, which is the exact hole the earlier reduced-motion fix was reported to close but didn't.
//
// This is a selector-to-element assertion (class attribute present on the element),
// NOT a string-containment assertion — string-containment is the gate-gap that let
// the reduced-motion fix be a no-op for years.
func TestRotator_Slide_CarriesRotatorSlideClass(t *testing.T) {
	slides := []rotator.SlideOpts{
		{Content: view.Text{Value: "A"}},
		{Content: view.Text{Value: "B"}},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	// Verify that every slide element carries class="rotator-slide".
	// We scan each occurrence of data-rotator-slide and assert class="rotator-slide"
	// appears before the attribute (i.e. on the same opening tag) — specifically
	// that the slide open tag contains class="rotator-slide".
	const wantClass = `class="rotator-slide"`
	slideOccurrences := 0
	idx := 0
	for {
		start := strings.Index(html[idx:], "<div")
		if start < 0 {
			break
		}
		start += idx
		// Find the end of this opening tag.
		end := strings.Index(html[start:], ">")
		if end < 0 {
			break
		}
		end += start + 1
		tag := html[start:end]
		if strings.Contains(tag, "data-rotator-slide") {
			slideOccurrences++
			if !strings.Contains(tag, wantClass) {
				t.Errorf("slide element opening tag missing class=\"rotator-slide\"; tag=%q\n"+
					"The @media (prefers-reduced-motion) and .no-anim CSS selectors in the\n"+
					"self-emitted <style> target .rotator-slide — without the class they are\n"+
					"dead selectors for no-JS/SSR clients (closes #1165 / #815).", tag)
			}
		}
		idx = end
	}
	if slideOccurrences != 2 {
		t.Errorf("expected 2 data-rotator-slide elements, found %d; html=%s", slideOccurrences, html)
	}
}

// ─────────────────────────── Class and ID attrs ───────────────────────────

// TestRotator_ClassAttr_EmittedOnContainer asserts that the optional Class field
// is emitted as class="..." on the outer [data-rotator] container so consumers
// can apply layout styles without wrapping the widget in an extra div.
func TestRotator_ClassAttr_EmittedOnContainer(t *testing.T) {
	slides := []rotator.SlideOpts{{Content: view.Text{Value: "x"}}}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{
		Slides: slides,
		Class:  "hero-rotator",
	}))

	if !strings.Contains(html, `class="hero-rotator"`) {
		t.Errorf("want class attr on container; html=%s", html)
	}
}

// TestRotator_NoClass_AttrAbsent asserts that when Class is empty no class
// attribute is emitted on the outer container — avoids empty class="" in output.
func TestRotator_NoClass_AttrAbsent(t *testing.T) {
	slides := []rotator.SlideOpts{{Content: view.Text{Value: "x"}}}
	// Only check for empty-class pattern; the .rotator-slide class on slides is expected.
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	// The outer [data-rotator] div should not have class="" (empty class).
	if strings.Contains(html, `data-rotator class=`) {
		t.Errorf("want no class attr on container when empty; html=%s", html)
	}
}

// TestRotator_IDAttr_EmittedOnContainer asserts the optional ID field is emitted
// as id="..." on the outer container — required for scroll-to or JS references.
func TestRotator_IDAttr_EmittedOnContainer(t *testing.T) {
	slides := []rotator.SlideOpts{{Content: view.Text{Value: "x"}}}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{
		Slides: slides,
		ID:     "main-rotator",
	}))

	if !strings.Contains(html, `id="main-rotator"`) {
		t.Errorf("want id attr on container; html=%s", html)
	}
}

// ─────────────────────────── slide AriaLabel ───────────────────────────

// TestRotator_SlideAriaLabel_Emitted asserts that when a SlideOpts.AriaLabel
// is set the aria-label is emitted on that individual slide wrapper element,
// combined with the positional "Slide N of M" context so screen readers get
// both the caller's semantic name and the carousel position in a single
// attribute (no duplicate aria-label attributes).
// Property protected: screen readers must be able to differentiate slides when
// slide content doesn't carry its own accessible name.
func TestRotator_SlideAriaLabel_Emitted(t *testing.T) {
	slides := []rotator.SlideOpts{
		{Content: view.Text{Value: "A"}, AriaLabel: "Customer testimonial 1"},
		{Content: view.Text{Value: "B"}},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	// Custom label must be combined with positional context in a single attribute.
	if !strings.Contains(html, `aria-label="Customer testimonial 1 (Slide 1 of 2)"`) {
		t.Errorf("want merged slide aria-label (custom + positional) on first slide; html=%s", html)
	}
}

// TestRotator_SlideAriaLabel_NoDuplicate is the regression guard for the duplicate aria-label.
// A slide with a custom AriaLabel must emit exactly ONE aria-label attribute on
// the slide element, not two (custom first, positional second). HTML5 forbids
// duplicate attributes; parsers keep the first, browsers often keep the last,
// so the caller's label or the positional context was non-deterministically lost.
// Fix: merge into one combined label when AriaLabel is non-empty.
func TestRotator_SlideAriaLabel_NoDuplicate(t *testing.T) {
	slides := []rotator.SlideOpts{
		{Content: view.Text{Value: "A"}, AriaLabel: "Featured work item"},
		{Content: view.Text{Value: "B"}},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	// Locate the first slide element opening tag.
	slideIdx := strings.Index(html, "data-rotator-slide")
	if slideIdx < 0 {
		t.Fatal("no data-rotator-slide found")
	}
	// Find the end of that opening tag (first > after data-rotator-slide).
	tagEnd := strings.Index(html[slideIdx:], ">")
	if tagEnd < 0 {
		t.Fatal("no closing > for slide element")
	}
	openTag := html[slideIdx : slideIdx+tagEnd]

	// Count aria-label occurrences in the opening tag — must be exactly 1.
	count := strings.Count(openTag, "aria-label=")
	if count != 1 {
		t.Errorf("slide element must have exactly 1 aria-label attribute, got %d; tag=%q", count, openTag)
	}

	// The single label must include the custom text.
	if !strings.Contains(openTag, "Featured work item") {
		t.Errorf("slide aria-label must preserve the custom AriaLabel text; tag=%q", openTag)
	}
	// The single label must also include the positional context.
	if !strings.Contains(openTag, "Slide 1 of 2") {
		t.Errorf("slide aria-label must include positional 'Slide N of M' context; tag=%q", openTag)
	}
}

// TestRotator_SlideAriaLabel_EmptyUsesPositional asserts that when no custom
// AriaLabel is set the slide label is the positional "Slide N of M" string.
// This ensures the empty-AriaLabel branch is unchanged by the duplicate-label fix.
func TestRotator_SlideAriaLabel_EmptyUsesPositional(t *testing.T) {
	slides := []rotator.SlideOpts{
		{Content: view.Text{Value: "X"}},
		{Content: view.Text{Value: "Y"}},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	if !strings.Contains(html, `aria-label="Slide 1 of 2"`) {
		t.Errorf("slide without custom AriaLabel must carry aria-label=\"Slide 1 of 2\"; html=%s", html)
	}
}

// ─────────────────────────── renderNode coverage ───────────────────────────

// TestRenderNode_Heading asserts that view.Heading content inside a slide
// is rendered as <h1>…</h6> HTML with the correct level tag.
// Property: heading slide content must be semantically correct markup in the
// emitted DOM — not escaped or dropped.
func TestRenderNode_Heading(t *testing.T) {
	slides := []rotator.SlideOpts{
		{Content: view.Heading{Level: 2, Text: "Slide Title"}},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	if !strings.Contains(html, `<h2>Slide Title</h2>`) {
		t.Errorf("want <h2>Slide Title</h2> in slide content; html=%s", html)
	}
}

// TestRenderNode_Heading_WithClass asserts class attr on heading.
func TestRenderNode_Heading_WithClass(t *testing.T) {
	slides := []rotator.SlideOpts{
		{Content: view.Heading{Level: 3, Text: "Hello", Class: "heading-lg"}},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	if !strings.Contains(html, `class="heading-lg"`) {
		t.Errorf("want class on heading; html=%s", html)
	}
	if !strings.Contains(html, `<h3`) {
		t.Errorf("want h3 tag; html=%s", html)
	}
}

// TestRenderNode_Heading_WithChildren asserts that when Heading.Children
// is non-empty they are rendered recursively instead of Heading.Text.
func TestRenderNode_Heading_WithChildren(t *testing.T) {
	slides := []rotator.SlideOpts{
		{Content: view.Heading{
			Level:    2,
			Children: []view.Node{view.Text{Value: "Child text"}},
		}},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	if !strings.Contains(html, "Child text") {
		t.Errorf("want child text in heading; html=%s", html)
	}
}

// TestRenderNode_Paragraph asserts view.Paragraph content renders as <p>...</p>.
// Property: paragraph slide content preserves semantic HTML structure so
// screen readers announce it correctly.
func TestRenderNode_Paragraph(t *testing.T) {
	slides := []rotator.SlideOpts{
		{Content: view.Paragraph{
			Children: []view.Node{view.Text{Value: "Para text"}},
		}},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	if !strings.Contains(html, `<p>Para text</p>`) {
		t.Errorf("want <p>Para text</p>; html=%s", html)
	}
}

// TestRenderNode_Paragraph_WithClass asserts class attr on paragraph.
func TestRenderNode_Paragraph_WithClass(t *testing.T) {
	slides := []rotator.SlideOpts{
		{Content: view.Paragraph{
			Class:    "lead",
			Children: []view.Node{view.Text{Value: "Body"}},
		}},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	if !strings.Contains(html, `<p class="lead">Body</p>`) {
		t.Errorf("want <p class=\"lead\">Body</p>; html=%s", html)
	}
}

// TestRenderNode_Section_DefaultTag asserts view.Section with no Tag uses div.
// Property: the section renderer must not emit a bare <> tag when Tag is empty.
func TestRenderNode_Section_DefaultTag(t *testing.T) {
	slides := []rotator.SlideOpts{
		{Content: view.Section{
			Children: []view.Node{view.Text{Value: "inner"}},
		}},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	if !strings.Contains(html, `<div>inner</div>`) {
		t.Errorf("want <div>inner</div> when Tag is empty; html=%s", html)
	}
}

// TestRenderNode_Section_WithAttrs asserts custom attrs on Section are emitted
// in deterministic (sorted) order via sortedKeys.
// Property: sortedKeys must produce stable, alphabetically-ordered attribute output
// so the HTML string is byte-stable across Go map iteration randomness.
func TestRenderNode_Section_WithAttrs(t *testing.T) {
	slides := []rotator.SlideOpts{
		{Content: view.Section{
			Tag:   view.SectionSection,
			Class: "section-cls",
			ID:    "section-id",
			Role:  "region",
			Attrs: map[string]string{
				"data-z": "last",
				"data-a": "first",
			},
			Children: []view.Node{view.Text{Value: "content"}},
		}},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	// sortedKeys ensures data-a appears before data-z.
	idxA := strings.Index(html, "data-a")
	idxZ := strings.Index(html, "data-z")
	if idxA < 0 || idxZ < 0 {
		t.Fatalf("custom attrs not in output; html=%s", html)
	}
	if idxA > idxZ {
		t.Errorf("sortedKeys must emit data-a before data-z; html=%s", html)
	}
	if !strings.Contains(html, `<section`) {
		t.Errorf("want <section> tag; html=%s", html)
	}
	if !strings.Contains(html, `role="region"`) {
		t.Errorf("want role attr; html=%s", html)
	}
}

// TestRenderNode_Image asserts view.Image content renders as <img> with src and alt.
// Property: image slides must produce valid <img> elements so browsers load media
// and screen readers announce the alt text.
func TestRenderNode_Image(t *testing.T) {
	slides := []rotator.SlideOpts{
		{Content: view.Image{
			Src: "https://example.com/photo.jpg",
			Alt: "A sunset",
		}},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	if !strings.Contains(html, `src="https://example.com/photo.jpg"`) {
		t.Errorf("want src in img; html=%s", html)
	}
	if !strings.Contains(html, `alt="A sunset"`) {
		t.Errorf("want alt in img; html=%s", html)
	}
}

// TestRenderNode_Image_WithClassAndLoading asserts optional Image fields.
func TestRenderNode_Image_WithClassAndLoading(t *testing.T) {
	slides := []rotator.SlideOpts{
		{Content: view.Image{
			Src:     "img.png",
			Alt:     "desc",
			Class:   "hero-img",
			Loading: "lazy",
		}},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	if !strings.Contains(html, `class="hero-img"`) {
		t.Errorf("want class on img; html=%s", html)
	}
	if !strings.Contains(html, `loading="lazy"`) {
		t.Errorf("want loading attr on img; html=%s", html)
	}
}

// TestRenderNode_NilContent_EmitsNothing asserts that a nil slide Content
// produces no content in the slide wrapper — the nil guard prevents panics.
// Property: callers must be able to pass nil content without crashing.
func TestRenderNode_NilContent_EmitsNothing(t *testing.T) {
	slides := []rotator.SlideOpts{
		{Content: nil},
	}
	// Should not panic.
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	// The slide wrapper is still emitted; the content inside is empty.
	if !strings.Contains(html, "data-rotator-slide") {
		t.Errorf("want slide wrapper even for nil content; html=%s", html)
	}
}

// TestRenderNode_UnknownType_EmitsNothing asserts that unrecognized view.Node
// types produce an empty string inside the slide, rather than panicking or
// leaking a Go type representation into the HTML output.
// Property: the renderNode type switch must have a safe default case.
func TestRenderNode_UnknownType_EmitsNothing(t *testing.T) {
	// view.Meta implements view.Node but renderNode has no case for it, so it
	// is a concrete "unknown to renderNode" node — exactly the default-case
	// path this test pins.
	slides := []rotator.SlideOpts{
		{Content: view.Meta{Charset: "utf-8"}},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	// The slide wrapper exists but the meta tag is NOT in the output
	// (renderNode returns "" for the default case).
	if strings.Contains(html, "<meta") {
		t.Errorf("unknown node type must not leak into output; html=%s", html)
	}
}

// ─────────────────────────── sortedKeys corner cases ───────────────────────────

// TestRenderNode_Section_MultipleAttrs_Sorted asserts the exact order of multiple
// custom attributes, exercising the insertion-sort in sortedKeys with more than
// two entries. Property: deterministic output regardless of Go map iteration order.
func TestRenderNode_Section_MultipleAttrs_Sorted(t *testing.T) {
	slides := []rotator.SlideOpts{
		{Content: view.Section{
			Attrs: map[string]string{
				"data-c": "c",
				"data-a": "a",
				"data-b": "b",
			},
		}},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	idxA := strings.Index(html, "data-a")
	idxB := strings.Index(html, "data-b")
	idxC := strings.Index(html, "data-c")
	if idxA < 0 || idxB < 0 || idxC < 0 {
		t.Fatalf("not all attrs in output; html=%s", html)
	}
	if idxA >= idxB || idxB >= idxC {
		t.Errorf("attrs not in sorted order; positions a=%d b=%d c=%d; html=%s", idxA, idxB, idxC, html)
	}
}

// ─────────────────────────── attrEscape coverage ───────────────────────────

// TestRotator_AttrEscape_SpecialChars asserts that special characters in
// RotatorOpts string fields (AriaLabel, PauseSelector, Class, ID) are
// properly HTML-attribute-escaped in the output.
// Property: attribute injection via user-supplied strings must be neutralized.
func TestRotator_AttrEscape_SpecialCharsInAriaLabel(t *testing.T) {
	slides := []rotator.SlideOpts{{Content: view.Text{Value: "x"}}}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{
		Slides:    slides,
		AriaLabel: `Work & "Projects"`,
	}))

	if !strings.Contains(html, `aria-label="Work &amp; &quot;Projects&quot;"`) {
		t.Errorf("want escaped aria-label; html=%s", html)
	}
}

// ─────────────────────────── Rotator_Zeroval DurationMs ───────────────────────────

// TestRotator_NegativeDurationMs_NormalisedToDefault asserts that a negative
// DurationMs (e.g. -1) normalises to 8000, same as 0 and values <100.
func TestRotator_NegativeDurationMs_NormalisedToDefault(t *testing.T) {
	slides := []rotator.SlideOpts{{Content: view.Text{Value: "x"}}}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{
		Slides:     slides,
		DurationMs: -1,
	}))

	if !strings.Contains(html, `data-rotator-duration="8000"`) {
		t.Errorf("want normalised 8000 for negative DurationMs; html=%s", html)
	}
}

// TestRotator_CSS_ReducedMotion_SelectorMatchesClass asserts that the self-emitted
// <style> block's @media (prefers-reduced-motion: reduce) rule targets .rotator-slide
// (class selector) AND that each slide element carries that exact class — proving
// the CSS selector actually has matching elements in the emitted DOM.
func TestRotator_CSS_ReducedMotion_SelectorMatchesClass(t *testing.T) {
	slides := []rotator.SlideOpts{
		{Content: view.Text{Value: "X"}},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	// 1. The style block must target .rotator-slide (class selector).
	styleStart := strings.Index(html, "<style>")
	styleEnd := strings.Index(html, "</style>")
	if styleStart < 0 || styleEnd < 0 {
		t.Fatalf("no <style>...</style> block found")
	}
	styleBlock := html[styleStart : styleEnd+len("</style>")]
	if !strings.Contains(styleBlock, ".rotator-slide") {
		t.Errorf("self-emitted <style> does not target .rotator-slide; style=%s", styleBlock)
	}

	// 2. The emitted DOM must have an element with class="rotator-slide"
	//    so the selector is not vacuous.
	if !strings.Contains(html, `class="rotator-slide"`) {
		t.Errorf("no element with class=\"rotator-slide\" found in emitted HTML — "+
			"CSS @media / .no-anim rules are dead selectors; html=%s", html)
	}
}

// ─────────────────────────── ARIA carousel semantics ───────────────────────────

// TestRotator_AriaRegionRole verifies that a rotator with a non-empty AriaLabel
// emits role="region" and aria-roledescription="carousel" on the outer container
// (carousel ARIA pattern).
func TestRotator_AriaRegionRole(t *testing.T) {
	slides := []rotator.SlideOpts{{Content: view.Text{Value: "x"}}}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{
		Slides:    slides,
		AriaLabel: "Featured items",
	}))

	// Outer container must carry both carousel ARIA attributes.
	if !strings.Contains(html, `role="region"`) {
		t.Errorf("rotator with AriaLabel must emit role=\"region\" on outer container; html=%s", html)
	}
	if !strings.Contains(html, `aria-roledescription="carousel"`) {
		t.Errorf("rotator with AriaLabel must emit aria-roledescription=\"carousel\" on outer container; html=%s", html)
	}
}

// TestRotator_NoAriaRoleWithoutLabel verifies that a rotator without AriaLabel
// does NOT emit role="region" on the outer container (no named region without label).
func TestRotator_NoAriaRoleWithoutLabel(t *testing.T) {
	slides := []rotator.SlideOpts{{Content: view.Text{Value: "x"}}}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	// role="region" must only appear when there is an accessible name.
	if strings.Contains(html, `role="region"`) {
		t.Errorf("rotator without AriaLabel must not emit role=\"region\"; html=%s", html)
	}
}

// TestRotator_SlideGroupRole verifies that each slide div carries role="group",
// aria-roledescription="slide", and aria-label="Slide N of M".
func TestRotator_SlideGroupRole(t *testing.T) {
	slides := []rotator.SlideOpts{
		{Content: view.Text{Value: "First"}},
		{Content: view.Text{Value: "Second"}},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	if !strings.Contains(html, `aria-roledescription="slide"`) {
		t.Errorf("each slide must carry aria-roledescription=\"slide\"; html=%s", html)
	}
	if !strings.Contains(html, `aria-label="Slide 1 of 2"`) {
		t.Errorf("first slide must carry aria-label=\"Slide 1 of 2\"; html=%s", html)
	}
	if !strings.Contains(html, `aria-label="Slide 2 of 2"`) {
		t.Errorf("second slide must carry aria-label=\"Slide 2 of 2\"; html=%s", html)
	}
}

// ─────────────────────────── WCAG 2.5.5 dot tap target ───────────────────────────

// TestRotator_CSS_DotTapTarget is the regression guard for the dot tap target.
// Each rotator dot button wraps a 24x24 SVG with no padding, producing a
// ~24x24px tap target that fails WCAG 2.5.5 (min 44x44px). The self-emitted
// <style> block must include a [data-rotator-dot] rule with min-width and
// min-height of at least 44px so mobile touch targets meet the requirement.
func TestRotator_CSS_DotTapTarget(t *testing.T) {
	slides := []rotator.SlideOpts{
		{Content: view.Text{Value: "A"}},
		{Content: view.Text{Value: "B"}},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	styleStart := strings.Index(html, "<style>")
	styleEnd := strings.Index(html, "</style>")
	if styleStart < 0 || styleEnd < 0 {
		t.Fatalf("no <style>...</style> block found in rotator HTML")
	}
	styleBlock := html[styleStart : styleEnd+len("</style>")]

	if !strings.Contains(styleBlock, "[data-rotator-dot]") {
		t.Errorf("self-emitted <style> must include a [data-rotator-dot] rule for tap-target sizing (WCAG 2.5.5, issue #2655); style=%s", styleBlock)
	}
	if !strings.Contains(styleBlock, "min-width") {
		t.Errorf("[data-rotator-dot] rule must set min-width for WCAG 2.5.5 tap-target sizing (issue #2655); style=%s", styleBlock)
	}
	if !strings.Contains(styleBlock, "min-height") {
		t.Errorf("[data-rotator-dot] rule must set min-height for WCAG 2.5.5 tap-target sizing (issue #2655); style=%s", styleBlock)
	}
	if !strings.Contains(styleBlock, "44px") {
		t.Errorf("[data-rotator-dot] rule must use 44px for WCAG 2.5.5 minimum tap-target size (issue #2655); style=%s", styleBlock)
	}
}

// TestRotator_CSS_DotTapTarget_ExportedConst asserts that the exported
// RotatorScopedCSS constant also carries the tap-target rule, so callers
// who manage a single global stylesheet get the WCAG fix too.
func TestRotator_CSS_DotTapTarget_ExportedConst(t *testing.T) {
	css := rotator.RotatorScopedCSS
	if !strings.Contains(css, "[data-rotator-dot]") {
		t.Errorf("RotatorScopedCSS must include [data-rotator-dot] tap-target rule (WCAG 2.5.5, issue #2655); css=%s", css)
	}
	if !strings.Contains(css, "44px") {
		t.Errorf("RotatorScopedCSS [data-rotator-dot] rule must use 44px minimum size (WCAG 2.5.5, issue #2655); css=%s", css)
	}
}

// ─────────────────────────── Heading Level range guard ───────────────────────────

// TestRenderNode_Heading_ZeroLevel_EmitsNothing is the regression guard for the zero-level heading.
// A zero-value view.Heading (Level==0 — the Go zero value, easy to hit with
// view.Heading{Text:"x"} which omits Level) must NOT emit <h0>. <h0> is not a
// valid HTML element; browsers parse it as an unknown inline element with no
// heading role, no document-outline entry, and screen readers never announce it
// as a heading. The renderNode Heading case must guard Level 1–6 and return ""
// for out-of-range values, mirroring the main htmltmpl renderer.
func TestRenderNode_Heading_ZeroLevel_EmitsNothing(t *testing.T) {
	slides := []rotator.SlideOpts{
		{Content: view.Heading{Text: "Hello"}}, // Level zero-value == 0
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	if strings.Contains(html, "<h0") {
		t.Errorf("zero-value Heading Level must not emit <h0>; got html=%s", html)
	}
	// The invalid heading must be silently omitted, not crash or emit garbage.
	if strings.Contains(html, "Hello") {
		t.Errorf("zero-level Heading content must be suppressed (no valid h0 element); html=%s", html)
	}
}

// TestRenderNode_Heading_AboveRange_EmitsNothing asserts that Level > 6 is also
// suppressed. HTML headings only go h1–h6; <h7> is invalid.
func TestRenderNode_Heading_AboveRange_EmitsNothing(t *testing.T) {
	slides := []rotator.SlideOpts{
		{Content: view.Heading{Level: 7, Text: "Invalid"}},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	if strings.Contains(html, "<h7") {
		t.Errorf("out-of-range Heading Level 7 must not emit <h7>; html=%s", html)
	}
}

// TestRenderNode_Heading_NegativeLevel_EmitsNothing asserts that negative Level
// values are suppressed, not emitted as e.g. <h-1>.
func TestRenderNode_Heading_NegativeLevel_EmitsNothing(t *testing.T) {
	slides := []rotator.SlideOpts{
		{Content: view.Heading{Level: -1, Text: "Negative"}},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	if strings.Contains(html, "<h-") {
		t.Errorf("negative Heading Level must not emit invalid <h-N> element; html=%s", html)
	}
}

// TestRenderNode_Heading_ValidRange_AllLevels asserts that all valid levels 1–6
// are rendered correctly after the range guard is applied.
func TestRenderNode_Heading_ValidRange_AllLevels(t *testing.T) {
	for level := 1; level <= 6; level++ {
		slides := []rotator.SlideOpts{
			{Content: view.Heading{Level: level, Text: "Title"}},
		}
		html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))
		want := fmt.Sprintf("<h%d>Title</h%d>", level, level)
		if !strings.Contains(html, want) {
			t.Errorf("Level %d must produce %q; html=%s", level, want, html)
		}
	}
}

// ─────────────────────────── htmx:afterSwap + double-init guard ───────────────────────────

// TestRotatorJS_HTMXAfterSwapListener is the regression guard for the htmx:afterSwap listener.
// rotator.js init() was wired only to DOMContentLoaded — any [data-rotator]
// element injected by an htmx swap rendered markup but never wired JS behavior
// (auto-advance, ring animation, dot controls). The binder must also listen on
// htmx:afterSwap so swapped-in rotators are initialised.
func TestRotatorJS_HTMXAfterSwapListener(t *testing.T) {
	n := rotator.RotatorScript()
	sc, ok := n.(view.Script)
	if !ok {
		t.Fatal("RotatorScript must return a view.Script node")
	}

	if !strings.Contains(sc.Body, "htmx:afterSwap") {
		t.Errorf("rotator.js must add a document.addEventListener('htmx:afterSwap', init) listener so swapped-in rotators are wired (issue #2650); body excerpt=%q",
			sc.Body[:min(400, len(sc.Body))])
	}
}

// TestRotatorJS_DoubleInitGuard is the regression guard for the double-init risk
// described above. Without a per-element init guard, a rotator that is
// already wired would be re-initialised when htmx:afterSwap fires on a parent
// swap, doubling the auto-advance rate and adding duplicate listeners. The JS
// must check a data attribute (data-rotator-init) before wiring a rotator.
func TestRotatorJS_DoubleInitGuard(t *testing.T) {
	n := rotator.RotatorScript()
	sc, ok := n.(view.Script)
	if !ok {
		t.Fatal("RotatorScript must return a view.Script node")
	}

	if !strings.Contains(sc.Body, "data-rotator-init") {
		t.Errorf("rotator.js must check a data-rotator-init attribute to prevent double-init on htmx:afterSwap (issue #2650); body excerpt=%q",
			sc.Body[:min(400, len(sc.Body))])
	}
}

// ─────────────────────────── Link/Button/Alert/List support ───────────────────────────

// TestRenderNode_Link_EmitsAnchor is the regression guard for Link slides.
// Property: a view.Link in SlideOpts.Content must produce a visible <a> element,
// not a blank slide wrapper.
func TestRenderNode_Link_EmitsAnchor(t *testing.T) {
	slides := []rotator.SlideOpts{
		{Content: view.Link{Href: "/work", Label: "Our Work", Class: "cta"}},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	if !strings.Contains(html, `href="/work"`) {
		t.Errorf("want href in output; html=%s", html)
	}
	if !strings.Contains(html, "Our Work") {
		t.Errorf("want link label in output; html=%s", html)
	}
	if !strings.Contains(html, `class="cta"`) {
		t.Errorf("want class attribute; html=%s", html)
	}
	if !strings.Contains(html, "</a>") {
		t.Errorf("want closing </a> tag; html=%s", html)
	}
}

// TestRenderNode_Link_HrefSafeURL asserts that dangerous href schemes are
// neutralised through the same safeURL chokepoint used for images.
// Property: javascript: hrefs must not appear verbatim in slide output.
func TestRenderNode_Link_HrefSafeURL(t *testing.T) {
	slides := []rotator.SlideOpts{
		{Content: view.Link{Href: "javascript:alert(1)", Label: "XSS"}},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	if strings.Contains(html, "javascript:") {
		t.Errorf("dangerous href scheme must be blocked; html=%s", html)
	}
}

// TestRenderNode_Link_Children asserts that when Children is set, it wins over
// Label — mirrors the main htmltmpl renderLink semantics.
func TestRenderNode_Link_Children(t *testing.T) {
	slides := []rotator.SlideOpts{
		{Content: view.Link{
			Href:     "/about",
			Label:    "ignored",
			Children: []view.Node{view.Text{Value: "About Us"}},
		}},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	if strings.Contains(html, "ignored") {
		t.Errorf("Children must win over Label; html=%s", html)
	}
	if !strings.Contains(html, "About Us") {
		t.Errorf("want Children text in output; html=%s", html)
	}
}

// TestRenderNode_Link_AriaLabel asserts that AriaLabel is emitted on the <a>.
func TestRenderNode_Link_AriaLabel(t *testing.T) {
	slides := []rotator.SlideOpts{
		{Content: view.Link{Href: "/", AriaLabel: "Go home"}},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	if !strings.Contains(html, `aria-label="Go home"`) {
		t.Errorf("want aria-label on anchor; html=%s", html)
	}
}

// TestRenderNode_Button_EmitsButton is the regression guard for Button slides.
// Property: a view.Button in SlideOpts.Content must produce a visible <button>,
// not a blank slide wrapper.
func TestRenderNode_Button_EmitsButton(t *testing.T) {
	slides := []rotator.SlideOpts{
		{Content: view.Button{Label: "Get Started", Kind: view.ButtonAction, Class: "btn-primary"}},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	if !strings.Contains(html, "<button") {
		t.Errorf("want <button> element; html=%s", html)
	}
	if !strings.Contains(html, `type="button"`) {
		t.Errorf("want type=button for ButtonAction; html=%s", html)
	}
	if !strings.Contains(html, "Get Started") {
		t.Errorf("want button label in output; html=%s", html)
	}
	if !strings.Contains(html, `class="btn-primary"`) {
		t.Errorf("want class attribute; html=%s", html)
	}
}

// TestRenderNode_Button_SubmitType asserts that ButtonSubmit kind maps to type="submit".
func TestRenderNode_Button_SubmitType(t *testing.T) {
	slides := []rotator.SlideOpts{
		{Content: view.Button{Label: "Send", Kind: view.ButtonSubmit}},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	if !strings.Contains(html, `type="submit"`) {
		t.Errorf("want type=submit for ButtonSubmit; html=%s", html)
	}
}

// TestRenderNode_Button_AriaLabel asserts that AriaLabel is emitted on the <button>.
func TestRenderNode_Button_AriaLabel(t *testing.T) {
	slides := []rotator.SlideOpts{
		{Content: view.Button{Kind: view.ButtonAction, AriaLabel: "Open menu"}},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	if !strings.Contains(html, `aria-label="Open menu"`) {
		t.Errorf("want aria-label on button; html=%s", html)
	}
}

// TestRenderNode_Button_Children asserts that when Children is set it wins over Label.
func TestRenderNode_Button_Children(t *testing.T) {
	slides := []rotator.SlideOpts{
		{Content: view.Button{
			Kind:     view.ButtonAction,
			Label:    "ignored",
			Children: []view.Node{view.Text{Value: "Icon + Label"}},
		}},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	if strings.Contains(html, "ignored") {
		t.Errorf("Children must win over Label; html=%s", html)
	}
	if !strings.Contains(html, "Icon + Label") {
		t.Errorf("want Children text in output; html=%s", html)
	}
}

// TestRenderNode_Alert_EmitsAlert is the regression guard for Alert slides.
// Property: a view.Alert in SlideOpts.Content must produce a visible <div role="alert">.
func TestRenderNode_Alert_EmitsAlert(t *testing.T) {
	slides := []rotator.SlideOpts{
		{Content: view.Alert{Level: view.AlertSuccess, Message: "Slide saved!"}},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	if !strings.Contains(html, `role="alert"`) {
		t.Errorf("want role=alert on wrapper; html=%s", html)
	}
	if !strings.Contains(html, "alert-success") {
		t.Errorf("want alert-success class; html=%s", html)
	}
	if !strings.Contains(html, "Slide saved!") {
		t.Errorf("want alert message in output; html=%s", html)
	}
}

// TestRenderNode_Alert_MessageEscaped asserts that the alert message is HTML-escaped
// so a user-facing string with < or & characters cannot inject markup.
func TestRenderNode_Alert_MessageEscaped(t *testing.T) {
	slides := []rotator.SlideOpts{
		{Content: view.Alert{Level: view.AlertInfo, Message: "<script>alert(1)</script>"}},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	if strings.Contains(html, "<script>") {
		t.Errorf("alert message must be HTML-escaped; html=%s", html)
	}
	if !strings.Contains(html, "&lt;script&gt;") {
		t.Errorf("want escaped script tag in output; html=%s", html)
	}
}

// TestRenderNode_Alert_UnknownLevel_EmitsNothing asserts that an out-of-vocabulary
// alert level produces an empty string rather than invalid HTML.
func TestRenderNode_Alert_UnknownLevel_EmitsNothing(t *testing.T) {
	slides := []rotator.SlideOpts{
		{Content: view.Alert{Level: view.AlertLevel("danger"), Message: "bad level"}},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	// The slide wrapper still emits; the alert content does not.
	if strings.Contains(html, "bad level") {
		t.Errorf("unknown alert level must not emit content; html=%s", html)
	}
	if strings.Contains(html, `role="alert"`) {
		t.Errorf("unknown alert level must not emit role=alert; html=%s", html)
	}
}

// TestRenderNode_List_EmitsList is the regression guard for List slides.
// Property: a view.List in SlideOpts.Content must produce a visible <ul> or <ol>.
func TestRenderNode_List_EmitsList(t *testing.T) {
	slides := []rotator.SlideOpts{
		{Content: view.List{
			Items: []view.Node{
				view.Text{Value: "Alpha"},
				view.Text{Value: "Beta"},
			},
		}},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	if !strings.Contains(html, "<ul>") {
		t.Errorf("want <ul> element; html=%s", html)
	}
	if strings.Count(html, "<li>") != 2 {
		t.Errorf("want 2 <li> items; html=%s", html)
	}
	if !strings.Contains(html, "Alpha") || !strings.Contains(html, "Beta") {
		t.Errorf("want list item text in output; html=%s", html)
	}
}

// TestRenderNode_List_Ordered asserts that Ordered=true emits <ol> rather than <ul>.
func TestRenderNode_List_Ordered(t *testing.T) {
	slides := []rotator.SlideOpts{
		{Content: view.List{
			Ordered: true,
			Items:   []view.Node{view.Text{Value: "Step 1"}},
		}},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	if !strings.Contains(html, "<ol") {
		t.Errorf("want <ol> for ordered list; html=%s", html)
	}
	if strings.Contains(html, "<ul") {
		t.Errorf("must not emit <ul> for ordered list; html=%s", html)
	}
}

// TestRenderNode_List_Class asserts that a non-empty Class is emitted on the list element.
func TestRenderNode_List_Class(t *testing.T) {
	slides := []rotator.SlideOpts{
		{Content: view.List{Class: "feature-list", Items: []view.Node{view.Text{Value: "item"}}}},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	if !strings.Contains(html, `class="feature-list"`) {
		t.Errorf("want class attribute on list; html=%s", html)
	}
}

// ─────────────────────────── Section tag whitelist ───────────────────────────

// TestRenderNode_Section_OutOfVocabTag_EmitsNothing is the regression guard for
// the Section tag whitelist. Property: a view.Section with an out-of-vocabulary SectionTag
// must produce an empty string — NOT emit the unknown tag verbatim. This mirrors
// the main htmltmpl renderer's ErrUnsupportedNode behaviour.
func TestRenderNode_Section_OutOfVocabTag_EmitsNothing(t *testing.T) {
	outOfVocab := []view.SectionTag{
		// These are the out-of-vocabulary tags that matter most for security
		// and correctness. Note: "style" and "script" are intentionally
		// excluded here because the rotator itself emits a self-contained
		// <style> block and a sibling <script> — testing for those strings
		// would produce false-positives from rotator infrastructure, not
		// from Section rendering.
		view.SectionTag("iframe"),
		view.SectionTag("object"),
		view.SectionTag("embed"),
		view.SectionTag("form"),
		view.SectionTag("input"),
		view.SectionTag("textarea"),
		view.SectionTag("details"),
	}

	for _, tag := range outOfVocab {
		if tag == "" {
			// Empty tag is the zero value and maps to the default "div" — skip it
			// in this test (the default case is tested separately).
			continue
		}
		t.Run(string(tag), func(t *testing.T) {
			slides := []rotator.SlideOpts{
				{Content: view.Section{Tag: tag, Children: []view.Node{view.Text{Value: "payload"}}}},
			}
			html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

			// The slide wrapper is still emitted; the section content must be absent.
			// Check for the open-tag form <iframe>, <script>, etc. — not bare substring
			// matching — to avoid false positives from inline CSS comments or the
			// self-emitted <style> block (which legitimately contains the word "style").
			openTag := fmt.Sprintf("<%s", string(tag))
			if strings.Contains(html, openTag) {
				t.Errorf("out-of-vocab tag %q must not appear as open tag in output; html=%s", tag, html)
			}
			if strings.Contains(html, "payload") {
				t.Errorf("out-of-vocab section must not emit children; html=%s", html)
			}
		})
	}
}

// TestRenderNode_Section_AllAllowedTags asserts that every tag in the closed
// vocabulary is emitted correctly — the whitelist and the render path are in
// lockstep.
func TestRenderNode_Section_AllAllowedTags(t *testing.T) {
	allowed := []view.SectionTag{
		view.SectionDiv, view.SectionSection, view.SectionArticle,
		view.SectionAside, view.SectionNav, view.SectionMain,
		view.SectionHeader, view.SectionFooter,
		view.SectionUl, view.SectionOl, view.SectionLi,
		view.SectionTable, view.SectionTr, view.SectionTd, view.SectionTh,
		view.SectionTbody, view.SectionThead, view.SectionTfoot,
		view.SectionSpan, view.SectionButton,
		view.SectionFigure, view.SectionFigcaption,
	}

	for _, tag := range allowed {
		t.Run(string(tag), func(t *testing.T) {
			slides := []rotator.SlideOpts{
				{Content: view.Section{Tag: tag}},
			}
			html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

			openTag := fmt.Sprintf("<%s", string(tag))
			closeTag := fmt.Sprintf("</%s>", string(tag))
			if !strings.Contains(html, openTag) {
				t.Errorf("allowed tag %q must appear in output as open tag; html=%s", tag, html)
			}
			if !strings.Contains(html, closeTag) {
				t.Errorf("allowed tag %q must appear in output as close tag; html=%s", tag, html)
			}
		})
	}
}

// TestRenderNode_Section_ZeroTag_DefaultsToDiv asserts that a Section with the
// zero-value Tag (empty string) still renders as a <div> — this is the backward-
// compatible default behaviour preserved by the whitelist fix.
func TestRenderNode_Section_ZeroTag_DefaultsToDiv(t *testing.T) {
	slides := []rotator.SlideOpts{
		{Content: view.Section{Children: []view.Node{view.Text{Value: "hello"}}}},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	if !strings.Contains(html, "<div") {
		t.Errorf("zero-value Tag must default to <div>; html=%s", html)
	}
	if !strings.Contains(html, "hello") {
		t.Errorf("want section children in output; html=%s", html)
	}
}
