package wire

// ItemsDDL is the tables the shipped rules' projections read: items,
// item_criteria and workflow_selections. A real store gets them from the item
// and drain utilities; a fixture store in a rule test has no item
// utility linked, so tests register this copy.
const ItemsDDL = `
CREATE TABLE IF NOT EXISTS items (
  item_id    TEXT PRIMARY KEY,
  title      TEXT NOT NULL,
  body_ref   TEXT,
  task       TEXT NOT NULL DEFAULT '',
  state      TEXT NOT NULL,
  design_doc TEXT,
  updated_at INTEGER NOT NULL,
  event_seq  INTEGER NOT NULL DEFAULT 0,
  allowed_paths TEXT NOT NULL DEFAULT '',
  rank       TEXT NOT NULL DEFAULT '',
  seat       TEXT NOT NULL DEFAULT '',
  prose      TEXT NOT NULL DEFAULT '',
  workflow   TEXT NOT NULL DEFAULT '',
  workflow_args TEXT NOT NULL DEFAULT '',
  judge_mode TEXT NOT NULL DEFAULT '',
  express INTEGER NOT NULL DEFAULT 0,
  waiting_on TEXT NOT NULL DEFAULT '',
  underlying_state TEXT NOT NULL DEFAULT '',
  close_reason TEXT NOT NULL DEFAULT '',
  closed_at TEXT NOT NULL DEFAULT '',
  closed_by TEXT NOT NULL DEFAULT '',
  closed_from TEXT NOT NULL DEFAULT '',
  lifecycle_reason TEXT NOT NULL DEFAULT '',
  lifecycle_by TEXT NOT NULL DEFAULT '',
  resolves_via TEXT NOT NULL DEFAULT '',
  finding TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS items_state ON items (state, item_id);

CREATE TABLE IF NOT EXISTS item_criteria (
  item_id      TEXT NOT NULL REFERENCES items(item_id),
  criterion_id TEXT NOT NULL,
  text         TEXT NOT NULL,
  state        TEXT NOT NULL,
  claim_class  TEXT NOT NULL DEFAULT 'verification-only',
  PRIMARY KEY (item_id, criterion_id)
);

CREATE TABLE IF NOT EXISTS workflow_selections (
  item_id TEXT PRIMARY KEY,
  workflow TEXT NOT NULL,
  source TEXT NOT NULL,
  graph TEXT NOT NULL,
  judge_graph TEXT NOT NULL DEFAULT '',
  judge_attempt INTEGER NOT NULL DEFAULT 0
);
`
