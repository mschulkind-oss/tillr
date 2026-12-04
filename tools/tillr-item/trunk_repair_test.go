package main_test

import (
	"context"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func TestTrunkRepairRequestAndApply(t *testing.T) {
	path, s := placeFixture(t, "a")
	root := scratch(t, "trunk-repair-request-root")

	const words = "Fix the red drain tests on trunk.\n"
	args := []string{"--store", path, "--root", root, "--title", "Fix red drain tests", "--trunk-repair", "--now", "2026-12-02T10:00:00Z"}
	code, out := requestRun(t, words, args...)
	if code != 0 {
		t.Fatalf("trunk-repair request %d: %s", code, out)
	}
	var itemID string
	var trunkRepair int
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT item_id, trunk_repair FROM items WHERE title='Fix red drain tests'`).Scan(&itemID, &trunkRepair)
	}); err != nil {
		t.Fatalf("reading stored trunk_repair request: %v", err)
	}
	if trunkRepair != 1 {
		t.Fatalf("stored trunk_repair=%d, want 1", trunkRepair)
	}

	// Idempotent refile with --trunk-repair succeeds; dropping --trunk-repair is refused as request-differs.
	code, again := requestRun(t, words, args...)
	if code != 0 || !strings.Contains(again, `"item_id":"`+itemID+`"`) {
		t.Fatalf("refile trunk-repair request %d: %s", code, again)
	}
	noRepairArgs := []string{"--store", path, "--root", root, "--title", "Fix red drain tests", "--now", "2026-12-02T10:00:00Z"}
	code, out = requestRun(t, words, noRepairArgs...)
	if code == 0 || !strings.Contains(out, "request-differs") {
		t.Fatalf("dropping --trunk-repair on existing trunk-repair request: %d %s", code, out)
	}

	// show reports trunk_repair:true; apply toggles trunk_repair on an item.record.
	code, shown := run(t, "show", "--store", path, "--item", itemID)
	if code != 0 || !strings.Contains(string(shown), `"trunk_repair":true`) {
		t.Fatalf("show trunk-repair request %d: %s", code, shown)
	}

	in := map[string]any{
		"item_id":      "item_043",
		"title":        "trunk_repair via apply",
		"body_ref":     "briefs/item_043.md",
		"state":        "not-started",
		"criteria":     []criterion{{CriterionID: "c1", Text: "the first criterion", State: "open"}},
		"blocked_by":   []string{},
		"trunk_repair": true,
	}
	if code, out := apply(t, path, envelope(t, "item.record", "rec-tr-1", in)); code != 0 {
		t.Fatalf("apply trunk_repair=true %d: %s", code, out)
	}
	code, shown = run(t, "show", "--store", path, "--item", "item_043")
	if code != 0 || !strings.Contains(string(shown), `"trunk_repair":true`) {
		t.Fatalf("show item_043 after apply trunk_repair=true %d: %s", code, shown)
	}
	in["trunk_repair"] = false
	if code, out := apply(t, path, envelope(t, "item.record", "rec-tr-2", in)); code != 0 {
		t.Fatalf("apply trunk_repair=false %d: %s", code, out)
	}
	code, shown = run(t, "show", "--store", path, "--item", "item_043")
	if code != 0 || !strings.Contains(string(shown), `"trunk_repair":false`) {
		t.Fatalf("show item_043 after apply trunk_repair=false %d: %s", code, shown)
	}
}
