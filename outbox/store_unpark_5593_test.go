package outbox_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/outbox"
	"github.com/inxpired/hexago-runtime/outbox/outboxtest"
	"github.com/inxpired/hexago-runtime/txmanager"
)

// opsWithoutCounter hides CountDocuments: the shape of a project's
// pre-#5593 MongoCollectionOps implementation.
type opsWithoutCounter struct{ outbox.MongoCollectionOps }

// TestMongoStore_ParkedCountUnsupportedWithoutCounterSeam: a project whose
// ops value predates the optional MongoCollectionCounter keeps compiling;
// ParkedCount says it cannot count, Unpark (UpdateMany only) still works,
// and the relay reports the count as unsupported rather than 0.
func TestMongoStore_ParkedCountUnsupportedWithoutCounterSeam(t *testing.T) {
	ctx := context.Background()
	f := newMongoFake()
	s := outbox.NewMongoStore(opsWithoutCounter{f}, outbox.WithStoreParkAfter(1))

	if _, err := s.ParkedCount(ctx); !errors.Is(err, outbox.ErrParkedCountUnsupported) {
		t.Fatalf("ParkedCount err = %v, want ErrParkedCountUnsupported", err)
	}
	if err := s.Enqueue(ctx, outbox.Record{ID: "m-1", Subject: "s"}); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	got, err := s.Claim(ctx, 1)
	if err != nil || len(got) != 1 {
		t.Fatalf("Claim = (%v, %v)", got, err)
	}
	if err := s.Requeue(ctx, got[0].LeaseToken, []string{"m-1"}, 0); err != nil {
		t.Fatalf("Requeue: %v", err)
	}
	if again, _ := s.Claim(ctx, 1); len(again) != 0 {
		t.Fatal("record not parked at attempts == parkAfter")
	}
	if err := s.Unpark(ctx, []string{"m-1"}); err != nil {
		t.Fatalf("Unpark: %v", err)
	}
	if again, err := s.Claim(ctx, 1); err != nil || len(again) != 1 {
		t.Fatalf("Claim after Unpark = (%v, %v), want the record", again, err)
	}

	r := outbox.NewRelay(s, nil)
	if h := r.Health(ctx); h.ParkedSupported {
		t.Fatalf("Health = %+v, want ParkedSupported false for an ops value that cannot count", h)
	}
	if err := r.HealthCheck().Probe(ctx); err != nil {
		t.Fatalf("HealthCheck.Probe = %v, want nil when the count is unsupported", err)
	}
}

// TestOutboxtest_ParkingTeethSkipCountsForAStoreThatCannotCount (B19 R1):
// MongoCollectionCounter is optional, so the exported contract must not FAIL
// a MongoStore whose ops value cannot count — the count assertions are
// skipped while Unpark is still driven through Claim.
func TestOutboxtest_ParkingTeethSkipCountsForAStoreThatCannotCount(t *testing.T) {
	h := &mongoFakeHarness{fakes: map[outbox.Store]*mongoFake{}}
	outboxtest.Run(t, outboxtest.Harness{
		NewStore: func(t *testing.T, ttl time.Duration) outbox.Store { return h.newStore(t, ttl) },
		WithTx: func(ctx context.Context, s outbox.Store, fn func(ctx context.Context) error) error {
			h.mu.Lock()
			f := h.fakes[s]
			h.mu.Unlock()
			return txmanager.NewMongoTxManager(f.runner).WithTransaction(ctx, fn)
		},
		NewParkingStore: func(t *testing.T, ttl time.Duration, parkAfter int) outbox.Store {
			return outbox.NewMongoStore(opsWithoutCounter{newMongoFake()},
				outbox.WithStoreLeaseTTL(ttl), outbox.WithStoreParkAfter(parkAfter))
		},
	})
}
