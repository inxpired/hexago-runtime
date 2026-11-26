package outbox_test

import (
	"context"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/outbox"
)

// store_unpark_lease_b19_test.go — B19 review R1: Unpark must never revive a
// row that holds a LIVE lease, whatever park threshold the Unpark-ing store
// was built with. Two stores on one table model a relay (no park threshold)
// that leased the row and an operator tool (park threshold 1) that unparks
// it: before the lease predicate the second store cleared the first one's
// lease, so a second relay claimed the same row and published it twice.

// leaseSharingPair returns two stores over the SAME table: claimer (parking
// disabled, serves any attempts) and unparker (parkAfter 1).
type leaseSharingPair func(t *testing.T) (claimer, unparker outbox.Store)

func TestUnpark_NeverRevivesALiveLease(t *testing.T) {
	ctx := context.Background()
	pairs := map[string]leaseSharingPair{
		"sqlite": func(t *testing.T) (outbox.Store, outbox.Store) {
			db := newFakeSQLite().openDB(t)
			a := outbox.NewSQLiteStore(db)
			return a, outbox.NewSQLiteStore(db, outbox.WithStoreParkAfter(1))
		},
		"mysql": func(t *testing.T) (outbox.Store, outbox.Store) {
			db := newMyFakeDB().openDB(t)
			a := outbox.NewMySQLStore(db)
			return a, outbox.NewMySQLStore(db, outbox.WithStoreParkAfter(1))
		},
		"postgres": func(t *testing.T) (outbox.Store, outbox.Store) {
			f := newPgFake()
			a := outbox.NewPostgresStore(f.exec, f.query)
			return a, outbox.NewPostgresStore(f.exec, f.query, outbox.WithStoreParkAfter(1))
		},
		"mongo": func(t *testing.T) (outbox.Store, outbox.Store) {
			f := newMongoFake()
			return outbox.NewMongoStore(f), outbox.NewMongoStore(f, outbox.WithStoreParkAfter(1))
		},
		"mongo-batched": func(t *testing.T) (outbox.Store, outbox.Store) {
			f := newMongoBatchFake()
			return outbox.NewMongoStore(f), outbox.NewMongoStore(f, outbox.WithStoreParkAfter(1))
		},
	}
	for name, mk := range pairs {
		t.Run(name, func(t *testing.T) {
			a, u := mk(t)
			if err := a.Enqueue(ctx, outbox.Record{ID: "x", Subject: "s", Attempts: 3, CreatedAt: time.Now()}); err != nil {
				t.Fatalf("Enqueue: %v", err)
			}
			got, err := a.Claim(ctx, 1)
			if err != nil || len(got) != 1 {
				t.Fatalf("Claim = (%v, %v), want the row leased", got, err)
			}
			if err := u.(outbox.Unparker).Unpark(ctx, []string{"x"}); err != nil {
				t.Fatalf("Unpark: %v", err)
			}
			if again, err := a.Claim(ctx, 1); err != nil || len(again) != 0 {
				t.Fatalf("Claim after Unpark of a LIVE lease = (%v, %v), want nothing: Unpark revived a leased row", again, err)
			}
			// The holder still owns it: its lease token still delivers.
			if err := a.MarkDelivered(ctx, got[0].LeaseToken, []string{"x"}); err != nil {
				t.Fatalf("MarkDelivered: %v", err)
			}
		})
	}
}
