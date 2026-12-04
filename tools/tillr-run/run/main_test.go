package run_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
)

// testRunBin is the tillr-run binary TestMain built (or was handed), shared by every
// case that needs the real program so the package links it once.
var testRunBin string

func TestMain(m *testing.M) {
	// The literal returns before os.Exit so the deferred cleanup runs.
	os.Exit(func() int {
		// Clear any outer lane worker's repository root and trace dir so temp-dir Exec
		// fixtures read their own .tillr.toml and write their own refusal logs instead
		// of the enclosing workspace's.
		os.Unsetenv("TILLR_REPO_ROOT")
		os.Unsetenv("TILLR_TRACE_DIR")
		// The stand-in `pi` programs these cases write do not answer `pi --features`, so the
		// features they stand for are stated to the adapter instead of probed.
		os.Setenv("TILLR_PI_FEATURES", "parked-tool-calls")
		if os.Getenv("TILLR_RUN_BIN") == "" {
			root := os.Getenv("YOLO_DURABLE_DIR")
			if root == "" {
				root = filepath.Join("..", "..", "..", ".yolo", "durable")
			}
			if err := os.MkdirAll(root, 0o755); err != nil {
				return 1
			}
			dir, err := os.MkdirTemp(root, "tillr-run-bin-")
			if err != nil {
				return 1
			}
			defer os.RemoveAll(dir)
			bin := filepath.Join(dir, "tillr-run")
			var buildOnce sync.Once // the one link of tillr-run for this package
			var out []byte
			buildOnce.Do(func() {
				out, err = exec.Command("go", "build", "-o", bin, "..").CombinedOutput()
			})
			if err != nil {
				os.Stderr.Write(out)
				return 1
			}
			os.Setenv("TILLR_RUN_BIN", bin)
		}
		testRunBin = os.Getenv("TILLR_RUN_BIN")
		return m.Run()
	}())
}
