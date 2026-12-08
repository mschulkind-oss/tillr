package watch

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

const sidecarMigratedKey = "migrated_from_store"

// SidecarPath returns the sidecar watch.db path beside a tillr state.db path.
func SidecarPath(storePath string) string {
	if storePath == "" {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(storePath); err == nil {
		storePath = resolved
	}
	return filepath.Join(filepath.Dir(storePath), "watch.db")
}

// HasSidecar reports whether a non-empty sidecar watch.db exists beside storePath.
func HasSidecar(storePath string) bool {
	p := SidecarPath(storePath)
	if p == "" {
		return false
	}
	info, err := os.Stat(p)
	return err == nil && !info.IsDir() && info.Size() > 0
}

// OpenSidecar opens storePath strictly read-only (store.OpenRead) and opens or
// creates the sidecar <dir>/watch.db for reading and writing. On first creation
// of watch.db, any existing legacy watch rows in storePath are migrated
// idempotently without writing to storePath.
func OpenSidecar(ctx context.Context, storePath string, opts ...store.OpenOption) (*SQLiteState, *store.Store, error) {
	s, err := store.OpenRead(ctx, storePath, opts...)
	if err != nil {
		return nil, nil, err
	}
	watchPath := SidecarPath(s.Path())
	st, err := OpenSQLiteState(ctx, watchPath)
	if err != nil {
		_ = s.Close()
		return nil, nil, err
	}
	st.sidecar = true
	if err := ensureSidecarMigrated(ctx, st, s); err != nil {
		_ = st.Close()
		_ = s.Close()
		return nil, nil, err
	}
	return st, s, nil
}

// OpenSidecarReadOnly opens storePath strictly read-only (store.OpenRead) and
// opens the sidecar <dir>/watch.db read-only without creating any files on disk.
// When watch.db does not exist yet, an in-memory watch state is returned
// (populated read-only from any legacy watch tables in storePath).
func OpenSidecarReadOnly(ctx context.Context, storePath string, opts ...store.OpenOption) (*SQLiteState, *store.Store, error) {
	s, err := store.OpenRead(ctx, storePath, opts...)
	if err != nil {
		return nil, nil, err
	}
	watchPath := SidecarPath(s.Path())
	if HasSidecar(s.Path()) {
		st, err := OpenSQLiteStateReadOnly(ctx, watchPath)
		if err != nil {
			_ = s.Close()
			return nil, nil, err
		}
		st.sidecar = true
		return st, s, nil
	}
	st, err := openEmptySQLiteState(ctx, watchPath)
	if err != nil {
		_ = s.Close()
		return nil, nil, err
	}
	st.sidecar = true
	if err := copyLegacyWatchStateToMemory(ctx, st, s); err != nil {
		_ = st.Close()
		_ = s.Close()
		return nil, nil, err
	}
	return st, s, nil
}

// WithSidecarReadOnly opens storePath without creating or modifying any
// database, WAL, or SHM file (via store.ReadWithoutCreating), opens the sidecar
// <dir>/watch.db read-only without creating any files on disk, and invokes fn.
func WithSidecarReadOnly(ctx context.Context, storePath string, fn func(*SQLiteState, *store.Store) error) error {
	watchPath := SidecarPath(storePath)
	hasSidecar := HasSidecar(storePath)
	return store.ReadWithoutCreating(ctx, storePath, func(s *store.Store) error {
		var (
			st  *SQLiteState
			err error
		)
		if hasSidecar {
			st, err = OpenSQLiteStateReadOnly(ctx, watchPath)
		} else {
			st, err = openEmptySQLiteState(ctx, watchPath)
			if err == nil {
				if copyErr := copyLegacyWatchStateToMemory(ctx, st, s); copyErr != nil {
					_ = st.Close()
					return copyErr
				}
			}
		}
		if err != nil {
			return err
		}
		st.sidecar = true
		defer st.Close()
		return fn(st, s)
	})
}

// ReadSidecarOrStore runs fn against <dir>/watch.db (opened read-only) when
// watch.db exists beside storePath; otherwise it runs fn against fallback.
func ReadSidecarOrStore(ctx context.Context, storePath string, fallback StateQuerier, fn func(StateQuerier) error) error {
	if HasSidecar(storePath) {
		st, err := OpenSQLiteStateReadOnly(ctx, SidecarPath(storePath))
		if err != nil {
			return err
		}
		st.sidecar = true
		defer st.Close()
		return st.ReadState(ctx, func(rd StateReader) error {
			return fn(rd)
		})
	}
	if fallback != nil {
		return fn(fallback)
	}
	return nil
}

func isSidecarMigrated(ctx context.Context, st *SQLiteState) (bool, error) {
	var done bool
	err := st.ReadState(ctx, func(rd StateReader) error {
		var v string
		err := rd.QueryRow(`SELECT value FROM watch_meta WHERE key = ?`, sidecarMigratedKey).Scan(&v)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		done = v == "1"
		return nil
	})
	return done, err
}

func ensureSidecarMigrated(ctx context.Context, st *SQLiteState, s *store.Store) error {
	done, err := isSidecarMigrated(ctx, st)
	if err != nil || done {
		return err
	}
	return st.WriteState(ctx, func(tx StateWriter) error {
		var v string
		err := tx.QueryRow(`SELECT value FROM watch_meta WHERE key = ?`, sidecarMigratedKey).Scan(&v)
		if err == nil && v == "1" {
			return nil
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err := migrateLegacyStoreWatchRows(ctx, tx, s); err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO watch_meta(key, value) VALUES (?, '1') ON CONFLICT(key) DO UPDATE SET value = '1'`, sidecarMigratedKey)
		return err
	})
}

func copyLegacyWatchStateToMemory(ctx context.Context, st *SQLiteState, s *store.Store) error {
	tx, err := st.read.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	w := &sqliteStateTx{ctx: ctx, tx: tx}
	if err := migrateLegacyStoreWatchRows(ctx, w, s); err != nil {
		return err
	}
	return tx.Commit()
}

type legacyTableMapping struct {
	src string
	dst string
}

var legacyWatchTables = []legacyTableMapping{
	{src: "alert_episodes", dst: "alert_episodes"},
	{src: "foreground_delivery", dst: "delivery_cursors"},
	{src: "watch_silences", dst: "watch_silences"},
	{src: "watch_rule_overrides", dst: "watch_rule_overrides"},
	{src: "watch_rule_baselines", dst: "watch_rule_baselines"},
	{src: "alert_item_links", dst: "alert_item_links"},
	{src: "agent_watches", dst: "agent_watches"},
	{src: "alert_escalations", dst: "alert_escalations"},
	{src: "watch_consumers", dst: "watch_consumers"},
}

func migrateLegacyStoreWatchRows(ctx context.Context, dst StateWriter, s *store.Store) error {
	return s.ReadTx(ctx, func(rd *store.Reader) error {
		copiedAny := false
		for _, m := range legacyWatchTables {
			hasSrc, err := tableExists(rd, m.src)
			if err != nil {
				return err
			}
			if !hasSrc {
				continue
			}
			n, err := copyTableIntersection(rd, m.src, dst, m.dst)
			if err != nil {
				return fmt.Errorf("watch: migrating %s -> %s: %w", m.src, m.dst, err)
			}
			if n > 0 {
				copiedAny = true
			}
		}
		hasEvents, err := tableExists(rd, "events")
		if err != nil {
			return err
		}
		if hasEvents {
			n, err := copyLegacyWatchEvents(rd, dst)
			if err != nil {
				return fmt.Errorf("watch: migrating watch events: %w", err)
			}
			if n > 0 {
				copiedAny = true
			}
		}
		if copiedAny {
			head, err := rd.EventHeadSeq()
			if err != nil {
				return err
			}
			if _, err := dst.Exec(`INSERT OR IGNORE INTO source_cursors(source_id, epoch, seq, byte_offset, dev, ino, updated_at) VALUES (?, 1, ?, 0, 0, 0, ?)`,
				DefaultSourceID, head, time.Now().UnixMilli()); err != nil {
				return err
			}
		}
		return nil
	})
}

func tableColumns(q StateQuerier, table string) ([]string, error) {
	rows, err := q.Query(`SELECT name FROM pragma_table_info('` + table + `') ORDER BY cid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var cols []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		cols = append(cols, name)
	}
	return cols, rows.Err()
}

func copyTableIntersection(src StateQuerier, srcTable string, dst StateWriter, dstTable string) (int, error) {
	srcCols, err := tableColumns(src, srcTable)
	if err != nil {
		return 0, err
	}
	dstCols, err := tableColumns(dst, dstTable)
	if err != nil {
		return 0, err
	}
	var common []string
	for _, c := range srcCols {
		if slices.Contains(dstCols, c) {
			common = append(common, c)
		}
	}
	if len(common) == 0 {
		return 0, nil
	}
	colList := strings.Join(common, ", ")
	rows, err := src.Query(`SELECT ` + colList + ` FROM ` + srcTable)
	if err != nil {
		return 0, err
	}
	defer rows.Close()

	placeholders := strings.Repeat(",?", len(common))[1:]
	stmt := `INSERT OR IGNORE INTO ` + dstTable + ` (` + colList + `) VALUES (` + placeholders + `)`
	copied := 0
	for rows.Next() {
		vals := make([]any, len(common))
		ptrs := make([]any, len(common))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return copied, err
		}
		if _, err := dst.Exec(stmt, vals...); err != nil {
			return copied, err
		}
		copied++
	}
	return copied, rows.Err()
}

func copyLegacyWatchEvents(src StateQuerier, dst StateWriter) (int, error) {
	if len(watchEventKinds) == 0 {
		return 0, nil
	}
	args := make([]any, len(watchEventKinds))
	for i, k := range watchEventKinds {
		args[i] = k
	}
	placeholders := strings.Repeat(",?", len(watchEventKinds))[1:]
	rows, err := src.Query(`SELECT seq, ts, kind, object_type, object_id, revision, payload FROM events WHERE kind IN (`+placeholders+`) ORDER BY seq`, args...)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	copied := 0
	for rows.Next() {
		var seq, ts int64
		var kind string
		var objType, objID sql.NullString
		var rev sql.NullInt64
		var payload string
		if err := rows.Scan(&seq, &ts, &kind, &objType, &objID, &rev, &payload); err != nil {
			return copied, err
		}
		if _, err := dst.Exec(`INSERT OR IGNORE INTO watch_events(seq, ts, kind, object_type, object_id, revision, payload) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			seq, ts, kind, objType, objID, rev, payload); err != nil {
			return copied, err
		}
		copied++
	}
	return copied, rows.Err()
}
