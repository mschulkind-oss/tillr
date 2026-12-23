package main

import (
	"testing"

	"github.com/mschulkind-oss/tillr-drain/drain"
)

// The label appends the milestone in brackets, with internal whitespace collapsed, and an
// empty milestone leaves the label exactly as before.
func TestWhyRowLabelAppendsRoadmapMilestone(t *testing.T) {
	cases := []struct {
		name string
		row  drain.WhyRow
		want string
	}{
		{"title and milestone", drain.WhyRow{ItemID: "item-a", Title: "Alpha", RoadmapMilestone: "M1"}, "item-a (Alpha) [M1]"},
		{"collapsed milestone", drain.WhyRow{ItemID: "item-b", Title: "Beta", RoadmapMilestone: "  Release   2 "}, "item-b (Beta) [Release 2]"},
		{"no title", drain.WhyRow{ItemID: "item-c", RoadmapMilestone: "M2"}, "item-c [M2]"},
		{"no milestone unchanged", drain.WhyRow{ItemID: "item-d", Title: "Delta"}, "item-d (Delta)"},
		{"split part with milestone", drain.WhyRow{ItemID: "item-e", Title: "Echo", RoadmapMilestone: "M3", SplitPart: &drain.WhySplitPart{PartLabel: "a"}}, "item-e (Echo · part a) [M3]"},
	}
	for _, tc := range cases {
		if got := whyRowLabel(tc.row); got != tc.want {
			t.Errorf("%s: whyRowLabel = %q, want %q", tc.name, got, tc.want)
		}
	}
}
