// rotator.js — auto-advancing cross-fade slide stack
// Ships embedded via rotator.RotatorScript() as a view.Node <script>.
//
// Behaviour:
//   - Finds every [data-rotator] element and initialises an auto-advance loop.
//   - Cross-fade via display:grid stack layout (CSS side) + opacity animate.
//   - Dot indicator group is role="group"; clicking a dot jumps to that slide.
//   - SVG progress-ring per dot tracks time-to-advance via WAAPI ring fill.
//   - Pause: pointer enters any element matching PauseSelector (data attribute).
//   - prefers-reduced-motion: reduce → auto-advance disabled; all slides visible
//     (aria-hidden="false" + opacity:1 on every slide); ring animation skipped.
//   - Runtime preference changes are handled via mql.addEventListener('change')
//     so toggling OS reduced-motion while the page is open takes effect immediately.
(function () {
  'use strict';

  var mql = window.matchMedia && window.matchMedia('(prefers-reduced-motion: reduce)');
  var reduced = mql ? mql.matches : false;

  function initRotator(el) {
    // Per-element double-init guard: set a data attribute so a second call
    // (e.g. from htmx:afterSwap firing on a parent that already contains this
    // rotator) does not re-wire listeners and double the auto-advance rate.
    // The attribute is checked — not a flag in a closure — so it survives
    // across the htmx:afterSwap → init() call path (closes #2650).
    if (el.hasAttribute('data-rotator-init')) { return; }
    el.setAttribute('data-rotator-init', '1');

    var slides = Array.prototype.slice.call(el.querySelectorAll('[data-rotator-slide]'));
    if (slides.length === 0) { return; }

    var duration = parseInt(el.getAttribute('data-rotator-duration') || '8000', 10);
    if (isNaN(duration) || duration < 100) { duration = 8000; }

    var pauseSel = el.getAttribute('data-rotator-pause-selector') || '';
    var current = 0;
    var anim = null;
    // Pause state is split by cause (issue #5119). One shared flag let focusin
    // (fired when the Pause button itself takes focus) flip the button's
    // toggle to "resume", and let focusout / mouseleave silently undo an
    // explicit user pause (WCAG 2.2.2). userPaused is owned ONLY by the Pause
    // button; focusPaused / hoverPaused (the transient pauses) are owned only
    // by focus and PauseSelector hover. The rotator is paused when ANY is set.
    var userPaused = false;
    var focusPaused = false;
    var hoverPaused = false;
    function isPaused() { return userPaused || focusPaused || hoverPaused; }
    var dots = Array.prototype.slice.call(el.querySelectorAll('[data-rotator-dot]'));
    var rings = Array.prototype.slice.call(el.querySelectorAll('[data-rotator-ring]'));

    // showAll makes every slide visible and announced — used under reduced-motion
    // so the entire content is accessible as a static stacked list (WCAG 2.3.3 /
    // issue #948). No opacity manipulation, no aria-hidden toggling.
    // Sets aria-live="off" on the slide container so all slides are not announced
    // at once when they become visible (issue #1883).
    function showAll() {
      var slidesContainer = el.querySelector('.rotator-slides');
      if (slidesContainer) { slidesContainer.setAttribute('aria-live', 'off'); }
      slides.forEach(function (s) {
        s.setAttribute('aria-hidden', 'false');
        s.inert = false;
        s.style.opacity = '1';
        s.style.zIndex = '';
      });
      dots.forEach(function (d, i) {
        d.setAttribute('aria-current', i === 0 ? 'true' : 'false');
      });
    }

    function show(idx) {
      slides.forEach(function (s, i) {
        s.setAttribute('aria-hidden', i === idx ? 'false' : 'true');
        // inert removes all descendants from tab order and AT simultaneously,
        // preventing focus from landing in aria-hidden subtrees (issue #1885).
        s.inert = (i !== idx);
        s.style.opacity = i === idx ? '1' : '0';
        s.style.zIndex = i === idx ? '1' : '0';
      });
      dots.forEach(function (d, i) {
        d.setAttribute('aria-current', i === idx ? 'true' : 'false');
      });
    }

    function cancelAnim() {
      if (anim) { try { anim.cancel(); } catch (_) {} anim = null; }
    }

    function startRing(idx) {
      cancelAnim();
      if (reduced) { return; }
      var ring = rings[idx];
      if (!ring) { return; }
      var circ = ring.getAttribute('data-circumference');
      if (!circ) { return; }
      var c = parseFloat(circ);
      if (isNaN(c)) { return; }
      anim = ring.animate(
        [{ strokeDashoffset: c }, { strokeDashoffset: 0 }],
        { duration: duration, easing: 'linear', fill: 'forwards' }
      );
      anim.onfinish = function () {
        if (!isPaused()) { advance(); }
      };
    }

    function advance() {
      current = (current + 1) % slides.length;
      show(current);
      startRing(current);
    }

    function goTo(idx) {
      cancelAnim();
      current = idx;
      show(current);
      if (!isPaused()) { startRing(current); }
    }

    dots.forEach(function (d, i) {
      d.addEventListener('click', function () { goTo(i); });
      d.addEventListener('keydown', function (e) {
        if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); goTo(i); }
      });
    });

    // Pause/play button — WCAG 2.2.2 keyboard-operable pause mechanism (issue #1884).
    var pauseBtn = el.querySelector('[data-rotator-pause]');
    if (pauseBtn) {
      pauseBtn.addEventListener('click', function () {
        if (!userPaused) {
          userPaused = true;
          cancelAnim();
          pauseBtn.setAttribute('aria-label', 'Resume automatic slide advance');
          pauseBtn.setAttribute('aria-pressed', 'true');
        } else {
          userPaused = false;
          // An explicit Resume overrides the transient pauses: the button has
          // focus (so focusPaused is set) and the user just asked to resume.
          focusPaused = false;
          if (!isPaused()) { startRing(current); }
          pauseBtn.setAttribute('aria-label', 'Pause automatic slide advance');
          pauseBtn.setAttribute('aria-pressed', 'false');
        }
      });
    }

    // Focus-based pause — pause when focus moves inside the rotator so keyboard
    // users can read slide content without auto-advance racing them (issue #1884).
    el.addEventListener('focusin', function () {
      focusPaused = true;
      cancelAnim();
    });
    el.addEventListener('focusout', function (e) {
      if (!el.contains(e.relatedTarget)) {
        focusPaused = false;
        if (!isPaused()) { startRing(current); }
      }
    });

    // Pause on PauseSelector hover.
    if (pauseSel) {
      var pauseTargets = Array.prototype.slice.call(document.querySelectorAll(pauseSel));
      pauseTargets.forEach(function (t) {
        t.addEventListener('mouseenter', function () {
          hoverPaused = true;
          cancelAnim();
        });
        t.addEventListener('mouseleave', function () {
          hoverPaused = false;
          if (!isPaused()) { startRing(current); }
        });
      });
    }

    // Handle runtime preference changes — mirrors what the CSS layer already
    // does. Without this listener, toggling OS reduced-motion while the page
    // is open has no effect on JS-driven auto-advance and ring animation
    // (issue #954).
    if (mql && mql.addEventListener) {
      mql.addEventListener('change', function (e) {
        reduced = e.matches;
        if (reduced) {
          cancelAnim();
          showAll();
        } else {
          show(current);
          if (!isPaused()) { startRing(current); }
        }
      });
    }

    // Initialise: under reduced-motion show ALL slides as a static accessible
    // list (WCAG 2.3.3, issue #948). Under normal motion start the ring/advance.
    if (reduced) {
      showAll();
    } else {
      show(current);
      startRing(current);
    }
  }

  function init() {
    Array.prototype.slice.call(document.querySelectorAll('[data-rotator]')).forEach(initRotator);
  }

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', init);
  } else {
    init();
  }

  // Wire htmx:afterSwap so rotators injected into the page by an htmx swap
  // are initialised. Without this, any [data-rotator] element added via a
  // swap renders markup but never wires auto-advance, ring animation, or dot
  // controls. The per-element data-rotator-init guard inside initRotator()
  // ensures already-initialised rotators are skipped, so this listener cannot
  // double-init a rotator that was present before the swap (closes #2650).
  document.addEventListener('htmx:afterSwap', init);
})();
