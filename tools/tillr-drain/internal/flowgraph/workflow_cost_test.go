package flowgraph

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestStartNodeRecordsSeatAndActualRoute(t *testing.T) {
	s, err := store.InitFixture(context.Background(), filepath.Join(t.TempDir(), "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		req := &run.Request{RunID: "cost-run", Backend: "pi", Command: []string{"adapter", "--model", "actual-route"}}
		if err := StartNode(tx, "item-a", 1, "check", req.RunID, "verify", req.Route()); err != nil {
			return err
		}
		var seat, model, id string
		if err := tx.QueryRow(`SELECT seat,model,run_id FROM node_runs WHERE item_id='item-a' AND node_id='check'`).Scan(&seat, &model, &id); err != nil {
			return err
		}
		if seat != "verify" || model != "actual-route" || id != "cost-run" {
			t.Errorf("got seat=%q model=%q run=%q", seat, model, id)
		}
		req.RunID = "cost-run-restart"
		req.Command = []string{"adapter", "--model", "new-route"}
		if err := StartNode(tx, "item-a", 1, "check", req.RunID, "verify", req.Route()); err != nil {
			return err
		}
		if err := tx.QueryRow(`SELECT seat,model,run_id FROM node_runs WHERE item_id='item-a' AND node_id='check'`).Scan(&seat, &model, &id); err != nil {
			return err
		}
		if seat != "verify" || model != "new-route" || id != "cost-run-restart" {
			t.Errorf("restart: seat=%q model=%q run=%q", seat, model, id)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
