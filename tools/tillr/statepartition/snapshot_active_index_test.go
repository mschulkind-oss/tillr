package statepartition

import (
	"context"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func TestReadSnapshotActiveSetParityAndBoundedRows(t *testing.T) {
	ctx := context.Background()

	read := func(t *testing.T, historical int) (Snapshot, int64) {
		t.Helper()
		path := filepath.Join(t.TempDir(), fmt.Sprintf("state-%d.db", historical))
		s, err := store.Open(ctx, path, true)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			stmts := []string{
				`CREATE TABLE items (item_id TEXT PRIMARY KEY, state TEXT NOT NULL)`,
				`CREATE INDEX items_active ON items(state, item_id) WHERE state NOT IN ('landed', 'closed', 'resolved-elsewhere')`,
				`CREATE TABLE runs (run_id TEXT PRIMARY KEY, item_id TEXT, lane_id TEXT, state TEXT NOT NULL)`,
				`CREATE INDEX runs_live ON runs(state, run_id, item_id, lane_id) WHERE state IN ('staged', 'running', 'stopping')`,
				`CREATE TABLE read_only_runs (run_id TEXT PRIMARY KEY, group_id TEXT NOT NULL, item_id TEXT NOT NULL, lane_id TEXT NOT NULL, settled INTEGER NOT NULL DEFAULT 0)`,
				`CREATE INDEX read_only_active_items ON read_only_runs(item_id, run_id, group_id, lane_id) WHERE settled=0`,
				`CREATE TABLE holds (hold_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, state TEXT NOT NULL, release_after_attempt INTEGER NOT NULL DEFAULT 0)`,
				`CREATE INDEX holds_active ON holds(item_id, hold_id, release_after_attempt) WHERE state='active'`,
				`CREATE TABLE landings (item_id TEXT NOT NULL, result TEXT NOT NULL, kind TEXT NOT NULL DEFAULT 'final')`,
				`CREATE INDEX landings_item_run ON landings(item_id)`,
				`INSERT INTO items(item_id,state) VALUES ('item-active','in-queue')`,
				`INSERT INTO runs(run_id,item_id,lane_id,state) VALUES ('run-active','item-active','lane-active','running')`,
				`INSERT INTO read_only_runs(run_id,group_id,item_id,lane_id,settled) VALUES ('ro-active','ro-group','item-active','lane-active',0)`,
				`INSERT INTO holds(hold_id,item_id,state,release_after_attempt) VALUES ('hold-active','item-active','active',1)`,
				`INSERT INTO landings(item_id,result,kind) VALUES ('item-active','landed','final')`,
			}
			for _, stmt := range stmts {
				if _, err := tx.Exec(stmt); err != nil {
					return err
				}
			}
			if historical > 0 {
				for _, stmt := range []string{
					fmt.Sprintf(`WITH RECURSIVE n(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM n WHERE x<%d) INSERT INTO items(item_id,state) SELECT printf('item-terminal-%%06d',x),'landed' FROM n`, historical),
					fmt.Sprintf(`WITH RECURSIVE n(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM n WHERE x<%d) INSERT INTO runs(run_id,item_id,lane_id,state) SELECT printf('run-terminal-%%06d',x),printf('item-terminal-%%06d',x),'', 'succeeded' FROM n`, historical),
					fmt.Sprintf(`WITH RECURSIVE n(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM n WHERE x<%d) INSERT INTO read_only_runs(run_id,group_id,item_id,lane_id,settled) SELECT printf('ro-terminal-%%06d',x),printf('ro-group-%%06d',x),printf('item-terminal-%%06d',x),'',1 FROM n`, historical),
					fmt.Sprintf(`WITH RECURSIVE n(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM n WHERE x<%d) INSERT INTO holds(hold_id,item_id,state,release_after_attempt) SELECT printf('hold-terminal-%%06d',x),printf('item-terminal-%%06d',x),'released',1 FROM n`, historical),
					fmt.Sprintf(`WITH RECURSIVE n(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM n WHERE x<%d) INSERT INTO landings(item_id,result,kind) SELECT printf('item-terminal-%%06d',x),'landed','final' FROM n`, historical),
				} {
					if _, err := tx.Exec(stmt); err != nil {
						return err
					}
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		before := store.SQLRowsRead()
		var snap Snapshot
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			var err error
			snap, err = ReadSnapshot(r)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return snap, store.SQLRowsRead() - before
	}

	small, smallRows := read(t, 0)
	large, largeRows := read(t, 10_000)
	if !reflect.DeepEqual(small, large) {
		t.Fatalf("active snapshot changed with history\nsmall: %+v\nlarge: %+v", small, large)
	}
	if smallRows != largeRows {
		t.Fatalf("ReadSnapshot rows read = %d with no history, %d with 10,000 terminal rows per table", smallRows, largeRows)
	}
	if len(large.Items) != 1 || len(large.Runs) != 1 || len(large.Receipts) != 1 || len(large.Holds) != 1 {
		t.Fatalf("active snapshot = %+v, want one active item, run, receipt, and hold", large)
	}
}

func TestReadSnapshotForItemsPreservesTerminalPointLookups(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`
CREATE TABLE items(item_id TEXT PRIMARY KEY, state TEXT NOT NULL);
CREATE TABLE landings(item_id TEXT NOT NULL, result TEXT NOT NULL, kind TEXT NOT NULL);
INSERT INTO items(item_id,state) VALUES ('item-terminal','landed');
INSERT INTO landings(item_id,result,kind) VALUES ('item-terminal','landed','final');`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		full, err := ReadSnapshot(r)
		if err != nil {
			return err
		}
		if len(full.Items) != 0 || len(full.Receipts) != 0 {
			t.Fatalf("full active snapshot retained terminal item: %+v", full)
		}
		scoped, err := ReadSnapshotForItems(r, []string{"item-terminal"})
		if err != nil {
			return err
		}
		if len(scoped.Items) != 1 || scoped.Items[0].State != "landed" || len(scoped.Receipts) != 1 {
			t.Fatalf("terminal point lookup = %+v", scoped)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestReadSnapshotActiveQueriesUsePartialIndexes(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, stmt := range []string{
			`CREATE TABLE items (item_id TEXT PRIMARY KEY, state TEXT NOT NULL, rank TEXT NOT NULL DEFAULT '')`,
			`CREATE INDEX items_active ON items(state, rank, item_id) WHERE state NOT IN ('landed', 'closed', 'resolved-elsewhere')`,
			`CREATE TABLE runs (run_id TEXT PRIMARY KEY, item_id TEXT, lane_id TEXT, state TEXT NOT NULL)`,
			`CREATE INDEX runs_live ON runs(state, run_id, item_id, lane_id) WHERE state IN ('staged', 'running', 'stopping')`,
			`CREATE TABLE read_only_runs (run_id TEXT PRIMARY KEY, group_id TEXT, item_id TEXT, lane_id TEXT, settled INTEGER)`,
			`CREATE INDEX read_only_active_items ON read_only_runs(item_id, run_id, group_id, lane_id) WHERE settled=0`,
			`CREATE TABLE holds (hold_id TEXT PRIMARY KEY, item_id TEXT, state TEXT, release_after_attempt INTEGER)`,
			`CREATE INDEX holds_active ON holds(item_id, hold_id, release_after_attempt) WHERE state='active'`,
			`CREATE TABLE landings (item_id TEXT, result TEXT, kind TEXT, trunk_after TEXT)`,
			`CREATE INDEX landings_item_run ON landings(item_id)`,
			`CREATE INDEX landings_trunk_after_result ON landings(trunk_after, result, item_id)`,
		} {
			if _, err := tx.Exec(stmt); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		plans := []struct {
			name, query, index string
		}{
			{"items", `SELECT item_id, state FROM items INDEXED BY items_active WHERE state NOT IN ('landed', 'closed', 'resolved-elsewhere') ORDER BY item_id`, "items_active"},
			{"runs", `SELECT run_id, item_id, lane_id FROM runs INDEXED BY runs_live WHERE state IN ('staged', 'running', 'stopping')`, "runs_live"},
			{"read_only_runs", `SELECT run_id, item_id FROM read_only_runs INDEXED BY read_only_active_items WHERE settled=0`, "read_only_active_items"},
			{"holds", `SELECT hold_id, item_id, release_after_attempt FROM holds INDEXED BY holds_active WHERE state='active'`, "holds_active"},
			{"active landings", `SELECT DISTINCT l.item_id, l.result, l.kind FROM items i INDEXED BY items_active CROSS JOIN landings l INDEXED BY landings_item_run ON l.item_id=i.item_id WHERE i.state NOT IN ('landed', 'closed', 'resolved-elsewhere') AND l.result='landed' AND l.kind='final'`, "items_active"},
			{"landing proof", `SELECT item_id FROM landings WHERE trunk_after=? AND result=?`, "landings_trunk_after_result"},
		}
		for _, plan := range plans {
			query := plan.query
			args := []any(nil)
			if strings.Contains(query, "?") {
				args = []any{"abc", "landed"}
			}
			rows, err := r.Query(`EXPLAIN QUERY PLAN `+query, args...)
			if err != nil {
				return fmt.Errorf("%s plan: %w", plan.name, err)
			}
			var details []string
			for rows.Next() {
				var id, parent, unused int
				var detail string
				if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
					rows.Close()
					return err
				}
				details = append(details, detail)
			}
			if err := rows.Close(); err != nil {
				return err
			}
			joined := strings.Join(details, "; ")
			if !strings.Contains(joined, plan.index) {
				t.Errorf("%s plan = %q, want index %s", plan.name, joined, plan.index)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
