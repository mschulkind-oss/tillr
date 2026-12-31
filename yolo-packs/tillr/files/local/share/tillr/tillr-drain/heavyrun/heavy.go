// Architecture and invariants: docs/reference/trunk-proof-quarantine-cascade.md
package heavyrun

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr-drain/fixer"
	drainheavy "github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/internal/detachedpool"
	"github.com/mschulkind-oss/tillr-land/land"
	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/heavy"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

const GreenRef = heavy.GreenRef

type HeavyCheck = heavy.HeavyCheck
type HeavyRun = heavy.HeavyRun
type HeavyOutcome = heavy.HeavyOutcome
type HeavyStatus = heavy.HeavyStatus

// HeavyRunner holds the loop lock while judging the declared heavy checks on one tip.
// Judge runs in a detached worktree; an empty only asks for the entire heavy tier,
// otherwise exactly that check. Landings are read from the store when named.
type HeavyRunner struct {
	Root, Work, Trunk, Store string
	// Lock is the loop lock of Root's repository. A proof moves the shared green pointer,
	// so Run refuses without it, and refuses from a linked worktree whatever it holds.
	Lock         *LoopLock
	Judge        func(context.Context, string, string) ([]HeavyCheck, error)
	SplitGoSuite func(context.Context, string, string, HeavyCheck) []HeavyCheck
	Report       func(HeavyRun)
	// Progress receives one line as each step of a run ends. Report fires once, when
	// the whole run ends.
	Progress func(string)
	// Now observes the run; injected judges can use this same clock for check timings.
	Now func() time.Time
	// BeforeTip takes ownership at the next tip boundary for a pending build replacement.
	BeforeTip func(context.Context) error
	ReuseRed  bool
	// RepairReproof requires a full fresh judgment at the requested tip.
	RepairReproof bool
	// OnlyRedChecks restricts the attempt to these unresolved checks at the requested tip.
	OnlyRedChecks []string
	// WithWorktreeRegistryLock coordinates git worktree registry mutations with concurrent landers.
	WithWorktreeRegistryLock func(ctx context.Context, repo string, fn func() error) error
	// UnlockRegisteredWorktree unlocks a stale locked worktree registration before removal.
	UnlockRegisteredWorktree func(ctx context.Context, repo, common, work string) (string, time.Time, bool, error)
	// DetachedPool, when set, supplies warm detached worktrees from the shared Tier-1/Tier-2
	// pool instead of creating/reusing the single path r.Work.
	DetachedPool *detachedpool.Pool
	// OnUnrecorded is called when a trunk commit in base..tip has no landing record.
	OnUnrecorded func(ctx context.Context, sha string)
	// DeferSettlement leaves refs/tillr/green update and heavy.json publication to the
	// caller (used by --tillr-heavy-proof so Loop owns authoritative settlement).
	DeferSettlement bool
	// NoSupersedeOrdinary disables the supersede watcher so ordinary landings never
	// cancel an in-flight heavy proof (used in normal decoupled mode).
	NoSupersedeOrdinary bool
	// SupersedePoll overrides the interval for checking whether a known-failing proof
	// has been superseded by a newer trunk commit (0 uses defaultSupersedePoll).
	SupersedePoll   time.Duration
	onSupersedeTick func()
}

func withRegistryLockOrDefault(ctx context.Context, repo string, withLock func(context.Context, string, func() error) error, fn func() error) error {
	if withLock != nil {
		return withLock(ctx, repo, fn)
	}
	common, err := heavy.GitOutput(ctx, repo, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}
	common = strings.TrimSpace(common)
	unlockLand, err := acquireDefaultRegistryLock(ctx, filepath.Join(common, "land.lock"))
	if err != nil {
		return err
	}
	defer unlockLand()
	unlockRegistry, err := acquireDefaultRegistryLock(ctx, filepath.Join(common, "worktree-registry.lock"))
	if err != nil {
		return err
	}
	defer unlockRegistry()
	return fn()
}

func withWorktreeListLock(ctx context.Context, repo string, fn func() error) error {
	common, err := heavy.GitOutput(ctx, repo, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}
	unlock, err := acquireDefaultRegistryLock(ctx, filepath.Join(strings.TrimSpace(common), "worktree-registry.lock"))
	if err != nil {
		return err
	}
	defer unlock()
	return fn()
}

func acquireDefaultRegistryLock(ctx context.Context, path string) (func(), error) {
	lock, err := land.OpenLock(path)
	if err != nil {
		return nil, Externalf("opening worktree registry coordination: %v", err)
	}
	if _, err := lock.Acquire(ctx, 0); err != nil {
		return nil, Externalf("waiting for worktree registry coordination: %v", err)
	}
	return lock.Release, nil
}

func HeavyDirectory(ctx context.Context, root string) (string, error) {
	dir, err := heavy.Directory(ctx, root)
	if err == nil && CommonGuard != nil {
		err = CommonGuard(filepath.Dir(dir))
	}
	return dir, err
}
func PublishHeavy(dir string, run HeavyRun) error {
	return PublishHeavyJSON(dir, "heavy.json", run)
}

func startRunningHeavy(dir, base, tip string, started time.Time, preserveReceipt bool) (func(), error) {
	if err := PublishHeavyJSON(dir, heavy.RunningFile, heavy.HeavyRunning{BaseSHA: base, TipSHA: tip, StartedAt: started.UTC()}); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(filepath.Join(dir, heavy.RunningLockFile), os.O_CREATE|os.O_RDWR, 0644)
	if err != nil {
		_ = os.Remove(filepath.Join(dir, heavy.RunningFile))
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		lock.Close()
		_ = os.Remove(filepath.Join(dir, heavy.RunningFile))
		return nil, err
	}
	if !preserveReceipt {
		clearPriorUnknownHeavy(dir)
	}
	return sync.OnceFunc(func() {
		_ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
		_ = lock.Close()
		_ = os.Remove(filepath.Join(dir, heavy.RunningFile))
	}), nil
}

func clearPriorUnknownHeavy(dir string) {
	path := filepath.Join(dir, "heavy.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var run HeavyRun
	if json.Unmarshal(raw, &run) != nil {
		return
	}
	if run.Result == "unknown" {
		_ = os.Remove(path)
	}
}
func (r HeavyRunner) Run(ctx context.Context) (HeavyOutcome, error) {
	out, err := r.RunAttempt(ctx, "")
	return out.HeavyOutcome, err
}

type HeavyAttempt struct {
	HeavyOutcome
	// PendingTip names the proof that has not produced a verdict yet. The
	// trigger supplies a fallback for errors before the runner can read trunk.
	PendingTip string
}

func (r HeavyRunner) RunAttempt(ctx context.Context, requested string) (out HeavyAttempt, err error) {
	out.PendingTip = requested
	if r.Judge == nil || (r.Work == "" && r.DetachedPool == nil) {
		return out, Usagef("heavy runner needs a judge and a worktree path")
	}
	if err = r.authorize(ctx); err != nil {
		return out, err
	}
	if r.Trunk == "" {
		if r.Trunk, err = ConfiguredTrunkRef(r.Root); err != nil {
			return out, err
		}
	}
	if r.Now == nil {
		r.Now = time.Now
	}
	dir, err := HeavyDirectory(ctx, r.Root)
	if err != nil {
		return out, err
	}
	if err = os.MkdirAll(dir, 0755); err != nil {
		return out, err
	}
	lock, err := os.OpenFile(filepath.Join(dir, "heavy.lock"), os.O_CREATE|os.O_RDWR, 0644)
	if err != nil {
		return out, err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if err == syscall.EWOULDBLOCK || err == syscall.EAGAIN {
			out.Busy = true
			return out, nil
		}
		return out, err
	}
	// Closing the last inherited descriptor releases ownership. Explicit LOCK_UN
	// would also release it under a surviving supervisor or declaration child.
	owner, life, err := os.Pipe()
	if err != nil {
		return out, err
	}
	defer owner.Close()
	defer life.Close()
	if r.Progress != nil {
		ctx = context.WithValue(ctx, HeavyProgressReportKey{}, r.Progress)
	}
	guard, err := newHeavyCleanupGuard(dir)
	if err != nil {
		return out, err
	}
	ctx = context.WithValue(ctx, HeavyOwnershipKey{}, HeavyOwnership{Lock: lock, Owner: owner, Guard: guard})
	var activeStop func()
	defer func() {
		if activeStop != nil {
			activeStop()
		}
	}()
	completedTips := 0
	for {
		if err = ctx.Err(); err != nil {
			return out, context.Cause(ctx)
		}
		if r.BeforeTip != nil {
			if err = r.BeforeTip(ctx); err != nil {
				return out, err
			}
		}
		tip, e := heavy.GitOutput(ctx, r.Root, "rev-parse", r.Trunk+"^{commit}")
		if e != nil {
			return out, e
		}
		targeted := len(r.OnlyRedChecks) > 0
		if (targeted || r.RepairReproof) && tip != requested {
			return out, nil
		}
		out.PendingTip = tip
		base, e := heavy.Green(ctx, r.Root)
		if e != nil {
			return out, e
		}
		if tip != base {
			if skip, serr := drainheavy.IsTrunkProofDisableCommit(ctx, r.Root, tip); serr == nil && skip {
				out.PendingTip = ""
				return out, nil
			}
		}
		run := HeavyRun{RepairReproof: r.RepairReproof, BaseSHA: base, TipSHA: tip, Result: "unknown", Checks: []HeavyCheck{}}
		unconfirmed, e := RecoverHeavyCleanupGuardsWithLock(ctx, r.Root, dir, r.WithWorktreeRegistryLock)
		if e != nil {
			return out, e
		}
		var reusedPrior HeavyRun
		reusedRed := false
		if unconfirmed == "" && tip != base && r.ReuseRed && !r.RepairReproof {
			if prior, ok := CompletedHeavyRed(dir, base, tip); ok {
				reusedPrior = prior
				reusedRed = true
			}
		}
		beginTr, beginErr := heavy.Step(
			ctx,
			heavy.StateUnjudged,
			heavy.EventBeginProof,
			heavy.BeginProofInput{
				TipSHA:             tip,
				BaseSHA:            base,
				CadenceDue:         true,
				CleanupUnconfirmed: unconfirmed != "",
				TipEqualsBase:      tip == base,
				ReusedRed:          reusedRed,
			},
			heavy.DefaultHandlers{},
		)
		if beginErr != nil {
			return out, beginErr
		}
		beginOut, _ := beginTr.Output.(heavy.BeginProofOutput)
		if !beginOut.Proceed {
			if beginTr.To == heavy.StateFaulted {
				run.Detail = "prior cleanup is unconfirmed; checkout retained; " + unconfirmed
				if pe := PublishHeavy(dir, run); pe != nil {
					return out, pe
				}
				out.Runs = append(out.Runs, run)
				return out, &heavyCleanupUnconfirmed{detail: run.Detail}
			}
			if beginTr.To == heavy.StateRed {
				// The previous image already published the verdict and filed its remedy.
				r.progressf("loop: heavy reused the completed red proof at %s\n", ShortSHA(tip))
				out.Runs = append(out.Runs, reusedPrior)
				out.PendingTip = ""
				switch err := r.requireCurrentTip(ctx, tip); {
				case errors.Is(err, ErrHeavyTipMoved):
					continue
				default:
					return out, err
				}
			}
			return out, nil
		}
		if base != "" {
			if _, e = heavy.GitOutput(ctx, r.Root, "merge-base", "--is-ancestor", base, tip); e != nil {
				run.Detail = fmt.Sprintf("%s %s is not an ancestor of tip %s; trunk rewritten", GreenRef, base, tip)
				if pe := PublishHeavy(dir, run); pe != nil {
					return out, pe
				}
				return out, Externalf("%s", run.Detail)
			}
		}
		var redPlan RedReproof
		if targeted {
			redPlan, e = PlanRedReproof(ctx, r.Root, dir, r.Store, tip)
			if e != nil {
				return out, e
			}
			run.TargetedChecks = slices.DeleteFunc(redPlan.Only, func(id string) bool {
				return !slices.Contains(r.OnlyRedChecks, id)
			})
			if len(run.TargetedChecks) == 0 {
				return out, nil
			}
		}
		progress, e := LoadHeavyProgress(ctx, r.Root, dir, tip)
		if e != nil {
			return out, e
		}
		wmState, e := LoadWatermarkState(ctx, r.Root, dir, r.Store, tip, r.Now)
		if e != nil {
			return out, e
		}
		wmState.reportReadFault(ctx)
		wmState.Trunk = r.Trunk
		wmState.DeferSettlement = r.DeferSettlement || targeted || r.RepairReproof
		if !wmState.DeferSettlement {
			if derived, derr := DeriveGlobalGreen(ctx, r.Root, dir, r.Trunk, wmState.Watermarks, r.Now()); derr != nil {
				return out, derr
			} else if derived != "" {
				wmState.LastDerivedGreen = derived
			}
		}
		if err = ctx.Err(); err != nil {
			return out, context.Cause(ctx)
		}
		started := r.Now()
		stopRunning, e := startRunningHeavy(dir, base, tip, started, targeted)
		if e != nil {
			return out, e
		}
		activeStop = stopRunning
		attemptCtx, storeProgress := r.StartStoreProgress(ctx, tip)
		if !r.RepairReproof {
			attemptCtx = context.WithValue(attemptCtx, HeavyProgressKey{}, progress)
			attemptCtx = context.WithValue(attemptCtx, WatermarkStateKey{}, wmState)
		}
		supersede := newHeavySupersedeState(ctx, r, tip, wmState)
		attemptCtx = withHeavySupersede(attemptCtx, supersede)
		priorEnded, _ := attemptCtx.Value(HeavyCheckEndedKey{}).(func(HeavyCheck))
		attemptCtx = context.WithValue(attemptCtx, HeavyCheckEndedKey{}, func(check HeavyCheck) {
			supersede.observeCheck(check)
			if priorEnded != nil {
				priorEnded(check)
			}
		})
		attemptCtx, cancelAttempt := context.WithCancelCause(attemptCtx)
		stopSupersede := func() {}
		if !r.NoSupersedeOrdinary || r.RepairReproof {
			stopSupersede = r.startSupersedeWatcher(attemptCtx, cancelAttempt, tip, supersede)
		}
		attemptCtx = context.WithValue(attemptCtx, stopSupersedeKey{}, stopSupersede)
		if targeted {
			run, e = r.judgeRedReproof(attemptCtx, dir, run, redPlan.Unresolved)
		} else {
			run, e = r.judgeTip(attemptCtx, run)
		}
		if e == nil {
			// A red verdict is recorded at the tested tip only: no historical commit is probed
			// to attribute it, so FirstRedLanding stays empty and the fixer is tip-scoped.
		}
		stopSupersede()
		attemptErr := attemptCtx.Err()
		attemptCause := context.Cause(attemptCtx)
		cancelAttempt(nil)
		run.ReusedChecks = progress.reused
		run.TotalCPUMS = heavyRunTotalCPUMS(run)
		if ctx.Err() != nil || attemptErr != nil || IsHeavyCancelled(e) {
			stopRunning()
			cancelErr := e
			if ctx.Err() != nil {
				cancelErr = context.Cause(ctx)
			} else if attemptErr != nil {
				if attemptCause != nil {
					cancelErr = attemptCause
				} else {
					cancelErr = attemptErr
				}
			}
			reason := HeavyCancelReason(attemptCtx, cancelErr)
			if reason == "" {
				reason = HeavyCancelReason(ctx, cancelErr)
			}
			storeProgress.FinishWithReason("cancelled", reason)
			if !IsHeavyCancelled(cancelErr) && reason != "" {
				cancelErr = &HeavyCancelError{Reason: reason, Err: cancelErr}
			}
			finishTr, _ := heavy.Step(
				ctx,
				heavy.StateRunning,
				heavy.EventFinishProof,
				heavy.FinishProofInput{
					TipSHA:     tip,
					Cancelled:  true,
					Superseded: ctx.Err() == nil && IsHeavySuperseded(cancelErr),
					Detail:     reason,
				},
				heavy.DefaultHandlers{},
			)
			if finishTr.To == heavy.StateSuperseded {
				r.progressf("loop: heavy proof at %s cancelled: %s\n", ShortSHA(tip), reason)
				if !r.DeferSettlement && !targeted && !r.RepairReproof {
					if nextTip := supersede.supersededBy(); nextTip != "" {
						out.PendingTip = nextTip
					}
					continue
				}
			}
			return out, cancelErr
		}
		if targeted && e != nil {
			storeProgress.FinishWithReason("unknown", "")
			return out, e // Keep the previous unresolved receipt on runner fault.
		}
		if r.RepairReproof {
			if err := r.requireCurrentTip(ctx, tip); err != nil {
				stopRunning()
				if errors.Is(err, ErrHeavyTipMoved) {
					_, _ = heavy.Step(ctx, heavy.StateRunning, heavy.EventFinishProof, heavy.FinishProofInput{TipSHA: tip, Superseded: true}, heavy.DefaultHandlers{})
					storeProgress.FinishWithReason("cancelled", "superseded")
					return out, nil
				}
				storeProgress.FinishWithReason("unknown", "")
				return out, err
			}
		}
		finishTr, finishErr := heavy.Step(
			ctx,
			heavy.StateRunning,
			heavy.EventFinishProof,
			heavy.FinishProofInput{
				TipSHA:      tip,
				RunResult:   run.Result,
				RunnerFault: e != nil,
			},
			heavy.DefaultHandlers{},
		)
		if finishErr == nil && finishTr.To == heavy.StateGreen {
			unrecorded, unrecErr := r.unrecordedCommits(ctx, base, tip)
			if unrecErr != nil {
				r.progressf("loop: could not check landing records for %s..%s: %v\n", ShortSHA(base), ShortSHA(tip), unrecErr)
			} else if r.OnUnrecorded != nil {
				for _, sha := range unrecorded {
					r.OnUnrecorded(ctx, sha)
				}
			}
		}
		if finishErr == nil && finishTr.To == heavy.StateGreen {
			current, curErr := heavy.GitOutput(ctx, r.Root, "rev-parse", r.Trunk+"^{commit}")
			if curErr != nil {
				e = Externalf("reading %s before advancing %s: %v", r.Trunk, GreenRef, curErr)
				run.Result = "unknown"
			} else if onTrunk, ancErr := fixer.TrunkAncestor(ctx, r.Root, tip, current); ancErr != nil {
				e = Externalf("checking whether proved tip %s is on %s %s: %v", tip, r.Trunk, current, ancErr)
				run.Result = "unknown"
			} else if !onTrunk {
				e = Externalf("proved tip %s left the trunk (trunk is now %s); %s stays", tip, current, GreenRef)
				run.Result = "unknown"
			} else if !r.DeferSettlement && targeted {
				_, e = DeriveGlobalGreen(ctx, r.Root, dir, r.Trunk, wmState.Watermarks, r.Now())
				if e != nil {
					storeProgress.FinishWithReason("unknown", "")
					return out, e
				}
			} else if !r.DeferSettlement {
				if r.RepairReproof {
					wmState.LastDerivedGreen, e = r.RecordCheckProofAndDerive(ctx, tip, run.Checks)
					if e != nil {
						run.Result = "unknown"
					}
				}

				// Only a trunk with no required declarations may use the legacy full-run proof.
				required, readErr := heavy.ReadActiveHeavyDeclarationsAtCommit(ctx, r.Root, current)
				if readErr != nil {
					e = readErr
					run.Result = "unknown"
				} else if e == nil && wmState.LastDerivedGreen != tip && len(required) == 0 {
					old := base
					if wmState != nil && wmState.LastDerivedGreen != "" {
						old = wmState.LastDerivedGreen
					}
					if old == "" {
						old = strings.Repeat("0", len(tip))
					}
					// Publish evidence by commit before moving the pointer. Cancellation or
					// a refused compare-and-swap cannot replace the old pointer's time.
					passed := []string{}
					for _, check := range run.Checks {
						if classifyCheckCtx(ctx, checkresult.Observation{Check: check.CheckID, Source: checkresult.HeavyCheckWord, Word: check.Result}).Outcome == checkresult.Pass {
							passed = append(passed, check.CheckID)
						}
					}
					var treeSHA string
					var proof heavy.GreenProof
					treeSHA, e = heavy.GitOutput(ctx, r.Root, "rev-parse", tip+"^{tree}")
					if e == nil {
						proof = heavy.GreenProof{Commit: tip, ProvedAt: r.Now().UTC(), Passed: passed, TreeSHA: strings.TrimSpace(treeSHA)}
						e = PublishHeavyJSON(dir, "green-"+tip+".json", proof)
					}
					if e == nil {
						e = r.AdvanceGreenRef(ctx, tip, old)
					}
					if e == nil {
						e = PublishHeavyJSON(dir, "green.json", proof)
					}
					if e != nil {
						e = Externalf("green compare-and-swap refused: %v", e)
						run.Result = "unknown"
					}
				}
			}
		}
		finished := r.Now()
		run.DurationMS = finished.Sub(started).Milliseconds()
		if e != nil {
			run.Detail = e.Error()
		}
		if err := recordHeavyTiming(dir, run, started, finished); err != nil {
			r.progressf("loop: could not record heavy timing: %v\n", err)
		}
		if !r.DeferSettlement {
			if pe := PublishHeavy(dir, run); pe != nil {
				stopRunning()
				endedOutcome := heavyEndedOutcome(ctx, run.Result, pe)
				storeProgress.FinishWithReason(endedOutcome, HeavyCancelReason(ctx, pe), heavyEndedFailingChecks(ctx, endedOutcome, run.Checks)...)
				return out, pe
			}
		}
		stopRunning()
		out.Runs = append(out.Runs, run)
		completedTips++
		if e == nil && run.Result == "unknown" && len(run.Checks) == 0 {
			detail := run.Detail
			if detail == "" {
				detail = "heavy proof ended unknown without a verdict"
			}
			e = Externalf("%s", detail)
		}
		if e == nil && run.Result != "unknown" {
			out.PendingTip = ""
		}
		if r.Report != nil {
			r.Report(run)
		}
		endedOutcome := heavyEndedOutcome(ctx, run.Result, e)
		storeProgress.FinishWithReason(endedOutcome, HeavyCancelReason(ctx, e), heavyEndedFailingChecks(ctx, endedOutcome, run.Checks)...)
		if e != nil {
			return out, e
		}
		if targeted || r.RepairReproof || r.DeferSettlement || r.NoSupersedeOrdinary || run.Result == "red" {
			return out, nil
		}
		newest, e := heavy.GitOutput(ctx, r.Root, "rev-parse", r.Trunk+"^{commit}")
		if e != nil {
			return out, e
		}
		if newest == tip {
			return out, nil
		}
		if completedTips >= 2 {
			return out, Externalf("heavy proof circuit breaker: trunk moved after two consecutive proved tips (last %s, newest %s)", ShortSHA(tip), ShortSHA(newest))
		}
		if skip, serr := drainheavy.IsTrunkProofDisableCommit(ctx, r.Root, newest); serr == nil && skip {
			return out, nil
		}
		// Landings while the lock is held owe one run, on the newest tip, not a run per landing.
		out.PendingTip = newest
	}
}

func heavyEndedFailingChecks(ctx context.Context, endedOutcome string, checks []HeavyCheck) []string {
	if endedOutcome != "red" {
		return nil
	}
	seen := make(map[string]struct{}, len(checks))
	var failing []string
	for _, check := range checks {
		if check.CheckID == "" {
			continue
		}
		if classifyCheckCtx(ctx, checkresult.Observation{Check: check.CheckID, Source: checkresult.HeavyCheckWord, Word: check.Result}).Outcome != checkresult.Fail {
			continue
		}
		if _, ok := seen[check.CheckID]; ok {
			continue
		}
		seen[check.CheckID] = struct{}{}
		failing = append(failing, check.CheckID)
	}
	return failing
}

type proofWorktreeEntry struct {
	path     string
	prunable bool
	locked   bool
}

func sameWorktreePath(a, b string) bool {
	abs := func(p string) string {
		if resolved, err := filepath.Abs(p); err == nil {
			return resolved
		}
		return filepath.Clean(p)
	}
	if abs(a) == abs(b) {
		return true
	}
	ra, errA := filepath.EvalSymlinks(abs(a))
	rb, errB := filepath.EvalSymlinks(abs(b))
	return errA == nil && errB == nil && ra == rb
}

func findProofWorktree(ctx context.Context, repo, work string) (proofWorktreeEntry, bool, error) {
	var out string
	err := withWorktreeListLock(ctx, repo, func() error {
		var err error
		out, err = heavy.GitOutput(ctx, repo, "worktree", "list", "--porcelain")
		return err
	})
	if err != nil {
		return proofWorktreeEntry{}, false, err
	}
	var current *proofWorktreeEntry
	match := func(wt *proofWorktreeEntry) bool {
		return wt != nil && sameWorktreePath(wt.path, work)
	}
	for _, line := range strings.Split(out, "\n") {
		if line == "" {
			if match(current) {
				return *current, true, nil
			}
			current = nil
			continue
		}
		key, rest, _ := strings.Cut(line, " ")
		switch key {
		case "worktree":
			if match(current) {
				return *current, true, nil
			}
			current = &proofWorktreeEntry{path: rest}
		case "prunable":
			if current != nil {
				current.prunable = true
			}
		case "locked":
			if current != nil {
				current.locked = true
			}
		}
	}
	if match(current) {
		return *current, true, nil
	}
	return proofWorktreeEntry{}, false, nil
}

func worktreeInProgress(gitDir string) bool {
	for _, name := range []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "BISECT_LOG", "rebase-merge", "rebase-apply"} {
		if _, err := os.Stat(filepath.Join(gitDir, name)); err == nil {
			return true
		}
	}
	return false
}

// tryReuseProofWorktree moves an already-registered, non-prunable, unlocked
// proof worktree to a detached checkout of tip in place, removes all untracked
// and ignored files, and verifies HEAD and cleanliness before returning true.
// Any failure returns false so the caller falls through to the remove-and-add
// recovery path.
func tryReuseProofWorktree(ctx context.Context, work, tip string) bool {
	info, err := os.Stat(filepath.Join(work, ".git"))
	if err != nil || info.IsDir() {
		return false
	}
	gitDir, err := heavy.GitOutput(ctx, work, "rev-parse", "--path-format=absolute", "--git-dir")
	if err != nil {
		return false
	}
	if worktreeInProgress(gitDir) {
		for _, sub := range [][]string{{"merge", "--abort"}, {"rebase", "--abort"}, {"cherry-pick", "--abort"}, {"revert", "--abort"}} {
			_, _ = heavy.GitOutput(ctx, work, sub...)
		}
	}
	wantTip, err := heavy.GitOutput(ctx, work, "rev-parse", tip+"^{commit}")
	if err != nil {
		return false
	}
	if _, err := heavy.GitOutput(ctx, work, "clean", "-ffdx"); err != nil {
		return false
	}
	if _, err := heavy.GitOutput(ctx, work, "checkout", "--force", "--detach", wantTip); err != nil {
		return false
	}
	if _, err := heavy.GitOutput(ctx, work, "reset", "--hard", wantTip); err != nil {
		return false
	}
	if _, err := heavy.GitOutput(ctx, work, "clean", "-ffdx"); err != nil {
		return false
	}
	head, err := heavy.GitOutput(ctx, work, "rev-parse", "HEAD")
	if err != nil || head != wantTip {
		return false
	}
	branch, err := heavy.GitOutput(ctx, work, "branch", "--show-current")
	if err != nil || branch != "" {
		return false
	}
	status, err := heavy.GitOutput(ctx, work, "--no-optional-locks", "status", "--porcelain", "--untracked-files=all", "--ignored")
	if err != nil || status != "" {
		return false
	}
	return true
}

func (r HeavyRunner) inTree(ctx context.Context, tip string, fn func(string) error) error {
	if r.DetachedPool != nil {
		dir, release, err := r.DetachedPool.Acquire(ctx, tip)
		if err != nil {
			return err
		}
		defer release()
		return fn(dir)
	}
	if err := os.MkdirAll(filepath.Dir(r.Work), 0755); err != nil {
		return err
	}
	root, err := filepath.Abs(r.Root)
	if err != nil {
		return err
	}
	work, err := filepath.Abs(r.Work)
	if err != nil {
		return err
	}
	if root == work {
		return Usagef("heavy worktree must not be the main checkout")
	}
	reused := false
	if entry, found, err := findProofWorktree(ctx, r.Root, work); err == nil && found && !entry.prunable && !entry.locked {
		reused = tryReuseProofWorktree(ctx, r.Work, tip)
	}
	if !reused {
		if err := ctx.Err(); err != nil {
			return err
		}
		// The shared lock proves no other heavy run owns this path. Create the
		// worktree for the first time, or recover a missing, prunable, locked,
		// or broken registration without pruning any other worktree registrations.
		if err := withRegistryLockOrDefault(ctx, r.Root, r.WithWorktreeRegistryLock, func() error {
			if err := r.unlockProofWorktree(ctx, work); err != nil {
				return err
			}
			_, _ = heavy.GitOutput(ctx, r.Root, "worktree", "remove", "--force", r.Work)
			if err := os.RemoveAll(r.Work); err != nil {
				return err
			}
			_, err := heavy.GitOutput(ctx, r.Root, "worktree", "add", "--detach", r.Work, tip)
			return err
		}); err != nil {
			return err
		}
	}
	return fn(r.Work)
}

// unlockProofWorktree runs under the registry lock. Git can still have a
// registration when the checkout's .git file is gone, so find it by the
// administrative directory's backpointer rather than through the checkout.
func (r HeavyRunner) unlockProofWorktree(ctx context.Context, work string) error {
	unlock := r.UnlockRegisteredWorktree
	if unlock == nil {
		unlock = unlockRegisteredWorktreeDefault
	}
	common := ""
	if r.Lock != nil {
		common = r.Lock.common
	}
	reason, lockedAt, unlocked, err := unlock(ctx, r.Root, common, work)
	if err != nil || !unlocked {
		return err
	}
	r.progressf("loop: heavy unlocked proof worktree %q (reason %q, lock mtime %s)\n",
		work, reason, lockedAt.UTC().Format(time.RFC3339Nano))
	return nil
}

func unlockRegisteredWorktreeDefault(ctx context.Context, repo, common, work string) (string, time.Time, bool, error) {
	if common == "" {
		resolved, err := heavy.GitOutput(ctx, repo, "rev-parse", "--path-format=absolute", "--git-common-dir")
		if err != nil {
			return "", time.Time{}, false, err
		}
		common = strings.TrimSpace(resolved)
	}
	absWork, err := filepath.Abs(work)
	if err != nil {
		return "", time.Time{}, false, err
	}
	registry := filepath.Join(common, "worktrees")
	entries, err := os.ReadDir(registry)
	if os.IsNotExist(err) {
		return "", time.Time{}, false, nil
	}
	if err != nil {
		return "", time.Time{}, false, err
	}
	target := filepath.Join(absWork, ".git")
	canonical := target
	if parent, err := filepath.EvalSymlinks(filepath.Dir(absWork)); err == nil {
		canonical = filepath.Join(parent, filepath.Base(absWork), ".git")
	} else if !os.IsNotExist(err) {
		return "", time.Time{}, false, err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		admin := filepath.Join(registry, entry.Name())
		lock := filepath.Join(admin, "locked")
		info, statErr := os.Stat(lock)
		if os.IsNotExist(statErr) {
			continue
		}
		backpointer, readErr := os.ReadFile(filepath.Join(admin, "gitdir"))
		if os.IsNotExist(readErr) {
			continue
		}
		if readErr != nil {
			return "", time.Time{}, false, readErr
		}
		gitfile := strings.TrimSuffix(string(backpointer), "\n")
		if !filepath.IsAbs(gitfile) {
			gitfile = filepath.Join(admin, gitfile)
		}
		path := filepath.Clean(gitfile)
		if path != canonical && path != target {
			continue
		}
		if statErr != nil {
			return "", time.Time{}, false, statErr
		}
		reason, err := os.ReadFile(lock)
		if err != nil {
			return "", time.Time{}, false, err
		}
		if _, err := heavy.GitOutput(ctx, repo, "worktree", "unlock", filepath.Dir(path)); err != nil {
			return "", time.Time{}, false, err
		}
		return strings.TrimSpace(string(reason)), info.ModTime(), true, nil
	}
	return "", time.Time{}, false, nil
}

func (r HeavyRunner) judgeTip(ctx context.Context, run HeavyRun) (HeavyRun, error) {
	err := r.inTree(ctx, run.TipSHA, func(dir string) error {
		storeProgress, _ := ctx.Value(heavyStoreProgressKey{}).(*heavyStoreProgress)
		wholeBefore := storeProgress.WholeStepCount()
		checks, err := r.Judge(ctx, dir, "")
		if stopSupersede, _ := ctx.Value(stopSupersedeKey{}).(func()); stopSupersede != nil {
			stopSupersede()
		}
		if err != nil {
			return err
		}
		if len(checks) == 0 {
			if !r.RepairReproof && len(r.OnlyRedChecks) == 0 && hasFastOnlyDeclarations(dir) {
				run.Checks = checks
				run.Result = checkresult.Aggregate(checkresult.HeavyOrder, nil).Detail
				return nil
			}
			// An empty declaration proves nothing: calling it green would move the pointer over
			// every landing it never judged.
			return Externalf("heavy proof judged no checks: the gate program is empty, so there is nothing to prove; %s stays", GreenRef)
		}
		if storeProgress.WholeStepCount() == wholeBefore {
			var reused []string
			if p, _ := ctx.Value(HeavyProgressKey{}).(*HeavyProgress); p != nil {
				reused = p.reused
			}
			for _, check := range checks {
				if !slices.Contains(reused, check.CheckID) {
					storeProgress.stepCheck(ctx, check, true)
				}
			}
		}
		run.Checks = checks
		run.Result = checkresult.Aggregate(checkresult.HeavyOrder, nil).Detail
		classifiedChecks := make([]checkresult.Result, 0, len(run.Checks))
		for i := range run.Checks {
			check := &run.Checks[i]
			if check.BudgetMS > 0 && check.DurationMS > check.BudgetMS {
				check.OverBudgetMS = check.DurationMS - check.BudgetMS
			}
			classified := classifyCheckCtx(ctx, checkresult.Observation{Check: check.CheckID, Source: checkresult.HeavyCheckWord, Word: check.Result})
			if classified.Outcome == checkresult.Unknown && classified.Detail == checkresult.DetailStalled {
				check.Stalls = 1
				retry, err := r.Judge(ctx, dir, check.CheckID)
				if err != nil {
					return err
				}
				if len(retry) != 1 || retry[0].CheckID != check.CheckID {
					return Externalf("stall retry for %s gave no verdict", check.CheckID)
				}
				HeavyStoreStepCheck(ctx, retry[0])
				retryClassified := classifyCheckCtx(ctx, checkresult.Observation{Check: retry[0].CheckID, Source: checkresult.HeavyCheckWord, Word: retry[0].Result})
				if retryClassified.Outcome == checkresult.Unknown && retryClassified.Detail == checkresult.DetailStalled {
					check.Stalls = 2
					check.Result = "fail"
					check.Detail = "second stall on the same tip"
					classified = classifyCheckCtx(ctx, checkresult.Observation{Check: check.CheckID, Source: checkresult.HeavyCheckWord, Word: check.Result})
				} else {
					// A green retry does not erase the first stall, but it is not a failing verdict.
					original := *check
					*check = retry[0]
					check.Stalls = 1
					check.Detail = "first stall; retry: " + check.Result
					check.DurationMS += original.DurationMS
					check.CPUTimeMS += original.CPUTimeMS
					if check.CPUSource == "" {
						check.CPUSource = original.CPUSource
					}
					classified = retryClassified
				}
			}
			// A completed retry is proof too. Persist it before another retry
			// can be interrupted, just like the initial individual checks.
			if err := SaveHeavyCheck(ctx, *check); err != nil {
				return err
			}
			if check.BudgetMS > 0 && check.DurationMS > check.BudgetMS {
				check.OverBudgetMS = check.DurationMS - check.BudgetMS
			}
			classifiedChecks = append(classifiedChecks, classified)
			run.Result = checkresult.Aggregate(checkresult.HeavyOrder, classifiedChecks).Detail
		}
		if r.RepairReproof && run.Result == "green" {
			required, err := heavy.ReadActiveHeavyDeclarationsAtCommit(ctx, r.Root, run.TipSHA)
			if err != nil {
				run.Result = "unknown"
				return err
			}
			for id := range required {
				if !slices.ContainsFunc(run.Checks, func(check HeavyCheck) bool {
					return check.CheckID == id && !check.GoTimedOut && !check.GateFault && check.OutputReadError == "" && check.UnboundPath == "" &&
						classifyCheckCtx(ctx, checkresult.Observation{Check: id, Source: checkresult.HeavyCheckWord, Word: check.Result}).Outcome == checkresult.Pass
				}) {
					run.Result = "unknown"
					return Externalf("repair reproof missing a fresh pass for required check %s", id)
				}
			}
		}
		return nil
	})
	return run, err
}

// hasFastOnlyDeclarations reports whether dir declares at least one valid check in its
// checks directory and zero heavy whole-tree checks.
func hasFastOnlyDeclarations(dir string) bool {
	configured, err := settings.ReadChecksDir(dir)
	if err != nil {
		return false
	}
	entries, err := os.ReadDir(filepath.Join(dir, filepath.FromSlash(configured)))
	if err != nil {
		return false
	}
	total := 0
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(configured), entry.Name()))
		if err != nil {
			return false
		}
		var decl struct {
			ID    string `json:"id"`
			Scope string `json:"scope"`
			Tier  string `json:"tier"`
		}
		if err := json.Unmarshal(raw, &decl); err != nil || decl.ID == "" {
			return false
		}
		if decl.Scope == "tree" && decl.Tier == "heavy" {
			return false
		}
		total++
	}
	return total > 0
}

// OneLogged runs one named check at one immutable commit and returns its log when red.
// It is an explicit focused-check helper; trunk proof never calls it.
func (r HeavyRunner) OneLogged(ctx context.Context, sha, id string) (bool, string, error) {
	ctx = context.WithValue(ctx, HeavyProgressKey{}, (*HeavyProgress)(nil))
	var red bool
	var logPath string
	err := r.inTree(ctx, sha, func(dir string) error {
		checks, err := r.Judge(ctx, dir, id)
		if err != nil {
			return err
		}
		if len(checks) != 1 || checks[0].CheckID != id {
			return Externalf("focused check %s at %s gave no verdict", id, sha)
		}
		classified := classifyCheckCtx(ctx, checkresult.Observation{Check: checks[0].CheckID, Source: checkresult.HeavyCheckWord, Word: checks[0].Result})
		switch classified.Outcome {
		case checkresult.Pass:
		case checkresult.Fail:
			red = true
			logPath = checks[0].LogPath
			if logPath == "" {
				logPath = checks[0].LogRef
			}
		default:
			return Externalf("focused check %s at %s is %s, not a verdict", id, sha, checks[0].Result)
		}
		return nil
	})
	return red, logPath, err
}

// Replay runs one focused check without consulting or publishing attribution state.
func (r HeavyRunner) Replay(ctx context.Context, sha, id, why string) (bool, error) {
	now := r.Now
	if now == nil {
		now = time.Now
	}
	started := now()
	r.progressf("loop: heavy %s replaying at %s (%s)\n", id, ShortSHA(sha), why)
	red, logPath, err := r.OneLogged(ctx, sha, id)
	took := now().Sub(started).Round(time.Second)
	switch {
	case err != nil:
		r.progressf("loop: heavy %s at %s: no verdict after %s, because %v\n", id, ShortSHA(sha), took, err)
	case red && logPath != "":
		r.progressf("loop: heavy %s at %s: red after %s; output: %s\n", id, ShortSHA(sha), took, logPath)
	case red:
		r.progressf("loop: heavy %s at %s: red after %s\n", id, ShortSHA(sha), took)
	default:
		r.progressf("loop: heavy %s at %s: green after %s\n", id, ShortSHA(sha), took)
	}
	return red, err
}

func heavyFirstParentCommits(ctx context.Context, root, base, tip string) ([]string, error) {
	raw, err := heavy.GitOutput(ctx, root, "rev-list", "--first-parent", "--reverse", base+".."+tip)
	if err != nil {
		return nil, err
	}
	return strings.Fields(raw), nil
}

func (r HeavyRunner) progressf(format string, args ...any) {
	if r.Progress != nil {
		r.Progress(fmt.Sprintf(format, args...))
	}
}

func (r HeavyRunner) unrecordedCommits(ctx context.Context, base, tip string) ([]string, error) {
	if r.Store == "" || base == "" || tip == "" || base == tip {
		return nil, nil
	}
	raw, err := heavy.GitOutput(ctx, r.Root, "rev-list", "--first-parent", "--reverse", base+".."+tip)
	if err != nil {
		return nil, err
	}
	var unrecorded []string
	for _, sha := range strings.Fields(raw) {
		has, err := r.HasLandingRecord(ctx, sha)
		if err != nil {
			return nil, err
		}
		if !has {
			unrecorded = append(unrecorded, sha)
		}
	}
	return unrecorded, nil
}

func (r HeavyRunner) HasLandingRecord(ctx context.Context, sha string) (bool, error) {
	if r.Store == "" {
		return true, nil
	}
	s, err := store.OpenRead(ctx, r.Store)
	if err != nil {
		return false, err
	}
	defer s.Close()
	var found bool
	err = s.ReadTx(ctx, func(reader *store.Reader) error {
		var one int
		shas, err := fixer.LandingShas(reader, sha)
		if err != nil {
			return err
		}
		in, args := heavy.InList(shas)
		err = reader.QueryRow(`SELECT 1 FROM landings WHERE trunk_after IN `+in+` AND result = 'landed' LIMIT 1`, args...).Scan(&one)
		if err == nil {
			found = true
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) && !strings.Contains(err.Error(), "no such table") {
			return err
		}
		pinArgs := append([]any{land.LandingKind, land.ResultLanded}, args...)
		err = reader.QueryRow(`SELECT 1 FROM events WHERE kind = ? AND json_extract(payload, '$.result') = ? AND json_extract(payload, '$.fork_pin_commit') IN `+in+` LIMIT 1`, pinArgs...).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) || err != nil && strings.Contains(err.Error(), "no such table") {
			return nil
		}
		found = err == nil
		return err
	})
	return found, err
}

func ReadHeavyStatus(ctx context.Context, root, storePath string) (HeavyStatus, error) {
	return heavy.ReadStatus(ctx, root, storePath)
}

func ReadHeavyStatusForBranch(ctx context.Context, root, storePath, trunkBranch string) (HeavyStatus, error) {
	return heavy.ReadStatusForBranch(ctx, root, storePath, trunkBranch)
}
