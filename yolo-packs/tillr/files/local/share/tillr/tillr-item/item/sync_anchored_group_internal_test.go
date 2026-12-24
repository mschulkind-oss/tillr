package item

import (
	"strings"
	"testing"
)

// TestAnchoredGroupRanksStrictAndExhausted checks the grouped allocator used by
// recomputeAnchoredRanks: strict keys when the interval holds them, and the
// lo + a0^j / hi fallback for exhausted finite gaps (D-SP22 item 2, sync half).
func TestAnchoredGroupRanksStrictAndExhausted(t *testing.T) {
	full := "r-00010" + strings.Repeat("z", 57)
	cases := []struct {
		name, lo, hi string
		n            int
		strict       bool
		want         []string // exact expected keys when non-nil
	}{
		{name: "dense roadmap band", lo: "r-00010", hi: "r-00020", n: 3, strict: true},
		{name: "L>64 bounded infinite gap", lo: full, hi: "r-00011", n: 2, strict: true},
		{name: "lo equals hi", lo: "r-00010", hi: "r-00010", n: 2, want: []string{"r-00010", "r-00010"}},
		{name: "zero-key finite gap hi=lo+-", lo: "r-00010", hi: "r-00010-", n: 2, want: []string{"r-00010-", "r-00010-"}},
		{name: "under-capacity finite gap hi=lo+--", lo: "r-00010", hi: "r-00010--", n: 2, want: []string{"r-00010-", "r-00010--"}},
		{name: "tied narrower window r-00010..r-00010---", lo: "r-00010", hi: "r-00010---", n: 3, want: []string{"r-00010-", "r-00010--", "r-00010---"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			keys, err := anchoredGroupRanks(tc.lo, tc.hi, tc.n)
			if err != nil {
				t.Fatal(err)
			}
			if len(keys) != tc.n {
				t.Fatalf("got %d keys, want %d: %q", len(keys), tc.n, keys)
			}
			for i, k := range keys {
				if k < tc.lo || k > tc.hi {
					t.Fatalf("key %q outside [%q, %q]", k, tc.lo, tc.hi)
				}
				if i > 0 && keys[i-1] > k {
					t.Fatalf("keys not ascending: %q", keys)
				}
			}
			if tc.strict {
				for _, k := range keys {
					if !(k > tc.lo && k < tc.hi) {
						t.Fatalf("key %q not strictly inside (%q, %q)", k, tc.lo, tc.hi)
					}
				}
				for i := 1; i < len(keys); i++ {
					if keys[i-1] == keys[i] {
						t.Fatalf("duplicate strict keys %q", keys)
					}
				}
			}
			if tc.want != nil {
				for i := range tc.want {
					if keys[i] != tc.want[i] {
						t.Fatalf("keys = %q, want %q", keys, tc.want)
					}
				}
			}
		})
	}
}
