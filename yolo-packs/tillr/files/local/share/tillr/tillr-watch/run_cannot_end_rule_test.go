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

	finish := func(runID string, fields map[string]any) {
		t.Helper()
		payload := map[string]any{
			"run_id":     runID,
			"item_id":    "item-" + runID,
			"item_title": "Fix ending",
			"lane_id":    "lane-7",
			"state":      "exited",
		}
		for k, v := range fields {
			payload[k] = v
		}
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{Kind: "run.finish", ObjectType: "run", ObjectID: &runID, At: now, Payload: body})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	submitted := map[string]any{"cause": "submitted", "source": "tool:land"}
	cases := []struct {
		name   string
		fields map[string]any
		fires  bool
	}{
		// A land refused and retried successfully before the finish: quiet.
		{"retry-submitted", map[string]any{"ending_call_failures": 2, "ending_call_failures_24h": 2, "stated_ending": submitted}, false},
		{"retry-obstacle", map[string]any{"ending_call_failures": 2, "stated_ending": map[string]any{"cause": "objection", "next_actor": "owner", "evidence": "q"}}, false},
		{"retry-settled-idle", map[string]any{"ending_call_failures": 2, "end_cause": "settled-idle"}, false},
		// Drain restart pauses the run; the final finish decides.
		{"paused", map[string]any{"ending_call_failures": 2, "state": "paused"}, false},
		// No refusal recorded: a run that exits without an ending is handled elsewhere.
		{"no-refusal", map[string]any{"stated_ending": map[string]any{"cause": "missing-output"}}, false},
		// One refused call that was never corrected: below the two-refusal minimum, quiet.
		{"one-refusal-missing-output", map[string]any{"ending_call_failures": 1, "ending_call_failures_24h": 1, "ending_call_failed": true, "stated_ending": map[string]any{"cause": "missing-output", "source": "silent-exit"}}, false},
		// Two refusals more than 24 hours apart, never corrected: no two fall within 24 hours, quiet.
		{"refusals-24h-apart", map[string]any{"ending_call_failures": 2, "ending_call_failures_24h": 1, "ending_call_failed": true, "stated_ending": map[string]any{"cause": "missing-output", "source": "silent-exit"}}, false},
		// Two refusals within 24 hours of each other, never corrected: the run ended without a valid ending.
		{"unanswered-missing-output", map[string]any{"ending_call_failures": 2, "ending_call_failures_24h": 2, "ending_call_failed": true, "stated_ending": map[string]any{"cause": "missing-output", "source": "silent-exit"}}, true},
		{"unanswered-no-stated-ending", map[string]any{"ending_call_failures": 3, "ending_call_failures_24h": 3, "ending_call_failed": true}, true},
	}
	for _, c := range cases {
		finish("run-"+c.name, c.fields)
	}

	results, err := e.EvaluateRules(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0].ID != ruleID || results[0].Diagnostic() != "" {
		t.Fatalf("unexpected evaluation results: %+v", results)
	}
	notices, err := e.Pending(ctx, "operator-session")
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, c := range cases {
		if c.fires {
			want = append(want, "run-"+c.name)
		}
	}
	var got []string
	for _, n := range notices {
		got = append(got, n.Bundle.Subject)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("notices for %v, want %v", got, want)
	}
	for _, n := range notices {
		if n.Bundle.Subject == "run-unanswered-missing-output" {
			summary := n.Bundle.Guidance.Summary
			for _, w := range []string{"item-run-unanswered-missing-output", "lane-7", "exited"} {
				if !strings.Contains(summary, w) {
					t.Fatalf("summary = %q, missing %q", summary, w)
				}
			}
		}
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

// A committed worker that keeps running verification is re-armed by the drain to its
// newest activity for the same commit, so the 15-minute not-ended alert does not fire
// from the original commit while the run is still making progress.
func TestDrainRunCommittedNotEndedRuleActiveVerificationNoFalsePositive(t *testing.T) {
	const ruleID = "drain-run-committed-not-ended"
	rule, ok := loadShippedRulesMap(t)[ruleID]
	if !ok {
		t.Fatalf("missing %s rule", ruleID)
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

	committed := func(at time.Time) {
		t.Helper()
		runID := "run-verify"
		body, _ := json.Marshal(map[string]any{
			"run_id":     "run-verify",
			"item_id":    "item-verify",
			"item_title": "Verify while committed",
			"lane_id":    "lane-9",
			"commit_sha": "feedface0001",
		})
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{Kind: "drain.run-committed", ObjectType: "run", ObjectID: &runID, At: at, Payload: body})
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
		if len(results) != 1 || results[0].Diagnostic() != "" {
			t.Fatalf("unexpected evaluation results: %+v", results)
		}
		notices, err := e.Pending(ctx, "operator-session")
		if err != nil {
			t.Fatal(err)
		}
		return notices
	}

	// The worker commits at 10:00.
	committed(now)

	// It keeps running verification; the drain re-arms the same commit at each
	// recorded activity. By 10:20 the original 15-minute clock would have fired, but the latest
	// activity is 10:19, so the run is still inside its threshold.
	for m := 1; m <= 19; m++ {
		now = now.Add(time.Minute)
		committed(now)
		if notices := evaluate(); len(notices) != 0 {
			t.Fatalf("at +%dm while verifying: unexpected notices %+v", m, notices)
		}
	}

	// Activity stops at 10:19. The alert fires 15 minutes later, not sooner.
	now = now.Add(14 * time.Minute)
	if notices := evaluate(); len(notices) != 0 {
		t.Fatalf("14m after last activity: unexpected notices %+v", notices)
	}
	now = now.Add(time.Minute)
	notices := evaluate()
	if len(notices) != 1 || notices[0].Bundle.Subject != "run-verify" {
		t.Fatalf("15m after last activity: got %+v, want one notice for run-verify", notices)
	}
}

// A same-commit re-arm that arrives after the alert has already opened at the original
// deadline clears the pending notice, and the alert opens again only at the new idle deadline.
func TestDrainRunCommittedNotEndedRuleLateRearmClearsOpenAlert(t *testing.T) {
	const ruleID = "drain-run-committed-not-ended"
	rule, ok := loadShippedRulesMap(t)[ruleID]
	if !ok {
		t.Fatalf("missing %s rule", ruleID)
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

	committed := func(at time.Time) {
		t.Helper()
		runID := "run-late-rearm"
		body, _ := json.Marshal(map[string]any{
			"run_id":     "run-late-rearm",
			"item_id":    "item-late-rearm",
			"item_title": "Late re-arm while committed",
			"lane_id":    "lane-9",
			"commit_sha": "feedface0002",
		})
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{Kind: "drain.run-committed", ObjectType: "run", ObjectID: &runID, At: at, Payload: body})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	pendingNotices := func() []watch.Notice {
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

	// The worker commits at 10:00 and stays silent, so the alert opens at 10:15.
	committed(now)
	now = now.Add(15 * time.Minute)
	if notices := pendingNotices(); len(notices) != 1 || notices[0].Bundle.Subject != "run-late-rearm" {
		t.Fatalf("at 10:15 without activity: got %+v, want one notice for run-late-rearm", notices)
	}

	// At 10:16 the drain re-arms the same commit to activity recorded at 10:15:30. The
	// pending notice clears at once.
	now = now.Add(time.Minute)
	committed(time.Date(2026, 12, 1, 10, 15, 30, 0, time.UTC))
	if notices := pendingNotices(); len(notices) != 0 {
		t.Fatalf("at 10:16 after late re-arm: notice still pending: %+v", notices)
	}

	// The alert opens again only at the new idle deadline, 10:30:30.
	now = time.Date(2026, 12, 1, 10, 30, 29, 0, time.UTC)
	if notices := pendingNotices(); len(notices) != 0 {
		t.Fatalf("at 10:30:29 before new deadline: unexpected notices %+v", notices)
	}
	now = time.Date(2026, 12, 1, 10, 30, 30, 0, time.UTC)
	if notices := pendingNotices(); len(notices) != 1 || notices[0].Bundle.Subject != "run-late-rearm" {
		t.Fatalf("at 10:30:30 new deadline: got %+v, want one notice for run-late-rearm", notices)
	}
}
