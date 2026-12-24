package heavycadence

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

func TestFileBestEffortRepairsStampsGeneratedTrunkRepair(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	err = FileBestEffortRepairs(ctx, RepairInput{
		StorePath: storePath,
		TipSHA:    "1234567890abcdef",
		Checks: []heavy.HeavyCheck{{
			CheckID: "heavy-test-check",
			Detail:  "failed in heavy proof",
		}},
		Now: time.Date(2026, 12, 8, 5, 0, 0, 0, time.UTC),
		FinishedFunc: func(d definition.Definition, state string) bool {
			return d.IsFinished(state)
		},
	})
	if err != nil {
		t.Fatalf("FileBestEffortRepairs: %v", err)
	}

	rs, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	var itemID, intakeSource string
	var trunkRepair bool
	if err := rs.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT item_id, intake_source, trunk_repair FROM items WHERE item_id LIKE 'heavy-repair-%'`).Scan(&itemID, &intakeSource, &trunkRepair)
	}); err != nil {
		t.Fatalf("read filed heavy repair: %v", err)
	}
	if intakeSource != item.IntakeSourceGenerated {
		t.Fatalf("%s intake_source = %q, want %q", itemID, intakeSource, item.IntakeSourceGenerated)
	}
	if !trunkRepair {
		t.Fatalf("%s trunk_repair = false, want true", itemID)
	}
}
