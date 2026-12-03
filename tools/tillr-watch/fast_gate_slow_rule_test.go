package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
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

func TestFastGateSlowRules(t *testing.T) {
	rules, err := watch.LoadRules("rules")
	if err != nil {
		t.Fatal(err)
	}
	findRule := func(id, group string, window time.Duration, clear bool) watch.Rule {
		t.Helper()
		idx := slices.IndexFunc(rules, func(r watch.Rule) bool { return r.ID == id })
		if idx < 0 {
			t.Fatalf("missing rule %s", id)
		}
		r := rules[idx]
		if r.Scope != "core" || r.Severity != "warning" || !r.Enabled ||
			!slices.Equal(r.Reads.Events, []string{wire.FastGateTimingKind}) || len(r.Reads.Projections) != 0 ||
			r.When.Pattern != watch.PredicateMatch || r.When.GroupBy != group || r.When.Window != window ||
			r.When.Match == nil || (r.When.ClearWhen != nil) != clear || r.Delivery.Receiver != "triage" {
			t.Fatalf("unexpected configuration for %s: %+v", id, r)
		}
		return r
	}
	runRule := findRule("fast-gate-run-slow", "slowest_check", time.Hour, false)
	medianRule := findRule("fast-gate-median-slow", "global", 24*time.Hour, true)

	fixture := func(t *testing.T, rule watch.Rule) (func(time.Time, map[string]any), func() []watch.Notice, func() []watch.AlertStatus, time.Time) {
		t.Helper()
		ctx := context.Background()
		s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
		e := watch.Evaluator{Store: s, Rules: []watch.Rule{rule}, Clock: func() time.Time { return now }}
		n := 0
		appendTiming := func(at time.Time, payload map[string]any) {
			t.Helper()
			n++
			run := fmt.Sprintf("run-%d", n)
			body, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				_, err := tx.Append(event.Event{Kind: wire.FastGateTimingKind, ObjectType: "run", ObjectID: &run, At: at, Payload: body})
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
				t.Fatalf("evaluation diagnostic: %+v", results)
			}
			notices, err := e.Pending(ctx, "tillr-triage")
			if err != nil {
				t.Fatal(err)
			}
			return notices
		}
		openAlerts := func() []watch.AlertStatus {
			t.Helper()
			results, err := e.EvaluateRules(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if len(results) != 1 || results[0].Diagnostic() != "" {
				t.Fatalf("evaluation diagnostic: %+v", results)
			}
			st, err := e.ReadStatus(ctx, func(string) (bool, error) { return false, nil })
			if err != nil {
				t.Fatal(err)
			}
			return st.Alerts
		}
		return appendTiming, pending, openAlerts, now
	}

	t.Run("run", func(t *testing.T) {
		appendTiming, pending, _, now := fixture(t, runRule)
		appendTiming(now.Add(-2*time.Hour), map[string]any{"wall_ms": 61000, "slowest_check": "old-check"})
		appendTiming(now, map[string]any{"wall_ms": 59000, "slowest_check": "quiet-check"})
		appendTiming(now, map[string]any{"wall_ms": 60000, "slowest_check": "boundary-check"})
		if notices := pending(); len(notices) != 0 {
			t.Fatalf("59s, 60s boundary, and out-of-window runs should not alert: %+v", notices)
		}
		appendTiming(now, map[string]any{"wall_ms": 61000, "slowest_check": "go-test:example"})
		notices := pending()
		if len(notices) != 1 || notices[0].Bundle.Subject != "go-test:example" {
			t.Fatalf("expected named slowest check: %+v", notices)
		}
		guidance := notices[0].Bundle.Guidance
		if !strings.Contains(guidance.Summary, "go-test:example") || !strings.Contains(guidance.Summary, "longer than 60000 ms") ||
			!strings.Contains(guidance.Summary, "latest 61000 ms") ||
			!strings.Contains(strings.Join(guidance.Check, " "), "gate.timing.jsonl") ||
			!strings.Contains(strings.Join(guidance.Check, " "), "tillr-trace slow --json") ||
			!strings.Contains(strings.Join(guidance.Check, " "), "unmeasured") {
			t.Fatalf("missing rendered check or investigation guidance: %+v", guidance)
		}
		firstID := notices[0].AlertID
		appendTiming(now, map[string]any{"wall_ms": 60001, "slowest_check": "go-test:example"})
		appendTiming(now, map[string]any{"wall_ms": 59000, "slowest_check": "go-test:example"})
		if again := pending(); len(again) != 1 || again[0].AlertID != firstID {
			t.Fatalf("repeat slow run or faster run should retain the episode: %+v", again)
		}
		appendTiming(now, map[string]any{"wall_ms": 60001, "slowest_check": "unmeasured"})
		notices = pending()
		idx := slices.IndexFunc(notices, func(n watch.Notice) bool { return n.Bundle.Subject == "unmeasured" })
		if len(notices) != 2 || idx < 0 {
			t.Fatalf("expected a separate unmeasured alert: %+v", notices)
		}
		guidance = notices[idx].Bundle.Guidance
		if !strings.Contains(guidance.Summary, "unmeasured") || !strings.Contains(strings.Join(guidance.Check, " "), "no check") {
			t.Fatalf("unmeasured fallback not explained: %+v", guidance)
		}
	})

	t.Run("median", func(t *testing.T) {
		appendTiming, pending, openAlerts, now := fixture(t, medianRule)
		appendTiming(now.Add(-25*time.Hour), map[string]any{"wall_ms": 1, "slowest_check": "x", "median20_wall_ms": 90001})
		appendTiming(now, map[string]any{"wall_ms": 1, "slowest_check": "x"})
		appendTiming(now, map[string]any{"wall_ms": 1, "slowest_check": "x", "median20_wall_ms": 89999})
		appendTiming(now, map[string]any{"wall_ms": 1, "slowest_check": "x", "median20_wall_ms": 90000})
		if notices := pending(); len(notices) != 0 {
			t.Fatalf("absent, boundary, or out-of-window median alerted: %+v", notices)
		}
		appendTiming(now, map[string]any{"wall_ms": 1, "slowest_check": "x", "median20_wall_ms": 90001})
		notices := pending()
		if len(notices) != 1 || notices[0].Bundle.Subject != "global" {
			t.Fatalf("expected median alert: %+v", notices)
		}
		firstID := notices[0].AlertID
		if !strings.Contains(notices[0].Bundle.Guidance.Summary, "90001 ms") || !strings.Contains(notices[0].Bundle.Guidance.Summary, "exceeded 90000 ms") {
			t.Fatalf("median summary missing observed or threshold value: %q", notices[0].Bundle.Guidance.Summary)
		}
		check := strings.Join(notices[0].Bundle.Guidance.Check, " ")
		if !strings.Contains(check, wire.FastGateTimingKind) || !strings.Contains(check, "per-run") || !strings.Contains(check, "tillr-trace slow --json") {
			t.Fatalf("median guidance does not point to timing events, per-run alerts, and tillr-trace slow --json: %s", check)
		}
		appendTiming(now, map[string]any{"wall_ms": 1, "slowest_check": "x"})
		if notices := pending(); len(notices) != 1 || notices[0].AlertID != firstID {
			t.Fatalf("absent median must not clear the alert: %+v", notices)
		}
		appendTiming(now, map[string]any{"wall_ms": 1, "slowest_check": "x", "median20_wall_ms": 90000})
		if alerts := openAlerts(); len(alerts) != 0 {
			t.Fatalf("median at threshold should resolve: %+v", alerts)
		}
		appendTiming(now, map[string]any{"wall_ms": 1, "slowest_check": "x", "median20_wall_ms": 90001})
		alerts := openAlerts()
		if len(alerts) != 1 || alerts[0].ID != firstID || alerts[0].OccurrenceCount != 2 {
			t.Fatalf("subsequent rise should reuse unsettled episode in place: first=%s got=%+v", firstID, alerts)
		}
	})
}

func TestShippedRuleThresholdOverrides(t *testing.T) {
	overrideDir := t.TempDir()
	overrideTOML := `
[[override]]
id = "fast-gate-run-slow"
[override.thresholds]
wall_ms = 420000

[[override]]
id = "fast-gate-median-slow"
[override.thresholds]
median20_wall_ms = 450000

[[override]]
id = "drain-base-replay-slow"
[override.when]
threshold_duration = "90m"

[[override]]
id = "gate-verdict-overdue"
[override.when]
threshold_duration = "7205s"
`
	if err := os.WriteFile(filepath.Join(overrideDir, "overrides.toml"), []byte(overrideTOML), 0o644); err != nil {
		t.Fatal(err)
	}
	rules, err := watch.LoadRuleLayers(os.DirFS("rules"), overrideDir)
	if err != nil {
		t.Fatal(err)
	}
	byID := make(map[string]watch.Rule, len(rules))
	for _, r := range rules {
		byID[r.ID] = r
	}

	t.Run("fast-gate-run-slow", func(t *testing.T) {
		ctx := context.Background()
		s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		now := time.Date(2026, 11, 27, 1, 36, 0, 0, time.UTC)
		e := watch.Evaluator{Store: s, Rules: []watch.Rule{byID["fast-gate-run-slow"]}, Clock: func() time.Time { return now }}
		appendTiming := func(run string, wallMS int64) {
			body, _ := json.Marshal(map[string]any{"wall_ms": wallMS, "slowest_check": "go-test:slow"})
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				_, err := tx.Append(event.Event{Kind: wire.FastGateTimingKind, ObjectType: "run", ObjectID: &run, At: now, Payload: body})
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}
		appendTiming("run-under", 420000)
		if _, err := e.EvaluateRules(ctx); err != nil {
			t.Fatal(err)
		}
		if notices, err := e.Pending(ctx, "tillr-triage"); err != nil || len(notices) != 0 {
			t.Fatalf("420000ms at overridden threshold should not alert: notices=%+v err=%v", notices, err)
		}
		appendTiming("run-over", 435000)
		if _, err := e.EvaluateRules(ctx); err != nil {
			t.Fatal(err)
		}
		notices, err := e.Pending(ctx, "tillr-triage")
		if err != nil || len(notices) != 1 {
			t.Fatalf("expected 1 alert above overridden threshold: notices=%+v err=%v", notices, err)
		}
		summary := notices[0].Bundle.Guidance.Summary
		if !strings.Contains(summary, "420000 ms") || !strings.Contains(summary, "435000 ms") {
			t.Fatalf("expected overridden threshold 420000 ms and observed 435000 ms in summary: %q", summary)
		}
	})

	t.Run("fast-gate-median-slow", func(t *testing.T) {
		ctx := context.Background()
		s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		now := time.Date(2026, 11, 27, 1, 36, 0, 0, time.UTC)
		e := watch.Evaluator{Store: s, Rules: []watch.Rule{byID["fast-gate-median-slow"]}, Clock: func() time.Time { return now }}
		appendMedian := func(run string, medianMS int64) {
			body, _ := json.Marshal(map[string]any{"wall_ms": 1000, "slowest_check": "x", "median20_wall_ms": medianMS})
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				_, err := tx.Append(event.Event{Kind: wire.FastGateTimingKind, ObjectType: "run", ObjectID: &run, At: now, Payload: body})
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}
		appendMedian("run-under", 450000)
		if _, err := e.EvaluateRules(ctx); err != nil {
			t.Fatal(err)
		}
		if notices, err := e.Pending(ctx, "tillr-triage"); err != nil || len(notices) != 0 {
			t.Fatalf("450000ms at overridden median threshold should not alert: notices=%+v err=%v", notices, err)
		}
		appendMedian("run-over", 460000)
		if _, err := e.EvaluateRules(ctx); err != nil {
			t.Fatal(err)
		}
		notices, err := e.Pending(ctx, "tillr-triage")
		if err != nil || len(notices) != 1 {
			t.Fatalf("expected 1 median alert above overridden threshold: notices=%+v err=%v", notices, err)
		}
		summary := notices[0].Bundle.Guidance.Summary
		if !strings.Contains(summary, "450000 ms") || !strings.Contains(summary, "460000 ms") {
			t.Fatalf("expected overridden threshold 450000 ms and observed 460000 ms in summary: %q", summary)
		}
	})

	t.Run("duration-without-event-overrides", func(t *testing.T) {
		ctx := context.Background()
		s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		start := time.Date(2026, 11, 27, 1, 0, 0, 0, time.UTC)
		now := start
		e := watch.Evaluator{
			Store: s,
			Root:  t.TempDir(),
			Rules: []watch.Rule{byID["drain-base-replay-slow"], byID["gate-verdict-overdue"]},
			Clock: func() time.Time { return now },
		}
		if _, err := e.EvaluateRules(ctx); err != nil {
			t.Fatal(err)
		}
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			runID := "run-replay-1"
			body1, _ := json.Marshal(map[string]any{"run_id": runID, "base_sha": "abc123", "item_id": "item-1", "checks": "go-test"})
			if _, err := tx.Append(event.Event{Kind: "drain.base-replay-started", ObjectType: "run", ObjectID: &runID, At: start, Payload: body1}); err != nil {
				return err
			}
			gateRun := "run-gate-1"
			body2, _ := json.Marshal(map[string]any{"item_id": "item-2", "lane_id": "lane-2"})
			_, err := tx.Append(event.Event{Kind: "gate.started", ObjectType: "run", ObjectID: &gateRun, At: start, Payload: body2})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		now = start.Add(125 * time.Minute)
		if _, err := e.EvaluateRules(ctx); err != nil {
			t.Fatal(err)
		}
		notices, err := e.Pending(ctx, "operator-session")
		if err != nil || len(notices) != 2 {
			t.Fatalf("expected 2 operator-session alerts: notices=%+v err=%v", notices, err)
		}
		var replaySummary, gateSummary string
		for _, n := range notices {
			switch n.Bundle.RuleID {
			case "drain-base-replay-slow":
				replaySummary = n.Bundle.Guidance.Summary
			case "gate-verdict-overdue":
				gateSummary = n.Bundle.Guidance.Summary
			}
		}
		if !strings.Contains(replaySummary, "limit 90m") {
			t.Fatalf("expected overridden limit 90m in drain-base-replay-slow summary: %q", replaySummary)
		}
		if !strings.Contains(gateSummary, "limit 7205s") {
			t.Fatalf("expected overridden limit 7205s in gate-verdict-overdue summary: %q", gateSummary)
		}
	})
}
