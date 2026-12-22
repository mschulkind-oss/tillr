package watch

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr/notify"
	"github.com/mschulkind-oss/tillr/store"
)

func newAlertID() (string, error) {
	var randomID [16]byte
	if _, err := rand.Read(randomID[:]); err != nil {
		return "", err
	}
	return "alrt-" + hex.EncodeToString(randomID[:]), nil
}

const (
	// DefaultFixerStartGrace is how long a Rung 1 trunk fixer has to start a run
	// before escalating to Rung 2 (D-WO4).
	DefaultFixerStartGrace = 10 * time.Minute

	// DefaultFixerStallAfter is how long a Rung 1 trunk fixer may go without
	// run/item progress before escalating to Rung 2 (D-WO4).
	DefaultFixerStallAfter = 30 * time.Minute

	// DefaultLoopDownOwnerBound is the wall-clock bound before a loop-down
	// meta-alarm with no whale attached or zero progress promotes to Rung 3 (OQ-WO2).
	DefaultLoopDownOwnerBound = 15 * time.Minute

	// DefaultWhaleEscalationBound is the wall-clock bound before an unacknowledged
	// Rung 2 meta-alarm with no whale attached or zero progress promotes to Rung 3 (OQ-WO2).
	DefaultWhaleEscalationBound = 30 * time.Minute

	// DefaultTrunkRedOwnerBound is the wall-clock bound before a stalled red trunk
	// with no whale attached or zero progress promotes to Rung 3 (OQ-WO2).
	DefaultTrunkRedOwnerBound = 2 * time.Hour

	// BriefPointerCommand is the read-only operator briefing command included in
	// Rung 2 escalation notices.
	BriefPointerCommand = "tillr operator brief --json"
)

const alertEscalationsDDL = `
CREATE TABLE IF NOT EXISTS alert_escalations (
 alert_id TEXT NOT NULL,
 rung INTEGER NOT NULL,
 escalated_to TEXT NOT NULL DEFAULT '',
 reason TEXT NOT NULL DEFAULT '',
 escalated_at INTEGER NOT NULL,
 PRIMARY KEY (alert_id, rung)
);
`

type escalationCandidate struct {
	AlertID        string
	RuleID         string
	SubjectKey     string
	Severity       string
	OpenedAt       int64
	LastObservedAt int64
	AckedAt        int64
	InvestigatedAt int64
	TrackingItemID string
	EscalatedTo    string
	EscalationRung int
	VarsJSON       string
	BundleJSON     string
	Rung2At        int64
}

type escalationTransition struct {
	Candidate    escalationCandidate
	TargetRung   int
	EscalatedTo  string
	Reason       string
	TrunkStatus  string
	ActiveFixers []ActiveFixerSummary
	RemedyCmd    string
	Evidence     string
	Options      []string
}

func isLoopDownRule(ruleID string) bool {
	switch ruleID {
	case "drain-loop-fault",
		"drain-loop-no-pass",
		"drain-backend-closed",
		"drain-store-busy",
		"drain-checkpoint-not-restarted",
		"drain-restart-unanswered":
		return true
	}
	return false
}

func isTrunkRedRule(ruleID string) bool {
	switch ruleID {
	case "drain-trunk-fixer-filed",
		"trunk-proof-lag",
		"trunk-proof-stalled",
		"trunk-proof-never-green",
		"drain-landing-reverted",
		"drain-revert-not-possible":
		return true
	}
	return false
}

func ownerBoundForRule(ruleID string) time.Duration {
	if isLoopDownRule(ruleID) {
		return DefaultLoopDownOwnerBound
	}
	if isTrunkRedRule(ruleID) {
		return DefaultTrunkRedOwnerBound
	}
	return DefaultWhaleEscalationBound
}

func isEscalateRule(r Rule) bool {
	recv := r.Delivery.EffectiveReceiver()
	if recv != "operator-session" {
		return false
	}
	if r.Delivery.Remediation == RemediationEscalate {
		return true
	}
	return r.Delivery.Remediation == ""
}

var whaleOwnerHandles = []string{"operator-session", "whale"}

func (e Evaluator) isWhaleAttached(rd StateQuerier) bool {
	if e.OwnerAttached != nil {
		for _, owner := range whaleOwnerHandles {
			if e.OwnerAttached(owner) {
				return true
			}
		}
		return false
	}
	if e.Store != nil {
		for _, owner := range whaleOwnerHandles {
			if isOwnerAttachedLock(e.Store.Path(), owner) {
				return true
			}
		}
	}
	t := noticeTables(rd)
	hasDelivery, err := tableExists(rd, t.Delivery)
	if err != nil || !hasDelivery {
		return false
	}
	var attached bool
	err = rd.QueryRow(`SELECT EXISTS(SELECT 1 FROM ` + t.Delivery + ` WHERE owner_handle IN ('operator-session', 'whale') AND waiting_since IS NOT NULL AND waiting_since > 0)`).Scan(&attached)
	return err == nil && attached
}

func isOwnerAttachedLock(storePath, owner string) bool {
	path := filepath.Join(storePath+".watch-attached", fmt.Sprintf("%x.lock", sha256.Sum256([]byte(owner))))
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	lock := syscall.Flock_t{Type: syscall.F_WRLCK, Whence: 0, Start: 0, Len: 1}
	if err := syscall.FcntlFlock(f.Fd(), syscall.F_GETLK, &lock); err != nil {
		return false
	}
	return lock.Type != syscall.F_UNLCK
}

// StoreBusyHealthWindow is how far back a drain-store-busy episode still counts
// as a current loop fault. It matches the drain-store-busy rule's 1h window; an
// older open episode is a historical, recovered alert and does not by itself
// mark the loop unhealthy.
const StoreBusyHealthWindow = time.Hour

func isLoopHealthyForEscalation(watchRD, storeRD StateQuerier, now time.Time) bool {
	var badOpen int
	err := watchRD.QueryRow(`SELECT COUNT(*) FROM alert_episodes
		WHERE state != 'resolved'
		  AND (rule_id IN ('drain-loop-fault', 'drain-loop-no-pass', 'drain-backend-closed')
		    OR (rule_id = 'drain-store-busy' AND last_observed_at >= ?))`,
		now.Add(-StoreBusyHealthWindow).UnixMilli()).Scan(&badOpen)
	if err == nil && badOpen > 0 {
		return false
	}
	t := noticeTables(storeRD)
	if ok, err := tableExists(storeRD, t.Events); err != nil || !ok {
		return true
	}
	var startedSeq, endedSeq int64
	_ = storeRD.QueryRow(`SELECT COALESCE(MAX(seq), 0) FROM ` + t.Events + ` WHERE kind = 'drain.build-started'`).Scan(&startedSeq)
	_ = storeRD.QueryRow(`SELECT COALESCE(MAX(seq), 0) FROM ` + t.Events + ` WHERE kind = 'drain.loop-ended'`).Scan(&endedSeq)
	if endedSeq > startedSeq {
		return false
	}
	return true
}

func hasOpenProofAlarm(rd StateQuerier) bool {
	var cnt int
	err := rd.QueryRow(`SELECT COUNT(*) FROM alert_episodes
		WHERE state != 'resolved'
		  AND rule_id IN ('trunk-proof-lag', 'trunk-proof-stalled')`).Scan(&cnt)
	return err == nil && cnt > 0
}

// fixerRunState is what the runs table and the run.activity events say about one
// fixer item: whether a workflow run was ever staged for it, whether the newest
// run is still live, and the newest time anything observed it working.
type fixerRunState struct {
	started    bool
	live       bool
	lastState  string
	activityMs int64
}

// readFixerRunState reads the runs table and run.activity events for one fixer item.
// Query errors are returned, never folded into "not started": a failed store read
// must not look like a fixer that never started.
func readFixerRunState(rd StateQuerier, t StateTables, itemID string) (fixerRunState, error) {
	var out fixerRunState
	hasRuns, err := tableExists(rd, "runs")
	if err != nil {
		return out, err
	}
	if !hasRuns {
		return out, nil
	}
	var runCount int
	var maxStarted, maxFinished int64
	if err := rd.QueryRow(`SELECT COUNT(*), COALESCE(MAX(started_at), 0), COALESCE(MAX(finished_at), 0)
		FROM runs WHERE item_id = ?`, itemID).Scan(&runCount, &maxStarted, &maxFinished); err != nil {
		return out, err
	}
	if runCount == 0 {
		return out, nil
	}
	out.started = true
	var machineState string
	if err := rd.QueryRow(`SELECT COALESCE(machine_state, '')
		FROM runs WHERE item_id = ? ORDER BY started_at DESC, rowid DESC LIMIT 1`, itemID).Scan(&machineState); err != nil {
		return out, err
	}
	out.lastState = machineState
	switch machineState {
	case "staged", "running", "stopping":
		out.live = true
	}
	out.activityMs = maxStarted
	if maxFinished > out.activityMs {
		out.activityMs = maxFinished
	}
	if ok, err := tableExists(rd, t.Events); err != nil {
		return out, err
	} else if ok {
		var lastObserved int64
		if err := rd.QueryRow(`SELECT COALESCE(MAX(ts), 0) FROM `+t.Events+`
			WHERE kind = 'run.activity' AND json_extract(payload, '$.item_id') = ?`, itemID).Scan(&lastObserved); err != nil {
			return out, err
		}
		if lastObserved > out.activityMs {
			out.activityMs = lastObserved
		}
	}
	return out, nil
}

// isTerminalFailedRunMachineState reports whether a run's machine_state ended
// without success (failed, interrupted, or cancelled), so its fixer is stalled.
func isTerminalFailedRunMachineState(machineState string) bool {
	switch machineState {
	case "failed", "interrupted", "cancelled":
		return true
	}
	return false
}

// readTrunkStatusAndFixers reads the trunk status and the open fixer items. It
// returns an error when the items, runs, or events cannot be read, so the caller
// can escalate a real store fault instead of guessing at fixer state.
func readTrunkStatusAndFixers(rd StateQuerier, now time.Time) (string, []ActiveFixerSummary, error) {
	trunkStatus := "unproved"
	t := noticeTables(rd)
	if ok, err := tableExists(rd, t.Events); err == nil && ok {
		var outcome string
		err := rd.QueryRow(`SELECT COALESCE(json_extract(payload, '$.outcome'), '')
			FROM ` + t.Events + `
			WHERE kind = 'drain.heavy-progress'
			  AND json_extract(payload, '$.phase') = 'ended'
			ORDER BY seq DESC LIMIT 1`).Scan(&outcome)
		if err == nil {
			switch outcome {
			case "green", "red":
				trunkStatus = outcome
			}
		}
	}
	ir := currentItemTableReader()
	if ir == nil {
		return trunkStatus, nil, nil
	}
	hasItems, err := ir.HasItemsTable(rd)
	if err != nil {
		return trunkStatus, nil, err
	}
	if !hasItems {
		return trunkStatus, nil, nil
	}
	rows, err := ir.ListFixerItems(rd, true)
	if err != nil {
		return trunkStatus, nil, err
	}
	var fixers []ActiveFixerSummary
	for _, r := range rows {
		summary := ActiveFixerSummary{
			ItemID:    r.ItemID,
			State:     r.State.String,
			WaitingOn: r.WaitingOn.String,
		}
		rs, err := readFixerRunState(rd, t, r.ItemID)
		if err != nil {
			return trunkStatus, nil, err
		}
		lastActivity := r.UpdatedAt
		if rs.started {
			summary.Started = true
			if rs.activityMs > lastActivity {
				lastActivity = rs.activityMs
			}
			if isTerminalFailedRunMachineState(rs.lastState) {
				summary.Stalled = true
			}
		}
		if lastActivity > 0 {
			summary.LastActivityAt = time.UnixMilli(lastActivity).UTC().Format(time.RFC3339)
			if now.Sub(time.UnixMilli(lastActivity)) >= DefaultFixerStallAfter {
				summary.Stalled = true
			}
		}
		if r.State.String == "blocked" {
			summary.Stalled = true
		}
		fixers = append(fixers, summary)
	}
	return trunkStatus, fixers, nil
}

// ProjectTrunkStatusFixers is the exported read of the open fixer projection, so a
// store-level test outside this package can check it against a workflow-created run.
func ProjectTrunkStatusFixers(rd StateQuerier, now time.Time) ([]ActiveFixerSummary, error) {
	_, fixers, err := readTrunkStatusAndFixers(rd, now)
	return fixers, err
}

func evaluateRung1FixerHealth(watchRD, storeRD StateQuerier, c escalationCandidate, fixers []ActiveFixerSummary, fixersErr error, now time.Time) (healthy bool, escalateReason string) {
	if !isLoopHealthyForEscalation(watchRD, storeRD, now) {
		return false, "loop-unhealthy"
	}
	if fixersErr != nil {
		return false, "fixer-read-failed"
	}
	if hasOpenProofAlarm(watchRD) {
		return false, "trunk-proof-alarm"
	}
	var match *ActiveFixerSummary
	for i := range fixers {
		if fixers[i].ItemID == c.SubjectKey {
			match = &fixers[i]
			break
		}
	}
	if match == nil {
		// Check if the item exists in a blocked/faulted state or is missing.
		if ir := currentItemTableReader(); ir != nil {
			if ok, _ := ir.HasItemsTable(storeRD); ok {
				if row, exists, err := ir.GetItem(storeRD, c.SubjectKey); err == nil && exists {
					if row.State.String == "blocked" {
						return false, "fixer-blocked"
					}
					// Terminal states (landed/closed/resolved-elsewhere) resolve the alert via normal rules; keep quiet if already resolved.
					return true, ""
				}
			}
		}
		if now.Sub(time.UnixMilli(c.OpenedAt)) >= DefaultFixerStartGrace {
			return false, "fixer-start-grace-exceeded"
		}
		return true, ""
	}
	if match.State == "blocked" || match.WaitingOn != "" {
		return false, "fixer-blocked"
	}
	if !match.Started {
		if now.Sub(time.UnixMilli(c.OpenedAt)) >= DefaultFixerStartGrace {
			return false, "fixer-start-grace-exceeded"
		}
		return true, ""
	}
	if match.Stalled {
		return false, "fixer-stalled"
	}
	return true, ""
}

func extractRemedyCommand(varsJSON string, b Bundle) string {
	if varsJSON != "" && varsJSON != "{}" {
		var vars map[string]string
		if json.Unmarshal([]byte(varsJSON), &vars) == nil {
			if cmd := strings.TrimSpace(vars["remedy"]); cmd != "" {
				return cmd
			}
		}
	}
	if b.RuleID == "drain-invariant-alert" && len(b.Guidance.Do) > 0 {
		return strings.TrimSpace(b.Guidance.Do[0])
	}
	return ""
}

func buildRung3Options(c escalationCandidate, remedyCmd string) (evidence string, options []string) {
	var b Bundle
	_ = json.Unmarshal([]byte(c.BundleJSON), &b)
	evidence = strings.TrimSpace(b.Guidance.Summary)
	if evidence == "" {
		evidence = fmt.Sprintf("alert %s (%s on %s) has remained unresolved since %s",
			c.AlertID, c.RuleID, c.SubjectKey, time.UnixMilli(c.OpenedAt).UTC().Format(time.RFC3339))
	}
	if remedyCmd != "" {
		options = append(options, "Apply invariant remedy and verify state: "+remedyCmd)
	}
	options = append(options,
		fmt.Sprintf("Inspect unified briefing: %s", BriefPointerCommand),
		fmt.Sprintf("Acknowledge or settle alert %s after remediation: tillr watch settle %s --by owner --outcome fix-fault --item <item-id>", c.AlertID, c.AlertID),
	)
	return evidence, options
}

func (e Evaluator) planEscalations(rd StateQuerier, rules []Rule, now time.Time) ([]escalationTransition, error) {
	if e.Store == nil {
		return nil, nil
	}
	hasAlerts, err := tableExists(rd, "alert_episodes")
	if err != nil || !hasAlerts {
		return nil, err
	}
	escalateRules := make(map[string]bool)
	for _, r := range rules {
		if isEscalateRule(r) {
			escalateRules[r.ID] = true
		}
	}
	if len(escalateRules) == 0 {
		return nil, nil
	}
	hasRungCol, err := alertEpisodesHasColumn(rd, "escalation_rung")
	if err != nil {
		return nil, err
	}
	hasEscTo, err := alertEpisodesHasColumn(rd, "escalated_to")
	if err != nil {
		return nil, err
	}
	hasEscTable, err := tableExists(rd, "alert_escalations")
	if err != nil {
		return nil, err
	}
	hasVars, _ := alertEpisodesHasColumn(rd, "variables_json")
	hasAcked, _ := alertEpisodesHasColumn(rd, "acked_at")
	hasInv, _ := alertEpisodesHasColumn(rd, "investigated_at")
	hasTrack, _ := alertEpisodesHasColumn(rd, "tracking_item_id")
	hasSettlement, _ := alertEpisodesHasColumn(rd, "settlement_state")

	rungExpr := "0"
	if hasRungCol {
		rungExpr = "COALESCE(a.escalation_rung, 0)"
	}
	escToExpr := "''"
	if hasEscTo {
		escToExpr = "COALESCE(a.escalated_to, '')"
	}
	varsExpr := "'{}'"
	if hasVars {
		varsExpr = "COALESCE(a.variables_json, '{}')"
	}
	ackedExpr := "0"
	if hasAcked {
		ackedExpr = "COALESCE(a.acked_at, 0)"
	}
	invExpr := "0"
	if hasInv {
		invExpr = "COALESCE(a.investigated_at, 0)"
	}
	trackExpr := "''"
	if hasTrack {
		trackExpr = "COALESCE(a.tracking_item_id, '')"
	}
	rung2Expr := "0"
	if hasEscTable {
		rung2Expr = "COALESCE((SELECT ae.escalated_at FROM alert_escalations ae WHERE ae.alert_id = a.alert_id AND ae.rung = 2), 0)"
	}
	settlementClause := ""
	if hasSettlement {
		settlementClause = " AND COALESCE(NULLIF(a.settlement_state, ''), 'uninvestigated') != 'settled'"
	}

	ruleIDArgs := make([]any, 0, len(escalateRules))
	for id := range escalateRules {
		ruleIDArgs = append(ruleIDArgs, id)
	}
	ruleIDPlaceholders := "?" + strings.Repeat(",?", len(ruleIDArgs)-1)

	rows, err := rd.Query(`SELECT a.alert_id, a.rule_id, a.subject_key, a.severity,
		a.opened_at, a.last_observed_at, `+ackedExpr+`, `+invExpr+`, `+trackExpr+`,
		`+escToExpr+`, `+rungExpr+`, `+varsExpr+`, a.bundle_json, `+rung2Expr+`
		FROM alert_episodes a
		WHERE a.state != 'resolved'`+settlementClause+` AND a.rule_id IN (`+ruleIDPlaceholders+`)
		ORDER BY a.opened_at, a.alert_id`, ruleIDArgs...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var candidates []escalationCandidate
	for rows.Next() {
		var c escalationCandidate
		if err := rows.Scan(&c.AlertID, &c.RuleID, &c.SubjectKey, &c.Severity,
			&c.OpenedAt, &c.LastObservedAt, &c.AckedAt, &c.InvestigatedAt, &c.TrackingItemID,
			&c.EscalatedTo, &c.EscalationRung, &c.VarsJSON, &c.BundleJSON, &c.Rung2At); err != nil {
			return nil, err
		}
		if !escalateRules[c.RuleID] {
			continue
		}
		if c.EscalatedTo == "owner" && c.EscalationRung >= 3 {
			continue
		}
		candidates = append(candidates, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(candidates) == 0 {
		return nil, nil
	}

	whaleAttached := e.isWhaleAttached(rd)

	buildTransitions := func(storeRD StateQuerier) []escalationTransition {
		trunkStatus, fixers, fixersErr := readTrunkStatusAndFixers(storeRD, now)
		var transitions []escalationTransition
		for _, c := range candidates {
			var b Bundle
			_ = json.Unmarshal([]byte(c.BundleJSON), &b)
			remedyCmd := extractRemedyCommand(c.VarsJSON, b)

			currentRung := c.EscalationRung
			if currentRung == 0 && c.EscalatedTo == "operator-session" {
				currentRung = 2
			}

			// Check Rung 3 promotion first if already past the wall-clock bound.
			bound := ownerBoundForRule(c.RuleID)
			anchor := c.Rung2At
			if anchor == 0 {
				anchor = c.OpenedAt
			}
			zeroProgress := c.AckedAt == 0 && c.InvestigatedAt == 0
			if currentRung == 1 {
				// At Rung 1, a healthy fixer making progress is NOT zero progress.
				healthy, _ := evaluateRung1FixerHealth(rd, storeRD, c, fixers, fixersErr, now)
				if healthy {
					zeroProgress = false
				}
			}
			if currentRung >= 2 && now.Sub(time.UnixMilli(anchor)) >= bound && (!whaleAttached || zeroProgress) {
				reason := "whale-escalation-bound-exceeded"
				if isLoopDownRule(c.RuleID) {
					reason = "loop-down-owner-bound-exceeded"
				} else if isTrunkRedRule(c.RuleID) {
					reason = "trunk-red-owner-bound-exceeded"
				}
				if !whaleAttached {
					reason += ":no-whale-attached"
				} else {
					reason += ":zero-progress"
				}
				evidence, options := buildRung3Options(c, remedyCmd)
				transitions = append(transitions, escalationTransition{
					Candidate:    c,
					TargetRung:   3,
					EscalatedTo:  "owner",
					Reason:       reason,
					TrunkStatus:  trunkStatus,
					ActiveFixers: fixers,
					RemedyCmd:    remedyCmd,
					Evidence:     evidence,
					Options:      options,
				})
				continue
			}

			if currentRung == 0 {
				if c.RuleID == "drain-trunk-fixer-filed" {
					if healthy, reason := evaluateRung1FixerHealth(rd, storeRD, c, fixers, fixersErr, now); healthy {
						transitions = append(transitions, escalationTransition{
							Candidate:    c,
							TargetRung:   1,
							EscalatedTo:  "",
							Reason:       "rung1-express-fixer",
							TrunkStatus:  trunkStatus,
							ActiveFixers: fixers,
						})
						continue
					} else {
						transitions = append(transitions, escalationTransition{
							Candidate:    c,
							TargetRung:   2,
							EscalatedTo:  "operator-session",
							Reason:       reason,
							TrunkStatus:  trunkStatus,
							ActiveFixers: fixers,
							RemedyCmd:    remedyCmd,
						})
						continue
					}
				}
				reason := "escalate-meta-alarm"
				if c.RuleID == "trunk-proof-lag" || c.RuleID == "trunk-proof-stalled" {
					reason = "trunk-proof-alarm"
				}
				transitions = append(transitions, escalationTransition{
					Candidate:    c,
					TargetRung:   2,
					EscalatedTo:  "operator-session",
					Reason:       reason,
					TrunkStatus:  trunkStatus,
					ActiveFixers: fixers,
					RemedyCmd:    remedyCmd,
				})
				continue
			}

			if currentRung == 1 && c.RuleID == "drain-trunk-fixer-filed" {
				if healthy, reason := evaluateRung1FixerHealth(rd, storeRD, c, fixers, fixersErr, now); !healthy {
					transitions = append(transitions, escalationTransition{
						Candidate:    c,
						TargetRung:   2,
						EscalatedTo:  "operator-session",
						Reason:       reason,
						TrunkStatus:  trunkStatus,
						ActiveFixers: fixers,
						RemedyCmd:    remedyCmd,
					})
				}
			}
		}
		return transitions
	}

	if e.State != nil && e.Store != nil {
		var transitions []escalationTransition
		if err := e.Store.ReadTx(context.Background(), func(srd *store.Reader) error {
			transitions = buildTransitions(srd)
			return nil
		}); err != nil {
			return nil, err
		}
		return transitions, nil
	}
	return buildTransitions(rd), nil
}

func (e Evaluator) applyEscalationsTx(tx StateWriter, rules []Rule, now time.Time) ([]notify.OwnerEscalationNotice, error) {
	transitions, err := e.planEscalations(tx, rules, now)
	if err != nil || len(transitions) == 0 {
		return nil, err
	}
	hasEscTable, err := tableExists(tx, "alert_escalations")
	if err != nil {
		return nil, err
	}
	if !hasEscTable {
		if _, err := tx.Exec(alertEscalationsDDL); err != nil {
			return nil, err
		}
	}
	hasRungCol, _ := alertEpisodesHasColumn(tx, "escalation_rung")
	hasReasonCol, _ := alertEpisodesHasColumn(tx, "escalation_reason")
	hasEscTo, _ := alertEpisodesHasColumn(tx, "escalated_to")

	var ownerNotices []notify.OwnerEscalationNotice
	nowMs := now.UnixMilli()

	for _, tr := range transitions {
		res, err := tx.Exec(`INSERT OR IGNORE INTO alert_escalations (alert_id, rung, escalated_to, reason, escalated_at) VALUES (?, ?, ?, ?, ?)`,
			tr.Candidate.AlertID, tr.TargetRung, tr.EscalatedTo, tr.Reason, nowMs)
		if err != nil {
			return nil, err
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return nil, err
		}
		if affected == 0 {
			// Idempotent: this (alert_id, rung) transition was already recorded in this episode.
			continue
		}

		var b Bundle
		_ = json.Unmarshal([]byte(tr.Candidate.BundleJSON), &b)
		b.RuleID = tr.Candidate.RuleID
		b.Subject = tr.Candidate.SubjectKey
		b.Severity = tr.Candidate.Severity
		b.Escalation = &EscalationPayload{
			EscalationRung: tr.TargetRung,
			AlertID:        tr.Candidate.AlertID,
			RuleID:         tr.Candidate.RuleID,
			Reason:         tr.Reason,
			EscalatedTo:    tr.EscalatedTo,
			TrunkStatus:    tr.TrunkStatus,
			ActiveFixers:   tr.ActiveFixers,
			RemedyCommand:  tr.RemedyCmd,
			BriefCommand:   BriefPointerCommand,
			Evidence:       tr.Evidence,
			Options:        tr.Options,
		}
		bundleBytes, err := b.encode()
		if err != nil {
			return nil, err
		}

		sets := []string{"bundle_json = ?"}
		args := []any{string(bundleBytes)}
		if hasRungCol {
			sets = append(sets, "escalation_rung = ?")
			args = append(args, tr.TargetRung)
		}
		if hasReasonCol {
			sets = append(sets, "escalation_reason = ?")
			args = append(args, tr.Reason)
		}
		if hasEscTo && tr.EscalatedTo != "" {
			sets = append(sets, "escalated_to = ?")
			args = append(args, tr.EscalatedTo)
		}
		args = append(args, tr.Candidate.AlertID)
		if _, err := tx.Exec(`UPDATE alert_episodes SET `+strings.Join(sets, ", ")+` WHERE alert_id = ?`, args...); err != nil {
			return nil, err
		}

		if tr.TargetRung >= 2 {
			payload := map[string]any{
				"alert_id":        tr.Candidate.AlertID,
				"rule_id":         tr.Candidate.RuleID,
				"rung":            tr.TargetRung,
				"escalation_rung": tr.TargetRung,
				"escalated_to":    tr.EscalatedTo,
				"reason":          tr.Reason,
				"trunk_status":    tr.TrunkStatus,
				"active_fixers":   tr.ActiveFixers,
				"remedy_command":  tr.RemedyCmd,
				"brief_command":   BriefPointerCommand,
			}
			if tr.TargetRung == 3 {
				payload["evidence"] = tr.Evidence
				payload["options"] = tr.Options
			}
			if err := appendAlert(tx, tr.Candidate.AlertID, escalatedKind, now, payload); err != nil {
				return nil, err
			}
		}

		if tr.TargetRung == 3 {
			ownerNotices = append(ownerNotices, notify.OwnerEscalationNotice{
				AlertID:  tr.Candidate.AlertID,
				RuleID:   tr.Candidate.RuleID,
				Subject:  tr.Candidate.SubjectKey,
				Reason:   tr.Reason,
				Evidence: tr.Evidence,
				Options:  tr.Options,
				ItemID:   tr.Candidate.TrackingItemID,
				AtMS:     nowMs,
			})
		}
	}
	return ownerNotices, nil
}

func (e Evaluator) dispatchOwnerNotices(ctx context.Context, notices []notify.OwnerEscalationNotice) error {
	for _, n := range notices {
		if e.OwnerNotifier != nil {
			if err := e.OwnerNotifier(ctx, n); err != nil {
				return err
			}
			continue
		}
		if e.Store != nil {
			if err := notify.DispatchOwnerEscalation(ctx, e.Store.Path(), n); err != nil {
				return err
			}
		}
	}
	return nil
}

func (e Evaluator) scopeRulesForStore(ctx context.Context, rules []Rule) ([]Rule, error) {
	if e.Store == nil {
		return rules, nil
	}
	var charterName string
	if err := e.Store.ReadTx(ctx, func(rd *store.Reader) error {
		charterName = charterNameForReaderWith(rd, e.cache)
		return nil
	}); err != nil {
		return nil, err
	}
	return rulesInCharterScope(rules, charterName), nil
}

func (e Evaluator) applyEscalationsDeferred(ctx context.Context, tx StateWriter, rules []Rule, now time.Time) (func(), error) {
	if e.Store == nil {
		return nil, nil
	}
	notices, err := e.applyEscalationsTx(tx, rules, now)
	if err != nil {
		return nil, err
	}
	if len(notices) == 0 {
		return nil, nil
	}
	return func() {
		_ = e.dispatchOwnerNotices(ctx, notices)
	}, nil
}

func resetEscalationOnReopen(tx StateWriter, alertID string) error {
	if ok, err := tableExists(tx, "alert_escalations"); err != nil {
		return err
	} else if ok {
		if _, err := tx.Exec(`DELETE FROM alert_escalations WHERE alert_id = ?`, alertID); err != nil {
			return err
		}
	}
	return nil
}

func appendEscalationResetSets(rd StateQuerier, sets []string) ([]string, error) {
	if ok, err := alertEpisodesHasColumn(rd, "escalation_rung"); err != nil {
		return nil, err
	} else if ok {
		sets = append(sets, "escalation_rung=0")
	}
	if ok, err := alertEpisodesHasColumn(rd, "escalation_reason"); err != nil {
		return nil, err
	} else if ok {
		sets = append(sets, "escalation_reason=NULL")
	}
	return sets, nil
}

// EscalateStoreItemToOwner is the *store.Tx wrapper for EscalateItemToOwner.
func EscalateStoreItemToOwner(ctx context.Context, tx *store.Tx, itemID, ruleID, reason, evidence string, options []string, now time.Time) (string, bool, error) {
	return EscalateItemToOwner(ctx, storeWriter(tx), itemID, ruleID, reason, evidence, options, now)
}

// EscalateItemToOwner idempotently records a Rung 3 owner escalation for a
// direct owner-only obstacle (D-OD13 obstacle-access or OBSTACLE: owner after
// NEXT-ACTOR: owner) inside tx.
func EscalateItemToOwner(ctx context.Context, tx StateWriter, itemID, ruleID, reason, evidence string, options []string, now time.Time) (alertID string, promoted bool, err error) {
	if strings.TrimSpace(itemID) == "" {
		return "", false, errors.New("watch: EscalateItemToOwner requires itemID")
	}
	if strings.TrimSpace(ruleID) == "" {
		ruleID = "drain-obstacle-hold"
	}
	hasAlerts, err := tableExists(tx, "alert_episodes")
	if err != nil || !hasAlerts {
		return "", false, err
	}
	hasEscTable, err := tableExists(tx, "alert_escalations")
	if err != nil {
		return "", false, err
	}
	if !hasEscTable {
		if _, err := tx.Exec(alertEscalationsDDL); err != nil {
			return "", false, err
		}
	}

	notice := notify.OwnerEscalationNotice{
		RuleID:   ruleID,
		Subject:  itemID,
		Reason:   reason,
		Evidence: evidence,
		Options:  options,
		ItemID:   itemID,
		AtMS:     now.UnixMilli(),
	}
	if err := notify.ValidateOwnerEscalationNotice(notice); err != nil {
		return "", false, err
	}

	// Reuse an existing non-resolved episode for (ruleID, itemID), or create one.
	var epState string
	err = tx.QueryRow(`SELECT alert_id, state FROM alert_episodes WHERE rule_id = ? AND subject_key = ? AND state != 'resolved' LIMIT 1`,
		ruleID, itemID).Scan(&alertID, &epState)
	if errors.Is(err, sql.ErrNoRows) {
		var maxNum int64
		_ = tx.QueryRow(`SELECT COALESCE(MAX(episode_num), 0) FROM alert_episodes WHERE rule_id = ? AND subject_key = ?`, ruleID, itemID).Scan(&maxNum)
		alertID, err = newAlertID()
		if err != nil {
			return "", false, err
		}
		headSeq, _ := stateHeadSeq(tx)
		nowMs := now.UnixMilli()
		b := Bundle{
			RuleID:   ruleID,
			Subject:  itemID,
			Severity: "high",
			Guidance: bundleGuidance{
				Summary: evidence,
				Do:      options,
			},
			Escalation: &EscalationPayload{
				EscalationRung: 3,
				AlertID:        alertID,
				RuleID:         ruleID,
				Reason:         reason,
				EscalatedTo:    "owner",
				BriefCommand:   BriefPointerCommand,
				Evidence:       evidence,
				Options:        options,
			},
		}
		bundleBytes, err := b.encode()
		if err != nil {
			return "", false, err
		}
		if _, err := tx.Exec(`INSERT INTO alert_episodes
			(alert_id, rule_id, subject_key, episode_num, state, severity, condition_fingerprint, opened_seq, opened_at, last_observed_seq, last_observed_at, observation_count, bundle_json, tracking_item_id, escalated_to, escalation_rung, escalation_reason)
			VALUES (?, ?, ?, ?, 'open', 'high', ?, ?, ?, ?, ?, 1, ?, ?, 'owner', 3, ?)`,
			alertID, ruleID, itemID, maxNum+1, reason, headSeq, nowMs, headSeq, nowMs, string(bundleBytes), itemID, reason); err != nil {
			return "", false, err
		}
	} else if err != nil {
		return "", false, err
	}

	res, err := tx.Exec(`INSERT OR IGNORE INTO alert_escalations (alert_id, rung, escalated_to, reason, escalated_at) VALUES (?, 3, 'owner', ?, ?)`,
		alertID, reason, now.UnixMilli())
	if err != nil {
		return "", false, err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return "", false, err
	}
	if affected == 0 {
		return alertID, false, nil
	}

	hasRungCol, _ := alertEpisodesHasColumn(tx, "escalation_rung")
	hasReasonCol, _ := alertEpisodesHasColumn(tx, "escalation_reason")
	sets := []string{"escalated_to = 'owner'", "tracking_item_id = ?"}
	args := []any{itemID}
	if hasRungCol {
		sets = append(sets, "escalation_rung = 3")
	}
	if hasReasonCol {
		sets = append(sets, "escalation_reason = ?")
		args = append(args, reason)
	}
	args = append(args, alertID)
	if _, err := tx.Exec(`UPDATE alert_episodes SET `+strings.Join(sets, ", ")+` WHERE alert_id = ?`, args...); err != nil {
		return "", false, err
	}

	if err := appendAlert(tx, alertID, escalatedKind, now, map[string]any{
		"alert_id":        alertID,
		"rule_id":         ruleID,
		"item_id":         itemID,
		"rung":            3,
		"escalation_rung": 3,
		"escalated_to":    "owner",
		"reason":          reason,
		"evidence":        evidence,
		"options":         options,
	}); err != nil {
		return "", false, err
	}
	return alertID, true, nil
}

// PromoteAutoItemConsumerEscalation idempotently promotes an open auto-item
// episode to Rung 2 escalate on operator-session with a concrete D-OD8 remedy
// command when running inside a consumer repository without tillr source.
func (e Evaluator) PromoteAutoItemConsumerEscalation(ctx context.Context, alertID, reason, remedyCmd string) (bool, error) {
	if strings.TrimSpace(alertID) == "" {
		return false, errors.New("watch: PromoteAutoItemConsumerEscalation requires alertID")
	}
	if strings.TrimSpace(reason) == "" {
		return false, errors.New("watch: PromoteAutoItemConsumerEscalation requires reason")
	}
	if strings.TrimSpace(remedyCmd) == "" {
		return false, errors.New("watch: PromoteAutoItemConsumerEscalation requires remedyCmd")
	}
	ws := e.watchState()
	if ws == nil {
		return false, errors.New("watch: Evaluator requires Store or State")
	}
	var promoted bool
	err := ws.WriteState(ctx, func(tx StateWriter) error {
		hasEscTable, err := tableExists(tx, "alert_escalations")
		if err != nil {
			return err
		}
		if !hasEscTable {
			if _, err := tx.Exec(alertEscalationsDDL); err != nil {
				return err
			}
		}
		var ruleID, subjectKey, severity, bundleRaw string
		if err := tx.QueryRow(`SELECT rule_id, subject_key, severity, bundle_json FROM alert_episodes WHERE alert_id = ?`, alertID).
			Scan(&ruleID, &subjectKey, &severity, &bundleRaw); err != nil {
			return err
		}
		now := e.now()
		nowMs := now.UnixMilli()
		res, err := tx.Exec(`INSERT OR IGNORE INTO alert_escalations (alert_id, rung, escalated_to, reason, escalated_at) VALUES (?, 2, 'operator-session', ?, ?)`,
			alertID, reason, nowMs)
		if err != nil {
			return err
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if affected == 0 {
			return nil
		}
		promoted = true

		var b Bundle
		if bundleRaw != "" {
			_ = json.Unmarshal([]byte(bundleRaw), &b)
		}
		b.RuleID = ruleID
		b.Subject = subjectKey
		b.Severity = severity
		b.Escalation = &EscalationPayload{
			EscalationRung: 2,
			AlertID:        alertID,
			RuleID:         ruleID,
			Reason:         reason,
			EscalatedTo:    "operator-session",
			RemedyCommand:  remedyCmd,
			BriefCommand:   BriefPointerCommand,
		}
		b.Triage = &TriageHeader{
			Outcome:      "escalated",
			EscalatedTo:  "operator-session",
			Finding:      reason,
			ActionNeeded: remedyCmd,
		}
		bundleBytes, err := b.encode()
		if err != nil {
			return err
		}

		hasRungCol, _ := alertEpisodesHasColumn(tx, "escalation_rung")
		hasReasonCol, _ := alertEpisodesHasColumn(tx, "escalation_reason")
		hasEscTo, _ := alertEpisodesHasColumn(tx, "escalated_to")
		hasTriage, _ := hasTriageColumns(tx)
		hasActive, _ := alertEpisodesHasColumn(tx, "active_triage_run_id")

		sets := []string{"bundle_json = ?"}
		args := []any{string(bundleBytes)}
		if hasRungCol {
			sets = append(sets, "escalation_rung = 2")
		}
		if hasReasonCol {
			sets = append(sets, "escalation_reason = ?")
			args = append(args, reason)
		}
		if hasEscTo {
			sets = append(sets, "escalated_to = 'operator-session'")
		}
		if hasTriage {
			sets = append(sets,
				"triage_state = 'escalated'",
				"triage_outcome = 'escalated'",
				"triage_finding = ?",
				"triage_action_needed = ?",
				"triaged_at = ?",
			)
			args = append(args, reason, remedyCmd, nowMs)
		}
		if hasActive {
			sets = append(sets, "active_triage_run_id = NULL")
		}
		args = append(args, alertID)
		if _, err := tx.Exec(`UPDATE alert_episodes SET `+strings.Join(sets, ", ")+` WHERE alert_id = ?`, args...); err != nil {
			return err
		}

		return appendAlert(tx, alertID, escalatedKind, now, map[string]any{
			"alert_id":        alertID,
			"rule_id":         ruleID,
			"subject_key":     subjectKey,
			"rung":            2,
			"escalation_rung": 2,
			"escalated_to":    "operator-session",
			"reason":          reason,
			"remedy_command":  remedyCmd,
			"brief_command":   BriefPointerCommand,
		})
	})
	return promoted, err
}
