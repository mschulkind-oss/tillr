package dispatchorder

import (
	"reflect"
	"testing"
)

func items(ids ...string) []Item {
	out := make([]Item, len(ids))
	for i, id := range ids {
		out[i] = Item{ID: id}
	}
	return out
}

func TestBlockerPromotionPlacesBlockerAheadOfWaiters(t *testing.T) {
	t.Parallel()
	// c is the earliest place after a; d blocks b and c, e blocks d (transitive).
	got := Promote(items("a", "b", "c", "d", "e"), map[string][]string{"b": {"d"}, "c": {"d"}, "d": {"e"}})
	want := []string{"a", "e", "d", "b", "c"}
	if !reflect.DeepEqual(got.Order, want) {
		t.Fatalf("order = %v, want %v", got.Order, want)
	}
}

func TestBlockerPromotionIgnoresFinished(t *testing.T) {
	t.Parallel()
	in := items("a", "b", "c")
	in[1].Finished = true
	got := Promote(in, map[string][]string{"b": {"c"}})
	if !reflect.DeepEqual(got.Order, []string{"a", "b", "c"}) {
		t.Fatalf("order = %v", got.Order)
	}
}

func TestInheritedExpressFollowsTheWait(t *testing.T) {
	t.Parallel()
	in := items("a", "b", "c")
	in[0].Express = true
	waits := map[string][]string{"a": {"c"}}
	got := Promote(in, waits)
	if !got.Express["c"] || got.Express["b"] {
		t.Fatalf("express = %v", got.Express)
	}
	in[0].Finished = true
	if Promote(in, waits).Express["c"] {
		t.Fatal("express kept after waiter finished")
	}
}

func TestWaitCycleOrderInheritsNothing(t *testing.T) {
	t.Parallel()
	in := items("a", "b", "c")
	in[1].Express = true
	got := Promote(in, map[string][]string{"b": {"c"}, "c": {"b"}})
	if !reflect.DeepEqual(got.Order, []string{"a", "b", "c"}) {
		t.Fatalf("order = %v", got.Order)
	}
	if got.Express["c"] {
		t.Fatal("cycle member inherited express")
	}
	// A blocker outside the cycle still inherits from both.
	got = Promote(items("a", "b", "c", "z"), map[string][]string{"b": {"c", "z"}, "c": {"b"}})
	if got.Order[0] != "a" || got.Order[1] != "z" {
		t.Fatalf("order = %v", got.Order)
	}
}

func TestConflictReturnRanksAheadOfOrdinaryBehindExpressAndBlockers(t *testing.T) {
	t.Parallel()
	in := []Item{
		{ID: "ord-1"},
		{ID: "exp-1", Express: true},
		{ID: "ord-2"},
		{ID: "cfix-1", ConflictReturn: true},
		{ID: "blocker-1"},
		{ID: "cfix-2", ConflictReturn: true},
	}
	waits := map[string][]string{"ord-2": {"blocker-1"}}
	got := Promote(in, waits)
	want := []string{"exp-1", "blocker-1", "cfix-1", "cfix-2", "ord-1", "ord-2"}
	if !reflect.DeepEqual(got.Order, want) {
		t.Fatalf("order = %v, want %v", got.Order, want)
	}
}

func TestFinishedConflictReturnIsNotPromoted(t *testing.T) {
	t.Parallel()
	in := []Item{
		{ID: "ord-1"},
		{ID: "cfix-done", ConflictReturn: true, Finished: true},
	}
	got := Promote(in, nil)
	want := []string{"ord-1", "cfix-done"}
	if !reflect.DeepEqual(got.Order, want) {
		t.Fatalf("order = %v, want %v", got.Order, want)
	}
}

func TestReadyLaterStepOutranksUnstartedFirstStepWithinClass(t *testing.T) {
	t.Parallel()
	in := []Item{
		{ID: "ord-unstarted-1", Class: ClassOrdinary, ReadyStep: StepUnstarted},
		{ID: "ord-work-1", Class: ClassOrdinary, ReadyStep: StepWork},
		{ID: "exp-unstarted-1", Class: ClassExpress, Express: true, ReadyStep: StepUnstarted},
		{ID: "ord-verify-1", Class: ClassOrdinary, ReadyStep: StepVerify},
		{ID: "exp-work-1", Class: ClassExpress, Express: true, ReadyStep: StepWork},
		{ID: "rewrite-1", Class: ClassRewrite, ReadyStep: StepUnstarted},
		{ID: "exp-verify-1", Class: ClassExpress, Express: true, ReadyStep: StepVerify},
		{ID: "fixer-1", Class: ClassFixer, ReadyStep: StepUnstarted},
		{ID: "ord-verify-done", Class: ClassOrdinary, Finished: true, ReadyStep: StepVerify},
	}
	got := Promote(in, nil)
	want := []string{
		"fixer-1",
		"rewrite-1",
		"exp-verify-1",
		"exp-work-1",
		"exp-unstarted-1",
		"ord-verify-1",
		"ord-work-1",
		"ord-unstarted-1",
		"ord-verify-done",
	}
	if !reflect.DeepEqual(got.Order, want) {
		t.Fatalf("order = %v, want %v", got.Order, want)
	}
}

func TestReadyLaterStepBlockerPromotionAndCycle(t *testing.T) {
	t.Parallel()
	in := []Item{
		{ID: "ord-unstarted-waiter", Class: ClassOrdinary, ReadyStep: StepUnstarted},
		{ID: "ord-work-waiter", Class: ClassOrdinary, ReadyStep: StepWork},
		{ID: "ord-verify-waiter", Class: ClassOrdinary, ReadyStep: StepVerify},
		{ID: "ord-unstarted-blocker-of-unstarted", Class: ClassOrdinary, ReadyStep: StepUnstarted},
		{ID: "ord-work-blocker-of-work", Class: ClassOrdinary, ReadyStep: StepWork},
		{ID: "ord-unstarted-blocker-of-verify", Class: ClassOrdinary, ReadyStep: StepUnstarted},
	}
	waits := map[string][]string{
		"ord-unstarted-waiter": {"ord-unstarted-blocker-of-unstarted"},
		"ord-work-waiter":      {"ord-work-blocker-of-work"},
		"ord-verify-waiter":    {"ord-unstarted-blocker-of-verify"},
	}
	got := Promote(in, waits)
	want := []string{
		"ord-unstarted-blocker-of-verify",
		"ord-verify-waiter",
		"ord-work-blocker-of-work",
		"ord-work-waiter",
		"ord-unstarted-blocker-of-unstarted",
		"ord-unstarted-waiter",
	}
	if !reflect.DeepEqual(got.Order, want) {
		t.Fatalf("order = %v, want %v", got.Order, want)
	}

	// Cycle between ready steps inherits nothing and keeps stored order.
	cycleIn := []Item{
		{ID: "w1", ReadyStep: StepWork},
		{ID: "w2", ReadyStep: StepWork},
	}
	cycleGot := Promote(cycleIn, map[string][]string{"w1": {"w2"}, "w2": {"w1"}})
	if !reflect.DeepEqual(cycleGot.Order, []string{"w1", "w2"}) {
		t.Fatalf("cycle order = %v, want [w1 w2]", cycleGot.Order)
	}
}
