package drain

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
	_ "modernc.org/sqlite"
)

type countingJudgeSteps struct {
	recordingSteps
	storePath string
	gates     atomic.Int32
	lands     atomic.Int32
	verdicts  atomic.Int32
}

func (s *countingJudgeSteps) Gate(_ context.Context, _ Candidate) (GateOutcome, error) {
	s.gates.Add(1)
	return GateOutcome{Outcome: GatePassed}, nil
}

func (s *countingJudgeSteps) Land(_ context.Context, _ Candidate) (LandOutcome, error) {
	s.lands.Add(1)
	return LandOutcome{Result: LandLanded}, nil
}

func (s *countingJudgeSteps) Verdict(_ context.Context, _ Candidate, _ string) error {
	s.verdicts.Add(1)
	return nil
}

func (s *countingJudgeSteps) ItemState(ctx context.Context, id, _, state string, _ ...item.WaitingOn) error {
	if s.storePath == "" {
		return nil
	}
	st, err := store.Open(ctx, s.storePath, true)
	if err != nil {
		return err
	}
	defer st.Close()
	return st.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = ?`, state, id)
		return err
	})
}

func stageFinishedCandidateOnLane(t *testing.T, f refusalLoopFixture, l *Loop, itemID, laneID string) Decision {
	t.Helper()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET allowed_paths = '["candidate.txt"]' WHERE item_id = ?`, itemID)
		return err
	})
	var target *plannedApplication
	plans := mustPlan(t, l)
	for i := range plans {
		if plans[i].decision.ItemID == itemID {
			target = &plans[i]
			break
		}
	}
	if target == nil || target.decision.Action != ActionDispatch || target.decision.LaneID != laneID {
		t.Fatalf("unexpected dispatch plan for %s: %+v", itemID, target)
	}
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	ok, _, err := l.applyPlan(context.Background(), *target, base, l.cfg.Now())
	if err != nil || !ok {
		t.Fatalf("dispatch %s: %v / %v", itemID, ok, err)
	}
	lane := l.lanePath(laneID)
	writeForkFile(t, filepath.Join(l.laneDirPath(laneID), FenceFile), "candidate.txt\n")
	writeForkFile(t, filepath.Join(l.laneDirPath(laneID), ItemFenceFile), "candidate.txt\n")
	writeForkFile(t, filepath.Join(l.laneDirPath(laneID), BaseSHAFile), base+"\n")
	writeForkFile(t, filepath.Join(l.laneDirPath(laneID), ItemBaseSHAFile), base+"\n")
	writeForkFile(t, filepath.Join(l.laneDirPath(laneID), SessionIDFile), "11111111-1111-4111-8111-111111111111\n")
	runDir := RunDir(f.root, target.decision.RunRequest.RunID)
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(runDir, SessionIDFile), "11111111-1111-4111-8111-111111111111\n")
	writeForkFile(t, filepath.Join(runDir, BaseSHAFile), base+"\n")
	writeForkFile(t, filepath.Join(runDir, ItemBaseSHAFile), base+"\n")
	writeForkFile(t, filepath.Join(lane, "candidate.txt"), "candidate "+itemID+"\n")
	runGit(t, lane, "add", "candidate.txt")
	runGit(t, lane, "commit", "-qm", "candidate "+itemID)
	reportPath := filepath.Join(run.DurableDir(l.laneDirPath(laneID), target.decision.RunRequest.RunID), "report.md")
	if err := os.MkdirAll(filepath.Dir(reportPath), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, reportPath, "Done.\nRESULT: done\n")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return applyTerminal(tx, run.Record{
			RunID:        target.decision.RunRequest.RunID,
			ItemID:       itemID,
			LaneID:       laneID,
			Backend:      "fixture",
			State:        run.StateExited,
			ExitCode:     countPtr(0),
			StartedAt:    l.cfg.Now().Format(time.RFC3339),
			FinishedAt:   l.cfg.Now().Format(time.RFC3339),
			ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: reportPath}},
		})
	})
	return target.decision
}

func TestOnePassTakesFinishedRunThroughSettleGateAndLand(t *testing.T) {
	f, l := passFixture(t, "item-a")
	steps := &countingJudgeSteps{storePath: f.storePath}
	l.cfg.Steps = steps
	l.cfg.Lanes = []string{"lane-1"}
	stageFinishedCandidateOnLane(t, f, l, "item-a", "lane-1")

	var result LoopResult
	stop, err := l.pass(context.Background(), &result)
	if err != nil || stop != "" {
		t.Fatalf("pass: stop=%q err=%v", stop, err)
	}
	drainOwned(t, l, &result)

	if result.Candidates != 1 || result.Landed != 1 {
		t.Fatalf("expected one pass to settle and land candidate: %+v", result)
	}
	if steps.gates.Load() != 1 || steps.lands.Load() != 1 || steps.verdicts.Load() != 1 {
		t.Fatalf("expected 1 gate, 1 land, 1 verdict; got gates=%d lands=%d verdicts=%d",
			steps.gates.Load(), steps.lands.Load(), steps.verdicts.Load())
	}

	s := openFixture(t, f.storePath)
	defer s.Close()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var state string
		if err := r.QueryRow(`SELECT state FROM items WHERE item_id = 'item-a'`).Scan(&state); err != nil {
			return err
		}
		if state != "landed" {
			t.Fatalf("item state = %q, want landed", state)
		}
		var laneState string
		if err := r.QueryRow(`SELECT state FROM lanes WHERE lane_id = 'lane-1'`).Scan(&laneState); err != nil {
			return err
		}
		if laneState != run.LaneStateIdle {
			t.Fatalf("lane state = %q, want %q", laneState, run.LaneStateIdle)
		}
		rows, err := r.Query(`SELECT action, COALESCE(pass_id, '') FROM dispatches WHERE item_id = 'item-a' ORDER BY rowid`)
		if err != nil {
			return err
		}
		defer rows.Close()
		var actions []string
		var passIDs []string
		for rows.Next() {
			var action, passID string
			if err := rows.Scan(&action, &passID); err != nil {
				return err
			}
			actions = append(actions, action)
			passIDs = append(passIDs, passID)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if !slices.Equal(actions, []string{ActionDispatch, ActionSettle, ActionJudge}) {
			t.Fatalf("dispatch actions = %v, want [dispatch settle judge]", actions)
		}
		if passIDs[1] == "" || passIDs[1] != passIDs[2] {
			t.Fatalf("settle and judge did not share the same pass_id: %v", passIDs)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func TestHoldRecordedBeforeGateStartsStopsSamePassGate(t *testing.T) {
	t.Run("fault-recorded-during-settle", func(t *testing.T) {
		f, l := passFixture(t, "item-a")
		steps := &countingJudgeSteps{storePath: f.storePath}
		l.cfg.Steps = steps
		l.cfg.Lanes = []string{"lane-1"}
		dispatched := stageFinishedCandidateOnLane(t, f, l, "item-a", "lane-1")

		var recorded atomic.Bool
		l.cfg.Report = writerFunc(func(p []byte) (int, error) {
			if strings.Contains(string(p), " spent ") && recorded.CompareAndSwap(false, true) {
				fixtureWrite(t, f, func(tx *store.Tx) error {
					id := "item-a"
					body, err := json.Marshal(ItemFault{
						ItemID: id,
						RunID:  dispatched.RunRequest.RunID,
						LaneID: "lane-1",
						Reason: StopGateHarnessError,
						Detail: "operator hold recorded before gate",
					})
					if err != nil {
						return err
					}
					_, err = tx.Append(event.Event{Kind: itemFaultKind, ObjectType: "item", ObjectID: &id, Payload: body, At: l.cfg.Now().UTC()})
					return err
				})
			}
			return len(p), nil
		})

		var result LoopResult
		stop, err := l.pass(context.Background(), &result)
		if err != nil || stop != "" {
			t.Fatalf("pass: stop=%q err=%v", stop, err)
		}
		drainOwned(t, l, &result)

		if !recorded.Load() {
			t.Fatal("hold was not recorded during settlement")
		}
		if result.Landed != 0 || steps.gates.Load() != 0 || steps.lands.Load() != 0 {
			t.Fatalf("gate or land ran despite hold recorded before gate: result=%+v gates=%d lands=%d",
				result, steps.gates.Load(), steps.lands.Load())
		}
		assertCandidateRecordedNotDone(t, f.storePath, "item-a")

		plans := mustPlan(t, l)
		if plans[0].decision.Action != ActionHold || plans[0].decision.Reason != StopGateHarnessError {
			t.Fatalf("planner did not hold candidate on recorded fault: %+v", plans[0].decision)
		}

		// Clearing the fault lets the next pass gate and land the retained candidate.
		fixtureWrite(t, f, func(tx *store.Tx) error {
			faults, err := ReadItemFaults(tx.Reader())
			if err != nil {
				return err
			}
			return ClearItemFault(tx, "item-a", faults["item-a"].Seq, l.cfg.Now().UTC())
		})
		stop, err = l.pass(context.Background(), &result)
		if err != nil || stop != "" {
			t.Fatalf("resume pass: stop=%q err=%v", stop, err)
		}
		drainOwned(t, l, &result)
		if result.Landed != 1 || steps.gates.Load() != 1 || steps.lands.Load() != 1 {
			t.Fatalf("clearing hold did not gate and land candidate: result=%+v gates=%d lands=%d",
				result, steps.gates.Load(), steps.lands.Load())
		}
	})

	t.Run("missing-evaluator-hold", func(t *testing.T) {
		f, l := passFixture(t, "item-a")
		steps := &countingJudgeSteps{storePath: f.storePath}
		l.cfg.Steps = steps
		l.cfg.Lanes = []string{"lane-1"}
		stageFinishedCandidateOnLane(t, f, l, "item-a", "lane-1")
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE items SET judge_mode = 'agent' WHERE item_id = 'item-a'`)
			return err
		})

		var result LoopResult
		stop, err := l.pass(context.Background(), &result)
		if err != nil || stop != "" {
			t.Fatalf("pass: stop=%q err=%v", stop, err)
		}
		drainOwned(t, l, &result)

		if result.Landed != 0 || steps.gates.Load() != 0 {
			t.Fatalf("candidate without an evaluator gated in same pass: result=%+v gates=%d",
				result, steps.gates.Load())
		}
		fixtureRead(t, f, func(r *store.Reader) error {
			var n int
			if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind='item.verdict'`).Scan(&n); err != nil {
				return err
			}
			if n != 0 {
				t.Errorf("missing evaluator recorded %d verdict(s)", n)
			}
			return nil
		})
		plans := mustPlan(t, l)
		if plans[0].decision.Action != ActionHold || plans[0].decision.Reason != ReasonJudgeUnreadable {
			t.Fatalf("expected %s hold from planner, got %+v", ReasonJudgeUnreadable, plans[0].decision)
		}
	})
}

func TestSettledCandidateGatesWithoutLanePreemptionReplan(t *testing.T) {
	t.Run("express-request-does-not-preempt-settled-candidate", func(t *testing.T) {
		f, l := passFixture(t, "item-a")
		steps := &countingJudgeSteps{storePath: f.storePath}
		l.cfg.Steps = steps
		l.cfg.Lanes = []string{"lane-1"}
		l.cfg.Policy.Seats = map[string]string{"build": "fixture"}
		recordCandidateForExitedRun(t, f, l, stageFinishedCandidateOnLane(t, f, l, "item-a", "lane-1"))

		// File a default (interactive/express) request while item-a is settling.
		// Under Scheduling Slice 4 (D-SN4), claimSettledCandidateJudge is deleted:
		// settled candidates proceed straight to gate without lane preemption replanning.
		_ = fileFixtureRequestWith(t, f, "Interactive request.\n", "build", item.SingleWorkerWorkflow, []string{"docs/notes.md"}, false)

		var result LoopResult
		stop, err := l.pass(context.Background(), &result)
		if err != nil || stop != "" {
			t.Fatalf("pass: stop=%q err=%v", stop, err)
		}
		drainOwned(t, l, &result)

		if result.Landed != 1 || steps.gates.Load() != 1 || steps.lands.Load() != 1 {
			t.Fatalf("settled candidate should gate and land without preemption replan: result=%+v gates=%d lands=%d",
				result, steps.gates.Load(), steps.lands.Load())
		}
	})
}

func TestClaimSettledJudgeSkipsFinishedDesignDocsAndReusesSavedQuestions(t *testing.T) {
	t.Run("skips-finished-items-design-docs", func(t *testing.T) {
		f, l := passFixture(t, "item-a", "item-done")
		steps := &countingJudgeSteps{storePath: f.storePath}
		l.cfg.Steps = steps
		l.cfg.Lanes = []string{"lane-1"}
		l.cfg.Policy.Seats = map[string]string{"build": "fixture"}

		const doneDoc = "docs/design/done.md"
		if err := os.MkdirAll(filepath.Join(f.root, "docs/design"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(f.root, doneDoc), "# Done\n")
		runGit(t, f.root, "add", doneDoc)
		runGit(t, f.root, "commit", "-qm", "add done design doc")

		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE items SET state = 'landed', design_doc = ? WHERE item_id = 'item-done'`, doneDoc)
			return err
		})
		stageFinishedCandidateOnLane(t, f, l, "item-a", "lane-1")
		// Queue an interactive express item so claimSettledCandidateJudge plans
		// interactive items alongside item-a.
		fileFixtureRequestWith(t, f, "Interactive request.\n", "build", item.SingleWorkerWorkflow, []string{"docs/notes.md"}, false)

		countFile := filepath.Join(t.TempDir(), "vantage-calls")
		l.cfg.QuestionsCmd = []string{"sh", "-c", `echo x >> "$1"; printf '{"index":{"documents":[]}}'`, "_", countFile}

		var result LoopResult
		stop, err := l.pass(context.Background(), &result)
		if err != nil || stop != "" {
			t.Fatalf("pass: stop=%q err=%v", stop, err)
		}
		drainOwned(t, l, &result)

		if raw, err := os.ReadFile(countFile); err == nil && len(raw) > 0 {
			t.Fatalf("claimSettledCandidateJudge invoked QuestionsCmd %d time(s) for finished item design_doc", len(strings.Split(strings.TrimSpace(string(raw)), "\n")))
		}

		// A full planDefinition with examineItem="" must also skip finished items' design docs.
		s := openFixture(t, f.storePath)
		defer s.Close()
		if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
			declared, err := definition.ForReader(r)
			if err != nil {
				return err
			}
			avail := []string{"lane-1"}
			tick := Pass{Now: l.cfg.Now().UTC().Format(time.RFC3339Nano), AvailableLanes: &avail}
			q := &VantageQuestions{Root: f.root, Command: l.cfg.QuestionsCmd}
			_, err = planDefinition(r, tick, l.cfg.Policy, q, declared.Parsed)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if raw, err := os.ReadFile(countFile); err == nil && len(raw) > 0 {
			t.Fatalf("planDefinition(all) invoked QuestionsCmd %d time(s) for finished item design_doc", len(strings.Split(strings.TrimSpace(string(raw)), "\n")))
		}
	})

	t.Run("reuses-saved-questions-index", func(t *testing.T) {
		f, l := passFixture(t, "item-a")
		steps := &countingJudgeSteps{storePath: f.storePath}
		l.cfg.Steps = steps
		l.cfg.Lanes = []string{"lane-1"}
		l.cfg.Policy.Seats = map[string]string{"build": "fixture"}

		const activeDoc = "docs/design/active.md"
		if err := os.MkdirAll(filepath.Join(f.root, "docs/design"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(f.root, activeDoc), "# Active\n")
		runGit(t, f.root, "add", activeDoc)
		runGit(t, f.root, "commit", "-qm", "add active design doc")

		stageFinishedCandidateOnLane(t, f, l, "item-a", "lane-1")
		expressID := fileFixtureRequestWith(t, f, "Interactive request.\n", "build", item.SingleWorkerWorkflow, []string{"docs/notes.md"}, false)
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE items SET design_doc = ? WHERE item_id = ?`, activeDoc, expressID)
			return err
		})

		countFile := filepath.Join(t.TempDir(), "vantage-calls")
		l.cfg.QuestionsCmd = []string{"sh", "-c", `echo x >> "$1"; printf '{"index":{"documents":[{"path":"docs/design/active.md","questions":[]}]}}'`, "_", countFile}
		l.syncedSHA = runGit(t, f.root, "rev-parse", TrunkRef)
		l.resetPassQuestions(context.Background())
		if _, err := l.questions.Document(activeDoc); err != nil {
			t.Fatalf("warm questions: %v", err)
		}

		var result LoopResult
		stop, err := l.pass(context.Background(), &result)
		if err != nil || stop != "" {
			t.Fatalf("pass: stop=%q err=%v", stop, err)
		}
		drainOwned(t, l, &result)

		raw, err := os.ReadFile(countFile)
		if err != nil {
			t.Fatalf("read count file: %v", err)
		}
		calls := len(strings.Split(strings.TrimSpace(string(raw)), "\n"))
		if calls != 1 {
			t.Fatalf("QuestionsCmd invoked %d times, want 1 (reused saved index)", calls)
		}
	})
}

func TestReadItemJudgeMode(t *testing.T) {
	t.Run("migrated", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "state.db")
		db, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`CREATE TABLE items(item_id TEXT PRIMARY KEY, judge_mode TEXT);
			INSERT INTO items(item_id, judge_mode) VALUES ('populated', 'agent'), ('empty', ''), ('null', NULL)`); err != nil {
			db.Close()
			t.Fatal(err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}

		s, err := store.Open(context.Background(), path, false)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
			for _, tc := range []struct {
				itemID string
				want   string
			}{
				{itemID: "populated", want: "agent"},
				{itemID: "empty", want: ""},
				{itemID: "null", want: ""},
				{itemID: "missing", want: ""},
			} {
				got, err := readItemJudgeMode(r, tc.itemID)
				if err != nil {
					return err
				}
				if got != tc.want {
					t.Errorf("readItemJudgeMode(%q) = %q, want %q", tc.itemID, got, tc.want)
				}
			}

			rows, err := r.Query(`EXPLAIN QUERY PLAN `+itemJudgeModeQuery, "populated")
			if err != nil {
				return err
			}
			defer rows.Close()
			var detail string
			for rows.Next() {
				var id, parent, unused int
				if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
					return err
				}
			}
			if err := rows.Err(); err != nil {
				return err
			}
			if !strings.Contains(detail, "SEARCH items") || !strings.Contains(detail, "item_id") {
				t.Errorf("judge_mode query plan is not an indexed item_id lookup: %q", detail)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("unmigrated", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "state.db")
		db, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`CREATE TABLE items(item_id TEXT PRIMARY KEY); INSERT INTO items(item_id) VALUES ('legacy')`); err != nil {
			db.Close()
			t.Fatal(err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}

		s, err := store.Open(context.Background(), path, false)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
			for _, itemID := range []string{"legacy", "missing"} {
				got, err := readItemJudgeMode(r, itemID)
				if err != nil {
					return err
				}
				if got != "" {
					t.Errorf("readItemJudgeMode(%q) = %q, want empty legacy default", itemID, got)
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
}

func TestClaimCandidateGateIgnoresUnrelatedCorruptFence(t *testing.T) {
	f, l := passFixture(t, "item-a", "item-b")
	l.cfg.Lanes = []string{"lane-1"}
	d := stageFinishedCandidateOnLane(t, f, l, "item-a", "lane-1")
	candidate := Candidate{
		ItemID:   "item-a",
		LaneID:   "lane-1",
		RunID:    d.RunRequest.RunID,
		Worktree: l.lanePath("lane-1"),
		BaseSHA:  runGit(t, f.root, "rev-parse", TrunkRef),
		HeadSHA:  runGit(t, l.lanePath("lane-1"), "rev-parse", "HEAD"),
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET allowed_paths = '{corrupt' WHERE item_id = 'item-b'`); err != nil {
			return err
		}
		return appendEffect(tx, candidateReadyKind, candidate.RunID, candidate, l.cfg.Now())
	})

	claim, err := l.claimCandidateGate(context.Background(), candidate.ItemID, candidate.RunID, l.cfg.Now().UTC())
	if err != nil {
		t.Fatalf("claimCandidateGate decoded an unrelated fence: %v", err)
	}
	if !claim.claimed {
		t.Fatal("claimCandidateGate did not claim the candidate")
	}
}

func assertCandidateRecordedNotDone(t *testing.T, storePath, itemID string) {
	t.Helper()
	s := openFixture(t, storePath)
	defer s.Close()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		works, err := readPending(r)
		if err != nil {
			return err
		}
		w := works[itemID]
		if w == nil || w.Candidate == nil || w.Done {
			t.Fatalf("expected settled pending candidate for %s, got %+v", itemID, w)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestExecuteGateCandidateReleasesLaneOnSettleFailed(t *testing.T) {
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	l.cfg.Steps = &faultSteps{fault: "internal"}
	d := stageFinishedCandidateOnLane(t, f, l, "item-a", "lane-1")
	lane := l.lanePath("lane-1")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	head := runGit(t, lane, "rev-parse", "HEAD")
	cand := Candidate{
		ItemID:   "item-a",
		LaneID:   "lane-1",
		RunID:    d.RunRequest.RunID,
		Worktree: lane,
		BaseSHA:  base,
		HeadSHA:  head,
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffect(tx, candidateReadyKind, cand.RunID, cand, l.cfg.Now())
	})

	ctx := context.Background()
	claim, err := l.claimCandidateGate(ctx, "item-a", cand.RunID, l.cfg.Now().UTC())
	if err != nil || !claim.claimed {
		t.Fatalf("claimCandidateGate: claimed=%v err=%v", claim.claimed, err)
	}
	timing := &PassTiming{TickID: claim.tickID, AtMS: l.cfg.Now().UTC().UnixMilli()}
	comp := l.executeGateCandidate(ctx, claim.decision, claim.work, timing)
	if comp.outcome.stop != "" || comp.outcome.err != nil {
		t.Fatalf("executeGateCandidate outcome = %+v, want empty stop and nil err", comp.outcome)
	}

	fixtureRead(t, f, func(r *store.Reader) error {
		var state string
		var runID *string
		if err := r.QueryRow(`SELECT state, run_id FROM lanes WHERE lane_id = ?`, "lane-1").Scan(&state, &runID); err != nil {
			return err
		}
		if state != run.LaneStateIdle || runID != nil {
			t.Fatalf("lane-1 = (%q, %v), want idle with nil run_id", state, runID)
		}
		works, err := readPending(r)
		if err != nil {
			return err
		}
		w := works["item-a"]
		if w == nil || !w.LaneReleased || w.Examiner != nil || w.Examining {
			t.Fatalf("pending work after settle-failed = %+v, want LaneReleased=true and no examiner", w)
		}
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if faults["item-a"].Reason != ReasonSettleFailed {
			t.Fatalf("item-a fault = %+v, want %q", faults["item-a"], ReasonSettleFailed)
		}
		return nil
	})
}

func TestFinishCandidateOutcomeKeepsRetiredHeadAndReleasesExamination(t *testing.T) {
	f, l, c := heldCandidateFixture(t)
	writeForkFile(t, filepath.Join(c.Worktree, "candidate.txt"), "candidate\nretired block\n")
	runGit(t, c.Worktree, "commit", "-qam", "chore: retire landed document block")
	retired := runGit(t, c.Worktree, "rev-parse", "HEAD")
	c.WorkerHeadSHA = c.HeadSHA
	c.RetirementTreeSHA = runGit(t, c.Worktree, "rev-parse", "HEAD^{tree}")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffect(tx, candidateRetirementKind, c.RunID, c, l.cfg.Now())
	})

	ctx := context.Background()
	claim, err := l.claimCandidateGate(ctx, c.ItemID, c.RunID, l.cfg.Now().UTC())
	if err != nil || !claim.claimed {
		t.Fatalf("claimCandidateGate: claimed=%v err=%v", claim.claimed, err)
	}
	if err := l.holdItemFault(ctx, c, StopGateHarnessError, "the gate step could not start"); err != nil {
		t.Fatal(err)
	}
	retiredCand := c
	retiredCand.HeadSHA = retired
	out := l.finishCandidateOutcome(ctx, claim.work, &retiredCand, "", false, errItemFaultHeld)
	if out.stop != "" || out.err != nil {
		t.Fatalf("finishCandidateOutcome = %+v, want empty stop and nil err", out)
	}
	if err := l.releaseExamination(ctx, claim.decision); err != nil {
		t.Fatalf("releaseExamination: %v", err)
	}

	if got := laneStateOf(t, f.storePath, c.ItemID); got.Status != "kept" || got.Reason != retiredHeadKeep {
		t.Fatalf("lane state = %+v, want kept as %q", got, retiredHeadKeep)
	}
	if got := runGit(t, c.Worktree, "rev-parse", "HEAD"); got != retired {
		t.Fatalf("lane HEAD = %s, want retired commit %s", got, retired)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var state string
		var runID *string
		if err := r.QueryRow(`SELECT state, run_id FROM lanes WHERE lane_id = ?`, c.LaneID).Scan(&state, &runID); err != nil {
			return err
		}
		if state != run.LaneStateIdle || runID != nil {
			t.Fatalf("lane %s = (%q, %v), want idle with nil run_id", c.LaneID, state, runID)
		}
		works, err := readPending(r)
		if err != nil {
			return err
		}
		w := works[c.ItemID]
		if w == nil || w.Examiner != nil || w.Examining {
			t.Fatalf("pending work = %+v, want no active examination reservation", w)
		}
		return nil
	})
	before := eventCount(t, f.storePath)
	if err := l.releaseIdleHeldCandidates(ctx); err != nil {
		t.Fatalf("releaseIdleHeldCandidates: %v", err)
	}
	if got := eventCount(t, f.storePath); got != before {
		t.Fatalf("releaseIdleHeldCandidates appended %d event(s) after finishCandidateOutcome already recorded keep", got-before)
	}
}

// recordCandidateForExitedRun appends the drain.candidate record a real exit
// leaves behind; without it the planner treats an exited run as abandoned and
// frees its lane.
func recordCandidateForExitedRun(t *testing.T, f refusalLoopFixture, l *Loop, d Decision) {
	t.Helper()
	c := Candidate{
		ItemID:   d.ItemID,
		LaneID:   d.LaneID,
		RunID:    d.RunRequest.RunID,
		Worktree: l.laneTarget(d.LaneID),
		BaseSHA:  runGit(t, f.root, "rev-parse", TrunkRef),
		HeadSHA:  runGit(t, l.laneTarget(d.LaneID), "rev-parse", "HEAD"),
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffectOn(tx, "drain.candidate", "run", c.RunID, c, l.cfg.Now())
	})
}
