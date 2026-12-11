package dirgc

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func seedLaneScratch(t *testing.T, laneRoot, lane, run string, size int, age time.Duration, now time.Time) string {
	t.Helper()
	dir := filepath.Join(laneRoot, lane, "scratch", run)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "blob"), []byte(strings.Repeat("x", size)), 0o644); err != nil {
		t.Fatal(err)
	}
	mt := now.Add(-age)
	if err := os.Chtimes(dir, mt, mt); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestSweepLaneScratchPerLaneByteCapEvictsOldestProtectsActive(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	laneRoot := t.TempDir()
	newest := seedLaneScratch(t, laneRoot, "lane-a", "run-3", 100, time.Hour, now)
	mid := seedLaneScratch(t, laneRoot, "lane-a", "run-2", 100, 2*time.Hour, now)
	oldest := seedLaneScratch(t, laneRoot, "lane-a", "run-1", 100, 3*time.Hour, now)
	active := seedLaneScratch(t, laneRoot, "lane-a", "run-active", 1000, 9*time.Hour, now)
	other := seedLaneScratch(t, laneRoot, "lane-b", "run-b", 150, 4*time.Hour, now)

	rep, err := SweepLaneScratch(context.Background(), ScratchSweepOptions{
		LaneRoot:           laneRoot,
		ActiveRuns:         map[string]bool{"run-active": true},
		MaxRunsPerLane:     10,
		MaxRunsPerLaneSet:  true,
		MaxBytesPerLane:    250,
		MaxBytesPerLaneSet: true,
		Now:                now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Pruned) != 1 || rep.Pruned[0].Path != oldest || rep.Pruned[0].Reason != "exceeds-lane-byte-cap" {
		t.Fatalf("pruned = %+v, want only %s by lane byte cap", rep.Pruned, oldest)
	}
	for _, keep := range []string{newest, mid, active, other} {
		if _, err := os.Stat(keep); err != nil {
			t.Errorf("%s should be kept: %v", keep, err)
		}
	}
	if _, err := os.Stat(oldest); !os.IsNotExist(err) {
		t.Errorf("oldest should be removed, err=%v", err)
	}
}

func TestSweepLaneScratchDefaultLaneByteCapAndLaneFilter(t *testing.T) {
	if DefaultMaxLaneScratchBytes <= 0 || DefaultMaxLaneScratchBytes > DefaultMaxScratchBytes {
		t.Fatalf("default lane cap %d not within (0, %d]", DefaultMaxLaneScratchBytes, DefaultMaxScratchBytes)
	}
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	laneRoot := t.TempDir()
	a1 := seedLaneScratch(t, laneRoot, "lane-a", "run-1", 10, time.Hour, now)
	a2 := seedLaneScratch(t, laneRoot, "lane-a", "run-2", 10, 2*time.Hour, now)
	b1 := seedLaneScratch(t, laneRoot, "lane-b", "run-1", 10, time.Hour, now)
	b2 := seedLaneScratch(t, laneRoot, "lane-b", "run-2", 10, 2*time.Hour, now)

	// Landing-style sweep: one lane only, keep only the newest run.
	_, err := SweepLaneScratch(context.Background(), ScratchSweepOptions{
		LaneRoot:          laneRoot,
		Lanes:             map[string]bool{"lane-a": true},
		MaxRunsPerLane:    1,
		MaxRunsPerLaneSet: true,
		Now:               now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(a2); !os.IsNotExist(err) {
		t.Errorf("lane-a older run should be removed, err=%v", err)
	}
	for _, keep := range []string{a1, b1, b2} {
		if _, err := os.Stat(keep); err != nil {
			t.Errorf("%s should be kept: %v", keep, err)
		}
	}
}

func TestSweepLaneScratchLaneByteCapSkipsLiveProcess(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	laneRoot := t.TempDir()
	live := seedLaneScratch(t, laneRoot, "lane-a", "run-live", 500, 5*time.Hour, now)
	fresh := seedLaneScratch(t, laneRoot, "lane-a", "run-new", 100, time.Hour, now)
	rep, err := SweepLaneScratch(context.Background(), ScratchSweepOptions{
		LaneRoot:           laneRoot,
		MaxBytesPerLane:    50,
		MaxBytesPerLaneSet: true,
		HasLiveProcess:     func(p string) bool { return p == live },
		Now:                now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(live); err != nil {
		t.Errorf("live-process scratch removed: %v", err)
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Errorf("newest run must always be retained: %v (%+v)", err, rep.Pruned)
	}
}
