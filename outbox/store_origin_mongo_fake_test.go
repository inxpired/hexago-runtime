package outbox_test

// store_origin_mongo_fake_test.go — origin scoping (#5734) on the MongoDB
// store: the exact filter and update shapes the store sends through the
// driver-free seam (the generated outboxMongoColl passes the filter map
// through unchanged, so these shapes ARE what a real server evaluates), the
// stamp-at-insert-only rule, and an unscoped store sending no origin term.

import (
	"context"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/outbox"
)

// recordingMongoOps wraps a mongoFake and records every filter and update
// the store hands the seam.
type recordingMongoOps struct {
	*mongoFake
	mu2     sync.Mutex
	filters []map[string]any
	updates []map[string]any
}

func (r *recordingMongoOps) note(filter, update map[string]any) {
	r.mu2.Lock()
	defer r.mu2.Unlock()
	r.filters = append(r.filters, filter)
	r.updates = append(r.updates, update)
}

func (r *recordingMongoOps) UpdateOne(ctx context.Context, filter, update map[string]any, upsert bool) error {
	r.note(filter, update)
	return r.mongoFake.UpdateOne(ctx, filter, update, upsert)
}

func (r *recordingMongoOps) FindOneAndUpdate(ctx context.Context, filter, update map[string]any, out *outbox.MongoRecordDoc) (bool, error) {
	r.note(filter, update)
	return r.mongoFake.FindOneAndUpdate(ctx, filter, update, out)
}

func (r *recordingMongoOps) CountDocuments(ctx context.Context, filter map[string]any) (int64, error) {
	r.note(filter, nil)
	return r.mongoFake.CountDocuments(ctx, filter)
}

// TestMongoStore_OriginFilterAndStampShapes pins the wire shapes: the claim
// and parked-count filters carry origin $in [id, "", nil] (nil is what
// matches a document with NO origin field, i.e. every pre-origin document),
// the enqueue stamps origin via $setOnInsert only, and an unscoped store sends
// no origin key anywhere.
func TestMongoStore_OriginFilterAndStampShapes(t *testing.T) {
	ctx := context.Background()
	rec := &recordingMongoOps{mongoFake: newMongoFake()}
	scoped := outbox.NewMongoStore(rec, outbox.WithStoreOrigin("svc-a"), outbox.WithStoreParkAfter(3))

	if err := scoped.Enqueue(ctx, outbox.Record{ID: "r1", Subject: "e", CreatedAt: time.Now(), Origin: "forged"}); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	upd := rec.updates[0]
	if got := upd["$setOnInsert"].(map[string]any)["origin"]; got != "svc-a" {
		t.Fatalf("$setOnInsert origin = %v, want svc-a (rec.Origin is output only)", got)
	}
	if _, inSet := upd["$set"].(map[string]any)["origin"]; inSet {
		t.Fatal("origin is in $set: a re-enqueue would overwrite the first writer's origin")
	}

	if _, err := scoped.Claim(ctx, 1); err != nil {
		t.Fatalf("Claim: %v", err)
	}
	want := map[string]any{"$in": []any{"svc-a", "", nil}}
	if got := rec.filters[1]["origin"]; !reflect.DeepEqual(got, want) {
		t.Fatalf("claim origin term = %#v, want %#v", got, want)
	}
	if _, err := scoped.ParkedCount(ctx); err != nil {
		t.Fatalf("ParkedCount: %v", err)
	}
	if got := rec.filters[len(rec.filters)-1]["origin"]; !reflect.DeepEqual(got, want) {
		t.Fatalf("parked-count origin term = %#v, want %#v", got, want)
	}

	// An unscoped store sends no origin key at all.
	rec2 := &recordingMongoOps{mongoFake: newMongoFake()}
	unscoped := outbox.NewMongoStore(rec2, outbox.WithStoreParkAfter(3))
	if err := unscoped.Enqueue(ctx, outbox.Record{ID: "r2", Subject: "e", CreatedAt: time.Now()}); err != nil {
		t.Fatalf("unscoped Enqueue: %v", err)
	}
	if _, err := unscoped.Claim(ctx, 1); err != nil {
		t.Fatalf("unscoped Claim: %v", err)
	}
	if _, err := unscoped.ParkedCount(ctx); err != nil {
		t.Fatalf("unscoped ParkedCount: %v", err)
	}
	for i, f := range rec2.filters {
		if _, ok := f["origin"]; ok {
			t.Fatalf("unscoped operation %d sent an origin term: %v", i, f)
		}
	}
	if soi, ok := rec2.updates[0]["$setOnInsert"].(map[string]any); !ok || len(soi) != 1 {
		t.Fatalf("unscoped $setOnInsert = %v, want only the initial lease (documents byte-identical to a pre-origin runtime)", rec2.updates[0]["$setOnInsert"])
	}
}

// TestMongoStore_OriginStampedOnceAtInsert pins set-once: a re-enqueue of the
// same id through another origin's store (or an unscoped one) replaces the
// record but never the first writer's origin.
func TestMongoStore_OriginStampedOnceAtInsert(t *testing.T) {
	ctx := context.Background()
	f := newMongoFake()
	a := outbox.NewMongoStore(f, outbox.WithStoreOrigin("svc-a"))
	b := outbox.NewMongoStore(f, outbox.WithStoreOrigin("svc-b"))
	if err := a.Enqueue(ctx, outbox.Record{ID: "r1", Subject: "e", CreatedAt: time.Now()}); err != nil {
		t.Fatalf("A Enqueue: %v", err)
	}
	if err := b.Enqueue(ctx, outbox.Record{ID: "r1", Subject: "e2", CreatedAt: time.Now()}); err != nil {
		t.Fatalf("B re-Enqueue: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if d := f.docs["r1"]; d.Origin != "svc-a" || d.Subject != "e2" {
		t.Fatalf("document = origin %q subject %q, want origin svc-a (first insert) and subject e2 (last write)", d.Origin, d.Subject)
	}
}
