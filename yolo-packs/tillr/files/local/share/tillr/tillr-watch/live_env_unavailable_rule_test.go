package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

func TestLiveEnvUnavailableRule(t *testing.T) {
	const ruleID = "live-env-unavailable"
	rules, err := watch.LoadRules("rules")
	if err != nil {
		t.Fatal(err)
	}
	idx := slices.IndexFunc(rules, func(rule watch.Rule) bool { return rule.ID == ruleID })
	if idx < 0 {
		t.Fatalf("missing %s rule", ruleID)
	}
	rule := rules[idx]
	if reason := rule.UnevaluatedReason(); reason != "" {
		t.Fatalf("rule %s is unevaluated: %s", ruleID, reason)
	}

	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	e := watch.Evaluator{Store: s, Rules: []watch.Rule{rule}, Clock: func() time.Time { return now }}
	appendEvent := func(kind, env string, at time.Time, payload any) {
		t.Helper()
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{Kind: kind, ObjectType: "environment", ObjectID: &env, At: at, Payload: body})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	pending := func() []watch.Notice {
		t.Helper()
		results, err := e.EvaluateRules(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(results) != 1 || results[0].ID != ruleID || results[0].Diagnostic() != "" || results[0].Skipped != 0 {
			t.Fatalf("unexpected evaluation results: %+v", results)
		}
		notices, err := e.Pending(ctx, "operator-session")
		if err != nil {
			t.Fatal(err)
		}
		return notices
	}

	if notices := pending(); len(notices) != 0 {
		t.Fatalf("empty store opened notices: %+v", notices)
	}

	appendEvent("drain.live-env-error", "staging-product", now, map[string]any{
		"environment": "staging-product",
		"check_id":    "product-live-smoke",
		"result":      "error",
		"reason":      "live environment unavailable (exit 75)",
		"log_path":    ".tillr/loop/live-logs/staging-product/abc-product-live-smoke.log",
	})
	first := pending()
	if len(first) != 1 || first[0].Bundle.RuleID != ruleID || first[0].Bundle.Subject != "staging-product" {
		t.Fatalf("want one notice for staging-product, got %+v", first)
	}
	if !strings.Contains(first[0].Bundle.Guidance.Summary, "staging-product") {
		t.Fatalf("unexpected summary: %q", first[0].Bundle.Guidance.Summary)
	}

	// Second error for same environment deduplicates into the same episode;
	// a second environment opens its own independent episode.
	now = now.Add(time.Minute)
	appendEvent("drain.live-env-error", "staging-product", now, map[string]any{
		"environment": "staging-product",
		"check_id":    "product-live-smoke",
		"result":      "stalled",
		"reason":      "live check stalled",
	})
	appendEvent("drain.live-env-error", "hardware-rig", now, map[string]any{
		"environment": "hardware-rig",
		"check_id":    "rig-smoke",
		"result":      "error",
		"reason":      "exit 75",
	})
	both := pending()
	if len(both) != 2 {
		t.Fatalf("want 2 deduplicated notices (one per environment), got %d: %+v", len(both), both)
	}
	for _, n := range both {
		if n.Bundle.Subject == "staging-product" && n.AlertID != first[0].AlertID {
			t.Fatalf("repeat error for staging-product replaced alert %s with %s", first[0].AlertID, n.AlertID)
		}
	}

	// drain.live-env-ok clears staging-product while leaving hardware-rig open.
	now = now.Add(time.Minute)
	appendEvent("drain.live-env-ok", "staging-product", now, map[string]any{
		"environment": "staging-product",
		"check_id":    "product-live-smoke",
		"result":      "ok",
	})
	afterOK := pending()
	if len(afterOK) != 1 || afterOK[0].Bundle.Subject != "hardware-rig" {
		t.Fatalf("want only hardware-rig open after staging-product recovered, got %+v", afterOK)
	}
}
