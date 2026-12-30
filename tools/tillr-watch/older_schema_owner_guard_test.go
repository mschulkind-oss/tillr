package main

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func TestWatchRefusesToMigrateOlderStoreWithActiveLoopOwner(t *testing.T) {
	ctx := context.Background()
	s, rules := fixture(t, false)
	path := s.Path()
	older := store.SchemaVersion - 1
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`DELETE FROM schema_migrations;
			DELETE FROM meta WHERE key LIKE 'schema.applied.%'`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO schema_migrations(version, applied_at) VALUES(?, 0)`, older)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	owner, err := store.OwnCheckpoints(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close(ctx)

	var out, stderr bytes.Buffer
	code := run(ctx, []string{"wait", "--store", path, "--rules", filepath.Dir(rules), "--no-shipped-rules", "--timeout", "100ms"}, &out, &stderr)
	if code == 0 {
		t.Fatalf("wait succeeded under older active owner; stdout=%q stderr=%q", out.String(), stderr.String())
	}
	if !strings.Contains(stderr.String(), "active loop") {
		t.Fatalf("stderr = %q, want active loop refusal", stderr.String())
	}

	r, err := store.OpenRead(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if got, err := r.SchemaVersion(); err != nil || got != older {
		t.Fatalf("schema version = %d (%v), want %d (must not migrate)", got, err, older)
	}
}
