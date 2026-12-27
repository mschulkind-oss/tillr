package lanepool

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/schema/ddl"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/tlog"
)

// LaneDirsDDL creates the active lane-directory index. Historical directories
// are removed after reclamation; this table therefore bounds scans by the live
// or pending-reclaim set rather than by all directories a store has ever staged.
const LaneDirsDDL = ddl.LaneDirsDDL

const laneDirsBackfillPrefix = "lane_dirs.backfill.v1:"

func init() {
	if err := store.RegisterDDL("lane-dirs", LaneDirsDDL); err != nil {
		panic(err)
	}
}

// LaneDir is one indexed on-disk lane directory.
type LaneDir struct {
	LaneID      string
	ItemID      string
	Path        string
	State       string
	Preserved   bool
	CachedBytes int64
	UpdatedAt   time.Time
}

var (
	laneDirReadDir = os.ReadDir
	laneDirStat    = os.Stat
)

// UpsertLaneDir records a staged lane synchronously with the lifecycle write.
func UpsertLaneDir(tx *store.Tx, dir LaneDir) error {
	if dir.LaneID == "" || dir.Path == "" {
		return fmt.Errorf("lane directory index needs lane_id and path")
	}
	if dir.ItemID == "" {
		dir.ItemID = dir.LaneID
	}
	if dir.State == "" {
		dir.State = "active"
	}
	at := dir.UpdatedAt
	if at.IsZero() {
		at = time.Now().UTC()
	}
	_, err := tx.Exec(`INSERT INTO lane_dirs(lane_id,item_id,path,state,preserved,cached_bytes,updated_at)
VALUES(?,?,?,?,?,?,?)
ON CONFLICT(lane_id) DO UPDATE SET
 item_id=excluded.item_id,path=excluded.path,state=excluded.state,
 preserved=excluded.preserved,cached_bytes=excluded.cached_bytes,updated_at=excluded.updated_at`,
		dir.LaneID, dir.ItemID, filepath.Clean(dir.Path), dir.State, boolInt(dir.Preserved), dir.CachedBytes, at.UnixMilli())
	tlog.Event(context.Background(), tlog.DrainCustody, tlog.Debug, "lane.dir.upsert", tlog.Str("lane_id", dir.LaneID), tlog.Str("state", dir.State), tlog.Str("result", map[bool]string{true: "error", false: "updated"}[err != nil]))
	return err
}

// DeleteLaneDir forgets a reclaimed lane. Missing rows are already reclaimed.
func DeleteLaneDir(tx *store.Tx, laneID string) error {
	_, err := tx.Exec(`DELETE FROM lane_dirs WHERE lane_id=?`, laneID)
	tlog.Event(context.Background(), tlog.DrainCustody, tlog.Debug, "lane.dir.delete", tlog.Str("lane_id", laneID), tlog.Str("result", map[bool]string{true: "error", false: "deleted"}[err != nil]))
	return err
}

// DeleteIndexedLaneDir synchronizes one filesystem reclaim with the index.
func DeleteIndexedLaneDir(ctx context.Context, storePath, laneID string) error {
	tlog.Event(ctx, tlog.DrainCustody, tlog.Debug, "lane.dir.reclaim", tlog.Str("lane_id", laneID), tlog.Str("decision", "delete-index"))
	if storePath == "" {
		return nil
	}
	return withLaneDirStore(ctx, storePath, func(s *store.Store) error {
		return s.WriteTx(ctx, func(tx *store.Tx) error { return DeleteLaneDir(tx, laneID) })
	})
}

// UpdateLaneDirCachedBytes stores the bounded per-lane measurement for readers
// that do not need to walk the lane tree.
func UpdateLaneDirCachedBytes(ctx context.Context, storePath string, bytesByLane map[string]int64, at time.Time) error {
	if storePath == "" || len(bytesByLane) == 0 {
		return nil
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	return withLaneDirStore(ctx, storePath, func(s *store.Store) error {
		return s.WriteTx(ctx, func(tx *store.Tx) error {
			for laneID, bytes := range bytesByLane {
				if _, err := tx.Exec(`UPDATE lane_dirs SET cached_bytes=?,updated_at=? WHERE lane_id=?`, bytes, at.UnixMilli(), laneID); err != nil {
					return err
				}
			}
			return nil
		})
	})
}

// MarkLaneDirPreserved records explicit retention without rescanning the lane root.
func MarkLaneDirPreserved(tx *store.Tx, laneID string, preserved bool, at time.Time) error {
	if at.IsZero() {
		at = time.Now().UTC()
	}
	_, err := tx.Exec(`UPDATE lane_dirs SET preserved=?,updated_at=? WHERE lane_id=?`, boolInt(preserved), at.UnixMilli(), laneID)
	return err
}

// ReconcileLaneDirs performs the one root-wide migration backfill. The marker is
// scoped to the canonical root, so every subsequent reconciliation is an O(1)
// metadata read rather than another ReadDir sweep. New directories must be
// inserted synchronously by staging.
func ReconcileLaneDirs(ctx context.Context, storePath, laneRoot string) error {
	return withLaneDirStore(ctx, storePath, func(s *store.Store) error {
		return s.WriteTx(ctx, func(tx *store.Tx) error {
			return reconcileLaneDirsTx(ctx, tx, laneRoot)
		})
	})
}

func reconcileLaneDirsTx(ctx context.Context, tx *store.Tx, laneRoot string) error {
	if laneRoot == "" {
		return nil
	}
	root, err := filepath.Abs(laneRoot)
	if err != nil {
		return err
	}
	root = filepath.Clean(root)
	key := laneDirsBackfillPrefix + root
	var marked int
	if err := tx.QueryRow(`SELECT count(*) FROM meta WHERE key=?`, key).Scan(&marked); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if marked != 0 {
		return nil
	}
	entries, err := laneDirReadDir(root)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if errors.Is(err, os.ErrNotExist) {
		entries = nil
	}
	at := time.Now().UTC().UnixMilli()
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		laneID := entry.Name()
		itemID := laneID
		state := "active"
		_ = tx.QueryRow(`SELECT item_id,state FROM items WHERE item_id=?`, laneID).Scan(&itemID, &state)
		if itemID == "" {
			itemID = laneID
		}
		path := filepath.Join(root, laneID)
		if _, err := tx.Exec(`INSERT OR IGNORE INTO lane_dirs(lane_id,item_id,path,state,preserved,cached_bytes,updated_at)
VALUES(?,?,?,?,0,0,?)`, laneID, itemID, path, state, at); err != nil {
			return err
		}
	}
	_, err = tx.Exec(`INSERT OR REPLACE INTO meta(key,value) VALUES(?,?)`, key, "1")
	return err
}

// ReadLaneDirs uses the index once this root has been backfilled. Before the
// loop backfills it, discover immediate lane directories without writing to the store.
func ReadLaneDirs(ctx context.Context, storePath, laneRoot string) ([]LaneDir, error) {
	if storePath == "" {
		return nil, fmt.Errorf("lane directory index needs a store")
	}
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	root, err := filepath.Abs(laneRoot)
	if err != nil {
		return nil, err
	}
	var out []LaneDir
	var backfilled int
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		if laneRoot != "" {
			if err := r.QueryRow(`SELECT count(*) FROM meta WHERE key=?`, laneDirsBackfillPrefix+root).Scan(&backfilled); err != nil {
				return err
			}
			if backfilled == 0 {
				return nil
			}
		}
		var err error
		out, err = listLaneDirs(ctx, r, laneRoot, false)
		return err
	})
	if err != nil || backfilled != 0 || laneRoot == "" {
		return out, err
	}
	entries, err := laneDirReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if entry.IsDir() && !strings.HasPrefix(entry.Name(), ".") {
			out = append(out, LaneDir{LaneID: entry.Name(), Path: filepath.Join(root, entry.Name())})
		}
	}
	return out, nil
}

// ListLaneDirs returns only the indexed lanes that still exist on disk. ENOENT
// deletes stale rows in the same pass and is treated as successful reclamation.
func ListLaneDirs(ctx context.Context, storePath, laneRoot string) ([]LaneDir, error) {
	var out []LaneDir
	err := withLaneDirStore(ctx, storePath, func(s *store.Store) error {
		return s.WriteTx(ctx, func(tx *store.Tx) error {
			if err := reconcileLaneDirsTx(ctx, tx, laneRoot); err != nil {
				return err
			}
			var err error
			out, err = listLaneDirs(ctx, tx, laneRoot, true)
			return err
		})
	})
	return out, err
}

type laneDirQueryer interface {
	Query(string, ...any) (*sql.Rows, error)
}

func listLaneDirs(ctx context.Context, q laneDirQueryer, laneRoot string, reclaimStale bool) ([]LaneDir, error) {
	rows, err := q.Query(`SELECT d.lane_id,d.item_id,d.path,COALESCE(i.state,d.state),d.preserved,d.cached_bytes,d.updated_at
FROM lane_dirs d LEFT JOIN items i ON i.item_id=d.item_id
ORDER BY d.lane_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	root := ""
	if laneRoot != "" {
		root, err = filepath.Abs(laneRoot)
		if err != nil {
			return nil, err
		}
		root = filepath.Clean(root)
	}
	var out []LaneDir
	var stale []string
	for rows.Next() {
		var d LaneDir
		var preserved int
		var updated int64
		if err := rows.Scan(&d.LaneID, &d.ItemID, &d.Path, &d.State, &preserved, &d.CachedBytes, &updated); err != nil {
			return nil, err
		}
		d.Path = filepath.Clean(d.Path)
		if root != "" && filepath.Dir(d.Path) != root {
			continue
		}
		info, err := laneDirStat(d.Path)
		if errors.Is(err, os.ErrNotExist) {
			stale = append(stale, d.LaneID)
			continue
		}
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			stale = append(stale, d.LaneID)
			continue
		}
		d.Preserved = preserved != 0
		d.UpdatedAt = time.UnixMilli(updated).UTC()
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	if reclaimStale {
		tx, ok := q.(*store.Tx)
		if !ok {
			return nil, fmt.Errorf("lane directory stale-row cleanup needs a write transaction")
		}
		for _, laneID := range stale {
			if err := DeleteLaneDir(tx, laneID); err != nil {
				return nil, err
			}
		}
	}
	return out, ctx.Err()
}

func withLaneDirStore(ctx context.Context, storePath string, fn func(*store.Store) error) error {
	if storePath == "" {
		return fmt.Errorf("lane directory index needs a store")
	}
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return fn(s)
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}
