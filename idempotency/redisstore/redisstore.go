package redisstore

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/inxpired/hexago-runtime/idempotency"
)

// defaultKeyPrefix is the namespace prepended to every key. Chosen
// to be short (Redis keys cost network bytes per command) and
// distinctive enough that operators eyeballing their Redis
// keyspace can identify Hexago idempotency entries at a glance.
const defaultKeyPrefix = "idem:"

// Store is the Redis-backed [idempotency.Store] implementation.
//
// Mark uses the canonical "atomic dedup" Redis idiom: SET key 1 NX
// with a TTL — sets the key only if it does NOT exist. Returns
// firstTime=true on success (key was new), firstTime=false when SET
// returned nil (key already existed within TTL).
//
// The TTL is expressed as EX (whole seconds) or PX (milliseconds)
// depending on the value — see [Store.Mark] for the exact heuristic
// (go-redis v9 chooses PX for sub-second or non-whole-second values).
//
// Concurrent-safe by Redis-server-side serialization; no
// client-side locking needed. A pool of clients sharing one Redis
// instance all observe the same keyspace.
//
// The zero value is not usable — call [New].
type Store struct {
	client    redis.UniversalClient
	keyPrefix string
}

// Option configures a [Store] via [New]'s variadic argument list.
type Option func(*Store)

// WithKeyPrefix overrides the default "idem:" namespace. Useful in
// multi-tenant deployments where one Redis instance serves multiple
// Hexago apps and a tenant-or-app-specific prefix avoids collisions
// — e.g. `WithKeyPrefix("tenant42:idem:")`.
//
// The prefix is prepended verbatim to every key; callers control
// whether to include a trailing separator.
func WithKeyPrefix(prefix string) Option {
	return func(s *Store) {
		s.keyPrefix = prefix
	}
}

// New constructs a Redis-backed [Store]. The client is the standard
// [github.com/redis/go-redis/v9] [redis.UniversalClient] — accepts
// single-node `*redis.Client`, sentinel `*redis.SentinelClient`,
// and cluster `*redis.ClusterClient` interchangeably.
//
// New panics if client is nil. A nil client defers the failure to the
// first Mark or Unmark call (a nil-interface method call), producing an
// opaque runtime panic with no diagnostic information. Failing at
// construction time — where the caller has the full stack — is the
// fail-fast convention in this codebase and is far easier to diagnose
// than a nil-deref panic buried inside HTTP middleware or an eventbus
// consumer. Call sites that build the client from config should check
// for errors from [redis.NewClient] / [redis.NewSentinelClient] /
// [redis.NewClusterClient] before calling New.
//
// Default key prefix is "idem:"; override with [WithKeyPrefix].
func New(client redis.UniversalClient, opts ...Option) *Store {
	if client == nil {
		panic("redisstore.New: client must not be nil")
	}
	s := &Store{
		client:    client,
		keyPrefix: defaultKeyPrefix,
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// Mark satisfies [idempotency.Store.Mark]. Returns firstTime=true on
// first call (or after expiry); firstTime=false on duplicate within
// TTL.
//
// Behavior:
//
//   - ctx cancelled on entry: returns ctx.Err() WITHOUT contacting
//     Redis. This is the cheap-fail-fast path for long-cancelled
//     contexts.
//   - ttl > 0: the go-redis v9 SetNX selects the Redis TTL command
//     via its internal usePrecise heuristic: if the duration is less
//     than one second OR not a whole-second multiple, it emits
//     `SET <prefix><key> 1 NX PX <ttl-milliseconds>` (millisecond
//     precision); otherwise it emits `SET <prefix><key> 1 NX EX
//     <ttl-seconds>`. Concretely: a 500ms TTL produces a 500ms key
//     (not rounded up to 1s); a 1.5s TTL produces a 1500ms PX key;
//     a 2s TTL produces a 2s EX key.
//   - ttl == 0: emits `SET <prefix><key> 1 NX` — no expiry. The
//     key persists for the lifetime of the Redis instance (or
//     until manually `DEL`'d). Use only for permanent
//     bootstrap-style markers.
//   - ttl < 0: treated as 0 (matches MemoryStore's documented
//     behavior).
//   - Redis-side error: surfaced verbatim. Callers (HTTP middleware,
//     eventbus wrap) treat any error as "fail closed" — refuse to
//     dispatch on store error rather than risk a phantom recording.
func (s *Store) Mark(ctx context.Context, key string, ttl time.Duration) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}

	fullKey := s.keyPrefix + key

	// Compute expiry. Redis SET with EX takes integer seconds; 0
	// (or negative) means "no expiry" — we pass time.Duration(0)
	// to go-redis SetNX which it serializes as `SET ... NX` with
	// no EX argument.
	expiry := max(ttl, 0)

	// SetNX returns:
	//   ok=true,  err=nil  → key was set (first time within TTL)
	//   ok=false, err=nil  → key already existed (duplicate)
	//   ok=*,     err!=nil → Redis-side error; surface as fail-closed
	ok, err := s.client.SetNX(ctx, fullKey, 1, expiry).Result()
	if err != nil {
		// redis.Nil shouldn't surface from SetNX (the bool covers
		// the not-set case), but guard defensively in case of
		// future client semantics.
		if errors.Is(err, redis.Nil) {
			return false, nil
		}
		return false, err
	}
	return ok, nil
}

// newFenceToken returns a random opaque token for [idempotency.Fencer]'s
// ownership contract: 128 bits of crypto/rand entropy, hex-encoded.
// Collision probability across concurrent MarkFenced calls -- even across
// multiple replicas sharing one Redis instance -- is astronomically low.
func newFenceToken() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// MarkFenced satisfies [idempotency.Fencer.MarkFenced]. Identical
// check-and-set semantics to [Store.Mark] (same SET NX + TTL idiom), but
// stores a freshly-generated fencing token as the key's VALUE (instead of
// the literal "1" plain Mark stores) and returns it so the caller can
// present it back to [Store.UnmarkFenced].
func (s *Store) MarkFenced(ctx context.Context, key string, ttl time.Duration) (bool, string, error) {
	if err := ctx.Err(); err != nil {
		return false, "", err
	}
	token, err := newFenceToken()
	if err != nil {
		return false, "", err
	}

	fullKey := s.keyPrefix + key
	expiry := max(ttl, 0)

	ok, err := s.client.SetNX(ctx, fullKey, token, expiry).Result()
	if err != nil {
		if errors.Is(err, redis.Nil) {
			return false, "", nil
		}
		return false, "", err
	}
	if !ok {
		return false, "", nil
	}
	return true, token, nil
}

// unmarkFencedScript is the Redis Lua compare-and-delete: it deletes
// KEYS[1] only if its current value still equals ARGV[1] (the caller's
// token). Running the GET+DEL pair inside a single EVAL makes the
// check-then-act atomic server-side -- the same guarantee a client-side
// GET followed by a separate DEL could not provide (a concurrent
// MarkFenced could re-write the key between the two round trips).
const unmarkFencedScript = `
if redis.call("get", KEYS[1]) == ARGV[1] then
	return redis.call("del", KEYS[1])
else
	return 0
end
`

// UnmarkFenced satisfies [idempotency.Fencer.UnmarkFenced]. Releases the
// Redis key ONLY IF its current value still equals token (compare-and-
// delete via [unmarkFencedScript]) -- a stale token (a superseded holder,
// or a holder whose entry has since been replaced by a fresh MarkFenced
// call) leaves the current recording untouched. An empty token is
// rejected before touching Redis: it can never accidentally release an
// entry written by the unfenced [Store.Mark] (whose value is the literal
// "1", never empty).
//
// Like [Store.Unmark], UnmarkFenced does NOT check ctx.Err() on entry and
// runs the EVAL on a detached background context with a bounded timeout,
// so a caller ctx cancelled by the same transient failure that triggers
// the release (5xx defer, deadline, disconnect) never prevents it --
// see [Store.Unmark]'s docs for the full rationale (#1984).
func (s *Store) UnmarkFenced(_ context.Context, key, token string) error {
	if token == "" {
		return nil
	}
	delCtx, cancel := context.WithTimeout(context.Background(), unmarkTimeout)
	defer cancel()
	return s.client.Eval(delCtx, unmarkFencedScript, []string{s.keyPrefix + key}, token).Err()
}

// unmarkTimeout is the maximum time Unmark will wait for the Redis DEL
// to complete when using the detached background context. Five seconds
// is generous for a single-key DEL on any reasonable Redis instance;
// long enough to survive a brief Redis blip, short enough to not block
// caller goroutines indefinitely.
const unmarkTimeout = 5 * time.Second

// Unmark satisfies [idempotency.Releaser.Unmark]. Removes the Redis
// key so a subsequent [Mark] call returns firstTime=true again.
// Used by [idempotency.HTTPMiddleware] and [idempotency.ConsumerWrap]
// after a transient 5xx handler failure -- the idempotency key is
// released so the client can retry the same key within the TTL and
// the handler will re-execute.
//
// Unmark is a no-op (not an error) if the key is absent or already
// expired -- Redis DEL on a non-existent key returns 0, which is
// not surfaced as an error.
//
// Unmark is a BLIND delete -- it does not check ownership, so a stale or
// late call can clobber an active recording written by a different
// holder (issue #3989). Callers that hold a token from [Store.MarkFenced]
// should call [Store.UnmarkFenced] instead, which only releases the key
// when the token still matches the current holder. Unmark is retained
// unchanged for callers using the plain (unfenced) [idempotency.Store] /
// [idempotency.Releaser] contract.
//
// Critically, Unmark does NOT check ctx.Err() on entry. The transient-
// failure release path frequently supplies an already-cancelled ctx
// (e.g. when the handler failure IS a deadline/cancel). Checking
// ctx.Err() would silently skip the DEL in exactly the scenarios where
// releasing the key matters most, leaving the key marked for the full
// TTL and causing the client's same-key retry to receive a spurious 409
// / codes.AlreadyExists instead of re-executing the handler.
//
// The DEL runs on a detached background context with a bounded timeout
// so that a cancelled caller context never prevents the release.
func (s *Store) Unmark(_ context.Context, key string) error {
	// Detach from the caller's (possibly-cancelled) ctx by building a
	// fresh background context with a bounded timeout. The caller's
	// ctx values are not needed for a Redis DEL, and its cancellation
	// signal must be ignored — the whole point of this method is to
	// release the key even when the handler ctx is already Done.
	delCtx, cancel := context.WithTimeout(context.Background(), unmarkTimeout)
	defer cancel()
	// DEL returns the count of deleted keys (0 or 1). 0 means the
	// key was absent/expired -- that is a successful no-op for us.
	return s.client.Del(delCtx, s.keyPrefix+key).Err()
}

// Two-phase value encoding (#5116). An in-flight lease is stored as
// "L:"+token and a completed recording as "C:"+result. Any other value —
// the legacy "1" written by [Store.Mark] or the raw 32-hex token written
// by [Store.MarkFenced] — reads as completed with no payload, so old and
// new replicas interoperate during a rolling deploy; and because every
// two-phase write is a plain string key, a legacy SET NX against it
// still returns "already exists".
//
// beginScript is [Store.Begin] as one atomic EVAL. ARGV[1] is the fresh
// token, ARGV[2] the lease in milliseconds (0 = no expiry). Returns
// {1} acquired, {2, pttl} in-flight, {3, payload} completed.
const beginScript = `
local v = redis.call("GET", KEYS[1])
if not v then
	if tonumber(ARGV[2]) > 0 then
		redis.call("SET", KEYS[1], "L:" .. ARGV[1], "PX", ARGV[2])
	else
		redis.call("SET", KEYS[1], "L:" .. ARGV[1])
	end
	return {1}
end
local tag = string.sub(v, 1, 2)
if tag == "L:" then
	return {2, redis.call("PTTL", KEYS[1])}
end
if tag == "C:" then
	return {3, string.sub(v, 3)}
end
return {3, ""}
`

// completeScript is [Store.Complete]: a compare-and-set that promotes
// the caller's lease (ARGV[1] = token), or an absent key, to a completed
// recording holding ARGV[2] for ARGV[3] milliseconds (0 = no expiry).
// Returns 1 on success, 0 when the caller no longer owns the key.
const completeScript = `
local v = redis.call("GET", KEYS[1])
if v == false or v == ("L:" .. ARGV[1]) then
	if tonumber(ARGV[3]) > 0 then
		redis.call("SET", KEYS[1], "C:" .. ARGV[2], "PX", ARGV[3])
	else
		redis.call("SET", KEYS[1], "C:" .. ARGV[2])
	end
	return 1
end
return 0
`

// abortScript is [Store.Abort]: delete KEYS[1] only while it still holds
// the caller's lease.
const abortScript = `
if redis.call("GET", KEYS[1]) == ("L:" .. ARGV[1]) then
	return redis.call("DEL", KEYS[1])
end
return 0
`

// pxMillis converts a TTL/lease to the PX argument the scripts take:
// 0 for "no expiry" (d <= 0), and never 0 for a positive sub-millisecond
// duration.
func pxMillis(d time.Duration) int64 {
	if d <= 0 {
		return 0
	}
	return max(d.Milliseconds(), 1)
}

// Begin satisfies [idempotency.TwoPhaseStore.Begin] with one atomic EVAL
// ([beginScript]). A ctx that is already Done returns ctx.Err() without
// contacting Redis.
func (s *Store) Begin(ctx context.Context, key string, lease time.Duration) (idempotency.BeginResult, error) {
	if err := ctx.Err(); err != nil {
		return idempotency.BeginResult{}, err
	}
	token, err := newFenceToken()
	if err != nil {
		return idempotency.BeginResult{}, err
	}
	raw, err := s.client.Eval(ctx, beginScript, []string{s.keyPrefix + key}, token, pxMillis(lease)).Slice()
	if err != nil {
		return idempotency.BeginResult{}, err
	}
	if len(raw) == 0 {
		return idempotency.BeginResult{}, fmt.Errorf("redisstore: Begin: empty script reply")
	}
	state, ok := raw[0].(int64)
	if !ok {
		return idempotency.BeginResult{}, fmt.Errorf("redisstore: Begin: unexpected script reply %T", raw[0])
	}
	switch state {
	case 1:
		return idempotency.BeginResult{State: idempotency.StateAcquired, Token: token}, nil
	case 2:
		var retryAfter time.Duration
		if len(raw) > 1 {
			if ms, isInt := raw[1].(int64); isInt && ms > 0 {
				retryAfter = time.Duration(ms) * time.Millisecond
			}
		}
		return idempotency.BeginResult{State: idempotency.StateInFlight, RetryAfter: retryAfter}, nil
	case 3:
		var result []byte
		if len(raw) > 1 {
			if payload, isStr := raw[1].(string); isStr && payload != "" {
				result = []byte(payload)
			}
		}
		return idempotency.BeginResult{State: idempotency.StateCompleted, Result: result}, nil
	default:
		return idempotency.BeginResult{}, fmt.Errorf("redisstore: Begin: unexpected script state %d", state)
	}
}

// Complete satisfies [idempotency.TwoPhaseStore.Complete] with an atomic
// compare-and-set ([completeScript]). Like [Store.UnmarkFenced] it runs
// on a detached context bounded by the unmark timeout, so a cancelled
// caller ctx never prevents recording a finished run (#1984). Returns
// [idempotency.ErrLeaseLost] when the caller no longer owns the key.
func (s *Store) Complete(_ context.Context, key, token string, result []byte, ttl time.Duration) error {
	cctx, cancel := context.WithTimeout(context.Background(), unmarkTimeout)
	defer cancel()
	n, err := s.client.Eval(cctx, completeScript, []string{s.keyPrefix + key}, token, string(result), pxMillis(ttl)).Int64()
	if err != nil {
		return err
	}
	if n == 0 {
		return idempotency.ErrLeaseLost
	}
	return nil
}

// Abort satisfies [idempotency.TwoPhaseStore.Abort] with an atomic
// compare-and-delete ([abortScript]) on a detached, bounded context. An
// empty token is a no-op that never touches Redis.
func (s *Store) Abort(_ context.Context, key, token string) error {
	if token == "" {
		return nil
	}
	actx, cancel := context.WithTimeout(context.Background(), unmarkTimeout)
	defer cancel()
	return s.client.Eval(actx, abortScript, []string{s.keyPrefix + key}, token).Err()
}

// Compile-time checks that *Store satisfies [idempotency.Store],
// [idempotency.Releaser], [idempotency.Fencer] and
// [idempotency.TwoPhaseStore].
var _ idempotency.Store = (*Store)(nil)
var _ idempotency.Releaser = (*Store)(nil)
var _ idempotency.Fencer = (*Store)(nil)
var _ idempotency.TwoPhaseStore = (*Store)(nil)
