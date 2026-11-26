// Package htmx provides minimal request/response primitives for htmx-backed
// HTTP handlers: detecting partial vs. full-page requests, emitting
// htmx-specific response headers, and a double-submit CSRF check.
//
// Templating is intentionally out of scope. Generated handlers pick their
// own view layer (html/template, templ, raw strings) and use the helpers
// here only for the wire-protocol-shaped bits — what htmx reads off the
// request and writes back to the response.
package htmx

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"io"
	"mime"
	"net"
	"net/http"
	"path"
	"strings"

	"github.com/inxpired/hexago-runtime/view"
)

const (
	// HeaderRequest is the htmx marker header set to "true" on every htmx XHR; use IsPartial to read it.
	HeaderRequest = "HX-Request"
	// HeaderHistoryRestoreRequest is the htmx request header set to "true" (alongside HeaderRequest) when htmx re-fetches a page on a history cache miss; the response must be a full document, so IsPartial reports false for it.
	HeaderHistoryRestoreRequest = "HX-History-Restore-Request"
	// HeaderTarget is the htmx header carrying the CSS selector of the element htmx will swap the response into.
	HeaderTarget = "HX-Target"
	// HeaderTrigger is the htmx response header that causes the browser to fire a named event after the swap.
	HeaderTrigger = "HX-Trigger"
	// HeaderRedirect is the htmx response header that instructs the browser to perform a full navigation to the given URL.
	HeaderRedirect = "HX-Redirect"
	// HeaderRefresh is the htmx response header that instructs the browser to reload the current page when set to "true".
	HeaderRefresh = "HX-Refresh"
	// HeaderCSRFToken is the htmx request header carrying the double-submit CSRF token value. #nosec G101 -- header name, not a credential value
	HeaderCSRFToken = "HX-CSRF-Token" // #nosec G101 -- header name, not a credential value
	// FormFieldCSRFToken is the request form-field name carrying the double-submit CSRF
	// token on a native (no-JS) HTML form submission. CSRFMiddleware accepts the token
	// from EITHER HeaderCSRFToken (the JS/htmx path, set by CSRFConfigScript) OR this
	// form field (the progressive-enhancement no-JS path, rendered as a hidden input by
	// the auth login/register pages — issue #1841). #nosec G101 -- form-field name, not a credential value
	FormFieldCSRFToken = "csrf_token" // #nosec G101 -- form-field name, not a credential value
)

// maxCSRFFormBytes bounds the request body CSRFMiddleware will parse on the
// no-JS form-field fallback path so reading the hidden csrf_token cannot be
// turned into an unbounded-body memory exhaustion against the unsafe-method
// endpoints (#1841). 1 MiB matches the auth scaffold's maxAuthBodyBytes; an
// htmx form payload is tiny, so this is generous while still fail-closed.
// Applied ONLY when the header is absent (the header hot path never parses
// the body, so its behavior is unchanged).
const maxCSRFFormBytes int64 = 1 << 20 // 1 MiB

// csrfCtxKey is the unexported context key under which CSRFIssueMiddleware
// stashes the per-request double-submit token. A dedicated unexported type
// prevents collisions with other packages' context values.
type csrfCtxKey struct{}

// WithCSRFToken returns a child context carrying tok under the CSRF token
// key. CSRFIssueMiddleware uses it so a downstream handler can read the
// active token (via CSRFTokenFromContext) and render it into a hidden form
// field for the no-JS double-submit path (#1841).
func WithCSRFToken(ctx context.Context, tok string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, csrfCtxKey{}, tok)
}

// CSRFTokenFromContext returns the double-submit CSRF token stashed in ctx by
// CSRFIssueMiddleware, or "" when none is present. Handlers that render a
// native HTML form (e.g. the auth login/register pages) read this and embed it
// as a hidden <input name="csrf_token"> so a no-JS submit carries the token
// CSRFMiddleware then validates against the cookie (#1841). Nil-safe.
func CSRFTokenFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if v, ok := ctx.Value(csrfCtxKey{}).(string); ok {
		return v
	}
	return ""
}

// createOptionsCtxKey keys the per-render map of SSR-ready create-form ref
// options in the request context. A dedicated unexported type
// prevents collisions with other packages' context values.
type createOptionsCtxKey struct{}

// WithCreateOptions returns a child context carrying the first page of each
// same-context ref target's <select> options, keyed by the referencing field's
// snake name. The generated list handler resolves these from the ref-label
// Options() call it already makes and stashes them here so <Entity>CreateForm
// can SSR real <option>s into the native id-carrier <select> at the initial GET
// — a functional no-JS create picker instead of a <select> stuck on "Loading
// options…" until htmx fires (the typeahead combobox still enhances on top when
// JS is present, swapping in the ?q=-narrowed set). Nil-safe.
func WithCreateOptions(ctx context.Context, opts map[string][]view.SelectOption) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, createOptionsCtxKey{}, opts)
}

// CreateOptionsFromContext returns the SSR create-form ref options stashed by
// WithCreateOptions, or nil when none are present (the create form then keeps
// its "Loading options…" placeholder — the pre-#4 no-JS behavior). Nil-safe.
func CreateOptionsFromContext(ctx context.Context) map[string][]view.SelectOption {
	if ctx == nil {
		return nil
	}
	opts, _ := ctx.Value(createOptionsCtxKey{}).(map[string][]view.SelectOption)
	return opts
}

// lockedDefaultsCtxKey keys the per-render map of server-resolved
// `default_from` values for a context-locked create render. A dedicated
// unexported type prevents collisions with other packages' context values.
type lockedDefaultsCtxKey struct{}

// WithLockedDefaults returns a child context carrying the server-resolved
// `default_from` values for a CONTEXT-LOCKED create render, keyed by the
// declaring field's form-input (snake) name. When a create form arrives with
// a locked parent ref (the `?<ref>=<id>` embed param or the
// `__hexago_lock_<ref>` 422 re-render marker) the locked field renders
// read-only — no combobox — so the client-side pick-fill that normally copies
// the picked option's data-df-* values can never fire. The generated handler
// resolves each `default_from: <locked_ref>.<target_field>` from the locked
// target row instead and stashes the values here; <Entity>CreateForm reads
// them back with LockedDefaultsFromContext to seed the declaring inputs'
// value= — a DEFAULT the operator can still overtype. Nil-safe.
func WithLockedDefaults(ctx context.Context, vals map[string]string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, lockedDefaultsCtxKey{}, vals)
}

// LockedDefaultsFromContext returns the server-resolved locked-create
// `default_from` values stashed by WithLockedDefaults, or nil when none are
// present (an unlocked render — the declaring inputs then seed nothing and
// the combobox client-side pick-fill remains the only fill path). Nil-safe.
func LockedDefaultsFromContext(ctx context.Context) map[string]string {
	if ctx == nil {
		return nil
	}
	vals, _ := ctx.Value(lockedDefaultsCtxKey{}).(map[string]string)
	return vals
}

// lockedDefaultLabelsCtxKey keys the per-render map of server-resolved display
// LABELS that accompany a REF-declaring `default_from` seed (WithLockedDefaults
// carries the id, this carries the label). A dedicated unexported type prevents
// collisions with other packages' context values.
type lockedDefaultLabelsCtxKey struct{}

// WithLockedDefaultLabels returns a child context carrying the server-resolved
// display LABELS for a context-locked create render's REF-declaring
// `default_from` seeds, keyed by the declaring field's form-input (snake) name.
// A ref-declaring `default_from` (validation rule 5 — the target field is a ref
// to the same entity, e.g. `line_item.order_id ← shipment_id.order_id`) seeds
// a COMBOBOX, not a plain input: WithLockedDefaults carries the resolved id
// (the combobox's data-selected) and this carries the matching human label (its
// data-selected-label), so the picker shows the name — never the raw id — before
// its async /options load, and permanently when the seeded row is outside the
// first options page. The grid render path resolves the same value+label pair
// (batch<Rel>GridDefaults); this is the single-form mirror. Nil-safe.
func WithLockedDefaultLabels(ctx context.Context, labels map[string]string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, lockedDefaultLabelsCtxKey{}, labels)
}

// LockedDefaultLabelsFromContext returns the server-resolved locked-create ref
// seed LABELS stashed by WithLockedDefaultLabels, or nil when none are present
// (a scalar-only or unlocked render — the combobox then falls back to the raw
// id and upgrades the label itself on its /options load). Nil-safe.
func LockedDefaultLabelsFromContext(ctx context.Context) map[string]string {
	if ctx == nil {
		return nil
	}
	labels, _ := ctx.Value(lockedDefaultLabelsCtxKey{}).(map[string]string)
	return labels
}

// listWindowCtxKey keys the current list-render pagination window. A dedicated
// unexported type prevents collisions with other packages' context values.
type listWindowCtxKey struct{}

// ListWindow is the offset-pagination window for one list render: the current
// page Offset, the raw row Count the handler fetched (the cursor-peek total,
// BEFORE trimming to the page — so Count > PageSize signals a next page), and
// the page-size window PageSize. It is stashed by the generated list handler /
// ListPage and read back by <Entity>ListFragment so the prev/next strip renders
// INSIDE the swapped list region (#3460).
type ListWindow struct {
	Offset   int
	Count    int
	PageSize int
}

// WithListWindow returns a child context carrying the offset-pagination window
// for the current list render. The generated list handler (fragment path) and
// <Entity>ListPage stash the same offset / cursor-peek count / page-size window
// they already derive from the request here; <Entity>ListFragment reads it back
// with ListWindowFromContext and renders the prev/next strip as a child of the
// swapped #<entities> region — so a filter, sort, or mutation htmx swap replaces
// the strip with a fresh, filter-aware one instead of leaving a stale offset nav
// as an outside-the-region sibling (#3460). Nil-safe.
func WithListWindow(ctx context.Context, w ListWindow) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, listWindowCtxKey{}, w)
}

// ListWindowFromContext returns the offset-pagination window stashed by
// WithListWindow and true, or a zero ListWindow and false when none is present
// (a direct <Entity>ListFragment call — e.g. a unit test — then renders no
// pagination strip). Nil-safe.
func ListWindowFromContext(ctx context.Context) (ListWindow, bool) {
	if ctx == nil {
		return ListWindow{}, false
	}
	w, ok := ctx.Value(listWindowCtxKey{}).(ListWindow)
	return w, ok
}

// embedHiddenColCtxKey keys the snake name of the ref column the current list
// render must DROP because it is constant in this context — the child's
// ref back to the parent whose by-parent section is being rendered. A dedicated
// unexported type prevents collisions with other packages' context values.
type embedHiddenColCtxKey struct{}

// WithEmbedHiddenCol returns a child context carrying the snake name of the ref
// column to DROP for the current list render (FIX-B). On a parent detail page
// the embedded by-parent child table repeats the child's ref back to THIS
// parent in every row — a constant value (always this parent), pure noise — so
// <Entity>ListFragment computes the column to drop from the request's by-parent
// path (<Entity>EmbedHiddenCol) and stashes it here; <Entity>ItemFragment reads
// it back with EmbedHiddenColFromContext and wraps that column's cell in
// view.ShowIf(false, …) so it renders to nothing (the matching header cell is
// dropped the same way, keeping columns aligned). This mirrors the
// WithListWindow pattern: threading the value through ctx keeps every generated
// builder signature unchanged, so a regen-owned handler never mismatches a
// frozen views.go's arity. An empty col (the entity's own list page, where the
// ref varies) drops nothing. Nil-safe.
func WithEmbedHiddenCol(ctx context.Context, col string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, embedHiddenColCtxKey{}, col)
}

// EmbedHiddenColFromContext returns the snake name of the ref column to drop for
// the current list render, stashed by WithEmbedHiddenCol, or "" when none is
// present (a plain list page, a direct <Entity>ItemFragment call, or a frozen
// views.go that predates FIX-B) — in which case every column is kept. Nil-safe.
func EmbedHiddenColFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	col, _ := ctx.Value(embedHiddenColCtxKey{}).(string)
	return col
}

// embedSectionTitleCtxKey keys the lowercased display title of the parent
// detail-page section the current embed fragment renders into. A dedicated
// unexported type prevents collisions with other packages' context values.
type embedSectionTitleCtxKey struct{}

// WithEmbedSectionTitle returns a child context carrying the lowercased
// display title of the parent detail-page section the current ?embed=1
// fragment renders into. A parent's NAMED has_many
// section ("Reports" — Employee's direct reports) lazy-loads the child's
// own by-parent fragment, whose empty state otherwise names the child
// ENTITY ("No employees yet" under a section titled Reports). The regen-owned by-parent handler stashes the
// section title here for embed requests; <Entity>ListFragment reads it back
// with EmbedSectionTitleFromContext to phrase the empty-state copy after
// the SECTION ("No reports yet"). Mirrors the WithListWindow /
// WithEmbedHiddenCol pattern: threading through ctx keeps every generated
// builder signature unchanged, so a regen-owned handler never mismatches a
// frozen views.go's arity (an older frozen ListFragment simply never reads
// it). Nil-safe.
func WithEmbedSectionTitle(ctx context.Context, title string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, embedSectionTitleCtxKey{}, title)
}

// EmbedSectionTitleFromContext returns the lowercased embed-section title
// stashed by WithEmbedSectionTitle and true, or "" and false when none is
// present (the entity's own list page, a filter refresh, or a handler that
// predates this seed) — the empty-state copy then keeps the entity's own
// name. Nil-safe.
func EmbedSectionTitleFromContext(ctx context.Context) (string, bool) {
	if ctx == nil {
		return "", false
	}
	title, ok := ctx.Value(embedSectionTitleCtxKey{}).(string)
	if title == "" {
		return "", false
	}
	return title, ok
}

// embedOriginCtxKey keys the "this render was requested BY a parent document"
// flag. A dedicated unexported type prevents collisions with other packages'
// context values.
type embedOriginCtxKey struct{}

// WithEmbedOrigin returns a child context recording whether the current render
// was requested by ANOTHER document — a parent detail page's ?embed=1 by-parent
// child section or its ?chip=1 association chip — rather than by the entity's
// own page (issue #4146). The generated by-parent handler stashes it; row-level
// controls rendered into that fragment read it back with EmbedOriginFromContext
// to mark their own mutation requests as embed-originated, so the SERVER can
// answer their failures inline (writeFragmentError, no HX-Retarget) instead of
// retargeting a #<entity>-form-errors slot the requesting parent document does
// not carry — the retarget htmx 1.9.12 crashes on (`undefined.classList`),
// swallowing the error entirely. Mirrors the WithListWindow /
// WithEmbedHiddenCol / WithEmbedSectionTitle pattern: threading the value
// through ctx keeps every generated builder signature unchanged, so a
// regen-owned handler never mismatches a frozen views.go's arity. Nil-safe.
func WithEmbedOrigin(ctx context.Context, embed bool) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, embedOriginCtxKey{}, embed)
}

// EmbedOriginFromContext reports whether the current render was requested by a
// parent document, as stashed by WithEmbedOrigin. Returns false when no flag is
// present — the entity's own list/detail page, a filter refresh, a direct
// builder call in a unit test, or a handler that predates the seed — so the
// default stays the own-page posture. Nil-safe.
func EmbedOriginFromContext(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	embed, _ := ctx.Value(embedOriginCtxKey{}).(bool)
	return embed
}

// IsPartial reports whether r was issued by htmx and wants a fragment.
// Handlers use this to decide between returning a full HTML page (direct
// navigation) and a fragment (htmx swap).
//
// A history cache-miss restore (Back/Forward after the snapshot was evicted)
// is re-fetched by htmx with BOTH HX-Request and HX-History-Restore-Request
// set to "true" and expects a full document it swaps into the body; answering
// it with a fragment leaves an unstyled shell-less page, so IsPartial reports
// false for it (#5424).
func IsPartial(r *http.Request) bool {
	if r.Header.Get(HeaderHistoryRestoreRequest) == "true" {
		return false
	}
	return r.Header.Get(HeaderRequest) == "true"
}

// Target returns the DOM id htmx will swap the response into. Empty when
// unset; handlers may use it to pick a differently-shaped fragment.
func Target(r *http.Request) string {
	return r.Header.Get(HeaderTarget)
}

// Trigger sets HX-Trigger so the client fires a named event after swap.
// Multiple calls append with commas; htmx parses the comma-separated form.
func Trigger(w http.ResponseWriter, event string) {
	if cur := w.Header().Get(HeaderTrigger); cur != "" {
		w.Header().Set(HeaderTrigger, cur+", "+event)
		return
	}
	w.Header().Set(HeaderTrigger, event)
}

// Redirect instructs htmx to perform a full browser navigation by setting the
// HX-Redirect header. htmx ignores the response body. The caller must not call
// WriteHeader before Redirect, and may set additional response headers
// (e.g. via [Trigger]) after Redirect because headers are not committed until
// WriteHeader is called or the first byte is written.
func Redirect(w http.ResponseWriter, url string) {
	w.Header().Set(HeaderRedirect, url)
}

// Refresh instructs htmx to reload the current page by setting the
// HX-Refresh header. Like [Redirect], the response body is irrelevant to the
// client. The caller may set additional response headers (e.g. via [Trigger])
// after Refresh because no WriteHeader call is made here.
func Refresh(w http.ResponseWriter) {
	w.Header().Set(HeaderRefresh, "true")
}

// bodyLimitKey is the unexported context key under which MaxBodyBytesMiddleware
// stores its per-request limit tracker.  A dedicated unexported type prevents
// collisions with context values from other packages.
type bodyLimitKey struct{}

// bodyLimitTracker records how many bytes have been read from the wrapped body
// and whether the limit was exceeded.  It is stored in context so that
// downstream handlers — including generated HTMX create/update handlers — can
// detect an over-limit body even after CSRFMiddleware's no-JS PostFormValue
// call has already consumed the body (and thus made r.ParseForm a no-op that
// hides the MaxBytesError, #2964 extension).
type bodyLimitTracker struct {
	io.ReadCloser
	limit    int64
	read     int64
	exceeded bool
}

// Read implements io.Reader with a byte-count cap; it sets exceeded when the
// limit is reached and returns MaxBytesError on all subsequent reads.
func (b *bodyLimitTracker) Read(p []byte) (n int, err error) {
	if b.exceeded {
		return 0, &http.MaxBytesError{Limit: b.limit}
	}
	remaining := b.limit - b.read
	if remaining <= 0 {
		// Exactly limit bytes have been delivered. Probe the underlying
		// reader before declaring the body over-limit: a body of exactly
		// limit bytes must reach a natural EOF, and only a further byte
		// proves it is too large (#5425).
		var probe [1]byte
		pn, perr := b.ReadCloser.Read(probe[:])
		if pn > 0 {
			b.exceeded = true
			return 0, &http.MaxBytesError{Limit: b.limit}
		}
		return 0, perr
	}
	// Allow reading up to remaining+1 bytes so the underlying reader can report
	// a natural EOF when the body is exactly at the limit.
	// Written as remaining < len(p) rather than len(p) > remaining+1 so a
	// limit of math.MaxInt64 cannot wrap remaining+1 negative and panic the
	// slice below.
	if remaining < int64(len(p)) {
		p = p[:remaining+1]
	}
	n, err = b.ReadCloser.Read(p)
	b.read += int64(n)
	if b.read > b.limit {
		// Truncate n to exactly the allowed bytes and set exceeded.
		n = int(remaining)
		b.read = b.limit
		b.exceeded = true
		err = &http.MaxBytesError{Limit: b.limit}
	}
	return n, err
}

// BodyLimitExceeded reports whether the MaxBodyBytesMiddleware body limit was
// exceeded for the current request.  It returns false when the context carries
// no limit tracker (i.e. MaxBodyBytesMiddleware was not wired or the method
// was safe).  Downstream handlers call this INSTEAD of relying on r.ParseForm
// returning a MaxBytesError, because when CSRFMiddleware's no-JS PostFormValue
// call has already triggered the limit and set r.PostForm to non-nil,
// r.ParseForm becomes a no-op that returns nil — hiding the error (#2964-ext).
func BodyLimitExceeded(ctx context.Context) bool {
	if t, ok := ctx.Value(bodyLimitKey{}).(*bodyLimitTracker); ok {
		return t.exceeded
	}
	return false
}

// isMultipartForm reports whether r declares a multipart/form-data body with a
// boundary. It gates every body-limit raise: a raised cap is meant for a file
// upload, and other body types (a urlencoded form flood, JSON) are parsed
// fully into memory by net/http, so they keep the global cap.
func isMultipartForm(r *http.Request) bool {
	mt, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return err == nil && mt == "multipart/form-data" && params["boundary"] != ""
}

// RaiseBodyLimit lifts the per-request cap that MaxBodyBytesMiddleware
// installed to limit bytes, for ONE route that legitimately takes a larger
// body (a file upload, #5086). A handler calls it with its own declared cap
// (the route's configured maximum, never a client-supplied number) before
// reading the body; every other route keeps the global cap.
//
// It only ever raises, and only for a multipart/form-data request that
// carries a boundary: a limit at or below the current one, a request of any
// other Content-Type (a urlencoded body is buffered whole by net/http, so
// raising for it would defeat the global cap), a request with no tracker
// (middleware not wired, safe method, or the global cap disabled with a zero
// limit), and a body that has already tripped the limit (an upstream
// pre-parse such as CSRFMiddleware's no-JS PostFormValue consumed it) are all
// no-ops. It reports whether the cap was raised. The handler must still bound
// its own read (http.MaxBytesReader at the same limit) so the larger cap is
// enforced by the route and not left unbounded.
//
// This is the interim, handler-side route to a bigger upload cap, for apps
// whose MaxBodyBytesMiddleware wiring predates [PerPathLimit]; once the wire
// site passes PerPathLimit the middleware raises the cap itself.
func RaiseBodyLimit(r *http.Request, limit int64) bool {
	t, ok := r.Context().Value(bodyLimitKey{}).(*bodyLimitTracker)
	if !ok || t.exceeded || limit <= t.limit || !isMultipartForm(r) {
		return false
	}
	t.limit = limit
	return true
}

// BodyLimitOption configures [MaxBodyBytesMiddleware]. Build one with
// [PerPathLimit].
type BodyLimitOption func(*bodyLimitConfig)

// bodyLimitConfig is the resolved option set of one MaxBodyBytesMiddleware.
type bodyLimitConfig struct {
	paths []pathBodyLimit
}

// pathBodyLimit is one PerPathLimit entry: a cleaned path prefix and the cap
// that applies beneath it.
type pathBodyLimit struct {
	prefix string
	limit  int64
}

// PerPathLimit raises the body cap that [MaxBodyBytesMiddleware] applies to
// multipart/form-data requests whose URL path is prefix or lies beneath it
// (matched on a path-segment boundary, so "/admin/uploads" matches
// "/admin/uploads" and "/admin/uploads/x" but not "/admin/uploads-old"). Every
// other path, and every non-multipart body on this path, keeps the global
// limit, so one upload route can take a large file without widening the
// denial-of-service surface of the rest of the mux (#5086).
//
// The value is operator configuration, never taken from the request. Name the
// exact route (for example the editor's "/admin/uploads"), not a broad prefix
// such as "/admin". The option only raises: a bytes value at or below the
// global limit, a prefix that is not an absolute path, and a non-positive
// bytes value are ignored. A path that is not already in cleaned form (it
// holds "." or ".." segments or a doubled slash) never matches. The route's
// handler must still bound its own read (http.MaxBytesReader at the same
// size).
func PerPathLimit(prefix string, bytes int64) BodyLimitOption {
	// Resolve outside the closure: the option may be applied by several
	// MaxBodyBytesMiddleware constructions, and the closure must not write to
	// its captured parameters.
	clean := strings.TrimRight(prefix, "/")
	return func(c *bodyLimitConfig) {
		if clean == "" || clean[0] != '/' || bytes <= 0 {
			return
		}
		c.paths = append(c.paths, pathBodyLimit{prefix: clean, limit: bytes})
	}
}

// limitFor returns the cap for r: the largest matching PerPathLimit when r is
// a multipart request on a matching clean path and it exceeds global, else
// global.
func (c *bodyLimitConfig) limitFor(r *http.Request, global int64) int64 {
	if len(c.paths) == 0 || !isMultipartForm(r) {
		return global
	}
	p := r.URL.Path
	if path.Clean(p) != strings.TrimSuffix(p, "/") && p != "/" {
		return global
	}
	best := global
	for _, pl := range c.paths {
		if pl.limit > best && (p == pl.prefix || strings.HasPrefix(p, pl.prefix+"/")) {
			best = pl.limit
		}
	}
	return best
}

// MaxBodyBytesMiddleware wraps the request body of every method except
// GET/HEAD/OPTIONS (so POST, PUT, PATCH and DELETE) with a counting reader
// capped at limit bytes and records the outcome in the request context.
// Wire this OUTSIDE (i.e. before) CSRFMiddleware so that chunked form
// submissions with empty-pair padding ("csrf=X&&&&&…") cannot bypass an
// operator's tighter limit via the PostForm.Encode() under-count (#2964
// extension).  Safe methods (GET/HEAD/OPTIONS) pass through untouched.
// A zero or negative limit disables the middleware (pass-through).
//
// The tracker stored in context via [BodyLimitExceeded] is the mechanism
// downstream HTMX handlers use to detect an over-limit body even after the
// body has been fully consumed by an upstream pre-parse (e.g. CSRFMiddleware's
// no-JS r.PostFormValue call).
//
// Optional [BodyLimitOption] values refine the cap per route; today that is
// [PerPathLimit], which gives one upload route a larger multipart cap while
// every other route keeps limit. Existing one-argument calls are unchanged.
func MaxBodyBytesMiddleware(limit int64, opts ...BodyLimitOption) func(http.Handler) http.Handler {
	var cfg bodyLimitConfig
	for _, o := range opts {
		if o != nil {
			o(&cfg)
		}
	}
	return func(next http.Handler) http.Handler {
		if limit <= 0 {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case http.MethodGet, http.MethodHead, http.MethodOptions:
				next.ServeHTTP(w, r)
				return
			}
			tracker := &bodyLimitTracker{ReadCloser: r.Body, limit: cfg.limitFor(r, limit)}
			r.Body = tracker
			r = r.WithContext(context.WithValue(r.Context(), bodyLimitKey{}, tracker))
			next.ServeHTTP(w, r)
		})
	}
}

// CSRFMiddleware enforces a double-submit cookie check: unsafe methods
// must present the named cookie's value via EITHER the HX-CSRF-Token header
// (the JS/htmx path, set by CSRFConfigScript) OR the csrf_token form field
// (the no-JS progressive-enhancement path — a native HTML form submit that
// carries the token as a hidden input; issue #1841). Safe methods
// (GET/HEAD/OPTIONS) pass through untouched.
//
// This is a minimal starting point — it relies on the cookie being set
// elsewhere (e.g. on login, or by CSRFIssueMiddleware on a safe-method GET).
// Session-bound rotation and SameSite tuning are the application's
// responsibility.
//
// Read order: the header is checked first (the htmx hot path), then the form
// field. The form field is read with r.PostFormValue, which parses the body
// (application/x-www-form-urlencoded or multipart) without consuming the
// query string — so a downstream handler's own r.PostFormValue / r.FormValue
// calls still see the parsed form. Only when neither carries a non-empty
// value is the request rejected.
func CSRFMiddleware(cookieName string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case http.MethodGet, http.MethodHead, http.MethodOptions:
				next.ServeHTTP(w, r)
				return
			}
			ck, err := r.Cookie(cookieName)
			if err != nil || ck.Value == "" {
				http.Error(w, "csrf: missing token cookie", http.StatusForbidden)
				return
			}
			// Prefer the header (JS/htmx). Fall back to the hidden form field
			// for native no-JS submits (#1841). r.PostFormValue parses the
			// body lazily and caches it on r, so the handler downstream still
			// reads the same parsed form.
			token := r.Header.Get(HeaderCSRFToken)
			if token == "" {
				// No-JS fallback: read the hidden form field. Bound the body
				// first so the parse can't be weaponized into an unbounded
				// allocation (#1841). The downstream handler re-applies its own
				// MaxBytesReader; the stricter of the two wins.
				r.Body = http.MaxBytesReader(w, r.Body, maxCSRFFormBytes)
				// ParseForm (not PostFormValue) so an over-cap body is
				// distinguishable from an absent token: PostFormValue swallows
				// the MaxBytesError and a valid-token form larger than the cap
				// would be misreported as "missing token" (#5426).
				if perr := r.ParseForm(); perr != nil {
					var mbe *http.MaxBytesError
					if errors.As(perr, &mbe) {
						http.Error(w, "csrf: request body too large", http.StatusRequestEntityTooLarge)
						return
					}
				}
				// ParseForm leaves r.PostForm non-nil (empty) for multipart
				// bodies, so PostFormValue would never parse them: parse the
				// multipart body explicitly. The 1 MiB cap above bounds it, so
				// nothing spills to disk.
				if mt, _, merr := mime.ParseMediaType(r.Header.Get("Content-Type")); merr == nil && mt == "multipart/form-data" {
					//nolint:gosec // G120: r.Body is already wrapped in http.MaxBytesReader(maxCSRFFormBytes) above; gosec cannot see through the nested block.
					if perr := r.ParseMultipartForm(maxCSRFFormBytes); perr != nil {
						var mbe *http.MaxBytesError
						if errors.As(perr, &mbe) {
							http.Error(w, "csrf: request body too large", http.StatusRequestEntityTooLarge)
							return
						}
						// Other parse errors fall through: token stays "" -> 403.
					}
				}
				token = r.PostFormValue(FormFieldCSRFToken)
			}
			if token == "" {
				http.Error(w, "csrf: missing token header", http.StatusForbidden)
				return
			}
			if subtle.ConstantTimeCompare([]byte(token), []byte(ck.Value)) != 1 {
				http.Error(w, "csrf: token mismatch", http.StatusForbidden)
				return
			}
			// Publish the validated token to the downstream handler so a
			// POST-answered page (the no-JS full-page re-render of a refused
			// create/edit form) renders its hidden csrf_token field and
			// logout form with the live token instead of "" (#5275). Only
			// CSRFIssueMiddleware stashed it before, and only on safe methods.
			next.ServeHTTP(w, r.WithContext(WithCSRFToken(r.Context(), token)))
		})
	}
}

// CSRFIssueMiddleware mints and Set-Cookies the named double-submit CSRF
// token on safe-method requests (GET/HEAD/OPTIONS) when the request does
// not already carry a non-empty cookie of that name. It is the
// auth-independent companion to [CSRFMiddleware]: a project that wires
// CSRFMiddleware but never runs `hexago scaffold auth` (whose login
// handler sets the cookie) otherwise has no code path that issues the
// cookie at all, so every POST/PUT/DELETE form 403s out of the box with
// "csrf: missing token cookie" (#1087). Wrapping the htmx mux with this
// issuer in front of CSRFMiddleware closes that gap while leaving the
// double-submit verification (still done by CSRFMiddleware) unchanged.
//
// The cookie:
//   - Is NOT HttpOnly so the page's configRequest script (see
//     [CSRFConfigScript]) can read it and replay it as the
//     HX-CSRF-Token request header on unsafe methods.
//   - Is SameSite=Strict — the token is read and replayed only by the
//     same-origin page script, never by a cross-site navigation, so
//     Strict is safe and strictly stronger.
//   - Has Secure set dynamically: true when the request is served over
//     TLS (r.TLS != nil) or behind an HTTPS-terminating reverse proxy
//     (X-Forwarded-Proto: https header); false otherwise. This allows
//     HTTP-only dev and staging environments to function without a
//     Secure-only cookie being silently dropped by the browser (#1332).
//   - Carries no MaxAge (session cookie): it lives for the browser
//     session, which is the correct lifetime for a stateless
//     double-submit token with no server-side store.
//
// Issuance is idempotent and coexists with the auth scaffold's
// login-time setCSRFCookie: when the auth cookie is present this
// middleware is a no-op (the cookie-present branch), so wiring it
// unconditionally on the htmx mux is safe for both auth and no-auth
// projects. The 16-byte (128-bit) token is sufficient for a
// double-submit pattern where the only requirement is unpredictability.
//
// crypto/rand failure (kernel entropy exhausted — extremely rare) is
// not fatal: the request proceeds without a freshly issued cookie. The
// subsequent unsafe request will then be rejected by CSRFMiddleware
// (fail-closed), never silently let through.
func CSRFIssueMiddleware(cookieName string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case http.MethodGet, http.MethodHead, http.MethodOptions:
				if ck, err := r.Cookie(cookieName); err != nil || ck.Value == "" {
					if tok := newCSRFToken(); tok != "" {
						http.SetCookie(w, &http.Cookie{ //nolint:gosec // G124: double-submit CSRF token must be JS-readable (HttpOnly=false by design, #1332); Secure tracks the request scheme and SameSite is Strict
							Name:     cookieName,
							Value:    tok,
							Path:     "/",
							HttpOnly: false, // must be JS-readable so configRequest can replay it as a header
							Secure:   isSecureRequest(r),
							SameSite: http.SameSiteStrictMode,
						})
						// Prevent intermediaries from caching a response that sets a
						// freshly-minted per-session CSRF token: a cached response
						// bearing a specific token would let it be replayed to a
						// different client, breaking the double-submit guarantee.
						w.Header().Set("Cache-Control", "private, no-store")
						// Expose the freshly-minted token to downstream handlers so a
						// no-JS page (auth login/register) can render it as a hidden
						// form field for the native-submit double-submit path (#1841).
						r = r.WithContext(WithCSRFToken(r.Context(), tok))
					}
				} else {
					// Cookie already present (repeat GET): expose its value so the
					// rendered hidden form field matches the cookie the browser will
					// resend on submit (#1841).
					r = r.WithContext(WithCSRFToken(r.Context(), ck.Value))
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

// CSRFIssueOpts carries optional hardening knobs for [CSRFIssueMiddlewareWithOpts].
// Zero values fall back to the defaults used by [CSRFIssueMiddleware].
type CSRFIssueOpts struct {
	// TrustedProxyCIDRs is the set of IP ranges whose X-Forwarded-Proto header
	// is trusted when determining whether to set Secure=true on the issued
	// CSRF cookie. When non-nil and non-empty, X-Forwarded-Proto is only
	// honoured if the request's remote address falls within one of the
	// listed CIDRs. When empty or nil the behaviour matches the zero-value
	// CSRFIssueMiddleware: X-Forwarded-Proto is trusted unconditionally
	// (backward-compatible default, adequate for the standard Hexago
	// deployment where only the Caddy reverse proxy reaches the app and
	// its outgoing X-Forwarded-Proto is authoritative — issue #2456).
	//
	// Typical values: []string{"127.0.0.1/32", "::1/128", "10.0.0.0/8"}
	// for a Kubernetes / Docker deployment where only the ingress controller
	// pod CIDR can reach the app server.
	TrustedProxyCIDRs []string
}

// CSRFIssueMiddlewareWithOpts is CSRFIssueMiddleware with hardening options.
// Use when you want to restrict X-Forwarded-Proto trust to a known proxy CIDR
// (issue #2456 — defense-in-depth against a privileged MitM on the
// proxy→app hop spoofing X-Forwarded-Proto: http to downgrade the Secure
// flag on the CSRF cookie).
//
// When opts.TrustedProxyCIDRs is empty the behavior is identical to
// CSRFIssueMiddleware (unconditional X-Forwarded-Proto trust). A non-empty
// list containing an invalid CIDR panics at construction rather than being
// dropped, because a silently shrunken list could become empty and so trust
// X-Forwarded-Proto from anyone (#5427).
func CSRFIssueMiddlewareWithOpts(cookieName string, opts CSRFIssueOpts) func(http.Handler) http.Handler {
	nets := parseCIDRs(opts.TrustedProxyCIDRs)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case http.MethodGet, http.MethodHead, http.MethodOptions:
				if ck, err := r.Cookie(cookieName); err != nil || ck.Value == "" {
					if tok := newCSRFToken(); tok != "" {
						http.SetCookie(w, &http.Cookie{ //nolint:gosec // G124: double-submit CSRF token must be JS-readable (HttpOnly=false by design, #1332); Secure tracks the trusted-proxy scheme and SameSite is Strict
							Name:     cookieName,
							Value:    tok,
							Path:     "/",
							HttpOnly: false, // must be JS-readable
							Secure:   isSecureRequestWithTrust(r, nets),
							SameSite: http.SameSiteStrictMode,
						})
						w.Header().Set("Cache-Control", "private, no-store")
						r = r.WithContext(WithCSRFToken(r.Context(), tok))
					}
				} else {
					r = r.WithContext(WithCSRFToken(r.Context(), ck.Value))
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

// parseCIDRs parses a list of CIDR strings into *net.IPNet values. Returns nil
// when the input is empty. An entry that fails to parse panics naming the
// entry: dropping it silently would shrink (or empty) the allow-list, and an
// empty list means "trust X-Forwarded-Proto from anyone", so a typo such as
// "10.0.0/8" would quietly disable the #2456 hardening (#5427). The panic
// fires at wire time (middleware construction), i.e. at process start.
func parseCIDRs(cidrs []string) []*net.IPNet {
	if len(cidrs) == 0 {
		return nil
	}
	out := make([]*net.IPNet, 0, len(cidrs))
	for _, c := range cidrs {
		_, ipNet, err := net.ParseCIDR(c)
		if err != nil {
			panic(fmt.Sprintf("htmx: CSRFIssueOpts.TrustedProxyCIDRs: invalid CIDR %q: %v", c, err))
		}
		out = append(out, ipNet)
	}
	return out
}

// isSecureRequestWithTrust reports whether the request is over a secure channel.
// When trustedNets is non-empty, X-Forwarded-Proto is only honoured if the
// request's remote address falls within one of the trusted CIDRs.
// When trustedNets is empty, X-Forwarded-Proto is trusted unconditionally
// (backward-compatible behavior of isSecureRequest).
func isSecureRequestWithTrust(r *http.Request, trustedNets []*net.IPNet) bool {
	if r.TLS != nil {
		return true
	}
	if !strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		return false
	}
	// X-Forwarded-Proto is https.
	if len(trustedNets) == 0 {
		// No allowlist configured — unconditionally trust (backward-compatible).
		return true
	}
	// Only trust the header if the request originated from a trusted proxy.
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr // bare IP (no port) — try parsing as-is
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	for _, n := range trustedNets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// isSecureRequest reports whether the request was received over a secure
// channel: either a direct TLS connection (r.TLS != nil) or via an
// HTTPS-terminating reverse proxy that sets X-Forwarded-Proto: https.
// Used to determine the Secure attribute of the CSRF cookie so that
// HTTP-only dev/staging environments aren't broken by a Secure-only cookie
// being silently dropped by the browser (#1332).
//
// X-Forwarded-Proto is trusted unconditionally here. Use
// [CSRFIssueMiddlewareWithOpts] with TrustedProxyCIDRs to restrict trust to
// known proxy IP ranges (issue #2456 — defense-in-depth hardening).
func isSecureRequest(r *http.Request) bool {
	// strings.EqualFold handles the uppercase "HTTPS" variant emitted by some
	// reverse proxies (AWS ALB, some Apache configs). The template-side sibling
	// (auth/htmx/handler.go.tmpl) already uses EqualFold; this keeps them in
	// sync (#1671).
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

// newCSRFToken returns a 128-bit hex token, or "" on the (rare)
// crypto/rand failure so callers can fail closed.
func newCSRFToken() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return ""
	}
	return hex.EncodeToString(b)
}

// HTMLErrorMiddleware wraps the htmx mux so that error responses on
// htmx partial requests are visible to the user. Without this, htmx 1.9
// silently discards non-2xx response bodies — a CSRF 403, unmatched-route
// 404, or server 500 produces zero user feedback (form appears to submit,
// nothing happens). 401 and 403 are special cases that must keep their real
// status rather than being rewritten to 200 (see below).
//
// Behavior per status code, for HX-Request: true calls only:
//   - 401: sets HX-Redirect to loginURL and returns 200 with an empty body.
//     htmx follows HX-Redirect as a full browser navigation, sending the user
//     to the login page. loginURL must be an absolute path or full URL. When
//     the downstream 401 already carries its own non-empty HX-Redirect (a
//     peer service's peersession.Gate answers with its mount-prefixed
//     <prefix>/auth/login), that value is kept and loginURL is only the
//     fallback (#5070).
//   - 403: passed through verbatim (real status, headers, and body) rather
//     than rewritten to 200. This mirrors the generated writeError's
//     401+403 carve-out (#2835) — a CSRF reject is the common 403 source,
//     and clients, monitors, or tests keying on 403 must still observe it.
//   - 3xx carrying a Location header (302 from AuthRedirect on an expired
//     session, 303 after a mutation): translated to 200 with HX-Redirect set
//     to the Location, so htmx performs a full navigation instead of
//     swapping a "Found" error box into the target (#5114). The redirect
//     body, Location, Content-Length and Content-Type are dropped; other
//     headers (e.g. Set-Cookie) are kept, and a downstream HX-Redirect wins.
//     304 and a 3xx without Location pass through verbatim.
//   - 404, 500 (and any other status >= 400 except 401 and 403): rewrites the
//     response to 200 with HX-Reswap: innerHTML and an HTML error-message
//     fragment, replacing the target's content with a visible error message
//     so the user knows something went wrong. When the downstream handler
//     declared Content-Type: text/html (e.g. the generated writeError's
//     escaped `<div class="error">…</div>`), that body is embedded verbatim
//     rather than re-escaped, so its markup is not double-escaped into
//     visible literal tags (#3289); a plain-text body is HTML-escaped. A text/html
//     body that is a complete document (opens with <!doctype or <html) is NOT
//     embedded: it would nest a second app shell in the swap target, so the
//     status text is used instead (#5299).
//
// Non-HX-Request calls (direct navigation) pass through untouched — the
// application's existing full-page error rendering (or the Go default
// plain-text handler) applies as before.
//
// Usage: wrap the htmx mux with HTMLErrorMiddleware as the outermost layer,
// outside CSRFIssueMiddleware and CSRFMiddleware:
//
//	htmxMux = htmx.HTMLErrorMiddleware("/login")(htmxMux)
func HTMLErrorMiddleware(loginURL string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Only intercept htmx partial (XHR) requests. Direct navigation
			// passes through to the application's own full-page error handling.
			if r.Header.Get(HeaderRequest) != "true" {
				next.ServeHTTP(w, r)
				return
			}
			// Buffer the downstream response so we can inspect the status code
			// before committing to the client.
			buf := &responseBuffer{header: make(http.Header)}
			next.ServeHTTP(buf, r)

			status := buf.status
			if status == 0 {
				status = http.StatusOK
			}

			switch {
			case status == http.StatusUnauthorized:
				// Session expired / not authenticated: redirect to login.
				// HX-Redirect causes htmx to perform a full browser navigation,
				// which is the correct UX (the user must re-authenticate).
				// A downstream layer (peersession.Gate on a peer service, whose
				// login lives under a mount prefix) may already have set its own
				// HX-Redirect; that one is authoritative, loginURL is only the
				// fallback (#5070).
				dest := loginURL
				if ds := buf.header.Get(HeaderRedirect); ds != "" {
					dest = ds
				}
				w.Header().Set(HeaderRedirect, dest)
				w.WriteHeader(http.StatusOK)
				// Body is intentionally empty; htmx ignores it on HX-Redirect.

			case status == http.StatusForbidden:
				// #2835 parity: 403 (e.g. the CSRF reject) must keep its real
				// status so clients/monitors/tests keying on 403 still see it
				// — mirroring the generated writeError's 401+403 carve-out.
				// Pass the downstream 403 response through verbatim instead
				// of rewriting it to 200.
				copyHeader(w.Header(), buf.header)
				w.WriteHeader(status)
				_, _ = io.WriteString(w, buf.body.String())

			case status >= 300 && status < 400 && status != http.StatusNotModified &&
				buf.header.Get("Location") != "":
				// A redirect (the auth scaffold's AuthRedirect answers an
				// expired session with a 302, a mutation may answer 303). htmx's
				// XHR would follow it invisibly and swap the destination page
				// into the target, so translate it into HX-Redirect — a full
				// browser navigation — and drop the redirect body (#5114).
				// Other headers (notably Set-Cookie) are preserved.
				copyHeader(w.Header(), buf.header)
				loc := w.Header().Get("Location")
				w.Header().Del("Location")
				w.Header().Del("Content-Length")
				w.Header().Del("Content-Type")
				if w.Header().Get(HeaderRedirect) == "" {
					w.Header().Set(HeaderRedirect, loc)
				}
				w.WriteHeader(http.StatusOK)

			case status >= 400:
				// Any other error: rewrite as a 200 with an HTML error fragment.
				// HX-Reswap: innerHTML replaces the target's content with the
				// error message rather than appending it or performing an
				// out-of-band swap — the safest generic target.
				w.Header().Set("HX-Reswap", "innerHTML")
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.WriteHeader(http.StatusOK)
				errMsg := strings.TrimSpace(buf.body.String())
				// #3289: a downstream handler that declared Content-Type:
				// text/html already produced an escaped, styled fragment — e.g.
				// the generated writeError's
				// `<div class="error" role="alert">…</div>` — so embed it
				// verbatim. Re-escaping such a body would double-escape the
				// fragment's own tags into visible literal text (the user would
				// see `&lt;div…&gt;` rendered as plain characters). A plain-text
				// body (Go's default http.Error, or an unset Content-Type) is
				// HTML-escaped so raw text can never inject markup.
				//
				// #5299: but a COMPLETE document (a full styled 404 page, an app
				// shell) is not a fragment: embedded in the swap target it
				// nests a second <html>/sidebar/topbar inside a list region or
				// modal. A body that opens with <!doctype or <html is replaced
				// by the status text; handlers answer an htmx request with a
				// fragment (IsPartial) to show their own message.
				if errMsg == "" || (bufferedBodyIsHTML(buf.header) && bodyIsFullDocument(errMsg)) {
					errMsg = html.EscapeString(http.StatusText(status))
				} else if !bufferedBodyIsHTML(buf.header) {
					errMsg = html.EscapeString(errMsg)
				}
				_, _ = fmt.Fprintf(w, `<div class="htmx-error" data-status="%d">%s</div>`,
					status, errMsg)

			default:
				// 2xx: copy the buffered response verbatim.
				copyHeader(w.Header(), buf.header)
				w.WriteHeader(status)
				_, _ = io.WriteString(w, buf.body.String())
			}
		})
	}
}

// bufferedBodyIsHTML reports whether the buffered downstream response
// declared an HTML body via its Content-Type header. HTMLErrorMiddleware
// trusts such a body as already-escaped markup and embeds it verbatim rather
// than re-escaping it (#3289); a body with any other — or an absent —
// Content-Type is treated as plain text and HTML-escaped. The prefix match
// tolerates the conventional "; charset=utf-8" suffix.
func bufferedBodyIsHTML(header http.Header) bool {
	ct := strings.ToLower(strings.TrimSpace(header.Get("Content-Type")))
	return strings.HasPrefix(ct, "text/html")
}

// bodyIsFullDocument reports whether an HTML body is a complete document
// rather than a fragment: after leading whitespace it opens with a doctype or
// an <html> root, matched case-insensitively. (#5299)
func bodyIsFullDocument(body string) bool {
	head := strings.ToLower(strings.TrimSpace(body))
	return strings.HasPrefix(head, "<!doctype") || strings.HasPrefix(head, "<html")
}

// responseBuffer is a minimal http.ResponseWriter that buffers the response
// status, headers, and body so HTMLErrorMiddleware can inspect and rewrite
// the response before committing it to the real writer.
type responseBuffer struct {
	status int
	header http.Header
	body   strings.Builder
}

// Header returns the response header map, satisfying http.ResponseWriter.
func (rb *responseBuffer) Header() http.Header { return rb.header }

// WriteHeader records the status code, satisfying http.ResponseWriter.
// Only the first call takes effect; subsequent calls are ignored.
func (rb *responseBuffer) WriteHeader(code int) {
	if rb.status == 0 {
		rb.status = code
	}
}

// Write appends b to the response body buffer, satisfying http.ResponseWriter.
func (rb *responseBuffer) Write(b []byte) (int, error) {
	return rb.body.Write(b)
}

// copyHeader copies all values from src to dst. Used by HTMLErrorMiddleware
// to forward the buffered response headers to the real writer on the 2xx path.
func copyHeader(dst, src http.Header) {
	for k, vv := range src {
		for _, v := range vv {
			dst.Add(k, v)
		}
	}
}

// CSRFConfigScript returns the inline JavaScript that wires htmx's
// configRequest event so every unsafe (POST/PUT/DELETE) htmx request
// carries the double-submit token as the HX-CSRF-Token header, read
// from the named cookie issued by [CSRFIssueMiddleware] (or the auth
// scaffold's login handler). Assign the returned string to
// view.Script{Body: ...} in the page <head> so [CSRFMiddleware] lets
// same-origin htmx submissions through out of the box (#1087).
//
// The script is self-contained (no dependency on htmx beyond the
// htmx:configRequest event it listens for), cookieName is embedded as a
// JS string literal AND as a JS RegExp pattern. The RegExp embedding uses
// [jsRegexpEscape] so metacharacter-bearing cookie names (e.g. "my.session+v2")
// do not corrupt the pattern — an unescaped dot or plus would either match
// the wrong cookie or never match, silently breaking CSRF protection (#2005).
// The body never contains the substring "</script>" so it is safe to drop
// verbatim into an inline <script> element.
//
// The listener attaches to document, NOT document.body: htmx:configRequest
// bubbles up to document, and document is non-null even while the parser is
// still inside <head>. Binding to document.body instead threw
// "Cannot read properties of null" whenever the script sat in <head> (before
// <body> was parsed), so the listener never registered and every unsafe htmx
// request went out without HX-CSRF-Token → 403. Attaching to document makes
// the script placement-independent (works in <head> or end-of-<body>).
func CSRFConfigScript(cookieName string) string {
	// HeaderCSRFToken is embedded as a single-quoted JS string literal.
	// cookieName is embedded BOTH as a single-quoted JS string literal (the
	// c('...') argument passed to the cookie-reader function at call time,
	// where it is just a value) and inside new RegExp('(^| )'+n+'=([^;]+)')
	// (where it is a regex pattern). The caller passes the regexp-escaped
	// form as the literal so the emitted source can be validated exactly.
	//
	// The cookie-reader function c(n) receives n at runtime from the call
	// site, so only the call-site literal c('<name>') needs jsRegexpEscape.
	// jsSingleQuote is applied on top for the surrounding JS-string quoting.
	return fmt.Sprintf(`(function(){function c(n){var m=document.cookie.match(new RegExp('(^| )'+n+'=([^;]+)'));return m?decodeURIComponent(m[2]):'';}document.addEventListener('htmx:configRequest',function(e){var v=e.detail.verb?e.detail.verb.toUpperCase():'GET';if(v!=='GET'&&v!=='HEAD'&&v!=='OPTIONS'){e.detail.headers['%s']=c('%s');}});})();`,
		jsSingleQuote(HeaderCSRFToken), jsSingleQuote(jsRegexpEscape(cookieName)))
}

// jsSingleQuote escapes a string for safe embedding inside a
// single-quoted JavaScript string literal. The following characters can
// break out of or corrupt the literal and are escaped:
//   - backslash (the JS escape introducer)
//   - single-quote (the literal delimiter)
//   - newline (\n) — terminates a JS single-quoted string literal
//   - carriage-return (\r) — terminates a JS single-quoted string literal
//
// The CSRF cookie / header names are constants with none of the above,
// so this is defence-in-depth for a future non-default caller, not a hot path.
func jsSingleQuote(s string) string {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\', '\'':
			out = append(out, '\\', s[i])
		case '\n':
			out = append(out, '\\', 'n')
		case '\r':
			out = append(out, '\\', 'r')
		default:
			out = append(out, s[i])
		}
	}
	return string(out)
}

// jsRegexpEscape escapes a string for safe embedding as a literal pattern
// inside a JavaScript RegExp constructor (new RegExp(...)). All characters
// that have special meaning in a JS regex are prefixed with a backslash so
// the pattern matches the literal string rather than acting as a quantifier,
// anchor, group, character-class, or alternation.
//
// Escaped metacharacters: \ ^ $ . | ? * + ( ) { } [ ]
//
// Used by [CSRFConfigScript] to escape cookieName before embedding it in
// new RegExp('(^| )'+n+'=([^;]+)') — without escaping, a name like
// "my.session+v2" would make the dot match any character and the plus
// quantify the "n" character, potentially matching the wrong cookie or
// never matching at all (#2005).
func jsRegexpEscape(s string) string {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\', '^', '$', '.', '|', '?', '*', '+', '(', ')', '{', '}', '[', ']':
			out = append(out, '\\', s[i])
		default:
			out = append(out, s[i])
		}
	}
	return string(out)
}
