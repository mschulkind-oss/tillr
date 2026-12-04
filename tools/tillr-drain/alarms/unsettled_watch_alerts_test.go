package alarms

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

func TestUnsettledWatchAlertsAlarm(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	now := time.Date(2026, 11, 25, 15, 0, 0, 0, time.UTC)

	readAlarms := func(at time.Time) []Alarm {
		t.Helper()
		var active []Alarm
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			var err error
			active, err = Read(r, at, nil)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return active
	}

	// Store with no unsettled alerts produces no alarm.
	if got := readAlarms(now); len(got) != 0 {
		t.Fatalf("empty store alarms = %+v, want none", got)
	}

	// Seed:
	// - alrt-old: open, uninvestigated, 25m old -> included
	// - alrt-res: resolved, investigated, 10m old -> excluded (resolved history is not a live alert)
	// - alrt-triage: open, uninvestigated, under active triage claim -> excluded
	// - alrt-owner: open, investigated, escalated to owner -> excluded
	// - alrt-settled: open, settled -> excluded
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO alert_episodes(
			alert_id, rule_id, subject_key, episode_num, state, severity, condition_fingerprint,
			opened_seq, opened_at, last_observed_seq, last_observed_at, bundle_json,
			settlement_state, active_triage_run_id, escalated_to
		) VALUES
			('alrt-old', 'r1', 's1', 1, 'open', 'warning', 'fp1', 1, ?, 1, ?, '{}', 'uninvestigated', NULL, NULL),
			('alrt-res', 'r1', 's2', 1, 'resolved', 'warning', 'fp2', 2, ?, 2, ?, '{}', 'investigated', NULL, NULL),
			('alrt-triage', 'r1', 's3', 1, 'open', 'warning', 'fp3', 3, ?, 3, ?, '{}', 'uninvestigated', 'triage-run-1', NULL),
			('alrt-owner', 'r1', 's4', 1, 'open', 'warning', 'fp4', 4, ?, 4, ?, '{}', 'investigated', NULL, 'owner'),
			('alrt-settled', 'r1', 's5', 1, 'silenced', 'warning', 'fp5', 5, ?, 5, ?, '{}', 'settled', NULL, NULL)`,
			now.Add(-25*time.Minute).UnixMilli(), now.Add(-25*time.Minute).UnixMilli(),
			now.Add(-10*time.Minute).UnixMilli(), now.Add(-10*time.Minute).UnixMilli(),
			now.Add(-40*time.Minute).UnixMilli(), now.Add(-40*time.Minute).UnixMilli(),
			now.Add(-50*time.Minute).UnixMilli(), now.Add(-50*time.Minute).UnixMilli(),
			now.Add(-60*time.Minute).UnixMilli(), now.Add(-60*time.Minute).UnixMilli(),
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	got := readAlarms(now)
	if len(got) != 1 || got[0].Kind != UnsettledWatchAlerts {
		t.Fatalf("alarms = %+v, want one %s", got, UnsettledWatchAlerts)
	}
	rendered := got[0].String()
	for _, want := range []string{"1 unsettled watch alert(s)", "oldest 25m", "alrt-old"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("alarm %q missing %q", rendered, want)
		}
	}
	for _, excluded := range []string{"alrt-res", "alrt-triage", "alrt-owner", "alrt-settled"} {
		if strings.Contains(rendered, excluded) {
			t.Fatalf("alarm %q should exclude %q", rendered, excluded)
		}
	}

	// Settling the one live alert clears the alarm.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE alert_episodes SET settlement_state='settled' WHERE alert_id = 'alrt-old'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := readAlarms(now); len(got) != 0 {
		t.Fatalf("expected unsettled-watch-alerts alarm to clear, got %+v", got)
	}
}

// Resolved unsettled episodes are audit history: fifty of them raise no alarm.
func TestUnsettledWatchAlertsIgnoreFiftyResolvedEpisodes(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Date(2026, 11, 25, 15, 0, 0, 0, time.UTC)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for i := 0; i < 50; i++ {
			id := fmt.Sprintf("alrt-res-%02d", i)
			at := now.Add(-3 * time.Hour).UnixMilli()
			if _, err := tx.Exec(`INSERT INTO alert_episodes(
				alert_id, rule_id, subject_key, episode_num, state, severity, condition_fingerprint,
				opened_seq, opened_at, last_observed_seq, last_observed_at, bundle_json,
				settlement_state, escalated_to
			) VALUES (?, 'r1', ?, 1, 'resolved', 'warning', 'fp', 1, ?, 1, ?, '{}', 'investigated', 'operator-session')`, id, id, at, at); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var active []Alarm
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		active, err = Read(r, now, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(active) != 0 {
		t.Fatalf("resolved episodes raised alarms: %+v", active)
	}
}

func TestUnsettledWatchAlertsAlarmWithoutWatchTable(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`DROP TABLE IF EXISTS alert_episodes`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var active []Alarm
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		active, err = Read(r, time.Now().UTC(), nil)
		return err
	}); err != nil {
		t.Fatalf("Read without alert_episodes failed: %v", err)
	}
	if len(active) != 0 {
		t.Fatalf("expected no alarms without alert_episodes, got %+v", active)
	}
}

func TestUnsettledWatchAlertsReopenedCountsFromReopen(t *testing.T) {
	const evKind = "drain.loop-pass"
	if err := event.Register(evKind, "watch-test"); err != nil && !strings.Contains(err.Error(), "already registered") {
		t.Fatal(err)
	}
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	t0 := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	now := t0
	rulesDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(rulesDir, "reopen.toml"), []byte(`
[[rule]]
id = "reopen-age-rule"
scope = "*"
severity = "warning"
enabled = true

[rule.reads]
events = ["`+evKind+`"]

[rule.when]
pattern = "predicate_match"
group_by = "object_id"
window = "1h"
match = "true"

[rule.guidance]
summary = "{{subject}} fired"
check = ["check {{subject}}"]
do = ["fix {{subject}}"]

[rule.delivery]
remediation = "auto-item"
receiver = "operator-session"
`), 0o600); err != nil {
		t.Fatal(err)
	}
	rules, err := watch.LoadRules(rulesDir)
	if err != nil {
		t.Fatal(err)
	}
	eval := watch.Evaluator{
		Store: s,
		Rules: rules,
		Root:  t.TempDir(),
		Clock: func() time.Time { return now },
	}

	appendEv := func(at time.Time, subj string) {
		t.Helper()
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{
				Kind:       evKind,
				ObjectType: "item",
				ObjectID:   &subj,
				At:         at,
				Payload:    []byte(`{"subject":"s1"}`),
			})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Initialize rule baseline before the first event.
	if _, err := eval.Evaluate(ctx); err != nil {
		t.Fatal(err)
	}

	// 1. Open alert at t0.
	appendEv(t0, "s1")
	if _, err := eval.Evaluate(ctx); err != nil {
		t.Fatal(err)
	}
	var alertID string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT alert_id FROM alert_episodes WHERE rule_id = 'reopen-age-rule'`).Scan(&alertID)
	}); err != nil {
		t.Fatal(err)
	}

	// 2. Investigate and settle at t0 + 20m.
	now = t0.Add(20 * time.Minute)
	if err := eval.Investigate(ctx, alertID, "operator-session", "known cause", "ev"); err != nil {
		t.Fatal(err)
	}
	if err := eval.Settle(ctx, alertID, watch.SettleOptions{
		Outcome: watch.OutcomeExternalFix,
		By:      "operator-session",
		Ref:     "upstream@abc123",
		Reason:  "fixed upstream",
	}); err != nil {
		t.Fatal(err)
	}

	// 3. Reopen at t1 = t0 + 5h.
	t1 := t0.Add(5 * time.Hour)
	now = t1
	appendEv(t1, "s1")
	if _, err := eval.Evaluate(ctx); err != nil {
		t.Fatal(err)
	}

	// 4. At t1 + 10m, alarm's oldest age must be 10m (from reopening), not 5h10m (from first opening).
	checkAt := t1.Add(10 * time.Minute)
	var active []Alarm
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		active, err = Read(r, checkAt, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(active) != 1 || active[0].Kind != UnsettledWatchAlerts {
		t.Fatalf("alarms = %+v, want one %s", active, UnsettledWatchAlerts)
	}
	rendered := active[0].String()
	if !strings.Contains(rendered, "oldest 10m") {
		t.Fatalf("alarm %q should measure oldest age from reopening (10m), not first opening", rendered)
	}
	if strings.Contains(rendered, "5h") {
		t.Fatalf("alarm %q must not measure age from first opening", rendered)
	}
	if active[0].Since != easternTime(t1) {
		t.Fatalf("alarm Since = %q, want %q (reopening time)", active[0].Since, easternTime(t1))
	}
}
