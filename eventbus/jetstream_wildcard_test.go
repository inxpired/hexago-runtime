package eventbus

// jetstream_wildcard_test.go — #5572: provisioning unions the existing
// stream's subjects with the bus's own (#5417). The union de-duplicated
// exact strings only, so a stream an operator widened by hand to a
// wildcard covering the bus's subjects (`nats stream edit --subjects
// "orders.>"`) got ["orders.>", "orders.placed"] on the next boot, which
// nats-server rejects as overlapping: the boot failed.

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

func TestSubjectCovers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		pattern, subject string
		want             bool
	}{
		{"orders.placed", "orders.placed", true},
		{"orders.placed", "orders.shipped", false},
		{"orders.>", "orders.placed", true},
		{"orders.>", "orders.placed.v2", true},
		{"orders.>", "orders", false}, // > needs at least one token
		{"orders.*", "orders.placed", true},
		{"orders.*", "orders.placed.v2", false},
		{"orders.*", "orders", false},
		{"*.placed", "orders.placed", true},
		{"*.placed", "orders.shipped", false},
		{">", "orders.placed", true},
		{">", "orders", true},
		{"*", "orders", true},
		{"*", "orders.placed", false},
		{"orders.*.v2", "orders.placed.v2", true},
		{"orders.*.v2", "orders.placed.v3", false},
		{"orders.placed", "orders.>", false}, // a literal never covers a wildcard
		{"orders.>", "orders.*", true},
		{"orders.*", "orders.>", false},
		{"orders.>", "orders.>", true},
		{"orders", "orders.placed", false},
		{"orders.placed.v2", "orders.placed", false},
	} {
		if got := subjectCovers(tc.pattern, tc.subject); got != tc.want {
			t.Errorf("subjectCovers(%q, %q) = %v, want %v", tc.pattern, tc.subject, got, tc.want)
		}
	}
}

func TestUnionSubjects_SkipsSubjectsAWildcardAlreadyCovers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		existing, local, want []string
	}{
		{[]string{"orders.>"}, []string{"orders.placed", "orders.shipped"}, []string{"orders.>"}},
		{[]string{"orders.*"}, []string{"orders.placed", "orders.placed.v2"}, []string{"orders.*", "orders.placed.v2"}},
		{[]string{"a.b"}, []string{"a.b", "c.d"}, []string{"a.b", "c.d"}},
		{nil, []string{"a.b"}, []string{"a.b"}},
		{[]string{">"}, []string{"a.b", "c"}, []string{">"}},
	} {
		if got := unionSubjects(tc.existing, tc.local); !slices.Equal(got, tc.want) {
			t.Errorf("unionSubjects(%v, %v) = %v, want %v", tc.existing, tc.local, got, tc.want)
		}
	}
}

// TestNewNATS_JetStream_OperatorWildcardCoversTheBusSubjects is the
// reproduction from #5572: a stream pre-created with ["orders.>"], then a
// bus declaring ["orders.placed"]. The boot used to fail with
// `subject "orders.>" overlaps with "orders.placed"`.
func TestNewNATS_JetStream_OperatorWildcardCoversTheBusSubjects(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()

	admin := jsAdmin(t, url)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := admin.CreateStream(ctx, jetstream.StreamConfig{Name: "w", Subjects: []string{"orders.>"}}); err != nil {
		t.Fatalf("pre-create stream: %v", err)
	}

	bus, err := NewNATS(newSilentLogger(), NATSConfig{
		URL:       url,
		JetStream: &JetStreamConfig{Stream: "w", Subjects: []string{"orders.placed"}},
	}, NewLocalRegistry())
	if err != nil {
		t.Fatalf("NewNATS over an operator-widened stream: %v", err)
	}
	defer func() { _ = bus.Close() }()

	if info := streamInfo(t, url, "w"); !slices.Equal(info.Config.Subjects, []string{"orders.>"}) {
		t.Fatalf("stream subjects = %v, want the operator's [orders.>] kept as is", info.Config.Subjects)
	}
	if err := bus.PublishRaw(context.Background(), "orders.placed", []byte(`{}`), nil); err != nil {
		t.Fatalf("PublishRaw to a subject the wildcard captures: %v", err)
	}
	if info := streamInfo(t, url, "w"); info.State.Msgs != 1 {
		t.Fatalf("stream holds %d messages, want the one published", info.State.Msgs)
	}
}
