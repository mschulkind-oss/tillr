package drain

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// A pending run whose item reached a terminal state by another route — landed or closed by
// hand, or resolved elsewhere — is not judged. Its candidate is not gated or landed, no fault,
// refusal or conflict is recorded against the item, and the item's state and verdicts are
// left exactly as they are. The run is settled once: its head is pinned, its lane is reset
// and released, and one event says why.
//
// The planner is where this is decided for every examination: each settle and judge the
// loop performs, including a takeover of a killed loop's pending record, comes from a plan
// (Plan's pending-work branch). Each step that would record something against the item
// rereads its state, because a hand landing can commit while a run is being examined;
// those that write in their own short transaction reread it there.
const (
	// ReasonItemAlreadyTerminal is the settle decision for such a run.
	ReasonItemAlreadyTerminal = "item-already-terminal"
	itemTerminalSettledKind   = runhistory.ItemTerminalSettledKind
	runEndedItemClosedKind    = "drain.run-ended-item-closed"
)

func init() {
	for _, kind := range []string{itemTerminalSettledKind, runEndedItemClosedKind} {
		if err := event.Register(kind, Utility); err != nil {
			panic(err)
		}
	}
}

// runEndedItemClosed is drain.run-ended-item-closed's payload, recorded when the drain
// ends a live run through its own ending path because its item was closed.
type runEndedItemClosed struct {
	ItemID    string `json:"item_id"`
	RunID     string `json:"run_id"`
	LaneID    string `json:"lane_id,omitempty"`
	ItemState string `json:"item_state"`
	Reason    string `json:"reason"`
	Detail    string `json:"detail"`
}

// itemClosedInStore reports whether id is currently in its definition's closed state.
func itemClosedInStore(r *store.Reader, id string) (bool, string, error) {
	var state string
	err := r.QueryRow(`SELECT state FROM items WHERE item_id = ?`, id).Scan(&state)
	if err == sql.ErrNoRows {
		return false, "", nil
	}
	if err != nil {
		return false, "", err
	}
	declared, err := definition.ForReader(r)
	if err != nil {
		return false, "", err
	}
	return closedState(declared.Parsed, state), state, nil
}

// workHasUnfinishedRun reports whether a dispatched attempt still has a node without a
// recorded terminal run.
func workHasUnfinishedRun(r *store.Reader, work *pendingWork) (bool, error) {
	if work == nil || work.Done || work.Ready || work.Examining || work.Candidate != nil || work.Decision.RunRequest == nil {
		return false, nil
	}
	for _, node := range parallelNodes(work.Decision) {
		rec, err := terminalRecord(r, node.RunRequest.RunID)
		if err != nil {
			return false, err
		}
		if rec == nil {
			return true, nil
		}
	}
	return false, nil
}

// operatorFinishedLanding identifies an explicit finish that still stands. Rank
// and definition edits can append item events without changing the disposition.
func operatorFinishedLanding(r *store.Reader, id string) (bool, error) {
	var finished bool
	err := r.QueryRow(`SELECT EXISTS (
		SELECT 1 FROM items WHERE item_id=? AND state='landed' AND ? = (
			SELECT json_extract(payload,'$.lifecycle_action') FROM events
			WHERE object_type='item' AND object_id=items.item_id AND kind='item.update'
			  AND json_extract(payload,'$.lifecycle_action') IS NOT NULL
			ORDER BY seq DESC LIMIT 1
		)
	)`, id, item.FinishExistingLandingAction).Scan(&finished)
	return finished, err
}

// itemTerminalSettlement is the settling event's payload. Step names where the terminal
// state was found: "plan" when the pass planned the settlement, or the judging step that
// reread it during the examination.
type itemTerminalSettlement struct {
	ItemID    string `json:"item_id"`
	RunID     string `json:"run_id"`
	LaneID    string `json:"lane_id"`
	ItemState string `json:"item_state"`
	Step      string `json:"step"`
	HeadSHA   string `json:"head_sha,omitempty"`
	Landed    bool   `json:"landed_by_this_run,omitempty"`
	Detail    string `json:"detail"`
}

// itemTerminalError stops an examination at the step that found the item terminal.
// launchExamination turns it into the settlement rather than a loop error.
type itemTerminalError struct {
	ItemID, State, Step string
	// Landed is set when this run's own landing moved the trunk before the reread.
	Landed bool
}

func (e *itemTerminalError) Error() string {
	return fmt.Sprintf("item %s is already %s (found at %s)", e.ItemID, e.State, e.Step)
}

func asItemTerminal(err error) *itemTerminalError {
	var terminal *itemTerminalError
	if errors.As(err, &terminal) {
		return terminal
	}
	return nil
}

// refuseTerminalItem answers an itemTerminalError when the item is in a terminal state. It
// runs inside the caller's read or write transaction, so a write guarded by it cannot
// commit against an item that went terminal before that transaction began.
func refuseTerminalItem(r *store.Reader, itemID, step string) error {
	state, kind, err := readItemStateAndKind(r, itemID)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	declared, err := definition.ForReader(r)
	if err != nil {
		return err
	}
	if lifecycleFor(declared.Parsed, kind).IsFinished(state) {
		return &itemTerminalError{ItemID: itemID, State: state, Step: step}
	}
	return nil
}

// checkItemTerminal is refuseTerminalItem in its own read, for a step whose next act is a
// subprocess (the gate, the lander) or a write made elsewhere.
func (l *Loop) checkItemTerminal(ctx context.Context, itemID, step string) error {
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.ReadTx(ctx, func(r *store.Reader) error { return refuseTerminalItem(r, itemID, step) })
}

// terminalSettlement replaces a pending run's examination with its settlement when the item
// is already terminal, and answers false when the run must keep its ordinary hold: a run
// with no terminal record is still live, and a leased lane is still the run's or another
// examination's. A host-boundary violation keeps its hold too, because that fault is about
// the host rather than the item, and only the operator clears it. A dirty-path,
// trunk-rewritten or repair hold waits for something that no longer matters, so it settles.
func terminalSettlement(r *store.Reader, work *pendingWork, at time.Time) (Decision, bool, error) {
	return terminalSettlementExcept(r, work, at, "", "")
}

func terminalSettlementExcept(r *store.Reader, work *pendingWork, at time.Time, exceptLane, exceptRunID string) (Decision, bool, error) {
	if work.BoundaryFailed || work.Decision.RunRequest == nil {
		return Decision{}, false, nil
	}
	if work.Candidate == nil {
		rec, err := terminalRecord(r, work.Decision.RunRequest.RunID)
		if err != nil || rec == nil {
			return Decision{}, false, err
		}
	}
	if !work.LaneReleased {
		leases, err := activeLeasesExcept(r, at, []string{work.Decision.LaneID}, exceptLane, exceptRunID)
		if err != nil || len(leases) != 0 {
			return Decision{}, false, err
		}
	}
	settled := work.Decision
	settled.From = "running"
	if work.Candidate != nil {
		settled.From = "candidate"
	}
	settled.Action, settled.Reason, settled.To = ActionSettle, ReasonItemAlreadyTerminal, "held"
	identifyDecision(&settled)
	return settled, true, nil
}

// settleTerminalItem settles one claimed run whose item is terminal. The Git work (the pin
// and the lane reset) runs with no transaction open; the write that marks the run examined
// and records why rereads the item's state, so the event names the state it saw.
func (l *Loop) settleTerminalItem(ctx context.Context, work *pendingWork, found *itemTerminalError) error {
	d := work.Decision
	runID := d.RunRequest.RunID
	if err := pipelineCloseGraph(l.cfg.Root, runID); err != nil {
		return err
	}
	head := ""
	if work.Candidate != nil {
		head = work.Candidate.HeadSHA
	}
	if head == "" && !l.nonLanding {
		head = l.headOf(ctx, d.LaneID)
	}
	// No spend is counted here. A run found terminal by the plan is a record an earlier
	// loop left, and this pass judged nothing; a run found terminal during its settlement
	// was already counted by that settlement.
	if l.nonLanding {
		// A hook move can outlive the supervisor before end-of-run records.
		// Recover its spend without repeating the hook or touching Git.
		s, err := store.OpenRead(ctx, l.cfg.Store)
		if err != nil {
			return err
		}
		var rec *run.Record
		err = s.ReadTx(ctx, func(r *store.Reader) error { var err error; rec, err = terminalRecord(r, runID); return err })
		s.Close()
		if err != nil {
			return err
		}
		if rec != nil {
			if err := l.recordSettlementSpend(ctx, d.RunRequest.CorrelationID, work.LoopID, *rec); err != nil {
				return err
			}
		}
	} else {
		var stop string
		if found.Landed {
			stop = l.abandon(ctx, d.LaneID, "", "")
		} else {
			state := found.State
			if state == "" {
				if s, ended, err := l.terminalItemState(ctx, d.ItemID); err == nil && ended {
					state = s
				}
			}
			reason := "item already terminal"
			if state != "" {
				reason = "item already " + state
			}
			if _, err := l.saveEndedItemWork(ctx, d.LaneID, runID, d.ItemID, state, reason); err != nil {
				stop = l.retainUnpreserved(ctx, d.LaneID, runID, head, err)
			} else {
				stop = l.abandon(ctx, d.LaneID, runID, head, "item already terminal")
			}
		}
		if stop != "" {
			return retainedAfter(d.LaneID, stop)
		}
		l.reportRefSweepFailure(l.prunePreservedWork(ctx))
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	body := itemTerminalSettlement{ItemID: d.ItemID, RunID: runID, LaneID: d.LaneID, ItemState: found.State, Step: found.Step, HeadSHA: head, Landed: found.Landed}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		var state string
		if err := tx.QueryRow(`SELECT state FROM items WHERE item_id = ?`, d.ItemID).Scan(&state); err != nil {
			return err
		}
		body.ItemState = state
		body.Detail = fmt.Sprintf("%s was already %s when run %s was examined (%s): nothing was gated, landed or recorded against it", d.ItemID, state, runID, found.Step)
		if found.Landed {
			body.Detail = fmt.Sprintf("%s was already %s when run %s's landing finished: the trunk carries the change, and the item's state and verdicts were left as they were", d.ItemID, state, runID)
		}
		at := l.cfg.Now().UTC()
		// A settle-failed hold on this item is stale once the item is terminal: clear it
		// here, before the settlement is recorded, so the run is settled and not held.
		faults, err := ReadItemFaults(tx.Reader())
		if err != nil {
			return err
		}
		if f, held := faults[d.ItemID]; held && f.Reason == ReasonSettleFailed {
			if err := clearItemFault(tx, f, at); err != nil {
				return err
			}
		}
		if err := appendEffect(tx, examinationDoneKind, runID, struct{}{}, at); err != nil {
			return err
		}
		if err := appendEffect(tx, itemTerminalSettledKind, runID, body, at); err != nil {
			return err
		}
		return endItemUnfinishedRunsInTx(ctx, tx, d.ItemID, "", at)
	})
	if err != nil {
		return err
	}
	l.signalGCWake()
	l.reportf("loop: %s\n", body.Detail)
	return nil
}

// resolveElsewhere is the already-on-trunk settlement's state write, made in one short
// transaction that rereads the item first. An item landed by hand while the lander ran is
// left landed: the change is on the trunk either way, and the hand landing is the record.
func (l *Loop) resolveElsewhere(ctx context.Context, c Candidate) error {
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	commit := c.HeadSHA
	if c.HeadSHA == c.BaseSHA && c.RebasedFromHead != "" {
		commit = c.RebasedFromHead
	}
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := refuseTerminalItem(tx.Reader(), c.ItemID, "already-on-trunk"); err != nil {
			return err
		}
		_, err := item.SetStateWithReceipt(ctx, tx, c.ItemID, StateResolvedElsewhere, l.cfg.Now().UTC(), item.MoveReceipt{
			ResolvesVia: "commit:" + commit, Reason: "candidate change is already on the trunk", By: Utility,
		})
		if rejection, ok := item.RejectionOf(err); ok && rejection.Rule == "already-landed" {
			_, err = item.SetState(ctx, tx, c.ItemID, "landed", l.cfg.Now().UTC())
		}
		if err != nil {
			return err
		}
		return endItemUnfinishedRunsInTx(ctx, tx, c.ItemID, c.RunID, l.cfg.Now().UTC())
	})
}

type landedReconcileCandidate struct {
	itemID string
	ref    item.LandingReference
}

// reconcileLandedItems self-heals items stuck in `in-queue` despite having a current,
// unreverted final landed receipt in `landings` (FaultFinalReceiptOpen / invalid-tuple).
//
// It skips design items (which legitimately land companion plans while waiting on child
// tasks), conflict-answer landings, items explicitly reopened or refused after the landing,
// items with an active running attempt or landing claim, and landings whose candidate is
// still awaiting normal examination/settlement.
func (l *Loop) reconcileLandedItems(ctx context.Context, at time.Time) error {
	if l.cfg.Store == "" {
		return nil
	}
	candidates, err := l.findUnreconciledLandedItems(ctx)
	if err != nil || len(candidates) == 0 {
		return err
	}
	// Examination can finish before the landing worker records its verdict. If
	// we retire its item now, the worker sees a terminal item and skips the verdict.
	candidates = slices.DeleteFunc(candidates, func(c landedReconcileCandidate) bool {
		return l.isActive(c.ref.RunID)
	})
	if len(candidates) == 0 {
		return nil
	}
	s, err := store.Open(ctx, l.cfg.Store, false)
	if err != nil {
		return err
	}
	defer s.Close()
	if at.IsZero() {
		at = l.cfg.Now().UTC()
	}
	var healed []landedReconcileCandidate
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		declared, err := definition.ForReader(tx.Reader())
		if err != nil {
			return err
		}
		heldFaults, err := ReadItemFaults(tx.Reader())
		if err != nil {
			return err
		}
		for _, cand := range candidates {
			var state string
			if err := tx.QueryRow(`SELECT state FROM items WHERE item_id = ?`, cand.itemID).Scan(&state); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					continue
				}
				return err
			}
			if state != StateInQueue {
				continue
			}
			if declared.Parsed.Name == definition.GitLeanName {
				if !isHexSHA(cand.ref.TrunkAfter) {
					continue
				}
				resolvesVia := "commit:" + cand.ref.TrunkAfter
				reason := "reconciled item state from final landed receipt"
				if cand.ref.LandingID != "" {
					reason += " " + cand.ref.LandingID
				}
				receipt := item.MoveReceipt{
					FinishExistingLanding: true,
					By:                    Utility,
					Reason:                reason,
					ResolvesVia:           resolvesVia,
				}
				if _, err := item.SetStateWithReceipt(ctx, tx, cand.itemID, StateLanded, at, receipt); err != nil {
					return err
				}
			} else {
				if _, err := item.SetState(ctx, tx, cand.itemID, StateLanded, at); err != nil {
					return err
				}
			}
			if err := endItemUnfinishedRunsInTx(ctx, tx, cand.itemID, "", at); err != nil {
				return err
			}
			// A lost lander answer or transient settle failure left this hold behind; the final
			// receipt is proof the candidate was delivered, so the hold no longer describes the
			// item and must not outlive it (TILLR-340).
			if f, held := heldFaults[cand.itemID]; held && (f.Reason == ReasonLandHarnessError || f.Reason == ReasonSettleFailed) {
				if err := clearItemFault(tx, f, at); err != nil {
					return err
				}
			}
			healed = append(healed, cand)
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, cand := range healed {
		l.reportf("loop: reconciled %s from in-queue to landed (final receipt %s)\n", cand.itemID, cand.ref.LandingID)
	}
	return nil
}

func (l *Loop) findUnreconciledLandedItems(ctx context.Context) ([]landedReconcileCandidate, error) {
	rs, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return nil, err
	}
	defer rs.Close()

	var out []landedReconcileCandidate
	err = rs.ReadTx(ctx, func(r *store.Reader) error {
		hasItems, err := tableExists(r, "items")
		if err != nil || !hasItems {
			return err
		}
		hasLandings, err := tableExists(r, "landings")
		if err != nil || !hasLandings {
			return err
		}
		var landingCols int
		if err := r.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('landings') WHERE name IN ('landing_id', 'item_id', 'run_id', 'result', 'trunk_after')`).Scan(&landingCols); err != nil || landingCols < 5 {
			return err
		}
		var hasLandingKind bool
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('landings') WHERE name = 'kind')`).Scan(&hasLandingKind); err != nil {
			return err
		}
		finalFilter := ""
		if hasLandingKind {
			finalFilter = ` AND COALESCE(NULLIF(l.kind, ''), 'final') = 'final'`
		}
		var hasItemKind, hasIntakeSource bool
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('items') WHERE name = 'kind'), EXISTS(SELECT 1 FROM pragma_table_info('items') WHERE name = 'intake_source')`).Scan(&hasItemKind, &hasIntakeSource); err != nil {
			return err
		}
		kindExpr := `''`
		if hasItemKind {
			kindExpr = `COALESCE(i.kind, '')`
		}
		intakeExpr := `''`
		if hasIntakeSource {
			intakeExpr = `COALESCE(i.intake_source, '')`
		}

		rows, err := r.Query(`SELECT DISTINCT i.item_id, `+kindExpr+`, `+intakeExpr+`
			FROM items i
			JOIN landings l ON l.item_id = i.item_id
			WHERE i.state = ? AND l.result = 'landed'`+finalFilter+`
			ORDER BY i.item_id`, StateInQueue)
		if err != nil {
			return err
		}
		type rawCand struct {
			itemID, kind, intakeSource string
		}
		var raw []rawCand
		for rows.Next() {
			var c rawCand
			if err := rows.Scan(&c.itemID, &c.kind, &c.intakeSource); err != nil {
				rows.Close()
				return err
			}
			raw = append(raw, c)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		if len(raw) == 0 {
			return nil
		}

		hasEvents, err := tableExists(r, "events")
		if err != nil {
			return err
		}
		hasRuns, err := tableExists(r, "runs")
		if err != nil {
			return err
		}
		hasClaims, err := tableExists(r, "landing_claims")
		if err != nil {
			return err
		}
		var deliveries map[string]deliveryDecision
		if hasEvents {
			deliveries, err = readDeliveries(r)
			if err != nil {
				return err
			}
		}

		for _, c := range raw {
			if isDesignItemWithSource(c.kind, c.intakeSource, c.itemID) {
				continue
			}
			ref, err := item.CurrentLanding(r, c.itemID)
			if err != nil {
				return err
			}
			if ref == nil {
				continue
			}
			if hasRuns {
				var running bool
				if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM runs WHERE item_id = ? AND state = 'running')`, c.itemID).Scan(&running); err != nil {
					return err
				}
				if running {
					continue
				}
			}
			if hasClaims {
				var claimed bool
				if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM landing_claims WHERE item_id = ?)`, c.itemID).Scan(&claimed); err != nil {
					return err
				}
				if claimed {
					continue
				}
			}
			if hasEvents {
				if ref.RunID != "" {
					// Skip conflict-answer landings recorded against the blocked item.
					var isConflictAnswer bool
					if err := r.QueryRow(`SELECT EXISTS(
						SELECT 1 FROM events
						WHERE kind = 'item.conflict'
						  AND object_id = ?
						  AND json_extract(payload, '$.design_run_id') = ?
					)`, c.itemID, ref.RunID).Scan(&isConflictAnswer); err != nil {
						return err
					}
					if isConflictAnswer {
						continue
					}
					// Skip partial fork-part landings of a mixed delivery whose repo part has not landed yet.
					if d, ok := deliveries[c.itemID]; ok && d.ForkRun != "" && d.ForkRun == ref.RunID {
						continue
					}
					// Resume reuses the run ID. An earlier segment's examination
					// cannot settle a candidate recorded after it.
					var awaitingExamine bool
					if err := r.QueryRow(`SELECT EXISTS(
						SELECT 1 FROM events WHERE kind = ? AND object_id = ?
						AND seq > COALESCE((
							SELECT MAX(seq) FROM events WHERE kind = ? AND object_id = ?
						), 0)
					)`, candidateReadyKind, ref.RunID, examinationDoneKind, ref.RunID).Scan(&awaitingExamine); err != nil {
						return err
					}
					if awaitingExamine {
						continue
					}
				}
				if ref.EventSeq > 0 {
					// Skip items added or explicitly transitioned back from landed to in-queue after this landing.
					var returned int64
					if err := r.QueryRow(`SELECT COALESCE(MAX(seq), 0) FROM (
						SELECT seq, kind, json_extract(payload, '$.state') AS state,
						  json_extract(payload, '$.lifecycle_action') AS action,
						  LAG(json_extract(payload, '$.state')) OVER (ORDER BY seq) AS previous
						FROM events WHERE object_type = 'item' AND object_id = ? AND kind IN ('item.add', 'item.update')
					) WHERE state = 'in-queue' AND (kind = 'item.add' OR previous = 'landed' OR action IN ('state', 'reopen'))`, c.itemID).Scan(&returned); err != nil {
						return err
					}
					if returned > ref.EventSeq {
						continue
					}
					// Skip items refused after this landing (e.g., post-landing live-run failure or revert).
					var refusedAfter bool
					if err := r.QueryRow(`SELECT EXISTS(
						SELECT 1 FROM events
						WHERE kind = ? AND seq > ? AND json_extract(payload, '$.item_id') = ?
					)`, RefusalKind, ref.EventSeq, c.itemID).Scan(&refusedAfter); err != nil {
						return err
					}
					if refusedAfter {
						continue
					}
				}
			}
			out = append(out, landedReconcileCandidate{itemID: c.itemID, ref: *ref})
		}
		return nil
	})
	return out, err
}

func isHexSHA(s string) bool {
	if len(s) < 7 || len(s) > 40 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

// releaseTerminalSettleFaults clears active settle-failed holds whose item is already
// lifecycle-finished, closed included. Such a hold only refuses a settlement the finished
// item no longer takes. Clearing it leaves the item in its finished state: nothing is reopened.
func (l *Loop) releaseTerminalSettleFaults(ctx context.Context) error {
	if l.cfg.Store == "" {
		return nil
	}
	st, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer st.Close()
	at := l.cfg.Now().UTC()
	var cleared []ItemFault
	err = st.WriteTx(ctx, func(tx *store.Tx) error {
		faults, err := ReadItemFaults(tx.Reader())
		if err != nil {
			return err
		}
		var ids []string
		for id, f := range faults {
			if f.Reason == ReasonSettleFailed {
				ids = append(ids, id)
			}
		}
		if len(ids) == 0 {
			return nil
		}
		slices.Sort(ids)
		declared, err := definition.ForReader(tx.Reader())
		if err != nil {
			return err
		}
		for _, id := range ids {
			state, kind, err := readItemStateAndKind(tx.Reader(), id)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			if !lifecycleFor(declared.Parsed, kind).IsFinished(state) {
				continue
			}
			f := faults[id]
			if err := clearItemFault(tx, f, at); err != nil {
				return err
			}
			cleared = append(cleared, f)
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, f := range cleared {
		l.reportf("loop: cleared stale %s hold on finished item %s; the item stays finished\n", f.Reason, f.ItemID)
	}
	return nil
}
