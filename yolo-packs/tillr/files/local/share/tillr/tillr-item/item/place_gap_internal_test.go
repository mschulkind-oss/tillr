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

// checkIntervalKeys asserts that keys are n strictly ascending keys inside (lo, hi),
// and within 64 bytes unless allowOver64 is set.
func checkIntervalKeys(t *testing.T, lo, hi string, keys []string, n int, allowOver64 bool) {
	t.Helper()
	if len(keys) != n {
		t.Fatalf("intervalKeys(%q, %q, %d) returned %d keys: %q", lo, hi, n, len(keys), keys)
	}
	prev := lo
	for _, k := range keys {
		if k <= prev || (hi != "" && k >= hi) || (!allowOver64 && len(k) > 64) {
			t.Fatalf("key %q is out of order or over the cap between %q and %q (allowOver64=%v)", k, prev, hi, allowOver64)
		}
		prev = k
	}
}

// A finite-prefix gap whose only strict keys exceed 64 bytes: capped passes fail,
// the uncapped pass returns the 65-byte prefix key.
func TestIntervalKeysFinitePrefixGapBeyond64Bytes(t *testing.T) {
	lo := "r-00010" + strings.Repeat("z", 57)
	hi := lo + "--"
	if keys, ok := intervalKeys(lo, hi, 1, false); ok {
		t.Fatalf("intervalKeys capped returned %q; want failure (no 64-byte key fits)", keys)
	}
	keys, ok := intervalKeys(lo, hi, 1, true)
	if !ok {
		t.Fatalf("intervalKeys uncapped refused a gap with one strict key")
	}
	checkIntervalKeys(t, lo, hi, keys, 1, true)
	if keys[0] != lo+"-" || len(keys[0]) != 65 {
		t.Fatalf("intervalKeys uncapped = %q, want %q", keys[0], lo+"-")
	}
}

// The open tail above an all-z key at the cap has no 64-byte key, but the
// 65-byte extension is strictly above it.
func TestIntervalKeysOpenTailAtFullZBeyond64Bytes(t *testing.T) {
	lo := strings.Repeat("z", 64)
	if keys, ok := intervalKeys(lo, "", 1, false); ok {
		t.Fatalf("intervalKeys(z64, \"\", 1, false) = %q; want failure", keys)
	}
	keys, ok := intervalKeys(lo, "", 3, true)
	if !ok {
		t.Fatalf("intervalKeys(z64, \"\", 3, true) refused the open tail")
	}
	checkIntervalKeys(t, lo, "", keys, 3, true)
}

// Tight prefix gaps near the cap stay within 64 bytes when keys fit.
func TestIntervalKeysTightPrefixGapsNearCap(t *testing.T) {
	lo63 := strings.Repeat("z", 63)
	keys, ok := intervalKeys(lo63+"x", lo63+"z", 1, false)
	if !ok {
		t.Fatalf("intervalKeys 63-byte gap refused")
	}
	checkIntervalKeys(t, lo63+"x", lo63+"z", keys, 1, false)
	// A 64-byte lo leaves room for a key of at most 64 bytes above it in an
	// infinite gap, and that key must stay within the cap.
	lo := "r-00010" + strings.Repeat("z", 57)
	keys, ok = intervalKeys(lo, "", 1, false)
	if !ok {
		t.Fatalf("intervalKeys(%q, \"\", 1, false) refused an open tail with room", lo)
	}
	checkIntervalKeys(t, lo, "", keys, 1, false)
}

// Exhausted finite gaps refuse every width-capped and uncapped request that
// asks for more keys than the finite strict capacity holds.
func TestIntervalKeysExhaustedFiniteGaps(t *testing.T) {
	cases := []struct {
		lo, hi string
		n      int
	}{
		{"r-00010", "r-00010", 1},
		{"r-00010", "r-00010-", 1},
		{"r-00010", "r-00010--", 2},
		{"r-00010", "r-00010--", 2},
	}
	for _, tc := range cases {
		for _, allow := range []bool{false, true} {
			if keys, ok := intervalKeys(tc.lo, tc.hi, tc.n, allow); ok {
				t.Fatalf("intervalKeys(%q, %q, %d, %v) = %q; want exhausted", tc.lo, tc.hi, tc.n, allow, keys)
			}
		}
	}
	keys, ok := intervalKeys("r-00010", "r-00010--", 1, false)
	if !ok {
		t.Fatalf("intervalKeys(r-00010, r-00010--, 1, false) refused the one strict key")
	}
	checkIntervalKeys(t, "r-00010", "r-00010--", keys, 1, false)
}

// Tied non-roadmap siblings inside r-00010..r-00010--- leave one key in the
// narrower window that holds only the new item, before the roadmap boundary.
func TestIntervalInsertionKeysTiedSiblingNarrowerWindow(t *testing.T) {
	rest := []orderedItem{
		{id: "item-roadmap-a", rank: "r-00010", roadmap: true},
		{id: "item-sib-1", rank: "r-00010-"},
		{id: "item-sib-2", rank: "r-00010-"},
		{id: "item-roadmap-b", rank: "r-00010---", roadmap: true},
	}
	target := orderedItem{id: "item-part"}
	keys := intervalInsertionKeys(target, rest, 3, false, "")
	if len(keys) != 5 {
		t.Fatalf("intervalInsertionKeys = %q; want 5 keys", keys)
	}
	if keys[3] != "r-00010--" {
		t.Fatalf("placed key = %q, want r-00010--", keys[3])
	}
	for i, v := range rest[:3] {
		if keys[i] != v.rank {
			t.Fatalf("sibling %s re-keyed to %q, want %q", v.id, keys[i], v.rank)
		}
	}
	if keys[4] != "r-00010---" {
		t.Fatalf("roadmap boundary moved to %q", keys[4])
	}
}

// A target at repeat("z", 64) between a lower neighbour and the tail: the result
// must stay strictly ascending whichever pass supplies it.
func TestTargetPreservingFallsBackFromFullZTarget(t *testing.T) {
	z64 := strings.Repeat("z", 64)
	rest := []orderedItem{
		{id: "item-a", rank: "aa"},
		{id: "item-c", rank: strings.Repeat("z", 63) + "y"},
	}
	target := orderedItem{id: "item-b", rank: z64}
	keys := intervalInsertionKeys(target, rest, 2, true, "")
	if len(keys) != 3 {
		t.Fatalf("intervalInsertionKeys = %q; want 3 keys", keys)
	}
	if !(keys[0] < keys[1] && keys[1] < keys[2]) {
		t.Fatalf("keys %q are not ascending", keys)
	}
}
