// Package httperr translates errors into HTTP responses by reading the
// errcat category sentinel errors carry. Adapters call Status(err) for
// the status code or Write(w, err) for a JSON {"error": "..."} body
// with that status; no per-handler/per-entity sentinel registration is
// required.
//
// Errors that don't carry an errcat category — stdlib decode errors,
// transport-level errors like *http.MaxBytesError — are caught by
// type-checks here and routed to the obviously-correct HTTP code (400
// for decode failures, 413 for body-too-large). Everything else falls
// through to 500, the same default any unrecognised error gets.
//
// # Server-data origin marker
//
// isClientDecodeError classifies errors by Go type (*time.ParseError,
// *json.SyntaxError, etc.), which cannot distinguish client-input parse
// failures from server-owned at-rest parse failures (e.g., an outbound
// SQL adapter calling time.Parse on a stored timestamp column, or
// json.Unmarshal on a stored JSON column). Without origin tagging,
// at-rest data corruption would be misclassified as HTTP 400, blaming
// the caller (#2897).
//
// So in hand-written code too: wrap every parse failure of data the server
// owns (stored values, configuration, a dependency's response) with
// [WrapServerData], or it is answered as the caller's 400. The body of such a
// 400 is a fixed message (see [Write]), but the status still blames the caller
// for the server's fault and hides it from 5xx monitoring.
//
// WrapServerData tags an error as originating from server-owned data so
// isClientDecodeError skips it and the error flows to the standard
// Internal-category flatten ("internal server error"). Generated SQL
// outbound adapters use WrapServerData around their fromDocument parse
// failures.
package httperr

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/inxpired/hexago-runtime/errcat"
)

// statusClientClosedRequest is nginx's non-standard 499 ("Client Closed
// Request"), emitted when the client cancels mid-flight (context.Canceled).
// net/http has no constant for it. It mirrors grpcerr's codes.Canceled so a
// client cancellation is distinguishable from a server crash (500) across both
// transports.
const statusClientClosedRequest = 499

// ErrBadRequest is the framework-level sentinel handlers wrap (or
// return directly) when they want an error mapped to 400 without
// declaring an entity-specific errcat sentinel. Use for generic
// per-request validation that doesn't belong to the domain — mismatched
// body/path IDs, missing required headers, etc.
var ErrBadRequest = errcat.New("bad request", errcat.BadRequest)

// serverDataError is the opaque wrapper type that WrapServerData
// attaches to errors originating from server-owned at-rest data.
// It is not exported — only the wrapper function is public, so callers
// cannot construct invalid instances.
type serverDataError struct{ cause error }

// Error returns the underlying cause's error message; the wrapper is
// transparent for display purposes but opaque for origin classification.
func (e *serverDataError) Error() string { return e.cause.Error() }

// Unwrap exposes the wrapped cause so errors.As / errors.Is continue
// to traverse the chain through the serverDataError layer.
func (e *serverDataError) Unwrap() error { return e.cause }

// WrapServerData marks err as originating from server-owned at-rest
// data (e.g., parsing a stored timestamp column, unmarshalling a stored
// JSON column). When such an error reaches Status or Write, the
// serverDataError wrapper prevents isClientDecodeError from classifying
// the parse failure as a 400 client error. Instead, the error falls
// through to the standard Internal-category path and maps to HTTP 500
// with a sanitized "internal server error" body — neither leaking the
// stored value nor blaming the caller for server-side data corruption.
//
// Generated SQL outbound adapters call WrapServerData around all
// fromDocument parse failures. Regular request-handling code should NOT
// call this function; client input errors must remain untagged so the
// type-based isClientDecodeError check still produces the correct 400.
func WrapServerData(err error) error {
	if err == nil {
		return nil
	}
	return &serverDataError{cause: err}
}

// Status reports the HTTP status code for err. The decision tree:
//
//  1. *http.MaxBytesError → 413 (body-overflow followups would otherwise
//     surface as bare "unexpected EOF" and hit the decode-error branch
//     below; check this first so the original cause wins).
//  2. Client decode errors (encoding/json parse, strconv parse, EOF on
//     a body that should have one, "json: unknown field …") → 400.
//     Catches the universal stdlib failures so handlers don't have to.
//     An EOF that also carries a non-Internal errcat category (e.g.
//     errors.Join(ErrUnavailable, *url.Error{EOF}) from a dropped peer)
//     is NOT a body error: the errcat switch below decides it (#5115).
//  3. Context sentinels: context.DeadlineExceeded → 504 (Gateway
//     Timeout), context.Canceled → 499 (client closed request). Both
//     checked before the errcat switch so a server-side timeout or a
//     client cancellation is distinguishable from an unexpected crash
//     (500). Mirrors grpcerr.Code's codes.DeadlineExceeded / Canceled
//     handling so the two transports stay in lockstep. errors.Is walks
//     the wrap chain, so fmt.Errorf("…: %w", context.DeadlineExceeded)
//     maps correctly.
//  4. errcat.CategoryOf(err) → translated to its HTTP equivalent.
//     This is where domain / port-layer errors land.
//  5. Anything else → 500.
func Status(err error) int {
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		return http.StatusRequestEntityTooLarge
	}
	if isClientDecodeError(err) {
		return http.StatusBadRequest
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return http.StatusGatewayTimeout
	}
	if errors.Is(err, context.Canceled) {
		return statusClientClosedRequest
	}
	switch errcat.CategoryOf(err) {
	case errcat.BadRequest:
		return http.StatusBadRequest
	case errcat.NotFound:
		return http.StatusNotFound
	case errcat.Conflict:
		return http.StatusConflict
	case errcat.Unauthorized:
		return http.StatusUnauthorized
	case errcat.Forbidden:
		return http.StatusForbidden
	case errcat.Unavailable:
		return http.StatusServiceUnavailable
	case errcat.Invalid:
		// Semantically-unprocessable payload (a domain rule over the whole
		// request, e.g. a batch-grid invariant violation) — 422, not 400:
		// every field parsed; the CONTENT is what the domain rejects.
		return http.StatusUnprocessableEntity
	}
	return http.StatusInternalServerError
}

// ErrorRecorder is implemented by a ResponseWriter that wants the cause of
// the error an adapter is about to encode. Write (and Record, for callers
// that build their own body) walk the writer's Unwrap chain — the same chain
// http.ResponseController follows — so a middleware-wrapped writer still
// receives it. middleware.SlogLogger's writer implements it and attaches the
// cause to the "http" access-log line of every 5xx, SERVER-SIDE ONLY: the
// client body is untouched and friendlyMessage still flattens Internal
// errors to "internal server error".
//
// Why: a 500 whose only trace was status=500 duration_ms=2 (#4775) forced a
// source-level diagnosis of a driver error that one log line would have
// named. The cause must never travel to the client; it must always reach the
// operator.
type ErrorRecorder interface {
	RecordError(err error)
}

// Record hands err to the nearest ErrorRecorder in w's Unwrap chain, if any.
// Write calls it; adapters that encode their own body (the generated HTMX
// writeError, a multi-error envelope) call it directly so their 5xx causes
// reach the access log too. A writer chain with no recorder is a no-op.
func Record(w http.ResponseWriter, err error) {
	for w != nil {
		if rec, ok := w.(ErrorRecorder); ok {
			rec.RecordError(err)
			return
		}
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return
		}
		w = u.Unwrap()
	}
}

// Write serialises err as `{"error":"…"}` with the status from Status.
// The body message is routed through friendlyMessage so bare stdlib
// errors like io.EOF surface as human-readable text instead of single-
// word Go token strings; domain / port-layer errors emit their own
// message verbatim.
//
// Text appended after a categorized sentinel is sent to the client
// (fmt.Errorf("%w: %v", sentinel, rawErr) publishes rawErr; see
// [errcat.DetailedMessage]).
//
// A *strconv.NumError, a *time.ParseError or a "json: unknown field" error
// anywhere in the chain is answered 400 with a fixed message ("invalid number
// in request", "invalid boolean in request", "invalid date or time in
// request" or "unknown field in request body"): no wrap prefix, parsed value
// or field name is sent, whatever category the chain also carries. To tell the
// caller which input was wrong, return a categorized sentinel of your own
// instead of the parse error. An untagged parse failure is still classified
// 400, so tag a parse failure of server-owned data with [WrapServerData].
func Write(w http.ResponseWriter, err error) {
	Record(w, err)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(Status(err))
	_ = json.NewEncoder(w).Encode(map[string]string{"error": friendlyMessage(err)})
}

// Message returns the sanitized, client-safe text for err — exactly the
// string Write serializes into the JSON body's "error" field, exported for
// callers that build their own response envelope around one or more errors
// instead of calling Write directly.
//
// The generated batch-grid REST handler is the motivating caller (#4228): a
// failing per-row unique-constraint probe stored the RAW repository/driver
// error into the row's structured BatchRowError and serialised it verbatim
// into the JSON envelope, bypassing friendlyMessage's Internal-category
// flatten entirely — a connection/driver failure during the probe leaked
// schema and driver detail to any authenticated caller. Routing each row's
// error through Message applies the exact same sanitization Write already
// gives every non-batch error path, without duplicating friendlyMessage's
// guards in generated code.
func Message(err error) string {
	return friendlyMessage(err)
}

// friendlyMessage rewrites low-signal stdlib error strings into
// something an API consumer can act on. Domain / port-layer sentinels
// are already human-readable, so we only intercept stdlib types whose
// raw messages leak parser internals or surface single-word Go tokens.
//
// The load-bearing information-disclosure guards are:
//
//  1. Internal-category (zero value — every uncategorised stdlib / third-party
//     / driver error) → "internal server error". Without it, a bare
//     fmt.Errorf wrapping a DB-driver string ("Error 1045: Access denied for
//     user…", "sql: database is closed") would echo straight to the client.
//
//  2. Non-Internal errcat sentinels joined with a raw transport error via
//     errors.Join (e.g. errors.Join(port.ErrUnavailable, rawDialErr)) →
//     return only the categorized sentinel's own message, not err.Error().
//     errors.Join's .Error() concatenates both halves with "\n", so the raw
//     transport string (host/IP/port/DSN detail) would leak verbatim without
//     this guard (#2870). We use errors.As to extract the Categorizer and
//     return its human-readable message; the raw joined half is discarded.
//
// Mirrors grpcerr.Status's sanitization (#1680, #2870).
func friendlyMessage(err error) string {
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		return "request body too large"
	}
	// Server-owned at-rest parse failures (WrapServerData) are 500s: never
	// blame the client's body, whatever EOF/JSON shape the cause has (#5428).
	var sde *serverDataError
	if errors.As(err, &sde) {
		return "internal server error"
	}
	if isBodyEOF(err) {
		return "request body required"
	}
	var syn *json.SyntaxError
	if errors.As(err, &syn) {
		return "invalid JSON body"
	}
	var utype *json.UnmarshalTypeError
	if errors.As(err, &utype) {
		return "type mismatch in request body"
	}
	// The remaining client decode errors are answered with a fixed message:
	// their own text carries the parsed value, and the chain above them
	// whatever the wrapping code added (#5866). Checked before the category
	// flatten below because Status answers them 400 whatever the category.
	if msg, ok := parseFailureMessage(err); ok {
		return msg
	}
	// Context sentinels carry no errcat category (CategoryOf returns
	// errcat.Internal for them), so they would fall through to the
	// "internal server error" flatten below. Guard them explicitly so
	// the body matches the status: 504 → "gateway timeout",
	// 499 → "request cancelled". Mirrors Status()'s sentinel checks
	// so code and body are always consistent (#2266).
	if errors.Is(err, context.DeadlineExceeded) {
		return "gateway timeout"
	}
	if errors.Is(err, context.Canceled) {
		return "request cancelled"
	}
	if errcat.CategoryOf(err) == errcat.Internal {
		return "internal server error"
	}
	// Non-Internal errcat category: use the categorized sentinel's own
	// message, not err.Error(). When an adapter wraps a sentinel with a
	// raw transport error via errors.Join(portSentinel, rawErr), err.Error()
	// concatenates both halves and leaks the raw transport detail (host/IP/
	// port, dial string). errors.As extracts the Categorizer, whose Error()
	// is the sentinel's human-readable message only. (#2870) categorizedMessage
	// additionally surfaces a single-wrap ": <field>" suffix so a required-field
	// error names WHICH field is missing (#3437).
	var cat errcat.Categorizer
	if errors.As(err, &cat) {
		return categorizedMessage(err, cat)
	}
	// Unreachable by construction (issue #4388): reaching this point means
	// errcat.CategoryOf(err) != errcat.Internal (checked above) — which, per
	// CategoryOf's implementation, only happens when
	// errors.As(err, &Categorizer{}) succeeds. errors.As is deterministic
	// for a given (err, target-type) pair, so the identical errors.As(err,
	// &cat) check just above has already returned in that case. There is no
	// remaining path that reaches this line. If it IS reached, CategoryOf's
	// contract has diverged from this function's local check — panic loudly
	// rather than silently leak raw err.Error() (which can include
	// DSN/transport detail per #1680/#2870/#3096/#3861) to the client.
	panic("httperr: unreachable — CategoryOf/errors.As contract diverged")
}

// parseFailureMessage returns the fixed client message for a
// *strconv.NumError, a *time.ParseError or a "json: unknown field" error in
// err's graph, and false when it holds none.
func parseFailureMessage(err error) (string, bool) {
	var numErr *strconv.NumError
	if errors.As(err, &numErr) {
		if numErr.Func == "ParseBool" {
			return "invalid boolean in request", true
		}
		return "invalid number in request", true
	}
	var timeErr *time.ParseError
	if errors.As(err, &timeErr) {
		return "invalid date or time in request", true
	}
	if hasUnknownField(err) {
		return "unknown field in request body", true
	}
	return "", false
}

// hasUnknownField reports whether any node of err's graph is the error
// json.Decoder.DisallowUnknownFields rejects with: a bare fmt.Errorf
// ("json: unknown field %q") with no typed sentinel in the standard library,
// so the stable prefix is matched. Single-wrap chains and errors.Join trees are
// both walked, as errors.As walks them (#2006, #2795).
func hasUnknownField(err error) bool {
	return walkErrors(err, func(e error) bool {
		return strings.HasPrefix(e.Error(), "json: unknown field ")
	})
}

// categorizedMessage returns the client-safe message for an error carrying a
// non-Internal errcat category. Delegates to errcat.DetailedMessage — the
// shared single-wrap detail-preserving helper grpcerr.Status also uses, so
// both transports surface the same level of detail (e.g. a missing-field
// name, #3437) for the same error (#3861).
func categorizedMessage(err error, cat errcat.Categorizer) string {
	return errcat.DetailedMessage(err, cat)
}

// isBodyEOF reports whether err is an io.EOF / io.ErrUnexpectedEOF that
// should be read as a truncated or empty CLIENT body. An EOF alongside a
// non-Internal errcat category (e.g. errors.Join(port.ErrUnavailable,
// *url.Error{EOF}) from an outbound client whose peer dropped the
// connection) is a transport failure, not a body-decode failure: the errcat
// category decides it (503), mirroring grpcerr (#5115).
func isBodyEOF(err error) bool {
	if !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return false
	}
	return errcat.CategoryOf(err) == errcat.Internal
}

// isClientDecodeError reports whether err came from decoding a client
// payload. Always 400 regardless of category.
//
// Important: errors tagged with WrapServerData are NEVER client decode
// errors, even when they wrap *time.ParseError, *json.SyntaxError, or
// other types that are otherwise matched here. Server-owned at-rest
// parse failures must map to 500 (Internal), not 400 (#2897).
func isClientDecodeError(err error) bool {
	if err == nil {
		return false
	}
	// Server-owned at-rest parse errors are explicitly marked by the
	// outbound adapter via WrapServerData. They must not be misclassified
	// as client-input errors even if their underlying type (*time.ParseError,
	// *json.SyntaxError, etc.) would otherwise match below (#2897).
	var sde *serverDataError
	if errors.As(err, &sde) {
		return false
	}
	var syn *json.SyntaxError
	var utype *json.UnmarshalTypeError
	var numErr *strconv.NumError
	var timeErr *time.ParseError
	// *time.ParseError comes from time.Parse on a malformed time query-param /
	// JSON field — a client decode failure, same class as *strconv.NumError for
	// numeric params (without this it would fall through to the 500 default).
	if errors.As(err, &syn) || errors.As(err, &utype) || errors.As(err, &numErr) || errors.As(err, &timeErr) {
		return true
	}
	if isBodyEOF(err) {
		return true
	}
	// Client error: the request named a field the server doesn't know about.
	return hasUnknownField(err)
}

// walkErrors performs a depth-first traversal of the error graph, calling
// fn for each node. Returns true as soon as fn returns true for any node.
// It handles both single-parent chains (Unwrap() error) and multi-parent
// joins (Unwrap() []error, produced by errors.Join), matching the traversal
// that errors.As and errors.Is use internally.
func walkErrors(err error, fn func(error) bool) bool {
	if err == nil {
		return false
	}
	if fn(err) {
		return true
	}
	// Multi-error (errors.Join): Unwrap() []error
	type joinUnwrapper interface {
		Unwrap() []error
	}
	if j, ok := err.(joinUnwrapper); ok {
		for _, child := range j.Unwrap() {
			if walkErrors(child, fn) {
				return true
			}
		}
		return false
	}
	// Single-parent chain: Unwrap() error
	return walkErrors(errors.Unwrap(err), fn)
}

// JSONErrors wraps the given handler so 404 (no route match) and 405
// (method not allowed) responses emitted by the stdlib net/http
// ServeMux are rewritten as JSON bodies via this package's
// conventions. The stdlib mux responds with plain-text "404 page not
// found" / "Method Not Allowed" — inconsistent with every other error
// path that flows through Write — so the wrapper re-emits them as
// `{"error":"not found"}` / `{"error":"method not allowed"}` with
// Content-Type application/json. Handler-set headers (e.g. Allow on
// 405) are preserved, except those that describe the discarded body:
// Content-Length, Content-Range, Content-Disposition, ETag and
// Last-Modified are removed, and Content-Encoding returns to the value it
// had when the request entered the wrapper, so an outer compressing
// middleware keeps its own.
//
// A 404 or 405 whose Content-Type is a JSON media type (application/json or
// a +json suffix, parameters ignored) is the handler's own answer and
// passes through unchanged (#2972, #5934).
//
// The client sees the handler's status sequence: a 1xx response such as
// 103 Early Hints is passed on at once, and the first final status wins
// (#5933). The replacement body is written once, when the handler returns
// or earlier if it flushes; whatever the handler writes for an intercepted
// response is discarded.
func JSONErrors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cw := &captureWriter{
			ResponseWriter: w,
			entryEncoding:  slices.Clone(w.Header().Values("Content-Encoding")),
		}
		next.ServeHTTP(cw, r)
		cw.finalize()
	})
}

// captureWriter is undecided until a final status arrives (1xx responses
// pass through without deciding it), and then either committed to the
// underlying writer (wroteHdr) or intercepted: a replacement is pending
// until settle writes it (replaced).
type captureWriter struct {
	http.ResponseWriter
	status    int // the intercepted status
	intercept bool
	replaced  bool
	wroteHdr  bool
	// entryEncoding is the Content-Encoding already set on entry.
	entryEncoding []string
}

// isJSONContentType reports whether v names a JSON media type:
// application/json or any +json suffix, parameters ignored.
func isJSONContentType(v string) bool {
	// ParseMediaType still returns the type when only a parameter is
	// malformed, and "" for every other error, so the error is not needed.
	mediaType, _, _ := mime.ParseMediaType(v)
	return mediaType == "application/json" || strings.HasSuffix(mediaType, "+json")
}

// WriteHeader intercepts 404 and 405 status codes emitted by the stdlib
// ServeMux (no-route / method-not-allowed), so finalize() can rewrite them
// as JSON. Interception is skipped when the handler has already set a JSON
// Content-Type — that indicates the handler itself called httperr.Write or
// wrote its own JSON response, and the message it chose must be preserved
// (#2972, #5934). The stdlib mux answers through [http.Error], which sets a
// text/plain Content-Type, so its 404/405 are still intercepted.
//
// A 1xx status other than 101 is forwarded without deciding the response.
// Calls after the first final status, forwarded or intercepted, are
// ignored.
func (c *captureWriter) WriteHeader(code int) {
	if c.wroteHdr || c.intercept {
		return
	}
	if code >= 100 && code < 200 && code != http.StatusSwitchingProtocols {
		c.ResponseWriter.WriteHeader(code)
		return
	}
	alreadyJSON := isJSONContentType(c.ResponseWriter.Header().Get("Content-Type"))
	if (code == http.StatusNotFound || code == http.StatusMethodNotAllowed) && !alreadyJSON {
		c.status = code
		c.intercept = true
		return
	}
	c.wroteHdr = true
	c.ResponseWriter.WriteHeader(code)
}

// Unwrap returns the underlying http.ResponseWriter so
// http.NewResponseController can traverse the chain to reach net.Conn
// for per-chunk write deadlines and Hijack. Without Unwrap,
// ResponseController.SetWriteDeadline returns http.ErrNotSupported for
// streaming handlers behind JSONErrors (mirrors statusWriter.Unwrap in
// middleware). Fixes #2198.
func (c *captureWriter) Unwrap() http.ResponseWriter {
	return c.ResponseWriter
}

// Flush forwards to the embedded ResponseWriter when it implements
// http.Flusher. Without this, wrapping a Flusher-capable writer in
// captureWriter erases the http.Flusher interface — Go does not promote
// Flush from the embedded http.ResponseWriter field the way method
// promotion normally works, because captureWriter shadows enough of the
// interface (WriteHeader, Write) that the concrete writer's Flush is no
// longer reachable through a plain type assertion. streaming.Shell
// gates on `w.(http.Flusher)` and returns ErrNoFlusher on failure, so every
// SSE handler behind the generated REST stack's default
// `mw(httperr.JSONErrors(restMux))` wiring silently lost streaming support.
// Mirrors recoverWriter.Flush / statusWriter.Flush in middleware
// (#2960), which fixed the identical class for the other two
// http.ResponseWriter-wrapping types. Fixes #3997. It is
// [captureWriter.FlushError] with the error dropped: when no writer
// underneath can flush nothing is flushed, though a pending 404 or 405
// replacement is still written.
func (c *captureWriter) Flush() {
	_ = c.FlushError()
}

// FlushError flushes the underlying writer through
// [http.ResponseController] and returns its error ([http.ErrNotSupported]
// when nothing underneath can flush), so a flush that did not happen is
// never reported as success (#5931).
//
// net/http sends a 200 when an unwritten response is flushed. So a pending
// replacement is written before the flush, and an undecided response counts
// as committed once a flush succeeds (#5933). A flush that fails leaves it
// undecided.
func (c *captureWriter) FlushError() error {
	c.settle()
	err := http.NewResponseController(c.ResponseWriter).Flush()
	if err == nil {
		c.wroteHdr = true
	}
	return err
}

// Write discards body bytes when the response is being intercepted; otherwise delegates to the underlying ResponseWriter.
func (c *captureWriter) Write(b []byte) (int, error) {
	if c.intercept {
		return len(b), nil
	}
	c.wroteHdr = true
	return c.ResponseWriter.Write(b)
}

// finalize runs after the handler returns.
func (c *captureWriter) finalize() {
	c.settle()
}

// settle writes the JSON replacement of an intercepted response, once. It
// does nothing for any other response.
func (c *captureWriter) settle() {
	if !c.intercept || c.replaced {
		return
	}
	c.replaced = true
	msg := "not found"
	if c.status == http.StatusMethodNotAllowed {
		msg = "method not allowed"
	}
	h := c.Header()
	// These describe the handler's body, which is discarded. No new length
	// is computed: an outer writer may compress the replacement.
	for _, name := range []string{"Content-Length", "Content-Range", "Content-Disposition", "ETag", "Last-Modified"} {
		h.Del(name)
	}
	h.Del("Content-Encoding")
	for _, v := range c.entryEncoding {
		h.Add("Content-Encoding", v)
	}
	h.Set("Content-Type", "application/json")
	c.ResponseWriter.WriteHeader(c.status)
	_ = json.NewEncoder(c.ResponseWriter).Encode(map[string]string{"error": msg})
}
