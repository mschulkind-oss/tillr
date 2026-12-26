package main

import (
	"reflect"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
)

func rootBool(v bool) *bool { return &v }

// rootSummary renders a result as "id kind state: path" lines, roots first, then loops.
func rootSummary(res RootBlockers) []string {
	var out []string
	for _, r := range res.Roots {
		out = append(out, r.ItemID+" "+r.Kind+" "+r.State+": "+strings.Join(r.Path, " > "))
	}
	for _, l := range res.Loops {
		out = append(out, "loop "+strings.Join(l.Members, ",")+": "+strings.Join(l.Path, " > "))
	}
	return out
}

func TestRootBlockersChainReportsItemAtEnd(t *testing.T) {
	snap := blockerSnapshot{
		Items: []blockerItem{
			{ID: "a", State: "in-queue"}, {ID: "b", State: "blocked"}, {ID: "c", State: "blocked"},
			{ID: "d", State: "blocked"}, {ID: "e", State: "in-queue"},
		},
		Edges: []blockerEdge{
			{ItemID: "a", BlockedBy: "b"}, {ItemID: "b", BlockedBy: "c"},
			{ItemID: "c", BlockedBy: "d"}, {ItemID: "d", BlockedBy: "e"},
		},
	}
	got := rootSummary(rootBlockers(snap, "a"))
	want := []string{"e root in-queue: a > b > c > d > e"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("chain roots = %q, want %q", got, want)
	}
}

func TestRootBlockersNestedSplitListsLeavesNotParents(t *testing.T) {
	snap := blockerSnapshot{
		Items: []blockerItem{
			{ID: "w", State: "in-queue"}, {ID: "p", State: "in-queue"},
			{ID: "pa", State: "in-queue"}, {ID: "pb", State: "in-queue"}, {ID: "pc", State: "in-queue"},
			{ID: "pa1", State: "in-queue"}, {ID: "pa2", State: "landed"},
		},
		Edges: []blockerEdge{{ItemID: "w", BlockedBy: "p"}},
		Splits: map[string]item.SplitStatement{
			"p": {Parts: []item.SplitPart{
				{Label: "a", ItemID: "pa", Required: rootBool(true)},
				{Label: "b", ItemID: "pb", Required: rootBool(true)},
				{Label: "c", ItemID: "pc", Required: rootBool(false)},
			}},
			"pa": {Parts: []item.SplitPart{
				{Label: "1", ItemID: "pa1", Required: rootBool(true)},
				{Label: "2", ItemID: "pa2", Required: rootBool(true)},
			}},
		},
	}
	got := rootSummary(rootBlockers(snap, "w"))
	want := []string{
		"pa1 split-leaf in-queue: w > p > pa > pa1",
		"pb split-leaf in-queue: w > p > pb",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("nested split roots = %q, want %q", got, want)
	}
}

func TestRootBlockersSplitWithSatisfiedPartsIsNotListed(t *testing.T) {
	snap := blockerSnapshot{
		Items: []blockerItem{{ID: "w", State: "in-queue"}, {ID: "p", State: "in-queue"}, {ID: "pa", State: "landed"}},
		Edges: []blockerEdge{{ItemID: "w", BlockedBy: "p"}},
		Splits: map[string]item.SplitStatement{
			"p": {Parts: []item.SplitPart{{Label: "a", ItemID: "pa", Required: rootBool(true)}}},
		},
	}
	if got := rootSummary(rootBlockers(snap, "w")); len(got) != 0 {
		t.Fatalf("split parent with satisfied parts listed %q, want none", got)
	}
}

func TestRootBlockersLoopIsReportedAndOtherRootsStillListed(t *testing.T) {
	snap := blockerSnapshot{
		Items: []blockerItem{
			{ID: "w", State: "in-queue"}, {ID: "x", State: "blocked"}, {ID: "y", State: "blocked"},
			{ID: "r", State: "in-queue"},
		},
		Edges: []blockerEdge{
			{ItemID: "w", BlockedBy: "x"}, {ItemID: "x", BlockedBy: "y"},
			{ItemID: "y", BlockedBy: "x"}, {ItemID: "x", BlockedBy: "r"},
		},
	}
	got := rootSummary(rootBlockers(snap, "w"))
	want := []string{"r root in-queue: w > x > r", "loop x,y: w > x"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("loop result = %q, want %q", got, want)
	}
}

func TestRootBlockersClosedBlockerIsRootUnlessFinding(t *testing.T) {
	open := blockerSnapshot{
		Items: []blockerItem{{ID: "w", State: "in-queue"}, {ID: "c", State: "closed"}},
		Edges: []blockerEdge{{ItemID: "w", BlockedBy: "c"}},
	}
	if got, want := rootSummary(rootBlockers(open, "w")), []string{"c root closed: w > c"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("closed blocker = %q, want %q", got, want)
	}
	withFinding := open
	withFinding.Items = []blockerItem{{ID: "w", State: "in-queue"}, {ID: "c", State: "closed", HasFinding: true}}
	if got := rootSummary(rootBlockers(withFinding, "w")); len(got) != 0 {
		t.Fatalf("closed blocker with verified finding listed %q, want none", got)
	}
}

func TestRootBlockersMissingItemIsRoot(t *testing.T) {
	snap := blockerSnapshot{
		Items: []blockerItem{{ID: "w", State: "in-queue"}},
		Edges: []blockerEdge{{ItemID: "w", BlockedBy: "ghost"}},
	}
	res := rootBlockers(snap, "w")
	if len(res.Roots) != 1 || res.Roots[0].Kind != "missing" || res.Roots[0].ItemID != "ghost" {
		t.Fatalf("missing blocker roots = %+v", res.Roots)
	}
}

func TestRootBlockersSharedRootUsesShortestPathThenSortedTie(t *testing.T) {
	snap := blockerSnapshot{
		Items: []blockerItem{
			{ID: "w", State: "in-queue"}, {ID: "a", State: "blocked"}, {ID: "b", State: "blocked"},
			{ID: "r", State: "in-queue"},
		},
		Edges: []blockerEdge{
			{ItemID: "w", BlockedBy: "b"}, {ItemID: "w", BlockedBy: "a"},
			{ItemID: "b", BlockedBy: "r"}, {ItemID: "a", BlockedBy: "r"},
		},
	}
	got := rootSummary(rootBlockers(snap, "w"))
	want := []string{"r root in-queue: w > a > r"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("shared root = %q, want %q", got, want)
	}
}

func TestRootBlockersIgnoresDerivedFromAndOptionalParts(t *testing.T) {
	snap := blockerSnapshot{
		Items: []blockerItem{{ID: "w", State: "in-queue"}, {ID: "d", State: "in-queue"}},
		Edges: []blockerEdge{{ItemID: "w", BlockedBy: "d", Kind: item.EdgeKindDerivedFrom}},
	}
	if got := rootSummary(rootBlockers(snap, "w")); len(got) != 0 {
		t.Fatalf("derived_from edge listed %q, want none", got)
	}
	if got := rootSummary(rootBlockers(blockerSnapshot{Items: []blockerItem{{ID: "w", State: "in-queue"}}}, "w")); len(got) != 0 {
		t.Fatalf("unblocked item listed %q, want none", got)
	}
}
