package drain

import (
	"context"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/holdcause"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func causePlanner(runID string, e refusalPayload, inputs *RunInputs) *planner {
	return &planner{
		Latest:         map[string]string{"item-a": runID},
		History:        runHistory{Endings: map[string]refusalPayload{runID: e}},
		Priors:         map[string][]priorRun{"item-a": {{RunID: runID, State: run.StateExited, EndCause: run.EndNormalExit}}},
		InputDecisions: map[string]Decision{runID: {Inputs: inputs}},
	}
}

// Each of the six post-run holds carries a cause statement: its stage, a normalized
// error, and the inputs the loop recorded when it dispatched the held run.
func TestCauseStatementOnEverySixPostRunHolds(t *testing.T) {
	inputs := &RunInputs{ItemBlock: "block-at-dispatch", AllowedPaths: "paths", BackendPolicy: "policy", TillrBuild: "build"}
	for _, tc := range []struct {
		reason, stage string
		e             refusalPayload
		want          string
	}{
		{ReasonBoundaryScopeEscape, "fence", refusalPayload{Detail: "boundary-scope-escape: docs/x.md is outside the fence"}, "docs/x.md is outside the fence"},
		{ReasonCandidateNoOp, "no-op", refusalPayload{Detail: "the run committed nothing"}, "committed nothing"},
		{ReasonGateFailed, "gate", refusalPayload{Checks: []EndingCheck{{CheckID: "go-test-x"}}}, "failing checks: go-test-x"},
		{ReasonReportMissing, "report", refusalPayload{Step: RefusalReportMissing, Detail: "report missing at /workspace/.tillr/lanes/item-a/worktree/report.md for run-item-a-a1-n1"}, "report missing at <lane> for <run>"},
		{ReasonRunUnjudged, "run", refusalPayload{}, "run ended without a judged candidate: exited, normal-exit"},
		{ReasonRunLinkMissing + ": latest run run-x has no run row", "run-link", refusalPayload{}, "latest run <run> has no run row"},
	} {
		t.Run(tc.stage, func(t *testing.T) {
			c := causePlanner("run-item-a-a1-n1", tc.e, inputs).HoldCause("item-a", tc.reason)
			if c == nil || c.Stage != tc.stage || !strings.Contains(c.Error, tc.want) {
				t.Fatalf("cause = %+v, want stage %q with %q", c, tc.stage, tc.want)
			}
			if c.Inputs == nil || *c.Inputs != *inputs {
				t.Fatalf("inputs = %+v, want the dispatch-time %+v", c.Inputs, inputs)
			}
		})
	}
	if c := causePlanner("run-a", refusalPayload{}, nil).HoldCause("item-a", ReasonBackendWindow); c != nil {
		t.Fatalf("a hold that is not post-run carries a cause: %+v", c)
	}
}

// Two runs that fail the same check with the same message, in different lanes and at
// different times, normalize to one error.
func TestCauseStatementNormalizesAcrossLanesAndTimes(t *testing.T) {
	msg := func(run, lane, at string) string {
		return "gate failed for " + run + " at " + at + " in /workspace/.tillr/lanes/" + lane + "/worktree/tools/x: open /tmp/go-build123/a.go: no such file; scratch /workspace/.tillr/lanes/" + lane + "/scratch/" + run
	}
	a := holdcause.Normalize(msg("run-item-a-a1-n1", "item-a", "2026-12-01T10:00:00Z"), "run-item-a-a1-n1")
	b := holdcause.Normalize(msg("run-item-b-a3-n2", "item-b", "2026-12-04 23:59:01"), "run-item-b-a3-n2")
	if a != b {
		t.Fatalf("normalized errors differ:\n%q\n%q", a, b)
	}
	for _, leak := range []string{"run-item", "lanes/", "worktree/tools", "2026", "/tmp/"} {
		if strings.Contains(a, leak) {
			t.Fatalf("%q survives normalization: %q", leak, a)
		}
	}
}

// The statement is recorded with the hold and shown by why; the inputs are the
// drain.inputs event of the run, not a second reading.
func TestWhyShowsTheCauseStatementOfARunLinkMissingHold(t *testing.T) {
	f, l := passFixture(t, "item_041")
	runID := "run-item_041-a1-n1"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		at := l.cfg.Now()
		if err := appendEffect(tx, inputRecordedKind, runID, Decision{Inputs: &RunInputs{ItemBlock: "recorded-block"}}, at); err != nil {
			return err
		}
		stamp := at.Format("2006-01-02T15:04:05Z07:00")
		return applyTerminal(tx, run.Record{RunID: runID, ItemID: "item_041", LaneID: "lane-1", Backend: "fixture", State: run.StateExited, ExitCode: countPtr(0), StartedAt: stamp, FinishedAt: stamp, ArtifactRefs: []run.ArtifactRef{}, EndCause: run.EndNormalExit})
	})
	s := openFixture(t, f.storePath)
	defer s.Close()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		answer, err := Why(r, Pass{}, l.cfg.Policy, nil)
		if err != nil {
			return err
		}
		row := answer.Rows[0]
		if row.Cause == nil || row.Cause.Stage != "run-link" || strings.Contains(row.Cause.Error, runID) {
			t.Fatalf("cause = %+v, want a run-link statement without the run id", row.Cause)
		}
		if row.Cause.Inputs == nil || row.Cause.Inputs.ItemBlock != "recorded-block" {
			t.Fatalf("inputs = %+v, want the recorded drain.inputs", row.Cause.Inputs)
		}
		if line := row.CauseLine(); !strings.HasPrefix(line, "cause: stage run-link: ") {
			t.Fatalf("line = %q", line)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestWhyRowSaysWhenAHoldHasNoCauseStatement(t *testing.T) {
	if got := (WhyRow{CauseNote: "no cause statement"}).CauseLine(); got != "cause: no cause statement" {
		t.Fatalf("line = %q", got)
	}
	if got := (WhyRow{}).CauseLine(); got != "" {
		t.Fatalf("line = %q, want none for an ordinary row", got)
	}
}
