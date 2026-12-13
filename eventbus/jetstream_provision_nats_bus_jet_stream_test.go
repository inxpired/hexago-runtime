package eventbus

// jetstream_provision_nats_bus_jet_stream_test.go — concurrent stream provisioning must
// not drop a subject, against a real JetStream-enabled embedded
// NATS server. Provisioning is a read followed by a full update, so these
// tests order two buses' broker calls through a decorator on the JetStream
// handle and assert the stream the broker ends up with.

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	natstest "github.com/nats-io/nats-server/v2/test"
	"github.com/nats-io/nats.go/jetstream"
)

// hookedJS wraps a bus's JetStream handle: it runs onStream after a stream
// lookup returns and beforeUpdate before a stream update is sent, counts the
// writes, and lets keyValue replace a bucket lookup (a nil, nil answer passes
// it on).
type hookedJS struct {
	jetstream.JetStream
	onStream     func()
	beforeUpdate func(ctx context.Context)
	keyValue     func(ctx context.Context) (jetstream.KeyValue, error)
	creates      atomic.Int32
	updates      atomic.Int32
}

func (h *hookedJS) KeyValue(ctx context.Context, bucket string) (jetstream.KeyValue, error) {
	if h.keyValue != nil {
		if kv, err := h.keyValue(ctx); kv != nil || err != nil {
			return kv, err
		}
	}
	return h.JetStream.KeyValue(ctx, bucket)
}

func (h *hookedJS) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	s, err := h.JetStream.Stream(ctx, name)
	if h.onStream != nil {
		h.onStream()
	}
	return s, err
}

func (h *hookedJS) CreateStream(ctx context.Context, cfg jetstream.StreamConfig) (jetstream.Stream, error) {
	h.creates.Add(1)
	return h.JetStream.CreateStream(ctx, cfg)
}

func (h *hookedJS) UpdateStream(ctx context.Context, cfg jetstream.StreamConfig) (jetstream.Stream, error) {
	if h.beforeUpdate != nil {
		h.beforeUpdate(ctx)
	}
	h.updates.Add(1)
	return h.JetStream.UpdateStream(ctx, cfg)
}

// unprovisionedBus returns a bus on stream that now declares subjects, has
// forgotten it provisioned, and talks to the broker through hook: its next
// ensureJetStream provisions them.
func unprovisionedBus(t *testing.T, url, stream string, subjects []string, hook *hookedJS) *NATSBus {
	t.Helper()
	bus := jsTestBus(t, url, stream, []string{"base.event"})
	bus.jsCfg.Subjects = subjects
	bus.resetJetStreamReady()
	hook.JetStream = bus.js
	bus.js = hook
	return bus
}

func ensureStream(bus *NATSBus) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return bus.ensureJetStream(ctx)
}

func assertStreamCaptures(t *testing.T, url, stream string, want ...string) {
	t.Helper()
	got := streamInfo(t, url, stream).Config.Subjects
	for _, s := range want {
		if !slices.Contains(got, s) {
			t.Fatalf("stream %q subjects = %v, want %q among them (#5929: a concurrent provisioning dropped it)", stream, got, s)
		}
	}
}

func TestNATSBus_JetStream_ConcurrentProvisioningKeepsBothSubjects(t *testing.T) {
	for _, tc := range []struct {
		name         string
		deleteStream bool // both buses find no stream and race to create it
	}{
		{name: "existing stream"},
		{name: "missing stream", deleteStream: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			url, shutdown := startTestNATSJetStream(t)
			defer shutdown()

			// Both buses read the stream before either writes: each first
			// lookup waits for the other's.
			var arrived sync.WaitGroup
			arrived.Add(2)
			bothRead := make(chan struct{})
			go func() { arrived.Wait(); close(bothRead) }()
			barrier := func() func() {
				var once sync.Once
				return func() {
					once.Do(func() {
						arrived.Done()
						select {
						case <-bothRead:
						case <-time.After(2 * time.Second):
						}
					})
				}
			}
			orders := unprovisionedBus(t, url, "race", []string{"orders.placed"}, &hookedJS{onStream: barrier()})
			payments := unprovisionedBus(t, url, "race", []string{"payments.settled"}, &hookedJS{onStream: barrier()})
			admin := jsAdmin(t, url)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if tc.deleteStream {
				if err := admin.DeleteStream(ctx, "race"); err != nil {
					t.Fatalf("delete stream: %v", err)
				}
			}

			var wg sync.WaitGroup
			errs := make([]error, 2)
			for i, bus := range []*NATSBus{orders, payments} {
				wg.Go(func() { errs[i] = ensureStream(bus) })
			}
			wg.Wait()
			if err := errors.Join(errs...); err != nil {
				t.Fatalf("concurrent provisioning: %v", err)
			}
			assertStreamCaptures(t, url, "race", "orders.placed", "payments.settled")

			// The lease bucket expires a crashed holder's entry.
			kv, err := admin.KeyValue(ctx, jsLeaseBucket)
			if err != nil {
				t.Fatalf("lease bucket: %v", err)
			}
			status, err := kv.Status(ctx)
			if err != nil {
				t.Fatalf("lease bucket status: %v", err)
			}
			if status.TTL() != jsLeaseTTL {
				t.Fatalf("lease bucket TTL = %v, want %v", status.TTL(), jsLeaseTTL)
			}
		})
	}
}

func TestNATSBus_JetStream_SlowWriterCannotOverwriteANewerStream(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()

	// payments has read the stream and is slow to send its update; orders
	// provisions in that window.
	entered := make(chan struct{})
	ordersDone := make(chan struct{})
	var once sync.Once
	slow := &hookedJS{beforeUpdate: func(ctx context.Context) {
		once.Do(func() {
			close(entered)
			select {
			case <-ordersDone:
			case <-time.After(700 * time.Millisecond):
			case <-ctx.Done():
			}
		})
	}}
	payments := unprovisionedBus(t, url, "stale", []string{"payments.settled"}, slow)
	orders := unprovisionedBus(t, url, "stale", []string{"orders.placed"}, &hookedJS{})

	paymentsErr := make(chan error, 1)
	go func() { paymentsErr <- ensureStream(payments) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the slow bus never sent an update")
	}
	err := ensureStream(orders)
	close(ordersDone)
	if err := errors.Join(err, <-paymentsErr); err != nil {
		t.Fatalf("provisioning: %v", err)
	}
	assertStreamCaptures(t, url, "stale", "orders.placed", "payments.settled")
}

func TestNATSBus_JetStream_UnchangedStreamIsNotWritten(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()

	hook := &hookedJS{}
	bus := unprovisionedBus(t, url, "steady", []string{"base.event"}, hook)
	if err := ensureStream(bus); err != nil {
		t.Fatalf("ensureJetStream: %v", err)
	}
	if c, u := hook.creates.Load(), hook.updates.Load(); c != 0 || u != 0 {
		t.Fatalf("provisioning a matching stream sent %d create(s) and %d update(s), want none", c, u)
	}
	// Neither the first boot (a create) nor this one needed the bucket.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := jsAdmin(t, url).KeyValue(ctx, jsLeaseBucket); !errors.Is(err, jetstream.ErrBucketNotFound) {
		t.Fatalf("lease bucket lookup = %v, want not found: nothing had to be merged", err)
	}
}

// holdLease creates the lease bucket with ttl, takes stream's lease as
// another instance would, and pre-creates the stream over "old.event".
func holdLease(t *testing.T, url, stream string, ttl time.Duration) jetstream.KeyValue {
	t.Helper()
	admin := jsAdmin(t, url)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := admin.CreateStream(ctx, jetstream.StreamConfig{Name: stream, Subjects: []string{"old.event"}}); err != nil {
		t.Fatalf("pre-create stream: %v", err)
	}
	kv, err := admin.CreateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: jsLeaseBucket, TTL: ttl})
	if err != nil {
		t.Fatalf("create lease bucket: %v", err)
	}
	if _, err := kv.Create(ctx, jsStreamLeaseKey(stream), []byte("another instance")); err != nil {
		t.Fatalf("take lease: %v", err)
	}
	return kv
}

func TestNewNATS_JetStream_HeldLeaseDefersProvisioning(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()

	// A TTL longer than the boot budget: the holder is still at work.
	kv := holdLease(t, url, "held", time.Minute)

	bus, err := NewNATS(newSilentLogger(), NATSConfig{
		URL:       url,
		JetStream: &JetStreamConfig{Stream: "held", Subjects: []string{"new.event"}},
	}, NewLocalRegistry())
	if err != nil {
		t.Fatalf("NewNATS while another instance holds the lease: %v (a wait is not a configuration error)", err)
	}
	t.Cleanup(func() { _ = bus.Close() })
	if got := streamInfo(t, url, "held").Config.Subjects; !slices.Equal(got, []string{"old.event"}) {
		t.Fatalf("subjects = %v: the stream was written while another instance held its lease", got)
	}

	short, cancelShort := context.WithTimeout(context.Background(), time.Second)
	defer cancelShort()
	if err := bus.PublishRaw(short, "new.event", []byte(`{}`), nil); !errors.Is(err, errJSProvisionDeferred) {
		t.Fatalf("PublishRaw while the lease is held = %v, want an errJSProvisionDeferred so the record is retried", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := kv.Delete(ctx, jsStreamLeaseKey("held")); err != nil {
		t.Fatalf("release lease: %v", err)
	}
	if err := bus.PublishRaw(ctx, "new.event", []byte(`{}`), nil); err != nil {
		t.Fatalf("PublishRaw after the lease was released: %v", err)
	}
	assertStreamCaptures(t, url, "held", "old.event", "new.event")
}

// mergeableBus returns a bus whose next provisioning has to update an existing
// stream, so it goes through the lease.
func mergeableBus(t *testing.T, url, stream string, hook *hookedJS, logs *lockedBuffer) *NATSBus {
	t.Helper()
	bus := unprovisionedBus(t, url, stream, []string{"new.event"}, hook)
	if logs != nil {
		bus.logger = slog.New(slog.NewTextHandler(logs, nil))
	}
	return bus
}

// A broker too slow to finish the write in the time the lease allows defers
// provisioning; it is not a configuration error.
func TestNATSBus_JetStream_SlowWriteUnderTheLeaseIsDeferred(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()

	bus := mergeableBus(t, url, "slowlocked", &hookedJS{
		beforeUpdate: func(ctx context.Context) { <-ctx.Done() },
	}, nil)
	if err := ensureStream(bus); !errors.Is(err, errJSProvisionDeferred) {
		t.Fatalf("ensureJetStream with a write that outlives the lease = %v, want errJSProvisionDeferred", err)
	}
}

// Without the lease bucket the same slow write runs out of the provisioning
// budget, which the lease calls share: deferred too.
func TestNATSBus_JetStream_SlowWriteWithoutTheLeaseIsDeferred(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()

	var logs lockedBuffer
	bus := mergeableBus(t, url, "slowunlocked", &hookedJS{
		keyValue: func(context.Context) (jetstream.KeyValue, error) {
			return nil, errors.New("no bucket for this account")
		},
		beforeUpdate: func(ctx context.Context) { <-ctx.Done() },
	}, &logs)
	if err := ensureStream(bus); !errors.Is(err, errJSProvisionDeferred) {
		t.Fatalf("ensureJetStream with a slow write and no lease bucket = %v, want errJSProvisionDeferred", err)
	}
	if !strings.Contains(logs.String(), "lease bucket unavailable") {
		t.Fatalf("the write did not run without the lease; logs:\n%s", logs.String())
	}
}

// One lease call that is only slow is tried again: the bucket is used and no
// permission warning is logged.
func TestNATSBus_JetStream_SlowFirstLeaseCallIsRetried(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()

	var logs lockedBuffer
	var lookups atomic.Int32
	hook := &hookedJS{keyValue: func(ctx context.Context) (jetstream.KeyValue, error) {
		if lookups.Add(1) == 1 {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return nil, nil
	}}
	bus := mergeableBus(t, url, "slowlease", hook, &logs)
	if err := ensureStream(bus); err != nil {
		t.Fatalf("ensureJetStream after one slow lease call: %v", err)
	}
	if strings.Contains(logs.String(), "lease bucket unavailable") {
		t.Fatalf("one slow call was reported as a missing permission; logs:\n%s", logs.String())
	}
	assertStreamCaptures(t, url, "slowlease", "new.event")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := jsAdmin(t, url).KeyValue(ctx, jsLeaseBucket); err != nil {
		t.Fatalf("lease bucket = %v: the write did not use it", err)
	}
}

func TestNewNATS_JetStream_CrashedLeaseHolderExpires(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()

	holdLease(t, url, "crashed", jsLeaseTTL) // never released

	bus := jsTestBus(t, url, "crashed", []string{"new.event"})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := bus.PublishRaw(ctx, "new.event", []byte(`{}`), nil); err != nil {
		t.Fatalf("PublishRaw after a crashed holder's lease: %v", err)
	}
	assertStreamCaptures(t, url, "crashed", "old.event", "new.event")
}

func TestNewNATS_JetStream_ProvisionsUnlockedWhenTheBucketIsDenied(t *testing.T) {
	for _, tc := range []struct{ name, deny string }{
		{"cannot look the bucket up", "$JS.API.STREAM.INFO.KV_" + jsLeaseBucket},
		{"cannot take a lease", "$KV." + jsLeaseBucket + ".>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := natstest.DefaultTestOptions
			opts.Port = -1
			opts.JetStream = true
			opts.StoreDir = t.TempDir()
			opts.Users = []*server.User{
				{Username: "admin", Password: "admin"},
				{Username: "app", Password: "app", Permissions: &server.Permissions{
					Publish: &server.SubjectPermission{Deny: []string{tc.deny}},
				}},
			}
			srv := natstest.RunServer(&opts)
			defer func() { srv.Shutdown(); srv.WaitForShutdown() }()
			adminURL := strings.Replace(srv.ClientURL(), "nats://", "nats://admin:admin@", 1)
			appURL := strings.Replace(srv.ClientURL(), "nats://", "nats://app:app@", 1)

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, err := jsAdmin(t, adminURL).CreateStream(ctx, jetstream.StreamConfig{Name: "acl", Subjects: []string{"old.event"}}); err != nil {
				t.Fatalf("pre-create stream: %v", err)
			}

			var logs lockedBuffer
			bus, err := NewNATS(slog.New(slog.NewTextHandler(&logs, nil)), NATSConfig{
				URL:       appURL,
				JetStream: &JetStreamConfig{Stream: "acl", Subjects: []string{"new.event"}, reconcileEvery: noReconcileTick},
			}, NewLocalRegistry())
			if err != nil {
				t.Fatalf("NewNATS without access to the lease bucket: %v (it must provision unlocked, as it did before the lease)", err)
			}
			t.Cleanup(func() { _ = bus.Close() })
			assertStreamCaptures(t, adminURL, "acl", "old.event", "new.event")

			// A second provisioning stays quiet: the warning is per bus.
			bus.jsCfg.Subjects = []string{"new.event", "newer.event"}
			bus.resetJetStreamReady()
			if err := ensureStream(bus); err != nil {
				t.Fatalf("second unlocked provisioning: %v", err)
			}
			assertStreamCaptures(t, adminURL, "acl", "newer.event")
			// Count the warning lines: their err attribute repeats the phrase.
			if n := strings.Count(logs.String(), `msg="eventbus: JetStream lease bucket unavailable`); n != 1 {
				t.Fatalf("lease warning logged %d time(s), want 1; logs:\n%s", n, logs.String())
			}
			// A refused lease call is not tried again: one violation for
			// each of the two provisionings. They are reported
			// asynchronously, so give the last one time to arrive.
			if err := bus.nc.Flush(); err != nil {
				t.Fatalf("flush: %v", err)
			}
			time.Sleep(300 * time.Millisecond)
			if n := strings.Count(logs.String(), `msg="eventbus: NATS async error"`); n != 2 {
				t.Fatalf("%d permissions violation(s) for two provisionings, want 2: a denied lease call was sent again; logs:\n%s", n, logs.String())
			}
		})
	}
}

func TestNATSBus_JetStream_ReconcileRestoresAStrippedSubject(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()

	bus, err := NewNATS(newSilentLogger(), NATSConfig{
		URL: url,
		JetStream: &JetStreamConfig{
			Stream:         "reconcile",
			Subjects:       []string{"a.b", "c.d"},
			reconcileEvery: 50 * time.Millisecond,
		},
	}, NewLocalRegistry())
	if err != nil {
		t.Fatalf("NewNATS: %v", err)
	}
	t.Cleanup(func() { _ = bus.Close() })

	admin := jsAdmin(t, url)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	eventuallyCaptures := func(why string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			s, err := admin.Stream(ctx, "reconcile")
			if err == nil && slices.Contains(s.CachedInfo().Config.Subjects, "c.d") {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("subject c.d not restored without a publish after %s (lookup err: %v)", why, err)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}

	// An old-runtime replica rewrites the subject list. Nothing publishes.
	if _, err := admin.UpdateStream(ctx, jetstream.StreamConfig{Name: "reconcile", Subjects: []string{"a.b"}}); err != nil {
		t.Fatalf("strip subject: %v", err)
	}
	eventuallyCaptures("an old replica stripped it")

	if err := admin.DeleteStream(ctx, "reconcile"); err != nil {
		t.Fatalf("delete stream: %v", err)
	}
	eventuallyCaptures("the stream was deleted")
}
