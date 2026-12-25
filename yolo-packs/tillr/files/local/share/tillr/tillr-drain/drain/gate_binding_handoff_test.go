package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/record"
)

// encodeTestVerdict wraps payload in a gate.verdict envelope, as the gate writes it.
func encodeTestVerdict(t *testing.T, payload map[string]any) []byte {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	env, err := record.Encode(record.Envelope{RecordVersion: record.SupportedVersion, Kind: "gate.verdict", ID: "v", Producer: record.Producer{System: record.System, Utility: "gate", Version: "0.1.0"}, CreatedAt: time.Now(), Payload: raw})
	if err != nil {
		t.Fatal(err)
	}
	return env
}

// TestGateWithBinaryRefusesForeignVerdict: a candidate-built gate that exits 0 but leaves a
// gate.verdict.json bound to another base is refused: GateErrored with a binding-mismatch
// detail and no passing judgment. A verdict that binds the candidate, or no verdict at all
// (a minimal fixture), still passes.
func TestGateWithBinaryRefusesForeignVerdict(t *testing.T) {
	f, l := passFixture(t, "item-a")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	runDir := RunDir(f.root, "run-a")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	candDir := t.TempDir()
	candBin := filepath.Join(candDir, "tillr-gate")
	if err := os.WriteFile(candBin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	candidate := Candidate{
		ItemID:   "item-a",
		LaneID:   "lane-1",
		RunID:    "run-a",
		Worktree: f.root,
		BaseSHA:  base,
		HeadSHA:  base,
	}
	run := func(t *testing.T, verdict []byte) GateOutcome {
		t.Helper()
		if verdict != nil {
			src := filepath.Join(t.TempDir(), "verdict.json")
			if err := os.WriteFile(src, verdict, 0o644); err != nil {
				t.Fatal(err)
			}
			prog := executable(t, "cp "+src+" "+filepath.Join(runDir, GateVerdictRecord)+"; exit 0")
			return gateWithBinaryOutcome(t, f, l, prog, candidate, candBin)
		}
		prog := executable(t, "exit 0")
		return gateWithBinaryOutcome(t, f, l, prog, candidate, candBin)
	}

	t.Run("foreign base refused", func(t *testing.T) {
		out := run(t, encodeTestVerdict(t, map[string]any{"base_sha": "other-base", "result": "pass"}))
		if out.Outcome != GateErrored {
			t.Fatalf("outcome = %v, want GateErrored for a verdict bound to another base", out.Outcome)
		}
		if !strings.Contains(out.ErrorDetail, "gate record from another candidate binding") || !strings.Contains(out.ErrorDetail, "other-base") {
			t.Fatalf("ErrorDetail = %q, want the binding-mismatch detail naming other-base", out.ErrorDetail)
		}
	})
	t.Run("candidate-bound verdict passes", func(t *testing.T) {
		out := run(t, encodeTestVerdict(t, map[string]any{"base_sha": base, "result": "pass"}))
		if out.Outcome != GatePassed {
			t.Fatalf("outcome = %v (detail %q), want GatePassed", out.Outcome, out.ErrorDetail)
		}
	})
	t.Run("minimal fixture without verdict passes", func(t *testing.T) {
		out := run(t, nil)
		if out.Outcome != GatePassed {
			t.Fatalf("outcome = %v (detail %q), want GatePassed", out.Outcome, out.ErrorDetail)
		}
	})
}

// gateWithBinaryOutcome runs ProcessSteps.GateWithBinary for candidate with program as the gate.
func gateWithBinaryOutcome(t *testing.T, f refusalLoopFixture, l *Loop, program string, candidate Candidate, candBin string) GateOutcome {
	t.Helper()
	ps := &ProcessSteps{
		Root:        f.root,
		LaneRoot:    f.laneRoot,
		Store:       f.storePath,
		GateProgram: program,
		Now:         l.cfg.Now,
	}
	out, err := ps.GateWithBinary(context.Background(), candidate, candBin)
	if err != nil {
		t.Fatalf("GateWithBinary: %v", err)
	}
	return out
}

// TestGateFailingChecksIgnoresForeignBoundVerdict: the candidate-bound failing-check reader
// ignores a gate.verdict.json whose base_sha belongs to another candidate, while the
// candidate-less reader still answers from it and the matching binding is still read.
func TestGateFailingChecksIgnoresForeignBoundVerdict(t *testing.T) {
	runDir := t.TempDir()
	candidate := Candidate{RunID: "run-a", BaseSHA: "base-a", HeadSHA: "head-a"}
	verdict := func(base string) []byte {
		return encodeTestVerdict(t, map[string]any{
			"base_sha": base,
			"checks":   []map[string]any{{"check_id": "unit", "result": "fail"}},
		})
	}

	if err := os.WriteFile(filepath.Join(runDir, GateVerdictRecord), verdict("base-old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := gateFailingChecks(runDir, "run-a"); len(got) != 1 || got[0].CheckID != "unit" {
		t.Fatalf("candidate-less gateFailingChecks = %+v, want the unit failure", got)
	}
	if got := gateFailingChecksForCandidate(runDir, candidate, ""); len(got) != 0 {
		t.Fatalf("candidate-bound gateFailingChecksForCandidate read a foreign verdict: %+v", got)
	}

	if err := os.WriteFile(filepath.Join(runDir, GateVerdictRecord), verdict("base-a"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := gateFailingChecksForCandidate(runDir, candidate, ""); len(got) != 1 || got[0].CheckID != "unit" {
		t.Fatalf("candidate-bound gateFailingChecksForCandidate on the candidate's verdict = %+v, want the unit failure", got)
	}
}
