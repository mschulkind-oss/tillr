package diagnosis_test

import (
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/diagnosis"
)

func TestFingerprintNormalization(t *testing.T) {
	linesRunA := []string{
		"2026-12-03T04:57:55.123456Z ERROR run-item-alpha-a1-n1 failed at http://127.0.0.1:41234/rpc",
		"2026/12/03 04:57:56 opening /tmp/work/550e8400-e29b-41d4-a716-446655440000/child.log: connection refused on localhost:9090 (port 9090)",
		"at 04:57:57.999 in foo.go:42",
	}
	linesRunB := []string{
		"2026-12-04T19:12:01Z ERROR run-item-alpha-a2-n9 failed at http://127.0.0.1:59876/rpc",
		"2026/12/04 19:12:02 opening /var/tmp/lanes/123e4567-e89b-12d3-a456-426614174000/nested/out.log: connection refused on localhost:3000 (port 3000)",
		"at 19:12:03 in foo.go:42",
	}

	fpA := diagnosis.Fingerprint("build", linesRunA)
	fpB := diagnosis.Fingerprint("build", linesRunB)
	if fpA == "" {
		t.Fatal("expected non-empty fingerprint")
	}
	if fpA != fpB {
		t.Fatalf("fingerprints differ across runs differing only in time/place:\nA=%s (%v)\nB=%s (%v)",
			fpA, diagnosis.NormalizeErrorLines(linesRunA),
			fpB, diagnosis.NormalizeErrorLines(linesRunB))
	}

	// Source line numbers like foo.go:42 should be preserved, not stripped as ports.
	norm := diagnosis.NormalizeLine("at 04:57:57 in foo.go:42")
	if norm != "at <timestamp> in foo.go:42" {
		t.Fatalf("NormalizeLine = %q, want %q", norm, "at <timestamp> in foo.go:42")
	}

	// Different stage or different error produces a different fingerprint.
	if fpGate := diagnosis.Fingerprint("gate", linesRunA); fpGate == fpA {
		t.Fatalf("different stage produced identical fingerprint %s", fpA)
	}
	if fpDiffErr := diagnosis.Fingerprint("build", []string{"different error"}); fpDiffErr == fpA {
		t.Fatalf("different error produced identical fingerprint %s", fpA)
	}
}

func TestComputeInputsHash(t *testing.T) {
	base := diagnosis.Inputs{
		Model:        "claude-sonnet-4-5",
		Provider:     "anthropic",
		EnvKeys:      []string{"ANTHROPIC_API_KEY", "TILLR_GATE_BIN"},
		BriefRev:     "rev-1",
		BaseTip:      "1a056d005334ae381772e0c9108a0ce3f707baf6",
		GateIdentity: "gate-v1",
	}
	hBase := diagnosis.ComputeInputsHash(base)
	if hBase == "" {
		t.Fatal("expected non-empty inputs_hash")
	}

	// EnvKeys order and accidental "=value" suffixes must not change the hash.
	reorderedWithValues := base
	reorderedWithValues.EnvKeys = []string{"TILLR_GATE_BIN=/bin/gate", "ANTHROPIC_API_KEY=secret-value", "TILLR_GATE_BIN"}
	if h := diagnosis.ComputeInputsHash(reorderedWithValues); h != hBase {
		t.Fatalf("inputs_hash changed on env key reorder/value: got %s want %s", h, hBase)
	}

	// Changing any of the 6 fields must change the hash.
	mutations := []struct {
		name string
		fn   func(*diagnosis.Inputs)
	}{
		{"model", func(in *diagnosis.Inputs) { in.Model = "claude-opus-4-5" }},
		{"provider", func(in *diagnosis.Inputs) { in.Provider = "bedrock" }},
		{"env_keys", func(in *diagnosis.Inputs) { in.EnvKeys = append(in.EnvKeys, "AWS_REGION") }},
		{"brief_rev", func(in *diagnosis.Inputs) { in.BriefRev = "rev-2" }},
		{"base_tip", func(in *diagnosis.Inputs) { in.BaseTip = "f0cea7af2934" }},
		{"gate_identity", func(in *diagnosis.Inputs) { in.GateIdentity = "gate-v2" }},
	}
	for _, m := range mutations {
		mut := base
		mut.EnvKeys = append([]string(nil), base.EnvKeys...)
		m.fn(&mut)
		if h := diagnosis.ComputeInputsHash(mut); h == hBase {
			t.Errorf("mutating %s did not change inputs_hash", m.name)
		}
	}
}

func TestClassifyT1ThroughT4AndUnknown(t *testing.T) {
	t.Run("T1 literal cause charges item nothing", func(t *testing.T) {
		res := diagnosis.Classify(diagnosis.ClassifyInput{
			ItemID:             "item-1",
			Stage:              "build",
			ErrorLines:         []string{`exec: "git": executable file not found in $PATH`},
			InputsHash:         "ih-1",
			CandidateProduced:  true,
			GateOrJudgeRefused: true,
		})
		if res.Tier != diagnosis.TierT1LiteralCause || res.Action != diagnosis.ActionDiagnose {
			t.Fatalf("got tier=%s action=%s, want T1/diagnose", res.Tier, res.Action)
		}
		if res.ChargeItem {
			t.Fatal("T1 must charge item nothing")
		}
		if res.MatchedLiteral == nil || res.MatchedLiteral.Component != "os/exec" {
			t.Fatalf("unexpected MatchedLiteral: %+v", res.MatchedLiteral)
		}
	})

	t.Run("T2 repetition under unchanged inputs_hash", func(t *testing.T) {
		fp := diagnosis.Fingerprint("build", []string{"panic: nil pointer"})
		res := diagnosis.Classify(diagnosis.ClassifyInput{
			ItemID:     "item-1",
			Stage:      "build",
			ErrorLines: []string{"panic: nil pointer"},
			InputsHash: "ih-1",
			PriorItemFailures: []diagnosis.PriorFailure{
				{Fingerprint: fp, InputsHash: "ih-1"},
			},
		})
		if res.Tier != diagnosis.TierT2Repetition || res.Action != diagnosis.ActionDiagnose {
			t.Fatalf("got tier=%s action=%s, want T2/diagnose", res.Tier, res.Action)
		}
	})

	t.Run("changed inputs_hash alone does not trigger T2 and returns unknown first failure to worker", func(t *testing.T) {
		fp := diagnosis.Fingerprint("build", []string{"panic: nil pointer"})
		res := diagnosis.Classify(diagnosis.ClassifyInput{
			ItemID:     "item-1",
			Stage:      "build",
			ErrorLines: []string{"panic: nil pointer"},
			InputsHash: "ih-2",
			PriorItemFailures: []diagnosis.PriorFailure{
				{Fingerprint: fp, InputsHash: "ih-1"},
			},
		})
		if res.Tier != diagnosis.TierUnknown || res.Action != diagnosis.ActionReturnToWorker {
			t.Fatalf("got tier=%s action=%s, want unknown/return-to-worker", res.Tier, res.Action)
		}
	})

	t.Run("T3 fleet recurrence at 3 distinct items suspends inputs_hash", func(t *testing.T) {
		resBelow := diagnosis.Classify(diagnosis.ClassifyInput{
			ItemID:       "item-2",
			Stage:        "build",
			ErrorLines:   []string{"backend timeout"},
			InputsHash:   "ih-1",
			FleetItemIDs: []string{"item-1", "item-2"},
		})
		if resBelow.Tier != diagnosis.TierUnknown {
			t.Fatalf("2 distinct items should not trip T3, got %s", resBelow.Tier)
		}

		resTrip := diagnosis.Classify(diagnosis.ClassifyInput{
			ItemID:       "item-3",
			Stage:        "build",
			ErrorLines:   []string{"backend timeout"},
			InputsHash:   "ih-1",
			FleetItemIDs: []string{"item-1", "item-2"},
		})
		if resTrip.Tier != diagnosis.TierT3FleetRecurrence || resTrip.Action != diagnosis.ActionFleetDiagnose {
			t.Fatalf("got tier=%s action=%s, want T3/fleet-diagnose", resTrip.Tier, resTrip.Action)
		}
		if !resTrip.SuspendInputsHash || resTrip.FleetItemCount != 3 {
			t.Fatalf("expected SuspendInputsHash=true and FleetItemCount=3, got %+v", resTrip)
		}
	})

	t.Run("T4 judged verdict passthrough", func(t *testing.T) {
		res := diagnosis.Classify(diagnosis.ClassifyInput{
			ItemID:             "item-1",
			Stage:              "gate",
			ErrorLines:         []string{"TestFoo failed"},
			InputsHash:         "ih-1",
			CandidateProduced:  true,
			GateOrJudgeRefused: true,
		})
		if res.Tier != diagnosis.TierT4Verdict || res.Action != diagnosis.ActionVerdictRefusal {
			t.Fatalf("got tier=%s action=%s, want T4/verdict-refusal", res.Tier, res.Action)
		}
	})

	t.Run("T2 takes precedence over T3 and T4", func(t *testing.T) {
		fp := diagnosis.Fingerprint("gate", []string{"TestFoo failed"})
		res := diagnosis.Classify(diagnosis.ClassifyInput{
			ItemID:             "item-3",
			Stage:              "gate",
			ErrorLines:         []string{"TestFoo failed"},
			InputsHash:         "ih-1",
			CandidateProduced:  true,
			GateOrJudgeRefused: true,
			PriorItemFailures: []diagnosis.PriorFailure{
				{Fingerprint: fp, InputsHash: "ih-1"},
			},
			FleetItemIDs: []string{"item-1", "item-2"},
		})
		if res.Tier != diagnosis.TierT2Repetition {
			t.Fatalf("expected T2 precedence over T3/T4, got %s", res.Tier)
		}
	})
}
