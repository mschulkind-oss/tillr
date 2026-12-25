package drain

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/heavyrun"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

type repairWatermarkSteps struct {
	*twoPhaseFixerSteps
	land  func(Candidate) string
	judge func(string, string) []HeavyCheck
}

func (s repairWatermarkSteps) Land(_ context.Context, c Candidate) (LandOutcome, error) {
	return LandOutcome{Result: LandLanded, TrunkAfter: s.land(c)}, nil
}

func (s repairWatermarkSteps) JudgeHeavy(_ context.Context, dir, only string) ([]HeavyCheck, error) {
	return s.judge(dir, only), nil
}

func TestLandedRepairWatermarksTriggerHeavyAfterLastRedCheck(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t)
	l.gatePolicy.LandingStrategy = "after-merge"
	green := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", heavy.GreenRef, green)
	runGit(t, f.root, "commit", "--allow-empty", "-qm", "test: record red trunk")
	red := runGit(t, f.root, "rev-parse", TrunkRef)
	redChecks := []HeavyCheck{{CheckID: "check-a", Result: "fail"}, {CheckID: "check-b", Result: "fail"}}
	dir, err := heavyDirectory(ctx, f.root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := heavyrun.PublishHeavy(dir, HeavyRun{TipSHA: red, Result: "red", Checks: redChecks}); err != nil {
		t.Fatal(err)
	}
	if err := heavyrun.PublishHeavyJSON(dir, heavy.CheckWatermarksFile, heavy.CheckWatermarks{
		Version: heavy.CheckWatermarksVersion,
		Checks: map[string]heavy.CheckWatermark{
			"check-a": {Status: "red", LastJudgedCommit: red},
			"check-b": {Status: "red", LastJudgedCommit: red},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := l.fileBestEffortHeavyRepairs(ctx, red, redChecks); err != nil {
		t.Fatal(err)
	}

	lane := l.laneTarget("lane-1")
	runGit(t, f.root, "worktree", "add", "-q", "-b", LaneBranch(f.laneRoot, "lane-1"), lane, red)
	var heavyTips []string
	steps := &repairWatermarkSteps{
		twoPhaseFixerSteps: &twoPhaseFixerSteps{recordingSteps: &recordingSteps{}, gateOutcome: GateOutcome{Outcome: GatePassed}},
		land: func(c Candidate) string {
			// A squash has a different SHA but the same proved tree.
			tree := runGit(t, lane, "rev-parse", c.HeadSHA+"^{tree}")
			tip := runGit(t, f.root, "commit-tree", tree, "-p", c.BaseSHA, "-m", "test: land "+c.ItemID)
			runGit(t, f.root, "update-ref", "refs/heads/"+TrunkRef, tip, c.BaseSHA)
			fixtureWrite(t, f, func(tx *store.Tx) error { return recordFixtureLanding(tx, c.ItemID, c.RunID, tip, 0) })
			return tip
		},
		judge: func(worktree, only string) []HeavyCheck {
			if only != "" {
				t.Errorf("heavy judge invoked with selector %q; want full proof", only)
			}
			tip := runGit(t, worktree, "rev-parse", "HEAD")
			if due, reason := l.heavyCadenceDue(ctx, tip); !due || reason != "red-checks-cleared" {
				t.Errorf("full judge at %s: due=%v reason=%s, want red-checks-cleared", tip, due, reason)
			}
			heavyTips = append(heavyTips, tip)
			return []HeavyCheck{{CheckID: "check-a", Result: "pass"}, {CheckID: "check-b", Result: "pass"}}
		},
	}
	steps.writeGate = func(c Candidate) {
		writeTestRecordEnvelope(t, filepath.Join(RunDir(f.root, c.RunID), GateVerdictRecord), LegacyGateVerdictKind, "fast-verdict", map[string]any{
			"result": GatePassed, "base_sha": c.BaseSHA, "tree_sha": runGit(t, lane, "rev-parse", c.HeadSHA+"^{tree}"),
			"checks": []map[string]string{{"check_id": "fast", "result": "pass"}},
		})
	}
	l.cfg.Steps = steps

	land := func(check, base string) string {
		t.Helper()
		runGit(t, lane, "reset", "--hard", base)
		writeForkFile(t, filepath.Join(lane, check+".txt"), "repaired\n")
		runGit(t, lane, "add", check+".txt")
		runGit(t, lane, "commit", "-qm", "fix: repair "+check)
		id := HeavyRepairBaseID("check:" + check)
		c := Candidate{ItemID: id, RunID: "run-" + check, LaneID: "lane-1", Worktree: lane, BaseSHA: base, HeadSHA: runGit(t, lane, "rev-parse", "HEAD")}
		seedRunRecordFiles(t, f.root, l.laneDirPath("lane-1"), c.RunID, "", base)
		fixtureWrite(t, f, func(tx *store.Tx) error {
			req := run.Request{RunID: c.RunID, ItemID: id, LaneID: c.LaneID, Backend: "fixture"}
			return appendEffect(tx, dispatchStartedKind, req.RunID, pendingWork{
				Decision: Decision{ItemID: id, LaneID: c.LaneID, RunRequest: &req}, BaseSHA: base,
			}, l.cfg.Now())
		})
		if _, landed, err := l.Verify(ctx, c, &LoopResult{}, nil); err != nil || !landed {
			t.Fatalf("Verify %s: landed=%v, err=%v", id, landed, err)
		}
		l.heavyState.WG.Wait()
		return runGit(t, f.root, "rev-parse", TrunkRef)
	}
	watermarks := func() map[string]heavy.CheckWatermark {
		t.Helper()
		wm, err := heavy.ReadCheckWatermarks(ctx, f.root, dir, f.storePath, nil)
		if err != nil {
			t.Fatal(err)
		}
		return wm.Checks
	}

	first := land("check-a", red)
	wm := watermarks()
	if a, b := wm["check-a"], wm["check-b"]; a.Status != "green" || a.GreenCommit != first || b.Status != "red" || b.LastJudgedCommit != red {
		t.Fatalf("first landing %s: check-a=%+v, check-b=%+v", first, a, b)
	}
	if due, reason := l.heavyCadenceDue(ctx, first); due || reason != "red-checks-unproved" || len(heavyTips) != 0 {
		t.Fatalf("first landing: due=%v reason=%s heavy runs=%v", due, reason, heavyTips)
	}
	if got := runGit(t, f.root, "rev-parse", heavy.GreenRef); got != green {
		t.Fatalf("targeted proof moved global green to %s, want %s", got, green)
	}

	last := land("check-b", first)
	if b := watermarks()["check-b"]; b.Status != "green" || b.GreenCommit != last {
		t.Fatalf("last landing %s: check-b=%+v", last, b)
	}
	if !slices.Equal(heavyTips, []string{last}) {
		t.Fatalf("full heavy proof tips = %v, want [%s]", heavyTips, last)
	}
	if !slices.Equal(steps.phase1Calls, []string{"check-a", "check-b"}) || steps.gateCalls != 2 {
		t.Fatalf("repair gates: targeted=%v fast=%d", steps.phase1Calls, steps.gateCalls)
	}
}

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
