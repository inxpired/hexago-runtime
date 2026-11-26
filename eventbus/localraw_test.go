package eventbus

// localraw_test.go pins LocalRawBus: LocalBus satisfies the raw-publish
// seam by decoding through a Registry.

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/intersvcauth"
)

type localRawTestEvent struct {
	ID string    `json:"id"`
	At time.Time `json:"at"`
}

func (e localRawTestEvent) EventName() string     { return "localraw.test" }
func (e localRawTestEvent) OccurredAt() time.Time { return e.At }

// TestNewLocalRaw_NilArgsPanic pins the fail-fast contract mirroring
// NewNATS's required-registry validation.
func TestNewLocalRaw_NilArgsPanic(t *testing.T) {
	t.Run("nil_bus", func(t *testing.T) {
		defer func() {
			if recover() == nil {
				t.Fatal("NewLocalRaw(nil, registry): want panic, got none")
				return
			}
		}()
		NewLocalRaw(nil, NewLocalRegistry())
	})
	t.Run("nil_registry", func(t *testing.T) {
		defer func() {
			if recover() == nil {
				t.Fatal("NewLocalRaw(bus, nil): want panic, got none")
				return
			}
		}()
		NewLocalRaw(New(newSilentLogger()), nil)
	})
}

// TestLocalRawBus_PublishRaw_DecodesAndDispatchesWithTenant pins the
// happy path: the stored bytes decode back into the typed event via
// the wrapped registry, the enqueue-time tenant header is restored
// onto ctx, and dispatch reaches every handler subscribed on the
// embedded LocalBus — exactly the shape the generated
// outboxRelayPublisher shim's interim decode path already proves for
// the GENERATED project (main_monolith_test.go.tmpl), now a substrate
// capability.
func TestLocalRawBus_PublishRaw_DecodesAndDispatchesWithTenant(t *testing.T) {
	local := New(newSilentLogger())
	reg := NewLocalRegistry()
	reg.Register("localraw.test", func() DomainEvent { return localRawTestEvent{} })
	raw := NewLocalRaw(local, reg)

	var gotEvt DomainEvent
	var gotTenant string
	local.Subscribe("localraw.test", func(ctx context.Context, e DomainEvent) error {
		gotEvt = e
		gotTenant = intersvcauth.TenantFromContext(ctx)
		return nil
	})

	payload, err := json.Marshal(localRawTestEvent{ID: "r-1"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := raw.PublishRaw(context.Background(), "localraw.test", payload,
		map[string]string{TenantIDHeader: "tenant-9"}); err != nil {
		t.Fatalf("PublishRaw: %v", err)
	}

	evt, ok := gotEvt.(localRawTestEvent)
	if !ok {
		t.Fatalf("handler received %T; want the registry-decoded localRawTestEvent", gotEvt)
	}
	if evt.ID != "r-1" {
		t.Errorf("decoded event ID = %q; want %q", evt.ID, "r-1")
	}
	if gotTenant != "tenant-9" {
		t.Errorf("handler ctx tenant = %q; want %q (enqueue-time tenant must be re-attached)", gotTenant, "tenant-9")
	}
}

// TestLocalRawBus_PublishRaw_NoTenantHeaderLeavesCtxUnchanged pins the
// common fire-and-forget case: no TenantIDHeader present means no
// tenant is attached (never an empty-string tenant claim forced onto
// ctx).
func TestLocalRawBus_PublishRaw_NoTenantHeaderLeavesCtxUnchanged(t *testing.T) {
	local := New(newSilentLogger())
	reg := NewLocalRegistry()
	reg.Register("localraw.test", func() DomainEvent { return localRawTestEvent{} })
	raw := NewLocalRaw(local, reg)

	sawTenant := "unset"
	local.Subscribe("localraw.test", func(ctx context.Context, _ DomainEvent) error {
		sawTenant = intersvcauth.TenantFromContext(ctx)
		return nil
	})

	payload, err := json.Marshal(localRawTestEvent{ID: "r-2"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := raw.PublishRaw(context.Background(), "localraw.test", payload, nil); err != nil {
		t.Fatalf("PublishRaw: %v", err)
	}
	if sawTenant != "" {
		t.Errorf("handler ctx tenant = %q; want empty (no header present)", sawTenant)
	}
}

// TestLocalRawBus_PublishRaw_UnknownSubjectErrs pins the fail-loud
// contract: a record whose subject was never registered returns a
// decode error rather than silently dropping it.
func TestLocalRawBus_PublishRaw_UnknownSubjectErrs(t *testing.T) {
	raw := NewLocalRaw(New(newSilentLogger()), NewLocalRegistry())
	if err := raw.PublishRaw(context.Background(), "never.registered", []byte(`{}`), nil); err == nil {
		t.Fatal("PublishRaw with unregistered subject: want decode error, got nil")
	}
}

// TestLocalRawBus_PublishRaw_SubscriberFailureCountsAsDelivered pins
// #5308: a subscriber's own failure is not a publish failure. Returning
// it made the outbox relay retry and requeue the record, re-running every
// sibling subscriber on each attempt.
func TestLocalRawBus_PublishRaw_SubscriberFailureCountsAsDelivered(t *testing.T) {
	local := New(newSilentLogger())
	reg := NewLocalRegistry()
	reg.Register("localraw.test", func() DomainEvent { return localRawTestEvent{} })
	raw := NewLocalRaw(local, reg)

	sibling := 0
	local.Subscribe("localraw.test", func(context.Context, DomainEvent) error { sibling++; return nil })
	local.Subscribe("localraw.test", func(context.Context, DomainEvent) error { return errors.New("deterministic business failure") })

	payload, _ := json.Marshal(localRawTestEvent{ID: "e-1"})
	if err := raw.PublishRaw(context.Background(), "localraw.test", payload, nil); err != nil {
		t.Fatalf("PublishRaw = %v; a subscriber failure must count as delivered (nil)", err)
	}
	if sibling != 1 {
		t.Fatalf("sibling subscriber ran %d times, want 1", sibling)
	}
}

// TestLocalRawBus_PublishRaw_DoneCtxIsAFailedAttempt mirrors
// NATSBus.PublishRaw: a done ctx must never let the relay mark a record
// delivered (LocalBus.Publish alone would skip dispatch and return nil).
func TestLocalRawBus_PublishRaw_DoneCtxIsAFailedAttempt(t *testing.T) {
	local := New(newSilentLogger())
	reg := NewLocalRegistry()
	reg.Register("localraw.test", func() DomainEvent { return localRawTestEvent{} })
	ran := false
	local.Subscribe("localraw.test", func(context.Context, DomainEvent) error { ran = true; return nil })

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := NewLocalRaw(local, reg).PublishRaw(ctx, "localraw.test", []byte(`{"id":"e-1"}`), nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("PublishRaw on a done ctx = %v; want context.Canceled (a failed attempt)", err)
	}
	if ran {
		t.Fatal("a handler ran for a done-ctx raw publish")
	}
}

// TestLocalRawBus_SatisfiesBus pins that LocalRawBus still works as a
// drop-in Bus for Subscribe — the embedding must not shadow or break
// LocalBus's own methods.
func TestLocalRawBus_SatisfiesBus(t *testing.T) {
	local := New(newSilentLogger())
	raw := NewLocalRaw(local, NewLocalRegistry())

	got := make(chan DomainEvent, 1)
	raw.Subscribe("localraw.test", func(_ context.Context, e DomainEvent) error {
		got <- e
		return nil
	})
	if err := raw.Publish(context.Background(), localRawTestEvent{ID: "direct"}); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	select {
	case e := <-got:
		if e.(localRawTestEvent).ID != "direct" {
			t.Errorf("got event ID = %q, want %q", e.(localRawTestEvent).ID, "direct")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("handler was not invoked")
	}
}
