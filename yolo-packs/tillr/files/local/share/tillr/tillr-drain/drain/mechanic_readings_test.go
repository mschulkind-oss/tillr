package drain

import (
	"context"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
)

func TestMechanicReadingsEmbeddedFromFirstCandidateRefusal(t *testing.T) {
	f, l := passFixture(t, "item-a")
	for i, id := range []string{"run-mechanic-1", "run-mechanic-2"} {
		if err := l.recordRefusal(context.Background(), Candidate{ItemID: "item-a", RunID: id, LaneID: "lane-1"}, RefusalGate); err != nil {
			t.Fatal(err)
		}
		p := refusalOf(t, f, id)
		got := p.MechanicReadings
		if got == nil {
			t.Fatalf("refusal %d carries no mechanic_readings", i+1)
		}
		if got.NonConvergingRefusals.Reading != int64(i+1) || got.NonConvergingRefusals.Threshold != 5 || got.Standing != "fixed-by-ruling" || got.RulingRef != "R-MC1" {
			t.Fatalf("refusal %d readings = %+v", i+1, got)
		}
	}
}

func TestMechanicReadingsOmittedOnNonCandidateRefusal(t *testing.T) {
	f, l := passFixture(t, "item-a")
	if err := l.recordRefusal(context.Background(), Candidate{ItemID: "item-a", RunID: "run-mechanic-noop", LaneID: "lane-1"}, RefusalNoOp); err != nil {
		t.Fatal(err)
	}
	if p := refusalOf(t, f, "run-mechanic-noop"); p.MechanicReadings != nil {
		t.Fatalf("no-op refusal carries readings: %+v", p.MechanicReadings)
	}
}

func TestMechanicReadingsOmittedOnNonCandidateLandError(t *testing.T) {
	f, l := passFixture(t, "item-a")
	for _, tc := range []struct {
		runID  string
		detail string
	}{
		{"run-land-verdict-err", "verdict-error: missing verdict"},
		{"run-land-uncommitted", "trunk-worktree-uncommitted: dirty"},
		{"run-land-rewritten", "trunk-rewritten: moved"},
		{"run-land-already", "already-on-trunk: empty"},
	} {
		if err := l.recordRefusal(context.Background(), Candidate{ItemID: "item-a", RunID: tc.runID, LaneID: "lane-1", RefusalDetail: tc.detail}, RefusalLand); err != nil {
			t.Fatal(err)
		}
		if p := refusalOf(t, f, tc.runID); p.MechanicReadings != nil {
			t.Fatalf("%s carries readings: %+v", tc.runID, p.MechanicReadings)
		}
	}
	if err := l.recordRefusal(context.Background(), Candidate{ItemID: "item-a", RunID: "run-land-candidate", LaneID: "lane-1", RefusalDetail: "gate mismatch"}, RefusalLand); err != nil {
		t.Fatal(err)
	}
	p := refusalOf(t, f, "run-land-candidate")
	if p.MechanicReadings == nil || p.MechanicReadings.NonConvergingRefusals.Reading != 1 {
		t.Fatalf("candidate land refusal readings = %+v, want Reading=1", p.MechanicReadings)
	}
}

func TestMechanicReadingsEmbeddedOnRevertedRefusal(t *testing.T) {
	f, l := passFixture(t, "item-a")
	ending := refusalPayload{
		Step:   RefusalReverted,
		ItemID: "item-a",
		LaneID: "lane-1",
		Detail: "unit failed on trunk",
	}
	err := l.appendRevert(context.Background(), revertPayload{
		Landing: "0123456789abcdef",
		ItemID:  "item-a",
		RunID:   "run-reverted-1",
		Tip:     "fedcba9876543210",
		Checks:  []string{"unit"},
		Result:  "reverted",
		Revert:  "aaaabbbbccccdddd",
	}, &ending)
	if err != nil {
		t.Fatal(err)
	}
	if ending.MechanicReadings != nil {
		t.Fatalf("appendRevert mutated caller ending: %+v", ending.MechanicReadings)
	}
	p := refusalOf(t, f, "run-reverted-1")
	if p.MechanicReadings == nil || p.MechanicReadings.NonConvergingRefusals.Reading != 1 {
		t.Fatalf("reverted refusal readings = %+v, want Reading=1", p.MechanicReadings)
	}
}

func TestMechanicReadingsEmbeddedOnMissingCandidateRefusal(t *testing.T) {
	f, l := passFixture(t, "item-a")
	base := runGit(t, l.laneTarget("lane-1"), "rev-parse", "HEAD")
	d := Decision{
		ItemID:     "item-a",
		LaneID:     "lane-1",
		Attempt:    1,
		RunRequest: &run.Request{RunID: "run-missing-1"},
		Workflow: &Workflow{
			Stages: []WorkflowStage{
				{ID: "build", Kind: "agent", Access: "write", Seat: "build"},
				{ID: "verify", Kind: "agent", Access: "read_only", Seat: "verify"},
			},
		},
	}
	if err := l.returnMissingCandidate(context.Background(), d, 0, base, "Returned 0: no commits ahead of base"); err != nil {
		t.Fatal(err)
	}
	p := refusalOf(t, f, "run-missing-1")
	if p.MechanicReadings == nil || p.MechanicReadings.NonConvergingRefusals.Reading != 1 {
		t.Fatalf("missing-candidate refusal readings = %+v, want Reading=1", p.MechanicReadings)
	}
}
