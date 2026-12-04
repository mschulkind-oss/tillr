package main

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/alarms"
	item "github.com/mschulkind-oss/tillr-item/itemmeta"
)

func TestWaitingBackendClosedNamesBackendAndReopeningMover(t *testing.T) {
	h := newServeHarness(t)
	db, err := sql.Open("sqlite", "file:"+h.store)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	h.seed(item.SeedItem{ItemID: "item-backend", Title: "backend wait", State: "in-queue", UpdatedAt: 1000})
	for _, q := range []string{
		`ALTER TABLE dispatches ADD COLUMN deferred_by TEXT`,
		`DELETE FROM dispatches`,
		`INSERT INTO dispatches(decision_id,item_id,action,reason,dispatched_at,deferred_by) VALUES ('closed-backend','item-backend','hold','backend-closed',1000,'fixture')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := readWaiting(context.Background(), h.store, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.ItemID == "item-backend" {
			if row.Class != "alarm" || row.Where != "queue" || !strings.HasPrefix(row.Mover, "drain; ") || !strings.Contains(row.Mover, "fixture") || strings.Contains(row.Mover, "operator") {
				t.Fatalf("hold lacks mover: %+v", row)
			}
			return
		}
	}
	t.Fatal("missing held item")
}

// Each phase of a closed backend's mover reaches the waiting rows: the alarm row and
// the held item both name the projected mover and the latest probe status.
func TestAlarmWaitingRowsProjectEachMoverPhase(t *testing.T) {
	fail := &alarms.ProbeStatus{Trigger: "closing-outcome", At: "2026-12-04 08:00:00 EST", Summary: "invalid api key [redacted]"}
	for _, tc := range []struct {
		phase, mover, command string
		probe                 *alarms.ProbeStatus
		want                  string
	}{
		{alarms.PhaseProbeOwed, "drain", "the loop's probe", nil, "drain; the loop's probe"},
		{alarms.PhaseBackoff, "drain", "the loop's probe", fail, "drain; the loop's probe (last probe failed"},
		{alarms.PhaseTriage, "triage", "the triage seat", fail, "triage; the triage seat (last probe failed"},
		{alarms.PhaseRepair, "drain; item-fix", "item-fix to land", fail, "drain; item-fix; item-fix to land"},
		{alarms.PhaseEscalated, "operator-session", "rotate the key", fail, "operator-session; rotate the key (last probe failed 2026-12-04 08:00:00 EST (closing-outcome): invalid api key [redacted])"},
		{alarms.PhaseEscalated, "owner", "spend more?", fail, "owner; spend more?"},
	} {
		a := alarms.Alarm{Kind: alarms.Closed, Backend: "b", Items: []string{"held"}, Phase: tc.phase, Mover: tc.mover, Command: tc.command, Probe: tc.probe}
		rows := alarmWaitingRows([]alarms.Alarm{a}, []waitingRow{{ItemID: "held", Why: alarms.Closed, Mover: "stale"}})
		if len(rows) != 2 || !strings.HasPrefix(rows[0].Mover, tc.want) || !strings.HasPrefix(rows[1].Mover, tc.want) || rows[1].Alarm == nil || rows[1].Alarm.Phase != tc.phase {
			t.Errorf("%s: rows = %+v, want mover %q", tc.phase, rows, tc.want)
		}
		if tc.probe != nil && !strings.Contains(rows[0].Mover, "invalid api key [redacted]") {
			t.Errorf("%s: mover lacks the redacted probe summary: %s", tc.phase, rows[0].Mover)
		}
	}
}
