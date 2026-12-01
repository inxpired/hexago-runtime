package outbox_test

// store_mongo_batch_5594_test.go — #5594: MongoStore.Claim
// used one FindOneAndUpdate round trip per record. When the ops value also
// implements the OPTIONAL outbox.MongoBatchOps, Claim leases the whole batch
// in two round trips (ClaimBatch + FindByLeaseToken) instead; an ops value
// without it keeps the per-record path, so an existing project's scaffolded
// main.go is untouched.

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/outbox"
	"github.com/inxpired/hexago-runtime/outbox/outboxtest"
	"github.com/inxpired/hexago-runtime/txmanager"
)

// mongoBatchFake is a mongoFake that also implements outbox.MongoBatchOps
// over the same document map.
type mongoBatchFake struct {
	*mongoFake

	mu2          sync.Mutex
	claimBatches int
	findByTokens int
	indexCalls   int

	failClaimBatch bool
	// stampThenFail makes ClaimBatch apply the lease to its documents and
	// THEN report an error (a driver blip after the server applied it).
	stampThenFail bool
	failFind      bool
	failIndex     bool
	// failFindOnce / emptyFindOnce make only the NEXT read-back fail, or
	// come back empty (a lagging secondary): B19 R1.
	failFindOnce  bool
	emptyFindOnce bool
}

func newMongoBatchFake() *mongoBatchFake { return &mongoBatchFake{mongoFake: newMongoFake()} }

var _ outbox.MongoBatchOps = (*mongoBatchFake)(nil)

func (f *mongoBatchFake) bump(c *int) {
	f.mu2.Lock()
	*c++
	f.mu2.Unlock()
}

// ClaimBatch stamps the lowest-_id claimable documents (at most limit) with
// update's lease and token — the semantics of the generated find-ids +
// UpdateMany, applied atomically under the table lock.
func (f *mongoBatchFake) ClaimBatch(_ context.Context, filter, update map[string]any, limit int) (int, error) {
	f.bump(&f.claimBatches)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.opCalls++
	if f.failClaimBatch {
		return 0, errMongoFakeInjected
	}
	if err := f.vetOrigin(filter, update); err != nil {
		return 0, err
	}
	lte, ok := filter["leased_until"].(map[string]any)
	if !ok {
		return 0, fmt.Errorf("fake mongo: unexpected ClaimBatch filter %v", filter)
	}
	maxLeased := lte["$lte"].(int64)
	parkBelow := -1
	if att, ok := filter["attempts"].(map[string]any); ok {
		parkBelow = att["$lt"].(int)
	}
	set := update["$set"].(map[string]any)
	if tok, _ := set["lease_token"].(string); tok == "" {
		return 0, fmt.Errorf("fake mongo: ClaimBatch must $set a lease_token, got %v", update)
	}
	var candidates []string
	for id, d := range f.docs {
		if d.LeasedUntil > maxLeased || (parkBelow >= 0 && d.Attempts >= parkBelow) {
			continue
		}
		if m, err := originFilterMatches(filter, d); err != nil {
			return 0, err
		} else if !m {
			continue // another binary's document
		}
		candidates = append(candidates, id)
	}
	sort.Strings(candidates)
	if len(candidates) > limit {
		candidates = candidates[:limit]
	}
	for _, id := range candidates {
		f.docs[id].LeasedUntil = set["leased_until"].(int64)
		f.docs[id].LeaseToken = set["lease_token"].(string)
	}
	if f.stampThenFail {
		return len(candidates), errMongoFakeInjected
	}
	return len(candidates), nil
}

func (f *mongoBatchFake) FindByLeaseToken(_ context.Context, token string) ([]outbox.MongoRecordDoc, error) {
	f.bump(&f.findByTokens)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.opCalls++
	if f.failFind || f.failFindOnce {
		f.failFindOnce = false
		return nil, errMongoFakeInjected
	}
	if f.emptyFindOnce {
		f.emptyFindOnce = false
		return nil, nil
	}
	var out []outbox.MongoRecordDoc
	for _, d := range f.docs {
		if d.LeaseToken == token {
			out = append(out, *d)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (f *mongoBatchFake) EnsureLeaseIndex(context.Context) error {
	f.bump(&f.indexCalls)
	if f.failIndex {
		return errMongoFakeInjected
	}
	return nil
}

// perRecordOps hides the batch methods: the shape of an existing project's
// scaffolded outboxMongoColl, which predates MongoBatchOps.
type perRecordOps struct{ outbox.MongoCollectionOps }

func seedMongo(t *testing.T, s *outbox.MongoStore, n int) {
	t.Helper()
	for i := range n {
		if err := s.Enqueue(context.Background(), outbox.Record{ID: fmt.Sprintf("b-%03d", i), Subject: "s"}); err != nil {
			t.Fatalf("Enqueue: %v", err)
		}
	}
}

// TestMongoStore_ClaimUsesBatchedPathWhenOpsImplementsIt: a 25-record claim
// is ONE ClaimBatch + ONE FindByLeaseToken, not 25 FindOneAndUpdate calls.
func TestMongoStore_ClaimUsesBatchedPathWhenOpsImplementsIt(t *testing.T) {
	f := newMongoBatchFake()
	s := outbox.NewMongoStore(f)
	seedMongo(t, s, 40)

	got, err := s.Claim(context.Background(), 25)
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}
	if len(got) != 25 {
		t.Fatalf("Claim returned %d records, want 25", len(got))
	}
	for i, r := range got {
		if want := fmt.Sprintf("b-%03d", i); r.ID != want {
			t.Fatalf("record %d = %s, want %s (ascending ID order)", i, r.ID, want)
		}
		if r.LeaseToken == "" || r.LeaseToken != got[0].LeaseToken {
			t.Fatalf("record %s lease token %q, want the batch's shared non-empty token", r.ID, r.LeaseToken)
		}
	}
	if f.claimBatches != 1 || f.findByTokens != 1 {
		t.Fatalf("round trips: ClaimBatch=%d FindByLeaseToken=%d, want 1 and 1", f.claimBatches, f.findByTokens)
	}
	if f.findOneAndUpdates != 0 {
		t.Fatalf("batched Claim still issued %d per-record FindOneAndUpdate calls", f.findOneAndUpdates)
	}
	// The rest stay claimable: the batch stamped exactly 25.
	rest, err := s.Claim(context.Background(), 100)
	if err != nil || len(rest) != 15 {
		t.Fatalf("second Claim = (%d, %v), want the remaining 15", len(rest), err)
	}
}

// TestMongoStore_ClaimKeepsPerRecordPathWithoutBatchOps: an ops value that
// does not implement MongoBatchOps behaves exactly as before.
func TestMongoStore_ClaimKeepsPerRecordPathWithoutBatchOps(t *testing.T) {
	f := newMongoFake()
	s := outbox.NewMongoStore(perRecordOps{f})
	seedMongo(t, s, 6)
	got, err := s.Claim(context.Background(), 4)
	if err != nil || len(got) != 4 {
		t.Fatalf("Claim = (%d, %v), want 4 records", len(got), err)
	}
	if f.findOneAndUpdates != 4 { // the loop stops once n records are leased
		t.Fatalf("per-record path issued %d FindOneAndUpdate calls, want 4", f.findOneAndUpdates)
	}
}

// TestMongoStore_BatchedClaimFailureHandsBackLeasedDocs (#5443 for the batched
// path): ClaimBatch applied the lease, then errored — the stamped documents
// are handed back WITH the error rather than stranded for the lease TTL.
func TestMongoStore_BatchedClaimFailureHandsBackLeasedDocs(t *testing.T) {
	f := newMongoBatchFake()
	s := outbox.NewMongoStore(f)
	seedMongo(t, s, 5)
	f.stampThenFail = true
	got, err := s.Claim(context.Background(), 3)
	if err == nil {
		t.Fatal("Claim: want the ClaimBatch error")
	}
	if len(got) != 3 {
		t.Fatalf("Claim returned %d records with the error, want the 3 it leased", len(got))
	}

	// Nothing stamped and nothing recoverable: nil + the error.
	f2 := newMongoBatchFake()
	s2 := outbox.NewMongoStore(f2)
	seedMongo(t, s2, 2)
	f2.failClaimBatch = true
	if got, err := s2.Claim(context.Background(), 2); err == nil || len(got) != 0 {
		t.Fatalf("Claim = (%d, %v), want (0, error)", len(got), err)
	}

	// The read-back itself failing surfaces as an error, not as zero rows.
	f3 := newMongoBatchFake()
	s3 := outbox.NewMongoStore(f3)
	seedMongo(t, s3, 2)
	f3.failFind = true
	if _, err := s3.Claim(context.Background(), 2); err == nil {
		t.Fatal("Claim with a failing FindByLeaseToken returned no error")
	}
}

// TestMongoStore_EnsureSchemaCreatesLeaseIndexWhenSupported: EnsureSchema is
// the boot-time hook for the leased_until index; a per-record ops value makes
// it a no-op.
func TestMongoStore_EnsureSchemaCreatesLeaseIndexWhenSupported(t *testing.T) {
	ctx := context.Background()
	f := newMongoBatchFake()
	if err := outbox.NewMongoStore(f).EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	if f.indexCalls != 1 {
		t.Fatalf("EnsureLeaseIndex called %d times, want 1", f.indexCalls)
	}
	if err := outbox.NewMongoStore(perRecordOps{newMongoFake()}).EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema on per-record ops: %v", err)
	}
	f.failIndex = true
	if err := outbox.NewMongoStore(f).EnsureSchema(ctx); !errors.Is(err, errMongoFakeInjected) {
		t.Fatalf("EnsureSchema err = %v, want the index failure wrapped", err)
	}
}

// TestMongoStore_BatchedPathSatisfiesContract runs the full exported store
// contract (including the unpark tooth) over the batched path.
func TestMongoStore_BatchedPathSatisfiesContract(t *testing.T) {
	var mu sync.Mutex
	fakes := map[outbox.Store]*mongoBatchFake{}
	newStore := func(t *testing.T, ttl time.Duration, opts ...outbox.StoreOption) outbox.Store {
		t.Helper()
		f := newMongoBatchFake()
		s := outbox.NewMongoStore(f, append([]outbox.StoreOption{outbox.WithStoreLeaseTTL(ttl)}, opts...)...)
		mu.Lock()
		fakes[s] = f
		mu.Unlock()
		return s
	}
	outboxtest.Run(t, outboxtest.Harness{
		NewStore: func(t *testing.T, ttl time.Duration) outbox.Store { return newStore(t, ttl) },
		WithTx: func(ctx context.Context, s outbox.Store, fn func(ctx context.Context) error) error {
			mu.Lock()
			f := fakes[s]
			mu.Unlock()
			return txmanager.NewMongoTxManager(f.runner).WithTransaction(ctx, fn)
		},
		NewParkingStore: func(t *testing.T, ttl time.Duration, parkAfter int) outbox.Store {
			return newStore(t, ttl, outbox.WithStoreParkAfter(parkAfter))
		},
		// The origin teeth over the batched claim: the scoped filter must reach
		// ClaimBatch too (it is the path newly generated projects run).
		NewScopedStores: func(t *testing.T, ttl time.Duration, parkAfter int, originA, originB string) (outbox.Store, outbox.Store, outbox.Store) {
			f := newMongoBatchFake()
			build := func(origin string) outbox.Store {
				opts := []outbox.StoreOption{outbox.WithStoreLeaseTTL(ttl)}
				if parkAfter > 0 {
					opts = append(opts, outbox.WithStoreParkAfter(parkAfter))
				}
				if origin != "" {
					opts = append(opts, outbox.WithStoreOrigin(origin))
				}
				s := outbox.NewMongoStore(f, opts...)
				mu.Lock()
				fakes[s] = f
				mu.Unlock()
				return s
			}
			return build(originA), build(originB), build("")
		},
		RequireScoped: true,
	})
}

// simulatedRTT is the per-operation latency BenchmarkMongoStoreClaim charges
// each round trip, so the batched path's saving shows up in ns/op the way it
// does against a real server.
const simulatedRTT = 20 * time.Microsecond

type latentOps struct {
	outbox.MongoCollectionOps
	trips int
}

func (o *latentOps) FindOneAndUpdate(ctx context.Context, filter, update map[string]any, out *outbox.MongoRecordDoc) (bool, error) {
	o.trips++
	time.Sleep(simulatedRTT)
	return o.MongoCollectionOps.FindOneAndUpdate(ctx, filter, update, out)
}

type latentBatchOps struct {
	*mongoBatchFake
	trips int
}

func (o *latentBatchOps) ClaimBatch(ctx context.Context, filter, update map[string]any, limit int) (int, error) {
	o.trips++
	time.Sleep(simulatedRTT)
	return o.mongoBatchFake.ClaimBatch(ctx, filter, update, limit)
}

func (o *latentBatchOps) FindByLeaseToken(ctx context.Context, token string) ([]outbox.MongoRecordDoc, error) {
	o.trips++
	time.Sleep(simulatedRTT)
	return o.mongoBatchFake.FindByLeaseToken(ctx, token)
}

// BenchmarkMongoStoreClaim compares claiming a 100-record batch per-record
// (100 find-and-modify round trips) against the batched path (2), with a
// simulated round-trip latency; it reports round trips per claim.
func BenchmarkMongoStoreClaim(b *testing.B) {
	const batch = 100
	seed := func(b *testing.B, s *outbox.MongoStore) {
		b.Helper()
		for i := range batch {
			if err := s.Enqueue(context.Background(), outbox.Record{ID: fmt.Sprintf("bench-%04d", i), Subject: "s"}); err != nil {
				b.Fatal(err)
			}
		}
	}
	b.Run("per-record", func(b *testing.B) {
		ops := &latentOps{MongoCollectionOps: newMongoFake()}
		s := outbox.NewMongoStore(ops, outbox.WithStoreLeaseTTL(time.Nanosecond))
		seed(b, s)
		ops.trips = 0 // the seed's enqueue read-backs are not claim trips
		b.ResetTimer()
		for range b.N {
			if got, err := s.Claim(context.Background(), batch); err != nil || len(got) != batch {
				b.Fatalf("Claim = (%d, %v)", len(got), err)
			}
			time.Sleep(time.Microsecond) // let the 1ns lease lapse
		}
		b.ReportMetric(float64(ops.trips)/float64(b.N), "roundtrips/claim")
	})
	b.Run("batched", func(b *testing.B) {
		ops := &latentBatchOps{mongoBatchFake: newMongoBatchFake()}
		s := outbox.NewMongoStore(ops, outbox.WithStoreLeaseTTL(time.Nanosecond))
		seed(b, s)
		b.ResetTimer()
		for range b.N {
			if got, err := s.Claim(context.Background(), batch); err != nil || len(got) != batch {
				b.Fatalf("Claim = (%d, %v)", len(got), err)
			}
			time.Sleep(time.Microsecond)
		}
		b.ReportMetric(float64(ops.trips)/float64(b.N), "roundtrips/claim")
	})
}

// TestMongoStore_BatchedClaimReleasesTheBatchWhenTheReadBackFails (B19 R1):
// ClaimBatch stamped the documents, then the read-back errored or came back
// empty (a lagging secondary). The batch must not sit hidden for a lease
// TTL: it is released by token, so the very next Claim sees it again.
func TestMongoStore_BatchedClaimReleasesTheBatchWhenTheReadBackFails(t *testing.T) {
	for name, arm := range map[string]func(*mongoBatchFake){
		"read-back error": func(f *mongoBatchFake) { f.failFindOnce = true },
		"empty read-back": func(f *mongoBatchFake) { f.emptyFindOnce = true },
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			f := newMongoBatchFake()
			s := outbox.NewMongoStore(f)
			seedMongo(t, s, 3)
			arm(f)
			// The first Claim may return an error (read-back error) or
			// nothing (empty read-back); it must not keep the lease.
			_, _ = s.Claim(ctx, 3)
			got, err := s.Claim(ctx, 3)
			if err != nil || len(got) != 3 {
				t.Fatalf("second Claim = (%d records, %v), want all 3 released and re-claimable without waiting out the lease", len(got), err)
			}
		})
	}
}

// TestMongoStore_BatchedClaimIdlePollIssuesNoRelease (B19 R2): a poll with
// nothing claimable stamps nothing, so the empty read-back is expected and
// must NOT cost a release UpdateMany. A short read-back (fewer documents
// than were stamped) still releases.
func TestMongoStore_BatchedClaimIdlePollIssuesNoRelease(t *testing.T) {
	ctx := context.Background()
	f := newMongoBatchFake()
	s := outbox.NewMongoStore(f)
	for range 3 {
		got, err := s.Claim(ctx, 5)
		if err != nil || len(got) != 0 {
			t.Fatalf("idle Claim = (%d, %v), want (0, nil)", len(got), err)
		}
	}
	if f.tokenReleases != 0 {
		t.Fatalf("idle polls issued %d release UpdateMany calls, want 0", f.tokenReleases)
	}

	// Control: a short read-back after a real stamp still releases.
	seedMongo(t, s, 2)
	f.emptyFindOnce = true
	_, _ = s.Claim(ctx, 2)
	if f.tokenReleases != 1 {
		t.Fatalf("short read-back issued %d releases, want 1", f.tokenReleases)
	}
}
