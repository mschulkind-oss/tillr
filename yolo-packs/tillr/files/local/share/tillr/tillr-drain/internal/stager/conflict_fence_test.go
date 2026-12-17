package stager

import (
	"reflect"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
)

// TestBlockConflictPathsPermitsGoverningDocsAndCompanionPlans pins the conflict-answer
// fence: the item's design document, each design document conflict.json names (for any
// obstacle kind), and each governing document's companion plan are writable.
func TestBlockConflictPathsPermitsGoverningDocsAndCompanionPlans(t *testing.T) {
	t.Parallel()

	recorded := StagedItem{ItemID: "item-g", BodyRef: "briefs/item-g.md", DesignDoc: "docs/design/lineage.md"}
	c := item.Conflict{
		ConflictID: "c-g",
		ItemID:     "item-g",
		BodyRef:    "briefs/item-g.md",
		WaitingOn:  "design",
		Status:     "raised",
		Text:       "OBSTACLE: build\nCRITERIA: c1\nEVIDENCE: docs/design/governing.md names the decision\n",
	}
	got := BlockConflictPaths(recorded, c)
	want := []string{
		"briefs/item-g.md",
		"docs/design/lineage.md",
		"docs/design/governing.md",
		"docs/design/lineage-plan.md",
		"docs/design/governing-plan.md",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("BlockConflictPaths = %v, want %v", got, want)
	}
}

// TestBlockConflictPathsPermitsCitedDecisionSources pins that a cited decision's source
// document (its fragment dropped) is a governing document the answer may write, with its
// companion plan, under the nested docs/ prefix it names.
func TestBlockConflictPathsPermitsCitedDecisionSources(t *testing.T) {
	t.Parallel()

	c := item.Conflict{
		ConflictID: "c-cited",
		BodyRef:    "wharf/docs/design/item.md",
		WaitingOn:  "design",
		Status:     "raised",
		Text:       "OBSTACLE: build\nCRITERIA: c1\nEVIDENCE: nothing named\n",
		CitedDecisions: []item.CitedDecision{
			{ID: "D-X1", Authority: "designer", Source: "wharf/docs/reference/cited.md#decision-ledger"},
		},
	}
	got := BlockConflictPaths(StagedItem{}, c)
	want := []string{
		"wharf/docs/design/item.md",
		"wharf/docs/reference/cited.md",
		"wharf/docs/reference/cited-plan.md",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("BlockConflictPaths = %v, want %v", got, want)
	}
}
