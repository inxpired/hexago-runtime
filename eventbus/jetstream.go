package eventbus

// jetstream.go — the opt-in JetStream (persistent-stream) half of the
// NATS-backed bus (#4562).
//
// Core NATS is fire-and-forget: a publish that leaves the client buffer
// is gone if no subscriber is online, and the broker never confirms
// persistence. JetStream layers a persistent stream over the same
// subjects: a publish is acknowledged by the broker (a PubAck) only
// after the stream has durably stored the message. The transactional
// outbox's relay ([github.com/inxpired/hexago-runtime/outbox.Relay])
// drives this through [NATSBus.PublishRaw]: with [NATSConfig.JetStream]
// configured, PublishRaw returns nil ONLY on a received PubAck, so the
// relay marks a record delivered only once the broker has persisted it —
// a transport failure (or a missing/foreign stream) surfaces as an error
// and the record stays durable in the outbox for retry.
//
// This file carries the JetStream configuration surface and the
// stream-provisioning plumbing; the PublishRaw method itself lives in
// nats.go next to Publish. The durable-consumer subscribe side (ack/nak/
// replay) is implemented further down in this file:
// a handler's nil acks, an error naks with a paced delay, a permanent
// failure terms, and an [ErrRetryLater] outcome (an in-flight duplicate
// deferred by idempotency.ConsumerWrap, #5116) naks with the handler's
// delay; every nak spends one delivery of the MaxDeliver budget (finite by
// default: [DefaultJetStreamMaxDeliver], #5419).

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// DefaultJetStreamDedupWindow is the stream duplicate-tracking window
// applied when [JetStreamConfig.DedupWindow] is zero. Within this window
// the broker collapses re-publishes that carry the same `Nats-Msg-Id`
// header (the relay stamps it with the outbox record's ULID — see
// [github.com/inxpired/hexago-runtime/outbox.MsgIDHeader]), so a relay
// that crashed between publish and mark-delivered re-publishes without
// producing a second stored message. Two minutes is the NATS server's
// own default duplicate window.
const DefaultJetStreamDedupWindow = 2 * time.Minute

// jsProvisionTimeout bounds one stream-provisioning attempt, including the
// eager one NewNATS makes when the connection is already up at construction
// time. Kept short: provisioning is a few idempotent API round-trips, and a
// server that cannot answer within this budget is treated as a boot-time
// configuration problem (a wait for another instance's lease is not: see
// errJSProvisionDeferred).
const jsProvisionTimeout = 5 * time.Second

// jsReconcileInterval is how often a JetStream bus checks that the stream
// still captures every subject it owns (#5929).
const jsReconcileInterval = 30 * time.Second

// JetStreamConfig opts the NATS bus into JetStream-backed publishing
// (`hexago init --delivery jetstream`; #4562 Phase 2). Set it on
// [NATSConfig.JetStream]; leave it nil for today's core-NATS behavior.
//
// When configured, [NewNATS] provisions the named stream over Subjects
// (idempotently, merging into an existing stream — its subjects are
// unioned with Subjects, never replaced (#5417) — so every replica and
// every per-context binary of a project can run the same provisioning
// without stripping each other's subjects), and
// [NATSBus.PublishRaw] publishes through JetStream, returning nil only
// on a broker PubAck. [NATSBus.Publish] (the typed, fire-and-forget
// service path) is intentionally unaffected: with the outbox wired, the
// service-facing Publish enqueues to the outbox and only the relay's
// PublishRaw touches the wire.
//
// Provisioning is resilient to a NATS that is down at boot: under the
// default degrade-and-report mode (see [NATSConfig.FailFast]) NewNATS
// defers provisioning and the first PublishRaw retries it, so a
// temporary outage delays delivery (records wait in the outbox) instead
// of failing the boot. A REACHABLE server that rejects the stream —
// JetStream not enabled (`nats-server` without `-js`), or a conflicting
// stream owning the same subjects — is a genuine configuration error and
// fails NewNATS loudly.
//
// Changing an existing stream is a read followed by a full update, which the
// broker does not guard against a concurrent writer, so it runs under a
// short lease in the key-value bucket hexago_provision (the stream
// KV_hexago_provision), created the first time a stream has to be changed or
// an earlier runtime's durable has to be labelled (#5929). A boot that
// spends its budget waiting on another instance's lease, or on a broker too
// slow to finish the update, logs a warning and carries on; the next publish
// or consumer bind retries. A stream that already
// matches is not written, and takes no lease. An account restricted by
// subject permissions needs, beside the rights on its own stream, publish
// on `$JS.API.INFO`, `$JS.API.STREAM.INFO.KV_hexago_provision`,
// `$JS.API.STREAM.CREATE.KV_hexago_provision`,
// `$JS.API.DIRECT.GET.KV_hexago_provision.>` and `$KV.hexago_provision.>`.
// When the bucket cannot be opened, created or written, the stream is
// provisioned without the lease and a warning is logged once.
//
// Every 30 seconds the bus also checks that the stream still captures each of
// Subjects and, if not (the stream was deleted, or a binary on an older
// runtime rewrote its subject list), provisions it again, and that each
// durable it consumes still exists and is still labelled as its own.
//
// A durable deleted while the bus consumes it, alone or with its stream, is
// NOT created again: its subscriber receives nothing, the bus logs an Error
// naming it and [NATSBus.HealthCheck] fails until the app is restarted. The
// bus learns of the deletion from the broker's reply to its pending pull
// request, which it acts on at once, or else from the periodic check, which
// gives the durable up only when two answers in a row say it does not exist (one
// changes nothing; a check that gets no answer does not reset the count). One that missed the reply and finds at a
// check that another instance already created the consumer again carries on
// with that one. At the restart the subscriber binds as at any boot; a
// consumer created anew reads the retained history from the start. To stop a
// subscriber, stop its process before deleting its consumer.
//
// Each durable consumer is labelled, in its metadata (nats-server 2.10 or
// newer), with the queue group and event that own it. Durable names write
// punctuation as '_', so two pairs can derive one name; the second claimant
// is refused, receives nothing, logs an Error and fails
// [NATSBus.HealthCheck] until its queue group (or the event) is renamed or
// the consumer is deleted (#5928). Binding therefore also needs publish on
// `$JS.API.CONSUMER.INFO.<stream>.*`; an account without it binds without
// the check, with one warning, and learns of a deleted durable only from the
// broker's reply to a pending pull request, which can be missed (the bus was
// disconnected, or the whole stream was deleted): its health check then stays
// green although the subscriber receives nothing.
type JetStreamConfig struct {
	// Stream is the JetStream stream name — required. Stream names must
	// not contain whitespace, dots, wildcards, or path separators. The
	// generated composition root derives it from the project's app name
	// (e.g. "myapp_events").
	Stream string
	// Subjects are the NATS subjects this bus needs the stream to
	// capture — for a hexago project, its event names (the generated
	// composition root passes the event registry's Names()).
	// Provisioning adds them to whatever subjects the stream already
	// captures (#5417); it never removes one. A publish to a subject no stream
	// captures is NOT persisted and fails with a no-responders error —
	// which the outbox relay treats as a failed attempt and retries —
	// so keep Subjects covering every event the project publishes.
	// Empty is valid at construction (a fresh project with no events
	// yet); provisioning is skipped until a subject exists, and a raw
	// publish while empty fails loudly rather than silently dropping.
	Subjects []string
	// DedupWindow is the stream's duplicate-tracking window; zero means
	// [DefaultJetStreamDedupWindow]. See that constant for how the
	// relay's per-record ULID message id turns crash-duplicates into
	// broker-side no-ops.
	DedupWindow time.Duration
	// AckWait is how long the broker waits for a durable consumer's
	// explicit ack before redelivering a message (#4562, the
	// subscribe side). Zero means the NATS server default (30s). A
	// handler may run longer than AckWait: while it runs, the consumer
	// sends InProgress every AckWait/2 (#5553), up to
	// [NATSConfig.HandlerTimeout], so the broker does not redeliver it
	// mid-flight. AckWait is then the time a delivery whose consumer died
	// (or whose handler outran HandlerTimeout and ignored its ctx) waits
	// before the broker redelivers it.
	AckWait time.Duration
	// MaxDeliver caps how many times the broker delivers one message to
	// a durable consumer (the initial delivery plus redeliveries from
	// naks and ack-wait expiries). Zero means [DefaultJetStreamMaxDeliver];
	// a negative value means unlimited (the pre-#5419 behaviour). A
	// message that exhausts MaxDeliver stops being redelivered but
	// remains in the stream for operator inspection (the stream is
	// limits-based, not consumer-drained); the bus logs the final failed
	// attempt at Error with the stream sequence, and the server emits its
	// own max-deliveries advisory.
	MaxDeliver int
	// MaxAge is the stream's retention: a stored message older than this
	// is discarded by the broker (#5418). Zero or a negative value means
	// NO age limit — the pre-#5418 behaviour and the NATS default — so a
	// binary that does not set it never bounds (and never purges) a
	// stream, whatever runtime version it is built against. A positive
	// value bounds the stream; [DefaultJetStreamMaxAge] (7 days) is the
	// value a new project sets explicitly. Provisioning applies MaxAge to an
	// existing stream in place on every boot, so lowering it purges the
	// older history on that boot. Every binary sharing the stream must use
	// the same value, or each boot flips it.
	//
	// Retention bounds replay: a durable consumer created for the first
	// time (a new subscribing context, a renamed NATS_QUEUE_GROUP) starts
	// from the oldest message the stream still holds (DeliverAll), so it
	// replays up to MaxAge of history — all of it when MaxAge is
	// unlimited. Keep MaxAge within the consumers' idempotency TTL, or keep
	// queue-group names stable: a replayed event whose idempotency record
	// has expired runs its handler again.
	//
	// The generated composition root sets it from `.hexago.yaml`
	// `jetstream_max_age`: `hexago init --delivery jetstream` writes 7 days,
	// and a project generated before the key existed keeps unlimited.
	MaxAge time.Duration
	// MaxBytes caps the stream's stored size; when full the broker drops
	// the oldest messages (discard-old). Zero or negative means unlimited
	// (the server default).
	MaxBytes int64

	// reconcileEvery overrides jsReconcileInterval in tests; zero means
	// the default.
	reconcileEvery time.Duration
}

// DefaultJetStreamMaxAge is the recommended stream retention, the value a
// new project sets explicitly in [JetStreamConfig.MaxAge] (#5418;
// `hexago init --delivery jetstream` writes `jetstream_max_age: 7d` and
// `MaxAge: 7 * 24 * time.Hour`). It is NOT applied when MaxAge is zero:
// zero means unlimited, so a project that bumps the runtime without opting
// in keeps every message, exactly as before #5418. Without a limit a stream
// grows until the broker's storage limit makes every PubAck fail; seven
// days covers a long consumer outage while bounding storage and the replay
// a new durable consumer performs.
const DefaultJetStreamMaxAge = 7 * 24 * time.Hour

// DefaultJetStreamMaxDeliver is the per-message delivery cap applied when
// [JetStreamConfig.MaxDeliver] is zero (#5419). Before #5419 a zero meant
// unlimited, so a handler failing deterministically was nak'd every second
// forever. With transient naks backing off ([jsNakDelay] doubling per
// delivery up to [jsNakBackoffMax]), 100 deliveries span roughly 95 minutes
// — long enough to ride out a dependency outage — while the idempotency
// in-flight wait costs one or two retry-later naks per episode, whatever
// AckWait and the lease are (the nak carries the remaining lease, see
// [retryLaterNakDelay]). Set MaxDeliver < 0 to keep redelivering forever.
const DefaultJetStreamMaxDeliver = 100

// jsNakBackoffMax caps the transient-failure nak delay. The delay doubles
// with each delivery from [jsNakDelay], so a short blip retries within
// seconds while a long outage settles at one attempt per minute instead of
// burning the [DefaultJetStreamMaxDeliver] budget in under two minutes.
const jsNakBackoffMax = time.Minute

// transientNakDelay is the nak delay for a transient handler failure on
// the numDelivered-th delivery: jsNakDelay·2^(numDelivered-1), capped at
// jsNakBackoffMax. numDelivered 0 (metadata unavailable) is treated as 1.
func transientNakDelay(numDelivered uint64) time.Duration {
	d := jsNakDelay
	for i := uint64(1); i < numDelivered && d < jsNakBackoffMax; i++ {
		d *= 2
	}
	return min(d, jsNakBackoffMax)
}

// withDefaults returns a defensive copy of c with zero values replaced
// by the documented defaults, so the bus never aliases (or mutates) the
// caller's struct or Subjects slice.
func (c *JetStreamConfig) withDefaults() *JetStreamConfig {
	out := &JetStreamConfig{
		Stream:      c.Stream,
		Subjects:    append([]string(nil), c.Subjects...),
		DedupWindow: c.DedupWindow,
		AckWait:     c.AckWait,
		MaxDeliver:  c.MaxDeliver,
		MaxAge:      c.MaxAge,
		MaxBytes:    c.MaxBytes,

		reconcileEvery: c.reconcileEvery,
	}
	if out.reconcileEvery <= 0 {
		out.reconcileEvery = jsReconcileInterval
	}
	if out.DedupWindow <= 0 {
		out.DedupWindow = DefaultJetStreamDedupWindow
	}
	switch {
	case out.MaxDeliver == 0:
		out.MaxDeliver = DefaultJetStreamMaxDeliver
	case out.MaxDeliver < 0:
		out.MaxDeliver = -1 // the server's "unlimited"
	}
	if out.MaxAge <= 0 {
		// Unlimited (#5418): zero is the pre-#5418 / NATS default, so a
		// runtime bump alone never bounds an existing stream. See
		// streamMaxAge for the server's spelling.
		out.MaxAge = -1
	}
	if out.MaxBytes <= 0 {
		out.MaxBytes = -1 // the server's "unlimited"
	}
	return out
}

// streamMaxAge is the MaxAge sent to the server for a defaulted config:
// the server spells unlimited retention as zero.
func (c *JetStreamConfig) streamMaxAge() time.Duration {
	if c.MaxAge < 0 {
		return 0
	}
	return c.MaxAge
}

// validate reports a configuration the server would reject: the duplicate
// window must not exceed the retention (a message cannot be deduplicated
// after it has been discarded). Called on the defaulted config.
func (c *JetStreamConfig) validate() error {
	if c.MaxAge > 0 && c.DedupWindow > c.MaxAge {
		return fmt.Errorf("eventbus: JetStreamConfig.DedupWindow (%v) must not exceed MaxAge (%v)", c.DedupWindow, c.MaxAge)
	}
	return nil
}

// jsRebindInterval is how often a failed durable-consumer bind is
// retried by the background rebind loop (#4562). Kept short: a
// NATS that was down at boot should start replaying missed deliveries
// within seconds of recovering, not minutes.
const jsRebindInterval = 5 * time.Second

// natsServerAckWait is the AckWait the NATS server applies to a consumer
// created with none. The bus only falls back to it for the in-progress
// heartbeat when the bound consumer's own AckWait cannot be read.
const natsServerAckWait = 30 * time.Second

// startJSHeartbeat keeps one durable delivery from being redelivered while
// its handlers are still running (#5553): every ackWait/2 it calls
// inProgress (the message's InProgress, which resets the broker's ack-wait
// timer) until stop is called or budget — the bus's resolved
// [NATSConfig.HandlerTimeout], 0 = unbounded — has elapsed since the
// start. Stopping at the budget means a handler that ignores its
// cancelled ctx is no longer kept alive, so the broker can redeliver it
// once AckWait passes (the consumer-idempotency in-flight lease then
// defers the duplicate). With ackWait <= 0 there is no heartbeat.
//
// stop returns only when no InProgress is running or can still start, so
// the caller's Ack / Nak / Term is the last reply sent for the delivery.
// The first beat fires after ackWait/2, so a handler that finishes sooner
// sends none.
func startJSHeartbeat(inProgress func() error, ackWait, budget time.Duration, logger *slog.Logger, eventName string) (stop func()) {
	interval := ackWait / 2
	if interval <= 0 {
		return func() {}
	}
	var deadline time.Time
	if budget > 0 {
		deadline = time.Now().Add(budget)
	}
	var (
		mu      sync.Mutex
		stopped bool
		timer   *time.Timer
	)
	beat := func() {
		mu.Lock()
		defer mu.Unlock()
		if stopped || (!deadline.IsZero() && !time.Now().Before(deadline)) {
			return
		}
		if err := inProgress(); err != nil {
			logger.Debug("eventbus: JetStream in-progress heartbeat failed — the broker may redeliver after ack-wait",
				"event", eventName,
				"err", err,
			)
		}
		timer.Reset(interval)
	}
	mu.Lock()
	timer = time.AfterFunc(interval, beat)
	mu.Unlock()
	return func() {
		mu.Lock()
		defer mu.Unlock()
		stopped = true
		timer.Stop()
	}
}

// jsNakDelay is the redelivery delay attached to a transient-failure
// nak. A plain Nak redelivers immediately, which turns a persistently
// transient handler failure (a dependency briefly down) into a hot
// redelivery loop; a small fixed delay paces the retries without
// meaningfully hurting recovery latency.
const jsNakDelay = time.Second

// jsRetryLaterFallbackDelay is the nak delay for a retry-later outcome
// whose [RetryLaterError.Delay] is zero (unknown).
const jsRetryLaterFallbackDelay = 5 * time.Second

// jsRetryLaterMaxDelay caps a retry-later nak delay. It only guards
// against an absurd hint (the server adds the delay to its clock): an
// idempotency in-flight lease ([idempotency.DefaultConsumerLease], 5m, or
// any lease up to this cap) is honoured in a single nak.
const jsRetryLaterMaxDelay = time.Hour

// retryLaterNakDelay picks the nak delay for a retry-later outcome
// (#5116): the largest [RetryLaterError.Delay] in err (zero falls back to
// [jsRetryLaterFallbackDelay]), at least [jsNakDelay] and at most
// [jsRetryLaterMaxDelay].
//
// The hint is honoured in full, NOT clamped to AckWait: every nak spends
// one delivery of MaxDeliver, and a duplicate waiting out another
// holder's lease cannot make progress before that lease ends anyway.
// Re-checking once per AckWait (the pre-fix clamp) cost lease/AckWait
// deliveries per episode, so a short AckWait exhausted MaxDeliver before
// a crashed holder's lease expired and the handler never ran. Naking for
// the remaining lease costs one or two deliveries whatever AckWait and
// the lease are. A holder that finishes early acks the message (or, on a
// transient failure, naks it with a short delay, which replaces this
// one), so nothing waits longer than it must.
func retryLaterNakDelay(err error) time.Duration {
	delay, _ := retryLaterDelay(err)
	if delay <= 0 {
		delay = jsRetryLaterFallbackDelay
	}
	return min(max(delay, jsNakDelay), jsRetryLaterMaxDelay)
}

// ensureJetStream idempotently provisions the configured stream,
// remembering success so subsequent calls are lock-check cheap. Called
// eagerly by NewNATS when the connection is already up, and lazily by
// PublishRaw so a NATS that was down at boot (degrade-and-report mode)
// gets its stream created on first use after recovery. Only invoked
// when [NATSConfig.JetStream] was configured (b.js non-nil).
//
// Provisioning MERGES into an existing stream rather than replacing it
// (#5417): every binary and replica of a project provisions the same
// stream, and they need not agree on the subject list (a per-context
// binary knows only its own events; an old replica in a rolling deploy
// knows an older list). The existing stream's subjects are unioned with
// the local ones, and every stream setting this bus does not own is kept
// as the operator or another binary left it. A subject is therefore
// never removed by provisioning; drop one by hand (`nats stream edit`)
// once nothing publishes it. The cached ready flag is cleared by
// [NATSBus.resetJetStreamReady] when a publish, a consumer bind or the
// periodic check ([NATSBus.reconcileJetStreamSubjects]) proves the stream
// has gone or no longer captures a subject this bus owns.
//
// One attempt is bounded by jsProvisionTimeout even when ctx has no
// deadline, and returns errJSProvisionDeferred when it spent that time
// waiting on another instance's lease (#5929).
func (b *NATSBus) ensureJetStream(ctx context.Context) error {
	b.jsMu.Lock()
	defer b.jsMu.Unlock()
	if b.jsReady {
		return nil
	}
	if len(b.jsCfg.Subjects) == 0 {
		return fmt.Errorf("eventbus: JetStream stream %q has no subjects — nothing declares an event yet, so a raw publish cannot be persisted; regenerate after declaring events (the composition root passes the event registry's names)", b.jsCfg.Stream)
	}
	if err := b.provisionStream(ctx); err != nil {
		return fmt.Errorf("eventbus: create/update JetStream stream %q: %w", b.jsCfg.Stream, err)
	}
	b.jsReady = true
	return nil
}

// provisionStream creates the stream when it does not exist, or updates
// the existing one with the union of its subjects and this bus's. Caller
// holds jsMu.
//
// A create needs no lease: the broker refuses to create over a stream with a
// different configuration, so a create that loses a race with another
// instance (name already in use) falls through to the update path. An update
// replaces the whole configuration, so two instances that read the same
// stream would each drop the subjects the other added (#5929): it runs
// under the stream's lease and reads the stream again while holding it. A
// stream that already matches is not written at all, so an instance with
// nothing to add cannot overwrite a newer configuration.
func (b *NATSBus) provisionStream(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, jsProvisionTimeout)
	defer cancel()
	existing, found, err := b.lookupStream(ctx)
	if err != nil {
		return err
	}
	if !found {
		_, err := b.js.CreateStream(ctx, b.streamConfig(nil))
		if !errors.Is(err, jetstream.ErrStreamNameAlreadyInUse) {
			return err
		}
		// Another instance created it first: merge into theirs.
	} else if streamUnchanged(existing, b.streamConfig(&existing)) {
		return nil
	}
	return b.withJSLease(ctx, jsStreamLeaseKey(b.jsCfg.Stream), b.mergeStream)
}

// mergeStream reads the stream and writes the merged configuration if it
// differs, creating the stream if it has gone. A create that finds the name
// taken falls through to the merge once.
func (b *NATSBus) mergeStream(ctx context.Context) error {
	for attempt := 0; ; attempt++ {
		existing, found, err := b.lookupStream(ctx)
		if err != nil {
			return err
		}
		if !found {
			_, err = b.js.CreateStream(ctx, b.streamConfig(nil))
			if errors.Is(err, jetstream.ErrStreamNameAlreadyInUse) && attempt == 0 {
				continue
			}
			return err
		}
		want := b.streamConfig(&existing)
		if streamUnchanged(existing, want) {
			return nil
		}
		_, err = b.js.UpdateStream(ctx, want)
		return err
	}
}

// lookupStream returns the configured stream's current configuration; found
// is false when the stream does not exist.
func (b *NATSBus) lookupStream(ctx context.Context) (cfg jetstream.StreamConfig, found bool, err error) {
	s, err := b.js.Stream(ctx, b.jsCfg.Stream)
	switch {
	case errors.Is(err, jetstream.ErrStreamNotFound):
		return cfg, false, nil
	case err != nil:
		return cfg, false, err
	}
	return s.CachedInfo().Config, true, nil
}

// streamUnchanged reports whether want, built from existing by
// [NATSBus.streamConfig], changes none of the settings this bus owns.
func streamUnchanged(existing, want jetstream.StreamConfig) bool {
	return slices.Equal(existing.Subjects, want.Subjects) &&
		existing.Duplicates == want.Duplicates &&
		existing.MaxAge == want.MaxAge &&
		existing.MaxBytes == want.MaxBytes &&
		existing.Discard == want.Discard
}

// reconcileJetStreamLoop runs [NATSBus.reconcileJetStream] every interval
// until the bus closes or its connection is closed for good.
func (b *NATSBus) reconcileJetStreamLoop(every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-b.jsDone:
			return
		case <-ticker.C:
		}
		if b.nc.IsClosed() {
			return
		}
		b.reconcileJetStream()
	}
}

// reconcileJetStream compares the broker with what this bus provisioned and
// repairs the difference. It does nothing while the connection is down.
func (b *NATSBus) reconcileJetStream() {
	if b.nc.Status() != nats.CONNECTED {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), jsProvisionTimeout)
	defer cancel()
	b.reconcileJetStreamSubjects(ctx)
	b.reconcileJetStreamConsumers()
}

// reconcileJetStreamSubjects provisions the stream again when it no longer
// captures every subject this bus owns (#5929). A publish recovers only the
// subject it publishes ([NATSBus.PublishRaw]), so without this a stripped
// subject that this binary only subscribes to stayed uncaptured until a
// restart. Only a missing subject triggers a write: retention settings that
// differ between binaries are not fought over here.
func (b *NATSBus) reconcileJetStreamSubjects(ctx context.Context) {
	if len(b.jsCfg.Subjects) == 0 {
		return
	}
	existing, found, err := b.lookupStream(ctx)
	if err != nil {
		b.logger.Debug("eventbus: JetStream stream check failed — will check again",
			"stream", b.jsCfg.Stream,
			"err", err,
		)
		return
	}
	if found && len(unionSubjects(existing.Subjects, b.jsCfg.Subjects)) == len(existing.Subjects) {
		return
	}
	b.logger.Warn("eventbus: JetStream stream is missing or no longer captures every subject this service declares — provisioning it again",
		"stream", b.jsCfg.Stream,
		"stream_found", found,
	)
	b.resetJetStreamReady()
	if err := b.ensureJetStream(ctx); err != nil {
		b.logger.Warn("eventbus: JetStream stream could not be restored — will retry",
			"stream", b.jsCfg.Stream,
			"err", err,
		)
	}
}

// streamConfig builds the stream configuration this bus provisions. With
// existing == nil it is a fresh stream over the local subjects; otherwise
// it starts from the existing configuration (so settings this bus does not
// own survive) with the subjects unioned and the bus-owned settings
// applied.
func (b *NATSBus) streamConfig(existing *jetstream.StreamConfig) jetstream.StreamConfig {
	var cfg jetstream.StreamConfig
	if existing != nil {
		cfg = *existing
	}
	cfg.Name = b.jsCfg.Stream
	cfg.Subjects = unionSubjects(cfg.Subjects, b.jsCfg.Subjects)
	cfg.Duplicates = b.jsCfg.DedupWindow
	// Retention is bus-owned (#5418): every binary renders it from the
	// same .hexago.yaml jetstream_max_age, so it is applied, not merged.
	// An unset MaxAge applies unlimited retention, exactly what the
	// pre-#5418 CreateOrUpdateStream (which sent no MaxAge) did, so a
	// binary that has not opted in never bounds the stream.
	cfg.MaxAge = b.jsCfg.streamMaxAge()
	cfg.MaxBytes = b.jsCfg.MaxBytes
	cfg.Discard = jetstream.DiscardOld
	return cfg
}

// unionSubjects returns existing followed by every local subject it does
// not already capture, preserving order so an unchanged stream produces a
// byte-identical update.
//
// A local subject an existing one already matches under NATS wildcard
// rules is skipped, not appended (#5572): an operator may widen the stream
// by hand (`nats stream edit --subjects "orders.>"`), and nats-server
// rejects a stream whose own subjects overlap, so appending
// "orders.placed" next to "orders.>" failed the boot. The wildcard
// captures every publish to the skipped subject.
func unionSubjects(existing, local []string) []string {
	out := append([]string(nil), existing...)
	for _, s := range local {
		if !slices.ContainsFunc(out, func(have string) bool { return subjectCovers(have, s) }) {
			out = append(out, s)
		}
	}
	return out
}

// subjectCovers reports whether every subject matched by subject is also
// matched by pattern, under NATS wildcard rules: `*` matches exactly one
// token, `>` (last token only) one or more trailing tokens. For a literal
// subject that is "pattern matches subject"; a wildcard subject is covered
// only by a pattern at least as wide.
func subjectCovers(pattern, subject string) bool {
	pt := strings.Split(pattern, ".")
	st := strings.Split(subject, ".")
	for i, p := range pt {
		if p == ">" {
			return i < len(st)
		}
		if i >= len(st) {
			return false
		}
		switch {
		case p == "*":
			if st[i] == ">" {
				return false
			}
		case p != st[i]:
			return false
		}
	}
	return len(pt) == len(st)
}

// resetJetStreamReady clears the cached provisioning flag so the next
// [NATSBus.ensureJetStream] re-provisions (#5417). Called when the broker
// proves the cached state stale: a publish to a subject this bus owns got
// no stream response (the stream was deleted, or another replica stripped
// the subject), or a consumer bind found the stream gone.
func (b *NATSBus) resetJetStreamReady() {
	b.jsMu.Lock()
	b.jsReady = false
	b.jsMu.Unlock()
}

// ownsSubject reports whether subject is one of the stream subjects this
// bus provisions. Only those are worth re-provisioning for: a publish to
// any other subject cannot be fixed by merging this bus's subject list.
func (b *NATSBus) ownsSubject(subject string) bool {
	return slices.Contains(b.jsCfg.Subjects, subject)
}

// jsDurableName derives the durable-consumer name for one event under
// one queue group. Durable names may not contain whitespace, dots,
// wildcards, or path separators, so every character outside
// [A-Za-z0-9_-] is replaced with '_'. The queue group is part of the
// identity: distinct groups (e.g. two bounded contexts subscribing to
// the same subject, per the #3451 per-context qualification) get
// distinct durables and therefore each receive every message — unless
// their names differ only in what the replacement erases ("billing.eu"
// and "billing_eu", or group "a" with event "b_c" and group "a_b" with
// event "c"). Such a pair derives ONE name; the durable is labelled with
// its owner and the second claimant is refused (#5928,
// [NATSBus.claimJSConsumer]). Replicas sharing a group share one durable
// and load-balance — exactly the core queue-group semantics, but with
// replay. With an empty group the durable derives from the event name
// alone, which all replicas share: under JetStream there is no per-replica
// broadcast fan-out — set distinct NATS_QUEUE_GROUP values per replica if
// you genuinely need every replica to observe every message.
func jsDurableName(group, event string) string {
	base := event
	if group != "" {
		base = group + "_" + event
	}
	out := []byte(base)
	for i, c := range out {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '_', c == '-':
		default:
			out[i] = '_'
		}
	}
	return string(out)
}

// bindJSConsumerLoop binds the durable consumer for eventName, retrying
// every [jsRebindInterval] until it succeeds or the bus closes. The
// first attempt runs immediately, so on a reachable server the consumer
// is live within one round-trip of Subscribe; when NATS is down at boot
// (degrade-and-report mode) the loop keeps retrying and the consumer
// binds — and replays everything it missed — once the server recovers.
func (b *NATSBus) bindJSConsumerLoop(eventName string) {
	for {
		err := b.bindJSConsumer(eventName)
		if err == nil {
			return
		}
		var clash *jsClashError
		if errors.As(err, &clash) {
			// Retried quietly: only an operator can resolve it, and the
			// health check keeps reporting it (#5928).
			b.mu.Lock()
			changed := b.recordJSClashLocked(eventName, clash)
			b.mu.Unlock()
			if changed {
				b.logJSClash(eventName, clash)
			}
		} else {
			b.logger.Warn("eventbus: JetStream consumer bind failed — will retry",
				"event", eventName,
				"retry_in", jsRebindInterval,
				"err", err,
			)
		}
		select {
		case <-b.jsDone:
			return
		case <-time.After(jsRebindInterval):
		}
	}
}

// bindJSConsumer performs one durable-consumer bind attempt for
// eventName: ensure the stream exists, claim the durable
// ([NATSBus.claimJSConsumer], idempotent — every replica of a queue group
// converges on the same durable), then start consuming. On success the
// ConsumeContext is recorded for Close to stop; if the bus closed while the
// bind was in flight, the fresh consumer is stopped immediately instead. A
// durable that was deleted while this bus consumed it is not bound again
// ([NATSBus.loseJSConsumer]).
func (b *NATSBus) bindJSConsumer(eventName string) error {
	if b.isJSConsumerLost(eventName) {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), jsProvisionTimeout)
	defer cancel()
	if err := b.ensureJetStream(ctx); err != nil {
		return err
	}
	// Its own budget: provisioning may have waited on a lease.
	claimCtx, cancelClaim := context.WithTimeout(context.Background(), jsProvisionTimeout)
	defer cancelClaim()
	cons, err := b.claimJSConsumer(claimCtx, eventName, false)
	if err != nil {
		if errors.Is(err, jetstream.ErrStreamNotFound) {
			// The stream was deleted after this bus provisioned it: clear
			// the cached flag so the rebind loop's next attempt recreates
			// it rather than failing here forever (#5417).
			b.resetJetStreamReady()
		}
		return fmt.Errorf("eventbus: create/update JetStream consumer for %q: %w", eventName, err)
	}
	// The heartbeat (#5553) paces itself on the consumer's EFFECTIVE
	// AckWait: the server fills in its default when the config leaves it
	// zero, and the bound consumer reports what it applied.
	ackWait := b.jsCfg.AckWait
	if info := cons.CachedInfo(); info != nil && info.Config.AckWait > 0 {
		ackWait = info.Config.AckWait
	}
	if ackWait <= 0 {
		ackWait = natsServerAckWait
	}
	// On this report the client stops the consume for good, so it would not
	// read a consumer created again under the name either.
	onConsumeError := jetstream.ConsumeErrHandler(func(_ jetstream.ConsumeContext, err error) {
		if errors.Is(err, jetstream.ErrConsumerDeleted) {
			b.loseJSConsumer(eventName)
		}
	})
	cc, err := cons.Consume(b.makeJSMsgHandler(eventName, ackWait), onConsumeError)
	if err != nil {
		return fmt.Errorf("eventbus: start JetStream consume for %q: %w", eventName, err)
	}
	b.mu.Lock()
	select {
	case <-b.jsDone:
		// Close won the race — do not leave a live consumer behind.
		b.mu.Unlock()
		cc.Stop()
		return nil
	default:
	}
	if b.jsLost[eventName] {
		// Deleted before the bind was recorded.
		b.mu.Unlock()
		cc.Stop()
		return nil
	}
	b.jsConsumers[eventName] = cc
	delete(b.jsBinding, eventName)
	delete(b.jsClashes, eventName)
	delete(b.jsUnlabelledSince, eventName)
	delete(b.jsMissed, eventName)
	b.mu.Unlock()
	return nil
}

// makeJSMsgHandler builds the durable-consumer callback for eventName:
// it dispatches through the same decode/propagation path as the
// core-NATS handler ([NATSBus.dispatchWire]) and translates the outcome
// into the explicit-ack protocol —
//
//   - nil (every handler succeeded)       → Ack
//   - permanent (undecodable / expired)   → Term (never redelivered;
//     retrying identical bytes forever is a poison loop — the
//     application-level "reject with a Failed announcement" path is
//     unchanged: a handler that decides an event is a business-level
//     reject announces Failed and returns nil, which acks)
//   - retry-later ([ErrRetryLater], #5116)  → Nak with the handler's
//     delay hint, bounded by [retryLaterNakDelay] — an in-flight
//     duplicate is never Acked as if it were done
//   - anything else (transient handler)   → Nak with [transientNakDelay]:
//     1s doubling per delivery up to [jsNakBackoffMax] (#5419)
//
// Every nak spends one delivery of the consumer's MaxDeliver budget
// ([DefaultJetStreamMaxDeliver] unless configured). The attempt that
// reaches it is logged at Error with the stream sequence: the broker will
// not redeliver the message, which stays in the stream for inspection.
//
// While the handlers run, an in-progress heartbeat ([startJSHeartbeat],
// #5553) resets the broker's ack-wait timer every ackWait/2, up to the
// bus's handler timeout, so a handler slower than AckWait is not
// redelivered mid-flight (each such redelivery used to spend a delivery
// on a retry-later nak). The heartbeat stops before the outcome is sent.
//
// A failed Ack is logged and left to the broker: the message redelivers
// after AckWait and the consumer-idempotency layer collapses the
// duplicate dispatch (at-least-once, by construction).
func (b *NATSBus) makeJSMsgHandler(eventName string, ackWait time.Duration) jetstream.MessageHandler {
	return func(m jetstream.Msg) {
		// The metadata comes from the reply subject: the delivery count
		// drives the nak backoff and the exhaustion report (#5419), and
		// the stored timestamp is the instant the signed tenant token is
		// judged at (#5113). nats-server builds that subject, but anyone
		// allowed to publish to the consumer's inbox can forge it, so
		// extractVerifiedTenantID uses the timestamp only inside the
		// redelivery horizon. nil on a malformed reply subject: the
		// delays fall back to the floor and the token is judged at
		// consume time.
		meta, _ := m.Metadata()
		var storedAt time.Time
		if meta != nil {
			storedAt = meta.Timestamp
		}
		err := func() error {
			defer startJSHeartbeat(m.InProgress, ackWait, b.handlerTimeout, b.logger, eventName)()
			return b.dispatchWire(eventName, m.Headers(), m.Data(), storedAt)
		}()
		switch {
		case err == nil:
			if ackErr := m.Ack(); ackErr != nil {
				b.logger.Warn("eventbus: JetStream ack failed — message will redeliver after ack-wait",
					"event", eventName,
					"err", ackErr,
				)
			}
		case errors.Is(err, errPermanentDelivery):
			if termErr := m.Term(); termErr != nil {
				b.logger.Warn("eventbus: JetStream term failed",
					"event", eventName,
					"err", termErr,
				)
			}
		default:
			var delivered uint64
			if meta != nil {
				delivered = meta.NumDelivered
			}
			var delay time.Duration
			if errors.Is(err, ErrRetryLater) {
				// A mixed join (a real handler error plus a retry-later)
				// takes this branch too, with the largest delay hint: the
				// message must come back either way, and the retry-later
				// holder needs at least its hinted wait.
				delay = retryLaterNakDelay(err)
			} else {
				// Transient handler failure: back off per delivery (#5419)
				// so a long outage does not burn MaxDeliver in seconds.
				delay = transientNakDelay(delivered)
			}
			if md := b.jsCfg.MaxDeliver; md > 0 && delivered >= uint64(md) {
				// The broker will not redeliver after this attempt. The
				// message stays in the stream; say so loudly, with the
				// sequence an operator needs to find it (#5419).
				attrs := []any{
					"event", eventName,
					"num_delivered", delivered,
					"max_deliver", md,
					"err", err,
				}
				if meta != nil {
					attrs = append(attrs, "stream", meta.Stream, "stream_seq", meta.Sequence.Stream, "consumer", meta.Consumer)
				}
				msg := "eventbus: JetStream delivery attempts exhausted — the message will not be redelivered and stays in the stream for inspection"
				if onlyRetryLater(err) {
					// Every handler deferred this attempt: the event was
					// never processed, unlike a handler that kept failing.
					msg = "eventbus: JetStream delivery attempts exhausted while the event was still deferred (retry later) — it was never processed, will not be redelivered, and stays in the stream for inspection"
				}
				var seq uint64
				if meta != nil {
					seq = meta.Sequence.Stream
				}
				b.reportExhausted(eventName, msg, attrs, seq)
			}
			if nakErr := m.NakWithDelay(delay); nakErr != nil {
				b.logger.Warn("eventbus: JetStream nak failed — message will redeliver after ack-wait",
					"event", eventName,
					"err", nakErr,
				)
			}
		}
	}
}

// exhaustLogInterval is the least time between two "delivery attempts
// exhausted" Error logs for the same event (#5601). The line is rare in
// honest operation (one per message that outlives MaxDeliver), but the
// delivery count comes from the reply subject, which a principal allowed
// to publish to the consumer's inbox can forge: without a limit that
// principal could write one Error line per forged message. The nak itself
// is unchanged and still sent every time.
const exhaustLogInterval = time.Minute

// exhaustLogMaxKeys bounds the limiter's memory (an event name per key;
// the names are the bus's own subscriptions, so this is only a guard).
const exhaustLogMaxKeys = 1024

// exhaustHeldMsg is the line that reports exhaustions the limiter held
// back when no later exhaustion line came to carry them (#5601). It keeps
// the "JetStream delivery attempts exhausted" text operators alert on.
const exhaustHeldMsg = "eventbus: JetStream delivery attempts exhausted for more messages than were logged (one line per event per minute) — they will not be redelivered and stay in the stream for inspection"

// exhaustLogLimiter rate-limits the exhaustion log per event name and
// keeps what it holds back observable (#5601): the count and the stream
// sequences of the suppressed exhaustions are reported on the next line
// for the event or, when none comes within the interval, by a flush armed
// for the end of the interval, whichever comes first, and at Close. The
// zero value is ready to use.
type exhaustLogLimiter struct {
	mu     sync.Mutex
	events map[string]*exhaustLogEvent
}

// exhaustLogEvent is the limiter's state for one event name.
type exhaustLogEvent struct {
	// last is when the event's last exhaustion line was written.
	last time.Time
	// held is what was suppressed since then.
	held heldExhaustions
	// gen identifies the flush armed for held; stop cancels it (nil when
	// none is armed).
	gen  uint64
	stop func() bool
}

// heldExhaustions is what the limiter held back for one event: how many
// exhaustion lines, and the stream sequences of the first and last of
// them (0 for a delivery without metadata). The bound is the count and two
// numbers per event, however long the burst.
type heldExhaustions struct {
	count             int
	firstSeq, lastSeq uint64
}

// add counts one suppressed exhaustion at stream sequence seq.
func (h *heldExhaustions) add(seq uint64) {
	if h.count == 0 {
		h.firstSeq = seq
	}
	h.lastSeq = seq
	h.count++
}

// attrs returns h as log attributes.
func (h heldExhaustions) attrs() []any {
	a := []any{"suppressed", h.count}
	if h.firstSeq != 0 || h.lastSeq != 0 {
		a = append(a, "first_suppressed_stream_seq", h.firstSeq, "last_suppressed_stream_seq", h.lastSeq)
	}
	return a
}

// allow reports whether the exhaustion line for event (a message at stream
// sequence seq) may be written at now. When it may, held is what was
// suppressed since the event's previous line, and any flush armed for it
// is cancelled, since this line reports it. When it may not, the
// exhaustion is counted, and the first one counted since the last line
// arms a flush through arm, due when the interval ends, so the count is
// reported even if no later exhaustion comes.
//
// The memory bound: a new event past exhaustLogMaxKeys first drops events
// with nothing held; if every tracked event still holds a count (its flush
// armed), the new one is logged untracked (unthrottled) rather than losing
// a count.
func (l *exhaustLogLimiter) allow(event string, now time.Time, seq uint64, arm func(d time.Duration, gen uint64) (stop func() bool)) (ok bool, held heldExhaustions) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.events == nil {
		l.events = make(map[string]*exhaustLogEvent)
	}
	e := l.events[event]
	switch {
	case e == nil:
		if len(l.events) >= exhaustLogMaxKeys {
			for name, other := range l.events {
				if other.held.count == 0 {
					delete(l.events, name)
				}
			}
		}
		if len(l.events) >= exhaustLogMaxKeys {
			return true, heldExhaustions{}
		}
		e = &exhaustLogEvent{}
		l.events[event] = e
	case now.Sub(e.last) < exhaustLogInterval:
		e.held.add(seq)
		if e.held.count == 1 {
			e.gen++
			e.stop = arm(e.last.Add(exhaustLogInterval).Sub(now), e.gen)
		}
		return false, heldExhaustions{}
	}
	e.last = now
	held = e.held
	e.held = heldExhaustions{}
	if e.stop != nil {
		e.stop()
		e.stop = nil
	}
	return true, held
}

// take returns and clears what is held for event, if the flush identified
// by gen is still the one armed for it; it is what that flush runs. A
// flush overtaken by a later exhaustion line (which reported the count)
// finds a newer generation, or nothing held, and reports nothing.
func (l *exhaustLogLimiter) take(event string, gen uint64) heldExhaustions {
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.events[event]
	if e == nil || e.gen != gen {
		return heldExhaustions{}
	}
	held := e.held
	e.held = heldExhaustions{}
	e.stop = nil
	return held
}

// drain returns and clears everything held, cancelling every armed flush.
func (l *exhaustLogLimiter) drain() map[string]heldExhaustions {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out map[string]heldExhaustions
	for name, e := range l.events {
		if e.stop != nil {
			e.stop()
			e.stop = nil
		}
		if e.held.count == 0 {
			continue
		}
		if out == nil {
			out = make(map[string]heldExhaustions)
		}
		out[name] = e.held
		e.held = heldExhaustions{}
	}
	return out
}

// reportExhausted writes the "delivery attempts exhausted" Error line for
// a message of event at stream sequence seq, at most once per event per
// exhaustLogInterval (#5601). A suppressed line is counted and reported
// with the next one written, or by the flush armed for the end of the
// interval, or at Close, whichever comes first.
func (b *NATSBus) reportExhausted(event, msg string, attrs []any, seq uint64) {
	ok, held := b.jsExhaust.allow(event, b.exhaustNow(), seq, func(d time.Duration, gen uint64) func() bool {
		return b.exhaustAfter(d, func() { b.flushExhausted(event, gen) })
	})
	if !ok {
		return
	}
	if held.count > 0 {
		attrs = append(attrs, held.attrs()...)
	}
	b.logger.Error(msg, attrs...)
}

// flushExhausted reports what the limiter held for event when the flush
// gen armed at the first suppression is due and no later exhaustion line
// has reported it.
func (b *NATSBus) flushExhausted(event string, gen uint64) {
	if held := b.jsExhaust.take(event, gen); held.count > 0 {
		b.logHeldExhaustions(event, held)
	}
}

// flushAllExhausted reports everything the limiter still holds and
// cancels the armed flushes (Close).
func (b *NATSBus) flushAllExhausted() {
	for event, held := range b.jsExhaust.drain() {
		b.logHeldExhaustions(event, held)
	}
}

// logHeldExhaustions writes the line for held exhaustions of event.
func (b *NATSBus) logHeldExhaustions(event string, held heldExhaustions) {
	attrs := append([]any{"event", event}, held.attrs()...)
	if b.jsCfg != nil {
		attrs = append(attrs, "stream", b.jsCfg.Stream, "max_deliver", b.jsCfg.MaxDeliver)
	}
	b.logger.Error(exhaustHeldMsg, attrs...)
}

// exhaustNow is the clock the exhaustion limiter reads: jsExhaustClock when
// a test set it, else the wall clock.
func (b *NATSBus) exhaustNow() time.Time {
	if b.jsExhaustClock != nil {
		return b.jsExhaustClock()
	}
	return time.Now()
}

// exhaustAfter schedules f after d for the exhaustion limiter's flush and
// returns its cancel: jsExhaustAfter when a test set it, else
// time.AfterFunc.
func (b *NATSBus) exhaustAfter(d time.Duration, f func()) func() bool {
	if b.jsExhaustAfter != nil {
		return b.jsExhaustAfter(d, f)
	}
	return time.AfterFunc(d, f).Stop
}

// stopJetStreamConsumers stops every live durable consumer and signals
// pending rebind loops to exit. Called by Close before the connection
// drain; a no-op when the bus has no JetStream configuration. Safe to
// call more than once.
func (b *NATSBus) stopJetStreamConsumers() {
	// Report the exhaustion lines the rate limiter still holds (#5601):
	// the process may exit before their flush is due.
	b.flushAllExhausted()
	if b.js == nil {
		return
	}
	b.mu.Lock()
	select {
	case <-b.jsDone:
	default:
		close(b.jsDone)
	}
	ccs := make([]jetstream.ConsumeContext, 0, len(b.jsConsumers))
	for _, cc := range b.jsConsumers {
		ccs = append(ccs, cc)
	}
	b.jsConsumers = make(map[string]jetstream.ConsumeContext)
	b.mu.Unlock()
	for _, cc := range ccs {
		cc.Stop()
	}
}
