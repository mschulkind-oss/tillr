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

func TestDetachedGateHandleRefusesForeignDoneRecord(t *testing.T) {
	bound := Candidate{RunID: "run-a", BaseSHA: "base-a", HeadSHA: "head-a"}
	h := detachedGateHandle{dir: t.TempDir(), bind: bound}
	foreign := detachedGateDone{RunID: "run-a", BaseSHA: "base-b", HeadSHA: "head-a", ExitCode: 0}
	if err := h.checkDoneBinding(foreign); err == nil || !strings.Contains(err.Error(), "base-b") {
		t.Fatalf("foreign base: err = %v, want base-b named", err)
	}
	ok := detachedGateDone{RunID: "run-a", BaseSHA: "base-a", HeadSHA: "head-a", ExitCode: 0}
	if err := h.checkDoneBinding(ok); err != nil {
		t.Fatalf("bound done: err = %v, want nil", err)
	}
}

func TestGateFailureContextRefusesForeignVerdictBinding(t *testing.T) {
	root := t.TempDir()
	c := Candidate{RunID: "run-f", BaseSHA: "base-a", HeadSHA: "head-a"}
	runDir := RunDir(root, c.RunID)
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]any{"base_sha": "base-old", "result": "fail"})
	if err != nil {
		t.Fatal(err)
	}
	env, err := record.Encode(record.Envelope{RecordVersion: record.SupportedVersion, Kind: "gate.verdict", ID: "v", Producer: record.Producer{System: record.System, Utility: "gate", Version: "0.1.0"}, CreatedAt: time.Now(), Payload: raw})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runDir, GateVerdictRecord), env, 0o644); err != nil {
		t.Fatal(err)
	}
	steps := &ProcessSteps{Root: root}
	_, _, _, err = steps.gateFailureContextChecked(c, false)
	if err == nil || !strings.Contains(err.Error(), "base-old") {
		t.Fatalf("gateFailureContextChecked err = %v, want foreign base-old refused", err)
	}
}

func TestProcessStepsGateClassifiesUnresolvableHead(t *testing.T) {
	f, l := passFixture(t, "item-a")
	c := prepareReadyCandidate(t, f, l, "item-a")
	steps := &ProcessSteps{
		Root:     f.root,
		Store:    f.storePath,
		LaneRoot: f.laneRoot,
		Now:      l.cfg.Now,
		GateProgram: executable(t,
			`echo "change-gate: could not judge: --head nosuch could not be resolved: exit status 128" >&2; exit 4`),
	}
	got, err := steps.Gate(context.Background(), c)
	if err != nil {
		t.Fatalf("Gate error: %v", err)
	}
	if got.Outcome != GateErrored || !got.PreconditionError || got.StartError {
		t.Fatalf("got = %+v, want GateErrored PreconditionError=true StartError=false", got)
	}
}
