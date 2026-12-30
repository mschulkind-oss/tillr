package policy

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestReadPriorRunsSkipsPassedPrecondition(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Unix(1000, 0).UTC()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, updated_at) VALUES('item-a', 'Item A', 'in-queue', 0)`); err != nil {
			return err
		}
		exit0 := 0
		rec := run.Record{
			RunID:     "run-item-a-a1-n1-pre",
			ItemID:    "item-a",
			LaneID:    "plain",
			Backend:   "command",
			State:     run.StateExited,
			EndCause:  run.EndNormalExit,
			ExitCode:  &exit0,
			StartedAt: t0.Format(time.RFC3339Nano),
		}
		body, err := json.Marshal(rec)
		if err != nil {
			return err
		}
		id := rec.RunID
		_, err = tx.Append(event.Event{
			Kind:       run.FinishKind,
			ObjectType: "run",
			ObjectID:   &id,
			Payload:    body,
			At:         t0,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()

	r, err := store.OpenRead(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	var priors map[string][]PriorRun
	if err := r.ReadTx(ctx, func(rr *store.Reader) error {
		var err error
		priors, err = ReadPriorRunsWith(rr, nil, nil, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(priors["item-a"]) != 0 {
		t.Fatalf("priors[item-a] = %+v, want empty when only -pre exited 0", priors["item-a"])
	}
}
