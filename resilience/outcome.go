package resilience

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// outcome is the breaker verdict for one call (H6). The zero value is
// [outcomeFailure], so an unclassified path fails safe toward tripping.
type outcome uint8

const (
	// outcomeFailure: the peer failed, or stalled past a budget the
	// breaker owns. Recorded with RecordToken(tok, false).
	outcomeFailure outcome = iota
	// outcomeSuccess: the peer answered, including a caller-class
	// rejection (a gRPC InvalidArgument, an HTTP 404). Recorded with
	// RecordToken(tok, true).
	outcomeSuccess
	// outcomeNeutral: the CALLER ended the call (cancel, or its own
	// deadline) before the peer produced a verdict. The call says nothing
	// about the peer, so the token is released with ReleaseToken: a Closed
	// breaker keeps its history untouched, a HalfOpen breaker frees the
	// probe slot and stays HalfOpen.
	outcomeNeutral
)

// String renders the verdict for test failures and debug logs.
func (o outcome) String() string {
	switch o {
	case outcomeSuccess:
		return "success"
	case outcomeNeutral:
		return "neutral"
	default:
		return "failure"
	}
}

// settle is the only place in this package, outside breaker.go, that
// settles an admission token: it turns an [outcome] into exactly one of
// RecordToken(true), RecordToken(false) or ReleaseToken. A source-scan test
// fails the build if any other non-test file mentions RecordToken,
// ReleaseToken or the token-less legacy Record and Allow (as a call or a
// method value), so a new code path cannot bypass the three-way verdict by
// those names.
func settle(b *Breaker, tok Token, o outcome) {
	switch o {
	case outcomeSuccess:
		b.RecordToken(tok, true)
	case outcomeNeutral:
		b.ReleaseToken(tok)
	default:
		b.RecordToken(tok, false)
	}
}

// deadlinePassed reports whether ctx has a deadline that is not after
// time.Now(), whether or not its timer has fired yet (the same test grpc-go
// applies when it turns a stream reset into DeadlineExceeded).
func deadlinePassed(ctx context.Context) bool {
	d, ok := ctx.Deadline()
	return ok && !d.After(time.Now())
}

// callerBudgetSpent reports whether the caller's ctx is already over:
// cancelled, expired, or past its deadline with the timer not yet fired. A
// call in that state must not take a breaker token (pre-checks), and a retry
// attempt in that state must not start (attempt >= 2 guards).
func callerBudgetSpent(ctx context.Context) bool {
	return ctx.Err() != nil || deadlinePassed(ctx)
}

// canceledOutcome is the verdict for a Canceled signal (a gRPC Canceled
// status or a context.Canceled error). It is neutral when the caller's ctx
// is over, for any reason: the caller hung up. A Canceled that arrives while
// the caller's ctx is alive came from the peer, a proxy or a local
// connection close, and is a failure.
func canceledOutcome(ctx context.Context) outcome {
	if ctx.Err() != nil {
		return outcomeNeutral
	}
	return outcomeFailure
}

// deadlineOutcome is the verdict for a DeadlineExceeded signal. It is
// neutral when the caller's own deadline is the one that expired, including
// the timer-lag window where the deadline has passed but ctx.Err() is not
// set yet (#5616). A DeadlineExceeded with the caller's deadline not reached
// is the peer's own, or the expiry of a per-attempt budget the breaker owns
// (UnaryClientDeadlineInterceptor), and is a failure.
func deadlineOutcome(ctx context.Context) outcome {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || deadlinePassed(ctx) {
		return outcomeNeutral
	}
	return outcomeFailure
}

// verdictFold folds the per-attempt verdicts of one retried call into the
// call's verdict: the last non-neutral attempt wins, and a call with no
// non-neutral attempt is neutral. A neutral attempt (cut off by the caller)
// therefore never overwrites a peer verdict an earlier attempt produced.
type verdictFold struct {
	last outcome
	seen bool
}

// observe folds one attempt's verdict in; a neutral verdict is ignored.
func (f *verdictFold) observe(o outcome) {
	if o != outcomeNeutral {
		f.last, f.seen = o, true
	}
}

// final returns the call-level verdict.
func (f *verdictFold) final() outcome {
	if !f.seen {
		return outcomeNeutral
	}
	return f.last
}

// errCallerBudgetSpent is the internal sentinel an attempt of attempt >= 2
// returns, before any I/O, when the caller's budget is spent. Both
// transports remap it before returning to the caller, so it never escapes:
// gRPC to the last real attempt's error, HTTP to the last wire error or
// response, or (when attempt 1's response was closed by a failed GetBody) the
// caller's own ctx error. It wraps [context.DeadlineExceeded] so
// [DefaultRetryable] and [GRPCRetryable] already stop on it.
var errCallerBudgetSpent = fmt.Errorf("resilience: caller budget spent before retry: %w", context.DeadlineExceeded)
