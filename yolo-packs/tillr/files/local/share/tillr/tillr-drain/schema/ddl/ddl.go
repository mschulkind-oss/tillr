// Package ddl holds drain's SQLite DDL text as constants. It imports only the standard
// library and registers nothing, so a package that needs a DDL string (to alias it or
// to run it in a fixture) links no schema registration: a process that wants drain's
// tables registered imports package schema instead.
package ddl

import "strings"

const LaneDirsDDL = `
CREATE TABLE IF NOT EXISTS lane_dirs (
  lane_id TEXT PRIMARY KEY,
  item_id TEXT NOT NULL,
  path TEXT NOT NULL,
  state TEXT NOT NULL,
  preserved INTEGER NOT NULL DEFAULT 0 CHECK (preserved IN (0,1)),
  cached_bytes INTEGER NOT NULL DEFAULT 0,
  updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS lane_dirs_state ON lane_dirs(state, lane_id);
CREATE INDEX IF NOT EXISTS lane_dirs_preserved ON lane_dirs(preserved, lane_id);
`

const DutyDDL = `
CREATE TABLE IF NOT EXISTS whale_escalations (
  item_id TEXT NOT NULL,
  episode TEXT NOT NULL,
  generation_at INTEGER NOT NULL,
  generation_seq INTEGER NOT NULL,
  payload TEXT NOT NULL,
  closed_at INTEGER,
  PRIMARY KEY (item_id, episode)
);
CREATE INDEX IF NOT EXISTS whale_escalations_open ON whale_escalations(item_id) WHERE closed_at IS NULL;

CREATE TABLE IF NOT EXISTS queue_disposition (
  singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
  payload TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS whale_duties (
  responsibility TEXT PRIMARY KEY,
  responder TEXT NOT NULL DEFAULT '',
  cadence_ms INTEGER NOT NULL,
  grace_ms INTEGER NOT NULL,
  completion TEXT NOT NULL DEFAULT '',
  last_progress INTEGER NOT NULL DEFAULT 0,
  last_decision TEXT NOT NULL DEFAULT 'observe',
  pressure TEXT NOT NULL DEFAULT 'observe',
  quiet_until INTEGER NOT NULL DEFAULT 0,
  oldest_actionable_subject TEXT NOT NULL DEFAULT '',
  updated_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS whale_duty_progress (
  progress_id INTEGER PRIMARY KEY AUTOINCREMENT,
  responsibility TEXT NOT NULL REFERENCES whale_duties(responsibility),
  fact_subject TEXT NOT NULL,
  fact_at INTEGER NOT NULL,
  advances_completion INTEGER NOT NULL DEFAULT 0,
  recorded_at INTEGER NOT NULL
);
`

const QuotaDDL = `CREATE TABLE IF NOT EXISTS backend_quota (
 backend TEXT PRIMARY KEY, command TEXT NOT NULL, observed_at INTEGER NOT NULL,
 reserve REAL NOT NULL, windows TEXT NOT NULL, error TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS backend_quota_readings (
 seq INTEGER PRIMARY KEY, backend TEXT NOT NULL, command TEXT NOT NULL,
 observed_at INTEGER NOT NULL, reserve REAL NOT NULL, windows TEXT NOT NULL, error TEXT NOT NULL
);`

const RewritesDDL = `
CREATE TABLE IF NOT EXISTS trunk_rewrites (
 old_sha TEXT PRIMARY KEY,
 new_sha TEXT NOT NULL,
 recorded_at TEXT NOT NULL,
 evidence TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS trunk_rewrites_new ON trunk_rewrites(new_sha);
CREATE TABLE IF NOT EXISTS trunk_rewrite_unmatched (
 sha TEXT PRIMARY KEY,
 lost_tip TEXT NOT NULL
);
`

const TrunkHistoryDDL = `
CREATE TABLE IF NOT EXISTS trunk_history (
 id INTEGER PRIMARY KEY CHECK (id = 1),
 observed_tip TEXT NOT NULL,
 lost_tip TEXT NOT NULL DEFAULT ''
);
`

const PassDDL = `
CREATE TABLE IF NOT EXISTS drain_passes (
  tick_id          TEXT PRIMARY KEY,
  started_at       INTEGER NOT NULL,
  claim_ms         INTEGER,
  stage_ms         INTEGER NOT NULL,
  dispatch_ms      INTEGER NOT NULL,
  gate_ms          INTEGER NOT NULL,
  gate_max_ms      INTEGER NOT NULL DEFAULT 0,
  land_ms          INTEGER NOT NULL,
  gate_budget_ms   INTEGER NOT NULL,
  gate_over_budget INTEGER NOT NULL,
  ended_at         INTEGER,
  decision_counts  TEXT,
  applied_count    INTEGER,
  gate_count       INTEGER,
  runner_gate_count INTEGER NOT NULL DEFAULT 0,
  runner_gate_ms    INTEGER NOT NULL DEFAULT 0,
  runner_land_ms    INTEGER NOT NULL DEFAULT 0
);
`

var LegacyPassMigrationDDL = strings.Replace(PassDDL, "drain_passes", "drain_ticks", 1) + `
DROP TRIGGER IF EXISTS drain_copy_legacy_passes;
DROP TRIGGER IF EXISTS drain_copy_legacy_runner_passes;
CREATE TRIGGER IF NOT EXISTS drain_copy_legacy_claim_passes
BEFORE INSERT ON schema_migrations BEGIN
 INSERT OR IGNORE INTO drain_passes
 (tick_id, started_at, claim_ms, stage_ms, dispatch_ms, gate_ms, land_ms,
  gate_budget_ms, gate_over_budget, ended_at, decision_counts, applied_count, gate_count,
  runner_gate_count, runner_gate_ms, runner_land_ms)
 SELECT tick_id, started_at, claim_ms, stage_ms, dispatch_ms, gate_ms, land_ms,
 gate_budget_ms, gate_over_budget, ended_at, decision_counts, applied_count, gate_count,
 runner_gate_count, runner_gate_ms, runner_land_ms
 FROM drain_ticks;
END;
`

const TrunkProofsDDL = `CREATE TABLE IF NOT EXISTS trunk_proofs (
  trunk_sha   TEXT PRIMARY KEY,
  proof_epoch INTEGER NOT NULL DEFAULT 1,
  state       TEXT NOT NULL DEFAULT 'unproved',
  updated_at  INTEGER NOT NULL DEFAULT 0
);`

const CompetitionDDL = `CREATE TABLE IF NOT EXISTS competition_rounds (
	item_id TEXT NOT NULL,
	attempt INTEGER NOT NULL,
	round INTEGER NOT NULL,
	rubric_sha256 TEXT NOT NULL DEFAULT '',
	rubric_json TEXT NOT NULL DEFAULT '',
	entrant_count INTEGER NOT NULL DEFAULT 0,
	advance_limit INTEGER NOT NULL DEFAULT 0,
	variations_per_winner INTEGER NOT NULL DEFAULT 0,
	state TEXT NOT NULL DEFAULT '',
	settled_at TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (item_id, attempt, round)
);
CREATE TABLE IF NOT EXISTS competition_entries (
	item_id TEXT NOT NULL,
	attempt INTEGER NOT NULL,
	entry_id TEXT NOT NULL,
	round INTEGER NOT NULL,
	parent_entry_id TEXT NOT NULL DEFAULT '',
	slot_label TEXT NOT NULL DEFAULT '',
	node_id TEXT NOT NULL DEFAULT '',
	run_id TEXT NOT NULL DEFAULT '',
	seat TEXT NOT NULL DEFAULT '',
	backend TEXT NOT NULL DEFAULT '',
	model TEXT NOT NULL DEFAULT '',
	bundle_location TEXT NOT NULL DEFAULT '',
	bundle_sha256 TEXT NOT NULL DEFAULT '',
	entrypoint TEXT NOT NULL DEFAULT '',
	git_ref TEXT NOT NULL DEFAULT '',
	rank INTEGER NOT NULL DEFAULT 0,
	advanced INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (item_id, attempt, entry_id)
);
CREATE TABLE IF NOT EXISTS competition_ratings (
	item_id TEXT NOT NULL,
	attempt INTEGER NOT NULL,
	entry_id TEXT NOT NULL,
	round INTEGER NOT NULL,
	judge_node_id TEXT NOT NULL DEFAULT '',
	judge_run_id TEXT NOT NULL DEFAULT '',
	judge_backend TEXT NOT NULL DEFAULT '',
	judge_model TEXT NOT NULL DEFAULT '',
	overall_stars INTEGER NOT NULL CHECK (overall_stars BETWEEN 1 AND 5),
	weighted_score REAL NOT NULL DEFAULT 0,
	criterion_stars_json TEXT NOT NULL DEFAULT '',
	strengths TEXT NOT NULL DEFAULT '',
	weaknesses TEXT NOT NULL DEFAULT '',
	variation_guidance TEXT NOT NULL DEFAULT '',
	recorded_at TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (item_id, attempt, entry_id, round)
);`

const GenerationDDL = `
CREATE TABLE IF NOT EXISTS drain_generations (
 generation INTEGER PRIMARY KEY
);
`

const GraphRevisionDDL = `
CREATE TABLE IF NOT EXISTS graph_revisions (
 revision_id INTEGER PRIMARY KEY AUTOINCREMENT,
 item_id TEXT NOT NULL,
 attempt INTEGER NOT NULL,
 proposing_run TEXT NOT NULL UNIQUE,
 proposing_node TEXT NOT NULL,
 target TEXT NOT NULL,
 workflow TEXT NOT NULL,
 rule TEXT NOT NULL,
 detail TEXT NOT NULL,
 before_graph TEXT NOT NULL,
 after_graph TEXT NOT NULL,
 before_nodes INTEGER NOT NULL,
 after_nodes INTEGER NOT NULL,
 recorded_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS graph_revisions_item ON graph_revisions (item_id, revision_id);
CREATE TRIGGER IF NOT EXISTS graph_revisions_no_update BEFORE UPDATE ON graph_revisions
BEGIN SELECT RAISE(ABORT,'graph_revisions is append-only'); END;
CREATE TRIGGER IF NOT EXISTS graph_revisions_no_delete BEFORE DELETE ON graph_revisions
BEGIN SELECT RAISE(ABORT,'graph_revisions is append-only'); END;
`

const SessionDDL = `
CREATE TABLE IF NOT EXISTS node_sessions (
 item_id TEXT NOT NULL,
 node_id TEXT NOT NULL,
 seat TEXT NOT NULL,
 backend TEXT NOT NULL,
 route TEXT NOT NULL,
 session_id TEXT NOT NULL,
 last_run_id TEXT NOT NULL,
 transcript_locator TEXT NOT NULL DEFAULT '',
 updated_at INTEGER NOT NULL,
 PRIMARY KEY(item_id,node_id,seat,backend,route)
);
CREATE INDEX IF NOT EXISTS node_sessions_item ON node_sessions(item_id,node_id);
CREATE TABLE IF NOT EXISTS drain_sessions (
 session_id TEXT PRIMARY KEY,
 started_at INTEGER NOT NULL,
 refreshed_at INTEGER NOT NULL,
 next_pass_at INTEGER NOT NULL,
 ended_at INTEGER
);
`

const RetryDDL = `
CREATE TABLE IF NOT EXISTS retries (
  retry_id          TEXT PRIMARY KEY,
  item_id           TEXT NOT NULL,
  supersedes_run_id TEXT NOT NULL,
  requested_by      TEXT NOT NULL,
  reason            TEXT NOT NULL,
  requested_at      INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS retries_item ON retries (item_id);
`

const GateSpanDDL = `
CREATE TABLE IF NOT EXISTS gate_spans (
  span_id          TEXT PRIMARY KEY,
  trace_id         TEXT NOT NULL,
  parent_span_id   TEXT NOT NULL,
  verdict_id       TEXT NOT NULL,
  run_id           TEXT NOT NULL,
  tick_id          TEXT NOT NULL,
  check_id         TEXT NOT NULL,
  kind             TEXT NOT NULL,
  label            TEXT NOT NULL,
  status           TEXT NOT NULL,
  start_unix_nano  INTEGER NOT NULL,
  end_unix_nano    INTEGER NOT NULL,
  waited_ms_json   TEXT NOT NULL,
  attributes_json  TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS gate_spans_run ON gate_spans (run_id);
`

const RollingDDL = `
CREATE TABLE IF NOT EXISTS rolling_state (
  id            INTEGER PRIMARY KEY CHECK (id = 1),
  watermark_sha TEXT NOT NULL DEFAULT '',
  landings_since INTEGER NOT NULL DEFAULT 0,
  last_run_at   INTEGER NOT NULL DEFAULT 0,
  last_tip_sha  TEXT NOT NULL DEFAULT '',
  last_outcome  TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS rolling_runs (
  run_id         TEXT PRIMARY KEY,
  base_sha       TEXT NOT NULL,
  tip_sha        TEXT NOT NULL,
  outcome        TEXT NOT NULL,
  failing_checks TEXT NOT NULL,
  at             INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS rolling_coverage (
  run_id         TEXT PRIMARY KEY REFERENCES rolling_runs(run_id),
  spans_state    TEXT NOT NULL,
  ran            INTEGER NOT NULL,
  cached         INTEGER NOT NULL,
  skipped_checks TEXT NOT NULL
);
`

const BackendWindowDDL = `CREATE TABLE IF NOT EXISTS backend_windows (
 backend TEXT PRIMARY KEY,
 kind TEXT NOT NULL,
 fraction REAL NOT NULL,
 status TEXT NOT NULL,
 reset_at INTEGER NOT NULL,
 run_id TEXT NOT NULL
);`

const BackendOutcomesDDL = `CREATE TABLE IF NOT EXISTS backend_outcomes (
 terminal_seq INTEGER PRIMARY KEY REFERENCES events(seq),
 class TEXT NOT NULL,
 closes INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS backend_outcomes_closes ON backend_outcomes (closes, terminal_seq);`

// RuntimeConfigSchema stores keyed overrides, including the pilot state and inventory as one record.
const RuntimeConfigSchema = `CREATE TABLE IF NOT EXISTS drain_runtime_config (
  key TEXT PRIMARY KEY,
  value_json TEXT NOT NULL,
  source TEXT NOT NULL CHECK (source IN ('operator', 'migrated')),
  updated_at TEXT NOT NULL,
  updated_by TEXT NOT NULL
)`

// SeatShareEpochsDDL records, per seat, the point from which its normalized share map
// counts (D-LD7): deficits run only over dispatches at or after since_seq, so a share
// change takes effect from the change while dispatch history stays intact.
const SeatShareEpochsDDL = `CREATE TABLE IF NOT EXISTS seat_share_epochs (
  seat       TEXT PRIMARY KEY,
  since_seq  INTEGER NOT NULL,
  shares_json TEXT NOT NULL,
  updated_at TEXT NOT NULL
)`

const ReadyStepHoldsDDL = `
CREATE TABLE IF NOT EXISTS ready_step_holds (
  item_id              TEXT PRIMARY KEY,
  run_id               TEXT NOT NULL DEFAULT '',
  node                 TEXT NOT NULL DEFAULT '',
  seat                 TEXT NOT NULL DEFAULT '',
  reason               TEXT NOT NULL,
  deferred_by          TEXT NOT NULL DEFAULT '',
  contended_paths_json TEXT NOT NULL DEFAULT '[]',
  first_held_at        INTEGER NOT NULL,
  last_pass_id         TEXT NOT NULL DEFAULT ''
);
`

const DiagnosisDDL = `
CREATE TABLE IF NOT EXISTS failure_observations (
  observation_id     INTEGER PRIMARY KEY AUTOINCREMENT,
  run_id             TEXT NOT NULL,
  item_id            TEXT NOT NULL,
  drain_session_id   TEXT NOT NULL DEFAULT '',
  failing_stage      TEXT NOT NULL,
  quoted_error_lines TEXT NOT NULL,
  exit_code          INTEGER NOT NULL,
  duration_ms        INTEGER NOT NULL,
  candidate_produced INTEGER NOT NULL DEFAULT 0,
  inputs_hash        TEXT NOT NULL,
  fingerprint        TEXT NOT NULL,
  tier               TEXT NOT NULL DEFAULT '',
  recorded_at        INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS failure_observations_item ON failure_observations (item_id, recorded_at);
CREATE INDEX IF NOT EXISTS failure_observations_fingerprint ON failure_observations (fingerprint, drain_session_id);
CREATE INDEX IF NOT EXISTS failure_observations_inputs_hash ON failure_observations (inputs_hash);

CREATE TABLE IF NOT EXISTS diagnosis_tickets (
  fingerprint           TEXT PRIMARY KEY,
  status                TEXT NOT NULL DEFAULT 'open',
  cause                 TEXT NOT NULL DEFAULT '',
  quoted_evidence       TEXT NOT NULL DEFAULT '',
  implicated_inputs     TEXT NOT NULL DEFAULT '[]',
  clearing_condition    TEXT NOT NULL DEFAULT '',
  remedy                TEXT NOT NULL DEFAULT '',
  inputs_hash           TEXT NOT NULL DEFAULT '',
  suspended_inputs_hash TEXT NOT NULL DEFAULT '',
  diagnosis_run_id      TEXT NOT NULL DEFAULT '',
  opened_at             INTEGER NOT NULL,
  updated_at            INTEGER NOT NULL,
  closed_at             INTEGER
);
CREATE INDEX IF NOT EXISTS diagnosis_tickets_status ON diagnosis_tickets (status);
`

const PassSpendDDL = `
CREATE TABLE IF NOT EXISTS drain_pass_spend (
 pass_id TEXT NOT NULL,
 run_id TEXT NOT NULL,
 carried_over INTEGER NOT NULL,
 settled_loop TEXT NOT NULL,
 usage_tokens INTEGER,
 usage_cost_usd REAL,
 PRIMARY KEY(pass_id, run_id)
);
`

const DispatchDDL = `
CREATE TABLE IF NOT EXISTS dispatches (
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
CREATE INDEX IF NOT EXISTS dispatches_item ON dispatches (item_id);
CREATE INDEX IF NOT EXISTS dispatches_run ON dispatches (run_id, item_id);
CREATE TABLE IF NOT EXISTS seat_dispatches (
  ordinal INTEGER PRIMARY KEY AUTOINCREMENT,
  run_id TEXT NOT NULL UNIQUE,
  seat TEXT NOT NULL,
  backend TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS seat_dispatches_counts ON seat_dispatches(seat, backend);
CREATE INDEX IF NOT EXISTS seat_dispatches_order ON seat_dispatches(seat, ordinal);
CREATE TABLE IF NOT EXISTS seat_waiting_choices (
  run_id TEXT PRIMARY KEY,
  seat TEXT NOT NULL,
  backend TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS workflow_selections (
 item_id TEXT PRIMARY KEY,
 workflow TEXT NOT NULL,
 source TEXT NOT NULL,
 graph TEXT NOT NULL,
 judge_graph TEXT NOT NULL DEFAULT '',
 judge_attempt INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS workflow_prompt_blobs (
 sha256 TEXT PRIMARY KEY,
 prompt TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS node_runs (
 item_id TEXT NOT NULL,
 attempt INTEGER NOT NULL,
 node_id TEXT NOT NULL,
 run_id TEXT NOT NULL UNIQUE,
 outcome TEXT NOT NULL,
 seat TEXT,
 model TEXT,
 quick_way INTEGER NOT NULL DEFAULT 0,
 PRIMARY KEY(item_id,attempt,node_id)
);
CREATE TABLE IF NOT EXISTS node_artifacts (
 item_id TEXT NOT NULL,
 attempt INTEGER NOT NULL,
 node_id TEXT NOT NULL,
 run_id TEXT NOT NULL,
 name TEXT NOT NULL,
 type TEXT NOT NULL,
 sha256 TEXT NOT NULL,
 location TEXT NOT NULL,
 PRIMARY KEY(item_id,attempt,node_id,name)
);
CREATE TABLE IF NOT EXISTS node_endings (
 item_id TEXT NOT NULL,
 attempt INTEGER NOT NULL,
 node_id TEXT NOT NULL,
 run_id TEXT NOT NULL,
 node_kind TEXT NOT NULL,
 cause TEXT NOT NULL,
 next_actor TEXT NOT NULL DEFAULT '',
 evidence TEXT NOT NULL DEFAULT '',
 source TEXT NOT NULL DEFAULT '',
 recorded_at INTEGER NOT NULL,
 PRIMARY KEY(item_id,attempt,node_id)
);
CREATE TABLE IF NOT EXISTS node_exceptions (
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 item_id TEXT NOT NULL,
 attempt INTEGER NOT NULL,
 node_id TEXT NOT NULL,
 run_id TEXT NOT NULL,
 kind TEXT NOT NULL,
 observation TEXT NOT NULL,
 recorded_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS node_exceptions_node ON node_exceptions (item_id, attempt, node_id);
`

// ScalePauseDDL holds the live-scale state of the running-agent pools: scale_pauses names
// each worker paused because its pool target was lowered (a durable hold parallel to
// quota_pauses), scale_pause_intents records a `scale --pause` request until a loop pass
// applies it, and scale_acks records the target each pool's loop last applied.
const ScalePauseDDL = `CREATE TABLE IF NOT EXISTS scale_pauses (
  run_id TEXT PRIMARY KEY,
  item_id TEXT NOT NULL,
  lane_id TEXT NOT NULL,
  pool TEXT NOT NULL CHECK (pool IN ('ordinary','express')),
  paused_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS scale_pause_intents (
  pool TEXT PRIMARY KEY CHECK (pool IN ('ordinary','express')),
  requested_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS scale_acks (
  pool TEXT PRIMARY KEY CHECK (pool IN ('ordinary','express')),
  value INTEGER NOT NULL,
  acked_at INTEGER NOT NULL
)`

// OriginReconcileCursorDDL holds the singleton cursor of origin reconciliation: cursor_sha is
// the trunk commit through which external origin commits have been reconciled. It is its own
// table, not a column of trunk_history, so that observing trunk cannot advance it and a crash
// between the two never skips external commits.
const OriginReconcileCursorDDL = `CREATE TABLE IF NOT EXISTS origin_reconcile_cursor (
  id         INTEGER PRIMARY KEY CHECK (id = 1),
  cursor_sha TEXT    NOT NULL DEFAULT '',
  updated_at INTEGER NOT NULL DEFAULT 0
)`

const RecoveryEpisodeDDL = `
CREATE TABLE IF NOT EXISTS recovery_episodes (
 episode_id TEXT PRIMARY KEY,
 root_id TEXT NOT NULL,
 item_id TEXT NOT NULL,
 generation INTEGER NOT NULL DEFAULT 0,
 refused_run_id TEXT NOT NULL DEFAULT '',
 slot TEXT NOT NULL,
 cause TEXT NOT NULL,
 state TEXT NOT NULL CHECK (state IN ('admitting','awaiting','settled','failed')),
 child_id TEXT NOT NULL DEFAULT '',
 admission_seq INTEGER NOT NULL DEFAULT 0,
 child_lifetime_gen INTEGER NOT NULL DEFAULT 0,
 child_reopen_seq INTEGER NOT NULL DEFAULT 0,
 deadline_at INTEGER NOT NULL DEFAULT 0,
 action_count INTEGER NOT NULL DEFAULT 0,
 outcome TEXT NOT NULL DEFAULT '',
 failed_requirement TEXT NOT NULL DEFAULT '',
 reentry_evidence TEXT NOT NULL DEFAULT '',
 owner_question_ref TEXT NOT NULL DEFAULT '',
 owner_conflict_id TEXT NOT NULL DEFAULT '',
 consumed_at INTEGER NOT NULL DEFAULT 0,
 created_at INTEGER NOT NULL,
 updated_at INTEGER NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS recovery_episodes_active_slot ON recovery_episodes(root_id, slot)
 WHERE state IN ('admitting','awaiting') AND consumed_at = 0;
CREATE INDEX IF NOT EXISTS recovery_episodes_child ON recovery_episodes(child_id);
CREATE INDEX IF NOT EXISTS recovery_episodes_item_state ON recovery_episodes(item_id, state);
`

const OwnerNotificationDDL = `
CREATE TABLE IF NOT EXISTS owner_notification_obligations (
 episode_id TEXT PRIMARY KEY,
 item_id TEXT NOT NULL,
 conflict_id TEXT NOT NULL,
 question_ref TEXT NOT NULL,
 blocking INTEGER NOT NULL CHECK (blocking IN (0,1)),
 state TEXT NOT NULL CHECK (state IN ('pending','delivered','failed','batched','cancelled')),
 recipient TEXT NOT NULL DEFAULT '',
 event_seq INTEGER NOT NULL DEFAULT 0,
 attempts INTEGER NOT NULL DEFAULT 0,
 reconcile_retries INTEGER NOT NULL DEFAULT 0,
 last_error TEXT NOT NULL DEFAULT '',
 created_at INTEGER NOT NULL,
 delivered_at INTEGER NOT NULL DEFAULT 0,
 updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS owner_notifications_delivery ON owner_notification_obligations(blocking,state,event_seq);
CREATE INDEX IF NOT EXISTS owner_notifications_item_state ON owner_notification_obligations(item_id,state);
`

const PilotRecoveryDDL = `
CREATE TABLE IF NOT EXISTS pilot_rung_episodes (
 episode_id TEXT PRIMARY KEY,
 item_id TEXT NOT NULL,
 brief_digest TEXT NOT NULL,
 build_tries INTEGER NOT NULL DEFAULT 0 CHECK(build_tries BETWEEN 0 AND 2),
 tricky_tries INTEGER NOT NULL DEFAULT 0 CHECK(tricky_tries BETWEEN 0 AND 1),
 next_seat TEXT NOT NULL CHECK(next_seat IN ('build','tricky','design','')),
 forced_run TEXT NOT NULL DEFAULT '',
 spike_episode TEXT NOT NULL DEFAULT '',
 spike_resume_run TEXT NOT NULL DEFAULT '',
 forced_outcome TEXT NOT NULL DEFAULT '',
 UNIQUE(item_id,brief_digest)
);
CREATE TABLE IF NOT EXISTS pilot_rung_rejections (
 run_id TEXT PRIMARY KEY,
 episode_id TEXT NOT NULL REFERENCES pilot_rung_episodes(episode_id),
 seat TEXT NOT NULL,
 evidence TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS pilot_broken_facts (
 fact_id TEXT PRIMARY KEY,
 item_id TEXT NOT NULL,
 admitted INTEGER NOT NULL CHECK(admitted IN (0,1)),
 rank TEXT NOT NULL,
 cause TEXT NOT NULL,
 cord INTEGER NOT NULL CHECK(cord IN (0,1)),
 recorded_seq INTEGER NOT NULL,
 fault_seq INTEGER NOT NULL DEFAULT 0,
 released INTEGER NOT NULL DEFAULT 0 CHECK(released IN (0,1))
);
`
