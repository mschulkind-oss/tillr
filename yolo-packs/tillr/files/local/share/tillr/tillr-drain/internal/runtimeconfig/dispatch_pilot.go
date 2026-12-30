package runtimeconfig

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/heavy"
	"github.com/mschulkind-oss/tillr/store"
)

// This override is deliberately outside the config reset groups: only --leave-pilot removes it.
const dispatchPilotKey = "dispatch_pilot"

const (
	PilotActive = "active"
	PilotPaused = "paused"
)

type DispatchPilot struct {
	State       string   `json:"state"`
	MilestoneID string   `json:"milestone_id"`
	RootIDs     []string `json:"root_ids"`
}

// ReadDispatchPilotFromReader distinguishes a missing overlay from a malformed one.
// A malformed record must remain an overlay, never fall back to ordinary admission.
func ReadDispatchPilotFromReader(r *store.Reader) (*DispatchPilot, error) {
	var exists bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='drain_runtime_config')`).Scan(&exists); err != nil || !exists {
		return nil, err
	}
	var raw string
	if err := r.QueryRow(`SELECT value_json FROM drain_runtime_config WHERE key=?`, dispatchPilotKey).Scan(&raw); errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var pilot DispatchPilot
	if err := json.Unmarshal([]byte(raw), &pilot); err != nil {
		pilot.State = "invalid"
	}
	return &pilot, nil
}

// DispatchPilotProblem validates the exact synced milestone and its declared roots, without
// filtering by queue state or faults. The configuration is also the pilot inventory.
func DispatchPilotProblem(r *store.Reader, pilot *DispatchPilot, cutoff *heavy.MilestoneCutoff) (string, error) {
	if (pilot.State != PilotActive && pilot.State != PilotPaused) || pilot.MilestoneID == "" || len(pilot.RootIDs) == 0 {
		return "pilot needs an active or paused state, a milestone ID and at least one root ID", nil
	}
	if cutoff == nil || cutoff.Kind != "milestone" || cutoff.Rank == "" || cutoff.MilestoneID != pilot.MilestoneID {
		return fmt.Sprintf("set the active cutoff with tillr-drain cutoff --stop-after %s", pilot.MilestoneID), nil
	}
	milestones, err := heavy.ReadRoadmapMilestones(r)
	if err != nil {
		return "", err
	}
	var milestone heavy.RoadmapMilestone
	for _, m := range milestones {
		if m.ID == pilot.MilestoneID {
			if milestone.ID != "" {
				return fmt.Sprintf("pilot milestone %q is ambiguous", m.ID), nil
			}
			milestone = m
		}
	}
	if milestone.ID == "" {
		return fmt.Sprintf("pilot milestone %q is not synced", pilot.MilestoneID), nil
	}
	seen := make(map[string]bool, len(pilot.RootIDs))
	for _, id := range pilot.RootIDs {
		if strings.TrimSpace(id) == "" || seen[id] {
			return fmt.Sprintf("empty or duplicate pilot root ID %q", id), nil
		}
		seen[id] = true
		var member bool
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM items WHERE item_id=? AND roadmap_file=? AND roadmap_milestone=?)`, id, milestone.RoadmapFile, milestone.Heading).Scan(&member); err != nil {
			return "", err
		}
		if !member {
			return fmt.Sprintf("pilot root %q is unknown or not in milestone %q", id, pilot.MilestoneID), nil
		}
	}
	return "", nil
}

// SetDispatchPilot validates and replaces the overlay in the same transaction. A nil pilot
// pauses the current record without changing its milestone or inventory.
func SetDispatchPilot(ctx context.Context, path string, pilot *DispatchPilot, actor string, at time.Time, live bool) (bool, error) {
	s, err := store.Open(ctx, path, false)
	if err != nil {
		return false, err
	}
	defer s.Close()
	var changed bool
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		r := tx.Reader()
		if pilot == nil {
			existing, err := ReadDispatchPilotFromReader(r)
			if err != nil {
				return err
			}
			if existing == nil {
				return fmt.Errorf("no pilot to pause; use --pilot MILESTONE --only ROOT_IDS to enter pilot mode")
			}
			existing.State = PilotPaused
			pilot = existing
		} else {
			var cutoff heavy.CutoffState
			if err := heavy.ReadCutoffFromReader(r, &cutoff); err != nil {
				return err
			}
			problem, err := DispatchPilotProblem(r, pilot, cutoff.Cutoff)
			if err != nil {
				return err
			}
			if problem != "" {
				return errors.New(problem)
			}
		}
		body, err := json.Marshal(pilot)
		if err != nil {
			return err
		}
		changed, err = setOverride(tx, dispatchPilotKey, body, actor, at, live)
		return err
	})
	return changed, err
}

func LeaveDispatchPilot(ctx context.Context, path, actor string, at time.Time, live bool) (bool, error) {
	cleared, err := Reset(ctx, path, []string{dispatchPilotKey}, actor, at, live)
	return len(cleared) > 0, err
}
