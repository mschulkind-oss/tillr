package drain

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr/store"
)

// overlappingTrunkFixture is a candidate whose files trunk then changes without a
// conflict, so Verify pre-rebases it.
func overlappingTrunkFixture(t *testing.T) (refusalLoopFixture, *Loop, *gateBaseRecordingSteps, Candidate, *strings.Builder) {
	t.Helper()
	f, l, steps, c, _, report := ordinaryCandidateFixture(t)
	const text = "a\nb\nc\nd\ne\nf\ng\nh\ni\n"
	writeForkFile(t, filepath.Join(f.root, "shared.txt"), text)
	runGit(t, f.root, "add", "shared.txt")
	runGit(t, f.root, "commit", "-qm", "chore: shared file")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, c.Worktree, "reset", "-q", "--hard", base)
	for _, name := range []string{BaseSHAFile, ItemBaseSHAFile} {
		if err := os.WriteFile(filepath.Join(l.laneDirPath("lane-1"), name), []byte(base+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeForkFile(t, filepath.Join(c.Worktree, "shared.txt"), "a\nb\nc\nd\ne\nf\ng\nh\ncandidate\n")
	runGit(t, c.Worktree, "commit", "-qam", "candidate edits shared")
	c.BaseSHA = base
	c.HeadSHA = runGit(t, c.Worktree, "rev-parse", "HEAD")
	writeForkFile(t, filepath.Join(f.root, "shared.txt"), "trunk\nb\nc\nd\ne\nf\ng\nh\ni\n")
	runGit(t, f.root, "commit", "-qam", "chore: trunk edits shared")
	return f, l, steps, c, report
}

func laneEventPayloads(t *testing.T, f refusalLoopFixture, kind string) []string {
	t.Helper()
	var out []string
	fixtureRead(t, f, func(r *store.Reader) error {
		events, err := r.Events(0)
		if err != nil {
			return err
		}
		for _, e := range events {
			if e.Kind == kind {
				out = append(out, string(e.Payload))
			}
		}
		return nil
	})
	return out
}

// Unstaged changes a run left in the lane would refuse the rebase; the rebase runs on the
// pinned candidate and the dirty paths and the run are recorded.
func TestPreRebaseRestoresADirtyLaneAndRecordsThePaths(t *testing.T) {
	f, l, steps, c, report := overlappingTrunkFixture(t)
	writeForkFile(t, filepath.Join(c.Worktree, "shared.txt"), "a\nb\nc\nd\ne\nf\ng\nh\nstray edit\n")

	var result LoopResult
	if _, landed, err := l.Verify(context.Background(), c, &result, nil); err != nil || !landed {
		t.Fatalf("Verify = %v, %v\n%s", landed, err, report.String())
	}
	if len(steps.gated) != 1 || steps.gated[0].BaseSHA == c.BaseSHA {
		t.Fatalf("candidate was not pre-rebased: %+v\n%s", steps.gated, report.String())
	}
	events := laneEventPayloads(t, f, boundary.LaneRestoredKind)
	if len(events) != 1 {
		t.Fatalf("lane restore events = %v\n%s", events, report.String())
	}
	for _, want := range []string{"shared.txt", c.RunID, c.HeadSHA} {
		if !strings.Contains(events[0], want) {
			t.Fatalf("record %s lacks %q", events[0], want)
		}
	}
}

func holdIndexLock(t *testing.T, lane string) string {
	t.Helper()
	lock := runGit(t, lane, "rev-parse", "--path-format=absolute", "--git-path", "index.lock")
	if err := os.WriteFile(lock, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	return lock
}

// A lock no live process holds is removed and the step runs again.
func TestPreRebaseRemovesAnIndexLockNoProcessHolds(t *testing.T) {
	f, l, steps, c, report := overlappingTrunkFixture(t)
	lock := holdIndexLock(t, c.Worktree)

	var result LoopResult
	if _, landed, err := l.Verify(context.Background(), c, &result, nil); err != nil || !landed {
		t.Fatalf("Verify = %v, %v\n%s", landed, err, report.String())
	}
	if _, err := os.Lstat(lock); !os.IsNotExist(err) {
		t.Fatalf("stale lock remains: %v", err)
	}
	if len(steps.gated) != 1 || steps.gated[0].BaseSHA == c.BaseSHA {
		t.Fatalf("candidate was not pre-rebased: %+v", steps.gated)
	}
	if got := laneEventPayloads(t, f, boundary.StaleIndexLockKind); len(got) != 1 {
		t.Fatalf("stale lock records = %v", got)
	}
}

// A lock a live process holds is waited out, and the step then completes.
func TestPreRebaseWaitsOutAnIndexLockALiveProcessHolds(t *testing.T) {
	_, l, steps, c, report := overlappingTrunkFixture(t)
	lock := holdIndexLock(t, c.Worktree)
	holder := exec.Command("sleep", "60")
	holder.Dir = c.Worktree
	if err := holder.Start(); err != nil {
		t.Fatal(err)
	}
	released := make(chan struct{})
	go func() {
		defer close(released)
		time.Sleep(300 * time.Millisecond)
		_ = holder.Process.Kill()
		_ = holder.Wait()
		_ = os.Remove(lock)
	}()
	t.Cleanup(func() { <-released })
	oldWait, oldPoll := boundary.IndexLockWait, boundary.IndexLockPollInterval
	boundary.IndexLockWait, boundary.IndexLockPollInterval = 30*time.Second, 20*time.Millisecond
	t.Cleanup(func() { boundary.IndexLockWait, boundary.IndexLockPollInterval = oldWait, oldPoll })

	var result LoopResult
	if _, landed, err := l.Verify(context.Background(), c, &result, nil); err != nil || !landed {
		t.Fatalf("Verify = %v, %v\n%s", landed, err, report.String())
	}
	if len(steps.gated) != 1 || steps.gated[0].BaseSHA == c.BaseSHA {
		t.Fatalf("candidate was not pre-rebased: %+v", steps.gated)
	}
}
