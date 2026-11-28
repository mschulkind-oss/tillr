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
	// c is the earliest place after a; d blocks b and c, e blocks d (transitive).
	got := Promote(items("a", "b", "c", "d", "e"), map[string][]string{"b": {"d"}, "c": {"d"}, "d": {"e"}})
	want := []string{"a", "e", "d", "b", "c"}
	if !reflect.DeepEqual(got.Order, want) {
		t.Fatalf("order = %v, want %v", got.Order, want)
	}
}

func TestBlockerPromotionIgnoresFinished(t *testing.T) {
	in := items("a", "b", "c")
	in[1].Finished = true
	got := Promote(in, map[string][]string{"b": {"c"}})
	if !reflect.DeepEqual(got.Order, []string{"a", "b", "c"}) {
		t.Fatalf("order = %v", got.Order)
	}
}

func TestInheritedExpressFollowsTheWait(t *testing.T) {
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
