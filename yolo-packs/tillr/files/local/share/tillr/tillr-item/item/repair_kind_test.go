package item_test

import (
	"context"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/cutoffadmission"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

func readStoredRepairKind(t *testing.T, s *store.Store, itemID string) string {
	t.Helper()
	var got string
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT repair_kind FROM items WHERE item_id = ?`, itemID).Scan(&got)
	}); err != nil {
		t.Fatalf("read repair_kind for %s: %v", itemID, err)
	}
	return got
}

func countItemsForTest(t *testing.T, s *store.Store, itemID string) int {
	t.Helper()
	var n int
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT count(*) FROM items WHERE item_id = ?`, itemID).Scan(&n)
	}); err != nil {
		t.Fatalf("count items for %s: %v", itemID, err)
	}
	return n
}

// TestRepairKindIsWrittenOnlyByTheFilingCode pins the write path of items.repair_kind: a
// loop filing (ApplyFiledAsRepair, a receipt's RepairKind) stores its kind once, a record
// can never set one, and an update keeps the kind an item already has.
func TestRepairKindIsWrittenOnlyByTheFilingCode(t *testing.T) {
	s := openIntakeTestStore(t)
	defer s.Close()
	criteria := []map[string]any{{"criterion_id": "c1", "text": "done"}}

	// The loop files a defect with its kind: the door is generated and the kind is stored.
	if err := applyTestItem(t, s, map[string]any{
		"item_id": "defect-tool-a", "title": "Tool", "state": "in-queue", "criteria": criteria,
	}, item.MoveReceipt{FiledBy: "drain", IntakeSource: item.IntakeSourceGenerated, RepairKind: cutoffadmission.RepairDefect}); err != nil {
		t.Fatalf("file defect: %v", err)
	}
	if got := readStoredRepairKind(t, s, "defect-tool-a"); got != cutoffadmission.RepairDefect {
		t.Fatalf("repair_kind = %q, want %q", got, cutoffadmission.RepairDefect)
	}

	// The loop's ordinary follow-up work carries the generated door but no kind.
	if err := applyTestItem(t, s, map[string]any{
		"item_id": "item-followup-a", "title": "Follow up", "state": "in-queue", "criteria": criteria,
	}, item.MoveReceipt{FiledBy: "drain", IntakeSource: item.IntakeSourceGenerated}); err != nil {
		t.Fatalf("file follow-up: %v", err)
	}
	if got := readStoredRepairKind(t, s, "item-followup-a"); got != "" {
		t.Fatalf("follow-up repair_kind = %q, want none", got)
	}

	// A kind needs the generated door: a repair claimed through another door is refused.
	if err := applyTestItem(t, s, map[string]any{
		"item_id": "defect-apply-a", "title": "Applied", "state": "in-queue", "criteria": criteria,
	}, item.MoveReceipt{IntakeSource: item.IntakeSourceApply, RepairKind: cutoffadmission.RepairDefect}); err == nil {
		t.Fatal("a repair kind on the apply door was accepted; want refused")
	}
	if n := countItemsForTest(t, s, "defect-apply-a"); n != 0 {
		t.Fatalf("refused repair was written: %d rows", n)
	}

	// A record cannot claim a kind for a new item, and a record that names a different kind for
	// an existing item is refused.
	err := applyTestItem(t, s, map[string]any{
		"item_id": "defect-claim-a", "title": "Claimed", "state": "in-queue", "criteria": criteria,
		"repair_kind": cutoffadmission.RepairDefect,
	}, item.MoveReceipt{})
	if err == nil || !strings.Contains(err.Error(), "repair_kind") {
		t.Fatalf("record claiming a kind for a new item = %v, want refused naming repair_kind", err)
	}
	err = applyTestItem(t, s, map[string]any{
		"item_id": "defect-tool-a", "title": "Tool", "state": "in-queue", "criteria": criteria,
		"repair_kind": cutoffadmission.RepairSlowCheck,
	}, item.MoveReceipt{})
	if err == nil {
		t.Fatal("a record naming another kind for an existing repair was accepted; want refused")
	}

	// A record may restate the kind the item already has.
	if err := applyTestItem(t, s, map[string]any{
		"item_id": "defect-tool-a", "title": "Tool", "state": "in-queue", "criteria": criteria,
		"repair_kind": cutoffadmission.RepairDefect,
	}, item.MoveReceipt{}); err != nil {
		t.Fatalf("restating the stored kind: %v", err)
	}

	// A later filing or update without a kind keeps the stored kind, and a second filing with
	// another kind does not replace it.
	if err := applyTestItem(t, s, map[string]any{
		"item_id": "defect-tool-a", "title": "Tool again", "state": "in-queue", "criteria": criteria,
	}, item.MoveReceipt{FiledBy: "drain", IntakeSource: item.IntakeSourceGenerated, RepairKind: cutoffadmission.RepairTrunkFixer}); err != nil {
		t.Fatalf("re-file: %v", err)
	}
	if got := readStoredRepairKind(t, s, "defect-tool-a"); got != cutoffadmission.RepairDefect {
		t.Fatalf("after re-file repair_kind = %q, want the first kind %q kept", got, cutoffadmission.RepairDefect)
	}
}

// TestRepairKindIsSetOnceOnAnExistingGeneratedItem pins that the loop records a kind on an
// existing generated item that has none when it next reports the same repair, and only then.
func TestRepairKindIsSetOnceOnAnExistingGeneratedItem(t *testing.T) {
	s := openIntakeTestStore(t)
	defer s.Close()
	criteria := []map[string]any{{"criterion_id": "c1", "text": "done"}}
	if err := applyTestItem(t, s, map[string]any{
		"item_id": "defect-old-a", "title": "Old", "state": "in-queue", "criteria": criteria,
	}, item.MoveReceipt{FiledBy: "drain", IntakeSource: item.IntakeSourceGenerated}); err != nil {
		t.Fatalf("file pre-kind repair: %v", err)
	}
	if got := readStoredRepairKind(t, s, "defect-old-a"); got != "" {
		t.Fatalf("pre-kind repair_kind = %q, want none", got)
	}
	if err := applyTestItem(t, s, map[string]any{
		"item_id": "defect-old-a", "title": "Old", "state": "in-queue", "criteria": criteria,
	}, item.MoveReceipt{FiledBy: "drain", IntakeSource: item.IntakeSourceGenerated, RepairKind: cutoffadmission.RepairDefect}); err != nil {
		t.Fatalf("report same repair: %v", err)
	}
	if got := readStoredRepairKind(t, s, "defect-old-a"); got != cutoffadmission.RepairDefect {
		t.Fatalf("repair_kind after report = %q, want %q", got, cutoffadmission.RepairDefect)
	}
}

// TestFiledAsRepairStampsTheGeneratedDoor pins that ApplyFiledAsRepair names the door itself.
func TestFiledAsRepairStampsTheGeneratedDoor(t *testing.T) {
	s := openIntakeTestStore(t)
	defer s.Close()
	if err := applyTestItem(t, s, map[string]any{
		"item_id": "heavy-repair-door-a", "title": "Heavy", "state": "in-queue",
		"criteria": []map[string]any{{"criterion_id": "c1", "text": "done"}},
	}, item.MoveReceipt{FiledBy: "drain", IntakeSource: item.IntakeSourceGenerated, RepairKind: cutoffadmission.RepairHeavyCheck}); err != nil {
		t.Fatalf("file heavy repair: %v", err)
	}
	if got := readStoredIntakeSource(t, s, "heavy-repair-door-a"); got != definition.IntakeSourceGenerated {
		t.Fatalf("intake_source = %q, want generated", got)
	}
	if got := readStoredRepairKind(t, s, "heavy-repair-door-a"); got != cutoffadmission.RepairHeavyCheck {
		t.Fatalf("repair_kind = %q, want %q", got, cutoffadmission.RepairHeavyCheck)
	}
}
