package heavycadence

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr/store"
)

// CutoffKey retains the existing SQLite row key for compatibility.
const CutoffKey = heavy.CutoffKey

// CutoffState is the persisted milestone cutoff state.
type CutoffState = heavy.CutoffState

// MilestoneCutoff is the persisted milestone cutoff.
type MilestoneCutoff = heavy.MilestoneCutoff

// ReadCutoff reads the milestone cutoff from drain_runtime_config.
func ReadCutoff(ctx context.Context, storePath string) (CutoffState, error) {
	if storePath == "" {
		return CutoffState{}, nil
	}
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return CutoffState{}, err
	}
	defer s.Close()
	var out CutoffState
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		return ReadCutoffFromReader(r, &out)
	})
	return out, err
}

// ReadCutoffFromReader reads the milestone cutoff inside an existing read transaction.
func ReadCutoffFromReader(r *store.Reader, out *CutoffState) error {
	if err := heavy.ReadCutoffFromReader(r, out); err != nil {
		return err
	}
	return refreshOpenMilestoneCutoff(r, out.Cutoff)
}

// SetCutoff resolves target (item ID, synced ## milestone heading/prefix, or rank
// token), persists the milestone cutoff in the existing compatibility row in drain_runtime_config, and invokes onChanged when changed.
func SetCutoff(
	ctx context.Context,
	storePath, target, source, updatedBy string,
	at time.Time,
	onChanged func(tx *store.Tx, previous *MilestoneCutoff, next MilestoneCutoff) error,
) (MilestoneCutoff, bool, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return MilestoneCutoff{}, false, fmt.Errorf("cutoff: --stop-after requires a non-empty target")
	}
	s, err := store.Open(ctx, storePath, false)
	if err != nil {
		return MilestoneCutoff{}, false, err
	}
	defer s.Close()
	var resolved MilestoneCutoff
	changed := false
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(storelog.RuntimeConfigSchema); err != nil {
			return err
		}
		var rErr error
		resolved, rErr = resolveMilestoneCutoff(tx.Reader(), target)
		if rErr != nil {
			return rErr
		}
		var prevRaw string
		var previous *MilestoneCutoff
		scanErr := tx.QueryRow(`SELECT value_json FROM drain_runtime_config WHERE key=?`, CutoffKey).Scan(&prevRaw)
		if scanErr != nil && !errors.Is(scanErr, sql.ErrNoRows) {
			return scanErr
		}
		if scanErr == nil {
			var prev MilestoneCutoff
			if err := json.Unmarshal([]byte(prevRaw), &prev); err == nil {
				previous = &prev
			}
		}
		if previous != nil && previous.Target == resolved.Target && previous.Kind == resolved.Kind &&
			previous.Rank == resolved.Rank && previous.ItemID == resolved.ItemID && previous.Milestone == resolved.Milestone {
			return nil
		}
		raw, err := json.Marshal(resolved)
		if err != nil {
			return err
		}
		stamp := at.UTC().Format(time.RFC3339Nano)
		if _, err := tx.Exec(`INSERT INTO drain_runtime_config(key,value_json,source,updated_at,updated_by)
VALUES(?,?,?,?,?) ON CONFLICT(key) DO UPDATE SET
value_json=excluded.value_json,source=excluded.source,updated_at=excluded.updated_at,updated_by=excluded.updated_by`,
			CutoffKey, string(raw), source, stamp, updatedBy); err != nil {
			return err
		}
		resolved.Source = source
		resolved.UpdatedAt = stamp
		resolved.UpdatedBy = updatedBy
		changed = true
		if onChanged != nil {
			return onChanged(tx, previous, resolved)
		}
		return nil
	})
	return resolved, changed, err
}

// ClearCutoff removes any active milestone cutoff from drain_runtime_config.
func ClearCutoff(
	ctx context.Context,
	storePath string,
	onChanged func(tx *store.Tx, previous *MilestoneCutoff) error,
) (bool, error) {
	s, err := store.Open(ctx, storePath, false)
	if err != nil {
		return false, err
	}
	defer s.Close()
	changed := false
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		var exists bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='drain_runtime_config')`).Scan(&exists); err != nil || !exists {
			return err
		}
		var prevRaw string
		scanErr := tx.QueryRow(`SELECT value_json FROM drain_runtime_config WHERE key=?`, CutoffKey).Scan(&prevRaw)
		if errors.Is(scanErr, sql.ErrNoRows) {
			return nil
		}
		if scanErr != nil {
			return scanErr
		}
		var prev MilestoneCutoff
		var previous *MilestoneCutoff
		if err := json.Unmarshal([]byte(prevRaw), &prev); err == nil {
			previous = &prev
		}
		if _, err := tx.Exec(`DELETE FROM drain_runtime_config WHERE key=?`, CutoffKey); err != nil {
			return err
		}
		changed = true
		if onChanged != nil {
			return onChanged(tx, previous)
		}
		return nil
	})
	return changed, err
}

func resolveMilestoneCutoff(r *store.Reader, target string) (MilestoneCutoff, error) {
	var hasItems bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='items')`).Scan(&hasItems); err != nil {
		return MilestoneCutoff{}, err
	}
	hasMilestoneCol := false
	if hasItems {
		var cnt int
		if err := r.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('items') WHERE name='roadmap_milestone'`).Scan(&cnt); err == nil && cnt > 0 {
			hasMilestoneCol = true
		}
		var itemID, rank, milestone string
		query := `SELECT item_id, COALESCE(rank, ''), '' FROM items WHERE item_id = ?`
		if hasMilestoneCol {
			query = `SELECT item_id, COALESCE(rank, ''), COALESCE(roadmap_milestone, '') FROM items WHERE item_id = ?`
		}
		err := r.QueryRow(query, target).Scan(&itemID, &rank, &milestone)
		if err == nil {
			if rank == "" {
				return MilestoneCutoff{}, fmt.Errorf("cutoff: item %q has no rank; cannot use as milestone cutoff", itemID)
			}
			return MilestoneCutoff{
				Target:    target,
				Kind:      "item",
				Rank:      rank,
				ItemID:    itemID,
				Milestone: milestone,
			}, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return MilestoneCutoff{}, err
		}
	}

	if hasMilestoneCol {
		norm := strings.TrimSpace(strings.TrimLeft(target, "#"))
		if norm != "" {
			rows, err := r.Query(`SELECT DISTINCT roadmap_milestone FROM items WHERE roadmap_milestone != '' ORDER BY roadmap_milestone`)
			if err != nil {
				return MilestoneCutoff{}, err
			}
			var milestones []string
			for rows.Next() {
				var m string
				if err := rows.Scan(&m); err != nil {
					rows.Close()
					return MilestoneCutoff{}, err
				}
				milestones = append(milestones, m)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return MilestoneCutoff{}, err
			}
			if matched, err := matchMilestoneHeading(milestones, norm); err != nil {
				return MilestoneCutoff{}, err
			} else if matched != "" {
				itemID, rank, err := openMilestoneBoundary(r, matched)
				if errors.Is(err, sql.ErrNoRows) {
					return MilestoneCutoff{}, fmt.Errorf("cutoff: milestone %q has no open ranked items", matched)
				}
				if err != nil {
					return MilestoneCutoff{}, err
				}
				return MilestoneCutoff{
					Target:    target,
					Kind:      "milestone",
					Rank:      rank,
					ItemID:    itemID,
					Milestone: matched,
				}, nil
			}
		}
	}

	if strings.HasPrefix(target, "#") {
		return MilestoneCutoff{}, fmt.Errorf("cutoff: %q did not match any synced ## milestone heading", target)
	}
	if isValidRankToken(target) {
		return MilestoneCutoff{
			Target: target,
			Kind:   "rank",
			Rank:   target,
		}, nil
	}
	return MilestoneCutoff{}, fmt.Errorf("cutoff: --stop-after %q did not match any item, synced milestone, or valid rank token", target)
}

// openMilestoneBoundary selects the last live member of a milestone. Roadmap ranks
// form an r- namespace; if present, legacy placement ranks cannot move that boundary
// into a different namespace and accidentally lift later-milestone work into range.
func openMilestoneBoundary(r *store.Reader, milestone string) (string, string, error) {
	var itemID, rank string
	err := r.QueryRow(
		`SELECT item_id, rank FROM items
WHERE roadmap_milestone = ? AND rank != ''
  AND state NOT IN ('landed', 'closed', 'resolved-elsewhere')
ORDER BY CASE WHEN rank GLOB 'r-*' THEN 0 ELSE 1 END, rank DESC, item_id DESC LIMIT 1`,
		milestone,
	).Scan(&itemID, &rank)
	return itemID, rank, err
}

func refreshOpenMilestoneCutoff(r *store.Reader, cutoff *MilestoneCutoff) error {
	if cutoff == nil || cutoff.Kind != "milestone" || cutoff.Milestone == "" {
		return nil
	}
	itemID, rank, err := openMilestoneBoundary(r, cutoff.Milestone)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	cutoff.ItemID = itemID
	cutoff.Rank = rank
	return nil
}

func matchMilestoneHeading(milestones []string, norm string) (string, error) {
	var boundary, prefix []string
	for _, m := range milestones {
		if m == norm {
			return m, nil
		}
		if strings.HasPrefix(m, norm) {
			prefix = append(prefix, m)
			if len(m) > len(norm) {
				switch m[len(norm)] {
				case ':', ' ', '-', '/':
					boundary = append(boundary, m)
				}
			}
		}
	}
	if len(boundary) == 1 {
		return boundary[0], nil
	}
	if len(boundary) > 1 {
		return "", fmt.Errorf("cutoff: milestone prefix %q is ambiguous (%s)", norm, strings.Join(boundary, ", "))
	}
	if len(prefix) == 1 {
		return prefix[0], nil
	}
	if len(prefix) > 1 {
		return "", fmt.Errorf("cutoff: milestone prefix %q is ambiguous (%s)", norm, strings.Join(prefix, ", "))
	}
	return "", nil
}

func isValidRankToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'z')) {
			return false
		}
	}
	return true
}
