package grpcserver

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// TestWritePortFile_NonTCPListener pins the contract — mirrored from
// server.writePortFile — that a listener whose Addr() is not
// a *net.TCPAddr (e.g. a Unix socket) is a no-op for port-file writing.
// Port files are a TCP-only coordination affordance; a non-TCP listener
// must not panic and must not produce a file. The grpcserver
// implementation is a byte-for-byte mirror of the http one (kept
// duplicated so generated projects without grpc never pull this
// package); the tests are mirrored too.
func TestWritePortFile_NonTCPListener(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "s.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("unix listen: %v", err)
	}
	defer l.Close() // #nosec G307 -- test cleanup; close error not actionable.

	pf := filepath.Join(dir, "out.port")
	t.Setenv("HEXAGO_PORT_FILE_GRPC", pf)

	writePortFile(l, discardLogger(), "grpc")

	if _, err := os.Stat(pf); !os.IsNotExist(err) {
		t.Fatalf("port file should NOT exist for non-TCP listener; stat err: %v", err)
	}
}

// TestWritePortFile_WriteFails pins that an unwritable target path
// causes writePortFile to log Warn and return without propagating the
// error. The port file is coordination convenience, not load-bearing
// for serving gRPC traffic — a misconfigured path must not crash the
// server boot. Force the failure by pointing at a path under a
// non-existent subdirectory; os.WriteFile returns ENOENT.
func TestWritePortFile_WriteFails(t *testing.T) {
	dir := t.TempDir()
	pf := filepath.Join(dir, "does-not-exist", "out.port")
	t.Setenv("HEXAGO_PORT_FILE_GRPC", pf)

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("tcp listen: %v", err)
	}
	defer l.Close() // #nosec G307 -- test cleanup; close error not actionable.

	writePortFile(l, discardLogger(), "grpc")

	if _, err := os.Stat(pf); !os.IsNotExist(err) {
		t.Fatalf("port file must not exist after write-failure; stat err: %v", err)
	}
}

// TestWritePortFile_RenameFails pins that a failed os.Rename also
// takes the Warn-and-return path AND best-effort cleans up the leaked
// unique temp file. Force the rename failure by making the target path
// an existing non-empty directory — Linux rename(2) fails with ENOTEMPTY.
// The temp-file cleanup matters because a misconfigured server would
// otherwise slowly accumulate orphan temp files in the operator's
// coordination dir.
func TestWritePortFile_RenameFails(t *testing.T) {
	dir := t.TempDir()
	pf := filepath.Join(dir, "target")
	if err := os.Mkdir(pf, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(pf, "blocker.txt"), []byte("x"), 0o644); err != nil {
		t.Fatalf("write blocker: %v", err)
	}
	t.Setenv("HEXAGO_PORT_FILE_GRPC", pf)

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("tcp listen: %v", err)
	}
	defer l.Close() // #nosec G307 -- test cleanup; close error not actionable.

	writePortFile(l, discardLogger(), "grpc")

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
// two goroutines concurrently and verifies that after both finish, exactly
// one port file exists and no orphan temp files remain. Unique temp names
// prevent one writer's truncate+write from corrupting another's in-flight
// temp — the standard atomic-write guarantee.
func TestWritePortFile_UniqueTempNames(t *testing.T) {
	dir := t.TempDir()
	pf := filepath.Join(dir, "out.port")
	t.Setenv("HEXAGO_PORT_FILE_GRPC", pf)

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
	go func() { defer wg.Done(); writePortFile(l1, discardLogger(), "grpc") }()
	go func() { defer wg.Done(); writePortFile(l2, discardLogger(), "grpc") }()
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
