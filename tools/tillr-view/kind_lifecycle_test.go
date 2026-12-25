package main

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

func twoKindViewDefinition() definition.Definition {
	return definition.Definition{
		Name:        "two-kind-view",
		Version:     1,
		Completes:   "landing",
		Retention:   "keep",
		DefaultKind: "bug",
		Kinds: map[string]definition.Lifecycle{
			"finding": {
				States:   []string{"triage", "waiting", "confirmed", "closed"},
				Ready:    "triage",
				Blocked:  "waiting",
				Closed:   "closed",
				Finished: []string{"confirmed", "closed"},
				Transitions: []definition.Transition{
					{From: "triage", To: "waiting"},
					{From: "waiting", To: "triage"},
					{From: "triage", To: "confirmed"},
					{From: "triage", To: "closed"},
					{From: "waiting", To: "closed"},
				},
			},
			"bug": {
				States:   []string{"in-queue", "blocked", "awaiting-owner", "reported", "closed"},
				Ready:    "in-queue",
				Blocked:  "blocked",
				Closed:   "closed",
				Finished: []string{"awaiting-owner", "reported", "closed"},
				Transitions: []definition.Transition{
					{From: "in-queue", To: "blocked"},
					{From: "blocked", To: "in-queue"},
					{From: "in-queue", To: "awaiting-owner"},
					{From: "in-queue", To: "reported"},
					{From: "in-queue", To: "closed"},
					{From: "blocked", To: "closed"},
				},
			},
		},
	}
}

func TestTwoKindFinishedProjectionsAndKindSurfacing(t *testing.T) {
	h := newServeHarness(t)
	h.seedLoopDir()

	// Clear seeded items and insert two-kind test items + untyped legacy item.
	h.exec(`DELETE FROM item_edges`)
	h.exec(`DELETE FROM runs`)
	// These kinds use their own initial states rather than the stock item machine.
	h.exec(`DROP TRIGGER items_sm_delete; DROP TRIGGER items_sm_insert; DELETE FROM items`)
	nowMS := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC).UnixMilli()
	h.exec(`INSERT INTO items(item_id, kind, title, state, updated_at) VALUES
		('finding-confirmed', 'finding', 'Confirmed finding', 'confirmed', ?),
		('finding-ready', 'finding', 'Ready finding', 'triage', ?),
		('bug-ready', 'bug', 'Ready bug', 'in-queue', ?),
		('untyped-item', '', 'Untyped item', 'in-queue', ?)`,
		nowMS, nowMS, nowMS, nowMS,
	)

	d := twoKindViewDefinition()
	if err := d.Validate(); err != nil {
		t.Fatalf("twoKindViewDefinition.Validate: %v", err)
	}
	rawDef, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	ws, err := store.Open(context.Background(), h.store, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := definition.Set(context.Background(), ws, rawDef); err != nil {
		ws.Close()
		t.Fatal(err)
	}
	ws.Close()

	// 1. readItems and readOpenItems resolve per-kind finished states.
	r, err := store.OpenRead(context.Background(), h.store)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if err := r.ReadTx(context.Background(), func(tx *store.Reader) error {
		all, err := readItems(tx)
		if err != nil {
			return err
		}
		byID := map[string]storeItem{}
		for _, it := range all {
			byID[it.ItemID] = it
		}
		if !byID["finding-confirmed"].Finished {
			t.Fatalf("finding-confirmed Finished = false, want true: %+v", byID["finding-confirmed"])
		}
		if byID["finding-ready"].Finished || byID["bug-ready"].Finished {
			t.Fatalf("open items marked Finished: %+v", byID)
		}
		open, err := readOpenItems(tx)
		if err != nil {
			return err
		}
		for _, it := range open {
			if it.ItemID == "finding-confirmed" {
				t.Fatal("readOpenItems included finished finding-confirmed")
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// 2. tillr view waiting filters finding-confirmed and surfaces kind (omitted when "").
	waitingRows, err := readWaiting(context.Background(), h.store, nil)
	if err != nil {
		t.Fatal(err)
	}
	waitByID := map[string]waitingRow{}
	for _, row := range waitingRows {
		waitByID[row.ItemID] = row
	}
	if _, ok := waitByID["finding-confirmed"]; ok {
		t.Fatal("readWaiting included finished finding-confirmed")
	}
	if waitByID["finding-ready"].Kind != "finding" {
		t.Fatalf("waiting[finding-ready].Kind = %q, want finding", waitByID["finding-ready"].Kind)
	}
	if waitByID["bug-ready"].Kind != "bug" {
		t.Fatalf("waiting[bug-ready].Kind = %q, want bug", waitByID["bug-ready"].Kind)
	}
	if rawUntyped, err := json.Marshal(waitByID["untyped-item"]); err != nil {
		t.Fatal(err)
	} else {
		var m map[string]any
		if err := json.Unmarshal(rawUntyped, &m); err != nil {
			t.Fatal(err)
		}
		if _, hasKind := m["kind"]; hasKind {
			t.Fatalf("untyped waitingRow included kind in JSON: %s", rawUntyped)
		}
	}

	// 3. Snapshot and Item API payloads project finished finding-confirmed, FinishedByState, and kind.
	h.start()
	status, snap, _ := h.get("/api/v1/snapshot")
	if status != 200 {
		t.Fatalf("GET /api/v1/snapshot = %d", status)
	}
	data := snap["data"].(map[string]any)
	fbs := data["finished_by_state"].(map[string]any)
	if fbs["confirmed"] != float64(1) {
		t.Fatalf("finished_by_state[confirmed] = %v, want 1", fbs["confirmed"])
	}
	itemsList := data["items"].([]any)
	itemMaps := map[string]map[string]any{}
	for _, raw := range itemsList {
		m := raw.(map[string]any)
		itemMaps[m["item_id"].(string)] = m
	}
	if proj := itemMaps["finding-confirmed"]["projected_state"].(map[string]any); proj["state"] != "finished" {
		t.Fatalf("finding-confirmed projected_state = %v, want finished", proj)
	}
	if itemMaps["finding-ready"]["kind"] != "finding" {
		t.Fatalf("snapshot item[finding-ready].kind = %v, want finding", itemMaps["finding-ready"]["kind"])
	}
	if _, hasKind := itemMaps["untyped-item"]["kind"]; hasKind {
		t.Fatalf("snapshot item[untyped-item] included kind: %v", itemMaps["untyped-item"])
	}

	// 4. Item detail API surfaces kind and omits it when empty.
	status, detailFinding, _ := h.get("/api/v1/items/finding-ready")
	if status != 200 {
		t.Fatalf("GET /api/v1/items/finding-ready = %d", status)
	}
	if detailFinding["data"].(map[string]any)["item"].(map[string]any)["kind"] != "finding" {
		t.Fatalf("item detail finding-ready kind = %v, want finding", detailFinding)
	}
	status, detailUntyped, _ := h.get("/api/v1/items/untyped-item")
	if status != 200 {
		t.Fatalf("GET /api/v1/items/untyped-item = %d", status)
	}
	if _, hasKind := detailUntyped["data"].(map[string]any)["item"].(map[string]any)["kind"]; hasKind {
		t.Fatalf("item detail untyped-item included kind: %v", detailUntyped)
	}
}
