package drain

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	internalplanner "github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-drain/internal/runrecovery"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

type exitSteps struct {
	*workflowSteps
	commit         bool
	failNode       int
	verdicts       int
	landedHead     string
	stateFault     bool
	realState      bool
	infraNode      int
	infraUsed      bool
	blockedFailure bool
	wallNode       int
}

func (s *exitSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	s.runs = append(s.runs, req)
	target := filepath.Join(s.f.laneRoot, req.LaneID, WorktreeDir)
	if s.firstHead == "" {
		s.firstHead = runGit(s.t, target, "rev-parse", "HEAD")
	}
	code := 0
	report := "RESULT: done\n"
	if strings.HasSuffix(req.RunID, fmt.Sprintf("-n%d", s.failNode)) || (s.failNode > 2 && strings.HasSuffix(req.RunID, "-n2")) {
		code = 1
		report = "RESULT: failed\n"
		if s.blockedFailure {
			report = "RESULT: blocked\n"
			code = 0
		}
	}
	if s.commit && len(s.runs) == 1 {
		if err := os.MkdirAll(filepath.Join(target, "tools/item-a"), 0755); err != nil {
			return run.Record{}, "", err
		}
		writeForkFile(s.t, filepath.Join(target, "tools/item-a/result.txt"), "built\n")
		runGit(s.t, target, "add", ".")
		runGit(s.t, target, "commit", "-qm", "build")
	}
	if s.wallNode > 0 && strings.HasSuffix(req.RunID, fmt.Sprintf("-n%d", s.wallNode)) {
		code = 124
		report = ""
	}
	if !s.infraUsed && s.infraNode > 0 && strings.HasSuffix(req.RunID, fmt.Sprintf("-n%d", s.infraNode)) {
		code = 2
		report = "backend unavailable\n"
		s.infraUsed = true
	}
	path := filepath.Join(s.f.laneRoot, req.LaneID, "report.md")
	if err := os.WriteFile(path, []byte(report), 0644); err != nil {
		return run.Record{}, "", err
	}
	rec := run.Record{RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: req.Backend, Resumed: req.Resume, State: run.StateExited, ExitCode: countPtr(code), StartedAt: "2026-11-15T00:00:00Z", FinishedAt: "2026-11-15T00:00:00Z", ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: path}}}
	st, err := store.Open(ctx, s.f.storePath, true)
	if err != nil {
		return rec, report, err
	}
	defer st.Close()
	err = st.WriteTx(ctx, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	return rec, report, err
}
func (s *exitSteps) Verdict(_ context.Context, c Candidate, _ string) error {
	s.verdicts++
	s.landedHead = c.HeadSHA
	return nil
}
func exitFixture(t *testing.T, raw string, commit bool, fail int) (refusalLoopFixture, *Loop, *exitSteps) {
	f, l, old := workflowLoopFixture(t, "")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state='closed' WHERE item_id='item-b'`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO item_criteria(item_id,criterion_id,text,state,claim_class) VALUES('item-a','verify','node checks','', 'verification-only'),('item-a','judge','human judgment','done', 'owner-only')`)
		return err
	})
	writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/scout-then-build@v1.json"), raw)
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "exit workflow")
	steps := &exitSteps{workflowSteps: old, commit: commit, failNode: fail}
	l.cfg.Steps = steps
	return f, l, steps
}

const exitOne = `{"name":"scout-then-build","version":1,"stages":[{"id":"one","kind":"agent","seat":"build","access":"write"}],"edges":[],"exit":{"requires_nodes":["one"],"requires_candidate":"%s"}}`

func TestWorkflowExitCandidatePolicies(t *testing.T) {
	for _, policy := range []string{"commit_required", "commit_optional", "no_commit"} {
		for _, commit := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/commit=%v", policy, commit), func(t *testing.T) {
				f, l, steps := exitFixture(t, fmt.Sprintf(exitOne, policy), commit, 0)
				before := runGit(t, f.root, "rev-parse", "HEAD")
				result := &LoopResult{}
				for i := 0; i < 4; i++ {
					graphPass(t, l, result)
				}
				refused := policy == "commit_required" && !commit || policy == "no_commit" && commit
				if refused {
					fixtureWrite(t, f, func(tx *store.Tx) error {
						var reason string
						err := tx.QueryRow(`SELECT json_extract(payload,'$.step') FROM events WHERE kind=? ORDER BY seq DESC LIMIT 1`, RefusalKind).Scan(&reason)
						want := RefusalNoOp
						if commit {
							want = RefusalFence
						}
						if reason != want {
							t.Errorf("reason %q want %q", reason, want)
						}
						return err
					})
					if steps.verdicts != 0 || steps.gates != 0 {
						t.Fatalf("refused graph judged: %+v", steps)
					}
				} else {
					fixtureWrite(t, f, func(tx *store.Tx) error {
						var state string
						err := tx.QueryRow(`SELECT state FROM items WHERE item_id='item-a'`).Scan(&state)
						if state != StateLanded {
							t.Errorf("item remained %s", state)
						}
						return err
					})
					wantVerdicts := 0
					if commit {
						wantVerdicts = 1
					}
					if steps.verdicts != wantVerdicts {
						t.Fatalf("verdicts %d want %d", steps.verdicts, wantVerdicts)
					}
					if !commit {
						if steps.gates != 0 || result.Landed != 0 || steps.landedHead != "" || runGit(t, f.root, "rev-parse", "HEAD") != before {
							t.Fatalf("no-commit graph landed or gated: %+v %+v", result, steps)
						}
						assertNoCommitExit(t, f, steps, before, "done")
						fixtureWrite(t, f, func(tx *store.Tx) error {
							var n int
							err := tx.QueryRow(`SELECT COUNT(*) FROM events WHERE kind='drain.graph-completed' AND object_id=? AND json_extract(payload,'$.landed')=0 AND json_extract(payload,'$.reason')='no commit by design'`, steps.runs[0].RunID).Scan(&n)
							if n != 1 {
								t.Errorf("no-commit run record count %d", n)
							}
							return err
						})
					} else if result.Landed != 1 || steps.gates != 1 {
						t.Fatalf("landing %+v gates %d", result, steps.gates)
					}
				}
			})
		}
	}
}

const exitRepair = `{"name":"scout-then-build","version":1,"stages":[{"id":"edit","kind":"agent","seat":"build","access":"write"},{"id":"check","kind":"agent","seat":"build","access":"read_only"},{"id":"repair","kind":"agent","seat":"build","access":"write"},{"id":"check-again","kind":"agent","seat":"build","access":"read_only"}],"edges":[{"from_node":"edit","to_node":"check"},{"from_node":"check","to_node":"repair","when_outcome":"fail"},{"from_node":"repair","to_node":"check-again"}],"exit":{"requires_nodes":["check-again"],"requires_candidate":"commit_required"}}`

func TestWorkflowExitRepairAndUnhandledFailure(t *testing.T) {
	for _, fail := range []int{2, 3} {
		t.Run(fmt.Sprint(fail), func(t *testing.T) {
			f, l, steps := exitFixture(t, exitRepair, true, fail)
			result := &LoopResult{}
			for i := 0; i < 10; i++ {
				graphPass(t, l, result)
			}
			want := 4
			if fail == 3 {
				want = 3
			}
			if len(steps.runs) != want {
				t.Fatalf("runs %v", steps.runs)
			}
			for i, req := range steps.runs {
				if req.RunID != fmt.Sprintf("run-item-a-a1-n%d", i+1) {
					t.Errorf("run %d = %s", i, req.RunID)
				}
			}
			if fail == 2 {
				if result.Landed != 1 || steps.gates != 1 {
					t.Fatalf("repair not landed %+v", result)
				}
			} else {
				st, err := store.Open(context.Background(), f.storePath, false)
				if err != nil {
					t.Fatal(err)
				}
				defer st.Close()
				err = st.ReadTx(context.Background(), func(r *store.Reader) error {
					why, err := Why(r, Pass{Build: l.plannerBuild(), AvailableLanes: &l.cfg.Lanes}, l.cfg.Policy, &VantageQuestions{Root: f.root})
					if err != nil {
						return err
					}
					for _, row := range why.Rows {
						if row.ItemID == "item-a" {
							if row.Reason != "node-failed: repair" {
								t.Errorf("hold %+v", row)
							}
							return nil
						}
					}
					return fmt.Errorf("no held item")
				})
				if err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
func TestWorkflowExitSkipsUnusedRepair(t *testing.T) {
	raw := strings.Replace(exitRepair, `["check-again"]`, `["check"]`, 1)
	f, l, steps := exitFixture(t, raw, true, 0)
	result := &LoopResult{}
	for i := 0; i < 6; i++ {
		graphPass(t, l, result)
	}
	if len(steps.runs) != 2 || result.Landed != 1 {
		t.Fatalf("unused branch ran: %v %+v", steps.runs, result)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		var n int
		err := tx.QueryRow(`SELECT COUNT(*) FROM node_runs WHERE item_id='item-a' AND outcome='skipped'`).Scan(&n)
		if n != 2 {
			t.Errorf("skipped %d", n)
		}
		return err
	})
}
func TestWorkflowExitRejectsContradiction(t *testing.T) {
	t.Parallel()
	raw := strings.Replace(exitRepair, `["check-again"]`, `["check","check-again"]`, 1)
	if _, err := decodeWorkflow([]byte(raw), "scout-then-build@v1"); err == nil || !strings.Contains(err.Error(), "workflow-exit") {
		t.Fatalf("contradictory exit: %v", err)
	}
	for _, policy := range []string{"bad", ""} {
		if _, err := decodeWorkflow([]byte(fmt.Sprintf(exitOne, policy)), "scout-then-build@v1"); err == nil {
			t.Fatalf("invalid policy %q accepted", policy)
		}
	}
}

// breakerLedgerState reads an item's mechanic history from the store: whether a valid verdict
// is recorded, and its infra-invalid endings in order.
func breakerLedgerState(t *testing.T, f refusalLoopFixture, itemID string) (bool, []internalplanner.BreakerInvalid) {
	t.Helper()
	st, err := store.Open(context.Background(), f.storePath, false)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var valid bool
	var invalid []internalplanner.BreakerInvalid
	err = st.ReadTx(context.Background(), func(r *store.Reader) error {
		var err error
		if valid, err = internalplanner.ValidBreakerTriageRecorded(r, itemID); err != nil {
			return err
		}
		_, all, err := internalplanner.ReadBreakerLedger(r)
		invalid = all[itemID]
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return valid, invalid
}

// settleMechanic settles one breaker mechanic run that exited with code, carrying summary as its
// finish evidence, the way the drain does when the run ends.
func settleMechanic(t *testing.T, l *Loop, env *internalplanner.MechanicEnvironment, runID string, code int, summary string) {
	t.Helper()
	d := Decision{ItemID: "item-a", LaneID: "lane-1", Attempt: 1, BreakerTriage: true, BreakerEnvironment: env}
	rec := run.Record{RunID: runID, ItemID: "item-a", LaneID: "lane-1", State: run.StateExited, ExitCode: countPtr(code)}
	if summary != "" {
		rec.StatedEnding = &run.StatedEnding{Cause: "pass", Source: run.MechanicFinishSource, Evidence: summary}
	}
	if out := l.settleBreakerTriage(context.Background(), d, rec, time.Unix(1, 0).UTC()); out.err != nil {
		t.Fatalf("settle %s: %v", runID, out.err)
	}
}

// breakerNextState is the run-recovery route the planner takes at a breaker hold, given the
// mechanic environment now in force and the item's infra-invalid endings.
func breakerNextState(t *testing.T, completed int, cur internalplanner.MechanicEnvironment, invalid []internalplanner.BreakerInvalid) runrecovery.State {
	t.Helper()
	denied := len(invalid) > 0 && !internalplanner.MechanicRearmAllowed(cur, invalid)
	res, err := runrecovery.Step(context.Background(), runrecovery.StateRetryBreakerHeld, runrecovery.EventTriageBreaker,
		runrecovery.TriageBreakerInput{CompletedTriages: completed, MechanicAvailable: true, RearmDenied: denied}, runrecovery.DefaultHandlers{})
	if err != nil {
		t.Fatal(err)
	}
	return res.To
}

func mechanicEnv(digest string) *internalplanner.MechanicEnvironment {
	return &internalplanner.MechanicEnvironment{Digest: digest, Backend: "claude", PolicyHash: "policy-1"}
}

// TestBreakerMechanicInfraInvalidEndingDoesNotSpendAllowance covers D-MC12: a mechanic run that
// exits 2 with no verdict holds for the whale while its environment is unchanged, re-arms once the
// environment changes, and then records the valid verdict that spends the allowance for good.
func TestBreakerMechanicInfraInvalidEndingDoesNotSpendAllowance(t *testing.T) {
	f, l, _ := workflowLoopFixture(t, "")
	const verdict = `{"verdict":"escalate_whale","diagnosis":"the tree needs a whale"}`

	settleMechanic(t, l, mechanicEnv("build-1"), "run-mechanic-a", 2, "")
	valid, invalid := breakerLedgerState(t, f, "item-a")
	if valid || len(invalid) != 1 {
		t.Fatalf("after exit 2: valid=%v invalid=%+v; want no valid verdict and one infra-invalid ending", valid, invalid)
	}
	if got := breakerNextState(t, 0, *mechanicEnv("build-1"), invalid); got != runrecovery.StateEscalateWhale {
		t.Fatalf("unchanged environment re-armed the mechanic: %s", got)
	}

	// A repeated settlement of the same run records nothing new.
	settleMechanic(t, l, mechanicEnv("build-1"), "run-mechanic-a", 2, "")
	if _, invalid = breakerLedgerState(t, f, "item-a"); len(invalid) != 1 {
		t.Fatalf("repeated settlement recorded %d endings, want 1", len(invalid))
	}

	if got := breakerNextState(t, 0, *mechanicEnv("build-2"), invalid); got != runrecovery.StateMechanicTriaging {
		t.Fatalf("changed environment did not re-arm the mechanic: %s", got)
	}
	settleMechanic(t, l, mechanicEnv("build-2"), "run-mechanic-b", 0, verdict)
	valid, invalid = breakerLedgerState(t, f, "item-a")
	if !valid || len(invalid) != 1 {
		t.Fatalf("after valid verdict: valid=%v invalid=%d; want the verdict recorded and no new infra-invalid ending", valid, len(invalid))
	}
	if got := breakerNextState(t, 1, *mechanicEnv("build-3"), invalid); got != runrecovery.StateEscalateWhale {
		t.Fatalf("spent allowance was re-armed after a valid verdict: %s", got)
	}
}

func TestBreakerMechanicSettlementHonorsValidEndingAfterExitOne(t *testing.T) {
	const verdict = `{"verdict":"escalate_whale","diagnosis":"the tree needs a whale"}`
	for _, tc := range []struct {
		name    string
		code    int
		summary string
		valid   bool
	}{
		{"valid exit one", 1, verdict, true},
		{"missing exit one", 1, "", false},
		{"invalid exit one", 1, `{"verdict":"unknown"}`, false},
		{"refused by check with valid ending", 2, verdict, false},
		{"other exit with valid ending", 3, verdict, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, l, _ := workflowLoopFixture(t, "")
			settleMechanic(t, l, mechanicEnv("build-1"), "run-mechanic", tc.code, tc.summary)
			valid, invalid := breakerLedgerState(t, f, "item-a")
			if valid != tc.valid || (valid && len(invalid) != 0) || (!valid && len(invalid) != 1) {
				t.Fatalf("valid=%v invalid=%+v; want valid=%v and an invalid entry only if not valid", valid, invalid, tc.valid)
			}
		})
	}
}

// TestBreakerMechanicStopsRearmingAfterThreeInfraInvalidEndings covers the limit of D-MC12: after
// three endings without a verdict the mechanic is never re-armed, even under a new environment.
func TestBreakerMechanicStopsRearmingAfterThreeInfraInvalidEndings(t *testing.T) {
	f, l, _ := workflowLoopFixture(t, "")
	for i, digest := range []string{"build-1", "build-2", "build-3"} {
		settleMechanic(t, l, mechanicEnv(digest), "run-mechanic-"+digest, 2, "")
		if _, invalid := breakerLedgerState(t, f, "item-a"); len(invalid) != i+1 {
			t.Fatalf("after %d endings: recorded %d", i+1, len(invalid))
		}
	}
	_, invalid := breakerLedgerState(t, f, "item-a")
	if got := breakerNextState(t, 0, *mechanicEnv("build-4"), invalid); got != runrecovery.StateEscalateWhale {
		t.Fatalf("re-armed after three infra-invalid endings: %s", got)
	}
}

// TestBreakerMechanicLegacyNoVerdictIsInfraInvalid reads an older drain's spent no-verdict
// triage: it is an infra-invalid ending with no recorded environment, so it does not block a
// valid verdict from being recorded.
func TestBreakerMechanicLegacyNoVerdictIsInfraInvalid(t *testing.T) {
	f, l, _ := workflowLoopFixture(t, "")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffectOn(tx, internalplanner.BreakerTriageKind, "item", "item-a", internalplanner.BreakerTriage{
			RunID: "run-legacy", Attempt: 1, Disposition: runrecovery.StateEscalateWhale,
			Diagnosis: "mechanic ended without a valid verdict (killed)"}, time.Unix(1, 0).UTC())
	})
	valid, invalid := breakerLedgerState(t, f, "item-a")
	if valid || len(invalid) != 1 || invalid[0].Environment != (internalplanner.MechanicEnvironment{}) {
		t.Fatalf("legacy ending: valid=%v invalid=%+v", valid, invalid)
	}
	settleMechanic(t, l, mechanicEnv("build-1"), "run-mechanic-c", 0, `{"verdict":"escalate_whale","diagnosis":"needs a whale"}`)
	if valid, _ = breakerLedgerState(t, f, "item-a"); !valid {
		t.Fatal("a legacy no-verdict event blocked the valid verdict")
	}
}
