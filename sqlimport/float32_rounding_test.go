package sqlimport

import "testing"

// TestCoerceMoney_Float32RoundsLikeFloat64AndString pins that a float32
// column is rounded on the shortest decimal form of its own precision
// Widened to float64 first, 1.005 reads 1.00499999523... and
// rounded down to 100, while float64 and string input gave 101.
func TestCoerceMoney_Float32RoundsLikeFloat64AndString(t *testing.T) {
	cases := []struct {
		f32  float32
		f64  float64
		s    string
		want int64
	}{
		{1.005, 1.005, "1.005", 101},
		{-1.005, -1.005, "-1.005", -101},
		{1.015, 1.015, "1.015", 102},
		{-1.015, -1.015, "-1.015", -102},
		{2.675, 2.675, "2.675", 268},
		{-2.675, -2.675, "-2.675", -268},
	}
	for _, tc := range cases {
		for _, in := range []any{tc.f32, tc.f64, tc.s} {
			got, err := CoerceMoney(map[string]any{"v": in}, "v")
			if err != nil || got != tc.want {
				t.Errorf("CoerceMoney(%T %v) = %d, %v; want %d", in, in, got, err, tc.want)
			}
		}
	}
}

// TestCoerceMoney_Float32KeepsStoredDigits pins the other side of the float32 fix:
// every input here is held exactly by a float32, but its shortest 32-bit form
// has fewer than three fractional digits and names another amount
// (1500000.125 reads 1500000.1, 200000.625 can read 200000.62, 123456792
// reads 123456790), so the stored value must be rounded instead.
func TestCoerceMoney_Float32KeepsStoredDigits(t *testing.T) {
	for in, want := range map[float32]int64{
		200000.125:   20000013,
		200000.625:   20000063,
		1500000.125:  150000013,
		-1500000.125: -150000013,
		1500000.75:   150000075,
		2000000.25:   200000025,
		123456792:    12345679200,
		-123456792:   -12345679200,
	} {
		got, err := CoerceMoney(map[string]any{"v": in}, "v")
		if err != nil || got != want {
			t.Errorf("CoerceMoney(float32 %.3f) = %d, %v; want %d", in, got, err, want)
		}
	}
}
