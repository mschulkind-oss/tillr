package rewritehistory

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/fixer"
	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/preserved"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func runGitTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func setupRewriteTestRepo(t *testing.T) (root, storePath, c0, c1, c2, c2New, c1New string) {
	t.Helper()
	root = t.TempDir()
	runGitTest(t, root, "init", "-b", "main")
	runGitTest(t, root, "config", "user.name", "Test Owner")
	runGitTest(t, root, "config", "user.email", "owner@example.com")

	if err := os.WriteFile(filepath.Join(root, "secret.txt"), []byte("secret\n"), 0644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, root, "add", "secret.txt")
	runGitTest(t, root, "commit", "-m", "c0: secret only")
	c0 = runGitTest(t, root, "rev-parse", "HEAD")

	if err := os.WriteFile(filepath.Join(root, "app.txt"), []byte("v1\n"), 0644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, root, "add", "app.txt")
	runGitTest(t, root, "commit", "-m", "c1: add app")
	c1 = runGitTest(t, root, "rev-parse", "HEAD")

	runGitTest(t, root, "rm", "secret.txt")
	runGitTest(t, root, "commit", "-m", "c2: remove secret")
	c2 = runGitTest(t, root, "rev-parse", "HEAD")

	// Rewritten history: c0 pruned (0000...), c1 -> c1New (no secret.txt), c2 pruned to c1New.
	c1New = runGitTest(t, root, "commit-tree", c2+"^{tree}", "-m", "c1New: add app without secret")
	c2New = c1New
	runGitTest(t, root, "update-ref", "refs/heads/main", c2New)
	runGitTest(t, root, "checkout", "--force", "main")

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
		if _, err := tx.Exec(`INSERT INTO trunk_history(id, observed_tip, lost_tip) VALUES (1, ?, '')`, c2); err != nil {
			return err
		}
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS rolling_state (id INTEGER PRIMARY KEY, watermark_sha TEXT NOT NULL DEFAULT '', landings_since INTEGER NOT NULL DEFAULT 0, last_run_at INTEGER NOT NULL DEFAULT 0, last_tip_sha TEXT NOT NULL DEFAULT '', last_outcome TEXT NOT NULL DEFAULT '')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO rolling_state(id, watermark_sha, last_tip_sha) VALUES (1, ?, ?)`, c2, c2); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return root, storePath, c0, c1, c2, c2New, c1New
}

func TestRewriteHistoryOptionARefHygieneAndAllowOldRefs(t *testing.T) {
	root, storePath, c0, c1, c2, c2New, c1New := setupRewriteTestRepo(t)
	ctx := context.Background()

	// Create refs across all Option A namespaces.
	runGitTest(t, root, "update-ref", "refs/tillr/trunk-history/accepted/"+c2, c2)
	runGitTest(t, root, "update-ref", "refs/tillr/trunk-history/lost", c2)
	runGitTest(t, root, "update-ref", "refs/tillr/landed/run-old", c1)
	runGitTest(t, root, "update-ref", "refs/tillr/published/origin/main", c2)
	runGitTest(t, root, "update-ref", "refs/tillr/runs/run-settled", c1)
	runGitTest(t, root, "update-ref", "refs/tillr/runs-long/abcdef", c1)
	runGitTest(t, root, "update-ref", "refs/tillr/items/item-settled", c1)
	runGitTest(t, root, "update-ref", "refs/tillr/items-long/abcdef", c1)
	runGitTest(t, root, "update-ref", "refs/tillr/item-nodes/item-settled/n1", c1)
	runGitTest(t, root, "update-ref", "refs/tillr/item-nodes-long/abcdef", c1)
	runGitTest(t, root, "update-ref", "refs/tillr/preserved/run-settled", c1)
	runGitTest(t, root, "update-ref", "refs/heads/tillr/items/idle-lane", c1)

	// Create an unmapped custody ref under refs/tillr/ended/ that cannot replay cleanly
	// (e.g. a commit touching secret.txt with parent c0 which was pruned to 0000...).
	if err := os.WriteFile(filepath.Join(root, "only-secret-edit.txt"), []byte("x\n"), 0644); err != nil {
		t.Fatal(err)
	}
	unmappedTree := runGitTest(t, root, "commit-tree", c0+"^{tree}", "-p", c0, "-m", "ended on pruned c0")
	runGitTest(t, root, "update-ref", "refs/tillr/ended/run-ended-old", unmappedTree)

	// Also test held/*, recovery/*, refs/heads/recovery/*, owner-recovery/* refusal.
	mapPath := filepath.Join(t.TempDir(), "commit-map")
	mapBody := c0 + " " + strings.Repeat("0", 40) + "\n" +
		c1 + " " + c1New + "\n" +
		c2 + " " + strings.Repeat("0", 40) + "\n"
	if err := os.WriteFile(mapPath, []byte(mapBody), 0644); err != nil {
		t.Fatal(err)
	}

	// Default (AllowOldRefs = false) must refuse BEFORE mutating any ref!
	if _, err := RewriteHistory(ctx, Request{
		Root: root, Store: storePath, CommitMapPath: mapPath, Now: time.Now().UTC(),
	}); err == nil {
		t.Fatal("expected refusal when refs/tillr/ended/run-ended-old reaches unmapped pre-rewrite commit")
	}
	if got := runGitTest(t, root, "rev-parse", "refs/tillr/trunk-history/lost"); got != c2 {
		t.Fatalf("lost ref mutated on refusal: got %s, want %s", got, c2)
	}

	// Delete ended ref and test each of the other custody namespaces refuses when unmapped.
	runGitTest(t, root, "update-ref", "-d", "refs/tillr/ended/run-ended-old")
	for _, ref := range []string{
		"refs/tillr/held/h1",
		"refs/tillr/recovery/r1",
		"refs/heads/recovery/r2",
		"refs/tillr/owner-recovery/o1",
	} {
		runGitTest(t, root, "update-ref", ref, unmappedTree)
		if _, err := RewriteHistory(ctx, Request{
			Root: root, Store: storePath, CommitMapPath: mapPath, Now: time.Now().UTC(),
		}); err == nil {
			t.Fatalf("expected refusal for unmapped %s", ref)
		}
		runGitTest(t, root, "update-ref", "-d", ref)
	}

	// Now run RewriteHistory with zero unmapped custody refs.
	res, err := RewriteHistory(ctx, Request{
		Root: root, Store: storePath, CommitMapPath: mapPath, Now: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("RewriteHistory: %v", err)
	}
	if res.NewTip != c2New || !res.SameTipTree {
		t.Fatalf("unexpected tip/tree: %+v", res)
	}

	// Verify deleted refs are gone.
	for _, gone := range []string{
		"refs/tillr/trunk-history/accepted/" + c2,
		"refs/tillr/trunk-history/lost",
		"refs/tillr/runs/run-settled",
		"refs/tillr/runs-long/abcdef",
		"refs/tillr/items/item-settled",
		"refs/tillr/items-long/abcdef",
		"refs/tillr/item-nodes/item-settled/n1",
		"refs/tillr/item-nodes-long/abcdef",
		"refs/tillr/preserved/run-settled",
	} {
		if oid, _ := (Repo{Dir: root}).RevParse(ctx, gone); oid != "" {
			t.Errorf("expected %s to be deleted, still points to %s", gone, oid)
		}
	}

	// Verify moved refs point to c1New / c2New.
	for _, moved := range []string{
		"refs/tillr/landed/run-old",
		"refs/tillr/published/origin/main",
		"refs/heads/tillr/items/idle-lane",
	} {
		if got := runGitTest(t, root, "rev-parse", moved); got != c2New {
			t.Errorf("%s = %s, want %s", moved, got, c2New)
		}
	}

	// Verify git for-each-ref holds zero pre-rewrite commits and git gc --prune=now purges them.
	allRefs := runGitTest(t, root, "for-each-ref", "--format=%(objectname)")
	for _, oid := range strings.Fields(allRefs) {
		if oid == c0 || oid == c1 || oid == c2 || oid == unmappedTree {
			t.Errorf("git for-each-ref still holds pre-rewrite commit %s", oid)
		}
	}
	runGitTest(t, root, "reflog", "expire", "--expire=now", "--all")
	runGitTest(t, root, "gc", "--prune=now")
	if (Repo{Dir: root}).Exists(ctx, c0) {
		t.Errorf("pre-rewrite commit c0 %s survived git gc --prune=now", c0)
	}
	_ = drainmodel.PinRef
	_ = preserved.Prefix
}

func TestRewriteHistoryDropMissingSkipsSupersededAttempt(t *testing.T) {
	root, storePath, c0, _, c2, c2New, _ := setupRewriteTestRepo(t)
	ctx := context.Background()
	oldRunID := "run-old"
	newRunID := "run-new"
	missingHead := strings.Repeat("f", 40)

	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		payloads := []struct {
			runID   string
			payload string
		}{
			{oldRunID, fmt.Sprintf(`{"base_sha":%q,"decision":{"item_id":"item-1","lane_id":"lane-1","run_request":{"run_id":%q,"worktree":".tillr/items/item-1/worktree"}},"candidate":{"base_sha":%q,"head_sha":%q}}`, c2, oldRunID, c2, missingHead)},
			{newRunID, fmt.Sprintf(`{"base_sha":%q,"decision":{"item_id":"item-1","lane_id":"lane-1","run_request":{"run_id":%q,"worktree":".tillr/items/item-1/worktree"}}}`, c2, newRunID)},
		}
		for _, p := range payloads {
			id := p.runID
			if _, err := tx.Append(event.Event{
				Kind: "drain.started", ObjectType: "run", ObjectID: &id,
				Payload: json.RawMessage(p.payload), At: time.Now().UTC(),
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		s.Close()
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	mapPath := filepath.Join(t.TempDir(), "map")
	if err := os.WriteFile(mapPath, []byte(c0+" "+strings.Repeat("0", 40)+"\n"+c2+" "+c2New+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	res, err := RewriteHistory(ctx, Request{
		Root: root, Store: storePath, CommitMapPath: mapPath,
		DropMissingCandidates: true, Now: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("RewriteHistory: %v", err)
	}
	if len(res.DroppedCandidates) != 0 || len(res.CarriedCandidates) != 0 {
		t.Fatalf("superseded candidate affected rewrite: dropped=%v carried=%+v", res.DroppedCandidates, res.CarriedCandidates)
	}
}

func TestRewriteHistoryDoesNotHoldStoreWriterDuringRollingGit(t *testing.T) {
	root, storePath, c0, c1, c2, c2New, c1New := setupRewriteTestRepo(t)
	ctx := context.Background()
	mapPath := filepath.Join(t.TempDir(), "map")
	mapBody := c0 + " " + strings.Repeat("0", 40) + "\n" +
		c1 + " " + c1New + "\n" +
		c2 + " " + strings.Repeat("0", 40) + "\n"
	if err := os.WriteFile(mapPath, []byte(mapBody), 0o644); err != nil {
		t.Fatal(err)
	}

	// Force rolling watermark translation down its slow rev-list fallback.
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE rolling_state SET watermark_sha=? WHERE id=1`, c0)
		return err
	}); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()

	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	started := filepath.Join(t.TempDir(), "rolling-git-started")
	release := filepath.Join(t.TempDir(), "release-rolling-git")
	wrapperDir := t.TempDir()
	wrapper := filepath.Join(wrapperDir, "git")
	script := `#!/bin/sh
case " $* " in
  *" rev-list --first-parent -n 128 "*)
    : > "$TILLR_ROLLING_GIT_STARTED"
    while [ ! -e "$TILLR_ROLLING_GIT_RELEASE" ]; do sleep 0.01; done
    ;;
esac
exec "$TILLR_REAL_GIT" "$@"
`
	if err := os.WriteFile(wrapper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TILLR_REAL_GIT", realGit)
	t.Setenv("TILLR_ROLLING_GIT_STARTED", started)
	t.Setenv("TILLR_ROLLING_GIT_RELEASE", release)
	t.Setenv("PATH", wrapperDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	finished := make(chan error, 1)
	go func() {
		_, rewriteErr := RewriteHistory(ctx, Request{
			Root: root, Store: storePath, CommitMapPath: mapPath, Now: time.Now().UTC(),
		})
		finished <- rewriteErr
	}()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if time.Now().After(deadline) {
			_ = os.WriteFile(release, nil, 0o644)
			t.Fatal("rewrite did not reach rolling watermark Git read")
		}
		time.Sleep(10 * time.Millisecond)
	}

	writer, err := store.Open(ctx, storePath, true)
	if err != nil {
		_ = os.WriteFile(release, nil, 0o644)
		t.Fatal(err)
	}
	writeCtx, cancel := context.WithTimeout(ctx, time.Second)
	writeErr := writer.WriteTx(writeCtx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE trunk_history SET lost_tip=lost_tip`)
		return err
	})
	cancel()
	writer.Close()
	_ = os.WriteFile(release, nil, 0o644)
	if rewriteErr := <-finished; rewriteErr != nil {
		t.Fatalf("RewriteHistory: %v", rewriteErr)
	}
	if writeErr != nil {
		t.Fatalf("control writer waited on rolling Git read: %v", writeErr)
	}
	if got := runGitTest(t, root, "rev-parse", "refs/heads/main"); got != c2New {
		t.Fatalf("main = %s, want %s", got, c2New)
	}
}

func TestRewriteHistoryChainedRewritesAndPrunedEmptyCommits(t *testing.T) {
	root, storePath, c0, c1, c2, c1New, _ := setupRewriteTestRepo(t)
	ctx := context.Background()

	// Rewrite 1: S_0 -> S_1 (c0 pruned, c1 -> c1New, c2 pruned to c1New).
	map1Path := filepath.Join(t.TempDir(), "map1")
	if err := os.WriteFile(map1Path, []byte(
		"old new\n"+
			c0+" "+strings.Repeat("0", 40)+"\n"+
			c1+" "+c1New+"\n"+
			c2+" "+strings.Repeat("0", 40)+"\n",
	), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := RewriteHistory(ctx, Request{
		Root: root, Store: storePath, CommitMapPath: map1Path, Now: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("rewrite 1: %v", err)
	}

	// Rewrite 2: S_1 -> S_2 (c1New -> c1Final).
	c1Final := runGitTest(t, root, "commit-tree", c1New+"^{tree}", "-m", "c1Final: second rewrite")
	runGitTest(t, root, "update-ref", "refs/heads/main", c1Final)
	map2Path := filepath.Join(t.TempDir(), "map2")
	if err := os.WriteFile(map2Path, []byte(c1New+" "+c1Final+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	res2, err := RewriteHistory(ctx, Request{
		Root: root, Store: storePath, CommitMapPath: map2Path, Now: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("rewrite 2: %v", err)
	}
	if res2.NewTip != c1Final {
		t.Fatalf("NewTip = %s, want %s", res2.NewTip, c1Final)
	}

	sr, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer sr.Close()
	err = sr.ReadTx(ctx, func(r *store.Reader) error {
		resolved, err := heavy.RewriteResolve(r, c1)
		if err != nil {
			return err
		}
		if resolved != c1Final {
			t.Fatalf("RewriteResolve(%s) = %s, want %s", c1, resolved, c1Final)
		}
		resolvedPruned, err := heavy.RewriteResolve(r, c2)
		if err != nil {
			return err
		}
		if resolvedPruned != c1Final {
			t.Fatalf("RewriteResolve(pruned %s) = %s, want %s", c2, resolvedPruned, c1Final)
		}
		aliases, err := heavy.RewriteAliases(r, c1Final)
		if err != nil {
			return err
		}
		if len(aliases) < 3 {
			t.Fatalf("RewriteAliases(%s) = %v, want at least 3 entries", c1Final, aliases)
		}
		var wm string
		if err := r.QueryRow(`SELECT watermark_sha FROM rolling_state WHERE id = 1`).Scan(&wm); err != nil {
			return err
		}
		if wm != c1Final {
			t.Fatalf("rolling_state.watermark_sha = %s, want %s", wm, c1Final)
		}
		var auditCount int
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ?`, runhistory.TrunkHistoryRewrittenKind).Scan(&auditCount); err != nil {
			return err
		}
		if auditCount != 2 {
			t.Fatalf("auditCount = %d, want 2", auditCount)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func setupGreenCarryRepo(t *testing.T, globalCfg string, policyPath string) (root, storePath, gateDir, c0, c1, c2 string) {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", globalCfg)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("TILLR_IDENTITY_POLICY", policyPath)

	root = t.TempDir()
	runGitTest(t, root, "init", "-b", "main")
	// Set identity via -c on each commit so repo-local config has no overrides.
	if err := os.WriteFile(filepath.Join(root, "base.txt"), []byte("base\n"), 0644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, root, "add", "base.txt")
	runGitTest(t, root, "-c", "user.name=Allowed Owner", "-c", "user.email=owner@example.com", "commit", "-m", "c0: base")
	c0 = runGitTest(t, root, "rev-parse", "HEAD")

	if err := os.WriteFile(filepath.Join(root, "secret.txt"), []byte("secret\n"), 0644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, root, "add", "secret.txt")
	runGitTest(t, root, "-c", "user.name=Allowed Owner", "-c", "user.email=owner@example.com", "commit", "-m", "c1: secret")
	c1 = runGitTest(t, root, "rev-parse", "HEAD")

	runGitTest(t, root, "rm", "secret.txt")
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("See "+c1[:10]+" for history.\n"), 0644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, root, "add", "README.md")
	runGitTest(t, root, "-c", "user.name=Allowed Owner", "-c", "user.email=owner@example.com", "commit", "-m", "c2: clean")
	c2 = runGitTest(t, root, "rev-parse", "HEAD")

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
		return func() error {
			_, err := tx.Exec(`INSERT INTO trunk_history(id, observed_tip, lost_tip) VALUES (1, ?, '')`, c2)
			return err
		}()
	}); err != nil {
		t.Fatal(err)
	}
	gateDir = filepath.Join(root, ".git", "tillr-gate")
	if err := os.MkdirAll(gateDir, 0755); err != nil {
		t.Fatal(err)
	}
	return root, storePath, gateDir, c0, c1, c2
}

func writeIdentityFixtures(t *testing.T) (globalCfg, policyPath string) {
	t.Helper()
	dir := t.TempDir()
	globalCfg = filepath.Join(dir, "gitconfig")
	if err := os.WriteFile(globalCfg, []byte("[user]\n\tname = Allowed Owner\n\temail = owner@example.com\n"), 0644); err != nil {
		t.Fatal(err)
	}
	policyPath = filepath.Join(dir, "allowed.json")
	raw, _ := json.Marshal([][]string{{"Allowed Owner", "owner@example.com"}})
	if err := os.WriteFile(policyPath, raw, 0644); err != nil {
		t.Fatal(err)
	}
	return globalCfg, policyPath
}

func TestGreenCarryOnTreeEqualityAndPrunedOldCommit(t *testing.T) {
	globalCfg, policyPath := writeIdentityFixtures(t)
	root, storePath, gateDir, c0, c1, c2 := setupGreenCarryRepo(t, globalCfg, policyPath)
	ctx := context.Background()

	c2Tree := runGitTest(t, root, "rev-parse", c2+"^{tree}")
	provedAt := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	if err := fixer.PublishHeavyJSON(gateDir, "green-"+c2+".json", heavy.GreenProof{
		Commit:   c2,
		TreeSHA:  c2Tree,
		ProvedAt: provedAt,
		Passed:   []string{"go-test-tillr", "tillr-docs"},
	}); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, root, "update-ref", heavy.GreenRef, c2)

	// Rewrite c1..c2 onto c0 with identical tip tree (c2New^{tree} == c2^{tree}) and prune c1, c2.
	cmd := exec.Command("git", "-C", root,
		"-c", "user.name=Allowed Owner", "-c", "user.email=owner@example.com",
		"commit-tree", c2Tree, "-p", c0, "-m", "c2New: clean")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("commit-tree: %v\n%s", err, out)
	}
	c2New := strings.TrimSpace(string(out))
	runGitTest(t, root, "update-ref", "refs/heads/main", c2New)
	runGitTest(t, root, "checkout", "--force", "main")
	// Prune c1 and c2 from .git/objects/ so G_old is gone and TreeSHA must come from green-<G_old>.json.
	runGitTest(t, root, "reflog", "expire", "--expire=now", "--all")
	runGitTest(t, root, "gc", "--prune=now")

	mapPath := filepath.Join(t.TempDir(), "commit-map")
	if err := os.WriteFile(mapPath, []byte(c0+" "+c0+"\n"+c1+" "+strings.Repeat("0", 40)+"\n"+c2+" "+c2New+"\n"), 0644); err != nil {
		t.Fatal(err)
	}

	res, err := RewriteHistory(ctx, Request{
		Root:          root,
		Store:         storePath,
		CommitMapPath: mapPath,
		Now:           provedAt.Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("RewriteHistory: %v", err)
	}
	if res.GreenFrom != c2 || res.GreenTo != c2New {
		t.Fatalf("GreenFrom=%s GreenTo=%s, want %s -> %s", res.GreenFrom, res.GreenTo, c2, c2New)
	}
	if got := runGitTest(t, root, "rev-parse", heavy.GreenRef); got != c2New {
		t.Fatalf("refs/tillr/green = %s, want %s", got, c2New)
	}
	newProof, err := fixer.ReadGreenProofFile(gateDir, c2New)
	if err != nil || newProof.Commit != c2New || newProof.TreeSHA != c2Tree || newProof.CarriedFrom != c2 {
		t.Fatalf("green-%s.json = %+v, err=%v", c2New, newProof, err)
	}
	if len(res.OrphanedDocCitations) == 0 || res.OrphanedDocCitations[0].Path != "README.md" {
		t.Fatalf("OrphanedDocCitations = %+v, want README.md citation", res.OrphanedDocCitations)
	}
}

func TestGreenCarryRefusedOnTreeMismatchRewindAndClear(t *testing.T) {
	globalCfg, policyPath := writeIdentityFixtures(t)
	root, storePath, gateDir, c0, c1, c2 := setupGreenCarryRepo(t, globalCfg, policyPath)
	ctx := context.Background()

	// Scenario 1: refs/tillr/green lagged at c1 (whose tree still had secret.txt), while c0 has a valid proof.
	c0Tree := runGitTest(t, root, "rev-parse", c0+"^{tree}")
	c1Tree := runGitTest(t, root, "rev-parse", c1+"^{tree}")
	c2Tree := runGitTest(t, root, "rev-parse", c2+"^{tree}")
	provedAt := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	if err := fixer.PublishHeavyJSON(gateDir, "green-"+c0+".json", heavy.GreenProof{
		Commit: c0, TreeSHA: c0Tree, ProvedAt: provedAt, Passed: []string{"go-test-tillr"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := fixer.PublishHeavyJSON(gateDir, "green-"+c1+".json", heavy.GreenProof{
		Commit: c1, TreeSHA: c1Tree, ProvedAt: provedAt, Passed: []string{"go-test-tillr"},
	}); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, root, "update-ref", heavy.GreenRef, c1)

	// Rewrite c1 -> c1New with c2Tree (so old_tree c1Tree != c1New^{tree}).
	cmd := exec.Command("git", "-C", root,
		"-c", "user.name=Allowed Owner", "-c", "user.email=owner@example.com",
		"commit-tree", c2Tree, "-p", c0, "-m", "c1New: scrubbed")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("commit-tree: %v\n%s", err, out)
	}
	c1New := strings.TrimSpace(string(out))
	runGitTest(t, root, "update-ref", "refs/heads/main", c1New)
	runGitTest(t, root, "checkout", "--force", "main")

	mapPath := filepath.Join(t.TempDir(), "commit-map")
	if err := os.WriteFile(mapPath, []byte(c0+" "+c0+"\n"+c1+" "+c1New+"\n"+c2+" "+c1New+"\n"), 0644); err != nil {
		t.Fatal(err)
	}

	res, err := RewriteHistory(ctx, Request{
		Root:          root,
		Store:         storePath,
		CommitMapPath: mapPath,
		Now:           provedAt.Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("RewriteHistory: %v", err)
	}
	// Should rewind to unrewritten proved ancestor c0, not carry to c1New.
	if res.GreenFrom != c1 || res.GreenTo != c0 {
		t.Fatalf("GreenFrom=%s GreenTo=%s, want %s -> %s", res.GreenFrom, res.GreenTo, c1, c0)
	}
	if p, err := fixer.ReadGreenProofFile(gateDir, c1New); err != nil || p.Commit != "" {
		t.Fatalf("green-%s.json must not exist on tree mismatch, got %+v", c1New, p)
	}

	// Scenario 2: root rewrite with tree mismatch clears refs/tillr/green.
	rootCmd := exec.Command("git", "-C", root,
		"-c", "user.name=Allowed Owner", "-c", "user.email=owner@example.com",
		"commit-tree", c0Tree, "-m", "rootNew")
	rootOut, err := rootCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("commit-tree root: %v\n%s", err, rootOut)
	}
	rootNew := strings.TrimSpace(string(rootOut))
	runGitTest(t, root, "update-ref", "refs/heads/main", rootNew)
	runGitTest(t, root, "checkout", "--force", "main")
	// Set green back to c1New (whose tree is c2Tree != c0Tree) and rewrite root.
	runGitTest(t, root, "update-ref", heavy.GreenRef, c1New)
	if err := fixer.PublishHeavyJSON(gateDir, "green-"+c1New+".json", heavy.GreenProof{
		Commit: c1New, TreeSHA: c2Tree, ProvedAt: provedAt, Passed: []string{"go-test-tillr"},
	}); err != nil {
		t.Fatal(err)
	}
	mapPath2 := filepath.Join(t.TempDir(), "commit-map-2")
	if err := os.WriteFile(mapPath2, []byte(c0+" "+rootNew+"\n"+c1New+" "+rootNew+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	res2, err := RewriteHistory(ctx, Request{
		Root:          root,
		Store:         storePath,
		CommitMapPath: mapPath2,
		OldTip:        c1New,
		Now:           provedAt.Add(2 * time.Hour),
	})
	if err != nil {
		t.Fatalf("RewriteHistory root: %v", err)
	}
	if res2.GreenFrom != c1New || res2.GreenTo != "" {
		t.Fatalf("root rewrite GreenFrom=%s GreenTo=%s, want %s -> ''", res2.GreenFrom, res2.GreenTo, c1New)
	}
	if got, _ := (Repo{Dir: root}).RevParse(ctx, heavy.GreenRef); got != "" {
		t.Fatalf("refs/tillr/green = %s, want deleted on root rewrite", got)
	}
}

func TestGreenCarryRefusedOnCommitIdentityFailure(t *testing.T) {
	globalCfg, policyPath := writeIdentityFixtures(t)
	root, storePath, gateDir, c0, c1, c2 := setupGreenCarryRepo(t, globalCfg, policyPath)
	ctx := context.Background()

	c0Tree := runGitTest(t, root, "rev-parse", c0+"^{tree}")
	c2Tree := runGitTest(t, root, "rev-parse", c2+"^{tree}")
	provedAt := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	if err := fixer.PublishHeavyJSON(gateDir, "green-"+c0+".json", heavy.GreenProof{
		Commit: c0, TreeSHA: c0Tree, ProvedAt: provedAt, Passed: []string{"go-test-tillr"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := fixer.PublishHeavyJSON(gateDir, "green-"+c2+".json", heavy.GreenProof{
		Commit: c2, TreeSHA: c2Tree, ProvedAt: provedAt, Passed: []string{"go-test-tillr"},
	}); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, root, "update-ref", heavy.GreenRef, c2)

	// Rewrite c2 with identical tree, but with a disallowed author/committer identity.
	cmd := exec.Command("git", "-C", root,
		"-c", "user.name=Rogue", "-c", "user.email=rogue@example.invalid",
		"commit-tree", c2Tree, "-p", c0, "-m", "c2New: rogue identity")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("commit-tree: %v\n%s", err, out)
	}
	c2New := strings.TrimSpace(string(out))
	runGitTest(t, root, "update-ref", "refs/heads/main", c2New)
	runGitTest(t, root, "checkout", "--force", "main")

	mapPath := filepath.Join(t.TempDir(), "commit-map")
	if err := os.WriteFile(mapPath, []byte(c0+" "+c0+"\n"+c1+" "+strings.Repeat("0", 40)+"\n"+c2+" "+c2New+"\n"), 0644); err != nil {
		t.Fatal(err)
	}

	res, err := RewriteHistory(ctx, Request{
		Root:          root,
		Store:         storePath,
		CommitMapPath: mapPath,
		Now:           provedAt.Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("RewriteHistory: %v", err)
	}
	if res.GreenFrom != c2 || res.GreenTo != c0 {
		t.Fatalf("GreenFrom=%s GreenTo=%s, want %s -> %s", res.GreenFrom, res.GreenTo, c2, c0)
	}
	if p, err := fixer.ReadGreenProofFile(gateDir, c2New); err != nil || p.Commit != "" {
		t.Fatalf("green-%s.json must not exist when commit-identity fails, got %+v", c2New, p)
	}
}
