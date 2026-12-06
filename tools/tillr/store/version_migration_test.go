package store_test

import (
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// legacyStore makes a store whose recorded schema is version 5, as a pre-v6 store is.
func legacyStore(t *testing.T, tables ...string) string {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "legacy.db")
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, tbl := range tables {
			if _, err := tx.Exec(`CREATE TABLE ` + tbl + ` (id TEXT PRIMARY KEY)`); err != nil {
				return err
			}
		}
		// The applied-schema record is what lets an open skip the migration; clear it so
		// this store reads as one a program has not migrated yet.
		_, err := tx.Exec(`DELETE FROM schema_migrations; INSERT INTO schema_migrations VALUES(5,1); DELETE FROM meta WHERE key LIKE 'schema.applied.%'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	return path
}

func schemaVersion(t *testing.T, path string) int {
	t.Helper()
	ctx := context.Background()
	r, err := store.OpenRead(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	var v int
	if err := r.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT max(version) FROM schema_migrations`).Scan(&v)
	}); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestVersionMigrationRefusesPreV6StoreWithoutRequiredOwners(t *testing.T) {
	restore := store.ResetVersionMigrations()
	defer restore()
	path := legacyStore(t, "item_grants", "workflow_selections")
	noop := func(context.Context, store.MigrationExec) error { return nil }
	for name, register := range map[string][]string{"none": nil, "drain only": {"drain"}, "item only": {"item"}} {
		restore := store.ResetVersionMigrations()
		for _, owner := range register {
			if err := store.RegisterVersionMigration(owner, 6, noop); err != nil {
				t.Fatal(err)
			}
		}
		s, err := store.Open(context.Background(), path, true)
		if err == nil {
			s.Close()
			restore()
			t.Fatalf("%s: a pre-v6 store opened without both v6 migrations", name)
		}
		for _, want := range []string{"tillr-store or tillr-drain", "schema version 5"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s: refusal %q does not say %q", name, err, want)
			}
		}
		for _, owner := range []string{"drain", "item"} {
			registered := false
			for _, r := range register {
				registered = registered || r == owner
			}
			if registered == strings.Contains(err.Error(), `"`+owner+`"`) {
				t.Errorf("%s: refusal %q must name exactly the unregistered owners", name, err)
			}
		}
		if v := schemaVersion(t, path); v != 5 {
			t.Errorf("%s: a refused open changed the schema to %d", name, v)
		}
		restore()
	}
}

func TestVersionMigrationAllowsLegacyItemStoreWithoutDrain(t *testing.T) {
	restore := store.ResetVersionMigrations()
	defer restore()
	path := legacyStore(t, "item_grants")
	ran := false
	if err := store.RegisterVersionMigration("item", 6, func(context.Context, store.MigrationExec) error {
		ran = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(context.Background(), path, true)
	if err != nil {
		t.Fatalf("item-only legacy store refused without drain: %v", err)
	}
	s.Close()
	if !ran {
		t.Fatal("item migration did not run")
	}
	if v := schemaVersion(t, path); v != store.SchemaVersion {
		t.Errorf("schema = %d, want %d", v, store.SchemaVersion)
	}
}

func TestVersionMigrationRunsInOrderAndMarksSchemaAtomically(t *testing.T) {
	restore := store.ResetVersionMigrations()
	defer restore()
	path := legacyStore(t, "item_grants", "workflow_selections")
	var ran []string
	step := func(name string) store.VersionMigrationFunc {
		return func(context.Context, store.MigrationExec) error { ran = append(ran, name); return nil }
	}
	// Registered out of order: the run is (version, owner) order.
	for _, reg := range []struct {
		owner   string
		version int
	}{{"item", 6}, {"drain", 6}, {"late", store.SchemaVersion + 1}} {
		if err := store.RegisterVersionMigration(reg.owner, reg.version, step(reg.owner)); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.RegisterVersionMigration("item", 6, step("replacement")); err != nil {
		t.Fatalf("the same (owner, version) registered again = %v, want a no-op", err)
	}
	if err := store.RegisterVersionMigration("", 6, step("x")); err == nil {
		t.Fatal("a registration with no owner was accepted")
	}
	s, err := store.Open(context.Background(), path, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	if want := []string{"drain", "item"}; !reflect.DeepEqual(ran, want) {
		t.Errorf("steps ran %v, want %v (a step above SchemaVersion never runs)", ran, want)
	}
	if v := schemaVersion(t, path); v != store.SchemaVersion {
		t.Errorf("schema = %d, want %d", v, store.SchemaVersion)
	}
	ran = nil
	s, err = store.Open(context.Background(), path, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	if len(ran) != 0 {
		t.Errorf("an already-migrated store ran %v again", ran)
	}
}

func TestVersionMigrationFailureLeavesStoreUnmarked(t *testing.T) {
	restore := store.ResetVersionMigrations()
	defer restore()
	path := legacyStore(t, "item_grants", "workflow_selections")
	noop := func(context.Context, store.MigrationExec) error { return nil }
	fail := func(ctx context.Context, tx store.MigrationExec) error {
		_, err := tx.ExecContext(ctx, `CREATE TABLE half_done(x)`)
		if err != nil {
			return err
		}
		return context.DeadlineExceeded
	}
	if err := store.RegisterVersionMigration("drain", 6, fail); err != nil {
		t.Fatal(err)
	}
	if err := store.RegisterVersionMigration("item", 6, noop); err != nil {
		t.Fatal(err)
	}
	if s, err := store.Open(context.Background(), path, true); err == nil {
		s.Close()
		t.Fatal("a failing step still opened the store")
	}
	if v := schemaVersion(t, path); v != 5 {
		t.Errorf("schema = %d after a failed step, want 5", v)
	}
}

func TestFreshAndCurrentStoresOpenWithoutVersionSteps(t *testing.T) {
	restore := store.ResetVersionMigrations()
	defer restore()
	path := filepath.Join(t.TempDir(), "fresh.db")
	for range 2 {
		s, err := store.Open(context.Background(), path, true)
		if err != nil {
			t.Fatalf("fresh/current store refused with no version steps: %v", err)
		}
		s.Close()
	}
}
