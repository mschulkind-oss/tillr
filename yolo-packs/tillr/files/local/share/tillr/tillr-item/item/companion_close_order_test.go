package item_test

import (
	"strings"
	"testing"
	"time"
)

// A retired chain of dependent tasks closes in one sync: Close refuses an item an open item
// still depends on, so the closes run from the last task back to the first.
func TestCompanionCancelledChainClosesDependentsFirst(t *testing.T) {
	s := syncStore(t)
	idx := companionIndex(map[string]string{"docs/design/foo.md": "DESIGN", "docs/design/foo-plan.md": "DECIDED"})
	design := doc("docs/design/foo.md", companionDesign)
	road := doc("docs/roadmap.md", companionRoadmap)
	const chain = `## Tasks

### Task t1: First step

- **After:** none
- **Criteria:**
  - **c1:** The first step works.

### Task t2: Second step

- **After:** t1
- **Criteria:**
  - **c1:** The second step works.

### Task t3: Third step

- **After:** t2
- **Criteria:**
  - **c1:** The third step works.
`
	syncWithIndex(t, s, idx, syncAt, road, design, doc("docs/design/foo-plan.md", companionPlanDoc("DECIDED", chain)))
	for _, id := range []string{"item-foo-t1", "item-foo-t2", "item-foo-t3"} {
		if got := column(t, s, `SELECT state FROM items WHERE item_id='`+id+`'`); got == "closed" {
			t.Fatalf("%s closed before the ruling", id)
		}
	}

	const ruling = "`docs/design/foo.md#OQ-F1`"
	cancelled := `## Tasks

### Task t1: First step

- **After:** none
- **Cancelled by ruling:** ` + ruling + ` — the owner retired the chain

### Task t2: Second step

- **After:** t1
- **Cancelled by ruling:** ` + ruling + ` — the owner retired the chain

### Task t3: Third step

- **After:** t2
- **Cancelled by ruling:** ` + ruling + ` — the owner retired the chain
`
	report := syncWithIndex(t, s, idx, syncAt.Add(time.Minute), road, design, doc("docs/design/foo-plan.md", companionPlanDoc("DECIDED", cancelled)))
	if len(report.Findings) != 0 {
		t.Fatalf("findings: %+v", report.Findings)
	}
	for _, id := range []string{"item-foo-t1", "item-foo-t2", "item-foo-t3"} {
		if got := column(t, s, `SELECT state FROM items WHERE item_id='`+id+`'`); got != "closed" {
			t.Fatalf("%s state = %q", id, got)
		}
		if got := column(t, s, `SELECT close_reason FROM items WHERE item_id='`+id+`'`); !strings.Contains(got, "cancelled by ruling") {
			t.Fatalf("%s close reason = %q", id, got)
		}
	}
}
