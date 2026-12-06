package lanepool

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/preserved"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func runGitTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git -C %s %s: %v\n%s", dir, strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestPreservedDirtyLaneReuseClearsOnlyCoveredWork(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"covered", "novel-working", "novel-index", "novel-file", "ignored-file", "missing-ref", "pruned", "other-lane", "other-head"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			tmp := t.TempDir()
			root := filepath.Join(tmp, "repo")
			laneRoot := filepath.Join(tmp, "lanes")
			storePath := filepath.Join(tmp, "store.db")

			runGitTest(t, tmp, "init", "-b", "main", root)
			runGitTest(t, root, "config", "user.name", "Test")
			runGitTest(t, root, "config", "user.email", "test@example.com")
			writeTestFile(t, filepath.Join(root, "base.txt"), "initial\n")
			runGitTest(t, root, "add", "base.txt")
			runGitTest(t, root, "commit", "-qm", "initial")

			wt := filepath.Join(laneRoot, "lane-1", run.WorktreeDir)
			if err := os.MkdirAll(filepath.Dir(wt), 0o755); err != nil {
				t.Fatal(err)
			}
			writeTestFile(t, filepath.Join(filepath.Dir(wt), FenceFile), "")
			runGitTest(t, root, "worktree", "add", "-q", "-b", "tillr/test/lane-1", wt, "main")
			runGitTest(t, wt, "config", "user.name", "Test")
			runGitTest(t, wt, "config", "user.email", "test@example.com")
			runGitTest(t, wt, "commit", "--allow-empty", "-qm", "unlanded original run")
			head := runGitTest(t, wt, "rev-parse", "HEAD")
			runGitTest(t, root, "update-ref", "refs/tillr/runs/run-original", head)

			s, err := store.Open(ctx, storePath, true)
			if err != nil {
				t.Fatal(err)
			}
			now := func() time.Time { return time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC) }
			err = s.WriteTx(ctx, func(tx *store.Tx) error {
				if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at) VALUES('item-a','Item A','in-queue',1),('item-b','Item B','in-queue',1)`); err != nil {
					return err
				}
				if _, err := tx.Exec(`INSERT OR IGNORE INTO lanes(lane_id,state) VALUES('lane-1','idle')`); err != nil {
					return err
				}
				if _, err := tx.Exec(`INSERT INTO dispatches(decision_id,item_id,lane_id,run_id,action,reason,dispatched_at) VALUES('dec-original','item-a','lane-1','run-original','dispatch','ready',1)`); err != nil {
					return err
				}
				_, err := tx.Exec(`INSERT INTO runs (run_id,item_id,lane_id,backend,state,started_at,finished_at,artifact_refs,event_seq) VALUES ('run-original','item-a','lane-1','fixture','finished',1,2,'[]',1)`)
				return err
			})
			s.Close()
			if err != nil {
				t.Fatal(err)
			}

			writeTestFile(t, filepath.Join(wt, "base.txt"), "staged bytes\n")
			runGitTest(t, wt, "add", "base.txt")
			writeTestFile(t, filepath.Join(wt, "base.txt"), "working bytes\n")
			writeTestFile(t, filepath.Join(wt, "untracked.txt"), "saved untracked\n")

			host := RepoHost{
				Root:     root,
				LaneRoot: laneRoot,
				Store:    storePath,
				Now:      now,
				Git: func(ctx context.Context, dir string, args ...string) (string, error) {
					cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
					out, err := cmd.Output()
					return string(out), err
				},
			}
			if err := host.PreserveWorkFromBase(ctx, "lane-1", "run-original", "", "fixture preservation"); err != nil {
				t.Fatal(err)
			}

			ref := PreservedPrefix + "run-original"
			switch mode {
			case "novel-working":
				writeTestFile(t, filepath.Join(wt, "base.txt"), "new working bytes\n")
			case "novel-index":
				writeTestFile(t, filepath.Join(wt, "base.txt"), "new staged bytes\n")
				runGitTest(t, wt, "add", "base.txt")
				writeTestFile(t, filepath.Join(wt, "base.txt"), "working bytes\n")
			case "novel-file":
				writeTestFile(t, filepath.Join(wt, "novel.txt"), "novel\n")
			case "ignored-file":
				writeTestFile(t, filepath.Join(wt, "ignored.txt"), "novel ignored bytes\n")
				info := runGitTest(t, wt, "rev-parse", "--path-format=absolute", "--git-path", "info/exclude")
				writeTestFile(t, info, "ignored.txt\n")
			case "missing-ref":
				runGitTest(t, root, "update-ref", "-d", ref)
			case "other-head":
				runGitTest(t, wt, "commit", "--allow-empty", "-qm", "another head")
			case "pruned", "other-lane":
				s, err := store.Open(ctx, storePath, true)
				if err != nil {
					t.Fatal(err)
				}
				err = s.WriteTx(ctx, func(tx *store.Tx) error {
					if mode == "pruned" {
						return runhistory.AppendEffect(tx, WorkPrunedKind, "run-original", preserved.PreservedWork{Ref: ref, Repository: root}, now())
					}
					if err := runhistory.AppendEffect(tx, WorkPrunedKind, "run-original", preserved.PreservedWork{Ref: ref, Repository: root}, now()); err != nil {
						return err
					}
					return runhistory.AppendEffect(tx, WorkPreservedKind, "run-original", preserved.PreservedWork{RunID: "run-original", LaneID: "lane-2", Ref: ref, Repository: root}, now())
				})
				s.Close()
				if err != nil {
					t.Fatal(err)
				}
			}

			covered, err := host.PreservedLaneDirtyCovered(ctx, "lane-1", wt)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "covered" {
				if !covered {
					t.Fatalf("covered foreign-item reuse = false, want true")
				}
				if got := runGitTest(t, root, "show", ref+":base.txt"); got != "working bytes" {
					t.Fatal(got)
				}
				if got := runGitTest(t, root, "show", ref+"^2:base.txt"); got != "staged bytes" {
					t.Fatal(got)
				}
			} else if covered {
				t.Fatalf("mode %s: PreservedLaneDirtyCovered = true, want false", mode)
			}
		})
	}
}
