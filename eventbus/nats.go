package eventbus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"go.opentelemetry.io/otel/codes"

	"github.com/inxpired/hexago-runtime/intersvcauth"
	"github.com/inxpired/hexago-runtime/tracing"
)

// NATSConfig configures the NATS-backed Bus implementation. URL is the
// only required field — typical values are `nats://localhost:4222` for
// local dev, or the cluster URL provided by your NATS operator.
//
// Options is an escape hatch for the underlying nats.Option values
// (auth tokens, TLS config, name, reconnect policy, etc.) — passed
// straight through to nats.Connect AFTER the degrade-and-report
// defaults below, so a caller option always wins on conflict. Most
// callers leave it nil and rely on URL.
//
// FailFast inverts the boot-resilience default. By default (FailFast
// false) NewNATS attaches `nats.RetryOnFailedConnect(true)` +
// `nats.MaxReconnects(-1)` so a NATS that is *down at boot* yields a
// usable (initially-disconnected) bus that reconnects in the
// background, rather than an error. This is the degrade-and-report
// contract the dependency-aware /readyz NATS check (#364, #1173) is
// built around: the service still boots, serves
// `/healthz`=200 (process is live), and `bus.HealthCheck("nats")`
// reports the connection red on `/readyz` (503) until NATS recovers —
// so an orchestrator holds traffic off the pod instead of
// CrashLoopBackOff-ing it. Set FailFast true only for the rare caller
// that genuinely wants a hard error when NATS is unreachable at
// construction time (e.g. a one-shot CLI that has nothing useful to do
// without the bus). FailFast still cannot resurrect a *closed* URL/nil
// registry — those remain hard errors regardless.
//
// IntersvcSigner and IntersvcVerifier are optional but strongly
// recommended in production multi-tenant deployments. When configured,
// the publisher mints a signed [intersvcauth] JWT that embeds the
// request-scoped tenant ID in its claims and attaches it as
// [TenantAuthHeader]. The plaintext [TenantIDHeader] is NOT written in
// signed mode — it would be redundant (the consumer reads only the verified
// JWT) and would expose the tenant ID in cleartext to any actor with '>'
// subscribe rights on the cluster (sec-eventbus-01 / #2451).
// The consumer verifies the token's signature and expiry and extracts
// the tenant from the verified claims. This mirrors the verified JWT
// path already used on the HTTP and gRPC transports
// ([intersvcauth.HTTPMiddleware] / [intersvcauth.UnaryServerInterceptor]).
//
// Degraded mode (no verifier configured): the plaintext [TenantIDHeader]
// is used as before for backward-compatibility, and a Warn log is emitted
// once per bus instance so operators know the hop is unauthenticated. This
// matches how the HTTP path degrades when INTERSVC_AUTH_KEY is unset.
//
// Caller is the service name stamped as the JWT `iss` claim on publish.
// Callee is the service name expected in the JWT `aud` claim on consume.
// Both must be non-empty when IntersvcSigner / IntersvcVerifier are set.
//
// QueueGroup controls whether NATS subscriptions use fan-out Subscribe
// or load-balanced QueueSubscribe. When set to a non-empty string, each
// call to [NATSBus.Subscribe] installs a NATS queue subscription under
// that group name so that exactly one replica processes each message in
// a multi-replica deployment. When empty (the zero value), the behavior
// is plain Subscribe — every replica receives every message. Typically
// set to the service name (e.g. "billing", "inventory") so that all
// replicas of a service share one queue group.
type NATSConfig struct {
	URL        string
	Options    []nats.Option
	FailFast   bool
	QueueGroup string

	// HandlerTimeout bounds how long one delivery's handlers may run
	// (#5420). Every dispatch runs under a context that expires after
	// HandlerTimeout — or earlier, when the publisher's propagated
	// deadline ([DeadlineHeader]) is sooner — so a handler stalled on a
	// downstream cannot block its subscription forever. Without it a
	// message with no deadline header ran on context.Background(): on core
	// NATS one hung handler let the pending buffer overflow and drop
	// messages silently, and on JetStream it stalled the consumer.
	//
	// Zero means [DefaultHandlerTimeout]; a negative value disables the
	// bus-imposed bound (the pre-#5420 behaviour). The bound only works
	// for handlers that honour ctx: Go cannot pre-empt a goroutine, so a
	// handler that ignores cancellation still blocks the subscription.
	// A handler that runs out its budget returns a transient error — on
	// JetStream the delivery is nak'd and retried, never Term'd.
	//
	// Sizing: keep it below the consumer-idempotency in-flight lease
	// (idempotency.DefaultConsumerLease, 5m), or a redelivery can
	// re-acquire the key while the first attempt is still running. It may
	// exceed [JetStreamConfig.AckWait] (#5553): while a durable delivery's
	// handlers run, the consumer sends InProgress every AckWait/2 up to
	// HandlerTimeout, so the broker does not redeliver a running handler.
	// With the bound disabled the heartbeat lasts as long as the handlers
	// do, so a handler that never returns keeps its message.
	HandlerTimeout time.Duration

	// JetStream opts the bus into JetStream-backed raw publishing
	// (#4562 Phase 2): [NewNATS] provisions the configured stream and
	// [NATSBus.PublishRaw] publishes through JetStream, returning nil
	// only on a broker PubAck — the durability gate the transactional
	// outbox relay marks records delivered against. Nil (the default)
	// keeps core-NATS behavior everywhere. See [JetStreamConfig].
	JetStream *JetStreamConfig

	// IntersvcSigner is the optional inter-service JWT signer used on the
	// publish side to mint a signed token carrying the tenant ID claim.
	// Nil disables signing (backward-compatible plaintext mode).
	IntersvcSigner intersvcauth.Signer
	// IntersvcVerifier is the optional inter-service JWT verifier used on
	// the subscribe side to verify the signed token and extract the
	// tenant ID from its claims. Nil disables verification (plaintext mode).
	IntersvcVerifier intersvcauth.Verifier
	// IntersvcCaller is the publisher's service name (JWT `iss` claim).
	// Required when IntersvcSigner is set.
	IntersvcCaller string
	// IntersvcCallee is the subscriber's expected service name (JWT `aud`
	// claim). Required when IntersvcVerifier is set.
	IntersvcCallee string

	// TenantTokenRedeliveryHorizon bounds how old a JetStream delivery's
	// broker store time may be and still be the instant its signed tenant
	// token is judged at (#5113). A durable delivery is judged at the time
	// the broker stored the message, so a late redelivery (a nak backoff,
	// a retry-later deferral, a consumer restart) keeps its tenant although
	// its 5-minute token has expired since. The bus reads that store time
	// from the delivery's reply subject, which nats-server builds but any
	// principal allowed to publish to the consumer's inbox (`_INBOX.>`) can
	// forge; the horizon bounds how old a captured token such a principal
	// can still replay: one minted within the horizon + the token's TTL +
	// the verifier's clock skew (about 24h5m30s with the defaults), since a
	// token verifies at a store time up to its exp plus that skew. A store
	// time older than the horizon is ignored and the token is judged at
	// consume time, so an expired token is rejected and the message
	// Term'd. A store time ahead of the consumer clock by
	// more than [intersvcauth.DefaultClockSkew] (a broker clock running
	// ahead) is ignored the same way and judged at consume time, never
	// rejected for being in the future: a later instant only judges exp
	// more strictly.
	//
	// Zero means the JetStream redelivery budget — MaxDeliver times the
	// longest gap between two deliveries (the 1h retry-later nak cap or
	// AckWait, whichever is larger, plus HandlerTimeout) — capped at
	// [DefaultTenantTokenRedeliveryHorizon] (24h), which also applies when
	// MaxDeliver or HandlerTimeout is unlimited. A positive value is used
	// as is; raise it past 24h only where nothing but nats-server can
	// publish to consumer inboxes. A negative value is a configuration
	// error.
	//
	// The cost: a message first delivered more than the horizon after it
	// was stored (a consumer down for longer, or a new durable replaying
	// older stream history) is judged at consume time, so its token has
	// expired and the delivery is Term'd. It stays in the stream.
	TenantTokenRedeliveryHorizon time.Duration
}

// DefaultTenantTokenRedeliveryHorizon is the longest default
// [NATSConfig.TenantTokenRedeliveryHorizon]: the derived JetStream
// redelivery budget is capped at it, and it applies as is when MaxDeliver
// or HandlerTimeout is unlimited (#5113). With the defaults (MaxDeliver
// 100, retry-later naks of up to 1h) the budget exceeds it, so 24h is the
// horizon a generated project gets.
const DefaultTenantTokenRedeliveryHorizon = 24 * time.Hour

// resolveTenantTokenHorizon maps [NATSConfig.TenantTokenRedeliveryHorizon]
// to the horizon the bus applies: a positive d as is; zero → the
// redelivery budget of js (defaulted) under handlerTimeout (resolved),
// capped at [DefaultTenantTokenRedeliveryHorizon]. NewNATS rejects a
// negative d before calling it.
func resolveTenantTokenHorizon(d time.Duration, js *JetStreamConfig, handlerTimeout time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	if js == nil || js.MaxDeliver <= 0 || handlerTimeout <= 0 {
		return DefaultTenantTokenRedeliveryHorizon
	}
	// The longest wait between two deliveries of one message: the
	// handlers run up to handlerTimeout (the in-progress heartbeat holds
	// the message that long), then the broker redelivers after the nak
	// delay (at most jsRetryLaterMaxDelay) or, with no answer, AckWait.
	gap := max(jsRetryLaterMaxDelay, js.AckWait) + handlerTimeout
	if int64(js.MaxDeliver) >= int64(DefaultTenantTokenRedeliveryHorizon/gap) {
		return DefaultTenantTokenRedeliveryHorizon
	}
	return time.Duration(js.MaxDeliver) * gap
}

// NATSBus is a network-backed Bus that publishes / subscribes to NATS
// subjects. Subjects map 1-to-1 to event names (e.g. `user.registered`
// — NATS subject names already use dotted segments, so the mapping is
// the identity function).
//
// Wire format is JSON: Publish marshals the DomainEvent to JSON before
// nc.Publish; Subscribe registers a NATS handler that decodes the wire
// bytes through the supplied Registry, then dispatches to every
// in-process Handler bound to that event name.
//
// In a multi-replica deployment, set [NATSConfig.QueueGroup] to a
// non-empty string so each NATS subscription is installed as a queue
// subscription ([nats.Conn.QueueSubscribe]). Only one replica in the
// queue group receives each message. When QueueGroup is empty, the bus
// uses plain [nats.Conn.Subscribe] and every replica processes every
// message (single-replica or broadcast semantics).
//
// Like LocalBus, all handlers run for a delivered event even if one
// fails — failures are logged and joined into errors.Join. Unlike
// LocalBus, those errors do not flow back to the publisher: NATS
// publish is fire-and-forget. The publisher's Publish returns nil
// after the bytes leave the local nats.Conn buffer; subscriber-side
// failures are observable only through the bus logger.
//
// The zero value is not usable; call NewNATS.
type NATSBus struct {
	nc         *nats.Conn
	registry   Registry
	logger     *slog.Logger
	queueGroup string // non-empty → QueueSubscribe; empty → Subscribe

	// handlerTimeout is the resolved [NATSConfig.HandlerTimeout]: the
	// per-dispatch handler budget, 0 when disabled (#5420).
	handlerTimeout time.Duration

	// drainTimeout bounds how long Close waits for the connection to
	// genuinely reach [nats.CLOSED] after Drain is called. Derived once from
	// nc.Opts.DrainTimeout right after a successful nats.Connect (so it
	// honors a caller-supplied nats.DrainTimeout option) and never mutated
	// afterward — safe to read without synchronization.
	//
	// It is STRICTLY LARGER than the connection's own drain timeout
	// (#4809): the client's drainConnection goroutine waits up to
	// nc.Opts.DrainTimeout for subscriptions, then flushes for up to
	// natsDrainFlushBudget, then always closes the connection — so the
	// connection reaches CLOSED on its own in every case, and this bound
	// only fires if that goroutine itself wedges. Two timers set to the
	// same value raced, and the CLOSED arm won a coin flip against the
	// timeout arm after a drain that had already failed.
	drainTimeout time.Duration

	// intersvc auth — optional. When set, Publish signs a JWT carrying the
	// tenant_id claim and attaches it as TenantAuthHeader; makeMsgHandler
	// verifies the JWT and extracts the tenant from the verified claims.
	intersvcSigner   intersvcauth.Signer
	intersvcVerifier intersvcauth.Verifier
	intersvcCaller   string
	intersvcCallee   string

	// tenantTokenHorizon is the resolved
	// [NATSConfig.TenantTokenRedeliveryHorizon]; zero (a bus not built by
	// NewNATS) means [DefaultTenantTokenRedeliveryHorizon]. Read it
	// through storeTimeHorizon.
	tenantTokenHorizon time.Duration

	// warnDegradedOnce gates the per-bus-instance degraded-mode warn so it
	// fires at most once regardless of how many messages carry a plaintext
	// TenantIDHeader. Without this guard the warn fires per received message —
	// a log-flood at multi-tenant throughput (obs-eventbus-01 / #2437).
	warnDegradedOnce sync.Once

	// warnMissingSignedTenantOnce gates the per-bus-instance warn emitted
	// when intersvcVerifier IS configured but a delivered message carries
	// no TenantAuthHeader at all. Mirrors warnDegradedOnce's once-per-bus
	// throttling for the same log-flood reason (#3898, #4000).
	warnMissingSignedTenantOnce sync.Once

	// warnFutureStoreTimeOnce gates the per-bus warn emitted when a
	// JetStream store time is ahead of the consumer clock by more than the
	// skew and so is judged at consume time (#5113 follow-up, #5601).
	warnFutureStoreTimeOnce sync.Once

	// jsExhaust rate-limits the "delivery attempts exhausted" log per
	// event and reports what it held back (#5601); jsExhaustClock and
	// jsExhaustAfter override its clock and its flush scheduler in tests.
	jsExhaust      exhaustLogLimiter
	jsExhaustClock func() time.Time
	jsExhaustAfter func(d time.Duration, f func()) (stop func() bool)

	// JetStream state — populated only when NATSConfig.JetStream was
	// configured. js is the JetStream API handle over nc; jsCfg is the
	// normalized (defaults-applied, defensively-copied) configuration;
	// jsMu/jsReady gate the idempotent stream provisioning in
	// ensureJetStream (jetstream.go). jsConsumers holds the live
	// durable-consumer ConsumeContexts by event name (guarded by mu);
	// jsBinding marks events whose consumer bind is still being retried
	// by a background rebind loop (guarded by mu); jsLost marks events whose
	// durable was deleted while this bus consumed it, never bound again
	// (guarded by mu); jsMissed marks the bound events whose durable the last
	// periodic check to get an answer did not find (guarded by mu); jsDone is closed by Close to stop rebind loops.
	js          jetstream.JetStream
	jsCfg       *JetStreamConfig
	jsMu        sync.Mutex
	jsReady     bool
	jsConsumers map[string]jetstream.ConsumeContext
	jsBinding   map[string]bool
	jsLost      map[string]bool
	jsMissed    map[string]bool
	jsDone      chan struct{}

	// jsLeaseWarnOnce gates the per-bus warn emitted when the provisioning
	// lease bucket cannot be used (#5929).
	jsLeaseWarnOnce sync.Once

	// jsClashes holds, by event name, the durable claims this bus is
	// refused, and jsUnlabelledSince when a refused event's durable was
	// first seen without its owner's label (both guarded by mu); the health
	// check reports the clashes (#5928). jsClaimLocks serializes claims of
	// one unlabelled durable, jsLabelsUnsupported latches on a server that
	// drops consumer metadata, and jsLookupIsDenied on an account that may
	// not look consumers up.
	jsClashes           map[string]jsClashError
	jsUnlabelledSince   map[string]time.Time
	jsClaimLocks        sync.Map
	jsLabelsUnsupported atomic.Bool
	jsLookupIsDenied    atomic.Bool

	mu       sync.RWMutex
	handlers map[string][]Handler
	subs     map[string]*nats.Subscription
}

var _ Bus = (*NATSBus)(nil)

// DefaultHandlerTimeout is the per-delivery handler budget a [NATSBus]
// applies when [NATSConfig.HandlerTimeout] is zero (#5420). It equals the
// NATS server's default JetStream AckWait, so a handler that runs out its
// budget is cancelled (and nak'd) no later than the broker would redeliver
// it anyway, and it sits well below the consumer-idempotency in-flight
// lease (5m), so the lease cannot lapse under a live handler.
const DefaultHandlerTimeout = 30 * time.Second

// errHandlerTimeout is the cancellation cause of a dispatch context that
// ran out [NATSConfig.HandlerTimeout], so the bus can report it apart from
// a publisher deadline expiring.
var errHandlerTimeout = errors.New("eventbus: handler timeout exceeded")

// resolveHandlerTimeout maps [NATSConfig.HandlerTimeout] to the bound the
// bus applies: zero → [DefaultHandlerTimeout], negative → 0 (no bound).
func resolveHandlerTimeout(d time.Duration) time.Duration {
	switch {
	case d == 0:
		return DefaultHandlerTimeout
	case d < 0:
		return 0
	default:
		return d
	}
}

// rawPublisher mirrors
// github.com/inxpired/hexago-runtime/outbox.RawPublisher's method
// shape exactly. It cannot be the real type — outbox already imports
// eventbus, so eventbus importing outbox back would be a cycle — so
// this is the narrowest structural stand-in that still gives a
// compile-time pin: if PublishRaw's signature on NATSBus ever drifts
// from outbox.RawPublisher's, this assertion fails to compile,
// catching the drift here instead of at the generated project's
// `go build` (the outboxRelayPublisher shim's
// `p.bus.(outbox.RawPublisher)` type assertion).
type rawPublisher interface {
	PublishRaw(ctx context.Context, subject string, payload []byte, headers map[string]string) error
}

var _ rawPublisher = (*NATSBus)(nil)

// NewNATS dials cfg.URL, returning a NATSBus that satisfies Bus. The
// connection is owned by the bus — call Close to release it.
//
// registry is required: incoming wire payloads are decoded via
// registry.Decode before dispatch. Pass eventbus.NewLocalRegistry()
// (and call Register on it for every event the project publishes /
// subscribes) at boot. The generated project's
// `internal/runtime/event_registry.go` does this for you when emitted
// by the per-project registry generator.
//
// Boot-resilience (issue #1173): unless cfg.FailFast is set, a NATS
// that is unreachable at construction time does NOT produce an error —
// NewNATS returns a usable, initially-disconnected bus (it reconnects
// in the background) so the caller can still start its HTTP server and
// surface the outage through /readyz rather than os.Exit-ing. See the
// NATSConfig.FailFast godoc for the full rationale.
//
// With [NATSConfig.JetStream] set, a boot that cannot provision the stream
// only because another instance holds its lease, or because the broker was
// too slow to finish the update (#5929), logs a warning and succeeds.
//
// Returns a non-nil error when:
//   - cfg.URL is empty
//   - registry is nil
//   - nats.Connect fails AND cfg.FailFast is true (network, auth)
//   - nats.Connect fails on a structurally-invalid URL (malformed URL
//     is a programming error, surfaced even in the default
//     degrade-and-report mode — RetryOnFailedConnect cannot fix a URL
//     that never parses)
func NewNATS(logger *slog.Logger, cfg NATSConfig, registry Registry) (*NATSBus, error) {
	if cfg.URL == "" {
		return nil, errors.New("eventbus: NATSConfig.URL is required")
	}
	if registry == nil {
		return nil, errors.New("eventbus: registry is required for NATSBus")
	}
	// #1995: validate that Caller/Callee service names are provided alongside
	// their paired auth components. A missing name means every signed JWT will
	// use an empty iss/aud claim, causing all verification to fail with a
	// misleading error rather than a clear configuration error at startup.
	if cfg.IntersvcSigner != nil && cfg.IntersvcCaller == "" {
		return nil, errors.New("eventbus: NATSConfig.IntersvcCaller must be non-empty when IntersvcSigner is set")
	}
	if cfg.IntersvcVerifier != nil && cfg.IntersvcCallee == "" {
		return nil, errors.New("eventbus: NATSConfig.IntersvcCallee must be non-empty when IntersvcVerifier is set")
	}
	// #4562 Phase 2: a JetStream opt-in without a stream name can never
	// provision or publish — a programming error surfaced at
	// construction, mirroring the URL/registry checks above.
	if cfg.JetStream != nil && cfg.JetStream.Stream == "" {
		return nil, errors.New("eventbus: NATSConfig.JetStream.Stream must be non-empty when JetStream is set")
	}
	// #5418: a retention the server would reject (dedup window longer
	// than MaxAge) is a configuration error, not a boot-time outage.
	if cfg.JetStream != nil {
		if err := cfg.JetStream.withDefaults().validate(); err != nil {
			return nil, err
		}
	}
	if cfg.TenantTokenRedeliveryHorizon < 0 {
		return nil, fmt.Errorf("eventbus: NATSConfig.TenantTokenRedeliveryHorizon (%v) must not be negative; zero selects the default", cfg.TenantTokenRedeliveryHorizon)
	}
	if logger == nil {
		logger = slog.Default()
	}
	// Degrade-and-report defaults FIRST so any caller-supplied option in
	// cfg.Options (applied after) overrides them — e.g. a test passing
	// nats.NoReconnect() still fails fast. When FailFast is set we omit
	// the retry default so a down-at-boot NATS surfaces as an error.
	opts := make([]nats.Option, 0, len(cfg.Options)+5)
	if !cfg.FailFast {
		opts = append(opts,
			nats.RetryOnFailedConnect(true),
			nats.MaxReconnects(-1),
		)
	}
	// Route the client's async connection-level events through the
	// structured logger (#3873). Without these, nats.go's zero-value
	// defaults apply: Disconnect/Reconnect handlers default to nil (zero
	// log output on flapping), and the async-error callback defaults to
	// writing an unstructured line straight to os.Stderr — bypassing the
	// slog pipeline entirely, so a production log pipeline built around
	// structured output never sees a slow-consumer drop (genuine,
	// permanent message loss under core NATS) or a reconnect cycle.
	// Appended BEFORE cfg.Options so a caller-supplied handler for any of
	// these three still wins on conflict, same precedence as the
	// degrade-and-report defaults above.
	opts = append(opts,
		nats.ErrorHandler(func(_ *nats.Conn, sub *nats.Subscription, err error) {
			if sub != nil {
				logger.Error("eventbus: NATS async error", "subject", sub.Subject, "error", err)
				return
			}
			logger.Error("eventbus: NATS async error", "error", err)
		}),
		nats.DisconnectErrHandler(func(_ *nats.Conn, err error) {
			if err != nil {
				logger.Warn("eventbus: NATS disconnected", "error", err)
				return
			}
			logger.Warn("eventbus: NATS disconnected")
		}),
		nats.ReconnectHandler(func(nc *nats.Conn) {
			logger.Info("eventbus: NATS reconnected", "url", nc.ConnectedUrl())
		}),
	)
	opts = append(opts, cfg.Options...)
	nc, err := nats.Connect(cfg.URL, opts...)
	if err != nil {
		return nil, fmt.Errorf("eventbus: nats.Connect %q: %w", cfg.URL, err)
	}
	b := &NATSBus{
		nc:               nc,
		registry:         registry,
		logger:           logger,
		queueGroup:       cfg.QueueGroup,
		handlerTimeout:   resolveHandlerTimeout(cfg.HandlerTimeout),
		drainTimeout:     nc.Opts.DrainTimeout + natsDrainFlushBudget + natsDrainSlack,
		intersvcSigner:   cfg.IntersvcSigner,
		intersvcVerifier: cfg.IntersvcVerifier,
		intersvcCaller:   cfg.IntersvcCaller,
		intersvcCallee:   cfg.IntersvcCallee,
		handlers:         make(map[string][]Handler),
		subs:             make(map[string]*nats.Subscription),
	}
	if cfg.JetStream != nil {
		js, err := jetstream.New(nc)
		if err != nil {
			nc.Close()
			return nil, fmt.Errorf("eventbus: jetstream context: %w", err)
		}
		b.js = js
		b.jsCfg = cfg.JetStream.withDefaults()
		b.tenantTokenHorizon = resolveTenantTokenHorizon(cfg.TenantTokenRedeliveryHorizon, b.jsCfg, b.handlerTimeout)
		// A HandlerTimeout above AckWait needs no boot warning (#5553):
		// the durable consumer's in-progress heartbeat keeps a running
		// handler's message from being redelivered, up to the timeout.
		b.jsConsumers = make(map[string]jetstream.ConsumeContext)
		b.jsBinding = make(map[string]bool)
		b.jsDone = make(chan struct{})
		// Eager stream provisioning — but only when the server is
		// already reachable AND there is something to provision. A
		// CONNECTED server that rejects the stream (JetStream disabled,
		// conflicting subject ownership) is a genuine configuration
		// error and fails the boot loudly; a server that is down at
		// boot stays on the degrade-and-report path (the first
		// PublishRaw retries provisioning via ensureJetStream), so a
		// temporary outage delays delivery instead of failing the boot.
		if nc.Status() == nats.CONNECTED && len(b.jsCfg.Subjects) > 0 {
			ctx, cancel := context.WithTimeout(context.Background(), jsProvisionTimeout)
			err := b.ensureJetStream(ctx)
			cancel()
			switch {
			case errors.Is(err, errJSProvisionDeferred):
				// Another instance holds the lease, or the broker was too
				// slow (#5929): the next attempt retries.
				logger.Warn("eventbus: JetStream stream not provisioned yet — the next publish or consumer bind retries",
					"stream", b.jsCfg.Stream,
					"err", err,
				)
			case err != nil:
				nc.Close()
				return nil, err
			}
		}
		go b.reconcileJetStreamLoop(b.jsCfg.reconcileEvery)
	}
	return b, nil
}

// Subscribe registers h to run when an event with eventName is
// published to NATS. The first Subscribe for an event-name installs a
// NATS subscription on the matching subject; subsequent Subscribe
// calls append to the in-process handler list under the same
// subscription.
//
// With [NATSConfig.JetStream] configured (#4562), the first
// Subscribe instead binds a DURABLE JetStream consumer on the stream
// (filtered to eventName, explicit-ack): deliveries a downed consumer
// missed replay on recovery, handler success acks, a transient handler
// error naks for redelivery, and a permanent failure terms. See
// [JetStreamConfig] for the ack-wait/max-deliver knobs and the durable
// naming (queue-group semantics map onto the durable's load-balanced
// delivery). A durable another queue group or event already owns is
// refused: the handler receives nothing and [NATSBus.HealthCheck] fails
// (#5928). A durable deleted while the bus consumes it is not created again,
// not even by a later Subscribe: the handler receives nothing and the health
// check fails until the app is restarted.
//
// If installing the NATS subscription fails the error is logged but
// not returned — Bus.Subscribe doesn't return errors (matching
// LocalBus's contract). Treat this as configuration: a misconfigured
// connection should fail in NewNATS, not here.
//
// #4257: mirrors Publish's registry-backed typo guard on the subscribe
// side — if eventName isn't present in the
// LocalRegistry's Names() a warning is logged so a typo'd event name in
// a Subscribe call doesn't silently sit listening on a subject nothing
// will ever publish to. The subscription still proceeds; this is an
// observability aid, not a hard validation. The check uses the
// LocalRegistry's Names() accessor when available; non-local registries
// (custom Registry impls) skip the check.
func (b *NATSBus) Subscribe(eventName string, h Handler) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if lr, ok := b.registry.(*LocalRegistry); ok {
		if !registryHasName(lr, eventName) {
			b.logger.Warn("eventbus: subscribing to event not in registry — typo guard",
				"event", eventName,
				"hint", "add the event to gen/<entity>.yaml's events: block, then re-run `hexago gen`",
			)
		}
	}
	b.handlers[eventName] = append(b.handlers[eventName], h)
	if b.js != nil {
		// JetStream durable-consumer path (#4562): the first
		// Subscribe for an event binds a DURABLE consumer with explicit
		// ack instead of a core subscription — a handler that was down
		// during delivery replays on recovery, a nil-returning handler
		// acks, a transiently-failing one naks for redelivery, and a
		// permanent failure (undecodable bytes, expired enqueue-time
		// deadline) terms. Binding runs in a background loop so a NATS
		// that is down at boot (degrade-and-report mode) binds on
		// recovery instead of failing silently forever — mirroring how
		// core nats.Subscribe queues the subscription client-side.
		if b.jsConsumers[eventName] != nil || b.jsBinding[eventName] || b.jsLost[eventName] {
			return
		}
		b.jsBinding[eventName] = true
		go b.bindJSConsumerLoop(eventName)
		return
	}
	if _, exists := b.subs[eventName]; exists {
		return
	}
	var (
		sub *nats.Subscription
		err error
	)
	if b.queueGroup != "" {
		// Multi-replica deployment: use a queue subscription so exactly
		// one replica processes each published message.
		sub, err = b.nc.QueueSubscribe(eventName, b.queueGroup, b.makeMsgHandler(eventName))
	} else {
		// Single-replica or broadcast mode: every subscriber receives
		// every message.
		sub, err = b.nc.Subscribe(eventName, b.makeMsgHandler(eventName))
	}
	if err != nil {
		b.logger.Error("eventbus: NATS subscribe failed",
			"event", eventName,
			"err", err,
		)
		return
	}
	b.subs[eventName] = sub
}

// SubscribeBroadcast registers h for eventName like [NATSBus.Subscribe],
// but guarantees the underlying NATS subscription is a plain FAN-OUT
// subscribe — never the configured [NATSConfig.QueueGroup] queue
// subscription — so EVERY replica of this service receives every
// delivered message on the subject. It implements [BroadcastSubscriber];
// the consumer is the `awaits.mode: sync` outcome-subscription wiring,
// where the replica
// holding the in-process outbox.Barrier waiter must see the peer's
// Settled/Failed announcement itself.
//
// Subject-level precedence: hexago keeps ONE NATS subscription per
// subject (handlers fan in). If the subject was ALREADY subscribed as a
// queue subscription (a plain Subscribe call came first), the queue
// subscription is dropped and re-installed as broadcast — broadcast wins,
// because a queue-delivered subject only loses load-balancing (every
// consumer is idempotent by the substrate contract), while a
// queue-delivered sync-awaits outcome would spuriously time out N-1
// replicas' waiters. A later plain Subscribe on a broadcast subject
// keeps the broadcast subscription for the same reason. On a bus with no
// queue group configured, this is identical to Subscribe.
//
// JetStream composition (#4562): on a JetStream-configured bus this
// method deliberately STAYS a core-NATS LIVE subscription — fan-out, no
// durable replay — rather than binding a durable consumer. A replayed
// announcement has no waiter left to resolve (the blocked request either
// finished or timed out with the process), and an announcement missed
// while the service was down degrades to the visible pending row +
// retry_<action> recovery the sync timeout path already documents. Do
// not mix Subscribe and SubscribeBroadcast on ONE subject under a
// JetStream config (the generated wiring never does): the durable
// consumer and the live subscription would each dispatch the shared
// handler list, double-running the (idempotent) handlers per delivery.
func (b *NATSBus) SubscribeBroadcast(eventName string, h Handler) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if lr, ok := b.registry.(*LocalRegistry); ok {
		if !registryHasName(lr, eventName) {
			b.logger.Warn("eventbus: subscribing to event not in registry — typo guard",
				"event", eventName,
				"hint", "add the event to gen/<entity>.yaml's events: block, then re-run `hexago gen`",
			)
		}
	}
	b.handlers[eventName] = append(b.handlers[eventName], h)
	if sub, exists := b.subs[eventName]; exists {
		if sub.Queue == "" {
			// Already a broadcast subscription — nothing to upgrade.
			return
		}
		// Queue subscription installed first: upgrade to broadcast (see
		// the precedence note above). Unsubscribe errors are logged, not
		// fatal — the replacement subscribe below is the operative step.
		if err := sub.Unsubscribe(); err != nil {
			b.logger.Warn("eventbus: could not drop queue subscription during broadcast upgrade",
				"event", eventName,
				"err", err,
			)
		}
		delete(b.subs, eventName)
	}
	sub, err := b.nc.Subscribe(eventName, b.makeMsgHandler(eventName))
	if err != nil {
		b.logger.Error("eventbus: NATS broadcast subscribe failed",
			"event", eventName,
			"err", err,
		)
		return
	}
	b.subs[eventName] = sub
}

// Publish JSON-encodes event and forwards it on the NATS subject
// matching event.EventName(). The publish is fire-and-forget: errors
// returned by nats.Publish (encoding, full buffer, closed connection)
// surface here, but subscriber-side failures do not.
//
// Registry validation: if the published event
// name isn't present in the registry the publish still proceeds (we
// don't block the operator's call), but a warning is logged so typo'd
// event names don't silently disappear into NATS. The check uses the
// LocalRegistry's Names() accessor when available; non-local registries
// (custom Registry impls) skip the check.
//
// Each publish is wrapped in a producer span
// (`eventbus.publish <event>`) and the active trace context is
// injected into NATS message headers via [tracing.Inject]. Consumers
// running the NATSBus subscribe path (or any peer that uses W3C Trace
// Context propagation) extract these headers and become children of
// this producer span — yielding a coherent trace tree across pub/sub
// hops. Before [tracing.Init] runs, both span + inject are no-ops.
//
// #4258 (survivor of dupe #4259): if ctx is already Done (deadline
// passed / explicitly cancelled) when Publish is called, the publish is
// skipped entirely — no span is started, nc.PublishMsg is never
// invoked, a Warn is logged, and Publish returns nil. This mirrors
// [LocalBus.Publish]'s already-expired-context fail-fast (#3889) so
// identical application code behaves the same regardless of which Bus
// implementation is wired, instead of NATSBus silently publishing a
// message whose consumer-side deadline (propagated via injectDeadline)
// is already expired on arrival. Like LocalBus, inside an ambient
// txmanager transaction the skip returns the ctx error instead of nil,
// so the transaction rolls back rather than committing its write
// without the event (#5416).
func (b *NATSBus) Publish(ctx context.Context, event DomainEvent) error {
	name := event.EventName()

	if err := ctx.Err(); err != nil {
		b.logger.WarnContext(ctx, "eventbus: NATS publish skipped — context already done",
			"event", name,
			"reason", err,
		)
		return skippedPublishError(ctx, name, err)
	}

	ctx, span := tracing.StartSpan(ctx, "eventbus.publish "+name)
	defer span.End()

	if lr, ok := b.registry.(*LocalRegistry); ok {
		if !registryHasName(lr, name) {
			b.logger.WarnContext(ctx, "eventbus: publishing event not in registry — typo guard",
				"event", name,
				"hint", "add the event to gen/<entity>.yaml's events: block, then re-run `hexago gen`",
			)
		}
	}
	data, err := json.Marshal(event)
	if err != nil {
		wrapped := fmt.Errorf("eventbus: marshal %q: %w", name, err)
		span.SetStatus(codes.Error, wrapped.Error())
		span.RecordError(wrapped)
		return wrapped
	}

	msg := &nats.Msg{
		Subject: name,
		Data:    data,
		Header:  nats.Header{},
	}
	tracing.Inject(ctx, natsHeaderCarrier(msg.Header))
	// Deadline propagation (#344): when the publisher's ctx has a
	// deadline, serialize it into the envelope so the consumer-side
	// handler runs under the same budget. No-op when ctx has no
	// deadline (existing pre-deadline-propagation behavior).
	injectDeadline(ctx, msg.Header)
	// Issue #1117: carry the request-scoped tenant ID across the NATS
	// hop so consumer-side handlers see the same tenant claim as the
	// synchronous HTTP/gRPC path. No-op when ctx has no tenant claim.
	injectTenantID(ctx, msg.Header)
	// Issue #3407: carry the request-scoped i18n locale across the NATS
	// hop so a consumer-side handler calling i18n.TC resolves the same
	// locale it would on the in-process LocalBus path (tenant + deadline
	// already propagate; locale did not). No-op when ctx has no locale
	// explicitly attached — the process default is not propagated.
	injectLocale(ctx, msg.Header)

	// When an IntersvcSigner is configured, mint a signed JWT
	// that carries the tenant_id claim. The consumer-side verifier will
	// extract the tenant from the verified claims and IGNORE the plaintext
	// TenantIDHeader. This mirrors the verified path on HTTP/gRPC and closes
	// the asymmetric-weak-hop gap on the NATS transport.
	if b.intersvcSigner != nil {
		tenantID := intersvcauth.TenantFromContext(ctx)
		var tok string
		if ts, ok := b.intersvcSigner.(interface {
			SignWithTenantID(ctx context.Context, caller, callee, tenantID string) (string, error)
		}); ok {
			tok, err = ts.SignWithTenantID(ctx, b.intersvcCaller, b.intersvcCallee, tenantID)
		} else {
			// #1996: the signer does not implement SignWithTenantID, so the
			// tenant ID carried in ctx will NOT be embedded in the JWT. Log a
			// loud warning so operators know tenant propagation is degraded on
			// this hop. Use SignWithTenantID-capable signers (e.g.
			// intersvcauth.JWTSigner) to avoid this.
			b.logger.WarnContext(ctx, "eventbus: IntersvcSigner does not implement SignWithTenantID — tenant ID will NOT be embedded in the JWT; configure a signer that implements SignWithTenantID for full tenant propagation",
				"event", name,
				"hint", "use intersvcauth.NewJWTSigner which implements SignWithTenantID",
			)
			tok, err = b.intersvcSigner.Sign(ctx, b.intersvcCaller, b.intersvcCallee)
		}
		if err != nil {
			wrapped := fmt.Errorf("eventbus: mint intersvc token for %q: %w", name, err)
			span.SetStatus(codes.Error, wrapped.Error())
			span.RecordError(wrapped)
			return wrapped
		}
		msg.Header.Set(TenantAuthHeader, tok)
		// sec-eventbus-01 / #2451: strip the redundant plaintext TenantIDHeader
		// that injectTenantID set above. In signed mode the consumer-side
		// extractVerifiedTenantID ignores the plaintext header and reads only
		// the verified JWT — so carrying both gives zero benefit and leaks the
		// tenant ID in cleartext to any actor with '>' subscribe rights on the
		// cluster. Deleting it removes the unnecessary exposure.
		msg.Header.Del(TenantIDHeader)
	}

	if err := b.nc.PublishMsg(msg); err != nil {
		wrapped := fmt.Errorf("eventbus: publish %q: %w", name, err)
		span.SetStatus(codes.Error, wrapped.Error())
		span.RecordError(wrapped)
		return wrapped
	}
	return nil
}

// PublishRaw implements the transactional outbox's raw transport seam
// ([github.com/inxpired/hexago-runtime/outbox.RawPublisher]; #4562):
// it sends already-serialized payload bytes to
// subject VERBATIM — no registry decode, no re-marshal — re-attaching
// the headers captured at enqueue time (tenant claim, W3C traceparent,
// request locale; the outbox no longer captures the request deadline,
// #5117). The generated outboxRelayPublisher shim type-asserts
// for this method and, once a project's transport bus is a *NATSBus
// (e.g. after `hexago make eventbus --backend nats`), routes every
// relay-drained publish through this native path automatically — no
// regeneration needed.
//
// Unlike [NATSBus.Publish], no tracing span is started and no fresh
// trace context is injected — the stored traceparent header IS the
// producer context of the original business request, and overwriting it
// would detach the asynchronously-drained event from its originating
// trace. Nor does it re-run injectDeadline / injectTenantID — the caller
// (the outbox [Relay]) already captured those as plain headers at
// enqueue time, and forwarding them byte-for-byte is the whole point of
// the raw seam: a re-derived header (e.g. re-signing from the CURRENT
// ctx's tenant, which is the relay's background ctx, not the original
// publisher's) would silently replace the enqueue-time propagation
// context with the wrong one.
//
// Tenant security (sec-eventbus-01): when an IntersvcSigner is
// configured, the plaintext [TenantIDHeader] captured at enqueue is
// converted at this on-the-wire boundary into a signed [TenantAuthHeader]
// JWT and the plaintext header is stripped — exactly mirroring Publish —
// so outbox-drained events carry the same non-forgeable tenant claim as
// direct publishes, and the tenant ID is never exposed in cleartext on
// the cluster.
//
// Delivery gate: with [NATSConfig.JetStream] configured, the publish
// goes through JetStream and returns nil ONLY when the broker answers
// with a PubAck — i.e. the stream has durably stored the message. Any
// other outcome (stream missing, JetStream disabled, timeout) returns an
// error, which the outbox relay treats as a failed attempt: the record
// stays durable and is retried, never marked delivered. A publish to one
// of the bus's own [JetStreamConfig.Subjects] that gets no stream
// response first re-provisions the stream and retries once (#5417): the
// stream was deleted, or another replica stripped the subject, after this
// bus cached it as ready. Provisioning that cannot finish because another
// instance holds the stream's lease (#5929, see [JetStreamConfig]) is
// returned as an error too, so the record is retried. Without
// JetStream the publish is core-NATS fire-and-forget (buffer acceptance
// only), preserving the pre-JetStream contract.
//
// If ctx is already Done when PublishRaw is called, it returns ctx.Err()
// immediately, before touching the connection — the relay's retry.Do
// treats that as a failed attempt (backoff, then Requeue), so a
// stale-context call never gets marked delivered. This differs
// deliberately from [NATSBus.Publish]'s already-expired-context
// fail-fast (which swallows the error and returns nil): Publish is
// called by request-scoped code where "silently skip, don't fail the
// request" is correct, but PublishRaw must report the failure so the
// record stays durable and is retried — it must never be silently
// treated as delivered.
func (b *NATSBus) PublishRaw(ctx context.Context, subject string, payload []byte, headers map[string]string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	msg := &nats.Msg{
		Subject: subject,
		Data:    payload,
		Header:  nats.Header{},
	}
	for k, v := range headers {
		msg.Header.Set(k, v)
	}
	if b.intersvcSigner != nil {
		// The enqueue-time tenant claim rides the plaintext header inside
		// the record (at rest in the service's own store — fine); on the
		// wire it must become the signed JWT, mirroring Publish.
		tenantID := msg.Header.Get(TenantIDHeader)
		var (
			tok string
			err error
		)
		if ts, ok := b.intersvcSigner.(interface {
			SignWithTenantID(ctx context.Context, caller, callee, tenantID string) (string, error)
		}); ok {
			tok, err = ts.SignWithTenantID(ctx, b.intersvcCaller, b.intersvcCallee, tenantID)
		} else {
			// #1996 (raw-path mirror): without SignWithTenantID the JWT
			// cannot embed the tenant — warn loudly, as Publish does.
			b.logger.WarnContext(ctx, "eventbus: IntersvcSigner does not implement SignWithTenantID — tenant ID will NOT be embedded in the JWT; configure a signer that implements SignWithTenantID for full tenant propagation",
				"subject", subject,
				"hint", "use intersvcauth.NewJWTSigner which implements SignWithTenantID",
			)
			tok, err = b.intersvcSigner.Sign(ctx, b.intersvcCaller, b.intersvcCallee)
		}
		if err != nil {
			return fmt.Errorf("eventbus: mint intersvc token for raw publish %q: %w", subject, err)
		}
		msg.Header.Set(TenantAuthHeader, tok)
		msg.Header.Del(TenantIDHeader)
	}
	if b.js != nil {
		if err := b.ensureJetStream(ctx); err != nil {
			return err
		}
		_, err := b.js.PublishMsg(ctx, msg)
		if errors.Is(err, jetstream.ErrNoStreamResponse) && b.ownsSubject(subject) {
			// No stream captures a subject this bus provisioned: the cached
			// ready flag is stale (the stream was deleted, or an old replica
			// rewrote its subject list). Re-provision — which merges this
			// bus's subjects back in — and retry once (#5417). Nothing was
			// stored by the failed attempt, and the record's Nats-Msg-Id
			// dedups the retry regardless.
			b.resetJetStreamReady()
			if err := b.ensureJetStream(ctx); err != nil {
				return err
			}
			_, err = b.js.PublishMsg(ctx, msg)
		}
		if err != nil {
			return fmt.Errorf("eventbus: jetstream publish %q: %w", subject, err)
		}
		return nil
	}
	if err := b.nc.PublishMsg(msg); err != nil {
		return fmt.Errorf("eventbus: publish raw %q: %w", subject, err)
	}
	return nil
}

// errTenantAuthRejected marks a delivery whose signed tenant claim
// ([TenantAuthHeader]) is present but fails verification — tampered,
// wrong key or audience, unknown issuer, or expired. dispatchWire wraps it
// together with [errPermanentDelivery]: the handlers never run (#5113) and
// a JetStream consumer Terms the message, because redelivering identical
// bytes can never verify.
var errTenantAuthRejected = errors.New("eventbus: tenant auth verification failed")

// tenantVerifierAt is the optional verifier capability the bus prefers on
// the durable path: verify the token's temporal claims at a given instant
// (intersvcauth.JWTVerifier.VerifyFullAt, #5113).
//
// The bus only ever passes a real instant: the broker's store time for a
// JetStream delivery (bounded by [NATSBus.boundStoreTime]: never older
// than the redelivery horizon, never ahead of the bus clock by more than
// the clock skew), or the bus clock when the verifier has no VerifyFull.
// A delivery with no usable store time (live core NATS, JetStream
// metadata that failed to parse, or a store time older than the horizon
// or ahead of the bus clock by more than the clock skew) is judged by
// VerifyFull at the verifier's own clock instead, so an
// implementation may apply at literally and never has to treat a zero
// instant as "now".
type tenantVerifierAt interface {
	VerifyFullAt(ctx context.Context, token, expectedCallee string, at time.Time) (intersvcauth.JWTClaims, error)
}

// storeTimeHorizon is the resolved [NATSConfig.TenantTokenRedeliveryHorizon]
// ([DefaultTenantTokenRedeliveryHorizon] on a bus not built by NewNATS).
func (b *NATSBus) storeTimeHorizon() time.Duration {
	if b.tenantTokenHorizon > 0 {
		return b.tenantTokenHorizon
	}
	return DefaultTenantTokenRedeliveryHorizon
}

// boundStoreTime decides whether a JetStream store time may be the
// instant a signed tenant token is judged at (#5113 follow-up). The store
// time is parsed from the delivery's reply subject; nats-server builds it,
// but nothing ties a delivered message to the server, so a principal
// allowed to publish to the consumer's inbox can put any timestamp there
// and make a long-expired captured token verify inside its old validity
// window. It returns storedAt when it lies within [now - horizon,
// now + skew]. Otherwise it returns the zero time and why the store time
// was ignored, and the caller judges the token at consume time:
//
//   - older than the horizon: an old capture is as useless as on a live
//     delivery;
//   - ahead of now by more than [intersvcauth.DefaultClockSkew]: a broker
//     clock running ahead of the consumer (or a consumer clock running
//     behind) puts every delivery here, so rejecting it would Term every
//     signed message on the consumer. A future instant gives a forger
//     nothing: exp is judged more strictly later, and the signer never
//     mints a future iat or nbf.
func (b *NATSBus) boundStoreTime(storedAt, now time.Time) (judged time.Time, ignoredWhy string) {
	if storedAt.After(now.Add(intersvcauth.DefaultClockSkew)) {
		return time.Time{}, fmt.Sprintf("the JetStream store time %s is %v ahead of the consumer clock, more than the %v clock skew",
			storedAt.UTC().Format(time.RFC3339), storedAt.Sub(now).Round(time.Second), intersvcauth.DefaultClockSkew)
	}
	if now.Sub(storedAt) > b.storeTimeHorizon() {
		return time.Time{}, fmt.Sprintf("the JetStream store time %s is older than the %v tenant-token redelivery horizon",
			storedAt.UTC().Format(time.RFC3339), b.storeTimeHorizon())
	}
	return storedAt, ""
}

// tenantVerifierFull is the claims-returning verifier capability
// (intersvcauth.JWTVerifier.VerifyFull) the bus uses to read tenant_id.
type tenantVerifierFull interface {
	VerifyFull(ctx context.Context, token, expectedCallee string) (intersvcauth.JWTClaims, error)
}

// extractVerifiedTenantID implements tenant verification. It has three
// modes depending on bus configuration:
//
//  1. Verifier configured: verify the JWT in [TenantAuthHeader]; extract
//     tenant from the verified claims. The plaintext [TenantIDHeader] is
//     ignored to prevent forged-header injection. If the token is absent,
//     log a Warn (once) and return ctx unchanged — the publisher had no
//     tenant. If the token is PRESENT but fails verification (tampered,
//     wrong key/audience/issuer, expired), return an error wrapping
//     errTenantAuthRejected: the delivery must not run tenantless (#5113;
//     before, it logged a Warn and dispatched every handler without a
//     tenant, and JetStream then acked the message).
//
//  2. No verifier, but plaintext header present: use the plaintext
//     [TenantIDHeader] as before (backward-compatible) and emit a Warn
//     log so operators know the hop is unauthenticated.
//
//  3. No verifier, no plaintext header: return ctx unchanged (no tenant
//     claim) — the no-tenant path.
//
// storedAt is when the broker durably stored the message (JetStream
// metadata; zero for a live core-NATS delivery). With a verifier that
// offers VerifyFullAt, the token's expiry is evaluated at storedAt: the
// token only has to have been valid when the broker accepted the message,
// so a replay or redelivery after publish — a consumer restart, a
// retry-later deferral, a nak backoff — still carries its tenant.
// storedAt is parsed from the reply subject, which a principal allowed to
// publish to the consumer's inbox can forge, so it is bounded first
// ([NATSBus.boundStoreTime]): one older than the redelivery horizon, or
// ahead of the bus clock by more than the clock skew, is ignored. A zero
// (or ignored) storedAt, and verifiers without VerifyFullAt, are
// evaluated at consume time: the zero is never forwarded to a verifier.
func (b *NATSBus) extractVerifiedTenantID(ctx context.Context, headers nats.Header, eventName string, storedAt time.Time) (context.Context, error) {
	if b.intersvcVerifier != nil {
		tok := headers.Get(TenantAuthHeader)
		if tok == "" {
			// Signed auth header absent — no tenant claim propagated. This
			// is EXPECTED when the publisher had no tenant in ctx, but it
			// equally fires when the publishing NATSBus has no
			// IntersvcSigner configured at all — a real mixed-rollout
			// misconfiguration where the publisher may still be writing the
			// actual tenant into the plaintext TenantIDHeader while this
			// (verifier-only) consumer can never see it. Without a log line
			// here, that misconfiguration is permanently and silently
			// invisible. Warn at most ONCE per bus instance, mirroring
			// warnDegradedOnce below, so a genuinely tenant-less publisher
			// (the common case) doesn't flood the log pipeline at
			// throughput (#3898, #4000).
			b.warnMissingSignedTenantOnce.Do(func() {
				b.logger.WarnContext(ctx, "eventbus: NATS message has no signed tenant header though IntersvcVerifier is configured — tenant context NOT propagated; this is expected when the publisher had no tenant, but also fires if the publisher's IntersvcSigner is unconfigured (mixed-rollout misconfiguration)",
					"event", eventName,
					"header", TenantAuthHeader,
				)
			})
			return ctx, nil
		}
		// The verification outcome must not depend on the dispatch
		// deadline: an expired-on-arrival deadline is classified on its
		// own by dispatchWire.
		vctx := context.WithoutCancel(ctx)
		var (
			tenantID string
			err      error
		)
		// The zero storedAt of a live delivery must never reach a custom
		// VerifyFullAt: only JWTVerifier maps zero to "now", and an
		// implementation applying it literally would judge the token at
		// year 1, where an expired token still verifies.
		atV, hasAt := b.intersvcVerifier.(tenantVerifierAt)
		fullV, hasFull := b.intersvcVerifier.(tenantVerifierFull)
		// The store time comes from the delivery's reply subject, which an
		// inbox publisher can forge: use it only inside the redelivery
		// horizon and the clock skew. One outside them (older than the
		// horizon, or from a broker clock running ahead) is judged at
		// consume time below.
		var ignoredWhy string
		if hasAt && !storedAt.IsZero() {
			now := time.Now()
			if storedAt.After(now.Add(intersvcauth.DefaultClockSkew)) {
				// Not an error (a skewed broker clock puts every delivery
				// here) but worth one line: it is the signal to fix the
				// clocks, and the token is judged at consume time.
				b.warnFutureStoreTimeOnce.Do(func() {
					b.logger.Warn("eventbus: JetStream store time is ahead of the consumer clock by more than the allowed skew — signed tenant tokens are judged at consume time instead; check clock sync between the broker and this service (logged once per bus)",
						"event", eventName,
						"ahead", storedAt.Sub(now).Round(time.Second),
						"skew", intersvcauth.DefaultClockSkew,
					)
				})
			}
			storedAt, ignoredWhy = b.boundStoreTime(storedAt, now)
		}
		switch {
		case hasAt && !storedAt.IsZero():
			var claims intersvcauth.JWTClaims
			claims, err = atV.VerifyFullAt(vctx, tok, b.intersvcCallee, storedAt)
			tenantID = claims.TenantID
		case hasFull:
			var claims intersvcauth.JWTClaims
			claims, err = fullV.VerifyFull(vctx, tok, b.intersvcCallee)
			tenantID = claims.TenantID
		case hasAt:
			// VerifyFullAt without VerifyFull, and no store time: judge
			// the token now, on the bus clock.
			var claims intersvcauth.JWTClaims
			claims, err = atV.VerifyFullAt(vctx, tok, b.intersvcCallee, time.Now())
			tenantID = claims.TenantID
		default:
			// Plain Verifier without VerifyFull — verify signature/expiry
			// but can't extract tenant_id: a valid token dispatches
			// tenantless, an invalid one is rejected like any other.
			_, err = b.intersvcVerifier.Verify(vctx, tok, b.intersvcCallee)
		}
		if err != nil {
			if ignoredWhy != "" {
				return ctx, fmt.Errorf("%w: %w (judged at consume time: %s)", errTenantAuthRejected, err, ignoredWhy)
			}
			return ctx, fmt.Errorf("%w: %w", errTenantAuthRejected, err)
		}
		if tenantID == "" {
			return ctx, nil
		}
		return intersvcauth.WithTenantContext(ctx, tenantID), nil
	}

	// No verifier configured — degraded plaintext mode.
	tid := headers.Get(TenantIDHeader)
	if tid == "" {
		return ctx, nil
	}
	// Warn at most ONCE per bus instance so operators know the hop is
	// unauthenticated without flooding the log pipeline at multi-tenant
	// throughput. warnDegradedOnce ensures this fires exactly once across
	// all messages received by this NATSBus (obs-eventbus-01 / #2437).
	// In production, configure NATSConfig.IntersvcSigner + IntersvcVerifier
	// to use the signed JWT path instead.
	b.warnDegradedOnce.Do(func() {
		b.logger.WarnContext(ctx, "eventbus: NATS tenant ID accepted from plaintext header — configure IntersvcSigner/Verifier to enable signed verification",
			"event", eventName,
			"hint", "set NATSConfig.IntersvcSigner and IntersvcVerifier to enable signed tenant propagation",
		)
	})
	return intersvcauth.WithTenantContext(ctx, tid), nil
}

// registryHasName reports whether name appears in the LocalRegistry's
// factories map. Inlined here (rather than added as a method on
// LocalRegistry) because it's only used by NATSBus's Publish hook —
// keeping it private to nats.go avoids inflating LocalRegistry's
// surface for one call site.
func registryHasName(r *LocalRegistry, name string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.factories[name]
	return ok
}

// isDrainingStatus reports whether st is one of the client's two drain
// phases, i.e. a Drain is already in progress on this connection.
func isDrainingStatus(st nats.Status) bool {
	return st == nats.DRAINING_SUBS || st == nats.DRAINING_PUBS
}

// drainErrorIsNew reports whether after is an error the drain phase
// produced: non-nil, and not the (sticky) error the connection already
// carried before Drain was called. errors.Is rather than == so a wrapped
// form of the earlier error is still recognised as the earlier error.
func drainErrorIsNew(before, after error) bool {
	if after == nil {
		return false
	}
	return before == nil || !errors.Is(after, before)
}

// natsDrainFlushBudget mirrors the client's own FlushTimeout inside
// drainConnection (nats.go v1.53.1: a fixed 5 s after the subscription
// drain phase, before the connection is closed). natsDrainSlack covers
// scheduling. Together they make Close's outer bound strictly larger than
// nc.Opts.DrainTimeout so the client's own timeout always resolves first.
const (
	natsDrainFlushBudget = 5 * time.Second
	natsDrainSlack       = time.Second
)

// Close drains and closes the underlying NATS connection, blocking until
// the drain has genuinely finished — not merely until Drain returns.
// [nats.Conn.Drain] only flips the connection into a draining state and
// launches its own completion work in a background goroutine, returning
// nil immediately; its godoc says as much ("Use the ClosedCB option to
// know when the connection has moved from draining to closed"). Close
// closes that gap by waiting on a [nats.Conn.StatusChanged] listener
// (registered before Drain is called, so no status transition can be
// missed) for the connection to reach [nats.CLOSED], bounded by the
// connection's configured drain timeout ([nats.DrainTimeout], 30s by
// default) so a server that never finishes draining can't hang Close
// forever.
//
// Any in-flight subscriptions are flushed first; pending publishes block
// up to the connection's drain timeout. Returns [ErrDrainSkipped] (wrapped,
// naming the status) when the connection was not CONNECTED and so nothing
// could be drained (#4812), the connection-level
// error from Drain when it fails, the drain error the client recorded
// when the connection reached CLOSED after a drain that did NOT finish
// (wrapping [nats.ErrDrainTimeout] — in-flight subscriptions were cut
// off, #4809), or a timeout error when the connection never reaches
// CLOSED within the outer bound.
//
// CLOSED alone is not evidence of a clean drain: the client closes the
// connection whether the drain completed or timed out, and records the
// difference only in [nats.Conn.LastError]. Close reads that after the
// status transition — against a snapshot taken before Drain, so an
// unrelated error from earlier in the connection's life is not reported
// as a drain failure.
func (b *NATSBus) Close() error {
	// #4562: stop JetStream durable consumers (and any pending
	// rebind loops) BEFORE draining the connection, so no consume
	// callback races the drain. No-op without a JetStream config.
	b.stopJetStreamConsumers()

	closed := b.nc.StatusChanged(nats.CLOSED)
	defer b.nc.RemoveStatusListener(closed)

	// A connection that is not CONNECTED cannot be drained: the client's
	// Drain() refuses a connecting/reconnecting connection with its bare
	// ErrConnectionReconnecting (after closing it), and a DISCONNECTED one
	// with reconnects disabled would only time out against a server that is
	// gone. Close it here and say what happened, in a classifiable error
	// (#4812). CLOSED falls through to Drain's own ErrConnectionClosed;
	// DRAINING_* means a concurrent Close already owns the drain.
	if st := b.nc.Status(); st != nats.CONNECTED && st != nats.CLOSED && !isDrainingStatus(st) {
		b.nc.Close()
		return fmt.Errorf("%w (status=%s): nothing was drained; in-flight deliveries and reconnect-buffered publishes are lost", ErrDrainSkipped, st)
	}

	// Snapshot the connection's last error BEFORE draining: LastError is
	// sticky, and the drain phase is the only window whose errors this
	// method may attribute to the drain.
	//
	// The verdict cannot be cleared underneath us: the only writer of
	// `nc.err = nil` in the client is doReconnect, and its three launch
	// sites (nats.go v1.53.1) are each out of reach during the drain window
	// for a different reason — enumerated so a re-check by grep finds what
	// this comment claims:
	//   - processOpErr: reconnects only under `AllowReconnect && status ==
	//     CONNECTED`; DRAINING_SUBS / DRAINING_PUBS are not CONNECTED, so a
	//     server drop mid-drain goes to DISCONNECTED with the error kept.
	//   - connect(): the RetryOnFailedConnect path, which runs at
	//     construction, before this bus exists.
	//   - ForceReconnect(): an exported API nothing in this package calls;
	//     a caller invoking it concurrently with Close is misuse, not a
	//     path this method defends against.
	// Close called while the connection is already RECONNECTING never
	// reaches this snapshot: the status guard above returns ErrDrainSkipped
	// first (#4812).
	before := b.nc.LastError()

	if err := b.nc.Drain(); err != nil {
		return fmt.Errorf("eventbus: drain: %w", err)
	}

	select {
	case <-closed:
		if after := b.nc.LastError(); drainErrorIsNew(before, after) {
			if errors.Is(after, nats.ErrDrainTimeout) {
				return fmt.Errorf("eventbus: drain: timed out — in-flight subscriptions did not finish within the connection's drain timeout and were cut off: %w", after)
			}
			return fmt.Errorf("eventbus: drain: %w", after)
		}
		return nil
	case <-time.After(b.drainTimeout):
		return fmt.Errorf("eventbus: drain: timed out after %s waiting for connection to close (status=%s)", b.drainTimeout, b.nc.Status())
	}
}

// Conn returns the underlying *nats.Conn. Exposed for callers that
// need to plumb the connection into other NATS-aware components
// (JetStream, KV, request/reply); routine pub/sub work goes through
// Bus.
func (b *NATSBus) Conn() *nats.Conn { return b.nc }

// HealthCheck returns a [healthz.Check] that reports NATS connection
// health and, under JetStream, fails while a subscriber of this bus is
// refused its durable consumer because another queue group or event owns
// that name (#5928), and from the moment the bus learns that a durable it
// consumed was deleted (see [JetStreamConfig]) until the app is restarted. The returned check is suitable for registration
// with healthz.Registry:
//
//	readyz.Register(bus.HealthCheck("nats"))
//
// [WireEventBusNATS] calls this automatically so projects swapped to
// the NATS backend by `hexago make eventbus --backend nats` get
// /readyz NATS liveness out of the box — no operator action required.
//
// The underlying probe calls [nats.Conn.Status]: nil iff the
// connection is in the [nats.CONNECTED] state, a descriptive error
// otherwise (DISCONNECTED, RECONNECTING, CLOSED, etc.).
//
// name is the label rendered in the JSON /readyz response — defaults
// to "nats" if empty.
func (b *NATSBus) HealthCheck(name string) healthzCheck {
	if name == "" {
		name = "nats"
	}
	return natsHealthCheck{name: name, nc: b.nc, bus: b}
}

// healthzCheck is the minimal interface from healthz that
// NATSBus satisfies without importing the healthz package (avoiding a
// circular dependency). Callers that want to pass the check to a
// healthz.Registry call health.Register with the concrete return of
// HealthCheck, which implements healthz.Check via the same Name/Probe
// surface.
type healthzCheck interface {
	Name() string
	Probe(ctx context.Context) error
}

// natsHealthCheck is the concrete Check returned by NATSBus.HealthCheck.
// Implements the healthzCheck interface (and therefore healthz.Check)
// without importing healthz — keeping the eventbus package
// free of the healthz dependency. Every field is comparable, so a caller may
// compare checks or key a map by them.
type natsHealthCheck struct {
	name string
	nc   *nats.Conn
	bus  *NATSBus // asked for its deleted and refused durable consumers
}

// Name returns the registered label of this health check (used by the healthz registry to identify the probe).
func (c natsHealthCheck) Name() string { return c.name }

// Probe returns an error if the NATS connection is not in the CONNECTED state, if a JetStream subscriber's durable consumer was deleted while the bus consumed it, or if one is refused its durable consumer (#5928).
func (c natsHealthCheck) Probe(ctx context.Context) error {
	if c.nc == nil {
		return errors.New("nats.Conn is nil")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if status := c.nc.Status(); status != nats.CONNECTED {
		return fmt.Errorf("nats not connected: status=%s", status)
	}
	return errors.Join(c.bus.jsLostErr(), c.bus.jsClashErr())
}

// makeMsgHandler builds the nats.MsgHandler for the core-NATS subscribe
// path: it forwards the wire message to [NATSBus.dispatchWire] and
// discards the outcome — core NATS is fire-and-forget, so there is
// nothing to acknowledge; every failure mode is already logged inside
// the dispatch.
//
// The handler captures eventName by value so each subscription has a
// stable name across goroutine reentry.
func (b *NATSBus) makeMsgHandler(eventName string) nats.MsgHandler {
	return func(msg *nats.Msg) {
		_ = b.dispatchWire(eventName, msg.Header, msg.Data, time.Time{})
	}
}

// ErrDrainSkipped is returned by [NATSBus.Close] when the connection was
// not CONNECTED at the moment Close was called (RECONNECTING, DISCONNECTED
// or CONNECTING). Such a connection cannot be drained: the client's
// Drain() (nats.go v1.53.1) refuses a connecting/reconnecting connection
// with its bare ErrConnectionReconnecting after closing it, so in-flight
// deliveries and reconnect-buffered publishes are dropped. Before #4812
// Close surfaced that as "eventbus: drain: nats: connection reconnecting"
// — an error, not nil, but one that named neither the status nor the
// consequence, and one the generated main then discarded with `_ =`.
// This sentinel classifies the case so callers that accept a server outage
// at shutdown can errors.Is against it and downgrade it to a warning,
// while everyone else sees, in words, that nothing was drained.
var ErrDrainSkipped = errors.New("eventbus: drain skipped: connection was not connected")

// errPermanentDelivery marks a delivery whose failure can NEVER succeed
// on redelivery — undecodable bytes, or an enqueue-time deadline that
// had already expired on arrival. The core-NATS path ignores the
// distinction (fire-and-forget); the JetStream durable-consumer path
// (#4562) branches on it: a permanent failure is Term'd (never
// redelivered — retrying identical bytes forever is a poison loop) while
// a transient handler error is Nak'd for redelivery.
var errPermanentDelivery = errors.New("permanent delivery failure")

// dispatchWire decodes one wire message through the registry and
// dispatches it to every in-process handler registered for eventName,
// after restoring the propagated context (trace, deadline, tenant,
// locale). Shared by the core-NATS subscription handler and the
// JetStream durable-consumer callback. Errors are logged and joined per
// handler; the joined error is logged once at end-of-dispatch and
// returned so an acking transport can Nak.
//
// Returns nil when every handler succeeded; an error wrapping
// [errPermanentDelivery] for the never-succeeds cases (decode failure,
// deadline already expired on arrival, a signed tenant claim that fails
// verification — #5113); the joined handler error otherwise (transient —
// a redelivery may succeed).
//
// storedAt is when the broker durably stored the message (JetStream
// metadata); zero for a live core-NATS delivery. It is the instant the
// signed tenant token's expiry is judged at (#5113).
//
// Handler panics are recovered (matching [LocalBus.callHandler]'s
// contract) so a panicking handler does not terminate the subscription
// goroutine or skip sibling handlers — the panic is converted to an
// error, logged, and joined with any other failures. Issue #1015.
func (b *NATSBus) dispatchWire(eventName string, header nats.Header, data []byte, storedAt time.Time) error {
	// Extract W3C Trace Context from message
	// headers (no-op when headers absent — falls back to a fresh
	// root context) and start a consumer span around the dispatch.
	// When the publishing peer used `tracing` (or any
	// OTEL-compatible pub-side propagator) the consumer span
	// becomes a child of the producer span, closing the loop.
	//
	// Validate the W3C traceparent header before
	// propagation. An invalid or all-zero trace/span-id is stripped
	// from the header copy so tracing.Extract sees no traceparent
	// and starts a fresh root span instead of propagating a forged
	// context. We copy the header before mutating so the original
	// message is not modified (nats.Header has no Clone method;
	// we build the copy manually). Log at Debug so operators can see
	// drops during integration testing; this is not a Warn because
	// the event is benign at steady-state.
	carrier := cloneNATSHeader(header)
	if tp := carrier.Get(traceparentHeader); tp != "" && !validTraceparent(tp) {
		b.logger.DebugContext(context.Background(),
			"eventbus: NATS traceparent header invalid — dropping before propagation",
			"event", eventName,
			"traceparent", tp,
		)
		carrier.Set(traceparentHeader, "")
	}
	ctx := tracing.Extract(context.Background(), carrier)
	// Deadline propagation (#344): inherit the publisher's
	// deadline when one was carried on the envelope. Already-
	// expired deadlines yield an immediately-cancelled ctx so
	// stale messages fail fast without dispatching handlers.
	ctx, cancel := extractDeadline(ctx, header, b.logger)
	defer cancel()
	// #5420: bound every dispatch by the bus handler timeout. Nested
	// deadlines take the earlier one, so this also clamps a far-off
	// header deadline; an already-expired header deadline still wins and
	// is classified permanent below. A dispatch with no header deadline
	// ran on context.Background() before, so one hung handler stalled the
	// subscription indefinitely.
	if b.handlerTimeout > 0 {
		var cancelTimeout context.CancelFunc
		ctx, cancelTimeout = context.WithTimeoutCause(ctx, b.handlerTimeout, errHandlerTimeout)
		defer cancelTimeout()
	}
	// Issue #1117: restore the request-scoped tenant ID.
	// When an IntersvcVerifier is configured, verify the signed JWT in
	// TenantAuthHeader and extract the tenant from its claims — the
	// plaintext TenantIDHeader is ignored to prevent forged-header
	// injection. When no verifier is configured, fall back to the
	// plaintext TenantIDHeader (backward-compatible) and emit a Warn
	// so operators know the hop is unauthenticated. #5113: a token that
	// is present but fails verification rejects the delivery below; its
	// expiry is judged at storedAt on the durable path.
	ctx, tenantErr := b.extractVerifiedTenantID(ctx, header, eventName, storedAt)
	// Issue #3407: restore the request-scoped i18n locale carried on
	// the envelope so a handler calling i18n.TC resolves the publishing
	// request's locale — not the consumer process default. No-op when
	// the header is absent (the consumer falls back to its own default,
	// matching LocalBus).
	ctx = extractLocale(ctx, header)
	ctx, span := tracing.StartSpan(ctx, "eventbus.consume "+eventName)
	defer span.End()

	// #5113: never run handlers tenantless for a message whose signed
	// tenant claim failed verification. Before, the claim was dropped
	// with a Warn, every handler ran without a tenant, and a JetStream
	// consumer then acked the message for good. Permanent: identical
	// bytes can never verify, so the durable consumer Terms it (the
	// message stays in the stream for inspection).
	if tenantErr != nil {
		span.SetStatus(codes.Error, tenantErr.Error())
		span.RecordError(tenantErr)
		b.logger.ErrorContext(ctx, "eventbus: NATS tenant auth verification failed — delivery rejected, no handler ran",
			"event", eventName,
			"header", TenantAuthHeader,
			"err", tenantErr,
		)
		return fmt.Errorf("eventbus: %q: %w: %w", eventName, tenantErr, errPermanentDelivery)
	}

	// Issue #1615: fail-fast guard — if the propagated deadline has
	// ALREADY expired by the time the consumer processes the message,
	// skip dispatch entirely. The ctx was cancelled by extractDeadline
	// (past-deadline → immediately-cancelled context), so ctx.Err()
	// is non-nil at this point. Dispatching handlers that would
	// immediately see a done context wastes resources and can produce
	// misleading partial results. Log at Warn so operators can tune
	// their NATS queue depths if this fires frequently. Permanent for
	// an acking transport: the enqueue-time deadline can only recede
	// further into the past, so redelivering the message forever would
	// be a poison loop.
	if err := ctx.Err(); err != nil {
		span.SetStatus(codes.Error, err.Error())
		span.RecordError(err)
		b.logger.WarnContext(ctx, "eventbus: NATS message skipped — deadline already expired on arrival",
			"event", eventName,
			"reason", err,
		)
		return fmt.Errorf("eventbus: deadline expired on arrival for %q: %w", eventName, errPermanentDelivery)
	}

	ev, err := b.registry.Decode(eventName, data)
	if err != nil {
		wrapped := fmt.Errorf("eventbus: decode %q: %w", eventName, err)
		span.SetStatus(codes.Error, wrapped.Error())
		span.RecordError(wrapped)
		b.logger.ErrorContext(ctx, "eventbus: NATS decode failed",
			"event", eventName,
			"err", err,
		)
		return fmt.Errorf("eventbus: decode %q: %w", eventName, errPermanentDelivery)
	}
	b.mu.RLock()
	hs := append([]Handler(nil), b.handlers[eventName]...)
	b.mu.RUnlock()

	var errs []error
	for i, h := range hs {
		if err := b.callNATSHandler(ctx, h, ev, eventName, i); err != nil {
			errs = append(errs, err)
		}
	}
	if errors.Is(context.Cause(ctx), errHandlerTimeout) {
		// #5420: name the bus bound, so a cancelled handler is not
		// mistaken for a publisher deadline. Transient: JetStream naks it.
		b.logger.WarnContext(ctx, "eventbus: NATS handlers exceeded the bus handler timeout — context cancelled",
			"event", eventName,
			"handler_timeout", b.handlerTimeout,
			"hint", "raise NATSConfig.HandlerTimeout (keep it <= AckWait and below the idempotency lease) or make the handler honour ctx",
		)
	}
	joined := errors.Join(errs...)
	if onlyRetryLater(joined) {
		// #5116: every non-nil outcome is a retry-later (an in-flight
		// duplicate deferred by idempotency.ConsumerWrap). Nothing failed:
		// log at Debug and keep the span out of the error state. The
		// joined error is still returned so the JetStream path naks it
		// with a delay.
		b.logger.DebugContext(ctx, "eventbus: NATS dispatch deferred (retry later)",
			"event", eventName,
			"err", joined,
		)
		return joined
	}
	if joined != nil {
		span.SetStatus(codes.Error, joined.Error())
		span.RecordError(joined)
		b.logger.ErrorContext(ctx, "eventbus: NATS dispatch had failures",
			"event", eventName,
			"err", joined,
		)
		return joined
	}
	return nil
}

// callNATSHandler invokes a single NATS handler with panic recovery.
// A panicking handler is converted to an error (matching
// [LocalBus.callHandler]'s contract) so the subscription goroutine
// survives and sibling handlers still execute. Issue #1015.
//
// The recovered value's Go type is logged/returned (via %T), never the
// value itself (%v) — a panic payload built from decoded event data can
// carry PII, and serializing it into logs/errors would reintroduce the
// leak #1682 closed on the HTTP and gRPC recovery paths
// (middleware, grpcserver). See issue #3853.
func (b *NATSBus) callNATSHandler(ctx context.Context, h Handler, ev DomainEvent, eventName string, index int) (err error) {
	defer func() {
		if r := recover(); r != nil {
			panicType := fmt.Sprintf("%T", r)
			err = fmt.Errorf("handler panicked: %s", panicType)
			b.logger.ErrorContext(ctx, "eventbus: NATS handler panicked",
				"event", eventName,
				"handler_index", index,
				"panic_type", panicType,
			)
		}
	}()
	err = h(ctx, ev)
	if onlyRetryLater(err) {
		// #5116: deferred, not failed — see ErrRetryLater.
		b.logger.DebugContext(ctx, "eventbus: NATS handler deferred delivery (retry later)",
			"event", eventName,
			"handler_index", index,
			"err", err,
		)
		return err
	}
	if err != nil {
		b.logger.ErrorContext(ctx, "eventbus: NATS handler failed",
			"event", eventName,
			"handler_index", index,
			"err", err,
		)
	}
	return err
}
