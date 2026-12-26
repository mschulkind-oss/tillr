package admission

import "testing"

func TestDecideCreatesWhenNothingIsOpen(t *testing.T) {
	got := Decide(Input{FaultedItem: "item-a", Key: "drain-hold:x:1"})
	if got.Outcome != Create || got.Key != "drain-hold:x:1" || got.ItemID != "" {
		t.Fatalf("got %+v, want create under the cause key", got)
	}
}

func TestDecideJoinsOpenInvestigationWithSameKey(t *testing.T) {
	got := Decide(Input{FaultedItem: "item-b", Key: "k", Open: []Open{{ItemID: "defect-1", Key: "k"}}})
	if got.Outcome != Join || got.ItemID != "defect-1" || got.Key != "k" {
		t.Fatalf("got %+v, want join defect-1", got)
	}
}

func TestDecideAlreadyLinkedWhenClearingItemIsOpen(t *testing.T) {
	got := Decide(Input{FaultedItem: "item-a", Key: "k", Linked: "defect-1", Open: []Open{{ItemID: "defect-1", Key: "k"}}})
	if got.Outcome != AlreadyLinked || got.ItemID != "defect-1" {
		t.Fatalf("got %+v, want already linked to defect-1", got)
	}
}

func TestDecideFallsBackToPerItemKeyOnCycle(t *testing.T) {
	cycle := func(id string) bool { return id == "defect-1" }
	got := Decide(Input{FaultedItem: "item-a", Key: "k", Open: []Open{{ItemID: "defect-1", Key: "k"}}, WouldCycle: cycle})
	if got.Outcome != Create || got.Key != "k:item-a" {
		t.Fatalf("got %+v, want create under per-item key k:item-a", got)
	}
	// A later fault on the same item joins the per-item investigation it already has.
	got = Decide(Input{FaultedItem: "item-a", Key: "k", Open: []Open{{ItemID: "defect-1", Key: "k"}, {ItemID: "defect-2", Key: "k:item-a"}}, WouldCycle: cycle})
	if got.Outcome != Join || got.ItemID != "defect-2" || got.Key != "k:item-a" {
		t.Fatalf("got %+v, want join defect-2 under per-item key", got)
	}
}

func TestRoutingSendsNonDrainSourceToMechanic(t *testing.T) {
	got := Routing(RouteInput{HasDrainSource: false})
	if got.Seat != SeatMechanic {
		t.Fatalf("seat %q, want mechanic", got.Seat)
	}
}

func TestRoutingSendsSelfFaultToDesign(t *testing.T) {
	if got := Routing(RouteInput{HasDrainSource: true, SelfFault: true}); got.Seat != SeatDesign {
		t.Fatalf("seat %q, want design", got.Seat)
	}
}

func TestRoutingSendsThirdReturnToDesignCitingPrevious(t *testing.T) {
	if got := Routing(RouteInput{HasDrainSource: true, Prior: []string{"defect-1"}}); got.Seat != SeatBuild {
		t.Fatalf("second investigation seat %q, want build", got.Seat)
	}
	got := Routing(RouteInput{HasDrainSource: true, Prior: []string{"defect-1", "defect-2"}})
	if got.Seat != SeatDesign || got.Citing != "defect-2" {
		t.Fatalf("third investigation %+v, want design citing defect-2", got)
	}
}

func TestRoutingStaleBaseGoesToMechanicCitingPreviousReturn(t *testing.T) {
	first := Routing(RouteInput{HasDrainSource: true, StaleBase: true})
	if first.Seat != SeatMechanic || first.Citing != "" {
		t.Fatalf("first stale-base investigation %+v, want mechanic citing nothing", first)
	}
	second := Routing(RouteInput{HasDrainSource: true, StaleBase: true, Prior: []string{"defect-1"}})
	if second.Seat != SeatMechanic || second.Citing != "defect-1" {
		t.Fatalf("returning stale-base investigation %+v, want mechanic citing defect-1", second)
	}
}

func TestRoutingStaleBaseThirdReturnGoesToDesign(t *testing.T) {
	// Without a drain source the stale-base return still reaches design on the third attempt.
	got := Routing(RouteInput{HasDrainSource: false, StaleBase: true, Prior: []string{"defect-1", "defect-2"}})
	if got.Seat != SeatDesign || got.Citing != "defect-2" {
		t.Fatalf("third stale-base investigation %+v, want design citing defect-2", got)
	}
}

func TestRoutingNonStaleReturnCitesPreviousInvestigation(t *testing.T) {
	got := Routing(RouteInput{HasDrainSource: true, Prior: []string{"defect-1"}})
	if got.Seat != SeatBuild || got.Citing != "defect-1" {
		t.Fatalf("second routine investigation %+v, want build citing defect-1", got)
	}
}
