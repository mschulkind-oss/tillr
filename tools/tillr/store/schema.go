package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// SchemaVersion is the schema this package migrates a store to.
//
// Version 10 adds bounded active-item projections for pending planner work.
//
// Version 8 adds the kind TEXT NOT NULL DEFAULT ” column to items so one charter
// can enforce per-kind lifecycles via Definition.LifecycleFor(kind) (D-CK2).
//
// Version 9 adds items.shared_paths, the JSON list of paths an item may change outside its
// drain's [scope] owns globs. A store at 8 predates the column, and an item read face that
// selected it would answer a SQL error; migrate's addMissingColumns adds it additively.
//
// Version 7 adds nullable due_at and recur_interval_ms integer millisecond columns to
// items (scheduled-tasks.md §8). Older stores migrate additively via addMissingColumns,
// leaving existing items with NULL due_at (due now) and NULL recur_interval_ms.
//
// Version 6 replaces timed judge grants with persisted evaluator steps.
//
// It was 5 because the item record gained rank — the queue's order, which the drain's
// planner sorts by — on a table that already existed. A store at 4 predates it, and a read
// face that selected it would answer a SQL error instead of naming the incompatibility;
// the repair is migrate's addMissingColumns, as below.
//
// It was 4 because the run record gained its spend — usage_tokens and usage_cost_usd, the
// two numbers the drain loop's ceiling reads — on a table that already existed. A store
// at 3 predates them, and a read face that selected them would answer a SQL error instead
// of naming the incompatibility; the repair is migrate's addMissingColumns, as below.
//
// It was 3 because the item record gained allowed_paths — the fence a brief is staged from —
// on a table that already existed, and the version is what a face that cannot migrate (a
// read-only open, or the store CLI's gate before it writes) decides compatibility from: an
// item read face selects the column, so a store at 2 would answer a SQL error instead of
// naming the incompatibility. Two shapes cannot both report one number, and each earlier
// bump carries the same reason: 2 is land's landing_attempts gaining gated_tree,
// landed_tree and carried, so a store left at 1 predates those columns and a store at 2
// predates this one.
//
// The repair does not read this number. migrate() adds every registered column a store
// lacks on each create-open (addMissingColumns), so a store at 1 is repaired by the
// first write-open and recorded as 2 by that same transaction; the version tells the
// faces that never migrate the truth, and the hook is what makes such a store
// writable.
const SchemaVersion = 10

// MetaDDL is the store's own administration: the meta rows a store is described by
// and the record of which migrations have been applied.
const MetaDDL = `
CREATE TABLE IF NOT EXISTS meta (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS schema_migrations (
  version    INTEGER PRIMARY KEY,
  applied_at INTEGER NOT NULL
);
`

// MigrationExec is the statement surface the migration runs on: the connection
// open.go's migrate has begun IMMEDIATE. It is not *sql.Tx because database/sql cannot
// ask for an immediate begin — the driver takes that from the handle's dsn — and the
// migration is the one transaction in the store that has to have the write lock before it
// reads (see that function).
type MigrationExec interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

type migrationsExec = MigrationExec

// migrate applies the DDL list, adds the columns a store is missing, and records the
// version, in one transaction so a half-migrated store cannot exist. The list is
// composed from the per-owner registrations (registry.go), so a utility's tables are
// applied because the utility registered them and no central list is edited to add
// one.
func migrate(ctx context.Context, tx migrationsExec) error {
	// The caller already holds the writer lock. Refuse a newer schema before
	// applying even the first DDL; a separate preflight read would race another
	// writer's migration. A fresh store has no version table yet.
	var exists int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='table' AND name='schema_migrations'`).Scan(&exists); err != nil {
		return fmt.Errorf("store: checking schema compatibility: %w", err)
	}
	var version int
	if exists != 0 {
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(version),0) FROM schema_migrations`).Scan(&version); err != nil {
			return fmt.Errorf("store: reading schema compatibility: %w", err)
		}
		if version > SchemaVersion {
			return fmt.Errorf("store: schema version %d is newer than supported version %d", version, SchemaVersion)
		}
	}
	if version > 0 {
		missing, err := missingVersionOwners(ctx, tx, version)
		if err != nil {
			return fmt.Errorf("store: checking versioned migrations: %w", err)
		}
		if len(missing) != 0 {
			return fmt.Errorf("store: schema version %d predates versioned migrations this program did not link: %s; migrate the store with tillr-store or tillr-drain first", version, strings.Join(missing, ", "))
		}
	}
	var pendingBackfills []ownerTableBackfill
	for _, tb := range tableBackfills() {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?`, tb.table).Scan(&n); err != nil {
			return fmt.Errorf("store: probing table %s before migration: %w", tb.table, err)
		}
		if n == 0 {
			pendingBackfills = append(pendingBackfills, tb)
		}
	}
	for _, ddl := range migrations() {
		if _, err := tx.ExecContext(ctx, ddl); err != nil {
			return fmt.Errorf("store: applying schema: %w", err)
		}
	}
	// After the DDL list, so a registered column's table exists by the time it is
	// probed: a column registration names a table its own owner's DDL creates. A
	// registration naming a table nobody creates fails the migration rather than being
	// skipped, which is the registration defect it is.
	if err := addMissingColumns(ctx, tx); err != nil {
		return err
	}
	for _, ddl := range postColumnMigrations() {
		if _, err := tx.ExecContext(ctx, ddl); err != nil {
			return fmt.Errorf("store: applying post-column schema: %w", err)
		}
	}
	if err := dropRunLaneForeignKeys(ctx, tx); err != nil {
		return err
	}
	if err := migrateItemEdgesTypedPK(ctx, tx); err != nil {
		return err
	}
	for _, tb := range pendingBackfills {
		if err := tb.fn(ctx, tx); err != nil {
			return fmt.Errorf("store: backfilling table %s: %w", tb.table, err)
		}
	}
	for _, step := range versionSteps(version) {
		if err := step.fn(ctx, tx); err != nil {
			return fmt.Errorf("store: migrating %s to schema %d: %w", step.owner, step.targetVersion, err)
		}
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT OR IGNORE INTO schema_migrations (version, applied_at) VALUES (?, unixepoch('subsec') * 1000)`,
		SchemaVersion,
	); err != nil {
		return fmt.Errorf("store: recording schema version: %w", err)
	}
	if exists == 0 {
		for _, m := range RegisteredMachines() {
			for _, trig := range m.Triggers {
				if _, err := tx.ExecContext(ctx, trig); err != nil {
					return fmt.Errorf("store: installing trigger for machine %s: %w", m.Name, err)
				}
			}
			if _, err := tx.ExecContext(ctx,
				`INSERT OR IGNORE INTO machine_activations (machine_name, table_name, activated_at, snapshot_digest) VALUES (?, ?, unixepoch('subsec') * 1000, 'fresh')`,
				m.Name, m.Table,
			); err != nil {
				return fmt.Errorf("store: recording activation for machine %s: %w", m.Name, err)
			}
		}
	}
	return nil
}

// addMissingColumns adds each registered column the store's table does not have. It
// exists because CREATE TABLE IF NOT EXISTS cannot: a table that already exists keeps
// its shape, so a column added to an existing table is in every new store and none of
// the old ones.
//
// The probe is what makes it idempotent — the migration runs on every create-open, so a
// second open of the same store must add nothing — and the transaction is what keeps a
// repair from being half-applied: a column this fails on takes the whole migration with
// it, so no store is left at a version whose shape it does not have.
func addMissingColumns(ctx context.Context, tx migrationsExec) error {
	for _, column := range columns() {
		exists, err := columnExists(ctx, tx, column.table, column.column)
		if err != nil {
			return err
		}
		if exists {
			continue
		}
		// The declaration is the owner's DDL fragment, not data: SQL has no parameter
		// position in ALTER TABLE, which is why it is registered as a string.
		stmt := fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", column.table, column.column, column.decl)
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("store: adding column %s.%s: %w", column.table, column.column, err)
		}
		if backfill, ok := columnBackfillFor(column.table, column.column); ok {
			if _, err := tx.ExecContext(ctx, backfill); err != nil {
				return fmt.Errorf("store: backfilling column %s.%s: %w", column.table, column.column, err)
			}
		}
	}
	return nil
}

// dropRunLaneForeignKeys rebuilds runs and read_only_runs on stores created before
// ended-item worktree collection so deleting an ended item's idle lanes row preserves
// its run history. Nothing references runs or read_only_runs, so the rebuild succeeds
// with foreign_keys enabled.
func dropRunLaneForeignKeys(ctx context.Context, tx migrationsExec) error {
	for _, table := range []string{"runs", "read_only_runs"} {
		var fkCount int
		if err := tx.QueryRowContext(ctx,
			`SELECT count(*) FROM pragma_foreign_key_list(?) WHERE "table" = 'lanes'`, table,
		).Scan(&fkCount); err != nil {
			return fmt.Errorf("store: probing %s foreign keys: %w", table, err)
		}
		if fkCount == 0 {
			continue
		}
		var createSQL string
		if err := tx.QueryRowContext(ctx,
			`SELECT sql FROM sqlite_master WHERE type = 'table' AND name = ?`, table,
		).Scan(&createSQL); err != nil {
			return fmt.Errorf("store: reading %s DDL: %w", table, err)
		}
		rows, err := tx.QueryContext(ctx,
			`SELECT sql FROM sqlite_master WHERE type = 'index' AND tbl_name = ? AND sql IS NOT NULL`, table,
		)
		if err != nil {
			return fmt.Errorf("store: reading %s indexes: %w", table, err)
		}
		var indexSQLs []string
		for rows.Next() {
			var idxSQL string
			if err := rows.Scan(&idxSQL); err != nil {
				rows.Close()
				return fmt.Errorf("store: scanning %s index DDL: %w", table, err)
			}
			indexSQLs = append(indexSQLs, idxSQL)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return fmt.Errorf("store: reading %s indexes: %w", table, err)
		}
		rows.Close()

		tmpTable := table + "_drop_lane_fk"
		rebuilt := strings.Replace(createSQL, "REFERENCES lanes(lane_id)", "", -1)
		rebuilt = strings.Replace(rebuilt, "CREATE TABLE "+table, "CREATE TABLE "+tmpTable, 1)
		rebuilt = strings.Replace(rebuilt, `CREATE TABLE "`+table+`"`, `CREATE TABLE "`+tmpTable+`"`, 1)
		if _, err := tx.ExecContext(ctx, rebuilt); err != nil {
			return fmt.Errorf("store: creating rebuilt %s: %w", table, err)
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf(`INSERT INTO %s SELECT * FROM %s`, tmpTable, table)); err != nil {
			return fmt.Errorf("store: copying %s rows: %w", table, err)
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf(`DROP TABLE %s`, table)); err != nil {
			return fmt.Errorf("store: dropping old %s: %w", table, err)
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf(`ALTER TABLE %s RENAME TO %s`, tmpTable, table)); err != nil {
			return fmt.Errorf("store: renaming rebuilt %s: %w", table, err)
		}
		for _, idxSQL := range indexSQLs {
			if _, err := tx.ExecContext(ctx, idxSQL); err != nil {
				return fmt.Errorf("store: recreating %s index: %w", table, err)
			}
		}
	}
	return nil
}

// migrateItemEdgesTypedPK rebuilds item_edges when its primary key is still
// (item_id, blocked_by) so an item can carry both scheduling edges and a
// derived_from lineage edge to the same target without primary-key collision.
func migrateItemEdgesTypedPK(ctx context.Context, tx migrationsExec) error {
	var tableCount int
	if err := tx.QueryRowContext(ctx,
		`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'item_edges'`,
	).Scan(&tableCount); err != nil {
		return fmt.Errorf("store: probing item_edges table: %w", err)
	}
	if tableCount == 0 {
		return nil
	}
	var kindPK int
	err := tx.QueryRowContext(ctx,
		`SELECT pk FROM pragma_table_info('item_edges') WHERE name = 'kind'`,
	).Scan(&kindPK)
	if err != nil && err != sql.ErrNoRows {
		return fmt.Errorf("store: probing item_edges primary key: %w", err)
	}
	hasKindCol := err == nil
	if hasKindCol && kindPK > 0 {
		if _, err := tx.ExecContext(ctx,
			`CREATE UNIQUE INDEX IF NOT EXISTS idx_item_derived_parent ON item_edges(item_id) WHERE kind = 'derived_from'`,
		); err != nil {
			return fmt.Errorf("store: ensuring idx_item_derived_parent: %w", err)
		}
		return nil
	}
	var fkCount int
	if err := tx.QueryRowContext(ctx,
		`SELECT count(*) FROM pragma_foreign_key_list('item_edges') WHERE "table" = 'items'`,
	).Scan(&fkCount); err != nil {
		return fmt.Errorf("store: probing item_edges foreign keys: %w", err)
	}
	fkClause := ""
	if fkCount > 0 {
		fkClause = " REFERENCES items(item_id)"
	}
	createTmp := fmt.Sprintf(`CREATE TABLE item_edges_typed_pk (
  item_id    TEXT NOT NULL%s,
  blocked_by TEXT NOT NULL%s,
  kind       TEXT NOT NULL DEFAULT 'blocked_by',
  PRIMARY KEY (item_id, blocked_by, kind)
)`, fkClause, fkClause)
	if _, err := tx.ExecContext(ctx, createTmp); err != nil {
		return fmt.Errorf("store: creating rebuilt item_edges: %w", err)
	}
	kindExpr := `'blocked_by'`
	if hasKindCol {
		kindExpr = `COALESCE(NULLIF(kind, ''), 'blocked_by')`
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO item_edges_typed_pk (item_id, blocked_by, kind)
		 SELECT item_id, blocked_by, `+kindExpr+` FROM item_edges`,
	); err != nil {
		return fmt.Errorf("store: copying item_edges rows: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DROP TABLE item_edges`); err != nil {
		return fmt.Errorf("store: dropping old item_edges: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `ALTER TABLE item_edges_typed_pk RENAME TO item_edges`); err != nil {
		return fmt.Errorf("store: renaming rebuilt item_edges: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`CREATE INDEX IF NOT EXISTS item_edges_blocked_by ON item_edges (blocked_by)`,
	); err != nil {
		return fmt.Errorf("store: recreating item_edges_blocked_by index: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_item_derived_parent ON item_edges(item_id) WHERE kind = 'derived_from'`,
	); err != nil {
		return fmt.Errorf("store: creating idx_item_derived_parent: %w", err)
	}
	return nil
}

// columnExists reports whether table has column, through the pragma the schema itself
// answers. Both names are bound as arguments rather than quoted into the statement.
func columnExists(ctx context.Context, tx migrationsExec, table, column string) (bool, error) {
	var n int
	if err := tx.QueryRowContext(ctx,
		`SELECT count(*) FROM pragma_table_info(?) WHERE name = ?`, table, column,
	).Scan(&n); err != nil {
		return false, fmt.Errorf("store: probing %s for column %s: %w", table, column, err)
	}
	return n > 0, nil
}
