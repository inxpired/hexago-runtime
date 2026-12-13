package idempotency

import (
	"os"
	"strings"
	"testing"
)

// TestDocs_NATSRedeliveryClaimsAreQualified pins the NATS redelivery wording: under
// NATSConfig.JetStream (--delivery jetstream) the durable
// consumers DO redeliver (nak, AckWait expiry), so any package doc that says
// NATSBus "never redelivers" must qualify it as the core-NATS mode, and the
// JetStream header must not still call the subscribe side a follow-on.
func TestDocs_NATSRedeliveryClaimsAreQualified(t *testing.T) {
	read := func(p string) string {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read %s: %v", p, err)
		}
		var words []string
		for w := range strings.FieldsSeq(string(b)) {
			if w != "//" {
				words = append(words, w)
			}
		}
		return strings.Join(words, " ")
	}
	// The package doc specifically: the sentence must say it holds "on core NATS".
	pkgDoc := read("idempotency.go")
	if i := strings.Index(pkgDoc, "never redelivers a wire message on its own"); i >= 0 {
		window := pkgDoc[max(0, i-400):min(len(pkgDoc), i+400)]
		if !strings.Contains(window, "JetStream") {
			t.Errorf("package doc: unqualified at-most-once claim near %q", window)
		}
	}
	// ConsumerWrap's sibling EventNamePlusFn doc.
	ev := read("eventbus.go")
	if i := strings.Index(ev, "never redelivers a wire message on its own"); i >= 0 {
		window := ev[max(0, i-300):min(len(ev), i+300)]
		if !strings.Contains(window, "JetStream") {
			t.Errorf("EventNamePlusFn doc: unqualified at-most-once claim near %q", window)
		}
	}
	js := read("../eventbus/jetstream.go")
	if strings.Contains(js, "is the follow-on PR-9") {
		t.Error("runtime/eventbus/jetstream.go header still calls the PR-9 subscribe side a follow-on")
	}
}
