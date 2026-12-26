package heavy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/mschulkind-oss/tillr/store"
)

// CutoffKey retains the existing SQLite row key for compatibility with existing stores.
const CutoffKey = "release_cutoff"

// MilestoneCutoff is the persisted milestone cutoff.
type MilestoneCutoff struct {
	Target    string `json:"target"`
	Kind      string `json:"kind"`
	Rank      string `json:"rank"`
	ItemID    string `json:"item_id,omitempty"`
	Milestone string `json:"milestone,omitempty"`
	// MilestoneID is the permanent ms- anchor of the milestone; a cutoff that has one decides
	// membership by it, not by the heading text. Empty for a cutoff stored by heading.
	MilestoneID string `json:"milestone_id,omitempty"`
	// RoadmapFile and Position are the milestone's place in its roadmap, as last synced. They
	// are kept when the ID later disappears from the roadmap.
	RoadmapFile string `json:"roadmap_file,omitempty"`
	Position    int    `json:"position,omitempty"`
	Source      string `json:"source,omitempty"`
	UpdatedAt   string `json:"updated_at,omitempty"`
	UpdatedBy   string `json:"updated_by,omitempty"`
}

// CutoffState is the persisted milestone cutoff state.
type CutoffState struct {
	Cutoff *MilestoneCutoff `json:"cutoff,omitempty"`
}

// ReadCutoff reads the milestone cutoff from drain_runtime_config.
// An absent store, table, or cutoff row returns an inactive state.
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
	var exists bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='drain_runtime_config')`).Scan(&exists); err != nil || !exists {
		return err
	}
	var cutoffRaw, cSource, cUpdatedAt, cUpdatedBy string
	cErr := r.QueryRow(`SELECT value_json, source, updated_at, updated_by FROM drain_runtime_config WHERE key=?`, CutoffKey).
		Scan(&cutoffRaw, &cSource, &cUpdatedAt, &cUpdatedBy)
	if errors.Is(cErr, sql.ErrNoRows) {
		return nil
	}
	if cErr != nil {
		return cErr
	}
	var cutoff MilestoneCutoff
	if err := json.Unmarshal([]byte(cutoffRaw), &cutoff); err != nil {
		return err
	}
	if cutoff.Source == "" {
		cutoff.Source = cSource
	}
	if cutoff.UpdatedAt == "" {
		cutoff.UpdatedAt = cUpdatedAt
	}
	if cutoff.UpdatedBy == "" {
		cutoff.UpdatedBy = cUpdatedBy
	}
	if err := resolveDynamicMilestoneCutoff(r, &cutoff); err != nil {
		return err
	}
	out.Cutoff = &cutoff
	return nil
}

// resolveDynamicMilestoneCutoff refreshes a milestone or item milestone cutoff against the
// current items table so newly added or re-ranked items inside the same milestone (or
// before a re-ranked anchor item) are evaluated against live ranks rather than the rank
// snapshotted when --stop-after was activated.
func resolveDynamicMilestoneCutoff(r *store.Reader, cutoff *MilestoneCutoff) error {
	if cutoff == nil {
		return nil
	}
	switch cutoff.Kind {
	case "milestone":
		if cutoff.Milestone == "" && cutoff.MilestoneID == "" {
			return nil
		}
		var hasItems bool
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='items')`).Scan(&hasItems); err != nil || !hasItems {
			return err
		}
		var hasMilestone int
		if err := r.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('items') WHERE name='roadmap_milestone'`).Scan(&hasMilestone); err != nil || hasMilestone == 0 {
			return err
		}
		if cutoff.MilestoneID != "" {
			// Refresh the label and place from the roadmap rows. A missing ID keeps the stored ones.
			rows, err := ReadRoadmapMilestones(r)
			if err != nil {
				return err
			}
			for _, m := range rows {
				if m.ID == cutoff.MilestoneID {
					cutoff.Milestone, cutoff.RoadmapFile, cutoff.Position = m.Heading, m.RoadmapFile, m.Position
					break
				}
			}
		}
		itemID, rank, err := MilestoneBoundary(r, cutoff)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		cutoff.ItemID = itemID
		cutoff.Rank = rank
		return nil
	case "item":
		if cutoff.ItemID == "" {
			return nil
		}
		var hasItems bool
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='items')`).Scan(&hasItems); err != nil || !hasItems {
			return err
		}
		var hasMilestone int
		if err := r.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('items') WHERE name='roadmap_milestone'`).Scan(&hasMilestone); err != nil {
			return err
		}
		query := `SELECT COALESCE(rank, ''), '' FROM items WHERE item_id = ?`
		if hasMilestone > 0 {
			query = `SELECT COALESCE(rank, ''), COALESCE(roadmap_milestone, '') FROM items WHERE item_id = ?`
		}
		var rank, milestone string
		err := r.QueryRow(query, cutoff.ItemID).Scan(&rank, &milestone)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if rank != "" {
			cutoff.Rank = rank
		}
		if hasMilestone > 0 {
			cutoff.Milestone = milestone
		}
		return nil
	default:
		return nil
	}
}
