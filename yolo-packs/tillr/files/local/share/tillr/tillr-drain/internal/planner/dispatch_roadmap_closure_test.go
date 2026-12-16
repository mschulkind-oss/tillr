package planner

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/runtimeconfig"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestExpandDispatchRoadmapSetFollowsChildLinks(t *testing.T) {
	t.Parallel()
	links := map[string][]string{
		"parent":  {"child"},
		"child":   {"grandchild"},
		"loopA":   {"loopB"},
		"loopB":   {"loopA", "loopB"},
		"unrelat": {"nowhere"},
	}
	if got := ExpandDispatchRoadmapSet(nil, links); got != nil {
		t.Fatalf("no roots expanded to %v, want nil", got)
	}
	want := map[string]bool{"parent": true, "child": true, "grandchild": true}
	if got := ExpandDispatchRoadmapSet([]string{"parent"}, links); !reflect.DeepEqual(got, want) {
		t.Fatalf("parent closure = %v, want %v", got, want)
	}
	if got := ExpandDispatchRoadmapSet([]string{"loopA"}, links); !reflect.DeepEqual(got, map[string]bool{"loopA": true, "loopB": true}) {
		t.Fatalf("cycle closure = %v", got)
	}
}

// Focus on a parent admits open items from its linked child and grandchild roadmaps and from
// their item-level closure, while an unlinked roadmap stays paused and a cycle back to the parent
// terminates.
func TestRoadmapFocusAdmitsLinkedChildRoadmaps(t *testing.T) {
	t.Parallel()
	_ = event.Register(runtimeconfig.ChangedKind, "tillr-drain")

	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "tillr.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	const parent = "docs/program/roadmap.md"
	const child = "docs/mid/roadmap.md"
	const grandchild = "docs/leaf/roadmap.md"
	const unlinked = "docs/other/roadmap.md"
	now := time.Date(2026, 12, 7, 15, 0, 0, 0, time.UTC)
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		rows := []struct {
			id      string
			roadmap string
		}{
			{id: "item-in-parent", roadmap: parent},
			{id: "item-in-child", roadmap: child},
			{id: "item-in-grandchild", roadmap: grandchild},
			{id: "item-in-unlinked", roadmap: unlinked},
		}
		for i, r := range rows {
			if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, seat, rank, express, intake_source, roadmap_file, updated_at) VALUES (?, ?, 'in-queue', 'build', ?, 0, ?, ?, 1)`,
				r.id, r.id, "r-0001"+string(rune('0'+i)), definition.IntakeSourceSyncDesign, r.roadmap); err != nil {
				return err
			}
			if err := runhistory.AppendEffectOn(tx, item.AddKind, "item", r.id, map[string]any{"item_id": r.id, "state": "in-queue"}, now); err != nil {
				return err
			}
		}
		for _, link := range [][2]string{{parent, child}, {child, grandchild}, {grandchild, parent}} {
			if _, err := tx.Exec(`INSERT INTO roadmap_links (parent_roadmap, child_roadmap) VALUES (?, ?)`, link[0], link[1]); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := runtimeconfig.Set(ctx, st.Path(), runtimeconfig.DispatchRoadmapFocus, []string{parent}, "whale", now, false); err != nil {
		t.Fatal(err)
	}

	held := make(map[string]string)
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		for _, id := range []string{"item-in-parent", "item-in-child", "item-in-grandchild", "item-in-unlinked"} {
			reason, err := HeldByDispatchScope(r, id)
			if err != nil {
				return err
			}
			held[id] = reason
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"item-in-parent", "item-in-child", "item-in-grandchild"} {
		if held[id] != "" {
			t.Fatalf("%s held by dispatch scope: %q", id, held[id])
		}
	}
	want := drainmodel.ReasonIntakeSourcePaused + ": " + definition.IntakeSourceSyncDesign
	if held["item-in-unlinked"] != want {
		t.Fatalf("unlinked roadmap hold = %q, want %q", held["item-in-unlinked"], want)
	}
}
