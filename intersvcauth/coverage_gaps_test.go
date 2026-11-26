package intersvcauth

// coverage_gaps_test.go — targeted tests to close the ~89→≥95% coverage gap.
//
// Each test is annotated with the specific code path it covers.  All
// tests are verified-delta: they must move the statement count, not
// just add noise.
//
// Paths targeted (from go tool cover -func baseline):
//
//   intersvcauth.go
//     claimToInt64 (22.2%)  – int64, int, json.Number success/error,
//                             and non-numeric default branches
//     VerifyFull   (87.0%)  – rawClaims non-MapClaims branch,
//                             non-string aud, non-string iss, missing exp,
//                             non-numeric exp
//     mint         (92.3%)  – tok.SignedString failure path (genuine ceiling,
//                             documented at TestMint_SignedString_GenuineCeiling)
//
//   grpc.go
//     authenticateRPC  (72.2%) – missing-metadata path,
//                                plain-Verifier fallback (error + success)
//     GetRequestMetadata (87.5%) – non-tenantSigner signer.Sign fallback +
//                                   Sign-error return
//
//   http.go
//     HTTPMiddleware (87.5%) – claimsVerifier 503 (non-sentinel error),
//                              plain-Verifier fallback (sentinel + non-sentinel + success)
//     RoundTrip (93.3%)     – nil-Header clone path

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// ── claimToInt64 branch coverage ─────────────────────────────────────────────

// TestClaimToInt64_Float64 pins the common path — jwt/v5 MapClaims decodes
// JSON numbers as float64.  Documented here at the helper level for clarity.
func TestClaimToInt64_Float64(t *testing.T) {
	got, err := claimToInt64(float64(1700000000))
	if err != nil {
		t.Fatalf("claimToInt64(float64): unexpected error %v", err)
	}
	if got != 1700000000 {
		t.Errorf("claimToInt64(float64): got %d, want 1700000000", got)
	}
}

// TestClaimToInt64_Int64 covers the int64 branch which is never
// reached by the normal jwt-library path (it uses float64 via MapClaims)
// but exists in claimToInt64 for completeness / future library changes.
func TestClaimToInt64_Int64(t *testing.T) {
	got, err := claimToInt64(int64(1700000000))
	if err != nil {
		t.Fatalf("claimToInt64(int64): unexpected error %v", err)
	}
	if got != 1700000000 {
		t.Errorf("claimToInt64(int64): got %d, want 1700000000", got)
	}
}

// TestClaimToInt64_Int covers the plain int branch.
func TestClaimToInt64_Int(t *testing.T) {
	got, err := claimToInt64(int(42))
	if err != nil {
		t.Fatalf("claimToInt64(int): unexpected error %v", err)
	}
	if got != 42 {
		t.Errorf("claimToInt64(int): got %d, want 42", got)
	}
}

// TestClaimToInt64_JSONNumber_Success covers the json.Number branch when
// the value can be parsed as int64.
func TestClaimToInt64_JSONNumber_Success(t *testing.T) {
	n := json.Number("1700000000")
	got, err := claimToInt64(n)
	if err != nil {
		t.Fatalf("claimToInt64(json.Number valid): unexpected error %v", err)
	}
	if got != 1700000000 {
		t.Errorf("claimToInt64(json.Number): got %d, want 1700000000", got)
	}
}

// TestClaimToInt64_JSONNumber_Error covers the json.Number branch when
// the value is not parseable as int64 (e.g. a float string).  The
// function must return ErrInvalidToken.
func TestClaimToInt64_JSONNumber_Error(t *testing.T) {
	n := json.Number("1.5") // fractional — not parseable as int64
	_, err := claimToInt64(n)
	if !errors.Is(err, ErrInvalidToken) {
		t.Errorf("claimToInt64(json.Number invalid): err=%v, want ErrInvalidToken", err)
	}
}

// TestClaimToInt64_NonNumeric covers the default branch — any type that
// isn't numeric returns a plain (non-ErrInvalidToken) error so the caller
// can wrap it as ErrInvalidToken.
func TestClaimToInt64_NonNumeric(t *testing.T) {
	_, err := claimToInt64("not-a-number")
	if err == nil {
		t.Fatal("claimToInt64(string): expected error, got nil")
	}
	// The returned error should NOT be ErrInvalidToken itself — callers
	// wrap it; the switch default is a plain errors.New.
	if errors.Is(err, ErrInvalidToken) {
		t.Errorf("claimToInt64(string): got ErrInvalidToken; want a plain non-sentinel error")
	}
}

// ── VerifyFull missing/invalid-claim paths ────────────────────────────────────

// buildRawJWT mints a JWT with arbitrary claims using the supplied HMAC key.
// This is a test helper for crafting tokens the normal JWTSigner would refuse
// to produce (e.g. missing claims, wrong claim types).  Uses HS256 so the
// verifier accepts the signature.
func buildRawJWT(t *testing.T, key []byte, claims map[string]any) string {
	t.Helper()
	hdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("buildRawJWT: marshal: %v", err)
	}
	pldEnc := base64.RawURLEncoding.EncodeToString(payload)
	msg := hdr + "." + pldEnc
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(msg))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return msg + "." + sig
}

// TestVerifyFull_MissingExpClaim crafts a JWT whose exp claim is absent,
// driving the `!ok` branch in the exp-extraction section of VerifyFull.
func TestVerifyFull_MissingExpClaim(t *testing.T) {
	tok := buildRawJWT(t, validKey, map[string]any{
		"iss": "orders",
		"aud": "billing",
		"iat": time.Now().Unix(),
		// deliberately omit "exp"
	})

	verifier, _ := NewJWTVerifier(validKey, WithVerifierClockSkew(0))
	_, err := verifier.VerifyFull(context.Background(), tok, "billing")
	if !errors.Is(err, ErrInvalidToken) {
		t.Errorf("VerifyFull(missing exp): err=%v; want ErrInvalidToken", err)
	}
}

// TestVerifyFull_NonNumericExpClaim crafts a JWT where the exp claim is a
// string, driving claimToInt64's non-numeric path inside VerifyFull.
func TestVerifyFull_NonNumericExpClaim(t *testing.T) {
	tok := buildRawJWT(t, validKey, map[string]any{
		"iss": "orders",
		"aud": "billing",
		"iat": time.Now().Unix(),
		"exp": "not-a-timestamp", // string, not numeric
	})

	verifier, _ := NewJWTVerifier(validKey, WithVerifierClockSkew(0))
	_, err := verifier.VerifyFull(context.Background(), tok, "billing")
	if !errors.Is(err, ErrInvalidToken) {
		t.Errorf("VerifyFull(non-numeric exp): err=%v; want ErrInvalidToken", err)
	}
}

// TestVerifyFull_NonStringAudClaim crafts a JWT where the aud claim is a
// numeric value (not a string), driving the `aud.(string) !ok` branch.
func TestVerifyFull_NonStringAudClaim(t *testing.T) {
	now := time.Now()
	tok := buildRawJWT(t, validKey, map[string]any{
		"iss": "orders",
		"aud": 42, // integer, not string — won't type-assert to string
		"iat": now.Unix(),
		"exp": now.Add(5 * time.Minute).Unix(),
	})

	verifier, _ := NewJWTVerifier(validKey, WithVerifierClockSkew(0))
	_, err := verifier.VerifyFull(context.Background(), tok, "billing")
	if !errors.Is(err, ErrInvalidToken) {
		t.Errorf("VerifyFull(non-string aud): err=%v; want ErrInvalidToken", err)
	}
}

// TestVerifyFull_MissingIssClaim crafts a JWT without an iss claim (the
// type assertion on rawClaims["iss"] returns the zero string, not ok==false,
// but the package checks `!ok || iss == ""`).
func TestVerifyFull_MissingIssClaim(t *testing.T) {
	now := time.Now()
	tok := buildRawJWT(t, validKey, map[string]any{
		// deliberately omit "iss" — rawClaims["iss"].(string) → ("", false)
		"aud": "billing",
		"iat": now.Unix(),
		"exp": now.Add(5 * time.Minute).Unix(),
	})

	verifier, _ := NewJWTVerifier(validKey, WithVerifierClockSkew(0))
	_, err := verifier.VerifyFull(context.Background(), tok, "billing")
	if !errors.Is(err, ErrInvalidToken) {
		t.Errorf("VerifyFull(missing iss): err=%v; want ErrInvalidToken", err)
	}
}

// ── authenticateRPC plain-Verifier paths ─────────────────────────────────────

// TestAuthenticateRPC_MissingMetadata drives the
// `metadata.FromIncomingContext(ctx)` !ok branch inside authenticateRPC.
// A bare background context carries no gRPC metadata.
func TestAuthenticateRPC_MissingMetadata(t *testing.T) {
	verifier, _ := NewJWTVerifier(validKey)
	_, err := authenticateRPC(context.Background(), verifier, "billing")
	if status.Code(err) != codes.Unauthenticated {
		t.Errorf("authenticateRPC(no metadata): code=%v, want Unauthenticated", status.Code(err))
	}
}

// TestAuthenticateRPC_PlainVerifier_Success exercises the else-branch in
// authenticateRPC (lines 109-119) where the Verifier does NOT implement
// claimsVerifier.  The caller identity is stamped via context.WithValue
// rather than withClaims.
func TestAuthenticateRPC_PlainVerifier_Success(t *testing.T) {
	signer, _ := NewJWTSigner(validKey)
	// stubGRPCVerifier is a plain Verifier — it does NOT implement claimsVerifier.
	pv := &stubGRPCVerifier{caller: "orders"}

	tok, _ := signer.Sign(context.Background(), "orders", "billing")
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(
		authMetadataKey, "Bearer "+tok,
	))

	newCtx, err := authenticateRPC(ctx, pv, "billing")
	if err != nil {
		t.Fatalf("authenticateRPC(plain verifier success): %v", err)
	}
	if got := CallerFromContext(newCtx); got != "orders" {
		t.Errorf("CallerFromContext: got %q, want %q", got, "orders")
	}
}

// TestAuthenticateRPC_PlainVerifier_VerifyError exercises the error branch in
// the plain-Verifier else-path.  When Verify returns an error, authenticateRPC
// must return codes.Unauthenticated.
func TestAuthenticateRPC_PlainVerifier_VerifyError(t *testing.T) {
	signer, _ := NewJWTSigner(validKey)
	pv := &stubGRPCVerifier{err: ErrInvalidToken}

	tok, _ := signer.Sign(context.Background(), "orders", "billing")
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(
		authMetadataKey, "Bearer "+tok,
	))

	_, err := authenticateRPC(ctx, pv, "billing")
	if status.Code(err) != codes.Unauthenticated {
		t.Errorf("authenticateRPC(plain verifier error): code=%v, want Unauthenticated", status.Code(err))
	}
}

// stubGRPCVerifier is a minimal plain Verifier (does NOT satisfy claimsVerifier)
// for use in authenticateRPC tests.
type stubGRPCVerifier struct {
	caller string
	err    error
}

func (s *stubGRPCVerifier) Verify(_ context.Context, _, _ string) (string, error) {
	if s.err != nil {
		return "", s.err
	}
	return s.caller, nil
}

// ── GetRequestMetadata non-tenantSigner path ─────────────────────────────────

// TestGetRequestMetadata_PlainSigner_Success exercises the else-branch in
// GetRequestMetadata (line 232) when the signer does NOT implement tenantSigner.
// signer.Sign should be called and the Bearer token emitted in the returned map.
func TestGetRequestMetadata_PlainSigner_Success(t *testing.T) {
	ps := &stubGRPCSigner{token: "plain-tok"}
	creds := PerRPCCredentials(ps, "orders", func(_ string) string { return "billing" })

	md, err := creds.GetRequestMetadata(context.Background(), "/svc/Method")
	if err != nil {
		t.Fatalf("GetRequestMetadata(plain signer): %v", err)
	}
	want := "Bearer plain-tok"
	if got := md[authMetadataKey]; got != want {
		t.Errorf("metadata[authorization]: got %q, want %q", got, want)
	}
	if ps.calls != 1 {
		t.Errorf("Sign calls: got %d, want 1", ps.calls)
	}
}

// TestGetRequestMetadata_PlainSigner_SignError exercises the Sign-error return
// (lines 234-241) when the plain (non-tenantSigner) signer fails.
func TestGetRequestMetadata_PlainSigner_SignError(t *testing.T) {
	ps := &stubGRPCSigner{err: errors.New("sign-failed")}
	creds := PerRPCCredentials(ps, "orders", func(_ string) string { return "billing" })

	_, err := creds.GetRequestMetadata(context.Background(), "/svc/Method")
	if err == nil {
		t.Fatal("GetRequestMetadata(plain signer error): want error, got nil")
	}
	if !strings.Contains(err.Error(), "sign-failed") {
		t.Errorf("error message: got %q, want to contain 'sign-failed'", err.Error())
	}
}

// stubGRPCSigner is a plain Signer (no tenantSigner interface) for tests.
type stubGRPCSigner struct {
	token string
	err   error
	calls int
}

func (s *stubGRPCSigner) Sign(_ context.Context, _, _ string) (string, error) {
	s.calls++
	if s.err != nil {
		return "", s.err
	}
	return s.token, nil
}

// ── HTTPMiddleware plain-Verifier fallback + 503 claimsVerifier paths ────────

// TestHTTPMiddleware_ClaimsVerifier_NonSentinel_Returns503 exercises the 503
// path inside the claimsVerifier branch of HTTPMiddleware.  When VerifyFull
// returns a non-sentinel error the middleware must return 503 (retry-friendly)
// rather than 401 (deny-friendly).
func TestHTTPMiddleware_ClaimsVerifier_NonSentinel_Returns503(t *testing.T) {
	cv := &stubClaimsVerifier{err: errors.New("transient backend error")}
	h := &captureHandler{}
	mw := HTTPMiddleware(cv, "billing")(h)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer some-token")
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("status: got %d, want 503", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"error":"auth verification failed"`) {
		t.Errorf("body: got %q, want operational-failure JSON", rec.Body.String())
	}
	if h.calls != 0 {
		t.Errorf("inner handler should NOT be called; calls=%d", h.calls)
	}
}

// TestHTTPMiddleware_PlainVerifier_SentinelError_Returns401 exercises the
// plain-Verifier else-branch in HTTPMiddleware when Verify returns a sentinel
// error.  stubVerifier (from http_test.go) does NOT satisfy claimsVerifier,
// so the middleware takes the else-branch.
func TestHTTPMiddleware_PlainVerifier_SentinelError_Returns401(t *testing.T) {
	// stubVerifier is defined in http_test.go in the same package.
	pv := &stubVerifier{err: ErrExpired}
	h := &captureHandler{}
	mw := HTTPMiddleware(pv, "billing")(h)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer some-token")
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Errorf("status: got %d, want 401", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"error":"unauthorized"`) {
		t.Errorf("body: got %q, want unauthorized JSON", rec.Body.String())
	}
}

// TestHTTPMiddleware_PlainVerifier_NonSentinelError_Returns503 exercises the
// plain-Verifier else-branch when Verify returns a non-sentinel error.
// 503 must be returned so the upstream caller can retry.
func TestHTTPMiddleware_PlainVerifier_NonSentinelError_Returns503(t *testing.T) {
	pv := &stubVerifier{err: errors.New("backend blip")}
	h := &captureHandler{}
	mw := HTTPMiddleware(pv, "billing")(h)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer some-token")
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("status: got %d, want 503", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"error":"auth verification failed"`) {
		t.Errorf("body: got %q, want operational-failure JSON", rec.Body.String())
	}
}

// TestHTTPMiddleware_PlainVerifier_Success exercises the plain-Verifier
// success path: Verify returns caller, context.WithValue stamps it, handler
// is invoked and sees the caller identity via CallerFromContext.
func TestHTTPMiddleware_PlainVerifier_Success(t *testing.T) {
	pv := &stubVerifier{caller: "auth-svc"}
	h := &captureHandler{body: "ok"}
	mw := HTTPMiddleware(pv, "billing")(h)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer some-token")
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("status: got %d, want 200", rec.Code)
	}
	if h.caller != "auth-svc" {
		t.Errorf("CallerFromContext: got %q, want auth-svc", h.caller)
	}
}

// stubClaimsVerifier implements both Verifier and claimsVerifier so that
// HTTPMiddleware takes the VerifyFull dispatch branch (not the else-branch).
type stubClaimsVerifier struct {
	claims JWTClaims
	err    error
}

func (s *stubClaimsVerifier) Verify(_ context.Context, _, _ string) (string, error) {
	if s.err != nil {
		return "", s.err
	}
	return s.claims.Caller, nil
}

func (s *stubClaimsVerifier) VerifyFull(_ context.Context, _, _ string) (JWTClaims, error) {
	if s.err != nil {
		return JWTClaims{}, s.err
	}
	return s.claims, nil
}

// ── RoundTrip nil-Header clone path ──────────────────────────────────────────

// TestRoundTrip_NilHeaderMap exercises the `cloned.Header = make(http.Header)`
// defensive path inside RoundTrip.  httptest.NewRequest always populates the
// header map, so we craft a Request with a nil Header manually.
func TestRoundTrip_NilHeaderMap(t *testing.T) {
	signer := &stubSigner{token: "tok"}

	var seenHeader string
	base := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		seenHeader = r.Header.Get("Authorization")
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       http.NoBody,
			Header:     make(http.Header),
		}, nil
	})

	rt := Transport(signer, "orders", func(*http.Request) string { return "billing" }, base)

	rawURL, _ := url.Parse("http://billing.local/")
	req := &http.Request{
		Method: http.MethodGet,
		URL:    rawURL,
		Header: nil, // explicitly nil — triggers the make(http.Header) branch
	}
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip(nil header): %v", err)
	}
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}

	want := "Bearer tok"
	if seenHeader != want {
		t.Errorf("outbound Authorization: got %q, want %q", seenHeader, want)
	}
}

// ── mint failure path — genuine-ceiling note ─────────────────────────────────
//
// TestMint_SignedString_GenuineCeiling documents why the
// `fmt.Errorf("sign token: %w", err)` branch inside mint
// (intersvcauth.go:347) is NOT covered by any test:
//
// jwt.SigningMethodHS256.Sign only returns an error when the key type is
// wrong (e.g. not []byte).  JWTSigner.mint is constructed with MinKeyBytes
// validation and always passes []byte keys; the error path cannot be
// triggered through any public or internal API without reflection hacks.
// The coverage gap is a genuine ceiling of ~1 stmt, not a testing deficit.
func TestMint_SignedString_GenuineCeiling(t *testing.T) {
	t.Skip("genuine ceiling: jwt.HS256.Sign only errors on wrong key type; JWTSigner always passes []byte")
}

// ── nil-verifier DoS guard — #1457 regression tests ─────────────────────────

// TestHTTPMiddleware_NilVerifier_NoHeader_Returns401 asserts that a nil
// verifier + no Authorization header returns 401 "missing authorization
// header" (not a panic).  The early-exit for missing header fires before
// the nil-verifier guard, so the test confirms ordering is preserved.
func TestHTTPMiddleware_NilVerifier_NoHeader_Returns401(t *testing.T) {
	h := &captureHandler{}
	mw := HTTPMiddleware(nil, "billing")(h)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Errorf("status: got %d, want 401", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"error":"missing authorization header"`) {
		t.Errorf("body: got %q, want missing-header JSON", rec.Body.String())
	}
	if h.calls != 0 {
		t.Errorf("inner handler should NOT be called; calls=%d", h.calls)
	}
}

// TestHTTPMiddleware_NilVerifier_BearerHeader_Returns401_NoPanel asserts
// that passing a Bearer header to a nil-verifier HTTPMiddleware returns 401
// with "intersvcauth not configured" and does NOT panic (the previous
// behavior would nil-deref on verifier.Verify, crashing the goroutine).
// Closes #1457.
func TestHTTPMiddleware_NilVerifier_BearerHeader_Returns401_NoPanic(t *testing.T) {
	h := &captureHandler{}
	mw := HTTPMiddleware(nil, "billing")(h)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer some-token")
	rec := httptest.NewRecorder()

	// Must not panic.
	mw.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Errorf("status: got %d, want 401", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"error":"intersvcauth not configured"`) {
		t.Errorf("body: got %q, want not-configured JSON", rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type: got %q, want application/json", got)
	}
	if h.calls != 0 {
		t.Errorf("inner handler should NOT be called; calls=%d", h.calls)
	}
}

// TestAuthenticateRPC_NilVerifier_ReturnsUnauthenticated asserts that calling
// authenticateRPC with a nil verifier returns codes.Unauthenticated without
// panicking.  Before #1457 this would nil-deref on the metadata path once
// the nil verifier was reached.  The nil check is now at the top of
// authenticateRPC, before any metadata access.
func TestAuthenticateRPC_NilVerifier_ReturnsUnauthenticated(t *testing.T) {
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(
		authMetadataKey, "Bearer some-token",
	))

	// Must not panic.
	_, err := authenticateRPC(ctx, nil, "billing")
	if err == nil {
		t.Fatal("authenticateRPC(nil verifier): expected error, got nil")
	}
	if status.Code(err) != codes.Unauthenticated {
		t.Errorf("authenticateRPC(nil verifier): code=%v, want Unauthenticated", status.Code(err))
	}
	msg := status.Convert(err).Message()
	if !strings.Contains(msg, "intersvcauth not configured") {
		t.Errorf("status message: got %q, want 'intersvcauth not configured'", msg)
	}
}

// TestUnaryServerInterceptor_NilVerifier_ReturnsUnauthenticated asserts the
// public-facing UnaryServerInterceptor path with a nil verifier.  Same
// behavioral contract as TestAuthenticateRPC_NilVerifier (same code path),
// tested at the interceptor level to close the public API surface.
func TestUnaryServerInterceptor_NilVerifier_ReturnsUnauthenticated(t *testing.T) {
	interceptor := UnaryServerInterceptor(nil, "billing")
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(
		authMetadataKey, "Bearer some-token",
	))

	handlerCalled := false
	_, err := interceptor(ctx, "request", nil, func(ctx context.Context, req any) (any, error) {
		handlerCalled = true
		return "response", nil
	})
	if err == nil {
		t.Fatal("UnaryServerInterceptor(nil): expected error, got nil")
	}
	if status.Code(err) != codes.Unauthenticated {
		t.Errorf("code: got %v, want Unauthenticated", status.Code(err))
	}
	if handlerCalled {
		t.Error("handler should NOT be called when verifier is nil")
	}
}
