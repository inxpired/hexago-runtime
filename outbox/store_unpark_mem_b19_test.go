package outbox

import (
	"context"
	"testing"
	"time"
)

// TestMemStore_UnparkLeavesALiveLeaseAlone (B19 R1): a parked row that holds
// a live lease is not revived by Unpark; once the lease lapses it is.
func TestMemStore_UnparkLeavesALiveLeaseAlone(t *testing.T) {
	ctx := context.Background()
	s := NewMemStore(WithParkAfter(1))
	now := time.Now()
	s.now = func() time.Time { return now }
	if err := s.Enqueue(ctx, Record{ID: "x", Subject: "s", Attempts: 3}); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	row := s.byID["x"]
	row.leaseToken, row.leasedUntil = "held", now.Add(time.Hour)

	if err := s.Unpark(ctx, []string{"x"}); err != nil {
		t.Fatalf("Unpark: %v", err)
	}
	if row.rec.Attempts != 3 || row.leaseToken != "held" {
		t.Fatalf("Unpark touched a live lease: attempts=%d token=%q", row.rec.Attempts, row.leaseToken)
	}

	now = now.Add(2 * time.Hour) // the lease lapses
	if err := s.Unpark(ctx, []string{"x"}); err != nil {
		t.Fatalf("Unpark: %v", err)
	}
	if row.rec.Attempts != 0 || row.leaseToken != "" {
		t.Fatalf("Unpark after the lease lapsed left attempts=%d token=%q", row.rec.Attempts, row.leaseToken)
	}
}
