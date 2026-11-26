// Package uploads ships an opinionated HTTP handler for admin image
// upload, content-addressed storage, and the EasyMDE-shaped JSON
// response shape.
//
// Pipeline: multipart/form-data POST with `image` field → SHA-256
// hash of the bytes → key shape `{prefix}sha256/{hex}{ext}` → write
// via the project-wide Storage seam → JSON response
// `{"data":{"filePath":"<url>","link":"<url>"}}`.
//
// Why content-addressed: same bytes always produce the same key, so
// re-uploads of an image already in the bucket are no-op writes
// (S3 PUT is idempotent on identical body) and produce a stable URL
// regardless of who uploaded or when. Cuts orphan-cleanup work,
// dedup logic, and the "edit page bumped a different filename for
// the same image" surprise.
//
// Why a tiny Storage interface (not assetport.Port directly): the
// project's storage scaffold emits a richer Port interface (Upload +
// Delete + SignedUploadURL + PublicURL); the upload handler only
// needs Upload. Defining the seam as a single-method interface here
// means the project's existing Port satisfies it structurally, AND
// any project that doesn't use the storage scaffold (custom storage
// adapter, in-memory test stub) can still wire the handler with a
// tiny adapter.
//
// Security notes:
//
//   - The part Content-Type header is parsed once with
//     [mime.ParseMediaType]; a value that does not parse (a second media
//     type after a ';' or ',', a duplicate parameter, no parameter value)
//     is rejected with 400. Only the parsed canonical media type
//     ("type/subtype", lower-case) reaches the allow-list, the byte check,
//     the extension and [Storage.Upload]; the raw header is never stored.
//     Parameters are therefore dropped from the stored type:
//     "image/png; charset=binary" is stored as "image/png". This holds for
//     custom [Opts.AllowedContentTypes] too, so entries there are bare
//     media types.
//
//   - The stored object extension is always derived from that media
//     type, never from the attacker-controlled
//     multipart filename. This prevents a Content-Type:image/png +
//     filename=evil.html attack from storing an HTML object that
//     the CDN or browser would serve as executable HTML/script.
//
//   - image/svg+xml is NOT in the default allowlist. SVG files can
//     carry <script> and <foreignObject> elements that browsers
//     execute. Projects may opt in via Opts.AllowedContentTypes; the
//     handler then runs the bytes through sanitizeSVG, which strips
//     <script>/<foreignObject>/<style>, DOCTYPE/ENTITY directives,
//     processing instructions (e.g. <?xml-stylesheet?>), on* event
//     handlers, href/SMIL/CSS-url() dangerous schemes (Cf-rune and
//     control-char bypasses included), and external <use> references.
//
//   - The uploaded bytes are magic-byte checked against the declared
//     Content-Type (http.DetectContentType). Bytes that sniff as an
//     active-web type (text/html, XML) while declared as an image are
//     rejected, so an attacker cannot store executable HTML under a
//     .png key that a sniffing CDN/browser would run as script.
//
//   - Storage errors are logged server-side via Opts.Logger (when
//     non-nil); the HTTP response body carries only the generic
//     message "upload failed" — bucket names, endpoint hosts, and
//     storage request-IDs are not leaked to the client.
//
//   - Only POST is accepted. Other methods receive 405 Method Not
//     Allowed before any body parsing occurs.
package uploads

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strings"
	"unicode"

	"github.com/inxpired/hexago-runtime/htmx"
)

// DefaultMaxBytes caps the upload body at 10 MiB. Adjust via Opts on
// NewHandler. Reverse-proxy / load-balancer body-size limits are an
// independent concern — set those at the proxy layer so the handler
// never sees the over-cap bytes.
const DefaultMaxBytes int64 = 10 << 20

// DefaultPrefix is the bucket-key prefix prepended to every uploaded
// object. The trailing slash is intentional — keys take the shape
// `<prefix>sha256/<hex><ext>`.
const DefaultPrefix = "uploads/"

// DefaultBase is the path prefix RegisterRoutes mounts under when
// caller passes "" — `POST /admin/uploads`. Override per-project
// if your admin routes live under a different base (e.g. `/staff`).
const DefaultBase = "/admin"

// defaultAllowedContentTypes is the bake-in image allowlist. The
// editor's drag-drop also filters client-side; this is the
// server-side defense in depth.
//
// image/svg+xml is intentionally excluded: SVG files can embed
// <script> and <foreignObject> elements that browsers execute.
// Projects that need SVG uploads must opt in via
// Opts.AllowedContentTypes (see its doc for the REPLACE-not-add
// semantics of that field). Upload-time sanitizeSVG already strips
// every active-content vector this package hardens against
// (<script>/<foreignObject>/<style>, DOCTYPE/ENTITY directives,
// processing instructions, on* event handlers, dangerous
// href/SMIL/CSS-url() schemes, external <use> references) before
// the bytes are stored. The sanitizer keeps only SVG-namespace elements from a
// positive allow-list (XHTML iframe/embed/object/meta and unknown elements are
// dropped, #5118), but a stored SVG is still active content when opened
// directly: serve it with a restrictive Content-Security-Policy (e.g.
// "sandbox") or Content-Disposition: attachment, never from a cookie-bearing
// origin without one.
//
// Do NOT additionally route stored SVGs through
// [github.com/inxpired/hexago-runtime/richtext.Render] as a serving-time sanitizer: richtext
// builds on bluemonday's UGCPolicy, which does not permit the
// `<svg>` element at all — with goldmark's WithUnsafe() a stored
// SVG is treated as raw HTML and bluemonday drops the whole `<svg>`
// wholesale, producing a blank/garbled result on exactly the
// opted-in feature this comment is about. Serve the stored bytes
// with the stored Content-Type directly; sanitizeSVG at upload time
// is the complete defense (issue #4016).
var defaultAllowedContentTypes = []string{
	"image/png",
	"image/jpeg",
	"image/gif",
	"image/webp",
}

// Storage is the single-method seam the upload Handler depends on.
// The project's storage scaffold emits a Port interface that includes
// Upload with this exact signature, so it satisfies Storage
// structurally — no adapter needed. Projects using a custom storage
// backend can satisfy Storage with a one-method type.
//
// Returns publicURL: the URL the browser should use to fetch the
// stored object. The handler echoes this URL back to EasyMDE so the
// editor can immediately render the uploaded image inline.
type Storage interface {
	Upload(ctx context.Context, key string, r io.Reader, contentType string) (publicURL string, err error)
}

// Opts carries optional knobs for NewHandler. Zero values fall back
// to the package defaults (DefaultMaxBytes, DefaultPrefix,
// defaultAllowedContentTypes).
type Opts struct {
	// MaxBytes caps the upload body. Zero falls back to DefaultMaxBytes
	// (10 MiB). An over-cap upload is answered 413 with a fixed
	// "file too large (max N MB)" message (#5460).
	MaxBytes int64
	// Prefix is the bucket-key prefix prepended to every uploaded
	// object key. Zero falls back to DefaultPrefix ("uploads/").
	Prefix string
	// AllowedContentTypes whitelists the Content-Type values the
	// handler accepts. Empty falls back to the default image set
	// (PNG / JPEG / GIF / WebP).
	//
	// REPLACES the default set — it is NOT additive (issue #4017).
	// Setting AllowedContentTypes to just []string{"image/svg+xml"}
	// on what was otherwise a default-image uploader silently drops
	// PNG/JPEG/GIF/WebP support: every such upload then 400s. To add
	// SVG alongside the defaults, list the full set explicitly:
	//
	//	Opts{AllowedContentTypes: []string{
	//	    "image/png", "image/jpeg", "image/gif", "image/webp",
	//	    "image/svg+xml",
	//	}}
	//
	// Note: image/svg+xml is NOT in the default set because SVG can
	// carry executable script elements. sanitizeSVG runs on every
	// image/svg+xml upload before the bytes are stored (see
	// defaultAllowedContentTypes's doc for exactly what it strips) —
	// no further serve-time sanitization is needed; do NOT route
	// stored SVGs through richtext.Render (see that doc for why it
	// would silently drop the whole element instead of rendering it).
	AllowedContentTypes []string
	// Logger receives structured log entries for server-side errors
	// such as storage backend failures. When nil, errors are silently
	// discarded server-side — the HTTP response always carries only
	// a generic message that does not leak endpoint or backend detail.
	Logger *slog.Logger
}

// Handler is the EasyMDE-compatible upload handler. Wire it into a
// gated admin mux via RegisterRoutes; the editor's drag-drop / paste
// / file-picker upload paths POST to the registered route.
type Handler struct {
	storage             Storage
	maxBytes            int64
	prefix              string
	allowedContentTypes map[string]struct{}
	logger              *slog.Logger
}

// NewHandler wires the handler against a Storage backend and applies
// any Opts overrides. The returned handler is safe for concurrent
// use; the storage seam is responsible for its own concurrency.
//
// Returns nil if storage is nil — the caller wired the handler
// without a backend, and any subsequent request would panic on the
// nil dereference. Surface the misconfiguration at construction time
// instead.
func NewHandler(storage Storage, opts Opts) *Handler {
	if storage == nil {
		return nil
	}
	h := &Handler{
		storage:  storage,
		maxBytes: opts.MaxBytes,
		prefix:   opts.Prefix,
		logger:   opts.Logger,
	}
	if h.maxBytes <= 0 {
		h.maxBytes = DefaultMaxBytes
	}
	if h.prefix == "" {
		h.prefix = DefaultPrefix
	}
	allowed := opts.AllowedContentTypes
	if len(allowed) == 0 {
		allowed = defaultAllowedContentTypes
	}
	h.allowedContentTypes = make(map[string]struct{}, len(allowed))
	for _, ct := range allowed {
		h.allowedContentTypes[strings.ToLower(strings.TrimSpace(ct))] = struct{}{}
	}
	return h
}

// RegisterRoutes mounts the upload handler at `POST {base}/uploads`.
// Pass "" for base to use DefaultBase ("/admin") so the route
// becomes `POST /admin/uploads` — matching the EasyMDE init script
// the scaffold emits.
//
// The mux is the caller's choice — typically the gated htmxAdminMux
// in projects that ran `hexago scaffold auth --gate-htmx-routes`,
// otherwise the open htmxMux with a documented warning.
func (h *Handler) RegisterRoutes(mux *http.ServeMux, base string) {
	if h == nil || mux == nil {
		return
	}
	if base == "" {
		base = DefaultBase
	}
	base = strings.TrimRight(base, "/")
	mux.HandleFunc("POST "+base+"/uploads", h.handleUpload)
}

// ServeHTTP makes Handler usable with non-ServeMux routers (chi,
// gorilla, etc.) — caller mounts at their preferred path.
//
// Only POST is accepted. Other methods receive 405 Method Not Allowed
// before any body parsing occurs. When the caller's router already
// enforces method gating upstream, the 405 guard is a harmless
// redundant layer.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h == nil {
		writeError(w, "uploads handler is nil — wire it with NewHandler before mounting", http.StatusInternalServerError)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	h.handleUpload(w, r)
}

func (h *Handler) handleUpload(w http.ResponseWriter, r *http.Request) {
	// The generated htmx muxes sit behind htmx.MaxBodyBytesMiddleware (default
	// 1 MiB), whose counting reader would cut a real photo off before the
	// MaxBytesReader below is reached (#5086). Exempt THIS route only: lift the
	// global cap to this handler's own cap (Opts.MaxBytes, default 10 MiB). A
	// no-op when the middleware is not wired, when it was already configured
	// with htmx.PerPathLimit for this route, and for any request that is not
	// multipart/form-data with a boundary (RaiseBodyLimit checks the
	// Content-Type itself, so a urlencoded flood keeps the global cap, #5700).
	htmx.RaiseBodyLimit(r, h.maxBytes)
	// Refuse a non-multipart body BEFORE reading a byte of it: net/http's
	// ParseMultipartForm runs ParseForm first, which buffers a whole
	// urlencoded body, only to then return ErrNotMultipart. Answering up front
	// keeps a urlencoded flood from costing memory even where no global cap is
	// wired (#5700). Same fixed message and status as any other unreadable
	// upload.
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "multipart/form-data" {
		writeError(w, "could not read upload", http.StatusBadRequest)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, h.maxBytes)
	if err := r.ParseMultipartForm(h.maxBytes); err != nil { //nolint:gosec // G120: bounded — MaxBytesReader (line above) caps the body at h.maxBytes, which NewHandler forces positive (DefaultMaxBytes when <= 0)
		// Fixed message — the parse error can carry transport / internal
		// detail (the underlying reader's address, MaxBytesError limits)
		// that must not leak to the client. The 4xx status already tells
		// the caller this is their request's fault (#1680).
		if h.writeIfTooLarge(w, err) {
			return
		}
		writeError(w, "could not read upload", http.StatusBadRequest)
		return
	}
	// RemoveAll deletes the temp files ParseMultipartForm spills when the
	// form body exceeds the in-memory budget (maxMemory). Today those paths
	// are unreachable — MaxBytesReader caps the body at h.maxBytes which
	// equals the maxMemory argument — but the canonical defer ensures a
	// future smaller-maxMemory refactor cannot silently accumulate temp
	// files and exhaust disk (#2914).
	defer r.MultipartForm.RemoveAll() //nolint:errcheck // best-effort cleanup; no sensible error recovery here
	file, hdr, err := r.FormFile("image")
	if err != nil {
		// Fixed message — err here is typically http.ErrMissingFile, but
		// can wrap lower-level multipart parse detail; do not echo it (#1680).
		writeError(w, "missing 'image' file field", http.StatusBadRequest)
		return
	}
	defer file.Close()

	declared := hdr.Header.Get("Content-Type")
	if declared == "" {
		declared = "application/octet-stream"
	}
	// The part header is attacker-controlled. Parse it once and use only the
	// canonical media type from here on: matching a prefix of the raw value
	// and then storing the raw value let "image/png;, text/html" pass the
	// allow-list and be served as active content. The error is checked, not
	// the returned type: ParseMediaType returns a non-empty type together
	// with ErrInvalidMediaParameter.
	contentType, _, err := mime.ParseMediaType(declared)
	if err != nil || !h.contentTypeAllowed(contentType) {
		writeError(w, fmt.Sprintf("content-type %q not allowed", declared), http.StatusBadRequest)
		return
	}

	// Content-addressed key shape:
	// <prefix>sha256/<hex>[.<ext>]. Same bytes → same key → same
	// public URL, so re-uploads are idempotent and orphan-free.
	//
	// Extension is always derived from the part media type, never
	// from hdr.Filename. An attacker can set filename=evil.html while
	// sending Content-Type:image/png; using hdr.Filename would store
	// an .html object the CDN or browser would serve as executable
	// HTML/script.
	body, err := io.ReadAll(file)
	if err != nil {
		// Fixed message — a read failure here (MaxBytesError, a broken
		// connection) can surface transport-internal detail; keep the
		// client-facing text generic (#1680).
		if h.writeIfTooLarge(w, err) {
			return
		}
		writeError(w, "could not read upload bytes", http.StatusBadRequest)
		return
	}

	// SVG sanitization (#2455): when the opted-in image/svg+xml content-type
	// is accepted, strip <script>, <foreignObject>, event-handler attributes
	// (on*), and javascript:/data:/vbscript: hrefs before hashing and storing
	// the bytes. This closes the stored-XSS vector that exists when a CDN
	// serves the bucket object as image/svg+xml from a cookie-bearing origin.
	// Malformed SVG that cannot be parsed (and therefore cannot be sanitized
	// safely) is rejected with 400.
	// Magic-byte verification (#3326): the declared Content-Type is
	// attacker-controlled. Reject bytes that http.DetectContentType sniffs as
	// active-web content (text/html, XML) while the caller declared a different
	// type — the exact shape ("HTML labelled image/png") that a sniffing CDN or
	// browser would serve-and-execute under the stored .png key. Inert bytes
	// (text/plain, application/octet-stream, a real image) pass unchanged. The
	// image/svg+xml path is exempt: SVG is XML by nature and is instead hardened
	// structurally by sanitizeSVG below.
	if contentType != "image/svg+xml" && !contentBytesMatchDeclared(contentType, body) {
		writeError(w, "uploaded bytes do not match the declared content-type", http.StatusBadRequest)
		return
	}

	if contentType == "image/svg+xml" {
		sanitized, svgErr := sanitizeSVG(body)
		if svgErr != nil {
			writeError(w, "svg sanitization failed: malformed SVG", http.StatusBadRequest)
			return
		}
		body = sanitized
	}

	sum := sha256.Sum256(body)

	ext := extensionFromContentType(contentType)
	key := h.prefix + "sha256/" + hex.EncodeToString(sum[:]) + ext

	publicURL, err := h.storage.Upload(r.Context(), key, bytes.NewReader(body), contentType)
	if err != nil {
		// Log the full error server-side. Bucket names, endpoint hosts,
		// and storage request-IDs must not be leaked to the client.
		if h.logger != nil {
			h.logger.Error("uploads: storage backend error", "error", err)
		}
		writeError(w, "upload failed", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"data": map[string]string{
			"filePath": publicURL,
			"link":     publicURL, // belt-and-suspenders for EasyMDE versions that read .link
		},
	})
}

// contentTypeAllowed reports whether mediaType, the canonical media type
// returned by [mime.ParseMediaType], is on the allowlist.
func (h *Handler) contentTypeAllowed(mediaType string) bool {
	_, ok := h.allowedContentTypes[mediaType]
	return ok
}

// writeIfTooLarge answers 413 with a fixed "file too large (max N MB)"
// message when err is (or wraps) *http.MaxBytesError, and reports whether it
// did. The message is fixed -- the error text is never echoed (#1680) -- and
// carries only the configured cap (#5460).
func (h *Handler) writeIfTooLarge(w http.ResponseWriter, err error) bool {
	var mbe *http.MaxBytesError
	if !errors.As(err, &mbe) {
		return false
	}
	limit := fmt.Sprintf("%d bytes", h.maxBytes)
	if h.maxBytes >= 1<<20 {
		limit = fmt.Sprintf("%d MB", h.maxBytes>>20)
	}
	writeError(w, "file too large (max "+limit+")", http.StatusRequestEntityTooLarge)
	return true
}

// writeError emits the EasyMDE-shaped error envelope so the editor's
// upload UI can surface the failure inline.
func writeError(w http.ResponseWriter, msg string, status int) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": msg,
	})
}

// extensionFromContentType returns the object-key extension for a canonical
// media type, or "" for one it does not know.
func extensionFromContentType(mediaType string) string {
	switch mediaType {
	case "image/png":
		return ".png"
	case "image/jpeg":
		return ".jpg"
	case "image/gif":
		return ".gif"
	case "image/webp":
		return ".webp"
	case "image/svg+xml":
		return ".svg"
	default:
		return ""
	}
}

// svgDangerousElements is the set of top-level SVG element local-names that
// can carry executable code and must be stripped from an opted-in SVG upload.
// <script> executes directly; <foreignObject> embeds arbitrary HTML and is a
// common XSS vector in SVG served from a cookie-bearing origin (issue #2455).
// <style> element CSS can carry url(javascript:...) / @import url(...) payloads
// that the attribute-level filter never sees, so the whole element is dropped
// (issue #3279) — a sanitized upload SVG has no need for an embedded stylesheet.
var svgDangerousElements = map[string]bool{
	"script":        true,
	"foreignobject": true, // case-folded in the parser
	"style":         true, // CSS url(javascript:...) / @import sink (#3279)
}

// svgNamespace is the SVG XML namespace. sanitizeSVG keeps only elements whose
// namespace is empty (the undeclared-xmlns convention for stand-alone SVG
// files) or this one (#5118).
const svgNamespace = "http://www.w3.org/2000/svg"

// svgAllowedElements is the positive element allow-list (case-folded local
// names) sanitizeSVG keeps; every other element -- with its whole subtree -- is
// dropped. It replaces the former deny-list of script/foreignObject/style, which
// let XHTML-namespace iframe/embed/object/meta (and their srcdoc/data/action
// attributes) through into a same-origin stored-XSS sink (#5118). Elements
// that can carry executable code or an external browsing context (script,
// foreignObject, style, iframe, embed, object, meta, ...) are intentionally
// absent; svgDangerousElements stays as the explicit, documented subset.
var svgAllowedElements = map[string]bool{
	"svg": true, "g": true, "defs": true, "symbol": true, "use": true, "switch": true,
	"a": true, "view": true, "title": true, "desc": true, "metadata": true,
	"path": true, "rect": true, "circle": true, "ellipse": true, "line": true,
	"polyline": true, "polygon": true, "image": true,
	"text": true, "tspan": true, "textpath": true, "tref": true,
	"lineargradient": true, "radialgradient": true, "stop": true, "pattern": true,
	"clippath": true, "mask": true, "marker": true, "filter": true,
	"animate": true, "set": true, "animatetransform": true, "animatemotion": true, "mpath": true,
	"feblend": true, "fecolormatrix": true, "fecomponenttransfer": true,
	"fecomposite": true, "feconvolvematrix": true, "fediffuselighting": true,
	"fedisplacementmap": true, "fedistantlight": true, "fedropshadow": true,
	"feflood": true, "fefunca": true, "fefuncb": true, "fefuncg": true,
	"fefuncr": true, "fegaussianblur": true, "feimage": true, "femerge": true,
	"femergenode": true, "femorphology": true, "feoffset": true,
	"fepointlight": true, "fespecularlighting": true, "fespotlight": true,
	"fetile": true, "feturbulence": true,
}

// svgDroppedAttributes are attribute local-names (case-folded) that sanitizeSVG
// drops on every element: srcdoc (iframe inline document), data (object
// resource), action/formaction (form submission targets) -- none has a
// legitimate SVG use (#5118).
var svgDroppedAttributes = map[string]bool{
	"srcdoc": true, "data": true, "action": true, "formaction": true,
}

// svgAttrNamespaceAllowed reports whether an attribute namespace may be kept:
// none, or the well-known xlink / xml / xmlns / SVG namespaces (as a declared
// URI or the bare prefix Go leaves for an undeclared one). Any other namespace
// is foreign markup and is dropped (#5118).
func svgAttrNamespaceAllowed(space string) bool {
	switch strings.ToLower(space) {
	case "", "xlink", "xml", "xmlns", svgNamespace,
		"http://www.w3.org/1999/xlink", "http://www.w3.org/xml/1998/namespace",
		"http://www.w3.org/2000/xmlns/":
		return true
	}
	return false
}

// svgSMILAnimationElements is the set of SMIL animation element local-names
// (case-folded). These elements can mutate the href/xlink:href attribute of
// their target element at render time via their values=/to=/from=/by=
// attributes, bypassing static-href sanitization — a stored-XSS vector when
// the mutated value resolves to a javascript: URI (issue #2892).
//
// Strategy: strip any SMIL animation element whose attributeName targets
// href or xlink:href. Non-href SMIL animations (e.g. animating fill or
// opacity) are preserved as safe. Additionally, neutralize any
// values=/to=/from=/by= attribute on ANY SMIL animation element that
// contains a dangerous URI scheme as a belt-and-suspenders defense.
var svgSMILAnimationElements = map[string]bool{
	"animate":          true,
	"set":              true,
	"animatetransform": true, // case-folded
	"animatemotion":    true, // case-folded; rarely targets href but included for completeness
}

// svgSMILHrefAttributeNames is the set of attributeName values (case-folded)
// that identify href-targeting SMIL animations. When a SMIL element carries
// attributeName= one of these, the entire element is stripped.
var svgSMILHrefAttributeNames = map[string]bool{
	"href":       true,
	"xlink:href": true,
}

// svgSMILMutationAttrs is the set of SMIL animation attribute local-names
// (case-folded) that carry the mutated value and must be checked for dangerous
// URI schemes as a belt-and-suspenders defense.
var svgSMILMutationAttrs = map[string]bool{
	"values": true,
	"to":     true,
	"from":   true,
	"by":     true,
}

// isSchemeBypassRune reports whether r is stripped by browsers when they
// normalise a URL scheme prefix — Unicode whitespace (unicode.IsSpace) or a
// Unicode format/zero-width rune (General Category Cf: U+FEFF BOM, U+200B ZWSP,
// U+200D ZWJ, U+00AD soft hyphen). strings.TrimSpace covers only the former, so
// a BOM-prefixed "javascript:" survives a naive HasPrefix check — the bypass
// class the view/urlsafe package closed for the render path in #3196
// and that this package mirrors for the SVG upload path in #3299.
func isSchemeBypassRune(r rune) bool {
	return unicode.IsSpace(r) || unicode.Is(unicode.Cf, r)
}

// normalizeSchemeCandidate lower-cases s, drops every ASCII C0 control byte and
// DEL anywhere in the string, then left-trims Unicode whitespace and Cf-category
// runes so the subsequent scheme-prefix check operates on the value a browser
// would produce after URL normalisation. Control bytes are single-byte ASCII and
// never appear as UTF-8 continuation bytes, so the byte-wise drop is UTF-8 safe.
func normalizeSchemeCandidate(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 || c == 0x7f {
			continue // strip java<TAB>script: / \x00javascript: style interior/leading control bytes
		}
		b.WriteByte(c)
	}
	trimmed := strings.TrimLeftFunc(b.String(), isSchemeBypassRune)
	return strings.ToLower(trimmed)
}

// unwrapCSSURL strips a leading CSS url(...) wrapper (and any surrounding quote
// plus whitespace/Cf runes) from an already-normalised value so that a whole
// value of the shape url(javascript:...) or url('javascript:...') is checked on
// its inner scheme (issue #3299 SMIL-values and href variants).
func unwrapCSSURL(s string) string {
	if !strings.HasPrefix(s, "url(") {
		return s
	}
	inner := s[len("url("):]
	inner = strings.TrimPrefix(inner, "'")
	inner = strings.TrimPrefix(inner, "\"")
	return strings.TrimLeftFunc(inner, isSchemeBypassRune)
}

// isDangerousURIScheme reports whether s begins with a URI scheme that browsers
// may execute as active content. The input is normalised in-function (control
// bytes dropped, leading whitespace + Cf-category runes trimmed, lower-cased,
// and a leading CSS url() wrapper unwrapped), so callers pass the raw attribute
// value — no pre-trimming required. This closes the Cf-rune bypass (BOM-prefixed
// javascript:) and the url()-wrapped-scheme bypass (values="url(javascript:…)")
// named in issue #3299.
func isDangerousURIScheme(s string) bool {
	norm := unwrapCSSURL(normalizeSchemeCandidate(s))
	return strings.HasPrefix(norm, "javascript:") ||
		strings.HasPrefix(norm, "data:") ||
		strings.HasPrefix(norm, "vbscript:")
}

// cssHasDangerousScheme reports whether a CSS fragment — a style="" attribute
// value or the text of a <style> element — contains a script-executing URI
// scheme, including inside a url(...) wrapper (e.g. fill:url(javascript:alert(1))
// or background:url("vbscript:...")). Unlike isDangerousURIScheme it scans the
// whole fragment rather than only the prefix, because the dangerous token in CSS
// is rarely at position zero. Whitespace, ASCII control bytes, Cf-category runes,
// quotes and backslashes are collapsed away first so obfuscated variants
// (java<TAB>script:, url( 'javascript:' ), ja\vascript:) reduce to a comparable
// form before the substring scan (issue #3279).
func cssHasDangerousScheme(s string) bool {
	norm := collapseCSS(s)
	return strings.Contains(norm, "javascript:") ||
		strings.Contains(norm, "vbscript:")
}

// smilValueHasDangerousScheme reports whether a SMIL values=/to=/from=/by=
// attribute value contains a javascript:/data:/vbscript: URI scheme anywhere
// within the value, including inside a url(...) wrapper. SMIL values= is a
// semicolon-delimited keyframe list per spec (e.g.
// values="0;javascript:alert(1);0"), so the dangerous token is rarely at
// offset 0 — the same "not at position zero" obfuscation cssHasDangerousScheme
// was built to catch for style="" (#3279). isDangerousURIScheme is
// prefix-only and therefore the wrong tool here: it is correct for
// href/src/xlink:href, where the whole attribute value IS the URI, but SMIL
// mutation attributes are keyframe lists, not bare URIs. Reuses collapseCSS's
// normalisation (case-fold, drop control/whitespace/Cf/quote/backslash) so the
// same obfuscated variants cssHasDangerousScheme defeats are also caught here
// (issue #4266).
func smilValueHasDangerousScheme(s string) bool {
	norm := collapseCSS(s)
	return strings.Contains(norm, "javascript:") ||
		strings.Contains(norm, "data:") ||
		strings.Contains(norm, "vbscript:")
}

// collapseCSS lower-cases s and removes every ASCII control byte, Unicode
// whitespace/Cf rune, quote and backslash so a substring scan for a dangerous
// scheme is not defeated by benign-looking separators or simple CSS char escapes.
func collapseCSS(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range strings.ToLower(s) {
		switch {
		case r < 0x20 || r == 0x7f:
		case unicode.IsSpace(r) || unicode.Is(unicode.Cf, r):
		case r == '\'' || r == '"' || r == '\\':
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// isSameDocumentFragment reports whether an href value is a same-document
// fragment reference (starts with "#" after scheme-bypass normalisation). Used
// to constrain <use> hrefs to local fragments — an external or protocol-relative
// <use href> pulls in a remote SVG subtree (script-execution / SSRF vector,
// issue #3299).
func isSameDocumentFragment(s string) bool {
	return strings.HasPrefix(normalizeSchemeCandidate(s), "#")
}

// activeWebContentTypes is the set of http.DetectContentType results that a
// browser will parse as executable/active web content. Bytes that sniff to one
// of these while the upload declared a different type are rejected (#3326).
var activeWebContentTypes = map[string]bool{
	"text/html":       true,
	"text/xml":        true,
	"application/xml": true,
}

// contentBytesMatchDeclared reports whether the uploaded bytes are consistent
// with the declared base content-type, guarding against the "arbitrary bytes
// labelled as an image" spoof (#3326). It rejects only the concrete, exploitable
// mismatch: bytes that http.DetectContentType sniffs as an active-web type while
// the declared type is something else. Inert bytes (text/plain, octet-stream, a
// real image) are allowed so opaque/placeholder payloads and every real image
// still pass; a caller that legitimately opts an active-web type into the
// allowlist and uploads matching bytes (declared == detected) is also allowed.
func contentBytesMatchDeclared(declaredBase string, body []byte) bool {
	detected := http.DetectContentType(body)
	if i := strings.IndexByte(detected, ';'); i >= 0 {
		detected = detected[:i]
	}
	detected = strings.TrimSpace(strings.ToLower(detected))
	if !activeWebContentTypes[detected] {
		return true
	}
	return detected == declaredBase
}

// sanitizeSVG strips the active-content vectors an opted-in SVG upload can
// carry before the bytes are hashed and stored:
//
//   - <script>, <foreignObject> and <style> elements are dropped whole — the
//     first two execute code, the third can hide url(javascript:...) / @import
//     CSS sinks the attribute filter never sees (#2455, #3279).
//   - on* event-handler attributes are dropped.
//   - href/src/xlink:href values are neutralised to "#" when they carry a
//     javascript:/data:/vbscript: scheme. Detection is hardened against
//     leading whitespace, ASCII control bytes, Cf-category runes (U+FEFF BOM
//     etc.) and CSS url() wrappers (#3299).
//   - SMIL values=/to=/from=/by= values are neutralised to "#" when they carry
//     a javascript:/data:/vbscript: scheme anywhere in the semicolon-delimited
//     keyframe list, including inside a url() wrapper — not just a leading
//     scheme (#3299, #4266).
//   - SMIL animation elements (<animate>, <set>, <animateTransform>,
//     <animateMotion>) whose attributeName targets href/xlink:href OR an on*
//     event handler are stripped whole (render-time mutation vector, #2892/#3299).
//   - style="" attributes containing a dangerous CSS scheme are dropped (#3279).
//   - <use> hrefs are constrained to same-document fragments; an external or
//     protocol-relative <use href> is neutralised to "#" (#3299).
//   - xml.Directive (DOCTYPE/ENTITY) and xml.ProcInst (e.g. <?xml-stylesheet?>)
//     tokens are dropped unconditionally — a sanitized SVG needs neither, and
//     both are re-emitted verbatim by the Go encoder (#2905, #3279).
//
// Strategy: walk the XML token stream, emit each token unless it belongs to a
// blocked element subtree or is a dropped directive/PI.
//
// This neutralises the active-content vectors named in issues #2455, #2892,
// #2905, #3279, and #3299.
//
// Returns the sanitized bytes, or an error if the input is not well-formed
// XML. Callers should reject the upload on error (malformed SVG that cannot
// be parsed safely should not be stored).
func sanitizeSVG(in []byte) ([]byte, error) {
	dec := xml.NewDecoder(bytes.NewReader(in))
	dec.Strict = false // permissive; SVG files vary
	dec.AutoClose = xml.HTMLAutoClose
	dec.Entity = xml.HTMLEntity

	var out bytes.Buffer
	enc := xml.NewEncoder(&out)
	skipDepth := 0 // >0 means we are inside a blocked element subtree

	for {
		tok, err := dec.Token()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, err
		}

		switch t := tok.(type) {
		case xml.StartElement:
			localLower := strings.ToLower(t.Name.Local)
			if skipDepth > 0 {
				// Inside a blocked subtree — skip all children.
				skipDepth++
				continue
			}
			if svgDangerousElements[localLower] {
				skipDepth = 1
				continue
			}
			// Positive allow-list (#5118): drop any element outside the SVG
			// namespace (XHTML iframe/embed/object/meta, MathML, ...) and any
			// element whose local name is not a known SVG element, with its
			// whole subtree.
			if (t.Name.Space != "" && t.Name.Space != svgNamespace) || !svgAllowedElements[localLower] {
				skipDepth = 1
				continue
			}

			// SMIL animation elements: strip the entire element if attributeName
			// targets href or xlink:href (#2892). A <set attributeName="href"
			// to="javascript:..."> bypasses static-href sanitization by mutating
			// the href at render time; the only safe action is to remove the element.
			if svgSMILAnimationElements[localLower] {
				// Inspect attributeName to decide strip-vs-keep.
				var attrNameVal string
				for _, a := range t.Attr {
					if strings.ToLower(a.Name.Local) == "attributename" {
						attrNameVal = strings.ToLower(strings.TrimSpace(a.Value))
						break
					}
				}
				if svgSMILHrefAttributeNames[attrNameVal] || strings.HasPrefix(attrNameVal, "on") {
					// SMIL animation that mutates an href/xlink:href OR an on*
					// event-handler attribute at render time — strip the whole
					// subtree. The href case is #2892; the on* case (e.g. <set
					// attributeName="onload" to="alert(1)">) is #3299, where the
					// animation writes an event handler onto its target element.
					// Every on*-prefixed SVG/SMIL attributeName is an event handler,
					// so the prefix match has no legitimate collisions.
					skipDepth = 1
					continue
				}
				// Non-href SMIL animation: neutralize values/to/from/by that
				// contain dangerous URI schemes (belt-and-suspenders).
				safe := t.Attr[:0]
				for _, a := range t.Attr {
					aLocalLower := strings.ToLower(a.Name.Local)
					if strings.HasPrefix(aLocalLower, "on") || svgDroppedAttributes[aLocalLower] ||
						!svgAttrNamespaceAllowed(a.Name.Space) {
						continue
					}
					if svgSMILMutationAttrs[aLocalLower] {
						// smilValueHasDangerousScheme scans the whole value as a
						// semicolon-delimited keyframe list — not just its prefix — so
						// a values="0;javascript:alert(1);0" or values=
						// "red;url(javascript:alert(1))" mid-string payload is caught
						// too, not just a bare leading javascript:/url(javascript:...)
						// (#4266). isDangerousURIScheme (prefix-only) previously left
						// mid-string payloads unneutralized.
						if smilValueHasDangerousScheme(a.Value) {
							a.Value = "#"
						}
					}
					safe = append(safe, a)
				}
				t.Attr = safe
				if err := enc.EncodeToken(t); err != nil {
					return nil, err
				}
				continue
			}

			// Filter attributes: drop on* (event handlers), neutralize
			// javascript:/data:/vbscript: href/src values, drop style="" attrs
			// carrying a CSS url(javascript:...) sink, and constrain <use> hrefs
			// to same-document fragments.
			safe := t.Attr[:0]
			for _, a := range t.Attr {
				aLocalLower := strings.ToLower(a.Name.Local)
				if strings.HasPrefix(aLocalLower, "on") {
					// Event handler attribute — drop entirely.
					continue
				}
				if svgDroppedAttributes[aLocalLower] || !svgAttrNamespaceAllowed(a.Name.Space) {
					// srcdoc/data/action/formaction and foreign-namespace
					// attributes (#5118).
					continue
				}
				if aLocalLower == "style" {
					// CSS in a style attribute can carry url(javascript:...) or a
					// bare javascript:/vbscript: scheme the href filter never sees
					// (#3279). Drop the whole attribute when it contains one.
					if cssHasDangerousScheme(a.Value) {
						continue
					}
				}
				if aLocalLower == "href" || aLocalLower == "src" ||
					(strings.ToLower(a.Name.Space) == "xlink" && aLocalLower == "href") {
					if isDangerousURIScheme(a.Value) {
						// Dangerous URL scheme — neutralize to safe placeholder.
						a.Value = "#"
					} else if localLower == "use" && !isSameDocumentFragment(a.Value) {
						// External / protocol-relative <use href> pulls a remote SVG
						// subtree into a same-origin render — script-execution / SSRF
						// vector (#3299). Only same-document fragment refs are safe.
						a.Value = "#"
					}
				}
				safe = append(safe, a)
			}
			t.Attr = safe
			if err := enc.EncodeToken(t); err != nil {
				return nil, err
			}

		case xml.EndElement:
			if skipDepth > 0 {
				skipDepth--
				continue
			}
			if err := enc.EncodeToken(t); err != nil {
				return nil, err
			}

		case xml.Directive:
			// Drop DOCTYPE/ENTITY declarations entirely (#2905). A
			// <!DOCTYPE svg [<!ENTITY xxe SYSTEM "file:///etc/passwd">]>
			// directive is re-emitted verbatim by the Go xml encoder, leaking
			// SYSTEM/PUBLIC entity definitions and external URI references into
			// the stored SVG. Even though Go's encoder currently entity-escapes
			// references (&xxe; → &amp;xxe;), the directive itself is stored
			// and could be processed by downstream XML parsers or CDN tooling.
			// Sanitized SVG never needs a DOCTYPE or internal entity subset;
			// drop any xml.Directive token unconditionally.
			continue

		case xml.ProcInst:
			// Drop processing instructions entirely (#3279), mirroring the
			// xml.Directive drop above. A <?xml-stylesheet type="text/css"
			// href="http://attacker/evil.css"?> PI links an external stylesheet
			// into the served SVG and is re-emitted verbatim by the Go encoder —
			// the mirrored gap of the #2905 Directive fix. The XML declaration
			// (<?xml ...?>, target "xml") is also a ProcInst and is not needed by
			// a sanitized SVG, so dropping every ProcInst token is safe.
			continue

		case xml.CharData, xml.Comment:
			if skipDepth > 0 {
				continue
			}
			if err := enc.EncodeToken(t); err != nil {
				return nil, err
			}
		}
	}
	if err := enc.Flush(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// ErrMissingStorage is exposed for callers (e.g. test helpers) that
// want to assert on construction failure. Currently only NewHandler
// returns nil for this case — wrapping in a named error is reserved
// for future construction paths.
var ErrMissingStorage = errors.New("uploads: storage is nil")
