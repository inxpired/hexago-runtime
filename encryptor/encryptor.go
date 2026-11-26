// Package encryptor provides a default implementation of the encryptor.Port
// interface scaffolded into generated projects at
// internal/shared/encryptor/port.go.
//
// It uses AES-GCM for authenticated encryption with a fresh random
// nonce per message (prepended to ciphertext), and HMAC-SHA256 for
// deterministic blind-index lookup (exact match + trigram substring).
//
// Encryption and blind-index keys MUST be distinct: reusing one for
// both lets an attacker with the ciphertext recover blind-index values
// (and vice versa). The constructor enforces this.
//
// # Domain binding (per-field associated data + blind-index separation)
//
// Every method takes a leading domain string — a stable per-field label such
// as "User.email" (entity name + snake-case field name) supplied by the
// generated adapter. The domain is bound into the crypto so a ciphertext or
// blind-index value produced for one field cannot be silently reused in
// another:
//
//   - [Encryptor.Encrypt]/[Encryptor.Decrypt] fold the domain into the
//     AES-GCM Additional Authenticated Data (AAD). A v2 ciphertext sealed for
//     domain A fails authentication when opened for domain B, so an attacker
//     with database write access can no longer move a ciphertext to a
//     DIFFERENT encrypted column/field (or entity) and have it decrypt as
//     authentic (the classic AES-GCM confused-deputy / ciphertext-substitution
//     gap) — this is COLUMN/FIELD-LEVEL protection only. The domain is
//     "<Entity>.<field>", not per-row: a ciphertext copied to a DIFFERENT ROW
//     of the SAME entity+field carries the identical domain/AAD, so it still
//     authenticates and decrypts there. True row-binding (e.g. folding the
//     row's primary key into the AAD) is not implemented.
//   - [Encryptor.HMAC]/[Encryptor.Trigrams] derive a per-domain subkey from
//     the shared index key, so equal plaintexts in different fields (or
//     entities) yield different blind-index digests — closing the cross-entity
//     correlation oracle where a read-only observer JOINs `*_hash` columns.
//
// The domain string MUST be identical on the write side and the read side for
// a given field (the generator guarantees this by deriving it from the same
// entity+field). Blind-index domain separation changes the digest scheme, so
// blind indexes written by pre-domain releases must be rebuilt (re-index
// migration) before equality/substring search on those fields works again;
// AES ciphertexts need no migration (see the version-tag back-compat below).
//
// # What the blind index leaks
//
// Blind-index digests are deterministic: within one field the same plaintext
// (HMAC), or the same trigram (Trigrams), always gives the same digest.
// Someone who can read the index columns therefore learns which rows share a
// value or a trigram and how often each occurs, which for skewed data
// (names, cities, statuses) frequency analysis can often turn back into
// plaintext. A trigram index also shows how many distinct trigrams each
// value has and, if the stored order is kept, the order of their first
// occurrence. Someone who can also write chosen values into the field and
// read its index columns can build a trigram-to-digest dictionary and
// recover the content of other rows. Domain separation limits all of this to
// one field; it does not remove it. Do not put a trigram index on highly
// sensitive fields, and use an exact-match index only where equality leakage
// is acceptable.
//
// # Ciphertext format and key rotation
//
// New ciphertexts written by [Encryptor.Encrypt] carry a one-byte version tag:
//
//	v2 format (new writes): base64( 0x02 || nonce(12) || sealed(≥1+16) ), AAD = 0x02||domain
//
// [Encryptor.Decrypt] also accepts the earlier v1 and legacy v0 (unversioned)
// formats emitted by previous releases, both of which were sealed with a nil
// AAD (no domain binding):
//
//	v1 format (older writes): base64( 0x01 || nonce(12) || sealed(≥1+16) ), AAD = nil
//	v0 format (oldest writes): base64( nonce(12) || sealed(≥1+16) ),        AAD = nil
//
// The version distinction is made by reading the first decoded byte: 0x02 is
// tried as v2 (opened with the domain AAD), 0x01 as v1 (opened with nil AAD),
// otherwise decoding falls back to v0 (treating the entire blob as
// nonce || sealed, as it was before versioning). Because v0 ciphertexts start
// with a random nonce byte, the probability of a false v1/v2 detection is
// 2/256 — resolved by a subsequent AEAD authentication failure, at which point
// the decoder retries the remaining formats, so no real v0 ciphertext is ever
// mis-rejected. A domain-bound v2 ciphertext whose version byte is stripped to
// 0x01/0x00 by an attacker fails authentication (it was sealed with the domain
// AAD, and the v1/v0 paths open with nil), so binding cannot be downgraded.
//
// Zero-downtime key rotation: use [NewWithRotationKeys] to provide one or more
// decrypt-only fallback keys in addition to the primary key. [Encrypt] always
// uses the primary key (v2 format). [Decrypt] tries the primary AEAD first,
// then each fallback in order, for v0, v1, and v2 ciphertexts. Once all
// replicas have been redeployed with the new primary key and all rows have
// been re-encrypted (or the old key is no longer needed for reading), remove
// the fallback key.
package encryptor

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// versionV1 is the single-byte prefix that older releases wrote at the start
// of every ciphertext payload (before base64 encoding). v1 blobs were sealed
// with a nil AAD (no domain binding). Decrypt still accepts them for
// backward compatibility; new writes use versionV2.
const versionV1 byte = 0x01

// versionV2 is the single-byte prefix written at the start of every new
// ciphertext payload. A v2 blob is sealed with a domain-bound AAD
// (see [Encryptor.aadFor]) so it cannot be authenticated for a different
// field/domain. Its presence lets Decrypt select the domain-AAD open path and
// distinguish v2 blobs from legacy v1 (nil-AAD) and v0 (unversioned) blobs.
const versionV2 byte = 0x02

// blindIndexDomainLabel is the fixed context string mixed into the per-domain
// blind-index subkey derivation. Bumping it re-derives every blind-index
// subkey (a scheme change requiring a full re-index), so it is versioned.
const blindIndexDomainLabel = "hexago-blind-index-domain-v1\x00"

// aadFor returns the AES-GCM Additional Authenticated Data for a v2 ciphertext
// in the given domain. The version byte is folded in so that stripping the
// stored 0x02 prefix (a downgrade attempt) also invalidates the AAD, and the
// domain string binds the ciphertext to its originating field: opening for a
// different domain fails authentication.
func aadFor(domain string) []byte {
	aad := make([]byte, 0, 1+len(domain))
	aad = append(aad, versionV2)
	aad = append(aad, domain...)
	return aad
}

// Encryptor satisfies the generated shared.Encryptor port.
// The zero value is not usable; call [New] or [NewWithRotationKeys].
type Encryptor struct {
	// primary is the AEAD used for all new Encrypt calls.
	primary cipher.AEAD
	// fallbacks are additional AEADs accepted by Decrypt only (key-rotation
	// keys). They are tried in order after primary fails.
	fallbacks []cipher.AEAD
	indexKey  []byte
}

// Errors returned by New / NewWithRotationKeys.
var (
	// ErrEncryptionKeyLen is returned by New when the encryption key is not 16, 24, or 32 bytes.
	ErrEncryptionKeyLen = errors.New("encryption key must be 16, 24, or 32 bytes (AES-128/192/256)")
	// ErrIndexKeyLen is returned by New when the HMAC index key is shorter than 32 bytes.
	ErrIndexKeyLen = errors.New("index key must be at least 32 bytes")
	// ErrKeysIdentical is returned by New when the encryption key and index key are equal or one is a contiguous byte run of the other (near-identical keys are not detected).
	ErrKeysIdentical = errors.New("encryption key and index key must be distinct")
)

// Errors returned by Decrypt.
var (
	// ErrCiphertextEncoding is returned by Decrypt when the input is not valid base64.
	ErrCiphertextEncoding = errors.New("ciphertext is not valid base64")
	// ErrCiphertextTooShort is returned by Decrypt when the decoded bytes are
	// shorter than the GCM nonce size plus the GCM authentication tag overhead
	// (12 + 16 = 28 bytes for AES-GCM). A blob in the range [nonceSize,
	// nonceSize+overhead) has the nonce present but a partial or absent tag —
	// it is structurally invalid and cannot be a valid ciphertext produced by
	// Encrypt, regardless of key.
	ErrCiphertextTooShort = errors.New("ciphertext shorter than nonce size")
	// ErrCiphertextInvalid is returned by Decrypt when AES-GCM authentication fails (wrong key or tampered data).
	ErrCiphertextInvalid = errors.New("ciphertext failed authentication")
)

// New builds an Encryptor with a single encryption key (no rotation fallbacks).
//
//   - encryptionKey must be 16, 24, or 32 bytes (selects AES-128/192/256).
//   - indexKey must be at least 32 bytes (HMAC-SHA256 block size).
//   - The keys must be distinct: New rejects equal keys and any case where one
//     key appears as a contiguous byte run inside the other (prefix, suffix or
//     embedded overlap) with [ErrKeysIdentical]. That is a guard against reusing
//     the same secret for both roles, NOT a test of independence: two keys that
//     differ by a single byte pass. Generate each key from a CSPRNG, or derive
//     them from one master secret with HKDF and distinct info labels; never
//     derive one by editing the other.
//
// To support zero-downtime key rotation, use [NewWithRotationKeys] instead.
func New(encryptionKey, indexKey []byte) (*Encryptor, error) {
	return NewWithRotationKeys(encryptionKey, indexKey)
}

// NewWithRotationKeys builds an Encryptor with a primary encryption key and
// zero or more decrypt-only rotation keys.
//
//   - encryptionKey is the primary key — used by [Encrypt] for all new writes.
//   - indexKey is the HMAC-SHA256 blind-index key shared across all key generations.
//   - decryptOnlyKeys are additional AES keys accepted by [Decrypt] only. Pass
//     the previous primary key here during a zero-downtime rotation window.
//     Each fallback key must satisfy the same size constraints as encryptionKey.
//
// Key-overlap checks apply between encryptionKey and indexKey only. Fallback
// keys are not checked against indexKey (they're used only for decryption and
// may legitimately overlap; operators own the key-management discipline).
//
// Rotation workflow:
//  1. Generate a new encryptionKey.
//  2. Deploy with NewWithRotationKeys(newKey, indexKey, oldKey) — new writes
//     use newKey; existing rows encrypted with oldKey are still readable.
//  3. Re-encrypt all rows (run a migration that reads + re-encrypts each row).
//  4. Remove oldKey from the rotation list and redeploy.
func NewWithRotationKeys(encryptionKey, indexKey []byte, decryptOnlyKeys ...[]byte) (*Encryptor, error) {
	switch len(encryptionKey) {
	case 16, 24, 32:
	default:
		return nil, fmt.Errorf("%w: got %d", ErrEncryptionKeyLen, len(encryptionKey))
	}
	if len(indexKey) < 32 {
		return nil, fmt.Errorf("%w: got %d", ErrIndexKeyLen, len(indexKey))
	}
	// Reject any overlap between encryptionKey and indexKey at any offset —
	// not just prefix overlap. A substring of indexKey that equals encryptionKey
	// is unsafe: an attacker who recovers the encryption key can scan indexKey
	// byte-by-byte to reconstruct it, and vice versa. This extends #sec-C5
	// (which only checked prefix overlap) to all offsets.
	if containsSubslice(indexKey, encryptionKey) || containsSubslice(encryptionKey, indexKey) {
		return nil, ErrKeysIdentical
	}

	primary, err := newAEAD(encryptionKey)
	if err != nil {
		return nil, err
	}

	var fallbacks []cipher.AEAD
	for i, dk := range decryptOnlyKeys {
		switch len(dk) {
		case 16, 24, 32:
		default:
			return nil, fmt.Errorf("%w: decryptOnlyKeys[%d] got %d", ErrEncryptionKeyLen, i, len(dk))
		}
		fb, err := newAEAD(dk)
		if err != nil {
			return nil, fmt.Errorf("decryptOnlyKeys[%d]: %w", i, err)
		}
		fallbacks = append(fallbacks, fb)
	}

	// Defensive copy so callers can't mutate the key material after construction.
	keyCopy := append([]byte(nil), indexKey...)
	return &Encryptor{primary: primary, fallbacks: fallbacks, indexKey: keyCopy}, nil
}

// newAEAD creates an AES-GCM AEAD from a raw key.
func newAEAD(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("new cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("new gcm: %w", err)
	}
	return aead, nil
}

// containsSubslice reports whether b contains sub as a contiguous subsequence
// at any byte offset. This is used to detect key overlap at all positions, not
// just the prefix (fixing #2432 which only checked prefix overlap).
func containsSubslice(b, sub []byte) bool {
	if len(sub) == 0 || len(sub) > len(b) {
		return false
	}
	for i := 0; i <= len(b)-len(sub); i++ {
		if bytes.Equal(b[i:i+len(sub)], sub) {
			return true
		}
	}
	return false
}

// Encrypt AES-GCM-seals plaintext with a fresh 12-byte nonce and
// returns base64( 0x02 || nonce || ciphertext || tag ).
//
// domain is a stable per-field label (e.g. "User.email") folded into the
// AEAD's Additional Authenticated Data so the ciphertext is cryptographically
// bound to its field. [Decrypt] must be called with the identical domain — a
// ciphertext moved to a DIFFERENT field (or entity) and decrypted under that
// field's domain fails authentication. This binding is COLUMN/FIELD-LEVEL
// only, NOT row-level: the domain does not vary per row, so a ciphertext
// copied to another row of the SAME field still authenticates there.
//
// The leading 0x02 byte is the version tag (v2 format) that enables [Decrypt]
// to select the domain-AAD open path and distinguish new ciphertexts from
// legacy v1 (0x01-prefixed, nil-AAD) and v0 (unversioned, nil-AAD)
// ciphertexts, both still accepted by [Decrypt] for backward compatibility.
func (e *Encryptor) Encrypt(domain, plaintext string) (string, error) {
	nonce := make([]byte, e.primary.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("nonce: %w", err)
	}
	// Build: 0x02 || nonce || sealed, with AAD = 0x02 || domain.
	payload := make([]byte, 0, 1+len(nonce)+len(plaintext)+e.primary.Overhead())
	payload = append(payload, versionV2)
	payload = append(payload, nonce...)
	payload = e.primary.Seal(payload, nonce, []byte(plaintext), aadFor(domain))
	return base64.StdEncoding.EncodeToString(payload), nil
}

// Decrypt reverses Encrypt. It accepts the new versioned v2 format
// (base64( 0x02 || nonce || sealed ), sealed with the domain AAD), the earlier
// v1 format (base64( 0x01 || nonce || sealed ), nil AAD), and the legacy v0
// format (base64( nonce || sealed ) with no version prefix, nil AAD) — enabling
// zero-downtime key rotation and backward-compatibility with existing rows.
//
// domain must match the value passed to [Encrypt] for this field. For v2
// ciphertexts it is folded into the AEAD's Additional Authenticated Data, so a
// mismatched domain (a ciphertext moved to another field or entity) fails
// authentication — this is COLUMN/FIELD-LEVEL binding only, NOT row-level:
// the domain is constant across rows of the same field, so a ciphertext
// copied to a different row of the SAME field still authenticates and
// decrypts. Legacy v1/v0 ciphertexts were written without domain binding
// and open regardless of domain.
//
// When [NewWithRotationKeys] was used to configure fallback keys, Decrypt
// tries the primary key first, then each fallback in order, for v0, v1, and v2
// ciphertexts.
//
// Returns [ErrCiphertextInvalid] on any tampering (wrong nonce, flipped bit,
// wrong key, wrong domain). Returns [ErrCiphertextTooShort] when the decoded
// blob is too short to contain a valid ciphertext. Returns
// [ErrCiphertextEncoding] when the input is not valid base64.
func (e *Encryptor) Decrypt(domain, ciphertext string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(ciphertext)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrCiphertextEncoding, err)
	}

	// Determine the format from the first decoded byte:
	//   v2: 0x02 prefix; payload = raw[1:]; opened with the domain AAD.
	//   v1: 0x01 prefix; payload = raw[1:]; opened with nil AAD (legacy).
	//   v0: no prefix;   payload = raw[0:]; opened with nil AAD (legacy).
	//
	// Minimum valid raw length:
	//   v2/v1: 1 (version) + 12 (nonce) + 16 (tag) = 29 bytes
	//   v0:    12 (nonce) + 16 (tag) = 28 bytes
	//
	// A v0 ciphertext whose first random nonce byte happens to be 0x02 or
	// 0x01 (2/256) is first tried under the matching versioned path; that
	// AEAD open fails and we fall through to the v0 path, so no real v0
	// ciphertext is mis-rejected. Likewise a domain-bound v2 blob whose 0x02
	// prefix is stripped to 0x01/0x00 by an attacker fails the nil-AAD v1/v0
	// opens — domain binding cannot be downgraded.

	aeads := append([]cipher.AEAD{e.primary}, e.fallbacks...)
	minVersioned := 1 + e.primary.NonceSize() + e.primary.Overhead()

	// Try v2 (domain-bound) first when the header byte matches.
	if len(raw) >= minVersioned && raw[0] == versionV2 {
		if pt, ok := tryDecrypt(raw[1:], aeads, aadFor(domain)); ok {
			return pt, nil
		}
	}

	// Try v1 (legacy versioned, nil AAD) when the header byte matches.
	if len(raw) >= minVersioned && raw[0] == versionV1 {
		if pt, ok := tryDecrypt(raw[1:], aeads, nil); ok {
			return pt, nil
		}
	}

	// Try v0 (legacy unversioned, nil AAD) — also handles the false-version case.
	ns := e.primary.NonceSize()
	if len(raw) < ns+e.primary.Overhead() {
		return "", ErrCiphertextTooShort
	}
	if pt, ok := tryDecrypt(raw, aeads, nil); ok {
		return pt, nil
	}

	return "", ErrCiphertextInvalid
}

// tryDecrypt attempts to decrypt payload (nonce||sealed) with each AEAD in
// order, using aad as the Additional Authenticated Data. Returns
// (plaintext, true) on the first success, or ("", false) if all AEADs fail.
func tryDecrypt(payload []byte, aeads []cipher.AEAD, aad []byte) (string, bool) {
	for _, a := range aeads {
		ns := a.NonceSize()
		if len(payload) < ns+a.Overhead() {
			continue
		}
		nonce, sealed := payload[:ns], payload[ns:]
		pt, err := a.Open(nil, nonce, sealed, aad)
		if err == nil {
			return string(pt), true
		}
	}
	return "", false
}

// HMAC returns hex(HMAC-SHA256(fieldKey(domain), plaintext)), where
// fieldKey(domain) is a per-field subkey derived from the shared index key.
//
// Deterministic within a domain, so equal plaintexts in the same field
// produce equal digests — suitable for equality lookups without storing the
// plaintext, at the price of revealing equality and frequency within the
// field (see "What the blind index leaks" in the package doc). Across domains the derived subkeys differ, so the same plaintext
// in two different fields (or entities) yields different digests: a read-only
// database observer cannot JOIN `*_hash` columns to learn cross-field
// plaintext equality (blind-index domain separation).
//
// The domain MUST match between the write side (index column population) and
// the read side (equality/ref lookups) for search to work; the generator
// derives it from the same entity+field on both.
func (e *Encryptor) HMAC(domain, plaintext string) string {
	mac := hmac.New(sha256.New, e.fieldKey(domain))
	_, _ = mac.Write([]byte(plaintext))
	return hex.EncodeToString(mac.Sum(nil))
}

// fieldKey derives a per-domain blind-index subkey from the shared index key:
// HMAC-SHA256(indexKey, blindIndexDomainLabel || domain). Feeding the domain
// through key derivation (rather than concatenating it with the plaintext)
// avoids any cross-domain input-boundary ambiguity — distinct domains yield
// independent subkeys, while a fixed domain yields a fixed subkey so lookups
// stay deterministic.
func (e *Encryptor) fieldKey(domain string) []byte {
	k := hmac.New(sha256.New, e.indexKey)
	_, _ = k.Write([]byte(blindIndexDomainLabel))
	_, _ = k.Write([]byte(domain))
	return k.Sum(nil)
}

// TrigramInputMaxRunes is the maximum rune length of the plaintext fed
// to [Encryptor.Trigrams] before it is truncated. Trigrams are used to
// build a searchable blind index; only the first TrigramInputMaxRunes
// runes contribute to distinct trigrams — additional characters beyond
// this cap produce diminishing search coverage gains while creating
// unbounded write amplification (one HMAC per distinct trigram). 200
// runes yields at most 198 distinct trigrams per field, which covers
// every realistic search prefix for entity names, emails, and titles.
//
// Truncation is lossy by design: a value longer than TrigramInputMaxRunes
// cannot be found by a suffix that falls entirely past the cap. This is
// acceptable for index generation (where near-prefix matches are the
// dominant case). If full-value trigram coverage is required, increase
// the cap — but note that very large inputs may produce hundreds of
// HMAC calls per indexed row.
const TrigramInputMaxRunes = 200

// Trigrams returns a domain-separated HMAC per distinct lowercase 3-character
// sliding window of plaintext. Empty string or input shorter than 3 runes
// returns nil. Duplicates are de-duplicated. Used for substring search
// without storing the plaintext. The digests still leak: they are
// deterministic per field, so a database reader sees shared and frequent
// trigrams, and a writer of chosen values who can read the index can build a
// dictionary and recover other rows' content (see "What the blind index
// leaks" in the package doc). Do not use trigram indexes on highly sensitive
// fields.
//
// Each trigram digest is domain-scoped via [Encryptor.HMAC], so the same
// trigram in two different fields produces different index values — the same
// cross-field correlation protection the exact-match blind index gets. The
// domain MUST match between write-side index population and read-side
// substring lookups.
//
// Inputs longer than [TrigramInputMaxRunes] runes are truncated before
// trigram generation to bound the number of HMAC calls per indexed
// write. See [TrigramInputMaxRunes] for the rationale and the lossy
// coverage trade-off.
//
// The truncation is applied to the raw byte length BEFORE the O(n)
// strings.ToLower + rune-decode preprocessing pass, not after, so an
// oversized plaintext (bounded only by the caller's own body-size limit,
// not by this cap) cannot force unbounded preprocessing work ahead of the
// cap taking effect (#4255).
func (e *Encryptor) Trigrams(domain, plaintext string) []string {
	// TrigramInputMaxRunes*utf8.UTFMax bytes is guaranteed to hold the first
	// TrigramInputMaxRunes runes intact (utf8.UTFMax is the max byte-length
	// of any single rune), so byte-slicing here before ToLower never changes
	// which trigrams are produced relative to decoding the full string and
	// truncating afterward — strings.ToLower/unicode.ToLower is a
	// 1-rune-to-1-rune mapping, so it cannot change the rune count either.
	// A cut mid-sequence only ever corrupts trailing bytes beyond the
	// TrigramInputMaxRunes'th rune, which the rune-count truncation below
	// discards anyway.
	capped := plaintext
	if maxBytes := TrigramInputMaxRunes * utf8.UTFMax; len(capped) > maxBytes {
		capped = capped[:maxBytes]
	}
	lower := strings.ToLower(capped)
	runes := []rune(lower)
	if len(runes) > TrigramInputMaxRunes {
		runes = runes[:TrigramInputMaxRunes]
	}
	if len(runes) < 3 {
		return nil
	}
	seen := make(map[string]struct{}, len(runes))
	out := make([]string, 0, len(runes)-2)
	for i := 0; i+3 <= len(runes); i++ {
		tri := string(runes[i : i+3])
		if _, ok := seen[tri]; ok {
			continue
		}
		seen[tri] = struct{}{}
		out = append(out, e.HMAC(domain, tri))
	}
	return out
}
