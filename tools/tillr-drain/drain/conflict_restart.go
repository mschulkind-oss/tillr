package drain

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/tlog"
)

// D-JL12 (docs/reference/tillr-judge-and-lifecycle.md, row 1a): the second identical squash
// conflict of a retry cycle discards the candidate and returns the item so the planner
// starts a fresh attempt of its workflow from the first stage, on the current trunk. Only
// when that fresh attempt conflicts at landing does the item park for the operator. A
// retry cycle is the runs since the item's latest `tillr drain retry`.

func init() {
	if err := event.Register(candidateDiscardedKind, Utility); err != nil {
		panic(err)
	}
}

// conflictCycle is what the item's current retry cycle holds, as the conflict rules read it.
type conflictCycle struct {
	// restarted is true when an earlier run of the cycle ended in a conflict restart.
	restarted bool
	// chain is the cycle's endings, in run order.
	chain []chainEnding
	// decisions are the decisions that dispatched the item's runs.
	decisions map[string]Decision
}

// readConflictCycle answers the item's endings since its latest retry authorization, with
// whether one of them was a conflict restart. The run the authorization supersedes closes
// the earlier cycle, and is not part of the new one.
func readConflictCycle(r *store.Reader, history runHistory, itemID string) (conflictCycle, error) {
	runIDs, err := readItemRunIDs(r, itemID)
	if err != nil {
		return conflictCycle{}, err
	}
	var byRun map[string]*pendingWork
	if st, ok, err := readPendingHistoryStateIfCached(r); err == nil && ok && st != nil {
		byRun = st.ByRun
	}
	priors, err := readPriorRunsWithOutcomesForItems(r, []string{itemID}, runIDs, byRun, nil)
	if err != nil {
		return conflictCycle{}, err
	}
	decisions, err := readInputDecisionsForRuns(r, runIDs)
	if err != nil {
		return conflictCycle{}, err
	}
	retries, err := readRetries(r)
	if err != nil {
		return conflictCycle{}, err
	}
	runs := priors[itemID]
	start := 0
	if row, ok := retries[itemID]; ok {
		for i, prior := range runs {
			if prior.RunID == row.SupersedesRunID {
				start = i + 1
			}
		}
	}
	cycle := conflictCycle{decisions: decisions}
	for _, prior := range runs[start:] {
		e, ok := history.Endings[prior.RunID]
		if !ok {
			continue
		}
		if e.Step == RefusalConflict && e.Restart {
			cycle.restarted = true
		}
		cycle.chain = append(cycle.chain, chainEnding{RunID: prior.RunID, Producer: producerOf(decisions[prior.RunID]), Cause: e.Step, Key: e.Evidence})
	}
	return cycle, nil
}

// conflictCycleOf reads the cycle of the candidate's item.
func (l *Loop) conflictCycleOf(ctx context.Context, itemID string) (conflictCycle, error) {
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return conflictCycle{}, readFailure(err)
	}
	defer s.Close()
	var cycle conflictCycle
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		history, err := readRunHistoryForItem(r, itemID)
		if err != nil {
			return err
		}
		cycle, err = readConflictCycle(r, history, itemID)
		return err
	})
	return cycle, err
}

// restartConflicted discards a candidate whose conflict repeated an earlier conflict of the
// retry cycle and returns the item to the planner. It pins the candidate, resets the lane to
// the current trunk, records the conflict as a restart (which answers the candidate's open
// landing call), and releases the dirty and repair holds recorded for the run. The planner
// then dispatches the item's workflow from its first stage (returnedEnding).
func (l *Loop) restartConflicted(ctx context.Context, candidate Candidate, landed LandOutcome, key, mainSHA string, successor *Decision) (err error) {
	ctx, span := tlog.Start(ctx, tlog.DrainRestart, tlog.Debug, "restart_conflicted", tlog.Int("conflict_path_count", len(landed.ConflictPaths)))
	defer func() { span.End(tlogOutcome(err)) }()
	if err := l.pinCandidateHead(ctx, candidate); err != nil {
		return err
	}
	if err := l.preserveWork(ctx, candidate.LaneID, candidate.RunID, "candidate conflicted twice during landing"); err != nil {
		return err
	}
	revision := l.trunkRef()
	if mainSHA != "" {
		revision = mainSHA
	}
	if err := l.resetLaneTo(ctx, candidate.LaneID, revision); err != nil {
		return err
	}
	if err := l.recordConflictRestart(ctx, candidate, landed, key, successor); err != nil {
		return err
	}
	l.reportf("loop: %s conflicted twice with the same paths and hunks; the candidate is discarded and the item restarts from the current trunk\n", candidate.ItemID)
	return nil
}

func (l *Loop) recordConflictRestart(ctx context.Context, candidate Candidate, landed LandOutcome, key string, successor *Decision) (err error) {
	ctx, span := tlog.Start(ctx, tlog.DrainRestart, tlog.Debug, "record_conflict_restart", tlog.Int("conflict_path_count", len(landed.ConflictPaths)))
	defer func() { span.End(tlogOutcome(err)) }()
	if err := l.checkItemTerminal(ctx, candidate.ItemID, "conflict"); err != nil {
		return err
	}
	payload := refusalPayload{
		Detail:        strings.Join(landed.ConflictPaths, "\n"),
		Step:          RefusalConflict,
		ItemID:        candidate.ItemID,
		LaneID:        candidate.LaneID,
		TickID:        candidate.TickID,
		ConflictPaths: landed.ConflictPaths,
		Evidence:      key,
		Restart:       true,
	}
	if nodeBaseSHA := rebaseConflictNodeBaseSHA(candidate); nodeBaseSHA != "" && landed.RebaseTargetSHA != "" {
		payload.RebaseNodeBaseSHA = nodeBaseSHA
		payload.RebaseTrunkSHA = landed.RebaseTargetSHA
	}
	payload.RefusalCauses = computeRefusalCauses(payload)
	l.attachRepairedChecks(ctx, &payload)
	l.attachMechanicReadings(ctx, &payload)
	at := l.cfg.Now().UTC()
	return l.writeConflictRefusal(ctx, candidate.RunID, payload, successor, at, func(tx *store.Tx) error {
		if err := closeLandingCall(tx, candidate.RunID, "conflict-restart", at); err != nil {
			return err
		}
		return appendEffect(tx, candidateDiscardedKind, candidate.RunID, struct{}{}, at)
	})
}

// closeLandingCall closes the run's open landing call without an answer: the candidate it
// offered is discarded, so no later run is handed a reply about it.
func closeLandingCall(tx *store.Tx, runID, reason string, at time.Time) error {
	var id string
	err := tx.QueryRow(
		`SELECT o.object_id FROM events o
		 WHERE o.kind=? AND o.object_type='call' AND json_extract(o.payload,'$.run_id')=?
		   AND NOT EXISTS (SELECT 1 FROM events e WHERE e.object_type='call' AND e.object_id=o.object_id AND e.kind IN (?,?))
		 ORDER BY o.seq DESC LIMIT 1`,
		callOffered, runID, callAnswered, callClosed,
	).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, kind := range []string{callAnswered, callClosed} {
		seen, err := judgmentSeen(tx, kind, "call", id)
		if err != nil {
			return err
		}
		if seen != 0 {
			return nil
		}
	}
	return appendLandingCallEvent(tx, callClosed, id, landingCallClose{Reason: reason}, at)
}

func rebaseConflictNodeBaseSHA(candidate Candidate) string {
	if candidate.WorkerHeadSHA != "" {
		return candidate.WorkerHeadSHA
	}
	return candidate.HeadSHA
}

// rebaseConflictPairSeenInCycle reports a durable mechanical rebase conflict on the exact
// item and pair after the latest retry or fault-clear boundary. Candidate regating makes a
// same-run refusal obsolete, so it cannot trip a repeat after fresh authorization.
func (l *Loop) rebaseConflictPairSeenInCycle(ctx context.Context, itemID, nodeBaseSHA, trunkSHA string) (priorRunID string, seen bool, err error) {
	if l.cfg.Store == "" || itemID == "" || nodeBaseSHA == "" || trunkSHA == "" {
		return "", false, nil
	}
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return "", false, readFailure(err)
	}
	defer s.Close()
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		cycleStartSeq, err := rebaseConflictCycleStart(r, itemID)
		if err != nil {
			return err
		}
		err = r.QueryRow(`SELECT e.object_id FROM events e
 WHERE e.kind=? AND e.object_type='run' AND e.seq>? AND json_valid(e.payload)
   AND json_extract(e.payload,'$.item_id')=?
   AND json_extract(e.payload,'$.step')=?
   AND json_extract(e.payload,'$.rebase_node_base_sha')=?
   AND json_extract(e.payload,'$.rebase_trunk_sha')=?
   AND e.seq > COALESCE((SELECT MAX(r.seq) FROM events r
       WHERE r.object_type='run' AND r.object_id=e.object_id AND r.kind=?),0)
 ORDER BY e.seq DESC LIMIT 1`,
			RefusalKind, cycleStartSeq, itemID, RefusalConflict, nodeBaseSHA, trunkSHA, storelog.CandidateRegateKind).Scan(&priorRunID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		seen = true
		return nil
	})
	return priorRunID, seen, err
}

func rebaseConflictCycleStart(r *store.Reader, itemID string) (int64, error) {
	var cycleStartSeq int64
	retries, err := readRetriesForItems(r, []string{itemID})
	if err != nil {
		return 0, err
	}
	if retry, ok := retries[itemID]; ok && retry.SupersedesRunID != "" {
		if err := r.QueryRow(`SELECT COALESCE(MAX(seq),0) FROM events
 WHERE object_type='run' AND object_id=?`, retry.SupersedesRunID).Scan(&cycleStartSeq); err != nil {
			return 0, err
		}
	}
	var faultClearSeq int64
	if err := r.QueryRow(`SELECT COALESCE(MAX(seq),0) FROM events
 WHERE kind=? AND object_type='item' AND object_id=?`, itemFaultClearedKind, itemID).Scan(&faultClearSeq); err != nil {
		return 0, err
	}
	if faultClearSeq > cycleStartSeq {
		cycleStartSeq = faultClearSeq
	}
	return cycleStartSeq, nil
}

// holdRepeatedRebaseConflict stops the deterministic repeat rather than sending the same
// immutable commit through the same immutable rebase again.
func (l *Loop) holdRepeatedRebaseConflict(ctx context.Context, candidate Candidate, landed LandOutcome, priorRunID string, successor *Decision) (err error) {
	ctx, span := tlog.Start(ctx, tlog.DrainRestart, tlog.Debug, "hold_repeated_rebase_conflict", tlog.Int("conflict_path_count", len(landed.ConflictPaths)))
	defer func() { span.End(tlogOutcome(err)) }()
	if err := l.pinCandidateHead(ctx, candidate); err != nil {
		return err
	}
	nodeBaseSHA := rebaseConflictNodeBaseSHA(candidate)
	detail := fmt.Sprintf("repeated rebase conflict on identical pair (node_base_sha=%s, trunk_sha=%s); prior conflict run %s", nodeBaseSHA, landed.RebaseTargetSHA, priorRunID)
	if paths := conflictPaths(landed.ConflictPaths); len(paths) > 0 {
		detail += "; paths: " + strings.Join(paths, ", ")
	}
	if successor == nil {
		return l.holdItemFault(ctx, candidate, ReasonSettleFailed, detail)
	}
	faultRunID := candidate.RunID
	if successor.RunRequest != nil && successor.RunRequest.RunID != "" {
		faultRunID = successor.RunRequest.RunID
	}
	f := ItemFault{
		ItemID:        candidate.ItemID,
		RunID:         faultRunID,
		LaneID:        candidate.LaneID,
		HeadSHA:       candidate.HeadSHA,
		WorkerHeadSHA: candidate.WorkerHeadSHA,
		Reason:        ReasonStageFailed,
		Detail:        detail,
	}
	f.DeclareClearingFact()
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	at := l.cfg.Now().UTC()
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := retireConflictedSuccessor(tx, successor, at); err != nil {
			return err
		}
		_, err := l.appendItemFaultTx(tx, f)
		return err
	})
	if err == nil {
		l.reportf("loop: holding %s (%s, run %s, lane %s): %s\n", candidate.ItemID, f.Reason, f.RunID, f.LaneID, detail)
	}
	return err
}

// restartBrief is the brief section of a fresh attempt that follows a conflict restart. It
// carries no conflict-fix instruction: the earlier attempt is not continued, and the item's
// own source reference above is what the attempt builds from.
func restartBrief(e ReturnedEnding) string {
	var b strings.Builder
	b.WriteString("\n## Earlier attempt\n\n")
	fmt.Fprintf(&b, "This is a fresh attempt from the current trunk. The item's earlier attempt, ending with run %s, conflicted twice with the trunk at landing, so it was discarded and nothing of it carries over. This is not a count against the item: build the item's work again from the current trunk, as this brief states it.\n", e.RunID)
	if paths := conflictPaths(strings.Split(strings.TrimSpace(e.Detail), "\n")); len(paths) > 0 {
		b.WriteString("\nThe paths that conflicted:\n\n")
		for _, p := range paths {
			fmt.Fprintf(&b, "- `%s`\n", p)
		}
	}
	fmt.Fprintf(&b, "\nThe discarded candidate is pinned at `refs/tillr/runs/%s`; read it with `git show` if it helps, and do not move the ref.\n", e.RunID)
	b.WriteString("\n" + ObstacleContract + "\n")
	return b.String()
}
