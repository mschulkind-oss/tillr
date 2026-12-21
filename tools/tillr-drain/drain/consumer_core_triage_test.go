package drain

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/invariants"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

func TestFileTriageDefectForRuleSkipsShippedRulesInConsumerRepo(t *testing.T) {
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	rules := []watch.Rule{{ID: "drain-item-fault", Scope: "core"}}
	newLoop := func(root string) *Loop {
		return &Loop{cfg: LoopConfig{
			Root:       root,
			Store:      storePath,
			Report:     io.Discard,
			WatchRules: rules,
			Now:        func() time.Time { return time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC) },
		}}
	}

	consumer := t.TempDir()
	if got := newLoop(consumer).fileTriageDefectForRule(ctx, s, "", "drain-item-fault", "alrt-1", "triage-run-failed:drain-item-fault", "Fix", "words"); got != "" {
		t.Fatalf("consumer repo filed %q for a shipped rule", got)
	}
	if got := newLoop(consumer).fileTriageDefectForRule(ctx, s, "", "repo-own-rule", "alrt-2", "triage-run-failed:repo-own-rule", "Fix", "words for repo-own-rule"); got == "" {
		t.Fatal("consumer repo must still file for a rule it does not ship")
	}

	source := t.TempDir()
	if err := os.MkdirAll(filepath.Join(source, "tools", "tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "tools", "tillr", "go.mod"), []byte("module github.com/mschulkind-oss/tillr\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !invariants.IsTillrSourceRepo(source) {
		t.Skip("source-repo fixture not recognized")
	}
	if got := newLoop(source).fileTriageDefectForRule(ctx, s, "", "drain-item-fault", "alrt-3", "triage-run-failed:drain-item-fault", "Fix", "words for drain-item-fault"); got == "" {
		t.Fatal("tillr source repo must still file triage defects for core rules")
	}
}

func TestConsumerCoreRuleIDsIsEmptyOutsideConsumerRepos(t *testing.T) {
	l := &Loop{cfg: LoopConfig{WatchRules: []watch.Rule{{ID: "x", Scope: "core"}}, Report: io.Discard}}
	if got := l.consumerCoreRuleIDs(context.Background()); got != nil {
		t.Fatalf("no root: got %v", got)
	}
}

func TestDispatchAlertTriageSkipsSeatTriageAndEscalatesShippedRulesInConsumerRepo(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	rules := triageTestRules()

	var runs atomic.Int32
	steps := &triageSteps{
		onRun: func(ctx context.Context, req run.Request) (run.Record, string, error) {
			runs.Add(1)
			code := 0
			return run.Record{RunID: req.RunID, LaneID: req.LaneID, Backend: req.Backend, State: run.StateExited, ExitCode: &code, EndCause: run.EndNormalExit}, "", nil
		},
	}

	l := setupTriageLoop(t, f, steps, rules)
	// Remove tools/tillr/go.mod so f.root is a consumer repository.
	if err := os.Remove(filepath.Join(f.root, "tools", "tillr", "go.mod")); err != nil {
		t.Fatal(err)
	}
	if invariants.IsTillrSourceRepo(f.root) {
		t.Fatal("expected consumer repo fixture")
	}

	emitTriageFactAndEvaluate(t, f, rules, triageTestEventKind, "s1", triageTestBaseNow.Add(time.Second))

	l.dispatchAlertTriage(ctx)
	l.triageWG.Wait()

	if got := runs.Load(); got != 0 {
		t.Fatalf("expected 0 SeatTriage runs for shipped rule in consumer repo, got %d", got)
	}

	rdStore, err := store.OpenRead(ctx, f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer rdStore.Close()

	var alertID, triageState, triageOutcome, escalatedTo, triageRunID, finding, actionNeeded string
	var eligibleCount int
	err = rdStore.ReadTx(ctx, func(rd *store.Reader) error {
		if err := rd.QueryRow(`SELECT alert_id, COALESCE(triage_state, ''), COALESCE(triage_outcome, ''), COALESCE(escalated_to, ''), COALESCE(triage_run_id, ''), COALESCE(triage_finding, ''), COALESCE(triage_action_needed, '')
			FROM alert_episodes WHERE rule_id = ?`, rules[0].ID).
			Scan(&alertID, &triageState, &triageOutcome, &escalatedTo, &triageRunID, &finding, &actionNeeded); err != nil {
			return err
		}
		eligible, err := watch.ReadEligibleTriageEpisodes(rd, map[string]bool{rules[0].ID: true})
		if err != nil {
			return err
		}
		eligibleCount = len(eligible)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if triageOutcome != "escalated" || escalatedTo != "operator-session" {
		t.Fatalf("expected escalated/operator-session, got outcome=%q escalated_to=%q (triage_state=%q)", triageOutcome, escalatedTo, triageState)
	}
	if wantRunID := "drain-consumer-core-" + alertID; triageRunID != wantRunID {
		t.Fatalf("expected triage_run_id %q, got %q", wantRunID, triageRunID)
	}
	if !strings.Contains(finding, rules[0].ID) || !strings.Contains(actionNeeded, alertID) {
		t.Fatalf("expected finding/actionNeeded to reference rule and alert, got finding=%q action=%q", finding, actionNeeded)
	}
	if eligibleCount != 0 {
		t.Fatalf("expected escalated episode to leave eligible triage set, got %d", eligibleCount)
	}

	// Second pass must not dispatch SeatTriage or fail.
	l.dispatchAlertTriage(ctx)
	l.triageWG.Wait()
	if got := runs.Load(); got != 0 {
		t.Fatalf("expected still 0 SeatTriage runs on second pass, got %d", got)
	}
}

func TestDispatchAlertTriageDispatchesRepoOwnedRuleInConsumerRepo(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	rules := triageTestRules()
	rules[0].ID = "repo-own-triage-rule"
	rules[0].Scope = "*"

	var runs atomic.Int32
	steps := &triageSteps{
		onRun: func(ctx context.Context, req run.Request) (run.Record, string, error) {
			runs.Add(1)
			s := openWritableFixture(t, f.storePath)
			defer s.Close()
			eval := watch.Evaluator{Store: s, Rules: rules, Clock: func() time.Time { return triageTestBaseNow }}
			if err := eval.RecordTriage(ctx, req.ItemID, watch.RecordTriageOptions{
				RunID:        req.RunID,
				Outcome:      "escalated",
				EscalateTo:   "operator-session",
				Finding:      "repo fault",
				ActionNeeded: "inspect repo fault",
			}); err != nil {
				t.Errorf("RecordTriage: %v", err)
			}
			code := 0
			return run.Record{RunID: req.RunID, LaneID: req.LaneID, Backend: req.Backend, State: run.StateExited, ExitCode: &code, EndCause: run.EndNormalExit}, "", nil
		},
	}

	l := setupTriageLoop(t, f, steps, rules)
	if err := os.Remove(filepath.Join(f.root, "tools", "tillr", "go.mod")); err != nil {
		t.Fatal(err)
	}

	emitTriageFactAndEvaluate(t, f, rules, triageTestEventKind, "s1", triageTestBaseNow.Add(time.Second))

	l.dispatchAlertTriage(ctx)
	l.triageWG.Wait()

	if got := runs.Load(); got != 1 {
		t.Fatalf("expected 1 SeatTriage run for repo-owned rule in consumer repo, got %d", got)
	}
}

func TestDispatchAlertTriageGivesConsumerSlowGateRuleASeatPath(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	rules := triageTestRules()
	rules[0].ID = "fast-gate-run-slow"

	var runs atomic.Int32
	steps := &triageSteps{
		onRun: func(ctx context.Context, req run.Request) (run.Record, string, error) {
			runs.Add(1)
			s := openWritableFixture(t, f.storePath)
			defer s.Close()
			eval := watch.Evaluator{Store: s, Rules: rules, Clock: func() time.Time { return triageTestBaseNow }}
			if err := eval.RecordTriage(ctx, req.ItemID, watch.RecordTriageOptions{
				RunID:        req.RunID,
				Outcome:      "escalated",
				EscalateTo:   "operator-session",
				Finding:      "consumer triage inspected the slow gate",
				ActionNeeded: "finish the consumer-owned investigation",
			}); err != nil {
				t.Errorf("RecordTriage: %v", err)
			}
			code := 0
			return run.Record{RunID: req.RunID, LaneID: req.LaneID, Backend: req.Backend, State: run.StateExited, ExitCode: &code, EndCause: run.EndNormalExit}, "", nil
		},
	}

	l := setupTriageLoop(t, f, steps, rules)
	if err := os.Remove(filepath.Join(f.root, "tools", "tillr", "go.mod")); err != nil {
		t.Fatal(err)
	}
	emitTriageFactAndEvaluate(t, f, rules, triageTestEventKind, "go-test", triageTestBaseNow.Add(time.Second))

	l.dispatchAlertTriage(ctx)
	l.triageWG.Wait()

	if got := runs.Load(); got != 1 {
		t.Fatalf("expected slow-gate alert to take consumer SeatTriage path, got %d runs", got)
	}
}

func TestRecoverStaleTriageClaimsClearsClaimWithoutFilingInConsumerRepo(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	rules := triageTestRules()
	rules[0].ID = "repo-own-triage-rule"
	rules[0].Scope = "*"

	l := setupTriageLoop(t, f, &triageSteps{}, rules)
	if err := os.Remove(filepath.Join(f.root, "tools", "tillr", "go.mod")); err != nil {
		t.Fatal(err)
	}

	emitTriageFactAndEvaluate(t, f, rules, triageTestEventKind, "s-stale", triageTestBaseNow.Add(time.Second))

	s := openWritableFixture(t, f.storePath)
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE alert_episodes SET active_triage_run_id = 'triage-missing-run', triage_state = 'triaging' WHERE subject_key = 's-stale'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	l.recoverStaleTriageClaims(ctx)

	rd, err := store.Open(ctx, f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer rd.Close()
	var activeRun, trackingItem string
	var itemsCount int
	if err := rd.ReadTx(ctx, func(tx *store.Reader) error {
		if err := tx.QueryRow(`SELECT COALESCE(active_triage_run_id, ''), COALESCE(tracking_item_id, '') FROM alert_episodes WHERE subject_key = 's-stale'`).Scan(&activeRun, &trackingItem); err != nil {
			return err
		}
		return tx.QueryRow(`SELECT COUNT(*) FROM items`).Scan(&itemsCount)
	}); err != nil {
		t.Fatal(err)
	}
	if activeRun != "" {
		t.Fatalf("expected stale active_triage_run_id cleared, got %q", activeRun)
	}
	if trackingItem != "" || itemsCount != 0 {
		t.Fatalf("expected no defect item filed in consumer repo, got trackingItem=%q itemsCount=%d", trackingItem, itemsCount)
	}
}

func TestRouteResolvedAlertsFailsClosedInConsumerRepo(t *testing.T) {
	ctx := context.Background()
	consumer := t.TempDir()
	emptyShare := t.TempDir()
	t.Setenv("TILLR_INSTALL_ROOT", emptyShare)
	t.Setenv("XDG_DATA_HOME", emptyShare)
	t.Setenv("HOME", emptyShare)

	storePath := filepath.Join(consumer, ".tillr", "state.db")
	if err := os.MkdirAll(filepath.Dir(storePath), 0o755); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO alert_episodes(alert_id,rule_id,subject_key,episode_num,state,severity,condition_fingerprint,opened_seq,opened_at,last_observed_seq,last_observed_at,bundle_json,settlement_state) VALUES('alrt-loop-no-pass','drain-loop-no-pass','global',1,'resolved','warning','fp',1,1,1,1,'{}','uninvestigated')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()

	l := &Loop{cfg: LoopConfig{
		Root:   consumer,
		Store:  storePath,
		Report: io.Discard,
		Now:    func() time.Time { return time.Date(2026, 12, 17, 16, 0, 0, 0, time.UTC) },
	}}
	l.routeResolvedAlerts(ctx)

	rd, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer rd.Close()
	var itemsCount int
	if err := rd.ReadTx(ctx, func(tx *store.Reader) error {
		return tx.QueryRow(`SELECT COUNT(*) FROM items`).Scan(&itemsCount)
	}); err != nil {
		t.Fatal(err)
	}
	if itemsCount != 0 {
		t.Fatalf("expected 0 items filed in consumer repo without local repo rules, got %d", itemsCount)
	}
}
