package lanestate

import (
	"database/sql"
	"errors"
	"strings"

	"github.com/mschulkind-oss/tillr/store"
)

// Lane lifecycle values, from the lanes.lifecycle column (design: tillr-live-drain-config
// section 3.2). A store that predates the column reads every row as active.
const (
	LifecycleActive   = "active"
	LifecycleDraining = "draining"
	LifecycleRetired  = "retired"
)

// Retention reasons a draining lane reports (design section 3.5).
const (
	RetainRunning   = "running"
	RetainPaused    = "paused by scaling"
	RetainWorkflow  = "finishing a workflow"
	RetainCandidate = "holding a candidate"
)

// LifecycleColumn reports whether lanes carries the lifecycle column. It introspects the
// schema and never migrates, so a read-only face may call it on an old store.
func LifecycleColumn(r *store.Reader) (bool, error) {
	var n int
	if err := r.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('lanes') WHERE name = 'lifecycle'`).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

// LifecycleExpr is the SQL expression that reads a lane's lifecycle. Without the column
// every lane is active, so the query never names a column the store lacks.
func LifecycleExpr(hasColumn bool) string {
	if hasColumn {
		return "COALESCE(lifecycle, 'active')"
	}
	return "'active'"
}

// DrainingLane is one draining lane and why it has not yet retired.
type DrainingLane struct {
	LaneID string
	RunID  string
	Reason string
}

// PoolStatus counts one pool (ordinary or express) by lifecycle. Retired rows are in
// neither count.
type PoolStatus struct {
	Active   int
	Draining []DrainingLane
}

// Status reads ordinary and express pools. desk- lanes are document desks, not pool
// lanes, and are skipped.
func Status(r *store.Reader) (ordinary, express PoolStatus, err error) {
	has, err := LifecycleColumn(r)
	if err != nil {
		return ordinary, express, err
	}
	rows, err := r.Query(`SELECT lane_id, state, COALESCE(run_id, ''), ` + LifecycleExpr(has) + ` FROM lanes ORDER BY lane_id`)
	if err != nil {
		if isNoTable(err) {
			return ordinary, express, nil
		}
		return ordinary, express, err
	}
	type laneRec struct{ id, state, runID, lifecycle string }
	var recs []laneRec
	for rows.Next() {
		var l laneRec
		if err := rows.Scan(&l.id, &l.state, &l.runID, &l.lifecycle); err != nil {
			rows.Close()
			return ordinary, express, err
		}
		recs = append(recs, l)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return ordinary, express, err
	}
	rows.Close()

	var held map[string]HeldLane
	for _, l := range recs {
		if l.lifecycle == LifecycleRetired || strings.HasPrefix(l.id, "desk-") {
			continue
		}
		pool := &ordinary
		if strings.HasPrefix(l.id, "express-") {
			pool = &express
		}
		switch l.lifecycle {
		case LifecycleActive:
			pool.Active++
		case LifecycleDraining:
			if held == nil {
				if held, err = HeldByLane(r); err != nil {
					return ordinary, express, err
				}
			}
			reason, err := retainReason(r, l.id, l.state, l.runID, held)
			if err != nil {
				return ordinary, express, err
			}
			pool.Draining = append(pool.Draining, DrainingLane{LaneID: l.id, RunID: l.runID, Reason: reason})
		}
	}
	return ordinary, express, nil
}

// retainReason says why a draining lane has not retired. A paused run is held by scaling;
// a lane holding an unlanded candidate is held for it; a live run is running; anything
// else is finishing a workflow's remaining steps.
func retainReason(r *store.Reader, laneID, state, runID string, held map[string]HeldLane) (string, error) {
	if runID != "" {
		var runState string
		err := r.QueryRow(`SELECT COALESCE(state, '') FROM runs WHERE run_id = ?`, runID).Scan(&runState)
		if err != nil && !errors.Is(err, sql.ErrNoRows) && !isNoTable(err) {
			return "", err
		}
		if runState == "paused" {
			return RetainPaused, nil
		}
	}
	if _, ok := held[laneID]; ok {
		return RetainCandidate, nil
	}
	if state == "leased" && runID != "" {
		return RetainRunning, nil
	}
	return RetainWorkflow, nil
}

func isNoTable(err error) bool {
	return err != nil && strings.Contains(err.Error(), "no such table")
}
