package grpcserver

// Package grpcserver genuine coverage ceiling documentation.
//
// After the #2144 fix, the goroutine sends UNCONDITIONALLY to errCh
// (errCh <- srv.Serve(lis)) so the ctx-cancel path does a blocking
// <-errCh join. The first errCh-receive branch in Run (the pre-cancel
// Serve-exits-first path) is now covered by TestRun_ReturnsListenError
// and TestRun_ServeErrorBeforeCtxCancel_Returned.
//
// The remaining coverage gap, if any, is in the GracefulStop timeout
// branch (srv.Stop() hard-stop path), which requires OS-level fault
// injection to reliably hit. No fault-injection is warranted per
// project discipline.
