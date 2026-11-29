package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
)

func TestViewsShowPreservedWork(t *testing.T) {
	h := newServeHarness(t)
	db, err := sql.Open("sqlite", "file:"+h.store)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var runID, itemID string
	if err := db.QueryRow(`SELECT run_id,item_id FROM runs LIMIT 1`).Scan(&runID, &itemID); err != nil {
		t.Fatal(err)
	}
	ref := "refs/tillr/preserved/" + runID
	payload, _ := json.Marshal(map[string]any{"item_id": itemID, "run_id": runID, "ref": ref, "summary": "2 files, +3 -1 lines; 1 outside fence", "reason": "reported RESULT: blocked"})
	if _, err := db.Exec(`INSERT INTO events (ts,kind,object_type,object_id,payload) VALUES (9000,'drain.work-preserved','run',?,?)`, runID, string(payload)); err != nil {
		t.Fatal(err)
	}
	for _, url := range []string{"/api/v1/runs/" + runID, "/api/v1/waiting"} {
		status, _, raw := h.get(url)
		if status != 200 {
			t.Fatalf("%s: %d %s", url, status, raw)
		}
		for _, want := range []string{ref, "2 files, +3 -1 lines", "reported RESULT: blocked"} {
			if !strings.Contains(string(raw), want) {
				t.Fatalf("%s omits %q: %s", url, want, raw)
			}
		}
	}
	rows, err := readWaiting(context.Background(), h.store, nil)
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := printWaiting(&out, rows); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), ref) || !strings.Contains(out.String(), "2 files") {
		t.Fatalf("waiting table: %s", out.String())
	}
}

func TestViewsShowEndedWork(t *testing.T) {
	h := newServeHarness(t)
	db, err := sql.Open("sqlite", "file:"+h.store)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var runID, itemID string
	if err := db.QueryRow(`SELECT run_id,item_id FROM runs LIMIT 1`).Scan(&runID, &itemID); err != nil {
		t.Fatal(err)
	}
	ref := "refs/tillr/ended/" + runID
	add := func(ts int, kind string, payload map[string]any) {
		b, _ := json.Marshal(payload)
		if _, err := db.Exec(`INSERT INTO events (ts,kind,object_type,object_id,payload) VALUES (?,?,'run',?,?)`, ts, kind, runID, string(b)); err != nil {
			t.Fatal(err)
		}
	}
	add(9000, "drain.ended-work-saved", map[string]any{"run_id": runID, "item_id": itemID, "item_state": "closed", "ref": ref, "reason": "idle lane", "summary": "3 files", "kept_files": 3, "kept_bytes": 77, "files_total": 3})
	add(9001, "drain.ended-work-disposed", map[string]any{"run_id": runID, "ended_sha": "abc", "disposition": "hold", "hold_ref": "refs/tillr/held/x"})
	for _, url := range []string{"/api/v1/runs/" + runID, "/api/v1/items/" + itemID} {
		status, _, raw := h.get(url)
		if status != 200 {
			t.Fatalf("%s: %d %s", url, status, raw)
		}
		for _, want := range []string{ref, `"item_state": "closed"`, `"files": 3`, `"bytes": 77`, `"disposition": "hold"`, "git show --stat " + ref} {
			if !strings.Contains(string(raw), want) {
				t.Fatalf("%s omits %q: %s", url, want, raw)
			}
		}
	}
	add(9002, "drain.ended-work-pruned", map[string]any{"run_id": runID, "ref": ref, "prune_reason": "trunk-contains"})
	_, _, raw := h.get("/api/v1/runs/" + runID)
	if strings.Contains(string(raw), "ended_work") {
		t.Fatalf("a pruned save is still shown: %s", raw)
	}
}
