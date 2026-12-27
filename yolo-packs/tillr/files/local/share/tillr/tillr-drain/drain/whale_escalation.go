package drain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr-drain/internal/escalation"
	internalplanner "github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

const whaleEscalationKind = "whale.escalation"

func init() {
	if err := event.Register(whaleEscalationKind, "drain"); err != nil {
		panic(err)
	}
}

type whaleEscalation struct {
	ItemID      string `json:"item_id"`
	Episode     string `json:"episode"`
	Status      string `json:"status"`
	Trigger     string `json:"trigger"`
	Attempt     int    `json:"attempt"`
	RunID       string `json:"run_id,omitempty"`
	ConflictID  string `json:"conflict_id,omitempty"`
	BodyRef     string `json:"body_ref,omitempty"`
	Evidence    string `json:"evidence"`
	Remediation string `json:"remediation"`
	Disposition string `json:"disposition,omitempty"`
}

func whaleEscalationTrigger(d Decision) string {
	if d.Action != ActionHold {
		return ""
	}
	// A run-live hold waits on a live run, mechanic breaker-triage runs included. It
	// is not a failure the whale must resolve, even when it carries a breaker generation.
	if holdrules.BaseReason(d.Reason) == ReasonRunLive {
		return ""
	}
	if d.BreakerGeneration != nil {
		return holdrules.BaseReason(d.Reason)
	}
	rule := holdrules.For(d.Reason)
	// The fallback classification is not a registered escalation.
	if rule == holdrules.Unknown || rule.HandlerID != "rung:whale" {
		return ""
	}
	return holdrules.BaseReason(d.Reason)
}

func (l *Loop) reconcileWhaleEscalations(ctx context.Context, plans []plannedApplication, at time.Time) error {
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	// inputVersion folds pending history and paused-judge eligibility. Read and
	// cache those facts before acquiring SQLite's write lock; never run the full
	// eligibility scan as part of the escalation write transaction.
	eligible := make([]plannedApplication, 0, len(plans))
	var folds versionFolds
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		folds, err = readVersionFolds(r)
		if err != nil {
			return err
		}
		for _, p := range plans {
			if p.finished || whaleEscalationTrigger(p.decision) == "" {
				continue
			}
			version, err := inputVersionFrom(r, p.decision, folds)
			if err != nil {
				return err
			}
			if version == p.version {
				eligible = append(eligible, p)
			}
		}
		return nil
	}); err != nil {
		return err
	}
	return l.writeTx(ctx, s, func(tx *store.Tx) error { return reconcileWhaleEscalations(ctx, tx, eligible, folds, at) })
}

func reconcileWhaleEscalations(ctx context.Context, tx *store.Tx, plans []plannedApplication, folds versionFolds, at time.Time) error {
	r := tx.Reader()
	candidates := map[string]plannedApplication{}
	var ids, conflictIDs []string
	for _, p := range plans {
		if !p.finished && whaleEscalationTrigger(p.decision) != "" {
			id := p.decision.ItemID
			if _, ok := candidates[id]; !ok {
				ids = append(ids, id)
			}
			candidates[id] = p
			if whaleEscalationTrigger(p.decision) == ReasonConflictWhale {
				conflictIDs = append(conflictIDs, id)
			}
		}
	}
	type openDuty struct {
		itemID, episode, state string
		duty                   whaleEscalation
		at, seq                int64
		split                  bool
	}
	var open []openDuty
	rows, err := r.Query(`SELECT e.item_id,e.episode,COALESCE(i.state,''),e.payload,e.generation_at,e.generation_seq,
 EXISTS(SELECT 1 FROM item_splits sp WHERE sp.parent_id=e.item_id)
 FROM whale_escalations e LEFT JOIN items i ON i.item_id=e.item_id WHERE e.closed_at IS NULL`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var d openDuty
		var payload []byte
		if err := rows.Scan(&d.itemID, &d.episode, &d.state, &payload, &d.at, &d.seq, &d.split); err != nil {
			rows.Close()
			return err
		}
		if err := json.Unmarshal(payload, &d.duty); err != nil {
			rows.Close()
			return err
		}
		if d.duty.ConflictID != "" {
			conflictIDs = append(conflictIDs, d.itemID)
		}
		open = append(open, d)
		ids = append(ids, d.itemID)
	}
	err = rows.Err()
	rows.Close()
	if err != nil || len(ids) == 0 {
		return err
	}
	declared, err := definition.ForReader(r)
	if err != nil {
		return err
	}
	resets, err := runhistory.ReadCircuitBreakerResetsForItems(r, ids)
	if err != nil {
		return err
	}
	conflicts, err := item.ReadConflictsForItems(r, conflictIDs)
	if err != nil {
		return err
	}
	activeDuties := make(map[string][]whaleEscalation)
	for _, d := range open {
		reset := resets[d.itemID]
		var disposition string
		switch {
		case closedState(declared.Parsed, d.state), finishedState(declared.Parsed, d.state):
			disposition = "terminal item"
		case d.split:
			disposition = "filed split"
		case d.duty.ConflictID != "":
			c := conflicts[d.itemID]
			if escalation.NeedsLegacyConflictRoute(c) && c.ConflictID == d.duty.ConflictID && c.RunID == d.duty.RunID {
				activeDuties[d.itemID] = append(activeDuties[d.itemID], d.duty)
				continue
			}
			disposition = "conflict resolved or superseded"
		case reset.AtMS > d.at || (reset.AtMS == d.at && reset.EventSeq > d.seq):
			disposition = "breaker generation reset"
		default:
			activeDuties[d.itemID] = append(activeDuties[d.itemID], d.duty)
			continue
		}
		duty := d.duty
		duty.Status = "closed"
		duty.Disposition = disposition
		if _, err := tx.ExecNoWake(`UPDATE whale_escalations SET closed_at=? WHERE item_id=? AND episode=?`, at.UnixMilli(), d.itemID, d.episode); err != nil {
			return err
		}
		if err := appendEffectOn(tx, whaleEscalationKind, "whale-duty", d.episode, duty, at); err != nil {
			return err
		}
	}
	for _, id := range ids {
		p, ok := candidates[id]
		if !ok {
			continue
		}
		delete(candidates, id)
		d := p.decision
		current, err := currentDefinition(r, p)
		if err != nil {
			return err
		}
		if !current {
			continue
		}
		// An item outside the active dispatch scope or paused intake is parked by the
		// owner's queue control, not a failure the whale must resolve: open no duty.
		heldByScope, err := internalplanner.HeldByDispatchScope(r, id)
		if err != nil {
			return err
		}
		if heldByScope != "" {
			continue
		}
		version, err := inputVersionFrom(r, d, folds)
		if err != nil {
			return err
		}
		if version != p.version {
			continue
		}
		var state string
		var split bool
		err = r.QueryRow(`SELECT state, EXISTS(SELECT 1 FROM item_splits WHERE parent_id=?) FROM items WHERE item_id=?`, id, id).Scan(&state, &split)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		if split || closedState(declared.Parsed, state) || finishedState(declared.Parsed, state) {
			continue
		}
		reset := resets[id]
		if d.BreakerGeneration != nil && reset != *d.BreakerGeneration {
			continue
		}
		trigger := whaleEscalationTrigger(d)
		episode := fmt.Sprintf("%s/%s/%d/%d", id, trigger, reset.AtMS, reset.EventSeq)
		remediation := fmt.Sprintf("tillr item close --item %s --store <path> --by <who> --reason <disposition>", id)
		if d.SupersedesRunID != "" {
			remediation = fmt.Sprintf("tillr drain retry --item %s --run %s --store <path> --by <who> --why <diagnosis>", id, d.SupersedesRunID)
		}
		duty := whaleEscalation{ItemID: id, Episode: episode, Status: "open", Trigger: trigger, Attempt: d.Attempt, RunID: d.SupersedesRunID, Evidence: d.Reason, Remediation: remediation}
		if trigger == ReasonConflictWhale {
			c := conflicts[id]
			if !escalation.NeedsLegacyConflictRoute(c) || d.BlockConflict == nil ||
				c.ConflictID != d.BlockConflict.ConflictID || c.RunID != d.BlockConflict.RunID {
				continue
			}
			active, err := hasLegacyConflictRoute(ctx, r, c, activeDuties[id], at)
			if err != nil {
				return err
			}
			if active {
				continue
			}
			duty.Episode = fmt.Sprintf("%s/%s/%q/%q", id, trigger, c.ConflictID, c.RunID)
			duty.ConflictID, duty.RunID, duty.BodyRef, duty.Evidence = c.ConflictID, c.RunID, c.BodyRef, c.Text
			var retryableRun bool
			if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM runs WHERE item_id=? AND run_id=?
 AND state IN (?,?,?))`, id, conflictRouteRun(c), run.StateExited, run.StateFailedToStart, run.StateTimedOut).Scan(&retryableRun); err != nil {
				return err
			}
			if retryableRun && (c.Status == "whale" || c.DesignRunID != "") {
				cmd, err := acceptedConflictRetryCommand(r, id, c)
				if err != nil {
					return err
				}
				duty.Remediation = cmd + " --store <path>, or " + duty.Remediation
			}
		}
		payload, err := json.Marshal(duty)
		if err != nil {
			return err
		}
		row, err := tx.ExecNoWake(`INSERT INTO whale_escalations (item_id,episode,generation_at,generation_seq,payload) VALUES (?,?,?,?,?) ON CONFLICT(item_id,episode) DO NOTHING`, id, duty.Episode, reset.AtMS, reset.EventSeq, string(payload))
		if err != nil {
			return err
		}
		n, err := row.RowsAffected()
		if err != nil {
			return err
		}
		if n > 0 {
			if err := appendEffectOn(tx, whaleEscalationKind, "whale-duty", duty.Episode, duty, at); err != nil {
				return err
			}
		}
	}
	return nil
}

func conflictRouteRun(c item.Conflict) string {
	if c.DesignRunID != "" {
		return c.DesignRunID
	}
	return c.RunID
}

func hasLegacyConflictRoute(ctx context.Context, r *store.Reader, c item.Conflict, duties []whaleEscalation, at time.Time) (bool, error) {
	for _, d := range duties {
		if d.Remediation == "" {
			continue
		}
		if (d.ConflictID == c.ConflictID && d.RunID == c.RunID) ||
			(d.ConflictID == "" && d.RunID != "" && (d.RunID == c.RunID || d.RunID == conflictRouteRun(c))) {
			return true, nil
		}
	}
	faults, err := ReadItemFaultsForItems(r, []string{c.ItemID}, []string{conflictRouteRun(c), c.RunID})
	if err != nil {
		return false, err
	}
	if f := faults[c.ItemID]; f.Seq > 0 && f.RunID != "" && (f.RunID == c.RunID || f.RunID == conflictRouteRun(c)) &&
		(f.RepeatConflictID == "" || f.RepeatConflictID == c.ConflictID) {
		return true, nil
	}
	if c.Status != "whale" {
		return false, nil
	}
	var observedSeq int64
	err = watch.ReadSidecarOrStore(ctx, r.StorePath(), r, func(q watch.StateQuerier) error {
		return q.QueryRow(`SELECT last_observed_seq FROM alert_episodes
 WHERE rule_id='drain-conflict-whale' AND subject_key=? AND state IN ('open','acknowledged')
 AND COALESCE(escalated_to,'')!='owner' AND COALESCE(settlement_state,'')!='settled'
 ORDER BY last_observed_seq DESC LIMIT 1`, c.ItemID).Scan(&observedSeq)
	})
	if errors.Is(err, sql.ErrNoRows) || (err != nil && strings.Contains(err.Error(), "no such table: alert_episodes")) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// The episode must still name this exact report inside the legacy rule's 24h window.
	var active bool
	err = r.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE seq=? AND kind=? AND object_type='item' AND object_id=?
 AND ts>=? AND json_extract(payload,'$.conflict_id')=? AND json_extract(payload,'$.run_id')=?
 AND json_extract(payload,'$.status')='whale')`, observedSeq, item.ConflictKind, c.ItemID,
		at.Add(-24*time.Hour).UnixMilli(), c.ConflictID, c.RunID).Scan(&active)
	return active, err
}
