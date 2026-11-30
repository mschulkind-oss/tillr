package main_test

import (
	"context"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func TestExclusiveRequestAndApply(t *testing.T) {
	path, s := placeFixture(t, "a")
	root := scratch(t, "exclusive-request-root")

	const words = "Run the whole-host benchmark solo.\n"
	args := []string{"--store", path, "--root", root, "--title", "Solo benchmark", "--exclusive", "--now", "2026-11-30T10:00:00Z"}
	code, out := requestRun(t, words, args...)
	if code != 0 {
		t.Fatalf("exclusive request %d: %s", code, out)
	}
	var itemID string
	var express, exclusive int
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT item_id, express, exclusive FROM items WHERE title='Solo benchmark'`).Scan(&itemID, &express, &exclusive)
	}); err != nil {
		t.Fatalf("reading stored exclusive request: %v", err)
	}
	if express != 0 || exclusive != 1 {
		t.Fatalf("stored express=%d exclusive=%d, want 0 and 1", express, exclusive)
	}

	// Idempotent refile with --exclusive succeeds; dropping --exclusive is refused as request-differs.
	code, again := requestRun(t, words, args...)
	if code != 0 || !strings.Contains(again, `"item_id":"`+itemID+`"`) {
		t.Fatalf("refile exclusive request %d: %s", code, again)
	}
	noExclArgs := []string{"--store", path, "--root", root, "--title", "Solo benchmark", "--now", "2026-11-30T10:00:00Z"}
	code, out = requestRun(t, words, noExclArgs...)
	if code == 0 || !strings.Contains(out, "request-differs") {
		t.Fatalf("dropping --exclusive on existing exclusive request: %d %s", code, out)
	}

	// show reports exclusive:true; apply toggles exclusive on an item.record.
	code, shown := run(t, "show", "--store", path, "--item", itemID)
	if code != 0 || !strings.Contains(string(shown), `"exclusive":true`) || !strings.Contains(string(shown), `"express":false`) {
		t.Fatalf("show exclusive request %d: %s", code, shown)
	}

	in := map[string]any{
		"item_id":    "item_042",
		"title":      "exclusive via apply",
		"body_ref":   "briefs/item_042.md",
		"state":      "not-started",
		"criteria":   []criterion{{CriterionID: "c1", Text: "the first criterion", State: "open"}},
		"blocked_by": []string{},
		"exclusive":  true,
	}
	if code, out := apply(t, path, envelope(t, "item.record", "rec-excl-1", in)); code != 0 {
		t.Fatalf("apply exclusive=true %d: %s", code, out)
	}
	code, shown = run(t, "show", "--store", path, "--item", "item_042")
	if code != 0 || !strings.Contains(string(shown), `"exclusive":true`) {
		t.Fatalf("show item_042 after apply exclusive=true %d: %s", code, shown)
	}
	in["exclusive"] = false
	if code, out := apply(t, path, envelope(t, "item.record", "rec-excl-2", in)); code != 0 {
		t.Fatalf("apply exclusive=false %d: %s", code, out)
	}
	code, shown = run(t, "show", "--store", path, "--item", "item_042")
	if code != 0 || !strings.Contains(string(shown), `"exclusive":false`) {
		t.Fatalf("show item_042 after apply exclusive=false %d: %s", code, shown)
	}
}
