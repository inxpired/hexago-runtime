package idempotency

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/inxpired/hexago-runtime/eventbus"
)

// EventKeyFn extracts the dedup key for a delivered event. The
// returned string is the [Store.Mark] key -- typically an entity-id
// plus event-name combination (see [EventNamePlusFn]) or a hash of
// the event payload. Pure NATS-wire-level dedup by message ID is not
// supported by the built-in key helpers; callers that need it must
// implement EventKeyFn directly and stamp the wire-level ID themselves
// (e.g. via a custom eventbus.Handler wrapper that reads NATS msg
// headers before invoking ConsumerWrap).
//
// Returning "" means "no key" -- [ConsumerWrap] passes the event
// through to the wrapped handler unconditionally. This is the
// opt-out-per-event escape hatch for events the operator
// explicitly wants to allow duplicate delivery on.
//
// A key must not start with a NUL byte: that prefix is the client-key
// namespace the HTTP and gRPC transports store under (#5586), which is
// what keeps a client's Idempotency-Key off every consumer key.
// [EventNamePlusFn] keys start with the event name and never do.
type EventKeyFn func(ctx context.Context, e eventbus.DomainEvent) string

// DefaultConsumerLease is the in-flight lease [ConsumerWrap] takes on a
// [TwoPhaseStore] when no [WithInFlightLease] option is given (capped at
// the wrap's ttl when 0 < ttl < 5m). It is the crash-recovery horizon: a
// consumer that dies mid-handler leaves its lease behind, and
// redeliveries are deferred with eventbus.RetryLater until the lease
// expires, after which the next redelivery runs the handler.
//
// It must exceed the longest a handler can legitimately run, or a
// redelivery can re-acquire the key while the first attempt is still
// working and run the handler twice concurrently. The NATS bus bounds
// handler runtime with NATSConfig.HandlerTimeout (default
// eventbus.DefaultHandlerTimeout, 30s — deliberately well below this
// lease); raise the lease with [WithInFlightLease] if you raise that
// timeout towards it.
const DefaultConsumerLease = 5 * time.Minute

// ConsumerOption tunes [ConsumerWrap] and [ConsumerWrapNamed].
type ConsumerOption func(*consumerConfig)

// consumerConfig is the resolved option set shared by every consumer wrap.
type consumerConfig struct {
	lease time.Duration
}

// WithInFlightLease sets the in-flight lease [ConsumerWrap] takes on a
// [TwoPhaseStore] (see [DefaultConsumerLease] for the sizing rule). d <= 0
// keeps the default. It has no effect on stores that do not implement
// TwoPhaseStore.
func WithInFlightLease(d time.Duration) ConsumerOption {
	return func(c *consumerConfig) {
		if d > 0 {
			c.lease = d
		}
	}
}

// ConsumerWrap returns an [eventbus.Handler] that dedupes duplicate
// event deliveries before calling the inner h. Two duplicate classes
// are guarded: an APPLICATION-level re-publish — a publisher retrying
// after an ambiguous failure, an at-least-once producer (the outbox
// relay's crash-before-mark re-drive), or an operator manually
// replaying an event — and BROKER-level redelivery: with
// [eventbus.NATSConfig].JetStream configured the bus binds durable
// consumers with explicit ack, so a nak, an ack-wait expiry (a handler
// that outran its HandlerTimeout and the in-progress heartbeat, #5553)
// or a consumer that crashed before acking
// genuinely redelivers the wire message (#4562). On plain core-NATS
// (no JetStream config) there is no broker redelivery (see
// [eventbus.NATSBus] and #2438).
//
// # Two-phase stores (crash-safe; #5116)
//
// When store implements [TwoPhaseStore] (the built-in [MemoryStore] and
// redisstore.Store both do), the wrap tells an in-flight key from a
// completed one:
//
//   - keyFn returns "" -> pass-through to h (opt-out per event)
//   - Begin finds nothing live -> an in-flight lease is taken and h runs
//   - h returns nil -> the lease is promoted to a completed recording
//     that lives for ttl; later duplicates are skipped (nil)
//   - h returns an error or panics -> the lease is aborted and the
//     error is returned (a panic is re-raised), so the redelivery runs h
//     again at once
//   - Begin finds a completed recording -> h is NOT called; nil
//   - Begin finds another holder's live lease -> h is NOT called; the
//     wrap returns eventbus.RetryLater(remaining lease). The JetStream
//     transport naks it for that long, so the duplicate comes back once
//     the lease ends instead of being acked as done. If the holder
//     crashed, its lease expires and the next redelivery runs h — a
//     crash mid-handler no longer loses the event.
//   - Begin error -> the error is returned WITHOUT calling h (fail
//     closed, see below)
//
// A failure to record completion after h succeeded is ignored: h did
// succeed, so the wrap returns nil and the lease's expiry is the
// fallback (a later redelivery would then run h again —
// at-least-once).
//
// Sizing: the lease is [WithInFlightLease], else [DefaultConsumerLease]
// capped at ttl when 0 < ttl < DefaultConsumerLease. It must exceed the
// handler's longest legitimate run, or a redelivery can re-acquire the
// key and run h concurrently with a still-live first attempt. On
// JetStream every retry-later nak spends one delivery of the consumer's
// MaxDeliver budget; the nak carries the remaining lease, so waiting one
// out costs one or two deliveries whatever AckWait is (#5419).
//
// A retry-later redelivers the message to EVERY handler bound to the
// subject, so each sibling handler must be idempotent on its own — wrap
// each one with [ConsumerWrapNamed] (see below).
//
// # One handler per (store, key)
//
// The dedup key is keyFn's result and carries no handler identity. Two
// handlers on ONE event that share a store and a key function (say a
// read-model projector and a welcome-email sender, both keyed by
// [EventNamePlusFn]) therefore share ONE recording: whichever runs first
// records the key, and the other sees it as already processed (or, over
// a TwoPhaseStore, as in flight) and is silently skipped — it never runs
// for that event (#5429). ConsumerWrap is for a single handler per
// (store, key). With more than one handler on an event, wrap each with
// [ConsumerWrapNamed] and a distinct name; each then keeps its own dedup
// state and runs once per event.
//
// # Legacy stores (Stripe-style mark-before-run)
//
// Stores that do not implement TwoPhaseStore keep the pre-#5116
// behaviour byte-for-byte:
//
//   - First delivery -> store.Mark records the key, h is called
//   - Duplicate within TTL -> h is NOT called; ConsumerWrap returns
//     nil — including for a duplicate of a delivery that is still
//     running or whose consumer crashed (the gap #5116 closes)
//   - h returns nil (success) -> key stays recorded
//   - h returns non-nil error (transient failure) -> key is RELEASED
//     (un-marked) so a redelivery or re-publish re-executes h (#975).
//     Release requires the store to implement [Releaser] (preferring the
//     fenced [Fencer] compare-and-delete, #3989); stores that implement
//     neither burn the key on error.
//   - Store.Mark error -> returns the error WITHOUT calling h.
//
// Failing closed on a store error is the safer side: a phantom
// "yes-I-processed-this" recording is far less recoverable than a
// duplicate dispatch.
//
// Transient-failure fix: #975. Doc corrections: #2438, #3882. JetStream
// redelivery: #4562. Two-phase leases: #5116.
func ConsumerWrap(store Store, keyFn EventKeyFn, ttl time.Duration, h eventbus.Handler, opts ...ConsumerOption) eventbus.Handler {
	if store == nil {
		panic("idempotency.ConsumerWrap: store must not be nil")
	}
	if keyFn == nil {
		panic("idempotency.ConsumerWrap: keyFn must not be nil")
	}
	return wrapConsumer(store, keyFn, ttl, h, "", resolveConsumerOptions(opts))
}

// ConsumerWrapNamed is [ConsumerWrap] with handler identity in the dedup
// key: the store key is name+"\x00"+keyFn(ctx, e). Two handlers on one
// event that share a store and a key function then each run once per
// event, instead of the first suppressing the second (#5429):
//
//	bus.Subscribe("user.registered", idempotency.ConsumerWrapNamed(
//	    "read-model", store, keyFn, 24*time.Hour, projectUser))
//	bus.Subscribe("user.registered", idempotency.ConsumerWrapNamed(
//	    "welcome-email", store, keyFn, 24*time.Hour, sendWelcomeEmail))
//
// Every other behaviour is ConsumerWrap's, including the two-phase
// lease, the eventbus.RetryLater deferral of an in-flight duplicate and
// the [ConsumerOption]s (#5116). An empty keyFn result still passes the
// event through unconditionally; it is never namespaced.
//
// Use it for every handler of an event that has more than one: a
// retry-later nak (or any JetStream redelivery) comes back to EVERY
// handler bound to the subject, and the named keys are what let each
// sibling collapse its own replay.
//
// name must be stable across restarts and deploys (it is part of the
// persisted key) and unique among the handlers that share store. It
// panics when name is empty or contains a NUL byte (the separator), the
// same programming-error class as a nil store or keyFn.
//
// Switching an existing handler from ConsumerWrap to ConsumerWrapNamed
// changes its keys: an event it already processed within the TTL is
// processed once more if it is re-published or redelivered right after
// the switch. ConsumerWrap's own keys are unchanged (no prefix), so
// handlers that stay on it keep deduping across the upgrade.
//
// ConsumerWrapNamed also records name in a process-wide set (#5588).
// name\x00eventKey is the shape a client key scoped to a user or calling
// service called name had before #5586, and the transports
// ([HTTPMiddleware], [UnaryServerInterceptor], [StreamServerInterceptor])
// still check that shape once per fresh key so a request recorded before
// the upgrade dedupes its retry. They skip that check for a principal
// named like a handler built in this process, so such a principal cannot
// learn from a 409 / AlreadyExists that this handler processed an event.
// Build named handlers before the transports take traffic: a principal
// named like a handler wrapped later is checked until then. A handler in
// ANOTHER process that shares the store is not in the set (see
// HTTPMiddleware).
func ConsumerWrapNamed(name string, store Store, keyFn EventKeyFn, ttl time.Duration, h eventbus.Handler, opts ...ConsumerOption) eventbus.Handler {
	if name == "" {
		panic("idempotency.ConsumerWrapNamed: name must not be empty")
	}
	if strings.ContainsRune(name, 0) {
		panic("idempotency.ConsumerWrapNamed: name must not contain a NUL byte")
	}
	if store == nil {
		panic("idempotency.ConsumerWrapNamed: store must not be nil")
	}
	if keyFn == nil {
		panic("idempotency.ConsumerWrapNamed: keyFn must not be nil")
	}
	registerConsumerName(name)
	return wrapConsumer(store, keyFn, ttl, h, name, resolveConsumerOptions(opts))
}

// resolveConsumerOptions applies opts (nil entries skipped) to a zero
// consumerConfig.
func resolveConsumerOptions(opts []ConsumerOption) consumerConfig {
	var cfg consumerConfig
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	return cfg
}

// consumerLease resolves the in-flight lease for a wrap: the explicit
// [WithInFlightLease] value, else [DefaultConsumerLease] capped at ttl
// when 0 < ttl < DefaultConsumerLease (a lease outliving the dedup window
// would be pointless).
func consumerLease(cfg consumerConfig, ttl time.Duration) time.Duration {
	if cfg.lease > 0 {
		return cfg.lease
	}
	if ttl > 0 && ttl < DefaultConsumerLease {
		return ttl
	}
	return DefaultConsumerLease
}

// wrapConsumer is the shared body of the consumer wraps. name, when
// non-empty ([ConsumerWrapNamed]), namespaces the store key as
// name+"\x00"+key so sibling handlers on one subject keep independent
// dedup state (#5429); ConsumerWrap passes "" so its keys stay
// byte-identical to the pre-#5116 shape.
func wrapConsumer(store Store, keyFn EventKeyFn, ttl time.Duration, h eventbus.Handler, name string, cfg consumerConfig) eventbus.Handler {
	lease := consumerLease(cfg, ttl)
	tp, twoPhase := store.(TwoPhaseStore)
	return func(ctx context.Context, e eventbus.DomainEvent) error {
		key := keyFn(ctx, e)
		if key == "" {
			return h(ctx, e)
		}
		if name != "" {
			key = name + "\x00" + key
		}
		if twoPhase {
			return runTwoPhase(ctx, tp, key, lease, ttl, h, e)
		}
		// markKey prefers the fenced Mark/Unmark contract (issue #3989) when
		// the configured store implements it: token is presented back to
		// releaseKey below so a stale/late release can never clobber a
		// different holder's active mark. Stores that only implement the
		// plain Releaser contract fall back to the unfenced pair.
		first, token, err := markKey(ctx, store, key, ttl)
		if err != nil {
			return err
		}
		if !first {
			// Duplicate within TTL -- skip silently. The bus's own
			// log line records the delivery; the dedup decision is
			// internal to this wrap.
			return nil
		}
		// Panic-safe key release (issue #2869) — ConsumerWrap analogue of the
		// gRPC fix. Without this defer, a handler PANIC leaves the key marked
		// for the full TTL; same-key redelivery from the bus gets silently
		// skipped (deduped as already-processed). Re-panic so the bus's own
		// recovery layer (if any) or the goroutine boundary surfaces the panic
		// as a fatal delivery failure rather than absorbing it silently.
		var handlerErr error
		func() {
			defer func() {
				if rec := recover(); rec != nil {
					releaseKey(ctx, store, key, token)
					panic(rec) // re-panic: do not absorb handler panics
				}
			}()
			handlerErr = h(ctx, e)
		}()

		if handlerErr != nil {
			// Transient handler failure -- release the key so the bus can
			// redeliver and h will re-execute. releaseKey prefers the
			// fenced compare-and-delete (issue #3989) when the store
			// supports it, falling back to the plain Releaser blind delete
			// otherwise. Best-effort: ignore release error (key expires at
			// TTL as a fallback).
			releaseKey(ctx, store, key, token)
		}
		return handlerErr
	}
}

// runTwoPhase is the [TwoPhaseStore] path of the consumer wraps (#5116):
// Begin, then run h only on an acquired lease, Complete on success and
// Abort on failure or panic. An in-flight duplicate returns
// eventbus.RetryLater so an acking transport naks it with a delay
// instead of acking it as done.
func runTwoPhase(ctx context.Context, tp TwoPhaseStore, key string, lease, ttl time.Duration, h eventbus.Handler, e eventbus.DomainEvent) error {
	res, err := tp.Begin(ctx, key, lease)
	if err != nil {
		return err // fail closed, like a Mark error
	}
	switch res.State {
	case StateCompleted:
		return nil
	case StateInFlight:
		// The hint is the holder's remaining lease. A store that cannot
		// tell (RetryAfter 0) gets this wrap's lease, its upper bound, so
		// the JetStream nak still waits the lease out in one delivery
		// instead of re-checking every few seconds and spending the
		// MaxDeliver budget (#5419).
		retryAfter := res.RetryAfter
		if retryAfter <= 0 {
			retryAfter = lease
		}
		return eventbus.RetryLater(retryAfter)
	case StateAcquired:
	default:
		return fmt.Errorf("idempotency: unexpected Begin state %s for a consumer key", res.State)
	}
	var handlerErr error
	func() {
		defer func() {
			if rec := recover(); rec != nil {
				_ = tp.Abort(ctx, key, res.Token)
				panic(rec) // re-panic: do not absorb handler panics
			}
		}()
		handlerErr = h(ctx, e)
	}()
	if handlerErr != nil {
		_ = tp.Abort(ctx, key, res.Token)
		return handlerErr
	}
	// h succeeded: record completion. A failure here (ErrLeaseLost after
	// an overlong run, or a store error) is deliberately ignored — the
	// work is done, and the lease's expiry is the fallback.
	_ = tp.Complete(ctx, key, res.Token, nil, ttl)
	return nil
}

// EventNamePlusFn is a convenience [EventKeyFn] builder for the
// common case where the dedup key is "<event-name>:<entity-id>"
// derived directly from a domain field. fieldFn pulls the
// entity-id (or any other dedup-relevant field) from the
// concrete event type.
//
// Use case: a `user.registered` consumer that already considers
// "the same user being registered twice" a duplicate (rather than
// requiring a distinguishing wire-level ID). This is domain-level
// dedup, not broker-level dedup — on core NATS the shipped NATSBus never
// redelivers a wire message on its own (JetStream durables DO redeliver on
// nak / AckWait expiry, up to MaxDeliver; [ConsumerWrap]'s two-phase path
// skips a completed duplicate and defers an in-flight one); this key
// shape instead catches the case where an upstream re-publishes the
// SAME domain event (application retry, operator replay).
//
// The field must identify the event OCCURRENCE, not just the entity
// (#5146). An entity id alone suits an event that happens once per
// entity (user.registered); for one that recurs (book.updated) it makes
// every later update of the same entity a duplicate for the whole ttl,
// and genuine updates are dropped. Return a version, an updated-at
// timestamp, or an event id the producer stamps into the payload. The
// outbox's Record.ID cannot serve: it reaches the wire only as the
// Nats-Msg-Id header and never reaches the handler.
//
// For pure NATS-wire-level dedup (where the key is the NATS
// message ID / NID), implement [EventKeyFn] directly; the bus
// does not stamp any wire-level ID into the context automatically,
// so the caller must read it from the raw NATS message at a lower
// layer before ConsumerWrap is reached.
func EventNamePlusFn(fieldFn func(e eventbus.DomainEvent) string) EventKeyFn {
	return func(_ context.Context, e eventbus.DomainEvent) string {
		field := fieldFn(e)
		if field == "" {
			return ""
		}
		return e.EventName() + ":" + field
	}
}
