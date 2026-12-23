-- Seed schema and example row produced by tillr-run/run.
CREATE TABLE lanes (
  lane_id         TEXT PRIMARY KEY,
  state           TEXT NOT NULL,
  retention_state TEXT NOT NULL DEFAULT 'free',
  lease_epoch     INTEGER NOT NULL DEFAULT 0,
  run_id          TEXT,
  leased_until    INTEGER,
  lifecycle       TEXT NOT NULL DEFAULT 'active' CHECK (lifecycle IN ('active', 'draining', 'retired'))
);
CREATE TABLE runs (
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
INSERT INTO runs (run_id, item_id, lane_id, backend, state, exit_code, started_at, finished_at, artifact_refs) VALUES ('run-seed-01', NULL, 'lane-1', 'pi', 'exited', 0, 1794787200000, 1794787260000, '[]');
