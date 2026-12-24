package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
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
	started := time.Now()
	outcome := runCheck(PlanCheck{
		CheckID:   "disk-full",
		Tier:      "heavy",
		TimeoutMS: 10_000,
		Command:   []string{"sh", "-c", `printf 'write failed: no space left on device\n'; sleep 5; touch "$1"`, "disk-full", marker},
	}, root, logs, 0)
	if outcome.Result != ResultError || !strings.HasPrefix(outcome.Cause, "infra-enospc:") {
		t.Fatalf("outcome = %+v, want infra-enospc error", outcome)
	}
	if elapsed := time.Since(started); elapsed >= 3*time.Second {
		t.Fatalf("ENOSPC check took %s; it was not stopped immediately", elapsed)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("check continued after ENOSPC; marker stat err=%v", err)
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
