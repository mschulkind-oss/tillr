package graphwire

import (
	"context"
	"errors"

	"github.com/mschulkind-oss/tillr-drain/internal/graphpolicy"
	"github.com/mschulkind-oss/tillr/graphstore"
)

// ownerChain reports that fog node n belongs to an owner question's chain, not to the
// item's own deliverable: a gate run after a cut, an early land attempt, or the take-in
// row 13 adds after an answer. The loop's ordinary gate and take-in nodes are not its.
func ownerChain(g graphstore.Graph, n graphstore.Node) bool {
	switch n.Kind {
	case graphstore.KindGateRun:
		for _, e := range g.Edges {
			if e.To == n.ID && e.Type == graphstore.EdgeAfter && g.Nodes[e.From].Kind == graphstore.KindCut {
				return true
			}
		}
		return false
	case graphstore.KindLandAttempt:
		return n.Brief == graphpolicy.EarlyLanding
	case graphstore.KindTakeIn:
		return n.Rule == "row-13"
	}
	return true
}

// readyFog is the first fog node of kind k in an owner question's chain whose every
// predecessor is done.
func readyFog(g graphstore.Graph, k graphstore.Kind) (graphstore.NodeID, bool) {
	for _, id := range g.NodeIDs() {
		if g.Nodes[id].Kind != k || g.Nodes[id].CurrentState() != graphstore.StateFog || !ownerChain(g, g.Nodes[id]) {
			continue
		}
		ready := true
		for _, e := range g.Edges {
			if e.To == id && e.Type == graphstore.EdgeAfter && g.Nodes[e.From].CurrentState() != graphstore.StateDone {
				ready = false
			}
		}
		if ready {
			return id, true
		}
	}
	return "", false
}

// Advance ends the item's ready fog node of kind k (a cut, gate run, land attempt,
// take-in or owner question the policy function owes) with ending, then applies the
// policy again so the node that follows exists. Like RecordGateRefusal it is a
// projection of the loop: an item with no graph, or no such node, is left alone and the
// loop never fails on it. Before looking, the policy is applied once so an objection
// recorded just now already has its cut.
func (w Writer) Advance(ctx context.Context, itemID string, k graphstore.Kind, x Execution, ending graphstore.Ending, f graphpolicy.Facts) error {
	if _, err := w.ReadGraph(ctx, itemID); err != nil {
		if errors.Is(err, graphstore.ErrNoSuchItem) {
			return nil
		}
		return err
	}
	if _, err := w.Apply(ctx, itemID, graphpolicy.Facts{}); err != nil {
		return err
	}
	g, err := w.ReadGraph(ctx, itemID)
	if err != nil {
		return err
	}
	id, ok := readyFog(g, k)
	if !ok {
		return nil
	}
	if x.Command == "" {
		x.Command = commandNames[k]
	}
	if err := w.Execute(ctx, itemID, id, x, ending); err != nil {
		return err
	}
	_, err = w.Apply(ctx, itemID, f)
	return err
}

// OwnerQuestionAnswered ends the item's owner question node `answered` with the committed
// answer text, then applies the policy with the trunk moved so rule row 13 adds the
// take-in and the resume of the objector that carries the answer.
func (w Writer) OwnerQuestionAnswered(ctx context.Context, itemID, run, answer string) error {
	return w.Advance(ctx, itemID, graphstore.KindOwnerQuestion,
		Execution{Run: run, Result: "answered"}, graphstore.Ending{Cause: "answered", Evidence: answer}, graphpolicy.Facts{TrunkMoved: true})
}

// TakeInDone ends the take-in that follows an answered owner question: clean, or
// conflict with the conflicting paths as evidence.
func (w Writer) TakeInDone(ctx context.Context, itemID, run string, conflictPaths string) error {
	ending := graphstore.Ending{Cause: "clean"}
	if conflictPaths != "" {
		ending = graphstore.Ending{Cause: "conflict", Evidence: conflictPaths}
	}
	return w.Advance(ctx, itemID, graphstore.KindTakeIn, Execution{Run: run, Result: ending.Cause}, ending, graphpolicy.Facts{})
}

// EarlyCut ends the item's cut node with outcome ("cut", "empty" or "conflict"); the
// policy then adds the gate run (row 23), the owner question (row 25) or the producer's
// resume (row 24).
func (w Writer) EarlyCut(ctx context.Context, itemID, run, outcome, evidence string) error {
	return w.Advance(ctx, itemID, graphstore.KindCut, Execution{Run: run, Result: outcome},
		graphstore.Ending{Cause: outcome, Evidence: evidence}, graphpolicy.Facts{})
}

// EarlyLanded ends the cut's gate run `pass` and its land attempt `landed`, which adds
// the owner question (row 25).
func (w Writer) EarlyLanded(ctx context.Context, itemID, run string) error {
	if err := w.Advance(ctx, itemID, graphstore.KindGateRun, Execution{Run: run, Result: "pass"}, graphstore.Ending{Cause: "pass"}, graphpolicy.Facts{}); err != nil {
		return err
	}
	return w.Advance(ctx, itemID, graphstore.KindLandAttempt, Execution{Run: run, Result: "landed"}, graphstore.Ending{Cause: "landed"}, graphpolicy.Facts{})
}

// EarlyConflict ends the cut's land attempt `conflict` when it is ready, else the cut
// itself, with the conflicting paths as evidence (rows 11 and 24).
func (w Writer) EarlyConflict(ctx context.Context, itemID, run, paths string) error {
	g, err := w.ReadGraph(ctx, itemID)
	if err != nil {
		if errors.Is(err, graphstore.ErrNoSuchItem) {
			return nil
		}
		return err
	}
	k := graphstore.KindCut
	if _, ok := readyFog(g, graphstore.KindLandAttempt); ok {
		k = graphstore.KindLandAttempt
	}
	return w.Advance(ctx, itemID, k, Execution{Run: run, Result: "conflict"}, graphstore.Ending{Cause: "conflict", Evidence: paths}, graphpolicy.Facts{})
}

// EarlyRefused ends the cut's gate run `refused` with the gate output, which routes back
// to the producer (row 9) to repair the cut.
func (w Writer) EarlyRefused(ctx context.Context, itemID, run, detail string) error {
	return w.Advance(ctx, itemID, graphstore.KindGateRun, Execution{Run: run, Command: "gate", Result: "refused"},
		graphstore.Ending{Cause: "refused", Evidence: detail}, graphpolicy.Facts{})
}

// EarlyReverted applies row 22 when a landed early cut is reverted for a named check,
// adding a resume of the designer session that wrote the documents.
func (w Writer) EarlyReverted(ctx context.Context, itemID, run, detail string) error {
	g, err := w.ReadGraph(ctx, itemID)
	if err != nil {
		if errors.Is(err, graphstore.ErrNoSuchItem) {
			return nil
		}
		return err
	}
	var target graphstore.NodeID
	var matchedRun graphstore.NodeID
	for _, id := range g.NodeIDs() {
		n := g.Nodes[id]
		if n.Kind != graphstore.KindLandAttempt || n.Brief != graphpolicy.EarlyLanding || n.CurrentState() != graphstore.StateDone || n.Ending == nil || n.Ending.Cause != "landed" {
			continue
		}
		if _, already := g.Nodes[graphstore.NodeID("resume-of-"+string(id))]; already {
			continue
		}
		target = id
		if run != "" && n.Claim != nil && n.Claim.By == run {
			matchedRun = id
		}
	}
	if matchedRun != "" {
		target = matchedRun
	}
	if target == "" {
		return nil
	}
	_, err = w.Apply(ctx, itemID, graphpolicy.Facts{RevertedLandings: map[graphstore.NodeID]string{target: detail}})
	return err
}

// ScheduleDesignAnswerCut applies row 27 for a design answer that ended `answered` with
// changed document_paths, adding its cut node in fog without holding row 12's resume.
func (w Writer) ScheduleDesignAnswerCut(ctx context.Context, itemID, designRunID string, paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	g, err := w.ReadGraph(ctx, itemID)
	if err != nil {
		if errors.Is(err, graphstore.ErrNoSuchItem) {
			return nil
		}
		return err
	}
	var daID graphstore.NodeID
	var matchedRun graphstore.NodeID
	for _, id := range g.NodeIDs() {
		n := g.Nodes[id]
		if n.Kind != graphstore.KindDesignAnswer || n.CurrentState() != graphstore.StateDone || n.Ending == nil || n.Ending.Cause != "answered" {
			continue
		}
		daID = id
		if designRunID != "" && n.Claim != nil && n.Claim.By == designRunID {
			matchedRun = id
		}
	}
	if matchedRun != "" {
		daID = matchedRun
	}
	if daID == "" {
		return nil
	}
	_, err = w.Apply(ctx, itemID, graphpolicy.Facts{ChangedDocumentPaths: map[graphstore.NodeID][]string{daID: paths}})
	return err
}
