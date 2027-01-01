package dirgc

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/lanelock"
	"github.com/mschulkind-oss/tillr-drain/internal/scratchclean"
	"github.com/mschulkind-oss/tillr-drain/internal/worktreebudget"
	"github.com/mschulkind-oss/tillr/store"
)

// hangGuard is how long a test waits for an event that is certain to happen before it
// fails as a hang. It is far longer than any normal run, so a loaded machine cannot
// trip it.
const hangGuard = 5 * time.Minute

func noPendingCheckouts(*store.Reader, []string) (map[string]bool, error) {
	return nil, nil
}

func initTestRepo(t *testing.T) (string, string, []string) {
	t.Helper()
	// A lane worker sets TILLR_SCRATCH_DIR, which moves the loop directory that
	// dirgc.Run collects. These fixtures place their loop runs under the repository
	// root, so clear the variable for every test that uses this helper.
	t.Setenv("TILLR_SCRATCH_DIR", "")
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

func TestRunPrunesExpiredTerminalItemArtifactsAndIsIdempotent(t *testing.T) {
	root, storePath, _ := initTestRepo(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	old := now.Add(-10 * 24 * time.Hour)
	itemsRoot := filepath.Join(root, ".tillr", "items")

	writeOld := func(path string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(strings.Repeat("artifact\n", 32)), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	oldDir := func(path string) {
		t.Helper()
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}

	terminalLog := filepath.Join(itemsRoot, "item-terminal", "run-old.log")
	terminalScratch := filepath.Join(itemsRoot, "item-terminal", "scratch", "run-old", "stdout.txt")
	terminalOutputs := filepath.Join(itemsRoot, "item-terminal", "outputs", "bundle.bin")
	terminalNodeLog := filepath.Join(itemsRoot, "item-terminal", "nodes", "build", "run-node.log")
	proofArtifact := filepath.Join(itemsRoot, "item-terminal", "scratch", "run-proof", "proof.json")
	liveLog := filepath.Join(itemsRoot, "item-live", "run-live.log")
	liveScratch := filepath.Join(itemsRoot, "item-live", "scratch", "run-live-old", "stdout.txt")
	for _, path := range []string{terminalLog, terminalScratch, terminalOutputs, terminalNodeLog, proofArtifact, liveLog, liveScratch} {
		writeOld(path)
	}
	protectedBefore, err := os.ReadFile(proofArtifact)
	if err != nil {
		t.Fatal(err)
	}
	protectedInfoBefore, err := os.Stat(proofArtifact)
	if err != nil {
		t.Fatal(err)
	}
	liveBefore, err := os.ReadFile(liveLog)
	if err != nil {
		t.Fatal(err)
	}
	liveInfoBefore, err := os.Stat(liveLog)
	if err != nil {
		t.Fatal(err)
	}
	liveScratchBefore, err := os.ReadFile(liveScratch)
	if err != nil {
		t.Fatal(err)
	}
	liveScratchInfoBefore, err := os.Stat(liveScratch)
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{
		filepath.Dir(terminalScratch),
		filepath.Dir(terminalOutputs),
		filepath.Dir(proofArtifact),
		filepath.Dir(terminalNodeLog),
		filepath.Join(itemsRoot, "item-terminal", "scratch"),
		filepath.Join(itemsRoot, "item-terminal", "nodes", "build"),
		filepath.Join(itemsRoot, "item-terminal", "nodes"),
		filepath.Join(itemsRoot, "item-terminal"),
		filepath.Dir(liveScratch),
		filepath.Join(itemsRoot, "item-live", "scratch"),
		filepath.Join(itemsRoot, "item-live"),
	} {
		oldDir(dir)
	}

	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,kind,updated_at) VALUES
			('item-terminal','terminal','in-queue','',1),
			('item-live','live','in-queue','',1)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET state='closed' WHERE item_id='item-terminal'`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,artifact_refs)
			VALUES('run-proof','item-terminal','item-terminal','test','finished',1,2,?)`,
			`[{"kind":"proof","ref":`+strconv.Quote(proofArtifact)+`}]`)
		return err
	}); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()

	opts := Options{
		Root: root, Store: storePath, LaneRoot: itemsRoot, Now: now,
		RetainAge: 7 * 24 * time.Hour, RetainAgeSet: true,
		MaxItemsPerPass: 10, SkipKnownItemWorktrees: true,
	}
	rep, err := Run(ctx, noPendingCheckouts, opts)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(rep.Errors) != 0 {
		t.Fatalf("Run errors: %v", rep.Errors)
	}
	if len(rep.PrunedArtifacts) != 4 {
		t.Fatalf("PrunedArtifacts = %+v, skipped=%+v want four expired terminal artifacts", rep.PrunedArtifacts, rep.Skipped)
	}
	for _, path := range []string{terminalLog, filepath.Dir(terminalScratch), filepath.Dir(terminalOutputs), terminalNodeLog} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("expired artifact %s remains: %v", path, err)
		}
	}
	for _, check := range []struct {
		path string
		body []byte
		info os.FileInfo
	}{{proofArtifact, protectedBefore, protectedInfoBefore}, {liveLog, liveBefore, liveInfoBefore}, {liveScratch, liveScratchBefore, liveScratchInfoBefore}} {
		body, err := os.ReadFile(check.path)
		if err != nil {
			t.Errorf("protected artifact %s changed: %v", check.path, err)
			continue
		}
		info, err := os.Stat(check.path)
		if err != nil {
			t.Errorf("stat protected artifact %s: %v", check.path, err)
			continue
		}
		if string(body) != string(check.body) || !info.ModTime().Equal(check.info.ModTime()) || info.Mode() != check.info.Mode() {
			t.Errorf("protected artifact %s was mutated", check.path)
		}
	}

	second, err := Run(ctx, noPendingCheckouts, opts)
	if err != nil {
		t.Fatalf("second Run: %v", err)
	}
	if len(second.Errors) != 0 || len(second.PrunedArtifacts) != 0 {
		t.Fatalf("second Run = pruned %+v errors %v, want zero mutations and errors", second.PrunedArtifacts, second.Errors)
	}
}

func TestRunStagesWorktreeRemovalBeforeAsyncDeleteCompletes(t *testing.T) {
	root, storePath, env := initTestRepo(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	oldTime := now.Add(-10 * 24 * time.Hour)
	itemDir := filepath.Join(root, ".tillr", "lanes", "item-terminal")
	wt := addWorktree(t, root, itemDir, env)
	setDirTimes(t, itemDir, oldTime)
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, kind, updated_at) VALUES ('item-terminal', 'terminal', 'in-queue', '', 1)`); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE items SET state = 'landed' WHERE item_id = 'item-terminal'`)
		return err
	}); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()

	started := make(chan struct{})
	unblock := make(chan struct{})
	r := scratchclean.NewReaper(scratchclean.ReaperOptions{
		RemoveAll: func(ctx context.Context, path string) error {
			close(started)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-unblock:
			}
			return scratchclean.RemoveAllForceContext(ctx, path)
		},
	})
	defer func() {
		select {
		case <-unblock:
		default:
			close(unblock)
		}
		r.Close()
	}()

	done := make(chan error, 1)
	go func() {
		_, err := Run(ctx, noPendingCheckouts, Options{
			Root:      root,
			Store:     storePath,
			RetainAge: 7 * 24 * time.Hour,
			Now:       now,
			GitEnv:    env,
			AsyncRemove: func(trashRoot, _ string) {
				r.Notify(trashRoot)
			},
		})
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(hangGuard):
		t.Fatal("Run waited for recursive worktree deletion")
	}
	if _, err := os.Lstat(wt); !os.IsNotExist(err) {
		t.Fatalf("worktree still visible: %v", err)
	}
	select {
	case <-started:
	case <-time.After(hangGuard):
		t.Fatal("background removal did not start")
	}
	if listings, err := exec.Command("git", "-C", root, "worktree", "list", "--porcelain").CombinedOutput(); err != nil {
		t.Fatal(err)
	} else if strings.Contains(string(listings), "worktree "+wt) {
		t.Fatal("git worktree registration remains after staged removal")
	}
	close(unblock)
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

	rep, err := Run(ctx, noPendingCheckouts, Options{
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

func TestRunReclaimsCleanIdlePausedBlockedAndDeskWorktreesOnlyOverBudget(t *testing.T) {
	root, storePath, env := initTestRepo(t)
	ctx := context.Background()
	ids := []string{"item-blocked-clean", "item-paused-clean", "item-blocked-dirty", "item-paused-unlanded", "item-blocked-active", "item-blocked-ended-run"}

	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, id := range ids {
			state := "blocked"
			if id == "item-paused-clean" || id == "item-paused-unlanded" {
				state = "in-queue"
			}
			if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, updated_at) VALUES (?, ?, 'in-queue', 1)`, id, id); err != nil {
				return err
			}
			if state != "in-queue" {
				if _, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = ?`, state, id); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(`INSERT INTO holds(hold_id,item_id,state,cause,authorized_mover,created_at,updated_at) VALUES(?,?,'active','owner-question','owner',1,1)`, "hold-"+id, id); err != nil {
				return err
			}
		}
		for _, id := range []string{"item-paused-clean", "item-paused-unlanded"} {
			payload := `{"action":"hold","reason":"intake-source-paused: generated"}`
			if _, err := tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES(1,'drain.decision','item',?,?)`, id, payload); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`INSERT INTO lanes(lane_id,state,retention_state,run_id) VALUES
			('item-blocked-active','leased','leased','run-active'),
			('item-blocked-ended-run','leased','leased','run-ended')`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,event_seq)
			VALUES('run-ended','item-blocked-ended-run','item-blocked-ended-run','fixture','exited',1,2,1)`)
		return err
	})
	s.Close()
	if err != nil {
		t.Fatal(err)
	}

	lanesRoot := filepath.Join(root, ".tillr", "items")
	for _, id := range append(ids, "desk-idle") {
		addWorktree(t, root, filepath.Join(lanesRoot, id), env)
	}
	activeDesk := "desk-active"
	addWorktree(t, root, filepath.Join(lanesRoot, activeDesk), env)
	s, err = store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO lanes(lane_id,state,retention_state,run_id) VALUES('desk-active','leased','leased','run-desk-active')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()

	blockedDirty := filepath.Join(lanesRoot, "item-blocked-dirty", "worktree")
	if err := os.WriteFile(filepath.Join(blockedDirty, "dirty.txt"), []byte("keep\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	unlandedWT := filepath.Join(lanesRoot, "item-paused-unlanded", "worktree")
	if err := os.WriteFile(filepath.Join(unlandedWT, "candidate.txt"), []byte("work\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "candidate.txt"}, {"commit", "-m", "unlanded candidate"}} {
		cmd := exec.Command("git", append([]string{"-C", unlandedWT}, args...)...)
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	run := func(budget int64) Report {
		rep, err := Run(ctx, noPendingCheckouts, Options{
			Root: root, Store: storePath, LaneRoot: lanesRoot, RetainAge: 7 * 24 * time.Hour,
			WorktreeDiskBudgetBytes: budget, TrunkRef: "refs/heads/main", Now: time.Now().UTC(), GitEnv: env,
		})
		if err != nil || len(rep.Errors) != 0 {
			t.Fatalf("Run: %v errors=%v", err, rep.Errors)
		}
		return rep
	}

	before := run(1 << 30)
	if len(before.PrunedWorktrees) != 0 {
		t.Fatalf("under-budget GC reclaimed worktrees: %+v", before.PrunedWorktrees)
	}

	rep := run(1)
	pruned := map[string]bool{}
	for _, entry := range rep.PrunedWorktrees {
		pruned[entry.Name] = true
	}
	for _, id := range []string{"item-blocked-clean", "item-blocked-ended-run", "item-paused-clean", "desk-idle"} {
		if !pruned[id] {
			t.Errorf("expected %s reclaimed: pruned=%v skipped=%+v", id, pruned, rep.Skipped)
		}
	}
	for _, id := range []string{"item-blocked-dirty", "item-paused-unlanded", "item-blocked-active", "desk-active"} {
		if pruned[id] {
			t.Errorf("protected worktree %s was reclaimed", id)
		}
		if !dirExists(filepath.Join(lanesRoot, id, "worktree")) {
			t.Errorf("protected worktree %s is missing", id)
		}
	}
	skips := map[string]string{}
	for _, entry := range rep.Skipped {
		if entry.Kind == "worktree" {
			skips[entry.Name] = entry.Reason
		}
	}
	if skips["item-blocked-dirty"] != "dirty-worktree" || skips["item-paused-unlanded"] != "unlanded-commits" {
		t.Fatalf("protected skip reasons = %+v", skips)
	}
}

func TestRunOverBudgetEvictsLargestHeldIdleWorktreeUntilBelowBudget(t *testing.T) {
	root, storePath, env := initTestRepo(t)
	ctx := context.Background()
	lanesRoot := filepath.Join(root, ".tillr", "items")
	ids := []string{"item-held-small", "item-held-medium", "item-held-large"}
	if err := os.WriteFile(filepath.Join(root, ".git", "info", "exclude"), []byte("payload.bin\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, id := range ids {
			if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, updated_at) VALUES (?, ?, 'in-queue', 1)`, id, id); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO holds(hold_id,item_id,state,cause,authorized_mover,created_at,updated_at) VALUES(?,?,'active','owner-question','owner',1,1)`, "hold-"+id, id); err != nil {
				return err
			}
		}
		return nil
	})
	s.Close()
	if err != nil {
		t.Fatal(err)
	}

	for i, id := range ids {
		wt := addWorktree(t, root, filepath.Join(lanesRoot, id), env)
		file, err := os.Create(filepath.Join(wt, "payload.bin"))
		if err != nil {
			t.Fatal(err)
		}
		size := int64((i + 1) << 20)
		if err := file.Truncate(size); err != nil {
			file.Close()
			t.Fatal(err)
		}
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
		mt := time.Now().Add(time.Duration(i-2) * time.Hour)
		setDirTimes(t, filepath.Join(lanesRoot, id), mt)
	}

	before, err := worktreebudget.MeasureLaneRoot(lanesRoot, nil)
	if err != nil {
		t.Fatalf("measure lane root: %v", err)
	}
	budget := before.TotalBytes - (2 << 20)
	if budget <= 0 {
		t.Fatalf("invalid test budget %d", budget)
	}
	rep, err := Run(ctx, noPendingCheckouts, Options{
		Root: root, Store: storePath, LaneRoot: lanesRoot, RetainAge: 7 * 24 * time.Hour,
		WorktreeDiskBudgetBytes: budget, TrunkRef: "refs/heads/main", GitEnv: env,
	})
	if err != nil || len(rep.Errors) != 0 {
		t.Fatalf("Run: %v errors=%v", err, rep.Errors)
	}

	if len(rep.PrunedWorktrees) != 1 || rep.PrunedWorktrees[0].Name != "item-held-large" {
		t.Fatalf("pruned worktrees = %+v, skipped = %+v, before = %d, budget = %d; want only largest item-held-large", rep.PrunedWorktrees, rep.Skipped, before.TotalBytes, budget)
	}
	after, err := worktreebudget.MeasureLaneRoot(lanesRoot, nil)
	if err != nil {
		t.Fatalf("remeasure lane root: %v", err)
	}
	if after.TotalBytes > budget {
		t.Fatalf("total after GC = %d, budget = %d", after.TotalBytes, budget)
	}
	for _, id := range []string{"item-held-small", "item-held-medium"} {
		if !dirExists(filepath.Join(lanesRoot, id, "worktree")) {
			t.Errorf("smaller idle worktree %s was removed", id)
		}
	}
}

func TestRunPrioritizesTerminalWorktreesOverLargerHeldWorktrees(t *testing.T) {
	ctx := context.Background()
	root, storePath, env := initTestRepo(t)
	laneRoot := filepath.Join(root, ".tillr", "items")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at) VALUES
 ('item-held','held','in-queue',1),('item-ready','ready','in-queue',1),('defect-closed','closed','in-queue',1),('defect-live','live','in-queue',1)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET state='closed' WHERE item_id IN ('defect-closed','defect-live')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at) VALUES
 ('run-defect-closed','defect-closed','defect-closed','test','paused',1,0), ('run-defect-live','defect-live','defect-live','test','running',1,0)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`CREATE TABLE node_runs (item_id TEXT NOT NULL, attempt INTEGER NOT NULL, node_id TEXT NOT NULL, run_id TEXT NOT NULL UNIQUE, outcome TEXT NOT NULL, PRIMARY KEY(item_id, attempt, node_id))`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES
 ('defect-closed',1,'build','run-defect-closed','running'),('defect-live',1,'build','run-defect-live','running')`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO holds(hold_id,item_id,state,cause,authorized_mover,created_at,updated_at)
 VALUES('hold-item-held','item-held','active','owner-question','owner',1,1)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if err := os.WriteFile(filepath.Join(root, ".git", "info", "exclude"), []byte("payload.bin\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	closed := addWorktree(t, root, filepath.Join(laneRoot, "defect-closed"), env)
	live := addWorktree(t, root, filepath.Join(laneRoot, "defect-live"), env)
	held := addWorktree(t, root, filepath.Join(laneRoot, "item-held"), env)
	ready := addWorktree(t, root, filepath.Join(laneRoot, "item-ready"), env)
	if err := os.WriteFile(filepath.Join(held, "payload.bin"), make([]byte, 64*1024), 0o644); err != nil {
		t.Fatal(err)
	}
	opts := Options{Root: root, Store: storePath, LaneRoot: laneRoot, GitEnv: env, WorktreeDiskBudgetBytes: 1, MaxItemsPerPass: 1}
	rep, err := Run(ctx, noPendingCheckouts, opts)
	if err != nil || len(rep.Errors) != 0 || len(rep.PrunedWorktrees) != 1 || rep.PrunedWorktrees[0].Path != closed {
		t.Fatalf("first over-budget removal must be the closed defect, not the larger held item: err=%v report=%+v", err, rep)
	}
	if !dirExists(held) || !dirExists(ready) {
		t.Fatal("an active item was removed ahead of the closed defect")
	}
	opts.MaxItemsPerPass = 0
	rep, err = Run(ctx, noPendingCheckouts, opts)
	if err != nil || len(rep.Errors) != 0 || dirExists(held) || !dirExists(ready) || !dirExists(live) {
		t.Fatalf("pressure GC must remove the held checkout but retain ready and live checkouts: err=%v report=%+v", err, rep)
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

	rep, err := Run(ctx, noPendingCheckouts, Options{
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

func TestRunUsesExplicitTier2LoopDir(t *testing.T) {
	root, storePath, env := initTestRepo(t)
	loopDir := filepath.Join(t.TempDir(), "repo-scope", "loop")
	oldRun := filepath.Join(loopDir, "run-old")
	if err := os.MkdirAll(oldRun, 0o755); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	old := now.Add(-48 * time.Hour)
	if err := os.Chtimes(oldRun, old, old); err != nil {
		t.Fatal(err)
	}
	rep, err := Run(context.Background(), noPendingCheckouts, Options{
		Root:         root,
		Store:        storePath,
		LoopDir:      loopDir,
		RetainAge:    24 * time.Hour,
		Now:          now,
		GitEnv:       env,
		RetainAgeSet: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.PrunedLoopRuns) != 1 || dirExists(oldRun) {
		t.Fatalf("explicit LoopDir GC = %+v, oldRunExists=%v", rep, dirExists(oldRun))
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
	dryRep, err := Run(ctx, noPendingCheckouts, Options{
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
	boundedRep, err := Run(ctx, noPendingCheckouts, Options{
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

func TestRunReclaimsTerminalAndCleanIdleWorktreesInBothLanesAndItems(t *testing.T) {
	root, storePath, env := initTestRepo(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	oldTime := now.Add(-10 * 24 * time.Hour)
	recentTime := now.Add(-2 * time.Hour)

	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS holds (hold_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, state TEXT NOT NULL)`); err != nil {
			return err
		}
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
			{"item-lanes-terminal", "landed"},
			{"item-lanes-clean-idle", "in-queue"},
			{"item-lanes-leased", "in-queue"},
			{"item-lanes-held", "blocked"},
			{"item-items-terminal-expired", "closed"},
			{"item-items-clean-idle", "blocked"},
			{"item-items-dirty", "in-queue"},
			{"item-items-mem-active", "in-queue"},
		} {
			if err := insertItem(it[0], it[1]); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`INSERT INTO lanes (lane_id, state, retention_state, run_id) VALUES ('item-lanes-leased', 'leased', 'leased', 'run-leased')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO holds (hold_id, item_id, state, cause, authorized_mover, created_at, updated_at) VALUES ('hold-1', 'item-lanes-held', 'active', 'owner-question', 'owner', 1, 1)`); err != nil {
			return err
		}
		return nil
	})
	s.Close()
	if err != nil {
		t.Fatal(err)
	}

	lanesRoot := filepath.Join(root, ".tillr", "lanes")
	itemsRoot := filepath.Join(root, ".tillr", "items")

	for _, spec := range []struct {
		baseRoot string
		id       string
		mt       time.Time
		dirty    bool
	}{
		{lanesRoot, "item-lanes-terminal", recentTime, false},
		{lanesRoot, "item-lanes-clean-idle", recentTime, false},
		{lanesRoot, "item-lanes-leased", oldTime, false},
		{lanesRoot, "item-lanes-held", oldTime, false},
		{itemsRoot, "item-items-terminal-expired", oldTime, false},
		{itemsRoot, "item-items-clean-idle", recentTime, false},
		{itemsRoot, "item-items-dirty", oldTime, true},
		{itemsRoot, "item-items-mem-active", oldTime, false},
	} {
		dir := filepath.Join(spec.baseRoot, spec.id)
		wt := addWorktree(t, root, dir, env)
		if spec.dirty {
			if err := os.WriteFile(filepath.Join(wt, "wip.txt"), []byte("dirty\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		setDirTimes(t, dir, spec.mt)
	}

	rep, err := Run(ctx, noPendingCheckouts, Options{
		Root:        root,
		Store:       storePath,
		RetainAge:   7 * 24 * time.Hour,
		Now:         now,
		ActiveLanes: map[string]bool{"item-items-mem-active": true},
		GitEnv:      env,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	// Expired terminal lane under .tillr/items/ is pruned completely.
	if len(rep.PrunedLanes) != 1 || rep.PrunedLanes[0].Name != "item-items-terminal-expired" {
		t.Fatalf("PrunedLanes = %+v, want only item-items-terminal-expired", rep.PrunedLanes)
	}
	if dirExists(filepath.Join(itemsRoot, "item-items-terminal-expired")) {
		t.Fatalf("expected expired terminal lane in .tillr/items/ to be removed")
	}

	// Clean terminal (within retention) and clean idle worktrees in BOTH
	// .tillr/lanes/ and .tillr/items/ are reclaimed while keeping parent lane dirs.
	prunedWT := map[string]string{}
	for _, e := range rep.PrunedWorktrees {
		prunedWT[e.Name] = e.Reason
	}
	wantWT := map[string]string{
		"item-lanes-terminal":   "terminal-worktree",
		"item-lanes-clean-idle": "clean-idle-worktree",
		"item-items-clean-idle": "clean-idle-worktree",
	}
	if len(prunedWT) != len(wantWT) {
		t.Fatalf("PrunedWorktrees = %+v, want %+v", rep.PrunedWorktrees, wantWT)
	}
	for id, wantReason := range wantWT {
		if got := prunedWT[id]; got != wantReason {
			t.Errorf("PrunedWorktrees[%s] = %q, want %q", id, got, wantReason)
		}
	}
	for _, gone := range []string{
		filepath.Join(lanesRoot, "item-lanes-terminal", "worktree"),
		filepath.Join(lanesRoot, "item-lanes-clean-idle", "worktree"),
		filepath.Join(itemsRoot, "item-items-clean-idle", "worktree"),
	} {
		if dirExists(gone) {
			t.Errorf("expected worktree %s to be reclaimed", gone)
		}
	}

	// Active/leased, held, and dirty worktrees across BOTH roots must remain intact.
	for _, kept := range []string{
		filepath.Join(lanesRoot, "item-lanes-leased", "worktree"),
		filepath.Join(lanesRoot, "item-lanes-held", "worktree"),
		filepath.Join(itemsRoot, "item-items-dirty", "worktree"),
		filepath.Join(itemsRoot, "item-items-mem-active", "worktree"),
	} {
		if !dirExists(kept) {
			t.Errorf("expected protected worktree %s to remain intact", kept)
		}
	}

	wtSkip := map[string]string{}
	for _, e := range rep.Skipped {
		if e.Kind == "worktree" {
			wtSkip[e.Name] = e.Reason
		}
	}
	if wtSkip["item-lanes-held"] != "active-hold" {
		t.Errorf("item-lanes-held worktree skip reason = %q, want active-hold", wtSkip["item-lanes-held"])
	}
	if wtSkip["item-items-dirty"] != "dirty-worktree" {
		t.Errorf("item-items-dirty worktree skip reason = %q, want dirty-worktree", wtSkip["item-items-dirty"])
	}
}

func TestRunSweepsLaneScratchInBothLanesAndItemsWithRetentionCaps(t *testing.T) {
	root, storePath, env := initTestRepo(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, updated_at) VALUES ('item-a', 'a', 'in-queue', 1)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO runs (run_id, item_id, lane_id, backend, state, started_at, finished_at) VALUES ('run-running', 'item-a', 'item-a', 'test', 'running', 1, 0)`); err != nil {
			return err
		}
		return nil
	})
	s.Close()
	if err != nil {
		t.Fatal(err)
	}

	makeScratch := func(base, lane, sub, runID string, payloadLen int, mt time.Time, offer string) string {
		t.Helper()
		dir := filepath.Join(base, lane, sub, runID)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if payloadLen > 0 {
			if err := os.WriteFile(filepath.Join(dir, "blob.bin"), make([]byte, payloadLen), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if offer != "" {
			if err := os.WriteFile(filepath.Join(dir, "landing-offer.json"), []byte(offer), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Chtimes(dir, mt, mt); err != nil {
			t.Fatal(err)
		}
		return dir
	}

	lanesRoot := filepath.Join(root, ".tillr", "lanes")
	itemsRoot := filepath.Join(root, ".tillr", "items")

	// Pool lane under .tillr/lanes/ with 4 completed runs (cap = 2 -> oldest 2 swept).
	poolOld1 := makeScratch(lanesRoot, "lane-0", "scratch", "run-pool-1", 256, now.Add(-4*time.Hour), `{"ok":1}`)
	poolOld2 := makeScratch(lanesRoot, "lane-0", "scratch", "run-pool-2", 256, now.Add(-3*time.Hour), "")
	poolKeep1 := makeScratch(lanesRoot, "lane-0", "scratch", "run-pool-3", 256, now.Add(-2*time.Hour), "")
	poolKeep2 := makeScratch(lanesRoot, "lane-0", "scratch", "run-pool-4", 256, now.Add(-1*time.Hour), "")

	// Item lane under .tillr/items/ with running run, in-memory active run,
	// expired-age run, and a large run that trips the total byte cap.
	activeRunning := makeScratch(itemsRoot, "item-a", "scratch", "run-running", 2048, now.Add(-10*24*time.Hour), "")
	activeMem := makeScratch(itemsRoot, "item-a", "scratch", "run-mem-active", 2048, now.Add(-10*24*time.Hour), "")
	expiredAge := makeScratch(itemsRoot, "item-a", "scratch", "run-expired", 256, now.Add(-10*24*time.Hour), `{"expired":true}`)
	largeOlder := makeScratch(itemsRoot, "item-a", "nodes/build/scratch", "run-big-older", 1024, now.Add(-150*time.Minute), "")

	// Dry-run first must delete nothing.
	dryRep, err := Run(ctx, noPendingCheckouts, Options{
		Root:                  root,
		Store:                 storePath,
		RetainAge:             7 * 24 * time.Hour,
		MaxLaneScratchRuns:    2,
		MaxLaneScratchRunsSet: true,
		MaxScratchBytes:       768,
		MaxScratchBytesSet:    true,
		DryRun:                true,
		Now:                   now,
		ActiveRuns:            map[string]bool{"run-mem-active": true},
		GitEnv:                env,
	})
	if err != nil {
		t.Fatalf("dry-run Run: %v", err)
	}
	if len(dryRep.PrunedScratch) != 2 {
		t.Fatalf("dry-run PrunedScratch = %+v, want 2 pool-lane entries; active item-a scratch is protected", dryRep.PrunedScratch)
	}
	for _, p := range []string{poolOld1, poolOld2, expiredAge, largeOlder} {
		if !dirExists(p) {
			t.Fatalf("dry-run deleted %s", p)
		}
	}

	// Real pass sweeps expired-age, exceeds-lane-cap, and exceeds-byte-cap dirs
	// while keeping active runs and newest within-cap scratch dirs.
	rep, err := Run(ctx, noPendingCheckouts, Options{
		Root:                  root,
		Store:                 storePath,
		RetainAge:             7 * 24 * time.Hour,
		MaxLaneScratchRuns:    2,
		MaxLaneScratchRunsSet: true,
		MaxScratchBytes:       768,
		MaxScratchBytesSet:    true,
		Now:                   now,
		ActiveRuns:            map[string]bool{"run-mem-active": true},
		GitEnv:                env,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(rep.PrunedScratch) != 2 {
		t.Fatalf("PrunedScratch = %+v, want 2 pool-lane entries; active item-a scratch is protected", rep.PrunedScratch)
	}
	for _, gone := range []string{poolOld1, poolOld2} {
		if dirExists(gone) {
			t.Errorf("expected scratch %s to be swept", gone)
		}
	}
	for _, kept := range []string{poolKeep1, poolKeep2, activeRunning, activeMem, expiredAge, largeOlder} {
		if !dirExists(kept) {
			t.Errorf("expected scratch %s to be preserved", kept)
		}
	}

	// Drain-reader files from swept scratch must be preserved in .tillr/loop/<runID>/.
	for _, runID := range []string{"run-pool-1"} {
		preserved := filepath.Join(root, ".tillr", "loop", runID, "landing-offer.json")
		if _, err := os.Stat(preserved); err != nil {
			t.Errorf("expected preserved landing-offer.json for %s at %s: %v", runID, preserved, err)
		}
	}
}

func TestRunDetachesIdlePoolSlotBranch(t *testing.T) {
	ctx := context.Background()
	root, storePath, env := initTestRepo(t)

	slotPath := filepath.Join(root, ".tillr", "items", ".pool-lanes", "slot-0")
	if err := os.MkdirAll(filepath.Dir(slotPath), 0o755); err != nil {
		t.Fatal(err)
	}
	branch := "tillr/test/orphan-slot"
	if err := runGit(ctx, root, env, "worktree", "add", "-b", branch, slotPath, "HEAD"); err != nil {
		t.Fatalf("worktree add: %v", err)
	}

	rep, err := Run(ctx, noPendingCheckouts, Options{
		Root:   root,
		Store:  storePath,
		GitEnv: env,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !dirExists(slotPath) {
		t.Fatalf("expected pool slot dir %s to remain intact", slotPath)
	}
	if err := runGit(ctx, root, env, "show-ref", "--verify", "--quiet", "refs/heads/"+branch); err == nil {
		t.Fatalf("expected branch %s to be deleted after pool slot detach", branch)
	}
	if got := worktreeBranch(ctx, slotPath, env); got != "" {
		t.Fatalf("expected pool slot to be detached, got branch %q", got)
	}
	found := false
	for _, entry := range rep.PrunedWorktrees {
		if entry.Kind == "pool-slot-branch" && entry.Reason == "idle-pool-slot-branch" && entry.Path == slotPath {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected pool-slot-branch entry in PrunedWorktrees, got %+v", rep.PrunedWorktrees)
	}
}

func TestRunBoundsPoolSlotTargetAndLaneCaches(t *testing.T) {
	ctx := context.Background()
	root, storePath, env := initTestRepo(t)
	now := time.Date(2026, 12, 30, 4, 0, 0, 0, time.UTC)

	slotPath := filepath.Join(root, ".tillr", "items", ".pool-lanes", "slot-3")
	if err := os.MkdirAll(filepath.Dir(slotPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := runGit(ctx, root, env, "worktree", "add", "--detach", slotPath, "HEAD"); err != nil {
		t.Fatalf("worktree add: %v", err)
	}
	targetDir := filepath.Join(slotPath, "target")
	if err := os.MkdirAll(filepath.Join(targetDir, "debug"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(targetDir, "debug", "artifact.rlib"), make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	old := now.Add(-10 * 24 * time.Hour)
	_ = os.Chtimes(targetDir, old, old)

	cachesDir := filepath.Join(root, ".tillr", "items", ".caches", "uv")
	if err := os.MkdirAll(cachesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cachesDir, "wheel.whl"), make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(cachesDir, old, old)

	rep, err := Run(ctx, noPendingCheckouts, Options{
		Root:   root,
		Store:  storePath,
		GitEnv: env,
		Now:    now,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if dirExists(targetDir) {
		t.Fatalf("expected idle pool slot target %s to be pruned, rep=%+v", targetDir, rep)
	}
	if dirExists(cachesDir) {
		t.Fatalf("expected expired .caches/uv %s to be pruned, rep=%+v", cachesDir, rep)
	}
	if rep.FreedBytes < 8192 {
		t.Fatalf("FreedBytes = %d, want >= 8192", rep.FreedBytes)
	}
}

func TestRunSkipsOnlyLaneWithUncommittedClaim(t *testing.T) {
	root, storePath, env := initTestRepo(t)
	laneRoot := filepath.Join(root, ".tillr", "items")
	for _, name := range []string{"item-a", "item-b"} {
		addWorktree(t, root, filepath.Join(laneRoot, name), env)
	}
	opts := Options{Root: root, Store: storePath, GitEnv: env, DryRun: true, RetainAgeSet: true, Now: time.Now().Add(time.Hour)}
	rep, err := Run(context.Background(), noPendingCheckouts, opts)
	if err != nil || len(rep.PrunedLanes) != 2 {
		t.Fatalf("dry run: err=%v report=%+v", err, rep)
	}
	if entries, err := os.ReadDir(laneRoot); err != nil || len(entries) != 2 {
		t.Fatalf("dry run changed lane root: entries=%v err=%v", entries, err)
	}
	unlock, acquired, err := lanelock.TryClaim(laneRoot, "item-a")
	if err != nil || !acquired {
		t.Fatalf("TryClaim: acquired=%v err=%v", acquired, err)
	}
	defer unlock()
	opts.DryRun = false
	rep, err = Run(context.Background(), noPendingCheckouts, opts)
	if err != nil || len(rep.Errors) != 0 || len(rep.PrunedLanes) != 1 || rep.PrunedLanes[0].Name != "item-b" {
		t.Fatalf("collection during claim: err=%v report=%+v", err, rep)
	}
	if !dirExists(filepath.Join(laneRoot, "item-a", "worktree")) || dirExists(filepath.Join(laneRoot, "item-b")) {
		t.Fatal("expected only the claimed checkout to survive")
	}
}

func TestRunRequiresPendingCheckoutReaderAndFailsClosed(t *testing.T) {
	ctx := context.Background()
	root, storePath, env := initTestRepo(t)
	laneRoot := filepath.Join(root, ".tillr", "items")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO items(item_id, title, state, updated_at) VALUES ('item-a', 'A', 'in-queue', 1), ('item-b', 'B', 'in-queue', 1)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	a := addWorktree(t, root, filepath.Join(laneRoot, "item-a"), env)
	b := addWorktree(t, root, filepath.Join(laneRoot, "item-b"), env)
	opts := Options{Root: root, Store: storePath, GitEnv: env}
	if _, err := Run(ctx, nil, opts); err == nil || !dirExists(a) || !dirExists(b) {
		t.Fatalf("missing reader did not stop GC: %v", err)
	}
	calls := 0
	rep, err := Run(ctx, func(r *store.Reader, ids []string) (map[string]bool, error) {
		calls++
		if calls == 1 {
			if len(ids) != 2 {
				t.Fatalf("expected one batch of open items, got %v", ids)
			}
			return nil, nil
		}
		if len(ids) != 1 {
			t.Fatalf("expected one item per locked recheck, got %v", ids)
		}
		if ids[0] == "item-a" {
			return nil, os.ErrPermission
		}
		return nil, nil
	}, opts)
	if err != nil || calls != 3 || len(rep.Errors) != 1 || !dirExists(a) || dirExists(b) {
		t.Fatalf("recheck error: calls=%d err=%v report=%+v", calls, err, rep)
	}
}

func TestRunRetainsReusedProducerSessionUntilConsumersSettle(t *testing.T) {
	ctx := context.Background()
	root, storePath, env := initTestRepo(t)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	oldTime := now.Add(-10 * 24 * time.Hour)

	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		queries := []string{
			`CREATE TABLE IF NOT EXISTS node_runs (item_id TEXT NOT NULL, attempt INTEGER NOT NULL, node_id TEXT NOT NULL, run_id TEXT NOT NULL UNIQUE, outcome TEXT NOT NULL, PRIMARY KEY(item_id, attempt, node_id))`,
			`CREATE TABLE IF NOT EXISTS node_reused (item_id TEXT NOT NULL, attempt INTEGER NOT NULL, node_id TEXT NOT NULL, source_attempt INTEGER NOT NULL, PRIMARY KEY(item_id, attempt, node_id))`,
			`INSERT INTO items (item_id, title, state, updated_at) VALUES ('item-consumer', 'consumer', 'in-queue', 1)`,
			`INSERT INTO items (item_id, title, state, updated_at) VALUES ('item-done', 'done', 'in-queue', 1)`,
			`UPDATE items SET state = 'landed' WHERE item_id = 'item-done'`,
			// Producer run recorded in node_runs and reused by attempt 2 via node_reused.
			// Simulate a runs row without item_id (e.g. NULL) so only node_runs/node_reused links it.
			`INSERT INTO runs (run_id, item_id, lane_id, backend, state, started_at, finished_at) VALUES ('run-item-consumer-a1-n1', NULL, 'item-consumer', 'test', 'exited', 1, 2)`,
			`INSERT INTO runs (run_id, item_id, lane_id, backend, state, started_at, finished_at) VALUES ('run-done-1', 'item-done', 'item-done', 'test', 'exited', 1, 2)`,
			`INSERT INTO node_runs (item_id, attempt, node_id, run_id, outcome) VALUES ('item-consumer', 1, 'plan', 'run-item-consumer-a1-n1', 'passed')`,
			`INSERT INTO node_reused (item_id, attempt, node_id, source_attempt) VALUES ('item-consumer', 2, 'plan', 1)`,
		}
		for _, q := range queries {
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
	makeRunDir := func(name, sessionID string, mt time.Time) string {
		t.Helper()
		p := filepath.Join(loopDir, name)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		if sessionID != "" {
			if err := os.WriteFile(filepath.Join(p, "session-id"), []byte(sessionID+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Chtimes(p, mt, mt); err != nil {
			t.Fatal(err)
		}
		return p
	}

	producerDir := makeRunDir("run-item-consumer-a1-n1", "11111111-1111-4111-8111-111111111111", oldTime)
	doneDir := makeRunDir("run-done-1", "22222222-2222-4222-8222-222222222222", oldTime)

	// 1. While the downstream consumer item is active, GC must retain the reused producer session-id.
	rep, err := Run(ctx, noPendingCheckouts, Options{
		Root:           root,
		Store:          storePath,
		RetainAge:      7 * 24 * time.Hour,
		MaxLoopRuns:    1,
		MaxLoopRunsSet: true,
		Now:            now,
		GitEnv:         env,
	})
	if err != nil {
		t.Fatalf("Run (active consumer): %v", err)
	}
	if !dirExists(producerDir) {
		t.Fatalf("GC pruned reused producer dir %s while consumer item-consumer is active (pruned=%+v)", producerDir, rep.PrunedLoopRuns)
	}
	if _, err := os.Stat(filepath.Join(producerDir, "session-id")); err != nil {
		t.Fatalf("reused producer session-id missing while consumer active: %v", err)
	}
	if dirExists(doneDir) {
		t.Fatalf("expected unrelated terminal run-done-1 to be pruned")
	}

	// 2. Even if item-consumer becomes terminal, an unsettled read_only_runs consumer still retains it.
	s, err = store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state = 'landed' WHERE item_id = 'item-consumer'`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO read_only_runs (run_id, group_id, item_id, lane_id, settled) VALUES ('run-item-consumer-ro', 'group-1', 'item-consumer', 'item-consumer', 0)`)
		return err
	})
	s.Close()
	if err != nil {
		t.Fatal(err)
	}

	if _, err := Run(ctx, noPendingCheckouts, Options{
		Root:           root,
		Store:          storePath,
		RetainAge:      7 * 24 * time.Hour,
		MaxLoopRuns:    1,
		MaxLoopRunsSet: true,
		Now:            now,
		GitEnv:         env,
	}); err != nil {
		t.Fatalf("Run (unsettled read_only_runs): %v", err)
	}
	if !dirExists(producerDir) {
		t.Fatalf("GC pruned reused producer dir %s while read_only_runs is unsettled", producerDir)
	}

	// 3. Once all downstream consumers settle, GC cleans up the expired producer dir.
	s, err = store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE read_only_runs SET settled = 1 WHERE item_id = 'item-consumer'`)
		return err
	})
	s.Close()
	if err != nil {
		t.Fatal(err)
	}

	rep, err = Run(ctx, noPendingCheckouts, Options{
		Root:           root,
		Store:          storePath,
		RetainAge:      7 * 24 * time.Hour,
		MaxLoopRuns:    1,
		MaxLoopRunsSet: true,
		Now:            now,
		GitEnv:         env,
	})
	if err != nil {
		t.Fatalf("Run (settled consumer): %v", err)
	}
	if dirExists(producerDir) {
		t.Fatalf("expected GC to prune settled producer dir %s (kept=%d, skipped=%+v)", producerDir, rep.KeptLoopRuns, rep.Skipped)
	}
}

// TestRunWorktreePruneReapsStaleAdminEntriesWithoutRemovals proves that a
// non-dry-run pass runs `git worktree prune` even when it removes no lane
// directory and no worktree: a linked worktree whose checkout was deleted
// out-of-band leaves a stale .git/worktrees/<name> entry that must be reaped.
func TestRunWorktreePruneReapsStaleAdminEntriesWithoutRemovals(t *testing.T) {
	root, storePath, env := initTestRepo(t)
	wt := filepath.Join(t.TempDir(), "stale-wt")
	gitIn := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	gitIn("worktree", "add", "-b", "stale-branch", wt)
	adminDir := filepath.Join(root, ".git", "worktrees", filepath.Base(wt))
	if !dirExists(adminDir) {
		t.Fatalf("expected admin entry %s after worktree add", adminDir)
	}
	if err := os.RemoveAll(wt); err != nil {
		t.Fatal(err)
	}

	rep, err := Run(context.Background(), noPendingCheckouts, Options{
		Root:   root,
		Store:  storePath,
		Now:    time.Now().UTC(),
		GitEnv: env,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(rep.PrunedWorktrees) != 0 || len(rep.PrunedLoopRuns) != 0 {
		t.Fatalf("expected no removals in pass, got %+v", rep)
	}
	if dirExists(adminDir) {
		t.Fatalf("expected unconditional git worktree prune to reap stale admin entry %s", adminDir)
	}
}

func TestGCProofReferencedLaneDryRunParityAndWorktreeStrip(t *testing.T) {
	root, storePath, env := initTestRepo(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	oldTime := now.Add(-10 * 24 * time.Hour)
	itemsRoot := filepath.Join(root, ".tillr", "items")

	// Lane 1: proof artifact is report.md in the lane dir; clean worktree/ should be stripped.
	laneStrip := filepath.Join(itemsRoot, "item-landed-strip")
	wtStrip := addWorktree(t, root, laneStrip, env)
	reportFile := filepath.Join(laneStrip, "report.md")
	if err := os.WriteFile(reportFile, []byte("proof report\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	setDirTimes(t, laneStrip, oldTime)

	// Lane 2: proof artifact explicitly points inside worktree/; worktree/ must be protected.
	laneKeepWT := filepath.Join(itemsRoot, "item-landed-keepwt")
	wtKeep := addWorktree(t, root, laneKeepWT, env)
	wtProofFile := filepath.Join(wtKeep, "evidence.txt")
	if err := os.WriteFile(wtProofFile, []byte("evidence\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Commit evidence.txt or keep it untracked? A clean worktree won't have untracked files;
	// proof artifact ref still protects wtKeep even before dirty check.
	setDirTimes(t, laneKeepWT, oldTime)

	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,kind,updated_at) VALUES
			('item-landed-strip','strip','in-queue','',1),
			('item-landed-keepwt','keepwt','in-queue','',1)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id IN ('item-landed-strip','item-landed-keepwt')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,artifact_refs)
			VALUES('run-strip','item-landed-strip','item-landed-strip','test','finished',1,2,?)`,
			`[{"kind":"proof","ref":`+strconv.Quote(reportFile)+`}]`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,artifact_refs)
			VALUES('run-keepwt','item-landed-keepwt','item-landed-keepwt','test','finished',1,2,?)`,
			`[{"kind":"proof","ref":`+strconv.Quote(wtProofFile)+`}]`)
		return err
	}); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()

	baseOpts := Options{
		Root:            root,
		Store:           storePath,
		LaneRoot:        itemsRoot,
		Now:             now,
		GitEnv:          env,
		RetainAge:       0,
		RetainAgeSet:    true,
		MaxItemsPerPass: 20,
	}

	dryOpts := baseOpts
	dryOpts.DryRun = true
	dryRep, err := Run(ctx, noPendingCheckouts, dryOpts)
	if err != nil {
		t.Fatalf("DryRun: %v", err)
	}
	if len(dryRep.PrunedLanes) != 0 {
		t.Fatalf("DryRun PrunedLanes = %+v, want 0 (both lanes are proof-referenced)", dryRep.PrunedLanes)
	}
	if len(dryRep.PrunedWorktrees) != 1 || dryRep.PrunedWorktrees[0].Path != wtStrip {
		t.Fatalf("DryRun PrunedWorktrees = %+v (PrunedLanes=%+v Skipped=%+v), want [%s]", dryRep.PrunedWorktrees, dryRep.PrunedLanes, dryRep.Skipped, wtStrip)
	}

	rep, err := Run(ctx, noPendingCheckouts, baseOpts)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(rep.PrunedLanes) != 0 {
		t.Fatalf("Run PrunedLanes = %+v, want 0", rep.PrunedLanes)
	}
	if len(rep.PrunedWorktrees) != 1 || rep.PrunedWorktrees[0].Path != wtStrip {
		t.Fatalf("Run PrunedWorktrees = %+v, want [%s]", rep.PrunedWorktrees, wtStrip)
	}
	if dirExists(wtStrip) {
		t.Fatalf("stripped worktree %s still exists", wtStrip)
	}
	if _, err := os.Stat(reportFile); err != nil {
		t.Fatalf("proof report %s was deleted: %v", reportFile, err)
	}
	if !dirExists(wtKeep) {
		t.Fatalf("proof-protected worktree %s was deleted", wtKeep)
	}
	if _, err := os.Stat(wtProofFile); err != nil {
		t.Fatalf("proof-protected file %s was deleted: %v", wtProofFile, err)
	}
}

func TestRunDecodesHistoricalProofEventsOnce(t *testing.T) {
	const history = 96
	opts, write := terminalArtifactFixture(t, 4)
	write(func(tx *store.Tx) error {
		kinds := []string{"item.verdict", "gate.verdict", "drain.gate-verdict"}
		for i := range history {
			lane := filepath.Join(opts.LaneRoot, "item-proof-"+strconv.Itoa(i%4))
			payload := `{"evidence":[` + strconv.Quote(filepath.Join(lane, "proof.report.md")) + `,` +
				strconv.Quote(filepath.Join(lane, "run-old.log")) + `]}`
			if _, err := tx.Exec(`INSERT INTO events(ts, kind, object_type, object_id, payload) VALUES(1, ?, 'item', 'other', ?)`, kinds[i%len(kinds)], payload); err != nil {
				return err
			}
		}
		return nil
	})
	decoded := 0
	opts.decodeProofEvent = func(refs map[string]bool, payload []byte) error {
		decoded++
		return addProofPayloadRefs(refs, payload)
	}
	for pass := range 2 {
		decoded = 0
		rep, err := Run(context.Background(), noPendingCheckouts, opts)
		if err != nil || len(rep.Errors) != 0 || len(rep.PrunedArtifacts) != 0 {
			t.Fatalf("pass %d: expected no removals or errors, got %+v, %v", pass, rep, err)
		}
		protected := 0
		for _, skip := range rep.Skipped {
			if skip.Kind == "artifact" && skip.Reason == "proof-referenced" {
				protected++
			}
		}
		if protected != 8 || decoded != history {
			t.Fatalf("pass %d: protected %d artifacts and decoded %d rows, want 8 artifacts and %d rows", pass, protected, decoded, history)
		}
	}
}

func TestRunLockedTerminalArtifactProofDelta(t *testing.T) {
	for _, tc := range []struct {
		name    string
		corrupt bool
	}{
		{"cross-object", false},
		{"corrupt", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts, write := terminalArtifactFixture(t, 2)
			lane := filepath.Join(opts.LaneRoot, "item-proof-0")
			proof := filepath.Join(lane, "proof.report.md")
			sibling := filepath.Join(lane, "run-old.log")
			laterProof := filepath.Join(opts.LaneRoot, "item-proof-1", "proof.report.md")
			scratchProof := seedLaneScratch(t, opts.LaneRoot, "item-proof-0", "run-proof", 10, 48*time.Hour, opts.Now)
			opts.MaxLaneScratchRunsSet = true // Without proof protection, the sweep removes this run.
			inserted := false
			decoded := 0
			opts.decodeProofEvent = func(refs map[string]bool, payload []byte) error {
				decoded++
				return addProofPayloadRefs(refs, payload)
			}
			opts.HasLiveProcess = func(path string) bool {
				if path != lane || inserted {
					return false
				}
				inserted = true // The baseline is complete, and the lane recheck has not started.
				write(func(tx *store.Tx) error {
					payload := `{"evidence":[` + strconv.Quote(proof) + `,` + strconv.Quote(laterProof) + `,` + strconv.Quote(scratchProof) + `]}`
					if tc.corrupt {
						if _, err := tx.Exec(`DROP INDEX idx_events_payload_run_id`); err != nil {
							return err
						}
						payload = `{"evidence":` // Simulate an unreadable verdict in the log.
					}
					_, err := tx.Exec(`INSERT INTO events(ts, kind, object_type, object_id, payload) VALUES(1, 'drain.gate-verdict', 'gate', 'unrelated-gate', ?)`, payload)
					return err
				})
				return false
			}
			rep, err := Run(context.Background(), noPendingCheckouts, opts)
			if !inserted {
				t.Fatal("did not inject verdict after baseline")
			}
			for _, path := range []string{proof, laterProof, scratchProof} {
				if _, err := os.Stat(path); err != nil {
					t.Fatalf("proof path %s did not survive: %v", path, err)
				}
			}
			_, siblingErr := os.Stat(sibling)
			if tc.corrupt {
				if !strings.Contains(strings.Join(append(rep.Errors, fmt.Sprint(err)), " "), "decoding proof event") || siblingErr != nil || len(rep.PrunedArtifacts) != 0 {
					t.Fatalf("corrupt proof did not fail closed: sibling stat=%v, errors=%v, err=%v, pruned=%v", siblingErr, rep.Errors, err, rep.PrunedArtifacts)
				}
			} else if err != nil || len(rep.Errors) != 0 || !os.IsNotExist(siblingErr) || decoded != 1 {
				t.Fatalf("cross-object proof delta: sibling stat=%v, decoded=%d want 1, errors=%v, err=%v", siblingErr, decoded, rep.Errors, err)
			}
		})
	}
}

func terminalArtifactFixture(t *testing.T, lanes int) (Options, func(func(*store.Tx) error)) {
	t.Helper()
	root, storePath, env := initTestRepo(t)
	opts := Options{
		Root: root, Store: storePath, GitEnv: env, LaneRoot: filepath.Join(root, ".tillr", "items"),
		Now: time.Now().UTC(), RetainAgeSet: true, SkipKnownItemWorktrees: true,
	}
	ctx := context.Background()
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	write := func(fn func(*store.Tx) error) {
		t.Helper()
		if err := s.WriteTx(ctx, fn); err != nil {
			t.Fatal(err)
		}
	}
	write(func(tx *store.Tx) error {
		for i := range lanes {
			id := "item-proof-" + strconv.Itoa(i)
			if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, updated_at) VALUES(?, ?, 'in-queue', 1)`, id, id); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id=?`, id); err != nil {
				return err
			}
			lane := filepath.Join(opts.LaneRoot, id)
			if err := os.MkdirAll(lane, 0o755); err != nil {
				return err
			}
			for _, name := range []string{"proof.report.md", "run-old.log"} {
				path := filepath.Join(lane, name)
				if err := os.WriteFile(path, []byte(name), 0o644); err != nil {
					return err
				}
				old := opts.Now.Add(-48 * time.Hour)
				if err := os.Chtimes(path, old, old); err != nil {
					return err
				}
			}
		}
		return nil
	})
	return opts, write
}

func TestArtifactPathProtectedParity(t *testing.T) {
	for _, tc := range []struct {
		name, path, ref string
		want            bool
	}{
		{"exact", "/a/b", "/a/b", true},
		{"ancestor", "/a/b", "/a", true},
		{"descendant", "/a/b", "/a/b/c", true},
		{"sibling-prefix", "/a/b", "/a/bc", false},
		{"root", "/", "/a/b", true},
		{"root-ancestor", "/a/b", "/", true},
		{"relative-in-middle", "/a/b/c/d", "b/c", true},
		{"relative-descendant", "/a/b/c", "b/c/d", true},
		{"relative-repeated-component", "/a/b/b/c", "b/c", true},
		{"relative-component-mismatch", "/a/b/c", "b/d", false},
		{"relative-dot", "/a/b", ".", false},
		{"relative-dot-exact", ".", ".", true},
		{"relative-parent", "../a/b", "../a", true},
		{"absolute-ref-relative-candidate", "a/b", "/a/b", false},
		{"clean-candidate", "/a/x/../b", "/a/b", true},
		{"unclean-ref-is-not-exact", "/a/b", "/a/x/../b", false},
		{"unclean-ref-ancestor", "/a/b/c", "/a/x/../b", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var index protectedPathIndex
			index.addAll(map[string]bool{tc.ref: true, "/unrelated/path": true})
			if got := index.contains(tc.path); got != tc.want {
				t.Errorf("artifactPathProtected(%q, %q) = %t, want %t", tc.path, tc.ref, got, tc.want)
			}
		})
	}
}
