package main

import (
	"database/sql"
	"strings"
	"testing"

	item "github.com/mschulkind-oss/tillr-item/itemmeta"
)

func TestWaitingTrunkUnprovedNamesHeavyRunner(t *testing.T) {
	h := newServeHarness(t)
	h.seed(item.SeedItem{ItemID: "proof-item", Title: "proof item", State: "in-queue"})
	h.exec(`INSERT INTO dispatches(decision_id,item_id,action,reason,dispatched_at) VALUES ('proof-hold','proof-item','hold','trunk-unproved',1000)`)
	status, body, raw := h.get("/api/v1/waiting")
	if status != 200 {
		t.Fatalf("%d: %s", status, raw)
	}
	for _, v := range body["data"].([]any) {
		row := v.(map[string]any)
		if row["item_id"] == "proof-item" {
			if row["class"] != "waits on work" || row["where"] != "trunk" || row["mover"] != "drain; the heavy runner; prove the trunk" {
				t.Fatalf("proof hold loses cause/mover: %v", row)
			}
			return
		}
	}
	t.Fatalf("proof item absent: %s", raw)
}

func TestWaitingRedCapNamesFixer(t *testing.T) {
	h := newServeHarness(t)
	db, err := sql.Open("sqlite", "file:"+h.store)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	h.seed(item.SeedItem{ItemID: "cap-item", Title: "cap item", State: "in-queue"})
	_, err = db.Exec(`ALTER TABLE dispatches ADD COLUMN deferred_by TEXT;
 INSERT INTO dispatches(decision_id,item_id,action,reason,deferred_by,dispatched_at) VALUES ('cap-hold','cap-item','hold','red-cap: red_cap.landings=2 (2 since green); checks: unit; waiting on fixer-main-123456789012','fixer-main-123456789012',1000)`)
	if err != nil {
		t.Fatal(err)
	}
	status, body, raw := h.get("/api/v1/waiting")
	if status != 200 {
		t.Fatalf("%d: %s", status, raw)
	}
	for _, v := range body["data"].([]any) {
		row := v.(map[string]any)
		if row["item_id"] == "cap-item" {
			if row["class"] != "waits on work" || row["where"] != "land" || row["mover"] != "drain; fixer-main-123456789012" || !strings.Contains(row["why"].(string), "checks: unit") {
				t.Fatalf("cap wait loses cause/mover: %v", row)
			}
			return
		}
	}
	t.Fatalf("cap item absent: %s", raw)
}

func TestWaitingRedCapDisplaysChecksPathsAndFixers(t *testing.T) {
	h := newServeHarness(t)
	db, err := sql.Open("sqlite", "file:"+h.store)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	h.seed(item.SeedItem{ItemID: "cap-scoped", Title: "cap scoped", State: "in-queue"})
	_, err = db.Exec(`ALTER TABLE dispatches ADD COLUMN deferred_by TEXT;
 INSERT INTO dispatches(decision_id,item_id,action,reason,deferred_by,dispatched_at) VALUES (
   'cap-hold-scoped',
   'cap-scoped',
   'hold',
   'red-cap: red_cap(landings=5, minutes=30) (6 since green, 45m red); checks: go-test-drain, go-test-view; paths: tools/tillr-drain/drain/loop.go, tools/tillr-view/waiting.go; waiting on fixer-main-111, fixer-main-222',
   'fixer-main-111, fixer-main-222',
   1000
 )`)
	if err != nil {
		t.Fatal(err)
	}
	status, body, raw := h.get("/api/v1/waiting")
	if status != 200 {
		t.Fatalf("%d: %s", status, raw)
	}
	for _, v := range body["data"].([]any) {
		row := v.(map[string]any)
		if row["item_id"] == "cap-scoped" {
			why, _ := row["why"].(string)
			mover, _ := row["mover"].(string)
			for _, want := range []string{"go-test-drain", "go-test-view", "tools/tillr-drain/drain/loop.go", "tools/tillr-view/waiting.go", "fixer-main-111", "fixer-main-222"} {
				if !strings.Contains(why, want) {
					t.Fatalf("why missing %q: %s", want, why)
				}
			}
			if mover != "drain; fixer-main-111, fixer-main-222" {
				t.Fatalf("mover = %q, want %q", mover, "drain; fixer-main-111, fixer-main-222")
			}
			return
		}
	}
	t.Fatalf("cap-scoped item absent: %s", raw)
}
