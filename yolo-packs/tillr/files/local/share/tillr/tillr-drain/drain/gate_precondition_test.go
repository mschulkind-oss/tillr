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

func TestProcessStepsGateClassifiesHeadNotCheckedOut(t *testing.T) {
	f, l := passFixture(t, "item-a")
	c := prepareReadyCandidate(t, f, l, "item-a")
	steps := &ProcessSteps{
		Root:     f.root,
		Store:    f.storePath,
		LaneRoot: f.laneRoot,
		Now:      l.cfg.Now,
		GateProgram: executable(t,
			`echo "change-gate: could not judge: --head is not checked out" >&2; exit 4`),
	}
	got, err := steps.Gate(context.Background(), c)
	if err != nil {
		t.Fatalf("Gate error: %v", err)
	}
	if got.Outcome != GateErrored || !got.PreconditionError || got.StartError {
		t.Fatalf("got = %+v, want GateErrored PreconditionError=true StartError=false", got)
	}
	if !strings.Contains(got.ErrorDetail, c.HeadSHA) || !strings.Contains(got.ErrorDetail, "--head is not checked out") {
		t.Errorf("ErrorDetail = %q, want head sha and refusal line", got.ErrorDetail)
	}
}

func TestProcessStepsGateClearsStaleVerdictAndPlanOnFreshLaunch(t *testing.T) {
	f, l := passFixture(t, "item-a")
	c := prepareReadyCandidate(t, f, l, "item-a")
	runDir := RunDir(f.root, c.RunID)
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{GateVerdictRecord, GatePlanRecord} {
		if err := os.WriteFile(filepath.Join(runDir, name), []byte(`{"kind":"stale"}`), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	steps := &ProcessSteps{
		Root:     f.root,
		Store:    f.storePath,
		LaneRoot: f.laneRoot,
		Now:      l.cfg.Now,
		GateProgram: executable(t,
			`echo "change-gate: could not judge: --head is not checked out" >&2; exit 4`),
	}
	if _, err := steps.Gate(context.Background(), c); err != nil {
		t.Fatalf("Gate error: %v", err)
	}
	for _, name := range []string{GateVerdictRecord, GatePlanRecord} {
		if _, err := os.Stat(filepath.Join(runDir, name)); !os.IsNotExist(err) {
			t.Errorf("%s survived a fresh detached launch (stat err %v)", name, err)
		}
	}
}

func TestGateRecordBindingConflictRejectsForeignBinding(t *testing.T) {
	dir := t.TempDir()
	c := Candidate{BaseSHA: "base-a", HeadSHA: "head-a", RunID: "run-a"}
	write := func(payload map[string]any) {
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		env, err := record.Encode(record.Envelope{RecordVersion: record.SupportedVersion, Kind: "gate.verdict", ID: "v", Producer: record.Producer{System: record.System, Utility: "gate", Version: "0.1.0"}, CreatedAt: time.Now(), Payload: raw})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, GateVerdictRecord), env, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got := gateRecordBindingConflict(c, dir, ""); got != "" {
		t.Fatalf("no records: conflict %q, want none", got)
	}
	write(map[string]any{"base_sha": "base-old", "result": "pass"})
	if got := gateRecordBindingConflict(c, dir, ""); !strings.Contains(got, "base-old") {
		t.Fatalf("foreign base: conflict %q, want base-old named", got)
	}
	write(map[string]any{"result": "pass"})
	if got := gateRecordBindingConflict(c, dir, ""); got != "" {
		t.Fatalf("minimal record without binding: conflict %q, want none", got)
	}
}
