package encryptor

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"runtime"
	"strings"
	"testing"
)

// TestNew_PrefixOverlapRejected pins that New rejects a key pair where the
// encryptionKey is a byte-for-byte prefix of the indexKey. Before fix
// (#sec-C5), only exact equality was checked, so a 16-byte AES-128 key that
// equalled the first 16 bytes of a 32-byte HMAC key was incorrectly accepted
// even though the two keys shared all of their encryptionKey bytes.
func TestNew_PrefixOverlapRejected(t *testing.T) {
	cases := []struct {
		name    string
		encLen  int
		overlap bool
	}{
		{
			// 16-byte enc key matches first 16 bytes of 32-byte index key.
			name:    "16-byte-enc-prefix-of-32-byte-idx",
			encLen:  16,
			overlap: true,
		},
		{
			// 24-byte enc key matches first 24 bytes of 32-byte index key.
			name:    "24-byte-enc-prefix-of-32-byte-idx",
			encLen:  24,
			overlap: true,
		},
		{
			// 32-byte enc key matches 32-byte index key (exact equal — already caught).
			name:    "32-byte-exact-equal",
			encLen:  32,
			overlap: true,
		},
		{
			// 16-byte enc key that does NOT match first 16 bytes of index key.
			name:    "16-byte-enc-distinct-from-idx",
			encLen:  16,
			overlap: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Build indexKey (32 bytes) and optionally copy encryptionKey into
			// its prefix so the keys share all bytes.
			idxKey := make([]byte, 32)
			encKey := make([]byte, tc.encLen)

			if tc.overlap {
				// Fill both with the same deterministic pattern so
				// encKey == idxKey[:len(encKey)].
				for i := range idxKey {
					idxKey[i] = byte(i + 1)
				}
				copy(encKey, idxKey[:tc.encLen])
			} else {
				// Make them genuinely distinct: idxKey all 0x01, encKey all 0x02.
				for i := range idxKey {
					idxKey[i] = 0x01
				}
				for i := range encKey {
					encKey[i] = 0x02
				}
			}

			_, err := New(encKey, idxKey)
			if tc.overlap {
				if !errors.Is(err, ErrKeysIdentical) {
					t.Errorf("New with prefix-overlap: got %v, want ErrKeysIdentical", err)
				}
			} else {
				if err != nil {
					t.Errorf("New with distinct keys: unexpected error %v", err)
				}
			}
		})
	}
}

// TestNew_EmbeddedOverlapRejected pins that New must reject key pairs where
// the encryptionKey appears as a substring of indexKey at ANY byte offset,
// not only as a prefix. The original fix (#sec-C5) only checked the prefix
// shape; this test covers embedded (non-prefix) overlap.
func TestNew_EmbeddedOverlapRejected(t *testing.T) {
	cases := []struct {
		name    string
		encKey  []byte
		idxKey  []byte
		wantErr error
	}{
		{
			// encKey matches idxKey[4:20] — embedded, not a prefix.
			name:    "16-byte-enc-embedded-in-idx-at-offset-4",
			encKey:  []byte{0xAA, 0xBB, 0xCC, 0xDD, 0xEE, 0xFF, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99, 0x00},
			idxKey:  append([]byte{0x01, 0x02, 0x03, 0x04}, append([]byte{0xAA, 0xBB, 0xCC, 0xDD, 0xEE, 0xFF, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99, 0x00}, []byte{0x05, 0x06, 0x07, 0x08, 0x09, 0x0A, 0x0B, 0x0C, 0x0D, 0x0E, 0x0F, 0x10}...)...),
			wantErr: ErrKeysIdentical,
		},
		{
			// encKey appears at idxKey[8:24] — deeper offset.
			name:    "16-byte-enc-embedded-in-idx-at-offset-8",
			encKey:  []byte{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08, 0x09, 0x0A, 0x0B, 0x0C, 0x0D, 0x0E, 0x0F, 0x10},
			idxKey:  append([]byte{0xAA, 0xBB, 0xCC, 0xDD, 0xEE, 0xFF, 0x11, 0x22}, append([]byte{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08, 0x09, 0x0A, 0x0B, 0x0C, 0x0D, 0x0E, 0x0F, 0x10}, []byte{0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99, 0x00}...)...),
			wantErr: ErrKeysIdentical,
		},
		{
			// Genuinely distinct keys — must succeed.
			name:    "distinct-keys-accepted",
			encKey:  []byte{0x01, 0x01, 0x01, 0x01, 0x01, 0x01, 0x01, 0x01, 0x01, 0x01, 0x01, 0x01, 0x01, 0x01, 0x01, 0x01},
			idxKey:  []byte{0x02, 0x02, 0x02, 0x02, 0x02, 0x02, 0x02, 0x02, 0x02, 0x02, 0x02, 0x02, 0x02, 0x02, 0x02, 0x02, 0x02, 0x02, 0x02, 0x02, 0x02, 0x02, 0x02, 0x02, 0x02, 0x02, 0x02, 0x02, 0x02, 0x02, 0x02, 0x02},
			wantErr: nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := New(tc.encKey, tc.idxKey)
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("New: got %v, want %v", err, tc.wantErr)
			}
		})
	}
}

// TestKeyRotation_RoundtripWithNewAndOldKeys pins that Decrypt must succeed
// for ciphertexts produced by either the primary key or a rotation (fallback)
// key. Design properties tested:
//
//  1. A ciphertext encrypted with the NEW primary key is decryptable by the
//     encryptor that holds it as primary.
//  2. A ciphertext encrypted with the OLD key (now a fallback-only key) is
//     still decryptable after rotation.
//  3. A ciphertext encrypted in the legacy v0 (unversioned) format is still
//     decryptable after rotation (backward compatibility with stored rows).
//  4. A ciphertext encrypted with the new key is NOT decryptable by an
//     encryptor that holds only the old key.
func TestKeyRotation_RoundtripWithNewAndOldKeys(t *testing.T) {
	// Build two distinct 32-byte keys.
	oldKey := make([]byte, 32)
	newKey := make([]byte, 32)
	idxKey := make([]byte, 32)
	for i := range oldKey {
		oldKey[i] = byte(0x10 + i)
		newKey[i] = byte(0x50 + i)
		idxKey[i] = byte(0xA0 + i)
	}

	// Encryptor using old key only (simulates the state before rotation).
	oldEnc, err := New(oldKey, idxKey)
	if err != nil {
		t.Fatalf("New(oldKey): %v", err)
	}

	// Encrypt a value with the old key.
	plaintext := "sensitive-value"
	ctOld, err := oldEnc.Encrypt(testDomain, plaintext)
	if err != nil {
		t.Fatalf("Encrypt with old key: %v", err)
	}

	// --- Rotation: build new encryptor with newKey as primary + oldKey as fallback ---
	rotEnc, err := NewWithRotationKeys(newKey, idxKey, oldKey)
	if err != nil {
		t.Fatalf("NewWithRotationKeys: %v", err)
	}

	// Property 1: new writes use the new key and are decryptable.
	ctNew, err := rotEnc.Encrypt(testDomain, plaintext)
	if err != nil {
		t.Fatalf("Encrypt with new key: %v", err)
	}
	got, err := rotEnc.Decrypt(testDomain, ctNew)
	if err != nil {
		t.Fatalf("Decrypt new ciphertext: %v", err)
	}
	if got != plaintext {
		t.Errorf("Decrypt new: got %q, want %q", got, plaintext)
	}

	// Property 2: old ciphertext (v2 domain-bound format from the old encryptor)
	// is still decryptable via the fallback key when opened with the same domain.
	got, err = rotEnc.Decrypt(testDomain, ctOld)
	if err != nil {
		t.Fatalf("Decrypt old ciphertext via fallback: %v", err)
	}
	if got != plaintext {
		t.Errorf("Decrypt old: got %q, want %q", got, plaintext)
	}

	// Property 3: legacy v0 (unversioned) ciphertext is still decryptable.
	// Construct a v0 blob manually: base64( nonce(12) || sealed ).
	// We build it using the old AEAD directly via a helper.
	v0CT := buildLegacyV0Ciphertext(t, oldKey, plaintext)
	got, err = rotEnc.Decrypt(testDomain, v0CT)
	if err != nil {
		t.Fatalf("Decrypt legacy v0 via fallback: %v", err)
	}
	if got != plaintext {
		t.Errorf("Decrypt v0: got %q, want %q", got, plaintext)
	}

	// Property 4: a ciphertext from the new key is NOT decryptable by old-only.
	_, err = oldEnc.Decrypt(testDomain, ctNew)
	if !errors.Is(err, ErrCiphertextInvalid) {
		t.Errorf("old-only decrypt of new ciphertext: got %v, want ErrCiphertextInvalid", err)
	}
}

// buildLegacyV0Ciphertext constructs a legacy v0 ciphertext (no version byte)
// using the given AES key. This simulates a ciphertext that was stored before
// the versioned format was introduced.
func buildLegacyV0Ciphertext(t *testing.T, key []byte, plaintext string) string {
	t.Helper()
	aead, err := newAEAD(key)
	if err != nil {
		t.Fatalf("buildLegacyV0Ciphertext: newAEAD: %v", err)
	}
	nonce := make([]byte, aead.NonceSize())
	// Use a deterministic nonce for reproducibility (not for production use).
	for i := range nonce {
		nonce[i] = byte(i + 1)
	}
	// v0 format: nonce || sealed (no version prefix).
	sealed := aead.Seal(nonce, nonce, []byte(plaintext), nil)
	return base64.StdEncoding.EncodeToString(sealed)
}

// TestDecrypt_LegacyV0BackwardCompat pins backward compatibility:
// Decrypt must handle ciphertexts that were stored before the versioned format
// was introduced (v0 = base64( nonce || sealed ), no version prefix).
// This is the mandatory test for the critical backward-compat requirement.
func TestDecrypt_LegacyV0BackwardCompat(t *testing.T) {
	encKey := make([]byte, 32)
	idxKey := make([]byte, 32)
	for i := range encKey {
		encKey[i] = byte(0x20 + i)
		idxKey[i] = byte(0x80 + i)
	}
	e, err := New(encKey, idxKey)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	cases := []string{"", "hello world", "日本語テスト", strings.Repeat("x", 128)}
	for _, pt := range cases {
		v0CT := buildLegacyV0Ciphertext(t, encKey, pt)
		got, err := e.Decrypt(testDomain, v0CT)
		if err != nil {
			t.Errorf("Decrypt v0 %q: %v", pt, err)
			continue
		}
		if got != pt {
			t.Errorf("Decrypt v0: got %q, want %q", got, pt)
		}
	}
}

// TestNewWithRotationKeys_InvalidFallbackKeyRejected ensures that a fallback
// key of an invalid length is rejected at construction time, not silently
// ignored (fail-fast principle).
func TestNewWithRotationKeys_InvalidFallbackKeyRejected(t *testing.T) {
	newKey := make([]byte, 32)
	idxKey := make([]byte, 32)
	idxKey[0] = 0x01
	badFallback := make([]byte, 10) // invalid AES key size

	_, err := NewWithRotationKeys(newKey, idxKey, badFallback)
	if !errors.Is(err, ErrEncryptionKeyLen) {
		t.Errorf("NewWithRotationKeys with bad fallback: got %v, want ErrEncryptionKeyLen", err)
	}
}

// TestEncrypt_NewFormatHasVersionByte pins that new ciphertexts carry the v2
// version byte as the first decoded byte. Callers relying on the raw binary
// layout (e.g. a migration tool) must be able to detect the format.
func TestEncrypt_NewFormatHasVersionByte(t *testing.T) {
	encKey := make([]byte, 32)
	idxKey := make([]byte, 32)
	idxKey[0] = 0x01
	e, err := New(encKey, idxKey)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ct, err := e.Encrypt(testDomain, "test")
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	raw, err := base64.StdEncoding.DecodeString(ct)
	if err != nil {
		t.Fatalf("DecodeString: %v", err)
	}
	if len(raw) == 0 || raw[0] != versionV2 {
		t.Errorf("first byte = %02x, want %02x (versionV2)", raw[0], versionV2)
	}
}

// TestTrigrams_CapBoundary pins that inputs longer than TrigramInputMaxRunes
// are truncated before trigram generation. Design property: the number of
// output trigrams must never exceed TrigramInputMaxRunes - 2 (the maximum
// distinct trigrams for a TrigramInputMaxRunes-rune window), regardless of
// how long the input is.
//
// The test also asserts that an input of exactly TrigramInputMaxRunes runes
// produces the same trigrams as an input that is TrigramInputMaxRunes + N
// runes with the same prefix — confirming that the cap is a prefix-truncation,
// not a hash of the full input.
func TestTrigrams_CapBoundary(t *testing.T) {
	encKey := make([]byte, 32)
	idxKey := make([]byte, 32)
	idxKey[0] = 0x01 // ensure distinct
	e, err := New(encKey, idxKey)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// Build a string of TrigramInputMaxRunes distinct runes (all 'a') so we
	// can compute the max number of possible distinct trigrams precisely.
	atCap := strings.Repeat("a", TrigramInputMaxRunes)
	overCap := atCap + strings.Repeat("b", 100) // 100 extra runes beyond cap

	triAtCap := e.Trigrams(testDomain, atCap)
	triOverCap := e.Trigrams(testDomain, overCap)

	// The "aaa…" string deduplicates to exactly 1 trigram ("aaa").
	if len(triAtCap) != 1 {
		t.Errorf("at-cap: len(trigrams) = %d, want 1 (all-same-rune deduplicates)", len(triAtCap))
	}
	// The over-cap input shares the same "a…" prefix, so after truncation it
	// produces the same single trigram as at-cap.
	if len(triOverCap) != 1 {
		t.Errorf("over-cap: len(trigrams) = %d, want 1 (truncated to same prefix)", len(triOverCap))
	}
	if len(triAtCap) > 0 && len(triOverCap) > 0 && triAtCap[0] != triOverCap[0] {
		t.Errorf("over-cap trigram[0] = %q, want same as at-cap %q", triOverCap[0], triAtCap[0])
	}

	// A mixed string of TrigramInputMaxRunes + 50 runes where the first
	// TrigramInputMaxRunes are "a-z" cycling and the suffix is all uppercase Z.
	// Trigrams of the at-cap prefix must equal trigrams of the over-cap
	// string — confirming only the prefix is indexed.
	var prefix strings.Builder
	for i := range TrigramInputMaxRunes {
		prefix.WriteByte(byte('a' + i%26))
	}
	prefixStr := prefix.String()
	overCapMixed := prefixStr + strings.Repeat("Z", 50)

	triPrefix := e.Trigrams(testDomain, prefixStr)
	triMixed := e.Trigrams(testDomain, overCapMixed)
	if len(triPrefix) != len(triMixed) {
		t.Errorf("mixed: prefix trigrams len %d != over-cap mixed trigrams len %d",
			len(triPrefix), len(triMixed))
	}
	for i := range triPrefix {
		if triPrefix[i] != triMixed[i] {
			t.Errorf("mixed: trigram[%d]: prefix=%q, over-cap=%q — cap not applied correctly",
				i, triPrefix[i], triMixed[i])
		}
	}
}

// trigramsBytesAllocated returns the number of heap bytes allocated by a
// single call to f, using runtime.MemStats.TotalAlloc deltas (not
// testing.AllocsPerRun, which reports allocation *count* — for an all-ASCII
// input, strings.ToLower and []rune(...) each perform exactly ONE allocation
// regardless of input length, so a count-based measurement cannot
// distinguish "preprocessed 200 bytes" from "preprocessed 5,000,000 bytes";
// a byte-based measurement can).
func trigramsBytesAllocated(f func()) uint64 {
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	f()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// TestTrigrams_CapAppliesPrePreprocess pins the rule that the TrigramInputMaxRunes
// cap must be applied to a byte-length-bounded prefix of the input BEFORE
// the O(n) strings.ToLower + rune-decode preprocessing pass, not after that
// pass has already walked the full plaintext.
//
// Design property: a pre-cap implementation preprocesses only
// ~TrigramInputMaxRunes*utf8.UTFMax bytes regardless of input length, so the
// heap bytes allocated by a 5MB plaintext call and a
// TrigramInputMaxRunes-sized plaintext call stay within a small constant
// factor of each other. A post-cap implementation (ToLower + []rune over the
// FULL plaintext, truncated only afterward) allocates a full-length lowered
// string (~5MB) plus a full-length []rune slice (~5,000,000 * 4 bytes) for
// the huge input — roughly three orders of magnitude more than the
// cap-sized input allocates — so this test goes RED without the fix
// (measured pre-fix: ~25MB vs ~13.6KB; post-fix: ~16.6KB vs ~13.6KB).
func TestTrigrams_CapAppliesPrePreprocess(t *testing.T) {
	encKey := make([]byte, 32)
	idxKey := make([]byte, 32)
	idxKey[0] = 0x01
	e, err := New(encKey, idxKey)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	huge := strings.Repeat("A", 5_000_000) // bounded only by the caller's own body-size limit
	small := strings.Repeat("A", TrigramInputMaxRunes)

	bytesHuge := trigramsBytesAllocated(func() {
		_ = e.Trigrams(testDomain, huge)
	})
	bytesSmall := trigramsBytesAllocated(func() {
		_ = e.Trigrams(testDomain, small)
	})

	if bytesHuge > bytesSmall*10 {
		t.Errorf("#4255: Trigrams(5MB input) allocated %d bytes vs Trigrams(cap-sized input) allocated %d bytes — "+
			"preprocessing cost scales with input length, so the cap is not being applied before ToLower/[]rune",
			bytesHuge, bytesSmall)
	}
}

// TestNew_KeyDistinctnessContract pins the documented scope of the key
// check: equal and contained keys are rejected, while keys that merely
// differ by a byte are accepted (the guard is not an independence test, and
// the godoc says so).
func TestNew_KeyDistinctnessContract(t *testing.T) {
	enc := bytes.Repeat([]byte{0x11}, 32)
	idx := bytes.Repeat([]byte{0x22}, 32)

	if _, err := New(enc, idx); err != nil {
		t.Fatalf("distinct keys: %v", err)
	}
	if _, err := New(enc, enc); !errors.Is(err, ErrKeysIdentical) {
		t.Errorf("equal keys: got %v, want ErrKeysIdentical", err)
	}
	embedded := append(append([]byte{0x33}, enc...), bytes.Repeat([]byte{0x44}, 31)...)
	if _, err := New(enc, embedded); !errors.Is(err, ErrKeysIdentical) {
		t.Errorf("embedded key: got %v, want ErrKeysIdentical", err)
	}
	near := append([]byte(nil), enc...)
	near[len(near)-1] ^= 0xff
	if _, err := New(enc, near); err != nil {
		t.Errorf("one-byte-different keys are documented as accepted, got %v", err)
	}
}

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

// TestDecrypt_WrongDomainFails pins that a v2 ciphertext is bound to its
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

// TestHMAC_DomainSeparation pins that the SAME plaintext in two different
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

// TestTrigrams_DomainSeparation pins domain separation for the substring index: the same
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

// TestDecrypt_StructurallyTruncatedReturnsErrCiphertextTooShort pins the case where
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
// Encrypt → Decrypt roundtrip still works after the threshold change.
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
