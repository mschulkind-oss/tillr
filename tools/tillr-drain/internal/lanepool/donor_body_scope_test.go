package lanepool

import (
	"context"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// bulletBlock is an item directive indented inside a roadmap bullet, the scope that
// item.DefinitionBodyContent isolates for one item.
func bulletBlock(id, body string) string {
	return "- **Title of " + id + "**\n  <!-- tillr: item id=\"" + id + "\" paths=\"tools/\" -->\n  " + body + "\n"
}

// TestDonorBodySourcePresentAtBothCommits covers a body source that exists at donorBase
// and tip: adding the item's own block is a trigger, while editing only a sibling's
// bullet outside the item's definition scope is not.
func TestDonorBodySourcePresentAtBothCommits(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("item block added", func(t *testing.T) {
		t.Parallel()
		root := donorFixtureRepo(t)
		base := donorCommit(t, root, "plan.md", bulletBlock("item-sibling", "Sibling v1."), "base has only a sibling")
		tip := donorCommit(t, root, "plan.md", bulletBlock("item-sibling", "Sibling v1.")+bulletBlock(donorItemID, "Donor v1."), "trunk adds the item block")
		withDonorStore(t, "plan.md", func(r *store.Reader) error {
			ok, err := DonorPredatesTrunkUpdate(ctx, r, root, base, base, tip, donorItemID)
			if err != nil || !ok {
				t.Errorf("item block added between commits: got (%v, %v), want (true, nil)", ok, err)
			}
			return nil
		})
	})

	t.Run("sibling-only edit outside item scope", func(t *testing.T) {
		t.Parallel()
		root := donorFixtureRepo(t)
		base := donorCommit(t, root, "plan.md", bulletBlock(donorItemID, "Donor v1.")+bulletBlock("item-sibling", "Sibling v1."), "base carries both items")
		tip := donorCommit(t, root, "plan.md", bulletBlock(donorItemID, "Donor v1.")+bulletBlock("item-sibling", "Sibling v2."), "trunk edits only the sibling")
		withDonorStore(t, "plan.md", func(r *store.Reader) error {
			ok, err := DonorPredatesTrunkUpdate(ctx, r, root, base, base, tip, donorItemID)
			if err != nil || ok {
				t.Errorf("sibling-only edit: got (%v, %v), want (false, nil)", ok, err)
			}
			return nil
		})
	})
}
