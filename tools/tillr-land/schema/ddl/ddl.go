// Package ddl holds land's SQLite DDL text as constants. It imports nothing and
// registers nothing, so a package that needs a DDL string (to run it in a test
// fixture) links no schema, state-machine, or event registration.
package ddl

// LandDDL is land's tables: landings, landing_claims, candidate_records, and the
// legacy read-only candidates and landing_attempts tables.
const LandDDL = `
CREATE TABLE IF NOT EXISTS landings (
  landing_id          TEXT PRIMARY KEY,
  item_id             TEXT NOT NULL,
  run_id              TEXT NOT NULL,
  verdict_id          TEXT NOT NULL,
  result              TEXT NOT NULL,
  reason              TEXT NOT NULL DEFAULT '',
  base_sha            TEXT NOT NULL,
  head_sha            TEXT NOT NULL,
  trunk_before        TEXT NOT NULL,
  trunk_after         TEXT NOT NULL,
  gated_tree          TEXT NOT NULL DEFAULT '',
  landed_tree         TEXT NOT NULL DEFAULT '',
  conflict_paths      TEXT NOT NULL DEFAULT '[]',
  gate_skipped_reason TEXT NOT NULL DEFAULT '',
  event_seq           INTEGER NOT NULL DEFAULT 0,
  kind                TEXT NOT NULL DEFAULT 'final'
);

CREATE INDEX IF NOT EXISTS landings_item_run ON landings (item_id, run_id);
CREATE INDEX IF NOT EXISTS landings_trunk_after_result ON landings (trunk_after, result, item_id);

-- A landing that began publishing and has not recorded its receipt: written by the
-- publication's first short write, deleted by the write that records the receipt. While a
-- row names an item, the item cannot be closed or resolved elsewhere (tillr-item reads it).
CREATE TABLE IF NOT EXISTS landing_claims (
  run_id       TEXT PRIMARY KEY,
  item_id      TEXT NOT NULL,
  base_ref     TEXT NOT NULL,
  head_sha     TEXT NOT NULL,
  commit_sha   TEXT NOT NULL,
  trunk_before TEXT NOT NULL,
  claimed_at   INTEGER NOT NULL,
  kind         TEXT NOT NULL DEFAULT 'final',
  state        TEXT NOT NULL DEFAULT 'prepared',
  generation   INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS landing_claims_item ON landing_claims (item_id);
CREATE INDEX IF NOT EXISTS landings_trunk ON landings (trunk_before, trunk_after);
CREATE INDEX IF NOT EXISTS landing_claims_active_item ON landing_claims (item_id, run_id) WHERE state IN ('prepared', 'publishing');

-- Revision-bound Candidate machine rows keyed by (item_id, base_sha, tree_sha, kind).
-- Retired candidates and landing_attempts below remain read-only history (D4).
CREATE TABLE IF NOT EXISTS candidate_records (
  candidate_id      TEXT PRIMARY KEY,
  item_id           TEXT NOT NULL,
  run_id            TEXT NOT NULL DEFAULT '',
  base_sha          TEXT NOT NULL,
  head_sha          TEXT NOT NULL DEFAULT '',
  tree_sha          TEXT NOT NULL,
  kind              TEXT NOT NULL DEFAULT 'final' CHECK (kind IN ('final', 'early')),
  state             TEXT NOT NULL,
  generation        INTEGER NOT NULL DEFAULT 1,
  gate_verdict_id   TEXT NOT NULL DEFAULT '',
  verify_verdict_id TEXT NOT NULL DEFAULT '',
  reason            TEXT NOT NULL DEFAULT '',
  created_at        INTEGER NOT NULL DEFAULT 0,
  updated_at        INTEGER NOT NULL DEFAULT 0,
  UNIQUE (item_id, base_sha, tree_sha, kind)
);

CREATE INDEX IF NOT EXISTS candidate_records_item_kind ON candidate_records (item_id, kind, state);

-- Legacy: the retired candidate queue. Read-only; nothing writes it.
CREATE TABLE IF NOT EXISTS candidates (
  candidate_id TEXT PRIMARY KEY,
  item_id      TEXT NOT NULL,
  base_ref     TEXT NOT NULL,
  base_sha     TEXT NOT NULL,
  head_sha     TEXT NOT NULL,
  tree_sha     TEXT NOT NULL,
  state        TEXT NOT NULL,
  enqueued_at  INTEGER NOT NULL,
  event_seq    INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS candidates_item ON candidates (item_id);

-- Legacy: the retired landing attempt ledger, which serveread.go and the drain still
-- read. Read-only; nothing writes it.
CREATE TABLE IF NOT EXISTS landing_attempts (
  attempt_id   TEXT PRIMARY KEY,
  candidate_id TEXT NOT NULL,
  verdict_id   TEXT NOT NULL,
  result       TEXT NOT NULL,
  reason       TEXT NOT NULL DEFAULT '',
  trunk_before TEXT NOT NULL,
  trunk_after  TEXT NOT NULL,
  gated_tree   TEXT NOT NULL DEFAULT '',
  landed_tree  TEXT NOT NULL DEFAULT '',
  carried      INTEGER NOT NULL DEFAULT 0,
  event_seq    INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS landing_attempts_candidate ON landing_attempts (candidate_id);
`
