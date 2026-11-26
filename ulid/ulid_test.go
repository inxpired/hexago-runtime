package ulid_test

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/ulid"
)

// TestNew_Length pins the canonical 26-char output. Generators that
// silently emit different lengths break sort-order assumptions and
// downstream string-equality checks; the constant + invariant guard
// against drift.
func TestNew_Length(t *testing.T) {
	got := ulid.New()
	if len(got) != ulid.Length {
		t.Fatalf("ulid.New length: got %d (%q), want %d", len(got), got, ulid.Length)
	}
}

// TestNew_AlphabetCrockford pins the Crockford-base32 alphabet — no
// I, L, O, U; uppercase only. A stray lowercase or non-Crockford
// character would mean the encoder's mask drifted.
func TestNew_AlphabetCrockford(t *testing.T) {
	const allowed = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
	got := ulid.New()
	for i, r := range got {
		if !strings.ContainsRune(allowed, r) {
			t.Errorf("ulid.New char %d=%q is outside Crockford-base32 alphabet (got %q)", i, r, got)
		}
	}
}

// TestNew_Uniqueness pins the practical-uniqueness guarantee. With 80
// bits of randomness, collisions across 1000 same-millisecond calls
// are astronomically unlikely (birthday bound ~2^40 calls). A
// collision here means the random source was not actually random —
// likely a regression where rand.Read was bypassed.
func TestNew_Uniqueness(t *testing.T) {
	const n = 1000
	seen := make(map[string]struct{}, n)
	for i := range n {
		id := ulid.New()
		if _, dup := seen[id]; dup {
			t.Fatalf("ulid.New collision after %d calls: %q", i, id)
		}
		seen[id] = struct{}{}
	}
}

// TestNew_Sortable pins the lex-sortable property: IDs generated in
// different milliseconds MUST have their 10-char timestamp prefix sort
// as strings consistently with time order. Within the same millisecond
// the random tail dominates and ordering is undefined; the test only
// checks the timestamp prefix to avoid that flake.
func TestNew_Sortable(t *testing.T) {
	a := ulid.New()
	// Spin until the millisecond advances so the b timestamp prefix
	// is strictly greater than a's. Bounded retries to keep the test
	// from hanging if a regression broke the timestamp encoding.
	const maxAttempts = 100_000
	for range maxAttempts {
		time.Sleep(time.Millisecond)
		b := ulid.New()
		if b[:10] == a[:10] {
			continue
		}
		if b[:10] < a[:10] {
			t.Fatalf("ulid.New timestamp prefix not lex-sortable: %q < %q (later id sorted earlier)", b[:10], a[:10])
		}
		return
	}
	t.Fatalf("ulid.New: timestamp never advanced after %d attempts", maxAttempts)
}

// TestNewWithError_HappyPath asserts the success path returns nil. The
// failing-entropy path is exercised with an injected reader in
// ulid_vectors_test.go (#5459).
func TestNewWithError_HappyPath(t *testing.T) {
	id, err := ulid.NewWithError()
	if err != nil {
		t.Fatalf("ulid.NewWithError: unexpected err %v", err)
	}
	if len(id) != ulid.Length {
		t.Errorf("length: got %d, want %d", len(id), ulid.Length)
	}
}

// TestNew_StrictlyMonotonicWithinProcess (#5458): a tight loop emits many
// IDs inside one millisecond; they must be strictly increasing, not
// randomly ordered.
func TestNew_StrictlyMonotonicWithinProcess(t *testing.T) {
	prev := ulid.New()
	for i := range 20000 {
		next := ulid.New()
		if next <= prev {
			t.Fatalf("ID %d not greater than predecessor: %q <= %q", i, next, prev)
		}
		prev = next
	}
}

// TestNew_MonotonicAcrossGoroutines (#5458): concurrent callers never see
// a duplicate ID.
func TestNew_MonotonicAcrossGoroutines(t *testing.T) {
	const workers, per = 8, 2000
	out := make(chan string, workers*per)
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for range per {
				out <- ulid.New()
			}
		})
	}
	wg.Wait()
	close(out)
	seen := make(map[string]struct{}, workers*per)
	for id := range out {
		if _, dup := seen[id]; dup {
			t.Fatalf("duplicate ID %q", id)
		}
		seen[id] = struct{}{}
	}
}
