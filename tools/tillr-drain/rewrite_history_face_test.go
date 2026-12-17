package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/internal/rewritehistory"
	"github.com/mschulkind-oss/tillr-drain/presence"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

func setupFaceRepoAndStore(t *testing.T) (root, storePath, oldTip, newTip, mapPath string) {
	t.Helper()
	root = t.TempDir()
	runGitCmd(t, root, "init", "-b", "main")
	runGitCmd(t, root, "config", "user.name", "Test Owner")
	runGitCmd(t, root, "config", "user.email", "owner@example.com")

	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("hello\n"), 0644); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, root, "add", "a.txt")
	runGitCmd(t, root, "commit", "-m", "initial")
	oldTip = runGitCmd(t, root, "rev-parse", "HEAD")

	// Create a rewritten main commit with the same tree.
	newTip = runGitCmd(t, root, "commit-tree", oldTip+"^{tree}", "-m", "rewritten initial")
	runGitCmd(t, root, "update-ref", "refs/heads/main", newTip)
	runGitCmd(t, root, "update-ref", "refs/tillr/trunk-history/observed", oldTip)

	mapPath = filepath.Join(t.TempDir(), "commit-map")
	if err := os.WriteFile(mapPath, []byte(oldTip+" "+newTip+"\n"), 0644); err != nil {
		t.Fatal(err)
	}

	storeDir := filepath.Join(root, ".tillr")
	if err := os.MkdirAll(storeDir, 0755); err != nil {
		t.Fatal(err)
	}
	storePath = filepath.Join(storeDir, "state.db")
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS trunk_history (id INTEGER PRIMARY KEY, observed_tip TEXT NOT NULL DEFAULT '', lost_tip TEXT NOT NULL DEFAULT '')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO trunk_history(id, observed_tip, lost_tip) VALUES (1, ?, '')`, oldTip); err != nil {
			return err
		}
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS drain_sessions (session_id TEXT PRIMARY KEY, started_at INTEGER NOT NULL, refreshed_at INTEGER NOT NULL, next_pass_at INTEGER NOT NULL, loop_owner BLOB, lanes TEXT, process_priority TEXT, stop_requested INTEGER, ended_at INTEGER)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS lanes (lane_id TEXT PRIMARY KEY, state TEXT NOT NULL, retention_state TEXT NOT NULL DEFAULT 'free', lease_epoch INTEGER NOT NULL DEFAULT 0, run_id TEXT, leased_until INTEGER)`); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return root, storePath, oldTip, newTip, mapPath
}

func runGitCmd(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestRewriteHistoryFaceHelp(t *testing.T) {
	if code := rewriteHistoryFace([]string{"--help"}); code != record.ExitOK {
		t.Fatalf("rewriteHistoryFace(--help) = %d, want %d", code, record.ExitOK)
	}
}

func TestRewriteHistoryFaceRefusesLiveLoopWorkerAndHeavyLockWithExit1(t *testing.T) {
	t.Run("live-loop-session", func(t *testing.T) {
		root, storePath, oldTip, _, mapPath := setupFaceRepoAndStore(t)
		here, err := presence.CurrentOwner()
		if err != nil {
			t.Fatal(err)
		}
		ownerRaw, _ := json.Marshal(*here)
		s, err := store.Open(context.Background(), storePath, true)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO drain_sessions(session_id, started_at, refreshed_at, next_pass_at, loop_owner) VALUES ('live-sess', 1, 1, ?, ?)`,
				time.Now().Add(time.Minute).UnixMilli(), ownerRaw)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		s.Close()

		if code := rewriteHistoryFace([]string{"--root", root, "--store", storePath, "--commit-map", mapPath}); code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
		if got := runGitCmd(t, root, "rev-parse", "refs/tillr/trunk-history/observed"); got != oldTip {
			t.Fatalf("observed ref mutated on refusal: got %s, want %s", got, oldTip)
		}
	})

	t.Run("active-worker-lease", func(t *testing.T) {
		root, storePath, oldTip, _, mapPath := setupFaceRepoAndStore(t)
		s, err := store.Open(context.Background(), storePath, true)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO lanes(lane_id, state, run_id, leased_until) VALUES ('lane-1', 'leased', 'run-live-1', ?)`,
				time.Now().Add(5*time.Minute).UnixMilli())
			return err
		}); err != nil {
			t.Fatal(err)
		}
		s.Close()

		if code := rewriteHistoryFace([]string{"--root", root, "--store", storePath, "--commit-map", mapPath}); code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
		if got := runGitCmd(t, root, "rev-parse", "refs/tillr/trunk-history/observed"); got != oldTip {
			t.Fatalf("observed ref mutated on refusal: got %s, want %s", got, oldTip)
		}
	})

	t.Run("detached-heavy-running-lock", func(t *testing.T) {
		root, storePath, oldTip, _, mapPath := setupFaceRepoAndStore(t)
		gateDir := filepath.Join(root, ".git", "tillr-gate")
		if err := os.MkdirAll(gateDir, 0755); err != nil {
			t.Fatal(err)
		}
		lockFile, err := os.OpenFile(filepath.Join(gateDir, heavy.RunningLockFile), os.O_CREATE|os.O_RDWR, 0644)
		if err != nil {
			t.Fatal(err)
		}
		defer lockFile.Close()
		if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN) }()

		if code := rewriteHistoryFace([]string{"--root", root, "--store", storePath, "--commit-map", mapPath}); code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
		if got := runGitCmd(t, root, "rev-parse", "refs/tillr/trunk-history/observed"); got != oldTip {
			t.Fatalf("observed ref mutated on refusal: got %s, want %s", got, oldTip)
		}
	})
}

func TestRewriteHistoryFaceJSONSucceedsWhenQuiescent(t *testing.T) {
	root, storePath, oldTip, newTip, mapPath := setupFaceRepoAndStore(t)
	if code := rewriteHistoryFace([]string{"--root", root, "--store", storePath, "--commit-map", mapPath, "--json"}); code != record.ExitOK {
		t.Fatalf("exit code = %d, want %d", code, record.ExitOK)
	}
	if got := runGitCmd(t, root, "rev-parse", "refs/tillr/trunk-history/observed"); got != newTip {
		t.Fatalf("observed ref = %s, want %s (old %s)", got, newTip, oldTip)
	}
	var _ = rewritehistory.Result{}
}

func TestRewriteHistoryFaceIgnoresDeadLocalLoopSession(t *testing.T) {
	root, storePath, _, newTip, mapPath := setupFaceRepoAndStore(t)
	here, err := presence.CurrentOwner()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	start, err := presence.ProcessStart(cmd.Process.Pid)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatal(err)
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()

	deadOwner := *here
	deadOwner.PID = cmd.Process.Pid
	deadOwner.Start = start
	ownerRaw, _ := json.Marshal(deadOwner)

	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO drain_sessions(session_id, started_at, refreshed_at, next_pass_at, loop_owner) VALUES ('dead-sess', 1, 1, ?, ?)`,
			time.Now().Add(time.Minute).UnixMilli(), ownerRaw)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()

	if code := rewriteHistoryFace([]string{"--root", root, "--store", storePath, "--commit-map", mapPath, "--json"}); code != record.ExitOK {
		t.Fatalf("exit code = %d, want %d", code, record.ExitOK)
	}
	if got := runGitCmd(t, root, "rev-parse", "refs/tillr/trunk-history/observed"); got != newTip {
		t.Fatalf("observed ref = %s, want %s", got, newTip)
	}
}
