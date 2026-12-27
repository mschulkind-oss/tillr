package drain_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// conflictAdapter is the model's first attempt in these cases: it changes the one file the
// trunk move also changes, so the squash onto the moved trunk conflicts. Include a nanosecond
// timestamp in the commit message so two attempts running within the same Unix second on the
// same base commit still produce distinct commit SHAs rather than colliding with the
// previously gated head.
const conflictAdapter = counting + `echo candidate > base.txt
git add base.txt
git -c user.name=stub -c user.email=stub@example.invalid commit -q -m "candidate $(date +%s%N)"
printf 'RESULT: done\n'
`

// landingEnvelope writes the land.landing record the land face prints. The conflict case
// names the CONFLICT line git produced; the landed case is the positive control.
func landingEnvelope(t *testing.T, result string, conflicts []string) string {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"landing_id":     "landing-1",
		"item_id":        "item_041",
		"run_id":         "run-1",
		"result":         result,
		"reason":         "",
		"conflict_paths": conflicts,
		"lock_observation": map[string]any{
			"run_id": "__RUN_ID__",
			"events": []map[string]any{{"kind": "acquired", "at_ns": 1}, {"kind": "released", "at_ns": 2}},
		},
	})
	if err != nil {
		t.Fatalf("encoding the landing payload failed: %v", err)
	}
	raw, err := record.Encode(record.Envelope{
		RecordVersion: record.SupportedVersion,
		Kind:          "land.landing",
		ID:            "landing-1",
		Producer:      record.Producer{System: record.System, Utility: "land", Version: "0.1.0"},
		CreatedAt:     time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC),
		Payload:       payload,
	})
	if err != nil {
		t.Fatalf("encoding the landing record failed: %v", err)
	}
	return string(raw)
}

// conflictLandScript writes a land program that moves the trunk once and answers the first
// call with a conflict; the second call answers whatever the case asks. The trunk move is
// what makes the next squash a conflict, and the marker file keeps the move to one commit.
func conflictLandScript(t *testing.T, root, first, second string, secondCode int) string {
	t.Helper()
	return conflictLandScriptWithTrunkMove(t, root, first, second, secondCode, true)
}

func conflictLandScriptWithTrunkMove(t *testing.T, root, first, second string, secondCode int, moveTrunk bool) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "land")
	script := fmt.Sprintf(`#!/bin/sh
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE
run_id='run-1'
prev=''
for arg in "$@"; do
  if [ "$prev" = --run-id ] || [ "$prev" = --run ]; then run_id=$arg; fi
  prev=$arg
done
if %[5]t && [ ! -f %[1]q/land-once ]; then
  touch %[1]q/land-once
  echo trunk > %[1]q/base.txt
  git -C %[1]q add base.txt
  git -C %[1]q commit -q -m "trunk move"
  printf '%%s\n' '%[2]s' | sed "s/__RUN_ID__/$run_id/g"
  exit 1
fi
printf '%%s\n' '%[3]s' | sed "s/__RUN_ID__/$run_id/g"
exit %[4]d
`, root, first, second, secondCode, moveTrunk)
	if err := writeForkSafe(path, []byte(script), 0o755); err != nil {
		t.Fatalf("writing the land stub failed: %v", err)
	}
	return path
}

// recordingStager is the pass stager plus the specs it was handed: a conflict-fix run's
// brief is the thing under test, and this is where the brief's inputs are visible without a
// model reading the rendered file.
type recordingStager struct {
	passStager
	specs []drain.StageSpec
	// stop, when set with limit, is called once more than limit runs have been staged. It is a
	// count, not a duration: a loop that keeps dispatching the same run (the 2026-11-17
	// design-run loop that ran 59 minutes to the suite timeout) is ended by what it did, so a
	// test fails with the specs it staged instead of hanging until the suite's own timeout.
	limit int
	stop  context.CancelFunc
}

func (s *recordingStager) Stage(ctx context.Context, spec drain.StageSpec) error {
	s.specs = append(s.specs, spec)
	if s.stop != nil && len(s.specs) > s.limit {
		s.stop()
	}
	return s.passStager.Stage(ctx, spec)
}

// TestASquashConflictStagesOneConflictFixRunWithTheMarkersInItsBrief is the first-conflict
// half of the rule: a moved trunk's conflict is answered by exactly one more run, its brief
// carries the paths and the three-way markers, and that run is gated and landed like any
// other change.
//
// Negative control: delete the LandSquashConflict branch in Verify and this case sees one
// run,  no landing — the same assertions fail.
func TestASquashConflictStagesOneConflictFixRunWithTheMarkersInItsBrief(t *testing.T) {
	f := newLoopFixture(t, stub(t, "adapter", conflictAdapter))
	fixtureAt(t, f.store, itemRecord("item_041", "in-queue"))
	conflict := landingEnvelope(t, "squash-conflict", []string{"CONFLICT (content): Merge conflict in base.txt"})
	landed := landingEnvelope(t, "landed", nil)
	land := conflictLandScript(t, f.root, conflict, landed, 0)
	stage := &recordingStager{passStager: passStager{root: f.root, laneRoot: f.laneRoot, fence: []string{"base.txt"}}}
	loop := f.newLoopWith(t, 1, f.steps(t, always(t, "gate", 0), land, always(t, "verdict", 0)), stage, os.Stderr)

	result, err := loop.Run(context.Background())
	if err != nil {
		t.Fatalf("the loop failed: %v", err)
	}
	if result.Landed != 1 {
		t.Fatalf("the loop landed %d returned conflict run(s), want 1: %s", result.Landed, result.Detail)
	}
	if len(stage.specs) != 2 {
		t.Fatalf("staging saw %d dispatch(es), want the original and one returned run: %+v", len(stage.specs), stage.specs)
	}
	returned := stage.specs[1]
	if returned.Returned == nil || returned.Returned.Cause != drain.RefusalConflict {
		t.Fatalf("the returned run's brief does not carry the conflict: %+v", returned.Returned)
	}
	if !strings.Contains(returned.Returned.Detail, "base.txt") {
		t.Fatalf("the returned brief's detail is %q, want base.txt", returned.Returned.Detail)
	}
	refusals := refusalsOf(t, eventsOf(t, f.store))
	if len(refusals) != 1 || refusals[0].step != drain.RefusalConflict {
		t.Fatalf("the conflict recorded %+v, want one %q refusal", refusals, drain.RefusalConflict)
	}
	if len(refusals[0].conflictPaths) != 1 || !strings.Contains(refusals[0].conflictPaths[0], "base.txt") {
		t.Fatalf("the conflict refusal's paths are %v, want the CONFLICT line", refusals[0].conflictPaths)
	}
	if got := itemStateOf(t, f.store, "item_041"); got != "landed" {
		t.Fatalf("the item is %q after the fix landed, want landed", got)
	}
}

// TestARepeatedSquashConflictGoesToItsMoverInsteadOfAnotherRun verifies D-JL12
// both before the breaker limit and when a distinct first conflict spends one more attempt.
func TestARepeatedSquashConflictGoesToItsMoverInsteadOfAnotherRun(t *testing.T) {
	for _, tc := range []struct {
		name      string
		moveTrunk bool
		attempts  int
		trip      string
	}{
		{"same-tip-conflict-parks-below-limit", false, 3, ""},
		{"moved-tip-first-conflict-reaches-limit", true, 4, "attempts"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const id = "item-041"
			f := newLoopFixture(t, stub(t, "adapter", conflictAdapter))
			if f.policy.Seats == nil {
				f.policy.Seats = map[string]string{}
			}
			f.policy.Seats["design"] = "fixture"
			if tc.trip != "" {
				// Observe the conflict and the breaker hold, not the admitted investigation's work.
				f.policy.SeatCaps = map[string]int{"design": 0}
			}
			fixtureAt(t, f.store, itemRecord(id, "in-queue"))
			if err := os.MkdirAll(filepath.Join(f.root, "docs"), 0o755); err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(f.root, "docs", "work.md"), "# Work\n\n## work\n\n<!-- tillr: item id=\""+id+"\" paths=\"base.txt\" -->\n- **c1:** Update base.txt.\n")
			git(t, f.root, "add", "docs/work.md")
			git(t, f.root, "commit", "-qm", "add work block")
			db, err := store.Open(context.Background(), f.store, true)
			if err != nil {
				t.Fatal(err)
			}
			if err := db.WriteTx(context.Background(), func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE items SET body_ref='docs/work.md#work' WHERE item_id=?`, id)
				return err
			}); err != nil {
				db.Close()
				t.Fatal(err)
			}
			db.Close()
			conflict := landingEnvelope(t, "squash-conflict", []string{"CONFLICT (content): Merge conflict in base.txt"})
			land := conflictLandScriptWithTrunkMove(t, f.root, conflict, conflict, 1, tc.moveTrunk)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			stage := &recordingStager{passStager: passStager{root: f.root, laneRoot: f.laneRoot, fence: []string{"base.txt"}}, limit: 6, stop: cancel}
			budget := &conflictBudgetStager{Stager: stage, storePath: f.store}
			steps := f.steps(t, always(t, "gate", 0), land, always(t, "verdict", 0))
			loop := f.newLoopWith(t, 1, steps, budget, os.Stderr)

			result, err := loop.Run(ctx)
			if err != nil {
				t.Fatalf("the loop failed: %v (staged %d)", err, len(stage.specs))
			}
			if result.Landed != 0 || result.Dispatched != tc.attempts || len(stage.specs) != tc.attempts {
				t.Fatalf("landed %d, dispatched %d, staged %d; want no landing and %d runs: %s", result.Landed, result.Dispatched, len(stage.specs), tc.attempts, result.Detail)
			}
			refusals := refusalsOf(t, eventsOf(t, f.store))
			if len(refusals) != tc.attempts {
				t.Fatalf("refusals %+v, want one conflict per run", refusals)
			}
			for i, r := range refusals {
				if r.step != drain.RefusalConflict || r.runID != stage.specs[i].RunID {
					t.Fatalf("refusal %+v, want conflict for %s", r, stage.specs[i].RunID)
				}
			}
			returned := stage.specs[tc.attempts-2]
			if returned.Returned == nil || returned.Returned.Cause != drain.RefusalConflict || !strings.Contains(returned.Returned.Detail, "base.txt") {
				t.Fatalf("the returned run's brief does not carry the conflict: %+v", returned.Returned)
			}
			restarted := stage.specs[tc.attempts-1]
			if restarted.Conflict != nil || strings.HasSuffix(restarted.RunID, "-cfix") || restarted.Returned == nil || !restarted.Returned.Restart || restarted.Returned.RunID != returned.RunID {
				t.Fatalf("the fresh restart was not staged from the repeated conflict: %+v", restarted)
			}
			want := []conflictCharge{{0, 0, drain.ReasonReady}}
			for i := 1; i < tc.attempts; i++ {
				want = append(want, conflictCharge{i, i, drain.ReasonReturned})
			}
			budget.requireCharges(t, want)
			if tc.trip == "" {
				requireLandingConflictHold(t, f, steps.Now(), result, id, restarted.RunID, tc.attempts, tc.trip, budget.reset, drain.ReasonSettleFailed)
			} else {
				requireLandingConflictHold(t, f, steps.Now(), result, id, restarted.RunID, tc.attempts, tc.trip, budget.reset)
			}
		})
	}
}

// conflictBudgetStager reads the breaker and the persisted planner dispatch in the
// same snapshot, before this run can contribute to the next decision.
type conflictBudgetStager struct {
	drain.Stager
	storePath string
	charges   []conflictCharge
	reset     runhistory.CircuitBreakerReset
	readErr   error
}

type conflictCharge struct {
	total, failed int
	reason        string
}

func (s *conflictBudgetStager) Stage(ctx context.Context, spec drain.StageSpec) error {
	if s.readErr == nil {
		s.readErr = s.observeDispatch(ctx, spec)
	}
	return s.Stager.Stage(ctx, spec)
}

func (s *conflictBudgetStager) observeDispatch(ctx context.Context, spec drain.StageSpec) error {
	db, err := store.OpenRead(ctx, s.storePath)
	if err != nil {
		return err
	}
	defer db.Close()
	return db.ReadTx(ctx, func(r *store.Reader) error {
		states, err := runhistory.ReadCircuitBreakerStatesForItems(r, []string{spec.ItemID})
		if err != nil {
			return err
		}
		cb := states[spec.ItemID]
		if cb.ItemID != "" && len(s.charges) == 0 {
			s.reset = cb.Reset
		}
		if cb.Tripped || cb.Reset.SupersededRunID != "" || cb.Reset != s.reset {
			return fmt.Errorf("%s dispatched with a tripped breaker or an unexpected reset: %+v (initial reset %+v)", spec.RunID, cb, s.reset)
		}
		charge := conflictCharge{total: cb.TotalAttempts, failed: cb.FailedAttempts}
		if err := r.QueryRow(`SELECT reason FROM dispatches WHERE item_id=? AND run_id=? AND action='dispatch' ORDER BY rowid DESC LIMIT 1`, spec.ItemID, spec.RunID).Scan(&charge.reason); err != nil {
			return fmt.Errorf("planner dispatch for %s: %w", spec.RunID, err)
		}
		s.charges = append(s.charges, charge)
		return nil
	})
}

func (s *conflictBudgetStager) requireCharges(t *testing.T, want []conflictCharge) {
	t.Helper()
	if s.readErr != nil {
		t.Fatal(s.readErr)
	}
	if len(s.charges) != len(want) {
		t.Fatalf("breaker at dispatches = %+v, want %+v", s.charges, want)
	}
	for i, got := range s.charges {
		if got != want[i] {
			t.Errorf("dispatch %d: breaker and planner reason = %+v, want %+v", i+1, got, want[i])
		}
	}
}

func requireLandingConflictHold(t *testing.T, f loopFixture, now time.Time, result drain.LoopResult, id, lastRun string, attempts int, trippedBy string, reset runhistory.CircuitBreakerReset, plannerReasons ...string) {
	t.Helper()
	ctx := context.Background()
	db, err := store.OpenRead(ctx, f.store)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.ReadTx(ctx, func(r *store.Reader) error {
		states, err := runhistory.ReadCircuitBreakerStatesForItems(r, []string{id})
		if err != nil {
			return err
		}
		cb := states[id]
		if cb.ItemID != id || cb.TotalAttempts != attempts || cb.FailedAttempts != attempts || cb.Tripped != (trippedBy != "") || cb.TrippedBy != trippedBy || cb.Reset != reset {
			return fmt.Errorf("final breaker = %+v, want %d charged conflicts, trip %q and reset %+v", cb, attempts, trippedBy, reset)
		}
		conflicts, err := item.ReadConflictsForItems(r, []string{id})
		if err != nil {
			return err
		}
		c := conflicts[id]
		if c.Status != "raised" || c.WaitingOn != "design" || c.Mover != "" || c.RunID != lastRun {
			return fmt.Errorf("final conflict = %+v, want raised/design on %s", c, lastRun)
		}
		want := drain.ReasonConflictDesign
		if trippedBy != "" {
			want = cb.Reason()
		}
		if len(plannerReasons) > 0 {
			want = plannerReasons[0]
		}
		if !strings.Contains(result.Detail, fmt.Sprintf("%s (%s)", id, want)) {
			return fmt.Errorf("live loop stop = %q, want %s", result.Detail, want)
		}
		lanes := []string{"lane-1"}
		ans, err := drain.WhyForItem(r, drain.Pass{Root: f.root, StorePath: f.store, Now: now.Format(time.RFC3339), AvailableLanes: &lanes}, f.policy, nil, id)
		if err != nil {
			return err
		}
		for _, row := range ans.Rows {
			if row.ItemID != id {
				continue
			}
			d := row.Decision
			if d.Action != drain.ActionHold || d.Reason != want || d.RunRequest != nil || d.ConflictID != c.ConflictID || d.BlockConflict == nil || d.BlockConflict.Status != c.Status || d.BlockConflict.WaitingOn != c.WaitingOn || d.BlockConflict.Mover != c.Mover {
				return fmt.Errorf("planner decision = %+v; want hold %q with persisted mover and conflict", d, want)
			}
			if trippedBy != "" && d.SupersedesRunID != lastRun {
				return fmt.Errorf("breaker hold supersedes %s, want %s", d.SupersedesRunID, lastRun)
			}
			return nil
		}
		return fmt.Errorf("%s missing from Why", id)
	}); err != nil {
		t.Fatal(err)
	}
}

// sessionConflictStager supplies the durable session and base that the real stager
// writes, while retaining recordingStager's observable conflict specification.
type sessionConflictStager struct {
	recordingStager
	root string
}

func (s *sessionConflictStager) Stage(ctx context.Context, spec drain.StageSpec) error {
	if err := s.recordingStager.Stage(ctx, spec); err != nil {
		return err
	}
	dir := filepath.Join(s.laneRoot, spec.LaneID)
	if !spec.Continue && spec.BaseSHA != "" {
		worktree := filepath.Join(dir, "worktree")
		if _, err := os.Stat(worktree); err == nil {
			cmd := exec.CommandContext(ctx, "git", "-C", worktree, "reset", "--hard", spec.BaseSHA)
			if out, err := cmd.CombinedOutput(); err != nil {
				return fmt.Errorf("reset worktree to %s: %w: %s", spec.BaseSHA, err, out)
			}
		}
	}
	if err := os.WriteFile(filepath.Join(dir, drain.BriefFile), []byte("fixture brief\n"), 0644); err != nil {
		return err
	}
	if !spec.Continue {
		if err := os.WriteFile(filepath.Join(dir, drain.SessionIDFile), []byte("11111111-1111-4111-8111-111111111111\n"), 0644); err != nil {
			return err
		}
	}
	if err := os.WriteFile(filepath.Join(dir, drain.BaseSHAFile), []byte(spec.BaseSHA+"\n"), 0644); err != nil {
		return err
	}
	runDir := drain.RunDir(s.root, spec.RunID)
	if err := os.MkdirAll(runDir, 0755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(runDir, drain.SessionIDFile), []byte("11111111-1111-4111-8111-111111111111\n"), 0644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(runDir, drain.BaseSHAFile), []byte(spec.BaseSHA+"\n"), 0644)
}

// The worker's change here conflicts with the trunk move on the same line, so it cannot be
// replayed onto the tip. The fix run is then staged fresh on the tip, never resumed on the
// worker's old base: its commit is fenced and landed against the trunk it was made on.
func TestSquashConflictRestagesOnTheTrunkTipWhenTheReplayConflicts(t *testing.T) {
	adapter := stub(t, "adapter", `echo candidate > base.txt
git add base.txt
git -c user.name=stub -c user.email=stub@example.invalid commit -qm candidate
printf 'RESULT: done\n'`)
	f := newLoopFixture(t, adapter)
	fixtureAt(t, f.store, itemRecord("item_041", "in-queue"))
	conflict := landingEnvelope(t, "squash-conflict", []string{"CONFLICT (content): Merge conflict in base.txt"})
	land := conflictLandScript(t, f.root, conflict, landingEnvelope(t, "landed", nil), 0)
	stage := &sessionConflictStager{root: f.root, recordingStager: recordingStager{passStager: passStager{root: f.root, laneRoot: f.laneRoot, fence: []string{"base.txt"}}}}
	loop := f.newLoopWith(t, 1, f.steps(t, always(t, "gate", 0), land, always(t, "verdict", 0)), stage, os.Stderr)
	result, err := loop.Run(context.Background())
	if err != nil || result.Landed != 1 {
		t.Fatalf("loop: %+v %v", result, err)
	}
	tip := strings.TrimSpace(git(t, f.root, "rev-parse", "main"))
	if len(stage.specs) != 2 || stage.specs[1].Continue || stage.specs[1].BaseSHA != tip || stage.specs[1].BaseSHA == stage.specs[0].BaseSHA || stage.specs[1].Returned == nil || stage.specs[1].Returned.Cause != drain.RefusalConflict {
		t.Fatalf("fix was not staged fresh on the trunk tip %s with conflict return: %+v", tip, stage.specs)
	}
	var found bool
	for _, e := range eventsOf(t, f.store) {
		if e.Kind != "drain.started" {
			continue
		}
		var payload struct {
			Decision struct {
				WorkerSessionReason string `json:"worker_session_reason"`
			} `json:"decision"`
		}
		if err := json.Unmarshal(e.Payload, &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Decision.WorkerSessionReason == "resumed-worker" {
			found = true
		}
	}
	if !found {
		t.Fatal("fix dispatch did not record resumed-worker")
	}
}

// contains is a small membership check so the case reads as the assertion it is.
func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
