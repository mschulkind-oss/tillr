package landlock

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-gate/internal/userenv"
)

func TestAcquireShortScratchWithLongOuterTmpDir(t *testing.T) {
	outer := filepath.Join(t.TempDir(), strings.Repeat("x", 92))
	t.Setenv("TMPDIR", outer)
	slot := filepath.Join(outer, ".go-affected-scratch", "slot-0")
	if err := os.MkdirAll(slot, 0o700); err != nil {
		t.Fatal(err)
	}
	scratch, cleanup, err := AcquireShortScratch(slot)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	env := map[string]string{"TMPDIR": outer, "GOTMPDIR": outer}
	userenv.Apply(env, scratch)
	maxLen := 48
	if policy := os.Getenv(PolicyEnv); filepath.IsAbs(policy) && filepath.Base(policy) == PolicyFileName {
		maxLen = len(filepath.Dir(policy)) + 20
	}
	for _, key := range []string{"TMPDIR", "GOTMPDIR"} {
		if got := env[key]; !isSubpath(got, scratch) || len(got) > maxLen {
			t.Errorf("%s = %q (%d bytes), want a path in %q of at most %d bytes", key, got, len(got), scratch, maxLen)
		}
	}
	cleanup()
	if _, err := os.Stat(scratch); !os.IsNotExist(err) {
		t.Errorf("scratch was not removed: %v", err)
	}
	again, release, err := AcquireShortScratch(slot)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if again != scratch {
		t.Errorf("slot scratch changed from %q to %q", scratch, again)
	}
}

func TestAcquireShortScratchForNestedGate(t *testing.T) {
	slot := t.TempDir()
	outer, cleanup, err := AcquireShortScratch(slot)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	t.Setenv(PolicyEnv, filepath.Join(outer, PolicyFileName))
	nested, release, err := AcquireShortScratch(slot)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if filepath.Dir(nested) != outer {
		t.Errorf("nested scratch %q is not directly under %q", nested, outer)
	}
}
