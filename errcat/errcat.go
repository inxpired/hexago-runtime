// Package errcat declares an error-category vocabulary that domain and
// port-layer code can attach to its sentinels, decoupling "what kind of
// error is this" (a port-layer concept) from "what HTTP status / gRPC
// code does it map to" (a transport-layer concept).
//
// A category is a small, transport-neutral label (BadRequest, NotFound,
// Conflict, …) that a sentinel carries with it. Each transport adapter
// owns its own translation step in runtime code: httperr maps to HTTP
// status codes, grpcerr maps to gRPC codes. New errors declared with
// errcat.New flow through every transport without per-handler wiring.
//
// Reads use Go's standard error chain: an error returned via
// fmt.Errorf("%w: …", err) still carries its category, because
// CategoryOf walks the chain via errors.As.
//
//	// Declare once with a category:
//	var ErrOrderNotFound = errcat.New("order: not found", errcat.NotFound)
//
//	// Wrap freely; the category survives:
//	if err := repo.Find(id); err != nil {
//	    return fmt.Errorf("looking up order %s: %w", id, err)
//	}
//
//	// Read at the transport boundary:
//	switch errcat.CategoryOf(err) {
//	case errcat.NotFound: …
//	}
package errcat

import (
	"errors"
	"strings"
)

// Category is a coarse classification of why an error occurred, named
// in transport-neutral terms. Adapters translate these to their own
// protocol vocabulary (HTTP status code, gRPC code).
type Category int

// Categories. Internal is the zero value so any error not explicitly
// categorised — including stdlib errors that surface through generated
// handlers — falls through to "unexpected" treatment (HTTP 500 / gRPC
// codes.Internal). The set is deliberately small; resist adding more
// without a concrete adapter need.
const (
	// Internal is the zero-value Category; adapters map it to HTTP 500 / gRPC codes.Internal.
	Internal Category = iota
	// BadRequest indicates the caller supplied an invalid request; adapters map it to HTTP 400 / gRPC codes.InvalidArgument.
	BadRequest
	// NotFound indicates the requested resource does not exist; adapters map it to HTTP 404 / gRPC codes.NotFound.
	NotFound
	// Conflict indicates a state collision (e.g. unique-constraint violation); adapters map it to HTTP 409 / gRPC codes.AlreadyExists.
	Conflict
	// Unauthorized indicates the caller is not authenticated; adapters map it to HTTP 401 / gRPC codes.Unauthenticated.
	Unauthorized
	// Forbidden indicates the caller lacks permission; adapters map it to HTTP 403 / gRPC codes.PermissionDenied.
	Forbidden
	// Unavailable signals "the dependency I tried to call is sick / not
	// reachable right now". HTTP adapters translate to 503; gRPC adapters
	// translate to codes.Unavailable. Used by the resilience package's
	// circuit-breaker fail-fast.
	Unavailable
	// Invalid indicates the request was well-formed and every field parsed,
	// but the payload as a whole violates a domain rule — semantically
	// UNPROCESSABLE rather than malformed. Adapters map it to HTTP 422 /
	// gRPC codes.InvalidArgument. Distinct from BadRequest (a field the
	// caller must fix — missing key, bad type, dangling reference) and from
	// Conflict (a state collision with an EXISTING resource, e.g. a
	// unique-constraint race). The first consumer is the batch-grid
	// submission-time invariant family (Err<Entity>BatchInvariant /
	// Err<Entity>BatchUnbalanced — an unbalanced or over-target batch is
	// unprocessable, not a conflict).
	// Appended after Unavailable so existing Category values are unchanged.
	Invalid
)

// String returns a stable lowercase label for the category, suitable for
// logs and tests. Not for end-user output — adapters should render their
// own protocol-specific text.
func (c Category) String() string {
	switch c {
	case BadRequest:
		return "bad_request"
	case NotFound:
		return "not_found"
	case Conflict:
		return "conflict"
	case Unauthorized:
		return "unauthorized"
	case Forbidden:
		return "forbidden"
	case Unavailable:
		return "unavailable"
	case Invalid:
		return "invalid"
	}
	return "internal"
}

// Categorizer is the seam transport adapters use to read an error's
// category. Any value that satisfies it — typically the type returned
// by New, but anyone can implement this in their own packages — is
// recognised by CategoryOf, including when nested inside fmt.Errorf
// wrappers (CategoryOf walks the chain via errors.As).
type Categorizer interface {
	error
	Category() Category
}

// New builds a sentinel error that carries cat. Call at package-var
// declaration time — the returned value is comparable by identity for
// errors.Is, and reports cat via the Categorizer interface.
//
//	var ErrInvalidOrderTitle = errcat.New("order: invalid title", errcat.BadRequest)
//
// Text appended after the sentinel is sent to clients. The HTTP and gRPC
// adapters send the whole err.Error() of an error that wraps the sentinel
// linearly and starts with its message (see [DetailedMessage]), so
// fmt.Errorf("%w: %v", sentinel, rawErr) publishes rawErr — hosts, IPs,
// driver text. Append only what the caller may read, such as a field name.
// To keep a cause server-side use errors.Join(sentinel, rawErr), or put the
// context in front: fmt.Errorf("dialing %s: %w", addr, sentinel).
//
// New does NOT wrap an existing error; it builds a fresh sentinel from
// msg. To attach a category to an existing chain, implement Categorizer
// directly on a wrapper type — see the package example.
func New(msg string, cat Category) error {
	return &categorizedError{msg: msg, cat: cat}
}

// CategoryOf walks err's chain (via errors.As) and returns the first
// Categorizer's category. Errors that don't carry a category — stdlib
// errors, third-party errors, plain errors.New values — return
// Internal, which adapters treat as 500 / codes.Internal.
//
// Wrapped errors propagate their category through fmt.Errorf("%w: …"):
// if a handler decorates a sentinel with request context, the category
// still surfaces.
func CategoryOf(err error) Category {
	if err == nil {
		return Internal
	}
	var c Categorizer
	if errors.As(err, &c) {
		return c.Category()
	}
	return Internal
}

// DetailedMessage returns the client-safe message for an error carrying
// cat. cat.Error() (the sentinel's own message) is always safe to
// return. When err wraps cat via a SINGLE linear fmt.Errorf("%w: <detail>",
// …) — the pattern generated presence checks use to append a missing
// field name (fmt.Errorf("%w: <field>", ErrRequiredFieldMissing)) — the
// fuller message is returned instead, so the appended detail (e.g. which
// field was missing) reaches the caller (#3437). Transport adapters
// (httperr, grpcerr) share this helper so callers get the same level of
// detail regardless of transport (#3861).
//
// Everything after the sentinel's message is therefore CLIENT-VISIBLE, and
// must never carry a raw dependency error: the check reads only the shape of
// err, not where the suffix came from or how it was formatted, and a %w
// wrap around an errors.Join whose first member is the sentinel qualifies
// too.
//
// A multi-error errors.Join(cat, rawErr) is EXCLUDED — it exposes
// Unwrap() []error, not Unwrap() error — so it collapses to cat.Error()
// and never leaks a joined raw-error half (e.g. host/IP/port detail from
// a wrapped transport error, #2870). A wrap that PREFIXES the sentinel
// (err.Error() is not a suffix-preserving extension of cat.Error(), e.g.
// fmt.Errorf("dialing %s: %w", addr, cat)) is likewise excluded.
func DetailedMessage(err error, cat Categorizer) string {
	base := cat.Error()
	if u, ok := err.(interface{ Unwrap() error }); ok && u.Unwrap() != nil {
		if full := err.Error(); len(full) > len(base) && strings.HasPrefix(full, base) {
			return full
		}
	}
	return base
}

type categorizedError struct {
	msg string
	cat Category
}

// Error returns the error message string for the categorized error.
func (e *categorizedError) Error() string { return e.msg }

// Category returns the Category label attached to this error.
func (e *categorizedError) Category() Category { return e.cat }
