package wire

import "github.com/mschulkind-oss/tillr/store"

// CheckpointNotRestartedFact is drain.checkpoint-not-restarted's payload.
type CheckpointNotRestartedFact struct {
	LogFrames         int                   `json:"log_frames"`
	LogBytes          int64                 `json:"log_bytes"`
	ConsecutiveCycles int                   `json:"consecutive_cycles"`
	SessionID         string                `json:"session_id,omitempty"`
	FenceTimedOut     bool                  `json:"fence_timed_out"`
	ReadStartsTotal   int                   `json:"read_starts_total"`
	ReadStarts        []store.ReadStartSite `json:"read_starts"`
	OpenReads         []store.OpenReadSite  `json:"open_reads"`
}

// Landing is land.landing's payload.
type Landing struct {
	LandingID         string   `json:"landing_id"`
	ItemID            string   `json:"item_id"`
	RunID             string   `json:"run_id"`
	VerdictID         string   `json:"verdict_id"`
	Result            string   `json:"result"`
	Reason            string   `json:"reason"`
	BaseRef           string   `json:"base_ref,omitempty"`
	BaseSHA           string   `json:"base_sha"`
	HeadSHA           string   `json:"head_sha"`
	TrunkBefore       string   `json:"trunk_before"`
	TrunkAfter        string   `json:"trunk_after"`
	GatedTree         string   `json:"gated_tree"`
	LandedTree        string   `json:"landed_tree"`
	ConflictPaths     []string `json:"conflict_paths"`
	GateSkippedReason string   `json:"gate_skipped_reason"`
	ReplayTip         string   `json:"replay_tip,omitempty"`
	ForkPinCommit     string   `json:"fork_pin_commit,omitempty"`
	Faults            []string `json:"faults,omitempty"`
}

type PreservedFile struct {
	Path         string `json:"path"`
	Added        string `json:"added"`
	Deleted      string `json:"deleted"`
	OutsideFence bool   `json:"outside_fence"`
}
type EndedWorkSaved struct {
	RunID      string          `json:"run_id"`
	ItemID     string          `json:"item_id"`
	ItemState  string          `json:"item_state"`
	LaneID     string          `json:"lane_id"`
	Ref        string          `json:"ref"`
	IndexRef   string          `json:"index_ref,omitempty"`
	Repository string          `json:"repository"`
	Reason     string          `json:"reason"`
	KeptFiles  int64           `json:"kept_files"`
	KeptBytes  int64           `json:"kept_bytes"`
	Files      []PreservedFile `json:"files"`
	IndexFiles []PreservedFile `json:"index_files,omitempty"`
	Unmerged   []string        `json:"unmerged,omitempty"`
	Summary    string          `json:"summary"`

	FilesTotal       int      `json:"files_total,omitempty"`
	FilesOmitted     int      `json:"files_omitted,omitempty"`
	IndexFilesOmit   int      `json:"index_files_omitted,omitempty"`
	UntrackedFiles   int64    `json:"untracked_files,omitempty"`
	UntrackedBytes   int64    `json:"untracked_bytes,omitempty"`
	TopUntrackedDirs []string `json:"top_untracked_dirs,omitempty"`
	SkippedSpecial   []string `json:"skipped_special,omitempty"`
}
type ForkLeftover struct {
	Checkout         string   `json:"checkout"`
	LaneID           string   `json:"lane_id"`
	RunID            string   `json:"run_id"`
	ItemID           string   `json:"item_id"`
	Ref              string   `json:"ref"`
	Holds            string   `json:"holds"`
	UncommittedFiles []string `json:"uncommitted_files,omitempty"`
	UncommittedCount int      `json:"uncommitted_count,omitempty"`
	UnretainedHead   string   `json:"unretained_head,omitempty"`
	DeliveryTip      string   `json:"delivery_tip,omitempty"`
}
type StoreBusyFact struct {
	Operation string `json:"operation"`
	WaitedMS  int64  `json:"waited_ms"`
	SessionID string `json:"session_id,omitempty"`
	At        string `json:"at"`
}
type LoopPassFact struct {
	SessionID  string           `json:"session_id"`
	WallMS     int64            `json:"wall_ms"`
	PhasesMS   map[string]int64 `json:"phases_ms"`
	WriteBytes int64            `json:"write_bytes"`
	// CompletionStepsMS names the steps inside the drain_completions phase. It is
	// separate from PhasesMS and is not part of the sum invariant: the steps
	// subdivide a phase, and a step run outside the pass goroutine may overlap.
	CompletionStepsMS map[string]int64 `json:"completion_steps_ms,omitempty"`
	SlowestStep       string           `json:"slowest_step,omitempty"`
	SlowestStepMS     int64            `json:"slowest_step_ms,omitempty"`
}
type BaseReplayStartedPayload struct {
	BaseSHA       string   `json:"base_sha"`
	ItemID        string   `json:"item_id"`
	RunID         string   `json:"run_id"`
	Checks        []string `json:"checks"`
	ActiveReplays int      `json:"active_replays"`
}
type BaseReplayEndedPayload struct {
	BaseSHA       string   `json:"base_sha"`
	ItemID        string   `json:"item_id"`
	RunID         string   `json:"run_id"`
	Checks        []string `json:"checks"`
	Outcome       string   `json:"outcome"`
	ElapsedMS     int64    `json:"elapsed_ms"`
	ActiveReplays int      `json:"active_replays"`
}
type ProcessCPUEntry struct {
	PID        int    `json:"pid"`
	Role       string `json:"role"`
	CPUPercent int    `json:"cpu_percent"`
	ProcessKey string `json:"process_key"`
}
type ProcessCPUFact struct {
	SessionID           string            `json:"session_id"`
	WindowMS            int64             `json:"window_ms"`
	SelfPID             int               `json:"self_pid"`
	SelfCPUPercent      int               `json:"self_cpu_percent"`
	WatchWaitPID        int               `json:"watch_wait_pid,omitempty"`
	WatchWaitCPUPercent int               `json:"watch_wait_cpu_percent"`
	ViewServePID        int               `json:"view_serve_pid,omitempty"`
	ViewServeCPUPercent int               `json:"view_serve_cpu_percent"`
	MaxCPUPercent       int               `json:"max_cpu_percent"`
	MaxRole             string            `json:"max_role"`
	MaxPID              int               `json:"max_pid"`
	Processes           []ProcessCPUEntry `json:"processes"`
}
type CgroupPidsFact struct {
	SessionID            string `json:"session_id"`
	CgroupPath           string `json:"cgroup_path"`
	Limited              bool   `json:"limited"`
	PidsCurrent          int64  `json:"pids_current"`
	PidsMax              int64  `json:"pids_max"`
	PidsPeak             int64  `json:"pids_peak"`
	UtilizationPct       int64  `json:"utilization_pct"`
	UtilizationBps       int64  `json:"utilization_bps"`
	ForkFailuresMax      int64  `json:"fork_failures_max"`
	ForkFailuresMaxDelta int64  `json:"fork_failures_max_delta"`
}
type HeavyProgressFact struct {
	TipSHA         string `json:"tip_sha"`
	Phase          string `json:"phase"`
	CheckID        string `json:"check_id,omitempty"`
	Outcome        string `json:"outcome,omitempty"`
	FailingChecks  string `json:"failing_checks,omitempty"`
	FailureSummary string `json:"failure_summary,omitempty"`
	FixerID        string `json:"fixer_id,omitempty"`
	CancelReason   string `json:"cancel_reason,omitempty"`
}
type FixerProof struct {
	FixerItem string   `json:"fixer_item"`
	Green     string   `json:"green"`
	ProvedAt  string   `json:"proved_at"`
	Checks    []string `json:"checks"`
}
type ItemFaultHold struct {
	ItemID           string `json:"item_id"`
	RunID            string `json:"run_id,omitempty"`
	LaneID           string `json:"lane_id,omitempty"`
	HeadSHA          string `json:"head_sha,omitempty"`
	WorkerHeadSHA    string `json:"worker_head_sha,omitempty"`
	Reason           string `json:"reason"`
	Detail           string `json:"detail"`
	GateDigest       string `json:"gate_digest,omitempty"`
	RetryAck         string `json:"retry_ack,omitempty"`
	RepeatConflictID string `json:"repeat_conflict_id,omitempty"`
	// Clearing fact (design §5.4): ClearKind is "check-and-commit", "item" or "none"; empty
	// on a hold recorded before it was declared. ClearChecks is comma-joined check IDs,
	// ClearCommit the commit the check must contain, ClearItem the item that must land.
	ClearKind   string `json:"clear_kind,omitempty"`
	ClearChecks string `json:"clear_checks,omitempty"`
	ClearCommit string `json:"clear_commit,omitempty"`
	ClearItem   string `json:"clear_item,omitempty"`
	AtMS        int64  `json:"-"`
	Seq         int64  `json:"-"`
}

// RefusalCause is one cause entry in a drain.refusal payload.
type RefusalCause struct {
	Cause string `json:"cause"`
}

// ObstacleHold is a drain.obstacle-hold payload reduced to the fields the shipped rule reads.
type ObstacleHold struct {
	ItemID string            `json:"item_id"`
	RunID  string            `json:"run_id"`
	Kind   string            `json:"kind"`
	Fields map[string]string `json:"fields"`
	Reason string            `json:"reason"`
	Mover  string            `json:"mover"`
	Action string            `json:"action"`
}

// ObstacleClear is a drain.obstacle-hold-cleared payload.
type ObstacleClear struct {
	ItemID string `json:"item_id"`
	RunID  string `json:"run_id,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// OperatorHold is a drain.operator-hold payload: an item's hold first took a reason the
// operator moves. Reason and Mover come from the same table `tillr drain why` reads.
type OperatorHold struct {
	ItemID string `json:"item_id"`
	Reason string `json:"reason"`
	Mover  string `json:"mover"`
	Class  string `json:"class,omitempty"`
}

// OperatorClear is a drain.operator-hold-cleared payload: the item left the hold Reason.
type OperatorClear struct {
	ItemID string `json:"item_id"`
	Reason string `json:"reason,omitempty"`
}

// RunningWithoutRun is a drain.running-without-run payload: the drain still counts the item
// as running, but its last run (RunID) has no live process and has been gone past Grace.
// RunState is "ended" (a terminal runs row) or "no-run-record".
type RunningWithoutRun struct {
	ItemID   string `json:"item_id"`
	RunID    string `json:"run_id,omitempty"`
	RunState string `json:"run_state,omitempty"`
	Since    string `json:"since,omitempty"`
	Grace    string `json:"grace,omitempty"`
}

// RunningWithoutRunClear is a drain.running-without-run-cleared payload.
type RunningWithoutRunClear struct {
	ItemID string `json:"item_id"`
}
