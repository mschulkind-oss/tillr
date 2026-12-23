package lanelease

import (
	"context"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// TxHandlers binds the statemap-generated Handlers interface to an active
// SQLite write transaction on the lanes table.
type TxHandlers struct {
	Tx                   *store.Tx
	At                   time.Time
	RetState             string
	Epoch                int64
	CurRunID             *string
	LeasedUntil          *int64
	Found                bool
	Lifecycle            string
	RequireLeased        bool
	OnAcquireExamination func(tx *store.Tx, runID string, at time.Time) error
	OnReleaseExamination func(tx *store.Tx, runID string, at time.Time) error
}

var _ Handlers = (*TxHandlers)(nil)

// ReadTxSnapshot reads laneID's current row in tx and classifies its canonical
// State alongside a TxHandlers bound to that snapshot.
func ReadTxSnapshot(tx *store.Tx, laneID, groupID string) (State, *TxHandlers, error) {
	retState, epoch, curRunID, leasedUntil, found, err := run.ReadLaneEpoch(tx.Reader(), laneID)
	if err != nil {
		return "", nil, err
	}
	lifecycle, err := run.ReadLaneLifecycle(tx.Reader(), laneID)
	if err != nil {
		return "", nil, err
	}
	h := &TxHandlers{
		Tx:          tx,
		RetState:    retState,
		Epoch:       epoch,
		CurRunID:    curRunID,
		LeasedUntil: leasedUntil,
		Found:       found,
		Lifecycle:   lifecycle,
	}
	if !found {
		return "", h, nil
	}
	legacyState := run.LaneStateIdle
	if retState == run.LaneRetentionLeased {
		legacyState = run.LaneStateLeased
	}
	isROGroup := groupID != "" && curRunID != nil && *curRunID == groupID && retState == run.LaneRetentionLeased
	st := StateFromLaneRow(retState, legacyState, leasedUntil != nil, isROGroup)
	return st, h, nil
}

func (h *TxHandlers) CanAcquireLease(_ context.Context, in LeaseInput) (bool, error) {
	if in.LeaseEpoch <= h.Epoch {
		return false, nil
	}
	return in.LaneID != "" && in.RunID != "", nil
}

func (h *TxHandlers) AcquireWorkerLease(_ context.Context, in LeaseInput) (LeaseOutput, error) {
	var until *int64
	if in.HasExpiry {
		v := h.At.UnixMilli()
		until = &v
	}
	epoch, err := run.LeaseLane(h.Tx, in.LaneID, in.RunID, until, h.At)
	if err != nil {
		return LeaseOutput{}, err
	}
	return LeaseOutput{LeaseEpoch: epoch}, nil
}

func (h *TxHandlers) HasPendingCandidate(_ context.Context, in RetainCandidateInput) (bool, error) {
	if in.LeaseEpoch <= h.Epoch {
		return false, nil
	}
	return h.Found && in.LaneID != "" && in.RunID != "", nil
}

func (h *TxHandlers) RetainCandidateLease(_ context.Context, in RetainCandidateInput) (RetainCandidateOutput, error) {
	runID := in.RunID
	epoch, err := run.TransitionLane(h.Tx, in.LaneID, h.RetState, run.LaneRetentionRetainingCandidate, h.Epoch, &runID, nil, h.At)
	if err != nil {
		return RetainCandidateOutput{}, err
	}
	return RetainCandidateOutput{LeaseEpoch: epoch}, nil
}

func (h *TxHandlers) ShouldPreserveLane(_ context.Context, in PreserveInput) (bool, error) {
	if in.LeaseEpoch <= h.Epoch {
		return false, nil
	}
	return h.Found && in.LaneID != "", nil
}

func (h *TxHandlers) PreserveLaneCheckout(_ context.Context, in PreserveInput) (PreserveOutput, error) {
	var runPtr *string
	if in.RunID != "" {
		r := in.RunID
		runPtr = &r
	}
	epoch, err := run.TransitionLane(h.Tx, in.LaneID, h.RetState, run.LaneRetentionPreserved, h.Epoch, runPtr, nil, h.At)
	if err != nil {
		return PreserveOutput{}, err
	}
	return PreserveOutput{LeaseEpoch: epoch}, nil
}

func (h *TxHandlers) LeaseMatchesHolder(_ context.Context, in ReleaseInput) (bool, error) {
	if in.LeaseEpoch <= h.Epoch {
		return false, nil
	}
	if !h.Found || h.CurRunID == nil {
		return false, nil
	}
	if in.RunID != "" && *h.CurRunID == in.RunID {
		return true, nil
	}
	if in.GroupID != "" && *h.CurRunID == in.GroupID {
		return true, nil
	}
	return false, nil
}

func (h *TxHandlers) ReleaseLaneToFree(_ context.Context, in ReleaseInput) (ReleaseOutput, error) {
	var ids []string
	if in.RunID != "" {
		ids = append(ids, in.RunID)
	}
	if in.GroupID != "" && in.GroupID != in.RunID {
		ids = append(ids, in.GroupID)
	}
	released, err := run.ReleaseLaneAnyRun(h.Tx, in.LaneID, ids, h.RequireLeased, false, h.At)
	if err != nil {
		return ReleaseOutput{}, err
	}
	if h.OnReleaseExamination != nil && in.RunID != "" {
		if err := h.OnReleaseExamination(h.Tx, in.RunID, h.At); err != nil {
			return ReleaseOutput{}, err
		}
	}
	return ReleaseOutput{Released: released, LeaseEpoch: h.Epoch + 1}, nil
}

func (h *TxHandlers) CanClaimExamination(_ context.Context, in ClaimExaminationInput) (bool, error) {
	if in.LeaseEpoch <= h.Epoch {
		return false, nil
	}
	return h.Found && in.LaneID != "" && in.RunID != "", nil
}

func (h *TxHandlers) AcquireExaminationLease(_ context.Context, in ClaimExaminationInput) (ClaimExaminationOutput, error) {
	epoch, err := run.LeaseLane(h.Tx, in.LaneID, in.RunID, nil, h.At)
	if err != nil {
		return ClaimExaminationOutput{}, err
	}
	if h.OnAcquireExamination != nil {
		if err := h.OnAcquireExamination(h.Tx, in.RunID, h.At); err != nil {
			return ClaimExaminationOutput{}, err
		}
	}
	return ClaimExaminationOutput{LeaseEpoch: epoch}, nil
}

func (h *TxHandlers) LeaseHeldByCandidateRun(_ context.Context, in HandoffReadOnlyGroupInput) (bool, error) {
	if in.LeaseEpoch <= h.Epoch {
		return false, nil
	}
	return h.Found && h.RetState == run.LaneRetentionLeased && h.CurRunID != nil && *h.CurRunID == in.CandidateRunID && in.GroupID != "", nil
}

func (h *TxHandlers) TransferLeaseToReadOnlyGroup(_ context.Context, in HandoffReadOnlyGroupInput) (HandoffReadOnlyGroupOutput, error) {
	epoch, err := run.LeaseLane(h.Tx, in.LaneID, in.GroupID, nil, h.At)
	if err != nil {
		return HandoffReadOnlyGroupOutput{}, err
	}
	return HandoffReadOnlyGroupOutput{Transferred: true, LeaseEpoch: epoch}, nil
}

func (h *TxHandlers) LeaseHeldByReadOnlyGroup(_ context.Context, in RestoreExaminationInput) (bool, error) {
	if in.LeaseEpoch <= h.Epoch {
		return false, nil
	}
	return h.Found && h.RetState == run.LaneRetentionLeased && h.CurRunID != nil && *h.CurRunID == in.GroupID && in.CandidateRunID != "", nil
}

func (h *TxHandlers) LaneFreedAfterReadOnlyGroup(_ context.Context, in RestoreExaminationInput) (bool, error) {
	if in.LeaseEpoch <= h.Epoch {
		return false, nil
	}
	return h.Found && h.RetState == run.LaneRetentionFree && in.CandidateRunID != "", nil
}

func (h *TxHandlers) RestoreCandidateExaminationLease(_ context.Context, in RestoreExaminationInput) (RestoreExaminationOutput, error) {
	epoch, err := run.LeaseLane(h.Tx, in.LaneID, in.CandidateRunID, nil, h.At)
	if err != nil {
		return RestoreExaminationOutput{}, err
	}
	return RestoreExaminationOutput{Restored: true, LeaseEpoch: epoch}, nil
}

func (h *TxHandlers) LaneEligibleForReclaim(_ context.Context, in BeginReclaimInput) (bool, error) {
	if in.LeaseEpoch <= h.Epoch {
		return false, nil
	}
	return h.Found && h.RetState == run.LaneRetentionFree && h.Lifecycle != run.LaneLifecycleRetired && in.LaneID != "", nil
}

func (h *TxHandlers) MarkLaneReclaiming(_ context.Context, in BeginReclaimInput) (BeginReclaimOutput, error) {
	epoch, err := run.TransitionLane(h.Tx, in.LaneID, run.LaneRetentionFree, run.LaneRetentionReclaiming, h.Epoch, nil, nil, h.At)
	if err != nil {
		return BeginReclaimOutput{}, err
	}
	return BeginReclaimOutput{LeaseEpoch: epoch}, nil
}

func (h *TxHandlers) ReclaimDeletionReady(_ context.Context, in CompleteReclaimInput) (bool, error) {
	return h.Found && h.RetState == run.LaneRetentionReclaiming && in.LaneID != "", nil
}

func (h *TxHandlers) DeleteReclaimedLane(_ context.Context, in CompleteReclaimInput) (CompleteReclaimOutput, error) {
	epoch, err := run.TransitionLane(h.Tx, in.LaneID, run.LaneRetentionReclaiming, run.LaneRetentionFree, h.Epoch, nil, nil, h.At)
	if err != nil {
		return CompleteReclaimOutput{}, err
	}
	res, err := h.Tx.Exec(`DELETE FROM lanes WHERE lane_id = ? AND retention_state = ? AND lease_epoch = ? AND lifecycle <> 'retired'`, in.LaneID, run.LaneRetentionFree, epoch)
	if err != nil {
		return CompleteReclaimOutput{}, err
	}
	n, err := res.RowsAffected()
	return CompleteReclaimOutput{Deleted: n > 0}, err
}

func (h *TxHandlers) ReclaimAborted(_ context.Context, in AbortReclaimInput) (bool, error) {
	if in.LeaseEpoch <= h.Epoch {
		return false, nil
	}
	return h.Found && h.RetState == run.LaneRetentionReclaiming && in.LaneID != "", nil
}

func (h *TxHandlers) RestoreReclaimingLaneToFree(_ context.Context, in AbortReclaimInput) (AbortReclaimOutput, error) {
	epoch, err := run.TransitionLane(h.Tx, in.LaneID, run.LaneRetentionReclaiming, run.LaneRetentionFree, h.Epoch, nil, nil, h.At)
	if err != nil {
		return AbortReclaimOutput{}, err
	}
	return AbortReclaimOutput{LeaseEpoch: epoch}, nil
}
