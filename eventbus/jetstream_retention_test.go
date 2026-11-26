package eventbus

// jetstream_retention_test.go — stream retention limits (#5418), against a
// real JetStream-enabled embedded NATS server:
//
//   - The zero MaxAge means NO age limit (the pre-#5418 / NATS default), so
//     a project that bumps the runtime without running `hexago upgrade`
//     never has its stream history purged (a data-loss ruling). Provisioning re-applies retention on every boot,
//     and the zero value keeps an existing unbounded stream unbounded.
//   - MaxAge < 0 is also unlimited: the value `hexago upgrade` pins into an
//     EXISTING project's main.go (belt-and-braces).
//   - A positive MaxAge is applied as given: a NEW project's main.go sets
//     7 days ([DefaultJetStreamMaxAge]) explicitly.
//   - MaxBytes caps the stream with discard-old; the zero value is
//     unlimited.
//   - The NATS rule "duplicate window <= max age" is checked at NewNATS.

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

func TestNATSBus_JetStream_ZeroMaxAgeIsUnlimited(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()

	_ = jsTestBus(t, url, "fresh", []string{"a.b"})

	info := streamInfo(t, url, "fresh")
	if info.Config.MaxAge != 0 {
		t.Fatalf("stream MaxAge = %v, want 0 (the server's unlimited): a zero JetStreamConfig.MaxAge must never bound retention (#5418 data-loss ruling)", info.Config.MaxAge)
	}
	if info.Config.MaxBytes != -1 {
		t.Fatalf("stream MaxBytes = %d, want -1 (unlimited) when unset", info.Config.MaxBytes)
	}
	if info.Config.Discard != jetstream.DiscardOld {
		t.Fatalf("stream Discard = %v, want DiscardOld", info.Config.Discard)
	}
}

// A NEW project's generated main.go sets `MaxAge: 7 * 24 * time.Hour`
// explicitly (the retention decision), and the 7 days reach the stream.
func TestNATSBus_JetStream_ExplicitDefaultMaxAgeIsApplied(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()

	newJSBusWith(t, url, &JetStreamConfig{Stream: "seven", Subjects: []string{"a.b"}, MaxAge: DefaultJetStreamMaxAge})

	if got := streamInfo(t, url, "seven").Config.MaxAge; got != 7*24*time.Hour {
		t.Fatalf("stream MaxAge = %v, want the explicit 7 days", got)
	}
}

func TestNATSBus_JetStream_NegativeMaxAgeIsUnlimited(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()

	newJSBusWith(t, url, &JetStreamConfig{Stream: "forever", Subjects: []string{"a.b"}, MaxAge: -1})

	if got := streamInfo(t, url, "forever").Config.MaxAge; got != 0 {
		t.Fatalf("stream MaxAge = %v, want 0 (the server's unlimited) for MaxAge < 0", got)
	}
}

func TestNATSBus_JetStream_MaxBytesPropagates(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()

	newJSBusWith(t, url, &JetStreamConfig{Stream: "capped", Subjects: []string{"a.b"}, MaxBytes: 1 << 20, MaxAge: 48 * time.Hour})

	info := streamInfo(t, url, "capped")
	if info.Config.MaxBytes != 1<<20 {
		t.Fatalf("stream MaxBytes = %d, want %d", info.Config.MaxBytes, 1<<20)
	}
	if info.Config.MaxAge != 48*time.Hour {
		t.Fatalf("stream MaxAge = %v, want the configured 48h", info.Config.MaxAge)
	}
}

// An existing project that bumps the runtime WITHOUT running `hexago
// upgrade` keeps unlimited retention: its main.go carries no MaxAge line,
// and the zero value means no age limit (#5418 data-loss ruling, refining
// the retention decision). Provisioning re-applies retention to the existing
// stream on every boot, so the stream is checked after each of two boots,
// with its history intact.
func TestNATSBus_JetStream_ExistingUnboundedStreamStaysUnlimitedWithZeroMaxAge(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()

	preCreateStream(t, url, jetstream.StreamConfig{Name: "legacy", Subjects: []string{"a.b"}})
	const history = 3
	publishHistory(t, url, "a.b", history)

	for boot := 1; boot <= 2; boot++ {
		_ = jsTestBus(t, url, "legacy", []string{"a.b"})
		info := streamInfo(t, url, "legacy")
		if info.Config.MaxAge != 0 {
			t.Fatalf("boot %d: existing stream MaxAge after a zero-config boot = %v, want 0 (unlimited kept: a runtime bump must not bound an existing stream)", boot, info.Config.MaxAge)
		}
		if info.State.Msgs != history {
			t.Fatalf("boot %d: existing stream holds %d message(s), want the %d published before the boot", boot, info.State.Msgs, history)
		}
	}
}

// The upgraded existing project: its main.go carries `MaxAge: -1`, so the
// existing unbounded stream stays unbounded: an upgrade never starts
// expiring messages the operator did not ask to expire.
func TestNATSBus_JetStream_ExistingUnboundedStreamKeptUnlimitedByNegativeMaxAge(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()

	preCreateStream(t, url, jetstream.StreamConfig{Name: "legacy_pinned", Subjects: []string{"a.b"}})
	newJSBusWith(t, url, &JetStreamConfig{Stream: "legacy_pinned", Subjects: []string{"a.b"}, MaxAge: -1})

	if got := streamInfo(t, url, "legacy_pinned").Config.MaxAge; got != 0 {
		t.Fatalf("existing stream MaxAge with MaxAge: -1 = %v, want 0 (unlimited kept)", got)
	}
}

// Retention is BUS-OWNED, unlike the settings #5417 preserves (MaxMsgs,
// Description, Replicas): MaxAge, MaxBytes and the discard policy are
// applied on every boot from JetStreamConfig, so an operator's broker-side
// edit of them does not survive a restart. This pins the decided #5418
// design (MaxAge and MaxBytes <= 0 mean unlimited, discard-old) so a
// change to it is deliberate. A zero-config boot resets an operator's
// broker-side MaxAge to unlimited: that is the pre-#5418 behaviour (the old
// CreateOrUpdateStream sent no MaxAge), and it never purges anything. Set
// JetStreamConfig.MaxAge / MaxBytes to bound the stream.
func TestNATSBus_JetStream_RetentionIsBusOwnedOnAnExistingStream(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()

	preCreateStream(t, url, jetstream.StreamConfig{
		Name:     "operator_tuned",
		Subjects: []string{"a.b"},
		MaxAge:   time.Hour,
		MaxBytes: 1 << 20,
		Discard:  jetstream.DiscardNew,
		MaxMsgs:  500,
	})
	_ = jsTestBus(t, url, "operator_tuned", []string{"a.b"})

	cfg := streamInfo(t, url, "operator_tuned").Config
	if cfg.MaxAge != 0 || cfg.MaxBytes != -1 || cfg.Discard != jetstream.DiscardOld {
		t.Fatalf("retention after boot: MaxAge=%v MaxBytes=%d Discard=%v; want the bus-owned 0 (unlimited) / -1 / DiscardOld", cfg.MaxAge, cfg.MaxBytes, cfg.Discard)
	}
	if cfg.MaxMsgs != 500 {
		t.Fatalf("MaxMsgs = %d; a setting the bus does not own must survive (#5417)", cfg.MaxMsgs)
	}
}

func TestNewNATS_JetStream_DedupWindowAboveMaxAgeErrors(t *testing.T) {
	_, err := NewNATS(newSilentLogger(), NATSConfig{
		URL: "nats://127.0.0.1:1", // never dialled: validation fails first
		JetStream: &JetStreamConfig{
			Stream:      "bad",
			Subjects:    []string{"a.b"},
			MaxAge:      time.Minute,
			DedupWindow: 2 * time.Minute,
		},
	}, NewLocalRegistry())
	if err == nil || !strings.Contains(err.Error(), "DedupWindow") {
		t.Fatalf("NewNATS with DedupWindow > MaxAge: err = %v, want a DedupWindow validation error", err)
	}
}

func TestJetStreamConfig_WithDefaults_MaxAge(t *testing.T) {
	for _, tc := range []struct {
		name          string
		maxAge        time.Duration
		maxBytes      int64
		wantAge       time.Duration
		wantStreamAge time.Duration
		wantBytes     int64
	}{
		{"zero is unlimited", 0, 0, -1, 0, -1},
		{"negative is unlimited", -1, -5, -1, 0, -1},
		{"the explicit new-project value is kept", DefaultJetStreamMaxAge, 0, DefaultJetStreamMaxAge, DefaultJetStreamMaxAge, -1},
		{"positive is kept", 72 * time.Hour, 4096, 72 * time.Hour, 72 * time.Hour, 4096},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := (&JetStreamConfig{Stream: "s", MaxAge: tc.maxAge, MaxBytes: tc.maxBytes}).withDefaults()
			if c.MaxAge != tc.wantAge {
				t.Errorf("withDefaults MaxAge = %v, want %v", c.MaxAge, tc.wantAge)
			}
			if got := c.streamMaxAge(); got != tc.wantStreamAge {
				t.Errorf("streamMaxAge = %v, want %v", got, tc.wantStreamAge)
			}
			if c.MaxBytes != tc.wantBytes {
				t.Errorf("withDefaults MaxBytes = %d, want %d", c.MaxBytes, tc.wantBytes)
			}
		})
	}
}

// newJSBusWith boots a JetStream NATSBus over an explicit config (which
// provisions the stream) and closes it at test cleanup.
func newJSBusWith(t *testing.T, url string, js *JetStreamConfig) {
	t.Helper()
	bus, err := NewNATS(newSilentLogger(), NATSConfig{URL: url, JetStream: js}, NewLocalRegistry())
	if err != nil {
		t.Fatalf("NewNATS (jetstream): %v", err)
		return
	}
	t.Cleanup(func() { _ = bus.Close() })
}

// publishHistory stores n messages on subject through an independent
// connection: the history a pre-#5418 binary left in its stream.
func publishHistory(t *testing.T, url, subject string, n int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	js := jsAdmin(t, url)
	for i := range n {
		if _, err := js.Publish(ctx, subject, []byte{byte(i)}); err != nil {
			t.Fatalf("publish history message %d: %v", i, err)
		}
	}
}

// preCreateStream creates a stream through an independent connection, the
// shape a pre-#5418 binary left behind (no retention limits).
func preCreateStream(t *testing.T, url string, cfg jetstream.StreamConfig) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := jsAdmin(t, url).CreateStream(ctx, cfg); err != nil {
		t.Fatalf("pre-create stream %q: %v", cfg.Name, err)
	}
}
