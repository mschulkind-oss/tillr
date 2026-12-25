package drain

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/heavyrun"
	"github.com/mschulkind-oss/tillr-drain/redcap"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Red-trunk independence end to end: a known red check (suite-a, reads pkg/)
// with an open fixer-main-* must not hint, stall, or re-gate an ordinary
// candidate whose changed paths are disjoint from the red check's reads. A
// scope-overlapping candidate keeps its scoped hints (D-TG8).
func redTrunkIndependenceFixture(t *testing.T) (refusalLoopFixture, *Loop, *ProcessSteps, Candidate) {
	t.Helper()
	f, l, s, c := ordinaryHintFixture(t)
	ordinaryHintWatermark(t, f.root, "red", "")
	ordinaryHintFixer(t, f, l, "fixer-main-red", runGit(t, f.root, "rev-parse", TrunkRef))
	return f, l, s, c
}

// commitCandidateAt replaces the candidate's commit with one touching only path.
func commitCandidateAt(t *testing.T, c Candidate, path string) Candidate {
	t.Helper()
	base := c.BaseSHA
	runGit(t, c.Worktree, "reset", "-q", "--hard", base)
	if err := os.MkdirAll(filepath.Dir(filepath.Join(c.Worktree, path)), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(c.Worktree, path), "changed\n")
	runGit(t, c.Worktree, "add", path)
	runGit(t, c.Worktree, "commit", "-qm", "change "+path)
	c.HeadSHA = runGit(t, c.Worktree, "rev-parse", "HEAD")
	return c
}

func TestRedTrunkIndependenceDisjointCandidateGetsNoHints(t *testing.T) {
	f, l, s, c := redTrunkIndependenceFixture(t)
	c = commitCandidateAt(t, c, "docs/unrelated.md")
	gateDir := t.TempDir()
	if env := s.ordinaryGateHintEnv(context.Background(), f.root, gateDir, c); len(env) != 0 {
		t.Fatalf("disjoint candidate received hints %v; want none", env)
	}
	if _, err := os.Stat(filepath.Join(gateDir, gateHintsFile)); !os.IsNotExist(err) {
		t.Fatalf("disjoint candidate wrote a hints marker: %v", err)
	}
	// Nothing hinted means no hinted verdict can demand a duplicate full gate.
	writeVerdictRecord(t, filepath.Join(RunDir(f.root, c.RunID), GateVerdictRecord), map[string]any{"result": "fail", "checks": []map[string]any{
		{"check_id": "suite-a", "result": "fail"},
	}})
	if err := l.checkHintedGateVerdict(context.Background(), c); err != nil {
		t.Fatalf("disjoint candidate forced a duplicate full gate: %v", err)
	}
}

func TestRedTrunkIndependenceOverlappingCandidateKeepsScopedHints(t *testing.T) {
	f, _, s, c := redTrunkIndependenceFixture(t)
	gateDir := t.TempDir()
	env := s.ordinaryGateHintEnv(context.Background(), f.root, gateDir, c)
	if len(env) == 0 {
		t.Fatal("overlapping candidate lost its scoped red-check hints")
	}
	if _, err := os.Stat(filepath.Join(gateDir, gateHintsFile)); err != nil {
		t.Fatalf("overlapping candidate wrote no hints marker: %v", err)
	}
}

func TestRedTrunkIndependenceCandidateLanding(t *testing.T) {
	tools := buildRecoveryLandingTools(t)
	for _, scenario := range []string{"red", "missing-proof", "saved-red-cap", "inherited", "saved-hinted", "candidate-regression", "foreign-tree", "conflict"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := context.Background()
			p := newPendingTerminalFixture(t, true, "")
			f := p.f
			l := p.recoveryLandingLoop(t, tools)
			steps := l.cfg.Steps.(*recoveryLandingSteps).ProcessSteps
			l.cfg.Steps = steps
			lane := l.lanePath("lane-1")
			tree := runGit(t, lane, "rev-parse", p.head+"^{tree}")
			bound := tree
			if scenario == "foreign-tree" {
				bound = runGit(t, lane, "rev-parse", p.base+"^{tree}")
			}
			ordinaryHintFixer(t, f, l, "fixer-main-red", p.base)
			inherited := scenario == "inherited" || scenario == "saved-hinted"
			if inherited || scenario == "saved-red-cap" {
				checks := filepath.Join(f.root, "tools/gate/checks")
				if err := os.MkdirAll(checks, 0o755); err != nil {
					t.Fatal(err)
				}
				writeForkFile(t, filepath.Join(checks, "suite-a.json"), `{"id":"suite-a","scope":"tree","tier":"heavy","reads":["pkg/"]}`)
			}
			if scenario != "missing-proof" {
				ordinaryHintWatermark(t, f.root, "red", "")
			}
			runDir := RunDir(f.root, p.runID)
			if err := os.MkdirAll(runDir, 0o755); err != nil {
				t.Fatal(err)
			}
			plan := gateRecordBytes(t, "gate.plan", "ordinary", map[string]any{
				"plan_id": "ordinary", "base_sha": p.base, "tree_sha": bound, "registry_digest": "digest-ordinary",
				"checks": []map[string]any{{"check_id": "suite-a", "reads": []string{"pkg/"}}, {"check_id": "ordinary", "reads": []string{"base.txt"}}},
			})
			check, result, code := "ordinary", "pass", "0"
			if scenario == "candidate-regression" || inherited {
				result, code = "fail", "1"
			}
			rows := []map[string]string{{"check_id": check, "result": result}}
			if inherited {
				rows = []map[string]string{{"check_id": "ordinary", "result": "pass"}, {"check_id": "suite-a", "result": "fail"}}
			}
			verdict := gateRecordBytes(t, "gate.verdict", "verdict-ordinary", map[string]any{
				"verdict_id": "verdict-ordinary", "plan_id": "ordinary", "registry_digest": "digest-ordinary",
				"base_sha": p.base, "tree_sha": bound, "result": result,
				"checks": rows,
			})
			log := filepath.Join(t.TempDir(), "gate-log")
			steps.GateProgram = executable(t, `set -eu
[ "$(cat base.txt)" = candidate ]
[ -z "${TILLR_GATE_FAIL_FAST:-}" ]
printf 'ordinary\n' >> '`+log+`'
cp '`+gateRecordSource(t, GatePlanRecord, plan)+`' '`+filepath.Join(runDir, GatePlanRecord)+`'
cp '`+gateRecordSource(t, GateVerdictRecord, verdict)+`' '`+filepath.Join(runDir, GateVerdictRecord)+`'
exit `+code)
			steps.ReplayProgram = executable(t, `test "$(cat base.txt)" != candidate`)
			if inherited {
				steps.ReplayProgram = executable(t, `printf 'suite-a is red on base\n'; exit 1`)
			}
			if scenario == "saved-red-cap" || scenario == "saved-hinted" {
				c := Candidate{ItemID: "item-a", RunID: p.runID, LaneID: "lane-1", Worktree: lane,
					BaseSHA: p.base, HeadSHA: p.head, ObservedTrunk: p.base}
				if scenario == "saved-hinted" {
					fullProgram := steps.GateProgram
					hinted := gateRecordBytes(t, "gate.verdict", "verdict-ordinary", map[string]any{
						"verdict_id": "verdict-ordinary", "plan_id": "ordinary", "registry_digest": "digest-ordinary",
						"base_sha": p.base, "tree_sha": tree, "result": "fail",
						"checks": []map[string]string{{"check_id": "suite-a", "result": "fail"}},
					})
					steps.GateProgram = executable(t, `set -eu
cp '`+gateRecordSource(t, GatePlanRecord, plan)+`' '`+filepath.Join(runDir, GatePlanRecord)+`'
cp '`+gateRecordSource(t, GateVerdictRecord, hinted)+`' '`+filepath.Join(runDir, GateVerdictRecord)+`'
exit 1`)
					if out, err := steps.Gate(ctx, c); err != nil || out.Outcome != GateFailed {
						t.Fatalf("gate before restart: %+v / %v", out, err)
					}
					// Persist the marker left by a prior hint configuration. The
					// current check scope is disjoint, but the saved result is partial.
					if err := writeJSONAtomic(filepath.Join(runDir, gateHintsFile), []string{"suite-a"}); err != nil {
						t.Fatal(err)
					}
					steps.GateProgram = fullProgram
				} else {
					if out, err := steps.Gate(ctx, c); err != nil || out.Outcome != GatePassed {
						t.Fatalf("gate before hold: %+v / %v", out, err)
					}
					// Replay a legacy saved cap with red_cap still enabled. The
					// live check reads pkg/, not the candidate's base.txt.
					writeForkFile(t, filepath.Join(f.root, "config/tillr/gate-policy.json"), `{"red_cap":{"enabled":true,"landings":1,"minutes":1}}`)
					if err := l.holdRedCap(ctx, c, &redcap.Hold{OverlappingChecks: []string{"suite-a"}, OverlappingPaths: []string{"base.txt"}}); !errors.Is(err, errRedCapHeld) {
						t.Fatalf("save red cap: %v", err)
					}
				}
				l = p.replacement(t, steps)
			}
			if scenario == "conflict" {
				c := Candidate{ItemID: "item-a", RunID: p.runID, LaneID: "lane-1", Worktree: lane,
					BaseSHA: p.base, HeadSHA: p.head, ObservedTrunk: p.base}
				if out, err := steps.Gate(ctx, c); err != nil || out.Outcome != GatePassed {
					t.Fatalf("gate before concurrent conflicting landing: %+v / %v", out, err)
				}
				tip := commitTrunkFile(t, f, "base.txt", "concurrent conflicting edit\n", "conflicting landing")
				out, err := steps.Land(ctx, c)
				if err != nil || out.Result != LandSquashConflict || !strings.Contains(strings.Join(out.ConflictPaths, " "), "base.txt") || runGit(t, f.root, "rev-parse", TrunkRef) != tip {
					t.Fatalf("conflict did not fail closed: %+v / %v", out, err)
				}
				return
			}

			var report bytes.Buffer
			l.cfg.Report = &report
			var outcome LoopResult
			if stop, err := l.pass(ctx, &outcome); err != nil || stop != "" {
				t.Fatalf("pass: %q / %v", stop, err)
			}
			drainOwned(t, l, &outcome)
			if got := readGateArgLines(t, log); len(got) != 1 || got[0] != "ordinary" {
				t.Fatalf("required ordinary gate runs = %q", got)
			}
			wantLand := scenario != "candidate-regression" && scenario != "foreign-tree"
			fixtureWrite(t, f, func(tx *store.Tx) error {
				var count int
				if err := tx.QueryRow(`SELECT COUNT(*) FROM landings WHERE run_id=?`, p.runID).Scan(&count); err != nil {
					return err
				}
				if !wantLand {
					if scenario == "candidate-regression" && outcome.Rejected != 1 {
						t.Fatalf("candidate regression did not produce a refusal: %+v\n%s", outcome, &report)
					}
					if count != 0 || runGit(t, f.root, "rev-parse", TrunkRef) != p.base {
						t.Fatal("refused candidate changed trunk")
					}
					return nil
				}
				if state := itemStateOf(t, f.storePath, "fixer-main-red"); state != StateInQueue {
					t.Fatalf("ordinary landing waited for the fixer (state %s)", state)
				}
				if count == 0 {
					t.Fatalf("candidate has no landing: %+v\n%s", outcome, &report)
				}
				var gated, landed, state string
				if err := tx.QueryRow(`SELECT gated_tree, landed_tree FROM landings WHERE run_id=?`, p.runID).Scan(&gated, &landed); err != nil {
					return err
				}
				if err := tx.QueryRow(`SELECT state FROM items WHERE item_id='item-a'`).Scan(&state); err != nil {
					return err
				}
				if count != 1 || gated != tree || landed != tree || state != StateLanded || outcome.Landed != 1 {
					t.Fatalf("candidate did not settle on its bound tree: count=%d gated=%s landed=%s expected=%s state=%s result=%+v", count, gated, landed, tree, state, outcome)
				}
				return nil
			})
		})
	}
}

type redTrunkWorkerSteps struct {
	recordingSteps
	program  string
	laneRoot string
	started  chan string
}

func (s *redTrunkWorkerSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	cmd := exec.CommandContext(ctx, s.program, req.ItemID)
	cmd.Dir = filepath.Join(s.laneRoot, req.LaneID, WorktreeDir)
	input, err := cmd.StdinPipe()
	if err != nil {
		return run.Record{}, "", err
	}
	defer input.Close()
	output, err := cmd.StdoutPipe()
	if err != nil {
		return run.Record{}, "", err
	}
	if err := cmd.Start(); err != nil {
		return run.Record{}, "", err
	}
	line, readErr := bufio.NewReader(output).ReadString('\n')
	if readErr == nil {
		s.started <- strings.TrimSpace(line)
	}
	return run.Record{}, "", cmd.Wait()
}

func TestRedTrunkIndependenceDispatchContinuesAndRespectsPrerequisites(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	f, l := passFixture(t, "item-a", "item-b", "item-dependent")
	defer func() {
		cancel()
		l.workers.Wait()
	}()
	steps := &redTrunkWorkerSteps{program: executable(t, `printf '%s\n' "$1"; read -r release`), laneRoot: f.laneRoot, started: make(chan string, 3)}
	l.cfg.Steps = steps
	l.cfg.Lanes = []string{"lane-1"}
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO item_edges(item_id,blocked_by,kind) VALUES('item-dependent','item-a','blocked_by');
			UPDATE items SET allowed_paths='["pkg/"]' WHERE item_id='item-dependent';
			UPDATE items SET rank='000' WHERE item_id='item-a'`)
		return err
	})
	start := func(id string) {
		t.Helper()
		var launched bool
		for _, plan := range mustPlan(t, l) {
			if plan.decision.ItemID != id || plan.decision.Action != ActionDispatch {
				continue
			}
			ok, work, err := l.applyPlan(ctx, plan, base, l.cfg.Now())
			if !ok || work == nil || err != nil {
				t.Fatalf("apply %s dispatch: %v / %v", id, ok, err)
			}
			l.launchRun(ctx, work.Decision, l.cfg.Now(), nil, &LoopResult{})
			launched = true
			break
		}
		if !launched {
			t.Fatalf("no dispatch decision for %s", id)
		}
		select {
		case got := <-steps.started:
			if got != id {
				t.Fatalf("worker started for %s, want %s", got, id)
			}
		case <-ctx.Done():
			t.Fatalf("worker %s did not start: %v", id, ctx.Err())
		}
	}
	start("item-a")
	ordinaryHintWatermark(t, f.root, "red", "")
	ordinaryHintFixer(t, f, l, "fixer-main-red", base)
	l.cfg.Lanes = []string{"lane-1", "lane-2", "lane-3"}
	start("item-b")
	if got := planFor(t, l, "item-dependent"); got.Action != ActionHold || got.Reason != ReasonBlocked {
		t.Fatalf("dependent was not held by item-a: %+v", got)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		pending, err := readPending(tx.Reader())
		if err != nil {
			return err
		}
		for _, id := range []string{"item-a", "item-b"} {
			work := pending[id]
			l.mu.Lock()
			active := work.Decision.RunRequest != nil && l.active[work.Decision.RunRequest.RunID]
			l.mu.Unlock()
			if work.Done || !active {
				t.Fatalf("worker %s did not remain active: %+v", id, work)
			}
		}
		if _, ok := pending["item-dependent"]; ok {
			t.Fatal("dependent got a dispatch record before its prerequisite")
		}
		return nil
	})
}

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

func TestRedTrunkIndependenceTrunkProof(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t)
	l.gatePolicy.LandingStrategy = "after-merge"
	l.gatePolicy.HeavyCadence.IntervalMinutes = 1
	l.gatePolicy.HeavyCadence.CommitThreshold = 1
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
	l.recordHeavyCadenceRun(ctx, HeavyRun{TipSHA: red, Result: "red"})
	if err := l.fileBestEffortHeavyRepairs(ctx, red, redChecks); err != nil {
		t.Fatal(err)
	}

	lane := l.laneTarget("lane-1")
	runGit(t, f.root, "worktree", "add", "-q", "-b", LaneBranch(f.laneRoot, "lane-1"), lane, red)
	var heavyTips []string
	var first string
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
			wm, err := heavy.ReadCheckWatermarks(ctx, f.root, dir, f.storePath, nil)
			if err != nil {
				t.Error(err)
			} else if wm.Checks["check-a"].GreenCommit != first || wm.Checks["check-b"].GreenCommit != tip {
				t.Errorf("watermarks before optional audit: %+v", wm.Checks)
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

	assertNoFullProof := func(phase, tip string) {
		t.Helper()
		if err := l.startHeavy(ctx, tip); err != nil {
			t.Fatalf("%s: %v", phase, err)
		}
		l.heavyState.WG.Wait()
		if due, reason := l.heavyCadenceDue(ctx, tip); due || reason != "red-checks-unproved" || len(heavyTips) != 0 {
			t.Fatalf("%s: due=%v reason=%s heavy runs=%v", phase, due, reason, heavyTips)
		}
	}
	timer := l.cfg.Now
	l.cfg.Now = func() time.Time { return timer().Add(2 * time.Hour) }
	assertNoFullProof("timer threshold", red)
	l.cfg.Now = timer
	runGit(t, f.root, "commit", "--allow-empty", "-qm", "test: cross commit threshold")
	tip := runGit(t, f.root, "rev-parse", TrunkRef)
	assertNoFullProof("commit threshold", tip)
	policy := l.gatePolicy
	l = f.loop(t, steps, &itemContentStager{})
	l.gatePolicy = policy
	assertNoFullProof("restarted loop", tip)
	if err := l.settleDetachedHeavyProof(ctx, dir, heavyrun.HeavyProofDone{
		Interrupted: true, CancelReason: "superseded by " + tip,
	}); !heavyrun.IsHeavyCancelled(err) {
		t.Fatalf("settle obsolete proof cancellation: %v", err)
	}
	assertNoFullProof("obsolete proof cancelled", tip)

	first = land("check-a", tip)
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
