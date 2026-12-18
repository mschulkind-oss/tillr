package drain

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSweepLaneScratchForAttemptAndLandingProtectsActive(t *testing.T) {
	f := newRefusalLoopFixtureWithLanes(t, 1, "lane-1")
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	l := &Loop{cfg: LoopConfig{
		Root:     f.root,
		Store:    f.storePath,
		LaneRoot: f.laneRoot,
		Lanes:    []string{"lane-1"},
		Report:   &bytes.Buffer{},
		Now:      func() time.Time { return now },
	}, active: map[string]bool{"run-active": true}}

	seed := func(lane, run string, size int, age time.Duration) string {
		dir := filepath.Join(f.laneRoot, lane, "scratch", run)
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
	exists := func(p string) bool { _, err := os.Stat(p); return err == nil }

	newest := seed("item-x", "run-new", 10, time.Hour)
	older := seed("item-x", "run-old", 10, 2*time.Hour)
	active := seed("item-x", "run-active", 10, 9*time.Hour)
	otherLane := seed("item-y", "run-old", 10, 8*time.Hour)
	otherNew := seed("item-y", "run-new", 10, time.Hour)

	ctx := context.Background()
	// Attempt completion (default count cap of 2 keeps both): nothing evicted.
	l.sweepLaneScratchFor(ctx, 0, "item-x")
	if !exists(older) || !exists(newest) {
		t.Fatalf("attempt-completion sweep under the cap must keep runs")
	}

	// Item landing: only the landed item's lane is trimmed to the newest run.
	l.sweepLaneScratchFor(ctx, 1, "item-x")
	if exists(older) {
		t.Errorf("landing sweep should remove the older completed scratch")
	}
	if !exists(newest) || !exists(active) {
		t.Errorf("landing sweep must keep the newest and active run scratch")
	}
	if !exists(otherLane) || !exists(otherNew) {
		t.Errorf("landing sweep must not touch other lanes")
	}
}

// TestSweepLaneScratchCanceledLoopIsNotReportedAsFailure ensures a sweep cut
// short by a stopping loop (SIGTERM / canceled context) is quiet rather than a
// reported sweep failure.
func TestSweepLaneScratchCanceledLoopIsNotReportedAsFailure(t *testing.T) {
	f := newRefusalLoopFixtureWithLanes(t, 1, "lane-1")
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	var report bytes.Buffer
	l := &Loop{cfg: LoopConfig{
		Root:     f.root,
		Store:    f.storePath,
		LaneRoot: f.laneRoot,
		Lanes:    []string{"lane-1"},
		Report:   &report,
		Now:      func() time.Time { return now },
	}, active: map[string]bool{}}

	dir := filepath.Join(f.laneRoot, "lane-1", "scratch", "run-old")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "blob"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	mt := now.Add(-9 * time.Hour)
	if err := os.Chtimes(dir, mt, mt); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	l.sweepLaneScratchFor(ctx, 1, "lane-1")
	if strings.Contains(report.String(), "sweep failed") {
		t.Fatalf("canceled sweep reported as failure: %q", report.String())
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("canceled sweep must not remove scratch: %v", err)
	}
}
