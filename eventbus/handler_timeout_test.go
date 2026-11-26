package eventbus

// handler_timeout_test.go — #5420: NATS dispatch bounds every delivery's
// handlers by NATSConfig.HandlerTimeout. Before, a message without a
// deadline header ran on context.Background(), so one handler stalled on a
// downstream blocked its subscription forever (core NATS then dropped
// overflowing messages silently; JetStream stalled the consumer).

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
)

// dispatchBus is a NATSBus with just enough state for dispatchWire: no
// connection, one subscribed handler.
func dispatchBus(t *testing.T, logger *slog.Logger, handlerTimeout time.Duration, h Handler) *NATSBus {
	t.Helper()
	if logger == nil {
		logger = newSilentLogger()
	}
	registry := NewLocalRegistry()
	registry.Register("user.registered", func() DomainEvent { return natsRoundTripEvent{} })
	return &NATSBus{
		logger:         logger,
		registry:       registry,
		handlerTimeout: resolveHandlerTimeout(handlerTimeout),
		handlers:       map[string][]Handler{"user.registered": {h}},
		subs:           map[string]*nats.Subscription{},
	}
}

var userRegisteredPayload = []byte(`{"user_id":"u1","email":"a@b.c"}`)

// TestDispatch_HandlerTimeoutBoundsAHandlerWithNoDeadlineHeader is the
// #5420 regression: a handler that waits on a stalled downstream is
// cancelled by the bus instead of holding the subscription forever.
func TestDispatch_HandlerTimeoutBoundsAHandlerWithNoDeadlineHeader(t *testing.T) {
	var logs lockedBuffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	b := dispatchBus(t, logger, 150*time.Millisecond, func(ctx context.Context, _ DomainEvent) error {
		if _, ok := ctx.Deadline(); !ok {
			return errors.New("handler ctx has no deadline")
		}
		select {
		case <-ctx.Done(): // the stalled downstream honours ctx
			return ctx.Err()
		case <-time.After(5 * time.Second):
			return errors.New("handler was never cancelled")
		}
	})

	start := time.Now()
	err := b.dispatchWire("user.registered", nats.Header{}, userRegisteredPayload, time.Time{})
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("dispatch took %s; the handler timeout never fired", elapsed)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("dispatch error = %v; want the handler's context.DeadlineExceeded", err)
	}
	if errors.Is(err, errPermanentDelivery) {
		t.Fatalf("a handler timeout is transient (JetStream must nak, not term): %v", err)
	}
	if !strings.Contains(logs.String(), "exceeded the bus handler timeout") {
		t.Fatalf("the bus did not say its own timeout cancelled the handler:\n%s", logs.String())
	}
}

// deadlineOf runs one dispatch and reports the handler ctx's deadline.
func deadlineOf(t *testing.T, handlerTimeout time.Duration, header nats.Header) (time.Time, bool) {
	t.Helper()
	var (
		dl time.Time
		ok bool
	)
	b := dispatchBus(t, nil, handlerTimeout, func(ctx context.Context, _ DomainEvent) error {
		dl, ok = ctx.Deadline()
		return nil
	})
	if err := b.dispatchWire("user.registered", header, userRegisteredPayload, time.Time{}); err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	return dl, ok
}

func headerWithDeadline(at time.Time) nats.Header {
	h := nats.Header{}
	h.Set(DeadlineHeader, strconv.FormatInt(at.UnixNano(), 10))
	return h
}

func TestDispatch_HandlerTimeoutClampsAFarHeaderDeadline(t *testing.T) {
	t.Parallel()
	before := time.Now()
	dl, ok := deadlineOf(t, time.Second, headerWithDeadline(time.Now().Add(time.Hour)))
	if !ok || dl.After(before.Add(2*time.Second)) {
		t.Fatalf("handler deadline = %v (ok=%v); want the 1s handler timeout, not the 1h header deadline", dl, ok)
	}
}

func TestDispatch_ShorterHeaderDeadlineStillWins(t *testing.T) {
	want := time.Now().Add(300 * time.Millisecond)
	dl, ok := deadlineOf(t, time.Minute, headerWithDeadline(want))
	if !ok || dl.Sub(want).Abs() > 10*time.Millisecond {
		t.Fatalf("handler deadline = %v (ok=%v); want the publisher's sooner deadline %v", dl, ok, want)
	}
}

func TestDispatch_ZeroHandlerTimeoutAppliesTheDefault(t *testing.T) {
	before := time.Now()
	dl, ok := deadlineOf(t, 0, nats.Header{})
	if !ok {
		t.Fatal("zero HandlerTimeout left the dispatch unbounded; want DefaultHandlerTimeout")
	}
	if got := dl.Sub(before); got < DefaultHandlerTimeout-time.Second || got > DefaultHandlerTimeout+time.Second {
		t.Fatalf("default budget = %s, want ~%s", got, DefaultHandlerTimeout)
	}
}

func TestDispatch_NegativeHandlerTimeoutDisablesTheBound(t *testing.T) {
	t.Parallel()
	if _, ok := deadlineOf(t, -1, nats.Header{}); ok {
		t.Fatal("a negative HandlerTimeout must leave a header-less dispatch unbounded (opt-out)")
	}
}

func TestDispatch_ExpiredHeaderDeadlineIsStillPermanent(t *testing.T) {
	t.Parallel()
	b := dispatchBus(t, nil, time.Minute, func(context.Context, DomainEvent) error {
		t.Error("handler ran for an already-expired deadline")
		return nil
	})
	err := b.dispatchWire("user.registered", headerWithDeadline(time.Now().Add(-time.Minute)), userRegisteredPayload, time.Time{})
	if !errors.Is(err, errPermanentDelivery) {
		t.Fatalf("expired-on-arrival = %v; want errPermanentDelivery (Term)", err)
	}
}

func TestResolveHandlerTimeout(t *testing.T) {
	t.Parallel()
	for in, want := range map[time.Duration]time.Duration{
		0:                DefaultHandlerTimeout,
		-time.Second:     0,
		5 * time.Second:  5 * time.Second,
		10 * time.Minute: 10 * time.Minute,
	} {
		if got := resolveHandlerTimeout(in); got != want {
			t.Errorf("resolveHandlerTimeout(%s) = %s, want %s", in, got, want)
		}
	}
}

// jsServerDefaultAckWait is the NATS server's AckWait when
// [JetStreamConfig.AckWait] is zero (the server applies it; the bus does
// not need it since retry-later naks stopped clamping to AckWait).
const jsServerDefaultAckWait = 30 * time.Second

// TestDefaultHandlerTimeout_FitsTheDeliveryModel pins the co-designed
// ordering (#5116/#5419/#5420): the default handler budget never outlives
// the broker's default AckWait, so a cancelled handler naks before the
// broker would redeliver it mid-flight. (Its ordering against the
// idempotency in-flight lease is pinned in idempotency.)
func TestDefaultHandlerTimeout_FitsTheDeliveryModel(t *testing.T) {
	t.Parallel()
	if DefaultHandlerTimeout > jsServerDefaultAckWait {
		t.Fatalf("DefaultHandlerTimeout %s > server-default AckWait %s", DefaultHandlerTimeout, jsServerDefaultAckWait)
	}
}

// TestNewNATS_NoWarningWhenHandlerTimeoutOutlivesAckWait: #5420 warned at
// boot that a HandlerTimeout above AckWait lets the broker redeliver a
// still-running handler. The in-progress heartbeat (#5553) removed that
// redelivery (TestNATSBus_JetStream_HandlerTimeoutAboveAckWaitIsSafe), so
// the warning would be false.
func TestNewNATS_NoWarningWhenHandlerTimeoutOutlivesAckWait(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()
	var logs lockedBuffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	bus, err := NewNATS(logger, NATSConfig{
		URL:            url,
		HandlerTimeout: time.Minute,
		JetStream:      &JetStreamConfig{Stream: "ht_warn", Subjects: []string{"user.registered"}, AckWait: 10 * time.Second},
	}, NewLocalRegistry())
	if err != nil {
		t.Fatalf("NewNATS: %v", err)
	}
	defer func() { _ = bus.Close() }()
	if strings.Contains(logs.String(), "AckWait") {
		t.Fatalf("boot logged an AckWait sizing warning the heartbeat made false:\n%s", logs.String())
	}
}
