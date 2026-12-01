package outbox_test

// store_origin_sqlite_fake_test.go — origin scoping (#5734) on the SQLite
// store over its semantic fake: the in-place upgrade of a table created
// before the origin column existed (idempotent, concurrent-replica safe,
// untouched by an unscoped store), the scoped statements' error paths, the
// WithStoreOrigin validation, and the executed multi-relay isolation proof
// through the real SQLite store (two relays, one table, each with its own
// LocalBus).

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/eventbus"
	"github.com/inxpired/hexago-runtime/outbox"
)

// legacySQLite returns a fake whose outbox table predates origin scoping: it
// has the lease_token column but no origin column, and holds one pending row.
func legacySQLite() *fakeSQLite {
	f := newFakeSQLite()
	f.tableExists = true
	f.rows["legacy-1"] = &fakeRow{id: "legacy-1", subject: "e", createdMicro: time.Now().UnixMicro()}
	return f
}

// TestSQLiteStore_OriginUpgradesPreOriginTableInPlace is B1(c) on the fake:
// an unscoped store never touches a pre-origin table (no probe, no ALTER),
// while a scoped store fails like a real engine until its EnsureSchema adds
// the column once (idempotent across boots), after which it claims the
// legacy empty-origin row and stamps its own writes.
func TestSQLiteStore_OriginUpgradesPreOriginTableInPlace(t *testing.T) {
	ctx := context.Background()
	f := legacySQLite()
	db := f.openDB(t)

	unscoped := outbox.NewSQLiteStore(db)
	for i := range 2 {
		if err := unscoped.EnsureSchema(ctx); err != nil {
			t.Fatalf("unscoped EnsureSchema (call %d): %v", i+1, err)
		}
	}
	f.mu.Lock()
	if f.originAlterExecs != 0 || f.hasOrigin {
		f.mu.Unlock()
		t.Fatalf("an unscoped EnsureSchema touched the origin column: ALTERs=%d hasOrigin=%v", f.originAlterExecs, f.hasOrigin)
	}
	f.mu.Unlock()

	scoped := outbox.NewSQLiteStore(db, outbox.WithStoreOrigin("svc-a"))
	if _, err := scoped.Claim(ctx, 1); !errors.Is(err, errNoOrigin) {
		t.Fatalf("scoped Claim on the un-upgraded table = %v, want the missing-origin-column error", err)
	}
	if err := scoped.Enqueue(ctx, outbox.Record{ID: "x", Subject: "e", CreatedAt: time.Now()}); !errors.Is(err, errNoOrigin) {
		t.Fatalf("scoped Enqueue on the un-upgraded table = %v, want the missing-origin-column error", err)
	}
	for i := range 2 {
		if err := scoped.EnsureSchema(ctx); err != nil {
			t.Fatalf("scoped EnsureSchema (call %d): %v", i+1, err)
		}
	}
	f.mu.Lock()
	alters, has := f.originAlterExecs, f.hasOrigin
	f.mu.Unlock()
	if !has || alters != 1 {
		t.Fatalf("after two scoped EnsureSchema calls: origin present=%v, ALTERs=%d; want true and exactly 1", has, alters)
	}

	got, err := scoped.Claim(ctx, 10)
	if err != nil || len(got) != 1 || got[0].ID != "legacy-1" || got[0].Origin != "" {
		t.Fatalf("scoped Claim of the legacy row = (%v, %v), want legacy-1 with an empty Origin", got, err)
	}
	if err := scoped.MarkDelivered(ctx, got[0].LeaseToken, []string{"legacy-1"}); err != nil {
		t.Fatalf("MarkDelivered: %v", err)
	}
	if err := scoped.Enqueue(ctx, outbox.Record{ID: "new-1", Subject: "e", CreatedAt: time.Now()}); err != nil {
		t.Fatalf("scoped Enqueue after the upgrade: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if r := f.rows["new-1"]; r == nil || r.origin != "svc-a" {
		t.Fatalf("scoped Enqueue stamped %+v, want origin svc-a", r)
	}
}

// TestSQLiteStore_OriginEnsureSchemaToleratesConcurrentColumnAdd is the
// boot race for the origin column: another binary added it between this
// one's probe and ALTER, and EnsureSchema re-probes and succeeds.
func TestSQLiteStore_OriginEnsureSchemaToleratesConcurrentColumnAdd(t *testing.T) {
	f := legacySQLite()
	f.originAlterRaceAdds = true
	s := outbox.NewSQLiteStore(f.openDB(t), outbox.WithStoreOrigin("svc-a"))
	if err := s.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("scoped EnsureSchema after a concurrent origin-column add: %v", err)
	}
}

// TestSQLiteStore_OriginErrorPathsWrapAndSurface fault-injects the
// origin-only statements: the driver error surfaces with an
// operation-identifying wrap and is never swallowed.
func TestSQLiteStore_OriginErrorPathsWrapAndSurface(t *testing.T) {
	ctx := context.Background()
	newStore := func(t *testing.T) (*fakeSQLite, *outbox.SQLiteStore) {
		f := newFakeSQLite()
		s := outbox.NewSQLiteStore(f.openDB(t), outbox.WithStoreOrigin("svc-a"), outbox.WithStoreParkAfter(2))
		if err := s.EnsureSchema(ctx); err != nil {
			t.Fatalf("EnsureSchema: %v", err)
		}
		return f, s
	}
	t.Run("ProbeOrigin", func(t *testing.T) {
		f, s := newStore(t)
		f.failQueryContains = "name = 'origin'"
		if err := s.EnsureSchema(ctx); !errors.Is(err, errFakeInjected) || !strings.Contains(err.Error(), "add origin") {
			t.Fatalf("EnsureSchema probe error = %v", err)
		}
	})
	t.Run("AddOrigin", func(t *testing.T) {
		f := legacySQLite()
		s := outbox.NewSQLiteStore(f.openDB(t), outbox.WithStoreOrigin("svc-a"))
		f.failExecContains = "ADD COLUMN origin"
		if err := s.EnsureSchema(ctx); !errors.Is(err, errFakeInjected) || !strings.Contains(err.Error(), "add origin") {
			t.Fatalf("EnsureSchema add-column error = %v", err)
		}
	})
	t.Run("EnqueueScoped", func(t *testing.T) {
		f, s := newStore(t)
		f.failQueryContains = "INSERT INTO outbox"
		if err := s.Enqueue(ctx, outbox.Record{ID: "r1", CreatedAt: time.Now()}); !errors.Is(err, errFakeInjected) || !strings.Contains(err.Error(), "enqueue r1") {
			t.Fatalf("scoped Enqueue error = %v", err)
		}
	})
	t.Run("ClaimScoped", func(t *testing.T) {
		f, s := newStore(t)
		f.failQueryContains = "origin IN"
		if _, err := s.Claim(ctx, 1); !errors.Is(err, errFakeInjected) || !strings.Contains(err.Error(), "claim") {
			t.Fatalf("scoped Claim error = %v", err)
		}
	})
	t.Run("ClaimScopedScan", func(t *testing.T) {
		f, s := newStore(t)
		if err := s.Enqueue(ctx, outbox.Record{ID: "r1", Subject: "e", CreatedAt: time.Now()}); err != nil {
			t.Fatalf("seed: %v", err)
		}
		f.corruptCreatedAt = true
		if _, err := s.Claim(ctx, 1); err == nil || !strings.Contains(err.Error(), "claim scan") {
			t.Fatalf("scoped Claim scan error = %v", err)
		}
	})
	t.Run("ParkedCountScoped", func(t *testing.T) {
		f, s := newStore(t)
		f.failQueryContains = "origin IN"
		if _, err := s.ParkedCount(ctx); !errors.Is(err, errFakeInjected) || !strings.Contains(err.Error(), "parked count") {
			t.Fatalf("scoped ParkedCount error = %v", err)
		}
	})
}

// TestWithStoreOrigin_ValidatesAtConstruction pins the boot-time guard: a bad
// origin literal fails when the option is built, with an actionable message,
// not at the first enqueue. A valid or empty one does not panic.
func TestWithStoreOrigin_ValidatesAtConstruction(t *testing.T) {
	bad := map[string]string{
		"too long":   strings.Repeat("x", 129),
		"edge space": " svc",
		"trail nl":   "svc\n",
		"control":    "svc\x00a",
	}
	for name, id := range bad {
		t.Run(name, func(t *testing.T) {
			defer func() {
				p := recover()
				msg, _ := p.(string)
				if !strings.Contains(msg, "WithStoreOrigin") {
					t.Fatalf("WithStoreOrigin(%q) panic = %v, want an actionable WithStoreOrigin message", id, p)
				}
			}()
			outbox.WithStoreOrigin(id)
			t.Fatalf("WithStoreOrigin(%q) did not panic", id)
		})
	}
	for _, ok := range []string{"", "app", "my-app-billing", "app.ctx_1", strings.Repeat("x", 128)} {
		outbox.WithStoreOrigin(ok) // must not panic
	}
	defer func() {
		if recover() == nil {
			t.Fatal("MemStore.ForOrigin accepted a bad origin")
			return
		}
	}()
	outbox.NewMemStore().ForOrigin(" bad")
}

// isoEvent is the event of the multi-relay rig below.
type isoEvent struct {
	ID string    `json:"id"`
	At time.Time `json:"at"`
}

func (e isoEvent) EventName() string     { return "iso.created" }
func (e isoEvent) OccurredAt() time.Time { return e.At }

// claimCounter counts Claim calls so a test can wait until a relay has
// polled the store N times (deterministic "it had its chance to claim").
type claimCounter struct {
	outbox.Store
	claims atomic.Int64
}

func (c *claimCounter) Claim(ctx context.Context, n int) ([]outbox.Record, error) {
	c.claims.Add(1)
	return c.Store.Claim(ctx, n)
}

// startRelay runs a relay over store into pub until the test ends.
func startRelay(t *testing.T, store outbox.Store, pub outbox.RawPublisher) {
	t.Helper()
	r := outbox.NewRelay(store, pub,
		outbox.WithPollInterval(2*time.Millisecond),
		outbox.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); _ = r.Run(ctx) }()
	t.Cleanup(func() { stop(); <-done })
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// TestSQLiteStore_RelayOriginIsolation is the #5734 proof through the REAL
// SQLite store: two relays over one table, each publishing into its OWN
// LocalBus, a subscriber only on the writer's bus. The subscriber-less
// binary's relay runs first and has polled the store several times; the
// writer's record must still be pending, then reach the writer's subscriber.
// Over unscoped stores (the pre-fix behaviour) B's relay takes the record,
// "delivers" it to its empty bus and deletes it, so this test would time out
// waiting for A's delivery.
func TestSQLiteStore_RelayOriginIsolation(t *testing.T) {
	ctx := context.Background()
	f := newFakeSQLite()
	db := f.openDB(t)
	build := func(origin string) *claimCounter {
		s := outbox.NewSQLiteStore(db, outbox.WithStoreOrigin(origin))
		if err := s.EnsureSchema(ctx); err != nil {
			t.Fatalf("EnsureSchema(%s): %v", origin, err)
		}
		return &claimCounter{Store: s}
	}
	storeA, storeB := build("svc-a"), build("svc-b")

	newBus := func(subscribe bool, got *atomic.Int64) outbox.RawPublisher {
		bus := eventbus.New(slog.New(slog.NewTextHandler(io.Discard, nil)))
		reg := eventbus.NewLocalRegistry()
		reg.Register("iso.created", func() eventbus.DomainEvent { return isoEvent{} })
		if subscribe {
			bus.Subscribe("iso.created", func(context.Context, eventbus.DomainEvent) error {
				got.Add(1)
				return nil
			})
		}
		return eventbus.NewLocalRaw(bus, reg)
	}
	var gotA, gotB atomic.Int64
	pubA, pubB := newBus(true, &gotA), newBus(false, &gotB)

	payload, _ := json.Marshal(isoEvent{ID: "e1"})
	if err := storeA.Enqueue(ctx, outbox.Record{ID: "iso-1", Subject: "iso.created", Payload: payload, CreatedAt: time.Now()}); err != nil {
		t.Fatalf("A Enqueue: %v", err)
	}

	// B's relay first: it must poll (have its chance to steal) and leave the row.
	startRelay(t, storeB, pubB)
	waitUntil(t, "B's relay to poll the store several times", func() bool { return storeB.claims.Load() >= 5 })
	f.mu.Lock()
	pending := len(f.rows)
	f.mu.Unlock()
	if pending != 1 {
		t.Fatalf("%d row(s) pending after B's relay polled, want 1: B's relay claimed (and deleted) A's record", pending)
	}

	// Then A's relay delivers it to A's subscriber and the row is deleted.
	startRelay(t, storeA, pubA)
	waitUntil(t, "A's subscriber to receive the event", func() bool { return gotA.Load() >= 1 })
	waitUntil(t, "the delivered row to be deleted", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(f.rows) == 0
	})
	if gotA.Load() != 1 || gotB.Load() != 0 {
		t.Fatalf("deliveries A=%d B=%d, want exactly 1 and 0", gotA.Load(), gotB.Load())
	}
}

// TestSQLiteStore_ScopedStatementsReleaseTheirConnection pins a leak the live
// SQLite e2e caught: the generated SQLite pool has ONE connection
// (SetMaxOpenConns(1), single-writer), so any scoped statement that leaves a
// result set open starves the next statement. Every scoped read (claim,
// parked count) is repeated on a one-connection pool under a short deadline.
func TestSQLiteStore_ScopedStatementsReleaseTheirConnection(t *testing.T) {
	f := newFakeSQLite()
	db := f.openDB(t)
	db.SetMaxOpenConns(1)
	s := outbox.NewSQLiteStore(db, outbox.WithStoreOrigin("svc-a"), outbox.WithStoreParkAfter(2))
	if err := s.EnsureSchema(t.Context()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := s.Enqueue(ctx, outbox.Record{ID: "r1", Subject: "e", CreatedAt: time.Now()}); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	for i := range 3 {
		if _, err := s.Claim(ctx, 1); err != nil {
			t.Fatalf("Claim %d on a one-connection pool: %v", i, err)
		}
		if _, err := s.ParkedCount(ctx); err != nil {
			t.Fatalf("ParkedCount %d on a one-connection pool: %v", i, err)
		}
	}
}
