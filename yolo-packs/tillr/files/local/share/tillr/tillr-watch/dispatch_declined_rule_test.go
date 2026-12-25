package main

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

func TestDrainDispatchDeclinedRule(t *testing.T) {
	const ruleID = "drain-dispatch-declined"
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
	now := time.Date(2026, 11, 21, 22, 30, 0, 0, time.UTC)
	e := watch.Evaluator{Store: s, Rules: []watch.Rule{rule}, Clock: func() time.Time { return now }}
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	n := 0
	decline := func(item, reason string, at time.Time) {
		t.Helper()
		n++
		body, err := json.Marshal(map[string]string{
			"decision_id": fmt.Sprintf("dec-%d", n),
			"lane_id":     "lane-1",
			"run_id":      fmt.Sprintf("run-%d", n),
			"reason":      reason,
			"waiting_on":  "lane-1",
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{
				Kind:       "drain.dispatch-declined",
				ObjectType: "item",
				ObjectID:   &item,
				At:         at,
				Payload:    body,
			})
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
		notices, err := e.Pending(ctx, "tillr-triage")
		if err != nil {
			t.Fatal(err)
		}
		return notices
	}

	// One event outside the ten-minute window and two inside stay quiet for item-a,
	// even with concurrent declines on another item, three agent-limit declines
	// on item-waiting (waiting for a free lane is not an alert), or three
	// active-lease declines on item-running (item already has a live run).
	decline("item-waiting", "agent-limit", now.Add(-6*time.Minute))
	decline("item-waiting", "agent-limit", now.Add(-3*time.Minute))
	decline("item-waiting", "agent-limit", now)
	decline("item-running", "lane has an active lease", now.Add(-6*time.Minute))
	decline("item-running", "lane has an active lease", now.Add(-3*time.Minute))
	decline("item-running", "lane has an active lease", now)
	decline("item-a", "item or lane state changed since planning", now.Add(-11*time.Minute))
	decline("item-a", "item or lane state changed since planning", now.Add(-6*time.Minute))
	decline("item-a", "item or lane state changed since planning", now.Add(-2*time.Minute))
	decline("item-b", "agent-limit", now.Add(-4*time.Minute))
	decline("item-b", "lane-1 is still finishing previous run", now.Add(-3*time.Minute))
	decline("item-b", "lane-1 is still finishing previous run", now.Add(-1*time.Minute))
	// Cap holds are capacity waits too: three backend-, seat- or work-capped declines on
	// item-capped stay quiet, as agent-limit does.
	decline("item-capped", "backend-capped", now.Add(-5*time.Minute))
	decline("item-capped", "seat-capped", now.Add(-4*time.Minute))
	decline("item-capped", "work-capped", now.Add(-3*time.Minute))
	if notices := pending(); len(notices) != 0 {
		t.Fatalf("agent-limit and cap-capped declines or two non-agent-limit declines in ten minutes should stay quiet, got %+v", notices)
	}

	// The third decline in ten minutes for item-a opens one foreground alert for item-a.
	decline("item-a", "item or lane state changed since planning", now)
	notices := pending()
	if len(notices) != 1 || notices[0].Bundle.RuleID != ruleID || notices[0].Bundle.Subject != "item-a" {
		t.Fatalf("want one notice for item-a at three declines, got %+v", notices)
	}
	guidance := notices[0].Bundle.Guidance
	allGuidance := strings.ToLower(strings.Join(append(slices.Clone(guidance.Check), guidance.Do...), " "))
	if !strings.Contains(guidance.Summary, "item-a") ||
		!strings.Contains(guidance.Summary, "3") ||
		!strings.Contains(allGuidance, "tillr drain why item-a") ||
		!strings.Contains(allGuidance, "decline reason") {
		t.Fatalf("notice lacks subject, count, or guidance to run tillr drain why and read the decline reason: %+v", guidance)
	}

	// A fourth decline in the same window keeps the single open alert episode.
	decline("item-a", "item or lane state changed since planning", now)
	if again := pending(); len(again) != 1 || again[0].AlertID != notices[0].AlertID {
		t.Fatalf("fourth decline should keep the same alert open, got %+v", again)
	}

	// Once fewer than three declines remain in the ten-minute window, the alert resolves.
	now = now.Add(9 * time.Minute)
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	if st, err := e.ReadStatus(ctx, func(string) (bool, error) { return false, nil }); err != nil || len(st.Alerts) != 0 {
		t.Fatalf("alert should resolve once fewer than three declines remain in ten minutes, got %+v (err=%v)", st.Alerts, err)
	}
}
