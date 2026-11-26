// Package redisstore is the Redis-backed [idempotency.Store]
// implementation for multi-replica Hexago deployments.
//
// The default in-process [idempotency.MemoryStore] is replica-local
// — two pods receiving the same `Idempotency-Key` would each see
// firstTime=true and both invoke the handler. This package solves
// that by recording keys in a shared Redis instance, where Redis's
// server-side serialization guarantees exactly one Mark on a given
// key returns firstTime=true regardless of which client / replica
// observed it first.
//
// # Wiring
//
// Operators construct a `*redis.Client` (or any client implementing
// [redis.UniversalClient] — single-node, sentinel, or cluster) and
// pass it to [New]. The returned [*Store] satisfies the
// [idempotency.Store] interface so it drops into the same HTTP
// middleware and eventbus consumer wraps as MemoryStore:
//
//	import (
//	    "github.com/redis/go-redis/v9"
//	    "github.com/inxpired/hexago-runtime/idempotency"
//	    "github.com/inxpired/hexago-runtime/idempotency/redisstore"
//	)
//
//	rdb := redis.NewClient(&redis.Options{Addr: "redis:6379"})
//	store := redisstore.New(rdb)
//
//	// HTTP middleware:
//	mux.Handle("/checkout", idempotency.HTTPMiddleware(store, time.Hour)(checkoutHandler))
//
//	// Eventbus consumer wraps. Two handlers on one event share the store
//	// and the key function, so each is wrapped with ConsumerWrapNamed
//	// and a distinct name: plain ConsumerWrap keys carry no handler
//	// identity, and the first sibling to run would suppress the other
//	// (#5429). A single handler can use ConsumerWrap.
//	keyFn := idempotency.EventNamePlusFn(func(e eventbus.DomainEvent) string {
//	    return e.(domain.UserRegistered).UserID
//	})
//	sub.Subscribe("user.registered", idempotency.ConsumerWrapNamed(
//	    "read-model", store, keyFn, 24*time.Hour, projectUser))
//	sub.Subscribe("user.registered", idempotency.ConsumerWrapNamed(
//	    "welcome-email", store, keyFn, 24*time.Hour, sendWelcomeEmail))
//
// # Design
//
// [Store.Mark] uses the canonical "atomic dedup" Redis idiom:
//
//	SET <prefix><key> 1 NX EX <ttl-seconds>
//
// `NX` means "only set if Not eXists" — Redis returns nil (nothing
// set) when the key already exists, otherwise OK. This is a single
// round-trip, server-side-atomic operation; no client lock or
// Lua script is required.
//
// # Two-phase leases (#5116)
//
// [Store] also implements [idempotency.TwoPhaseStore], which
// idempotency.ConsumerWrap prefers so a duplicate delivery can tell an
// in-flight key from a completed one. Each method is one atomic Lua EVAL
// on a single key (cluster-safe):
//
//	Begin:    absent  -> SET <key> "L:"<token> [PX <lease-ms>]  (acquired)
//	          "L:..." -> PTTL                                    (in-flight)
//	          "C:..." -> payload                                 (completed)
//	          other   -> legacy "1" / raw token = completed, no payload
//	Complete: GET is absent or "L:"<token> -> SET "C:"<result> [PX <ttl-ms>]
//	          otherwise idempotency.ErrLeaseLost
//	Abort:    DEL only while GET == "L:"<token>
//
// Complete and Abort run on a detached, bounded context like
// [Store.Unmark]. Rolling deploys are safe in both directions: an old
// replica's SET NX treats an "L:"/"C:" value as already marked, and a new
// replica reads an old "1"/token value as completed.
//
// # Sub-package layout
//
// The Redis dependency lives in this sub-package so that projects
// using only the in-process MemoryStore don't pull `github.com/redis/go-redis/v9`
// into their dependency tree. Importing
// `github.com/inxpired/hexago-runtime/idempotency` alone is
// Redis-free; operators that want Redis import this sub-package
// explicitly.
package redisstore
