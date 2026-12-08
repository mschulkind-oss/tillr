// Package wire mirrors the event kind names, reason strings and payload shapes
// that tillr-watch's rule tests feed to the evaluator.
//
// tillr-watch must not import the utilities that produce these events: that
// would link their packages into the watcher. The kind names are pinned by the
// event contract manifest in tools/tillr/eventcontract, and each producing
// module pins its own slice there. These mirrors carry only the wire fields the
// rule fixtures use, so a fixture builds a payload without importing a producer.
package wire

const (
	LoopPassKind               = "drain.loop-pass"
	StoreBusyKind              = "drain.store-busy"
	ProcessCPUKind             = "drain.process-cpu"
	CgroupPidsKind             = "drain.cgroup-pids"
	TmpUsageKind               = "drain.tmp-usage"
	RunScratchProcessKind      = "drain.run-scratch-process"
	CheckpointNotRestartedKind = "drain.checkpoint-not-restarted"
	ForkLeftoverKind           = "drain.fork-leftover"
	HeavyProgressKind          = "drain.heavy-progress"
	HeavyFaultKind             = "drain.heavy-fault"
	FastGateTimingKind         = "drain.fast-gate-timing"
	ReadFaceTimingKind         = "drain.read-face-timing"
	BaseReplayStartedKind      = "drain.base-replay-started"
	BaseReplayEndedKind        = "drain.base-replay-ended"
	FixerAttachedKind          = "drain.fixer-attached"
	FixerProvedKind            = "drain.fixer-proved"
	RevertKind                 = "drain.revert"
	RefusalKind                = "drain.refusal"
	ItemFaultHeldKind          = "drain.item-fault"
	GateStartedKind            = "gate.started"
	GateStoppedKind            = "gate.stopped"
	GateVerdictKind            = "drain.gate-verdict"
	// LegacyGateVerdictKind is the name the drain wrote the same event under before it
	// took GateVerdictKind. Rows under it stay in every store, so rules read both.
	LegacyGateVerdictKind            = "gate.verdict"
	LandingKind                      = "land.landing"
	AllocateKind                     = "run.allocate"
	BuildStartedKind                 = "drain.build-started"
	StopRequestedKind                = "drain.stop-requested"
	ObstacleHeldKind                 = "drain.obstacle-hold"
	ObstacleClearedKind              = "drain.obstacle-hold-cleared"
	OperatorHeldKind                 = "drain.operator-hold"
	OperatorClearedKind              = "drain.operator-hold-cleared"
	RunningWithoutRunKind            = "drain.running-without-run"
	RunningWithoutRunClearKind       = "drain.running-without-run-cleared"
	InvariantAlertKind               = "drain.invariant-alert"
	InvariantAlertClearKind          = "drain.invariant-alert-cleared"
	WorktreeBudgetOvershootKind      = "drain.worktree-budget-overshoot"
	WorktreeBudgetOvershootClearKind = "drain.worktree-budget-overshoot-cleared"
	UpdateKind                       = "item.update"
	ConflictKind                     = "item.conflict"
)

// Refusal subjects and reasons recorded on drain.refusal events.
const (
	RefusalGate            = "gate"
	RefusalVerifyNotDone   = "verify-not-done"
	RefusalVerifyNoVerdict = "verify-no-verdict"
	RefusalConflict        = "conflict"
	RefusalNodeOutput      = "node-output-missing"
	RefusalPlanOutput      = "plan-output-unparseable"
	RefusalTrunkAlreadyRed = "trunk-already-red"
	ReasonEvalFailed       = "eval-failed"
	ReasonJudgeUnreadable  = "judge-unreadable"

	// RepeatedRefusalThreshold is the shipped repeated-refusal rule's count.
	RepeatedRefusalThreshold = 2
)

// Loop stop reasons recorded on drain.loop-ended.
const (
	StopOperatorStop = "operator-stop"
	StopFault        = "fault"
)

// Process roles named in drain.process-cpu.
const (
	ProcessRoleDrainLoop = "drain-loop"
	ProcessRoleWatchWait = "tillr-watch-wait"
	ProcessRoleViewServe = "tillr-view-serve"
)

// Landing results recorded on land.landing.
const (
	ResultLanded         = "landed"
	ResultSquashConflict = "squash-conflict"
	ResultRefused        = "refused"
)

// TrunkFixerID names the fixer item filed for a red trunk commit.
func TrunkFixerID(sha string) string {
	const prefix, length = "fixer-main-", 12
	if len(sha) > length {
		sha = sha[:length]
	}
	return prefix + lower(sha)
}

func lower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}
