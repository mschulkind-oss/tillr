package store_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func TestDSTBugClass_PreviousSchemaMigratesAndRoundTrips(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "previous.sqlite3")

	first, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS roundtrip(id TEXT PRIMARY KEY, value TEXT)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO roundtrip(id,value) VALUES('before','old')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES(100,'watch.test',NULL,NULL,?)`, string(json.RawMessage(`{"nullable":"before"}`))); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM schema_migrations`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO schema_migrations(version,applied_at) VALUES(9,1)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	migrated, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatalf("previous-schema fixture did not migrate: %v", err)
	}
	defer migrated.Close()

	if err := migrated.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE roundtrip SET value='changed' WHERE id='before'`); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("changed-row round trip failed: %v", err)
	}

	var value string
	var nullableType string
	if err := migrated.ReadTx(ctx, func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT value FROM roundtrip WHERE id='before'`).Scan(&value); err != nil {
			return err
		}
		events, err := r.Events(0)
		if err != nil {
			return err
		}
		for _, e := range events {
			if e.Kind == "watch.test" {
				nullableType = e.ObjectType
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("round-trip scan mismatch: %v", err)
	}
	if value != "changed" {
		t.Fatalf("changed row = %q, want changed", value)
	}
	if nullableType != "" {
		t.Fatalf("nullable object_type scanned as %q, want empty", nullableType)
	}
	if v, err := migrated.SchemaVersion(); err != nil || v != store.SchemaVersion {
		t.Fatalf("schema version = %d, err=%v; want %d", v, err, store.SchemaVersion)
	}
}
