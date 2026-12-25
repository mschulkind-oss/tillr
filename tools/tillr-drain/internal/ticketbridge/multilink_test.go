package ticketbridge

import (
	"context"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func TestTicketBridgeOutboxKeysIncludeEachLink(t *testing.T) {
	t.Parallel()
	_, st := openTestStore(t)
	now := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	itemID := seedInboundItem(t, st, "fb", "T-ONE", now)
	if err := st.WriteTx(context.Background(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`
			INSERT INTO external_ticket_links(link_id,item_id,bridge_name,direction,external_id,active,created_at,updated_at)
			VALUES('link-second',?,'fb','inbound','T-TWO',1,?,?)`, itemID, now.UnixMilli(), now.UnixMilli()); err != nil {
			return err
		}
		return EnqueueResolved(tx, itemID, "abcdef1234567890", now)
	}); err != nil {
		t.Fatal(err)
	}
	var rows, distinct int
	if err := st.ReadTx(context.Background(), func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT count(*) FROM external_ticket_outbox`).Scan(&rows); err != nil {
			return err
		}
		return r.QueryRow(`SELECT count(DISTINCT idempotency_key) FROM external_ticket_outbox`).Scan(&distinct)
	}); err != nil {
		t.Fatal(err)
	}
	if rows != 2 || distinct != 2 {
		t.Fatalf("outbox rows/distinct keys = %d/%d, want 2/2", rows, distinct)
	}
}

func TestTicketBridgeResolvedWithoutCommitRollsBack(t *testing.T) {
	t.Parallel()
	_, st := openTestStore(t)
	now := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	itemID := seedInboundItem(t, st, "fb", "T-NO-SHA", now)
	if err := st.WriteTx(context.Background(), func(tx *store.Tx) error {
		return EnqueueResolved(tx, itemID, "", now)
	}); err == nil {
		t.Fatal("resolved transition without landing SHA committed")
	}
	var rows int
	if err := st.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT count(*) FROM external_ticket_outbox`).Scan(&rows)
	}); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Fatalf("outbox rows after rejected resolved = %d, want 0", rows)
	}
}
