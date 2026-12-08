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

func TestReadFaceSlowRules(t *testing.T) {
	rules, err := watch.LoadRules("rules")
	if err != nil {
		t.Fatal(err)
	}
	findRule := func(id, severity string, window time.Duration, hasClear bool) watch.Rule {
		t.Helper()
		idx := slices.IndexFunc(rules, func(r watch.Rule) bool { return r.ID == id })
		if idx < 0 {
			t.Fatalf("missing rule %s", id)
		}
		r := rules[idx]
		if r.Scope != "core" || r.Severity != severity || !r.Enabled ||
			!slices.Equal(r.Reads.Events, []string{wire.ReadFaceTimingKind}) || len(r.Reads.Projections) != 0 ||
			r.When.Pattern != watch.PredicateMatch || r.When.GroupBy != "face" || r.When.Window != window ||
			r.When.Match == nil || (r.When.ClearWhen != nil) != hasClear ||
			r.Delivery.Remediation != watch.RemediationAutoItem || r.Delivery.Receiver != "triage" {
			t.Fatalf("unexpected configuration for %s: %+v", id, r)
		}
		return r
	}

	medianRule := findRule("read-face-median-slow", "warning", 24*time.Hour, true)
	if medianRule.Thresholds["median12_wall_ms"] != 35000 {
		t.Fatalf("expected read-face-median-slow threshold median12_wall_ms=35000, got %+v", medianRule.Thresholds)
	}
	sampleRule := findRule("read-face-sample-slow", "warning", time.Hour, false)
	if sampleRule.Thresholds["wall_ms"] != 84000 {
		t.Fatalf("expected read-face-sample-slow threshold wall_ms=84000, got %+v", sampleRule.Thresholds)
	}
	failedRule := findRule("read-face-failed", "high", 0, true)

	fixture := func(t *testing.T, rule watch.Rule) (
		appendTiming func(time.Time, string, map[string]any),
		pending func() []watch.Notice,
		openAlerts func() []watch.AlertStatus,
		setNow func(time.Time),
		start time.Time,
	) {
		t.Helper()
		ctx := context.Background()
		s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		now := time.Date(2026, 12, 6, 19, 5, 0, 0, time.UTC)
		e := watch.Evaluator{Store: s, Rules: []watch.Rule{rule}, Clock: func() time.Time { return now }}
		// Establish rule load baseline before appending events.
		if _, err := e.EvaluateRules(ctx); err != nil {
			t.Fatal(err)
		}
		appendTiming = func(at time.Time, face string, payload map[string]any) {
			t.Helper()
			payload["face"] = face
			body, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				_, err := tx.Append(event.Event{Kind: wire.ReadFaceTimingKind, ObjectType: "read_face", ObjectID: &face, At: at, Payload: body})
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}
		pending = func() []watch.Notice {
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
		openAlerts = func() []watch.AlertStatus {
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
		setNow = func(t time.Time) { now = t }
		return appendTiming, pending, openAlerts, setNow, now
	}

	t.Run("median", func(t *testing.T) {
		appendTiming, pending, openAlerts, setNow, now := fixture(t, medianRule)
		// Out-of-window, failed, absent-median, and at-or-below-threshold samples must not alert.
		appendTiming(now.Add(-25*time.Hour), "drain.why", map[string]any{"wall_ms": 40000, "exit_code": 0, "median12_wall_ms": 36000, "wal_bytes": 290645432, "event_head_seq": 639000})
		appendTiming(now, "drain.why", map[string]any{"wall_ms": 40000, "exit_code": 1, "median12_wall_ms": 36000, "wal_bytes": 290645432, "event_head_seq": 639001, "error": "boom"})
		appendTiming(now, "drain.why", map[string]any{"wall_ms": 17000, "exit_code": 0, "wal_bytes": 290645432, "event_head_seq": 639002})
		appendTiming(now, "drain.why", map[string]any{"wall_ms": 34000, "exit_code": 0, "median12_wall_ms": 34999, "wal_bytes": 290645432, "event_head_seq": 639003})
		appendTiming(now, "drain.why", map[string]any{"wall_ms": 35000, "exit_code": 0, "median12_wall_ms": 35000, "wal_bytes": 290645432, "event_head_seq": 639004})
		if notices := pending(); len(notices) != 0 {
			t.Fatalf("out-of-window, failed, absent, or <=35000 ms median should not alert: %+v", notices)
		}

		// Crossing 35000 ms opens an alert for drain.why with rendered guidance.
		appendTiming(now, "drain.why", map[string]any{"wall_ms": 38000, "exit_code": 0, "median12_wall_ms": 35001, "wal_bytes": 290645432, "event_head_seq": 639061})
		notices := pending()
		if len(notices) != 1 || notices[0].Bundle.Subject != "drain.why" {
			t.Fatalf("expected 1 drain.why alert, got %+v", notices)
		}
		whyAlertID := notices[0].AlertID
		summary := notices[0].Bundle.Guidance.Summary
		if !strings.Contains(summary, "drain.why") ||
			!strings.Contains(summary, "35001 ms") ||
			!strings.Contains(summary, "35000 ms") ||
			!strings.Contains(summary, "38000 ms") ||
			!strings.Contains(summary, "290645432") ||
			!strings.Contains(summary, "639061") {
			t.Fatalf("median guidance summary missing expected fields: %q", summary)
		}

		// A failed sample without median holds the open alert.
		setNow(now.Add(time.Minute))
		appendTiming(now.Add(time.Minute), "drain.why", map[string]any{"wall_ms": 5000, "exit_code": 2, "wal_bytes": 290645432, "event_head_seq": 639062, "error": "failed"})
		if alerts := openAlerts(); len(alerts) != 1 || alerts[0].ID != whyAlertID {
			t.Fatalf("failed sample must hold median alert: %+v", alerts)
		}

		// Another face opens an independent episode.
		setNow(now.Add(2 * time.Minute))
		appendTiming(now.Add(2*time.Minute), "view.waiting", map[string]any{"wall_ms": 37000, "exit_code": 0, "median12_wall_ms": 36000, "wal_bytes": 290645432, "event_head_seq": 639063})
		alerts := openAlerts()
		if len(alerts) != 2 {
			t.Fatalf("expected 2 separate face episodes, got %+v", alerts)
		}

		// Recovery on drain.why clears only drain.why; view.waiting remains open.
		setNow(now.Add(3 * time.Minute))
		appendTiming(now.Add(3*time.Minute), "drain.why", map[string]any{"wall_ms": 18000, "exit_code": 0, "median12_wall_ms": 35000, "wal_bytes": 290645432, "event_head_seq": 639064})
		alerts = openAlerts()
		if len(alerts) != 1 || alerts[0].Subject != "view.waiting" {
			t.Fatalf("expected only view.waiting open after drain.why recovery, got %+v", alerts)
		}

		// Recovery on view.waiting clears the remaining alert.
		setNow(now.Add(4 * time.Minute))
		appendTiming(now.Add(4*time.Minute), "view.waiting", map[string]any{"wall_ms": 16000, "exit_code": 0, "median12_wall_ms": 35000, "wal_bytes": 290645432, "event_head_seq": 639065})
		if alerts := openAlerts(); len(alerts) != 0 {
			t.Fatalf("expected all median alerts cleared, got %+v", alerts)
		}
	})

	t.Run("sample", func(t *testing.T) {
		appendTiming, pending, openAlerts, setNow, now := fixture(t, sampleRule)
		// Out-of-window, failed, and <=84000 ms samples must not alert.
		appendTiming(now.Add(-61*time.Minute), "drain.why", map[string]any{"wall_ms": 90000, "exit_code": 0, "median12_wall_ms": 17000, "wal_bytes": 290645432, "event_head_seq": 639000})
		appendTiming(now, "drain.why", map[string]any{"wall_ms": 95000, "exit_code": 1, "wal_bytes": 290645432, "event_head_seq": 639001, "error": "boom"})
		appendTiming(now, "drain.why", map[string]any{"wall_ms": 83999, "exit_code": 0, "median12_wall_ms": 17000, "wal_bytes": 290645432, "event_head_seq": 639002})
		appendTiming(now, "drain.why", map[string]any{"wall_ms": 84000, "exit_code": 0, "median12_wall_ms": 17000, "wal_bytes": 290645432, "event_head_seq": 639003})
		if notices := pending(); len(notices) != 0 {
			t.Fatalf("out-of-window, failed, or <=84000 ms sample should not alert: %+v", notices)
		}

		// Crossing 84000 ms opens an alert for drain.why.
		appendTiming(now, "drain.why", map[string]any{"wall_ms": 84001, "exit_code": 0, "median12_wall_ms": 17500, "wal_bytes": 290645432, "event_head_seq": 639061})
		notices := pending()
		if len(notices) != 1 || notices[0].Bundle.Subject != "drain.why" {
			t.Fatalf("expected 1 drain.why sample alert, got %+v", notices)
		}
		summary := notices[0].Bundle.Guidance.Summary
		if !strings.Contains(summary, "drain.why") ||
			!strings.Contains(summary, "84001 ms") ||
			!strings.Contains(summary, "84000 ms") ||
			!strings.Contains(summary, "17500 ms") ||
			!strings.Contains(summary, "290645432") ||
			!strings.Contains(summary, "639061") {
			t.Fatalf("sample guidance summary missing expected fields: %q", summary)
		}

		// A fast sample within the 1h window holds the alert; another face opens its own episode.
		setNow(now.Add(10 * time.Minute))
		appendTiming(now.Add(5*time.Minute), "drain.why", map[string]any{"wall_ms": 15000, "exit_code": 0, "median12_wall_ms": 17400, "wal_bytes": 290645432, "event_head_seq": 639062})
		appendTiming(now.Add(10*time.Minute), "view.waiting", map[string]any{"wall_ms": 90000, "exit_code": 0, "median12_wall_ms": 18000, "wal_bytes": 290645432, "event_head_seq": 639063})
		if alerts := openAlerts(); len(alerts) != 2 {
			t.Fatalf("expected 2 separate face episodes held within 1h window, got %+v", alerts)
		}

		// Aging out drain.why's slow sample (>1h) clears drain.why while view.waiting stays open.
		setNow(now.Add(61 * time.Minute))
		alerts := openAlerts()
		if len(alerts) != 1 || alerts[0].Subject != "view.waiting" {
			t.Fatalf("expected drain.why to age out and view.waiting to remain open, got %+v", alerts)
		}

		// Aging out view.waiting's slow sample clears the remaining alert.
		setNow(now.Add(71 * time.Minute))
		if alerts := openAlerts(); len(alerts) != 0 {
			t.Fatalf("expected all sample alerts to clear on window age-out, got %+v", alerts)
		}
	})

	t.Run("failed", func(t *testing.T) {
		appendTiming, pending, openAlerts, setNow, now := fixture(t, failedRule)
		// Successful samples must not alert.
		appendTiming(now, "drain.why", map[string]any{"wall_ms": 17000, "exit_code": 0, "median12_wall_ms": 17000, "wal_bytes": 290645432, "event_head_seq": 639060})
		if notices := pending(); len(notices) != 0 {
			t.Fatalf("exit_code=0 should not alert: %+v", notices)
		}

		// Non-zero exit_code opens an alert with rendered guidance.
		appendTiming(now, "drain.why", map[string]any{"wall_ms": 600000, "exit_code": 124, "timed_out": true, "wal_bytes": 290645432, "event_head_seq": 639061, "error": "timed out after 10m"})
		notices := pending()
		if len(notices) != 1 || notices[0].Bundle.Subject != "drain.why" {
			t.Fatalf("expected 1 drain.why failed alert, got %+v", notices)
		}
		whyAlertID := notices[0].AlertID
		summary := notices[0].Bundle.Guidance.Summary
		if !strings.Contains(summary, "drain.why") ||
			!strings.Contains(summary, "124") ||
			!strings.Contains(summary, "600000 ms") ||
			!strings.Contains(summary, "290645432") ||
			!strings.Contains(summary, "639061") ||
			!strings.Contains(summary, "timed out after 10m") {
			t.Fatalf("failed guidance summary missing expected fields: %q", summary)
		}

		// Another failure on the same face holds the same episode; another face opens a separate episode.
		setNow(now.Add(2 * time.Minute))
		appendTiming(now.Add(time.Minute), "drain.why", map[string]any{"wall_ms": 5, "exit_code": -1, "wal_bytes": 290645432, "event_head_seq": 639062, "error": "exec failed"})
		appendTiming(now.Add(2*time.Minute), "view.waiting", map[string]any{"wall_ms": 100, "exit_code": 2, "wal_bytes": 290645432, "event_head_seq": 639063, "error": "bad flag"})
		alerts := openAlerts()
		if len(alerts) != 2 {
			t.Fatalf("expected 2 separate face episodes, got %+v", alerts)
		}
		if alerts[0].Subject == "drain.why" && alerts[0].ID != whyAlertID {
			t.Fatalf("expected drain.why to hold same alert ID %s, got %s", whyAlertID, alerts[0].ID)
		}

		// Recovery on drain.why clears only drain.why.
		setNow(now.Add(3 * time.Minute))
		appendTiming(now.Add(3*time.Minute), "drain.why", map[string]any{"wall_ms": 17000, "exit_code": 0, "wal_bytes": 290645432, "event_head_seq": 639064})
		alerts = openAlerts()
		if len(alerts) != 1 || alerts[0].Subject != "view.waiting" {
			t.Fatalf("expected only view.waiting open after drain.why recovery, got %+v", alerts)
		}

		// Recovery on view.waiting clears the remaining alert.
		setNow(now.Add(4 * time.Minute))
		appendTiming(now.Add(4*time.Minute), "view.waiting", map[string]any{"wall_ms": 500, "exit_code": 0, "wal_bytes": 290645432, "event_head_seq": 639065})
		if alerts := openAlerts(); len(alerts) != 0 {
			t.Fatalf("expected all failed alerts cleared, got %+v", alerts)
		}
	})
}
