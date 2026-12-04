package drain

import (
	"context"
	"io"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/invariants"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func TestDrainCreationStampsIntakeSourceGenerated(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	// 1. defect.go: fileDefectItem stamps intake_source = "generated".
	l := &Loop{cfg: LoopConfig{
		Store:  storePath,
		Report: io.Discard,
		Now:    func() time.Time { return time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC) },
	}}
	defectID, err := l.fileDefectItem(ctx, "item-reporter", Obstacle{
		Kind: ObstacleTooling,
		Fields: map[string]string{
			"COMMAND":  "just test-tool",
			"PATHS":    "tools/tillr-gate/",
			"EVIDENCE": "tool broke",
		},
	})
	if err != nil {
		t.Fatalf("fileDefectItem: %v", err)
	}

	// 2. internal/invariants/file.go: invariants.File stamps intake_source = "generated".
	filed, err := invariants.File(ctx, invariants.Filing{
		Store:   storePath,
		Prefix:  DefectItemPrefix,
		Utility: Utility,
		Version: Version,
		Seat:    TrunkFixerSeat,
		Rank:    TrunkFixerRank,
		Now:     time.Date(2026, 12, 2, 0, 1, 0, 0, time.UTC),
	}, []invariants.Violation{{
		Kind:    "test-invariant",
		Subject: "subject-1",
	}})
	if err != nil {
		t.Fatalf("invariants.File: %v", err)
	}
	if len(filed) != 1 {
		t.Fatalf("filed=%d want 1", len(filed))
	}

	rs, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	if err := rs.ReadTx(ctx, func(r *store.Reader) error {
		for _, id := range []string{defectID, filed[0].ItemID} {
			var got string
			if err := r.QueryRow(`SELECT intake_source FROM items WHERE item_id = ?`, id).Scan(&got); err != nil {
				t.Fatalf("read intake_source for %s: %v", id, err)
			}
			if got != item.IntakeSourceGenerated {
				t.Errorf("%s intake_source=%q want %q", id, got, item.IntakeSourceGenerated)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
