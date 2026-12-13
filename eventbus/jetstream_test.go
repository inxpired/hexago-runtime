package eventbus

// jetstream_test.go — the PubAck-gated raw-publish contract of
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
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/intersvcauth"
	natstest "github.com/nats-io/nats-server/v2/test"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// jetstream_test.go, item 2 and the tenant follow-up:
//
//   - the "delivery attempts exhausted" Error log is rate-limited per
//     event, so a principal that can publish to a consumer inbox and forge
//     NumDelivered cannot turn the log into a flood (log noise only: the
//     nak goes to the forger's own reply subject);
//   - a store time ahead of the consumer clock by more than the skew,
//     judged at consume time instead, is reported once per bus with a Warn.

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

// jetstream_test.go: a durable consumer whose handler
// legitimately runs longer than the consumer's AckWait used to be
// redelivered while still running. Each redelivery met the consumer
// idempotency lease and was deferred (a retry-later nak), so nothing was
// lost, but every one spent a delivery of MaxDeliver. The consumer now
// sends InProgress while a dispatch runs, which resets the broker's
// ack-wait timer.

// slowHandlerBus is a JetStream subscriber bus with a short AckWait and the
// given HandlerTimeout (0 = the default).
func slowHandlerBus(t *testing.T, url, stream string, ackWait, handlerTimeout time.Duration) *NATSBus {
	t.Helper()
	registry := NewLocalRegistry()
	registry.Register("user.registered", func() DomainEvent { return natsRoundTripEvent{} })
	bus, err := NewNATS(newSilentLogger(), NATSConfig{
		URL:            url,
		QueueGroup:     "svc",
		HandlerTimeout: handlerTimeout,
		JetStream: &JetStreamConfig{
			Stream:   stream,
			Subjects: []string{"user.registered"},
			AckWait:  ackWait,
		},
	}, registry)
	if err != nil {
		t.Fatalf("NewNATS (jetstream): %v", err)
	}
	t.Cleanup(func() { _ = bus.Close() })
	return bus
}

// consumerInfo reads the durable's server-side state through an
// independent connection.
func consumerInfo(t *testing.T, url, stream, durable string) *jetstream.ConsumerInfo {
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
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cons, err := js.Consumer(ctx, stream, durable)
	if err != nil {
		t.Fatalf("consumer %q: %v", durable, err)
	}
	info, err := cons.Info(ctx)
	if err != nil {
		t.Fatalf("consumer info: %v", err)
	}
	return info
}

// slowRun is what one slow-handler scenario observed.
type slowRun struct {
	// calls is how many times the handler ran.
	calls int32
	// info is the durable's server-side state after it settled.
	info *jetstream.ConsumerInfo
	// stall is the longest time this process was seen not running its
	// timers on schedule while the scenario ran.
	stall time.Duration
}

// onceAndAcked reports whether the handler ran once, on one delivery that was
// acked.
func (r slowRun) onceAndAcked() bool {
	return r.calls == 1 && r.info.Delivered.Consumer == 1 &&
		r.info.NumAckPending == 0 && r.info.AckFloor.Consumer == 1
}

// watchStalls measures how late this process's timers fire until the returned
// stop is called, which reports the worst disturbance (tickDisturbance). The broker, the consumer
// and its heartbeat all run in this process, so a host that stops scheduling
// it shows here whatever the heartbeat does.
func watchStalls() (stop func() time.Duration) {
	const tick = 20 * time.Millisecond
	done := make(chan struct{})
	worst := make(chan time.Duration, 1)
	go func() {
		var longest time.Duration
		last := time.Now()
		for {
			select {
			case <-done:
				worst <- longest
				return
			case <-time.After(tick):
			}
			now := time.Now()
			if late := tickDisturbance(last, now, tick); late > longest {
				longest = late
			}
			last = now
		}
	}()
	return func() time.Duration {
		close(done)
		return <-worst
	}
}

// tickDisturbance is how far one tick was off: how late the timer fired, or how
// far the wall clock stepped away from the monotonic one in between, whichever is
// larger. The broker judges AckWait on the wall clock, so a step redelivers a
// running handler although every timer fired on time.
func tickDisturbance(last, now time.Time, tick time.Duration) time.Duration {
	elapsed := now.Sub(last)                // monotonic
	wall := now.Round(0).Sub(last.Round(0)) // Round(0) drops the monotonic reading
	return max(elapsed-tick, (wall - elapsed).Abs())
}

// TestTickDisturbance pins both sources of a disturbed tick.
func TestTickDisturbance(t *testing.T) {
	t.Parallel()
	const tick = 20 * time.Millisecond
	base := time.Now()
	if got := tickDisturbance(base, base.Add(tick+time.Second), tick); got != time.Second {
		t.Errorf("a timer one second late: got %v, want 1s", got)
	}
	// Times without a monotonic reading cannot show a step; the real values keep
	// both readings, and Add moves them together.
	if got := tickDisturbance(base, base.Add(tick), tick); got != 0 {
		t.Errorf("a tick on time: got %v, want 0", got)
	}
}

// runUntilJudgeable runs a scenario until its outcome says something about
// the code: it passed, or it failed although the process never stalled for
// tolerated or more. A failure during a longer stall proves nothing (the
// heartbeat could not have been sent in time), so the scenario runs again, at
// most attempts times; the last result is returned whatever it is, so a run
// that never passes still fails the test.
func runUntilJudgeable(t *testing.T, attempts int, tolerated time.Duration, run func(attempt int) slowRun) slowRun {
	t.Helper()
	for attempt := 1; ; attempt++ {
		r := run(attempt)
		if r.onceAndAcked() || r.stall < tolerated || attempt >= attempts {
			return r
		}
		t.Logf("attempt %d: handler ran %d times while the process stalled for %v (tolerated %v), running again",
			attempt, r.calls, r.stall, tolerated)
	}
}

// runSlowHandler runs [runSlowHandlerOnce], again when the host stalled the
// process for long enough to delay a heartbeat past the ack wait. Beats are
// ackWait/2 apart, so one arrives in time unless it is late by about
// ackWait/2; a stall of half that margin is already counted.
func runSlowHandler(t *testing.T, stream string, ackWait, handlerTimeout, run time.Duration) slowRun {
	t.Helper()
	return runUntilJudgeable(t, 3, ackWait/4, func(attempt int) slowRun {
		return runSlowHandlerOnce(t, fmt.Sprintf("%s_%d", stream, attempt), ackWait, handlerTimeout, run)
	})
}

// runSlowHandlerOnce publishes one message to a bus whose handler sleeps
// for run, waits for it to finish and settle, and returns what happened.
func runSlowHandlerOnce(t *testing.T, stream string, ackWait, handlerTimeout, run time.Duration) slowRun {
	t.Helper()
	url, shutdown := startTestNATSJetStream(t)
	t.Cleanup(shutdown)
	bus := slowHandlerBus(t, url, stream, ackWait, handlerTimeout)

	var calls atomic.Int32
	finished := make(chan struct{}, 8)
	bus.Subscribe("user.registered", func(ctx context.Context, _ DomainEvent) error {
		calls.Add(1)
		select {
		case <-time.After(run):
		case <-ctx.Done():
			return ctx.Err()
		}
		finished <- struct{}{}
		return nil
	})
	stopWatch := sync.OnceValue(watchStalls())
	t.Cleanup(func() { stopWatch() })
	if err := bus.PublishRaw(context.Background(), "user.registered", []byte(`{"user_id":"slow","email":"s@x.y"}`), nil); err != nil {
		t.Fatalf("PublishRaw: %v", err)
	}
	select {
	case <-finished:
	case <-time.After(30 * time.Second):
		t.Fatalf("slow handler never finished (calls=%d)", calls.Load())
	}
	// Leave the broker several AckWaits to (wrongly) redeliver.
	time.Sleep(3 * ackWait)
	info := consumerInfo(t, url, stream, jsDurableName("svc", "user.registered"))
	return slowRun{calls: calls.Load(), info: info, stall: stopWatch()}
}

// TestNATSBus_JetStream_SlowHandlerIsNotRedeliveredMidFlight is the
// acceptance test for slow handlers (a handler running well past AckWait succeeds):
// exactly one dispatch and one ack, no redelivery. The issue sketched
// AckWait 300ms with a 1s handler; this runs the same shape at AckWait 2s
// with a 5s handler, so a heartbeat (every 1s) delayed by a loaded -race CI
// runner still lands inside the ack wait, and a host that stalls the process
// for longer than that margin gets the scenario run again. Before
// the fix the broker redelivered this handler.
func TestNATSBus_JetStream_SlowHandlerIsNotRedeliveredMidFlight(t *testing.T) {
	r := runSlowHandler(t, "heartbeat_slow", 2*time.Second, 0, 5*time.Second)
	calls, info := r.calls, r.info
	if calls != 1 {
		t.Errorf("handler ran %d times, want 1: the broker redelivered a still-running handler (process stalled %v)", calls, r.stall)
	}
	if info.Delivered.Consumer != 1 {
		t.Errorf("consumer delivered %d times, want exactly one delivery", info.Delivered.Consumer)
	}
	if info.NumAckPending != 0 || info.AckFloor.Consumer != 1 {
		t.Errorf("ack pending %d, ack floor %d: the one delivery was not acked", info.NumAckPending, info.AckFloor.Consumer)
	}
}

// TestNATSBus_JetStream_HandlerTimeoutAboveAckWaitIsSafe: a HandlerTimeout
// above AckWait no longer lets the broker redeliver a running handler, so
// a handler that runs past AckWait (within its own budget) is dispatched
// once.
func TestNATSBus_JetStream_HandlerTimeoutAboveAckWaitIsSafe(t *testing.T) {
	r := runSlowHandler(t, "heartbeat_budget", 2*time.Second, time.Minute, 4400*time.Millisecond)
	if r.calls != 1 || r.info.Delivered.Consumer != 1 {
		t.Errorf("handler ran %d times (%d deliveries), want once (process stalled %v)", r.calls, r.info.Delivered.Consumer, r.stall)
	}
}

// TestRunUntilJudgeable pins when a slow-handler scenario runs again:
// only after a failure during a stall, never on a failure alone, and never
// past the attempt limit, so a broken heartbeat still fails.
func TestRunUntilJudgeable(t *testing.T) {
	t.Parallel()
	const tolerated = 500 * time.Millisecond
	info := func(deliveries uint64) *jetstream.ConsumerInfo {
		return &jetstream.ConsumerInfo{
			Delivered: jetstream.SequenceInfo{Consumer: deliveries},
			AckFloor:  jetstream.SequenceInfo{Consumer: deliveries},
		}
	}
	passed := slowRun{calls: 1, info: info(1)}
	redelivered := slowRun{calls: 2, info: info(2)}
	stalled := slowRun{calls: 2, info: info(2), stall: tolerated}
	for _, tc := range []struct {
		name     string
		runs     []slowRun
		wantRuns int
		wantPass bool
	}{
		{"a pass is final", []slowRun{passed}, 1, true},
		{"a failure without a stall is final", []slowRun{redelivered, passed}, 1, false},
		{"a failure during a stall runs again", []slowRun{stalled, passed}, 2, true},
		{"then fails without a stall", []slowRun{stalled, redelivered, passed}, 2, false},
		{"stalling every time still fails", []slowRun{stalled, stalled, stalled, passed}, 3, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runs := 0
			got := runUntilJudgeable(t, 3, tolerated, func(attempt int) slowRun {
				runs++
				return tc.runs[attempt-1]
			})
			if runs != tc.wantRuns || got.onceAndAcked() != tc.wantPass {
				t.Fatalf("ran %d times, passed %v; want %d, %v", runs, got.onceAndAcked(), tc.wantRuns, tc.wantPass)
			}
		})
	}
}

// TestJSHeartbeat_StopsAtTheHandlerTimeout: the heartbeat never outlives
// the handler budget — a handler that ignores its cancelled ctx stops
// being kept alive, so the broker can redeliver it — and with no budget it
// beats until stop(), after which no InProgress follows.
func TestJSHeartbeat_StopsAtTheHandlerTimeout(t *testing.T) {
	t.Parallel()
	const interval, budget = 20 * time.Millisecond, 200 * time.Millisecond
	logger := newSilentLogger()

	// Budgeted: the beats stop by themselves once the budget has passed.
	var beats atomic.Int32
	stop := startJSHeartbeat(func() error { beats.Add(1); return nil }, 2*interval, budget, logger, "e")
	defer stop()
	time.Sleep(budget + 300*time.Millisecond)
	settled := beats.Load()
	time.Sleep(200 * time.Millisecond)
	if beats.Load() != settled {
		t.Fatalf("heartbeat kept beating past its budget (%d, then %d)", settled, beats.Load())
	}
	// A timer never fires early, so the budget admits at most
	// budget/interval beats.
	if max := int32(budget / interval); settled > max {
		t.Fatalf("heartbeat sent %d InProgress within a %s budget at a %s interval; want at most %d", settled, budget, interval, max)
	}

	// Unbounded (HandlerTimeout disabled): beats past any budget, until
	// stop() — and none after it returns.
	var free atomic.Int32
	stopFree := startJSHeartbeat(func() error { free.Add(1); return nil }, 2*interval, 0, logger, "e")
	deadline := time.Now().Add(10 * time.Second)
	for free.Load() <= int32(budget/interval) {
		if time.Now().After(deadline) {
			stopFree()
			t.Fatalf("unbounded heartbeat sent only %d InProgress in 10s", free.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}
	stopFree()
	n := free.Load()
	time.Sleep(100 * time.Millisecond)
	if free.Load() != n {
		t.Fatal("heartbeat beat after stop() returned")
	}

	// No usable AckWait: no heartbeat, and stop() is still safe.
	var none atomic.Int32
	startJSHeartbeat(func() error { none.Add(1); return nil }, 0, time.Second, logger, "e")()
	if none.Load() != 0 {
		t.Fatal("heartbeat ran without an AckWait")
	}
}

// jetstream_test.go: a durable consumer no longer
// redelivers a failing message forever. MaxDeliver defaults to a finite
// budget, transient naks back off per delivery so the budget covers a
// real outage, and the attempt that exhausts it is logged at Error with
// the stream sequence.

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

// jetstream_test.go — stream provisioning across replicas and
// binaries, against a real JetStream-enabled embedded NATS server:
//
//   - Two binaries (or an old and a new replica during a rolling deploy)
//     that provision the same stream with DIFFERENT subject lists must
//     not strip each other's subjects: provisioning unions the existing
//     stream's subjects with the local ones.
//   - A bus whose cached "stream is ready" flag has gone stale — the stream
//     was deleted, or another replica stripped one of this bus's subjects —
//     re-provisions on the next publish instead of failing until restart.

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

// jetstream_test.go: provisioning unions the existing
// stream's subjects with the bus's own. The union de-duplicated
// exact strings only, so a stream an operator widened by hand to a
// wildcard covering the bus's subjects (`nats stream edit --subjects
// "orders.>"`) got ["orders.>", "orders.placed"] on the next boot, which
// nats-server rejects as overlapping: the boot failed.

func TestSubjectCovers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		pattern, subject string
		want             bool
	}{
		{"orders.placed", "orders.placed", true},
		{"orders.placed", "orders.shipped", false},
		{"orders.>", "orders.placed", true},
		{"orders.>", "orders.placed.v2", true},
		{"orders.>", "orders", false}, // > needs at least one token
		{"orders.*", "orders.placed", true},
		{"orders.*", "orders.placed.v2", false},
		{"orders.*", "orders", false},
		{"*.placed", "orders.placed", true},
		{"*.placed", "orders.shipped", false},
		{">", "orders.placed", true},
		{">", "orders", true},
		{"*", "orders", true},
		{"*", "orders.placed", false},
		{"orders.*.v2", "orders.placed.v2", true},
		{"orders.*.v2", "orders.placed.v3", false},
		{"orders.placed", "orders.>", false}, // a literal never covers a wildcard
		{"orders.>", "orders.*", true},
		{"orders.*", "orders.>", false},
		{"orders.>", "orders.>", true},
		{"orders", "orders.placed", false},
		{"orders.placed.v2", "orders.placed", false},
	} {
		if got := subjectCovers(tc.pattern, tc.subject); got != tc.want {
			t.Errorf("subjectCovers(%q, %q) = %v, want %v", tc.pattern, tc.subject, got, tc.want)
		}
	}
}

func TestUnionSubjects_SkipsSubjectsAWildcardAlreadyCovers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		existing, local, want []string
	}{
		{[]string{"orders.>"}, []string{"orders.placed", "orders.shipped"}, []string{"orders.>"}},
		{[]string{"orders.*"}, []string{"orders.placed", "orders.placed.v2"}, []string{"orders.*", "orders.placed.v2"}},
		{[]string{"a.b"}, []string{"a.b", "c.d"}, []string{"a.b", "c.d"}},
		{nil, []string{"a.b"}, []string{"a.b"}},
		{[]string{">"}, []string{"a.b", "c"}, []string{">"}},
	} {
		if got := unionSubjects(tc.existing, tc.local); !slices.Equal(got, tc.want) {
			t.Errorf("unionSubjects(%v, %v) = %v, want %v", tc.existing, tc.local, got, tc.want)
		}
	}
}

// TestNewNATS_JetStream_OperatorWildcardCoversTheBusSubjects is the
// reproduction of the overlap bug: a stream pre-created with ["orders.>"], then a
// bus declaring ["orders.placed"]. The boot used to fail with
// `subject "orders.>" overlaps with "orders.placed"`.
func TestNewNATS_JetStream_OperatorWildcardCoversTheBusSubjects(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()

	admin := jsAdmin(t, url)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := admin.CreateStream(ctx, jetstream.StreamConfig{Name: "w", Subjects: []string{"orders.>"}}); err != nil {
		t.Fatalf("pre-create stream: %v", err)
	}

	bus, err := NewNATS(newSilentLogger(), NATSConfig{
		URL:       url,
		JetStream: &JetStreamConfig{Stream: "w", Subjects: []string{"orders.placed"}},
	}, NewLocalRegistry())
	if err != nil {
		t.Fatalf("NewNATS over an operator-widened stream: %v", err)
	}
	defer func() { _ = bus.Close() }()

	if info := streamInfo(t, url, "w"); !slices.Equal(info.Config.Subjects, []string{"orders.>"}) {
		t.Fatalf("stream subjects = %v, want the operator's [orders.>] kept as is", info.Config.Subjects)
	}
	if err := bus.PublishRaw(context.Background(), "orders.placed", []byte(`{}`), nil); err != nil {
		t.Fatalf("PublishRaw to a subject the wildcard captures: %v", err)
	}
	if info := streamInfo(t, url, "w"); info.State.Msgs != 1 {
		t.Fatalf("stream holds %d messages, want the one published", info.State.Msgs)
	}
}
