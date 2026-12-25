package alarms

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func closedMoverFixture(t *testing.T) (string, *sql.DB) {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "closed-mover.db")
	s, err := store.InitFixture(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	for _, ddl := range []string{
		`CREATE TABLE backend_outcomes (terminal_seq INTEGER PRIMARY KEY, class TEXT NOT NULL, closes INTEGER NOT NULL)`,
		`CREATE TABLE items (item_id TEXT PRIMARY KEY, state TEXT NOT NULL)`,
		`CREATE TABLE dispatches (item_id TEXT NOT NULL, lane_id TEXT, run_id TEXT, seat TEXT, action TEXT NOT NULL, reason TEXT NOT NULL, deferred_by TEXT, dispatched_at INTEGER NOT NULL)`,
	} {
		if _, err := db.Exec(ddl); err != nil {
			t.Fatal(err)
		}
	}
	return path, db
}

// closeBackend records a closing run ending for backend and returns its terminal seq.
func closeBackend(t *testing.T, db *sql.DB, backend string) int64 {
	t.Helper()
	res, err := db.Exec(`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (1000, 'run.finish', 'run', ?, ?)`,
		"run-"+backend, fmt.Sprintf(`{"backend":%q,"run_id":"run-%s","state":"failed","exit_code":1}`, backend, backend))
	if err != nil {
		t.Fatal(err)
	}
	seq, _ := res.LastInsertId()
	if _, err := db.Exec(`INSERT INTO backend_outcomes VALUES (?, 'infrastructure', 1)`, seq); err != nil {
		t.Fatal(err)
	}
	return seq
}

func probeEvent(t *testing.T, db *sql.DB, backend string, ts int64, payload string) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (?, 'drain.backend-probe', 'run', ?, ?)`, ts, backend, payload); err != nil {
		t.Fatal(err)
	}
}

func readClosed(t *testing.T, path string) map[string]Alarm {
	t.Helper()
	ctx := context.Background()
	s, err := store.OpenRead(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	out := map[string]Alarm{}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		active, err := Read(r, time.UnixMilli(5000), nil)
		for _, a := range active {
			out[a.Key()] = a
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestClosedBackendAlarmProjectsEachMoverPhase(t *testing.T) {
	path, db := closedMoverFixture(t)
	const transient = `{"success":false,"actor":"drain","trigger":"closing-outcome","inputs_digest":"d1","summary":"connection reset by peer"}`
	const hard = `{"success":false,"actor":"drain","trigger":"closing-outcome","inputs_digest":"d1","summary":"invalid api key [redacted]"}`
	phases := []struct {
		backend, phase, mover, command string
		probes                         []string
		alert                          string // columns: state, triage_state, item, escalated_to, action, question
		alertArgs                      []any
	}{
		{backend: "owed", phase: PhaseProbeOwed, mover: "drain", command: "probe"},
		{backend: "backoff", phase: PhaseBackoff, mover: "drain", command: "probe", probes: []string{transient}},
		{backend: "triage", phase: PhaseTriage, mover: "triage", command: "triage seat", probes: []string{hard}, alertArgs: []any{"open", "untriaged", "", "", "", ""}},
		{backend: "repair", phase: PhaseRepair, mover: "drain; item-fix", command: "item-fix", probes: []string{hard}, alertArgs: []any{"open", "settled", "item-fix", "", "", ""}},
		{backend: "operator", phase: PhaseEscalated, mover: "operator-session", command: "rotate the key", probes: []string{hard}, alertArgs: []any{"open", "escalated", "", "operator-session", "rotate the key", ""}},
		{backend: "owner", phase: PhaseEscalated, mover: "owner", command: "spend more?", probes: []string{hard}, alertArgs: []any{"open", "escalated", "", "owner", "", "spend more?"}},
		{backend: "noalert", phase: PhaseEscalated, mover: "operator-session", command: "probe-backend", probes: []string{hard}},
	}
	for _, p := range phases {
		closeBackend(t, db, p.backend)
		for i, probe := range p.probes {
			probeEvent(t, db, p.backend, int64(2000+i), probe)
		}
		if p.alertArgs != nil {
			args := append([]any{"a-" + p.backend, "drain-backend-closed", p.backend}, p.alertArgs...)
			if _, err := db.Exec(`INSERT INTO alert_episodes (alert_id,rule_id,subject_key,episode_num,state,severity,condition_fingerprint,opened_seq,opened_at,last_observed_seq,last_observed_at,bundle_json,triage_state,tracking_item_id,escalated_to,triage_action_needed,triage_question) VALUES (?,?,?,1,?,'high','f',1,1,1,1,'{}',?,?,?,?,?)`, args...); err != nil {
				t.Fatal(err)
			}
		}
	}
	got := readClosed(t, path)
	for _, p := range phases {
		a, ok := got[Closed+":"+p.backend]
		if !ok {
			t.Fatalf("%s: no alarm in %+v", p.backend, got)
		}
		if a.Phase != p.phase || a.Mover != p.mover || !strings.Contains(a.Command, p.command) {
			t.Errorf("%s: phase=%q mover=%q command=%q, want %q %q ~%q", p.backend, a.Phase, a.Mover, a.Command, p.phase, p.mover, p.command)
		}
		if len(p.probes) == 0 {
			if a.Probe != nil {
				t.Errorf("%s: probe status without a probe: %+v", p.backend, a.Probe)
			}
			continue
		}
		if a.Probe == nil || a.Probe.Success || a.Probe.Trigger != "closing-outcome" || a.Probe.Summary == "" {
			t.Errorf("%s: probe status = %+v", p.backend, a.Probe)
		}
		if line := a.String(); !strings.Contains(line, a.Mover+": ") || !strings.Contains(line, "last probe failed") || !strings.Contains(line, a.Probe.Summary) {
			t.Errorf("%s: alarm line lacks mover or probe status: %s", p.backend, line)
		}
	}
	// The mover stays live after the retry delay reaches the one-hour cap.
	closeBackend(t, db, "spent")
	for i := 0; i < 4; i++ {
		probeEvent(t, db, "spent", int64(3000+i), transient)
	}
	if a := readClosed(t, path)[Closed+":spent"]; a.Phase != PhaseBackoff || a.Mover != "drain" || !strings.Contains(a.Command, "20:00:03") {
		t.Errorf("capped backoff: %+v", a)
	}
}

func TestReopeningReviewBackendClearsBothAlarmsAndKeepsTheLane(t *testing.T) {
	path, db := closedMoverFixture(t)
	closeBackend(t, db, "judge")
	for _, q := range []string{
		`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (999, 'drain.candidate', 'run', 'cand', '{"item_id":"judged","run_id":"cand","lane_id":"lane-2"}')`,
		`INSERT INTO items VALUES ('judged', 'in-progress')`,
		`INSERT INTO dispatches VALUES ('judged', 'lane-2', 'cand', 'review', 'hold', 'backend-closed', 'judge', 3000)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	got := readClosed(t, path)
	j, ok := got[Judge+":judge"]
	if !ok || got[Closed+":judge"].Phase != PhaseProbeOwed || j.Mover != "drain" || j.Phase != PhaseProbeOwed || len(j.Lanes) != 1 || j.Lanes[0] != "lane-2" {
		t.Fatalf("closed review backend: %+v", got)
	}
	probeEvent(t, db, "judge", 4000, `{"success":true,"actor":"drain","trigger":"closing-outcome","inputs_digest":"d1"}`)
	if got := readClosed(t, path); len(got) != 0 {
		t.Fatalf("reopened backend still alarms: %+v", got)
	}
	var lane string
	if err := db.QueryRow(`SELECT lane_id FROM dispatches WHERE item_id='judged'`).Scan(&lane); err != nil || lane != "lane-2" {
		t.Fatalf("candidate lane = %q, %v", lane, err)
	}
}
