package eventbus

import (
	"context"
	"fmt"

	"github.com/inxpired/hexago-runtime/intersvcauth"
)

// LocalRawBus wraps a [LocalBus] with a [Registry] so the result
// additionally satisfies the transactional-outbox relay's narrow
// raw-publish seam
// (github.com/inxpired/hexago-runtime/outbox.RawPublisher) for the
// in-process case: LocalBus satisfies it by decoding through a Registry.
//
// # Why a distinct wrapper type, not a method on *LocalBus directly
//
// A plain *LocalBus (returned by [New]) carries no Registry — the
// generated composition root's default `busTransport =
// eventbus.New(logger)` for a `--delivery outbox` project has no
// registry to decode with at that call site (the registry it DOES have
// is threaded straight into the outboxRelayPublisher shim instead). If
// PublishRaw were added directly to *LocalBus, EVERY *LocalBus would
// satisfy outbox.RawPublisher regardless of whether a Registry is
// actually attached — flipping the shim's `p.bus.(outbox.RawPublisher)`
// type assertion to true and routing every existing outbox+LocalBus
// project onto an always-erroring "native" path instead of its
// currently-working interim decode-via-registry fallback. LocalRawBus
// keeps the plain *LocalBus method set untouched: only a caller that
// explicitly constructs one (wiring in a Registry it already holds,
// e.g. the generated project's own runtime.NewEventRegistry()) opts
// into the native raw-publish upgrade.
//
// The zero value is not usable; call [NewLocalRaw].
type LocalRawBus struct {
	*LocalBus
	registry Registry
}

var (
	_ Bus          = (*LocalRawBus)(nil)
	_ rawPublisher = (*LocalRawBus)(nil)
)

// NewLocalRaw wraps bus with registry so the result satisfies the
// outbox relay's raw-publish seam via PublishRaw, while every other
// [Bus] method ([LocalBus.Subscribe] / [LocalBus.Publish]) still
// dispatches through the embedded bus unchanged. Panics with an
// actionable message when either argument is nil — mirrors
// [NewNATS]'s fail-fast contract for a required registry.
func NewLocalRaw(bus *LocalBus, registry Registry) *LocalRawBus {
	if bus == nil {
		panic("eventbus: NewLocalRaw requires a non-nil *LocalBus")
	}
	if registry == nil {
		panic("eventbus: NewLocalRaw requires a non-nil Registry")
	}
	return &LocalRawBus{LocalBus: bus, registry: registry}
}

// PublishRaw decodes payload back into its typed [DomainEvent] via the
// wrapped registry — LocalBus dispatches Go values in-process rather
// than wire bytes, so (unlike [NATSBus.PublishRaw]'s verbatim
// nc.PublishMsg forward) a decode step here is unavoidable — then
// dispatches through the embedded LocalBus's Publish.
//
// If headers carries [TenantIDHeader] (the enqueue-time tenant claim
// captured by
// github.com/inxpired/hexago-runtime/outbox.EnqueueBus.Publish), it
// is re-attached to ctx via [intersvcauth.WithTenantContext] before
// dispatch so tenant-scoped handlers observe the same tenant a
// synchronous in-transaction Publish would have carried. A
// [LocaleHeader] (the enqueue-time request locale, #5438) is restored
// the same way via [i18n.WithLocale], after the BCP-47 check a NATS
// consumer applies — so a handler calling i18n.TC resolves the
// publishing request's locale on every transport, not the process
// default.
//
// Returns a non-nil error when ctx is already done, or when subject was
// never registered or the payload does not decode into the registered
// type — the relay treats those as a failed attempt (retry, then
// requeue), never a silent drop.
//
// A subscriber's own failure is NOT a publish failure (#5308): the event
// was delivered, so PublishRaw logs the joined handler error and returns
// nil — exactly as over NATS, where a subscriber error never reaches the
// publisher (the one-line bus-swap contract). Returning it made the relay
// retry and requeue the record, re-running EVERY subscriber on every
// attempt: one subscriber failing deterministically repeated its siblings'
// side effects (an email, a charge) on every drain cycle, forever. A
// handler that needs its own retries must arrange them itself (or run
// over a JetStream transport, whose durable consumer redelivers).
//
// A subscriber that DEFERS the event ([ErrRetryLater], #5116 — what
// idempotency.ConsumerWrap returns for a duplicate that meets another
// holder's in-flight lease) has not processed it, so PublishRaw returns a
// retry-later error carrying the largest delay hint (#5587). The relay
// requeues the record for that long instead of marking it delivered;
// every subscriber sees the event again, as on JetStream, so siblings
// must be idempotent. [LocalBus.Publish] itself still drops the outcome
// for direct publishers.
func (b *LocalRawBus) PublishRaw(ctx context.Context, subject string, payload []byte, headers map[string]string) error {
	// Mirror NATSBus.PublishRaw: a done ctx is a failed attempt, never a
	// record marked delivered. LocalBus.Publish would otherwise skip
	// dispatch and report success.
	if err := ctx.Err(); err != nil {
		return err
	}
	evt, err := b.registry.Decode(subject, payload)
	if err != nil {
		return fmt.Errorf("eventbus: PublishRaw decode %q: %w", subject, err)
	}
	if tid := headers[TenantIDHeader]; tid != "" {
		ctx = intersvcauth.WithTenantContext(ctx, tid)
	}
	// The enqueue-time request locale (#5438), validated exactly as a NATS
	// consumer validates it (extractLocale): a malformed tag is ignored.
	ctx = localeFromRaw(ctx, headers[LocaleHeader])
	// Every error dispatch can return from here is a handler outcome
	// (in-process dispatch has no transport), already logged per handler
	// by callHandler.
	herr := b.dispatch(ctx, evt)
	if delay, deferred := retryLaterDelay(herr); deferred {
		// #5587: a subscriber has NOT processed the event yet (for
		// idempotency.ConsumerWrap: another holder's in-flight lease,
		// possibly a crashed attempt's). Reporting success would let the
		// relay mark the record delivered, and nothing would re-serve the
		// event once that lease expires. Hand the relay a retry-later with
		// the largest hint, so it requeues the record for then — exactly
		// as a JetStream consumer naks the message.
		if failed := withoutRetryLater(herr); failed != nil {
			b.logger.WarnContext(ctx, "eventbus: LocalRawBus subscribers failed; the event comes back anyway because another subscriber deferred it",
				"subject", subject,
				"err", failed,
			)
		}
		return fmt.Errorf("eventbus: PublishRaw %q deferred by a subscriber: %w", subject, RetryLater(delay))
	}
	if herr != nil {
		b.logger.WarnContext(ctx, "eventbus: LocalRawBus delivered the event but subscribers failed — the relay will not retry it",
			"subject", subject,
			"err", herr,
		)
	}
	return nil
}
