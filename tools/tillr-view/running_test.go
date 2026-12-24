package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestRunningCapacityIsReportedByRole(t *testing.T) {
	h := newRunningHarness(t)
	db, err := sql.Open("sqlite", "file:"+h.store+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if _, err := db.Exec(`DELETE FROM lanes; DELETE FROM runs WHERE state='running'`); err != nil {
		t.Fatal(err)
	}
	roles := []struct {
		laneID  string
		itemID  string
		express bool
	}{
		{"lane-1", "item-cap-1", false},
		{"lane-2", "item-cap-2", false},
		{"lane-3", "item-cap-3", false},
		{"lane-4", "item-cap-4", false},
		{"express-1", "item-cap-express", true},
		{"triage-1", "item-cap-triage", false},
	}
	for _, role := range roles {
		if _, err := db.Exec(`INSERT INTO items(item_id,title,state,updated_at,express) VALUES(?,?, 'in-queue',1000,?)`, role.itemID, role.itemID, role.express); err != nil {
			t.Fatal(err)
		}
		runID := "run-" + role.laneID
		if _, err := db.Exec(`INSERT INTO lanes(lane_id,state,run_id,leased_until) VALUES(?, 'leased', ?, ?)`, role.laneID, runID, h.now.Add(time.Minute).UnixMilli()); err != nil {
			t.Fatal(err)
		}
		allocation, err := json.Marshal(map[string]any{
			"run_id": runID, "item_id": role.itemID, "lane_id": role.laneID,
			"backend": "pi", "started_at": h.now.Add(-time.Minute).Format(time.RFC3339),
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES(?, 'run.allocate', 'run', ?, ?)`, h.now.UnixMilli(), runID, allocation); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS drain_runtime_config (key TEXT PRIMARY KEY, value_json TEXT NOT NULL, source TEXT NOT NULL, updated_at INTEGER NOT NULL, updated_by TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT OR REPLACE INTO drain_runtime_config(key,value_json,source,updated_at,updated_by) VALUES
		('ordinary_lanes','4','operator',?, 'owner'),
		('express_lanes','1','operator',?, 'owner')`, h.now.UnixMilli(), h.now.UnixMilli()); err != nil {
		t.Fatal(err)
	}

	payload, err := readRunning(context.Background(), h.store, h.loopDir, h.laneRoot, h.now)
	if err != nil {
		t.Fatalf("readRunning: %v", err)
	}
	var out bytes.Buffer
	renderRunning(&out, payload)
	text := out.String()
	for _, want := range []string{"ordinary 4/4", "express 1/1", "triage 1"} {
		if !strings.Contains(text, want) {
			t.Errorf("capacity output missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "6/4") {
		t.Fatalf("ordinary, express and triage capacity was combined:\n%s", text)
	}
}

func TestStatuslineUsesConfiguredExpressTargetWhileIdle(t *testing.T) {
	h := newRunningHarness(t)
	db, err := sql.Open("sqlite", "file:"+h.store+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS drain_runtime_config (key TEXT PRIMARY KEY, value_json TEXT NOT NULL, source TEXT NOT NULL, updated_at INTEGER NOT NULL, updated_by TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT OR REPLACE INTO drain_runtime_config(key,value_json,source,updated_at,updated_by) VALUES('express_lanes','2','operator',?,'owner')`, h.now.UnixMilli()); err != nil {
		t.Fatal(err)
	}

	status, err := readStatusline(context.Background(), h.store, h.loopDir, h.laneRoot, "", h.now, 0)
	if err != nil {
		t.Fatal(err)
	}
	if status.ExpressRunningLanes != 0 || status.ExpressTargetLanes != 2 {
		t.Fatalf("statusline express capacity = %d/%d, want 0/2", status.ExpressRunningLanes, status.ExpressTargetLanes)
	}
	if !strings.Contains(status.Text, "0/2 express") {
		t.Fatalf("statusline text does not retain the saved express target: %q", status.Text)
	}
}

func TestRunningSeparatesExaminationsFromWorkerCapacityAndStatusline(t *testing.T) {
	h := newRunningHarness(t)
	db, err := sql.Open("sqlite", "file:"+h.store+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if _, err := db.Exec(`INSERT INTO lanes(lane_id,state,run_id,leased_until) VALUES
		('lane-3','leased',NULL,NULL),
		('lane-4','leased',NULL,NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS drain_runtime_config (key TEXT PRIMARY KEY, value_json TEXT NOT NULL, source TEXT NOT NULL, updated_at INTEGER NOT NULL, updated_by TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT OR REPLACE INTO drain_runtime_config(key,value_json,source,updated_at,updated_by) VALUES('ordinary_lanes','4','operator',?,'owner')`, h.now.UnixMilli()); err != nil {
		t.Fatal(err)
	}

	payload, err := readRunning(context.Background(), h.store, h.loopDir, h.laneRoot, h.now)
	if err != nil {
		t.Fatal(err)
	}
	if payload.Lanes.Ordinary.Leased != 1 || payload.Lanes.Examinations != 2 {
		t.Fatalf("running capacity = %+v, want 1 ordinary worker and 2 examinations", payload.Lanes)
	}

	status, err := readStatusline(context.Background(), h.store, h.loopDir, h.laneRoot, "", h.now, 0)
	if err != nil {
		t.Fatal(err)
	}
	if status.RunningLanes != 1 || status.TargetLanes != 4 {
		t.Fatalf("statusline capacity = %d/%d, want 1/4", status.RunningLanes, status.TargetLanes)
	}
}

func TestRunningHealthySessionLabelsPriorRepeatedStopsHistorical(t *testing.T) {
	t.Run("fresh heartbeat while idle", func(t *testing.T) {
		h := newRunningHarness(t)
		currentNow := h.now.Add(time.Hour)
		startedAt := currentNow.Add(-2*time.Minute - 55*time.Second)
		lastCrashAt := startedAt.Add(-time.Second)
		for i := 0; i < 5; i++ {
			writeRepeatedLoopRecord(t, h.loopDir, fmt.Sprintf("drain-%d-%d.json", i+1, i+1), "fault", "old loop crashed", "item-old", "land", lastCrashAt.Add(-time.Duration(4-i)*time.Second))
		}

		db, err := sql.Open("sqlite", "file:"+h.store+"?_pragma=busy_timeout(5000)")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`UPDATE lanes SET state='idle', run_id=NULL, leased_until=NULL;
			INSERT INTO drain_sessions(session_id,started_at,refreshed_at,next_pass_at,ended_at) VALUES('sess-current',?,?,?,NULL)`, startedAt.UnixMilli(), currentNow.Add(-303*time.Millisecond).UnixMilli(), currentNow.Add(30*time.Second).UnixMilli()); err != nil {
			db.Close()
			t.Fatal(err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}

		payload, err := readRunning(context.Background(), h.store, h.loopDir, h.laneRoot, currentNow)
		if err != nil {
			t.Fatalf("readRunning: %v", err)
		}
		if !payload.Loop.Active || len(payload.Active) != 0 || payload.Lanes.Examinations != 0 {
			t.Fatalf("fixture is not a healthy idle session: loop=%+v active=%d examinations=%d", payload.Loop, len(payload.Active), payload.Lanes.Examinations)
		}
		if payload.Loop.RepeatedStop == nil || payload.Loop.RepeatedStop.Count != 5 {
			t.Fatalf("prior exit count = %+v, want five", payload.Loop.RepeatedStop)
		}
		if !payload.Loop.RepeatedStopHistorical {
			t.Fatalf("prior exits are not marked historical: %+v", payload.Loop)
		}
		var out bytes.Buffer
		renderRunning(&out, payload)
		text := out.String()
		if !strings.Contains(text, "historical loop exits") {
			t.Fatalf("prior exits are not labeled historical:\n%s", text)
		}
		if strings.Contains(text, "stuck drain") {
			t.Fatalf("healthy idle session was marked stuck by prior session exits:\n%s", text)
		}
		if strings.Contains(text, "restarts with tillr-drain loop") {
			t.Fatalf("healthy idle session was told to restart:\n%s", text)
		}
	})

	t.Run("fresh heartbeat with examinations", func(t *testing.T) {
		h := newRunningHarness(t)
		currentNow := h.now.Add(time.Hour)
		startedAt := currentNow.Add(-2*time.Minute - 55*time.Second)
		lastCrashAt := startedAt.Add(-time.Second)
		for i := 0; i < 5; i++ {
			writeRepeatedLoopRecord(t, h.loopDir, fmt.Sprintf("drain-%d-%d.json", i+1, i+1), "fault", "old loop crashed", "item-old", "land", lastCrashAt.Add(-time.Duration(4-i)*time.Second))
		}

		db, err := sql.Open("sqlite", "file:"+h.store+"?_pragma=busy_timeout(5000)")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`UPDATE lanes SET state='idle', run_id=NULL, leased_until=NULL;
			INSERT INTO lanes(lane_id,state,run_id,leased_until) VALUES('lane-3','leased',NULL,NULL),('lane-4','leased',NULL,NULL);
			INSERT INTO drain_sessions(session_id,started_at,refreshed_at,next_pass_at,ended_at) VALUES('sess-current',?,?,?,NULL)`, startedAt.UnixMilli(), currentNow.UnixMilli()-500, currentNow.UnixMilli()+30_000); err != nil {
			db.Close()
			t.Fatal(err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}

		payload, err := readRunning(context.Background(), h.store, h.loopDir, h.laneRoot, currentNow)
		if err != nil {
			t.Fatalf("readRunning: %v", err)
		}
		if !payload.Loop.Active || len(payload.Active) != 0 || payload.Lanes.Examinations != 2 {
			t.Fatalf("fixture is not a healthy examination-only session: loop=%+v active=%d examinations=%d", payload.Loop, len(payload.Active), payload.Lanes.Examinations)
		}
		if payload.Loop.RepeatedStop == nil || payload.Loop.RepeatedStop.Count != 5 {
			t.Fatalf("prior exit count = %+v, want five", payload.Loop.RepeatedStop)
		}
		if !payload.Loop.RepeatedStopHistorical {
			t.Fatalf("prior exits are not marked historical: %+v", payload.Loop)
		}
		var out bytes.Buffer
		renderRunning(&out, payload)
		text := out.String()
		if !strings.Contains(text, "historical loop exits") {
			t.Fatalf("prior exits are not labeled historical:\n%s", text)
		}
		if strings.Contains(text, "stuck drain") {
			t.Fatalf("healthy current session was marked stuck by prior session exits:\n%s", text)
		}
		if strings.Contains(text, "restarts with tillr-drain loop") {
			t.Fatalf("healthy current session was told to restart:\n%s", text)
		}
	})

	for _, tc := range []struct {
		name            string
		active          bool
		crashDuringRun  bool
		heartbeatOffset time.Duration
	}{
		{name: "stalled session", active: false, heartbeatOffset: -10 * time.Second},
		{name: "repeated stops in current session", active: true, crashDuringRun: true, heartbeatOffset: -500 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newRunningHarness(t)
			currentNow := h.now.Add(time.Hour)
			startedAt := currentNow.Add(-3 * time.Minute)
			firstCrashAt := startedAt.Add(-time.Second)
			if tc.crashDuringRun {
				firstCrashAt = startedAt.Add(time.Second)
			}
			writeRepeatedLoopRecord(t, h.loopDir, "drain-1-1.json", "fault", "loop still crashing", "item-old", "land", firstCrashAt)
			writeRepeatedLoopRecord(t, h.loopDir, "drain-2-2.json", "fault", "loop still crashing", "item-old", "land", firstCrashAt.Add(time.Second))

			db, err := sql.Open("sqlite", "file:"+h.store+"?_pragma=busy_timeout(5000)")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`INSERT INTO drain_sessions(session_id,started_at,refreshed_at,next_pass_at,ended_at) VALUES('sess-current',?,?,?,NULL)`, startedAt.UnixMilli(), currentNow.Add(tc.heartbeatOffset).UnixMilli(), currentNow.Add(tc.heartbeatOffset).UnixMilli()); err != nil {
				db.Close()
				t.Fatal(err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}

			payload, err := readRunning(context.Background(), h.store, h.loopDir, h.laneRoot, currentNow)
			if err != nil {
				t.Fatalf("readRunning: %v", err)
			}
			if payload.Loop.Active != tc.active {
				t.Fatalf("loop active = %v, want %v: %+v", payload.Loop.Active, tc.active, payload.Loop)
			}
			var out bytes.Buffer
			renderRunning(&out, payload)
			text := out.String()
			if payload.Loop.RepeatedStopHistorical || !strings.Contains(text, "stuck drain") || !strings.Contains(text, "restarts with tillr-drain loop") {
				t.Fatalf("stalled/current-session repeated exits were not warned as stuck:\n%s\nloop: %+v", text, payload.Loop)
			}
		})
	}
}
