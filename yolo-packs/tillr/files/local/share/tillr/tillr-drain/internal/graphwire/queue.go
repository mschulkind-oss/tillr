package graphwire

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/graphpolicy"
	"github.com/mschulkind-oss/tillr/graphstore"
)

// FactGraphDriven is the fact kind that marks an item whose nodes the fog-node dispatcher
// runs. Its subject is the item id; its value is the start node (empty for the whole graph).
const FactGraphDriven = "graph-driven"

// RecordGraphDriven records that the dispatcher runs item's nodes after startNode
// ("" for the whole graph).
func (w Writer) RecordGraphDriven(ctx context.Context, requestID, itemID string, startNode graphstore.NodeID) error {
	_, err := w.recordFact(ctx, graphstore.RecordFactRequest{
		RequestID: requestID, Kind: FactGraphDriven, Subject: itemID, Value: string(startNode),
	})
	return err
}

// GraphDriven reads the graph-driven fact of itemID: its start node and whether the item
// has the fact at all.
func (w Writer) GraphDriven(ctx context.Context, itemID string) (graphstore.NodeID, bool, error) {
	q, err := w.ReadQueue(ctx)
	if err != nil {
		return "", false, err
	}
	for _, f := range q.Facts {
		if f.Kind == FactGraphDriven && f.Subject == itemID {
			return graphstore.NodeID(f.Value), true, nil
		}
	}
	return "", false, nil
}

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

// RecordRevertedLanding applies policy rule row 22 to itemID's latest landed
// KindLandAttempt node that has not yet been resumed, adding a KindResume node
// carrying detail (check K's output) for the producing session.
func (w Writer) RecordRevertedLanding(ctx context.Context, itemID, detail string) (bool, error) {
	if strings.TrimSpace(itemID) == "" {
		return false, nil
	}
	g, err := w.ReadGraph(ctx, itemID)
	if err != nil {
		if errors.Is(err, graphstore.ErrNoSuchItem) {
			return false, nil
		}
		return false, err
	}
	var target graphstore.NodeID
	for _, id := range g.NodeIDs() {
		n := g.Nodes[id]
		if n.Kind != graphstore.KindLandAttempt || n.CurrentState() != graphstore.StateDone || n.Ending == nil || n.Ending.Cause != "landed" {
			continue
		}
		if _, already := g.Nodes[graphstore.NodeID("resume-of-"+string(id))]; already {
			continue
		}
		target = id
	}
	if target == "" {
		return false, nil
	}
	if _, err := w.Apply(ctx, itemID, graphpolicy.Facts{RevertedLandings: map[graphstore.NodeID]string{target: detail}}); err != nil {
		return false, err
	}
	return true, nil
}

// MechanicItemIDPrefix returns the deterministic item ID prefix for a (check_id, attribution) key.
func MechanicItemIDPrefix(checkID, attribution string) string {
	return fmt.Sprintf("mechanic-%s-%s", sanitizeQueueKey(checkID), sanitizeQueueKey(attribution))
}

func sanitizeQueueKey(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "unknown"
	}
	return out
}

func isQueueItemOpen(g graphstore.Graph) bool {
	if len(g.Nodes) == 0 {
		return true
	}
	hasLanded := false
	for _, n := range g.Nodes {
		if st := n.CurrentState(); st == graphstore.StateFog || st == graphstore.StateFixed {
			return true
		}
		if n.Kind == graphstore.KindLandAttempt && n.Ending != nil && n.Ending.Cause == "landed" {
			hasLanded = true
		}
	}
	return !hasLanded
}

// FileMechanicItem files a deduplicated, remedy-ranked mechanic item for (checkID, attribution)
// starting from tipSHA (its gate run including checkID). At most one open mechanic item exists
// per (checkID, attribution) key.
func (w Writer) FileMechanicItem(ctx context.Context, checkID, attribution, tipSHA, title, body string) (string, bool, error) {
	gs, err := w.open(ctx)
	if err != nil {
		return "", false, err
	}
	defer gs.Close()

	q, err := gs.ReadQueue(ctx)
	if err != nil {
		return "", false, err
	}
	reds, err := graphstore.TrunkRedFacts(q.Facts)
	if err != nil {
		return "", false, err
	}
	for _, f := range reds {
		if f.CheckID == checkID && f.Attribution == attribution && f.RemedyKind == graphstore.RemedyMechanic && f.RemedyItemID != "" {
			if v, rerr := gs.ReadItem(ctx, f.RemedyItemID, 0); rerr == nil && isQueueItemOpen(v.Graph) {
				return f.RemedyItemID, false, nil
			}
		}
	}

	prefix := MechanicItemIDPrefix(checkID, attribution)
	for _, it := range q.Items {
		if it.ItemID == prefix || strings.HasPrefix(it.ItemID, prefix+"-") {
			if v, rerr := gs.ReadItem(ctx, it.ItemID, 0); rerr == nil && isQueueItemOpen(v.Graph) {
				return it.ItemID, false, nil
			}
		}
	}

	itemID := prefix
	if _, err := gs.ReadItem(ctx, itemID, 0); err == nil {
		shortTip := tipSHA
		if len(shortTip) > 8 {
			shortTip = shortTip[:8]
		}
		if shortTip != "" {
			itemID = fmt.Sprintf("%s-%s-%d", prefix, shortTip, q.Revision)
		} else {
			itemID = fmt.Sprintf("%s-%d", prefix, q.Revision)
		}
	} else if !errors.Is(err, graphstore.ErrNoSuchItem) {
		return "", false, err
	}

	def := graphstore.Definition{
		Title: title,
		Body:  body,
	}
	res, err := gs.CreateItem(ctx, graphstore.CreateItemRequest{
		RequestID:  "create:" + itemID,
		ItemID:     itemID,
		Definition: def,
	})
	if err != nil {
		return "", false, err
	}
	if res.Refusal != nil {
		if res.Refusal.Reason == graphstore.ReasonItemExists {
			return itemID, false, nil
		}
		return "", false, res.Refusal
	}

	seedNode := graphstore.Node{
		ID:    "work",
		Kind:  graphstore.KindWork,
		Seat:  "mechanic",
		Write: true,
		Brief: fmt.Sprintf("check:%s\ntip:%s\n%s", checkID, tipSHA, body),
		Rule:  "mechanic-remedy",
	}
	if tres, err := gs.Transform(ctx, graphstore.TransformRequest{
		RequestID: "seed:" + itemID,
		ItemID:    itemID,
		Base:      res.Revision,
		Rule:      "mechanic-remedy",
		Add:       []graphstore.Node{seedNode},
	}); err != nil {
		return "", false, err
	} else if tres.Refusal != nil {
		return "", false, tres.Refusal
	}

	qAfter, err := gs.ReadQueue(ctx)
	if err != nil {
		return "", false, err
	}
	remedyRank := int64(-1)
	for _, it := range qAfter.Items {
		if it.Rank <= remedyRank {
			remedyRank = it.Rank - 1
		}
	}
	if rres, err := gs.ChangeQueue(ctx, graphstore.ChangeQueueRequest{
		RequestID: "rank:" + itemID,
		Base:      qAfter.Revision,
		Change: graphstore.QueueChange{
			SetRank: &graphstore.RankChange{ItemID: itemID, Rank: remedyRank},
		},
	}); err != nil {
		return "", false, err
	} else if rres.Refusal != nil {
		return "", false, rres.Refusal
	}
	return itemID, true, nil
}
