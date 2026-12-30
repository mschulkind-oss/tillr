package store_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const appendHookSchemaKind = "test.append-hook-schema"

func init() {
	if err := event.Register(appendHookSchemaKind, "store"); err != nil {
		panic(err)
	}
	if err := store.RegisterAppendHook(func(tx *store.Tx, e event.Event, seq int64) error {
		if e.Kind != appendHookSchemaKind {
			return nil
		}
		_, err := tx.Exec(`INSERT INTO meta(key, value) VALUES('test.hook_ran', '1')
			ON CONFLICT(key) DO UPDATE SET value = value + 1`)
		return err
	}); err != nil {
		panic(err)
	}
}

// Append hooks write current-schema projections, so an append to a store that has not been
// migrated yet records the event and runs none of them.
func TestAppendHooksRunOnlyAtCurrentSchema(t *testing.T) {
	for _, tc := range []struct {
		name    string
		version int
		migrate bool
		hookRan bool
	}{
		{"older schema, opened without migrating", store.SchemaVersion - 1, false, false},
		{"current schema, opened without migrating", store.SchemaVersion, false, true},
		{"older schema, migrated by this open", store.SchemaVersion - 1, true, true},
		{"current schema, opened to migrate", store.SchemaVersion, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			path := filepath.Join(t.TempDir(), "state.db")
			s, err := store.Open(ctx, path, true)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				_, err := tx.Exec(`DELETE FROM schema_migrations;
					DELETE FROM meta WHERE key LIKE 'schema.applied.%'`)
				if err != nil {
					return err
				}
				_, err = tx.Exec(`INSERT INTO schema_migrations(version, applied_at) VALUES(?, 0)`, tc.version)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}

			if s, err = store.Open(ctx, path, tc.migrate); err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				_, err := tx.Append(event.Event{Kind: appendHookSchemaKind, Payload: []byte(`{}`), At: time.Now()})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			ran, err := s.Meta("test.hook_ran")
			if err != nil {
				t.Fatal(err)
			}
			if (ran != nil) != tc.hookRan {
				t.Errorf("append hook ran = %v, want %v", ran != nil, tc.hookRan)
			}
			if err := s.ReadTx(ctx, func(r *store.Reader) error {
				var n int
				if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind = ?`, appendHookSchemaKind).Scan(&n); err != nil {
					return err
				}
				if n != 1 {
					t.Errorf("appended events = %d, want 1", n)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
