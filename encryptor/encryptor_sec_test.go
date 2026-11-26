package encryptor

import (
	"bytes"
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

// TestNew_EmbeddedOverlapRejected pins #2432: New must reject key pairs where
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

// TestKeyRotation_RoundtripWithNewAndOldKeys pins #2448: Decrypt must succeed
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

// TestDecrypt_LegacyV0BackwardCompat pins #2448 backward compatibility:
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

// TestTrigrams_CapAppliesPrePreprocess pins #4255: the TrigramInputMaxRunes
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
// check (#5415): equal and contained keys are rejected, while keys that merely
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
