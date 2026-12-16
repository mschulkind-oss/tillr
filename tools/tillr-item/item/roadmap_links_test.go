package item_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func readRoadmapLinksForTest(t *testing.T, s *store.Store) map[string][]string {
	t.Helper()
	var links map[string][]string
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var err error
		links, err = item.ReadRoadmapLinks(r)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return links
}

// Sync projects only active parent-to-child links between synced roadmaps: fenced, parked,
// excluded, reference-titled, external, missing, self, and non-roadmap targets are dropped,
// and cycles are stored as-is for the planner to terminate on.
func TestSyncProjectsActiveRoadmapLinks(t *testing.T) {
	s := syncStore(t)
	runSync(t, s, "",
		doc("docs/program/roadmap.md", "## Next\n[Mid](../mid/roadmap.md)\n[Mid again](../mid/roadmap.md?tab=1)\n[Self](roadmap.md)\n[Web](https://example.com/docs/x/roadmap.md)\n[Gone](../gone/roadmap.md)\n[Doc](../mid/design.md)\n[Ref](../mid/roadmap.md \"reference\")\n## Icebox\n[Parked](../parked/roadmap.md)\n```\n[Fenced](../fenced/roadmap.md)\n```\n"),
		doc("docs/mid/roadmap.md", "## Next\n[Leaf](../leaf/roadmap.md)\n[Back](../program/roadmap.md)\n"),
		doc("docs/leaf/roadmap.md", "## Next\n"),
		doc("docs/parked/roadmap.md", "## Next\n"),
		doc("docs/fenced/roadmap.md", "## Next\n"),
		doc("docs/mid/design.md", "## Next\n"),
	)
	want := map[string][]string{
		"docs/mid/roadmap.md":     {"docs/leaf/roadmap.md", "docs/program/roadmap.md"},
		"docs/program/roadmap.md": {"docs/mid/roadmap.md"},
	}
	if got := readRoadmapLinksForTest(t, s); !reflect.DeepEqual(got, want) {
		t.Fatalf("roadmap links = %v, want %v", got, want)
	}
}

// A resync that removes a link deletes its stored row, so stale edges never survive a sync.
func TestSyncDropsStaleRoadmapLinks(t *testing.T) {
	s := syncStore(t)
	runSync(t, s, "",
		doc("docs/a/roadmap.md", "## Next\n[B](../b/roadmap.md)\n"),
		doc("docs/b/roadmap.md", "## Next\n"),
	)
	if got := readRoadmapLinksForTest(t, s); len(got["docs/a/roadmap.md"]) != 1 {
		t.Fatalf("first sync links = %v, want one child", got)
	}
	runSync(t, s, "",
		doc("docs/a/roadmap.md", "## Next\n"),
		doc("docs/b/roadmap.md", "## Next\n"),
	)
	if got := readRoadmapLinksForTest(t, s); len(got) != 0 {
		t.Fatalf("resync kept stale links %v", got)
	}
}

// A partial sync without selected roadmaps leaves the stored link set untouched.
func TestPartialSyncWithoutRoadmapsKeepsRoadmapLinks(t *testing.T) {
	s := syncStore(t)
	runSync(t, s, "",
		doc("docs/a/roadmap.md", "## Next\n[B](../b/roadmap.md)\n"),
		doc("docs/b/roadmap.md", "## Next\n"),
	)
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.Sync(context.Background(), tx.Reader(), tx, item.SyncInput{
			Partial: true, Documents: []item.SyncDocument{doc("docs/a/roadmap.md", "## Next\n")}, At: syncAt,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := readRoadmapLinksForTest(t, s); len(got["docs/a/roadmap.md"]) != 1 {
		t.Fatalf("partial sync changed links to %v", got)
	}
}
