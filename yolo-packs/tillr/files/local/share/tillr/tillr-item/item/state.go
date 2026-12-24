package item

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/handaction"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// SetState moves one item's own state, and nothing else about it: not a criterion's state
// (that moves only on an item.verdict — docs/reference/board-utilities.md), not a criterion's frozen
// text, not the edges, not the fence. It is the writer of the item-state half of
// docs/reference/tillr-item-states.md: a landed candidate moves its item to `landed`, and a
// candidate that failed the gate leaves its item where it was — `in-queue` — because a
// non-landing run does not move the item's disposition. `in-progress` is a frozen legacy
// state: no transition writes it, and a legacy row moves out of it through this face.
//
// It exists because that ruling needs a writer and `apply` is not one: apply is the
// record→row mapping, so it re-presents the whole item — title, fence, edges, criteria —
// to move one field, and a caller that judged a candidate would have to read the item,
// rewrite it and hope it re-presented it faithfully. This face writes the one field and
// echoes the item as stored, which is what a loop step can call.
//
// The write is idempotent: an item already in the state asked for is answered as it stands
// and appends no event, so a step retried after a half-completed tick does not record a
// transition that did not happen.
func SetState(ctx context.Context, tx *store.Tx, itemID, state string, at time.Time, waiting ...WaitingOn) (record.Envelope, error) {
	return SetStateWithReceipt(ctx, tx, itemID, state, at, MoveReceipt{}, waiting...)
}

// SetStateWithReceipt records evidence and an actor for entering a finished state,
// and the reason and actor event for leaving a finished state or releasing a blocked item.
func SetStateWithReceipt(ctx context.Context, tx *store.Tx, itemID, state string, at time.Time, receipt MoveReceipt, waiting ...WaitingOn) (record.Envelope, error) {
	if itemID == "" {
		return record.Envelope{}, Usagef("an item state write needs an item_id")
	}
	payload, storedAt, err := readStoredItem(tx.Reader(), itemID)
	if err != nil {
		return record.Envelope{}, err
	}
	d, err := itemDefinition(tx.Reader())
	if err != nil {
		return record.Envelope{}, err
	}
	lc, ok := d.LifecycleFor(payload.Kind)
	if !ok {
		return record.Envelope{}, Rejectionf("kind-unknown", itemID, "item %q has unknown kind %q for definition %q", itemID, payload.Kind, d.Name)
	}
	if err := checkSplitMove(d, itemID, payload.WaitingOn, state); err != nil {
		return record.Envelope{}, err
	}
	if receipt.FinishExistingLanding && (d.Name != definition.GitLeanName || state != "landed" || receipt.RequireVerdicts) {
		return record.Envelope{}, Usagef("--finish-existing-landing requires Git-landing and --state landed, without --require-verdicts")
	}
	// A retry of either terminal claim answers the stored item even when the
	// caller supplies verdict checks or replacement evidence. It writes nothing.
	if d.Name == definition.GitLeanName && state == payload.State && (state == "landed" || state == "resolved-elsewhere") && payload.WaitingOn == nil && payload.UnderlyingState == "" {
		return envelopeOf(RecordKind, "item-"+itemID, storedAt, payload)
	}
	if d.Name == definition.GitLeanName && lc.IsFinished(payload.State) && payload.State != lc.Closed && state != payload.State {
		if err := checkMove(d, lc, itemID, payload.State, state, receipt); err != nil {
			return record.Envelope{}, err
		}
	}
	if err := checkState(d, lc, itemID, state); err != nil {
		return record.Envelope{}, err
	}
	if d.Name != definition.GitLeanName {
		if err := checkMove(d, lc, itemID, payload.State, state, receipt); err != nil {
			return record.Envelope{}, err
		}
	}
	if !(receipt.reopenFinished && payload.State == lc.Closed && !lc.IsFinished(state) && state != lc.Closed) {
		if err := checkClosedTransition(lc, itemID, payload.State, state, false); err != nil {
			return record.Envelope{}, err
		}
	}
	if err := checkMove(d, lc, itemID, payload.State, state, receipt); err != nil {
		return record.Envelope{}, err
	}
	if err := checkTerminalEvidence(tx.Reader(), d, itemID, payload.State, state, receipt); err != nil {
		return record.Envelope{}, err
	}
	// Do not finish via an operator disposition while another landing is publishing.
	if state != payload.State && (state == lc.Closed || state == "resolved-elsewhere" || receipt.FinishExistingLanding) {
		if err := refuseClaimedLanding(tx.Reader(), itemID, state); err != nil {
			return record.Envelope{}, err
		}
	}
	if err := checkStateReceipt(tx.Reader(), lc, itemID, payload.State, state, receipt); err != nil {
		return record.Envelope{}, err
	}
	var landedBlocker string
	if payload.State == lc.Blocked && !receipt.conflictRelease &&
		(state == lc.Ready || (d.Name == definition.GitLeanName && state == "not-started")) {
		if d.Completes == "landing" {
			landedBlocker, err = LandedBlocker(tx.Reader(), payload.WaitingOn)
			if err != nil {
				return record.Envelope{}, err
			}
		}
		if landedBlocker == "" && receipt.WaitReleasedBlocker != "" {
			landedBlocker = receipt.WaitReleasedBlocker
		}
	}
	if landedBlocker == "" {
		if err := checkBlockedTransition(tx.Reader(), lc, itemID, payload.State, state, receipt.conflictRelease); err != nil {
			return record.Envelope{}, err
		}
	}
	if receipt.RequireVerdicts {
		// A verdict a withdrawal named (WithdrawVerdicts) no longer stands.
		for _, criterion := range payload.Criteria {
			var judged bool
			if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM events WHERE kind = ? AND object_id = ? AND json_extract(payload, '$.criterion_id') = ? AND json_extract(payload, '$.criterion_hash') = ? AND seq > (SELECT COALESCE(MAX(seq), 0) FROM events WHERE kind = ? AND object_id = ?))`, VerdictRecordKind, itemID, criterion.CriterionID, CriterionHash(criterion.Text), VerdictsWithdrawnKind, itemID).Scan(&judged); err != nil {
				return record.Envelope{}, Internalf("checking criterion verdicts: %v", err)
			}
			if !judged {
				return record.Envelope{}, Rejectionf("criteria-unjudged", itemID, "criterion %q has no recorded verdict for its stored text", criterion.CriterionID)
			}
		}
	}
	previousWaiting, previousUnderlying := payload.WaitingOn, payload.UnderlyingState
	if state == lc.Blocked {
		var next WaitingOn
		if len(waiting) > 0 {
			next = waiting[0]
		}
		if previousWaiting != nil && previousWaiting.Source == SplitWaitSource && next != *previousWaiting {
			return record.Envelope{}, Rejectionf("split-parent-held", itemID, "split parent %q cannot change its split wait", itemID)
		}
		if next.Source == "" {
			next.Source = "state"
		}
		if err := checkWaitingOn(tx.Reader(), itemID, next); err != nil {
			return record.Envelope{}, err
		}
		// Legacy rows may leave their frozen state through this face, but the
		// Git-landing block command has never admitted them as blocked sources.
		if d.Name == definition.GitLeanName && payload.State != state && !lc.Allows(payload.State, state) {
			return record.Envelope{}, Rejectionf("blocked-state-invalid", itemID,
				"item %q cannot move from %q to blocked", itemID, payload.State)
		}
		// A dependency can settle before the dependent records its wait. Do not
		// persist a stale block when the named item already has a proven terminal outcome.
		if payload.State != lc.Blocked {
			fulfilledBy, err := LandedBlocker(tx.Reader(), &next)
			if err != nil {
				return record.Envelope{}, err
			}
			if fulfilledBy != "" {
				return envelopeOf(RecordKind, "item-"+itemID, storedAt, payload)
			}
		}
		if payload.State != lc.Blocked || payload.UnderlyingState == "" {
			payload.UnderlyingState = payload.State
		}
		payload.WaitingOn = &next
	} else if state != lc.Closed {
		payload.WaitingOn, payload.UnderlyingState = nil, ""
	}
	unchangedWaiting := previousWaiting == nil && payload.WaitingOn == nil ||
		previousWaiting != nil && payload.WaitingOn != nil && *previousWaiting == *payload.WaitingOn
	if payload.State == state && unchangedWaiting && previousUnderlying == payload.UnderlyingState {
		return envelopeOf(RecordKind, "item-"+itemID, storedAt, payload)
	}
	waitingJSON := ""
	if payload.WaitingOn != nil {
		body, err := json.Marshal(payload.WaitingOn)
		if err != nil {
			return record.Envelope{}, Internalf("encoding blocked metadata: %v", err)
		}
		waitingJSON = string(body)
	}
	if payload.State != state {
		if lc.IsFinished(state) {
			payload.LifecycleReason, payload.LifecycleBy, payload.ResolvesVia = receipt.Reason, receipt.By, receipt.ResolvesVia
		} else if lc.IsDecisionMove(payload.State, state) {
			payload.LifecycleReason, payload.LifecycleBy, payload.ResolvesVia = receipt.Reason, receipt.By, ""
		} else {
			payload.LifecycleReason, payload.LifecycleBy, payload.ResolvesVia = "", "", ""
		}
		if payload.State == lc.Closed {
			payload.CloseReason, payload.ClosedAt, payload.ClosedBy, payload.ClosedFrom = "", "", "", ""
		}
	}
	if _, err := tx.Exec(
		`UPDATE items SET state = ?, waiting_on = ?, underlying_state = ?, lifecycle_reason = ?, lifecycle_by = ?, resolves_via = ?, close_reason = ?, closed_at = ?, closed_by = ?, closed_from = ?, updated_at = ? WHERE item_id = ?`,
		state, waitingJSON, payload.UnderlyingState, payload.LifecycleReason, payload.LifecycleBy, payload.ResolvesVia, payload.CloseReason, payload.ClosedAt, payload.ClosedBy, payload.ClosedFrom, at.UnixMilli(), itemID,
	); err != nil {
		return record.Envelope{}, Internalf("moving item %q to %q: %v", itemID, state, err)
	}
	if state == lc.Closed || lc.IsFinished(state) || state == "abandoned" || state == "deleted" {
		if err := clearConditionWaitsOnTerminal(tx.Reader(), tx, itemID, at); err != nil {
			return record.Envelope{}, err
		}
		if err := clearActiveHoldsOnTerminal(tx.Reader(), tx, itemID, at); err != nil {
			return record.Envelope{}, err
		}
	}
	// The event carries the item record, as apply's does: the row holds the state the item
	// is in, and the log holds how it got there. A reader that asks an item's history for
	// its states (drain's planner, which reads `in-progress` as evidence an item has run)
	// reads this event's payload for that field.
	from := payload.State
	payload.State = state
	if from != state && state == "landed" {
		if err := enqueueResolvedOnLanded(tx, itemID, at); err != nil {
			return record.Envelope{}, err
		}
	}
	commitSHA := ""
	releasesWaiters := false
	if from != state {
		commitSHA = resolvedElsewhereCommit(state, receipt.ResolvesVia)
		if state == "resolved-elsewhere" {
			releasesWaiters, err = fulfilsWait(tx.Reader(), itemID)
			if err != nil {
				return record.Envelope{}, err
			}
		}
	}
	if commitSHA != "" {
		if err := enqueueResolvedOnCommit(tx, itemID, commitSHA, at); err != nil {
			return record.Envelope{}, err
		}
	}
	if from != state && (lc.IsFinished(from) || lc.IsFinished(state)) {
		action := "state"
		if receipt.FinishExistingLanding {
			action = FinishExistingLandingAction
		}
		payload.HandAction = 0
		if lc.IsFinished(state) {
			payload.HandAction = int(handaction.For(receipt.By, receipt.HandAction, FinishHandAction(state, receipt)))
		}
		env, err := recordLifecycle(tx, payload, at, action, receipt.Reason, receipt.By)
		if err != nil {
			return record.Envelope{}, err
		}
		if (strings.HasPrefix(itemID, "fixer-main-") && state != "landed" && (lc.IsFinished(state) || state == "done")) || releasesWaiters {
			if err := releaseWaitersForBlocker(ctx, tx, d, itemID, receipt.By, fmt.Sprintf("blocker %s %s", itemID, state), at); err != nil {
				return record.Envelope{}, err
			}
		}
		return env, nil
	}
	if from == lc.Blocked && state == lc.Ready && (receipt.Reason != "" || receipt.By != "") {
		env, err := recordLifecycle(tx, payload, at, "release", receipt.Reason, receipt.By)
		if err != nil {
			return record.Envelope{}, err
		}
		if landedBlocker != "" {
			if err := recordWaitRelease(tx, itemID, landedBlocker, receipt.Reason, at); err != nil {
				return record.Envelope{}, err
			}
		}
		return env, nil
	}
	if state == lc.Blocked && receipt.By != "" {
		return recordLifecycle(tx, payload, at, "block", receipt.Reason, receipt.By)
	}
	payload.UpdatedAt = at.UTC().Format(time.RFC3339)
	body, err := marshalItemUpdatePayload(payload)
	if err != nil {
		return record.Envelope{}, Internalf("encoding the %s event: %v", UpdateKind, err)
	}
	seq, err := tx.Append(event.Event{
		Kind:       UpdateKind,
		ObjectType: "item",
		ObjectID:   &payload.ItemID,
		Payload:    body,
		At:         at,
	})
	if err != nil {
		return record.Envelope{}, Internalf("appending the %s event: %v", UpdateKind, err)
	}
	if _, err := tx.Exec(`UPDATE items SET event_seq = ? WHERE item_id = ?`, seq, itemID); err != nil {
		return record.Envelope{}, Internalf("recording the event sequence: %v", err)
	}
	if landedBlocker != "" {
		if err := recordWaitRelease(tx, itemID, landedBlocker, receipt.Reason, at); err != nil {
			return record.Envelope{}, err
		}
	}
	payload.EventSeq = seq
	return envelopeOf(RecordKind, "item-"+itemID, at, payload)
}
