package outsidework

import (
	"context"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

// A surface-and-block-self settled against a source item that went closed before the
// settle must refuse cleanly: the closed item keeps its state, and no error escapes that
// would settle the run as a failure.
func TestSurfaceBlockOnClosedSourceRefusesCleanly(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath, now := setupOutsideWorkStore(t, "item-a", "item-b")

	s, err := store.Open(ctx, dbPath, true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = 'closed' WHERE item_id = 'item-a'`)
		return err
	}); err != nil {
		t.Fatalf("close item-a: %v", err)
	}
	s.Close()

	res, err := SettleSurfaceBlock(ctx, "", dbPath, "item-a", "run-a-closed", item.OutsideWorkEntry{
		Title: "Title for item-b",
		Words: "Needs item-b first.",
	}, settings.OutsideWorkSettings{MaxBlockChainDepth: 2}, now)
	if err != nil {
		t.Fatalf("SettleSurfaceBlock(closed source): unexpected error %v", err)
	}
	if !res.Refused || res.RefusalReason != "item-already-terminal" {
		t.Fatalf("res = %+v, want Refused with %s", res, "item-already-terminal")
	}

	sr, err := store.OpenRead(ctx, dbPath)
	if err != nil {
		t.Fatalf("store.OpenRead: %v", err)
	}
	defer sr.Close()
	var state string
	if err := sr.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT state FROM items WHERE item_id = 'item-a'`).Scan(&state)
	}); err != nil {
		t.Fatalf("read item-a: %v", err)
	}
	if state != "closed" {
		t.Fatalf("item-a state = %q, want closed", state)
	}
}
