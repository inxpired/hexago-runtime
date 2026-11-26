package eventbus

// localraw_retrylater_test.go — #5587: the outbox relay's in-process
// transport must not report a deferred (retry-later) delivery as
// delivered. LocalBus.Publish drops retry-later outcomes for direct
// publishers, which have no redelivery to ask for; the outbox relay does
// (it requeues), and LocalRawBus used to hand it that same nil, so the
// relay marked the record delivered and the event was never processed.

import (
	"context"
	"errors"
	"testing"
	"time"
)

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
// subscriber fails (that alone counts as delivered, #5308) while another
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
// keeps #5116's contract (nil for a deferred duplicate).
func TestLocalBus_Publish_StillDropsRetryLater(t *testing.T) {
	t.Parallel()
	raw := newLocalRawForTest(t, func(context.Context, DomainEvent) error { return RetryLater(time.Minute) })
	if err := raw.Publish(context.Background(), localRawTestEvent{ID: "e-3"}); err != nil {
		t.Fatalf("LocalBus.Publish = %v; want nil, a direct publisher has no redelivery to ask for", err)
	}
}
