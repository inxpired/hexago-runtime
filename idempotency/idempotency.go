// Package idempotency provides a deduplication primitive for cross-
// service request flows: HTTP handlers that want to dedupe POST
// requests by `Idempotency-Key` header, eventbus consumers that need
// to dedupe a domain event a producer (client retry, operator replay,
// an at-least-once producer upstream of Hexago) re-publishes, and any
// other service-call shape where "have I processed this key before?"
// is a load-bearing question. This is APPLICATION-level dedup, not
// broker-level dedup — on core NATS (the default) the shipped
// [github.com/inxpired/hexago-runtime/eventbus.NATSBus] rides plain
// pub/sub (fire-and-forget / at-most-once) and never redelivers a wire
// message on its own; under NATSConfig.JetStream (--delivery jetstream)
// the durable consumers DO redeliver (nak, AckWait expiry), up to a
// finite per-message MaxDeliver budget (#5419). Over a [TwoPhaseStore]
// ConsumerWrap tells those redeliveries apart: a duplicate of a
// completed event is skipped, and one that meets a live in-flight lease
// returns eventbus.RetryLater, which the JetStream consumer naks with a
// delay instead of acking (#5116). See [ConsumerWrap]'s doc for the full
// distinction (#2438, #3882, #4562, #5145).
//
// # Design
//
// The package exposes a single small contract — [Store.Mark] —
// and a default in-process implementation [MemoryStore]. HTTP
// middleware, the gRPC interceptors and eventbus
// consumer wraps build on top, and one Store instance serves them
// all. It does NOT give them one key space (#5586): a key a client
// chooses (the HTTP Idempotency-Key header, gRPC idempotency-key
// metadata) is stored in a client namespace of its own, so a client can
// never complete, or hold in flight, the key an event consumer dedupes
// by. Before, an unauthenticated request carrying
// `Idempotency-Key: payment.settled:p-123` that got any non-transient
// answer made the consumer skip that event. HTTP and gRPC share the
// client namespace, so one client key still dedupes across both. Consumer
// keys are unchanged; a client record written before #5586 still dedupes
// its retries (see HTTPMiddleware).
//
// # Transient-failure semantics (Stripe-style)
//
// Idempotency keys exist to protect against client retries after a
// transient server failure. The correct contract — used by Stripe,
// GitHub, and the OpenAPI Initiative draft — is:
//
//   - **2xx success**: key is permanently recorded for the TTL window;
//     same-key retries within TTL are deduplicated (cached).
//   - **4xx client error**: key is permanently recorded; same-key
//     retries within TTL also see the cached error (client sent a
//     bad request; retrying with the same bad inputs is pointless).
//   - **5xx / transient server error**: key is RELEASED (un-marked)
//     so the client can retry the same key within the TTL and the
//     handler re-executes. This is the critical case idempotency
//     keys exist for — a handler that failed due to a transient
//     backend condition (DB timeout, downstream 503) must be
//     retryable with the same client-side key. Burning the key on
//     a 5xx defeats the purpose.
//
// The HTTP middleware and [ConsumerWrap] both implement this contract.
// Release is performed via the optional [Releaser] interface — Stores
// that implement it get correct transient-failure semantics; Stores
// that don't (custom implementations pre-dating this contract) retain
// the old burn-on-error behavior. The built-in [MemoryStore] and
// `idempotency/redisstore.Store` both implement [Releaser].
//
// # Lease fencing (avoid stale-release clobbering)
//
// Plain [Releaser.Unmark] is a blind delete-by-key with no ownership
// check: a stale or late release call can clobber an ACTIVE mark held by
// a different logical holder (issue #3989 -- see [Fencer]'s docs for the
// full failure sequence). The optional [Fencer] interface closes this gap
// with a fencing-token compare-and-delete, the same idiom Redlock-style
// distributed locks use. [HTTPMiddleware], [ConsumerWrap],
// [UnaryServerInterceptor], and [StreamServerInterceptor] all prefer
// [Fencer] over plain [Releaser] when the configured Store implements
// both. The built-in [MemoryStore] and
// `idempotency/redisstore.Store` both implement [Fencer].
//
// # Two-phase stores
//
// [Store.Mark] records a key BEFORE the work runs, so it cannot tell an
// in-flight key from a completed one: a duplicate that sees the mark
// must guess "done", and a consumer that crashes mid-handler turns every
// broker redelivery into a silent skip (#5116). The optional
// [TwoPhaseStore] interface records a short in-flight lease first
// ([TwoPhaseStore.Begin]) and promotes it to a completed recording only
// after the work succeeded ([TwoPhaseStore.Complete]); a failure aborts
// the lease ([TwoPhaseStore.Abort]). [ConsumerWrap] prefers it: a
// duplicate that meets a live lease returns eventbus.RetryLater (the
// JetStream transport naks it with a delay) instead of nil, and a
// crashed holder's lease expires after [DefaultConsumerLease] (tune it
// with [WithInFlightLease]) so the next redelivery runs the handler.
// [MemoryStore] and `idempotency/redisstore.Store` both
// implement it; legacy recordings read as completed, so old and new
// replicas interoperate during a rolling deploy.
//
// # Several handlers on one event
//
// [ConsumerWrap]'s dedup key is the [EventKeyFn] result alone, with no
// handler identity. Two handlers on one event that share a store and a
// key function therefore share one recording, and the first to run
// suppresses the other (#5429). Wrap each sibling with
// [ConsumerWrapNamed] and a distinct name: its key is
// name+"\x00"+key, so every sibling keeps its own dedup state. A
// JetStream redelivery (including an in-flight retry-later nak) reaches
// every handler on the subject, which is why the siblings need their own
// keys to collapse it.
//
// # Response replay
//
// Over a [TwoPhaseStore], [HTTPMiddleware] and [UnaryServerInterceptor]
// record the outcome of a completed request and answer a same-key retry
// with it, instead of a bare 409 / codes.AlreadyExists (#5430): the HTTP
// status, allow-listed headers and body (marked [HTTPReplayedHeader]), or
// the gRPC reply or non-transient status (marked
// [GRPCReplayedMetadataKey]). That is what makes a retry after a LOST
// response safe — the case resilience retries a keyed POST for.
// A record answers only the request it was written for (method, path and
// query; or the gRPC method), never one over [MaxReplayBodyBytes], never
// a streamed, hijacked or streaming-RPC response; those, an in-flight
// duplicate and stores without TwoPhaseStore keep the 409 /
// AlreadyExists answer.
//
// A replay never crosses principals (#5559). A response is recorded, and
// replayed, only when the request is bound to an end-user principal —
// HTTP: an authenticated user on the context when [HTTPMiddleware] runs
// (the auth middleware wrapped outside it); gRPC: an end-user scope token
// forwarded by a client configured with [WithUserScopeKey] — and only to
// a retry from that same principal. A request without one (an
// unauthenticated route, an auth check inside the wrapped handler, a
// fan-out peer forwarding no token) shares its key with every caller
// presenting it, so its response is never stored and a completed
// duplicate gets the 409 / AlreadyExists, never another caller's
// response. Records written before #5559 carry no binding and are never
// replayed.
//
// # Backend abstraction
//
// [Store] is an interface; the substrate ships [MemoryStore] for
// monolith deployments + tests. Production deployments running on
// Redis, MySQL, or another shared backend implement [Store] in a
// per-project package and pass it to the middleware / consumer
// wrappers. Hexago intentionally doesn't bake a vendor opinion
// here: cache-shaped backends are a separate concern.
//
// Issue #975 corrected transient-failure key-release semantics.
package idempotency

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"sync"
	"time"
)

// Store is the deduplication contract. Implementations record keys
// with a TTL; subsequent [Mark] calls within the TTL return
// firstTime=false, signaling the caller to skip re-processing.
//
// Mark is the only required operation — a 1-bit answer per key is
// sufficient for the at-least-once dedup pattern. Richer Stores
// (e.g. one that records the original HTTP response so duplicate
// requests can replay it) are a separate concern, layered on top of
// Mark.
//
// Implementations MUST be safe for concurrent use across
// goroutines. The MemoryStore documentation describes the
// concurrent-safety contract.
//
// Stores that want to support transient-failure key release (see
// package-level documentation) should also implement [Releaser].
type Store interface {
	// Mark records key with the supplied TTL. Returns
	// firstTime=true when the key is new (or when its prior
	// recording has expired); firstTime=false when a non-expired
	// recording already exists.
	//
	// ttl=0 means "no expiry" — the key remains marked for the
	// lifetime of the Store. ttl<0 is treated as 0 by
	// MemoryStore; other implementations may surface it as an
	// error.
	//
	// ctx is honored for cancellation; an in-flight Mark whose
	// ctx is cancelled returns ctx.Err() without recording the
	// key. The MemoryStore's Mark is non-blocking and rarely
	// observes cancellation, but Redis / DB-backed stores may.
	Mark(ctx context.Context, key string, ttl time.Duration) (firstTime bool, err error)
}

// Releaser is an optional extension to [Store] that enables correct
// transient-failure semantics (Stripe-style). Stores that implement
// Releaser allow [HTTPMiddleware] and [ConsumerWrap] to un-mark a
// key when the downstream handler returns a 5xx / transient error,
// so the client can retry the same idempotency key within the TTL
// and the handler will re-execute.
//
// Implementing Releaser is OPTIONAL — it is a progressively-
// enhanced interface. Stores that don't implement it retain the old
// behavior (key burned even on server error). The built-in
// [MemoryStore] and `idempotency/redisstore.Store` both
// implement Releaser.
//
// Implementors MUST be safe for concurrent use.
type Releaser interface {
	// Unmark removes the recording for key, returning an error if
	// the underlying storage operation fails. Unmark is a best-
	// effort operation: if the key has already expired naturally,
	// Unmark is a no-op (not an error).
	//
	// Caller-ctx cancellation does NOT prevent the release (#1984):
	// Unmark is invoked from the transient-failure path (5xx defer,
	// deadline, disconnect) where the caller ctx is frequently
	// already Done — yet that is exactly when the key MUST be freed
	// so the client's retry can re-execute. Implementations therefore
	// release the key even on a cancelled ctx (using a detached/
	// bounded context for any blocking I/O); honoring cancellation
	// here would reproduce the silent-no-release bug.
	Unmark(ctx context.Context, key string) error
}

// Fencer is an optional extension to [Store] that closes a lease-fencing
// gap in [Releaser]: [Releaser.Unmark] is a blind delete-by-key with no
// ownership check, so a stale or late release call can clobber an ACTIVE
// mark held by a different logical holder. Concretely (issue #3989): holder
// A Marks key K and begins processing; A's recording lapses (TTL elapses, or
// A is superseded) while A is still in-flight, so a legitimate retry --
// holder B -- Marks K fresh (firstTime=true) and begins its own processing;
// then A's original goroutine finally reaches its deferred Unmark(K) call
// and blindly deletes B's still-active recording. A third delivery now
// Marks K again and runs concurrently with B, defeating the
// single-inner-invocation guarantee Mark exists to provide.
//
// Fencer closes this gap with the classic distributed-lock "fencing token"
// idiom (the same pattern Redlock / Chubby-style leases use): MarkFenced
// returns an opaque per-call token identifying the CURRENT holder of key;
// UnmarkFenced releases key only when the caller presents that same token
// (compare-and-delete). A's stale Unmark call -- presenting A's original,
// now-superseded token -- silently no-ops instead of deleting B's entry,
// because B's MarkFenced call stored a NEW token when it took over.
//
// Fencer is OPTIONAL, exactly like [Releaser] -- implementing it is a
// progressive enhancement. [HTTPMiddleware], [ConsumerWrap],
// [UnaryServerInterceptor], and [StreamServerInterceptor] all prefer Fencer
// over the plain [Releaser] contract when the configured Store implements
// both, falling back to the unfenced Releaser behavior for Stores that only
// implement that (old burn-on-error-adjacent behavior retained -- no
// regression for custom Store implementations that haven't upgraded). The
// built-in [MemoryStore] and `idempotency/redisstore.Store` both
// implement Fencer.
//
// Implementors MUST be safe for concurrent use, and MUST make MarkFenced's
// token generation + storage atomic with the check-and-set Mark performs --
// the same atomicity requirement [Store.Mark] already has, just carrying a
// token alongside.
type Fencer interface {
	// MarkFenced behaves exactly like [Store.Mark], but additionally
	// returns an opaque token identifying this call as the current holder
	// of key. Pass token to UnmarkFenced to release. The token has no
	// meaning outside that pairing -- treat it as a capability, not an
	// identity; do not persist, log, or expose it to external callers.
	MarkFenced(ctx context.Context, key string, ttl time.Duration) (firstTime bool, token string, err error)

	// UnmarkFenced releases key ONLY IF token equals the token most
	// recently returned by a successful MarkFenced call for key
	// (compare-and-delete). If a different holder has since re-Marked the
	// key (token mismatch) -- or the key is already absent or expired --
	// UnmarkFenced is a no-op: it must NEVER delete an entry it does not
	// currently own. An empty token never matches anything: this both
	// rejects obviously-misused calls and guards against colliding with
	// entries written by the unfenced [Store.Mark], which never
	// populates a token.
	//
	// Like [Releaser.Unmark], caller-ctx cancellation must NOT prevent
	// the release -- see [Releaser.Unmark]'s docs for the rationale
	// (#1984); the same transient-failure release path applies here.
	UnmarkFenced(ctx context.Context, key, token string) error
}

// newFenceToken returns a random opaque token suitable for [Fencer]'s
// ownership contract: 128 bits of crypto/rand entropy, hex-encoded.
// Collision probability across concurrent MarkFenced calls is
// astronomically low, even across a long-running store's full lifetime --
// the same entropy budget UUIDv4 and session-token generators rely on.
func newFenceToken() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// markKey marks key using the best contract store implements: [Fencer]'s
// MarkFenced when available (returning a token the caller must pass to
// the paired [releaseKey] call), falling back to plain [Store.Mark]
// (token=="") for stores that only implement the unfenced contract. Used
// by [HTTPMiddleware], [ConsumerWrap], [UnaryServerInterceptor], and
// [StreamServerInterceptor] so all four transports share one Mark/Unmark
// upgrade path -- issue #3989.
func markKey(ctx context.Context, store Store, key string, ttl time.Duration) (firstTime bool, token string, err error) {
	if fencer, ok := store.(Fencer); ok {
		return fencer.MarkFenced(ctx, key, ttl)
	}
	firstTime, err = store.Mark(ctx, key, ttl)
	return firstTime, "", err
}

// releaseKey releases key from store using the best contract store
// implements: [Fencer]'s UnmarkFenced compare-and-delete (paired with the
// token [markKey] returned) when available, falling back to the plain
// [Releaser] blind delete for stores that only implement that. token is
// ignored on the Releaser fallback path. Best-effort: every call site
// intentionally discards the error -- the key will naturally expire at
// TTL, so a release failure is a degradation, not a correctness hole.
func releaseKey(ctx context.Context, store Store, key, token string) {
	if fencer, ok := store.(Fencer); ok {
		_ = fencer.UnmarkFenced(ctx, key, token)
		return
	}
	if rel, ok := store.(Releaser); ok {
		_ = rel.Unmark(ctx, key)
	}
}

// MemoryStore is the default in-process [Store] implementation.
// Backed by a sync.RWMutex-protected map; eviction is lazy on
// access (expired keys are detected at Mark time and overwritten
// with a fresh recording, which is the correct firstTime=true
// behavior).
//
// Call [MemoryStore.StartSweepDefault] (ctx) at boot: [NewMemoryStore]
// starts no goroutine, and lazy eviction only reclaims a key that is used
// again, so without a sweeper one-shot keys stay in memory for the life of
// the process.
//
// Suitable for:
//   - Monolith deployments (single replica; in-process state is
//     authoritative)
//   - Tests
//   - Low-traffic services that don't need the cross-replica
//     coherence Redis would provide
//
// Not suitable for:
//   - Multi-replica deployments where the same idempotency key
//     might land on different replicas (a duplicate would slip
//     past)
//   - Long-running services with high key cardinality and no
//     bounded TTL — a sweeper removes only expired entries, so set a
//     reasonable TTL on every Mark call.
//
// The zero value is not usable — call [NewMemoryStore].
type MemoryStore struct {
	mu      sync.RWMutex
	entries map[string]memEntry // key → recording
	now     func() time.Time
}

// memEntry is one MemoryStore recording: an expiry (zero = never expire)
// and, when written via [MemoryStore.MarkFenced] or [MemoryStore.Begin],
// the token that owns it. Entries written via the plain (unfenced)
// [MemoryStore.Mark] carry an empty token — [MemoryStore.UnmarkFenced]
// never matches an empty token, so a fenced release can't accidentally
// clobber an unfenced entry. phase tells a legacy mark (the zero value)
// from a two-phase in-flight lease or completed recording (#5116), and
// result is the payload a completed recording stores.
type memEntry struct {
	expiry time.Time
	token  string
	phase  memPhase
	result []byte
}

// NewMemoryStore constructs an empty MemoryStore. now defaults to
// [time.Now]; tests inject a deterministic clock via
// [MemoryStoreWithClock].
//
// It starts no sweeper: call [MemoryStore.StartSweepDefault] (ctx) at boot,
// or expired entries accumulate.
//
//	store := idempotency.NewMemoryStore()
//	store.StartSweepDefault(ctx)
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		entries: make(map[string]memEntry),
		now:     time.Now,
	}
}

// MemoryStoreWithClock constructs a MemoryStore using the supplied
// now function. Tests use this to advance simulated time without
// real-clock dependencies.
func MemoryStoreWithClock(now func() time.Time) *MemoryStore {
	return &MemoryStore{
		entries: make(map[string]memEntry),
		now:     now,
	}
}

// Mark satisfies [Store.Mark]. Returns firstTime=true on first call
// or after expiry; firstTime=false on duplicate within TTL.
//
// The implementation takes a write lock for the duration of the
// check-and-set so concurrent callers with the same key see
// exactly one firstTime=true even under contention. ctx
// cancellation is checked on entry but not during the lock —
// MemoryStore's lock hold-time is short (a single map operation).
func (s *MemoryStore) Mark(ctx context.Context, key string, ttl time.Duration) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.markLocked(s.now(), key, ttl, ""), nil
}

// MarkFenced satisfies [Fencer.MarkFenced]. Identical check-and-set
// semantics to [MemoryStore.Mark], but generates and stores a fresh
// fencing token on every successful (firstTime=true) call, returning it
// so the caller can present it back to [MemoryStore.UnmarkFenced].
func (s *MemoryStore) MarkFenced(ctx context.Context, key string, ttl time.Duration) (bool, string, error) {
	if err := ctx.Err(); err != nil {
		return false, "", err
	}
	token, err := newFenceToken()
	if err != nil {
		return false, "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.markLocked(s.now(), key, ttl, token) {
		return false, "", nil
	}
	return true, token, nil
}

// markLocked performs the check-and-set shared by Mark and MarkFenced.
// Callers MUST hold s.mu for writing. token is stored alongside the expiry
// (empty for the unfenced Mark path); returns whether this call recorded a
// fresh entry (firstTime).
func (s *MemoryStore) markLocked(now time.Time, key string, ttl time.Duration, token string) bool {
	e, ok := s.entries[key]
	if ok && (e.expiry.IsZero() || now.Before(e.expiry)) {
		// Existing non-expired recording — duplicate.
		return false
	}
	// New key, or expired entry being refreshed.
	var expiry time.Time // zero sentinel: never expire
	if ttl > 0 {
		expiry = now.Add(ttl)
	}
	s.entries[key] = memEntry{expiry: expiry, token: token}
	return true
}

// Unmark satisfies [Releaser.Unmark]. Removes the recording for key
// so a subsequent [Mark] call returns firstTime=true again. Used by
// [HTTPMiddleware] and [ConsumerWrap] after a transient 5xx handler
// failure — the idempotency key is released so the client can retry
// the same key within the TTL and the handler will re-execute.
//
// Unmark is a no-op (not an error) if the key is absent or already
// expired. Per the [Releaser] contract (#1984), caller-ctx cancellation
// does NOT prevent the release: the map delete is non-blocking, so there
// is no I/O to cancel and the ctx is intentionally ignored — honoring it
// would leave the key marked on the exact transient-failure path Unmark
// exists to handle, reproducing the silent-no-release bug fixed in the
// redisstore implementation.
//
// Unmark is a BLIND delete — it does not check ownership, so a stale or
// late call can clobber an active recording written by a different
// holder (issue #3989). Callers that hold a token from
// [MemoryStore.MarkFenced] should call [MemoryStore.UnmarkFenced] instead,
// which only releases key when the token still matches the current
// holder. Unmark is retained unchanged for callers using the plain
// (unfenced) [Store]/[Releaser] contract.
func (s *MemoryStore) Unmark(_ context.Context, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.entries, key)
	return nil
}

// UnmarkFenced satisfies [Fencer.UnmarkFenced]. Releases key ONLY IF
// token matches the token stored by the most recent successful
// [MemoryStore.MarkFenced] call for key (compare-and-delete) — a stale
// token (a superseded holder, or a holder whose entry has since been
// replaced by a fresh MarkFenced call) leaves the current recording
// untouched. An empty token never matches anything, so it can never
// accidentally release an entry written by the unfenced [MemoryStore.Mark]
// (which stores token="").
//
// Like [MemoryStore.Unmark], caller-ctx cancellation does NOT prevent the
// release — the map operation is non-blocking, so there is no I/O to
// cancel, and honoring cancellation would reproduce the same
// silent-no-release bug #1984 fixed for the unfenced path.
func (s *MemoryStore) UnmarkFenced(_ context.Context, key, token string) error {
	if token == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if e, ok := s.entries[key]; ok && e.token == token {
		delete(s.entries, key)
	}
	return nil
}

// Sweep removes expired entries from the in-memory map. Optional —
// the lazy-on-access path in [Mark] is sufficient for correctness;
// Sweep gives projects with high key cardinality + low Mark rate
// an explicit GC hook. Returns the count of entries removed.
//
// Callers typically wire Sweep into a `time.Ticker` goroutine at
// boot, or call it from a /admin endpoint. No goroutine is
// spawned by NewMemoryStore — the caller owns the cadence. Most
// callers should prefer [MemoryStore.StartSweepDefault] /
// [MemoryStore.StartSweep] over calling Sweep directly: without a
// caller-owned cadence, Sweep is never invoked and s.entries grows
// monotonically — the lazy-on-access path in [Mark] only reclaims a
// key when THAT SAME key is re-Marked after expiry, which rarely
// happens for write-once idempotency keys (payment/webhook/RPC dedup)
// (issue #4198).
func (s *MemoryStore) Sweep() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	removed := 0
	for k, e := range s.entries {
		if e.expiry.IsZero() {
			continue
		}
		if !now.Before(e.expiry) {
			delete(s.entries, k)
			removed++
		}
	}
	return removed
}

// defaultSweepInterval is how often [MemoryStore.StartSweepDefault]
// calls [MemoryStore.Sweep]. Frequent enough that an abandoned
// idempotency key doesn't outlive its usefulness by much past its TTL,
// infrequent enough that the periodic full-map Lock is negligible.
// The generated auth refresh-token repository uses the same value, so both
// in-memory stores in a generated project share one sweep cadence.
const defaultSweepInterval = 15 * time.Minute

// StartSweepDefault is the zero-argument boot entry point: it runs
// [MemoryStore.StartSweep] with [defaultSweepInterval]. This is what the
// generated composition root calls at the `@hexago:wire:idempotency`
// marker so [MemoryStore.Sweep] actually runs somewhere instead of being
// caller-owned-and-never-invoked (issue #4198) — under steady traffic
// with distinct one-shot idempotency keys, s.entries would otherwise
// grow without bound for the life of the process.
func (s *MemoryStore) StartSweepDefault(ctx context.Context) {
	s.StartSweep(ctx, defaultSweepInterval)
}

// StartSweep launches a background goroutine that calls [MemoryStore.Sweep]
// every interval until ctx is cancelled — mirroring the shape of the
// generated auth refresh-token repository's StartSweep (same ticker +
// ctx.Done lifecycle, same "safe to call at most once per store" contract).
// A non-positive interval disables the sweep: StartSweep returns
// immediately and spawns no goroutine, so a project can opt out by
// passing 0 (or by never calling StartSweep/StartSweepDefault at all —
// Sweep remains purely caller-owned as documented on [MemoryStore.Sweep]).
//
// The goroutine holds no reference the caller needs to release beyond
// cancelling ctx: on cancellation it stops its ticker and returns, so a
// generated main.go that constructs the store with context.Background()
// (idempotency store construction runs before signal.NotifyContext) still
// leaks nothing — the goroutine simply lives for the process lifetime and
// exits at process exit, the same posture the refresh-token sweep uses.
//
// The goroutine cannot be waited for. A composition root that must not
// return while a sweep is running uses [MemoryStore.RunSweep] /
// [MemoryStore.RunSweepDefault] on its own goroutine instead (#5549).
func (s *MemoryStore) StartSweep(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		return
	}
	go s.RunSweep(ctx, interval)
}

// RunSweepDefault is the blocking form of [MemoryStore.StartSweepDefault]:
// [MemoryStore.RunSweep] with [defaultSweepInterval]. Generated projects
// scaffolded since #5549 run it on a goroutine counted in the composition
// root's sweep WaitGroup:
//
//	sweepWG.Add(1)
//	go func() {
//	    defer sweepWG.Done()
//	    idempotencyStore.RunSweepDefault(ctx)
//	}()
func (s *MemoryStore) RunSweepDefault(ctx context.Context) {
	s.RunSweep(ctx, defaultSweepInterval)
}

// RunSweep calls [MemoryStore.Sweep] every interval until ctx is
// cancelled, then returns once no sweep is running. It is the blocking form
// of [MemoryStore.StartSweep] (#5549): the caller owns the goroutine, so it
// can wait for it on shutdown — cancel ctx, then wait — the way the
// generated main.go waits for the outbox relay's Run. A non-positive
// interval returns at once.
func (s *MemoryStore) RunSweep(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		return
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.Sweep()
		}
	}
}

// Len reports the current entry count, including expired-but-
// not-yet-evicted entries. Useful for monitoring + capacity
// planning. O(1) under the read lock.
func (s *MemoryStore) Len() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.entries)
}

// Compile-time checks that MemoryStore satisfies the Store, Releaser,
// and Fencer interfaces.
var _ Store = (*MemoryStore)(nil)
var _ Releaser = (*MemoryStore)(nil)
var _ Fencer = (*MemoryStore)(nil)
