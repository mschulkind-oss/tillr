package drain

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/contextdag"
	"github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const evaluatorWorkflow = `{"name":"scout-then-build","version":1,"stages":[{"id":"work","kind":"agent","seat":"build","access":"write"},{"id":"second","kind":"agent","seat":"build","access":"write"},{"id":"evaluate","kind":"agent","seat":"review","access":"read_only","judge_classes":["verification-only"]}],"edges":[{"from_node":"work","to_node":"second"},{"from_node":"second","to_node":"evaluate"}],"exit":{"requires_nodes":["work","second","evaluate"],"evaluator_slot":"evaluate"}}`

func TestWorkflowEvaluatorValidation(t *testing.T) {
	for _, tc := range []struct{ name, old, replacement, rule string }{
		{"access", `"seat":"review","access":"read_only"`, `"seat":"review","access":"write"`, "workflow-evaluator-access"},
		{"order", `{"from_node":"second","to_node":"evaluate"}`, `{"from_node":"work","to_node":"evaluate"}`, "workflow-evaluator-order"},
		{"required", `"requires_nodes":["work","second","evaluate"]`, `"requires_nodes":["work","second"]`, "workflow-evaluator-required"},
		{"valid", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, l, _ := workflowLoopFixture(t, "")
			l.cfg.Policy.Seats["review"] = "reviewer"
			l.cfg.Policy.Backends["reviewer"] = Backend{Adapter: "fixture"}
			raw := evaluatorWorkflow
			if tc.old != "" {
				raw = strings.Replace(raw, tc.old, tc.replacement, 1)
			}
			path := filepath.Join(f.root, "config/tillr/workflows/scout-then-build@v1.json")
			writeForkFile(t, path, raw)
			_, err := loadWorkflow(f.root, "scout-then-build@v1", l.cfg.Policy)
			var out bytes.Buffer
			ok := CheckWorkflows(f.root, path, &out)
			if tc.rule == "" {
				if err != nil || !ok {
					t.Fatalf("loader %v; check %s", err, out.String())
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.rule) || ok || !strings.Contains(out.String(), tc.rule) {
				t.Fatalf("loader %v; check %s; want %s", err, out.String(), tc.rule)
			}
		})
	}
}

func TestWorkflowEvaluatorFailedStartHoldsItsBackend(t *testing.T) {
	f, l, s := judgeRouteFixture(t, "pass")
	l.cfg.Steps = failingJudgeSteps{s}
	l.cfg.Policy.Backends["alternate"] = l.cfg.Policy.Backends["reviewer"]
	l.cfg.Policy.SeatLists = map[string][]string{"review": {"reviewer", "alternate"}}
	writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/scout-then-build@v1.json"), evaluatorWorkflow)
	runGit(t, f.root, "add", "config/tillr/workflows")
	runGit(t, f.root, "commit", "-qm", "evaluator workflow")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET workflow='scout-then-build@v1' WHERE item_id='item-a'`)
		return err
	})
	result := &LoopResult{}
	for i := 0; i < 8; i++ {
		graphPass(t, l, result)
	}
	d := decisionFor(t, l, "item-a").decision
	if d.Action != ActionHold || d.Reason != ReasonBackendClosed || d.DeferredBy != "reviewer" || len(s.runs) != 3 {
		t.Fatalf("evaluator did not hold on reviewer: %+v; runs: %+v", d, s.runs)
	}
	if err := ProbeBackend(context.Background(), f.storePath, f.root, "reviewer", []string{"/bin/true"}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		graphPass(t, l, result)
	}
	if len(s.runs) != 4 || s.runs[3].NodeID != "evaluate" || s.runs[3].Backend != "reviewer" {
		t.Fatalf("evaluator not restarted on reviewer: %+v", s.runs)
	}
}

func TestWorkflowEvaluatorJudgeClassesValidation(t *testing.T) {
	const declaration = `,"judge_classes":["verification-only"]`
	for _, tc := range []struct {
		name, replacement string
		want              []string
	}{
		{"absent", "", nil},
		{"null", `,"judge_classes":null`, nil},
		{"empty", `,"judge_classes":[]`, nil},
		{"string", `,"judge_classes":"verification-only"`, nil},
		{"number", `,"judge_classes":1`, nil},
		{"boolean", `,"judge_classes":true`, nil},
		{"object", `,"judge_classes":{}`, nil},
		{"non-string-entry", `,"judge_classes":["verification-only",1]`, nil},
		{"null-entry", `,"judge_classes":[null]`, nil},
		{"duplicate", `,"judge_classes":["verification-only","verification-only"]`, nil},
		{"owner-only", `,"judge_classes":["owner-only"]`, nil},
		{"owner-with-verification", `,"judge_classes":["verification-only","owner-only"]`, nil},
		{"unknown", `,"judge_classes":["unknown"]`, nil},
		{"empty-entry", `,"judge_classes":[""]`, nil},
		{"verification-only", declaration, []string{"verification-only"}},
		{"red-gate-triage", `,"judge_classes":["red-gate-triage"]`, []string{"red-gate-triage"}},
		{"direction", `,"judge_classes":["direction"]`, []string{"direction"}},
		{"all-classes", `,"judge_classes":["direction","verification-only","red-gate-triage"]`, []string{"direction", "verification-only", "red-gate-triage"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, l, _ := workflowLoopFixture(t, "")
			l.cfg.Policy.Seats["review"] = "reviewer"
			l.cfg.Policy.Backends["reviewer"] = Backend{Adapter: "fixture"}
			raw := strings.Replace(evaluatorWorkflow, declaration, tc.replacement, 1)
			path := filepath.Join(f.root, "config/tillr/workflows/scout-then-build@v1.json")
			writeForkFile(t, path, raw)
			_, decodeErr := decodeWorkflow([]byte(raw), "scout-then-build@v1")
			w, err := loadWorkflow(f.root, "scout-then-build@v1", l.cfg.Policy)
			var out bytes.Buffer
			ok := CheckWorkflows(f.root, path, &out)
			if tc.want == nil {
				const rule = "workflow-evaluator-judge-classes"
				if decodeErr == nil || !strings.Contains(decodeErr.Error(), rule) || err == nil || !strings.Contains(err.Error(), rule) || ok || !strings.Contains(out.String(), rule) {
					t.Fatalf("decode %v; loader %v; check %s; want %s", decodeErr, err, out.String(), rule)
				}
				return
			}
			if decodeErr != nil || err != nil || !ok {
				t.Fatalf("decode %v; loader %v; check %s", decodeErr, err, out.String())
			}
			for _, stage := range w.Stages {
				if stage.ID == "evaluate" && !reflect.DeepEqual(stage.JudgeClasses, tc.want) {
					t.Fatalf("classes %v, want %v", stage.JudgeClasses, tc.want)
				}
			}
		})
	}
}

func TestWorkflowEvaluatorJudgeRoute(t *testing.T) {
	if testing.Short() {
		t.Skip("heavy multi-lane/integration stress test; run without -short")
	}
	for _, mode := range []string{"pass", "mechanical", "not-done", "defective-mismatch"} {
		t.Run(mode, func(t *testing.T) {
			f, l, s := judgeRouteFixture(t, mode)
			if mode == "defective-mismatch" {
				s.entries = []item.JudgeEntry{{
					CriterionID: "c1", CriterionHash: item.CriterionHash("the first criterion of item-a"),
					Verdict: item.VerdictDefective, ClaimClass: item.ClaimVerification,
					Reason: "the candidate lost data", Evidence: []string{"diff:candidate.diff"},
				}}
			}
			writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/scout-then-build@v1.json"), evaluatorWorkflow)
			runGit(t, f.root, "add", "config/tillr/workflows")
			runGit(t, f.root, "commit", "-qm", "evaluator workflow")
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE items SET workflow='scout-then-build@v1' WHERE item_id='item-a'`)
				return err
			})
			s.afterLand = func() {
				fixtureRead(t, f, func(r *store.Reader) error {
					var n int
					err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind='item.verdict'`).Scan(&n)
					if n != 0 {
						t.Errorf("verdicts recorded before landing: %d", n)
					}
					return err
				})
			}
			result := &LoopResult{}
			for i := 0; i < 12; i++ {
				if _, err := l.pass(context.Background(), result); err != nil {
					t.Fatal(err)
				}
				drainOwned(t, l, result)
				if mode == "not-done" && len(s.order) == 3 {
					break
				}
			}
			want := []string{"worker", "worker", "judge"}
			if mode == "pass" || mode == "mechanical" {
				want = append(want, "gate", "landing")
			}
			if !reflect.DeepEqual(s.order, want) {
				t.Fatalf("order %v, want %v", s.order, want)
			}
			{
				raw, err := os.ReadFile(filepath.Join(RunDir(f.root, s.runs[2].RunID), judgeReceiptFile))
				if err != nil {
					t.Fatal(err)
				}
				var receipt JudgeReceipt
				if err := json.Unmarshal(raw, &receipt); err != nil {
					t.Fatal(err)
				}
				if len(receipt.Writers) != 2 {
					t.Fatalf("writers %+v", receipt.Writers)
				}
				for i, writer := range receipt.Writers {
					if writer.RunID != s.runs[i].RunID || writer.SessionID == "" || writer.Route != s.runs[i].Route() {
						t.Errorf("writer provenance %+v", writer)
					}
				}
				if receipt.Request.RunID != s.runs[2].RunID || receipt.Request.NodeID != "evaluate" {
					t.Errorf("evaluator provenance %+v", receipt.Request)
				}
			}
			if s.mechanical != 0 {
				t.Errorf("mechanical verdicts %d", s.mechanical)
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				var n int
				if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind='item.verdict'`).Scan(&n); err != nil {
					return err
				}
				expected := 0
				if mode == "pass" || mode == "mechanical" {
					expected = 1
				}
				if n != expected {
					t.Errorf("verdicts %d, want %d", n, expected)
				}
				if expected == 1 {
					var actor string
					if err := r.QueryRow(`SELECT json_extract(payload,'$.judged_actor') FROM events WHERE kind='item.verdict'`).Scan(&actor); err != nil {
						return err
					}
					for _, req := range s.runs[:2] {
						if !strings.Contains(actor, req.RunID) {
							t.Errorf("writer missing from %s", actor)
						}
					}
				}
				return nil
			})
			if mode == "defective-mismatch" && result.RefusedSteps[ReasonJudgeDefectiveMismatch] != 1 {
				t.Errorf("verifier refusals: %v", result.RefusedSteps)
			}
			reason := map[string]string{"not-done": ReasonReturned, "defective-mismatch": ReasonJudgeDefectiveMismatch}[mode]
			if reason != "" {
				found := false
				for _, p := range mustPlan(t, l) {
					if p.decision.ItemID == "item-a" {
						found = true
						if p.decision.Reason != reason || (mode == "defective-mismatch" && p.decision.Action != ActionHold) {
							t.Errorf("decision %s / %s, want %s", p.decision.Action, p.decision.Reason, reason)
						}
					}
				}
				if !found {
					t.Errorf("missing planner decision for item-a; want %s", reason)
				}
			}
		})
	}
}

func TestWorkflowEvaluatorRefusesWriterRun(t *testing.T) {
	f, l, s, c := prepareJudgeCandidate(t, "pass")
	req := l.cfg.Policy.Request(c.ItemID, c.LaneID, c.RunID, "reviewer")
	c.Workflow = "scout-then-build@v1"
	req.NodeID, req.Workflow = "evaluate", c.Workflow
	c.Evaluator = req
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE workflow_selections SET workflow=?,graph=? WHERE item_id=?`, c.Workflow, evaluatorWorkflow, c.ItemID)
		return err
	})
	c.Writers = []JudgeWriter{{NodeID: "work", RunID: c.RunID, SessionID: "writer-session", Backend: "fixture", Route: "fixture"}}
	// The first judge shares the work's run, so its verdict is refused as self-judging.
	// The one retry runs under a distinct run and session and its verdict is accepted.
	checked, ok, err := l.judgeCandidate(context.Background(), c, &LoopResult{})
	if err != nil || !ok {
		t.Fatalf("same-run evaluator not retried to an accepted verdict: %v %v", ok, err)
	}
	if runs := judgeRunsOf(s); len(runs) != 2 || runs[0] == runs[1] {
		t.Fatalf("want a refused judge run then one distinct retry, got %v", runs)
	}
	if checked.Judge == nil || !checked.Judge.SelfJudgeRetried {
		t.Fatal("accepted judgment does not record the self-judging retry")
	}
	if s.gates != 0 {
		t.Fatal("judging ran the gate")
	}
}

func TestWorkflowEvaluatorBranchesAndAuthority(t *testing.T) {
	if testing.Short() {
		t.Skip("heavy multi-lane/integration stress test; run without -short")
	}
	for _, mode := range []string{"skipped", "expired", "writerless", "later-reader", "nested"} {
		t.Run(mode, func(t *testing.T) {
			f, l, s := judgeRouteFixture(t, "mechanical")
			raw := evaluatorWorkflow
			switch mode {
			case "skipped":
				raw = strings.Replace(raw, `"from_node":"work","to_node":"second"`, `"from_node":"work","to_node":"second","when_outcome":"fail"`, 1)
				raw = strings.Replace(raw, `"requires_nodes":["work","second","evaluate"]`, `"requires_nodes":["work","evaluate"]`, 1)
				raw = strings.Replace(raw, `"edges":[`, `"edges":[{"from_node":"work","to_node":"evaluate"},`, 1)
			case "expired":
				at := l.cfg.Now()
				s.afterJudge = func() { l.cfg.Now = func() time.Time { return at.Add(2 * time.Hour) } }
			case "writerless":
				raw = strings.Replace(raw, `"access":"write"`, `"access":"read_only"`, -1)
				raw = strings.Replace(raw, `"exit":{`, `"exit":{"requires_candidate":"no_commit",`, 1)
				s.readOnlyRuns = map[string]bool{"run-item-a-a1-n1": true, "run-item-a-a1-n2": true}
			case "later-reader":
				raw = strings.Replace(raw, `"stages":[`, `"stages":[{"id":"observe","kind":"agent","seat":"build","access":"read_only"},`, 1)
				raw = strings.Replace(raw, `"edges":[`, `"edges":[{"from_node":"evaluate","to_node":"observe"},`, 1)
				raw = strings.Replace(raw, `"requires_nodes":[`, `"requires_nodes":["observe",`, 1)
				s.readOnlyRuns = map[string]bool{"run-item-a-a1-n4": true}
			case "nested":
				inner := strings.Replace(raw, `"name":"scout-then-build"`, `"name":"inner"`, 1)
				writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/inner@v1.json"), inner)
				raw = `{"name":"scout-then-build","version":1,"stages":[{"id":"nested","kind":"workflow","workflow":"inner@v1"}],"edges":[]}`
			}
			writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/scout-then-build@v1.json"), raw)
			runGit(t, f.root, "add", "config/tillr/workflows")
			runGit(t, f.root, "commit", "-qm", "evaluator workflow")
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE items SET workflow='scout-then-build@v1' WHERE item_id='item-a'`)
				return err
			})
			result := &LoopResult{}
			for i := 0; i < 14; i++ {
				if _, err := l.pass(context.Background(), result); err != nil {
					t.Fatal(err)
				}
				drainOwned(t, l, result)
			}
			expectedRuns := 3
			if mode == "skipped" {
				expectedRuns = 2
			}
			if mode == "later-reader" {
				expectedRuns = 4
			}
			if len(s.runs) != expectedRuns {
				t.Fatalf("runs %v", s.runs)
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				var state string
				err := r.QueryRow(`SELECT state FROM items WHERE item_id='item-a'`).Scan(&state)
				if state != StateLanded {
					t.Errorf("unsettled graph state %s", state)
				}
				return err
			})
			if mode == "writerless" {
				if s.gates != 0 {
					t.Fatal("no-commit graph gated")
				}
			} else if s.gates != 1 {
				t.Fatalf("gate count %d; order %v", s.gates, s.order)
			}
		})
	}
}

func TestWorkflowEvaluatorProposalKeepsSlot(t *testing.T) {
	w := &Workflow{Name: "scout-then-build", Version: 1, Stages: []WorkflowStage{{ID: "propose", Kind: "agent", Access: "read_only"}, {ID: "target", Kind: "agent", Access: "write"}}, Edges: []WorkflowEdge{{From: "propose", To: "target"}}}
	inner, err := decodeWorkflow([]byte(evaluatorWorkflow), "scout-then-build@v1")
	if err != nil {
		t.Fatal(err)
	}
	next, err := replaceProposalGraph(w, "target", inner)
	if err != nil {
		t.Fatal(err)
	}
	if evaluatorSlot(next) != "target/evaluate" {
		t.Fatalf("replacement lost evaluator: %+v", next.Exit)
	}
	if err := validateEvaluator(next); err != nil {
		t.Fatal(err)
	}
	for _, stage := range next.Stages {
		if stage.ID == evaluatorSlot(next) && !reflect.DeepEqual(stage.JudgeClasses, []string{item.ClaimVerification}) {
			t.Fatalf("replacement evaluator lost its classes: %+v", stage)
		}
	}

	// Replacing a writer in a graph that already has an evaluator cannot widen
	// or remove that evaluator's reviewed classes.
	outer, err := decodeWorkflow([]byte(evaluatorWorkflow), "scout-then-build@v1")
	if err != nil {
		t.Fatal(err)
	}
	outer.Stages[2].JudgeClasses = []string{item.ClaimVerification, item.ClaimDirection}
	replacement := &Workflow{Stages: []WorkflowStage{{ID: "writer", Kind: "agent", Access: "write"}}}
	revised, err := replaceProposalGraph(outer, "second", replacement)
	if err != nil {
		t.Fatal(err)
	}
	if got := evaluatorSlot(revised); got != "evaluate" {
		t.Fatalf("replacement changed the outer evaluator to %q", got)
	}
	for _, stage := range revised.Stages {
		if stage.ID == "evaluate" && !reflect.DeepEqual(stage.JudgeClasses, outer.Stages[2].JudgeClasses) {
			t.Fatalf("replacement changed outer classes: %+v", stage)
		}
	}

	f, _, _ := judgeRouteFixture(t, "mechanical")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		const ref = "scout-then-build@v1"
		d := Decision{ItemID: "item-a", SelectedWorkflow: ref, WorkflowSource: "block", Workflow: w, Attempt: 1}
		if err := recordWorkflowSelection(tx, d); err != nil {
			return err
		}
		d.Workflow, d.Attempt = next, 2
		if err := recordWorkflowSelection(tx, d); err != nil {
			return err
		}
		binding, err := item.ReadEvaluatorBinding(tx.Reader(), d.ItemID)
		if err != nil {
			return err
		}
		if binding.EvaluatorNode != "target/evaluate" {
			t.Fatalf("wrong selected evaluator after replacement: %+v", binding)
		}
		d.Workflow, d.Attempt = w, 3
		if err := recordWorkflowSelection(tx, d); err != nil {
			return err
		}
		if binding, err := item.ReadEvaluatorBinding(tx.Reader(), d.ItemID); err != nil {
			return err
		} else if binding.EvaluatorNode != "" {
			t.Fatalf("an earlier attempt's replacement widened the pinned selection: %+v", binding)
		}
		return nil
	})
}

func TestWorkflowEvaluatorHoldCleanupReplay(t *testing.T) {
	f, l, s := judgeRouteFixture(t, "not-done")
	writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/scout-then-build@v1.json"), evaluatorWorkflow)
	runGit(t, f.root, "add", "config/tillr/workflows")
	runGit(t, f.root, "commit", "-qm", "evaluator workflow")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET workflow='scout-then-build@v1' WHERE item_id='item-a'`)
		return err
	})
	result := &LoopResult{}
	for i := 0; i < 10; i++ {
		if _, err := l.pass(context.Background(), result); err != nil {
			t.Fatal(err)
		}
		drainOwned(t, l, result)
		if len(s.order) == 3 {
			break
		}
	}
	var d Decision
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, history, err := readPendingHistory(tx.Reader())
		if err != nil {
			return err
		}
		work := *history[s.runs[2].RunID]
		work.Done = false
		d = work.Decision
		// Re-open only the examination to model a crash after cleanup but before its acknowledgement.
		return appendEffect(tx, dispatchStartedKind, d.RunRequest.RunID, work, l.cfg.Now())
	})
	handled, err := l.settleEvaluator(context.Background(), d, run.Record{RunID: d.RunRequest.RunID}, "", result)
	if err != nil || !handled {
		t.Fatalf("hold replay %v %v", handled, err)
	}
	if result.RefusedSteps[ReasonJudgeUnreadable] != 0 {
		t.Errorf("cleanup replay reapplied intake to reset tree: %+v", result.RefusedSteps)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		detail, err := judgeFailureDetail(r, d.ItemID, ReasonJudgeUnreadable)
		if detail != "" {
			t.Errorf("hold changed during cleanup replay: %s", detail)
		}
		return err
	})
	if head := runGit(t, f.root, "rev-parse", "refs/tillr/runs/"+d.RunRequest.RunID); head != s.workerHead {
		t.Errorf("pin %s, want %s", head, s.workerHead)
	}
	if len(s.runs) != 3 {
		t.Fatalf("repeated evaluator: %v", s.runs)
	}
}

func TestWorkflowEvaluatorRefusalReplayAfterClockAdvance(t *testing.T) {
	f, l, s := judgeRouteFixture(t, "not-done")
	writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/scout-then-build@v1.json"), evaluatorWorkflow)
	runGit(t, f.root, "add", "config/tillr/workflows")
	runGit(t, f.root, "commit", "-qm", "evaluator workflow")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET workflow='scout-then-build@v1' WHERE item_id='item-a'`)
		return err
	})
	result := &LoopResult{}
	for i := 0; i < 10 && len(s.order) < 3; i++ {
		graphPass(t, l, result)
	}
	if len(s.order) != 3 {
		t.Fatalf("runs: %v", s.order)
	}
	var d Decision
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, history, err := readPendingHistory(tx.Reader())
		if err != nil {
			return err
		}
		work := *history[s.runs[2].RunID]
		work.Done = false
		d = work.Decision
		if _, err := tx.Exec(`UPDATE node_runs SET outcome='running' WHERE run_id=?`, d.RunRequest.RunID); err != nil {
			return err
		}
		return appendEffect(tx, dispatchStartedKind, d.RunRequest.RunID, work, l.cfg.Now())
	})
	handled, err := l.settleEvaluator(context.Background(), d, run.Record{RunID: d.RunRequest.RunID}, "", result)
	if err != nil || !handled {
		t.Fatalf("replay: %v %v", handled, err)
	}
	if result.RefusedSteps[ReasonJudgeUnreadable] != 0 {
		t.Fatalf("replayed verdict turned unreadable: %+v", result.RefusedSteps)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var outcome string
		if err := r.QueryRow(`SELECT outcome FROM node_runs WHERE run_id=?`, d.RunRequest.RunID).Scan(&outcome); err != nil {
			return err
		}
		if outcome != "evaluated-fail" {
			t.Errorf("refusal not settled after clock advance: %s", outcome)
		}
		var n int
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND object_id=? AND json_extract(payload,'$.step')=?`, RefusalKind, d.RunRequest.RunID, RefusalVerifyNotDone).Scan(&n); err != nil {
			return err
		}
		if n != 1 {
			t.Errorf("refusals: %d", n)
		}
		return nil
	})
}

func TestWorkflowEvaluatorSingleVerdictReader(t *testing.T) {
	t.Parallel()
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	literals := 0
	constRefs := map[string]int{}
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		s := string(raw)
		literals += strings.Count(s, `"eval.output"`)
		if n := strings.Count(s, "evalOutputFile"); n > 0 {
			constRefs[path] = n
		}
	}
	if literals != 1 {
		t.Fatalf("eval.output literal references %d, want only evalOutputFile constant", literals)
	}
	// judge.go defines evalOutputFile, writes it into the judge brief, and resolves it in
	// judgeEvalOutputPath; ended_item_lane.go only lists it in preservedScratchFiles;
	// definition_already_fixed.go names it as the trunk claim's output path.
	if len(constRefs) != 3 || constRefs["judge.go"] != 4 || constRefs["ended_item_lane.go"] != 1 ||
		constRefs["definition_already_fixed.go"] != 1 {
		t.Fatalf("evalOutputFile references = %v, want only judge.go (4), ended_item_lane.go (1) and definition_already_fixed.go (1)", constRefs)
	}
}

func TestSettleAfterEndingCallFailureWithoutErrNoRows(t *testing.T) {
	f, l, _ := workflowLoopFixture(t, "")
	ctx := context.Background()
	var wf Workflow
	if err := json.Unmarshal([]byte(evaluatorWorkflow), &wf); err != nil {
		t.Fatal(err)
	}
	base := runGit(t, f.root, "rev-parse", "HEAD")
	runID := "run-item-a-a5-n2"
	lane := l.cfg.Lanes[0]
	laneDir := l.laneDirPath(lane)
	if err := os.MkdirAll(laneDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(RunDir(f.root, runID), 0755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(laneDir, BaseSHAFile), base+"\n")
	writeForkFile(t, filepath.Join(RunDir(f.root, runID), BaseSHAFile), base+"\n")
	writeForkFile(t, filepath.Join(l.laneTarget(lane), "work.txt"), "work\n")
	runGit(t, l.laneTarget(lane), "add", "work.txt")
	runGit(t, l.laneTarget(lane), "commit", "-qm", "work commit")
	head := runGit(t, l.laneTarget(lane), "rev-parse", "HEAD")

	d := Decision{
		ItemID:      "item-a",
		LaneID:      lane,
		Attempt:     5,
		Workflow:    &wf,
		NodeIndex:   1,
		NodeBaseSHA: base,
		Seat:        "build",
		RunRequest: &run.Request{
			RunID:   runID,
			ItemID:  "item-a",
			LaneID:  lane,
			Backend: "worker",
			Command: []string{"pi"},
		},
	}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		payload, err := json.Marshal(map[string]any{
			"run_id": runID,
			"tool":   "land",
			"error":  "There is no commit to offer: HEAD is still the staged base.",
			"count":  1,
		})
		if err != nil {
			return err
		}
		if _, err := tx.Append(event.Event{
			Kind:       run.EndingCallFailedKind,
			ObjectType: "run",
			ObjectID:   &runID,
			At:         l.cfg.Now().UTC(),
			Payload:    payload,
		}); err != nil {
			return err
		}
		return startNode(tx, d)
	})

	// attachWorkflowJudge must not return sql.ErrNoRows when the evaluator node_runs row is absent.
	cand := Candidate{ItemID: "item-a", LaneID: lane, RunID: runID, BaseSHA: base, HeadSHA: head}
	if err := l.attachWorkflowJudge(ctx, d, &cand); err != nil {
		t.Fatalf("attachWorkflowJudge with missing evaluator node_runs row: %v", err)
	}

	// Settling the run after run.ending-call-failed must not return sql.ErrNoRows or record settle-failed.
	code := 0
	rec := run.Record{
		RunID:    runID,
		ItemID:   "item-a",
		LaneID:   lane,
		Backend:  "worker",
		State:    run.StateExited,
		ExitCode: &code,
	}
	outcome := l.settle(ctx, d, rec, "RESULT: done\n", base, "tick-1", l.cfg.Now().UTC(), &LoopResult{}, &PassTiming{}, nil, false)
	if outcome.err != nil {
		t.Fatalf("settle after run.ending-call-failed returned error: %v", outcome.err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var faults int
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND json_extract(payload,'$.reason')=?`, itemFaultKind, ReasonSettleFailed).Scan(&faults); err != nil {
			return err
		}
		if faults != 0 {
			t.Fatalf("settle-failed faults = %d, want 0", faults)
		}
		return nil
	})
}

// A candidate whose judge receipt names no writers still has the writers the
// candidate itself carries: the receipt must not erase them, or the landing
// snapshot looks for a worker session in the evaluator's own run directory and
// holds candidate-record-incomplete.
func TestJudgeWriterRunKeepsCandidateWritersWhenReceiptHasNone(t *testing.T) {
	t.Parallel()
	c := Candidate{
		RunID:   "run-n3",
		Writers: []JudgeWriter{{NodeID: "work", RunID: "run-n2"}},
		Judge:   &JudgeReceipt{},
	}
	if got := judgeWriterRun(c); got != "run-n2" {
		t.Fatalf("judgeWriterRun = %q, want run-n2", got)
	}
	c.Judge = &JudgeReceipt{Writers: []JudgeWriter{{RunID: "run-n9"}}}
	if got := judgeWriterRun(c); got != "run-n9" {
		t.Fatalf("receipt writers should win when present: got %q", got)
	}
}

func TestWorkflowEvaluatorRecordedShimBypasses(t *testing.T) {
	f, l, _ := workflowLoopFixture(t, "")
	ctx := context.Background()
	var wf Workflow
	if err := json.Unmarshal([]byte(evaluatorWorkflow), &wf); err != nil {
		t.Fatal(err)
	}
	lane := l.cfg.Lanes[0]
	laneDir := l.laneDirPath(lane)
	if err := os.MkdirAll(laneDir, 0755); err != nil {
		t.Fatal(err)
	}
	base := runGit(t, f.root, "rev-parse", "HEAD")
	writeForkFile(t, filepath.Join(laneDir, BaseSHAFile), base+"\n")
	writeForkFile(t, filepath.Join(l.laneTarget(lane), "work.txt"), "work\n")
	runGit(t, l.laneTarget(lane), "add", "work.txt")
	runGit(t, l.laneTarget(lane), "commit", "-qm", "work commit")

	runs := []struct {
		nodeID string
		idx    int
		runID  string
	}{
		{"work", 0, "run-item-a-a1-n1"},
		{"second", 1, "run-item-a-a1-n2"},
	}
	for _, r := range runs {
		if err := os.MkdirAll(RunDir(f.root, r.runID), 0755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(RunDir(f.root, r.runID), SessionIDFile), "sess-"+r.runID+"\n")
		dec := Decision{
			ItemID:    "item-a",
			LaneID:    lane,
			Attempt:   1,
			Workflow:  &wf,
			NodeIndex: r.idx,
			Seat:      "build",
			RunRequest: &run.Request{
				RunID:      r.runID,
				ItemID:     "item-a",
				NodeID:     r.nodeID,
				LaneID:     lane,
				Backend:    "worker",
				WorkingDir: WorktreeDir,
			},
		}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if err := appendEffect(tx, dispatchStartedKind, r.runID, pendingWork{Decision: dec}, l.cfg.Now()); err != nil {
				return err
			}
			_, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES('item-a',1,?,?,'passed')`, r.nodeID, r.runID)
			return err
		})
	}

	evalDec := Decision{
		ItemID:    "item-a",
		LaneID:    lane,
		Attempt:   1,
		Workflow:  &wf,
		NodeIndex: 2,
		Seat:      "review",
		RunRequest: &run.Request{
			RunID:      "run-item-a-a1-n3",
			ItemID:     "item-a",
			NodeID:     "evaluate",
			LaneID:     lane,
			Backend:    "reviewer",
			WorkingDir: WorktreeDir,
		},
	}

	c, err := l.evaluatorCandidate(ctx, evalDec)
	if err != nil {
		t.Fatalf("evaluatorCandidate: %v", err)
	}
	if len(c.Producers) != 2 || len(c.Writers) != 2 {
		t.Fatalf("producers=%+v writers=%+v, want 2 each", c.Producers, c.Writers)
	}
	if got := stagedBrief(t, l, c, evalDec.RunRequest.RunID); !strings.Contains(got, "## Recorded shim bypasses\n\n(none)") {
		t.Fatalf("evaluator brief lacks (none) section:\n%s", got)
	}

	logs := map[string]string{
		runs[0].runID: `{"kind":"shim.refusal","tool":"go","rule":"whole-suite"}` + "\n" +
			`{"kind":"shim.bypass","run_id":"` + runs[0].runID + `","tool":"go","rule":"whole-suite","argv":["test","./..."],"target":"tools/tillr-drain","reason":"shard runner broken"}` + "\n",
		runs[1].runID: `{"kind":"shim.bypass","run_id":"` + runs[1].runID + `","tool":"git","rule":"push","argv":["push","origin"],"target":"/workspace/.git","reason":"second run reason"}` + "\n",
	}
	for id, body := range logs {
		writeForkFile(t, filepath.Join(RunDir(f.root, id), "shim-refusals.jsonl"), body)
	}

	c, err = l.evaluatorCandidate(ctx, evalDec)
	if err != nil {
		t.Fatalf("evaluatorCandidate: %v", err)
	}
	got := stagedBrief(t, l, c, evalDec.RunRequest.RunID)
	for _, want := range []string{
		"## Recorded shim bypasses",
		"run_id=" + runs[0].runID + " tool=go rule=whole-suite",
		`reason="shard runner broken"`,
		"run_id=" + runs[1].runID + " tool=git rule=push",
		`reason="second run reason"`,
		"shim_bypass_review",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("evaluator brief lacks %q", want)
		}
	}
	if strings.Contains(got, "## Recorded shim bypasses\n\n(none)") {
		t.Error("evaluator brief says (none) despite recorded bypasses")
	}
	if n := len(l.shimBypassesFor(c)); n != 2 {
		t.Fatalf("bypasses = %d, want 2 (refusals ignored)", n)
	}
}

func TestWorkflowEvaluatorMissingProducerSessionIDHoldsWithoutCrashLoop(t *testing.T) {
	f, l, s := judgeRouteFixture(t, "pass")
	writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/scout-then-build@v1.json"), evaluatorWorkflow)
	runGit(t, f.root, "add", "config/tillr/workflows")
	runGit(t, f.root, "commit", "-qm", "evaluator workflow")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET workflow='scout-then-build@v1' WHERE item_id='item-a'`)
		return err
	})

	result := &LoopResult{}
	// Run until both producer nodes ("work" and "second") have completed,
	// before the "evaluate" node runs.
	for i := 0; i < 10 && len(s.runs) < 2; i++ {
		graphPass(t, l, result)
	}
	if len(s.runs) != 2 {
		t.Fatalf("expected 2 producer runs before evaluation, got %d (%+v)", len(s.runs), s.runs)
	}
	// Wait for the second producer run to settle so the next pass dispatches "evaluate".
	for i := 0; i < 5; i++ {
		d := decisionFor(t, l, "item-a").decision
		if d.Action == ActionDispatch && d.RunRequest != nil && d.RunRequest.NodeID == "evaluate" {
			break
		}
		graphPass(t, l, result)
	}
	evaluateLane := ""
	if d := decisionFor(t, l, "item-a").decision; d.Action != ActionDispatch || d.RunRequest == nil || d.RunRequest.NodeID != "evaluate" {
		t.Fatalf("expected evaluate dispatch next, got %+v", d)
	} else {
		evaluateLane = d.LaneID
	}

	// Remove the first producer's session-id file before evaluation.
	if err := os.Remove(filepath.Join(RunDir(f.root, s.runs[0].RunID), SessionIDFile)); err != nil {
		t.Fatal(err)
	}

	// Running passes must not crash-loop the drain loop or start unrelated work.
	for i := 0; i < 3; i++ {
		if _, err := l.pass(context.Background(), result); err != nil {
			t.Fatalf("pass %d returned error (would crash-loop drain): %v", i+1, err)
		}
	}

	if len(s.runs) != 2 {
		t.Fatalf("expected no new runs after missing producer session-id, got %d (%+v)", len(s.runs), s.runs)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		fault, ok := faults["item-a"]
		if !ok || fault.Reason != ReasonCandidateRecordIncomplete {
			t.Fatalf("faults[item-a] = (%v, %+v), want %s", ok, fault, ReasonCandidateRecordIncomplete)
		}
		var state string
		if err := r.QueryRow(`SELECT state FROM lanes WHERE lane_id=?`, evaluateLane).Scan(&state); err != nil {
			return err
		}
		if state != "idle" {
			t.Fatalf("lanes[%s].state = %q, want idle (examination lease leaked)", evaluateLane, state)
		}
		return nil
	})
}

type evalOutputSteps struct {
	*judgeRouteSteps
	root string
}

func (s evalOutputSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	rec, log, err := s.judgeRouteSteps.Run(ctx, req)
	if req.NodeID == "evaluate" && err == nil {
		outDir := nodeOutputsDir(s.root, req.RunID)
		if mkErr := os.MkdirAll(outDir, 0o755); mkErr != nil {
			return rec, log, mkErr
		}
		if wErr := os.WriteFile(filepath.Join(outDir, "audio_verdict"), []byte(`{"ok":true}`), 0o644); wErr != nil {
			return rec, log, wErr
		}
	}
	if req.NodeID == "gate" && err == nil {
		return rec, "RESULT: done\n", nil
	}
	return rec, log, err
}

func TestSettleEvaluatorRecordsDeclaredNodeOutputs(t *testing.T) {
	f, l, s := judgeRouteFixture(t, "pass")
	l.cfg.Steps = evalOutputSteps{judgeRouteSteps: s, root: f.root}
	wf := `{"name":"eval-outputs","version":1,"stages":[{"id":"work","kind":"agent","seat":"build","access":"write"},{"id":"evaluate","kind":"agent","seat":"review","access":"read_only","judge_classes":["verification-only"],"outputs":{"audio_verdict":"json"}},{"id":"gate","kind":"agent","seat":"review","access":"read_only","inputs":{"audio_verdict":"json"}}],"edges":[{"from_node":"work","to_node":"evaluate"},{"from_node":"evaluate","from_output":"audio_verdict","to_node":"gate","to_input":"audio_verdict"}],"exit":{"requires_nodes":["work","evaluate","gate"],"evaluator_slot":"evaluate"}}`
	writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/eval-outputs@v1.json"), wf)
	runGit(t, f.root, "add", "config/tillr")
	runGit(t, f.root, "commit", "-qm", "eval outputs workflow")

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET workflow='eval-outputs@v1' WHERE item_id='item-a'`)
		return err
	})

	result := &LoopResult{}
	for i := 0; i < 8; i++ {
		graphPass(t, l, result)
	}

	fixtureRead(t, f, func(r *store.Reader) error {
		var count int
		if err := r.QueryRow(`SELECT COUNT(*) FROM node_artifacts WHERE item_id='item-a' AND node_id='evaluate' AND name='audio_verdict'`).Scan(&count); err != nil {
			return err
		}
		if count != 1 {
			t.Fatalf("node_artifacts count for evaluate.audio_verdict = %d, want 1", count)
		}
		var gateRuns int
		if err := r.QueryRow(`SELECT COUNT(*) FROM node_runs WHERE item_id='item-a' AND node_id='gate'`).Scan(&gateRuns); err != nil {
			return err
		}
		if gateRuns < 1 {
			t.Fatalf("node_runs count for gate = %d, want >= 1 (gate staged and dispatched)", gateRuns)
		}
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if fault, ok := faults["item-a"]; ok && fault.Reason == ReasonStageFailed {
			t.Fatalf("unexpected stage-failed fault on item-a: %+v", fault)
		}
		return nil
	})
}

func TestPilotSpikeContext(t *testing.T) {
	for _, tc := range []struct{ mode, childResult, want string }{
		{"research", "answer", "answered"}, {"measurement", "answer", "answered"}, {"measurement", "escape", "refused"},
		{"research", "stale", "missing"}, {"research", "missing", "missing"},
		{"research", "refusal", "refused"}, {"research", "timeout", "timed-out"}, {"research", "failure", "failed"},
	} {
		t.Run(tc.mode+"/"+tc.childResult, func(t *testing.T) {
			f, l, base := workflowLoopFixtureWithLanes(t, 1, "")
			l.cfg.Policy.Seats["design"] = "fixture"
			catalog, err := policy.LoadSeatCatalog("../../..")
			if err != nil || catalog == nil {
				t.Fatalf("seat catalog: %v", err)
			}
			l.cfg.Policy.SeatContracts = catalog.Contracts
			raw := `{"name":"scout-then-build","version":1,"stages":[{"id":"design","kind":"agent","seat":"design","access":"write","write_scope":["docs/design/"],"ending":"report","seat_fit":{"version":1,"tools":["read","edit"],"output":"design-or-spike","proof":["sources","decisions"]}}],"edges":[],"exit":{"requires_nodes":["design"],"requires_candidate":"no_commit"}}`
			writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/scout-then-build@v1.json"), raw)
			runGit(t, f.root, "add", ".")
			runGit(t, f.root, "commit", "-qm", "pilot designer")
			trunk := runGit(t, f.root, "rev-parse", "HEAD")
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE items SET allowed_paths='["docs/design/"]' WHERE item_id='item-a'; UPDATE items SET state='closed' WHERE item_id='item-b'`)
				return err
			})
			steps := &pilotSpikeSteps{workflowSteps: base, mode: tc.mode, childResult: tc.childResult}
			l.cfg.Steps = steps
			result := &LoopResult{}
			for i := 0; i < 10 && steps.wakes == 0; i++ {
				graphPass(t, l, result)
			}
			if steps.children != 1 || steps.wakes != 1 {
				t.Fatalf("runs: child=%d designer wake=%d; plan: %+v", steps.children, steps.wakes, mustPlan(t, l))
			}
			for i := 0; i < 2; i++ {
				graphPass(t, l, result)
			}
			if steps.children != 1 || steps.wakes != 1 {
				t.Fatalf("replayed child/wake: %d/%d", steps.children, steps.wakes)
			}
			if got := runGit(t, f.root, "rev-parse", "HEAD"); got != trunk {
				t.Fatalf("spike changed trunk: %s / %s", got, trunk)
			}
			var episode, child, outcome, rawRef string
			var childLandings, wakeEvents int
			if err := l.readStore(context.Background(), func(r *store.Reader) error {
				if err := r.QueryRow(`SELECT episode_id,child_id,outcome,reentry_evidence FROM recovery_episodes WHERE slot=?`, spikeSlot).Scan(&episode, &child, &outcome, &rawRef); err != nil {
					return err
				}
				if err := r.QueryRow(`SELECT COUNT(*) FROM landings WHERE item_id=? AND result='landed'`, child).Scan(&childLandings); err != nil {
					return err
				}
				return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND object_id=? AND json_extract(payload,'$.outcome')!='awaiting'`, recoveryEpisodeKind, episode).Scan(&wakeEvents)
			}); err != nil {
				t.Fatal(err)
			}
			if outcome != tc.want || childLandings != 0 || wakeEvents != 1 {
				t.Fatalf("outcome=%s, landed=%d, wakes=%d; want %s, 0, 1", outcome, childLandings, wakeEvents, tc.want)
			}
			if !strings.Contains(steps.brief, episode) {
				t.Fatalf("designer got no episode reference: %s", steps.brief)
			}
			if outcome != "answered" {
				if !strings.Contains(steps.brief, "Outcome: "+outcome) || strings.Contains(steps.brief, "Read result:") {
					t.Fatalf("wrong designer brief: %s", steps.brief)
				}
				return
			}
			var ref contextdag.SpikeReference
			if err := json.Unmarshal([]byte(rawRef), &ref); err != nil {
				t.Fatal(err)
			}
			snap, file, err := contextdag.NewStore(f.root).SpikeResultPath(ref)
			if err != nil || snap.Params["run"] != steps.childRun || snap.Params["child"] != child || snap.Params["contract_version"] != "1" || snap.BaseSHA != strings.TrimSpace(trunk) || !strings.Contains(snap.Body, "fixture evidence") {
				t.Fatalf("spike provenance: %+v %v", snap, err)
			}
			ctx := context.Background()
			var slices []string
			fixtureWrite(t, f, func(tx *store.Tx) error {
				for _, title := range []string{"slice one", "slice two"} {
					filed, err := item.FileRequest(ctx, tx, item.RequestFiling{Title: title, Words: []byte("Build " + title), Ordinary: true, Destination: item.Destination{To: "last"}, By: "tillr-drain", Via: "tillr-drain", At: l.cfg.Now()})
					if err != nil {
						return err
					}
					var payload struct {
						ItemID string `json:"item_id"`
					}
					if err := json.Unmarshal(filed.Payload, &payload); err != nil {
						return err
					}
					slices = append(slices, payload.ItemID)
					if err := item.AddDerivedFromEdge(ctx, tx, payload.ItemID, "item-a"); err != nil {
						return err
					}
				}
				return nil
			})
			for _, id := range slices {
				brief, err := spikeBriefForStage(context.Background(), f.storePath, f.root, id, "slice-run", "build")
				if err != nil || !strings.Contains(brief, file) || strings.Contains(brief, "fixture evidence") {
					t.Fatalf("slice %s did not reuse reference: %s %v", id, brief, err)
				}
			}
		})
	}
}

type pilotSpikeSteps struct {
	*workflowSteps
	mode, childResult, brief, childRun string
	wakes, children                    int
}

func (s *pilotSpikeSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	report := "RESULT: done\n"
	state, code := run.StateExited, 0
	question := "Which fence owns the prototype?"
	switch {
	case req.Seat == "spike":
		s.children++
		s.childRun = req.RunID
		wantAccess := run.AccessReadOnly
		if s.mode == "measurement" {
			wantAccess = run.AccessWrite
		}
		access, err := os.ReadFile(filepath.Join(s.f.laneRoot, req.LaneID, run.AccessFile))
		if err != nil {
			return run.Record{}, "", err
		}
		if strings.TrimSpace(string(access)) != wantAccess || req.TimeoutMS > int(spikeTimeout.Milliseconds()) {
			s.t.Errorf("spike access=%s (want %s), timeout=%d", access, wantAccess, req.TimeoutMS)
		}
		if s.mode == "measurement" {
			target := filepath.Join(s.f.laneRoot, req.LaneID, WorktreeDir)
			file := "prototype.txt"
			if s.childResult == "escape" {
				file = "other.txt"
			}
			writeForkFile(s.t, filepath.Join(target, file), "not parent work")
			runGit(s.t, target, "add", file)
			runGit(s.t, target, "commit", "-qm", "measurement prototype")
		}
		switch s.childResult {
		case "stale", "answer", "escape":
			if s.childResult == "stale" {
				question = "A different question?"
			}
			raw, _ := json.Marshal(contextdag.SpikeResult{Question: question, Summary: "bounded result", Sources: []string{"fixture evidence"}, Limits: "one fixture only"})
			writeForkFile(s.t, filepath.Join(nodeOutputsDir(s.f.root, req.RunID), spikeOutput), string(raw))
		case "refusal":
			report = "RESULT: blocked\n"
		case "timeout":
			state = run.StateTimedOut
			code = 1
		case "failure":
			report = "RESULT: failed\n"
			code = 1
		}
	case strings.HasSuffix(req.RunID, "-"+spikeRestart):
		s.wakes++
		raw, err := os.ReadFile(filepath.Join(s.f.laneRoot, req.LaneID, BriefFile))
		if err != nil {
			return run.Record{}, "", err
		}
		s.brief = string(raw)
	default:
		ask := spikeRequest{Version: 1, Mode: s.mode, Question: question, Method: "Inspect the boundary", Stop: "one source"}
		if s.mode == "measurement" {
			ask.Paths = []string{"prototype.txt"}
		}
		raw, _ := json.Marshal(ask)
		report = "SPIKE_REQUEST: " + string(raw) + "\n" + report
	}
	reportPath := filepath.Join(s.f.laneRoot, req.LaneID, "report.md")
	if err := os.WriteFile(reportPath, []byte(report), 0644); err != nil {
		return run.Record{}, "", err
	}
	rec := run.Record{RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: req.Backend, State: state, ExitCode: &code, StartedAt: "2026-11-15T00:00:00Z", FinishedAt: "2026-11-15T00:00:00Z", ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: reportPath}}}
	if state == run.StateTimedOut {
		rec.ExitCode = nil
		rec.EndCause = run.EndTimeLimit
	}
	db, err := store.Open(ctx, s.f.storePath, true)
	if err != nil {
		return rec, report, err
	}
	defer db.Close()
	err = db.WriteTx(ctx, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	return rec, report, err
}

type audibleDeliverSteps struct {
	*judgeRouteSteps
	root string
}

func (s audibleDeliverSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	if req.Backend == "command" {
		rec := run.Record{
			RunID:      req.RunID,
			ItemID:     req.ItemID,
			LaneID:     req.LaneID,
			Backend:    "command",
			State:      run.StateExited,
			ExitCode:   countPtr(0),
			StartedAt:  "2026-11-15T00:00:00Z",
			FinishedAt: "2026-11-15T00:00:00Z",
		}
		fixtureWrite(s.t, s.f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
		return rec, "pass\n", nil
	}
	if req.NodeID == "1_implement_and_render" {
		target := filepath.Join(s.f.laneRoot, req.LaneID, WorktreeDir)
		writeForkFile(s.t, filepath.Join(target, "tools/item-a/result.txt"), "phase-5a-candidate\n")
		runGit(s.t, target, "add", "tools/item-a/result.txt")
		runGit(s.t, target, "commit", "-qm", "implement and render")
	}
	if req.NodeID == "3_audio_judge" {
		evalReq := req
		evalReq.Node = "judge"
		rec, log, err := s.judgeRouteSteps.Run(ctx, evalReq)
		if err == nil {
			outDir := nodeOutputsDir(s.root, req.RunID)
			if mkErr := os.MkdirAll(outDir, 0o755); mkErr != nil {
				return rec, log, mkErr
			}
			if wErr := os.WriteFile(filepath.Join(outDir, "audio_verdict"), []byte(`{"ok":true}`), 0o644); wErr != nil {
				return rec, log, wErr
			}
			fixtureWrite(s.t, s.f, func(tx *store.Tx) error {
				if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS read_only_runs (run_id TEXT PRIMARY KEY, group_id TEXT NOT NULL, item_id TEXT NOT NULL, lane_id TEXT NOT NULL, settled INTEGER NOT NULL DEFAULT 0)`); err != nil {
					return err
				}
				_, err := tx.Exec(`INSERT OR IGNORE INTO read_only_runs(run_id, group_id, item_id, lane_id, settled) VALUES(?,?,?,?,1)`, req.RunID, req.RunID, req.ItemID, req.LaneID)
				return err
			})
		}
		return rec, log, err
	}
	return s.judgeRouteSteps.Run(ctx, req)
}

func TestTerminalReadOnlyCommandNodeIgnoresPriorAttemptPreservedWork(t *testing.T) {
	f, l, s := judgeRouteFixture(t, "pass")
	l.cfg.Steps = audibleDeliverSteps{judgeRouteSteps: s, root: f.root}
	writeForkFile(t, filepath.Join(f.root, "config/tillr/commands.json"), `{"audible-preflight":{"argv":["true"]},"audible-gate-deliver":{"argv":["true"]}}`)
	wf := `{"name":"audible-deliver","version":1,"stages":[{"id":"1_implement_and_render","kind":"agent","seat":"build","access":"write"},{"id":"2_objective_preflight","kind":"command","command_ref":"audible-preflight","access":"read_only"},{"id":"3_audio_judge","kind":"agent","seat":"review","access":"read_only","judge_classes":["verification-only"],"outputs":{"audio_verdict":"json"}},{"id":"4_mechanical_gate","kind":"command","command_ref":"audible-gate-deliver","access":"read_only","inputs":{"audio_verdict":"json"}}],"edges":[{"from_node":"1_implement_and_render","to_node":"2_objective_preflight"},{"from_node":"2_objective_preflight","to_node":"3_audio_judge"},{"from_node":"3_audio_judge","from_output":"audio_verdict","to_node":"4_mechanical_gate","to_input":"audio_verdict"}],"exit":{"requires_nodes":["1_implement_and_render","2_objective_preflight","3_audio_judge","4_mechanical_gate"],"evaluator_slot":"3_audio_judge"}}`
	writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/audible-deliver@v1.json"), wf)
	if err := os.MkdirAll(filepath.Join(f.root, "tools/item-a"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "tools/item-a/result.txt"), "base\n")
	runGit(t, f.root, "add", "config/tillr", "tools/item-a/result.txt")
	runGit(t, f.root, "commit", "-qm", "audible-deliver workflow")

	// Seed a conflicting preserved commit from an earlier attempt (e.g. a1-n1) so
	// preservedWorkForDecision across 3_audio_judge would dig it up if applyPreserved
	// runs on 4_mechanical_gate.
	priorWT := filepath.Join(t.TempDir(), "prior-wt")
	runGit(t, f.root, "worktree", "add", "--detach", priorWT, "HEAD")
	writeForkFile(t, filepath.Join(priorWT, "tools/item-a/result.txt"), "prior-attempt-conflicting-edit\n")
	runGit(t, priorWT, "add", "tools/item-a/result.txt")
	runGit(t, priorWT, "commit", "-qm", "prior attempt work")
	priorHead := runGit(t, priorWT, "rev-parse", "HEAD")
	priorRef := preservedPrefix + "run-item-a-prior-n1"
	runGit(t, f.root, "update-ref", priorRef, priorHead)
	runGit(t, f.root, "worktree", "remove", "--force", priorWT)

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET workflow='audible-deliver@v1' WHERE item_id='item-a'`); err != nil {
			return err
		}
		return appendEffect(tx, workPreservedKind, "run-item-a-prior-n1", PreservedWork{
			ItemID:     "item-a",
			RunID:      "run-item-a-prior-n1",
			LaneID:     "lane-1",
			Ref:        priorRef,
			Repository: f.root,
			Reason:     "blocked",
			Summary:    "1 files, +1 -1 lines",
		}, l.cfg.Now())
	})

	result := &LoopResult{}
	for i := 0; i < 12; i++ {
		graphPass(t, l, result)
	}

	fixtureRead(t, f, func(r *store.Reader) error {
		var state string
		if err := r.QueryRow(`SELECT state FROM items WHERE item_id='item-a'`).Scan(&state); err != nil {
			return err
		}
		if state != StateLanded {
			t.Fatalf("item-a state = %q, want %q (detail=%q)", state, StateLanded, result.Detail)
		}
		var clearedCount int
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND json_extract(payload,'$.item_id')='item-a'`, laneCopyClearedKind).Scan(&clearedCount); err != nil {
			return err
		}
		if clearedCount != 0 {
			t.Fatalf("unexpected drain.lane-copy-cleared count = %d", clearedCount)
		}
		var noOpCount int
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND json_extract(payload,'$.item_id')='item-a' AND json_extract(payload,'$.step')=?`, RefusalKind, RefusalNoOp).Scan(&noOpCount); err != nil {
			return err
		}
		if noOpCount != 0 {
			t.Fatalf("unexpected RefusalNoOp count = %d", noOpCount)
		}
		return nil
	})
}
