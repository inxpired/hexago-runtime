package outbox

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Unparker is the OPTIONAL operator surface of a [Store] that can park
// records (#5593). Delivery is unchanged — a failing event keeps retrying
// by default and nothing is ever dropped — but a store configured with
// [WithStoreParkAfter] / [WithParkAfter] stops serving a record once its
// Attempts reaches the threshold, and until now the only way to see or
// undo that was SQL. The built-in stores (MemStore, SQLiteStore,
// MySQLStore, PostgresStore, MongoStore) implement it; the [Relay] uses it
// to report the parked-row gauge ([WithParkedObserver]) and [Relay.Health].
//
// It is a SEPARATE interface, checked by type assertion, so a project's own
// [Store] implementation keeps compiling and running without it: the relay
// then reports the parked count as unsupported.
//
//	if u, ok := store.(outbox.Unparker); ok {
//		_ = u.Unpark(ctx, []string{"01J..."})
//	}
type Unparker interface {
	// Unpark returns the PARKED records with these ids to service: it
	// resets their Attempts to 0 and makes them claimable on the next
	// drain. Ids that do not exist, are not parked (including a record
	// currently leased by a relay, whatever park threshold that relay
	// used) or are already delivered are ignored,
	// so Unpark is idempotent; no ids is a no-op. With parking disabled
	// (the default) nothing is ever parked and Unpark does nothing.
	Unpark(ctx context.Context, ids []string) error
	// ParkedCount reports how many records are parked right now: those
	// whose Attempts has reached the store's park threshold (0 when
	// parking is disabled). A store that cannot count (see
	// [MongoCollectionCounter]) returns [ErrParkedCountUnsupported].
	ParkedCount(ctx context.Context) (int, error)
}

// ErrParkedCountUnsupported is returned by [Unparker.ParkedCount] when the
// store's backing seam cannot count rows. The relay treats it like a store
// without [Unparker]: the gauge and [Health.Parked] stay unreported.
var ErrParkedCountUnsupported = errors.New("outbox: parked-row count is not supported by this store")

// DefaultWarnAfterAttempts is the attempt count at which the relay logs a
// warning that a record keeps failing (#5593; see [WithWarnAfterAttempts]).
const DefaultWarnAfterAttempts = 10

// DefaultParkedRefresh is how often [Relay.Run] re-counts the parked rows
// for the gauge and [Relay.Health] (see [WithParkedRefresh]): a COUNT
// query per poll tick would be needless load on a table that is empty
// nearly all of the time.
const DefaultParkedRefresh = 30 * time.Second

// warnKeepsFailingMsg is the log message of the threshold-crossing warning.
const warnKeepsFailingMsg = "outbox relay: record keeps failing and is still being retried"

// WithWarnAfterAttempts sets the attempt count at which the relay logs ONE
// warning for a record that keeps failing (#5593; default
// [DefaultWarnAfterAttempts]). The warning fires when the record's failed
// attempts reach n — once per crossing, not on every retry; a record that
// is [Unparker.Unpark]ed and fails again crosses afresh. n <= 0 disables
// it. Delivery is unaffected: the record keeps retrying either way.
func WithWarnAfterAttempts(n int) Option {
	return func(r *Relay) { r.warnAfter = max(n, 0) }
}

// WithParkedObserver registers fn to receive the parked-row count each time
// [Relay.Run] refreshes it (every [DefaultParkedRefresh], see
// [WithParkedRefresh]) — the hook for a parked-rows gauge in whatever
// metrics library the project uses. fn runs on a goroutine of its own, off
// the poll loop (a slow COUNT never delays delivery), and never concurrently
// with itself. The count is only taken while an observer is registered, and
// is never called when the store does not implement [Unparker] or cannot
// count. A nil fn is ignored.
func WithParkedObserver(fn func(parked int)) Option {
	return func(r *Relay) {
		if fn != nil {
			r.parkedObserver = fn
		}
	}
}

// WithParkedRefresh sets how often the parked-row count is re-queried
// (default [DefaultParkedRefresh]). d <= 0 is ignored.
func WithParkedRefresh(d time.Duration) Option {
	return func(r *Relay) {
		if d > 0 {
			r.parkedRefresh = d
		}
	}
}

// WithParkedUnhealthy makes [Relay.HealthCheck] fail while at least n
// records are parked (n <= 0, the default, never fails on parked rows). It
// is opt-in because a parked row is a stuck EVENT, not a sick pod:
// failing /readyz would pull a healthy instance from traffic.
func WithParkedUnhealthy(n int) Option {
	return func(r *Relay) { r.parkedUnhealthy = max(n, 0) }
}

// Health is the relay's operator-facing detail.
type Health struct {
	// ParkedSupported reports whether the store can count parked rows
	// (implements [Unparker] and its seam can count). When false, Parked
	// is 0 and means "unknown", not "none".
	ParkedSupported bool
	// Parked is the number of records parked right now. It is 0 and
	// unknown, not "none", when ParkedErr is set.
	Parked int
	// ParkedErr is set when the store CAN count but this count failed (a
	// transient database error): ParkedSupported stays true so a caller
	// can tell a failed count from a store that never counts.
	ParkedErr error
}

// warnIfCrossing logs the one-per-crossing warning of [WithWarnAfterAttempts]
// when attempts (the record's attempt count after this failure or deferral)
// has just reached the threshold. Attempts rises by one per requeue, so ==
// fires on the requeue that reaches the threshold and never again for the
// record; an [Unparker.Unpark] that resets it re-arms the warning.
func (r *Relay) warnIfCrossing(ctx context.Context, rec Record, attempts int, delay time.Duration, err error) {
	if r.warnAfter <= 0 || attempts != r.warnAfter {
		return
	}
	r.logger.WarnContext(ctx, warnKeepsFailingMsg,
		"id", rec.ID,
		"subject", rec.Subject,
		"attempts", attempts,
		"retry_after", delay,
		"err", err,
	)
}

// parkedCountTimeout bounds one gauge COUNT: the refresh interval, but never
// more than [DefaultParkedRefresh], so a slow store cannot hold the loop.
func (r *Relay) parkedCountTimeout() time.Duration {
	return min(r.parkedRefresh, DefaultParkedRefresh)
}

// refreshParked re-counts the parked rows and reports them to the observer,
// at most once per refresh interval, under [Relay.parkedCountTimeout]. The
// count exists only to feed the observer, so without one it costs nothing.
// A store without [Unparker] (or whose count is unsupported) leaves the
// relay reporting nothing.
func (r *Relay) refreshParked(ctx context.Context) {
	if r.parkedObserver == nil {
		return
	}
	u, ok := r.store.(Unparker)
	if !ok {
		return
	}
	now := r.now()
	if r.parkedChecked && now.Sub(r.parkedAt) < r.parkedRefresh {
		return
	}
	r.parkedChecked, r.parkedAt = true, now
	cctx, cancel := context.WithTimeout(ctx, r.parkedCountTimeout())
	defer cancel()
	n, err := u.ParkedCount(cctx)
	if err != nil {
		r.logger.DebugContext(ctx, "outbox relay: parked-row count unavailable", "err", err)
		return
	}
	r.parkedObserver(n)
}

// startParkedRefresh runs [Relay.refreshParked] off the poll loop: a hanging
// COUNT must never delay delivery. At most one refresh is in flight; a tick
// that finds one running skips. [Relay.Run] waits for it on return (bounded
// by the count timeout and by its own ctx).
func (r *Relay) startParkedRefresh(ctx context.Context) {
	if r.parkedObserver == nil || !r.parkedInFlight.CompareAndSwap(false, true) {
		return
	}
	r.parkedWG.Go(func() {
		defer r.parkedInFlight.Store(false)
		r.refreshParked(ctx)
	})
}

// Health counts the parked rows now and returns the relay's detail. It
// queries the store on every call; the periodic gauge uses the rate-limited
// path instead.
func (r *Relay) Health(ctx context.Context) Health {
	u, ok := r.store.(Unparker)
	if !ok {
		return Health{}
	}
	n, err := u.ParkedCount(ctx)
	if errors.Is(err, ErrParkedCountUnsupported) {
		return Health{}
	}
	if err != nil {
		return Health{ParkedSupported: true, ParkedErr: err}
	}
	return Health{ParkedSupported: true, Parked: n}
}

// RelayCheck is a readiness probe over a [Relay]: it satisfies
// healthz.Check (Name + Probe) structurally, so
// `readyz.Register(relay.HealthCheck())` works without this package
// importing healthz.
type RelayCheck struct{ r *Relay }

// HealthCheck returns the relay's readiness probe. Probe fails when the
// parked count cannot be read for a reason other than being unsupported,
// and — only with [WithParkedUnhealthy] — while that many records are
// parked. Parked rows alone do not fail it by default.
func (r *Relay) HealthCheck() RelayCheck { return RelayCheck{r: r} }

// Name returns "outbox", the identifier /readyz lists when the probe fails.
func (RelayCheck) Name() string { return "outbox" }

// Probe implements the healthz.Check probe; see [Relay.HealthCheck].
func (c RelayCheck) Probe(ctx context.Context) error {
	u, ok := c.r.store.(Unparker)
	if !ok {
		return nil
	}
	n, err := u.ParkedCount(ctx)
	if err != nil {
		if errors.Is(err, ErrParkedCountUnsupported) {
			return nil
		}
		return fmt.Errorf("outbox: count parked rows: %w", err)
	}
	if c.r.parkedUnhealthy > 0 && n >= c.r.parkedUnhealthy {
		return fmt.Errorf("outbox: %d parked row(s) (threshold %d): see outbox.Unparker", n, c.r.parkedUnhealthy)
	}
	return nil
}
