package ulid

import (
	"encoding/hex"
	"errors"
	"io"
	"strings"
	"testing"
)

// #5459: fixed vectors from the ULID spec example
// 01ARZ3NDEKTSV4RRFFQ69G5FAV (timestamp 1469922850259 ms).
func TestEncodeTimestamp_SpecVector(t *testing.T) {
	var dst [10]byte
	encodeTimestamp(dst[:], 1469922850259)
	if got := string(dst[:]); got != "01ARZ3NDEK" {
		t.Fatalf("encodeTimestamp = %q, want 01ARZ3NDEK", got)
	}
}

func TestEncodeRandom_SpecVector(t *testing.T) {
	src, _ := hex.DecodeString("d6764c61efb99302bd5b")
	var dst [16]byte
	encodeRandom(dst[:], src)
	if got := string(dst[:]); got != "TSV4RRFFQ69G5FAV" {
		t.Fatalf("encodeRandom = %q, want TSV4RRFFQ69G5FAV", got)
	}
}

// All-ones entropy must fill every slot with the max symbol; truncated
// (zero-padded) entropy would leave a run of '0' in the tail.
func TestEncodeRandom_AllOnesAndZeros(t *testing.T) {
	var dst [16]byte
	encodeRandom(dst[:], []byte{255, 255, 255, 255, 255, 255, 255, 255, 255, 255})
	if got := string(dst[:]); got != strings.Repeat("Z", 16) {
		t.Fatalf("all-ones = %q", got)
	}
	encodeRandom(dst[:], make([]byte, 10))
	if got := string(dst[:]); got != strings.Repeat("0", 16) {
		t.Fatalf("all-zeros = %q", got)
	}
}

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }

// shortReader returns n 0xff bytes in total, then an error.
type shortReader struct{ n int }

func (s *shortReader) Read(p []byte) (int, error) {
	if s.n == 0 {
		return 0, io.ErrUnexpectedEOF
	}
	n := min(s.n, len(p))
	for i := range n {
		p[i] = 0xff
	}
	s.n -= n
	return n, nil
}

// withEntropy swaps the entropy source for one test and clears the
// monotonic state, so the next NewWithError really draws from r. Without
// the reset, an ID minted earlier in the same millisecond (or before a
// backwards wall-clock step, which this host's clock does) takes the
// increment path, never reads entropy, and the injected reader is silently
// bypassed. That made these tests order-dependent under -shuffle. The
// previous source and state are restored on cleanup.
func withEntropy(t *testing.T, r io.Reader) {
	t.Helper()
	gen.mu.Lock()
	oldEntropy := entropy
	oldHave, oldMS, oldRnd := gen.have, gen.ms, gen.rnd
	entropy = r
	gen.have = false
	gen.mu.Unlock()
	t.Cleanup(func() {
		gen.mu.Lock()
		entropy = oldEntropy
		gen.have, gen.ms, gen.rnd = oldHave, oldMS, oldRnd
		gen.mu.Unlock()
	})
}

// #5459: the error path is exercised for real.
func TestNewWithError_SurfacesEntropyError(t *testing.T) {
	want := errors.New("no entropy")
	withEntropy(t, errReader{want})
	id, err := NewWithError()
	if !errors.Is(err, want) {
		t.Fatalf("err = %v, want %v", err, want)
	}
	if len(id) != Length {
		t.Fatalf("len = %d, want %d", len(id), Length)
	}
}

// A truncated read is an error, never silently zero-padded.
func TestNewWithError_TruncatedEntropyIsError(t *testing.T) {
	withEntropy(t, &shortReader{n: 4})
	if _, err := NewWithError(); err == nil {
		t.Fatal("truncated entropy must be reported as an error")
	}
}

// A failed draw must not poison the monotonic state.
func TestNewWithError_FailureDoesNotAdvanceState(t *testing.T) {
	good := New()
	old := entropy
	entropy = errReader{errors.New("x")}
	_, _ = NewWithError()
	entropy = old
	if next := New(); next <= good {
		t.Fatalf("ID after failed draw not greater: %q <= %q", next, good)
	}
}

func TestIncrementBE(t *testing.T) {
	b := []byte{0, 0, 0xff}
	if incrementBE(b) || b[1] != 1 || b[2] != 0 {
		t.Fatalf("carry wrong: %v", b)
	}
	b = []byte{0xff, 0xff}
	if !incrementBE(b) || b[0] != 0 || b[1] != 0 {
		t.Fatalf("overflow not reported: %v", b)
	}
}
