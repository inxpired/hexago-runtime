package idempotency

import "context"

// idempotencyKeyCtxKey is the unexported context key under which the
// idempotency key is stamped by [HTTPMiddleware] after a successful
// first-call. The unexported type guarantees no collision with other
// packages that happen to use the same string key.
//
// Using a struct key (rather than a string) is the canonical Go idiom
// for collision-safe context keys (see the "Values" section of the
// context package documentation).
type idempotencyKeyCtxKey struct{}

// ContextWithIdempotencyKey returns a derived context that carries
// key under the canonical idempotency context key. Downstream code
// (gRPC unary-client interceptors, outbound HTTP transports, service
// layer logic) can retrieve it via [IdempotencyKeyFromContext].
//
// Calling ContextWithIdempotencyKey with an empty key is a no-op —
// the returned context is ctx unchanged. This matches the
// [HTTPMiddleware] opt-in-per-request contract: requests without the
// header never stamp the context, so callees that gate on non-empty
// key are unaffected.
func ContextWithIdempotencyKey(ctx context.Context, key string) context.Context {
	if key == "" {
		return ctx
	}
	return context.WithValue(ctx, idempotencyKeyCtxKey{}, key)
}

// IdempotencyKeyFromContext returns the idempotency key stamped by
// [HTTPMiddleware] (or explicitly via [ContextWithIdempotencyKey]).
// Returns "" when no key has been stamped — either the request had no
// [HTTPHeader] header, the middleware didn't run, or the call path has
// not gone through an HTTP request at all.
//
// Never panics. Callers that need to propagate the key into an
// outbound gRPC call should use the [GRPCUnaryClientInterceptor]
// rather than reading the context directly — the interceptor handles
// the metadata-injection and the absent-key no-op consistently.
func IdempotencyKeyFromContext(ctx context.Context) string {
	v, _ := ctx.Value(idempotencyKeyCtxKey{}).(string)
	return v
}
