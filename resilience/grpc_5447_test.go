package resilience

// Regression test for issue #5447: spawnContextWatcher stored the
// context.AfterFunc stop func into a plain field AFTER registering the
// callback. On an already-cancelled ctx the callback fires immediately in
// its own goroutine and reaches recordOnce, which read that field
// concurrently with the store: a data race (CI runs -race).

import (
	"context"
	"testing"
	"time"
)

func TestObservedClientStream_PreCancelledCtx_NoStopWatchRace_5447(t *testing.T) {
	for range 500 {
		b := newBreaker(t, 5)
		ctx, cancel := context.WithCancel(context.Background())
		cancel() // already cancelled: AfterFunc fires right away

		ocs := &observedClientStream{
			ClientStream: noopClientStream{},
			breaker:      b,
			ctx:          ctx,
			done:         make(chan struct{}),
		}
		ocs.spawnContextWatcher()

		select {
		case <-ocs.done:
		case <-time.After(2 * time.Second):
			t.Fatal("pre-cancelled ctx never recorded the stream (probe-slot release lost)")
		}
		if !ocs.recorded.Load() {
			t.Fatal("done closed but recorded not set")
		}
	}
}
