package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/heavyrun"
	"github.com/mschulkind-oss/tillr/store"
)

// Not parallel: it swaps the package-level heavy.GitOutput hook.
func TestDetachedHeavyLoopDoesNotHoldHeavyStateMutexDuringTipRevParse(t *testing.T) {
	ctx := context.Background()
	root, base := heavyRepo(t)
	heavyGit(t, root, "update-ref", GreenRef, base)
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	if err := os.MkdirAll(filepath.Join(root, "config", "tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "config", "tillr", "gate-policy.json"), []byte(`{
		"landing_strategy": "after-merge",
		"heavy_cadence": {
			"interval_minutes": 60,
			"commit_threshold": 2
		}
	}`), 0o644); err != nil {
		t.Fatal(err)
	}

	c1 := heavyCommit(t, root, "c1")
	c2 := heavyCommit(t, root, "c2")

	dir, err := heavyrun.HeavyDirectory(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	done := heavyrun.HeavyProofDone{
		Attempt: heavyrun.HeavyAttempt{
			PendingTip: c1,
			HeavyOutcome: heavy.HeavyOutcome{
				Runs: []HeavyRun{{
					BaseSHA: base,
					TipSHA:  c1,
					Result:  "green",
					Checks:  []HeavyCheck{{CheckID: "e2e", Result: "pass"}},
				}},
			},
		},
		FinishedAtMS: now.UnixMilli(),
	}
	if err := heavyrun.PublishHeavyJSON(dir, heavyrun.HeavyAttemptDoneFile, done); err != nil {
		t.Fatal(err)
	}

	gp, _, err := ReadGatePolicy(root)
	if err != nil {
		t.Fatal(err)
	}
	var reportBuf strings.Builder
	l := &Loop{
		gatePolicy: gp,
		cfg: LoopConfig{
			Root: root, Store: storePath, LaneRoot: t.TempDir(),
			Lanes: []string{"lane-1"}, Report: &reportBuf,
			Now: func() time.Time { return now },
		},
	}
	l.heavyState.Running = true
	l.heavyState.Wanted = c2

	original := heavy.GitOutput
	defer func() { heavy.GitOutput = original }()
	sawRevParse := false
	mutexHeldDuringRevParse := false
	heavy.GitOutput = func(ctx context.Context, root string, args ...string) (string, error) {
		if len(args) > 0 && args[0] == "rev-parse" {
			sawRevParse = true
			if l.heavyState.Mu.TryLock() {
				l.heavyState.Mu.Unlock()
			} else {
				mutexHeldDuringRevParse = true
			}
		}
		return original(ctx, root, args...)
	}

	l.runDetachedHeavyLoop(ctx, &ProcessSteps{}, "", nil)

	if !sawRevParse {
		t.Fatal("detached loop did not resolve the trunk tip; test does not exercise the rev-parse path")
	}
	if mutexHeldDuringRevParse {
		t.Fatal("heavyState.Mu was held while the trunk tip rev-parse ran")
	}
}
