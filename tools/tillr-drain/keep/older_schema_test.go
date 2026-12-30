package keep

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	_ "github.com/mschulkind-oss/tillr-drain/schema"
	"github.com/mschulkind-oss/tillr/store"
)

func TestOperatorStartRequestSchemaRange(t *testing.T) {
	for _, tc := range []struct {
		name    string
		version int
		filed   bool
	}{
		{"unversioned", 0, false},
		{"older supported", store.SchemaVersion - 1, true},
		{"current", store.SchemaVersion, true},
		{"newer", store.SchemaVersion + 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			root := t.TempDir()
			path := filepath.Join(root, ".tillr", "state.db")
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			s, err := store.Open(ctx, path, true)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				if tc.version < store.SchemaVersion {
					// What schema 10 added: a store that only has its version row rewound
					// still has these and hides a projection written too early.
					if _, err := tx.Exec(`DROP TABLE active_item_pending_events;
						DROP TABLE active_item_work;
						DROP INDEX events_pending_item;
						DELETE FROM meta WHERE key IN ('projection_head_seq', 'pending_projection_rebuild_v2')
							OR key LIKE 'schema.applied.%'`); err != nil {
						return err
					}
				}
				if _, err := tx.Exec(`DELETE FROM schema_migrations`); err != nil || tc.version == 0 {
					return err
				}
				_, err := tx.Exec(`INSERT INTO schema_migrations(version, applied_at) VALUES(?, 0)`, tc.version)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}

			err = recordOperatorStartRequest(root, nil, "operator start (tillr-drain keep)")
			if (err == nil) != tc.filed {
				t.Fatalf("recordOperatorStartRequest at schema %d: err = %v, want filed = %v", tc.version, err, tc.filed)
			}
			want := 0
			if tc.filed {
				want = 1
			}
			if got := len(readRestartRequests(t, path)); got != want {
				t.Errorf("restart requests = %d, want %d", got, want)
			}
			r, err := store.OpenRead(ctx, path)
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			if got, err := r.SchemaVersion(); err != nil || got != tc.version {
				t.Errorf("schema version = %d (%v), want %d", got, err, tc.version)
			}
		})
	}
}
