package intersvcauth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"google.golang.org/grpc/metadata"
)

// testKey is a 32-byte HMAC key satisfying MinKeyBytes for the owner-claim
// round-trip tests.
var ownerTestKey = []byte("0123456789abcdef0123456789abcdef")

// TestWithOwnerContext pins both branches of the public owner-stamp helper:
// a non-empty owner ID is stamped and reads back via OwnerFromContext[OK];
// an empty owner ID is a no-op (the key stays absent, so OwnerFromContextOK
// reports false — the contract that makes an owner-scoped read FAIL CLOSED
// on "no owner_id claim" rather than match an owner-less record).
func TestWithOwnerContext(t *testing.T) {
	ctx := WithOwnerContext(context.Background(), "user-42")
	if got := OwnerFromContext(ctx); got != "user-42" {
		t.Errorf("OwnerFromContext after WithOwnerContext = %q; want user-42", got)
	}
	if v, ok := OwnerFromContextOK(ctx); !ok || v != "user-42" {
		t.Errorf("OwnerFromContextOK = (%q,%v); want (user-42,true)", v, ok)
	}

	empty := WithOwnerContext(context.Background(), "")
	if v, ok := OwnerFromContextOK(empty); ok || v != "" {
		t.Errorf("empty owner must be a no-op; OwnerFromContextOK = (%q,%v); want (\"\",false)", v, ok)
	}
}

// TestSignWithClaims_RoundTrip proves the owner_id claim survives a full
// mint→verify: a token minted with a non-empty owner carries OwnerID back on
// VerifyFull, orthogonally to tenant_id (both present, neither clobbers the
// other). An empty owner omits the claim (backward-compatible token shape).
func TestSignWithClaims_RoundTrip(t *testing.T) {
	signer, err := NewJWTSigner(ownerTestKey)
	if err != nil {
		t.Fatalf("NewJWTSigner: %v", err)
	}
	verifier, err := NewJWTVerifier(ownerTestKey)
	if err != nil {
		t.Fatalf("NewJWTVerifier: %v", err)
	}
	ctx := context.Background()

	tok, err := signer.SignWithClaims(ctx, "orders", "billing", "org-7", "user-42")
	if err != nil {
		t.Fatalf("SignWithClaims: %v", err)
	}
	claims, err := verifier.VerifyFull(ctx, tok, "billing")
	if err != nil {
		t.Fatalf("VerifyFull: %v", err)
	}
	if claims.OwnerID != "user-42" {
		t.Errorf("OwnerID = %q; want user-42", claims.OwnerID)
	}
	if claims.TenantID != "org-7" {
		t.Errorf("TenantID = %q; want org-7 (owner claim must not clobber tenant)", claims.TenantID)
	}

	// Empty owner → claim omitted → OwnerID "" on verify (backward compat).
	tok2, err := signer.SignWithClaims(ctx, "orders", "billing", "", "")
	if err != nil {
		t.Fatalf("SignWithClaims (empty): %v", err)
	}
	claims2, err := verifier.VerifyFull(ctx, tok2, "billing")
	if err != nil {
		t.Fatalf("VerifyFull (empty): %v", err)
	}
	if claims2.OwnerID != "" || claims2.TenantID != "" {
		t.Errorf("empty claims token yielded Owner=%q Tenant=%q; want both empty", claims2.OwnerID, claims2.TenantID)
	}

	// A plain Sign() (no owner) must still verify with an empty OwnerID — the
	// non-owned projection path is byte/behaviour-stable.
	tokPlain, err := signer.Sign(ctx, "orders", "billing")
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	claimsPlain, err := verifier.VerifyFull(ctx, tokPlain, "billing")
	if err != nil {
		t.Fatalf("VerifyFull (plain): %v", err)
	}
	if claimsPlain.OwnerID != "" {
		t.Errorf("plain Sign yielded OwnerID=%q; want empty", claimsPlain.OwnerID)
	}
}

// TestPerRPCCredentials_PropagatesOwner proves the gRPC client credentials
// extract OwnerFromContext and mint it into the outbound token so a producer
// verifier recovers the owner — the wire path the owned cross-context
// projection gRPC backing rides.
func TestPerRPCCredentials_PropagatesOwner(t *testing.T) {
	signer, err := NewJWTSigner(ownerTestKey)
	if err != nil {
		t.Fatalf("NewJWTSigner: %v", err)
	}
	verifier, err := NewJWTVerifier(ownerTestKey)
	if err != nil {
		t.Fatalf("NewJWTVerifier: %v", err)
	}
	creds := PerRPCCredentials(signer, "orders", func(string) string { return "billing" })

	// Stamp owner (and tenant) onto ctx exactly as the projection adapter does
	// before the outbound RPC.
	ctx := WithOwnerContext(WithTenantContext(context.Background(), "org-7"), "user-42")
	md, err := creds.GetRequestMetadata(ctx, "/billing.InvoiceService/ListByOrder")
	if err != nil {
		t.Fatalf("GetRequestMetadata: %v", err)
	}
	raw := md[authMetadataKey]
	if raw == "" {
		t.Fatalf("no %s metadata emitted", authMetadataKey)
	}
	token := stripBearerPrefix(raw)
	claims, err := verifier.VerifyFull(context.Background(), token, "billing")
	if err != nil {
		t.Fatalf("VerifyFull of propagated token: %v", err)
	}
	if claims.OwnerID != "user-42" {
		t.Errorf("propagated OwnerID = %q; want user-42", claims.OwnerID)
	}
	if claims.TenantID != "org-7" {
		t.Errorf("propagated TenantID = %q; want org-7", claims.TenantID)
	}

	// No owner on ctx → no owner_id claim → producer sees "" → FAIL CLOSED.
	mdNone, err := creds.GetRequestMetadata(context.Background(), "/billing.InvoiceService/ListByOrder")
	if err != nil {
		t.Fatalf("GetRequestMetadata (no owner): %v", err)
	}
	claimsNone, err := verifier.VerifyFull(context.Background(), stripBearerPrefix(mdNone[authMetadataKey]), "billing")
	if err != nil {
		t.Fatalf("VerifyFull (no owner): %v", err)
	}
	if claimsNone.OwnerID != "" {
		t.Errorf("unclaimed call carried OwnerID=%q; want empty (fail-closed)", claimsNone.OwnerID)
	}
}

// TestUnaryServerInterceptor_StampsOwner proves the inbound gRPC interceptor
// stamps the verified owner_id onto the handler ctx (OwnerFromContext), so a
// producer's owned ListBy/GetByID handler can owner-scope from the trusted
// claim. This is the producer-side half of the projection channel.
func TestUnaryServerInterceptor_StampsOwner(t *testing.T) {
	signer, err := NewJWTSigner(ownerTestKey)
	if err != nil {
		t.Fatalf("NewJWTSigner: %v", err)
	}
	verifier, err := NewJWTVerifier(ownerTestKey)
	if err != nil {
		t.Fatalf("NewJWTVerifier: %v", err)
	}
	tok, err := signer.SignWithClaims(context.Background(), "orders", "billing", "", "user-42")
	if err != nil {
		t.Fatalf("SignWithClaims: %v", err)
	}
	inCtx := metadata.NewIncomingContext(context.Background(),
		metadata.Pairs(authMetadataKey, bearerPrefix+tok))

	newCtx, err := authenticateRPC(inCtx, verifier, "billing")
	if err != nil {
		t.Fatalf("authenticateRPC: %v", err)
	}
	if got := OwnerFromContext(newCtx); got != "user-42" {
		t.Errorf("OwnerFromContext on handler ctx = %q; want user-42", got)
	}
}

// TestTransport_PropagatesOwner proves the HTTP RoundTripper carries the owner
// claim (the same automatic propagation the gRPC creds do) — covers the
// claimsSigner branch of signingTransport.RoundTrip.
func TestTransport_PropagatesOwner(t *testing.T) {
	signer, err := NewJWTSigner(ownerTestKey)
	if err != nil {
		t.Fatalf("NewJWTSigner: %v", err)
	}
	verifier, err := NewJWTVerifier(ownerTestKey)
	if err != nil {
		t.Fatalf("NewJWTVerifier: %v", err)
	}

	var gotOwner string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := stripBearerPrefix(r.Header.Get(authHeader))
		claims, verr := verifier.VerifyFull(r.Context(), token, "billing")
		if verr != nil {
			http.Error(w, verr.Error(), http.StatusUnauthorized)
			return
		}
		gotOwner = claims.OwnerID
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	rt := Transport(signer, "orders", func(*http.Request) string { return "billing" }, nil)
	client := &http.Client{Transport: rt}
	req, err := http.NewRequestWithContext(WithOwnerContext(context.Background(), "user-42"), http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("client.Do: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d; want 200", resp.StatusCode)
	}
	if gotOwner != "user-42" {
		t.Errorf("server saw OwnerID = %q; want user-42", gotOwner)
	}
}
