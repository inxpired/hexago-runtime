package eventbus

// jetstream_durable.go — who owns a durable consumer (#5928).
//
// A durable's name (jsDurableName) writes every punctuation character as
// '_', so different (queue group, event) pairs can derive one name and
// would then split one consumer's messages and overwrite each other's
// filter. The names are kept, so that no healthy consumer is renamed and
// replays history; instead each durable is labelled, in its consumer
// metadata, with the pair that owns it, and a second claimant is refused.

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// The consumer-metadata keys that label a durable with its owner. Consumer
// metadata needs nats-server 2.10 or newer.
const (
	jsGroupMetadataKey = "hexago.queue_group"
	jsEventMetadataKey = "hexago.event"
)

// errJSConsumerGone is the periodic check finding, while it repairs a durable,
// that there is none left to repair.
var errJSConsumerGone = errors.New("eventbus: JetStream durable consumer is gone")

// jsDurableOwner is the pair a durable consumer belongs to.
type jsDurableOwner struct{ group, event string }

// jsOwnerOf returns the owner a consumer is labelled with; labelled is false
// for a consumer an earlier runtime created or last updated.
func jsOwnerOf(info *jetstream.ConsumerInfo) (owner jsDurableOwner, labelled bool) {
	event, ok := info.Config.Metadata[jsEventMetadataKey]
	if !ok {
		return jsDurableOwner{}, false
	}
	return jsDurableOwner{group: info.Config.Metadata[jsGroupMetadataKey], event: event}, true
}

// jsClashError refuses a durable consumer another queue group or event owns.
// The bus reports it through [NATSBus.HealthCheck] until a bind succeeds.
type jsClashError struct {
	stream, durable string
	owner, claimant jsDurableOwner
}

// Error names both claimants and what the operator can change.
func (e *jsClashError) Error() string {
	remedy := "rename this service's queue group (NATS_QUEUE_GROUP) so that it derives another name; the new durable replays the history the stream still holds"
	if e.owner.group == e.claimant.group {
		remedy = "rename one of the two events"
	}
	return fmt.Sprintf("eventbus: JetStream durable consumer %q on stream %q belongs to queue group %q for event %q, so queue group %q is refused it for event %q and receives nothing (punctuation in a durable name becomes '_', so both derive this one): %s, or, if the owner is retired, delete the consumer",
		e.durable, e.stream, e.owner.group, e.owner.event, e.claimant.group, e.claimant.event, remedy)
}

// checkJSOwner returns the refusal for eventName when info is labelled with
// another owner, and nil when it is this bus's or unlabelled.
func (b *NATSBus) checkJSOwner(info *jetstream.ConsumerInfo, eventName string) error {
	mine := jsDurableOwner{group: b.queueGroup, event: eventName}
	owner, labelled := jsOwnerOf(info)
	if !labelled || owner == mine {
		return nil
	}
	return &jsClashError{
		stream:   b.jsCfg.Stream,
		durable:  jsDurableName(b.queueGroup, eventName),
		owner:    owner,
		claimant: mine,
	}
}

// jsConsumerConfig is the durable consumer this bus wants for eventName,
// labelled as its own.
func (b *NATSBus) jsConsumerConfig(eventName string) jetstream.ConsumerConfig {
	return jetstream.ConsumerConfig{
		Durable:       jsDurableName(b.queueGroup, eventName),
		FilterSubject: eventName,
		AckPolicy:     jetstream.AckExplicitPolicy,
		AckWait:       b.jsCfg.AckWait,
		MaxDeliver:    b.jsCfg.MaxDeliver,
		// DeliverAll: a durable created for the first time starts from
		// the beginning of the stream, so events published before the
		// consumer ever existed (e.g. during a deploy that added the
		// subscriber) are replayed rather than skipped. An existing
		// durable resumes from its ack floor regardless. The beginning
		// is bounded by the stream's retention (JetStreamConfig.MaxAge,
		// #5418): a NEW durable — a new subscribing context, a renamed
		// NATS_QUEUE_GROUP — replays up to MaxAge of history, which is
		// why MaxAge should stay within the idempotency TTL.
		DeliverPolicy: jetstream.DeliverAllPolicy,
		Metadata: map[string]string{
			jsGroupMetadataKey: b.queueGroup,
			jsEventMetadataKey: eventName,
		},
	}
}

// lookupJSConsumer returns the named consumer's info; found is false when it
// does not exist.
func (b *NATSBus) lookupJSConsumer(ctx context.Context, name string) (info *jetstream.ConsumerInfo, found bool, err error) {
	cons, err := b.js.Consumer(ctx, b.jsCfg.Stream, name)
	switch {
	case errors.Is(err, jetstream.ErrConsumerNotFound):
		return nil, false, nil
	case err != nil:
		return nil, false, err
	}
	return cons.CachedInfo(), true, nil
}

// jsLookupDenied reports whether the server has refused this connection a
// consumer lookup on the stream. The request itself only times out; the
// refusal arrives as the connection's permissions violation.
func (b *NATSBus) jsLookupDenied() bool {
	err := b.nc.LastError()
	return errors.Is(err, nats.ErrPermissionViolation) &&
		strings.Contains(err.Error(), "$JS.API.CONSUMER.INFO."+b.jsCfg.Stream+".")
}

// noteJSLookupDenied latches that this account may not look consumers up,
// and warns the first time. A refused lookup waits out its whole budget and
// logs a permissions violation, so once latched none is sent: later binds
// skip the ownership check and the periodic check leaves the consumers alone
// until the bus is restarted.
func (b *NATSBus) noteJSLookupDenied(err error) {
	if b.jsLookupIsDenied.CompareAndSwap(false, true) {
		b.logger.Warn("eventbus: JetStream consumer lookup denied — binding without the durable-name ownership check, so two queue groups or events that share a durable name are not detected, and the periodic check cannot find a deleted consumer; allow publish on $JS.API.CONSUMER.INFO for the stream and restart (logged once per bus)",
			"stream", b.jsCfg.Stream,
			"err", err,
		)
	}
}

// claimJSConsumer creates or updates the durable consumer for eventName and
// returns it. With restore set (the periodic check repairing a durable this
// bus is consuming) it only updates: a consumer that has gone is not created,
// and the error satisfies [isJSConsumerGone]. It returns a *jsClashError,
// writing nothing, when the durable belongs to another queue group or event:
//
//   - no consumer: create it. The broker creates atomically, so of two
//     claimants racing here one is told the consumer exists and reads it;
//   - labelled with this pair: update it;
//   - labelled with another: refuse;
//   - unlabelled (from an earlier runtime): the first claimant to label it
//     keeps it ([NATSBus.claimUnlabelledJSConsumer]).
//
// An unlabelled durable this bus has already been refused is left alone for
// a while ([NATSBus.holdOffJSClaim]). An account that may not look consumers
// up gets the consumer without any of these checks, as before them, and the
// bus warns once.
func (b *NATSBus) claimJSConsumer(ctx context.Context, eventName string, restore bool) (jetstream.Consumer, error) {
	cfg := b.jsConsumerConfig(eventName)
	write := b.js.CreateOrUpdateConsumer
	if restore {
		write = b.js.UpdateConsumer
	}
	if b.jsLookupIsDenied.Load() {
		return write(ctx, b.jsCfg.Stream, cfg)
	}
	for attempt := 0; ; attempt++ {
		info, found, err := b.lookupJSConsumer(ctx, cfg.Durable)
		switch {
		case err != nil && b.jsLookupDenied():
			b.noteJSLookupDenied(err)
			// The refused lookup spent ctx waiting for an answer.
			fresh, cancel := context.WithTimeout(context.WithoutCancel(ctx), jsProvisionTimeout)
			defer cancel()
			return write(fresh, b.jsCfg.Stream, cfg)
		case err != nil:
			return nil, err
		case !found && restore:
			return nil, errJSConsumerGone
		case !found:
			b.forgetJSUnlabelled(eventName)
			cons, err := b.js.CreateConsumer(ctx, b.jsCfg.Stream, cfg)
			if errors.Is(err, jetstream.ErrConsumerExists) && attempt == 0 {
				continue
			}
			if err != nil {
				return nil, err
			}
			b.noteJSLabels(cons)
			return cons, nil
		}
		if _, labelled := jsOwnerOf(info); !labelled {
			if err := b.holdOffJSClaim(eventName); err != nil {
				return nil, err
			}
			return b.claimUnlabelledJSConsumer(ctx, eventName, cfg, write)
		}
		b.forgetJSUnlabelled(eventName)
		if err := b.checkJSOwner(info, eventName); err != nil {
			return nil, err
		}
		return write(ctx, b.jsCfg.Stream, cfg)
	}
}

// holdOffJSClaim returns the recorded refusal of eventName while its
// durable, now unlabelled, must be left to the owner this bus was refused
// for: an instance on an earlier runtime removes the label when it binds,
// and a running owner puts it back within one reconcile interval, while the
// refused claimant retries far more often. A durable seen unlabelled for two
// intervals is taken as free. It returns nil when this bus was never refused
// the event.
func (b *NATSBus) holdOffJSClaim(eventName string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	clash, refused := b.jsClashes[eventName]
	if !refused {
		return nil
	}
	since, seen := b.jsUnlabelledSince[eventName]
	if !seen {
		if b.jsUnlabelledSince == nil {
			b.jsUnlabelledSince = make(map[string]time.Time)
		}
		since = time.Now()
		b.jsUnlabelledSince[eventName] = since
	}
	if time.Since(since) < 2*b.jsCfg.reconcileEvery {
		return &clash
	}
	return nil
}

// forgetJSUnlabelled ends eventName's hold-off: its durable was seen
// labelled, or gone.
func (b *NATSBus) forgetJSUnlabelled(eventName string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.jsUnlabelledSince, eventName)
}

// claimUnlabelledJSConsumer labels an existing, unlabelled durable as this
// bus's. The broker cannot compare-and-set a consumer's configuration, so
// the claim is a read followed by an update under a lease
// ([NATSBus.withJSLease]), and the label is read back in case the lease was
// unavailable. write is the claim's consumer write: create-or-update for a
// bind, update only for a repair.
func (b *NATSBus) claimUnlabelledJSConsumer(
	ctx context.Context,
	eventName string,
	cfg jetstream.ConsumerConfig,
	write func(context.Context, string, jetstream.ConsumerConfig) (jetstream.Consumer, error),
) (jetstream.Consumer, error) {
	if b.jsLabelsUnsupported.Load() {
		return write(ctx, b.jsCfg.Stream, cfg)
	}
	// Two of this bus's own events can share the name too; without the
	// lease only this keeps their claims apart.
	lock, _ := b.jsClaimLocks.LoadOrStore(cfg.Durable, &sync.Mutex{})
	mu := lock.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()
	var cons jetstream.Consumer
	err := b.withJSLease(ctx, jsConsumerLeaseKey(b.jsCfg.Stream, cfg.Durable), func(ctx context.Context) error {
		info, found, err := b.lookupJSConsumer(ctx, cfg.Durable)
		if err != nil {
			return err
		}
		if found {
			if err := b.checkJSOwner(info, eventName); err != nil {
				return err
			}
		}
		cons, err = write(ctx, b.jsCfg.Stream, cfg)
		if err != nil {
			return err
		}
		b.noteJSLabels(cons)
		info, found, err = b.lookupJSConsumer(ctx, cfg.Durable)
		if err != nil || !found {
			return err
		}
		return b.checkJSOwner(info, eventName)
	})
	if err != nil {
		return nil, err
	}
	return cons, nil
}

// noteJSLabels warns once when the server dropped the owner label from a
// consumer this bus just wrote: ownership cannot be checked there.
func (b *NATSBus) noteJSLabels(cons jetstream.Consumer) {
	info := cons.CachedInfo()
	if info == nil {
		return
	}
	if _, labelled := jsOwnerOf(info); labelled {
		return
	}
	if b.jsLabelsUnsupported.CompareAndSwap(false, true) {
		b.logger.Warn("eventbus: the NATS server does not keep consumer metadata (nats-server 2.10 or newer is needed) — two queue groups or events that share a durable name are not detected",
			"stream", b.jsCfg.Stream,
			"server_version", b.nc.ConnectedServerVersion(),
		)
	}
}

// reconcileJetStreamConsumers checks that every durable this bus is
// consuming still exists and is still labelled as its own. A durable that has
// gone (deleted with its stream, or by an operator) is not created again: at
// the second such answer in a row (a check that gets no answer does not reset
// the count), the bus gives it up and fails its
// health check until a restart ([NATSBus.missJSConsumer]). An instance on an earlier runtime removes the
// label (and may change the filter) when it binds, which is put back; a
// durable now labelled as another's — two claimants that both bound without
// the lease, or a deleted consumer someone else recreated — is given up and
// reported as a clash. An account that may not look consumers up is not
// checked.
func (b *NATSBus) reconcileJetStreamConsumers() {
	b.mu.RLock()
	events := slices.Sorted(maps.Keys(b.jsConsumers))
	b.mu.RUnlock()
	for _, event := range events {
		if b.jsLookupIsDenied.Load() {
			return
		}
		b.reconcileJetStreamConsumer(event)
	}
}

func (b *NATSBus) reconcileJetStreamConsumer(eventName string) {
	ctx, cancel := context.WithTimeout(context.Background(), jsProvisionTimeout)
	defer cancel()
	info, found, err := b.lookupJSConsumer(ctx, jsDurableName(b.queueGroup, eventName))
	switch {
	case isJSConsumerGone(err):
		b.missJSConsumer(eventName)
		return
	case err != nil:
		if b.jsLookupDenied() {
			b.noteJSLookupDenied(err)
		}
		return
	case !found:
		b.missJSConsumer(eventName)
		return
	}
	b.foundJSConsumer(eventName)
	if b.jsLabelsUnsupported.Load() {
		return
	}
	if _, labelled := jsOwnerOf(info); labelled && info.Config.FilterSubject == eventName && b.checkJSOwner(info, eventName) == nil {
		return
	}
	_, err = b.claimJSConsumer(ctx, eventName, true)
	var clash *jsClashError
	switch {
	case errors.As(err, &clash):
		b.refuseJSConsumer(eventName, clash)
	case isJSConsumerGone(err):
		b.missJSConsumer(eventName)
	case err != nil:
		b.logger.Warn("eventbus: JetStream consumer could not be restored — will retry",
			"event", eventName,
			"err", err,
		)
	}
}

// isJSConsumerGone reports whether err, from a lookup or a repair of a durable,
// proves that it no longer exists: it, or the stream that held it, is gone.
func isJSConsumerGone(err error) bool {
	return errors.Is(err, errJSConsumerGone) ||
		errors.Is(err, jetstream.ErrConsumerDoesNotExist) ||
		errors.Is(err, jetstream.ErrStreamNotFound)
}

// missJSConsumer takes the periodic check's answer that eventName's durable
// does not exist. One such answer changes nothing: the bus stays bound and
// healthy and creates no consumer. A second one, with no check in between that
// found the durable, gives it up ([NATSBus.loseJSConsumer]). A check that got
// no answer (a timeout, an unavailable broker) counts neither way. It does
// nothing for an event that is not bound.
func (b *NATSBus) missJSConsumer(eventName string) {
	b.mu.Lock()
	if _, bound := b.jsConsumers[eventName]; !bound {
		b.mu.Unlock()
		return
	}
	again := b.jsMissed[eventName]
	if !again {
		if b.jsMissed == nil {
			b.jsMissed = make(map[string]bool)
		}
		b.jsMissed[eventName] = true
	}
	b.mu.Unlock()
	if again {
		b.loseJSConsumer(eventName)
		return
	}
	b.logger.Warn("eventbus: JetStream durable consumer not found — if the next answer says so too, it is given up",
		"event", eventName,
		"durable", jsDurableName(b.queueGroup, eventName),
		"stream", b.jsCfg.Stream,
	)
}

// foundJSConsumer forgets an earlier answer that eventName's durable did not
// exist.
func (b *NATSBus) foundJSConsumer(eventName string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.jsMissed, eventName)
}

// loseJSConsumer records that eventName's durable was deleted while this bus
// consumed it. The bus stops consuming it and does not bind it again, even if
// something else creates a consumer under the same name: the health check
// fails until the process restarts. It does nothing when the bus is closing or
// the loss is already recorded.
func (b *NATSBus) loseJSConsumer(eventName string) {
	b.mu.Lock()
	select {
	case <-b.jsDone:
		b.mu.Unlock()
		return
	default:
	}
	if b.jsLost[eventName] {
		b.mu.Unlock()
		return
	}
	if b.jsLost == nil {
		b.jsLost = make(map[string]bool)
	}
	b.jsLost[eventName] = true
	cc := b.jsConsumers[eventName]
	delete(b.jsConsumers, eventName)
	delete(b.jsBinding, eventName)
	delete(b.jsClashes, eventName)
	delete(b.jsUnlabelledSince, eventName)
	delete(b.jsMissed, eventName)
	b.mu.Unlock()
	if cc != nil {
		cc.Stop()
	}
	b.logger.Error("eventbus: JetStream durable consumer deleted — the NATS health check fails until the app is restarted",
		"event", eventName,
		"err", b.jsLostError(eventName),
	)
}

// isJSConsumerLost reports whether eventName's durable was deleted while this
// bus consumed it.
func (b *NATSBus) isJSConsumerLost(eventName string) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.jsLost[eventName]
}

// jsLostError names the durable deleted under eventName's subscriber and what
// the operator has to do.
func (b *NATSBus) jsLostError(eventName string) error {
	return fmt.Errorf("eventbus: JetStream durable consumer %q on stream %q was deleted while this service consumed event %q: it is not created again here and the subscriber receives nothing — restart the app (a consumer created anew reads the history the stream still holds from the start)",
		jsDurableName(b.queueGroup, eventName), b.jsCfg.Stream, eventName)
}

// jsLostErr joins the errors of the events whose durable was deleted, in event
// order; nil when there are none.
func (b *NATSBus) jsLostErr() error {
	b.mu.RLock()
	defer b.mu.RUnlock()
	var errs []error
	for _, event := range slices.Sorted(maps.Keys(b.jsLost)) {
		errs = append(errs, b.jsLostError(event))
	}
	return errors.Join(errs...)
}

// refuseJSConsumer stops consuming a durable another owner now holds,
// records the clash and goes back to retrying the bind. It does nothing when
// the bus is closing or the event is not bound.
func (b *NATSBus) refuseJSConsumer(eventName string, clash *jsClashError) {
	b.mu.Lock()
	select {
	case <-b.jsDone:
		b.mu.Unlock()
		return
	default:
	}
	cc, bound := b.jsConsumers[eventName]
	if !bound {
		b.mu.Unlock()
		return
	}
	delete(b.jsConsumers, eventName)
	delete(b.jsMissed, eventName)
	b.jsBinding[eventName] = true
	b.recordJSClashLocked(eventName, clash)
	b.mu.Unlock()
	cc.Stop()
	b.logJSClash(eventName, clash)
	go b.bindJSConsumerLoop(eventName)
}

// logJSClash writes the Error line for a refused durable.
func (b *NATSBus) logJSClash(eventName string, clash *jsClashError) {
	b.logger.Error("eventbus: JetStream durable consumer refused — the NATS health check fails until this is resolved",
		"event", eventName,
		"err", clash,
	)
}

// recordJSClashLocked remembers the clash for eventName and reports whether
// it is new or changed. The caller holds mu.
func (b *NATSBus) recordJSClashLocked(eventName string, clash *jsClashError) bool {
	if old, ok := b.jsClashes[eventName]; ok && old == *clash {
		return false
	}
	if b.jsClashes == nil {
		b.jsClashes = make(map[string]jsClashError)
	}
	b.jsClashes[eventName] = *clash
	return true
}

// jsClashErr joins the clashes of the events this bus is refused, in event
// order; nil when there are none.
func (b *NATSBus) jsClashErr() error {
	b.mu.RLock()
	defer b.mu.RUnlock()
	var errs []error
	for _, event := range slices.Sorted(maps.Keys(b.jsClashes)) {
		clash := b.jsClashes[event]
		errs = append(errs, &clash)
	}
	return errors.Join(errs...)
}
