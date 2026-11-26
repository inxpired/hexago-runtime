package resilience

import (
	"context"
	"errors"
	"io"
	"sync/atomic"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
)

// breakerOpenStatusErr is a gRPC-compatible error that simultaneously:
//
//   - surfaces as [codes.Unavailable] so call sites using
//     status.Code(err) / status.FromError(err) see the expected gRPC
//     status (identical behaviour to the old status.Error wrapping)
//   - preserves errors.Is([ErrBreakerOpen]) via Unwrap so
//     [GRPCRetryable] — and any upstream suppression logic — can
//     detect the breaker-open condition through the chain
//
// This resolves the pre-fix tension: status.Error has no Unwrap, so
// wrapping ErrBreakerOpen in it severed the errors.Is chain, causing
// [GRPCRetryable] to see only codes.Unavailable → retryable=true →
// the retry loop slept N times against an Open breaker (issue #1986).
type breakerOpenStatusErr struct {
	s *status.Status
}

// Error satisfies the error interface; delegates to the embedded gRPC
// status's Err() conversion so the string is identical to what
// status.Error would have produced.
func (e breakerOpenStatusErr) Error() string { return e.s.Err().Error() }

// GRPCStatus makes status.Code(err), status.FromError(err), etc. work
// exactly as if the error were a plain *status.Status.
func (e breakerOpenStatusErr) GRPCStatus() *status.Status { return e.s }

// Unwrap restores the errors.Is chain to [ErrBreakerOpen] so
// [GRPCRetryable] and upstream callers can detect the condition even
// through the gRPC status wrapper.
func (e breakerOpenStatusErr) Unwrap() error { return ErrBreakerOpen }

// newBreakerOpenErr constructs the composite error. The message is
// forwarded from ErrBreakerOpen for consistency across HTTP and gRPC
// call sites.
func newBreakerOpenErr() error {
	return breakerOpenStatusErr{
		s: status.New(codes.Unavailable, ErrBreakerOpen.Error()),
	}
}

// grpcIdempotencyMetadataKey is the outgoing gRPC metadata key
// [UnaryClientInterceptor] checks (via [grpcSafeToRetry]) to opt a
// unary RPC into blind attempt>=2 retry-on-transport-fault. Mirrors
// http.go's local retryIdempotencyHeader ("Idempotency-Key") — same
// deliberate pattern of NOT importing idempotency from this
// package, just matching its wire value
// ([github.com/inxpired/hexago-runtime/idempotency.GRPCMetadataKey]) so a caller who already sets
// the header for server-side dedup gets client-side retry-safety for
// free.
const grpcIdempotencyMetadataKey = "idempotency-key"

// errGRPCMethodNotRetryable is returned internally by
// [UnaryClientInterceptor]'s attempt closure (callOnce) when attempt
// >= 2 would replay a unary RPC without a caller-supplied
// idempotency-key opt-in (see [grpcSafeToRetry]). This is the gRPC
// analogue of http.go's errMethodNotRetryable (issue #4002) for issue
// #4204: unlike HTTP verbs, a gRPC method name (e.g. "/pkg.Svc/Charge")
// carries no inherent idempotency signal the resilience layer can
// infer, so the ONLY safe default is an explicit metadata opt-in.
// [GRPCRetryable] classifies this sentinel as non-retryable so the
// retry loop stops immediately instead of looping to MaxAttempts
// without ever touching the wire again.
var errGRPCMethodNotRetryable = errors.New("resilience: grpc method not retryable without idempotency-key opt-in")

// grpcSafeToRetry reports whether ctx's outgoing metadata carries a
// non-empty [grpcIdempotencyMetadataKey] value — [UnaryClientInterceptor]'s
// gate for attempt >= 2 (issue #4204). Absent that opt-in, a retry
// after a lost response risks double-executing the RPC's mutation at
// the peer (the server may have already committed before the response
// was lost to the transport blip that triggered the retry).
func grpcSafeToRetry(ctx context.Context) bool {
	md, ok := metadata.FromOutgoingContext(ctx)
	if !ok {
		return false
	}
	for _, v := range md.Get(grpcIdempotencyMetadataKey) {
		if v != "" {
			return true
		}
	}
	return false
}

// UnaryClientInterceptor returns a [grpc.UnaryClientInterceptor] that
// wraps each outbound unary RPC with circuit-breaker fail-fast +
// bounded-retry. Composition order, per-RPC:
//
//  0. ctx pre-check — if ctx is already cancelled / past its deadline,
//     return ctx.Err() WITHOUT touching the breaker. Mirrors
//     [HTTPTransport]'s RoundTrip pre-check (issue #4205): without
//     this, a dead-ctx call makes retry.Do return ctx.Err() on its
//     first iteration with ZERO wire I/O, and a verdict recorded for that
//     raw context error would wipe Closed-state failure history or close
//     a HalfOpen probe on a call that never touched the peer. A deadline
//     that has passed with its ctx timer not yet fired counts as spent.
//  1. breaker.AllowToken() — if Open, returns an error that is both a
//     valid gRPC [codes.Unavailable] status (so call sites using
//     status.Code(err) work correctly) AND satisfies
//     errors.Is(err, [ErrBreakerOpen]) (so [GRPCRetryable] and
//     upstream suppression detect the open state). This is the
//     per-outer-RPC fail-fast check; it is NOT repeated inside the
//     retry loop. The returned [Token] ties step 3's outcome to this
//     admission (#5446).
//  2. retry.Do(...) — up to [Retry.maxAttempts] of invoker(...), with
//     exponential backoff between attempts. The retryable-error
//     classifier is `defaultGRPCRetryable` unless the [Retry] was
//     constructed with a custom [RetryConfig.Retryable] (which
//     overrides). Default retries on [codes.Unavailable] +
//     [codes.DeadlineExceeded]-NOT-from-caller-ctx. Attempt >= 2 is
//     additionally gated on [grpcSafeToRetry] (issue #4204): unlike
//     HTTP verbs, a gRPC unary method name carries no inherent
//     idempotency signal, so a retry beyond attempt 1 only fires when
//     the outgoing metadata carries a non-empty idempotency-key value
//     (mirrors http.go's [methodSafeToRetry] gate from issue #4002).
//     Without this, a mutating RPC (e.g. ChargeCard) whose response
//     was lost to a transport blip after the server already committed
//     would be blindly replayed, risking double-execution at the peer.
//  3. settle the [Token] — called exactly ONCE per outer RPC (after the
//     retry loop), not per attempt, with a three-way verdict
//     ([classifyGRPC] per attempt, folded across attempts: the last
//     non-neutral attempt wins):
//     - success: the peer answered — err == nil, or a CALLER-error code
//     (see [isCallerError]) — recorded with [Breaker.RecordToken](true);
//     - failure: a server-sick code ([codes.Unavailable],
//     [codes.ResourceExhausted], [codes.Internal], etc.), a peer-returned
//     [codes.DeadlineExceeded], the expiry of the per-attempt
//     [UnaryClientDeadlineInterceptor] budget, or a [codes.Canceled] that
//     arrives while the caller's ctx is alive — recorded with
//     [Breaker.RecordToken](false);
//     - neutral: the CALLER ended the call (cancelled it, or its own
//     deadline passed) before the peer produced a verdict — the token is
//     released with [Breaker.ReleaseToken], so a Closed breaker keeps its
//     history and a HalfOpen breaker frees the probe slot and stays
//     HalfOpen.
//     Attempt >= 2 never starts once the caller's budget is spent; the
//     caller then sees the last real attempt's error. A slow RPC admitted
//     before the breaker changed state is ignored rather than closing a
//     later HalfOpen breaker ahead of its probe (#5446).
//
// The once-per-outer-RPC breaker accounting means N retries of a
// persistently-sick peer count as exactly ONE failure — matching the
// HTTP transport's contract (issue #1985). Before this was fixed,
// breaker.Allow+Record ran inside callOnce, so MaxAttempts retries
// recorded MaxAttempts failures: N× faster tripping than HTTP.
//
// Plug into [grpc.NewClient] via [grpc.WithChainUnaryInterceptor]:
//
//	conn, err := grpc.NewClient(target,
//	    grpc.WithChainUnaryInterceptor(resilience.UnaryClientInterceptor(breaker, retry)),
//	    // ... other interceptors
//	)
//
// # Opting a non-idempotent RPC into retry
//
// Callers that want a mutating unary RPC retried across a transport
// blip must first establish peer-side deduplication by attaching an
// idempotency-key to the outgoing metadata — the same key
// [github.com/inxpired/hexago-runtime/idempotency.UnaryServerInterceptor] dedups on server-side:
//
//	ctx = metadata.AppendToOutgoingContext(ctx, idempotency.GRPCMetadataKey, key)
//	err := client.ChargeCard(ctx, req)
//
// Without that opt-in, attempt >= 2 is skipped entirely (the FIRST
// attempt's outcome is surfaced to the caller) rather than risk a
// second execution of the mutation at the peer.
//
// breaker MUST be non-nil; retry may be nil for "breaker only, no
// retry". A nil breaker would defeat the point of the wrapper; the
// interceptor returns [codes.FailedPrecondition] eagerly if observed.
func UnaryClientInterceptor(breaker *Breaker, retry *Retry) grpc.UnaryClientInterceptor {
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		if breaker == nil {
			// Defensive: a nil breaker is an operator misconfig — the
			// whole point of this interceptor is to wrap the breaker,
			// so failing loud is better than silently passing through.
			return status.Error(codes.FailedPrecondition, "resilience.UnaryClientInterceptor: nil breaker")
		}

		// (0) ctx pre-check (issue #4205). A cancelled/expired call
		// must NOT burn breaker state — surface ctx.Err() before
		// touching the FSM, mirroring HTTPTransport.RoundTrip.
		// A deadline that has passed but whose ctx timer has not fired yet
		// is the same spent budget: refuse it here, without a token.
		if err := callerBudgetErr(ctx); err != nil {
			return err
		}

		// (1) Breaker fail-fast — once per outer RPC, before the retry
		// loop.  Return a composite error that is both a gRPC
		// codes.Unavailable status (so call sites see the right gRPC
		// code) AND unwraps to ErrBreakerOpen (so GRPCRetryable and
		// upstream suppression can detect the open state without
		// severing the errors.Is chain — issue #1986).
		tok, err := breaker.AllowToken()
		if err != nil {
			return newBreakerOpenErr()
		}

		// Probe-slot panic guard (issue #2591, mirrors HTTPTransport).
		// After AllowToken admits, the breaker may have granted a
		// HalfOpen probe slot (probeInFlight=true). The ONLY prompt way
		// to clear that slot is to settle it once through settle()
		// (RecordToken on a peer verdict, ReleaseToken when the caller
		// ended the call). If the invoker / retry
		// closure panics and is caught by an outer recovery interceptor
		// (e.g. grpc_recovery), settle() is never reached and every
		// admission returns ErrBreakerOpen until the slot is treated as
		// abandoned after a full Cooldown plus one attempt budget (#5445,
		// #5634).
		//
		// probeRecorded is set to true immediately before the normal
		// settle() call below. The defer fires on the panic path
		// (probeRecorded==false) and records a failure so the slot is
		// freed and the breaker re-opens for the next cooldown window.
		// On the normal path the defer is a no-op.
		probeRecorded := false
		defer func() {
			if !probeRecorded {
				// Panic path: release the probe slot by recording a
				// failure. The breaker re-opens for the next cooldown.
				settle(breaker, tok, outcomeFailure)
			}
		}()

		// (2) Attempt-fn: run the invoker only. Breaker accounting
		// (Allow + Record) is now outside this closure so the retry
		// loop does NOT re-Allow or re-Record on each attempt — the
		// breaker sees exactly one outcome per outer RPC (issue #1985).
		//
		// attempts + lastRealErr implement the method-safety gate for
		// issue #4204, mirroring http.go's doAttempt: attempt >= 2 is
		// only fired for wire I/O when grpcSafeToRetry(ctx) reports an
		// idempotency-key opt-in; otherwise callOnce short-circuits
		// with errGRPCMethodNotRetryable WITHOUT invoking the peer.
		// lastRealErr captures the outcome of the last attempt that
		// ACTUALLY reached the wire (attempt 1, when gated) so the
		// caller sees that outcome rather than the internal sentinel —
		// see the errors.Is(finalErr, errGRPCMethodNotRetryable) branch
		// below.
		//
		// fold carries the call's breaker verdict across attempts: each
		// attempt that reached the wire is classified immediately after
		// its invoker returns (so ctx is read at the moment of the
		// evidence), and the last non-neutral verdict wins. An attempt cut
		// off by the caller (neutral) never overwrites an earlier peer
		// verdict.
		attempts := 0
		var lastRealErr error
		var fold verdictFold
		callOnce := func(ctx context.Context) error {
			attempts++
			// Attempt >= 2 never starts once the caller's budget is
			// spent (checked BEFORE the idempotency gate): the backoff
			// can wake after the deadline with ctx.Err() still nil, and a
			// zero-I/O DeadlineExceeded attempt must not become the
			// error the caller sees.
			if attempts >= 2 && callerBudgetSpent(ctx) {
				return errCallerBudgetSpent
			}
			if attempts >= 2 && !grpcSafeToRetry(ctx) {
				return errGRPCMethodNotRetryable
			}
			// A fresh slice per attempt, never the caller's opts appended
			// in place: grpc.Peer is filled only once a transport stream
			// exists, which tells a peer answer from a client-side
			// refusal (#5635).
			var p peer.Peer
			callOpts := append(append([]grpc.CallOption(nil), opts...), grpc.Peer(&p))
			err := invoker(ctx, method, req, reply, cc, callOpts...)
			lastRealErr = err
			fold.observe(classifyGRPCAttempt(ctx, err, p.Addr != nil))
			return err
		}

		var finalErr error
		if retry == nil {
			finalErr = callOnce(ctx)
		} else {
			finalErr = retry.Do(ctx, callOnce)
			if errors.Is(finalErr, errGRPCMethodNotRetryable) || errors.Is(finalErr, errCallerBudgetSpent) {
				// The retry loop stopped on an internal sentinel (the
				// idempotency gate, or the spent-caller-budget guard;
				// GRPCRetryable classifies both as non-retryable, same
				// as http.go's errMethodNotRetryable /
				// DefaultRetryable). Surface the last attempt that
				// actually touched the wire instead of the sentinel;
				// attempt 1 always invokes, so it is non-nil.
				finalErr = lastRealErr
			}
		}

		// (3) Settle exactly once per outer RPC — after the full retry
		// loop has settled.  N retries of a sick peer = 1 failure on
		// the breaker, matching the HTTP transport's contract. The
		// verdict is the fold of the attempts' verdicts; a call no
		// attempt of which reached a peer verdict releases its token.
		probeRecorded = true // disarm the panic-path defer above
		settle(breaker, tok, fold.final())
		return finalErr
	}
}

// StreamClientInterceptor returns a [grpc.StreamClientInterceptor]
// with the same breaker fail-fast contract as [UnaryClientInterceptor].
// Streaming RPCs CANNOT be retried in v1 (the stream is consumed once;
// retrying replays from scratch and the operator's recv loop wouldn't
// reset cleanly):
//
//  0. ctx pre-check — if ctx is already cancelled / past its deadline,
//     return ctx.Err() WITHOUT touching the breaker (issue #4205),
//     mirroring [UnaryClientInterceptor]'s (0) step and
//     [HTTPTransport]'s RoundTrip pre-check.
//  1. breaker.AllowToken() — fail-fast on Open, returning
//     [status.Error]([codes.Unavailable], …)
//  2. streamer(...) — single attempt; no retry even if the [Retry]
//     instance is non-nil
//  3. settle the stream's token on its "did the open actually work"
//     outcome (success / failure / neutral, see [classifyGRPC]; a stream
//     the caller cancels or lets expire is neutral and releases the
//     token) — note: gRPC defers the server contact until first
//     SendMsg/RecvMsg/Header, so streamer() returns nil even when
//     the eventual server response is Unavailable. To honor the
//     "record breaker outcome on stream creation" contract in
//     practice, the returned stream is wrapped to call
//     settle exactly once, with the stream's admission
//     [Token] (#5446), on whichever of RecvMsg / SendMsg / Header
//     surfaces the first non-EOF error (or io.EOF on Recv, which means
//     the server cleanly closed → success). The breaker does NOT
//     continue tracking per-message errors after that first signal.
//
// Streaming RPCs that genuinely need retry-on-transport-blip should
// wrap their own logic above this interceptor; the substrate's job
// is the breaker fail-fast + accurate state-tracking, not arbitrary
// streaming retry semantics.
//
// retry is accepted for API symmetry with [UnaryClientInterceptor] but
// is intentionally unused; pass nil if you don't share a [Retry] with
// the unary side.
func StreamClientInterceptor(breaker *Breaker, _ *Retry) grpc.StreamClientInterceptor {
	return func(ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string, streamer grpc.Streamer, opts ...grpc.CallOption) (grpc.ClientStream, error) {
		if breaker == nil {
			return nil, status.Error(codes.FailedPrecondition, "resilience.StreamClientInterceptor: nil breaker")
		}
		// ctx pre-check (issue #4205). A cancelled/expired call must
		// NOT burn breaker state — surface ctx.Err() before touching
		// the FSM, mirroring HTTPTransport.RoundTrip and the unary
		// interceptor's (0) step above.
		if err := callerBudgetErr(ctx); err != nil {
			return nil, err
		}
		tok, err := breaker.AllowToken()
		if err != nil {
			// Use the composite breaker-open error so callers that do
			// errors.Is(err, ErrBreakerOpen) on a stream-creation failure
			// get the same detection the unary path provides (#1986); it
			// still reports codes.Unavailable via GRPCStatus().
			return nil, newBreakerOpenErr()
		}
		// A panic in streamer (or an inner stream interceptor) would leak the
		// token, and in HalfOpen the probe slot with it, for a full Cooldown
		// plus one attempt budget (#5445, #5634). Settle it as a failure on
		// the panic path, as the unary path does; streamSettled is set once
		// streamer returns.
		streamSettled := false
		defer func() {
			if !streamSettled {
				settle(breaker, tok, outcomeFailure)
			}
		}()
		stream, err := streamer(ctx, desc, cc, method, opts...)
		streamSettled = true
		if err != nil {
			// Synchronous stream-creation failure (rare with gRPC's
			// lazy-server-contact model, but handle it for completeness
			// — e.g. ctx cancelled before the dial backend was ready).
			settle(breaker, tok, classifyGRPC(ctx, err))
			return stream, err
		}
		// Wrap the stream so the breaker records on the first
		// surfaced server-side error (or success once the stream
		// completes cleanly). The context watcher goroutine releases
		// the probe slot if the stream is abandoned before any message
		// operation (fix for issue #2868).
		ocs := &observedClientStream{
			ClientStream: stream,
			breaker:      breaker,
			tok:          tok,
			ctx:          ctx,
			done:         make(chan struct{}),
		}
		ocs.spawnContextWatcher()
		return ocs, nil
	}
}

// observedClientStream wraps a [grpc.ClientStream] to settle its token
// exactly once (see [classifyGRPC]) — on the first error surfaced from
// SendMsg / RecvMsg / Header, OR on a clean RecvMsg io.EOF (server
// cleanly closed → success). After the first record, subsequent
// per-message errors are passed through unchanged. The outcome is
// recorded with the stream's admission token, so a stream opened before
// the breaker changed state cannot close a later HalfOpen breaker
// (#5446).
//
// # HalfOpen probe-slot leak on stream abandon (#2868)
//
// When the breaker is in StateHalfOpen, AllowToken sets
// probeInFlight=true. The probe slot must be settled once through settle()
// (RecordToken on a peer verdict, ReleaseToken when the caller ended the
// call) on ALL termination paths — including context cancellation / deadline
// exceeded BEFORE any Send/Recv/Header call. Without this, a caller that
// acquires the stream and then cancels its context leaves
// probeInFlight=true until the slot is treated as abandoned (#5445),
// making every admission in between return ErrBreakerOpen.
//
// The fix: a background goroutine ([spawnContextWatcher]) watches
// ctx.Done() and calls recordOnce with the context error if the stream is
// abandoned before any message operation triggers recordOnce. The goroutine
// terminates as soon as either path fires (via the done channel) — it adds
// at most one goroutine per in-flight stream and is bounded to the stream's
// own lifecycle.
type observedClientStream struct {
	grpc.ClientStream
	breaker *Breaker
	// tok is the stream's admission token from StreamClientInterceptor's
	// AllowToken; recordOnce reports against it (#5446).
	tok      Token
	ctx      context.Context
	recorded atomic.Bool
	// done is closed by recordOnce on the first recording. Retained
	// as an observable "has this stream already recorded" signal for
	// tests; the ctx-watcher no longer blocks on it (see
	// spawnContextWatcher).
	done chan struct{}
	// stopWatch deregisters the [context.AfterFunc] callback
	// registered by spawnContextWatcher. recordOnce calls it on the
	// FIRST recording (whichever path — message or ctx — got there
	// first) so a stream that completes normally does not leave a
	// dangling registration on ctx's cancellation machinery.
	//
	// Held in an atomic.Pointer (issue #5447): on an already-cancelled
	// ctx the AfterFunc callback runs in its own goroutine and can reach
	// recordOnce BEFORE spawnContextWatcher has stored the stop func, so
	// a plain field write/read would be a data race.
	stopWatch atomic.Pointer[func() bool]
}

// recordOnce settles the stream's admission token exactly once across the
// wrapped stream's lifetime. err == nil means success (server-side clean
// close); a non-nil err is classified by [classifyGRPC] against the stream's
// ctx: a stream the caller cancelled or let expire releases the token with
// no verdict.
func (s *observedClientStream) recordOnce(err error) {
	if !s.recorded.CompareAndSwap(false, true) {
		return
	}
	close(s.done)
	if stop := s.stopWatch.Load(); stop != nil {
		// Deregister the AfterFunc callback. Safe to call even from
		// WITHIN that callback itself (context.AfterFunc's stop is
		// documented as safe for that case — it just returns false).
		(*stop)()
	}
	settle(s.breaker, s.tok, classifyGRPC(s.ctx, err))
}

// spawnContextWatcher registers a [context.AfterFunc] callback that
// calls recordOnce with the context's error if the stream is
// abandoned (ctx cancelled or deadline exceeded) before any
// Send/Recv/Header call fires recordOnce via the normal path.
// recordOnce deregisters the callback (via stopWatch) on whichever
// path records first.
//
// This is the fix for issue #2868: a stream acquired under a HalfOpen
// probe slot that is abandoned without any message operation would
// permanently leave probeInFlight=true, wedging the breaker in HalfOpen
// and causing a permanent outbound DoS to that peer.
//
// # No unbounded goroutine (issue #4005)
//
// A prior implementation spawned a dedicated goroutine per stream
// that blocked forever on `select { case <-s.done: ; case
// <-s.ctx.Done(): }`. A stream obtained via [StreamClientInterceptor]
// and then abandoned WITHOUT ever calling Send/Recv/Header, whose ctx
// ALSO never completes (e.g. context.Background(), or a long-lived
// service context with no deadline), left that goroutine — and its
// closure over the *observedClientStream and *Breaker — blocked
// forever: a permanent per-abandoned-stream leak.
//
// [context.AfterFunc] fixes this structurally rather than bounding it
// with a timeout: it registers the callback via ctx's own
// cancellation bookkeeping instead of a dedicated blocking goroutine.
// For a context that can never be cancelled (ctx.Done() == nil, e.g.
// context.Background()), AfterFunc registers NOTHING and allocates NO
// goroutine at all — matching "never fires" with "never leaks". For a
// cancelable context, the registered callback runs, if ever, in a
// short-lived goroutine spawned by the context package's own internal
// cancellation propagation exactly once, at cancellation time — never
// a goroutine blocked indefinitely waiting.
func (s *observedClientStream) spawnContextWatcher() {
	stop := context.AfterFunc(s.ctx, func() {
		s.recordOnce(s.ctx.Err())
	})
	s.stopWatch.Store(&stop)
}

// SendMsg surfaces the breaker outcome on the first send error, except
// io.EOF: grpc-go documents that SendMsg returns io.EOF when the stream has
// already ended, and the real status must be read with RecvMsg. Recording
// the bare io.EOF would classify as an Unknown failure and hide a
// caller-class status (e.g. InvalidArgument) the peer is about to deliver.
//
// The token is then settled by RecvMsg or by the ctx watcher. Residual: on
// a ctx that can never be cancelled (Done() == nil) there is no watcher, so
// a caller that stops after io.EOF without calling RecvMsg holds a HalfOpen
// probe slot until the stale-probe re-grant, one Cooldown later. That caller
// breaks grpc-go's ClientStream contract (receive, cancel the ctx or close
// the connection); the same class as the never-used stream of #4005.
func (s *observedClientStream) SendMsg(m any) error {
	err := s.ClientStream.SendMsg(m)
	if err != nil && !errors.Is(err, io.EOF) {
		s.recordOnce(err)
	}
	return err
}

// RecvMsg surfaces the breaker outcome on the first recv signal —
// either an error (which may be io.EOF for clean server close) or
// a successful message read. We treat io.EOF as success (the server
// completed the stream gracefully) and any other error per
// [classifyGRPC].
func (s *observedClientStream) RecvMsg(m any) error {
	err := s.ClientStream.RecvMsg(m)
	if err == nil {
		// First successful read implies the stream is healthy enough
		// for the breaker to count as success. Subsequent messages
		// don't re-record.
		s.recordOnce(nil)
		return nil
	}
	if errors.Is(err, io.EOF) {
		s.recordOnce(nil)
		return err
	}
	s.recordOnce(err)
	return err
}

// Header surfaces the breaker outcome on the first header error —
// gRPC clients sometimes wait on Header() before reading; an error
// here typically means the server returned a status before any
// payload (e.g. Unauthenticated, Unavailable on stream open).
func (s *observedClientStream) Header() (metadata.MD, error) {
	md, err := s.ClientStream.Header()
	if err != nil {
		s.recordOnce(err)
	}
	return md, err
}

// classifyGRPC decides the breaker verdict of one gRPC attempt (H6). ctx is
// the caller's context for that attempt, read at the moment of the evidence.
//
// Evaluated in order:
//
//   - err is nil: success.
//   - [codes.Unauthenticated] with the caller's budget spent: neutral. grpc-go
//     wraps a non-status ctx error returned by DIAL-level per-RPC credentials
//     (grpc.WithPerRPCCredentials) into a client-synthesized Unauthenticated
//     before any byte reaches the peer. (A peer's own Unauthenticated that
//     loses a race with the caller's cancel is dropped too; that only ever
//     loses a success, never a failure.) CALL-level credentials
//     (grpc.PerRPCCredentials as a CallOption) are wrapped as
//     [codes.Internal] instead; hexago's intersvcauth signer avoids that by
//     returning Canceled / DeadlineExceeded, which this function judges by
//     the caller's ctx. Residual: a third-party call-level credential that
//     returns a raw ctx error stays a failure (Internal). The rule is not
//     widened to Internal, so a genuine peer Internal is never dropped; the
//     miscount can only push the breaker toward Open.
//     A DIAL-level credential that fails with a non-status error while the
//     caller's budget is unspent is also turned by grpc-go into
//     Unauthenticated with no peer I/O (#5635). This function cannot see
//     that, so it counts it as a success; the unary interceptor judges each
//     attempt with [classifyGRPCAttempt] instead, which reads whether a
//     transport stream reached a peer. The stream interceptor still uses
//     this function alone, so a stream whose credentials fail that way
//     counts as a success, pushing the breaker toward Closed.
//   - status.Code(err) is any other caller error (see [isCallerError]):
//     success in any ctx state. The peer answered; a caller cancel that races
//     a delivered verdict cannot launder it.
//   - the code is [codes.Canceled], or err wraps [context.Canceled]
//     (status.Code of a raw context error is Unknown, so both are tested):
//     neutral when the caller's ctx is over, failure when it is alive (a peer
//     or proxy RST(CANCEL), or a local ClientConn.Close).
//   - the code is [codes.DeadlineExceeded], or err wraps
//     [context.DeadlineExceeded]: neutral when the CALLER's deadline expired
//     (its ctx timer fired, or its deadline is not after time.Now() even if
//     the timer has not, #5616); failure otherwise, i.e. a peer-returned
//     DeadlineExceeded or the expiry of the per-attempt budget of
//     [UnaryClientDeadlineInterceptor], whose child ctx leaves the caller's
//     ctx alive.
//   - anything else (Unavailable, ResourceExhausted, Internal, Unknown,
//     DataLoss, Aborted, Unimplemented, non-status errors): failure, even if
//     the caller's ctx is dead; a transport or peer fault is evidence
//     whoever hung up.
func classifyGRPC(ctx context.Context, err error) outcome {
	if err == nil {
		return outcomeSuccess
	}
	code := status.Code(err)
	if code == codes.Unauthenticated && callerBudgetSpent(ctx) {
		// grpc-go turns a ctx error returned by per-RPC credentials
		// (a signer minting a token under a dead ctx) into a
		// client-synthesized Unauthenticated, before any byte reaches
		// the peer. With the caller's budget spent, that code is the
		// caller hanging up, not a peer answer: neutral, never success.
		return outcomeNeutral
	}
	if isCallerError(code) {
		return outcomeSuccess
	}
	if code == codes.Canceled || errors.Is(err, context.Canceled) {
		return canceledOutcome(ctx)
	}
	if code == codes.DeadlineExceeded || errors.Is(err, context.DeadlineExceeded) {
		return deadlineOutcome(ctx)
	}
	return outcomeFailure
}

// classifyGRPCAttempt decides the breaker verdict of one unary attempt.
// peerReached reports whether the attempt created a transport stream, read
// from a grpc.Peer call option: grpc-go fills it only in the after hooks of
// an attempt that had one. An Unauthenticated attempt that never reached a
// peer was refused client-side, by per-RPC credentials failing in NewStream
// (hexago's signer included), so the peer gave no verdict: neutral, whatever
// the ctx state and whatever the error text (#5635). Everything else is
// [classifyGRPC]. Only Unauthenticated is judged this way: a call-level
// credential's Internal stays a failure.
func classifyGRPCAttempt(ctx context.Context, err error, peerReached bool) outcome {
	if !peerReached && status.Code(err) == codes.Unauthenticated {
		return outcomeNeutral
	}
	return classifyGRPC(ctx, err)
}

// callerBudgetErr returns the error for a call whose caller budget is
// already spent at entry: ctx.Err() when set, else a synthesized
// DeadlineExceeded when the deadline has passed but the ctx timer has not
// fired yet (the error grpc-go would return before any wire I/O). It is nil
// for a live call. Such a call must not take a breaker token.
func callerBudgetErr(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// ctx.Err() was read once above; deadlinePassed does not read it, so a
	// cancel landing between the two cannot surface as DeadlineExceeded.
	if deadlinePassed(ctx) {
		return status.Error(codes.DeadlineExceeded, context.DeadlineExceeded.Error())
	}
	return nil
}

// isCallerError reports whether code indicates the CALLER is at fault
// — the request was malformed, addressed to a missing resource,
// failed a precondition, or was unauthenticated/unauthorized. These
// are NOT breaker failures: retrying or fail-fast'ing wouldn't help,
// and the peer is healthy.
//
// Caller-error codes (success for breaker accounting, in any ctx state):
//
//   - [codes.InvalidArgument]   — request shape wrong
//   - [codes.NotFound]          — addressed resource missing
//   - [codes.AlreadyExists]     — uniqueness conflict
//   - [codes.FailedPrecondition] — resource state wrong
//   - [codes.OutOfRange]        — pagination / cursor out of bounds
//   - [codes.Unauthenticated]   — caller's auth missing/bad (but neutral when
//     the caller's budget is spent: a dial-level per-RPC credentials step
//     that fails under a dead caller ctx surfaces as a client-synthesized
//     Unauthenticated with no peer I/O; call-level credentials surface as
//     Canceled / DeadlineExceeded from hexago's signer, see [classifyGRPC])
//   - [codes.PermissionDenied]  — caller lacks scope
//
// NOT in this set: [codes.Canceled] and [codes.DeadlineExceeded] are judged
// by the caller's ctx in [classifyGRPC] (neutral when the caller ended the
// call, failure when it did not), and a Canceled that arrives while the
// caller's ctx is alive is no longer a caller error: it came from the peer,
// a proxy or a local connection close. Also not in this set (and therefore
// failure for breaker): [codes.Unavailable], [codes.ResourceExhausted],
// [codes.Internal], [codes.Unknown], [codes.DataLoss], [codes.Aborted].
func isCallerError(code codes.Code) bool {
	switch code {
	case codes.InvalidArgument,
		codes.NotFound,
		codes.AlreadyExists,
		codes.FailedPrecondition,
		codes.OutOfRange,
		codes.Unauthenticated,
		codes.PermissionDenied:
		return true
	}
	return false
}

// GRPCRetryable is a [RetryConfig.Retryable] suitable for gRPC client
// call sites — operators wire it via:
//
//	retry, _ := resilience.NewRetry(resilience.RetryConfig{
//	    MaxAttempts: 3,
//	    Retryable:   resilience.GRPCRetryable,
//	})
//
// Retries on:
//
//   - [codes.Unavailable]      — peer is sick (transient blip)
//   - [codes.ResourceExhausted] — server load shedding (back off + retry)
//   - [codes.DeadlineExceeded] from the SERVER side (caller's ctx still
//     alive); caller-deadline-exceeded is NOT retried (the caller's
//     budget is gone — there's no time left to retry into).
//
// Does NOT retry on:
//
//   - nil errors (success)
//   - [ErrBreakerOpen] (peer is explicitly sick — retry would trip
//     more breakers downstream, and Allow() will keep saying no)
//   - [context.Canceled] / caller-side [context.DeadlineExceeded]
//     (a [codes.Canceled] status is not retried either: only the codes
//     named above are)
//   - Caller-error gRPC codes (see [isCallerError]) — request is
//     malformed; retrying produces the same answer.
//   - Other server-sick codes ([codes.Internal], [codes.Unknown],
//     [codes.DataLoss], [codes.Aborted]) — retrying these is rarely
//     productive and risks duplicating partial work; operators who
//     want broader retry can override [RetryConfig.Retryable].
//   - The internal errGRPCMethodNotRetryable sentinel [UnaryClientInterceptor]
//     returns when attempt >= 2 lacks an idempotency-key opt-in (issue
//     #4204) — stops the retry loop from spinning to MaxAttempts
//     without ever touching the wire again.
//   - The internal errCallerBudgetSpent sentinel [UnaryClientInterceptor]
//     returns for attempt >= 2 once the caller's budget is spent. It wraps
//     [context.DeadlineExceeded], so the check above already stops on it.
//
// Operators with stricter / looser policies can substitute their own
// classifier; this is a sensible default mirroring the HTTP transport's
// "retry on Unavailable / 5xx-blip; don't retry on permanent" stance.
func GRPCRetryable(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrBreakerOpen) {
		return false
	}
	if errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		// Caller's ctx is past deadline — don't retry into a budget
		// that's already gone.
		return false
	}
	if errors.Is(err, errGRPCMethodNotRetryable) {
		// errGRPCMethodNotRetryable is returned by
		// UnaryClientInterceptor's attempt closure when attempt >= 2
		// would replay a unary RPC without an idempotency-key opt-in
		// (issue #4204). Explicit check (redundant with the default
		// codes.Unknown fallthrough below, since this is a plain
		// errors.New, not a status error) so the "stop retrying on
		// this sentinel" contract is documented rather than incidental
		// — mirrors DefaultRetryable's explicit errMethodNotRetryable
		// check (issue #4002).
		return false
	}
	switch status.Code(err) {
	case codes.Unavailable, codes.ResourceExhausted:
		return true
	case codes.DeadlineExceeded:
		// Server-side deadline-exceeded only — caller-side was
		// caught above by errors.Is(err, context.DeadlineExceeded).
		// Reaching here means the gRPC call returned a DeadlineExceeded
		// status while the caller's ctx is still alive: the server
		// took too long for the per-RPC deadline. Retry-able blip.
		return true
	}
	return false
}
