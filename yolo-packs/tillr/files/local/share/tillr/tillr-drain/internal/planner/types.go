package planner

import (
	"context"
	"fmt"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/bgactors"
	"github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr-drain/internal/desk"
	"github.com/mschulkind-oss/tillr-drain/internal/diagnosis"
	"github.com/mschulkind-oss/tillr-drain/internal/docintake"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/flowgraph"
	"github.com/mschulkind-oss/tillr-drain/internal/holdcause"
	"github.com/mschulkind-oss/tillr-drain/internal/judgesettle"
	"github.com/mschulkind-oss/tillr-drain/internal/lanepool"
	"github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/stager"
	"github.com/mschulkind-oss/tillr-drain/internal/worktreebudget"
	"github.com/mschulkind-oss/tillr-drain/ownercriteria"
	"github.com/mschulkind-oss/tillr-drain/workflow"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	CandidateDiscardedKind = "drain.candidate-discarded"
	CandidateGatedKind     = "drain.gated"
	JudgeLandedKind        = "drain.judge.landed"
	// DefaultNodeTimeoutMS is the default 45-minute wall timeout (2,700,000 ms) applied to
	// workflow nodes when no explicit stage or policy timeout is set, ensuring every run
	// holds a finite lease expiry rather than an unbounded lease.
	DefaultNodeTimeoutMS = 45 * 60 * 1000
	// DefaultClassifyTimeoutMS is the default 15-minute wall timeout (900,000 ms) applied to
	// classify stages when no stricter stage or policy timeout is set, ensuring classify runs
	// always hold a finite lease expiry rather than an unbounded lease.
	DefaultClassifyTimeoutMS = 15 * 60 * 1000
	// DefaultClassifyMaxTurns caps the classify seat turn budget (45 turns) so
	// write_paths classification has enough room to inspect multi-package requests
	// without spinning into unbounded turn loops.
	DefaultClassifyMaxTurns = 45
)

// IsEvalSeat reports whether seat is an evaluation/planning seat subject to the
// tightened evaluation timeout ceiling (verify, review, docs, plan).
func IsEvalSeat(seat string) bool {
	switch seat {
	case "verify", "review", "docs", "plan":
		return true
	default:
		return false
	}
}

// ResolveStageTimeoutMS returns the effective wall timeout in milliseconds for a
// workflow stage, always returning a strictly positive finite timeout (> 0) so
// no run can hold an unbounded lease:
//   - stage.TimeoutMS if positive;
//   - for read-only/lightweight seats (classify, scout), a finite ceiling of
//     defaultNodeTimeoutMS (or DefaultNodeTimeoutMS when defaultNodeTimeoutMS <= 0),
//     preserving any stricter positive currentTimeoutMS;
//   - for evaluation seats (verify, review, docs, plan), defaultNodeTimeoutMS acts
//     as both the default and ceiling over longer policy timeouts (while preserving
//     any stricter positive currentTimeoutMS), falling back to DefaultNodeTimeoutMS
//     when both defaultNodeTimeoutMS <= 0 and currentTimeoutMS <= 0;
//   - for all other seats (build, design, or any custom/unknown seat),
//     currentTimeoutMS if positive, else defaultNodeTimeoutMS if positive, else
//     DefaultNodeTimeoutMS.
func ResolveStageTimeoutMS(stage workflow.WorkflowStage, currentTimeoutMS, defaultNodeTimeoutMS int) int {
	if stage.TimeoutMS > 0 {
		return stage.TimeoutMS
	}
	fallback := defaultNodeTimeoutMS
	if fallback <= 0 {
		fallback = DefaultNodeTimeoutMS
	}
	if stage.Seat == "classify" || stage.Seat == "scout" {
		if currentTimeoutMS > 0 && currentTimeoutMS < fallback {
			return currentTimeoutMS
		}
		return fallback
	}
	if IsEvalSeat(stage.Seat) {
		if defaultNodeTimeoutMS > 0 {
			if currentTimeoutMS <= 0 || currentTimeoutMS > defaultNodeTimeoutMS {
				return defaultNodeTimeoutMS
			}
			return currentTimeoutMS
		}
		if currentTimeoutMS > 0 {
			return currentTimeoutMS
		}
		return DefaultNodeTimeoutMS
	}
	if currentTimeoutMS > 0 {
		return currentTimeoutMS
	}
	return fallback
}

// WithItemTimeout returns stage with the item's own timeout when stage is a write stage that
// is not on an evaluation seat, and stage unchanged otherwise. Pass its result to
// ResolveStageTimeoutMS when building a run request. Never store it in d.Workflow: a returned
// item runs its stored graph again, and must then follow the item's current timeout.
func (d Decision) WithItemTimeout(stage workflow.WorkflowStage) workflow.WorkflowStage {
	if d.ItemTimeoutMS > 0 && stage.Kind == "agent" && stage.Access == "write" && !IsEvalSeat(stage.Seat) {
		stage.TimeoutMS = d.ItemTimeoutMS
	}
	return stage
}

// ResolveStageMaxTurns returns the effective turn cap for a workflow stage.
// On the classify seat it enforces a ceiling of DefaultClassifyMaxTurns while
// preserving any stricter positive currentMaxTurns already set by policy.
func ResolveStageMaxTurns(stage workflow.WorkflowStage, currentMaxTurns int) int {
	if stage.Seat == "classify" {
		if currentMaxTurns > 0 && currentMaxTurns < DefaultClassifyMaxTurns {
			return currentMaxTurns
		}
		return DefaultClassifyMaxTurns
	}
	return currentMaxTurns
}

// ExpressBounded reports whether the express pool has a limit, including a limit of zero.
func (t Pass) ExpressBounded() bool { return t.ExpressLimit > 0 || t.ExpressLimitSet }

// DerivedPathInputs names the settings revision each side loaded and the normalized
// patterns of the paths the lander regenerates. The patterns apply only while the two
// revisions are the same (D-FP11).
type DerivedPathInputs struct {
	PlannerRevision string
	LanderRevision  string
	Patterns        []string
}

const (
	PassSnapshotLoad           = "snapshot_load"
	PassFrontierReadiness      = "frontier_readiness"
	PassConflictHoldProjection = "conflict_hold_projection"
	PassDecisionPlanning       = "decision_planning"
	PassGitWorktreeProbes      = "git_worktree_probes"
)

// Pass is the pure planner's input. The store supplies lanes when none are offered.
// MaxDispatches optionally limits a simulation; the live loop never sets it.
// Now optionally supplies observation metadata, never an identity.
type Pass struct {
	// Profile optionally records planner wall, CPU, store, Git, child-wait and work-count
	// attribution. Nil leaves the ordinary planning path unchanged.
	Profile *PlanProfile `json:"-"`
	// PassSubphase switches the caller's exclusive timing bucket; nil skips timing.
	PassSubphase func(string) `json:"-"`
	// ObserveQueue records claim and idle facts from the same snapshot as the items.
	ObserveQueue func(*store.Reader, map[string]item.WaitingOn) error `json:"-"`
	// ObserveDispatchScope receives admission from the planner snapshot, independent
	// of the hold reasons the planner reports. A nil map means no scope is active.
	ObserveDispatchScope func(admitted map[string]bool) `json:"-"`
	// ObserveRefusedRetryVersion carries the in-process withdrawal fence outside decision JSON.
	ObserveRefusedRetryVersion func(decisionID string, requestedAt int64) `json:"-"`
	// CheckQueuedPlan verifies the final decisions for queued items with an unused lane.
	CheckQueuedPlan func([]string, []record.Envelope) error `json:"-"`
	// Comments is the repository's shared settings, not a caller-supplied pass field.
	Comments *settings.Comments `json:"-"`
	// Mechanic is the repository's [mechanic] settings, not a caller-supplied pass field.
	Mechanic *settings.MechanicSettings `json:"-"`
	// ExpressLimit is the [lanes] express cap on concurrent express agents in item-worktree
	// mode. Zero leaves express work uncapped unless ExpressLimitSet is true.
	ExpressLimit int `json:"-"`
	// ExpressLimitSet makes ExpressLimit binding at zero: an operator's saved express
	// target of 0 stops new express starts, where an unset limit leaves them uncapped.
	ExpressLimitSet bool `json:"-"`
	// ExtraActiveRuns carries live agent runs tracked in-memory outside lane leases
	// (such as alert triage and post-gate review readers) for cap accounting.
	ExtraActiveRuns []ActiveRun `json:"-"`
	// BackendCaps, SeatCaps and WorkCaps optionally override the resolved caps for tests.
	BackendCaps map[string]int `json:"-"`
	SeatCaps    map[string]int `json:"-"`
	WorkCaps    map[string]int `json:"-"`
	// Operator examination considers one item's next step while still reading
	// every existing lane reservation and readiness dependency. It must not
	// allocate free lanes to sibling plans that this command will not execute.
	ExamineItem string `json:"-"`
	// ExamineItems narrows planning to an explicit set of items (for example,
	// a freshly settled candidate plus active interactive requests that could
	// contend for its lane) without scanning finished history or unrelated items.
	ExamineItems map[string]bool `json:"-"`
	// LiveQuestions, when set, answers why's question-state inspection (QuestionHoldState)
	// from the live tree instead of a stale saved index. Not a caller-supplied pass field.
	LiveQuestions docintake.QuestionSource `json:"-"`
	// OwnerMigration permits only the deterministic conversion of a legacy owner report.
	OwnerMigration bool `json:"-"`
	// LoopHolds is the running loop's own in-memory holds (Loop.held), keyed by item, with
	// the reason. The planner holds these items before it offers any lane, so a lane is
	// never given to an item the loop will not stage and kept from the next item in order.
	LoopHolds map[string]string `json:"-"`
	// The legacy loop shares one ref observation between dependency planning and
	// base selection for new starts. Standalone and settlement plans need no snapshot.
	StartRefs  *StartRefs                `json:"-"`
	DocPrereqs *bgactors.DocPrereqsCache `json:"-"`
	// OwnExaminationLane and OwnExaminationRunID let an in-flight settle examination
	// ask what the planner would decide once its own lease ends, without clearing
	// that lease before the gate claim commits.
	OwnExaminationLane  string `json:"-"`
	OwnExaminationRunID string `json:"-"`
	SessionID           string `json:"-"`
	// GatesInFlight is the planning pass's observation, not a concurrency cap.
	GatesInFlight       int                `json:"gates_in_flight,omitempty"`
	BaseReplaysInFlight []ExclusiveBlocker `json:"-"`
	TrunkProofInFlight  string             `json:"-"`
	FullProofPending    bool               `json:"full_proof_pending,omitempty"`
	// Build is supplied by a loop so the snapshot identifies that running binary.
	Build *BuildStamp `json:"-"`
	// DerivedPaths is the trusted regenerator declaration both this planner and the lander
	// loaded. The zero value excludes nothing from a conflict set.
	DerivedPaths DerivedPathInputs `json:"-"`
	// WorkflowDefaults comes from settings.Read, never from a caller-supplied pass.
	WorkflowDefaults map[string]string `json:"-"`
	// SyncRoadmaps carries the loop's running [sync] roadmaps so planning does not
	// re-read .tillr.toml from disk on every pass.
	SyncRoadmaps *[]string `json:"-"`
	// ProseRewrite carries the loop's running [prose] rewrite so planning does not
	// re-read .tillr.toml from disk on every pass.
	ProseRewrite *bool `json:"-"`
	// BriefTemplate is the loop's actual staging input, not a stored tick field.
	// A standalone plan with no stager compares the retained template instead.
	BriefTemplate *string `json:"-"`
	Root          string  `json:"-"`
	// LaneRoot is the lane root that run durable dirs live under, used to find a live
	// offer-check marker when a run's WorkingDir is relative to its lane.
	LaneRoot  string `json:"-"`
	StorePath string `json:"-"`
	// RunFaces is a fixed process observation supplied by the live loop.
	// The planner does not consult the process table, even with StorePath set.
	RunFaces map[string]bool `json:"-"`
	// LiveRunIDs is the set of run IDs a live process carries, read by the caller
	// (procguard). Nil means liveness is unknown: a row with no live PID keeps its berth.
	LiveRunIDs       map[string]bool          `json:"-"`
	Now              string                   `json:"now"`
	AvailableLanes   *[]string                `json:"available_lanes"`
	WorktreeSnapshot *worktreebudget.Snapshot `json:"worktrees,omitempty"`
	// ItemWorktrees plans dispatches into item-owned directories (<lane-root>/<item-id>)
	// instead of pool lanes. Off by default; AvailableLanes still supplies the
	// running-agent limit count.
	ItemWorktrees bool `json:"item_worktrees,omitempty"`
	// ClassifyUnanchored makes an unanchored repository request classify its write_paths
	// before a lane is allocated, even with no fork catalog. Off by default.
	ClassifyUnanchored bool `json:"classify_unanchored,omitempty"`
	// DisableFilingRead skips pre-worker filing flaw reads when set by test fixtures.
	DisableFilingRead bool `json:"disable_filing_read,omitempty"`
	// OutLanes are the lanes a staging refusal took out of rotation. A node waiting to
	// start on one is planned onto a free lane.
	OutLanes             map[string]bool                                 `json:"-"`
	DiagnosisProbe       func(diagnosis.ProbeSpec) diagnosis.ProbeResult `json:"-"`
	DiagnosisProbeCache  *diagnosis.ProbeCache                           `json:"-"`
	EnableTier1Probes    bool                                            `json:"-"`
	GetEnv               func(string) string                             `json:"-"`
	ReopenGate           map[string]int                                  `json:"-"`
	DefaultNodeTimeoutMS int                                             `json:"default_node_timeout_ms,omitempty"`
	MaxDispatches        *int                                            `json:"max_dispatches"`
	PolicyRef            string                                          `json:"policy_ref"`
}

// At is the tick's injected clock, parsed. It is the only clock this face reads: every
// decision's created_at is stamped from it. Decision, run and transition identities
// instead come from the item's attempt and positions.
func (t Pass) At() (time.Time, error) {
	if t.Now == "" {
		return time.Unix(0, 0).UTC(), nil
	}
	at, err := time.Parse(time.RFC3339, t.Now)
	if err != nil {
		return time.Time{}, drainmodel.Usagef("now %q is not an RFC 3339 timestamp: %v", t.Now, err)
	}
	return at.UTC(), nil
}

// Check refuses a tick the face cannot honour, before the store is read.
func (t Pass) Check() error {
	if _, err := t.At(); err != nil {
		return err
	}
	if t.MaxDispatches != nil && *t.MaxDispatches < 0 {
		return drainmodel.Usagef("max_dispatches %d is negative: a tick dispatches zero or more items", *t.MaxDispatches)
	}
	return nil
}

func (t Pass) PlansItem(id string, work *PendingWork) bool {
	if t.ExamineItem != "" && t.ExamineItem != id {
		return false
	}
	if len(t.ExamineItems) > 0 && !t.ExamineItems[id] {
		return false
	}
	return true
}

// Decision is the drain.decision payload: design §5.5's field list.
type Decision struct {
	BreakerGeneration    *runhistory.CircuitBreakerReset `json:"breaker_generation,omitempty"`
	RunRecoveryEscalated bool                            `json:"run_recovery_escalated,omitempty"`
	BreakerTriage        bool                            `json:"breaker_triage,omitempty"`
	BreakerMayAmend      bool                            `json:"breaker_may_amend,omitempty"`
	// BreakerEnvironment is the mechanic environment captured when the run was dispatched (D-MC12).
	BreakerEnvironment *MechanicEnvironment `json:"breaker_environment,omitempty"`
	BreakerBinding     *BreakerBinding      `json:"breaker_binding,omitempty"`
	BreakerRetryRunID  string               `json:"breaker_retry_run_id,omitempty"`

	BreakerRetryBrief   string                        `json:"breaker_retry_brief,omitempty"`
	NodeSession         *flowgraph.NodeSessionBinding `json:"node_session,omitempty"`
	SessionHandoff      string                        `json:"session_handoff,omitempty"`
	WorkerSessionReason string                        `json:"worker_session_reason,omitempty"`
	BackendMove         *policy.BackendMove           `json:"backend_move,omitempty"`
	// Parallel lists sibling readers claimed with this node; the item retains one pending owner.
	Parallel []Decision `json:"parallel,omitempty"`
	// BuildRestartFrom is the interrupted reader whose face must end before this
	// replacement uses its shared lane. It is drain-owned, never a run field.
	BuildRestartFrom string `json:"build_restart_from,omitempty"`
	// Designer is the row read when the session choice was made, not a later reread.
	DeskDocument      string             `json:"desk_document,omitempty"`
	Designer          *desk.LastDesigner `json:"-"`
	DesignerSessionID string             `json:"designer_session_id,omitempty"`
	DesignerReason    string             `json:"designer_reason,omitempty"`
	NodeStartRunID    string             `json:"node_start_run_id,omitempty"`
	WorkflowRestart   bool               `json:"workflow_restart,omitempty"`
	UnreadFooter      string             `json:"unread_footer,omitempty"`
	// UnreadReportRestart says this run is the one restart a node gets for an unreadable
	// report: a second unreadable ending takes the report-missing refusal, not a restart.
	UnreadReportRestart bool `json:"unread_report_restart,omitempty"`
	// ClassifyRetried marks the one restart a read-only classify node gets after a declared-output
	// write fault or an invalid obstacle; a repeat settles as an infrastructure fault for whale.
	ClassifyRetried bool `json:"classify_retried,omitempty"`
	// ClassifyRetry is the reason the classify restart is retried: "output-write", or
	// "invalid-obstacle: <problem>". It becomes a notice in the restarted node's brief.
	ClassifyRetry string `json:"classify_retry,omitempty"`
	// OrphanedRestart marks the one orphan replay allowed for a conflict-answer node.
	OrphanedRestart bool `json:"orphaned_restart,omitempty"`
	// OrphanedRepeat routes a consecutive orphan of that replay into fault settlement.
	OrphanedRepeat    bool                `json:"orphaned_repeat,omitempty"`
	NodeInfraFailures int                 `json:"node_infra_failures,omitempty"`
	WorkflowRelease   bool                `json:"workflow_release,omitempty"`
	FreshNodeStage    bool                `json:"fresh_node_stage,omitempty"`
	Workflow          *flowgraph.Workflow `json:"workflow,omitempty"`
	// ItemTimeoutMS is the item's own wall timeout as this attempt was planned, 0 for none.
	// Workflow keeps its own timeouts; WithItemTimeout applies this one to each request.
	ItemTimeoutMS         int                    `json:"item_timeout_ms,omitempty"`
	SelectedWorkflow      string                 `json:"selected_workflow,omitempty"`
	WorkflowSource        string                 `json:"workflow_source,omitempty"`
	NodeIndex             int                    `json:"node_index,omitempty"`
	NodeBaseSHA           string                 `json:"node_base_sha,omitempty"`
	PreviousReport        string                 `json:"previous_report,omitempty"`
	ConflictID            string                 `json:"conflict_id,omitempty"`
	BlockConflict         *item.Conflict         `json:"block_conflict,omitempty"`
	ConflictAnswerOnTrunk bool                   `json:"conflict_answer_on_trunk,omitempty"`
	SplitCall             *item.SplitCall        `json:"split_call,omitempty"`
	RewriteCall           *item.RewriteCall      `json:"rewrite_call,omitempty"`
	FilingRead            bool                   `json:"filing_read,omitempty"`
	AuxiliaryFingerprint  string                 `json:"auxiliary_fingerprint,omitempty"`
	RewriteWorkflow       *flowgraph.Workflow    `json:"rewrite_workflow,omitempty"`
	RewriteNodeIndex      int                    `json:"rewrite_node_index,omitempty"`
	RewriteNodeBase       string                 `json:"rewrite_node_base,omitempty"`
	RewriteAttempt        int                    `json:"rewrite_attempt,omitempty"`
	RewritePreviousReport string                 `json:"rewrite_previous_report,omitempty"`
	RewriteProposal       bool                   `json:"rewrite_proposal,omitempty"`
	RewriteCandidate      *judgesettle.Candidate `json:"rewrite_candidate,omitempty"`
	EditRevision          int                    `json:"edit_revision,omitempty"`
	LeftUndone            []item.LeftUndoneEntry `json:"left_undone,omitempty"`
	LeftUndoneCandidate   *judgesettle.Candidate `json:"left_undone_candidate,omitempty"`
	LeftUndoneWorkflow    *flowgraph.Workflow    `json:"left_undone_workflow,omitempty"`
	LeftUndoneNodeIndex   int                    `json:"left_undone_node_index,omitempty"`
	LeftUndoneNodeBase    string                 `json:"left_undone_node_base,omitempty"`
	RepeatedUnfixed       *VerifyRepeatedUnfixed `json:"repeated_unfixed,omitempty"`
	SplitDonor            *item.SplitDonor       `json:"split_donor,omitempty"`
	Inputs                *runhistory.RunInputs  `json:"inputs,omitempty"`
	// Cause is a post-run hold's cause statement (internal/holdcause): the failed stage,
	// the normalized error and the held run's dispatch-time inputs.
	Cause *holdcause.Statement `json:"cause,omitempty"`
	// DiagnosisInputsHash and DiagnosisSession ride with Cause so the failure the hold
	// states is recorded under the lane's own inputs hash and the current drain session.
	DiagnosisInputsHash   string                 `json:"diagnosis_inputs_hash,omitempty"`
	DiagnosisSession      string                 `json:"diagnosis_session,omitempty"`
	DiagnosisProbeFailure *diagnosis.ProbeResult `json:"diagnosis_probe_failure,omitempty"`

	// ReusedNodes are the read-only nodes a retry keeps from attempt ReusedAttempt: they
	// passed there, no write node had run, so the new attempt starts at the first node not
	// kept and records each kept one in node_reused at claim (retainedReaders).
	ReusedNodes   []string `json:"reused_nodes,omitempty"`
	ReusedAttempt int      `json:"reused_attempt,omitempty"`

	DesignContinuationFrom string `json:"design_continuation_from,omitempty"`
	DesignContinuationHead string `json:"design_continuation_head,omitempty"`
	// AnswerRunID is the conflict-answer run whose staged outputs (amendment-statement.json)
	// the check node that follows it is staged with.
	AnswerRunID string `json:"answer_run_id,omitempty"`

	// DispatchBuild is the loop build that planned a dispatch whose decision carries no
	// Inputs (a design-seat or owner-question dispatch). The dispatch fact records it as
	// its TillrBuild, so the dispatch records which build started it.
	DispatchBuild string `json:"dispatch_build,omitempty"`
	IntakeSource  string `json:"-"`
	// Readmitted marked a dispatch the removed input-change rule allowed. No pass writes
	// it since the owner's ruling of 2026-11-17; recorded decisions still carry it.
	Readmitted bool `json:"readmitted,omitempty"`
	// Returned is the earlier run's ending a dispatch carries back to the item's worker:
	// a gate refusal, a run that committed nothing, a fence escape or a refused landing.
	// Staging writes it into the brief (returnedBrief). It is nil on every other decision.
	Returned *ReturnedEnding `json:"returned,omitempty"`
	// RetryCandidate restores recorded judge/obstacle work without resuming its session
	// or requiring a new code commit. Detail remains visible when the work is missing.
	RetryCandidate *RetryCandidate `json:"retry_candidate,omitempty"`
	// RepeatedCall is the repeating-call ending this dispatch answers: the earlier run
	// whose session pi ended because the model kept repeating one identical call. Staging
	// writes it into the brief (repeatedCallBrief), and a run dispatched with it that ends
	// the same way holds rather than starting another session (repeatingRoute).
	RepeatedCall *runhistory.RepeatedCall `json:"repeated_call,omitempty"`
	// TransitionID identifies (item, attempt, from, to), independently of the tick's
	// clock. Attempt is one more than the item's count of terminal runs, including
	// failover runs. Positions use the design's closed set: queued, running, candidate,
	// landed, held. A hold has no destination: it records a position, not a transition.
	Position           string `json:"position"`
	Transition         string `json:"transition"`
	TransitionID       string `json:"transition_id"`
	Attempt            int    `json:"attempt"`
	PostLandingAttempt int    `json:"post_landing_attempt,omitempty"`
	From               string `json:"from"`
	To                 string `json:"to,omitempty"`
	// PassID names the observing pass; it does not change the transition's identity.
	PassID     string       `json:"pass_id,omitempty"`
	DecisionID string       `json:"decision_id"`
	ItemID     string       `json:"item_id"`
	Kind       string       `json:"kind,omitempty"`
	Action     string       `json:"action"`
	Reason     string       `json:"reason"`
	DueAt      *int64       `json:"due_at,omitempty"`
	LaneID     string       `json:"lane_id,omitempty"`
	RunRequest *run.Request `json:"run_request,omitempty"`
	// LiveContinuation distinguishes a running segment from its previous finish.
	LiveContinuation bool `json:"-"`
	// RetryID names the operator's authorization a `retry` decision spends, and the
	// SupersedesRunID names the run that authorization supersedes. A hold that refuses the
	// claim — `retry-judged`, `retry-unjudged` — names the same pair, so an
	// operator reading why their authorization did not hold can see what it named. A first
	// dispatch and every other hold leave both empty.
	RetryID         string `json:"retry_id,omitempty"`
	SupersedesRunID string `json:"supersedes_run_id,omitempty"`
	// RetryRequestedAt is the refused authorization instance's requested_at in ms, the version
	// the drain withdraws. It is in-memory only: the withdrawal runs in the same pass.
	RetryRequestedAt int64 `json:"-"`
	// DeferredBy names the resource hold's blocker, such as a fork owner,
	// the trunk's fixer, or a closed backend.
	DeferredBy string `json:"deferred_by,omitempty"`
	// CapHold names the specific backend, seat, or pool cap holding a waiting item.
	CapHold string `json:"cap_hold,omitempty"`
	// CycleResolution records why the planner broke a wait cycle in this item's favor.
	CycleResolution string `json:"cycle_resolution,omitempty"`
	// ContendedPaths are the files a ReasonPathHeld hold overlaps with DeferredBy's claim.
	ContendedPaths []string `json:"contended_paths,omitempty"`
	// AntiCollision explains the soft disjoint preference behind a dispatch.
	AntiCollision *AntiCollision `json:"anti_collision,omitempty"`
	// Backend holds carry the closure evidence and what can reopen the backend.
	BackendHoldCause string `json:"backend_hold_cause,omitempty"`
	BackendHoldMover string `json:"backend_hold_mover,omitempty"`
	// InfrastructureFrom links a reopened dispatch to the run it can resume.
	InfrastructureFrom string `json:"infrastructure_from,omitempty"`
	// QuestionID names the question a `question-open` hold is waiting on: the first
	// unanswered question in the design document's own order, as Vantage's index reports it.
	// It is empty for every other hold and for every dispatch, so an operator who reads one
	// decision can follow the hold to the question rather than to the section.
	QuestionID string `json:"question_id,omitempty"`
	// QuestionRefs lists every question an item recorded as waiting on that is still open,
	// as `<doc>#<id>` in the item's own order. QuestionID is its first entry's id, kept for
	// readers that predate the list. Items with no recorded waits hold on the document's
	// first unanswered question and leave this empty.
	QuestionRefs []string `json:"question_refs,omitempty"`
	// ConditionKeys names the outside conditions a `condition-wait` hold is waiting on, in
	// key order. It is empty for every other hold and for every dispatch.
	ConditionKeys []string `json:"condition_keys,omitempty"`
	// Seat is the seat the item asked for, recorded beside the request it produced. It is
	// what explains the request's backend and the model in its argv: the policy mapped this
	// seat to that backend, and the backend names its model, so a decision read back later
	// answers "why this model" without the policy that happened to be live when it was
	// planned. Empty for an item that asked for no seat.
	Seat string `json:"seat,omitempty"`
	// SelectSeat marks a fresh backend choice, as opposed to a continuation.
	SelectSeat bool `json:"select_seat,omitempty"`
}

// ItemRow is the item state this face reads: the columns a decision turns on, and the
// rank that decides the order the decisions come in.
type ItemRow struct {
	OwnerOwed *ownercriteria.OwnerCriterion
	// Express is read from the stored definition before workflow seat routing.
	Express       bool
	StoredExpress bool
	// TimeoutMS is the item's own wall timeout for its write stages, 0 when it sets none.
	TimeoutMS           int
	Exclusive           bool
	KindDefaultWorkflow string
	JudgeMode           string
	Designer            *desk.LastDesigner
	// Designers holds every saved designer for the item's document, one per
	// (backend, route), so dispatch resumes the one the seat now maps to.
	Designers []*desk.LastDesigner
	Workflow  string
	// WorkflowArgs binds the item's own workflow's top-level args (item's workflow_args):
	// nil for an item that supplies none, which is every document-declared item.
	WorkflowArgs map[string]any
	Command      *flowgraph.WorkflowStage
	ItemID       string
	Kind         string
	// IntakeSource is the stored door (never the ID-derived fallback), which admission reads.
	IntakeSource string
	// RepairKind is the stored repair kind the loop filed the item as ('' for other work).
	RepairKind       string
	Category         string
	RoadmapMilestone string
	// RoadmapFile is the roadmap the item was synced from, empty when no roadmap sync wrote it.
	RoadmapFile string
	TrunkRepair bool
	Title       string
	State       string
	CloseReason string
	Rank        string
	// Allowed is the item's allowed_paths, the source of the fence its run is held to.
	Allowed       []string
	FixerPackages []string
	Delivery      boundary.DeliveryDecision
	// DesignDoc is the design document the item names, relative to the repository or
	// absolute. It is empty for an item that names none, and such an item has no question
	// state to read: an item with no document is not an item whose document is missing.
	DesignDoc string
	// BodyRef is the item's block reference (file#anchor), empty for an item with none.
	BodyRef string
	// Seat is the role the item asks for (the item model's seat.go vocabulary), empty when it
	// asks for none. The policy maps it to the backend its dispatch runs on, so the item never
	// names a model.
	Seat string
	// QuestionWaits is the item's recorded question-wait metadata, nil for an item with
	// none: a legacy item, which keeps the whole-document hold.
	QuestionWaits *item.QuestionWaits
	// DueAt and RecurIntervalMs are nullable unix millisecond schedule fields from items.
	DueAt           *int64
	RecurIntervalMs *int64
	HasFinding      bool
}

// LaneLease is one lane the store holds under a live lease at a tick's clock. A lease
// with no expiry is a different fact from a finite one: no clock will free it, so it is
// held until an operator releases the lane.
type LaneLease struct {
	LaneID      string
	RunID       string
	LeasedUntil *time.Time
}

type ExclusiveBlocker struct {
	Label  string
	ItemID string
}

type StartRefs struct {
	Tip, Green  string
	ReadGreen   bool
	PurePass    bool
	UnprovedSet map[string]bool
	BlockBases  map[string]string
	GitEnv      []string
	// LandRevision identifies the [land] settings committed at Tip, which are the ones the
	// lander obeys. Empty means they were not read.
	LandRevision string
}

func (s *StartRefs) Proved(ctx context.Context, root, mode string) (string, error) {
	if mode == "tip" || root == "" {
		return "", nil
	}
	if !s.ReadGreen {
		green, err := lanepool.ProvedLaneBaseAt(ctx, root, mode, s.Tip)
		if err != nil {
			return "", err
		}
		s.Green, s.ReadGreen = green, true
	}
	return s.Green, nil
}

// ReturnedEnding is one worker run's ending as the item's next run is given it: the run,
// the step that refused it, the refusal's own words, and the gate checks that failed with
// where their output is.
type ReturnedEnding struct {
	WorkerSession *flowgraph.WorkerSession `json:"worker_session,omitempty"`
	RunID         string                   `json:"run_id"`
	Cause         string                   `json:"cause"`
	Detail        string                   `json:"detail,omitempty"`
	// Checks are the gate checks that failed, for a gate refusal.
	Checks []runhistory.EndingCheck `json:"checks,omitempty"`
	// Restart marks the ending of a candidate the drain discarded after its second
	// identical squash conflict: the next run is a fresh attempt from the current trunk,
	// and its brief says so instead of asking for a reconciliation (D-JL12).
	Restart bool `json:"restart,omitempty"`
	// Replan is a verify-not-done ending whose findings say the plan was wrong; its next
	// run is the plan step, not the build step.
	Replan bool `json:"replan,omitempty"`
	// ScopeEscapes are the paths a piece wrote outside its own write_scope but inside its
	// item's; the ending returns to that piece (pieceScopeReturn).
	ScopeEscapes   []string `json:"scope_escapes,omitempty"`
	ReadOnlyEscape bool     `json:"read_only_escape,omitempty"`
}

// RetryCandidate is the recorded work and hold an operator retry supersedes.
// Missing commits keep their hold text, but start fresh on the current trunk.
type RetryCandidate struct {
	RunID         string                   `json:"run_id"`
	Cause         string                   `json:"cause"`
	Detail        string                   `json:"detail"`
	BaseSHA       string                   `json:"base_sha,omitempty"`
	HeadSHA       string                   `json:"head_sha,omitempty"`
	Available     bool                     `json:"available"`
	CommitsLost   bool                     `json:"commits_lost,omitempty"`
	WorkerSession *flowgraph.WorkerSession `json:"worker_session,omitempty"`
	// ReplayedFrom is the kept head and KeptBaseSHA its recorded item base when the kept
	// work was replayed onto the moved trunk; HeadSHA and BaseSHA are then the replay.
	ReplayedFrom string `json:"replayed_from,omitempty"`
	KeptBaseSHA  string `json:"kept_base_sha,omitempty"`
	// ReplayConflict names the paths where the kept work would not replay onto the moved
	// trunk. The candidate is then unavailable, and the retry starts the item's workflow
	// again from its first step rather than finishing a piece on the bare trunk.
	ReplayConflict []string `json:"replay_conflict,omitempty"`
	// Origin says who asked for the candidate: RetryOriginOperator for an explicit
	// operator retry (D-JL38), RetryOriginAutomatic for a candidate the planner carries
	// forward on its own. Empty means the candidate was built without a call site.
	Origin string `json:"origin,omitempty"`
}

// Retry candidate origins; see RetryCandidate.Origin.
const (
	RetryOriginOperator  = "operator"
	RetryOriginAutomatic = "automatic"
)

// withRetryOrigin stamps origin on a candidate the planner built, and passes nil through.
func withRetryOrigin(c *RetryCandidate, origin string) *RetryCandidate {
	if c != nil {
		c.Origin = origin
	}
	return c
}

type VerifyRepeatedUnfixed struct {
	ItemID          string                      `json:"item_id"`
	RunID           string                      `json:"run_id"`
	PreviousRunID   string                      `json:"previous_run_id,omitempty"`
	BaseSHA         string                      `json:"base_sha,omitempty"`
	HeadSHA         string                      `json:"head_sha,omitempty"`
	CandidateRef    string                      `json:"candidate_ref,omitempty"`
	RepeatedFinding string                      `json:"repeated_finding"`
	PreviousVerdict *judgesettle.VerifyFeedback `json:"previous_verdict,omitempty"`
	CurrentVerdict  *judgesettle.VerifyFeedback `json:"current_verdict,omitempty"`
	NotFixedFates   []item.EarlierFindingFate   `json:"not_fixed_fates,omitempty"`
}

type CandidateLane struct {
	Candidate judgesettle.Candidate `json:"candidate"`
	Released  bool                  `json:"released"`
	Reason    string                `json:"reason"`
	Fence     string                `json:"fence"`
	ResetSHA  string                `json:"reset_sha,omitempty"`
	Stage     *stager.HeldLaneStage `json:"stage,omitempty"`
}

// DispatchStaged is the payload of a drain.staged event committed by Step 1
// (the staging coordinator) after preparing the worktree and rendering the
// run.request file under <worktree>.stage.lock.
type DispatchStaged struct {
	RunID        string   `json:"run_id"`
	ItemID       string   `json:"item_id,omitempty"`
	LaneID       string   `json:"lane_id,omitempty"`
	WorktreePath string   `json:"worktree_path,omitempty"`
	BaseSHA      string   `json:"base_sha,omitempty"`
	RequestPath  string   `json:"request_path,omitempty"`
	Decision     Decision `json:"decision"`
}

func ParallelNodes(d Decision) []Decision {
	primary := d
	primary.Parallel = nil
	return append([]Decision{primary}, d.Parallel...)
}

func IsSingleWorkerWorkflow(w *flowgraph.Workflow) bool {
	return w != nil && w.Name == "single-worker" && w.Version == 1 && len(w.Stages) == 1 && w.Stages[0].ID == "work"
}

// QuotaSingleRun reports whether d is a single-worker run eligible for quota pause handling.
func QuotaSingleRun(d Decision) bool {
	return d.RunRequest != nil && (d.Workflow == nil || IsSingleWorkerWorkflow(d.Workflow)) && len(d.Parallel) == 0 && d.BlockConflict == nil && d.RunRequest.Backend != "command"
}

func (d Decision) WorkflowRef() string {
	if d.SelectedWorkflow != "" {
		return d.SelectedWorkflow
	}
	if d.Workflow != nil && d.Workflow.Name != "" {
		return fmt.Sprintf("%s@v%d", d.Workflow.Name, d.Workflow.Version)
	}
	if d.ItemID != "" {
		return flowgraph.SingleWorkerWorkflow
	}
	return ""
}
