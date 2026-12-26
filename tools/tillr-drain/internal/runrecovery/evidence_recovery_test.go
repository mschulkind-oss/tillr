package runrecovery

import (
	"context"
	"testing"
)

// A missing verdict or artifact gets one re-run of its step before any defect is filed, and a
// defect is filed or joined only under the defect rule.
func TestEvidenceRecoveryReRunsOnceBeforeDefect(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := DefaultHandlers{}
	for _, tc := range []struct {
		name   string
		input  SettleEvidenceInput
		to     State
		action string
	}{
		{"evidence appears after re-run", SettleEvidenceInput{RerunCount: 1}, StateGenerationCleared, actionRetry},
		{"missing before any re-run, typed refusal", SettleEvidenceInput{EvidenceMissing: true, TypedRefusal: true}, StateEvidenceRerunning, string(StateEvidenceRerunning)},
		{"missing after re-run, typed refusal", SettleEvidenceInput{EvidenceMissing: true, RerunCount: 1, TypedRefusal: true}, StateFileDefectAndWait, string(StateFileDefectAndWait)},
		{"missing after re-run, no defect rule", SettleEvidenceInput{EvidenceMissing: true, RerunCount: 1}, StateEscalateWhale, string(StateEscalateWhale)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := Step(ctx, StateEvidenceRerunning, EventSettleEvidence, tc.input, h)
			if err != nil {
				t.Fatal(err)
			}
			if res.To != tc.to {
				t.Fatalf("To = %s, want %s", res.To, tc.to)
			}
			if out, ok := res.Output.(SettleEvidenceOutput); !ok || out.Action != tc.action {
				t.Fatalf("output = %+v, want action %s", res.Output, tc.action)
			}
		})
	}
}

func TestEvidenceRecoveryRequiresDrainConfirmedMissingEvidence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := DefaultHandlers{}
	confirmed, err := Step(ctx, StateMechanicTriaging, EventSettleMechanic,
		SettleMechanicInput{Verdict: "recover_evidence", EvidenceConfirmedMissing: true}, h)
	if err != nil || confirmed.To != StateEvidenceRerunning {
		t.Fatalf("confirmed recovery = %+v, %v; want %s", confirmed, err, StateEvidenceRerunning)
	}
	unconfirmed, err := Step(ctx, StateMechanicTriaging, EventSettleMechanic,
		SettleMechanicInput{Verdict: "recover_evidence"}, h)
	if err != nil || unconfirmed.To != StateEscalateWhale {
		t.Fatalf("unconfirmed recovery = %+v, %v; want %s", unconfirmed, err, StateEscalateWhale)
	}
}

// A fault seen on one item alone, with no typed tooling refusal, files no defect and goes to the whale.
func TestEvidenceFaultOnOneItemGoesToWhale(t *testing.T) {
	t.Parallel()
	res, err := Step(context.Background(), StateEvidenceRerunning, EventSettleEvidence, SettleEvidenceInput{
		EvidenceMissing: true, RerunCount: 1, ReproducedInfra: true, SignatureItems: 1,
	}, DefaultHandlers{})
	if err != nil {
		t.Fatal(err)
	}
	if res.To != StateEscalateWhale {
		t.Fatalf("To = %s, want %s: a single-item infrastructure fault must not file a defect", res.To, StateEscalateWhale)
	}
	cause, err := Step(context.Background(), StateEvidenceRerunning, EventSettleEvidence, SettleEvidenceInput{
		EvidenceMissing: true, RerunCount: 1, ReproducedInfra: true, SignatureItems: 2, ItemLocalCause: true,
	}, DefaultHandlers{})
	if err != nil || cause.To != StateEscalateWhale {
		t.Fatalf("item-local cause = %+v, %v; want %s", cause, err, StateEscalateWhale)
	}
}

// A second item with the same fault signature joins the open defect, and a second report with no
// open defect files one only once two items share the signature.
func TestEvidenceFaultSignatureJoinsOpenDefect(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := DefaultHandlers{}
	second, err := Step(ctx, StateEvidenceRerunning, EventSettleEvidence, SettleEvidenceInput{
		EvidenceMissing: true, RerunCount: 1, ReproducedInfra: true, SignatureItems: 2,
	}, h)
	if err != nil || second.To != StateFileDefectAndWait {
		t.Fatalf("second item = %+v, %v; want %s", second, err, StateFileDefectAndWait)
	}
	joined, err := Step(ctx, StateEvidenceRerunning, EventSettleEvidence, SettleEvidenceInput{
		EvidenceMissing: true, RerunCount: 1, ReproducedInfra: true, SignatureItems: 1, OpenDefect: true,
	}, h)
	if err != nil || joined.To != StateFileDefectAndWait {
		t.Fatalf("joined item = %+v, %v; want %s", joined, err, StateFileDefectAndWait)
	}
}
