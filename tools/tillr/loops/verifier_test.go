package loops

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(context.Background(), dbPath, true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func periodicCheckinTestConfig() Config {
	return Config{
		Version:  1,
		ID:       "periodic-checkin",
		Kind:     KindMetaLoop,
		Charters: []string{definition.GitLeanName},
		Trigger:  TriggerConfig{Type: "schedule", Interval: "30m", TimerName: "attended-drain-checkin-30m"},
		Prose:    ProseConfig{PlaybookFile: "yolo-packs/tillr/skills/whale/checkin-playbook.md"},
		Mechanical: MechanicalConfig{
			Preconditions: []Precondition{
				{ID: "store-readable", Check: "store.accessible"},
				{ID: "charter-match", Check: "charter.matches"},
			},
			EvidenceRequired: []EvidenceSpec{
				{Kind: "subagent_run", Fields: []string{"run_id", "session_id", "distinct_from_coordinator"}},
				{Kind: "stratified_cpu_metrics", Fields: []string{"code_p50_ms", "code_p90_ms", "doc_p50_ms", "over_budget_rate", "goodput"}},
				{Kind: "priority_cork_audit", Fields: []string{"top_items_checked", "corks_found", "actions_taken"}},
				{Kind: "timer_rearmed", Fields: []string{"timer_name", "next_due_at"}},
			},
			Postconditions: []Postcondition{
				{ID: "fresh-subagent", Predicate: "evidence.subagent_run.distinct_from_coordinator == true"},
				{ID: "stratified-readings", Predicate: "evidence.stratified_cpu_metrics.present"},
				{ID: "corks-audited", Predicate: "evidence.priority_cork_audit.present"},
				{ID: "next-timer-armed", Predicate: "evidence.timer_rearmed.next_due_at > cycle.started_at"},
			},
			OnViolation: "refuse-close",
		},
	}
}

func TestCheckpointRefusalAndCleanClose(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)
	cfg := periodicCheckinTestConfig()
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)

	cycle, err := StartCycle(ctx, s, cfg, nil, now)
	if err != nil {
		t.Fatalf("StartCycle: %v", err)
	}
	if cycle.State != CycleStateOpen {
		t.Fatalf("state = %q, want open", cycle.State)
	}

	// Attempt to close immediately with all checkpoints omitted: must refuse and stay open.
	res, err := CloseCycle(ctx, s, cycle.CycleID, "whale", now.Add(time.Minute))
	if err == nil {
		t.Fatal("expected CloseCycle to refuse when evidence is omitted")
	}
	var refusal *RefusalError
	if !errors.As(err, &refusal) {
		t.Fatalf("expected *RefusalError, got %T: %v", err, err)
	}
	if res.OK || len(res.Failures) < 4 {
		t.Fatalf("expected >=4 failures, got ok=%v failures=%+v", res.OK, res.Failures)
	}
	got, err := GetCycle(ctx, s, cycle.CycleID)
	if err != nil {
		t.Fatalf("GetCycle: %v", err)
	}
	if got.State != CycleStateOpen {
		t.Fatalf("cycle state after refusal = %q, want open", got.State)
	}

	// Record subagent_run with distinct_from_coordinator=false (must still fail fresh-subagent).
	_, err = RecordEvidence(ctx, s, cycle.CycleID, "subagent_run", json.RawMessage(`{
		"run_id": "run-1",
		"session_id": "same-session",
		"distinct_from_coordinator": false
	}`), now.Add(2*time.Minute))
	if err != nil {
		t.Fatalf("RecordEvidence(subagent_run): %v", err)
	}
	// Record stratified_cpu_metrics, priority_cork_audit, and stale timer_rearmed.
	_, err = RecordEvidence(ctx, s, cycle.CycleID, "stratified_cpu_metrics", json.RawMessage(`{
		"code_p50_ms": 12000,
		"code_p90_ms": 28000,
		"doc_p50_ms": 2100,
		"over_budget_rate": 0.04,
		"goodput": 0.92
	}`), now.Add(3*time.Minute))
	if err != nil {
		t.Fatalf("RecordEvidence(stratified_cpu_metrics): %v", err)
	}
	_, err = RecordEvidence(ctx, s, cycle.CycleID, "priority_cork_audit", json.RawMessage(`{
		"top_items_checked": 5,
		"corks_found": 1,
		"actions_taken": ["cleared false hold"]
	}`), now.Add(4*time.Minute))
	if err != nil {
		t.Fatalf("RecordEvidence(priority_cork_audit): %v", err)
	}
	_, err = RecordEvidence(ctx, s, cycle.CycleID, "timer_rearmed", json.RawMessage(`{
		"timer_name": "attended-drain-checkin-30m",
		"next_due_at": "2026-12-05T11:30:00Z"
	}`), now.Add(5*time.Minute))
	if err != nil {
		t.Fatalf("RecordEvidence(timer_rearmed stale): %v", err)
	}

	res, err = CloseCycle(ctx, s, cycle.CycleID, "whale", now.Add(6*time.Minute))
	if err == nil {
		t.Fatal("expected CloseCycle refusal for non-distinct subagent and past timer")
	}
	failedIDs := map[string]bool{}
	for _, f := range res.Failures {
		failedIDs[f.ID] = true
	}
	if !failedIDs["fresh-subagent"] || !failedIDs["next-timer-armed"] {
		t.Fatalf("expected fresh-subagent and next-timer-armed failures, got %+v", res.Failures)
	}

	// Now record valid fresh subagent and future timer_rearmed.
	_, err = RecordEvidence(ctx, s, cycle.CycleID, "subagent_run", json.RawMessage(`{
		"run_id": "run-2",
		"session_id": "fresh-subagent-session",
		"distinct_from_coordinator": true
	}`), now.Add(7*time.Minute))
	if err != nil {
		t.Fatalf("RecordEvidence(subagent_run fresh): %v", err)
	}
	_, err = RecordEvidence(ctx, s, cycle.CycleID, "timer_rearmed", json.RawMessage(`{
		"timer_name": "attended-drain-checkin-30m",
		"next_due_at": "2026-12-05T12:30:00Z"
	}`), now.Add(8*time.Minute))
	if err != nil {
		t.Fatalf("RecordEvidence(timer_rearmed future): %v", err)
	}

	res, err = CloseCycle(ctx, s, cycle.CycleID, "whale", now.Add(9*time.Minute))
	if err != nil {
		t.Fatalf("CloseCycle after satisfying all checkpoints: %v (failures=%+v)", err, res.Failures)
	}
	if !res.OK || res.State != CycleStateClosed {
		t.Fatalf("CloseCycle result = %+v, want ok=true state=closed", res)
	}

	// Terminal immutability: recording evidence on a closed cycle must fail.
	if _, err := RecordEvidence(ctx, s, cycle.CycleID, "priority_cork_audit", json.RawMessage(`{"top_items_checked":1,"corks_found":0,"actions_taken":[]}`), now.Add(10*time.Minute)); err == nil {
		t.Fatal("expected terminal immutability error when recording on closed cycle")
	}
}

func TestPreconditionCharterMismatchRefusal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)
	cfg := periodicCheckinTestConfig()
	cfg.Charters = []string{"compliance"}

	_, err := StartCycle(ctx, s, cfg, nil, time.Now().UTC())
	if err == nil {
		t.Fatal("expected StartCycle to refuse mismatched charter")
	}
	var refusal *RefusalError
	if !errors.As(err, &refusal) || len(refusal.Failures) != 1 || refusal.Failures[0].ID != "charter-match" {
		t.Fatalf("expected charter-match RefusalError, got %v", err)
	}
}

func TestWatchAlertSettlementCheckpoint(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)
	now := time.Date(2026, 12, 5, 13, 0, 0, 0, time.UTC)

	cfg := Config{
		Version:  1,
		ID:       "watch-alert-response",
		Kind:     KindMetaLoop,
		Charters: []string{"*"},
		Trigger:  TriggerConfig{Type: "watch-wake"},
		Prose:    ProseConfig{PlaybookFile: "yolo-packs/tillr/skills/whale/alert-playbook.md"},
		Mechanical: MechanicalConfig{
			Preconditions: []Precondition{
				{ID: "store-readable", Check: "store.accessible"},
				{ID: "alert-ids-present", Check: "trigger.alert_ids.present"},
			},
			EvidenceRequired: []EvidenceSpec{
				{Kind: "alert_dispositions", Fields: []string{"dispositions"}},
				{Kind: "watch_cursor", Fields: []string{"seen_through_seq", "rearmed"}},
			},
			Postconditions: []Postcondition{
				{ID: "all-alerts-dispositioned", Predicate: "alerts.all_dispositioned"},
				{ID: "watch-rearmed", Predicate: "evidence.watch_cursor.rearmed == true"},
			},
			OnViolation: "refuse-close",
		},
	}

	cycle, err := StartCycle(ctx, s, cfg, json.RawMessage(`{"alert_ids": ["alert-1", "alert-2"], "seen_through_seq": 42}`), now)
	if err != nil {
		t.Fatalf("StartCycle: %v", err)
	}

	// Only settle alert-1; alert-2 is left unsettled -> must refuse close.
	_, err = RecordEvidence(ctx, s, cycle.CycleID, "alert_dispositions", json.RawMessage(`{
		"dispositions": {"alert-1": "settled"}
	}`), now.Add(time.Minute))
	if err != nil {
		t.Fatalf("RecordEvidence(alert_dispositions): %v", err)
	}
	_, err = RecordEvidence(ctx, s, cycle.CycleID, "watch_cursor", json.RawMessage(`{
		"seen_through_seq": 42,
		"rearmed": true
	}`), now.Add(2*time.Minute))
	if err != nil {
		t.Fatalf("RecordEvidence(watch_cursor): %v", err)
	}

	res, err := CloseCycle(ctx, s, cycle.CycleID, "whale", now.Add(3*time.Minute))
	if err == nil {
		t.Fatal("expected CloseCycle refusal while alert-2 is unsettled")
	}
	if len(res.Failures) != 1 || res.Failures[0].ID != "all-alerts-dispositioned" || !strings.Contains(res.Failures[0].Reason, "alert-2") {
		t.Fatalf("unexpected failures: %+v", res.Failures)
	}

	// Settle alert-2 -> close succeeds.
	_, err = RecordEvidence(ctx, s, cycle.CycleID, "alert_dispositions", json.RawMessage(`{
		"dispositions": {"alert-1": "settled", "alert-2": "linked"}
	}`), now.Add(4*time.Minute))
	if err != nil {
		t.Fatalf("RecordEvidence(alert_dispositions settled): %v", err)
	}
	res, err = CloseCycle(ctx, s, cycle.CycleID, "whale", now.Add(5*time.Minute))
	if err != nil || !res.OK || res.State != CycleStateClosed {
		t.Fatalf("CloseCycle after settling alerts: err=%v res=%+v", err, res)
	}
}

func TestEvidenceRejectsScratchPaths(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)
	cfg := periodicCheckinTestConfig()
	cycle, err := StartCycle(ctx, s, cfg, nil, time.Now().UTC())
	if err != nil {
		t.Fatalf("StartCycle: %v", err)
	}
	_, err = RecordEvidence(ctx, s, cycle.CycleID, "subagent_run", json.RawMessage(`{
		"run_id": "run-1",
		"session_id": ".yolo/durable/scratch/session.log",
		"distinct_from_coordinator": true
	}`), time.Now().UTC())
	if err == nil || !strings.Contains(err.Error(), "scratch") {
		t.Fatalf("expected scratch-path refusal, got %v", err)
	}
}

func seedCheckinSQL(t *testing.T, s *store.Store, sql string) {
	t.Helper()
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error { _, err := tx.Exec(sql); return err }); err != nil {
		t.Fatal(err)
	}
}

func checkinReport(t *testing.T, s *store.Store, verdict string, findings map[string]string, action checkinAction) json.RawMessage {
	t.Helper()
	var snapshot checkinSnapshot
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var err error
		snapshot, err = readCheckinSnapshot(r)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(map[string]any{"snapshot": snapshot, "verdict": verdict, "findings": findings, "action": action})
	if err != nil {
		t.Fatal(err)
	}
	return payload
}

func TestPeriodicCheckinVerifiesStoreFactsBeforeClosing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := loadRepoLoopConfig(t, "periodic-checkin")
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, verdict, reason                  string
		findings                               map[string]string
		action                                 checkinAction
		stale, red, advance, close, wrongCount bool
	}{
		{name: "zero audit", verdict: "degraded", findings: map[string]string{}, reason: "missing priority hold audit"},
		{name: "healthy on starved snapshot", verdict: "healthy", reason: "must be degraded"},
		{name: "healthy on red proof", verdict: "healthy", red: true, reason: "must be degraded"},
		{name: "stale current watermark", verdict: "degraded", stale: true, reason: "snapshot is stale"},
		{name: "forged readiness count", verdict: "degraded", wrongCount: true, reason: "does not match store facts"},
		{name: "unrelated change", verdict: "degraded", action: checkinAction{Kind: "advance", Subject: "item-held", Name: "cleared hold", EventSeq: 4}, reason: "no new store evidence"},
		{name: "honest escalation keeps duty open", verdict: "degraded", action: checkinAction{Kind: "escalate", Subject: "alert-real", Name: "escalated to operator", EventSeq: 5}},
		{name: "actual hold repair allows close", verdict: "healthy", advance: true, close: true, action: checkinAction{Kind: "advance", Subject: "item-held", Name: "cleared fault", EventSeq: 4}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := openTestStore(t)
			seedCheckinSQL(t, s, `CREATE TABLE items(item_id TEXT PRIMARY KEY, state TEXT, rank TEXT, roadmap_milestone TEXT, express INTEGER);
			 CREATE TABLE runs(run_id TEXT PRIMARY KEY,item_id TEXT,lane_id TEXT,state TEXT);
			 INSERT INTO items VALUES ('later','blocked','z','','0'),('item-held','blocked','a','','0');
			 CREATE TABLE drain_runtime_config(key TEXT PRIMARY KEY,value_json TEXT,source TEXT,updated_at TEXT,updated_by TEXT);
			 INSERT INTO drain_runtime_config VALUES('release_cutoff','{"rank":"b"}','operator','','');
			 INSERT INTO events(seq,ts,kind,object_type,object_id,payload) VALUES
			 (1,1,'drain.heavy-progress','trunk','main','{"phase":"ended","outcome":"green","tip_sha":"tip-a"}');`)
			if tc.red {
				seedCheckinSQL(t, s, `INSERT INTO events(seq,ts,kind,object_type,object_id,payload) VALUES(2,1,'drain.heavy-fault','trunk','main','{}'); DELETE FROM items;`)
			}
			if tc.action.Kind == "escalate" {
				seedCheckinSQL(t, s, `INSERT INTO alert_episodes(alert_id,rule_id,subject_key,episode_num,state,severity,condition_fingerprint,opened_seq,opened_at,last_observed_seq,last_observed_at,bundle_json) VALUES('alert-real','rule','item-held',1,'open','warning','fp',1,1,1,1,'{}')`)
			}
			cycle, err := StartCycle(ctx, s, cfg, nil, now)
			if err != nil {
				t.Fatal(err)
			}
			if tc.advance {
				seedCheckinSQL(t, s, `UPDATE items SET state='in-queue' WHERE item_id='item-held';
				 INSERT INTO runs VALUES('run-repair','item-held','lane-1','running');
				 INSERT INTO events(seq,ts,kind,object_type,object_id,payload) VALUES(4,2,'drain.item-fault-cleared','item','item-held','{}');`)
			} else if tc.action.Kind == "escalate" {
				seedCheckinSQL(t, s, `INSERT INTO events(seq,ts,kind,object_type,object_id,payload) VALUES(5,2,'watch.alert.escalated','alert','alert-real','{"escalated_to":"operator"}')`)
			} else if tc.action.Kind == "advance" {
				seedCheckinSQL(t, s, `INSERT INTO events(seq,ts,kind,object_type,object_id,payload) VALUES(4,2,'drain.item-fault-cleared','item','later','{}')`)
			}
			findings := tc.findings
			if findings == nil {
				findings = map[string]string{"item-held": "fault found in the candidate verdict"}
			}
			action := tc.action
			if action.Kind == "" {
				action = checkinAction{Kind: "audit", Subject: "drain-health", Name: "audited drain"}
			}
			payload := checkinReport(t, s, tc.verdict, findings, action)
			if tc.wrongCount {
				payload = json.RawMessage(strings.Replace(string(payload), `"held":1`, `"held":0`, 1))
			}
			if tc.stale {
				seedCheckinSQL(t, s, `INSERT INTO events(ts,kind,payload) VALUES(2,'item.add','{}')`)
			}
			for k, v := range map[string]json.RawMessage{
				"subagent_run":           json.RawMessage(`{"run_id":"c1","session_id":"fresh","distinct_from_coordinator":true}`),
				"stratified_cpu_metrics": json.RawMessage(`{"code_p50_ms":10,"code_p90_ms":20,"doc_p50_ms":5,"over_budget_rate":0,"goodput":1}`),
				"priority_cork_audit":    payload,
			} {
				if _, err := RecordEvidence(ctx, s, cycle.CycleID, k, v, now.Add(time.Minute)); err != nil {
					t.Fatal(err)
				}
			}
			res, err := VerifyCycle(ctx, s, cycle.CycleID, now.Add(time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			if tc.reason != "" {
				if res.OK || len(res.Failures) != 1 || !strings.Contains(res.Failures[0].Reason, tc.reason) {
					t.Fatalf("verify = %+v, want %q", res, tc.reason)
				}
				res, err = CloseCycle(ctx, s, cycle.CycleID, "whale", now.Add(time.Minute))
				assertRefusalContains(t, res, err, "corks-audited")
				return
			}
			if !res.OK {
				t.Fatalf("verify = %+v", res)
			}
			if !tc.close && (!res.DutyOutstanding || res.State != CycleStateOpen) {
				t.Fatalf("degraded verify = %+v", res)
			}
			res, err = CloseCycle(ctx, s, cycle.CycleID, "whale", now.Add(time.Minute))
			if tc.close {
				if err != nil || res.State != CycleStateClosed {
					t.Fatalf("close = %+v, %v", res, err)
				}
			} else {
				assertRefusalContains(t, res, err, "checkin-duty-outstanding")
			}
		})
	}
}

func TestReadCheckinSnapshotUsesRankedHoldsAndWatchSidecar(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)
	seedCheckinSQL(t, s, `CREATE TABLE items(item_id TEXT PRIMARY KEY, state TEXT, rank TEXT, roadmap_milestone TEXT, express INTEGER);
	 CREATE TABLE runs(run_id TEXT PRIMARY KEY,item_id TEXT,lane_id TEXT,state TEXT);
	 CREATE TABLE scale_acks(pool TEXT PRIMARY KEY,value INTEGER);
	 INSERT INTO scale_acks VALUES ('ordinary',4),('express',2);
	 INSERT INTO items VALUES ('later','blocked','d','',0),('first','in-queue','a','',0),('second','blocked','b','',1),('ready','in-queue','c','',1),('express-live','in-queue','e','',1);
	 INSERT INTO runs VALUES ('active','other','lane-1','running'),('ended','earlier','express-1','finished'),('desk','desk-item','desk-1','running'),('live','express-live','express-live','running');
	 INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES
	 (1,'drain.heavy-fault','trunk','main','{"tip_sha":"old"}'),
	 (2,'drain.heavy-progress','trunk','main','{"phase":"ended","outcome":"green","tip_sha":"new"}'),
	 (3,'drain.operator-hold','item','first','{"reason":"retry-circuit-breaker"}');
	 WITH RECURSIVE ticks(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM ticks WHERE n<12)
	 INSERT INTO events(ts,kind,object_type,object_id,payload)
	 SELECT n+3,'drain.heavy-progress','trunk','main','{"phase":"running","tip_sha":"new"}' FROM ticks;`)
	st, src, err := watch.OpenSidecar(ctx, s.Path())
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	defer st.Close()
	if err := st.WriteState(ctx, func(w watch.StateWriter) error {
		_, err := w.Exec(`INSERT INTO alert_episodes(alert_id,rule_id,subject_key,episode_num,state,severity,condition_fingerprint,opened_seq,opened_at,last_observed_seq,last_observed_at,bundle_json)
		 VALUES('alert-live','rule','first',1,'acknowledged','warning','fp',1,1,1,1,'{}'),('alert-history','rule','second',1,'resolved','warning','fp',1,1,1,1,'{}')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		got, err := readCheckinSnapshot(r)
		if err != nil {
			return err
		}
		if got.ProofState != "green" || got.ProofTip != "new" || !slices.Equal(got.TopHeldIDs, []string{"first", "second", "later"}) ||
			!slices.Equal(got.UnsettledAlerts, []string{"alert-live"}) ||
			got.Ordinary != (checkinPool{Target: 4, Running: 1, Held: 2}) ||
			got.Express != (checkinPool{Target: 2, Running: 1, Held: 1, Ready: 1, TopReadyID: "ready"}) {
			t.Fatalf("snapshot = %+v", got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
