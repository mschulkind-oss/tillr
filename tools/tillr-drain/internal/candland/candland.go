package candland

import (
	"context"
	"errors"
	"time"

	"github.com/mschulkind-oss/tillr-land/land"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/statemachine"
	"github.com/mschulkind-oss/tillr/store"
)

// RecoverPublishingClaims checks if landing_claims has any active rows and, if so,
// opens the trunk at repo and settles each claim idempotently as `publishing -> recorded`
// or `publishing -> abandoned`.
func RecoverPublishingClaims(ctx context.Context, s *store.Store, repo string, at time.Time) (land.RecoveryReport, error) {
	if s == nil || repo == "" {
		return land.RecoveryReport{}, nil
	}
	var hasClaims bool
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var hasTable bool
		if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type='table' AND name='landing_claims')`).Scan(&hasTable); err != nil {
			return err
		}
		if !hasTable {
			return nil
		}
		return r.QueryRow(`SELECT EXISTS (SELECT 1 FROM landing_claims)`).Scan(&hasClaims)
	}); err != nil {
		return land.RecoveryReport{}, err
	}
	if !hasClaims {
		return land.RecoveryReport{}, nil
	}
	trunk, err := land.OpenTrunk(repo)
	if err != nil {
		return land.RecoveryReport{}, err
	}
	return land.RecoverPublishingClaims(ctx, s, trunk, at)
}

// EvaluateCandidateAndRetainLane captures (or updates) rec, evaluates it through
// `checking -> eligible`, and when a final deliverable is refused for missing
// revision-bound gate or verify evidence (moving to `awaiting-evidence`), keeps
// laneID in `retaining-candidate` (transitioning from `leased` or `examining` if needed).
func EvaluateCandidateAndRetainLane(ctx context.Context, s *store.Store, laneID string, rec land.CandidateRecord, at time.Time) (land.CandidateRecord, error) {
	captured, err := land.CaptureCandidate(ctx, s, rec, at)
	if err != nil {
		return land.CandidateRecord{}, err
	}
	evaluated, evalErr := land.EvaluateCandidate(ctx, s, captured.CandidateID, at)
	var refusal *statemachine.RefusalError
	if errors.As(evalErr, &refusal) && evaluated.State == land.CandidateStateAwaitingEvidence && laneID != "" {
		if retainErr := ensureLaneRetainingCandidate(ctx, s, laneID, captured.RunID, at); retainErr != nil {
			return evaluated, errors.Join(evalErr, retainErr)
		}
	}
	return evaluated, evalErr
}

func ensureLaneRetainingCandidate(ctx context.Context, s *store.Store, laneID, runID string, at time.Time) error {
	var state string
	var epoch int64
	var curRunID *string
	var found bool
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		state, epoch, curRunID, _, found, err = run.ReadLaneEpoch(r, laneID)
		return err
	}); err != nil {
		return err
	}
	if !found || state == run.LaneRetentionRetainingCandidate {
		return nil
	}
	if state != run.LaneRetentionLeased && state != run.LaneRetentionExamining {
		return nil
	}
	if runID == "" && curRunID != nil {
		runID = *curRunID
	}
	var runPtr *string
	if runID != "" {
		runPtr = &runID
	}
	_, err := run.TransitionLaneChecked(ctx, s, laneID, state, run.LaneRetentionRetainingCandidate, epoch, runPtr, nil, at)
	return err
}
