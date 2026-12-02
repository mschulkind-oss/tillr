package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A rebase of main gives every landed commit above its base a new sha, and the landing
// record keeps the old one. The loop must name the rebase as why no record matches, say
// what the operator does, and still file a fixer instead of reverting.
func TestHeavyNamesRebaseOfMainWhenLandedShaChanged(t *testing.T) {
	ctx := context.Background()
	h := newRevertHarness(t, fileRed("a"))
	landed := h.land("item-break", "a", "broken\n")
	tip := h.land("item-docs", "docs-note", "unrelated\n")

	// Rebase main onto a new commit: the landed commits get new shas, the old objects stay.
	heavyGit(t, h.root, "checkout", "-q", "-b", "side", h.base)
	if err := os.WriteFile(filepath.Join(h.root, "upstream"), []byte("moved\n"), 0644); err != nil {
		t.Fatal(err)
	}
	heavyGit(t, h.root, "add", "upstream")
	heavyGit(t, h.root, "commit", "-qm", "chore: upstream moved")
	heavyGit(t, h.root, "checkout", "-q", "main")
	heavyGit(t, h.root, "rebase", "-q", "side")
	rebased := heavyGit(t, h.root, "log", "--format=%H", "--grep=item-break", "-1")
	if rebased == landed {
		t.Fatal("fixture: rebase kept the sha")
	}
	tip = heavyGit(t, h.root, "rev-parse", TrunkRef)
	heavyGit(t, h.root, "update-ref", GreenRef, heavyGit(t, h.root, "rev-parse", "side"))
	rebasedBase := heavyGit(t, h.root, "rev-parse", GreenRef)

	runner := heavyFixture(t, h.root, h.steps.judge)
	runner.Progress = func(line string) { h.loop.reportf("%s", line) }
	check := HeavyCheck{CheckID: "unit", Result: "fail", Detail: "unit output: fail", Reads: []string{"a"}}
	firstRed, fault, reason, err := runner.FindFirstRed(ctx, HeavyRun{BaseSHA: rebasedBase, TipSHA: tip, Result: "red", Checks: []HeavyCheck{check}}, check)
	if err != nil || fault || reason != "" || firstRed != rebased {
		t.Fatalf("FindFirstRed = (%q, %v, %q, %v), want (%q, false, \"\", nil)", firstRed, fault, reason, err, rebased)
	}
	check.FirstRedLanding = firstRed
	out, err := h.loop.revertLanding(ctx, tip, firstRed, []HeavyCheck{check}, nil)
	if err != nil {
		t.Fatalf("revertLanding: %v", err)
	}
	if out.Reverted != "" {
		t.Fatalf("rebased commit triggered an automatic revert: %+v", out)
	}
	check.RevertRefused = out.Refused
	if err := h.loop.fixHeavyChecks(ctx, firstRed, []HeavyCheck{check}); err != nil {
		t.Fatalf("fixHeavyChecks: %v", err)
	}
	if r := h.reverts(); len(r) != 1 || r[0].Result != "not-possible" {
		t.Fatalf("rebased commit reverts = %+v, want one not-possible", r)
	}
	fixers := h.fixers()
	if len(fixers) != 1 || fixers[0] != TrunkFixerID(rebased) {
		t.Fatalf("fixers=%v, want one against %s", fixers, TrunkFixerID(rebased))
	}
	report := h.report.String()
	for _, want := range []string{"a rebase of the trunk changed the landed commit's sha", shortSHA(landed) + " (item item-break) before the rebase", "operator: run git revert " + shortSHA(rebased)} {
		if !strings.Contains(report, want) {
			t.Fatalf("report lacks %q:\n%s", want, report)
		}
	}
	if strings.Contains(report, "no landing record names commit") {
		t.Fatalf("a rebased commit was reported as unrecorded:\n%s", report)
	}
}
