package basereplaymemo

import (
	"context"
	"database/sql"
	"errors"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

// Key names one memo row and its in-flight lease.
type Key struct {
	BaseSHA string
	CheckID string
	Digest  string
	Scope   string
}

// PIDAlive reports whether pid names a live process. EPERM means it exists but is not ours.
func PIDAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// Acquire claims the cross-process in-flight lease for k. It returns true when the key
// has no lease, when the holder PID is dead, or when the holder started at or before
// now-stale (a takeover). A stale of zero or less has no age cut-off: a live holder keeps
// the lease for as long as its PID is alive. It returns false while a live holder owns it.
func Acquire(ctx context.Context, storePath string, k Key, pid int, sessionID, runID string, now time.Time, stale time.Duration) (bool, error) {
	s, err := store.Open(ctx, storePath, false)
	if err != nil {
		return false, err
	}
	acquired := false
	writeErr := s.WriteTx(ctx, func(tx *store.Tx) error {
		var ownerPID int
		var started string
		scanErr := tx.QueryRow(`SELECT owner_pid, started_at FROM base_replay_inflight
			WHERE base_sha = ? AND check_id = ? AND registry_digest = ? AND target_scope = ?`,
			k.BaseSHA, k.CheckID, k.Digest, k.Scope).Scan(&ownerPID, &started)
		if scanErr != nil && !errors.Is(scanErr, sql.ErrNoRows) {
			return scanErr
		}
		if scanErr == nil {
			startedAt, perr := time.Parse(time.RFC3339Nano, started)
			if perr == nil && PIDAlive(ownerPID) && (stale <= 0 || now.Sub(startedAt) < stale) {
				return nil
			}
		}
		if _, err := tx.Exec(`INSERT OR REPLACE INTO base_replay_inflight
			(base_sha, check_id, registry_digest, target_scope, owner_pid, session_id, run_id, started_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			k.BaseSHA, k.CheckID, k.Digest, k.Scope, pid, sessionID, runID, now.UTC().Format(time.RFC3339Nano)); err != nil {
			return err
		}
		acquired = true
		return nil
	})
	return acquired, errors.Join(writeErr, s.Close())
}

// Release drops the lease for k only when pid still owns it, so a takeover is not undone.
func Release(ctx context.Context, storePath string, k Key, pid int) error {
	s, err := store.Open(ctx, storePath, false)
	if err != nil {
		return err
	}
	writeErr := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`DELETE FROM base_replay_inflight
			WHERE base_sha = ? AND check_id = ? AND registry_digest = ? AND target_scope = ? AND owner_pid = ?`,
			k.BaseSHA, k.CheckID, k.Digest, k.Scope, pid)
		return err
	})
	return errors.Join(writeErr, s.Close())
}

// ReapDeadLeases deletes leases whose owner PID is no longer alive and returns how many.
func ReapDeadLeases(ctx context.Context, storePath string) (int, error) {
	s, err := store.Open(ctx, storePath, false)
	if err != nil {
		return 0, err
	}
	reaped := 0
	writeErr := s.WriteTx(ctx, func(tx *store.Tx) error {
		rows, err := tx.Query(`SELECT base_sha, check_id, registry_digest, target_scope, owner_pid FROM base_replay_inflight`)
		if err != nil {
			return err
		}
		var dead []Key
		var deadPIDs []int
		for rows.Next() {
			var k Key
			var pid int
			if err := rows.Scan(&k.BaseSHA, &k.CheckID, &k.Digest, &k.Scope, &pid); err != nil {
				rows.Close()
				return err
			}
			if !PIDAlive(pid) {
				dead = append(dead, k)
				deadPIDs = append(deadPIDs, pid)
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		for i, k := range dead {
			if _, err := tx.Exec(`DELETE FROM base_replay_inflight
				WHERE base_sha = ? AND check_id = ? AND registry_digest = ? AND target_scope = ? AND owner_pid = ?`,
				k.BaseSHA, k.CheckID, k.Digest, k.Scope, deadPIDs[i]); err != nil {
				return err
			}
			reaped++
		}
		return nil
	})
	return reaped, errors.Join(writeErr, s.Close())
}
