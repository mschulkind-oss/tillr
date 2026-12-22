package dutysched

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func dutyFixture(t *testing.T, responsibilities ...string) (*store.Store, Scheduler, time.Time) {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "config", "tillr", "loops")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range responsibilities {
		responder := "operator-session"
		if name == "ticket-triage" {
			responder = "triage"
		}
		cfg := fmt.Sprintf(`{"version":1,"id":%q,"kind":"meta-loop","charters":["*"],"responsibility":%q,"responder":%q,"cadence":"5m","grace":"0s","completion":"none left","trigger":{"type":"schedule","interval":"5m","events":["ticket.ingested"]},"prose":{"instructions":"handle duty"},"mechanical":{"preconditions":[],"evidence_required":[],"postconditions":[],"on_violation":"refuse-close"}}`, name, name, responder)
		if err := os.WriteFile(filepath.Join(dir, name+".json"), []byte(cfg), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	db := filepath.Join(root, "state.db")
	s, err := store.Open(context.Background(), db, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	dutySQL(t, s, `INSERT INTO foreground_delivery (owner_handle, waiting_since) VALUES ('operator-session', ?)`, now.UnixMilli())
	return s, Scheduler{Root: root, StorePath: db, Now: func() time.Time { return now }}, now
}

func dutySQL(t *testing.T, s *store.Store, query string, args ...any) {
	t.Helper()
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error { _, err := tx.Exec(query, args...); return err }); err != nil {
		t.Fatal(err)
	}
}

func seedTicketDuty(t *testing.T, s *store.Store, at time.Time) {
	t.Helper()
	dutySQL(t, s, `INSERT INTO items(item_id,title,state,updated_at,rank) VALUES ('ticket-item','Ticket','in-queue',?,'z')`, at.UnixMilli())
	dutySQL(t, s, `INSERT INTO external_ticket_links(link_id,item_id,bridge_name,external_id,direction,created_at,updated_at) VALUES ('l1','ticket-item','fb','T-1','inbound',?,?)`, at.UnixMilli(), at.UnixMilli())
}

func TestSchedulerTicketIngestedWakesWithoutTimer(t *testing.T) {
	s, sched, now := dutyFixture(t, "ticket-triage")
	seedTicketDuty(t, s, now.Add(-5*time.Minute))
	deliveries := 0
	sched.Deliver = func(context.Context, Output) error { deliveries++; return nil }
	res, err := sched.Step(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Outputs) != 1 || res.Next == nil || res.Next.Decision != Nudge || deliveries != 1 {
		t.Fatalf("ticket wake pass = %+v deliveries=%d", res, deliveries)
	}
}

func dutyEvent(t *testing.T, s *store.Store, at time.Time, kind, id, body string) {
	t.Helper()
	dutySQL(t, s, `INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES (?,?,'commit',?,?)`, at.UnixMilli(), kind, id, body)
}

func dutyOutput(t *testing.T, step StepResult, responsibility string) Output {
	t.Helper()
	for _, out := range step.Outputs {
		if out.Payload.Responsibility == responsibility {
			return out
		}
	}
	t.Fatalf("missing %s output: %+v", responsibility, step.Outputs)
	return Output{}
}

func TestSchedulerStepRanksCurrentTrunkAndStarvedAdmissionBeforeTicket(t *testing.T) {
	ctx := context.Background()
	s, sched, now := dutyFixture(t, "drain-health", "ticket-triage", "trunk-roll", "watch-alerts")
	old := now.Add(-70 * time.Minute)
	seedTicketDuty(t, s, now.Add(-20*time.Minute))
	for _, it := range [][3]string{
		{"fixer-main-redtip", "000", "blocked"}, {"lower", "02", "in-queue"}, {"higher", "01", "in-queue"}, {"below", "z", "in-queue"},
	} {
		dutySQL(t, s, `INSERT INTO items(item_id,title,rank,state,updated_at) VALUES (?, 'fixture',?,'in-queue',?)`, it[0], it[1], old.UnixMilli())
		if it[2] == "blocked" {
			dutySQL(t, s, `UPDATE items SET state='blocked' WHERE item_id=?`, it[0])
		}
		dutySQL(t, s, `INSERT INTO dispatches (decision_id,item_id,action,reason,dispatched_at) VALUES (?,?, 'hold','retry-circuit-breaker',?)`, it[0], it[0], old.UnixMilli())
	}
	dutySQL(t, s, `INSERT INTO drain_runtime_config VALUES ('release_cutoff','{"target":"r-00080","rank":"r-00080"}','operator','','fixture')`)
	// The live cutoff producer writes telemetry, not a row in state.db's events.
	tel, err := sql.Open("sqlite", filepath.Join(sched.Root, "telemetry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer tel.Close()
	if _, err := tel.Exec(`CREATE TABLE telemetry_samples(id INTEGER PRIMARY KEY, ts_ms INTEGER, kind TEXT, payload TEXT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := tel.Exec(`INSERT INTO telemetry_samples VALUES (1,?,'drain.cutoff-stalled','{"cutoff":"r-00080","loop_ready":0,"loop_running":0,"stuck_held_ids":["lower"]}')`, old.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	dutyEvent(t, s, old.Add(-time.Hour), "drain.roll-pending", "old-roll", `{"commit":"old-roll"}`)
	dutyEvent(t, s, old.Add(-time.Minute), "drain.post-landing-action", "old-roll", `{"action":"roll","detail":""}`)
	dutyEvent(t, s, old, "drain.heavy-progress", "redtip", `{"tip_sha":"redtip","phase":"ended","outcome":"red"}`)
	for i := 1; i <= 12; i++ {
		dutyEvent(t, s, old.Add(time.Duration(i)*time.Minute), "drain.heavy-progress", "nexttip", `{"tip_sha":"nexttip","phase":"progress","outcome":"running"}`)
	}
	for i, state := range []string{"uninvestigated", "settled", "investigated"} {
		dutySQL(t, s, `INSERT INTO alert_episodes(alert_id,rule_id,subject_key,episode_num,state,severity,condition_fingerprint,opened_seq,opened_at,last_observed_seq,last_observed_at,bundle_json,settlement_state)
  VALUES (?,'rule',?,?,'open','warning','f',1,?,1,?,'{}',?)`, state, state, i, old.UnixMilli(), old.UnixMilli(), state)
	}
	var delivered []Output
	sched.Deliver = func(_ context.Context, out Output) error { delivered = append(delivered, out); return nil }
	step := func(sched Scheduler) StepResult {
		t.Helper()
		out, err := sched.Step(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	first := step(sched)
	if first.Next == nil || first.Next.Decision != Escalate || first.Next.Payload.Blocker != "fixer-main-redtip" ||
		first.Next.Payload.Actor != "operator-session" || first.Next.Payload.ProofTip != "nexttip" || first.Next.Payload.ProofState != "running" ||
		first.Next.Payload.PlanRevision == 0 || first.Next.Payload.NextAction == "" || first.Next.Payload.BlockerAge != 70*time.Minute ||
		first.Next.Payload.Count != 1 || len(delivered) != 1 || delivered[0].Payload.Responsibility != "trunk-roll" {
		t.Fatalf("first briefing: next=%+v outputs=%+v deliveries=%+v", first.Next, first.Outputs, delivered)
	}
	health := dutyOutput(t, first, "drain-health").Payload
	if health.Blocker != "fixer-main-redtip" || health.Ready == nil || *health.Ready != 0 || health.Live == nil || *health.Live != 0 || health.Count != 3 {
		t.Fatalf("admission: %+v", health)
	}
	if alerts := dutyOutput(t, first, "watch-alerts").Payload; alerts.Count != 2 {
		t.Fatalf("unsettled alert backlog: %+v", alerts)
	}
	if err := RecordProgress(ctx, s, "trunk-roll", "old-roll", now.Add(-time.Minute), true); err != nil {
		t.Fatal(err)
	}
	dutySQL(t, s, `UPDATE foreground_delivery SET waiting_since=NULL`)
	restarted := Scheduler{Root: sched.Root, StorePath: sched.StorePath, Now: sched.Now, Deliver: sched.Deliver}
	detached := step(restarted)
	if detached.Next == nil || !detached.Next.Payload.Unattended || detached.Next.Payload.BlockerAge != first.Next.Payload.BlockerAge || len(delivered) != 1 {
		t.Fatalf("detached: %+v deliveries=%+v", detached.Next, delivered)
	}
	dutySQL(t, s, `UPDATE foreground_delivery SET waiting_since=?`, now.UnixMilli())
	resumed := step(restarted)
	if resumed.Next == nil || resumed.Next.Decision != Escalate || resumed.Next.Payload.BlockerAge != first.Next.Payload.BlockerAge {
		t.Fatalf("restarted: %+v", resumed.Next)
	}
	dutyEvent(t, s, now, "drain.heavy-progress", "nexttip", `{"tip_sha":"nexttip","phase":"ended","outcome":"green"}`)
	dutySQL(t, s, `UPDATE items SET state='landed' WHERE item_id='fixer-main-redtip'`)
	green := step(restarted)
	if green.Next == nil || green.Next.Payload.Responsibility != "drain-health" || green.Next.Payload.Blocker != "higher" || green.Next.Payload.Count != 2 || dutyOutput(t, green, "trunk-roll").Decision != Complete {
		t.Fatalf("green trunk: next=%+v outputs=%+v", green.Next, green.Outputs)
	}
	if err := RecordProgress(ctx, s, "drain-health", "higher", now.Add(-time.Minute), true); err != nil {
		t.Fatal(err)
	}
	advanced := step(restarted)
	if advanced.Next == nil || advanced.Next.Payload.BlockerAge != time.Minute || advanced.Next.Decision != Escalate {
		t.Fatalf("advancing the top item must not reset the remaining backlog: %+v", advanced.Next)
	}
	dutySQL(t, s, `INSERT INTO runs (run_id,item_id,lane_id,backend,state,started_at,finished_at) VALUES ('live','higher','lane','test','running',?,0)`, now.UnixMilli())
	if active := dutyOutput(t, step(restarted), "drain-health"); active.Decision != Complete || active.Payload.Live == nil || *active.Payload.Live != 1 {
		t.Fatalf("new live work supersedes the stale stall sample: %+v", active)
	}
	dutySQL(t, s, `UPDATE runs SET state='exited' WHERE run_id='live'`)
	if _, err := tel.Exec(`INSERT INTO telemetry_samples VALUES (2,?,'drain.cutoff-stalled-cleared','{"cutoff":"r-00080"}')`, now.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if clear := step(restarted); dutyOutput(t, clear, "drain-health").Decision != Complete {
		t.Fatalf("cleared admission: %+v", clear.Outputs)
	}
}

func TestSchedulerStepKeepsCurrentProofAndRollSeparate(t *testing.T) {
	s, sched, now := dutyFixture(t, "trunk-roll")
	old := now.Add(-time.Hour)
	dutyEvent(t, s, old, "drain.heavy-fault", "old-fault", `{}`)
	dutyEvent(t, s, old.Add(time.Minute), "drain.heavy-progress", "proved", `{"phase":"ended","outcome":"green"}`)
	for i := 2; i < 15; i++ {
		dutyEvent(t, s, old.Add(time.Duration(i)*time.Minute), "drain.heavy-progress", "proving", `{"phase":"progress","outcome":"running"}`)
	}
	dutyEvent(t, s, old.Add(20*time.Minute), "drain.roll-failed", "failed-roll", `{"commit":"failed-roll"}`)
	dutyEvent(t, s, old.Add(25*time.Minute), "drain.build-started", "drain", `{"role":"drain","revision":"unrelated"}`)
	step := func() Output {
		t.Helper()
		res, err := sched.Step(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return dutyOutput(t, res, "trunk-roll")
	}
	got := step()
	if got.Decision != Escalate || got.Payload.Count != 1 || got.Payload.Blocker != "failed-roll" ||
		got.Payload.ProofState != "running" || got.Payload.ProofTip != "proving" {
		t.Fatalf("old fault on green trunk or unrelated installation changed the current duty: %+v", got)
	}
	dutyEvent(t, s, now, "drain.build-started", "drain", `{"role":"drain","revision":"failed-roll"}`)
	got = step()
	if got.Decision != Complete || got.Payload.ProofState != "running" {
		t.Fatalf("matching installation should clear the failed roll, without relabeling the proof: %+v", got)
	}
}
