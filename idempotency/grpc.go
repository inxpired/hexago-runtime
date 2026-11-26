package idempotency

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	"github.com/inxpired/hexago-runtime/authn"
	"github.com/inxpired/hexago-runtime/intersvcauth"
)

// GRPCMetadataKey is the gRPC metadata key [UnaryServerInterceptor]
// reads the idempotency key from (server-side) and the key
// [GRPCUnaryClientInterceptor] appends to outgoing metadata
// (client-side). Lowercased per gRPC metadata convention. Matches the
// de facto standard used by gRPC-gateway generated clients that forward
// the HTTP `Idempotency-Key` header.
const GRPCMetadataKey = "idempotency-key"

// GRPCUserScopeMetadataKey is the gRPC metadata key that carries the
// OPT-IN end-user scope token (issue #4202). When [GRPCUnaryClientInterceptor]
// is configured with [WithUserScopeKey] and an authenticated end-user
// identity is present on the outbound context, the client derives a
// non-reversible keyed hash of (end-user-id + raw idempotency key) and
// forwards it under this key ALONGSIDE the raw [GRPCMetadataKey] value.
// [UnaryServerInterceptor] / [StreamServerInterceptor] fold this token
// into their store key so the dedup scope becomes (caller-service,
// end-user-derivation, key) rather than (caller-service, key) alone.
//
// Lowercased per gRPC metadata convention. The token NEVER carries the
// raw user-ID — only its HMAC — so the far side cannot recover the
// end-user identity from the wire (privacy parity with the HTTP path,
// which deliberately does not forward `uid`).
const GRPCUserScopeMetadataKey = "idempotency-user-scope"

// UnaryServerInterceptor returns a [grpc.UnaryServerInterceptor] that
// deduplicates unary RPCs by the `idempotency-key` metadata header
// using the same Stripe-style semantics as [HTTPMiddleware]:
//
//   - Metadata absent or empty → pass-through (opt-in per RPC)
//   - Key present but invalid (> 255 bytes, control chars, invalid UTF-8) →
//     [codes.InvalidArgument] returned; store is NOT touched (issue #2753)
//   - First call → handler is called normally
//   - Duplicate of a call still in flight → [codes.AlreadyExists];
//     handler is NOT invoked
//   - Duplicate of a COMPLETED call → over a [TwoPhaseStore], when the
//     call is bound to a principal (an end-user scope token, an end user a
//     server interceptor authenticated when the server opted in with
//     [WithGRPCUserReplayBinding], or the principal an opt-in
//     [WithReplayPrincipal] extractor names), the recorded outcome is
//     REPLAYED (#5430, #5559, #5563, #5562), see below; otherwise (no
//     principal, or a legacy store) [codes.AlreadyExists]. Handler is NOT
//     invoked either way.
//   - Store error → [codes.Internal] returned; handler is NOT invoked
//
// # Completed-call replay (two-phase stores, #5430)
//
// When store implements [TwoPhaseStore] (the built-in [MemoryStore] and
// `idempotency/redisstore.Store` both do), the first call holds an
// in-flight lease (lasting ttl). If the call is bound to an end-user
// principal — it carries a valid [GRPCUserScopeMetadataKey] token, which
// a forwarding [GRPCUnaryClientInterceptor] configured with
// [WithUserScopeKey] derives from the authenticated end user, or, on a
// server built with [WithGRPCUserReplayBinding], its context carries an
// end user a server interceptor authenticated ([authn.UserIDFromContext],
// #5563) — its outcome is recorded and bound
// to that principal (the calling service plus the token and/or the
// user): the status code and message, and for codes.OK the
// reply's protobuf full name and encoding. The same principal's same-key
// retry of the same method then gets that reply back (re-materialized
// through the global protobuf registry), or that non-transient status
// (e.g. InvalidArgument), with the response header metadata
// [GRPCReplayedMetadataKey] = "true". This is what makes a client retry
// after a LOST reply safe: resilience retries a unary call
// precisely when it carries this key. [codes.AlreadyExists] remains for
// an in-flight duplicate, the key reused on another method ("idempotency
// key already used for a different request"), a reply that is not a
// registered protobuf message or whose encoding exceeds
// [MaxReplayBodyBytes] (nil included), an outcome recorded while the
// principal's share of the replay budget (by default 4 MiB of live
// records, 64 MiB per process, tunable with [WithReplayBudget]; the share
// is the calling service's, or with [WithGRPCUserReplayBinding] the
// calling service and server-authenticated user's) was used up, a record this
// interceptor cannot
// decode, and every completed duplicate the record is not bound to (see
// Principal scoping). Stores without TwoPhaseStore keep the pre-#5430
// mark-before-run contract (AlreadyExists for every duplicate).
//
// A replay is the recorded outcome, not a re-run, and it is narrower than
// the original response: a replayed error carries only its code and
// message (status details are dropped), and response header or trailer
// metadata the handler set (grpc.SetHeader, grpc.SetTrailer) is not
// recorded.
//
// The interceptor reads the idempotency key from the `idempotency-key`
// incoming metadata value ([GRPCMetadataKey]). gRPC-gateway clients
// forwarding the HTTP `Idempotency-Key` header use this key name by
// default (header → metadata lowercasing). Direct gRPC callers must
// set it explicitly:
//
//	ctx = metadata.AppendToOutgoingContext(ctx, idempotency.GRPCMetadataKey, key)
//
// Plug into [grpc.NewServer] via [grpc.ChainUnaryInterceptor]:
//
//	srv := grpc.NewServer(
//	    grpc.ChainUnaryInterceptor(
//	        idempotency.UnaryServerInterceptor(store, 24*time.Hour),
//	        // ... other interceptors
//	    ),
//	)
//
// ttl semantics are identical to [HTTPMiddleware]: the same key within
// the TTL window is deduplicated (replayed, or [codes.AlreadyExists]).
// After TTL expiry the key is treated as a fresh first call. ttl=0 means
// no expiry.
//
// # Principal scoping (cross-caller key isolation)
//
// When the inter-service auth interceptor ([github.com/inxpired/hexago-runtime/intersvcauth]) is
// wired before this one, the verified caller identity is stamped on
// the context via [intersvcauth.CallerFromContext]. The store key is
// prefixed with that caller so that peer A and peer B using the same
// raw idempotency-key value map to distinct store entries — peer B
// cannot squat a key that peer A will use and force peer A's RPC into
// [codes.AlreadyExists] (key-squatting attack). When no caller is
// present in ctx (no auth interceptor wired, or an unauthenticated
// path), the raw key is used unchanged — no behavioral regression for
// deployments that don't use inter-service auth.
//
// The caller is the calling SERVICE, constant across every end-user it
// forwards (#4202), so a caller-scoped key alone is shared by all of
// them. A replay never crosses principals (#5559): the outcome is
// recorded, and replayed, only for a call that carries an end-user scope
// token (or, opted in, a server-authenticated end user, see below), and
// only to a call presenting the same calling service and the same token
// (and user). A call without one — a forwarding client that does not set
// [WithUserScopeKey], a call with no authenticated end user, a call whose
// server-stamped user the server did not opt in to bind, an
// unauthenticated caller — completes the key without recording its
// reply, and every completed duplicate gets [codes.AlreadyExists], the
// pre-#5430 answer, never another end user's reply. A client that
// forwards end-user keys ([GRPCUnaryClientInterceptor]) must therefore
// pass [WithUserScopeKey] to get replay; the scope then becomes
// (caller-service, end-user, key). The interceptor cannot verify the
// token: it trusts the calling service to derive it, so a gateway must
// never forward a client-supplied [GRPCUserScopeMetadataKey] value. A
// record written before #5559 carries no binding and is never replayed.
//
// Opt-in replay to a server-authenticated end user (#5563). A server that
// authenticates END USERS itself — a server interceptor that stamps
// [authn.WithUserID] BEFORE this one in the chain — can pass
// [WithGRPCUserReplayBinding] to bind each call to that user (with the
// calling service and any scope token), so the user's own retry is
// replayed without a scope token. The stamped value MUST identify one end
// user: a server that stamps a gateway's or service's account there must
// not opt in, because every end user behind that account would share the
// binding and one would receive another's reply. The user is NOT part of
// the store key: two users presenting one raw key share an entry, and the
// second gets [codes.AlreadyExists] (the pre-existing #4202 squatting
// answer), never the first user's reply. The user's records are charged
// to the (calling service, user) share of the replay budget. A user
// stamped INSIDE the handler, after this interceptor ran, is not seen.
// Without the option a stamped user is not a binding (the pre-#5563
// behaviour). Generated servers authenticate services only and stamp no
// end user, so they are unaffected either way.
//
// Opt-in replay without an end user (#5562). A call with neither a scope
// token nor a server-authenticated user — a service calling on its own
// behalf, a batch or worker service — is unbound by default. Passing
// [WithReplayPrincipal] names an extractor for such calls (for example
// the verified intersvcauth caller, for every method or, through
// grpc.Method, for named methods only); the call is then bound to
// (calling service, declared principal) and its outcome replayed only to
// a retry the extractor names the same principal for. An extractor that
// returns "" or an error leaves the call unbound (served, not recorded,
// its duplicates answered AlreadyExists); one that panics propagates
// before the store is touched. The option asserts one principal per
// extractor value: never name a calling service that forwards end users'
// calls — use [WithUserScopeKey] on that hop. Default off.
//
// The scoped key is stored in the client namespace it shares with
// [HTTPMiddleware], apart from event-consumer keys (#5586): before, a
// caller-less call carrying idempotency-key "payment.settled:p-1", or
// idempotency-key "<handler>" plus a scope token "<event key>", could
// complete a [ConsumerWrap] or [ConsumerWrapNamed] key and suppress the
// event. On a [TwoPhaseStore] a fresh caller-scoped key also checks its
// pre-#5586 shape once, so a call recorded before the upgrade still
// answers its retries. A caller-less key, and the key of a calling service
// named like a [ConsumerWrapNamed] handler built in this process, skip
// that check (#5588): their old shape is what a consumer's record looks
// like, so answering from it would tell the caller that an event was
// processed; such a call recorded before the upgrade runs again if retried
// within one TTL. A named handler that runs only in another process
// sharing the store is not known here.
// Inside the namespace the caller, raw key and scope token are tagged and
// length-framed (#5561): the NUL-joined key it replaces let a caller-less
// call (key "svc-c", token "k") occupy caller svc-c's key "k", and an
// HTTP user "svc-c" occupy it too, so the second call got AlreadyExists
// and its handler never ran. [StreamServerInterceptor] stores its keys
// the same way.
//
// # Transient-failure semantics
//
// The interceptor implements transient-failure key-release (the
// [Releaser] contract), symmetric with [HTTPMiddleware]'s 5xx release
// and [ConsumerWrap]'s error release. After the handler returns, the
// returned [status.Status] code is inspected: [codes.Internal],
// [codes.Unavailable], [codes.DeadlineExceeded],
// [codes.ResourceExhausted], and [codes.Aborted] (transaction-conflict /
// serialization failure — the operation did not complete) are the gRPC
// analogues of HTTP 5xx — a transient server-side failure. On any of
// those, the key is RELEASED
// (un-marked) so the client can retry the same idempotency key within
// the TTL and the handler re-executes. Non-transient codes (e.g.
// [codes.InvalidArgument], [codes.NotFound] — analogous to HTTP 4xx)
// leave the key MARKED: retrying the same bad request is pointless.
// Release requires the store to implement [Releaser]; stores that don't
// are silently skipped (old burn-on-error behavior retained). Hardening:
// issue #1672. Over a [TwoPhaseStore] the same split applies to the
// lease: a transient code or a panic aborts it, any other outcome
// completes it (with the replay record when the call is principal-bound).
//
// Issue #1355. Completed-call replay: #5430;
// bound to the requesting principal: #5559.
func UnaryServerInterceptor(store Store, ttl time.Duration, opts ...ServerOption) grpc.UnaryServerInterceptor {
	if store == nil {
		panic("idempotency.UnaryServerInterceptor: store must not be nil")
	}
	cfg := newServerConfig(opts)
	budget := cfg.replayBudget()
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		md, ok := metadata.FromIncomingContext(ctx)
		if !ok {
			return handler(ctx, req)
		}
		values := md.Get(GRPCMetadataKey)
		// Scan for the first non-empty value rather than only checking values[0].
		// gRPC metadata allows multiple values per key; a client/gateway that sends
		// idempotency-key:["", "real-key"] would leave values[0]=="" with the old
		// guard, causing the interceptor to pass through and the same-key retry to
		// re-execute the handler (issue #2457, sec-idem-grpc-01).
		key := firstNonEmpty(values)
		if key == "" {
			// No non-empty idempotency key — pass through.
			return handler(ctx, req)
		}
		// Sec #2753 (gRPC unary): mirror the HTTP middleware validation.
		// Reject keys that are too long or contain control/invalid-UTF8
		// bytes before the store is ever touched. Without this guard an
		// authenticated caller can pass an oversized key to fill the
		// backing store (DoS), or embed null bytes to spell the NUL-led
		// client namespace or a NUL-joined pre-#5586 key (the shape the
		// legacy probe reads, clientKey.legacy). isValidKey is defined in http.go and
		// reused here — both transports share the same rejection criteria.
		if !isValidKey(key) {
			return nil, status.Error(codes.InvalidArgument, "invalid idempotency key")
		}

		// Scope idempotency keys per authenticated
		// inter-service caller to prevent cross-principal key-squatting.
		// intersvcauth stamps the caller identity before this interceptor
		// runs (wiring order: intersvcauth → idempotency). When a caller
		// is present, prefix the store key so that two peers using the
		// same raw idempotency-key metadata value map to distinct store
		// entries. Unauthenticated calls (no caller in ctx — valid when
		// the interceptor is wired without a verifier) keep the raw key
		// unchanged, preserving the no-auth behavior exactly.
		ck := clientKey{caller: intersvcauth.CallerFromContext(ctx), key: key}

		// #4202: fold in the OPT-IN end-user scope token when an upgraded
		// client forwarded one. Caller-scoping alone keys by the calling
		// SERVICE (constant across every end-user that service fans out),
		// so two distinct end-users X and Y whose requests carry the same
		// raw idempotency-key value behind a shared peer A collide at this
		// server: whichever Marks first wins, the other silently receives
		// AlreadyExists and its handler never runs. GRPCUnaryClientInterceptor
		// (with WithUserScopeKey) forwards a non-reversible HMAC of the
		// end-user identity + raw key under GRPCUserScopeMetadataKey; folding
		// it in makes the scope (caller-service, end-user-derivation, key).
		// Graceful degradation: absent (older client) or malformed token →
		// fall back to caller-only scoping (today's behavior), so a mixed
		// deployment never breaks — the cross-end-user protection engages
		// only once BOTH ends are upgraded. isValidKey caps the token length
		// and rejects control chars, mirroring the raw-key store-fill guard.
		//
		if scope := firstNonEmpty(md.Get(GRPCUserScopeMetadataKey)); scope != "" && isValidKey(scope) {
			ck.scope = scope
		}

		// #5430: a TwoPhaseStore records the completed outcome and replays
		// it to a same-key retry by the same principal. Stores without the
		// contract fall through to the mark-before-run path below,
		// unchanged.
		if tp, ok := store.(TwoPhaseStore); ok {
			principal, share := grpcReplayBinding(ctx, ck, cfg)
			return unaryTwoPhase(ctx, req, info, handler, tp, ck, principal, share, ttl, budget)
		}
		// #5586: the client's key lives in the client namespace, apart
		// from event-consumer keys (see clientKeyNamespace), framed so no
		// other client key shares it (#5561).
		key = ck.storeKey()

		// markKey prefers the fenced Mark/Unmark contract (issue #3989) when
		// the configured store implements it: token is presented back to
		// releaseKey below so a stale/late release can never clobber a
		// different holder's active mark. Stores that only implement the
		// plain Releaser contract fall back to the unfenced pair.
		first, token, err := markKey(ctx, store, key, ttl)
		if err != nil {
			return nil, status.Error(codes.Internal, "idempotency store error")
		}
		if !first {
			// Duplicate within TTL.
			return nil, status.Error(codes.AlreadyExists, "duplicate idempotency key")
		}

		// Panic-safe key release (issue #2869). Without this defer, a handler
		// PANIC unwinds past the release below: the key stays marked for the
		// full TTL and any same-key retry gets codes.AlreadyExists — silent
		// request loss. The pattern is taken directly from [HTTPMiddleware]
		// (http.go) which already guards the HTTP transport the same way.
		// On panic: release the key (best-effort), then re-panic so the outer
		// RecoveryInterceptor (wired OUTERMOST in DefaultInterceptors) can
		// convert it to codes.Internal for the client as usual.
		var handlerErr error
		var resp any
		func() {
			defer func() {
				if rec := recover(); rec != nil {
					releaseKey(ctx, store, key, token)
					panic(rec) // re-panic: outer RecoveryInterceptor handles it
				}
			}()
			resp, handlerErr = handler(ctx, req)
		}()

		// Stripe-style transient-failure release (symmetric with
		// [HTTPMiddleware]'s 5xx release and [ConsumerWrap]'s error
		// release). The codes in isTransientCode are the gRPC
		// analogues of HTTP 5xx — a transient server-side failure the
		// client should be able to retry with the same idempotency key.
		// Release the key so a same-key retry within the TTL re-executes
		// the handler. Non-transient codes (e.g. InvalidArgument /
		// NotFound — analogous to HTTP 4xx) leave the key MARKED:
		// retrying the same bad request is pointless. releaseKey prefers
		// the fenced compare-and-delete (issue #3989) when the store
		// supports it, falling back to the plain Releaser blind delete
		// otherwise; stores that implement neither are silently skipped
		// (old burn-on-error behavior retained).
		if isTransientCode(status.Code(handlerErr)) {
			releaseKey(ctx, store, key, token)
		}
		return resp, handlerErr
	}
}

// StreamServerInterceptor returns a [grpc.StreamServerInterceptor] that
// deduplicates STREAMING RPCs by the `idempotency-key` metadata header,
// the streaming-RPC analogue of [UnaryServerInterceptor]. It exists so
// the generated gRPC server's stream interceptor chain is at PARITY with
// its unary chain: a hand-wired streaming RPC carrying a duplicate
// idempotency key is rejected at stream-open with the same Stripe-style
// semantics as a duplicate unary call, rather than silently bypassing the
// dedup gate entirely (sec-pass-3 finding id 15).
//
// Dedup happens once, at stream OPEN — before the handler runs:
//
//   - Metadata absent or empty → pass-through (opt-in per RPC)
//   - Key present but invalid (> 255 bytes, control chars, invalid UTF-8) →
//     [codes.InvalidArgument] returned; store is NOT touched (issue #2753)
//   - First open → handler is invoked normally
//   - Duplicate open, whether the first stream is still in flight or has
//     completed → [codes.AlreadyExists]; handler is NOT invoked
//   - Store error → [codes.Internal] returned; handler is NOT invoked
//
// Streams are never replayed (#5430): over a [TwoPhaseStore] the stream
// takes the same in-flight lease as a unary call and completes it with no
// payload (or aborts it on a transient code or a panic), but every
// duplicate open — in flight or completed — is still
// [codes.AlreadyExists]. A stream's outcome is a sequence of messages
// that cannot be re-sent faithfully, so a client that loses a stream's
// outcome cannot recover it with a same-key retry; it must re-open with
// a fresh key or query the result through a unary call. Over a legacy
// store (no TwoPhaseStore) the answer is the same. Because nothing is
// replayed and no stream output is ever stored, a duplicate open can
// never receive another principal's data, whether or not the key is
// principal-bound (the #5559 guarantee holds trivially here).
//
// The key is read from the stream's incoming metadata
// ([grpc.ServerStream.Context] → [metadata.FromIncomingContext]). Because
// streams have no single request payload, dedup is keyed solely on the
// open-time metadata, exactly like the unary interceptor reads it from the
// per-RPC metadata.
//
// # Principal scoping (cross-caller key isolation)
//
// Identical contract to [UnaryServerInterceptor]: when
// [intersvcauth.CallerFromContext] returns a non-empty caller from ctx,
// the store key is prefixed with that caller so different peers cannot
// collide on the same raw key value, and a forwarded end-user scope token
// ([GRPCUserScopeMetadataKey], see [WithUserScopeKey]) is folded in so
// two end users behind one peer get separate leases. Unauthenticated
// paths (no caller in ctx) use the raw key unchanged.
//
// # Transient-failure semantics
//
// Symmetric with [UnaryServerInterceptor]: after the stream handler
// returns, the resulting [status.Status] code is inspected. The transient
// codes ([codes.Internal], [codes.Unavailable], [codes.DeadlineExceeded],
// [codes.ResourceExhausted], [codes.Aborted] — see [isTransientCode]) RELEASE the key so a
// same-key retry within the TTL re-opens the stream; non-transient codes
// leave it MARKED. Release requires the store to implement [Releaser];
// stores that don't are silently skipped (burn-on-error retained). Over
// a [TwoPhaseStore] the same split applies to the lease: a transient code
// or a panic aborts it, any other outcome completes it (with no replay
// payload).
//
// Plug into [grpc.NewServer] via [grpc.ChainStreamInterceptor] alongside
// the unary chain's [UnaryServerInterceptor]:
//
//	srv := grpc.NewServer(
//	    grpc.ChainUnaryInterceptor(idempotency.UnaryServerInterceptor(store, 24*time.Hour)),
//	    grpc.ChainStreamInterceptor(idempotency.StreamServerInterceptor(store, 24*time.Hour)),
//	)
//
// sec-pass-3 finding id 15 / issue #1355 (stream parity).
func StreamServerInterceptor(store Store, ttl time.Duration) grpc.StreamServerInterceptor {
	if store == nil {
		panic("idempotency.StreamServerInterceptor: store must not be nil")
	}
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		md, ok := metadata.FromIncomingContext(ss.Context())
		if !ok {
			return handler(srv, ss)
		}
		values := md.Get(GRPCMetadataKey)
		// Mirror the fix from UnaryServerInterceptor: scan for the first non-empty
		// value instead of only checking values[0] (issue #2457, sec-idem-grpc-01).
		key := firstNonEmpty(values)
		if key == "" {
			// No non-empty idempotency key — pass through.
			return handler(srv, ss)
		}
		// Sec #2753 (gRPC stream): mirror the HTTP middleware and unary
		// interceptor validation. Reject keys that are too long or contain
		// control/invalid-UTF8 bytes before the store is ever touched. Without
		// this guard an authenticated caller can pass an oversized key to fill
		// the backing store (DoS), or embed null bytes to spell the NUL-led
		// client namespace or a NUL-joined pre-#5586 key (clientKey.legacy).
		if !isValidKey(key) {
			return status.Error(codes.InvalidArgument, "invalid idempotency key")
		}

		// Mirrors the unary scoping.
		// Prefix with the verified caller when present; fall back to
		// raw key on unauthenticated paths (no behavioral regression).
		ck := clientKey{caller: intersvcauth.CallerFromContext(ss.Context()), key: key}

		// #4202: fold in the OPT-IN end-user scope token — identical contract
		// to [UnaryServerInterceptor]. Absent/malformed token falls back to
		// caller-only scoping (today's behavior); the cross-end-user
		// protection engages only when both ends are upgraded. isValidKey
		// bounds the token so a hostile oversized value cannot fill the store.
		if scope := firstNonEmpty(md.Get(GRPCUserScopeMetadataKey)); scope != "" && isValidKey(scope) {
			ck.scope = scope
		}

		// #5430: on a TwoPhaseStore a stream takes the same lease as a unary
		// call, but a stream cannot be replayed: every duplicate, in flight
		// or completed, gets codes.AlreadyExists, as before.
		if tp, ok := store.(TwoPhaseStore); ok {
			return streamTwoPhase(srv, ss, handler, tp, ck, ttl)
		}
		// #5586 / #5561: the framed client-namespace key, as for unary calls.
		key = ck.storeKey()

		// markKey prefers the fenced Mark/Unmark contract (issue #3989) when
		// the configured store implements it -- see [UnaryServerInterceptor].
		first, token, err := markKey(ss.Context(), store, key, ttl)
		if err != nil {
			return status.Error(codes.Internal, "idempotency store error")
		}
		if !first {
			// Duplicate within TTL.
			return status.Error(codes.AlreadyExists, "duplicate idempotency key")
		}

		// Panic-safe key release (issue #2869) — stream analogue of the unary
		// fix above. Without this defer a handler panic leaves the key marked
		// for the full TTL; same-key retry gets codes.AlreadyExists. Re-panic
		// so the outer RecoveryInterceptor converts it to codes.Internal.
		var handlerErr error
		func() {
			defer func() {
				if rec := recover(); rec != nil {
					releaseKey(ss.Context(), store, key, token)
					panic(rec) // re-panic: outer RecoveryInterceptor handles it
				}
			}()
			handlerErr = handler(srv, ss)
		}()

		// Stripe-style transient-failure release — identical contract to
		// [UnaryServerInterceptor]. Transient codes release the key so a
		// same-key retry re-opens the stream; non-transient codes leave it
		// marked. releaseKey prefers the fenced compare-and-delete (issue
		// #3989) when the store supports it, falling back to the plain
		// Releaser blind delete otherwise; release is best-effort and
		// store-optional.
		if isTransientCode(status.Code(handlerErr)) {
			releaseKey(ss.Context(), store, key, token)
		}
		return handlerErr
	}
}

// grpcReplayBinding returns the replay binding of a unary call keyed by ck
// and the replay-budget share its record is charged to; both are "" when
// the call is not bound to an end-user principal (#5559), so its reply is
// never stored.
//
//   - Only when the server opted in with [WithGRPCUserReplayBinding]
//     (#5563): a server-authenticated end user on ctx
//     ([authn.UserIDFromContext], stamped by a server interceptor that
//     runs before this one) binds the call to (calling service, scope
//     token, user) and charges the (calling service, user) share. The
//     user is not part of the store key, so two users presenting one key
//     share an entry: the second gets AlreadyExists (the #4202 squatting
//     answer), never the first's reply.
//   - Otherwise a forwarded end-user scope token binds it to (calling
//     service, token) and charges the calling service's share: the end
//     user behind a token is not visible here, since the token is derived
//     per key. This is the binding a call has had since #5559, stamped
//     user or not, so the records it writes and reads are main's.
//   - Otherwise a call whose ctx carries a stamped user the server did not
//     opt in to bind is unbound: it has an end user, so the call is not
//     the server's own and the extractor below is never asked to name it.
//   - Otherwise, when cfg carries a [WithReplayPrincipal] extractor that
//     names a principal p for ctx (#5562), the call is bound to, and
//     charged to, (calling service, declared p).
func grpcReplayBinding(ctx context.Context, ck clientKey, cfg serverConfig) (principal, share string) {
	uid, hasUser := authn.UserIDFromContext(ctx)
	if hasUser && cfg.grpcUserBinding {
		return grpcUserPrincipal(ck.caller, ck.scope, uid), grpcUserShare(ck.caller, uid)
	}
	if ck.scope != "" {
		return grpcPrincipal(ck.caller, ck.scope), principalBinding(replayKindGRPC, ck.caller)
	}
	if hasUser {
		return "", ""
	}
	if p := cfg.declaredPrincipal(ctx); p != "" {
		b := grpcDeclaredPrincipal(ck.caller, p)
		return b, b
	}
	return "", ""
}

// unaryTwoPhase is the [TwoPhaseStore] path of [UnaryServerInterceptor]
// (#5430). The lease lasts ttl, like the mark it replaces. A transient
// code or a panic aborts it so a same-key retry re-executes; any other
// outcome completes it. For a principal-bound call (principal is its
// binding, see [grpcReplayBinding]) the completion carries a replay
// record: the status code and message, plus the reply's protobuf encoding
// for codes.OK. An unbound call (principal == "") completes with no
// payload, so its reply is never stored and a duplicate gets
// AlreadyExists. A bound record is charged to budget under share; one
// that does not fit completes the key without it.
func unaryTwoPhase(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler, tp TwoPhaseStore, ck clientKey, principal, share string, ttl time.Duration, budget *replayBudget) (any, error) {
	fp := grpcFingerprint(info.FullMethod)
	// #5586: the lease lives in the client namespace; a record written
	// under the pre-#5586 key still answers the duplicate (see
	// beginClientKey, #5588).
	key := ck.storeKey()
	res, err := beginClientKey(ctx, tp, ck, ttl)
	if err != nil {
		return nil, status.Error(codes.Internal, "idempotency store error")
	}
	switch res.State {
	case StateAcquired:
	case StateInFlight:
		return nil, status.Error(codes.AlreadyExists, "duplicate idempotency key")
	case StateCompleted:
		return replayUnary(ctx, res.Result, fp, principal)
	default:
		return nil, status.Error(codes.Internal, "idempotency store error")
	}

	// Panic-safe (issue #2869): abort the lease, then re-panic for the
	// outer RecoveryInterceptor.
	var resp any
	var handlerErr error
	func() {
		defer func() {
			if rec := recover(); rec != nil {
				_ = tp.Abort(ctx, key, res.Token)
				panic(rec)
			}
		}()
		resp, handlerErr = handler(ctx, req)
	}()
	if isTransientCode(status.Code(handlerErr)) {
		_ = tp.Abort(ctx, key, res.Token)
		return resp, handlerErr
	}
	var (
		payload []byte
		charge  *replayCharge
	)
	if principal != "" {
		payload, charge = budgetedPayload(budget, share, unaryReplayRecord(fp, principal, resp, handlerErr), ttl)
	}
	// A Complete failure leaves the lease to expire and refunds the replay
	// charge: no record holds the payload (see serveTwoPhaseHTTP).
	if err := tp.Complete(ctx, key, res.Token, payload, ttl); err != nil {
		budget.refund(charge)
	}
	return resp, handlerErr
}

// unaryReplayRecord builds the gRPC replay record for a completed unary
// call, bound to principal. A codes.OK reply is recorded only when it is
// a protobuf message whose encoding fits [MaxReplayBodyBytes]; otherwise
// the record is marked not replayable and a same-key retry gets
// codes.AlreadyExists.
func unaryReplayRecord(fp, principal string, resp any, handlerErr error) replayRecord {
	st := status.Convert(handlerErr)
	rec := replayRecord{V: replayRecordVersion, K: replayKindGRPC, P: principal, FP: fp, C: uint32(st.Code()), M: st.Message()}
	if st.Code() != codes.OK {
		return rec
	}
	msg, ok := resp.(proto.Message)
	if !ok || msg == nil {
		rec.NR = true
		return rec
	}
	b, err := proto.Marshal(msg)
	if err != nil || len(b) > MaxReplayBodyBytes {
		rec.NR = true
		return rec
	}
	rec.T = string(msg.ProtoReflect().Descriptor().FullName())
	rec.R = b
	return rec
}

// replayUnary answers a same-key call whose key is already completed:
// the recorded status, or the recorded reply re-materialized through the
// global protobuf registry, with the [GRPCReplayedMetadataKey] response
// header set. Anything that cannot be replayed faithfully — a record not
// bound to the calling principal (#5559), another method's record, a
// not-replayable or undecodable record, an unregistered reply type — gets
// codes.AlreadyExists, the pre-#5430 answer. The principal check comes
// first, so an unbound call learns nothing about the record (not even
// whether it was written for another method).
func replayUnary(ctx context.Context, result []byte, fp, principal string) (any, error) {
	rec, ok := decodeReplayRecord(result)
	if !ok || rec.K != replayKindGRPC || !rec.boundTo(principal) {
		return nil, status.Error(codes.AlreadyExists, "duplicate idempotency key")
	}
	if rec.FP != fp {
		return nil, status.Error(codes.AlreadyExists, "idempotency key already used for a different request")
	}
	if rec.NR || rec.C > uint32(codes.Unauthenticated) {
		return nil, status.Error(codes.AlreadyExists, "duplicate idempotency key")
	}
	if code := codes.Code(rec.C); code != codes.OK {
		markReplayed(ctx)
		return nil, status.Error(code, rec.M)
	}
	mt, err := protoregistry.GlobalTypes.FindMessageByName(protoreflect.FullName(rec.T))
	if err != nil {
		return nil, status.Error(codes.AlreadyExists, "duplicate idempotency key")
	}
	msg := mt.New().Interface()
	if err := proto.Unmarshal(rec.R, msg); err != nil {
		return nil, status.Error(codes.AlreadyExists, "duplicate idempotency key")
	}
	markReplayed(ctx)
	return msg, nil
}

// markReplayed sets the [GRPCReplayedMetadataKey] response header. It is
// best-effort: outside a real server stream (a direct interceptor call)
// grpc.SetHeader fails, and the replay itself is still correct.
func markReplayed(ctx context.Context) {
	_ = grpc.SetHeader(ctx, metadata.Pairs(GRPCReplayedMetadataKey, "true"))
}

// streamTwoPhase is the [TwoPhaseStore] path of [StreamServerInterceptor]
// (#5430): a lease, then Complete with no payload, or Abort on a
// transient code or a panic. Streams are never replayed, so every
// non-acquired state is codes.AlreadyExists.
func streamTwoPhase(srv any, ss grpc.ServerStream, handler grpc.StreamHandler, tp TwoPhaseStore, ck clientKey, ttl time.Duration) error {
	ctx := ss.Context()
	key := ck.storeKey() // #5586, see unaryTwoPhase
	res, err := beginClientKey(ctx, tp, ck, ttl)
	if err != nil {
		return status.Error(codes.Internal, "idempotency store error")
	}
	if res.State != StateAcquired {
		return status.Error(codes.AlreadyExists, "duplicate idempotency key")
	}
	var handlerErr error
	func() {
		defer func() {
			if rec := recover(); rec != nil {
				_ = tp.Abort(ctx, key, res.Token)
				panic(rec)
			}
		}()
		handlerErr = handler(srv, ss)
	}()
	if isTransientCode(status.Code(handlerErr)) {
		_ = tp.Abort(ctx, key, res.Token)
		return handlerErr
	}
	_ = tp.Complete(ctx, key, res.Token, nil, ttl)
	return handlerErr
}

// firstNonEmpty returns the first non-empty string from values, or "" if all
// entries are empty or values is nil. Used by [UnaryServerInterceptor] and
// [StreamServerInterceptor] to extract the idempotency key from incoming gRPC
// metadata that may carry multiple values for the same key — for example a
// gateway that prepends an empty placeholder: ["", "real-key"]. Checking only
// values[0] would treat such metadata as opt-out, silently bypassing dedup
// (issue #2457, sec-idem-grpc-01).
func firstNonEmpty(values []string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// isTransientCode reports whether a gRPC status code denotes a
// transient server-side failure analogous to an HTTP 5xx — the class
// for which [UnaryServerInterceptor] releases the idempotency key so a
// same-key retry re-executes the handler. The set mirrors the codes a
// gRPC client's retry policy would treat as retriable transient errors:
//
//   - [codes.Internal], [codes.Unavailable], [codes.DeadlineExceeded],
//     [codes.ResourceExhausted]: server-side failures where the operation
//     may not have completed.
//   - [codes.Aborted]: gRPC's documented transaction-conflict /
//     serialization-failure code ("the operation was aborted" — it did
//     NOT complete and IS retriable). A DB-transaction handler that
//     returns Aborted on a serialization conflict must release the key so
//     the same-key retry re-runs, rather than burning the key for the full
//     TTL and forcing every retry into [codes.AlreadyExists] with no
//     committed side effect (issue #3307).
func isTransientCode(c codes.Code) bool {
	switch c {
	case codes.Internal, codes.Unavailable, codes.DeadlineExceeded, codes.ResourceExhausted, codes.Aborted:
		return true
	default:
		return false
	}
}

// clientConfig holds the optional configuration for
// [GRPCUnaryClientInterceptor], assembled from the [ClientOption]
// varargs. The zero value forwards only the raw idempotency key —
// exactly the pre-#4202 behavior — so an unconfigured interceptor is a
// drop-in for the old no-arg form.
type clientConfig struct {
	// userScopeKey is the per-deployment HMAC key used to derive the
	// end-user scope token. When empty, the interceptor forwards only the
	// raw idempotency key (backward-compatible default); when non-empty
	// AND an authenticated end-user is present on ctx, the interceptor
	// ALSO forwards the derived token under [GRPCUserScopeMetadataKey].
	userScopeKey []byte
}

// ClientOption configures [GRPCUnaryClientInterceptor]. Options are
// additive and order-independent; passing none yields the historical
// raw-key-only behavior.
type ClientOption func(*clientConfig)

// WithUserScopeKey enables cross-end-user idempotency isolation over the
// gRPC hop (issue #4202) by giving the client interceptor a per-deployment
// keying secret. When set (non-empty) AND the outbound context carries an
// authenticated end-user identity ([authn.UserIDFromContext]), every
// idempotency-key-bearing RPC also forwards a non-reversible HMAC-SHA256
// of (end-user-id + raw key) under [GRPCUserScopeMetadataKey]; the
// receiving [UnaryServerInterceptor] / [StreamServerInterceptor] fold that
// token into their store key so two distinct end-users sending the same
// raw key behind a shared calling service no longer collide.
//
// The token is also what lets the receiving [UnaryServerInterceptor]
// REPLAY a completed call to a retry (#5430): it records the outcome
// bound to (calling service, token) and replays it only to that same
// principal. Without the token a completed duplicate gets
// [codes.AlreadyExists], never a replay, because the key would be shared
// by every end user this client forwards (#5559).
//
// Reuse an EXISTING per-deployment secret rather than minting a new
// required one — the inter-service auth signing key (the bytes behind
// INTERSVC_AUTH_KEY, already provisioned wherever these RPCs are
// authenticated) is the natural choice:
//
//	idempotency.GRPCUnaryClientInterceptor(
//	    idempotency.WithUserScopeKey(intersvcAuthKeyBytes),
//	)
//
// The key never leaves the calling process — only its HMAC output rides
// the wire — so the secret's confidentiality is preserved and the raw
// user-ID is never exposed. An empty key (the default) disables the
// feature with no behavioral change. The cross-end-user protection
// requires BOTH ends upgraded: an old client sends no token, and an old
// server ignores the unknown metadata — either way the hop degrades to
// caller-only scoping (see [UnaryServerInterceptor]).
func WithUserScopeKey(key []byte) ClientOption {
	return func(c *clientConfig) { c.userScopeKey = key }
}

// GRPCUnaryClientInterceptor returns a [grpc.UnaryClientInterceptor]
// that reads the idempotency key from the request context (stamped by
// [HTTPMiddleware] via [ContextWithIdempotencyKey]) and appends it to
// the outgoing gRPC metadata so the receiving service can deduplicate
// the same idempotency key across transport boundaries.
//
// Behavior:
//   - Key present in ctx → key is appended to outgoing metadata as
//     [GRPCMetadataKey] and the RPC proceeds normally.
//   - Key absent (empty string from [IdempotencyKeyFromContext]) →
//     metadata is not modified; RPC proceeds unchanged.
//   - The interceptor never rejects or retries an RPC; it is
//     purely additive. Failures in the RPC itself propagate unchanged.
//
// End-user scoping (opt-in, issue #4202): pass [WithUserScopeKey] to
// ALSO forward a non-reversible end-user scope token whenever an
// authenticated end-user ([authn.UserIDFromContext]) is on ctx. Without
// that option the interceptor behaves exactly as it did before #4202
// (raw key only) — the varargs are additive, so an existing
// `GRPCUnaryClientInterceptor()` call site is unaffected.
//
// Wire into a [grpc.NewClient] via [grpc.WithChainUnaryInterceptor]:
//
//	conn, err := grpc.NewClient(target,
//	    grpc.WithChainUnaryInterceptor(
//	        idempotency.GRPCUnaryClientInterceptor(
//	            idempotency.WithUserScopeKey(intersvcAuthKeyBytes), // opt-in #4202
//	        ),
//	        resilience.UnaryClientInterceptor(breaker, retry),
//	    ),
//	)
//
// Composition order: idempotency BEFORE resilience (outermost) so the
// key is in metadata on every retry attempt the resilience interceptor
// issues, not just the first.
func GRPCUnaryClientInterceptor(opts ...ClientOption) grpc.UnaryClientInterceptor {
	var cfg clientConfig
	for _, o := range opts {
		o(&cfg)
	}
	return func(
		ctx context.Context,
		method string,
		req, reply any,
		cc *grpc.ClientConn,
		invoker grpc.UnaryInvoker,
		opts ...grpc.CallOption,
	) error {
		if key := IdempotencyKeyFromContext(ctx); key != "" {
			// Upsert rather than append: if a prior interceptor or calling code
			// already set idempotency-key in the outgoing metadata, AppendToOutgoingContext
			// would add a second value and the server reads values[0] (the OLD key),
			// silently ignoring the context-propagated key (issue #2440, idem-grpc-02).
			// Instead, copy the existing outgoing metadata and call Set which replaces
			// any prior idempotency-key values with exactly one entry.
			md, ok := metadata.FromOutgoingContext(ctx)
			if !ok {
				md = metadata.New(nil)
			} else {
				md = md.Copy()
			}
			md.Set(GRPCMetadataKey, key)
			// #4202: when a per-deployment keying secret is configured and an
			// authenticated end-user is present, forward the non-reversible
			// end-user scope token ALONGSIDE the raw key. The raw uid never
			// hits the wire — only its HMAC — preserving the privacy posture
			// the HTTP path deliberately keeps (it forwards the raw key, not
			// the uid-scoped composite). Set (not Append) so a re-invocation
			// on a retry carries exactly one token value.
			if len(cfg.userScopeKey) > 0 {
				if uid, ok := authn.UserIDFromContext(ctx); ok {
					md.Set(GRPCUserScopeMetadataKey, deriveUserScopeToken(cfg.userScopeKey, uid, key))
				}
			}
			ctx = metadata.NewOutgoingContext(ctx, md)
		}
		return invoker(ctx, method, req, reply, cc, opts...)
	}
}

// deriveUserScopeToken returns the wire-safe end-user scope token for the
// (uid, rawKey) pair under the per-deployment HMAC key (issue #4202).
//
// The token is HMAC-SHA256 over a length-framed (uid, rawKey) message,
// base64url-encoded (no padding, so it is a valid gRPC metadata value and
// carries no control/NUL bytes). Properties that make it the right
// primitive for the wire-contract:
//
//   - Non-reversible: the far side receives only the MAC, never the uid,
//     so the end-user identity cannot be recovered from the metadata —
//     privacy parity with the HTTP path, which forwards the raw key and
//     deliberately withholds the uid.
//   - Keyed: without the per-deployment secret an attacker cannot compute
//     (or dictionary-attack a small uid space to confirm) a victim's
//     token, so it cannot be forged to force a cross-user collision. An
//     attacker only ever controls its OWN uid, which derives a DIFFERENT
//     token — the squatting vector the issue describes is closed.
//   - Collision-safe framing: the uid is length-prefixed (8-byte big
//     endian) before the raw key, so two distinct (uid, rawKey) pairs can
//     never map to the same MAC input via boundary ambiguity (e.g.
//     uid="ab"+key="c" vs uid="a"+key="bc"). The raw key already rejects
//     NUL via isValidKey, but length-framing the uid removes the
//     assumption entirely.
func deriveUserScopeToken(hmacKey []byte, uid, rawKey string) string {
	mac := hmac.New(sha256.New, hmacKey)
	var lp [8]byte
	binary.BigEndian.PutUint64(lp[:], uint64(len(uid)))
	mac.Write(lp[:])
	mac.Write([]byte(uid))
	mac.Write([]byte(rawKey))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}
