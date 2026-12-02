package trunkproof

import (
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/mschulkind-oss/tillr/statemachine"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	StateUnproved = "unproved"
	StateProving  = "proving"
	StateProved   = "proved"
	StateFailed   = "failed"
)

// TrunkProofsDDL creates the trunk_proofs table keyed by (trunk_sha, proof_epoch).
const TrunkProofsDDL = `CREATE TABLE IF NOT EXISTS trunk_proofs (
  trunk_sha   TEXT PRIMARY KEY,
  proof_epoch INTEGER NOT NULL DEFAULT 1,
  state       TEXT NOT NULL DEFAULT 'unproved',
  updated_at  INTEGER NOT NULL DEFAULT 0
);`

func init() {
	if err := store.RegisterDDL("trunkproof", TrunkProofsDDL); err != nil {
		panic(err)
	}
}

// DeclaredTrunkProofMachine returns the state machine governing trunk_proofs.
func DeclaredTrunkProofMachine() statemachine.Declaration {
	return statemachine.Declaration{
		Table:            "trunk_proofs",
		IDColumn:         "trunk_sha",
		StateColumn:      "state",
		GenerationColumn: "proof_epoch",
		States:           []string{StateUnproved, StateProving, StateProved, StateFailed},
		Initial:          []string{StateUnproved},
		Terminal:         []string{StateProved, StateFailed},
		Edges: []statemachine.Edge{
			{From: StateUnproved, To: StateProving},
			{From: StateUnproved, To: StateProved},
			{From: StateUnproved, To: StateFailed},
			{From: StateProving, To: StateProved},
			{From: StateProving, To: StateFailed},
			{From: StateFailed, To: StateProving},
			{From: StateFailed, To: StateProved},
			{From: StateProved, To: StateProving},
			{From: StateProved, To: StateFailed},
		},
	}
}

// EnsureTip ensures trunkSHA has a row in trunk_proofs (starting in unproved at epoch 1)
// and returns its current (proof_epoch, state).
func EnsureTip(tx *store.Tx, trunkSHA string, at time.Time) (int64, string, error) {
	if trunkSHA == "" {
		return 0, "", fmt.Errorf("trunkproof: trunk_sha is empty")
	}
	var epoch int64
	var state string
	err := tx.QueryRow(`SELECT proof_epoch, state FROM trunk_proofs WHERE trunk_sha = ?`, trunkSHA).Scan(&epoch, &state)
	if errors.Is(err, sql.ErrNoRows) {
		_, err = tx.Exec(`INSERT INTO trunk_proofs (trunk_sha, proof_epoch, state, updated_at) VALUES (?, 1, ?, ?)`,
			trunkSHA, StateUnproved, at.UnixMilli())
		if err != nil {
			return 0, "", err
		}
		return 1, StateUnproved, nil
	}
	return epoch, state, err
}

// Transition moves trunkSHA from -> to guarded by expectedEpoch.
func Transition(tx *store.Tx, trunkSHA, from, to string, expectedEpoch int64, at time.Time) error {
	if err := statemachine.TransitionTx(tx, DeclaredTrunkProofMachine(), statemachine.Request{
		ID: trunkSHA, From: from, To: to, ExpectedGen: expectedEpoch, At: at,
	}); err != nil {
		return err
	}
	_, err := tx.Exec(`UPDATE trunk_proofs SET updated_at = ? WHERE trunk_sha = ?`, at.UnixMilli(), trunkSHA)
	return err
}

// RecordState ensures trunkSHA exists and transitions it to target state if not already there.
func RecordState(tx *store.Tx, trunkSHA, to string, at time.Time) error {
	epoch, state, err := EnsureTip(tx, trunkSHA, at)
	if err != nil {
		return err
	}
	if state == to {
		return nil
	}
	return Transition(tx, trunkSHA, state, to, epoch, at)
}

// ReadTip returns the current (state, proof_epoch, found) for trunkSHA.
func ReadTip(r *store.Reader, trunkSHA string) (state string, epoch int64, ok bool, err error) {
	err = r.QueryRow(`SELECT state, proof_epoch FROM trunk_proofs WHERE trunk_sha = ?`, trunkSHA).Scan(&state, &epoch)
	if errors.Is(err, sql.ErrNoRows) {
		return "", 0, false, nil
	}
	if err != nil {
		return "", 0, false, err
	}
	return state, epoch, true, nil
}

// CanClearTrunkRedHold reports whether a trunk-red hold on redSHA can clear because
// currentTipSHA has reached StateProved and is at or descends from redSHA.
func CanClearTrunkRedHold(r *store.Reader, redSHA, currentTipSHA string, isDescendant func(ancestor, descendant string) (bool, error)) (bool, error) {
	if currentTipSHA == "" {
		return false, nil
	}
	state, _, ok, err := ReadTip(r, currentTipSHA)
	if err != nil || !ok || state != StateProved {
		return false, err
	}
	if redSHA == "" || currentTipSHA == redSHA {
		return true, nil
	}
	if isDescendant == nil {
		return false, nil
	}
	return isDescendant(redSHA, currentTipSHA)
}
