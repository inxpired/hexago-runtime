package auth

import (
	"errors"
	"strings"
	"testing"
)

// TestHashPassword_TooLong pins that HashPassword rejects plaintext longer
// than MaxPasswordLen with ErrPasswordTooLong, preventing the 64 MiB
// Argon2id KDF from running on a megabyte-sized adversarial input (#sec-C2).
func TestHashPassword_TooLong(t *testing.T) {
	overLong := strings.Repeat("x", MaxPasswordLen+1)
	_, err := HashPassword(overLong)
	if !errors.Is(err, ErrPasswordTooLong) {
		t.Fatalf("HashPassword(len=%d): got %v, want ErrPasswordTooLong", len(overLong), err)
	}

	// Exactly at the limit must succeed.
	atLimit := strings.Repeat("y", MaxPasswordLen)
	_, err = HashPassword(atLimit)
	if err != nil {
		t.Fatalf("HashPassword(len=%d) at limit: unexpected error %v", len(atLimit), err)
	}
}

// TestVerifyPassword_TooLong pins that VerifyPassword rejects an over-long
// plaintext with ErrInvalidCredentials (not a distinct error that would leak
// that the input was over-length rather than simply wrong) before the KDF
// runs (#sec-C2).
func TestVerifyPassword_TooLong(t *testing.T) {
	// Build a valid hash for a short password so the PHC structure is correct.
	hash, err := HashPassword("short")
	if err != nil {
		t.Fatalf("HashPassword setup: %v", err)
	}

	overLong := strings.Repeat("z", MaxPasswordLen+1)
	got := VerifyPassword(overLong, hash)
	if !errors.Is(got, ErrInvalidCredentials) {
		t.Fatalf("VerifyPassword(overlong, validHash): got %v, want ErrInvalidCredentials", got)
	}

	// Verify that the correct short password still verifies (guard against
	// breaking the happy path).
	if err := VerifyPassword("short", hash); err != nil {
		t.Fatalf("VerifyPassword(correct): unexpected error %v", err)
	}
}
