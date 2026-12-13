package rotator_test

import (
	"regexp"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/rotator"
)

// ─────────────────────── aria-live on slide container ───────────────────────

// TestRotatorSlideContainer_HasAriaLive is the regression guard for the slide container's aria-live.
// Screen readers must be notified when auto-advance fires — the .rotator-slides
// container must carry aria-live="polite" and aria-atomic="false" so the AT
// announces only the newly-visible slide content.
func TestRotatorSlideContainer_HasAriaLive(t *testing.T) {
	slides := []rotator.SlideOpts{
		{Content: view.Text{Value: "Slide 1"}},
		{Content: view.Text{Value: "Slide 2"}},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	// Locate the .rotator-slides opening tag.
	const marker = `class="rotator-slides"`
	idx := strings.Index(html, marker)
	if idx < 0 {
		t.Fatalf("no element with class=\"rotator-slides\" found in output; html=%s", html)
	}
	// Find end of the opening tag from the marker position.
	tagEnd := strings.Index(html[idx:], ">")
	if tagEnd < 0 {
		t.Fatalf("could not find closing > for rotator-slides tag; html=%s", html)
	}
	openTag := html[idx : idx+tagEnd+1]

	if !strings.Contains(openTag, `aria-live="polite"`) {
		t.Errorf("rotator-slides container must have aria-live=\"polite\" (issue #1883); tag=%q", openTag)
	}
	if !strings.Contains(openTag, `aria-atomic="false"`) {
		t.Errorf("rotator-slides container must have aria-atomic=\"false\" (issue #1883); tag=%q", openTag)
	}
}

// ─────────────────────── pause/play button in dot group ───────────────────────

// TestRotatorDots_HasPauseButton is the regression guard for the pause button.
// WCAG 2.2.2 requires a keyboard-operable mechanism to pause auto-advancing
// content. The pause button must be present in the dot group for 2+ slides.
func TestRotatorDots_HasPauseButton(t *testing.T) {
	slides := []rotator.SlideOpts{
		{Content: view.Text{Value: "Slide 1"}},
		{Content: view.Text{Value: "Slide 2"}},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	if !strings.Contains(html, `data-rotator-pause`) {
		t.Errorf("rotator with 2+ slides must emit a [data-rotator-pause] button (WCAG 2.2.2, issue #1884); html=%s", html)
	}

	// The button must be inside the dot group. Locate the dots container by
	// its class — the slides now also carry role="group" (carousel ARIA,
	// the carousel pattern), so cutting on the first role="group" would match a slide,
	// not the dot group. Assert data-rotator-pause appears after the
	// rotator-dots opening tag and before that container's closing </div>
	// (the dot buttons contain only <svg>, no nested <div>, so the first
	// </div> closes the dots container).
	_, groupSection, foundGroup := strings.Cut(html, `class="rotator-dots"`)
	if !foundGroup {
		t.Fatalf("no rotator-dots container found; html=%s", html)
	}
	groupContent, _, foundClose := strings.Cut(groupSection, `</div>`)
	if !foundClose {
		t.Fatalf("no closing </div> after rotator-dots; html=%s", html)
	}
	if !strings.Contains(groupContent, `data-rotator-pause`) {
		t.Errorf("data-rotator-pause button must be inside the rotator-dots group container; html=%s", html)
	}

	// Assert correct aria attributes on the pause button.
	beforePause, afterPause, foundPause := strings.Cut(html, `data-rotator-pause`)
	if !foundPause {
		t.Fatalf("data-rotator-pause not found; html=%s", html)
	}
	_ = afterPause
	// Find the opening tag containing data-rotator-pause.
	tagStart := strings.LastIndex(beforePause, "<button")
	if tagStart < 0 {
		t.Fatalf("no <button before data-rotator-pause; html=%s", html)
	}
	tagEnd := strings.Index(html[tagStart:], ">")
	if tagEnd < 0 {
		t.Fatalf("no > closing pause button tag; html=%s", html)
	}
	pauseTag := html[tagStart : tagStart+tagEnd+1]

	if !strings.Contains(pauseTag, `aria-label="Pause automatic slide advance"`) {
		t.Errorf("pause button must have aria-label=\"Pause automatic slide advance\"; tag=%q", pauseTag)
	}
	if !strings.Contains(pauseTag, `aria-pressed="false"`) {
		t.Errorf("pause button must have aria-pressed=\"false\" in initial state; tag=%q", pauseTag)
	}
	if !strings.Contains(pauseTag, `class="rotator-pause"`) {
		t.Errorf("pause button must have class=\"rotator-pause\"; tag=%q", pauseTag)
	}
}

// ─────────────────────── inert on hidden slides (JS) ───────────────────────

// TestRotatorJS_InertOnHiddenSlides is the regression guard for inert hidden slides.
// Hidden slides (aria-hidden=true) must also be set inert so focus cannot land
// in aria-hidden subtrees. The JS show() function must set s.inert.
func TestRotatorJS_InertOnHiddenSlides(t *testing.T) {
	n := rotator.RotatorScript()
	sc, ok := n.(view.Script)
	if !ok {
		t.Fatal("RotatorScript must return a view.Script node")
	}

	// Assert s.inert appears in the show() function body.
	if !strings.Contains(sc.Body, "s.inert") {
		t.Errorf("rotator.js show() must set s.inert to remove hidden slides from tab order (issue #1885); body excerpt=%q",
			sc.Body[:min(500, len(sc.Body))])
	}
}

// TestRotatorJS_FocusinPauseHandler is the regression guard for focus-based pausing.
// The JS must add focusin / focusout listeners on the rotator container so
// keyboard users cause auto-advance to pause while focus is inside the widget.
func TestRotatorJS_FocusinPauseHandler(t *testing.T) {
	n := rotator.RotatorScript()
	sc, ok := n.(view.Script)
	if !ok {
		t.Fatal("RotatorScript must return a view.Script node")
	}

	if !strings.Contains(sc.Body, "focusin") {
		t.Errorf("rotator.js must register a focusin listener for keyboard-pause (issue #1884); body excerpt=%q",
			sc.Body[:min(500, len(sc.Body))])
	}
	if !strings.Contains(sc.Body, "focusout") {
		t.Errorf("rotator.js must register a focusout listener to resume on focus-leave (issue #1884); body excerpt=%q",
			sc.Body[:min(500, len(sc.Body))])
	}
}

// ─────────────────────── single slide — no pause button ───────────────────────

// TestRotatorSingleSlide_NoPauseButton is the regression guard asserting that a
// 1-slide rotator does NOT emit a data-rotator-pause button. The dot group is
// suppressed for single-slide rotators; the pause button must follow
// the same suppression so a single-slide widget stays minimal for screen readers.
func TestRotatorSingleSlide_NoPauseButton(t *testing.T) {
	slides := []rotator.SlideOpts{
		{Content: view.Text{Value: "Only slide"}},
	}
	html := htmlOf(rotator.Rotator(rotator.RotatorOpts{Slides: slides}))

	if strings.Contains(html, `data-rotator-pause`) {
		t.Errorf("1-slide rotator must not emit a data-rotator-pause button (no dot group, no pause btn); html=%s", html)
	}
}

// TestRotatorJS_PauseStateSplitByCause is the regression guard for the
// split pause state. A single shared `paused` flag let focusin (fired when the Pause
// button takes focus) turn the first click into a "resume", and let
// focusout / mouseleave undo an explicit user pause (WCAG 2.2.2). The JS has
// no executable test harness here, so this pins the structure: the button
// toggles only userPaused, focus / hover touch only their own transient
// flags, every resume goes through isPaused(), and the shared flag is gone.
func TestRotatorJS_PauseStateSplitByCause(t *testing.T) {
	sc, ok := rotator.RotatorScript().(view.Script)
	if !ok {
		t.Fatal("RotatorScript must return a view.Script node")
	}
	body := sc.Body

	if regexp.MustCompile(`\bpaused\b\s*(=|\))`).MatchString(body) || strings.Contains(body, "var paused") {
		t.Error("rotator.js must not keep the shared `paused` flag (issue #5119)")
	}
	for _, want := range []string{"var userPaused", "var focusPaused", "var hoverPaused", "function isPaused()"} {
		if !strings.Contains(body, want) {
			t.Errorf("rotator.js missing %q (issue #5119)", want)
		}
	}

	handler := func(start string) string {
		i := strings.Index(body, start)
		if i < 0 {
			t.Fatalf("rotator.js missing %q", start)
		}
		handlerBody, _, found := strings.Cut(body[i:], "});")
		if !found {
			t.Fatalf("no end of handler after %q", start)
		}
		return handlerBody
	}

	click := handler("pauseBtn.addEventListener('click'")
	if !strings.Contains(click, "userPaused = true") || !strings.Contains(click, "userPaused = false") {
		t.Errorf("pause button must toggle userPaused; handler=%q", click)
	}
	if strings.Contains(click, "hoverPaused = true") {
		t.Errorf("pause button must not set transient flags; handler=%q", click)
	}

	focusout := handler("el.addEventListener('focusout'")
	if strings.Contains(focusout, "userPaused") {
		t.Errorf("focusout must not clear userPaused; handler=%q", focusout)
	}
	if !strings.Contains(focusout, "focusPaused = false") || !strings.Contains(focusout, "!isPaused()") {
		t.Errorf("focusout must clear only focusPaused and resume via !isPaused(); handler=%q", focusout)
	}

	leave := handler("t.addEventListener('mouseleave'")
	if strings.Contains(leave, "userPaused") || !strings.Contains(leave, "!isPaused()") {
		t.Errorf("mouseleave must clear only hoverPaused and resume via !isPaused(); handler=%q", leave)
	}
}
