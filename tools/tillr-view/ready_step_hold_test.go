package main

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	item "github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr/store"
)

func createReadyStepHoldsTable(t *testing.T, h *serveHarness) {
	t.Helper()
	h.exec(`CREATE TABLE IF NOT EXISTS ready_step_holds (
		item_id TEXT PRIMARY KEY,
		run_id TEXT NOT NULL DEFAULT '',
		node TEXT NOT NULL DEFAULT '',
		seat TEXT NOT NULL DEFAULT '',
		reason TEXT NOT NULL,
		deferred_by TEXT NOT NULL DEFAULT '',
		contended_paths_json TEXT NOT NULL DEFAULT '[]',
		first_held_at INTEGER NOT NULL,
		last_pass_id TEXT NOT NULL DEFAULT ''
	)`)
}

func TestWaitingReadyStepHoldAndDegradation(t *testing.T) {
	h := newServeHarness(t)
	createReadyStepHoldsTable(t, h)
	h.exec(`DELETE FROM dispatches`)
	h.seed(item.SeedItem{ItemID: "ready-item", Title: "ready item", State: "in-queue"})

	t0 := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(2 * time.Minute)
	h.exec(`INSERT INTO events(kind,object_type,object_id,payload,ts) VALUES
		('drain.ready-step-held','item','ready-item','{"item_id":"ready-item","node":"work","seat":"build","backend":"pi","reason":"backend-window","deferred_by":"pi","pass_id":"pass-1"}',?),
		('drain.ready-step-held','item','ready-item','{"item_id":"ready-item","node":"work","seat":"build","backend":"pi","reason":"shared-path-held","deferred_by":"item-holder","contended_paths":["tools/a.go","tools/b.go"],"pass_id":"pass-2"}',?)`,
		t0.UnixMilli(), t1.UnixMilli(),
	)
	h.exec(`INSERT INTO ready_step_holds(item_id,run_id,node,seat,reason,deferred_by,contended_paths_json,first_held_at,last_pass_id) VALUES('ready-item','','work','build','shared-path-held','item-holder','["tools/a.go","tools/b.go"]',?,'pass-2')`,
		t0.UnixMilli(),
	)

	var headBefore int64
	sr, err := store.OpenRead(context.Background(), h.store)
	if err != nil {
		t.Fatalf("open read: %v", err)
	}
	if err := sr.ReadTx(context.Background(), func(r *store.Reader) error {
		var err error
		headBefore, err = r.EventHeadSeq()
		return err
	}); err != nil {
		sr.Close()
		t.Fatalf("headBefore: %v", err)
	}
	sr.Close()

	now := t0.Add(5 * time.Minute)
	status, body, raw := h.get("/api/v1/waiting?now=" + now.Format(time.RFC3339))
	if status != http.StatusOK {
		t.Fatalf("%d: %s", status, raw)
	}
	var found map[string]any
	for _, v := range body["data"].([]any) {
		row := v.(map[string]any)
		if row["item_id"] == "ready-item" {
			found = row
			break
		}
	}
	if found == nil {
		t.Fatalf("ready-item missing from waiting payload: %s", raw)
	}
	if found["why"] != "shared-path-held: item-holder holds tools/a.go, tools/b.go" {
		t.Fatalf("why = %v", found["why"])
	}
	if found["mover"] != "drain; item-holder" {
		t.Fatalf("mover = %v", found["mover"])
	}
	if found["since"] != t0.Format(time.RFC3339) || found["waited"] != "5m0s" {
		t.Fatalf("since=%v waited=%v", found["since"], found["waited"])
	}
	holdMap, ok := found["ready_step_hold"].(map[string]any)
	if !ok || holdMap["reason"] != "shared-path-held" || holdMap["deferred_by"] != "item-holder" {
		t.Fatalf("ready_step_hold = %v", found["ready_step_hold"])
	}
	trs, ok := found["ready_step_transitions"].([]any)
	if !ok || len(trs) != 2 {
		t.Fatalf("ready_step_transitions = %v", found["ready_step_transitions"])
	}

	// Verify readWaitingAt + printWaitingWithQuiet text rendering.
	rows, err := readWaitingAt(context.Background(), h.store, nil, now)
	if err != nil {
		t.Fatalf("readWaitingAt: %v", err)
	}
	var buf bytes.Buffer
	if err := printWaitingWithQuiet(&buf, rows, waitingQuietState{}); err != nil {
		t.Fatalf("printWaitingWithQuiet: %v", err)
	}
	text := buf.String()
	if !strings.Contains(text, "shared-path-held: item-holder holds tools/a.go, tools/b.go (waited 5m0s)") {
		t.Fatalf("waiting text output missing ready-step hold details:\n%s", text)
	}

	// Verify zero store mutations on read faces.
	sr2, err := store.OpenRead(context.Background(), h.store)
	if err != nil {
		t.Fatalf("open read after: %v", err)
	}
	var headAfter int64
	if err := sr2.ReadTx(context.Background(), func(r *store.Reader) error {
		var err error
		headAfter, err = r.EventHeadSeq()
		return err
	}); err != nil {
		sr2.Close()
		t.Fatalf("headAfter: %v", err)
	}
	sr2.Close()
	if headAfter != headBefore {
		t.Fatalf("read face mutated store: headBefore=%d headAfter=%d", headBefore, headAfter)
	}

	// Missing-table degradation on older store lacking ready_step_holds.
	h.exec(`DROP TABLE ready_step_holds`)
	status, body, raw = h.get("/api/v1/waiting?now=" + now.Format(time.RFC3339))
	if status != http.StatusOK {
		t.Fatalf("degraded waiting status %d: %s", status, raw)
	}
	var degraded map[string]any
	for _, v := range body["data"].([]any) {
		row := v.(map[string]any)
		if row["item_id"] == "ready-item" {
			degraded = row
			break
		}
	}
	if degraded == nil {
		t.Fatalf("ready-item missing after table drop")
	}
	if _, hasHold := degraded["ready_step_hold"]; hasHold {
		t.Fatalf("expected ready_step_hold absent when table missing: %v", degraded)
	}
	if trs, ok := degraded["ready_step_transitions"].([]any); !ok || len(trs) != 2 {
		t.Fatalf("expected ready_step_transitions preserved when table missing: %v", degraded["ready_step_transitions"])
	}
}

func TestItemHistoryReadyStepHoldTransitionsAndMissingTable(t *testing.T) {
	h := newServeHarness(t)
	createReadyStepHoldsTable(t, h)
	h.seed(item.SeedItem{ItemID: "item-hist-hold", Title: "hist hold", State: "in-queue"})

	t0 := time.Date(2026, 12, 3, 11, 0, 0, 0, time.UTC)
	t1 := t0.Add(3 * time.Minute)
	t2 := t0.Add(6 * time.Minute)
	h.exec(`INSERT INTO events(kind,object_type,object_id,payload,ts) VALUES
		('drain.ready-step-held','item','item-hist-hold','{"item_id":"item-hist-hold","node":"work","seat":"build","backend":"pi","reason":"backend-window","deferred_by":"pi","pass_id":"p1"}',?),
		('drain.ready-step-held','item','item-hist-hold','{"item_id":"item-hist-hold","node":"work","seat":"build","backend":"pi","reason":"agent-limit","pass_id":"p2"}',?),
		('drain.ready-step-held','item','item-hist-hold','{"item_id":"item-hist-hold","node":"work","seat":"build","backend":"pi","reason":"shared-path-held","deferred_by":"item-other","contended_paths":["docs/x.md"],"pass_id":"p3"}',?)`,
		t0.UnixMilli(), t1.UnixMilli(), t2.UnixMilli(),
	)
	h.exec(`INSERT INTO ready_step_holds(item_id,run_id,node,seat,reason,deferred_by,contended_paths_json,first_held_at,last_pass_id) VALUES('item-hist-hold','','work','build','shared-path-held','item-other','["docs/x.md"]',?,'p3')`,
		t0.UnixMilli(),
	)

	status, body, raw := h.get("/api/v1/items/item-hist-hold")
	if status != http.StatusOK {
		t.Fatalf("status %d: %s", status, raw)
	}
	data := body["data"].(map[string]any)
	hold, ok := data["ready_step_hold"].(map[string]any)
	if !ok || hold["reason"] != "shared-path-held" || hold["deferred_by"] != "item-other" {
		t.Fatalf("ready_step_hold = %v", data["ready_step_hold"])
	}
	trs, ok := data["ready_step_transitions"].([]any)
	if !ok || len(trs) != 3 {
		t.Fatalf("ready_step_transitions = %v", data["ready_step_transitions"])
	}
	if trs[0].(map[string]any)["reason"] != "backend-window" || trs[1].(map[string]any)["reason"] != "agent-limit" || trs[2].(map[string]any)["reason"] != "shared-path-held" {
		t.Fatalf("unexpected transition order: %v", trs)
	}

	// Missing-table degradation: drop ready_step_holds, item history still returns 200 with transitions.
	h.exec(`DROP TABLE ready_step_holds`)
	status, body, raw = h.get("/api/v1/items/item-hist-hold")
	if status != http.StatusOK {
		t.Fatalf("degraded item history status %d: %s", status, raw)
	}
	data = body["data"].(map[string]any)
	if _, hasHold := data["ready_step_hold"]; hasHold {
		t.Fatalf("expected ready_step_hold omitted when table missing: %v", data)
	}
	if trs, ok := data["ready_step_transitions"].([]any); !ok || len(trs) != 3 {
		t.Fatalf("expected ready_step_transitions preserved when table missing: %v", data["ready_step_transitions"])
	}
}
