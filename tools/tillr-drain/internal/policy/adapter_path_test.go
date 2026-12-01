package policy

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveAdapterPathFailsWhenWorkingDirectoryCannotBeResolved(t *testing.T) {
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.Chdir(origWD)
	})
	gone := filepath.Join(t.TempDir(), "gone")
	if err := os.MkdirAll(gone, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(gone); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(gone); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Getwd(); err == nil {
		t.Skip("platform keeps removed working directory resolvable")
	}

	if _, err := ResolveAdapterPath(".", "tools/tillr-run/backends/pi/adapter"); err == nil {
		t.Fatal("ResolveAdapterPath succeeded with unresolvable cwd, want error")
	}
	if err := CheckAdapterCompaction(".", "tools/tillr-run/backends/pi/adapter"); err == nil {
		t.Fatal("CheckAdapterCompaction succeeded with unresolvable cwd, want error")
	}

	policyFile := filepath.Join(origWD, "testdata_policy_tmp.json")
	_ = policyFile
}
