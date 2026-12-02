package main

import (
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
)

func TestWaitingShowsConflictTextAndOwningSeatWithoutAPass(t *testing.T) {
	h := newServeHarness(t)
	db, err := sql.Open("sqlite", "file:"+h.store)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, seat := range []string{"design", "owner", "design-second-failure"} {
		secondFailure := seat == "design-second-failure"
		if secondFailure {
			seat = "design"
		}
		c := map[string]any{"conflict_id": "conflict-worker", "item_id": "item-seed-02", "run_id": "worker", "body_ref": "docs/work.md#work", "text": "c1 contradicts the API", "blocked_criteria": []string{"c1"}, "status": "raised", "waiting_on": seat}
		if secondFailure {
			c["text"] = "Second failed attempt: run-worker-a1 and run-worker-a2 require the design seat.\n\nRun run-worker-a1 report:\nfailed\n\nRun run-worker-a2 report:\nfailed"
		}
		if seat == "owner" {
			c["status"] = "owner"
			c["text"] = "c1 requires an owner ruling"
		}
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
		rows := body["data"].([]any)
		found := false
		for _, value := range rows {
			row := value.(map[string]any)
			if row["item_id"] != "item-seed-02" {
				continue
			}
			found = true
			actor := "design seat;"
			if seat == "owner" {
				actor = "operator;"
			}
			if !strings.HasPrefix(row["mover"].(string), actor) || !strings.Contains(row["why"].(string), c["text"].(string)) {
				t.Fatalf("seat %s: %+v", seat, row)
			}
			if seat == "owner" && row["class"] != "needs you" {
				t.Fatalf("owner class: %+v", row)
			}
		}
		if !found {
			t.Fatal("conflict item disappeared")
		}
	}
}

func TestWaitingAndItemPayloadExposeSettledDecisionConflict(t *testing.T) {
	h := newServeHarness(t)
	db, err := sql.Open("sqlite", "file:"+h.store)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	c := map[string]any{
		"conflict_id":        "conf-sdc",
		"item_id":            "item-seed-02",
		"run_id":             "run-sdc",
		"body_ref":           "docs/work.md#work",
		"text":               "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: breaks R-OD1",
		"blocked_criteria":   []string{"c1"},
		"status":             "owner",
		"waiting_on":         "owner",
		"mover":              "operator",
		"filed_by":           "operator",
		"cited_decision_ids": []string{"R-OD1"},
		"cited_decisions": []map[string]any{{
			"id":        "R-OD1",
			"authority": "owner",
			"source":    "docs/design/operator-decisions-inside-tillr.md#1-the-ruling",
			"summary":   "Escalate inside tillr",
		}},
	}
	raw, _ := json.Marshal(c)
	if _, err := db.Exec(`UPDATE items SET state = 'blocked' WHERE item_id = 'item-seed-02'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO events (ts,kind,object_type,object_id,payload) VALUES (2000,'item.conflict','item','item-seed-02',?)`, string(raw)); err != nil {
		t.Fatal(err)
	}

	// Verify /api/v1/waiting
	status, body, response := h.get("/api/v1/waiting")
	if status != 200 {
		t.Fatalf("waiting status %d: %s", status, response)
	}
	rows := body["data"].([]any)
	var found bool
	for _, value := range rows {
		row := value.(map[string]any)
		if row["item_id"] != "item-seed-02" {
			continue
		}
		found = true
		if !strings.HasPrefix(row["mover"].(string), "operator; ") {
			t.Fatalf("mover = %q, want operator prefix", row["mover"])
		}
		why := row["why"].(string)
		for _, want := range []string{"R-OD1 [owner, docs/design/operator-decisions-inside-tillr.md#1-the-ruling]", "Worker conflict (run-sdc): breaks R-OD1", "tillr item close --item item-seed-02", "tillr drain retry --item item-seed-02"} {
			if !strings.Contains(why, want) {
				t.Fatalf("waiting why missing %q:\n%s", want, why)
			}
		}
	}
	if !found {
		t.Fatal("item-seed-02 missing from /api/v1/waiting")
	}

	// Verify /api/v1/items/item-seed-02
	status, itemBody, itemResp := h.get("/api/v1/items/item-seed-02")
	if status != 200 {
		t.Fatalf("item status %d: %s", status, itemResp)
	}
	data := itemBody["data"].(map[string]any)
	if data["mover"] != "operator" {
		t.Fatalf("item mover = %v, want operator", data["mover"])
	}
	if data["conflict_run_id"] != "run-sdc" || data["conflict_evidence"] != "breaks R-OD1" {
		t.Fatalf("unexpected conflict metadata: %+v", data)
	}
	cited := data["cited_decisions"].([]any)
	if len(cited) != 1 || cited[0].(map[string]any)["id"] != "R-OD1" {
		t.Fatalf("cited_decisions = %+v", cited)
	}

	// Verify conflictChange summary includes cited decisions
	label := conflictChange(nil, waitingConflict{Status: "owner", CitedDecisionIDs: []string{"R-OD1", "D-OD3"}})
	if !strings.Contains(label, "cited decisions: R-OD1, D-OD3") {
		t.Fatalf("conflictChange label = %q", label)
	}
}
