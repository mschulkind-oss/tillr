package stager

import (
	"context"
	"encoding/json"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// writeForkSafe writes a file while holding the fork lock, so a concurrent fork
// never inherits the file open for writing (which would fail an exec of it with
// "text file busy").
func writeForkSafe(path string, data []byte, perm os.FileMode) error {
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	return os.WriteFile(path, data, perm)
}

// seedStagedItem files one item the stager can read, through the same apply the item face
// uses: a store seeded by hand would keep passing after the record's shape moved.
func seedStagedItem(t *testing.T, storePath, itemID string, allowed ...string) {
	t.Helper()
	ctx := context.Background()
	payload, err := json.Marshal(map[string]any{
		"item_id":       itemID,
		"title":         "the item " + itemID,
		"body_ref":      "briefs/" + itemID + ".md",
		"state":         "in-queue",
		"blocked_by":    []string{},
		"allowed_paths": allowed,
		"criteria": []map[string]string{
			{"criterion_id": "c1", "text": "the first criterion of " + itemID, "state": ""},
		},
	})
	if err != nil {
		t.Fatalf("encoding the item failed: %v", err)
	}
	s, err := store.InitFixture(ctx, storePath)
	if err != nil {
		t.Fatalf("creating the fixture store failed: %v", err)
	}
	defer s.Close()
	env := record.Envelope{
		RecordVersion: record.SupportedVersion,
		Kind:          item.RecordKind,
		ID:            "item-" + itemID,
		Producer:      record.Producer{System: record.System, Utility: drainmodel.Utility, Version: drainmodel.Version},
		CreatedAt:     time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC),
		Payload:       payload,
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.Apply(ctx, tx, env)
		return err
	}); err != nil {
		t.Fatalf("seeding the item failed: %v", err)
	}
}
