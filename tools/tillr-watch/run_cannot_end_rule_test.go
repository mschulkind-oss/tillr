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

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

func loadShippedRulesMap(t *testing.T) map[string]watch.Rule {
	t.Helper()
	rules, err := watch.LoadRules("rules")
	if err != nil {
		t.Fatal(err)
	}
	byID := make(map[string]watch.Rule, len(rules))
	for _, r := range rules {
		byID[r.ID] = r
	}
	return byID
}

func TestRunCannotEndRulesLint(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"lint", "../.."}, &stdout, &stderr); code != 0 {
		t.Fatalf("tillr watch lint failed (%d): stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
}

func TestRunRepromptedRule(t *testing.T) {
	const ruleID = "run-reprompted"
	rule, ok := loadShippedRulesMap(t)[ruleID]
	if !ok {
		t.Fatalf("missing %s rule", ruleID)
	}
	if rule.Severity != "high" {
		t.Fatalf("severity = %q, want high", rule.Severity)
	}

	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	e := watch.Evaluator{Store: s, Rules: []watch.Rule{rule}, Clock: func() time.Time { return now }}
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}

	appendEvent := func(kind, runID string, payload any, at time.Time) {
		t.Helper()
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{Kind: kind, ObjectType: "run", ObjectID: &runID, At: at, Payload: body})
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

	// Healthy run never re-prompted stays quiet.
	appendEvent("run.finish", "run-healthy", map[string]any{"run_id": "run-healthy", "state": "exited"}, now)
	if notices := pending(); len(notices) != 0 {
		t.Fatalf("healthy run opened notices: %+v", notices)
	}

	// Two re-prompts stay quiet; third fires.
	for i := 1; i <= 2; i++ {
		appendEvent("run.reprompt", "run-stuck", map[string]any{
			"run_id":     "run-stuck",
			"item_id":    "item-reprompt",
			"item_title": "Fix stuck build",
			"lane_id":    "lane-1",
			"count":      i,
		}, now.Add(time.Duration(i)*time.Minute))
	}
	if notices := pending(); len(notices) != 0 {
		t.Fatalf("two re-prompts opened notices: %+v", notices)
	}

	now = now.Add(5 * time.Minute)
	appendEvent("run.reprompt", "run-stuck", map[string]any{
		"run_id":     "run-stuck",
		"item_id":    "item-reprompt",
		"item_title": "Fix stuck build",
		"lane_id":    "lane-1",
		"count":      3,
	}, now)
	notices := pending()
	if len(notices) != 1 || notices[0].Bundle.Subject != "run-stuck" {
		t.Fatalf("three re-prompts: got %+v, want one notice for run-stuck", notices)
	}
	summary := notices[0].Bundle.Guidance.Summary
	if !strings.Contains(summary, "Fix stuck build") || !strings.Contains(summary, "run-stuck") || !strings.Contains(summary, "4m") {
		t.Fatalf("summary = %q, want item title, run, and elapsed", summary)
	}
	if !slices.Contains(notices[0].Bundle.Guidance.Do, "Save the lane's commit under a ref, end the run, and retry the item.") {
		t.Fatalf("do = %+v, want one-line remedy", notices[0].Bundle.Guidance.Do)
	}

	// Terminal finish clears the alert.
	now = now.Add(time.Minute)
	appendEvent("run.finish", "run-stuck", map[string]any{"run_id": "run-stuck", "state": "exited"}, now)
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	if st, err := e.ReadStatus(ctx, func(string) (bool, error) { return false, nil }); err != nil || len(st.Alerts) != 0 {
		t.Fatalf("finished run kept alert open: %+v (err=%v)", st.Alerts, err)
	}
}

func TestRunEndingCallFailedRule(t *testing.T) {
	const ruleID = "run-ending-call-failed"
	rule, ok := loadShippedRulesMap(t)[ruleID]
	if !ok {
		t.Fatalf("missing %s rule", ruleID)
	}
	if rule.Severity != "high" {
		t.Fatalf("severity = %q, want high", rule.Severity)
	}

	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	e := watch.Evaluator{Store: s, Rules: []watch.Rule{rule}, Clock: func() time.Time { return now }}
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}

	appendEndingCallFailed := func(count int) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{
			"run_id":     "run-err",
			"item_id":    "item-err",
			"item_title": "Repair gate check",
			"lane_id":    "lane-2",
			"tool":       "land",
			"error":      "land refused: base is not an ancestor",
			"count":      count,
		})
		runID := "run-err"
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{Kind: "run.ending-call-failed", ObjectType: "run", ObjectID: &runID, At: now, Payload: body})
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
		if len(results) != 1 || results[0].Diagnostic() != "" {
			t.Fatalf("unexpected evaluation results: %+v", results)
		}
		notices, err := e.Pending(ctx, "operator-session")
		if err != nil {
			t.Fatal(err)
		}
		return notices
	}

	// A single recoverable land refusal stays quiet: the worker retries on its next call.
	appendEndingCallFailed(1)
	if notices := pending(); len(notices) != 0 {
		t.Fatalf("single ending-call failure opened notices: %+v", notices)
	}

	// A second failure in the same run is no longer a one-off and fires.
	now = now.Add(time.Minute)
	appendEndingCallFailed(2)
	notices := pending()
	if len(notices) != 1 || notices[0].Bundle.Subject != "run-err" {
		t.Fatalf("got %+v, want one notice for run-err", notices)
	}
	summary := notices[0].Bundle.Guidance.Summary
	for _, want := range []string{"Repair gate check", "run-err", "land", "land refused: base is not an ancestor"} {
		if !strings.Contains(summary, want) {
			t.Fatalf("summary = %q, missing %q", summary, want)
		}
	}
	if !slices.Contains(notices[0].Bundle.Guidance.Do, "Save the lane's commit under a ref, end the run, and retry the item.") {
		t.Fatalf("do = %+v, want one-line remedy", notices[0].Bundle.Guidance.Do)
	}
}

func TestDrainRunCommittedNotEndedRule(t *testing.T) {
	const ruleID = "drain-run-committed-not-ended"
	rule, ok := loadShippedRulesMap(t)[ruleID]
	if !ok {
		t.Fatalf("missing %s rule", ruleID)
	}
	if rule.Severity != "high" {
		t.Fatalf("severity = %q, want high", rule.Severity)
	}

	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	e := watch.Evaluator{Store: s, Rules: []watch.Rule{rule}, Clock: func() time.Time { return now }}
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}

	appendEvent := func(kind, runID string, payload any, at time.Time) {
		t.Helper()
		body, _ := json.Marshal(payload)
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{Kind: kind, ObjectType: "run", ObjectID: &runID, At: at, Payload: body})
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
		if len(results) != 1 || results[0].Diagnostic() != "" {
			t.Fatalf("unexpected evaluation results: %+v", results)
		}
		notices, err := e.Pending(ctx, "operator-session")
		if err != nil {
			t.Fatal(err)
		}
		return notices
	}

	appendEvent("drain.run-committed", "run-commit", map[string]any{
		"run_id":     "run-commit",
		"item_id":    "item-commit",
		"item_title": "Add watch alert",
		"lane_id":    "lane-4",
		"commit_sha": "deadbeef1234",
	}, now)

	// Before 15 minutes: quiet.
	now = now.Add(14 * time.Minute)
	if notices := pending(); len(notices) != 0 {
		t.Fatalf("before 15m opened notices: %+v", notices)
	}

	// At 15 minutes: fires.
	now = now.Add(1 * time.Minute)
	notices := pending()
	if len(notices) != 1 || notices[0].Bundle.Subject != "run-commit" {
		t.Fatalf("at 15m: got %+v, want one notice for run-commit", notices)
	}
	summary := notices[0].Bundle.Guidance.Summary
	for _, want := range []string{"Add watch alert", "run-commit", "15m"} {
		if !strings.Contains(summary, want) {
			t.Fatalf("summary = %q, missing %q", summary, want)
		}
	}
	if !slices.Contains(notices[0].Bundle.Guidance.Do, "Save the lane's commit under a ref, end the run, and retry the item.") {
		t.Fatalf("do = %+v, want one-line remedy", notices[0].Bundle.Guidance.Do)
	}

	// A new commit resets the 15-minute clock.
	appendEvent("drain.run-committed", "run-commit", map[string]any{
		"run_id":     "run-commit",
		"item_id":    "item-commit",
		"item_title": "Add watch alert",
		"lane_id":    "lane-4",
		"commit_sha": "cafebabe5678",
	}, now)
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	if st, err := e.ReadStatus(ctx, func(string) (bool, error) { return false, nil }); err != nil || len(st.Alerts) != 0 {
		t.Fatalf("after new commit kept alert open: %+v (err=%v)", st.Alerts, err)
	}
}
