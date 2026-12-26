package watch

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/notify"
	"github.com/mschulkind-oss/tillr/store"
)

func setupEscalationStore(t *testing.T) *store.Store {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(context.Background(), path, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS items (
			item_id TEXT PRIMARY KEY,
			state TEXT NOT NULL,
			seat TEXT NOT NULL DEFAULT '',
			waiting_on TEXT NOT NULL DEFAULT '',
			updated_at INTEGER NOT NULL DEFAULT 0,
			event_seq INTEGER NOT NULL DEFAULT 0
		)`); err != nil {
			return err
		}
		_, err := tx.Exec(`CREATE TABLE IF NOT EXISTS runs (
			run_id TEXT PRIMARY KEY,
			item_id TEXT,
			lane_id TEXT NOT NULL DEFAULT '',
			backend TEXT NOT NULL DEFAULT '',
			state TEXT NOT NULL DEFAULT 'running',
			machine_state TEXT NOT NULL DEFAULT 'staged',
			started_at INTEGER NOT NULL DEFAULT 0,
			finished_at INTEGER NOT NULL DEFAULT 0
		)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return s
}

func appendEscalationEvent(t *testing.T, s *store.Store, kind, objType, objID string, payload map[string]any, at time.Time) int64 {
	t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	var seq int64
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		var oid any
		if objID != "" {
			oid = objID
		}
		res, err := tx.Exec(`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (?, ?, ?, ?, ?)`,
			at.UnixMilli(), kind, objType, oid, string(body))
		if err != nil {
			return err
		}
		seq, err = res.LastInsertId()
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return seq
}

func testFixerRule(t *testing.T) Rule {
	t.Helper()
	return Rule{
		ID:       "drain-trunk-fixer-filed",
		Severity: "warning",
		Reads:    Reads{Events: []string{"item.add"}},
		When: When{
			GroupBy:   "item_id",
			Pattern:   PredicateMatch,
			Match:     mustExpr(t, `event.item_id matches "^fixer-main-"`),
			Threshold: 1,
			Window:    time.Hour,
		},
		Guidance: Guidance{Summary: "Trunk fixer {{subject}} was filed."},
		Delivery: Delivery{Remediation: RemediationEscalate, Receiver: "operator-session"},
		Enabled:  true,
	}
}

func testInvariantRule(t *testing.T) Rule {
	t.Helper()
	return Rule{
		ID:       "drain-invariant-alert",
		Severity: "warning",
		Reads:    Reads{Events: []string{"drain.invariant-alert", "drain.invariant-alert-cleared"}},
		When: When{
			GroupBy:   "object_id",
			Pattern:   PredicateMatch,
			Match:     mustExpr(t, `event.kind == "drain.invariant-alert"`),
			ClearWhen: mustExpr(t, `event.kind == "drain.invariant-alert-cleared"`),
			Threshold: 1,
		},
		Guidance: Guidance{
			Summary: "Invariant {{subject}} violated",
			Do:      []string{"{{event.remedy}}"},
		},
		Delivery: Delivery{Remediation: RemediationEscalate, Receiver: "operator-session"},
		Enabled:  true,
	}
}

func testLoopFaultRule(t *testing.T) Rule {
	t.Helper()
	return Rule{
		ID:       "drain-loop-fault",
		Severity: "critical",
		Reads:    Reads{Events: []string{"drain.loop-fault"}},
		When: When{
			GroupBy:   "global",
			Pattern:   PredicateMatch,
			Match:     mustExpr(t, `event.kind == "drain.loop-fault"`),
			Threshold: 1,
			Window:    30 * time.Minute,
		},
		Guidance: Guidance{Summary: "Drain loop faulted"},
		Delivery: Delivery{Remediation: RemediationEscalate, Receiver: "operator-session"},
		Enabled:  true,
	}
}

func testProofStalledRule(t *testing.T) Rule {
	t.Helper()
	return Rule{
		ID:       "trunk-proof-stalled",
		Severity: "warning",
		Reads:    Reads{Events: []string{"drain.heavy-progress"}},
		When: When{
			GroupBy:   "global",
			Pattern:   PredicateMatch,
			Match:     mustExpr(t, `event.kind == "drain.heavy-progress" and event.phase == "stalled"`),
			Threshold: 1,
		},
		Guidance: Guidance{Summary: "Trunk proof stalled"},
		Delivery: Delivery{Remediation: RemediationEscalate, Receiver: "operator-session"},
		Enabled:  true,
	}
}

func TestEscalationRung1KeepsWhaleQuietWhileFixerHealthy(t *testing.T) {
	ctx := context.Background()
	s := setupEscalationStore(t)
	now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

	fixerID := "fixer-main-abc123456789"
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO items (item_id, state, seat, updated_at) VALUES (?, 'in-queue', 'build', ?)`,
			fixerID, now.UnixMilli())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	eval := &Evaluator{
		Store: s,
		Rules: []Rule{testFixerRule(t)},
		Clock: func() time.Time { return now },
	}
	if _, err := eval.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	appendEscalationEvent(t, s, "drain.build-started", "drain", "loop", map[string]any{"role": "drain"}, now)
	appendEscalationEvent(t, s, "drain.heavy-progress", "trunk", "main", map[string]any{"phase": "ended", "outcome": "red"}, now)
	appendEscalationEvent(t, s, "item.add", "item", fixerID, map[string]any{"item_id": fixerID}, now)

	if _, err := eval.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}

	// Whale stays quiet at Rung 1.
	pending, err := eval.Pending(ctx, "operator-session")
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 0 {
		t.Fatalf("expected 0 pending notices at Rung 1, got %d: %+v", len(pending), pending)
	}

	// Fixer starts within fixer_start_grace (5m < 10m) and keeps making progress at 20m (< 30m).
	now = now.Add(5 * time.Minute)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO runs (run_id, item_id, state, started_at) VALUES ('run-1', ?, 'running', ?)`,
			fixerID, now.UnixMilli())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(15 * time.Minute)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET updated_at = ? WHERE item_id = ?`, now.UnixMilli(), fixerID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := eval.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}

	pending, err = eval.Pending(ctx, "operator-session")
	if err != nil || len(pending) != 0 {
		t.Fatalf("expected 0 pending notices while fixer makes progress, got %d (err=%v)", len(pending), err)
	}
	rem, err := eval.UnsettledReminders(ctx, "operator-session", 15*time.Minute)
	if err != nil || len(rem) != 0 {
		t.Fatalf("expected 0 reminders at Rung 1, got %d (err=%v)", len(rem), err)
	}

	st, err := eval.ReadStatus(ctx, func(string) (bool, error) { return false, nil })
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Alerts) != 1 || st.Alerts[0].EscalationRung != 1 {
		t.Fatalf("expected alert at Rung 1, got %+v", st.Alerts)
	}
}

func TestEscalationRung1PromotesToRung2OnGraceStallOrBlock(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, s *store.Store, fixerID string, now *time.Time)
	}{
		{
			name: "start-grace-exceeded",
			setup: func(t *testing.T, s *store.Store, fixerID string, now *time.Time) {
				*now = now.Add(DefaultFixerStartGrace + time.Minute)
			},
		},
		{
			name: "fixer-stalled",
			setup: func(t *testing.T, s *store.Store, fixerID string, now *time.Time) {
				started := *now
				if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
					_, err := tx.Exec(`INSERT INTO runs (run_id, item_id, state, started_at) VALUES ('run-1', ?, 'running', ?)`,
						fixerID, started.UnixMilli())
					return err
				}); err != nil {
					t.Fatal(err)
				}
				*now = now.Add(DefaultFixerStallAfter + time.Minute)
			},
		},
		{
			name: "fixer-blocked",
			setup: func(t *testing.T, s *store.Store, fixerID string, now *time.Time) {
				if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
					_, err := tx.Exec(`UPDATE items SET state = 'blocked', waiting_on = 'operator' WHERE item_id = ?`, fixerID)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				*now = now.Add(time.Minute)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			s := setupEscalationStore(t)
			now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

			fixerID := "fixer-main-abc123456789"
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				_, err := tx.Exec(`INSERT INTO items (item_id, state, seat, updated_at) VALUES (?, 'in-queue', 'build', ?)`,
					fixerID, now.UnixMilli())
				return err
			}); err != nil {
				t.Fatal(err)
			}
			eval := &Evaluator{
				Store: s,
				Rules: []Rule{testFixerRule(t)},
				Clock: func() time.Time { return now },
			}
			if _, err := eval.EvaluateRules(ctx); err != nil {
				t.Fatal(err)
			}
			appendEscalationEvent(t, s, "drain.heavy-progress", "trunk", "main", map[string]any{"phase": "ended", "outcome": "red"}, now)
			appendEscalationEvent(t, s, "item.add", "item", fixerID, map[string]any{"item_id": fixerID}, now)

			if _, err := eval.EvaluateRules(ctx); err != nil {
				t.Fatal(err)
			}

			tc.setup(t, s, fixerID, &now)
			if _, err := eval.EvaluateRules(ctx); err != nil {
				t.Fatal(err)
			}

			pending, err := eval.Pending(ctx, "operator-session")
			if err != nil {
				t.Fatal(err)
			}
			if len(pending) != 1 {
				t.Fatalf("expected 1 pending notice at Rung 2, got %d", len(pending))
			}
			esc := pending[0].Bundle.Escalation
			if esc == nil || esc.EscalationRung != 2 || esc.AlertID != pending[0].AlertID ||
				esc.RuleID != "drain-trunk-fixer-filed" || esc.TrunkStatus != "red" ||
				len(esc.ActiveFixers) != 1 || esc.BriefCommand != BriefPointerCommand {
				t.Fatalf("unexpected Rung 2 escalation payload: %+v", esc)
			}
		})
	}
}

func TestEscalationNonTrunkAndProofAlarmsPromoteToRung2(t *testing.T) {
	ctx := context.Background()
	s := setupEscalationStore(t)
	now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

	eval := &Evaluator{
		Store: s,
		Rules: []Rule{testInvariantRule(t), testProofStalledRule(t)},
		Clock: func() time.Time { return now },
	}
	if _, err := eval.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	appendEscalationEvent(t, s, "drain.invariant-alert", "invariant", "lock-dead-holder",
		map[string]any{"subject": "lock-dead-holder", "observed": "stale lock", "remedy": "git worktree unlock lane-1"}, now)
	appendEscalationEvent(t, s, "drain.heavy-progress", "trunk", "main",
		map[string]any{"phase": "stalled", "tip_sha": "deadbeef"}, now)

	if _, err := eval.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}

	pending, err := eval.Pending(ctx, "operator-session")
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 2 {
		t.Fatalf("expected 2 immediate Rung 2 notices, got %d", len(pending))
	}
	var sawInvariant, sawProof bool
	for _, n := range pending {
		esc := n.Bundle.Escalation
		if esc == nil || esc.EscalationRung != 2 || esc.BriefCommand != BriefPointerCommand {
			t.Fatalf("bad Rung 2 payload on %s: %+v", n.Bundle.RuleID, esc)
		}
		if n.Bundle.RuleID == "drain-invariant-alert" {
			sawInvariant = true
			if esc.RemedyCommand != "git worktree unlock lane-1" {
				t.Fatalf("remedy_command = %q, want git worktree unlock lane-1", esc.RemedyCommand)
			}
		}
		if n.Bundle.RuleID == "trunk-proof-stalled" {
			sawProof = true
		}
	}
	if !sawInvariant || !sawProof {
		t.Fatalf("missing expected rules: sawInvariant=%v sawProof=%v", sawInvariant, sawProof)
	}
}

func TestEscalationRung3BoundsIdempotencyAndReopenReset(t *testing.T) {
	ctx := context.Background()
	s := setupEscalationStore(t)
	now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

	var dispatched []notify.OwnerEscalationNotice
	eval := &Evaluator{
		Store:         s,
		Rules:         []Rule{testLoopFaultRule(t)},
		Clock:         func() time.Time { return now },
		OwnerAttached: func(string) bool { return false },
		OwnerNotifier: func(_ context.Context, n notify.OwnerEscalationNotice) error {
			dispatched = append(dispatched, n)
			return nil
		},
	}
	if _, err := eval.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	appendEscalationEvent(t, s, "drain.loop-fault", "drain", "loop", map[string]any{"reason": "panic"}, now)

	// Pass 1: opens and promotes to Rung 2.
	if _, err := eval.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	// Pass 2 (1m later): idempotent, no duplicate Rung 2 notice.
	now = now.Add(time.Minute)
	if _, err := eval.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	var escCount int
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ?`, escalatedKind).Scan(&escCount)
	}); err != nil {
		t.Fatal(err)
	}
	if escCount != 1 {
		t.Fatalf("expected 1 escalated event after repeated Rung 2 passes, got %d", escCount)
	}
	pending, err := eval.Pending(ctx, "operator-session")
	if err != nil || len(pending) != 1 || pending[0].Bundle.Escalation == nil || pending[0].Bundle.Escalation.EscalatedTo != "operator-session" {
		t.Fatalf("expected operator-session to receive the rung-2 promotion, got %+v (err=%v)", pending, err)
	}

	// Pass 3 (past loop_down_owner_bound = 15m): promotes to Rung 3.
	now = now.Add(DefaultLoopDownOwnerBound)
	if _, err := eval.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	// Pass 4: idempotent, no duplicate Rung 3 notice or dispatch.
	now = now.Add(time.Minute)
	if _, err := eval.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	if len(dispatched) != 1 {
		t.Fatalf("expected 1 owner notify dispatch, got %d", len(dispatched))
	}
	if err := notify.ValidateOwnerEscalationNotice(dispatched[0]); err != nil {
		t.Fatalf("invalid owner escalation notice: %v", err)
	}
	for _, opt := range dispatched[0].Options {
		if strings.Contains(strings.ToLower(opt), "please run ") {
			t.Fatalf("option must not contain Please run X: %q", opt)
		}
	}

	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ?`, escalatedKind).Scan(&escCount)
	}); err != nil {
		t.Fatal(err)
	}
	if escCount != 2 {
		t.Fatalf("expected 2 escalated events (rung 2 + rung 3), got %d", escCount)
	}

	// The new owner escalation notice wakes the operator while preserving its
	// owner routing and full escalation brief.
	pending, err = eval.Pending(ctx, "operator-session")
	if err != nil || len(pending) != 1 {
		t.Fatalf("expected 1 pending owner escalation for operator-session, got %d (err=%v)", len(pending), err)
	}
	if pending[0].Bundle.Escalation == nil || pending[0].Bundle.Escalation.EscalatedTo != "owner" {
		t.Fatalf("owner escalation routing/brief was not preserved: %+v", pending[0].Bundle.Escalation)
	}
	var ledger AlertLedger
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		var err error
		ledger, err = ReadAlertEpisodes(rd, AlertFilter{})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(ledger.Episodes) != 1 || ledger.Episodes[0].EscalatedTo != "owner" || ledger.Episodes[0].EscalationRung != 3 {
		t.Fatalf("unexpected ledger episode at Rung 3: %+v", ledger.Episodes)
	}
	alertID := ledger.Episodes[0].AlertID

	// Clear (window=30m expires) and reopen per D-TW-AF1: escalation ladder must reset cleanly and allow a fresh Rung 2.
	now = now.Add(35 * time.Minute)
	if _, err := eval.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	appendEscalationEvent(t, s, "drain.loop-fault", "drain", "loop", map[string]any{"reason": "panic-2"}, now)
	if _, err := eval.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}

	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		var rung int
		var escTo string
		if err := rd.QueryRow(`SELECT COALESCE(escalation_rung, 0), COALESCE(escalated_to, '') FROM alert_episodes WHERE alert_id = ?`, alertID).Scan(&rung, &escTo); err != nil {
			return err
		}
		if rung != 2 || escTo != "operator-session" {
			t.Fatalf("after reopen expected rung=2 escalated_to=operator-session, got rung=%d escalated_to=%q", rung, escTo)
		}
		return rd.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ? AND object_id = ?`, escalatedKind, alertID).Scan(&escCount)
	}); err != nil {
		t.Fatal(err)
	}
	if escCount != 3 {
		t.Fatalf("expected 3 escalated events after reopen (rung 2, rung 3, reopened rung 2), got %d", escCount)
	}
}

func testProofLagRule(t *testing.T) Rule {
	t.Helper()
	return Rule{
		ID:       "trunk-proof-lag",
		Severity: "warning",
		Reads:    Reads{Events: []string{"drain.heavy-progress"}},
		When: When{
			GroupBy:   "global",
			Pattern:   PredicateMatch,
			Match:     mustExpr(t, `event.kind == "drain.heavy-progress" and event.phase == "ended" and event.outcome == "red"`),
			Threshold: 1,
			Window:    4 * time.Hour,
		},
		Guidance: Guidance{Summary: "Trunk proof lag"},
		Delivery: Delivery{Remediation: RemediationEscalate, Receiver: "operator-session"},
		Enabled:  true,
	}
}

func TestEscalationSkipsSettledAlert(t *testing.T) {
	ctx := context.Background()
	s := setupEscalationStore(t)
	now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

	var dispatched []notify.OwnerEscalationNotice
	eval := &Evaluator{
		Store:         s,
		Rules:         []Rule{testProofLagRule(t)},
		Clock:         func() time.Time { return now },
		OwnerAttached: func(string) bool { return false },
		OwnerNotifier: func(_ context.Context, n notify.OwnerEscalationNotice) error {
			dispatched = append(dispatched, n)
			return nil
		},
	}
	if _, err := eval.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	appendEscalationEvent(t, s, "drain.heavy-progress", "trunk", "main", map[string]any{"phase": "ended", "outcome": "red"}, now)

	// Open and promote to Rung 2.
	if _, err := eval.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}

	var alertID string
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT alert_id FROM alert_episodes WHERE rule_id = 'trunk-proof-lag'`).Scan(&alertID)
	}); err != nil {
		t.Fatal(err)
	}

	// Whale investigates and settles the open alert with external-fix.
	now = now.Add(5 * time.Minute)
	if err := eval.Investigate(ctx, alertID, "whale", "external trunk fix applied", "observed green on upstream"); err != nil {
		t.Fatalf("Investigate: %v", err)
	}
	if err := eval.Settle(ctx, alertID, SettleOptions{
		By:      "whale",
		Outcome: OutcomeExternalFix,
		Ref:     "upstream@abc123",
		Reason:  "fixed externally",
	}); err != nil {
		t.Fatalf("Settle: %v", err)
	}

	// Advance past DefaultTrunkRedOwnerBound (2h) with no whale attached.
	// Settled alert must NOT escalate to Rung 3 / owner.
	now = now.Add(DefaultTrunkRedOwnerBound + time.Minute)
	if _, err := eval.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}

	if len(dispatched) != 0 {
		t.Fatalf("expected 0 owner escalation notices for settled alert, got %d: %+v", len(dispatched), dispatched)
	}
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		var state, settlement, escTo string
		var rung, escCount int
		if err := rd.QueryRow(`SELECT state, settlement_state, COALESCE(escalated_to, ''), COALESCE(escalation_rung, 0) FROM alert_episodes WHERE alert_id = ?`, alertID).
			Scan(&state, &settlement, &escTo, &rung); err != nil {
			return err
		}
		if state == "resolved" {
			t.Fatalf("expected episode to remain open while settled, got state=%q", state)
		}
		if settlement != "settled" {
			t.Fatalf("expected settlement_state=settled, got %q", settlement)
		}
		if rung != 2 || escTo != "operator-session" {
			t.Fatalf("settled alert must stay at rung=2 escalated_to=operator-session, got rung=%d escalated_to=%q", rung, escTo)
		}
		if err := rd.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ? AND object_id = ?`, escalatedKind, alertID).Scan(&escCount); err != nil {
			return err
		}
		if escCount != 1 {
			t.Fatalf("expected only 1 escalated event (initial rung 2), got %d", escCount)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestEscalationWhaleAttachedRecognizesWhaleOwner(t *testing.T) {
	t.Run("delivery-cursor-whale-prevents-no-whale-attached", func(t *testing.T) {
		ctx := context.Background()
		s := setupEscalationStore(t)
		now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

		var dispatched []notify.OwnerEscalationNotice
		eval := &Evaluator{
			Store: s,
			Rules: []Rule{testProofLagRule(t)},
			Clock: func() time.Time { return now },
			OwnerNotifier: func(_ context.Context, n notify.OwnerEscalationNotice) error {
				dispatched = append(dispatched, n)
				return nil
			},
		}
		if _, err := eval.EvaluateRules(ctx); err != nil {
			t.Fatal(err)
		}
		// Attach a live `tillr-watch wait --owner whale` consumer via BeginWait.
		waitStart, err := eval.BeginWait(ctx, "whale")
		if err != nil {
			t.Fatalf("BeginWait(whale): %v", err)
		}

		appendEscalationEvent(t, s, "drain.heavy-progress", "trunk", "main", map[string]any{"phase": "ended", "outcome": "red"}, now)
		if _, err := eval.EvaluateRules(ctx); err != nil {
			t.Fatal(err)
		}

		var alertID string
		if err := s.ReadTx(ctx, func(rd *store.Reader) error {
			return rd.QueryRow(`SELECT alert_id FROM alert_episodes WHERE rule_id = 'trunk-proof-lag'`).Scan(&alertID)
		}); err != nil {
			t.Fatal(err)
		}

		// Investigate so zeroProgress is false, leaving only !whaleAttached as a potential Rung 3 trigger.
		now = now.Add(5 * time.Minute)
		if err := eval.Investigate(ctx, alertID, "whale", "investigating lag", "checking proof run"); err != nil {
			t.Fatalf("Investigate: %v", err)
		}

		// Past DefaultTrunkRedOwnerBound (2h): whale is attached, so must NOT escalate to Rung 3.
		now = now.Add(DefaultTrunkRedOwnerBound + time.Minute)
		if _, err := eval.EvaluateRules(ctx); err != nil {
			t.Fatal(err)
		}
		if len(dispatched) != 0 {
			t.Fatalf("expected 0 owner notices while --owner whale is attached, got %d: %+v", len(dispatched), dispatched)
		}

		// Detach whale: now Rung 3 escalation with :no-whale-attached should fire.
		if err := eval.EndWait(ctx, "whale", waitStart); err != nil {
			t.Fatalf("EndWait(whale): %v", err)
		}
		now = now.Add(time.Minute)
		if _, err := eval.EvaluateRules(ctx); err != nil {
			t.Fatal(err)
		}
		if len(dispatched) != 1 {
			t.Fatalf("expected 1 owner notice after whale detached, got %d", len(dispatched))
		}
		if dispatched[0].Reason != "trunk-red-owner-bound-exceeded:no-whale-attached" {
			t.Fatalf("reason = %q, want trunk-red-owner-bound-exceeded:no-whale-attached", dispatched[0].Reason)
		}
	})

	t.Run("owner-attached-hook-whale", func(t *testing.T) {
		ctx := context.Background()
		s := setupEscalationStore(t)
		now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

		var dispatched []notify.OwnerEscalationNotice
		eval := &Evaluator{
			Store:         s,
			Rules:         []Rule{testProofLagRule(t)},
			Clock:         func() time.Time { return now },
			OwnerAttached: func(owner string) bool { return owner == "whale" },
			OwnerNotifier: func(_ context.Context, n notify.OwnerEscalationNotice) error {
				dispatched = append(dispatched, n)
				return nil
			},
		}
		if _, err := eval.EvaluateRules(ctx); err != nil {
			t.Fatal(err)
		}
		appendEscalationEvent(t, s, "drain.heavy-progress", "trunk", "main", map[string]any{"phase": "ended", "outcome": "red"}, now)
		if _, err := eval.EvaluateRules(ctx); err != nil {
			t.Fatal(err)
		}
		var alertID string
		if err := s.ReadTx(ctx, func(rd *store.Reader) error {
			return rd.QueryRow(`SELECT alert_id FROM alert_episodes WHERE rule_id = 'trunk-proof-lag'`).Scan(&alertID)
		}); err != nil {
			t.Fatal(err)
		}
		now = now.Add(5 * time.Minute)
		if err := eval.Investigate(ctx, alertID, "whale", "investigating lag", "checking proof run"); err != nil {
			t.Fatalf("Investigate: %v", err)
		}

		now = now.Add(DefaultTrunkRedOwnerBound + time.Minute)
		if _, err := eval.EvaluateRules(ctx); err != nil {
			t.Fatal(err)
		}
		if len(dispatched) != 0 {
			t.Fatalf("expected 0 owner notices when OwnerAttached(whale)=true, got %d: %+v", len(dispatched), dispatched)
		}
	})

	t.Run("triage-owner-does-not-count-as-whale", func(t *testing.T) {
		ctx := context.Background()
		s := setupEscalationStore(t)
		now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

		var dispatched []notify.OwnerEscalationNotice
		eval := &Evaluator{
			Store: s,
			Rules: []Rule{testProofLagRule(t)},
			Clock: func() time.Time { return now },
			OwnerNotifier: func(_ context.Context, n notify.OwnerEscalationNotice) error {
				dispatched = append(dispatched, n)
				return nil
			},
		}
		if _, err := eval.EvaluateRules(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := eval.BeginWait(ctx, "tillr-triage"); err != nil {
			t.Fatalf("BeginWait(tillr-triage): %v", err)
		}
		appendEscalationEvent(t, s, "drain.heavy-progress", "trunk", "main", map[string]any{"phase": "ended", "outcome": "red"}, now)
		if _, err := eval.EvaluateRules(ctx); err != nil {
			t.Fatal(err)
		}
		var alertID string
		if err := s.ReadTx(ctx, func(rd *store.Reader) error {
			return rd.QueryRow(`SELECT alert_id FROM alert_episodes WHERE rule_id = 'trunk-proof-lag'`).Scan(&alertID)
		}); err != nil {
			t.Fatal(err)
		}
		now = now.Add(5 * time.Minute)
		if err := eval.Investigate(ctx, alertID, "whale", "investigating lag", "checking proof run"); err != nil {
			t.Fatalf("Investigate: %v", err)
		}

		now = now.Add(DefaultTrunkRedOwnerBound + time.Minute)
		if _, err := eval.EvaluateRules(ctx); err != nil {
			t.Fatal(err)
		}
		if len(dispatched) != 1 {
			t.Fatalf("expected 1 owner notice when only tillr-triage is attached, got %d", len(dispatched))
		}
		if dispatched[0].Reason != "trunk-red-owner-bound-exceeded:no-whale-attached" {
			t.Fatalf("reason = %q, want trunk-red-owner-bound-exceeded:no-whale-attached", dispatched[0].Reason)
		}
	})
}
