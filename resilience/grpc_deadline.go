package resilience

import (
	"context"
	"errors"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// DefaultRPCTimeout is the attempt budget generated clients pass on both
// transports: to [UnaryClientDeadlineInterceptor] in the gRPC dial blocks
// (#5096) and, through [WithAttemptTimeout], to [HTTPTransport]. Generated
// HTTP clients set Client.Timeout to twice this value so the budget can arm.
// 30s is generous headroom over a healthy unary call, but a bounded,
// operator-visible ceiling for a peer that accepts the connection and never
// answers.
const DefaultRPCTimeout = 30 * time.Second

// UnaryClientDeadlineInterceptor returns a [grpc.UnaryClientInterceptor]
// that gives every unary attempt a breaker-owned budget: the attempt runs
// under min(d, the caller's remaining time) (#5096, #5631). When the caller
// has strictly more time left than d, including no deadline at all, the
// attempt gets a real deadline d (it rides grpc-timeout, so the server stops
// too), and its expiry surfaces as a codes.DeadlineExceeded status naming the
// budget. When the caller's own deadline is at or inside d, the call passes
// through unchanged and the caller's deadline governs. A non-positive d
// disables the interceptor (it passes calls through), and
// [ContextWithAttemptTimeout] overrides d per call: 0 or less switches it
// off, a longer value raises it for an RPC known to run long, and a shorter
// value is ignored.
//
// Without it, a peer that accepts the TCP connection but never responds
// blocks the calling goroutine (and whatever it holds — a DB connection, a
// request) forever: the RPC never returns, so [UnaryClientInterceptor]
// never records an outcome and the breaker never trips. Before #5631 the
// interceptor stood aside under ANY caller deadline, so a caller with a long
// deadline waited it out on every attempt and the breaker read the expiry as
// the caller's own budget (neutral): it never tripped for such callers. This
// is the gRPC sibling of the HTTP transport's [WithAttemptTimeout].
//
// # Chain it INSIDE the breaker/retry interceptor
//
// Place it after [UnaryClientInterceptor] — later in the same
// grpc.WithChainUnaryInterceptor call, or in a later
// grpc.WithChainUnaryInterceptor option, since gRPC chains every such
// option first-outermost:
//
//	grpc.WithChainUnaryInterceptor(resilience.UnaryClientInterceptor(breaker, retry)),
//	grpc.WithChainUnaryInterceptor(resilience.UnaryClientDeadlineInterceptor(resilience.DefaultRPCTimeout)),
//
// The placement is load-bearing. Inside, the budget is per attempt and its
// expiry reaches the breaker as a codes.DeadlineExceeded while the CALLER's
// context is still alive, with its deadline not reached — a peer failure the
// breaker counts, and [GRPCRetryable] retries (subject to the #4204
// idempotency-key gate): the status deliberately does not satisfy
// errors.Is(err, context.DeadlineExceeded), which would read as the caller's
// budget. A peer answer that lands as the budget fires (any code other than
// DeadlineExceeded) is returned as is. Outside, the expiry would end the
// caller's own context, which [UnaryClientInterceptor] treats as no verdict
// (the token is released, neither success nor failure) — the stall would
// never trip the breaker.
//
// # Worst-case wall clock
//
// Because the budget is per attempt, a call that cannot be retried waits at
// most min(d, the caller's remaining time) — the usual case, since
// [UnaryClientInterceptor] replays a unary RPC only when the caller opted in
// with an idempotency-key metadata entry (#4204). An opted-in RPC against a
// stalled peer waits up to MaxAttempts × d plus the retry backoff (with the
// defaults, 3 × [DefaultRPCTimeout] + at most 2 × [DefaultBackoffCap]),
// never past the caller's own deadline. Every unary attempt is now capped at
// d even when the caller's deadline is longer: an RPC that legitimately runs
// longer raises its budget with [ContextWithAttemptTimeout].
//
// Unary only: streams are long-lived by design and are not retried (see
// [StreamClientInterceptor]), so a blanket per-stream deadline would cut
// healthy streams. Bound a stream with its own context; a stalled stream
// open or stream stays invisible to the breaker (a documented residual).
func UnaryClientDeadlineInterceptor(d time.Duration) grpc.UnaryClientInterceptor {
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		b := attemptBudget(ctx, d)
		if b <= 0 || callerBinds(ctx, b) {
			return invoker(ctx, method, req, reply, cc, opts...)
		}
		owned := &attemptTimeoutError{d: b}
		attemptCtx, cancel := context.WithTimeoutCause(ctx, b, owned)
		defer cancel()
		err := invoker(attemptCtx, method, req, reply, cc, opts...)
		if err == nil || ctx.Err() != nil {
			return err
		}
		// The budget fired and the attempt ended on it: its cause is set,
		// or its deadline has passed with the timer not fired yet. The
		// caller did not bind, so that deadline is the budget's, and
		// grpc-go reports the server's reset of an expired grpc-timeout
		// as DeadlineExceeded as soon as the deadline is not after
		// time.Now() (#5616). The code guard keeps a peer answer
		// (InvalidArgument, say) that lands at the same instant. The
		// result is a status, NOT errors.Is(DeadlineExceeded), so
		// GRPCRetryable keeps retrying it.
		if (errors.Is(context.Cause(attemptCtx), owned) || deadlinePassed(attemptCtx)) &&
			(status.Code(err) == codes.DeadlineExceeded || errors.Is(err, context.DeadlineExceeded)) {
			return status.Error(codes.DeadlineExceeded, owned.Error())
		}
		// grpc-go's invoker already converts an expired attempt context to
		// a codes.DeadlineExceeded status. A raw context error (a custom or
		// test invoker) is normalised to the same status while the caller's
		// own context is still alive, so the breaker and retry classifiers
		// see a peer timeout rather than the caller's budget.
		if errors.Is(err, context.DeadlineExceeded) {
			if _, isStatus := status.FromError(err); !isStatus {
				return status.Error(codes.DeadlineExceeded, err.Error())
			}
		}
		return err
	}
}
