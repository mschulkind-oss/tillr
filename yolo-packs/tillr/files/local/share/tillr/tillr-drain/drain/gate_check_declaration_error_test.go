package drain

import (
	"context"
	"strings"
	"testing"
)

// TILLR-207: a candidate based on an older trunk carries check declarations that the
// installed gate refuses (exit 4). That refusal is deterministic for the candidate, so it
// must hold as a candidate fault, not come back as gate-no-verdict on every pass.
func TestProcessStepsGateClassifiesStaleCheckDeclarationRefusal(t *testing.T) {
	f, l := passFixture(t, "item-a")
	c := prepareReadyCandidate(t, f, l, "item-a")
	steps := &ProcessSteps{
		Root:     f.root,
		Store:    f.storePath,
		LaneRoot: f.laneRoot,
		Now:      l.cfg.Now,
		GateProgram: executable(t,
			`echo "tillr-gate checks: could not judge: check declaration /tree/tools/gate/checks/heavy.json: timeout_ms is required for tier heavy" >&2; exit 4`),
	}
	got, err := steps.Gate(context.Background(), c)
	if err != nil {
		t.Fatalf("Gate error: %v", err)
	}
	if got.Outcome != GateErrored || !got.PreconditionError || got.StartError {
		t.Fatalf("got = %+v, want Outcome=GateErrored PreconditionError=true StartError=false", got)
	}
	for _, want := range []string{c.HeadSHA, "timeout_ms is required for tier heavy", "rebase", "restage"} {
		if !strings.Contains(got.ErrorDetail, want) {
			t.Errorf("ErrorDetail %q missing %q", got.ErrorDetail, want)
		}
	}

	steps.GateProgram = executable(t,
		`echo "tillr-gate checks: could not judge: check declaration /tree/tools/gate/checks/heavy.json: timeout_ms is required for tier heavy" >&2; echo "killed by a signal: terminated" >&2; exit 4`)
	got, err = steps.Gate(context.Background(), c)
	if err != nil {
		t.Fatalf("Gate signal error: %v", err)
	}
	if got.Outcome != GateErrored || got.PreconditionError || got.ErrorDetail != "" {
		t.Fatalf("signal kill answered %+v, want ordinary gate-no-verdict (PreconditionError=false, ErrorDetail=\"\")", got)
	}
}

func TestProcessStepsGateClassifiesMissingChecksDirectoryRefusal(t *testing.T) {
	for _, code := range []string{"4", "3"} {
		t.Run("exit_"+code, func(t *testing.T) {
			f, l := passFixture(t, "item-a")
			c := prepareReadyCandidate(t, f, l, "item-a")
			steps := &ProcessSteps{
				Root:     f.root,
				Store:    f.storePath,
				LaneRoot: f.laneRoot,
				Now:      l.cfg.Now,
				GateProgram: executable(t,
					`echo "tillr-gate checks: could not judge: reading the check registry: open /tree/tools/gate/checks: no such file or directory" >&2; exit `+code),
			}
			got, err := steps.Gate(context.Background(), c)
			if err != nil {
				t.Fatalf("Gate error: %v", err)
			}
			if got.Outcome != GateErrored || !got.PreconditionError || got.StartError {
				t.Fatalf("got = %+v, want Outcome=GateErrored PreconditionError=true StartError=false", got)
			}
			for _, want := range []string{c.HeadSHA, "reading the check registry", "rebase", "restage"} {
				if !strings.Contains(got.ErrorDetail, want) {
					t.Errorf("ErrorDetail %q missing %q", got.ErrorDetail, want)
				}
			}
		})
	}
}
