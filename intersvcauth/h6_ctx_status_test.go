package intersvcauth

import (
	"context"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// H6 round 4: a ctx error from the signer reaches grpc-go as a
// status-coded error, so a call-option credential is not re-wrapped as
// codes.Internal (which a breaker counts as a peer failure).
func TestPerRPCCredentials_CtxErrorIsStatusCoded(t *testing.T) {
	signer, err := NewJWTSigner([]byte("0123456789abcdef0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	creds := PerRPCCredentials(signer, "caller", func(string) string { return "peer" })

	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = creds.GetRequestMetadata(cctx, "/p.S/M"); status.Code(err) != codes.Canceled {
		t.Fatalf("cancelled ctx: code=%v err=%v, want Canceled", status.Code(err), err)
	}

	dctx, dcancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer dcancel()
	if _, err = creds.GetRequestMetadata(dctx, "/p.S/M"); status.Code(err) != codes.DeadlineExceeded {
		t.Fatalf("expired ctx: code=%v err=%v, want DeadlineExceeded", status.Code(err), err)
	}

	// A non-ctx Sign error stays verbatim (not status-coded).
	bad := PerRPCCredentials(signer, "", func(string) string { return "peer" })
	if _, err = bad.GetRequestMetadata(context.Background(), "/p.S/M"); err == nil || status.Code(err) != codes.Unknown {
		t.Fatalf("empty caller: err=%v code=%v, want a non-status error", err, status.Code(err))
	}
}
