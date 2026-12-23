package gatespans

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHeavyStepTmpUsesEphemeralPolicyAndCleansUp(t *testing.T) {
	ephemeral, fallback := t.TempDir(), t.TempDir()
	t.Setenv("TILLR_EPHEMERAL_DIR", ephemeral)
	t.Setenv("TILLR_SCRATCH_DIR", fallback)
	t.Setenv("TILLR_TIER1_MIN_FREE_BYTES", "0")
	t.Setenv("TILLR_TIER1_MIN_FREE_PCT", "0")
	for _, spill := range []bool{false, true} {
		if spill {
			t.Setenv("TILLR_TIER1_MIN_FREE_PCT", "101")
		}
		dir, unlock := makeHeavyStepTmp(fallback)
		if dir == "" {
			t.Fatal("no heavy scratch allocated")
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir); unlock() })
		want := ephemeral
		if spill {
			want = fallback
		}
		if filepath.Dir(dir) != want || !strings.HasPrefix(filepath.Base(dir), "th-") {
			t.Fatalf("heavy scratch = %q, want th-* under %q", dir, want)
		}
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
	}
}
