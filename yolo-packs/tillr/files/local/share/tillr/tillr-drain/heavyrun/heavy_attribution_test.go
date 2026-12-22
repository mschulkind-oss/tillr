package heavyrun

import (
	"os"
	"path/filepath"
	"testing"
)

func TestHeavyFailureFingerprintNormalizesVolatileOutput(t *testing.T) {
	left := HeavyCheck{CheckID: "go-test:tools/x:./pkg:TestX", Detail: "same diagnostic"}
	right := left
	left.LogPath = filepath.Join(t.TempDir(), "left.log")
	right.LogPath = filepath.Join(t.TempDir(), "right.log")
	if err := os.WriteFile(left.LogPath, []byte("--- FAIL: TestX (0.12s)\n/tmp/build-one/pkg.log: 0xabcdef failed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(right.LogPath, []byte("--- FAIL: TestX (9.87s)\n/var/folders/a/build-two/pkg.log: 0x123 failed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if a, b := HeavyFailureFingerprint(left), HeavyFailureFingerprint(right); a == "" || a != b {
		t.Fatalf("normalized fingerprints differ: %q != %q", a, b)
	}
	right.Detail = "different diagnostic"
	if err := os.WriteFile(right.LogPath, []byte("fatal error: different diagnostic\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if a, b := HeavyFailureFingerprint(left), HeavyFailureFingerprint(right); a == b {
		t.Fatalf("different diagnostics share fingerprint %q", a)
	}
}
