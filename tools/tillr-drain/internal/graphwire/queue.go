package graphwire

import (
	"context"
	"errors"

	"github.com/mschulkind-oss/tillr/graphstore"
)

// ReadQueue reads the queue graph, inter-item edges, rank, lanes in use, and facts.
func (w Writer) ReadQueue(ctx context.Context) (graphstore.Queue, error) {
	gs, err := w.open(ctx)
	if err != nil {
		return graphstore.Queue{}, err
	}
	defer gs.Close()
	return gs.ReadQueue(ctx)
}

// TransformQueue adds, replaces, or removes queue-graph nodes and edges in fog.
func (w Writer) TransformQueue(ctx context.Context, req graphstore.TransformQueueRequest) (graphstore.Result, error) {
	gs, err := w.open(ctx)
	if err != nil {
		return graphstore.Result{}, err
	}
	defer gs.Close()
	res, err := gs.TransformQueue(ctx, req)
	if err != nil {
		return res, err
	}
	if res.Refusal != nil {
		return res, res.Refusal
	}
	return res, nil
}

// ClaimQueueNode fixes a queue-graph node at the queue revision read.
func (w Writer) ClaimQueueNode(ctx context.Context, req graphstore.ClaimQueueNodeRequest) (graphstore.Result, error) {
	gs, err := w.open(ctx)
	if err != nil {
		return graphstore.Result{}, err
	}
	defer gs.Close()
	res, err := gs.ClaimQueueNode(ctx, req)
	if err != nil {
		return res, err
	}
	if res.Refusal != nil {
		return res, res.Refusal
	}
	return res, nil
}

// NoteQueueNode records bookkeeping against a running queue-graph node.
func (w Writer) NoteQueueNode(ctx context.Context, req graphstore.NoteQueueNodeRequest) (graphstore.Result, error) {
	gs, err := w.open(ctx)
	if err != nil {
		return graphstore.Result{}, err
	}
	defer gs.Close()
	res, err := gs.NoteQueueNode(ctx, req)
	if err != nil {
		return res, err
	}
	if res.Refusal != nil {
		return res, res.Refusal
	}
	return res, nil
}

// EndQueueNode makes a running queue-graph node done with its ending.
func (w Writer) EndQueueNode(ctx context.Context, req graphstore.EndQueueNodeRequest) (graphstore.Result, error) {
	gs, err := w.open(ctx)
	if err != nil {
		return graphstore.Result{}, err
	}
	defer gs.Close()
	res, err := gs.EndQueueNode(ctx, req)
	if err != nil {
		return res, err
	}
	if res.Refusal != nil {
		return res, res.Refusal
	}
	return res, nil
}

// RecordTrunkGreen writes a FactTrunkGreen record for trunkRef.
func (w Writer) RecordTrunkGreen(ctx context.Context, requestID, trunkRef string, f graphstore.TrunkGreenFact) (graphstore.Result, error) {
	req, err := graphstore.NewTrunkGreenFactRequest(requestID, trunkRef, f)
	if err != nil {
		return graphstore.Result{}, err
	}
	return w.recordFact(ctx, req)
}

// RecordTrunkRed writes a FactTrunkRed record for f.CheckID.
func (w Writer) RecordTrunkRed(ctx context.Context, requestID string, f graphstore.TrunkRedFact) (graphstore.Result, error) {
	req, err := graphstore.NewTrunkRedFactRequest(requestID, f)
	if err != nil {
		return graphstore.Result{}, err
	}
	return w.recordFact(ctx, req)
}

// RecordTrunkCheckDisabled writes a FactTrunkCheckDisabled record for f.CheckID.
func (w Writer) RecordTrunkCheckDisabled(ctx context.Context, requestID string, f graphstore.TrunkCheckDisabledFact) (graphstore.Result, error) {
	req, err := graphstore.NewTrunkCheckDisabledFactRequest(requestID, f)
	if err != nil {
		return graphstore.Result{}, err
	}
	return w.recordFact(ctx, req)
}

func (w Writer) recordFact(ctx context.Context, req graphstore.RecordFactRequest) (graphstore.Result, error) {
	gs, err := w.open(ctx)
	if err != nil {
		return graphstore.Result{}, err
	}
	defer gs.Close()
	res, err := gs.RecordFact(ctx, req)
	if err != nil {
		return res, err
	}
	if res.Refusal != nil {
		return res, res.Refusal
	}
	return res, nil
}

// CreateDefectItem idempotently creates a defect item in graphstore if it does not yet exist.
// Returns true if the item was newly created, false if it already existed.
func (w Writer) CreateDefectItem(ctx context.Context, itemID string, def graphstore.Definition) (bool, error) {
	gs, err := w.open(ctx)
	if err != nil {
		return false, err
	}
	defer gs.Close()
	if _, err := gs.ReadItem(ctx, itemID, 0); err == nil {
		return false, nil
	} else if !errors.Is(err, graphstore.ErrNoSuchItem) {
		return false, err
	}
	res, err := gs.CreateItem(ctx, graphstore.CreateItemRequest{
		RequestID:  "create:" + itemID,
		ItemID:     itemID,
		Definition: def,
	})
	if err != nil {
		return false, err
	}
	if res.Refusal != nil {
		if res.Refusal.Reason == graphstore.ReasonItemExists {
			return false, nil
		}
		return false, res.Refusal
	}
	return true, nil
}
