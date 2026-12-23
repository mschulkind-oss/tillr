package drain

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

// alertIDForSubject reads the alert ID of a subject's episode from the fixture store.
func alertIDForSubject(t *testing.T, s *store.Store, subject string) string {
	t.Helper()
	var alertID string
	if err := s.ReadTx(context.Background(), func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT alert_id FROM alert_episodes WHERE subject_key=?`, subject).Scan(&alertID)
	}); err != nil {
		t.Fatal(err)
	}
	return alertID
}

// TestAlertTriageStagingFailureClearsClaimAndUnregisters pins that a staging
// failure after ClaimTriage clears the durable claim, leaves no in-process
// registration behind, and leaves nothing for stale-claim recovery to reclaim.
func TestAlertTriageStagingFailureClearsClaimAndUnregisters(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-1")
	rules := triageTestRules()
	const subject = "s-stage-fail"
	emitTriageFactAndEvaluate(t, f, rules, triageTestEventKind, subject, triageTestBaseNow.Add(time.Second))

	var runs int
	steps := &triageSteps{onRun: func(context.Context, run.Request) (run.Record, string, error) {
		runs++
		return run.Record{}, "", nil
	}}
	l := setupTriageLoop(t, f, steps, rules)
	l.cfg.TriageTemplate = filepath.Join(t.TempDir(), "missing-template.md")
	var logBuf strings.Builder
	l.cfg.Report = &logBuf

	l.dispatchAlertTriage(context.Background())
	l.triageWG.Wait()

	if runs != 0 {
		t.Fatalf("expected no run after staging failure, got %d", runs)
	}
	if n := len(l.triageActive); n != 0 {
		t.Fatalf("staging failure left %d in-process registrations", n)
	}
	s := openWritableFixture(t, f.storePath)
	defer s.Close()
	assertTriageFailedEscalation(t, f, rules, subject)

	l.recoverStaleTriageClaims(context.Background())
	if strings.Contains(logBuf.String(), "stale claim") {
		t.Fatalf("recovery reported a stale claim after staging failure:\n%s", logBuf.String())
	}
}

// TestAlertTriageRecoverySkipsRegisteredClaimWithoutRunRow pins the race fix:
// a claim registered before ClaimTriage, with no runs row yet, is live and is
// not escalated by a recovery pass that runs inside the dispatch window.
func TestAlertTriageRecoverySkipsRegisteredClaimWithoutRunRow(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-1")
	rules := triageTestRules()
	const subject = "s-window"
	emitTriageFactAndEvaluate(t, f, rules, triageTestEventKind, subject, triageTestBaseNow.Add(time.Second))

	s := openWritableFixture(t, f.storePath)
	defer s.Close()
	alertID := alertIDForSubject(t, s, subject)
	const runID = "triage-window-run"
	eval := watch.Evaluator{Store: s, Rules: rules, Clock: func() time.Time { return triageTestBaseNow }}

	l := setupTriageLoop(t, f, &triageSteps{}, rules)
	l.registerActiveTriage(runID, "triage-slot-window")
	if err := eval.ClaimTriage(context.Background(), alertID, runID); err != nil {
		t.Fatal(err)
	}
	l.recoverStaleTriageClaims(context.Background())

	var tState, active string
	if err := s.ReadTx(context.Background(), func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT triage_state, COALESCE(active_triage_run_id, '') FROM alert_episodes WHERE alert_id=?`, alertID).
			Scan(&tState, &active)
	}); err != nil {
		t.Fatal(err)
	}
	if tState == "escalated" || active != runID {
		t.Fatalf("live registered claim was recovered: state=%s active=%q", tState, active)
	}
}

// TestRecordTriageFailureExpectedActiveRunIDCompareAndSwap pins the
// compare-and-swap: a failure naming a run that no longer holds the claim writes
// nothing, and a failure naming the holding run clears it.
func TestRecordTriageFailureExpectedActiveRunIDCompareAndSwap(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-1")
	rules := triageTestRules()
	const subject = "s-cas"
	emitTriageFactAndEvaluate(t, f, rules, triageTestEventKind, subject, triageTestBaseNow.Add(time.Second))

	s := openWritableFixture(t, f.storePath)
	defer s.Close()
	alertID := alertIDForSubject(t, s, subject)
	eval := watch.Evaluator{Store: s, Rules: rules, Clock: func() time.Time { return triageTestBaseNow }}
	ctx := context.Background()
	if err := eval.ClaimTriage(ctx, alertID, "run-holder"); err != nil {
		t.Fatal(err)
	}

	err := eval.RecordTriageFailure(ctx, alertID, watch.TriageFailureOptions{
		RunID: "run-stale", Finding: "stale", ActionNeeded: "look", ExpectedActiveRunID: "run-stale",
	})
	if !errors.Is(err, watch.ErrTriageClaimChanged) {
		t.Fatalf("mismatched expected run: got %v, want ErrTriageClaimChanged", err)
	}
	var tState, active string
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT triage_state, COALESCE(active_triage_run_id, '') FROM alert_episodes WHERE alert_id=?`, alertID).
			Scan(&tState, &active)
	}); err != nil {
		t.Fatal(err)
	}
	if tState == "escalated" || active != "run-holder" {
		t.Fatalf("mismatched CAS wrote the episode: state=%s active=%q", tState, active)
	}

	if err := eval.RecordTriageFailure(ctx, alertID, watch.TriageFailureOptions{
		RunID: "run-holder", Finding: "holder", ActionNeeded: "look", ExpectedActiveRunID: "run-holder",
	}); err != nil {
		t.Fatalf("matching CAS: %v", err)
	}
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT triage_state, COALESCE(active_triage_run_id, '') FROM alert_episodes WHERE alert_id=?`, alertID).
			Scan(&tState, &active)
	}); err != nil {
		t.Fatal(err)
	}
	if tState != "escalated" || active != "" {
		t.Fatalf("matching CAS did not clear claim: state=%s active=%q", tState, active)
	}
}
