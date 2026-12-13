package outbox

import (
	"os"
	"strings"
	"testing"
)

// readGodoc returns a source file's text with comment markers and line
// breaks collapsed to single spaces, so a phrase pinned here matches
// however the comment is wrapped.
func readGodoc(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var words []string
	for w := range strings.FieldsSeq(string(b)) {
		if w != "//" {
			words = append(words, w)
		}
	}
	return strings.Join(words, " ")
}

// TestDocs_RecordIDIsNotAConsumerDedupKey pins the rule that Record.ID reaches
// the wire only as the Nats-Msg-Id publish header (JetStream's broker-side
// dedup); the subscribe side never hands it to a handler, so the package
// must not tell operators it is "the natural dedup key" — that sent them
// to EventNamePlusFn over an entity id, which drops a genuine second
// update of the same entity. The package doc must carry the
// occurrence-not-entity warning instead.
func TestDocs_RecordIDIsNotAConsumerDedupKey(t *testing.T) {
	for _, f := range []string{"doc.go", "outbox.go"} {
		if txt := readGodoc(t, f); strings.Contains(txt, "natural dedup key") {
			t.Errorf("%s still calls Record.ID the natural dedup key; a consumer never sees it (#5146)", f)
		}
	}
	pkg := readGodoc(t, "doc.go")
	for _, want := range []string{
		"is NOT a key a consumer can dedup on",
		"identify the event OCCURRENCE, not the entity",
	} {
		if !strings.Contains(pkg, want) {
			t.Errorf("doc.go lacks the #5146 consumer-key guidance %q", want)
		}
	}
	if rec := readGodoc(t, "outbox.go"); strings.Contains(rec, "so an idempotent consumer collapses it") {
		t.Error("outbox.go Record.ID doc still says a consumer dedups on the ID (#5146)")
	}
}

// TestDocs_NoStaleFutureWorkOrRetentionGCClaims pins that the package
// docs called the RawPublisher transports, the --delivery wiring and
// JetStream future work (all shipped in eventbus and the
// generated composition root), and said CreatedAt drives a retention GC
// that prunes rows — there is none, MarkDelivered deletes, and a parked
// row is never deleted. An operator reading the old text assumed parked
// rows age out and let the table grow unnoticed.
func TestDocs_NoStaleFutureWorkOrRetentionGCClaims(t *testing.T) {
	stale := map[string][]string{
		"doc.go":        {"later PR", "follow-on PR", "PR-1: the store-agnostic core"},
		"outbox.go":     {"later PR", "retention GC window", "prunes delivered rows"},
		"memstore.go":   {"later PR"},
		"enqueuebus.go": {"later PR"},
	}
	for f, phrases := range stale {
		txt := readGodoc(t, f)
		for _, p := range phrases {
			if strings.Contains(txt, p) {
				t.Errorf("%s still says %q (#5437)", f, p)
			}
		}
	}
	pkg := readGodoc(t, "doc.go")
	for _, want := range []string{
		"Nothing prunes the outbox by age",
		"is never served again and is never deleted either",
	} {
		if !strings.Contains(pkg, want) {
			t.Errorf("doc.go lacks the #5437 retention statement %q", want)
		}
	}
}
