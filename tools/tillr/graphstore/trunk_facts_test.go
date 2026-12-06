package graphstore

import "testing"

func TestTrunkFactsRoundTripAndValidation(t *testing.T) {
	greenReq, err := NewTrunkGreenFactRequest("req-1", "main", TrunkGreenFact{
		CommitSHA:   "abc123",
		ProofNodeID: "proof-1",
		ProvedSeq:   10,
	})
	if err != nil {
		t.Fatalf("NewTrunkGreenFactRequest: %v", err)
	}
	if ref := ValidateTrunkFact(greenReq.Kind, greenReq.Subject, greenReq.Value); ref != nil {
		t.Fatalf("ValidateTrunkFact(green): %v", ref)
	}

	redReq, err := NewTrunkRedFactRequest("req-2", TrunkRedFact{
		CheckID:             "go-test-unit",
		Status:              TrunkRedStatusRed,
		RedCommitSHA:        "def456",
		ProofNodeID:         "proof-2",
		OutputHash:          "sha256:bad",
		OutputExcerpt:       "FAIL TestFoo",
		Reads:               []string{"tools/tillr/"},
		Attribution:         AttributionAttributed,
		AttributedLandingID: "land-7",
		AttributedItemID:    "item-7",
		AttributedCommitSHA: "def456",
		RemedyKind:          RemedyRevert,
		RemedyNodeID:        "rev-1",
		OpenedSeq:           20,
	})
	if err != nil {
		t.Fatalf("NewTrunkRedFactRequest: %v", err)
	}
	if ref := ValidateTrunkFact(redReq.Kind, redReq.Subject, redReq.Value); ref != nil {
		t.Fatalf("ValidateTrunkFact(red): %v", ref)
	}

	disReq, err := NewTrunkCheckDisabledFactRequest("req-3", TrunkCheckDisabledFact{
		CheckID:               "go-test-flaky",
		Disabled:              true,
		ContradictedCommitSHA: "def456",
		RedProofNodeID:        "proof-2",
		GreenProofNodeID:      "proof-3",
		DefectItemID:          "defect-1",
		Reason:                "contradicted-flaky",
	})
	if err != nil {
		t.Fatalf("NewTrunkCheckDisabledFactRequest: %v", err)
	}
	if ref := ValidateTrunkFact(disReq.Kind, disReq.Subject, disReq.Value); ref != nil {
		t.Fatalf("ValidateTrunkFact(disabled): %v", ref)
	}

	relReq, err := NewOwnerReleaseFactRequest("req-4", OwnerReleaseFact{
		ItemID:    "item-9",
		CheckID:   "go-test-unit",
		Reason:    "disjoint docs fix",
		CommitSHA: "def456",
	})
	if err != nil {
		t.Fatalf("NewOwnerReleaseFactRequest: %v", err)
	}
	if ref := ValidateTrunkFact(relReq.Kind, relReq.Subject, relReq.Value); ref != nil {
		t.Fatalf("ValidateTrunkFact(release): %v", ref)
	}

	facts := []Fact{
		{Kind: greenReq.Kind, Subject: greenReq.Subject, Value: greenReq.Value, Seq: 1},
		{Kind: redReq.Kind, Subject: redReq.Subject, Value: redReq.Value, Seq: 2},
		{Kind: disReq.Kind, Subject: disReq.Subject, Value: disReq.Value, Seq: 3},
		{Kind: relReq.Kind, Subject: relReq.Subject, Value: relReq.Value, Seq: 4},
	}
	greens, err := TrunkGreenFacts(facts)
	if err != nil || greens["main"].CommitSHA != "abc123" || greens["main"].ProofNodeID != "proof-1" {
		t.Fatalf("TrunkGreenFacts = %+v, %v", greens, err)
	}
	reds, err := TrunkRedFacts(facts)
	if err != nil || len(reds) != 1 || reds[0].Attribution != AttributionAttributed || reds[0].RemedyKind != RemedyRevert {
		t.Fatalf("TrunkRedFacts = %+v, %v", reds, err)
	}
	disabled, err := TrunkCheckDisabledFacts(facts)
	if err != nil || !disabled["go-test-flaky"].Disabled || disabled["go-test-flaky"].DefectItemID != "defect-1" {
		t.Fatalf("TrunkCheckDisabledFacts = %+v, %v", disabled, err)
	}
	releases, err := OwnerReleaseFacts(facts)
	if err != nil || len(releases) != 1 || releases[0].ItemID != "item-9" || releases[0].Reason != "disjoint docs fix" {
		t.Fatalf("OwnerReleaseFacts = %+v, %v", releases, err)
	}

	// Malformed trunk facts are refused.
	if ref := ValidateTrunkFact(FactTrunkGreen, "main", `{bad`); ref == nil || ref.Reason != ReasonMalformed {
		t.Fatalf("bad json = %v, want malformed", ref)
	}
	if ref := ValidateTrunkFact(FactTrunkRed, "k", `{"check_id":"k","red_commit_sha":"a","status":"bogus","attribution":"pending","remedy_kind":"none"}`); ref == nil || ref.Reason != ReasonMalformed {
		t.Fatalf("bad status = %v, want malformed", ref)
	}
	if ref := ValidateTrunkFact(FactOwnerRelease, "i:k", `{"item_id":"i","check_id":"k"}`); ref == nil || ref.Reason != ReasonMalformed {
		t.Fatalf("missing reason = %v, want malformed", ref)
	}
}
