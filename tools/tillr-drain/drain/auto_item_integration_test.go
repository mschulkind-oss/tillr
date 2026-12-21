package drain

import (
	"context"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

func init() {
	_ = event.Register("watch-test.diag-fact", "watch-test")
}

func autoItemIntegrationRules(t *testing.T) []watch.Rule {
	t.Helper()
	clearExpr, err := watch.ParseExpression(`event.kind == "` + triageTestClearKind + `"`)
	if err != nil {
		t.Fatal(err)
	}
	return []watch.Rule{
		{
			ID:       "det-auto-integration",
			Scope:    "core",
			Enabled:  true,
			Severity: "warning",
			Reads:    watch.Reads{Events: []string{triageTestEventKind, triageTestClearKind}},
			When: watch.When{
				Pattern:   watch.PredicateMatch,
				GroupBy:   "subject",
				Threshold: 1,
				Window:    24 * time.Hour,
				ClearWhen: clearExpr,
			},
			Guidance: watch.Guidance{Summary: "Deterministic issue on {{subject}}"},
			Delivery: watch.Delivery{
				Remediation: watch.RemediationAutoItem,
				Receiver:    "triage",
				Template: &watch.AutoItemTemplate{
					Title: "Fix {{rule_id}} on {{subject}}",
					Words: "Investigate {{alert_id}} for {{subject}}: {{summary}}",
				},
			},
		},
		{
			ID:       "diag-auto-integration",
			Scope:    "core",
			Enabled:  true,
			Severity: "warning",
			Reads:    watch.Reads{Events: []string{"watch-test.diag-fact", triageTestClearKind}},
			When: watch.When{
				Pattern:   watch.PredicateMatch,
				GroupBy:   "subject",
				Threshold: 1,
				Window:    24 * time.Hour,
				ClearWhen: clearExpr,
			},
			Delivery: watch.Delivery{
				Remediation: watch.RemediationAutoItem,
				Receiver:    "triage",
			},
		},
	}
}

func TestAutoItemLoopQuietRewakeTriggersAndAutoSettle(t *testing.T) {
	f := newRefusalLoopFixture(t)
	rules := autoItemIntegrationRules(t)
	now := triageTestBaseNow
	var triageRuns atomic.Int32

	steps := &triageSteps{
		onRun: func(ctx context.Context, req run.Request) (run.Record, string, error) {
			triageRuns.Add(1)
			code := 0
			return run.Record{RunID: req.RunID, LaneID: req.LaneID, Backend: req.Backend, State: run.StateExited, ExitCode: &code, EndCause: run.EndNormalExit}, "", nil
		},
	}
	l := setupTriageLoop(t, f, steps, rules)
	l.cfg.Now = func() time.Time { return now }

	// 1. Deterministic rule opens -> dispatchAlertTriage files deduplicated item directly
	// without dispatching SeatTriage.
	emitTriageFactAndEvaluate(t, f, rules, triageTestEventKind, "s-quiet", now)
	l.dispatchAlertTriage(context.Background())
	l.triageWG.Wait()
	if triageRuns.Load() != 0 {
		t.Fatalf("expected 0 SeatTriage runs for deterministic rule, got %d", triageRuns.Load())
	}

	s := openWritableFixture(t, f.storePath)
	defer s.Close()
	ctx := context.Background()
	var alertID, itemID, sst, tState string
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT alert_id, COALESCE(tracking_item_id, ''), settlement_state, triage_state FROM alert_episodes WHERE rule_id='det-auto-integration' AND subject_key='s-quiet'`).
			Scan(&alertID, &itemID, &sst, &tState)
	}); err != nil {
		t.Fatal(err)
	}
	if itemID == "" || sst != "investigated" || tState != "settled" {
		t.Fatalf("unexpected auto-item state: item=%q sst=%q triage=%q", itemID, sst, tState)
	}

	// 2. Quiet-while-moving (D-TW-AF2): item is in-queue with recent updated_at -> Pending & UnsettledReminders are quiet.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='in-queue', updated_at=? WHERE item_id=?`, now.UnixMilli(), itemID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	eval := watch.Evaluator{Store: s, Rules: rules, Clock: func() time.Time { return now }}
	if _, err := eval.Evaluate(ctx); err != nil {
		t.Fatal(err)
	}
	if notices, err := eval.Pending(ctx, "operator-session"); err != nil || len(notices) != 0 {
		t.Fatalf("expected 0 pending notices while item is in-queue, got %d (err=%v)", len(notices), err)
	}
	now = now.Add(30 * time.Minute)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET updated_at=? WHERE item_id=?`, now.UnixMilli(), itemID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if rem, err := eval.UnsettledReminders(ctx, "operator-session", 15*time.Minute); err != nil || len(rem) != 0 {
		t.Fatalf("expected 0 unsettled reminders while item is actively moving, got %d (err=%v)", len(rem), err)
	}

	// Helper to assert one re-wake cause is emitted and delivered to operator-session.
	assertRewake := func(wantCause string) {
		t.Helper()
		if _, err := eval.Evaluate(ctx); err != nil {
			t.Fatal(err)
		}
		var cause string
		_ = s.ReadTx(ctx, func(rd *store.Reader) error {
			return rd.QueryRow(`SELECT COALESCE(quiet_wake_cause, '') FROM alert_episodes WHERE alert_id=?`, alertID).Scan(&cause)
		})
		if cause != wantCause {
			t.Fatalf("quiet_wake_cause = %q, want %q", cause, wantCause)
		}
		notices, err := eval.Pending(ctx, "operator-session")
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, n := range notices {
			if n.AlertID == alertID {
				found = true
			}
		}
		if !found {
			t.Fatalf("expected Pending(operator-session) to deliver wake %q for %s, got %+v", wantCause, alertID, notices)
		}
		seq := notices[len(notices)-1].Seq
		if err := eval.Shown(ctx, "operator-session", seq); err != nil {
			t.Fatal(err)
		}
		if err := eval.Seen(ctx, "operator-session", seq); err != nil {
			t.Fatal(err)
		}
	}

	// 3. Re-wake trigger: blocked
	now = now.Add(time.Minute)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='blocked', waiting_on='item-dep', updated_at=? WHERE item_id=?`, now.UnixMilli(), itemID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	assertRewake("linked-item-blocked")

	// Resume quiet in-queue.
	now = now.Add(time.Minute)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='in-queue', waiting_on='', updated_at=? WHERE item_id=?`, now.UnixMilli(), itemID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := eval.Evaluate(ctx); err != nil {
		t.Fatal(err)
	}

	// 4. In-queue idleness never wakes the operator (see tillr/watch/quiet.go); the stalled
	// wake is for a blocked item waiting on a design seat.
	now = now.Add(3 * time.Hour)
	if _, err := eval.Evaluate(ctx); err != nil {
		t.Fatal(err)
	}
	var idleCause string
	_ = s.ReadTx(ctx, func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT COALESCE(quiet_wake_cause, '') FROM alert_episodes WHERE alert_id=?`, alertID).Scan(&idleCause)
	})
	if idleCause != "" {
		t.Fatalf("quiet_wake_cause = %q for idle in-queue item, want no wake", idleCause)
	}

	// Resume quiet in-queue.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='in-queue', updated_at=? WHERE item_id=?`, now.UnixMilli(), itemID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := eval.Evaluate(ctx); err != nil {
		t.Fatal(err)
	}

	// 5. Re-wake trigger: not-started past 10m
	now = now.Add(15 * time.Minute)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='not-started', updated_at=? WHERE item_id=?`, now.Add(-15*time.Minute).UnixMilli(), itemID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	assertRewake("linked-item-not-started")

	// 6. Re-wake trigger: closed
	now = now.Add(time.Minute)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed', updated_at=? WHERE item_id=?`, now.UnixMilli(), itemID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	assertRewake("linked-item-closed")

	// 7. Re-wake trigger: missing
	now = now.Add(time.Minute)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='in-queue', updated_at=? WHERE item_id=?`, now.UnixMilli(), itemID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := eval.Evaluate(ctx); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE alert_episodes SET tracking_item_id='item-missing-xyz' WHERE alert_id=?`, alertID); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE alert_item_links SET item_id='item-missing-xyz' WHERE alert_id=?`, alertID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	assertRewake("linked-item-missing")

	// 8. Re-wake trigger: post-landing recurrence (while episode is still open,
	// linked item lands and a newer fact fires -> recurred-after-item-landed).
	now = now.Add(time.Minute)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE alert_episodes SET tracking_item_id=?, quiet_wake_cause='' WHERE alert_id=?`, itemID, alertID); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE alert_item_links SET item_id=? WHERE alert_id=?`, itemID, alertID); err != nil {
			return err
		}
		var maxSeq int64
		_ = tx.QueryRow(`SELECT COALESCE(MAX(seq), 0) FROM events`).Scan(&maxSeq)
		_, err := tx.Exec(`UPDATE items SET state='landed', updated_at=?, event_seq=? WHERE item_id=?`, now.UnixMilli(), maxSeq, itemID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	emitTriageFactAndEvaluate(t, f, rules, triageTestEventKind, "s-quiet", now)
	assertRewake("recurred-after-item-landed")

	// 9. Post-landing auto-settlement (D-TW-AF5): condition clears while item is landed.
	now = now.Add(time.Minute)
	emitTriageFactAndEvaluate(t, f, rules, triageTestClearKind, "s-quiet", now)
	if _, err := eval.Evaluate(ctx); err != nil {
		t.Fatal(err)
	}
	var epState, epSst, settledBy string
	_ = s.ReadTx(ctx, func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT state, settlement_state, COALESCE(settled_by, '') FROM alert_episodes WHERE alert_id=?`, alertID).
			Scan(&epState, &epSst, &settledBy)
	})
	if epState != "resolved" || epSst != "settled" || settledBy != "evaluator" {
		t.Fatalf("expected D-TW-AF5 auto-settlement (resolved/settled/evaluator), got %s/%s/%q", epState, epSst, settledBy)
	}
	if notices, err := eval.Pending(ctx, "operator-session"); err != nil || len(notices) != 0 {
		t.Fatalf("expected 0 pending notices after auto-settlement, got %d", len(notices))
	}
}

func TestAutoItemBusyStoreAndClosedBackendPreserveOpenUnlinked(t *testing.T) {
	if testing.Short() {
		t.Skip("heavy multi-lane/integration stress test; run without -short")
	}
	f := newRefusalLoopFixture(t)
	rules := autoItemIntegrationRules(t)
	now := triageTestBaseNow

	// 1. Busy store: hold an EXCLUSIVE SQLite transaction on state.db from a second
	// connection while RouteAutoItems / dispatchAlertTriage runs -> alert stays open and unlinked.
	emitTriageFactAndEvaluate(t, f, rules, triageTestEventKind, "s-busy", now)
	l := setupTriageLoop(t, f, &triageSteps{}, rules)
	l.cfg.Now = func() time.Time { return now }

	locker, err := store.Open(context.Background(), f.storePath, false)
	if err != nil {
		t.Fatal(err)
	}
	doneLock := make(chan struct{})
	locked := make(chan struct{})
	go func() {
		_ = locker.WriteTx(context.Background(), func(_ *store.Tx) error {
			close(locked)
			<-doneLock
			return nil
		})
	}()
	<-locked
	// The store's busy wait is 30s with retries; bound the contended dispatch so the
	// test observes the busy failure instead of waiting it out.
	busyCtx, cancelBusy := context.WithTimeout(context.Background(), 500*time.Millisecond)
	l.dispatchAlertTriage(busyCtx)
	cancelBusy()
	close(doneLock)
	_ = locker.Close()

	s := openWritableFixture(t, f.storePath)
	defer s.Close()
	ctx := context.Background()
	var epState, sst, tracked string
	var linkCount int
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		if err := rd.QueryRow(`SELECT state, settlement_state, COALESCE(tracking_item_id, '') FROM alert_episodes WHERE subject_key='s-busy'`).
			Scan(&epState, &sst, &tracked); err != nil {
			return err
		}
		return rd.QueryRow(`SELECT COUNT(*) FROM alert_item_links`).Scan(&linkCount)
	}); err != nil {
		t.Fatal(err)
	}
	if epState != "open" || sst != "uninvestigated" || tracked != "" || linkCount != 0 {
		t.Fatalf("busy-store failure mutated episode: state=%q sst=%q tracked=%q links=%d", epState, sst, tracked, linkCount)
	}

	// 2. Closed backend on diagnostic rule -> remains open and unlinked (never quiet or settled).
	l.cfg.WatchRules = rules
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO backend_windows(backend, kind, fraction, status, reset_at, run_id) VALUES ('pi-scout', 'window', 1.0, 'shut', ?, 'run-shut')`,
			now.Add(time.Hour).Format(time.RFC3339))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	_ = filepath.Join(f.root, "unused")
	emitTriageFactAndEvaluate(t, f, rules, "watch-test.diag-fact", "s-closed-backend", now)
	l.dispatchAlertTriage(context.Background())
	l.triageWG.Wait()

	var diagState, diagSst, diagTracked string
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT state, settlement_state, COALESCE(tracking_item_id, '') FROM alert_episodes WHERE subject_key='s-closed-backend'`).
			Scan(&diagState, &diagSst, &diagTracked)
	}); err != nil {
		t.Fatal(err)
	}
	if diagState != "open" || diagSst == "settled" || diagTracked != "" {
		t.Fatalf("closed-backend diagnostic episode settled or linked: state=%q sst=%q tracked=%q", diagState, diagSst, diagTracked)
	}
	_ = item.SeatTriage
}
