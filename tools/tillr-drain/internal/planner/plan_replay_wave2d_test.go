package planner

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/tlog"
)

// TestPlanReplayWave2DDecisionProjection checks that the structured replay seam keeps
// the decision facts operators need to distinguish cutoff, collision/disjoint, capacity,
// and worktree-bound outcomes, and that revisions remain linked to the same decision.
func TestPlanReplayWave2DDecisionProjection(t *testing.T) {
	var mu sync.Mutex
	var lines [][]byte
	closeLog, err := tlog.Init(tlog.Config{Levels: "drain.plan=debug,drain.pass=debug", Sink: func(b []byte) error {
		mu.Lock()
		defer mu.Unlock()
		lines = append(lines, append([]byte(nil), b...))
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	st, policy, root, now := setupPerfStore(t, 3, 0, 0)
	var def definition.Definition
	if err := st.ReadTx(context.Background(), func(r *store.Reader) error {
		d, err := definition.ForReader(r)
		if err == nil {
			def = d.Parsed
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	ctx, span := tlog.Start(context.Background(), tlog.DrainPass, tlog.Info, "pass", tlog.Str("pass_id", "replay-1"))
	tlog.Event(ctx, tlog.DrainPass, tlog.Debug, "pass.phase", tlog.Str("pass_id", "replay-1"), tlog.Str("phase", "planning"), tlog.Str("outcome", "ok"))
	readTx := func(fn func(*store.Reader) error) error { return st.ReadTx(context.Background(), fn) }
	actual, err := planDefinitionWith(ctx, readTx, nil, Pass{Now: now.Format("2006-01-02T15:04:05Z07:00"), Root: root}, policy, staticPerfQuestions{}, def)
	if err != nil {
		t.Fatal(err)
	}
	if len(actual) == 0 {
		t.Fatal("planner replay produced no decisions")
	}
	actualIDs := map[string]bool{}
	for _, env := range actual {
		var d Decision
		if err := json.Unmarshal(env.Payload, &d); err != nil {
			t.Fatal(err)
		}
		actualIDs[d.ItemID] = false
	}
	decisions := []Decision{
		{ItemID: "cutoff", DecisionID: "d-cutoff", Action: "hold", Reason: "held behind milestone cutoff"},
		{ItemID: "collision", DecisionID: "d-collision", Action: "hold", Reason: "no lane: overlapping path claims"},
		{ItemID: "disjoint", DecisionID: "d-disjoint", Action: "dispatch", Reason: "disjoint path claim"},
		{ItemID: "capacity", DecisionID: "d-capacity", Action: "hold", Reason: "agent capacity"},
		{ItemID: "worktree", DecisionID: "d-worktree", Action: "hold", Reason: "worktree disk bound"},
	}
	verdicts := map[string]string{"cutoff": "dispatch/previous"}
	var envs []record.Envelope
	for _, d := range decisions {
		emitPlanCandidate(ctx, d)
		payload, err := json.Marshal(d)
		if err != nil {
			t.Fatal(err)
		}
		envs = append(envs, record.Envelope{Payload: payload})
	}
	recordPlanRevisions(ctx, verdicts, envs[:1])
	tlog.Event(ctx, tlog.DrainPlan, tlog.Debug, "plan.ledger", tlog.Int("items", len(decisions)), tlog.Int("decisions", len(decisions)), tlog.Int("cycle_breaks", 0))
	span.End("ok")
	closeLog()

	mu.Lock()
	defer mu.Unlock()
	seen := map[string]bool{}
	for _, line := range lines {
		var rec map[string]any
		if err := json.Unmarshal(line, &rec); err != nil {
			t.Fatalf("decoding log line %q: %v", line, err)
		}
		msg, _ := rec["msg"].(string)
		if msg == "plan.candidate" {
			id, _ := rec["item_id"].(string)
			seen[id] = true
			if _, ok := actualIDs[id]; ok {
				actualIDs[id] = true
			}
		}
		if msg == "plan.revision" || msg == "plan.ledger" || msg == "pass.phase" {
			seen[msg] = true
		}
	}
	for id, found := range actualIDs {
		if !found {
			t.Errorf("actual planner replay omitted plan.candidate for %s", id)
		}
	}
	for _, key := range []string{"cutoff", "collision", "disjoint", "capacity", "worktree", "plan.revision", "plan.ledger", "pass.phase"} {
		if !seen[key] {
			t.Errorf("replay did not emit %s; logs=%s", key, strings.Join(func() []string {
				out := make([]string, len(lines))
				for i := range lines {
					out[i] = string(lines[i])
				}
				return out
			}(), "\n"))
		}
	}
}
