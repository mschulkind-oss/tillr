package loops

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

func loadRepoLoopConfig(t *testing.T, id string) Config {
	t.Helper()
	path := filepath.Join("..", "..", "..", "config", "tillr", "loops", id+".json")
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig(%s): %v", path, err)
	}
	return cfg
}

func assertRefusalContains(t *testing.T, res VerifyResult, err error, wantID string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected CloseCycle refusal containing %q, got nil error", wantID)
	}
	var refusal *RefusalError
	if !errors.As(err, &refusal) {
		t.Fatalf("expected *RefusalError, got %T: %v", err, err)
	}
	if res.OK {
		t.Fatalf("expected res.OK=false, got true")
	}
	for _, f := range res.Failures {
		if f.ID == wantID {
			return
		}
	}
	t.Fatalf("expected failure ID %q, got %+v", wantID, res.Failures)
}

func TestPeriodicCheckinConfigAndCheckpoints(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := loadRepoLoopConfig(t, "periodic-checkin")

	if cfg.ID != "periodic-checkin" {
		t.Fatalf("id = %q, want periodic-checkin", cfg.ID)
	}
	if !cfg.MatchesCharter(definition.GitLandingName) || cfg.MatchesCharter("compliance") {
		t.Fatalf("unexpected charter attachment: %v", cfg.Charters)
	}
	if cfg.Prose.PlaybookFile != "yolo-packs/tillr/skills/whale/checkin-playbook.md" {
		t.Fatalf("playbook_file = %q", cfg.Prose.PlaybookFile)
	}

	now := time.Date(2026, 12, 5, 14, 0, 0, 0, time.UTC)
	validSubagent := json.RawMessage(`{
		"run_id": "run-checkin-42",
		"session_id": "subagent-sess-42",
		"coordinator_session_id": "whale-coord-1",
		"distinct_from_coordinator": true
	}`)
	validCPU := json.RawMessage(`{
		"code_p50_ms": 14200,
		"code_p90_ms": 29500,
		"doc_p50_ms": 1850,
		"over_budget_rate": 0.05,
		"goodput": 0.91
	}`)
	validCorks := json.RawMessage(`{
		"top_items_checked": 6,
		"corks_found": 1,
		"actions_taken": ["retried false waiting_on=owner on item-abc"]
	}`)
	validTimer := json.RawMessage(`{
		"timer_name": "attended-drain-checkin-30m",
		"next_due_at": "2026-12-05T14:30:00Z"
	}`)

	t.Run("passes when all mechanical checkpoints are satisfied", func(t *testing.T) {
		t.Parallel()
		s := openTestStore(t)
		cycle, err := StartCycle(ctx, s, cfg, json.RawMessage(`{"coordinator_session_id":"whale-coord-1"}`), now)
		if err != nil {
			t.Fatalf("StartCycle: %v", err)
		}
		for kind, payload := range map[string]json.RawMessage{
			"subagent_run":           validSubagent,
			"stratified_cpu_metrics": validCPU,
			"priority_cork_audit":    validCorks,
			"timer_rearmed":          validTimer,
		} {
			if _, err := RecordEvidence(ctx, s, cycle.CycleID, kind, payload, now.Add(time.Minute)); err != nil {
				t.Fatalf("RecordEvidence(%s): %v", kind, err)
			}
		}
		res, err := CloseCycle(ctx, s, cycle.CycleID, "whale", now.Add(2*time.Minute))
		if err != nil {
			t.Fatalf("CloseCycle: %v (failures=%+v)", err, res.Failures)
		}
		if !res.OK || res.State != CycleStateClosed {
			t.Fatalf("got ok=%v state=%q, want ok=true state=closed", res.OK, res.State)
		}
	})

	refusalCases := []struct {
		name        string
		omitKind    string
		override    map[string]json.RawMessage
		wantFailure string
	}{
		{
			name:        "missing subagent_run",
			omitKind:    "subagent_run",
			wantFailure: "evidence.subagent_run",
		},
		{
			name: "subagent_run distinct_from_coordinator false",
			override: map[string]json.RawMessage{
				"subagent_run": json.RawMessage(`{
					"run_id": "run-same",
					"session_id": "subagent-sess-99",
					"distinct_from_coordinator": false
				}`),
			},
			wantFailure: "fresh-subagent",
		},
		{
			name: "subagent_run shares coordinator session_id even when flag claims true",
			override: map[string]json.RawMessage{
				"subagent_run": json.RawMessage(`{
					"run_id": "run-spoofed",
					"session_id": "whale-coord-1",
					"distinct_from_coordinator": true
				}`),
			},
			wantFailure: "fresh-subagent",
		},
		{
			name:        "missing stratified_cpu_metrics",
			omitKind:    "stratified_cpu_metrics",
			wantFailure: "evidence.stratified_cpu_metrics",
		},
		{
			name: "stratified_cpu_metrics out-of-range over_budget_rate",
			override: map[string]json.RawMessage{
				"stratified_cpu_metrics": json.RawMessage(`{
					"code_p50_ms": 14200,
					"code_p90_ms": 29500,
					"doc_p50_ms": 1850,
					"over_budget_rate": 1.5,
					"goodput": 0.91
				}`),
			},
			wantFailure: "stratified-readings",
		},
		{
			name: "stratified_cpu_metrics negative goodput",
			override: map[string]json.RawMessage{
				"stratified_cpu_metrics": json.RawMessage(`{
					"code_p50_ms": 14200,
					"code_p90_ms": 29500,
					"doc_p50_ms": 1850,
					"over_budget_rate": 0.05,
					"goodput": -0.1
				}`),
			},
			wantFailure: "stratified-readings",
		},
		{
			name:        "missing priority_cork_audit",
			omitKind:    "priority_cork_audit",
			wantFailure: "evidence.priority_cork_audit",
		},
		{
			name: "priority_cork_audit found corks with empty actions_taken",
			override: map[string]json.RawMessage{
				"priority_cork_audit": json.RawMessage(`{
					"top_items_checked": 5,
					"corks_found": 2,
					"actions_taken": []
				}`),
			},
			wantFailure: "corks-audited",
		},
		{
			name:        "missing timer_rearmed",
			omitKind:    "timer_rearmed",
			wantFailure: "evidence.timer_rearmed",
		},
		{
			name: "timer_rearmed next_due_at not after cycle.started_at",
			override: map[string]json.RawMessage{
				"timer_rearmed": json.RawMessage(`{
					"timer_name": "attended-drain-checkin-30m",
					"next_due_at": "2026-12-05T14:00:00Z"
				}`),
			},
			wantFailure: "next-timer-armed",
		},
	}

	for _, tc := range refusalCases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := openTestStore(t)
			cycle, err := StartCycle(ctx, s, cfg, json.RawMessage(`{"coordinator_session_id":"whale-coord-1"}`), now)
			if err != nil {
				t.Fatalf("StartCycle: %v", err)
			}
			evidence := map[string]json.RawMessage{
				"subagent_run":           validSubagent,
				"stratified_cpu_metrics": validCPU,
				"priority_cork_audit":    validCorks,
				"timer_rearmed":          validTimer,
			}
			if tc.omitKind != "" {
				delete(evidence, tc.omitKind)
			}
			for k, v := range tc.override {
				evidence[k] = v
			}
			for kind, payload := range evidence {
				if _, err := RecordEvidence(ctx, s, cycle.CycleID, kind, payload, now.Add(time.Minute)); err != nil {
					t.Fatalf("RecordEvidence(%s): %v", kind, err)
				}
			}
			res, err := CloseCycle(ctx, s, cycle.CycleID, "whale", now.Add(2*time.Minute))
			assertRefusalContains(t, res, err, tc.wantFailure)

			got, err := GetCycle(ctx, s, cycle.CycleID)
			if err != nil {
				t.Fatalf("GetCycle: %v", err)
			}
			if got.State != CycleStateOpen {
				t.Fatalf("cycle state after refusal = %q, want open", got.State)
			}
		})
	}
}

func TestWatchAlertResponseConfigAndCheckpoints(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := loadRepoLoopConfig(t, "watch-alert-response")

	if cfg.ID != "watch-alert-response" {
		t.Fatalf("id = %q, want watch-alert-response", cfg.ID)
	}
	if !cfg.MatchesCharter(definition.GitLandingName) || !cfg.MatchesCharter("triage") {
		t.Fatalf("expected [\"*\"] charter match, got %v", cfg.Charters)
	}
	if cfg.Prose.PlaybookFile != "yolo-packs/tillr/skills/whale/alert-playbook.md" {
		t.Fatalf("playbook_file = %q", cfg.Prose.PlaybookFile)
	}

	now := time.Date(2026, 12, 5, 15, 0, 0, 0, time.UTC)
	trigger := json.RawMessage(`{
		"alert_ids": ["alert-101", "alert-102"],
		"rule_ids": ["drain-item-fifth-attempt", "fast-gate-slow"],
		"seen_through_seq": 250
	}`)
	validDispositions := json.RawMessage(`{
		"dispositions": {
			"alert-101": "settled",
			"alert-102": "acked"
		}
	}`)
	validRuleAudit := json.RawMessage(`{
		"verdicts": {
			"drain-item-fifth-attempt": "clean",
			"fast-gate-slow": {"verdict": "noisy", "item_id": "item-rule-fix-1"}
		}
	}`)
	validCursor := json.RawMessage(`{
		"seen_through_seq": 255,
		"rearmed": true
	}`)

	t.Run("precondition refuses empty alert_ids or missing seen_through_seq", func(t *testing.T) {
		t.Parallel()
		s := openTestStore(t)
		if _, err := StartCycle(ctx, s, cfg, json.RawMessage(`{"alert_ids":[],"seen_through_seq":10}`), now); err == nil {
			t.Fatal("expected StartCycle refusal for empty alert_ids")
		}
		if _, err := StartCycle(ctx, s, cfg, json.RawMessage(`{"alert_ids":["alert-1"]}`), now); err == nil {
			t.Fatal("expected StartCycle refusal for missing seen_through_seq")
		}
	})

	t.Run("passes when all alerts dispositioned, rules audited, and watch cursor advanced", func(t *testing.T) {
		t.Parallel()
		s := openTestStore(t)
		cycle, err := StartCycle(ctx, s, cfg, trigger, now)
		if err != nil {
			t.Fatalf("StartCycle: %v", err)
		}
		for kind, payload := range map[string]json.RawMessage{
			"alert_dispositions": validDispositions,
			"rule_audit":         validRuleAudit,
			"watch_cursor":       validCursor,
		} {
			if _, err := RecordEvidence(ctx, s, cycle.CycleID, kind, payload, now.Add(time.Minute)); err != nil {
				t.Fatalf("RecordEvidence(%s): %v", kind, err)
			}
		}
		res, err := CloseCycle(ctx, s, cycle.CycleID, "whale", now.Add(2*time.Minute))
		if err != nil {
			t.Fatalf("CloseCycle: %v (failures=%+v)", err, res.Failures)
		}
		if !res.OK || res.State != CycleStateClosed {
			t.Fatalf("got ok=%v state=%q, want ok=true state=closed", res.OK, res.State)
		}
	})

	refusalCases := []struct {
		name        string
		omitKind    string
		override    map[string]json.RawMessage
		wantFailure string
	}{
		{
			name:        "missing alert_dispositions",
			omitKind:    "alert_dispositions",
			wantFailure: "evidence.alert_dispositions",
		},
		{
			name: "one fired alert left unsettled",
			override: map[string]json.RawMessage{
				"alert_dispositions": json.RawMessage(`{
					"dispositions": {
						"alert-101": "settled"
					}
				}`),
			},
			wantFailure: "all-alerts-dispositioned",
		},
		{
			name:        "missing rule_audit",
			omitKind:    "rule_audit",
			wantFailure: "evidence.rule_audit",
		},
		{
			name: "fired rule missing verdict",
			override: map[string]json.RawMessage{
				"rule_audit": json.RawMessage(`{
					"verdicts": {
						"drain-item-fifth-attempt": "clean"
					}
				}`),
			},
			wantFailure: "rule-audit-recorded",
		},
		{
			name: "noisy rule without fix item_id",
			override: map[string]json.RawMessage{
				"rule_audit": json.RawMessage(`{
					"verdicts": {
						"drain-item-fifth-attempt": "clean",
						"fast-gate-slow": "noisy"
					}
				}`),
			},
			wantFailure: "rule-audit-recorded",
		},
		{
			name:        "missing watch_cursor",
			omitKind:    "watch_cursor",
			wantFailure: "evidence.watch_cursor",
		},
		{
			name: "watch_cursor not rearmed",
			override: map[string]json.RawMessage{
				"watch_cursor": json.RawMessage(`{
					"seen_through_seq": 255,
					"rearmed": false
				}`),
			},
			wantFailure: "watch-cursor-advanced",
		},
		{
			name: "watch_cursor seen_through_seq behind wake seq",
			override: map[string]json.RawMessage{
				"watch_cursor": json.RawMessage(`{
					"seen_through_seq": 249,
					"rearmed": true
				}`),
			},
			wantFailure: "watch-cursor-advanced",
		},
	}

	for _, tc := range refusalCases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := openTestStore(t)
			cycle, err := StartCycle(ctx, s, cfg, trigger, now)
			if err != nil {
				t.Fatalf("StartCycle: %v", err)
			}
			evidence := map[string]json.RawMessage{
				"alert_dispositions": validDispositions,
				"rule_audit":         validRuleAudit,
				"watch_cursor":       validCursor,
			}
			if tc.omitKind != "" {
				delete(evidence, tc.omitKind)
			}
			for k, v := range tc.override {
				evidence[k] = v
			}
			for kind, payload := range evidence {
				if _, err := RecordEvidence(ctx, s, cycle.CycleID, kind, payload, now.Add(time.Minute)); err != nil {
					t.Fatalf("RecordEvidence(%s): %v", kind, err)
				}
			}
			res, err := CloseCycle(ctx, s, cycle.CycleID, "whale", now.Add(2*time.Minute))
			assertRefusalContains(t, res, err, tc.wantFailure)
		})
	}

	t.Run("store-backed alert_episodes is authoritative over claimed evidence", func(t *testing.T) {
		t.Parallel()
		s := openTestStore(t)
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(`
				CREATE TABLE IF NOT EXISTS alert_episodes (
					alert_id TEXT PRIMARY KEY,
					rule_id TEXT NOT NULL,
					state TEXT NOT NULL,
					settlement_state TEXT,
					tracking_item_id TEXT
				);
				INSERT INTO alert_episodes(alert_id, rule_id, state, settlement_state, tracking_item_id)
				VALUES ('alert-db-1', 'drain-item-fault', 'open', 'uninvestigated', NULL);
			`)
			return err
		}); err != nil {
			t.Fatalf("seed alert_episodes: %v", err)
		}

		cycle, err := StartCycle(ctx, s, cfg, json.RawMessage(`{"alert_ids":["alert-db-1"],"seen_through_seq":300}`), now)
		if err != nil {
			t.Fatalf("StartCycle: %v", err)
		}
		// Claim alert-db-1 is settled in evidence while store row is still open/uninvestigated.
		_, _ = RecordEvidence(ctx, s, cycle.CycleID, "alert_dispositions", json.RawMessage(`{"dispositions":{"alert-db-1":"settled"}}`), now.Add(time.Minute))
		_, _ = RecordEvidence(ctx, s, cycle.CycleID, "rule_audit", json.RawMessage(`{"verdicts":{"drain-item-fault":"clean"}}`), now.Add(time.Minute))
		_, _ = RecordEvidence(ctx, s, cycle.CycleID, "watch_cursor", json.RawMessage(`{"seen_through_seq":300,"rearmed":true}`), now.Add(time.Minute))

		res, err := CloseCycle(ctx, s, cycle.CycleID, "whale", now.Add(2*time.Minute))
		assertRefusalContains(t, res, err, "all-alerts-dispositioned")

		// Now settle the alert in alert_episodes -> close succeeds.
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE alert_episodes SET settlement_state = 'settled' WHERE alert_id = 'alert-db-1'`)
			return err
		}); err != nil {
			t.Fatalf("settle alert_episodes: %v", err)
		}
		res, err = CloseCycle(ctx, s, cycle.CycleID, "whale", now.Add(3*time.Minute))
		if err != nil {
			t.Fatalf("CloseCycle after store settlement: %v (failures=%+v)", err, res.Failures)
		}
		if !res.OK || res.State != CycleStateClosed {
			t.Fatalf("got ok=%v state=%q, want ok=true state=closed", res.OK, res.State)
		}
	})
}

func TestSlowCheckAuditConfigAndCheckpoints(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := loadRepoLoopConfig(t, "slow-check-audit")

	if cfg.ID != "slow-check-audit" {
		t.Fatalf("id = %q, want slow-check-audit", cfg.ID)
	}
	if !cfg.MatchesCharter(definition.GitLandingName) || cfg.MatchesCharter("compliance") {
		t.Fatalf("unexpected charter attachment: %v", cfg.Charters)
	}
	if cfg.SlowCheckAudit == nil {
		t.Fatal("expected slow_check_audit config block")
	}
	if cfg.SlowCheckAudit.FastDefaultBudgetMS != 2000 || cfg.SlowCheckAudit.HeavyDefaultBudgetMS != 40000 {
		t.Fatalf("unexpected default budgets: %+v", cfg.SlowCheckAudit)
	}

	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

	t.Run("passes with empty regressions", func(t *testing.T) {
		t.Parallel()
		s := openTestStore(t)
		cycle, err := StartCycle(ctx, s, cfg, json.RawMessage(`{}`), now)
		if err != nil {
			t.Fatalf("StartCycle: %v", err)
		}
		scan := json.RawMessage(`{
			"window_start": 1000,
			"window_end": 2000,
			"verdicts_scanned": 5,
			"checks_evaluated": [],
			"regressions": []
		}`)
		if _, err := RecordEvidence(ctx, s, cycle.CycleID, "slow_check_scan", scan, now.Add(time.Minute)); err != nil {
			t.Fatalf("RecordEvidence: %v", err)
		}
		res, err := CloseCycle(ctx, s, cycle.CycleID, "tillr-audit", now.Add(2*time.Minute))
		if err != nil {
			t.Fatalf("CloseCycle: %v (failures=%+v)", err, res.Failures)
		}
		if !res.OK || res.State != CycleStateClosed {
			t.Fatalf("got ok=%v state=%q, want ok=true state=closed", res.OK, res.State)
		}
	})

	t.Run("refuses malformed regression evidence and untracked regressions", func(t *testing.T) {
		t.Parallel()
		s := openTestStore(t)
		cycle, err := StartCycle(ctx, s, cfg, json.RawMessage(`{}`), now)
		if err != nil {
			t.Fatalf("StartCycle: %v", err)
		}
		badScan := json.RawMessage(`{
			"window_start": 1000,
			"window_end": 2000,
			"verdicts_scanned": 4,
			"checks_evaluated": [],
			"regressions": [
				{
					"check_id": "documents",
					"tier": "invalid-tier",
					"p50_ms": 2500,
					"p95_ms": 3200,
					"budget_ms": 2000
				}
			]
		}`)
		if _, err := RecordEvidence(ctx, s, cycle.CycleID, "slow_check_scan", badScan, now.Add(time.Minute)); err != nil {
			t.Fatalf("RecordEvidence: %v", err)
		}
		res, err := CloseCycle(ctx, s, cycle.CycleID, "tillr-audit", now.Add(2*time.Minute))
		assertRefusalContains(t, res, err, "regression-evidence-valid")
		assertRefusalContains(t, res, err, "regressions-tracked")
	})
}
