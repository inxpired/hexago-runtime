package outboxtest

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/outbox"
)

// TestHostLoad_ReadsLoadavgOrReportsNA pins the failure diagnostic Run
// logs (#4627): on a host with /proc/loadavg it is that file's single
// trimmed line (five whitespace-separated fields), elsewhere the literal
// "n/a" — never empty, never an error.
func TestHostLoad_ReadsLoadavgOrReportsNA(t *testing.T) {
	got := hostLoad()
	if got == "" {
		t.Fatal("hostLoad returned an empty string; want the loadavg line or \"n/a\"")
	}
	if _, err := os.Stat("/proc/loadavg"); err != nil {
		if got != "n/a" {
			t.Fatalf("no /proc/loadavg on this host: hostLoad = %q, want \"n/a\"", got)
		}
		return
	}
	if strings.ContainsAny(got, "\n\r") || strings.TrimSpace(got) != got {
		t.Fatalf("hostLoad = %q, want a single trimmed line", got)
	}
	if n := len(strings.Fields(got)); n != 5 {
		t.Fatalf("hostLoad = %q has %d fields, want the 5 of /proc/loadavg", got, n)
	}
}

// TestRun_MemStoreSatisfiesContract proves two things at once: the
// in-memory reference store passes the exported contract suite, and the
// suite itself is executable (its teeth are the distilled MemStore
// behaviors, so a suite bug shows up here before any adapter runs it).
func TestRun_MemStoreSatisfiesContract(t *testing.T) {
	Run(t, Harness{
		NewStore: func(_ *testing.T, ttl time.Duration) outbox.Store {
			return outbox.NewMemStore(outbox.WithLeaseTTL(ttl))
		},
		WithTx: func(ctx context.Context, s outbox.Store, fn func(ctx context.Context) error) error {
			return s.(*outbox.MemStore).WithTx(ctx, fn)
		},
		NewParkingStore: func(_ *testing.T, ttl time.Duration, parkAfter int) outbox.Store {
			return outbox.NewMemStore(outbox.WithLeaseTTL(ttl), outbox.WithParkAfter(parkAfter))
		},
		NewScopedStores: func(_ *testing.T, ttl time.Duration, parkAfter int, originA, originB string) (outbox.Store, outbox.Store, outbox.Store) {
			opts := []outbox.MemOption{outbox.WithLeaseTTL(ttl)}
			if parkAfter > 0 {
				opts = append(opts, outbox.WithParkAfter(parkAfter))
			}
			base := outbox.NewMemStore(opts...)
			return base.ForOrigin(originA), base.ForOrigin(originB), base
		},
		RequireScoped: true,
	})
}

// TestOriginRequirementError pins B1(b): a harness that demands the origin
// teeth must FAIL when it supplies no scoped stores, or when fewer teeth ran
// than the suite defines, and never when it did not ask for them.
func TestOriginRequirementError(t *testing.T) {
	scoped := func(*testing.T, time.Duration, int, string, string) (outbox.Store, outbox.Store, outbox.Store) {
		return nil, nil, nil
	}
	cases := []struct {
		name    string
		h       Harness
		ran     int
		wantMsg string // substring; "" = satisfied
	}{
		{"not required, none supplied", Harness{}, 0, ""},
		{"required, none supplied", Harness{RequireScoped: true}, 0, "NewScopedStores is nil"},
		{"required, supplied, all ran", Harness{RequireScoped: true, NewScopedStores: scoped}, originTeethCore, ""},
		{"required, supplied, one skipped", Harness{RequireScoped: true, NewScopedStores: scoped}, originTeethCore - 1, "teeth ran"},
		{"required, supplied, none ran", Harness{RequireScoped: true, NewScopedStores: scoped}, 0, "teeth ran"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := originRequirementError(c.h, c.ran)
			if (c.wantMsg == "") != (got == "") || !strings.Contains(got, c.wantMsg) {
				t.Fatalf("originRequirementError = %q, want a message containing %q", got, c.wantMsg)
			}
		})
	}
}
