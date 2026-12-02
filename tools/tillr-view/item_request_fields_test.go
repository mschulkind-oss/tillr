package main

import (
	"net/http"
	"testing"

	item "github.com/mschulkind-oss/tillr-item/itemmeta"
)

// The item route carries a filed request's words and filer, resolving a pre-column row
// through placed_by, and carries neither for an item with no request words.
func TestItemRouteCarriesRequestWordsAndFiler(t *testing.T) {
	h := newServeHarness(t)
	h.seed(
		item.SeedItem{ItemID: "item-rf-2", Title: "A", State: "in-queue"},
		item.SeedItem{ItemID: "item-rf-3", Title: "B", State: "in-queue"},
		item.SeedItem{ItemID: "item-rf-4", Title: "C", State: "in-queue"},
		item.SeedItem{ItemID: "item-rf-5", Title: "D", State: "in-queue"},
	)
	h.exec(`CREATE TABLE IF NOT EXISTS request_words (item_id TEXT PRIMARY KEY, words_hash TEXT NOT NULL UNIQUE, words BLOB NOT NULL, input_hash TEXT NOT NULL, filed_by TEXT NOT NULL DEFAULT '', dedup_key TEXT NOT NULL DEFAULT '')`)
	h.exec(`INSERT INTO request_words(item_id, words_hash, words, input_hash, filed_by) VALUES ('item-rf-2','h2','Do it','i2','operator')`)
	h.exec(`INSERT INTO request_words(item_id, words_hash, words, input_hash) VALUES ('item-rf-3','h3','Old words','i3')`)
	h.exec(`INSERT INTO events(kind,object_type,object_id,payload,ts) VALUES ('item.update','item','item-rf-3','{"placed_by":"owner"}',2001)`)
	h.exec(`INSERT INTO request_words(item_id, words_hash, words, input_hash) VALUES ('item-rf-5','h5','Nobody knows','i5')`)
	h.exec(`INSERT INTO events(kind,object_type,object_id,payload,ts) VALUES ('item.update','item','item-rf-4','{"placed_by":"operator"}',2002)`)
	for _, tc := range []struct{ id, words, by string }{
		{"item-rf-2", "Do it", "operator"},
		{"item-rf-3", "Old words", "owner"},
		{"item-rf-5", "Nobody knows", ""},
		{"item-rf-4", "", ""},
	} {
		status, body, raw := h.get("/api/v1/items/" + tc.id)
		if status != http.StatusOK {
			t.Fatalf("%s: %d %s", tc.id, status, raw)
		}
		data := body["data"].(map[string]any)
		words, hasWords := data["request_words"].(string)
		by, hasBy := data["filed_by"].(string)
		if words != tc.words || hasWords != (tc.words != "") || by != tc.by || hasBy != (tc.by != "") {
			t.Fatalf("%s: words %q (%v), filed_by %q (%v): %s", tc.id, words, hasWords, by, hasBy, raw)
		}
	}
}
