package resilience

import (
	"context"
	"io"
	"net/http"
	"time"
)

// HTTPTransportOption configures [HTTPTransport]. A nil option is skipped.
type HTTPTransportOption func(*resilientTransport)

// WithAttemptTimeout gives every attempt of an [HTTPTransport] a
// breaker-owned budget d, from the start of the attempt to the response
// headers (#5630). Each attempt gets min(d, the caller's remaining time):
// the budget arms only when the caller has strictly more time left than d
// and the request body is absent or replayable ([http.Request.GetBody]).
// When d expires first, the attempt fails with an error that
// Is([context.DeadlineExceeded]), has Timeout() true, and counts as a
// breaker FAILURE; it is not retried. The response body is never cut: the
// budget stops at the headers, and the attempt's ctx lives until the body
// is closed or read to EOF.
//
// d <= 0 switches the budget off, which is also the default when the option
// is omitted. [ContextWithAttemptTimeout] overrides it per call.
func WithAttemptTimeout(d time.Duration) HTTPTransportOption {
	return func(t *resilientTransport) { t.attemptTimeout = d }
}

// attemptTimeoutKey is the ctx key of a [ContextWithAttemptTimeout]
// override.
type attemptTimeoutKey struct{}

// ContextWithAttemptTimeout overrides the attempt budget for calls made
// under ctx, on BOTH transports: [WithAttemptTimeout] for HTTP and
// [UnaryClientDeadlineInterceptor] for unary gRPC (#5630, #5631). d <= 0
// switches the budget off for these calls. A d above the client's budget
// raises it, for an RPC known to run long. A d below the client's budget is
// IGNORED: to bound a call tighter, set a deadline on ctx, whose expiry
// reads as the caller ending the call (neutral for the breaker). A client
// whose budget is off stays off.
func ContextWithAttemptTimeout(ctx context.Context, d time.Duration) context.Context {
	return context.WithValue(ctx, attemptTimeoutKey{}, d)
}

// attemptTimeoutError is the cause of an attempt cut by the breaker-owned
// budget. Each armed attempt builds its own, and the transports compare the
// attempt ctx's cause to it by pointer, so a caller ctx that carries a value
// of the same type (a forged cause) never reads as the budget firing.
type attemptTimeoutError struct{ d time.Duration }

// Error names the budget that expired.
func (e *attemptTimeoutError) Error() string {
	return "resilience: peer did not answer within the " + e.d.String() + " attempt budget"
}

// Is reports a match for context.DeadlineExceeded only, never
// context.Canceled.
func (e *attemptTimeoutError) Is(t error) bool { return t == context.DeadlineExceeded }

// Timeout reports true, so a *url.Error wrapping it is a timeout.
func (e *attemptTimeoutError) Timeout() bool { return true }

// attemptBudget is the budget for a call under ctx, given the client's
// configured one: 0 (off) when configured <= 0 or the ctx override is <= 0,
// the override when it is above configured, configured otherwise.
func attemptBudget(ctx context.Context, configured time.Duration) time.Duration {
	if configured <= 0 {
		return 0
	}
	if o, ok := ctx.Value(attemptTimeoutKey{}).(time.Duration); ok {
		if o <= 0 {
			return 0
		}
		if o > configured {
			return o
		}
	}
	return configured
}

// callerBinds reports whether the caller's own deadline ends the attempt no
// later than a budget d would: then the budget never arms, and a stall is
// the caller's budget (neutral), as before.
func callerBinds(ctx context.Context, d time.Duration) bool {
	dl, ok := ctx.Deadline()
	return ok && time.Until(dl) <= d
}

// bodyReplayable reports whether req's body is absent or can be rebuilt by
// GetBody. A streaming body is not budgeted: cutting it mid-upload could
// not be retried and says little about the peer.
func bodyReplayable(req *http.Request) bool {
	return req.Body == nil || req.Body == http.NoBody || req.GetBody != nil
}

// attemptBody releases its attempt's ctx when the body is closed or read to
// io.EOF, whichever comes first (release is idempotent).
type attemptBody struct {
	io.ReadCloser
	release context.CancelCauseFunc
}

// Read reads the body and releases the attempt ctx at io.EOF.
func (b *attemptBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err == io.EOF {
		b.release(nil)
	}
	return n, err
}

// Close closes the body and releases the attempt ctx.
func (b *attemptBody) Close() error {
	err := b.ReadCloser.Close()
	b.release(nil)
	return err
}

// attemptRWBody is an [attemptBody] whose underlying body is also an
// io.Writer (a 101 Switching Protocols body), which it forwards.
type attemptRWBody struct {
	*attemptBody
	w io.Writer
}

// Write forwards to the upgraded body.
func (b attemptRWBody) Write(p []byte) (int, error) { return b.w.Write(p) }

// wrapAttemptBody hands rc to the caller with the attempt's ctx release
// attached: release(nil) runs on Close, and on a Read that returns io.EOF.
// If rc implements io.Writer, the wrapper forwards Write too.
func wrapAttemptBody(rc io.ReadCloser, release context.CancelCauseFunc) io.ReadCloser {
	b := &attemptBody{ReadCloser: rc, release: release}
	if w, ok := rc.(io.Writer); ok {
		return attemptRWBody{attemptBody: b, w: w}
	}
	return b
}
