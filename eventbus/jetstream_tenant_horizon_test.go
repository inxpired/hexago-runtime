package eventbus

// jetstream_tenant_horizon_test.go — #5113 follow-up (B14a second security
// review, F1). The JetStream store time the bus judges a signed tenant
// token at is parsed from the delivered message's reply subject
// (`$JS.ACK.<stream>.<consumer>.<n>.<sseq>.<cseq>.<ts>.<pending>`). The
// client library hands every message published to the consumer's inbox to
// the handler, so a principal allowed to publish on `_INBOX.>` can deliver
// a message whose reply subject carries any timestamp. Before this fix the
// bus trusted that instant without bound: a tenant token captured at any
// time in the past verified at a forged instant inside its old validity
// window, and the handlers ran as that tenant. The store time is now used
// only while it lies within the redelivery horizon and the clock skew; an
// older one, or one ahead of the consumer clock by more than the skew (a
// broker clock running ahead), is judged at consume time.

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/inxpired/hexago-runtime/intersvcauth"
)

// fakeJSMsg is a JetStream delivery whose metadata (and so whose store
// time) is whatever the test says — exactly what an inbox publisher can
// put in a forged reply subject. It counts the protocol replies.
type fakeJSMsg struct {
	meta    *jetstream.MsgMetadata
	headers nats.Header
	data    []byte

	acks, naks, terms atomic.Int32
}

func (m *fakeJSMsg) Metadata() (*jetstream.MsgMetadata, error) { return m.meta, nil }
func (m *fakeJSMsg) Data() []byte                              { return m.data }
func (m *fakeJSMsg) Headers() nats.Header                      { return m.headers }
func (m *fakeJSMsg) Subject() string                           { return "user.registered" }
func (m *fakeJSMsg) Reply() string                             { return "$JS.ACK.forged" }
func (m *fakeJSMsg) Ack() error                                { m.acks.Add(1); return nil }
func (m *fakeJSMsg) DoubleAck(context.Context) error           { m.acks.Add(1); return nil }
func (m *fakeJSMsg) Nak() error                                { m.naks.Add(1); return nil }
func (m *fakeJSMsg) NakWithDelay(time.Duration) error          { m.naks.Add(1); return nil }
func (m *fakeJSMsg) InProgress() error                         { return nil }
func (m *fakeJSMsg) Term() error                               { m.terms.Add(1); return nil }
func (m *fakeJSMsg) TermWithReason(string) error               { m.terms.Add(1); return nil }

// horizonTestBus is a bare JetStream-consuming bus with a real-clock
// verifier and one handler on user.registered that records the tenant it
// ran with. The returned channel receives one tenant per handler run.
func horizonTestBus(t *testing.T, key []byte) (*NATSBus, <-chan string) {
	t.Helper()
	verifier, err := intersvcauth.NewJWTVerifier(key)
	if err != nil {
		t.Fatalf("NewJWTVerifier: %v", err)
	}
	registry := NewLocalRegistry()
	registry.Register("user.registered", func() DomainEvent { return natsRoundTripEvent{} })
	ran := make(chan string, 8)
	b := &NATSBus{
		logger:           newSilentLogger(),
		registry:         registry,
		intersvcVerifier: verifier,
		intersvcCallee:   "eventbus",
		handlerTimeout:   DefaultHandlerTimeout,
		jsCfg:            (&JetStreamConfig{Stream: "s", Subjects: []string{"user.registered"}}).withDefaults(),
		handlers: map[string][]Handler{"user.registered": {func(ctx context.Context, _ DomainEvent) error {
			tid, _ := intersvcauth.TenantFromContextOK(ctx)
			ran <- tid
			return nil
		}}},
	}
	return b, ran
}

// tokenMintedAt signs a tenant token for tenantID at minted; it is valid
// from minted until minted + intersvcauth.DefaultTokenTTL.
func tokenMintedAt(t *testing.T, key []byte, minted time.Time, tenantID string) string {
	t.Helper()
	signer, err := intersvcauth.NewJWTSigner(key, intersvcauth.WithSignerClock(func() time.Time { return minted }))
	if err != nil {
		t.Fatalf("NewJWTSigner: %v", err)
	}
	tok, err := signer.SignWithTenantID(context.Background(), "eventbus", "eventbus", tenantID)
	if err != nil {
		t.Fatalf("SignWithTenantID: %v", err)
	}
	return tok
}

// deliverWithStoreTime runs one delivery of tok through the durable
// consumer callback, with the given (possibly forged) store time.
func deliverWithStoreTime(b *NATSBus, tok string, storedAt time.Time) *fakeJSMsg {
	h := nats.Header{}
	h.Set(TenantAuthHeader, tok)
	m := &fakeJSMsg{
		meta:    &jetstream.MsgMetadata{Timestamp: storedAt, NumDelivered: 1, Stream: "s", Consumer: "c"},
		headers: h,
		data:    []byte(`{"user_id":"u1","email":"a@b.c"}`),
	}
	b.makeJSMsgHandler("user.registered", 30*time.Second)(m)
	return m
}

// assertTermedWithoutHandler fails unless the delivery was Term'd (never
// acked or nak'd) and no handler ran.
func assertTermedWithoutHandler(t *testing.T, m *fakeJSMsg, ran <-chan string, why string) {
	t.Helper()
	select {
	case tid := <-ran:
		t.Fatalf("%s: a handler ran as tenant %q; the delivery must be rejected before any handler", why, tid)
	default:
	}
	if a, n, tm := m.acks.Load(), m.naks.Load(), m.terms.Load(); tm != 1 || a != 0 || n != 0 {
		t.Fatalf("%s: acks=%d naks=%d terms=%d; want exactly one Term", why, a, n, tm)
	}
}

// TestJetStreamHandler_ForgedStoreTimeOutsideHorizonIsTermd is the F1
// attack: a token captured long ago (it expired in 2023) is injected with
// a reply subject whose timestamp lies one second after it was minted —
// inside its old validity window, but far outside any redelivery horizon.
// Before the fix the token verified at the forged instant and the handler
// ran as the captured tenant.
func TestJetStreamHandler_ForgedStoreTimeOutsideHorizonIsTermd(t *testing.T) {
	t.Parallel()
	key := makeTestKey(0x51)
	b, ran := horizonTestBus(t, key)
	minted := time.Unix(1_700_000_000, 0)
	tok := tokenMintedAt(t, key, minted, "t-victim")

	m := deliverWithStoreTime(b, tok, minted.Add(time.Second))

	assertTermedWithoutHandler(t, m, ran, "a store time years older than the redelivery horizon")
}

// TestJetStreamHandler_BrokerAheadStoreTimeIsJudgedAtConsumeTime: a store
// time ahead of the consumer clock by more than
// intersvcauth.DefaultClockSkew is what a broker clock running ahead of
// the consumer (or a consumer clock running behind) produces on every
// delivery. It is ignored like one older than the horizon: the token is
// judged at consume time, so a token valid now runs as its tenant and the
// message is acked. Before, the delivery was rejected and Term'd, so such
// a skew lost every signed message on the durable consumer. A future
// instant gives a forger nothing: exp is only stricter later, and the
// signer never mints a future iat or nbf.
func TestJetStreamHandler_BrokerAheadStoreTimeIsJudgedAtConsumeTime(t *testing.T) {
	t.Parallel()
	key := makeTestKey(0x52)
	b, ran := horizonTestBus(t, key)
	tok := tokenMintedAt(t, key, time.Now(), "t-1")

	m := deliverWithStoreTime(b, tok, time.Now().Add(45*time.Second))

	select {
	case tid := <-ran:
		if tid != "t-1" {
			t.Fatalf("broker 45s ahead: handler ran as %q, want t-1", tid)
		}
	default:
		t.Fatal("broker 45s ahead (skew 30s): a token valid at consume time did not dispatch; the store time must be ignored, not rejected")
	}
	if a, n, tm := m.acks.Load(), m.naks.Load(), m.terms.Load(); a != 1 || n != 0 || tm != 0 {
		t.Fatalf("broker 45s ahead: acks=%d naks=%d terms=%d; want one Ack and no Term", a, n, tm)
	}
}

// TestJetStreamHandler_FutureStoreTimeStillRejectsAnExpiredToken is the
// control: a future store time is judged at consume time, not at the
// forged instant, so a token that has expired by now is still rejected
// and the message Term'd. The error names the clock skew, so an operator
// can tell a skewed broker from a horizon Term.
func TestJetStreamHandler_FutureStoreTimeStillRejectsAnExpiredToken(t *testing.T) {
	t.Parallel()
	key := makeTestKey(0x55)
	b, ran := horizonTestBus(t, key)
	tok := tokenMintedAt(t, key, time.Now().Add(-10*time.Minute), "t-expired")
	future := time.Now().Add(45 * time.Second)

	m := deliverWithStoreTime(b, tok, future)
	assertTermedWithoutHandler(t, m, ran, "a token expired 5m ago with a store time 45s in the future")

	headers := nats.Header{}
	headers.Set(TenantAuthHeader, tok)
	_, err := b.extractVerifiedTenantID(context.Background(), headers, "e", future)
	if !errors.Is(err, errTenantAuthRejected) || !errors.Is(err, intersvcauth.ErrExpired) {
		t.Fatalf("err = %v, want the expired token rejected at consume time", err)
	}
	for _, want := range []string{"judged at consume time", "ahead of the consumer clock", "clock skew"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err = %q; want it to say %q", err, want)
		}
	}
}

// TestJetStreamHandler_LateRedeliveryWithinHorizonKeepsItsTenant: the
// #5113 behaviour the horizon must keep. The token was minted 10 minutes
// ago and expired 5 minutes ago; the broker stored the message 9 minutes
// ago, while it was valid. That store time is well inside the horizon, so
// the token is judged there and the handler runs with its tenant.
func TestJetStreamHandler_LateRedeliveryWithinHorizonKeepsItsTenant(t *testing.T) {
	t.Parallel()
	key := makeTestKey(0x53)
	b, ran := horizonTestBus(t, key)
	minted := time.Now().Add(-10 * time.Minute)
	tok := tokenMintedAt(t, key, minted, "t-late")

	m := deliverWithStoreTime(b, tok, minted.Add(time.Minute))

	select {
	case tid := <-ran:
		if tid != "t-late" {
			t.Fatalf("late redelivery ran as %q, want t-late", tid)
		}
	default:
		t.Fatal("a late redelivery inside the horizon was rejected; its token was valid when the broker stored it")
	}
	if m.acks.Load() != 1 || m.terms.Load() != 0 {
		t.Fatalf("acks=%d terms=%d, want 1/0", m.acks.Load(), m.terms.Load())
	}
}

// TestExtractVerifiedTenantID_ConfiguredHorizonBoundsTheStoreTime: the
// horizon is the configured one. A token minted three hours ago, stored
// (or claimed stored) while valid, verifies under a 4h horizon and is
// rejected under a 1h one, with an error that names the horizon so the
// operator can tell a horizon Term from a forged token.
func TestExtractVerifiedTenantID_ConfiguredHorizonBoundsTheStoreTime(t *testing.T) {
	t.Parallel()
	key := makeTestKey(0x54)
	verifier, err := intersvcauth.NewJWTVerifier(key)
	if err != nil {
		t.Fatal(err)
	}
	minted := time.Now().Add(-3 * time.Hour)
	headers := nats.Header{}
	headers.Set(TenantAuthHeader, tokenMintedAt(t, key, minted, "t-3h"))
	storedAt := minted.Add(time.Second)

	wide := &NATSBus{logger: newSilentLogger(), intersvcVerifier: verifier, intersvcCallee: "eventbus", tenantTokenHorizon: 4 * time.Hour}
	ctx, err := wide.extractVerifiedTenantID(context.Background(), headers, "e", storedAt)
	if err != nil {
		t.Fatalf("4h horizon: a store time 3h old was not honoured: %v", err)
	}
	if tid := intersvcauth.TenantFromContext(ctx); tid != "t-3h" {
		t.Fatalf("4h horizon: tenant %q, want t-3h", tid)
	}

	narrow := &NATSBus{logger: newSilentLogger(), intersvcVerifier: verifier, intersvcCallee: "eventbus", tenantTokenHorizon: time.Hour}
	_, err = narrow.extractVerifiedTenantID(context.Background(), headers, "e", storedAt)
	if !errors.Is(err, errTenantAuthRejected) {
		t.Fatalf("1h horizon: err = %v, want the expired token rejected at consume time", err)
	}
	if !strings.Contains(err.Error(), "redelivery horizon") {
		t.Fatalf("1h horizon: err = %q; want it to name the redelivery horizon", err)
	}
}

// TestBoundStoreTime_Edges pins both edges: the clock skew ahead of now
// and the horizon behind it are inclusive. Past either edge the store
// time is ignored (zero, judged at consume time) with a reason naming
// that edge; neither edge rejects.
func TestBoundStoreTime_Edges(t *testing.T) {
	t.Parallel()
	now := time.Now()
	b := &NATSBus{tenantTokenHorizon: time.Hour}
	for _, tc := range []struct {
		name     string
		storedAt time.Time
		want     time.Time
		whyHas   string
	}{
		{"at the skew", now.Add(intersvcauth.DefaultClockSkew), now.Add(intersvcauth.DefaultClockSkew), ""},
		{"past the skew", now.Add(intersvcauth.DefaultClockSkew + time.Nanosecond), time.Time{}, "ahead of the consumer clock"},
		{"far past the skew", now.Add(time.Hour), time.Time{}, "more than the 30s clock skew"},
		{"now", now, now, ""},
		{"at the horizon", now.Add(-time.Hour), now.Add(-time.Hour), ""},
		{"past the horizon", now.Add(-time.Hour - time.Nanosecond), time.Time{}, "older than the 1h0m0s tenant-token redelivery horizon"},
	} {
		got, why := b.boundStoreTime(tc.storedAt, now)
		if !got.Equal(tc.want) {
			t.Errorf("%s: judged at %v, want %v", tc.name, got, tc.want)
		}
		if (tc.whyHas == "") != (why == "") || !strings.Contains(why, tc.whyHas) {
			t.Errorf("%s: ignored because %q, want a reason containing %q", tc.name, why, tc.whyHas)
		}
	}
	if got := (&NATSBus{}).storeTimeHorizon(); got != DefaultTenantTokenRedeliveryHorizon {
		t.Errorf("a bus not built by NewNATS: horizon %v, want the %v default", got, DefaultTenantTokenRedeliveryHorizon)
	}
}

// TestResolveTenantTokenHorizon pins the default: the JetStream redelivery
// budget (MaxDeliver × (max(1h retry-later cap, AckWait) + HandlerTimeout)),
// capped at 24h, the cap whenever a factor is unlimited, and an explicit
// value as is.
func TestResolveTenantTokenHorizon(t *testing.T) {
	t.Parallel()
	js := func(maxDeliver int, ackWait time.Duration) *JetStreamConfig {
		return (&JetStreamConfig{Stream: "s", MaxDeliver: maxDeliver, AckWait: ackWait}).withDefaults()
	}
	for _, tc := range []struct {
		name    string
		d       time.Duration
		js      *JetStreamConfig
		handler time.Duration
		want    time.Duration
	}{
		{"defaults hit the cap", 0, js(0, 0), DefaultHandlerTimeout, DefaultTenantTokenRedeliveryHorizon},
		{"small budget", 0, js(3, 0), DefaultHandlerTimeout, 3 * (time.Hour + DefaultHandlerTimeout)},
		{"AckWait above the nak cap", 0, js(2, 2*time.Hour), DefaultHandlerTimeout, 2 * (2*time.Hour + DefaultHandlerTimeout)},
		{"unlimited MaxDeliver", 0, js(-1, 0), DefaultHandlerTimeout, DefaultTenantTokenRedeliveryHorizon},
		{"unbounded handlers", 0, js(3, 0), 0, DefaultTenantTokenRedeliveryHorizon},
		{"core NATS", 0, nil, DefaultHandlerTimeout, DefaultTenantTokenRedeliveryHorizon},
		{"explicit, shorter", 10 * time.Minute, js(0, 0), DefaultHandlerTimeout, 10 * time.Minute},
		{"explicit, longer than the default cap", 72 * time.Hour, js(0, 0), DefaultHandlerTimeout, 72 * time.Hour},
	} {
		if got := resolveTenantTokenHorizon(tc.d, tc.js, tc.handler); got != tc.want {
			t.Errorf("%s: horizon %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestNewNATS_RejectsNegativeTenantTokenHorizon: a negative horizon is a
// configuration error, refused before any connection is attempted. (In
// this package a negative duration usually means "unlimited"; here that
// would restore the unbounded trust in a forgeable store time.)
func TestNewNATS_RejectsNegativeTenantTokenHorizon(t *testing.T) {
	t.Parallel()
	_, err := NewNATS(newSilentLogger(), NATSConfig{URL: "nats://127.0.0.1:1", TenantTokenRedeliveryHorizon: -time.Second}, NewLocalRegistry())
	if err == nil || !strings.Contains(err.Error(), "TenantTokenRedeliveryHorizon") {
		t.Fatalf("err = %v, want a TenantTokenRedeliveryHorizon configuration error", err)
	}
}
