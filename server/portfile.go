package server

import (
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// writePortFile implements the HEXAGO_PORT_FILE_<UPPER_LABEL> coordination
// protocol used by CI / dev tooling to discover the kernel-assigned port
// of a server bound to ":0" — without regex-parsing the JSON log.
//
// Lookup order: the env var is consulted twice — first with the
// uppercase label suffix (the documented form, e.g. HEXAGO_PORT_FILE_REST),
// then with the as-given lowercase form (e.g. HEXAGO_PORT_FILE_rest). The
// lowercase fallback exists because env-var lookups are case-sensitive on
// Linux; without the fallback, a user's lowercase variable would silently
// no-op.
//
// Atomicity: writes happen via a unique temp-file + rename pattern.
// os.CreateTemp is used to generate a process-unique name in the same
// directory as the target, so each writer's temp is distinct. A concurrent
// reader can never observe a torn write (bytes can only ever be the
// previous complete contents OR the new complete contents). Two procs
// sharing the same path still race on which one's rename wins, but
// neither will ever expose a half-written file — because the temp files
// themselves are unique, one writer's truncate+write cannot interleave
// with another's.
//
// A bare `HEXAGO_PORT_FILE` (no label suffix) is intentionally a no-op —
// labels disambiguate transports in mixed REST + htmx + grpc deployments,
// and accepting a bare form would invite ambiguity about which transport
// owns the file. To get a port file for transport "rest", set
// HEXAGO_PORT_FILE_REST (or HEXAGO_PORT_FILE_rest).
//
// Failures (bad listener type, unwritable path, rename fail) are logged
// as Warn, not propagated — the port file is a coordination convenience,
// not load-bearing for serving traffic.
func writePortFile(listener net.Listener, logger *slog.Logger, label string) {
	pf := os.Getenv("HEXAGO_PORT_FILE_" + strings.ToUpper(label))
	if pf == "" {
		// Lowercase fallback so HEXAGO_PORT_FILE_rest (Linux is
		// case-sensitive) doesn't silently no-op for users who copy-
		// paste the label suffix in its as-given casing.
		pf = os.Getenv("HEXAGO_PORT_FILE_" + label)
	}
	if pf == "" {
		return
	}
	tcp, ok := listener.Addr().(*net.TCPAddr)
	if !ok {
		logger.Warn("port file write skipped: non-TCP listener", "transport", label, "addr", listener.Addr().String())
		return
	}
	// Use os.CreateTemp in the same directory as the target so the
	// rename is guaranteed to be on the same filesystem (no cross-device
	// EXDEV), and each writer gets a process-unique temp name that
	// cannot be clobbered by a concurrent writer targeting the same pf.
	tmpF, err := os.CreateTemp(filepath.Dir(pf), filepath.Base(pf)+".tmp*") // #nosec G303 -- dir derives from HEXAGO_PORT_FILE_<TRANSPORT> set by trusted operator/test harness
	if err != nil {
		logger.Warn("port file temp create failed", "transport", label, "path", pf, "err", err)
		return
	}
	tmp := tmpF.Name()
	if _, err := tmpF.WriteString(strconv.Itoa(tcp.Port)); err != nil {
		logger.Warn("port file write failed", "transport", label, "path", pf, "err", err)
		_ = tmpF.Close()
		_ = os.Remove(tmp) // #nosec G703 -- best-effort cleanup of our own unique temp; same trust scope.
		return
	}
	if err := tmpF.Close(); err != nil {
		logger.Warn("port file close failed", "transport", label, "path", pf, "err", err)
		_ = os.Remove(tmp) // #nosec G703 -- best-effort cleanup of our own unique temp; same trust scope.
		return
	}
	if err := os.Rename(tmp, pf); err != nil { // #nosec G703 -- pf derives from the trusted env var, see above
		logger.Warn("port file rename failed", "transport", label, "path", pf, "err", err)
		// Best-effort cleanup of the leaked unique temp file.
		_ = os.Remove(tmp) // #nosec G703 -- best-effort cleanup of our own unique temp; same trust scope.
		return
	}
}
