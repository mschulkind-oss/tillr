// Package testseed provides test-only builders for seeding tillr-drain-owned
// SQLite tables through tillr-drain's own schema instead of hand-typed SQL in
// consumer tests (RI-02).
package testseed

import (
	"database/sql"

	_ "github.com/mschulkind-oss/tillr-drain/schema"
)

// SQLExecutor is satisfied by *sql.DB and *sql.Tx so test builders can seed
// drain rows inside an existing transaction or directly on a database.
type SQLExecutor interface {
	Exec(query string, args ...any) (sql.Result, error)
}

// Dispatch describes one row of `dispatches`.
type Dispatch struct {
	DecisionID   string
	ItemID       string
	LaneID       *string
	RunID        *string
	Action       string
	Reason       string
	DispatchedAt int64
	DeferredBy   *string
	Seat         *string
	PassID       *string
	Backend      *string
}

// SeedDispatches inserts rows into `dispatches`.
func SeedDispatches(exec SQLExecutor, rows ...Dispatch) error {
	for _, r := range rows {
		if _, err := exec.Exec(
			`INSERT INTO dispatches (decision_id, item_id, lane_id, run_id, action, reason, dispatched_at, deferred_by, seat, pass_id, backend)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			r.DecisionID, r.ItemID, r.LaneID, r.RunID, r.Action, r.Reason, r.DispatchedAt, r.DeferredBy, r.Seat, r.PassID, r.Backend,
		); err != nil {
			return err
		}
	}
	return nil
}

// DrainPass describes one row of `drain_passes`.
type DrainPass struct {
	TickID         string
	StartedAt      int64
	StageMS        int64
	DispatchMS     int64
	GateMS         int64
	LandMS         int64
	GateBudgetMS   int64
	GateOverBudget int64
	EndedAt        *int64
	GateCount      *int64
}

// SeedDrainPasses inserts rows into `drain_passes`.
func SeedDrainPasses(exec SQLExecutor, rows ...DrainPass) error {
	for _, r := range rows {
		if _, err := exec.Exec(
			`INSERT INTO drain_passes (tick_id, started_at, stage_ms, dispatch_ms, gate_ms, land_ms, gate_budget_ms, gate_over_budget, ended_at, gate_count)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			r.TickID, r.StartedAt, r.StageMS, r.DispatchMS, r.GateMS, r.LandMS, r.GateBudgetMS, r.GateOverBudget, r.EndedAt, r.GateCount,
		); err != nil {
			return err
		}
	}
	return nil
}

// DrainPassSpend describes one row of `drain_pass_spend`.
type DrainPassSpend struct {
	PassID       string
	RunID        string
	CarriedOver  int
	SettledLoop  string
	UsageTokens  *int64
	UsageCostUSD *float64
}

// SeedDrainPassSpend inserts rows into `drain_pass_spend`.
func SeedDrainPassSpend(exec SQLExecutor, rows ...DrainPassSpend) error {
	for _, r := range rows {
		if _, err := exec.Exec(
			`INSERT INTO drain_pass_spend (pass_id, run_id, carried_over, settled_loop, usage_tokens, usage_cost_usd) VALUES (?, ?, ?, ?, ?, ?)`,
			r.PassID, r.RunID, r.CarriedOver, r.SettledLoop, r.UsageTokens, r.UsageCostUSD,
		); err != nil {
			return err
		}
	}
	return nil
}

// DrainSession describes one row of `drain_sessions`.
type DrainSession struct {
	SessionID       string
	StartedAt       int64
	RefreshedAt     int64
	NextPassAt      int64
	Lanes           *string
	ProcessPriority *string
	StopRequested   *int
	EndedAt         *int64
}

// SeedDrainSessions inserts rows into `drain_sessions`.
func SeedDrainSessions(exec SQLExecutor, rows ...DrainSession) error {
	for _, r := range rows {
		if _, err := exec.Exec(
			`INSERT INTO drain_sessions (session_id, started_at, refreshed_at, next_pass_at, lanes, process_priority, stop_requested, ended_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			r.SessionID, r.StartedAt, r.RefreshedAt, r.NextPassAt, r.Lanes, r.ProcessPriority, r.StopRequested, r.EndedAt,
		); err != nil {
			return err
		}
	}
	return nil
}

// DrainRuntimeConfig describes one row of `drain_runtime_config`.
type DrainRuntimeConfig struct {
	Key       string
	ValueJSON string
	Source    string
	UpdatedAt string
	UpdatedBy string
}

// SeedDrainRuntimeConfig inserts rows into `drain_runtime_config`.
func SeedDrainRuntimeConfig(exec SQLExecutor, rows ...DrainRuntimeConfig) error {
	for _, r := range rows {
		if _, err := exec.Exec(
			`INSERT INTO drain_runtime_config (key, value_json, source, updated_at, updated_by) VALUES (?, ?, ?, ?, ?)`,
			r.Key, r.ValueJSON, r.Source, r.UpdatedAt, r.UpdatedBy,
		); err != nil {
			return err
		}
	}
	return nil
}

// GateSpan describes one row of `gate_spans`.
type GateSpan struct {
	SpanID         string
	TraceID        string
	ParentSpanID   string
	VerdictID      string
	RunID          string
	TickID         string
	CheckID        string
	Kind           string
	Label          string
	Status         string
	StartUnixNano  int64
	EndUnixNano    int64
	WaitedMSJSON   string
	AttributesJSON string
}

// SeedGateSpans inserts rows into `gate_spans`.
func SeedGateSpans(exec SQLExecutor, rows ...GateSpan) error {
	for _, r := range rows {
		if r.WaitedMSJSON == "" {
			r.WaitedMSJSON = "{}"
		}
		if r.AttributesJSON == "" {
			r.AttributesJSON = "{}"
		}
		if _, err := exec.Exec(
			`INSERT INTO gate_spans (span_id, trace_id, parent_span_id, verdict_id, run_id, tick_id, check_id, kind, label, status, start_unix_nano, end_unix_nano, waited_ms_json, attributes_json)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			r.SpanID, r.TraceID, r.ParentSpanID, r.VerdictID, r.RunID, r.TickID, r.CheckID, r.Kind, r.Label, r.Status,
			r.StartUnixNano, r.EndUnixNano, r.WaitedMSJSON, r.AttributesJSON,
		); err != nil {
			return err
		}
	}
	return nil
}

// NodeRun describes one row of `node_runs`.
type NodeRun struct {
	ItemID   string
	Attempt  int
	NodeID   string
	RunID    string
	Outcome  string
	Seat     *string
	Model    *string
	QuickWay int
}

// SeedNodeRuns inserts rows into `node_runs`.
func SeedNodeRuns(exec SQLExecutor, rows ...NodeRun) error {
	for _, r := range rows {
		if _, err := exec.Exec(
			`INSERT INTO node_runs (item_id, attempt, node_id, run_id, outcome, seat, model, quick_way) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			r.ItemID, r.Attempt, r.NodeID, r.RunID, r.Outcome, r.Seat, r.Model, r.QuickWay,
		); err != nil {
			return err
		}
	}
	return nil
}

// NodeArtifact describes one row of `node_artifacts`.
type NodeArtifact struct {
	ItemID   string
	Attempt  int
	NodeID   string
	RunID    string
	Name     string
	Type     string
	SHA256   string
	Location string
}

// SeedNodeArtifacts inserts rows into `node_artifacts`.
func SeedNodeArtifacts(exec SQLExecutor, rows ...NodeArtifact) error {
	for _, r := range rows {
		if _, err := exec.Exec(
			`INSERT INTO node_artifacts (item_id, attempt, node_id, run_id, name, type, sha256, location) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			r.ItemID, r.Attempt, r.NodeID, r.RunID, r.Name, r.Type, r.SHA256, r.Location,
		); err != nil {
			return err
		}
	}
	return nil
}

// NodeReused describes one row of `node_reused`.
type NodeReused struct {
	ItemID        string
	Attempt       int
	NodeID        string
	SourceAttempt int
}

// SeedNodeReused inserts rows into `node_reused`.
func SeedNodeReused(exec SQLExecutor, rows ...NodeReused) error {
	for _, r := range rows {
		if _, err := exec.Exec(
			`INSERT INTO node_reused (item_id, attempt, node_id, source_attempt) VALUES (?, ?, ?, ?)`,
			r.ItemID, r.Attempt, r.NodeID, r.SourceAttempt,
		); err != nil {
			return err
		}
	}
	return nil
}

// GraphRevision describes one row of `graph_revisions`.
type GraphRevision struct {
	RevisionID    int64
	ItemID        string
	Attempt       int
	ProposingRun  string
	ProposingNode string
	Target        string
	Workflow      string
	Rule          string
	Detail        string
	BeforeGraph   string
	AfterGraph    string
	BeforeNodes   int
	AfterNodes    int
	RecordedAt    int64
}

// SeedGraphRevisions inserts rows into `graph_revisions`.
func SeedGraphRevisions(exec SQLExecutor, rows ...GraphRevision) error {
	for _, r := range rows {
		if r.BeforeGraph == "" {
			r.BeforeGraph = "{}"
		}
		if r.AfterGraph == "" {
			r.AfterGraph = "{}"
		}
		if _, err := exec.Exec(
			`INSERT INTO graph_revisions (revision_id, item_id, attempt, proposing_run, proposing_node, target, workflow, rule, detail, before_graph, after_graph, before_nodes, after_nodes, recorded_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			r.RevisionID, r.ItemID, r.Attempt, r.ProposingRun, r.ProposingNode, r.Target, r.Workflow, r.Rule, r.Detail, r.BeforeGraph, r.AfterGraph, r.BeforeNodes, r.AfterNodes, r.RecordedAt,
		); err != nil {
			return err
		}
	}
	return nil
}

// WorkflowSelection describes one row of `workflow_selections`.
type WorkflowSelection struct {
	ItemID       string
	Workflow     string
	Source       string
	Graph        string
	JudgeGraph   string
	JudgeAttempt int
}

// SeedWorkflowSelections inserts rows into `workflow_selections`.
func SeedWorkflowSelections(exec SQLExecutor, rows ...WorkflowSelection) error {
	for _, r := range rows {
		if _, err := exec.Exec(
			`INSERT INTO workflow_selections (item_id, workflow, source, graph, judge_graph, judge_attempt) VALUES (?, ?, ?, ?, ?, ?)`,
			r.ItemID, r.Workflow, r.Source, r.Graph, r.JudgeGraph, r.JudgeAttempt,
		); err != nil {
			return err
		}
	}
	return nil
}

// Retry describes one row of `retries`.
type Retry struct {
	RetryID         string
	ItemID          string
	SupersedesRunID string
	RequestedBy     string
	Reason          string
	RequestedAt     int64
}

// SeedRetries inserts rows into `retries`.
func SeedRetries(exec SQLExecutor, rows ...Retry) error {
	for _, r := range rows {
		if _, err := exec.Exec(
			`INSERT INTO retries (retry_id, item_id, supersedes_run_id, requested_by, reason, requested_at) VALUES (?, ?, ?, ?, ?, ?)`,
			r.RetryID, r.ItemID, r.SupersedesRunID, r.RequestedBy, r.Reason, r.RequestedAt,
		); err != nil {
			return err
		}
	}
	return nil
}

// ReadyStepHold describes one row of `ready_step_holds`.
type ReadyStepHold struct {
	ItemID             string
	RunID              string
	Node               string
	Seat               string
	Reason             string
	DeferredBy         string
	ContendedPathsJSON string
	FirstHeldAt        int64
	LastPassID         string
}

// SeedReadyStepHolds inserts rows into `ready_step_holds`.
func SeedReadyStepHolds(exec SQLExecutor, rows ...ReadyStepHold) error {
	for _, r := range rows {
		if r.ContendedPathsJSON == "" {
			r.ContendedPathsJSON = "[]"
		}
		if _, err := exec.Exec(
			`INSERT INTO ready_step_holds (item_id, run_id, node, seat, reason, deferred_by, contended_paths_json, first_held_at, last_pass_id)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			r.ItemID, r.RunID, r.Node, r.Seat, r.Reason, r.DeferredBy, r.ContendedPathsJSON, r.FirstHeldAt, r.LastPassID,
		); err != nil {
			return err
		}
	}
	return nil
}

// BackendWindow describes one row of `backend_windows`.
type BackendWindow struct {
	Backend  string
	Kind     string
	Fraction float64
	Status   string
	RunID    string
	ResetAt  int64
}

// SeedBackendWindows inserts rows into `backend_windows`.
func SeedBackendWindows(exec SQLExecutor, rows ...BackendWindow) error {
	for _, r := range rows {
		if r.Status == "" {
			r.Status = "ok"
		}
		if _, err := exec.Exec(
			`INSERT INTO backend_windows (backend, kind, fraction, status, reset_at, run_id) VALUES (?, ?, ?, ?, ?, ?)`,
			r.Backend, r.Kind, r.Fraction, r.Status, r.ResetAt, r.RunID,
		); err != nil {
			return err
		}
	}
	return nil
}

// BackendOutcome describes one row of `backend_outcomes`.
type BackendOutcome struct {
	TerminalSeq int64
	Class       string
	Closes      int
}

// SeedBackendOutcomes inserts rows into `backend_outcomes`.
func SeedBackendOutcomes(exec SQLExecutor, rows ...BackendOutcome) error {
	for _, r := range rows {
		if _, err := exec.Exec(
			`INSERT INTO backend_outcomes (terminal_seq, class, closes) VALUES (?, ?, ?)`,
			r.TerminalSeq, r.Class, r.Closes,
		); err != nil {
			return err
		}
	}
	return nil
}

// BackendQuota describes one row of `backend_quota`.
type BackendQuota struct {
	Backend    string
	Command    string
	ObservedAt int64
	Reserve    float64
	Windows    string
	Error      string
}

// SeedBackendQuota inserts rows into `backend_quota`.
func SeedBackendQuota(exec SQLExecutor, rows ...BackendQuota) error {
	for _, r := range rows {
		if r.Windows == "" {
			r.Windows = "[]"
		}
		if _, err := exec.Exec(
			`INSERT INTO backend_quota (backend, command, observed_at, reserve, windows, error) VALUES (?, ?, ?, ?, ?, ?)`,
			r.Backend, r.Command, r.ObservedAt, r.Reserve, r.Windows, r.Error,
		); err != nil {
			return err
		}
	}
	return nil
}
