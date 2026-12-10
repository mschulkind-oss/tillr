package item_test

import (
	"strings"
	"testing"
	"time"
)

// Post-answer reconciliation (docs/reference/tillr-per-step-question-holds.md Section 5):
// the reconciled DECIDED plan lands and `tillr item sync` applies it.

const reconcileBeforeTasks = `## Tasks

### Task t1: Build the independent part

- **After:** none
- **Criteria:**
  - **c1:** The independent part works.

### Task t2: Build the part that needs the ruling

- **After:** t1
- **Waits on questions:**
  - ` + "`docs/design/foo.md#OQ-F1`" + ` — picks the storage format
- **Criteria:**
  - **c1:** The dependent part works with option A.

### Task t3: Build the part the ruling will cancel

- **After:** t1
- **Waits on questions:**
  - ` + "`docs/design/foo.md#OQ-F1`" + ` — picks the storage format
- **Criteria:**
  - **c1:** The hook exists.
`

func TestCompanionReconcileUpdatesUnlandedAndKeepsLanded(t *testing.T) {
	s := syncStore(t)
	idx := companionIndex(map[string]string{"docs/design/foo.md": "DESIGN", "docs/design/foo-plan.md": "DECIDED"})
	design := doc("docs/design/foo.md", companionDesign)
	road := doc("docs/roadmap.md", companionRoadmap)
	syncWithIndex(t, s, idx, syncAt, road, design, doc("docs/design/foo-plan.md", companionPlanDoc("DECIDED", reconcileBeforeTasks)))
	exec(t, s, `UPDATE items SET state='landed' WHERE item_id='item-foo-t1'`)

	after := strings.Replace(reconcileBeforeTasks, "The independent part works.", "The independent part works differently.", 1)
	after = strings.Replace(after, "works with option A.", "works with option B.", 1)
	after = strings.Replace(after, "  - `docs/design/foo.md#OQ-F1` — picks the storage format\n- **Criteria:**\n  - **c1:** The dependent", "  - none\n- **Criteria:**\n  - **c1:** The dependent", 1)
	report := syncWithIndex(t, s, idx, syncAt.Add(time.Minute), road, design, doc("docs/design/foo-plan.md", companionPlanDoc("DECIDED", after)))
	if len(report.Findings) != 0 {
		t.Fatalf("findings: %+v", report.Findings)
	}
	if got := column(t, s, `SELECT text FROM item_criteria WHERE item_id='item-foo-t2' AND criterion_id='c1'`); got != "The dependent part works with option B." {
		t.Fatalf("t2 criterion = %q", got)
	}
	if got := column(t, s, `SELECT text FROM item_criteria WHERE item_id='item-foo-t1' AND criterion_id='c1'`); got != "The independent part works." {
		t.Fatalf("landed t1 criterion was rewritten: %q", got)
	}
	if got := column(t, s, `SELECT state FROM items WHERE item_id='item-foo-t1'`); got != "landed" {
		t.Fatalf("t1 state = %q", got)
	}
	if n := count(t, s, `SELECT count(*) FROM item_question_waits WHERE item_id='item-foo-t2' AND source='plan' AND question_id != ''`); n != 0 {
		t.Fatalf("t2 still waits on the answered question")
	}
	if n := count(t, s, `SELECT count(*) FROM item_question_waits WHERE item_id='item-foo-t2' AND source='plan'`); n != 1 {
		t.Fatalf("t2 lost its zero-wait registration: %d rows", n)
	}
	if n := count(t, s, `SELECT count(*) FROM item_question_waits WHERE item_id='item-foo-t3' AND question_id='OQ-F1'`); n != 1 {
		t.Fatalf("t3's wait must stand")
	}
}

func TestCompanionReconcileAppendsReworkTaskBlockingExistingTask(t *testing.T) {
	s := syncStore(t)
	idx := companionIndex(map[string]string{"docs/design/foo.md": "DESIGN", "docs/design/foo-plan.md": "DECIDED"})
	design := doc("docs/design/foo.md", companionDesign)
	road := doc("docs/roadmap.md", companionRoadmap)
	syncWithIndex(t, s, idx, syncAt, road, design, doc("docs/design/foo-plan.md", companionPlanDoc("DECIDED", reconcileBeforeTasks)))
	exec(t, s, `UPDATE items SET state='landed' WHERE item_id='item-foo-t1'`)

	rework := strings.Replace(reconcileBeforeTasks, "### Task t2: Build the part that needs the ruling\n\n- **After:** t1", "### Task t2: Build the part that needs the ruling\n\n- **After:** t1, t6", 1)
	rework += `
### Task t6: Rework the independent part to match the ruling

- **After:** t1
- **Criteria:**
  - **c1:** The code on HEAD matches the ruling.
`
	report := syncWithIndex(t, s, idx, syncAt.Add(time.Minute), road, design, doc("docs/design/foo-plan.md", companionPlanDoc("DECIDED", rework)))
	if len(report.Findings) != 0 {
		t.Fatalf("findings: %+v", report.Findings)
	}
	if got := column(t, s, `SELECT state FROM items WHERE item_id='item-foo-t6'`); got != "in-queue" {
		t.Fatalf("rework task state = %q", got)
	}
	if n := count(t, s, `SELECT count(*) FROM item_edges WHERE item_id='item-foo-t6' AND blocked_by='item-foo-t1'`); n != 1 {
		t.Fatalf("t6 is not blocked by t1")
	}
	if n := count(t, s, `SELECT count(*) FROM item_edges WHERE item_id='item-foo-t2' AND blocked_by='item-foo-t6'`); n != 1 {
		t.Fatalf("t2 is not blocked by the rework task")
	}
	if n := count(t, s, `SELECT count(*) FROM item_edges WHERE item_id='item-foo-t2' AND blocked_by='item-foo-t1'`); n != 1 {
		t.Fatalf("t2 lost its edge to t1")
	}
	if got := column(t, s, `SELECT state FROM items WHERE item_id='item-foo-t1'`); got != "landed" {
		t.Fatalf("landed t1 changed: %q", got)
	}
}

func TestCompanionReconcileClosesTaskCancelledByRuling(t *testing.T) {
	s := syncStore(t)
	idx := companionIndex(map[string]string{"docs/design/foo.md": "DESIGN", "docs/design/foo-plan.md": "DECIDED"})
	design := doc("docs/design/foo.md", companionDesign)
	road := doc("docs/roadmap.md", companionRoadmap)
	syncWithIndex(t, s, idx, syncAt, road, design, doc("docs/design/foo-plan.md", companionPlanDoc("DECIDED", reconcileBeforeTasks)))
	exec(t, s, `UPDATE items SET state='landed' WHERE item_id='item-foo-t1'`)

	// t3 is cancelled; t1 (landed) is also marked and must stay landed.
	cancelled := strings.Replace(reconcileBeforeTasks, "- **Criteria:**\n  - **c1:** The hook exists.", "- **Cancelled by ruling:** `docs/design/foo.md#OQ-F1` — the owner chose no hook\n- **Criteria:**\n  - **c1:** The hook exists.", 1)
	cancelled = strings.Replace(cancelled, "- **After:** none\n", "- **After:** none\n- **Cancelled by ruling:** `docs/design/foo.md#OQ-F1` — superseded\n", 1)
	report := syncWithIndex(t, s, idx, syncAt.Add(time.Minute), road, design, doc("docs/design/foo-plan.md", companionPlanDoc("DECIDED", cancelled)))
	if len(report.Findings) != 0 {
		t.Fatalf("findings: %+v", report.Findings)
	}
	if got := column(t, s, `SELECT state FROM items WHERE item_id='item-foo-t3'`); got != "closed" {
		t.Fatalf("t3 state = %q", got)
	}
	if got := column(t, s, `SELECT close_reason FROM items WHERE item_id='item-foo-t3'`); !strings.Contains(got, "cancelled by ruling") || !strings.Contains(got, "the owner chose no hook") {
		t.Fatalf("t3 close reason = %q", got)
	}
	if got := column(t, s, `SELECT state FROM items WHERE item_id='item-foo-t1'`); got != "landed" {
		t.Fatalf("landed t1 was closed: %q", got)
	}
	if got := column(t, s, `SELECT state FROM items WHERE item_id='item-foo-t2'`); got != "in-queue" {
		t.Fatalf("t2 state = %q", got)
	}
	// A repeat sync is a no-op.
	again := syncWithIndex(t, s, idx, syncAt.Add(2*time.Minute), road, design, doc("docs/design/foo-plan.md", companionPlanDoc("DECIDED", cancelled)))
	if len(again.Findings) != 0 || len(again.Created) != 0 {
		t.Fatalf("repeat sync: %+v", again)
	}
	// A cancelled task that was never imported is not created.
	s2 := syncStore(t)
	syncWithIndex(t, s2, idx, syncAt, road, design, doc("docs/design/foo-plan.md", companionPlanDoc("DECIDED", cancelled)))
	if n := count(t, s2, `SELECT count(*) FROM items WHERE item_id IN ('item-foo-t3','item-foo-t1')`); n != 0 {
		t.Fatalf("cancelled tasks were created: %d", n)
	}
	if n := count(t, s2, `SELECT count(*) FROM items WHERE item_id='item-foo-t2'`); n != 1 {
		t.Fatalf("t2 must still import")
	}
}

func TestCompanionPlanRefusesCancelledMarkerWithoutReference(t *testing.T) {
	for name, marker := range map[string]string{
		"empty":        "- **Cancelled by ruling:**\n",
		"no reference": "- **Cancelled by ruling:** the owner changed their mind\n",
	} {
		t.Run(name, func(t *testing.T) {
			s := syncStore(t)
			idx := companionIndex(map[string]string{"docs/design/foo.md": "DESIGN", "docs/design/foo-plan.md": "DECIDED"})
			plan := strings.Replace(reconcileBeforeTasks, "- **Criteria:**\n  - **c1:** The hook exists.", marker+"- **Criteria:**\n  - **c1:** The hook exists.", 1)
			report := syncWithIndex(t, s, idx, syncAt, doc("docs/roadmap.md", companionRoadmap), doc("docs/design/foo.md", companionDesign), doc("docs/design/foo-plan.md", companionPlanDoc("DECIDED", plan)))
			if len(report.Findings) != 0 {
				t.Fatalf("expected non-fatal warning, got findings: %+v", report.Findings)
			}
			found := false
			for _, w := range report.Warnings {
				found = found || w.Rule == "plan-task-invalid" && strings.Contains(w.Message, "Cancelled by ruling")
			}
			if !found {
				t.Fatalf("warnings: %+v", report.Warnings)
			}
			if n := count(t, s, `SELECT count(*) FROM items WHERE item_id LIKE 'item-foo-%'`); n != 0 {
				t.Fatalf("invalid plan wrote %d pieces", n)
			}
		})
	}
}
