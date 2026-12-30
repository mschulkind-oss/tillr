package faultclear

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/faults"
	"github.com/mschulkind-oss/tillr-drain/fixer"
	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// By is the actor recorded on a clearing made by the drain itself.
const By = "drain"

// Proving returns the first proof that clears hold: every check the hold names passed
// in it after the hold was raised, and its commit contains the hold's commit. contains
// answers that second question for a proof commit. A hold of another kind, naming no
// check or no commit, is never cleared.
func Proving(hold faults.Hold, proofs []fixer.CheckProof, contains func(proofCommit string) (bool, error)) (fixer.CheckProof, []string, bool, error) {
	if hold.ClearKind != string(holdrules.CheckAndCommit) || hold.ClearCommit == "" {
		return fixer.CheckProof{}, nil, false, nil
	}
	var named []string
	for _, c := range strings.Split(hold.ClearChecks, ",") {
		if c = strings.TrimSpace(c); c != "" {
			named = append(named, c)
		}
	}
	checks := fixer.ProvableChecks(named)
	if len(checks) == 0 {
		return fixer.CheckProof{}, nil, false, nil
	}
	for _, p := range proofs {
		if !p.Passed(checks, hold.AtMS) {
			continue
		}
		ok, err := contains(p.Commit)
		if err != nil {
			return fixer.CheckProof{}, nil, false, err
		}
		if ok {
			return p, checks, true, nil
		}
	}
	return fixer.CheckProof{}, nil, false, nil
}

// Clear appends drain.item-fault-cleared for hold, by the drain, recording the proving
// commit and checks.
func Clear(tx *store.Tx, hold faults.Hold, proof fixer.CheckProof, checks []string, at time.Time) error {
	raw, err := json.Marshal(hold)
	if err != nil {
		return err
	}
	fields := map[string]any{}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	fields["by"] = By
	fields["proof_commit"] = proof.Commit
	fields["proof_checks"] = checks
	body, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	if _, err = tx.Append(event.Event{Kind: faults.ClearedKind, ObjectType: "item", ObjectID: &hold.ItemID, Payload: body, At: at}); err != nil {
		return err
	}
	if err := faults.ReleasePilotFaultProof(tx, hold.ItemID, hold.Seq); err != nil {
		return err
	}
	if err := runhistory.ClearItemFaultHoldsTx(tx, hold.ItemID, at); err != nil {
		return err
	}
	return runhistory.RemoveFaultEdgeTx(tx, hold)
}
