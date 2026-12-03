package main

import (
	"bytes"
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

func TestDrainWorktreeBudgetOvershootRule(t *testing.T) {
	const ruleID = "drain-worktree-budget-overshoot"
	rules, err := watch.LoadRules("rules")
	if err != nil {
		t.Fatal(err)
	}
	idx := slices.IndexFunc(rules, func(rule watch.Rule) bool { return rule.ID == ruleID })
	if idx < 0 {
		t.Fatalf("missing %s rule", ruleID)
	}

	var lintOut, lintErr bytes.Buffer
	if code := run(t.Context(), []string{"lint", "../.."}, &lintOut, &lintErr); code != 0 || lintErr.Len() != 0 {
		t.Fatalf("tillr watch lint failed: code=%d stdout=%q stderr=%q", code, lintOut.String(), lintErr.String())
	}

	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	e := watch.Evaluator{Store: s, Rules: rules[idx : idx+1], Clock: func() time.Time { return now }}
	appendEvent := func(kind string, payload any) {
		t.Helper()
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{Kind: kind, ObjectType: "loop", At: now, Payload: body})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	// A cleared event with no overshoot opens nothing.
	appendEvent(wire.WorktreeBudgetOvershootClearKind, map[string]any{
		"total_bytes":       1024,
		"disk_budget_bytes": 4096,
	})
	if _, err := e.Evaluate(ctx); err != nil {
		t.Fatal(err)
	}
	if notices, err := e.Pending(ctx, "operator-session"); err != nil {
		t.Fatal(err)
	} else if len(notices) != 0 {
		t.Fatalf("expected 0 notices after clear without overshoot, got %+v", notices)
	}

	// First overshoot event opens one alert naming used size, budget size, largest scratch, and tillr drain why.
	appendEvent(wire.WorktreeBudgetOvershootKind, map[string]any{
		"total_bytes":       8192,
		"disk_budget_bytes": 4096,
		"largest_scratch": []map[string]any{
			{"path": "/workspace/.tillr/lanes/item-a/scratch/run-1", "run_id": "run-1", "bytes": 5120},
		},
	})
	if _, err := e.Evaluate(ctx); err != nil {
		t.Fatal(err)
	}
	first, err := e.Pending(ctx, "operator-session")
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 1 {
		t.Fatalf("expected 1 notice after first overshoot, got %+v", first)
	}
	if first[0].Bundle.RuleID != ruleID || first[0].Bundle.Subject != "global" {
		t.Fatalf("unexpected rule/subject: %+v", first[0].Bundle)
	}
	summary := first[0].Bundle.Guidance.Summary
	for _, want := range []string{"8192", "4096", "/workspace/.tillr/lanes/item-a/scratch/run-1", "5120"} {
		if !strings.Contains(summary, want) {
			t.Fatalf("summary %q lacks %q", summary, want)
		}
	}
	if !strings.Contains(strings.Join(first[0].Bundle.Guidance.Check, " "), "tillr drain why") {
		t.Fatalf("guidance.check lacks tillr drain why: %+v", first[0].Bundle.Guidance)
	}

	// A second overshoot event for the same continuing overshoot keeps the single open alert.
	now = now.Add(time.Minute)
	appendEvent(wire.WorktreeBudgetOvershootKind, map[string]any{
		"total_bytes":       10240,
		"disk_budget_bytes": 4096,
		"largest_scratch": []map[string]any{
			{"path": "/workspace/.tillr/lanes/item-a/scratch/run-1", "run_id": "run-1", "bytes": 7168},
		},
	})
	if _, err := e.Evaluate(ctx); err != nil {
		t.Fatal(err)
	}
	second, err := e.Pending(ctx, "operator-session")
	if err != nil {
		t.Fatal(err)
	}
	if len(second) != 1 || second[0].AlertID != first[0].AlertID {
		t.Fatalf("expected same single alert after continuing overshoot, first=%+v second=%+v", first, second)
	}
	st, err := e.ReadStatus(ctx, func(string) (bool, error) { return false, nil })
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Alerts) != 1 || st.Alerts[0].ID != first[0].AlertID {
		t.Fatalf("expected 1 open alert in status, got %+v", st.Alerts)
	}

	// Usage returning under the budget resolves the alert.
	now = now.Add(time.Minute)
	appendEvent(wire.WorktreeBudgetOvershootClearKind, map[string]any{
		"total_bytes":       2048,
		"disk_budget_bytes": 4096,
	})
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	st, err = e.ReadStatus(ctx, func(string) (bool, error) { return false, nil })
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Alerts) != 0 {
		t.Fatalf("expected 0 open alerts after clearing, got %+v", st.Alerts)
	}
	var state, resolvedReason string
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT state, COALESCE(resolved_reason, '') FROM alert_episodes WHERE alert_id = ?`, first[0].AlertID).Scan(&state, &resolvedReason)
	}); err != nil {
		t.Fatal(err)
	}
	if state != "resolved" || resolvedReason != "condition-cleared" {
		t.Fatalf("episode state=%q resolved_reason=%q, want resolved/condition-cleared", state, resolvedReason)
	}
}
