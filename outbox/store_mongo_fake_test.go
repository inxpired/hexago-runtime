package outbox_test

// store_mongo_fake_test.go — in-repo behavioral tests for MongoStore
// against a SEMANTIC fake of the MongoCollectionOps seam: the fake
// implements the meaning of exactly the four operations the store
// issues (the $setOnInsert upsert UpdateOne, the enqueue's by-_id
// FindOneAndUpdate read-back, the ascending-_id FindOneAndUpdate lease claim
// stamping the lease token, and the lease-scoped $in + lease_token
// DeleteMany and $set/$inc UpdateMany, #5439) over a shared in-memory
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
// Origin scoping (#5734) is modelled the way the server evaluates it: the
// claim's {origin: {$in: [id, "", nil]}} term matches a document with that
// origin, with an empty origin, or with NO origin field at all — and the
// missing-field case matches ONLY through the nil element, so a store that
// dropped it would fail the legacy-document teeth here exactly as against a
// real server. forbidOrigin makes any filter or update naming origin fail,
// proving an unscoped store issues no origin operation at all.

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
// bug (#5439), reported as an error.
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
		// Unpark (#5593, B19): {_id: {$in}, attempts: {$gte: parkAfter},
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
// count (#5593): the only filter the store issues is {attempts: {$gte: n}}.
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
// lease token no claim ever stamps (#5439) — must not call the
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
	// 3 enqueues of 2 round trips each (#5930) + exactly 2 find-and-modify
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

// TestMongoStore_LegacyDocumentWithoutLeaseTokenClaimsAndMarks pins the
// Mongo side of the #5439 upgrade, which needs no schema step: a document
// written before #5439 has no lease_token field. Nothing matches it until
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

// TestMongoStore_ClaimFailurePartWayReturnsLeasedRecords is the #5443
// regression: Claim leases one document per round trip, and an error on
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
