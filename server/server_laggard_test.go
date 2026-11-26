package server

// Package server coverage ceiling — updated 2026-06-13 (#2034/#2036).
//
// The errCh receive branch in runHTTPOnListener is now reachable in tests:
// TestRunHTTP_ServeErrorSurfacedOnCtxCancel closes the listener externally
// to trigger a genuine Serve error while ctx is also cancelled, exercising
// both the post-shutdown errCh drain (the #2034 fix) and confirming the
// error is surfaced. The unexported runHTTPOnListener test seam (#2036)
// makes this possible without a public-API change to RunHTTP.
//
// No genuine coverage laggards remain in this package.
