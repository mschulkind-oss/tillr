package drain

import (
	"context"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
)

// replayingSteps answers every replay with the red checks it was given.
type replayingSteps struct {
	*recordingSteps
	red []string
}

func (s replayingSteps) Replay(_ context.Context, _ Candidate, rev string, _ []string) (ReplayOutcome, error) {
	return ReplayOutcome{Rev: rev, Known: true, Red: s.red}, nil
}

// A trunk fixer whose worker reports that the named failure does not reproduce is closed by
// the loop once the fixer's check is shown passing on the trunk tip. It is not held for the
// owner.
func TestAFixerWhoseWorkerReportsNoReproductionClosesWithoutTheOwner(t *testing.T) {
	ctx := context.Background()
	f, l, fixer, _ := fixerRoutingFixture(t)
	report := &strings.Builder{}
	l.cfg.Report = report
	l.cfg.Steps = replayingSteps{recordingSteps: &recordingSteps{}}

	d := Decision{ItemID: fixer, RunRequest: &run.Request{RunID: "fixer-run"}}
	text := "OBSTACLE: owner\nQUESTION: The failure does not reproduce on my base: the test passes. Should this fixer be closed?\nRESULT: blocked\n"
	if err := l.reportedBlock(ctx, d, text); err != nil {
		t.Fatal(err)
	}
	if got := fixerState(t, f, fixer); got != StateResolvedElsewhere {
		t.Fatalf("fixer is %s, want %s", got, StateResolvedElsewhere)
	}
	if out := report.String(); !strings.Contains(out, "its worker reported that the named failure does not reproduce") {
		t.Fatalf("log lacks the reason: %s", out)
	}
}

// A report that the failure does not reproduce is a claim: while the fixer's check is still red on
// the tip it is not closed on the worker's word.
func TestAFixerIsNotClosedOnTheWorkersWordAlone(t *testing.T) {
	f, l, fixer, _ := fixerRoutingFixture(t)
	l.cfg.Steps = replayingSteps{recordingSteps: &recordingSteps{}, red: []string{"go-tool/unit"}}
	d := Decision{ItemID: fixer, RunRequest: &run.Request{RunID: "fixer-run"}}
	text := "OBSTACLE: owner\nQUESTION: The failure does not reproduce on my base. Close it?\nRESULT: blocked\n"
	if err := l.reportedBlock(context.Background(), d, text); err != nil {
		t.Fatal(err)
	}
	if got := fixerState(t, f, fixer); got == StateResolvedElsewhere {
		t.Fatal("a fixer was closed")
	}
}
