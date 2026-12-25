package main

import (
	"strings"
	"testing"
	"time"
)

// examiningDomain is a store snapshot with one examining lane, plus a retained and a
// preserved lane that must not count as examining, and a dead examining lane.
func examiningDomain(now time.Time) *storeDomain {
	return &storeDomain{
		items: []storeItem{
			{ItemID: "item-gate", State: "in-queue", Title: "gated"},
			{ItemID: "item-retained", State: "in-queue", Title: "retained"},
			{ItemID: "item-dead", State: "in-queue", Title: "dead"},
		},
		lanes: []storeLane{
			{LaneID: "lane-examining", State: "idle", RetentionState: laneRetentionExamining, RunID: "run-gate"},
			{LaneID: "lane-retained", State: "idle", RetentionState: "retaining-candidate", RunID: "run-retained"},
			{LaneID: "lane-preserved", State: "idle", RetentionState: "preserved", RunID: "run-preserved"},
			{LaneID: "lane-dead", State: "idle", RetentionState: laneRetentionExamining, RunID: "run-dead"},
		},
		runs: []storeRun{
			{RunID: "run-gate", ItemID: "item-gate", LaneID: "lane-examining", State: "succeeded", StartedAtMS: now.Add(-7 * time.Minute).UnixMilli()},
			{RunID: "run-retained", ItemID: "item-retained", LaneID: "lane-retained", State: "succeeded", StartedAtMS: now.Add(-time.Minute).UnixMilli()},
			{RunID: "run-preserved", ItemID: "item-retained", LaneID: "lane-preserved", State: "succeeded", StartedAtMS: now.Add(-time.Minute).UnixMilli()},
			{RunID: "run-dead", ItemID: "item-dead", LaneID: "lane-dead", State: "succeeded", StartedAtMS: now.Add(-time.Minute).UnixMilli()},
		},
		deadRuns: func() (map[string]bool, error) {
			return map[string]bool{"run-dead": true}, nil
		},
	}
}

func TestRunningCountsExaminingLanesAsOccupied(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	d := examiningDomain(now)
	p := buildRunningPayload(now, snapshot{SchemaVersion: 1, Source: sourceStore}, d, map[string]gateVerdict{}, loopResult{}, 0, t.TempDir())
	if err := reconcileRunningOrphans(&p, d, t.TempDir()); err != nil {
		t.Fatalf("reconcileRunningOrphans: %v", err)
	}
	if p.Lanes.Examining != 1 {
		t.Fatalf("Lanes.Examining = %d, want 1; examining=%+v", p.Lanes.Examining, p.Examining)
	}
	if p.Lanes.Occupied != p.Lanes.Leased+p.Lanes.Examining || p.Lanes.Occupied != 1 {
		t.Fatalf("Lanes.Occupied = %d, want leased(%d)+examining(%d)", p.Lanes.Occupied, p.Lanes.Leased, p.Lanes.Examining)
	}
	if len(p.Examining) != 1 || p.Examining[0].LaneID != "lane-examining" || p.Examining[0].ItemID != "item-gate" {
		t.Fatalf("Examining = %+v, want the gated lane only", p.Examining)
	}
	if p.Examining[0].ElapsedMS == nil || *p.Examining[0].ElapsedMS != 7*60*1000 {
		t.Fatalf("Examining[0].ElapsedMS = %v, want 420000", p.Examining[0].ElapsedMS)
	}
}

func TestRunningRetainedAndPreservedLanesAreNotExamining(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	d := examiningDomain(now)
	p := buildRunningPayload(now, snapshot{SchemaVersion: 1, Source: sourceStore}, d, map[string]gateVerdict{}, loopResult{}, 0, t.TempDir())
	if err := reconcileRunningOrphans(&p, d, t.TempDir()); err != nil {
		t.Fatalf("reconcileRunningOrphans: %v", err)
	}
	for _, ex := range p.Examining {
		if ex.LaneID == "lane-retained" || ex.LaneID == "lane-preserved" {
			t.Fatalf("retained or preserved lane %s counted as examining", ex.LaneID)
		}
	}
	for _, id := range []string{"lane-retained", "lane-preserved"} {
		if !containsString(p.Lanes.Idle, id) {
			t.Fatalf("Lanes.Idle = %v, want %s idle", p.Lanes.Idle, id)
		}
	}
}

func TestRunningDeadExaminingLaneIsIdleNotOccupied(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	d := examiningDomain(now)
	p := buildRunningPayload(now, snapshot{SchemaVersion: 1, Source: sourceStore}, d, map[string]gateVerdict{}, loopResult{}, 0, t.TempDir())
	if err := reconcileRunningOrphans(&p, d, t.TempDir()); err != nil {
		t.Fatalf("reconcileRunningOrphans: %v", err)
	}
	for _, ex := range p.Examining {
		if ex.LaneID == "lane-dead" {
			t.Fatalf("dead examining lane counted as examining: %+v", ex)
		}
	}
	if !containsString(p.Lanes.Idle, "lane-dead") {
		t.Fatalf("Lanes.Idle = %v, want lane-dead idle", p.Lanes.Idle)
	}
}

func TestStatuslineNamesExaminingGateAndLongAge(t *testing.T) {
	p := statuslinePayload{ExaminingLanes: 1, OccupiedLanes: 1, MaxExaminingAgeMS: 420_000, TargetLanes: 2}
	text := formatStatuslineText(p, true, "", false, time.Now())
	if !strings.Contains(text, "1 gating") {
		t.Fatalf("statusline %q has no examining count", text)
	}
	if !strings.Contains(text, "gate age") {
		t.Fatalf("statusline %q has no gate age for a 7 minute examination", text)
	}
	short := formatStatuslineText(statuslinePayload{ExaminingLanes: 1, MaxExaminingAgeMS: 1000, TargetLanes: 2}, true, "", false, time.Now())
	if strings.Contains(short, "gate age") {
		t.Fatalf("statusline %q names a gate age under the long threshold", short)
	}
}

func containsString(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}
