package alarms

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/quota"
	"github.com/mschulkind-oss/tillr/store"
)

func TestQuotaAlarmTracksReadingAtObservationTime(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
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
	defer db.Close()
	if _, err := db.Exec(quota.DDL); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 7, 4, 12, 0, 0, 0, time.UTC)
	policy := &Policy{Since: at, Backends: map[string]Backend{"pi": {Quota: []string{"probe"}, Reserve: 0.1}}}
	read := func(clock time.Time, want string) {
		t.Helper()
		s, err := store.OpenRead(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			active, err := Read(r, clock, policy)
			if err != nil {
				return err
			}
			if want == "" {
				if len(active) != 0 {
					t.Fatalf("unexpected active alarms: %+v", active)
				}
			} else if len(active) != 1 || active[0].Kind != Window || !strings.Contains(active[0].Cause, want) || active[0].Since != "2026-07-04 08:00:00 EDT" {
				t.Fatalf("expected quota alarm %q: %+v", want, active)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	reading := func(windows, diagnostic string) {
		t.Helper()
		if _, err := db.Exec(`INSERT OR REPLACE INTO backend_quota VALUES ('pi','["probe"]',?,0.1,?,?)`, at.UnixMilli(), windows, diagnostic); err != nil {
			t.Fatal(err)
		}
	}
	read(at, "no quota reading recorded")
	reading(`[]`, "service returned 503")
	read(at, "service returned 503")
	reading(`[{"kind":"day","fraction":0.95,"reset_at":"2026-07-04T12:00:30Z"}]`, "")
	read(at, "day quota usage")
	read(at.Add(30*time.Second), "predates the provider reset")
	reading(`[{"kind":"day","fraction":0.1}]`, "")
	read(at, "")
	read(at.Add(quota.ProbeInterval+time.Second), "quota reading is stale")
}

func TestPostGateReviewQuotaWindowCreatesReviewSeatAttribution(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "review-quota.db")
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
	defer db.Close()
	for _, ddl := range []string{
		`CREATE TABLE backend_windows (backend TEXT, kind TEXT, fraction REAL, status TEXT, reset_at INTEGER, run_id TEXT, closure_state TEXT, window_gen INTEGER)`,
		`CREATE TABLE items (item_id TEXT, state TEXT)`,
		`CREATE TABLE dispatches (item_id TEXT, lane_id TEXT, run_id TEXT, seat TEXT, action TEXT, reason TEXT, deferred_by TEXT, dispatched_at INTEGER)`,
		`CREATE TABLE quota_pauses (run_id TEXT, item_id TEXT, lane_id TEXT, backend TEXT, state TEXT, paused_at INTEGER)`,
		`CREATE TABLE lanes (lane_id TEXT, run_id TEXT)`,
	} {
		if _, err := db.Exec(ddl); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO backend_windows (backend,kind,fraction,status,reset_at,run_id,closure_state,window_gen) VALUES ('claude-build','seven_day',1,'rejected',9999999999999,'review-run','closed',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO events (ts,kind,object_type,object_id,payload) VALUES (1,'drain.judge.request','run','review-run','{"item_id":"item-a","seat":"review","request":{"lane_id":"lane-a"},"post_gate_reader":"landing"}')`); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO items (item_id,state) VALUES ('item-a','in-queue'),('item-expired','in-queue'),('item-closed','done')`,
		`INSERT INTO backend_windows (backend,kind,fraction,status,reset_at,run_id,closure_state,window_gen) VALUES ('expired','seven_day',1,'rejected',999,'expired-run','closed',1)`,
		`INSERT INTO events (ts,kind,object_type,object_id,payload) VALUES (3,'drain.judge.request','run','expired-run','{"item_id":"item-expired","seat":"review","request":{"lane_id":"lane-expired"},"post_gate_reader":"landing"}')`,
		`INSERT INTO backend_windows (backend,kind,fraction,status,reset_at,run_id,closure_state,window_gen) VALUES ('claude-build','seven_day',1,'rejected',9999999999999,'closed-run','closed',1)`,
		`INSERT INTO events (ts,kind,object_type,object_id,payload) VALUES (2,'drain.judge.request','run','closed-run','{"item_id":"item-closed","seat":"compliance","request":{"lane_id":"lane-c"},"post_gate_reader":"compliance"}')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	s, err = store.OpenRead(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		holds, err := readHolds(r, time.UnixMilli(1000))
		if err != nil {
			return err
		}
		found := false
		for _, h := range holds {
			if h.Item == "item-closed" || h.Item == "item-expired" {
				t.Fatalf("ineligible item held by a quota window: %+v", h)
			}
			found = found || (h.Item == "item-a" && h.Backends == "claude-build" && h.Reason == Window && h.Judge && h.Lane == "lane-a")
		}
		if !found {
			t.Fatalf("review quota hold missing from alarm attribution: %+v", holds)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestInfrastructureAndReadHoldsScopedToOpenItems(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "alarms-scoped.db")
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
	defer db.Close()

	for _, ddl := range []string{
		`CREATE TABLE backend_outcomes (terminal_seq INTEGER PRIMARY KEY, class TEXT NOT NULL, closes INTEGER NOT NULL)`,
		`CREATE TABLE items (item_id TEXT PRIMARY KEY, state TEXT NOT NULL)`,
		`CREATE TABLE dispatches (item_id TEXT NOT NULL, lane_id TEXT, run_id TEXT, seat TEXT, action TEXT NOT NULL, reason TEXT NOT NULL, deferred_by TEXT, dispatched_at INTEGER NOT NULL)`,
	} {
		if _, err := db.Exec(ddl); err != nil {
			t.Fatal(err)
		}
	}

	// Backend "alpha": closed with no superseding event -> alarm active.
	if _, err := db.Exec(`INSERT INTO events (seq, ts, kind, object_type, object_id, payload) VALUES
		(1, 1000, 'run.finish', 'run', 'run-alpha', '{"backend":"alpha","run_id":"run-alpha","state":"failed","exit_code":1,"stderr_tail":"tls failed"}'),
		(2, 1001, 'drain.backend-outcome', 'backend', 'alpha', '{"terminal_seq":1,"cause":"alpha outage"}')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO backend_outcomes (terminal_seq, class, closes) VALUES (1, 'infrastructure', 1)`); err != nil {
		t.Fatal(err)
	}

	// Backend "beta": closed, then superseded by a successful probe -> no alarm.
	if _, err := db.Exec(`INSERT INTO events (seq, ts, kind, object_type, object_id, payload) VALUES
		(3, 1002, 'run.finish', 'run', 'run-beta', '{"backend":"beta","run_id":"run-beta","state":"failed","exit_code":1}'),
		(4, 1003, 'drain.backend-probe', 'backend', 'beta', '{"success":1}')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO backend_outcomes (terminal_seq, class, closes) VALUES (3, 'infrastructure', 1)`); err != nil {
		t.Fatal(err)
	}

	// Backend "gamma": closed, then superseded by a later non-infrastructure run.finish -> no alarm.
	if _, err := db.Exec(`INSERT INTO events (seq, ts, kind, object_type, object_id, payload) VALUES
		(5, 1004, 'run.finish', 'run', 'run-gamma-1', '{"backend":"gamma","run_id":"run-gamma-1","state":"failed","exit_code":1}'),
		(6, 1005, 'run.finish', 'run', 'run-gamma-2', '{"backend":"gamma","run_id":"run-gamma-2","state":"finished","exit_code":0}')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO backend_outcomes (terminal_seq, class, closes) VALUES (5, 'infrastructure', 1), (6, 'ok', 0)`); err != nil {
		t.Fatal(err)
	}

	// Backend "delta": closed, then followed by a non-closing infrastructure outcome -> alarm stays active.
	if _, err := db.Exec(`INSERT INTO events (seq, ts, kind, object_type, object_id, payload) VALUES
		(7, 1006, 'run.finish', 'run', 'run-delta-1', '{"backend":"delta","run_id":"run-delta-1","state":"failed","exit_code":1}'),
		(8, 1007, 'run.finish', 'run', 'run-delta-2', '{"backend":"delta","run_id":"run-delta-2","state":"exited","exit_code":1}')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO backend_outcomes (terminal_seq, class, closes) VALUES (7, 'infrastructure', 1), (8, 'infrastructure', 0)`); err != nil {
		t.Fatal(err)
	}

	// Items and dispatches: only open items should appear in readHolds.
	if _, err := db.Exec(`INSERT INTO items (item_id, state) VALUES ('item-open', 'in-queue'), ('item-done', 'done')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO dispatches (item_id, lane_id, run_id, seat, action, reason, deferred_by, dispatched_at) VALUES
		('item-open', 'lane-1', 'run-open', 'build', 'hold', 'backend-closed', 'alpha', 2000),
		('item-done', 'lane-2', 'run-done', 'build', 'hold', 'backend-closed', 'alpha', 2000)`); err != nil {
		t.Fatal(err)
	}

	ro, err := store.OpenRead(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()

	if err := ro.ReadTx(ctx, func(r *store.Reader) error {
		stored, err := ReadStored(r)
		if err != nil {
			return err
		}
		if len(stored.infra) != 2 || stored.infra[0].Backend != "alpha" || stored.infra[0].Cause != "alpha outage" || stored.infra[1].Backend != "delta" {
			t.Fatalf("infra alarms = %+v, want alpha and delta", stored.infra)
		}
		if len(stored.holds) != 1 || stored.holds[0].Item != "item-open" {
			t.Fatalf("stored holds = %+v, want only item-open", stored.holds)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestQuotaAlarmsIgnoreClosedInactiveProfileAndKeepProbeErrors(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "alarms-profile.db")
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
	defer db.Close()

	if _, err := db.Exec(`CREATE TABLE backend_quota (backend TEXT PRIMARY KEY, command TEXT NOT NULL, observed_at INTEGER NOT NULL, reserve REAL NOT NULL, windows TEXT NOT NULL, error TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE backend_windows (backend TEXT NOT NULL, kind TEXT NOT NULL, run_id TEXT NOT NULL, fraction REAL NOT NULL, reset_at INTEGER NOT NULL, PRIMARY KEY (backend, kind))`); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 11, 27, 18, 0, 0, 0, time.UTC)
	reset := at.Add(2 * time.Hour)
	closedWin, _ := json.Marshal([]map[string]any{{"kind": "five_hour", "fraction": 0.9, "reset_at": reset.Format(time.RFC3339)}})
	openWin, _ := json.Marshal([]map[string]any{{"kind": "five_hour", "fraction": 0.1, "reset_at": reset.Format(time.RFC3339)}})

	// Inactive profile backend "claude" is quota-closed (both backend_quota and backend_windows),
	// while active profile backend "copilot" is open -> NO alarm.
	if _, err := db.Exec(`INSERT INTO backend_quota VALUES ('claude','["probe-claude"]',?,0.2,?,'')`, at.UnixMilli(), string(closedWin)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO backend_windows VALUES ('claude','five_hour','run-1',0.9,?)`, reset.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO backend_quota VALUES ('copilot','["probe-copilot"]',?,0.2,?,'')`, at.UnixMilli(), string(openWin)); err != nil {
		t.Fatal(err)
	}

	ro, err := store.OpenRead(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()

	activeFallback := &Policy{
		Since:    at,
		Backends: map[string]Backend{"copilot": {Quota: []string{"probe-copilot"}, Reserve: 0.2}},
	}
	if err := ro.ReadTx(ctx, func(r *store.Reader) error {
		got, err := Read(r, at, activeFallback)
		if err != nil {
			return err
		}
		if len(got) != 0 {
			t.Fatalf("inactive profile closed quota should not alarm, got: %+v", got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// All profiles closed (index 0 "claude" kept in force) -> alarm on "claude".
	allClosedPolicy := &Policy{
		Since:    at,
		Backends: map[string]Backend{"claude": {Quota: []string{"probe-claude"}, Reserve: 0.2}},
	}
	if err := ro.ReadTx(ctx, func(r *store.Reader) error {
		got, err := Read(r, at, allClosedPolicy)
		if err != nil {
			return err
		}
		if len(got) != 1 || got[0].Kind != Window || got[0].Backend != "claude" {
			t.Fatalf("all profiles closed should alarm on active backend claude, got: %+v", got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Probe error on inactive profile backend "claude" -> MUST alarm even when fallback "copilot" is active.
	if _, err := db.Exec(`UPDATE backend_quota SET error='auth expired', windows='[]' WHERE backend='claude'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DELETE FROM backend_windows WHERE backend='claude'`); err != nil {
		t.Fatal(err)
	}
	if err := ro.ReadTx(ctx, func(r *store.Reader) error {
		got, err := Read(r, at, activeFallback)
		if err != nil {
			return err
		}
		if len(got) != 1 || got[0].Kind != Window || got[0].Backend != "claude" || !strings.Contains(got[0].Cause, "auth expired") {
			t.Fatalf("probe error on inactive profile should alarm, got: %+v", got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestBackendClosedAlarmIgnoredWhenDroppedFromPolicy(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "alarms-dropped.db")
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
	defer db.Close()

	if _, err := db.Exec(`CREATE TABLE backend_outcomes (terminal_seq INTEGER PRIMARY KEY, class TEXT NOT NULL, closes INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO events (seq, ts, kind, object_type, object_id, payload) VALUES (1, 1000, 'run.finish', 'run', 'run-1', '{"backend":"pi-build","run_id":"run-1","state":"exited","exit_code":1}')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO backend_outcomes (terminal_seq, class, closes) VALUES (1, 'infrastructure', 1)`); err != nil {
		t.Fatal(err)
	}

	ro, err := store.OpenRead(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()

	at := time.Date(2026, 12, 17, 6, 0, 0, 0, time.UTC)
	if err := ro.ReadTx(ctx, func(r *store.Reader) error {
		// With nil policy or a policy containing pi-build, the alarm is active.
		gotNil, err := Read(r, at, nil)
		if err != nil {
			return err
		}
		if len(gotNil) != 1 || gotNil[0].Kind != Closed || gotNil[0].Backend != "pi-build" {
			t.Fatalf("nil policy alarms = %+v, want backend-closed for pi-build", gotNil)
		}

		// After switching to a policy that drops pi-build (only agy + agy-build),
		// the stale backend-closed alarm for pi-build must not be reported.
		switched := &Policy{
			Since: at,
			Backends: map[string]Backend{
				"agy":       {Reserve: 0.1},
				"agy-build": {Reserve: 0.1},
			},
		}
		gotSwitched, err := Read(r, at, switched)
		if err != nil {
			return err
		}
		if len(gotSwitched) != 0 {
			t.Fatalf("switched policy alarms = %+v, want none when pi-build is dropped", gotSwitched)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestDiskBudgetDeadlockAlarm(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "alarms-disk-deadlock.db")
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
	defer db.Close()

	if _, err := db.Exec(`INSERT INTO events (seq, ts, kind, object_type, object_id, payload) VALUES (1, 1000, 'drain.worktree-budget-overshoot', 'loop', 'loop', '{"total_bytes":26000000000,"disk_budget_bytes":24000000000,"holding_new_worktrees":true}')`); err != nil {
		t.Fatal(err)
	}
	ro, err := store.OpenRead(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()

	at := time.Date(2026, 12, 30, 4, 0, 0, 0, time.UTC)
	if err := ro.ReadTx(ctx, func(r *store.Reader) error {
		got, err := Read(r, at, nil)
		if err != nil {
			return err
		}
		if len(got) != 1 || got[0].Kind != DiskBudgetDeadlockAlarm {
			t.Fatalf("alarms = %+v, want %s", got, DiskBudgetDeadlockAlarm)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := db.Exec(`INSERT INTO events (seq, ts, kind, object_type, object_id, payload) VALUES (2, 2000, 'drain.worktree-budget-overshoot-cleared', 'loop', 'loop', '{"total_bytes":1000,"disk_budget_bytes":24000000000}')`); err != nil {
		t.Fatal(err)
	}
	if err := ro.ReadTx(ctx, func(r *store.Reader) error {
		got, err := Read(r, at, nil)
		if err != nil {
			return err
		}
		if len(got) != 0 {
			t.Fatalf("alarms after clear = %+v, want none", got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
