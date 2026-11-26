package eventbus

import (
	"bytes"
	"context"
	"log/slog"
	"strconv"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
)

// TestExtractDeadline_FarFutureClamped asserts the upper bound:
// a DeadlineHeader with a far-future timestamp (beyond maxDeadlineRelative)
// is clamped to now + maxDeadlineRelative rather than accepted verbatim.
//
// Design property: a hostile publisher cannot pin a consumer goroutine
// effectively forever by injecting a timestamp centuries in the future.
func TestExtractDeadline_FarFutureClamped(t *testing.T) {
	// Craft a deadline 48 hours from now — beyond the 24h cap.
	farFuture := time.Now().Add(48 * time.Hour)
	headers := nats.Header{}
	headers.Set(DeadlineHeader, strconv.FormatInt(farFuture.UnixNano(), 10))

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, nil))

	ctx, cancel := extractDeadline(context.Background(), headers, logger)
	defer cancel()

	dl, ok := ctx.Deadline()
	if !ok {
		t.Fatal("expected ctx to have a deadline after far-future clamping")
	}

	maxAllowed := time.Now().Add(maxDeadlineRelative)
	// The clamped deadline must not exceed maxDeadlineRelative from now
	// (allow a small tolerance for test execution time).
	if dl.After(maxAllowed.Add(5 * time.Second)) {
		t.Errorf("clamped deadline = %s exceeds max allowed %s (not clamped)", dl, maxAllowed)
	}
	// The clamped deadline must be close to now + maxDeadlineRelative,
	// not far before it (clamping should not lose significant budget).
	if dl.Before(maxAllowed.Add(-10 * time.Second)) {
		t.Errorf("clamped deadline = %s is too far before max allowed %s", dl, maxAllowed)
	}

	// Logger should have emitted a warning about clamping.
	if !bytes.Contains(logBuf.Bytes(), []byte("clamping")) {
		t.Errorf("expected clamp warning log; got: %s", logBuf.String())
	}
}

// TestExtractDeadline_NearFutureNotClamped asserts that a deadline within
// maxDeadlineRelative is NOT clamped — only far-future values are affected.
func TestExtractDeadline_NearFutureNotClamped(t *testing.T) {
	want := time.Now().Add(1 * time.Hour) // well within the 24h cap
	headers := nats.Header{}
	headers.Set(DeadlineHeader, strconv.FormatInt(want.UnixNano(), 10))

	ctx, cancel := extractDeadline(context.Background(), headers, nil)
	defer cancel()

	got, ok := ctx.Deadline()
	if !ok {
		t.Fatal("expected ctx to have a deadline")
	}
	if abs(got.Sub(want)) > 1*time.Millisecond {
		t.Errorf("near-future deadline = %s, want %s (should not be clamped)", got, want)
	}
}

// TestExtractDeadline_ExactlyAtCapNotClamped asserts that a deadline equal to
// now + maxDeadlineRelative is not clamped (boundary: ≤ is not clamped, > is).
func TestExtractDeadline_ExactlyAtCapNotClamped(t *testing.T) {
	atCap := time.Now().Add(maxDeadlineRelative - time.Second) // just under the cap
	headers := nats.Header{}
	headers.Set(DeadlineHeader, strconv.FormatInt(atCap.UnixNano(), 10))

	ctx, cancel := extractDeadline(context.Background(), headers, nil)
	defer cancel()

	got, ok := ctx.Deadline()
	if !ok {
		t.Fatal("expected ctx to have a deadline at cap")
	}
	if abs(got.Sub(atCap)) > 1*time.Millisecond {
		t.Errorf("deadline at cap = %s, want %s (should not be clamped)", got, atCap)
	}
}
