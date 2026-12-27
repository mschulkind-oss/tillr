package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestTrunkAlreadyRedAcquitsWithAccompanyingGateWrapperTimeout(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("disjoint_pass_inherited_with_wrapper_timeout", func(t *testing.T) {
		f, l := oqgp7Fixture(t)
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		steps := &oqgp7ReplaySteps{
			recordingSteps: &recordingSteps{},
			storePath:      f.storePath,
			replays:        map[string]ReplayOutcome{base: {Known: true, Red: []string{"go-test-tillr"}}},
		}
		l.cfg.Steps = steps
		c := Candidate{ItemID: "item-1", BaseSHA: base, RunID: "run-1"}
		gate := GateOutcome{
			Outcome:               GateFailed,
			FailingChecks:         []string{"go-test-tillr", "gate:tillr-gate"},
			CandidateChangedPaths: []string{"docs/guide.md"},
			CheckReads:            map[string][]string{"go-test-tillr": {"tools/tillr/"}},
		}
		out, held, err := l.settleTrunkAlreadyRed(ctx, &c, gate, &LoopResult{})
		if err != nil {
			t.Fatalf("settleTrunkAlreadyRed: %v", err)
		}
		if out != GatePassedInherited || held {
			t.Fatalf("settleTrunkAlreadyRed = (%q, held=%v), want (%q, false)", out, held, GatePassedInherited)
		}
	})

	t.Run("intersecting_acquit_with_wrapper_timeout", func(t *testing.T) {
		f, l := oqgp7Fixture(t)
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		s, err := store.Open(ctx, f.storePath, false)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO items(item_id,state,title,updated_at) VALUES('item-1','in-queue','item 1',1)`)
			return err
		}); err != nil {
			s.Close()
			t.Fatal(err)
		}
		s.Close()
		steps := &oqgp7ReplaySteps{
			recordingSteps: &recordingSteps{},
			storePath:      f.storePath,
			replays:        map[string]ReplayOutcome{base: {Known: true, Red: []string{"go-test-tillr"}}},
		}
		l.cfg.Steps = steps
		c := Candidate{ItemID: "item-1", BaseSHA: base, RunID: "run-1"}
		gate := GateOutcome{
			Outcome:               GateFailed,
			FailingChecks:         []string{"go-test-tillr", "gate:tillr-gate"},
			CandidateChangedPaths: []string{"tools/tillr/main.go"},
			CheckReads:            map[string][]string{"go-test-tillr": {"tools/tillr/"}},
		}
		res := &LoopResult{}
		out, held, err := l.settleTrunkAlreadyRed(ctx, &c, gate, res)
		if err != nil {
			t.Fatalf("settleTrunkAlreadyRed: %v", err)
		}
		if out != "" || !held || res.TrunkAcquitted != 1 {
			t.Fatalf("settleTrunkAlreadyRed = (%q, held=%v, acq=%d), want (\"\", true, 1)", out, held, res.TrunkAcquitted)
		}
	})

	t.Run("wrapper_only_timeout_does_not_acquit", func(t *testing.T) {
		f, l := oqgp7Fixture(t)
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		steps := &oqgp7ReplaySteps{
			recordingSteps: &recordingSteps{},
			storePath:      f.storePath,
			replays:        map[string]ReplayOutcome{base: {Known: true, Red: []string{"go-test-tillr"}}},
		}
		l.cfg.Steps = steps
		c := Candidate{ItemID: "item-1", BaseSHA: base, RunID: "run-1"}
		gate := GateOutcome{
			Outcome:               GateFailed,
			FailingChecks:         []string{"gate:tillr-gate"},
			CandidateChangedPaths: []string{"docs/guide.md"},
		}
		out, held, err := l.settleTrunkAlreadyRed(ctx, &c, gate, &LoopResult{})
		if err != nil {
			t.Fatalf("settleTrunkAlreadyRed: %v", err)
		}
		if out != "" || held {
			t.Fatalf("wrapper-only timeout acquitted: out=%q held=%v, want (\"\", false)", out, held)
		}
	})
}

func TestTrunkAlreadyRedHeavyRepairNotHeldByUnrelatedRedCheck(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("two_red_checks_heavy_repair_A_not_blocked_by_unrelated_B", func(t *testing.T) {
		f, l := oqgp7Fixture(t)
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		// Both check-A and check-B are red on trunk.
		steps := &oqgp7ReplaySteps{
			recordingSteps: &recordingSteps{},
			storePath:      f.storePath,
			replays:        map[string]ReplayOutcome{base: {Known: true, Red: []string{"check-A", "check-B"}}},
		}
		l.cfg.Steps = steps

		// heavy-repair-check-a fixed check-A; only unrelated check-B fails in the gate,
		// even with overlapping/broad reads ("."). It must land via pass-inherited and
		// never be held blocked on check-B (preventing mutual-acquittal deadlock).
		c := Candidate{ItemID: "heavy-repair-check-a", BaseSHA: base, RunID: "run-repair-a"}
		gate := GateOutcome{
			Outcome:               GateFailed,
			FailingChecks:         []string{"check-B"},
			CandidateChangedPaths: []string{"pkg/shared/a.go"},
			CheckReads:            map[string][]string{"check-B": {"."}},
		}
		res := &LoopResult{}
		out, held, err := l.settleTrunkAlreadyRed(ctx, &c, gate, res)
		if err != nil {
			t.Fatalf("settleTrunkAlreadyRed: %v", err)
		}
		if out != GatePassedInherited || held || res.TrunkAcquitted != 0 {
			t.Fatalf("heavy-repair-check-a on unrelated red check-B: out=%q held=%v acq=%d, want (%q, false, 0)",
				out, held, res.TrunkAcquitted, GatePassedInherited)
		}
	})

	t.Run("heavy_repair_A_not_acquitted_on_own_target_check_A", func(t *testing.T) {
		f, l := oqgp7Fixture(t)
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		steps := &oqgp7ReplaySteps{
			recordingSteps: &recordingSteps{},
			storePath:      f.storePath,
			replays:        map[string]ReplayOutcome{base: {Known: true, Red: []string{"check-A", "check-B"}}},
		}
		l.cfg.Steps = steps

		c := Candidate{ItemID: "heavy-repair-check-a", BaseSHA: base, RunID: "run-repair-a"}
		gate := GateOutcome{
			Outcome:               GateFailed,
			FailingChecks:         []string{"check-A"},
			CandidateChangedPaths: []string{"pkg/shared/a.go"},
		}
		out, held, err := l.settleTrunkAlreadyRed(ctx, &c, gate, &LoopResult{})
		if err != nil {
			t.Fatalf("settleTrunkAlreadyRed: %v", err)
		}
		if out != "" || held {
			t.Fatalf("heavy-repair-check-a on its own target check-A: out=%q held=%v, want (\"\", false)", out, held)
		}
	})

	t.Run("trunk_repair_flag_item_not_blocked_by_unrelated_red_check", func(t *testing.T) {
		f, l := oqgp7Fixture(t)
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		s, err := store.Open(ctx, f.storePath, false)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO items(item_id,state,title,trunk_repair,updated_at) VALUES('item-trunk-repair','in-queue','fix check-A',1,1)`)
			return err
		}); err != nil {
			s.Close()
			t.Fatal(err)
		}
		s.Close()
		steps := &oqgp7ReplaySteps{
			recordingSteps: &recordingSteps{},
			storePath:      f.storePath,
			replays:        map[string]ReplayOutcome{base: {Known: true, Red: []string{"check-A", "check-B"}}},
		}
		l.cfg.Steps = steps

		c := Candidate{ItemID: "item-trunk-repair", BaseSHA: base, RunID: "run-tr"}
		gate := GateOutcome{
			Outcome:               GateFailed,
			FailingChecks:         []string{"check-B"},
			CandidateChangedPaths: []string{"pkg/shared/a.go"},
			CheckReads:            map[string][]string{"check-B": {"."}},
		}
		out, held, err := l.settleTrunkAlreadyRed(ctx, &c, gate, &LoopResult{})
		if err != nil {
			t.Fatalf("settleTrunkAlreadyRed: %v", err)
		}
		if out != GatePassedInherited || held {
			t.Fatalf("trunk_repair item on unrelated red check-B: out=%q held=%v, want (%q, false)",
				out, held, GatePassedInherited)
		}
	})
}

func TestTrunkAlreadyRedMatchesOpenFixerCasesBeforeProofRepair(t *testing.T) {
	const (
		check    = "go-tool/unit"
		itemID   = "item-change"
		runID    = "run-change-1"
		laneID   = "lane-1"
		pkg      = "example.com/project/pkg"
		fail     = "--- FAIL: TestTrunk (0.00s)\n    unit_test.go:4: trunk assertion\n"
		testFile = "package pkg\n\nfunc TestTrunk() {\n\tprintln(1)\n}\n\nfunc TestOther() {\n\tprintln(2)\n}\n"
	)
	for _, tc := range []struct {
		name, path, body, extra, want  string
		baseProof, tipReplay, selector bool
	}{
		{name: "disjoint inherits", path: "guide.md", body: "docs\n", want: GatePassedInherited},
		{name: "overlapping keeps candidate and releases lane", path: "pkg/unit_test.go", body: strings.Replace(testFile, "println(2)", "println(3)", 1), want: RefusalTrunkAlreadyRed},
		{name: "base proof also matches selector", path: "guide.md", body: "docs\n", want: GatePassedInherited, baseProof: true, selector: true},
		{name: "edited failing test refuses", path: "pkg/unit_test.go", body: strings.Replace(testFile, "println(1)", "println(3)", 1), want: RefusalGate},
		{name: "additional failing case refuses", path: "guide.md", body: "docs\n", extra: "--- FAIL: TestNew (0.00s)\n", want: RefusalGate},
		{name: "genuine tip replay still rebases", path: "guide.md", body: "docs\n", tipReplay: true, want: GatePassed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			f, l := oqgp7Fixture(t, itemID)
			if err := os.MkdirAll(filepath.Join(f.root, "pkg"), 0o755); err != nil {
				t.Fatal(err)
			}
			writeForkFile(t, filepath.Join(f.root, "go.mod"), "module example.com/project\n")
			writeForkFile(t, filepath.Join(f.root, "pkg/unit_test.go"), testFile)
			runGit(t, f.root, "add", "go.mod", "pkg")
			runGit(t, f.root, "commit", "-qm", "seed tests")
			base := runGit(t, f.root, "rev-parse", TrunkRef)
			fixerLog := writeGateLog(t, t.TempDir(), "fixer.log", fail+"FAIL\t"+pkg+"\t0.001s\n")
			fixerID := TrunkFixerID(base)
			if tc.selector {
				// A legacy fixer may have only a structured Go selector in its criterion.
				fixtureWrite(t, f, func(tx *store.Tx) error {
					if _, err := tx.Exec(`INSERT INTO items(item_id,state,title,updated_at) VALUES(?,?,'fix broken trunk',1)`, fixerID, StateInQueue); err != nil {
						return err
					}
					_, err := tx.Exec(`INSERT INTO item_criteria(item_id,criterion_id,text,state) VALUES(?,'trunk-green',?,'not-done')`, fixerID, "trunk green (red: go-test:.:"+pkg+":TestTrunk)")
					return err
				})
			} else {
				fixerGate := GateOutcome{CheckLogs: map[string]string{check: fixerLog}}
				id, err := l.routeTrunkFixer(ctx, base, []string{check}, fixerGate, "", "")
				if err != nil || id != fixerID {
					t.Fatalf("file trunk fixer: id=%q want %q err=%v", id, fixerID, err)
				}
			}

			if err := os.Remove(fixerLog); err != nil {
				t.Fatal(err)
			}
			writeForkFile(t, filepath.Join(f.root, "tip.txt"), "tip\n")
			runGit(t, f.root, "add", "tip.txt")
			runGit(t, f.root, "commit", "-qm", "advance tip")
			tip := runGit(t, f.root, "rev-parse", TrunkRef)
			if tc.baseProof {
				writeGreenProof(t, l, base, time.Now(), []string{check})
			}
			if !tc.tipReplay {
				writeGreenProof(t, l, tip, time.Now(), []string{check})
			}

			lane := l.lanePath(laneID)
			runGit(t, lane, "reset", "--hard", base)
			writeForkFile(t, filepath.Join(lane, tc.path), tc.body)
			runGit(t, lane, "add", tc.path)
			runGit(t, lane, "commit", "-qm", "candidate change")
			c := Candidate{ItemID: itemID, RunID: runID, LaneID: laneID, BaseSHA: base, Worktree: lane, HeadSHA: runGit(t, lane, "rev-parse", "HEAD")}
			for name, value := range map[string]string{FenceFile: tc.path, ItemFenceFile: tc.path, BaseSHAFile: base} {
				writeForkFile(t, filepath.Join(l.laneDirPath(laneID), name), value+"\n")
			}
			seedCandidateDispatchForTest(t, f, l, c, base)
			if tc.want == RefusalTrunkAlreadyRed {
				owner, err := l.currentLoopOwner()
				if err != nil {
					t.Fatal(err)
				}
				fixtureWrite(t, f, func(tx *store.Tx) error {
					if err := appendEffect(tx, candidateReadyKind, runID, c, l.cfg.Now()); err != nil {
						return err
					}
					if _, err := tx.Exec(`INSERT INTO lanes(state,run_id,lane_id,retention_state) VALUES(?,?,?,'leased')`, run.LaneStateLeased, runID, laneID); err != nil {
						return err
					}
					return appendEffect(tx, examinationOwnerKind, runID, owner, l.cfg.Now())
				})
			}
			log := writeGateLog(t, t.TempDir(), "candidate.log", fail+tc.extra+"FAIL\t"+pkg+"\t0.001s\n")
			verdict := filepath.Join(RunDir(f.root, runID), GateVerdictRecord)
			writeVerdictRecord(t, verdict, map[string]any{"result": GateFailed, "base_sha": base, "tree_sha": runGit(t, lane, "rev-parse", "HEAD^{tree}"), "checks": []map[string]string{{"check_id": check, "result": GateFailed, "log_ref": log}}})
			ps := &ProcessSteps{Root: f.root, Store: f.storePath, Now: l.cfg.Now}
			steps := &oqgp7ReplaySteps{recordingSteps: &recordingSteps{}, storePath: f.storePath,
				replays: map[string]ReplayOutcome{base: {Rev: base, Known: true, Red: []string{check}}, tip: {Rev: tip, Known: true}},
				gateFn: func(c Candidate) (GateOutcome, error) {
					if c.BaseSHA == tip {
						return GateOutcome{Outcome: GatePassed}, nil
					}
					return GateOutcome{Outcome: GateFailed, FailingChecks: []string{check}, CheckReads: map[string][]string{check: {"pkg/"}},
						Finish: func(out GateOutcome) error {
							return ps.recordGateJudgment(ctx, c, gateStepJudgment{Run: runRef{RunID: runID, ItemID: itemID, LaneID: laneID}, Outcome: out.Outcome})
						}}, nil
				}, landFn: func(c Candidate) (LandOutcome, error) {
					return LandOutcome{Result: LandLanded, TrunkAfter: c.HeadSHA}, nil
				}}
			l.cfg.Steps = steps
			var result LoopResult
			_, landed, err := l.verify(ctx, &c, &result, nil)
			if err != nil {
				t.Fatal(err)
			}
			switch tc.want {
			case GatePassedInherited:
				raw, _ := readRecordPayload(verdict)
				var got struct {
					Result    string             `json:"result"`
					Inherited []InheritedFailure `json:"inherited_failures"`
				}
				if err := json.Unmarshal(raw, &got); err != nil || !landed || got.Result != GatePassedInherited || len(got.Inherited) != 1 || got.Inherited[0].TipSHA != base {
					t.Fatalf("landed=%v verdict=%s (err=%v)", landed, raw, err)
				}
			case RefusalTrunkAlreadyRed:
				if landed || !c.TrunkAcquitted || result.TrunkAcquitted != 1 || !hasRefusalStep(t, f, itemID, RefusalTrunkAlreadyRed) {
					t.Fatalf("candidate was not acquitted behind %s: %+v", fixerID, result)
				}
				fixtureRead(t, f, func(r *store.Reader) error {
					wait, _, err := item.ReadWaitingOn(r, itemID)
					if err == nil && (wait == nil || wait.Waiter != "item:"+fixerID || !strings.Contains(wait.Reason, "cases: TestTrunk; paths: "+tc.path)) {
						t.Fatalf("wait = %+v, want %s and the matched test and path", wait, fixerID)
					}
					return err
				})
				attached := readFixerAttachedRows(t, f)
				if len(attached) != 1 || attached[0].ObjectID != runID || attached[0].Payload["kept_candidate"] != true {
					t.Fatalf("kept candidate attachment: %+v", attached)
				}
				work := &pendingWork{Candidate: &c, BaseSHA: base, Decision: Decision{ItemID: itemID, LaneID: laneID, RunRequest: &run.Request{ItemID: itemID, LaneID: laneID, RunID: runID}}}
				settled := l.finishCandidateOutcome(ctx, work, &c, "", false, errTrunkAcquittedHeld)
				if settled.err != nil || settled.stop != "" || runGit(t, lane, "rev-parse", "HEAD") != tip || runGit(t, f.root, "rev-parse", pinRef(runID)) != c.HeadSHA {
					t.Fatalf("kept candidate did not release its lane: stop=%q err=%v", settled.stop, settled.err)
				}
				fixtureRead(t, f, func(r *store.Reader) error {
					var state string
					if err := r.QueryRow(`SELECT state FROM lanes WHERE lane_id=?`, laneID).Scan(&state); err != nil {
						return err
					}
					if state != run.LaneStateIdle {
						t.Fatalf("held candidate lane state = %s, want idle", state)
					}
					return nil
				})
			case RefusalGate:
				if landed || c.TrunkAcquitted || c.BaseSHA != base || !hasRefusalStep(t, f, itemID, RefusalGate) {
					t.Fatalf("should refuse without rebasing or holding: landed=%v result=%+v base=%s", landed, result, c.BaseSHA)
				}
			case GatePassed:
				if !landed || c.TrunkAcquitted || c.BaseSHA != tip {
					t.Fatalf("genuine tip replay did not rebase and re-gate: landed=%v base=%s want %s", landed, c.BaseSHA, tip)
				}
			}
		})
	}
}
