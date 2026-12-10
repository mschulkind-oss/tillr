package trunkgreen

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/fixer"
	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr/store"
)

func initGitRepo(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init", "-b", "main")
	runGit("config", "user.name", "Test User")
	runGit("config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("init\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "README.md")
	runGit("commit", "-m", "init")
	return root, runGit("rev-parse", "HEAD")
}

func commitFile(t *testing.T, root, rel, body, msg string) string {
	t.Helper()
	path := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", rel}, {"commit", "-m", msg}} {
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	cmd := exec.Command("git", "-C", root, "rev-parse", "HEAD")
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

func setGreenRef(t *testing.T, root, sha string) {
	t.Helper()
	cmd := exec.Command("git", "-C", root, "update-ref", "refs/tillr/green", sha)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("update-ref: %v\n%s", err, out)
	}
}

func TestTrunkGreenHealthyBaseUntouched(t *testing.T) {
	ctx := context.Background()
	root, _ := initGitRepo(t)
	c1 := commitFile(t, root, "a.txt", "a\n", "a")
	setGreenRef(t, root, c1)
	c2 := commitFile(t, root, "b.txt", "b\n", "b")
	setGreenRef(t, root, c2)

	laneDir := t.TempDir()
	st, wrote, err := EvaluateLane(ctx, EvaluateInput{
		Root:     root,
		LaneDir:  laneDir,
		MainSHA:  c2,
		GreenSHA: c2,
		BaseSHA:  c1,
		Now:      time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("EvaluateLane: %v", err)
	}
	if wrote || st.State != "" {
		t.Fatalf("expected healthy base untouched, got wrote=%v st=%+v", wrote, st)
	}
	if _, ok, _ := Read(laneDir); ok {
		t.Fatalf("expected no trunk-green.json for healthy base")
	}
}

func TestTrunkGreenBaseProvedTransition(t *testing.T) {
	ctx := context.Background()
	root, c0 := initGitRepo(t)
	setGreenRef(t, root, c0)
	c1 := commitFile(t, root, "a.txt", "a\n", "a")
	c2 := commitFile(t, root, "b.txt", "b\n", "b")

	laneDir := t.TempDir()
	if err := MarkStagedUnproved(laneDir, c1); err != nil {
		t.Fatal(err)
	}
	// While green is still c0, nothing is written.
	_, wrote, err := EvaluateLane(ctx, EvaluateInput{
		Root:     root,
		LaneDir:  laneDir,
		MainSHA:  c2,
		GreenSHA: c0,
		BaseSHA:  c1,
	})
	if err != nil || wrote {
		t.Fatalf("expected no write while unproved, got wrote=%v err=%v", wrote, err)
	}

	// Green catches up to c2 (covering c1 with no repair).
	setGreenRef(t, root, c2)
	st, wrote, err := EvaluateLane(ctx, EvaluateInput{
		Root:     root,
		LaneDir:  laneDir,
		MainSHA:  c2,
		GreenSHA: c2,
		BaseSHA:  c1,
	})
	if err != nil {
		t.Fatalf("EvaluateLane: %v", err)
	}
	if !wrote || st.State != StateBaseProved || st.TargetSHA != c1 || st.GreenSHA != c2 || st.Seq != 1 {
		t.Fatalf("unexpected base-proved status: wrote=%v st=%+v", wrote, st)
	}
	if HasUnprovedMarker(laneDir) {
		t.Fatalf("expected unproved marker cleared after base-proved")
	}

	// Further green advance does not churn.
	c3 := commitFile(t, root, "c.txt", "c\n", "c")
	setGreenRef(t, root, c3)
	_, wrote, err = EvaluateLane(ctx, EvaluateInput{
		Root:     root,
		LaneDir:  laneDir,
		MainSHA:  c3,
		GreenSHA: c3,
		BaseSHA:  c1,
	})
	if err != nil || wrote {
		t.Fatalf("expected no churn after base-proved, got wrote=%v err=%v", wrote, err)
	}
}

func TestTrunkGreenCheckRepairedOnTipAndGreenAdvanced(t *testing.T) {
	ctx := context.Background()
	root, c0 := initGitRepo(t)
	setGreenRef(t, root, c0)
	c1 := commitFile(t, root, "a.txt", "broken\n", "break")
	c2 := commitFile(t, root, "a.txt", "fixed\n", "fix")

	if err := fixer.RecordTrunkRepair(ctx, root, c2, "fixer-main-1234"); err != nil {
		t.Fatalf("RecordTrunkRepair: %v", err)
	}

	laneDir := t.TempDir()
	st, wrote, err := EvaluateLane(ctx, EvaluateInput{
		Root:     root,
		LaneDir:  laneDir,
		MainSHA:  c2,
		GreenSHA: c0,
		BaseSHA:  c1,
	})
	if err != nil {
		t.Fatalf("EvaluateLane: %v", err)
	}
	if !wrote || st.State != StateCheckRepairedOnTip || st.TargetSHA != c2 || st.Seq != 1 {
		t.Fatalf("unexpected check-repaired-on-tip: wrote=%v st=%+v", wrote, st)
	}

	// Now refs/tillr/green proves c3 >= c2.
	c3 := commitFile(t, root, "b.txt", "b\n", "b")
	setGreenRef(t, root, c3)
	st, wrote, err = EvaluateLane(ctx, EvaluateInput{
		Root:     root,
		LaneDir:  laneDir,
		MainSHA:  c3,
		GreenSHA: c3,
		BaseSHA:  c1,
	})
	if err != nil {
		t.Fatalf("EvaluateLane: %v", err)
	}
	if !wrote || st.State != StateGreenAdvanced || st.TargetSHA != c3 || st.GreenSHA != c3 || st.Seq != 2 {
		t.Fatalf("unexpected green-advanced: wrote=%v st=%+v", wrote, st)
	}
	if st.StagedBaseSHA != c1 {
		t.Fatalf("staged_base_sha = %s, want %s", st.StagedBaseSHA, c1)
	}
}

func TestTrunkGreenCheckProofAndRemovedCheck(t *testing.T) {
	ctx := context.Background()
	root, c0 := initGitRepo(t)
	setGreenRef(t, root, c0)
	c1 := commitFile(t, root, "tools/gate/checks/chk-removed.json", `{"id":"chk-removed"}`+"\n", "add check")

	dir, err := heavy.Directory(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	heavyRun := heavy.HeavyRun{
		TipSHA: c1,
		Checks: []heavy.HeavyCheck{
			{CheckID: "chk-proof", Result: "fail"},
			{CheckID: "chk-removed", Result: "fail"},
		},
	}
	rawHeavy, _ := json.Marshal(heavyRun)
	if err := os.WriteFile(filepath.Join(dir, "heavy.json"), rawHeavy, 0o644); err != nil {
		t.Fatal(err)
	}

	c2 := commitFile(t, root, "ok.txt", "ok\n", "fix chk-proof")
	prog := fixer.HeavyProgress{
		TipSHA: c2,
		Checks: map[string]heavy.HeavyCheck{
			"chk-proof": {CheckID: "chk-proof", Result: "pass"},
		},
		PassedAt: map[string]time.Time{
			"chk-proof": time.Date(2026, 12, 2, 12, 5, 0, 0, time.UTC),
		},
	}
	rawProg, _ := json.Marshal(prog)
	if err := os.WriteFile(filepath.Join(dir, "heavy-progress.json"), rawProg, 0o644); err != nil {
		t.Fatal(err)
	}

	laneDir := t.TempDir()
	st, wrote, err := EvaluateLane(ctx, EvaluateInput{
		Root:     root,
		LaneDir:  laneDir,
		MainSHA:  c2,
		GreenSHA: c0,
		BaseSHA:  c1,
	})
	if err != nil {
		t.Fatalf("EvaluateLane proof: %v", err)
	}
	if !wrote || st.State != StateCheckRepairedOnTip || st.TargetSHA != c2 {
		t.Fatalf("unexpected proof repair: wrote=%v st=%+v", wrote, st)
	}

	// Remove chk-removed.json at c3.
	if err := os.Remove(filepath.Join(root, "tools/gate/checks/chk-removed.json")); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "-A"}, {"commit", "-m", "remove chk-removed"}} {
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	cmd := exec.Command("git", "-C", root, "rev-parse", "HEAD")
	out, _ := cmd.Output()
	c3 := strings.TrimSpace(string(out))

	st, wrote, err = EvaluateLane(ctx, EvaluateInput{
		Root:     root,
		LaneDir:  laneDir,
		MainSHA:  c3,
		GreenSHA: c0,
		BaseSHA:  c1,
	})
	if err != nil {
		t.Fatalf("EvaluateLane removed check: %v", err)
	}
	if !wrote || st.State != StateCheckRepairedOnTip || st.TargetSHA != c3 || st.Seq != 2 {
		t.Fatalf("unexpected removed-check repair: wrote=%v st=%+v", wrote, st)
	}
}

func TestTrunkGreenMonotonicCoalescingAndRewrite(t *testing.T) {
	ctx := context.Background()
	root, c0 := initGitRepo(t)
	c1 := commitFile(t, root, "a.txt", "1\n", "1")
	c2 := commitFile(t, root, "a.txt", "2\n", "2")
	c3 := commitFile(t, root, "a.txt", "3\n", "3")

	laneDir := t.TempDir()
	st1, wrote, err := WriteMonotonic(ctx, root, laneDir, Status{
		State:         StateCheckRepairedOnTip,
		StagedBaseSHA: c0,
		TargetSHA:     c1,
	})
	if err != nil || !wrote || st1.Seq != 1 {
		t.Fatalf("write 1: wrote=%v st=%+v err=%v", wrote, st1, err)
	}

	// Coalesce directly from c1 to c3.
	st2, wrote, err := WriteMonotonic(ctx, root, laneDir, Status{
		State:         StateGreenAdvanced,
		StagedBaseSHA: c0,
		TargetSHA:     c3,
		GreenSHA:      c3,
	})
	if err != nil || !wrote || st2.Seq != 2 || st2.TargetSHA != c3 {
		t.Fatalf("write 2: wrote=%v st=%+v err=%v", wrote, st2, err)
	}

	// Regression to c2 must be ignored.
	stReg, wrote, err := WriteMonotonic(ctx, root, laneDir, Status{
		State:         StateCheckRepairedOnTip,
		StagedBaseSHA: c0,
		TargetSHA:     c2,
	})
	if err != nil || wrote || stReg.TargetSHA != c3 || stReg.Seq != 2 {
		t.Fatalf("expected regression ignored, got wrote=%v st=%+v err=%v", wrote, stReg, err)
	}

	// Downgrade at same target c3 must be ignored.
	stDown, wrote, err := WriteMonotonic(ctx, root, laneDir, Status{
		State:         StateCheckRepairedOnTip,
		StagedBaseSHA: c0,
		TargetSHA:     c3,
	})
	if err != nil || wrote || stDown.State != StateGreenAdvanced {
		t.Fatalf("expected downgrade ignored, got wrote=%v st=%+v err=%v", wrote, stDown, err)
	}

	// Rewrite support via trunk_rewrites: reset and write an orphaned commit SHA mapped to c2.
	if err := Reset(laneDir); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := Read(laneDir); ok {
		t.Fatal("expected Reset to remove trunk-green.json")
	}

	orphanCmd := exec.Command("git", "-C", root, "commit-tree", c0+"^{tree}", "-p", c0, "-m", "rewritten commit")
	orphanOut, err := orphanCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("commit-tree: %v\n%s", err, orphanOut)
	}
	orphanSHA := strings.TrimSpace(string(orphanOut))

	storeDir := filepath.Join(root, ".tillr")
	if err := os.MkdirAll(storeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	storePath := filepath.Join(storeDir, "store.sqlite3")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS trunk_rewrites (old_sha TEXT PRIMARY KEY, new_sha TEXT NOT NULL, recorded_at TEXT NOT NULL, evidence TEXT NOT NULL DEFAULT '')`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO trunk_rewrites(old_sha, new_sha, recorded_at, evidence) VALUES(?,?,?,?)`, orphanSHA, c2, "2026-12-02T00:00:00Z", "test")
		return err
	})
	s.Close()
	if err != nil {
		t.Fatal(err)
	}
	fixer.RegisterRewriteStore(root, storePath)

	_, wrote, err = WriteMonotonic(ctx, root, laneDir, Status{
		State:         StateCheckRepairedOnTip,
		StagedBaseSHA: c0,
		TargetSHA:     orphanSHA,
	})
	if err != nil || !wrote {
		t.Fatalf("write rewritten sha: wrote=%v err=%v", wrote, err)
	}
	stRew, wrote, err := WriteMonotonic(ctx, root, laneDir, Status{
		State:         StateGreenAdvanced,
		StagedBaseSHA: c0,
		TargetSHA:     c3,
		GreenSHA:      c3,
	})
	if err != nil || !wrote || stRew.TargetSHA != c3 || stRew.Seq != 2 {
		t.Fatalf("advance across trunk_rewrites: wrote=%v st=%+v err=%v", wrote, stRew, err)
	}
}

func TestEvaluateLanePrecomputedInputsAndFastPath(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root, base := initGitRepo(t)
	laneDir := filepath.Join(t.TempDir(), "lane-1")

	// Already proved lane returns immediately without touching git even with an invalid GreenSHA.
	if _, wrote, err := WriteMonotonic(ctx, root, laneDir, Status{
		State:         StateBaseProved,
		StagedBaseSHA: base,
		TargetSHA:     base,
		GreenSHA:      base,
	}); err != nil || !wrote {
		t.Fatalf("seed StateBaseProved: wrote=%v err=%v", wrote, err)
	}
	if _, wrote, err := EvaluateLane(ctx, EvaluateInput{
		Root:     root,
		LaneDir:  laneDir,
		MainSHA:  base,
		GreenSHA: "not-a-valid-ref-at-all",
		BaseSHA:  base,
	}); err != nil || wrote {
		t.Fatalf("already-proved fast path: wrote=%v err=%v (want false, nil)", wrote, err)
	}

	// Precomputed BaseInGreen + RepairedSHA + StoreRedChecksLoaded avoids opening StorePath.
	laneDir2 := filepath.Join(t.TempDir(), "lane-2")
	repair := commitFile(t, root, "fix.txt", "fix\n", "repair")
	baseInGreen := false
	repairedSHA := repair
	st, wrote, err := EvaluateLane(ctx, EvaluateInput{
		Root:                 root,
		LaneDir:              laneDir2,
		MainSHA:              repair,
		GreenSHA:             "",
		BaseSHA:              base,
		StorePath:            filepath.Join(t.TempDir(), "does-not-exist", "state.db"),
		BaseInGreen:          &baseInGreen,
		RepairedSHA:          &repairedSHA,
		StoreRedChecksLoaded: true,
		StoreRedChecks:       []string{"unit-test"},
		Now:                  time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC),
	})
	if err != nil || !wrote {
		t.Fatalf("EvaluateLane with precomputed inputs: wrote=%v err=%v", wrote, err)
	}
	if st.State != StateCheckRepairedOnTip || st.TargetSHA != repair || len(st.RepairedChecks) != 1 || st.RepairedChecks[0] != "unit-test" {
		t.Fatalf("unexpected status: %+v", st)
	}
}
