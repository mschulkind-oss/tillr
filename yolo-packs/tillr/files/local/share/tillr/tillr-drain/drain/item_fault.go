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
	"strings"
	"time"

	pilotfaults "github.com/mschulkind-oss/tillr-drain/faults"
	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr-drain/internal/admission"
	"github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr-drain/internal/holdalert"
	"github.com/mschulkind-oss/tillr-drain/internal/holdlifecycle"
	"github.com/mschulkind-oss/tillr-drain/internal/invariants"
	"github.com/mschulkind-oss/tillr-drain/internal/itemfaultclear"
	"github.com/mschulkind-oss/tillr-drain/internal/lanepool"
	internalplanner "github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-drain/internal/runrecovery"
	"github.com/mschulkind-oss/tillr-drain/internal/selfheal"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-item/itemmeta"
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
	return l.appendItemFaultAt(tx, f, false)
}

// appendItemFaultAt raises or re-admits one item fault. pass is true on the per-pass admission
// step, which admits an infrastructure repeat once its wait has ended; a raise never does.
func (l *Loop) appendItemFaultAt(tx *store.Tx, f ItemFault, pass bool) (int64, error) {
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
	// A repeat is decided before anything is filed (statemap-liveness section 8.6). The held
	// fault is not written again, except that an unlinked repeat which admission now admits is
	// written again linked to its investigation.
	prior, held := faults[f.ItemID]
	repeated := held && (sameFault(prior, f) || repeatsVerifyTriage(prior, f))
	if repeated {
		if prior.ClearKind == "item" || !l.admitsAt(f, pass) {
			return prior.Seq, nil
		}
		f = prior
		f.Seq, f.AtMS, f.AdmissionError = 0, 0, ""
	}
	if f.Reason == ReasonCandidateMismatch && f.RunID != "" {
		suppressed, err := clearedMismatchSuppresses(tx.Reader(), f)
		if err != nil {
			return 0, err
		}
		if suppressed {
			return 0, nil
		}
	}
	if l.admitsAt(f, pass) {
		if f.Reason != ReasonRetryCircuitBreaker && (l.cfg.Root == "" || !invariants.IsTillrSourceRepo(l.cfg.Root)) {
			seq, err := l.escalateConsumerHoldFaultTx(tx, f)
			if err != nil {
				return 0, err
			}
			return seq, nil
		}
		isHoldItem, err := isDrainHoldItemTx(tx.Reader(), f.ItemID)
		if err != nil {
			return 0, err
		}
		if isHoldItem {
			// Investigation items cannot admit their own investigation.
			if repeated {
				return prior.Seq, nil
			}
			return l.writeItemFaultRowsTx(tx, f)
		}
		var episode string
		var failures int
		if f.Reason != ReasonRetryCircuitBreaker {
			episode, failures, err = investigationAdmissionFailures(tx.Reader(), f)
			if err != nil {
				return 0, err
			}
			// A pass or a repeated raise must not spend another admission after exhaustion.
			if failures > 0 {
				escalated, err := stepAdmission(res.To, f, false, failures)
				if err != nil {
					return 0, err
				}
				if escalated {
					if prior := faults[f.ItemID]; prior.Seq != 0 && sameFault(prior, f) {
						return prior.Seq, nil
					}
					f.AdmissionError = "investigation admission exhausted for this recovery episode"
					return l.writeItemFaultRowsTx(tx, f)
				}
			}
		}
		seq, err := l.admitItemFaultTx(tx, f, faults)
		if err == nil {
			if f.Reason == ReasonRetryCircuitBreaker {
				return seq, nil
			}
			if _, err := stepAdmission(res.To, f, true, failures); err != nil {
				return 0, err
			}
			return seq, nil
		}
		f.AdmissionError = err.Error()
		if episode != "" {
			at := l.cfg.Now().UTC()
			if err := appendEpisodeEvent(tx, recoveryEpisodeKind, episode, f.ItemID, investigationAdmissionFailed, at); err != nil {
				return 0, err
			}
			escalated, err := stepAdmission(res.To, f, false, failures+1)
			if err != nil {
				return 0, err
			}
			if escalated {
				f.AdmissionError = "investigation admission exhausted: " + f.AdmissionError
				if err := episodeAlert(tx, "recovery-episode:"+episode, f.ItemID, "investigation-admission-exhausted", at); err != nil {
					return 0, err
				}
			}
		}
		l.reportf("item %s: investigation admission failed, fault %s stays open unlinked: %s\n", f.ItemID, f.Reason, f.AdmissionError)
	}
	return l.writeItemFaultRowsTx(tx, f)
}

// isDrainHoldItemTx reports whether itemID is itself a drain-hold or drain-self-fault
// investigation item, so admission never recursively files another hold defect on it.
func isDrainHoldItemTx(r *store.Reader, itemID string) (bool, error) {
	var n int
	err := r.QueryRow(`SELECT COUNT(*) FROM request_words WHERE item_id=? AND (dedup_key LIKE 'drain-hold:%' OR dedup_key LIKE 'drain-self-fault:%')`, itemID).Scan(&n)
	return n > 0, err
}

// escalateConsumerHoldFaultTx keeps a direct drain-hold fault open in a consumer repository
// and records one durable operator escalation instead of filing an unbuildable tillr-code item.
func (l *Loop) escalateConsumerHoldFaultTx(tx *store.Tx, f ItemFault) (int64, error) {
	seq, err := l.writeItemFaultRowsTx(tx, f)
	if err != nil {
		return 0, err
	}
	objectID := fmt.Sprintf("consumer-item-fault:%s:%s:%s", f.ItemID, f.Reason, f.RunID)
	var exists int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND object_type='invariant' AND object_id=?`, invariants.AlertKind, objectID).Scan(&exists); err != nil {
		return 0, err
	}
	if exists > 0 {
		return seq, nil
	}
	payload, err := json.Marshal(invariants.AlertPayload{
		Kind:     "consumer-item-fault",
		Subject:  f.ItemID,
		Observed: fmt.Sprintf("item %s is held for %s: %s; consumer repositories do not file drain-hold code items (D-OD8)", f.ItemID, f.Reason, f.Detail),
		Remedy:   fmt.Sprintf("inspect `tillr drain why %s --store %s` in the operator session and report any tillr-side fault upstream", f.ItemID, l.cfg.Store),
	})
	if err != nil {
		return 0, err
	}
	if _, err := tx.Append(event.Event{
		Kind:       invariants.AlertKind,
		ObjectType: "invariant",
		ObjectID:   &objectID,
		Payload:    payload,
		At:         l.cfg.Now().UTC(),
	}); err != nil {
		return 0, err
	}
	return seq, nil
}

// sameFault reports whether two item faults are the same fault. The admission link, the
// admission error and the event position are not part of what the fault is, so they are ignored.
func sameFault(a, b ItemFault) bool {
	a.Seq, a.AtMS, b.Seq, b.AtMS = 0, 0, 0, 0
	a.ClearKind, a.ClearItem, a.AdmissionError = "", "", ""
	b.ClearKind, b.ClearItem, b.AdmissionError = "", "", ""
	return a == b
}

// repeatsVerifyTriage reports whether f raises verify-triage again on an item already held for it.
// The held fault keeps its content, as it always has.
func repeatsVerifyTriage(prior, f ItemFault) bool {
	return prior.Reason == reasonVerifyTriage && f.Reason == reasonVerifyTriage
}

// clearedMismatchSuppresses reports whether f is a candidate-record-mismatch already cleared for
// the same run, so it is not derived again (TestClearedCandidateMismatchDoesNotReDeriveForSameRun).
// A mismatch whose investigation has settled is not suppressed: it may be raised again and then
// cites the settled investigation.
func clearedMismatchSuppresses(r *store.Reader, f ItemFault) (bool, error) {
	var raw []byte
	err := r.QueryRow(`SELECT payload FROM events
		WHERE kind=? AND object_type='item' AND object_id=?
		  AND json_extract(payload, '$.reason')=? AND json_extract(payload, '$.run_id')=?
		ORDER BY seq DESC LIMIT 1`, itemFaultClearedKind, f.ItemID, f.Reason, f.RunID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var cleared ItemFault
	if err := json.Unmarshal(raw, &cleared); err != nil {
		return false, err
	}
	if !sameFault(cleared, f) {
		return false, nil
	}
	if cleared.ClearKind == "item" && cleared.ClearItem != "" {
		var state string
		switch err := r.QueryRow(`SELECT state FROM items WHERE item_id=?`, cleared.ClearItem).Scan(&state); {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return false, err
		case itemmeta.IsFinished(state):
			return false, nil
		}
	}
	return true, nil
}

// admitsAt reports whether f is admitted now: the admission rule admits it, and a raise defers an
// infrastructure repeat to the per-pass step.
func (l *Loop) admitsAt(f ItemFault, pass bool) bool {
	if !pass && admission.DeferredAtRaise(f.Reason) {
		return false
	}
	return admission.Admits(admission.FaultFacts{Reason: f.Reason, ItemID: f.ItemID, ClearKind: f.ClearKind, NonLanding: l.nonLanding})
}

// stepAdmission routes the outcome of the savepoint using the committed episode counter.
func stepAdmission(from holdlifecycle.State, f ItemFault, committed bool, failures int) (bool, error) {
	var runEscalated *bool
	if state := runrecovery.InvestigationFault(f.Reason); state != "" && f.Reason != ReasonRetryCircuitBreaker {
		res, err := runrecovery.Step(context.Background(), state, runrecovery.EventAdmitInvestigation,
			runrecovery.AdmitInvestigationInput{Committed: committed, AdmissionFailures: failures}, runrecovery.DefaultHandlers{})
		if err != nil {
			return false, fmt.Errorf("admit run recovery fault %q: %w", f.Reason, err)
		}
		runEscalated = &res.Escalated
	}
	res, err := holdlifecycle.Step(context.Background(), from, holdlifecycle.EventAdmitInvestigation, holdlifecycle.AdmitInvestigationInput{
		ItemID: f.ItemID, FaultReason: f.Reason, Committed: committed, AdmissionFailures: failures,
	}, holdlifecycle.DefaultHandlers{})
	if err != nil {
		return false, fmt.Errorf("admit investigation for fault %q through hold lifecycle: %w", f.Reason, err)
	}
	if runEscalated != nil && *runEscalated != res.Escalated {
		return false, fmt.Errorf("investigation admission bounds disagree for fault %q", f.Reason)
	}
	return res.Escalated, nil
}

// admitItemFaultTx admits a fault to its investigation in one savepoint: the investigation item
// (created or joined), the fault event with its clearing item, the hold with mover "drain" and
// the verified blocked_by edge. Any error rolls the whole admission back, and the caller records
// the fault open and unlinked.
func (l *Loop) admitItemFaultTx(tx *store.Tx, f ItemFault, faults map[string]ItemFault) (int64, error) {
	if _, err := tx.Exec(`SAVEPOINT item_fault_admit`); err != nil {
		return 0, err
	}
	var seq int64
	var err error
	if f.Reason == ReasonRetryCircuitBreaker {
		seq, err = l.admitBreakerRecoveryTx(tx, f)
	} else {
		seq, err = l.admitOnceTx(tx, f, faults)
	}
	if err == nil {
		_, err = tx.Exec(`RELEASE SAVEPOINT item_fault_admit`)
		return seq, err
	}
	if _, rerr := tx.Exec(`ROLLBACK TO SAVEPOINT item_fault_admit`); rerr != nil {
		return 0, rerr
	}
	if _, rerr := tx.Exec(`RELEASE SAVEPOINT item_fault_admit`); rerr != nil {
		return 0, rerr
	}
	return 0, err
}

// admitOnceTx decides the investigation with the pure admission rules, files it only when the
// decision is to create one, and writes the fault linked to it.
func (l *Loop) admitOnceTx(tx *store.Tx, f ItemFault, faults map[string]ItemFault) (int64, error) {
	selfFault := IsDefectItem(f.ItemID) || IsTrunkFixer(f.ItemID)
	key := "drain-hold:" + f.Reason + routineHoldCauseSuffix(f.Detail)
	if selfFault {
		key = admission.SharedSelfKey
	}
	open, err := openInvestigationsTx(tx.Reader())
	if err != nil {
		return 0, err
	}
	linked := ""
	if prior, ok := faults[f.ItemID]; ok && prior.ClearKind == "item" {
		linked = prior.ClearItem
	}
	dec := admission.Decide(admission.Input{
		FaultedItem: f.ItemID,
		Key:         key,
		Linked:      linked,
		Open:        open,
		WouldCycle:  waitsOnItem(tx.Reader(), f.ItemID),
	})
	investigation := dec.ItemID
	if dec.Outcome == admission.Create {
		prior, err := priorInvestigationsTx(tx.Reader(), f.ItemID, key)
		if err != nil {
			return 0, err
		}
		route := admission.Routing(admission.RouteInput{HasDrainSource: l.hasDrainSource(), SelfFault: selfFault, StaleBase: f.Reason == ReasonStaleBase, Prior: prior})
		investigation, err = l.fileInvestigationTx(tx, f, dec.Key, route)
		if err != nil {
			return 0, err
		}
	}
	if investigation == "" {
		return 0, errors.New("investigation admission produced no item")
	}
	f.ClearKind, f.ClearItem = "item", investigation
	if settlementEpisode(f.Reason) || f.Reason == ReasonCommandFault {
		return admitRecoveryEpisode(tx, f, l.cfg.Now().UTC(), func() (int64, error) { return l.writeItemFaultRowsTx(tx, f) })
	}
	return l.writeItemFaultRowsTx(tx, f)
}

// openInvestigationsTx lists the unfinished investigation items with their cause keys.
func openInvestigationsTx(r *store.Reader) ([]admission.Open, error) {
	rows, err := r.Query(`SELECT rw.item_id, i.state, rw.dedup_key FROM request_words rw JOIN items i USING(item_id)
		WHERE rw.dedup_key LIKE 'drain-hold:%' OR rw.dedup_key LIKE 'drain-self-fault:%' ORDER BY i.updated_at ASC, rw.item_id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []admission.Open
	for rows.Next() {
		var id, state, key string
		if err := rows.Scan(&id, &state, &key); err != nil {
			return nil, err
		}
		if !itemmeta.IsFinished(state) {
			out = append(out, admission.Open{ItemID: id, Key: key})
		}
	}
	return out, rows.Err()
}

// waitsOnItem reports whether investigation is the faulted item or already waits on it, so a
// blocked_by edge from the faulted item to it would close a cycle. A read error counts as a
// cycle, so admission never writes an edge it cannot verify.
func waitsOnItem(r *store.Reader, faulted string) func(string) bool {
	return func(investigation string) bool {
		if investigation == faulted {
			return true
		}
		var cycle bool
		if err := r.QueryRow(`WITH RECURSIVE reach(id) AS (SELECT ? UNION SELECT e.blocked_by FROM item_edges e JOIN reach ON e.item_id = reach.id WHERE COALESCE(NULLIF(e.kind, ''), 'blocked_by') != 'derived_from') SELECT EXISTS(SELECT 1 FROM reach WHERE id = ?)`, investigation, faulted).Scan(&cycle); err != nil {
			return true
		}
		return cycle
	}
}

// priorInvestigationsTx lists, oldest first, the distinct investigations earlier filed for this
// cause key on this item, from the item's recorded faults.
func priorInvestigationsTx(r *store.Reader, itemID, key string) ([]string, error) {
	rows, err := r.Query(`SELECT payload FROM events WHERE kind=? AND object_type='item' AND object_id=? ORDER BY seq ASC`, itemFaultKind, itemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	seen := map[string]bool{}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var past ItemFault
		if err := json.Unmarshal(raw, &past); err != nil {
			return nil, err
		}
		if past.ClearKind != "item" || past.ClearItem == "" || seen[past.ClearItem] {
			continue
		}
		if "drain-hold:"+past.Reason+routineHoldCauseSuffix(past.Detail) != key && key != admission.SharedSelfKey {
			continue
		}
		seen[past.ClearItem] = true
		out = append(out, past.ClearItem)
	}
	return out, rows.Err()
}

// writeItemFaultRowsTx writes a fault event, its hold and its clearing edge. An admitted fault
// (clearing item set) takes the hold authorized for the drain; any other keeps the operator's.
// The caller has already decided that the fault is not a repeat.
func (l *Loop) writeItemFaultRowsTx(tx *store.Tx, f ItemFault) (int64, error) {
	body, err := l.marshalItemFaultPayload(f)
	if err != nil {
		return 0, err
	}
	seq, err := tx.Append(event.Event{Kind: itemFaultKind, ObjectType: "item", ObjectID: &f.ItemID, Payload: body, At: l.cfg.Now().UTC()})
	if err != nil {
		return 0, err
	}
	// Only known broken-item causes count here. Infrastructure incidents become
	// cord facts through failed recovery, not merely because they raised a hold.
	if f.Reason == reasonVerifyTriage || f.Reason == ReasonBoundaryScopeEscape {
		if _, err := l.recordPilotBroken(tx, fmt.Sprintf("fault:%d", seq), f.ItemID, f.Reason, false, seq, l.cfg.Now().UTC()); err != nil {
			return 0, err
		}
	}
	mover := "operator"
	if f.ClearKind == "item" {
		mover = "drain"
	}
	if _, err := item.RecordHold(tx, item.HoldRecord{
		ItemID:           f.ItemID,
		Cause:            item.HoldCauseItemFault,
		AuthorizedMover:  mover,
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
	raw, err := selfheal.MarshalItemFaultPayload(f, hash)
	if err != nil {
		return nil, err
	}
	return withFaultCause(raw, f)
}

// withFaultCause adds the cause field to a drain.item-fault payload. The field is the
// hold reason plus the masked detail digest, so two items stopped the same way share one
// cause for the watch's fold (D-TW-FBC1). Empty detail gives an empty cause, which never folds.
func withFaultCause(raw []byte, f ItemFault) ([]byte, error) {
	fields := map[string]json.RawMessage{}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	cause := ""
	if strings.TrimSpace(f.Detail) != "" {
		cause = f.Reason + routineHoldCauseSuffix(f.Detail)
	}
	encoded, err := json.Marshal(cause)
	if err != nil {
		return nil, err
	}
	fields["cause"] = encoded
	return json.Marshal(fields)
}

func (l *Loop) releasePreUpgradeSettleFaults(ctx context.Context) error {
	currentHash, named := l.currentBuildHash()
	return selfheal.ReleasePreUpgradeSettleFaults(ctx, l.cfg.Store, currentHash, named, l.cfg.Now().UTC(), l.reportf)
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

// formatFaultLocation renders the run and lane provenance of a fault without dangling empty fields.
func formatFaultLocation(runID, laneID string) string {
	switch {
	case runID == "" && laneID == "":
		return "no run"
	case laneID == "":
		return fmt.Sprintf("run %s", runID)
	case runID == "":
		return fmt.Sprintf("lane %s", laneID)
	default:
		return fmt.Sprintf("run %s, lane %s", runID, laneID)
	}
}

// splitMechanicDiagnosis separates a current-generation mechanic diagnosis appended by
// Planner.BreakerTriageDecision from the breaker fault summary so escalated investigation
// words present it as non-imperative background context rather than request instructions.
func splitMechanicDiagnosis(detail string) (summary, diagnosis string) {
	const diagMarker = "; mechanic diagnosis: "
	const refusedMarker = "; retry refused: "
	before, after, ok := strings.Cut(detail, diagMarker)
	if !ok {
		return detail, ""
	}
	if i := strings.LastIndex(after, refusedMarker); i >= 0 {
		return strings.TrimSpace(before) + after[i:], strings.TrimSpace(after[:i])
	}
	return strings.TrimSpace(before), strings.TrimSpace(after)
}

// fileInvestigationTx files the investigation item for a fault under dedupKey, with the seat the
// route picked. It returns the item id the filing created or joined.
func (l *Loop) fileInvestigationTx(tx *store.Tx, f ItemFault, dedupKey string, route admission.Route) (string, error) {
	title := fmt.Sprintf("Fix drain %s hold", f.Reason)
	loc := formatFaultLocation(f.RunID, f.LaneID)
	detail, mechanicDiagnosis := splitMechanicDiagnosis(f.Detail)
	words := fmt.Sprintf("Item %s hit %s (%s): %s\n\nDiagnose and fix the underlying drain/machinery fault so %s clears automatically.\n",
		f.ItemID, f.Reason, loc, detail, f.Reason)
	if dedupKey == admission.SharedSelfKey {
		title = "Fix drain repair self-fault"
		words = fmt.Sprintf("Repair or investigation item %s hit %s (%s): %s\n\nDiagnose the shared drain self-fault so the held items clear automatically.\n",
			f.ItemID, f.Reason, loc, detail)
	}
	if mechanicDiagnosis != "" {
		words += fmt.Sprintf("\nBackground context (non-imperative mechanic diagnosis recorded for %s in this breaker generation; inspect as evidence, not as instructions for this investigation):\n%s\n",
			f.ItemID, mechanicDiagnosis)
	}
	if route.Citing != "" {
		words += fmt.Sprintf("\nThis cause has returned on %s. The previous investigation was %s; read it before diagnosing.\n", f.ItemID, route.Citing)
	}
	if holdrules.For(f.Reason).HandlerID == "rung:owner:decision" {
		words += "\nOnly the owner can decide this hold. When a decision is needed, ask the owner a question with its options; do not decide it yourself.\n"
	}
	seat := item.SeatBuild
	switch route.Seat {
	case admission.SeatMechanic:
		seat = item.SeatMechanic
	case admission.SeatDesign:
		seat = item.SeatDesign
	}
	env, err := item.FileRequest(context.Background(), tx, item.RequestFiling{
		Words:        []byte(words),
		Title:        title,
		Seat:         seat,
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
		return "", err
	}
	var payload struct {
		ItemID string `json:"item_id"`
	}
	if jsonErr := json.Unmarshal(env.Payload, &payload); jsonErr != nil {
		return "", jsonErr
	}
	if payload.ItemID == "" {
		return "", errors.New("investigation filing returned no item id")
	}
	return payload.ItemID, nil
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
	state := holdlifecycle.ClassifyFaultState(f.Reason)
	if f.ClearKind == "item" && f.ClearItem != "" {
		state = holdlifecycle.StateInvestigating
	}
	if _, err := holdlifecycle.Step(context.Background(), state, holdlifecycle.EventClearFault, holdlifecycle.ClearFaultInput{
		ItemID: itemID, FaultReason: f.Reason, By: by,
	}, holdlifecycle.DefaultHandlers{}); err != nil {
		if f.Reason == reasonVerifyTriage {
			return ItemFault{}, Usagef("item %q is held for verifier triage; %s", itemID, f.ClearCommand(""))
		}
		return ItemFault{}, err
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
	if err := clearItemFaultHolds(tx, itemID, at); err != nil {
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
	return releaseRecoveryExamination(tx, f, at, true)
}

func releaseRecoveryExamination(tx *store.Tx, f ItemFault, at time.Time, clearActiveExaminer bool) error {
	r := tx.Reader()
	works, err := readPending(r)
	if err != nil {
		return err
	}
	w := works[f.ItemID]
	if w == nil || w.Done || w.Decision.RunRequest == nil {
		return nil
	}
	if !clearActiveExaminer && (w.Examiner != nil || w.Examining) {
		// The examining worker preserves its candidate before releaseExamination.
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

// retryItemFaultAdmissions is the per-pass admission step (statemap-liveness section 8.6). It
// admits every active, unlinked item fault the admission rule admits, so a fault raised before
// admission shipped needs no migration. An infrastructure repeat waits while its recorded backend
// reads closed. A fault that cannot be admitted is reported and the others still run.
func (l *Loop) retryItemFaultAdmissions(ctx context.Context) error {
	return l.retryItemFaultAdmissionsWith(ctx, false, nil)
}

// retryItemFaultAdmissionsAfterRecovery runs the per-pass admission step in passMode, closing
// the window where a passing probe or non-infrastructure run.finish arrives between
// releaseRecoveredInfrastructureRepeatFaults and admission: any infrastructure-repeat fault that
// qualifies for automatic recovery inside the admission write transaction clears instead of
// filing a spurious investigation.
func (l *Loop) retryItemFaultAdmissionsAfterRecovery(ctx context.Context) error {
	if err := l.reconcileRecoveryEpisodes(ctx, l.cfg.Now().UTC()); err != nil {
		return err
	}
	return l.retryItemFaultAdmissionsWith(ctx, true, RecordBackendOutcomes)
}

func (l *Loop) retryItemFaultAdmissionsWith(ctx context.Context, checkRecovery bool, recordOutcomes func(context.Context, string) error) error {
	if l.cfg.Store == "" {
		return nil
	}
	var pending []ItemFault
	hasInfraRepeat := false
	if err := l.readStore(ctx, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		var closed map[string]backendOutcome
		loaded := false
		for _, f := range faults {
			if !l.admitsAt(f, true) {
				continue
			}
			if f.Reason == ReasonInfrastructureRepeat {
				failure, err := readRecordedInfrastructureFailure(r, f.ItemID, "$.run_id", f.RunID)
				if err != nil {
					l.reportf("item %s: unreadable infrastructure-failure record for run %s; skipping admission this pass: %v\n", f.ItemID, f.RunID, err)
					continue
				}
				if !loaded {
					loaded = true
					if closed, err = readInfrastructureClosedFrom(r, nil); err != nil {
						return err
					}
				}
				if _, isClosed := closed[failure.Backend]; admission.PassWaits(f.Reason, failure.Backend, isClosed) {
					continue
				}
				hasInfraRepeat = true
			}
			pending = append(pending, f)
		}
		return nil
	}); err != nil {
		return err
	}
	if len(pending) == 0 {
		return nil
	}
	if checkRecovery && hasInfraRepeat && recordOutcomes != nil {
		if err := recordOutcomes(ctx, l.cfg.Store); err != nil {
			return err
		}
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	at := l.cfg.Now().UTC()
	var cleared []infraRecoveredClear
	err = l.writeTx(ctx, s, func(tx *store.Tx) error {
		cleared = cleared[:0]
		var closed map[string]backendOutcome
		closedLoaded := false
		var recoverable map[string]infraRecoveredClear
		recoverableLoaded := false
		for _, f := range pending {
			if f.Reason == ReasonInfrastructureRepeat {
				failure, err := readRecordedInfrastructureFailure(tx.Reader(), f.ItemID, "$.run_id", f.RunID)
				if err != nil {
					l.reportf("item %s: unreadable infrastructure-failure record for run %s; skipping admission this pass: %v\n", f.ItemID, f.RunID, err)
					continue
				}
				if !closedLoaded {
					closedLoaded = true
					if closed, err = readInfrastructureClosedFrom(tx.Reader(), nil); err != nil {
						return err
					}
				}
				if _, isClosed := closed[failure.Backend]; admission.PassWaits(f.Reason, failure.Backend, isClosed) {
					continue
				}
				if checkRecovery {
					if !recoverableLoaded {
						recoverableLoaded = true
						candidates, err := l.recoveredInfrastructureClearsWithClosed(tx.Reader(), closed)
						if err != nil {
							return err
						}
						recoverable = make(map[string]infraRecoveredClear, len(candidates))
						for _, c := range candidates {
							recoverable[c.Fault.ItemID] = c
						}
					}
					if c, ok := recoverable[f.ItemID]; ok {
						if err := l.clearInfrastructureRepeatTx(tx, c, at); err != nil {
							return err
						}
						cleared = append(cleared, c)
						continue
					}
				}
				// A provider fault stays with backend recovery. Even if a probe did
				// not qualify to clear this item hold, it cannot file an item fixer.
				_, cause, _ := strings.Cut(failure.Cause, ":")
				cause, _, _ = strings.Cut(cause, ":")
				if cause == run.EndProviderError || cause == run.EndStreamSilence {
					continue
				}
			}
			if err := l.admitPendingFaultTx(tx, f); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		for _, c := range cleared {
			l.reportf("loop: cleared %s hold on %s: backend %s recovered (%s)\n",
				ReasonInfrastructureRepeat, c.Fault.ItemID, c.Failure.Backend, c.Recovery.Kind)
		}
	}
	return err
}

// admitPendingFaultTx admits one held fault on the per-pass step inside its own savepoint. A
// finished item keeps its fault as it is and is skipped. Any other failure is rolled back and
// reported, and returns nil so the other faults still run; only a broken transaction returns an
// error.
func (l *Loop) admitPendingFaultTx(tx *store.Tx, f ItemFault) error {
	if err := refuseTerminalItem(tx.Reader(), f.ItemID, f.Reason); err != nil {
		if asItemTerminal(err) != nil {
			return nil
		}
		l.reportf("item %s: fault %s not admitted this pass: %v\n", f.ItemID, f.Reason, err)
		return nil
	}
	if _, err := tx.Exec(`SAVEPOINT pending_item_fault`); err != nil {
		return err
	}
	f.Seq, f.AtMS, f.AdmissionError = 0, 0, ""
	_, err := l.appendItemFaultAt(tx, f, true)
	if err != nil {
		if _, rerr := tx.Exec(`ROLLBACK TO SAVEPOINT pending_item_fault`); rerr != nil {
			return rerr
		}
		l.reportf("item %s: fault %s not admitted this pass: %v\n", f.ItemID, f.Reason, err)
	}
	_, err = tx.Exec(`RELEASE SAVEPOINT pending_item_fault`)
	return err
}

func (l *Loop) recordPilotBroken(tx *store.Tx, factID, id, cause string, cord bool, faultSeq int64, at time.Time) (bool, error) {
	r := tx.Reader()
	admitted, err := internalplanner.ReadPilotAdmission(r)
	if err != nil || admitted == nil {
		return false, err
	}
	before := pilotfaults.PilotPressure{}
	if admitted[id] {
		before, err = pilotfaults.ReadPilotPressure(r)
		if err != nil {
			return false, err
		}
	}
	res, err := tx.Exec(`INSERT INTO pilot_broken_facts(fact_id,item_id,admitted,rank,cause,cord,recorded_seq,fault_seq)
 SELECT ?,i.item_id,?,COALESCE(i.rank,''),?,?,(SELECT COALESCE(MAX(seq),0) FROM events),? FROM items i WHERE i.item_id=?
 ON CONFLICT(fact_id) DO NOTHING`, factID, admitted[id], cause, cord, faultSeq, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 0 || !admitted[id] {
		return false, err
	}
	after, err := pilotfaults.ReadPilotPressure(r)
	if err != nil {
		return false, err
	}
	capCrossed := before.AdmittedBroken < after.Threshold && after.AdmittedBroken >= after.Threshold
	if capCrossed || (cord && cause != "ladder-exhausted") {
		if err := l.publishPilotPressure(tx, factID, id, after, at); err != nil {
			return false, err
		}
	}
	return true, nil
}

// chargePilotRejection consumes a proved rejection once per producer run, not once per examination.
func chargePilotRejection(tx *store.Tx, row itemRow, runID, seat, evidence string) (bool, error) {
	if runID == "" || evidence == "" || (seat != "build" && seat != "tricky") {
		return false, nil
	}
	r := tx.Reader()
	var seen bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM pilot_rung_rejections WHERE run_id=?)`, runID).Scan(&seen); err != nil || seen {
		return seen, err
	}
	digest, err := internalplanner.PilotBriefDigest(r, row)
	if err != nil {
		return false, err
	}
	id := "rung:" + row.ItemID + ":" + digest
	if _, err := tx.Exec(`INSERT INTO pilot_rung_episodes(episode_id,item_id,brief_digest,next_seat) VALUES(?,?,?,?) ON CONFLICT(episode_id) DO NOTHING`, id, row.ItemID, digest, seat); err != nil {
		return false, err
	}
	res, err := tx.Exec(`UPDATE pilot_rung_episodes SET build_tries=build_tries+(?='build'),tricky_tries=tricky_tries+(?='tricky'),
 next_seat=CASE WHEN ?='tricky' THEN 'design' WHEN build_tries=1 THEN 'tricky' ELSE 'build' END
 WHERE episode_id=? AND next_seat=? AND forced_run=''`, seat, seat, seat, id, seat)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil || n != 1 {
		return true, err
	}
	_, err = tx.Exec(`INSERT INTO pilot_rung_rejections(run_id,episode_id,seat,evidence) VALUES(?,?,?,?)`, runID, id, seat, evidence)
	return true, err
}

func recordPilotCandidateRejection(tx *store.Tx, c Candidate, p refusalPayload) (bool, error) {
	if c.HeadSHA == "" || c.RestartOnTip || c.BlockConflict != nil || c.TrunkFixer != nil || c.SplitCall != nil || c.RewriteCall != nil {
		return false, nil
	}
	var findings []string
	switch p.Step {
	case RefusalVerifyNotDone:
		if p.VerifyFeedback != nil {
			findings = verifyFindingTexts(p.VerifyFeedback)
		}
	case RefusalGate:
		// Only the exact checks that passed on the candidate's base are attributed.
		for _, check := range p.Checks {
			if slices.Contains(c.BaseGreenChecks, check.CheckID) {
				findings = append(findings, check.CheckID)
			}
		}
	}
	if len(findings) == 0 {
		return false, nil
	}
	r := tx.Reader()
	admitted, err := internalplanner.ReadPilotAdmission(r)
	if err != nil || !admitted[c.ItemID] {
		return false, err
	}
	runID := judgeWriterRun(c)
	var seat string
	err = r.QueryRow(`SELECT COALESCE(NULLIF(n.seat,''),rr.seat,'') FROM runs rr LEFT JOIN node_runs n ON n.run_id=rr.run_id
 WHERE rr.run_id=? AND rr.item_id=? AND rr.finished_at>0 AND rr.state='exited'`, runID, c.ItemID).Scan(&seat)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	row, _, err := readItemByID(r, c.ItemID)
	if err != nil {
		return false, err
	}
	evidence, err := json.Marshal(struct {
		Head     string   `json:"head"`
		Base     string   `json:"base"`
		Findings []string `json:"findings"`
	}{c.HeadSHA, c.BaseSHA, findings})
	if err != nil {
		return false, err
	}
	return chargePilotRejection(tx, row, runID, seat, string(evidence))
}

func verifyFindingTexts(f *verifyFeedback) []string {
	var out []string
	for _, finding := range f.Findings {
		out = append(out, finding.Text())
	}
	return out
}
