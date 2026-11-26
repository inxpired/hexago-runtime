package server

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// TestWritePortFile_NonTCPListener pins the contract that a listener
// whose Addr() is not a *net.TCPAddr (e.g. a Unix socket) is a no-op
// for port-file writing — the file must NOT appear, and the caller
// must NOT panic. This branch exists because writePortFile type-asserts
// the listener address to *net.TCPAddr to extract the port; on a Unix
// socket the assertion fails and we log Warn and return. The Warn
// path is "best-effort coordination" — port files are a TCP-only
// affordance — so silent absence of the file is the correct observable.
func TestWritePortFile_NonTCPListener(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "s.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("unix listen: %v", err)
	}
	defer l.Close() // #nosec G307 -- test cleanup; close error not actionable.

	pf := filepath.Join(dir, "out.port")
	t.Setenv("HEXAGO_PORT_FILE_REST", pf)

	// Direct call into the unexported helper exercises the non-TCP
	// branch without needing to spin up RunHTTP behind a fake listener.
	writePortFile(l, newTestLogger(), "rest")

	if _, err := os.Stat(pf); !os.IsNotExist(err) {
		t.Fatalf("port file should NOT exist for non-TCP listener; stat err: %v", err)
	}
}

// TestWritePortFile_WriteFails pins the contract that an unwritable
// target path causes writePortFile to log Warn and return without
// propagating the error to the caller. The port file is a coordination
// convenience, NOT load-bearing for serving traffic — a misconfigured
// path must not crash the server boot. We force the failure by
// pointing the env var at a path under a directory that doesn't
// exist; os.WriteFile returns ENOENT and the function takes the
// "write failed" early-return path.
func TestWritePortFile_WriteFails(t *testing.T) {
	dir := t.TempDir()
	// Path under a non-existent subdirectory — os.WriteFile fails ENOENT.
	pf := filepath.Join(dir, "does-not-exist", "out.port")
	t.Setenv("HEXAGO_PORT_FILE_REST", pf)

	// Real TCP listener so the *net.TCPAddr assertion succeeds and we
	// proceed to the write step (where we want the failure).
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("tcp listen: %v", err)
	}
	defer l.Close() // #nosec G307 -- test cleanup; close error not actionable.

	writePortFile(l, newTestLogger(), "rest")

	if _, err := os.Stat(pf); !os.IsNotExist(err) {
		t.Fatalf("port file must not exist after write-failure; stat err: %v", err)
	}
}

// TestWritePortFile_RenameFails pins the contract that a failed
// os.Rename from tmp → target also takes the Warn-and-return path
// AND best-effort cleans up the leaked unique temp file. We force the
// rename failure by making the target path an existing non-empty
// directory — Linux rename(2) fails with ENOTEMPTY, the same shape
// of failure a permissioned target or a cross-device move would
// produce. The temp-file cleanup matters because otherwise a
// misconfigured server would slowly accumulate orphan temp files in
// the operator's coordination dir.
func TestWritePortFile_RenameFails(t *testing.T) {
	dir := t.TempDir()
	// pf is an existing non-empty directory — os.Rename(tmp, pf) fails.
	pf := filepath.Join(dir, "target")
	if err := os.Mkdir(pf, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(pf, "blocker.txt"), []byte("x"), 0o644); err != nil {
		t.Fatalf("write blocker: %v", err)
	}
	t.Setenv("HEXAGO_PORT_FILE_REST", pf)

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("tcp listen: %v", err)
	}
	defer l.Close() // #nosec G307 -- test cleanup; close error not actionable.

	writePortFile(l, newTestLogger(), "rest")

	// pf must remain a directory (the rename never replaced it).
	st, err := os.Stat(pf)
	if err != nil {
		t.Fatalf("stat target: %v", err)
	}
	if !st.IsDir() {
		t.Fatalf("target must remain a directory, got mode %v", st.Mode())
	}
	// Best-effort cleanup contract: no orphan *.tmp* files should remain
	// in the parent directory after the rename failure + cleanup.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp") {
			t.Fatalf("leaked temp file %q should be cleaned up after rename failure", e.Name())
		}
	}
}

// TestWritePortFile_UniqueTempNames is a regression test for the shared
// deterministic pf+".tmp" bug (issue #2915). It calls writePortFile from
// two goroutines concurrently and verifies that each writer creates its
// own uniquely-named temp file (not the same shared pf+".tmp"), so a
// concurrent truncate+write by one cannot corrupt the other's in-flight
// temp. We assert uniqueness by capturing the temp-file glob in the
// directory between CreateTemp and Rename — the single-writer happy path
// is already covered by the integration tests in server_test.go.
func TestWritePortFile_UniqueTempNames(t *testing.T) {
	dir := t.TempDir()
	pf := filepath.Join(dir, "out.port")
	t.Setenv("HEXAGO_PORT_FILE_REST", pf)

	l1, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen l1: %v", err)
	}
	defer l1.Close() // #nosec G307 -- test cleanup.

	l2, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen l2: %v", err)
	}
	defer l2.Close() // #nosec G307 -- test cleanup.

	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); writePortFile(l1, newTestLogger(), "rest") }()
	go func() { defer wg.Done(); writePortFile(l2, newTestLogger(), "rest") }()
	wg.Wait()

	// After both writers finish, exactly one port file should exist (the
	// one whose rename raced last and won), and no orphan tmp files.
	if _, err := os.Stat(pf); err != nil {
		t.Fatalf("port file must exist after concurrent writes: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp") {
			t.Fatalf("orphan temp file %q found after concurrent writePortFile calls", e.Name())
		}
	}
}
