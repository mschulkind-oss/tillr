package item_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

func fromBlock(id, from string) string {
	mark := ""
	if from != "" {
		mark = fmt.Sprintf(` from="%s"`, from)
	}
	return fmt.Sprintf("### %s\n<!-- tillr: item id=\"%s\" paths=\"tools/thing/\"%s -->\n- **c1:** works\n\n", id, id, mark)
}

func fromFixture(t *testing.T, sourceRank, nextRank string) *store.Store {
	t.Helper()
	s := syncStore(t)
	report := runSync(t, s, "", doc("docs/seed.md", fromBlock("item-source", "")+fromBlock("item-next", "")))
	if len(report.Findings) != 0 {
		t.Fatal(report.Findings)
	}
	exec(t, s, `UPDATE items SET rank=? WHERE item_id='item-source'`, sourceRank)
	exec(t, s, `UPDATE items SET rank=? WHERE item_id='item-next'`, nextRank)
	return s
}

func assertFromOrder(t *testing.T, s *store.Store, want string) {
	t.Helper()
	got := column(t, s, `SELECT group_concat(item_id, ',') FROM (SELECT item_id FROM items ORDER BY CASE WHEN rank='' THEN 1 ELSE 0 END,rank,item_id)`)
	if got != want {
		t.Fatalf("order %s; want %s", got, want)
	}
}

func TestSyncFromValidation(t *testing.T) {
	for _, from := range []string{"no-prefix", "item-UPPER", "item-a,item-b", ""} {
		t.Run(from, func(t *testing.T) {
			report := runSync(t, syncStore(t), "", doc("docs/new.md", strings.Replace(fromBlock("item-new", ""), `paths="tools/thing/"`, fmt.Sprintf(`paths="tools/thing/" from="%s"`, from), 1)))
			if len(report.Findings) != 1 || report.Findings[0].Rule != "invalid-from" {
				t.Fatalf("findings %+v", report.Findings)
			}
		})
	}
	for _, from := range []string{"item-missing", "item-source"} {
		t.Run(from, func(t *testing.T) {
			s := fromFixture(t, "", "z")
			report := runSync(t, s, "", doc("docs/new.md", fromBlock("item-new", from)))
			if len(report.Findings) != 0 || report.CreatedCount != 1 {
				t.Fatalf("report %+v", report)
			}
			if last := column(t, s, `SELECT item_id FROM items ORDER BY rank DESC LIMIT 1`); last != "item-new" {
				t.Fatalf("new item did not append after an unknown/unkeyed source: last item is %q", last)
			}
		})
	}
}

func TestSyncFromSiblingsAcrossSyncs(t *testing.T) {
	s := fromFixture(t, "a", "z")
	first := fromBlock("item-z", "item-source") + fromBlock("item-a", "item-source")
	report := runSync(t, s, "", doc("docs/new.md", first))
	if len(report.Findings) != 0 {
		t.Fatal(report.Findings)
	}
	assertFromOrder(t, s, "item-source,item-z,item-a,item-next")
	// Retirement removes the old blocks; placement receipts must still find siblings.
	report = runSync(t, s, "", doc("docs/later.md", fromBlock("item-third", "item-source")))
	if len(report.Findings) != 0 {
		t.Fatal(report.Findings)
	}
	assertFromOrder(t, s, "item-source,item-z,item-a,item-third,item-next")
}

func TestSyncFromExistingDoesNotMove(t *testing.T) {
	s := fromFixture(t, "a", "z")
	exec(t, s, `UPDATE items SET title='old' WHERE item_id='item-next'`)
	report := runSync(t, s, "", doc("docs/new.md", fromBlock("item-next", "item-source")))
	if len(report.Findings) != 0 || report.UpdatedCount != 1 {
		t.Fatalf("report %+v", report)
	}
	if rank := column(t, s, `SELECT rank FROM items WHERE item_id='item-next'`); rank != "z" {
		t.Fatal(rank)
	}
	assertFromOrder(t, s, "item-source,item-next")
}

func TestSyncFromCrowdedGap(t *testing.T) {
	s := fromFixture(t, "a", "a0")
	report := runSync(t, s, "", doc("docs/new.md", fromBlock("item-new", "item-source")))
	if len(report.Findings) != 0 {
		t.Fatal(report.Findings)
	}
	assertFromOrder(t, s, "item-source,item-new,item-next")
	if rank := column(t, s, `SELECT rank FROM items WHERE item_id='item-source'`); rank == "a" {
		t.Fatal("crowded gap did not respace")
	}
}

func TestSyncFromPreservesBlockOrderWithDependencies(t *testing.T) {
	s := fromFixture(t, "a", "z")
	blocks := strings.Replace(fromBlock("item-first", "item-source"), `paths="tools/thing/"`, `paths="tools/thing/" blocked_by="item-second"`, 1) + fromBlock("item-second", "item-source")
	report := runSync(t, s, "", doc("docs/new.md", blocks))
	if len(report.Findings) != 0 {
		t.Fatal(report.Findings)
	}
	assertFromOrder(t, s, "item-source,item-first,item-second,item-next")
}

func TestSyncFromPreservesBlockOrderAcrossDependentFiles(t *testing.T) {
	s := fromFixture(t, "a", "z")
	first := strings.Replace(fromBlock("item-first", "item-source"), `paths="tools/thing/"`, `paths="tools/thing/" blocked_by="item-second"`, 1)
	report := runSync(t, s, "", doc("docs/a.md", first), doc("docs/z.md", fromBlock("item-second", "item-source")))
	if len(report.Findings) != 0 {
		t.Fatal(report.Findings)
	}
	assertFromOrder(t, s, "item-source,item-first,item-second,item-next")
}

func TestSyncFromRespacingSurvivesLaterDefinitionUpdate(t *testing.T) {
	s := fromFixture(t, "a", "a0")
	exec(t, s, `UPDATE items SET title='old' WHERE item_id='item-next'`)
	report := runSync(t, s, "", doc("docs/a.md", fromBlock("item-new", "item-source")), doc("docs/z.md", fromBlock("item-next", "")))
	if len(report.Findings) != 0 || report.UpdatedCount != 1 {
		t.Fatalf("report %+v", report)
	}
	assertFromOrder(t, s, "item-source,item-new,item-next")
}

func TestSyncFromRefusedFileIsNotPlaced(t *testing.T) {
	s := fromFixture(t, "a", "a0")
	badA := strings.Replace(fromBlock("item-bad-a", "item-source"), `paths="tools/thing/"`, `paths="tools/thing/" blocked_by="item-bad-b"`, 1)
	badB := strings.Replace(fromBlock("item-bad-b", "item-source"), `paths="tools/thing/"`, `paths="tools/thing/" blocked_by="item-bad-a"`, 1)
	report := runSync(t, s, "", doc("docs/a.md", badA+badB), doc("docs/z.md", fromBlock("item-good", "item-source")))
	if len(report.Findings) != 1 || report.CreatedCount != 1 || report.Created[0] != "item-good" {
		t.Fatalf("report %+v", report)
	}
	assertFromOrder(t, s, "item-source,item-good,item-next")
	if n := count(t, s, `SELECT count(*) FROM events WHERE object_id IN ('item-bad-a','item-bad-b')`); n != 0 {
		t.Fatalf("refused file left %d events", n)
	}
}

func TestSyncFromRepeatIsReadOnly(t *testing.T) {
	s := fromFixture(t, "a", "z")
	blocks := doc("docs/new.md", fromBlock("item-new", "item-source"))
	runSync(t, s, "", blocks)
	before := count(t, s, `SELECT count(*) FROM events`)
	report := runSync(t, s, "", blocks)
	if len(report.Findings) != 0 || report.UnchangedCount != 1 {
		t.Fatalf("report %+v", report)
	}
	if after := count(t, s, `SELECT count(*) FROM events`); before != after {
		t.Fatalf("events %d -> %d", before, after)
	}
}

func TestSyncFromLandedSource(t *testing.T) {
	s := fromFixture(t, "a", "z")
	exec(t, s, `UPDATE items SET state='landed' WHERE item_id='item-source'`)
	report := runSync(t, s, "", doc("docs/new.md", fromBlock("item-new", "item-source")))
	if len(report.Findings) != 0 {
		t.Fatal(report.Findings)
	}
	assertFromOrder(t, s, "item-source,item-new,item-next")
	if state := column(t, s, `SELECT state FROM items WHERE item_id='item-source'`); state != "landed" {
		t.Fatal(state)
	}
}

func addTestItem(t *testing.T, s *store.Store, id, title string, blockedBy []string) {
	t.Helper()
	payload := map[string]any{
		"item_id":    id,
		"title":      title,
		"body_ref":   "docs/design/test.md",
		"state":      "not-started",
		"criteria":   []map[string]string{{"criterion_id": "c1", "text": "do the thing", "state": "open"}},
		"blocked_by": blockedBy,
		"updated_at": syncAt.Format("2006-01-02T15:04:05Z07:00"),
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	env := record.Envelope{
		RecordVersion:  record.SupportedVersion,
		Kind:           item.RecordKind,
		ID:             "add-" + id + "-" + title,
		Producer:       record.Producer{System: record.System, Utility: item.Utility, Version: item.Version},
		CreatedAt:      syncAt,
		IdempotencyKey: "add-" + id + "-" + title,
		Payload:        raw,
	}
	err = s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.Apply(context.Background(), tx, env)
		return err
	})
	if err != nil {
		t.Fatalf("addTestItem(%s): %v", id, err)
	}
}

func TestDerivedFromSchemaValidationAndPreservation(t *testing.T) {
	if item.EdgeKindDerivedFrom != "derived_from" || item.EdgeKindBlockedBy != "blocked_by" {
		t.Fatalf("unexpected edge kinds: %q, %q", item.EdgeKindDerivedFrom, item.EdgeKindBlockedBy)
	}
	s := syncStore(t)
	addTestItem(t, s, "item-root", "root", nil)
	addTestItem(t, s, "item-mid", "mid", nil)
	addTestItem(t, s, "item-leaf", "leaf", []string{"item-root"})

	// Adding derived_from to the same target as blocked_by must succeed without PK collision.
	err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		if err := item.AddDerivedFromEdge(context.Background(), tx, "item-leaf", "item-root"); err != nil {
			return err
		}
		return item.AddDerivedFromEdge(context.Background(), tx, "item-mid", "item-root")
	})
	if err != nil {
		t.Fatalf("adding derived_from edges: %v", err)
	}

	// Second derived_from edge on item-leaf must be refused, naming both items.
	err = s.WriteTx(context.Background(), func(tx *store.Tx) error {
		return item.AddDerivedFromEdge(context.Background(), tx, "item-leaf", "item-mid")
	})
	if err == nil {
		t.Fatal("expected second derived_from edge to be refused")
	}
	if !strings.Contains(err.Error(), "item-leaf") || !strings.Contains(err.Error(), "item-mid") {
		t.Fatalf("second derived_from error %q must name both items", err)
	}

	// Self-cycle must be refused, naming both items.
	err = s.WriteTx(context.Background(), func(tx *store.Tx) error {
		return item.AddDerivedFromEdge(context.Background(), tx, "item-root", "item-root")
	})
	if err == nil {
		t.Fatal("expected self derived_from cycle to be refused")
	}
	if !strings.Contains(err.Error(), "item-root") {
		t.Fatalf("self derived_from cycle error %q must name item", err)
	}

	// Multi-hop cycle (item-root -> item-leaf -> item-root) must be refused, naming both items.
	err = s.WriteTx(context.Background(), func(tx *store.Tx) error {
		return item.AddDerivedFromEdge(context.Background(), tx, "item-root", "item-leaf")
	})
	if err == nil {
		t.Fatal("expected derived_from cycle to be refused")
	}
	if !strings.Contains(err.Error(), "item-root") || !strings.Contains(err.Error(), "item-leaf") {
		t.Fatalf("derived_from cycle error %q must name both items", err)
	}

	// Updating item-leaf via Apply must preserve its derived_from edge while updating blocked_by.
	addTestItem(t, s, "item-leaf", "leaf updated", []string{"item-mid"})
	if n := count(t, s, `SELECT count(*) FROM item_edges WHERE item_id='item-leaf' AND blocked_by='item-root' AND kind='derived_from'`); n != 1 {
		t.Fatalf("derived_from edge lost on Apply update: count=%d", n)
	}
	if n := count(t, s, `SELECT count(*) FROM item_edges WHERE item_id='item-leaf' AND blocked_by='item-mid' AND kind='blocked_by'`); n != 1 {
		t.Fatalf("blocked_by edge not updated on Apply: count=%d", n)
	}

	// Show must filter out derived_from from BlockedBy.
	var shown struct {
		BlockedBy []string `json:"blocked_by"`
	}
	err = s.ReadTx(context.Background(), func(r *store.Reader) error {
		env, err := item.Show(r, "item-leaf", "")
		if err != nil {
			return err
		}
		return json.Unmarshal(env.Payload, &shown)
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(shown.BlockedBy) != 1 || shown.BlockedBy[0] != "item-mid" {
		t.Fatalf("Show.BlockedBy = %v, want [item-mid]", shown.BlockedBy)
	}
}

func TestSyncDerivedFromFirstImportAndImmutability(t *testing.T) {
	s := syncStore(t)
	// Pre-existing unranked parent in store.
	addTestItem(t, s, "item-idea-origin", "origin idea", nil)

	report := runSync(t, s, "", doc("docs/design/plan.md", `---
title: Plan
---

### Child 1
<!-- tillr: item id="item-child-1" from="item-idea-origin" -->

- **c1:** build child 1

### Child Absent
<!-- tillr: item id="item-child-absent" from="item-does-not-exist" -->

- **c1:** build child absent
`))
	if len(report.Findings) != 0 {
		t.Fatalf("unexpected sync findings for absent from target: %+v", report.Findings)
	}
	if n := count(t, s, `SELECT count(*) FROM item_edges WHERE item_id='item-child-1' AND blocked_by='item-idea-origin' AND kind='derived_from'`); n != 1 {
		t.Fatalf("expected derived_from edge on first import, got %d", n)
	}
	if n := count(t, s, `SELECT count(*) FROM item_edges WHERE item_id='item-child-absent' AND kind='derived_from'`); n != 0 {
		t.Fatalf("expected no derived_from edge for absent target, got %d", n)
	}

	// Subsequent sync changing from to another existing item must NOT rewrite derived_from.
	addTestItem(t, s, "item-other-origin", "other origin", nil)
	runSync(t, s, "", doc("docs/design/plan.md", `---
title: Plan
---

### Child 1 updated
<!-- tillr: item id="item-child-1" from="item-other-origin" -->

- **c1:** build child 1
- **c2:** extra criterion

### Child Absent
<!-- tillr: item id="item-child-absent" from="item-idea-origin" -->

- **c1:** build child absent
`))
	if n := count(t, s, `SELECT count(*) FROM item_edges WHERE item_id='item-child-1' AND blocked_by='item-idea-origin' AND kind='derived_from'`); n != 1 {
		t.Fatalf("expected original derived_from edge preserved on subsequent sync, got %d", n)
	}
	if n := count(t, s, `SELECT count(*) FROM item_edges WHERE item_id='item-child-1' AND blocked_by='item-other-origin' AND kind='derived_from'`); n != 0 {
		t.Fatalf("subsequent sync must not rewrite derived_from edge, got %d", n)
	}
	if n := count(t, s, `SELECT count(*) FROM item_edges WHERE item_id='item-child-absent' AND kind='derived_from'`); n != 0 {
		t.Fatalf("subsequent sync must not add derived_from to previously imported item, got %d", n)
	}
}

func TestLifecycleRefuseOpenDependentsIgnoresDerivedFrom(t *testing.T) {
	s := syncStore(t)
	addTestItem(t, s, "item-parent", "parent", nil)
	addTestItem(t, s, "item-child", "child", nil)

	err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		return item.AddDerivedFromEdge(context.Background(), tx, "item-child", "item-parent")
	})
	if err != nil {
		t.Fatal(err)
	}

	// Closing item-parent must succeed even though item-child is open and derived_from item-parent.
	err = s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.Close(context.Background(), tx, "item-parent", "resolved elsewhere", "owner", syncAt)
		return err
	})
	if err != nil {
		t.Fatalf("Close refused on derived_from child: %v", err)
	}
}
