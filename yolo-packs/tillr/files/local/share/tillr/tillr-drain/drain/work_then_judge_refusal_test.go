package drain

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/flowgraph"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

type workThenJudgeNormalFailSteps struct {
	*gitLeanSteps
	mu              sync.Mutex
	rejectAttempts  int
	judgeCalls      int
	workBriefs      []string
	rejectionReport string
}

func (s *workThenJudgeNormalFailSteps) judgeCallCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.judgeCalls
}

func (s *workThenJudgeNormalFailSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	s.mu.Lock()
	s.runs = append(s.runs, req)
	s.mu.Unlock()

	target := filepath.Join(s.f.laneRoot, req.LaneID, WorktreeDir)
	report := "RESULT: done\n"
	switch req.NodeID {
	case "work":
		s.mu.Lock()
		s.firstHead = runGit(s.t, target, "rev-parse", "HEAD")
		s.mu.Unlock()
		if raw, err := os.ReadFile(filepath.Join(s.f.laneRoot, req.LaneID, BriefFile)); err == nil {
			s.mu.Lock()
			s.workBriefs = append(s.workBriefs, string(raw))
			s.mu.Unlock()
		}
		if err := os.MkdirAll(filepath.Join(target, "tools/item-a"), 0o755); err != nil {
			return run.Record{}, "", err
		}
		s.mu.Lock()
		n := len(s.workBriefs)
		s.mu.Unlock()
		writeForkFile(s.t, filepath.Join(target, "tools/item-a/result.txt"), fmt.Sprintf("built-v%d\n", n))
		runGit(s.t, target, "add", ".")
		runGit(s.t, target, "commit", "-qm", fmt.Sprintf("build attempt %d", n))
	case "judge":
		s.mu.Lock()
		s.judgeCalls++
		call := s.judgeCalls
		reject := call <= s.rejectAttempts
		s.mu.Unlock()
		if reject {
			report = fmt.Sprintf("# run report\n\nexit code: 0\ncomplete: yes\nresult: failed\n\n---\n# Judge Review\n\nVerdict: CHANGES REQUESTED\n\nFinding %d: tools/item-a/result.txt is missing required validation.\nRESULT: failed\n", call)
			if s.rejectionReport != "" {
				report = s.rejectionReport
			}
		}
	default:
		return run.Record{}, "", fmt.Errorf("unexpected node %q in work-then-judge", req.NodeID)
	}

	path := filepath.Join(s.f.laneRoot, req.LaneID, "report-"+req.RunID+".md")
	if err := os.WriteFile(path, []byte(report), 0o644); err != nil {
		return run.Record{}, "", err
	}
	rec := run.Record{
		RunID:        req.RunID,
		ItemID:       req.ItemID,
		LaneID:       req.LaneID,
		Backend:      req.Backend,
		State:        run.StateExited,
		ExitCode:     countPtr(0),
		EndCause:     run.EndNormalExit,
		StartedAt:    "2026-11-15T00:00:00Z",
		FinishedAt:   "2026-11-15T00:00:00Z",
		ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: path}},
	}
	st, err := store.Open(ctx, s.f.storePath, true)
	if err != nil {
		return rec, report, err
	}
	defer st.Close()
	err = st.WriteTx(ctx, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	return rec, report, err
}

// TestWorkThenJudgeNormalExitFailureRecordsRefusalAndRetries verifies that when a
// work-then-judge@v1 judge node exits with exit code 0 and result=failed, workflow
// settlement records a structured RefusalVerifyNotDone event carrying the judge's
// findings and the planner automatically dispatches the next attempt on the work
// node rather than holding on run-link-missing.
func TestWorkThenJudgeNormalExitFailureRecordsRefusalAndRetries(t *testing.T) {
	f, l, base := gitLeanCharterFixture(t, "work-then-judge@v1.json")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET workflow='work-then-judge@v1' WHERE item_id='item-a'`)
		return err
	})
	steps := &workThenJudgeNormalFailSteps{gitLeanSteps: base, rejectAttempts: 1}
	l.cfg.Steps = steps

	result := &LoopResult{}
	// Run until attempt 1's judge has settled (work + judge = 2 runs).
	for i := 0; i < 6 && len(steps.runs) < 2; i++ {
		if _, err := l.pass(context.Background(), result); err != nil {
			t.Fatal(err)
		}
		drainOwned(t, l, result)
	}
	if len(steps.runs) != 2 || steps.runs[0].NodeID != "work" || steps.runs[1].NodeID != "judge" {
		t.Fatalf("after attempt 1 runs = %+v, want [work judge]", steps.runs)
	}
	judgeRunID := steps.runs[1].RunID

	// Verify structured drain.refusal event was recorded for the judge run with findings.
	fixtureRead(t, f, func(r *store.Reader) error {
		var raw []byte
		if err := r.QueryRow(
			`SELECT payload FROM events WHERE kind=? AND object_type='run' AND object_id=? ORDER BY seq DESC LIMIT 1`,
			RefusalKind, judgeRunID,
		).Scan(&raw); err != nil {
			t.Fatalf("missing %s event for judge run %s: %v", RefusalKind, judgeRunID, err)
		}
		var payload refusalPayload
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatalf("unmarshal refusal payload: %v", err)
		}
		if payload.Step != RefusalVerifyNotDone {
			t.Fatalf("refusal step = %q, want %q", payload.Step, RefusalVerifyNotDone)
		}
		if !strings.Contains(payload.Detail, "Finding 1: tools/item-a/result.txt is missing required validation.") {
			t.Fatalf("refusal detail = %q, want judge finding", payload.Detail)
		}
		if strings.Contains(payload.Detail, "# run report") {
			t.Fatalf("refusal detail unexpectedly kept run report header: %q", payload.Detail)
		}
		hold, err := commandNodeHold(r, "item-a")
		if err != nil {
			t.Fatal(err)
		}
		if hold != "" {
			t.Fatalf("commandNodeHold = %q, want empty so planner retries automatically", hold)
		}
		return nil
	})

	// Check that the planner's next decision for item-a is an automatic dispatch (attempt 2, work),
	// never a run-link-missing hold.
	var next Decision
	found := false
	fixtureRead(t, f, func(r *store.Reader) error {
		lanes := l.cfg.Lanes
		envelopes, err := Plan(r, Pass{Root: f.root, Build: l.plannerBuild(), AvailableLanes: &lanes}, l.cfg.Policy, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, env := range envelopes {
			raw, err := json.Marshal(env.Payload)
			if err != nil {
				t.Fatal(err)
			}
			var d Decision
			if err := json.Unmarshal(raw, &d); err != nil {
				t.Fatal(err)
			}
			if d.ItemID == "item-a" {
				next = d
				found = true
				break
			}
		}
		return nil
	})
	if !found {
		t.Fatalf("planner produced no decision for item-a")
	}
	if next.Action == ActionHold && strings.HasPrefix(next.Reason, ReasonRunLinkMissing) {
		t.Fatalf("planner held item-a on run-link-missing: %+v", next)
	}
	if next.Action != ActionDispatch || next.Reason != ReasonReturned || next.Attempt != 2 || next.NodeIndex != 0 {
		t.Fatalf("next decision = %+v, want ActionDispatch / ReasonReturned / Attempt=2 / NodeIndex=0", next)
	}
	if next.Returned == nil || next.Returned.Cause != RefusalVerifyNotDone || !strings.Contains(next.Returned.Detail, "Finding 1:") {
		t.Fatalf("next.Returned = %+v, want RefusalVerifyNotDone with Finding 1", next.Returned)
	}

	// Continue running passes: attempt 2's work receives the judge findings in its brief,
	// attempt 2's judge approves, and the item lands.
	for i := 0; i < 12 && result.Landed == 0; i++ {
		if _, err := l.pass(context.Background(), result); err != nil {
			t.Fatal(err)
		}
		drainOwned(t, l, result)
	}
	if result.Landed != 1 {
		t.Fatalf("result.Landed = %d, want 1 (result=%+v, runs=%d)", result.Landed, result, len(steps.runs))
	}
	if len(steps.runs) != 4 || steps.runs[2].NodeID != "work" || steps.runs[3].NodeID != "judge" {
		t.Fatalf("all runs = %+v, want [work judge work judge]", steps.runs)
	}
	if len(steps.workBriefs) < 2 || !strings.Contains(steps.workBriefs[1], "Finding 1: tools/item-a/result.txt is missing required validation.") {
		t.Fatalf("attempt 2 work brief missing judge findings: %q", steps.workBriefs)
	}
}

func TestWorkThenJudgeNextBuildBriefIncludesLatestFindings(t *testing.T) {
	const superseded = "Finding old: superseded requirement."
	current := []string{
		"Finding 1: missing retry edge case.",
		"Finding 2: wrong path is left untested.",
		"Finding 3: error output is not checked.",
		"Finding 4: cleanup is incomplete.",
	}
	for _, workflow := range []string{"work-then-judge", "work-then-judge-long"} {
		t.Run(workflow, func(t *testing.T) {
			f, l, base := gitLeanCharterFixture(t, "work-then-judge@v1.json")
			if workflow == "work-then-judge-long" {
				workflowPath := filepath.Join(f.root, "config", "tillr", "workflows", "work-then-judge-long@v1.json")
				workflowBytes, err := os.ReadFile(filepath.Join(f.root, "config", "tillr", "workflows", "work-then-judge@v1.json"))
				if err != nil {
					t.Fatal(err)
				}
				workflowBytes = []byte(strings.Replace(string(workflowBytes), `"name": "work-then-judge"`, `"name": "work-then-judge-long"`, 1))
				writeForkFile(t, workflowPath, string(workflowBytes))
				runGit(t, f.root, "add", workflowPath)
				runGit(t, f.root, "commit", "-qm", "load work-then-judge-long workflow")
			}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				if _, err := tx.Exec(`UPDATE items SET workflow=? WHERE item_id='item-a'`, workflow+"@v1"); err != nil {
					return err
				}
				return appendEffect(tx, RefusalKind, "superseded-judge-run", refusalPayload{
					ItemID: "item-a",
					Step:   RefusalVerifyNotDone,
					Detail: superseded,
				}, l.cfg.Now())
			})

			steps := &workThenJudgeNormalFailSteps{
				gitLeanSteps:   base,
				rejectAttempts: 1,
				rejectionReport: "# run report\n\nexit code: 0\ncomplete: yes\nresult: failed\n\n---\n# Judge Review\n\nVerdict: CHANGES REQUESTED\n\n" +
					strings.Join(current, "\n") + "\n\nRESULT: failed\n",
			}
			l.cfg.Steps = steps

			result := &LoopResult{}
			for i := 0; i < 12 && len(steps.workBriefs) < 2; i++ {
				if _, err := l.pass(context.Background(), result); err != nil {
					t.Fatal(err)
				}
				drainOwned(t, l, result)
			}
			if len(steps.workBriefs) != 2 {
				t.Fatalf("work briefs = %d, want first build and retried build", len(steps.workBriefs))
			}
			brief := steps.workBriefs[1]
			if !strings.Contains(brief, "## Latest judge findings") {
				t.Fatalf("next build brief missing latest judge findings section:\n%s", brief)
			}
			for _, finding := range current {
				if !strings.Contains(brief, finding) {
					t.Errorf("next build brief missing %q", finding)
				}
			}
			if strings.Contains(brief, superseded) {
				t.Errorf("next build brief retained superseded finding %q", superseded)
			}
		})
	}
}

func TestWorkThenJudgeLongNormalExitFailureRecordsRefusalAndRetries(t *testing.T) {
	f, l, base := gitLeanCharterFixture(t, "work-then-judge@v1.json")
	workflowPath := filepath.Join(f.root, "config", "tillr", "workflows", "work-then-judge-long@v1.json")
	longBytes, err := os.ReadFile(filepath.Join(f.root, "config", "tillr", "workflows", "work-then-judge@v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	longBytes = []byte(strings.Replace(string(longBytes), `"name": "work-then-judge"`, `"name": "work-then-judge-long"`, 1))
	writeForkFile(t, workflowPath, string(longBytes))
	runGit(t, f.root, "add", workflowPath)
	runGit(t, f.root, "commit", "-qm", "load work-then-judge-long workflow")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET workflow='work-then-judge-long@v1' WHERE item_id='item-a'`)
		return err
	})
	steps := &workThenJudgeNormalFailSteps{gitLeanSteps: base, rejectAttempts: 1}
	l.cfg.Steps = steps

	result := &LoopResult{}
	for i := 0; i < 6 && len(steps.runs) < 2; i++ {
		if _, err := l.pass(context.Background(), result); err != nil {
			t.Fatal(err)
		}
		drainOwned(t, l, result)
	}
	if len(steps.runs) != 2 || steps.runs[0].NodeID != "work" || steps.runs[1].NodeID != "judge" {
		t.Fatalf("after attempt 1 runs = %+v, want [work judge]", steps.runs)
	}

	fixtureRead(t, f, func(r *store.Reader) error {
		var refusals int
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind=? AND object_type='run' AND object_id=?`, RefusalKind, steps.runs[1].RunID).Scan(&refusals); err != nil {
			return err
		}
		if refusals != 1 {
			t.Fatalf("judge refusals = %d, want 1", refusals)
		}
		return nil
	})

	fixtureRead(t, f, func(r *store.Reader) error {
		lanes := l.cfg.Lanes
		envelopes, err := Plan(r, Pass{Root: f.root, Build: l.plannerBuild(), AvailableLanes: &lanes}, l.cfg.Policy, nil)
		if err != nil {
			return err
		}
		for _, env := range envelopes {
			raw, err := json.Marshal(env.Payload)
			if err != nil {
				return err
			}
			var d Decision
			if err := json.Unmarshal(raw, &d); err != nil {
				return err
			}
			if d.ItemID != "item-a" {
				continue
			}
			if d.Action == ActionHold && strings.HasPrefix(d.Reason, ReasonRunLinkMissing) {
				t.Fatalf("planner held long workflow on run-link-missing: %+v", d)
			}
			if d.Action != ActionDispatch || d.Attempt != 2 || d.NodeIndex != 0 {
				t.Fatalf("next decision = %+v, want dispatch of attempt 2 work", d)
			}
			return nil
		}
		return fmt.Errorf("planner produced no decision for item-a")
	})

	exit0 := 0
	rec := run.Record{State: run.StateExited, ExitCode: &exit0, EndCause: run.EndNormalExit}
	stage := WorkflowStage{Kind: "agent", ID: "judge"}
	for _, name := range []string{"single-worker", "work-then-judge-copy", "work-then-judge-longer"} {
		d := Decision{Workflow: &Workflow{Name: name}}
		if isWorkThenJudgeRejected(d, stage, rec, "Verdict: CHANGES REQUESTED\nRESULT: failed\n", "", "failed", false) {
			t.Errorf("unrelated workflow %q matched work-then-judge rejection", name)
		}
	}
}

// TestWorkThenJudgeNormalExitFailureRespectsCircuitBreaker verifies that repeated
// normal-exit judge failures retry automatically up to the existing retry-circuit-breaker
// bound and then hold on retry-circuit-breaker rather than run-link-missing.
func TestWorkThenJudgeNormalExitFailureHoldsBeforeCircuitBreaker(t *testing.T) {
	f, l, base := gitLeanCharterFixture(t, "work-then-judge@v1.json")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET workflow='work-then-judge@v1' WHERE item_id='item-a'`)
		return err
	})
	steps := &workThenJudgeNormalFailSteps{gitLeanSteps: base, rejectAttempts: 20}
	l.cfg.Steps = steps

	// Three judge rejections stay below the failed-attempt ceiling (runhistory.DefaultCircuitBreakerMaxFailedAttempts)
	// and the S12 split threshold: the item keeps retrying with no split call and no breaker hold.
	result := &LoopResult{}
	for i := 0; i < 40 && steps.judgeCallCount() < 3; i++ {
		if _, err := l.pass(context.Background(), result); err != nil {
			t.Fatal(err)
		}
		drainOwned(t, l, result)
	}
	if result.Landed != 0 {
		t.Fatalf("result.Landed = %d, want 0", result.Landed)
	}
	if steps.judgeCallCount() < 3 {
		t.Fatalf("judgeCalls = %d, want 3 automatic attempts", steps.judgeCallCount())
	}
	if strings.Contains(result.Detail, ReasonRunLinkMissing) {
		t.Fatalf("result.Detail = %q, must not hold on run-link-missing", result.Detail)
	}
	if strings.Contains(result.Detail, ReasonRetryCircuitBreaker) {
		t.Fatalf("result.Detail = %q, breaker held before the failed-attempt ceiling", result.Detail)
	}
	var call *item.SplitCall
	if err := l.readStore(context.Background(), func(r *store.Reader) error {
		var err error
		call, err = item.PendingSplitCall(r, "item-a")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if call != nil {
		t.Fatalf("split call recorded before attempt %d: %+v", item.AttemptSplitLimit, call)
	}
}

// TestWorkThenJudgeChangesRequestedWithResultDoneRoutesBackToWork verifies that
// when a work-then-judge@v1 judge node emits "**Verdict: CHANGES REQUESTED ...**"
// with concrete blockers yet closes with "RESULT: done", tillr-drain does not
// forward the rejected candidate to the gate/landing and instead records
// RefusalVerifyNotDone and routes back to work with the judge's findings.
func TestWorkThenJudgeChangesRequestedWithResultDoneRoutesBackToWork(t *testing.T) {
	f, l, base := gitLeanCharterFixture(t, "work-then-judge@v1.json")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET workflow='work-then-judge@v1' WHERE item_id='item-a'`)
		return err
	})
	steps := &workThenJudgeContradictionSteps{gitLeanSteps: base}
	l.cfg.Steps = steps

	result := &LoopResult{}
	for i := 0; i < 6 && len(steps.runs) < 2; i++ {
		if _, err := l.pass(context.Background(), result); err != nil {
			t.Fatal(err)
		}
		drainOwned(t, l, result)
	}
	if len(steps.runs) != 2 || steps.runs[0].NodeID != "work" || steps.runs[1].NodeID != "judge" {
		t.Fatalf("after attempt 1 runs = %+v, want [work judge]", steps.runs)
	}
	if result.Landed != 0 {
		t.Fatalf("result.Landed = %d after rejected judge report, want 0", result.Landed)
	}
	if len(steps.judgeBriefs) == 0 || !strings.Contains(steps.judgeBriefs[0], "RESULT: failed") {
		t.Fatalf("judge brief missing strict RESULT: failed contract: %q", steps.judgeBriefs)
	}

	judgeRunID := steps.runs[1].RunID
	fixtureRead(t, f, func(r *store.Reader) error {
		var raw []byte
		if err := r.QueryRow(
			`SELECT payload FROM events WHERE kind=? AND object_type='run' AND object_id=? ORDER BY seq DESC LIMIT 1`,
			RefusalKind, judgeRunID,
		).Scan(&raw); err != nil {
			t.Fatalf("missing %s event for judge run %s: %v", RefusalKind, judgeRunID, err)
		}
		var payload refusalPayload
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatalf("unmarshal refusal payload: %v", err)
		}
		if payload.Step != RefusalVerifyNotDone {
			t.Fatalf("refusal step = %q, want %q", payload.Step, RefusalVerifyNotDone)
		}
		if !strings.Contains(payload.Detail, "Blocker 1: missing edge-case test.") {
			t.Fatalf("refusal detail = %q, want judge blocker", payload.Detail)
		}
		return nil
	})

	for i := 0; i < 12 && result.Landed == 0; i++ {
		if _, err := l.pass(context.Background(), result); err != nil {
			t.Fatal(err)
		}
		drainOwned(t, l, result)
	}
	if result.Landed != 1 {
		t.Fatalf("result.Landed = %d, want 1 (result=%+v, runs=%d)", result.Landed, result, len(steps.runs))
	}
	if len(steps.runs) != 4 || steps.runs[2].NodeID != "work" || steps.runs[3].NodeID != "judge" {
		t.Fatalf("all runs = %+v, want [work judge work judge]", steps.runs)
	}
	if len(steps.workBriefs) < 2 || !strings.Contains(steps.workBriefs[1], "Blocker 1: missing edge-case test.") {
		t.Fatalf("attempt 2 work brief missing judge findings: %q", steps.workBriefs)
	}
}

// TestWorkThenJudgeOperatorRetryInjectsCurrentFindings verifies that an operator-authorized
// retry (ActionRetry via AuthorizeRetry) after a work-then-judge@v1 judge RefusalVerifyNotDone
// refusal stages the current judge findings into the build brief even though --why omits the
// judge report, and that superseded findings are excluded. The inspected build must come from
// the authorized retry, so the decision is checked to be ActionRetry before the build runs.
func TestWorkThenJudgeOperatorRetryInjectsCurrentFindings(t *testing.T) {
	const superseded = "Finding old: superseded requirement."
	current := []string{
		"Finding 1: missing retry edge case.",
		"Finding 2: wrong path is left untested.",
	}
	f, l, base := gitLeanCharterFixture(t, "work-then-judge@v1.json")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET workflow='work-then-judge@v1' WHERE item_id='item-a'`); err != nil {
			return err
		}
		return appendEffect(tx, RefusalKind, "superseded-judge-run", refusalPayload{
			ItemID: "item-a",
			Step:   RefusalVerifyNotDone,
			Detail: superseded,
		}, l.cfg.Now())
	})
	steps := &workThenJudgeNormalFailSteps{
		gitLeanSteps:   base,
		rejectAttempts: 1,
		rejectionReport: "# run report\n\nexit code: 0\ncomplete: yes\nresult: failed\n\n---\n# Judge Review\n\nVerdict: CHANGES REQUESTED\n\n" +
			strings.Join(current, "\n") + "\n\nRESULT: failed\n",
	}
	l.cfg.Steps = steps

	result := &LoopResult{}
	for i := 0; i < 6 && len(steps.runs) < 2; i++ {
		if _, err := l.pass(context.Background(), result); err != nil {
			t.Fatal(err)
		}
		drainOwned(t, l, result)
	}
	if len(steps.runs) != 2 || steps.runs[0].NodeID != "work" || steps.runs[1].NodeID != "judge" {
		t.Fatalf("after attempt 1 runs = %+v, want [work judge]", steps.runs)
	}
	judgeRunID := steps.runs[1].RunID

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := AuthorizeRetry(context.Background(), tx, RetryRequest{
			ItemID: "item-a",
			RunID:  judgeRunID,
			By:     "whale",
			Why:    "retry after judge changes requested",
			At:     l.cfg.Now().Add(time.Second),
		})
		return err
	})
	var retryDecision *Decision
	for _, p := range mustPlan(t, l) {
		if p.decision.ItemID == "item-a" {
			d := p.decision
			retryDecision = &d
			break
		}
	}
	if retryDecision == nil {
		t.Fatalf("planner produced no decision for item-a")
	}
	if retryDecision.Action != ActionRetry || retryDecision.Attempt != 2 || retryDecision.NodeIndex != 0 {
		t.Fatalf("decision = %+v, want operator ActionRetry of attempt 2 work", retryDecision)
	}

	for i := 0; i < 12 && len(steps.workBriefs) < 2; i++ {
		if _, err := l.pass(context.Background(), result); err != nil {
			t.Fatal(err)
		}
		drainOwned(t, l, result)
	}
	if len(steps.workBriefs) != 2 {
		t.Fatalf("work briefs = %d, want first build and operator-retried build", len(steps.workBriefs))
	}
	brief := steps.workBriefs[1]
	if !strings.Contains(brief, "## Latest judge findings") {
		t.Fatalf("operator-retried build brief missing latest judge findings section:\n%s", brief)
	}
	for _, finding := range current {
		if !strings.Contains(brief, finding) {
			t.Errorf("operator-retried build brief missing %q", finding)
		}
	}
	if strings.Contains(brief, superseded) {
		t.Errorf("operator-retried build brief retained superseded finding %q", superseded)
	}
}

// TestWorkThenJudgeFindingsSurviveWorkNodeSessionBinding verifies that a prior node_sessions
// binding for the work node does not suppress judge findings: after a work-then-judge@v1 judge
// RefusalVerifyNotDone refusal, the next work attempt is not a delta-only session turn and its
// staged brief still carries the judge findings.
func TestWorkThenJudgeFindingsSurviveWorkNodeSessionBinding(t *testing.T) {
	f, l, base := gitLeanCharterFixture(t, "work-then-judge@v1.json")
	// The default fixture adapter declares no resumable pause kind, which makes every
	// session binding unusable and hides the regression this test pins. Declare one.
	adapterDir := t.TempDir()
	writeForkFile(t, filepath.Join(adapterDir, "pause-kind"), run.PauseAtGap+"\n")
	writeForkFile(t, filepath.Join(adapterDir, "ending-capability"), "footer\n")
	l.cfg.Policy.Backends["fixture"] = Backend{Adapter: filepath.Join(adapterDir, "fixture")}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET workflow='work-then-judge@v1' WHERE item_id='item-a'`)
		return err
	})
	steps := &workThenJudgeNormalFailSteps{gitLeanSteps: base, rejectAttempts: 1}
	l.cfg.Steps = steps

	result := &LoopResult{}
	for i := 0; i < 6 && len(steps.runs) < 2; i++ {
		if _, err := l.pass(context.Background(), result); err != nil {
			t.Fatal(err)
		}
		drainOwned(t, l, result)
	}
	if len(steps.runs) != 2 || steps.runs[0].NodeID != "work" || steps.runs[1].NodeID != "judge" {
		t.Fatalf("after attempt 1 runs = %+v, want [work judge]", steps.runs)
	}
	workRun := steps.runs[0]
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return flowgraph.WriteNodeSession(tx, flowgraph.NodeSessionBinding{
			ItemID:            "item-a",
			NodeID:            "work",
			Seat:              workRun.Seat,
			Backend:           workRun.Backend,
			Route:             workRun.Route(),
			SessionID:         "session-work",
			LastRunID:         workRun.RunID,
			TranscriptLocator: "work-round-one.log",
			UpdatedAt:         1,
		})
	})

	for i := 0; i < 12 && len(steps.workBriefs) < 2; i++ {
		if _, err := l.pass(context.Background(), result); err != nil {
			t.Fatal(err)
		}
		drainOwned(t, l, result)
	}
	if len(steps.workBriefs) < 2 || len(steps.runs) < 3 {
		t.Fatalf("attempt 2 did not dispatch: briefs=%d runs=%+v", len(steps.workBriefs), steps.runs)
	}
	if steps.runs[2].SessionTurn {
		t.Fatalf("attempt 2 was a delta-only session turn after a judge refusal: %+v", steps.runs[2])
	}
	if !strings.Contains(steps.workBriefs[1], "Finding 1: tools/item-a/result.txt is missing required validation.") {
		t.Fatalf("attempt 2 work brief suppressed judge findings behind a session binding:\n%s", steps.workBriefs[1])
	}
}

func TestWorkThenJudgeFailVerdictRejectsDoneFooter(t *testing.T) {
	report := "**Verdict: FAIL**\n\n- Blocker 1: missing edge-case test.\n\nRESULT: done\n"
	exit0 := 0
	rec := run.Record{
		State:    run.StateExited,
		ExitCode: &exit0,
		EndCause: run.EndNormalExit,
		StatedEnding: run.ResolveStatedEnding(run.StatedEndingInput{
			Capability: run.EndingFooter,
			State:      run.StateExited,
			EndCause:   run.EndNormalExit,
			ExitCode:   &exit0,
			ReportBody: report,
		}),
	}
	d := Decision{Workflow: &Workflow{Name: "work-then-judge"}}
	stage := WorkflowStage{Kind: "agent", ID: "judge"}
	if !isWorkThenJudgeRejected(d, stage, rec, report, "", "done", false) {
		t.Fatal("Verdict: FAIL with RESULT: done was accepted for gate or landing")
	}
}

type workThenJudgeContradictionSteps struct {
	*gitLeanSteps
	mu          sync.Mutex
	judgeCalls  int
	workBriefs  []string
	judgeBriefs []string
}

func (s *workThenJudgeContradictionSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	s.mu.Lock()
	s.runs = append(s.runs, req)
	s.mu.Unlock()

	target := filepath.Join(s.f.laneRoot, req.LaneID, WorktreeDir)
	briefRaw, _ := os.ReadFile(filepath.Join(s.f.laneRoot, req.LaneID, BriefFile))
	report := "RESULT: done\n"
	switch req.NodeID {
	case "work":
		s.mu.Lock()
		s.firstHead = runGit(s.t, target, "rev-parse", "HEAD")
		s.workBriefs = append(s.workBriefs, string(briefRaw))
		n := len(s.workBriefs)
		s.mu.Unlock()
		if err := os.MkdirAll(filepath.Join(target, "tools/item-a"), 0o755); err != nil {
			return run.Record{}, "", err
		}
		writeForkFile(s.t, filepath.Join(target, "tools/item-a/result.txt"), fmt.Sprintf("built-v%d\n", n))
		runGit(s.t, target, "add", ".")
		runGit(s.t, target, "commit", "-qm", fmt.Sprintf("build attempt %d", n))
	case "judge":
		s.mu.Lock()
		s.judgeCalls++
		call := s.judgeCalls
		s.judgeBriefs = append(s.judgeBriefs, string(briefRaw))
		s.mu.Unlock()
		if call == 1 {
			report = "# run report\n\nexit code: 0\ncomplete: yes\nresult: done\n\n---\n# Judge Review\n\n**Verdict: CHANGES REQUESTED — 1 blocker**\n\n- Blocker 1: missing edge-case test.\n\nRESULT: done\n"
		} else {
			report = "**Verdict: APPROVE**\n\nLooks good.\n\nRESULT: done\n"
		}
	default:
		return run.Record{}, "", fmt.Errorf("unexpected node %q in work-then-judge", req.NodeID)
	}

	path := filepath.Join(s.f.laneRoot, req.LaneID, "report-"+req.RunID+".md")
	if err := os.WriteFile(path, []byte(report), 0o644); err != nil {
		return run.Record{}, "", err
	}
	exit0 := 0
	rec := run.Record{
		RunID:        req.RunID,
		ItemID:       req.ItemID,
		LaneID:       req.LaneID,
		Backend:      req.Backend,
		State:        run.StateExited,
		ExitCode:     &exit0,
		EndCause:     run.EndNormalExit,
		StartedAt:    "2026-11-15T00:00:00Z",
		FinishedAt:   "2026-11-15T00:00:00Z",
		StatedEnding: run.ResolveStatedEnding(run.StatedEndingInput{Capability: run.EndingFooter, State: run.StateExited, EndCause: run.EndNormalExit, ExitCode: &exit0, ReportBody: report}),
		ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: path}},
	}
	st, err := store.Open(ctx, s.f.storePath, true)
	if err != nil {
		return rec, report, err
	}
	defer st.Close()
	err = st.WriteTx(ctx, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	return rec, report, err
}
