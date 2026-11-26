package encryptor

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
)

// testDomain is a representative per-field domain label (entity.field) used by
// the roundtrip/HMAC tests. Domain binding is exercised explicitly by the
// cross-domain tests below.
const testDomain = "Widget.name"

func newTestEncryptor(t *testing.T) *Encryptor {
	t.Helper()
	encKey := make([]byte, 32)
	idxKey := make([]byte, 32)
	if _, err := rand.Read(encKey); err != nil {
		t.Fatalf("rand enc: %v", err)
	}
	if _, err := rand.Read(idxKey); err != nil {
		t.Fatalf("rand idx: %v", err)
	}
	e, err := New(encKey, idxKey)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return e
}

func TestNew_RejectsBadEncryptionKeyLength(t *testing.T) {
	idx := make([]byte, 32)
	for _, n := range []int{0, 8, 15, 17, 33} {
		_, err := New(make([]byte, n), idx)
		if !errors.Is(err, ErrEncryptionKeyLen) {
			t.Errorf("encKey len %d: got %v, want ErrEncryptionKeyLen", n, err)
		}
	}
	// Valid AES key lengths — use genuinely distinct keys (all-zeros encKey
	// would appear as an embedded substring of an all-zeros idx2 even with
	// idx2[0] set to 1, so fill the index key with a different byte pattern).
	for _, n := range []int{16, 24, 32} {
		idx2 := make([]byte, 32)
		for i := range idx2 {
			idx2[i] = 0xFF // all 0xFF — distinct from all-zeros encKey at every position
		}
		if _, err := New(make([]byte, n), idx2); err != nil {
			t.Errorf("encKey len %d: got %v, want nil", n, err)
		}
	}
}

func TestNew_RejectsShortIndexKey(t *testing.T) {
	enc := make([]byte, 32)
	for _, n := range []int{0, 16, 31} {
		_, err := New(enc, make([]byte, n))
		if !errors.Is(err, ErrIndexKeyLen) {
			t.Errorf("idxKey len %d: got %v, want ErrIndexKeyLen", n, err)
		}
	}
}

func TestNew_RejectsIdenticalKeys(t *testing.T) {
	k := make([]byte, 32)
	_, _ = rand.Read(k)
	_, err := New(k, k)
	if !errors.Is(err, ErrKeysIdentical) {
		t.Errorf("got %v, want ErrKeysIdentical", err)
	}
}

func TestNew_KeysAreCopiedDefensively(t *testing.T) {
	encKey := make([]byte, 32)
	idxKey := make([]byte, 32)
	idxKey[0] = 42
	e, err := New(encKey, idxKey)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	baseline := e.HMAC(testDomain, "sample")

	// Mutate caller's slice; encryptor should not be affected.
	for i := range idxKey {
		idxKey[i] = 0
	}
	if got := e.HMAC(testDomain, "sample"); got != baseline {
		t.Error("mutating caller's indexKey after New changed HMAC output")
	}
}

func TestEncryptDecrypt_Roundtrip(t *testing.T) {
	e := newTestEncryptor(t)
	cases := []string{"", "hello", "special !@#$ %^&*()", strings.Repeat("x", 1024), "日本語"}
	for _, pt := range cases {
		ct, err := e.Encrypt(testDomain, pt)
		if err != nil {
			t.Fatalf("Encrypt(%q): %v", pt, err)
		}
		got, err := e.Decrypt(testDomain, ct)
		if err != nil {
			t.Fatalf("Decrypt(%q): %v", pt, err)
		}
		if got != pt {
			t.Errorf("roundtrip: got %q, want %q", got, pt)
		}
	}
}

func TestEncrypt_FreshNonceEachCall(t *testing.T) {
	e := newTestEncryptor(t)
	a, err := e.Encrypt(testDomain, "same plaintext")
	if err != nil {
		t.Fatal(err)
	}
	b, err := e.Encrypt(testDomain, "same plaintext")
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Error("two Encrypt calls produced identical ciphertext — nonce not random")
	}
}

func TestDecrypt_TamperedCiphertextFails(t *testing.T) {
	e := newTestEncryptor(t)
	ct, err := e.Encrypt(testDomain, "secret")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := base64.StdEncoding.DecodeString(ct)
	raw[len(raw)-1] ^= 0x01 // flip one bit of the tag
	tampered := base64.StdEncoding.EncodeToString(raw)

	_, err = e.Decrypt(testDomain, tampered)
	if !errors.Is(err, ErrCiphertextInvalid) {
		t.Errorf("got %v, want ErrCiphertextInvalid", err)
	}
}

func TestDecrypt_RejectsGarbage(t *testing.T) {
	e := newTestEncryptor(t)
	if _, err := e.Decrypt(testDomain, "not base64!!!"); !errors.Is(err, ErrCiphertextEncoding) {
		t.Errorf("garbage base64: got %v", err)
	}
	shortB64 := base64.StdEncoding.EncodeToString([]byte("tiny"))
	if _, err := e.Decrypt(testDomain, shortB64); !errors.Is(err, ErrCiphertextTooShort) {
		t.Errorf("too short: got %v", err)
	}
}

func TestDecrypt_WrongKeyFails(t *testing.T) {
	e1 := newTestEncryptor(t)
	e2 := newTestEncryptor(t)
	ct, err := e1.Encrypt(testDomain, "secret")
	if err != nil {
		t.Fatal(err)
	}
	_, err = e2.Decrypt(testDomain, ct)
	if !errors.Is(err, ErrCiphertextInvalid) {
		t.Errorf("cross-key decrypt: got %v, want ErrCiphertextInvalid", err)
	}
}

// TestDecrypt_WrongDomainFails pins #3297: a v2 ciphertext is bound to its
// field via the AAD, so decrypting it under a DIFFERENT domain (the
// ciphertext-substitution / confused-deputy attack — moving a value from
// column A to column B) must fail authentication, not silently return the
// wrong plaintext as authentic.
func TestDecrypt_WrongDomainFails(t *testing.T) {
	e := newTestEncryptor(t)
	ct, err := e.Encrypt("User.email", "alice@example.com")
	if err != nil {
		t.Fatal(err)
	}
	// Correct domain succeeds.
	if got, err := e.Decrypt("User.email", ct); err != nil || got != "alice@example.com" {
		t.Fatalf("same-domain decrypt: got %q, %v", got, err)
	}
	// A different field's domain must reject the moved ciphertext.
	if _, err := e.Decrypt("User.ssn", ct); !errors.Is(err, ErrCiphertextInvalid) {
		t.Errorf("cross-domain decrypt: got %v, want ErrCiphertextInvalid", err)
	}
}

// TestDecrypt_VersionDowngradeFails pins that domain binding cannot be
// stripped: rewriting a v2 blob's 0x02 version byte to 0x01 (v1) or 0x00 must
// fail, because the AAD folded in the original 0x02 and the legacy paths open
// with a nil AAD.
func TestDecrypt_VersionDowngradeFails(t *testing.T) {
	e := newTestEncryptor(t)
	ct, err := e.Encrypt("User.email", "secret")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := base64.StdEncoding.DecodeString(ct)
	if raw[0] != versionV2 {
		t.Fatalf("expected v2 prefix 0x02, got %02x", raw[0])
	}
	for _, downgrade := range []byte{versionV1, 0x00} {
		raw[0] = downgrade
		got := base64.StdEncoding.EncodeToString(raw)
		if _, err := e.Decrypt("User.email", got); !errors.Is(err, ErrCiphertextInvalid) {
			t.Errorf("downgrade to %02x: got %v, want ErrCiphertextInvalid", downgrade, err)
		}
	}
}

// TestDecrypt_LegacyV1BackCompat pins that ciphertexts written by the previous
// release (0x01 prefix, nil AAD) still decrypt regardless of the domain passed
// — no migration is required for existing AES ciphertexts.
func TestDecrypt_LegacyV1BackCompat(t *testing.T) {
	e := newTestEncryptor(t)
	const pt = "legacy-v1-value"
	nonce := make([]byte, e.primary.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		t.Fatal(err)
	}
	payload := append([]byte{versionV1}, nonce...)
	payload = e.primary.Seal(payload, nonce, []byte(pt), nil) // nil AAD, as the old code did
	legacy := base64.StdEncoding.EncodeToString(payload)

	// Any domain must open it — legacy ciphertexts were not domain-bound.
	for _, dom := range []string{"User.email", "User.ssn", ""} {
		got, err := e.Decrypt(dom, legacy)
		if err != nil || got != pt {
			t.Errorf("v1 decrypt under domain %q: got %q, %v", dom, got, err)
		}
	}
}

// TestDecrypt_LegacyV0BackCompat pins that the oldest unversioned format
// (nonce || sealed, nil AAD) still decrypts — including the 1/256 case where
// the first random nonce byte collides with a version prefix.
func TestDecrypt_LegacyV0BackCompat(t *testing.T) {
	e := newTestEncryptor(t)
	const pt = "legacy-v0-value"
	// Force the leading nonce byte to 0x02 to exercise the false-v2 fallthrough.
	nonce := make([]byte, e.primary.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		t.Fatal(err)
	}
	nonce[0] = versionV2
	payload := e.primary.Seal(append([]byte(nil), nonce...), nonce, []byte(pt), nil)
	legacy := base64.StdEncoding.EncodeToString(payload)

	got, err := e.Decrypt("User.email", legacy)
	if err != nil || got != pt {
		t.Errorf("v0 decrypt (nonce[0]=0x02): got %q, %v", got, err)
	}
}

func TestHMAC_DeterministicAndDifferentiated(t *testing.T) {
	e := newTestEncryptor(t)
	// Same input + same domain → same digest (blind-index determinism).
	first, second := e.HMAC(testDomain, "foo"), e.HMAC(testDomain, "foo")
	if first != second {
		t.Error("HMAC not deterministic")
	}
	if e.HMAC(testDomain, "foo") == e.HMAC(testDomain, "bar") {
		t.Error("HMAC collided on distinct inputs")
	}
	// 32-byte SHA-256 digest = 64 hex chars.
	if got := len(e.HMAC(testDomain, "x")); got != 64 {
		t.Errorf("HMAC length = %d, want 64 hex chars", got)
	}
}

// TestHMAC_DomainSeparation pins #3382: the SAME plaintext in two different
// fields/entities must produce DIFFERENT blind-index digests, so a read-only
// database observer cannot JOIN `*_hash` columns across fields to learn
// cross-entity plaintext equality. Within a field the digest stays
// deterministic (equality-searchable).
func TestHMAC_DomainSeparation(t *testing.T) {
	e := newTestEncryptor(t)
	const shared = "alice@example.com"
	a := e.HMAC("User.email", shared)
	b := e.HMAC("Contract.owner_email", shared)
	if a == b {
		t.Error("same plaintext in different domains produced identical HMAC — no domain separation")
	}
	// Deterministic within a single domain (equality search must still work).
	if e.HMAC("User.email", shared) != a {
		t.Error("HMAC not deterministic within a domain")
	}
}

func TestHMAC_DifferentKeysDifferentDigests(t *testing.T) {
	e1 := newTestEncryptor(t)
	e2 := newTestEncryptor(t)
	if e1.HMAC(testDomain, "same") == e2.HMAC(testDomain, "same") {
		t.Error("different index keys produced same HMAC")
	}
}

func TestTrigrams_KnownInput(t *testing.T) {
	e := newTestEncryptor(t)
	got := e.Trigrams(testDomain, "John")
	// "john" → {"joh", "ohn"}
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2 for 'John'", len(got))
	}
	if got[0] != e.HMAC(testDomain, "joh") || got[1] != e.HMAC(testDomain, "ohn") {
		t.Error("trigrams not lowercased-HMAC'd as expected")
	}
}

// TestTrigrams_DomainSeparation pins #3382 for the substring index: the same
// trigram in two different fields yields different index values.
func TestTrigrams_DomainSeparation(t *testing.T) {
	e := newTestEncryptor(t)
	a := e.Trigrams("User.name", "John")
	b := e.Trigrams("Contract.title", "John")
	if len(a) != 2 || len(b) != 2 {
		t.Fatalf("unexpected trigram counts: %d, %d", len(a), len(b))
	}
	if a[0] == b[0] || a[1] == b[1] {
		t.Error("trigram indexes not domain-separated across fields")
	}
}

func TestTrigrams_ShortAndEmptyReturnNil(t *testing.T) {
	e := newTestEncryptor(t)
	for _, in := range []string{"", "a", "ab"} {
		if got := e.Trigrams(testDomain, in); got != nil {
			t.Errorf("Trigrams(%q) = %v, want nil", in, got)
		}
	}
}

func TestTrigrams_Deduplicates(t *testing.T) {
	e := newTestEncryptor(t)
	// "aaaa" → windows: aaa, aaa, aaa — should dedup to one.
	got := e.Trigrams(testDomain, "aaaa")
	if len(got) != 1 {
		t.Errorf("len = %d, want 1 deduplicated", len(got))
	}
}

func TestTrigrams_Unicode(t *testing.T) {
	e := newTestEncryptor(t)
	// 4 runes → 2 trigrams. If we bytewise-indexed, we'd mangle multibyte runes.
	got := e.Trigrams(testDomain, "日本語テ")
	if len(got) != 2 {
		t.Errorf("len = %d, want 2 rune-based trigrams", len(got))
	}
}

func TestNonceIsPrependedAndFixedSize(t *testing.T) {
	e := newTestEncryptor(t)
	ct1, _ := e.Encrypt(testDomain, "a")
	ct2, _ := e.Encrypt(testDomain, "b")
	raw1, _ := base64.StdEncoding.DecodeString(ct1)
	raw2, _ := base64.StdEncoding.DecodeString(ct2)
	// v2 format: 0x02 || nonce(12) || sealed. The nonce occupies raw[1:13].
	// raw[1:13] should differ between calls (fresh random nonce each time).
	if len(raw1) < 13 || len(raw2) < 13 {
		t.Fatalf("ciphertext too short: len1=%d len2=%d", len(raw1), len(raw2))
	}
	if raw1[0] != versionV2 || raw2[0] != versionV2 {
		t.Errorf("expected v2 version byte 0x02, got raw1[0]=%02x raw2[0]=%02x", raw1[0], raw2[0])
	}
	if bytes.Equal(raw1[1:13], raw2[1:13]) {
		t.Error("nonces identical across calls")
	}
}

// TestDecrypt_StructurallyTruncatedReturnsErrCiphertextTooShort pins #1994:
// a raw ciphertext in the range [nonceSize, nonceSize+overhead) passes the
// old nonce-only guard but fails aead.Open (missing tag bytes) and was
// misclassified as ErrCiphertextInvalid. The correct error is
// ErrCiphertextTooShort — a truncated blob is a structural problem, not an
// authentication failure. Only blobs of length >= nonceSize+overhead can
// carry a full tag and should reach aead.Open.
func TestDecrypt_StructurallyTruncatedReturnsErrCiphertextTooShort(t *testing.T) {
	e := newTestEncryptor(t)
	// GCM: nonce=12, tag=16 → minimum valid raw length is 28.
	// Lengths 12–27 have the nonce present but a partial (or absent) tag.
	for _, rawLen := range []int{12, 13, 15, 20, 27} {
		raw := make([]byte, rawLen)
		ct := base64.StdEncoding.EncodeToString(raw)
		_, err := e.Decrypt(testDomain, ct)
		if !errors.Is(err, ErrCiphertextTooShort) {
			t.Errorf("raw len %d: got %v, want ErrCiphertextTooShort", rawLen, err)
		}
	}
	// Length 28 (nonce+tag, zero payload) should NOT return ErrCiphertextTooShort —
	// it reaches aead.Open (and fails auth because it's not a valid ciphertext),
	// so it must return ErrCiphertextInvalid.
	raw28 := make([]byte, 28)
	ct28 := base64.StdEncoding.EncodeToString(raw28)
	_, err := e.Decrypt(testDomain, ct28)
	if !errors.Is(err, ErrCiphertextInvalid) {
		t.Errorf("raw len 28: got %v, want ErrCiphertextInvalid (valid length, bad tag)", err)
	}
}

// TestDecrypt_ValidRoundtripAfterThresholdFix confirms that a normal
// Encrypt → Decrypt roundtrip still works after the threshold change (#1994).
func TestDecrypt_ValidRoundtripAfterThresholdFix(t *testing.T) {
	e := newTestEncryptor(t)
	for _, pt := range []string{"", "hello world", "日本語"} {
		ct, err := e.Encrypt(testDomain, pt)
		if err != nil {
			t.Fatalf("Encrypt(%q): %v", pt, err)
		}
		got, err := e.Decrypt(testDomain, ct)
		if err != nil {
			t.Fatalf("Decrypt(%q): %v", pt, err)
		}
		if got != pt {
			t.Errorf("roundtrip: got %q, want %q", got, pt)
		}
	}
}
