// Package schema registers drain's SQLite tables and columns. It is a leaf package that
// imports only the store substrate (and the standard library), so a process that needs
// drain's schema (tillr-store init) links it without linking the drain loop, and an edit
// to the loop does not change which tests that process's packages select.
//
// The drain packages that own a table keep their exported DDL names as aliases of the
// constants here.
package schema

import (
	_ "github.com/mschulkind-oss/tillr-drain/internal/pendingprojection"
	_ "github.com/mschulkind-oss/tillr-drain/projections"
	"github.com/mschulkind-oss/tillr-drain/schema/ddl"
	"github.com/mschulkind-oss/tillr/statemachine"
	"github.com/mschulkind-oss/tillr/store"
)

// init registers drain's DDL and columns at package load because the store composes its
// migration list from what was registered.
func init() {
	if err := store.RegisterDDL("drain", ddl.DispatchDDL+ddl.GraphRevisionDDL+ddl.PassDDL+ddl.PassSpendDDL+ddl.LegacyPassMigrationDDL+ddl.SessionDDL+ddl.RetryDDL+ddl.GateSpanDDL+ddl.RollingDDL+ddl.TrunkHistoryDDL+ddl.RewritesDDL+ddl.GenerationDDL+ddl.BackendWindowDDL+ddl.QuotaDDL+ddl.BackendOutcomesDDL+ddl.ReadyStepHoldsDDL+ddl.DiagnosisDDL+ddl.BaseReplayMemoDDL+ddl.LaneDirsDDL); err != nil {
		panic(err)
	}
	if err := store.RegisterDDL("whale-duties", ddl.DutyDDL); err != nil {
		panic(err)
	}
	if err := store.RegisterDDL("drain-recovery-episodes", ddl.RecoveryEpisodeDDL); err != nil {
		panic(err)
	}
	if err := store.RegisterDDL("drain-pilot-recovery", ddl.PilotRecoveryDDL); err != nil {
		panic(err)
	}
	if err := store.RegisterDDL("drain-owner-notifications", ddl.OwnerNotificationDDL); err != nil {
		panic(err)
	}
	for name, decl := range map[string]string{"judge_graph": "TEXT NOT NULL DEFAULT ''", "judge_attempt": "INTEGER NOT NULL DEFAULT 0"} {
		if err := store.RegisterColumn("drain", "workflow_selections", name, decl); err != nil {
			panic(err)
		}
	}
	for _, name := range []string{"seat", "model"} {
		if err := store.RegisterColumn("drain", "node_runs", name, "TEXT"); err != nil {
			panic(err)
		}
	}
	if err := store.RegisterColumn("drain", "node_runs", "quick_way", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		panic(err)
	}
	for name, definition := range map[string]string{"loop_owner": "TEXT", "stop_requested": "INTEGER", "lanes": "TEXT", "process_priority": "TEXT"} {
		if err := store.RegisterColumn("drain", "drain_sessions", name, definition); err != nil {
			panic(err)
		}
	}
	for name, definition := range map[string]string{
		"claim_ms":          "INTEGER",
		"ended_at":          "INTEGER",
		"decision_counts":   "TEXT",
		"applied_count":     "INTEGER",
		"gate_count":        "INTEGER",
		"gate_max_ms":       "INTEGER NOT NULL DEFAULT 0",
		"runner_gate_count": "INTEGER NOT NULL DEFAULT 0",
		"runner_gate_ms":    "INTEGER NOT NULL DEFAULT 0",
		"runner_land_ms":    "INTEGER NOT NULL DEFAULT 0",
		"index_sha":         "TEXT",
		"index_age_ms":      "INTEGER",
		"index_refreshing":  "INTEGER NOT NULL DEFAULT 0",
	} {
		for _, table := range []string{"drain_ticks", "drain_passes"} {
			if err := store.RegisterColumn("drain", table, name, definition); err != nil {
				panic(err)
			}
		}
	}
	if err := store.RegisterColumn("drain", "dispatches", "pass_id", "TEXT"); err != nil {
		panic(err)
	}
	if err := store.RegisterColumn("drain", "dispatches", "deferred_by", "TEXT"); err != nil {
		panic(err)
	}
	if err := store.RegisterColumn("drain", "dispatches", "backend", "TEXT"); err != nil {
		panic(err)
	}
	if err := store.RegisterColumn("drain", "dispatches", "seat", "TEXT"); err != nil {
		panic(err)
	}

	if err := store.RegisterDDL("drain-comments", `CREATE TABLE IF NOT EXISTS last_designers (
 document TEXT PRIMARY KEY, record TEXT NOT NULL
 );
 CREATE TABLE IF NOT EXISTS comment_runs (
 run_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, session_id TEXT NOT NULL,
 reason TEXT NOT NULL, outcome TEXT NOT NULL DEFAULT '', delivered INTEGER NOT NULL DEFAULT 0
 );
 CREATE TABLE IF NOT EXISTS comment_deliveries (
 run_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, document TEXT NOT NULL,
 blob_id TEXT NOT NULL, body TEXT NOT NULL, written INTEGER NOT NULL DEFAULT 0
 );
 CREATE TABLE IF NOT EXISTS comment_arrivals (
 item_id TEXT NOT NULL, comment_id TEXT NOT NULL, session_id TEXT NOT NULL,
 reason TEXT NOT NULL, cache_lifetime_seconds INTEGER, seconds_since_request REAL,
 PRIMARY KEY(item_id,comment_id)
 );
 CREATE TABLE IF NOT EXISTS comment_reply_states (
 run_id TEXT NOT NULL, comment_id TEXT NOT NULL, state TEXT NOT NULL,
 PRIMARY KEY(run_id,comment_id)
 );
 CREATE TABLE IF NOT EXISTS comment_confirmation (
 id INTEGER PRIMARY KEY CHECK(id=1), configured INTEGER NOT NULL
 );
 CREATE TABLE IF NOT EXISTS comment_needs_help (
 help_item_id TEXT PRIMARY KEY,
 design_item_id TEXT NOT NULL,
 document TEXT NOT NULL,
 question_id TEXT NOT NULL,
 kind TEXT NOT NULL,
 title TEXT NOT NULL,
 prompt TEXT NOT NULL,
 finding TEXT NOT NULL DEFAULT '',
 status TEXT NOT NULL DEFAULT 'open',
 created_run_id TEXT NOT NULL DEFAULT ''
 );`); err != nil {
		panic(err)
	}
	for _, col := range []string{"mover", "mover_target", "needs_help_item"} {
		if err := store.RegisterColumn("drain-comments", "comment_runs", col, "TEXT NOT NULL DEFAULT ''"); err != nil {
			panic(err)
		}
	}

	// The canonical reply receipt: source, landed commit, delivery time, touched paths (JSON
	// array) and per-comment summaries (JSON array), added to the delivery row.
	for _, col := range []string{"source", "landed_commit", "delivered_at", "touched", "summaries"} {
		if err := store.RegisterColumn("drain-comments", "comment_deliveries", col, "TEXT NOT NULL DEFAULT ''"); err != nil {
			panic(err)
		}
	}

	if err := store.RegisterDDL("drain-worker-returns", `CREATE TABLE IF NOT EXISTS node_reused (
 item_id TEXT NOT NULL, attempt INTEGER NOT NULL, node_id TEXT NOT NULL,
 source_attempt INTEGER NOT NULL, PRIMARY KEY(item_id,attempt,node_id)
 );`); err != nil {
		panic(err)
	}

	if err := store.RegisterDDL("drain-runtime-config", ddl.RuntimeConfigSchema); err != nil {
		panic(err)
	}

	if err := store.RegisterDDL("drain-scale-pause", ddl.ScalePauseDDL); err != nil {
		panic(err)
	}

	if err := store.RegisterDDL("drain-seat-share-epochs", ddl.SeatShareEpochsDDL); err != nil {
		panic(err)
	}

	if err := store.RegisterDDL("drain-origin-reconcile-cursor", ddl.OriginReconcileCursorDDL); err != nil {
		panic(err)
	}

	if err := store.RegisterDDL("drain-event-indexes", `
CREATE INDEX IF NOT EXISTS events_call_offered_run ON events(json_extract(payload, '$.run_id')) WHERE kind = 'call.offered' AND json_valid(payload);
CREATE INDEX IF NOT EXISTS events_drain_started_item ON events(json_extract(payload, '$.decision.item_id')) WHERE kind = 'drain.started' AND json_valid(payload);
CREATE INDEX IF NOT EXISTS events_drain_lane_history ON events(json_extract(payload, '$.decision.lane_id'), object_id)
 WHERE kind IN ('drain.started', 'drain.staged', 'drain.node-advanced', 'drain.graph-changed', 'drain.candidate-assigned') AND json_valid(payload);
CREATE INDEX IF NOT EXISTS events_node_advanced_item ON events(json_extract(payload, '$.decision.item_id')) WHERE kind = 'drain.node-advanced' AND json_valid(payload);
CREATE INDEX IF NOT EXISTS events_graph_changed_item ON events(json_extract(payload, '$.decision.item_id')) WHERE kind = 'drain.graph-changed' AND json_valid(payload);
CREATE INDEX IF NOT EXISTS events_drain_refusal_item ON events(json_extract(payload, '$.item_id')) WHERE kind = 'drain.refusal' AND json_valid(payload);
CREATE INDEX IF NOT EXISTS events_drain_refusal_writer ON events(json_extract(payload, '$.writer_run_id')) WHERE kind = 'drain.refusal' AND json_valid(payload);
CREATE INDEX IF NOT EXISTS events_run_allocate_run ON events(json_extract(payload, '$.run_id')) WHERE kind = 'run.allocate' AND json_valid(payload);
CREATE INDEX IF NOT EXISTS events_run_allocate_item ON events(json_extract(payload, '$.item_id'), seq) WHERE kind = 'run.allocate' AND json_valid(payload);
CREATE INDEX IF NOT EXISTS events_run_finish_item ON events(json_extract(payload, '$.item_id'), seq) WHERE kind = 'run.finish' AND json_valid(payload);
CREATE INDEX IF NOT EXISTS events_land_landing_item ON events(COALESCE(NULLIF(json_extract(payload, '$.item_id'), ''), CASE WHEN object_type = 'item' THEN object_id ELSE '' END), seq DESC)
 WHERE kind = 'land.landing' AND json_valid(payload) AND json_extract(payload, '$.result') = 'landed';
CREATE INDEX IF NOT EXISTS events_judge_request_item ON events(json_extract(payload, '$.item_id')) WHERE kind = 'drain.judge.request' AND json_valid(payload);
CREATE INDEX IF NOT EXISTS events_judge_request_writer ON events(json_extract(payload, '$.writer_run_id')) WHERE kind = 'drain.judge.request' AND json_valid(payload);
CREATE INDEX IF NOT EXISTS events_call_offered_terminal_seq ON events(json_extract(payload, '$.terminal_seq')) WHERE kind = 'call.offered' AND json_valid(payload) AND json_extract(payload, '$.terminal_seq') IS NOT NULL;
CREATE INDEX IF NOT EXISTS events_boundary_dirty ON events(seq) WHERE kind = 'boundary.check' AND json_valid(payload) AND json_extract(payload, '$.clean') = 0;
`); err != nil {
		panic(err)
	}

	if err := store.RegisterDDL("drain-competition", ddl.CompetitionDDL); err != nil {
		panic(err)
	}
	if err := store.RegisterDDL("trunkproof", ddl.TrunkProofsDDL); err != nil {
		panic(err)
	}
	if err := store.RegisterColumn("drain", "backend_windows", "window_gen", "INTEGER NOT NULL DEFAULT 1"); err != nil {
		panic(err)
	}
	if err := store.RegisterColumn("drain", "backend_windows", "closure_state", "TEXT NOT NULL DEFAULT 'closed'"); err != nil {
		panic(err)
	}
	if err := statemachine.RegisterMachine("trunkproof", "trunk_proof", DeclaredTrunkProofMachine()); err != nil {
		panic(err)
	}
	if err := statemachine.RegisterMachine("drain", "backend_closure", DeclaredBackendClosureMachine()); err != nil {
		panic(err)
	}
}
