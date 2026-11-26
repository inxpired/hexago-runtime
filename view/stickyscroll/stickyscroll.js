// stickyscroll.js — sticky aside nav + scrollspy
// Ships embedded via stickyscroll.StickyScrollScript() as a view.Node <script>.
//
// Behaviour:
//   - Finds every [data-stickyscroll] element and initialises scrollspy via
//     IntersectionObserver — the active nav link tracks the section currently
//     in view.
//   - Click-to-jump: clicking a nav link smooth-scrolls to the target section
//     with a scroll-margin-top offset so the section heading is not obscured
//     by any sticky header.
//   - Mobile collapse: at ≤767.98px the aside collapses to a horizontal chip
//     strip; the same active-link logic applies.
//   - prefers-reduced-motion: reduce → smooth-scroll disabled (instant jump);
//     IntersectionObserver active-link sync still runs.
//   - Headless .no-anim class on [data-stickyscroll]: disables scroll-margin
//     offset (useful for testing or contexts with no sticky header).
(function () {
  'use strict';

  var reduced = window.matchMedia && window.matchMedia('(prefers-reduced-motion: reduce)').matches;

  function initStickyScroll(el) {
    // Idempotent: init() re-runs on every htmx swap (#5464).
    if (el.hasAttribute('data-stickyscroll-init')) { return; }
    el.setAttribute('data-stickyscroll-init', '1');
    var navLinks = Array.prototype.slice.call(el.querySelectorAll('[data-stickyscroll-link]'));
    if (navLinks.length === 0) { return; }

    var scrollMarginPx = parseInt(el.getAttribute('data-stickyscroll-scroll-margin') || '0', 10);
    if (isNaN(scrollMarginPx)) { scrollMarginPx = 0; }

    var noAnim = el.classList.contains('no-anim') || el.classList.contains('stickyscroll--no-anim');
    // no-anim suppresses both the scroll-margin offset and smooth-scroll motion
    // (consistent with the cross-package .no-anim convention: motion → off).
    if (noAnim) { scrollMarginPx = 0; }

    // Build a map from section id → nav link.
    var linkMap = {};
    navLinks.forEach(function (link) {
      var targetId = link.getAttribute('data-stickyscroll-target');
      if (targetId) { linkMap[targetId] = link; }
    });

    function setActive(targetId) {
      navLinks.forEach(function (link) {
        var isActive = link.getAttribute('data-stickyscroll-target') === targetId;
        link.setAttribute('aria-current', isActive ? 'page' : 'false');
        if (isActive) {
          link.classList.add('stickyscroll__link--active');
        } else {
          link.classList.remove('stickyscroll__link--active');
        }
      });
    }

    // IntersectionObserver scrollspy.
    var observer = null;
    if (typeof window.IntersectionObserver !== 'undefined') {
      // Use a root margin that marks a section as "in view" when its top
      // edge enters the top third of the viewport.
      var observerOpts = {
        rootMargin: '-10% 0px -60% 0px',
        threshold: 0
      };
      observer = new window.IntersectionObserver(function (entries) {
        entries.forEach(function (entry) {
          if (entry.isIntersecting) {
            setActive(entry.target.id);
          }
        });
      }, observerOpts);

      Object.keys(linkMap).forEach(function (id) {
        var section = document.getElementById(id);
        if (section) { observer.observe(section); }
      });
    }

    // Click-to-jump with scroll-margin offset.
    navLinks.forEach(function (link) {
      link.addEventListener('click', function (e) {
        var targetId = link.getAttribute('data-stickyscroll-target');
        if (!targetId) { return; }
        var section = document.getElementById(targetId);
        if (!section) { return; }
        e.preventDefault();

        var top = section.getBoundingClientRect().top + window.pageYOffset - scrollMarginPx;
        if (reduced || noAnim) {
          window.scrollTo(0, top);
        } else {
          window.scrollTo({ top: top, behavior: 'smooth' });
        }
        // Set active immediately on click for snappy feedback.
        setActive(targetId);
      });
    });

    // Set initial active state based on the first visible section.
    var firstKey = Object.keys(linkMap)[0];
    if (firstKey) { setActive(firstKey); }
  }

  function init() {
    Array.prototype.slice.call(
      document.querySelectorAll('[data-stickyscroll]')
    ).forEach(initStickyScroll);
  }

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', init);
  } else {
    init();
  }

  // Re-init after an htmx swap / boosted navigation (#5464); the
  // data-stickyscroll-init guard makes repeat runs a no-op. htmx does not
  // execute <script> tags in a swapped <head>, so load the script from
  // Page.Body / the persistent layout shell.
  document.addEventListener('htmx:afterSwap', init);
})();
