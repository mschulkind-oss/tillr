package drain

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr-drain/alarms"
	"github.com/mschulkind-oss/tillr-drain/fixer"
	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/heavyrun"
	"github.com/mschulkind-oss/tillr-drain/internal/bgactors"
	"github.com/mschulkind-oss/tillr-drain/internal/depnotice"
	"github.com/mschulkind-oss/tillr-drain/internal/detachedpool"
	"github.com/mschulkind-oss/tillr-drain/internal/gateland"
	"github.com/mschulkind-oss/tillr-drain/internal/gatespans"
	"github.com/mschulkind-oss/tillr-drain/internal/graphwire"
	"github.com/mschulkind-oss/tillr-drain/internal/heavycadence"
	"github.com/mschulkind-oss/tillr-drain/internal/heavyproof"
	"github.com/mschulkind-oss/tillr-drain/internal/mechanicjob"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-drain/internal/trunkproof"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/graphstore"
	"github.com/mschulkind-oss/tillr/notify"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/subprocenv"
	"github.com/mschulkind-oss/tillr/tlog"
)

const HeavyCleanupRecoveredKind = "drain.heavy-cleanup-recovered"

func init() {
	if err := event.Register(HeavyCleanupRecoveredKind, Utility); err != nil {
		panic(err)
	}
}

type heavyParentCtxKey struct{}

// detachedPool returns the shared warm detached-worktree pool for this loop.
// When Steps is *ProcessSteps, Loop shares its pool so all non-lane detached
// checkouts (replay, rolling, revert, disable, fixer, owner_question) reuse
// the same warm Tier-1/Tier-2 slots.
func (l *Loop) detachedPool() *detachedpool.Pool {
	if ps, ok := l.cfg.Steps.(*ProcessSteps); ok && ps != nil {
		return ps.detachedWorktreePool()
	}
	l.heavyState.DetachedPoolMu.Lock()
	defer l.heavyState.DetachedPoolMu.Unlock()
	if l.heavyState.DetachedPool == nil {
		l.heavyState.DetachedPool = detachedpool.New(detachedpool.Config{
			RepoRoot:         l.cfg.Root,
			LaneRoot:         l.cfg.LaneRoot,
			Getenv:           l.getenv,
			WithRegistryLock: withWorktreeRegistryLock,
			AuthorizeRoot:    authorizeWorktreeRoot,
			UnlockWorktree:   unlockRegisteredWorktree,
			GitEnv:           l.cfg.ChildEnv,
		})
	}
	return l.heavyState.DetachedPool
}

func (l *Loop) acquireDetachedWorktree(ctx context.Context, rev string) (string, func(), error) {
	if l.cfg.Root == "" {
		return "", func() {}, Usagef("the loop cannot check out %s: it was given no repository", shortSHA(rev))
	}
	dir, release, err := l.detachedPool().Acquire(ctx, rev)
	if err != nil {
		var exitErr *ExitError
		if errors.As(err, &exitErr) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return "", func() {}, err
		}
		return "", func() {}, Externalf("%v", err)
	}
	return dir, release, nil
}

func (l *Loop) closeDetachedPool() {
	if ps, ok := l.cfg.Steps.(*ProcessSteps); ok && ps != nil {
		ps.CloseReplayPool()
	}
	l.heavyState.DetachedPoolMu.Lock()
	pool := l.heavyState.DetachedPool
	leases := l.heavyState.CutWorktrees
	l.heavyState.CutWorktrees = nil
	l.heavyState.DetachedPoolMu.Unlock()
	for _, lease := range leases {
		if lease.Release != nil {
			lease.Release()
		}
	}
	if pool != nil {
		pool.Close()
	}
}

// faultRetryOwed reports whether the current tip owes one cadence-free re-proof after
// an open heavy-fault. The fault may belong to an older tip: the newer trunk tip still
// needs proof, and cadence must not postpone it while the alarm remains open. Each tip
// gets one bypass so a proof that faults again does not restart on every pass.
func (l *Loop) faultRetryOwed(ctx context.Context, tip string) bool {
	if tip == "" || !l.heavyFaultOpen(ctx) {
		return false
	}
	l.heavyState.Mu.Lock()
	retried := l.heavyState.FaultRetried == tip
	l.heavyState.Mu.Unlock()
	if retried {
		return false
	}
	count, err := l.heavyFaultCount(ctx, tip)
	return err == nil && count <= 1
}

// heavyFaultCount is process-independent so a loop restart cannot reset a proof's
// one automatic retry. Faults are fingerprinted by tip and the latest detail.
func (l *Loop) heavyFaultCount(ctx context.Context, tip string) (int, error) {
	if l == nil || l.cfg.Store == "" || tip == "" {
		return 0, nil
	}
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return 0, err
	}
	defer s.Close()
	var detail string
	var count int
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		latestErr := r.QueryRow(`SELECT COALESCE(json_extract(payload,'$.detail'),'')
 FROM events WHERE kind='drain.heavy-fault' AND COALESCE(json_extract(payload,'$.tip_sha'),'')=?
 ORDER BY seq DESC LIMIT 1`, tip).Scan(&detail)
		if errors.Is(latestErr, sql.ErrNoRows) {
			return nil
		}
		if latestErr != nil {
			return latestErr
		}
		return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind='drain.heavy-fault'
 AND COALESCE(json_extract(payload,'$.tip_sha'),'')=? AND COALESCE(json_extract(payload,'$.detail'),'')=?`, tip, detail).Scan(&count)
	})
	return count, err
}

func (l *Loop) heavyFaultCeilingReached(ctx context.Context, tip string) bool {
	count, err := l.heavyFaultCount(ctx, tip)
	if err != nil || count >= 2 {
		return err == nil && count >= 2 && l.heavyFaultOpen(ctx)
	}
	if !l.heavyFaultOpen(ctx) || tip == "" {
		return false
	}
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return false
	}
	defer s.Close()
	moving := false
	_ = s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT COALESCE(json_extract(payload,'$.detail'),'') LIKE 'heavy proof circuit breaker: trunk moved after two consecutive proved tips%' FROM events
 WHERE kind='drain.heavy-fault' ORDER BY seq DESC LIMIT 1`).Scan(&moving)
	})
	return moving
}

// deferredRepairOwed reports whether tip owes one cadence-free heavy proof: the newest
// completed heavy run ended red with a repair deferred to proof of tip itself, and this
// process has not already bypassed cadence for tip. Each tip gets one such bypass per process,
// so refs/tillr/green advances promptly without re-proving the same tip.
func (l *Loop) deferredRepairOwed(ctx context.Context, tip string) bool {
	if l == nil || tip == "" {
		return false
	}
	l.heavyState.Mu.Lock()
	bypassed := l.heavyState.DeferredRetried[tip]
	l.heavyState.Mu.Unlock()
	return !bypassed && l.heavyRunDeferredPastTip(ctx, tip)
}

// claimDeferredBypass spends tip's one deferred-repair bypass when the caller is about to
// start a proof of tip only because of it. It reports true exactly once per tip per process.
func (l *Loop) claimDeferredBypass(ctx context.Context, tip string) bool {
	if l == nil || tip == "" {
		return false
	}
	l.heavyState.Mu.Lock()
	bypassed := l.heavyState.DeferredRetried[tip]
	l.heavyState.Mu.Unlock()
	if bypassed || !l.heavyRunDeferredPastTip(ctx, tip) {
		return false
	}
	l.heavyState.Mu.Lock()
	defer l.heavyState.Mu.Unlock()
	if l.heavyState.DeferredRetried[tip] {
		return false
	}
	if l.heavyState.DeferredRetried == nil {
		l.heavyState.DeferredRetried = map[string]bool{}
	}
	l.heavyState.DeferredRetried[tip] = true
	return true
}

// heavyRunDeferredPastTip reports whether the newest heavy run is red and records a repair
// deferred to proof of exactly tip (the advanced trunk tip). A later tip that the same red
// result does not name earns no bypass. Only the focused-check-passed-on-advanced-trunk note
// counts (see fixer.DeferredRepairPrefixes), and every failed check needs one. A commit
// the red run proved is not an advance, so it never qualifies.
func (l *Loop) heavyRunDeferredPastTip(ctx context.Context, tip string) bool {
	if l == nil || l.cfg.Root == "" || tip == "" {
		return false
	}
	dir, err := heavy.Directory(ctx, l.cfg.Root)
	if err != nil {
		return false
	}
	raw, err := os.ReadFile(filepath.Join(dir, "heavy.json"))
	if err != nil {
		return false
	}
	var run heavy.HeavyRun
	if json.Unmarshal(raw, &run) != nil || run.Result != "red" {
		return false
	}
	found := false
	for _, check := range run.Checks {
		if classifyCheckFromContext(ctx, checkresult.Observation{
			Check: check.CheckID, Source: checkresult.HeavyCheckWord, Word: check.Result,
		}).Outcome != checkresult.Fail {
			continue
		}
		found = true
		proved := false
		for _, prefix := range deferredRepairPrefixes(check.Detail) {
			named, err := heavy.GitOutput(ctx, l.cfg.Root, "rev-parse", "--verify", prefix+"^{commit}")
			if err == nil && named == tip && named != run.TipSHA && named != run.BaseSHA {
				proved = true
				break
			}
		}
		if !proved {
			return false
		}
	}
	return found
}

// heavyFaultOpen reports whether the heavy-fault alarm is open.
func (l *Loop) heavyFaultOpen(ctx context.Context) bool {
	if l == nil || l.cfg.Store == "" {
		return false
	}
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return false
	}
	defer s.Close()
	var open bool
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		fault, err := alarms.ReadHeavyFault(r)
		open = fault != nil
		return err
	})
	return err == nil && open
}

func (l *Loop) logHeavySuppression(tip, reason string, unresolved []HeavyCheck) {
	l.heavyState.Mu.Lock()
	if l.heavyState.SuppressionLogged == nil {
		l.heavyState.SuppressionLogged = map[string]bool{}
	}
	logged := l.heavyState.SuppressionLogged[tip]
	l.heavyState.SuppressionLogged[tip] = true
	l.heavyState.Mu.Unlock()
	if !logged {
		ids := make([]string, 0, len(unresolved))
		for _, check := range unresolved {
			ids = append(ids, check.CheckID)
		}
		slices.Sort(ids)
		l.reportf("loop: heavy proof suppressed for %s: %s (unresolved=%s)\n", shortSHA(tip), reason, strings.Join(slices.Compact(ids), ","))
	}
}

func namedRecoveryOwnsHeavyAdmission(reason string) bool {
	return reason == heavycadence.NamedRecoveryRequired || reason == heavycadence.NamedRecoverySettled
}

// A detached proof may already be running (or awaiting assimilation) after restart.
func (l *Loop) detachedHeavyPending(ctx context.Context) bool {
	dir, err := heavy.Directory(ctx, l.cfg.Root)
	if err != nil {
		return false
	}
	if _, done := heavyrun.ReadHeavyProofDone(dir); done {
		return true
	}
	face, ok := heavyrun.ReadHeavyProofFace(dir)
	return ok && heavyrun.HeavyProofRunning(face)
}

type repairReproofTipKey struct{}

// startHeavy is a trigger, not a gate on dispatch or a synchronous landing step.
// The shared flock excludes replacement loops; this mutex coalesces local triggers.
// A pending loop restart holds back new trunk proofs until the restart is answered
// so new proofs do not starve exec behind already-running work.
func (l *Loop) startHeavy(ctx context.Context, tip string) error {
	if l.isRestartReplaced() {
		return errRestartPending
	}
	if err := l.recoverStaleHeavyCleanup(ctx); err != nil {
		return err
	}
	step, ok := l.cfg.Steps.(HeavyStep)
	if !ok {
		return Usagef("after-merge needs a heavy judge; the configured steps have none")
	}
	procSteps, isProc := l.cfg.Steps.(*ProcessSteps)
	alreadyRunningDetached := isProc && l.detachedHeavyPending(ctx)
	var reproofTip string
	if !alreadyRunningDetached && l.cfg.Store != "" && l.cfg.Root != "" {
		current, err := l.revParse(ctx, l.cfg.Root, l.trunkRef()+"^{commit}")
		if err != nil {
			return err
		}
		managed, reprove, err := l.reconcileHeavyChecks(ctx, current)
		if err != nil {
			return err
		}
		if managed {
			if !reprove || l.heavyFaultCeilingReached(ctx, current) {
				return nil
			}
			tip, reproofTip = current, current
		}
	}
	faultRetry := false
	deferredRetry := false
	var onlyRedChecks []string
	if !alreadyRunningDetached && tip != "" && reproofTip == "" {
		due, reason := l.heavyCadenceDue(ctx, tip)
		if reason == heavycadence.NamedRecoverySettled {
			return nil
		}
		var plan heavyrun.RedReproof
		if reason == heavycadence.RedChecksUnproved || reason == heavycadence.NamedRecoveryRequired {
			var err error
			plan, err = heavycadence.PlanRedReproof(ctx, l.cfg.Root, l.cfg.Store, tip)
			if err != nil {
				l.logHeavySuppression(tip, reason+": "+strings.Join(strings.Fields(err.Error()), " "), nil)
				return nil
			}
			if plan.NamedRecovery {
				l.startNamedSelectorRecovery(ctx, tip, plan, reason)
				return nil
			}
		}
		if l.heavyFaultCeilingReached(ctx, tip) {
			l.logHeavySuppression(tip, "circuit breaker: exhausted its one automatic retry; whale escalation remains active", nil)
			l.heavyState.Mu.Lock()
			if !l.heavyState.Running {
				l.heavyState.Attempted = tip
			}
			l.heavyState.Mu.Unlock()
			return nil
		}
		faultRetry = l.faultRetryOwed(ctx, tip)
		deferredRetry = l.deferredRepairOwed(ctx, tip)
		if reason == heavycadence.NamedRecoveryRequired || !due && !deferredRetry && (!faultRetry || reason == heavycadence.RedChecksUnproved) {
			onlyRedChecks = plan.Only
			if len(onlyRedChecks) == 0 {
				l.logHeavySuppression(tip, reason, plan.Unresolved)
				return nil
			}
		}
	}
	// Only a proof that can start needs to read exclusive checkout ownership.
	exclusiveActive := !alreadyRunningDetached && l.anyExclusiveItemActive(ctx)
	l.heavyState.Mu.Lock()
	if tip != "" {
		l.heavyState.Wanted = tip
	}
	if l.heavyState.Running {
		l.heavyState.Mu.Unlock()
		return nil
	}
	if (tip != "" && l.heavyState.Attempted == tip && reproofTip == "") || exclusiveActive {
		attempted := !exclusiveActive
		l.heavyState.Mu.Unlock()
		reason := "exclusive-item-active"
		if attempted {
			reason = "already-attempted-tip"
		}
		l.logHeavySuppression(tip, reason, nil)
		return nil
	}
	defer l.heavyState.Mu.Unlock()
	l.heavyState.Running = true
	l.activity.generation.Add(1)
	if faultRetry {
		l.heavyState.FaultRetried = tip
	}
	if deferredRetry {
		if l.heavyState.DeferredRetried == nil {
			l.heavyState.DeferredRetried = map[string]bool{}
		}
		l.heavyState.DeferredRetried[tip] = true
	}
	// Detach from a per-examination context so finishing the landing's examination
	// does not cancel the proof, while still stopping when the loop itself stops.
	heavyCtx := ctx
	if loopCtx := l.getLoopCtx(); loopCtx != nil {
		heavyCtx = loopCtx
	} else if parent, ok := ctx.Value(heavyParentCtxKey{}).(context.Context); ok && parent != nil {
		heavyCtx = parent
	}
	// A heavy goroutine never owns its caller's mechanical-step place.
	heavyCtx = context.WithValue(heavyCtx, restartMechanicalKey{}, nil)
	if reproofTip != "" {
		heavyCtx = context.WithValue(heavyCtx, repairReproofTipKey{}, reproofTip)
	}
	heavyCtx = context.WithValue(heavyCtx, heavySideDutyKey{}, func(duty, detail string) {
		if detail == "" {
			l.clearSideDutyFailure(heavyCtx, duty)
			return
		}
		l.recordSideDutyFailure(heavyCtx, duty, detail)
	})
	l.heavyState.WG.Add(1)
	go func() {
		defer l.heavyState.WG.Done()
		if isProc {
			l.runDetachedHeavyLoop(heavyCtx, procSteps, tip, onlyRedChecks)
			return
		}
		for {
			l.heavyState.Mu.Lock()
			requested := l.heavyState.Wanted
			l.heavyState.Mu.Unlock()
			if len(onlyRedChecks) != 0 || reproofTip != "" {
				requested = tip
			}
			runner := HeavyRunner{OnlyRedChecks: onlyRedChecks, Root: l.cfg.Root, Store: l.cfg.Store, Work: filepath.Join(l.cfg.LaneRoot, ".rolling", "worktree"), DetachedPool: l.detachedPool(), Trunk: l.trunkRef(), Judge: func(jctx context.Context, dir, only string) ([]HeavyCheck, error) {
				return step.JudgeHeavy(jctx, dir, only)
			}, SplitGoSuite: func(sctx context.Context, dir, id string, suite HeavyCheck) []HeavyCheck {
				return gatespans.DeclarationGoSuiteFailures(sctx, l.cfg.LaneRoot, dir, id, gatespans.HeavyDeclaration{}, suite)
			}, OnUnrecorded: func(uctx context.Context, sha string) {
				l.recordUnrecordedTrunkCommit(uctx, sha)
			}, Report: func(run HeavyRun) {
				l.populateHeavyRunCheckTiers(&run)
				l.reportHeavyRun(heavyCtx, run)
				if run.Result != "" && run.Result != "unknown" {
					l.clearAlarmEvent(heavyCtx, "rolling", "rolling", alarms.RollingUnknownKind, alarms.RollingUnknownClearedKind)
				}
				_ = l.landDisabledTests(heavyCtx, run)
				if run.RepairReproof && run.Result == "green" {
					if green, err := heavy.Green(heavyCtx, l.cfg.Root); err == nil && green == run.TipSHA {
						l.recordTrunkProofState(heavyCtx, run.TipSHA, trunkproof.StateProved)
					}
				}
				if err := l.finishHeavyCheckReproof(heavyCtx, run); err != nil {
					l.reportf("loop: recording repair reproof at %s: %v\n", shortSHA(run.TipSHA), err)
				}
				if repairErr := l.repairHeavyRun(heavyCtx, run); repairErr != nil {
					l.reportf("loop: filing heavy repair for %s: %v\n", shortSHA(run.TipSHA), repairErr)
				}
			}}
			runner.Progress = func(line string) { l.reportf("%s", line) }
			runner.ReuseRed = l.heavyState.ReuseRed
			runner.RepairReproof = reproofTip != ""
			runner.NoSupersedeOrdinary = l.decoupleHeavyFailures(heavyCtx)
			firstTip := true
			runner.BeforeTip = func(bctx context.Context) error {
				if firstTip {
					firstTip = false
					return nil
				}
				stop, err := l.restartStopsNextHeavyProof(bctx)
				if err != nil {
					return err
				}
				if stop {
					return errRestartPending
				}
				return nil
			}
			runner.WithWorktreeRegistryLock = withWorktreeRegistryLock
			runner.UnlockRegisteredWorktree = unlockRegisteredWorktree
			out := HeavyAttempt{PendingTip: requested}
			var err error
			hold, busy, holdErr := acquireLoopLock(heavyCtx, l.cfg.Root)
			if holdErr != nil {
				err = holdErr
			} else if busy {
				out.Busy = true
			} else {
				runner.Lock = hold
				if l.heavyProofMayStart(heavyCtx) && l.admitHeavyProofNow(heavyCtx) {
					started := time.Now()
					purpose := "periodic-discovery"
					if len(onlyRedChecks) > 0 {
						purpose = "aggregate-reproof"
					}
					tlog.Event(heavyCtx, tlog.DrainHeavy, tlog.Info, "heavy.dispatch",
						tlog.Str("purpose", purpose),
						tlog.Str("tip", requested),
						tlog.Int("selector_count", 0),
						tlog.Str("selectors", ""),
						tlog.Str("only_red_checks", strings.Join(onlyRedChecks, ",")),
					)
					tlog.Event(heavyCtx, tlog.DrainHeavy, tlog.Debug, "heavy.proof.start", tlog.Str("tip", requested), tlog.Str("decision", "run"))
					out, err = runner.RunAttempt(heavyCtx, requested)
					tlog.Event(heavyCtx, tlog.DrainHeavy, tlog.Debug, "heavy.proof.result", tlog.Str("tip", requested), tlog.Str("result", heavyAttemptResult(out, err)), tlog.DurMS("dur_ms", time.Since(started)))
					hold.Close()
				} else {
					tlog.Event(heavyCtx, tlog.DrainHeavy, tlog.Debug, "heavy.proof.skip", tlog.Str("tip", requested), tlog.Str("reason", "admission-refused"))
					hold.Close()
					err = errRestartPending
				}
			}
			if err == nil && len(out.Runs) > 0 {
				run := out.Runs[len(out.Runs)-1]
				if run.Result == "unknown" {
					err = Externalf("%s", heavyUnknownDetail(run))
				}
			}
			if err != nil {
				if heavyrun.IsHeavyCancelled(err) || heavyCtx.Err() != nil || errors.Is(err, errRestartPending) {
					if reason := heavyrun.HeavyCancelReason(heavyCtx, err); reason != "" {
						l.reportf("loop: heavy proof cancelled: %s\n", reason)
					}
				} else {
					l.reportf("loop: heavy runner fault: %v\n", err)
					faultTip := out.PendingTip
					if faultTip == "" {
						faultTip = "unknown"
					}
					if eventErr := l.recordHeavyFault(heavyCtx, faultTip, err); eventErr != nil {
						l.reportf("loop: recording heavy runner fault: %v\n", eventErr)
					}
				}
			}
			l.heavyState.Mu.Lock()
			attempted := l.heavyState.Wanted
			if len(out.Runs) > 0 {
				attempted = out.Runs[len(out.Runs)-1].TipSHA
			}
			// Only a completed run consumes this tip's trigger. Losing the lock, waiting on an
			// unconfirmed supervisor, or a fault with no verdict is not a judgment: the next
			// pass retries, so refs/tillr/green is not left unproved by a silenced tip.
			if !out.Busy && err == nil && (len(onlyRedChecks) == 0 || len(out.Runs) > 0) {
				l.heavyState.Attempted = attempted
			}
			// A trigger arriving after the runner's final tip read still owes work. Do not
			// drop it in the narrow interval between that read and releasing local ownership,
			// unless cadence is not due or a pending restart is waiting for this proof to finish.
			if reproofTip == "" && len(onlyRedChecks) == 0 && heavyCtx.Err() == nil && !out.Busy && err == nil && l.heavyState.Wanted != requested && l.heavyState.Wanted != attempted {
				newest := l.heavyState.Wanted
				l.heavyState.Mu.Unlock()
				if due, reason := l.heavyCadenceDue(heavyCtx, newest); namedRecoveryOwnsHeavyAdmission(reason) || !due && !l.claimDeferredBypass(heavyCtx, newest) {
					l.heavyState.Mu.Lock()
					if l.heavyState.Wanted == newest {
						l.heavyState.Running = false
						l.activity.generation.Add(1)
						l.heavyState.Mu.Unlock()
						return
					}
					newest = l.heavyState.Wanted
					l.heavyState.Mu.Unlock()
					if due, reason = l.heavyCadenceDue(heavyCtx, newest); namedRecoveryOwnsHeavyAdmission(reason) || !due && !l.claimDeferredBypass(heavyCtx, newest) {
						l.heavyState.Mu.Lock()
						l.heavyState.Running = false
						l.activity.generation.Add(1)
						l.heavyState.Mu.Unlock()
						return
					}
				}
				if stop, stopErr := l.restartStopsNextHeavyProof(heavyCtx); stopErr == nil && stop {
					l.heavyState.Mu.Lock()
					l.heavyState.Running = false
					l.activity.generation.Add(1)
					l.heavyState.Mu.Unlock()
					return
				}
				continue
			}
			l.heavyState.Running = false
			l.activity.generation.Add(1)
			l.heavyState.Mu.Unlock()
			return
		}
	}()
	return nil
}

func (l *Loop) recoverStaleHeavyCleanup(ctx context.Context) error {
	if l == nil || l.cfg.Root == "" {
		return nil
	}
	dir, err := heavy.Directory(ctx, l.cfg.Root)
	if err != nil {
		return err
	}
	_, recovered, err := heavyrun.RecoverHeavyCleanupGuardsDetailed(ctx, l.cfg.Root, dir, withWorktreeRegistryLock)
	if err != nil || len(recovered) == 0 || l.cfg.Store == "" {
		return err
	}
	trunk := l.trunkRef()
	for _, cleanup := range recovered {
		payload := map[string]any{
			"guard":          cleanup.Guard,
			"supervisor_pid": cleanup.Marker.PID,
			"start_ticks":    cleanup.Marker.StartTicks,
			"checkout":       cleanup.Marker.Checkout,
		}
		if err := appendJudgment(ctx, l.cfg.Store, HeavyCleanupRecoveredKind, "trunk", trunk, payload, l.nowTimeUTC()); err != nil {
			return err
		}
	}
	return nil
}

func (l *Loop) restartStopsNextHeavyProof(ctx context.Context) (bool, error) {
	if l.cfg.Restart == nil {
		return false, nil
	}
	for {
		if l.restartReplaced.Load() {
			return true, nil
		}
		pending, err := l.restarterPendingWith(ctx, nil)
		if err != nil || !pending {
			return false, err
		}
		done := l.busyRestartAction()
		if done == nil {
			return true, nil
		}
		select {
		case <-done:
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
}

// heavyProofMayStart runs the store-backed admission checks before heavy-proof setup.
// It holds no restart barrier, so slow store reads never delay a replacement. A stale
// answer is harmless: admitHeavyProofStart repeats the in-memory check before any start.
func (l *Loop) heavyProofMayStart(ctx context.Context) bool {
	if stop, err := l.restartStopsNextHeavyProof(ctx); err != nil || stop {
		return false
	}
	return !l.anyExclusiveItemActive(ctx)
}

// admitHeavyProofStart takes a short restartMechanical hold that covers only an
// in-memory restart check. On success it returns with the hold still taken; the caller
// releases it immediately after its one admitted start (cmd.Start). Replacement that
// is already armed or completed refuses admission, so a stale proof cannot start.
func (l *Loop) admitHeavyProofStart(ctx context.Context) (func(), error) {
	_, unlock, err := l.lockRestartMechanical(ctx)
	if err != nil {
		return func() {}, err
	}
	return unlock, nil
}

// admitHeavyProofNow reports whether an in-process proof may begin at this boundary,
// holding the barrier only for the admission test itself.
func (l *Loop) admitHeavyProofNow(ctx context.Context) bool {
	unlock, err := l.admitHeavyProofStart(ctx)
	if err != nil {
		return false
	}
	unlock()
	return true
}

func (l *Loop) exclusiveInFlightState() ([]exclusiveBlocker, string) {
	var replays []exclusiveBlocker
	l.baseReplayMu.Lock()
	if l.activeBaseReplays > 0 {
		replays = append(replays, exclusiveBlocker{Label: "base-replay", ItemID: ""})
	}
	l.baseReplayMu.Unlock()

	var proof string
	l.heavyState.Mu.Lock()
	if l.heavyState.Running {
		if l.heavyState.Wanted != "" {
			proof = l.heavyState.Wanted
		} else {
			proof = "running"
		}
	}
	l.heavyState.Mu.Unlock()
	return replays, proof
}

func (l *Loop) anyExclusiveItemActive(ctx context.Context) bool {
	if l.cfg.Store == "" {
		return false
	}
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return false
	}
	defer s.Close()
	var active bool
	_ = s.ReadTx(ctx, func(r *store.Reader) error {
		exclByID, err := readExclusiveByID(r)
		if err != nil || len(exclByID) == 0 {
			return nil
		}
		works, byRun, err := readPendingHistory(r)
		if err != nil {
			return nil
		}
		items, err := collectActiveExclusiveItems(r, l.cfg.Now().UTC(), works, byRun, exclByID, "")
		if err != nil {
			return nil
		}
		active = len(items) > 0
		return nil
	})
	return active
}

func heavyAttemptResult(out HeavyAttempt, err error) string {
	if err != nil {
		return "error"
	}
	if out.Busy {
		return "busy"
	}
	if len(out.Runs) == 0 {
		return "empty"
	}
	return out.Runs[len(out.Runs)-1].Result
}

func (l *Loop) reportHeavyRun(ctx context.Context, run HeavyRun) {
	for _, check := range run.Checks {
		if check.CarriedRedFrom != "" {
			continue
		}
		tlog.Event(ctx, tlog.DrainHeavy, tlog.Debug, "heavy.check.result", tlog.Str("tip", run.TipSHA), tlog.Str("check_id", check.CheckID), tlog.Str("result", check.Result))
	}
	l.reportf("loop: heavy run %s at %s; green base %s\n", run.Result, shortSHA(run.TipSHA), shortSHA(run.BaseSHA))
	l.recordHeavyCadenceRun(ctx, run)
	if run.Result == "green" || run.Result == "passed" {
		if len(run.TargetedChecks) == 0 {
			l.offerGreenAdvance(ctx, run.TipSHA)
		} else if green, err := heavy.Green(ctx, l.cfg.Root); err == nil && green == run.TipSHA {
			l.offerGreenAdvance(ctx, green)
		}
	}
	if disabled := disabledByRun(run); len(disabled) > 0 {
		selectors := make([]string, 0, len(disabled))
		for _, d := range disabled {
			selectors = append(selectors, d.Selector)
		}
		l.reportf("loop: heavy %s disabled tests=%s\n", shortSHA(run.TipSHA), strings.Join(selectors, ","))
	}
	if len(run.ReusedChecks) > 0 {
		l.reportf("loop: heavy %s reused checks=%s\n", shortSHA(run.TipSHA), strings.Join(run.ReusedChecks, ","))
	}
	reused, executed := run.ReuseCounts()
	l.reportf("loop: heavy %s checks reused=%d executed=%d\n", shortSHA(run.TipSHA), reused, executed)
	landings, countErr := heavy.Landings(ctx, l.cfg.Root, l.cfg.Store, run.BaseSHA, run.TipSHA)
	if countErr != nil {
		l.reportf("loop: landings per heavy run=unavailable: %v\n", countErr)
		l.recordSideDutyFailure(ctx, "heavy-landing-count", fmt.Sprintf("heavy landing count unavailable for %s..%s: %v", shortSHA(run.BaseSHA), shortSHA(run.TipSHA), countErr))
	} else {
		l.heavyState.Mu.Lock()
		l.heavyState.LandingCounts = append(l.heavyState.LandingCounts, len(landings))
		l.heavyState.Mu.Unlock()
		l.reportf("loop: heavy %s landings per heavy run=%d\n", shortSHA(run.TipSHA), len(landings))
		l.clearSideDutyFailure(ctx, "heavy-landing-count")
	}
	tiers, _ := heavy.ReadCheckTiers(l.cfg.Root)
	for _, check := range run.Checks {
		if check.CarriedRedFrom != "" {
			l.reportf("loop: heavy %s remains unproved at %s (red evidence from %s)\n", check.CheckID, shortSHA(run.TipSHA), shortSHA(check.CarriedRedFrom))
			continue
		}
		if check.OverBudgetMS > 0 {
			l.reportf("loop: heavy %s over budget: measured %d ms, declared %d ms; keeps %s verdict\n", check.CheckID, check.DurationMS, check.BudgetMS, check.Result)
		}
		classified := classifyCheckFromContext(ctx, checkresult.Observation{Check: check.CheckID, Source: checkresult.HeavyCheckWord, Word: check.Result})
		if classified.Outcome == checkresult.Fail {
			tier := heavy.ResolveCheckTier(tiers, check)
			l.reportf("loop: heavy %s (tier %s) failed at %s; %s\n", check.CheckID, tier, shortSHA(run.TipSHA), check.Detail)
		}
		if classified.Outcome == checkresult.Unavailable {
			l.reportf("loop: heavy %s %s; %s\n", check.CheckID, classified.Detail, check.Detail)
		}
	}
}

func (l *Loop) populateHeavyRunCheckTiers(run *HeavyRun) {
	if run == nil || len(run.Checks) == 0 {
		return
	}
	tiers, _ := heavy.ReadCheckTiers(l.cfg.Root)
	for i := range run.Checks {
		if run.Checks[i].Tier == "" && (run.Checks[i].FirstRedLanding != "" ||
			classifyCheck(checkresult.Observation{Check: run.Checks[i].CheckID, Source: checkresult.HeavyCheckWord, Word: run.Checks[i].Result}).Outcome == checkresult.Fail) {
			run.Checks[i].Tier = heavy.ResolveCheckTier(tiers, run.Checks[i])
		}
	}
}

func (l *Loop) repairHeavyRun(ctx context.Context, run HeavyRun) error {
	// Ordinary after-merge proofs are incident evidence for the landed trunk.
	// They do not rewrite the trunk or create repair items. Decoupled cadence
	// mode is the explicit repair path and remains allowed to file repairs.
	if l != nil && l.gatePolicy.LandingStrategy == "after-merge" && !l.decoupleHeavyFailures(ctx) {
		return nil
	}
	checks := make([]HeavyCheck, 0, len(run.Checks))
	for _, check := range run.Checks {
		if check.CarriedRedFrom == "" && classifyCheckFromContext(ctx, checkresult.Observation{Check: check.CheckID, Source: checkresult.HeavyCheckWord, Word: check.Result}).Outcome == checkresult.Fail {
			checks = append(checks, check)
		}
	}
	if len(checks) == 0 {
		tlog.Event(ctx, tlog.DrainHeavy, tlog.Debug, "heavy.repair.skip", tlog.Str("tip", run.TipSHA), tlog.Str("reason", "no-failed-checks"))
		return nil
	}
	tlog.Event(ctx, tlog.DrainHeavy, tlog.Debug, "heavy.repair.trigger", tlog.Str("tip", run.TipSHA), tlog.Int("failed_checks", len(checks)))
	if run.RepairReproof || len(run.TargetedChecks) > 0 || l.cfg.Store == "" {
		return nil
	}
	current, err := l.revParse(ctx, l.cfg.Root, l.trunkRef()+"^{commit}")
	if err != nil || current != run.TipSHA {
		return err
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	at := l.nowTimeUTC()
	if err := l.writeTx(ctx, s, func(tx *store.Tx) error {
		for _, check := range checks {
			if err := admitHeavyCheck(tx, run.TipSHA, check.CheckID, "", at); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if l.decoupleHeavyFailures(ctx) {
		remaining, err := l.linkMatchingOpenFixers(ctx, current, checks)
		if err != nil {
			return err
		}
		if err := l.fileBestEffortHeavyRepairs(ctx, current, remaining); err != nil {
			return err
		}
	} else if err := l.fixHeavyChecks(ctx, current, checks); err != nil {
		return err
	}
	return l.writeTx(ctx, s, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE recovery_episodes SET state='failed',outcome='no-fixer',failed_requirement=substr(slot,?),updated_at=?
 WHERE cause='heavy-repair' AND item_id=? AND state='admitting' AND consumed_at=0`, len(heavyCheckSlotPrefix)+1, at.UnixMilli(), current)
		return err
	})
}

func (l *Loop) fixHeavyChecks(ctx context.Context, sha string, checks []HeavyCheck) error {
	remaining, err := l.linkMatchingOpenFixers(ctx, sha, checks)
	if err != nil {
		return err
	}
	if len(remaining) == 0 {
		return nil
	}
	checks, err = l.checksStillRedAtTip(ctx, sha, remaining)
	if err != nil {
		return err
	}
	if len(checks) == 0 {
		return nil
	}
	green, err := heavyGreen(ctx, l.cfg.Root)
	if err != nil {
		return err
	}
	tip, err := heavyGitOutput(ctx, l.cfg.Root, "rev-parse", l.trunkRef())
	if err != nil {
		return err
	}
	readCheckLog := func(check HeavyCheck) string {
		for _, ref := range []string{check.LogRef, check.LogPath, l.heavyLog(tip, check.CheckID)} {
			if ref == "" {
				continue
			}
			p := ref
			if !filepath.IsAbs(p) && l.cfg.Root != "" {
				if _, statErr := os.Stat(p); statErr != nil {
					p = filepath.Join(l.cfg.Root, p)
				}
			}
			if raw, readErr := os.ReadFile(p); readErr == nil && strings.TrimSpace(string(raw)) != "" {
				return string(raw)
			}
		}
		return ""
	}
	byID := make(map[string]HeavyCheck, len(checks))
	var inputs []fixer.FailureInput
	for _, check := range checks {
		logText := readCheckLog(check)
		if _, ok := fixer.ExtractFailingLine(logText, check.Detail, ""); !ok {
			l.recordUnextractableRedAlarm(ctx, sha, check.CheckID)
			continue
		}
		byID[check.CheckID] = check
		inputs = append(inputs, fixer.FailureInput{
			CheckID: check.CheckID,
			LogText: logText,
			Detail:  check.Detail,
		})
	}
	scopes := fixer.GroupFailureScopes(inputs)
	if len(scopes) == 0 {
		return nil
	}
	paths, err := l.rangePaths(ctx, green, tip)
	if err != nil {
		return err
	}
	// The job names the landings since the last pass, as the disabled-test job does
	// (design D-TPF7): an unpinnable failure has no culprit, so these are the suspects.
	landingsNote := mechanicjob.LandingsNote(green, sha, l.landingsSince(ctx, green, sha))
	// One failure scope may share a fixer. Coalesced checks share the tip even
	// when their individual first-red landings differ; distinct scopes stay parallel.
	notes := []string{}
	detail := []string{}
	for _, sc := range scopes {
		for _, id := range sc.Checks {
			check := byID[id]
			if check.FirstRedLanding == "" && strings.TrimSpace(check.Detail) != "" {
				notes = append(notes, "No landing is named for "+check.CheckID+" ("+heavyBrief(check.Detail)+"); start from the tip and run the check there")
			} else if strings.HasPrefix(check.CheckID, goTestPrefix) && check.Detail != "" {
				notes = append(notes, check.CheckID+": "+check.Detail)
			}
			if check.LogPath != "" {
				notes = append(notes, "Full output of "+check.CheckID+" is in "+check.LogPath+"; its failing lines and end: "+heavyBrief(legacyLogTail(check.LogPath)))
			}
			if check.RevertRefused != "" {
				notes = append(notes, "Automatic revert of "+shortSHA(check.FirstRedLanding)+" for "+check.CheckID+" was not possible: "+heavyBrief(check.RevertRefused))
			}
			if check.FirstRedLanding == "" && strings.TrimSpace(check.Detail) != "" {
				detail = append(detail, check.Detail)
			}
		}
	}
	notes = append(notes, landingsNote)
	for _, sc := range scopes {
		group := make([]HeavyCheck, 0, len(sc.Checks))
		groupChecks := make([]string, 0, len(sc.Checks))
		groupWatches := map[string][]string{}
		for _, id := range sc.Checks {
			check := byID[id]
			group = append(group, check)
			groupChecks = append(groupChecks, id)
			groupWatches[id] = check.Reads
		}
		culprit := sha
		if len(group) == 1 && fixer.IsNamedGoTestSelector(group[0].CheckID) {
			if first := strings.TrimSpace(group[0].FirstRedLanding); first != "" {
				culprit = first
			}
		}
		culpritID := fixer.ScopedTrunkFixerID(culprit, sc.Key, len(scopes))
		fileCtx := context.WithValue(ctx, heavyCheckAdmissionTipKey{}, sha)
		if _, err := l.fileSingleScopedFixer(fileCtx, culpritID, "", culprit, groupChecks, groupChecks, GateOutcome{
			SuspectPaths: paths,
			CheckWatches: groupWatches,
			RepairDetail: strings.Join(detail, "; "),
			CheckLogs:    l.heavyCheckLogs(tip, group),
		}, strings.Join(notes, ". "), ""); err != nil {
			return err
		}
	}
	return nil
}

func (l *Loop) recordLandedRepairWatermarks(ctx context.Context, candidate Candidate, commit string) error {
	if l.cfg.Root == "" || commit == "" || candidate.BaseRef != "" ||
		(!IsTrunkFixer(candidate.ItemID) && !IsHeavyRepairItem(candidate.ItemID)) {
		return nil
	}
	if restricted, err := l.heavyCheckProofRestricted(ctx, commit, candidate.ItemID); err != nil || restricted {
		return err
	}
	proof := l.loadFixerPhase1(candidate)
	if proof == nil {
		return nil
	}
	var ids []string
	var checks []HeavyCheck
	for _, check := range proof.checks {
		id := check["check_id"]
		receipt := HeavyCheck{CheckID: id, Result: check["result"], Detail: check["detail"]}
		if id == "" ||
			checkresult.Classify(checkresult.Observation{Check: id, Source: checkresult.HeavyCheckWord, Word: receipt.Result}).Outcome != checkresult.Pass ||
			(fixer.IsNamedGoTestSelector(id) && !heavyrun.ValidNamedSelectorPass(receipt)) {
			continue
		}
		ids = append(ids, id)
		checks = append(checks, receipt)
	}
	if len(checks) == 0 {
		return nil
	}
	tlog.Event(ctx, tlog.DrainHeavy, tlog.Debug, "heavy.watermark.advance", tlog.Str("commit", commit), tlog.Int("checks", len(checks)))
	// Landing may apply the gated change on a newer trunk. The targeted judge
	// did not prove that different tree.
	tree, err := l.revParse(ctx, l.cfg.Root, candidate.HeadSHA+"^{tree}")
	if err != nil {
		return err
	}
	landedTree, err := l.revParse(ctx, l.cfg.Root, commit+"^{tree}")
	if err != nil || landedTree != tree {
		return err
	}
	if l.gatePolicy.LandingStrategy != "after-merge" {
		l.recordTypedWatermarkProofAndDerive(ctx, commit, checks)
		return nil
	}
	hold, err := l.acquireHeavySettlementLock(ctx)
	if err != nil {
		return err
	}
	defer hold.Close()
	runner := HeavyRunner{Root: l.cfg.Root, Trunk: l.trunkRef(), Store: l.cfg.Store, Lock: hold, Now: l.cfg.Now}
	var named, aggregate []HeavyCheck
	for _, check := range checks {
		if fixer.IsNamedGoTestSelector(check.CheckID) {
			named = append(named, check)
		} else {
			aggregate = append(aggregate, check)
		}
	}
	if len(aggregate) > 0 {
		if err := runner.RecordCheckWatermarks(ctx, commit, aggregate); err != nil {
			return err
		}
	}
	if len(named) > 0 {
		derived, err := runner.RecordCheckProofAndDerive(ctx, commit, named)
		if err != nil {
			return err
		}
		l.reportWatermarkDerivedGreen(ctx, commit, derived)
	}
	l.reportClearedRepairWatermarks(ctx, commit, ids)
	return nil
}

func (l *Loop) recordRevertWatermarkProof(ctx context.Context, commit string, ids []string) {
	l.recordWatermarkProofAndDerive(ctx, commit, ids)
}

func (l *Loop) recordWatermarkProofAndDerive(ctx context.Context, commit string, ids []string) {
	checks := make([]HeavyCheck, 0, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		// A resolved fixer can name tests that disappeared or were skipped.
		// Only a typed exact judgment can prove a named selector.
		if id != "" && !fixer.IsNamedGoTestSelector(id) {
			checks = append(checks, HeavyCheck{CheckID: id, Result: "pass"})
		}
	}
	if len(ids) != 0 && len(checks) == 0 {
		return
	}
	l.recordTypedWatermarkProofAndDerive(ctx, commit, checks)
}

func (l *Loop) recordTypedWatermarkProofAndDerive(ctx context.Context, commit string, checks []HeavyCheck) {
	if l.cfg.Root == "" || commit == "" {
		return
	}
	hold, busy, err := acquireLoopLock(ctx, l.cfg.Root)
	if err != nil || busy || hold == nil {
		return
	}
	defer hold.Close()
	if restricted, readErr := l.heavyCheckProofRestricted(ctx, commit, ""); readErr != nil || restricted {
		if readErr != nil {
			l.reportf("loop: reading heavy obligations: %v\n", readErr)
		}
		return
	}
	derived, err := (HeavyRunner{
		Root:  l.cfg.Root,
		Trunk: l.trunkRef(),
		Store: l.cfg.Store,
		Lock:  hold,
		Now:   l.cfg.Now,
	}).RecordCheckProofAndDerive(ctx, commit, checks)
	if err != nil {
		l.reportf("loop: recording proved check watermarks at %s: %v\n", shortSHA(commit), err)
		return
	}
	l.reportPassedRepairWatermarks(ctx, commit, checks)
	l.reportWatermarkDerivedGreen(ctx, commit, derived)
}

func (l *Loop) reportWatermarkDerivedGreen(ctx context.Context, commit, derived string) {
	if derived != "" {
		l.clearHeavyFaultForCanonicalGreen(ctx, derived)
		if l.cfg.Store != "" {
			trunkSHA, _ := l.revParse(ctx, l.cfg.Root, l.trunkRef())
			if err := appendJudgment(ctx, l.cfg.Store, HeavyProgressKind, "trunk", "main", HeavyProgressFact{
				TipSHA: derived, Phase: "ended", Outcome: "green", TrunkSHA: trunkSHA,
			}, l.nowTimeUTC()); err != nil {
				l.reportf("loop: recording watermark-derived green proof at %s: %v\n", shortSHA(commit), err)
			}
			l.recordTrunkProofState(ctx, derived, trunkproof.StateProved)
		}
		if l.notifyEnabled() && l.cfg.Store != "" {
			_ = notify.Publish(l.cfg.Store, notify.Frame{
				Topic: notify.TopicProofGreen,
				AtMS:  l.nowTimeUTC().UnixMilli(),
			})
		}
	}
}

// clearHeavyFaultForCanonicalGreen closes an open runner fault only after the canonical
// watermark says the current trunk tip is green. This also covers a green assembled by
// named-selector settlement, which has no ordinary full-run completion to close the fault.
func (l *Loop) clearHeavyFaultForCanonicalGreen(ctx context.Context, affectedTip string) {
	if l.cfg.Store == "" || affectedTip == "" || !l.heavyFaultOpen(ctx) {
		return
	}
	health, err := heavy.ReadTrunkHealth(ctx, l.cfg.Root, l.cfg.Store, l.trunkRef())
	if err != nil || !health.Green || health.TipSHA != affectedTip || health.GreenSHA != affectedTip {
		return
	}
	if err := appendJudgment(ctx, l.cfg.Store, alarms.HeavyFaultClearedKind, "trunk", "main",
		map[string]string{"tip_sha": affectedTip, "reason": "canonical trunk health is green"}, l.nowTimeUTC()); err != nil {
		l.reportf("loop: recording cleared heavy fault at %s: %v\\n", shortSHA(affectedTip), err)
	}
}

func (l *Loop) reportClearedRepairWatermarks(ctx context.Context, commit string, ids []string) {
	if l.cfg.Store != "" {
		payload := map[string]any{
			"commit":          commit,
			"repaired_checks": storelog.ToRepairedChecks(ids),
		}
		if err := appendJudgment(ctx, l.cfg.Store, repairWatermarkClearedKind, "trunk", "main", payload, l.nowTimeUTC()); err != nil {
			l.reportf("loop: recording cleared repair watermarks at %s: %v\n", shortSHA(commit), err)
		}
	}
}

// reportPassedRepairWatermarks reports the checks that passed in a settled
// proof at commit, so a check recovered by a scheduled proof clears the repair
// alert keyed on repaired_checks. It reports nothing when no check passed.
func (l *Loop) reportPassedRepairWatermarks(ctx context.Context, commit string, checks []HeavyCheck) {
	if ids := passedHeavyCheckIDs(ctx, checks); len(ids) > 0 {
		l.reportClearedRepairWatermarks(ctx, commit, ids)
	}
}

// passedHeavyCheckIDs returns the IDs of the checks whose recorded result classifies as a pass.
func passedHeavyCheckIDs(ctx context.Context, checks []HeavyCheck) []string {
	ids := []string{}
	for _, check := range checks {
		if classifyCheckFromContext(ctx, checkresult.Observation{Check: check.CheckID, Source: checkresult.HeavyCheckWord, Word: check.Result}).Outcome == checkresult.Pass {
			ids = append(ids, check.CheckID)
		}
	}
	return ids
}

func (l *Loop) recordFixerItemsWithLock(ctx context.Context, hold *heavyrun.LoopLock, sha string, checks []HeavyCheck) {
	if l.cfg.Root == "" || hold == nil || len(checks) == 0 {
		return
	}
	fixerID, err := l.openFixerForLanding(ctx, sha)
	if err != nil || fixerID == "" {
		return
	}
	_ = (HeavyRunner{Root: l.cfg.Root, Store: l.cfg.Store, Lock: hold, Now: l.cfg.Now}).RecordFixerItems(ctx, fixerID, checks)
}

func (l *Loop) heavyInFlight() bool {
	l.heavyState.Mu.Lock()
	defer l.heavyState.Mu.Unlock()
	return l.heavyState.Running
}

// heavyCheckLogs binds the proof's evidence to the same IDs used for recovery.
// Some judges return output inline instead of writing a log file.
func (l *Loop) heavyCheckLogs(tip string, checks []HeavyCheck) map[string]string {
	logs := map[string]string{}
	for _, check := range checks {
		for _, ref := range []string{check.LogRef, check.LogPath} {
			if ref != "" && !filepath.IsAbs(ref) && legacyKeptLog(ref, "fail") == "" {
				ref = filepath.Join(l.cfg.Root, ref)
			}
			if legacyKeptLog(ref, "fail") != "" {
				logs[check.CheckID] = ref
				break
			}
		}
		if logs[check.CheckID] != "" {
			continue
		}
		if ref := l.heavyLog(tip, check.CheckID); ref != "" {
			logs[check.CheckID] = ref
			continue
		}
		if l.cfg.LaneRoot == "" || strings.TrimSpace(check.Detail) == "" {
			continue
		}
		dir := filepath.Join(l.cfg.LaneRoot, ".rolling", "logs", tip)
		err := os.MkdirAll(dir, 0755)
		if err == nil {
			var file *os.File
			file, err = os.CreateTemp(dir, "detail-*.log")
			if err == nil {
				_, err = file.WriteString(check.Detail)
				if closeErr := file.Close(); err == nil {
					err = closeErr
				}
				if err == nil {
					logs[check.CheckID] = file.Name()
				} else {
					_ = os.Remove(file.Name())
				}
			}
		}
		if err != nil {
			l.reportf("loop: could not keep heavy output for %s: %v\n", check.CheckID, err)
			l.recordSideDutyFailure(context.Background(), "heavy-log", fmt.Sprintf("could not keep heavy output for %s: %v", check.CheckID, err))
		}
	}
	return logs
}

func (l *Loop) nowTimeUTC() time.Time {
	if l.cfg.Now != nil {
		return l.cfg.Now().UTC()
	}
	return time.Now().UTC()
}

func (l *Loop) recordUnrecordedTrunkCommit(ctx context.Context, commit string) {
	if l.cfg.Store == "" || commit == "" {
		return
	}
	s, err := store.Open(ctx, l.cfg.Store, false)
	if err != nil {
		l.reportf("loop: could not record unrecorded trunk commit %s: %v\n", shortSHA(commit), err)
		return
	}
	defer s.Close()
	recorded := false
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		var seen int
		err := tx.Reader().QueryRow(`SELECT 1 FROM events
WHERE kind = ?
 AND json_extract(payload, '$.commit') = ?
LIMIT 1`, alarms.UnrecordedTrunkCommitKind, commit).Scan(&seen)
		if err == nil {
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		payload, err := json.Marshal(map[string]any{"commit": commit})
		if err != nil {
			return err
		}
		id := "trunk"
		_, err = tx.Append(event.Event{
			Kind:       alarms.UnrecordedTrunkCommitKind,
			ObjectType: "trunk",
			ObjectID:   &id,
			At:         l.nowTimeUTC(),
			Payload:    payload,
		})
		if err == nil {
			recorded = true
		}
		return err
	}); err != nil {
		l.reportf("loop: could not record unrecorded trunk commit %s: %v\n", shortSHA(commit), err)
		return
	}
	if recorded {
		l.reportf("loop: recorded hand-made trunk commit %s (no landing record)\n", commit)
	}
}

func (l *Loop) unrecordedTrunkCommits(ctx context.Context, base, tip string) ([]string, error) {
	if l.cfg.Store == "" || base == "" || tip == "" || base == tip {
		return nil, nil
	}
	raw, err := rawGit(ctx, l.cfg.Root, nil, "rev-list", "--first-parent", "--reverse", base+".."+tip)
	if err != nil {
		return nil, err
	}
	runner := HeavyRunner{Root: l.cfg.Root, Store: l.cfg.Store}
	var unrecorded []string
	for _, sha := range strings.Fields(raw) {
		has, err := runner.HasLandingRecord(ctx, sha)
		if err != nil {
			return nil, err
		}
		if !has {
			unrecorded = append(unrecorded, sha)
		}
	}
	return unrecorded, nil
}

type detachedHeavyHandle struct {
	dir     string
	face    heavyrun.HeavyProofFace
	preDone *heavyrun.HeavyProofDone
}

func processStepsHeavyCallbacks() heavyrun.HeavyProofCallbacks {
	return heavyrun.HeavyProofCallbacks{
		MakeJudge: func(spec heavyrun.HeavyProofSpec) (func(context.Context, string, string) ([]HeavyCheck, error), error) {
			ps := &ProcessSteps{
				Root:                   spec.Root,
				LaneRoot:               spec.LaneRoot,
				Store:                  spec.Store,
				HeavyGateBin:           spec.HeavyGateBin,
				RollingProgram:         spec.RollingProgram,
				ReplayProgram:          spec.ReplayProgram,
				GateProgram:            spec.GateProgram,
				selfExe:                spec.SelfExe,
				heavyLogSampleInterval: time.Duration(spec.HeavyLogSampleIntervalMS) * time.Millisecond,
			}
			return ps.JudgeHeavy, nil
		},
		MakeSplitGoSuite: func(spec heavyrun.HeavyProofSpec) func(context.Context, string, string, HeavyCheck) []HeavyCheck {
			return func(sctx context.Context, dir, id string, suite HeavyCheck) []HeavyCheck {
				return gatespans.DeclarationGoSuiteFailures(sctx, spec.LaneRoot, dir, id, gatespans.HeavyDeclaration{}, suite)
			}
		},
		WithWorktreeRegistryLock: withWorktreeRegistryLock,
		UnlockRegisteredWorktree: unlockRegisteredWorktree,
	}
}

func (l *Loop) runDetachedHeavyLoop(heavyCtx context.Context, procSteps *ProcessSteps, tip string, onlyRedChecks []string) {
	for {
		l.heavyState.Mu.Lock()
		requested := l.heavyState.Wanted
		l.heavyState.Mu.Unlock()

		reproofTip, _ := heavyCtx.Value(repairReproofTipKey{}).(string)
		if len(onlyRedChecks) != 0 || reproofTip != "" {
			requested = tip
		}
		handle, attached, err := l.startOrAttachDetachedHeavyProof(heavyCtx, procSteps, requested, onlyRedChecks)
		var done heavyrun.HeavyProofDone
		if err == nil {
			if !attached {
				purpose := "periodic-discovery"
				if len(onlyRedChecks) > 0 {
					purpose = "aggregate-reproof"
				}
				tlog.Event(heavyCtx, tlog.DrainHeavy, tlog.Info, "heavy.dispatch",
					tlog.Str("purpose", purpose),
					tlog.Str("tip", requested),
					tlog.Bool("detached", true),
					tlog.Int("selector_count", 0),
					tlog.Str("selectors", ""),
					tlog.Str("only_red_checks", strings.Join(onlyRedChecks, ",")),
				)
			}
			done, err = l.awaitDetachedHeavyProof(heavyCtx, procSteps, handle)
		}
		if err == nil {
			err = l.settleDetachedHeavyProof(heavyCtx, handle.dir, done)
			runResult := "none"
			if len(done.Attempt.Runs) > 0 {
				runResult = done.Attempt.Runs[len(done.Attempt.Runs)-1].Result
			}
			tlog.Event(heavyCtx, tlog.DrainHeavy, tlog.Info, "heavy.settled",
				tlog.Str("tip", requested),
				tlog.Bool("detached", true),
				tlog.Int("run_count", len(done.Attempt.Runs)),
				tlog.Str("result", runResult),
				tlog.Bool("interrupted", done.Interrupted),
			)
		}
		if err == nil && len(done.Attempt.Runs) > 0 {
			run := done.Attempt.Runs[len(done.Attempt.Runs)-1]
			if run.Result == "unknown" {
				err = Externalf("%s", heavyUnknownDetail(run))
			}
		}
		if err != nil {
			if heavyrun.IsHeavyCancelled(err) || heavyCtx.Err() != nil || errors.Is(err, errRestartPending) {
				if reason := heavyrun.HeavyCancelReason(heavyCtx, err); reason != "" {
					l.reportf("loop: heavy proof cancelled: %s\n", reason)
				}
			} else {
				l.reportf("loop: heavy runner fault: %v\n", err)
				pendingTip := requested
				if done.Attempt.PendingTip != "" {
					pendingTip = done.Attempt.PendingTip
				}
				if pendingTip == "" {
					pendingTip = "unknown"
				}
				if eventErr := l.recordHeavyFault(heavyCtx, pendingTip, err); eventErr != nil {
					l.reportf("loop: recording heavy runner fault: %v\n", eventErr)
				}
			}
		}

		superseded := heavyrun.IsHeavySuperseded(err) || heavyrun.IsHeavySupersededReason(done.CancelReason)
		proofSucceeded := err == nil && !done.Attempt.Busy && done.Error == "" && !done.Interrupted
		// Resolve the trunk tip before taking heavyState.Mu: rev-parse runs a subprocess and
		// must not block the claim and retry paths that share the mutex.
		mayRecheckTip := reproofTip == "" && len(onlyRedChecks) == 0 && heavyCtx.Err() == nil && !l.isRestartReplaced() && (proofSucceeded || superseded)
		var newest string
		var tipErr error
		if mayRecheckTip {
			newest, tipErr = heavy.GitOutput(heavyCtx, l.cfg.Root, "rev-parse", l.trunkRef()+"^{commit}")
		}

		l.heavyState.Mu.Lock()
		attempted := l.heavyState.Wanted
		if len(done.Attempt.Runs) > 0 {
			attempted = done.Attempt.Runs[len(done.Attempt.Runs)-1].TipSHA
		}
		if proofSucceeded && (len(onlyRedChecks) == 0 || len(done.Attempt.Runs) > 0) {
			l.heavyState.Attempted = attempted
		}
		if mayRecheckTip {
			needMore := superseded || (l.heavyState.Wanted != requested && l.heavyState.Wanted != attempted) || (tipErr == nil && newest != "" && newest != attempted)
			if needMore {
				checkTip := newest
				if checkTip == "" {
					checkTip = l.heavyState.Wanted
				}
				l.heavyState.Mu.Unlock()
				due, reason := l.heavyCadenceDue(heavyCtx, checkTip)
				if namedRecoveryOwnsHeavyAdmission(reason) || !due && (!superseded || reason == heavycadence.RedChecksUnproved) && !l.claimDeferredBypass(heavyCtx, checkTip) {
					l.heavyState.Mu.Lock()
					l.heavyState.Running = false
					l.activity.generation.Add(1)
					l.heavyState.Mu.Unlock()
					return
				}
				if stop, stopErr := l.restartStopsNextHeavyProof(heavyCtx); stopErr == nil && stop {
					l.heavyState.Mu.Lock()
					l.heavyState.Running = false
					l.activity.generation.Add(1)
					l.heavyState.Mu.Unlock()
					return
				}
				continue
			}
		}
		l.heavyState.Running = false
		l.activity.generation.Add(1)
		l.heavyState.Mu.Unlock()
		return
	}
}

func (l *Loop) startOrAttachDetachedHeavyProof(ctx context.Context, procSteps *ProcessSteps, requested string, onlyRedChecks []string) (detachedHeavyHandle, bool, error) {
	dir, err := heavyrun.HeavyDirectory(ctx, l.cfg.Root)
	if err != nil {
		return detachedHeavyHandle{}, false, err
	}
	if d, ok := heavyrun.ReadHeavyProofDone(dir); ok {
		return detachedHeavyHandle{dir: dir, preDone: &d}, true, nil
	}
	if f, ok := heavyrun.ReadHeavyProofFace(dir); ok && heavyrun.HeavyProofRunning(f) {
		return detachedHeavyHandle{dir: dir, face: f}, true, nil
	}
	if !l.heavyProofMayStart(ctx) {
		return detachedHeavyHandle{}, false, errRestartPending
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return detachedHeavyHandle{}, false, Externalf("creating heavy directory %s: %v", dir, err)
	}
	for _, name := range []string{
		heavyrun.HeavyAttemptFaceFile,
		heavyrun.HeavyAttemptDoneFile,
		heavyrun.HeavyAttemptSpecFile,
	} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !os.IsNotExist(err) {
			return detachedHeavyHandle{}, false, Externalf("clearing stale heavy state %s: %v", name, err)
		}
	}
	ownerPID, ownerStartTicks, err := heavyrun.HeavySupervisorIdentity()
	if err != nil {
		return detachedHeavyHandle{}, false, Externalf("reading loop process identity: %v", err)
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return detachedHeavyHandle{}, false, Externalf("resolving heavy proof dir %s: %v", dir, err)
	}
	dir = absDir
	absRoot, err := filepath.Abs(l.cfg.Root)
	if err != nil {
		return detachedHeavyHandle{}, false, Externalf("resolving root %s: %v", l.cfg.Root, err)
	}
	absStore := l.cfg.Store
	if absStore != "" {
		if p, err := filepath.Abs(absStore); err == nil {
			absStore = p
		}
	}
	absLaneRoot := l.cfg.LaneRoot
	if absLaneRoot != "" {
		if p, err := filepath.Abs(absLaneRoot); err == nil {
			absLaneRoot = p
		}
	}
	reproofTip, _ := ctx.Value(repairReproofTipKey{}).(string)
	spec := heavyrun.HeavyProofSpec{
		Root:                     absRoot,
		Work:                     filepath.Join(absLaneRoot, ".rolling", "worktree"),
		Trunk:                    l.trunkRef(),
		Store:                    absStore,
		LaneRoot:                 absLaneRoot,
		RequestedTip:             requested,
		OnlyRedChecks:            onlyRedChecks,
		RepairReproof:            reproofTip != "" && reproofTip == requested,
		ReuseRed:                 l.heavyState.ReuseRed,
		NoSupersedeOrdinary:      l.decoupleHeavyFailures(ctx),
		OwnerPID:                 ownerPID,
		OwnerStartTicks:          ownerStartTicks,
		HeavyGateBin:             procSteps.HeavyGateBin,
		RollingProgram:           procSteps.RollingProgram,
		ReplayProgram:            procSteps.ReplayProgram,
		GateProgram:              procSteps.GateProgram,
		SelfExe:                  procSteps.selfExe,
		HeavyLogSampleIntervalMS: procSteps.heavyLogSampleInterval.Milliseconds(),
		Dir:                      dir,
		FaceFile:                 filepath.Join(dir, heavyrun.HeavyAttemptFaceFile),
		DoneFile:                 filepath.Join(dir, heavyrun.HeavyAttemptDoneFile),
	}
	if target, ok := procSteps.priority.NiceTarget(ProcessClassProof); ok {
		spec.NiceTarget = &target
	}
	if err := heavyrun.PublishHeavyJSON(dir, heavyrun.HeavyAttemptSpecFile, spec); err != nil {
		return detachedHeavyHandle{}, false, Externalf("writing heavy proof spec: %v", err)
	}
	specPath := filepath.Join(dir, heavyrun.HeavyAttemptSpecFile)
	self, err := os.Executable()
	if err != nil {
		return detachedHeavyHandle{}, false, Externalf("locating executable for heavy proof supervisor: %v", err)
	}
	readyR, readyW, err := os.Pipe()
	if err != nil {
		return detachedHeavyHandle{}, false, Externalf("creating heavy proof readiness pipe: %v", err)
	}
	cmd := exec.Command(self, "--tillr-heavy-proof", specPath)
	subprocenv.Tool(nil).Apply(cmd)
	cmd.Dir = absRoot
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if procSteps.priority.Mechanism() == "cgroup" {
		if err := procSteps.priority.ApplyToCmd(cmd, ProcessClassProof, procSteps.selfExe); err != nil {
			_ = readyW.Close()
			_ = readyR.Close()
			return detachedHeavyHandle{}, false, err
		}
	}
	cmd.ExtraFiles = []*os.File{readyW}
	// The barrier covers only this admitted cmd.Start: a restart armed before it refuses
	// the start, and an admitted start completes before any replacement can take the barrier.
	unlockStart, admitErr := l.admitHeavyProofStart(ctx)
	if admitErr != nil {
		_ = readyW.Close()
		_ = readyR.Close()
		return detachedHeavyHandle{}, false, admitErr
	}
	startErr := cmd.Start()
	unlockStart()
	if startErr != nil {
		_ = readyW.Close()
		_ = readyR.Close()
		return detachedHeavyHandle{}, false, Externalf("starting heavy proof supervisor: %v", startErr)
	}
	_ = readyW.Close()
	go func() { _ = cmd.Wait() }()

	var buf [1]byte
	_, _ = readyR.Read(buf[:])
	_ = readyR.Close()

	if f, ok := heavyrun.ReadHeavyProofFace(dir); ok {
		return detachedHeavyHandle{dir: dir, face: f}, false, nil
	}
	if d, ok := heavyrun.ReadHeavyProofDone(dir); ok {
		return detachedHeavyHandle{dir: dir, preDone: &d}, false, nil
	}
	return detachedHeavyHandle{}, false, Externalf("heavy proof supervisor exited before publishing live face")
}

func (l *Loop) awaitDetachedHeavyProof(ctx context.Context, _ *ProcessSteps, handle detachedHeavyHandle) (heavyrun.HeavyProofDone, error) {
	if handle.preDone != nil {
		if ctx.Err() != nil {
			if l.isRestartReplaced() {
				return heavyrun.HeavyProofDone{}, errRestartPending
			}
			return heavyrun.HeavyProofDone{}, ctx.Err()
		}
		return *handle.preDone, nil
	}
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		if l.isRestartReplaced() {
			return heavyrun.HeavyProofDone{}, errRestartPending
		}
		if d, ok := heavyrun.ReadHeavyProofDone(handle.dir); ok {
			return d, nil
		}
		if handle.face.PID > 0 && !heavyrun.HeavyProofRunning(handle.face) {
			if d, ok := heavyrun.ReadHeavyProofDone(handle.dir); ok {
				return d, nil
			}
			return heavyrun.HeavyProofDone{}, Externalf("heavy proof supervisor %d exited without writing %s", handle.face.PID, heavyrun.HeavyAttemptDoneFile)
		}
		select {
		case <-ctx.Done():
			if l.isRestartReplaced() {
				return heavyrun.HeavyProofDone{}, errRestartPending
			}
			return heavyrun.HeavyProofDone{}, ctx.Err()
		case <-ticker.C:
		}
	}
}

func (l *Loop) acquireHeavySettlementLock(ctx context.Context) (_ *heavyrun.LoopLock, err error) {
	ctx, span := tlog.Start(ctx, tlog.DrainHeavy, tlog.Debug, "acquire_settlement_lock")
	defer func() { span.End(tlogOutcome(err)) }()
	for {
		hold, busy, holdErr := acquireLoopLock(ctx, l.cfg.Root)
		if holdErr != nil {
			return nil, holdErr
		}
		if !busy {
			return hold, nil
		}
		if l.isRestartReplaced() {
			return nil, errRestartPending
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		timer := time.NewTimer(25 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			if l.isRestartReplaced() {
				return nil, errRestartPending
			}
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

func (l *Loop) settleDetachedHeavyProof(ctx context.Context, dir string, done heavyrun.HeavyProofDone) (err error) {
	ctx, span := tlog.Start(ctx, tlog.DrainHeavy, tlog.Debug, "settle_detached_proof", tlog.Int("run_count", len(done.Attempt.Runs)), tlog.Bool("interrupted", done.Interrupted), tlog.Bool("busy", done.Attempt.Busy))
	defer func() { span.End(tlogOutcome(err)) }()
	if done.Interrupted && len(done.Attempt.Runs) == 0 {
		l.clearDetachedHeavyFiles(dir)
		return heavyrun.CancelHeavyError(done.CancelReason)
	}
	if done.Attempt.Busy {
		l.clearDetachedHeavyFiles(dir)
		return nil
	}
	if done.CPUTimeMS != nil && done.CPUSource != "" {
		recordLaneCPU(context.WithoutCancel(ctx), l.cfg.Root, l.cfg.Store, LaneCPUFact{
			LaneID:       "trunk",
			Category:     CPUCategoryPostGate,
			Step:         "heavy",
			CPUTimeMS:    *done.CPUTimeMS,
			CPUSource:    done.CPUSource,
			FinishedAtMS: done.FinishedAtMS,
		})
	}
	if lockErr := l.checkRestartAdmission(ctx, false); lockErr != nil {
		// Leave heavy-attempt.done.json on disk so the post-exec image settles it.
		return lockErr
	}
	sctx := ctx

	hold, err := l.acquireHeavySettlementLock(sctx)
	if err != nil {
		return err
	}
	defer hold.Close()

	for _, sha := range done.UnrecordedCommits {
		l.recordUnrecordedTrunkCommit(sctx, sha)
	}

	var settleErr error
	for i := range done.Attempt.Runs {
		run := done.Attempt.Runs[i]
		if run.RepairReproof {
			current, curErr := l.revParse(sctx, l.cfg.Root, l.trunkRef()+"^{commit}")
			if curErr != nil {
				return curErr
			}
			if current != run.TipSHA {
				continue
			}
		} else if restricted, readErr := l.heavyCheckProofRestricted(sctx, run.TipSHA, ""); readErr != nil {
			return readErr
		} else if restricted {
			continue
		}
		if run.Result == "green" && done.Error == "" {
			base, err := heavy.Green(sctx, l.cfg.Root)
			if err != nil {
				run.Result = "unknown"
				run.Detail = err.Error()
				settleErr = err
			} else {
				current, curErr := heavy.GitOutput(sctx, l.cfg.Root, "rev-parse", l.trunkRef()+"^{commit}")
				if curErr != nil {
					settleErr = Externalf("reading %s before advancing %s: %v", l.trunkRef(), heavy.GreenRef, curErr)
					run.Result = "unknown"
					run.Detail = settleErr.Error()
				} else if onTrunk, ancErr := fixer.TrunkAncestor(sctx, l.cfg.Root, run.TipSHA, current); ancErr != nil {
					settleErr = Externalf("checking whether proved tip %s is on %s %s: %v", run.TipSHA, l.trunkRef(), current, ancErr)
					run.Result = "unknown"
					run.Detail = settleErr.Error()
				} else if !onTrunk {
					settleErr = Externalf("proved tip %s left the trunk (trunk is now %s); %s stays", run.TipSHA, current, heavy.GreenRef)
					run.Result = "unknown"
					run.Detail = settleErr.Error()
				} else {
					var derived string
					var advanced bool
					err = l.withRestartCommit(sctx, func(txCtx context.Context) error {
						runner := HeavyRunner{
							Root:          l.cfg.Root,
							RepairReproof: run.RepairReproof,
							Trunk:         l.trunkRef(),
							Store:         l.cfg.Store,
							Lock:          hold,
							Now:           l.cfg.Now,
						}
						var wmErr error
						derived, wmErr = runner.RecordCheckProofAndDerive(txCtx, run.TipSHA, run.Checks)
						if wmErr != nil {
							return wmErr
						}
						if derived == run.TipSHA {
							advanced = true
							return nil
						}
						if len(run.TargetedChecks) > 0 || run.TipSHA == base {
							return nil
						}
						// A full-run verdict cannot bypass the required watermark floor.
						required, err := heavy.ReadActiveHeavyDeclarationsAtCommit(txCtx, l.cfg.Root, current)
						if err != nil || len(required) > 0 {
							return err
						}
						if base != "" {
							if anc, ancErr := fixer.TrunkAncestor(txCtx, l.cfg.Root, base, run.TipSHA); ancErr == nil && !anc {
								return nil
							}
						}
						old := base
						if derived != "" {
							old = derived
						}
						if old == "" {
							old = strings.Repeat("0", len(run.TipSHA))
						}
						passed := passedHeavyCheckIDs(ctx, run.Checks)
						treeSHA, err := heavy.GitOutput(txCtx, l.cfg.Root, "rev-parse", run.TipSHA+"^{tree}")
						if err != nil {
							return err
						}
						proof := heavy.GreenProof{
							Commit:   run.TipSHA,
							ProvedAt: l.nowTimeUTC(),
							Passed:   passed,
							TreeSHA:  strings.TrimSpace(treeSHA),
						}
						if err := heavyrun.PublishHeavyJSON(dir, "green-"+run.TipSHA+".json", proof); err != nil {
							return err
						}
						if err := runner.AdvanceGreenRef(txCtx, run.TipSHA, old); err != nil {
							return err
						}
						if err := heavyrun.PublishHeavyJSON(dir, "green.json", proof); err != nil {
							return err
						}
						advanced = true
						return nil
					})
					if err == nil {
						l.reportPassedRepairWatermarks(sctx, run.TipSHA, run.Checks)
					}
					if err != nil {
						settleErr = Externalf("green compare-and-swap refused: %v", err)
						run.Result = "unknown"
						run.Detail = settleErr.Error()
					} else if advanced {
						if l.cfg.Store != "" {
							l.recordTrunkProofState(sctx, run.TipSHA, trunkproof.StateProved)
						}
						if l.notifyEnabled() && l.cfg.Store != "" {
							_ = notify.Publish(l.cfg.Store, notify.Frame{
								Topic: notify.TopicProofGreen,
								AtMS:  l.nowTimeUTC().UnixMilli(),
							})
						}
					}
				}
			}
		} else if run.TipSHA != "" && len(run.TargetedChecks) == 0 && !run.RepairReproof {
			if current, curErr := heavy.GitOutput(sctx, l.cfg.Root, "rev-parse", l.trunkRef()+"^{commit}"); curErr == nil {
				if onTrunk, ancErr := fixer.TrunkAncestor(sctx, l.cfg.Root, run.TipSHA, current); ancErr == nil && onTrunk {
					var derived string
					wmErr := l.withRestartCommit(sctx, func(txCtx context.Context) error {
						runner := HeavyRunner{
							Root:  l.cfg.Root,
							Trunk: l.trunkRef(),
							Store: l.cfg.Store,
							Lock:  hold,
							Now:   l.cfg.Now,
						}
						var err error
						derived, err = runner.RecordCheckProofAndDerive(txCtx, run.TipSHA, run.Checks)
						return err
					})
					if wmErr != nil {
						l.reportf("loop: settling check watermarks at %s: %v\n", shortSHA(run.TipSHA), wmErr)
					} else {
						l.reportPassedRepairWatermarks(sctx, run.TipSHA, run.Checks)
					}
					if wmErr == nil && derived != "" {
						if l.cfg.Store != "" {
							l.recordTrunkProofState(sctx, derived, trunkproof.StateProved)
						}
						if l.notifyEnabled() && l.cfg.Store != "" {
							_ = notify.Publish(l.cfg.Store, notify.Frame{
								Topic: notify.TopicProofGreen,
								AtMS:  l.nowTimeUTC().UnixMilli(),
							})
						}
					}
				}
			}
		}
		if run.Result == "failed" && l.cfg.Store != "" && run.TipSHA != "" && !l.decoupleHeavyFailures(sctx) {
			l.recordTrunkProofState(sctx, run.TipSHA, trunkproof.StateFailed)
		}
		l.populateHeavyRunCheckTiers(&run)
		if pe := heavyrun.PublishHeavy(dir, run); pe != nil && settleErr == nil {
			settleErr = pe
		}
		if done.Error == "" && settleErr == nil {
			if finishErr := l.finishHeavyCheckReproof(sctx, run); finishErr != nil {
				return finishErr
			}
		}
		l.reportHeavyRun(sctx, run)
		if run.Result != "" && run.Result != "unknown" {
			l.clearAlarmEvent(sctx, "rolling", "rolling", alarms.RollingUnknownKind, alarms.RollingUnknownClearedKind)
		}
		if disableErr := l.landDisabledTests(sctx, run); disableErr != nil && settleErr == nil {
			settleErr = disableErr
		}
		if repairErr := l.withRestartCommit(sctx, func(txCtx context.Context) error {
			return l.repairHeavyRun(txCtx, run)
		}); repairErr != nil && settleErr == nil {
			settleErr = repairErr
		}

	}
	if settleErr == nil {
		if done.Interrupted {
			settleErr = heavyrun.CancelHeavyError(done.CancelReason)
		} else if done.Error != "" {
			settleErr = errors.New(done.Error)
		}
	}
	l.clearDetachedHeavyFiles(dir)
	return settleErr
}

func (l *Loop) clearDetachedHeavyFiles(dir string) {
	for _, name := range []string{
		heavyrun.HeavyAttemptDoneFile,
		heavyrun.HeavyAttemptFaceFile,
		heavyrun.HeavyAttemptSpecFile,
	} {
		_ = os.Remove(filepath.Join(dir, name))
	}
}

func (l *Loop) reclaimDetachedHeavyProof(ctx context.Context) {
	if l.nonLanding || l.isRestartReplaced() || l.cfg.Root == "" || l.heavyInFlight() {
		return
	}
	if _, isProc := l.cfg.Steps.(*ProcessSteps); !isProc {
		return
	}
	dir, err := heavy.Directory(ctx, l.cfg.Root)
	if err != nil {
		return
	}
	if _, ok := heavyrun.ReadHeavyProofDone(dir); ok {
		_ = l.startHeavy(ctx, "")
		return
	}
	if face, ok := heavyrun.ReadHeavyProofFace(dir); ok && heavyrun.HeavyProofRunning(face) {
		_ = l.startHeavy(ctx, face.TipSHA)
	}
}

// startTrunkProofActor runs the trunk observation, landing reconciliation, and
// heavy-proof background actor outside the scheduling pass (D-SN3, Section 5.7),
// woken by trunk.moved / proof.green / resync and reconciled every
// StorePollInterval (15s default).
func (l *Loop) startTrunkProofActor(ctx context.Context, result *LoopResult) func() {
	actorCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})

	l.actors.Ensure()
	l.mu.Lock()
	l.actors.TrunkProof.Active = true
	timer := l.actors.TrunkProof.Timer
	l.mu.Unlock()

	go func() {
		defer close(done)
		defer func() {
			l.mu.Lock()
			l.actors.TrunkProof.Active = false
			l.mu.Unlock()
		}()
		wait := l.cfg.StorePollInterval
		if wait <= 0 {
			wait = DefaultFallbackPollInterval
		}
		gateland.RunLoopWithSource(actorCtx, wait, l.coordinatorFallbackTimer(timer), func() <-chan struct{} {
			return l.actors.TrunkProofWakeChan()
		}, func(fromFallback bool) {
			if actorCtx.Err() != nil || l.isRestartReplaced() {
				return
			}
			if stopped, err := l.stopRequested(actorCtx); stopped || err != nil {
				return
			}
			beforeSeq, beforeErr := l.readEventHeadSeq(actorCtx)
			if err := l.runTrunkProofStep(actorCtx, result, false); err != nil {
				l.reportActorError(actorCtx, "trunk-proof", err)
				return
			}
			if beforeErr == nil {
				if changed, err := l.hasNonTelemetryEventAfter(actorCtx, beforeSeq); err == nil && changed {
					l.signalPassWake()
				}
			}
		}, func(fromFallback bool) bool {
			// Fallback ticks still poll checkout holds and heavy-proof cadence, but
			// wakeups only enter the step when a real sweep input changed.
			return fromFallback || l.trunkProofShouldScan(actorCtx)
		})
	}()

	return func() {
		cancel()
		<-done
	}
}

// trunkSweepMarkBefore captures the trunk tip, green ref, and store head that a
// trunk housekeeping sweep is about to read. Valid is false when a read fails, so
// the caller runs the sweep without recording it.
func (l *Loop) trunkSweepMarkBefore(ctx context.Context, prev bgactors.SweepMark) (bgactors.SweepMark, bool) {
	trunk, green, ok := l.readLiveIdleRefs(ctx)
	if !ok {
		return bgactors.SweepMark{}, false
	}
	mark := bgactors.SweepMark{Trunk: trunk, Green: green, StartedAt: l.cfg.Now(), Valid: true}
	if dv, ok := l.currentIdleDataVersion(ctx); ok {
		mark.DataVersion = dv
		mark.HasDataVersion = true
		if prev.Valid && prev.HasDataVersion && prev.DataVersion == dv {
			mark.Seq = prev.Seq
			return mark, true
		}
	}
	seq, err := l.actorEventHead(ctx, trunkSweepRelevantEvent)
	if err != nil {
		return bgactors.SweepMark{}, false
	}
	mark.Seq = seq
	return mark, true
}

// trunkSweepUnchanged reports whether the trunk actor inputs recorded in prev
// still match. Timer polling is handled separately and must not reopen the
// broad housekeeping sweep merely because the last sweep is old.
func (l *Loop) trunkSweepUnchanged(prev, now bgactors.SweepMark) bool {
	if !prev.Valid || !now.Valid || prev.Trunk != now.Trunk || prev.Green != now.Green {
		return false
	}
	if !now.HasDataVersion || !prev.HasDataVersion || prev.DataVersion != now.DataVersion {
		return prev.Seq == now.Seq
	}
	return true
}

func (l *Loop) trunkProofShouldScan(ctx context.Context) bool {
	l.actors.TrunkMu.Lock()
	prev := l.actors.TrunkSweep
	l.actors.TrunkMu.Unlock()
	mark, ok := l.trunkSweepMarkBefore(ctx, prev)
	return !ok || !l.trunkSweepUnchanged(prev, mark)
}

func (l *Loop) runTrunkProofStep(ctx context.Context, result *LoopResult, startup bool) error {
	l.actors.TrunkMu.Lock()
	defer l.actors.TrunkMu.Unlock()

	mark, markOK := l.trunkSweepMarkBefore(ctx, l.actors.TrunkSweep)
	if !startup && markOK && l.trunkSweepUnchanged(l.actors.TrunkSweep, mark) {
		// Timer polling still retries checkout-hold recovery and due heavy work, but
		// unchanged refs and store inputs must not reopen the broad housekeeping sweep.
		if !l.nonLanding {
			replay, err := l.recoverPendingRemoteSyncReplay(ctx)
			if err == nil && replay != nil {
				l.afterRemoteSyncReplay(ctx, replay, result)
			}
			if err != nil {
				return err
			}
			l.maybeRecoverClearedPushHold(ctx)
			return l.pollUnchangedTrunkProof(ctx, mark, result)
		}
		return nil
	}
	if startup {
		if err := l.reconcileLandingCallsForced(ctx); err != nil {
			return err
		}
	} else if err := l.reconcileLandingCalls(ctx); err != nil {
		return err
	}
	l.actors.TrunkProof.Runs.Add(1)
	if !l.nonLanding {
		l.migrateDisabledMarkers(ctx)
		l.disableContradictedTests(ctx)
	}
	if err := l.observeTrunkCoreWorktree(ctx); err != nil {
		l.reportf("loop: could not record trunk core.worktree observation: %v\n", err)
	}
	replay, err := l.recoverPendingRemoteSyncReplay(ctx)
	if err == nil && replay != nil {
		l.afterRemoteSyncReplay(ctx, replay, result)
	}
	if err != nil {
		return err
	}
	var endObserve func()
	if !l.actorsActive() {
		endObserve = l.startPassPhase("observe_trunk")
	}
	_, observeErr := l.observeTrunk(ctx, "")
	if endObserve != nil {
		endObserve()
	}
	if observeErr != nil {
		return observeErr
	}
	if err := l.reconcileRewrittenLandings(ctx); err != nil {
		return err
	}
	var mainSHA string
	if !l.nonLanding {
		tip, err := l.revParse(ctx, l.cfg.Root, l.trunkRef())
		if err != nil {
			return err
		}
		mainSHA = tip
		if l.gatePolicy.LandingStrategy == "after-merge" {
			l.offerStartupGreen(ctx)
			if err := l.maybeRolling(ctx, mainSHA, false, result); err != nil {
				return err
			}
		}
		if err := l.closeStaleRemoteSyncItems(ctx); err != nil {
			return err
		}
		l.maybeRecoverClearedPushHold(ctx)
		if !startup && l.gatePolicy.LandingStrategy != "after-merge" {
			if err := l.maybeRolling(ctx, mainSHA, false, result); err != nil {
				return err
			}
		}
		if err := l.resolveProvedFixers(ctx); err != nil {
			return err
		}
		if err := l.cancelStaleQueuedFixers(ctx); err != nil {
			return err
		}
		if err := l.cancelStaleQueuedHeavyRepairs(ctx); err != nil {
			return err
		}
		if err := l.clearProvedItemFaults(ctx); err != nil {
			return err
		}
		if err := l.settleResolvedFixerRuns(ctx); err != nil {
			return err
		}
		if mainSHA != "" && mainSHA != l.trunkState.LastLandedTip() {
			l.checkActiveGatesOnTrunkMove(ctx, mainSHA)
		}
		if err := l.releaseTrunkAcquittals(ctx); err != nil {
			return err
		}
		if err := l.releaseChangedCandidateGateFaults(ctx); err != nil {
			return err
		}
		if err := l.releaseAdvancedGateDigestFaults(ctx); err != nil {
			return err
		}
		if err := l.releaseStampGateSettleFaults(ctx); err != nil {
			return err
		}
		if err := l.releaseLegacyNeedsCompanionPlanSliceFaults(ctx); err != nil {
			return err
		}
		if err := l.releaseUnsettledExaminationFaults(ctx); err != nil {
			return err
		}
		if err := l.releaseAnswerDefinitionSettleFaults(ctx); err != nil {
			return err
		}
		if err := l.releaseSplitStatementSettleFaults(ctx); err != nil {
			return err
		}
		if err := l.releaseTerminalSettleFaults(ctx); err != nil {
			return err
		}
		if err := l.releaseDeliveryRecordedSettleFaults(ctx); err != nil {
			return err
		}
		if err := l.releaseRebasedBaseSettleFaults(ctx); err != nil {
			return err
		}
		if err := l.releasePreUpgradeSettleFaults(ctx); err != nil {
			return err
		}
		if err := l.releaseCallAlreadyAnsweredSettleFaults(ctx); err != nil {
			return err
		}
		if err := l.releaseLandingDeliveryIdentitySettleFaults(ctx); err != nil {
			return err
		}
		if err := l.releaseExaminationBusySettleFaults(ctx); err != nil {
			return err
		}
		if err := l.releaseUndeclaredSucceededSettleFaults(ctx); err != nil {
			return err
		}
		if err := l.healMissingRefHolds(ctx); err != nil {
			return err
		}
		if err := l.releaseMissingWorktreePreserveFaults(ctx); err != nil {
			return err
		}
		if err := l.releasePreserveStageFaults(ctx); err != nil {
			return err
		}
		if err := l.releaseResumeFailedFaults(ctx); err != nil {
			return err
		}
		if err := l.releaseStaleBaseConflicts(ctx); err != nil {
			return err
		}
		if err := l.restageHeldStaleBases(ctx); err != nil {
			return err
		}
		if _, err := l.advanceSplitClosingChecks(ctx, mainSHA, result); err != nil {
			return err
		}
	}

	// The tip read at the top of this step is stale by now: a landing conflict refreshes the
	// cache to the moved trunk while this step runs, and writing the older tip back would cut
	// the returned run from the pre-conflict base. Resolve the tip again at write time.
	if changed, err := l.refreshTrunkCache(ctx, ""); err != nil {
		return err
	} else if changed {
		l.signalPassWake()
	}
	if markOK {
		l.actors.TrunkSweep = mark
	}
	return nil
}

func (l *Loop) pollUnchangedTrunkProof(ctx context.Context, mark bgactors.SweepMark, result *LoopResult) error {
	if l.gatePolicy.LandingStrategy != "after-merge" {
		return l.maybeRolling(ctx, mark.Trunk, false, result)
	}
	_, processSteps := l.cfg.Steps.(*ProcessSteps)
	if l.heavyInFlight() || processSteps && l.detachedHeavyPending(ctx) {
		return l.maybeRolling(ctx, mark.Trunk, false, result)
	}
	if mark.Trunk != "" && mark.Trunk == mark.Green {
		// Cadence cannot create a new proof at green. Still handle an abandoned
		// cleanup marker, which can appear or become recoverable without a store write.
		return l.recoverStaleHeavyCleanup(ctx)
	}
	// The cadence timer can make an unproved tip due without a store event.
	// Status projection is for changed inputs and active proofs, not timer polls.
	return l.startHeavy(ctx, mark.Trunk)
}

func (l *Loop) refreshTrunkCache(ctx context.Context, tip string) (bool, error) {
	if l.nonLanding {
		return l.actors.SetCachedTrunk(bgactors.TrunkCache{Valid: true}), nil
	}
	prev := l.actors.CachedTrunk()
	if tip == "" {
		var err error
		tip, err = l.revParse(ctx, l.cfg.Root, l.trunkRef())
		if err != nil {
			return false, err
		}
	}
	if l.cfg.Root != "" && l.cfg.Store != "" && prev.Tip != "" && tip != "" && prev.Tip != tip {
		if _, err := depnotice.HandleTrunkAdvance(ctx, l.cfg.Root, l.cfg.Store, prev.Tip, tip, l.nowTimeUTC()); err != nil {
			l.reportf("loop: dependency notices for %s..%s: %v\n", prev.Tip, tip, err)
		}
	}
	landRevision := l.trunkLandRevision(ctx, tip)
	landRevisionTip := ""
	if landRevision != "" {
		landRevisionTip = tip
	}
	green, err := provedLaneBaseAt(ctx, l.cfg.Root, l.gatePolicy.LaneBase, tip)
	if err != nil {
		// Record tip even if green is temporarily rewritten; observeTrunk /
		// trunk reconciliation handles the rewrite without failing the actor.
		return l.actors.SetCachedTrunk(bgactors.TrunkCache{Tip: tip, LandRevision: landRevision, LandRevisionTip: landRevisionTip, Valid: true}), nil
	}
	var unprovedSet map[string]bool
	var blockBases map[string]string
	if green != "" && green != tip {
		if list, err := heavyGitOutput(ctx, l.cfg.Root, "rev-list", green+".."+tip); err == nil {
			fields := strings.Fields(list)
			if len(fields) > 0 {
				unprovedSet = make(map[string]bool, len(fields))
				for _, sha := range fields {
					unprovedSet[sha] = true
				}
			}
		}
		if l.cfg.Store != "" {
			if s, err := store.OpenRead(ctx, l.cfg.Store); err == nil {
				_ = s.ReadTx(ctx, func(r *store.Reader) error {
					rows, err := readItems(r)
					if err != nil {
						return err
					}
					for _, row := range rows {
						if row.State != StateInQueue && row.State != StateBlocked && row.State != StateInProgress {
							continue
						}
						if IsTrunkFixer(row.ItemID) || IsRemoteSyncItem(row.ItemID) {
							continue
						}
						base, err := blockBaseAt(ctx, r, l.cfg.Root, green, tip, row.ItemID)
						if err == nil && base != "" && base != green {
							if blockBases == nil {
								blockBases = map[string]string{}
							}
							blockBases[row.ItemID] = base
						}
					}
					return nil
				})
				s.Close()
			}
		}
	}
	return l.actors.SetCachedTrunk(bgactors.TrunkCache{
		Tip:             tip,
		Green:           green,
		UnprovedSet:     unprovedSet,
		BlockBases:      blockBases,
		LandRevision:    landRevision,
		LandRevisionTip: landRevisionTip,
		Valid:           true,
	}), nil
}

func (l *Loop) recordTrunkProofState(ctx context.Context, tipSHA, state string) {
	if tipSHA != "" {
		switch state {
		case trunkproof.StateFailed:
			l.markBrokenBase(tipSHA)
		case trunkproof.StateProved:
			l.clearBrokenBase(tipSHA)
		}
	}
	if l.cfg.Store == "" || tipSHA == "" {
		return
	}
	at := l.nowTimeUTC()
	facts := newGitFacts()
	// A proved tip clears the trunk-red holds it contains. Those holds' ancestry is gathered
	// before the write lock is taken; the write re-reads the holds and records the state inside
	// its transaction, and a hold the gather did not cover makes the write retry.
	_ = runWithGitFacts(facts, func() (bool, error) {
		if state != trunkproof.StateProved {
			return true, nil
		}
		var tips []string
		err := l.readStore(ctx, func(r *store.Reader) error {
			rows, err := r.Query(`SELECT release_tip_sha FROM holds WHERE cause = ? AND state = ?`, item.HoldCauseTrunkRed, item.HoldStateActive)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var tip string
				if err := rows.Scan(&tip); err != nil {
					return err
				}
				tips = append(tips, tip)
			}
			return rows.Err()
		})
		if err != nil {
			return false, err
		}
		for _, tip := range tips {
			if tip == "" || tip == tipSHA {
				continue
			}
			facts.gather(ancestorKey(tip, tipSHA), func() bool {
				_, err := heavy.GitOutput(ctx, l.cfg.Root, "merge-base", "--is-ancestor", tip, tipSHA)
				return err == nil
			})
		}
		return true, ctx.Err()
	}, func() error {
		s, err := store.Open(ctx, l.cfg.Store, true)
		if err != nil {
			return nil
		}
		defer s.Close()
		return s.WriteTx(ctx, func(tx *store.Tx) error {
			if err := trunkproof.RecordState(tx, tipSHA, state, at); err != nil {
				return err
			}
			if state == trunkproof.StateProved {
				_, err := item.ClearTrunkRedHolds(tx, tipSHA, func(ancestor, descendant string) (bool, error) {
					return facts.answer(ancestorKey(ancestor, descendant)), nil
				}, at)
				if err != nil {
					return err
				}
			}
			return facts.missedErr()
		})
	})
}

func (l *Loop) acknowledgeDependencyNotices(ctx context.Context, d Decision, runID string, at time.Time) error {
	if l.cfg.Store == "" || runID == "" || !isDesignItemWithSource(d.Kind, d.IntakeSource, d.ItemID) {
		return nil
	}
	seat := d.Seat
	if d.Workflow != nil && d.NodeIndex >= 0 && d.NodeIndex < len(d.Workflow.Stages) && d.Workflow.Stages[d.NodeIndex].Seat != "" {
		seat = d.Workflow.Stages[d.NodeIndex].Seat
	}
	if seat != "design" && seat != "plan" {
		return nil
	}
	designDoc := d.DeskDocument
	if designDoc == "" {
		db, err := store.OpenRead(ctx, l.cfg.Store)
		if err != nil {
			return err
		}
		_ = db.ReadTx(ctx, func(r *store.Reader) error {
			return r.QueryRow(`SELECT design_doc FROM items WHERE item_id = ?`, d.ItemID).Scan(&designDoc)
		})
		db.Close()
	}
	if designDoc == "" {
		return nil
	}
	return depnotice.AcknowledgeForRun(ctx, l.cfg.Store, designDoc, runID, at)
}

func (l *Loop) scheduleQueueProof(ctx context.Context, tip string, checks []string) (graphstore.QueueNode, bool, error) {
	return heavyproof.EnsureFullProof(ctx, graphwire.Writer{Path: l.cfg.Store}, l.trunkRef(), tip, checks)
}

func (l *Loop) runQueueFullProof(ctx context.Context, tip string, checks []string, exec ProofCheckExec) (FullProofOutcome, error) {
	return heavyproof.RunFullProof(ctx, graphwire.Writer{Path: l.cfg.Store}, l.trunkRef(), tip, checks, exec, nil)
}

type requiredHeavyStep interface {
	JudgeRequired(context.Context, string, string, string) (HeavyCheck, error)
}

// startNamedSelectorRecovery claims an exact-selector plan without holding the
// proof or landing locks while its tests run.
func (l *Loop) startNamedSelectorRecovery(ctx context.Context, tip string, plan heavyrun.RedReproof, reason string) {
	unresolved := plan.Selectors
	if len(unresolved) == 0 && !plan.CloseNamedParents {
		return
	}
	tree, err := l.revParse(ctx, l.cfg.Root, tip+"^{tree}")
	if err != nil || tree == "" {
		return
	}
	identity := tip + "\x00" + strings.Join(unresolved, "\x00") + "\x00" + tree
	sum := sha256.Sum256([]byte(identity))
	key := hex.EncodeToString(sum[:])

	l.heavyState.Mu.Lock()
	if l.heavyState.RedSelectorReconciliations == nil {
		l.heavyState.RedSelectorReconciliations = map[string]bool{}
	}
	if l.heavyState.Running || l.heavyState.RedSelectorReconciliations[key] {
		l.heavyState.Mu.Unlock()
		return
	}
	l.heavyState.RedSelectorReconciliations[key] = true
	l.heavyState.Running = true
	l.activity.generation.Add(1)
	l.heavyState.WG.Add(1)
	l.heavyState.Mu.Unlock()

	tlog.Event(ctx, tlog.DrainHeavy, tlog.Info, "heavy.dispatch",
		tlog.Str("purpose", "named-recovery"),
		tlog.Str("tip", tip),
		tlog.Str("reason", reason),
		tlog.Int("selector_count", len(unresolved)),
		tlog.Str("selectors", strings.Join(unresolved, ",")),
		tlog.Bool("close_named_parents", plan.CloseNamedParents),
		tlog.Str("only_red_checks", ""),
	)

	if loopCtx := l.getLoopCtx(); loopCtx != nil {
		ctx = loopCtx
	} else if parent, ok := ctx.Value(heavyParentCtxKey{}).(context.Context); ok && parent != nil {
		ctx = parent
	}
	ctx = context.WithValue(ctx, restartMechanicalKey{}, nil)
	go func() {
		defer l.heavyState.WG.Done()
		defer func() {
			l.heavyState.Mu.Lock()
			l.heavyState.Running = false
			l.activity.generation.Add(1)
			l.heavyState.Mu.Unlock()
		}()
		if len(unresolved) == 0 {
			l.recordWatermarkProofAndDerive(ctx, tip, nil)
			return
		}
		if err := l.reconcileRedSelectors(ctx, tip, tree, unresolved); err != nil && ctx.Err() == nil {
			l.reportf("loop: exact red-selector recovery at %s: %v\n", shortSHA(tip), err)
		}
	}()
}

func (l *Loop) recordRedSelectorDisposition(ctx context.Context, tip, selector, tree, status, reason string) error {
	dir, err := heavy.Directory(ctx, l.cfg.Root)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	ledger, err := heavyrun.ReadSelectorReconciliations(dir)
	if err != nil {
		return err
	}
	now := l.nowTimeUTC()
	ledger.Dispositions[heavyrun.SelectorDispositionKey(tip, selector, tree)] = heavyrun.SelectorDisposition{
		FailingTip: tip, Selector: selector, Tree: tree, Status: status, Reason: reason, UpdatedAt: now,
	}
	ledger.UpdatedAt = now
	return heavyrun.PublishHeavyJSON(dir, heavyrun.SelectorReconciliationFile, ledger)
}

func (l *Loop) setRedSelectorDispositions(ctx context.Context, tip, tree string, selectors []string, status, reason string) error {
	for _, selector := range selectors {
		if err := l.recordRedSelectorDisposition(ctx, tip, selector, tree, status, reason); err != nil {
			return err
		}
	}
	return nil
}

// reconcileRedSelectors runs named selectors in an isolated detached checkout and
// persists each disposition before moving to the next selector.
func (l *Loop) reconcileRedSelectors(ctx context.Context, tip, expectedTree string, selectors []string) (err error) {
	ctx, span := tlog.Start(ctx, tlog.DrainHeavy, tlog.Debug, "reconcile_red_selectors", tlog.Int("selector_count", len(selectors)))
	defer func() { span.End(tlogOutcome(err)) }()
	if len(selectors) == 0 {
		return nil
	}
	if err := l.setRedSelectorDispositions(ctx, tip, expectedTree, selectors, "pending", "awaiting targeted proof"); err != nil {
		return err
	}
	step, ok := l.cfg.Steps.(requiredHeavyStep)
	if !ok {
		return l.setRedSelectorDispositions(ctx, tip, expectedTree, selectors, "failed", "unusable: required heavy judge unavailable")
	}
	work, release, err := l.acquireDetachedWorktree(ctx, tip)
	if err != nil {
		_ = l.setRedSelectorDispositions(ctx, tip, expectedTree, selectors, "failed", "unusable: "+err.Error())
		return err
	}
	defer release()
	workTree, err := l.revParse(ctx, work, "HEAD^{tree}")
	if err != nil || workTree != expectedTree {
		reason := "unusable: detached checkout tree mismatch"
		if err != nil {
			reason = "unusable: " + err.Error()
		}
		return l.setRedSelectorDispositions(ctx, tip, expectedTree, selectors, "failed", reason)
	}
	for i, selector := range selectors {
		if err := ctx.Err(); err != nil {
			return err
		}
		check, judgeErr := step.JudgeRequired(ctx, work, selector, "")
		observedTree, treeErr := l.revParse(ctx, work, "HEAD^{tree}")
		status, reason := "failed", "judge result: "+check.Result+" "+check.Detail
		switch {
		case treeErr != nil || observedTree != expectedTree:
			reason = "unusable: judge checkout tree mismatch"
		case judgeErr != nil:
			reason = "judge exit/error: " + judgeErr.Error()
		case check.CheckID != selector:
			reason = "unusable: judge returned a different selector"
		case check.Detail == checkresult.DetailPackageAbsent || check.Detail == checkresult.DetailFocusedTestAbsent:
			reason = "no-tests: " + check.Detail
		case heavyrun.ValidNamedSelectorPass(check):
			// Publish on the tree actually judged, even if trunk moved. The
			// watermark settlement decides whether this pass covers current trunk.
			if err := l.recordExactSelectorVerdict(ctx, tip, check); err != nil {
				return err
			}
			status, reason = "settled", "exact selector passed on expected tree"
		case checkresult.Classify(checkresult.Observation{Check: check.CheckID, Source: checkresult.HeavyCheckWord, Word: check.Result}).Outcome == checkresult.Fail && !check.GoTimedOut && check.OutputReadError == "" && !check.GateFault:
			if err := l.recordExactSelectorVerdict(ctx, tip, check); err != nil {
				return err
			}
		}
		if err := l.recordRedSelectorDisposition(ctx, tip, selector, expectedTree, status, reason); err != nil {
			return err
		}
		if i+1 < len(selectors) {
			if currentTree, err := l.revParse(ctx, l.cfg.Root, l.trunkRef()+"^{tree}"); err != nil || currentTree != expectedTree {
				return l.setRedSelectorDispositions(ctx, tip, expectedTree, selectors[i+1:], "superseded", "trunk tree advanced before targeted proof")
			}
		}
	}
	return nil
}

func (l *Loop) recordExactSelectorVerdict(ctx context.Context, commit string, check HeavyCheck) error {
	hold, err := l.acquireHeavySettlementLock(ctx)
	if err != nil {
		return err
	}
	defer hold.Close()
	if restricted, readErr := l.heavyCheckProofRestricted(ctx, commit, ""); readErr != nil {
		return readErr
	} else if restricted {
		return Externalf("check %s at %s is waiting for canonical repair reproof", check.CheckID, shortSHA(commit))
	}
	runner := HeavyRunner{Root: l.cfg.Root, Trunk: l.trunkRef(), Store: l.cfg.Store, Lock: hold, Now: l.cfg.Now}
	derived, err := runner.RecordCheckProofAndDerive(ctx, commit, []HeavyCheck{check})
	if err != nil {
		return err
	}
	parentCheckID := check.ParentCheckID
	if parentCheckID == "" {
		if ids := gatespans.GoSuiteProofIDs(check.CheckID); len(ids) > 0 {
			parentCheckID = ids[0]
		}
	}
	tlog.Event(ctx, tlog.DrainHeavy, tlog.Info, "heavy.selector.settled",
		tlog.Str("tip", commit),
		tlog.Str("selector", check.CheckID),
		tlog.Str("parent_check_id", parentCheckID),
		tlog.Str("result", check.Result),
		tlog.Str("derived_green", derived),
		tlog.Bool("green_advanced", derived != ""),
	)
	l.reportWatermarkDerivedGreen(ctx, commit, derived)
	return nil
}

func heavyUnknownDetail(run HeavyRun) string {
	var parts []string
	if detail := strings.TrimSpace(run.Detail); detail != "" {
		parts = append(parts, detail)
	}
	for _, check := range run.Checks {
		classified := checkresult.Classify(checkresult.Observation{
			Check:  check.CheckID,
			Source: checkresult.HeavyCheckWord,
			Word:   check.Result,
		})
		if classified.Outcome == checkresult.Pass || classified.Outcome == checkresult.Disabled || (classified.Outcome == checkresult.Unavailable && classified.Detail == "skipped") {
			continue
		}
		entry := check.CheckID
		if check.Result != "" {
			entry += " (" + check.Result
			if check.DurationMS > 0 {
				entry += fmt.Sprintf(", %dms", check.DurationMS)
			}
			entry += ")"
		}
		if d := strings.TrimSpace(check.Detail); d != "" {
			entry += ": " + d
		}
		if entry != "" {
			parts = append(parts, entry)
		}
	}
	if len(parts) == 0 {
		return "heavy proof ended unknown without a verdict"
	}
	return "heavy proof ended unknown without a verdict: " + strings.Join(parts, "; ")
}

func (l *Loop) fileBestEffortHeavyRepairs(ctx context.Context, sha string, checks []HeavyCheck) error {
	if l == nil || l.cfg.Store == "" || len(checks) == 0 {
		return nil
	}
	return heavycadence.FileBestEffortRepairs(ctx, heavycadence.RepairInput{
		Root: l.cfg.Root, StorePath: l.cfg.Store, TrunkRef: l.trunkRef(), TipSHA: sha, Checks: checks,
		Now: l.nowTimeUTC(), LogPathFor: l.heavyLog, ExpandPaths: l.expandFixerPaths,
		FinishedFunc: finishedState, Reportf: l.reportf,
		LinkObligations: func(tx *store.Tx, child string, checks []string) error {
			for _, check := range checks {
				if err := admitHeavyCheck(tx, sha, check, child, l.nowTimeUTC()); err != nil {
					return err
				}
			}
			return nil
		},
	})
}
