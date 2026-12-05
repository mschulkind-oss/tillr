// Package schema registers run's SQLite tables and columns. It is a leaf package that
// imports only the store substrate, so a process that needs run's schema (tillr-store
// init) links it without linking the runner.
package schema

import "github.com/mschulkind-oss/tillr/store"

// Utility is the owner name run's registrations carry.
const Utility = "run"

// RunDDL is run's tables: design §5.1's logical ownership, lanes and runs.
//
// runs.lane_id and read_only_runs.lane_id carry no foreign key to lanes(lane_id): an
// ended item's idle lane row is deleted when its worktree is collected, while its run
// history remains in runs and read_only_runs.
//
// lanes.leased_until is the lease's expiry on the store host's clock (§5.6), written at
// claim and cleared by the release; NULL means the lane holds no lease. The lane row is
// the lease as well as the lane: there is one claim on a lane at a time, and a second
// row for the same lane would be a second claim.
//
// runs.item_id is the item the run was dispatched for, materialized from the record
// (§5.6, D-UT19). It is nullable because a run can be dispatched for no item at all:
// NULL says that, where an id the record could not name would be a value the store
// invented.
//
// backend is NOT NULL because the record refuses a run without one, so the row can only
// ever be written from a record that carries it.
//
// runs.route is the model id that backend's adapter was handed, copied from the request's
// argv (see Record.Route). It is nullable for the same reason item_id is: a request whose
// argv names no model — a fixture run, a request written by hand — has no route to name,
// and NULL says so where an empty string would look like a route the record failed to
// fill.
const RunDDL = `
CREATE TABLE IF NOT EXISTS lanes (
  lane_id         TEXT PRIMARY KEY,
  state           TEXT NOT NULL,
  retention_state TEXT NOT NULL DEFAULT 'free',
  lease_epoch     INTEGER NOT NULL DEFAULT 0,
  run_id          TEXT,
  leased_until    INTEGER
);

CREATE TABLE IF NOT EXISTS read_only_runs (
 run_id TEXT PRIMARY KEY,
 group_id TEXT NOT NULL,
 item_id TEXT NOT NULL,
 lane_id TEXT NOT NULL,
 settled INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS read_only_group_members ON read_only_runs(group_id,settled);
CREATE INDEX IF NOT EXISTS read_only_active_lanes ON read_only_runs(lane_id,run_id) WHERE settled=0;

-- Drain writes quota pauses; the executor removes them atomically with resume.
-- requested distinguishes a peer still stopping from a terminal run waiting to resume.
CREATE TABLE IF NOT EXISTS quota_pauses (
 run_id TEXT PRIMARY KEY,
 item_id TEXT NOT NULL,
 lane_id TEXT NOT NULL,
 backend TEXT NOT NULL,
 state TEXT NOT NULL CHECK (state IN ('requested','waiting')),
 paused_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS runs (
  run_id        TEXT PRIMARY KEY,
  item_id       TEXT,
  lane_id       TEXT NOT NULL,
  backend       TEXT NOT NULL,
  route         TEXT,
  harness       TEXT,
  seat          TEXT,
  workflow      TEXT,
  node          TEXT,
  state         TEXT NOT NULL,
  machine_state TEXT NOT NULL DEFAULT 'staged',
  generation    INTEGER NOT NULL DEFAULT 0,
  lease_epoch   INTEGER NOT NULL DEFAULT 0,
  exit_code     INTEGER,
  end_cause     TEXT,
  started_at    INTEGER NOT NULL,
  finished_at   INTEGER NOT NULL,
  artifact_refs TEXT NOT NULL DEFAULT '[]',
  event_seq     INTEGER NOT NULL DEFAULT 0,
  extension_set TEXT,
  child_runs    INTEGER,
  child_tokens  INTEGER,
  child_cost_usd REAL,
  parent_read_calls INTEGER,
  parent_search_bash_calls INTEGER,
  scout_fallback INTEGER,
  runner_pid    INTEGER,
  runner_start  TEXT
);

CREATE INDEX IF NOT EXISTS runs_started_at ON runs (started_at);
CREATE INDEX IF NOT EXISTS runs_lane_started ON runs (lane_id, started_at);
`

// init registers run's DDL and columns at package load because the store composes its
// migration list from what was registered.
func init() {
	if err := store.RegisterDDL("run", RunDDL); err != nil {
		panic(err)
	}
	// item_id was added to a table that already shipped, so declaring it in RunDDL is
	// not enough: CREATE TABLE IF NOT EXISTS leaves an existing runs table's shape
	// alone, and the first write naming the column fails on such a store. The
	// declaration is the one RunDDL writes, so a migrated store and a fresh one have
	// the same shape.
	if err := store.RegisterColumn(Utility, "runs", "item_id", "TEXT"); err != nil {
		panic(err)
	}
	// route joined the table after it shipped too, for the same reason item_id did: the
	// declaration above is what a fresh store gets, and this is what a store written
	// before route existed gets on its next write-open.
	if err := store.RegisterColumn(Utility, "runs", "route", "TEXT"); err != nil {
		panic(err)
	}
	// The run's spend joined the table after it shipped, for the same reason item_id did.
	// Both columns are nullable and stay nullable: a run whose backend reports no cost has
	// no number to write, and a 0 there would be a measurement nobody made.
	if err := store.RegisterColumn(Utility, "runs", "usage_tokens", "INTEGER"); err != nil {
		panic(err)
	}
	if err := store.RegisterColumn(Utility, "runs", "usage_cost_usd", "REAL"); err != nil {
		panic(err)
	}
	// Legacy rows stay NULL: their termination cannot be inferred from state.
	if err := store.RegisterColumn(Utility, "runs", "end_cause", "TEXT"); err != nil {
		panic(err)
	}
	// harness records which binary built or installed served the run (for pi: rebuilt
	// path and series key, or installed path and version). Nullable for other backends
	// and legacy rows.
	if err := store.RegisterColumn(Utility, "runs", "harness", "TEXT"); err != nil {
		panic(err)
	}
	// seat, workflow, and node record which seat, workflow, and node ran the run.
	// Nullable for runs dispatched without them and legacy rows.
	if err := store.RegisterColumn(Utility, "runs", "seat", "TEXT"); err != nil {
		panic(err)
	}
	if err := store.RegisterColumn(Utility, "runs", "workflow", "TEXT"); err != nil {
		panic(err)
	}
	if err := store.RegisterColumn(Utility, "runs", "node", "TEXT"); err != nil {
		panic(err)
	}
	if err := store.RegisterColumn(Utility, "runs", "extension_set", "TEXT"); err != nil {
		panic(err)
	}
	// The child rollup joined the table after it shipped. usage_tokens and usage_cost_usd
	// are the run's total (parent plus known child); these are the children's share and
	// the parent's own read and non-check shell call counts. All are nullable: NULL is
	// "not reported", 0 is a measurement.
	for _, col := range []struct{ table, name, decl string }{
		{"lanes", "retention_state", "TEXT NOT NULL DEFAULT 'free'"},
		{"lanes", "lease_epoch", "INTEGER NOT NULL DEFAULT 0"},
		{"runs", "machine_state", "TEXT NOT NULL DEFAULT 'staged'"},
		{"runs", "generation", "INTEGER NOT NULL DEFAULT 0"},
		{"runs", "lease_epoch", "INTEGER NOT NULL DEFAULT 0"},
		{"runs", "child_runs", "INTEGER"}, {"runs", "child_tokens", "INTEGER"}, {"runs", "child_cost_usd", "REAL"},
		{"runs", "parent_read_calls", "INTEGER"}, {"runs", "parent_search_bash_calls", "INTEGER"},
		{"runs", "scout_fallback", "INTEGER"},
		{"runs", "runner_pid", "INTEGER"}, {"runs", "runner_start", "TEXT"},
	} {
		if err := store.RegisterColumn(Utility, col.table, col.name, col.decl); err != nil {
			panic(err)
		}
	}
}
