package drain

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

func TestDefinitionReplacementInvalidatesPlannedDispatch(t *testing.T) {
	f, l := passFixture(t, "item-a")
	plans, _, err := l.passPlans(context.Background(), l.cfg.Now())
	if err != nil {
		t.Fatal(err)
	}
	if plans[0].decision.Action != ActionDispatch {
		t.Fatalf("initial: %+v", plans[0])
	}
	s, err := store.Open(context.Background(), f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	d, err := definition.GitLean()
	if err != nil {
		t.Fatal(err)
	}
	d.States = append(d.States, "custom-ready")
	d.Ready = "custom-ready"
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := definition.Set(context.Background(), s, raw); err != nil {
		t.Fatal(err)
	}
	ok, _, err := l.applyPlan(context.Background(), plans[0], runGit(t, f.root, "rev-parse", TrunkRef), l.cfg.Now())
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("claimed dispatch planned under the replaced definition")
	}
}

func TestConflictAnswerUsesDefinitionBlockedState(t *testing.T) {
	f, l := designQuotaFixture(t)
	s, err := store.Open(context.Background(), f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	d := defaultDefinition()
	d.States = append(d.States, "waiting-for-answer")
	d.Transitions = append(d.Transitions,
		definition.Transition{From: "in-queue", To: "waiting-for-answer"},
		definition.Transition{From: "blocked", To: "waiting-for-answer"},
	)
	d.Blocked = "waiting-for-answer"
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := definition.Set(context.Background(), s, raw); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state=? WHERE item_id='item-a'`, d.Blocked)
		return err
	})
	got := mustPlan(t, l)[0].decision
	if got.Action != ActionDispatch || got.Seat != "design" || got.ConflictID != "conflict-a" {
		t.Fatalf("custom blocked state lost its conflict answer: %+v", got)
	}
	d.Completes, d.Prerequisites = "hook", nil
	d.Hooks = &definition.Hooks{Argv: []string{"hook"}, Names: []string{"complete-item"}}
	raw, err = json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := definition.Set(context.Background(), s, raw); err != nil {
		t.Fatal(err)
	}
	got = mustPlan(t, l)[0].decision
	if got.Action != ActionHold || got.Reason != ReasonBlocked {
		t.Fatalf("hook definition routed a landing conflict: %+v", got)
	}
}

func TestDocumentOnlyPrerequisiteFailsClosed(t *testing.T) {
	t.Parallel()
	d := defaultDefinition()
	d.Prerequisites = []string{definition.PrerequisiteDesignDocument}
	p := planner{Definition: &d}
	row := itemRow{ItemID: "item-a", DesignDoc: "docs/a.md"}
	if got := p.QuestionState(row); got.Reason != ReasonDesignDocMissing {
		t.Fatalf("absence of a reader admitted unchecked document: %+v", got)
	}
}

func TestLandingHoldsRequireLandingDefinition(t *testing.T) {
	t.Parallel()
	d, err := definition.GitLean()
	if err != nil {
		t.Fatal(err)
	}
	if holdEnabled(d, ReasonNoFence+": detail") {
		t.Error("default Git definition enables the legacy fence prerequisite")
	}
	d.Prerequisites = append(d.Prerequisites, definition.PrerequisiteFence, definition.PrerequisiteDesignDocument)
	for reason := range landingHolds {
		if !holdEnabled(d, reason+": detail") {
			t.Errorf("Git definition lost %s", reason)
		}
	}
	d.Completes = "hook"
	for reason := range landingHolds {
		if holdEnabled(d, reason+": detail") {
			t.Errorf("hook definition permits %s", reason)
		}
	}
	d.Completes, d.Prerequisites = "landing", nil
	for _, reason := range []string{ReasonNoFence, ReasonTrunkPathDirty, ReasonQuestionOpen, ReasonQuestionsUnknown, ReasonDesignDocMissing, "design-under-comment", ReasonTriageNoBlock} {
		if holdEnabled(d, reason) {
			t.Errorf("unselected prerequisite permits %s", reason)
		}
	}
}

func TestPendingLandingHoldsAreDefinitionScoped(t *testing.T) {
	t.Parallel()
	d, err := definition.GitLean()
	if err != nil {
		t.Fatal(err)
	}
	d.Completes, d.Prerequisites = "hook", nil
	original := &pendingWork{RepairHold: &repairHold{}, GateStall: &gateStallHold{}, RedCapHold: &redCapHold{}, DirtyHold: &dirtyHold{}, Gated: true}
	got := definitionWork(d, original)
	if got.RepairHold != nil || got.GateStall != nil || got.RedCapHold != nil || got.DirtyHold != nil || got.Gated {
		t.Fatalf("landing holds retained: %+v", got)
	}
	if original.RepairHold == nil || original.DirtyHold == nil || !original.Gated {
		t.Fatal("mutated pending work")
	}
}

func TestDurableLandingHoldRejectsHookDefinition(t *testing.T) {
	f, l := passFixture(t, "item-a")
	s, err := store.Open(context.Background(), f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	d, err := definition.GitLean()
	if err != nil {
		t.Fatal(err)
	}
	d.Name, d.Completes = "findings", "hook"
	d.Hooks = &definition.Hooks{Argv: []string{"hook"}, Names: []string{"complete-item"}}
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := definition.Set(context.Background(), s, raw); err != nil {
		t.Fatal(err)
	}
	for reason := range landingHolds {
		err := l.holdItemFault(context.Background(), Candidate{ItemID: "item-a"}, reason, "incompatible path")
		if err == nil || !strings.Contains(err.Error(), "does not enable hold") {
			t.Fatalf("%s: %v", reason, err)
		}
		err = s.WriteTx(context.Background(), func(tx *store.Tx) error {
			return recordDirtyDecision(tx, Decision{ItemID: "item-a", Action: ActionHold, Reason: reason}, time.Unix(0, 0))
		})
		if err == nil || !strings.Contains(err.Error(), "does not enable hold") {
			t.Fatalf("decision %s: %v", reason, err)
		}
	}
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		holds, err := ReadItemFaults(r)
		if len(holds) != 0 {
			t.Fatalf("disabled holds persisted: %+v", holds)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
