package drain

import (
	"context"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// selfJudgeEvaluatorCandidate sets up a workflow evaluator candidate whose judge run is
// the work's own run, so the first judge is refused as self-judging.
func selfJudgeEvaluatorCandidate(t *testing.T, mode string) (refusalLoopFixture, *Loop, *judgeRouteSteps, Candidate) {
	t.Helper()
	f, l, s, c := prepareJudgeCandidate(t, mode)
	req := l.cfg.Policy.Request(c.ItemID, c.LaneID, c.RunID, "reviewer")
	c.Workflow = "scout-then-build@v1"
	req.NodeID, req.Workflow = "evaluate", c.Workflow
	c.Evaluator = req
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE workflow_selections SET workflow=?,graph=? WHERE item_id=?`, c.Workflow, evaluatorWorkflow, c.ItemID)
		return err
	})
	return f, l, s, c
}

// judgeRunsOf counts the judge runs the fixture executed, by evaluator node.
func judgeRunsOf(s *judgeRouteSteps) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var ids []string
	for _, r := range s.runs {
		if r.NodeID == "evaluate" {
			ids = append(ids, r.RunID)
		}
	}
	return ids
}

// A refusal for self-judging is answered by one re-judgment in a distinct run and a fresh
// session; the verdict that checks out is accepted with no judge-unreadable hold.
func TestSelfJudgingRefusalRetriesOnceInFreshRun(t *testing.T) {
	_, l, s, c := selfJudgeEvaluatorCandidate(t, "pass")
	c.Writers = []JudgeWriter{{NodeID: "work", RunID: c.RunID, SessionID: "writer-session", Backend: "fixture", Route: "fixture"}}
	checked, ok, err := l.judgeCandidate(context.Background(), c, &LoopResult{})
	if err != nil || !ok {
		t.Fatalf("retry not accepted: ok=%v err=%v", ok, err)
	}
	runs := judgeRunsOf(s)
	if len(runs) != 2 {
		t.Fatalf("want exactly two judge runs (refused, then retry), got %v", runs)
	}
	if runs[0] == runs[1] {
		t.Fatalf("retry reused the refused judge run id %q", runs[0])
	}
	if checked.Judge == nil || checked.Judge.Request.RunID != runs[1] {
		t.Fatalf("accepted judgment is not the retry run: %+v", checked.Judge)
	}
	if !checked.Judge.SelfJudgeRetried {
		t.Fatal("retry receipt does not record that the self-judging retry was used")
	}
	if strings.Contains(checked.Judge.Options.Actor, "run="+c.RunID+";") {
		t.Fatalf("retry judge actor still names the work run: %s", checked.Judge.Options.Actor)
	}
	if checked.Judge.JudgeSession == "" || checked.Judge.Options.Actor == "" {
		t.Fatalf("retry judge has no session or actor: %+v", checked.Judge.Options)
	}
}

// The retry is bounded to one: a second self-judging refusal holds judge-unreadable after
// exactly two judge runs. The retry's run id is the one a re-judgment would take next, and
// it is also named as a writer here, so the retry shares a run with the work.
func TestSelfJudgingRefusalHoldsAfterSecondRefusal(t *testing.T) {
	f, l, s, c := selfJudgeEvaluatorCandidate(t, "pass")
	c.Writers = []JudgeWriter{
		{NodeID: "work", RunID: c.RunID, SessionID: "writer-session", Backend: "fixture", Route: "fixture"},
		{NodeID: "work", RunID: markRunID(c.RunID, "rejudge"), SessionID: "retry-writer-session", Backend: "fixture", Route: "fixture"},
	}
	_, ok, err := l.judgeCandidate(context.Background(), c, &LoopResult{})
	if err != nil || ok {
		t.Fatalf("second self-judging refusal accepted: ok=%v err=%v", ok, err)
	}
	if runs := judgeRunsOf(s); len(runs) != 2 {
		t.Fatalf("want exactly two judge runs, got %v", runs)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		detail, err := judgeFailureDetail(r, c.ItemID, ReasonJudgeUnreadable)
		if !strings.Contains(detail, "on its own work") {
			t.Errorf("hold detail does not carry the refusal text: %q", detail)
		}
		return err
	})
	if s.gates != 0 {
		t.Fatal("gate ran after a held judgment")
	}
}

// A workflow evaluator candidate with no recorded writer, producer or split donor is judged
// against the item's latest writing agent run. The store has none here, so the item is
// held judge-unreadable before any judge run starts, and no judge run names itself as the
// author of the work.
func TestWorkflowEvaluatorWithoutWriterHoldsBeforeJudging(t *testing.T) {
	f, l, s, c := selfJudgeEvaluatorCandidate(t, "pass")
	_, ok, err := l.judgeCandidate(context.Background(), c, &LoopResult{})
	if err != nil || ok {
		t.Fatalf("writerless evaluator judged: ok=%v err=%v", ok, err)
	}
	if runs := judgeRunsOf(s); len(runs) != 0 {
		t.Fatalf("judge ran for a writerless evaluator: %v", runs)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		detail, err := judgeFailureDetail(r, c.ItemID, ReasonJudgeUnreadable)
		if !strings.Contains(detail, "no recorded writer") {
			t.Errorf("hold detail does not name the missing writer: %q", detail)
		}
		return err
	})
}
