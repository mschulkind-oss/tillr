package runhistory

import (
	"encoding/json"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/runrecovery"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const RunRecoveryGrantKind = "drain.run-recovery-granted"

func init() {
	if err := event.Register(RunRecoveryGrantKind, drainmodel.Utility); err != nil {
		panic(err)
	}
}

// RunRecoveryGrant permits one fresh attempt after a run investigation settles.
// It is not an operator authorization and does not acknowledge any verdict.
type RunRecoveryGrant struct {
	RunID           string `json:"run_id"`
	InvestigationID string `json:"investigation_id"`
}

func RecordRunRecoveryGrant(tx *store.Tx, in runrecovery.SettleInvestigationInput, at time.Time) error {
	body, err := json.Marshal(RunRecoveryGrant{RunID: in.RunID, InvestigationID: in.InvestigationID})
	if err != nil {
		return err
	}
	_, err = tx.Append(event.Event{Kind: RunRecoveryGrantKind, ObjectType: "item", ObjectID: &in.ItemID, Payload: body, At: at})
	return err
}

func ReadRunRecoveryGrants(r *store.Reader, itemIDs []string) (map[string]RunRecoveryGrant, error) {
	out := map[string]RunRecoveryGrant{}
	events, err := r.EventsForObjects(0, itemIDs, RunRecoveryGrantKind)
	if err != nil {
		return nil, err
	}
	for _, e := range events {
		var grant RunRecoveryGrant
		if err := json.Unmarshal(e.Payload, &grant); err != nil {
			return nil, err
		}
		if e.ObjectID != nil {
			out[*e.ObjectID] = grant
		}
	}
	return out, nil
}
