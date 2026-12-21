package drain_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/procguard"
)

const cliHelperLifetimeEnv = "TILLR_DRAIN_CLI_HELPER_LIFETIME"

// TestCliHelperCachedBundleLifetime holds the cached CLI bundle alive across sweeps and
// verifies process cleanup removes the bundle when the helper exits.
func TestCliHelperCachedBundleLifetime(t *testing.T) {
	if os.Getenv(cliHelperLifetimeEnv) == "1" {
		root := os.Getenv("TMPDIR")
		if root == "" {
			t.Fatal("TMPDIR is empty in lifetime helper")
		}
		for iteration := 0; iteration < 2; iteration++ {
			firstDir := ensureDrainBinDir(t)
			firstExe := drainBin(t)

			old := time.Now().Add(-6 * time.Minute)
			if err := os.Chtimes(firstDir, old, old); err != nil {
				t.Fatalf("age cached bundle: %v", err)
			}
			control := filepath.Join(root, "tillr-drain-bin-unowned-control")
			if err := os.MkdirAll(control, 0o700); err != nil {
				t.Fatalf("create aged control: %v", err)
			}
			if err := os.Chtimes(control, old, old); err != nil {
				t.Fatalf("age control: %v", err)
			}

			if err := procguard.SweepStaleTmpDirsWith(root, "/proc", os.Getuid(), nil); err != nil {
				t.Fatalf("sweep cached bundle: %v", err)
			}
			if _, err := os.Lstat(control); !os.IsNotExist(err) {
				t.Fatalf("unowned aged control was not reaped: err=%v", err)
			}
			if got := ensureDrainBinDir(t); got != firstDir {
				t.Fatalf("cached bundle changed after sweep: before=%q after=%q", firstDir, got)
			}
			if got := drainBin(t); got != firstExe {
				t.Fatalf("cached executable changed after sweep: before=%q after=%q", firstExe, got)
			}

			entries, err := os.ReadDir(firstDir)
			if err != nil {
				t.Fatalf("read cached bundle after sweep: %v", err)
			}
			for _, entry := range entries {
				if entry.IsDir() {
					continue
				}
				path := filepath.Join(firstDir, entry.Name())
				info, err := os.Stat(path)
				if err != nil {
					t.Fatalf("stat cached sibling %q: %v", entry.Name(), err)
				}
				if info.Mode().Perm()&0o111 == 0 {
					t.Fatalf("cached sibling %q is not executable", entry.Name())
				}
				f, err := os.Open(path)
				if err != nil {
					t.Fatalf("open cached sibling %q: %v", entry.Name(), err)
				}
				if err := f.Close(); err != nil {
					t.Fatalf("close cached sibling %q: %v", entry.Name(), err)
				}
			}
		}
		return
	}

	root, err := os.MkdirTemp("", "tillr-cli-lifetime-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)

	cmd := exec.Command(os.Args[0], "-test.run=^TestCliHelperCachedBundleLifetime$", "-test.count=1")
	cmd.Env = append(os.Environ(),
		cliHelperLifetimeEnv+"=1",
		"TMPDIR="+root,
		"GOTMPDIR="+root,
		"TILLR_DRAIN_SKIP_EAGER_BINS=1",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("lifetime helper failed: %v\n%s", err, out)
	}

	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "tillr-drain-bin-") {
			t.Fatalf("cached bundle survived helper process exit: %q", entry.Name())
		}
	}
}
