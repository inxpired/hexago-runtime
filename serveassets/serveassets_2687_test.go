package serveassets_test

// Regression tests for issue #2687: .otf files served with wrong
// Content-Type on Debian/Ubuntu due to the globs2 first-wins ODF entry
// (/usr/share/mime/globs2 maps .otf to
// application/vnd.oasis.opendocument.formula-template at priority 50,
// before font/otf).  The fix calls mime.AddExtensionType in init() so
// the Go MIME database returns the correct "font/otf" regardless of the
// host OS MIME database.

import (
	"mime"
	"testing"
)

// TestOTFMimeType_CorrectOnDebianUbuntu asserts that mime.TypeByExtension
// returns "font/otf" for ".otf" after the package has been imported.
// On Debian/Ubuntu without the fix, it would return
// "application/vnd.oasis.opendocument.formula-template" (globs2
// collision), causing preload type mismatches and double-fetches (#2687).
func TestOTFMimeType_CorrectOnDebianUbuntu(t *testing.T) {
	got := mime.TypeByExtension(".otf")
	const want = "font/otf"
	if got != want {
		t.Errorf("mime.TypeByExtension(\".otf\") = %q, want %q (#2687 — Debian/Ubuntu globs2 collision not patched)", got, want)
	}
}
