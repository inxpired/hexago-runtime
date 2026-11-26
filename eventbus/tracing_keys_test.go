package eventbus

import (
	"sort"
	"testing"

	"github.com/nats-io/nats.go"
)

// TestNATSHeaderCarrier_Keys pins natsHeaderCarrier.Keys() — the
// propagation.TextMapCarrier method propagators rarely call (so the
// round-trip integration tests never reach it): it must return every
// header name present, and an empty slice (not nil-deref) for an empty
// carrier.
func TestNATSHeaderCarrier_Keys(t *testing.T) {
	c := natsHeaderCarrier(nats.Header{
		"Traceparent": {"00-abc-def-01"},
		"X-Tenant":    {"acme"},
		"Baggage":     {"k=v"},
	})
	got := c.Keys()
	sort.Strings(got)
	want := []string{"Baggage", "Traceparent", "X-Tenant"}
	if len(got) != len(want) {
		t.Fatalf("Keys() = %v; want the 3 header names %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("Keys()[%d] = %q; want %q (full: %v)", i, got[i], want[i], got)
		}
	}

	if k := natsHeaderCarrier(nats.Header{}).Keys(); len(k) != 0 {
		t.Errorf("empty carrier Keys() = %v; want empty", k)
	}
}
