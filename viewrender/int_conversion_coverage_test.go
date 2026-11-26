package viewrender

// Direct unit teeth for toInt64/toUint64 — the numeric-bound narrowing
// helpers behind the badge/range renderers. Every named case of each type
// switch is pinned, plus the "unrecognized dynamic type" zero-value
// fallback (a caller passing a float or a signed/unsigned mismatch).

import "testing"

func TestToInt64(t *testing.T) {
	cases := []struct {
		name string
		in   any
		want int64
	}{
		{"int8", int8(-5), -5},
		{"int16", int16(-500), -500},
		{"int32", int32(-70000), -70000},
		{"int64", int64(1 << 40), 1 << 40},
		{"unrecognized type falls back to zero", "not a number", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := toInt64(tc.in); got != tc.want {
				t.Errorf("toInt64(%v) = %d, want %d", tc.in, got, tc.want)
			}
		})
	}
}

func TestToUint64(t *testing.T) {
	cases := []struct {
		name string
		in   any
		want uint64
	}{
		{"uint", uint(5), 5},
		{"uint8", uint8(200), 200},
		{"uint16", uint16(50000), 50000},
		{"uint32", uint32(1 << 30), 1 << 30},
		{"uint64", uint64(1 << 40), 1 << 40},
		{"unrecognized type falls back to zero", -1, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := toUint64(tc.in); got != tc.want {
				t.Errorf("toUint64(%v) = %d, want %d", tc.in, got, tc.want)
			}
		})
	}
}
