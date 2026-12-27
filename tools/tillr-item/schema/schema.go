// Package schema registers item's SQLite tables and columns. It is a leaf package that
// imports only the store substrate, so a process that needs item's schema (tillr-store
// init) links it without linking the item contract.
package schema

import "github.com/mschulkind-oss/tillr/store"

// ItemDDL is item's tables: the five design §5.1 gives the utility — items, criteria,
// edges, decisions and mail deliveries — plus the request ledger that makes an
// idempotency key replayable.
//
// The foreign keys are the invariant a future face cannot forget: a criterion or an
// edge cannot name an item that does not exist, whatever the caller checked first.
//
// item_requests is bookkeeping rather than board state: design §5.1 makes
// idempotency_key a write-request field whose replay "returns the original result
// instead of writing twice", and the substrate holds no such ledger, so the utility
// that accepts the key keeps it. It stores the echo the first request produced, which
// is what a replay answers.
const ItemDDL = `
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
  shared_paths TEXT NOT NULL DEFAULT '',
  rank       TEXT NOT NULL DEFAULT '',
  seat       TEXT NOT NULL DEFAULT '',
  prose      TEXT NOT NULL DEFAULT '',
  workflow   TEXT NOT NULL DEFAULT '',
  workflow_args TEXT NOT NULL DEFAULT '',
  judge_mode TEXT NOT NULL DEFAULT '',
  express INTEGER NOT NULL DEFAULT 0,
  exclusive INTEGER NOT NULL DEFAULT 0,
  trunk_repair INTEGER NOT NULL DEFAULT 0,
  waiting_on TEXT NOT NULL DEFAULT '',
  underlying_state TEXT NOT NULL DEFAULT '',
  close_reason TEXT NOT NULL DEFAULT '',
  closed_at TEXT NOT NULL DEFAULT '',
  closed_by TEXT NOT NULL DEFAULT '',
  closed_from TEXT NOT NULL DEFAULT '',
  lifecycle_reason TEXT NOT NULL DEFAULT '',
  lifecycle_by TEXT NOT NULL DEFAULT '',
  resolves_via TEXT NOT NULL DEFAULT '',
  finding TEXT NOT NULL DEFAULT '',
  intake_source TEXT NOT NULL DEFAULT '',
  kind TEXT NOT NULL DEFAULT '',
  roadmap_file TEXT NOT NULL DEFAULT '',
  rank_before TEXT NOT NULL DEFAULT '',
  roadmap_milestone TEXT NOT NULL DEFAULT '',
  category TEXT NOT NULL DEFAULT '',
  due_at INTEGER,
  recur_interval_ms INTEGER,
  timeout_ms INTEGER NOT NULL DEFAULT 0,
  generation INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS items_state ON items (state, item_id);

-- Sync warnings are document observations, not item state. Sync replaces this
-- set atomically and keeps first_seen for a document until its warning clears.
CREATE TABLE IF NOT EXISTS design_without_item (
  document TEXT PRIMARY KEY,
  roadmap TEXT NOT NULL,
  roadmap_line INTEGER NOT NULL,
  first_seen INTEGER NOT NULL
);

-- Roadmap links are sync observations: each row is a directed Markdown link from a
-- synced parent roadmap to a synced child roadmap. Sync replaces the set as a whole.
CREATE TABLE IF NOT EXISTS roadmap_links (
  parent_roadmap TEXT NOT NULL,
  child_roadmap  TEXT NOT NULL,
  PRIMARY KEY (parent_roadmap, child_roadmap)
);

CREATE TABLE IF NOT EXISTS item_criteria (
  item_id      TEXT NOT NULL REFERENCES items(item_id),
  criterion_id TEXT NOT NULL,
  text         TEXT NOT NULL,
  state        TEXT NOT NULL,
  claim_class  TEXT NOT NULL DEFAULT 'verification-only',
  live_check   TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (item_id, criterion_id)
);

CREATE TABLE IF NOT EXISTS item_criterion_supersessions (
  item_id      TEXT NOT NULL REFERENCES items(item_id),
  criterion_id TEXT NOT NULL,
  seq          INTEGER NOT NULL,
  prior_text   TEXT NOT NULL,
  prior_hash   TEXT NOT NULL,
  new_text     TEXT NOT NULL,
  new_hash     TEXT NOT NULL,
  reason       TEXT NOT NULL,
  "by"         TEXT NOT NULL,
  at           TEXT NOT NULL,
  PRIMARY KEY (item_id, criterion_id, seq)
);

CREATE TABLE IF NOT EXISTS item_edges (
  item_id    TEXT NOT NULL REFERENCES items(item_id),
  blocked_by TEXT NOT NULL REFERENCES items(item_id),
  kind       TEXT NOT NULL DEFAULT 'blocked_by',
  PRIMARY KEY (item_id, blocked_by, kind)
);

CREATE INDEX IF NOT EXISTS item_edges_blocked_by ON item_edges (blocked_by);

CREATE TABLE IF NOT EXISTS item_requests (
  idempotency_key TEXT PRIMARY KEY,
  record          TEXT NOT NULL
);

-- decisions and mail_deliveries are design §5.1's logical ownership: decisions attach
-- to items and mail is how their records are delivered, so both fold into item rather
-- than becoming a utility of their own. The CHECK constraints are the monolith's
-- closed vocabularies, carried over so a row written here is readable by the reader
-- that already exists.
--
-- Keep the historical 'autoqa' member of decided_by for existing rows. Design D-JL7
-- retires it only in decodeDecision for new records; narrowing this CHECK would
-- require rebuilding the table and would reject those historical rows. Opening a
-- store must neither rewrite them nor change their attribution.
CREATE TABLE IF NOT EXISTS decisions (
  decision_id TEXT PRIMARY KEY,
  text        TEXT NOT NULL,
  scope_kind  TEXT NOT NULL CHECK (scope_kind IN ('global','subsystem','items')),
  scope_ref   TEXT NOT NULL DEFAULT '',
  decided_by  TEXT NOT NULL CHECK (decided_by IN ('owner','whale','autoqa')),
  decided_at  INTEGER NOT NULL,
  status      TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active','superseded','revoked')),
  supersedes  TEXT REFERENCES decisions(decision_id),
  session_id  TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS decisions_status ON decisions (status);

CREATE TABLE IF NOT EXISTS mail_deliveries (
  mail_id      TEXT PRIMARY KEY,
  from_session TEXT NOT NULL DEFAULT '',
  to_target    TEXT NOT NULL,
  subject      TEXT NOT NULL,
  body         TEXT NOT NULL DEFAULT '',
  created_at   INTEGER NOT NULL,
  acked_at     INTEGER,
  acked_by     TEXT,
  revision     INTEGER NOT NULL DEFAULT 1,
  delivery     TEXT NOT NULL DEFAULT 'intent' CHECK (delivery IN ('intent','sent'))
);

CREATE INDEX IF NOT EXISTS mail_deliveries_target ON mail_deliveries (to_target, acked_at);

-- Registered DDL runs before additive columns. The schema-version insert runs
-- after them, including on reopening, so only then may this backfill name the
-- new column. New writes refuse untyped owner prose; repeated updates are inert.
CREATE TRIGGER IF NOT EXISTS item_owner_claim_migration
BEFORE INSERT ON schema_migrations
BEGIN
  UPDATE item_criteria SET claim_class = 'owner-only'
  WHERE claim_class = 'verification-only'
    AND text LIKE 'owner decision recorded%'
    AND substr(text, 24, 1) NOT GLOB '[A-Za-z0-9_]';
END;

CREATE TABLE IF NOT EXISTS document_dependencies (
  dependent_doc   TEXT NOT NULL,
  dependency_doc  TEXT NOT NULL,
  last_seen_blob  TEXT NOT NULL,
  PRIMARY KEY (dependent_doc, dependency_doc)
);

CREATE TABLE IF NOT EXISTS document_change_notices (
  notice_id        TEXT PRIMARY KEY,
  dependent_doc    TEXT NOT NULL,
  dependency_doc   TEXT NOT NULL,
  trunk_sha        TEXT NOT NULL,
  old_blob         TEXT NOT NULL,
  new_blob         TEXT NOT NULL,
  summary          TEXT NOT NULL,
  created_at       TEXT NOT NULL,
  delivered_run_id TEXT NOT NULL DEFAULT '',
  acknowledged_at  TEXT NOT NULL DEFAULT '',
  UNIQUE (dependent_doc, dependency_doc, new_blob)
);

CREATE INDEX IF NOT EXISTS document_change_notices_dependent
  ON document_change_notices (dependent_doc, acknowledged_at);
`

// HoldsDDL creates the holds table for the Hold state machine.
const HoldsDDL = `CREATE TABLE IF NOT EXISTS holds (
  hold_id               TEXT PRIMARY KEY,
  item_id               TEXT NOT NULL,
  state                 TEXT NOT NULL DEFAULT 'active',
  generation            INTEGER NOT NULL DEFAULT 1,
  cause                 TEXT NOT NULL,
  authorized_mover      TEXT NOT NULL,
  release_predicate     TEXT NOT NULL DEFAULT '',
  release_after_attempt INTEGER NOT NULL DEFAULT 0,
  release_tip_sha       TEXT NOT NULL DEFAULT '',
  input_digest          TEXT NOT NULL DEFAULT '',
  created_at            INTEGER NOT NULL,
  updated_at            INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS holds_item_state ON holds (item_id, state);`

// ExternalTicketsDDL creates the generic external ticket bridge tables (D-ETB6).
const ExternalTicketsDDL = `CREATE TABLE IF NOT EXISTS external_ticket_links (
  link_id           TEXT PRIMARY KEY,
  item_id           TEXT NOT NULL REFERENCES items(item_id),
  bridge_name       TEXT NOT NULL,
  direction         TEXT NOT NULL, -- 'inbound' | 'outbound'
  external_id       TEXT NOT NULL,
  external_url      TEXT NOT NULL DEFAULT '',
  external_project  TEXT NOT NULL DEFAULT '',
  external_status   TEXT NOT NULL DEFAULT '',
  thread_id         TEXT NOT NULL DEFAULT '',
  reply_to_id       TEXT NOT NULL DEFAULT '',
  active            INTEGER NOT NULL DEFAULT 1,
  last_seen_cursor  TEXT NOT NULL DEFAULT '',
  created_at        INTEGER NOT NULL,
  updated_at        INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS external_ticket_links_item ON external_ticket_links (item_id);
CREATE UNIQUE INDEX IF NOT EXISTS external_ticket_links_inbound_active
  ON external_ticket_links (bridge_name, external_id)
  WHERE direction = 'inbound' AND active = 1;

CREATE TABLE IF NOT EXISTS external_ticket_cursors (
  bridge_name           TEXT PRIMARY KEY,
  cursor                TEXT NOT NULL DEFAULT '',
  updated_at            INTEGER NOT NULL,
  last_error            TEXT NOT NULL DEFAULT '',
  consecutive_failures  INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS external_ticket_outbox (
  outbox_id        INTEGER PRIMARY KEY AUTOINCREMENT,
  link_id          TEXT NOT NULL DEFAULT '',
  item_id          TEXT NOT NULL DEFAULT '',
  bridge_name      TEXT NOT NULL,
  external_id      TEXT NOT NULL DEFAULT '',
  operation        TEXT NOT NULL, -- 'update' | 'file'
  payload_json     TEXT NOT NULL,
  idempotency_key  TEXT NOT NULL UNIQUE,
  state            TEXT NOT NULL DEFAULT 'pending', -- 'pending' | 'sent' | 'dead'
  attempts         INTEGER NOT NULL DEFAULT 0,
  next_attempt_at  INTEGER NOT NULL DEFAULT 0,
  last_error       TEXT NOT NULL DEFAULT '',
  created_at       INTEGER NOT NULL,
  sent_at          INTEGER
);
CREATE INDEX IF NOT EXISTS external_ticket_outbox_ready
  ON external_ticket_outbox (state, next_attempt_at, outbox_id);

CREATE TABLE IF NOT EXISTS external_ticket_triage (
  bridge_name       TEXT NOT NULL,
  external_id       TEXT NOT NULL,
  link_id           TEXT NOT NULL DEFAULT '',
  item_id           TEXT NOT NULL DEFAULT '',
  route             TEXT NOT NULL,
  ticket_kind       TEXT NOT NULL DEFAULT '',
  reason            TEXT NOT NULL,
  canonical_ref     TEXT NOT NULL DEFAULT '',
  duplicate_refs_json TEXT NOT NULL DEFAULT '[]',
  next_actor        TEXT NOT NULL,
  question          TEXT NOT NULL DEFAULT '',
  title             TEXT NOT NULL DEFAULT '',
  criteria_json     TEXT NOT NULL DEFAULT '[]',
  execution         TEXT NOT NULL DEFAULT '',
  route_version     INTEGER NOT NULL,
  claim_token       TEXT NOT NULL,
  created_at        INTEGER NOT NULL,
  updated_at        INTEGER NOT NULL,
  PRIMARY KEY (bridge_name, external_id)
);`

// init registers item's DDL and columns at package load because the store composes its
// migration list from what was registered.
func init() {
	if err := store.RegisterDDL("item", ItemDDL); err != nil {
		panic(err)
	}
	if err := store.RegisterColumn("item", "item_criteria", "claim_class", "TEXT NOT NULL DEFAULT 'verification-only'"); err != nil {
		panic(err)
	}
	if err := store.RegisterColumn("item", "item_criteria", "live_check", "TEXT NOT NULL DEFAULT ''"); err != nil {
		panic(err)
	}
	if err := store.RegisterColumn("item", "item_edges", "kind", "TEXT NOT NULL DEFAULT 'blocked_by'"); err != nil {
		panic(err)
	}
	// items.AllowedPaths is the one column added to a table that predates it, so it lands
	// through the store's additive-column hook: CREATE TABLE IF NOT EXISTS is a no-op
	// against an existing store, and a store written before the fence existed would
	// otherwise fail the first read that names the column.
	if err := store.RegisterColumn("item", "items", "allowed_paths", "TEXT NOT NULL DEFAULT ''"); err != nil {
		panic(err)
	}
	// items.SharedPaths is the opt-in widening of a drain's [scope] owns: paths this item may
	// change outside its drain's owns globs. It is a new column, separate from the retired
	// allowed_paths fence, and lands on an older store through the same additive hook.
	if err := store.RegisterColumn("item", "items", "shared_paths", "TEXT NOT NULL DEFAULT ''"); err != nil {
		panic(err)
	}
	// items.Rank is the queue's order (rank.go): the column an item's place is stored in,
	// added to a table that predates it by the same hook, and defaulted to '' so a store
	// that has never been ranked reads every item as unranked.
	if err := store.RegisterColumn("item", "items", "rank", "TEXT NOT NULL DEFAULT ''"); err != nil {
		panic(err)
	}
	if err := store.RegisterPostColumnDDL("item-active-indexes", `
CREATE INDEX IF NOT EXISTS items_active ON items (state, rank, item_id) WHERE state NOT IN ('landed', 'closed', 'resolved-elsewhere');
CREATE INDEX IF NOT EXISTS items_pending ON items (state, item_id)
  WHERE state NOT IN ('landed', 'closed', 'resolved-elsewhere', 'completed');
CREATE INDEX IF NOT EXISTS items_plannable_terminal ON items (item_id)
  WHERE state IN ('landed', 'closed', 'resolved-elsewhere')
    AND (recur_interval_ms IS NOT NULL OR trunk_repair != 0);
CREATE INDEX IF NOT EXISTS holds_active ON holds (item_id, hold_id, release_after_attempt) WHERE state='active';
`); err != nil {
		panic(err)
	}
	// items.Seat is the role the item asks for (seat.go): the column the seat vocabulary is
	// stored in, added to a table that predates it by the same hook and defaulted to '' so an
	// item that names no seat reads as one that asks for none.
	if err := store.RegisterColumn("item", "items", "seat", "TEXT NOT NULL DEFAULT ''"); err != nil {
		panic(err)
	}
	// items.seat_override is 1 when an operator set the seat explicitly (tillr-item edit --seat).
	// Sync-plan reconciliation keeps a stored seat whose override is set instead of resetting it
	// to the plan's default. Defaulted to 0 so every item the plan wrote keeps following the plan.
	if err := store.RegisterColumn("item", "items", "seat_override", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		panic(err)
	}
	// Older stores have no guide mark; preserve that as an empty value.
	if err := store.RegisterColumn("item", "items", "prose", "TEXT NOT NULL DEFAULT ''"); err != nil {
		panic(err)
	}
	if err := store.RegisterColumn("item", "items", "express", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		panic(err)
	}
	if err := store.RegisterColumn("item", "items", "exclusive", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		panic(err)
	}
	if err := store.RegisterColumn("item", "items", "trunk_repair", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		panic(err)
	}
	// items.repair_kind names the repair kind the loop filed an item as (cutoffadmission.Repair*).
	// Only the loop's filing code writes it, so it is '' for every other item. The backfill
	// runs once, when the column is first added to an existing store.
	if err := store.RegisterColumn("item", "items", "repair_kind", "TEXT NOT NULL DEFAULT ''"); err != nil {
		panic(err)
	}
	if err := store.RegisterColumnBackfill("item", "items", "repair_kind", RepairKindBackfill); err != nil {
		panic(err)
	}
	// Blocked metadata is additive; older rows retain their unrecorded waiter.
	for _, column := range []string{"task", "judge_mode", "workflow", "workflow_args", "waiting_on", "underlying_state", "close_reason", "closed_at", "closed_by", "closed_from", "lifecycle_reason", "lifecycle_by", "resolves_via", "finding", "intake_source", "kind", "roadmap_file", "rank_before", "roadmap_milestone", "category"} {
		if err := store.RegisterColumn("item", "items", column, "TEXT NOT NULL DEFAULT ''"); err != nil {
			panic(err)
		}
	}
	// Schedule columns are nullable integer milliseconds; NULL due_at means due now and
	// NULL recur_interval_ms means one-shot.
	if err := store.RegisterColumn("item", "items", "due_at", "INTEGER"); err != nil {
		panic(err)
	}
	if err := store.RegisterColumn("item", "items", "recur_interval_ms", "INTEGER"); err != nil {
		panic(err)
	}
	// timeout_ms is the item's own wall timeout for its write stages; 0 means none, so the
	// workflow stage, backend policy and drain default decide.
	if err := store.RegisterColumn("item", "items", "timeout_ms", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		panic(err)
	}
	if err := store.RegisterColumn("item", "items", "generation", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		panic(err)
	}
	// from question_waits.go
	if err := store.RegisterDDL("item-question-waits", `CREATE TABLE IF NOT EXISTS item_question_waits (
		item_id TEXT NOT NULL,
		ref_key TEXT NOT NULL,
		doc_path TEXT NOT NULL,
		question_id TEXT NOT NULL DEFAULT '',
		heading_slug TEXT NOT NULL DEFAULT '',
		quoted_question TEXT NOT NULL DEFAULT '',
		section_sha256 TEXT NOT NULL DEFAULT '',
		reason TEXT NOT NULL DEFAULT '',
		source TEXT NOT NULL DEFAULT 'plan',
		PRIMARY KEY (item_id, ref_key)
	)`); err != nil {
		panic(err)
	}
	if err := store.RegisterDDL("item-question-overrides", `CREATE TABLE IF NOT EXISTS item_question_overrides (
		item_id TEXT NOT NULL,
		ref_key TEXT NOT NULL,
		op TEXT NOT NULL CHECK (op IN ('add', 'drop')),
		doc_path TEXT NOT NULL DEFAULT '',
		question_id TEXT NOT NULL DEFAULT '',
		heading_slug TEXT NOT NULL DEFAULT '',
		quoted_question TEXT NOT NULL DEFAULT '',
		section_sha256 TEXT NOT NULL DEFAULT '',
		reason TEXT NOT NULL DEFAULT '',
		actor TEXT NOT NULL DEFAULT '',
		created_at TEXT NOT NULL DEFAULT '',
		PRIMARY KEY (item_id, ref_key)
	)`); err != nil {
		panic(err)
	}
	// from comments.go
	if err := store.RegisterDDL("item-comments", `CREATE TABLE IF NOT EXISTS comment_batches (
 item_id TEXT PRIMARY KEY REFERENCES items(item_id), document TEXT NOT NULL, batch TEXT NOT NULL
 );
 CREATE TABLE IF NOT EXISTS comment_taken (
 document TEXT NOT NULL, comment_id TEXT NOT NULL, turns INTEGER NOT NULL, changed REAL NOT NULL,
 PRIMARY KEY(document,comment_id,turns,changed));
 CREATE TABLE IF NOT EXISTS comment_intake (
 id INTEGER PRIMARY KEY CHECK(id=1), first_intake TEXT NOT NULL, last_answer TEXT NOT NULL DEFAULT '', unavailable INTEGER NOT NULL DEFAULT 0);
 CREATE TABLE IF NOT EXISTS comment_intake_documents (
 document TEXT PRIMARY KEY, older INTEGER NOT NULL DEFAULT 0);
 `); err != nil {
		panic(err)
	}
	// from request.go
	if err := store.RegisterDDL("request-words", `CREATE TABLE IF NOT EXISTS request_words (
 item_id TEXT PRIMARY KEY REFERENCES items(item_id), words_hash TEXT NOT NULL,
 words BLOB NOT NULL, input_hash TEXT NOT NULL,
 filed_by TEXT NOT NULL DEFAULT '', dedup_key TEXT NOT NULL DEFAULT ''
 );
 CREATE INDEX IF NOT EXISTS request_words_hash ON request_words(words_hash);`); err != nil {
		panic(err)
	}
	if err := store.RegisterColumn("request-words", "request_words", "filed_by", "TEXT NOT NULL DEFAULT ''"); err != nil {
		panic(err)
	}
	if err := store.RegisterColumn("request-words", "request_words", "dedup_key", "TEXT NOT NULL DEFAULT ''"); err != nil {
		panic(err)
	}
	if err := store.RegisterColumn("request-words", "request_words", "mechanic_run_id", "TEXT NOT NULL DEFAULT ''"); err != nil {
		panic(err)
	}
	if err := store.RegisterColumn("request-words", "request_words", "seat_explicit", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		panic(err)
	}
	// from topics.go
	if err := store.RegisterDDL("item-topics", `CREATE TABLE IF NOT EXISTS item_topics (
 item_id TEXT NOT NULL REFERENCES items(item_id), topic TEXT NOT NULL,
 source TEXT NOT NULL DEFAULT 'doc',
 PRIMARY KEY (item_id, topic, source)
 );`); err != nil {
		panic(err)
	}
	// from edit.go
	if err := store.RegisterColumn("item", "items", "edit_revision", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		panic(err)
	}
	if err := store.RegisterDDL("item-edit-history", `CREATE TABLE IF NOT EXISTS item_edit_history (
  edit_id TEXT PRIMARY KEY,
  item_id TEXT NOT NULL REFERENCES items(item_id),
  revision INTEGER NOT NULL,
  edited_by TEXT NOT NULL,
  reason TEXT NOT NULL DEFAULT '',
  edited_at TEXT NOT NULL,
  before_json TEXT NOT NULL,
  after_json TEXT NOT NULL,
  wording_changed INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS item_edit_history_item ON item_edit_history(item_id, revision DESC);`); err != nil {
		panic(err)
	}
	// from amendment.go
	if err := store.RegisterDDL("request-rewrite-calls", `CREATE TABLE IF NOT EXISTS request_rewrite_calls (
 call_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, caller TEXT NOT NULL, flaws_json TEXT NOT NULL,
 evidence TEXT NOT NULL, status TEXT NOT NULL, design_run_id TEXT NOT NULL DEFAULT '',
 amendment_id TEXT NOT NULL DEFAULT '', no_change_reason TEXT NOT NULL DEFAULT '',
 created_at TEXT NOT NULL, answered_at TEXT NOT NULL DEFAULT ''
 );
 CREATE INDEX IF NOT EXISTS request_rewrite_calls_item ON request_rewrite_calls(item_id, status);`); err != nil {
		panic(err)
	}
	if err := store.RegisterDDL("request-amendments", `CREATE TABLE IF NOT EXISTS request_amendments (
 amendment_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, seq INTEGER NOT NULL, design_run_id TEXT NOT NULL,
 call_ids_json TEXT NOT NULL, statement_json TEXT NOT NULL, content_hash TEXT NOT NULL, created_at TEXT NOT NULL,
 UNIQUE(item_id, content_hash)
 );`); err != nil {
		panic(err)
	}
	if err := store.RegisterDDL("request-criterion-replacements", `CREATE TABLE IF NOT EXISTS request_criterion_replacements (
 amendment_id TEXT NOT NULL, item_id TEXT NOT NULL, criterion_id TEXT NOT NULL, action TEXT NOT NULL,
 old_text TEXT NOT NULL, new_text TEXT NOT NULL DEFAULT '', followup_id TEXT NOT NULL DEFAULT '', reason TEXT NOT NULL,
 PRIMARY KEY(amendment_id, criterion_id)
 );`); err != nil {
		panic(err)
	}
	if err := store.RegisterDDL("request-filing-reads", `CREATE TABLE IF NOT EXISTS request_filing_reads (
 item_id TEXT PRIMARY KEY, run_id TEXT NOT NULL, clean INTEGER NOT NULL,
 call_id TEXT NOT NULL DEFAULT '', read_at TEXT NOT NULL
 );`); err != nil {
		panic(err)
	}
	// from split.go
	if err := store.RegisterDDL("item-splits", `CREATE TABLE IF NOT EXISTS item_splits (
		parent_id TEXT PRIMARY KEY REFERENCES items(item_id), statement BLOB NOT NULL
	)`); err != nil {
		panic(err)
	}
	if err := store.RegisterDDL("item-split-gaps", `CREATE TABLE IF NOT EXISTS item_split_gaps (
		gap_id TEXT PRIMARY KEY,
		parent_id TEXT NOT NULL REFERENCES items(item_id),
		from_part_id TEXT NOT NULL REFERENCES items(item_id),
		from_part_label TEXT NOT NULL,
		sibling_id TEXT NOT NULL REFERENCES items(item_id),
		sibling_label TEXT NOT NULL,
		case_text TEXT NOT NULL,
		paths TEXT NOT NULL,
		evidence TEXT NOT NULL,
		evaluated_head TEXT NOT NULL,
		actor TEXT NOT NULL,
		recorded_at INTEGER NOT NULL
	);
	CREATE INDEX IF NOT EXISTS item_split_gaps_parent ON item_split_gaps(parent_id, recorded_at, gap_id);
	CREATE INDEX IF NOT EXISTS item_split_gaps_sibling ON item_split_gaps(sibling_id, recorded_at, gap_id);`); err != nil {
		panic(err)
	}
	if err := store.RegisterDDL("item-split-calls", `CREATE TABLE IF NOT EXISTS split_calls (
		call_id INTEGER PRIMARY KEY AUTOINCREMENT,
		item_id TEXT NOT NULL REFERENCES items(item_id),
		caller TEXT NOT NULL,
		run_id TEXT NOT NULL,
		donor_ref TEXT NOT NULL DEFAULT '',
		donor_sha TEXT NOT NULL DEFAULT '',
		base_sha TEXT NOT NULL DEFAULT '',
		signals BLOB NOT NULL,
		status TEXT NOT NULL,
		design_run_id TEXT NOT NULL DEFAULT '',
		amendment_id TEXT NOT NULL DEFAULT '',
		no_split_reason TEXT NOT NULL DEFAULT '',
		last_rejection_reason TEXT NOT NULL DEFAULT '',
		created_at TEXT NOT NULL,
		answered_at TEXT NOT NULL DEFAULT ''
	);
	CREATE INDEX IF NOT EXISTS split_calls_item_status_idx ON split_calls(item_id, status);
	CREATE INDEX IF NOT EXISTS split_calls_donor_idx ON split_calls(donor_ref) WHERE donor_ref != '';`); err != nil {
		panic(err)
	}
	if err := store.RegisterColumn("item-split-calls", "split_calls", "amendment_id", "TEXT NOT NULL DEFAULT ''"); err != nil {
		panic(err)
	}
	if err := store.RegisterColumn("item-split-calls", "split_calls", "scope_digest", "TEXT NOT NULL DEFAULT ''"); err != nil {
		panic(err)
	}
	if err := store.RegisterColumn("item-split-calls", "split_calls", "donor_paths", "BLOB NOT NULL DEFAULT '[]'"); err != nil {
		panic(err)
	}
	if err := store.RegisterColumn("item-split-calls", "split_calls", "failure_evidence", "BLOB NOT NULL DEFAULT '[]'"); err != nil {
		panic(err)
	}
	// from idea.go
	if err := store.RegisterDDL("idea-intake", `CREATE TABLE IF NOT EXISTS idea_intake (
 item_id TEXT PRIMARY KEY REFERENCES items(item_id), words_hash TEXT NOT NULL UNIQUE,
 words_size INTEGER NOT NULL, words_path TEXT NOT NULL, intake_path TEXT NOT NULL
 );`); err != nil {
		panic(err)
	}
	// from followups.go
	if err := store.RegisterDDL("item-followups", `CREATE TABLE IF NOT EXISTS item_followups (
		followup_link_id TEXT PRIMARY KEY,
		source_item_id   TEXT NOT NULL REFERENCES items(item_id),
		source_run_id    TEXT NOT NULL,
		origin_kind      TEXT NOT NULL DEFAULT 'worker-outside-work',
		mode             TEXT NOT NULL DEFAULT 'continue',
		block_reason     TEXT NOT NULL DEFAULT '',
		saved_ref        TEXT NOT NULL DEFAULT '',
		entry_seq        INTEGER NOT NULL DEFAULT 0,
		entry_hash       TEXT NOT NULL,
		title            TEXT NOT NULL,
		words            BLOB NOT NULL,
		criteria_json    TEXT NOT NULL DEFAULT '[]',
		paths_json       TEXT NOT NULL DEFAULT '[]',
		seat             TEXT NOT NULL DEFAULT 'build',
		dedup_key        TEXT NOT NULL DEFAULT '',
		disposition      TEXT NOT NULL,
		target_item_id   TEXT REFERENCES items(item_id),
		triage_run_id    TEXT NOT NULL DEFAULT '',
		limit_scope      TEXT NOT NULL DEFAULT '',
		limit_value      INTEGER NOT NULL DEFAULT 0,
		decided_by       TEXT NOT NULL DEFAULT '',
		decided_reason   TEXT NOT NULL DEFAULT '',
		created_at       TEXT NOT NULL,
		updated_at       TEXT NOT NULL,
		UNIQUE(source_run_id, origin_kind, entry_hash)
	);
	CREATE INDEX IF NOT EXISTS idx_item_followups_source ON item_followups(source_item_id, created_at, entry_seq);
	CREATE INDEX IF NOT EXISTS idx_item_followups_target ON item_followups(target_item_id) WHERE target_item_id IS NOT NULL;
	CREATE INDEX IF NOT EXISTS idx_item_followups_pending_triage ON item_followups(disposition, source_item_id) WHERE disposition = 'pending-triage';`); err != nil {
		panic(err)
	}
	if err := store.RegisterColumn("item-followups", "item_followups", "triage_run_id", "TEXT NOT NULL DEFAULT ''"); err != nil {
		panic(err)
	}
	// from checklist.go
	if err := store.RegisterDDL("item-checklist-criteria", `CREATE TABLE IF NOT EXISTS item_checklist_criteria (
 item_id TEXT NOT NULL REFERENCES items(item_id),
 criterion_id TEXT NOT NULL,
 checklist_name TEXT NOT NULL,
 checklist_sha256 TEXT NOT NULL,
 step_index INTEGER NOT NULL,
 step_id TEXT NOT NULL DEFAULT '',
 PRIMARY KEY (item_id, criterion_id),
 FOREIGN KEY (item_id, criterion_id) REFERENCES item_criteria(item_id, criterion_id) ON DELETE CASCADE
);`); err != nil {
		panic(err)
	}
	// from amendment_left_undone.go
	if err := store.RegisterDDL("request-left-undone", `CREATE TABLE IF NOT EXISTS request_left_undone (
 entry_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, run_id TEXT NOT NULL, head_sha TEXT NOT NULL,
 seq INTEGER NOT NULL, quote TEXT NOT NULL DEFAULT '', criterion_id TEXT NOT NULL DEFAULT '',
 reason TEXT NOT NULL, evidence TEXT NOT NULL, status TEXT NOT NULL,
 design_run_id TEXT NOT NULL DEFAULT '', amendment_id TEXT NOT NULL DEFAULT '',
 answer_note TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL, answered_at TEXT NOT NULL DEFAULT ''
 );
 CREATE INDEX IF NOT EXISTS request_left_undone_item ON request_left_undone(item_id, status);`); err != nil {
		panic(err)
	}
	// from amendment_deferral.go
	if err := store.RegisterDDL("request-amendment-deferrals", `CREATE TABLE IF NOT EXISTS request_amendment_deferrals (
 amendment_id TEXT NOT NULL, item_id TEXT NOT NULL, label TEXT NOT NULL,
 is_remaining INTEGER NOT NULL DEFAULT 0, case_text TEXT NOT NULL, followup_id TEXT NOT NULL,
 existing INTEGER NOT NULL DEFAULT 0,
 PRIMARY KEY (amendment_id, label)
 );
 CREATE INDEX IF NOT EXISTS request_amendment_deferrals_item ON request_amendment_deferrals(item_id);
 CREATE INDEX IF NOT EXISTS request_amendment_deferrals_followup ON request_amendment_deferrals(followup_id);`); err != nil {
		panic(err)
	}
	if err := store.RegisterDDL("request-amendment-gaps", `CREATE TABLE IF NOT EXISTS request_amendment_gaps (
 gap_id TEXT PRIMARY KEY, amendment_id TEXT NOT NULL, item_id TEXT NOT NULL,
 followup_id TEXT NOT NULL, followup_label TEXT NOT NULL, case_text TEXT NOT NULL,
 evidence TEXT NOT NULL, evaluated_head TEXT NOT NULL, actor TEXT NOT NULL, recorded_at INTEGER NOT NULL
 );
 CREATE INDEX IF NOT EXISTS request_amendment_gaps_item ON request_amendment_gaps(item_id);
 CREATE INDEX IF NOT EXISTS request_amendment_gaps_followup ON request_amendment_gaps(followup_id);`); err != nil {
		panic(err)
	}
	if err := store.RegisterDDL("request-deferred-releases", `CREATE TABLE IF NOT EXISTS request_deferred_releases (
 followup_id TEXT PRIMARY KEY, owner_words TEXT NOT NULL, released_by TEXT NOT NULL, released_at TEXT NOT NULL
 );`); err != nil {
		panic(err)
	}
	// from sync_residue.go
	if err := store.RegisterDDL("item-sync-residue", `CREATE TABLE IF NOT EXISTS item_sync_residue (
 singleton INTEGER PRIMARY KEY CHECK(singleton = 1),
 synced_at TEXT NOT NULL,
 unshared_open_ids TEXT NOT NULL,
 unshared_open_oldest TEXT NOT NULL,
 stale_doc_block_ids TEXT NOT NULL
 );`); err != nil {
		panic(err)
	}
	if err := store.RegisterDDL("item-sync-skipped-roadmap-entries", `CREATE TABLE IF NOT EXISTS item_sync_skipped_roadmap_entries (
 roadmap TEXT NOT NULL,
 heading TEXT NOT NULL,
 line INTEGER NOT NULL,
 title TEXT NOT NULL,
 path TEXT NOT NULL,
 reason TEXT NOT NULL
 );`); err != nil {
		panic(err)
	}
	// from sync_design.go
	if err := store.RegisterDDL("item-design-sync-state", `CREATE TABLE IF NOT EXISTS item_design_sync_state (
 item_id TEXT PRIMARY KEY REFERENCES items(item_id),
 doc_sha256 TEXT NOT NULL DEFAULT '',
 doc_stage TEXT NOT NULL DEFAULT '',
 updated_at INTEGER NOT NULL DEFAULT 0
 );`); err != nil {
		panic(err)
	}
	// from hold.go
	if err := store.RegisterDDL("item-holds", HoldsDDL); err != nil {
		panic(err)
	}
	// external ticket bridge (D-ETB6)
	if err := store.RegisterDDL("item-external-tickets", ExternalTicketsDDL); err != nil {
		panic(err)
	}
}
