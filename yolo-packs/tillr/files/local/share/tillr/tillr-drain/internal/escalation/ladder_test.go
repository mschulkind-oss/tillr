package escalation

import (
	"slices"
	"testing"

	tillrescalation "github.com/mschulkind-oss/tillr/escalation"
)

func gitLandingLadder() tillrescalation.CompiledLadder {
	return tillrescalation.CompiledLadder{
		Name:          "default",
		Rungs:         []string{"worker", "designer", "whale", "owner"},
		OptionalRungs: []string{"whale"},
		DirectToOwner: []string{"access", "owner"},
	}
}

func TestLadderPathSkipsInactiveOptionalRung(t *testing.T) {
	got := LadderPath(gitLandingLadder(), "", map[string]bool{})
	want := []string{"worker", "designer", "owner"}
	if !slices.Equal(got, want) {
		t.Fatalf("inactive whale: path = %v, want %v", got, want)
	}
}

func TestLadderPathKeepsActiveOptionalRung(t *testing.T) {
	got := LadderPath(gitLandingLadder(), "", map[string]bool{"whale": true})
	want := []string{"worker", "designer", "whale", "owner"}
	if !slices.Equal(got, want) {
		t.Fatalf("active whale: path = %v, want %v", got, want)
	}
}

func TestLadderPathDirectToOwnerSkipsEveryRung(t *testing.T) {
	got := LadderPath(gitLandingLadder(), "access", map[string]bool{"whale": true})
	if !slices.Equal(got, []string{Owner}) {
		t.Fatalf("direct_to_owner access: path = %v, want [owner]", got)
	}
}

func TestLadderPathUnlistedKindWalksTheLadder(t *testing.T) {
	got := LadderPath(gitLandingLadder(), "conflict", map[string]bool{})
	if !slices.Equal(got, []string{"worker", "designer", "owner"}) {
		t.Fatalf("unlisted kind: path = %v, want the ordinary walk", got)
	}
}

func TestLadderPathCustomChartLadderEndsAtOwner(t *testing.T) {
	chart := tillrescalation.CompiledLadder{Rungs: []string{"worker", "reviewer", "owner"}}
	got := LadderPath(chart, "", nil)
	if !slices.Equal(got, []string{"worker", "reviewer", "owner"}) {
		t.Fatalf("chart ladder: path = %v, want worker -> reviewer -> owner", got)
	}
}

func TestLadderPathAppendsMissingOwnerTerminal(t *testing.T) {
	bare := tillrescalation.CompiledLadder{Rungs: []string{"worker", "reviewer"}}
	got := LadderPath(bare, "", nil)
	if !slices.Equal(got, []string{"worker", "reviewer", "owner"}) {
		t.Fatalf("ladder without owner: path = %v, want owner appended", got)
	}
}
