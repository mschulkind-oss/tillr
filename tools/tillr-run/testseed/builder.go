// Package testseed provides init-free test-only builders for seeding
// tillr-run-owned SQLite tables through tillr-run's own DDL instead of
// hand-typed SQL in consumer tests (RI-02).
package testseed

import (
	"database/sql"

	"github.com/mschulkind-oss/tillr-run/schema/ddl"
)

// SQLExecutor is satisfied by *sql.DB and *sql.Tx so test builders can seed
// run rows inside an existing transaction or directly on a database.
type SQLExecutor interface {
	Exec(query string, args ...any) (sql.Result, error)
}

func ensureDDL(exec SQLExecutor) error {
	_, err := exec.Exec(ddl.RunDDL)
	return err
}

// Run describes one row of `runs`.
type Run struct {
	RunID                 string
	ItemID                *string
	LaneID                string
	Backend               string
	Route                 *string
	Harness               *string
	Seat                  *string
	Workflow              *string
	Node                  *string
	State                 string
	MachineState          string
	Generation            int64
	LeaseEpoch            int64
	ExitCode              *int
	EndCause              *string
	StartedAt             int64
	FinishedAt            int64
	ArtifactRefs          string
	EventSeq              int64
	ExtensionSet          *string
	UsageTokens           *int64
	UsageCostUSD          *float64
	ChildRuns             *int64
	ChildTokens           *int64
	ChildCostUSD          *float64
	ParentReadCalls       *int64
	ParentSearchBashCalls *int64
	ScoutFallback         *int
	RunnerPID             *int64
	RunnerStart           *string
}

// SeedRuns inserts rows into `runs`.
func SeedRuns(exec SQLExecutor, rows ...Run) error {
	if err := ensureDDL(exec); err != nil {
		return err
	}
	for _, r := range rows {
		if r.MachineState == "" {
			r.MachineState = "staged"
		}
		if r.ArtifactRefs == "" {
			r.ArtifactRefs = "[]"
		}
		if _, err := exec.Exec(
			`INSERT INTO runs (
				run_id, item_id, lane_id, backend, route, harness, seat, workflow, node,
				state, machine_state, generation, lease_epoch, exit_code, end_cause,
				started_at, finished_at, artifact_refs, event_seq, extension_set,
				usage_tokens, usage_cost_usd, child_runs, child_tokens, child_cost_usd,
				parent_read_calls, parent_search_bash_calls, scout_fallback, runner_pid, runner_start
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			r.RunID, r.ItemID, r.LaneID, r.Backend, r.Route, r.Harness, r.Seat, r.Workflow, r.Node,
			r.State, r.MachineState, r.Generation, r.LeaseEpoch, r.ExitCode, r.EndCause,
			r.StartedAt, r.FinishedAt, r.ArtifactRefs, r.EventSeq, r.ExtensionSet,
			r.UsageTokens, r.UsageCostUSD, r.ChildRuns, r.ChildTokens, r.ChildCostUSD,
			r.ParentReadCalls, r.ParentSearchBashCalls, r.ScoutFallback, r.RunnerPID, r.RunnerStart,
		); err != nil {
			return err
		}
	}
	return nil
}

// Lane describes one row of `lanes`.
type Lane struct {
	LaneID         string
	State          string
	RetentionState string
	LeaseEpoch     int64
	RunID          *string
	LeasedUntil    *int64
}

// SeedLanes inserts rows into `lanes`.
func SeedLanes(exec SQLExecutor, rows ...Lane) error {
	if err := ensureDDL(exec); err != nil {
		return err
	}
	for _, r := range rows {
		if r.RetentionState == "" {
			r.RetentionState = "free"
		}
		if _, err := exec.Exec(
			`INSERT INTO lanes (lane_id, state, retention_state, lease_epoch, run_id, leased_until) VALUES (?, ?, ?, ?, ?, ?)`,
			r.LaneID, r.State, r.RetentionState, r.LeaseEpoch, r.RunID, r.LeasedUntil,
		); err != nil {
			return err
		}
	}
	return nil
}

// ReadOnlyRun describes one row of `read_only_runs`.
type ReadOnlyRun struct {
	RunID   string
	GroupID string
	ItemID  string
	LaneID  string
	Settled int
}

// SeedReadOnlyRuns inserts rows into `read_only_runs`.
func SeedReadOnlyRuns(exec SQLExecutor, rows ...ReadOnlyRun) error {
	if err := ensureDDL(exec); err != nil {
		return err
	}
	for _, r := range rows {
		if _, err := exec.Exec(
			`INSERT INTO read_only_runs (run_id, group_id, item_id, lane_id, settled) VALUES (?, ?, ?, ?, ?)`,
			r.RunID, r.GroupID, r.ItemID, r.LaneID, r.Settled,
		); err != nil {
			return err
		}
	}
	return nil
}

// QuotaPause describes one row of `quota_pauses`.
type QuotaPause struct {
	RunID    string
	ItemID   string
	LaneID   string
	Backend  string
	State    string
	PausedAt int64
}

// SeedQuotaPauses inserts rows into `quota_pauses`.
func SeedQuotaPauses(exec SQLExecutor, rows ...QuotaPause) error {
	if err := ensureDDL(exec); err != nil {
		return err
	}
	for _, r := range rows {
		if r.State == "" {
			r.State = "waiting"
		}
		if _, err := exec.Exec(
			`INSERT INTO quota_pauses (run_id, item_id, lane_id, backend, state, paused_at) VALUES (?, ?, ?, ?, ?, ?)`,
			r.RunID, r.ItemID, r.LaneID, r.Backend, r.State, r.PausedAt,
		); err != nil {
			return err
		}
	}
	return nil
}
