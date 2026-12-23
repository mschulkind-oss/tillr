package item

import (
	"strings"
	"testing"
)

func TestBetweenKeysFillsGapsNearTheKeyCap(t *testing.T) {
	full := "r-0005" + strings.Repeat("z", 58)
	cases := []struct {
		name, lo, hi string
	}{
		{"bounded crowded tail", full, "r-00060"},
		{"open tail at the cap", full, ""},
		{"strict prefix with zero suffix", "a", "a00"},
		{"deep strict prefix", "", "0" + strings.Repeat("0", 62) + "1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			key, ok := betweenKeys(tc.lo, tc.hi)
			if !ok {
				t.Fatalf("betweenKeys(%q, %q) refused a gap that exists", tc.lo, tc.hi)
			}
			if len(key) > 64 || key <= tc.lo || (tc.hi != "" && key >= tc.hi) {
				t.Fatalf("betweenKeys(%q, %q) = %q, not strictly between within 64 bytes", tc.lo, tc.hi, key)
			}
		})
	}
}

func TestBetweenKeysRefusesEmptyGapOnly(t *testing.T) {
	// A full-z tail at the cap has no 64-byte successor, so it is a true refusal.
	for _, pair := range [][2]string{{"a", "a0"}, {"", "0"}, {"r-", "r--"}, {strings.Repeat("z", 64), ""}} {
		if key, ok := betweenKeys(pair[0], pair[1]); ok {
			t.Fatalf("betweenKeys(%q, %q) = %q, want refusal for an empty gap", pair[0], pair[1], key)
		}
	}
}

func TestAllocateIntervalKeysStaysOrderedAndShallow(t *testing.T) {
	lo, hi := "r-00050", "r-00060"
	keys, ok := allocateIntervalKeys(lo, hi, 100)
	if !ok || len(keys) != 100 {
		t.Fatalf("allocateIntervalKeys returned %d keys, ok=%v", len(keys), ok)
	}
	prev := lo
	for _, k := range keys {
		if k <= prev || k >= hi || len(k) > 64 {
			t.Fatalf("key %q is out of order between %q and %q", k, prev, hi)
		}
		prev = k
	}
}

// The bisection midpoint of ("a", "a0000") is "a0", which leaves no key between
// "a" and "a0", yet "a0", "a00" and "a000" all fit in order.
func TestAllocateIntervalKeysUnevenBisectionStillFits(t *testing.T) {
	keys, ok := allocateIntervalKeys("a", "a0000", 3)
	if !ok || len(keys) != 3 {
		t.Fatalf("allocateIntervalKeys(\"a\", \"a0000\", 3) = %q, ok=%v; want 3 keys", keys, ok)
	}
	prev := "a"
	for _, k := range keys {
		if k <= prev || k >= "a0000" || len(k) > 64 {
			t.Fatalf("key %q is out of order between %q and %q", k, prev, "a0000")
		}
		prev = k
	}
}

// A full-length interval where bisection and the first-above-cursor chain both
// pick p+"x" first. Three keys still fit below p+"z" (p+"w", p+"x", p+"y"), so
// allocation must return all three in order and never move the boundaries.
func TestAllocateIntervalKeysFullLengthIntervalKeepsAllRanks(t *testing.T) {
	p := strings.Repeat("z", 63)
	lo, hi := p+"v", p+"z"
	keys, ok := allocateIntervalKeys(lo, hi, 3)
	if !ok || len(keys) != 3 {
		t.Fatalf("allocateIntervalKeys(%q, %q, 3) = %q, ok=%v; want 3 keys", lo, hi, keys, ok)
	}
	want := []string{p + "w", p + "x", p + "y"}
	for i, k := range keys {
		if k != want[i] {
			t.Fatalf("key %d = %q, want %q", i, k, want[i])
		}
	}
	if _, ok := allocateIntervalKeys(lo, hi, 4); ok {
		t.Fatalf("allocateIntervalKeys(%q, %q, 4) succeeded; only three keys fit", lo, hi)
	}
}
