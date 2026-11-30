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
	"github.com/mschulkind-oss/tillr/disabledtests"
	"github.com/mschulkind-oss/tillr/settings"
)

// A failed test never fails the trunk proof: the check passes on the rest of the suite,
// and the proof lands one commit that lists the test, with its trailer and its
// `disable-main-` landing, while the proved pointer moves to the proved commit.
func TestTheTrunkProofListsAFailedTestInOneLandedCommit(t *testing.T) {
	const sel = "go-test:tools/m:example.com/m:TestFlaky"
	judge := func(context.Context, string, string) ([]HeavyCheck, error) {
		return []HeavyCheck{{CheckID: "unit", Result: "pass", Disabled: []heavy.DisabledTest{{Selector: sel, FirstLine: "flaky_test.go:9: broke"}}}}, nil
	}
	h := newRevertHarness(t, judge)
	proved := h.land("item-a", "a", "a")

	h.proof()

	tip := heavyGit(t, h.root, "rev-parse", TrunkRef)
	if tip == proved || heavyGit(t, h.root, "rev-parse", tip+"^") != proved {
		t.Fatalf("trunk tip %s should be one commit past the proved %s", tip, proved)
	}
	// The pointer did not wait for the list commit: the proof of the landed commit
	// came first, and the list commit is proved by the next proof like any landing.
	if got := heavyGit(t, h.root, "rev-parse", GreenRef); got != tip {
		t.Fatalf("green = %s, want the list commit %s proved by the following proof", got, tip)
	}
	message := heavyGit(t, h.root, "log", "-1", "--format=%B", tip)
	for _, want := range []string{
		"chore(gate): disable tests that failed the trunk proof of " + proved[:7],
		"- " + sel + ": flaky_test.go:9: broke",
		"Tillr-Disabled-By: trunk-proof " + proved,
	} {
		if !strings.Contains(message, want) {
			t.Fatalf("commit message lacks %q:\n%s", want, message)
		}
	}
	list, err := disabledtests.Load(filepath.Join(h.root, settings.DefaultDisabledTests))
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Disabled) != 1 || list.Disabled[0].Selector != sel || list.Disabled[0].Source != disabledtests.SourceTrunkProof || list.Disabled[0].FailedOn != proved {
		t.Fatalf("list = %+v", list.Disabled)
	}
	if got := h.query(`SELECT item_id FROM landings WHERE item_id LIKE 'disable-main-%'`); len(got) != 1 || got[0] != DisableItemID(proved) {
		t.Fatalf("disable landing rows = %v, want %s", got, DisableItemID(proved))
	}
	if len(h.fixers()) != 0 {
		t.Fatalf("a disabled test files no trunk fixer: %v", h.fixers())
	}

	// The next proof disables the same test again: it is already listed, so nothing lands.
	h.proof()
	if again := heavyGit(t, h.root, "rev-parse", TrunkRef); again != tip {
		t.Fatalf("a listed test lands no second commit: %s -> %s", tip, again)
	}
}

// A list change the fast gate refuses lands nothing and stops nothing: the proof is still
// green and the failed test is only unlisted until a later proof finds it again.
func TestARefusedListCommitLosesNothingButTheListing(t *testing.T) {
	judge := func(context.Context, string, string) ([]HeavyCheck, error) {
		return []HeavyCheck{{CheckID: "unit", Result: "pass", Disabled: []heavy.DisabledTest{{Selector: "go-test:tools/m:example.com/m:TestFlaky"}}}}, nil
	}
	h := newRevertHarness(t, judge)
	h.steps.gate = GateFailed
	proved := h.land("item-a", "a", "a")

	h.proof()

	if got := heavyGit(t, h.root, "rev-parse", TrunkRef); got != proved {
		t.Fatalf("a refused list commit must not land: trunk %s, want %s", got, proved)
	}
	if got := heavyGit(t, h.root, "rev-parse", GreenRef); got != proved {
		t.Fatalf("the proof is still green: green %s, want %s", got, proved)
	}
	if !strings.Contains(h.report.String(), "could not list them") {
		t.Fatalf("the refusal is reported:\n%s", h.report.String())
	}
}

// Only the trunk proof carries the disabling rule: the judge asks the gate to write failed
// tests to a file for the proof, reads them back onto the check, and asks for nothing
// when a replay or a repair judges the same check.
func TestOnlyTheTrunkProofAsksTheGateToDisableFailedTests(t *testing.T) {
	root, base := heavyRepo(t)
	heavyGit(t, root, "update-ref", GreenRef, base)
	work := scratchUnderDurable(t)
	if err := os.MkdirAll(filepath.Join(root, "tools", "gate", "checks"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(root, "tools", "gate", "checks", "go-test-m.json"),
		`{"id":"go-test-m","scope":"tree","tier":"heavy","reads":["value"],"command":["true"]}`)
	heavyCommit(t, root, "decl")
	asked := filepath.Join(work, "asked")
	fakeGate := executable(t, `
only=""
logs=""
while [ "$#" -gt 0 ]; do
	case "$1" in
		--only) only="$2"; shift 2 ;;
		--logs) logs="$2"; shift 2 ;;
		*) shift ;;
	esac
done
mkdir -p "$logs"
if [ -n "${TILLR_GO_SHARDS_DISABLE_FAILED_OUT:-}" ]; then
	printf x >> `+asked+`
	printf '[{"selector":"go-test:tools/m:example.com/m:TestFlaky","first_line":"boom","output":"long"}]' > "$TILLR_GO_SHARDS_DISABLE_FAILED_OUT"
fi
printf '{"kind":"gate.verdict","payload":{"checks":[{"check_id":"%s","result":"pass","duration_ms":5}]}}\n' "$only"
`)
	steps := &ProcessSteps{Root: root, LaneRoot: work, HeavyGateBin: fakeGate, heavyLogSampleInterval: 20 * time.Millisecond}

	// A judge outside the trunk proof (a replay, a repair) is never asked to disable.
	checks, err := steps.JudgeHeavy(context.WithValue(context.Background(), heavyUnownedKey{}, true), root, "go-test-m")
	if err != nil || len(checks) != 1 || len(checks[0].Disabled) != 0 {
		t.Fatalf("outside the proof: %+v, %v", checks, err)
	}
	if _, err := os.Stat(asked); err == nil {
		t.Fatal("the gate was asked to disable failed tests outside the trunk proof")
	}

	runner := heavyFixture(t, root, steps.JudgeHeavy)
	out, err := runner.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var found []heavy.DisabledTest
	for _, run := range out.Runs {
		for _, c := range run.Checks {
			found = append(found, c.Disabled...)
		}
	}
	if len(found) != 1 || found[0].Selector != "go-test:tools/m:example.com/m:TestFlaky" || found[0].FirstLine != "boom" {
		t.Fatalf("the proof should carry the gate's disabled test onto its check: %+v", out.Runs)
	}
}

// The detached proof hands its runs to the loop to settle: the loop moves the pointer for a
// green run and then lands the list commit for the tests that run disabled.
func TestSettlingADetachedProofListsItsDisabledTests(t *testing.T) {
	h := newRevertHarness(t, nil)
	proved := h.land("item-a", "a", "a")
	dir := filepath.Join(h.loop.cfg.LaneRoot, ".rolling")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	run := HeavyRun{BaseSHA: h.base, TipSHA: proved, Result: "green", Checks: []HeavyCheck{{CheckID: "unit", Result: "pass",
		Disabled: []heavy.DisabledTest{{Selector: "go-test:tools/m:example.com/m:TestFlaky", FirstLine: "boom"}}}}}
	err := h.loop.settleDetachedHeavyProof(context.Background(), dir, heavyrun.HeavyProofDone{Attempt: HeavyAttempt{HeavyOutcome: heavy.HeavyOutcome{Runs: []HeavyRun{run}}}, FinishedAtMS: 1})
	if err != nil {
		t.Fatal(err)
	}
	if got := heavyGit(t, h.root, "rev-parse", GreenRef); got != proved {
		t.Fatalf("green = %s, want %s", got, proved)
	}
	tip := heavyGit(t, h.root, "rev-parse", TrunkRef)
	if tip == proved || !strings.Contains(heavyGit(t, h.root, "log", "-1", "--format=%B", tip), "Tillr-Disabled-By: trunk-proof "+proved) {
		t.Fatalf("the settled proof should have landed its list commit; trunk %s", tip)
	}
}

// A failure the proof found on an older commit, repaired by a later landing, is neither
// disabled nor given a trunk fixer: the loop asks whether the check still fails on the tip
// before it lists anything.
func TestAProofFailureRepairedAtTheTipIsNotDisabledAndGetsNoFixer(t *testing.T) {
	const sel = "go-test:tools/m:example.com/m:TestRepaired"
	var h *revertHarness
	landed := false
	judge := func(_ context.Context, dir, _ string) ([]HeavyCheck, error) {
		if _, err := os.Stat(filepath.Join(dir, "repaired")); err == nil {
			return []HeavyCheck{{CheckID: "unit", Result: "pass"}}, nil
		}
		if !landed {
			landed = true
			h.land("item-repair", "repaired", "fixed")
		}
		return []HeavyCheck{{CheckID: "unit", Result: "pass", Disabled: []heavy.DisabledTest{{Selector: sel, FirstLine: "x_test.go:1: broke"}}}}, nil
	}
	h = newRevertHarness(t, judge)
	h.land("item-a", "a", "a")

	h.proof()

	if !landed {
		t.Fatal("the fixture never advanced the trunk during the proof")
	}
	if got := h.query(`SELECT item_id FROM landings WHERE item_id LIKE 'disable-main-%'`); len(got) != 0 {
		t.Fatalf("a failure repaired at the tip produced a disable landing: %v", got)
	}
	if list, err := disabledtests.Load(filepath.Join(h.root, settings.DefaultDisabledTests)); err != nil || len(list.Disabled) != 0 {
		t.Fatalf("list = %+v, %v", list, err)
	}
	if len(h.fixers()) != 0 {
		t.Fatalf("a failure repaired at the tip filed a trunk fixer: %v", h.fixers())
	}
	if !strings.Contains(h.report.String(), "passes on the trunk tip") {
		t.Fatalf("the skip is reported:\n%s", h.report.String())
	}
}

// A red check the proof found on an older commit and a later landing repaired files no trunk
// fixer either.
func TestARedProofCheckRepairedAtTheTipFilesNoFixer(t *testing.T) {
	var h *revertHarness
	landed := false
	judge := func(_ context.Context, dir, _ string) ([]HeavyCheck, error) {
		if _, err := os.Stat(filepath.Join(dir, "repaired")); err == nil {
			return []HeavyCheck{{CheckID: "unit", Result: "pass"}}, nil
		}
		if !landed {
			landed = true
			h.land("item-repair", "repaired", "fixed")
		}
		return []HeavyCheck{{CheckID: "unit", Result: "fail", Detail: "broke"}}, nil
	}
	h = newRevertHarness(t, judge)
	h.loop.gatePolicy.AutoRevert = false
	h.land("item-a", "a", "a")

	h.proof()

	if !landed {
		t.Fatal("the fixture never advanced the trunk during the proof")
	}
	if len(h.fixers()) != 0 {
		t.Fatalf("a failure repaired at the tip filed a trunk fixer: %v", h.fixers())
	}
}
