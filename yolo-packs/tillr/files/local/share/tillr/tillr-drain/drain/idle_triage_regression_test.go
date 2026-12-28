package drain

import (
	"context"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
)

func TestIdleSnapshotKeepsUnchangedEligibleTriageEpisode(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-a")
	rules := triageTestRules()
	l := setupTriageLoop(t, f, &triageSteps{}, rules)
	l.cfg.ExitWhenDrained = false
	at := triageTestBaseNow.Add(1)
	emitTriageFactAndEvaluate(t, f, rules, triageTestEventKind, "still-open", at)
	l.profilePolicies = nil
	l.cfg.Policy.Seats[item.SeatTriage] = "pi-scout"

	l.setIdleState(l.captureIdleState(context.Background(), []Decision{{Action: ActionHold, Reason: ReasonBlocked}}, at))
	if l.idleState == nil {
		t.Fatal("eligible triage episode prevented idle snapshot")
	}
	if l.idleState.triagePending == "" {
		t.Fatal("idle snapshot did not record the unchanged eligible triage episode")
	}
	if !l.idleUnchanged(context.Background(), at) {
		t.Fatal("unchanged eligible triage episode invalidated the idle snapshot")
	}

	emitTriageFactAndEvaluate(t, f, rules, triageTestEventKind, "new-open", at.Add(1))
	if l.idleUnchanged(context.Background(), at.Add(1)) {
		t.Fatal("new triage episode did not wake the idle loop")
	}
}
