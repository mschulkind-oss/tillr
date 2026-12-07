package heavyproof

import (
	"context"
	"fmt"

	"github.com/mschulkind-oss/tillr-drain/internal/graphwire"
	"github.com/mschulkind-oss/tillr/graphstore"
)

// BisectCommit is one landing commit in (greenSHA, redSHA] considered by bisection.
type BisectCommit struct {
	CommitSHA string
	LandingID string
	ItemID    string
	SkipReads bool
}

// BisectOutcome summarizes one RunBisectProof invocation.
type BisectOutcome struct {
	Attribution         string // "pending" | "attributed" | "wrong-judge"
	Disabled            bool
	DefectItemID        string
	GreenProofNodeID    graphstore.NodeID
	AttributedLandingID string
	AttributedItemID    string
	AttributedCommitSHA string
	ProbedNodeIDs       []graphstore.NodeID
}

// BisectProofNodeID returns the deterministic queue-node ID for one bisect step.
func BisectProofNodeID(parentProofID graphstore.NodeID, checkID, commitSHA string) graphstore.NodeID {
	return graphstore.NodeID(fmt.Sprintf("proof-bisect-%s-%s-%s", parentProofID, checkID, commitSHA))
}

// RunBisectProof schedules and executes "bisect" KindProof queue nodes between
// greenSHA and redSHA for checkID, updating trunk-red to "attributed" or
// "wrong-judge", or recording trunk-check-disabled and filing one defect item
// when K is contradicted flaky.
func RunBisectProof(ctx context.Context, w graphwire.Writer, checkID, greenSHA, redSHA string, parentProofID graphstore.NodeID, commits []BisectCommit, exec CheckExec, onDefect DefectFunc) (BisectOutcome, error) {
	if checkID == "" || redSHA == "" {
		return BisectOutcome{}, fmt.Errorf("heavyproof: checkID and redSHA are required for bisection")
	}
	var probed []graphstore.NodeID
	probe := func(commitSHA, landingID string) (bool, graphstore.NodeID, error) {
		passed, nid, err := runSingleBisectNode(ctx, w, checkID, greenSHA, redSHA, parentProofID, commitSHA, landingID, exec)
		if nid != "" {
			probed = append(probed, nid)
		}
		return passed, nid, err
	}

	existingRed, hasRed, err := readTrunkRedFact(ctx, w, checkID)
	if err != nil {
		return BisectOutcome{}, err
	}
	baseRed := graphstore.TrunkRedFact{
		CheckID:      checkID,
		Status:       graphstore.TrunkRedStatusRed,
		RedCommitSHA: redSHA,
		ProofNodeID:  parentProofID,
		RemedyKind:   graphstore.RemedyNone,
	}
	if hasRed {
		baseRed = existingRed
	}

	var candidates []BisectCommit
	for _, c := range commits {
		if !c.SkipReads {
			candidates = append(candidates, c)
		}
	}

	if greenSHA != "" {
		passed, _, err := probe(greenSHA, "")
		if err != nil {
			return BisectOutcome{Attribution: graphstore.AttributionPending, ProbedNodeIDs: probed}, err
		}
		if !passed {
			baseRed.Status = graphstore.TrunkRedStatusRed
			baseRed.Attribution = graphstore.AttributionWrongJudge
			baseRed.AttributedLandingID = ""
			baseRed.AttributedItemID = ""
			baseRed.AttributedCommitSHA = ""
			if _, err := w.RecordTrunkRed(ctx, fmt.Sprintf("trunk-red:wrong-judge:%s:%s", checkID, redSHA), baseRed); err != nil {
				return BisectOutcome{}, err
			}
			return BisectOutcome{Attribution: graphstore.AttributionWrongJudge, ProbedNodeIDs: probed}, nil
		}
	}

	if len(candidates) == 0 {
		passed, nid, err := probe(redSHA, "")
		if err != nil {
			return BisectOutcome{Attribution: graphstore.AttributionPending, ProbedNodeIDs: probed}, err
		}
		if passed {
			return recordContradictedFlaky(ctx, w, checkID, redSHA, parentProofID, nid, baseRed, probed, onDefect)
		}
		baseRed.Status = graphstore.TrunkRedStatusRed
		baseRed.Attribution = graphstore.AttributionWrongJudge
		baseRed.AttributedLandingID = ""
		baseRed.AttributedItemID = ""
		baseRed.AttributedCommitSHA = ""
		if _, err := w.RecordTrunkRed(ctx, fmt.Sprintf("trunk-red:wrong-judge:%s:%s", checkID, redSHA), baseRed); err != nil {
			return BisectOutcome{}, err
		}
		return BisectOutcome{Attribution: graphstore.AttributionWrongJudge, ProbedNodeIDs: probed}, nil
	}

	last := candidates[len(candidates)-1]
	lastPassed, lastNID, err := probe(last.CommitSHA, last.LandingID)
	if err != nil {
		return BisectOutcome{Attribution: graphstore.AttributionPending, ProbedNodeIDs: probed}, err
	}
	if lastPassed {
		return recordContradictedFlaky(ctx, w, checkID, redSHA, parentProofID, lastNID, baseRed, probed, onDefect)
	}

	low, high := 0, len(candidates)-1
	for low < high {
		mid := (low + high) / 2
		midPassed, _, err := probe(candidates[mid].CommitSHA, candidates[mid].LandingID)
		if err != nil {
			return BisectOutcome{Attribution: graphstore.AttributionPending, ProbedNodeIDs: probed}, err
		}
		if midPassed {
			low = mid + 1
		} else {
			high = mid
		}
	}

	culprit := candidates[low]
	baseRed.Status = graphstore.TrunkRedStatusRed
	baseRed.Attribution = graphstore.AttributionAttributed
	baseRed.AttributedLandingID = culprit.LandingID
	baseRed.AttributedItemID = culprit.ItemID
	baseRed.AttributedCommitSHA = culprit.CommitSHA
	if _, err := w.RecordTrunkRed(ctx, fmt.Sprintf("trunk-red:attributed:%s:%s:%s", checkID, redSHA, culprit.CommitSHA), baseRed); err != nil {
		return BisectOutcome{}, err
	}
	return BisectOutcome{
		Attribution:         graphstore.AttributionAttributed,
		AttributedLandingID: culprit.LandingID,
		AttributedItemID:    culprit.ItemID,
		AttributedCommitSHA: culprit.CommitSHA,
		ProbedNodeIDs:       probed,
	}, nil
}

func recordContradictedFlaky(ctx context.Context, w graphwire.Writer, checkID, redSHA string, parentProofID, greenProofNodeID graphstore.NodeID, baseRed graphstore.TrunkRedFact, probed []graphstore.NodeID, onDefect DefectFunc) (BisectOutcome, error) {
	defectID := "defect-flaky-" + checkID
	title := fmt.Sprintf("fix flaky check %s", checkID)
	body := fmt.Sprintf("Check %s failed in proof %s at %s and passed with unchanged inputs in %s (contradicted-flaky).", checkID, parentProofID, redSHA, greenProofNodeID)
	if err := fileDefect(ctx, w, onDefect, defectID, title, body); err != nil {
		return BisectOutcome{}, err
	}
	res, err := w.RecordTrunkCheckDisabled(ctx, fmt.Sprintf("trunk-check-disabled:%s:%s", checkID, redSHA), graphstore.TrunkCheckDisabledFact{
		CheckID:               checkID,
		Disabled:              true,
		ContradictedCommitSHA: redSHA,
		RedProofNodeID:        parentProofID,
		GreenProofNodeID:      greenProofNodeID,
		DefectItemID:          defectID,
		Reason:                "contradicted-flaky",
	})
	if err != nil {
		return BisectOutcome{}, err
	}
	baseRed.Status = graphstore.TrunkRedStatusCleared
	baseRed.ClearedSeq = res.Revision
	if _, err := w.RecordTrunkRed(ctx, fmt.Sprintf("trunk-red:cleared:%s:%s", checkID, redSHA), baseRed); err != nil {
		return BisectOutcome{}, err
	}
	return BisectOutcome{
		Disabled:         true,
		DefectItemID:     defectID,
		GreenProofNodeID: greenProofNodeID,
		ProbedNodeIDs:    probed,
	}, nil
}

func readTrunkRedFact(ctx context.Context, w graphwire.Writer, checkID string) (graphstore.TrunkRedFact, bool, error) {
	q, err := w.ReadQueue(ctx)
	if err != nil {
		return graphstore.TrunkRedFact{}, false, err
	}
	reds, err := graphstore.TrunkRedFacts(q.Facts)
	if err != nil {
		return graphstore.TrunkRedFact{}, false, err
	}
	for _, f := range reds {
		if f.CheckID == checkID {
			return f, true, nil
		}
	}
	return graphstore.TrunkRedFact{}, false, nil
}

func runSingleBisectNode(ctx context.Context, w graphwire.Writer, checkID, greenSHA, redSHA string, parentProofID graphstore.NodeID, commitSHA, landingID string, exec CheckExec) (bool, graphstore.NodeID, error) {
	nodeID := BisectProofNodeID(parentProofID, checkID, commitSHA)
	q, err := w.ReadQueue(ctx)
	if err != nil {
		return false, nodeID, err
	}
	node, exists := findQueueNode(q.Nodes, nodeID)
	if exists && node.CurrentState() == graphstore.StateDone && node.Ending != nil {
		return node.Ending.Cause == "green", nodeID, nil
	}
	if !exists {
		var premises []graphstore.Premise
		if parent, ok := findQueueNode(q.Nodes, parentProofID); ok && parent.CurrentState() == graphstore.StateDone && parent.Ending != nil {
			premises = append(premises, graphstore.Premise{Node: parentProofID, Output: parent.Ending.Cause})
		}
		node = graphstore.QueueNode{
			ID:       nodeID,
			Kind:     graphstore.KindProof,
			Command:  "proof",
			Rule:     "bisect-red-check",
			Facts:    []string{"trunk-check"},
			Premises: premises,
			Proof: &graphstore.ProofSpec{
				Mode:               "bisect",
				CommitSHA:          commitSHA,
				Checks:             []string{checkID},
				BisectCheck:        checkID,
				GreenSHA:           greenSHA,
				RedSHA:             redSHA,
				ParentProofID:      parentProofID,
				CandidateLandingID: landingID,
			},
		}
		if _, err := w.TransformQueue(ctx, graphstore.TransformQueueRequest{
			RequestID: "add:" + string(nodeID),
			Base:      q.Revision,
			Rule:      "bisect-red-check",
			Facts:     []string{"trunk-check"},
			Add:       []graphstore.QueueNode{node},
		}); err != nil {
			return false, nodeID, err
		}
		q, err = w.ReadQueue(ctx)
		if err != nil {
			return false, nodeID, err
		}
		node, _ = findQueueNode(q.Nodes, nodeID)
	}
	if node.CurrentState() == graphstore.StateFog {
		if _, err := w.ClaimQueueNode(ctx, graphstore.ClaimQueueNodeRequest{
			RequestID: "claim:" + string(nodeID),
			NodeID:    nodeID,
			Base:      q.Revision,
			By:        "drain",
			Lane:      "proof",
		}); err != nil {
			return false, nodeID, err
		}
		q, err = w.ReadQueue(ctx)
		if err != nil {
			return false, nodeID, err
		}
		node, _ = findQueueNode(q.Nodes, nodeID)
	}

	var prog *graphstore.ProofProgressNote
	for i := range node.Notes {
		if node.Notes[i].Kind == graphstore.NoteProgress && node.Notes[i].Progress != nil && node.Notes[i].Progress.CheckID == checkID {
			p := *node.Notes[i].Progress
			prog = &p
		}
	}
	var reads []string
	if prog == nil {
		res, runErr := exec(ctx, commitSHA, checkID)
		if runErr != nil {
			obs := runErr.Error()
			if obs == "" {
				obs = "interrupted"
			}
			_, _ = w.NoteQueueNode(ctx, graphstore.NoteQueueNodeRequest{
				RequestID: fmt.Sprintf("exc:%s:%d", nodeID, len(node.Notes)),
				NodeID:    nodeID,
				Note: graphstore.NoteRecord{
					Kind: graphstore.NoteException,
					Exception: &graphstore.ExceptionNote{
						Observation:       obs,
						InterruptedChecks: []string{checkID},
					},
				},
			})
			return false, nodeID, runErr
		}
		status := "pass"
		if !res.Passed {
			status = "fail"
		}
		p := graphstore.ProofProgressNote{
			CheckID:    checkID,
			Status:     status,
			OutputHash: res.OutputHash,
			OutputRef:  res.OutputPath,
			Excerpt:    res.OutputExcerpt,
		}
		if _, err := w.NoteQueueNode(ctx, graphstore.NoteQueueNodeRequest{
			RequestID: fmt.Sprintf("prog:%s:%s", nodeID, checkID),
			NodeID:    nodeID,
			Note: graphstore.NoteRecord{
				Kind:     graphstore.NoteProgress,
				Progress: &p,
			},
		}); err != nil {
			return false, nodeID, err
		}
		prog = &p
		reads = res.Reads
	}

	if prog.Status == "pass" {
		if _, err := w.EndQueueNode(ctx, graphstore.EndQueueNodeRequest{
			RequestID: "end:" + string(nodeID),
			NodeID:    nodeID,
			Ending: graphstore.Ending{
				Cause: "green",
				Proof: &graphstore.ProofEnding{
					CommitSHA:    commitSHA,
					ChecksPassed: []string{checkID},
				},
			},
		}); err != nil {
			return false, nodeID, err
		}
		return true, nodeID, nil
	}

	if _, err := w.EndQueueNode(ctx, graphstore.EndQueueNodeRequest{
		RequestID: "end:" + string(nodeID),
		NodeID:    nodeID,
		Ending: graphstore.Ending{
			Cause: "red",
			Proof: &graphstore.ProofEnding{
				CommitSHA: commitSHA,
				FailingChecks: []graphstore.ProofCheckOutput{{
					CheckID:       checkID,
					OutputHash:    prog.OutputHash,
					OutputExcerpt: prog.Excerpt,
					OutputPath:    prog.OutputRef,
					Reads:         reads,
				}},
			},
		},
	}); err != nil {
		return false, nodeID, err
	}
	return false, nodeID, nil
}
