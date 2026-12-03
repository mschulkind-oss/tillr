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

func TestLiveCheckPreexistingRedRule(t *testing.T) {
	const ruleID = "live-check-preexisting-red"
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
	appendRun := func(checkID string, payload map[string]any) {
		t.Helper()
		payload["check_id"] = checkID
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{Kind: "drain.live-run", ObjectType: "check", ObjectID: &checkID, At: now, Payload: body})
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

	// A convicted (non pre-existing) failure does not open an episode.
	appendRun("product-live-smoke", map[string]any{"result": "fail", "item_id": "item-a"})
	if n := pending(); len(n) != 0 {
		t.Fatalf("ordinary failure opened notices: %+v", n)
	}

	appendRun("product-live-smoke", map[string]any{
		"result": "fail", "attribution": "pre-existing", "evaluated_commit": "abc123",
		"log_path": ".tillr/loop/live-logs/staging/abc123-product-live-smoke.log",
	})
	first := pending()
	if len(first) != 1 || first[0].Bundle.RuleID != ruleID || first[0].Bundle.Subject != "product-live-smoke" {
		t.Fatalf("want one notice for product-live-smoke, got %+v", first)
	}
	if !strings.Contains(first[0].Bundle.Guidance.Summary, "product-live-smoke") {
		t.Fatalf("unexpected summary: %q", first[0].Bundle.Guidance.Summary)
	}

	now = now.Add(time.Minute)
	appendRun("product-live-smoke", map[string]any{"result": "fail", "attribution": "pre-existing", "evaluated_commit": "abc123"})
	again := pending()
	if len(again) != 1 || again[0].AlertID != first[0].AlertID {
		t.Fatalf("repeat observation must deduplicate, got %+v", again)
	}

	now = now.Add(time.Minute)
	appendRun("product-live-smoke", map[string]any{"result": "pass", "evaluated_commit": "def456"})
	if n := pending(); len(n) != 0 {
		t.Fatalf("passing run must clear the episode, got %+v", n)
	}
}
