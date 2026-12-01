package eventbus

// jetstream_heartbeat_test.go — #5553: a durable consumer whose handler
// legitimately runs longer than the consumer's AckWait used to be
// redelivered while still running. Each redelivery met the consumer
// idempotency lease and was deferred (a retry-later nak), so nothing was
// lost, but every one spent a delivery of MaxDeliver. The consumer now
// sends InProgress while a dispatch runs, which resets the broker's
// ack-wait timer.

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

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
// it (#5939) shows here whatever the heartbeat does.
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
// running handler although every timer fired on time (#5939).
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
// acceptance test of #5553 (a handler running well past AckWait succeeds):
// exactly one dispatch and one ack, no redelivery. The issue sketched
// AckWait 300ms with a 1s handler; this runs the same shape at AckWait 2s
// with a 5s handler, so a heartbeat (every 1s) delayed by a loaded -race CI
// runner still lands inside the ack wait, and a host that stalls the process
// for longer than that margin gets the scenario run again (#5939). Before
// the #5553 fix the broker redelivered this handler.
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

// TestRunUntilJudgeable pins when a slow-handler scenario runs again (#5939):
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
