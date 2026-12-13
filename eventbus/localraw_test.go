package eventbus

// localraw_test.go pins LocalRawBus: LocalBus satisfies the raw-publish
// seam by decoding through a Registry.

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/i18n"
	"github.com/inxpired/hexago-runtime/intersvcauth"
)

// TestLocalRawBus_PublishRaw_RestoresLocale: the in-process raw path
// restores the enqueue-time locale exactly as a NATS consumer does
// — and, like extractLocale, ignores a value that is not a
// BCP-47 tag rather than handing it to i18n.WithLocale.
func TestLocalRawBus_PublishRaw_RestoresLocale(t *testing.T) {
	for _, tc := range []struct {
		name   string
		header string
		want   i18n.Locale
		wantOK bool
	}{
		{"valid tag", "id-ID", "id-ID", true},
		{"malformed tag ignored", "en_US.UTF-8", "", false},
		{"absent", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			local := New(newSilentLogger())
			reg := NewLocalRegistry()
			reg.Register("user.registered", func() DomainEvent { return natsRoundTripEvent{} })
			var got i18n.Locale
			var ok bool
			local.Subscribe("user.registered", func(ctx context.Context, _ DomainEvent) error {
				got, ok = i18n.FromContextOK(ctx)
				return nil
			})
			headers := map[string]string{}
			if tc.header != "" {
				headers[LocaleHeader] = tc.header
			}
			if err := NewLocalRaw(local, reg).PublishRaw(context.Background(), "user.registered", []byte(`{"user_id":"u1"}`), headers); err != nil {
				t.Fatalf("PublishRaw: %v", err)
			}
			if ok != tc.wantOK || (tc.wantOK && got != tc.want) {
				t.Fatalf("handler locale = (%q, %v); want (%q, %v)", got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

// localraw_test.go: the outbox relay's in-process
// transport must not report a deferred (retry-later) delivery as
// delivered. LocalBus.Publish drops retry-later outcomes for direct
// publishers, which have no redelivery to ask for; the outbox relay does
// (it requeues), and LocalRawBus used to hand it that same nil, so the
// relay marked the record delivered and the event was never processed.

func newLocalRawForTest(t *testing.T, handlers ...Handler) *LocalRawBus {
	t.Helper()
	local := New(newSilentLogger())
	reg := NewLocalRegistry()
	reg.Register("localraw.test", func() DomainEvent { return localRawTestEvent{} })
	for _, h := range handlers {
		local.Subscribe("localraw.test", h)
	}
	return NewLocalRaw(local, reg)
}

func TestLocalRawBus_PublishRaw_RetryLaterIsNotDelivered(t *testing.T) {
	t.Parallel()
	raw := newLocalRawForTest(t, func(context.Context, DomainEvent) error { return RetryLater(time.Minute) })
	err := raw.PublishRaw(context.Background(), "localraw.test", []byte(`{"id":"e-1"}`), nil)
	if !errors.Is(err, ErrRetryLater) {
		t.Fatalf("PublishRaw = %v; want a retry-later error, so the relay requeues instead of marking the record delivered", err)
	}
	var rl *RetryLaterError
	if !errors.As(err, &rl) || rl.Delay != time.Minute {
		t.Fatalf("retry-later hint = %+v; want the subscriber's 1m", rl)
	}
}

// TestLocalRawBus_PublishRaw_DeferralWinsOverASiblingFailure: one
// subscriber fails (that alone counts as delivered) while another
// defers. The event must come back for the deferring one, carrying the
// largest hint.
func TestLocalRawBus_PublishRaw_DeferralWinsOverASiblingFailure(t *testing.T) {
	t.Parallel()
	raw := newLocalRawForTest(t,
		func(context.Context, DomainEvent) error { return errors.New("sibling failed") },
		func(context.Context, DomainEvent) error { return RetryLater(2 * time.Second) },
		func(context.Context, DomainEvent) error { return RetryLater(30 * time.Second) },
	)
	err := raw.PublishRaw(context.Background(), "localraw.test", []byte(`{"id":"e-2"}`), nil)
	var rl *RetryLaterError
	if !errors.As(err, &rl) || rl.Delay != 30*time.Second {
		t.Fatalf("PublishRaw = %v; want a retry-later carrying the largest hint (30s)", err)
	}
}

// TestLocalBus_Publish_StillDropsRetryLater: a direct in-process publisher
// keeps the retry-later contract (nil for a deferred duplicate).
func TestLocalBus_Publish_StillDropsRetryLater(t *testing.T) {
	t.Parallel()
	raw := newLocalRawForTest(t, func(context.Context, DomainEvent) error { return RetryLater(time.Minute) })
	if err := raw.Publish(context.Background(), localRawTestEvent{ID: "e-3"}); err != nil {
		t.Fatalf("LocalBus.Publish = %v; want nil, a direct publisher has no redelivery to ask for", err)
	}
}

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
// a subscriber's own failure is not a publish failure. Returning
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
