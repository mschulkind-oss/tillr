package loops

import (
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// Audit event kinds recorded in the store's append-only event log.
const (
	EventCycleStarted     = "loop.cycle.started"
	EventEvidenceRecorded = "loop.evidence.recorded"
	EventCycleVerified    = "loop.cycle.verified"
	EventCycleClosed      = "loop.cycle.closed"
	EventCycleEscalated   = "loop.cycle.escalated"
	EventCycleUnverified  = "loop.cycle-unverified"
	EventBriefEmitted     = "loop.brief.emitted"
	EventBriefReady       = "loop.brief-ready"
)

// Cycle lifecycle states.
const (
	CycleStateOpen      = "open"
	CycleStateVerified  = "verified"
	CycleStateClosed    = "closed"
	CycleStateEscalated = "escalated"
)

// Brief lifecycle states.
const (
	BriefStateOpen     = "open"
	BriefStateAnswered = "answered"
	BriefStateClosed   = "closed"
)

// LoopsDDL defines the additive audit tables registered with the tillr store (D-CAL4).
const LoopsDDL = `
CREATE TABLE IF NOT EXISTS audit_cycles (
  cycle_id          TEXT PRIMARY KEY,
  loop_id           TEXT NOT NULL,
  charter           TEXT NOT NULL,
  state             TEXT NOT NULL CHECK (state IN ('open', 'verified', 'closed', 'escalated')),
  trigger_payload   TEXT NOT NULL DEFAULT '{}',
  config_json       TEXT NOT NULL,
  started_at        INTEGER NOT NULL,
  verified_at       INTEGER,
  closed_at         INTEGER,
  closed_by         TEXT NOT NULL DEFAULT '',
  escalation_reason TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS audit_cycles_loop_state
  ON audit_cycles (loop_id, state, started_at);

CREATE TABLE IF NOT EXISTS audit_evidence (
  evidence_id  INTEGER PRIMARY KEY AUTOINCREMENT,
  cycle_id     TEXT NOT NULL REFERENCES audit_cycles(cycle_id),
  kind         TEXT NOT NULL,
  payload_json TEXT NOT NULL,
  recorded_at  INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS audit_evidence_cycle_kind
  ON audit_evidence (cycle_id, kind, recorded_at);

CREATE TABLE IF NOT EXISTS brainstorm_briefs (
  brief_id         TEXT PRIMARY KEY,
  cycle_id         TEXT NOT NULL DEFAULT '',
  fingerprint      TEXT NOT NULL,
  failure_shape    TEXT NOT NULL,
  title            TEXT NOT NULL,
  status           TEXT NOT NULL CHECK (status IN ('open', 'answered', 'closed')) DEFAULT 'open',
  incident_count   INTEGER NOT NULL,
  spend_share      REAL NOT NULL DEFAULT 0,
  attempt_share    REAL NOT NULL DEFAULT 0,
  brief_json       TEXT NOT NULL,
  brief_markdown   TEXT NOT NULL,
  decision_item_id TEXT NOT NULL DEFAULT '',
  created_at       INTEGER NOT NULL,
  updated_at       INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS brainstorm_briefs_fingerprint_status
  ON brainstorm_briefs (fingerprint, status);
`

func init() {
	if err := store.RegisterDDL("loops", LoopsDDL); err != nil {
		panic(err)
	}
	for _, kind := range []string{
		EventCycleStarted,
		EventEvidenceRecorded,
		EventCycleVerified,
		EventCycleClosed,
		EventCycleEscalated,
		EventCycleUnverified,
		EventBriefEmitted,
		EventBriefReady,
	} {
		if err := event.Register(kind, "loops"); err != nil {
			panic(err)
		}
	}
}
