package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// TestTILLR506RetryAfterRewritePreservesOffTrunkLaneTip reproduces the stale-base
// no-candidate shape: item_base_sha is reachable from neither the lane HEAD nor the
// rewritten trunk, while the clean lane HEAD is retained only by the prior run ref.
// A fresh stage must first pin an independent preservation ref because staging the
// new run may repoint the old run ref.
func TestTILLR506RetryAfterRewritePreservesOffTrunkLaneTip(t *testing.T) {
	for _, dirty := range []bool{false, true} {
		name := "clean-preserve-and-restage"
		if dirty {
			name = "dirty-refuses-without-mutation"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			f, l := passFixture(t, "item-a")
			l.cfg.Lanes = []string{"lane-1"}
			if err := l.stageLanes(ctx); err != nil {
				t.Fatal(err)
			}

			worktree := l.laneTarget("lane-1")
			oldBase := runGit(t, f.root, "rev-parse", TrunkRef)
			writeForkFile(t, filepath.Join(l.laneDirPath("lane-1"), ItemBaseSHAFile), oldBase+"\n")
			if err := os.MkdirAll(filepath.Join(worktree, "tools/item-a"), 0o755); err != nil {
				t.Fatal(err)
			}
			writeForkFile(t, filepath.Join(worktree, "tools/item-a/rewrite-work.txt"), "useful work\n")
			runGit(t, worktree, "add", ".")
			runGit(t, worktree, "commit", "-qm", "useful off-trunk work")
			laneHead := runGit(t, worktree, "rev-parse", "HEAD")
			const oldRun = "run-item-a-a1-n1"
			runGit(t, f.root, "update-ref", pinRef(oldRun), laneHead)
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,artifact_refs,event_seq) VALUES(?,?,?,?,?,?,?,?,?)`,
					oldRun, "item-a", "lane-1", "fixture", "exited", 1, 2, "[]", 1)
				return err
			})
			if err := l.holdItemFault(ctx, Candidate{ItemID: "item-a", RunID: oldRun, LaneID: "lane-1", HeadSHA: laneHead}, ReasonStaleBase,
				"item_base_sha is on neither lane HEAD nor rewritten trunk; class: "+staleBaseNoCandidateClassKey); err != nil {
				t.Fatal(err)
			}
			var faultSeq int64
			fixtureRead(t, f, func(r *store.Reader) error {
				faults, err := ReadItemFaults(r)
				if err != nil {
					return err
				}
				faultSeq = faults["item-a"].Seq
				return nil
			})
			fixtureWrite(t, f, func(tx *store.Tx) error {
				if _, err := ClearItemFaultHoldBy(tx, "item-a", faultSeq, l.cfg.Now().UTC(), "operator"); err != nil {
					return err
				}
				_, err := AuthorizeRetry(ctx, tx, RetryRequest{
					ItemID: "item-a", RunID: oldRun, By: "operator", Why: "replay after trunk rewrite",
					At: l.cfg.Now().UTC(),
				})
				return err
			})

			// Replace trunk with an unrelated root commit. The old item base and the
			// lane's useful tip are now off the rewritten trunk by ancestry.
			newBase := runGit(t, f.root, "commit-tree", oldBase+"^{tree}", "-m", "rewritten trunk")
			trunkRef := runGit(t, f.root, "rev-parse", "--symbolic-full-name", TrunkRef)
			runGit(t, f.root, "update-ref", trunkRef, newBase, oldBase)
			writeForkFile(t, filepath.Join(l.laneDirPath("lane-1"), ItemBaseSHAFile), oldBase+"\n")
			if dirty {
				writeForkFile(t, filepath.Join(worktree, "dirty.txt"), "uncommitted\n")
			}

			stager := &LaneStager{
				Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot,
				Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"),
				Now:      l.cfg.Now,
			}
			err := stager.Stage(ctx, StageSpec{
				ItemID: "item-a", LaneID: "lane-1", RunID: "run-item-a-a2-n1",
				Backend: "fixture", WorkingDir: WorktreeDir,
				BaseSHA: newBase, ItemBaseSHA: newBase,
			})

			preservedRef := preservedPrefix + "lane-tip-" + laneHead
			if dirty {
				if err == nil || !strings.Contains(err.Error(), "uncommitted work") {
					t.Fatalf("dirty retry stage error = %v, want explicit uncommitted-work refusal", err)
				}
				if got := runGit(t, worktree, "rev-parse", "HEAD"); got != laneHead {
					t.Fatalf("dirty lane HEAD moved to %s, want %s", got, laneHead)
				}
				if got := runGit(t, worktree, "status", "--porcelain", "--untracked-files=all"); !strings.Contains(got, "dirty.txt") {
					t.Fatalf("dirty lane work disappeared: %q", got)
				}
				if out := runGit(t, f.root, "for-each-ref", "--format=%(objectname)", preservedRef); out != "" {
					t.Fatalf("dirty lane was preserved and made eligible for reset at %s", out)
				}
				return
			}

			if err != nil {
				t.Fatalf("clean retry stage refused after rewrite: %v", err)
			}
			if got := runGit(t, f.root, "rev-parse", preservedRef); got != laneHead {
				t.Fatalf("preservation ref %s = %s, want %s", preservedRef, got, laneHead)
			}
			if got := runGit(t, worktree, "rev-parse", "HEAD"); got != newBase {
				t.Fatalf("restaged HEAD = %s, want rewritten trunk %s", got, newBase)
			}
			for _, name := range []string{BaseSHAFile, ItemBaseSHAFile} {
				raw, readErr := os.ReadFile(filepath.Join(l.laneDirPath("lane-1"), name))
				if readErr != nil {
					t.Fatal(readErr)
				}
				if got := strings.TrimSpace(string(raw)); got != newBase {
					t.Fatalf("restaged %s = %s, want %s", name, got, newBase)
				}
			}
			if got := runGit(t, f.root, "rev-parse", pinRef(oldRun)); got == "" {
				t.Fatalf("old run ref disappeared despite preserved ref %s", preservedRef)
			}
		})
	}
}
