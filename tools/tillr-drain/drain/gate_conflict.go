package drain

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/trunkproof"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/subprocenv"
)

// activeGate tracks one running candidate gate so a trunk landing can test
// whether the candidate still squashes onto the moved tip and stop the gate
// immediately when it no longer applies or when trunk moves past a broken base.
type activeGate struct {
	candidate    Candidate
	cancel       context.CancelFunc
	checkedTip   string // guarded by Loop.activeGatesMu
	mu           sync.Mutex
	conflicts    []string
	conflictTip  string
	staleBaseTip string
	terminalErr  *itemTerminalError
}

func (g *activeGate) hasConflict() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.conflicts) > 0
}

func (g *activeGate) hasStaleBase() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.staleBaseTip != ""
}

func (g *activeGate) hasItemTerminal() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.terminalErr != nil
}

func (g *activeGate) itemTerminal() *itemTerminalError {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.terminalErr
}

func (g *activeGate) setItemTerminal(err *itemTerminalError) {
	if g == nil || err == nil {
		return
	}
	g.mu.Lock()
	if g.terminalErr == nil {
		g.terminalErr = err
	}
	cancel := g.cancel
	g.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (g *activeGate) staleBase() string {
	if g == nil {
		return ""
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.staleBaseTip
}

func (g *activeGate) setStaleBase(tip string) {
	g.mu.Lock()
	if g.staleBaseTip == "" {
		g.staleBaseTip = tip
	}
	cancel := g.cancel
	g.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (g *activeGate) conflict() ([]string, string) {
	if g == nil {
		return nil, ""
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.conflicts...), g.conflictTip
}

func (g *activeGate) setConflict(reports []string, tip string) {
	g.mu.Lock()
	if len(g.conflicts) == 0 {
		g.conflicts = append([]string(nil), reports...)
		g.conflictTip = tip
	}
	cancel := g.cancel
	g.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// candidateUsesTrunkSquash reports whether this candidate lands by three-way
// squashing its BaseSHA..HeadSHA range onto the trunk ref. Fork delivery
// branches (BaseRef != "") and remote-sync replay items follow different paths.
func candidateUsesTrunkSquash(candidate Candidate) bool {
	return candidate.BaseRef == "" &&
		!IsRemoteSyncItem(candidate.ItemID) &&
		candidate.BaseSHA != "" &&
		candidate.HeadSHA != ""
}

// mergeTreeConflictReports extracts CONFLICT lines from `git merge-tree --write-tree`
// stdout, matching tools/tillr-land/land/trunk.go.
func mergeTreeConflictReports(out string) []string {
	var reports []string
	for _, line := range strings.Split(out, "\n") {
		if line = strings.TrimSpace(line); strings.HasPrefix(line, "CONFLICT") {
			reports = append(reports, line)
		}
	}
	return reports
}

// checkTrunkSquashConflict tests whether candidate's BaseSHA..HeadSHA squash
// still applies cleanly onto tip using one `git merge-tree --write-tree`
// process, without creating a worktree or modifying any ref or index.
func (l *Loop) checkTrunkSquashConflict(ctx context.Context, tip string, candidate Candidate) ([]string, error) {
	if !candidateUsesTrunkSquash(candidate) || l.cfg.Root == "" || tip == "" || tip == candidate.BaseSHA {
		return nil, nil
	}
	reapplyHead := candidate.HeadSHA
	if candidate.WorkerHeadSHA != "" {
		reapplyHead = candidate.WorkerHeadSHA
	}
	baseSHA, err := l.conflictMergeBase(ctx, l.cfg.Root, candidate, reapplyHead, tip)
	if err != nil {
		return nil, err
	}
	if baseSHA == tip {
		return nil, nil
	}
	gitBin := "git"
	if resolved, err := lookPathInEnv("git", l.cfg.ChildEnv); err == nil {
		gitBin = resolved
	}
	cmd := exec.CommandContext(ctx, gitBin, "-C", l.cfg.Root,
		"merge-tree", "--write-tree", "--merge-base="+baseSHA, tip, candidate.HeadSHA)
	subprocenv.Git(nil, "").WithMergeRaw(l.cfg.ChildEnv...).Apply(cmd)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err == nil {
		return nil, nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if reports := mergeTreeConflictReports(string(out)); len(reports) > 0 {
		nonMirror, mirrorModules := filterMirrorConflictReports(reports)
		if len(mirrorModules) > 0 {
			hasManifest, manifestErr := l.hasPackManifest(ctx, l.cfg.Root, tip)
			if manifestErr != nil {
				return nil, manifestErr
			}
			if hasManifest {
				return nonMirror, nil
			}
		}
		return reports, nil
	}
	msg := strings.TrimSpace(stderr.String())
	if msg == "" {
		msg = err.Error()
	}
	return nil, Externalf("checking squash of %s onto %s: %s", shortSHA(candidate.HeadSHA), shortSHA(tip), msg)
}

// prepareActiveGate checks whether candidate's squash applies to the current
// trunk tip before starting its gate, and registers the gate for during-gate
// checks if it applies. Checking and registration close the window where a
// landing moves the trunk between the pre-gate check and registration.
func (l *Loop) prepareActiveGate(ctx context.Context, candidate Candidate, cancel context.CancelFunc) (*activeGate, []string, string, error) {
	if !candidateUsesTrunkSquash(candidate) || l.cfg.Root == "" {
		return nil, nil, "", nil
	}
	tip, err := l.revParse(ctx, l.cfg.Root, l.trunkRef())
	if err != nil {
		return nil, nil, "", err
	}
	for {
		conflicts, err := l.checkTrunkSquashConflict(ctx, tip, candidate)
		if err != nil {
			return nil, nil, "", err
		}
		if len(conflicts) > 0 {
			return nil, conflicts, tip, nil
		}
		l.activeGatesMu.Lock()
		if last := l.trunkState.LastLandedTip(); last != "" && last != tip {
			tip = last
			l.activeGatesMu.Unlock()
			continue
		}
		g := &activeGate{candidate: candidate, cancel: cancel, checkedTip: tip}
		if l.activeGates == nil {
			l.activeGates = map[*activeGate]struct{}{}
		}
		l.activeGates[g] = struct{}{}
		l.activeGatesMu.Unlock()
		return g, nil, "", nil
	}
}

func (l *Loop) unregisterActiveGate(g *activeGate) {
	if g == nil {
		return
	}
	l.activeGatesMu.Lock()
	delete(l.activeGates, g)
	l.activeGatesMu.Unlock()
}

// markBrokenBase records that sha is a known-broken trunk commit so in-flight gates
// running against sha can be canceled immediately once trunk advances past it.
func (l *Loop) markBrokenBase(sha string) {
	l.trunkState.MarkBrokenBase(strings.TrimSpace(sha))
}

// clearBrokenBase removes sha from the in-memory broken-base set once proved green.
func (l *Loop) clearBrokenBase(sha string) {
	l.trunkState.ClearBrokenBase(strings.TrimSpace(sha))
}

// isKnownBrokenBase reports whether sha is a known-broken trunk commit (either recorded
// in memory, failed in trunk_proofs, linked to a trunk fixer item, or named as red_sha
// on a trunk-already-red refusal).
func (l *Loop) isKnownBrokenBase(ctx context.Context, sha string) bool {
	sha = strings.TrimSpace(sha)
	if sha == "" {
		return false
	}
	if l.trunkState.IsBrokenBase(sha) {
		return true
	}
	if l.cfg.Store == "" {
		return false
	}
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return false
	}
	defer s.Close()
	broken := false
	_ = s.ReadTx(ctx, func(r *store.Reader) error {
		if st, _, ok, err := trunkproof.ReadTip(r, sha); err == nil && ok {
			if st == trunkproof.StateProved {
				return nil
			}
			if st == trunkproof.StateFailed {
				broken = true
				return nil
			}
		}
		var n int
		if err := r.QueryRow(`SELECT count(*) FROM items WHERE item_id = ?`, TrunkFixerID(sha)).Scan(&n); err == nil && n > 0 {
			broken = true
			return nil
		}
		if err := r.QueryRow(
			`SELECT count(*) FROM events WHERE kind = ? AND json_extract(payload, '$.step') = ? AND json_extract(payload, '$.red_sha') = ?`,
			RefusalKind, RefusalTrunkAlreadyRed, sha,
		).Scan(&n); err == nil && n > 0 {
			broken = true
		}
		return nil
	})
	return broken
}

// handleStaleBaseGate rebases a candidate whose in-flight gate was canceled because
// trunk advanced past its known-broken base, and signals verifyStep to re-gate on the
// repaired tip without triggering a base-replay acquittal.
func (l *Loop) handleStaleBaseGate(ctx context.Context, candidate *Candidate, staleTip string, result *LoopResult, timing *PassTiming, rebasedRepaired bool) (string, bool, error) {
	oldBase := candidate.BaseSHA
	l.reportf("loop: %s base %s was broken and trunk moved to %s; canceling stale-base gate and rebasing onto %s\n",
		candidate.ItemID, shortSHA(oldBase), shortSHA(staleTip), shortSHA(staleTip))
	if candidate.LaneReleasedForReplay() {
		candidate.RestartOnTip = true
		return "", false, errCandidateLaneReleased
	}
	if l.cfg.Root != "" && candidate.Worktree != "" && l.laneBasedOnTrunk(candidate.LaneID) {
		rebased, err := l.rebaseCandidateOntoTip(ctx, *candidate, staleTip)
		if err != nil {
			var conflict *candidateRebaseConflict
			if errors.As(err, &conflict) {
				l.reportf("loop: %s no longer applies to trunk %s after stale-base cancel (%s); sending to conflict repair\n",
					candidate.ItemID, shortSHA(conflict.Tip), strings.Join(conflictPaths(conflict.Reports), ", "))
				endConflict := timeHandoffPhase(ctx, "conflict_fix")
				defer endConflict()
				return l.conflictFix(ctx, *candidate, LandOutcome{Result: LandSquashConflict, ConflictPaths: conflict.Reports, RebaseTargetSHA: conflict.Tip}, result, timing)
			}
			return "", false, err
		}
		*candidate = rebased
	}
	if !rebasedRepaired {
		candidate.RefusalDetail = ""
		candidate.ReplayCheckLogs = nil
		clearGatedBinding(candidate)
		return "", false, errGateRebasedRepaired
	}
	return "", false, nil
}

// gateCouldFailCheckRemovedAtTip keeps a gate alive long enough to preserve a D-GP18
// judgment when trunk removes one of the checks declared on its base. The trunk-move
// watcher may run before the gate has written its plan or verdict, so the declaration
// difference itself is the binding evidence. If the gate instead passes or fails only
// still-declared checks, the ordinary post-gate conflict or refusal path still handles it.
func (l *Loop) gateCouldFailCheckRemovedAtTip(ctx context.Context, candidate *Candidate, tip string) bool {
	if !l.canHandleUndeclaredAtTip(candidate) {
		return false
	}
	base := candidate.BaseSHA
	if base == "" {
		base = l.laneBase(candidate.LaneID)
	}
	baseChecks, tipChecks, ok := l.declaredChecksAtBaseAndTip(ctx, base, tip)
	if !ok {
		return false
	}
	for id := range baseChecks {
		if !tipChecks[id] {
			return true
		}
	}
	return false
}

// checkActiveGatesOnTrunkMove runs one `git merge-tree --write-tree` process
// per running candidate gate against the new trunk tip, and cancels any
// in-flight gate running against a known-broken base SHA that trunk has moved
// past (Operating Ruling 3.7). Any candidate that no longer applies has its
// gate context canceled at once so it stops and moves to conflict repair or
// stale-base rebase without waiting for the gate to finish.
func (l *Loop) checkActiveGatesOnTrunkMove(ctx context.Context, tip string) {
	if tip == "" || l.cfg.Root == "" {
		return
	}
	l.activeGatesMu.Lock()
	l.trunkState.SetLastLandedTip(tip)
	var toCheck []*activeGate
	for g := range l.activeGates {
		if g.checkedTip != tip && !g.hasConflict() && !g.hasStaleBase() {
			g.checkedTip = tip
			toCheck = append(toCheck, g)
		}
	}
	l.activeGatesMu.Unlock()
	if len(toCheck) == 0 {
		return
	}
	tipBroken := l.isKnownBrokenBase(ctx, tip)
	var wg sync.WaitGroup
	for _, g := range toCheck {
		wg.Add(1)
		go func(g *activeGate) {
			defer wg.Done()
			if l.gateCouldFailCheckRemovedAtTip(ctx, &g.candidate, tip) {
				return
			}
			if !tipBroken && !IsTrunkFixer(g.candidate.ItemID) && g.candidate.BaseSHA != "" && g.candidate.BaseSHA != tip && l.isKnownBrokenBase(ctx, g.candidate.BaseSHA) {
				if ok, err := trunkAncestor(ctx, l.cfg.Root, g.candidate.BaseSHA, tip); err == nil && ok {
					g.setStaleBase(tip)
					return
				}
			}
			conflicts, err := l.checkTrunkSquashConflict(ctx, tip, g.candidate)
			if err != nil || len(conflicts) == 0 {
				return
			}
			g.setConflict(conflicts, tip)
		}(g)
	}
	wg.Wait()
}

const activeGateTerminalPollInterval = 250 * time.Millisecond

func (l *Loop) checkActiveGatesOnItemTerminal(ctx context.Context) {
	if l.cfg.Store == "" {
		return
	}
	l.activeGatesMu.Lock()
	var toCheck []*activeGate
	for g := range l.activeGates {
		if !g.hasConflict() && !g.hasStaleBase() && !g.hasItemTerminal() {
			toCheck = append(toCheck, g)
		}
	}
	l.activeGatesMu.Unlock()
	for _, g := range toCheck {
		if err := l.checkItemTerminal(ctx, g.candidate.ItemID, "gate"); err != nil {
			if term := asItemTerminal(err); term != nil {
				g.setItemTerminal(term)
			}
		}
	}
}

func (l *Loop) watchActiveGateItemTerminal(gateCtx context.Context, g *activeGate) {
	if l.cfg.Store == "" || g == nil {
		return
	}
	ticker := time.NewTicker(activeGateTerminalPollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-gateCtx.Done():
			return
		case <-ticker.C:
			if g.hasConflict() || g.hasStaleBase() || g.hasItemTerminal() {
				return
			}
			if err := l.checkItemTerminal(gateCtx, g.candidate.ItemID, "gate"); err != nil {
				if term := asItemTerminal(err); term != nil {
					g.setItemTerminal(term)
					return
				}
			}
		}
	}
}
