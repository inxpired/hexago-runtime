package encryptor_test

// Package encryptor genuine coverage ceiling documentation.
//
// The remaining uncovered statements are all crypto no-seam paths that
// cannot be triggered without OS-level fault injection:
//
//   - New (encryptor.go:73-75): aes.NewCipher error return.
//     aes.NewCipher only errors when the key length is not 16, 24, or 32
//     bytes. The New constructor checks this precondition via the switch
//     statement (lines 61-65) and returns ErrEncryptionKeyLen before ever
//     calling aes.NewCipher if the length is wrong. Given the precondition
//     check, aes.NewCipher cannot return an error on keys that reach it.
//
//   - New (encryptor.go:76-78): cipher.NewGCM error return.
//     cipher.NewGCM only returns an error when the block size is not 16
//     bytes. For AES blocks the size is always 16. Since New only accepts
//     AES keys (verified at construction), NewGCM cannot fail in this context.
//
//   - Encrypt (encryptor.go:89-91): rand.Read error return.
//     crypto/rand.Read on a healthy OS never returns a non-nil error for
//     small allocations (nonce size is 12 bytes for AES-GCM). The only
//     failure path requires the OS entropy source to be exhausted, which
//     is not reproducible in a unit test without mocking crypto/rand at
//     the syscall level.
//
// These three stmts account for the 6.5% gap (93.5% → genuine ceiling).
// No fault-injection or mocking is warranted per project discipline.
