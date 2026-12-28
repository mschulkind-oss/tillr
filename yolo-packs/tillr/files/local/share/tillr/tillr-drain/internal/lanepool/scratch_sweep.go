package lanepool

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/dirgc"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	// DefaultMaxLaneScratchRuns bounds how many completed per-run scratch
	// directories are retained per lane directory.
	DefaultMaxLaneScratchRuns = dirgc.DefaultMaxLaneScratchRuns
	// DefaultMaxScratchBytes caps total retained completed lane scratch bytes
	// across all scanned lane roots.
	DefaultMaxScratchBytes = dirgc.DefaultMaxScratchBytes
)

// ScratchSweepOptions configures one bounded sweep over per-lane scratch/ and
// durable/ directories across .tillr/lanes/, .tillr/items/, and any explicit
// LaneRoot.
type ScratchSweepOptions = dirgc.ScratchSweepOptions

// ScratchSweepEntry records one inspected per-run scratch directory.
type ScratchSweepEntry = dirgc.ScratchSweepEntry

// ScratchSweepReport summarizes one per-lane scratch sweep pass.
type ScratchSweepReport = dirgc.ScratchSweepReport

// CollectLaneRoots returns the deduplicated set of lane root directories for a
// repository: <root>/.tillr/lanes, <root>/.tillr/items, and any explicit extra
// lane root.
func CollectLaneRoots(root, extra string) []string {
	return dirgc.CollectLaneRoots(root, extra)
}

// SweepLaneScratch sweeps stale/completed per-run scratch/ and durable/
// subdirectories across .tillr/lanes/, .tillr/items/, and any explicit
// LaneRoot, defaulting directory removal to RemoveEndedDir.
func SweepLaneScratch(ctx context.Context, opts ScratchSweepOptions) (ScratchSweepReport, error) {
	if opts.RemoveDir == nil {
		opts.RemoveDir = RemoveEndedDir
	}
	return dirgc.SweepLaneScratch(ctx, opts)
}

// SweepLaneScratchForStore reads active/in-flight run IDs from storePath,
// merges them with opts.ActiveRuns, and sweeps stale/completed per-lane
// scratch/ directories across .tillr/lanes/, .tillr/items/, and opts.LaneRoot.
func SweepLaneScratchForStore(ctx context.Context, storePath string, opts ScratchSweepOptions) (ScratchSweepReport, error) {
	activeRuns := make(map[string]bool, len(opts.ActiveRuns))
	for k, v := range opts.ActiveRuns {
		if v {
			activeRuns[k] = true
		}
	}
	protectedLanes := make(map[string]bool, len(opts.ProtectedLanes))
	for lane, protected := range opts.ProtectedLanes {
		if protected {
			protectedLanes[lane] = true
		}
	}
	if strings.TrimSpace(storePath) != "" {
		storeActive, storeProtectedLanes, err := readActiveScratchRuns(ctx, storePath)
		if err != nil {
			return ScratchSweepReport{}, err
		}
		for id := range storeActive {
			activeRuns[id] = true
		}
		for lane := range storeProtectedLanes {
			protectedLanes[lane] = true
		}
		protected, err := dirgc.ReadProofArtifactRefs(ctx, storePath)
		if err != nil {
			return ScratchSweepReport{}, err
		}
		if opts.ProtectedPaths == nil && len(protected) > 0 {
			opts.ProtectedPaths = map[string]bool{}
		}
		for path := range protected {
			opts.ProtectedPaths[path] = true
		}
	}
	opts.ActiveRuns = activeRuns
	opts.ProtectedLanes = protectedLanes
	return SweepLaneScratch(ctx, opts)
}

func readActiveScratchRuns(ctx context.Context, storePath string) (map[string]bool, map[string]bool, error) {
	active := map[string]bool{}
	protectedLanes := map[string]bool{}
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return nil, nil, fmt.Errorf("lanepool: opening store %s: %w", storePath, err)
	}
	defer s.Close()

	err = s.ReadTx(ctx, func(r *store.Reader) error {
		terminalItems := map[string]bool{}
		if tableExists(r, "items") {
			rows, err := r.Query(`SELECT item_id, state FROM items`)
			if err != nil {
				return fmt.Errorf("lanepool: querying items: %w", err)
			}
			for rows.Next() {
				var itemID, state string
				if err := rows.Scan(&itemID, &state); err != nil {
					rows.Close()
					return err
				}
				switch state {
				case "landed", "closed", "superseded", "resolved-elsewhere", "done", "canceled", "cancelled":
					terminalItems[itemID] = true
				default:
					protectedLanes[itemID] = true
				}
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()
		}

		if tableExists(r, "lanes") {
			hasRetention := columnExists(r, "lanes", "retention_state")
			query := `SELECT state, 'free', COALESCE(run_id, '') FROM lanes`
			if hasRetention {
				query = `SELECT state, COALESCE(retention_state, 'free'), COALESCE(run_id, '') FROM lanes`
			}
			rows, err := r.Query(query)
			if err != nil {
				return fmt.Errorf("lanepool: querying lanes: %w", err)
			}
			for rows.Next() {
				var state, retention, runID string
				if err := rows.Scan(&state, &retention, &runID); err != nil {
					rows.Close()
					return err
				}
				if runID != "" && (state != run.LaneStateIdle || (retention != "" && retention != "free")) {
					active[runID] = true
				}
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()
		}

		if tableExists(r, "runs") {
			rows, err := r.Query(`SELECT run_id, COALESCE(item_id, ''), state, COALESCE(finished_at, '') FROM runs`)
			if err != nil {
				return fmt.Errorf("lanepool: querying runs: %w", err)
			}
			for rows.Next() {
				var runID, itemID, state, finishedAt string
				if err := rows.Scan(&runID, &itemID, &state, &finishedAt); err != nil {
					rows.Close()
					return err
				}
				runTerminal := state == run.StateExited || state == run.StateFailedToStart || state == run.StateTimedOut
				if !runTerminal && terminalItems[itemID] && (state == run.StateInterrupted || state == run.StatePaused) {
					runTerminal = true
				}
				if !runTerminal {
					if state == run.StateRunning || state == run.StatePaused || state == run.StateInterrupted {
						active[runID] = true
					} else if f := strings.TrimSpace(finishedAt); f == "" || f == "0" {
						active[runID] = true
					}
				}
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()
		}

		if tableExists(r, "read_only_runs") {
			rows, err := r.Query(`SELECT COALESCE(run_id, '') FROM read_only_runs WHERE settled = 0`)
			if err != nil {
				return fmt.Errorf("lanepool: querying read_only_runs: %w", err)
			}
			for rows.Next() {
				var runID string
				if err := rows.Scan(&runID); err != nil {
					rows.Close()
					return err
				}
				if runID != "" {
					active[runID] = true
				}
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return active, protectedLanes, nil
}

func tableExists(r *store.Reader, name string) bool {
	var found string
	err := r.QueryRow(`SELECT name FROM sqlite_master WHERE type = 'table' AND name = ?`, name).Scan(&found)
	return err == nil && found == name
}

func columnExists(r *store.Reader, table, column string) bool {
	rows, err := r.Query(fmt.Sprintf("PRAGMA table_info(%s)", table))
	if err != nil {
		return false
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return false
		}
		if name == column {
			return true
		}
	}
	return false
}
