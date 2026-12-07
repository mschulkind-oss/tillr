package land

import (
	"database/sql"
	"encoding/json"
	"fmt"

	"github.com/mschulkind-oss/tillr-land/schema"
)

// SQLExecutor is satisfied by *sql.DB and *sql.Tx so test builders can seed
// landing rows inside an existing transaction or directly on a database.
type SQLExecutor interface {
	Exec(query string, args ...any) (sql.Result, error)
}

// SeedLanding describes one landings row to seed for tests.
type SeedLanding struct {
	LandingID         string
	ItemID            string
	RunID             string
	VerdictID         string
	Result            string
	Reason            string
	BaseSHA           string
	HeadSHA           string
	TrunkBefore       string
	TrunkAfter        string
	GatedTree         string
	LandedTree        string
	ConflictPaths     []string
	GateSkippedReason string
	EventSeq          int64
	Kind              string
}

// SeedLandingClaim describes one landing_claims row to seed for tests.
type SeedLandingClaim struct {
	RunID       string
	ItemID      string
	BaseRef     string
	HeadSHA     string
	CommitSHA   string
	TrunkBefore string
	ClaimedAt   int64
	Kind        string
	State       string
	Generation  int64
}

func ensureLandTables(exec SQLExecutor) error {
	_, err := exec.Exec(schema.LandDDL)
	return err
}

// SeedLandings ensures land tables exist and inserts test landing rows through
// land's own column encoding so consumer tests never hand-type landings DDL or
// INSERT statements.
func SeedLandings(exec SQLExecutor, rows ...SeedLanding) error {
	if err := ensureLandTables(exec); err != nil {
		return fmt.Errorf("ensuring land tables: %w", err)
	}
	for _, row := range rows {
		if row.LandingID == "" {
			return fmt.Errorf("SeedLanding requires LandingID")
		}
		if row.ItemID == "" {
			return fmt.Errorf("SeedLanding requires ItemID")
		}
		result := row.Result
		if result == "" {
			result = ResultLanded
		}
		kind := row.Kind
		if kind == "" {
			kind = KindFinal
		}
		conflicts := "[]"
		if len(row.ConflictPaths) > 0 {
			raw, err := json.Marshal(row.ConflictPaths)
			if err != nil {
				return fmt.Errorf("encoding conflict_paths for %s: %w", row.LandingID, err)
			}
			conflicts = string(raw)
		}
		if _, err := exec.Exec(
			`INSERT INTO landings (
				landing_id, item_id, run_id, verdict_id, result, reason,
				base_sha, head_sha, trunk_before, trunk_after,
				gated_tree, landed_tree, conflict_paths, gate_skipped_reason,
				event_seq, kind
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			row.LandingID, row.ItemID, row.RunID, row.VerdictID, result, row.Reason,
			row.BaseSHA, row.HeadSHA, row.TrunkBefore, row.TrunkAfter,
			row.GatedTree, row.LandedTree, conflicts, row.GateSkippedReason,
			row.EventSeq, kind,
		); err != nil {
			return fmt.Errorf("inserting landing %s: %w", row.LandingID, err)
		}
	}
	return nil
}

// SeedLandingClaims ensures land tables exist and inserts test landing_claims
// rows through land's own column encoding and initial state defaults.
func SeedLandingClaims(exec SQLExecutor, claims ...SeedLandingClaim) error {
	if err := ensureLandTables(exec); err != nil {
		return fmt.Errorf("ensuring land tables: %w", err)
	}
	for _, claim := range claims {
		if claim.RunID == "" {
			return fmt.Errorf("SeedLandingClaim requires RunID")
		}
		if claim.ItemID == "" {
			return fmt.Errorf("SeedLandingClaim requires ItemID")
		}
		baseRef := claim.BaseRef
		if baseRef == "" {
			baseRef = "refs/heads/main"
		}
		kind := claim.Kind
		if kind == "" {
			kind = KindFinal
		}
		state := claim.State
		if state == "" {
			state = LandingStatePrepared
		}
		if _, err := exec.Exec(
			`INSERT INTO landing_claims (
				run_id, item_id, base_ref, head_sha, commit_sha,
				trunk_before, claimed_at, kind, state, generation
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			claim.RunID, claim.ItemID, baseRef, claim.HeadSHA, claim.CommitSHA,
			claim.TrunkBefore, claim.ClaimedAt, kind, state, claim.Generation,
		); err != nil {
			return fmt.Errorf("inserting landing claim %s: %w", claim.RunID, err)
		}
	}
	return nil
}

// ClearLandingClaims transitions active test claims to abandoned and deletes
// them so landing_claims state machine triggers are satisfied. If no runIDs are
// provided, all claims are cleared.
func ClearLandingClaims(exec SQLExecutor, runIDs ...string) error {
	if len(runIDs) == 0 {
		if _, err := exec.Exec(
			`UPDATE landing_claims SET state = ? WHERE state IN (?, ?)`,
			LandingStateAbandoned, LandingStatePrepared, LandingStatePublishing,
		); err != nil {
			return fmt.Errorf("abandoning landing claims: %w", err)
		}
		if _, err := exec.Exec(`DELETE FROM landing_claims`); err != nil {
			return fmt.Errorf("deleting landing claims: %w", err)
		}
		return nil
	}
	for _, runID := range runIDs {
		if _, err := exec.Exec(
			`UPDATE landing_claims SET state = ? WHERE run_id = ? AND state IN (?, ?)`,
			LandingStateAbandoned, runID, LandingStatePrepared, LandingStatePublishing,
		); err != nil {
			return fmt.Errorf("abandoning landing claim %s: %w", runID, err)
		}
		if _, err := exec.Exec(`DELETE FROM landing_claims WHERE run_id = ?`, runID); err != nil {
			return fmt.Errorf("deleting landing claim %s: %w", runID, err)
		}
	}
	return nil
}
