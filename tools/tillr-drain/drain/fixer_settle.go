package drain

import (
	"context"
	"syscall"

	"github.com/mschulkind-oss/tillr-drain/fixer"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// settleResolvedFixerRuns ends and settles any run records and leased lanes belonging to
// trunk fixers in StateResolvedElsewhere so they do not show as live. It covers paused,
// running, resumed (run.resume seq above runs.event_seq), unexamined drain.started
// events, locally active runs, and examination-leased runs.
func (l *Loop) settleResolvedFixerRuns(ctx context.Context) error {
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	var needed bool
	var activeToStop []string
	l.mu.Lock()
	active := make([]string, 0, len(l.active))
	for id := range l.active {
		active = append(active, id)
	}
	l.mu.Unlock()
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var e error
		needed, e = hasUnfinishedResolvedFixerRuns(r)
		if e != nil {
			return e
		}
		if len(active) > 0 {
			fixers, e := resolvedFixerIDs(r)
			if e != nil {
				return e
			}
			if len(fixers) > 0 {
				hasReadOnly, e := tableExists(r, "read_only_runs")
				if e != nil {
					return e
				}
				hasNodes, e := tableExists(r, "node_runs")
				if e != nil {
					return e
				}
				hasDispatches, e := tableExists(r, "dispatches")
				if e != nil {
					return e
				}
				for _, runID := range active {
					for _, fixerID := range fixers {
						belongs, e := runBelongsToItem(r, runID, fixerID, hasReadOnly, hasNodes, hasDispatches)
						if e != nil {
							return e
						}
						if belongs {
							activeToStop = append(activeToStop, runID)
							break
						}
					}
				}
			}
		}
		return nil
	}); err != nil {
		return err
	}
	for _, runID := range activeToStop {
		l.stopActiveFixerRun(runID)
	}
	if !needed {
		return nil
	}
	at := l.cfg.Now().UTC()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		r := tx.Reader()
		fixers, err := resolvedFixerIDs(r)
		if err != nil || len(fixers) == 0 {
			return err
		}
		hasReadOnly, err := tableExists(r, "read_only_runs")
		if err != nil {
			return err
		}
		hasNodes, err := tableExists(r, "node_runs")
		if err != nil {
			return err
		}
		hasPauses, err := tableExists(r, "quota_pauses")
		if err != nil {
			return err
		}
		hasDispatches, err := tableExists(r, "dispatches")
		if err != nil {
			return err
		}
		for _, fixerID := range fixers {
			if hasReadOnly {
				if _, err := tx.Exec(`UPDATE read_only_runs SET settled=1 WHERE item_id=? AND settled=0`, fixerID); err != nil {
					return err
				}
			}
			if hasNodes {
				if _, err := tx.Exec(`UPDATE node_runs SET outcome='superseded' WHERE item_id=? AND outcome='running'`, fixerID); err != nil {
					return err
				}
			}
			if hasPauses {
				if _, err := tx.Exec(`DELETE FROM quota_pauses WHERE item_id=?`, fixerID); err != nil {
					return err
				}
			}
			rows, err := r.Query(`SELECT run_id, state, event_seq FROM runs WHERE item_id=?`, fixerID)
			if err != nil {
				return err
			}
			var toSettle []string
			for rows.Next() {
				var runID, state string
				var eventSeq int64
				if err := rows.Scan(&runID, &state, &eventSeq); err != nil {
					rows.Close()
					return err
				}
				if !isTerminalRunState(state) {
					toSettle = append(toSettle, runID)
					continue
				}
				var resumed bool
				if err := r.QueryRow(
					`SELECT EXISTS(SELECT 1 FROM events WHERE kind=? AND object_type='run' AND object_id=? AND seq>?)`,
					run.ResumeKind, runID, eventSeq,
				).Scan(&resumed); err != nil {
					rows.Close()
					return err
				}
				if resumed {
					toSettle = append(toSettle, runID)
				}
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()
			for _, runID := range toSettle {
				if err := settleFixerRunRow(ctx, tx, runID, at); err != nil {
					return err
				}
			}
			unexaminedRows, err := r.Query(
				`SELECT DISTINCT e.object_id FROM events e
				 WHERE e.kind=? AND e.object_type='run'
				   AND json_valid(e.payload) AND json_extract(e.payload,'$.decision.item_id')=?
				   AND NOT EXISTS(SELECT 1 FROM events x WHERE x.kind=? AND x.object_type='run' AND x.object_id=e.object_id)`,
				dispatchStartedKind, fixerID, examinationDoneKind,
			)
			if err != nil {
				return err
			}
			var unexamined []string
			for unexaminedRows.Next() {
				var runID string
				if err := unexaminedRows.Scan(&runID); err != nil {
					unexaminedRows.Close()
					return err
				}
				unexamined = append(unexamined, runID)
			}
			if err := unexaminedRows.Err(); err != nil {
				unexaminedRows.Close()
				return err
			}
			unexaminedRows.Close()
			for _, runID := range unexamined {
				if err := appendEffect(tx, examinationDoneKind, runID, struct{}{}, at); err != nil {
					return err
				}
			}
		}

		laneRows, err := r.Query(`SELECT lane_id, run_id FROM lanes WHERE state='leased' AND run_id IS NOT NULL`)
		if err != nil {
			return err
		}
		type leasedLane struct{ laneID, runID string }
		var leased []leasedLane
		for laneRows.Next() {
			var ll leasedLane
			if err := laneRows.Scan(&ll.laneID, &ll.runID); err != nil {
				laneRows.Close()
				return err
			}
			leased = append(leased, ll)
		}
		if err := laneRows.Err(); err != nil {
			laneRows.Close()
			return err
		}
		laneRows.Close()

		for _, ll := range leased {
			for _, fixerID := range fixers {
				belongs, err := runBelongsToItem(r, ll.runID, fixerID, hasReadOnly, hasNodes, hasDispatches)
				if err != nil {
					return err
				}
				if belongs {
					if _, err := run.ReleaseLaneInTx(ctx, tx, ll.laneID, "fixer "+fixerID+" resolved elsewhere", at); err != nil {
						return err
					}
					break
				}
			}
		}
		return nil
	})
}

func resolvedFixerIDs(r *store.Reader) ([]string, error) {
	return fixer.ResolvedFixerIDs(r)
}

func hasUnfinishedResolvedFixerRuns(r *store.Reader) (bool, error) {
	return fixer.HasUnfinishedResolvedFixerRuns(r)
}

func (l *Loop) stopActiveFixerRun(runID string) {
	l.mu.Lock()
	if l.stoppedRuns == nil {
		l.stoppedRuns = map[string]bool{}
	}
	l.stoppedRuns[runID] = true
	cancel := l.activeCancels[runID]
	if cancel == nil {
		delete(l.active, runID)
	}
	l.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if l.cfg.Store != "" {
		here, _ := currentLoopOwner()
		if faces, err := liveRunFaces(l.cfg.Store, runID, here); err == nil {
			for _, face := range faces {
				_ = syscall.Kill(face.PID, syscall.SIGTERM)
			}
		}
	}
}
