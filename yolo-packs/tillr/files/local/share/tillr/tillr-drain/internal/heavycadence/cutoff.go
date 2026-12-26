package heavycadence

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	coreheavy "github.com/mschulkind-oss/tillr/heavy"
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
	return heavy.ReadCutoffFromReader(r, out)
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
			previous.Rank == resolved.Rank && previous.ItemID == resolved.ItemID && previous.Milestone == resolved.Milestone &&
			previous.MilestoneID == resolved.MilestoneID && previous.RoadmapFile == resolved.RoadmapFile && previous.Position == resolved.Position {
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

	roadmapRows, err := coreheavy.ReadRoadmapMilestones(r)
	if err != nil {
		return MilestoneCutoff{}, err
	}
	for _, m := range roadmapRows {
		if m.ID == target {
			return milestoneCutoffFor(r, target, m)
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
				row, err := milestoneRowForHeading(r, matched)
				if err != nil {
					return MilestoneCutoff{}, err
				}
				return milestoneCutoffFor(r, target, row)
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

// milestoneCutoffFor builds the cutoff for one roadmap milestone and its open boundary.
func milestoneCutoffFor(r *store.Reader, target string, row coreheavy.RoadmapMilestone) (MilestoneCutoff, error) {
	cutoff := MilestoneCutoff{
		Target:      target,
		Kind:        "milestone",
		Milestone:   row.Heading,
		MilestoneID: row.ID,
		RoadmapFile: row.RoadmapFile,
		Position:    row.Position,
	}
	itemID, rank, err := coreheavy.MilestoneBoundary(r, &cutoff)
	if errors.Is(err, sql.ErrNoRows) {
		return MilestoneCutoff{}, fmt.Errorf("cutoff: milestone %q has no open ranked items", row.Heading)
	}
	if err != nil {
		return MilestoneCutoff{}, err
	}
	cutoff.ItemID = itemID
	cutoff.Rank = rank
	return cutoff, nil
}

// milestoneRowForHeading returns the one roadmap milestone a heading names. A new cutoff needs an
// ID, so a heading without one is refused with the line to add under it.
func milestoneRowForHeading(r *store.Reader, heading string) (coreheavy.RoadmapMilestone, error) {
	rows, err := coreheavy.ReadRoadmapMilestones(r)
	if err != nil {
		return coreheavy.RoadmapMilestone{}, err
	}
	var same, withID []coreheavy.RoadmapMilestone
	for _, m := range rows {
		if m.Heading == heading {
			same = append(same, m)
			if m.ID != "" {
				withID = append(withID, m)
			}
		}
	}
	switch {
	case len(withID) == 1:
		return withID[0], nil
	case len(withID) > 1:
		places := make([]string, len(withID))
		for i, m := range withID {
			places[i] = fmt.Sprintf("%s:%d (%s)", m.RoadmapFile, m.Line, m.ID)
		}
		return coreheavy.RoadmapMilestone{}, fmt.Errorf("cutoff: milestone heading %q is ambiguous (%s); stop after its ID instead", heading, strings.Join(places, ", "))
	case len(same) > 0:
		return coreheavy.RoadmapMilestone{}, fmt.Errorf("cutoff: milestone %q has no ID; add this line directly under its heading in %s:%d, then sync: %s",
			heading, same[0].RoadmapFile, same[0].Line, milestoneAnchorLine(heading))
	}
	return coreheavy.RoadmapMilestone{}, fmt.Errorf("cutoff: milestone %q has no ID; add this line directly under its heading, then sync: %s",
		heading, milestoneAnchorLine(heading))
}

// milestoneAnchorLine is the line that gives a heading a milestone ID. The ID is derived from the
// heading text once, here; after that the line is the permanent name and the heading may change.
func milestoneAnchorLine(heading string) string {
	slug := strings.Trim(milestoneSlugRun.ReplaceAllString(strings.ToLower(heading), "-"), "-")
	return fmt.Sprintf(`<a id="ms-%s"></a>`, slug)
}

var milestoneSlugRun = regexp.MustCompile(`[^a-z0-9]+`)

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
