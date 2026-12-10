package drain

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

type judgeRouteSteps struct {
	*workflowSteps
	order        []string
	mode         string
	workerHead   string
	mechanical   int
	afterLand    func()
	afterGate    func()
	entries      []item.JudgeEntry
	afterJudge   func()
	readOnlyRuns map[string]bool
}

func requestBriefPath(laneRoot string, req run.Request) string {
	for i := 0; i < len(req.Command); i++ {
		if req.Command[i] == "--brief" && i+1 < len(req.Command) {
			return req.Command[i+1]
		}
	}
	return filepath.Join(laneRoot, req.LaneID, BriefFile)
}

func (s *judgeRouteSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	s.mu.Lock()
	s.runs = append(s.runs, req)
	s.mu.Unlock()
	target := filepath.Join(s.f.laneRoot, req.LaneID, WorktreeDir)
	if req.Node != "judge" && !strings.HasSuffix(req.RunID, "-judge") && req.NodeID != "evaluate" && !strings.HasSuffix(req.NodeID, "/evaluate") {
		s.mu.Lock()
		s.order = append(s.order, "worker")
		s.mu.Unlock()
		if err := os.MkdirAll(filepath.Join(target, "tools/item-a"), 0755); err != nil {
			return run.Record{}, "", err
		}
		content := "built " + req.RunID + "\n"
		if s.mode == "preflight" {
			content = "built{{literal}}\n"
		}
		writeForkFile(s.t, filepath.Join(target, "tools/item-a/result.txt"), content)
		if !s.readOnlyRuns[req.RunID] {
			runGit(s.t, target, "add", ".")
			runGit(s.t, target, "commit", "-qm", "build")
		} else {
			// A fixture reader leaves the checkout exactly as it found it.
			runGit(s.t, target, "reset", "--hard", "HEAD")
			runGit(s.t, target, "clean", "-fd")
		}
		head := runGit(s.t, target, "rev-parse", "HEAD")
		s.mu.Lock()
		s.workerHead = head
		s.mu.Unlock()
	} else {
		s.mu.Lock()
		s.order = append(s.order, "judge")
		s.mu.Unlock()
		if req.Backend != "reviewer" {
			s.t.Errorf("judge backend %s", req.Backend)
		}
		briefPath := requestBriefPath(s.f.laneRoot, req)
		brief, err := os.ReadFile(briefPath)
		if err != nil {
			return run.Record{}, "", err
		}
		if s.mode == "preflight" {
			preflight, _ := filepath.Abs(filepath.Join("..", "..", "tillr-run", "backends", "preflight.sh"))
			cmd := exec.Command("sh", "-c", `PROG=fixture; . "$1"; preflight_brief "$2"`, "fixture", preflight, briefPath)
			if out, err := cmd.CombinedOutput(); err != nil {
				return run.Record{}, "", fmt.Errorf("adapter preflight: %v: %s", err, out)
			}
		}
		for _, want := range []string{
			"the first criterion of item-a", "candidate.diff", "eval.output", "read-only",
			"single-token locator strings with no spaces", "cmd:go-test-tillr-run",
			"defective means the request itself is wrong or impossible; it closes the item.",
			"Example: the request requires incompatible outcomes for the same input.",
			"A fault in the candidate is not-done, not defective.",
			"Example: the request is valid but the candidate drops input on error.",
		} {
			if !strings.Contains(strings.Join(strings.Fields(string(brief)), " "), want) {
				s.t.Errorf("judge brief lacks %q", want)
			}
		}
		if s.mode == "dirty" || s.mode == "commit" {
			writeForkFile(s.t, filepath.Join(target, "tools/item-a/escape.txt"), "escape\n")
			writeForkFile(s.t, filepath.Join(target, "tools/item-a/result.txt"), "changed\n")
			if s.mode == "commit" {
				runGit(s.t, target, "add", ".")
				runGit(s.t, target, "commit", "-qm", "judge escape")
			}
		}
		if s.mode != "missing" {
			verdict, outcome := "done", "pass"
			if s.mode == "not-done" {
				verdict, outcome = "not-done", "fail"
			}
			hash := item.CriterionHash("the first criterion of item-a")
			if s.mode == "invalid" {
				hash = "wrong"
			}
			output := item.JudgeOutput{EvaluatedHead: s.workerHead, EvaluatedTree: runGit(s.t, target, "rev-parse", s.workerHead+"^{tree}"), Outcome: outcome, Verdicts: []item.JudgeEntry{{CriterionID: "c1", CriterionHash: hash, Verdict: verdict, ClaimClass: item.ClaimVerification, Reason: "the first judge reason", Evidence: []string{"commit:" + s.workerHead}}}}
			if s.entries != nil {
				output.Outcome, output.Verdicts = "fail", s.entries
			}
			raw, _ := json.Marshal(output)
			writeForkFile(s.t, filepath.Join(run.DurableDir(filepath.Join(s.f.laneRoot, req.LaneID), req.RunID), "eval.output"), string(raw))
		}
		if s.afterJudge != nil {
			s.afterJudge()
		}
	}
	reportPath := filepath.Join(s.f.laneRoot, req.LaneID, "report.md")
	writeForkFile(s.t, reportPath, "RESULT: done\n")
	rec := run.Record{RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: req.Backend, State: run.StateExited, ExitCode: countPtr(0), StartedAt: "2026-11-15T00:00:00Z", FinishedAt: "2026-11-15T00:00:00Z", ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: reportPath}}}
	st, err := store.Open(ctx, s.f.storePath, true)
	if err != nil {
		return rec, "", err
	}
	defer st.Close()
	err = st.WriteTx(ctx, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	return rec, "RESULT: done\n", err
}
func (s *judgeRouteSteps) Gate(ctx context.Context, c Candidate) (GateOutcome, error) {
	s.mu.Lock()
	s.order = append(s.order, "gate")
	s.gates++
	s.mu.Unlock()
	outcome := GatePassed
	if s.mode == "gate-fail" {
		outcome = GateFailed
	}
	if s.afterGate != nil {
		s.afterGate()
	}
	return GateOutcome{Outcome: outcome}, nil
}
func (s *judgeRouteSteps) Land(ctx context.Context, c Candidate) (LandOutcome, error) {
	s.mu.Lock()
	s.order = append(s.order, "landing")
	s.mu.Unlock()
	if s.mode == "land-fail" {
		return LandOutcome{Result: LandRefused}, nil
	}
	outcome, err := s.workflowSteps.Land(ctx, c)
	if s.afterLand != nil {
		s.afterLand()
	}
	return outcome, err
}
func (s *judgeRouteSteps) Verdict(context.Context, Candidate, string) error {
	s.mu.Lock()
	s.mechanical++
	s.mu.Unlock()
	return nil
}

func judgeRouteFixture(t *testing.T, mode string) (refusalLoopFixture, *Loop, *judgeRouteSteps) {
	f, l, old := workflowLoopFixture(t, "")
	s := &judgeRouteSteps{workflowSteps: old, mode: mode}
	l.cfg.Steps = s
	l.cfg.Policy.Seats["review"] = "reviewer"
	l.cfg.Policy.Backends["reviewer"] = Backend{Adapter: "fixture", Model: "review-model"}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed' WHERE item_id='item-b'`)
		if err != nil {
			return err
		}
		judge := "agent"
		if mode == "mechanical" {
			judge = ""
		}
		_, err = tx.Exec(`UPDATE items SET workflow='',judge_mode=? WHERE item_id='item-a'`, judge)
		return err
	})
	return f, l, s
}

type failingJudgeSteps struct{ *judgeRouteSteps }

func (s failingJudgeSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	if req.Node != "judge" && req.NodeID != "evaluate" {
		return s.judgeRouteSteps.Run(ctx, req)
	}
	s.runs = append(s.runs, req)
	log := "review harness unavailable\n"
	path := filepath.Join(s.t.TempDir(), "judge.log")
	writeForkFile(s.t, path, log)
	rec := run.Record{RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: req.Backend,
		State: run.StateExited, ExitCode: countPtr(4), StartedAt: "2026-11-15T00:00:00Z", FinishedAt: "2026-11-15T00:00:00Z",
		ArtifactRefs: []run.ArtifactRef{{Kind: "log", Ref: path}}}
	if req.NodeID == "evaluate" {
		rec.State, rec.ExitCode = run.StateFailedToStart, nil
	}
	fixtureWrite(s.t, s.f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	return rec, log, nil
}

func TestFailedJudgeWaitsAndStartsOnlyOnItsOwnBackend(t *testing.T) {
	f, l, steps := judgeRouteFixture(t, "missing")
	l.cfg.Steps = failingJudgeSteps{steps}
	l.cfg.Policy.Backends["alternate"] = l.cfg.Policy.Backends["reviewer"]
	l.cfg.Policy.SeatLists = map[string][]string{"review": {"reviewer", "alternate"}}
	ctx := context.Background()
	result := &LoopResult{}
	for _, want := range []int{1, 2, 2} {
		for i := 0; i < 3; i++ {
			graphPass(t, l, result)
		}
		judges := 0
		for _, req := range steps.runs {
			if req.Node == "judge" {
				judges++
				if req.Backend != "reviewer" {
					t.Fatalf("judge ran on %s, want reviewer", req.Backend)
				}
			}
		}
		if judges != want {
			t.Fatalf("got %d judge starts, want %d; runs: %+v", judges, want, steps.runs)
		}
		d := decisionFor(t, l, "item-a").decision
		if want == 1 && (d.Action != ActionHold || d.Reason != ReasonBackendClosed || d.DeferredBy != "reviewer" || !strings.Contains(d.BackendHoldCause, "review harness unavailable")) {
			t.Fatalf("judge was not held with cause: %+v", d)
		}
		if want == 2 && (d.Action != ActionHold || d.Reason != ReasonInfrastructureRepeat) {
			t.Fatalf("identical judge failure was not held: %+v", d)
		}
		if err := ProbeBackend(ctx, f.storePath, f.root, "reviewer", []string{"/bin/true"}); err != nil {
			t.Fatal(err)
		}
	}
}

type quotaJudgeSteps struct {
	*judgeRouteSteps
	reset   time.Time
	refused bool
}

func (s *quotaJudgeSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	if (req.Node != "judge" && req.NodeID != "evaluate") || s.refused {
		return s.judgeRouteSteps.Run(ctx, req)
	}
	s.refused = true
	s.runs = append(s.runs, req)
	path := filepath.Join(s.t.TempDir(), "judge.report")
	writeForkFile(s.t, path, fmt.Sprintf("# run report\nrate limit kind: weekly\nfraction: 1\nstatus: rejected\nreset: %d\n---\n", s.reset.Unix()))
	rec := run.Record{RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: req.Backend,
		State: run.StateExited, ExitCode: countPtr(1), StartedAt: "2026-11-15T00:00:00Z", FinishedAt: "2026-11-15T00:00:00Z",
		ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: path}}}
	fixtureWrite(s.t, s.f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	return rec, "", nil
}

func TestQuotaRefusedJudgeWaitsForItsRecordedBackend(t *testing.T) {
	t.Run("implicit", func(t *testing.T) { checkQuotaRefusedJudge(t, false) })
	t.Run("evaluator", func(t *testing.T) { checkQuotaRefusedJudge(t, true) })
}

func checkQuotaRefusedJudge(t *testing.T, evaluator bool) {
	t.Helper()
	f, l, steps := judgeRouteFixture(t, "pass")
	workers, passes := []string{"worker"}, 3
	if evaluator {
		writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/scout-then-build@v1.json"), evaluatorWorkflow)
		runGit(t, f.root, "add", "config/tillr/workflows")
		runGit(t, f.root, "commit", "-qm", "evaluator workflow")
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE items SET workflow='scout-then-build@v1' WHERE item_id='item-a'`)
			return err
		})
		workers, passes = []string{"worker", "worker"}, 8
	}
	at := time.Now().UTC()
	l.cfg.Now = func() time.Time { return at }
	l.cfg.Steps = &quotaJudgeSteps{judgeRouteSteps: steps, reset: at.Add(time.Hour)}
	l.cfg.Policy.Backends["alternate"] = l.cfg.Policy.Backends["reviewer"]
	l.cfg.Policy.SeatLists = map[string][]string{"review": {"reviewer", "alternate"}}
	l.cfg.Policy.SeatShares = map[string][]float64{"review": {1, 1}}
	l.cfg.Policy.SeatPicks = map[string]string{"review": "round-robin"}
	result := &LoopResult{}
	for i := 0; i < passes; i++ {
		graphPass(t, l, result)
	}
	n := len(workers)
	if len(steps.runs) != n+1 || steps.runs[n].Backend != "reviewer" || !reflect.DeepEqual(steps.order, workers) {
		t.Fatalf("quota spent another judge start or discarded the candidate: runs=%+v order=%v", steps.runs, steps.order)
	}
	if d := decisionFor(t, l, "item-a").decision; d.Action != ActionHold || d.Reason != ReasonBackendWindow || d.DeferredBy != "reviewer" {
		t.Fatalf("judge is not waiting for its window: %+v", d)
	}
	if err := ProbeBackend(context.Background(), f.storePath, f.root, "reviewer", []string{"/bin/true"}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3 && result.Landed == 0; i++ {
		graphPass(t, l, result)
	}
	if len(steps.runs) != n+2 || steps.runs[n+1].Backend != "reviewer" || steps.runs[n+1].RunID == steps.runs[n].RunID ||
		!reflect.DeepEqual(steps.order, append(workers, "judge", "gate", "landing")) || result.InfraFailures != 0 {
		t.Fatalf("judge did not finish on the reopened backend: runs=%+v order=%v infra failures=%d", steps.runs, steps.order, result.InfraFailures)
	}
}

func TestJudgeRouteBeforeGate(t *testing.T) {
	if testing.Short() {
		t.Skip("heavy multi-lane/integration stress test; run without -short")
	}
	t.Parallel()
	for _, mode := range []string{"pass", "preflight", "not-done", "missing", "invalid", "dirty", "commit", "gate-fail", "land-fail", "mechanical"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f, l, s := judgeRouteFixture(t, mode)
			result := &LoopResult{}
			passes := 3
			if mode == "gate-fail" || mode == "land-fail" {
				passes = 2 // The refusal and its returned worker each settle on completion.
			}
			for i := 0; i < passes; i++ {
				if _, err := l.pass(context.Background(), result); err != nil {
					t.Fatal(err)
				}
				drainOwned(t, l, result)
			}
			want := []string{"worker", "judge"}
			switch mode {
			case "pass", "preflight":
				want = append(want, "gate", "landing")
			// A refused gate or landing goes back to the worker with its evidence (the
			// owner's ruling of 2026-11-17), so the worker runs again within the passes.
			case "land-fail":
				want = append(want, "gate", "landing", "worker", "judge", "gate", "landing")
			case "gate-fail":
				want = append(want, "gate", "worker", "judge", "gate")
			case "invalid":
				want = append(want, "judge")
			case "mechanical":
				want = []string{"worker", "gate", "landing"}
			}
			if !reflect.DeepEqual(s.order, want) {
				t.Fatalf("order %v, want %v", s.order, want)
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				var n int
				if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind='item.verdict'`).Scan(&n); err != nil {
					t.Fatal(err)
				}
				expected := 0
				if mode == "pass" || mode == "preflight" {
					expected = 1
				}
				if n != expected {
					t.Errorf("%d verdicts, want %d", n, expected)
				}
				if mode == "pass" || mode == "preflight" {
					var state string
					if err := r.QueryRow(`SELECT state FROM items WHERE item_id='item-a'`).Scan(&state); err != nil {
						return err
					}
					if state != StateLanded {
						t.Errorf("item state %s", state)
					}
					var payload string
					if err := r.QueryRow(`SELECT payload FROM events WHERE kind='item.verdict'`).Scan(&payload); err != nil {
						t.Fatal(err)
					}
					if !strings.Contains(payload, `"actor_kind":"agent"`) || !strings.Contains(payload, runGit(t, f.root, "rev-parse", "HEAD")) {
						t.Errorf("unbound verdict %s", payload)
					}
				}
				if mode == "missing" || mode == "invalid" || mode == "dirty" || mode == "commit" {
					var id string
					if err := r.QueryRow(`SELECT object_id FROM events WHERE kind='drain.refusal' ORDER BY seq DESC LIMIT 1`).Scan(&id); err != nil {
						t.Fatal(err)
					}
					if !strings.HasSuffix(id, "-judge") {
						t.Errorf("refusal attributed to worker %s", id)
					}
				}
				if mode == "not-done" {
					answer, err := Why(r, Pass{Now: l.cfg.Now().Format(time.RFC3339), Build: l.plannerBuild(), BriefTemplate: &l.cfg.Stage.(*LaneStager).Template}, l.cfg.Policy, &VantageQuestions{Root: f.root})
					if err != nil {
						return err
					}
					for _, row := range answer.Rows {
						if row.ItemID == "item-a" && (!strings.Contains(row.Why, "the first judge reason") || row.Where != "judge") {
							t.Errorf("waiting row %+v", row)
						}
					}
				}
				return nil
			})
			if mode != "mechanical" && s.mechanical != 0 {
				t.Errorf("mechanical verdict ran %d times", s.mechanical)
			}
			if mode == "dirty" || mode == "commit" {
				ref := "refs/tillr/runs/run-item-a-a1-n1"
				if _, err := l.git(context.Background(), f.root, "rev-parse", "--verify", ref); err != nil {
					ref = "refs/tillr/runs/run-item-a-a1"
				}
				if head := runGit(t, f.root, "rev-parse", ref); head != s.workerHead {
					t.Errorf("candidate changed %s != %s", head, s.workerHead)
				}
			}
			holds := map[string]string{"not-done": "eval-failed", "missing": "judge-unreadable", "invalid": "judge-unreadable", "dirty": "judge-unreadable", "commit": "judge-unreadable"}
			// gate-fail and land-fail hold nothing: the refusal went back to the worker, whose
			// returned run the order above shows.
			if reason := holds[mode]; reason != "" {
				for _, p := range mustPlan(t, l) {
					if p.decision.ItemID == "item-a" && p.decision.Reason != reason {
						t.Errorf("hold %s, want %s", p.decision.Reason, reason)
					}
				}
			}
		})
	}
}

type judgeFormRefusalSteps struct {
	*judgeRouteSteps
	invalidFindings bool
	judgeCalls      int
	judgeSessions   []string
	judgeRequests   []run.Request
}

func (s *judgeFormRefusalSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	isJudge := strings.HasSuffix(req.RunID, "-judge") || req.NodeID == "evaluate" || strings.HasSuffix(req.NodeID, "/evaluate")
	if !isJudge {
		return s.judgeRouteSteps.Run(ctx, req)
	}
	s.judgeCalls++
	s.judgeRequests = append(s.judgeRequests, req)
	session, err := ReadSessionID(filepath.Join(s.f.laneRoot, req.LaneID))
	if err != nil {
		return run.Record{}, "", err
	}
	s.judgeSessions = append(s.judgeSessions, session)
	if s.judgeCalls == 1 {
		s.entries = []item.JudgeEntry{{
			CriterionID:   "c1",
			CriterionHash: item.CriterionHash("the first criterion of item-a"),
			Verdict:       item.VerdictDone,
			ClaimClass:    item.ClaimVerification,
			Reason:        "all tests pass",
			Evidence:      []string{"cmd:cd tools/tillr-run && go test ./run -run TestExecRecordsQuickOutChoice (pass)"},
		}}
		if s.invalidFindings {
			s.entries[0].Verdict = item.VerdictNotDone
			s.entries[0].Reason = "The case is not covered."
			s.entries[0].Evidence = []string{"cmd:example"}
		}
	} else {
		s.entries = nil
	}
	rec, log, err := s.judgeRouteSteps.Run(ctx, req)
	if s.judgeCalls == 1 {
		// Rebuild the first response to identify the intended form error on the wire.
		target := filepath.Join(s.f.laneRoot, req.LaneID, WorktreeDir)
		output := item.JudgeOutput{
			EvaluatedHead: s.workerHead,
			EvaluatedTree: runGit(s.t, target, "rev-parse", s.workerHead+"^{tree}"),
			Outcome:       "pass",
			Verdicts:      s.entries,
		}
		if s.invalidFindings {
			output.Outcome = "fail"
		}
		raw, _ := json.Marshal(output)
		text := string(raw)
		if s.invalidFindings {
			// JudgeEntry omits empty findings when marshaled. Simulate an explicit empty array on the wire.
			text = strings.Replace(text, `"evidence":`, `"findings":[],"evidence":`, 1)
		}
		writeForkFile(s.t, filepath.Join(run.DurableDir(filepath.Join(s.f.laneRoot, req.LaneID), req.RunID), "eval.output"), text)
	}
	return rec, log, err
}

func TestJudgeFormRefusalResumesSameSessionAndPasses(t *testing.T) {
	testJudgeFormRefusalResumes(t, false, "evidence must contain non-empty locators, not prose, for c1")
}

func TestJudgeFindingsFormRefusalResumesSameSessionAndPasses(t *testing.T) {
	testJudgeFormRefusalResumes(t, true, "supplied findings must be a non-empty array")
}

func testJudgeFormRefusalResumes(t *testing.T, invalidFindings bool, validatorMessage string) {
	t.Helper()
	for _, kind := range []string{"standalone", "evaluator"} {
		t.Run(kind, func(t *testing.T) {
			f, l, baseSteps := judgeRouteFixture(t, "pass")
			steps := &judgeFormRefusalSteps{judgeRouteSteps: baseSteps, invalidFindings: invalidFindings}
			l.cfg.Steps = steps
			if kind == "evaluator" {
				writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/scout-then-build@v1.json"), evaluatorWorkflow)
				runGit(t, f.root, "add", "config/tillr/workflows")
				runGit(t, f.root, "commit", "-qm", "evaluator workflow")
				fixtureWrite(t, f, func(tx *store.Tx) error {
					_, err := tx.Exec(`UPDATE items SET workflow='scout-then-build@v1' WHERE item_id='item-a'`)
					return err
				})
			}
			result := &LoopResult{}
			for i := 0; i < 12; i++ {
				if _, err := l.pass(context.Background(), result); err != nil {
					t.Fatal(err)
				}
				drainOwned(t, l, result)
			}
			want := []string{"worker", "judge", "judge", "gate", "landing"}
			if kind == "evaluator" {
				want = []string{"worker", "worker", "judge", "judge", "gate", "landing"}
			}
			if !reflect.DeepEqual(steps.order, want) {
				t.Fatalf("order %v, want %v", steps.order, want)
			}
			if steps.judgeCalls != 2 {
				t.Fatalf("judgeCalls = %d, want 2", steps.judgeCalls)
			}
			if steps.judgeRequests[0].Resume {
				t.Fatalf("first judge request unexpectedly marked Resume")
			}
			if !steps.judgeRequests[1].Resume {
				t.Fatalf("second judge request did not set Resume=true")
			}
			if steps.judgeRequests[1].RunID != steps.judgeRequests[0].RunID {
				t.Fatalf("resumed RunID %q != %q", steps.judgeRequests[1].RunID, steps.judgeRequests[0].RunID)
			}
			if steps.judgeSessions[0] == "" || steps.judgeSessions[1] != steps.judgeSessions[0] {
				t.Fatalf("judge sessions = %v, want same non-empty session", steps.judgeSessions)
			}
			if !strings.Contains(steps.judgeRequests[1].ResumePrompt, validatorMessage) {
				t.Fatalf("resume prompt missing validator message: %s", steps.judgeRequests[1].ResumePrompt)
			}
			if result.Rejected != 0 || len(result.RefusedSteps) != 0 {
				t.Fatalf("form refusal was counted: %+v", result)
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				var state string
				if err := r.QueryRow(`SELECT state FROM items WHERE item_id='item-a'`).Scan(&state); err != nil {
					return err
				}
				if state != StateLanded {
					t.Errorf("item state = %s, want %s", state, StateLanded)
				}
				var refusals int
				if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind='drain.refusal'`).Scan(&refusals); err != nil {
					return err
				}
				if refusals != 0 {
					t.Errorf("drain.refusal count = %d, want 0", refusals)
				}
				return nil
			})
		})
	}
}
