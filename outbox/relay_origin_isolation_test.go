package outbox

// relay_origin_isolation_test.go — the executed multi-relay proof of the
// #5734 fix: several per-context binaries run one relay each over ONE
// shared outbox table, each publishing into ITS OWN in-process bus. Before
// origin scoping, a relay claimed any binary's record and deleted it after
// "delivering" it to a bus with no subscriber for it, so the record was lost
// (to the writer's own subscribers too). With origin-scoped stores a relay
// only claims its own binary's records.
//
// Every case here drives two REAL relays (each with its own LocalBus and a
// project-wide-style registry that decodes every event), over two views of
// one MemStore, deterministically (drainAll, no goroutines), in BOTH drain
// orders. The unscoped case pins the documented claim-everything behaviour,
// which is also the red evidence for the isolation: the identical rig over
// unscoped stores loses the record.

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/eventbus"
)

// isoNode is one binary of the rig: its store view, its own bus, its relay
// and a count of the events its (optional) subscriber received.
type isoNode struct {
	name  string
	store *MemStore
	relay *Relay
	got   int
}

// newIsoNode builds one binary: a relay over store publishing into a fresh
// LocalBus whose registry decodes the event (as the generated project-wide
// registry does); subscribe controls whether any handler is registered on
// that bus.
func newIsoNode(name string, store *MemStore, subscribe bool) *isoNode {
	n := &isoNode{name: name, store: store}
	bus := eventbus.New(silentLogger())
	reg := eventbus.NewLocalRegistry()
	reg.Register("substrate.test", func() eventbus.DomainEvent { return substrateTestEvent{} })
	if subscribe {
		bus.Subscribe("substrate.test", func(_ context.Context, _ eventbus.DomainEvent) error {
			n.got++
			return nil
		})
	}
	n.relay = NewRelay(store, eventbus.NewLocalRaw(bus, reg),
		WithLogger(silentLogger()), WithRequeueBackoff(0, 0), WithOrderingHold(0))
	return n
}

// pending reports how many undelivered rows the backing still holds.
func isoPending(s *MemStore) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, r := range s.rows {
		if !r.delivered {
			n++
		}
	}
	return n
}

func isoEnqueue(t *testing.T, s *MemStore, id string) {
	t.Helper()
	payload, err := json.Marshal(substrateTestEvent{ID: id})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := s.Enqueue(context.Background(), Record{ID: id, Subject: "substrate.test", Payload: payload, CreatedAt: time.Now()}); err != nil {
		t.Fatalf("Enqueue %s: %v", id, err)
	}
}

// TestRelayOriginIsolation_NoRecordLossAcrossBinaries is the #5734
// deterministic repro. Binary A (the writer) subscribes to its own event;
// binary B has no subscriber. B's relay drains FIRST (the order that used to
// lose the record), then A's.
func TestRelayOriginIsolation_NoRecordLossAcrossBinaries(t *testing.T) {
	for _, order := range []string{"b-first", "a-first"} {
		t.Run(order, func(t *testing.T) {
			ctx := context.Background()
			base := NewMemStore()
			a := newIsoNode("a", base.ForOrigin("a"), true)
			b := newIsoNode("b", base.ForOrigin("b"), false)
			isoEnqueue(t, a.store, "iso-0001")

			first, second := b, a
			if order == "a-first" {
				first, second = a, b
			}
			first.relay.drainAll(ctx)
			if first == b {
				if got := isoPending(base); got != 1 {
					t.Fatalf("B's relay drained and %d record(s) remain pending, want 1: B claimed (and deleted) A's record", got)
				}
			}
			second.relay.drainAll(ctx)

			if a.got != 1 {
				t.Fatalf("A's subscriber received %d event(s), want exactly 1 (the record was lost or duplicated)", a.got)
			}
			if got := isoPending(base); got != 0 {
				t.Fatalf("%d record(s) still pending after both relays drained, want 0 (delivered then deleted)", got)
			}
			if b.got != 0 {
				t.Fatalf("B received %d event(s), want 0 (it has no subscriber)", b.got)
			}
		})
	}
}

// TestRelayOriginIsolation_UnscopedStoresStillClaimEverything pins the
// documented unscoped semantic (today's behaviour, kept for a project that
// only bumps hexago): over UNSCOPED views the same rig loses the record when
// the subscriber-less binary drains first. This is the red evidence for the
// scoped test above: remove the origin filter and that test degrades to this
// outcome.
func TestRelayOriginIsolation_UnscopedStoresStillClaimEverything(t *testing.T) {
	ctx := context.Background()
	base := NewMemStore()
	a := newIsoNode("a", base.ForOrigin(""), true)
	b := newIsoNode("b", base.ForOrigin(""), false)
	isoEnqueue(t, a.store, "iso-0002")

	b.relay.drainAll(ctx)
	a.relay.drainAll(ctx)

	if a.got != 0 {
		t.Fatalf("unscoped A received %d event(s), want 0: the documented claim-everything behaviour lets B take the record", a.got)
	}
	if got := isoPending(base); got != 0 {
		t.Fatalf("%d record(s) pending, want 0: B delivered it to its subscriber-less bus and deleted it", got)
	}
}

// TestRelayOriginIsolation_MixedDeploymentLegacyRowDrainsOnce covers the
// rolling-upgrade window: a record written by an unscoped (not yet upgraded)
// binary is claimable by a scoped relay, so pending rows at upgrade time
// drain exactly once and nothing is stranded.
func TestRelayOriginIsolation_MixedDeploymentLegacyRowDrainsOnce(t *testing.T) {
	ctx := context.Background()
	base := NewMemStore()
	isoEnqueue(t, base, "iso-legacy") // unscoped writer: no origin stamped
	a := newIsoNode("a", base.ForOrigin("a"), true)

	a.relay.drainAll(ctx)

	if a.got != 1 || isoPending(base) != 0 {
		t.Fatalf("scoped relay: got=%d pending=%d, want the legacy record delivered once and deleted", a.got, isoPending(base))
	}
}
