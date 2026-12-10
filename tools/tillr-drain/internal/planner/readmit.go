package planner

import (
	"context"
	"encoding/json"

	"github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr/store"
)

func CurrentRunInputs(ctx context.Context, r *store.Reader, row ItemRow, pol *policy.Policy, root string, build BuildStamp) (*runhistory.RunInputs, error) {
	fields, err := runhistory.ReadStoredBlockFields(r, row.ItemID)
	if err != nil {
		return nil, err
	}
	return CurrentRunInputsFromStored(ctx, row, fields, pol, root, build)
}

func CurrentRunInputsFromStored(ctx context.Context, row ItemRow, fields runhistory.StoredBlockFields, pol *policy.Policy, root string, build BuildStamp) (*runhistory.RunInputs, error) {
	var seatLists any
	if pol != nil {
		seatLists = pol.SeatLists
	}
	buildHash, err := build.Hash()
	if err != nil {
		return nil, err
	}
	return runhistory.ComputeRunInputs(ctx, row.ItemID, row.DesignDoc, row.Seat, row.Workflow, row.Allowed, fields, pol, seatLists, root, buildHash)
}

func ReadInputDecisions(r *store.Reader) (map[string]Decision, error) {
	latest, err := runhistory.ReadLatestInputPayloads(r)
	if err != nil {
		return nil, err
	}
	out := make(map[string]Decision, len(latest))
	for id, payload := range latest {
		var d Decision
		if err := json.Unmarshal(payload, &d); err != nil {
			return nil, err
		}
		if err := HydrateDecision(r, &d); err != nil {
			return nil, err
		}
		out[id] = d
	}
	return out, nil
}
