package intake

import (
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-bridge/contract"
)

func TestProjectTransitionFromCommittedRoute(t *testing.T) {
	base := LifecycleFact{Route: TriageRouteCanonicalBug, ItemID: "item-bug", ItemState: "in-queue"}
	cases := []struct {
		name   string
		fact   LifecycleFact
		status string
		want   string
	}{
		{"triaged", base, contract.StatusTriaged, ""},
		{"in progress", func() LifecycleFact { f := base; f.ItemState = "in-progress"; return f }(), contract.StatusInProgress, ""},
		{"needs info", func() LifecycleFact { f := base; f.ItemState = "blocked"; f.Question = "Which port?"; return f }(), contract.StatusNeedsInfo, "Which port?"},
		{"resolved", func() LifecycleFact { f := base; f.ItemState = "landed"; f.LandedCommit = "abc123"; return f }(), contract.StatusResolved, "abc123"},
		{"no change is wontfix", func() LifecycleFact {
			f := base
			f.ItemState = "closed"
			f.CloseReason = "no_change: already correct"
			return f
		}(), contract.StatusWontfix, "already correct"},
		{"duplicate", LifecycleFact{Route: TriageRouteDuplicate}, contract.StatusWontfix, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ProjectTransition(tc.fact)
			if err != nil {
				t.Fatal(err)
			}
			if got.Status != tc.status {
				t.Fatalf("status = %q, want %q", got.Status, tc.status)
			}
			if tc.want != "" && !strings.Contains(got.Comment+got.CommitSHA, tc.want) {
				t.Fatalf("evidence = %q / %q, want %q", got.Comment, got.CommitSHA, tc.want)
			}
		})
	}
}

func TestProjectTransitionRequiresCommittedRouteAndLandingEvidence(t *testing.T) {
	if _, err := ProjectTransition(LifecycleFact{ItemState: "in-progress"}); err == nil || !strings.Contains(err.Error(), "triage-route-required") {
		t.Fatalf("missing route error = %v", err)
	}
	if _, err := ProjectTransition(LifecycleFact{Route: TriageRouteCanonicalBug, ItemState: "landed"}); err == nil || !strings.Contains(err.Error(), "missing-commit-sha") {
		t.Fatalf("missing commit error = %v", err)
	}
	if _, err := ProjectTransition(LifecycleFact{Route: TriageRouteNeedsInfo}); err == nil || !strings.Contains(err.Error(), "question-required") {
		t.Fatalf("missing question error = %v", err)
	}
}
