package resilience

import (
	"context"
	"errors"
	"net/http"
	"time"
)

// classifyHTTP decides the breaker verdict of one HTTP attempt (H6). ctx is
// the CALLER's context for the attempt, never the attempt ctx a
// [WithAttemptTimeout] budget arms (that budget's own expiry is judged
// before this function is reached); resp and err are what the base
// transport returned.
//
//   - err == nil and status < 500: success (4xx included, even if ctx died
//     after the headers arrived: the peer answered).
//   - err == nil and status >= 500: failure.
//   - the caller's ctx is over and err is [context.Cause] of it: neutral.
//     http.Transport returns the cause, not the sentinel, so a caller ctx
//     built with WithTimeoutCause / WithCancelCause (e.g. the eventbus
//     handler timeout) would otherwise read as a peer failure. This rule is
//     checked FIRST: a cause may itself wrap Canceled or DeadlineExceeded
//     (errgroup cancels with the first sibling error), and the kind rules
//     below would misread it. A peer error that merely Is a sentinel under a
//     plain cancel is not the cause and falls to the kind rules.
//   - errors.Is(err, context.Canceled): neutral when the caller's ctx is
//     over, failure when it is alive.
//   - errors.Is(err, context.DeadlineExceeded): neutral when the CALLER's
//     deadline expired (timer fired, or passed with the timer lagging),
//     failure otherwise. net/http's own timeouts (ResponseHeaderTimeout, dial
//     timeouts) implement Is(DeadlineExceeded), so with the caller alive they
//     are a stall past a budget the transport owns: a failure.
//   - anything else: failure. This includes net/http's unexported "net/http:
//     request canceled", which [http.Client] with a Timeout can produce when
//     its legacy Request.Cancel timer beats the ctx timer (the transport
//     chain is not a recognised *http.Transport): rare, fail-safe, only the
//     caller's own Client.Timeout can cause it, and deliberately not
//     string-matched.
func classifyHTTP(ctx context.Context, resp *http.Response, err error) outcome {
	if err == nil {
		if resp != nil && resp.StatusCode >= 500 {
			return outcomeFailure
		}
		return outcomeSuccess
	}
	// The cause rule runs first: net/http returns context.Cause(ctx), which
	// may itself wrap Canceled or DeadlineExceeded (an errgroup cancels with
	// the first error), and the kind checks below would misread it.
	if ctx.Err() != nil && errors.Is(err, context.Cause(ctx)) {
		return outcomeNeutral
	}
	if errors.Is(err, context.Canceled) {
		return canceledOutcome(ctx)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return deadlineOutcome(ctx)
	}
	return outcomeFailure
}

// errBodyNotRetryable is the internal sentinel doAttempt returns when
// the request carries a body without [http.Request.GetBody] AND we'd
// need to retry. The retry loop catches this sentinel at the boundary
// and surfaces the FIRST attempt's outcome to the caller — at-most-
// once delivery for non-replayable-body request shapes.
//
// Not exported: callers don't see this — they see the underlying
// (response, nil) tuple from attempt 1 and decide what to do based on
// the response status. Operators with non-replayable bodies that want
// retries set GetBody explicitly.
var errBodyNotRetryable = errors.New("resilience: request body not retryable")

// errMethodNotRetryable is the internal sentinel doAttempt returns
// when attempt >= 2 would replay a request whose HTTP method is not
// safe to retry blindly (see [idempotentHTTPMethods]) and the caller
// has not opted in via [retryIdempotencyHeader]. Handled identically
// to [errBodyNotRetryable] at the RoundTrip boundary: the retry loop
// stops and the FIRST attempt's outcome is surfaced to the caller —
// at-most-once delivery for non-idempotent methods. Fixes issue
// #4002 (blind retry of a POST/PATCH double-executed the mutation at
// the peer when attempt 1's response was lost to a blip).
var errMethodNotRetryable = errors.New("resilience: http method not retryable")

// idempotentHTTPMethods are the methods [resilientTransport] retries
// by default even when attempt 1's outcome at the peer is unknown
// (e.g. a network error after the peer already processed the
// request). GET/HEAD are read-only; PUT/DELETE/OPTIONS/TRACE are
// idempotent per RFC 9110 §9.2.2 — repeating the exact same request
// has the same effect as sending it once. POST and PATCH are
// deliberately excluded: their whole point is often "create a new
// thing" / "apply a delta", so blindly replaying one after a lost
// response can double-execute the mutation at the peer.
var idempotentHTTPMethods = map[string]bool{
	http.MethodGet:     true,
	http.MethodHead:    true,
	http.MethodPut:     true,
	http.MethodDelete:  true,
	http.MethodOptions: true,
	http.MethodTrace:   true,
}

// retryIdempotencyHeader is the opt-in escape hatch for retrying a
// non-idempotent method (POST/PATCH/...). If the outbound request
// already carries a non-empty value for this header, the caller has
// established peer-side deduplication by that key (matching
// [github.com/inxpired/hexago-runtime/idempotency.HTTPHeader]'s server-side contract), so
// replaying the same key on retry is safe — the peer will recognize
// the duplicate and return the original result instead of executing
// the mutation twice.
const retryIdempotencyHeader = "Idempotency-Key"

// methodSafeToRetry reports whether req is safe for
// [resilientTransport] to replay on a retry attempt: either the
// method is inherently idempotent ([idempotentHTTPMethods]), or the
// caller opted in by setting [retryIdempotencyHeader] on the request.
func methodSafeToRetry(req *http.Request) bool {
	if idempotentHTTPMethods[req.Method] {
		return true
	}
	return req.Header.Get(retryIdempotencyHeader) != ""
}

// HTTPTransport returns an [http.RoundTripper] that wraps base with
// circuit-breaker fail-fast + bounded-retry around each outbound HTTP
// request. Composes with [github.com/inxpired/hexago-runtime/intersvcauth.Transport] and
// [github.com/inxpired/hexago-runtime/tracing.Transport] at the dial site:
//
//	client := &http.Client{
//	    Transport: tracing.Transport(
//	        resilience.HTTPTransport(
//	            breaker, retry,
//	            intersvcauth.Transport(signer, caller, calleeFn, http.DefaultTransport),
//	        ),
//	    ),
//	}
//
// Order matters: on the CLIENT transport chain, tracing IS the
// outermost layer (wrapping resilience, which wraps intersvcauth, which
// wraps the base transport). This means a circuit-breaker fail-fast or
// a retry loop runs INSIDE the tracing span, so each attempt gets its
// own child span and the outermost span covers the full retry budget.
// See #980 for the rationale behind tracing-outermost on the client
// transport (the server-side middleware stack has a different, correct
// order where resilience wraps the handler from the outside).
//
// # Composition order, per request
//
//  1. ctx pre-check — if [http.Request.Context] is already cancelled, or
//     its deadline has passed with the ctx timer not yet fired, return
//     ctx.Err() (or a plain [context.DeadlineExceeded] for the lagging
//     deadline) WITHOUT touching the breaker (a spent call should not burn
//     breaker state).
//  2. [Breaker.AllowToken] — if Open, return [ErrBreakerOpen] WITHOUT
//     hitting the wire (fail-fast); skips both retry and base.
//  3. [Retry.Do] — up to [RetryConfig.MaxAttempts] of base.RoundTrip,
//     with full-jitter exponential backoff between attempts.
//  4. Settle the admission's [Token] — exactly once per admitted request,
//     so a result that outlives a breaker state change is ignored (#5446).
//     The verdict is three-way ([classifyHTTP] per attempt, folded across
//     attempts: the last non-neutral attempt wins): success is a peer
//     answer (status < 500) and is recorded with [Breaker.RecordToken](true);
//     failure is a 5xx, a wire error, or a stall past a budget the transport
//     owns, recorded with [Breaker.RecordToken](false); neutral means the
//     CALLER ended the call (cancelled it, or its own deadline passed, or
//     its ctx cause fired) before the peer produced a verdict, and the token
//     is released with [Breaker.ReleaseToken] — a Closed breaker keeps its
//     history, a HalfOpen breaker frees the probe slot and stays HalfOpen.
//     Attempt >= 2 never starts once the caller's budget is spent; the
//     caller then sees the response, or the wire error, of the last attempt
//     that reached the wire; if neither exists (a failed GetBody closed
//     attempt 1's response), the caller's own ctx error (a plain
//     [context.DeadlineExceeded] for a lagging deadline).
//
// # Status-code success / failure
//
// Status >= 500 counts as failure (downstream is sick — the breaker's
// whole job). 4xx counts as success — that's a CALLER problem (bad
// request / unauthorized / not-found), not downstream-sickness, and
// shouldn't trip the breaker. Network errors (DNS / connect-refused /
// TLS handshake / I/O timeout / etc.) count as failure. This is the
// standard HTTP circuit-breaker convention.
//
// A request the caller ends (cancel, or its own deadline such as
// [http.Client.Timeout]) is neither: it is neutral. The expiry of
// http.Client.Timeout reaches this transport as the caller's deadline; on a
// transport chain that is not a plain *http.Transport, net/http can also
// surface it as "net/http: request canceled" via the legacy Request.Cancel
// timer, which is classified as a failure (rare and fail-safe).
//
// # Attempt budget
//
// Without [WithAttemptTimeout] (the default) the transport has no stall
// budget of its own, so a peer that stalls under callers that all carry a
// deadline is never tripped. With it, every attempt gets a breaker-owned
// budget d, from the start of the attempt to the response headers, armed
// only when the caller has strictly more time left than d and the request
// body is absent or replayable (#5630). The attempt then runs under its own
// ctx; when d fires first, the attempt fails with an error that
// Is([context.DeadlineExceeded]), has Timeout() true, and counts as a
// FAILURE, even if the caller cancels afterwards; it is not retried
// ([DefaultRetryable] stops on DeadlineExceeded). Headers that arrive as the
// budget fires lose: the response is closed and the attempt is a FAILURE.
// A caller that ends the call first is neutral, as above, and so is a caller
// ctx whose cause merely has the budget's type. The body read is never cut:
// the budget stops at the headers, and the attempt ctx lives until the
// response body is closed or read to EOF (a 101 upgrade body keeps its
// io.Writer). The residuals: a stall after the headers (the body phase), and
// requests with a streaming body, are not budgeted; the budget includes the
// time to write the request, so a large buffered upload needs it raised
// ([ContextWithAttemptTimeout]); and a trip still needs
// [BreakerConfig.FailureThreshold] failures within the rolling window.
// Generated clients set [http.Client.Timeout] to twice the budget so it can
// arm: a Timeout equal to the budget always binds first.
//
// # Method gating (idempotency)
//
// Attempt >= 2 is ONLY fired for methods in [idempotentHTTPMethods]
// (GET/HEAD/PUT/DELETE/OPTIONS/TRACE) unless the request carries a
// non-empty [retryIdempotencyHeader] ("Idempotency-Key") — the same
// header [github.com/inxpired/hexago-runtime/idempotency.HTTPMiddleware] reads server-side. A
// POST or PATCH without that header surfaces the FIRST attempt's
// outcome instead of retrying: replaying a non-idempotent method
// after its response is lost to a network blip risks the peer
// executing the mutation twice, even though the request body itself
// was perfectly replayable. Callers that want POST/PATCH retried
// should set the Idempotency-Key header (establishing peer-side
// dedup) before dispatching, or wrap the mutation in an idempotency
// key of their own.
//
// # Body retry handling
//
// Replaying a request body requires snapshotting it before attempt 1,
// or rebuilding it from [http.Request.GetBody] before each attempt.
// http.NewRequest with *bytes.Reader / *strings.Reader / *bytes.Buffer
// sets GetBody automatically; bodies from io.Pipe / custom io.Readers
// don't. When a request has Body but no GetBody and would need to
// retry, the transport surfaces the FIRST attempt's outcome to the
// caller WITHOUT retrying — at-most-once delivery for that shape. The
// 5xx response (if any) is returned unmolested; the caller sees
// resp.StatusCode and decides what to do. Operators with non-replayable
// bodies that want retries should set GetBody explicitly before
// dispatching.
//
// # Request-body close
//
// A call that ends before it reaches base (a spent caller budget, an open
// breaker) closes the request body, as [http.RoundTripper] requires. Once an
// attempt has been handed to base, base owns that body and this transport
// does not close it.
//
// # Response-body close on retry
//
// When an attempt returns a 5xx and the transport will retry, the
// transport closes the failing response's body before attempting again
// — otherwise the underlying TCP connection leaks (the http.Client
// connection pool requires Body.Close to return the connection).
//
// # Nil base
//
// nil base falls back to [http.DefaultTransport] (matches the
// tracing.Transport convention).
func HTTPTransport(breaker *Breaker, retry *Retry, base http.RoundTripper, opts ...HTTPTransportOption) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	t := &resilientTransport{
		breaker: breaker,
		retry:   retry,
		base:    base,
	}
	for _, o := range opts {
		if o != nil {
			o(t)
		}
	}
	return t
}

// resilientTransport is the [http.RoundTripper] returned by
// [HTTPTransport].
type resilientTransport struct {
	breaker *Breaker
	retry   *Retry
	base    http.RoundTripper
	// attemptTimeout is the [WithAttemptTimeout] budget; <= 0 is off.
	attemptTimeout time.Duration
}

// errStatus5xx is the internal sentinel doAttempt returns to drive the
// Retry helper through its retry loop on HTTP 5xx outcomes. It is NOT
// exported — operators see the underlying [http.Response] and check
// `resp.StatusCode` directly. The error category is implicit: any non-
// nil error from the closure is "retryable" per the default Retry
// classifier (which excludes [ErrBreakerOpen] + ctx-cancelled).
type errStatus5xx struct {
	status int
}

// Error renders the sentinel for any debug-print path. Most callers
// will never see this string — it's consumed inside the retry loop and
// translated back to a (response, nil) tuple at the boundary.
func (e errStatus5xx) Error() string {
	return http.StatusText(e.status)
}

// RoundTrip satisfies [http.RoundTripper]. See [HTTPTransport] for the
// composition order, status-code success/failure split, body retry
// handling, and connection-leak guarantees.
func (t *resilientTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	// The RoundTripper contract: the request body is closed on every path,
	// errors included (#5935). The first hand-off to base moves that duty to
	// base; a return (or panic) before it closes the body here. One flag
	// covers every early exit, the Retry helper's own ctx check among them.
	delegated := false
	if body := req.Body; body != nil {
		defer func() {
			if !delegated {
				_ = body.Close()
			}
		}()
	}

	// (1) ctx pre-check. A call whose caller budget is already spent
	// should NOT burn breaker state; surface the ctx error before we touch
	// the FSM. A deadline that has passed with its ctx timer not yet fired
	// is the same spent budget: return a plain DeadlineExceeded (not the
	// gRPC status the gRPC interceptor builds).
	if callerBudgetSpent(req.Context()) {
		if err := req.Context().Err(); err != nil {
			return nil, err
		}
		return nil, context.DeadlineExceeded
	}

	// (2) Breaker fail-fast. When Open, return ErrBreakerOpen WITHOUT
	// hitting base — the whole point of the breaker.
	//
	// The admission is token-correlated (#5446): tok carries the breaker
	// generation at admission, so this call's outcome is recorded against
	// the epoch that admitted it. A slow call admitted while Closed that
	// finishes after the breaker tripped and entered HalfOpen is ignored
	// instead of closing the breaker ahead of the real probe.
	//
	// Probe-slot panic guard (issue #2453). After AllowToken admits, the
	// breaker may have granted a HalfOpen probe slot (probeInFlight=true).
	// The ONLY way to clear it is to settle it once through settle()
	// (RecordToken on a peer verdict, ReleaseToken when the caller ended the
	// call). If base.RoundTrip / a composed
	// transport / the retry closure panics and is caught higher up (e.g. the
	// gRPC RecoveryInterceptor), settle() is never called — probeInFlight
	// stays true and every subsequent admission returns ErrBreakerOpen until
	// the slot is treated as abandoned after a full Cooldown (#5445).
	//
	// probeRecorded is set to true immediately before the normal
	// settle call below. The defer fires on the panic path
	// (probeRecorded==false) and records a failure so the breaker re-opens for
	// the next cooldown window. On the normal (non-panic) path the defer is a
	// no-op.
	probeRecorded := false
	var tok Token
	if t.breaker != nil {
		var err error
		if tok, err = t.breaker.AllowToken(); err != nil {
			return nil, err
		}
		defer func() {
			if !probeRecorded {
				// Panic path: probe slot was never settled via the normal
				// settle() call — record a failure to release the slot
				// and re-open the breaker for the next cooldown.
				settle(t.breaker, tok, outcomeFailure)
			}
		}()
	}

	// (3) Retry.Do wraps the per-attempt RoundTrip. The closure tracks
	// attempt count + the latest response so we can:
	//
	//   - close intermediate 5xx response bodies before retrying (no
	//     connection leaks)
	//   - replay the body via http.Request.GetBody when present
	//   - bail out without retry when body is non-replayable
	//
	// `lastResp` holds the most-recent attempt's response (nil for
	// network errors). After the retry loop terminates we return it.
	var (
		lastResp    *http.Response
		lastWireErr error
		attempts    int
		// fold carries the call's breaker verdict across attempts: each
		// attempt that reached base is classified right after RoundTrip
		// returns (ctx read at the moment of the evidence); the last
		// non-neutral verdict wins. Sentinel returns and GetBody failures
		// involved no peer I/O and are never observed.
		fold verdictFold
	)

	// closeLast closes any response body left over from the previous
	// attempt before the next one fires. Without this, every retry
	// would leak the prior attempt's TCP connection back into oblivion
	// — the http.Client connection pool requires Body.Close to return
	// the connection.
	closeLast := func() {
		if lastResp != nil && lastResp.Body != nil {
			_ = lastResp.Body.Close()
		}
		lastResp = nil
	}

	// Panic-path body-close guard (issue #2961). closeLast() ordinarily
	// fires at the TOP of each doAttempt call — but if attempt N stashes
	// an open 5xx body in lastResp and attempt N+1 panics before reaching
	// that top-of-attempt closeLast(), the stashed body is never closed.
	// The defer below covers that gap: on the normal path it is a no-op
	// (lastResp is either nil or was already returned to the caller so
	// it is their responsibility); on the panic path it releases any
	// still-open stashed body before the panic propagates.
	//
	// Safety: the defer only fires when the surrounding function exits
	// (panic or return). On the normal non-panic return path lastResp is
	// either nil (network error), or the response we are about to return
	// to the caller, or a 5xx that closeLast already cleared. In the
	// "return lastResp" paths we set lastResp=nil first (below) so the
	// defer does not double-close a body that the caller now owns.
	defer closeLast()

	doAttempt := func(ctx context.Context) error {
		attempts++

		// Attempt >= 2 never starts once the caller's budget is spent.
		// This is checked FIRST, before the method gate and before
		// closeLast(), so attempt 1's 5xx body stays open for the caller:
		// the backoff can wake after the deadline with ctx.Err() still nil,
		// and a zero-I/O attempt must not replace attempt 1's outcome.
		if attempts >= 2 && callerBudgetSpent(ctx) {
			return errCallerBudgetSpent
		}

		// On attempt 2+ the METHOD must be safe to retry (issue
		// #4002). Check this BEFORE the body-replayability gate and
		// BEFORE closing the prior attempt's response — a
		// non-idempotent method without an Idempotency-Key opt-in
		// must surface the prior attempt's outcome untouched rather
		// than risk double-executing the mutation at the peer.
		attemptReq := req
		if req.Context() != ctx {
			attemptReq = req.Clone(ctx)
		}
		if attempts >= 2 && !methodSafeToRetry(req) {
			return errMethodNotRetryable
		}

		// On attempt 2+ the body must be replayable. Check this
		// BEFORE closing the prior attempt's response — if the body
		// is non-replayable we want to surface the prior 5xx to the
		// caller rather than close it.
		if attempts >= 2 && req.Body != nil && req.Body != http.NoBody {
			if req.GetBody == nil {
				// Body is non-replayable. Returning errBodyNotRetryable
				// signals "stop retrying" — the boundary translates
				// it into the FIRST attempt's outcome (lastResp /
				// nothing) for the caller. lastResp is intentionally
				// NOT closed; the caller will read + close it.
				return errBodyNotRetryable
			}
			newBody, err := req.GetBody()
			if err != nil {
				// GetBody itself failed — close any prior 5xx response
				// body before returning so the TCP connection is not
				// leaked (the http.Client connection pool requires
				// Body.Close to return the connection). Then surface the
				// error; the default classifier WILL retry, but the next
				// attempt hits the same problem. Fixes #2218.
				closeLast()
				return err
			}
			if attemptReq == req {
				attemptReq = req.Clone(req.Context())
			}
			attemptReq.Body = newBody
		}

		// Past the body-replayability gate — safe to close any
		// leftover 5xx body from the prior attempt before firing the
		// next one. Prevents connection leaks.
		closeLast()

		// Breaker-owned attempt budget (#5630), armed after every gate
		// above so a sentinel return never starts a timer. The attempt
		// runs under its own ctx, cancelled with a per-attempt cause when
		// the budget fires. WithCancelCause plus a timer, not
		// WithTimeoutCause: the timer stops at the headers, while a
		// deadline would keep ticking through the body read and cut it.
		var (
			owned   *attemptTimeoutError
			actx    = ctx
			release = context.CancelCauseFunc(func(error) {})
			timer   *time.Timer
		)
		if b := attemptBudget(ctx, t.attemptTimeout); b > 0 && !callerBinds(ctx, b) && bodyReplayable(req) {
			owned = &attemptTimeoutError{d: b}
			actx, release = context.WithCancelCause(ctx)
			timer = time.AfterFunc(b, func() { release(owned) })
			attemptReq = attemptReq.WithContext(actx) // shallow copy: keeps Body/GetBody replay and req.Cancel
		}
		// The error, discard and panic paths release the attempt ctx here;
		// a handed-over body releases it on Close or EOF instead.
		handed := false
		defer func() {
			if owned != nil && !handed {
				timer.Stop()
				release(nil)
			}
		}()

		delegated = true                          // base owns the request body from here (#5935)
		resp, err := t.base.RoundTrip(attemptReq) //nolint:bodyclose // closed via closeLast() on retry, or by caller after RoundTrip returns
		// The timer stops as soon as the headers arrive; the cause is read
		// before any release(nil) can overwrite it.
		fired := owned != nil && !timer.Stop()
		latched := owned != nil && errors.Is(context.Cause(actx), owned)
		switch {
		case err != nil && latched:
			// The budget cut the attempt. The cause was latched first, so
			// a caller cancel that followed cannot launder it to neutral.
			err = owned
			fold.observe(outcomeFailure)
		case err == nil && fired:
			// The headers raced the timer and lost: deterministic FAILURE.
			if resp.Body != nil {
				_ = resp.Body.Close()
			}
			resp, err = nil, owned
			fold.observe(outcomeFailure)
		default:
			// Judged against the caller's ctx, exactly as without a budget.
			fold.observe(classifyHTTP(ctx, resp, err))
			if err == nil && owned != nil && resp.Body != nil && resp.Body != http.NoBody {
				resp.Body = wrapAttemptBody(resp.Body, release)
				handed = true
			}
		}
		if err != nil {
			// Network-level error. Counts as failure. Retry helper
			// decides whether to retry based on its classifier.
			lastResp = nil
			lastWireErr = err
			return err
		}
		// Successful wire trip — clear any prior wire-error signal.
		lastWireErr = nil

		if resp.StatusCode >= 500 {
			// 5xx — counts as failure. Stash the response so the
			// caller can read it if this is the last attempt;
			// closeLast() runs at the top of the next attempt to
			// avoid leaking the connection.
			lastResp = resp
			return errStatus5xx{status: resp.StatusCode}
		}

		// 2xx / 3xx / 4xx — success.
		lastResp = resp
		return nil
	}

	wrappedFn := func(ctx context.Context) error {
		return doAttempt(ctx)
	}

	// Drive the retry loop. retry.Do handles backoff + ctx-cancel +
	// classifier; we just manage per-attempt state.
	var retryErr error
	if t.retry != nil {
		retryErr = t.retry.Do(req.Context(), wrappedFn)
	} else {
		// No Retry configured — single attempt only.
		retryErr = wrappedFn(req.Context())
	}

	// (4) Settle the admission exactly once with the folded verdict.
	//
	// A call the CALLER ended (cancel, own deadline, ctx cause) is neutral
	// and releases the token: it says nothing about the peer. The verdict
	// is taken per attempt, when the wire call returns (see classifyHTTP),
	// and a neutral attempt never overwrites an earlier peer verdict.
	if t.breaker != nil {
		probeRecorded = true // disarm the panic-path defer above
		settle(t.breaker, tok, fold.final())
	}

	// Translate the retry-loop outcome to the (resp, err) tuple.
	//
	// Each branch that returns a response to the caller must first nil
	// out lastResp so the deferred closeLast() (panic-path guard, #2961)
	// does not double-close a body the caller now owns.
	if retryErr == nil {
		// 2xx / 3xx / 4xx success path.
		resp := lastResp
		lastResp = nil // disarm deferred closeLast — caller owns resp now
		return resp, nil
	}
	if errors.Is(retryErr, errBodyNotRetryable) || errors.Is(retryErr, errMethodNotRetryable) || errors.Is(retryErr, errCallerBudgetSpent) {
		// Non-replayable body, OR a non-idempotent method without an
		// Idempotency-Key opt-in (#4002), OR a spent caller budget; either
		// way we surface the
		// FIRST attempt's outcome. lastResp holds attempt-1's
		// response (5xx or whatever); we did NOT close it because
		// closeLast() fires at the TOP of an attempt that returned
		// without setting lastResp.
		if lastResp != nil {
			resp := lastResp
			lastResp = nil // disarm deferred closeLast — caller owns resp now
			return resp, nil
		}
		// Attempt 1 was a network error AND attempt 2 bailed (body
		// non-replayable, or method not retryable) — surface the wire
		// error so the caller sees the underlying cause, not the
		// internal sentinel.
		if lastWireErr != nil {
			return nil, lastWireErr
		}
		if errors.Is(retryErr, errCallerBudgetSpent) {
			// Neither a response nor a wire error to surface (a GetBody
			// failure on attempt 2 closed attempt 1's 5xx): hand back the
			// caller's own ctx error, never the internal sentinel.
			if err := req.Context().Err(); err != nil {
				return nil, err
			}
			return nil, context.DeadlineExceeded
		}
		if errors.Is(retryErr, errMethodNotRetryable) {
			return nil, errMethodNotRetryable
		}
		return nil, errBodyNotRetryable
	}
	var s5xx errStatus5xx
	if errors.As(retryErr, &s5xx) {
		// Final attempt returned a 5xx — surface the response with
		// nil err (callers read resp.StatusCode directly).
		resp := lastResp
		lastResp = nil // disarm deferred closeLast — caller owns resp now
		return resp, nil
	}
	// Network-level error path. lastResp was nilled in doAttempt.
	return nil, retryErr
}
