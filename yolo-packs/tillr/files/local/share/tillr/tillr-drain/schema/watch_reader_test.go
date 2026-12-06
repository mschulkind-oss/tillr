package schema

import (
	"database/sql"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

func TestWorkflowTableReader(t *testing.T) {
	db, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "wf.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	_, err = db.Exec(`
		CREATE TABLE workflow_selections (
			item_id TEXT PRIMARY KEY,
			workflow TEXT
		);
		INSERT INTO workflow_selections(item_id, workflow) VALUES
			('item-1', 'default@v1'),
			('item-2', NULL);
	`)
	if err != nil {
		t.Fatal(err)
	}

	rd := workflowTableReader{}
	if err := rd.ProbeWorkflows(db); err != nil {
		t.Fatalf("ProbeWorkflows = %v", err)
	}
	wf, ok, err := rd.GetWorkflow(db, "item-1")
	if err != nil || !ok || wf != "default@v1" {
		t.Fatalf("GetWorkflow(item-1) = (%q, %v, %v)", wf, ok, err)
	}
	wf, ok, err = rd.GetWorkflow(db, "item-2")
	if err != nil || ok || wf != "" {
		t.Fatalf("GetWorkflow(item-2) = (%q, %v, %v), want ('', false, nil)", wf, ok, err)
	}
	wf, ok, err = rd.GetWorkflow(db, "missing")
	if err != nil || ok || wf != "" {
		t.Fatalf("GetWorkflow(missing) = (%q, %v, %v), want ('', false, nil)", wf, ok, err)
	}
	all, err := rd.ListAllWorkflows(db)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 || all["item-1"] != "default@v1" {
		t.Fatalf("ListAllWorkflows = %+v", all)
	}
}
