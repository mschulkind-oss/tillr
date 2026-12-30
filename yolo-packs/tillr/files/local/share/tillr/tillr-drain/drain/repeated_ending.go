package drain

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/escalation"
	"github.com/mschulkind-oss/tillr-drain/obstacles"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// secondFailure is an identical repeat's routing to the design seat, as read from the store
// before the write that records it: the item, the run the conflict is named for, the run it
// is raised on, and the evidence text. (The name is the removed second-failure rule's; the
// routing it records is the same conflict for the design seat.)
type secondFailure struct {
	WorkerSession                     *WorkerSession
	itemID, outcomeRun, current, text string
	// noDesignSeat records that the policy cannot diagnose the repeat; the planner projects
	// the route as no-policy so changing policy is the concrete next action.
	noDesignSeat bool
	// forceOwner preserves the post-restart conflict as an escalation input; RouteEscalation
	// still keeps the resulting record on the typed design route (D-JL12).
	forceOwner bool
}

// producerOf is who produced a run's ending, as the identical-repeat rule compares it: the
// design seat for a run that answered a conflict, else the seat the item's run acted for.
func producerOf(d Decision) string {
	switch {
	case d.BlockConflict != nil:
		return "design"
	case d.Seat != "":
		return d.Seat
	}
	return "build"
}

// readRepeatedEnding answers the routing an examination of d raises, or nil. The owner ruled
// on 2026-11-17 that a worker run's failure is never counted: a gate refusal, a run with no
// commit, a fence escape and a refused landing go back to the worker with the evidence
// every time (ReasonReturned). The one thing that sends such an ending elsewhere is an
// identical repeat (repeatedEnding): the same producer, cause and evidence key as an earlier
// ending of the item. Then the worker is not sent the same thing again; the conflict goes
// to the design seat with both records, and the design run must change the instruction or
// object (D-JL9). It replaces the removed second-failure rule, which sent any second failed
// attempt to the design seat and the owner whatever it said.
//
// It only reads, and the caller runs it in a read transaction before its write
// (markExamined): on 2026-11-17 the removed rule's reading, done inside the examination's
// write transaction, held the store's one write lock for 4.8 seconds. Completing the
// examination and raising the conflict still share one write transaction
// (recordSecondFailure), so a restart cannot observe the examined repeat without its route.
func (l *Loop) readRepeatedEnding(r *store.Reader, d Decision) (*secondFailure, error) {
	if d.RunRequest == nil || d.BlockConflict != nil {
		return nil, nil
	}
	current := d.RunRequest.RunID
	if l != nil && l.cfg.RepeatReading != nil {
		l.cfg.RepeatReading()
	}
	history, err := readRunHistoryForItem(r, d.ItemID, current)
	if err != nil {
		return nil, err
	}
	latest, ok := history.Endings[current]
	if !ok || (!returnedCauses[latest.Step] && latest.Step != ReasonEvalFailed) || latest.Evidence == "" {
		return nil, nil
	}
	if latest.Step == RefusalGate {
		var exhausted bool
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE object_type='run' AND object_id=? AND kind=? AND json_extract(payload,'$.reason')='check-repair-unproved')`, current, RefusalKind).Scan(&exhausted); err != nil || exhausted {
			return nil, err
		}
	}
	if latest.Step == RefusalVerifyNotDone {
		// Workflow verifier repeats are decided per finding when the refusal is recorded.
		return nil, nil
	}
	works, err := readPending(r)
	if err != nil {
		return nil, err
	}
	if work := works[d.ItemID]; work != nil && work.Decision.RunRequest != nil && work.Decision.RunRequest.RunID == current && work.Orphaned {
		return nil, nil
	}
	chain, _, err := readItemChain(r, history, d.ItemID)
	if err != nil {
		return nil, err
	}
	if latest.Step == RefusalConflict {
		// A squash conflict has its own route (D-JL12): the second identical one of a retry
		// cycle restarts the item and routes nowhere, and a conflict of the fresh attempt
		// that followed a restart waits on the operator, whatever its paths and hunks.
		if latest.Restart {
			return nil, nil
		}
		cycle, err := readConflictCycle(r, history, d.ItemID)
		if err != nil {
			return nil, err
		}
		if !cycle.restarted {
			return nil, nil
		}
		hasLanded, err := obstacles.HasLanded(r, d.ItemID)
		if err != nil {
			return nil, err
		}
		remedy := "amend the item's work or its fence, or close it."
		if hasLanded {
			remedy = "amend the item's work or its fence."
		}
		text := fmt.Sprintf(conflictAfterRestartPrefix+" run %s, the fresh attempt that followed a restart from the current trunk, conflicted again at landing. The item's earlier attempt conflicted twice, so the operator decides: %s\n\n%s", current, remedy, latest.Detail)
		return &secondFailure{itemID: d.ItemID, outcomeRun: current, current: current, text: text, forceOwner: true, WorkerSession: nil}, nil
	}
	previous, repeated := repeatedEnding(chain, chainEnding{RunID: current, Producer: producerOf(d), Cause: latest.Step, Key: latest.Evidence})
	if !repeated {
		return nil, nil
	}
	events, err := r.EventsForObjects(0, []string{previous, current}, GateVerdictKind, LegacyGateVerdictKind, RefusalKind)
	if err != nil {
		return nil, err
	}
	isRequest, err := isFiledRequest(r, d.ItemID)
	if err != nil {
		return nil, err
	}
	hasLanded, err := obstacles.HasLanded(r, d.ItemID)
	if err != nil {
		return nil, err
	}
	text := fmt.Sprintf("%s run %s ended (refused at %s) with the same evidence as run %s, so the worker is not sent it again. Change the instruction the worker builds from — amend the item's block — or object: a design run that commits nothing names its next actor.", IdenticalRepeatPrefix, current, latest.Step, previous)
	if IsRemoteSyncItem(d.ItemID) {
		text = fmt.Sprintf("%s run %s ended (refused at %s) with the same evidence as run %s, so the worker is not sent it again. Operator: stop the drain and reconcile %s with the staged remote tip, then restart the drain and run tillr drain push. This generated repair has no document block.", IdenticalRepeatPrefix, current, latest.Step, previous, l.trunkRef())
	} else if isRequest {
		cmd, err := acceptedBuildRetryCommand(r, d.ItemID, current)
		if err != nil {
			return nil, err
		}
		closeClause := fmt.Sprintf(" (or close the item with tillr item close --item %s)", d.ItemID)
		if hasLanded {
			closeClause = ""
		}
		text = fmt.Sprintf("%s run %s ended (refused at %s) with the same evidence as run %s, so the worker is not sent it again. A filed request has no document block; deliver a revised instruction in the next run's brief with %s%s.", IdenticalRepeatPrefix, current, latest.Step, previous, cmd, closeClause)
	}
	for _, id := range []string{previous, current} {
		rec, err := terminalRecord(r, id)
		if err != nil {
			return nil, err
		}
		if rec == nil {
			return nil, nil
		}
		report := "Report not recorded."
		for _, ref := range rec.ArtifactRefs {
			if ref.Kind != "report" {
				continue
			}
			raw, err := os.ReadFile(ref.Ref)
			if err != nil {
				report = fmt.Sprintf("Report unavailable (%s): %v", ref.Ref, err)
			} else {
				report = string(raw)
			}
			break
		}
		text += "\n\nRun " + id + " report:\n" + report
		for _, e := range events {
			if e.ObjectID == nil || *e.ObjectID != id {
				continue
			}
			if e.Kind == GateVerdictKind || e.Kind == LegacyGateVerdictKind || e.Kind == RefusalKind {
				text += "\n" + e.Kind + ": " + string(e.Payload)
			}
		}
	}
	routing := &secondFailure{itemID: d.ItemID, outcomeRun: current, current: current, text: text}
	if work := works[d.ItemID]; work != nil && !work.Done && work.Decision.RunRequest != nil && work.Decision.RunRequest.RunID == current {
		routing.WorkerSession = latest.WorkerSession
	}
	return routing, nil
}

func readItemRunIDs(r *store.Reader, itemID string, extraRunIDs ...string) ([]string, error) {
	rows, err := r.Query(`SELECT run_id FROM runs WHERE item_id = ?`, itemID)
	if err != nil {
		return nil, readFailure(err)
	}
	defer rows.Close()
	seen := map[string]bool{}
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, readFailure(err)
		}
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, readFailure(err)
	}
	for _, id := range extraRunIDs {
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out, nil
}

func readRunHistoryForItem(r *store.Reader, itemID string, extraRunIDs ...string) (runHistory, error) {
	runIDs, err := readItemRunIDs(r, itemID, extraRunIDs...)
	if err != nil {
		return runHistory{}, err
	}
	return readRunHistoryForItems(r, []string{itemID}, runIDs)
}

// readItemChain answers an item's recorded endings in run order, as the identical-repeat
// rule compares them, and the decisions that dispatched its runs.
func readItemChain(r *store.Reader, history runHistory, itemID string) ([]chainEnding, map[string]Decision, error) {
	runIDs, err := readItemRunIDs(r, itemID)
	if err != nil {
		return nil, nil, err
	}
	if len(runIDs) == 0 {
		return []chainEnding{}, map[string]Decision{}, nil
	}
	var byRun map[string]*pendingWork
	if st, ok, err := readPendingHistoryStateIfCached(r); err == nil && ok && st != nil {
		byRun = st.ByRun
	}
	priors, err := readPriorRunsWithOutcomesForItems(r, []string{itemID}, runIDs, byRun, nil)
	if err != nil {
		return nil, nil, err
	}
	decisions, err := readInputDecisionsForRuns(r, runIDs)
	if err != nil {
		return nil, nil, err
	}
	chain := []chainEnding{}
	for _, prior := range priors[itemID] {
		e, ok := history.Endings[prior.RunID]
		if !ok {
			continue
		}
		// A workflow gate refusal is also projected onto its writer for return routing.
		// Only the run that recorded the refusal contributes a gate ending to the chain.
		if e.Step == RefusalGate && history.Refusals[prior.RunID] != RefusalGate {
			continue
		}
		chain = append(chain, chainEnding{RunID: prior.RunID, Producer: producerOf(decisions[prior.RunID]), Cause: e.Step, Key: e.Evidence})
	}
	return chain, decisions, nil
}

// recordSecondFailure records the routing readSecondFailure read, inside the examination's
// write transaction, after rereading the two inputs another writer may have changed since:
// a terminal item raises nothing, and an open conflict raised for another attempt (or
// already this second failure's) is left alone. Neither read decodes the history: one is
// the item's row, the other the conflict records alone.
func recordSecondFailure(tx *store.Tx, sf *secondFailure, at time.Time) error {
	if sf == nil {
		return nil
	}
	var state string
	if err := tx.QueryRow(`SELECT state FROM items WHERE item_id = ?`, sf.itemID).Scan(&state); err != nil {
		return err
	}
	if state == StateLanded || state == "closed" || state == "resolved-elsewhere" {
		return nil
	}
	conflicts, err := item.ReadConflicts(tx.Reader())
	if err != nil {
		return err
	}
	existing, hasConflict := conflicts[sf.itemID]
	repeatText := func(text string) bool {
		return strings.HasPrefix(text, IdenticalRepeatPrefix) || strings.HasPrefix(text, "Second failed attempt:") || strings.HasPrefix(text, conflictAfterRestartPrefix)
	}
	// enrich is a conflict a blocked report of one of the two runs already routed: the
	// repeat's evidence is added to it. An open repeat conflict on this same run is this
	// routing, already recorded (a re-examination after a restart). Any other open conflict
	// names an earlier run the item was dispatched past — the owner put it back and
	// authorized a retry — so it no longer holds the item, and this repeat raises its own.
	// Skipping it instead left the item returned to its worker on every pass, forever.
	enrich := false
	if hasConflict && existing.Status != "closed" && existing.Status != "answered" {
		switch {
		case existing.RunID == sf.current && repeatText(existing.Text):
			return nil
		case (existing.RunID == sf.current || existing.RunID == sf.outcomeRun) && !repeatText(existing.Text):
			enrich = true
		}
	}
	text := sf.text
	var ref string
	if err := tx.QueryRow(`SELECT COALESCE(body_ref,'') FROM items WHERE item_id = ?`, sf.itemID).Scan(&ref); err != nil {
		return err
	}
	whaleActive, err := escalation.WhaleActiveInReader(tx.Reader())
	if err != nil {
		return err
	}
	c := item.Conflict{ConflictID: "conflict-" + sf.outcomeRun, ItemID: sf.itemID, RunID: sf.current, BodyRef: ref, Text: strings.TrimSpace(text), Status: "raised", WaitingOn: "design", BlockedCriteria: []string{"not stated in reports"}}
	if enrich {
		// A blocked report has already routed a conflict. Enrich that
		// same conflict without changing its seat or losing its criteria.
		c = existing
		c.RunID = sf.current
		c.Mover = ""
		c.Text = strings.TrimSpace(text) + "\n\nBlocked finding:\n" + existing.Text
	}
	if IsRemoteSyncItem(sf.itemID) {
		route := escalation.RouteEscalation(escalation.Input{Whale: whaleActive})
		c.Status, c.WaitingOn, c.Mover = route.Status, route.WaitingOn, route.Mover
	} else if ref == "" {
		isRequest, err := isFiledRequest(tx.Reader(), sf.itemID)
		if err != nil {
			return err
		}
		// A repeat stays on the design route. A policy with no design seat is projected by
		// conflictDecision as no-policy; a conflict never invents a whale hold.
		route := escalation.RouteEscalation(escalation.Input{Whale: whaleActive})
		c.Status, c.WaitingOn, c.Mover = route.Status, route.WaitingOn, route.Mover
		if isRequest && !strings.Contains(c.Text, "tillr drain retry") {
			cmd, err := acceptedBuildRetryCommand(tx.Reader(), sf.itemID, sf.current)
			if err != nil {
				return err
			}
			c.Text += "\n\nThis item is a filed request with no document block; clear the hold and deliver a revised instruction in the next run's brief with: " + cmd
		} else if !isRequest {
			c.Text += "\n\nNo item block reference is recorded; the design seat must supply one from the settled request or record a contextualized owner question."
		}
	} else if sf.forceOwner {
		route := escalation.RouteEscalation(escalation.Input{Whale: whaleActive})
		c.Status, c.WaitingOn, c.Mover = route.Status, route.WaitingOn, route.Mover
	} else if sf.noDesignSeat {
		// The planner's typed no-policy hold exposes that no design seat can diagnose
		// this repeat; it must not fall through to a person-waiting conflict.
		route := escalation.RouteEscalation(escalation.Input{Whale: whaleActive})
		c.Status, c.WaitingOn, c.Mover = route.Status, route.WaitingOn, route.Mover
		c.Text += "\n\nThe backend policy names no design seat, so the planner holds this conflict on its typed no-policy route."
	}
	hasLanded, err := obstacles.HasLanded(tx.Reader(), sf.itemID)
	if err != nil {
		return err
	}
	if hasLanded {
		c.Text = obstacles.StripCloseRemedy(c.Text)
	}
	return item.RecordConflict(tx, c, at)
}
