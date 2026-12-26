package watch

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// DefaultUnsettledRemindAfter is the default interval after which an unsettled
// alert routed or escalated to the operating session is re-emitted by wait.
const DefaultUnsettledRemindAfter = 15 * time.Minute

// Notice's Seq refers to the latest opening or reopening, not the fact that caused it.
type Notice struct {
	Seq     int64
	AlertID string
	Bundle  Bundle
}

// UnsettledReminder is a due reminder for an unsettled episode routed or
// escalated to the operating session.
type UnsettledReminder struct {
	AlertID      string
	RuleID       string
	Subject      string
	State        string
	Severity     string
	Settlement   string
	UnsettledFor string
	Bundle       Bundle
}

// Pending returns pending alerts for owner in notice sequence order.
func (e Evaluator) Pending(ctx context.Context, owner string) ([]Notice, error) {
	if e.watchState() == nil {
		if e.Source == nil {
			return nil, fmt.Errorf("watch: Evaluator requires Store or Source")
		}
		return e.mem.pending(owner, e.Rules)
	}
	// Preserve file-rule routing for initial openings. Reopenings are new
	// notices routed by the effective rules, independent of eligibility.
	triageAccepting := e.triageAccepting()
	fileMatched := rulesForOwnerWithFallback(owner, e.Rules, triageAccepting)
	triageOwner := isTriageOwner(owner)
	acceptsEscalations := ownerAcceptsEscalations(owner)
	var notices []Notice
	err := e.watchState().ReadState(ctx, func(rawRd StateReader) error {
		rd := withSchemaCache(rawRd, e.cache)
		t := noticeTables(rd)
		hasSettlement, err := alertEpisodesHasColumn(rd, "settlement_state")
		if err != nil {
			return err
		}
		hasActiveTriage, err := alertEpisodesHasColumn(rd, "active_triage_run_id")
		if err != nil {
			return err
		}
		hasEscalated, err := alertEpisodesHasColumn(rd, "escalated_to")
		if err != nil {
			return err
		}
		hasTriageState, err := alertEpisodesHasColumn(rd, "triage_state")
		if err != nil {
			return err
		}
		hasEscalationRung, err := alertEpisodesHasColumn(rd, "escalation_rung")
		if err != nil {
			return err
		}
		hasQuietWake, err := alertEpisodesHasColumn(rd, "quiet_wake_cause")
		if err != nil {
			return err
		}
		hasTracking, err := alertEpisodesHasColumn(rd, "tracking_item_id")
		if err != nil {
			return err
		}
		settlementExpr := "'uninvestigated'"
		if hasSettlement {
			settlementExpr = "COALESCE(NULLIF(a.settlement_state, ''), 'uninvestigated')"
		}
		activeTriageExpr := "''"
		if hasActiveTriage {
			activeTriageExpr = "COALESCE(a.active_triage_run_id, '')"
		}
		escalatedExpr := "''"
		if hasEscalated {
			escalatedExpr = "COALESCE(a.escalated_to, '')"
		}
		triageStateExpr := "'untriaged'"
		if hasTriageState {
			triageStateExpr = "COALESCE(NULLIF(a.triage_state, ''), 'untriaged')"
		}
		rungExpr := "0"
		if hasEscalationRung {
			rungExpr = "COALESCE(a.escalation_rung, 0)"
		}
		quietWakeExpr := "''"
		if hasQuietWake {
			quietWakeExpr = "COALESCE(a.quiet_wake_cause, '')"
		}
		trackingExpr := "''"
		if hasTracking {
			trackingExpr = "COALESCE(a.tracking_item_id, '')"
		}
		rows, err := rd.Query(`WITH latest_notice AS (
      SELECT n.object_id AS alert_id, MAX(n.seq) AS seq
      FROM `+t.Events+` n
      WHERE n.kind IN (?,?,?)
        AND n.seq > COALESCE((SELECT seen_seq FROM `+t.Delivery+` WHERE owner_handle=?),0)
        AND n.object_id IS NOT NULL
      GROUP BY n.object_id
   )
   SELECT v.seq,v.kind,a.alert_id,a.rule_id,a.state,`+settlementExpr+`,`+activeTriageExpr+`,`+escalatedExpr+`,`+triageStateExpr+`,`+rungExpr+`,`+quietWakeExpr+`,`+trackingExpr+`,a.bundle_json
   FROM latest_notice m
   JOIN alert_episodes a ON a.alert_id=m.alert_id
   JOIN `+t.Events+` v ON v.seq=m.seq
   ORDER BY v.seq`, openedKind, reopenedKind, escalatedKind, owner)
		if err != nil {
			return err
		}
		defer rows.Close()
		type pendingCandidate struct {
			notice         Notice
			kind           string
			ruleID         string
			epState        string
			settlement     string
			activeRun      string
			escalatedTo    string
			triageState    string
			escalationRung int
			quietWakeCause string
			trackingItemID string
		}
		var cands []pendingCandidate
		var effectiveMatched map[string]bool
		var quietWakeMatched map[string]bool
		for rows.Next() {
			var c pendingCandidate
			var bundle []byte
			if err := rows.Scan(&c.notice.Seq, &c.kind, &c.notice.AlertID, &c.ruleID, &c.epState, &c.settlement, &c.activeRun, &c.escalatedTo, &c.triageState, &c.escalationRung, &c.quietWakeCause, &c.trackingItemID, &bundle); err != nil {
				return err
			}
			bundleDecoded := false
			if c.kind == escalatedKind {
				ownerEscalation := c.escalatedTo == "owner" && (owner == "operator-session" || owner == "owner")
				if !acceptsEscalations || (c.escalatedTo == "owner" && !ownerEscalation) || (c.escalationRung == 1 && c.escalatedTo == "") {
					continue
				}
				if err := json.Unmarshal(bundle, &c.notice.Bundle); err != nil {
					return err
				}
				bundleDecoded = true
				triageFailed := c.notice.Bundle.Triage != nil && c.notice.Bundle.Triage.Outcome == "triage-failed"
				// A historical triage-failed event must not wake the owner for
				// a resolved episode. Successful explicit escalations can still
				// request review of a resolved alert, while ordinary rung >= 2
				// escalations retain their stricter live-open requirement.
				if c.settlement == "settled" || (c.epState != "open" && (triageFailed || c.escalationRung >= 2)) {
					continue
				}
				if c.escalationRung >= 2 && !ownerEscalation && !receiverMatchesOwner(c.escalatedTo, owner) {
					continue
				}
			} else {
				if triageOwner {
					if c.triageState != "untriaged" || c.settlement == "settled" || c.activeRun != "" || c.escalatedTo != "" {
						continue
					}
					if c.epState != "open" && !(c.epState == "resolved" && c.settlement == "uninvestigated") {
						continue
					}
				} else {
					if c.epState != "open" || c.settlement == "settled" || c.activeRun != "" || c.escalatedTo == "owner" || (c.escalationRung == 1 && c.escalatedTo == "") {
						continue
					}
				}
				matched := fileMatched
				if c.kind == reopenedKind {
					if c.quietWakeCause != "" && !triageOwner {
						if quietWakeMatched == nil {
							rules, err := ReadEffectiveRules(rd, e.Rules)
							if err != nil {
								return err
							}
							quietWakeMatched = rulesForOwnerWithFallback(owner, rules, false)
						}
						matched = quietWakeMatched
					} else {
						if effectiveMatched == nil {
							rules, err := ReadEffectiveRules(rd, e.Rules)
							if err != nil {
								return err
							}
							effectiveMatched = rulesForOwnerWithFallback(owner, rules, triageAccepting)
						}
						matched = effectiveMatched
					}
				}
				if !matched[c.ruleID] {
					continue
				}
			}
			if !bundleDecoded {
				if err := json.Unmarshal(bundle, &c.notice.Bundle); err != nil {
					return err
				}
			}
			cands = append(cands, c)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		rows.Close()

		qCfg := e.quietConfig()
		hasItems := false
		if e.Store != nil && !triageOwner && len(cands) > 0 {
			hasItems, err = qCfg.hasItemsTable(rd)
			if err != nil {
				return err
			}
		}
		now := e.now()
		for _, c := range cands {
			if !triageOwner && c.kind != escalatedKind && c.settlement == "investigated" && hasItems {
				govItemID, err := governingFixItemID(rd, c.notice.AlertID, c.trackingItemID)
				if err != nil {
					return err
				}
				if govItemID != "" {
					qItem, activeLease, lastActivityAt, err := qCfg.readItemInfo(rd, govItemID, now)
					if err != nil {
						return err
					}
					if qItem.ItemID != "" {
						dec := evaluateItemQuietState(qItem, activeLease, lastActivityAt, QuietEpisode{
							AlertID:         c.notice.AlertID,
							State:           c.epState,
							SettlementState: c.settlement,
							QuietWakeCause:  c.quietWakeCause,
							ConditionFiring: c.epState == "open",
						}, now, qCfg)
						if dec.QuietActive {
							continue
						}
					}
				}
			}
			notices = append(notices, c.notice)
		}
		return nil
	})
	return notices, err
}

func isTriageOwner(owner string) bool {
	return owner == "tillr-triage" || owner == "triage"
}

func ownerAcceptsEscalations(owner string) bool {
	return !isTriageOwner(owner)
}

func receiverMatchesOwner(receiver, owner string) bool {
	switch {
	case receiver == "*":
		return true
	case receiver != "" && receiver == owner && !isBuiltinReceiver(receiver):
		return true
	case isTriageOwner(owner):
		return receiver == "triage"
	case owner == "operator-session":
		return receiver == "operator-session" || receiver == "foreground"
	default:
		return receiver == "foreground"
	}
}

func isBuiltinReceiver(receiver string) bool {
	switch receiver {
	case "foreground", "subscribers", "triage", "operator-session":
		return true
	}
	return false
}

func rulesForOwner(owner string, rules []Rule) map[string]bool {
	matched := map[string]bool{}
	for _, r := range rules {
		if receiverMatchesOwner(r.Delivery.EffectiveReceiver(), owner) {
			matched[r.ID] = true
		}
	}
	return matched
}

// Seen confirms a printed cursor without changing alert state.
func (e Evaluator) Seen(ctx context.Context, owner string, seq int64) error {
	if e.watchState() == nil {
		if e.Source == nil {
			return fmt.Errorf("watch: Evaluator requires Store or Source")
		}
		return e.mem.seen(owner, seq)
	}
	return e.watchState().WriteState(ctx, func(tx StateWriter) error {
		t := noticeTables(tx)
		var shown, seen int64
		err := tx.QueryRow(`SELECT shown_seq,seen_seq FROM `+t.Delivery+` WHERE owner_handle=?`, owner).Scan(&shown, &seen)
		if err != nil && err != sql.ErrNoRows {
			return err
		}
		if seq > shown {
			return fmt.Errorf("seen cursor %d exceeds shown_seq %d for %q", seq, shown, owner)
		}
		if seq < 0 {
			return fmt.Errorf("seen cursor must be nonnegative")
		}
		if seq > seen {
			if _, err := tx.Exec(`UPDATE `+t.Delivery+` SET seen_seq=? WHERE owner_handle=?`, seq, owner); err != nil {
				return err
			}
			seen = seq
		}
		return retireConfirmedAgentWatches(tx, owner, seen, e.now())
	})
}

// ConfirmWaitCursor confirms a wait --seen-through cursor without failing when
// seq exceeds shown_seq (for example after a reminder-only wake or quiet timeout
// whose re-arm line carried the latest store seq). Any non-negative cursor is
// accepted; seen_seq advances at most to shown_seq so unshown notices are never
// skipped.
func (e Evaluator) ConfirmWaitCursor(ctx context.Context, owner string, seq int64) error {
	if seq < 0 {
		return fmt.Errorf("seen cursor must be nonnegative")
	}
	if e.watchState() == nil {
		if e.Source == nil {
			return fmt.Errorf("watch: Evaluator requires Store or Source")
		}
		return e.mem.confirmWaitCursor(owner, seq)
	}
	return e.watchState().WriteState(ctx, func(tx StateWriter) error {
		t := noticeTables(tx)
		var shown, seen int64
		err := tx.QueryRow(`SELECT shown_seq,seen_seq FROM `+t.Delivery+` WHERE owner_handle=?`, owner).Scan(&shown, &seen)
		if err != nil && err != sql.ErrNoRows {
			return err
		}
		target := min(seq, shown)
		if target > seen {
			if _, err := tx.Exec(`UPDATE `+t.Delivery+` SET seen_seq=? WHERE owner_handle=?`, target, owner); err != nil {
				return err
			}
			seen = target
		}
		return retireConfirmedAgentWatches(tx, owner, seen, e.now())
	})
}

// RearmCursor returns the max of owner's seen_seq, shown_seq, and the latest
// event seq in the watch backend so re-arm commands always carry a current
// --seen-through cursor.
func (e Evaluator) RearmCursor(ctx context.Context, owner string) (int64, error) {
	if e.watchState() == nil {
		if e.Source == nil {
			return 0, fmt.Errorf("watch: Evaluator requires Store or Source")
		}
		return e.mem.rearmCursor(owner), nil
	}
	var best int64
	err := e.watchState().ReadState(ctx, func(rd StateReader) error {
		t := noticeTables(rd)
		var shown, seen int64
		if err := rd.QueryRow(`SELECT shown_seq,seen_seq FROM `+t.Delivery+` WHERE owner_handle=?`, owner).Scan(&shown, &seen); err != nil && err != sql.ErrNoRows {
			return err
		}
		var latest int64
		if err := rd.QueryRow(`SELECT COALESCE(MAX(seq), 0) FROM ` + t.Events).Scan(&latest); err != nil {
			return err
		}
		best = max(shown, seen, latest)
		return nil
	})
	return best, err
}

// Shown records successful printing, never confirmation.
func (e Evaluator) Shown(ctx context.Context, owner string, seq int64) error {
	if e.watchState() == nil {
		if e.Source == nil {
			return fmt.Errorf("watch: Evaluator requires Store or Source")
		}
		return e.mem.shown(owner, seq)
	}
	return e.watchState().WriteState(ctx, func(tx StateWriter) error {
		t := noticeTables(tx)
		_, err := tx.Exec(`INSERT INTO `+t.Delivery+`(owner_handle,shown_seq) VALUES (?,?)
   ON CONFLICT(owner_handle) DO UPDATE SET shown_seq=MAX(shown_seq,excluded.shown_seq) WHERE shown_seq<excluded.shown_seq`, owner, seq)
		return err
	})
}

func (e Evaluator) BeginWait(ctx context.Context, owner string) (time.Time, error) {
	if e.watchState() == nil {
		if e.Source == nil {
			return time.Time{}, fmt.Errorf("watch: Evaluator requires Store or Source")
		}
		return e.mem.beginWait(owner, e.now()), nil
	}
	now := e.now()
	err := e.watchState().WriteState(ctx, func(tx StateWriter) error {
		t := noticeTables(tx)
		_, err := tx.Exec(`INSERT INTO `+t.Delivery+`(owner_handle,waiting_since,last_wait_at) VALUES (?,?,?)
   ON CONFLICT(owner_handle) DO UPDATE SET waiting_since=excluded.waiting_since,last_wait_at=excluded.last_wait_at`, owner, now.UnixMilli(), now.UnixMilli())
		return err
	})
	return now, err
}

func (e Evaluator) EndWait(ctx context.Context, owner string, start time.Time) error {
	if e.watchState() == nil {
		if e.Source == nil {
			return fmt.Errorf("watch: Evaluator requires Store or Source")
		}
		e.mem.endWait(owner, start, e.now())
		return nil
	}
	return e.watchState().WriteState(ctx, func(tx StateWriter) error {
		t := noticeTables(tx)
		_, err := tx.Exec(`UPDATE `+t.Delivery+` SET waiting_since=NULL,last_wait_at=? WHERE owner_handle=? AND waiting_since=?`, e.now().UnixMilli(), owner, start.UnixMilli())
		return err
	})
}

// UnsettledReminders returns live (not resolved) unsettled episodes routed
// or escalated to the operating session whose reminder interval has elapsed.
// Episodes escalated to the owner or already pending for owner are excluded.
func (e Evaluator) UnsettledReminders(ctx context.Context, owner string, remindAfter time.Duration) ([]UnsettledReminder, error) {
	if e.watchState() == nil {
		if e.Source == nil {
			return nil, fmt.Errorf("watch: Evaluator requires Store or Source")
		}
		return nil, nil
	}
	if isTriageOwner(owner) {
		return nil, nil
	}
	if remindAfter <= 0 {
		remindAfter = DefaultUnsettledRemindAfter
	}
	now := e.now()
	var reminders []UnsettledReminder
	err := e.watchState().ReadState(ctx, func(rawRd StateReader) error {
		rd := withSchemaCache(rawRd, e.cache)
		t := noticeTables(rd)
		hasAlerts, err := tableExists(rd, "alert_episodes")
		if err != nil || !hasAlerts {
			return err
		}
		hasSettlement, err := alertEpisodesHasColumn(rd, "settlement_state")
		if err != nil || !hasSettlement {
			return err
		}
		hasEscalated, err := alertEpisodesHasColumn(rd, "escalated_to")
		if err != nil {
			return err
		}
		hasReminded, err := alertEpisodesHasColumn(rd, "last_reminded_at")
		if err != nil {
			return err
		}
		hasTriage, err := alertEpisodesHasColumn(rd, "active_triage_run_id")
		if err != nil {
			return err
		}
		hasDelivery, err := tableExists(rd, t.Delivery)
		if err != nil {
			return err
		}
		hasUnsettledAt, err := alertEpisodesHasColumn(rd, "unsettled_at")
		if err != nil {
			return err
		}
		hasTracking, err := alertEpisodesHasColumn(rd, "tracking_item_id")
		if err != nil {
			return err
		}
		hasQuietWake, err := alertEpisodesHasColumn(rd, "quiet_wake_cause")
		if err != nil {
			return err
		}
		hasEscalationRung, err := alertEpisodesHasColumn(rd, "escalation_rung")
		if err != nil {
			return err
		}
		qCfg := e.quietConfig()
		var hasItems bool
		if e.Store != nil {
			hasItems, err = qCfg.hasItemsTable(rd)
			if err != nil {
				return err
			}
		}
		// One owner-level cooldown coalesces every reminder into a batch: no
		// reminder is due until remindAfter has passed since the last batch.
		if hasDelivery {
			hasBatch, err := tableHasColumn(rd, t.Delivery, "last_reminder_batch_at")
			if err != nil {
				return err
			}
			if hasBatch {
				var lastBatch sql.NullInt64
				err := rd.QueryRow(`SELECT last_reminder_batch_at FROM `+t.Delivery+` WHERE owner_handle = ?`, owner).Scan(&lastBatch)
				if err != nil && err != sql.ErrNoRows {
					return err
				}
				if lastBatch.Valid && now.Sub(time.UnixMilli(lastBatch.Int64)) < remindAfter {
					return nil
				}
			}
		}
		rules, err := ReadEffectiveRules(rd, e.Rules)
		if err != nil {
			return err
		}
		triageAccepting := e.triageAccepting()
		effectiveMatched := rulesForOwnerWithFallback(owner, rules, triageAccepting)
		triageRules := triageRuleIDs(rules)

		escalatedExpr := "''"
		if hasEscalated {
			escalatedExpr = "COALESCE(a.escalated_to, '')"
		}
		remindedExpr := "NULL"
		if hasReminded {
			remindedExpr = "a.last_reminded_at"
		}
		triageExpr := "''"
		if hasTriage {
			triageExpr = "COALESCE(a.active_triage_run_id, '')"
		}
		unsettledExpr := "a.opened_at"
		if hasUnsettledAt {
			unsettledExpr = "COALESCE(a.unsettled_at, a.opened_at)"
		}
		trackingExpr := "''"
		if hasTracking {
			trackingExpr = "COALESCE(a.tracking_item_id, '')"
		}
		quietWakeExpr := "''"
		if hasQuietWake {
			quietWakeExpr = "COALESCE(a.quiet_wake_cause, '')"
		}
		rungExpr := "0"
		if hasEscalationRung {
			rungExpr = "COALESCE(a.escalation_rung, 0)"
		}

		query := `SELECT a.alert_id, a.rule_id, a.subject_key, a.state, a.severity,
			COALESCE(NULLIF(a.settlement_state, ''), 'uninvestigated'),
			` + unsettledExpr + `, ` + remindedExpr + `, ` + escalatedExpr + `, ` + triageExpr + `, ` + trackingExpr + `, ` + quietWakeExpr + `, ` + rungExpr + `, a.bundle_json
			FROM alert_episodes a
			WHERE a.settlement_state <> 'settled'
			AND a.state <> 'resolved'`
		var args []any
		if hasDelivery {
			query += ` AND NOT (
				(a.state = 'open' AND EXISTS (
					SELECT 1 FROM ` + t.Events + ` v
					WHERE v.object_id = a.alert_id AND v.kind IN (?, ?)
					  AND v.seq > COALESCE((SELECT seen_seq FROM ` + t.Delivery + ` WHERE owner_handle = ?), 0)
				))
				OR EXISTS (
					SELECT 1 FROM ` + t.Events + ` v
					WHERE v.object_id = a.alert_id AND v.kind = ?
					  AND v.seq > COALESCE((SELECT seen_seq FROM ` + t.Delivery + ` WHERE owner_handle = ?), 0)
				)
			)`
			args = append(args, openedKind, reopenedKind, owner, escalatedKind, owner)
		}
		query += ` ORDER BY ` + unsettledExpr + `, a.alert_id`

		rows, err := rd.Query(query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		type pendingReminder struct {
			reminder         UnsettledReminder
			trackingItemID   string
			quietWakeCause   string
			escalatedTo      string
			triageRunID      string
			escalationRung   int
			unsettledAt      int64
			remindedRecently bool
		}
		var candidates []pendingReminder
		for rows.Next() {
			var r UnsettledReminder
			var unsettledAt int64
			var lastReminded sql.NullInt64
			var escalatedTo, triageRunID, trackingItemID, quietWakeCause string
			var escalationRung int
			var bundle []byte
			if err := rows.Scan(&r.AlertID, &r.RuleID, &r.Subject, &r.State, &r.Severity, &r.Settlement,
				&unsettledAt, &lastReminded, &escalatedTo, &triageRunID, &trackingItemID, &quietWakeCause, &escalationRung, &bundle); err != nil {
				return err
			}
			if escalatedTo != "operator-session" {
				if !effectiveMatched[r.RuleID] {
					continue
				}
				// A triage-routed alert reaches this owner only as the fallback
				// for a missing triage receiver, and only while still open: a
				// run that auto-resolved it never woke anyone.
				if triageRules[r.RuleID] && r.State != "open" {
					continue
				}
			}
			if _, stepErr := Step(ctx, episodeStateFor(r.State, r.Settlement, false), EventRemind, RemindInput{
				AlertID:           r.AlertID,
				SettlementState:   r.Settlement,
				EscalatedTo:       escalatedTo,
				EscalationRung:    int64(escalationRung),
				ActiveTriageRunID: triageRunID,
				QuietActive:       false,
				ElapsedMS:         now.Sub(time.UnixMilli(unsettledAt)).Milliseconds(),
				RemindAfterMS:     remindAfter.Milliseconds(),
				RemindedRecently:  remindedRecently(lastReminded, now, remindAfter),
			}, episodeHandlers{}); stepErr != nil {
				continue
			}
			if len(bundle) > 0 {
				if err := json.Unmarshal(bundle, &r.Bundle); err != nil {
					return err
				}
			}
			r.UnsettledFor = formatDurationCompact(now.Sub(time.UnixMilli(unsettledAt)))
			candidates = append(candidates, pendingReminder{
				reminder:         r,
				remindedRecently: remindedRecently(lastReminded, now, remindAfter),
				trackingItemID:   trackingItemID,
				quietWakeCause:   quietWakeCause,
				escalatedTo:      escalatedTo,
				triageRunID:      triageRunID,
				escalationRung:   escalationRung,
				unsettledAt:      unsettledAt,
			})
		}
		if err := rows.Err(); err != nil {
			return err
		}
		rows.Close()
		for _, c := range candidates {
			quietActive := false
			if e.Store != nil && hasItems {
				govItemID, err := governingFixItemID(rd, c.reminder.AlertID, c.trackingItemID)
				if err != nil {
					return err
				}
				if govItemID != "" {
					qItem, activeLease, lastActivityAt, err := qCfg.readItemInfo(rd, govItemID, now)
					if err != nil {
						return err
					}
					if qItem.ItemID != "" {
						dec := evaluateItemQuietState(qItem, activeLease, lastActivityAt, QuietEpisode{
							AlertID:         c.reminder.AlertID,
							State:           c.reminder.State,
							SettlementState: c.reminder.Settlement,
							QuietWakeCause:  c.quietWakeCause,
							ConditionFiring: c.reminder.State == "open",
						}, now, qCfg)
						quietActive = dec.QuietActive
					}
				}
			}
			if _, stepErr := Step(ctx, episodeStateFor(c.reminder.State, c.reminder.Settlement, quietActive), EventRemind, RemindInput{
				AlertID:           c.reminder.AlertID,
				SettlementState:   c.reminder.Settlement,
				EscalatedTo:       c.escalatedTo,
				EscalationRung:    int64(c.escalationRung),
				ActiveTriageRunID: c.triageRunID,
				QuietActive:       quietActive,
				ElapsedMS:         now.Sub(time.UnixMilli(c.unsettledAt)).Milliseconds(),
				RemindAfterMS:     remindAfter.Milliseconds(),
				RemindedRecently:  c.remindedRecently,
			}, episodeHandlers{}); stepErr != nil {
				continue
			}
			reminders = append(reminders, c.reminder)
		}
		return nil
	})
	return reminders, err
}

// remindedRecently reports whether an episode was reminded less than
// remindAfter ago, so it is not due again even if the owner-level batch
// cooldown has been lost.
func remindedRecently(lastReminded sql.NullInt64, now time.Time, remindAfter time.Duration) bool {
	return lastReminded.Valid && now.Sub(time.UnixMilli(lastReminded.Int64)) < remindAfter
}

// MarkReminded stamps last_reminded_at on the given episodes and the owner's
// last_reminder_batch_at, so no further reminder batch is due until
// unsettled_remind_after elapses again.
func (e Evaluator) MarkReminded(ctx context.Context, owner string, alertIDs []string) error {
	if len(alertIDs) == 0 || e.watchState() == nil {
		return nil
	}
	nowMs := e.now().UnixMilli()
	return e.watchState().WriteState(ctx, func(tx StateWriter) error {
		t := noticeTables(tx)
		if hasDelivery, err := tableExists(tx, t.Delivery); err != nil {
			return err
		} else if hasDelivery {
			if hasBatch, err := tableHasColumn(tx, t.Delivery, "last_reminder_batch_at"); err != nil {
				return err
			} else if hasBatch {
				if _, err := tx.Exec(`INSERT INTO `+t.Delivery+`(owner_handle,last_reminder_batch_at) VALUES (?,?)
   ON CONFLICT(owner_handle) DO UPDATE SET last_reminder_batch_at=excluded.last_reminder_batch_at`, owner, nowMs); err != nil {
					return err
				}
			}
		}
		hasReminded, err := alertEpisodesHasColumn(tx, "last_reminded_at")
		if err != nil || !hasReminded {
			return err
		}
		for _, id := range alertIDs {
			if _, err := tx.Exec(`UPDATE alert_episodes SET last_reminded_at = ? WHERE alert_id = ?`, nowMs, id); err != nil {
				return err
			}
		}
		return nil
	})
}

// ConsumerTransition is one episode transition record emitted by subscribe.
type ConsumerTransition struct {
	Seq        int64           `json:"seq"`
	Kind       string          `json:"kind"`
	Transition string          `json:"transition"`
	At         time.Time       `json:"at"`
	AlertID    string          `json:"alert_id"`
	RuleID     string          `json:"rule_id"`
	Subject    string          `json:"subject"`
	EpisodeNum int64           `json:"episode_num"`
	State      string          `json:"state"`
	Severity   string          `json:"severity"`
	Settlement string          `json:"settlement,omitempty"`
	Payload    json.RawMessage `json:"payload,omitempty"`
	Bundle     *Bundle         `json:"bundle,omitempty"`
}

// ConsumerCursor returns the last_seq cursor stored in watch_consumers for
// consumerID, or 0 if no cursor is recorded yet.
func (e Evaluator) ConsumerCursor(ctx context.Context, consumerID string) (int64, error) {
	if e.watchState() == nil {
		return 0, fmt.Errorf("watch: ConsumerCursor requires Store or State")
	}
	if consumerID == "" {
		return 0, fmt.Errorf("watch: consumer ID must not be empty")
	}
	var lastSeq int64
	err := e.watchState().ReadState(ctx, func(rd StateReader) error {
		hasConsumers, err := tableExists(rd, "watch_consumers")
		if err != nil || !hasConsumers {
			return err
		}
		err = rd.QueryRow(`SELECT COALESCE((SELECT last_seq FROM watch_consumers WHERE consumer_id = ?), 0)`, consumerID).Scan(&lastSeq)
		return err
	})
	return lastSeq, err
}

// ConsumerTransitions returns episode transitions (watch.alert.*) with seq
// strictly greater than the named consumer's stored last_seq cursor, in seq
// order.
func (e Evaluator) ConsumerTransitions(ctx context.Context, consumerID string) ([]ConsumerTransition, error) {
	if e.watchState() == nil {
		return nil, fmt.Errorf("watch: ConsumerTransitions requires Store or State")
	}
	if consumerID == "" {
		return nil, fmt.Errorf("watch: consumer ID must not be empty")
	}
	var out []ConsumerTransition
	err := e.watchState().ReadState(ctx, func(rd StateReader) error {
		t := noticeTables(rd)
		hasEvents, err := tableExists(rd, t.Events)
		if err != nil || !hasEvents {
			return err
		}
		var lastSeq int64
		hasConsumers, err := tableExists(rd, "watch_consumers")
		if err != nil {
			return err
		}
		if hasConsumers {
			if err := rd.QueryRow(`SELECT COALESCE((SELECT last_seq FROM watch_consumers WHERE consumer_id = ?), 0)`, consumerID).Scan(&lastSeq); err != nil {
				return err
			}
		}
		hasAlerts, err := tableExists(rd, "alert_episodes")
		if err != nil {
			return err
		}
		if !hasAlerts {
			rows, err := rd.Query(
				`SELECT seq, ts, kind, COALESCE(object_id, ''), payload
				 FROM `+t.Events+`
				 WHERE seq > ? AND kind LIKE 'watch.alert.%'
				 ORDER BY seq ASC`,
				lastSeq,
			)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var tr ConsumerTransition
				var tsMs int64
				var payload []byte
				if err := rows.Scan(&tr.Seq, &tsMs, &tr.Kind, &tr.AlertID, &payload); err != nil {
					return err
				}
				tr.At = time.UnixMilli(tsMs).UTC()
				tr.Transition = strings.TrimPrefix(tr.Kind, "watch.alert.")
				if len(payload) > 0 && json.Valid(payload) {
					tr.Payload = json.RawMessage(append([]byte(nil), payload...))
				}
				out = append(out, tr)
			}
			return rows.Err()
		}
		hasSettlement, err := alertEpisodesHasColumn(rd, "settlement_state")
		if err != nil {
			return err
		}
		settlementExpr := "'uninvestigated'"
		if hasSettlement {
			settlementExpr = "COALESCE(NULLIF(a.settlement_state, ''), 'uninvestigated')"
		}
		rows, err := rd.Query(
			`SELECT e.seq, e.ts, e.kind, COALESCE(e.object_id, ''), e.payload,
			        COALESCE(a.rule_id, ''), COALESCE(a.subject_key, ''), COALESCE(a.episode_num, 0),
			        COALESCE(a.state, ''), COALESCE(a.severity, ''), `+settlementExpr+`, COALESCE(a.bundle_json, '')
			 FROM `+t.Events+` e
			 LEFT JOIN alert_episodes a ON a.alert_id = e.object_id
			 WHERE e.seq > ? AND e.kind LIKE 'watch.alert.%'
			 ORDER BY e.seq ASC`,
			lastSeq,
		)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var tr ConsumerTransition
			var tsMs int64
			var payload, bundleRaw []byte
			if err := rows.Scan(
				&tr.Seq, &tsMs, &tr.Kind, &tr.AlertID, &payload,
				&tr.RuleID, &tr.Subject, &tr.EpisodeNum,
				&tr.State, &tr.Severity, &tr.Settlement, &bundleRaw,
			); err != nil {
				return err
			}
			tr.At = time.UnixMilli(tsMs).UTC()
			tr.Transition = strings.TrimPrefix(tr.Kind, "watch.alert.")
			if len(payload) > 0 && json.Valid(payload) {
				tr.Payload = json.RawMessage(append([]byte(nil), payload...))
			}
			if len(bundleRaw) > 0 {
				var b Bundle
				if err := json.Unmarshal(bundleRaw, &b); err != nil {
					return err
				}
				tr.Bundle = &b
			}
			out = append(out, tr)
		}
		return rows.Err()
	})
	return out, err
}

// AdvanceConsumer persists consumerID's last_seq cursor in watch_consumers.
func (e Evaluator) AdvanceConsumer(ctx context.Context, consumerID string, seq int64) error {
	if e.watchState() == nil {
		return fmt.Errorf("watch: AdvanceConsumer requires Store or State")
	}
	if consumerID == "" {
		return fmt.Errorf("watch: consumer ID must not be empty")
	}
	if seq < 0 {
		return fmt.Errorf("watch: consumer cursor must be nonnegative")
	}
	nowMs := e.now().UnixMilli()
	return e.watchState().WriteState(ctx, func(tx StateWriter) error {
		_, err := tx.Exec(
			`INSERT INTO watch_consumers(consumer_id, last_seq, updated_at)
			 VALUES (?, ?, ?)
			 ON CONFLICT(consumer_id) DO UPDATE SET
			     last_seq = MAX(watch_consumers.last_seq, excluded.last_seq),
			     updated_at = CASE
			         WHEN excluded.last_seq > watch_consumers.last_seq THEN excluded.updated_at
			         ELSE watch_consumers.updated_at
			     END`,
			consumerID, seq, nowMs,
		)
		return err
	})
}
