package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"

	item "github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr/store"
	_ "modernc.org/sqlite"
)

func TestCategoryAndMilestoneProjectionsNewAndLegacyRows(t *testing.T) {
	h := newServeHarness(t)
	for _, colDef := range []struct{ name, def string }{
		{"category", "TEXT NOT NULL DEFAULT ''"},
		{"roadmap_milestone", "TEXT NOT NULL DEFAULT ''"},
		{"seat", "TEXT NOT NULL DEFAULT ''"},
		{"workflow", "TEXT NOT NULL DEFAULT ''"},
		{"trunk_repair", "INTEGER NOT NULL DEFAULT 0"},
	} {
		rs, err := store.OpenRead(context.Background(), h.store)
		if err != nil {
			t.Fatal(err)
		}
		var has bool
		_ = rs.ReadTx(context.Background(), func(r *store.Reader) error {
			has, _ = hasItemsColumn(r, colDef.name)
			return nil
		})
		_ = rs.Close()
		if !has {
			h.exec(`ALTER TABLE items ADD COLUMN ` + colDef.name + ` ` + colDef.def)
		}
	}

	h.seed(
		item.SeedItem{ItemID: "item-roadmap", Title: "Build OCR1", State: "in-queue", IntakeSource: "sync-plan"},
		item.SeedItem{ItemID: "fixer-main-01", Title: "Fix red main", State: "landed", IntakeSource: "generated"},
		item.SeedItem{ItemID: "item-req-01", Title: "Refactor metrics", State: "in-queue", IntakeSource: "request"},
		item.SeedItem{ItemID: "item-doc-legacy", Title: "Update architecture doc", State: "in-queue", IntakeSource: "idea"},
	)
	h.exec(`UPDATE items SET category = 'feature', roadmap_milestone = 'M1: Control Room' WHERE item_id = 'item-roadmap'`)
	h.exec(`UPDATE items SET trunk_repair = 1 WHERE item_id = 'fixer-main-01'`)
	h.exec(`UPDATE items SET seat = 'docs' WHERE item_id = 'item-doc-legacy'`)
	h.exec(`CREATE TABLE IF NOT EXISTS landings (
		landing_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, run_id TEXT NOT NULL,
		verdict_id TEXT NOT NULL, result TEXT NOT NULL, reason TEXT NOT NULL DEFAULT '',
		base_sha TEXT NOT NULL, head_sha TEXT NOT NULL, trunk_before TEXT NOT NULL,
		trunk_after TEXT NOT NULL, gated_tree TEXT NOT NULL DEFAULT '', landed_tree TEXT NOT NULL DEFAULT '',
		conflict_paths TEXT NOT NULL DEFAULT '[]', gate_skipped_reason TEXT NOT NULL DEFAULT '', event_seq INTEGER NOT NULL DEFAULT 0)`)
	h.exec(`INSERT INTO landings (landing_id, item_id, run_id, verdict_id, result, reason, base_sha, head_sha, trunk_before, trunk_after, gated_tree, landed_tree, conflict_paths, gate_skipped_reason, event_seq)
		VALUES ('land-1', 'fixer-main-01', 'run-1', 'v-1', 'landed', '', 'b', 'h', 't0', 't1', 'g', 'l', '[]', '', 1)`)

	want := map[string]struct {
		category  string
		milestone string
	}{
		"item-roadmap":    {category: "feature", milestone: "M1: Control Room"},
		"fixer-main-01":   {category: "fix", milestone: "Fixer"},
		"item-req-01":     {category: "maintenance", milestone: "Request"},
		"item-doc-legacy": {category: "doc", milestone: "Unmilestoned"},
	}

	// 1. /api/v1/snapshot
	code, _, raw := h.get("/api/v1/snapshot")
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/snapshot = %d: %s", code, raw)
	}
	var snapResp struct {
		Data struct {
			Items []itemView `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(raw), &snapResp); err != nil {
		t.Fatal(err)
	}
	for _, it := range snapResp.Data.Items {
		w, ok := want[it.ItemID]
		if !ok {
			continue
		}
		if it.Category != w.category || it.RoadmapMilestone != w.milestone {
			t.Errorf("snapshot item %s = (cat=%q, ms=%q), want (%q, %q)", it.ItemID, it.Category, it.RoadmapMilestone, w.category, w.milestone)
		}
	}

	// 2. /api/v1/items/{id}
	for id, w := range want {
		code, _, raw := h.get("/api/v1/items/" + id)
		if code != http.StatusOK {
			t.Fatalf("GET /api/v1/items/%s = %d: %s", id, code, raw)
		}
		var itemResp struct {
			Data itemData `json:"data"`
		}
		if err := json.Unmarshal([]byte(raw), &itemResp); err != nil {
			t.Fatal(err)
		}
		if itemResp.Data.Item.Category != w.category || itemResp.Data.Item.RoadmapMilestone != w.milestone {
			t.Errorf("item %s = (cat=%q, ms=%q), want (%q, %q)", id, itemResp.Data.Item.Category, itemResp.Data.Item.RoadmapMilestone, w.category, w.milestone)
		}
	}

	// 3. /api/v1/landings
	code, _, raw = h.get("/api/v1/landings")
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/landings = %d: %s", code, raw)
	}
	var landResp struct {
		Data struct {
			Rows []landingRow `json:"rows"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(raw), &landResp); err != nil {
		t.Fatal(err)
	}
	if len(landResp.Data.Rows) != 1 {
		t.Fatalf("landings count = %d, want 1", len(landResp.Data.Rows))
	}
	if landResp.Data.Rows[0].Category != "fix" || landResp.Data.Rows[0].RoadmapMilestone != "Fixer" {
		t.Errorf("landing row = (cat=%q, ms=%q), want (fix, Fixer)", landResp.Data.Rows[0].Category, landResp.Data.Rows[0].RoadmapMilestone)
	}

	// 4. statusPayload (readStoreDomain -> itemRecordOf)
	rs, err := store.OpenRead(context.Background(), h.store)
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	if err := rs.ReadTx(context.Background(), func(r *store.Reader) error {
		d, err := readStoreDomain(r)
		if err != nil {
			return err
		}
		for _, it := range d.items {
			rec := d.itemRecordOf(it)
			w, ok := want[rec.ItemID]
			if !ok {
				continue
			}
			if rec.Category != w.category || rec.RoadmapMilestone != w.milestone {
				t.Errorf("status itemRecord %s = (cat=%q, ms=%q), want (%q, %q)", rec.ItemID, rec.Category, rec.RoadmapMilestone, w.category, w.milestone)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCategoryAndMilestoneLegacyStoreWithoutColumns(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "legacy.db")
	raw, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`CREATE TABLE items (item_id TEXT PRIMARY KEY, title TEXT NOT NULL, body_ref TEXT, state TEXT NOT NULL, design_doc TEXT, updated_at INTEGER NOT NULL, allowed_paths TEXT NOT NULL DEFAULT '', rank TEXT NOT NULL DEFAULT '', intake_source TEXT NOT NULL DEFAULT '')`,
		`CREATE TABLE item_criteria (item_id TEXT NOT NULL, criterion_id TEXT NOT NULL, text TEXT NOT NULL, state TEXT NOT NULL, PRIMARY KEY (item_id, criterion_id))`,
		`CREATE TABLE item_edges (item_id TEXT NOT NULL, blocked_by TEXT NOT NULL, kind TEXT NOT NULL DEFAULT 'blocked_by', PRIMARY KEY (item_id, blocked_by))`,
		`CREATE TABLE events (seq INTEGER PRIMARY KEY, kind TEXT NOT NULL, object_type TEXT, object_id TEXT, actor TEXT, at INTEGER NOT NULL, payload TEXT NOT NULL)`,
		`INSERT INTO items (item_id, title, state, updated_at, intake_source) VALUES ('defect-old', 'Old defect', 'in-queue', 1000, 'request')`,
		`INSERT INTO items (item_id, title, state, updated_at, intake_source) VALUES ('item-old-req', 'Old feature request', 'in-queue', 1000, 'request')`,
	} {
		if _, err := raw.ExecContext(ctx, stmt); err != nil {
			raw.Close()
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	rs, err := store.OpenRead(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()

	var items []storeItem
	if err := rs.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		items, err = readItems(r)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("got %d items, want 2", len(items))
	}
	if items[0].ItemID != "defect-old" || items[0].Category != "fix" || items[0].RoadmapMilestone != "Fixer" {
		t.Errorf("defect-old = %+v", items[0])
	}
	if items[1].ItemID != "item-old-req" || items[1].Category != "feature" || items[1].RoadmapMilestone != "Request" {
		t.Errorf("item-old-req = %+v", items[1])
	}
}
