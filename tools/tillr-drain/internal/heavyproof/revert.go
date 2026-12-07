package heavyproof

import (
	"context"
	"fmt"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/graphwire"
	"github.com/mschulkind-oss/tillr/graphstore"
)

// Precondition codes recorded on a refused revert KindLandAttempt ending (D-GP21).
const (
	RefusalRemedyLanding    = "remedy-landing"
	RefusalLandedDependent  = "landed-dependent"
	RefusalFastGateFailed   = "fast-gate-failed"
	RefusalCheckKStillFails = "check-k-still-fails"
)

// RevertExecutor provides the model-free git, gate, and check callbacks for a
// queue-graph revert KindLandAttempt node.
type RevertExecutor struct {
	IsRemedyLanding  func(ctx context.Context, landingID, itemID string) (bool, error)
	LandedDependents func(ctx context.Context, itemID string) ([]string, error)
	ApplyInverse     func(ctx context.Context, baseTipSHA, attributedCommitSHA string) (revertSHA string, conflictPaths []string, err error)
	RunFastGate      func(ctx context.Context, revertSHA string) (passed bool, detail string, err error)
	RunCheckK        func(ctx context.Context, revertSHA, checkID string) (passed bool, detail string, err error)
	LandRevert       func(ctx context.Context, baseTipSHA, revertSHA string) (landedSHA string, conflictPaths []string, err error)
}

// RevertResult summarizes one RunRevert execution.
type RevertResult struct {
	NodeID           graphstore.NodeID
	Cause            string // "landed" | "conflict" | "refused" | ""
	RevertCommitSHA  string
	PreconditionCode string
	ConflictPaths    []string
	ResumedProducer  bool
	MechanicItemID   string
	MechanicFiled    bool
}

// RevertNodeID returns the deterministic queue-node ID for one revert attempt.
func RevertNodeID(checkID, landingID string) graphstore.NodeID {
	return graphstore.NodeID(fmt.Sprintf("revert-%s-%s", checkID, landingID))
}

// RunRevert handles an active trunk-red fact for checkID:
//   - When attribution is "attributed", it adds, claims, and executes a model-free
//     queue-graph KindLandAttempt (target = "revert") enforcing all five Section 8.2
//     safety preconditions.
//   - On "landed", it records the reverted-landing fact so policy rule row 22
//     resumes L's producing session with K's output and includes K in its next gate.
//   - On "conflict" or "refused", it files a deduplicated remedy-ranked mechanic item
//     starting from tipSHA and links it on trunk-red.
//   - When attribution is "wrong-judge", it files a deduplicated remedy-ranked mechanic
//     item starting from tipSHA and links it on trunk-red.
func RunRevert(ctx context.Context, w graphwire.Writer, checkID, tipSHA string, exec RevertExecutor) (RevertResult, error) {
	red, ok, err := readTrunkRedFact(ctx, w, checkID)
	if err != nil || !ok || red.Status != graphstore.TrunkRedStatusRed {
		return RevertResult{}, err
	}
	switch red.Attribution {
	case graphstore.AttributionWrongJudge:
		mechID, filed, err := FileMechanicForRed(ctx, w, red, tipSHA, "unattributed: wrong-judge")
		if err != nil {
			return RevertResult{}, err
		}
		return RevertResult{MechanicItemID: mechID, MechanicFiled: filed}, nil
	case graphstore.AttributionAttributed:
	default:
		return RevertResult{}, nil
	}

	nodeID := RevertNodeID(checkID, red.AttributedLandingID)
	q, err := w.ReadQueue(ctx)
	if err != nil {
		return RevertResult{}, err
	}
	node, exists := findQueueNode(q.Nodes, nodeID)
	if exists && node.CurrentState() == graphstore.StateDone && node.Ending != nil {
		return existingRevertResult(ctx, w, red, tipSHA, node)
	}
	if !exists {
		var premises []graphstore.Premise
		if red.ProofNodeID != "" {
			premises = append(premises, graphstore.Premise{
				Node:   red.ProofNodeID,
				Output: fmt.Sprintf("trunk-red-seq:%d", red.OpenedSeq),
			})
		}
		node = graphstore.QueueNode{
			ID:       nodeID,
			Kind:     graphstore.KindLandAttempt,
			Command:  "land",
			Rule:     "revert-attributed-landing",
			Facts:    []string{graphstore.FactTrunkRed},
			Premises: premises,
			Revert: &graphstore.RevertSpec{
				Target:              "revert",
				CheckID:             checkID,
				AttributedLandingID: red.AttributedLandingID,
				AttributedItemID:    red.AttributedItemID,
				AttributedCommitSHA: red.AttributedCommitSHA,
				BaseTipSHA:          tipSHA,
			},
		}
		if _, err := w.TransformQueue(ctx, graphstore.TransformQueueRequest{
			RequestID: "add:" + string(nodeID),
			Base:      q.Revision,
			Rule:      "revert-attributed-landing",
			Facts:     []string{graphstore.FactTrunkRed},
			Add:       []graphstore.QueueNode{node},
		}); err != nil {
			return RevertResult{}, err
		}
		red.RemedyKind = graphstore.RemedyRevert
		red.RemedyNodeID = nodeID
		if _, err := w.RecordTrunkRed(ctx, fmt.Sprintf("trunk-red:remedy-revert:%s:%s", checkID, nodeID), red); err != nil {
			return RevertResult{}, err
		}
		q, err = w.ReadQueue(ctx)
		if err != nil {
			return RevertResult{}, err
		}
		node, _ = findQueueNode(q.Nodes, nodeID)
	}

	if node.CurrentState() == graphstore.StateFog {
		if _, err := w.ClaimQueueNode(ctx, graphstore.ClaimQueueNodeRequest{
			RequestID: "claim:" + string(nodeID),
			NodeID:    nodeID,
			Base:      q.Revision,
			By:        "drain",
			Lane:      "revert",
		}); err != nil {
			return RevertResult{}, err
		}
	}

	endRefused := func(code, detail string) (RevertResult, error) {
		evidence := code
		if strings.TrimSpace(detail) != "" {
			evidence = code + ": " + strings.TrimSpace(detail)
		}
		if _, err := w.EndQueueNode(ctx, graphstore.EndQueueNodeRequest{
			RequestID: "end:" + string(nodeID),
			NodeID:    nodeID,
			Ending:    graphstore.Ending{Cause: "refused", Evidence: evidence},
		}); err != nil {
			return RevertResult{}, err
		}
		mechID, filed, err := FileMechanicForRed(ctx, w, red, tipSHA, evidence)
		if err != nil {
			return RevertResult{}, err
		}
		return RevertResult{
			NodeID:           nodeID,
			Cause:            "refused",
			PreconditionCode: code,
			MechanicItemID:   mechID,
			MechanicFiled:    filed,
		}, nil
	}

	endConflict := func(paths []string) (RevertResult, error) {
		evidence := strings.Join(paths, ", ")
		if _, err := w.EndQueueNode(ctx, graphstore.EndQueueNodeRequest{
			RequestID: "end:" + string(nodeID),
			NodeID:    nodeID,
			Ending:    graphstore.Ending{Cause: "conflict", Evidence: evidence},
		}); err != nil {
			return RevertResult{}, err
		}
		mechID, filed, err := FileMechanicForRed(ctx, w, red, tipSHA, "revert conflict: "+evidence)
		if err != nil {
			return RevertResult{}, err
		}
		return RevertResult{
			NodeID:         nodeID,
			Cause:          "conflict",
			ConflictPaths:  append([]string(nil), paths...),
			MechanicItemID: mechID,
			MechanicFiled:  filed,
		}, nil
	}

	// Precondition 5: L is not itself a revert or mechanic landing.
	if exec.IsRemedyLanding != nil {
		isRemedy, err := exec.IsRemedyLanding(ctx, red.AttributedLandingID, red.AttributedItemID)
		if err != nil {
			return RevertResult{}, err
		}
		if isRemedy {
			return endRefused(RefusalRemedyLanding, red.AttributedLandingID+" is itself a remedy landing")
		}
	}

	// Precondition 4: no landed item declares a dependency on L's item.
	if exec.LandedDependents != nil {
		deps, err := exec.LandedDependents(ctx, red.AttributedItemID)
		if err != nil {
			return RevertResult{}, err
		}
		if len(deps) > 0 {
			return endRefused(RefusalLandedDependent, strings.Join(deps, ", "))
		}
	}

	// Precondition 1: clean apply on tip.
	revertSHA := ""
	if exec.ApplyInverse != nil {
		var conflicts []string
		revertSHA, conflicts, err = exec.ApplyInverse(ctx, tipSHA, red.AttributedCommitSHA)
		if err != nil {
			return RevertResult{}, err
		}
		if len(conflicts) > 0 {
			return endConflict(conflicts)
		}
	}

	// Precondition 2: fast gate passes on tip with the revert.
	if exec.RunFastGate != nil {
		passed, detail, err := exec.RunFastGate(ctx, revertSHA)
		if err != nil {
			return RevertResult{}, err
		}
		if !passed {
			return endRefused(RefusalFastGateFailed, detail)
		}
	}

	// Precondition 3: check K passes on tip with the revert.
	if exec.RunCheckK != nil {
		passed, detail, err := exec.RunCheckK(ctx, revertSHA, checkID)
		if err != nil {
			return RevertResult{}, err
		}
		if !passed {
			return endRefused(RefusalCheckKStillFails, detail)
		}
	}

	// Land the model-free revert.
	landedSHA := revertSHA
	if exec.LandRevert != nil {
		var conflicts []string
		landedSHA, conflicts, err = exec.LandRevert(ctx, tipSHA, revertSHA)
		if err != nil {
			return RevertResult{}, err
		}
		if len(conflicts) > 0 {
			return endConflict(conflicts)
		}
	}

	if _, err := w.EndQueueNode(ctx, graphstore.EndQueueNodeRequest{
		RequestID: "end:" + string(nodeID),
		NodeID:    nodeID,
		Ending:    graphstore.Ending{Cause: "landed", Evidence: landedSHA},
	}); err != nil {
		return RevertResult{}, err
	}

	detail := formatRevertDetail(red)
	resumed, err := w.RecordRevertedLanding(ctx, red.AttributedItemID, detail)
	if err != nil {
		return RevertResult{}, err
	}
	return RevertResult{
		NodeID:          nodeID,
		Cause:           "landed",
		RevertCommitSHA: landedSHA,
		ResumedProducer: resumed,
	}, nil
}

// FileMechanicForRed files a deduplicated remedy-ranked mechanic item for red
// starting from tipSHA (its gate run including red.CheckID) and links
// remedy_kind = "mechanic" and remedy_item_id on trunk-red.
func FileMechanicForRed(ctx context.Context, w graphwire.Writer, red graphstore.TrunkRedFact, tipSHA, reason string) (string, bool, error) {
	title := fmt.Sprintf("fix %s on trunk (%s)", red.CheckID, red.Attribution)
	var body strings.Builder
	fmt.Fprintf(&body, "Check %s is red at %s (attribution=%s).\n", red.CheckID, red.RedCommitSHA, red.Attribution)
	if tipSHA != "" {
		fmt.Fprintf(&body, "Start from trunk tip %s and include %s in the gate run.\n", tipSHA, red.CheckID)
	}
	if reason != "" {
		fmt.Fprintf(&body, "Reason: %s\n", reason)
	}
	if red.OutputExcerpt != "" {
		fmt.Fprintf(&body, "\n%s output:\n%s\n", red.CheckID, red.OutputExcerpt)
	}

	mechID, created, err := w.FileMechanicItem(ctx, red.CheckID, red.Attribution, tipSHA, title, body.String())
	if err != nil {
		return "", false, err
	}
	if red.RemedyKind != graphstore.RemedyMechanic || red.RemedyItemID != mechID {
		red.RemedyKind = graphstore.RemedyMechanic
		red.RemedyItemID = mechID
		if _, err := w.RecordTrunkRed(ctx, fmt.Sprintf("trunk-red:remedy-mechanic:%s:%s:%s", red.CheckID, red.Attribution, mechID), red); err != nil {
			return "", false, err
		}
	}
	return mechID, created, nil
}

func formatRevertDetail(red graphstore.TrunkRedFact) string {
	var b strings.Builder
	fmt.Fprintf(&b, "check:%s", red.CheckID)
	if red.AttributedCommitSHA != "" {
		fmt.Fprintf(&b, "\nlanding:%s reverted", red.AttributedCommitSHA)
	}
	if strings.TrimSpace(red.OutputExcerpt) != "" {
		fmt.Fprintf(&b, "\n%s", strings.TrimSpace(red.OutputExcerpt))
	}
	return b.String()
}

func existingRevertResult(ctx context.Context, w graphwire.Writer, red graphstore.TrunkRedFact, tipSHA string, node graphstore.QueueNode) (RevertResult, error) {
	res := RevertResult{
		NodeID: node.ID,
		Cause:  node.Ending.Cause,
	}
	switch node.Ending.Cause {
	case "landed":
		res.RevertCommitSHA = node.Ending.Evidence
		resumed, err := w.RecordRevertedLanding(ctx, red.AttributedItemID, formatRevertDetail(red))
		if err != nil {
			return RevertResult{}, err
		}
		res.ResumedProducer = resumed
	case "conflict":
		if node.Ending.Evidence != "" {
			for _, p := range strings.Split(node.Ending.Evidence, ",") {
				if trimmed := strings.TrimSpace(p); trimmed != "" {
					res.ConflictPaths = append(res.ConflictPaths, trimmed)
				}
			}
		}
		mechID, filed, err := FileMechanicForRed(ctx, w, red, tipSHA, "revert conflict: "+node.Ending.Evidence)
		if err != nil {
			return RevertResult{}, err
		}
		res.MechanicItemID, res.MechanicFiled = mechID, filed
	case "refused":
		code := node.Ending.Evidence
		if idx := strings.Index(code, ":"); idx >= 0 {
			code = strings.TrimSpace(code[:idx])
		}
		res.PreconditionCode = code
		mechID, filed, err := FileMechanicForRed(ctx, w, red, tipSHA, node.Ending.Evidence)
		if err != nil {
			return RevertResult{}, err
		}
		res.MechanicItemID, res.MechanicFiled = mechID, filed
	}
	return res, nil
}
