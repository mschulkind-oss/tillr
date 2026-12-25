package drain

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestHintedFailureIsNotPromotedToPassInherited(t *testing.T) {
	f, l := passFixture(t, "item-a")
	c := Candidate{ItemID: "item-a", RunID: "run-a", Worktree: f.root, HeadSHA: "1234abcd"}
	verdictPath := filepath.Join(RunDir(f.root, c.RunID), GateVerdictRecord)
	for _, tc := range []struct {
		name    string
		hinted  []string
		refused bool
	}{
		{"hinted check failed", []string{"suite-a"}, true},
		{"hinted check passed in full", []string{"suite-b"}, false},
		{"gate ran without hints", nil, false},
		{"corrupt marker", []string{}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeVerdictRecord(t, verdictPath, map[string]any{"result": "fail", "checks": []map[string]any{
				{"check_id": "suite-a", "result": "fail"}, {"check_id": "suite-b", "result": "pass"},
			}})
			marker := filepath.Join(RunDir(f.root, c.RunID), gateHintsFile)
			if err := os.RemoveAll(marker); err != nil {
				t.Fatal(err)
			}
			if tc.hinted != nil {
				if err := writeJSONAtomic(marker, tc.hinted); err != nil {
					t.Fatal(err)
				}
				if tc.name == "corrupt marker" {
					writeForkFile(t, marker, "{corrupt")
				}
			}
			err := l.promoteVerdictPassInherited(context.Background(), c, "deadbeef9999", []string{"suite-a"})
			if errors.Is(err, errHintedGateNeedsFullRun) != tc.refused || (err != nil) != tc.refused {
				t.Fatalf("promote error = %v, want refused=%v", err, tc.refused)
			}
			payload, ok := readRecordPayload(verdictPath)
			if !ok {
				t.Fatal("verdict record missing")
			}
			var verdict struct {
				Result string `json:"result"`
			}
			if err := json.Unmarshal(payload, &verdict); err != nil {
				t.Fatal(err)
			}
			want := GatePassedInherited
			if tc.refused {
				want = "fail"
			}
			if verdict.Result != want {
				t.Fatalf("verdict = %q, want %q", verdict.Result, want)
			}
		})
	}
}

func TestHintedFailureIsRegatedInFullBeforeInheriting(t *testing.T) {
	ctx := context.Background()
	f, l := oqgp7Fixture(t, "item-a")
	if err := os.MkdirAll(filepath.Join(f.root, "tools/gate/checks"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "tools/gate/checks/suite-a.json"), `{"id":"suite-a","scope":"tree","tier":"fast","reads":["packs/"]}`)
	runGit(t, f.root, "add", "tools")
	runGit(t, f.root, "commit", "-qm", "declare suite-a")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	lane := l.lanePath("lane-1")
	runGit(t, lane, "reset", "-q", "--hard", base)
	if err := os.MkdirAll(filepath.Join(lane, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(lane, "docs/a.md"), "# A\n")
	runGit(t, lane, "add", "docs")
	runGit(t, lane, "commit", "-qm", "add a doc")
	head := runGit(t, lane, "rev-parse", "HEAD")
	for name, body := range map[string]string{FenceFile: "docs/\n", ItemFenceFile: "docs/\n", BaseSHAFile: base + "\n"} {
		if err := os.WriteFile(filepath.Join(l.laneDirPath("lane-1"), name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cand := Candidate{ItemID: "item-a", RunID: "run-a-1", LaneID: "lane-1", Worktree: lane, BaseSHA: base, HeadSHA: head}
	runDir := RunDir(f.root, cand.RunID)
	var skipped []bool
	steps := &oqgp7ReplaySteps{
		recordingSteps: &recordingSteps{},
		storePath:      f.storePath,
		replays:        map[string]ReplayOutcome{base: {Rev: base, Red: []string{"suite-a"}, Known: true}},
		// The first gate is hinted and stops at its first failure; the second runs in full.
		gateFn: func(c Candidate) (GateOutcome, error) {
			skipped = append(skipped, c.SkipGateHints)
			writeVerdictRecord(t, filepath.Join(runDir, GateVerdictRecord), map[string]any{
				"result": "fail", "checks": []map[string]any{{"check_id": "suite-a", "result": "fail"}},
			})
			marker := filepath.Join(runDir, gateHintsFile)
			if c.SkipGateHints {
				if err := os.Remove(marker); err != nil {
					t.Error(err)
				}
			} else if err := writeJSONAtomic(marker, []string{"suite-a"}); err != nil {
				t.Error(err)
			}
			return GateOutcome{
				Outcome: GateFailed, FailingChecks: []string{"suite-a"},
				SuspectPaths: []string{"docs/a.md"}, CheckWatches: map[string][]string{"suite-a": {"packs/"}},
			}, nil
		},
		landFn: func(Candidate) (LandOutcome, error) {
			return LandOutcome{Result: LandLanded, TrunkAfter: head}, nil
		},
	}
	l.cfg.Steps = steps
	seedRunRecordFiles(t, f.root, l.laneDirPath("lane-1"), cand.RunID, "", base)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE item_criteria SET state='done' WHERE item_id='item-a'`); err != nil {
			return err
		}
		return appendEffect(tx, dispatchStartedKind, cand.RunID, pendingWork{
			Decision: Decision{ItemID: cand.ItemID, LaneID: cand.LaneID, RunRequest: &run.Request{RunID: cand.RunID, ItemID: cand.ItemID, LaneID: cand.LaneID, Backend: "fixture"}},
			BaseSHA:  base,
		}, l.cfg.Now())
	})
	_, landed, err := l.verify(ctx, &cand, &LoopResult{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(skipped) != 2 || skipped[0] || !skipped[1] {
		t.Fatalf("SkipGateHints per gate = %v, want [false true]", skipped)
	}
	if !landed || steps.landed != 1 {
		t.Fatalf("landed = %v, steps.landed = %d", landed, steps.landed)
	}
}

func TestHintedFailureRegatesBeforeQuarantine(t *testing.T) {
	const selector = "go-test:tools/m:example.com/m:TestFlaky"
	f, l := passFixture(t, "item-a")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	c := Candidate{ItemID: "item-a", RunID: "run-quarantine-hint", BaseSHA: base, HeadSHA: base, CandidateChangedPaths: []string{"docs/guide.md"}}
	dir := RunDir(f.root, c.RunID)
	writeVerdictRecord(t, filepath.Join(dir, GateVerdictRecord), map[string]any{"result": "fail", "checks": []map[string]any{{"check_id": selector, "result": "fail"}}})
	if err := writeJSONAtomic(filepath.Join(dir, gateHintsFile), []string{selector}); err != nil {
		t.Fatal(err)
	}
	quarantined, err := l.tryPreGateFlakeQuarantine(context.Background(), &c, GateOutcome{Outcome: GateFailed, FailingChecks: []string{selector}, CandidateChangedPaths: c.CandidateChangedPaths, RepairDetail: "timeout"})
	if quarantined || !errors.Is(err, errHintedGateNeedsFullRun) {
		t.Fatalf("quarantine=%v error=%v", quarantined, err)
	}
	db, err := store.OpenRead(context.Background(), f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.ReadTx(context.Background(), func(r *store.Reader) error {
		var n int
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind='drain.flake-quarantined'`).Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			t.Errorf("quarantined before full re-gate: %d events", n)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// A directory obstructing the hints marker means no hints were exported, so a
// failing verdict must not demand a full re-run for hints that never existed.
func TestObstructedHintMarkerDoesNotForceFullRun(t *testing.T) {
	f, l := passFixture(t, "item-a")
	c := Candidate{ItemID: "item-a", RunID: "run-obstructed", Worktree: f.root, HeadSHA: "1234abcd"}
	writeVerdictRecord(t, filepath.Join(RunDir(f.root, c.RunID), GateVerdictRecord), map[string]any{"result": "fail", "checks": []map[string]any{
		{"check_id": "suite-a", "result": "fail"},
	}})
	marker := filepath.Join(RunDir(f.root, c.RunID), gateHintsFile)
	if err := os.MkdirAll(filepath.Join(marker, "inner"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := l.checkHintedGateVerdict(context.Background(), c); err != nil {
		t.Fatalf("obstructed marker forced a full run: %v", err)
	}
}
