package drain

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr-drain/internal/holdalert"
	"github.com/mschulkind-oss/tillr-drain/internal/holdlifecycle"
	"github.com/mschulkind-oss/tillr-drain/internal/itemfaultclear"
	"github.com/mschulkind-oss/tillr-drain/internal/lanepool"
	"github.com/mschulkind-oss/tillr-drain/internal/selfheal"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/statepartition"
	"github.com/mschulkind-oss/tillr/store"
)

var (
	errItemFaultHeld   = errors.New("item fault held")
	errStoreReadFailed = errors.New("store read failed")
)

type storeReadError struct {
	err error
}

func (e *storeReadError) Error() string        { return e.err.Error() }
func (e *storeReadError) Unwrap() error        { return e.err }
func (e *storeReadError) Is(target error) bool { return target == errStoreReadFailed }

func storeReadErr(err error) error {
	if err == nil {
		return nil
	}
	return &storeReadError{err: err}
}

func isStoreReadFailure(err error) bool {
	return errors.Is(err, errStoreReadFailed)
}

func isStoreSchemaNewerError(err error) bool {
	return err != nil && strings.Contains(err.Error(), "is newer than supported version")
}

func (l *Loop) holdItemFault(ctx context.Context, c Candidate, reason, detail string) error {
	return l.holdItemFaultClaim(ctx, c, reason, detail, false)
}

// holdItemFaultClaim records the fault. When retractStaged is set, the unlaunched claim of
// the run is retracted in the same write (see retractStageFailedClaim).
func (l *Loop) holdItemFaultClaim(ctx context.Context, c Candidate, reason, detail string, retractStaged bool) error {
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	f := ItemFault{ItemID: c.ItemID, RunID: c.RunID, LaneID: c.LaneID, HeadSHA: c.HeadSHA, WorkerHeadSHA: c.WorkerHeadSHA, Reason: reason, Detail: detail}
	f.DeclareClearingFact()
	if reason == ReasonGateStalled || reason == StopGateHarnessError || reason == ReasonInstalledGateFault {
		f.GateDigest = l.installedGateDigest()
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		var err error
		f.Seq, err = l.appendItemFaultTx(tx, f)
		if err != nil {
			return err
		}
		if err := retractRefusedRunClaim(tx, f, l.cfg.Now().UTC()); err != nil {
			return err
		}
		if retractStaged {
			return retractStageFailedClaim(ctx, tx, f, l.cfg.Now().UTC())
		}
		return nil
	})
	if err == nil {
		if reason == ReasonPreserveFailed || reason == ReasonDecisionCollision || reason == ReasonStaleBase {
			detail = faultClearDetail(f, l.cfg.Store)
		}
		l.reportf("loop: holding %s (%s, run %s, lane %s): %s\n", c.ItemID, reason, c.RunID, c.LaneID, detail)
		if reason == ReasonStageFailed || reason == ReasonSettleFailed || reason == ReasonPackSyncFailed {
			l.reportf("loop: %s mover: %s\n", c.ItemID, f.CompleteMover(holdrules.For(reason).Mover, l.cfg.Store))
		}
	}
	return err
}

// holdSyncItemFault records a whole-document sync fault on an item. The terminal check runs in
// the same write transaction that appends the fault, so an item that finishes after the sync
// read it is skipped rather than held. It reports whether the fault was recorded.
func (l *Loop) holdSyncItemFault(ctx context.Context, itemID, detail string) (bool, error) {
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return false, err
	}
	defer s.Close()
	recorded := false
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := refuseTerminalItem(tx.Reader(), itemID, ReasonDefinitionSyncFailed); err != nil {
			if asItemTerminal(err) != nil {
				return nil
			}
			return err
		}
		f := ItemFault{ItemID: itemID, Reason: ReasonDefinitionSyncFailed, Detail: detail}
		f.DeclareClearingFact()
		recorded = true
		_, err := l.appendItemFaultTx(tx, f)
		return err
	})
	return recorded, err
}

func (l *Loop) holdItemFaultTx(tx *store.Tx, c Candidate, reason, detail string) error {
	f := ItemFault{ItemID: c.ItemID, RunID: c.RunID, LaneID: c.LaneID, HeadSHA: c.HeadSHA, WorkerHeadSHA: c.WorkerHeadSHA, Reason: reason, Detail: detail}
	f.DeclareClearingFact()
	return l.recordItemFaultTx(tx, f)
}

func (l *Loop) recordItemFaultTx(tx *store.Tx, f ItemFault) error {
	_, err := l.appendItemFaultTx(tx, f)
	return err
}

// appendItemFaultTx returns the active fault's sequence, including on a duplicate.
func (l *Loop) appendItemFaultTx(tx *store.Tx, f ItemFault) (int64, error) {
	res, err := holdlifecycle.Step(context.Background(), holdlifecycle.StateUnheld, holdlifecycle.EventRaiseFault, holdlifecycle.RaiseFaultInput{
		ItemID:      f.ItemID,
		FaultReason: f.Reason,
		FaultRunID:  f.RunID,
	}, holdlifecycle.DefaultHandlers{})
	if err != nil {
		return 0, fmt.Errorf("raise item fault %q through hold lifecycle: %w", f.Reason, err)
	}
	if !res.To.IsHeld() {
		return 0, fmt.Errorf("raise item fault %q through hold lifecycle: non-held state %s", f.Reason, res.To)
	}
	if err := requireHold(tx.Reader(), f.Reason); err != nil {
		return 0, err
	}
	if f.RunID != "" {
		if err := refuseTerminalItem(tx.Reader(), f.ItemID, f.Reason); err != nil {
			return 0, err
		}
	}
	faults, err := ReadItemFaults(tx.Reader())
	if err != nil {
		return 0, err
	}
	if isRoutineDefectEscalatable(f.Reason) && (f.ClearKind == "" || f.ClearKind == "none") && !l.nonLanding && f.ItemID != "" && !IsDefectItem(f.ItemID) && !IsTrunkFixer(f.ItemID) && l.hasDrainSource() {
		if defectID := l.fileRoutineHoldDefectTx(tx, f); defectID != "" {
			f.ClearKind = "item"
			f.ClearItem = defectID
		}
	}
	if prior, ok := faults[f.ItemID]; ok {
		seq := prior.Seq
		prior.Seq, prior.AtMS = 0, 0
		if prior == f || prior.Reason == reasonVerifyTriage && f.Reason == reasonVerifyTriage {
			return seq, nil
		}
	}
	if f.Reason == ReasonCandidateMismatch && f.RunID != "" {
		var clearedRaw []byte
		err := tx.Reader().QueryRow(`SELECT payload FROM events
			WHERE kind=? AND object_type='item' AND object_id=?
			  AND json_extract(payload, '$.reason')=? AND json_extract(payload, '$.run_id')=?
			ORDER BY seq DESC LIMIT 1`, itemFaultClearedKind, f.ItemID, f.Reason, f.RunID).Scan(&clearedRaw)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return 0, err
		}
		if err == nil {
			var cleared ItemFault
			if err := json.Unmarshal(clearedRaw, &cleared); err != nil {
				return 0, err
			}
			cleared.Seq, cleared.AtMS = 0, 0
			if cleared == f {
				return 0, nil
			}
		}
	}
	body, err := l.marshalItemFaultPayload(f)
	if err != nil {
		return 0, err
	}
	seq, err := tx.Append(event.Event{Kind: itemFaultKind, ObjectType: "item", ObjectID: &f.ItemID, Payload: body, At: l.cfg.Now().UTC()})
	if err != nil {
		return 0, err
	}
	if _, err := item.RecordHold(tx, item.HoldRecord{
		ItemID:           f.ItemID,
		Cause:            item.HoldCauseItemFault,
		AuthorizedMover:  "operator",
		ReleasePredicate: f.Reason,
	}, l.cfg.Now().UTC()); err != nil {
		return 0, err
	}
	// An item clearing fact is also a scheduling edge: the faulted item waits on the blocker.
	return seq, itemfaultclear.RecordEdge(tx, f)
}

// SelfHealRetryBy marks retry authorizations recorded automatically by the drain
// self-healer for interrupted run-unjudged and run-link-missing runs.
const SelfHealRetryBy = selfheal.RetryBy

func (l *Loop) currentBuildHash() (string, bool) {
	h, err := l.build.Hash()
	if err != nil || h == "" {
		return "", false
	}
	return h, l.build.Named()
}

func (l *Loop) marshalItemFaultPayload(f ItemFault) ([]byte, error) {
	hash, _ := l.currentBuildHash()
	return selfheal.MarshalItemFaultPayload(f, hash)
}

func (l *Loop) releasePreUpgradeSettleFaults(ctx context.Context) error {
	currentHash, named := l.currentBuildHash()
	return selfheal.ReleasePreUpgradeSettleFaults(ctx, l.cfg.Store, currentHash, named, l.cfg.Now().UTC(), l.reportf)
}

func isRoutineDefectEscalatable(reason string) bool {
	switch reason {
	case ReasonStageFailed, ReasonSettleFailed,
		ReasonCandidateRecordIncomplete, ReasonResumeFailed, ReasonJudgeUnreadable,
		ReasonRunLinkMissing:
		return true
	default:
		return false
	}
}

// hasDrainSource reports whether the operated repository holds tillr-drain's source
// at tools/tillr-drain/.
func (l *Loop) hasDrainSource() bool {
	if l.cfg.Root == "" {
		return false
	}
	info, err := os.Stat(filepath.Join(l.cfg.Root, "tools", "tillr-drain"))
	return err == nil && info.IsDir()
}

func (l *Loop) fileRoutineHoldDefectTx(tx *store.Tx, f ItemFault) string {
	if !l.hasDrainSource() {
		return ""
	}
	dedupKey := "drain-hold:" + f.Reason + routineHoldCauseSuffix(f.Detail)
	title := fmt.Sprintf("Fix drain %s hold", f.Reason)
	words := fmt.Sprintf("Item %s hit %s (run %s, lane %s): %s\n\nDiagnose and fix the underlying drain/machinery fault so %s clears automatically.\n",
		f.ItemID, f.Reason, f.RunID, f.LaneID, f.Detail, f.Reason)
	env, err := item.FileRequest(context.Background(), tx, item.RequestFiling{
		Words:        []byte(words),
		Title:        title,
		Seat:         item.SeatBuild,
		Workflow:     item.SingleWorkerWorkflow,
		FiledBy:      "tillr-drain",
		DedupKey:     dedupKey,
		IntakeSource: item.IntakeSourceAlertTriage,
		Ordinary:     true,
		Destination:  item.Destination{To: "last"},
		At:           l.cfg.Now().UTC(),
		By:           "tillr-drain",
		Via:          "tillr-drain",
	})
	if err != nil {
		return ""
	}
	var payload struct {
		ItemID string `json:"item_id"`
	}
	if jsonErr := json.Unmarshal(env.Payload, &payload); jsonErr != nil {
		return ""
	}
	return payload.ItemID
}

var (
	causeItemID = regexp.MustCompile(`item-[a-z0-9][a-z0-9-]*`)
	causeRunID  = regexp.MustCompile(`run-[a-z0-9][a-z0-9-]*`)
	causeHex    = regexp.MustCompile(`\b[0-9a-f]{7,}\b`)
	causeDigits = regexp.MustCompile(`[0-9]+`)
)

// routineHoldCauseSuffix scopes a defect's dedup key to its root cause: the fault detail with
// item ids, run ids, hashes and numbers masked, so two items failing the same way share one
// defect while a different failure under the same reason files its own.
func routineHoldCauseSuffix(detail string) string {
	d := strings.ToLower(strings.TrimSpace(detail))
	if d == "" {
		return ""
	}
	d = causeItemID.ReplaceAllString(d, "item")
	d = causeRunID.ReplaceAllString(d, "run")
	d = causeHex.ReplaceAllString(d, "#")
	d = causeDigits.ReplaceAllString(d, "#")
	d = strings.Join(strings.Fields(d), " ")
	sum := sha256.Sum256([]byte(d))
	return ":" + hex.EncodeToString(sum[:6])
}

// clearLandedItemFaults clears each fault whose item clearing fact has landed. The git
// ancestry it needs is gathered before the write lock is taken; the write re-reads the stored
// faults and blockers inside its transaction.
func (l *Loop) clearLandedItemFaults(ctx context.Context) error {
	if l.cfg.Store == "" {
		return nil
	}
	facts := newGitFacts()
	contains := func(descendant, ancestor string) bool {
		return facts.gather(ancestorKey(ancestor, descendant), func() bool {
			return l.commitContains(ctx, descendant, ancestor)
		})
	}
	sweep := func(tx *store.Tx) error {
		_, err := itemfaultclear.Sweep(tx, l.cfg.Now().UTC(), func(descendant, ancestor string) bool {
			return facts.answer(ancestorKey(ancestor, descendant))
		})
		return err
	}
	return runWithGitFacts(facts, func() (bool, error) {
		var due bool
		err := l.readStore(ctx, func(r *store.Reader) (err error) {
			due, err = itemfaultclear.AnyDue(r, contains)
			return err
		})
		if err == nil {
			err = ctx.Err()
		}
		return due, err
	}, func() error {
		s, err := store.Open(ctx, l.cfg.Store, true)
		if err != nil {
			return err
		}
		defer s.Close()
		return s.WriteTx(ctx, func(tx *store.Tx) error {
			if err := sweep(tx); err != nil {
				return err
			}
			return facts.missedErr()
		})
	})
}

// commitContains reports whether descendant is ancestor or a commit after it in this
// checkout's history. A commit git cannot resolve is not contained. ctx cancels the git run.
func (l *Loop) commitContains(ctx context.Context, descendant, ancestor string) bool {
	if len(descendant) < 7 || len(ancestor) < 7 {
		return false
	}
	return exec.CommandContext(ctx, "git", "-C", l.cfg.Root, "merge-base", "--is-ancestor", ancestor, descendant).Run() == nil
}

// observeRunningWithoutRun records the drain.running-without-run events behind the shipped
// drain-running-without-run rule. It reads first and opens a write only when an event is due.
func (l *Loop) observeRunningWithoutRun(ctx context.Context) error {
	if l.cfg.Store == "" {
		return nil
	}
	live := func() (map[string]bool, error) {
		here, err := l.currentLoopOwner()
		if err != nil {
			return nil, err
		}
		procs, err := l.liveRunWorkers(l.cfg.Store, "", here)
		if err != nil {
			return nil, err
		}
		out := map[string]bool{}
		for _, proc := range procs {
			out[proc.RunID] = true
		}
		return out, nil
	}
	at := l.cfg.Now().UTC()
	var changes []holdalert.Change
	if err := l.readStore(ctx, func(r *store.Reader) (err error) {
		var declared *definition.Record
		cache := map[string]bool{}
		changes, err = holdalert.Plan(r, live, func(r *store.Reader, id string) (bool, error) {
			return itemEndedInStore(r, id, &declared, cache)
		}, at, holdalert.RunningGrace)
		return err
	}); err != nil || len(changes) == 0 {
		return err
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		// Pure liveness bookkeeping: the pass that found these changes already has them.
		tx.SuppressNotify()
		return holdalert.Apply(tx, changes, at)
	})
}

const defaultRunCommittedPollInterval = 15 * time.Second

func (l *Loop) observeRunCommitted(ctx context.Context) error {
	if l.cfg.Store == "" || l.cfg.LaneRoot == "" {
		return nil
	}
	at := l.cfg.Now().UTC()
	var snap holdalert.CommittedSnapshot
	if err := l.readStore(ctx, func(r *store.Reader) error {
		var err error
		snap, err = holdalert.ReadCommittedSnapshot(r)
		return err
	}); err != nil {
		return err
	}
	if len(snap.Live) == 0 && len(snap.Open) == 0 {
		l.mu.Lock()
		clear(l.runCommittedChecked)
		clear(l.runCommittedCache)
		l.mu.Unlock()
		return nil
	}
	activeLanes := make(map[string]bool, len(snap.Live)+len(snap.Open))
	for _, r := range snap.Live {
		if r.LaneID != "" {
			activeLanes[r.LaneID] = true
		}
	}
	for _, laneID := range snap.Open {
		if laneID != "" {
			activeLanes[laneID] = true
		}
	}
	interval := defaultRunCommittedPollInterval
	if l.cfg.StorePollInterval > 0 && l.cfg.StorePollInterval < interval {
		interval = l.cfg.StorePollInterval
	}
	l.mu.Lock()
	for laneID := range l.runCommittedChecked {
		if !activeLanes[laneID] {
			delete(l.runCommittedChecked, laneID)
			delete(l.runCommittedCache, laneID)
		}
	}
	l.mu.Unlock()

	inspectLane := func(laneID string) (holdalert.LaneCommitState, error) {
		l.mu.Lock()
		last := l.runCommittedChecked[laneID]
		cached, hasCached := l.runCommittedCache[laneID]
		l.mu.Unlock()
		if hasCached && !last.IsZero() && at.Sub(last) < interval {
			return cached, nil
		}

		wt := filepath.Join(l.cfg.LaneRoot, laneID, "worktree")
		base := strings.TrimSpace(l.laneFile(laneID, BaseSHAFile))
		if base == "" {
			return holdalert.LaneCommitState{}, nil
		}
		metaOut, err := exec.CommandContext(ctx, "git", "--no-optional-locks", "-C", wt, "show", "-s", "--format=%H%n%ct", "HEAD").Output()
		if err != nil {
			return holdalert.LaneCommitState{}, err
		}
		parts := strings.Split(strings.TrimSpace(string(metaOut)), "\n")
		if len(parts) < 2 {
			return holdalert.LaneCommitState{}, nil
		}
		head := strings.TrimSpace(parts[0])
		if head == "" || head == base {
			state := holdalert.LaneCommitState{BaseSHA: base, HeadSHA: head}
			l.recordRunCommittedCache(laneID, at, state)
			return state, nil
		}
		sec, err := strconv.ParseInt(strings.TrimSpace(parts[1]), 10, 64)
		if err != nil {
			return holdalert.LaneCommitState{}, err
		}
		statusOut, err := exec.CommandContext(ctx, "git", "--no-optional-locks", "-C", wt, "status", "--porcelain=v1", "--untracked-files=normal").Output()
		if err != nil {
			return holdalert.LaneCommitState{}, err
		}
		clean := strings.TrimSpace(string(statusOut)) == ""
		state := holdalert.LaneCommitState{
			BaseSHA:  base,
			HeadSHA:  head,
			Clean:    clean,
			CommitAt: time.Unix(sec, 0).UTC(),
		}
		l.recordRunCommittedCache(laneID, at, state)
		return state, nil
	}
	changes := holdalert.PlanCommittedSnapshot(snap, inspectLane, at)
	if len(changes) == 0 {
		return nil
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		tx.SuppressNotify()
		return holdalert.ApplyCommitted(tx, changes, at)
	})
}

func (l *Loop) recordRunCommittedCache(laneID string, at time.Time, state holdalert.LaneCommitState) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.runCommittedChecked == nil {
		l.runCommittedChecked = make(map[string]time.Time)
	}
	if l.runCommittedCache == nil {
		l.runCommittedCache = make(map[string]holdalert.LaneCommitState)
	}
	l.runCommittedChecked[laneID] = at
	l.runCommittedCache[laneID] = state
}

// ClearItemFault acknowledges a diagnosed fault, binding the act to the latest
// fault's sequence so a stale command cannot clear a newer conviction.
func ClearItemFault(tx *store.Tx, itemID string, seq int64, at time.Time) error {
	_, err := ClearItemFaultHold(tx, itemID, seq, at)
	return err
}

// ClearItemFaultHold acknowledges a diagnosed fault, binding the act to the
// latest fault's sequence so a stale command cannot clear a newer conviction,
// and returns the cleared hold.
func ClearItemFaultHold(tx *store.Tx, itemID string, seq int64, at time.Time) (ItemFault, error) {
	return ClearItemFaultHoldBy(tx, itemID, seq, at, "operator")
}

// ClearItemFaultHoldBy is ClearItemFaultHold recording who cleared the fault as `by` on
// the drain.item-fault-cleared event. An operator's clearing also records hand-action kind 4.
func ClearItemFaultHoldBy(tx *store.Tx, itemID string, seq int64, at time.Time, by string) (ItemFault, error) {
	faults, err := ReadItemFaults(tx.Reader())
	if err != nil {
		return ItemFault{}, err
	}
	f, ok := faults[itemID]
	if !ok {
		return ItemFault{}, Usagef("item %q has no fault hold", itemID)
	}
	if f.Seq != seq {
		return ItemFault{}, Usagef("item %q has fault %d, not %d; inspect waiting again", itemID, f.Seq, seq)
	}
	if f.Reason == reasonVerifyTriage {
		return ItemFault{}, Usagef("item %q is held for verifier triage; %s", itemID, f.ClearCommand(""))
	}
	part, partErr := statepartition.PartitionSnapshotForItems(tx.Reader(), []string{itemID})
	if partErr != nil {
		return ItemFault{}, readFailure(partErr)
	}
	if part.Of(itemID) == statepartition.BucketActive {
		return ItemFault{}, Usagef("item %q has an active running attempt; wait for it to settle before clearing fault", itemID)
	}
	if err := retractRefusedRunClaim(tx, f, at); err != nil {
		return ItemFault{}, err
	}
	if err := releaseRetainedExaminationLease(tx, f, at); err != nil {
		return ItemFault{}, err
	}
	if f.Reason == ReasonPreservedWorkMissing {
		if err := pruneItemPreservedDonors(tx, itemID, at); err != nil {
			return ItemFault{}, err
		}
	}
	if err := clearItemFaultBy(tx, f, at, by); err != nil {
		return ItemFault{}, err
	}
	if err := item.ClearActiveHoldsByCause(tx, itemID, item.HoldCauseItemFault, "operator", "", at); err != nil {
		return ItemFault{}, err
	}
	if f.Reason == ReasonInstalledGateFault {
		if err := clearInstalledGateFaultAlarmIfIdleTx(tx, at); err != nil {
			return ItemFault{}, err
		}
	}
	return f, nil
}

// pruneItemPreservedDonors records the operator's clearing of a preserved-work-missing
// hold as authorization to restart the item from its base. Every donor the item still
// has is pruned, so the next pass selects no donor and stages from trunk instead of
// re-reading the same missing ref.
func pruneItemPreservedDonors(tx *store.Tx, itemID string, at time.Time) error {
	saved, err := ReadPreservedWork(tx.Reader())
	if err != nil {
		return err
	}
	pruned := map[string]bool{}
	for _, p := range saved {
		key := filepath.Clean(p.Repository) + "\x00" + p.Ref
		if p.ItemID != itemID || p.Pruned || pruned[key] {
			continue
		}
		pruned[key] = true
		if err := appendWorkPrunedEffect(tx, p, at); err != nil {
			return err
		}
	}
	return nil
}

// retractStageFailedClaim settles every run already recorded for a stage-failed claim and
// retracts the claim in the fault's own write. A never-launched claim has no runs row and
// remains no attempt (D-JL14, D-JL17, D-JL37); a recorded row is finalized canonically so
// its lane cannot continue counting against a pool cap. The worktree is left on disk.
func retractStageFailedClaim(ctx context.Context, tx *store.Tx, f ItemFault, at time.Time) error {
	if f.Reason != ReasonStageFailed || f.RunID == "" {
		return nil
	}
	r := tx.Reader()
	works, err := readPending(r)
	if err != nil {
		return err
	}
	w := works[f.ItemID]
	if w == nil || w.Done || w.Decision.RunRequest == nil || w.Decision.RunRequest.RunID != f.RunID {
		return nil
	}
	for _, node := range parallelNodes(w.Decision) {
		if node.RunRequest == nil {
			continue
		}
		if err := endNonTerminalRunRow(ctx, tx, node.RunRequest.RunID, "stage-failed: "+f.Detail, false, at); err != nil {
			return err
		}
	}
	return retractClaim(tx, w.Decision, at, true)
}

func retractRefusedRunClaim(tx *store.Tx, f ItemFault, at time.Time) error {
	if !execSetupRefused(f) {
		return nil
	}
	r := tx.Reader()
	works, err := readPending(r)
	if err != nil {
		return err
	}
	w := works[f.ItemID]
	if w == nil || w.Done || w.Ready || w.Examining || w.Examiner != nil || w.Decision.RunRequest == nil ||
		w.Decision.RunRequest.RunID != f.RunID || len(w.Decision.Parallel) != 0 {
		return nil
	}
	var recorded bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM runs WHERE run_id=?)`, f.RunID).Scan(&recorded); err != nil || recorded {
		return err
	}
	// Release the unlaunched dispatch in the same write as the fault change.
	// Once the fault is clear, the next pass can offer the item with no
	// synthetic run record in its history.
	return retractClaim(tx, w.Decision, at, true)
}

// releaseRetainedExaminationLease releases an examination claim kept while an ended run's
// lane is retained by a process or preservation fault. The lane stays protected while the
// fault is active; after that fault is explicitly cleared, leaving the unbounded examination
// claim behind would strand the item without any active examiner.
func releaseRetainedExaminationLease(tx *store.Tx, f ItemFault, at time.Time) error {
	if f.Reason != ReasonRunProcessesLive && !lanepool.IsPreserveHoldReason(f.Reason) {
		return nil
	}
	r := tx.Reader()
	works, err := readPending(r)
	if err != nil {
		return err
	}
	w := works[f.ItemID]
	if w == nil || w.Done || w.Decision.RunRequest == nil {
		return nil
	}
	runID, laneID := w.Decision.RunRequest.RunID, w.Decision.LaneID
	if runID == "" || laneID == "" {
		return nil
	}
	if f.LaneID != "" && f.LaneID != laneID {
		return nil
	}
	if f.RunID != "" && !slices.Contains(examinationRunIDs(w), f.RunID) {
		return nil
	}
	if w.Candidate == nil {
		if len(w.Decision.Parallel) > 0 {
			done, err := parallelTerminal(r, w.Decision)
			if err != nil || !done {
				return err
			}
		} else {
			rec, err := terminalRecord(r, runID)
			if err != nil || rec == nil {
				return err
			}
		}
	}
	released, err := run.ReleaseLaneByRun(tx, laneID, runID, true, at)
	if err != nil {
		return err
	}
	if w.Examiner != nil {
		if err := appendEffect(tx, examinationOwnerKind, runID, (*LoopOwner)(nil), at); err != nil {
			return err
		}
	}
	if w.Examining {
		if err := appendEffect(tx, examinationReleasedKind, runID, struct{}{}, at); err != nil {
			return err
		}
	}
	if released {
		if err := appendEffect(tx, laneReleasedKind, runID, laneReleased{LaneID: laneID, Cause: laneReleaseEnded}, at); err != nil {
			return err
		}
	}
	return nil
}

func (l *Loop) candidateFault(ctx context.Context, c Candidate, detail string) error {
	if err := l.holdItemFault(ctx, c, ReasonCandidateMismatch, detail); err != nil {
		return err
	}
	return errItemFaultHeld
}
func (l *Loop) landFault(ctx context.Context, c Candidate, detail string) error {
	if err := l.holdItemFault(ctx, c, ReasonLandHarnessError, detail); err != nil {
		return err
	}
	return errItemFaultHeld
}
func (l *Loop) gateFault(ctx context.Context, c Candidate, detail string) error {
	if err := l.holdItemFault(ctx, c, StopGateHarnessError, detail); err != nil {
		return err
	}
	return errItemFaultHeld
}

// cancelStaging retracts a claim that could not launch, undoing every store effect the
// claim wrote (retractClaim): the dispatch row, the lane lease, the workflow node rows, the
// conflict move and the parallel readers' memberships. The append-only started history
// still explains the aborted staging, but it cannot collide with a later plan assigning
// the same attempt to a different lane.
//
// A claim that continued a pending workflow node (drain.node-advanced) puts that pending
// work back, so the item is offered its next node again; marking it examined instead ended
// the pending work and left the item held as run-link-missing (2026-11-19, a build's
// offered commit refused by the lane that held it). Any other claim is examined, as before.
func (l *Loop) cancelStaging(ctx context.Context, d Decision) error {
	return l.retractStagingClaim(ctx, d, false)
}

// retractStagingClaim opens the store outside restartMechanical and runs the retraction as one
// WriteTx. When guarded, that WriteTx is admitted only while the loop is not replaced (D-SN2); a
// replaced loop retracts nothing and leaves the claim for its successor to settle.
func (l *Loop) retractStagingClaim(ctx context.Context, d Decision, guarded bool) error {
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	var at time.Time
	write := func(wctx context.Context) error {
		return s.WriteTx(wctx, func(tx *store.Tx) error {
			at = l.cfg.Now().UTC()
			return retractClaim(tx, d, at, true)
		})
	}
	if guarded {
		err = l.withRestartCommit(ctx, write)
		if errors.Is(err, errRestartPending) {
			return nil
		}
	} else {
		err = write(ctx)
	}
	if err == nil {
		l.signalPassWake()
	}
	return err
}

// holdAdapterRefusal holds the item whose run an adapter refused before any model ran, with
// the adapter's own words as the reason, and settles the lane. It counts no backend failure.
func (l *Loop) holdAdapterRefusal(ctx context.Context, lane string, request run.Request, rec run.Record, log string) (string, error) {
	words, _ := RecordAdapterRefusal(rec, log)
	c := Candidate{ItemID: request.ItemID, LaneID: lane, RunID: request.RunID}
	if err := l.holdItemFault(ctx, c, ReasonAdapterRefused, words); err != nil {
		return "", err
	}
	if err := l.clearUnrunNode(ctx, request.RunID); err != nil {
		return "", err
	}
	return l.abandon(ctx, lane, request.RunID, l.headOf(ctx, lane), "adapter refused the brief"), nil
}

// holdStageFailed records a durable stage-failed fault on d's item when staging d's run
// fails on a per-item step. Operator stops and storeless unit tests return stageErr directly.
func (l *Loop) holdStageFailed(ctx context.Context, d Decision, step string, stageErr error) error {
	if errors.Is(stageErr, errItemFaultHeld) {
		return nil
	}
	if stoppedByOperator(ctx, stageErr) || ctx.Err() != nil || isStoreBusyError(stageErr) || isStoreSchemaNewerError(stageErr) || boundary.IsRegistryLockWaitError(stageErr) {
		return stageErr
	}
	if l.cfg.Store == "" {
		return stageErr
	}
	itemID := d.ItemID
	runID := ""
	if d.RunRequest != nil {
		if itemID == "" {
			itemID = d.RunRequest.ItemID
		}
		runID = d.RunRequest.RunID
	}
	if itemID == "" {
		return stageErr
	}
	detail := stageErr.Error()
	if step != "" {
		detail = step + ": " + detail
	}
	reason := ReasonStageFailed
	if isStoreReadFailure(stageErr) {
		reason = ReasonStoreReadFailed
	}
	if err := l.holdItemFaultClaim(ctx, Candidate{ItemID: itemID, RunID: runID, LaneID: d.LaneID}, reason, detail, true); err != nil {
		var termErr *itemTerminalError
		if errors.As(err, &termErr) {
			return nil
		}
		return err
	}
	l.clearStageInfraLine(itemID, d.LaneID)
	return nil
}

// holdExaminationFailure is the per-item boundary for a claimed examination. The
// loop still stops for interruptions and errors in its own machinery.
func (l *Loop) holdExaminationFailure(ctx context.Context, d Decision, work *pendingWork, step string, failure error) error {
	if errors.Is(failure, errItemFaultHeld) {
		return nil
	}
	code := ExitCode(failure)
	if ctx.Err() != nil || stoppedByOperator(ctx, failure) || errors.Is(failure, context.Canceled) ||
		errors.Is(failure, errRestartPending) || isStoreBusyError(failure) || isStoreSchemaNewerError(failure) || code == record.ExitUsage || (code == record.ExitIncompatible && !isStoreReadFailure(failure)) {
		return failure
	}
	if terminal := asItemTerminal(failure); terminal != nil {
		return l.settleTerminalItem(ctx, work, terminal)
	}
	var judgmentErr *gateJudgmentRecordError
	if errors.As(failure, &judgmentErr) {
		return failure
	}
	// Read before opening the writer: it must not create a replacement store if
	// the original disappeared. The hold write rechecks terminal state atomically.
	var graphCompleted bool
	if err := l.readStore(ctx, func(r *store.Reader) error {
		if err := refuseTerminalItem(r, d.ItemID, step); err != nil {
			return err
		}
		if step != ActionSettle || d.Workflow == nil {
			return nil
		}
		return r.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE kind='drain.graph-completed' AND object_type='run' AND object_id=?)`, d.RunRequest.RunID).Scan(&graphCompleted)
	}); err != nil {
		if terminal := asItemTerminal(err); terminal != nil {
			return l.settleTerminalItem(ctx, work, terminal)
		}
		return fmt.Errorf("%v; reading store: %w", failure, err)
	}
	// The graph has already published its completion evidence. Leave it pending
	// so the next loop can finish the item state move without running nodes again.
	if graphCompleted {
		return failure
	}
	// A missing trunk is a shared fault, not a failure of the candidate's checkout.
	// Check only on the error path.
	if !l.nonLanding {
		if _, err := l.revParse(ctx, l.cfg.Root, l.trunkRef()+"^{commit}"); err != nil {
			return fmt.Errorf("%v; reading trunk: %w", failure, err)
		}
	}
	c := Candidate{ItemID: d.ItemID, RunID: d.RunRequest.RunID, LaneID: d.LaneID}
	cause := examinationFailureCause(failure)
	reason, detail := ReasonSettleFailed, fmt.Sprintf("%s: %s", step, cause)
	var collision *decisionCollisionError
	var seatConflict *seatDispatchConflictError
	var undeclared *answerDefinitionError
	switch {
	case errors.As(failure, &undeclared):
		reason = ReasonDefinitionSyncFailed
	case errors.As(failure, &collision) || errors.As(failure, &seatConflict):
		reason = ReasonDecisionCollision
	case isStoreReadFailure(failure):
		reason = ReasonStoreReadFailed
	}
	// The handoff record carries the same cause as the fault, so a held examination is never
	// recorded without its underlying error string.
	now := l.cfg.Now()
	if err := storelog.RecordHandoffFailure(l.cfg.Root, c.RunID, storelog.HandoffFailure{
		HandoffSpan: storelog.NewHandoffSpan("hold_examination_failure", now, now),
		Step:        step,
		Reason:      reason,
		Error:       cause,
		Detail:      detail,
	}); err != nil {
		l.reportf("loop: handoff failure for %s: %v\n", c.RunID, err)
	}
	err := l.holdItemFault(ctx, c, reason, detail)
	if terminal := asItemTerminal(err); terminal != nil {
		return l.settleTerminalItem(ctx, work, terminal)
	}
	if err != nil {
		return fmt.Errorf("%v; recording item fault: %w", failure, err)
	}
	return nil
}

// examinationFailureCause is the underlying error string of a held examination failure. An
// error whose message is empty is named by its type, so the cause is never blank.
func examinationFailureCause(failure error) string {
	if msg := failure.Error(); strings.TrimSpace(msg) != "" {
		return msg
	}
	return fmt.Sprintf("%T with an empty error message", failure)
}

func (l *Loop) clearStageInfraLine(itemID, lane string) {
	l.mu.Lock()
	delete(l.infraLines, itemID+"\x00"+lane)
	l.mu.Unlock()
}

// Start with ready items, not historical clear events. Look up the latest clear
// before testing its reason, so a newer clear for another reason still wins.
const recoverableSettleFaultClearsSQL = `SELECT i.item_id, e.payload
	FROM items i JOIN events e ON e.seq = (
		SELECT last_clear.seq FROM events last_clear
		WHERE last_clear.object_id=i.item_id AND last_clear.kind=? AND last_clear.object_type='item'
		ORDER BY last_clear.seq DESC LIMIT 1)
	WHERE i.state=? AND json_extract(e.payload, '$.reason')=?
	  AND json_extract(e.payload, '$.run_id') <> ''
	  AND NOT EXISTS (SELECT 1 FROM events s
		WHERE s.object_id=json_extract(e.payload, '$.run_id') AND s.kind=?)
	  AND NOT EXISTS (SELECT 1 FROM events s
		WHERE s.object_id=json_extract(e.payload, '$.run_id') AND s.kind IN (?, ?) AND s.seq>e.seq)
	  AND NOT EXISTS (SELECT 1 FROM events t
		WHERE t.object_id=json_extract(e.payload, '$.run_id') AND t.kind=?)`

// recoverClearedSettleFaultCandidates restores a cleared settle-failed fault's
// pinned, verified candidate for settlement when its candidate record was not
// yet published or its examination had been marked done.
func (l *Loop) recoverClearedSettleFaultCandidates(ctx context.Context) error {
	if l.cfg.Store == "" || l.nonLanding {
		return nil
	}
	type clearedCandidate struct {
		itemID string
		fault  ItemFault
		work   *pendingWork
	}
	var candidates []clearedCandidate
	if err := l.readStore(ctx, func(r *store.Reader) error {
		def, err := definition.ForReader(r)
		if err != nil {
			return err
		}
		if finishedState(def.Parsed, def.Parsed.Ready) {
			return nil
		}
		rows, err := r.Query(recoverableSettleFaultClearsSQL, itemFaultClearedKind, def.Parsed.Ready, ReasonSettleFailed,
			candidateSupersededKind, examinationDoneKind, RefusalKind, itemTerminalSettledKind)
		if err != nil {
			return err
		}
		type rawCleared struct {
			itemID string
			fault  ItemFault
		}
		var cleared []rawCleared
		for rows.Next() {
			var itemID string
			var payload []byte
			if err := rows.Scan(&itemID, &payload); err != nil {
				rows.Close()
				return err
			}
			var fault ItemFault
			if err := json.Unmarshal(payload, &fault); err != nil {
				rows.Close()
				return err
			}
			if fault.RunID != "" {
				cleared = append(cleared, rawCleared{itemID: itemID, fault: fault})
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		if len(cleared) == 0 {
			return nil
		}
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		works, byRun, err := readPendingHistory(r)
		if err != nil {
			return err
		}
		hasNodes, err := tableExists(r, "node_runs")
		if err != nil {
			return err
		}
		for _, cl := range cleared {
			if _, held := faults[cl.itemID]; held {
				continue
			}
			work := byRun[cl.fault.RunID]
			if work == nil || (works[cl.itemID] != nil && works[cl.itemID] != work) {
				continue
			}
			if !work.Done && work.Candidate != nil {
				continue
			}
			verified := work.Candidate != nil
			if !verified && hasNodes {
				var passed bool
				if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM node_runs WHERE run_id = ? AND outcome = 'passed')`, cl.fault.RunID).Scan(&passed); err != nil {
					return err
				}
				if !passed && work.Decision.Workflow != nil {
					if slot := evaluatorSlot(work.Decision.Workflow); slot != "" {
						if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM node_runs WHERE item_id = ? AND attempt = ? AND node_id = ? AND outcome = 'passed')`, cl.itemID, work.Decision.Attempt, slot).Scan(&passed); err != nil {
							return err
						}
					}
				}
				verified = passed
			}
			if !verified {
				continue
			}
			candidates = append(candidates, clearedCandidate{itemID: cl.itemID, fault: cl.fault, work: work})
		}
		return nil
	}); err != nil {
		return err
	}
	if len(candidates) == 0 {
		return nil
	}
	for _, cand := range candidates {
		laneID := cand.work.Decision.LaneID
		if laneID == "" {
			laneID = cand.fault.LaneID
		}
		pinRepo := l.cfg.Root
		if laneID != "" {
			if repo := l.lanePinRepository(laneID); repo != "" {
				pinRepo = repo
			}
		}
		pinnedSHA, err := l.revParse(ctx, pinRepo, pinRef(cand.fault.RunID)+"^{commit}")
		if err != nil || strings.TrimSpace(pinnedSHA) == "" {
			continue
		}
		baseSHA := cand.work.BaseSHA
		if baseSHA == "" {
			baseSHA = cand.work.Decision.NodeBaseSHA
		}
		c := Candidate{
			ItemID:        cand.itemID,
			LaneID:        laneID,
			RunID:         cand.fault.RunID,
			Worktree:      l.lanePath(laneID),
			BaseSHA:       baseSHA,
			HeadSHA:       strings.TrimSpace(pinnedSHA),
			Request:       cand.work.Decision.RunRequest,
			Seat:          cand.work.Decision.Seat,
			Workflow:      cand.work.Decision.WorkflowRef(),
			BlockConflict: cand.work.Decision.BlockConflict,
			SplitCall:     cand.work.Decision.SplitCall,
			RewriteCall:   cand.work.Decision.RewriteCall,
		}
		if err := l.attachWorkflowJudge(ctx, cand.work.Decision, &c); err != nil {
			return err
		}
		s, err := store.Open(ctx, l.cfg.Store, true)
		if err != nil {
			return err
		}
		at := l.cfg.Now().UTC()
		err = s.WriteTx(ctx, func(tx *store.Tx) error {
			faults, err := ReadItemFaults(tx.Reader())
			if err != nil {
				return err
			}
			if _, held := faults[cand.itemID]; held {
				return nil
			}
			works, byRun, err := readPendingHistory(tx.Reader())
			if err != nil {
				return err
			}
			work := byRun[cand.fault.RunID]
			if work == nil || (works[cand.itemID] != nil && works[cand.itemID] != work) {
				return nil
			}
			if work.Candidate == nil {
				if err := appendEffect(tx, candidateReadyKind, cand.fault.RunID, c, at); err != nil {
					return err
				}
			}
			if work.Done || !work.LaneReleased {
				lane := candidateLane{
					Candidate: c,
					Released:  true,
					Reason:    cand.work.LaneKeepReason,
					Fence:     cand.work.HeldFence,
					Stage:     cand.work.HeldStage,
				}
				if err := appendEffect(tx, candidateLaneKind, cand.fault.RunID, lane, at); err != nil {
					return err
				}
			}
			return nil
		})
		s.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// gitFacts holds git answers gathered before a write transaction opens. A write reads these
// answers instead of running git while it holds the store's write lock. A write that needs an
// answer nobody gathered rolls back, because the stored state changed after the gather, and
// the step gathers again (runWithGitFacts).
type gitFacts struct {
	known  map[string]bool
	missed bool
}

// errGitFactMissed is returned by a write that read an answer the gather did not cover.
var errGitFactMissed = errors.New("drain: a git fact was not gathered before the write")

// maxGitFactAttempts bounds how often a step gathers again after its write missed a fact.
const maxGitFactAttempts = 3

// gitFactObserve, when set, runs before each git answer is computed outside a write. It is a
// package seam that only tests set, so a test can hold one git call open while a competing
// writer runs; production leaves it nil.
var gitFactObserve func()

func newGitFacts() *gitFacts {
	return &gitFacts{known: map[string]bool{}}
}

// gather returns the answer for key, computing it with check on first use. Call it only
// outside any write transaction.
func (g *gitFacts) gather(key string, check func() bool) bool {
	if v, ok := g.known[key]; ok {
		return v
	}
	if gitFactObserve != nil {
		gitFactObserve()
	}
	v := check()
	g.known[key] = v
	return v
}

// answer returns the gathered answer for key inside a write. A key nobody gathered is a miss:
// the answer is false and the write must be discarded.
func (g *gitFacts) answer(key string) bool {
	v, ok := g.known[key]
	if !ok {
		g.missed = true
	}
	return v
}

// missedErr is errGitFactMissed when a write read an answer nobody gathered, else nil.
func (g *gitFacts) missedErr() error {
	if g.missed {
		return errGitFactMissed
	}
	return nil
}

// ancestorKey names the fact "ancestor is an ancestor of descendant" (or the commit itself).
func ancestorKey(ancestor, descendant string) string {
	return "ancestor\x00" + ancestor + "\x00" + descendant
}

// runWithGitFacts runs gather, then write, and runs both again when write missed a fact. gather
// reports whether write has work to do; when it does not, write is skipped. After
// maxGitFactAttempts it stops quietly: the next pass repeats the whole step.
func runWithGitFacts(g *gitFacts, gather func() (bool, error), write func() error) error {
	for attempt := 0; attempt < maxGitFactAttempts; attempt++ {
		due, err := gather()
		if err != nil || !due {
			return err
		}
		g.missed = false
		if err := write(); !errors.Is(err, errGitFactMissed) {
			return err
		}
	}
	return nil
}
