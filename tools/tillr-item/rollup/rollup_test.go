package rollup

import "testing"

func TestRollUpDesignCountsLandedDrainingAndWaiting(t *testing.T) {
	design := "docs/design/gaps.md"
	mk := func(id, state string) Item {
		return Item{ItemID: "item-gaps-" + id, State: state, DesignDoc: design}
	}
	items := []Item{
		mk("t1", "landed"), mk("t2", "landed"), mk("t3", "running"), mk("t4", "blocked"), mk("t5", "blocked"), mk("t6", "closed"),
		{ItemID: "item-design-design-gaps", State: "blocked", DesignDoc: design},
		{ItemID: "item-other-t1", State: "landed", DesignDoc: design},
		{ItemID: "item-gaps-t9", State: "ready", DesignDoc: "docs/design/other.md"},
	}
	asks := map[string][]Question{
		"item-gaps-t4": {{Ref: design + "#OQ-2"}},
		"item-gaps-t5": {{Ref: design + "#OQ-1"}, {Ref: design + "#OQ-3"}},
	}
	got := Up(design, items, func(it Item) []Question { return asks[it.ItemID] })
	if got.Total != 5 || got.Landed != 2 || got.Draining != 1 || got.Waiting != 2 {
		t.Fatalf("counts = %+v", got)
	}
	want := "2/5 landed, 1 draining (t3), 2 waiting on questions (t4 -> OQ-2, t5 -> OQ-1, OQ-3)"
	if s := got.Summary(); s != want {
		t.Fatalf("summary = %q, want %q", s, want)
	}
	if !got.Partly() {
		t.Fatal("a design with unfinished tasks is partly built")
	}
}

func TestRollUpDesignOmitsZeroClausesAndIsNotPartlyWhenAllLanded(t *testing.T) {
	design := "docs/design/gaps.md"
	items := []Item{{ItemID: "item-gaps-t1", State: "landed", DesignDoc: design}}
	got := Up(design, items, nil)
	if got.Summary() != "1/1 landed" || got.Partly() {
		t.Fatalf("got %q partly=%v", got.Summary(), got.Partly())
	}
	if empty := Up(design, nil, nil); empty.Total != 0 || empty.Partly() {
		t.Fatalf("empty = %+v", empty)
	}
}
