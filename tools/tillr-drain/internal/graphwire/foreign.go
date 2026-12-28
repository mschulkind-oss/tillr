package graphwire

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/mschulkind-oss/tillr-drain/internal/graphpolicy"
	"github.com/mschulkind-oss/tillr/graphstore"
)

// CheckForeign runs the same transformation checks as the writer, without writing.
func CheckForeign(g graphstore.Graph, req graphstore.TransformRequest) *graphstore.Refusal {
	req.Base = g.Revision
	return graphstore.CheckTransform(g, req, Policy())
}

// ApplyForeign evaluates outside a write transaction and applies only through the
// checked store writer. A fault returns neither a partial change nor policy waits.
func ApplyForeign(ctx context.Context, storePath, itemID string, invoke func(context.Context, []byte) ([]byte, error), f graphpolicy.Facts) ([]graphpolicy.Wait, error) {
	return Writer{Path: storePath, Foreign: invoke}.Apply(ctx, itemID, f)
}

func applyForeign(ctx context.Context, gs *graphstore.SQLite, itemID string, invoke func(context.Context, []byte) ([]byte, error), f graphpolicy.Facts) ([]graphpolicy.Wait, error) {
	v, err := gs.ReadItem(ctx, itemID, 0)
	if err != nil {
		return nil, fmt.Errorf("graph-policy item %q: %w", itemID, err)
	}
	input, err := json.Marshal(graphpolicy.ForeignRequest{Graph: v.Graph, Facts: f.JSON()})
	if err != nil {
		return nil, fmt.Errorf("graph-policy item %q: %w", itemID, err)
	}
	output, err := invoke(ctx, input)
	if err != nil {
		return nil, fmt.Errorf("graph-policy item %q: invoke: %w", itemID, err)
	}
	response, err := graphpolicy.DecodeForeignResponse(output)
	if err != nil {
		return nil, fmt.Errorf("graph-policy item %q: %w", itemID, err)
	}
	req := response.Transformation.Request()
	req.RequestID = fmt.Sprintf("foreign:%s:%d", itemID, v.Revision)
	req.ItemID, req.Base = itemID, v.Revision
	if err := refusal(gs.Transform(ctx, req)); err != nil {
		return nil, fmt.Errorf("graph-policy item %q: %w", itemID, err)
	}
	return response.PolicyWaits(), nil
}
