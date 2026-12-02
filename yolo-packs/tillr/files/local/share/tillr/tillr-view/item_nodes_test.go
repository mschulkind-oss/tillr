package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/competition"
)

func TestItemGraphNodesAndSingleWorker(t *testing.T) {
	h := newServeHarness(t)
	path := filepath.Join(t.TempDir(), "out.txt")
	if err := os.WriteFile(path, []byte("result text"), 0600); err != nil {
		t.Fatal(err)
	}
	h.exec(`CREATE TABLE workflow_selections(item_id TEXT PRIMARY KEY,workflow TEXT,source TEXT,graph TEXT);
 CREATE TABLE node_runs(item_id TEXT,attempt INTEGER,node_id TEXT,run_id TEXT,outcome TEXT);
 CREATE TABLE node_artifacts(item_id TEXT,attempt INTEGER,node_id TEXT,run_id TEXT,name TEXT,type TEXT,sha256 TEXT,location TEXT);
 INSERT INTO workflow_selections VALUES('item-seed-04','test@v1','block','{"stages":[{"id":"outer/a","parent":"outer","kind":"agent","seat":"scout","access":"read"},{"id":"outer/b","parent":"outer","kind":"agent","seat":"review","access":"read"},{"id":"write","kind":"command","command_ref":"build","access":"write"}],"edges":[{"from_node":"outer/a","to_node":"write"},{"from_node":"outer/b","to_node":"write"}]}');
 INSERT INTO node_runs VALUES('item-seed-04',1,'outer/a','run-1','passed'),('item-seed-04',1,'outer/b','run-2','running');`)
	// Use the store's quoted literal rather than an API path for the artifact location.
	h.exec("INSERT INTO node_artifacts VALUES('item-seed-04',1,'outer/a','run-1','report','text',''," + "'" + path + "')")
	status, _, raw := h.get("/api/v1/items/item-seed-04")
	if status != 200 {
		t.Fatalf("%d: %s", status, raw)
	}
	var body struct {
		Data struct {
			GraphAttempts []itemGraphAttempt `json:"graph_attempts"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Data.GraphAttempts) != 1 {
		t.Fatalf("attempts: %s", raw)
	}
	nodes := body.Data.GraphAttempts[0].Nodes
	if len(nodes) != 3 || nodes[0].ID != "outer/a" || nodes[0].Parent != "outer" || nodes[0].Seat != "scout" || nodes[0].Access != "read" || nodes[0].State != "passed" || nodes[1].State != "running" || nodes[2].State != "not started" || nodes[2].CommandRef != "build" || nodes[0].Level != nodes[1].Level || nodes[2].Level <= nodes[0].Level {
		t.Fatalf("nodes: %+v", nodes)
	}
	if len(nodes[0].Outputs) != 1 || nodes[0].Outputs[0].Body == nil || *nodes[0].Outputs[0].Body != "result text" {
		t.Fatalf("output: %+v", nodes[0].Outputs)
	}
	status, _, raw = h.get("/api/v1/items/item-seed-02")
	if status != 200 {
		t.Fatalf("%d: %s", status, raw)
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Data.GraphAttempts) != 1 || len(body.Data.GraphAttempts[0].Nodes) != 1 || len(body.Data.GraphAttempts[0].Nodes[0].Runs) != 1 || body.Data.GraphAttempts[0].Nodes[0].Runs[0] != "run-1" {
		t.Fatalf("single worker: %s", raw)
	}
}

func TestItemGraphBundleOutputVerification(t *testing.T) {
	h := newServeHarness(t)

	bundleDir := filepath.Join(t.TempDir(), "entry")
	if err := os.MkdirAll(bundleDir, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := `{"entrypoint":"index.html","summary":"First mockup","title":"Mockup A"}`
	if err := os.WriteFile(filepath.Join(bundleDir, "entry.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundleDir, "index.html"), []byte("<h1>A</h1>"), 0o644); err != nil {
		t.Fatal(err)
	}
	b, err := competition.CheckBundle(bundleDir)
	if err != nil {
		t.Fatal(err)
	}

	h.exec(fmt.Sprintf(`CREATE TABLE workflow_selections(item_id TEXT PRIMARY KEY,workflow TEXT,source TEXT,graph TEXT);
 CREATE TABLE node_runs(item_id TEXT,attempt INTEGER,node_id TEXT,run_id TEXT,outcome TEXT);
 CREATE TABLE node_artifacts(item_id TEXT,attempt INTEGER,node_id TEXT,run_id TEXT,name TEXT,type TEXT,sha256 TEXT,location TEXT);
 INSERT INTO workflow_selections VALUES('item-seed-04','bundle@v1','block','{"stages":[{"id":"entrant","kind":"agent","seat":"scout","access":"read_only"}],"edges":[]}');
 INSERT INTO node_runs VALUES('item-seed-04',1,'entrant','run-b1','passed');
 INSERT INTO node_artifacts VALUES('item-seed-04',1,'entrant','run-b1','entry','bundle','%s','%s');`, b.SHA256, bundleDir))

	readOutputs := func() []itemNodeOutput {
		status, _, raw := h.get("/api/v1/items/item-seed-04")
		if status != 200 {
			t.Fatalf("%d: %s", status, raw)
		}
		var body struct {
			Data struct {
				GraphAttempts []itemGraphAttempt `json:"graph_attempts"`
			} `json:"data"`
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatal(err)
		}
		return body.Data.GraphAttempts[0].Nodes[0].Outputs
	}

	outs := readOutputs()
	if len(outs) != 1 || outs[0].Body == nil || *outs[0].Body != manifest || outs[0].Note != "" {
		var got string
		if len(outs) > 0 && outs[0].Body != nil {
			got = *outs[0].Body
		}
		t.Fatalf("valid bundle outputs = %+v (body=%q)", outs, got)
	}

	// Tamper with a file inside the bundle.
	if err := os.WriteFile(filepath.Join(bundleDir, "index.html"), []byte("<h1>tampered</h1>"), 0o644); err != nil {
		t.Fatal(err)
	}
	outs = readOutputs()
	if len(outs) != 1 || outs[0].Body != nil || !strings.Contains(outs[0].Note, "sha256") {
		t.Fatalf("tampered bundle outputs = %+v", outs)
	}

	// Remove the bundle directory completely.
	if err := os.RemoveAll(bundleDir); err != nil {
		t.Fatal(err)
	}
	outs = readOutputs()
	if len(outs) != 1 || outs[0].Body != nil || outs[0].Note == "" {
		t.Fatalf("missing bundle outputs = %+v", outs)
	}
}

func TestItemNodesSkippedOutcome(t *testing.T) {
	h := newServeHarness(t)
	h.exec(`CREATE TABLE workflow_selections(item_id TEXT PRIMARY KEY,workflow TEXT,source TEXT,graph TEXT);
 CREATE TABLE node_runs(item_id TEXT,attempt INTEGER,node_id TEXT,run_id TEXT,outcome TEXT);
 CREATE TABLE node_artifacts(item_id TEXT,attempt INTEGER,node_id TEXT,run_id TEXT,name TEXT,type TEXT,sha256 TEXT,location TEXT);
 INSERT INTO workflow_selections VALUES('item-seed-04','skip@v1','block','{"stages":[{"id":"a","kind":"command","command_ref":"probe","access":"read_only","skippable":true},{"id":"b","kind":"agent","seat":"build","access":"write"},{"id":"c","kind":"agent","seat":"verify","access":"read_only"}],"edges":[{"from_node":"a","to_node":"b","when_outcome":"pass"},{"from_node":"b","to_node":"c"}]}');
 INSERT INTO node_runs VALUES('item-seed-04',1,'a','run-a','skipped'),('item-seed-04',1,'b','run-b','skipped'),('item-seed-04',1,'c','run-c','passed');`)

	status, _, raw := h.get("/api/v1/items/item-seed-04")
	if status != 200 {
		t.Fatalf("%d: %s", status, raw)
	}
	var body struct {
		Data struct {
			GraphAttempts []itemGraphAttempt `json:"graph_attempts"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Data.GraphAttempts) != 1 {
		t.Fatalf("attempts: %s", raw)
	}
	nodes := body.Data.GraphAttempts[0].Nodes
	if len(nodes) != 3 {
		t.Fatalf("nodes: %+v", nodes)
	}
	if nodes[0].State != "skipped" || nodes[1].State != "skipped" || nodes[2].State != "passed" {
		t.Fatalf("unexpected states: a=%q b=%q c=%q", nodes[0].State, nodes[1].State, nodes[2].State)
	}
	if len(nodes[1].Runs) != 0 || len(nodes[2].Runs) != 1 || nodes[2].Runs[0] != "run-c" {
		t.Fatalf("unexpected runs: b=%v c=%v", nodes[1].Runs, nodes[2].Runs)
	}
}
