package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"go.opentelemetry.io/otel/propagation"

	"github.com/inxpired/hexago-runtime/eventbus"
	"github.com/inxpired/hexago-runtime/i18n"
	"github.com/inxpired/hexago-runtime/intersvcauth"
	"github.com/inxpired/hexago-runtime/tracing"
	"github.com/inxpired/hexago-runtime/ulid"
)

// EnqueueBus is an [eventbus.Bus] whose Publish enqueues to an outbox
// [Store] instead of hitting the transport, while Subscribe forwards to a
// real bus. Wiring an EnqueueBus in place of the raw bus routes every
// existing publish through the outbox with ZERO change to the generated
// service: the service already holds one `bus eventbus.Bus` and already
// calls Publish INSIDE its write transaction — exactly where an outbox
// Enqueue must sit — so no template edit and no publish-site reordering is
// needed.
//
// The real bus is still needed for Subscribe: the service consumes events
// too (the awaits outcome handler, the derive assembler, any
// subscribes_to handler), and those still bind to the live transport.
type EnqueueBus struct {
	real  eventbus.Bus
	store Store
	// now is the enqueue clock, overridable in tests. Production uses
	// time.Now.
	now func() time.Time
}

var _ eventbus.Bus = (*EnqueueBus)(nil)

// NewEnqueueBus wraps real so that Publish enqueues to store while
// Subscribe forwards to real. real is the live bus (LocalBus/NATSBus)
// that actually delivers to handlers and, later, receives the relay's
// drained publishes.
func NewEnqueueBus(real eventbus.Bus, store Store) *EnqueueBus {
	return &EnqueueBus{real: real, store: store, now: time.Now}
}

// Publish marshals event to a [Record] and enqueues it on the ambient
// transaction in ctx (via [Store.Enqueue]) rather than publishing to the
// transport. Because the service calls this inside its write transaction,
// the record commits atomically with the business write — closing the
// dual-write window. The event's wire bytes and propagation context
// (tenant / trace / locale — not the request deadline, #5117) are captured now so the relay can reproduce
// a faithful publish later.
//
// It returns an error only if the event cannot be marshaled or the store
// enqueue fails; the caller (the generated service) surfaces that error
// to roll the whole transaction back, so a record that cannot be enqueued
// never leaves a half-committed business write.
func (b *EnqueueBus) Publish(ctx context.Context, event eventbus.DomainEvent) error {
	payload, err := json.Marshal(event)
	if err != nil {
		return fmt.Errorf("outbox: marshal event %q for enqueue: %w", event.EventName(), err)
	}
	rec := Record{
		ID:        ulid.New(),
		Subject:   event.EventName(),
		Payload:   payload,
		Headers:   captureHeaders(ctx),
		CreatedAt: b.now().UTC(),
	}
	if err := b.store.Enqueue(ctx, rec); err != nil {
		return fmt.Errorf("outbox: enqueue event %q: %w", rec.Subject, err)
	}
	return nil
}

// Subscribe forwards to the real bus unchanged — the outbox affects only
// the producer side; consumers still bind to the live transport.
func (b *EnqueueBus) Subscribe(eventName string, h eventbus.Handler) {
	b.real.Subscribe(eventName, h)
}

// SubscribeBroadcast forwards a broadcast (fan-out) subscription request
// to the wrapped transport via [eventbus.SubscribeBroadcast], so the
// `awaits.mode: sync` outcome wiring keeps its every-replica delivery
// guarantee even when
// the composition root hands the generated code an EnqueueBus instead of
// the raw transport. Implements [eventbus.BroadcastSubscriber]; on a
// wrapped transport without the capability (LocalBus) it degrades to the
// helper's plain-Subscribe fallback, which is already fan-out in-process.
func (b *EnqueueBus) SubscribeBroadcast(eventName string, h eventbus.Handler) {
	eventbus.SubscribeBroadcast(b.real, eventName, h)
}

// captureHeaders snapshots the request-scoped propagation context into the
// header map persisted with the record, so an asynchronously-drained event
// carries the same tenant, trace, and locale it would have carried on a
// synchronous in-transaction publish. Returns nil when nothing is present
// (the common fire-and-forget case) so a record with no propagation
// context stores no headers.
//
// The request DEADLINE is deliberately not captured (#5117). It is an
// absolute instant: the relay may drain the record long after it passed
// (backoff, a broker outage, a consumer that was down), and a consumer
// receiving an already-expired deadline treats the delivery as permanently
// failed — JetStream Terms it — losing an event whose business write is
// committed. The relayed event is handled under the consumer's own
// handler timeout instead.
//
// The keys match the constants the eventbus already understands
// ([eventbus.TenantIDHeader], [eventbus.LocaleHeader] (#5438)) and the W3C
// traceparent written by [tracing.Inject], so the relay's raw transport
// publish ([RawPublisher]) re-attaches them verbatim. The tenant here is
// the plaintext claim, correct to persist at rest in the service's own
// store; a signed-tenant transport performs its own on-the-wire
// strip/sign at the publish boundary (sec-eventbus-01).
func captureHeaders(ctx context.Context) map[string]string {
	h := map[string]string{}
	// W3C traceparent / tracestate / baggage. Before tracing.Init
	// configures a propagator the global default is a no-op, so this
	// writes nothing and h stays empty — no surprise headers when
	// tracing is off.
	tracing.Inject(ctx, propagation.MapCarrier(h))
	if tid := intersvcauth.TenantFromContext(ctx); tid != "" {
		h[eventbus.TenantIDHeader] = tid
	}
	// The request locale (#5438), under the same rule as NATSBus.Publish:
	// only a locale explicitly resolved for this request crosses the hop,
	// never the process default, so the consumer's own default governs
	// when the request had none.
	if loc, ok := i18n.FromContextOK(ctx); ok && loc != "" {
		h[eventbus.LocaleHeader] = string(loc)
	}
	if len(h) == 0 {
		return nil
	}
	return h
}
