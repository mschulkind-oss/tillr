package dirgc

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func initTestRepo(t *testing.T) (string, string, []string) {
	t.Helper()
	root := t.TempDir()
	env := append(os.Environ(),
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@example.com",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
	)
	runCmd := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runCmd(root, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runCmd(root, "add", "README.md")
	runCmd(root, "commit", "-m", "init")

	storePath := filepath.Join(root, ".tillr", "state.db")
	if err := os.MkdirAll(filepath.Dir(storePath), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		stmts := []string{
			`CREATE TABLE IF NOT EXISTS items (item_id TEXT PRIMARY KEY, title TEXT NOT NULL DEFAULT '', state TEXT NOT NULL, kind TEXT NOT NULL DEFAULT '', updated_at INTEGER NOT NULL DEFAULT 0)`,
			`CREATE TABLE IF NOT EXISTS lanes (lane_id TEXT PRIMARY KEY, state TEXT NOT NULL, retention_state TEXT NOT NULL DEFAULT 'free', run_id TEXT)`,
			`CREATE TABLE IF NOT EXISTS runs (run_id TEXT PRIMARY KEY, item_id TEXT, lane_id TEXT NOT NULL DEFAULT '', backend TEXT NOT NULL DEFAULT 'test', state TEXT NOT NULL, started_at INTEGER NOT NULL DEFAULT 0, finished_at INTEGER NOT NULL DEFAULT 0)`,
		}
		for _, stmt := range stmts {
			if _, err := tx.Exec(stmt); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		s.Close()
		t.Fatalf("creating schema: %v", err)
	}
	s.Close()
	return root, storePath, env
}

func addWorktree(t *testing.T, root, laneDir string, env []string) string {
	t.Helper()
	wt := filepath.Join(laneDir, "worktree")
	if err := os.MkdirAll(laneDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "-C", root, "worktree", "add", "--detach", wt, "HEAD")
	cmd.Env = env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git worktree add %s: %v\n%s", wt, err, out)
	}
	return wt
}

func setDirTimes(t *testing.T, dir string, mt time.Time) {
	t.Helper()
	if wt := filepath.Join(dir, "worktree"); dirExists(wt) {
		if err := os.Chtimes(wt, mt, mt); err != nil {
			t.Fatalf("chtimes %s: %v", wt, err)
		}
	}
	if err := os.Chtimes(dir, mt, mt); err != nil {
		t.Fatalf("chtimes %s: %v", dir, err)
	}
}

func dirExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func TestRunPrunesExpiredTerminalLanesAndPreservesActiveAndDirty(t *testing.T) {
	root, storePath, env := initTestRepo(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	oldTime := now.Add(-10 * 24 * time.Hour)
	recentTime := now.Add(-1 * time.Hour)

	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		insertItem := func(id, state string) error {
			if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, updated_at) VALUES (?, ?, 'in-queue', 1)`, id, id); err != nil {
				return err
			}
			if state != "in-queue" {
				if _, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = ?`, state, id); err != nil {
					return err
				}
			}
			return nil
		}
		for _, it := range [][2]string{
			{"item-terminal-clean", "landed"},
			{"item-terminal-dirty", "closed"},
			{"item-active", "in-queue"},
			{"item-leased", "landed"},
			{"item-mem-active", "landed"},
			{"item-recent-terminal", "landed"},
		} {
			if err := insertItem(it[0], it[1]); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`INSERT INTO lanes (lane_id, state, retention_state, run_id) VALUES ('item-leased', 'leased', 'leased', 'run-leased')`); err != nil {
			return err
		}
		return nil
	})
	s.Close()
	if err != nil {
		t.Fatal(err)
	}

	lanesRoot := filepath.Join(root, ".tillr", "lanes")
	for _, id := range []string{
		"item-terminal-clean",
		"item-terminal-dirty",
		"item-active",
		"item-leased",
		"item-mem-active",
		"item-recent-terminal",
	} {
		dir := filepath.Join(lanesRoot, id)
		wt := addWorktree(t, root, dir, env)
		if id == "item-terminal-dirty" {
			if err := os.WriteFile(filepath.Join(wt, "untracked.txt"), []byte("keep me\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if id == "item-recent-terminal" {
			setDirTimes(t, dir, recentTime)
		} else {
			setDirTimes(t, dir, oldTime)
		}
	}

	// Pool lane and dot-dir must never be removed.
	poolDir := filepath.Join(lanesRoot, "lane-0")
	if err := os.MkdirAll(poolDir, 0o755); err != nil {
		t.Fatal(err)
	}
	setDirTimes(t, poolDir, oldTime)

	dotDir := filepath.Join(lanesRoot, ".pool-lanes")
	if err := os.MkdirAll(dotDir, 0o755); err != nil {
		t.Fatal(err)
	}
	setDirTimes(t, dotDir, oldTime)

	rep, err := Run(ctx, Options{
		Root:        root,
		Store:       storePath,
		RetainAge:   7 * 24 * time.Hour,
		Now:         now,
		ActiveLanes: map[string]bool{"item-mem-active": true},
		GitEnv:      env,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	if len(rep.PrunedLanes) != 1 || rep.PrunedLanes[0].Name != "item-terminal-clean" {
		t.Fatalf("PrunedLanes = %+v, want only item-terminal-clean", rep.PrunedLanes)
	}
	if dirExists(filepath.Join(lanesRoot, "item-terminal-clean")) {
		t.Fatalf("expected item-terminal-clean to be removed")
	}

	// Verify every protected lane and state.db still exist.
	for _, keep := range []string{
		"item-terminal-dirty",
		"item-active",
		"item-leased",
		"item-mem-active",
		"item-recent-terminal",
		"lane-0",
		".pool-lanes",
	} {
		if !dirExists(filepath.Join(lanesRoot, keep)) {
			t.Fatalf("expected %s to be preserved", keep)
		}
	}
	if !dirExists(storePath) {
		t.Fatalf("expected state.db to be preserved")
	}

	// Verify dirty worktree skip reason is reported explicitly.
	skipReasons := map[string]string{}
	for _, s := range rep.Skipped {
		skipReasons[s.Name] = s.Reason
	}
	if got := skipReasons["item-terminal-dirty"]; got != "dirty-worktree" {
		t.Fatalf("item-terminal-dirty skip reason = %q, want dirty-worktree", got)
	}
	if got := skipReasons["item-active"]; got != "active-item" {
		t.Fatalf("item-active skip reason = %q, want active-item", got)
	}
	if got := skipReasons["item-leased"]; got != "active-lane" {
		t.Fatalf("item-leased skip reason = %q, want active-lane", got)
	}
	if got := skipReasons["item-mem-active"]; got != "active-lane" {
		t.Fatalf("item-mem-active skip reason = %q, want active-lane", got)
	}
	if got := skipReasons["item-recent-terminal"]; got != "within-retention" {
		t.Fatalf("item-recent-terminal skip reason = %q, want within-retention", got)
	}
	if got := skipReasons["lane-0"]; got != "pool-lane" {
		t.Fatalf("lane-0 skip reason = %q, want pool-lane", got)
	}
}

func TestRunPrunesExpiredLoopRunsAndPreservesActiveAndNonRunFiles(t *testing.T) {
	root, storePath, env := initTestRepo(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, updated_at) VALUES ('item-open', 'open', 'in-queue', 1)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, updated_at) VALUES ('item-done', 'done', 'in-queue', 1)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET state = 'landed' WHERE item_id = 'item-done'`); err != nil {
			return err
		}
		rows := []string{
			`INSERT INTO runs (run_id, item_id, lane_id, backend, state, started_at, finished_at) VALUES ('run-running', 'item-open', 'item-open', 'test', 'running', 1, 0)`,
			`INSERT INTO runs (run_id, item_id, lane_id, backend, state, started_at, finished_at) VALUES ('run-open-item', 'item-open', 'item-open', 'test', 'exited', 1, 2)`,
			`INSERT INTO runs (run_id, item_id, lane_id, backend, state, started_at, finished_at) VALUES ('run-old-1', 'item-done', 'item-done', 'test', 'exited', 1, 2)`,
		}
		for _, q := range rows {
			if _, err := tx.Exec(q); err != nil {
				return err
			}
		}
		return nil
	})
	s.Close()
	if err != nil {
		t.Fatal(err)
	}

	loopDir := filepath.Join(root, ".tillr", "loop")
	if err := os.MkdirAll(filepath.Join(loopDir, "live", "staging"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(loopDir, "backend-probe"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(loopDir, "backend-policy.json"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(loopDir, "drain-1-2.json"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	makeRunDir := func(name string, mt time.Time) {
		t.Helper()
		p := filepath.Join(loopDir, name)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, name+".log"), []byte("log payload\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, mt, mt); err != nil {
			t.Fatal(err)
		}
	}

	oldTime := now.Add(-10 * 24 * time.Hour)
	makeRunDir("run-running", oldTime)
	makeRunDir("run-open-item", oldTime)
	makeRunDir("run-mem-active", oldTime)
	makeRunDir("run-old-1", oldTime)
	makeRunDir("run-recent-1", now.Add(-1*time.Hour))
	makeRunDir("run-recent-2", now.Add(-2*time.Hour))
	makeRunDir("run-recent-3", now.Add(-3*time.Hour))
	makeRunDir("run-recent-4", now.Add(-4*time.Hour))

	rep, err := Run(ctx, Options{
		Root:           root,
		Store:          storePath,
		RetainAge:      7 * 24 * time.Hour,
		MaxLoopRuns:    2,
		MaxLoopRunsSet: true,
		Now:            now,
		ActiveRuns:     map[string]bool{"run-mem-active": true},
		GitEnv:         env,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	if rep.KeptLoopRuns != 2 {
		t.Fatalf("KeptLoopRuns = %d, want 2", rep.KeptLoopRuns)
	}
	if len(rep.PrunedLoopRuns) != 3 {
		t.Fatalf("PrunedLoopRuns = %+v, want 3 pruned (run-old-1, run-recent-4, run-recent-3)", rep.PrunedLoopRuns)
	}

	// Kept: newest 2 terminal runs, active runs, non-run files/dirs.
	for _, keep := range []string{
		"backend-policy.json",
		"drain-1-2.json",
		"live",
		"backend-probe",
		"run-running",
		"run-open-item",
		"run-mem-active",
		"run-recent-1",
		"run-recent-2",
	} {
		if !dirExists(filepath.Join(loopDir, keep)) {
			t.Fatalf("expected %s to be preserved", keep)
		}
	}
	// Pruned: expired by age or exceeding max count.
	for _, gone := range []string{"run-old-1", "run-recent-3", "run-recent-4"} {
		if dirExists(filepath.Join(loopDir, gone)) {
			t.Fatalf("expected %s to be pruned", gone)
		}
	}
}

func TestRunDryRunAndBoundedMaxItemsPerPass(t *testing.T) {
	root, storePath, env := initTestRepo(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	loopDir := filepath.Join(root, ".tillr", "loop")
	for i := 1; i <= 5; i++ {
		name := filepath.Join(loopDir, "run-expired-"+string(rune('0'+i)))
		if err := os.MkdirAll(name, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(name, "out.log"), []byte("1234567890"), 0o644); err != nil {
			t.Fatal(err)
		}
		mt := now.Add(-time.Duration(10+i) * 24 * time.Hour)
		if err := os.Chtimes(name, mt, mt); err != nil {
			t.Fatal(err)
		}
	}

	// Dry-run must report removals without deleting anything.
	dryRep, err := Run(ctx, Options{
		Root:      root,
		Store:     storePath,
		RetainAge: 7 * 24 * time.Hour,
		DryRun:    true,
		Now:       now,
		GitEnv:    env,
	})
	if err != nil {
		t.Fatalf("DryRun: %v", err)
	}
	if len(dryRep.PrunedLoopRuns) != 5 || dryRep.FreedBytes == 0 {
		t.Fatalf("dry-run report = %+v, want 5 loop runs and FreedBytes > 0", dryRep)
	}
	for i := 1; i <= 5; i++ {
		if !dirExists(filepath.Join(loopDir, "run-expired-"+string(rune('0'+i)))) {
			t.Fatalf("dry-run deleted run-expired-%d", i)
		}
	}

	// Bounded pass: MaxItemsPerPass = 2 prunes 2 and defers 3.
	boundedRep, err := Run(ctx, Options{
		Root:            root,
		Store:           storePath,
		RetainAge:       7 * 24 * time.Hour,
		MaxItemsPerPass: 2,
		Now:             now,
		GitEnv:          env,
	})
	if err != nil {
		t.Fatalf("bounded Run: %v", err)
	}
	if len(boundedRep.PrunedLoopRuns) != 2 || boundedRep.DeferredCount != 3 {
		t.Fatalf("bounded report = pruned:%d deferred:%d, want 2 and 3", len(boundedRep.PrunedLoopRuns), boundedRep.DeferredCount)
	}
}

func TestParseDuration(t *testing.T) {
	cases := []struct {
		in      string
		want    time.Duration
		wantErr bool
	}{
		{"7d", 7 * 24 * time.Hour, false},
		{"0d", 0, false},
		{"24h", 24 * time.Hour, false},
		{"0", 0, false},
		{"30m", 30 * time.Minute, false},
		{"", 0, true},
		{"-1h", 0, true},
		{"-2d", 0, true},
		{"not-a-dur", 0, true},
	}
	for _, tc := range cases {
		got, err := ParseDuration(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Errorf("ParseDuration(%q) = %v, want error", tc.in, got)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("ParseDuration(%q) = (%v, %v), want (%v, nil)", tc.in, got, err, tc.want)
		}
	}
}
