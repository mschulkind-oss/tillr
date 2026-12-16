package ciwatch

import (
	"context"
	"strings"
	"testing"
)

// TestRunProbeCmdScrubsSensitiveEnv proves a probe child starts from the scrubbed Tool
// profile: lane-shim hooks and worker trace handles from the ambient environment do not
// reach it, while explicit overrides do.
func TestRunProbeCmdScrubsSensitiveEnv(t *testing.T) {
	t.Setenv("BASH_ENV", "/tmp/hook")
	t.Setenv("TILLR_SHIM_BIN", "/tmp/shim")
	t.Setenv("TILLR_SQLITE_TRACE", "/tmp/trace")
	t.Setenv("TILLR_RUN_ID", "run-ambient")
	t.Setenv("GIT_DIR", "/tmp/ambient-gitdir")
	out, perr := runProbeCmd(context.Background(), "", []string{"env"}, 10, 1<<20,
		map[string]string{"PROBE_OVERRIDE": "kept"})
	if perr != nil {
		t.Fatalf("runProbeCmd: %+v", perr)
	}
	got := string(out)
	if !strings.Contains(got, "PROBE_OVERRIDE=kept\n") {
		t.Fatalf("override missing from probe environment:\n%s", got)
	}
	for _, key := range []string{"BASH_ENV=", "TILLR_SHIM_BIN=", "TILLR_SQLITE_TRACE=", "TILLR_RUN_ID="} {
		if strings.Contains(got, "\n"+key) || strings.HasPrefix(got, key) {
			t.Fatalf("sensitive key %s leaked into probe environment", key)
		}
	}
}
