package eventbus

// jetstream_test.go — the PubAck-gated raw-publish contract of #4562
// Phase 2 (design §5, §8 PR-8), against a real JetStream-enabled
// embedded NATS server (never an external broker or container):
//
//   - PublishRaw with NATSConfig.JetStream returns nil only when the
//     broker durably stored the message (PubAck), and the stored message
//     carries the payload + enqueue-time headers verbatim.
//   - The broker's Nats-Msg-Id dedup window collapses a re-publish of
//     the same record id into a single stored message (the relay-crash
//     duplicate becomes a broker-side no-op).
//   - A publish to a subject no stream captures FAILS (no PubAck) — the
//     outbox relay's requeue path, never a silent drop.
//   - NewNATS provisions the stream eagerly on a reachable server, hard-
//     fails on a server without JetStream enabled, and validates the
//     config shape.
//   - Core-NATS PublishRaw (no JetStream) forwards bytes + headers
//     verbatim, and signed-tenant mode swaps the plaintext tenant header
//     for the signed JWT exactly as Publish does.

import (
	"context"
	"testing"
	"time"

	natstest "github.com/nats-io/nats-server/v2/test"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/inxpired/hexago-runtime/intersvcauth"
)

// startTestNATSJetStream spins up an in-process NATS server with the
// JetStream subsystem enabled (equivalent of `nats-server -js`) on a
// random loopback port, storing stream state under a per-test temp dir.
func startTestNATSJetStream(t *testing.T) (url string, shutdown func()) {
	t.Helper()
	opts := natstest.DefaultTestOptions
	opts.Port = -1 // random port
	opts.JetStream = true
	opts.StoreDir = t.TempDir()
	srv := natstest.RunServer(&opts)
	if !srv.ReadyForConnections(2 * time.Second) {
		srv.Shutdown()
		t.Fatal("JetStream NATS test server not ready in 2s")
	}
	return srv.ClientURL(), func() {
		srv.Shutdown()
		srv.WaitForShutdown()
	}
}

// noReconcileTick keeps the periodic check from running during a test. Tests
// replace a bus's JetStream handle, subjects or logger after [NewNATS] has
// started that check, which reads them with no lock.
const noReconcileTick = time.Hour

// jsTestBus builds a NATSBus with JetStream configured for one stream
// over the given subjects.
func jsTestBus(t *testing.T, url, stream string, subjects []string) *NATSBus {
	t.Helper()
	registry := NewLocalRegistry()
	bus, err := NewNATS(newSilentLogger(), NATSConfig{
		URL: url,
		JetStream: &JetStreamConfig{
			Stream:         stream,
			Subjects:       subjects,
			reconcileEvery: noReconcileTick,
		},
	}, registry)
	if err != nil {
		t.Fatalf("NewNATS (jetstream): %v", err)
	}
	t.Cleanup(func() { _ = bus.Close() })
	return bus
}

// streamInfo fetches the stream's current state through an independent
// JetStream API connection (not the bus under test).
func streamInfo(t *testing.T, url, stream string) *jetstream.StreamInfo {
	t.Helper()
	nc, err := nats.Connect(url)
	if err != nil {
		t.Fatalf("connect (verifier): %v", err)
	}
	defer nc.Close()
	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatalf("jetstream.New (verifier): %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s, err := js.Stream(ctx, stream)
	if err != nil {
		t.Fatalf("lookup stream %q: %v", stream, err)
	}
	info, err := s.Info(ctx)
	if err != nil {
		t.Fatalf("stream info %q: %v", stream, err)
	}
	return info
}

func TestNATSBus_PublishRaw_JetStream_PubAckStoresMessageWithHeaders(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()

	bus := jsTestBus(t, url, "orders", []string{"order.placed"})

	headers := map[string]string{
		TenantIDHeader: "tenant-42",
		"traceparent":  "00-0123456789abcdef0123456789abcdef-0123456789abcdef-01",
		"Nats-Msg-Id":  "01REC",
	}
	if err := bus.PublishRaw(context.Background(), "order.placed", []byte(`{"id":"o-1"}`), headers); err != nil {
		t.Fatalf("PublishRaw (jetstream): %v", err)
	}

	info := streamInfo(t, url, "orders")
	if info.State.Msgs != 1 {
		t.Fatalf("stream stored %d message(s), want 1 (PubAck must mean durably stored)", info.State.Msgs)
	}

	// Read the stored message back and assert bytes + headers verbatim.
	nc, err := nats.Connect(url)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer nc.Close()
	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatalf("jetstream.New: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s, err := js.Stream(ctx, "orders")
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	raw, err := s.GetMsg(ctx, 1)
	if err != nil {
		t.Fatalf("GetMsg: %v", err)
	}
	if string(raw.Data) != `{"id":"o-1"}` {
		t.Fatalf("stored payload = %q, want the enqueue bytes verbatim", raw.Data)
	}
	if got := raw.Header.Get(TenantIDHeader); got != "tenant-42" {
		t.Fatalf("stored %s = %q, want %q (unsigned mode keeps the plaintext header)", TenantIDHeader, got, "tenant-42")
	}
	if got := raw.Header.Get("traceparent"); got != headers["traceparent"] {
		t.Fatalf("stored traceparent = %q, want the enqueue-time value", got)
	}
}

func TestNATSBus_PublishRaw_JetStream_DuplicateMsgIDCollapsesAtBroker(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()

	bus := jsTestBus(t, url, "payments", []string{"payment.posted"})

	// The same record published twice — the relay-crashed-before-mark
	// shape. Both calls must SUCCEED (the duplicate is acked as a
	// dedup no-op, so the relay can mark the record delivered), but
	// the stream stores it exactly once.
	dup := map[string]string{"Nats-Msg-Id": "01DUPULID"}
	for i := range 2 {
		if err := bus.PublishRaw(context.Background(), "payment.posted", []byte(`{"n":1}`), dup); err != nil {
			t.Fatalf("PublishRaw attempt %d: %v", i+1, err)
		}
	}
	info := streamInfo(t, url, "payments")
	if info.State.Msgs != 1 {
		t.Fatalf("stream stored %d message(s) for one Nats-Msg-Id, want 1 (broker dedup)", info.State.Msgs)
	}
}

func TestNATSBus_PublishRaw_JetStream_UncapturedSubjectFailsNotDrops(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()

	bus := jsTestBus(t, url, "narrow", []string{"only.this"})

	err := bus.PublishRaw(context.Background(), "other.subject", []byte("x"), nil)
	if err == nil {
		t.Fatal("PublishRaw to a subject no stream captures returned nil; want an error (no PubAck → relay requeues, never a silent drop)")
	}
}

func TestNATSBus_PublishRaw_JetStream_NoSubjectsConfiguredFails(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()

	// Empty Subjects is legal at construction (fresh project, no events
	// declared yet) — NewNATS must succeed without provisioning…
	bus := jsTestBus(t, url, "empty_project", nil)

	// …but a raw publish cannot be made durable, so it must fail loudly.
	if err := bus.PublishRaw(context.Background(), "some.event", []byte("x"), nil); err == nil {
		t.Fatal("PublishRaw with no stream subjects returned nil; want a loud error")
	}
}

func TestNewNATS_JetStream_EagerProvisioningCreatesStream(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()

	_ = jsTestBus(t, url, "eager", []string{"a.b", "c.d"})

	info := streamInfo(t, url, "eager")
	if len(info.Config.Subjects) != 2 {
		t.Fatalf("provisioned subjects = %v, want the 2 configured", info.Config.Subjects)
	}
	if info.Config.Duplicates != DefaultJetStreamDedupWindow {
		t.Fatalf("provisioned dedup window = %v, want default %v", info.Config.Duplicates, DefaultJetStreamDedupWindow)
	}
}

func TestNewNATS_JetStream_ServerWithoutJetStreamFailsLoud(t *testing.T) {
	// A plain (non -js) server: reachable, but the JetStream API is
	// disabled — a genuine configuration error that must fail the boot,
	// not silently degrade the durability the flag promised.
	url, shutdown := startTestNATS(t)
	defer shutdown()

	_, err := NewNATS(newSilentLogger(), NATSConfig{
		URL: url,
		JetStream: &JetStreamConfig{
			Stream:   "nojs",
			Subjects: []string{"x.y"},
		},
	}, NewLocalRegistry())
	if err == nil {
		t.Fatal("NewNATS against a JetStream-disabled server returned nil error; want loud failure")
	}
}

func TestNewNATS_JetStream_EmptyStreamNameRejected(t *testing.T) {
	_, err := NewNATS(newSilentLogger(), NATSConfig{
		URL:       "nats://localhost:4222",
		JetStream: &JetStreamConfig{},
	}, NewLocalRegistry())
	if err == nil {
		t.Fatal("NewNATS with JetStream.Stream == \"\" returned nil error; want validation error")
	}
}

func TestNATSBus_PublishRaw_CoreNATS_HeadersAndBytesVerbatim(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	bus, err := NewNATS(newSilentLogger(), NATSConfig{URL: url}, NewLocalRegistry())
	if err != nil {
		t.Fatalf("NewNATS: %v", err)
	}
	defer bus.Close()

	// Raw core-NATS subscriber observing the wire directly.
	nc, err := nats.Connect(url)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer nc.Close()
	sub, err := nc.SubscribeSync("user.registered")
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if err := nc.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}

	headers := map[string]string{
		TenantIDHeader: "tenant-7",
		"traceparent":  "00-11111111111111111111111111111111-2222222222222222-01",
	}
	if err := bus.PublishRaw(context.Background(), "user.registered", []byte(`{"raw":true}`), headers); err != nil {
		t.Fatalf("PublishRaw (core): %v", err)
	}

	msg, err := sub.NextMsg(5 * time.Second)
	if err != nil {
		t.Fatalf("NextMsg: %v", err)
	}
	if string(msg.Data) != `{"raw":true}` {
		t.Fatalf("wire payload = %q, want verbatim bytes", msg.Data)
	}
	if got := msg.Header.Get(TenantIDHeader); got != "tenant-7" {
		t.Fatalf("wire %s = %q, want %q", TenantIDHeader, got, "tenant-7")
	}
	if got := msg.Header.Get("traceparent"); got != headers["traceparent"] {
		t.Fatalf("wire traceparent = %q, want the enqueue-time value verbatim", got)
	}
}

func TestNATSBus_PublishRaw_SignedMode_SwapsPlaintextTenantForJWT(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	signer, err := intersvcauth.NewJWTSigner([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("NewJWTSigner: %v", err)
	}
	bus, err := NewNATS(newSilentLogger(), NATSConfig{
		URL:            url,
		IntersvcSigner: signer,
		IntersvcCaller: "eventbus",
		IntersvcCallee: "eventbus",
	}, NewLocalRegistry())
	if err != nil {
		t.Fatalf("NewNATS: %v", err)
	}
	defer bus.Close()

	nc, err := nats.Connect(url)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer nc.Close()
	sub, err := nc.SubscribeSync("acct.opened")
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if err := nc.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}

	if err := bus.PublishRaw(context.Background(), "acct.opened", []byte("{}"), map[string]string{
		TenantIDHeader: "tenant-signed",
	}); err != nil {
		t.Fatalf("PublishRaw (signed): %v", err)
	}

	msg, err := sub.NextMsg(5 * time.Second)
	if err != nil {
		t.Fatalf("NextMsg: %v", err)
	}
	if got := msg.Header.Get(TenantIDHeader); got != "" {
		t.Fatalf("signed mode leaked plaintext %s=%q on the wire (sec-eventbus-01)", TenantIDHeader, got)
	}
	tok := msg.Header.Get(TenantAuthHeader)
	if tok == "" {
		t.Fatalf("signed mode did not attach %s", TenantAuthHeader)
	}
	verifier, err := intersvcauth.NewJWTVerifier([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("NewJWTVerifier: %v", err)
	}
	claims, err := verifier.VerifyFull(context.Background(), tok, "eventbus")
	if err != nil {
		t.Fatalf("verify minted token: %v", err)
	}
	if claims.TenantID != "tenant-signed" {
		t.Fatalf("JWT tenant claim = %q, want %q (the enqueue-time plaintext value)", claims.TenantID, "tenant-signed")
	}
}
