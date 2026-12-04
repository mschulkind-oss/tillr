package main

import (
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
)

func TestWaitingShowsWhaleConflictDistinctFromOwner(t *testing.T) {
	h := newServeHarness(t)
	db, err := sql.Open("sqlite", "file:"+h.store)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	c := map[string]any{"conflict_id": "conflict-whale-1", "item_id": "item-seed-02", "run_id": "worker", "body_ref": "docs/work.md#work", "text": "c1 needs a whale ruling", "blocked_criteria": []string{"c1"}, "status": "whale", "waiting_on": "whale", "mover": "whale"}
	raw, _ := json.Marshal(c)
	if _, err := db.Exec(`UPDATE items SET state = 'blocked' WHERE item_id = 'item-seed-02'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO events (ts,kind,object_type,object_id,payload) VALUES (1000,'item.conflict','item','item-seed-02',?)`, string(raw)); err != nil {
		t.Fatal(err)
	}
	status, body, response := h.get("/api/v1/waiting")
	if status != 200 {
		t.Fatalf("status %d: %s", status, response)
	}
	for _, value := range body["data"].([]any) {
		row := value.(map[string]any)
		if row["item_id"] != "item-seed-02" {
			continue
		}
		if row["class"] != "waits on work" || !strings.HasPrefix(row["mover"].(string), "whale; ") || !strings.Contains(row["why"].(string), "c1 needs a whale ruling") {
			t.Fatalf("whale conflict row: %+v", row)
		}
		return
	}
	t.Fatal("whale conflict item disappeared")
}
