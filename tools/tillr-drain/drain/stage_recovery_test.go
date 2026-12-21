package drain

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func preserveRecoveryLane(t *testing.T, f refusalLoopFixture, l *Loop) string {
	t.Helper()
	l.cfg.Lanes = []string{"lane-1"}
	if err := l.stageLanes(context.Background()); err != nil {
		t.Fatal(err)
	}
	wt := l.lanePath("lane-1")
	writeForkFile(t, filepath.Join(f.laneRoot, "lane-1", FenceFile), "")
	writeForkFile(t, filepath.Join(wt, "preserved.txt"), "saved work\n")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT OR REPLACE INTO lanes(lane_id,state) VALUES('lane-1','idle')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO dispatches(decision_id,item_id,lane_id,run_id,action,reason,dispatched_at) VALUES('dec-preserved','item-a','lane-1','run-preserved','dispatch','ready',1)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,artifact_refs,event_seq) VALUES('run-preserved','item-a','lane-1','fixture','finished',1,2,'[]',1)`)
		return err
	})
	base := runGit(t, wt, "rev-parse", "HEAD")
	if err := l.preserveWorkFromBase(context.Background(), "lane-1", "run-preserved", base, "interrupted run"); err != nil {
		t.Fatal(err)
	}
	return wt
}

func TestStageRecoveryRecoversPreservedDirtyLaneAfterTrunkAdvance(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	wt := preserveRecoveryLane(t, f, l)

	writeForkFile(t, filepath.Join(f.root, "trunk-repair.txt"), "repaired\n")
	runGit(t, f.root, "add", "trunk-repair.txt")
	runGit(t, f.root, "commit", "-qm", "repair trunk")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	branch := LaneBranch(f.laneRoot, "lane-1")
	runGit(t, wt, "checkout", "--force", "-B", branch, base)
	writeForkFile(t, filepath.Join(wt, "preserved.txt"), "saved work\n")

	s := &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath}
	if err := s.ensureWorktree(ctx, StageSpec{LaneID: "lane-1", ItemID: "item-a", RunID: "run-next", BaseSHA: base}, filepath.Dir(wt), wt); err != nil {
		t.Fatalf("restaging preserved dirty lane on repaired trunk: %v", err)
	}
	if got := runGit(t, wt, "rev-parse", "HEAD"); got != base {
		t.Fatalf("lane head = %s, want %s", got, base)
	}
	if status := runGit(t, wt, "status", "--porcelain", "--untracked-files=all"); status != "" {
		t.Fatalf("lane remains dirty: %s", status)
	}
	if got := runGit(t, f.root, "show", preservedPrefix+"run-preserved:preserved.txt"); got != "saved work" {
		t.Fatalf("preserved work lost from ref: %q", got)
	}
}

func TestStageRecoveryPreservesUnknownDirtyFilesAndActiveLease(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, f refusalLoopFixture, wt string)
	}{
		{
			name: "unknown-file",
			setup: func(t *testing.T, _ refusalLoopFixture, wt string) {
				writeForkFile(t, filepath.Join(wt, "unknown.txt"), "not preserved\n")
			},
		},
		{
			name: "active-lease",
			setup: func(t *testing.T, f refusalLoopFixture, _ string) {
				fixtureWrite(t, f, func(tx *store.Tx) error {
					_, err := tx.Exec(`UPDATE lanes SET state=?, run_id='run-active' WHERE lane_id='lane-1'`, run.LaneStateLeased)
					return err
				})
			},
		},
		{
			name: "active-run",
			setup: func(t *testing.T, f refusalLoopFixture, _ string) {
				fixtureWrite(t, f, func(tx *store.Tx) error {
					_, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,artifact_refs,event_seq) VALUES('run-active','item-a','lane-1','fixture','running',3,0,'[]',1)`)
					return err
				})
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			f, l := passFixture(t, "item-a")
			wt := preserveRecoveryLane(t, f, l)
			tc.setup(t, f, wt)
			base := runGit(t, wt, "rev-parse", "HEAD")
			s := &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath}
			err := s.ensureWorktree(ctx, StageSpec{LaneID: "lane-1", ItemID: "item-a", RunID: "run-next", BaseSHA: base}, filepath.Dir(wt), wt)
			var refusal *LaneRefusalError
			if !errors.As(err, &refusal) || refusal.Reason != ReasonLaneUncommittedWork {
				t.Fatalf("ensureWorktree = %v, want %s refusal", err, ReasonLaneUncommittedWork)
			}
			if got, readErr := os.ReadFile(filepath.Join(wt, "preserved.txt")); readErr != nil || string(got) != "saved work\n" {
				t.Fatalf("preserved bytes changed after refusal: %q/%v", got, readErr)
			}
			if got := runGit(t, wt, "status", "--porcelain", "--untracked-files=all"); got == "" {
				t.Fatal("refused lane was cleared")
			}
		})
	}
}
