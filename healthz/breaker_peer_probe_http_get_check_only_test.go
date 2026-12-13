package healthz

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/inxpired/hexago-runtime/resilience"
)

// breaker_peer_probe_http_get_check_only_test.go — HTTPGetCheck wrapped EVERY
// peer-URL-file read error in noTargetError, so a file the service cannot
// read (wrong permissions) or a path that is a directory matched
// ErrNoProbeTarget, and BreakerCheckWithPeerProbe closed the breaker with
// the orchestrator-deadlock synthetic success every cooldown: the misconfiguration was
// silent and the peer was never probed. Only "not announced yet" — the
// file does not exist, or is empty — is "no target".

// peerFileCase arranges HEXAGO_PEER_URL_FILE_LEDGER for one case.
type peerFileCase struct {
	name     string
	setup    func(t *testing.T) string // returns the path the env var names
	noTarget bool
}

func peerFileCases() []peerFileCase {
	return []peerFileCase{
		{"missing file", func(t *testing.T) string {
			return filepath.Join(t.TempDir(), "not-written-yet")
		}, true},
		{"empty file", func(t *testing.T) string {
			p := filepath.Join(t.TempDir(), "ledger.url")
			if err := os.WriteFile(p, []byte("  \n"), 0o600); err != nil {
				t.Fatal(err)
			}
			return p
		}, true},
		{"unreadable file", func(t *testing.T) string {
			if os.Geteuid() == 0 {
				t.Skip("root reads a mode-0000 file")
			}
			p := filepath.Join(t.TempDir(), "ledger.url")
			if err := os.WriteFile(p, []byte("http://127.0.0.1:1/healthz"), 0o000); err != nil {
				t.Fatal(err)
			}
			return p
		}, false},
		{"directory", func(t *testing.T) string {
			return t.TempDir()
		}, false},
	}
}

func TestHTTPGetCheck_OnlyAnUnannouncedPeerFileIsNoTarget(t *testing.T) {
	for _, tc := range peerFileCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HEXAGO_PEER_URL_FILE_LEDGER", tc.setup(t))
			err := HTTPGetCheck("ledger-liveness", nil, "").Probe(context.Background())
			if err == nil {
				t.Fatal("probe = nil, want an error")
			}
			if got := errors.Is(err, ErrNoProbeTarget); got != tc.noTarget {
				t.Fatalf("errors.Is(%v, ErrNoProbeTarget) = %v, want %v", err, got, tc.noTarget)
			}
		})
	}
}

func TestBreakerCheckWithPeerProbe_MisconfiguredPeerFileIsAFailedProbe(t *testing.T) {
	for _, tc := range peerFileCases() {
		t.Run(tc.name, func(t *testing.T) {
			_ = captureWarn(t)
			t.Setenv("HEXAGO_PEER_URL_FILE_LEDGER", tc.setup(t))
			b := trippedBreaker(t)
			probe := HTTPGetCheck("ledger-liveness", nil, "").Probe
			err := BreakerCheckWithPeerProbe("ledger", b, probe).Probe(context.Background())
			if tc.noTarget {
				if err != nil || b.State() != resilience.StateClosed {
					t.Fatalf("unannounced peer: err=%v state=%v, want nil / Closed (#1037 synthetic success)", err, b.State())
				}
				return
			}
			if err == nil || b.State() != resilience.StateOpen {
				t.Fatalf("misconfigured peer file: err=%v state=%v, want a failed probe / Open — never a synthetic success", err, b.State())
			}
		})
	}
}
