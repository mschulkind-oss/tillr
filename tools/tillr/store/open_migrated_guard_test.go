package store_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func TestOpenMigratedGuardAgainstActiveOlderLoopOwner(t *testing.T) {
	setupStore := func(t *testing.T, version int) string {
		t.Helper()
		ctx := context.Background()
		path := filepath.Join(t.TempDir(), "state.db")
		s, err := store.Open(ctx, path, true)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			if _, err := tx.Exec(`DELETE FROM schema_migrations;
				DELETE FROM meta WHERE key LIKE 'schema.applied.%'`); err != nil {
				return err
			}
			if version > 0 {
				if _, err := tx.Exec(`INSERT INTO schema_migrations(version, applied_at) VALUES(?, 0)`, version); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		return path
	}

	t.Run("refuses OpenMigrated when active owner holds older store", func(t *testing.T) {
		ctx := context.Background()
		older := store.SchemaVersion - 1
		path := setupStore(t, older)

		owner, err := store.OwnCheckpoints(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		defer owner.Close(ctx)

		s, err := store.OpenMigrated(ctx, path, store.WithPrivateConnections())
		if !errors.Is(err, store.ErrOwnerRunning) {
			if s != nil {
				s.Close()
			}
			t.Fatalf("OpenMigrated err = %v, want ErrOwnerRunning", err)
		}

		r, err := store.OpenRead(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		if got, err := r.SchemaVersion(); err != nil || got != older {
			t.Fatalf("schema version = %d (%v), want %d (must not migrate)", got, err, older)
		}
	})

	t.Run("allows OpenMigrated when active owner holds current schema store", func(t *testing.T) {
		ctx := context.Background()
		path := setupStore(t, store.SchemaVersion)

		owner, err := store.OwnCheckpoints(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		defer owner.Close(ctx)

		s, err := store.OpenMigrated(ctx, path, store.WithPrivateConnections())
		if err != nil {
			t.Fatalf("OpenMigrated on current schema with active owner failed: %v", err)
		}
		defer s.Close()
		if got, err := s.SchemaVersion(); err != nil || got != store.SchemaVersion {
			t.Fatalf("schema version = %d (%v), want %d", got, err, store.SchemaVersion)
		}
	})

	t.Run("allows OpenMigrated on older store when no owner is running", func(t *testing.T) {
		ctx := context.Background()
		path := setupStore(t, store.SchemaVersion-1)

		s, err := store.OpenMigrated(ctx, path, store.WithPrivateConnections())
		if err != nil {
			t.Fatalf("OpenMigrated on older schema without owner failed: %v", err)
		}
		defer s.Close()
		if got, err := s.SchemaVersion(); err != nil || got != store.SchemaVersion {
			t.Fatalf("schema version = %d (%v), want %d", got, err, store.SchemaVersion)
		}
	})

	t.Run("allows loop Open(create=true) on older store even with active owner", func(t *testing.T) {
		ctx := context.Background()
		path := setupStore(t, store.SchemaVersion-1)

		owner, err := store.OwnCheckpoints(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		defer owner.Close(ctx)

		s, err := store.Open(ctx, path, true, store.WithPrivateConnections())
		if err != nil {
			t.Fatalf("Open(create=true) with active owner failed: %v", err)
		}
		defer s.Close()
		if got, err := s.SchemaVersion(); err != nil || got != store.SchemaVersion {
			t.Fatalf("schema version = %d (%v), want %d", got, err, store.SchemaVersion)
		}
	})
}
