package item_test

import (
	"context"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func TestCompanionPlanOverlapWithRoadmapItems(t *testing.T) {
	const planWithNewTask = `## Tasks

### Task t1: Build foo from companion plan

- **After:** none
- **Verify:** ` + "`go test ./...`" + `
- **Criteria:**
  - **c1:** The companion task works.
`
	const designWithBlock = `---
stage: DESIGN
---
# Foo

### Existing roadmap item for foo

<!-- tillr: item id="item-foo-roadmap" paths="tools/" -->
- **c1:** Existing roadmap item works.
`
	const designWithCutoverID = `---
stage: DESIGN
---
# Foo

### Existing cutover item for foo

<!-- tillr: item id="item-foo-t1" paths="tools/" -->
- **c1:** Existing item works.
`

	t.Run("suppresses companion tasks while overlapping roadmap item is unfinished", func(t *testing.T) {
		s := syncStore(t)
		idx := companionIndex(map[string]string{"docs/design/foo.md": "DESIGN", "docs/design/foo-plan.md": "DECIDED"})
		docs := []item.SyncDocument{
			doc("docs/roadmap.md", companionRoadmap),
			doc("docs/design/foo.md", designWithBlock),
			doc("docs/design/foo-plan.md", companionPlanDoc("DECIDED", planWithNewTask)),
		}
		report := syncWithIndex(t, s, idx, syncAt, docs...)
		if len(report.Findings) != 0 {
			t.Fatalf("unexpected findings: %+v", report.Findings)
		}
		if n := count(t, s, `SELECT count(*) FROM items WHERE item_id='item-foo-roadmap'`); n != 1 {
			t.Fatalf("expected existing roadmap item to be created, count=%d", n)
		}
		if n := count(t, s, `SELECT count(*) FROM items WHERE item_id='item-foo-t1'`); n != 0 {
			t.Fatalf("expected overlapping companion task item-foo-t1 to be suppressed, count=%d", n)
		}
		var gotWarning bool
		for _, w := range report.Warnings {
			if w.Rule == "companion-overlap" && strings.Contains(w.Message, "item-foo-roadmap") {
				gotWarning = true
				break
			}
		}
		if !gotWarning {
			t.Fatalf("expected companion-overlap warning naming item-foo-roadmap, got warnings: %+v", report.Warnings)
		}

		// Once the overlapping roadmap item is finished (closed), syncing spawns the companion task.
		if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
			_, err := item.Close(context.Background(), tx, "item-foo-roadmap", "landed", "test", syncAt)
			return err
		}); err != nil {
			t.Fatal(err)
		}

		docs[1] = doc("docs/design/foo.md", companionDesign)
		report2 := syncWithIndex(t, s, idx, syncAt, docs...)
		if len(report2.Findings) != 0 {
			t.Fatalf("unexpected findings after closing roadmap item: %+v", report2.Findings)
		}
		if n := count(t, s, `SELECT count(*) FROM items WHERE item_id='item-foo-t1'`); n != 1 {
			t.Fatalf("expected companion task item-foo-t1 after roadmap item closed, count=%d", n)
		}
	})

	t.Run("allows D-QM21 cutover when companion plan reuses existing item id", func(t *testing.T) {
		s := syncStore(t)
		idx := companionIndex(map[string]string{"docs/design/foo.md": "DESIGN", "docs/design/foo-plan.md": "DECIDED"})
		syncWithIndex(t, s, idx, syncAt,
			doc("docs/roadmap.md", companionRoadmap),
			doc("docs/design/foo.md", designWithCutoverID),
		)

		report := syncWithIndex(t, s, idx, syncAt,
			doc("docs/roadmap.md", companionRoadmap),
			doc("docs/design/foo.md", companionDesign),
			doc("docs/design/foo-plan.md", companionPlanDoc("DECIDED", planWithNewTask)),
		)
		if len(report.Findings) != 0 {
			t.Fatalf("unexpected findings on cutover: %+v", report.Findings)
		}
		for _, w := range report.Warnings {
			if w.Rule == "companion-overlap" {
				t.Fatalf("unexpected companion-overlap warning on D-QM21 cutover: %+v", w)
			}
		}
		if n := count(t, s, `SELECT count(*) FROM items WHERE item_id='item-foo-t1'`); n != 1 {
			t.Fatalf("expected item-foo-t1 to remain in store, count=%d", n)
		}
	})
}
