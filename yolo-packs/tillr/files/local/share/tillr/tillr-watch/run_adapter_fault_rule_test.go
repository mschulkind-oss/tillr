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

func TestRunAdapterFaultRuleOpensOnTheFirstEventAndClearsOnFinish(t *testing.T) {
	const ruleID = "run-adapter-fault"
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
	now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	e := watch.Evaluator{Store: s, Rules: []watch.Rule{rule}, Clock: func() time.Time { return now }}
	appendEvent := func(kind string, payload map[string]any) {
		t.Helper()
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		id := payload["run_id"].(string)
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{Kind: kind, ObjectType: "run", ObjectID: &id, At: now, Payload: body})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	pending := func() []watch.Notice {
		t.Helper()
		if _, err := e.EvaluateRules(ctx); err != nil {
			t.Fatal(err)
		}
		notices, err := e.Pending(ctx, "operator-session")
		if err != nil {
			t.Fatal(err)
		}
		return notices
	}
	if n := pending(); len(n) != 0 {
		t.Fatalf("empty store opened notices: %+v", n)
	}
	appendEvent("run.adapter-fault", map[string]any{"run_id": "run-a", "lane_id": "lane-6", "call_id": "toolu_1", "session_id": "sess-1"})
	got := pending()
	if len(got) != 1 || got[0].Bundle.RuleID != ruleID || got[0].Bundle.Subject != "run-a" || got[0].Bundle.Severity != "warning" {
		t.Fatalf("want one warning for run-a on the first event, got %+v", got)
	}
	for _, want := range []string{"run-a", "lane-6", "toolu_1", "sess-1"} {
		if !strings.Contains(got[0].Bundle.Guidance.Summary, want) {
			t.Fatalf("summary %q does not name %q", got[0].Bundle.Guidance.Summary, want)
		}
	}
	appendEvent("run.finish", map[string]any{"run_id": "run-a", "state": "exited"})
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	if st, err := e.ReadStatus(ctx, func(string) (bool, error) { return false, nil }); err != nil || len(st.Alerts) != 0 {
		t.Fatalf("finish should resolve the episode, got %+v (err=%v)", st.Alerts, err)
	}
}
