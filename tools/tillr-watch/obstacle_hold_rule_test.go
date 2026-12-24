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

func TestDrainObstacleHoldRule(t *testing.T) {
	const ruleID = "drain-obstacle-hold"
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
	now := time.Date(2026, 11, 21, 22, 0, 0, 0, time.UTC)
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
	hold := func(itemID, runID, kind string, fields map[string]string) {
		t.Helper()
		appendEvent(wire.ObstacleHeldKind, itemID, wire.ObstacleHold{ItemID: itemID, RunID: runID, Kind: kind, Fields: fields, Reason: kind, Mover: "owner", Action: "retry"})
	}

	appendEvent(wire.ObstacleClearedKind, "item-c", wire.ObstacleClear{ItemID: "item-c", RunID: "run-c", Reason: "retry"})
	if notices := pending(); len(notices) != 0 {
		t.Fatalf("a clear without a hold opened notices: %+v", notices)
	}

	question := map[string]string{"QUESTION": "Which option should the drain use?"}
	hold("item-a", "run-a", "owner", question)
	first := pending()
	if len(first) != 1 || first[0].Bundle.Subject != "item-a" {
		t.Fatalf("want one notice for item-a after its first hold, got %+v", first)
	}
	guidance := first[0].Bundle.Guidance
	if !strings.Contains(strings.Join(guidance.Check, " "), "tillr drain why item-a") ||
		!strings.Contains(strings.Join(guidance.Do, " "), "tillr drain retry --item item-a") {
		t.Fatalf("notice lacks hold investigation or retry guidance: %+v", guidance)
	}

	hold("item-a", "run-a2", "owner", question)
	hold("item-b", "run-b", "trunk", map[string]string{"CHECKS": "verify"})
	notices := pending()
	counts := map[string]int{}
	for _, notice := range notices {
		counts[notice.Bundle.Subject]++
		if notice.Bundle.Subject == "item-a" && notice.AlertID != first[0].AlertID {
			t.Fatalf("repeat hold replaced item-a's notice: first %+v, now %+v", first[0], notice)
		}
	}
	if len(notices) != 2 || counts["item-a"] != 1 || counts["item-b"] != 1 {
		t.Fatalf("want one notice per held item, got %+v", notices)
	}

	now = now.Add(time.Minute)
	appendEvent(wire.ObstacleClearedKind, "item-a", wire.ObstacleClear{ItemID: "item-a", RunID: "run-a2", Reason: "checks green"})
	if _, err := e.Evaluate(ctx); err != nil {
		t.Fatal(err)
	}
	status, err := e.ReadStatus(ctx, func(string) (bool, error) { return false, nil })
	if err != nil {
		t.Fatal(err)
	}
	for _, alert := range status.Alerts {
		if alert.Subject == "item-a" {
			t.Fatalf("cleared obstacle remained active in status: %+v", alert)
		}
	}
}

func TestDrainAccessObstacleHoldEscalatesWithoutTriage(t *testing.T) {
	const ruleID = "drain-access-obstacle-hold"
	rules, err := watch.LoadRules("rules")
	if err != nil {
		t.Fatal(err)
	}
	idx := slices.IndexFunc(rules, func(rule watch.Rule) bool { return rule.ID == ruleID })
	if idx < 0 {
		t.Fatalf("missing %s rule", ruleID)
	}
	if got := rules[idx].Delivery; got.Remediation != watch.RemediationEscalate || got.Receiver != "operator-session" {
		t.Fatalf("delivery = %+v, want direct operator-session escalation", got)
	}

	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	now := time.Date(2026, 12, 23, 22, 0, 0, 0, time.UTC)
	e := watch.Evaluator{Store: s, Rules: rules[idx : idx+1], Clock: func() time.Time { return now }}
	appendHold := func(itemID, runID, kind, mover string, fields map[string]string) {
		t.Helper()
		body, err := json.Marshal(wire.ObstacleHold{
			ItemID: itemID,
			RunID:  runID,
			Kind:   kind,
			Fields: fields,
			Reason: kind,
			Mover:  mover,
			Action: "retry after the external condition is resolved",
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{Kind: wire.ObstacleHeldKind, ObjectType: "item", ObjectID: &itemID, At: now, Payload: body})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}

	fields := map[string]string{
		"MISSING":  "AWS staging credentials",
		"EVIDENCE": "credential broker denied the request",
	}
	appendHold("item-access", "run-access-1", "access", "drain", fields)
	results, err := e.EvaluateRules(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0].Diagnostic() != "" || results[0].Skipped != 0 {
		t.Fatalf("access evaluation = %+v rule=%+v", results, rules[idx])
	}
	notices, err := e.Pending(ctx, "operator-session")
	if err != nil {
		t.Fatal(err)
	}
	if len(notices) != 1 || notices[0].Bundle.Subject != "item-access" {
		t.Fatalf("operator notices = %+v, want item-access escalation", notices)
	}
	if summary := notices[0].Bundle.Guidance.Summary; !strings.Contains(summary, fields["MISSING"]) || !strings.Contains(summary, fields["EVIDENCE"]) {
		t.Fatalf("notice summary lacks access context: %q", summary)
	}
	if triageNotices, err := e.Pending(ctx, "tillr-triage"); err != nil || len(triageNotices) != 0 {
		t.Fatalf("access hold entered triage delivery: notices=%+v err=%v", triageNotices, err)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var count int
		if err := r.QueryRow(`SELECT COUNT(*) FROM alert_episodes WHERE rule_id = ? AND escalation_rung > 0 AND COALESCE(tracking_item_id, '') = ''`, ruleID).Scan(&count); err != nil {
			return err
		}
		if count != 1 {
			t.Fatalf("direct escalated episodes without triage item = %d, want 1", count)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// A repeat hold keeps the one episode rather than flooding notifications.
	appendHold("item-access", "run-access-2", "access", "drain", fields)
	if _, err := e.Evaluate(ctx); err != nil {
		t.Fatal(err)
	}
	repeated, err := e.Pending(ctx, "operator-session")
	if err != nil {
		t.Fatal(err)
	}
	if len(repeated) != 1 || repeated[0].AlertID != notices[0].AlertID {
		t.Fatalf("repeat access hold replaced/deduplicated notice incorrectly: first=%+v repeated=%+v", notices, repeated)
	}
	now = now.Add(time.Minute)
	body, err := json.Marshal(wire.ObstacleClear{ItemID: "item-access", RunID: "run-access-2", Reason: "condition repaired"})
	if err != nil {
		t.Fatal(err)
	}
	clearedItemID := "item-access"
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{Kind: wire.ObstacleClearedKind, ObjectType: "item", ObjectID: &clearedItemID, At: now, Payload: body})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Evaluate(ctx); err != nil {
		t.Fatal(err)
	}
	if cleared, err := e.Pending(ctx, "operator-session"); err != nil || len(cleared) != 0 {
		t.Fatalf("cleared access hold remained live: notices=%+v err=%v", cleared, err)
	}

	// Drain-handled trunk holds remain suppressed by this dedicated access rule.
	appendHold("item-trunk", "run-trunk", "trunk", "drain", map[string]string{"CHECKS": "go-test-tillr"})
	if _, err := e.Evaluate(ctx); err != nil {
		t.Fatal(err)
	}
	trunkNotices, err := e.Pending(ctx, "operator-session")
	if err != nil || len(trunkNotices) != 0 {
		t.Fatalf("trunk hold changed operator notices: notices=%+v err=%v", trunkNotices, err)
	}
}

func TestDrainObstacleHoldSkipsDrainMovedTrunkHold(t *testing.T) {
	const ruleID = "drain-obstacle-hold"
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
	now := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
	e := watch.Evaluator{Store: s, Rules: rules[idx : idx+1], Clock: func() time.Time { return now }}
	appendHold := func(itemID, runID, kind, mover string, fields map[string]string) {
		t.Helper()
		body, err := json.Marshal(wire.ObstacleHold{
			ItemID: itemID,
			RunID:  runID,
			Kind:   kind,
			Fields: fields,
			Reason: kind,
			Mover:  mover,
			Action: "retry",
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{Kind: wire.ObstacleHeldKind, ObjectType: "item", ObjectID: &itemID, At: now, Payload: body})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Automatic trunk hold moved by drain must not wake the whale.
	appendHold("item-trunk-drain", "run-trunk-1", "trunk", "drain", map[string]string{"CHECKS": "go-test-tillr"})
	if _, err := e.Evaluate(ctx); err != nil {
		t.Fatal(err)
	}
	notices, err := e.Pending(ctx, "tillr-triage")
	if err != nil {
		t.Fatal(err)
	}
	if len(notices) != 0 {
		t.Fatalf("automatic drain-moved trunk hold opened notice: %+v", notices)
	}

	// Owner-moved obstacle hold must still alert.
	appendHold("item-owner", "run-owner-1", "owner", "owner", map[string]string{"QUESTION": "Which option?"})
	if _, err := e.Evaluate(ctx); err != nil {
		t.Fatal(err)
	}
	notices, err = e.Pending(ctx, "tillr-triage")
	if err != nil {
		t.Fatal(err)
	}
	if len(notices) != 1 || notices[0].Bundle.Subject != "item-owner" {
		t.Fatalf("want one notice for item-owner, got %+v", notices)
	}
}
