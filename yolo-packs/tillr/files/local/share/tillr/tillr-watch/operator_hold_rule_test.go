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

// On 2026-11-28 an item held as boundary-scope-escape, moved by the operator, raised no
// notice. The rule opens on drain.operator-hold and clears on drain.operator-hold-cleared.
// The exclusion of holds that other shipped rules cover is made where the drain records the
// event (tools/tillr-drain/internal/holdalert); this test shows the rule reads only its own
// two kinds, so the events those other rules read never open it.
func TestDrainOperatorHoldRule(t *testing.T) {
	const ruleID = "drain-operator-hold"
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
		notices, err := e.Pending(ctx, "tillr-triage")
		if err != nil {
			t.Fatal(err)
		}
		return notices
	}
	const reason = "boundary-scope-escape: node build wrote outside its fence"
	const mover = "inspect the named node and escaped path, then authorize a retry"

	// A clear with no hold opens nothing.
	appendEvent(wire.OperatorClearedKind, "item-c", wire.OperatorClear{ItemID: "item-c", Reason: reason})
	if notices := pending(); len(notices) != 0 {
		t.Fatalf("a clear without a hold opened notices: %+v", notices)
	}

	// Holds that other shipped rules cover, and non-hold auto-returns (classify-no-decision,
	// report-missing) or drain-routed holds/objections, never open it: the drain records no
	// drain.operator-hold for them, and the rule reads no other kind.
	appendEvent(wire.ObstacleHeldKind, "item-o", wire.ObstacleHold{ItemID: "item-o", RunID: "run-o", Kind: "owner", Reason: "owner", Mover: "owner", Action: "retry"})
	appendEvent(wire.ObstacleHeldKind, "item-od", wire.ObstacleHold{ItemID: "item-od", RunID: "run-od", Kind: "trunk", Reason: "trunk", Mover: "drain", Action: "wait"})
	appendEvent(wire.ItemFaultHeldKind, "item-f", map[string]string{"item_id": "item-f", "reason": "decision-collision"})
	appendEvent(wire.RefusalKind, "item-j", map[string]string{"item_id": "item-j", "step": "judge-unreadable"})
	appendEvent(wire.RefusalKind, "item-cnd", map[string]string{"item_id": "item-cnd", "step": "classify-no-decision"})
	appendEvent(wire.RefusalKind, "item-rm", map[string]string{"item_id": "item-rm", "step": "report-missing"})
	if notices := pending(); len(notices) != 0 {
		t.Fatalf("holds covered by other shipped rules opened %s: %+v", ruleID, notices)
	}

	// An operator hold opens one notice naming the reason and the mover.
	appendEvent(wire.OperatorHeldKind, "item-a", wire.OperatorHold{ItemID: "item-a", Reason: reason, Mover: mover, Class: "needs you"})
	first := pending()
	if len(first) != 1 || first[0].Bundle.Subject != "item-a" {
		t.Fatalf("want one notice for item-a, got %+v", first)
	}
	summary := first[0].Bundle.Guidance.Summary
	if !strings.Contains(summary, "boundary-scope-escape") || !strings.Contains(summary, mover) {
		t.Fatalf("summary lacks the reason or the mover: %q", summary)
	}
	if !strings.Contains(strings.Join(first[0].Bundle.Guidance.Check, " "), "tillr drain why item-a") {
		t.Fatalf("notice lacks the why command: %+v", first[0].Bundle.Guidance)
	}

	// The same hold recorded again, or a second item's hold, leaves one notice per item.
	appendEvent(wire.OperatorHeldKind, "item-a", wire.OperatorHold{ItemID: "item-a", Reason: reason, Mover: mover})
	appendEvent(wire.OperatorHeldKind, "item-b", wire.OperatorHold{ItemID: "item-b", Reason: "candidate-no-op", Mover: "inspect the run's report"})
	notices := pending()
	counts := map[string]int{}
	for _, n := range notices {
		counts[n.Bundle.Subject]++
		if n.Bundle.Subject == "item-a" && n.AlertID != first[0].AlertID {
			t.Fatalf("a repeat replaced item-a's notice: first %+v, now %+v", first[0], n)
		}
	}
	if len(notices) != 2 || counts["item-a"] != 1 || counts["item-b"] != 1 {
		t.Fatalf("want one notice per held item, got %+v", notices)
	}

	// Leaving the hold clears item-a's notice and leaves item-b's.
	now = now.Add(time.Minute)
	appendEvent(wire.OperatorClearedKind, "item-a", wire.OperatorClear{ItemID: "item-a", Reason: reason})
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	st, err := e.ReadStatus(ctx, func(string) (bool, error) { return false, nil })
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Alerts) != 1 || st.Alerts[0].Subject != "item-b" {
		t.Fatalf("want only item-b open after item-a left the hold, got %+v", st.Alerts)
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
