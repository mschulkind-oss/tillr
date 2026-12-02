package land

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/mschulkind-oss/tillr/statemachine"
	"github.com/mschulkind-oss/tillr/store"
)

// Candidate machine states.
const (
	CandidateStateCaptured         = "captured"
	CandidateStateChecking         = "checking"
	CandidateStateAwaitingEvidence = "awaiting-evidence"
	CandidateStateEligible         = "eligible"
	CandidateStateRejected         = "rejected"
	CandidateStatePublishing       = "publishing"
	CandidateStatePublished        = "published"
	CandidateStateSuperseded       = "superseded"
)

// CandidateRecord is one revision-bound row in candidate_records, keyed by
// (item_id, base_sha, tree_sha, kind).
type CandidateRecord struct {
	CandidateID     string
	ItemID          string
	RunID           string
	BaseSHA         string
	HeadSHA         string
	TreeSHA         string
	Kind            string
	State           string
	Generation      int64
	GateVerdictID   string
	VerifyVerdictID string
	Reason          string
	CreatedAt       int64
	UpdatedAt       int64
}

// DeclaredCandidateMachine returns the state machine governing candidate_records.
func DeclaredCandidateMachine() statemachine.Declaration {
	return statemachine.Declaration{
		Table:            "candidate_records",
		IDColumn:         "candidate_id",
		StateColumn:      "state",
		GenerationColumn: "generation",
		States: []string{
			CandidateStateCaptured,
			CandidateStateChecking,
			CandidateStateAwaitingEvidence,
			CandidateStateEligible,
			CandidateStateRejected,
			CandidateStatePublishing,
			CandidateStatePublished,
			CandidateStateSuperseded,
		},
		Initial:     []string{CandidateStateCaptured},
		Terminal:    []string{CandidateStateRejected, CandidateStatePublished, CandidateStateSuperseded},
		Reclaimable: []string{CandidateStateRejected, CandidateStatePublished, CandidateStateSuperseded},
		Edges: []statemachine.Edge{
			{From: CandidateStateCaptured, To: CandidateStateChecking},
			{From: CandidateStateCaptured, To: CandidateStateSuperseded},
			{From: CandidateStateChecking, To: CandidateStateAwaitingEvidence},
			{From: CandidateStateChecking, To: CandidateStateEligible, Guard: guardCandidateEligible},
			{From: CandidateStateChecking, To: CandidateStateRejected},
			{From: CandidateStateChecking, To: CandidateStateSuperseded},
			{From: CandidateStateAwaitingEvidence, To: CandidateStateChecking},
			{From: CandidateStateAwaitingEvidence, To: CandidateStateEligible, Guard: guardCandidateEligible},
			{From: CandidateStateAwaitingEvidence, To: CandidateStateRejected},
			{From: CandidateStateAwaitingEvidence, To: CandidateStateSuperseded},
			{From: CandidateStateEligible, To: CandidateStatePublishing},
			{From: CandidateStateEligible, To: CandidateStateRejected},
			{From: CandidateStateEligible, To: CandidateStateSuperseded},
			{From: CandidateStatePublishing, To: CandidateStatePublished},
			{From: CandidateStatePublishing, To: CandidateStateEligible},
			{From: CandidateStatePublishing, To: CandidateStateRejected},
			{From: CandidateStatePublishing, To: CandidateStateSuperseded},
		},
	}
}

func guardCandidateEligible(tx *store.Tx, id, _, _ string) error {
	var kind, gateVerdictID, verifyVerdictID string
	err := tx.QueryRow(
		`SELECT kind, gate_verdict_id, verify_verdict_id FROM candidate_records WHERE candidate_id = ?`,
		id,
	).Scan(&kind, &gateVerdictID, &verifyVerdictID)
	if err != nil {
		return fmt.Errorf("reading candidate %s: %w", id, err)
	}
	if gateVerdictID == "" {
		return fmt.Errorf("candidate %s is missing a revision-bound gate verdict", id)
	}
	if kind == KindFinal && verifyVerdictID == "" {
		return fmt.Errorf("candidate %s (%s) is missing a revision-bound verify verdict", id, kind)
	}
	return nil
}

// CandidateID returns the deterministic candidate_id for (itemID, baseSHA, treeSHA, kind).
func CandidateID(itemID, baseSHA, treeSHA, kind string) string {
	sum := sha256.Sum256([]byte(itemID + "\x00" + baseSHA + "\x00" + treeSHA + "\x00" + kind))
	return "cand-" + hex.EncodeToString(sum[:12])
}

func readCandidateByID(r rowQueryer, candidateID string) (CandidateRecord, bool, error) {
	var rec CandidateRecord
	err := r.QueryRow(
		`SELECT candidate_id, item_id, run_id, base_sha, head_sha, tree_sha, kind, state, generation,
		        gate_verdict_id, verify_verdict_id, reason, created_at, updated_at
		   FROM candidate_records WHERE candidate_id = ?`,
		candidateID,
	).Scan(
		&rec.CandidateID, &rec.ItemID, &rec.RunID, &rec.BaseSHA, &rec.HeadSHA, &rec.TreeSHA,
		&rec.Kind, &rec.State, &rec.Generation, &rec.GateVerdictID, &rec.VerifyVerdictID,
		&rec.Reason, &rec.CreatedAt, &rec.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return CandidateRecord{}, false, nil
	}
	if err != nil {
		return CandidateRecord{}, false, Internalf("reading candidate %s: %v", candidateID, err)
	}
	return rec, true, nil
}

// ReadCandidateByKey reads a candidate_records row by its natural key (item_id, base_sha, tree_sha, kind).
func ReadCandidateByKey(r rowQueryer, itemID, baseSHA, treeSHA, kind string) (CandidateRecord, bool, error) {
	normKind, err := NormalizeKind(kind)
	if err != nil {
		return CandidateRecord{}, false, err
	}
	return readCandidateByID(r, CandidateID(itemID, baseSHA, treeSHA, normKind))
}

// CaptureCandidateTx records a candidate in `captured` state and marks any older
// non-terminal candidates on the same (item_id, kind) with a different (base_sha, tree_sha)
// as `superseded`.
func CaptureCandidateTx(tx *store.Tx, rec CandidateRecord, at time.Time) (CandidateRecord, error) {
	kind, err := NormalizeKind(rec.Kind)
	if err != nil {
		return CandidateRecord{}, err
	}
	if rec.ItemID == "" {
		return CandidateRecord{}, Usagef("candidate needs item_id")
	}
	if rec.BaseSHA == "" {
		return CandidateRecord{}, Usagef("candidate needs base_sha")
	}
	if rec.TreeSHA == "" {
		return CandidateRecord{}, Usagef("candidate needs tree_sha")
	}
	rec.Kind = kind
	if rec.CandidateID == "" {
		rec.CandidateID = CandidateID(rec.ItemID, rec.BaseSHA, rec.TreeSHA, rec.Kind)
	}
	nowMS := at.UTC().UnixMilli()

	// Supersede older active candidates on the same item and kind with a different (base_sha, tree_sha).
	type oldCandidate struct {
		id    string
		state string
		gen   int64
	}
	rows, err := tx.Query(
		`SELECT candidate_id, state, generation
		   FROM candidate_records
		  WHERE item_id = ? AND kind = ? AND NOT (base_sha = ? AND tree_sha = ?)
		    AND state NOT IN (?, ?, ?)
		  ORDER BY created_at ASC, candidate_id ASC`,
		rec.ItemID, rec.Kind, rec.BaseSHA, rec.TreeSHA,
		CandidateStateRejected, CandidateStatePublished, CandidateStateSuperseded,
	)
	if err != nil {
		return CandidateRecord{}, Internalf("listing older candidates for %s: %v", rec.ItemID, err)
	}
	var older []oldCandidate
	for rows.Next() {
		var o oldCandidate
		if err := rows.Scan(&o.id, &o.state, &o.gen); err != nil {
			rows.Close()
			return CandidateRecord{}, Internalf("scanning older candidate for %s: %v", rec.ItemID, err)
		}
		older = append(older, o)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return CandidateRecord{}, Internalf("reading older candidates for %s: %v", rec.ItemID, err)
	}
	rows.Close()

	m := DeclaredCandidateMachine()
	for _, o := range older {
		if err := statemachine.TransitionTx(tx, m, statemachine.Request{
			ID:          o.id,
			From:        o.state,
			To:          CandidateStateSuperseded,
			ExpectedGen: o.gen,
			At:          at,
		}); err != nil {
			return CandidateRecord{}, err
		}
		if _, err := tx.Exec(
			`UPDATE candidate_records SET reason = 'superseded by newer candidate', updated_at = ? WHERE candidate_id = ?`,
			nowMS, o.id,
		); err != nil {
			return CandidateRecord{}, Internalf("updating superseded candidate %s: %v", o.id, err)
		}
	}

	existing, found, err := readCandidateByID(tx, rec.CandidateID)
	if err != nil {
		return CandidateRecord{}, err
	}
	if found {
		if (rec.RunID != "" && existing.RunID != rec.RunID) || (rec.HeadSHA != "" && existing.HeadSHA != rec.HeadSHA) {
			runID := existing.RunID
			if rec.RunID != "" {
				runID = rec.RunID
			}
			headSHA := existing.HeadSHA
			if rec.HeadSHA != "" {
				headSHA = rec.HeadSHA
			}
			if _, err := tx.Exec(
				`UPDATE candidate_records SET run_id = ?, head_sha = ?, updated_at = ? WHERE candidate_id = ?`,
				runID, headSHA, nowMS, existing.CandidateID,
			); err != nil {
				return CandidateRecord{}, Internalf("updating candidate %s metadata: %v", existing.CandidateID, err)
			}
		}
		updated, _, err := readCandidateByID(tx, existing.CandidateID)
		return updated, err
	}

	if _, err := tx.Exec(
		`INSERT INTO candidate_records
		   (candidate_id, item_id, run_id, base_sha, head_sha, tree_sha, kind, state, generation,
		    gate_verdict_id, verify_verdict_id, reason, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?, ?, ?, ?)`,
		rec.CandidateID, rec.ItemID, rec.RunID, rec.BaseSHA, rec.HeadSHA, rec.TreeSHA, rec.Kind,
		CandidateStateCaptured, rec.GateVerdictID, rec.VerifyVerdictID, rec.Reason, nowMS, nowMS,
	); err != nil {
		return CandidateRecord{}, Internalf("inserting candidate %s: %v", rec.CandidateID, err)
	}
	created, _, err := readCandidateByID(tx, rec.CandidateID)
	return created, err
}

// CaptureCandidate runs CaptureCandidateTx inside a store write transaction.
func CaptureCandidate(ctx context.Context, s *store.Store, rec CandidateRecord, at time.Time) (CandidateRecord, error) {
	var out CandidateRecord
	err := s.WriteTx(ctx, func(tx *store.Tx) error {
		var txErr error
		out, txErr = CaptureCandidateTx(tx, rec, at)
		return txErr
	})
	return out, err
}

// BindGateVerdictTx binds a passing revision-bound gate verdict to candidateID.
func BindGateVerdictTx(tx *store.Tx, candidateID string, v Verdict, at time.Time) error {
	rec, found, err := readCandidateByID(tx, candidateID)
	if err != nil {
		return err
	}
	if !found {
		return Usagef("candidate %s not found", candidateID)
	}
	if v.VerdictID == "" {
		return Usagef("gate verdict needs verdict_id")
	}
	if v.BaseSHA != rec.BaseSHA || v.TreeSHA != rec.TreeSHA {
		return Externalf("gate verdict %s (%s, %s) does not match candidate %s (%s, %s)",
			v.VerdictID, v.BaseSHA, v.TreeSHA, candidateID, rec.BaseSHA, rec.TreeSHA)
	}
	if v.Result != VerdictPass && v.Result != VerdictPassInherited {
		return Externalf("gate verdict %s result %q is not passing", v.VerdictID, v.Result)
	}
	_, err = tx.Exec(
		`UPDATE candidate_records SET gate_verdict_id = ?, updated_at = ? WHERE candidate_id = ?`,
		v.VerdictID, at.UTC().UnixMilli(), candidateID,
	)
	return err
}

// BindVerifyVerdictTx binds a revision-bound verify verdict to candidateID.
func BindVerifyVerdictTx(tx *store.Tx, candidateID, verifyVerdictID, baseSHA, treeSHA string, at time.Time) error {
	rec, found, err := readCandidateByID(tx, candidateID)
	if err != nil {
		return err
	}
	if !found {
		return Usagef("candidate %s not found", candidateID)
	}
	if verifyVerdictID == "" {
		return Usagef("verify verdict needs verdict_id")
	}
	if baseSHA != rec.BaseSHA || treeSHA != rec.TreeSHA {
		return Externalf("verify verdict %s (%s, %s) does not match candidate %s (%s, %s)",
			verifyVerdictID, baseSHA, treeSHA, candidateID, rec.BaseSHA, rec.TreeSHA)
	}
	_, err = tx.Exec(
		`UPDATE candidate_records SET verify_verdict_id = ?, updated_at = ? WHERE candidate_id = ?`,
		verifyVerdictID, at.UTC().UnixMilli(), candidateID,
	)
	return err
}

// EvaluateCandidate advances a captured or awaiting-evidence candidate through
// `checking -> eligible`. If a final candidate is missing a revision-bound gate or
// verify verdict, `checking -> eligible` is refused by the machine guard, the candidate
// moves to `awaiting-evidence`, and the *statemachine.RefusalError is returned alongside
// the updated CandidateRecord.
func EvaluateCandidate(ctx context.Context, s *store.Store, candidateID string, at time.Time) (CandidateRecord, error) {
	m := DeclaredCandidateMachine()
	var rec CandidateRecord
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var found bool
		var err error
		rec, found, err = readCandidateByID(r, candidateID)
		if err != nil {
			return err
		}
		if !found {
			return Usagef("candidate %s not found", candidateID)
		}
		return nil
	}); err != nil {
		return CandidateRecord{}, err
	}

	if rec.State == CandidateStateCaptured {
		if err := statemachine.Transition(ctx, s, m, statemachine.Request{
			ID:          candidateID,
			From:        CandidateStateCaptured,
			To:          CandidateStateChecking,
			ExpectedGen: rec.Generation,
			At:          at,
		}); err != nil {
			return rec, err
		}
		rec.State = CandidateStateChecking
		rec.Generation++
	}

	if rec.State == CandidateStateChecking || rec.State == CandidateStateAwaitingEvidence {
		err := statemachine.Transition(ctx, s, m, statemachine.Request{
			ID:          candidateID,
			From:        rec.State,
			To:          CandidateStateEligible,
			ExpectedGen: rec.Generation,
			At:          at,
		})
		if err == nil {
			_ = s.ReadTx(ctx, func(r *store.Reader) error {
				rec, _, _ = readCandidateByID(r, candidateID)
				return nil
			})
			return rec, nil
		}
		var refusal *statemachine.RefusalError
		if !errors.As(err, &refusal) {
			return rec, err
		}
		if rec.State == CandidateStateChecking {
			if moveErr := statemachine.Transition(ctx, s, m, statemachine.Request{
				ID:          candidateID,
				From:        CandidateStateChecking,
				To:          CandidateStateAwaitingEvidence,
				ExpectedGen: rec.Generation,
				At:          at,
			}); moveErr != nil {
				return rec, errors.Join(refusal, moveErr)
			}
			_ = s.WriteTx(ctx, func(tx *store.Tx) error {
				_, uerr := tx.Exec(
					`UPDATE candidate_records SET reason = ?, updated_at = ? WHERE candidate_id = ?`,
					refusal.Reason, at.UTC().UnixMilli(), candidateID,
				)
				return uerr
			})
		}
		_ = s.ReadTx(ctx, func(r *store.Reader) error {
			rec, _, _ = readCandidateByID(r, candidateID)
			return nil
		})
		return rec, refusal
	}

	return rec, nil
}

// TransitionCandidateTx moves a candidate_records row along a declared edge.
func TransitionCandidateTx(tx *store.Tx, candidateID, from, to string, expectedGen int64, reason string, at time.Time) error {
	if err := statemachine.TransitionTx(tx, DeclaredCandidateMachine(), statemachine.Request{
		ID:          candidateID,
		From:        from,
		To:          to,
		ExpectedGen: expectedGen,
		At:          at,
	}); err != nil {
		return err
	}
	if reason != "" {
		if _, err := tx.Exec(
			`UPDATE candidate_records SET reason = ?, updated_at = ? WHERE candidate_id = ?`,
			reason, at.UTC().UnixMilli(), candidateID,
		); err != nil {
			return err
		}
	}
	return nil
}
