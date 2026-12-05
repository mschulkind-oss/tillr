package drain

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// A second conflict-owner hold at an unchanged digest names the conflict-owner cause, which the
// planner keeps as a hold for the owner instead of a settle-failed fault.
func TestCheckHoldRepeatDigestNamesDuplicateConflictOwnerHold(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "store.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Date(2026, 12, 5, 11, 30, 0, 0, time.UTC)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.RecordHold(tx, item.HoldRecord{
			ItemID: "item-a", Cause: item.HoldCauseConflictOwner, AuthorizedMover: "operator",
			ReleasePredicate: "input-digest-changed", InputDigest: "digest-v1",
		}, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		cause, err := checkHoldRepeatDigest(r, "item-a", "digest-v1")
		if err == nil || cause != item.HoldCauseConflictOwner {
			t.Fatalf("same digest = (%q, %v), want conflict-owner refusal", cause, err)
		}
		if cause, err := checkHoldRepeatDigest(r, "item-a", "digest-v2"); err != nil || cause != "" {
			t.Fatalf("changed digest = (%q, %v), want none", cause, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// The planner pass, not only checkHoldRepeatDigest, keeps a finished candidate whose head already
// has an active conflict-owner hold at that digest as a conflict-owner hold, not settle-failed.
func TestPlannerKeepsConflictOwnerHoldAtUnchangedDigest(t *testing.T) {
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	l.cfg.Steps = &gateFailSteps{outcome: GateOutcome{Outcome: GateFailed, FailingChecks: []string{"suite"}}}
	stageFinishedCandidateOnLane(t, f, l, "item-a", "lane-1")
	var result LoopResult
	if stop, err := l.pass(context.Background(), &result); err != nil || stop != "" {
		t.Fatalf("pass: stop=%q err=%v", stop, err)
	}
	drainOwned(t, l, &result)
	head := runGit(t, l.lanePath("lane-1"), "rev-parse", "HEAD")
	plan := func() Decision {
		for _, p := range mustPlan(t, l) {
			if p.decision.ItemID == "item-a" {
				return p.decision
			}
		}
		t.Fatal("no plan for item-a")
		return Decision{}
	}
	if d := plan(); d.Action == ActionHold {
		t.Fatalf("before the hold, plan = %s %s, want a non-hold", d.Action, d.Reason)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := item.RecordHold(tx, item.HoldRecord{
			ItemID: "item-a", Cause: item.HoldCauseConflictOwner, AuthorizedMover: "operator",
			ReleasePredicate: "input-digest-changed", InputDigest: head,
		}, l.cfg.Now())
		return err
	})
	d := plan()
	if d.Action != ActionHold || d.Reason != ReasonConflictOwner {
		t.Fatalf("plan = %s %q, want hold %q", d.Action, d.Reason, ReasonConflictOwner)
	}
	if strings.HasPrefix(d.Reason, ReasonSettleFailed) {
		t.Fatalf("reason %q is settle-failed", d.Reason)
	}
}
