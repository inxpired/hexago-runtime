package idempotency

import (
	"context"
	"time"
)

// ServerOption configures [HTTPMiddleware] and [UnaryServerInterceptor]:
// [WithReplayPrincipal] (#5562), [WithReplayPrincipalErrorHook] (#5614),
// [WithReplayBudget] (#5590) and, for UnaryServerInterceptor only,
// [WithGRPCUserReplayBinding] (#5563). Options
// of different kinds combine; a later option of the same kind replaces an
// earlier one. Passing none keeps the default behaviour, so an existing
// `HTTPMiddleware(store, ttl)` or `UnaryServerInterceptor(store, ttl)`
// call is unaffected.
type ServerOption func(*serverConfig)

// serverConfig is the configuration [ServerOption]s assemble.
type serverConfig struct {
	// replayPrincipal names the principal of a request that has no
	// end-user principal ([WithReplayPrincipal], #5562); nil when the
	// option is not set.
	replayPrincipal func(context.Context) (string, error)
	// principalErrHook is called with every error the extractor returns
	// ([WithReplayPrincipalErrorHook], #5614); nil when not set.
	principalErrHook func(context.Context, error)
	// budget is the replay budget [WithReplayBudget] built (#5590); nil
	// means the process-wide default.
	budget *replayBudget
	// grpcUserBinding makes [UnaryServerInterceptor] bind a call to the
	// end user a server interceptor stamped ([WithGRPCUserReplayBinding],
	// #5563); false keeps the stamped user out of the binding.
	grpcUserBinding bool
}

// replayBudget returns the budget the transport draws on: the one
// [WithReplayBudget] built, else the process-wide default as it stands
// when the transport is built.
func (c serverConfig) replayBudget() *replayBudget {
	if c.budget != nil {
		return c.budget
	}
	return defaultReplayBudget
}

// newServerConfig applies opts in order.
func newServerConfig(opts []ServerOption) serverConfig {
	var cfg serverConfig
	for _, o := range opts {
		if o != nil {
			o(&cfg)
		}
	}
	return cfg
}

// declaredPrincipal returns the principal [WithReplayPrincipal]'s
// extractor names for ctx: "" when the option is not set, or when the
// extractor returns "" or an error. A panic in the extractor is not
// recovered (see WithReplayPrincipal).
func (c serverConfig) declaredPrincipal(ctx context.Context) string {
	if c.replayPrincipal == nil {
		return ""
	}
	p, err := c.replayPrincipal(ctx)
	if err != nil {
		if c.principalErrHook != nil {
			c.principalErrHook(ctx, err)
		}
		return ""
	}
	return p
}

// WithReplayPrincipal is the explicit opt-in that lets a request with NO
// end-user principal be replayed (#5562). By default such a request — an
// unauthenticated route, a service-to-service call that carries no end
// user, a worker calling on its own behalf — completes its key without
// recording its response, and every completed duplicate gets 409 /
// codes.AlreadyExists, because its key is shared by everyone presenting
// it (#5559). The option names fn as the principal extractor for those
// requests, so a lost-response retry on a route that has exactly one
// principal per value of fn gets the real response instead.
//
// fn is called once per keyed request, with the request's context (the
// HTTP request's, or the gRPC server context, where grpc.Method names the
// method for a per-method opt-in), before the store is touched, and only:
//
//   - over a [TwoPhaseStore] (a legacy store never replays, so fn is not
//     called), and
//   - for a request with no end-user principal: HTTP with no
//     authenticated user on the context when HTTPMiddleware runs; gRPC
//     with neither an end-user scope token nor a server-authenticated
//     user (a user stamped on the context counts whether or not
//     [WithGRPCUserReplayBinding] binds to it). A request that has one
//     keeps that binding (or stays unbound); fn never replaces or widens
//     it.
//
// What fn returns decides the request's binding:
//
//   - A non-empty principal binds the request to it: the response is
//     recorded (within the principal's share of the replay budget) and
//     replayed only to a same-key retry of the same request for which fn
//     returns the same principal. The binding is tagged as declared, so it
//     never matches a record bound to a user or a scope token, even one
//     with the same spelling.
//   - "" or an error declares no principal (fail closed): the request is
//     served as an unbound one — its response is not recorded, and a
//     same-key duplicate gets the 409 / codes.AlreadyExists. An error is
//     reported only to the hook [WithReplayPrincipalErrorHook] sets.
//   - A panic is not recovered. It propagates before the store is
//     touched — no lease is taken, nothing is recorded and the handler
//     does not run — to the outer recovery middleware or
//     RecoveryInterceptor, which answers 500 / codes.Internal.
//
// The store key is unchanged: two principals that present the same raw
// key share an entry, so the second gets the duplicate answer (the
// pre-existing #4202 key-squatting answer), never the first one's
// response. On gRPC the calling service is part of the store key, so this
// only happens between principals behind one calling service (or none).
//
// SECURITY. By returning p for a request, fn ASSERTS that every request
// for which it returns p comes from one principal, entitled to every
// other such request's response. Return only an identity the server has
// verified, such as the calling service intersvcauth stamps
// (intersvcauth.CallerFromContext; on HTTP, intersvcauth.HTTPMiddleware
// must wrap HTTPMiddleware so the caller is on the context when it runs)
// — never a value the client controls (a header, metadata, an unverified
// claim). A calling service that forwards end users' requests is NOT one
// principal: declaring it re-opens #5559 and replays one end user's
// response to another. Bind such hops with [WithUserScopeKey] on the
// forwarding client instead, and declare a caller only for routes or
// methods it calls on its own behalf.
//
//	internal := idempotency.WithReplayPrincipal(func(ctx context.Context) (string, error) {
//	    return intersvcauth.CallerFromContext(ctx), nil
//	})
//	mux.Handle("POST /internal/settle", intersvcauth.HTTPMiddleware(verifier, "billing")(
//	    idempotency.HTTPMiddleware(store, 24*time.Hour, internal)(settleHandler)))
//
// WithReplayPrincipal panics when fn is nil.
func WithReplayPrincipal(fn func(ctx context.Context) (string, error)) ServerOption {
	if fn == nil {
		panic("idempotency.WithReplayPrincipal: fn must not be nil")
	}
	return func(c *serverConfig) { c.replayPrincipal = fn }
}

// WithGRPCUserReplayBinding is the explicit opt-in that binds a gRPC
// call's replay record to the end user a server interceptor stamped on
// its context with authn.WithUserID before [UnaryServerInterceptor] runs
// (#5563), so that user's own lost-reply retry is replayed without an
// end-user scope token. It is for a server that authenticates END USERS
// itself. It has no effect on [HTTPMiddleware], which always binds the
// authenticated user, or on [StreamServerInterceptor] (streams are never
// replayed).
//
// CONTRACT. The stamped value MUST identify one end user. A server that
// stamps a coarser identity there — a gateway's or calling service's
// service account (the `sub` of a service JWT), a tenant, a role — must
// not pass this option: every end user behind that identity shares its
// binding, and the user is not part of the store key, so end user Y
// reusing end user X's raw key would receive X's recorded reply. Bind
// such a hop with [WithUserScopeKey] on the forwarding client instead.
//
// With the option, authn.UserIDFromContext(ctx) binds the call to
// (calling service, scope token, user), and the record is charged to the
// (calling service, user) share of the replay budget. The store key is
// unchanged, so a second user presenting the same raw key meets the first
// one's entry and gets codes.AlreadyExists (the #4202 squatting answer),
// never the first user's reply; a second user presenting the first one's
// scope token is refused the same way. A user stamped INSIDE the handler,
// after the interceptor ran, is not seen.
//
// Without the option (the default) the stamped user is ignored for
// binding, exactly as before #5563: a call carrying a scope token is bound
// to (calling service, token), and a call with none is unbound — its reply
// is not stored and a completed duplicate gets codes.AlreadyExists. A
// stamped user still marks the call as one with an end user, so a
// [WithReplayPrincipal] extractor is not consulted for it.
//
// Opting in changes the binding of calls that carry both a stamped user
// and a scope token, so a record written before the option was set (bound
// to the calling service and the token alone) is not replayed to them:
// their same-key retry gets codes.AlreadyExists, fail closed, until that
// record expires (one TTL). During a rolling deploy that sets the option
// the mismatch runs both ways. Nothing is executed twice and no reply
// crosses users.
func WithGRPCUserReplayBinding() ServerOption {
	return func(c *serverConfig) { c.grpcUserBinding = true }
}

// WithReplayPrincipalErrorHook reports a failing [WithReplayPrincipal]
// extractor (#5614). This package has no logger, so without a hook an
// extractor that returns an error leaves every request it covers unbound
// (served, nothing recorded, a retry gets 409 / codes.AlreadyExists) with
// no sign of why. fn is called once per extractor failure, on the request's
// goroutine before the request is served, with the request's context and
// the extractor's error; the request's outcome does not depend on fn. An
// extractor that returns "" with no error is not a failure and is not
// reported, and fn is not called for a request that already has an
// end-user principal (the extractor is not consulted for it).
//
// fn runs in the request path: keep it cheap and do not block. A panic in
// fn propagates like one in the extractor. Log the error and count it;
// do not put the principal or the key in a metric label. A nil fn removes
// the hook. The option has no effect without [WithReplayPrincipal].
//
//	idempotency.HTTPMiddleware(store, ttl,
//	    idempotency.WithReplayPrincipal(callerOf),
//	    idempotency.WithReplayPrincipalErrorHook(func(ctx context.Context, err error) {
//	        logger.WarnContext(ctx, "idempotency: replay principal extractor failed", "err", err)
//	    }))
func WithReplayPrincipalErrorHook(fn func(ctx context.Context, err error)) ServerOption {
	return func(c *serverConfig) { c.principalErrHook = fn }
}

// WithReplayBudget tunes the replay budget (#5590): the bytes of live
// replay records a transport may keep, total in all and perPrincipal per
// principal. Without it every [HTTPMiddleware] and
// [UnaryServerInterceptor] draws on one process-wide budget of 64 MiB,
// 4 MiB per principal, which stays the default.
//
// A record is its encoded response (an HTTP body or gRPC reply of at most
// [MaxReplayBodyBytes], JSON- and base64-encoded, so up to ~1.4 MiB) plus
// 256 bytes of overhead, charged for the record's TTL. A response that
// does not fit is not recorded: its key still completes, so its same-key
// retry gets 409 / codes.AlreadyExists and the handler never runs twice.
// The principal a record is charged to is the HTTP end user (or the
// declared principal, [WithReplayPrincipal]); on gRPC the calling
// service, the calling service and a server-authenticated end user
// ([WithGRPCUserReplayBinding]), or the declared principal. The option changes how much is recorded, never
// who a record is replayed to.
//
// Each call builds ONE budget, and every transport built with that option
// value draws on it: pass the same value to every route's HTTPMiddleware
// and to the UnaryServerInterceptor to bound what the whole process
// records. Two WithReplayBudget calls are two independent budgets, so a
// process that builds one per transport may hold the sum of their totals.
// The budget bounds one process; size a shared Redis for replicas × total
// plus the keys.
//
// Choose total and perPrincipal together. One perPrincipal share of the
// total is held back for principals that have no live record (#5614):
// principals that already hold records can together use only
// total - perPrincipal, so a new principal's first response is still
// recorded when they are busy. The held-back share is one pool: once a
// new principal uses it, the next waits for records to expire. A response
// that finds no room is completed without a record (never replayed to
// anyone else, never re-run). With total < 2 * perPrincipal there is no
// room to hold back, and a principal may use the whole total.
//
// WithReplayBudget panics unless 0 < perPrincipal <= total.
func WithReplayBudget(total, perPrincipal int64) ServerOption {
	if total <= 0 || perPrincipal <= 0 || perPrincipal > total {
		panic("idempotency.WithReplayBudget: want 0 < perPrincipal <= total")
	}
	b := newReplayBudget(total, perPrincipal, time.Now)
	return func(c *serverConfig) { c.budget = b }
}
