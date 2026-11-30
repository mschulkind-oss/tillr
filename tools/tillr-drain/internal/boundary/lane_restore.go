package boundary

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// LaneRestoredKind records one lane worktree the loop made match its pinned candidate
// commit because it held changes the candidate did not.
const LaneRestoredKind = "drain.lane-dirty-restored"

func init() {
	if err := event.Register(LaneRestoredKind, drainmodel.Utility); err != nil {
		panic(err)
	}
}

// LaneRestored is the record: the paths found dirty and the run whose candidate the lane
// was restored to. The run is the last one that wrote in the lane, so it is the one that
// left them.
type LaneRestored struct {
	LaneID string   `json:"lane_id"`
	RunID  string   `json:"run_id,omitempty"`
	Commit string   `json:"commit"`
	Paths  []string `json:"paths"`
}

// IndexLockWait bounds how long a git step waits for a live process to release a lane's
// index.lock, and how often it looks. They are variables so a test can shorten them.
var (
	IndexLockWait         = 2 * time.Minute
	IndexLockPollInterval = 500 * time.Millisecond
)

// IsIndexLockError reports whether err is git refusing because index.lock exists.
func IsIndexLockError(err error) bool {
	return err != nil && strings.Contains(err.Error(), "index.lock")
}

// WithIndexLock runs op and, while it fails on an index.lock, waits out a lock a live
// process holds and removes one no process holds, then runs op again. A lock that stays
// held past IndexLockWait is an external error, never a verdict on the work.
func WithIndexLock(
	ctx context.Context,
	env drainmodel.Env,
	target, lane, runID string,
	git func(ctx context.Context, dir string, args ...string) (string, error),
	op func() error,
) error {
	deadline := time.Now().Add(IndexLockWait)
	for {
		err := op()
		if !IsIndexLockError(err) {
			return err
		}
		cleared := ClearStaleIndexLock(ctx, env, target, lane, runID, git)
		if cleared == nil {
			// Removed, or already gone: the step is tried again.
			if retry := op(); !IsIndexLockError(retry) {
				return retry
			}
			cleared = err
		}
		if !time.Now().Before(deadline) {
			return drainmodel.Externalf("lane %s's index.lock is still held after %s: %v", lane, IndexLockWait, err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(IndexLockPollInterval):
		}
	}
}

// RestoreLaneToCommit makes the lane worktree match sha. Changes the candidate does not
// hold are recorded, with the paths and the run, before the reset discards them.
func RestoreLaneToCommit(
	ctx context.Context,
	env drainmodel.Env,
	target, lane, runID, sha string,
	git func(ctx context.Context, dir string, args ...string) (string, error),
) error {
	if sha == "" {
		return nil
	}
	if git == nil {
		git = BoundaryGit
	}
	var status string
	if err := WithIndexLock(ctx, env, target, lane, runID, git, func() error {
		out, err := git(ctx, target, "--no-optional-locks", "status", "--porcelain", "-z", "--untracked-files=all")
		status = out
		return err
	}); err != nil {
		return err
	}
	var paths []string
	for _, entry := range strings.Split(status, "\x00") {
		if len(entry) > 3 {
			paths = append(paths, entry[3:])
		}
	}
	if len(paths) > 0 {
		body, err := json.Marshal(LaneRestored{LaneID: lane, RunID: runID, Commit: sha, Paths: paths})
		if err != nil {
			return err
		}
		s, err := store.Open(ctx, env.StorePath, true)
		if err != nil {
			return err
		}
		now := time.Now
		if env.Now != nil {
			now = env.Now
		}
		id := lane
		err = s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{Kind: LaneRestoredKind, ObjectType: "lane", ObjectID: &id, Payload: body, At: now().UTC()})
			return err
		})
		s.Close()
		if err != nil {
			return err
		}
		if env.Reportf != nil {
			env.Reportf("loop: lane %s held changes its candidate %s does not (run %s): %s; restoring the lane before the pre-gate rebase\n",
				lane, sha, runID, strings.Join(paths, ", "))
		}
	}
	return WithIndexLock(ctx, env, target, lane, runID, git, func() error {
		_, err := git(ctx, target, "reset", "-q", "--hard", sha)
		return err
	})
}
