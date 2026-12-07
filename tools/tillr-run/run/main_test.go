package run_test

import (
	"os"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/testbin"
)

var tillrRunBin = testbin.New("tillr-run", "..", ".")

// ensureTestRunBin builds tillr-run lazily once per test process (or reuses
// TILLR_RUN_BIN / TILLR_TEST_BIN_CACHE_DIR) and returns its executable path.
func ensureTestRunBin(t testing.TB) string {
	t.Helper()
	if p := os.Getenv("TILLR_RUN_BIN"); p != "" {
		return p
	}
	p := tillrRunBin.Path(t)
	t.Setenv("TILLR_RUN_BIN", p)
	return p
}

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
		defer tillrRunBin.Cleanup()
		defer run.CleanupInternalTestRunBin()
		return m.Run()
	}())
}
