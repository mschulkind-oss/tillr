package drain

import (
	"context"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
)

type baseReplayKey struct {
	runID   string
	baseSHA string
}

type baseReplayFlightKey struct {
	baseSHA string
	checks  string
}

type baseReplayFlight struct {
	key    baseReplayFlightKey
	done   chan struct{}
	cancel context.CancelFunc
	refs   int
	out    ReplayOutcome
	err    error
}

type loopActiveReplays struct {
	keys      map[baseReplayKey]int
	worktrees map[string]int
}

var activeReplayState struct {
	mu    sync.Mutex
	loops map[*Loop]*loopActiveReplays
}

type replayRunMetaKey struct{}

type replayRunContext struct {
	sessionID         string
	onWorktreeCreated func(dir string)
	onWorktreeRemoved func(dir string)
}

func withReplayRunContext(ctx context.Context, rc replayRunContext) context.Context {
	return context.WithValue(ctx, replayRunMetaKey{}, rc)
}

func replayRunContextFrom(ctx context.Context) (replayRunContext, bool) {
	if ctx == nil {
		return replayRunContext{}, false
	}
	rc, ok := ctx.Value(replayRunMetaKey{}).(replayRunContext)
	return rc, ok
}

func trackActiveReplayKey(l *Loop, runID, baseSHA string, delta int) {
	if l == nil {
		return
	}
	activeReplayState.mu.Lock()
	defer activeReplayState.mu.Unlock()
	if activeReplayState.loops == nil {
		activeReplayState.loops = map[*Loop]*loopActiveReplays{}
	}
	entry := activeReplayState.loops[l]
	if entry == nil {
		if delta <= 0 {
			return
		}
		entry = &loopActiveReplays{
			keys:      map[baseReplayKey]int{},
			worktrees: map[string]int{},
		}
		activeReplayState.loops[l] = entry
	}
	k := baseReplayKey{runID: runID, baseSHA: baseSHA}
	entry.keys[k] += delta
	if entry.keys[k] <= 0 {
		delete(entry.keys, k)
	}
	if len(entry.keys) == 0 && len(entry.worktrees) == 0 {
		delete(activeReplayState.loops, l)
	}
}

func trackActiveReplayWorktree(l *Loop, dir string, delta int) {
	if l == nil || dir == "" {
		return
	}
	dir = filepath.Clean(dir)
	activeReplayState.mu.Lock()
	defer activeReplayState.mu.Unlock()
	if activeReplayState.loops == nil {
		activeReplayState.loops = map[*Loop]*loopActiveReplays{}
	}
	entry := activeReplayState.loops[l]
	if entry == nil {
		if delta <= 0 {
			return
		}
		entry = &loopActiveReplays{
			keys:      map[baseReplayKey]int{},
			worktrees: map[string]int{},
		}
		activeReplayState.loops[l] = entry
	}
	entry.worktrees[dir] += delta
	if entry.worktrees[dir] <= 0 {
		delete(entry.worktrees, dir)
	}
	if len(entry.keys) == 0 && len(entry.worktrees) == 0 {
		delete(activeReplayState.loops, l)
	}
}

func isActiveReplayKey(l *Loop, runID, baseSHA string) bool {
	if l == nil {
		return false
	}
	activeReplayState.mu.Lock()
	defer activeReplayState.mu.Unlock()
	entry := activeReplayState.loops[l]
	if entry == nil {
		return false
	}
	return entry.keys[baseReplayKey{runID: runID, baseSHA: baseSHA}] > 0
}

func isActiveReplayWorktree(l *Loop, dir string) bool {
	if l == nil || dir == "" {
		return false
	}
	dir = filepath.Clean(dir)
	activeReplayState.mu.Lock()
	defer activeReplayState.mu.Unlock()
	entry := activeReplayState.loops[l]
	if entry == nil {
		return false
	}
	return entry.worktrees[dir] > 0
}

func canonicalReplayChecks(checks []string) ([]string, string) {
	if len(checks) == 0 {
		return nil, ""
	}
	sorted := append([]string(nil), checks...)
	slices.Sort(sorted)
	sorted = slices.Compact(sorted)
	return sorted, strings.Join(sorted, "\x00")
}

func cloneReplayOutcome(out ReplayOutcome) ReplayOutcome {
	if len(out.Red) > 0 {
		out.Red = append([]string(nil), out.Red...)
	}
	if len(out.CheckLogs) > 0 {
		out.CheckLogs = maps.Clone(out.CheckLogs)
	}
	if len(out.forkConflicts) > 0 {
		out.forkConflicts = maps.Clone(out.forkConflicts)
	}
	return out
}

func (l *Loop) releaseBaseReplayFlight(flight *baseReplayFlight) {
	l.baseReplayMu.Lock()
	defer l.baseReplayMu.Unlock()
	flight.refs--
	if flight.refs <= 0 {
		if l.baseReplayFlights[flight.key] == flight {
			delete(l.baseReplayFlights, flight.key)
		}
		flight.cancel()
	}
}

// DefaultBaseReplayTimeout is the default wall-time bound for a single base-replay
// flight so a hung or unbounded-timeout replay cannot hold active_replays indefinitely.
const DefaultBaseReplayTimeout = 30 * time.Minute

func (l *Loop) baseReplayTimeout() time.Duration {
	if l != nil && l.cfg.BaseReplayTimeout > 0 {
		return l.cfg.BaseReplayTimeout
	}
	return DefaultBaseReplayTimeout
}

func (l *Loop) runReplay(ctx context.Context, replay ReplayStep, candidate Candidate, rev string, checks []string) (ReplayOutcome, error) {
	if _, ok := replay.(unknownReplay); ok {
		return replay.Replay(ctx, candidate, rev, checks)
	}
	if err := ctx.Err(); err != nil {
		return ReplayOutcome{Rev: rev, Known: false}, err
	}
	checkIDs, checksKey := canonicalReplayChecks(checks)
	key := baseReplayFlightKey{baseSHA: rev, checks: checksKey}
	sessionID := l.currentSessionID()

	l.baseReplayMu.Lock()
	flight := l.baseReplayFlights[key]
	if flight != nil {
		flight.refs++
		l.baseReplayMu.Unlock()
	} else {
		flightCtx, flightCancel := context.WithTimeout(context.WithoutCancel(ctx), l.baseReplayTimeout())
		flight = &baseReplayFlight{
			key:    key,
			done:   make(chan struct{}),
			cancel: flightCancel,
			refs:   1,
		}
		if l.baseReplayFlights == nil {
			l.baseReplayFlights = map[baseReplayFlightKey]*baseReplayFlight{}
		}
		l.baseReplayFlights[key] = flight
		l.activeBaseReplays++
		activeAtStart := l.activeBaseReplays
		started := l.cfg.Now().UTC()
		l.recordBaseReplayEvent(ctx, BaseReplayStartedKind, candidate, rev, BaseReplayStartedPayload{
			BaseSHA:       rev,
			ItemID:        candidate.ItemID,
			RunID:         candidate.RunID,
			Checks:        checkIDs,
			ActiveReplays: activeAtStart,
			SessionID:     sessionID,
		}, started)
		l.baseReplayMu.Unlock()

		go func() {
			defer flightCancel()
			trackActiveReplayKey(l, candidate.RunID, rev, 1)
			defer trackActiveReplayKey(l, candidate.RunID, rev, -1)

			replayCtx := withReplayRunContext(flightCtx, replayRunContext{
				sessionID: sessionID,
				onWorktreeCreated: func(dir string) {
					trackActiveReplayWorktree(l, dir, 1)
				},
				onWorktreeRemoved: func(dir string) {
					trackActiveReplayWorktree(l, dir, -1)
				},
			})
			var out ReplayOutcome
			var err error
			if permit, semErr := l.acquireReplaySlot(flightCtx, candidate); semErr != nil {
				out, err = ReplayOutcome{Rev: rev, Known: false}, semErr
			} else {
				out, err = replay.Replay(replayCtx, candidate, rev, checkIDs)
				permit.Release()
			}

			writeCtx := flightCtx
			if writeCtx.Err() != nil {
				var cancel context.CancelFunc
				writeCtx, cancel = context.WithTimeout(context.WithoutCancel(writeCtx), 5*time.Second)
				defer cancel()
			}
			l.baseReplayMu.Lock()
			if l.baseReplayFlights[key] == flight {
				delete(l.baseReplayFlights, key)
			}
			l.activeBaseReplays--
			if l.activeBaseReplays < 0 {
				l.activeBaseReplays = 0
			}
			activeAfterEnd := l.activeBaseReplays
			ended := l.cfg.Now().UTC()
			elapsedMS := ended.Sub(started).Milliseconds()
			if elapsedMS < 0 {
				elapsedMS = 0
			}
			l.recordBaseReplayEvent(writeCtx, BaseReplayEndedKind, candidate, rev, BaseReplayEndedPayload{
				BaseSHA:       rev,
				ItemID:        candidate.ItemID,
				RunID:         candidate.RunID,
				Checks:        checkIDs,
				Outcome:       baseReplayOutcome(flightCtx, rev, out, err),
				ElapsedMS:     elapsedMS,
				ActiveReplays: activeAfterEnd,
				SessionID:     sessionID,
			}, ended)
			flight.out = out
			flight.err = err
			close(flight.done)
			l.baseReplayMu.Unlock()
		}()
	}

	stopAfter := context.AfterFunc(ctx, func() {
		l.releaseBaseReplayFlight(flight)
	})
	select {
	case <-flight.done:
		stopAfter()
		return cloneReplayOutcome(flight.out), flight.err
	case <-ctx.Done():
		if stopAfter() {
			l.releaseBaseReplayFlight(flight)
		}
		return ReplayOutcome{Rev: rev, Known: false}, ctx.Err()
	}
}

func baseReplayOutcome(ctx context.Context, rev string, out ReplayOutcome, err error) string {
	return storelog.FormatBaseReplayOutcome(ctx, rev, out.Known, out.Rev, len(out.Red), err, errRestartPending)
}

func (l *Loop) recordBaseReplayEvent(ctx context.Context, kind string, candidate Candidate, rev string, payload any, at time.Time) {
	storelog.RecordBaseReplayEvent(ctx, l.cfg.Store, kind, candidate.RunID, rev, payload, at, l.reportf)
}

func (l *Loop) reconcileOrphanedBaseReplays(ctx context.Context) {
	sessionID := l.currentSessionID()
	repoRoot := l.cfg.Root
	laneRoot := l.cfg.LaneRoot
	var ps *ProcessSteps
	if steps, ok := l.cfg.Steps.(*ProcessSteps); ok {
		ps = steps
		if repoRoot == "" {
			repoRoot = ps.Root
		}
		if laneRoot == "" {
			laneRoot = ps.LaneRoot
		}
	}
	parents := make([]string, 0, 2)
	seen := map[string]bool{}
	addParent := func(p string) {
		if p == "" {
			return
		}
		clean := filepath.Clean(p)
		if seen[clean] {
			return
		}
		seen[clean] = true
		parents = append(parents, clean)
	}
	if ps != nil && (ps.Root != "" || ps.LaneRoot != "") {
		addParent(ps.ReplayWorktreeRoot())
		addParent(ps.detachedWorktreePool().ScratchRoot())
	} else if repoRoot != "" {
		addParent(EphemeralReplayRoot(repoRoot, l.getenv(EphemeralDirEnv)))
	}
	if laneRoot != "" {
		addParent(filepath.Join(laneRoot, ".replay"))
		addParent(filepath.Join(laneRoot, ".pool-detached"))
	}
	for _, parent := range parents {
		l.cleanupOrphanedReplayWorktrees(ctx, repoRoot, parent, sessionID, ps)
	}
	l.baseReplayMu.Lock()
	active := l.activeBaseReplays
	l.baseReplayMu.Unlock()
	storelog.ReconcileOrphanedBaseReplays(
		ctx,
		l.cfg.Store,
		sessionID,
		func(runID, baseSHA string) bool { return isActiveReplayKey(l, runID, baseSHA) },
		active,
		l.cfg.Now().UTC(),
		l.reportf,
	)
}

func (l *Loop) cleanupOrphanedReplayWorktrees(ctx context.Context, repoRoot, replayParent, sessionID string, ps *ProcessSteps) {
	entries, err := os.ReadDir(replayParent)
	if err != nil {
		return
	}
	handledDirs := map[string]bool{}
	removedAny := false
	selfPID := os.Getpid()
	selfPGID := syscall.Getpgrp()

	killHolders := func(wt string) {
		holders, err := holdersOfWorktree(wt)
		if err != nil {
			return
		}
		for _, pid := range holders {
			if pid <= 0 || pid == selfPID {
				continue
			}
			if pgid, err := syscall.Getpgid(pid); err == nil && pgid > 0 && pgid != selfPID && pgid != selfPGID {
				endProcessGroup(pgid)
			} else {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	}

	removeWorktree := func(wt string) {
		if wt == "" {
			return
		}
		if repoRoot != "" {
			_ = withWorktreeRegistryLock(context.Background(), repoRoot, func() error {
				_ = exec.Command("git", "-C", repoRoot, "worktree", "unlock", wt).Run()
				_ = exec.Command("git", "-C", repoRoot, "worktree", "remove", "--force", wt).Run()
				return os.RemoveAll(wt)
			})
		} else {
			_ = os.RemoveAll(wt)
		}
	}

	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if strings.HasPrefix(entry.Name(), ".replay-meta-") {
			_ = os.Remove(filepath.Join(replayParent, entry.Name()))
			continue
		}
		if !strings.HasSuffix(entry.Name(), ".meta.json") {
			continue
		}
		metaPath := filepath.Join(replayParent, entry.Name())
		meta, err := storelog.ReadReplayMeta(metaPath)
		if err != nil {
			continue
		}
		wt := meta.Worktree
		if wt == "" {
			wt = filepath.Join(replayParent, strings.TrimSuffix(entry.Name(), ".meta.json"))
		}
		wt = filepath.Clean(wt)
		handledDirs[wt] = true
		if (sessionID != "" && meta.SessionID == sessionID) || isActiveReplayWorktree(l, wt) || ps.ownsReplayWorktree(wt) {
			continue
		}
		if meta.PGID > 0 && meta.PGID != selfPID && meta.PGID != selfPGID {
			endProcessGroup(meta.PGID)
		}
		killHolders(wt)
		removeWorktree(wt)
		_ = os.Remove(metaPath)
		removedAny = true
	}

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		wt := filepath.Clean(filepath.Join(replayParent, entry.Name()))
		if handledDirs[wt] || isActiveReplayWorktree(l, wt) || ps.ownsReplayWorktree(wt) {
			continue
		}
		killHolders(wt)
		removeWorktree(wt)
		removedAny = true
	}

	if removedAny && repoRoot != "" {
		_ = exec.Command("git", "-C", repoRoot, "worktree", "prune").Run()
	}
}
