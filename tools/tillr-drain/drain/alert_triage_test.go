package drain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/contextdag"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/statepartition"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

const triageTestEventKind = "watch-triage-test.fact"
const triageTestClearKind = "watch-triage-test.clear"

func init() {
	for _, kind := range []string{triageTestEventKind, triageTestClearKind} {
		_ = event.Register(kind, "test")
	}
}

var triageTestBaseNow = time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)

func triageTestRules() []watch.Rule {
	expr, err := watch.ParseExpression(`event.kind == "` + triageTestClearKind + `"`)
	if err != nil {
		panic(err)
	}
	return []watch.Rule{
		{
			ID:       "triage-test-rule",
			Scope:    "core",
			Enabled:  true,
			Severity: "warning",
			Reads:    watch.Reads{Events: []string{triageTestEventKind, triageTestClearKind}},
			When: watch.When{
				Pattern:   watch.PredicateMatch,
				GroupBy:   "subject",
				Threshold: 1,
				Window:    time.Hour,
				ClearWhen: expr,
			},
			Delivery: watch.Delivery{Receiver: "triage"},
		},
	}
}

func setupTriageLoop(t *testing.T, f refusalLoopFixture, steps Steps, rules []watch.Rule) *Loop {
	t.Helper()
	tillrModDir := filepath.Join(f.root, "tools", "tillr")
	if err := os.MkdirAll(tillrModDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tillrModDir, "go.mod"), []byte("module github.com/mschulkind-oss/tillr\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	l := f.loop(t, steps, &itemContentStager{})
	l.cfg.WatchRules = rules
	l.cfg.TriageTemplate = filepath.Join("..", "..", "tillr-run", "backends", "brief-template-triage.md")
	adapter := fixtureAdapterPath(t)
	l.cfg.Policy = &Policy{
		Root:          f.root,
		Backends:      map[string]Backend{"fixture": {Adapter: adapter}, "pi-scout": {Adapter: adapter}},
		Seats:         map[string]string{item.SeatBuild: "fixture", item.SeatTriage: "pi-scout"},
		ReadOnlySeats: []string{item.SeatTriage},
		SeatPurposes:  map[string]string{item.SeatTriage: "triage alerts"},
		Escalate:      map[string][]string{item.SeatTriage: {}},
	}
	return l
}

func openWritableFixture(t *testing.T, path string) *store.Store {
	t.Helper()
	s, err := store.Open(context.Background(), path, true)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func emitTriageFactAndEvaluate(t *testing.T, f refusalLoopFixture, rules []watch.Rule, kind, subject string, now time.Time) {
	t.Helper()
	s := openWritableFixture(t, f.storePath)
	defer s.Close()
	eval := watch.Evaluator{Store: s, Rules: rules, Clock: func() time.Time { return now }}
	if _, err := eval.Evaluate(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		payload, err := json.Marshal(map[string]string{"subject": subject})
		if err != nil {
			return err
		}
		_, err = tx.Append(event.Event{
			Kind:       kind,
			At:         now,
			ObjectType: "test",
			Payload:    payload,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	res, err := eval.Evaluate(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	_ = res
}

type triageSteps struct {
	mu      sync.Mutex
	onRun   func(ctx context.Context, req run.Request) (run.Record, string, error)
	reqs    []run.Request
	started chan run.Request
}

func (s *triageSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	s.mu.Lock()
	s.reqs = append(s.reqs, req)
	s.mu.Unlock()
	if s.started != nil {
		select {
		case s.started <- req:
		default:
		}
	}
	if s.onRun != nil {
		return s.onRun(ctx, req)
	}
	code := 0
	return run.Record{RunID: req.RunID, LaneID: req.LaneID, Backend: req.Backend, State: run.StateExited, ExitCode: &code, EndCause: run.EndNormalExit}, "", nil
}

func (s *triageSteps) Gate(context.Context, Candidate) (GateOutcome, error) {
	return GateOutcome{}, nil
}
func (s *triageSteps) Land(context.Context, Candidate) (LandOutcome, error) {
	return LandOutcome{}, nil
}
func (s *triageSteps) Verdict(context.Context, Candidate, string) error { return nil }
func (s *triageSteps) ItemState(context.Context, string, string, string, ...item.WaitingOn) error {
	return nil
}
func (s *triageSteps) Sync(context.Context) (SyncOutcome, error) { return SyncOutcome{}, nil }

func TestAlertTriageConcurrencyCapWhileBuildLanesBusy(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-busy-1", "item-busy-2")
	rules := triageTestRules()
	now := triageTestBaseNow
	for _, subj := range []string{"s1", "s2", "s3", "s4"} {
		now = now.Add(time.Second)
		emitTriageFactAndEvaluate(t, f, rules, triageTestEventKind, subj, now)
	}
	{
		sc := openWritableFixture(t, f.storePath)
		var eps []watch.EligibleTriageEpisode
		_ = sc.ReadTx(context.Background(), func(rd *store.Reader) error {
			var err error
			eps, err = watch.ReadEligibleTriageEpisodes(rd, map[string]bool{"triage-test-rule": true})
			return err
		})
		sc.Close()
		if len(eps) != 4 {
			t.Fatalf("before Loop.Run: expected 4 eligible episodes, got %d", len(eps))
		}
	}

	// Mark all build lanes busy (leased) so build lanes are saturated.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		for _, laneID := range []string{"lane-1", "lane-2"} {
			if _, err := tx.Exec(`INSERT INTO lanes(lane_id, state, run_id, leased_until) VALUES(?,?,?,NULL)
				ON CONFLICT(lane_id) DO UPDATE SET state=excluded.state, run_id=excluded.run_id, leased_until=NULL`,
				laneID, run.LaneStateLeased, "busy-"+laneID); err != nil {
				return err
			}
		}
		return nil
	})

	s := openWritableFixture(t, f.storePath)
	defer s.Close()
	eval := watch.Evaluator{Store: s, Rules: rules, Clock: func() time.Time { return now }}

	var inFlight atomic.Int32
	var maxInFlight atomic.Int32
	var seenOrder []string
	var orderMu sync.Mutex
	releaseFirstTwo := make(chan struct{})
	firstTwoStarted := make(chan struct{}, 2)

	steps := &triageSteps{
		onRun: func(ctx context.Context, req run.Request) (run.Record, string, error) {
			cur := inFlight.Add(1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			orderMu.Lock()
			seenOrder = append(seenOrder, req.ItemID+":"+req.LaneID)
			idx := len(seenOrder)
			orderMu.Unlock()

			if idx <= 2 {
				firstTwoStarted <- struct{}{}
				select {
				case <-releaseFirstTwo:
				case <-ctx.Done():
				}
			}
			if err := eval.RecordTriage(ctx, req.ItemID, watch.RecordTriageOptions{
				RunID:       req.RunID,
				Outcome:     "filed",
				OutcomeKind: "fix-fault",
				ItemID:      "item-busy-1",
				Finding:     "root cause found",
			}); err != nil {
				t.Errorf("RecordTriage(%s): %v", req.ItemID, err)
			}
			inFlight.Add(-1)
			code := 0
			return run.Record{RunID: req.RunID, LaneID: req.LaneID, Backend: req.Backend, State: run.StateExited, ExitCode: &code, EndCause: run.EndNormalExit}, "", nil
		},
	}

	l := setupTriageLoop(t, f, steps, rules)
	var logBuf strings.Builder
	l.cfg.Report = &logBuf
	l.cfg.ExitWhenDrained = true
	l.cfg.MaxConcurrentTriage = 2

	done := make(chan LoopResult, 1)
	go func() {
		res, err := l.Run(context.Background())
		if err != nil {
			t.Errorf("Loop.Run: %v", err)
		}
		done <- res
	}()

	<-firstTwoStarted
	<-firstTwoStarted
	// Give a brief moment to verify no 3rd run starts while 2 are in flight.
	time.Sleep(50 * time.Millisecond)
	if got := inFlight.Load(); got != 2 {
		t.Fatalf("expected 2 in-flight triage runs, got %d", got)
	}
	close(releaseFirstTwo)

	res := <-done
	if maxInFlight.Load() != 2 {
		t.Fatalf("expected max concurrency 2, got %d", maxInFlight.Load())
	}
	if len(seenOrder) != 4 {
		t.Fatalf("expected 4 triage runs total, got %d (%v); loop stop=%s detail=%s\nlog:\n%s", len(seenOrder), seenOrder, res.Stop, res.Detail, logBuf.String())
	}
	for _, entry := range seenOrder {
		if !strings.HasSuffix(entry, ":triage-1") && !strings.HasSuffix(entry, ":triage-2") {
			t.Fatalf("expected dedicated triage-1/triage-2 slot, got %q", entry)
		}
	}
}

func TestAlertTriageNoDispatchWhenNoneAndNoRepeatOnSettled(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-1", "item-2")
	rules := triageTestRules()
	var runs atomic.Int32
	s := openWritableFixture(t, f.storePath)
	defer s.Close()
	eval := watch.Evaluator{Store: s, Rules: rules, Clock: func() time.Time { return triageTestBaseNow }}

	steps := &triageSteps{
		onRun: func(ctx context.Context, req run.Request) (run.Record, string, error) {
			n := runs.Add(1)
			linkItem := "item-1"
			if n > 1 {
				linkItem = "item-2"
			}
			if err := eval.RecordTriage(ctx, req.ItemID, watch.RecordTriageOptions{
				RunID:       req.RunID,
				Outcome:     "linked",
				OutcomeKind: "fix-fault",
				ItemID:      linkItem,
				Finding:     "matches " + linkItem,
			}); err != nil {
				t.Errorf("RecordTriage: %v", err)
			}
			code := 0
			return run.Record{RunID: req.RunID, LaneID: req.LaneID, Backend: req.Backend, State: run.StateExited, ExitCode: &code, EndCause: run.EndNormalExit}, "", nil
		},
	}

	l := setupTriageLoop(t, f, steps, rules)
	// Zero triage alerts -> zero runs.
	l.dispatchAlertTriage(context.Background())
	l.triageWG.Wait()
	if runs.Load() != 0 {
		t.Fatalf("expected 0 runs when no triage alerts exist, got %d", runs.Load())
	}

	// Open 1 episode -> dispatches once and settles.
	emitTriageFactAndEvaluate(t, f, rules, triageTestEventKind, "s1", triageTestBaseNow.Add(time.Second))
	l.dispatchAlertTriage(context.Background())
	l.triageWG.Wait()
	if runs.Load() != 1 {
		t.Fatalf("expected 1 run, got %d", runs.Load())
	}

	// Repeated dispatch passes do not re-dispatch settled episode.
	l.dispatchAlertTriage(context.Background())
	l.triageWG.Wait()
	if runs.Load() != 1 {
		t.Fatalf("expected still 1 run after settled episode, got %d", runs.Load())
	}

	// Newer fact while item-1 is still open does not re-dispatch SeatTriage (already investigated/linked).
	emitTriageFactAndEvaluate(t, f, rules, triageTestEventKind, "s1", triageTestBaseNow.Add(2*time.Minute))
	l.dispatchAlertTriage(context.Background())
	l.triageWG.Wait()
	if runs.Load() != 1 {
		t.Fatalf("expected still 1 run while linked item-1 is open, got %d", runs.Load())
	}

	// Mark item-1 landed and episode settled, then emit a newer fact -> post-landing recurrence reopens and re-dispatches once.
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id='item-1'`); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE alert_episodes SET state='resolved', settlement_state='settled', settled_seq=last_observed_seq WHERE subject_key='s1'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	emitTriageFactAndEvaluate(t, f, rules, triageTestEventKind, "s1", triageTestBaseNow.Add(3*time.Minute))
	l.cfg.Now = func() time.Time { return triageTestBaseNow.Add(DefaultTriageCooldown + 4*time.Minute) }
	l.dispatchAlertTriage(context.Background())
	l.triageWG.Wait()
	if runs.Load() != 2 {
		t.Fatalf("expected 2 runs after post-landing reopen, got %d", runs.Load())
	}
}

func TestAlertTriageAutoResolvedUninvestigated(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-auto")
	rules := triageTestRules()
	emitTriageFactAndEvaluate(t, f, rules, triageTestEventKind, "s-auto", triageTestBaseNow.Add(time.Second))
	emitTriageFactAndEvaluate(t, f, rules, triageTestClearKind, "s-auto", triageTestBaseNow.Add(2*time.Second))

	s := openWritableFixture(t, f.storePath)
	defer s.Close()
	eval := watch.Evaluator{Store: s, Rules: rules, Clock: func() time.Time { return triageTestBaseNow }}

	var triaged bool
	steps := &triageSteps{
		onRun: func(ctx context.Context, req run.Request) (run.Record, string, error) {
			triaged = true
			if err := eval.RecordTriage(ctx, req.ItemID, watch.RecordTriageOptions{
				RunID:       req.RunID,
				Outcome:     "filed",
				OutcomeKind: "fix-rule",
				ItemID:      "item-auto",
				Finding:     "auto-resolved transient spike",
			}); err != nil {
				t.Errorf("RecordTriage: %v", err)
			}
			code := 0
			return run.Record{RunID: req.RunID, LaneID: req.LaneID, Backend: req.Backend, State: run.StateExited, ExitCode: &code, EndCause: run.EndNormalExit}, "", nil
		},
	}

	l := setupTriageLoop(t, f, steps, rules)
	l.dispatchAlertTriage(context.Background())
	l.triageWG.Wait()
	if !triaged {
		t.Fatal("expected auto-resolved uninvestigated episode to be triaged")
	}

	var state, settlement, triageState string
	if err := s.ReadTx(context.Background(), func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT state, settlement_state, triage_state FROM alert_episodes WHERE subject_key='s-auto'`).
			Scan(&state, &settlement, &triageState)
	}); err != nil {
		t.Fatal(err)
	}
	if state != "resolved" || settlement != "investigated" || triageState != "settled" {
		t.Fatalf("expected resolved/investigated/settled, got %s/%s/%s", state, settlement, triageState)
	}
}

func TestAlertTriageFailureEscalatesImmediatelyWithNoRetry(t *testing.T) {
	rules := triageTestRules()

	t.Run("non-zero exit", func(t *testing.T) {
		f := newRefusalLoopFixture(t, "item-1")
		emitTriageFactAndEvaluate(t, f, rules, triageTestEventKind, "s-nonzero", triageTestBaseNow.Add(time.Second))
		var runs atomic.Int32
		steps := &triageSteps{
			onRun: func(_ context.Context, req run.Request) (run.Record, string, error) {
				runs.Add(1)
				code := 2
				return run.Record{RunID: req.RunID, LaneID: req.LaneID, Backend: req.Backend, State: run.StateExited, ExitCode: &code, EndCause: run.EndNormalExit}, "", nil
			},
		}
		l := setupTriageLoop(t, f, steps, rules)
		l.dispatchAlertTriage(context.Background())
		l.triageWG.Wait()
		// Second pass must not retry.
		l.dispatchAlertTriage(context.Background())
		l.triageWG.Wait()
		if runs.Load() != 1 {
			t.Fatalf("expected 1 run (no retry), got %d", runs.Load())
		}
		assertTriageFailedEscalation(t, f, rules, "s-nonzero")
	})

	t.Run("run error", func(t *testing.T) {
		f := newRefusalLoopFixture(t, "item-1")
		emitTriageFactAndEvaluate(t, f, rules, triageTestEventKind, "s-err", triageTestBaseNow.Add(time.Second))
		steps := &triageSteps{
			onRun: func(_ context.Context, req run.Request) (run.Record, string, error) {
				return run.Record{}, "", errors.New("adapter crashed")
			},
		}
		l := setupTriageLoop(t, f, steps, rules)
		l.dispatchAlertTriage(context.Background())
		l.triageWG.Wait()
		assertTriageFailedEscalation(t, f, rules, "s-err")
	})

	t.Run("exit 0 without record-triage", func(t *testing.T) {
		f := newRefusalLoopFixture(t, "item-1")
		emitTriageFactAndEvaluate(t, f, rules, triageTestEventKind, "s-unrecorded", triageTestBaseNow.Add(time.Second))
		steps := &triageSteps{}
		l := setupTriageLoop(t, f, steps, rules)
		l.dispatchAlertTriage(context.Background())
		l.triageWG.Wait()
		assertTriageFailedEscalation(t, f, rules, "s-unrecorded")
	})

	t.Run("closed quota-shut backend", func(t *testing.T) {
		f := newRefusalLoopFixture(t, "item-1")
		emitTriageFactAndEvaluate(t, f, rules, triageTestEventKind, "s-shut", triageTestBaseNow.Add(time.Second))
		// Mark pi-scout quota-shut in backend_windows.
		fixtureWrite(t, f, func(tx *store.Tx) error {
			until := triageTestBaseNow.Add(time.Hour).UnixMilli()
			_, err := tx.Exec(`INSERT INTO backend_windows(backend, kind, fraction, status, reset_at, run_id) VALUES ('pi-scout', 'window', 1.0, 'shut', ?, 'run-shut')
				ON CONFLICT(backend) DO UPDATE SET status=excluded.status, reset_at=excluded.reset_at`, until)
			return err
		})
		var runs atomic.Int32
		steps := &triageSteps{
			onRun: func(_ context.Context, req run.Request) (run.Record, string, error) {
				runs.Add(1)
				return run.Record{}, "", nil
			},
		}
		l := setupTriageLoop(t, f, steps, rules)
		l.dispatchAlertTriage(context.Background())
		l.triageWG.Wait()
		if runs.Load() != 0 {
			t.Fatalf("expected 0 runs when backend is closed, got %d", runs.Load())
		}
		assertTriageFailedEscalation(t, f, rules, "s-shut")
	})
}

func assertTriageFailedEscalation(t *testing.T, f refusalLoopFixture, rules []watch.Rule, subject string) {
	t.Helper()
	s := openWritableFixture(t, f.storePath)
	defer s.Close()
	var tState, tOutcome, active string
	if err := s.ReadTx(context.Background(), func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT triage_state, triage_outcome, COALESCE(active_triage_run_id, '') FROM alert_episodes WHERE subject_key=?`, subject).
			Scan(&tState, &tOutcome, &active)
	}); err != nil {
		t.Fatal(err)
	}
	if tState != "escalated" || tOutcome != "triage-failed" || active != "" {
		t.Fatalf("expected escalated/triage-failed/empty, got %s/%s/%q", tState, tOutcome, active)
	}
	eval := watch.Evaluator{Store: s, Rules: rules, Clock: func() time.Time { return triageTestBaseNow }}
	notices, err := eval.Pending(context.Background(), "operator-session")
	if err != nil {
		t.Fatal(err)
	}
	if len(notices) == 0 || notices[0].Bundle.Triage == nil || notices[0].Bundle.Triage.Outcome != "triage-failed" {
		t.Fatalf("expected operator-session notice with triage-failed header, got %+v", notices)
	}
}

func TestAlertTriageStaleClaimRecovery(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-1")
	rules := triageTestRules()
	emitTriageFactAndEvaluate(t, f, rules, triageTestEventKind, "s-stale", triageTestBaseNow.Add(time.Second))

	s := openWritableFixture(t, f.storePath)
	defer s.Close()
	var alertID string
	if err := s.ReadTx(context.Background(), func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT alert_id FROM alert_episodes WHERE subject_key='s-stale'`).Scan(&alertID)
	}); err != nil {
		t.Fatal(err)
	}
	eval := watch.Evaluator{Store: s, Rules: rules, Clock: func() time.Time { return triageTestBaseNow }}
	if err := eval.ClaimTriage(context.Background(), alertID, "run-dead-triage"); err != nil {
		t.Fatal(err)
	}

	l := setupTriageLoop(t, f, &triageSteps{}, rules)
	var logBuf strings.Builder
	l.cfg.Report = &logBuf
	l.recoverStaleTriageClaims(context.Background())

	var tState, tOutcome, trk, settle, settledBy, outcome, linkKind, active string
	var links int
	if err := s.ReadTx(context.Background(), func(rd *store.Reader) error {
		if err := rd.QueryRow(`SELECT triage_state, triage_outcome, COALESCE(tracking_item_id, ''), settlement_state, COALESCE(settled_by, ''), COALESCE(outcome, ''), COALESCE(item_link_kind, ''), COALESCE(active_triage_run_id, '') FROM alert_episodes WHERE alert_id=?`, alertID).
			Scan(&tState, &tOutcome, &trk, &settle, &settledBy, &outcome, &linkKind, &active); err != nil {
			return err
		}
		return rd.QueryRow(`SELECT COUNT(*) FROM alert_item_links WHERE alert_id=?`, alertID).Scan(&links)
	}); err != nil {
		t.Fatal(err)
	}
	if tState != "escalated" || tOutcome != "triage-failed" || active != "" {
		t.Fatalf("expected escalated/triage-failed/empty, got %s/%s/%q\nlog:\n%s", tState, tOutcome, active, logBuf.String())
	}
	// The triage-defect meta-item is diagnostic only: the alert stays unsettled.
	if settle == "settled" || settledBy != "" || outcome != "" || trk != "" || linkKind != "" || links != 0 {
		t.Fatalf("triage-failed settled or linked the alert: settlement=%s settled_by=%q outcome=%q tracking=%q link_kind=%q links=%d",
			settle, settledBy, outcome, trk, linkKind, links)
	}
}

func TestAlertTriageRepeatFloodEscalation(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-flood")
	rules := triageTestRules()
	emitTriageFactAndEvaluate(t, f, rules, triageTestEventKind, "s-flood", triageTestBaseNow.Add(time.Second))

	s := openWritableFixture(t, f.storePath)
	defer s.Close()
	var alertID string
	if err := s.ReadTx(context.Background(), func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT alert_id FROM alert_episodes WHERE subject_key='s-flood'`).Scan(&alertID)
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE alert_episodes SET reopen_count_for_item = 3, tracking_item_id = 'item-flood' WHERE alert_id = ?`, alertID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	eval := watch.Evaluator{Store: s, Rules: rules, Clock: func() time.Time { return triageTestBaseNow }}
	steps := &triageSteps{
		onRun: func(ctx context.Context, req run.Request) (run.Record, string, error) {
			if err := eval.RecordTriage(ctx, req.ItemID, watch.RecordTriageOptions{
				RunID:       req.RunID,
				Outcome:     "linked",
				OutcomeKind: "fix-fault",
				ItemID:      "item-flood",
				Finding:     "same underlying fault",
			}); err != nil {
				t.Errorf("RecordTriage: %v", err)
			}
			code := 0
			return run.Record{RunID: req.RunID, LaneID: req.LaneID, Backend: req.Backend, State: run.StateExited, ExitCode: &code, EndCause: run.EndNormalExit}, "", nil
		},
	}

	l := setupTriageLoop(t, f, steps, rules)
	l.dispatchAlertTriage(context.Background())
	l.triageWG.Wait()

	var tState, tOutcome, escTo, actionNeeded string
	if err := s.ReadTx(context.Background(), func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT triage_state, triage_outcome, COALESCE(escalated_to, ''), COALESCE(triage_action_needed, '') FROM alert_episodes WHERE alert_id=?`, alertID).
			Scan(&tState, &tOutcome, &escTo, &actionNeeded)
	}); err != nil {
		t.Fatal(err)
	}
	if tState != "escalated" || tOutcome != "escalated" || escTo != "operator-session" {
		t.Fatalf("expected escalated/escalated/operator-session, got %s/%s/%s", tState, tOutcome, escTo)
	}
	if !strings.Contains(actionNeeded, "tillr watch silence "+alertID) ||
		!strings.Contains(actionNeeded, "--store "+f.storePath) ||
		!strings.Contains(actionNeeded, "--by operator-session") ||
		!strings.Contains(actionNeeded, "--item item-flood") ||
		!strings.Contains(actionNeeded, "--reason ") ||
		!strings.Contains(actionNeeded, "--until-change") ||
		strings.Contains(actionNeeded, "--rule ") ||
		strings.Contains(actionNeeded, "--subject ") {
		t.Fatalf("expected valid tillr watch silence command in action_needed, got %q", actionNeeded)
	}
}

func TestExpansionBriefAlertTriageIncludesEvidenceBundleContext(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-1")
	rules := triageTestRules()
	emitTriageFactAndEvaluate(t, f, rules, triageTestEventKind, "s-evidence", triageTestBaseNow.Add(time.Second))
	l := setupTriageLoop(t, f, &triageSteps{}, rules)
	l.cfg.ContextDAG = true
	s := openWritableFixture(t, f.storePath)
	defer s.Close()
	var ep watch.EligibleTriageEpisode
	if err := s.ReadTx(context.Background(), func(rd *store.Reader) error {
		eps, err := watch.ReadEligibleTriageEpisodes(rd, map[string]bool{"triage-test-rule": true})
		if err == nil && len(eps) == 1 {
			ep = eps[0]
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	const topicMarker = "cached triage topic digest marker"
	baseSHA := runGit(t, f.root, "rev-parse", "HEAD")
	ep.VariablesJSON = `{"path":"docs/design/triage-context.md"}`
	seedSeatTopicDigest(t, f.root, baseSHA, topicMarker, contextdag.RouteInput{Body: ep.VariablesJSON})
	if err := l.stageTriageBrief(context.Background(), s, ep, "triage-ev", "run-ev-1", "pi-scout", 30000, l.cfg.Policy); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(f.laneRoot, "triage-ev", "brief.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"## Alert Evidence Bundle", "### Episode", ep.AlertID, "Recent events", "ops:open-defects", "repo:build-contract", "without broad store or log archaeology", "tillr-drain context query <node_id> [--param k=v]", "use only", topicMarker} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("triage brief missing %q", want)
		}
	}
	if strings.Contains(string(raw), "Inspect supporting evidence") || !strings.Contains(string(raw), "Start from the Alert Evidence Bundle") {
		t.Error("triage brief must start from the Alert Evidence Bundle, not from store/log CLI probing")
	}
}

func TestAlertTriageBriefRendersAndPassesPreflight(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-1")
	rules := triageTestRules()
	emitTriageFactAndEvaluate(t, f, rules, triageTestEventKind, "s-brief", triageTestBaseNow.Add(time.Second))

	l := setupTriageLoop(t, f, &triageSteps{}, rules)
	s := openWritableFixture(t, f.storePath)
	defer s.Close()
	var ep watch.EligibleTriageEpisode
	if err := s.ReadTx(context.Background(), func(rd *store.Reader) error {
		eps, err := watch.ReadEligibleTriageEpisodes(rd, map[string]bool{"triage-test-rule": true})
		if err != nil {
			return err
		}
		if len(eps) != 1 {
			return fmt.Errorf("expected 1 eligible episode, got %d", len(eps))
		}
		ep = eps[0]
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := l.stageTriageBrief(context.Background(), s, ep, "triage-1", "run-brief-1", "pi-scout", 30000, l.cfg.Policy); err != nil {
		t.Fatalf("stageTriageBrief: %v", err)
	}
	briefPath := filepath.Join(f.laneRoot, "triage-1", "brief.md")
	raw, err := os.ReadFile(briefPath)
	if err != nil {
		t.Fatal(err)
	}
	if matched := regexp.MustCompile(`\{\{[A-Z0-9_]+\}\}`).FindString(string(raw)); matched != "" {
		t.Fatalf("rendered triage brief still contains unfilled placeholder %s:\n%s", matched, string(raw))
	}

	preflightPath, err := filepath.Abs(filepath.Join("..", "..", "tillr-run", "backends", "preflight.sh"))
	if err != nil {
		t.Fatal(err)
	}
	for _, capPath := range []string{
		filepath.Join(filepath.Dir(briefPath), endingCapabilityFile),
		filepath.Join(RunDir(f.root, "run-brief-1"), endingCapabilityFile),
	} {
		got, err := os.ReadFile(capPath)
		if err != nil {
			t.Fatalf("read %s: %v", capPath, err)
		}
		if string(got) != "footer\n" {
			t.Fatalf("%s = %q, want %q", capPath, string(got), "footer\n")
		}
	}
	script := fmt.Sprintf(". %q && PROG=triage-test && preflight_brief %q", preflightPath, briefPath)
	cmd := exec.Command("sh", "-c", script)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("preflight.sh failed on rendered triage brief: %v\n%s", err, string(out))
	}
}

func TestStageTriageBriefResolvesRelativeStoreAndRoot(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-1")
	rules := triageTestRules()
	emitTriageFactAndEvaluate(t, f, rules, triageTestEventKind, "s-rel-brief", triageTestBaseNow.Add(time.Second))

	l := setupTriageLoop(t, f, &triageSteps{}, rules)
	s := openWritableFixture(t, f.storePath)
	defer s.Close()
	var ep watch.EligibleTriageEpisode
	if err := s.ReadTx(context.Background(), func(rd *store.Reader) error {
		eps, err := watch.ReadEligibleTriageEpisodes(rd, map[string]bool{"triage-test-rule": true})
		if err != nil {
			return err
		}
		if len(eps) != 1 {
			return fmt.Errorf("expected 1 eligible episode, got %d", len(eps))
		}
		ep = eps[0]
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	absTemplate, err := filepath.Abs(l.cfg.TriageTemplate)
	if err != nil {
		t.Fatal(err)
	}
	l.cfg.TriageTemplate = absTemplate
	t.Chdir(f.root)
	l.cfg.Root = "."
	l.cfg.Store = filepath.Join(".tillr", "state.db")

	if err := l.stageTriageBrief(context.Background(), s, ep, "triage-rel", "run-rel-brief-1", "pi-scout", 30000, l.cfg.Policy); err != nil {
		t.Fatalf("stageTriageBrief: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(f.laneRoot, "triage-rel", "brief.md"))
	if err != nil {
		t.Fatal(err)
	}
	absRoot, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	wantStore := "- **Store:** " + filepath.Join(absRoot, ".tillr", "state.db")
	wantRepo := "- **Repository:** " + absRoot
	if !strings.Contains(string(raw), wantStore) {
		t.Fatalf("triage brief missing absolute store line %q:\n%s", wantStore, string(raw))
	}
	if !strings.Contains(string(raw), wantRepo) {
		t.Fatalf("triage brief missing absolute repo line %q:\n%s", wantRepo, string(raw))
	}
}

// The loop holds the triage receiver lease exactly while it can dispatch a
// triage run, so a watcher can tell a triage-routed alert with a taker from one
// with none.
func TestTriageReceiverLeaseFollowsPolicy(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-1")
	l := setupTriageLoop(t, f, &triageSteps{}, triageTestRules())
	held := func() bool { return watch.TriageReceiverAccepting(f.storePath) }

	if held() {
		t.Fatal("lease held before the loop synced it")
	}
	l.syncTriageReceiver()
	if !held() {
		t.Fatal("lease not held with a runnable triage seat")
	}
	l.syncTriageReceiver()
	if !held() {
		t.Fatal("a second sync dropped the lease")
	}

	full := l.cfg.Policy
	noSeat := *full
	noSeat.Seats = map[string]string{item.SeatBuild: "fixture"}
	l.cfg.Policy = &noSeat
	l.syncTriageReceiver()
	if held() {
		t.Fatal("lease still held after the policy dropped the triage seat")
	}

	l.cfg.Policy = full
	l.syncTriageReceiver()
	if !held() {
		t.Fatal("lease not re-acquired when the seat returned")
	}
	l.releaseTriageReceiver()
	if held() {
		t.Fatal("lease held after shutdown release")
	}
}

func TestRouteResolvedAlertsFilesOneItemWithoutATriageSeat(t *testing.T) {
	f := newRefusalLoopFixture(t)
	l := f.loop(t, &triageSteps{}, &itemContentStager{})
	l.cfg.WatchRules = []watch.Rule{{ID: "some-rule"}}
	l.cfg.Now = func() time.Time { return triageTestBaseNow }
	s := openWritableFixture(t, f.storePath)
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO alert_episodes(alert_id, rule_id, subject_key, episode_num, state, severity, condition_fingerprint, opened_seq, opened_at, last_observed_seq, last_observed_at, bundle_json, settlement_state)
			VALUES ('alrt-dead', 'some-rule', 'global', 1, 'resolved', 'warning', 'fp', 1, 1, 1, 1, '{}', 'uninvestigated')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()

	l.routeResolvedAlerts(context.Background())
	l.routeResolvedAlerts(context.Background())

	rs := openWritableFixture(t, f.storePath)
	defer rs.Close()
	var linked int
	if err := rs.ReadTx(context.Background(), func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT COUNT(*) FROM alert_item_links WHERE alert_id='alrt-dead' AND relation='filed'`).Scan(&linked)
	}); err != nil {
		t.Fatal(err)
	}
	if linked != 1 {
		t.Fatalf("filed links for alrt-dead = %d, want 1", linked)
	}
}

func TestAlertTriageSettledNotHijackedOnTeardownFailure(t *testing.T) {
	rules := triageTestRules()

	cases := []struct {
		name  string
		onEnd func(req run.Request) (run.Record, error)
	}{
		{
			name: "non-zero exit after settled",
			onEnd: func(req run.Request) (run.Record, error) {
				code := 1
				return run.Record{RunID: req.RunID, LaneID: req.LaneID, Backend: req.Backend, State: run.StateExited, ExitCode: &code, EndCause: run.EndNormalExit}, nil
			},
		},
		{
			name: "timeout after settled",
			onEnd: func(req run.Request) (run.Record, error) {
				return run.Record{RunID: req.RunID, LaneID: req.LaneID, Backend: req.Backend, State: run.StateTimedOut, EndCause: run.EndTimeLimit}, nil
			},
		},
		{
			name: "run error after settled",
			onEnd: func(req run.Request) (run.Record, error) {
				return run.Record{}, errors.New("teardown transport error")
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newRefusalLoopFixture(t, "item-1")
			subject := "s-settled-" + strings.ReplaceAll(tc.name, " ", "-")
			emitTriageFactAndEvaluate(t, f, rules, triageTestEventKind, subject, triageTestBaseNow.Add(time.Second))

			s := openWritableFixture(t, f.storePath)
			defer s.Close()
			eval := watch.Evaluator{Store: s, Rules: rules, Clock: func() time.Time { return triageTestBaseNow }}

			steps := &triageSteps{
				onRun: func(ctx context.Context, req run.Request) (run.Record, string, error) {
					if err := eval.RecordTriage(ctx, req.ItemID, watch.RecordTriageOptions{
						RunID:       req.RunID,
						Outcome:     "linked",
						OutcomeKind: "fix-fault",
						ItemID:      "item-1",
						Finding:     "already investigated and linked before teardown",
					}); err != nil {
						t.Errorf("RecordTriage: %v", err)
					}
					rec, err := tc.onEnd(req)
					return rec, "", err
				},
			}

			l := setupTriageLoop(t, f, steps, rules)
			l.dispatchAlertTriage(context.Background())
			l.triageWG.Wait()

			var tState, tOutcome, active string
			var defectCount int
			if err := s.ReadTx(context.Background(), func(rd *store.Reader) error {
				if err := rd.QueryRow(`SELECT triage_state, triage_outcome, COALESCE(active_triage_run_id, '') FROM alert_episodes WHERE subject_key=?`, subject).
					Scan(&tState, &tOutcome, &active); err != nil {
					return err
				}
				return rd.QueryRow(`SELECT COUNT(*) FROM items WHERE item_id != 'item-1'`).Scan(&defectCount)
			}); err != nil {
				t.Fatal(err)
			}
			if tState != "settled" || tOutcome != "linked" || active != "" {
				t.Fatalf("already-settled episode was hijacked: got triage_state=%q triage_outcome=%q active_run=%q, want settled/linked/empty", tState, tOutcome, active)
			}
			if defectCount != 0 {
				t.Fatalf("filed %d triage-run-failed defects for already-settled episode, want 0", defectCount)
			}
		})
	}
}

func TestAlertTriageMaxTurnsCap(t *testing.T) {
	if DefaultTriageMaxTurns != 15 {
		t.Fatalf("DefaultTriageMaxTurns = %d, want 15", DefaultTriageMaxTurns)
	}

	cases := []struct {
		name           string
		cfgMaxTurns    int
		policyMaxTurns int
		wantMaxTurns   int
	}{
		{name: "default cap when policy unbounded", cfgMaxTurns: 0, policyMaxTurns: 0, wantMaxTurns: 15},
		{name: "default cap clamps high policy budget", cfgMaxTurns: 0, policyMaxTurns: 60, wantMaxTurns: 15},
		{name: "configurable cap overrides default", cfgMaxTurns: 25, policyMaxTurns: 60, wantMaxTurns: 25},
		{name: "stricter policy cap preserved", cfgMaxTurns: 0, policyMaxTurns: 8, wantMaxTurns: 8},
	}

	rules := triageTestRules()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newRefusalLoopFixture(t, "item-1")
			emitTriageFactAndEvaluate(t, f, rules, triageTestEventKind, "s-"+strings.ReplaceAll(tc.name, " ", "-"), triageTestBaseNow.Add(time.Second))

			s := openWritableFixture(t, f.storePath)
			defer s.Close()
			eval := watch.Evaluator{Store: s, Rules: rules, Clock: func() time.Time { return triageTestBaseNow }}

			steps := &triageSteps{
				onRun: func(ctx context.Context, req run.Request) (run.Record, string, error) {
					_ = eval.RecordTriage(ctx, req.ItemID, watch.RecordTriageOptions{
						RunID:       req.RunID,
						Outcome:     "linked",
						OutcomeKind: "fix-fault",
						ItemID:      "item-1",
						Finding:     "bounded",
					})
					code := 0
					return run.Record{RunID: req.RunID, LaneID: req.LaneID, Backend: req.Backend, State: run.StateExited, ExitCode: &code, EndCause: run.EndNormalExit}, "", nil
				},
			}

			l := setupTriageLoop(t, f, steps, rules)
			l.cfg.TriageMaxTurns = tc.cfgMaxTurns
			b := l.cfg.Policy.Backends["pi-scout"]
			b.MaxTurns = tc.policyMaxTurns
			l.cfg.Policy.Backends["pi-scout"] = b

			l.dispatchAlertTriage(context.Background())
			l.triageWG.Wait()

			steps.mu.Lock()
			defer steps.mu.Unlock()
			if len(steps.reqs) != 1 {
				t.Fatalf("dispatched %d triage runs, want 1", len(steps.reqs))
			}
			if steps.reqs[0].MaxTurns != tc.wantMaxTurns {
				t.Fatalf("triage req.MaxTurns = %d, want %d", steps.reqs[0].MaxTurns, tc.wantMaxTurns)
			}
		})
	}

	t.Run("negative loop config rejected", func(t *testing.T) {
		f := newRefusalLoopFixture(t, "item-1")
		if _, err := NewLoop(LoopConfig{
			Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot,
			TriageMaxTurns: -1,
		}); err == nil {
			t.Fatal("expected error for negative TriageMaxTurns")
		}
		if _, err := NewLoop(LoopConfig{
			Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot,
			TriageCooldown: -time.Second,
		}); err == nil {
			t.Fatal("expected error for negative TriageCooldown")
		}
	})
}

func TestAlertTriageDebounceActiveRunningLane(t *testing.T) {
	rules := triageTestRules()

	t.Run("in-memory active item debounces until cleared", func(t *testing.T) {
		f := newRefusalLoopFixture(t, "item-active-1")
		emitTriageFactAndEvaluate(t, f, rules, triageTestEventKind, "item-active-1", triageTestBaseNow.Add(time.Second))

		s := openWritableFixture(t, f.storePath)
		defer s.Close()
		eval := watch.Evaluator{Store: s, Rules: rules, Clock: func() time.Time { return triageTestBaseNow }}

		var runs atomic.Int32
		steps := &triageSteps{
			onRun: func(ctx context.Context, req run.Request) (run.Record, string, error) {
				runs.Add(1)
				_ = eval.RecordTriage(ctx, req.ItemID, watch.RecordTriageOptions{
					RunID:       req.RunID,
					Outcome:     "linked",
					OutcomeKind: "fix-fault",
					ItemID:      "item-active-1",
					Finding:     "triaged after active lane cleared",
				})
				code := 0
				return run.Record{RunID: req.RunID, LaneID: req.LaneID, Backend: req.Backend, State: run.StateExited, ExitCode: &code, EndCause: run.EndNormalExit}, "", nil
			},
		}

		l := setupTriageLoop(t, f, steps, rules)
		l.activeItems = map[string]string{"item-active-1": "run-build-1"}

		l.dispatchAlertTriage(context.Background())
		l.triageWG.Wait()
		if runs.Load() != 0 {
			t.Fatalf("expected 0 triage runs while item has active in-memory lane, got %d", runs.Load())
		}

		delete(l.activeItems, "item-active-1")
		l.dispatchAlertTriage(context.Background())
		l.triageWG.Wait()
		if runs.Load() != 1 {
			t.Fatalf("expected 1 triage run after active lane cleared, got %d", runs.Load())
		}
	})

	t.Run("store leased lane debounces until released", func(t *testing.T) {
		f := newRefusalLoopFixture(t, "item-leased-1", "item-leased-2")
		emitTriageFactAndEvaluate(t, f, rules, triageTestEventKind, "item-leased-1", triageTestBaseNow.Add(time.Second))
		emitTriageFactAndEvaluate(t, f, rules, triageTestEventKind, "item-leased-2", triageTestBaseNow.Add(2*time.Second))

		// item-leased-1: item-worktree leased lane (lane_id == item_id).
		// item-leased-2: classic lane-1 leased by a run whose item_id is item-leased-2.
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`INSERT INTO lanes(lane_id, state, run_id, leased_until) VALUES('item-leased-1', ?, 'run-iw-1', NULL)
				ON CONFLICT(lane_id) DO UPDATE SET state=excluded.state, run_id=excluded.run_id, leased_until=NULL`, run.LaneStateLeased); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO lanes(lane_id, state, run_id, leased_until) VALUES('lane-1', ?, 'run-classic-2', NULL)
				ON CONFLICT(lane_id) DO UPDATE SET state=excluded.state, run_id=excluded.run_id, leased_until=NULL`, run.LaneStateLeased); err != nil {
				return err
			}
			_, err := tx.Exec(`INSERT INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at) VALUES('run-classic-2', 'item-leased-2', 'lane-1', 'fixture', 'running', ?, 0)`,
				triageTestBaseNow.UnixMilli())
			return err
		})

		s := openWritableFixture(t, f.storePath)
		defer s.Close()
		eval := watch.Evaluator{Store: s, Rules: rules, Clock: func() time.Time { return triageTestBaseNow }}

		var runs atomic.Int32
		steps := &triageSteps{
			onRun: func(ctx context.Context, req run.Request) (run.Record, string, error) {
				runs.Add(1)
				_ = eval.RecordTriage(ctx, req.ItemID, watch.RecordTriageOptions{
					RunID:       req.RunID,
					Outcome:     "linked",
					OutcomeKind: "fix-fault",
					ItemID:      "item-leased-1",
					Finding:     "triaged after lease release",
				})
				code := 0
				return run.Record{RunID: req.RunID, LaneID: req.LaneID, Backend: req.Backend, State: run.StateExited, ExitCode: &code, EndCause: run.EndNormalExit}, "", nil
			},
		}

		l := setupTriageLoop(t, f, steps, rules)
		l.cfg.Now = func() time.Time { return triageTestBaseNow.Add(5 * time.Second) }
		l.dispatchAlertTriage(context.Background())
		l.triageWG.Wait()
		if runs.Load() != 0 {
			t.Fatalf("expected 0 triage runs while items have leased lanes, got %d", runs.Load())
		}

		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE lanes SET state='idle', run_id=NULL WHERE lane_id IN ('item-leased-1', 'lane-1')`)
			return err
		})

		l.dispatchAlertTriage(context.Background())
		l.triageWG.Wait()
		if runs.Load() != 2 {
			t.Fatalf("expected 2 triage runs after lanes released, got %d", runs.Load())
		}
	})
}

func TestAlertTriageDebounceCooldownWindow(t *testing.T) {
	expr, err := watch.ParseExpression(`event.kind == "` + triageTestClearKind + `"`)
	if err != nil {
		t.Fatal(err)
	}
	secondKind := "watch-triage-test.fact2"
	_ = event.Register(secondKind, "test")
	rules := append(triageTestRules(), watch.Rule{
		ID:       "triage-test-rule-2",
		Scope:    "core",
		Enabled:  true,
		Severity: "warning",
		Reads:    watch.Reads{Events: []string{secondKind, triageTestClearKind}},
		When: watch.When{
			Pattern:   watch.PredicateMatch,
			GroupBy:   "subject",
			Threshold: 1,
			Window:    time.Hour,
			ClearWhen: expr,
		},
		Delivery: watch.Delivery{Receiver: "triage"},
	})

	t.Run("cross-rule item cooldown debounces until window expires", func(t *testing.T) {
		f := newRefusalLoopFixture(t, "item-cool-1")
		curNow := triageTestBaseNow.Add(time.Second)
		emitTriageFactAndEvaluate(t, f, rules, triageTestEventKind, "item-cool-1", curNow)

		s := openWritableFixture(t, f.storePath)
		defer s.Close()

		var runs atomic.Int32
		steps := &triageSteps{
			onRun: func(ctx context.Context, req run.Request) (run.Record, string, error) {
				runs.Add(1)
				eval := watch.Evaluator{Store: s, Rules: rules, Clock: func() time.Time { return curNow }}
				_ = eval.RecordTriage(ctx, req.ItemID, watch.RecordTriageOptions{
					RunID:       req.RunID,
					Outcome:     "linked",
					OutcomeKind: "fix-fault",
					ItemID:      "item-cool-1",
					Finding:     "triaged",
				})
				code := 0
				return run.Record{RunID: req.RunID, LaneID: req.LaneID, Backend: req.Backend, State: run.StateExited, ExitCode: &code, EndCause: run.EndNormalExit}, "", nil
			},
		}

		l := setupTriageLoop(t, f, steps, rules)
		l.cfg.TriageCooldown = 5 * time.Minute
		l.cfg.Now = func() time.Time { return curNow }

		// First alert for item-cool-1 dispatches.
		l.dispatchAlertTriage(context.Background())
		l.triageWG.Wait()
		if runs.Load() != 1 {
			t.Fatalf("expected 1 triage run for first alert, got %d", runs.Load())
		}

		// Second rule fires for the same item 2m later (inside 5m cooldown) -> debounced.
		curNow = curNow.Add(2 * time.Minute)
		emitTriageFactAndEvaluate(t, f, rules, secondKind, "item-cool-1", curNow)
		l.dispatchAlertTriage(context.Background())
		l.triageWG.Wait()
		if runs.Load() != 1 {
			t.Fatalf("expected second alert within cooldown to be debounced (still 1 run), got %d", runs.Load())
		}

		// Fresh Loop (simulating restart) still respects store triaged_at within cooldown.
		lRestart := setupTriageLoop(t, f, steps, rules)
		lRestart.cfg.TriageCooldown = 5 * time.Minute
		lRestart.cfg.Now = func() time.Time { return curNow }
		lRestart.dispatchAlertTriage(context.Background())
		lRestart.triageWG.Wait()
		if runs.Load() != 1 {
			t.Fatalf("expected restarted loop within cooldown to debounce via store triaged_at, got %d", runs.Load())
		}

		// Once clock advances past 5m cooldown, the pending second alert dispatches.
		curNow = curNow.Add(4 * time.Minute)
		lRestart.dispatchAlertTriage(context.Background())
		lRestart.triageWG.Wait()
		if runs.Load() != 2 {
			t.Fatalf("expected 2 triage runs after cooldown expired, got %d", runs.Load())
		}
	})

	t.Run("non-item global subject does not debounce unrelated rule", func(t *testing.T) {
		f := newRefusalLoopFixture(t, "item-1")
		curNow := triageTestBaseNow.Add(time.Second)
		emitTriageFactAndEvaluate(t, f, rules, triageTestEventKind, "global", curNow)
		emitTriageFactAndEvaluate(t, f, rules, secondKind, "global", curNow.Add(time.Second))

		s := openWritableFixture(t, f.storePath)
		defer s.Close()
		var runs atomic.Int32
		steps := &triageSteps{
			onRun: func(ctx context.Context, req run.Request) (run.Record, string, error) {
				runs.Add(1)
				eval := watch.Evaluator{Store: s, Rules: rules, Clock: func() time.Time { return curNow }}
				_ = eval.RecordTriage(ctx, req.ItemID, watch.RecordTriageOptions{
					RunID:       req.RunID,
					Outcome:     "filed",
					OutcomeKind: "fix-fault",
					ItemID:      "item-1",
					Finding:     "global alert",
				})
				code := 0
				return run.Record{RunID: req.RunID, LaneID: req.LaneID, Backend: req.Backend, State: run.StateExited, ExitCode: &code, EndCause: run.EndNormalExit}, "", nil
			},
		}

		l := setupTriageLoop(t, f, steps, rules)
		l.cfg.TriageCooldown = 5 * time.Minute
		l.cfg.Now = func() time.Time { return curNow }

		l.dispatchAlertTriage(context.Background())
		l.triageWG.Wait()
		if runs.Load() != 2 {
			t.Fatalf("expected 2 triage runs for distinct rules with non-item subject 'global', got %d", runs.Load())
		}
	})
}

// requireNoLeaseCollision fails when the partition snapshot reports a
// cross-item lease collision, the fault a second triage run on triage-1 causes.
func requireNoLeaseCollision(t *testing.T, part statepartition.Partition) {
	t.Helper()
	for _, flt := range part.Faults {
		if flt.Kind == statepartition.FaultCrossItemLeaseCollision {
			t.Fatalf("%s fault: %+v", statepartition.FaultCrossItemLeaseCollision, flt)
		}
	}
}

// dispatchTriageBesideBusyLane seeds a busy row through busy, dispatches one
// alert triage with maxTriage lanes, and returns the lanes the triage runs used.
// Each dispatched run is recorded as running in the store so the partition
// snapshot sees it, as the real run would be.
func dispatchTriageBesideBusyLane(t *testing.T, maxTriage int, busy func(*store.Tx) error) []string {
	t.Helper()
	rules := triageTestRules()
	f := newRefusalLoopFixture(t, "item-tri-1")
	emitTriageFactAndEvaluate(t, f, rules, triageTestEventKind, "item-tri-1", triageTestBaseNow.Add(time.Second))
	fixtureWrite(t, f, busy)

	s := openWritableFixture(t, f.storePath)
	defer s.Close()
	eval := watch.Evaluator{Store: s, Rules: rules, Clock: func() time.Time { return triageTestBaseNow }}

	var lanes []string
	var mu sync.Mutex
	steps := &triageSteps{
		onRun: func(ctx context.Context, req run.Request) (run.Record, string, error) {
			mu.Lock()
			lanes = append(lanes, req.LaneID)
			mu.Unlock()
			if err := fixtureWriteError(f, func(tx *store.Tx) error {
				_, err := tx.Exec(`INSERT INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at) VALUES(?, 'item-tri-1', ?, 'fixture', 'running', ?, 0)`,
					req.RunID, req.LaneID, triageTestBaseNow.UnixMilli())
				return err
			}); err != nil {
				return run.Record{}, "", err
			}
			_ = eval.RecordTriage(ctx, req.ItemID, watch.RecordTriageOptions{
				RunID:       req.RunID,
				Outcome:     "linked",
				OutcomeKind: "fix-fault",
				ItemID:      "item-tri-1",
				Finding:     "triaged beside a busy triage lane",
			})
			code := 0
			return run.Record{RunID: req.RunID, LaneID: req.LaneID, Backend: req.Backend, State: run.StateExited, ExitCode: &code, EndCause: run.EndNormalExit}, "", nil
		},
	}

	l := setupTriageLoop(t, f, steps, rules)
	l.cfg.MaxConcurrentTriage = maxTriage
	l.dispatchAlertTriage(context.Background())
	l.triageWG.Wait()

	fixtureRead(t, f, func(r *store.Reader) error {
		part, err := statepartition.PartitionSnapshot(r)
		if err != nil {
			return err
		}
		requireNoLeaseCollision(t, part)
		return nil
	})
	return lanes
}

// A triage run still holding triage-1 (recorded in the store, with no in-memory
// slot, as after a loop restart) must keep a second triage dispatch off
// triage-1: it takes a free lane, or waits when none is free. A lease row or a
// staged or stopping run on triage-1 blocks it the same way.
func TestAlertTriageNeverSharesStoreRunningTriageLane(t *testing.T) {
	runRow := func(runID, state string) func(*store.Tx) error {
		return func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at) VALUES(?, 'item-other', 'triage-1', 'fixture', ?, ?, 0)`,
				runID, state, triageTestBaseNow.UnixMilli())
			return err
		}
	}

	t.Run("second dispatch takes a free lane", func(t *testing.T) {
		lanes := dispatchTriageBesideBusyLane(t, 2, runRow("triage-live-prior", "running"))
		if len(lanes) != 1 || lanes[0] != "triage-2" {
			t.Fatalf("triage dispatch lanes = %v, want [triage-2] (triage-1 is running in the store)", lanes)
		}
	})

	t.Run("no free lane waits", func(t *testing.T) {
		lanes := dispatchTriageBesideBusyLane(t, 1, runRow("triage-live-only", "running"))
		if len(lanes) != 0 {
			t.Fatalf("triage dispatched onto a lane a live triage run holds: %v", lanes)
		}
	})

	for _, state := range []string{"staged", "stopping"} {
		t.Run("live "+state+" run takes the lane", func(t *testing.T) {
			lanes := dispatchTriageBesideBusyLane(t, 2, runRow("triage-live-"+state, state))
			if len(lanes) != 1 || lanes[0] != "triage-2" {
				t.Fatalf("triage dispatch lanes = %v, want [triage-2] (triage-1 has a %s run)", lanes, state)
			}
		})
	}

	t.Run("leased triage lane is taken", func(t *testing.T) {
		lanes := dispatchTriageBesideBusyLane(t, 2, func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO lanes(lane_id, state, retention_state, run_id, leased_until) VALUES('triage-1', 'leased', 'leased', NULL, NULL)`)
			return err
		})
		if len(lanes) != 1 || lanes[0] != "triage-2" {
			t.Fatalf("triage dispatch lanes = %v, want [triage-2] (triage-1 is leased)", lanes)
		}
	})
}

func TestAlertTriageStaleClaimReasonUsesRecordedState(t *testing.T) {
	cases := []struct {
		name       string
		runState   string
		leased     bool
		wantStale  bool
		wantReason string
	}{
		{name: "running and leased is not stale", runState: "running", leased: true},
		{name: "running without lease is stale", runState: "running", wantStale: true, wantReason: "has no live lane lease"},
		{name: "exited reports its real state", runState: "exited", wantStale: true, wantReason: "is terminal (exited)"},
		{name: "empty state reports no recorded state", runState: "", wantStale: true, wantReason: "has no recorded state"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newRefusalLoopFixture(t, "item-1")
			rules := triageTestRules()
			subject := "s-reason"
			emitTriageFactAndEvaluate(t, f, rules, triageTestEventKind, subject, triageTestBaseNow.Add(time.Second))

			s := openWritableFixture(t, f.storePath)
			defer s.Close()
			var alertID string
			if err := s.ReadTx(context.Background(), func(rd *store.Reader) error {
				return rd.QueryRow(`SELECT alert_id FROM alert_episodes WHERE subject_key=?`, subject).Scan(&alertID)
			}); err != nil {
				t.Fatal(err)
			}
			const runID = "run-reason-triage"
			if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
				if _, err := tx.Exec(`INSERT INTO runs (run_id, item_id, lane_id, backend, seat, state, started_at, finished_at)
					VALUES (?, 'item-1', 'triage-1', 'fixture', 'triage', ?, 1, 2)`, runID, tc.runState); err != nil {
					return err
				}
				if tc.leased {
					if _, err := tx.Exec(`INSERT INTO lanes(lane_id, state, run_id, leased_until) VALUES('triage-1', 'leased', ?, NULL)`, runID); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			eval := watch.Evaluator{Store: s, Rules: rules, Clock: func() time.Time { return triageTestBaseNow }}
			if err := eval.ClaimTriage(context.Background(), alertID, runID); err != nil {
				t.Fatal(err)
			}

			l := setupTriageLoop(t, f, &triageSteps{}, rules)
			l.recoverStaleTriageClaims(context.Background())

			var tState, finding, active string
			if err := s.ReadTx(context.Background(), func(rd *store.Reader) error {
				return rd.QueryRow(`SELECT triage_state, COALESCE(triage_finding, ''), COALESCE(active_triage_run_id, '') FROM alert_episodes WHERE alert_id=?`, alertID).
					Scan(&tState, &finding, &active)
			}); err != nil {
				t.Fatal(err)
			}
			if !tc.wantStale {
				if tState == "escalated" || active != runID {
					t.Fatalf("live claim was recovered: state=%s active=%q finding=%q", tState, active, finding)
				}
				return
			}
			if tState != "escalated" {
				t.Fatalf("expected stale claim to escalate, got state=%s finding=%q", tState, finding)
			}
			if !strings.Contains(finding, tc.wantReason) || strings.Contains(finding, "()") {
				t.Fatalf("finding = %q, want it to contain %q and not an empty state", finding, tc.wantReason)
			}
		})
	}
}

// TestRecordTriageFailureDefectCarriesStderrTail pins that a triage run which
// exits non-zero files its failure defect and records its finding with the run's
// end cause and stderr tail, not a bare exit code.
func TestRecordTriageFailureDefectCarriesStderrTail(t *testing.T) {
	rules := triageTestRules()
	const tail = "fatal: triage seat could not read its brief: no such file"

	f := newRefusalLoopFixture(t, "item-1")
	subject := "s-stderr-tail"
	emitTriageFactAndEvaluate(t, f, rules, triageTestEventKind, subject, triageTestBaseNow.Add(time.Second))

	s := openWritableFixture(t, f.storePath)
	defer s.Close()

	steps := &triageSteps{
		onRun: func(ctx context.Context, req run.Request) (run.Record, string, error) {
			code := 1
			return run.Record{RunID: req.RunID, LaneID: req.LaneID, Backend: req.Backend, State: run.StateExited, ExitCode: &code, EndCause: run.EndNormalExit, StderrTail: tail}, "", nil
		},
	}

	l := setupTriageLoop(t, f, steps, rules)
	l.dispatchAlertTriage(context.Background())
	l.triageWG.Wait()

	var finding, defectID string
	if err := s.ReadTx(context.Background(), func(rd *store.Reader) error {
		if err := rd.QueryRow(`SELECT COALESCE(triage_finding, '') FROM alert_episodes WHERE subject_key=?`, subject).Scan(&finding); err != nil {
			return err
		}
		return rd.QueryRow(`SELECT item_id FROM items WHERE item_id != 'item-1' ORDER BY item_id LIMIT 1`).Scan(&defectID)
	}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(finding, tail) || !strings.Contains(finding, "end cause: "+run.EndNormalExit) {
		t.Fatalf("recorded finding = %q, want the stderr tail and end cause", finding)
	}

	var words []byte
	if err := s.ReadTx(context.Background(), func(rd *store.Reader) error {
		var err error
		words, err = item.RequestWords(rd, defectID)
		return err
	}); err != nil {
		t.Fatalf("reading defect words for %s: %v", defectID, err)
	}
	if !strings.Contains(string(words), tail) || !strings.Contains(string(words), "end cause: "+run.EndNormalExit) {
		t.Fatalf("defect words = %q, want the stderr tail and end cause", words)
	}
}

func TestTriageFailureDetailSurfacesLogTailWhenStderrEmpty(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "triage-run.log")
	if err := os.WriteFile(logPath, []byte("preflight: brief missing at /workspace/.tillr/items/triage-1/brief.md\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code := 2
	rec := run.Record{
		ExitCode:     &code,
		EndCause:     run.EndNormalExit,
		ArtifactRefs: []run.ArtifactRef{{Kind: "log", Ref: logPath}},
	}
	detail := triageFailureDetail(rec)
	if !strings.Contains(detail, "preflight: brief missing") {
		t.Fatalf("triageFailureDetail with empty stderr = %q, want log tail", detail)
	}
}

func TestConsumerRepoSkipsTriageRunFailedDefectForConsumerCoreRule(t *testing.T) {
	rules := triageTestRules()
	// Use a consumerCoreRulePathIDs rule ID (fast-gate-median-slow).
	rules[0].ID = "fast-gate-median-slow"
	f := newRefusalLoopFixture(t, "item-1")
	subject := "s-consumer-triage-fail"
	emitTriageFactAndEvaluate(t, f, rules, triageTestEventKind, subject, triageTestBaseNow.Add(time.Second))

	s := openWritableFixture(t, f.storePath)
	defer s.Close()

	steps := &triageSteps{
		onRun: func(ctx context.Context, req run.Request) (run.Record, string, error) {
			code := 2
			return run.Record{RunID: req.RunID, LaneID: req.LaneID, Backend: req.Backend, State: run.StateExited, ExitCode: &code, EndCause: run.EndNormalExit, StderrTail: "preflight failed"}, "", nil
		},
	}

	l := setupTriageLoop(t, f, steps, rules)
	if err := os.RemoveAll(filepath.Join(f.root, "tools")); err != nil {
		t.Fatal(err)
	}
	l.dispatchAlertTriage(context.Background())
	l.triageWG.Wait()

	var count int
	if err := s.ReadTx(context.Background(), func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT COUNT(*) FROM items WHERE item_id != 'item-1'`).Scan(&count)
	}); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("consumer repo auto-filed %d triage-run-failed defect item(s), want 0", count)
	}
}
