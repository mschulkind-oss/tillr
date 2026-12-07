package item_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/statemachine"
	"github.com/mschulkind-oss/tillr/store"
)

func TestDeclaredItemMachineRejectsUndeclaredSQLMove(t *testing.T) {
	ctx := context.Background()
	d, err := definition.GitLanding()
	if err != nil {
		t.Fatal(err)
	}
	m := item.DeclaredItemMachine(d)
	if m.Table != "items" {
		t.Fatalf("declared table = %q", m.Table)
	}
	// The live items table is created by the store's own schema, so the proof
	// runs the same declaration against a separate fixture table.
	m.Table = "fixture_items"
	ddl, err := statemachine.Compile(m)
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.InitFixture(ctx, filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	exec := func(q string, args ...any) error {
		return s.WriteTx(ctx, func(tx *store.Tx) error { _, err := tx.Exec(q, args...); return err })
	}
	if err := exec("CREATE TABLE fixture_items (item_id TEXT PRIMARY KEY, " + ddl.StateColumn + ", " + ddl.GenerationColumn + ")"); err != nil {
		t.Fatal(err)
	}
	for _, q := range ddl.Triggers {
		if err := exec(q); err != nil {
			t.Fatal(err)
		}
	}
	// Go-to-SQLite parity over every pair: SQL accepts a move exactly when the
	// definition lists it (same-state writes are not moves and always pass).
	for _, from := range d.States {
		for _, to := range d.States {
			name := "p-" + from + "-" + to
			// Seed through the one legal path: insert in an initial state, then
			// force the state with triggers bypassed by recreating the row.
			seed(t, s, m, from)
			err := exec("UPDATE fixture_items SET state = ? WHERE item_id = 'x'", to)
			want := from == to || d.Allows(from, to)
			if (err == nil) != want {
				t.Errorf("%s: sql accepted=%v, definition allows=%v (%v)", name, err == nil, want, err)
			}
		}
	}
	seed(t, s, m, d.States[0])
	if err := exec("UPDATE fixture_items SET state = 'no-such-state' WHERE item_id = 'x'"); err == nil {
		t.Error("unknown label accepted")
	}
	if err := exec("INSERT INTO fixture_items (item_id, state) VALUES ('y', 'no-such-state')"); err == nil {
		t.Error("unknown label inserted")
	}
	// DELETE plus reinsert would skip an edge; deletion is refused outright.
	if err := exec("DELETE FROM fixture_items WHERE item_id = 'x'"); err == nil {
		t.Error("delete accepted")
	}
	if err := exec("INSERT INTO fixture_items (item_id, state) VALUES ('z', 'landed')"); err == nil {
		t.Error("insert in a non-initial state accepted")
	}
}

// seed leaves one row 'x' in the given state by dropping the triggers, writing
// the row and restoring the triggers: only the test needs to reach every state.
func seed(t *testing.T, s *store.Store, m statemachine.Declaration, state string) {
	t.Helper()
	ddl, _ := statemachine.Compile(m)
	err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		for _, name := range []string{"insert", "update", "delete"} {
			if _, err := tx.Exec("DROP TRIGGER IF EXISTS fixture_items_sm_" + name); err != nil {
				return err
			}
		}
		if _, err := tx.Exec("DELETE FROM fixture_items"); err != nil {
			return err
		}
		if _, err := tx.Exec("INSERT INTO fixture_items (item_id, state) VALUES ('x', ?)", state); err != nil {
			return err
		}
		for _, q := range ddl.Triggers {
			if _, err := tx.Exec(q); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestDeclaredItemMachineInstallsTriggersOnFreshStore(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "live.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var n int
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		return tx.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='trigger' AND name LIKE 'items_sm_%'").Scan(&n)
	})
	if err != nil || n != 3 {
		t.Fatalf("fresh store has %d state-machine triggers (%v), want 3", n, err)
	}
}

func TestDefaultItemMachineMatchesSpecAndSQLiteDDL(t *testing.T) {
	d, err := definition.GitLanding()
	if err != nil {
		t.Fatal(err)
	}
	decl := item.DeclaredItemMachine(d)
	ddl, err := statemachine.CompileSQLiteDDL(decl)
	if err != nil {
		t.Fatal(err)
	}
	sqlBytes, err := os.ReadFile("item-store.sql")
	if err != nil {
		t.Fatalf("reading item-store.sql: %v", err)
	}
	sqlText := string(sqlBytes)
	if !strings.Contains(sqlText, ddl.StateColumn) {
		t.Errorf("item-store.sql missing state column DDL %q", ddl.StateColumn)
	}
	if !strings.Contains(sqlText, ddl.GenerationColumn) {
		t.Errorf("item-store.sql missing generation column DDL %q", ddl.GenerationColumn)
	}
	for _, trig := range ddl.Triggers {
		if !strings.Contains(sqlText, trig) {
			t.Errorf("item-store.sql missing trigger:\n%s", trig)
		}
	}

	smBytes, err := os.ReadFile("item-store.sm")
	if err != nil {
		t.Fatalf("reading item-store.sm: %v", err)
	}
	var specEdges [][2]string
	for _, line := range strings.Split(string(smBytes), "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) >= 5 && fields[0] == "from" && fields[2] == "on" && fields[4] == "->" && len(fields) >= 6 {
			specEdges = append(specEdges, [2]string{fields[1], fields[5]})
		}
	}
	if len(specEdges) != len(decl.Edges) {
		t.Fatalf("item-store.sm has %d edges, DeclaredItemMachine(GitLanding) has %d", len(specEdges), len(decl.Edges))
	}
	for _, e := range specEdges {
		if _, ok := decl.Edge(e[0], e[1]); !ok {
			t.Errorf("item-store.sm edge %s -> %s missing from DeclaredItemMachine", e[0], e[1])
		}
	}
}

func TestHoldStoreSQLiteDDLParityAndTriggers(t *testing.T) {
	ctx := context.Background()
	decl := item.DeclaredHoldMachine()
	ddl, err := statemachine.CompileSQLiteDDL(decl)
	if err != nil {
		t.Fatal(err)
	}
	sqlBytes, err := os.ReadFile("hold-store.sql")
	if err != nil {
		t.Fatalf("reading hold-store.sql: %v", err)
	}
	sqlText := string(sqlBytes)
	for _, trig := range ddl.Triggers {
		if !strings.Contains(sqlText, trig) {
			t.Errorf("hold-store.sql missing trigger:\n%s", trig)
		}
	}

	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "hold.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	exec := func(q string, args ...any) error {
		return s.WriteTx(ctx, func(tx *store.Tx) error { _, err := tx.Exec(q, args...); return err })
	}
	// Non-initial insert must abort.
	if err := exec(`INSERT INTO holds (hold_id, item_id, state, generation, cause, authorized_mover, created_at, updated_at) VALUES ('h1', 'i1', 'cleared', 1, 'dependency', 'drain', 1, 1)`); err == nil {
		t.Fatal("expected BEFORE INSERT trigger to reject non-initial hold state")
	}
	// Initial insert succeeds.
	if err := exec(`INSERT INTO holds (hold_id, item_id, state, generation, cause, authorized_mover, created_at, updated_at) VALUES ('h1', 'i1', 'active', 1, 'dependency', 'drain', 1, 1)`); err != nil {
		t.Fatalf("initial hold insert failed: %v", err)
	}
	// Non-reclaimable delete must abort.
	if err := exec(`DELETE FROM holds WHERE hold_id = 'h1'`); err == nil {
		t.Fatal("expected BEFORE DELETE trigger to reject hold delete")
	}
	// Terminal escape must abort.
	if err := exec(`UPDATE holds SET state = 'cleared' WHERE hold_id = 'h1'`); err != nil {
		t.Fatalf("active -> cleared failed: %v", err)
	}
	if err := exec(`UPDATE holds SET state = 'active' WHERE hold_id = 'h1'`); err == nil {
		t.Fatal("expected BEFORE UPDATE trigger to reject cleared -> active")
	}
}
