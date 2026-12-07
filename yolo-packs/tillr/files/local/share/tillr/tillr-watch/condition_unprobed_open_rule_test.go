package main

import (
	"bytes"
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

func TestConditionUnprobedOpenRule(t *testing.T) {
	const ruleID = "condition-unprobed-open"

	for _, kind := range []string{"item.condition-wait.added", "item.condition-wait.dropped", "condition.cleared"} {
		_ = event.Register(kind, "tillr-item")
	}

	rules, err := watch.LoadRules("rules")
	if err != nil {
		t.Fatal(err)
	}
	idx := slices.IndexFunc(rules, func(r watch.Rule) bool { return r.ID == ruleID })
	if idx < 0 {
		t.Fatalf("missing %s rule", ruleID)
	}
	rule := rules[idx]
	if rule.When.GroupBy != "condition_key" || rule.When.Pattern != watch.PredicateMatch ||
		rule.Delivery.Receiver != "operator-session" || rule.When.ClearWhen == nil {
		t.Fatalf("unexpected %s configuration: %+v", ruleID, rule)
	}

	var lintOut, lintErr bytes.Buffer
	if code := run(t.Context(), []string{"lint", "../.."}, &lintOut, &lintErr); code != 0 {
		t.Fatalf("tillr watch lint failed (%d): stdout=%q stderr=%q", code, lintOut.String(), lintErr.String())
	}

	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	e := watch.Evaluator{Store: s, Root: t.TempDir(), Rules: rules, Clock: func() time.Time { return now }}
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}

	appendCondEvent := func(kind, objType, objID string, payload map[string]any) {
		t.Helper()
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{Kind: kind, ObjectType: objType, ObjectID: &objID, At: now, Payload: body})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	evaluate := func() []watch.Notice {
		t.Helper()
		results, err := e.EvaluateRules(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, res := range results {
			if res.ID == ruleID && (res.Diagnostic() != "" || res.Skipped != 0) {
				t.Fatalf("unexpected evaluation result: %+v", res)
			}
		}
		n, err := e.Pending(ctx, "operator-session")
		if err != nil {
			t.Fatal(err)
		}
		return slices.DeleteFunc(n, func(n watch.Notice) bool { return n.Bundle.RuleID != ruleID })
	}
	episodeState := func(key string) (state, reason string) {
		t.Helper()
		if err := s.ReadTx(ctx, func(rd *store.Reader) error {
			return rd.QueryRow(`SELECT state, COALESCE(resolved_reason, '') FROM alert_episodes WHERE rule_id=? AND subject_key=? ORDER BY rowid DESC LIMIT 1`,
				ruleID, key).Scan(&state, &reason)
		}); err != nil {
			t.Fatal(err)
		}
		return
	}

	// Two items waiting on the same condition open one deduplicated episode.
	appendCondEvent("item.condition-wait.added", "item", "item-a", map[string]any{
		"item_id": "item-a", "condition_key": "models present", "label": "models present",
		"reason": "needs /opt/models/qwen-7b.gguf", "source": "request",
	})
	appendCondEvent("item.condition-wait.added", "item", "item-b", map[string]any{
		"item_id": "item-b", "condition_key": "models present", "label": "models present",
		"reason": "also needs qwen-7b.gguf", "source": "hand",
	})
	notices := evaluate()
	if len(notices) != 1 || notices[0].Bundle.Subject != "models present" {
		t.Fatalf("open notices after two waiters = %+v, want 1 for models present", notices)
	}

	// Dropping one waiter while another remains (remaining_waiters: 1) keeps the episode open.
	appendCondEvent("item.condition-wait.dropped", "item", "item-a", map[string]any{
		"condition_key": "models present", "via": "hand", "remaining_waiters": 1,
	})
	evaluate()
	if st, _ := episodeState("models present"); st != "open" {
		t.Fatalf("episode state with remaining_waiters=1 = %q, want open", st)
	}

	// Dropping the last waiter (remaining_waiters: 0) auto-resolves the episode.
	appendCondEvent("item.condition-wait.dropped", "item", "item-b", map[string]any{
		"condition_key": "models present", "via": "hand", "remaining_waiters": 0,
	})
	evaluate()
	if st, reason := episodeState("models present"); st != "resolved" || reason != "condition-cleared" {
		t.Fatalf("episode after remaining_waiters=0 = (%q, %q), want resolved/condition-cleared", st, reason)
	}

	// Reopening and emitting condition.cleared also auto-resolves the episode.
	now = now.Add(time.Minute)
	appendCondEvent("item.condition-wait.added", "item", "item-c", map[string]any{
		"item_id": "item-c", "condition_key": "models present", "label": "models present",
		"reason": "re-armed", "source": "request",
	})
	evaluate()
	if st, _ := episodeState("models present"); st != "open" {
		t.Fatalf("reopened episode state = %q, want open", st)
	}
	appendCondEvent("condition.cleared", "condition", "models present", map[string]any{
		"condition_key": "models present", "label": "models present",
		"cleared_epoch": 1, "via": "hand", "by": "owner", "reason": "weights present",
	})
	evaluate()
	if st, reason := episodeState("models present"); st != "resolved" || reason != "condition-cleared" {
		t.Fatalf("episode after condition.cleared = (%q, %q), want resolved/condition-cleared", st, reason)
	}
}
