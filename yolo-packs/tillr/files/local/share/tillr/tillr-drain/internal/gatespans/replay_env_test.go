package gatespans

import (
	"slices"
	"strings"
	"testing"
)

// TestReplayChildEnvScrubsWorkerIdentity proves replay children start from the
// WorkerIsolated profile: worker identity, lane shim hooks, and Git repository overrides
// from the ambient environment are stripped, while the explicit item identity and
// extra entries are kept.
func TestReplayChildEnvScrubsWorkerIdentity(t *testing.T) {
	t.Parallel()
	cfg := ReplayConfig{
		ItemID: "item-replay",
		CheckProcessEnv: func(base []string, extra ...string) []string {
			return append(append(append([]string(nil), base...), extra...),
				"TILLR_RUN_ID=run-ambient",
				"TILLR_LANE_ID=lane-ambient",
				"TILLR_LOOP_STORE=/tmp/loop-ambient",
				"BASH_ENV=/tmp/shim-hook",
				"GIT_INDEX_FILE=/tmp/ambient-index",
				"KEEP_ME=yes",
			)
		},
	}
	env := ReplayChildEnv(cfg, "TILLR_FORK_DRIFT=1")
	for _, key := range []string{"TILLR_RUN_ID=", "TILLR_LANE_ID=", "TILLR_LOOP_STORE=", "BASH_ENV=", "GIT_INDEX_FILE="} {
		for _, entry := range env {
			if strings.HasPrefix(entry, key) {
				t.Fatalf("sensitive entry %q leaked into replay child env", entry)
			}
		}
	}
	for _, want := range []string{"TILLR_ITEM_ID=item-replay", "KEEP_ME=yes", "TILLR_FORK_DRIFT=1"} {
		if !slices.Contains(env, want) {
			t.Fatalf("replay child env missing %q", want)
		}
	}
}
