package grpcserver

import (
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// writePortFile mirrors server.writePortFile so the grpcserver
// honors the same HEXAGO_PORT_FILE_<UPPER_LABEL> coordination protocol
// as RunHTTP. Duplicated here (rather than imported from server)
// because the package contract is "generated projects without the grpc
// transport never pull this code path" — that contract is preserved by
// keeping grpcserver self-contained, not by sharing helpers across the
// boundary. The two implementations must be kept in sync; if you change
// one, change both.
//
// See the server.writePortFile godoc for the full contract:
// uppercase-then-lowercase env-var lookup, unique atomic temp-file +
// rename via os.CreateTemp (so two writers to the same pf never share
// a temp name and cannot expose a half-written file), Warn-on-failure
// (port file is convenience, not load-bearing), no-op on bare
// HEXAGO_PORT_FILE without label suffix.
func writePortFile(listener net.Listener, logger *slog.Logger, label string) {
	pf := os.Getenv("HEXAGO_PORT_FILE_" + strings.ToUpper(label))
	if pf == "" {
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
