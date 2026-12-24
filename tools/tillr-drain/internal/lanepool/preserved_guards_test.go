package lanepool

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/preserved"
	"github.com/mschulkind-oss/tillr/store"
)

func initGuardRepo(t *testing.T) (string, string, string) {
	t.Helper()
	tmp := t.TempDir()
	root := filepath.Join(tmp, "repo")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, root, "init", "-b", "main")
	runGitTest(t, root, "config", "user.name", "Test")
	runGitTest(t, root, "config", "user.email", "test@example.com")
	writeTestFile(t, filepath.Join(root, "base.txt"), "base\n")
	runGitTest(t, root, "add", "base.txt")
	runGitTest(t, root, "commit", "-qm", "init")
	laneRoot := filepath.Join(tmp, "lanes")
	wt := filepath.Join(laneRoot, "lane-1", "worktree")
	if err := os.MkdirAll(filepath.Dir(wt), 0o755); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, root, "worktree", "add", "-q", "-b", "tillr/test/lane-1", wt, "main")
	storePath := filepath.Join(tmp, "tillr.db")
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	return root, laneRoot, storePath
}

func guardHost(root, laneRoot, storePath string) RepoHost {
	return RepoHost{
		Root:     root,
		LaneRoot: laneRoot,
		Store:    storePath,
		Now:      func() time.Time { return time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC) },
		Git: func(ctx context.Context, dir string, args ...string) (string, error) {
			cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
			out, err := cmd.CombinedOutput()
			if err != nil {
				return "", drainmodel.Externalf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
			}
			return string(out), nil
		},
	}
}

func TestSnapshotWorkRetriesKilledTrackedUpdate(t *testing.T) {
	ctx := context.Background()
	root, laneRoot, storePath := initGuardRepo(t)
	h := guardHost(root, laneRoot, storePath)
	writeTestFile(t, filepath.Join(laneRoot, "lane-1", FenceFile), "")
	wt := filepath.Join(laneRoot, "lane-1", "worktree")
	writeTestFile(t, filepath.Join(wt, "base.txt"), "edited\n")

	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	fakeBin := t.TempDir()
	attempts := filepath.Join(fakeBin, "attempts")
	fakeGit := filepath.Join(fakeBin, "git")
	writeTestFile(t, fakeGit, `#!/bin/sh
case " $* " in
  *" add -u "*)
    printf 'x\n' >> "$KILL_COUNT"
    "$REAL_GIT" "$@"
    status=$?
    if [ "$KILL_MODE" = always ] || [ "$(wc -l < "$KILL_COUNT")" -eq 1 ]; then
      kill -9 $$
    fi
    exit "$status"
    ;;
  *) exec "$REAL_GIT" "$@" ;;
esac
`)
	if err := os.Chmod(fakeGit, 0o755); err != nil {
		t.Fatal(err)
	}
	h.GitEnv = []string{"PATH=" + fakeBin + string(os.PathListSeparator) + os.Getenv("PATH"), "REAL_GIT=" + realGit, "KILL_COUNT=" + attempts, "KILL_MODE=once"}

	if _, err := h.SnapshotWork(ctx, "lane-1", "run-1"); err != nil {
		t.Fatalf("SnapshotWork after killed git add -u = %v", err)
	}
	body, err := os.ReadFile(attempts)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(body), "x\n"); got != 2 {
		t.Fatalf("tracked git add attempts = %d, want 2", got)
	}

	if err := os.Remove(attempts); err != nil {
		t.Fatal(err)
	}
	h.GitEnv = append(h.GitEnv[:len(h.GitEnv)-1], "KILL_MODE=always")
	_, err = h.SnapshotWork(ctx, "lane-1", "run-1")
	if err == nil || !strings.Contains(err.Error(), "signal: killed") {
		t.Fatalf("persistently killed SnapshotWork = %v, want final killed error", err)
	}
	body, err = os.ReadFile(attempts)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(body), "x\n"); got != 3 {
		t.Fatalf("persistent tracked git add attempts = %d, want bounded 3", got)
	}
}

func TestSnapshotAndPreserveFailOnMissingFenceFile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root, laneRoot, storePath := initGuardRepo(t)
	h := guardHost(root, laneRoot, storePath)
	wt := filepath.Join(laneRoot, "lane-1", "worktree")
	writeTestFile(t, filepath.Join(wt, "base.txt"), "edited\n")

	if _, err := h.SnapshotWork(ctx, "lane-1", "run-1"); err == nil || !strings.Contains(err.Error(), FenceFile) {
		t.Fatalf("SnapshotWork = %v, want missing fence file error", err)
	}
	if err := h.PreserveWorkFromBase(ctx, "lane-1", "run-1", "", "test"); err == nil || !strings.Contains(err.Error(), FenceFile) {
		t.Fatalf("PreserveWorkFromBase = %v, want missing fence file error", err)
	}
}

func TestStagedSnapshotHoldsPreserveIncompleteOnAbsentOrUnreadableIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []string{"absent", "corrupt"} {
		t.Run(tc, func(t *testing.T) {
			root, laneRoot, storePath := initGuardRepo(t)
			h := guardHost(root, laneRoot, storePath)
			writeTestFile(t, filepath.Join(laneRoot, "lane-1", FenceFile), "")
			wt := filepath.Join(laneRoot, "lane-1", "worktree")
			writeTestFile(t, filepath.Join(wt, "base.txt"), "edited\n")
			indexPath := runGitTest(t, wt, "rev-parse", "--path-format=absolute", "--git-path", "index")
			if tc == "absent" {
				if err := os.Remove(indexPath); err != nil {
					t.Fatal(err)
				}
			} else {
				writeTestFile(t, indexPath, "not-a-git-index")
			}

			_, err := h.SnapshotWork(ctx, "lane-1", "run-1")
			var ph *PreserveHoldError
			if !errors.As(err, &ph) || ph.Reason != drainmodel.ReasonPreserveIncomplete {
				t.Fatalf("SnapshotWork = %v, want PreserveHoldError(%s)", err, drainmodel.ReasonPreserveIncomplete)
			}
		})
	}
}

func TestApplyPreservedWorkHoldsMissingRefs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root, laneRoot, storePath := initGuardRepo(t)
	h := guardHost(root, laneRoot, storePath)
	wt := filepath.Join(laneRoot, "lane-1", "worktree")

	_, err := h.ApplyPreservedWork(ctx, "lane-1", wt, preserved.PreservedWork{Ref: "refs/tillr/preserved/missing"})
	var ph *PreserveHoldError
	if !errors.As(err, &ph) || ph.Reason != drainmodel.ReasonPreservedWorkMissing || !strings.Contains(err.Error(), "refs/tillr/preserved/missing") {
		t.Fatalf("ApplyPreservedWork(missing Ref) = %v, want %s naming ref", err, drainmodel.ReasonPreservedWorkMissing)
	}

	head := runGitTest(t, wt, "rev-parse", "HEAD")
	_, err = h.ApplyPreservedWork(ctx, "lane-1", wt, preserved.PreservedWork{
		Ref:      head,
		IndexRef: "refs/tillr/preserved/missing-index",
	})
	if !errors.As(err, &ph) || ph.Reason != drainmodel.ReasonPreservedWorkMissing || !strings.Contains(err.Error(), "refs/tillr/preserved/missing-index") {
		t.Fatalf("ApplyPreservedWork(missing IndexRef) = %v, want %s naming index ref", err, drainmodel.ReasonPreservedWorkMissing)
	}
}

func TestSnapshotSummaryFailsOnNonNumericNumstat(t *testing.T) {
	t.Parallel()
	for _, line := range []string{
		"abc\t1\tfoo.txt\x00",
		"1\tdef\tfoo.txt\x00",
		"-\t1\tfoo.txt\x00",
	} {
		_, _, err := SnapshotSummary(line, "", nil)
		wantQuoted := strconv.Quote(strings.TrimSuffix(line, "\x00"))
		if err == nil || !strings.Contains(err.Error(), wantQuoted) {
			t.Fatalf("SnapshotSummary(%q) = %v, want error naming %s", line, err, wantQuoted)
		}
	}
}

func TestPreservationItemReadsDispatchesAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root, laneRoot, storePath := initGuardRepo(t)
	h := guardHost(root, laneRoot, storePath)

	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at) VALUES('item-a','Item A','in-queue',1)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,artifact_refs,event_seq) VALUES('run-only-in-runs','item-a','lane-1','fixture','finished',1,2,'[]',1)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()

	if _, err := h.PreservationItem(ctx, "run-only-in-runs"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("PreservationItem(run-only-in-runs) = %v, want sql.ErrNoRows", err)
	}
}

func TestBlockBodyAtAndStaleBaseGuards(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root, _, storePath := initGuardRepo(t)
	base := runGitTest(t, root, "rev-parse", "HEAD")

	// S26: unnamed body_ref and missing file at commit both return item-definition-fault.
	for _, ref := range []string{"", "briefs/missing.md"} {
		_, _, err := BlockBodyAt(ctx, root, base, ref, "item-a", BlockSource{})
		var ph *PreserveHoldError
		if !errors.As(err, &ph) || ph.Reason != drainmodel.ReasonItemDefinitionFault {
			t.Fatalf("BlockBodyAt(ref=%q) = %v, want %s", ref, err, drainmodel.ReasonItemDefinitionFault)
		}
	}

	// S27: BlockBaseAt holds stale-base when no commit in base..tip carries tip's block.
	writeTestFile(t, filepath.Join(root, "briefs", "item-a.md"), "# item-a\n\n<!-- tillr: item id=\"item-a\" -->\nfirst\n")
	runGitTest(t, root, "add", "briefs/item-a.md")
	runGitTest(t, root, "commit", "-qm", "first")
	firstSHA := runGitTest(t, root, "rev-parse", "HEAD")

	// Amend/rewrite on a side branch or commit an unrelated change at tip, then test
	// BlockBaseAt with a base that is not an ancestor of a commit carrying tip's block
	// (e.g. a disjoint commit as base so base..tip is empty).
	writeTestFile(t, filepath.Join(root, "briefs", "item-a.md"), "# item-a\n\n<!-- tillr: item id=\"item-a\" -->\nsecond\n")
	runGitTest(t, root, "add", "briefs/item-a.md")
	runGitTest(t, root, "commit", "-qm", "second")
	tipSHA := runGitTest(t, root, "rev-parse", "HEAD")

	// Use an orphan commit as base so rev-list base..tip finds no commit carrying tip's block.
	runGitTest(t, root, "checkout", "--orphan", "other-base")
	runGitTest(t, root, "rm", "-rf", "--quiet", ".")
	writeTestFile(t, filepath.Join(root, "briefs", "item-a.md"), "# item-a\n\n<!-- tillr: item id=\"item-a\" -->\nother\n")
	runGitTest(t, root, "add", "briefs/item-a.md")
	runGitTest(t, root, "commit", "-qm", "orphan")
	orphanBase := runGitTest(t, root, "rev-parse", "HEAD")
	runGitTest(t, root, "checkout", "-q", "main")
	_ = firstSHA

	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO items(item_id,title,state,body_ref,updated_at) VALUES('item-a','Item A','in-queue','briefs/item-a.md',1)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		_, bErr := BlockBaseAt(ctx, r, root, orphanBase, tipSHA, "item-a")
		var ph *PreserveHoldError
		if !errors.As(bErr, &ph) || ph.Reason != drainmodel.ReasonStaleBase || !strings.Contains(bErr.Error(), "briefs/item-a.md") {
			t.Fatalf("BlockBaseAt = %v, want %s naming searched path", bErr, drainmodel.ReasonStaleBase)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestBlockBaseAtAdvancesPastStaleGreenForDesignDocAndDefect(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root, _, storePath := initGuardRepo(t)
	staleGreen := runGitTest(t, root, "rev-parse", "HEAD")

	// Create a new design doc after staleGreen without any tillr:item block.
	docPath := "docs/design/pi-fork-diet.md"
	writeTestFile(t, filepath.Join(root, docPath), "# Pi Fork Diet\n\nPlain design doc.\n")
	runGitTest(t, root, "add", docPath)
	runGitTest(t, root, "commit", "-qm", "add design doc")
	docCommit := runGitTest(t, root, "rev-parse", "HEAD")

	// Advance tip further with an unrelated commit.
	writeTestFile(t, filepath.Join(root, "unrelated.txt"), "later\n")
	runGitTest(t, root, "add", "unrelated.txt")
	runGitTest(t, root, "commit", "-qm", "unrelated")
	tipSHA := runGitTest(t, root, "rev-parse", "HEAD")

	// Create an orphan base where docPath does not exist to verify ReasonStaleBase hold.
	runGitTest(t, root, "checkout", "--orphan", "orphan-no-doc")
	runGitTest(t, root, "rm", "-rf", "--quiet", ".")
	writeTestFile(t, filepath.Join(root, "other.txt"), "orphan\n")
	runGitTest(t, root, "add", "other.txt")
	runGitTest(t, root, "commit", "-qm", "orphan")
	orphanBase := runGitTest(t, root, "rev-parse", "HEAD")
	runGitTest(t, root, "checkout", "-q", "main")

	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,body_ref,design_doc,intake_source,updated_at) VALUES('item-design-pi-fork-diet','Pi Fork Diet','in-queue',?,?, 'sync-design',1)`, docPath, docPath); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,body_ref,design_doc,intake_source,updated_at) VALUES('item-design-empty-body','Empty Body','in-queue','',?, 'sync-design',1)`, docPath); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO items(item_id,title,state,body_ref,design_doc,allowed_paths,updated_at) VALUES('defect-04d7aed84490','Defect','in-queue','','',?,1)`, `["`+docPath+`"]`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	err = s.ReadTx(ctx, func(r *store.Reader) error {
		for _, id := range []string{"item-design-pi-fork-diet", "item-design-empty-body", "defect-04d7aed84490"} {
			got, bErr := BlockBaseAt(ctx, r, root, staleGreen, tipSHA, id)
			if bErr != nil {
				t.Fatalf("BlockBaseAt(%s) error = %v", id, bErr)
			}
			if got != docCommit {
				t.Fatalf("BlockBaseAt(%s) = %s, want %s (commit creating %s)", id, got, docCommit, docPath)
			}

			_, sErr := BlockBaseAt(ctx, r, root, orphanBase, tipSHA, id)
			var ph *PreserveHoldError
			if !errors.As(sErr, &ph) || ph.Reason != drainmodel.ReasonStaleBase {
				t.Fatalf("BlockBaseAt(%s, orphan) = %v, want %s", id, sErr, drainmodel.ReasonStaleBase)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestBlockBaseAtAdvancesPastLandedBlockedByAndCompanionPlan(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root, _, storePath := initGuardRepo(t)
	writeTestFile(t, filepath.Join(root, "docs/design/feat.md"), "# Feat\n")
	runGitTest(t, root, "add", "docs/design/feat.md")
	runGitTest(t, root, "commit", "-qm", "design doc")
	staleGreen := runGitTest(t, root, "rev-parse", "HEAD")

	// t1 lands after staleGreen.
	writeTestFile(t, filepath.Join(root, "t1.txt"), "t1\n")
	runGitTest(t, root, "add", "t1.txt")
	runGitTest(t, root, "commit", "-qm", "t1 landed")
	c1 := runGitTest(t, root, "rev-parse", "HEAD")

	// t2 lands after t1.
	writeTestFile(t, filepath.Join(root, "t2.txt"), "t2\n")
	runGitTest(t, root, "add", "t2.txt")
	runGitTest(t, root, "commit", "-qm", "t2 landed")
	c2 := runGitTest(t, root, "rev-parse", "HEAD")

	// Companion plan file lands after t2.
	writeTestFile(t, filepath.Join(root, "docs/design/feat-plan.md"), "# Feat Plan\n")
	runGitTest(t, root, "add", "docs/design/feat-plan.md")
	runGitTest(t, root, "commit", "-qm", "companion plan")
	cPlan := runGitTest(t, root, "rev-parse", "HEAD")

	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, id := range []string{"t1", "t2"} {
			if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at) VALUES(?,?,'in-queue',1)`, id, id); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE items SET state = 'landed' WHERE item_id = ?`, id); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,design_doc,updated_at) VALUES('t3','t3','in-queue','docs/design/feat.md',1)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO item_edges(item_id,blocked_by,kind) VALUES('t3','t1','blocked_by'),('t3','t2','blocked_by')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO landings(landing_id,item_id,run_id,verdict_id,result,base_sha,head_sha,trunk_before,trunk_after,event_seq) VALUES('l-1','t1','r-1','v-1','landed',?,?,?,?,1)`, staleGreen, c1, staleGreen, c1); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO landings(landing_id,item_id,run_id,verdict_id,result,base_sha,head_sha,trunk_before,trunk_after,event_seq) VALUES('l-2','t2','r-2','v-2','landed',?,?,?,?,2)`, c1, c2, c1, c2)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	err = s.ReadTx(ctx, func(r *store.Reader) error {
		got, bErr := BlockBaseAt(ctx, r, root, staleGreen, cPlan, "t3")
		if bErr != nil {
			t.Fatalf("BlockBaseAt(t3) error = %v", bErr)
		}
		if got != cPlan {
			t.Fatalf("BlockBaseAt(t3) = %s, want %s (companion plan after c1=%s, c2=%s)", got, cPlan, c1, c2)
		}
		// Without companion plan in tip (tip=c2), BlockBaseAt still advances to newest landed blocked_by c2.
		gotDep, bErr := BlockBaseAt(ctx, r, root, staleGreen, c2, "t3")
		if bErr != nil {
			t.Fatalf("BlockBaseAt(t3, tip=c2) error = %v", bErr)
		}
		if gotDep != c2 {
			t.Fatalf("BlockBaseAt(t3, tip=c2) = %s, want %s (newest landed blocked_by)", gotDep, c2)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestWritePreservedRefIdempotentForSameRunOrTree(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("same run ID", func(t *testing.T) {
		t.Parallel()
		root, laneRoot, storePath := initGuardRepo(t)
		h := guardHost(root, laneRoot, storePath)
		wt := filepath.Join(laneRoot, "lane-1", "worktree")
		writeTestFile(t, filepath.Join(wt, "base.txt"), "edited\n")
		runGitTest(t, wt, "add", "base.txt")
		tree := runGitTest(t, wt, "write-tree")
		ref := PreservedPrefix + "run-1"

		if err := h.WritePreservedRef(ctx, wt, preserved.PreservedWork{RunID: "run-1", Ref: ref, Summary: "first"}, "commit-tree", tree, "-p", "HEAD"); err != nil {
			t.Fatalf("first WritePreservedRef = %v", err)
		}
		firstSHA := runGitTest(t, wt, "rev-parse", ref)

		if err := h.WritePreservedRef(ctx, wt, preserved.PreservedWork{RunID: "run-1", Ref: ref, Summary: "second"}, "commit-tree", tree, "-p", "HEAD"); err != nil {
			t.Fatalf("second WritePreservedRef = %v, want idempotent nil", err)
		}
		if got := runGitTest(t, wt, "rev-parse", ref); got != firstSHA {
			t.Fatalf("ref moved from %s to %s on idempotent write", firstSHA, got)
		}
	})

	t.Run("same tree", func(t *testing.T) {
		t.Parallel()
		root, laneRoot, storePath := initGuardRepo(t)
		h := guardHost(root, laneRoot, storePath)
		wt := filepath.Join(laneRoot, "lane-1", "worktree")
		writeTestFile(t, filepath.Join(wt, "base.txt"), "edited\n")
		runGitTest(t, wt, "add", "base.txt")
		tree := runGitTest(t, wt, "write-tree")
		ref := PreservedPrefix + "run-same-tree"
		existing := runGitTest(t, wt, "commit-tree", tree, "-p", "HEAD", "-m", "manual snapshot")
		runGitTest(t, wt, "update-ref", ref, existing)

		if err := h.WritePreservedRef(ctx, wt, preserved.PreservedWork{RunID: "run-same-tree", Ref: ref}, "commit-tree", tree, "-p", "HEAD"); err != nil {
			t.Fatalf("WritePreservedRef(same tree) = %v, want idempotent nil", err)
		}
		if got := runGitTest(t, wt, "rev-parse", ref); got != existing {
			t.Fatalf("ref moved from %s to %s on idempotent write", existing, got)
		}
	})

	t.Run("different run ID fails", func(t *testing.T) {
		t.Parallel()
		root, laneRoot, storePath := initGuardRepo(t)
		h := guardHost(root, laneRoot, storePath)
		wt := filepath.Join(laneRoot, "lane-1", "worktree")
		writeTestFile(t, filepath.Join(wt, "base.txt"), "edited\n")
		runGitTest(t, wt, "add", "base.txt")
		tree := runGitTest(t, wt, "write-tree")
		ref := PreservedPrefix + "run-conflict"
		foreignBody, err := json.Marshal(preserved.PreservedWork{RunID: "run-other", Ref: ref})
		if err != nil {
			t.Fatal(err)
		}
		foreign := runGitTest(t, wt, "commit-tree", tree, "-p", "HEAD", "-m", string(foreignBody))
		runGitTest(t, wt, "update-ref", ref, foreign)

		if err := h.WritePreservedRef(ctx, wt, preserved.PreservedWork{RunID: "run-conflict", Ref: ref}, "commit-tree", tree, "-p", "HEAD"); err == nil {
			t.Fatal("WritePreservedRef(different run ID) = nil, want error")
		}
	})

	t.Run("repeated PreserveWorkFromBase", func(t *testing.T) {
		t.Parallel()
		root, laneRoot, storePath := initGuardRepo(t)
		h := guardHost(root, laneRoot, storePath)
		s, err := store.Open(ctx, storePath, true)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at) VALUES('item-a','Item A','in-queue',1)`); err != nil {
				return err
			}
			_, err := tx.Exec(`INSERT INTO dispatches(decision_id,item_id,lane_id,run_id,action,reason,dispatched_at) VALUES('dec-1','item-a','lane-1','run-repeat','dispatch','ready',1)`)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		s.Close()

		writeTestFile(t, filepath.Join(laneRoot, "lane-1", FenceFile), "")
		wt := filepath.Join(laneRoot, "lane-1", "worktree")
		writeTestFile(t, filepath.Join(wt, "base.txt"), "edited\n")

		if err := h.PreserveWorkFromBase(ctx, "lane-1", "run-repeat", "", "first"); err != nil {
			t.Fatalf("first PreserveWorkFromBase = %v", err)
		}
		if err := h.PreserveWorkFromBase(ctx, "lane-1", "run-repeat", "", "second"); err != nil {
			t.Fatalf("second PreserveWorkFromBase = %v", err)
		}
	})
}

func TestApplyPreservedWorkDropsEmptyAlreadyUpstreamCommits(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root, laneRoot, storePath := initGuardRepo(t)
	h := guardHost(root, laneRoot, storePath)
	wt := filepath.Join(laneRoot, "lane-1", "worktree")

	// Lane has two commits on top of base: commit 1 modifies base.txt, commit 2 adds extra.txt.
	writeTestFile(t, filepath.Join(wt, "base.txt"), "upstreamed\n")
	runGitTest(t, wt, "add", "base.txt")
	runGitTest(t, wt, "commit", "-qm", "lane commit 1")

	writeTestFile(t, filepath.Join(wt, "extra.txt"), "extra\n")
	runGitTest(t, wt, "add", "extra.txt")
	runGitTest(t, wt, "commit", "-qm", "lane commit 2")
	parent := runGitTest(t, wt, "rev-parse", "HEAD")

	// Preserve uncommitted work on top of lane commit 2.
	writeTestFile(t, filepath.Join(wt, "extra.txt"), "extra\nworking\n")
	tree := runGitTest(t, wt, "write-tree")
	_ = tree
	runGitTest(t, wt, "add", "extra.txt")
	stagedTree := runGitTest(t, wt, "write-tree")
	ref := "refs/tillr/preserved/run-empty-cp"
	preservedSHA := runGitTest(t, wt, "commit-tree", stagedTree, "-p", parent, "-m", "preserved")
	runGitTest(t, wt, "update-ref", ref, preservedSHA)

	// Reset lane back to main, then advance main with commit 1's exact change so
	// cherry-picking mb..parent hits an empty commit for lane commit 1.
	runGitTest(t, wt, "reset", "--hard", "main")
	writeTestFile(t, filepath.Join(wt, "base.txt"), "upstreamed\n")
	runGitTest(t, wt, "add", "base.txt")
	runGitTest(t, wt, "commit", "-qm", "main already has commit 1")

	conflict, err := h.ApplyPreservedWork(ctx, "lane-1", wt, preserved.PreservedWork{Ref: ref})
	if err != nil {
		t.Fatalf("ApplyPreservedWork = %v, want nil (empty commit dropped)", err)
	}
	if conflict != nil {
		t.Fatalf("ApplyPreservedWork conflict = %+v, want nil", conflict)
	}
	gotExtra, err := os.ReadFile(filepath.Join(wt, "extra.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(gotExtra) != "extra\nworking\n" {
		t.Fatalf("extra.txt = %q, want %q", string(gotExtra), "extra\nworking\n")
	}
}
