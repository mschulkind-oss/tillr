package main

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
	_ "modernc.org/sqlite"
)

func openPassesStampStore(t *testing.T) (*store.Store, string) {
	t.Helper()
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s, storePath
}

func TestPassesExtraStampReadsHealthyStore(t *testing.T) {
	s, _ := openPassesStampStore(t)
	err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		stamp, err := passesExtraStamp(r, "")
		if err != nil {
			return err
		}
		if stamp == "" {
			t.Fatal("healthy store produced an empty fingerprint")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Each source the fingerprint reads must fail the stamp when it cannot be read in full,
// rather than returning a partial fingerprint that could match a stored one.
func TestPassesExtraStampFailsWhenSourceUnreadable(t *testing.T) {
	cases := []struct {
		name string
		stmt string
	}{
		{"dispatches_query", `DROP TABLE dispatches`},
		{"drain_passes_query", `DROP TABLE drain_passes`},
		{"drain_sessions_query", `ALTER TABLE drain_sessions RENAME COLUMN started_at TO started_x`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, storePath := openPassesStampStore(t)
			db, err := sql.Open("sqlite", "file:"+storePath)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(c.stmt); err != nil {
				t.Fatalf("break source: %v", err)
			}
			db.Close()
			if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
				if _, err := passesExtraStamp(r, ""); err == nil {
					t.Fatal("passesExtraStamp returned no error for an unreadable source")
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
