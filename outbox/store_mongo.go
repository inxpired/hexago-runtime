package outbox

import (
	"context"
	"fmt"
	"sort"
	"time"
)

// MongoRecordDoc is the persisted BSON document shape for one [Record]
// in the `outbox` collection. The bson struct tags are plain Go struct
// tags — declaring them requires no driver import, so this package
// stays mongo-driver-free while the generated project's closure decodes
// straight into the struct. Field encoding mirrors the SQL adapters:
// created_at / leased_until are int64 unix microseconds compared
// against the Go clock (leased_until = 0 means unleased), payload is
// the verbatim wire bytes, headers is the captured propagation context
// (absent/null round-trips as nil), and lease_token is the owning
// claim's token (#5439; absent — a document written before #5439 — or ""
// means "never claimed / lease cleared").
type MongoRecordDoc struct {
	// ID is the Record.ID (the document _id).
	ID string `bson:"_id"`
	// Subject is the transport subject.
	Subject string `bson:"subject"`
	// Payload is the wire bytes (BSON binary; null/absent for a nil payload).
	Payload []byte `bson:"payload,omitempty"`
	// Headers is the enqueue-time propagation context.
	Headers map[string]string `bson:"headers,omitempty"`
	// CreatedAt is the enqueue timestamp in unix microseconds (UTC).
	CreatedAt int64 `bson:"created_at"`
	// Attempts counts failed delivery attempts (see Record.Attempts).
	Attempts int `bson:"attempts"`
	// LeasedUntil hides the document from Claim until this unix-
	// microsecond instant; 0 means unleased.
	LeasedUntil int64 `bson:"leased_until"`
	// LeaseToken is the token of the Claim that leased the document
	// (#5439); MarkDelivered and Requeue filter on it. Absent on a
	// document never claimed (or written before #5439), "" once requeued.
	LeaseToken string `bson:"lease_token,omitempty"`
	// Origin is the identity of the binary whose origin-scoped store wrote
	// the document ([WithStoreOrigin]); it is written once, at the first
	// insert, and is ABSENT on a document an unscoped store (or a runtime
	// before origin scoping) wrote, so an unscoped writer's documents are
	// byte-identical to the pre-origin shape.
	Origin string `bson:"origin,omitempty"`
}

// record converts the stored document back to the transport Record.
func (d MongoRecordDoc) record() Record {
	return Record{
		ID:         d.ID,
		Subject:    d.Subject,
		Payload:    d.Payload,
		Headers:    d.Headers,
		CreatedAt:  time.UnixMicro(d.CreatedAt).UTC(),
		Attempts:   d.Attempts,
		LeaseToken: d.LeaseToken,
		Origin:     d.Origin,
	}
}

// toRecord converts a claimed document to the Record Claim returns: Origin is
// reported by an origin-scoped store only (an unscoped store never reads the
// field, so it leaves Origin empty like the SQL stores).
func (s *MongoStore) toRecord(d MongoRecordDoc) Record {
	rec := d.record()
	if s.origin == "" {
		rec.Origin = ""
	}
	return rec
}

// scopeFilter narrows filter to this store's origin scope: documents stamped
// with its origin plus the unstamped legacy ones — an empty string, or no
// field at all (nil is what matches a missing field in an $in, the same
// idiom [MongoStore.Unpark] uses for lease_token). An unscoped store leaves
// filter untouched.
func (s *MongoStore) scopeFilter(filter map[string]any) {
	if s.origin != "" {
		filter["origin"] = map[string]any{"$in": []any{s.origin, "", nil}}
	}
}

// MongoCollectionOps is the narrow, driver-free contract [MongoStore]
// drives — four collection operations the generated composition root
// implements over its *mongo.Collection (mongo-driver v2), mirroring
// the pgx-free [PgExecFunc] discipline: the hexago module never imports
// the mongo driver. Filters and updates are plain map[string]any values
// (directly usable as bson.M, which has the same underlying type).
//
// The canonical implementation shape (in the generated project, which
// imports the driver):
//
//	type outboxColl struct{ c *mongo.Collection }
//
//	func (o outboxColl) UpdateOne(ctx context.Context, filter, update map[string]any, upsert bool) error {
//		_, err := o.c.UpdateOne(ctx, bson.M(filter), bson.M(update), options.UpdateOne().SetUpsert(upsert))
//		return err
//	}
//
//	func (o outboxColl) FindOneAndUpdate(ctx context.Context, filter, update map[string]any, out *outbox.MongoRecordDoc) (bool, error) {
//		res := o.c.FindOneAndUpdate(ctx, bson.M(filter), bson.M(update),
//			options.FindOneAndUpdate().SetSort(bson.D{{Key: "_id", Value: 1}}).SetReturnDocument(options.After))
//		if err := res.Decode(out); err != nil {
//			if errors.Is(err, mongo.ErrNoDocuments) {
//				return false, nil
//			}
//			return false, err
//		}
//		return true, nil
//	}
//
//	func (o outboxColl) DeleteMany(ctx context.Context, filter map[string]any) error {
//		_, err := o.c.DeleteMany(ctx, bson.M(filter))
//		return err
//	}
//
//	func (o outboxColl) UpdateMany(ctx context.Context, filter, update map[string]any) error {
//		_, err := o.c.UpdateMany(ctx, bson.M(filter), bson.M(update))
//		return err
//	}
//
// Every method MUST pass ctx through to the driver unchanged: on a
// replica set the ambient txmanager session rides the context
// (mongo-driver v2 reads the session out of ctx), which is what makes
// [MongoStore.Enqueue] atomic with the business write.
type MongoCollectionOps interface {
	// UpdateOne applies update to the single document matching filter,
	// inserting it when upsert is true and no document matches.
	UpdateOne(ctx context.Context, filter, update map[string]any, upsert bool) error
	// FindOneAndUpdate atomically applies update to the FIRST document
	// matching filter in ascending _id order and decodes the
	// post-update document into out, reporting found=false (with a nil
	// error) when nothing matches. It never upserts. The atomicity of this
	// single find-and-modify round trip is the claim's no-double-serve
	// mechanism; [MongoStore.Enqueue] also reads a stored document back
	// through it, by _id.
	FindOneAndUpdate(ctx context.Context, filter, update map[string]any, out *MongoRecordDoc) (bool, error)
	// DeleteMany removes every document matching filter.
	DeleteMany(ctx context.Context, filter map[string]any) error
	// UpdateMany applies update to every document matching filter.
	UpdateMany(ctx context.Context, filter, update map[string]any) error
}

// MongoBatchOps is the OPTIONAL batched-claim seam of a
// [MongoCollectionOps] value (#5594), kept apart so an existing
// implementation — the outboxMongoColl an older `hexago init` scaffolded
// into main.go — keeps compiling and keeps the per-record claim. When the
// ops value passed to [NewMongoStore] also implements it, [MongoStore.Claim]
// leases a whole batch in TWO round trips (ClaimBatch, FindByLeaseToken)
// instead of one FindOneAndUpdate per record, and [MongoStore.EnsureSchema]
// creates the leased_until index the batched filter benefits from. Newly
// generated projects implement it; an existing one adopts it by adding the
// three MongoBatchOps methods to its ops value.
//
// The canonical implementation shape (in the generated project, which
// imports the driver):
//
//	func (o outboxColl) ClaimBatch(ctx context.Context, filter, update map[string]any, limit int) (int, error) {
//		cur, err := o.c.Find(ctx, bson.M(filter),
//			options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}).SetLimit(int64(limit)).SetProjection(bson.M{"_id": 1}))
//		if err != nil {
//			return 0, err
//		}
//		var ids []struct {
//			ID string `bson:"_id"`
//		}
//		if err := cur.All(ctx, &ids); err != nil || len(ids) == 0 {
//			return 0, err
//		}
//		in := make([]string, len(ids))
//		for i, d := range ids {
//			in[i] = d.ID
//		}
//		// Re-apply the claimable filter: a concurrent claimer may have
//		// taken some of these ids between the find and the update.
//		f := bson.M(filter)
//		f["_id"] = bson.M{"$in": in}
//		res, err := o.c.UpdateMany(ctx, f, bson.M(update))
//		if err != nil {
//			return 0, err
//		}
//		return int(res.ModifiedCount), nil
//	}
//
//	func (o outboxColl) FindByLeaseToken(ctx context.Context, token string) ([]outbox.MongoRecordDoc, error) {
//		cur, err := o.c.Find(ctx, bson.M{"lease_token": token}, options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}))
//		if err != nil {
//			return nil, err
//		}
//		var docs []outbox.MongoRecordDoc
//		return docs, cur.All(ctx, &docs)
//	}
//
//	func (o outboxColl) EnsureLeaseIndex(ctx context.Context) error {
//		_, err := o.c.Indexes().CreateOne(ctx, mongo.IndexModel{Keys: bson.D{{Key: "leased_until", Value: 1}}})
//		return err
//	}
//
// Two concurrent claimers never double-serve: the UpdateMany re-checks the
// claimable filter, so each document is stamped by exactly one of them, and
// FindByLeaseToken returns only the documents carrying THIS claim's token.
type MongoBatchOps interface {
	// ClaimBatch stamps up to limit documents matching filter — the
	// lowest _id first — with update (the lease and this claim's token).
	// A document another claimer stamped first must be skipped, not
	// overwritten. It returns how many documents it stamped (UpdateMany's
	// ModifiedCount); the caller reads them back with FindByLeaseToken and
	// releases the batch by token only when that read-back errors or
	// returns fewer documents than were stamped, so an idle poll (0
	// stamped) costs no release write.
	ClaimBatch(ctx context.Context, filter, update map[string]any, limit int) (int, error)
	// FindByLeaseToken returns every document whose lease_token equals
	// token, ascending by _id, post-update. It must read from the PRIMARY
	// (the stamp was a write): a lagging secondary would return nothing and
	// the batch would sit hidden for a lease TTL (the store then releases
	// a failed or short read-back by token).
	FindByLeaseToken(ctx context.Context, token string) ([]MongoRecordDoc, error)
	// EnsureLeaseIndex creates the index on leased_until the claim
	// filter uses and one on lease_token for FindByLeaseToken; it must be
	// idempotent.
	EnsureLeaseIndex(ctx context.Context) error
}

// MongoStore is the MongoDB-backed [Store]. It persists outbox records
// in an `outbox` collection inside the service's own database, driving
// the driver only through the [MongoCollectionOps] seam.
//
// Transactional atomicity requires a REPLICA SET: on one, Enqueue's
// UpdateOne joins the ambient txmanager session carried by ctx, so the
// record commits or aborts with the business write. On a single-node
// Mongo (no multi-document transactions; the project wires
// txmanager.NewNoop) the enqueue is a best-effort separate write — the
// same caveat every generated Mongo multi-write already
// carries; the
// relay still narrows the loss window, but enqueue-vs-business is not
// atomic. Documented, never silently degraded.
//
// Claim leases via find-and-modify: one atomic FindOneAndUpdate per
// record (lowest _id first) stamps the lease, so concurrent relay
// replicas never double-serve. When the ops value also implements the
// optional [MongoBatchOps] (#5594), Claim instead leases the batch in two
// round trips; otherwise this per-record path stands. No schema step is
// required — MongoDB auto-creates the collection, the default _id index
// serves the ascending-claim order, and the collection stays near-empty by
// design (delivered documents are deleted); [MongoStore.EnsureSchema] only
// adds the optional leased_until index for the batched path.
type MongoStore struct {
	ops MongoCollectionOps
	storeConfig
}

var _ Store = (*MongoStore)(nil)

// NewMongoStore builds a [MongoStore] over the collection seam the
// composition root supplies (see [MongoCollectionOps] for the canonical
// *mongo.Collection implementation). Panics with an actionable message
// when ops is nil.
func NewMongoStore(ops MongoCollectionOps, opts ...StoreOption) *MongoStore {
	if ops == nil {
		panic("outbox: NewMongoStore requires a non-nil MongoCollectionOps")
	}
	s := &MongoStore{ops: ops, storeConfig: defaultStoreConfig()}
	for _, o := range opts {
		o(&s.storeConfig)
	}
	return s
}

// Enqueue persists rec on the ambient session in ctx (see the replica-set
// note on [MongoStore]) — a rolled-back business transaction erases the
// document, a committed one leaves exactly one. A pending document is
// immutable (#5930, see [Store.Enqueue]): an upsert whose fields all sit
// under $setOnInsert inserts it only when the ID is free, then a
// FindOneAndUpdate by _id that increments attempts by 0 reads the stored
// document back. Identical content changes nothing; different content returns
// an error wrapping [ErrRecordConflict]. The comparison is made here, so the
// order of header keys cannot matter. The cost is a second round trip.
//
// A read-back that finds nothing means the document was delivered and deleted
// between the two round trips, which can happen only outside a transaction;
// Enqueue then succeeds. On such a single-node deployment, a caller that
// reuses a pending ID with different content inside exactly that window is
// not told.
func (s *MongoStore) Enqueue(ctx context.Context, rec Record) error {
	filter := map[string]any{"_id": rec.ID}
	insert := map[string]any{
		"subject":      rec.Subject,
		"payload":      rec.Payload,
		"headers":      rec.Headers,
		"created_at":   rec.CreatedAt.UTC().UnixMicro(),
		"attempts":     rec.Attempts,
		"leased_until": int64(0),
	}
	if s.origin != "" {
		// An unscoped store omits the field, so its documents are
		// byte-identical to the pre-origin shape. rec.Origin is output only
		// and ignored.
		insert["origin"] = s.origin
	}
	if err := s.ops.UpdateOne(ctx, filter, map[string]any{"$setOnInsert": insert}, true); err != nil {
		return fmt.Errorf("outbox: enqueue %s: %w", rec.ID, err)
	}
	var stored MongoRecordDoc
	found, err := s.ops.FindOneAndUpdate(ctx, filter, map[string]any{"$inc": map[string]any{"attempts": 0}}, &stored)
	if err != nil {
		return fmt.Errorf("outbox: enqueue %s: read the stored record: %w", rec.ID, err)
	}
	if found && !sameContent(stored.record(), rec) {
		return fmt.Errorf("outbox: enqueue %s: %w", rec.ID, ErrRecordConflict)
	}
	return nil
}

// Claim leases up to n pending records and returns them in ascending ID
// order — one atomic find-and-modify per record: each round trip takes
// the lowest-_id claimable document (unleased or lease-expired, not
// parked) and stamps the lease plus this call's fresh lease token
// (shared by every document of the batch), so a concurrent claimer can
// never take the same document. The loop stops early when nothing
// claimable remains. Returns an empty slice when nothing is claimable.
//
// A failure part-way through (#5443) returns the documents already
// leased TOGETHER with the error, rather than discarding them: they hold
// a live lease, so a nil result would hide them from every relay for the
// whole lease TTL — a Mongo blip on the 60th round trip delaying 59
// events by 30s. The relay delivers what it is handed.
func (s *MongoStore) Claim(ctx context.Context, n int) ([]Record, error) {
	if n <= 0 {
		return nil, nil
	}
	now := s.now()
	filter := map[string]any{"leased_until": map[string]any{"$lte": now.UnixMicro()}}
	if s.parkAfter > 0 {
		filter["attempts"] = map[string]any{"$lt": s.parkAfter}
	}
	s.scopeFilter(filter)
	token := newLeaseToken()
	update := map[string]any{"$set": map[string]any{
		"leased_until": now.Add(s.leaseTTL).UnixMicro(),
		"lease_token":  token,
	}}

	if b, ok := s.ops.(MongoBatchOps); ok {
		return s.claimBatched(ctx, b, filter, update, token, n)
	}

	out := make([]Record, 0, n)
	var claimErr error
	for len(out) < n {
		var doc MongoRecordDoc
		found, err := s.ops.FindOneAndUpdate(ctx, filter, update, &doc)
		if err != nil {
			claimErr = fmt.Errorf("outbox: mongo claim (after leasing %d): %w", len(out), err)
			break
		}
		if !found {
			break
		}
		out = append(out, s.toRecord(doc))
	}
	// Each round trip takes the lowest remaining _id, so out is already
	// ascending under a single claimer; concurrent claimers interleave,
	// so enforce the contract's order defensively.
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	if claimErr != nil && len(out) == 0 {
		return nil, claimErr
	}
	return out, claimErr
}

// EnsureSchema creates the leased_until index when the ops value
// implements [MongoBatchOps]; for a per-record ops value it does nothing
// (MongoDB auto-creates the collection and the default _id index serves the
// per-record claim). Idempotent; call it once at boot before the relay
// starts, like the SQL stores' EnsureSchema (#5594).
func (s *MongoStore) EnsureSchema(ctx context.Context) error {
	b, ok := s.ops.(MongoBatchOps)
	if !ok {
		return nil
	}
	if err := b.EnsureLeaseIndex(ctx); err != nil {
		return fmt.Errorf("outbox: mongo ensure schema: leased_until index: %w", err)
	}
	return nil
}

// claimBatched is the two-round-trip claim of a [MongoBatchOps] ops value:
// ClaimBatch stamps up to n claimable documents with this claim's token,
// FindByLeaseToken reads them back. As in the per-record path (#5443), a
// failure after the lease may have been applied still hands back whatever
// carries the token, with the error, so the relay delivers those instead of
// leaving them hidden for the lease TTL.
func (s *MongoStore) claimBatched(ctx context.Context, b MongoBatchOps, filter, update map[string]any, token string, n int) ([]Record, error) {
	stamped, claimErr := b.ClaimBatch(ctx, filter, update, n)
	docs, findErr := b.FindByLeaseToken(ctx, token)
	// The batch may be stamped but unread (a transient read-back error, or
	// a read that lagged the stamp): release it by token so it is not hidden
	// for a whole lease TTL. An empty read-back after stamping nothing is an
	// idle poll and costs no write. When ClaimBatch itself failed the stamp
	// count is unknown, so an empty read-back is released too.
	if findErr != nil || len(docs) < stamped || (claimErr != nil && len(docs) == 0) {
		s.releaseByToken(ctx, token)
	}
	if findErr != nil {
		if claimErr != nil {
			return nil, fmt.Errorf("outbox: mongo claim: %w", claimErr)
		}
		return nil, fmt.Errorf("outbox: mongo claim (read back): %w", findErr)
	}
	out := make([]Record, 0, len(docs))
	for _, d := range docs {
		out = append(out, s.toRecord(d))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	if claimErr != nil {
		return out, fmt.Errorf("outbox: mongo claim (after leasing %d): %w", len(out), claimErr)
	}
	return out, nil
}

// releaseByTokenTimeout bounds the compensating release of claimBatched.
const releaseByTokenTimeout = 5 * time.Second

// releaseByToken hands back every document stamped with token (leased_until
// 0, token cleared), best effort: it runs detached from ctx's cancellation
// (a cancelled claim must still free what it stamped) and a failure is only
// a lease-TTL delay, so it is not surfaced.
func (s *MongoStore) releaseByToken(ctx context.Context, token string) {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseByTokenTimeout)
	defer cancel()
	_ = s.ops.UpdateMany(rctx, map[string]any{"lease_token": token},
		map[string]any{"$set": map[string]any{"leased_until": int64(0), "lease_token": ""}})
}

// MarkDelivered terminally removes the documents with these ids still
// leased under leaseToken (idempotent; unknown or no-longer-owned ids are
// ignored; an empty token or no ids skips the round trip). Runs on the
// bare client — the drain side is independent of any business
// transaction.
func (s *MongoStore) MarkDelivered(ctx context.Context, leaseToken string, ids []string) error {
	if leaseToken == "" || len(ids) == 0 {
		return nil
	}
	if err := s.ops.DeleteMany(ctx, leaseFilter(leaseToken, ids)); err != nil {
		return fmt.Errorf("outbox: mark delivered: %w", err)
	}
	return nil
}

// Requeue releases the ids still leased under leaseToken (clearing the
// token), bumps their Attempts and hides them until retryAfter has passed
// — leased_until is the next-attempt time (#5440; unknown, delivered or
// no-longer-owned ids are ignored; an empty token or no ids skips the
// round trip). Runs on the bare client.
func (s *MongoStore) Requeue(ctx context.Context, leaseToken string, ids []string, retryAfter time.Duration) error {
	if leaseToken == "" || len(ids) == 0 {
		return nil
	}
	filter := leaseFilter(leaseToken, ids)
	update := map[string]any{
		"$set": map[string]any{"leased_until": s.retryAt(retryAfter), "lease_token": ""},
		"$inc": map[string]any{"attempts": 1},
	}
	if err := s.ops.UpdateMany(ctx, filter, update); err != nil {
		return fmt.Errorf("outbox: requeue: %w", err)
	}
	return nil
}

// Release clears the lease (and its token) on the ids still leased under
// leaseToken without bumping their Attempts (#5442; unknown, delivered or
// no-longer-owned ids are ignored; an empty token or no ids skips the
// round trip). Runs on the bare client.
func (s *MongoStore) Release(ctx context.Context, leaseToken string, ids []string) error {
	if leaseToken == "" || len(ids) == 0 {
		return nil
	}
	update := map[string]any{"$set": map[string]any{"leased_until": int64(0), "lease_token": ""}}
	if err := s.ops.UpdateMany(ctx, leaseFilter(leaseToken, ids), update); err != nil {
		return fmt.Errorf("outbox: release: %w", err)
	}
	return nil
}

// leaseFilter matches the documents with these ids that are still leased
// under leaseToken (#5439) — the ownership predicate of MarkDelivered and
// Requeue. A document written before #5439 has no lease_token field and
// so never matches a real token until a Claim stamps one.
func leaseFilter(leaseToken string, ids []string) map[string]any {
	return map[string]any{
		"_id":         map[string]any{"$in": ids},
		"lease_token": leaseToken,
	}
}
