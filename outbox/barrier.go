package outbox

import (
	"context"
	"errors"
	"sync"
)

// ErrBarrierTimeout is returned by [Barrier.Wait] when ctx is done — either
// the caller's own cancellation or a bounded `sync`-awaits deadline — before
// a matching [Barrier.Resolve] arrived. It wraps ctx.Err() so callers can
// still distinguish cancellation from deadline expiry with
// [errors.Is](err, context.Canceled) / [errors.Is](err, context.DeadlineExceeded),
// while a bare `errors.Is(err, ErrBarrierTimeout)` check identifies "the
// Barrier gave up waiting" independent of which ctx signal caused it — the
// shape the generated `sync`-mode action body uses to decide
// "run the revert path."
var ErrBarrierTimeout = errors.New("outbox: barrier wait timed out")

// Outcome is the terminal result of an awaited two-phase action, delivered
// to a [Barrier.Wait] caller by the awaits outcome handler's
// [Barrier.Resolve] call. It mirrors the two peer announcements the
// generated outcome handler already routes on (`<awaits.on>Settled` /
// `<awaits.on>Failed`):
// Settled true means the peer announced success; Settled false means the
// peer announced Failed, and Reason carries the peer's declared
// failure_reason field when the action opted into one (empty otherwise).
type Outcome struct {
	// Settled is true when the peer's Settled event resolved the wait,
	// false when its Failed event did.
	Settled bool
	// Reason is the peer-declared failure reason on a Failed outcome.
	// Always empty when Settled is true.
	Reason string
}

// Barrier is the in-process correlation primitive that lets a request-side
// caller block on an outcome the SAME process's awaits outcome handler will
// resolve — the mechanism behind `awaits.mode: sync` (#4563). A caller
// registers interest in a key (the awaiting record's id) via [Barrier.Wait]
// right after its pending-flip transaction commits; the outcome handler,
// dispatched later by an inbound `<on>Settled`/`<on>Failed` event, calls
// [Barrier.Resolve] with the same key to unblock it.
//
// # Single-process correctness
//
// Barrier holds its waiters in an in-memory map — it correlates within ONE
// process only. That is exactly right for a monolith, or for a
// microservice deployment's SOURCE service running a single replica (the
// service that both fires the awaits action and hosts its own outcome
// handler). It is NOT a distributed correlation primitive.
//
// # Multi-replica caveat
//
// If the source service runs N replicas behind a queue-group subscription,
// the inbound Settled/Failed announcement may land on replica B's handler
// while the waiter sits on replica A's Barrier — A's Wait times out even
// though the peer genuinely settled. The documented mitigation: wire
// the `sync`-mode outcome subscription with plain BROADCAST Subscribe
// instead of QueueSubscribe, so every replica's handler runs and the one
// actually holding the waiter (if any) resolves it; replicas without a
// matching waiter simply no-op (see [Barrier.Resolve]'s doc). The outcome
// handler is already idempotent (redelivery-safe), so broadcast delivery
// changes nothing about correctness beyond fixing the replica-affinity gap.
// A timeout on a replica that never saw the announcement still degrades
// safely: the `sync` action's timeout-revert path runs, and the shipped
// posted-marker reconcile
// prevents that revert from racing a late, genuine settle into a double-
// post or a false stranding. Wiring the broadcast subscribe correctly under
// `sync` mode is the codegen's responsibility, not this type's —
// Barrier itself has no opinion on how Resolve gets called, only that it is
// safe to call redundantly or with no matching waiter.
//
// # Zero value
//
// The zero Barrier is not ready to use — construct with [NewBarrier].
type Barrier struct {
	mu      sync.Mutex
	waiters map[string][]chan Outcome
}

// NewBarrier constructs an empty [Barrier] ready for concurrent use.
func NewBarrier() *Barrier {
	return &Barrier{waiters: make(map[string][]chan Outcome)}
}

// Wait blocks until [Barrier.Resolve] is called for key, ctx is cancelled,
// or ctx's deadline expires — whichever happens first. On a successful
// Resolve it returns the delivered [Outcome] and a nil error. On ctx
// cancellation/expiry it returns the zero Outcome and an error that wraps
// both ctx.Err() and [ErrBarrierTimeout] (checkable via errors.Is against
// either).
//
// Wait supports multiple concurrent callers on the SAME key — every one of
// them receives the same Outcome when Resolve fires (a fan-out, not a
// single-consumer channel), so a caller need not assume it is the only
// registrant for the key it chose.
//
// Distinct keys are fully independent: a Wait on one key never blocks on,
// or is affected by, a Resolve/Wait on another.
func (b *Barrier) Wait(ctx context.Context, key string) (Outcome, error) {
	ch := make(chan Outcome, 1)
	b.mu.Lock()
	b.waiters[key] = append(b.waiters[key], ch)
	b.mu.Unlock()

	select {
	case outcome := <-ch:
		return outcome, nil
	case <-ctx.Done():
		b.removeWaiter(key, ch)
		return Outcome{}, errors.Join(ctx.Err(), ErrBarrierTimeout)
	}
}

// removeWaiter drops ch from key's waiter list after a timed-out Wait, so
// an abandoned channel does not leak in the map forever and a later
// Resolve for the same key does not attempt to deliver into it. It is a
// no-op if ch is not present (already delivered-to and removed by a
// concurrent Resolve — see the race note in Resolve's doc).
func (b *Barrier) removeWaiter(key string, ch chan Outcome) {
	b.mu.Lock()
	defer b.mu.Unlock()
	chans := b.waiters[key]
	for i, c := range chans {
		if c == ch {
			chans = append(chans[:i], chans[i+1:]...)
			break
		}
	}
	if len(chans) == 0 {
		delete(b.waiters, key)
	} else {
		b.waiters[key] = chans
	}
}

// Resolve delivers outcome to every current [Barrier.Wait] caller
// registered on key, then clears key's registration. This is the call the
// generated awaits outcome handler makes alongside its existing
// Settle/Revert routing, once per inbound Settled/Failed event.
//
// A Resolve for a key with no registered waiter — no caller ever Waited on
// it, every waiter already timed out, or (under the broadcast-subscribe
// multi-replica wiring, see [Barrier]'s doc) this replica never held the
// waiter to begin with — is a documented no-op, never an error and never a
// panic. Double-resolving the same key is likewise safe and idempotent:
// the second call finds no registered waiters (the first call cleared
// them) and no-ops.
//
// Resolve never blocks: each waiter channel is buffered (capacity 1), so
// delivery is a non-blocking send even if the goroutine that called Wait
// has not yet reached its receive.
func (b *Barrier) Resolve(key string, outcome Outcome) {
	b.mu.Lock()
	chans := b.waiters[key]
	delete(b.waiters, key)
	b.mu.Unlock()

	for _, ch := range chans {
		ch <- outcome
	}
}
