package heavyproof

import (
	"sync"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/detachedpool"
	"github.com/mschulkind-oss/tillr-drain/internal/fixerloop"
)

// CutWorktreeLease tracks a lane's active detached cut-worktree checkout from
// the shared warm detached pool until cleanupCutWorktree releases it.
type CutWorktreeLease struct {
	Path    string
	Release func()
}

// State is the per-process heavy-proof bookkeeping one loop keeps: the coalescing mutex,
// the in-flight proof and its wait group, the revert gate's lock and trunk poll interval,
// and the landing counts and tips the proof cadence reads. Its fields are guarded as the
// drain package documents at each use; the zero value is ready.
type State struct {
	// Mu coalesces local heavy triggers and guards Running, Wanted, Attempted and
	// LandingCounts.
	Mu sync.Mutex
	// RevertMu serializes revert and disable landings.
	RevertMu sync.Mutex
	// WG waits for background heavy proofs.
	WG sync.WaitGroup
	// Running reports whether a proof is in flight.
	Running bool
	// ReuseRed is set at startup after adopting an in-place replacement.
	ReuseRed bool
	// LandingCounts is the landings per recent heavy run.
	LandingCounts []int
	// Wanted and Attempted are the newest tip a trigger asked to prove and the tip last tried.
	Wanted, Attempted string
	// FaultRetried is the tip whose open heavy-fault already earned its one cadence-free re-proof.
	FaultRetried string
	// DeferredRetried is the set of tips that already earned their one cadence-free re-proof
	// for a red proof whose repair was deferred to them. It is guarded by Mu and kept for the
	// process lifetime, so a tip bypasses cadence at most once however trunk moves.
	DeferredRetried map[string]bool
	// RedSelectorReconciliations coalesces one-shot targeted proof per failing receipt,
	// unresolved selector set, and trunk tree. Guarded by Mu; clock ticks do not reset it.
	RedSelectorReconciliations map[string]bool
	// SuppressionLogged deduplicates heavy suppression messages by tip. Guarded by Mu.
	SuppressionLogged map[string]bool
	// LastStatus is the proof key (HeavyStatusProofKey) of the last status logged; cap zero still reports distance from green.
	LastStatus string
	// RevertTipPoll optionally shortens the revert gate's trunk poll interval (tests).
	RevertTipPoll time.Duration
	// DefectProbes tracks the last trunk tip and timestamp probed per defect item.
	DefectProbes fixerloop.DefectProbeState
	// DetachedPoolMu guards DetachedPool and CutWorktrees.
	DetachedPoolMu sync.Mutex
	// DetachedPool is the fallback shared warm detached-worktree pool when Loop.cfg.Steps
	// is not a *ProcessSteps.
	DetachedPool *detachedpool.Pool
	// CutWorktrees holds active detached cut-worktree leases keyed by lane ID.
	CutWorktrees map[string]CutWorktreeLease
}
