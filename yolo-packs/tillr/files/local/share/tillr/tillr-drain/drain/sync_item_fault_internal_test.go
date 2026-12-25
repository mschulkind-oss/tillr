package drain

import (
	"context"
	"encoding/json"
	"io"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

// syncFaultItemRecord is an item.record for a fixture store: an item in state with no criteria.
func syncFaultItemRecord(t *testing.T, itemID, state string) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"record_version": 1,
		"kind":           "item.record",
		"id":             "item-" + itemID,
		"producer":       map[string]string{"system": "tillr", "utility": "drain", "version": "0.1.0"},
		"created_at":     "2026-11-10T00:00:00Z",
		"payload": map[string]any{
			"item_id": itemID, "title": "the item " + itemID, "state": state,
			"blocked_by": []string{}, "rank": "", "allowed_paths": []string{"items/" + itemID + "/"},
			"criteria": []any{},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// A whole-document sync fault is written only if the item is still live when the fault is
// appended: the terminal check runs in that write, so a finished item is skipped, not held.
func TestSyncItemFaultIsSkippedForAnItemFinishedBeforeTheWrite(t *testing.T) {
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "state.db")
	loop := &Loop{cfg: LoopConfig{Store: storePath, Report: io.Discard, Now: time.Now}}
	seed := func(records ...json.RawMessage) {
		t.Helper()
		s, err := store.InitFixture(ctx, storePath)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		raw, err := json.Marshal(map[string]any{
			"kind":    "fixture.seed",
			"payload": map[string]any{"records": records},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Seed(ctx, raw); err != nil {
			t.Fatalf("seeding the store: %v", err)
		}
	}
	seed(syncFaultItemRecord(t, "item-done", "resolved-elsewhere"), syncFaultItemRecord(t, "item-open", "in-queue"))

	recorded, err := loop.holdSyncItemFault(ctx, "item-done", "the definition differs")
	if err != nil {
		t.Fatalf("holding a finished item: %v", err)
	}
	if recorded {
		t.Fatal("a fault was recorded on a finished item")
	}
	if faults := readItemFaultsForTest(t, storePath); len(faults) != 0 {
		t.Fatalf("faults on a finished item: %+v", faults)
	}

	recorded, err = loop.holdSyncItemFault(ctx, "item-open", "the definition differs")
	if err != nil {
		t.Fatalf("holding a live item: %v", err)
	}
	if !recorded {
		t.Fatal("a live item's sync fault was not recorded")
	}
	if _, ok := readItemFaultsForTest(t, storePath)["item-open"]; !ok {
		t.Fatal("the live item has no recorded fault")
	}
}

func readItemFaultsForTest(t *testing.T, storePath string) map[string]ItemFault {
	t.Helper()
	s, err := store.OpenRead(context.Background(), storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var faults map[string]ItemFault
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var err error
		faults, err = ReadItemFaults(r)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return faults
}
