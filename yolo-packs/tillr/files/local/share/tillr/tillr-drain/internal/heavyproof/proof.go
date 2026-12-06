package heavyproof

import (
	"context"
	"fmt"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr-drain/internal/graphwire"
	"github.com/mschulkind-oss/tillr/graphstore"
)

// CheckResult is the verdict of running one check on one commit.
type CheckResult struct {
	CheckID       string
	Passed        bool
	OutputHash    string
	OutputExcerpt string
	OutputPath    string
	Reads         []string
}

// CheckExec runs one check on one commit. Returning a non-nil error represents
// an interruption, cancellation, or stall (never a red verdict).
type CheckExec func(ctx context.Context, commitSHA, checkID string) (CheckResult, error)

// DefectFunc files a defect item when a repeated stall or flaky check is detected.
type DefectFunc func(ctx context.Context, itemID, title, body string) error

// FullProofOutcome summarizes one RunFullProof invocation.
type FullProofOutcome struct {
	NodeID        graphstore.NodeID
	Status        string // "already-proved" | "green" | "red" | "interrupted"
	RepeatedStall bool
	DefectItemID  string
	FailingChecks []graphstore.ProofCheckOutput
}

// ScheduledUnit represents a schedulable unit of work in queue priority order.
type ScheduledUnit struct {
	Kind      string // "proof" | "item"
	NodeID    graphstore.NodeID
	ItemID    string
	Unstarted bool
}

// FullProofNodeID returns the deterministic queue-node ID for a full proof of commitSHA.
func FullProofNodeID(commitSHA string) graphstore.NodeID {
	return graphstore.NodeID("proof-full-" + commitSHA)
}

// ScheduleQueueWork orders ready full-proof nodes on unproven trunk tips ahead of
// unstarted items' first nodes.
func ScheduleQueueWork(q graphstore.Queue, trunkRef, tipSHA string, items []ScheduledUnit) []ScheduledUnit {
	var out []ScheduledUnit
	if tipSHA != "" {
		if n, active := activeFullProofNode(q, trunkRef, tipSHA); active {
			out = append(out, ScheduledUnit{Kind: "proof", NodeID: n.ID})
		} else if !isTipProvenGreen(q, trunkRef, tipSHA) && !hasDoneFullProof(q, tipSHA) {
			out = append(out, ScheduledUnit{Kind: "proof", NodeID: FullProofNodeID(tipSHA)})
		}
	}
	var started, unstarted []ScheduledUnit
	for _, it := range items {
		if it.Unstarted {
			unstarted = append(unstarted, it)
		} else {
			started = append(started, it)
		}
	}
	out = append(out, started...)
	out = append(out, unstarted...)
	return out
}

// HasActiveQueueFullProof reports whether gs_queue_nodes currently holds a "full"
// KindProof node in StateFog or StateFixed for an unproven tipSHA (or any commit
// when tipSHA is empty).
func HasActiveQueueFullProof(ctx context.Context, w graphwire.Writer, trunkRef, tipSHA string) (bool, error) {
	if w.Path == "" {
		return false, nil
	}
	q, err := w.ReadQueue(ctx)
	if err != nil {
		return false, err
	}
	if tipSHA != "" && isTipProvenGreen(q, trunkRef, tipSHA) {
		return false, nil
	}
	for _, n := range q.Nodes {
		if n.Kind == graphstore.KindProof && n.Proof != nil && n.Proof.Mode == "full" {
			if tipSHA != "" && n.Proof.CommitSHA != tipSHA {
				continue
			}
			if st := n.CurrentState(); st == graphstore.StateFog || st == graphstore.StateFixed {
				return true, nil
			}
		}
	}
	return false, nil
}

// HasPendingFullProof reports whether tipSHA is unproven and has (or needs) a
// pending/resumable "full" KindProof queue node.
func HasPendingFullProof(ctx context.Context, w graphwire.Writer, trunkRef, tipSHA string) (bool, error) {
	if strings.TrimSpace(tipSHA) == "" {
		return false, nil
	}
	q, err := w.ReadQueue(ctx)
	if err != nil {
		return false, err
	}
	if isTipProvenGreen(q, trunkRef, tipSHA) {
		return false, nil
	}
	if _, active := activeFullProofNode(q, trunkRef, tipSHA); active {
		return true, nil
	}
	return !hasDoneFullProof(q, tipSHA), nil
}

func isTipProvenGreen(q graphstore.Queue, trunkRef, tipSHA string) bool {
	greens, err := graphstore.TrunkGreenFacts(q.Facts)
	if err != nil {
		return false
	}
	g, ok := greens[trunkRef]
	return ok && g.CommitSHA == tipSHA
}

func findQueueNode(nodes []graphstore.QueueNode, id graphstore.NodeID) (graphstore.QueueNode, bool) {
	for _, n := range nodes {
		if n.ID == id {
			return n, true
		}
	}
	return graphstore.QueueNode{}, false
}

func activeFullProofNode(q graphstore.Queue, trunkRef, tipSHA string) (graphstore.QueueNode, bool) {
	if isTipProvenGreen(q, trunkRef, tipSHA) {
		return graphstore.QueueNode{}, false
	}
	for _, n := range q.Nodes {
		if n.Kind == graphstore.KindProof && n.Proof != nil && n.Proof.Mode == "full" && n.Proof.CommitSHA == tipSHA {
			if st := n.CurrentState(); st == graphstore.StateFog || st == graphstore.StateFixed {
				return n, true
			}
		}
	}
	return graphstore.QueueNode{}, false
}

func hasDoneFullProof(q graphstore.Queue, tipSHA string) bool {
	for _, n := range q.Nodes {
		if n.Kind == graphstore.KindProof && n.Proof != nil && n.Proof.Mode == "full" && n.Proof.CommitSHA == tipSHA && n.CurrentState() == graphstore.StateDone {
			return true
		}
	}
	return false
}

// EnsureFullProof ensures a "full" KindProof node exists for an unproven tipSHA.
// Returns (node, true, nil) when the node is fog or fixed (ready/resumable), or
// (existing, false, nil) when tipSHA is already proved or ended.
func EnsureFullProof(ctx context.Context, w graphwire.Writer, trunkRef, tipSHA string, checks []string) (graphstore.QueueNode, bool, error) {
	if strings.TrimSpace(tipSHA) == "" {
		return graphstore.QueueNode{}, false, fmt.Errorf("heavyproof: tipSHA is empty")
	}
	q, err := w.ReadQueue(ctx)
	if err != nil {
		return graphstore.QueueNode{}, false, err
	}
	if isTipProvenGreen(q, trunkRef, tipSHA) {
		return graphstore.QueueNode{}, false, nil
	}
	for _, n := range q.Nodes {
		if n.Kind == graphstore.KindProof && n.Proof != nil && n.Proof.Mode == "full" && n.Proof.CommitSHA == tipSHA {
			if n.CurrentState() == graphstore.StateDone {
				return n, false, nil
			}
			return n, true, nil
		}
	}
	if len(checks) == 0 {
		return graphstore.QueueNode{}, false, fmt.Errorf("heavyproof: checks must be non-empty for full proof")
	}
	node := graphstore.QueueNode{
		ID:      FullProofNodeID(tipSHA),
		Kind:    graphstore.KindProof,
		Command: "proof",
		Rule:    "proof-unproven-tip",
		Facts:   []string{"trunk-check"},
		Proof: &graphstore.ProofSpec{
			Mode:      "full",
			CommitSHA: tipSHA,
			Checks:    append([]string(nil), checks...),
		},
	}
	if _, err := w.TransformQueue(ctx, graphstore.TransformQueueRequest{
		RequestID: "add-proof-full:" + tipSHA,
		Base:      q.Revision,
		Rule:      "proof-unproven-tip",
		Facts:     []string{"trunk-check"},
		Add:       []graphstore.QueueNode{node},
	}); err != nil {
		return graphstore.QueueNode{}, false, err
	}
	q2, err := w.ReadQueue(ctx)
	if err != nil {
		return graphstore.QueueNode{}, false, err
	}
	n2, _ := findQueueNode(q2.Nodes, node.ID)
	return n2, true, nil
}

// RunFullProof schedules (or resumes) a "full" KindProof queue node on tipSHA,
// skipping checks with remembered NoteProgress results, recording NoteException
// on interruption/stall (never ending "no-verdict" or marking red), filing a
// tooling defect item on a repeated identical stall, and advancing trunk-green
// on "green" or recording trunk-red on "red".
func RunFullProof(ctx context.Context, w graphwire.Writer, trunkRef, tipSHA string, checks []string, exec CheckExec, onDefect DefectFunc) (FullProofOutcome, error) {
	node, active, err := EnsureFullProof(ctx, w, trunkRef, tipSHA, checks)
	if err != nil {
		return FullProofOutcome{}, err
	}
	if !active {
		return FullProofOutcome{NodeID: node.ID, Status: "already-proved"}, nil
	}
	if node.CurrentState() == graphstore.StateFog {
		q, err := w.ReadQueue(ctx)
		if err != nil {
			return FullProofOutcome{}, err
		}
		if _, err := w.ClaimQueueNode(ctx, graphstore.ClaimQueueNodeRequest{
			RequestID: "claim:" + string(node.ID),
			NodeID:    node.ID,
			Base:      q.Revision,
			By:        "drain",
			Lane:      "proof",
		}); err != nil {
			return FullProofOutcome{}, err
		}
		q, err = w.ReadQueue(ctx)
		if err != nil {
			return FullProofOutcome{}, err
		}
		node, _ = findQueueNode(q.Nodes, node.ID)
	}

	remembered := map[string]graphstore.ProofProgressNote{}
	for _, note := range node.Notes {
		if note.Kind == graphstore.NoteProgress && note.Progress != nil {
			remembered[note.Progress.CheckID] = *note.Progress
		}
	}

	readsByCheck := map[string][]string{}
	for i, checkID := range node.Proof.Checks {
		if _, ok := remembered[checkID]; ok {
			continue
		}
		res, runErr := exec(ctx, tipSHA, checkID)
		if runErr != nil {
			obs := strings.TrimSpace(runErr.Error())
			if obs == "" {
				obs = "interrupted"
			}
			repeated := hasExceptionObservation(node.Notes, obs)
			remaining := append([]string(nil), node.Proof.Checks[i:]...)
			_, noteErr := w.NoteQueueNode(ctx, graphstore.NoteQueueNodeRequest{
				RequestID: fmt.Sprintf("exc:%s:%d", node.ID, len(node.Notes)),
				NodeID:    node.ID,
				Note: graphstore.NoteRecord{
					Kind: graphstore.NoteException,
					Exception: &graphstore.ExceptionNote{
						Observation:       obs,
						InterruptedChecks: remaining,
					},
				},
			})
			if noteErr != nil {
				return FullProofOutcome{NodeID: node.ID, Status: "interrupted"}, fmt.Errorf("%w (also failed to record exception: %v)", runErr, noteErr)
			}
			out := FullProofOutcome{NodeID: node.ID, Status: "interrupted", RepeatedStall: repeated}
			if repeated {
				defectID := "defect-proof-stall-" + boundary.ShortSHA(tipSHA)
				title := fmt.Sprintf("fix repeated proof stall on %s", boundary.ShortSHA(tipSHA))
				body := fmt.Sprintf("Proof node %s repeated identical stall observation: %s", node.ID, obs)
				if err := fileDefect(ctx, w, onDefect, defectID, title, body); err != nil {
					return out, fmt.Errorf("%w (also failed to file defect: %v)", runErr, err)
				}
				out.DefectItemID = defectID
			}
			return out, runErr
		}
		status := "pass"
		if !res.Passed {
			status = "fail"
		}
		prog := graphstore.ProofProgressNote{
			CheckID:    checkID,
			Status:     status,
			OutputHash: res.OutputHash,
			OutputRef:  res.OutputPath,
			Excerpt:    res.OutputExcerpt,
		}
		if _, err := w.NoteQueueNode(ctx, graphstore.NoteQueueNodeRequest{
			RequestID: fmt.Sprintf("prog:%s:%s", node.ID, checkID),
			NodeID:    node.ID,
			Note: graphstore.NoteRecord{
				Kind:     graphstore.NoteProgress,
				Progress: &prog,
			},
		}); err != nil {
			return FullProofOutcome{}, err
		}
		remembered[checkID] = prog
		if len(res.Reads) > 0 {
			readsByCheck[checkID] = append([]string(nil), res.Reads...)
		}
	}

	var passedIDs []string
	outputHashes := map[string]string{}
	var failing []graphstore.ProofCheckOutput
	for _, checkID := range node.Proof.Checks {
		prog := remembered[checkID]
		if prog.OutputHash != "" {
			outputHashes[checkID] = prog.OutputHash
		}
		if prog.Status == "pass" {
			passedIDs = append(passedIDs, checkID)
			continue
		}
		failing = append(failing, graphstore.ProofCheckOutput{
			CheckID:       checkID,
			OutputHash:    prog.OutputHash,
			OutputExcerpt: prog.Excerpt,
			OutputPath:    prog.OutputRef,
			Reads:         readsByCheck[checkID],
		})
	}

	if len(failing) == 0 {
		endRes, err := w.EndQueueNode(ctx, graphstore.EndQueueNodeRequest{
			RequestID: "end:" + string(node.ID),
			NodeID:    node.ID,
			Ending: graphstore.Ending{
				Cause: "green",
				Proof: &graphstore.ProofEnding{
					CommitSHA:    tipSHA,
					ChecksPassed: passedIDs,
					OutputHashes: outputHashes,
				},
			},
		})
		if err != nil {
			return FullProofOutcome{}, err
		}
		if _, err := w.RecordTrunkGreen(ctx, "trunk-green:"+trunkRef+":"+tipSHA, trunkRef, graphstore.TrunkGreenFact{
			CommitSHA:   tipSHA,
			ProofNodeID: node.ID,
			ProvedSeq:   endRes.Revision,
		}); err != nil {
			return FullProofOutcome{}, err
		}
		return FullProofOutcome{NodeID: node.ID, Status: "green"}, nil
	}

	endRes, err := w.EndQueueNode(ctx, graphstore.EndQueueNodeRequest{
		RequestID: "end:" + string(node.ID),
		NodeID:    node.ID,
		Ending: graphstore.Ending{
			Cause: "red",
			Proof: &graphstore.ProofEnding{
				CommitSHA:     tipSHA,
				FailingChecks: failing,
				PassingChecks: passedIDs,
			},
		},
	})
	if err != nil {
		return FullProofOutcome{}, err
	}
	for _, fc := range failing {
		if _, err := w.RecordTrunkRed(ctx, "trunk-red:"+fc.CheckID+":"+tipSHA, graphstore.TrunkRedFact{
			CheckID:       fc.CheckID,
			Status:        graphstore.TrunkRedStatusRed,
			RedCommitSHA:  tipSHA,
			ProofNodeID:   node.ID,
			OutputHash:    fc.OutputHash,
			OutputExcerpt: fc.OutputExcerpt,
			Reads:         fc.Reads,
			Attribution:   graphstore.AttributionPending,
			RemedyKind:    graphstore.RemedyNone,
			OpenedSeq:     endRes.Revision,
		}); err != nil {
			return FullProofOutcome{}, err
		}
	}
	return FullProofOutcome{NodeID: node.ID, Status: "red", FailingChecks: failing}, nil
}

func hasExceptionObservation(notes []graphstore.NoteRecord, obs string) bool {
	for _, n := range notes {
		if n.Kind == graphstore.NoteException && n.Exception != nil && strings.TrimSpace(n.Exception.Observation) == obs {
			return true
		}
	}
	return false
}

func fileDefect(ctx context.Context, w graphwire.Writer, onDefect DefectFunc, itemID, title, body string) error {
	if onDefect != nil {
		return onDefect(ctx, itemID, title, body)
	}
	_, err := w.CreateDefectItem(ctx, itemID, graphstore.Definition{
		Title: title,
		Body:  body,
	})
	return err
}
