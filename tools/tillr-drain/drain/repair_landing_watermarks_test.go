package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/heavyrun"
	"github.com/mschulkind-oss/tillr-drain/internal/heavycadence"
	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/testbudgets"
)

func TestLandedRepairWatermarksRequireAPassOnTheLandedTree(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t)
	l.gatePolicy.LandingStrategy = "after-merge"
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	writeForkFile(t, filepath.Join(f.root, "changed"), "new tree\n")
	runGit(t, f.root, "add", "changed")
	runGit(t, f.root, "commit", "-qm", "test: change the tree")
	landed := runGit(t, f.root, "rev-parse", TrunkRef)
	dir, err := heavyDirectory(ctx, f.root)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, head, result string
	}{
		{"missing evidence", landed, ""},
		{"dropped check", landed, "dropped"},
		{"different tree", base, "pass"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			candidate := Candidate{ItemID: TrunkFixerID(base), RunID: "run-" + tc.name, BaseSHA: base, HeadSHA: tc.head}
			if tc.result != "" {
				path := filepath.Join(RunDir(f.root, candidate.RunID), fixerPhase1File)
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := writeJSONAtomic(path, persistedFixerPhase1{
					RunID: candidate.RunID, BaseSHA: base, HeadSHA: tc.head,
					Checks: []map[string]string{{"check_id": "check-a", "result": tc.result}},
				}); err != nil {
					t.Fatal(err)
				}
			}
			if err := l.recordLandedRepairWatermarks(ctx, candidate, landed); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(dir, heavy.CheckWatermarksFile)); !os.IsNotExist(err) {
				t.Fatalf("unproved repair wrote watermarks: stat err=%v", err)
			}
		})
	}
}

func TestLandedRepairWatermarksRetireNamedSelectorOnlyWithSameTreePass(t *testing.T) {
	ctx := context.Background()
	const selector = "go-test:tools/tillr-drain:./drain:TestWatermarkFix"
	for _, tc := range []struct {
		name       string
		pass       string
		proofHead  string
		wantStatus string
	}{
		{name: "same-tree selector pass", pass: selector, wantStatus: "green"},
		{name: "wrong-tree selector pass", pass: selector, proofHead: "base", wantStatus: "red"},
		{name: "hinted skip", pass: "check-a", wantStatus: "red"},
		{name: "unrelated pass", pass: "check-a", wantStatus: "red"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, l := passFixture(t)
			l.gatePolicy.LandingStrategy = "after-merge"
			base := runGit(t, f.root, "rev-parse", TrunkRef)
			writeForkFile(t, filepath.Join(f.root, "changed"), "repair\n")
			runGit(t, f.root, "add", "changed")
			runGit(t, f.root, "commit", "-qm", "fix: named selector")
			landed := runGit(t, f.root, "rev-parse", TrunkRef)
			dir, err := heavyDirectory(ctx, f.root)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			seed := heavy.CheckWatermarks{
				Version: heavy.CheckWatermarksVersion,
				Checks: map[string]heavy.CheckWatermark{
					selector: {CheckID: selector, Status: "red", RedSinceCommit: base, LastJudgedCommit: base},
				},
			}
			if err := heavyrun.PublishHeavyJSON(dir, heavy.CheckWatermarksFile, seed); err != nil {
				t.Fatal(err)
			}

			head := landed
			if tc.proofHead == "base" {
				head = base
			}
			checks := []map[string]string{{"check_id": tc.pass, "result": "pass"}}
			if tc.name == "hinted skip" {
				checks = []map[string]string{{"check_id": selector, "result": "skipped"}, {"check_id": "check-a", "result": "pass"}}
			}
			candidate := Candidate{ItemID: TrunkFixerID(base), RunID: "run-" + strings.ReplaceAll(tc.name, " ", "-"), BaseSHA: base, HeadSHA: head}
			path := filepath.Join(RunDir(f.root, candidate.RunID), fixerPhase1File)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := writeJSONAtomic(path, persistedFixerPhase1{RunID: candidate.RunID, BaseSHA: base, HeadSHA: head, Checks: checks}); err != nil {
				t.Fatal(err)
			}
			if err := l.recordLandedRepairWatermarks(ctx, candidate, landed); err != nil {
				t.Fatal(err)
			}
			got, err := heavy.ReadCheckWatermarks(ctx, f.root, dir, "", nil)
			if err != nil {
				t.Fatal(err)
			}
			wm := got.Checks[selector]
			if wm.Status != tc.wantStatus {
				t.Fatalf("selector watermark status = %q, want %q; watermark=%+v", wm.Status, tc.wantStatus, wm)
			}
			if tc.wantStatus == "green" && (wm.GreenCommit != landed || wm.LastJudgedCommit != landed) {
				t.Fatalf("selector passing evidence = green commit %q, last judged %q; want landed commit %q", wm.GreenCommit, wm.LastJudgedCommit, landed)
			}
		})
	}
}

type redSelectorReconcileSteps struct {
	*predispatchTestSteps
}

func (s *redSelectorReconcileSteps) JudgeHeavy(context.Context, string, string) ([]HeavyCheck, error) {
	return nil, nil
}

func TestRedHeavySelectorsReconcileOncePerTreeWithoutClockRetries(t *testing.T) {
	ctx := context.Background()
	const selector = "go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/drain:TestRedSelector"
	f, l := passFixture(t)
	tip := runGit(t, f.root, "rev-parse", TrunkRef)
	dir, err := heavyDirectory(ctx, f.root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := heavyrun.PublishHeavyJSON(dir, "heavy.json", HeavyRun{
		BaseSHA: tip, TipSHA: tip, Result: "red", Checks: []HeavyCheck{{CheckID: selector, Result: "fail"}},
	}); err != nil {
		t.Fatal(err)
	}
	calls := 0
	l.cfg.Steps = &redSelectorReconcileSteps{predispatchTestSteps: &predispatchTestSteps{Steps: l.cfg.Steps, fn: func(_ context.Context, _ string, id, _ string) (HeavyCheck, error) {
		calls++
		return HeavyCheck{CheckID: id, Result: "pass"}, nil
	}}}
	if err := l.startHeavy(ctx, tip); err != nil {
		t.Fatal(err)
	}
	l.heavyState.WG.Wait()
	if calls != 1 {
		t.Fatalf("targeted selector calls = %d, want one", calls)
	}

	// Re-admission after elapsed wall time is not a new event and cannot retry the same debt.
	l.cfg.Now = func() time.Time { return time.Now().Add(24 * time.Hour) }
	if err := l.startHeavy(ctx, tip); err != nil {
		t.Fatal(err)
	}
	l.heavyState.WG.Wait()
	if calls != 1 {
		t.Fatalf("clock-only retry made calls = %d, want one total", calls)
	}
	wm, err := heavy.ReadCheckWatermarks(ctx, f.root, dir, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := wm.Checks[selector]; got.Status != "green" || got.GreenTreeSHA == "" {
		t.Fatalf("passing targeted receipt did not settle selector on tree: %+v", got)
	}
}

func TestRedSelectorReconciliationPublishesEachPassAndRecordsDispositions(t *testing.T) {
	ctx := context.Background()
	const first = "go-test:tools/tillr-drain:./drain:TestFirst"
	const second = "go-test:tools/tillr-drain:./drain:TestSecond"
	const third = "go-test:tools/tillr-drain:./drain:TestThird"
	for _, tc := range []struct {
		name       string
		advance    bool
		wantSecond string
		wantThird  string
	}{
		{name: "second fails", wantSecond: "failed"},
		{name: "trunk advances", advance: true, wantSecond: "settled", wantThird: "superseded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, l := passFixture(t)
			tip := runGit(t, f.root, "rev-parse", TrunkRef)
			tree, err := l.revParse(ctx, f.root, tip+"^{tree}")
			if err != nil {
				t.Fatal(err)
			}
			calls := 0
			l.cfg.Steps = &predispatchTestSteps{Steps: l.cfg.Steps, fn: func(_ context.Context, _ string, id, _ string) (HeavyCheck, error) {
				calls++
				if id == second && tc.advance {
					writeForkFile(t, filepath.Join(f.root, "advanced"), "new tree\n")
					runGit(t, f.root, "add", "advanced")
					runGit(t, f.root, "commit", "-qm", "test: advance trunk during selector reconciliation")
				}
				if id == second && !tc.advance {
					return HeavyCheck{CheckID: id, Result: "fail", Detail: "exit 1"}, nil
				}
				return HeavyCheck{CheckID: id, Result: "pass"}, nil
			}}
			selectors := []string{first, second}
			if tc.advance {
				selectors = append(selectors, third)
			}
			if err := l.reconcileRedSelectors(ctx, tip, tree, selectors); err != nil {
				t.Fatal(err)
			}
			if calls != 2 {
				t.Fatalf("judge calls = %d, want 2", calls)
			}
			dir, err := heavy.Directory(ctx, f.root)
			if err != nil {
				t.Fatal(err)
			}
			wm, err := heavy.ReadCheckWatermarks(ctx, f.root, dir, "", nil)
			if err != nil {
				t.Fatal(err)
			}
			if got := wm.Checks[first]; got.Status != "green" || got.GreenTreeSHA != tree {
				t.Fatalf("first passing selector watermark = %+v, want green tree %s", got, tree)
			}
			ledger := readRedSelectorReconciliations(t, filepath.Join(dir, heavyrun.SelectorReconciliationFile))
			assertDisposition := func(selector, want string) {
				t.Helper()
				got, ok := ledger.Dispositions[heavyrun.SelectorDispositionKey(tip, selector, tree)]
				if !ok || got.Status != want || got.UpdatedAt.IsZero() {
					t.Fatalf("disposition for %s = %+v (present %v), want %s with timestamp", selector, got, ok, want)
				}
			}
			assertDisposition(first, "settled")
			assertDisposition(second, tc.wantSecond)
			if tc.advance {
				assertDisposition(third, tc.wantThird)
			}
		})
	}
}

func readRedSelectorReconciliations(t *testing.T, path string) heavyrun.SelectorReconciliations {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var ledger heavyrun.SelectorReconciliations
	if err := json.Unmarshal(raw, &ledger); err != nil {
		t.Fatal(err)
	}
	return ledger
}

func TestRedHeavySelectorUnprovedReceiptsRemainUnresolved(t *testing.T) {
	ctx := context.Background()
	const parent = "go-test-tillr-drain"
	const selector = "go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/drain:TestRedSelector"
	for _, tc := range []struct {
		name      string
		result    string
		detail    string
		wrongTree bool
		timedOut  bool
		wantCalls int
	}{
		{name: "failure", result: "fail", wantCalls: 1},
		{name: "no tests to run", result: "pass", detail: checkresult.DetailFocusedTestAbsent, wantCalls: 1},
		{name: "wrong tree", result: "pass", wrongTree: true},
		{name: "timeout marked as pass", result: "pass", timedOut: true, wantCalls: 1},
		{name: "incomplete receipt", result: "", wantCalls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, l := passFixture(t)
			writeActiveHeavyCheckDecl(t, f.root, parent, []string{"."})
			runGit(t, f.root, "add", "tools/gate/checks")
			runGit(t, f.root, "commit", "-qm", "declare required suite")
			base := runGit(t, f.root, "rev-parse", TrunkRef)
			l.recordWatermarkProofAndDerive(ctx, base, []string{parent})
			tip := commitHeavyReproofPath(t, f.root, "src.txt", "broken\n")
			dir, err := heavyDirectory(ctx, f.root)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := heavyrun.PublishHeavyJSON(dir, "heavy.json", HeavyRun{
				BaseSHA: base, TipSHA: tip, Result: "red", Checks: []HeavyCheck{{CheckID: selector, ParentCheckID: parent, Result: "fail"}},
			}); err != nil {
				t.Fatal(err)
			}
			calls := 0
			l.cfg.Steps = &predispatchTestSteps{Steps: l.cfg.Steps, fn: func(_ context.Context, _ string, id, _ string) (HeavyCheck, error) {
				calls++
				return HeavyCheck{CheckID: id, Result: tc.result, Detail: tc.detail, GoTimedOut: tc.timedOut}, nil
			}}
			_, err = heavy.ReadCheckWatermarks(ctx, f.root, dir, "", nil)
			if err != nil {
				t.Fatal(err)
			}
			tree := "intentionally-wrong-tree"
			if !tc.wrongTree {
				tree, err = l.revParse(ctx, f.root, tip+"^{tree}")
				if err != nil {
					t.Fatal(err)
				}
			}
			l.recordWatermarkProofAndDerive(ctx, tip, []string{selector})
			before, err := heavy.ReadCheckWatermarks(ctx, f.root, dir, "", nil)
			if err != nil || before.Checks[selector].Status == "green" {
				t.Fatalf("an ID without a typed receipt settled the obligation: %+v, err=%v", before.Checks[selector], err)
			}
			if err := l.reconcileRedSelectors(ctx, tip, tree, []string{selector}); err != nil {
				t.Fatal(err)
			}
			wm, err := heavy.ReadCheckWatermarks(ctx, f.root, dir, "", nil)
			if err != nil {
				t.Fatal(err)
			}
			if got := wm.Checks[selector]; got.Status == "green" {
				t.Fatalf("unproved receipt settled selector: %+v", got)
			}
			if green, err := heavy.Green(ctx, f.root); err != nil || green != base {
				t.Fatalf("unproved receipt moved green: %s, err=%v, want %s", green, err, base)
			}
			ledger := readRedSelectorReconciliations(t, filepath.Join(dir, heavyrun.SelectorReconciliationFile))
			disposition, ok := ledger.Dispositions[heavyrun.SelectorDispositionKey(tip, selector, tree)]
			if !ok || disposition.Status != "failed" {
				t.Fatalf("unproved receipt disposition = %+v (present %v), want failed", disposition, ok)
			}
			if tc.name == "no tests to run" && !strings.Contains(disposition.Reason, "no-tests") {
				t.Fatalf("no-tests disposition reason = %q", disposition.Reason)
			}
			if tc.wrongTree && !strings.Contains(disposition.Reason, "unusable") {
				t.Fatalf("wrong-tree disposition reason = %q, want unusable", disposition.Reason)
			}
			if calls != tc.wantCalls {
				t.Fatalf("judge calls = %d, want %d", calls, tc.wantCalls)
			}
		})
	}
}

// Each serial focused selector proof must leave every earlier selector watermark on disk,
// clear the red record through the cadence gate, and never credit the parent declared suite.
func TestNamedSelectorWatermarksSurviveSerialProofsWithoutCreditingParentSuite(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t)
	for _, id := range []string{"go-test-tillr-drain", "dst-invariants", "logging-architecture"} {
		writeActiveHeavyCheckDecl(t, f.root, id, []string{"docs/"})
	}
	runGit(t, f.root, "add", "tools/gate/checks")
	runGit(t, f.root, "commit", "-qm", "chore: declare heavy checks")
	selectors := []string{
		"go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/drain:TestOne",
		"go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/drain:TestTwo",
		"go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/drain:TestThree",
		"go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/drain:TestFour",
	}
	tip := runGit(t, f.root, "rev-parse", TrunkRef)
	tree, err := l.revParse(ctx, f.root, tip+"^{tree}")
	if err != nil {
		t.Fatal(err)
	}
	dir, err := heavyDirectory(ctx, f.root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	red := HeavyRun{BaseSHA: tip, TipSHA: tip, Result: "red"}
	for _, selector := range selectors {
		red.Checks = append(red.Checks, HeavyCheck{CheckID: selector, Result: "fail"})
	}
	if err := heavyrun.PublishHeavyJSON(dir, "heavy.json", red); err != nil {
		t.Fatal(err)
	}
	heavycadence.RecordRun(ctx, f.root, tip, "red", time.Now().Add(-time.Hour))
	l.cfg.Steps = &predispatchTestSteps{Steps: l.cfg.Steps, fn: func(_ context.Context, _ string, id, _ string) (HeavyCheck, error) {
		return HeavyCheck{CheckID: id, Result: "pass"}, nil
	}}

	wmPath := filepath.Join(dir, heavy.CheckWatermarksFile)
	for i, selector := range selectors {
		if err := l.reconcileRedSelectors(ctx, tip, tree, []string{selector}); err != nil {
			t.Fatal(err)
		}
		disk := readCheckWatermarksFile(t, wmPath)
		for _, earlier := range selectors[:i+1] {
			if got := disk.Checks[earlier]; got.Status != "green" || got.GreenCommit != tip || got.GreenTreeSHA != tree {
				t.Fatalf("after proof %d, selector %s on disk = %+v, want green at %s tree %s", i+1, earlier, got, tip, tree)
			}
		}
	}

	final := readCheckWatermarksFile(t, wmPath)
	policy := testbudgets.HeavyCadencePolicy{IntervalMinutes: 120, CommitThreshold: 40}
	if due, reason := heavycadence.CheckDue(ctx, f.root, "", policy, tip, time.Now()); !due || reason != "red-checks-cleared" {
		t.Fatalf("four serial selector proofs: due=%v reason=%s, want red-checks-cleared", due, reason)
	}
	if got := final.Checks["go-test-tillr-drain"]; got.Status != "unknown" {
		t.Fatalf("parent suite after focused selector proofs = %+v, want unknown", got)
	}
	if got := final.Checks["dst-invariants"]; got.Status != "unknown" {
		t.Fatalf("unrelated declared check = %+v, want unknown", got)
	}
	derived, err := heavyrun.DeriveGlobalGreen(ctx, f.root, dir, TrunkRef, final, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if derived != "" {
		t.Fatalf("DeriveGlobalGreen advanced to %s with unrelated declared checks unknown", derived)
	}
}

func readCheckWatermarksFile(t *testing.T, path string) heavy.CheckWatermarks {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var wm heavy.CheckWatermarks
	if err := json.Unmarshal(raw, &wm); err != nil {
		t.Fatal(err)
	}
	return wm
}

func TestNamedSelectorWatermarkReconciliationClosesParentAndProjectsRedEvidence(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t)
	l.gatePolicy.LandingStrategy = "after-merge"
	const parent = "go-test-tillr-drain"
	const first = "go-test:tools/tillr-drain:./drain:TestFirst"
	const second = "go-test:tools/tillr-drain:./drain:TestSecond"
	const worker = "worker-command"
	writeActiveHeavyCheckDecl(t, f.root, parent, []string{"."})
	runGit(t, f.root, "add", "tools/gate/checks")
	runGit(t, f.root, "commit", "-qm", "declare suite")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	l.recordWatermarkProofAndDerive(ctx, base, []string{parent})
	writeForkFile(t, filepath.Join(f.root, "changed"), "red tree\n")
	runGit(t, f.root, "add", "changed")
	runGit(t, f.root, "commit", "-qm", "change tree")
	tip := runGit(t, f.root, "rev-parse", TrunkRef)
	tree := runGit(t, f.root, "rev-parse", tip+"^{tree}")
	dir, err := heavyDirectory(ctx, f.root)
	if err != nil {
		t.Fatal(err)
	}
	hold, busy, err := acquireLoopLock(ctx, f.root)
	if err != nil || busy || hold == nil {
		t.Fatalf("acquiring proof authority: busy=%v err=%v", busy, err)
	}
	checks := []HeavyCheck{
		{CheckID: first, ParentCheckID: parent, Result: "fail", Reads: []string{"first.txt"}},
		{CheckID: second, ParentCheckID: parent, Result: "fail"},
	}
	err = (HeavyRunner{Root: f.root, Lock: hold}).RecordCheckWatermarks(ctx, tip, append([]HeavyCheck{{CheckID: parent, Result: "fail"}}, checks...))
	hold.Close()
	if err != nil {
		t.Fatal(err)
	}
	red := HeavyRun{TipSHA: tip, Result: "red", Checks: checks}
	if err := heavyrun.PublishHeavyJSON(dir, "heavy.json", red); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	heavycadence.RecordRun(ctx, f.root, tip, "red", now)

	var judged []string
	l.cfg.Steps = &redSelectorReconcileSteps{predispatchTestSteps: &predispatchTestSteps{Steps: l.cfg.Steps, fn: func(_ context.Context, _ string, id, _ string) (HeavyCheck, error) {
		judged = append(judged, id)
		return HeavyCheck{CheckID: id, Result: "pass"}, nil
	}}}
	if err := l.reconcileRedSelectors(ctx, tip, tree, []string{first}); err != nil {
		t.Fatal(err)
	}
	red.Checks = append(red.Checks, HeavyCheck{CheckID: worker, Result: "fail"})
	if err := heavyrun.PublishHeavyJSON(dir, "heavy.json", red); err != nil {
		t.Fatal(err)
	}
	status, err := heavy.ReadStatusForBranch(ctx, f.root, "", TrunkRef)
	if err != nil {
		t.Fatal(err)
	}
	states := map[string]string{}
	for _, row := range status.RedEvidence {
		states[row.CheckID] = row.State
	}
	if states[first] != "historical-red" || states[second] != "live-red" || states[worker] != "out-of-catalog" || status.GreenCommit != base {
		t.Fatalf("partial proof projected as states=%v green=%s, want historical/live/out-of-catalog and green=%s", states, status.GreenCommit, base)
	}
	if err := heavyrun.PublishHeavyJSON(dir, "heavy.json", HeavyRun{TipSHA: tip, Result: "red", Checks: checks}); err != nil {
		t.Fatal(err)
	}
	// Advance outside the first selector's declared reads before recovering the second.
	newTip := commitHeavyReproofPath(t, f.root, "second.txt", "fix\n")
	if err := l.bumpLandings(ctx); err != nil {
		t.Fatal(err)
	}
	l.heavyState.WG.Wait()
	if got := runGit(t, f.root, "rev-parse", heavy.GreenRef); got != newTip {
		t.Fatalf("green ref = %s, want %s", got, newTip)
	}
	if strings.Join(judged, ",") != first+","+second {
		t.Fatalf("judge calls = %v, want only the two selectors, once each", judged)
	}
	status, err = heavy.ReadStatusForBranch(ctx, f.root, "", TrunkRef)
	if err != nil || status.Result != "green" || len(status.FailingChecks) != 0 {
		t.Fatalf("settled trunk status = %+v (err %v), want green without live failures", status, err)
	}

	writeForkFile(t, filepath.Join(f.root, "changed"), "later tree\n")
	runGit(t, f.root, "add", "changed")
	runGit(t, f.root, "commit", "-qm", "advance after selector closure")
	later := runGit(t, f.root, "rev-parse", TrunkRef)
	policy := testbudgets.HeavyCadencePolicy{IntervalMinutes: 120, CommitThreshold: 40}
	if due, reason := heavycadence.CheckDue(ctx, f.root, "", policy, later, now); due || reason != "cadence-not-due" {
		t.Fatalf("after closure, cadence = %t %s, want ordinary cadence", due, reason)
	}
	if due, reason := heavycadence.CheckDue(ctx, f.root, "", policy, later, now.Add(3*time.Hour)); !due || reason != "interval-elapsed" {
		t.Fatalf("scheduled heavy audit = %t %s, want interval-elapsed", due, reason)
	}
}
