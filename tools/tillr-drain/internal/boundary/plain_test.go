package boundary

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTakePlainBoundaryAndCompare(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	root := filepath.Join(tmp, "root")
	laneRoot := filepath.Join(tmp, "lanes")
	storePath := filepath.Join(root, ".tillr", "store.db")

	if err := os.MkdirAll(filepath.Join(root, ".tillr", "loop", "run-1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "definition.json"), []byte(`{"name":"demo"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(storePath, []byte("sqlite-main"), 0o644); err != nil {
		t.Fatal(err)
	}

	targetLane := filepath.Join(laneRoot, "item-1")
	idleLane := filepath.Join(laneRoot, "item-2")
	siblingLane := filepath.Join(laneRoot, "item-3")
	for _, d := range []string{
		filepath.Join(targetLane, "work"),
		filepath.Join(targetLane, "scratch", "run-1"),
		filepath.Join(targetLane, "durable", "run-1"),
		filepath.Join(targetLane, "nodes", "run-1"),
		idleLane,
		siblingLane,
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(d)
		}
	}
	if err := os.WriteFile(filepath.Join(targetLane, "brief.md"), []byte("brief"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(idleLane, "note.txt"), []byte("idle"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(siblingLane, "work.txt"), []byte("sib"), 0o644); err != nil {
		t.Fatal(err)
	}

	spec := PlainBoundarySpec{
		Root:        root,
		LaneRoot:    laneRoot,
		Store:       storePath,
		Targets:     []string{targetLane},
		Lanes:       []string{idleLane},
		SiblingDirs: []string{siblingLane},
		WorkingDir:  "work",
		RunID:       "run-1",
	}

	before, err := TakePlainBoundary(ctx, spec)
	if err != nil {
		t.Fatalf("TakePlainBoundary(before): %v", err)
	}

	// Allowed writes: target work dir, scratch, durable, nodes, .tillr/loop, SQLite WAL/SHM, active SiblingDirs.
	for _, p := range []string{
		filepath.Join(targetLane, "work", "output.txt"),
		filepath.Join(targetLane, "scratch", "run-1", "trace.log"),
		filepath.Join(targetLane, "durable", "run-1", "legacy.log"),
		filepath.Join(targetLane, "nodes", "run-1", "meta.json"),
		filepath.Join(root, ".tillr", "loop", "run-1", "boundary.before.json"),
		storePath + "-wal",
		storePath + "-shm",
		filepath.Join(siblingLane, "sibling-output.txt"),
	} {
		if err := os.WriteFile(p, []byte("allowed"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	afterAllowed, err := TakePlainBoundary(ctx, spec)
	if err != nil {
		t.Fatalf("TakePlainBoundary(afterAllowed): %v", err)
	}
	violations, err := ComparePlain(before, afterAllowed)
	if err != nil {
		t.Fatalf("ComparePlain(allowed): %v", err)
	}
	if len(violations) != 0 {
		t.Fatalf("expected zero violations for allowed writes, got %+v", violations)
	}

	// Disallowed writes: <root>/definition.json, idle lane, target brief.md.
	if err := os.WriteFile(filepath.Join(root, "definition.json"), []byte(`{"name":"mutated"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(idleLane, "note.txt"), []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(targetLane, "brief.md"), []byte("rewritten"), 0o644); err != nil {
		t.Fatal(err)
	}

	afterBad, err := TakePlainBoundary(ctx, spec)
	if err != nil {
		t.Fatalf("TakePlainBoundary(afterBad): %v", err)
	}
	violations, err = ComparePlain(before, afterBad)
	if err != nil {
		t.Fatalf("ComparePlain(bad): %v", err)
	}
	if len(violations) != 3 {
		t.Fatalf("expected 3 violations, got %d: %+v", len(violations), violations)
	}
}

func TestPlainBoundarySymlinkNoFollowAndFailClosed(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	dir := filepath.Join(tmp, "dir")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Dangling symlink must be recorded via Readlink, never followed.
	linkPath := filepath.Join(dir, "dangling")
	if err := os.Symlink("/nonexistent/target", linkPath); err != nil {
		t.Fatal(err)
	}
	snap, err := SnapshotPlainDir(ctx, dir)
	if err != nil {
		t.Fatalf("SnapshotPlainDir with dangling symlink: %v", err)
	}
	entries := snap.Trees["target"].Entries
	if len(entries) != 1 || entries[0].Kind != "symlink" || entries[0].LinkTarget != "/nonexistent/target" {
		t.Fatalf("unexpected symlink entry: %+v", entries)
	}

	// Safety bound overflow: MaxEntries.
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := TakePlainBoundary(ctx, PlainBoundarySpec{Dir: dir, MaxEntries: 1}); err == nil || !strings.Contains(err.Error(), "exceeded 1 entries") {
		t.Fatalf("expected entry limit error, got %v", err)
	}
	// Safety bound overflow: MaxBytes.
	if _, err := TakePlainBoundary(ctx, PlainBoundarySpec{Dir: dir, MaxBytes: 2}); err == nil || !strings.Contains(err.Error(), "exceeded 2 bytes") {
		t.Fatalf("expected byte limit error, got %v", err)
	}

	// Unreadable root fails closed.
	if _, err := SnapshotPlainDir(ctx, filepath.Join(tmp, "missing-dir")); err == nil {
		t.Fatalf("expected error on missing directory")
	}
	if os.Geteuid() != 0 {
		unreadable := filepath.Join(dir, "secret.txt")
		if err := os.WriteFile(unreadable, []byte("secret"), 0o000); err != nil {
			t.Fatal(err)
		}
		if _, err := SnapshotPlainDir(ctx, dir); err == nil {
			t.Fatalf("expected error on unreadable file")
		}
	}
}

func TestCheckPlainWriteScopeAndSymlinkEscape(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	root := filepath.Join(tmp, "root")
	work := filepath.Join(tmp, "work")
	if err := os.MkdirAll(filepath.Join(root, "config", "tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, DenyListPath), []byte(`{"entries":[{"path":".tillr","reason":"loop state"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(work, "allowed"), 0o755); err != nil {
		t.Fatal(err)
	}

	before, err := SnapshotPlainDir(ctx, work)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Inside write_scope: passes.
	if err := os.WriteFile(filepath.Join(work, "allowed", "out.txt"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	afterOK, err := SnapshotPlainDir(ctx, work)
	if err != nil {
		t.Fatal(err)
	}
	if detail, err := CheckPlainWriteScope(before, afterOK, work, []string{"allowed"}, root); err != nil || detail != "" {
		t.Fatalf("expected clean write_scope, got detail=%q err=%v", detail, err)
	}

	// 2. Outside write_scope: refused.
	if err := os.WriteFile(filepath.Join(work, "outside.txt"), []byte("bad"), 0o644); err != nil {
		t.Fatal(err)
	}
	afterScope, err := SnapshotPlainDir(ctx, work)
	if err != nil {
		t.Fatal(err)
	}
	if detail, err := CheckPlainWriteScope(before, afterScope, work, []string{"allowed"}, root); err != nil || !strings.Contains(detail, "outside write_scope") {
		t.Fatalf("expected write_scope refusal, got detail=%q err=%v", detail, err)
	}
	_ = os.Remove(filepath.Join(work, "outside.txt"))

	// 3. Common deny-list entry: refused even if write_scope is empty.
	if err := os.MkdirAll(filepath.Join(work, ".tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, ".tillr", "store.db"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	afterDeny, err := SnapshotPlainDir(ctx, work)
	if err != nil {
		t.Fatal(err)
	}
	if detail, err := CheckPlainWriteScope(before, afterDeny, work, nil, root); err != nil || !strings.Contains(detail, "matches denied entry") {
		t.Fatalf("expected deny-list refusal, got detail=%q err=%v", detail, err)
	}
	_ = os.RemoveAll(filepath.Join(work, ".tillr"))

	// 4. Escaping symlink: refused.
	if err := os.Symlink("../../outside", filepath.Join(work, "allowed", "escape")); err != nil {
		t.Fatal(err)
	}
	afterSym, err := SnapshotPlainDir(ctx, work)
	if err != nil {
		t.Fatal(err)
	}
	if detail, err := CheckPlainWriteScope(before, afterSym, work, []string{"allowed"}, root); err != nil || !strings.Contains(detail, "escapes") {
		t.Fatalf("expected symlink escape refusal, got detail=%q err=%v", detail, err)
	}
}

func TestTakePlainBoundaryExcludesDefaultHeavyDirsOnRoot(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	root := filepath.Join(tmp, "root")
	laneRoot := filepath.Join(root, ".tillr", "lanes")
	storePath := filepath.Join(root, ".tillr", "store.db")

	excludedDirs := []string{
		filepath.Join(root, ".git"),
		filepath.Join(root, ".venv"),
		filepath.Join(root, "node_modules"),
		filepath.Join(root, "packages", "app", "node_modules"),
		filepath.Join(root, ".yolo"),
		filepath.Join(root, ".tillr"),
	}
	for _, d := range excludedDirs {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		// Exceed MaxBytes (64) in every excluded directory.
		if err := os.WriteFile(filepath.Join(d, "blob.bin"), make([]byte, 128), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "definition.json"), []byte(`{"name":"ok"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(storePath, []byte("db"), 0o644); err != nil {
		t.Fatal(err)
	}

	targetLane := filepath.Join(laneRoot, "item-1")
	idleLane := filepath.Join(laneRoot, "item-2")
	for _, d := range []string{filepath.Join(targetLane, "work"), idleLane} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(targetLane, "brief.md"), []byte("brief"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(idleLane, "note.txt"), []byte("idle"), 0o644); err != nil {
		t.Fatal(err)
	}

	spec := PlainBoundarySpec{
		Root:       root,
		LaneRoot:   laneRoot,
		Store:      storePath,
		Targets:    []string{targetLane},
		Lanes:      []string{idleLane},
		WorkingDir: "work",
		RunID:      "run-1",
		MaxBytes:   64,
	}

	before, err := TakePlainBoundary(ctx, spec)
	if err != nil {
		t.Fatalf("TakePlainBoundary with heavy excluded dirs failed: %v", err)
	}

	// Tampering in watched <root> files, idle lanes, and target staging metadata is still detected.
	if err := os.WriteFile(filepath.Join(root, "definition.json"), []byte(`{"name":"tampered"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(idleLane, "note.txt"), []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(targetLane, "brief.md"), []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}
	after, err := TakePlainBoundary(ctx, spec)
	if err != nil {
		t.Fatalf("TakePlainBoundary(after) failed: %v", err)
	}
	violations, err := ComparePlain(before, after)
	if err != nil {
		t.Fatalf("ComparePlain failed: %v", err)
	}
	if len(violations) != 3 {
		t.Fatalf("expected 3 tamper violations, got %d: %+v", len(violations), violations)
	}

	// <lane>/<working_dir> walk via SnapshotPlainDir still enforces MaxBytes even for excluded dir names.
	workNodeModules := filepath.Join(targetLane, "work", "node_modules")
	if err := os.MkdirAll(workNodeModules, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workNodeModules, "pkg.js"), make([]byte, 128), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := TakePlainBoundary(ctx, PlainBoundarySpec{Dir: filepath.Join(targetLane, "work"), MaxBytes: 64}); err == nil || !strings.Contains(err.Error(), "exceeded 64 bytes") {
		t.Fatalf("expected byte limit error on <lane>/<working_dir>, got %v", err)
	}
}

func TestTakePlainBoundaryNonExcludedExceedsMaxBytesFailsClosed(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	root := filepath.Join(tmp, "root")
	if err := os.MkdirAll(filepath.Join(root, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "src", "large.bin"), make([]byte, 128), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := TakePlainBoundary(ctx, PlainBoundarySpec{Root: root, MaxBytes: 64})
	if err == nil || !strings.Contains(err.Error(), "exceeded 64 bytes") {
		t.Fatalf("expected byte limit error for non-excluded file, got %v", err)
	}
	if !strings.Contains(err.Error(), "--root") {
		t.Fatalf("expected empty --root hint in error, got %q", err.Error())
	}
}

func TestTakePlainBoundaryExcludesBuildCacheAndTaggedDirsOnRoot(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	root := filepath.Join(tmp, "root")

	excludedDirs := []string{
		filepath.Join(root, "target"),
		filepath.Join(root, "dist"),
		filepath.Join(root, "build"),
		filepath.Join(root, ".cache"),
		filepath.Join(root, ".cargo"),
		filepath.Join(root, "__pycache__"),
	}
	for _, d := range excludedDirs {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "blob.bin"), make([]byte, 128), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	taggedCache := filepath.Join(root, "custom-cache")
	if err := os.MkdirAll(taggedCache, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(taggedCache, "CACHEDIR.TAG"), []byte("Signature: 8a477f597d28d172789f06886806bc55\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(taggedCache, "blob.bin"), make([]byte, 128), 0o644); err != nil {
		t.Fatal(err)
	}
	noBackupDir := filepath.Join(root, "custom-nobackup")
	if err := os.MkdirAll(noBackupDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(noBackupDir, ".nobackup"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(noBackupDir, "blob.bin"), make([]byte, 128), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := TakePlainBoundary(ctx, PlainBoundarySpec{Root: root, MaxBytes: 64}); err != nil {
		t.Fatalf("TakePlainBoundary with build/cache/tagged dirs failed: %v", err)
	}
	if _, err := TakePlainBoundary(ctx, PlainBoundarySpec{Dir: filepath.Join(root, "target"), MaxBytes: 64}); err == nil || !strings.Contains(err.Error(), "exceeded 64 bytes") {
		t.Fatalf("expected Dir walk to still enforce MaxBytes on target/, got %v", err)
	}
}

func TestTakePlainBoundaryExcludesLoopManagedLaneRootDirs(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	laneRoot := filepath.Join(tmp, "items")
	targetLane := filepath.Join(laneRoot, "item-1")
	if err := os.MkdirAll(filepath.Join(targetLane, "work"), 0o755); err != nil {
		t.Fatal(err)
	}
	spec := PlainBoundarySpec{
		LaneRoot: laneRoot,
		Targets:  []string{targetLane},
	}
	before, err := TakePlainBoundary(ctx, spec)
	if err != nil {
		t.Fatalf("TakePlainBoundary(before): %v", err)
	}
	if err := os.MkdirAll(filepath.Join(laneRoot, ".caches", "uv"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(laneRoot, ".pool-lanes", "slot-0"), 0o755); err != nil {
		t.Fatal(err)
	}
	after, err := TakePlainBoundary(ctx, spec)
	if err != nil {
		t.Fatalf("TakePlainBoundary(after): %v", err)
	}
	if violations, err := ComparePlain(before, after); err != nil || len(violations) != 0 {
		t.Fatalf("ComparePlain(.caches/.pool-lanes) = (%v, %v), want no violations", violations, err)
	}
	// Unindexed historical or unowned top-level directories are outside the
	// boundary's active-set contract and do not trigger a root-wide listing.
	if err := os.MkdirAll(filepath.Join(laneRoot, "rogue-dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	afterRogue, err := TakePlainBoundary(ctx, spec)
	if err != nil {
		t.Fatalf("TakePlainBoundary(afterRogue): %v", err)
	}
	if violations, err := ComparePlain(before, afterRogue); err != nil || len(violations) != 0 {
		t.Fatalf("ComparePlain(rogue-dir) = (%v, %v), want no active-set violations", violations, err)
	}
}
