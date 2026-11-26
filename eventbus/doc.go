// Package eventbus provides domain-event dispatch with a swappable
// transport.
//
// Bus is the contract: Subscribe binds a handler to an event name;
// Publish fans an event out to every bound handler. Two implementations
// ship — [LocalBus] (in-process, synchronous; the default) and [NATSBus]
// (network-backed; opt in by replacing [New] with [NewNATS] at the
// composition root).
//
// # Picking an implementation
//
// Two concrete Bus implementations ship today; they share the same
// Subscribe / Publish surface so the choice is a one-line swap at the
// composition root.
//
//   - LocalBus — in-process, synchronous. Returned by [New]. All
//     handlers run in registration order; errors join via errors.Join
//     and flow back to the publisher. Use this for monolith deployments
//     and unit tests; it has zero infra dependencies.
//
//   - NATSBus — network-backed via NATS subjects. Returned by [NewNATS].
//     Subjects map 1-to-1 to event names ("user.registered" → subject
//     "user.registered"). Wire format is JSON. Publish is fire-and-
//     forget: the publisher's call returns once the bytes leave the
//     local nats.Conn buffer; subscriber-side failures are logged on
//     the subscriber, not surfaced to the publisher. Use this when two
//     services in separate processes need to pub/sub to each other.
//
// # Per-project event registry
//
// NATSBus needs a [Registry] so incoming wire payloads can be decoded
// back into typed Go events before dispatch. The Hexago codegen emits
// `internal/runtime/event_registry.go` with a `NewEventRegistry()`
// factory that lists every domain event the project declares; pass
// the returned registry to [NewNATS]. LocalBus does not need a
// registry — it dispatches Go values in-process without going through
// the wire shape.
//
// # Handler outcomes
//
// A [Handler] returns nil when it processed the event, an error when it
// failed, or [RetryLater] when it has not processed the event yet and
// nothing failed (an in-flight duplicate deferred by
// idempotency.ConsumerWrap, #5116). With [NATSConfig.JetStream] the
// durable consumer maps these to Ack, Nak-with-delay (Term for the
// permanent failures: undecodable bytes, an enqueue-time deadline
// already expired on arrival), and a retry-later Nak whose delay is the
// handler's hint, at least 1s and at most 1h — not clamped to AckWait, so
// waiting out an in-flight lease costs one or two deliveries of
// MaxDeliver (#5419). Core NATS has nothing to
// acknowledge, so outcomes are only logged; [LocalBus.Publish] returns
// failures to the publisher but drops retry-later outcomes, while
// [LocalRawBus.PublishRaw] reports them so the outbox relay requeues the
// record (#5587). Retry-later outcomes are logged at Debug on every
// transport.
//
// # Operational contract
//
// Subjects: NATSBus uses `event.EventName()` as the NATS subject.
// `hexago make event` produces `<entity_snake>.<event_snake>` strings,
// which are valid NATS subjects (dots are NATS's native segment
// separator). Wildcards (`>`, `*`) in the event name are NOT supported
// — Subscribe binds to exact subjects only.
//
// Encoding: Publish runs `json.Marshal(event)` over the DomainEvent's
// exported fields. Implement custom MarshalJSON / UnmarshalJSON only
// when domain events carry types stdlib encoding/json can't round-trip
// (e.g. interface-typed fields). The NATSBus does not enforce a schema.
// [LocalRegistry.Decode] uses plain json.Unmarshal (lenient, matching
// encoding/json's own default), so publisher/subscriber struct-shape
// drift surfaces as a decode failure ONLY when a field's JSON type is
// genuinely incompatible with the struct's Go type — an added or
// renamed field is silently ignored (unknown JSON keys are dropped; the
// corresponding struct field stays at its zero value, decode returns a
// nil error) rather than surfacing as a decode failure. This matters
// during a rolling deploy: a publisher that adds a field and redeploys
// first does NOT break subscribers still running the old struct shape —
// forward-compatible by default, at the cost of a silently-incomplete
// decode being observationally indistinguishable from a genuinely
// unset field. A removed field likewise decodes to the struct's zero
// value with no signal.
//
// A gRPC/HTTP handler-style decode (which stops on any drift via
// json.Decoder + DisallowUnknownFields, as `input_commands.go.tmpl`
// does) would flip this to fail-closed but would also make an additive
// schema change a hard outage for every not-yet-upgraded subscriber —
// deliberately not adopted here for that reason.
//
// Lifecycle: [NATSBus.Close] drains the underlying nats.Conn (flushing
// pending publishes and letting in-flight subscription handlers finish
// processing messages already buffered for delivery — core NATS has no
// server-side ACK/Nak; there is nothing to acknowledge, only buffered
// deliveries to let finish) and BLOCKS until the drain has genuinely
// finished — not merely until the drain call returns, since the
// underlying client kicks off its drain completion work in a background
// goroutine — and reports the client's own recorded verdict: a drain that
// timed out (in-flight subscriptions cut off after [nats.DrainTimeout],
// 30s by default) returns an error even though the connection still
// reaches CLOSED — wrapping [nats.ErrDrainTimeout], or the flush error
// that superseded it when the client's final flush also failed — so a
// shutdown that dropped deliveries is never reported as clean (#4809). A Close
// called while the connection is not CONNECTED (RECONNECTING after a
// server drop, say) cannot drain at all and returns [ErrDrainSkipped],
// naming the status, in place of the client's bare "connection
// reconnecting" (#4812).
// Any error new since Drain was called counts, not only the timeout
// sentinel; narrowing that check would reopen the flush case. An outer
// bound slightly
// above the drain timeout guards against the client itself wedging so a
// server that never finishes draining can't hang Close forever. Always
// defer Close after a
// successful NewNATS to avoid dropped publishes on shutdown. LocalBus has
// no lifecycle — goroutines die when the process does.
package eventbus
