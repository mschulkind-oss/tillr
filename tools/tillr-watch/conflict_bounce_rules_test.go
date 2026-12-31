package main

import (
	"testing"
	"time"
)

func TestDrainConflictHotspotRule(t *testing.T) {
	rule := loadShippedRuleForTest(t, "drain-conflict-hotspot")
	t0 := time.Date(2026, 12, 31, 21, 0, 0, 0, time.UTC)
	s, e, now := openRuleEvalStore(t, rule, t0)

	appendRuleTestEvent(t, s, "land.conflict-path", "item", "item-1", t0, map[string]any{
		"path":                   "docs/roadmap.md",
		"item_id":                "item-1",
		"run_id":                 "run-1",
		"in_regenerator_derived": false,
	})
	if notices := pendingAtRule(t, e, now, t0.Add(time.Minute)); len(notices) != 0 {
		t.Fatalf("unexpected alert for 1 item: %+v", notices)
	}

	appendRuleTestEvent(t, s, "land.conflict-path", "item", "item-2", t0.Add(10*time.Minute), map[string]any{
		"path":                   "docs/roadmap.md",
		"item_id":                "item-2",
		"run_id":                 "run-2",
		"in_regenerator_derived": false,
	})
	if notices := pendingAtRule(t, e, now, t0.Add(11*time.Minute)); len(notices) != 1 {
		t.Fatalf("want 1 hotspot alert for 2 distinct items, got %d: %+v", len(notices), notices)
	}
}

func TestDrainRegeneratorConflictHotspotRule(t *testing.T) {
	rule := loadShippedRuleForTest(t, "drain-regenerator-conflict-hotspot")
	t0 := time.Date(2026, 12, 31, 21, 0, 0, 0, time.UTC)
	s, e, now := openRuleEvalStore(t, rule, t0)

	appendRuleTestEvent(t, s, "land.conflict-path", "item", "item-1", t0, map[string]any{
		"path":                   "dist/generated.ts",
		"item_id":                "item-1",
		"run_id":                 "run-1",
		"in_regenerator_derived": true,
		"regenerator_id":         "codegen",
	})
	if notices := pendingAtRule(t, e, now, t0.Add(time.Second)); len(notices) != 1 {
		t.Fatalf("want immediate regenerator hotspot alert, got %d: %+v", len(notices), notices)
	}
}

func TestDrainDirtyLaneSentinelRule(t *testing.T) {
	rule := loadShippedRuleForTest(t, "drain-dirty-lane-sentinel")
	t0 := time.Date(2026, 12, 31, 21, 0, 0, 0, time.UTC)
	s, e, now := openRuleEvalStore(t, rule, t0)

	appendRuleTestEvent(t, s, "drain.lane-refused", "lane", "lane-1", t0, map[string]any{
		"lane_id":        "lane-1",
		"reason":         "lane-holds-uncommitted-work",
		"untracked_file": ".nobackup",
		"left_by":        "run-1",
	})
	if notices := pendingAtRule(t, e, now, t0.Add(time.Minute)); len(notices) != 0 {
		t.Fatalf("unexpected alert for 1 lane: %+v", notices)
	}

	appendRuleTestEvent(t, s, "drain.lane-refused", "lane", "lane-2", t0.Add(2*time.Minute), map[string]any{
		"lane_id":        "lane-2",
		"reason":         "lane-holds-uncommitted-work",
		"untracked_file": ".nobackup",
		"left_by":        "run-2",
	})
	if notices := pendingAtRule(t, e, now, t0.Add(3*time.Minute)); len(notices) != 1 {
		t.Fatalf("want 1 dirty-lane sentinel alert for 2 lanes, got %d: %+v", len(notices), notices)
	}
}

func TestDrainPostGateBounceRule(t *testing.T) {
	rule := loadShippedRuleForTest(t, "drain-post-gate-bounce")
	t0 := time.Date(2026, 12, 31, 21, 0, 0, 0, time.UTC)
	s, e, now := openRuleEvalStore(t, rule, t0)

	appendRuleTestEvent(t, s, "gate.verdict", "run", "run-1", t0, map[string]any{
		"item_id": "item-bounce",
		"run_id":  "run-1",
		"result":  "pass",
	})
	if notices := pendingAtRule(t, e, now, t0.Add(time.Minute)); len(notices) != 0 {
		t.Fatalf("unexpected alert after 1 pass: %+v", notices)
	}

	appendRuleTestEvent(t, s, "gate.verdict", "run", "run-2", t0.Add(5*time.Minute), map[string]any{
		"item_id": "item-bounce",
		"run_id":  "run-2",
		"result":  "pass",
	})
	if notices := pendingAtRule(t, e, now, t0.Add(6*time.Minute)); len(notices) != 1 {
		t.Fatalf("want 1 post-gate bounce alert after 2 consecutive passes, got %d: %+v", len(notices), notices)
	}

	appendRuleTestEvent(t, s, "land.landing", "item", "item-bounce", t0.Add(10*time.Minute), map[string]any{
		"item_id": "item-bounce",
		"run_id":  "run-2",
		"result":  "landed",
	})
	if notices := pendingAtRule(t, e, now, t0.Add(11*time.Minute)); len(notices) != 0 {
		t.Fatalf("bounce alert did not clear on landed: %+v", notices)
	}
}
