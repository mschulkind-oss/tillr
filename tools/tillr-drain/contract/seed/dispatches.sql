-- Seed schema and example row produced by tillr-drain.
CREATE TABLE dispatches (
  decision_id   TEXT PRIMARY KEY,
  item_id       TEXT NOT NULL,
  lane_id       TEXT,
  run_id        TEXT,
  action        TEXT NOT NULL,
  reason        TEXT NOT NULL,
  dispatched_at INTEGER NOT NULL,
  deferred_by   TEXT,
  seat          TEXT,
  pass_id       TEXT,
  backend       TEXT
);
INSERT INTO dispatches (decision_id, item_id, lane_id, run_id, action, reason, dispatched_at) VALUES ('dec-seed-01', 'item-seed-01', 'lane-1', 'run-seed-01', 'dispatch', 'ready', 1763251200000);
