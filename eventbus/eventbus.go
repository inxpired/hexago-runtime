package eventbus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"go.opentelemetry.io/otel/codes"

	"github.com/inxpired/hexago-runtime/tracing"
)

// DomainEvent is the contract every published event must satisfy. It
// matches the interface emitted by `hexago make event` templates.
type DomainEvent interface {
	EventName() string
	OccurredAt() time.Time
}

// Handler processes a single event. Handlers may be slow; callers that
// need fast-path publish should arrange async dispatch at the handler
// level, not inside the bus.
type Handler func(ctx context.Context, event DomainEvent) error

// Bus is the event-dispatch contract. The shipped implementation is
// LocalBus (in-process, synchronous); the network implementation
// NATSBus (eventbus/nats.go) satisfies the same interface to
// enable cross-service event flow without changes to publishers or
// subscribers.
type Bus interface {
	// Subscribe registers h to run when an event with eventName is
	// published. Multiple handlers may subscribe to the same event;
	// LocalBus runs them in registration order.
	Subscribe(eventName string, h Handler)
	// Publish dispatches event to every handler registered for
	// event.EventName(). LocalBus runs all handlers even if one fails
	// and returns errors.Join of every failure.
	Publish(ctx context.Context, event DomainEvent) error
}

// Registry maps an event-name string to a constructor that returns a
// fresh zero-value DomainEvent of that name's concrete type. Network
// implementations (e.g. NATSBus) decode incoming wire bytes into the
// constructor's value before dispatching to handlers; LocalBus does not
// need a Registry because it dispatches Go values in-process.
//
// Implementations must be safe for concurrent Register / Decode calls
// — services may call Register at boot and Decode from subscription
// goroutines.
type Registry interface {
	// Register binds an event-name (e.g. "user.registered") to a
	// factory that returns a fresh value-type implementing
	// DomainEvent. Registering the same name twice replaces the
	// previous factory.
	Register(name string, factory func() DomainEvent)
	// Decode JSON-decodes data into the registered factory's value
	// for name. Returns an error if name was never registered or if
	// JSON decoding fails. The returned DomainEvent is safe to hand
	// to any registered Handler.
	Decode(name string, data []byte) (DomainEvent, error)
}

// LocalBus is the in-process synchronous implementation of Bus.
// The zero value is not usable; call New.
type LocalBus struct {
	mu       sync.RWMutex
	handlers map[string][]Handler
	logger   *slog.Logger
}

var _ Bus = (*LocalBus)(nil)

// New builds an empty LocalBus. The logger is used for "no subscribers"
// debug lines and for reporting handler errors alongside the joined
// return value — never as a substitute for returning the error.
func New(logger *slog.Logger) *LocalBus {
	if logger == nil {
		logger = slog.Default()
	}
	return &LocalBus{
		handlers: make(map[string][]Handler),
		logger:   logger,
	}
}

// Subscribe registers h to run when an event with eventName is
// published. Multiple handlers may subscribe to the same event; they
// run in registration order.
func (b *LocalBus) Subscribe(eventName string, h Handler) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.handlers[eventName] = append(b.handlers[eventName], h)
}

// BroadcastSubscriber is the optional capability a [Bus] implementation
// offers when it can install a FAN-OUT (broadcast) subscription that is
// exempt from any queue-group load-balancing the bus is otherwise
// configured with. [NATSBus] implements it (a plain NATS subscribe
// instead of the configured QueueSubscribe); outbox.EnqueueBus forwards
// it to the transport it wraps. [LocalBus] deliberately does NOT — its
// Subscribe is already fan-out within the one process, so the
// [SubscribeBroadcast] helper's fallback covers it.
//
// The consumer is the generator's `awaits.mode: sync` wiring: the
// generated awaits OUTCOME subscription must reach EVERY replica of the source
// service, so the one replica holding the in-process outbox.Barrier
// waiter resolves it — under a queue group the announcement would land
// on exactly one arbitrary replica and every other replica's waiter
// would time out spuriously. Broadcast delivery is safe because the
// outcome handler is idempotent (redelivery-safe) by the substrate
// contract.
type BroadcastSubscriber interface {
	// SubscribeBroadcast registers h to run for eventName on EVERY
	// replica (fan-out), bypassing any configured queue group.
	SubscribeBroadcast(eventName string, h Handler)
}

// SubscribeBroadcast installs h on bus as a broadcast (fan-out)
// subscription for eventName when bus implements [BroadcastSubscriber],
// and falls back to plain bus.Subscribe otherwise (correct for
// [LocalBus], whose in-process dispatch is already fan-out; a custom Bus
// that load-balances without offering the capability keeps its own
// semantics — the documented multi-replica sync-awaits degrade applies).
// This package-level helper is what generated composition-root wiring
// calls, so it works uniformly through wrappers like outbox.EnqueueBus.
func SubscribeBroadcast(bus Bus, eventName string, h Handler) {
	if bs, ok := bus.(BroadcastSubscriber); ok {
		bs.SubscribeBroadcast(eventName, h)
		return
	}
	bus.Subscribe(eventName, h)
}

// Publish dispatches event to every handler registered for
// event.EventName(), in registration order. All handlers run even if
// one returns an error or panics; the returned error is errors.Join of
// every failure (nil if all succeeded). Handler panics are recovered and
// converted to errors so that (a) the publisher never receives a
// propagated panic and (b) remaining handlers still execute. Each
// failure and each recovered panic is logged with event name and handler
// index for observability.
//
// A handler outcome matching [ErrRetryLater] (an in-flight duplicate
// deferred by idempotency.ConsumerWrap, #5116) is not a failure: it is
// logged at Debug and dropped from the returned error, because a direct
// publisher has no redelivery it could act on. The outbox relay does: it
// publishes through [LocalRawBus.PublishRaw], which reports a deferral so
// the record is requeued instead of marked delivered (#5587).
//
// If ctx is already Done (deadline passed / explicitly cancelled) when
// Publish is called, dispatch is skipped entirely — no handler runs, a
// Warn is logged, and Publish returns nil — matching
// [NATSBus.makeMsgHandler]'s already-expired-deadline fail-fast (#1615,
// #3889) so a caller sees the same behavior regardless of which Bus
// implementation is wired. EXCEPT inside an ambient transaction (a
// txmanager SQL, pgx or Mongo scope on ctx; #5416): there the skipped
// publish returns the ctx error, so the transaction rolls back. The
// SQL/pgx managers commit on a detached context, so a nil here would
// commit the business write without its event (an awaits row stuck
// pending with no request ever sent).
//
// Tracing: when a tracer provider has been configured via
// [tracing.Init], Publish starts a producer span ("eventbus.publish
// <event>") as a child of any span already in ctx, then dispatches each
// handler under a sibling consumer span ("eventbus.consume <event>").
// This mirrors the span shape of [NATSBus.Publish] / makeMsgHandler so
// in-process event hops appear in the trace tree alongside cross-service
// NATS hops. Before [tracing.Init] runs, both spans are no-ops (the
// global tracer is OTEL's noop provider) — zero overhead on the
// unconfigured path.
func (b *LocalBus) Publish(ctx context.Context, event DomainEvent) error {
	// #5116: a retry-later outcome (an in-flight duplicate deferred by
	// idempotency.ConsumerWrap) is not a failure, and a direct in-process
	// publisher has no redelivery to ask for — drop it so the publisher
	// keeps today's nil for an in-flight duplicate. The outbox relay's
	// LocalRawBus DOES redeliver (it requeues the record) and reads the
	// unstripped outcome from dispatch (#5587).
	return withoutRetryLater(b.dispatch(ctx, event))
}

// dispatch is the body of [LocalBus.Publish]: it runs every handler and
// returns the joined outcome WITH any retry-later leaves, which Publish
// strips and [LocalRawBus.PublishRaw] acts on (#5587). A deferral alone
// never marks the trace spans as failed.
func (b *LocalBus) dispatch(ctx context.Context, event DomainEvent) error {
	name := event.EventName()

	// Issue #3889: already-expired-context fail-fast, matching
	// NATSBus.makeMsgHandler's guard (#1615) for the analogous input —
	// a ctx that is already Done (deadline passed / explicitly
	// cancelled) BEFORE dispatch. Without this check LocalBus ran every
	// handler regardless of ctx state while NATSBus skipped dispatch
	// entirely on the equivalent condition, so identical application
	// code behaved oppositely depending on which Bus backend was wired
	// — breaking the "one-line swap" contract doc.go promises. Checked
	// before the producer span starts so a request that is already
	// cancelled produces neither a span nor a handler invocation, same
	// as the "no subscribers" early-return below.
	if err := ctx.Err(); err != nil {
		b.logger.WarnContext(ctx, "eventbus: LocalBus publish skipped — context already done",
			"event", name,
			"reason", err,
		)
		return skippedPublishError(ctx, name, err)
	}

	// Start a producer span so the caller's trace context propagates into
	// the dispatch. The producer span is the parent; each handler runs
	// under a consumer span that is a child of the producer span —
	// matching the NATSBus shape (producer → wire → consumer).
	ctx, producerSpan := tracing.StartSpan(ctx, "eventbus.publish "+name)
	defer producerSpan.End()

	b.mu.RLock()
	hs := b.handlers[name]
	// Copy the slice so Subscribe calls during Publish don't race with
	// our iteration and so late subscribers don't fire for this event.
	hs = append([]Handler(nil), hs...)
	b.mu.RUnlock()

	if len(hs) == 0 {
		b.logger.DebugContext(ctx, "event: no subscribers", "event", name)
		return nil
	}

	// Start a consumer span under the producer span. All handlers share
	// the same consumer span (in-process dispatch is synchronous and
	// single-goroutine, so a per-handler span would add noise without
	// value). The consumer span is the direct child of the producer span.
	consumerCtx, consumerSpan := tracing.StartSpan(ctx, "eventbus.consume "+name)
	defer consumerSpan.End()

	var errs []error
	for i, h := range hs {
		if err := b.callHandler(consumerCtx, h, event, name, i); err != nil {
			errs = append(errs, err)
		}
	}
	joined := errors.Join(errs...)
	// A retry-later outcome is not a failure (#5116): only real handler
	// errors mark the spans.
	if failed := withoutRetryLater(joined); failed != nil {
		consumerSpan.SetStatus(codes.Error, failed.Error())
		consumerSpan.RecordError(failed)
		producerSpan.SetStatus(codes.Error, failed.Error())
		producerSpan.RecordError(failed)
	}
	return joined
}

// callHandler invokes a single handler with panic recovery. A panicking
// handler is converted to an error so the caller's dispatch loop
// continues and the publisher receives an aggregated error rather than a
// process-killing panic.
//
// The recovered value's Go type is logged/returned (via %T), never the
// value itself (%v) — a panic payload built from request data can carry
// PII, and serializing it into logs/errors would reintroduce the leak
// #1682 closed on the HTTP and gRPC recovery paths (middleware,
// grpcserver). See issue #3853.
func (b *LocalBus) callHandler(ctx context.Context, h Handler, event DomainEvent, name string, index int) (err error) {
	defer func() {
		if r := recover(); r != nil {
			panicType := fmt.Sprintf("%T", r)
			err = fmt.Errorf("handler panicked: %s", panicType)
			b.logger.ErrorContext(ctx, "event handler panicked",
				"event", name,
				"handler_index", index,
				"panic_type", panicType,
			)
		}
	}()
	err = h(ctx, event)
	if onlyRetryLater(err) {
		// #5116: deferred, not failed — see ErrRetryLater.
		b.logger.DebugContext(ctx, "event handler deferred delivery (retry later)",
			"event", name,
			"handler_index", index,
			"err", err,
		)
		return err
	}
	if err != nil {
		b.logger.ErrorContext(ctx, "event handler failed",
			"event", name,
			"handler_index", index,
			"err", err,
		)
	}
	return err
}
