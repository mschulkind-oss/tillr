package planner

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/tlog"
)

// TestPlanCandidateEventsMatchEnvelopes replays a planning tick with drain.plan logging on and
// checks that each returned decision has exactly one plan.candidate event with the same action
// and reason. The events come from the decision seam, so they must agree with the envelopes.
func TestPlanCandidateEventsMatchEnvelopes(t *testing.T) {
	st, pol, root, now := setupPerfStore(t, 250, 350, 200)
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

	var mu sync.Mutex
	var lines [][]byte
	closeLog, err := tlog.Init(tlog.Config{Levels: "drain.plan=debug", Sink: func(b []byte) error {
		mu.Lock()
		defer mu.Unlock()
		lines = append(lines, append([]byte(nil), b...))
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	readTx := func(fn func(*store.Reader) error) error { return st.ReadTx(context.Background(), fn) }
	envs, planErr := planDefinitionWith(context.Background(), readTx, nil, Pass{
		Now: now.Format("2006-01-02T15:04:05Z07:00"), Root: root,
	}, pol, staticPerfQuestions{}, def)
	closeLog()
	if planErr != nil {
		t.Fatal(planErr)
	}

	mu.Lock()
	defer mu.Unlock()
	candidates := map[string]string{}
	for _, line := range lines {
		var rec map[string]any
		if err := json.Unmarshal(line, &rec); err != nil {
			t.Fatalf("decoding log line %q: %v", line, err)
		}
		if rec["msg"] != "plan.candidate" {
			continue
		}
		id, _ := rec["decision_id"].(string)
		if _, dup := candidates[id]; dup {
			t.Fatalf("duplicate plan.candidate for %s", id)
		}
		candidates[id], _ = rec["action"].(string)
		candidates[id] += "/" + rec["reason"].(string)
	}
	if len(candidates) != len(envs) {
		t.Fatalf("plan.candidate events=%d want one per envelope (%d)", len(candidates), len(envs))
	}
	for _, env := range envs {
		var d Decision
		if err := json.Unmarshal(env.Payload, &d); err != nil {
			t.Fatal(err)
		}
		want := d.Action + "/" + d.Reason
		got, ok := candidates[d.DecisionID]
		if !ok {
			t.Fatalf("no plan.candidate for decision %s (item %s)", d.DecisionID, d.ItemID)
		}
		if got != want {
			t.Fatalf("decision %s: plan.candidate %q, envelope %q", d.DecisionID, got, want)
		}
	}
}
