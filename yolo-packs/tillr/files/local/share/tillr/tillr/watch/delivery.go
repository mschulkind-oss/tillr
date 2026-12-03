package watch

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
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
	err := e.watchState().ReadState(ctx, func(rd StateReader) error {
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
		rows, err := rd.Query(`WITH latest_notice AS (
      SELECT n.object_id AS alert_id, MAX(n.seq) AS seq
      FROM `+t.Events+` n
      WHERE n.kind IN (?,?,?)
        AND n.seq > COALESCE((SELECT seen_seq FROM `+t.Delivery+` WHERE owner_handle=?),0)
        AND n.object_id IS NOT NULL
      GROUP BY n.object_id
   )
   SELECT v.seq,v.kind,a.alert_id,a.rule_id,a.state,`+settlementExpr+`,`+activeTriageExpr+`,`+escalatedExpr+`,`+triageStateExpr+`,`+rungExpr+`,a.bundle_json
   FROM latest_notice m
   JOIN alert_episodes a ON a.alert_id=m.alert_id
   JOIN `+t.Events+` v ON v.seq=m.seq
   ORDER BY v.seq`, openedKind, reopenedKind, escalatedKind, owner)
		if err != nil {
			return err
		}
		defer rows.Close()
		var effectiveMatched map[string]bool
		for rows.Next() {
			var n Notice
			var kind, id, epState, settlement, activeRun, escalatedTo, triageState string
			var escalationRung int
			var bundle []byte
			if err := rows.Scan(&n.Seq, &kind, &n.AlertID, &id, &epState, &settlement, &activeRun, &escalatedTo, &triageState, &escalationRung, &bundle); err != nil {
				return err
			}
			if kind == escalatedKind {
				if !acceptsEscalations || escalatedTo == "owner" || (escalationRung == 1 && escalatedTo == "") {
					continue
				}
				if escalationRung >= 2 && (epState != "open" || settlement == "settled" || !receiverMatchesOwner(escalatedTo, owner)) {
					continue
				}
			} else {
				if triageOwner {
					if triageState != "untriaged" || settlement == "settled" || activeRun != "" || escalatedTo != "" {
						continue
					}
					if epState != "open" && !(epState == "resolved" && settlement == "uninvestigated") {
						continue
					}
				} else {
					if epState != "open" || settlement == "settled" || activeRun != "" || escalatedTo == "owner" || (escalationRung == 1 && escalatedTo == "") {
						continue
					}
				}
				matched := fileMatched
				if kind == reopenedKind {
					if effectiveMatched == nil {
						rules, err := ReadEffectiveRules(rd, e.Rules)
						if err != nil {
							return err
						}
						effectiveMatched = rulesForOwnerWithFallback(owner, rules, triageAccepting)
					}
					matched = effectiveMatched
				}
				if !matched[id] {
					continue
				}
			}
			if err := json.Unmarshal(bundle, &n.Bundle); err != nil {
				return err
			}
			notices = append(notices, n)
		}
		return rows.Err()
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

// UnsettledReminders returns unsettled episodes (including resolved ones) routed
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
	err := e.watchState().ReadState(ctx, func(rd StateReader) error {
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
		var hasItems bool
		if e.Store != nil {
			hasItems, err = tableExists(rd, "items")
			if err != nil {
				return err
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
			WHERE COALESCE(NULLIF(a.settlement_state, ''), 'uninvestigated') <> 'settled'`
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
			reminder       UnsettledReminder
			trackingItemID string
			quietWakeCause string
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
			if escalatedTo == "owner" || (escalationRung == 1 && escalatedTo == "") || triageRunID != "" {
				continue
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
			anchor := unsettledAt
			if lastReminded.Valid && lastReminded.Int64 > anchor {
				anchor = lastReminded.Int64
			}
			if now.Sub(time.UnixMilli(anchor)) < remindAfter {
				continue
			}
			if len(bundle) > 0 {
				if err := json.Unmarshal(bundle, &r.Bundle); err != nil {
					return err
				}
			}
			r.UnsettledFor = formatDurationCompact(now.Sub(time.UnixMilli(unsettledAt)))
			candidates = append(candidates, pendingReminder{
				reminder:       r,
				trackingItemID: trackingItemID,
				quietWakeCause: quietWakeCause,
			})
		}
		if err := rows.Err(); err != nil {
			return err
		}
		rows.Close()
		qCfg := e.quietConfig()
		for _, c := range candidates {
			if e.Store != nil && hasItems {
				govItemID, err := governingFixItemID(rd, c.reminder.AlertID, c.trackingItemID)
				if err != nil {
					return err
				}
				if govItemID != "" {
					qItem, activeLease, lastActivityAt, err := loadQuietItemInfo(rd, govItemID, now)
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
						if dec.QuietActive {
							continue
						}
					}
				}
			}
			reminders = append(reminders, c.reminder)
		}
		return nil
	})
	return reminders, err
}

// MarkReminded stamps last_reminded_at on the given episodes to prevent
// repeated reminders until unsettled_remind_after elapses again.
func (e Evaluator) MarkReminded(ctx context.Context, alertIDs []string) error {
	if len(alertIDs) == 0 || e.watchState() == nil {
		return nil
	}
	nowMs := e.now().UnixMilli()
	return e.watchState().WriteState(ctx, func(tx StateWriter) error {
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
