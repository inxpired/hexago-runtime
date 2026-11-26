package htmx

import (
	"bytes"
	"net/http"

	"github.com/inxpired/hexago-runtime/view"
)

// RenderListResponse picks Fragment vs Page based on r's HTMX header,
// sets the Content-Type to text/html, and routes any renderer error
// through onErr. It collapses the IsPartial-or-Page shim that every
// HTMX list/show handler otherwise repeats verbatim:
//
//	w.Header().Set("Content-Type", "text/html; charset=utf-8")
//	if htmx.IsPartial(r) {
//	    if err := renderer.RenderFragment(r.Context(), w, fragment()); err != nil {
//	        onErr(w, err)
//	    }
//	    return
//	}
//	if err := renderer.RenderPage(r.Context(), w, page()); err != nil {
//	    onErr(w, err)
//	}
//
// Typical usage:
//
//	htmx.RenderListResponse(w, r, h.r,
//	    func() view.Node { return FooListFragmentWith(items, opts) },
//	    func() view.Node { return FooListPageWith(items, opts) },
//	    h.writeError)
//
// fragment and page are passed as closures so the page-shaped node
// (full app shell + chrome) is only constructed on the full-page
// path; htmx partial responses skip its allocation entirely.
//
// onErr receives any renderer error so the caller can shape the
// failure response (status code, body markup, log-and-mask). A nil
// onErr swallows errors silently — pass an explicit handler if you
// care about reporting them.
//
// The renderer writes to an in-memory buffer; on success the buffer is
// flushed to w. On error, the buffer is discarded and onErr is called
// with the original w so onErr can still set the HTTP status code and
// write its own body (#2003: without buffering, the renderer's first
// write commits an implicit 200 before onErr is invoked, silently
// dropping any error status the handler tries to set).
//
// Cache-Control: private, no-store is always set (#2983): both fragment
// and full-page paths render per-owner authenticated data, so
// intermediaries (htmx-ext-preload, Service Workers, shared CDN caches)
// must never store the response. This mirrors the "Cache-Control:
// private, no-store" that every generated inline list/show handler sets,
// ensuring an operator who refactors to this helper does not silently
// lose the cache-safety guarantee.
func RenderListResponse(
	w http.ResponseWriter,
	r *http.Request,
	renderer view.Renderer,
	fragment, page func() view.Node,
	onErr func(http.ResponseWriter, error),
) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// Cache-Control: private, no-store prevents stale per-owner data from
	// being served by htmx-ext-preload, Service Workers, or shared caches
	// (#2983). The generated inline handlers always set this header; the
	// helper must match so that refactoring from inline to helper is safe.
	w.Header().Set("Cache-Control", "private, no-store")
	// Vary: HX-Request tells caches (browser, Service Worker, Cloudflare,
	// etc.) that the same URL serves two distinct response shapes — the
	// htmx fragment for XHR with HX-Request: true, and the full page for
	// direct navigation without it. Without this header a Service Worker
	// that cached the fragment would later serve it for a direct nav,
	// dropping the user into a fragment-without-chrome page. sw
	// uses this header as the bypass signal so htmx fragments never
	// poison the HTML cache.
	w.Header().Add("Vary", "HX-Request")

	var buf bytes.Buffer
	var err error
	if IsPartial(r) {
		err = renderer.RenderFragment(r.Context(), &buf, fragment())
	} else {
		err = renderer.RenderPage(r.Context(), &buf, page())
	}
	if err != nil {
		if onErr != nil {
			// buf is discarded; onErr shapes the entire error response.
			onErr(w, err)
		}
		return
	}
	// Success: commit the buffered body to the wire. WriteHeader is
	// intentionally omitted here — net/http writes 200 implicitly on the
	// first w.Write, which is correct for both Fragment and Page paths.
	_, _ = buf.WriteTo(w)
}
