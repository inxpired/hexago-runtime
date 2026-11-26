package htmx

import "github.com/inxpired/hexago-runtime/view"

// ─────────────────────────── View Transitions ───────────────────────────
//
// The View Transitions API lets the browser animate the morph between
// two DOM states — typically a navigation, where the OLD page screenshot
// fades into the NEW page over a short tween. For htmx-boosted sites
// the cross-document version of the API does NOT fire: htmx intercepts
// the link click and replaces the navigation with an XHR fragment swap
// before the browser's navigation pipeline reaches the View Transition
// stage. Same-document View Transitions DO fire, and htmx 1.9.11+ ships
// a `globalViewTransitions` config flag that wraps every htmx swap in
// `document.startViewTransition`. This package's helpers turn that on
// (when the API is available in the running browser) and pair it with
// a small CSS layer that gives the morph a sane default duration plus
// a `prefers-reduced-motion` opt-out.
//
// Why a substrate piece. Every htmx-based hexago site needs the same
// three-line "if View Transitions exists, enable globalViewTransitions
// once htmx is loaded" snippet. Hand-rolling it forgets the feature
// detect, the after-htmx-load timing, and the reduced-motion CSS more
// often than not.
//
// What this does NOT do. It does not assign `view-transition-name` to
// elements. The default behavior (the root element morphs) is enough
// for the cross-page hero/header/footer continuity most sites want;
// finer-grained morphs (a hero image that animates between routes,
// a card that grows into a detail view) are page-specific and belong
// in the consumer's own CSS. See ViewTransitionCSS for the convention
// the consumer extends.
//
// Browser support. `document.startViewTransition` is Chrome 111+,
// Edge 111+, Safari 18+, Opera 97+. Firefox is in development behind
// a flag as of May 2026. The script's first action is the feature
// detect; on unsupported browsers the snippet is a no-op and htmx
// swaps proceed exactly as they did before.

// ViewTransitionScript returns an inline `<script>` head node that
// enables `htmx.config.globalViewTransitions` on browsers that
// support `document.startViewTransition`. The script defers the
// config write until htmx has finished loading (defer-script timing
// guarantees this happens before DOMContentLoaded fires).
//
// Idempotent: setting the flag twice has no effect, so the snippet
// is safe to include on every page in the layout.
//
// On unsupported browsers the snippet is a no-op — htmx swap behavior
// is byte-identical to a site without this script.
func ViewTransitionScript() view.Node {
	return view.Script{Body: viewTransitionJS}
}

// ViewTransitionCSS returns an inline `<style>` head node with the
// default morph duration and the `prefers-reduced-motion` override.
// The duration matches htmx's own swap timing (~180 ms) so the morph
// feels coupled to the swap rather than running ahead of or behind it.
//
// Consumers extend this by adding their own selectors with
// `view-transition-name` in their stylesheet; the substrate stays
// out of per-page naming decisions on purpose.
func ViewTransitionCSS() view.Node {
	return view.RawHTML{HTML: viewTransitionCSS}
}

// viewTransitionJS enables htmx's globalViewTransitions config when
// (a) the View Transitions API is available and (b) htmx has loaded.
// The DOMContentLoaded fallback covers the case where this script
// runs before htmx's defer-script has executed; the readyState check
// covers the case where this script is loaded after first paint
// (e.g. injected by an htmx swap of the head, which the substrate
// does not do but consumers might).
const viewTransitionJS = `(function(){
function enable(){
if(typeof document.startViewTransition!=='function')return;
if(window.htmx)htmx.config.globalViewTransitions=true;
}
if(document.readyState==='loading')document.addEventListener('DOMContentLoaded',enable);
else enable();
})();`

// viewTransitionCSS sets a sane default morph duration and disables
// the morph entirely under `prefers-reduced-motion: reduce`. The
// `*` pseudo-element parameter targets every named transition
// participant — including the implicit root participant the browser
// creates when no other elements carry `view-transition-name`.
const viewTransitionCSS = `<style>
::view-transition-old(*),::view-transition-new(*){animation-duration:180ms;animation-timing-function:cubic-bezier(0.4,0,0.2,1);}
@media (prefers-reduced-motion:reduce){::view-transition-old(*),::view-transition-new(*){animation:none!important;}}
</style>`
