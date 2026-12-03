// Package item is the item utility's contract: its tables, its event kinds and its one
// record→row mapping. It is a package rather than part of main because a main package
// cannot be imported, and a materializer registered only from main would be
// unreachable from any test process — which is the whole of OQ-L2's one-mapping claim.
package item

import (
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// The record kinds and event kinds item owns. The record kinds are stdout records and
// are deliberately not registered as events: a rejection asserts no state transition,
// and registering it as appendable would claim one.
const (
	// RecordKind is the record apply emits and the seed materializer consumes.
	RecordKind = "item.record"
	// RejectionKind is the record a negative decision carries.
	RejectionKind = "item.rejection"
	// AddKind is the event appended in the transaction that first writes an item.
	AddKind = "item.add"
	// UpdateKind is the event appended in the transaction that rewrites an item.
	UpdateKind = "item.update"
	// DecisionRecordKind is the record a decision face emits, and the event appended
	// in the transaction that writes a decision row.
	DecisionRecordKind = "decision.record"
	// DecisionRevokeKind is the event appended in the transaction that revokes one.
	DecisionRevokeKind = "decision.revoke"
	// MailRecordKind is the record a mail face emits.
	MailRecordKind = "mail.delivery"
	// MailSendKind is the event appended in the transaction that records a delivery.
	MailSendKind = "mail.send"
	// MailAckKind is the event appended in the transaction that acknowledges one.
	MailAckKind = "mail.ack"
	// VerdictRecordKind is the record the verdict face emits, and the event appended in
	// the transaction that moves a criterion's state: the verdict is the one writer of
	// that state, so the record and the event that records it are one kind.
	VerdictRecordKind = "item.verdict"
	// GrantRecordKind registers historical grant events for reading only.
	GrantRecordKind = "item.grant"
	// DependencyNoticeKind is the event appended when a substantive change to a
	// whole-document dependency is recorded in document_change_notices.
	DependencyNoticeKind = "item.dependency-notice"
	// CriterionSupersededKind is the event appended when a frozen criterion's text is
	// superseded with replacement text, reason, and actor.
	CriterionSupersededKind = "item.criterion-superseded"
)

// Utility is the producer name every record this utility emits carries.
const Utility = "item"

// Scheduling edge kinds stored in item_edges.kind.
const (
	EdgeKindBlockedBy = "blocked_by"
	EdgeKindAfter     = "after"
)

// Closed set of intake_source values recording which door created an item (D-IN2).
const (
	IntakeSourceSyncDesign = "sync-design"
	IntakeSourceSyncPlan   = "sync-plan"
	IntakeSourceSyncBlock  = "sync-block"
	IntakeSourceIdea       = "idea"
	IntakeSourceComment    = "comment"
	IntakeSourceRequest    = "request"
	IntakeSourceDocTriage  = "doc-triage"
	IntakeSourceSplit      = "split"
	IntakeSourceGenerated  = "generated"
	IntakeSourceApply      = "apply"
)

var validIntakeSources = map[string]bool{
	IntakeSourceSyncDesign: true,
	IntakeSourceSyncPlan:   true,
	IntakeSourceSyncBlock:  true,
	IntakeSourceIdea:       true,
	IntakeSourceComment:    true,
	IntakeSourceRequest:    true,
	IntakeSourceDocTriage:  true,
	IntakeSourceSplit:      true,
	IntakeSourceGenerated:  true,
	IntakeSourceApply:      true,
}

// IntakeSources returns the closed set of ten intake_source values in canonical order.
func IntakeSources() []string {
	return []string{
		IntakeSourceSyncDesign,
		IntakeSourceSyncPlan,
		IntakeSourceSyncBlock,
		IntakeSourceIdea,
		IntakeSourceComment,
		IntakeSourceRequest,
		IntakeSourceDocTriage,
		IntakeSourceSplit,
		IntakeSourceGenerated,
		IntakeSourceApply,
	}
}

// ValidIntakeSource reports whether v is one of the ten closed intake_source values.
func ValidIntakeSource(v string) bool {
	return validIntakeSources[v]
}

// Version is this utility's producer version. The version set is released together
// (design §11), so this moves with the set rather than on its own.
const Version = "0.1.0"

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
  rank       TEXT NOT NULL DEFAULT '',
  seat       TEXT NOT NULL DEFAULT '',
  prose      TEXT NOT NULL DEFAULT '',
  workflow   TEXT NOT NULL DEFAULT '',
  workflow_args TEXT NOT NULL DEFAULT '',
  judge_mode TEXT NOT NULL DEFAULT '',
  express INTEGER NOT NULL DEFAULT 0,
  exclusive INTEGER NOT NULL DEFAULT 0,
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
  due_at INTEGER,
  recur_interval_ms INTEGER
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
  PRIMARY KEY (item_id, blocked_by)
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

// init registers item's contract from item's own package: its DDL, its event kinds and
// its one record→row mapping. Registration is at package load because the store
// composes its migration list from what was registered, and a registration a face
// remembers to make is one a face can forget.
//
// item.record is registered as a materializer and NOT as an event kind: the mapping
// appends item.add or item.update itself, and registering the record kind as appendable
// would claim a transition that does not exist. item.rejection is registered as
// neither: a rejection asserts no state transition and writes no row.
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
	// items.Rank is the queue's order (rank.go): the column an item's place is stored in,
	// added to a table that predates it by the same hook, and defaulted to '' so a store
	// that has never been ranked reads every item as unranked.
	if err := store.RegisterColumn("item", "items", "rank", "TEXT NOT NULL DEFAULT ''"); err != nil {
		panic(err)
	}
	// items.Seat is the role the item asks for (seat.go): the column the seat vocabulary is
	// stored in, added to a table that predates it by the same hook and defaulted to '' so an
	// item that names no seat reads as one that asks for none.
	if err := store.RegisterColumn("item", "items", "seat", "TEXT NOT NULL DEFAULT ''"); err != nil {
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
	// Blocked metadata is additive; older rows retain their unrecorded waiter.
	for _, column := range []string{"task", "judge_mode", "workflow", "workflow_args", "waiting_on", "underlying_state", "close_reason", "closed_at", "closed_by", "closed_from", "lifecycle_reason", "lifecycle_by", "resolves_via", "finding", "intake_source", "kind", "roadmap_file", "rank_before", "roadmap_milestone"} {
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
	for _, kind := range []string{
		AddKind, UpdateKind, DecisionRecordKind, DecisionRevokeKind, MailSendKind, MailAckKind,
		VerdictRecordKind, GrantRecordKind, VerdictsWithdrawnKind, DependencyNoticeKind,
		CriterionSupersededKind,
	} {
		if err := event.Register(kind, "item"); err != nil {
			panic(err)
		}
	}
	if err := store.RegisterMaterializer(RecordKind, "item", Apply); err != nil {
		panic(err)
	}
}
