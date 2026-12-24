package whyview

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/cutoffsplit"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/holdcause"
	"github.com/mschulkind-oss/tillr-drain/internal/holdlifecycle"
	"github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestWhyRowMethodsAndSummaryString(t *testing.T) {
	row := WhyRow{Reason: "no-lane"}
	if got := row.TableReason(); got != "no-lane" {
		t.Fatalf("TableReason() = %q, want no-lane", got)
	}
	row.SetTableReason("waiting for lane capacity")
	if got := row.TableReason(); got != "waiting for lane capacity" {
		t.Fatalf("TableReason() after SetTableReason = %q", got)
	}
	if got := row.CauseLine(); got != "" {
		t.Fatalf("CauseLine() = %q, want empty", got)
	}
	row.Cause = &holdcause.Statement{Stage: "gate", Error: "red check"}
	if got := row.CauseLine(); got != "cause: stage gate: red check" {
		t.Fatalf("CauseLine() = %q", got)
	}

	sum := WhySummary{
		LanesBusy:    1,
		LanesOffered: 2,
		Held:         map[string]int{"no-lane": 1, "blocked": 2},
		HandActions:  map[string]int{"1": 1},
	}
	s := sum.String()
	if !strings.Contains(s, "lanes 1/2 busy") || !strings.Contains(s, "held [blocked=2, no-lane=1]") {
		t.Fatalf("Summary.String() = %q", s)
	}

	sum.AboveCutoff = &cutoffsplit.AboveCounts{CapacityWait: 2, StuckHeld: 1}
	sum.BelowCutoff = &cutoffsplit.BelowCounts{Held: 3}
	split := sum.String()
	if !strings.Contains(split, "capacity wait 2") || !strings.Contains(split, "stuck 1") {
		t.Fatalf("Summary.String() omitted capacity/stuck split: %q", split)
	}
}

func TestWhyPresentationAndHelpers(t *testing.T) {
	class, where, _ := WhyPresentation(planner.Decision{Action: drainmodel.ActionHold, Reason: WhyRunAwaitsRecovery})
	if class != "waits on work" || where != "lane" {
		t.Fatalf("WhyRunAwaitsRecovery = (%q, %q)", class, where)
	}
	class, where, mover := WhyPresentation(planner.Decision{Action: drainmodel.ActionHold, Reason: drainmodel.ReasonBoundaryScopeEscape, ItemID: "item-x"})
	if class != "needs you" || where != "fence" || !strings.Contains(mover, "item-x") {
		t.Fatalf("ReasonBoundaryScopeEscape = (%q, %q, %q)", class, where, mover)
	}

	if got := SplitDeferredRuns(" run-a , , run-b "); len(got) != 2 || got[0] != "run-a" || got[1] != "run-b" {
		t.Fatalf("SplitDeferredRuns = %v", got)
	}
	if got := NextActorAction("the owner; resolve"); got != "resolve" {
		t.Fatalf("NextActorAction = %q", got)
	}
	if got := FormatShortDuration(120_000); got != "2m" {
		t.Fatalf("FormatShortDuration = %q, want 2m", got)
	}
	if got := LoopOwnerQuestion("preface\n\nQuestion for the owner:\nDo the thing?\n\nmore"); got != "Question for the owner:\nDo the thing?" {
		t.Fatalf("LoopOwnerQuestion = %q", got)
	}
	if got := RestartCommand("/tmp/a b.db"); !strings.Contains(got, "'/tmp/a b.db'") {
		t.Fatalf("RestartCommand = %q", got)
	}
	if got := JoinRestartBlockerNames([]ActiveRestartBlocker{{Name: "gate"}, {Name: "proof"}}); got != "gate, proof" {
		t.Fatalf("JoinRestartBlockerNames = %q", got)
	}

	waits := LaneWaitHolders(
		[]string{"lane-1", "express-1", "desk-1"},
		false,
		map[string]bool{"lane-1": true},
		map[string]*planner.PendingWork{
			"item-a": {Decision: planner.Decision{LaneID: "lane-1", RunRequest: &run.Request{RunID: "run-1"}}},
		},
		nil, nil, nil,
	)
	if len(waits) != 1 || !strings.Contains(waits[0], "lane-1 held by unfinished work for item-a (run run-1)") {
		t.Fatalf("LaneWaitHolders = %v", waits)
	}

	exp := ExplainHoldRetryStatus(holdlifecycle.StateRetryAuthorized, planner.Decision{ItemID: "item-a", Action: drainmodel.ActionHold, Reason: drainmodel.ReasonNoLane}, nil, true)
	if exp.TableReason == "" && exp.Why == "" {
		t.Fatalf("ExplainHoldRetryStatus returned empty output: %+v", exp)
	}
}

func TestReadWhyRefusalsAndForItems(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Unix(1700000000, 0).UTC()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for i, step := range []string{runhistory.RefusalVerifyNotDone, runhistory.RefusalVerifyNotDone, runhistory.RefusalGate, runhistory.RefusalFence, runhistory.RefusalConflict} {
			id := "run-alpha-" + string(rune('1'+i))
			if err := runhistory.AppendEffect(tx, storelog.RefusalKind, id, map[string]string{"item_id": "alpha", "step": step}, now); err != nil {
				return err
			}
		}
		_, err := tx.Append(event.Event{Kind: storelog.RefusalKind, ObjectType: "item", ObjectID: strPtr("beta"), Payload: []byte(`{"step":"` + runhistory.RefusalGate + `"}`), At: now})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		all, err := ReadWhyRefusals(r)
		if err != nil {
			return err
		}
		if all["alpha"][runhistory.RefusalVerifyNotDone] != 2 || all["alpha"][runhistory.RefusalGate] != 1 || all["beta"][runhistory.RefusalGate] != 1 {
			t.Fatalf("ReadWhyRefusals = %+v", all)
		}
		scoped, err := ReadWhyRefusalsForItems(r, []string{"alpha"}, nil)
		if err != nil {
			return err
		}
		if scoped["alpha"][runhistory.RefusalVerifyNotDone] != 2 || len(scoped["beta"]) != 0 {
			t.Fatalf("ReadWhyRefusalsForItems = %+v", scoped)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func strPtr(s string) *string { return &s }

func TestRetryWaitingOnACapNamesTheCap(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{drainmodel.ReasonBackendCapped, drainmodel.ReasonSeatCapped, drainmodel.ReasonWorkCapped} {
		d := planner.Decision{ItemID: "item-a", Action: drainmodel.ActionHold, Reason: reason}
		if got := ExplainHoldRetryStatus(holdlifecycle.StateRetryAuthorized, d, nil, true); !strings.Contains(got.Why, reason) {
			t.Errorf("retry held on %s explained as %q", reason, got.Why)
		}
	}
}

func TestCapHoldsPresentAsWaitingOnWorkWithOwnMover(t *testing.T) {
	t.Parallel()
	movers := map[string]string{}
	for _, reason := range []string{drainmodel.ReasonBackendCapped, drainmodel.ReasonSeatCapped, drainmodel.ReasonWorkCapped} {
		class, _, mover := WhyPresentation(planner.Decision{ItemID: "item-a", Action: drainmodel.ActionHold, Reason: reason})
		if class != "waits on work" {
			t.Errorf("%s class = %q, want %q", reason, class, "waits on work")
		}
		if mover == "" || mover == "a running ordinary agent to finish" {
			t.Errorf("%s mover = %q, want its own mover text", reason, mover)
		}
		if other, dup := movers[mover]; dup {
			t.Errorf("%s and %s share mover %q", reason, other, mover)
		}
		movers[mover] = reason
	}
}
