package main_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestScheduleCLIRequestScheduleShowListAndApplyRoundTrip(t *testing.T) {
	db, _ := placeFixture(t, "a")
	root := scratch(t, "sched-root")
	now := "2026-12-02T00:00:00Z"
	nowTime, _ := time.Parse(time.RFC3339, now)
	wantDue := nowTime.Add(7 * 24 * time.Hour).UnixMilli()

	// 1. request --every without --due -> recur-without-due
	code, out := requestRun(t, "Check goal weekly.\n",
		"--store", db, "--root", root, "--title", "Weekly check", "--every", "7d", "--by", "owner", "--now", now)
	if code == 0 || !strings.Contains(out, `"recur-without-due"`) {
		t.Fatalf("request --every without --due: code=%d out=%s", code, out)
	}

	// 2. request --due +7d --by worker -> schedule-authority
	code, out = requestRun(t, "Check goal weekly.\n",
		"--store", db, "--root", root, "--title", "Weekly check", "--due", "+7d", "--by", "worker", "--now", now)
	if code == 0 || !strings.Contains(out, `"schedule-authority"`) {
		t.Fatalf("request --due by worker: code=%d out=%s", code, out)
	}

	// 3. request --due +7d --every 7d --by owner -> succeeds with due_at and recur_interval_ms
	code, out = requestRun(t, "Check goal weekly.\n",
		"--store", db, "--root", root, "--title", "Weekly check", "--due", "+7d", "--every", "7d", "--by", "owner", "--now", now)
	if code != 0 {
		t.Fatalf("request --due +7d --every 7d failed (%d): %s", code, out)
	}
	var reqEnv struct {
		Payload struct {
			ItemID          string `json:"item_id"`
			DueAt           *int64 `json:"due_at"`
			RecurIntervalMs *int64 `json:"recur_interval_ms"`
		} `json:"payload"`
	}
	if err := json.Unmarshal([]byte(out), &reqEnv); err != nil {
		t.Fatal(err)
	}
	itemID := reqEnv.Payload.ItemID
	if reqEnv.Payload.DueAt == nil || *reqEnv.Payload.DueAt != wantDue {
		t.Fatalf("due_at = %v, want %d", reqEnv.Payload.DueAt, wantDue)
	}
	if reqEnv.Payload.RecurIntervalMs == nil || *reqEnv.Payload.RecurIntervalMs != 604800000 {
		t.Fatalf("recur_interval_ms = %v, want 604800000", reqEnv.Payload.RecurIntervalMs)
	}

	// 4. show projects due_at and recur_interval_ms
	code, showOut := run(t, "show", "--store", db, "--item", itemID, "--root", root)
	if code != 0 {
		t.Fatalf("show failed (%d): %s", code, showOut)
	}
	var showEnv struct {
		Payload map[string]any `json:"payload"`
	}
	if err := json.Unmarshal(showOut, &showEnv); err != nil {
		t.Fatal(err)
	}
	if int64(showEnv.Payload["due_at"].(float64)) != wantDue || int64(showEnv.Payload["recur_interval_ms"].(float64)) != 604800000 {
		t.Fatalf("show payload = %s", showOut)
	}

	// 5. apply round-trip of show output without --by succeeds
	delete(showEnv.Payload, "intake_source")
	rtEnvelope := map[string]any{
		"record_version": 1,
		"kind":           "item.record",
		"id":             "item-" + itemID,
		"producer":       map[string]any{"system": "tillr", "utility": "item", "version": "0.1.0"},
		"created_at":     now,
		"payload":        showEnv.Payload,
	}
	rtBytes, err := json.Marshal(rtEnvelope)
	if err != nil {
		t.Fatal(err)
	}
	rtFile := filepath.Join(scratch(t, "rt"), "item.json")
	if err := os.WriteFile(rtFile, rtBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if code, outBytes := run(t, "apply", "--store", db, "--input", rtFile, "--now", now); code != 0 {
		t.Fatalf("unchanged apply round-trip failed (%d): %s", code, outBytes)
	}

	// 6. list projects due_at and recur_interval_ms (omitted on unscheduled item), and --table shows short hint
	code, listOut := run(t, "list", "--store", db)
	if code != 0 {
		t.Fatalf("list failed (%d): %s", code, listOut)
	}
	if !strings.Contains(string(listOut), `"due_at"`) || !strings.Contains(string(listOut), `"recur_interval_ms":604800000`) {
		t.Fatalf("list JSON missing schedule fields: %s", listOut)
	}
	code, tableOut := run(t, "list", "--store", db, "--table")
	if code != 0 {
		t.Fatalf("list --table failed (%d): %s", code, tableOut)
	}
	if !strings.Contains(string(tableOut), "2026-12-09T00:00:00Z · every 7d") {
		t.Fatalf("list --table missing schedule hint:\n%s", tableOut)
	}

	// 7. schedule mutator: push out with whale, refuse worker, clear with owner
	code, schedOut := run(t, "schedule", "--store", db, "--item", itemID, "--due", "2026-12-15T00:00:00Z", "--by", "worker", "--now", now)
	if code == 0 || !strings.Contains(string(schedOut), `"schedule-authority"`) {
		t.Fatalf("schedule by worker: code=%d out=%s", code, schedOut)
	}
	code, schedOut = run(t, "schedule", "--store", db, "--item", itemID, "--due", "2026-12-15T00:00:00Z", "--by", "whale", "--now", now)
	if code != 0 {
		t.Fatalf("schedule by whale failed (%d): %s", code, schedOut)
	}
	pushedDue, _ := time.Parse(time.RFC3339, "2026-12-15T00:00:00Z")
	if !strings.Contains(string(schedOut), `"due_at":`) {
		t.Fatalf("schedule response missing due_at: %s", schedOut)
	}
	_ = pushedDue

	// Clear both via empty string
	code, schedOut = run(t, "schedule", "--store", db, "--item", itemID, "--due", "", "--every", "", "--by", "owner", "--now", now)
	if code != 0 {
		t.Fatalf("schedule clear failed (%d): %s", code, schedOut)
	}
	if strings.Contains(string(schedOut), `"due_at"`) || strings.Contains(string(schedOut), `"recur_interval_ms"`) {
		t.Fatalf("cleared schedule still has fields: %s", schedOut)
	}
}
