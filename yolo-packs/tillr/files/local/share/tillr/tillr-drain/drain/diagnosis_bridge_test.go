package drain

import (
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/diagnosis"
)

func TestDiagnosisBridge(t *testing.T) {
	fpA := diagnosisFingerprint("build", []string{"2026-12-03T01:02:03Z run-a1 failed on 127.0.0.1:8080"})
	fpB := diagnosisFingerprint("build", []string{"2026-12-04T09:08:07Z run-b2 failed on 127.0.0.1:9090"})
	if fpA == "" || fpA != fpB {
		t.Fatalf("diagnosisFingerprint mismatch: %q vs %q", fpA, fpB)
	}

	ih := diagnosisInputsHash(DiagnosisInputs{
		Model:        "model-a",
		Provider:     "prov-a",
		EnvKeys:      []string{"KEY_B", "KEY_A"},
		BriefRev:     "rev-1",
		BaseTip:      "abc123",
		GateIdentity: "gate-1",
	})
	if ih == "" {
		t.Fatal("expected non-empty inputs_hash")
	}

	res := classifyFailure(DiagnosisClassifyInput{
		ItemID:     "item-1",
		Stage:      "build",
		ErrorLines: []string{"no space left on device"},
		InputsHash: ih,
	})
	if res.Tier != diagnosis.TierT1LiteralCause || res.ChargeItem {
		t.Fatalf("unexpected classifyFailure result: %+v", res)
	}
}
