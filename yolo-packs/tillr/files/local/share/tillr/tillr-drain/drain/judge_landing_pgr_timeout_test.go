package drain

import "testing"

func TestPostGateReaderWallBoundsRequestTimeout(t *testing.T) {
	const bound = 20 * 60 * 1000
	cases := []struct {
		name      string
		requested int
		want      int
	}{
		{"unbounded request takes the bound", 0, bound},
		{"negative request takes the bound", -1, bound},
		{"backend wall longer than the bound is capped", 90 * 60 * 1000, bound},
		{"shorter backend wall is kept", 5 * 60 * 1000, 5 * 60 * 1000},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := boundPostGateReaderWallMS(tc.requested); got != tc.want {
				t.Fatalf("boundPostGateReaderWallMS(%d) = %d, want %d", tc.requested, got, tc.want)
			}
		})
	}
}
