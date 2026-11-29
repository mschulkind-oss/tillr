package run_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// TestEvidenceFileNamedOnlyWhenStaged: a staged snapshot in the run's scratch directory is
// exported as TILLR_EVIDENCE_FILE (D-ER4); a run with none gets no variable, and an inherited
// value never leaks through.
func TestEvidenceFileNamedOnlyWhenStaged(t *testing.T) {
	t.Setenv("TILLR_EVIDENCE_FILE", "/inherited/evidence.json")
	for _, staged := range []bool{true, false} {
		dir := scratch(t)
		st, err := store.Open(context.Background(), filepath.Join(dir, "state.db"), true)
		if err != nil {
			t.Fatal(err)
		}
		runID := "evidence-env"
		scratchDir := filepath.Join(dir, "lanes", "lane_"+runID, "scratch", runID)
		if staged {
			if err := os.MkdirAll(scratchDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(scratchDir, "evidence.json"), []byte("{}\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		out := filepath.Join(dir, "seen")
		req := run.Request{RunID: runID, ItemID: "item-a", Backend: "command", WorkingDir: run.WorktreeDir,
			Command: []string{"sh", "-c", `printf '%s' "${TILLR_EVIDENCE_FILE:-}" > "` + out + `"`}}
		_, err = run.Exec(context.Background(), st, req, run.ExecOptions{LaneRoot: filepath.Join(dir, "lanes"), Now: time.Now()})
		st.Close()
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		if staged {
			if !strings.HasSuffix(string(got), filepath.Join(runID, "evidence.json")) || strings.Contains(string(got), "inherited") {
				t.Errorf("staged: TILLR_EVIDENCE_FILE = %q, want the scratch snapshot", got)
			}
		} else if len(got) != 0 {
			t.Errorf("unstaged: TILLR_EVIDENCE_FILE = %q, want unset", got)
		}
	}
}
