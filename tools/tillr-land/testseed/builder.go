// Package testseed provides init-free test-only builders for seeding
// tillr-land-owned SQLite tables through tillr-land's own DDL instead of
// hand-typed SQL in consumer tests (RI-02).
package testseed

import (
	"database/sql"

	"github.com/mschulkind-oss/tillr-land/schema/ddl"
)

// SQLExecutor is satisfied by *sql.DB and *sql.Tx so test builders can seed
// land rows inside an existing transaction or directly on a database.
type SQLExecutor interface {
	Exec(query string, args ...any) (sql.Result, error)
}

func ensureDDL(exec SQLExecutor) error {
	_, err := exec.Exec(ddl.LandDDL)
	return err
}

// Landing describes one row of `landings`.
type Landing struct {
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
	ConflictPaths     string
	GateSkippedReason string
	EventSeq          int64
	Kind              string
}

// SeedLandings inserts rows into `landings`.
func SeedLandings(exec SQLExecutor, rows ...Landing) error {
	if err := ensureDDL(exec); err != nil {
		return err
	}
	for _, r := range rows {
		if r.ConflictPaths == "" {
			r.ConflictPaths = "[]"
		}
		if r.Kind == "" {
			r.Kind = "final"
		}
		if _, err := exec.Exec(
			`INSERT INTO landings (
				landing_id, item_id, run_id, verdict_id, result, reason,
				base_sha, head_sha, trunk_before, trunk_after, gated_tree, landed_tree,
				conflict_paths, gate_skipped_reason, event_seq, kind
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			r.LandingID, r.ItemID, r.RunID, r.VerdictID, r.Result, r.Reason,
			r.BaseSHA, r.HeadSHA, r.TrunkBefore, r.TrunkAfter, r.GatedTree, r.LandedTree,
			r.ConflictPaths, r.GateSkippedReason, r.EventSeq, r.Kind,
		); err != nil {
			return err
		}
	}
	return nil
}

// LandingClaim describes one row of `landing_claims`.
type LandingClaim struct {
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

// SeedLandingClaims inserts rows into `landing_claims`.
func SeedLandingClaims(exec SQLExecutor, rows ...LandingClaim) error {
	if err := ensureDDL(exec); err != nil {
		return err
	}
	for _, r := range rows {
		if r.Kind == "" {
			r.Kind = "final"
		}
		if r.State == "" {
			r.State = "prepared"
		}
		if _, err := exec.Exec(
			`INSERT INTO landing_claims (
				run_id, item_id, base_ref, head_sha, commit_sha, trunk_before,
				claimed_at, kind, state, generation
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			r.RunID, r.ItemID, r.BaseRef, r.HeadSHA, r.CommitSHA, r.TrunkBefore,
			r.ClaimedAt, r.Kind, r.State, r.Generation,
		); err != nil {
			return err
		}
	}
	return nil
}
