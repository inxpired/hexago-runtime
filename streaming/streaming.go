// Package streaming provides Server-Side Rendered streaming for
// hexago handlers — the "Partial Pre-Rendering" pattern that makes a
// slow page (DB query, fan-out fetch, model inference) feel instant
// by sending the static shell to the browser immediately and pushing
// the slow content as it becomes ready.
//
// Why this is a substrate piece. Go gives us http.Flusher for free,
// but composing it with the view renderer takes care: the renderer
// emits a full document in one shot (including </body></html>), and
// the browser stops parsing once those tags arrive. The Streamer in
// this package splits the page at </body>, writes everything before
// it, flushes, and holds the closing tags until Close — so the page
// stays "open" while chunks stream in.
//
// How chunks reach the page. Each Chunk(slot, body) writes an inline
// <script> that calls a tiny runtime function injected at the top of
// the body. The runtime takes the slot id and the chunk's HTML and
// replaces the placeholder via outerHTML. Inline scripts execute in
// document order during HTML streaming, so each chunk paints the
// moment its bytes arrive — no MutationObserver, no SSE channel, no
// htmx OOB swap parsing. Works on every browser back to IE10.
//
// Why not Server-Sent Events. SSE needs a separate connection,
// per-page state on the server to route events, and a JS shim that
// hooks htmx's swap pipeline. Inline scripts in a single response
// stream achieve the same UX with a fraction of the wiring and
// without depending on htmx being loaded by the time the chunks
// arrive (the runtime is inline; htmx loads later via defer).
//
// Where to use this. Worth it whenever the slow-content path is
// >100 ms and the static shell carries non-trivial above-the-fold
// content. NOT worth it for sub-50 ms handlers (the shell-then-chunk
// dance adds two flushes and ~80 bytes of runtime — pure cost). NOT
// safe behind reverse proxies that buffer the full response before
// forwarding (some Nginx configurations); test the deploy chain.
//
// Reverse-proxy caveats. Caddy with `encode` (compression) buffers
// the response before compressing — same Cloudflare/Fastly issue
// noted in earlyhints. SSE-style streaming has the same
// problem; the workaround is the same (disable compression on
// streaming routes, or terminate compression at the edge).
package streaming

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"time"

	"github.com/inxpired/hexago-runtime/view"
)

// ChunkWriteDeadline is the per-write/flush deadline applied to each
// streaming write (Shell body flush, Chunk script write, Close suffix).
// A slow consumer that cannot accept the next chunk within this window
// will cause the write to return an error, freeing the server goroutine.
//
// The deadline is applied via [http.NewResponseController.SetWriteDeadline]
// (Go 1.20+) before each network write and reset to zero (unbounded)
// immediately after so it does not accumulate across consecutive chunks.
//
// Why not the global WriteTimeout on the http.Server? The server-level
// WriteTimeout (configured on [server.ServerConfig]) is deliberately
// left at zero (unbounded) for streaming transports — a global timeout
// kills the entire long-lived connection. ChunkWriteDeadline provides
// a tighter, per-chunk safety valve that only fires on genuinely stalled
// consumers without disrupting legitimately slow but progressing ones.
const ChunkWriteDeadline = 30 * time.Second

// ErrNoFlusher is returned by Shell when the http.ResponseWriter does
// not implement http.Flusher. Some middleware wrappers strip the
// Flusher interface; debug by checking the middleware chain.
var ErrNoFlusher = errors.New("streaming: ResponseWriter does not support http.Flusher")

// ErrMalformedShell is returned by Shell when the rendered page does
// not contain the <body> and </body> tag pair the splitter needs.
// Should be unreachable for any well-formed view.Page output —
// indicates a renderer bug or a malformed page node.
var ErrMalformedShell = errors.New("streaming: rendered page missing <body> or </body>")

// Streamer manages the open response and writes chunks. Created by
// Shell. Not safe for concurrent use — chunks are sequenced by their
// arrival in the handler. If a handler fans out work concurrently,
// it must serialize the Chunk calls itself.
type Streamer struct {
	w        http.ResponseWriter
	flusher  http.Flusher
	rc       *http.ResponseController
	renderer view.Renderer
	suffix   []byte
	nonce    string
	closed   bool
}

// shellConfig holds the optional configuration applied to Shell via
// ShellOption values. The zero value reproduces the pre-option
// behavior (no nonce), so existing callers that pass no options are
// unaffected.
type shellConfig struct {
	nonce string
}

// ShellOption configures optional behavior of Shell. Options are the
// forward-compatible way to extend Shell without breaking its call
// signature; today the only option is WithNonce.
type ShellOption func(*shellConfig)

// WithNonce sets the per-request CSP nonce emitted on the injected
// runtime <script> (written by Shell) and on every subsequent Chunk
// <script>. Pair it with a response header of the form
// `Content-Security-Policy: script-src 'nonce-<value>'` so the browser
// executes the streaming runtime while the policy can drop the broad
// 'unsafe-inline' directive. Without a nonce on the injected scripts, a
// nonce-based CSP silently blocks the __streamSlot runtime and every
// chunk script, so skeletons never get replaced (issue #3348).
//
// Supply a cryptographically random, base64-encoded value generated
// fresh per request (never a static string, which negates the CSP
// benefit). The value is HTML-escaped for the double-quoted attribute
// context before emission, so a malformed value cannot break out of the
// nonce="..." attribute; a well-formed base64 nonce passes through
// unchanged. An empty nonce (the zero value / no option) omits the
// attribute entirely — identical to the historical output.
func WithNonce(nonce string) ShellOption {
	return func(c *shellConfig) { c.nonce = nonce }
}

// scriptOpen returns the opening <script> tag for the injected runtime
// and chunk scripts, adding a nonce="..." attribute when nonce is
// non-empty. The nonce is HTML-escaped for the double-quoted attribute
// context (the same encoding view.Script uses), so a malformed value
// cannot terminate the attribute early. An empty nonce yields the bare
// "<script>" for byte-identical back-compat with pre-#3348 output.
func scriptOpen(nonce string) string {
	if nonce == "" {
		return "<script>"
	}
	return `<script nonce="` + template.HTMLEscapeString(nonce) + `">`
}

// Shell renders the page to bytes, writes everything from <html>
// through the closing of the body content (but NOT </body></html>),
// flushes so the browser starts painting, and returns a Streamer the
// handler uses to push chunks into the open document.
//
// The injected runtime (a one-function inline script) is placed
// immediately after <body> so chunks landing later can call it. No
// part of the consumer's page needs to be aware of it; the substrate
// owns that wire format.
//
// Sets Content-Type to text/html if not already set by the caller.
//
// Pass WithNonce to emit a CSP nonce on the injected runtime script (and
// on the chunk scripts written by the returned Streamer) so streaming
// works under a nonce-based Content-Security-Policy (issue #3348).
func Shell(ctx context.Context, w http.ResponseWriter, renderer view.Renderer, page view.Node, opts ...ShellOption) (*Streamer, error) {
	var cfg shellConfig
	for _, opt := range opts {
		opt(&cfg)
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		return nil, ErrNoFlusher
	}
	var buf bytes.Buffer
	if err := renderer.RenderPage(ctx, &buf, page); err != nil {
		return nil, err
	}
	full := buf.Bytes()
	// The genuine <body> open tag is the FIRST "<body" that appears AFTER
	// </head>. Anchoring the search to the post-</head> suffix avoids BOTH
	// failure modes: a stray "<body" inside the <head> (an HTML comment, a
	// data-* attribute, or any raw node in Page.Head) — which a plain Index
	// from 0 would hit (#2044 original) — AND a literal "<body" in body TEXT
	// content later in the document (e.g. "<p>The <body> tag…</p>") — which a
	// LastIndex would hit (#2044 regression). If there is no </head> (unusual
	// for a streamed shell), fall back to searching from the start.
	searchFrom := 0
	if headClose := bytes.Index(full, []byte("</head>")); headClose >= 0 {
		searchFrom = headClose + len("</head>")
	}
	rel := bytes.Index(full[searchFrom:], []byte("<body"))
	if rel < 0 {
		return nil, ErrMalformedShell
	}
	bodyOpen := searchFrom + rel
	bodyOpenEnd := bytes.IndexByte(full[bodyOpen:], '>')
	if bodyOpenEnd < 0 {
		return nil, ErrMalformedShell
	}
	bodyOpenEnd += bodyOpen + 1
	bodyClose := bytes.LastIndex(full, []byte("</body>"))
	if bodyClose < 0 || bodyClose < bodyOpenEnd {
		return nil, ErrMalformedShell
	}

	if w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
	}

	rc := http.NewResponseController(w)
	if err := withWriteDeadline(rc, func() error {
		if _, err := w.Write(full[:bodyOpenEnd]); err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "%s%s</script>", scriptOpen(cfg.nonce), runtimeJS); err != nil {
			return err
		}
		if _, err := w.Write(full[bodyOpenEnd:bodyClose]); err != nil {
			return err
		}
		flusher.Flush()
		return nil
	}); err != nil {
		return nil, err
	}

	return &Streamer{
		w:        w,
		flusher:  flusher,
		rc:       rc,
		renderer: renderer,
		suffix:   append([]byte(nil), full[bodyClose:]...),
		nonce:    cfg.nonce,
	}, nil
}

// withWriteDeadline sets a per-write deadline on rc, calls fn, then
// clears the deadline. If SetWriteDeadline is not supported by the
// underlying ResponseWriter (e.g. httptest.ResponseRecorder in unit
// tests) the ErrNotSupported error is silently ignored and fn is
// called without a deadline — graceful degradation for non-network
// writers. The deadline is always cleared in a defer so a panicking fn
// does not leave a stale deadline on the connection.
func withWriteDeadline(rc *http.ResponseController, fn func() error) error {
	_ = rc.SetWriteDeadline(time.Now().Add(ChunkWriteDeadline))
	defer func() { _ = rc.SetWriteDeadline(time.Time{}) }()
	return fn()
}

// Chunk renders body as a fragment, then writes an inline script
// that replaces the element with id == slot via outerHTML. Flushes
// so the chunk paints immediately rather than waiting for the next
// chunk to coalesce buffer bytes.
//
// Returns an error if Close has already been called or if the
// renderer fails. A renderer failure on chunk N does NOT close the
// stream — the handler may emit subsequent chunks; only Close ends
// the document.
//
// The slot id must match a placeholder rendered by Skeleton (or any
// other element with that id) in the page passed to Shell. If no
// element matches, the runtime is a silent no-op — call site bugs
// surface as "the skeleton never goes away" rather than as a server
// error.
//
// The chunk <script> carries the CSP nonce supplied to Shell via
// WithNonce (if any), matching the injected runtime script so the whole
// stream executes under a nonce-based Content-Security-Policy (#3348).
func (s *Streamer) Chunk(ctx context.Context, slot string, body view.Node) error {
	if s.closed {
		return errors.New("streaming: Chunk called after Close")
	}
	var buf bytes.Buffer
	if err := s.renderer.RenderFragment(ctx, &buf, body); err != nil {
		return err
	}
	htmlJSON, err := json.Marshal(buf.String())
	if err != nil {
		return err
	}
	slotJSON, err := json.Marshal(slot)
	if err != nil {
		return err
	}
	return withWriteDeadline(s.rc, func() error {
		if _, err := fmt.Fprintf(s.w, "%s__streamSlot(%s,%s);</script>", scriptOpen(s.nonce), slotJSON, htmlJSON); err != nil {
			return err
		}
		s.flusher.Flush()
		return nil
	})
}

// Close writes the held </body></html> suffix and flushes. Idempotent
// — calling Close twice is harmless.
//
// The handler MUST call Close after its last Chunk so the browser
// sees a well-formed document. Without it, browsers will eventually
// render whatever they have when the connection closes, but the
// missing close tags can confuse downstream tooling and skew
// performance metrics.
func (s *Streamer) Close() error {
	if s.closed {
		return nil
	}
	// Only set s.closed = true AFTER the write succeeds. Setting it before the
	// write (the original bug, issue #2045) permanently prevents the suffix
	// from being written if the write fails — any subsequent Close() call
	// sees s.closed=true and returns nil without attempting the write, leaving
	// the document without </body></html>. By setting s.closed only on success,
	// a caller can retry Close() after a transient write error.
	if err := withWriteDeadline(s.rc, func() error {
		if _, err := s.w.Write(s.suffix); err != nil {
			return err
		}
		s.flusher.Flush()
		return nil
	}); err != nil {
		return err
	}
	s.closed = true
	return nil
}

// Skeleton returns a placeholder view.Node with the given slot id
// and CSS min-height. The min-height reserves vertical space so the
// chunk arriving later doesn't shift the page layout (CLS).
//
// minHeight of 0 omits the style attribute — use when the slot's
// height is governed by surrounding CSS (e.g., a flex container with
// a fixed-height row).
//
// The element carries class "hexago-stream-skeleton" so consumers
// can style the placeholder (shimmer animation, dotted outline, etc.)
// in their own stylesheet without touching the substrate. Default
// styling is intentionally NOT shipped — every site has different
// design language and the substrate avoids the opinion.
func Skeleton(slot string, minHeight int) view.Node {
	if slot == "" {
		return view.RawHTML{}
	}
	// #2283: use html/template.HTMLEscapeString for the id HTML attribute value.
	// Splicing a JSON literal (json.Marshal) into a double-quoted HTML attribute
	// is unsafe: json.Marshal encodes `"` as `\"` (backslash-quote), but HTML
	// has no backslash escape — the parser treats the `"` as the attribute
	// terminator, breaking the id and enabling attribute injection
	// (e.g. slot `x" onmouseover="alert(1)` injects an event handler).
	//
	// The correct encoding for a double-quoted HTML attribute value is
	// html/template.HTMLEscapeString, which encodes `"` as `&quot;`, `&` as
	// `&amp;`, `<` as `&lt;`, `>` as `&gt;`. The HTML parser decodes these
	// back to the original slot string, which matches what Chunk passes to
	// document.getElementById: Chunk uses json.Marshal(slot) as a JS literal
	// whose JS evaluation also yields the original slot string — both sides
	// resolve to the same DOM id (#2283, supersedes the #2197 json.Marshal claim).
	//
	// Control-character mismatch (#2197): HTMLEscapeString does not modify
	// control characters so they appear verbatim in the attribute and also
	// in the JS-decoded slot — the #2197 invariant holds without json.Marshal.
	safeID := template.HTMLEscapeString(slot)
	if minHeight <= 0 {
		return view.RawHTML{HTML: fmt.Sprintf(`<div id="%s" class="hexago-stream-skeleton"></div>`, safeID)}
	}
	return view.RawHTML{HTML: fmt.Sprintf(`<div id="%s" class="hexago-stream-skeleton" style="min-height:%dpx"></div>`, safeID, minHeight)}
}

// runtimeJS is the inline runtime injected by Shell right after
// <body>. The single function takes the slot id and the chunk HTML
// and replaces the matching element via outerHTML. Missing slot is
// a silent no-op so a stale chunk doesn't throw.
const runtimeJS = `function __streamSlot(s,h){var e=document.getElementById(s);if(e)e.outerHTML=h;}`
