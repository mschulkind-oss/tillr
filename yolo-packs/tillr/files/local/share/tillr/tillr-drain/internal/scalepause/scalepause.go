package scalepause

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr/store"
)

// The two running-agent pools a target can bound.
const (
	Ordinary = "ordinary"
	Express  = "express"
)

// Pools lists the pools in display order.
var Pools = []string{Ordinary, Express}

// Worker is one running worker leased in a pool.
type Worker struct {
	RunID     string
	ItemID    string
	LaneID    string
	Backend   string
	StartedAt int64
}

// Hold is one scale-paused worker.
type Hold struct {
	RunID  string
	ItemID string
	LaneID string
	Pool   string
}

// Ack is the target a pool's loop last applied.
type Ack struct {
	Value   int
	AckedAt time.Time
}

// EnsureSchema creates the tables in a write transaction.
func EnsureSchema(tx *store.Tx) error {
	_, err := tx.Exec(storelog.ScalePauseDDL)
	return err
}

func hasTable(r *store.Reader) (bool, error) {
	var n int
	err := r.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name='scale_pauses'`).Scan(&n)
	return n > 0, err
}

// RequestPause records that a loop pass should pause the workers above pool's target.
func RequestPause(ctx context.Context, storePath, pool string, at time.Time) error {
	s, err := store.Open(ctx, storePath, false)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := EnsureSchema(tx); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO scale_pause_intents(pool,requested_at) VALUES(?,?) ON CONFLICT(pool) DO UPDATE SET requested_at=excluded.requested_at`, pool, at.UnixMilli())
		return err
	})
}

// Intents returns the pools with a pause request waiting for a loop pass.
func Intents(r *store.Reader) (map[string]bool, error) {
	out := map[string]bool{}
	if ok, err := hasTable(r); err != nil || !ok {
		return out, err
	}
	rows, err := r.Query(`SELECT pool FROM scale_pause_intents`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var pool string
		if err := rows.Scan(&pool); err != nil {
			return nil, err
		}
		out[pool] = true
	}
	return out, rows.Err()
}

// ClearIntent drops a pool's pause request once a pass has applied it.
func ClearIntent(tx *store.Tx, pool string) error {
	_, err := tx.Exec(`DELETE FROM scale_pause_intents WHERE pool=?`, pool)
	return err
}

// Running lists the workers leased in pool that no scale pause holds, newest first. An
// ordinary worker is an unexpired lease on a non-express, non-desk lane whose run is not a
// command; an express worker is the same for an express item's lane. A run's lane still
// counts while the run is paused for quota, as the planner counts it.
func Running(r *store.Reader, pool string, now time.Time) ([]Worker, error) {
	express := 0
	if pool == Express {
		express = 1
	}
	held := ""
	if ok, err := hasTable(r); err != nil {
		return nil, err
	} else if ok {
		held = ` AND l.run_id NOT IN (SELECT run_id FROM scale_pauses)`
	}
	rows, err := r.Query(`SELECT l.run_id, COALESCE(u.item_id, ''), l.lane_id, u.backend, u.started_at
FROM lanes l JOIN runs u ON u.run_id = l.run_id
LEFT JOIN items i ON i.item_id = l.lane_id
WHERE l.state = 'leased' AND l.run_id IS NOT NULL AND l.run_id != ''
 AND (l.leased_until IS NULL OR l.leased_until > ?)
 AND l.lane_id NOT LIKE 'express-%' AND l.lane_id NOT LIKE 'desk-%'
 AND u.backend != 'command' AND COALESCE(i.express, 0) = ?`+held+`
ORDER BY u.started_at DESC, l.run_id DESC`, now.UnixMilli(), express)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Worker
	for rows.Next() {
		var w Worker
		if err := rows.Scan(&w.RunID, &w.ItemID, &w.LaneID, &w.Backend, &w.StartedAt); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// Record marks a worker scale-paused. The caller records the matching quota pause.
func Record(tx *store.Tx, w Worker, pool string, at time.Time) error {
	_, err := tx.Exec(`INSERT INTO scale_pauses(run_id,item_id,lane_id,pool,paused_at) VALUES(?,?,?,?,?) ON CONFLICT(run_id) DO NOTHING`, w.RunID, w.ItemID, w.LaneID, pool, at.UnixMilli())
	return err
}

// Lookup returns the scale pause held for runID.
func Lookup(r *store.Reader, runID string) (*Hold, error) {
	if ok, err := hasTable(r); err != nil || !ok {
		return nil, err
	}
	var h Hold
	err := r.QueryRow(`SELECT run_id,item_id,lane_id,pool FROM scale_pauses WHERE run_id=?`, runID).Scan(&h.RunID, &h.ItemID, &h.LaneID, &h.Pool)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &h, nil
}

// Release deletes a worker's scale pause so its lane counts as running again.
func Release(tx *store.Tx, runID string) error {
	_, err := tx.Exec(`DELETE FROM scale_pauses WHERE run_id=?`, runID)
	return err
}

// Prune deletes scale pauses whose run no longer holds a leased lane.
func Prune(tx *store.Tx) error {
	_, err := tx.Exec(`DELETE FROM scale_pauses WHERE run_id NOT IN (SELECT run_id FROM lanes WHERE state='leased' AND run_id IS NOT NULL)`)
	return err
}

// Acknowledge records the target pool's loop has applied, when it changed.
func Acknowledge(ctx context.Context, storePath, pool string, value int, at time.Time) error {
	s, err := store.Open(ctx, storePath, false)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := EnsureSchema(tx); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO scale_acks(pool,value,acked_at) VALUES(?,?,?) ON CONFLICT(pool) DO UPDATE SET value=excluded.value, acked_at=excluded.acked_at WHERE scale_acks.value != excluded.value`, pool, value, at.UnixMilli())
		return err
	})
}

// ReadAcks returns each pool's last acknowledged target. A missing store or table is empty.
func ReadAcks(ctx context.Context, storePath string) (map[string]Ack, map[string]bool, error) {
	acks, intents := map[string]Ack{}, map[string]bool{}
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return acks, intents, nil
		}
		return nil, nil, err
	}
	defer s.Close()
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		ok, err := hasTable(r)
		if err != nil || !ok {
			return err
		}
		if intents, err = Intents(r); err != nil {
			return err
		}
		rows, err := r.Query(`SELECT pool,value,acked_at FROM scale_acks`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var pool string
			var a Ack
			var ms int64
			if err := rows.Scan(&pool, &a.Value, &ms); err != nil {
				return err
			}
			a.AckedAt = time.UnixMilli(ms)
			acks[pool] = a
		}
		return rows.Err()
	})
	return acks, intents, err
}

// Binding reports whether runID holds a scale pause whose pool is still at or over its
// saved target, so the planner keeps the paused run dormant instead of dispatching its
// settlement. A pool with no saved target is unbounded and releases the hold.
func Binding(r *store.Reader, runID string, now time.Time) (bool, error) {
	h, err := Lookup(r, runID)
	if err != nil || h == nil {
		return false, err
	}
	key := "ordinary_lanes"
	if h.Pool == Express {
		key = "express_lanes"
	}
	var target int
	if err := r.QueryRow(`SELECT value_json FROM drain_runtime_config WHERE key=?`, key).Scan(&target); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	running, err := Running(r, h.Pool, now)
	return len(running) >= target, err
}
