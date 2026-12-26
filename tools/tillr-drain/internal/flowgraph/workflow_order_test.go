package flowgraph

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func openFlowgraphOrderTestStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		for _, stmt := range []string{
			`CREATE TABLE IF NOT EXISTS node_runs (
				item_id TEXT NOT NULL,
				attempt INTEGER NOT NULL,
				node_id TEXT NOT NULL,
				run_id TEXT NOT NULL UNIQUE,
				outcome TEXT NOT NULL,
				seat TEXT,
				model TEXT,
				quick_way INTEGER NOT NULL DEFAULT 0,
				PRIMARY KEY(item_id,attempt,node_id)
			)`,
			`CREATE TABLE IF NOT EXISTS node_reused (
				item_id TEXT NOT NULL,
				attempt INTEGER NOT NULL,
				node_id TEXT NOT NULL,
				source_attempt INTEGER NOT NULL,
				PRIMARY KEY(item_id,attempt,node_id)
			)`,
			`CREATE TABLE IF NOT EXISTS node_artifacts (
				item_id TEXT NOT NULL,
				attempt INTEGER NOT NULL,
				node_id TEXT NOT NULL,
				run_id TEXT NOT NULL,
				name TEXT NOT NULL,
				type TEXT NOT NULL,
				sha256 TEXT NOT NULL,
				location TEXT NOT NULL,
				PRIMARY KEY(item_id,attempt,node_id,name)
			)`,
		} {
			if _, err := tx.Exec(stmt); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestRetainedReadersRequiresDeclaredOutputsAndRetainedUpstream(t *testing.T) {
	w := &Workflow{
		Name:    "plan-work-verify",
		Version: 1,
		Stages: []WorkflowStage{
			{
				ID:      "plan",
				Kind:    "agent",
				Seat:    "plan",
				Access:  "read_only",
				Outputs: map[string]string{"verification_plan": "json", "proposal": "graph.proposal"},
			},
			{
				ID:      "scout",
				Kind:    "agent",
				Seat:    "scout",
				Access:  "read_only",
				Outputs: map[string]string{"notes": "markdown"},
			},
			{
				ID:     "work",
				Kind:   "agent",
				Seat:   "build",
				Access: "write",
				Inputs: map[string]string{"verification_plan": "json"},
			},
		},
		Edges: []WorkflowEdge{
			{From: "plan", FromOutput: "verification_plan", To: "work", ToInput: "verification_plan"},
			{From: "plan", To: "scout"},
			{From: "scout", To: "work"},
		},
	}

	t.Run("retains read_only nodes when declared non-proposal outputs exist", func(t *testing.T) {
		s := openFlowgraphOrderTestStore(t)
		if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
			for _, q := range []string{
				`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES('item-a',1,'plan','run-p1','passed')`,
				`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES('item-a',1,'scout','run-s1','passed')`,
				`INSERT INTO node_artifacts(item_id,attempt,node_id,run_id,name,type,sha256,location) VALUES('item-a',1,'plan','run-p1','verification_plan','json','abc','/tmp/vp.json')`,
				`INSERT INTO node_artifacts(item_id,attempt,node_id,run_id,name,type,sha256,location) VALUES('item-a',1,'scout','run-s1','notes','markdown','def','/tmp/notes.md')`,
			} {
				if _, err := tx.Exec(q); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		var first int
		var kept []string
		if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
			var err error
			first, kept, err = RetainedReaders(r, "item-a", 1, w)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if first != 2 || !reflect.DeepEqual(kept, []string{"plan", "scout"}) {
			t.Fatalf("RetainedReaders = (%d, %v), want (2, [plan scout])", first, kept)
		}
	})

	t.Run("does not retain plan or downstream scout when declared output is missing", func(t *testing.T) {
		s := openFlowgraphOrderTestStore(t)
		if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
			for _, q := range []string{
				`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES('item-a',1,'plan','run-p1','passed')`,
				`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES('item-a',1,'scout','run-s1','passed')`,
				`INSERT INTO node_artifacts(item_id,attempt,node_id,run_id,name,type,sha256,location) VALUES('item-a',1,'scout','run-s1','notes','markdown','def','/tmp/notes.md')`,
			} {
				if _, err := tx.Exec(q); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		var first int
		var kept []string
		if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
			var err error
			first, kept, err = RetainedReaders(r, "item-a", 1, w)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if first != 0 || len(kept) != 0 {
			t.Fatalf("RetainedReaders = (%d, %v), want (0, [])", first, kept)
		}
	})
}

func TestStageRequiredInputsPresent(t *testing.T) {
	w := &Workflow{
		Name:    "plan-work-verify",
		Version: 1,
		Stages: []WorkflowStage{
			{
				ID:      "plan",
				Kind:    "agent",
				Seat:    "plan",
				Access:  "read_only",
				Outputs: map[string]string{"verification_plan": "json"},
			},
			{
				ID:     "work",
				Kind:   "agent",
				Seat:   "build",
				Access: "write",
				Inputs: map[string]string{"verification_plan": "json"},
			},
		},
		Edges: []WorkflowEdge{
			{From: "plan", FromOutput: "verification_plan", To: "work", ToInput: "verification_plan"},
		},
	}

	t.Run("returns true when verification_plan exists via node_reused across attempts", func(t *testing.T) {
		s := openFlowgraphOrderTestStore(t)
		if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
			for _, q := range []string{
				`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES('item-a',1,'plan','run-p1','passed')`,
				`INSERT INTO node_artifacts(item_id,attempt,node_id,run_id,name,type,sha256,location) VALUES('item-a',1,'plan','run-p1','verification_plan','json','abc','/tmp/vp.json')`,
				`INSERT INTO node_reused(item_id,attempt,node_id,source_attempt) VALUES('item-a',2,'plan',1)`,
			} {
				if _, err := tx.Exec(q); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		var ok bool
		if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
			var err error
			ok, err = StageRequiredInputsPresent(r, "item-a", 2, 3, w, 1)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if !ok {
			t.Fatalf("StageRequiredInputsPresent = false, want true")
		}
	})

	t.Run("returns false when required verification_plan is missing from node_artifacts", func(t *testing.T) {
		s := openFlowgraphOrderTestStore(t)
		if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES('item-a',1,'plan','run-p1','passed')`)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		var ok bool
		if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
			var err error
			ok, err = StageRequiredInputsPresent(r, "item-a", 1, 2, w, 1)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if ok {
			t.Fatalf("StageRequiredInputsPresent = true, want false")
		}
	})
}
