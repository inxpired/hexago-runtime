// Package grpcerr translates errcat-categorised errors into gRPC
// status errors. Companion to httperr: same input vocabulary
// (errcat.Category), different output translation. Adapters call
// grpcerr.Status(err) at the handler boundary; uncategorised errors
// flow through to codes.Internal — same default httperr uses for 500.
package grpcerr

import (
	"context"
	"errors"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/inxpired/hexago-runtime/errcat"
)

// Code maps an error's errcat.Category to its gRPC code. Errors
// without a category — stdlib errors, third-party errors, plain
// errors.New values — return codes.Internal.
//
// Two stdlib context sentinel errors receive explicit translations
// before the errcat switch so that clients can distinguish a server
// deadline (codes.DeadlineExceeded) or cancellation (codes.Canceled)
// from an unexpected crash (codes.Internal). Both errors.Is checks
// walk the full wrap chain, so fmt.Errorf("…: %w", context.Canceled)
// translates correctly.
//
// gRPC has no first-class equivalents for HTTP's 413 (body too large)
// or for stdlib decode-error paths the way httperr does. Those cases
// don't surface here in practice — gRPC framing handles oversize
// payloads at the transport layer with codes.ResourceExhausted, and
// proto unmarshalling rejections come back as InvalidArgument from
// grpc-go itself before user-handler code runs.
func Code(err error) codes.Code {
	// Check context sentinels first — these are not errcat-categorised
	// but must not fall through to codes.Internal or callers lose the
	// ability to distinguish a timeout/cancellation from a crash.
	if errors.Is(err, context.DeadlineExceeded) {
		return codes.DeadlineExceeded
	}
	if errors.Is(err, context.Canceled) {
		return codes.Canceled
	}

	switch errcat.CategoryOf(err) {
	case errcat.BadRequest:
		return codes.InvalidArgument
	case errcat.NotFound:
		return codes.NotFound
	case errcat.Conflict:
		return codes.AlreadyExists
	case errcat.Unauthorized:
		return codes.Unauthenticated
	case errcat.Forbidden:
		return codes.PermissionDenied
	case errcat.Unavailable:
		return codes.Unavailable
	case errcat.Invalid:
		// Semantically-unprocessable payload (e.g. a batch-grid invariant
		// violation). gRPC has no 422 analogue; InvalidArgument is the
		// canonical "the request content is wrong" code — HTTP keeps the
		// 400 (BadRequest) vs 422 (Invalid) distinction.
		return codes.InvalidArgument
	}
	return codes.Internal
}

// Status wraps Code into a status.Error carrying err.Error() as the
// message. Returns nil for nil — handlers can return grpcerr.Status(err)
// unconditionally without a nil-check, mirroring how status.Error()
// composes with grpc-go.
//
// Information-disclosure guards (#1680, #2870, #3096):
//
//  1. Internal code (uncategorised stdlib / third-party / DB-driver error):
//     message replaced with "internal server error" so raw driver strings
//     never reach the client or otel span.
//
//  2. Non-Internal errcat sentinels joined with a raw transport error via
//     errors.Join (e.g. errors.Join(port.ErrUnavailable, rawDialErr)) →
//     use only the categorized sentinel's message via errors.As, not
//     err.Error(). errors.Join's .Error() concatenates both halves with "\n",
//     leaking internal host/IP/port detail verbatim (#2870). Mirrors
//     httperr.friendlyMessage's Categorizer extraction.
//
//  3. Context sentinels (DeadlineExceeded/Canceled) joined with a raw
//     transport error (errors.Join(ErrTimeout, rawErr)) where ErrTimeout
//     wraps context.DeadlineExceeded: Code returns codes.DeadlineExceeded
//     (errors.Is walks the chain), but errors.As(Categorizer) misses because
//     context sentinels are not errcat.Categorizer values — err.Error() would
//     fall through and leak the raw joined transport detail (host/IP/port).
//     Guard these explicitly with fixed safe messages — "deadline exceeded"
//     (the gRPC-native term for codes.DeadlineExceeded) and "request
//     cancelled". Only the latter is shared with httperr: httperr emits the
//     HTTP-semantic "gateway timeout" (504) for a deadline, whereas gRPC has
//     a first-class codes.DeadlineExceeded, so "deadline exceeded" is the
//     natural code-matching message here (#3096). These
//     guards are checked after the errcat-Categorizer path so a categorized
//     error that also happens to wrap a deadline (unlikely but possible)
//     would still use the Categorizer's human-readable message.
func Status(err error) error {
	if err == nil {
		return nil
	}
	code := Code(err)
	if code == codes.Internal {
		return status.Error(codes.Internal, "internal server error")
	}
	// For errcat-categorised errors, use errcat.DetailedMessage so a joined
	// raw transport error (errors.Join(sentinel, rawErr)) does not leak the
	// raw half, while a single linear wrap that appends a detail (e.g.
	// fmt.Errorf("%w: %s", ErrRequiredFieldMissing, field)) still reaches
	// the caller — mirroring httperr.friendlyMessage's #3437 fix so gRPC
	// callers get the same message detail REST callers do (#3861). errors.As
	// walks the chain; context sentinels (DeadlineExceeded/Canceled) are not
	// Categorizer values so they fall through to the explicit
	// context-sentinel guards below.
	var cat errcat.Categorizer
	if errors.As(err, &cat) {
		return status.Error(code, errcat.DetailedMessage(err, cat))
	}
	// Context sentinels: use fixed safe messages so a joined error like
	// errors.Join(ErrTimeout, rawTransportErr) — where ErrTimeout wraps
	// context.DeadlineExceeded — never emits the raw joined string. The
	// deadline message is "deadline exceeded" — the gRPC-native term for
	// codes.DeadlineExceeded — not httperr's HTTP-semantic "gateway timeout"
	// (504); only "request cancelled" is shared with
	// httperr.friendlyMessage's 499 message. (#3096)
	if errors.Is(err, context.DeadlineExceeded) {
		return status.Error(codes.DeadlineExceeded, "deadline exceeded")
	}
	if errors.Is(err, context.Canceled) {
		return status.Error(codes.Canceled, "request cancelled")
	}
	// Unreachable by construction (issue #4388): code != codes.Internal
	// (checked above) means either (a) Code's own context-sentinel checks
	// matched, in which case the identical errors.Is checks just above have
	// already returned, or (b) errcat.CategoryOf(err) returned a non-Internal
	// category — which, per its implementation, only happens when
	// errors.As(err, &Categorizer{}) succeeds. errors.As is deterministic for
	// a given (err, target-type) pair, so the identical errors.As(err, &cat)
	// check above has already returned in that case too. There is no
	// remaining path that reaches this line. If it IS reached, CategoryOf's
	// contract has diverged from this function's local checks — panic loudly
	// rather than silently leak raw err.Error() (which can include
	// DSN/transport detail per #1680/#2870/#3096/#3861) to the client.
	panic("grpcerr: unreachable — CategoryOf/errors.As contract diverged for " + code.String())
}
