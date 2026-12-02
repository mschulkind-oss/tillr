package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	item "github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr/store"
)

// storeFingerprint answers the store's logical content. A test that a face writes nothing
// compares these, never the database file's bytes: a commit stays in the write-ahead log,
// so the file does not move when a face writes (store.Fingerprint).
func storeFingerprint(t *testing.T, path string) string {
	t.Helper()
	f, err := store.Fingerprint(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestWhyAPIAndWaitingBeforeAnyPass(t *testing.T) {
	dir, path := whyFixture(t)
	viewBin, drainBin := viewWithPlanner(t, dir, "no-policy", func(a map[string]any) { renameExampleItem(a, "ready", "a") })
	example := drainExample(t, "no-policy")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	seedItems(t, db, item.SeedItem{ItemID: "done", Title: "landed", State: "landed", Rank: "c", AllowedPaths: []string{}})
	if _, err := db.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES (0,'item.record','item','a','{"state":"in-queue"}'),(0,'item.record','item','b','{"state":"in-queue"}')`); err != nil {
		t.Fatal(err)
	}
	before := storeFingerprint(t, path)
	srv := newServer(context.Background(), path, "", "", filepath.Join(dir, "no-tillr-trace"), dir, "", nil)
	srv.plannerFlag = drainBin
	defer srv.close()
	httpServer := httptest.NewServer(srv.routes())
	defer httpServer.Close()
	h := &serveHarness{t: t, http: httpServer}
	status, body, rawBody := h.get("/api/v1/why")
	if status != 200 {
		t.Fatalf("why: %d %s", status, rawBody)
	}
	data := body["data"].(map[string]any)
	rows := data["rows"].([]any)
	want := exampleRows(example)
	if len(rows) != len(want) {
		t.Fatalf("rows: %s", rawBody)
	}
	for i, value := range rows {
		row := value.(map[string]any)
		if row["reason"] == "" || row["class_source"] != "planner" {
			t.Fatalf("unexplained row: %v", row)
		}
		for _, field := range []string{"reason", "class", "where", "position"} {
			if row[field] != want[i][field] {
				t.Fatalf("row %d %s = %v, the planner said %v", i, field, row[field], want[i][field])
			}
		}
		assertContractedHold(t, row["reason"].(string), row["class"].(string), row["mover"].(string))
	}
	summary := data["summary"].(map[string]any)
	count := summary["running"].(float64) + summary["could_run"].(float64)
	for _, n := range summary["held"].(map[string]any) {
		count += n.(float64)
	}
	if int(count) != len(rows) {
		t.Fatalf("summary does not partition rows: %s", rawBody)
	}
	if body["snapshot"].(map[string]any)["event_head_seq"] != data["event_head_seq"] {
		t.Fatalf("cursor not planner's: %s", rawBody)
	}

	out, err := exec.Command(viewBin, "waiting", "--store", path, "--root", dir, "--json").CombinedOutput()
	if err != nil {
		t.Fatalf("waiting: %v %s", err, out)
	}
	var waiting []waitingRow
	if err := json.Unmarshal(out, &waiting); err != nil {
		t.Fatal(err)
	}
	if len(waiting) != len(want) || waiting[0].Why != want[0]["why"] || waiting[0].Mover != want[0]["mover"] {
		t.Fatalf("waiting diverged: %s", out)
	}
	if storeFingerprint(t, path) != before {
		t.Fatal("why/waiting wrote store")
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM dispatches`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("recorded pass: %d %v", n, err)
	}
}

// A running row the planner answers is shown once, with the planner's class, reason and
// location on the why face and on both waiting forms. What makes a row running is the
// drain's rule, pinned by its own tests; the view only shows the row.
func TestWhyAPIAndWaitingShowTheLiveResumedWorker(t *testing.T) {
	dir, path := whyFixture(t)
	const why, mover = "run-a-a1 is live on lane-1", "worker run-a-a1 on lane-1; its recorded finish"
	viewBin, drainBin := viewWithPlanner(t, dir, "obstacle-owner", func(a map[string]any) {
		renameExampleItem(a, "held", "a")
		row := exampleRows(a)[0]
		row["position"], row["class"], row["reason"] = "running", "moving", "run-live"
		row["why"], row["mover"] = why, mover
	})
	before := storeFingerprint(t, path)
	srv := newServer(context.Background(), path, "", "", filepath.Join(dir, "no-tillr-trace"), dir, "", nil)
	defer srv.close()
	srv.plannerFlag = drainBin
	httpServer := httptest.NewServer(srv.routes())
	defer httpServer.Close()
	h := &serveHarness{t: t, http: httpServer}
	status, body, raw := h.get("/api/v1/why")
	if status != 200 {
		t.Fatalf("why: %d %s", status, raw)
	}
	var worker map[string]any
	for _, value := range body["data"].(map[string]any)["rows"].([]any) {
		row := value.(map[string]any)
		if row["item_id"] == "a" {
			if worker != nil {
				t.Fatalf("duplicate worker row: %s", raw)
			}
			worker = row
		}
	}
	if worker["position"] != "running" || worker["class"] != "moving" || worker["reason"] != "run-live" || worker["class_source"] != "planner" {
		t.Fatalf("expected the planner's running row, got %+v", worker)
	}
	if !drainNameSet(t, "hold-classes")[worker["class"].(string)] {
		t.Fatalf("class %v is not a contracted class", worker["class"])
	}
	out, err := exec.Command(viewBin, "waiting", "--store", path, "--root", dir).CombinedOutput()
	if err != nil {
		t.Fatalf("waiting: %v %s", err, out)
	}
	var count int
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) > 2 && fields[1] == "a" {
			count++
			if !strings.Contains(line, "moving (running)") || !strings.Contains(line, why) || !strings.Contains(line, mover) {
				t.Errorf("waiting must show running, location and next mover on one row: %s", line)
			}
		}
	}
	if count != 1 {
		t.Errorf("expected one waiting row for a, got %d:\n%s", count, out)
	}
	out, err = exec.Command(viewBin, "waiting", "--store", path, "--root", dir, "--json").CombinedOutput()
	if err != nil {
		t.Fatalf("waiting --json: %v %s", err, out)
	}
	var rows []waitingRow
	if err := json.Unmarshal(out, &rows); err != nil {
		t.Fatalf("waiting --json: %v %s", err, out)
	}
	count = 0
	for _, row := range rows {
		if row.ItemID == "a" {
			count++
			if row.Position != "running" || row.Why != why || row.Mover != mover {
				t.Errorf("waiting --json disagrees with the planner: %+v", row)
			}
		}
	}
	if count != 1 {
		t.Errorf("expected one JSON waiting row for a, got %d: %s", count, out)
	}
	if storeFingerprint(t, path) != before {
		t.Fatal("why/waiting wrote store")
	}
}

func TestWhyMissingPlannerIsAnExplicitError(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	_, _, err := askPlanner(context.Background(), filepath.Join(t.TempDir(), "absent-tillr-drain"), buildStamp{}, "unused", ".", "", "", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "--tillr-drain") || !strings.Contains(err.Error(), "just observatory") {
		t.Fatalf("missing planner: %v", err)
	}
}
