package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestNoSpaceWriterDetectsSplitAndMixedCaseOutput(t *testing.T) {
	var out bytes.Buffer
	var calls atomic.Int32
	writer := newNoSpaceWriter(&out, func() { calls.Add(1) })
	_, _ = writer.Write([]byte("compiler: NO SPACE "))
	_, _ = writer.Write([]byte("LEFT ON DEVICE\n"))
	_, _ = writer.Write([]byte("ENOSPC again\n"))
	if !writer.Found() || calls.Load() != 1 {
		t.Fatalf("detected=%v callback calls=%d, want true/1; output=%q", writer.Found(), calls.Load(), out.String())
	}
}

func TestDiskFullWriterIgnoresBenignIdentifiers(t *testing.T) {
	var out bytes.Buffer
	var calls atomic.Int32
	writer := newNoSpaceWriter(&out, func() { calls.Add(1) })
	_, _ = writer.Write([]byte("--- PASS: TestOfferCheckGateENOSPCWithConfigEditIsInfraNotCached (0.22s)\n"))
	_, _ = writer.Write([]byte("ok  \tpkg/claude\t1.2s\nxENOSPC_y ENOSPCWith\n"))
	writer.Flush()
	if writer.Found() || calls.Load() != 0 {
		t.Fatalf("benign identifiers detected=%v callback calls=%d; output=%q", writer.Found(), calls.Load(), out.String())
	}
}

func TestDiskFullWriterIgnoresIdentifierSplitAcrossWrites(t *testing.T) {
	writer := newNoSpaceWriter(&bytes.Buffer{}, nil)
	_, _ = writer.Write([]byte("--- PASS: TestOfferCheckGateENOS"))
	_, _ = writer.Write([]byte("PCWithConfigEdit (0.2s)\n"))
	writer.Flush()
	if writer.Found() {
		t.Fatal("identifier split across writes was detected as a storage diagnostic")
	}
}

func TestDiskFullWriterDetectsSyscallTokenAndTrailingDiagnostic(t *testing.T) {
	for _, output := range []string{"errno=ENOSPC\n", "syscall.ENOSPC\n", "write: ENOSPC"} {
		writer := newNoSpaceWriter(&bytes.Buffer{}, nil)
		_, _ = writer.Write([]byte(output))
		writer.Flush()
		if !writer.Found() {
			t.Fatalf("diagnostic %q not detected", output)
		}
	}
}

func TestDiskFullWriterDetectsTokenSplitAcrossWrites(t *testing.T) {
	writer := newNoSpaceWriter(&bytes.Buffer{}, nil)
	_, _ = writer.Write([]byte("write failed: ENO"))
	_, _ = writer.Write([]byte("SPC: detail\n"))
	if !writer.Found() {
		t.Fatal("ENOSPC token split across writes was not detected")
	}
}

func TestRunCheckIgnoresBenignIdentifierWithDiskFullName(t *testing.T) {
	root := t.TempDir()
	logs := t.TempDir()
	marker := filepath.Join(root, "finished")
	outcome := runCheck(PlanCheck{
		CheckID: "benign-pass",
		Command: []string{"sh", "-c", `printf '%s\n' '--- PASS: TestOfferCheckGateENOSPCWithConfigEditIsInfraNotCached (0.22s)'; touch "$1"`, "benign-pass", marker},
	}, root, logs, 0)
	if outcome.Result != ResultPass || isNoSpaceResult(outcome) {
		t.Fatalf("outcome = %+v, want a passing check without an infrastructure cause", outcome)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("passing check did not run to completion: %v", err)
	}
}

func TestRunCheckFailureWithBenignIdentifierStaysCodeFailure(t *testing.T) {
	outcome := runCheck(PlanCheck{
		CheckID: "benign-fail",
		Command: []string{"sh", "-c", `printf '%s\n' '--- FAIL: TestOfferCheckGateENOSPCWithConfigEdit'; exit 1`, "benign-fail"},
	}, t.TempDir(), t.TempDir(), 0)
	if outcome.Result != ResultFail || isNoSpaceResult(outcome) {
		t.Fatalf("outcome = %+v, want a code failure without an infrastructure cause", outcome)
	}
}

func TestRunCheckPreflightsHeavyScratchCapacity(t *testing.T) {
	t.Setenv("TILLR_TIER1_MIN_FREE_BYTES", "1152921504606846976") // 1 EiB
	root := t.TempDir()
	marker := filepath.Join(root, "ran")
	outcome := runCheck(PlanCheck{
		CheckID: "preflight",
		Tier:    "heavy",
		Command: []string{"sh", "-c", `touch "$1"`, "preflight", marker},
	}, root, t.TempDir(), 0)
	if outcome.Result != ResultError || !strings.Contains(outcome.Cause, "preflight") {
		t.Fatalf("outcome = %+v, want preflight infra-enospc", outcome)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("check ran after failed scratch preflight; marker stat err=%v", err)
	}
}

func TestRunCheckStopsImmediatelyOnNoSpace(t *testing.T) {
	root := t.TempDir()
	logs := t.TempDir()
	marker := filepath.Join(root, "continued")
	outcome := runCheck(PlanCheck{
		CheckID:   "disk-full",
		Tier:      "heavy",
		TimeoutMS: 10_000,
		Command:   []string{"sh", "-c", `printf 'write failed: no space left on device\n'; sleep 5; touch "$1"`, "disk-full", marker},
	}, root, logs, 0)
	if outcome.Result != ResultError || !strings.HasPrefix(outcome.Cause, "infra-enospc:") {
		t.Fatalf("outcome = %+v, want infra-enospc error", outcome)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("check continued after disk-full diagnostic; marker stat err=%v", err)
	}
}

func TestRunPlanChecksSkipsLaterChecksAfterNoSpace(t *testing.T) {
	root := t.TempDir()
	logs := t.TempDir()
	marker := filepath.Join(root, "later-ran")
	checks := []PlanCheck{
		{CheckID: "first", Tier: "heavy", Command: []string{"sh", "-c", `echo ENOSPC; exit 1`, "first"}},
		{CheckID: "later", Tier: "heavy", Command: []string{"sh", "-c", `touch "$1"`, "later", marker}},
	}
	outcomes, _ := runPlanChecks(checks, nil, root, logs, RunOptions{})
	if !isNoSpaceResult(outcomes[0]) {
		t.Fatalf("first outcome = %+v, want infra-enospc", outcomes[0])
	}
	if outcomes[1].Result != ResultError || !strings.HasPrefix(outcomes[1].Cause, "infra-enospc:") {
		t.Fatalf("later outcome = %+v, want skipped infra-enospc", outcomes[1])
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("later check ran after ENOSPC; marker stat err=%v", err)
	}
}
