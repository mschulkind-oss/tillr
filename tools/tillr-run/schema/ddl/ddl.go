// Package ddl holds run's SQLite DDL text as constants. It imports nothing and
// registers nothing, so a package that needs a DDL string (to run it in a test
// fixture) links no schema or state-machine registration.
package ddl

// RunDDL is run's tables: lanes, read_only_runs, quota_pauses, and runs.
const RunDDL = `
CREATE TABLE IF NOT EXISTS lanes (
  lane_id         TEXT PRIMARY KEY,
  state           TEXT NOT NULL,
  retention_state TEXT NOT NULL DEFAULT 'free',
  lease_epoch     INTEGER NOT NULL DEFAULT 0,
  run_id          TEXT,
  leased_until    INTEGER,
  lifecycle       TEXT NOT NULL DEFAULT 'active' CHECK (lifecycle IN ('active', 'draining', 'retired'))
);
CREATE INDEX IF NOT EXISTS lanes_run ON lanes(run_id, lane_id);

CREATE TABLE IF NOT EXISTS read_only_runs (
 run_id TEXT PRIMARY KEY,
 group_id TEXT NOT NULL,
 item_id TEXT NOT NULL,
 lane_id TEXT NOT NULL,
 settled INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS read_only_group_members ON read_only_runs(group_id,settled);
CREATE INDEX IF NOT EXISTS read_only_active_lanes ON read_only_runs(lane_id,run_id) WHERE settled=0;
CREATE INDEX IF NOT EXISTS read_only_active_items ON read_only_runs(item_id,run_id,group_id,lane_id) WHERE settled=0;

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
  usage_tokens  INTEGER,
  usage_cost_usd REAL,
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
CREATE INDEX IF NOT EXISTS runs_finished_at ON runs (finished_at, started_at);
`
