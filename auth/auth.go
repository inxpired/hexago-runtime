// Package auth provides Argon2id password hashing and HS256 JWT helpers:
// [HashPassword] / [VerifyPassword] for passwords, [SignToken] /
// [ParseToken] for access tokens and [IssueRefreshToken] for opaque
// refresh tokens.
//
// It provides no HTTP middleware: verify the bearer token in the
// application's own middleware with [ParseToken] and stamp the user id
// with the authn package.
//
// The Hexago code generator's auth scaffold emits its own copy of these
// helpers into each project, so that a project can tune the parameters.
//
// Parameters:
//   - Argon2id, OWASP-2024 minimums (m=64 MiB, t=3, p=2, 16-byte salt, 32-byte key)
//   - HS256 JWT, MapClaims with sub/iat/exp, Bearer header transport
//   - SignToken takes ttl as a caller-supplied parameter and falls back to
//     the fixed [DefaultJWTTTL] (24h) when ttl == 0. This package reads no
//     environment variable (no JWT_TTL_HOURS): the caller passes the TTL
//     and the signing secret in.
//   - the HMAC signing secret must be at least 32 bytes
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/crypto/argon2"

	"github.com/inxpired/hexago-runtime/errcat"
)

// Argon2id PHC parameters — OWASP 2024 minimums. Tuning higher (more
// memory, more iterations) is strictly safer; tuning lower defeats the
// security model.
const (
	// ArgonMemoryKiB is the Argon2id memory cost in kibibytes (64 MiB — OWASP 2024 minimum).
	ArgonMemoryKiB uint32 = 64 * 1024
	// ArgonIterations is the Argon2id time cost (iteration count — OWASP 2024 minimum).
	ArgonIterations uint32 = 3
	// ArgonParallelism is the Argon2id parallelism degree (number of threads — OWASP 2024 minimum).
	ArgonParallelism uint8 = 2
	// ArgonSaltLen is the salt length in bytes used by HashPassword.
	ArgonSaltLen = 16
	// ArgonKeyLen is the derived key length in bytes for the Argon2id hash output.
	ArgonKeyLen uint32 = 32
)

// DefaultJWTTTL is the static access-token lifetime [SignToken] falls back
// to when its ttl parameter is 0. It is a fixed constant: this package
// reads no environment variable.
const DefaultJWTTTL = 24 * time.Hour

// DefaultRefreshTTL is the refresh-token lifetime used by IssueRefreshToken
// when ttl == 0. 30 days is the typical pairing for an access token whose
// own TTL drops to 1 hour under `--with-refresh` — the refresh bridges
// across many short access-token rotations, capped by a hard re-login at
// 30 days.
const DefaultRefreshTTL = 30 * 24 * time.Hour

// RefreshTokenRawBytes is the entropy budget for a generated refresh
// token, in bytes (256 bits — exceeds OWASP's 128-bit minimum and matches
// the access-token's HS256 secret minimum). Read from crypto/rand on each
// IssueRefreshToken call, base64url-encoded for transport.
const RefreshTokenRawBytes = 32

// MaxPasswordLen is the maximum accepted plaintext password length in bytes.
// Inputs longer than this are rejected by HashPassword (ErrPasswordTooLong)
// and VerifyPassword (ErrInvalidCredentials) before the 64 MiB Argon2id KDF
// runs, bounding DoS exposure from over-long inputs.
const MaxPasswordLen = 1024

// Sentinel errors. Each credential and token sentinel carries an errcat
// category, so httperr and grpcerr translate it without further wiring:
// [ErrInvalidCredentials], [ErrInvalidToken], [ErrExpiredToken] and
// [ErrMissingSubject] are errcat.Unauthorized (401 / codes.Unauthenticated),
// and [ErrPasswordTooLong] is errcat.BadRequest (400 /
// codes.InvalidArgument). The message of the sentinel is what the client reads.
//
// [ErrInsecureSecret] and [ErrInvalidTTL] report a configuration mistake of the
// server. They carry no category, so they stay 500 / codes.Internal with a
// fixed message.
//
// The token sentinels are distinct so callers can log which check failed; the
// three of them answer with the same status.
//
// Text you append after a categorized sentinel is sent to the client (see
// errcat.DetailedMessage): to keep a cause server-side use
// errors.Join(sentinel, cause).
var (
	// ErrInvalidCredentials is returned by VerifyPassword when the plaintext does not match the stored hash.
	ErrInvalidCredentials = errcat.New("invalid credentials", errcat.Unauthorized)
	// ErrPasswordTooLong is returned by HashPassword when the plaintext exceeds MaxPasswordLen bytes.
	// VerifyPassword returns ErrInvalidCredentials on the same condition (same observable behaviour
	// to the caller — an over-long candidate can never match a bounded-length hash).
	ErrPasswordTooLong = errcat.New("password exceeds maximum length", errcat.BadRequest)
	// ErrInvalidToken is returned by ParseToken when the token signature is invalid or malformed.
	ErrInvalidToken = errcat.New("invalid token", errcat.Unauthorized)
	// ErrExpiredToken is returned by ParseToken when the token's exp claim is in the past.
	ErrExpiredToken = errcat.New("token expired", errcat.Unauthorized)
	// ErrMissingSubject is returned by ParseToken when the sub claim is absent or empty,
	// and by SignToken for an empty userID. A caller that can reach SignToken with an
	// empty userID through its own fault should check for it first, or the mistake is
	// answered as 401.
	ErrMissingSubject = errcat.New("token missing subject claim", errcat.Unauthorized)
	// ErrInsecureSecret is returned by SignToken and ParseToken when the HMAC secret is shorter than 32 bytes.
	ErrInsecureSecret = errors.New("jwt signing secret must be at least 32 bytes")
	// ErrInvalidTTL is returned by SignToken and IssueRefreshToken when ttl is negative.
	// A negative TTL would produce a token that is expired on arrival; callers must
	// detect the misconfiguration at issue-time rather than silently at the client.
	ErrInvalidTTL = errors.New("token ttl must be non-negative")
)

// HashPassword takes a plaintext password and returns the standard
// Argon2id PHC encoded string:
//
//	$argon2id$v=19$m=65536,t=3,p=2$<base64-salt>$<base64-hash>
//
// Reads salt from crypto/rand. Returns ErrPasswordTooLong when the
// plaintext exceeds MaxPasswordLen bytes (defense-in-depth against
// DoS via the 64 MiB Argon2id KDF). Returns an error on rand failure.
func HashPassword(plaintext string) (string, error) {
	if len(plaintext) > MaxPasswordLen {
		return "", ErrPasswordTooLong
	}
	salt := make([]byte, ArgonSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("read salt: %w", err)
	}
	hash := argon2.IDKey([]byte(plaintext), salt, ArgonIterations, ArgonMemoryKiB, ArgonParallelism, ArgonKeyLen)
	b64 := base64.RawStdEncoding
	return fmt.Sprintf(
		"$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version,
		ArgonMemoryKiB,
		ArgonIterations,
		ArgonParallelism,
		b64.EncodeToString(salt),
		b64.EncodeToString(hash),
	), nil
}

// VerifyPassword constant-time-compares plaintext against the PHC hash.
// Returns ErrInvalidCredentials on mismatch (and on every malformed
// PHC shape — callers should never see "couldn't parse" leak; that
// would distinguish "wrong password" from "corrupt record"). nil on
// successful match.
//
// An over-long plaintext (> MaxPasswordLen bytes) returns
// ErrInvalidCredentials immediately without running the KDF — an
// over-long candidate can never match a hash derived from a bounded
// input, so no timing information is leaked.
func VerifyPassword(plaintext, phc string) error {
	if len(plaintext) > MaxPasswordLen {
		return ErrInvalidCredentials
	}
	parts := strings.Split(phc, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return ErrInvalidCredentials
	}
	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil {
		return ErrInvalidCredentials
	}
	if version != argon2.Version {
		// Reject hashes produced by an incompatible argon2 version — attempting
		// to verify across version boundaries can silently produce wrong results.
		return ErrInvalidCredentials
	}
	var memory, iterations uint32
	var parallelism uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &memory, &iterations, &parallelism); err != nil {
		return ErrInvalidCredentials
	}
	// Guard zero cost params: argon2.IDKey panics with "rounds too small" when
	// iterations < 1 and "parallelism degree too low" when parallelism < 1. A
	// crafted PHC with t=0 or p=0 parses without error (Sscanf succeeds, n==3)
	// but must be rejected before reaching the KDF.
	if iterations < 1 || parallelism < 1 {
		return ErrInvalidCredentials
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil {
		return ErrInvalidCredentials
	}
	want, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil {
		return ErrInvalidCredentials
	}
	// Guard empty hash: len(want)==0 reaches argon2.IDKey with keyLen=0, which
	// calls blake2b.New(0,nil); blake2b returns (nil,err) for hashSize<1; the
	// discarded error leaves a nil hash.Hash that nil-derefs on Write. A trailing
	// '$' or an empty base64 segment decodes to a zero-length slice cleanly.
	if len(want) == 0 {
		return ErrInvalidCredentials
	}
	// #nosec G115 -- want is a base64-decoded argon2 hash output; KeyLen is bounded by KDF (≤64 bytes)
	got := argon2.IDKey([]byte(plaintext), salt, iterations, memory, parallelism, uint32(len(want)))
	if subtle.ConstantTimeCompare(got, want) != 1 {
		return ErrInvalidCredentials
	}
	return nil
}

// SignToken builds an HS256 JWT with claims sub/iat/exp. secret MUST
// be at least 32 bytes (HS256 minimum); empty / short returns
// ErrInsecureSecret — fail-loud, never silent insecure default. userID
// MUST be non-empty — an empty userID returns ErrMissingSubject rather
// than minting a signed token that deterministically fails every future
// ParseToken (which rejects an empty `sub` claim with the same sentinel)
// (#1794, #3864).
//
// ttl == 0 falls back to DefaultJWTTTL.
func SignToken(userID string, secret []byte, ttl time.Duration) (string, error) {
	if userID == "" {
		return "", ErrMissingSubject
	}
	if len(secret) < 32 {
		return "", ErrInsecureSecret
	}
	if ttl < 0 {
		return "", ErrInvalidTTL
	}
	if ttl == 0 {
		ttl = DefaultJWTTTL
	}
	now := time.Now()
	claims := jwt.MapClaims{
		"sub": userID,
		"iat": now.Unix(),
		"exp": now.Add(ttl).Unix(),
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	signed, err := token.SignedString(secret)
	if err != nil {
		return "", fmt.Errorf("sign token: %w", err)
	}
	return signed, nil
}

// ParseToken validates the HS256 signature, checks exp, and returns
// the `sub` claim. See package doc for the sentinel discrimination
// policy.
func ParseToken(tokenStr string, secret []byte) (string, error) {
	if len(secret) < 32 {
		return "", ErrInsecureSecret
	}
	tok, err := jwt.Parse(tokenStr, func(t *jwt.Token) (any, error) {
		// Algorithm pinning (issue #3274): pointer-identity check against
		// jwt.SigningMethodHS256, NOT a family-type assertion
		// (*jwt.SigningMethodHMAC). The family type is shared by HS256,
		// HS384, and HS512 — a type assertion matches all three, letting an
		// HS384/HS512 token signed with the same symmetric key pass even
		// though SignToken only ever mints HS256, violating the HS256-only
		// contract this package documents. Pointer-identity accepts ONLY the
		// singleton HS256 instance. (Mirrors intersvcauth's #2449 fix.)
		if t.Method != jwt.SigningMethodHS256 {
			return nil, ErrInvalidToken
		}
		return secret, nil
	}, jwt.WithExpirationRequired())
	if err != nil {
		if errors.Is(err, jwt.ErrTokenExpired) {
			return "", ErrExpiredToken
		}
		return "", ErrInvalidToken
	}
	if !tok.Valid {
		return "", ErrInvalidToken
	}
	claims, ok := tok.Claims.(jwt.MapClaims)
	if !ok {
		return "", ErrInvalidToken
	}
	sub, ok := claims["sub"].(string)
	if !ok || sub == "" {
		return "", ErrMissingSubject
	}
	return sub, nil
}

// IssueRefreshToken mints a fresh refresh token bound to userID. Returns
// the raw token (base64url-encoded, returned to the client exactly once),
// the SHA256 hash of the raw token in lowercase hex (the only form the
// server stores), and the expiry instant (now + ttl, where ttl == 0 falls
// back to DefaultRefreshTTL).
//
// userID is currently unused in the cryptographic surface — the binding
// happens at the storage layer (the persisted record carries userID
// alongside tokenHash). Kept in the signature so future iterations can
// fold it into the token payload (e.g. AAD for an encrypted refresh
// envelope) without breaking callers.
//
// The raw token MUST never be persisted; the caller stores the hash. The
// raw is sent to the client (Bearer-shaped, base64url) and presented back
// on POST /<ctx>/users/refresh, where the server hashes the presented
// raw and constant-time-compares against stored hashes.
func IssueRefreshToken(userID string, ttl time.Duration) (raw string, hash string, exp time.Time, err error) {
	_ = userID // see godoc — reserved for future bindings.
	if ttl < 0 {
		return "", "", time.Time{}, ErrInvalidTTL
	}
	buf := make([]byte, RefreshTokenRawBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", "", time.Time{}, fmt.Errorf("read refresh entropy: %w", err)
	}
	if ttl == 0 {
		ttl = DefaultRefreshTTL
	}
	raw = base64.RawURLEncoding.EncodeToString(buf)
	hash = HashRefreshToken(raw)
	exp = time.Now().Add(ttl)
	return raw, hash, exp, nil
}

// HashRefreshToken returns the lowercase-hex SHA256 of raw. Deterministic
// — calling twice with the same raw returns the same hash. This is the
// form the server stores; the raw is discarded after issue and only
// re-derived from the client-presented value on each refresh.
//
// SHA256 is fine here (NOT a password — the input has 256 bits of entropy
// already; brute-force on a stolen hash isn't feasible). Argon2 would be
// massive overkill at the per-request hot-path cost.
func HashRefreshToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// VerifyRefreshToken constant-time-compares HashRefreshToken(raw) against
// the stored hash. Returns true on match, false otherwise — never panics,
// never errors (any malformed input falls through to a false return).
//
// Constant-time matters: a timing oracle on stored-hash bytes is enough
// to tease out a refresh token over enough probes. crypto/subtle is the
// only correct comparator here.
func VerifyRefreshToken(raw, hash string) bool {
	return subtle.ConstantTimeCompare([]byte(HashRefreshToken(raw)), []byte(hash)) == 1
}
