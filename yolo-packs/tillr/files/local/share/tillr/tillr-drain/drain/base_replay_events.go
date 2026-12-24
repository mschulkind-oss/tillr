package drain

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/basereplaymemo"
	"github.com/mschulkind-oss/tillr-drain/internal/detachedpool"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr/checkresult"
)

type baseReplayKey struct {
	runID   string
	baseSHA string
}

type baseReplayFlightKey struct {
	baseSHA        string
	checks         string
	registryDigest string
	targetScope    string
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

// runReplay answers which of checks are red on rev. Each check is replayed and singleflighted
// on its own key (see runCheckReplay), so overlapping subsets such as [A] and [A, B] share
// A's replay instead of running it twice.
func (l *Loop) runReplay(ctx context.Context, replay ReplayStep, candidate Candidate, rev string, checks []string) (ReplayOutcome, error) {
	if _, ok := replay.(unknownReplay); ok {
		return replay.Replay(ctx, candidate, rev, checks)
	}
	if err := ctx.Err(); err != nil {
		return ReplayOutcome{Rev: rev, Known: false}, err
	}
	checkIDs, checksKey := canonicalReplayChecks(checks)
	if len(checkIDs) == 0 {
		return l.runReplayFlight(ctx, replay, candidate, rev, nil, baseReplayFlightKey{baseSHA: rev, checks: checksKey})
	}
	if len(checkIDs) == 1 {
		return l.runCheckReplay(ctx, replay, candidate, rev, checkIDs[0])
	}
	merged := ReplayOutcome{Rev: rev, Known: true}
	for _, check := range checkIDs {
		out, err := l.runCheckReplay(ctx, replay, candidate, rev, check)
		if err != nil {
			return ReplayOutcome{Rev: rev, Known: false}, err
		}
		if !out.Known {
			return ReplayOutcome{Rev: rev, Known: false, Detail: out.Detail}, nil
		}
		for _, id := range out.Red {
			if id == check {
				merged.Red = append(merged.Red, id)
			}
		}
		for id, logPath := range out.CheckLogs {
			if merged.CheckLogs == nil {
				merged.CheckLogs = map[string]string{}
			}
			merged.CheckLogs[id] = logPath
		}
	}
	return merged, nil
}

// memoLeasePoll is how often a replay waiting on another process's lease rechecks the memo.
const memoLeasePoll = 100 * time.Millisecond

// runCheckReplay answers one check on rev. A definite memoized verdict for
// (base_sha, check_id, registry_digest, target_scope="") answers after reconciliation
// (OQ-ER3). Otherwise the check takes the cross-process base_replay_inflight lease, runs in
// its own in-process flight, and a definite Known outcome is persisted. Targeted Go subset
// replays and any check whose registry digest cannot be resolved bypass the memo.
func (l *Loop) runCheckReplay(ctx context.Context, replay ReplayStep, candidate Candidate, rev, check string) (ReplayOutcome, error) {
	memoOK := l.cfg.Store != "" && !candidate.BypassReplayMemo && (candidate.WholeCheckReplay || !isReplayGoCheck(check))
	digest := ""
	if memoOK {
		digest = basereplaymemo.RegistryDigest(ctx, l.cfg.Root, rev)
		memoOK = digest != ""
	}
	key := baseReplayFlightKey{baseSHA: rev, checks: check, registryDigest: digest}
	if !memoOK {
		return l.runReplayFlight(ctx, replay, candidate, rev, []string{check}, key)
	}
	mk := basereplaymemo.Key{BaseSHA: rev, CheckID: check, Digest: digest}
	leased := false
	for {
		if out, ok := l.memoizedCheckOutcome(ctx, rev, check, mk, candidate); ok {
			return out, nil
		}
		acquired, err := basereplaymemo.Acquire(ctx, l.cfg.Store, mk, os.Getpid(), l.currentSessionID(), candidate.RunID, l.cfg.Now().UTC(), 0)
		if err != nil {
			// No lease means no cross-process claim: run the check, but persist nothing.
			memoOK = false
			break
		}
		if acquired {
			leased = true
			break
		}
		select {
		case <-ctx.Done():
			return ReplayOutcome{Rev: rev, Known: false}, ctx.Err()
		case <-time.After(memoLeasePoll):
		}
	}
	if leased {
		defer func() {
			_ = basereplaymemo.Release(context.WithoutCancel(ctx), l.cfg.Store, mk, os.Getpid())
		}()
	}
	out, err := l.runReplayFlight(ctx, replay, candidate, rev, []string{check}, key)
	if err == nil && out.Known && memoOK {
		verdict, logPath := "green", ""
		if slices.Contains(out.Red, check) {
			verdict, logPath = "red", out.CheckLogs[check]
		}
		_ = basereplaymemo.Persist(context.WithoutCancel(ctx), l.cfg.Store, rev, check, mk.Digest, mk.Scope, verdict, logPath, candidate.RunID)
	}
	return out, err
}

// memoizedCheckOutcome answers check from its memo row after reconciling it. ok is false
// when there is no usable row, so the caller replays. A memo read error fails closed.
func (l *Loop) memoizedCheckOutcome(ctx context.Context, rev, check string, mk basereplaymemo.Key, candidate Candidate) (ReplayOutcome, bool) {
	row, ok, err := basereplaymemo.Lookup(ctx, l.cfg.Store, rev, check, mk.Digest, mk.Scope)
	if err != nil || !ok {
		return ReplayOutcome{}, false
	}
	action, err := l.reconcileMemoRow(ctx, rev, check, row)
	if err != nil {
		return ReplayOutcome{}, false
	}
	switch action {
	case memoRerun:
		_ = basereplaymemo.Delete(context.WithoutCancel(ctx), l.cfg.Store, rev, check, mk.Digest, mk.Scope)
		return ReplayOutcome{}, false
	case memoGreen:
		_ = basereplaymemo.Persist(context.WithoutCancel(ctx), l.cfg.Store, rev, check, mk.Digest, mk.Scope, "green", "", candidate.RunID)
		return ReplayOutcome{Rev: rev, Known: true}, true
	}
	out := ReplayOutcome{Rev: rev, Known: true}
	if row.Verdict == "red" {
		out.Red = []string{check}
		if _, statErr := os.Stat(row.LogPath); row.LogPath != "" && statErr == nil {
			out.CheckLogs = map[string]string{check: row.LogPath}
		}
	}
	return out, true
}

// runReplayFlight runs or joins the in-process flight for key, replaying checkIDs on rev.
func (l *Loop) runReplayFlight(ctx context.Context, replay ReplayStep, candidate Candidate, rev string, checkIDs []string, key baseReplayFlightKey) (ReplayOutcome, error) {
	sessionID := l.currentSessionID()

	l.baseReplayMu.Lock()
	flight := l.baseReplayFlights[key]
	if flight != nil {
		flight.refs++
		l.baseReplayMu.Unlock()
	} else {
		flightCtx, flightCancel := context.WithCancel(context.WithoutCancel(ctx))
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
	getenv := l.getenv
	if ps != nil {
		getenv = ps.childEnvValue
	}
	if repoRoot != "" {
		addParent(detachedpool.EphemeralDetachedRoot(repoRoot, getenv(detachedpool.EphemeralDirEnv)))
		addParent(detachedpool.ScratchDetachedRoot(repoRoot, laneRoot, getenv(detachedpool.ScratchDirEnv)))
	}
	if laneRoot != "" {
		addParent(filepath.Join(laneRoot, ".replay"))
		addParent(filepath.Join(laneRoot, ".pool-detached"))
	}
	for _, parent := range parents {
		l.cleanupOrphanedReplayWorktrees(ctx, repoRoot, parent, sessionID, ps)
	}
	if _, err := l.recoverAbandonedDetachedSlots(ctx, "startup"); err != nil && ctx.Err() == nil {
		l.reportf("loop: detached-slot startup recovery failed: %v\n", err)
	}
	if l.cfg.Store != "" {
		if reaped, err := basereplaymemo.ReapDeadLeases(ctx, l.cfg.Store); err == nil && reaped > 0 {
			l.reportf("reaped %d base-replay lease(s) whose owner exited", reaped)
		}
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

	// Non-worktree replay scratch (for example go-replay-*) is outside the
	// detached slot recovery contract and has no owner lease. Keep reconciling
	// those legacy children, but never apply this raw process cleanup to slot-*
	// worktrees, whose cross-process owner lease is authoritative.
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), "slot-") {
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

// memoAction is what reconciling one memo row decides before it answers a replay.
type memoAction int

const (
	// memoServe answers from the row exactly as stored.
	memoServe memoAction = iota
	// memoGreen answers green with no replay: a clean pass or a contradicted (disabled)
	// fingerprint supersedes a memoized red (OQ-ER3).
	memoGreen
	// memoRerun drops the row and replays, because a newer forget tombstone invalidates it.
	memoRerun
)

// memoEvidenceRoot is `<git-common-dir>/tillr-gate/evidence`, or "" when the common dir
// cannot be resolved. Reconciliation then has no gate evidence to read.
func memoEvidenceRoot(ctx context.Context, root string) string {
	if root == "" {
		return ""
	}
	out, err := exec.CommandContext(ctx, "git", "-C", root, "rev-parse", "--path-format=absolute", "--git-common-dir").Output()
	if err != nil {
		return ""
	}
	common := strings.TrimSpace(string(out))
	if common == "" {
		return ""
	}
	return filepath.Join(common, "tillr-gate", "evidence")
}

// memoEvidenceManifest is the by-commit entry the gate keeps for one commit.
type memoEvidenceManifest struct {
	Checks map[string]struct {
		Fingerprint string `json:"fingerprint"`
		Result      string `json:"result"`
	} `json:"checks"`
}

// readMemoEvidence returns the check's fingerprint and recorded result on rev, or empty
// strings when the gate recorded nothing for it.
func readMemoEvidence(evidence, rev, check string) (fingerprint, result string, err error) {
	raw, err := os.ReadFile(filepath.Join(evidence, "by-commit", rev+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	var manifest memoEvidenceManifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return "", "", err
	}
	rec, ok := manifest.Checks[check]
	if !ok {
		return "", "", nil
	}
	return rec.Fingerprint, rec.Result, nil
}

// memoForgetTime returns when the gate forgot a fingerprint, or the zero time.
func memoForgetTime(evidence, fingerprint string) (time.Time, error) {
	raw, err := os.ReadFile(filepath.Join(evidence, "by-key", fingerprint+".forget.json"))
	if errors.Is(err, os.ErrNotExist) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	var tomb struct {
		Time string `json:"time"`
	}
	if err := json.Unmarshal(raw, &tomb); err != nil {
		return time.Time{}, err
	}
	return time.Parse(time.RFC3339Nano, tomb.Time)
}

// memoContradicted reports whether a fingerprint has both a pass and a fail record, which
// the gate treats as a contradiction that disables the check.
func memoContradicted(evidence, fingerprint string) bool {
	_, errPass := os.Stat(filepath.Join(evidence, "by-key", fingerprint+".pass.json"))
	_, errFail := os.Stat(filepath.Join(evidence, "by-key", fingerprint+".fail.json"))
	return errPass == nil && errFail == nil
}

// memoProvedPass reports whether the green proof or the heavy progress file shows check
// passing on rev: a clean pass.
func memoProvedPass(ctx context.Context, root, rev, check string) bool {
	dir, err := heavyDirectory(ctx, root)
	if err != nil {
		return false
	}
	if green, err := readGreenProofFile(dir, rev); err == nil && !green.ProvedAt.IsZero() && slices.Contains(green.Passed, check) {
		if classifyCheckFromContext(ctx, checkresult.Observation{
			Check:  check,
			Commit: rev,
			Source: checkresult.CachedRecord,
			Word:   string(checkresult.Pass),
		}).Outcome == checkresult.Pass {
			return true
		}
	}
	if progress, err := readProgressCheckProof(dir, rev); err == nil {
		if _, ok := progress.At[check]; ok {
			return true
		}
	}
	return false
}

// reconcileMemoRow applies the OQ-ER3 rules to one memo row before it answers:
//   - a forget tombstone newer than the row forces re-execution;
//   - a contradicted (pass and fail, not forgotten) red is dropped without a re-run;
//   - a clean pass (green proof, heavy progress, or a pass record) supersedes a red.
//
// An error means the evidence could not be read; the caller then replays (fails closed).
func (l *Loop) reconcileMemoRow(ctx context.Context, rev, check string, row basereplaymemo.Row) (memoAction, error) {
	evidence := memoEvidenceRoot(ctx, l.cfg.Root)
	if evidence != "" {
		fingerprint, recorded, err := readMemoEvidence(evidence, rev, check)
		if err != nil {
			return memoServe, err
		}
		if fingerprint != "" {
			forgot, err := memoForgetTime(evidence, fingerprint)
			if err != nil {
				return memoServe, err
			}
			if !forgot.IsZero() && forgot.After(row.RecordedAt) {
				return memoRerun, nil
			}
			if row.Verdict == "red" && memoContradicted(evidence, fingerprint) {
				return memoGreen, nil
			}
		}
		if row.Verdict == "red" && recorded == "pass" {
			return memoGreen, nil
		}
	}
	if row.Verdict == "red" && memoProvedPass(ctx, l.cfg.Root, rev, check) {
		return memoGreen, nil
	}
	return memoServe, nil
}
