package eventbus

// jetstream_provision_test.go — stream provisioning across replicas and
// binaries (#5417), against a real JetStream-enabled embedded NATS server:
//
//   - Two binaries (or an old and a new replica during a rolling deploy)
//     that provision the same stream with DIFFERENT subject lists must
//     not strip each other's subjects: provisioning unions the existing
//     stream's subjects with the local ones.
//   - A bus whose cached "stream is ready" flag has gone stale — the stream
//     was deleted, or another replica stripped one of this bus's subjects —
//     re-provisions on the next publish instead of failing until restart.

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// jsAdmin opens an independent JetStream API handle (not the bus under
// test) for arranging and inspecting stream state.
func jsAdmin(t *testing.T, url string) jetstream.JetStream {
	t.Helper()
	nc, err := nats.Connect(url)
	if err != nil {
		t.Fatalf("connect (admin): %v", err)
	}
	t.Cleanup(nc.Close)
	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatalf("jetstream.New (admin): %v", err)
	}
	return js
}

func TestNewNATS_JetStream_UnionsSubjectsWithExistingStream(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()

	// Binary A owns {order.placed, order.shipped}; binary B, sharing the
	// stream, only knows {order.placed}. B booting second must not strip
	// order.shipped from the stream.
	busA := jsTestBus(t, url, "shared", []string{"order.placed", "order.shipped"})
	_ = jsTestBus(t, url, "shared", []string{"order.placed"})

	info := streamInfo(t, url, "shared")
	for _, want := range []string{"order.placed", "order.shipped"} {
		if !slices.Contains(info.Config.Subjects, want) {
			t.Fatalf("stream subjects after the second binary provisioned = %v; %q was stripped (#5417: provisioning must union, not replace)", info.Config.Subjects, want)
		}
	}
	if err := busA.PublishRaw(context.Background(), "order.shipped", []byte(`{}`), nil); err != nil {
		t.Fatalf("binary A publish to its own subject after binary B provisioned: %v", err)
	}
}

func TestNATSBus_PublishRaw_JetStream_RestoresSubjectStrippedByOldReplica(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()

	bus := jsTestBus(t, url, "rolling", []string{"user.created", "user.deleted"})

	// An old replica (pre-union provisioning) rewrites the stream with
	// only the subjects IT knows, after this bus cached its ready flag.
	admin := jsAdmin(t, url)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := admin.UpdateStream(ctx, jetstream.StreamConfig{
		Name:     "rolling",
		Subjects: []string{"user.created"},
	}); err != nil {
		t.Fatalf("simulate old replica: %v", err)
	}

	if err := bus.PublishRaw(context.Background(), "user.deleted", []byte(`{}`), nil); err != nil {
		t.Fatalf("PublishRaw to a subject an old replica stripped: %v (#5417: the bus must re-provision instead of failing until restart)", err)
	}
	info := streamInfo(t, url, "rolling")
	if !slices.Contains(info.Config.Subjects, "user.deleted") {
		t.Fatalf("stream subjects = %v, want user.deleted restored", info.Config.Subjects)
	}
	if info.State.Msgs != 1 {
		t.Fatalf("stream stored %d message(s), want 1", info.State.Msgs)
	}
}

func TestNATSBus_PublishRaw_JetStream_RecreatesDeletedStream(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()

	bus := jsTestBus(t, url, "ephemeral", []string{"job.done"})

	admin := jsAdmin(t, url)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := admin.DeleteStream(ctx, "ephemeral"); err != nil {
		t.Fatalf("delete stream: %v", err)
	}

	if err := bus.PublishRaw(context.Background(), "job.done", []byte(`{}`), nil); err != nil {
		t.Fatalf("PublishRaw after the stream was deleted: %v (#5417: a stale ready flag must not fail every publish until restart)", err)
	}
	if info := streamInfo(t, url, "ephemeral"); info.State.Msgs != 1 {
		t.Fatalf("recreated stream stored %d message(s), want 1", info.State.Msgs)
	}
}

func TestNATSBus_JetStream_ConsumerBindRecreatesDeletedStream(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()

	bus := jsTestBus(t, url, "rebind", []string{"invoice.paid"})

	admin := jsAdmin(t, url)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := admin.DeleteStream(ctx, "rebind"); err != nil {
		t.Fatalf("delete stream: %v", err)
	}

	// The first bind sees the stream gone. It may fail, but it must clear
	// the cached ready flag so the rebind loop's next attempt recreates
	// the stream instead of failing forever.
	if err := bus.bindJSConsumer("invoice.paid"); err == nil {
		return // recreated within the same attempt — also correct
	} else if !errors.Is(err, jetstream.ErrStreamNotFound) {
		t.Fatalf("first bind after delete: unexpected error %v", err)
	}
	if err := bus.bindJSConsumer("invoice.paid"); err != nil {
		t.Fatalf("second bind after delete: %v (#5417: the rebind loop must re-provision the stream)", err)
	}
	_ = streamInfo(t, url, "rebind") // fails the test if the stream was not recreated
}

func TestNewNATS_JetStream_KeepsStreamSettingsItDoesNotOwn(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()

	// An operator tuned the stream by hand. Re-provisioning on the next
	// boot merges into that configuration instead of resetting it.
	admin := jsAdmin(t, url)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := admin.CreateStream(ctx, jetstream.StreamConfig{
		Name:        "tuned",
		Subjects:    []string{"a.b"},
		MaxMsgs:     1000,
		Description: "operator-tuned",
	}); err != nil {
		t.Fatalf("pre-create stream: %v", err)
	}

	_ = jsTestBus(t, url, "tuned", []string{"a.b", "c.d"})

	info := streamInfo(t, url, "tuned")
	if info.Config.MaxMsgs != 1000 || info.Config.Description != "operator-tuned" {
		t.Fatalf("operator settings after provisioning: MaxMsgs=%d Description=%q; want 1000 / operator-tuned kept", info.Config.MaxMsgs, info.Config.Description)
	}
	if !slices.Equal(info.Config.Subjects, []string{"a.b", "c.d"}) {
		t.Fatalf("subjects = %v, want [a.b c.d]", info.Config.Subjects)
	}
	if info.Config.Duplicates != DefaultJetStreamDedupWindow {
		t.Fatalf("dedup window = %v, want the bus-owned %v", info.Config.Duplicates, DefaultJetStreamDedupWindow)
	}
}

func TestNewNATS_JetStream_SubjectOwnedByAnotherStreamFailsLoud(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()

	admin := jsAdmin(t, url)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := admin.CreateStream(ctx, jetstream.StreamConfig{Name: "foreign", Subjects: []string{"x.y"}}); err != nil {
		t.Fatalf("pre-create foreign stream: %v", err)
	}
	_, err := NewNATS(newSilentLogger(), NATSConfig{
		URL:       url,
		JetStream: &JetStreamConfig{Stream: "mine", Subjects: []string{"x.y"}},
	}, NewLocalRegistry())
	if err == nil {
		t.Fatal("NewNATS over a subject another stream owns returned nil; want a loud configuration error")
	}
}

func TestNATSBus_PublishRaw_JetStream_UncapturedSubjectStaysAnError(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()

	// A subject this bus never declared is not re-provisioned into the
	// stream: the retry path is only for subjects the bus owns.
	bus := jsTestBus(t, url, "own_only", []string{"a.b"})
	if err := bus.PublishRaw(context.Background(), "x.y", []byte("x"), nil); err == nil {
		t.Fatal("PublishRaw to an undeclared subject returned nil; want an error")
	}
	if info := streamInfo(t, url, "own_only"); slices.Contains(info.Config.Subjects, "x.y") {
		t.Fatalf("stream subjects = %v; an undeclared subject must never be added", info.Config.Subjects)
	}
}
