package main

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	item "github.com/mschulkind-oss/tillr-item/itemmeta"
)

func TestItemRouteExposesIntakeSourceStampedAndBackfilled(t *testing.T) {
	h := newServeHarness(t)
	h.exec(`CREATE TABLE IF NOT EXISTS request_words (item_id TEXT PRIMARY KEY, words_hash TEXT NOT NULL UNIQUE, words BLOB NOT NULL, input_hash TEXT NOT NULL, filed_by TEXT NOT NULL DEFAULT '', dedup_key TEXT NOT NULL DEFAULT '')`)
	h.exec(`CREATE TABLE IF NOT EXISTS idea_intake (item_id TEXT PRIMARY KEY, words_hash TEXT NOT NULL UNIQUE, words_size INTEGER NOT NULL, words_path TEXT NOT NULL, intake_path TEXT NOT NULL)`)

	// Stamped rows and legacy empty rows resolved by the single backfill rule.
	h.seed(
		item.SeedItem{ItemID: "item-stamped-req", Title: "Stamped Request", State: "in-queue", IntakeSource: "request"},
		item.SeedItem{ItemID: "item-stamped-split", Title: "Stamped Split", State: "in-queue", IntakeSource: "split"},
		item.SeedItem{ItemID: "item-legacy-req", Title: "Legacy Request", State: "in-queue"},
		item.SeedItem{ItemID: "item-legacy-idea", Title: "Legacy Idea", State: "in-queue"},
		item.SeedItem{ItemID: "item-design-legacy", Title: "Legacy Design", State: "in-queue"},
		item.SeedItem{ItemID: "item-legacy-bare", Title: "Legacy Bare", State: "in-queue"},
	)
	h.exec(`INSERT INTO request_words(item_id, words_hash, words, input_hash) VALUES ('item-legacy-req','h-req','Do something','i-req')`)

	if err := os.MkdirAll(filepath.Join(h.dir, "intake"), 0o755); err != nil {
		t.Fatal(err)
	}
	ideaWords := []byte("Remember this idea.\n")
	if err := os.WriteFile(filepath.Join(h.dir, "intake", "item-legacy-idea.txt"), ideaWords, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(ideaWords)
	h.exec(`INSERT INTO idea_intake(item_id, words_hash, words_size, words_path, intake_path) VALUES ('item-legacy-idea','` + hex.EncodeToString(sum[:]) + `',20,'intake/item-legacy-idea.txt','intake/item-legacy-idea.txt')`)

	for _, tc := range []struct {
		id   string
		want string
	}{
		{"item-stamped-req", "request"},
		{"item-stamped-split", "split"},
		{"item-legacy-req", "request"},
		{"item-legacy-idea", "idea"},
		{"item-design-legacy", "sync-design"},
		{"item-legacy-bare", "apply"},
	} {
		status, body, raw := h.get("/api/v1/items/" + tc.id)
		if status != http.StatusOK {
			t.Fatalf("%s: %d %s", tc.id, status, raw)
		}
		data := body["data"].(map[string]any)
		it := data["item"].(map[string]any)
		got, _ := it["intake_source"].(string)
		if got != tc.want {
			t.Errorf("%s intake_source=%q want %q (raw=%s)", tc.id, got, tc.want, raw)
		}
	}
}
