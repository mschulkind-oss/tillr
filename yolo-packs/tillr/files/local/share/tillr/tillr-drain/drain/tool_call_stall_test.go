package drain

import (
	"context"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestNativeToolCallStallSettlesCleanly(t *testing.T) {
	t.Parallel()
	f, l := passFixture(t, "item-a")

	p := decisionFor(t, l, "item-a")
	if p.decision.Action != ActionDispatch {
		t.Fatalf("item-a is not dispatched: %+v", p.decision)
	}
	ok, work, err := l.applyPlan(context.Background(), p, runGit(t, f.root, "rev-parse", TrunkRef), l.cfg.Now())
	if err != nil || !ok || work == nil {
		t.Fatalf("claim: %v %v %+v", err, ok, work)
	}
	d := work.Decision
	rec := run.Record{
		RunID:        d.RunRequest.RunID,
		ItemID:       d.ItemID,
		LaneID:       d.LaneID,
		Backend:      d.RunRequest.Backend,
		State:        run.StateExited,
		ExitCode:     countPtr(-1),
		StartedAt:    l.cfg.Now().Format(time.RFC3339),
		FinishedAt:   l.cfg.Now().Format(time.RFC3339),
		EndCause:     run.EndRepeatingCall,
		ArtifactRefs: []run.ArtifactRef{},
		RepeatingCall: &run.RepeatingCall{
			Tool:       "read",
			Args:       repeatedArgs,
			ArgsDigest: "digest-cycle",
			Streak:     8,
			Action:     "ended",
			Shape:      "cycle",
		},
	}
	fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	outcome := l.settle(context.Background(), d, rec, "", work.BaseSHA, "tick", l.cfg.Now(), &LoopResult{}, &PassTiming{}, nil, false)
	if outcome.err != nil || outcome.stop != "" {
		t.Fatalf("settle: %+v", outcome)
	}
	if err := l.markExamined(context.Background(), d); err != nil {
		t.Fatal(err)
	}

	got, ok := repeatedEndings(t, f)[d.RunRequest.RunID]
	if !ok || got.Shape != "cycle" || got.Action != "ended" || got.Streak != 8 {
		t.Fatalf("unexpected settled RepeatedCall (found=%v): %+v", ok, got)
	}
}
