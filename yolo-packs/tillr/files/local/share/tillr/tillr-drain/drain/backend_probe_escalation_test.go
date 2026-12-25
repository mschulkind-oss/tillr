package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/alarms"
	pol "github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

func loadBackendClosedShippedRule(t *testing.T) watch.Rule {
	t.Helper()
	rules, err := watch.LoadRules(filepath.Join("..", "..", "tillr-watch", "rules"))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rules {
		if r.ID == "drain-backend-closed" {
			return r
		}
	}
	t.Fatal("missing drain-backend-closed rule")
	return watch.Rule{}
}

func seedClosedBackendWithFailedProbe(
	t *testing.T,
	f refusalLoopFixture,
	rules []watch.Rule,
	backend, runID, itemID, route, cause, trigger, summary string,
	now time.Time,
) string {
	t.Helper()
	s := openWritableFixture(t, f.storePath)
	defer s.Close()

	evalNow := now
	eval := watch.Evaluator{Store: s, Rules: rules, Clock: func() time.Time { return evalNow }}
	if _, err := eval.EvaluateRules(context.Background()); err != nil {
		t.Fatal(err)
	}
	exit1 := 1
	finishPayload, _ := json.Marshal(map[string]any{
		"run_id":     runID,
		"item_id":    itemID,
		"backend":    backend,
		"state":      "exited",
		"end_cause":  "normal-exit",
		"exit_code":  exit1,
		"started_at": now.Add(-time.Minute).Format(time.RFC3339),
	})
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		if _, err := tx.Append(event.Event{Kind: run.FinishKind, ObjectType: "run", ObjectID: &runID, At: now, Payload: finishPayload}); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO items (item_id, title, kind, state, updated_at) VALUES (?, 'Held item', 'work', 'in-queue', ?)`, itemID, now.UnixMilli()); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO dispatches (item_id, lane_id, run_id, seat, action, reason, deferred_by, dispatched_at) VALUES (?, 'lane-1', ?, 'build', 'hold', 'backend-closed', ?, ?)`, itemID, runID, backend, now.UnixMilli()); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := RecordBackendOutcomes(context.Background(), f.storePath); err != nil {
		t.Fatal(err)
	}
	var seq int64
	_ = s.ReadTx(context.Background(), func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT MAX(seq) FROM events WHERE kind=?`, run.FinishKind).Scan(&seq)
	})
	probePayload, _ := json.Marshal(pol.BackendProbePayload{
		Success:           false,
		Actor:             pol.ProbeActorDrain,
		Trigger:           trigger,
		ClosingOutcomeSeq: seq,
		ClosingRunID:      runID,
		InputsDigest:      "digest-v1",
		Route:             route,
		ExitCode:          1,
		DurationMS:        250,
		Summary:           summary,
		EvidencePath:      filepath.Join(f.root, ".tillr", "loop", "backend-probe", backend+".log"),
	})
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{Kind: pol.BackendProbeKind, ObjectType: "run", ObjectID: &backend, At: now.Add(time.Second), Payload: probePayload})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	evalNow = now.Add(2 * time.Second)
	res, err := eval.EvaluateRules(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var alertID string
	_ = s.ReadTx(context.Background(), func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT alert_id FROM alert_episodes WHERE rule_id='drain-backend-closed' AND subject_key=? AND state='open'`, backend).Scan(&alertID)
	})
	if alertID == "" {
		t.Fatalf("expected open drain-backend-closed episode for %s (eval=%+v)", backend, res)
	}
	return alertID
}

func fullProbePolicy(root string, probeCmd []string) *Policy {
	return &Policy{
		Root: root,
		Backends: map[string]Backend{
			"pi":        {Adapter: "fixture", Probe: probeCmd},
			"pi-build":  {Adapter: "fixture", Probe: probeCmd},
			"pi-scout":  {Adapter: "fixture", Probe: probeCmd},
			"pi-tricky": {Adapter: "fixture", Probe: probeCmd},
		},
		Seats: map[string]string{
			item.SeatTriage: "pi-scout",
			"plan":          "pi",
			item.SeatBuild:  "pi-build",
			item.SeatReview: "pi",
			"verify":        "pi",
			"tricky":        "pi-tricky",
		},
		ReadOnlySeats: []string{item.SeatTriage},
		SeatPurposes:  map[string]string{item.SeatTriage: "triage alerts"},
		Escalate:      map[string][]string{item.SeatTriage: {}},
	}
}

func TestBackendProbeEscalationSecondarySelfRepair(t *testing.T) {
	f := newRefusalLoopFixture(t)
	rule := loadBackendClosedShippedRule(t)
	rules := []watch.Rule{rule}
	now := triageTestBaseNow

	alertID := seedClosedBackendWithFailedProbe(
		t, f, rules,
		"pi-tricky", "run-tricky-1", "item-tricky-work", "anthropic/sonnet",
		"adapter exited 1: unknown flag --bad", pol.ProbeTriggerClosingOutcome, "adapter exited 1: unknown flag --bad",
		now,
	)

	var briefText string
	var repairItemID string
	steps := &triageSteps{
		started: make(chan run.Request, 1),
		onRun: func(ctx context.Context, req run.Request) (run.Record, string, error) {
			rawBrief, err := os.ReadFile(filepath.Join(f.laneRoot, req.LaneID, "brief.md"))
			if err != nil {
				t.Fatalf("read brief: %v", err)
			}
			briefText = string(rawBrief)

			s := openWritableFixture(t, f.storePath)
			defer s.Close()
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				env, fErr := item.FileRequest(ctx, tx, item.RequestFiling{
					Words:       []byte("Fix --bad flag in pi-tricky adapter.\n"),
					Title:       "Fix pi-tricky adapter flag",
					Seat:        item.SeatBuild,
					Workflow:    item.SingleWorkerWorkflow,
					Alerts:      []string{alertID},
					FiledBy:     "tillr-triage",
					DedupKey:    "drain-backend-closed:bad-flag",
					Express:     true,
					Destination: item.Destination{To: "last"},
					At:          now.Add(5 * time.Second),
					By:          "tillr-triage",
					Via:         "tillr-drain",
				})
				if fErr != nil {
					return fErr
				}
				var p struct {
					ItemID string `json:"item_id"`
				}
				_ = json.Unmarshal(env.Payload, &p)
				repairItemID = p.ItemID
				return nil
			}); err != nil {
				t.Fatalf("file express repair item: %v", err)
			}
			eval := watch.Evaluator{Store: s, Rules: rules, Clock: func() time.Time { return now.Add(6 * time.Second) }}
			if err := eval.RecordTriage(ctx, alertID, watch.RecordTriageOptions{
				RunID:       req.RunID,
				Outcome:     "filed",
				OutcomeKind: "fix-fault",
				ItemID:      repairItemID,
				Finding:     "in-repo adapter flag defect; filed express repair item",
			}); err != nil {
				t.Fatalf("RecordTriage filed: %v", err)
			}
			code0 := 0
			return run.Record{RunID: req.RunID, State: "exited", ExitCode: &code0}, "", nil
		},
	}

	l := setupTriageLoop(t, f, steps, rules)
	l.cfg.Policy = fullProbePolicy(f.root, []string{"/bin/true"})
	l.cfg.Now = func() time.Time { return now }

	l.dispatchAlertTriage(context.Background())
	select {
	case <-steps.started:
	case <-time.After(5 * time.Minute):
		t.Fatal("expected triage run to start for secondary backend pi-tricky")
	}
	l.triageWG.Wait()
	l.releaseTriageReceiver()

	for _, want := range []string{
		"closed_backend=pi-tricky",
		"route=anthropic/sonnet",
		"affected_seats=[tricky]",
		"held_items=[item-tricky-work]",
		"closing_run_id=run-tricky-1",
		"probe_trigger=closing-outcome",
		"probe_exit_code=1",
		"blocked_repair_seats=[none]",
	} {
		if !strings.Contains(briefText, want) {
			t.Fatalf("triage brief missing %q", want)
		}
	}

	s := openWritableFixture(t, f.storePath)
	defer s.Close()
	var tState, tOutcome, tracked string
	var express int
	if err := s.ReadTx(context.Background(), func(rd *store.Reader) error {
		if err := rd.QueryRow(`SELECT triage_state, triage_outcome, tracking_item_id FROM alert_episodes WHERE alert_id=?`, alertID).Scan(&tState, &tOutcome, &tracked); err != nil {
			return err
		}
		return rd.QueryRow(`SELECT express FROM items WHERE item_id=?`, repairItemID).Scan(&express)
	}); err != nil {
		t.Fatal(err)
	}
	if tState != "settled" || tOutcome != "filed" || tracked != repairItemID || express != 1 {
		t.Fatalf("got state=%q outcome=%q tracked=%q express=%d", tState, tOutcome, tracked, express)
	}
	evalNow := now.Add(10 * time.Second)
	eval := watch.Evaluator{Store: s, Rules: rules, Clock: func() time.Time { return evalNow }}
	if notices, err := eval.Pending(context.Background(), "operator-session"); err != nil || len(notices) != 0 {
		t.Fatalf("settled secondary repair must not wake operator-session, got %+v (err=%v)", notices, err)
	}

	// Simulate landing the repair changing the policy's probe command (changing inputs_digest)
	// and verify RunClosedBackendProbes re-probes and reopens pi-tricky.
	updatedPolicy := fullProbePolicy(f.root, []string{"/bin/true", "--repaired"})
	// Evaluate the passing probe within the watcher's recent event window.
	probeAt := time.Now().UTC()
	if _, err := pol.RunClosedBackendProbes(context.Background(), pol.ClosedProbeConfig{
		Store:          f.storePath,
		Root:           f.root,
		Policy:         func() *Policy { return updatedPolicy },
		Now:            func() time.Time { return probeAt },
		RecordOutcomes: RecordBackendOutcomes,
		ReadClosed: func(r *store.Reader) (map[string]pol.BackendOutcome, error) {
			return readInfrastructureClosedFrom(r, nil)
		},
	}); err != nil {
		t.Fatalf("RunClosedBackendProbes: %v", err)
	}
	evalNow = probeAt.Add(time.Second)
	if _, err := eval.EvaluateRules(context.Background()); err != nil {
		t.Fatal(err)
	}
	var epState string
	if err := s.ReadTx(context.Background(), func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT state FROM alert_episodes WHERE alert_id=?`, alertID).Scan(&epState)
	}); err != nil {
		t.Fatal(err)
	}
	if epState != "resolved" {
		t.Fatalf("expected drain-backend-closed episode resolved after input-change probe, got %q", epState)
	}
}

func TestBackendProbeEscalationCoreImmediateBypass(t *testing.T) {
	for _, tc := range []struct {
		name        string
		backend     string
		wantBlocked string
	}{
		{"pi-blocks-plan-review-verify", "pi", "plan, review, verify"},
		{"pi-build-blocks-build", "pi-build", "build"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRefusalLoopFixture(t)
			rule := loadBackendClosedShippedRule(t)
			rules := []watch.Rule{rule}
			now := triageTestBaseNow

			alertID := seedClosedBackendWithFailedProbe(
				t, f, rules,
				tc.backend, "run-core-1", "item-core-work", "anthropic/opus",
				"harness exited 1", pol.ProbeTriggerClosingOutcome, "harness exited 1",
				now,
			)

			steps := &triageSteps{}
			l := setupTriageLoop(t, f, steps, rules)
			l.cfg.Policy = fullProbePolicy(f.root, []string{"/bin/false"})
			l.cfg.Now = func() time.Time { return now }

			l.dispatchAlertTriage(context.Background())
			l.triageWG.Wait()
			l.releaseTriageReceiver()

			if len(steps.reqs) != 0 {
				t.Fatalf("expected immediate bypass with 0 triage runs, got %d", len(steps.reqs))
			}

			s := openWritableFixture(t, f.storePath)
			defer s.Close()
			var tState, escTo, finding, action string
			if err := s.ReadTx(context.Background(), func(rd *store.Reader) error {
				return rd.QueryRow(`SELECT triage_state, escalated_to, triage_finding, triage_action_needed FROM alert_episodes WHERE alert_id=?`, alertID).
					Scan(&tState, &escTo, &finding, &action)
			}); err != nil {
				t.Fatal(err)
			}
			if tState != "escalated" || escTo != "operator-session" {
				t.Fatalf("got state=%q escTo=%q, want escalated/operator-session", tState, escTo)
			}
			if !strings.Contains(action, tc.wantBlocked) {
				t.Fatalf("action_needed %q missing blocked seats %q", action, tc.wantBlocked)
			}
			for _, want := range []string{
				"closed_backend=" + tc.backend,
				"blocked_repair_seats=[" + tc.wantBlocked + "]",
				"closing_run_id=run-core-1",
				"probe_exit_code=1",
				"held_items=[item-core-work]",
			} {
				if !strings.Contains(finding, want) {
					t.Fatalf("finding missing %q in:\n%s", want, finding)
				}
			}
			eval := watch.Evaluator{Store: s, Rules: rules, Clock: func() time.Time { return now.Add(time.Second) }}
			notices, err := eval.Pending(context.Background(), "operator-session")
			if err != nil || len(notices) != 1 || notices[0].AlertID != alertID {
				t.Fatalf("expected 1 operator-session escalation notice for %s, got %+v (err=%v)", alertID, notices, err)
			}
		})
	}
}

func TestBackendProbeEscalationCredentialToOwner(t *testing.T) {
	f := newRefusalLoopFixture(t)
	rule := loadBackendClosedShippedRule(t)
	rules := []watch.Rule{rule}
	now := triageTestBaseNow

	alertID := seedClosedBackendWithFailedProbe(
		t, f, rules,
		"pi-tricky", "run-auth-1", "item-auth-work", "anthropic/opus",
		"401 unauthorized: API key expired", pol.ProbeTriggerClosingOutcome, "401 unauthorized: API key expired",
		now,
	)

	steps := &triageSteps{
		started: make(chan run.Request, 1),
		onRun: func(ctx context.Context, req run.Request) (run.Record, string, error) {
			s := openWritableFixture(t, f.storePath)
			defer s.Close()
			var pkt pol.FailedProbePacket
			_ = s.ReadTx(ctx, func(rd *store.Reader) error {
				plan, pErr := pol.PrepareClosedBackendAlert(ctx, rd, fullProbePolicy(f.root, []string{"/bin/false"}), "pi-tricky", alertID, "", nil, now)
				pkt = plan.Packet
				pkt.TriageRunID = req.RunID
				return pErr
			})
			eval := watch.Evaluator{Store: s, Rules: rules, Clock: func() time.Time { return now.Add(5 * time.Second) }}
			if err := eval.RecordTriage(ctx, alertID, watch.RecordTriageOptions{
				RunID:      req.RunID,
				Outcome:    "escalated",
				EscalateTo: "owner",
				Finding:    pkt.Format(),
				Question:   "pi-tricky returned 401 unauthorized (API key expired). Refresh the credential or authorize a policy change?",
				Options:    []string{"Refresh credential and run tillr drain probe-backend --backend pi-tricky", "Update policy explicitly (no automatic model fallback)"},
			}); err != nil {
				t.Fatalf("RecordTriage owner: %v", err)
			}
			code0 := 0
			return run.Record{RunID: req.RunID, State: "exited", ExitCode: &code0}, "", nil
		},
	}

	l := setupTriageLoop(t, f, steps, rules)
	l.cfg.Policy = fullProbePolicy(f.root, []string{"/bin/false"})
	l.cfg.Now = func() time.Time { return now }

	l.dispatchAlertTriage(context.Background())
	select {
	case <-steps.started:
	case <-time.After(5 * time.Minute):
		t.Fatal("expected triage run to start for credential failure")
	}
	l.triageWG.Wait()
	l.releaseTriageReceiver()

	s := openWritableFixture(t, f.storePath)
	defer s.Close()
	var tState, escTo, question string
	var active []alarms.Alarm
	if err := s.ReadTx(context.Background(), func(rd *store.Reader) error {
		if err := rd.QueryRow(`SELECT triage_state, escalated_to, triage_question FROM alert_episodes WHERE alert_id=?`, alertID).
			Scan(&tState, &escTo, &question); err != nil {
			return err
		}
		var aErr error
		active, aErr = alarms.Read(rd, now.Add(6*time.Second), nil)
		return aErr
	}); err != nil {
		t.Fatal(err)
	}
	if tState != "escalated" || escTo != "owner" || !strings.Contains(question, "API key expired") {
		t.Fatalf("got state=%q escTo=%q question=%q", tState, escTo, question)
	}
	var foundOwnerMover bool
	for _, a := range active {
		if a.Backend == "pi-tricky" && a.Mover == "owner" && strings.Contains(a.Command, "API key expired") {
			foundOwnerMover = true
		}
	}
	if !foundOwnerMover {
		t.Fatalf("expected alarms.Read to project owner mover for pi-tricky, got %+v", active)
	}
}
