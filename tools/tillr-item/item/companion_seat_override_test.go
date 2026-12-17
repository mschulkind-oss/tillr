package item_test

import (
	"context"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// An operator's explicit `tillr-item edit --seat` on a sync-plan item must survive the next
// sync-plan reconciliation, which would otherwise reset the seat to the plan's default.
func TestCompanionPlanSyncKeepsOperatorSeatOverride(t *testing.T) {
	ctx := context.Background()
	s := syncStore(t)
	idx := companionIndex(map[string]string{"docs/design/foo.md": "DESIGN", "docs/design/foo-plan.md": "DECIDED"})
	first := []item.SyncDocument{
		doc("docs/roadmap.md", companionRoadmap),
		doc("docs/design/foo.md", companionDesign),
		doc("docs/design/foo-plan.md", companionPlanDoc("DECIDED", companionTasks)),
	}
	syncWithIndex(t, s, idx, syncAt, first...)
	if got := column(t, s, `SELECT seat FROM items WHERE item_id='item-foo-t1'`); got != "build" {
		t.Fatalf("t1 seat before override = %q, want build", got)
	}

	seat := "tricky"
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.EditItem(ctx, tx, item.EditItemInput{ItemID: "item-foo-t1", By: "operator", Seat: &seat, At: syncAt.Add(1)})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := column(t, s, `SELECT seat FROM items WHERE item_id='item-foo-t1'`); got != "tricky" {
		t.Fatalf("t1 seat after edit = %q, want tricky", got)
	}

	// Another landing changes the plan's t1 criterion, so the reconciliation rewrites the item.
	changed := strings.Replace(companionTasks, "The independent part works.", "The independent part works and is checked.", 1)
	report := syncWithIndex(t, s, idx, syncAt.Add(2), doc("docs/roadmap.md", companionRoadmap),
		doc("docs/design/foo.md", companionDesign),
		doc("docs/design/foo-plan.md", companionPlanDoc("DECIDED", changed)))
	if len(report.Findings) != 0 {
		t.Fatalf("findings: %+v", report.Findings)
	}
	updated := false
	for _, id := range report.Updated {
		if id == "item-foo-t1" {
			updated = true
		}
	}
	if !updated {
		t.Fatalf("reconciliation did not update item-foo-t1; updated = %v", report.Updated)
	}
	if got := column(t, s, `SELECT seat FROM items WHERE item_id='item-foo-t1'`); got != "tricky" {
		t.Fatalf("t1 seat after reconciliation = %q, want tricky (operator override reset)", got)
	}
}

// An explicit `tillr-item edit --seat` that names the seat already stored is still the operator's
// override: it must be recorded, so the next sync-plan reconciliation keeps the seat.
func TestCompanionPlanSyncKeepsNoopSeatOverride(t *testing.T) {
	ctx := context.Background()
	s := syncStore(t)
	idx := companionIndex(map[string]string{"docs/design/foo.md": "DESIGN", "docs/design/foo-plan.md": "DECIDED"})
	first := []item.SyncDocument{
		doc("docs/roadmap.md", companionRoadmap),
		doc("docs/design/foo.md", companionDesign),
		doc("docs/design/foo-plan.md", companionPlanDoc("DECIDED", companionTasks)),
	}
	syncWithIndex(t, s, idx, syncAt, first...)
	if got := column(t, s, `SELECT seat_override FROM items WHERE item_id='item-foo-t1'`); got != "0" {
		t.Fatalf("t1 seat_override before edit = %q, want 0", got)
	}

	seat := "build"
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.EditItem(ctx, tx, item.EditItemInput{ItemID: "item-foo-t1", By: "operator", Seat: &seat, At: syncAt.Add(1)})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := column(t, s, `SELECT seat_override FROM items WHERE item_id='item-foo-t1'`); got != "1" {
		t.Fatalf("t1 seat_override after no-op edit = %q, want 1", got)
	}

	changed := strings.Replace(companionTasks, "The independent part works.", "The independent part works and is checked.", 1)
	report := syncWithIndex(t, s, idx, syncAt.Add(2), doc("docs/roadmap.md", companionRoadmap),
		doc("docs/design/foo.md", companionDesign),
		doc("docs/design/foo-plan.md", companionPlanDoc("DECIDED", changed)))
	if len(report.Findings) != 0 {
		t.Fatalf("findings: %+v", report.Findings)
	}
	if got := column(t, s, `SELECT seat FROM items WHERE item_id='item-foo-t1'`); got != "build" {
		t.Fatalf("t1 seat after reconciliation = %q, want build", got)
	}
	if got := column(t, s, `SELECT seat_override FROM items WHERE item_id='item-foo-t1'`); got != "1" {
		t.Fatalf("t1 seat_override after reconciliation = %q, want 1", got)
	}
}
