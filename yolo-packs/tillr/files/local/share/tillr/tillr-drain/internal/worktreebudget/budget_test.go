package worktreebudget

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr/settings"
)

func TestMeasureRunLogsTier2Storage(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte("[storage]\nscratch_dir = \"scratch\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TILLR_SCRATCH_DIR", "")
	loop, err := settings.Tier2Path(root, "loop", os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(loop, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(loop, "run.log"), make([]byte, 321), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := MeasureRunLogs(root); got != 321 {
		t.Fatalf("MeasureRunLogs = %d, want 321", got)
	}
}

func TestMeasureLaneRootAndRunLogs(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	laneRoot := filepath.Join(root, ".tillr", "items")

	// Hidden dir is skipped.
	if err := os.MkdirAll(filepath.Join(laneRoot, ".hidden", "worktree"), 0o755); err != nil {
		t.Fatal(err)
	}

	// item-a: in-use with worktree (100B) and scratch (250B).
	wtA := filepath.Join(laneRoot, "item-a", "worktree")
	scA := filepath.Join(laneRoot, "item-a", "scratch", "run-a-1")
	if err := os.MkdirAll(wtA, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(scA, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wtA, "main.go"), make([]byte, 100), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(scA, "build.bin"), make([]byte, 250), 0o644); err != nil {
		t.Fatal(err)
	}

	// item-b: idle with worktree (50B) and durable (400B).
	wtB := filepath.Join(laneRoot, "item-b", "worktree")
	duB := filepath.Join(laneRoot, "item-b", "durable", "run-b-1")
	if err := os.MkdirAll(wtB, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(duB, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wtB, "file.txt"), make([]byte, 50), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(duB, "tmp.out"), make([]byte, 400), 0o644); err != nil {
		t.Fatal(err)
	}

	// Run logs under .tillr/loop.
	logDir := filepath.Join(root, ".tillr", "loop", "run-a-1")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(logDir, "run.log"), make([]byte, 777), 0o644); err != nil {
		t.Fatal(err)
	}

	snap, err := MeasureLaneRoot(laneRoot, map[string]bool{"item-a": true})
	if err != nil {
		t.Fatalf("MeasureLaneRoot: %v", err)
	}
	snap.RunLogBytes = MeasureRunLogs(root)

	if snap.OnDisk != 2 || snap.InUse != 1 || snap.Idle != 1 {
		t.Fatalf("counts = (onDisk=%d, inUse=%d, idle=%d), want (2, 1, 1)", snap.OnDisk, snap.InUse, snap.Idle)
	}
	if snap.WorktreeBytes != 150 || snap.ScratchBytes != 650 || snap.TotalBytes != 800 {
		t.Fatalf("bytes = (wt=%d, sc=%d, total=%d), want (150, 650, 800)", snap.WorktreeBytes, snap.ScratchBytes, snap.TotalBytes)
	}
	if snap.RunLogBytes != 777 {
		t.Fatalf("RunLogBytes = %d, want 777", snap.RunLogBytes)
	}
	if len(snap.LargestScratch) != 2 || snap.LargestScratch[0].RunID != "run-b-1" || snap.LargestScratch[0].Bytes != 400 || snap.LargestScratch[0].InUse {
		t.Fatalf("unexpected LargestScratch: %+v", snap.LargestScratch)
	}
	if len(snap.LargestWorktrees) != 2 || snap.LargestWorktrees[0].Path != wtA || snap.LargestWorktrees[0].Bytes != 100 || !snap.LargestWorktrees[0].InUse {
		t.Fatalf("unexpected LargestWorktrees[0]: %+v", snap.LargestWorktrees)
	}
	if snap.LargestWorktrees[1].Path != wtB || snap.LargestWorktrees[1].Bytes != 50 || snap.LargestWorktrees[1].InUse {
		t.Fatalf("unexpected LargestWorktrees[1]: %+v", snap.LargestWorktrees)
	}
	if got := FormatDirList(snap.LargestWorktrees); got != wtA+" (100 B, in use), "+wtB+" (50 B, idle)" {
		t.Fatalf("FormatDirList(LargestWorktrees) = %q", got)
	}
	if snap.DiskBudgetBytes = 500; snap.DiskBoundHolding() {
		t.Fatalf("DiskBoundHolding() = true when Idle=1, want false")
	}
	snap.Idle = 0
	if !snap.DiskBoundHolding() {
		t.Fatalf("DiskBoundHolding() = false when Idle=0 and TotalBytes >= DiskBudgetBytes, want true")
	}
}

func TestFormatBytes(t *testing.T) {
	t.Parallel()
	if got := FormatBytes(512); got != "512 B" {
		t.Fatalf("FormatBytes(512) = %q", got)
	}
	if got := FormatBytes(2 * 1024 * 1024); got != "2.0 MiB" {
		t.Fatalf("FormatBytes(2MiB) = %q", got)
	}
	if got := FormatBytes(4 * 1024 * 1024 * 1024); got != "4.0 GiB" {
		t.Fatalf("FormatBytes(4GiB) = %q", got)
	}
}

func TestMeasureLaneRootIncludesNodeCheckoutsAndScratch(t *testing.T) {
	t.Parallel()
	laneRoot := t.TempDir()
	nodeDir := filepath.Join(laneRoot, "item-a", "nodes", "work-p1-12345678")
	if err := os.MkdirAll(filepath.Join(nodeDir, "worktree"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nodeDir, "worktree", "f.txt"), make([]byte, 120), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(nodeDir, "scratch", "run-1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nodeDir, "scratch", "run-1", "out.bin"), make([]byte, 300), 0o644); err != nil {
		t.Fatal(err)
	}

	snap, err := MeasureLaneRoot(laneRoot, map[string]bool{"item-a": true})
	if err != nil {
		t.Fatalf("MeasureLaneRoot: %v", err)
	}
	if snap.OnDisk != 1 || snap.InUse != 1 || snap.Idle != 0 {
		t.Fatalf("counts = (onDisk=%d, inUse=%d, idle=%d), want (1, 1, 0)", snap.OnDisk, snap.InUse, snap.Idle)
	}
	if snap.WorktreeBytes != 120 || snap.ScratchBytes != 300 || snap.TotalBytes != 420 {
		t.Fatalf("bytes = (wt=%d, sc=%d, total=%d), want (120, 300, 420)", snap.WorktreeBytes, snap.ScratchBytes, snap.TotalBytes)
	}
}

func TestMeasureLaneRootIncludesTopLevelLogsAndDotDirs(t *testing.T) {
	t.Parallel()
	laneRoot := t.TempDir()

	// Top-level item-*/*.log files (including an item dir with only a log).
	itemA := filepath.Join(laneRoot, "item-a")
	if err := os.MkdirAll(filepath.Join(itemA, "worktree"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(itemA, "worktree", "main.go"), make([]byte, 100), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(itemA, "run-a-1.log"), make([]byte, 250), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(itemA, "brief.md"), make([]byte, 99), 0o644); err != nil {
		t.Fatal(err)
	}

	itemLogOnly := filepath.Join(laneRoot, "item-log-only")
	if err := os.MkdirAll(itemLogOnly, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(itemLogOnly, "run-only.log"), make([]byte, 150), 0o644); err != nil {
		t.Fatal(err)
	}

	// Dot-directories under laneRoot (.rolling/, .revert/, .replay/).
	for _, tc := range []struct {
		dir  string
		file string
		size int
	}{
		{".rolling", "snapshot.tar", 400},
		{".revert", "patch.diff", 300},
		{".replay", "trace.bin", 200},
	} {
		p := filepath.Join(laneRoot, tc.dir, "sub")
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, tc.file), make([]byte, tc.size), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	snap, err := MeasureLaneRoot(laneRoot, map[string]bool{"item-a": true})
	if err != nil {
		t.Fatalf("MeasureLaneRoot: %v", err)
	}
	if snap.OnDisk != 1 || snap.InUse != 1 || snap.Idle != 0 {
		t.Fatalf("counts = (onDisk=%d, inUse=%d, idle=%d), want (1, 1, 0)", snap.OnDisk, snap.InUse, snap.Idle)
	}
	if snap.WorktreeBytes != 100 || snap.ScratchBytes != 0 {
		t.Fatalf("bytes = (wt=%d, sc=%d), want (100, 0)", snap.WorktreeBytes, snap.ScratchBytes)
	}
	// TotalBytes = 100 (wt) + 250 (item-a log) + 150 (item-log-only log) + 400 (.rolling) + 300 (.revert) + 200 (.replay) = 1400.
	if snap.TotalBytes != 1400 {
		t.Fatalf("TotalBytes = %d, want 1400", snap.TotalBytes)
	}
	if got := snap.Items["item-a"].TotalBytes; got != 350 {
		t.Fatalf("Items[item-a].TotalBytes = %d, want 350", got)
	}
	if got := snap.Items["item-log-only"].TotalBytes; got != 150 {
		t.Fatalf("Items[item-log-only].TotalBytes = %d, want 150", got)
	}
	for _, hidden := range []string{".rolling", ".revert", ".replay"} {
		if _, ok := snap.Items[hidden]; ok {
			t.Fatalf("dot-dir %s should not appear in snap.Items", hidden)
		}
	}
}

func TestMeasureLaneRootSkipsHeavyDepDirsAndPreservePaths(t *testing.T) {
	t.Parallel()
	laneRoot := t.TempDir()
	wt := filepath.Join(laneRoot, "item-js", "worktree")
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt, "index.ts"), make([]byte, 128), 0o644); err != nil {
		t.Fatal(err)
	}
	// Heavy standard dep directories that must be skipped via filepath.SkipDir.
	for _, rel := range []string{
		filepath.Join("node_modules", "pkg", "big.js"),
		filepath.Join(".venv", "lib", "python.so"),
		filepath.Join("target", "debug", "crate.rlib"),
		filepath.Join("web", "node_modules", "nested.js"),
		filepath.Join("custom-cache", "blob.bin"),
		filepath.Join("frontend", "dist", "bundle.js"),
	} {
		p := filepath.Join(wt, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, make([]byte, 50000), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Without extra preservePaths: target, node_modules, and .venv are counted
	// alongside custom-cache and frontend/dist.
	snapDefault, err := MeasureLaneRoot(laneRoot, map[string]bool{"item-js": true})
	if err != nil {
		t.Fatalf("MeasureLaneRoot default: %v", err)
	}
	if snapDefault.WorktreeBytes != 128+300000 {
		t.Fatalf("default WorktreeBytes = %d, want %d (index.ts + all 6 dirs)", snapDefault.WorktreeBytes, 128+300000)
	}

	// With configured preservePaths: custom-cache and frontend/dist are skipped.
	snapCustom, err := MeasureLaneRoot(laneRoot, map[string]bool{"item-js": true}, "custom-cache", "frontend/dist")
	if err != nil {
		t.Fatalf("MeasureLaneRoot custom: %v", err)
	}
	if snapCustom.WorktreeBytes != 128+200000 {
		t.Fatalf("custom WorktreeBytes = %d, want %d (preservePaths skipped)", snapCustom.WorktreeBytes, 128+200000)
	}
}

func TestMeasureLaneRootSkipsRemovingDir(t *testing.T) {
	t.Parallel()
	laneRoot := t.TempDir()
	removing := filepath.Join(laneRoot, ".removing", "rm-old", "tree")
	if err := os.MkdirAll(removing, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(removing, "big.bin"), make([]byte, 8192), 0o644); err != nil {
		t.Fatal(err)
	}
	snap, err := MeasureLaneRoot(laneRoot, nil)
	if err != nil {
		t.Fatal(err)
	}
	if snap.TotalBytes != 0 {
		t.Fatalf("TotalBytes = %d, want .removing excluded", snap.TotalBytes)
	}
}

func TestMeasureLaneRootSkipsPoolLanesDir(t *testing.T) {
	t.Parallel()
	laneRoot := t.TempDir()

	slot0 := filepath.Join(laneRoot, ".pool-lanes", "slot-0")
	if err := os.MkdirAll(slot0, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(slot0, "big.bin"), make([]byte, 8192), 0o644); err != nil {
		t.Fatal(err)
	}

	itemDir := filepath.Join(laneRoot, "item-live")
	if err := os.MkdirAll(itemDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(slot0, filepath.Join(itemDir, "worktree")); err != nil {
		t.Fatal(err)
	}

	snap, err := MeasureLaneRoot(laneRoot, map[string]bool{"item-live": true})
	if err != nil {
		t.Fatalf("MeasureLaneRoot: %v", err)
	}
	if _, ok := snap.Items[".pool-lanes"]; ok {
		t.Fatalf(".pool-lanes must never appear in snap.Items")
	}
	if snap.TotalBytes >= 8192 {
		t.Fatalf("TotalBytes = %d, expected .pool-lanes (8192 bytes) to be skipped", snap.TotalBytes)
	}
}
