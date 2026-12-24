package drain

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/invariants"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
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

func TestSubjectItemRuleInConsumerRepoEscalatesToItemRefusalHistory(t *testing.T) {
	// Both rules ship with auto-item remediation, so routeAutoItems sees them
	// before triage does and must not refuse them as tillr code faults.
	for _, ruleID := range []string{"drain-item-fifth-attempt", "drain-repeated-verifier-refusals"} {
		t.Run(ruleID, func(t *testing.T) { testSubjectItemRuleEscalation(t, ruleID) })
	}
}

func testSubjectItemRuleEscalation(t *testing.T, ruleID string) {
	t.Helper()
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	rules := triageTestRules()
	rules[0].ID = ruleID
	rules[0].Delivery.Remediation = watch.RemediationAutoItem
	rules[0].When.GroupBy = "item_id"
	rules[0].Reads.Events = []string{"drain.refusal", triageTestClearKind}

	var runs atomic.Int32
	steps := &triageSteps{
		onRun: func(ctx context.Context, req run.Request) (run.Record, string, error) {
			runs.Add(1)
			code := 0
			return run.Record{RunID: req.RunID, LaneID: req.LaneID, Backend: req.Backend, State: run.StateExited, ExitCode: &code, EndCause: run.EndNormalExit}, "", nil
		},
	}

	l := setupTriageLoop(t, f, steps, rules)
	if err := os.Remove(filepath.Join(f.root, "tools", "tillr", "go.mod")); err != nil {
		t.Fatal(err)
	}
	if invariants.IsTillrSourceRepo(f.root) {
		t.Fatal("expected consumer repo fixture")
	}
	if !subjectItemRuleIDs(rules)[rules[0].ID] {
		t.Fatalf("expected %s to be a subject-item rule", rules[0].ID)
	}

	emitItemFactAndEvaluate(t, f, rules, "drain.refusal", "item-request-aaaa", triageTestBaseNow.Add(time.Second))

	l.dispatchAlertTriage(ctx)
	l.triageWG.Wait()

	if got := runs.Load(); got != 0 {
		t.Fatalf("expected 0 SeatTriage runs for consumer-core rule, got %d", got)
	}

	rdStore, err := store.OpenRead(ctx, f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer rdStore.Close()

	var alertID, outcome, escalatedTo, finding, actionNeeded string
	err = rdStore.ReadTx(ctx, func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT alert_id, COALESCE(triage_outcome, ''), COALESCE(escalated_to, ''), COALESCE(triage_finding, ''), COALESCE(triage_action_needed, '')
			FROM alert_episodes WHERE rule_id = ?`, rules[0].ID).
			Scan(&alertID, &outcome, &escalatedTo, &finding, &actionNeeded)
	})
	if err != nil {
		t.Fatal(err)
	}
	if outcome != "escalated" || escalatedTo != "operator-session" {
		t.Fatalf("expected escalated/operator-session, got outcome=%q escalated_to=%q", outcome, escalatedTo)
	}
	if strings.Contains(finding, "report a tillr-side fault") || strings.Contains(actionNeeded, "upstream") {
		t.Fatalf("subject-item alert must not be short-circuited as a tillr-core defect: finding=%q action=%q", finding, actionNeeded)
	}
	for _, want := range []string{"item-request-aaaa", "refusal and attempt history", "tillr drain why item-request-aaaa"} {
		if !strings.Contains(finding+" "+actionNeeded, want) {
			t.Fatalf("expected %q in finding/action, got finding=%q action=%q", want, finding, actionNeeded)
		}
	}
}

// emitItemFactAndEvaluate records one fact of kind attached to a queue
// item, so an item_id-grouped rule keys its episode on that item.
func emitItemFactAndEvaluate(t *testing.T, f refusalLoopFixture, rules []watch.Rule, kind, itemID string, now time.Time) {
	t.Helper()
	s := openWritableFixture(t, f.storePath)
	defer s.Close()
	eval := watch.Evaluator{Store: s, Rules: rules, Clock: func() time.Time { return now }}
	if _, err := eval.Evaluate(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		payload, err := json.Marshal(map[string]string{"subject": itemID, "item_id": itemID})
		if err != nil {
			return err
		}
		_, err = tx.Append(event.Event{
			Kind:       kind,
			At:         now,
			ObjectType: "item",
			ObjectID:   &itemID,
			Payload:    payload,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := eval.Evaluate(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestSubjectItemRuleIDsOnlyCoversItemOnlyRefusalRules(t *testing.T) {
	rules := []watch.Rule{
		{ID: "drain-item-fifth-attempt", When: watch.When{GroupBy: "item_id"}, Reads: watch.Reads{Events: []string{"drain.refusal"}}},
		{ID: "drain-repeated-step-dispatches", When: watch.When{GroupBy: "item_id", GroupByList: []string{"item_id", "node"}}, Reads: watch.Reads{Events: []string{"drain.refusal"}}},
		{ID: "item-keyed-no-refusals", When: watch.When{GroupBy: "item_id"}, Reads: watch.Reads{Events: []string{"land.landing"}}},
		{ID: "object-keyed", When: watch.When{GroupBy: "object_id"}, Reads: watch.Reads{Events: []string{"drain.refusal"}}},
	}
	got := subjectItemRuleIDs(rules)
	if !got["drain-item-fifth-attempt"] || len(got) != 1 {
		t.Fatalf("subjectItemRuleIDs = %v, want only drain-item-fifth-attempt", got)
	}
}

func TestConsumerCoreEscalationNamesActualItemID(t *testing.T) {
	ep := watch.EligibleTriageEpisode{AlertID: "alrt-9", RuleID: "drain-item-fifth-attempt", SubjectKey: "item-request-bbbb", VariablesJSON: `{"item_id":"item-request-bbbb"}`}
	finding, action := consumerCoreEscalation(ep, true)
	if !strings.Contains(action, "tillr drain why item-request-bbbb") || strings.Contains(action, "drain why drain-item") {
		t.Fatalf("action must name the item: %q", action)
	}
	if !strings.Contains(finding, "item-request-bbbb") {
		t.Fatalf("finding must name the item: %q", finding)
	}
	ep.SubjectKey = "item-request-cccc"
	ep.VariablesJSON = ""
	if _, action := consumerCoreEscalation(ep, true); !strings.Contains(action, "tillr drain why item-request-cccc") {
		t.Fatalf("fallback subject key not used: %q", action)
	}
}
