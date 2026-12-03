package land

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/mschulkind-oss/tillr-drain/shadowpartition"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/statemachine"
	"github.com/mschulkind-oss/tillr/store"
)

// Landing machine states.
const (
	LandingStatePrepared   = "prepared"
	LandingStatePublishing = "publishing"
	LandingStateRecorded   = "recorded"
	LandingStateAbandoned  = "abandoned"
)

// DeclaredLandingMachine returns the state machine governing landing_claims.
func DeclaredLandingMachine() statemachine.Declaration {
	return statemachine.Declaration{
		Table:            "landing_claims",
		IDColumn:         "run_id",
		StateColumn:      "state",
		GenerationColumn: "generation",
		States: []string{
			LandingStatePrepared,
			LandingStatePublishing,
			LandingStateRecorded,
			LandingStateAbandoned,
		},
		Initial:     []string{LandingStatePrepared, LandingStatePublishing},
		Terminal:    []string{LandingStateRecorded, LandingStateAbandoned},
		Reclaimable: []string{LandingStateRecorded, LandingStateAbandoned},
		Edges: []statemachine.Edge{
			{From: LandingStatePrepared, To: LandingStatePublishing},
			{From: LandingStatePrepared, To: LandingStateAbandoned},
			{From: LandingStatePublishing, To: LandingStateRecorded},
			{From: LandingStatePublishing, To: LandingStateAbandoned},
		},
	}
}

// RecoveryReport summarizes startup recovery of publishing landing claims.
type RecoveryReport struct {
	Recorded  int
	Abandoned int
}

func claimPrepareAndPublishTx(tx *store.Tx, req LandingRequest, commit, before, kind string) error {
	normKind, err := NormalizeKind(kind)
	if err != nil {
		return err
	}
	var state string
	var gen int64
	err = tx.QueryRow(`SELECT state, generation FROM landing_claims WHERE run_id = ?`, req.RunID).Scan(&state, &gen)
	if errors.Is(err, sql.ErrNoRows) {
		if _, err := tx.Exec(
			`INSERT INTO landing_claims (run_id, item_id, base_ref, head_sha, commit_sha, trunk_before, claimed_at, kind, state, generation)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 0)`,
			req.RunID, req.ItemID, req.BaseRef, req.HeadSHA, commit, before, req.At.UnixMilli(), normKind, LandingStatePrepared,
		); err != nil {
			return Internalf("preparing the landing claim of run %s: %v", req.RunID, err)
		}
		return statemachine.TransitionTx(tx, DeclaredLandingMachine(), statemachine.Request{
			ID:          req.RunID,
			From:        LandingStatePrepared,
			To:          LandingStatePublishing,
			ExpectedGen: 0,
			At:          req.At,
		})
	}
	if err != nil {
		return Internalf("reading landing claim of run %s: %v", req.RunID, err)
	}
	if state == LandingStateRecorded || state == LandingStateAbandoned {
		if _, err := tx.Exec(`DELETE FROM landing_claims WHERE run_id = ?`, req.RunID); err != nil {
			return Internalf("reclaiming settled landing claim of run %s: %v", req.RunID, err)
		}
		if _, err := tx.Exec(
			`INSERT INTO landing_claims (run_id, item_id, base_ref, head_sha, commit_sha, trunk_before, claimed_at, kind, state, generation)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 0)`,
			req.RunID, req.ItemID, req.BaseRef, req.HeadSHA, commit, before, req.At.UnixMilli(), normKind, LandingStatePrepared,
		); err != nil {
			return Internalf("preparing the landing claim of run %s: %v", req.RunID, err)
		}
		return statemachine.TransitionTx(tx, DeclaredLandingMachine(), statemachine.Request{
			ID:          req.RunID,
			From:        LandingStatePrepared,
			To:          LandingStatePublishing,
			ExpectedGen: 0,
			At:          req.At,
		})
	}
	if _, err := tx.Exec(
		`UPDATE landing_claims
		    SET item_id = ?, base_ref = ?, head_sha = ?, commit_sha = ?, trunk_before = ?, claimed_at = ?, kind = ?
		  WHERE run_id = ?`,
		req.ItemID, req.BaseRef, req.HeadSHA, commit, before, req.At.UnixMilli(), normKind, req.RunID,
	); err != nil {
		return Internalf("updating landing claim of run %s: %v", req.RunID, err)
	}
	if state == LandingStatePrepared {
		return statemachine.TransitionTx(tx, DeclaredLandingMachine(), statemachine.Request{
			ID:          req.RunID,
			From:        LandingStatePrepared,
			To:          LandingStatePublishing,
			ExpectedGen: gen,
			At:          req.At,
		})
	}
	return nil
}

func settleClaimRecordedTx(tx *store.Tx, runID string, at time.Time) error {
	var state string
	var gen int64
	err := tx.QueryRow(`SELECT state, generation FROM landing_claims WHERE run_id = ?`, runID).Scan(&state, &gen)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return Internalf("reading landing claim of run %s: %v", runID, err)
	}
	m := DeclaredLandingMachine()
	if state == LandingStatePrepared {
		if err := statemachine.TransitionTx(tx, m, statemachine.Request{
			ID:          runID,
			From:        LandingStatePrepared,
			To:          LandingStatePublishing,
			ExpectedGen: gen,
			At:          at,
		}); err != nil {
			return err
		}
		state = LandingStatePublishing
		gen++
	}
	if state == LandingStatePublishing {
		if err := statemachine.TransitionTx(tx, m, statemachine.Request{
			ID:          runID,
			From:        LandingStatePublishing,
			To:          LandingStateRecorded,
			ExpectedGen: gen,
			At:          at,
		}); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`DELETE FROM landing_claims WHERE run_id = ?`, runID); err != nil {
		return Internalf("releasing the claim of run %s: %v", runID, err)
	}
	return nil
}

func settleClaimAbandonedTx(tx *store.Tx, runID, commitSHA string, at time.Time) error {
	var state string
	var gen int64
	err := tx.QueryRow(`SELECT state, generation FROM landing_claims WHERE run_id = ? AND commit_sha = ?`, runID, commitSHA).Scan(&state, &gen)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return Internalf("reading landing claim of run %s: %v", runID, err)
	}
	m := DeclaredLandingMachine()
	if state == LandingStatePrepared || state == LandingStatePublishing {
		if err := statemachine.TransitionTx(tx, m, statemachine.Request{
			ID:          runID,
			From:        state,
			To:          LandingStateAbandoned,
			ExpectedGen: gen,
			At:          at,
		}); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`DELETE FROM landing_claims WHERE run_id = ? AND commit_sha = ?`, runID, commitSHA); err != nil {
		return Internalf("clearing abandoned claim of run %s: %v", runID, err)
	}
	return nil
}

type recoveryClaim struct {
	runID       string
	itemID      string
	baseRef     string
	headSHA     string
	commitSHA   string
	trunkBefore string
	kind        string
}

// RecoverPublishingClaims inspects all active landing_claims against trunk history under
// land.lock and settles each claim idempotently as `publishing -> recorded` (recording
// its landings receipt if missing) or `publishing -> abandoned` (when Git never moved).
func RecoverPublishingClaims(ctx context.Context, s *store.Store, t *Trunk, at time.Time) (RecoveryReport, error) {
	requestTrunk := *t
	requestTrunk.ctx = ctx
	t = &requestTrunk

	lock, err := t.LandLock()
	if err != nil {
		return RecoveryReport{}, err
	}
	if _, err := lock.Acquire(ctx, 0); err != nil {
		return RecoveryReport{}, err
	}
	defer lock.Release()

	var claims []recoveryClaim
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(
			`SELECT run_id, item_id, base_ref, head_sha, commit_sha, trunk_before, COALESCE(kind, 'final')
			   FROM landing_claims
			  WHERE state IN (?, ?)
			  ORDER BY run_id`,
			LandingStatePrepared, LandingStatePublishing,
		)
		if err != nil {
			return Internalf("reading publishing landing claims: %v", err)
		}
		defer rows.Close()
		for rows.Next() {
			var c recoveryClaim
			if err := rows.Scan(&c.runID, &c.itemID, &c.baseRef, &c.headSHA, &c.commitSHA, &c.trunkBefore, &c.kind); err != nil {
				return Internalf("scanning publishing landing claim: %v", err)
			}
			claims = append(claims, c)
		}
		return rows.Err()
	}); err != nil {
		return RecoveryReport{}, err
	}

	var report RecoveryReport
	for _, c := range claims {
		tip, err := t.Head(c.baseRef)
		if err != nil {
			return report, err
		}
		published := false
		if t.HasCommit(c.commitSHA) == nil {
			published, err = t.historyAncestor(c.commitSHA, tip)
			if err != nil {
				return report, err
			}
		}
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			if published {
				recorded, err := landingRecorded(tx, c.commitSHA)
				if err != nil {
					return err
				}
				if !recorded {
					baseSHA := c.trunkBefore
					var verdictID, treeSHA string
					_ = tx.QueryRow(
						`SELECT base_sha, gate_verdict_id, tree_sha
						   FROM candidate_records
						  WHERE item_id = ? AND head_sha = ? AND kind = ?
						  ORDER BY updated_at DESC LIMIT 1`,
						c.itemID, c.headSHA, c.kind,
					).Scan(&baseSHA, &verdictID, &treeSHA)
					if _, err := recordLanding(ctx, tx, Landing{
						ItemID:      c.itemID,
						RunID:       c.runID,
						VerdictID:   verdictID,
						Result:      ResultLanded,
						Kind:        c.kind,
						BaseRef:     c.baseRef,
						BaseSHA:     baseSHA,
						HeadSHA:     c.headSHA,
						TrunkBefore: c.trunkBefore,
						TrunkAfter:  c.commitSHA,
						GatedTree:   treeSHA,
						LandedTree:  treeSHA,
					}, at); err != nil {
						return err
					}
				}
				if err := settleCandidateOnRecoveryTx(tx, c.itemID, c.kind, CandidateStatePublished, at); err != nil {
					return err
				}
				if err := settleClaimRecordedTx(tx, c.runID, at); err != nil {
					return err
				}
				report.Recorded++
				return nil
			}
			if err := settleCandidateOnRecoveryTx(tx, c.itemID, c.kind, CandidateStateEligible, at); err != nil {
				return err
			}
			if err := settleClaimAbandonedTx(tx, c.runID, c.commitSHA, at); err != nil {
				return err
			}
			report.Abandoned++
			return nil
		}); err != nil {
			return report, err
		}
	}
	if err := evaluateReconciliationAfterRecovery(ctx, s, at); err != nil {
		return report, err
	}
	return report, nil
}

func evaluateReconciliationAfterRecovery(ctx context.Context, s *store.Store, at time.Time) error {
	var blast shadowpartition.BlastRadius
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		blast, err = shadowpartition.AssessSnapshot(r)
		return err
	}); err != nil {
		return err
	}
	return recordReconciliationFaultEvent(ctx, s, "land-startup-recovery", blast, at)
}

func recordReconciliationFaultEvent(ctx context.Context, s *store.Store, source string, blast shadowpartition.BlastRadius, at time.Time) error {
	if s == nil {
		return nil
	}
	digest := blast.Digest()
	var previous string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		_ = r.QueryRow(`SELECT coalesce(json_extract(payload,'$.digest'),'') FROM events WHERE kind=? ORDER BY seq DESC LIMIT 1`, ReconciliationFaultKind).Scan(&previous)
		return nil
	}); err != nil {
		return err
	}
	if digest == previous || (previous == "" && !blast.HasFaults()) {
		return nil
	}
	faults := blast.Faults
	if faults == nil {
		faults = []shadowpartition.Fault{}
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	body, err := json.Marshal(struct {
		Source           string                  `json:"source"`
		Faults           []shadowpartition.Fault `json:"faults"`
		GlobalHalt       bool                    `json:"global_halt"`
		QuarantinedItems []string                `json:"quarantined_items"`
		Digest           string                  `json:"digest"`
	}{
		Source:           source,
		Faults:           faults,
		GlobalHalt:       blast.GlobalHalt,
		QuarantinedItems: blast.QuarantinedItems(),
		Digest:           digest,
	})
	if err != nil {
		return err
	}
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{Kind: ReconciliationFaultKind, ObjectType: "queue", Payload: body, At: at.UTC()})
		return err
	})
}

func settleCandidateOnRecoveryTx(tx *store.Tx, itemID, kind, to string, at time.Time) error {
	var candID string
	var gen int64
	err := tx.QueryRow(
		`SELECT candidate_id, generation
		   FROM candidate_records
		  WHERE item_id = ? AND kind = ? AND state = ?
		  ORDER BY updated_at DESC LIMIT 1`,
		itemID, kind, CandidateStatePublishing,
	).Scan(&candID, &gen)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return Internalf("reading publishing candidate for %s: %v", itemID, err)
	}
	return TransitionCandidateTx(tx, candID, CandidateStatePublishing, to, gen, "", at)
}
