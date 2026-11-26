package idempotency

// run_sweep_test.go — #5549 part 2: StartSweep / StartSweepDefault launch
// a goroutine the caller cannot wait for, so a composition root cancelled
// its ctx and returned while a sweep could still be running.
// RunSweep / RunSweepDefault are the blocking forms: the caller runs them
// on its own goroutine and counts it in a WaitGroup, as the generated
// main.go does for the outbox relay's Run.

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestMemoryStore_RunSweep_SweepsUntilCancelledThenReturns(t *testing.T) {
	t.Parallel()
	s := NewMemoryStore()
	ctx, cancel := context.WithCancel(context.Background())
	if _, err := s.Mark(ctx, "short-lived", 10*time.Millisecond); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	wg.Go(func() { s.RunSweep(ctx, 20*time.Millisecond) })

	deadline := time.Now().Add(5 * time.Second)
	for s.Len() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("RunSweep never swept the expired entry (Len=%d)", s.Len())
		}
		time.Sleep(10 * time.Millisecond)
	}

	cancel()
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("RunSweep did not return after its ctx was cancelled")
	}
}

func TestMemoryStore_RunSweepDefault_ReturnsOnCancel(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		NewMemoryStore().RunSweepDefault(ctx)
		close(done)
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("RunSweepDefault did not return after its ctx was cancelled")
	}
}

func TestMemoryStore_RunSweep_NonPositiveIntervalReturnsAtOnce(t *testing.T) {
	t.Parallel()
	for _, interval := range []time.Duration{0, -time.Second} {
		done := make(chan struct{})
		go func() {
			NewMemoryStore().RunSweep(context.Background(), interval)
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("RunSweep(%s) blocked; a non-positive interval disables the sweep", interval)
		}
	}
}

// TestMemoryStore_StartSweep_StillSweeps: the fire-and-forget form keeps
// its contract (it now runs RunSweep on its own goroutine).
func TestMemoryStore_StartSweep_StillSweeps(t *testing.T) {
	t.Parallel()
	s := NewMemoryStore()
	ctx := t.Context()
	if _, err := s.Mark(ctx, "short-lived", 10*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	s.StartSweep(ctx, 20*time.Millisecond)
	deadline := time.Now().Add(5 * time.Second)
	for s.Len() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("StartSweep never swept the expired entry (Len=%d)", s.Len())
		}
		time.Sleep(10 * time.Millisecond)
	}
}
