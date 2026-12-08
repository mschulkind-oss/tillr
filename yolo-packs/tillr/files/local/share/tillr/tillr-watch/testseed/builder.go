// Package testseed provides init-free test-only builders for seeding
// tillr-watch-owned SQLite tables instead of hand-typed SQL in consumer tests
// (RI-02).
package testseed

import "database/sql"

// SQLExecutor is satisfied by *sql.DB and *sql.Tx so test builders can seed
// watch rows inside an existing transaction or directly on a database.
type SQLExecutor interface {
	Exec(query string, args ...any) (sql.Result, error)
}

const alertEpisodesDDL = `
CREATE TABLE IF NOT EXISTS alert_episodes (
 alert_id TEXT PRIMARY KEY,
 rule_id TEXT NOT NULL,
 subject_key TEXT NOT NULL,
 episode_num INTEGER NOT NULL,
 state TEXT NOT NULL CHECK (state IN ('open', 'acknowledged', 'silenced', 'resolved')),
 severity TEXT NOT NULL,
 condition_fingerprint TEXT NOT NULL,
 opened_seq INTEGER NOT NULL,
 opened_at INTEGER NOT NULL,
 unsettled_at INTEGER,
 last_observed_seq INTEGER NOT NULL,
 last_observed_at INTEGER NOT NULL,
 observation_count INTEGER NOT NULL DEFAULT 1,
 occurrence_count INTEGER NOT NULL DEFAULT 1,
 quiet_wake_cause TEXT,
 acked_by TEXT,
 acked_note TEXT,
 acked_at INTEGER,
 acked_seq INTEGER,
 acked_fingerprint TEXT,
 acked_lag_pair TEXT,
 silence_until_ms INTEGER,
 silence_on_fingerprint TEXT,
 active_triage_run_id TEXT,
 tracking_item_id TEXT,
 tracked_lag_pair TEXT,
 resolved_seq INTEGER,
 resolved_at INTEGER,
 resolved_reason TEXT,
 bundle_json TEXT NOT NULL,
 variables_json TEXT NOT NULL DEFAULT '{}',
 settlement_state TEXT NOT NULL DEFAULT 'uninvestigated',
 investigated_by TEXT,
 investigated_at INTEGER,
 investigation_cause TEXT,
 investigation_evidence TEXT,
 outcome TEXT,
 item_link_kind TEXT,
 settled_by TEXT,
 settled_at INTEGER,
 settled_seq INTEGER,
 settled_fingerprint TEXT,
 settled_lag_pair TEXT,
 settled_repo TEXT,
 settled_commit TEXT,
 settled_ref TEXT,
 settled_reason TEXT,
 reopen_count_for_item INTEGER NOT NULL DEFAULT 0,
 silence_id TEXT,
 escalated_to TEXT,
 last_reminded_at INTEGER,
 triage_state TEXT NOT NULL DEFAULT 'untriaged',
 triage_outcome TEXT,
 triage_outcome_kind TEXT,
 triage_run_id TEXT,
 triage_finding TEXT,
 triage_action_needed TEXT,
 triage_question TEXT,
 triage_options_json TEXT,
 triaged_at INTEGER,
 escalation_rung INTEGER NOT NULL DEFAULT 0,
 escalation_reason TEXT
);
CREATE UNIQUE INDEX IF NOT EXISTS alert_episodes_one_active
    ON alert_episodes(rule_id, subject_key) WHERE state != 'resolved';
CREATE INDEX IF NOT EXISTS alert_episodes_history ON alert_episodes(rule_id,subject_key,episode_num);
`

const alertItemLinksDDL = `
CREATE TABLE IF NOT EXISTS alert_item_links (
    alert_id   TEXT NOT NULL,
    item_id    TEXT NOT NULL,
    relation   TEXT NOT NULL,
    linked_at  INTEGER NOT NULL,
    linked_by  TEXT,
    note       TEXT,
    event_seq  INTEGER NOT NULL,
    PRIMARY KEY (alert_id, item_id)
);
CREATE INDEX IF NOT EXISTS alert_item_links_by_item
    ON alert_item_links(item_id, linked_at, alert_id);
`

const watchSilencesDDL = `
CREATE TABLE IF NOT EXISTS watch_silences (
    silence_id             TEXT PRIMARY KEY,
    rule_id                TEXT NOT NULL,
    vars_json              TEXT NOT NULL,
    tracking_item_id       TEXT NOT NULL,
    created_by             TEXT NOT NULL,
    created_at             INTEGER NOT NULL,
    reason                 TEXT NOT NULL,
    investigation_cause    TEXT NOT NULL,
    investigation_evidence TEXT NOT NULL,
    source_alert_id        TEXT,
    silence_until_ms       INTEGER,
    silence_on_fingerprint TEXT,
    lifted_at              INTEGER,
    lifted_by              TEXT,
    lifted_reason          TEXT
);
CREATE UNIQUE INDEX IF NOT EXISTS watch_silences_active_scope
    ON watch_silences(rule_id, vars_json) WHERE lifted_at IS NULL;
`

func ensureDDL(exec SQLExecutor, schemaSQL string) error {
	_, err := exec.Exec(schemaSQL)
	return err
}

// AlertEpisode describes one row of `alert_episodes`.
type AlertEpisode struct {
	AlertID               string
	RuleID                string
	SubjectKey            string
	EpisodeNum            int64
	State                 string
	Severity              string
	ConditionFingerprint  string
	OpenedSeq             int64
	OpenedAt              int64
	UnsettledAt           *int64
	LastObservedSeq       int64
	LastObservedAt        int64
	ObservationCount      int64
	OccurrenceCount       int64
	QuietWakeCause        *string
	AckedBy               *string
	AckedNote             *string
	AckedAt               *int64
	AckedSeq              *int64
	AckedFingerprint      *string
	AckedLagPair          *string
	SilenceUntilMS        *int64
	SilenceOnFingerprint  *string
	ActiveTriageRunID     *string
	TrackingItemID        *string
	TrackedLagPair        *string
	ResolvedSeq           *int64
	ResolvedAt            *int64
	ResolvedReason        *string
	BundleJSON            string
	VariablesJSON         string
	SettlementState       string
	InvestigatedBy        *string
	InvestigatedAt        *int64
	InvestigationCause    *string
	InvestigationEvidence *string
	Outcome               *string
	ItemLinkKind          *string
	SettledBy             *string
	SettledAt             *int64
	SettledSeq            *int64
	SettledFingerprint    *string
	SettledLagPair        *string
	SettledRepo           *string
	SettledCommit         *string
	SettledRef            *string
	SettledReason         *string
	ReopenCountForItem    int64
	SilenceID             *string
	EscalatedTo           *string
	LastRemindedAt        *int64
	TriageState           string
	TriageOutcome         *string
	TriageOutcomeKind     *string
	TriageRunID           *string
	TriageFinding         *string
	TriageActionNeeded    *string
	TriageQuestion        *string
	TriageOptionsJSON     *string
	TriagedAt             *int64
	EscalationRung        int64
	EscalationReason      *string
}

// SeedAlertEpisodes inserts rows into `alert_episodes`.
func SeedAlertEpisodes(exec SQLExecutor, rows ...AlertEpisode) error {
	if err := ensureDDL(exec, alertEpisodesDDL); err != nil {
		return err
	}
	for _, r := range rows {
		if r.EpisodeNum == 0 {
			r.EpisodeNum = 1
		}
		if r.State == "" {
			r.State = "open"
		}
		if r.Severity == "" {
			r.Severity = "warning"
		}
		if r.ObservationCount == 0 {
			r.ObservationCount = 1
		}
		if r.OccurrenceCount == 0 {
			r.OccurrenceCount = 1
		}
		if r.BundleJSON == "" {
			r.BundleJSON = "{}"
		}
		if r.VariablesJSON == "" {
			r.VariablesJSON = "{}"
		}
		if r.SettlementState == "" {
			r.SettlementState = "uninvestigated"
		}
		if r.TriageState == "" {
			r.TriageState = "untriaged"
		}
		if _, err := exec.Exec(
			`INSERT INTO alert_episodes (
				alert_id, rule_id, subject_key, episode_num, state, severity, condition_fingerprint,
				opened_seq, opened_at, unsettled_at, last_observed_seq, last_observed_at,
				observation_count, occurrence_count, quiet_wake_cause,
				acked_by, acked_note, acked_at, acked_seq, acked_fingerprint, acked_lag_pair,
				silence_until_ms, silence_on_fingerprint, active_triage_run_id, tracking_item_id, tracked_lag_pair,
				resolved_seq, resolved_at, resolved_reason, bundle_json, variables_json, settlement_state,
				investigated_by, investigated_at, investigation_cause, investigation_evidence,
				outcome, item_link_kind, settled_by, settled_at, settled_seq, settled_fingerprint,
				settled_lag_pair, settled_repo, settled_commit, settled_ref, settled_reason,
				reopen_count_for_item, silence_id, escalated_to, last_reminded_at,
				triage_state, triage_outcome, triage_outcome_kind, triage_run_id, triage_finding,
				triage_action_needed, triage_question, triage_options_json, triaged_at,
				escalation_rung, escalation_reason
			) VALUES (
				?, ?, ?, ?, ?, ?, ?,
				?, ?, ?, ?, ?,
				?, ?, ?,
				?, ?, ?, ?, ?, ?,
				?, ?, ?, ?, ?,
				?, ?, ?, ?, ?, ?,
				?, ?, ?, ?,
				?, ?, ?, ?, ?, ?,
				?, ?, ?, ?, ?,
				?, ?, ?, ?,
				?, ?, ?, ?, ?,
				?, ?, ?, ?,
				?, ?
			)`,
			r.AlertID, r.RuleID, r.SubjectKey, r.EpisodeNum, r.State, r.Severity, r.ConditionFingerprint,
			r.OpenedSeq, r.OpenedAt, r.UnsettledAt, r.LastObservedSeq, r.LastObservedAt,
			r.ObservationCount, r.OccurrenceCount, r.QuietWakeCause,
			r.AckedBy, r.AckedNote, r.AckedAt, r.AckedSeq, r.AckedFingerprint, r.AckedLagPair,
			r.SilenceUntilMS, r.SilenceOnFingerprint, r.ActiveTriageRunID, r.TrackingItemID, r.TrackedLagPair,
			r.ResolvedSeq, r.ResolvedAt, r.ResolvedReason, r.BundleJSON, r.VariablesJSON, r.SettlementState,
			r.InvestigatedBy, r.InvestigatedAt, r.InvestigationCause, r.InvestigationEvidence,
			r.Outcome, r.ItemLinkKind, r.SettledBy, r.SettledAt, r.SettledSeq, r.SettledFingerprint,
			r.SettledLagPair, r.SettledRepo, r.SettledCommit, r.SettledRef, r.SettledReason,
			r.ReopenCountForItem, r.SilenceID, r.EscalatedTo, r.LastRemindedAt,
			r.TriageState, r.TriageOutcome, r.TriageOutcomeKind, r.TriageRunID, r.TriageFinding,
			r.TriageActionNeeded, r.TriageQuestion, r.TriageOptionsJSON, r.TriagedAt,
			r.EscalationRung, r.EscalationReason,
		); err != nil {
			return err
		}
	}
	return nil
}

// AlertItemLink describes one row of `alert_item_links`.
type AlertItemLink struct {
	AlertID  string
	ItemID   string
	Relation string
	LinkedAt int64
	LinkedBy *string
	Note     *string
	EventSeq int64
}

// SeedAlertItemLinks inserts rows into `alert_item_links`.
func SeedAlertItemLinks(exec SQLExecutor, rows ...AlertItemLink) error {
	if err := ensureDDL(exec, alertItemLinksDDL); err != nil {
		return err
	}
	for _, r := range rows {
		if _, err := exec.Exec(
			`INSERT INTO alert_item_links (alert_id, item_id, relation, linked_at, linked_by, note, event_seq) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			r.AlertID, r.ItemID, r.Relation, r.LinkedAt, r.LinkedBy, r.Note, r.EventSeq,
		); err != nil {
			return err
		}
	}
	return nil
}

// WatchSilence describes one row of `watch_silences`.
type WatchSilence struct {
	SilenceID             string
	RuleID                string
	VarsJSON              string
	TrackingItemID        string
	CreatedBy             string
	CreatedAt             int64
	Reason                string
	InvestigationCause    string
	InvestigationEvidence string
	SourceAlertID         *string
	SilenceUntilMS        *int64
	SilenceOnFingerprint  *string
	LiftedAt              *int64
	LiftedBy              *string
	LiftedReason          *string
}

// SeedWatchSilences inserts rows into `watch_silences`.
func SeedWatchSilences(exec SQLExecutor, rows ...WatchSilence) error {
	if err := ensureDDL(exec, watchSilencesDDL); err != nil {
		return err
	}
	for _, r := range rows {
		if r.VarsJSON == "" {
			r.VarsJSON = "{}"
		}
		if _, err := exec.Exec(
			`INSERT INTO watch_silences (
				silence_id, rule_id, vars_json, tracking_item_id, created_by, created_at,
				reason, investigation_cause, investigation_evidence,
				source_alert_id, silence_until_ms, silence_on_fingerprint,
				lifted_at, lifted_by, lifted_reason
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			r.SilenceID, r.RuleID, r.VarsJSON, r.TrackingItemID, r.CreatedBy, r.CreatedAt,
			r.Reason, r.InvestigationCause, r.InvestigationEvidence,
			r.SourceAlertID, r.SilenceUntilMS, r.SilenceOnFingerprint,
			r.LiftedAt, r.LiftedBy, r.LiftedReason,
		); err != nil {
			return err
		}
	}
	return nil
}
