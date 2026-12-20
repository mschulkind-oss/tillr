package schema_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	_ "github.com/mschulkind-oss/tillr-item/schema"
	"github.com/mschulkind-oss/tillr/store"
)

func TestExternalTicketSchemaInitializationAndConstraints(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "store.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// Verify all three tables and both indexes exist.
	if err := s.ReadTx(ctx, func(tx *store.Reader) error {
		for _, table := range []string{"external_ticket_links", "external_ticket_cursors", "external_ticket_outbox", "external_ticket_triage"} {
			var name string
			if err := tx.QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&name); err != nil {
				t.Fatalf("table %s missing: %v", table, err)
			}
		}
		for _, idx := range []string{"external_ticket_links_item", "external_ticket_links_inbound_active", "external_ticket_outbox_ready"} {
			var name string
			if err := tx.QueryRow(`SELECT name FROM sqlite_master WHERE type='index' AND name=?`, idx).Scan(&name); err != nil {
				t.Fatalf("index %s missing: %v", idx, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Seed two items for foreign-key checks.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, id := range []string{"item-1", "item-2"} {
			if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, updated_at) VALUES (?, ?, 'in-queue', 1)`, id, id); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Active inbound link uniqueness: (bridge_name, external_id) WHERE direction='inbound' AND active=1.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO external_ticket_links(link_id, item_id, bridge_name, direction, external_id, active, created_at, updated_at)
			VALUES ('lnk-1', 'item-1', 'bridge-a', 'inbound', 'EXT-1', 1, 100, 100)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Second active inbound link for the same (bridge_name, external_id) must fail.
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO external_ticket_links(link_id, item_id, bridge_name, direction, external_id, active, created_at, updated_at)
			VALUES ('lnk-dup', 'item-2', 'bridge-a', 'inbound', 'EXT-1', 1, 101, 101)`)
		return err
	})
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "unique") {
		t.Fatalf("duplicate active inbound link err = %v, want UNIQUE constraint failure", err)
	}

	// Deactivating lnk-1 allows a new active inbound link for the same (bridge_name, external_id) (reopened follow-up).
	// Outbound links are not constrained by external_ticket_links_inbound_active.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE external_ticket_links SET active = 0 WHERE link_id = 'lnk-1'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO external_ticket_links(link_id, item_id, bridge_name, direction, external_id, active, created_at, updated_at)
			VALUES ('lnk-2', 'item-2', 'bridge-a', 'inbound', 'EXT-1', 1, 102, 102)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO external_ticket_links(link_id, item_id, bridge_name, direction, external_id, active, created_at, updated_at)
			VALUES ('lnk-out', 'item-1', 'bridge-a', 'outbound', 'EXT-1', 1, 103, 103)`); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("reopened inbound + outbound links failed: %v", err)
	}

	// Cursor primary key uniqueness.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO external_ticket_cursors(bridge_name, cursor, updated_at) VALUES ('bridge-a', '1:10', 100)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO external_ticket_cursors(bridge_name, cursor, updated_at) VALUES ('bridge-a', '1:11', 101)`)
		return err
	})
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "unique") {
		t.Fatalf("duplicate cursor err = %v, want UNIQUE constraint failure", err)
	}

	// Outbox idempotency_key uniqueness.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO external_ticket_outbox(link_id, item_id, bridge_name, external_id, operation, payload_json, idempotency_key, created_at)
			VALUES ('lnk-1', 'item-1', 'bridge-a', 'EXT-1', 'update', '{}', 'key-1', 100)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO external_ticket_outbox(link_id, item_id, bridge_name, external_id, operation, payload_json, idempotency_key, created_at)
			VALUES ('lnk-1', 'item-1', 'bridge-a', 'EXT-1', 'update', '{}', 'key-1', 101)`)
		return err
	})
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "unique") {
		t.Fatalf("duplicate outbox idempotency_key err = %v, want UNIQUE constraint failure", err)
	}
}
