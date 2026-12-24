package drain

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/scratchclean"
	"github.com/mschulkind-oss/tillr/procgroup"
)

func TestEndedWorktreeRemovalDoesNotWaitForRecursiveDelete(t *testing.T) {
	f, l := passFixture(t, "item-a")
	wt := filepath.Join(f.laneRoot, "item-a", WorktreeDir)
	if err := os.MkdirAll(filepath.Dir(wt), 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, f.root, "worktree", "add", "--detach", wt, "main")
	if err := os.WriteFile(filepath.Join(wt, "large-untracked"), []byte("x"), 0o444); err != nil {
		t.Fatal(err)
	}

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
	l.endedLanes.reaper = r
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
		done <- l.deleteEndedItemWorktree(context.Background(), endedLaneCandidate{lane: "item-a", itemID: "item-a"})
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("deleteEndedItemWorktree: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("worktree removal waited for recursive deletion")
	}
	if _, err := os.Lstat(wt); !os.IsNotExist(err) {
		t.Fatalf("worktree remains visible after detachment: %v", err)
	}
	if strings.Contains(runGit(t, f.root, "worktree", "list", "--porcelain"), wt) {
		t.Fatal("git worktree registration remains after detachment")
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("background removal did not start")
	}
	close(unblock)
	for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		entries, _ := filepath.Glob(filepath.Join(f.laneRoot, scratchclean.RemovingDirName, scratchclean.RemovingPrefix+"*"))
		if len(entries) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("staged removal batch remains: %v", entries)
		}
	}
}

// A loop that dies while `git worktree add` is checking an item's worktree out leaves the
// registration locked "initializing". Git neither removes nor prunes a locked registration,
// so before this case the collector deleted the directory and left the registration, and
// every later staging of the item failed on "cannot force update the branch ... used by
// worktree at ...".
//
// The case holds the add mid-checkout with a smudge filter that sleeps, so the kill lands
// where the loop's did. It pins, in order: a registration a live add holds is left alone by
// the collector and by staging; once the add is killed, the collector deletes the directory
// and its registration together; and a new loop stages and runs the item with no operator
// action.
func TestAKilledWorktreeAddDoesNotStopTheItemStaging(t *testing.T) {
	f, l := passFixture(t, "item-a")
	l.cfg.ItemWorktrees = true
	l.cfg.Lanes = []string{"lane-1", "lane-2"}
	stager := &LaneStager{
		Root:     f.root,
		LaneRoot: f.laneRoot,
		Store:    f.storePath,
		Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"),
		Now:      l.cfg.Now,
	}
	l.cfg.Stage = stager
	ctx := context.Background()

	// The first smudge of hang.txt records that the checkout started and sleeps; every later
	// one passes the content through, so the new loop's own checkout is not held.
	hooks := scratchUnderDurable(t)
	started := filepath.Join(hooks, "started")
	filter := filepath.Join(hooks, "smudge.sh")
	writeItemTestFile(t, filter, "#!/bin/sh\nif [ -e '"+started+"' ]; then exec cat; fi\n: > '"+started+"'\nexec sleep 600\n")
	if err := os.Chmod(filter, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, f.root, "config", "filter.hang.smudge", filter)
	writeItemTestFile(t, filepath.Join(f.root, ".gitattributes"), "hang.txt filter=hang\n")
	writeItemTestFile(t, filepath.Join(f.root, "hang.txt"), "held mid-checkout\n")
	runGit(t, f.root, "add", ".gitattributes", "hang.txt")
	runGit(t, f.root, "commit", "-qm", "a file whose checkout can be held")
	base := runGit(t, f.root, "rev-parse", "main")
	if err := l.stageLandingLanes(ctx); err != nil {
		t.Fatalf("stageLandingLanes: %v", err)
	}

	// The add the old loop was running when it died: the stager's own command line.
	wt := filepath.Join(f.laneRoot, "item-a", WorktreeDir)
	if err := os.MkdirAll(filepath.Dir(wt), 0o755); err != nil {
		t.Fatal(err)
	}
	add := exec.Command("git", "-C", f.root, "worktree", "add", "--force", "-B", LaneBranch(f.laneRoot, "item-a"), wt, base)
	add.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := add.Start(); err != nil {
		t.Fatal(err)
	}
	killed := false
	kill := func() {
		if !killed {
			killed = true
			_ = procgroup.Kill(add.Process.Pid)
			_ = add.Wait()
		}
	}
	defer kill()
	for deadline := time.Now().Add(hangGuard); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if add.Process != nil && procExited(add.Process.Pid) {
			killed = true
			waitErr := add.Wait()
			t.Fatalf("the held checkout exited (%v) before starting", waitErr)
		}
		if time.Now().After(deadline) {
			t.Fatal("the held checkout never started")
		}
	}
	lockedListing := func() string {
		t.Helper()
		listed := runGit(t, f.root, "worktree", "list", "--porcelain")
		for _, block := range strings.Split(listed, "\n\n") {
			path, _, _ := strings.Cut(strings.TrimPrefix(block, "worktree "), "\n")
			if samePath(path, wt) {
				return block
			}
		}
		return ""
	}
	if block := lockedListing(); !strings.Contains(block, "locked initializing") {
		t.Fatalf("the held add did not leave a locked initializing registration: %q", block)
	}

	// Held by a live process: the collector and staging both leave it alone.
	err := l.deleteEndedItemWorktree(ctx, endedLaneCandidate{lane: "item-a", itemID: "item-a"})
	if err == nil || !strings.Contains(err.Error(), "live process") {
		t.Fatalf("collecting a worktree a live add holds = %v, want a refusal naming the live process", err)
	}
	if _, err := os.Stat(wt); err != nil {
		t.Fatalf("the collector deleted a worktree a live add holds: %v", err)
	}
	if block := lockedListing(); !strings.Contains(block, "locked initializing") {
		t.Fatalf("the collector touched a registration a live add holds: %q", block)
	}
	err = stager.Stage(ctx, StageSpec{LaneID: "item-a", ItemID: "item-a", RunID: "run-item-a-held", Backend: "fixture", WorkingDir: WorktreeDir, BaseSHA: base})
	// The half-checked-out tree reads as uncommitted work and is refused before the
	// registration is reached; either refusal leaves the add alone.
	if err == nil {
		t.Fatal("staging over a worktree a live add holds succeeded, want a refusal")
	}
	if block := lockedListing(); !strings.Contains(block, "locked initializing") {
		t.Fatalf("staging touched a registration a live add holds: %q", block)
	}

	// The loop dies: the add and its checkout are killed, and the lock stays behind.
	kill()
	if block := lockedListing(); !strings.Contains(block, "locked initializing") {
		t.Fatalf("the killed add did not leave its registration locked: %q", block)
	}

	// The collector deletes the directory and its registration together.
	if err := l.deleteEndedItemWorktree(ctx, endedLaneCandidate{lane: "item-a", itemID: "item-a"}); err != nil {
		t.Fatalf("collecting the killed add's worktree: %v", err)
	}
	if _, err := os.Stat(wt); !os.IsNotExist(err) {
		t.Fatalf("the collector left the worktree directory: %v", err)
	}
	if block := lockedListing(); block != "" {
		t.Fatalf("the collector deleted the directory and left its registration: %q", block)
	}

	// A new loop stages and runs the item with no operator action.
	steps := &orphanReplaceSteps{t: t, f: f}
	var report strings.Builder
	replacement, err := NewLoop(LoopConfig{
		Root:              f.root,
		Store:             f.storePath,
		LaneRoot:          f.laneRoot,
		Lanes:             []string{"lane-1", "lane-2"},
		ItemWorktrees:     true,
		Policy:            l.cfg.Policy,
		Steps:             steps,
		Stage:             stager,
		Now:               func() time.Time { return l.cfg.Now().Add(time.Minute) },
		Report:            &report,
		ExitWhenDrained:   true,
		StorePollInterval: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewLoop replacement: %v", err)
	}
	runCtx, cancel := context.WithTimeout(ctx, hangGuard)
	defer cancel()
	result, err := replacement.Run(runCtx)
	if err != nil {
		t.Fatalf("replacement.Run: %v (result=%+v)\n%s", err, result, report.String())
	}
	if result.Landed != 1 || len(steps.runs) != 1 || steps.runs[0].LaneID != "item-a" {
		t.Fatalf("replacement result = %+v runs = %+v, want item-a staged, run and landed once\n%s", result, steps.runs, report.String())
	}
}
