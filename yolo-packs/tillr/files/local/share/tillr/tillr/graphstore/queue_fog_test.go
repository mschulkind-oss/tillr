package graphstore

import "testing"

func TestQueueFogChecks(t *testing.T) {
	p := NewPolicy([]string{"build", "plan"}, []string{"gate", "land"}, []string{
		FactTrunkGreen, FactTrunkRed, FactTrunkCheckDisabled, FactOwnerRelease,
	})

	// Item-graph Transform must refuse queue-only kinds.
	itemG := NewGraph("item-1")
	for _, k := range []Kind{KindProof, KindQueuePlan} {
		if r := CheckTransform(itemG, TransformRequest{Base: 0, Add: []Node{{ID: "q", Kind: k}}}, p); r == nil || r.Reason != ReasonMalformed {
			t.Fatalf("item Transform accepted/wrongly refused queue kind %s: %v", k, r)
		}
	}

	// Queue-graph TransformQueue must refuse item-only kinds.
	qg := NewQueueGraph()
	if r := CheckTransformQueue(qg, TransformQueueRequest{Base: 0, Add: []QueueNode{{ID: "w", Kind: KindWork, Seat: "build"}}}, p); r == nil || r.Reason != ReasonMalformed {
		t.Fatalf("queue TransformQueue with KindWork = %v, want malformed", r)
	}

	// Spec validation on KindProof and revert KindLandAttempt.
	badSpecs := []struct {
		name string
		node QueueNode
	}{
		{"proof missing spec", QueueNode{ID: "p", Kind: KindProof}},
		{"proof bad mode", QueueNode{ID: "p", Kind: KindProof, Proof: &ProofSpec{Mode: "other", CommitSHA: "abc", Checks: []string{"k"}}}},
		{"proof empty commit", QueueNode{ID: "p", Kind: KindProof, Proof: &ProofSpec{Mode: "full", Checks: []string{"k"}}}},
		{"proof empty checks", QueueNode{ID: "p", Kind: KindProof, Proof: &ProofSpec{Mode: "full", CommitSHA: "abc"}}},
		{"bisect missing bisect_check", QueueNode{ID: "p", Kind: KindProof, Proof: &ProofSpec{Mode: "bisect", CommitSHA: "abc", Checks: []string{"k"}}}},
		{"bisect check not in checks", QueueNode{ID: "p", Kind: KindProof, Proof: &ProofSpec{Mode: "bisect", CommitSHA: "abc", Checks: []string{"k"}, BisectCheck: "other"}}},
		{"revert missing spec", QueueNode{ID: "r", Kind: KindLandAttempt}},
		{"revert bad target", QueueNode{ID: "r", Kind: KindLandAttempt, Revert: &RevertSpec{Target: "land", CheckID: "k", AttributedLandingID: "l1"}}},
	}
	for _, tc := range badSpecs {
		if r := CheckTransformQueue(qg, TransformQueueRequest{Base: 0, Add: []QueueNode{tc.node}}, p); r == nil || r.Reason != ReasonMalformed {
			t.Fatalf("%s: got %v, want malformed", tc.name, r)
		}
	}

	// Rule 10: undeclared seat on KindQueuePlan and undeclared command.
	if r := CheckTransformQueue(qg, TransformQueueRequest{Base: 0, Add: []QueueNode{{ID: "qp", Kind: KindQueuePlan, Seat: "unknown"}}}, p); r == nil || r.Rule != 10 || r.Reason != ReasonUndeclared {
		t.Fatalf("undeclared seat = %v, want rule 10", r)
	}
	if r := CheckTransformQueue(qg, TransformQueueRequest{Base: 0, Add: []QueueNode{{ID: "p", Kind: KindProof, Command: "rm-rf", Proof: &ProofSpec{Mode: "full", CommitSHA: "abc", Checks: []string{"k"}}}}}, p); r == nil || r.Rule != 10 || r.Reason != ReasonUndeclared {
		t.Fatalf("undeclared command = %v, want rule 10", r)
	}

	// Add valid full proof + bisect proof + queue-plan + revert land-attempt.
	fullProof := QueueNode{
		ID:      "p-full",
		Kind:    KindProof,
		Command: "gate",
		Proof:   &ProofSpec{Mode: "full", CommitSHA: "deadbeef", Checks: []string{"c1", "c2"}},
	}
	bisectProof := QueueNode{
		ID:   "p-bisect",
		Kind: KindProof,
		Proof: &ProofSpec{
			Mode: "bisect", CommitSHA: "cafebabe", Checks: []string{"c2"},
			BisectCheck: "c2", GreenSHA: "green1", RedSHA: "deadbeef", ParentProofID: "p-full", CandidateLandingID: "land-1",
		},
	}
	qPlan := QueueNode{ID: "q-plan", Kind: KindQueuePlan, Seat: "plan"}
	revertNode := QueueNode{
		ID:      "rev-1",
		Kind:    KindLandAttempt,
		Command: "land",
		Revert: &RevertSpec{
			Target: "revert", CheckID: "c2", AttributedLandingID: "land-1",
			AttributedItemID: "item-1", AttributedCommitSHA: "cafebabe", BaseTipSHA: "deadbeef",
		},
	}

	req := TransformQueueRequest{
		Base:     0,
		Rule:     "rule-proof",
		Add:      []QueueNode{fullProof, bisectProof, qPlan, revertNode},
		AddEdges: []Edge{{Type: EdgeAfter, From: "p-full", To: "p-bisect"}},
	}
	if r := CheckTransformQueue(qg, req, p); r != nil {
		t.Fatalf("valid TransformQueue refused: %v", r)
	}
	qg = ApplyTransformQueue(qg, req)
	qg.Revision++

	// Rule 5: stale revision.
	if r := CheckTransformQueue(qg, TransformQueueRequest{Base: 0, Remove: []NodeID{"q-plan"}}, p); r == nil || r.Rule != 5 || r.Reason != ReasonStale {
		t.Fatalf("stale revision = %v, want rule 5", r)
	}

	// Rule 4: cycle detection.
	if r := CheckTransformQueue(qg, TransformQueueRequest{Base: 1, AddEdges: []Edge{{Type: EdgeAfter, From: "p-bisect", To: "p-full"}}}, p); r == nil || r.Rule != 4 || r.Reason != ReasonCycle {
		t.Fatalf("cycle = %v, want rule 4", r)
	}

	// Rule 7: cannot claim p-bisect while p-full is still fog.
	if r := CheckClaimQueueNode(qg, ClaimQueueNodeRequest{NodeID: "p-bisect", Base: 1, By: "drain"}, nil); r == nil || r.Rule != 7 || r.Reason != ReasonClaim {
		t.Fatalf("claim before source done = %v, want rule 7", r)
	}

	// Claim p-full.
	if r := CheckClaimQueueNode(qg, ClaimQueueNodeRequest{NodeID: "p-full", Base: 1, By: "drain", Lane: "proof-lane"}, nil); r != nil {
		t.Fatalf("claim p-full refused: %v", r)
	}
	qg = ApplyClaimQueueNode(qg, ClaimQueueNodeRequest{NodeID: "p-full", Base: 1, By: "drain", Lane: "proof-lane"})
	qg.Revision++

	// Rule 1: cannot modify fixed proof node or remove it.
	modProof := fullProof
	modProof.Proof = &ProofSpec{Mode: "full", CommitSHA: "other", Checks: []string{"c1"}}
	if r := CheckTransformQueue(qg, TransformQueueRequest{Base: 2, Replace: []QueueNode{modProof}}, p); r == nil || r.Rule != 1 || r.Reason != ReasonFixedField {
		t.Fatalf("modify fixed proof = %v, want rule 1", r)
	}
	if r := CheckTransformQueue(qg, TransformQueueRequest{Base: 2, Remove: []NodeID{"p-full"}}, p); r == nil || r.Rule != 1 || r.Reason != ReasonFixedField {
		t.Fatalf("remove fixed proof = %v, want rule 1", r)
	}

	// Rule 2: cannot add/remove edge targeting fixed node.
	if r := CheckTransformQueue(qg, TransformQueueRequest{Base: 2, AddEdges: []Edge{{Type: EdgeAfter, From: "q-plan", To: "p-full"}}}, p); r == nil || r.Rule != 2 || r.Reason != ReasonEdgeTargetFixed {
		t.Fatalf("edge target fixed = %v, want rule 2", r)
	}

	// Rule 3: premise held check.
	qg = ApplyClaimQueueNode(qg, ClaimQueueNodeRequest{
		NodeID: "rev-1", Base: 2, By: "drain",
		Premises: []Premise{{Node: "q-plan"}},
	})
	qg.Revision++
	if r := CheckTransformQueue(qg, TransformQueueRequest{Base: 3, Remove: []NodeID{"q-plan"}}, p); r == nil || r.Rule != 3 || r.Reason != ReasonPremiseHeld {
		t.Fatalf("remove premise = %v, want rule 3", r)
	}

	// NoteQueueNode: progress and exception on fixed proof node.
	prog := NoteQueueNodeRequest{
		NodeID: "p-full",
		Note: NoteRecord{
			Kind:     NoteProgress,
			Progress: &ProofProgressNote{CheckID: "c1", Status: "pass", OutputHash: "sha256:111"},
		},
	}
	if r := CheckNoteQueueNode(qg, prog); r != nil {
		t.Fatalf("note progress refused: %v", r)
	}
	qg = ApplyNoteQueueNode(qg, prog)
	exc := NoteQueueNodeRequest{
		NodeID: "p-full",
		Note: NoteRecord{
			Kind:      NoteException,
			Exception: &ExceptionNote{Observation: "no-verdict: killed by restart", InterruptedChecks: []string{"c2"}},
		},
	}
	if r := CheckNoteQueueNode(qg, exc); r != nil {
		t.Fatalf("note exception refused: %v", r)
	}
	qg = ApplyNoteQueueNode(qg, exc)
	if len(qg.Nodes["p-full"].Notes) != 2 {
		t.Fatalf("expected 2 notes on fixed proof node, got %d", len(qg.Nodes["p-full"].Notes))
	}

	// Rule 8: EndQueueNode refuses no-verdict and invalid proof endings.
	if r := CheckEndQueueNode(qg, EndQueueNodeRequest{NodeID: "p-full", Ending: Ending{Cause: "no-verdict"}}); r == nil || r.Rule != 8 || r.Reason != ReasonEnding {
		t.Fatalf("no-verdict ending = %v, want rule 8", r)
	}
	if r := CheckEndQueueNode(qg, EndQueueNodeRequest{NodeID: "p-full", Ending: Ending{Cause: "green"}}); r == nil || r.Rule != 8 || r.Reason != ReasonEnding {
		t.Fatalf("green without ProofEnding = %v, want rule 8", r)
	}
	if r := CheckEndQueueNode(qg, EndQueueNodeRequest{
		NodeID: "p-full",
		Ending: Ending{
			Cause: "green",
			Proof: &ProofEnding{CommitSHA: "deadbeef", FailingChecks: []ProofCheckOutput{{CheckID: "c2"}}},
		},
	}); r == nil || r.Rule != 8 || r.Reason != ReasonEnding {
		t.Fatalf("green with failing checks = %v, want rule 8", r)
	}
	if r := CheckEndQueueNode(qg, EndQueueNodeRequest{
		NodeID: "p-full",
		Ending: Ending{
			Cause: "red",
			Proof: &ProofEnding{CommitSHA: "deadbeef"},
		},
	}); r == nil || r.Rule != 8 || r.Reason != ReasonEnding {
		t.Fatalf("red without failing checks = %v, want rule 8", r)
	}

	// Valid red ending on p-full.
	redEnd := EndQueueNodeRequest{
		NodeID: "p-full",
		Ending: Ending{
			Cause: "red",
			Proof: &ProofEnding{
				CommitSHA:     "deadbeef",
				PassingChecks: []string{"c1"},
				FailingChecks: []ProofCheckOutput{{CheckID: "c2", OutputHash: "sha256:222", OutputExcerpt: "boom", Reads: []string{"tools/tillr/"}}},
			},
		},
	}
	if r := CheckEndQueueNode(qg, redEnd); r != nil {
		t.Fatalf("valid red ending refused: %v", r)
	}
	qg = ApplyEndQueueNode(qg, redEnd)

	// Rule 8: second ending refused.
	if r := CheckEndQueueNode(qg, redEnd); r == nil || r.Rule != 8 || r.Reason != ReasonEnding {
		t.Fatalf("second ending = %v, want rule 8", r)
	}
}
