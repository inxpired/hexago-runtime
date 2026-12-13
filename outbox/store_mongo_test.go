package outbox_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/outbox"
	"github.com/inxpired/hexago-runtime/outbox/outboxtest"
	"github.com/inxpired/hexago-runtime/txmanager"
)

// store_mongo_test.go — MongoStore.Claim
// used one FindOneAndUpdate round trip per record. When the ops value also
// implements the OPTIONAL outbox.MongoBatchOps, Claim leases the whole batch
// in two round trips (ClaimBatch + FindByLeaseToken) instead; an ops value
// without it keeps the per-record path, so an existing project's scaffolded
// main.go is untouched.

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

// TestMongoStore_BatchedClaimFailureHandsBackLeasedDocs (the batched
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

// store_mongo_test.go — in-repo behavioral tests for MongoStore
// against a SEMANTIC fake of the MongoCollectionOps seam: the fake
// implements the meaning of exactly the four operations the store
// issues (the $setOnInsert upsert UpdateOne, the enqueue's by-_id
// FindOneAndUpdate read-back, the ascending-_id FindOneAndUpdate lease claim
// stamping the lease token, and the lease-scoped $in + lease_token
// DeleteMany and $set/$inc UpdateMany) over a shared in-memory
// document map, and the harness's txmanager runner models the ambient
// replica-set session: UpdateOne upserts issued inside the session are
// buffered and applied only when the transaction commits (fn returns
// nil), discarded on abort — so the full outboxtest contract suite
// (ambient-tx atomicity included, via a real txmanager.NewMongoTxManager)
// runs here without any mongo-driver dependency. The live proof (real
// driver, real replica-set transaction, real find-and-modify atomicity)
// is the DSN-gated e2e in
// the code generator's own test suite.
//
// Origin scoping is modelled the way the server evaluates it: the
// claim's {origin: {$in: [id, "", nil]}} term matches a document with that
// origin, with an empty origin, or with NO origin field at all — and the
// missing-field case matches ONLY through the nil element, so a store that
// dropped it would fail the legacy-document teeth here exactly as against a
// real server. forbidOrigin makes any filter or update naming origin fail,
// proving an unscoped store issues no origin operation at all.

var errMongoFakeInjected = errors.New("fake mongo: injected failure")

// mongoFakeSessKey carries the fake session's write buffer through the
// context, the way mongo-driver v2 carries the real session.
type mongoFakeSessKey struct{}

// mongoFakeSession buffers the upserts issued inside one ambient
// transaction; commit applies them, abort discards them.
type mongoFakeSession struct {
	upserts []mongoFakeUpsert
}

type mongoFakeUpsert struct {
	filter, update map[string]any
	upsert         bool
}

// mongoFake implements outbox.MongoCollectionOps over an in-memory
// document map.
type mongoFake struct {
	mu   sync.Mutex
	docs map[string]*outbox.MongoRecordDoc

	opCalls int

	failUpdateOne        bool
	failFindOneAndUpdate bool // the claim only
	// failReadBack fails the enqueue's read-back; goneOnReadBack makes it
	// find nothing, as when a relay delivered the document in between.
	failReadBack   bool
	goneOnReadBack bool
	// findOneAndUpdateOK, when > 0, fails every FindOneAndUpdate after
	// that many have succeeded (a blip part-way through a claim).
	findOneAndUpdateOK int
	findOneAndUpdates  int
	failDeleteMany     bool
	failUpdateMany     bool
	tokenReleases      int // release-by-token UpdateMany calls (B19 R2)

	// forbidOrigin makes any operation naming origin fail: an unscoped
	// store must be byte-identical to a pre-origin runtime.
	forbidOrigin bool
}

// errMongoOriginForbidden marks an operation that named origin on a fake
// that forbids it (see mongoFake.forbidOrigin).
var errMongoOriginForbidden = errors.New("fake mongo: operation names origin but the store is unscoped")

// originFilterMatches evaluates the claim's origin term against d. No term
// matches everything (an unscoped store). A term must be {$in: [...]}; a
// document WITHOUT the origin field (Origin == "", omitempty) matches only
// through the nil element, as on a real server, and a stored empty string
// would match the "" element.
func originFilterMatches(filter map[string]any, d *outbox.MongoRecordDoc) (bool, error) {
	term, ok := filter["origin"]
	if !ok {
		return true, nil
	}
	in, ok := term.(map[string]any)["$in"].([]any)
	if !ok {
		return false, fmt.Errorf("fake mongo: unexpected origin term %v", term)
	}
	for _, v := range in {
		switch x := v.(type) {
		case nil:
			if d.Origin == "" { // missing field
				return true, nil
			}
		case string:
			if x != "" && d.Origin == x {
				return true, nil
			}
		}
	}
	return false, nil
}

// vetOrigin rejects an operation naming origin when forbidOrigin is set.
// Caller holds f.mu.
func (f *mongoFake) vetOrigin(filter, update map[string]any) error {
	if !f.forbidOrigin {
		return nil
	}
	if _, ok := filter["origin"]; ok {
		return errMongoOriginForbidden
	}
	if soi, ok := update["$setOnInsert"].(map[string]any); ok {
		if _, ok := soi["origin"]; ok {
			return errMongoOriginForbidden
		}
	}
	return nil
}

func newMongoFake() *mongoFake {
	return &mongoFake{docs: map[string]*outbox.MongoRecordDoc{}}
}

// runner is the fake txmanager.MongoTxRunner: it plants the buffering
// session in ctx (like the driver's session context), commits the
// buffer on a nil fn return, and discards it on error — the same
// commit/abort semantics the template's UseSession/WithTransaction
// closure provides on a real replica set.
func (f *mongoFake) runner(ctx context.Context, fn func(ctx context.Context) error) error {
	sess := &mongoFakeSession{}
	if err := fn(context.WithValue(ctx, mongoFakeSessKey{}, sess)); err != nil {
		return err // abort: buffer discarded
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, op := range sess.upserts {
		if err := f.applyUpdateOneLocked(op.filter, op.update, op.upsert); err != nil {
			return err
		}
	}
	return nil
}

func (f *mongoFake) UpdateOne(ctx context.Context, filter, update map[string]any, upsert bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.opCalls++
	if f.failUpdateOne {
		return errMongoFakeInjected
	}
	if sess, ok := ctx.Value(mongoFakeSessKey{}).(*mongoFakeSession); ok {
		sess.upserts = append(sess.upserts, mongoFakeUpsert{filter: filter, update: update, upsert: upsert})
		return nil
	}
	return f.applyUpdateOneLocked(filter, update, upsert)
}

// applyUpdateOneLocked implements the enqueue upsert's exact shape: {_id}
// filter and nothing but $setOnInsert, so an existing document is untouched.
// Caller holds f.mu.
func (f *mongoFake) applyUpdateOneLocked(filter, update map[string]any, upsert bool) error {
	id, ok := filter["_id"].(string)
	if !ok {
		return fmt.Errorf("fake mongo: unexpected UpdateOne filter %v", filter)
	}
	soi, ok := update["$setOnInsert"].(map[string]any)
	if !ok || len(update) != 1 {
		return fmt.Errorf("fake mongo: unexpected UpdateOne update %v", update)
	}
	if err := f.vetOrigin(filter, update); err != nil {
		return err
	}
	if _, exists := f.docs[id]; exists || !upsert {
		return nil
	}
	f.docs[id] = mongoDocFromInsert(id, soi)
	return nil
}

// mongoDocFromInsert builds the document an upsert inserts.
func mongoDocFromInsert(id string, soi map[string]any) *outbox.MongoRecordDoc {
	doc := &outbox.MongoRecordDoc{ID: id}
	doc.Subject, _ = soi["subject"].(string)
	payload, _ := soi["payload"].([]byte)
	doc.Payload = bytes.Clone(payload)
	headers, _ := soi["headers"].(map[string]string)
	doc.Headers = maps.Clone(headers)
	doc.CreatedAt, _ = soi["created_at"].(int64)
	doc.Attempts, _ = soi["attempts"].(int)
	doc.LeasedUntil, _ = soi["leased_until"].(int64)
	doc.Origin, _ = soi["origin"].(string)
	return doc
}

// readBackLocked answers the enqueue's FindOneAndUpdate by _id, which must
// change nothing. Inside a session it sees the session's buffered upserts.
// Caller holds f.mu.
func (f *mongoFake) readBackLocked(ctx context.Context, id string, update map[string]any, out *outbox.MongoRecordDoc) (bool, error) {
	if f.failReadBack {
		return false, errMongoFakeInjected
	}
	inc, ok := update["$inc"].(map[string]any)
	if !ok || len(update) != 1 || len(inc) != 1 || inc["attempts"] != 0 {
		return false, fmt.Errorf("fake mongo: a read-back must change nothing, got %v", update)
	}
	if f.goneOnReadBack {
		return false, nil
	}
	if d, ok := f.docs[id]; ok {
		*out = *d
		return true, nil
	}
	if sess, ok := ctx.Value(mongoFakeSessKey{}).(*mongoFakeSession); ok {
		for _, op := range sess.upserts {
			if soi, ok := op.update["$setOnInsert"].(map[string]any); ok && op.filter["_id"] == id {
				*out = *mongoDocFromInsert(id, soi)
				return true, nil
			}
		}
	}
	return false, nil
}

func (f *mongoFake) FindOneAndUpdate(ctx context.Context, filter, update map[string]any, out *outbox.MongoRecordDoc) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.opCalls++
	if id, ok := filter["_id"].(string); ok {
		return f.readBackLocked(ctx, id, update, out)
	}
	if f.failFindOneAndUpdate {
		return false, errMongoFakeInjected
	}
	f.findOneAndUpdates++
	if f.findOneAndUpdateOK > 0 && f.findOneAndUpdates > f.findOneAndUpdateOK {
		return false, errMongoFakeInjected
	}
	if err := f.vetOrigin(filter, update); err != nil {
		return false, err
	}
	lte, ok := filter["leased_until"].(map[string]any)
	if !ok {
		return false, fmt.Errorf("fake mongo: unexpected FindOneAndUpdate filter %v", filter)
	}
	maxLeased := lte["$lte"].(int64)
	parkBelow := -1
	if att, ok := filter["attempts"].(map[string]any); ok {
		parkBelow = att["$lt"].(int)
	}
	set := update["$set"].(map[string]any)
	newLease := set["leased_until"].(int64)
	token, ok := set["lease_token"].(string)
	if !ok || token == "" {
		return false, fmt.Errorf("fake mongo: claim must $set a lease_token, got %v", update)
	}

	var candidates []*outbox.MongoRecordDoc
	for _, d := range f.docs {
		if d.LeasedUntil > maxLeased {
			continue
		}
		if parkBelow >= 0 && d.Attempts >= parkBelow {
			continue
		}
		if m, err := originFilterMatches(filter, d); err != nil {
			return false, err
		} else if !m {
			continue // another binary's document
		}
		candidates = append(candidates, d)
	}
	if len(candidates) == 0 {
		return false, nil
	}
	// Ascending _id sort — the seam's contractual ordering.
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].ID < candidates[j].ID })
	doc := candidates[0]
	doc.LeasedUntil = newLease // atomic find-and-modify
	doc.LeaseToken = token
	*out = *doc // return-after-update document
	return true, nil
}

// leaseMatches applies a lease-scoped filter ({_id: {$in}, lease_token})
// to one document. A filter without the lease_token predicate is a store
// bug, reported as an error.
func leaseMatches(filter map[string]any, d *outbox.MongoRecordDoc) (bool, error) {
	token, ok := filter["lease_token"].(string)
	if !ok {
		return false, fmt.Errorf("fake mongo: drain-side filter lacks the lease_token predicate: %v", filter)
	}
	return d.LeaseToken == token, nil
}

func (f *mongoFake) DeleteMany(_ context.Context, filter map[string]any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.opCalls++
	if f.failDeleteMany {
		return errMongoFakeInjected
	}
	for _, id := range filter["_id"].(map[string]any)["$in"].([]string) {
		d, ok := f.docs[id]
		if !ok {
			continue
		}
		match, err := leaseMatches(filter, d)
		if err != nil {
			return err
		}
		if match {
			delete(f.docs, id)
		}
	}
	return nil
}

func (f *mongoFake) UpdateMany(_ context.Context, filter, update map[string]any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.opCalls++
	if f.failUpdateMany {
		return errMongoFakeInjected
	}
	set := update["$set"].(map[string]any)
	newLease := set["leased_until"].(int64)
	if tok, ok := filter["lease_token"].(string); ok && filter["_id"] == nil {
		// Release by token (B19 R1): {lease_token: t} → $set leased_until
		// 0, lease_token "".
		f.tokenReleases++
		for _, d := range f.docs {
			if d.LeaseToken == tok {
				d.LeasedUntil = newLease
				d.LeaseToken = set["lease_token"].(string)
			}
		}
		return nil
	}
	if att, ok := filter["attempts"].(map[string]any); ok {
		// Unpark (B19): {_id: {$in}, attempts: {$gte: parkAfter},
		// $or: [{lease_token: {$in: ["", nil]}}, {leased_until: {$lte: now}}]}
		// → $set attempts 0, leased_until 0, lease_token "". A document
		// holding a live lease matches neither $or arm and is left alone.
		park := att["$gte"].(int)
		or := filter["$or"].([]any)
		now := or[1].(map[string]any)["leased_until"].(map[string]any)["$lte"].(int64)
		for _, id := range filter["_id"].(map[string]any)["$in"].([]string) {
			if d, ok := f.docs[id]; ok && d.Attempts >= park && (d.LeaseToken == "" || d.LeasedUntil <= now) {
				d.Attempts = set["attempts"].(int)
				d.LeasedUntil = newLease
				d.LeaseToken = set["lease_token"].(string)
			}
		}
		return nil
	}
	newToken, setsToken := set["lease_token"].(string)
	inc := 0
	if incs, ok := update["$inc"].(map[string]any); ok {
		inc = incs["attempts"].(int)
	}
	for _, id := range filter["_id"].(map[string]any)["$in"].([]string) {
		d, ok := f.docs[id]
		if !ok {
			continue
		}
		match, err := leaseMatches(filter, d)
		if err != nil {
			return err
		}
		if !match {
			continue
		}
		d.LeasedUntil = newLease
		if setsToken {
			d.LeaseToken = newToken
		}
		d.Attempts += inc
	}
	return nil
}

// CountDocuments implements outbox.MongoCollectionCounter for the parked
// count: the only filter the store issues is {attempts: {$gte: n}}.
func (f *mongoFake) CountDocuments(_ context.Context, filter map[string]any) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.opCalls++
	if err := f.vetOrigin(filter, nil); err != nil {
		return 0, err
	}
	att, ok := filter["attempts"].(map[string]any)
	if !ok {
		return 0, fmt.Errorf("fake mongo: unexpected CountDocuments filter %v", filter)
	}
	park := att["$gte"].(int)
	var n int64
	for _, d := range f.docs {
		if m, err := originFilterMatches(filter, d); err != nil {
			return 0, err
		} else if !m {
			continue
		}
		if d.Attempts >= park {
			n++
		}
	}
	return n, nil
}

// mongoFakeHarness wires the contract suite to MongoStore instances over
// fresh fakes, remembering each store's fake so WithTx can run a real
// txmanager.NewMongoTxManager over the fake's session-buffering runner.
type mongoFakeHarness struct {
	mu    sync.Mutex
	fakes map[outbox.Store]*mongoFake
	// forbidOrigin makes every fake the harness opens reject any operation
	// naming origin (proves unscoped = zero change).
	forbidOrigin bool
}

func (h *mongoFakeHarness) newStore(t *testing.T, ttl time.Duration, opts ...outbox.StoreOption) outbox.Store {
	t.Helper()
	f := newMongoFake()
	f.forbidOrigin = h.forbidOrigin
	s := outbox.NewMongoStore(f,
		append([]outbox.StoreOption{outbox.WithStoreLeaseTTL(ttl)}, opts...)...)
	h.mu.Lock()
	h.fakes[s] = f
	h.mu.Unlock()
	return s
}

// newScopedStores builds the origin teeth's three stores over ONE fake
// collection (scoped A, scoped B, unscoped).
func (h *mongoFakeHarness) newScopedStores(t *testing.T, ttl time.Duration, parkAfter int, originA, originB string) (outbox.Store, outbox.Store, outbox.Store) {
	t.Helper()
	f := newMongoFake()
	build := func(origin string) outbox.Store {
		opts := []outbox.StoreOption{outbox.WithStoreLeaseTTL(ttl)}
		if parkAfter > 0 {
			opts = append(opts, outbox.WithStoreParkAfter(parkAfter))
		}
		if origin != "" {
			opts = append(opts, outbox.WithStoreOrigin(origin))
		}
		s := outbox.NewMongoStore(f, opts...)
		h.mu.Lock()
		h.fakes[s] = f
		h.mu.Unlock()
		return s
	}
	return build(originA), build(originB), build("")
}

// TestMongoStore_ContractAgainstFakeSeam runs the full exported
// store-contract suite (the same one the live e2e runs against a real
// replica set) with the ambient transaction supplied by a REAL
// txmanager.NewMongoTxManager over the fake's session-buffering
// runner — proving the enqueue genuinely rides the ambient session
// (abort discards it).
func TestMongoStore_ContractAgainstFakeSeam(t *testing.T) {
	h := &mongoFakeHarness{fakes: map[outbox.Store]*mongoFake{}}
	outboxtest.Run(t, outboxtest.Harness{
		NewStore: func(t *testing.T, ttl time.Duration) outbox.Store {
			return h.newStore(t, ttl)
		},
		WithTx: func(ctx context.Context, s outbox.Store, fn func(ctx context.Context) error) error {
			h.mu.Lock()
			f := h.fakes[s]
			h.mu.Unlock()
			return txmanager.NewMongoTxManager(f.runner).WithTransaction(ctx, fn)
		},
		NewParkingStore: func(t *testing.T, ttl time.Duration, parkAfter int) outbox.Store {
			return h.newStore(t, ttl, outbox.WithStoreParkAfter(parkAfter))
		},
		NewScopedStores: h.newScopedStores,
		RequireScoped:   true,
	})
}

// TestMongoStore_UnscopedStoreIssuesNoOriginOps is the mechanical proof of
// "a project that only bumps hexago behaves exactly as today": the whole
// contract suite on UNSCOPED stores over fakes that fail any operation
// naming origin (the enqueue's $setOnInsert, the claim filter, the parked
// count).
func TestMongoStore_UnscopedStoreIssuesNoOriginOps(t *testing.T) {
	h := &mongoFakeHarness{fakes: map[outbox.Store]*mongoFake{}, forbidOrigin: true}
	outboxtest.Run(t, outboxtest.Harness{
		NewStore: func(t *testing.T, ttl time.Duration) outbox.Store {
			return h.newStore(t, ttl)
		},
		WithTx: func(ctx context.Context, s outbox.Store, fn func(ctx context.Context) error) error {
			h.mu.Lock()
			f := h.fakes[s]
			h.mu.Unlock()
			return txmanager.NewMongoTxManager(f.runner).WithTransaction(ctx, fn)
		},
		NewParkingStore: func(t *testing.T, ttl time.Duration, parkAfter int) outbox.Store {
			return h.newStore(t, ttl, outbox.WithStoreParkAfter(parkAfter))
		},
	})
}

// TestMongoStore_NilOpsPanicsActionably mirrors the txmanager loud-boot
// discipline.
func TestMongoStore_NilOpsPanicsActionably(t *testing.T) {
	defer func() {
		p := recover()
		if p == nil {
			t.Fatal("NewMongoStore(nil) did not panic")
			return
		}
		if msg, ok := p.(string); !ok || !strings.Contains(msg, "non-nil MongoCollectionOps") {
			t.Fatalf("panic message %v not actionable", p)
		}
	}()
	outbox.NewMongoStore(nil)
}

// TestMongoStore_EmptyIDSlicesSkipTheRoundTrip pins the no-op fast
// path: MarkDelivered/Requeue with nothing to do — no ids, or the empty
// lease token no claim ever stamps — must not call the
// collection at all.
func TestMongoStore_EmptyIDSlicesSkipTheRoundTrip(t *testing.T) {
	f := newMongoFake()
	s := outbox.NewMongoStore(f)
	ctx := context.Background()
	if err := s.MarkDelivered(ctx, "tok", nil); err != nil {
		t.Fatalf("MarkDelivered(nil): %v", err)
	}
	if err := s.Requeue(ctx, "tok", nil, 0); err != nil {
		t.Fatalf("Requeue(nil): %v", err)
	}
	if err := s.MarkDelivered(ctx, "", []string{"r1"}); err != nil {
		t.Fatalf("MarkDelivered(empty token): %v", err)
	}
	if err := s.Requeue(ctx, "", []string{"r1"}, 0); err != nil {
		t.Fatalf("Requeue(empty token): %v", err)
	}
	if err := s.Release(ctx, "tok", nil); err != nil {
		t.Fatalf("Release(nil): %v", err)
	}
	if err := s.Release(ctx, "", []string{"r1"}); err != nil {
		t.Fatalf("Release(empty token): %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.opCalls != 0 {
		t.Fatalf("empty-id calls hit the collection %d times, want 0", f.opCalls)
	}
}

// TestMongoStore_ClaimStopsAtNBounded pins the loop bound: with more
// claimable documents than requested, Claim issues exactly n
// find-and-modify round trips and leases exactly n documents.
func TestMongoStore_ClaimStopsAtNBounded(t *testing.T) {
	f := newMongoFake()
	s := outbox.NewMongoStore(f)
	ctx := context.Background()
	for _, id := range []string{"m1", "m2", "m3"} {
		if err := s.Enqueue(ctx, outbox.Record{ID: id, Subject: "e", CreatedAt: time.Now()}); err != nil {
			t.Fatalf("Enqueue %s: %v", id, err)
		}
	}
	got, err := s.Claim(ctx, 2)
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}
	if len(got) != 2 || got[0].ID != "m1" || got[1].ID != "m2" {
		t.Fatalf("Claim(2) = %v, want [m1 m2]", got)
	}
	f.mu.Lock()
	calls := f.opCalls
	f.mu.Unlock()
	// 3 enqueues of 2 round trips each + exactly 2 find-and-modify
	// claim round trips (no wasted probe once n is reached).
	if calls != 8 {
		t.Fatalf("opCalls = %d, want 8 (3 two-trip enqueues + 2 claims)", calls)
	}
}

// TestMongoStore_ErrorPathsWrapAndSurface fault-injects each seam op
// and asserts the store surfaces (never swallows) the error with an
// operation-identifying wrap.
func TestMongoStore_ErrorPathsWrapAndSurface(t *testing.T) {
	ctx := context.Background()

	t.Run("Enqueue", func(t *testing.T) {
		f := newMongoFake()
		s := outbox.NewMongoStore(f)
		f.failUpdateOne = true
		err := s.Enqueue(ctx, outbox.Record{ID: "r1", CreatedAt: time.Now()})
		if !errors.Is(err, errMongoFakeInjected) || !strings.Contains(err.Error(), "enqueue r1") {
			t.Fatalf("Enqueue error = %v", err)
		}
	})
	t.Run("Claim", func(t *testing.T) {
		f := newMongoFake()
		s := outbox.NewMongoStore(f)
		f.failFindOneAndUpdate = true
		if _, err := s.Claim(ctx, 1); !errors.Is(err, errMongoFakeInjected) || !strings.Contains(err.Error(), "mongo claim") {
			t.Fatalf("Claim error = %v", err)
		}
	})
	t.Run("MarkDelivered", func(t *testing.T) {
		f := newMongoFake()
		s := outbox.NewMongoStore(f)
		f.failDeleteMany = true
		if err := s.MarkDelivered(ctx, "tok", []string{"r1"}); !errors.Is(err, errMongoFakeInjected) || !strings.Contains(err.Error(), "mark delivered") {
			t.Fatalf("MarkDelivered error = %v", err)
		}
	})
	t.Run("Release", func(t *testing.T) {
		f := newMongoFake()
		s := outbox.NewMongoStore(f)
		f.failUpdateMany = true
		if err := s.Release(ctx, "tok", []string{"r1"}); !errors.Is(err, errMongoFakeInjected) || !strings.Contains(err.Error(), "release") {
			t.Fatalf("Release error = %v", err)
		}
	})
	t.Run("Requeue", func(t *testing.T) {
		f := newMongoFake()
		s := outbox.NewMongoStore(f)
		f.failUpdateMany = true
		if err := s.Requeue(ctx, "tok", []string{"r1"}, 0); !errors.Is(err, errMongoFakeInjected) || !strings.Contains(err.Error(), "requeue") {
			t.Fatalf("Requeue error = %v", err)
		}
	})
}

// TestMongoStore_LegacyDocumentWithoutLeaseTokenClaimsAndMarks pins the Mongo side of the upgrade, which needs no schema step: a document
// written before the upgrade has no lease_token field. Nothing matches it until
// a Claim stamps a token, after which it marks normally.
func TestMongoStore_LegacyDocumentWithoutLeaseTokenClaimsAndMarks(t *testing.T) {
	ctx := context.Background()
	f := newMongoFake()
	f.docs["legacy-1"] = &outbox.MongoRecordDoc{ID: "legacy-1", Subject: "e", CreatedAt: time.Now().UnixMicro()}
	s := outbox.NewMongoStore(f)

	got, err := s.Claim(ctx, 1)
	if err != nil || len(got) != 1 || got[0].ID != "legacy-1" || got[0].LeaseToken == "" {
		t.Fatalf("Claim of the legacy document = (%v, %v), want legacy-1 with a lease token", got, err)
	}
	if err := s.MarkDelivered(ctx, got[0].LeaseToken, []string{"legacy-1"}); err != nil {
		t.Fatalf("MarkDelivered: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.docs["legacy-1"]; ok {
		t.Fatal("the legacy document survived MarkDelivered under its claim's token")
	}
}

// TestMongoStore_ClaimFailurePartWayReturnsLeasedRecords is the regression: Claim leases one document per round trip, and an error on
// a later round trip returned (nil, err) — the documents it had already
// leased stayed hidden from every relay for the whole lease TTL (a blip
// on call 60 hid 59 events for 30s). Now they come back with the error,
// still carrying the claim's lease token.
func TestMongoStore_ClaimFailurePartWayReturnsLeasedRecords(t *testing.T) {
	ctx := context.Background()
	f := newMongoFake()
	s := outbox.NewMongoStore(f)
	for _, id := range []string{"m1", "m2", "m3"} {
		if err := s.Enqueue(ctx, outbox.Record{ID: id, Subject: "e", CreatedAt: time.Now()}); err != nil {
			t.Fatalf("Enqueue %s: %v", id, err)
		}
	}
	f.mu.Lock()
	f.findOneAndUpdateOK = 2
	f.mu.Unlock()

	got, err := s.Claim(ctx, 3)
	if !errors.Is(err, errMongoFakeInjected) || !strings.Contains(err.Error(), "after leasing 2") {
		t.Fatalf("Claim error = %v, want the injected failure, naming the 2 leased", err)
	}
	if len(got) != 2 || got[0].ID != "m1" || got[1].ID != "m2" {
		t.Fatalf("Claim returned %v with the error, want the leased [m1 m2]", got)
	}
	if got[0].LeaseToken == "" || got[0].LeaseToken != got[1].LeaseToken {
		t.Fatalf("partial batch tokens %q/%q, want one shared claim token", got[0].LeaseToken, got[1].LeaseToken)
	}
	if err := s.MarkDelivered(ctx, got[0].LeaseToken, []string{"m1", "m2"}); err != nil {
		t.Fatalf("MarkDelivered of the partial batch: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.docs["m1"]; ok {
		t.Fatal("m1 survived MarkDelivered under the partial claim's token")
	}
	if _, ok := f.docs["m3"]; !ok {
		t.Fatal("m3, never leased, is gone")
	}
}
