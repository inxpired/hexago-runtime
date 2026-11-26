package redisstore_test

// redisstore_named_test.go — ConsumerWrapNamed over the Redis store
// (#5429): two sibling handlers on one event, sharing the store and a key
// function, each run once per event, and each sibling's recording lives
// under its own name-prefixed Redis key.

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/eventbus"
	"github.com/inxpired/hexago-runtime/idempotency"
)

func TestStore_ConsumerWrapNamed_SiblingsEachRunOnce(t *testing.T) {
	s, mr, _ := newTestStore(t)
	keyFn := func(context.Context, eventbus.DomainEvent) string { return "user.registered:u1" }
	bus := eventbus.New(nil)
	counts := map[string]int{}
	for _, name := range []string{"read-model", "welcome-email"} {
		bus.Subscribe("user.registered", idempotency.ConsumerWrapNamed(name, s, keyFn, time.Hour,
			func(context.Context, eventbus.DomainEvent) error { counts[name]++; return nil }))
	}
	for i := range 3 {
		if err := bus.Publish(context.Background(), twoPhaseEvent{}); err != nil {
			t.Fatalf("publish %d: %v", i, err)
		}
	}
	if counts["read-model"] != 1 || counts["welcome-email"] != 1 {
		t.Fatalf("counts = %v; want each sibling to run exactly once over three deliveries", counts)
	}
	for _, name := range []string{"read-model", "welcome-email"} {
		if v, _ := mr.Get("idem:" + name + "\x00user.registered:u1"); !strings.HasPrefix(v, "C:") {
			t.Errorf("%s: stored value %q under its named key; want a completed C: record", name, v)
		}
	}
	if mr.Exists("idem:user.registered:u1") {
		t.Error("an un-prefixed key was written; the named wraps must not touch ConsumerWrap's key space")
	}
}
