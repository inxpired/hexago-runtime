package eventbus

// jetstream_maxdeliver_test.go — #5419: a durable consumer no longer
// redelivers a failing message forever. MaxDeliver defaults to a finite
// budget, transient naks back off per delivery so the budget covers a
// real outage, and the attempt that exhausts it is logged at Error with
// the stream sequence.

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

func TestJetStreamConfig_WithDefaults_MaxDeliver(t *testing.T) {
	t.Parallel()
	for in, want := range map[int]int{
		0:  DefaultJetStreamMaxDeliver,
		-3: -1,
		-1: -1,
		7:  7,
	} {
		got := (&JetStreamConfig{Stream: "s", MaxDeliver: in}).withDefaults().MaxDeliver
		if got != want {
			t.Errorf("MaxDeliver %d → %d, want %d", in, got, want)
		}
	}
}

func TestTransientNakDelay_DoublesPerDeliveryUpToTheCap(t *testing.T) {
	for n, want := range map[uint64]time.Duration{
		0:   time.Second,
		1:   time.Second,
		2:   2 * time.Second,
		3:   4 * time.Second,
		6:   32 * time.Second,
		7:   jsNakBackoffMax,
		100: jsNakBackoffMax,
	} {
		if got := transientNakDelay(n); got != want {
			t.Errorf("transientNakDelay(%d) = %s, want %s", n, got, want)
		}
	}
	// The default budget must cover a real outage of transient failures
	// and still leave room for in-flight waits (one or two retry-later
	// naks each; see TestRetryLaterNaks_FitInsideMaxDeliverForAnyLease).
	var horizon time.Duration
	for n := uint64(1); n < DefaultJetStreamMaxDeliver; n++ {
		horizon += transientNakDelay(n)
	}
	if horizon < time.Hour {
		t.Fatalf("default MaxDeliver × backoff covers only %s of transient failures; want >= 1h", horizon)
	}
}

// consumerMaxDeliver reads the durable's server-side MaxDeliver through an
// independent connection, waiting for the async bind to land.
func consumerMaxDeliver(t *testing.T, url, stream, durable string) int {
	t.Helper()
	nc, err := nats.Connect(url)
	if err != nil {
		t.Fatalf("connect (verifier): %v", err)
	}
	defer nc.Close()
	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatalf("jetstream.New: %v", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		cons, err := js.Consumer(ctx, stream, durable)
		if err == nil {
			info, ierr := cons.Info(ctx)
			cancel()
			if ierr != nil {
				t.Fatalf("consumer info: %v", ierr)
			}
			return info.Config.MaxDeliver
		}
		cancel()
		if time.Now().After(deadline) {
			t.Fatalf("durable %q never bound: %v", durable, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// TestNATSBus_JetStream_DefaultMaxDeliverIsFinite: an unconfigured
// MaxDeliver used to reach the server as 0 = unlimited.
func TestNATSBus_JetStream_DefaultMaxDeliverIsFinite(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()
	bus := jsSubBus(t, url, "maxdeliver_default", "svc")
	bus.Subscribe("user.registered", func(context.Context, DomainEvent) error { return nil })

	if got := consumerMaxDeliver(t, url, "maxdeliver_default", jsDurableName("svc", "user.registered")); got != DefaultJetStreamMaxDeliver {
		t.Fatalf("server-side MaxDeliver = %d, want the finite default %d", got, DefaultJetStreamMaxDeliver)
	}
}

// TestNATSBus_JetStream_ExhaustedDeliveryStopsAndIsLogged: a handler that
// fails on every delivery is redelivered exactly MaxDeliver times, and the
// last attempt is reported at Error with the stream sequence.
func TestNATSBus_JetStream_ExhaustedDeliveryStopsAndIsLogged(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()

	var logs lockedBuffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	registry := NewLocalRegistry()
	registry.Register("user.registered", func() DomainEvent { return natsRoundTripEvent{} })
	bus, err := NewNATS(logger, NATSConfig{
		URL:        url,
		QueueGroup: "svc",
		JetStream: &JetStreamConfig{
			Stream:     "maxdeliver_exhaust",
			Subjects:   []string{"user.registered"},
			MaxDeliver: 2,
		},
	}, registry)
	if err != nil {
		t.Fatalf("NewNATS (jetstream): %v", err)
	}
	defer func() { _ = bus.Close() }()

	var calls atomic.Int32
	bus.Subscribe("user.registered", func(context.Context, DomainEvent) error {
		calls.Add(1)
		return errors.New("deterministic failure")
	})
	if err := bus.PublishRaw(context.Background(), "user.registered", []byte(`{"user_id":"x","email":"x@y.z"}`), nil); err != nil {
		t.Fatalf("PublishRaw: %v", err)
	}

	deadline := time.Now().Add(15 * time.Second)
	for !strings.Contains(logs.String(), "delivery attempts exhausted") {
		if time.Now().After(deadline) {
			t.Fatalf("no exhaustion report after %d deliveries:\n%s", calls.Load(), logs.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
	// Give the broker well past the next backoff step to (wrongly)
	// redeliver.
	time.Sleep(3 * time.Second)
	if got := calls.Load(); got != 2 {
		t.Fatalf("handler ran %d times, want exactly MaxDeliver=2", got)
	}
	out := logs.String()
	for _, want := range []string{"stream_seq=1", "num_delivered=2", "max_deliver=2", "level=ERROR"} {
		if !strings.Contains(out, want) {
			t.Errorf("exhaustion report missing %q:\n%s", want, out)
		}
	}
}
