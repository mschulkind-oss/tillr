package main_test

import (
	"fmt"
	"strings"
	"testing"
)

func mechanicRequest(t *testing.T, path, root, words, key, runID string) (int, string) {
	t.Helper()
	args := []string{"--store", path, "--root", root, "--title", "Repair " + key, "--filed-by", "mechanic", "--now", "2026-12-04T10:00:00Z"}
	if key != "" {
		args = append(args, "--dedup-key", key)
	}
	if runID != "" {
		args = append(args, "--mechanic-run-id", runID)
	}
	return requestRun(t, words, args...)
}

func TestMechanicFilingCoalescesAndRecordsDedupKey(t *testing.T) {
	path, _ := placeFixture(t)
	root := scratch(t, "mechanic-root")
	if code, out := mechanicRequest(t, path, root, "Fix the red trunk check.\n", "rule-a:cause-1", "run-1"); code != 0 {
		t.Fatalf("first filing: %d: %s", code, out)
	}
	code, out := mechanicRequest(t, path, root, "Different words, same cause.\n", "rule-a:cause-1", "run-1")
	if code != 0 || !strings.Contains(out, `"deduplicated":true`) {
		t.Fatalf("second filing should coalesce: %d: %s", code, out)
	}
	adds := eventPayloads(t, path, "item.add")
	if len(adds) != 1 {
		t.Fatalf("want one item.add, got %d: %v", len(adds), adds)
	}
	if adds[0]["filed_by"] != "mechanic" || adds[0]["dedup_key"] != "rule-a:cause-1" {
		t.Fatalf("item.add lacks filed_by or dedup_key: %s", adds[0])
	}
}

func TestMechanicFilingCapsNewItemsPerRun(t *testing.T) {
	path, _ := placeFixture(t)
	t.Setenv("TILLR_RUN_ID", "")
	root := scratch(t, "mechanic-cap-root")
	for i := 0; i < 8; i++ {
		if code, out := mechanicRequest(t, path, root, fmt.Sprintf("Repair number %d.\n", i), fmt.Sprintf("r:c%d", i), "run-cap"); code != 0 {
			t.Fatalf("filing %d: %d: %s", i, code, out)
		}
	}
	// Joining an open item creates nothing, so it does not count against the cap.
	if code, out := mechanicRequest(t, path, root, "Again.\n", "r:c0", "run-cap"); code != 0 {
		t.Fatalf("coalesced filing past the cap: %d: %s", code, out)
	}
	if code, out := mechanicRequest(t, path, root, "Ninth.\n", "r:c9", "run-cap"); code != 2 {
		t.Fatalf("ninth new item should exit 2, got %d: %s", code, out)
	}
	// Another run has its own count.
	if code, out := mechanicRequest(t, path, root, "Other run.\n", "r:c9", "run-other"); code != 0 {
		t.Fatalf("other run: %d: %s", code, out)
	}
	if code, out := mechanicRequest(t, path, root, "No run id.\n", "r:c10", ""); code != 2 {
		t.Fatalf("a mechanic filing with no run id should exit 2, got %d: %s", code, out)
	}
}

func TestDepAddByRecordsAddedByEvent(t *testing.T) {
	path, _ := placeFixture(t, "a", "b")
	if code, out := run(t, "dep", "--store", path, "--item", "0", "--add", "1", "--by", "mechanic", "--now", "2026-12-04T10:00:00Z"); code != 0 {
		t.Fatalf("dep: %d: %s", code, out)
	}
	deps := eventPayloads(t, path, "item.dep")
	if len(deps) != 1 || deps[0]["added_by"] != "mechanic" || fmt.Sprint(deps[0]["added"]) != "[1]" {
		t.Fatalf("want one item.dep with added_by mechanic, got %v", deps)
	}
	// An unchanged dependency appends nothing; without --by no item.dep is written.
	if code, out := run(t, "dep", "--store", path, "--item", "0", "--add", "1", "--by", "mechanic"); code != 0 {
		t.Fatalf("repeat dep: %d: %s", code, out)
	}
	if got := eventPayloads(t, path, "item.dep"); len(got) != 1 {
		t.Fatalf("repeat appended an event: %v", got)
	}
}
