package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

// laneChildrenFixture is one scratch store evaluating the drain-lane-children-live rule and
// drain-lane-refused side by side, with the triage receiver held as the lane rules' tests do.
type laneChildrenFixture struct {
	t   *testing.T
	ctx context.Context
	s   *store.Store
	e   watch.Evaluator
	now time.Time
}

func newLaneChildrenFixture(t *testing.T) *laneChildrenFixture {
	t.Helper()
	rules, err := watch.LoadRules("rules")
	if err != nil {
		t.Fatal(err)
	}
	var picked []watch.Rule
	for _, id := range []string{"drain-lane-children-live", "drain-lane-refused"} {
		idx := slices.IndexFunc(rules, func(rule watch.Rule) bool { return rule.ID == id })
		if idx < 0 {
			t.Fatalf("missing %s rule", id)
		}
		if reason := rules[idx].UnevaluatedReason(); reason != "" {
			t.Fatalf("rule %s is unevaluated: %s", id, reason)
		}
		picked = append(picked, rules[idx])
	}
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	f := &laneChildrenFixture{t: t, ctx: ctx, s: s, now: now}
	f.e = watch.Evaluator{Store: s, Rules: picked, Clock: func() time.Time { return f.now }}
	holdTriageReceiver(t, s)
	// Establish the evaluator's baseline before any event, as the other lane rules do.
	if _, err := f.e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *laneChildrenFixture) append(kind, lane string, payload map[string]string) {
	f.t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := f.s.WriteTx(f.ctx, func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{Kind: kind, ObjectType: "lane", ObjectID: &lane, At: f.now, Payload: body})
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
}

// refuse records a drain.lane-refused. endedRun is set only for a children refusal; an empty
// endedRun models a refusal that names no run.
func (f *laneChildrenFixture) refuse(lane, reason, endedRun string) {
	payload := map[string]string{"lane_id": lane, "reason": reason, "detail": "pid 42 alive", "remedy": "clean the lane", "left_by": "run-a"}
	if endedRun != "" {
		payload["ended_run_id"] = endedRun
	}
	f.append("drain.lane-refused", lane, payload)
}

func (f *laneChildrenFixture) started(lane, runID, endedRun string) {
	payload := map[string]string{"run_id": runID, "lane_id": lane}
	if endedRun != "" {
		payload["ended_run_id"] = endedRun
	}
	f.append("run.worker-started", lane, payload)
}

// open answers the open alert subjects for one rule after evaluating.
func (f *laneChildrenFixture) open(ruleID string) []string {
	f.t.Helper()
	if _, err := f.e.EvaluateRules(f.ctx); err != nil {
		f.t.Fatal(err)
	}
	notices, err := f.e.Pending(f.ctx, "operator-session")
	if err != nil {
		f.t.Fatal(err)
	}
	var subjects []string
	for _, n := range notices {
		if n.Bundle.RuleID == ruleID {
			subjects = append(subjects, n.Bundle.Subject)
		}
	}
	return subjects
}

// TestDrainLaneChildrenLiveRule covers D-TW-LCL1: a children refusal for run R on lane L clears
// on run.worker-started naming lane L and ended_run_id R, and stays open for every other start.
func TestDrainLaneChildrenLiveRule(t *testing.T) {
	const ruleID = "drain-lane-children-live"

	t.Run("matching start clears", func(t *testing.T) {
		f := newLaneChildrenFixture(t)
		f.refuse("lane-1", "lane-run-children-live", "run-a")
		if n := len(f.open(ruleID)); n != 1 {
			t.Fatalf("children refusal with ended_run_id opened %d episodes, want 1", n)
		}
		f.started("lane-1", "run-b", "run-a")
		if n := len(f.open(ruleID)); n != 0 {
			t.Fatalf("matching run.worker-started left %d episodes open, want 0", n)
		}
	})

	for _, tc := range []struct {
		name  string
		start func(f *laneChildrenFixture)
	}{
		{"different ended_run_id", func(f *laneChildrenFixture) { f.started("lane-1", "run-b", "run-x") }},
		{"no ended_run_id", func(f *laneChildrenFixture) { f.started("lane-1", "run-b", "") }},
		{"start on another lane", func(f *laneChildrenFixture) { f.started("lane-2", "run-b", "run-a") }},
		{"run.allocate alone", func(f *laneChildrenFixture) {
			f.append("run.allocate", "lane-1", map[string]string{"run_id": "run-b", "lane_id": "lane-1", "predecessor_run_id": "run-a"})
		}},
	} {
		t.Run(tc.name+" stays open", func(t *testing.T) {
			f := newLaneChildrenFixture(t)
			f.refuse("lane-1", "lane-run-children-live", "run-a")
			tc.start(f)
			if n := len(f.open(ruleID)); n != 1 {
				t.Fatalf("%s cleared the episode: %d open, want 1", tc.name, n)
			}
		})
	}

	t.Run("start recorded before the refusal does not clear", func(t *testing.T) {
		f := newLaneChildrenFixture(t)
		f.started("lane-1", "run-b", "run-a")
		f.refuse("lane-1", "lane-run-children-live", "run-a")
		if n := len(f.open(ruleID)); n != 1 {
			t.Fatalf("a start before the refusal cleared it: %d open, want 1", n)
		}
	})
}

// TestDrainLaneRefusedKeepsNonChildrenRefusals pins the drain-lane-refused match change: a
// children refusal that names a run belongs to drain-lane-children-live, and a matching start
// does not clear any other refusal, which stays open under drain-lane-refused.
func TestDrainLaneRefusedKeepsNonChildrenRefusals(t *testing.T) {
	f := newLaneChildrenFixture(t)
	f.refuse("lane-1", "lane-run-children-live", "run-a")
	f.refuse("lane-3", "lane-holds-uncommitted-work", "")
	if got := f.open("drain-lane-refused"); len(got) != 1 || got[0] != "lane-3/lane-holds-uncommitted-work" {
		t.Fatalf("drain-lane-refused opened %v, want only lane-3/lane-holds-uncommitted-work", got)
	}
	f.started("lane-3", "run-b", "run-a")
	if got := f.open("drain-lane-refused"); len(got) != 1 {
		t.Fatalf("a matching start cleared an uncommitted-work refusal: %v", got)
	}
}
