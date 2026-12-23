package item_test

import (
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/vantage"
)

// A configured roadmap moves unfinished HTML item blocks from an earlier milestone to a later
// one past an intermediate milestone: roadmap_milestone follows the move (blocked items too),
// ranks are re-derived strictly behind the intermediate cutoff, and an operator-placed
// non-roadmap item keeps its rank.
func TestRoadmapMilestoneMoveReranksHTMLBlocksBehindCutoff(t *testing.T) {
	s := syncStore(t)
	exec(t, s, `INSERT INTO items(item_id,title,state,rank,updated_at) VALUES(?,?,?,?,0)`, "item-manual", "item-manual", "in-queue", "0001")

	v1 := "## v0.22: Old\n" + fromBlock("item-p1", "") + fromBlock("item-p2", "") +
		"## v0.24: Mid\n" + fromBlock("item-m1", "") +
		"## v0.26.0/Later: Later\n" + fromBlock("item-l1", "")
	runConfigured(t, s, v1)
	exec(t, s, `UPDATE items SET state='blocked' WHERE item_id=?`, "item-p2")

	v2 := "## v0.24: Mid\n" + fromBlock("item-m1", "") +
		"## v0.26.0/Later: Later\n" + fromBlock("item-p1", "") + fromBlock("item-p2", "") + fromBlock("item-l1", "")
	report := runConfigured(t, s, v2)
	if len(report.Findings) != 0 {
		t.Fatal(report.Findings)
	}

	cutoff := column(t, s, `SELECT rank FROM items WHERE item_id=?`, "item-m1")
	for _, id := range []string{"item-p1", "item-p2"} {
		if got := column(t, s, `SELECT roadmap_milestone FROM items WHERE item_id=?`, id); got != "v0.26.0/Later: Later" {
			t.Fatalf("%s roadmap_milestone=%q, want v0.26.0/Later: Later", id, got)
		}
		if got := column(t, s, `SELECT rank FROM items WHERE item_id=?`, id); got <= cutoff {
			t.Fatalf("%s rank=%q is not behind the v0.24 cutoff %q", id, got, cutoff)
		}
	}
	if got := column(t, s, `SELECT rank FROM items WHERE item_id=?`, "item-manual"); got != "0001" {
		t.Fatalf("operator-placed non-roadmap rank=%q, want 0001", got)
	}
}

// Companion plan tasks whose parent design is absent from the design mirror's entries still
// re-derive their r-NNNNN ranks behind the v0.24 cutoff when the parent design moves milestone.
func TestRoadmapMilestoneMoveReranksCompanionTasksBehindCutoff(t *testing.T) {
	s := syncStore(t)
	idx := companionIndex(map[string]string{"docs/design/foo.md": "DESIGN", "docs/design/foo-plan.md": "DECIDED"})
	plan := doc("docs/design/foo-plan.md", companionPlanDoc("DECIDED", companionTasks))
	design := doc("docs/design/foo.md", companionDesign)

	v1 := "# Roadmap\n## v0.22: Old\n- [Foo](design/foo.md)\n## v0.24: Mid\n" + fromBlock("item-m1", "")
	syncRoadmapWith(t, s, idx, v1, plan, design)

	v2 := "# Roadmap\n## v0.24: Mid\n" + fromBlock("item-m1", "") + "## v0.26.0/Later: Later\n- [Foo](design/foo.md)\n"
	syncRoadmapWith(t, s, idx, v2, plan, design)

	cutoff := column(t, s, `SELECT rank FROM items WHERE item_id=?`, "item-m1")
	for _, id := range []string{"item-foo-t1", "item-foo-t2", "item-foo-t3"} {
		got := column(t, s, `SELECT rank FROM items WHERE item_id=?`, id)
		if !strings.HasPrefix(got, "r-") || got <= cutoff {
			t.Fatalf("%s rank=%q is not behind the v0.24 cutoff %q", id, got, cutoff)
		}
		if ms := column(t, s, `SELECT roadmap_milestone FROM items WHERE item_id=?`, id); ms != "v0.26.0/Later: Later" {
			t.Fatalf("%s roadmap_milestone=%q, want v0.26.0/Later: Later", id, ms)
		}
	}
}

// With [sync] roadmaps unset, a whole sync updates roadmap_milestone on unfinished items but
// leaves their stored ranks untouched (OQ-QP1).
func TestRoadmapMilestoneMoveUnscopedSyncKeepsStoredRanks(t *testing.T) {
	s := syncStore(t)
	v1 := "## v0.22: Old\n" + fromBlock("item-p1", "") + fromBlock("item-p2", "") +
		"## v0.26.0/Later: Later\n" + fromBlock("item-l1", "")
	runSync(t, s, "", doc("docs/roadmap.md", v1))
	exec(t, s, `UPDATE items SET rank='r-00010' WHERE item_id=?`, "item-p1")
	exec(t, s, `UPDATE items SET rank='r-00900' WHERE item_id=?`, "item-p2")

	v2 := "## v0.26.0/Later: Later\n" + fromBlock("item-p1", "") + fromBlock("item-p2", "") + fromBlock("item-l1", "")
	report := runSync(t, s, "", doc("docs/roadmap.md", v2))
	if len(report.Findings) != 0 {
		t.Fatal(report.Findings)
	}
	for id, rank := range map[string]string{"item-p1": "r-00010", "item-p2": "r-00900"} {
		if got := column(t, s, `SELECT rank FROM items WHERE item_id=?`, id); got != rank {
			t.Fatalf("%s rank=%q, want stored %q unchanged", id, got, rank)
		}
		if ms := column(t, s, `SELECT roadmap_milestone FROM items WHERE item_id=?`, id); ms != "v0.26.0/Later: Later" {
			t.Fatalf("%s roadmap_milestone=%q, want v0.26.0/Later: Later", id, ms)
		}
	}
}

func runConfigured(t *testing.T, s *store.Store, roadmap string) item.SyncReport {
	t.Helper()
	return syncWithInput(t, s, item.SyncInput{
		Partial:   true,
		Roadmaps:  []string{"docs/roadmap.md"},
		Documents: []item.SyncDocument{doc("docs/roadmap.md", roadmap)},
		At:        syncAt,
	})
}

func syncRoadmapWith(t *testing.T, s *store.Store, idx *vantage.VantageIndex, roadmap string, docs ...item.SyncDocument) {
	t.Helper()
	all := append([]item.SyncDocument{doc("docs/roadmap.md", roadmap)}, docs...)
	report := syncWithInput(t, s, item.SyncInput{
		Partial:   true,
		Roadmaps:  []string{"docs/roadmap.md"},
		Documents: all,
		Index:     idx,
		At:        syncAt,
	})
	if len(report.Findings) != 0 {
		t.Fatal(report.Findings)
	}
}
