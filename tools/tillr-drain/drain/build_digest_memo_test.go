package drain

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRunningImageDigestIsHashedOnceAndOtherPathsFresh(t *testing.T) {
	first := memoRunningDigest("/proc/self/exe")
	if first == "" || memoRunningDigest("/proc/self/exe") != first {
		t.Fatalf("running image digest not stable: %q", first)
	}
	path := filepath.Join(t.TempDir(), "bin")
	for _, body := range []string{"one", "two"} {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := memoRunningDigest(path); got != fileDigest(path) {
			t.Fatalf("digest of %q memoized: %s", body, got)
		}
	}
	if memoRunningDigest(filepath.Join(path, "missing")) != "" {
		t.Fatal("unreadable path must digest empty")
	}
}
