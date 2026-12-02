package main

import (
	"context"
	"database/sql"
	"strings"
	"testing"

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
			if row.Class != "alarm" || row.Where != "queue" || !strings.Contains(row.Mover, "fixture") || !strings.Contains(row.Mover, "probe-backend") || !strings.Contains(row.Mover, "non-infrastructure run") {
				t.Fatalf("hold lacks mover: %+v", row)
			}
			return
		}
	}
	t.Fatal("missing held item")
}
