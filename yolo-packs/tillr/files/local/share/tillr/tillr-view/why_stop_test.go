package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"

	item "github.com/mschulkind-oss/tillr-item/itemmeta"
)

func TestWaitingDefaultStoppedRunKeepsPlannerAnswer(t *testing.T) {
	dir := plannerFixtureDir(t)
	gitRoot(t, dir)
	viewBin, drainBin := viewWithPlanner(t, dir, "no-policy", func(a map[string]any) { renameExampleItem(a, "ready", "stopped-item") })
	path := filepath.Join(dir, "state.db")
	currentStore(t, path)
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	seedItems(t, db, item.SeedItem{ItemID: "stopped-item", Title: "stopped", State: "in-queue", Rank: "a", AllowedPaths: []string{"tools/a/"}})
	if _, err := db.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,artifact_refs,event_seq) VALUES ('stopped-run','stopped-item','lane-1','pi','exited',1000,2000,'[]',1);
INSERT INTO dispatches(decision_id,item_id,run_id,action,reason,dispatched_at) VALUES ('dispatch','stopped-item','stopped-run','dispatch','ready',1000);
INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES (2000,'drain.orphaned','run','stopped-run','{}')`); err != nil {
		t.Fatal(err)
	}
	_, want, err := askPlanner(context.Background(), drainBin, buildStamp{}, path, dir, "", "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	example := exampleRows(drainExample(t, "no-policy"))[0]
	if len(want) != 1 || want[0].Class != example["class"] || want[0].Why != example["why"] || want[0].Mover != example["mover"] {
		t.Fatalf("planner answer: %+v", want)
	}
	assertContractedHold(t, want[0].Why, want[0].Class, want[0].Mover)

	out, err := exec.Command(viewBin, "waiting", "--store", path, "--root", dir, "--tillr-drain", drainBin, "--json").CombinedOutput()
	if err != nil {
		t.Fatalf("waiting: %v %s", err, out)
	}
	var got []waitingRow
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("default changed planner answer: got %+v, want %+v", got, want)
	}
	history, err := readWaiting(context.Background(), path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 1 || history[0].Why != "run ended by a stop" {
		t.Fatalf("history: %+v", history)
	}
}
