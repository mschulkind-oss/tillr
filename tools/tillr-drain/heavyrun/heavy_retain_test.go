package heavyrun

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/fixer"
)

// A check whose declared input a newer commit touched is replayed on the advanced trunk:
// only a demonstrated pass supersedes it and records a trunk repair; a still-red replay
// and an unpinnable go-test suite check stay filed, and the record stays untouched.
func TestRetainRedRepairsReplaysTouchedInputsAndSupersedesOnlyProvedPasses(t *testing.T) {
	ctx := context.Background()
	root, base := heavyRepo(t)
	if err := os.WriteFile(filepath.Join(root, "input-x"), []byte("fix\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	heavyGit(t, root, "add", ".")
	heavyGit(t, root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "touch input-x")
	tip := heavyGit(t, root, "rev-parse", "HEAD")

	replayed := []string{}
	runner := heavyFixture(t, root, func(_ context.Context, _ string, only string) ([]HeavyCheck, error) {
		replayed = append(replayed, only)
		result := "fail"
		if only == "docs-pass" {
			result = "pass"
		}
		return []HeavyCheck{{CheckID: only, Result: result}}, nil
	})
	suite := "go-test-tillr-x"
	checks := []HeavyCheck{
		{CheckID: "docs-pass", Result: "fail", Reads: []string{"input-x"}},
		{CheckID: "docs-red", Result: "fail", Reads: []string{"input-x"}},
		{CheckID: "docs-untouched", Result: "fail", Reads: []string{"elsewhere"}},
		{CheckID: suite, Result: "fail", Reads: []string{"input-x"}},
		{CheckID: "stalled", Result: "fail", Reads: []string{"input-x"}, Stalls: 2},
	}
	run := &HeavyRun{BaseSHA: base, TipSHA: base, Result: "red", Checks: append([]HeavyCheck{}, checks...)}
	order := []string{base}
	groups := map[string][]HeavyCheck{base: append([]HeavyCheck{}, checks...)}

	remaining, err := runner.RetainRedRepairs(ctx, run, order, groups)
	if err != nil {
		t.Fatal(err)
	}
	if len(remaining) != 1 {
		t.Fatalf("remaining = %v", remaining)
	}
	kept := map[string]bool{}
	for _, check := range groups[base] {
		kept[check.CheckID] = true
	}
	if kept["docs-pass"] || !kept["docs-red"] || !kept["docs-untouched"] || !kept[suite] || !kept["stalled"] {
		t.Fatalf("kept = %v, want only docs-pass superseded", kept)
	}
	if len(replayed) != 2 || replayed[0] != "docs-pass" || replayed[1] != "docs-red" {
		t.Fatalf("replayed = %v, want docs-pass and docs-red only", replayed)
	}
	for _, check := range run.Checks {
		if check.CheckID == "docs-pass" && !containsAll(check.Detail, "repair deferred to proof of "+ShortSHA(tip), "the focused check passed on the advanced trunk") {
			t.Fatalf("docs-pass detail = %q", check.Detail)
		}
		if check.CheckID == "docs-red" && check.Detail != "" {
			t.Fatalf("docs-red detail = %q, want untouched", check.Detail)
		}
	}
	recorded, err := fixer.RecordedTrunkRepair(ctx, root, tip)
	if err != nil {
		t.Fatal(err)
	}
	if recorded != tip {
		t.Fatalf("recorded trunk repair = %q, want %s from the proved pass", recorded, tip)
	}
}

// With no proved pass, trunk-repair.json is never written, whatever newer commits touched.
func TestRetainRedRepairsRecordsNoRepairWithoutAProvedPass(t *testing.T) {
	ctx := context.Background()
	root, base := heavyRepo(t)
	if err := os.WriteFile(filepath.Join(root, "input-x"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	heavyGit(t, root, "add", ".")
	heavyGit(t, root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "touch input-x")
	tip := heavyGit(t, root, "rev-parse", "HEAD")
	runner := heavyFixture(t, root, func(_ context.Context, _ string, only string) ([]HeavyCheck, error) {
		return []HeavyCheck{{CheckID: only, Result: "fail"}}, nil
	})
	check := HeavyCheck{CheckID: "docs", Result: "fail", Reads: []string{"input-x"}}
	run := &HeavyRun{BaseSHA: base, TipSHA: base, Result: "red", Checks: []HeavyCheck{check}}
	remaining, err := runner.RetainRedRepairs(ctx, run, []string{base}, map[string][]HeavyCheck{base: {check}})
	if err != nil || len(remaining) != 1 {
		t.Fatalf("remaining = %v, err = %v", remaining, err)
	}
	dir, err := HeavyDirectory(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, fixer.TrunkRepairFile)); !os.IsNotExist(err) {
		t.Fatalf("trunk-repair.json exists after an unproved check on %s (stat err %v)", ShortSHA(tip), err)
	}
}

func containsAll(s string, parts ...string) bool {
	for _, p := range parts {
		if !strings.Contains(s, p) {
			return false
		}
	}
	return true
}

// A red check whose declared input a newer trunk commit touched, and whose focused replay
// stays red, is filed at once: Run calls Fix for it and records no trunk repair.
func TestRunFilesFixerImmediatelyWhenTouchedInputStaysRed(t *testing.T) {
	ctx := context.Background()
	root, _ := heavyRepo(t)
	if err := os.WriteFile(filepath.Join(root, "input-x"), []byte("red\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	heavyGit(t, root, "add", ".")
	heavyGit(t, root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "red input-x")
	first := heavyGit(t, root, "rev-parse", "HEAD")
	advanced := false
	runner := heavyFixture(t, root, func(_ context.Context, dir, only string) ([]HeavyCheck, error) {
		if only != "" {
			return []HeavyCheck{{CheckID: only, Result: "fail", Reads: []string{"input-x"}}}, nil
		}
		if heavyGit(t, dir, "rev-parse", "HEAD") == first && !advanced {
			advanced = true
			if err := os.WriteFile(filepath.Join(root, "input-x"), []byte("still red\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			heavyGit(t, root, "add", ".")
			heavyGit(t, root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "touch input-x again")
			return []HeavyCheck{{CheckID: "docs", Result: "fail", Reads: []string{"input-x"}}}, nil
		}
		return []HeavyCheck{{CheckID: "docs", Result: "pass"}}, nil
	})
	var filed []string
	runner.Fix = func(_ context.Context, sha string, checks []HeavyCheck) error {
		if sha != first {
			t.Errorf("fix attributed to %s, want %s", ShortSHA(sha), ShortSHA(first))
		}
		for _, c := range checks {
			filed = append(filed, c.CheckID)
		}
		return nil
	}
	if _, err := runner.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if len(filed) != 1 || filed[0] != "docs" {
		t.Fatalf("fix filed %v, want [docs] immediately", filed)
	}
	dir, err := HeavyDirectory(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, fixer.TrunkRepairFile)); !os.IsNotExist(err) {
		t.Fatalf("trunk-repair.json written without a proved pass (stat err %v)", err)
	}
}
