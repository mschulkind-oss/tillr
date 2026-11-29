package item

import (
	"context"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// An agent's verdict that names no amendment was judged before any amendment, so it is
// stale once the item has one; the same verdict on an unamended item is not.
func TestAgentVerdictWithoutAmendmentIsStaleOnceAmended(t *testing.T) {
	ctx := context.Background()
	s, itemID := openSplitTestStore(t)
	check := func(v verdictPayload) error {
		var err error
		if rerr := s.ReadTx(ctx, func(r *store.Reader) error { err = checkAmendmentBinding(r, v); return nil }); rerr != nil {
			t.Fatal(rerr)
		}
		return err
	}
	agent := verdictPayload{ItemID: itemID, ActorKind: ActorAgent}
	if err := check(agent); err != nil {
		t.Fatalf("unamended item: %v", err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO request_amendments(amendment_id, item_id, seq, design_run_id, call_ids_json, statement_json, content_hash, created_at)
			VALUES ('amend-1', ?, 1, 'run', '[]', '{}', 'h', '2026-11-29T00:00:00Z')`, itemID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := check(agent); err == nil {
		t.Fatal("an agent verdict naming no amendment passed on an amended item")
	}
	agent.AmendmentID = "amend-1"
	if err := check(agent); err != nil {
		t.Fatalf("latest amendment: %v", err)
	}
}
