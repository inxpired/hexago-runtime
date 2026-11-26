package eventbus

// jetstream_followups_5601_test.go — #5601 item 2 and the #5113 follow-up:
//
//   - the "delivery attempts exhausted" Error log is rate-limited per
//     event, so a principal that can publish to a consumer inbox and forge
//     NumDelivered cannot turn the log into a flood (log noise only: the
//     nak goes to the forger's own reply subject);
//   - a store time ahead of the consumer clock by more than the skew,
//     judged at consume time instead, is reported once per bus with a Warn.

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// exhaustBus is a bare JetStream-consuming bus (MaxDeliver 2) whose
// handler always fails, logging to the returned buffer. Its exhaustion-log
// flushes are recorded by a fakeAfter (never run on their own), so a test
// fires them when it chooses.
func exhaustBus() (*NATSBus, *lockedBuffer) {
	b, logs, _ := exhaustBusWithFlushes()
	return b, logs
}

// exhaustBusWithFlushes is exhaustBus that also returns its flush recorder.
func exhaustBusWithFlushes() (*NATSBus, *lockedBuffer, *fakeAfter) {
	var logs lockedBuffer
	registry := NewLocalRegistry()
	registry.Register("user.registered", func() DomainEvent { return natsRoundTripEvent{} })
	after := &fakeAfter{}
	b := &NATSBus{
		logger:         slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		registry:       registry,
		handlerTimeout: DefaultHandlerTimeout,
		jsCfg:          (&JetStreamConfig{Stream: "s", Subjects: []string{"user.registered"}, MaxDeliver: 2}).withDefaults(),
		handlers: map[string][]Handler{"user.registered": {func(context.Context, DomainEvent) error {
			return errors.New("deterministic failure")
		}}},
		jsExhaustAfter: after.schedule,
	}
	return b, &logs, after
}

// fakeAfter records the flushes the exhaustion limiter schedules.
type fakeAfter struct {
	mu      sync.Mutex
	pending []*fakeTimer
}

// fakeTimer is one scheduled flush.
type fakeTimer struct {
	d       time.Duration
	f       func()
	stopped bool
}

func (a *fakeAfter) schedule(d time.Duration, f func()) func() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	ft := &fakeTimer{d: d, f: f}
	a.pending = append(a.pending, ft)
	return func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		was := !ft.stopped
		ft.stopped = true
		return was
	}
}

// scheduled returns every flush scheduled so far.
func (a *fakeAfter) scheduled() []*fakeTimer {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]*fakeTimer(nil), a.pending...)
}

// fire runs ft's flush as its timer would, even if it was stopped (a
// timer that fires as it is being stopped).
func (ft *fakeTimer) fire() { ft.f() }

func deliverFailing(b *NATSBus, delivered uint64) *fakeJSMsg {
	m := &fakeJSMsg{
		meta:    &jetstream.MsgMetadata{Timestamp: time.Now(), NumDelivered: delivered, Stream: "s", Consumer: "c"},
		headers: nats.Header{},
		data:    []byte(`{"user_id":"u1","email":"a@b.c"}`),
	}
	b.makeJSMsgHandler("user.registered", 30*time.Second)(m)
	return m
}

func TestJetStreamHandler_ExhaustionLogIsRateLimitedPerEvent(t *testing.T) {
	t.Parallel()
	b, logs := exhaustBus()
	now := time.Unix(1_800_000_000, 0)
	b.jsExhaustClock = func() time.Time { return now }

	// A forger repeats NumDelivered >= MaxDeliver: every delivery is still
	// nak'd (the protocol reply is unchanged) but only the first is logged.
	for i := range 5 {
		if m := deliverFailing(b, 2); m.naks.Load() != 1 {
			t.Fatalf("delivery %d: naks=%d, want 1 (rate limiting must not change the protocol reply)", i, m.naks.Load())
		}
	}
	if got := strings.Count(logs.String(), "delivery attempts exhausted"); got != 1 {
		t.Fatalf("5 exhaustions inside the interval logged %d times, want 1:\n%s", got, logs.String())
	}

	// After the interval the next one is logged and reports what was held back.
	now = now.Add(exhaustLogInterval + time.Second)
	deliverFailing(b, 2)
	out := logs.String()
	if got := strings.Count(out, "delivery attempts exhausted"); got != 2 {
		t.Fatalf("after the interval: %d logs, want 2:\n%s", got, out)
	}
	if !strings.Contains(out, "suppressed=4") {
		t.Errorf("second report does not say it held back 4 earlier reports:\n%s", out)
	}
}

// TestJetStreamHandler_ExhaustionCountSurvivesClose: a burst of
// exhaustions that ends inside the interval, followed by the bus
// stopping, must still report how many lines were held back (and which
// stream sequences), although no later exhaustion comes to carry them.
func TestJetStreamHandler_ExhaustionCountSurvivesClose(t *testing.T) {
	t.Parallel()
	b, logs := exhaustBus()
	now := time.Unix(1_800_000_000, 0)
	b.jsExhaustClock = func() time.Time { return now }
	for seq := range uint64(5) {
		deliverFailingSeq(b, 100+seq)
	}
	b.stopJetStreamConsumers()
	out := logs.String()
	if !strings.Contains(out, "suppressed=4") {
		t.Fatalf("a burst that ended mid-interval lost its suppressed count at Close:\n%s", out)
	}
	if !strings.Contains(out, "first_suppressed_stream_seq=101") || !strings.Contains(out, "last_suppressed_stream_seq=104") {
		t.Errorf("the held-back report does not name the suppressed stream sequences 101..104:\n%s", out)
	}
}

// deliverFailingSeq delivers a message at stream sequence seq on its last
// attempt (NumDelivered == MaxDeliver == 2).
func deliverFailingSeq(b *NATSBus, seq uint64) {
	m := &fakeJSMsg{
		meta:    &jetstream.MsgMetadata{Timestamp: time.Now(), NumDelivered: 2, Stream: "s", Consumer: "c", Sequence: jetstream.SequencePair{Stream: seq}},
		headers: nats.Header{},
		data:    []byte(`{"user_id":"u1","email":"a@b.c"}`),
	}
	b.makeJSMsgHandler("user.registered", 30*time.Second)(m)
}

func TestJetStreamHandler_ExhaustionBelowMaxDeliverIsNotLogged(t *testing.T) {
	t.Parallel()
	b, logs := exhaustBus()
	deliverFailing(b, 1)
	if strings.Contains(logs.String(), "delivery attempts exhausted") {
		t.Fatalf("delivery 1 of 2 reported as exhausted:\n%s", logs.String())
	}
}

// TestJetStreamHandler_ExhaustionCountReportedAtTheIntervalBoundary: a
// burst that ends inside the interval arms ONE flush, due when the
// interval ends; firing it with no further delivery reports the count and
// the suppressed stream sequences.
func TestJetStreamHandler_ExhaustionCountReportedAtTheIntervalBoundary(t *testing.T) {
	t.Parallel()
	b, logs, after := exhaustBusWithFlushes()
	now := time.Unix(1_800_000_000, 0)
	b.jsExhaustClock = func() time.Time { return now }
	deliverFailingSeq(b, 100)
	now = now.Add(10 * time.Second)
	for seq := range uint64(4) {
		deliverFailingSeq(b, 101+seq)
	}
	flushes := after.scheduled()
	if len(flushes) != 1 {
		t.Fatalf("a burst of 4 suppressed exhaustions scheduled %d flushes, want 1", len(flushes))
	}
	if flushes[0].d != exhaustLogInterval-10*time.Second {
		t.Errorf("flush due in %v, want %v (the end of the interval)", flushes[0].d, exhaustLogInterval-10*time.Second)
	}
	if strings.Contains(logs.String(), "suppressed=") {
		t.Fatalf("held-back count reported before the interval ended:\n%s", logs.String())
	}
	now = now.Add(exhaustLogInterval)
	flushes[0].fire()
	out := logs.String()
	for _, want := range []string{"suppressed=4", "first_suppressed_stream_seq=101", "last_suppressed_stream_seq=104", "JetStream delivery attempts exhausted for more messages than were logged", "level=ERROR"} {
		if !strings.Contains(out, want) {
			t.Errorf("boundary report lacks %q:\n%s", want, out)
		}
	}
	// The count is reported once: a later exhaustion line carries none of it.
	deliverFailingSeq(b, 200)
	if got := strings.Count(logs.String(), "suppressed=4"); got != 1 {
		t.Errorf("suppressed=4 reported %d times, want once:\n%s", got, logs.String())
	}
}

// TestJetStreamHandler_ExhaustionLineBeforeTheFlushReportsTheCountOnce:
// when the next exhaustion line comes first, it carries the count, cancels
// the flush, and a flush that fires anyway (overtaken) reports nothing.
func TestJetStreamHandler_ExhaustionLineBeforeTheFlushReportsTheCountOnce(t *testing.T) {
	t.Parallel()
	b, logs, after := exhaustBusWithFlushes()
	now := time.Unix(1_800_000_000, 0)
	b.jsExhaustClock = func() time.Time { return now }
	for seq := range uint64(3) {
		deliverFailingSeq(b, 10+seq)
	}
	now = now.Add(exhaustLogInterval)
	deliverFailingSeq(b, 50)
	flushes := after.scheduled()
	if len(flushes) != 1 || !flushes[0].stopped {
		t.Fatalf("flushes = %d (stopped %v); want the one armed flush cancelled by the line", len(flushes), len(flushes) == 1 && flushes[0].stopped)
	}
	flushes[0].fire()
	out := logs.String()
	if got := strings.Count(out, "suppressed="); got != 1 || !strings.Contains(out, "suppressed=2") {
		t.Errorf("want exactly one report of suppressed=2:\n%s", out)
	}
}

// TestNATSBus_ExhaustAfterDefaultsToARealTimer: without a test hook the
// flush is scheduled on a real timer, and its cancel stops it.
func TestNATSBus_ExhaustAfterDefaultsToARealTimer(t *testing.T) {
	t.Parallel()
	b := &NATSBus{}
	fired := make(chan struct{})
	b.exhaustAfter(time.Millisecond, func() { close(fired) })
	select {
	case <-fired:
	case <-time.After(10 * time.Second):
		t.Fatal("the default flush timer never fired")
	}
	if !b.exhaustAfter(time.Hour, func() { t.Error("a cancelled flush ran") })() {
		t.Error("cancelling a pending default flush reported it had already fired")
	}
}

func TestExhaustLogLimiter_KeysAreIndependentAndBounded(t *testing.T) {
	t.Parallel()
	var l exhaustLogLimiter
	armed := 0
	arm := func(time.Duration, uint64) func() bool { armed++; return func() bool { return true } }
	now := time.Unix(1_800_000_000, 0)
	if ok, _ := l.allow("a", now, 1, arm); !ok {
		t.Fatal("first report for a suppressed")
	}
	if ok, _ := l.allow("b", now, 1, arm); !ok {
		t.Fatal("first report for b suppressed by a")
	}
	if ok, _ := l.allow("a", now.Add(time.Second), 2, arm); ok {
		t.Fatal("second report for a inside the interval allowed")
	}
	// Past the bound, events with nothing held are dropped; memory stays
	// bounded and a held count is never thrown away.
	for i := range exhaustLogMaxKeys * 3 {
		l.allow(string(rune(0x4e00+i)), now, 1, arm)
	}
	l.mu.Lock()
	n, aHeld := len(l.events), l.events["a"]
	l.mu.Unlock()
	if n > exhaustLogMaxKeys {
		t.Fatalf("limiter tracks %d events; must stay bounded by %d", n, exhaustLogMaxKeys)
	}
	if aHeld == nil || aHeld.held.count != 1 {
		t.Fatalf("event a's held count was dropped by the bound: %+v", aHeld)
	}
	// Every tracked event holding a count: a new event is logged untracked.
	var full exhaustLogLimiter
	for i := range exhaustLogMaxKeys {
		name := string(rune(0x4e00 + i))
		full.allow(name, now, 1, arm)
		full.allow(name, now, 2, arm)
	}
	if ok, held := full.allow("late", now, 1, arm); !ok || held.count != 0 {
		t.Errorf("new event past a full bound = %v, %+v; want it logged untracked", ok, held)
	}
	if ok, _ := full.allow("late", now, 2, arm); !ok {
		t.Error("an untracked event must not be throttled by state it does not have")
	}
	full.mu.Lock()
	n = len(full.events)
	full.mu.Unlock()
	if n != exhaustLogMaxKeys {
		t.Errorf("full limiter tracks %d events, want %d", n, exhaustLogMaxKeys)
	}
}

func TestJetStreamHandler_FutureStoreTimeWarnsOncePerBus(t *testing.T) {
	t.Parallel()
	key := makeTestKey(0x5a)
	b, _ := horizonTestBus(t, key)
	var logs lockedBuffer
	b.logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	tok := tokenMintedAt(t, key, time.Now(), "t-1")

	// In-skew and past store times: no warning.
	deliverWithStoreTime(b, tok, time.Now().Add(-time.Second))
	deliverWithStoreTime(b, tok, time.Now().Add(5*time.Second))
	if strings.Contains(logs.String(), "ahead of the consumer clock") {
		t.Fatalf("a store time inside the skew warned:\n%s", logs.String())
	}
	for range 3 {
		deliverWithStoreTime(b, tok, time.Now().Add(45*time.Second))
	}
	out := logs.String()
	if got := strings.Count(out, "ahead of the consumer clock"); got != 1 {
		t.Fatalf("3 future-store-time deliveries warned %d times, want exactly 1:\n%s", got, out)
	}
	if !strings.Contains(out, "level=WARN") {
		t.Errorf("warning not at WARN:\n%s", out)
	}
}
