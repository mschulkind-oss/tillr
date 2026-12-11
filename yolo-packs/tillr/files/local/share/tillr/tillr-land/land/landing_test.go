package land_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-land/land"
	"github.com/mschulkind-oss/tillr/store"
)

func TestLandFailsFastOnStaleIndexLockAndReleasesLandLock(t *testing.T) {
	dir := t.TempDir()
	git(t, dir, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "add", "a.txt")
	git(t, dir, "commit", "-qm", "base")
	baseSHA := strings.TrimSpace(git(t, dir, "rev-parse", "HEAD"))

	git(t, dir, "checkout", "-q", "-b", "cand")
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("candidate\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "add", "a.txt")
	git(t, dir, "commit", "-qm", "candidate")
	headSHA := strings.TrimSpace(git(t, dir, "rev-parse", "HEAD"))
	headTree := strings.TrimSpace(git(t, dir, "rev-parse", "HEAD^{tree}"))
	git(t, dir, "checkout", "-q", "main")

	// Simulate a stale .git/index.lock left behind on the trunk checkout.
	if err := os.WriteFile(filepath.Join(dir, ".git", "index.lock"), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatalf("opening store: %v", err)
	}
	defer s.Close()

	opened, err := land.OpenTrunk(dir)
	if err != nil {
		t.Fatalf("OpenTrunk: %v", err)
	}

	_, err = land.Land(ctx, s, opened, land.LandingRequest{
		ItemID:  "item-index-lock",
		RunID:   "run-index-lock",
		BaseRef: "refs/heads/main",
		BaseSHA: baseSHA,
		HeadSHA: headSHA,
		At:      time.Now().UTC(),
		Verdict: land.Verdict{
			VerdictID: "verdict-index-lock",
			BaseSHA:   baseSHA,
			TreeSHA:   headTree,
			Result:    land.VerdictPass,
		},
	})
	if err == nil {
		t.Fatalf("Land succeeded despite stale .git/index.lock; want bounded ErrIndexBusy failure")
	}
	if !errors.Is(err, land.ErrIndexBusy) {
		t.Fatalf("Land error = %v, want errors.Is(err, ErrIndexBusy)", err)
	}
	if !strings.Contains(err.Error(), ".git/index.lock") {
		t.Fatalf("Land error = %q, want diagnostic naming .git/index.lock", err.Error())
	}

	// Confirm .git/land.lock was released cleanly and can be re-acquired immediately.
	lock, err := land.OpenLock(filepath.Join(dir, ".git", "land.lock"))
	if err != nil {
		t.Fatalf("OpenLock: %v", err)
	}
	acquired, err := lock.TryAcquire()
	if err != nil {
		t.Fatalf("TryAcquire after Land failed: %v", err)
	}
	if !acquired {
		t.Fatalf(".git/land.lock remained held after Land failed")
	}
	lock.Release()
}
