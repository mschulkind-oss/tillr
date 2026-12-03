package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-watch/internal/wire"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

// On 2026-11-28 an item stayed counted as running for 100 minutes after its judge run was
// reclaimed, with no notice. The rule opens on drain.running-without-run and clears on
// drain.running-without-run-cleared. The exclusion of conditions other shipped rules cover
// is made where the drain records the event (tools/tillr-drain/internal/holdalert, Plan);
// this test shows the rule reads only its own two kinds, so the events those other rules
// read never open it.
func TestDrainRunningWithoutRunRule(t *testing.T) {
	const ruleID = "drain-running-without-run"
	rules, err := watch.LoadRules("rules")
	if err != nil {
		t.Fatal(err)
	}
	idx := slices.IndexFunc(rules, func(rule watch.Rule) bool { return rule.ID == ruleID })
	if idx < 0 {
		t.Fatalf("missing %s rule", ruleID)
	}

	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	now := time.Date(2026, 11, 28, 18, 0, 0, 0, time.UTC)
	e := watch.Evaluator{Store: s, Rules: rules[idx : idx+1], Clock: func() time.Time { return now }}
	appendEvent := func(kind, itemID string, payload any) {
		t.Helper()
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{Kind: kind, ObjectType: "item", ObjectID: &itemID, At: now, Payload: body})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	pending := func() []watch.Notice {
		t.Helper()
		if _, err := e.Evaluate(ctx); err != nil {
			t.Fatal(err)
		}
		notices, err := e.Pending(ctx, "operator-session")
		if err != nil {
			t.Fatal(err)
		}
		return notices
	}

	// A clear with no condition opens nothing.
	appendEvent(wire.RunningWithoutRunClearKind, "item-c", wire.RunningWithoutRunClear{ItemID: "item-c"})
	if notices := pending(); len(notices) != 0 {
		t.Fatalf("a clear without a condition opened notices: %+v", notices)
	}

	// Conditions other shipped rules cover never open it: an operator hold, an item fault,
	// an obstacle hold and a kept lane all record their own kinds, which this rule never reads.
	appendEvent(wire.OperatorHeldKind, "item-h", wire.OperatorHold{ItemID: "item-h", Reason: "run-lost", Mover: "operator"})
	appendEvent(wire.ObstacleHeldKind, "item-o", wire.ObstacleHold{ItemID: "item-o", RunID: "run-o", Kind: "owner", Reason: "owner", Mover: "owner", Action: "retry"})
	appendEvent(wire.ItemFaultHeldKind, "item-f", map[string]string{"item_id": "item-f", "reason": "decision-collision"})
	appendEvent("drain.lane-kept", "item-k", map[string]string{"item_id": "item-k", "lane_id": "lane-1", "run_id": "run-k"})
	if notices := pending(); len(notices) != 0 {
		t.Fatalf("conditions covered by other shipped rules opened %s: %+v", ruleID, notices)
	}

	// A running item with no live run opens one notice naming the run.
	appendEvent(wire.RunningWithoutRunKind, "item-a", wire.RunningWithoutRun{ItemID: "item-a", RunID: "run-a", RunState: "ended", Since: "2026-11-28T16:20:00Z", Grace: "5m0s"})
	first := pending()
	if len(first) != 1 || first[0].Bundle.Subject != "item-a" {
		t.Fatalf("want one notice for item-a, got %+v", first)
	}
	summary := first[0].Bundle.Guidance.Summary
	if !strings.Contains(summary, "run-a") || !strings.Contains(summary, "ended") {
		t.Fatalf("summary lacks the run or its state: %q", summary)
	}
	if !strings.Contains(strings.Join(first[0].Bundle.Guidance.Check, " "), "tillr drain why item-a") {
		t.Fatalf("notice lacks the why command: %+v", first[0].Bundle.Guidance)
	}

	// The same condition recorded again leaves one notice; a second item gets its own.
	appendEvent(wire.RunningWithoutRunKind, "item-a", wire.RunningWithoutRun{ItemID: "item-a", RunID: "run-a", RunState: "ended"})
	appendEvent(wire.RunningWithoutRunKind, "item-b", wire.RunningWithoutRun{ItemID: "item-b", RunID: "run-b", RunState: "no-run-record"})
	notices := pending()
	counts := map[string]int{}
	for _, n := range notices {
		counts[n.Bundle.Subject]++
		if n.Bundle.Subject == "item-a" && n.AlertID != first[0].AlertID {
			t.Fatalf("a repeat replaced item-a's notice: first %+v, now %+v", first[0], n)
		}
	}
	if len(notices) != 2 || counts["item-a"] != 1 || counts["item-b"] != 1 {
		t.Fatalf("want one notice per item, got %+v", notices)
	}

	// The condition ending clears item-a's notice and leaves item-b's.
	now = now.Add(time.Minute)
	appendEvent(wire.RunningWithoutRunClearKind, "item-a", wire.RunningWithoutRunClear{ItemID: "item-a"})
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	st, err := e.ReadStatus(ctx, func(string) (bool, error) { return false, nil })
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Alerts) != 1 || st.Alerts[0].Subject != "item-b" {
		t.Fatalf("want only item-b open after item-a cleared, got %+v", st.Alerts)
	}
	var state, resolvedReason string
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT state, COALESCE(resolved_reason, '') FROM alert_episodes WHERE alert_id = ?`, first[0].AlertID).Scan(&state, &resolvedReason)
	}); err != nil {
		t.Fatal(err)
	}
	if state != "resolved" || resolvedReason != "condition-cleared" {
		t.Fatalf("item-a episode state=%q resolved_reason=%q, want resolved/condition-cleared", state, resolvedReason)
	}
}
