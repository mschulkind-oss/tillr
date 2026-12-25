package planner

import (
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/runrecovery"
)

// A worker session that predates a mechanic retry_with_brief settlement must not be
// resumed: the mechanic's diagnosis is written for a fresh read of the brief.
func TestMechanicRetryWithBriefBlocksResumeOfPreMechanicSession(t *testing.T) {
	p := &Planner{breakerTriages: map[string]BreakerTriage{
		"item-a": {Attempt: 3, Disposition: runrecovery.StateRetryWithBrief, Diagnosis: "rebuild from trunk"},
	}}
	cases := []struct {
		name    string
		attempt int
		want    bool
	}{
		{"session from the triaged attempt", 3, true},
		{"session from an earlier attempt", 2, true},
		{"session from the retry attempt", 4, false},
		{"session from a later attempt", 5, false},
		{"unknown attempt is treated as pre-mechanic", 0, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := p.MechanicResetSince("item-a", tc.attempt); got != tc.want {
				t.Fatalf("MechanicResetSince(attempt=%d) = %v, want %v", tc.attempt, got, tc.want)
			}
		})
	}
	if p.MechanicResetSince("item-b", 1) {
		t.Fatal("an item with no mechanic settlement must not block resume")
	}
	escalated := &Planner{breakerTriages: map[string]BreakerTriage{
		"item-a": {Attempt: 3, Disposition: runrecovery.StateEscalateWhale},
	}}
	if escalated.MechanicResetSince("item-a", 1) {
		t.Fatal("only a retry_with_brief settlement blocks resume")
	}
}
