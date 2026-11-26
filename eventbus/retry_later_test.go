package eventbus

// retry_later_test.go — the retry-later outcome (#5116): the sentinel's
// error shape, how a joined dispatch error is classified, and the
// JetStream nak-delay clamp. The transport behaviour (a JetStream
// redelivery instead of an ack, Debug instead of Error logging, LocalBus
// dropping the outcome) is pinned in jetstream_subscribe_test.go and
// eventbus_test.go.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestRetryLater_MatchesSentinelAndCarriesDelay(t *testing.T) {
	t.Parallel()
	err := RetryLater(3 * time.Second)
	if !errors.Is(err, ErrRetryLater) {
		t.Fatalf("errors.Is(RetryLater(3s), ErrRetryLater) = false")
	}
	var rl *RetryLaterError
	if !errors.As(err, &rl) || rl.Delay != 3*time.Second {
		t.Fatalf("errors.As RetryLaterError = %+v, want Delay 3s", rl)
	}
	if !strings.Contains(err.Error(), "3s") {
		t.Fatalf("Error() = %q, want the delay hint in it", err.Error())
	}
	var neg *RetryLaterError
	if !errors.As(RetryLater(-time.Second), &neg) || neg.Delay != 0 {
		t.Fatalf("negative delay kept as %+v, want 0 (unknown)", neg)
	}
	if got := RetryLater(0).Error(); got != ErrRetryLater.Error() {
		t.Fatalf("zero-delay Error() = %q, want %q", got, ErrRetryLater.Error())
	}
}

func TestRetryLaterDelay_WalksJoinedErrorsForTheLargestHint(t *testing.T) {
	t.Parallel()
	realErr := errors.New("db down")
	cases := []struct {
		name      string
		err       error
		wantDelay time.Duration
		wantOK    bool
		wantOnly  bool
	}{
		{"nil", nil, 0, false, false},
		{"plain error", realErr, 0, false, false},
		{"single", RetryLater(2 * time.Second), 2 * time.Second, true, true},
		{"wrapped", fmt.Errorf("wrap: %w", RetryLater(time.Second)), time.Second, true, true},
		{"join of retry-laters", errors.Join(RetryLater(time.Second), RetryLater(4*time.Second)), 4 * time.Second, true, true},
		{"mixed join", errors.Join(realErr, RetryLater(2*time.Second)), 2 * time.Second, true, false},
		{"bare sentinel", ErrRetryLater, 0, true, true},
	}
	for _, tc := range cases {
		d, ok := retryLaterDelay(tc.err)
		if d != tc.wantDelay || ok != tc.wantOK {
			t.Errorf("%s: retryLaterDelay = (%s, %v), want (%s, %v)", tc.name, d, ok, tc.wantDelay, tc.wantOK)
		}
		if got := onlyRetryLater(tc.err); got != tc.wantOnly {
			t.Errorf("%s: onlyRetryLater = %v, want %v", tc.name, got, tc.wantOnly)
		}
	}
}

func TestWithoutRetryLater_StripsOnlyRetryLaterLeaves(t *testing.T) {
	t.Parallel()
	realErr := errors.New("boom")
	if got := withoutRetryLater(RetryLater(time.Second)); got != nil {
		t.Fatalf("single retry-later kept: %v", got)
	}
	if got := withoutRetryLater(errors.Join(RetryLater(0), RetryLater(time.Second))); got != nil {
		t.Fatalf("join of retry-laters kept: %v", got)
	}
	got := withoutRetryLater(errors.Join(realErr, RetryLater(time.Second)))
	if !errors.Is(got, realErr) || errors.Is(got, ErrRetryLater) {
		t.Fatalf("mixed join: got %v; want the realErr error only", got)
	}
	plain := errors.Join(realErr)
	if got := withoutRetryLater(plain); !errors.Is(got, realErr) || got.Error() != plain.Error() {
		t.Fatalf("an error without retry-laters must be returned unchanged, got %v", got)
	}
}

func TestRetryLaterNakDelay_HonoursTheHintBetweenFloorAndCeiling(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		err  error
		want time.Duration
	}{
		{"short hint", RetryLater(10 * time.Second), 10 * time.Second},
		// #5419 follow-up: a hint longer than any AckWait is honoured in
		// one nak instead of being clamped to AckWait.
		{"default consumer lease", RetryLater(5 * time.Minute), 5 * time.Minute},
		{"hint below the floor", RetryLater(100 * time.Millisecond), jsNakDelay},
		{"unknown hint", RetryLater(0), jsRetryLaterFallbackDelay},
		{"absurd hint", RetryLater(100 * 365 * 24 * time.Hour), jsRetryLaterMaxDelay},
		{"mixed join takes the largest hint", errors.Join(errors.New("x"), RetryLater(7*time.Second)), 7 * time.Second},
		{"largest of several hints", errors.Join(RetryLater(2*time.Second), RetryLater(40*time.Second)), 40 * time.Second},
	}
	for _, tc := range cases {
		if got := retryLaterNakDelay(tc.err); got != tc.want {
			t.Errorf("%s: retryLaterNakDelay = %s, want %s", tc.name, got, tc.want)
		}
	}
}

// TestRetryLaterNaks_FitInsideMaxDeliverForAnyLease: waiting out another
// holder's in-flight lease must cost a small, fixed number of deliveries,
// independent of the lease length (and, since the delay no longer depends
// on it, of AckWait). Before the #5419 follow-up a 5m lease cost
// 5m/AckWait naks: 300 at AckWait=1s against a MaxDeliver of 100.
func TestRetryLaterNaks_FitInsideMaxDeliverForAnyLease(t *testing.T) {
	t.Parallel()
	for _, lease := range []time.Duration{2 * time.Second, 5 * time.Minute, time.Hour, 24 * time.Hour} {
		naks := 0
		for elapsed := time.Duration(0); elapsed < lease; naks++ {
			elapsed += retryLaterNakDelay(RetryLater(lease - elapsed))
		}
		if naks*4 > DefaultJetStreamMaxDeliver {
			t.Errorf("lease %s: waiting it out costs %d retry-later naks; the default budget %d leaves too little headroom", lease, naks, DefaultJetStreamMaxDeliver)
		}
		if lease <= jsRetryLaterMaxDelay && naks != 1 {
			t.Errorf("lease %s: %d naks, want 1 (the remaining lease in one nak)", lease, naks)
		}
	}
}

// lockedBuffer is a goroutine-safe log sink: NATS callbacks log from the
// subscription goroutine while the test reads.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// TestNATSBus_JetStream_RetryLaterRedeliversWithoutErrorLog is the
// transport half of #5116: a handler that answers RetryLater is NOT
// acked as done — the durable consumer naks it with a delay and the
// message comes back — and the deferral is not reported as a handler
// failure at Error level.
func TestNATSBus_JetStream_RetryLaterRedeliversWithoutErrorLog(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()

	var logs lockedBuffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	registry := NewLocalRegistry()
	registry.Register("user.registered", func() DomainEvent { return natsRoundTripEvent{} })
	bus, err := NewNATS(logger, NATSConfig{
		URL:        url,
		QueueGroup: "svc",
		JetStream:  &JetStreamConfig{Stream: "retry_later", Subjects: []string{"user.registered"}},
	}, registry)
	if err != nil {
		t.Fatalf("NewNATS (jetstream): %v", err)
	}
	defer func() { _ = bus.Close() }()

	var calls atomic.Int32
	done := make(chan struct{})
	bus.Subscribe("user.registered", func(_ context.Context, _ DomainEvent) error {
		if calls.Add(1) == 1 {
			return RetryLater(200 * time.Millisecond)
		}
		close(done)
		return nil
	})
	if err := bus.PublishRaw(context.Background(), "user.registered", []byte(`{"user_id":"rl","email":"r@l.c"}`), nil); err != nil {
		t.Fatalf("PublishRaw: %v", err)
	}

	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatalf("retry-later delivery was not redelivered within 15s (calls=%d) — acked as done?", calls.Load())
	}
	out := logs.String()
	if strings.Contains(out, "NATS handler failed") || strings.Contains(out, "dispatch had failures") {
		t.Fatalf("a retry-later outcome was logged as a handler failure:\n%s", out)
	}
	if !strings.Contains(out, "retry later") {
		t.Fatalf("the deferral left no Debug trace in the logs:\n%s", out)
	}
}
