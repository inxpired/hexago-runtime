package outbox

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"sync"
	"sync/atomic"
	"time"

	"github.com/inxpired/hexago-runtime/eventbus"
	"github.com/inxpired/hexago-runtime/resilience"
)

// MsgIDHeader is the transport dedup-key header the relay stamps on
// every raw publish, valued with the record's ULID ([Record.ID]). Its
// literal is NATS JetStream's `Nats-Msg-Id`: a JetStream stream tracks
// message ids within its duplicate window and stores a re-publish of the
// same id exactly once, so a relay that crashed between publish and
// MarkDelivered re-publishes without creating a second stored message —
// a broker-side dedup layer above consumer idempotency (#4562).
// On transports without JetStream (core NATS, the LocalBus
// decode path) the header is inert and delivery stays at-least-once
// with consumer idempotency as the only dedup layer.
const MsgIDHeader = "Nats-Msg-Id"

// Default relay tunables, applied by [NewRelay] when the corresponding
// option is not given.
const (
	// DefaultBatchSize is how many records one [Relay.Run] drain cycle
	// claims per round.
	DefaultBatchSize = 100
	// DefaultPollInterval is how often [Relay.Run] wakes to drain when no
	// [Relay.Kick] arrives. Enqueue-to-delivery latency is bounded by
	// this on the poll path; Kick collapses it for the low-latency path.
	DefaultPollInterval = time.Second
	// DefaultRequeueBackoff is how long a record whose publish failed is
	// hidden from Claim after its first failure (#5440). Each further
	// failure doubles it, up to [DefaultRequeueBackoffCap], so a record
	// that can never be published ("poison") is retried ever more rarely
	// instead of being re-claimed first on every drain ahead of newer
	// records.
	DefaultRequeueBackoff = time.Second
	// DefaultRequeueBackoffCap bounds the requeue backoff: a record that
	// keeps failing is retried at most this rarely (and at least this
	// often — parking stays opt-in, see [WithStoreParkAfter]).
	DefaultRequeueBackoffCap = time.Minute
	// DefaultOrderingHold is how many failed drains a record gets before
	// the relay stops holding later records back for it (#5442; see
	// [WithOrderingHold]). With the default backoff the hold lasts about
	// 1s+2s+4s = 7s past the in-pass retries: a transient failure shorter
	// than that keeps enqueue order, and a record that cannot be
	// published stalls the queue for that long, once.
	DefaultOrderingHold = 3
)

// bookkeepingTimeout bounds each MarkDelivered / Requeue / Release round
// trip. They run detached from the relay's context (#5441), so a shutdown
// that cancels it mid-batch still records the batch's outcome; the bound
// keeps a wedged store from blocking that shutdown indefinitely.
const bookkeepingTimeout = 5 * time.Second

// Relay drains a [Store] to a [RawPublisher]. It polls for pending
// records, publishes each through the RawPublisher with
// [resilience.Retry] backoff, and — per outcome — marks delivered or
// requeues. [Relay.Run] blocks until its context is cancelled.
//
// Relay is at-least-once by construction: a record is marked delivered
// only after the transport accepts it, so a crash between publish and
// mark re-serves the record (a duplicate the consumer's idempotency
// collapses). It never drops a record on transport failure — the record
// stays durable and is retried.
//
// Ordering (#5442). Claim serves records in ID (enqueue) order and the
// relay publishes them in that order. When a record's publish fails
// (after its in-pass retries), the relay does not publish anything past
// it in that batch: the failed record is requeued with its backoff, the
// rest of the batch is released without an attempt counted against it,
// and the relay claims nothing more until the failed record is due — so
// a later event (book.updated) is not delivered before an earlier one
// (book.created) that hit a transient failure. A record that keeps
// failing must not stall the queue forever, so this hold applies only
// while the record has failed at most [WithOrderingHold] drains; past
// that the relay logs it at Error and delivers the later records past it
// (it is retried on its own backoff, out of order). A later failure in
// the same batch is judged on its own attempt count: it holds the line
// again if it is still within the hold. Order is per relay: replicas
// claim and publish disjoint batches concurrently, so a project that
// runs several relays over one table gets no cross-relay order.
//
// Deferral (#5587). A publish that reports [eventbus.ErrRetryLater] — the
// in-process [eventbus.LocalRawBus] does when a subscriber deferred the
// event, e.g. idempotency.ConsumerWrap meeting another holder's in-flight
// lease — was NOT processed: the record is requeued until the hinted time
// (at least its requeue backoff), costing one attempt, and is never
// marked delivered. A deferral is not retried in-pass and does not hold
// later records back.
type Relay struct {
	store  Store
	pub    RawPublisher
	retry  *resilience.Retry
	batch  int
	poll   time.Duration
	logger *slog.Logger
	// backoffBase / backoffCap are the requeue backoff (#5440): the
	// delay before a failed record is offered to Claim again. A zero
	// base disables it (immediate re-claim).
	backoffBase time.Duration
	backoffCap  time.Duration
	// holdAttempts is the ordering hold (#5442): a failed record whose
	// attempt count is within it stops the batch and holds later records
	// back until it is retried. 0 never holds.
	holdAttempts int
	// holdUntil is when the current ordering hold ends: drainAll claims
	// nothing before it. Touched only by the Run goroutine (or a test
	// calling drainAll directly).
	holdUntil time.Time
	// now is the relay's clock for the hold, overridable in tests.
	now func() time.Time
	// bookkeeping bounds each detached MarkDelivered / Requeue / Release
	// call (#5441); bookkeepingTimeout unless a test shortens it.
	bookkeeping time.Duration
	// warnAfter is the attempt count at which a failing record logs one
	// warning (#5593); 0 disables it.
	warnAfter int
	// parked* back the parked-row gauge (#5593): the observer, the
	// re-count interval, the last count's time (touched only by the Run
	// goroutine) and the opt-in readiness threshold.
	parkedObserver  func(parked int)
	parkedRefresh   time.Duration
	parkedAt        time.Time
	parkedChecked   bool
	parkedUnhealthy int
	// parkedInFlight / parkedWG serialize the gauge refresh that Run
	// starts off the poll loop (see startParkedRefresh).
	parkedInFlight atomic.Bool
	parkedWG       sync.WaitGroup
	// kick is a size-1 wake channel: [Relay.Kick] posts to it to wake the
	// loop early; a full channel means a wake is already pending.
	kick chan struct{}
}

// Option configures a [Relay] at construction.
type Option func(*Relay)

// WithBatchSize sets how many records one drain round claims. n <= 0 is
// ignored (the default [DefaultBatchSize] stands).
func WithBatchSize(n int) Option {
	return func(r *Relay) {
		if n > 0 {
			r.batch = n
		}
	}
}

// WithPollInterval sets how often the loop wakes to drain absent a
// [Relay.Kick]. d <= 0 is ignored (the default [DefaultPollInterval]
// stands).
func WithPollInterval(d time.Duration) Option {
	return func(r *Relay) {
		if d > 0 {
			r.poll = d
		}
	}
}

// WithRetry sets the per-record redelivery policy. When not given, the
// relay uses a [resilience.Retry] with resilience's own documented
// defaults (bounded attempts + exponential backoff with jitter). A nil
// retry is ignored.
func WithRetry(retry *resilience.Retry) Option {
	return func(r *Relay) {
		if retry != nil {
			r.retry = retry
		}
	}
}

// WithRequeueBackoff sets the requeue backoff (#5440): after a record's
// k-th failed publish it is hidden from Claim for base·2^(k-1), capped at
// ceiling (defaults [DefaultRequeueBackoff] and [DefaultRequeueBackoffCap]).
// base <= 0 disables the backoff — a failed record is claimable again at
// once, the pre-#5440 behaviour, which lets a record that can never be
// published be re-served ahead of newer records on every drain. A ceiling
// below base is raised to base.
func WithRequeueBackoff(base, ceiling time.Duration) Option {
	return func(r *Relay) {
		if base <= 0 {
			r.backoffBase, r.backoffCap = 0, 0
			return
		}
		r.backoffBase = base
		r.backoffCap = max(ceiling, base)
	}
}

// WithOrderingHold sets how many failed drains a record gets before the
// relay stops holding later records back for it (#5442; default
// [DefaultOrderingHold]). While a failed record's attempt count is at
// most n, the relay publishes nothing after it until it is retried, which
// keeps enqueue order across a transient failure; past n it is treated
// as poison and later records are delivered past it. n <= 0 never holds:
// every failure is skipped past at once (the pre-#5442 order, without
// the hot loop). A record that already carries more than n attempts
// (persisted before an upgrade, say) is skipped past on its first
// failure.
func WithOrderingHold(n int) Option {
	return func(r *Relay) { r.holdAttempts = max(n, 0) }
}

// WithLogger sets the logger for drain-path diagnostics. A nil logger is
// ignored (the relay falls back to slog.Default()).
func WithLogger(l *slog.Logger) Option {
	return func(r *Relay) {
		if l != nil {
			r.logger = l
		}
	}
}

// NewRelay builds a [Relay] draining store to pub. Unset options take the
// documented defaults.
func NewRelay(store Store, pub RawPublisher, opts ...Option) *Relay {
	r := &Relay{
		store:         store,
		pub:           pub,
		batch:         DefaultBatchSize,
		poll:          DefaultPollInterval,
		logger:        slog.Default(),
		backoffBase:   DefaultRequeueBackoff,
		backoffCap:    DefaultRequeueBackoffCap,
		holdAttempts:  DefaultOrderingHold,
		now:           time.Now,
		warnAfter:     DefaultWarnAfterAttempts,
		parkedRefresh: DefaultParkedRefresh,
		bookkeeping:   bookkeepingTimeout,
		kick:          make(chan struct{}, 1),
	}
	for _, o := range opts {
		o(r)
	}
	if r.retry == nil {
		// The zero RetryConfig is all-defaults and provably valid, so
		// the error is structurally unreachable; panic rather than run
		// with a nil retry that would fault on first publish.
		def, err := resilience.NewRetry(resilience.RetryConfig{})
		if err != nil {
			panic("outbox: default RetryConfig rejected: " + err.Error())
		}
		r.retry = def
	}
	return r
}

// Kick wakes the [Relay.Run] loop to drain immediately instead of waiting
// for the next poll tick — the low-latency path a service calls right
// after an Enqueue commits. It never blocks: if a wake is already
// pending, the kick is coalesced into it. During an ordering hold
// (#5442) a kick drains nothing: the records it announces wait, in
// order, behind the failed record, and the first poll tick after the
// hold ends drains them.
func (r *Relay) Kick() {
	select {
	case r.kick <- struct{}{}:
	default:
	}
}

// Run drains the store to the publisher until ctx is cancelled, then
// returns ctx.Err(). Each iteration drains everything currently pending,
// then waits for the next poll tick, a [Relay.Kick], or cancellation.
//
// Run is intended to be launched in its own goroutine next to the service
// goroutines and cancelled by the shared shutdown context.
func (r *Relay) Run(ctx context.Context) error {
	ticker := time.NewTicker(r.poll)
	defer ticker.Stop()
	defer r.parkedWG.Wait()
	for {
		r.drainAll(ctx)
		r.startParkedRefresh(ctx)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		case <-r.kick:
		}
	}
}

// drainAll claims and delivers repeatedly until the store reports nothing
// more pending this cycle (a short claim), a round delivers nothing, an
// error, or ctx cancellation. The no-progress stop (#5440) keeps a full
// batch of failing records from being re-claimed in a hot loop when the
// requeue backoff is disabled; the next poll tick resumes the drain.
func (r *Relay) drainAll(ctx context.Context) {
	for {
		if ctx.Err() != nil || r.holding() {
			return
		}
		recs, err := r.store.Claim(ctx, r.batch)
		if err != nil {
			r.logger.ErrorContext(ctx, "outbox relay: claim failed", "err", err, "leased", len(recs))
			// A claim that failed part-way still hands back the records it
			// leased (#5443): deliver them now rather than leave them
			// hidden for the lease TTL, then wait for the next tick.
			if len(recs) > 0 {
				r.deliverBatch(ctx, recs)
			}
			return
		}
		if len(recs) == 0 {
			return
		}
		if r.deliverBatch(ctx, recs) == 0 || r.holding() {
			return // nothing delivered, or holding the line — wait for the next tick
		}
		if len(recs) < r.batch {
			return // fewer than a full batch — nothing more pending
		}
	}
}

// holding reports whether an ordering hold (#5442) is in force.
func (r *Relay) holding() bool {
	return r.now().Before(r.holdUntil)
}

// requeueDelay is the backoff for a record that has now failed attempts
// times (attempts >= 1): backoffBase·2^(attempts-1), capped at backoffCap;
// 0 when the backoff is disabled.
func (r *Relay) requeueDelay(attempts int) time.Duration {
	if r.backoffBase <= 0 {
		return 0
	}
	d := r.backoffBase
	for i := 1; i < attempts && d < r.backoffCap; i++ {
		d *= 2
	}
	return min(d, r.backoffCap)
}

// retryLaterHint is the delay an [eventbus.RetryLaterError] in err asks
// for (zero when it carries none).
func retryLaterHint(err error) time.Duration {
	var rl *eventbus.RetryLaterError
	if errors.As(err, &rl) {
		return rl.Delay
	}
	return 0
}

// publishHeaders returns the header map for one record's raw publish:
// the enqueue-time headers plus [MsgIDHeader] stamped with the record's
// ULID (the broker-side dedup key — see the constant's doc). Always a
// fresh copy, never a mutation of rec.Headers: the record's stored map
// must stay exactly what was captured at enqueue, and a publisher must
// not observe (or cause) aliasing with it.
//
// A stored [eventbus.DeadlineHeader] is dropped (#5117): records enqueued
// before #5117 persisted the producing request's absolute deadline, and a
// consumer receiving it after it passed treats the delivery as permanently
// failed (JetStream Terms it), losing the event. [EnqueueBus] no longer
// captures it; this strips it from rows written before that.
func publishHeaders(rec Record) map[string]string {
	h := make(map[string]string, len(rec.Headers)+1)
	maps.Copy(h, rec.Headers)
	delete(h, eventbus.DeadlineHeader)
	h[MsgIDHeader] = rec.ID
	return h
}

// deliverBatch publishes the records in order with retry, then marks the
// delivered ones, requeues the failed ones and releases the ones it did
// not try, each under the lease token its claim stamped (#5439) — so a
// batch that outlived its lease cannot delete, requeue or release rows
// another replica has since re-claimed. A publish that exhausts its retry
// budget requeues the record with the requeue backoff (#5440: durable,
// hidden from Claim until it is due) — never marks it delivered — and,
// while the record is within the ordering hold, stops the batch and holds
// the relay until it is due (#5442; see [Relay]). It returns how many
// records were delivered.
//
// Shutdown (#5441): the bookkeeping runs detached from ctx (bounded by
// bookkeepingTimeout), so a relay cancelled mid-batch still marks what it
// published — before, the cancelled MarkDelivered failed and every
// rolling deploy re-published up to a batch of events, a duplicate core
// NATS and the in-process bus do not dedup. A publish that failed because
// ctx was cancelled is not counted as an attempt: that record and the
// rest of the batch are released, untried, for the next relay.
func (r *Relay) deliverBatch(ctx context.Context, recs []Record) int {
	var delivered, failed, untried leaseGroups
	// crossings are the threshold warnings owed once the requeue that
	// persists the new attempt count has landed (B19 R1): logging before it
	// double-fires when the requeue fails and the record is re-claimed.
	var crossings []crossing
	n := 0
	for i, rec := range recs {
		if ctx.Err() != nil {
			for _, rest := range recs[i:] {
				untried.add(rest, 0)
			}
			break
		}
		headers := publishHeaders(rec)
		var deferred error
		err := r.retry.Do(ctx, func(ctx context.Context) error {
			perr := r.pub.PublishRaw(ctx, rec.Subject, rec.Payload, headers)
			if errors.Is(perr, eventbus.ErrRetryLater) {
				// Not a failure, and nothing an in-pass retry could
				// change before the hinted time: stop retrying.
				deferred = perr
				return nil
			}
			return perr
		})
		if err == nil && deferred != nil {
			// #5587: a subscriber deferred the event (the in-process
			// LocalRawBus reports idempotency.ConsumerWrap's in-flight
			// duplicate this way) — it has NOT been processed. Requeue it
			// until the hinted time, like a JetStream nak, instead of
			// marking it delivered. One requeue spans the hint, so a
			// deferral costs one attempt, not one per backoff step (that
			// matters with WithParkAfter). It does not hold later records:
			// the hint can be minutes long, and a deferred JetStream
			// message does not hold back the ones after it either.
			delay := max(r.requeueDelay(rec.Attempts+1), retryLaterHint(deferred))
			failed.add(rec, delay)
			crossings = append(crossings, crossing{rec, rec.Attempts + 1, delay, deferred})
			r.logger.DebugContext(ctx, "outbox relay: a subscriber deferred the record (retry later); requeued",
				"id", rec.ID,
				"subject", rec.Subject,
				"retry_after", delay,
			)
			continue
		}
		if err == nil {
			delivered.add(rec, 0)
			n++
			continue
		}
		if ctx.Err() != nil {
			// Shutting down mid-publish: the failure says nothing about
			// the record, so it is handed back untried (no attempt, no
			// backoff) with the rest of the batch.
			for _, rest := range recs[i:] {
				untried.add(rest, 0)
			}
			break
		}
		attempts := rec.Attempts + 1
		delay := r.requeueDelay(attempts)
		failed.add(rec, delay)
		crossings = append(crossings, crossing{rec, attempts, delay, err})
		if attempts <= r.holdAttempts {
			// Hold the line: publish nothing past this record until it is
			// retried, so a later event cannot overtake it.
			for _, rest := range recs[i+1:] {
				untried.add(rest, 0)
			}
			r.holdUntil = r.now().Add(delay)
			r.logger.WarnContext(ctx, "outbox relay: publish failed; holding later records until it is retried",
				"id", rec.ID,
				"subject", rec.Subject,
				"attempts", attempts,
				"retry_after", delay,
				"held", len(recs)-i-1,
				"err", err,
			)
			break
		}
		r.logger.ErrorContext(ctx, "outbox relay: record keeps failing; delivering later records past it, out of order",
			"id", rec.ID,
			"subject", rec.Subject,
			"attempts", attempts,
			"retry_after", delay,
			"err", err,
		)
	}
	bk, cancel := context.WithTimeout(context.WithoutCancel(ctx), r.bookkeeping)
	defer cancel()
	for _, g := range delivered {
		if err := r.store.MarkDelivered(bk, g.token, g.ids); err != nil {
			// Publish succeeded but the record could not be marked —
			// it will be re-claimed after its lease expires and
			// republished (a duplicate the consumer idempotency
			// collapses). Log, never fail the drain.
			r.logger.ErrorContext(ctx, "outbox relay: mark-delivered failed",
				"count", len(g.ids), "err", err)
		}
	}
	for _, g := range failed {
		if err := r.store.Requeue(bk, g.token, g.ids, g.delay); err != nil {
			r.logger.ErrorContext(ctx, "outbox relay: requeue failed",
				"count", len(g.ids), "err", err)
			continue
		}
		for _, c := range crossings {
			if c.rec.LeaseToken == g.token && c.delay == g.delay {
				r.warnIfCrossing(ctx, c.rec, c.attempts, c.delay, c.err)
			}
		}
	}
	for _, g := range untried {
		if err := r.store.Release(bk, g.token, g.ids); err != nil {
			// The rows stay leased until their lease expires, then are
			// re-claimed: a delay, never a loss.
			r.logger.ErrorContext(ctx, "outbox relay: release failed",
				"count", len(g.ids), "err", err)
		}
	}
	return n
}

// crossing is one failed or deferred record whose threshold warning waits for
// its requeue to land.
type crossing struct {
	rec      Record
	attempts int
	delay    time.Duration
	err      error
}

// leaseGroup is the ids of one claim's records that share an outcome (and,
// for a requeue, a backoff delay), with the lease token that claim
// stamped on them.
type leaseGroup struct {
	token string
	delay time.Duration
	ids   []string
}

// leaseGroups collects record ids per (lease token, delay), in first-seen
// order. One Claim stamps one token on its whole batch, so a batch is
// normally a single group per outcome; grouping keeps
// MarkDelivered/Requeue correct for any slice of records the relay is
// handed.
type leaseGroups []leaseGroup

// add files rec's id under its lease token and delay.
func (gs *leaseGroups) add(rec Record, delay time.Duration) {
	for i := range *gs {
		if (*gs)[i].token == rec.LeaseToken && (*gs)[i].delay == delay {
			(*gs)[i].ids = append((*gs)[i].ids, rec.ID)
			return
		}
	}
	*gs = append(*gs, leaseGroup{token: rec.LeaseToken, delay: delay, ids: []string{rec.ID}})
}
