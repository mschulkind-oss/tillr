// Architecture and invariants: docs/reference/tillr-drain-successor.md
package drain

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/mschulkind-oss/tillr-drain/internal/dispatchorder"
	"github.com/mschulkind-oss/tillr-drain/internal/holdcause"
	"github.com/mschulkind-oss/tillr-drain/internal/unrelatedstop"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/mschulkind-oss/tillr-drain/fixer"
	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/internal/bgactors"
	"github.com/mschulkind-oss/tillr-drain/internal/depgraph"
	"github.com/mschulkind-oss/tillr-drain/internal/holdlifecycle"
	"github.com/mschulkind-oss/tillr-drain/internal/pathclaims"
	"github.com/mschulkind-oss/tillr-drain/internal/worktreebudget"
	"github.com/mschulkind-oss/tillr-drain/obstacles"
	"github.com/mschulkind-oss/tillr-drain/ownercriteria"
	"github.com/mschulkind-oss/tillr-drain/workflow"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-item/requestmeta"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/testbudgets"
)

// expressBounded reports whether the express pool has a limit, including a limit of zero.
func (t Pass) expressBounded() bool { return t.ExpressLimit > 0 || t.ExpressLimitSet }

// Pass is the pure planner's input. The store supplies lanes when none are offered.
// MaxDispatches optionally limits a simulation; the live loop never sets it.
// Now optionally supplies observation metadata, never an identity.
type Pass struct {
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
	// Operator examination considers one item's next step while still reading
	// every existing lane reservation and readiness dependency. It must not
	// allocate free lanes to sibling plans that this command will not execute.
	examineItem string
	// examineItems narrows planning to an explicit set of items (for example,
	// a freshly settled candidate plus active interactive requests that could
	// contend for its lane) without scanning finished history or unrelated items.
	examineItems map[string]bool
	// ownerMigration permits only the deterministic conversion of a legacy owner report.
	ownerMigration bool
	// loopHolds is the running loop's own in-memory holds (Loop.held), keyed by item, with
	// the reason. The planner holds these items before it offers any lane, so a lane is
	// never given to an item the loop will not stage and kept from the next item in order.
	loopHolds map[string]string
	// The legacy loop shares one ref observation between dependency planning and
	// base selection for new starts. Standalone and settlement plans need no snapshot.
	startRefs  *startRefs
	docPrereqs *bgactors.DocPrereqsCache
	// ownExaminationLane and ownExaminationRunID let an in-flight settle examination
	// ask what the planner would decide once its own lease ends, without clearing
	// that lease before the gate claim commits.
	ownExaminationLane  string
	ownExaminationRunID string
	sessionID           string
	// GatesInFlight is the planning pass's observation, not a concurrency cap.
	GatesInFlight       int `json:"gates_in_flight,omitempty"`
	baseReplaysInFlight []exclusiveBlocker
	trunkProofInFlight  string
	FullProofPending    bool `json:"full_proof_pending,omitempty"`
	// Build is supplied by a loop so the snapshot identifies that running binary.
	Build *BuildStamp `json:"-"`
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
	StorePath     string  `json:"-"`
	// runFaces is a fixed process observation supplied by the live loop.
	// The planner does not consult the process table, even with StorePath set.
	runFaces         map[string]bool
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
	OutLanes            map[string]bool                               `json:"-"`
	DiagnosisProbe      func(DiagnosisProbeSpec) DiagnosisProbeResult `json:"-"`
	DiagnosisProbeCache *DiagnosisProbeCache                          `json:"-"`
	EnableTier1Probes   bool                                          `json:"-"`
	GetEnv              func(string) string                           `json:"-"`
	MaxDispatches       *int                                          `json:"max_dispatches"`
	PolicyRef           string                                        `json:"policy_ref"`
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
		return time.Time{}, Usagef("now %q is not an RFC 3339 timestamp: %v", t.Now, err)
	}
	return at.UTC(), nil
}

// check refuses a tick the face cannot honour, before the store is read.
func (t Pass) check() error {
	if _, err := t.At(); err != nil {
		return err
	}
	if t.MaxDispatches != nil && *t.MaxDispatches < 0 {
		return Usagef("max_dispatches %d is negative: a tick dispatches zero or more items", *t.MaxDispatches)
	}
	return nil
}

// Policy is the document `policy_ref` names: the command a dispatch's run.request
// carries, and the three fields run's request takes from the same place.
//
// Decision is the drain.decision payload: design §5.5's field list.
//
// RunRequest is run's own type rather than a copy of it, so the two utilities cannot
// drift on the shape of the request drain emits and run consumes.
type Decision struct {
	WorkerSessionReason string       `json:"worker_session_reason,omitempty"`
	BackendMove         *BackendMove `json:"backend_move,omitempty"`
	// Parallel lists sibling readers claimed with this node; the item retains one pending owner.
	Parallel []Decision `json:"parallel,omitempty"`
	// BuildRestartFrom is the interrupted reader whose face must end before this
	// replacement uses its shared lane. It is drain-owned, never a run field.
	BuildRestartFrom string `json:"build_restart_from,omitempty"`
	// Designer is the row read when the session choice was made, not a later reread.
	DeskDocument      string        `json:"desk_document,omitempty"`
	Designer          *lastDesigner `json:"-"`
	DesignerSessionID string        `json:"designer_session_id,omitempty"`
	DesignerReason    string        `json:"designer_reason,omitempty"`
	NodeStartRunID    string        `json:"node_start_run_id,omitempty"`
	WorkflowRestart   bool          `json:"workflow_restart,omitempty"`
	UnreadFooter      string        `json:"unread_footer,omitempty"`
	// UnreadReportRestart says this run is the one restart a node gets for an unreadable
	// report: a second unreadable ending takes the report-missing refusal, not a restart.
	UnreadReportRestart   bool                   `json:"unread_report_restart,omitempty"`
	NodeInfraFailures     int                    `json:"node_infra_failures,omitempty"`
	WorkflowRelease       bool                   `json:"workflow_release,omitempty"`
	FreshNodeStage        bool                   `json:"fresh_node_stage,omitempty"`
	Workflow              *Workflow              `json:"workflow,omitempty"`
	SelectedWorkflow      string                 `json:"selected_workflow,omitempty"`
	WorkflowSource        string                 `json:"workflow_source,omitempty"`
	NodeIndex             int                    `json:"node_index,omitempty"`
	NodeBaseSHA           string                 `json:"node_base_sha,omitempty"`
	PreviousReport        string                 `json:"previous_report,omitempty"`
	ConflictID            string                 `json:"conflict_id,omitempty"`
	BlockConflict         *item.Conflict         `json:"block_conflict,omitempty"`
	SplitCall             *item.SplitCall        `json:"split_call,omitempty"`
	RewriteCall           *item.RewriteCall      `json:"rewrite_call,omitempty"`
	FilingRead            bool                   `json:"filing_read,omitempty"`
	RewriteWorkflow       *Workflow              `json:"rewrite_workflow,omitempty"`
	RewriteNodeIndex      int                    `json:"rewrite_node_index,omitempty"`
	RewriteNodeBase       string                 `json:"rewrite_node_base,omitempty"`
	RewriteAttempt        int                    `json:"rewrite_attempt,omitempty"`
	RewritePreviousReport string                 `json:"rewrite_previous_report,omitempty"`
	RewriteProposal       bool                   `json:"rewrite_proposal,omitempty"`
	RewriteCandidate      *Candidate             `json:"rewrite_candidate,omitempty"`
	EditRevision          int                    `json:"edit_revision,omitempty"`
	LeftUndone            []item.LeftUndoneEntry `json:"left_undone,omitempty"`
	LeftUndoneCandidate   *Candidate             `json:"left_undone_candidate,omitempty"`
	LeftUndoneWorkflow    *Workflow              `json:"left_undone_workflow,omitempty"`
	LeftUndoneNodeIndex   int                    `json:"left_undone_node_index,omitempty"`
	LeftUndoneNodeBase    string                 `json:"left_undone_node_base,omitempty"`
	RepeatedUnfixed       *verifyRepeatedUnfixed `json:"repeated_unfixed,omitempty"`
	SplitDonor            *item.SplitDonor       `json:"split_donor,omitempty"`
	Inputs                *RunInputs             `json:"inputs,omitempty"`
	// Cause is a post-run hold's cause statement (internal/holdcause): the failed stage,
	// the normalized error and the held run's dispatch-time inputs.
	Cause *HoldCause `json:"cause,omitempty"`
	// DiagnosisInputsHash and DiagnosisSession ride with Cause so the failure the hold
	// states is recorded under the lane's own inputs hash and the current drain session.
	DiagnosisInputsHash   string                `json:"diagnosis_inputs_hash,omitempty"`
	DiagnosisSession      string                `json:"diagnosis_session,omitempty"`
	DiagnosisProbeFailure *DiagnosisProbeResult `json:"diagnosis_probe_failure,omitempty"`

	// ReusedNodes are the read-only nodes a retry keeps from attempt ReusedAttempt: they
	// passed there, no write node had run, so the new attempt starts at the first node not
	// kept and records each kept one in node_reused at claim (retainedReaders).
	ReusedNodes   []string `json:"reused_nodes,omitempty"`
	ReusedAttempt int      `json:"reused_attempt,omitempty"`

	DesignContinuationFrom string `json:"design_continuation_from,omitempty"`
	DesignContinuationHead string `json:"design_continuation_head,omitempty"`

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
	RepeatedCall *RepeatedCall `json:"repeated_call,omitempty"`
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
	// liveContinuation distinguishes a running segment from its previous finish.
	liveContinuation bool
	// RetryID names the operator's authorization a `retry` decision spends, and the
	// SupersedesRunID names the run that authorization supersedes. A hold that refuses the
	// claim — `retry-judged`, `retry-unjudged` — names the same pair, so an
	// operator reading why their authorization did not hold can see what it named. A first
	// dispatch and every other hold leave both empty.
	RetryID         string `json:"retry_id,omitempty"`
	SupersedesRunID string `json:"supersedes_run_id,omitempty"`
	// DeferredBy names the resource hold's blocker, such as a fork owner,
	// the trunk's fixer, or a closed backend.
	DeferredBy string `json:"deferred_by,omitempty"`
	// CycleResolution records why the planner broke a wait cycle in this item's favor.
	CycleResolution string `json:"cycle_resolution,omitempty"`
	// ContendedPaths are the files a ReasonPathHeld hold overlaps with DeferredBy's claim.
	ContendedPaths []string `json:"contended_paths,omitempty"`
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

// itemRow is the item state this face reads: the columns a decision turns on, and the
// rank that decides the order the decisions come in.
type itemRow struct {
	OwnerOwed *ownercriteria.OwnerCriterion
	// Express is read from the stored definition before workflow seat routing.
	Express             bool
	StoredExpress       bool
	Exclusive           bool
	KindDefaultWorkflow string
	JudgeMode           string
	Designer            *lastDesigner
	// Designers holds every saved designer for the item's document, one per
	// (backend, route), so dispatch resumes the one the seat now maps to.
	Designers []*lastDesigner
	Workflow  string
	// WorkflowArgs binds the item's own workflow's top-level args (item's workflow_args):
	// nil for an item that supplies none, which is every document-declared item.
	WorkflowArgs map[string]any
	Command      *WorkflowStage
	ItemID       string
	Kind         string
	IntakeSource string
	Title        string
	State        string
	Rank         string
	// Allowed is the item's allowed_paths, the source of the fence its run is held to.
	Allowed       []string
	FixerPackages []string
	Delivery      deliveryDecision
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

// Plan computes one tick's decisions: one drain.decision record per item in the store, in
// the queue's order (readItems), and nothing written.
//
// It is a pure function of the store's rows, the tick and the questions source, so two
// calls with the same store and tick produce the same records — which is what makes the
// face a capacity simulator (vary available_lanes and max_dispatches, diff the decisions)
// rather than a report on a moment. The source is where the one fact the store does not
// carry comes from: whether an item's design document is in the tree and what it still
// asks. Its answers are read once per item, in decision order, so the plan is still a
// function of its inputs and a test can state them.
//
// A nil questions source answers every document as unknown, which holds the item rather
// than dispatching it on a guess. That is the deliberate direction: a caller that forgot
// to read the index gets held items with a reason, not a silent "no questions".
func Plan(r *store.Reader, tick Pass, policy *Policy, questions QuestionSource) ([]record.Envelope, error) {
	d, err := definition.ForReader(r)
	if err != nil {
		return nil, readFailure(err)
	}
	return planDefinition(r, tick, policy, questions, d.Parsed)
}

// planDefinitionCalls is an optional test hook counting planDefinition invocations.
var planDefinitionCalls atomic.Pointer[atomic.Int64]

// planItemsHook is an optional test hook called during planItems computation,
// outside any ReadTx.
var planItemsHook atomic.Pointer[func()]

func planDefinition(r *store.Reader, tick Pass, policy *Policy, questions QuestionSource, def definition.Definition) ([]record.Envelope, error) {
	if counter := planDefinitionCalls.Load(); counter != nil {
		counter.Add(1)
	}
	return planWithDetails(r, tick, policy, questions, def, nil)
}

func planDefinitionWith(readTx func(func(*store.Reader) error) error, singleReader *store.Reader, tick Pass, policy *Policy, questions QuestionSource, def definition.Definition) ([]record.Envelope, error) {
	if counter := planDefinitionCalls.Load(); counter != nil {
		counter.Add(1)
	}
	return planWithDetailsWith(readTx, singleReader, tick, policy, questions, def, nil)
}

func (t Pass) plansItem(id string, work *pendingWork) bool {
	if t.examineItem != "" && t.examineItem != id {
		return false
	}
	if len(t.examineItems) > 0 && !t.examineItems[id] {
		return false
	}
	return true
}

// planDetails supplies read faces with facts that are not part of the decisions.
// A no-lane decision alone does not say whether it is an unspent retry waiting
// for capacity, a continuation waiting for its own lane, or a dispatch cap.
type planDetails struct {
	nextOrdinals        map[string]int
	retryLaneWait       map[string]bool
	workerLanes         map[string]string
	maskedWorkers       map[string]Decision
	works               map[string]*pendingWork
	designHistory       map[string]*pendingWork
	conflicts           map[string]item.Conflict
	faults              map[string]ItemFault
	obstacleHolds       map[string]obstacles.Hold
	items               []itemRow
	itemIDs             []string
	runIDs              []string
	edges               map[string][]itemEdge
	splits              map[string]item.SplitStatement
	pendingSplitCalls   map[string]item.SplitCall
	noSplitCalls        map[string]item.SplitCall
	amendedSplitCalls   map[string]amendedSplitCall
	pendingRewriteCalls map[string]item.RewriteCall
	answeredRewriteRuns map[string]bool
	pendingLeftUndone   map[string][]item.LeftUndoneEntry
	repeatedUnfixed     map[string]verifyRepeatedUnfixed
	iceboxDocs          map[string]iceboxEntry
	designDocHolds      map[string]Decision
}

func planWithDetails(r *store.Reader, tick Pass, policy *Policy, questions QuestionSource, def definition.Definition, details *planDetails) ([]record.Envelope, error) {
	return planWithDetailsWith(func(fn func(*store.Reader) error) error { return fn(r) }, r, tick, policy, questions, def, details)
}

func planWithDetailsWith(readTx func(func(*store.Reader) error) error, singleReader *store.Reader, tick Pass, policy *Policy, questions QuestionSource, def definition.Definition, details *planDetails) ([]record.Envelope, error) {
	if err := tick.check(); err != nil {
		return nil, err
	}
	at, err := tick.At()
	if err != nil {
		return nil, err
	}
	var shut, quotaShut map[string]bool
	var items []itemRow
	var openItemIDs, openRunIDs []string
	needsHelpReady := map[string]bool{}
	var works, designHistory map[string]*pendingWork
	var edges map[string][]itemEdge
	var lanes map[string]bool
	if err := readTx(func(r *store.Reader) error {
		var err error
		shut, err = readQuotaShutBackends(r, at, policy)
		if err != nil {
			return readFailure(err)
		}
		quotaShut, err = readQuotaOnlyShut(r, at, policy)
		if err != nil {
			return readFailure(err)
		}
		if details != nil && details.items != nil {
			items = details.items
		} else {
			items, err = readItems(r)
			if err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if err := readTx(func(r *store.Reader) error {
		var err error
		if details != nil && details.itemIDs != nil {
			openItemIDs = details.itemIDs
		} else {
			openItemIDs = make([]string, 0, len(items))
			for _, it := range items {
				if !finishedState(def, it.State) {
					openItemIDs = append(openItemIDs, it.ItemID)
				}
			}
		}
		if details != nil && details.runIDs != nil {
			openRunIDs = details.runIDs
		} else {
			openRunIDs, err = readOpenRunIDs(r, openItemIDs)
			if err != nil {
				return readFailure(err)
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if err := readTx(func(r *store.Reader) error {
		if details != nil && details.works != nil && details.designHistory != nil {
			works, designHistory = details.works, details.designHistory
		} else if cached, ok, err := readPendingHistoryStateIfCached(r); err != nil {
			return readFailure(err)
		} else if ok {
			works, designHistory = cached.works, cached.byRun
		} else {
			works, designHistory, err = readPendingHistoryForItems(r, openItemIDs, openRunIDs)
			if err != nil {
				return readFailure(err)
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if err := readTx(func(r *store.Reader) error {
		var err error
		for i := range items {
			if !tick.plansItem(items[i].ItemID, works[items[i].ItemID]) {
				continue
			}
			if doc := deskDocument(items[i], tick.Comments); doc != "" {
				items[i].Designer, err = readDesigner(r, doc)
				if err != nil {
					return readFailure(err)
				}
				items[i].Designers, err = readDesignersFor(r, doc)
				if err != nil {
					return readFailure(err)
				}
			}
		}
		if details != nil && details.edges != nil {
			edges = details.edges
		} else {
			edges, err = readEdgesForItems(r, openItemIDs)
			if err != nil {
				return err
			}
		}
		if details == nil || details.items == nil {
			// A caller that supplies its items has ordered them already.
			items, err = promoteBlockersWithWorks(r, items, edges, works, def)
			if err != nil {
				return err
			}
		}
		lanes, err = readLanes(r, at)
		return err
	}); err != nil {
		return nil, err
	}

	var history runHistory
	latestFinished := map[string]string{}
	var priors map[string][]priorRun
	var retries map[string]retryRow
	if err := readTx(func(r *store.Reader) error {
		var err error
		history, err = readRunHistoryForItems(r, openItemIDs, openRunIDs)
		if err != nil {
			return err
		}
		priors, err = readPriorRunsWithOutcomesForItems(r, openItemIDs, openRunIDs, designHistory, latestFinished)
		if err != nil {
			return err
		}
		retries, err = readRetriesForItems(r, openItemIDs)
		if err != nil {
			return err
		}
		return nil
	}); err != nil {
		return nil, err
	}
	classes, latest := indexPriorRuns(priors)
	// Acquitted executions still count toward run ids, but not the failure walk.
	// Keep their ordinal history intact and remove them only from attempt policy.
	attemptPriors := map[string][]priorRun{}
	for id, runs := range priors {
		for _, prior := range runs {
			if !acquittedRefusal(history.refusals[prior.RunID]) {
				attemptPriors[id] = append(attemptPriors[id], prior)
			}
		}
	}
	inputDecisions := map[string]Decision{}
	inputDecisionsLoaded := map[string]bool{}
	var build BuildStamp
	if tick.Build != nil {
		build = *tick.Build
	} else {
		build = ReadBuildStamp()
	}
	root := ""
	switch source := questions.(type) {
	case *VantageQuestions:
		root = source.Root
	case interface{ RootDir() string }:
		root = source.RootDir()
	}
	if root == "" {
		root = tick.Root
	}
	unshared := map[string]bool{}
	rewriteHolds, rewriteOwnerHolds := map[string]string{}, map[string]string{}
	if hasPrerequisite(def, definition.PrerequisiteDesignDocument) && def.Completes == "landing" {
		if tick.docPrereqs != nil && tick.docPrereqs.Valid {
			if tick.docPrereqs.Unshared != nil {
				unshared = tick.docPrereqs.Unshared
			}
			if tick.docPrereqs.RewriteHolds != nil {
				rewriteHolds = tick.docPrereqs.RewriteHolds
			}
			if tick.docPrereqs.RewriteOwnerHolds != nil {
				rewriteOwnerHolds = tick.docPrereqs.RewriteOwnerHolds
			}
		} else {
			if err := readTx(func(r *store.Reader) error {
				unshared, rewriteHolds, rewriteOwnerHolds, err = documentPrerequisites(r, root, tick.ProseRewrite, questions)
				return err
			}); err != nil {
				return nil, err
			}
		}
	}
	buildHash, err := build.Hash()
	if err != nil {
		return nil, err
	}
	planCtx := context.Background()
	if vq, ok := questions.(*VantageQuestions); ok && vq != nil && vq.Context != nil {
		planCtx = vq.Context
	}
	readyRows := make([]itemRow, 0)
	for _, row := range items {
		if !tick.plansItem(row.ItemID, works[row.ItemID]) || row.State != lifecycleFor(def, row.Kind).Ready || (!itemIsComment(row.ItemID) && unshared[row.ItemID]) {
			continue
		}
		readyRows = append(readyRows, row)
	}
	storedFields := make(map[string]storedBlockFields, len(readyRows))
	if len(readyRows) > 0 {
		if err := readTx(func(r *store.Reader) error {
			for _, row := range readyRows {
				fields, fErr := readStoredBlockFields(r, row.ItemID)
				if fErr != nil {
					return readFailure(fErr)
				}
				storedFields[row.ItemID] = fields
			}
			return nil
		}); err != nil {
			return nil, err
		}
	}
	inputs := map[string]*RunInputs{}
	for _, row := range readyRows {
		inputs[row.ItemID], err = currentRunInputsFromStored(planCtx, row, storedFields[row.ItemID], policy, root, build)
		if err != nil {
			if isGatherMiss(err) {
				return nil, err
			}
			return nil, readFailure(err)
		}
	}

	states := make(map[string]string, len(items))
	itemFindings := make(map[string]bool, len(items))
	for _, item := range items {
		states[item.ItemID] = item.State
		if item.HasFinding {
			itemFindings[item.ItemID] = true
		}
	}
	var edgeTargets []string
	for _, blockers := range edges {
		for _, edge := range blockers {
			if _, ok := states[edge.Target]; !ok {
				edgeTargets = append(edgeTargets, edge.Target)
			}
		}
	}
	var replaces map[string]string
	if err := readTx(func(r *store.Reader) error {
		if len(edgeTargets) > 0 {
			if err := readMissingItemStatesAndFindings(r, states, itemFindings, edgeTargets); err != nil {
				return err
			}
		}
		var rErr error
		replaces, rErr = readReplacesMap(r)
		return rErr
	}); err != nil {
		return nil, err
	}
	edges = resolveReplacedEdges(def, states, itemFindings, replaces, edges)
	var replacedTargets []string
	for _, blockers := range edges {
		for _, edge := range blockers {
			if _, ok := states[edge.Target]; !ok {
				replacedTargets = append(replacedTargets, edge.Target)
			}
		}
	}
	if len(replacedTargets) > 0 {
		if err := readTx(func(r *store.Reader) error {
			return readMissingItemStatesAndFindings(r, states, itemFindings, replacedTargets)
		}); err != nil {
			return nil, err
		}
		edges = resolveReplacedEdges(def, states, itemFindings, replaces, edges)
	}
	plannedEdges := make(map[string][]itemEdge)
	for id, blockers := range edges {
		if tick.plansItem(id, works[id]) && !finishedState(def, states[id]) {
			plannedEdges[id] = blockers
		}
	}
	var green string
	if def.Completes == "landing" && root != "" {
		gatePolicy, _, e := ReadGatePolicy(root)
		if e != nil {
			return nil, e
		}
		// The planner needs green to prove landed dependencies. The loop can
		// reuse that observation to select fresh starts' bases.
		if hasLandedBlocker(states, plannedEdges) {
			gitCtx := context.Background()
			if tick.startRefs != nil && len(tick.startRefs.gitEnv) > 0 {
				gitCtx = heavy.WithGitEnv(gitCtx, tick.startRefs.gitEnv)
			}
			if tick.startRefs != nil {
				green, err = tick.startRefs.proved(gitCtx, root, gatePolicy.LaneBase)
			} else {
				green, err = provedLaneBase(gitCtx, root, gatePolicy.LaneBase)
			}
			if err != nil {
				return nil, err
			}
		}
	}
	unproved := map[string]string{}
	if def.Completes == "landing" {
		if tick.startRefs != nil && tick.startRefs.purePass {
			if err := readTx(func(r *store.Reader) error {
				unproved, err = unprovedBlockersPure(r, green, tick.startRefs.unprovedSet, states, plannedEdges)
				return err
			}); err != nil {
				return nil, err
			}
		} else {
			var commits map[string]landedBlockerCommit
			if err := readTx(func(r *store.Reader) error {
				commits, err = readLandedBlockerCommits(r, states, plannedEdges)
				return err
			}); err != nil {
				return nil, err
			}
			tip := trunkBranchFor(root)
			gitCtx := context.Background()
			if tick.startRefs != nil {
				tip = tick.startRefs.tip
				if len(tick.startRefs.gitEnv) > 0 {
					gitCtx = heavy.WithGitEnv(gitCtx, tick.startRefs.gitEnv)
				}
			}
			unproved, err = unprovedBlockersFromCommits(gitCtx, root, green, tip, states, plannedEdges, commits)
			if err != nil {
				return nil, err
			}
		}
	}
	var liveFailed map[string]bool
	if def.Completes == "landing" {
		if err := readTx(func(r *store.Reader) error {
			var err error
			liveFailed, err = liveFailedItems(r, states)
			return err
		}); err != nil {
			return nil, err
		}
	}
	if def.Completes == "landing" {
		// A blocked_by dependent of a landed item that still owes a live-run proof waits;
		// an after dependent is only flagged (tillr-view badges it) and stays dispatchable.
		var holds map[string]string
		if err := readTx(func(r *store.Reader) error {
			var err error
			holds, _, err = liveProofBlockers(r, states, plannedEdges)
			return err
		}); err != nil {
			return nil, err
		}
		for id, reason := range holds {
			if unproved[id] == "" {
				unproved[id] = reason
			}
		}
	}
	// An override naming an item the store does not hold is refused rather than ignored:
	// the override map names items, so a stale entry is the rot design §2 prices and
	// refuses mechanically instead of letting it fall through a silent default.
	if err := checkOverrides(policy, states); err != nil {
		return nil, err
	}
	var forks []plannedFork
	var deskOwners map[string]string
	var conflicts map[string]item.Conflict
	var splitCalls, noSplitCalls map[string]item.SplitCall
	var amendedSplitCalls map[string]amendedSplitCall
	var rewriteCalls map[string]item.RewriteCall
	var answeredRewriteRuns map[string]bool
	var filingReads map[string]item.FilingRead
	var filedRequests map[string]bool
	var pendingLeftUndone map[string][]item.LeftUndoneEntry
	var repeatedUnfixed map[string]verifyRepeatedUnfixed
	var splits map[string]item.SplitStatement
	leasedLanes := maps.Clone(lanes)
	if err := readTx(func(r *store.Reader) error {
		var err error
		forks, err = liveForksForItems(r, at, works, items)
		if err != nil {
			return readFailure(err)
		}
		deskOwners, err = readDeskOwners(r, lanes)
		if err != nil {
			return readFailure(err)
		}
		// A terminal run released its lease, but its candidate still occupies the
		// worktree until settlement and judgment have accounted for it.
		for _, work := range works {
			if !work.Done && !work.LaneReleased && !work.LaneBusyByOther {
				lanes[work.Decision.LaneID] = true
				deskOwners[work.Decision.LaneID] = work.Decision.ItemID
			}
		}
		if details != nil && details.conflicts != nil {
			conflicts = details.conflicts
		} else {
			conflicts, err = item.ReadConflictsForItems(r, openItemIDs)
			if err != nil {
				return readFailure(err)
			}
		}
		if details != nil && details.pendingSplitCalls != nil && details.noSplitCalls != nil {
			splitCalls, noSplitCalls = details.pendingSplitCalls, details.noSplitCalls
		} else {
			splitCalls, noSplitCalls, err = readSplitCallsForPlannerForItems(r, openItemIDs)
			if err != nil {
				return readFailure(err)
			}
		}
		if details != nil && details.amendedSplitCalls != nil {
			amendedSplitCalls = details.amendedSplitCalls
		} else {
			amendedSplitCalls, err = readAmendedSplitCalls(r, openItemIDs)
			if err != nil {
				return readFailure(err)
			}
		}
		if details != nil && details.pendingRewriteCalls != nil {
			rewriteCalls = details.pendingRewriteCalls
		} else {
			rewriteCalls, _, err = readRewriteCallsForItems(r, openItemIDs)
			if err != nil {
				return readFailure(err)
			}
		}
		if details != nil && details.answeredRewriteRuns != nil {
			answeredRewriteRuns = details.answeredRewriteRuns
		} else {
			answeredRewriteRuns, err = readAnsweredRewriteRuns(r, openItemIDs)
			if err != nil {
				return readFailure(err)
			}
		}
		filingReads, err = readFilingReadsForItems(r, openItemIDs)
		if err != nil {
			return readFailure(err)
		}
		filedRequests, err = readFiledRequestsForItems(r, openItemIDs)
		if err != nil {
			return readFailure(err)
		}
		if details != nil && details.pendingLeftUndone != nil {
			pendingLeftUndone = details.pendingLeftUndone
		} else {
			pendingLeftUndone, err = readPendingLeftUndoneForItems(r, openItemIDs)
			if err != nil {
				return readFailure(err)
			}
		}
		if details != nil && details.repeatedUnfixed != nil {
			repeatedUnfixed = details.repeatedUnfixed
		} else {
			repeatedUnfixed, err = readPendingVerifyRepeatedUnfixedForItems(r, openItemIDs)
			if err != nil {
				return readFailure(err)
			}
		}
		if details != nil && details.splits != nil {
			splits = details.splits
		} else {
			splits, err = item.ReadSplitsForItems(r, openItemIDs)
			if err != nil {
				return readFailure(err)
			}
		}
		var splitPartIDs []string
		for parentID, st := range splits {
			for _, p := range st.Parts {
				partID := item.SplitPartID(parentID, p.Label)
				if _, ok := states[partID]; !ok {
					splitPartIDs = append(splitPartIDs, partID)
				}
			}
		}
		return readMissingItemStates(r, states, splitPartIDs)
	}); err != nil {
		return nil, err
	}
	splitParts := item.SplitPartIndex(splits)
	for itemID, call := range noSplitCalls {
		if call.DesignRunID != "" && latest[itemID] == call.DesignRunID && call.RunID != "" && !isPreVerifyS1Refusal(history.endings[call.RunID]) {
			latest[itemID] = call.RunID
		}
	}
	for itemID, ac := range amendedSplitCalls {
		if ac.RequiresCandidateChange && ac.Call.DesignRunID != "" && latest[itemID] == ac.Call.DesignRunID && ac.Call.RunID != "" {
			latest[itemID] = ac.Call.RunID
		}
	}
	waits := map[string]item.WaitingOn{}
	var hasNodes bool
	var requests map[string]bool
	var runIDsByItem map[string][]string
	var finishedIDs []string
	var finishedRunIDs map[string][]string
	var finishedTerminalCounts map[string]int
	var nodeMaxByItem map[string]int
	var landedAttempts map[string]int
	if err := readTx(func(r *store.Reader) error {
		for _, row := range items {
			if row.State != lifecycleFor(def, row.Kind).Blocked {
				continue
			}
			waiting, _, err := item.ReadWaitingOn(r, row.ItemID)
			if err != nil {
				return readFailure(err)
			}
			if conflicts[row.ItemID].HasIndependentWait(waiting) {
				waits[row.ItemID] = *waiting
			}
		}
		if tick.AvailableLanes == nil {
			rows, err := r.Query(`SELECT lane_id FROM lanes ORDER BY lane_id`)
			if err != nil {
				return readFailure(err)
			}
			var offered []string
			for rows.Next() {
				var id string
				if err := rows.Scan(&id); err != nil {
					rows.Close()
					return readFailure(err)
				}
				offered = append(offered, id)
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return readFailure(err)
			}
			rows.Close()
			tick.AvailableLanes = &offered
		}
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='node_runs')`).Scan(&hasNodes); err != nil {
			return readFailure(err)
		}
		var err error
		requests, err = readRequestIDsForItems(r, openItemIDs)
		if err != nil {
			return readFailure(err)
		}
		runIDsByItem, err = readAllRunIDsForItems(r, openItemIDs)
		if err != nil {
			return readFailure(err)
		}
		landedAttempts, err = readLandedAttemptsForItems(r, openItemIDs)
		if err != nil {
			return readFailure(err)
		}
		if details == nil || details.itemIDs == nil {
			for _, row := range items {
				if lifecycleFor(def, row.Kind).IsFinished(row.State) && tick.plansItem(row.ItemID, works[row.ItemID]) {
					finishedIDs = append(finishedIDs, row.ItemID)
				}
			}
		}
		finishedRunIDs, finishedTerminalCounts, err = readFinishedRunCountsForItems(r, finishedIDs)
		if err != nil {
			return readFailure(err)
		}
		if hasNodes {
			nodeItems := openItemIDs
			if len(finishedIDs) > 0 {
				nodeItems = append(append([]string(nil), openItemIDs...), finishedIDs...)
			}
			nodeMaxByItem, err = readNodeAttemptMaxesForItems(r, nodeItems)
			if err != nil {
				return readFailure(err)
			}
		}
		var hasNeedsHelp bool
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='comment_needs_help')`).Scan(&hasNeedsHelp); err != nil {
			return readFailure(err)
		}
		if hasNeedsHelp {
			rows, err := r.Query(`SELECT DISTINCT design_item_id FROM comment_needs_help WHERE status = 'done'`)
			if err != nil {
				return readFailure(err)
			}
			defer rows.Close()
			for rows.Next() {
				var id string
				if err := rows.Scan(&id); err != nil {
					return readFailure(err)
				}
				needsHelpReady[id] = true
			}
			if err := rows.Err(); err != nil {
				return readFailure(err)
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	commentHolds := map[string]string{}
	for _, row := range items {
		if hasPrerequisite(def, definition.PrerequisiteDesignQuestions) && item.IsCommentItem(row.ItemID) && !finishedState(def, row.State) {
			commentHolds[plannerDocumentKey(root, row.DesignDoc)] = row.ItemID
		}
	}
	attempts, nodeCounts := map[string]int{}, map[string]int{}
	for _, row := range items {
		if !tick.plansItem(row.ItemID, works[row.ItemID]) {
			continue
		}
		ids := runIDsByItem[row.ItemID]
		if len(ids) == 0 && len(finishedRunIDs[row.ItemID]) > 0 {
			ids = finishedRunIDs[row.ItemID]
		}
		next, nc := computeAttemptInputs(row.ItemID, nodeMaxByItem[row.ItemID], priors[row.ItemID], ids, designHistory)
		if nodeMaxByItem[row.ItemID] == 0 {
			if tc := finishedTerminalCounts[row.ItemID]; tc+1 > next {
				next = tc + 1
			}
		}
		attempts[row.ItemID], nodeCounts[row.ItemID] = next, nc
	}
	if details != nil {
		details.nextOrdinals = attempts
	}
	var faults map[string]ItemFault
	var obstacleHolds map[string]obstacles.Hold
	var releasedObstacles map[string]string
	var conditionWaits map[string][]item.ConditionWait
	var initialActiveOrdinary map[string]string
	var initialActiveMechanic map[string]string
	var initialActiveExpress map[string]string
	var initialActiveExcl, initialExclBusy []exclusiveBlocker
	var charterSyncError string
	var releaseState heavy.ReleaseModeState
	exclByID := exclusiveByIDFromRows(items)
	if err := readTx(func(r *store.Reader) error {
		var err error
		faults, err = ReadItemFaultsForItems(r, openItemIDs, openRunIDs)
		if err != nil {
			return readFailure(err)
		}
		obstacleHolds, releasedObstacles, err = ReadObstacleHoldsForItems(r, openItemIDs, openRunIDs)
		if err != nil {
			return readFailure(err)
		}
		conditionWaits, err = readConditionWaits(r)
		if err != nil {
			return readFailure(err)
		}
		if err := heavy.ReadReleaseModeFromReader(r, &releaseState); err != nil {
			return readFailure(err)
		}
		_ = r.QueryRow(`SELECT value FROM meta WHERE key = ?`, item.CharterSyncErrorMetaKey).Scan(&charterSyncError)
		return nil
	}); err != nil {
		return nil, err
	}
	if err := readTx(func(r *store.Reader) error {
		var err error
		initialActiveOrdinary, initialActiveMechanic, err = collectActiveAgentPools(r, at, works, designHistory, expressByIDFromRows(items))
		if err != nil {
			return err
		}
		if tick.ItemWorktrees && tick.expressBounded() {
			initialActiveExpress, err = collectActiveExpressAgents(r, at, works, designHistory, expressByIDFromRows(items))
			if err != nil {
				return err
			}
		}
		initialActiveExcl, initialExclBusy, err = collectExclusiveState(r, at, works, designHistory, exclByID, tick)
		if err != nil {
			return readFailure(err)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if details != nil {
		details.faults = faults
		details.obstacleHolds = obstacleHolds
	}
	// released names the lanes a returned worker or a design continuation reserved but did
	// not take in an earlier round of this plan. A reservation keeps a checkout for the one
	// item that can continue in it; when that item cannot start this pass (it is held, blocked,
	// retried without its session, or running elsewhere) and another item found no free lane,
	// the reservation is released and the plan is made again, so the lane goes to an item that
	// can start. Each round releases at least one reservation, so the rounds are bounded by
	// their number. Staging the lane for someone else preserves what it holds the way any
	// restaging does (preserved work, and a lane refusal for an unpinned commit).
	var maskedWorkers map[string]Decision
	if details != nil {
		maskedWorkers = details.maskedWorkers
	}
	runningAgentLimit := ordinaryLaneCount(*tick.AvailableLanes)
	mechanicMaxConcurrent := int(settings.DefaultMechanicSettings().MaxConcurrent)
	if tick.Mechanic != nil && tick.Mechanic.MaxConcurrent > 0 {
		mechanicMaxConcurrent = int(tick.Mechanic.MaxConcurrent)
	}
	released := map[string]bool{}
	ignoredCycleHolders := map[string]map[string]bool{}
	cycleWinnerReason := map[string]string{}
	itemOrder := make(map[string]int, len(items))
	for i, row := range items {
		itemOrder[row.ItemID] = i
	}
	cycleBreaks := 0
	for {
		clear(maskedWorkers)
		owners := make(map[string]string, len(deskOwners))
		for lane, owner := range deskOwners {
			owners[lane] = owner
		}
		p := &planner{
			definition:          &def,
			charterSyncError:    charterSyncError,
			commentHolds:        commentHolds,
			needsHelpReady:      needsHelpReady,
			documentRoot:        root,
			conflicts:           conflicts,
			splitCalls:          splitCalls,
			noSplitCalls:        noSplitCalls,
			amendedSplitCalls:   amendedSplitCalls,
			rewriteCalls:        rewriteCalls,
			answeredRewriteRuns: answeredRewriteRuns,
			filingReads:         filingReads,
			filedRequests:       filedRequests,
			workflowHasPlan:     map[string]bool{},
			pendingLeftUndone:   pendingLeftUndone,
			repeatedUnfixed:     repeatedUnfixed,
			splitStatements:     splits,
			splitParts:          splitParts,
			shut:                shut,
			quotaShut:           quotaShut,
			forks:               append([]plannedFork(nil), forks...),
			tick:                tick, policy: policy, held: lanes, deskOwners: owners, itemStates: states, itemFindings: itemFindings, history: history,
			priors: attemptPriors, retries: retries, classes: classes, latest: latest, latestFinished: latestFinished,
			obstacleHolds: obstacleHolds, releasedObstacles: releasedObstacles, questions: questions, conditionWaits: conditionWaits,
			waits: waits, maskedWorkers: maskedWorkers,
			at: at, assigned: map[string]bool{}, runningAgentLimit: runningAgentLimit, activeOrdinaryAgents: maps.Clone(initialActiveOrdinary), activeExpressAgents: maps.Clone(initialActiveExpress),
			mechanicMaxConcurrent: mechanicMaxConcurrent, activeMechanicAgents: maps.Clone(initialActiveMechanic),
			exclusiveByID: exclByID, activeExclusiveList: slices.Clone(initialActiveExcl), exclusiveBusyList: slices.Clone(initialExclBusy),
			unproved:      unproved,
			liveFailed:    liveFailed,
			releaseCutoff: releaseState.Cutoff,
			designHistory: designHistory, inputs: inputs, inputDecisions: inputDecisions, inputDecisionsLoaded: inputDecisionsLoaded, inputDecisionReader: singleReader, readTx: readTx, works: works, attempts: attempts, landedAttempts: landedAttempts, nodeCounts: nodeCounts, requests: requests,
			ignoredCycleHolders: ignoredCycleHolders, cycleWinnerReason: cycleWinnerReason,
		}
		if details != nil {
			p.retryLaneWait = make(map[string]bool)
		}
		// Release lanes held only by candidate-less pending work whose transient fault is
		// superseded by an active drain.retry authorization, so the retry can re-claim them.
		supersededWork := map[string]bool{}
		for _, it := range items {
			fault, faulted := faults[it.ItemID]
			if !faulted || p.finished(it.State) {
				continue
			}
			curState := holdlifecycle.ClassifyFaultState(fault.Reason)
			if curState != holdlifecycle.StateTransientFaultHeld {
				continue
			}
			work := works[it.ItemID]
			if work == nil || work.Done || work.Candidate != nil || work.BoundaryFailed || work.Decision.RunRequest == nil {
				continue
			}
			retry := p.retryFor(it.ItemID)
			if retry == nil {
				continue
			}
			res, stepErr := holdlifecycle.Step(context.Background(), curState, holdlifecycle.EventEvaluatePlan, holdlifecycle.EvaluatePlanInput{
				ItemID:             it.ItemID,
				Finished:           false,
				FaultReason:        fault.Reason,
				FaultRunID:         fault.RunID,
				HoldEnabled:        true,
				HasRetry:           true,
				RetryID:            retry.retryID,
				SupersedesRunID:    retry.supersedesRunID,
				RetryRefusal:       retry.refusal,
				HasWork:            true,
				WorkDone:           work.Done,
				WorkHasCandidate:   work.Candidate != nil,
				WorkBoundaryFailed: work.BoundaryFailed,
				WorkRunID:          work.Decision.RunRequest.RunID,
			}, holdlifecycle.DefaultHandlers{})
			if stepErr == nil {
				if out, ok := res.Output.(holdlifecycle.EvaluatePlanOutput); ok && out.WorkSuperseded {
					supersededWork[it.ItemID] = true
				}
			}
		}
		if len(supersededWork) > 0 {
			for itemID := range supersededWork {
				lane := works[itemID].Decision.LaneID
				if lane == "" || leasedLanes[lane] {
					continue
				}
				heldByOther := false
				for otherID, otherWork := range works {
					if otherID == itemID || supersededWork[otherID] || otherWork == nil || otherWork.Done || otherWork.LaneReleased || otherWork.LaneBusyByOther {
						continue
					}
					if otherWork.Decision.LaneID == lane {
						heldByOther = true
						break
					}
				}
				if !heldByOther {
					delete(p.held, lane)
					delete(p.deskOwners, lane)
				}
			}
		}
		p.reserveWorkerLanes(items, released)
		if _, err := p.reserveDrainingWork(items, edges); err != nil {
			return nil, readFailure(err)
		}
		// Running comment desks borrow idle express capacity after the real express
		// agents (collectActiveExpressAgents) are counted, so express work keeps its slots.
		for _, lane := range slices.Sorted(maps.Keys(p.held)) {
			if p.held[lane] && documentDesk(lane) && itemIsComment(p.deskOwners[lane]) {
				p.borrowExpressSlot(lane)
			}
		}
		decisions, claimed, err := p.planItems(items, edges, faults, works, inputs, retries, rewriteOwnerHolds, rewriteHolds, unshared, hasNodes, buildHash, policy, shut, tick, root, def, at)
		if err != nil {
			return nil, err
		}
		unused := false
		for lane, owner := range p.workerLanes {
			if claimed[lane] != owner {
				released[lane] = true
				unused = true
			}
		}
		if unused && p.laneShort {
			continue
		}
		if cycle := detectWaitCycle(decisions); len(cycle) > 1 && cycleBreaks < len(items) {
			cycleBreaks++
			winner, reason := resolveWaitCycle(cycle, works, itemOrder)
			if ignoredCycleHolders[winner] == nil {
				ignoredCycleHolders[winner] = map[string]bool{}
			}
			for _, id := range cycle {
				if id != winner {
					ignoredCycleHolders[winner][id] = true
				}
			}
			cycleWinnerReason[winner] = reason
			continue
		}
		if details != nil {
			details.retryLaneWait = p.retryLaneWait
			details.workerLanes = p.workerLanes
			details.iceboxDocs = p.iceboxDocs
			details.designDocHolds = p.designDocumentHolds(items, root, def)
		}
		return decisions, nil
	}
}

func (p *planner) reserveWorkerLanes(items []itemRow, released map[string]bool) {
	p.workerLanes = map[string]string{}
	for _, row := range items {
		if row.State != lifecycleFor(p.rules(), row.Kind).Ready {
			continue
		}
		if c, ok := p.conflicts[row.ItemID]; ok && c.Status != "answered" {
			continue
		}
		if _, ok := p.splitCalls[row.ItemID]; ok {
			continue
		}
		if _, ok := p.rewriteCalls[row.ItemID]; ok {
			continue
		}
		if lane := p.returnedJudgeLane(row.ItemID, p.returnedEnding(row.ItemID)); lane != "" && !released[lane] && (row.Express || !isExpressLane(lane)) {
			p.workerLanes[lane] = row.ItemID
			continue
		}
		if e := p.returnedEnding(row.ItemID); e != nil && e.WorkerSession != nil && !isExpressLane(e.WorkerSession.LaneID) && (!p.tick.ItemWorktrees || e.WorkerSession.LaneID == row.ItemID) && !released[e.WorkerSession.LaneID] && p.retainedLaneFree(e.WorkerSession.LaneID) {
			// Several reverted landings can name the same recycled lane. Only
			// the item whose handle remains there can reserve that checkout.
			id, err := ReadSessionID(e.WorkerSession.LaneDir)
			if err == nil && id != "" && id == e.WorkerSession.SessionID {
				p.workerLanes[e.WorkerSession.LaneID] = row.ItemID
			} else if (verifyBuildReturn(e) || pieceScopeReturn(e) || readOnlyBoundaryReturn(e)) && e.WorkerSession.SessionID == "" {
				// A build stage with no session of its own still holds the candidate.
				p.workerLanes[e.WorkerSession.LaneID] = row.ItemID
			}
		}
	}
	for _, row := range items {
		if row.State != lifecycleFor(p.rules(), row.Kind).Blocked || p.waits[row.ItemID].Waiter != "" {
			continue
		}
		c := p.conflicts[row.ItemID]
		if origin := designContinuationWork(c, p.designHistory[c.DesignRunID]); origin != nil && !isExpressLane(origin.Decision.LaneID) && (!p.tick.ItemWorktrees || origin.Decision.LaneID == row.ItemID) && !released[origin.Decision.LaneID] {
			p.workerLanes[origin.Decision.LaneID] = row.ItemID
		}
	}
}

func (p *planner) reserveDrainingWork(items []itemRow, edges map[string][]itemEdge) ([]bool, error) {
	p.pausedBlocked = map[string]bool{}
	p.pausedReserved = map[string]string{}
	if p.tick.AvailableLanes == nil || p.tick.examineItem != "" {
		return nil, nil
	}
	pausedByItem := map[string]bool{}
	var pausedOfferedLanes []string
	if err := p.withReader(func(r *store.Reader) error {
		for _, row := range items {
			work := p.works[row.ItemID]
			if work == nil || work.Done || work.LaneReleased {
				continue
			}
			paused, err := pausedPendingWork(r, work)
			if err != nil {
				return err
			}
			var ownLeases []LaneLease
			if paused {
				ownLeases, err = activeLeases(r, p.at, []string{work.Decision.LaneID})
				if err != nil {
					return err
				}
			}
			if !paused {
				continue
			}
			if work.LaneBusyByOther || (work.ReopenedPausedJudge && len(ownLeases) > 0) {
				p.pausedBlocked[row.ItemID] = true
				if p.captureStart == nil {
					p.laneShort = true
				}
				continue
			}
			if len(ownLeases) > 0 {
				continue
			}
			pausedByItem[row.ItemID] = true
			if lane := work.Decision.LaneID; lane != "" && p.offersLane(lane) {
				pausedOfferedLanes = append(pausedOfferedLanes, row.ItemID)
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if len(pausedByItem) == 0 {
		return nil, nil
	}
	capacityUsed := maps.Clone(p.assigned)
	if capacityUsed == nil {
		capacityUsed = map[string]bool{}
	}
	claimCapacity := func(express bool) (string, bool) {
		if express {
			for _, lane := range *p.tick.AvailableLanes {
				if isExpressLane(lane) && !capacityUsed[lane] && !p.held[lane] {
					capacityUsed[lane] = true
					return lane, true
				}
			}
		}
		for _, lane := range *p.tick.AvailableLanes {
			if !strings.HasPrefix(lane, "desk-") && !isExpressLane(lane) && !capacityUsed[lane] && !p.held[lane] {
				capacityUsed[lane] = true
				return lane, true
			}
		}
		return "", false
	}
	type drainingSlot struct {
		lane    string
		express bool
	}
	var drainingUsed []drainingSlot
	seenWork := map[string]bool{}
	checkLiveDraining := func(itemID string, express bool, work *pendingWork) error {
		if work == nil || work.Done || work.LaneReleased || seenWork[itemID] {
			return nil
		}
		seenWork[itemID] = true
		lane := work.Decision.LaneID
		if lane == "" || p.offersLane(lane) || documentDesk(lane) || p.tick.OutLanes[lane] {
			return nil
		}
		var live bool
		if err := p.withReader(func(r *store.Reader) error {
			var err error
			live, err = liveDrainingWorker(r, work, p.at)
			return err
		}); err != nil || !live {
			return err
		}
		if slot, ok := claimCapacity(express); ok {
			drainingUsed = append(drainingUsed, drainingSlot{lane: slot, express: express})
		} else if len(pausedOfferedLanes) > 0 {
			last := len(pausedOfferedLanes) - 1
			p.pausedBlocked[pausedOfferedLanes[last]] = true
			pausedOfferedLanes = pausedOfferedLanes[:last]
		}
		return nil
	}
	for _, row := range items {
		if err := checkLiveDraining(row.ItemID, row.Express, p.works[row.ItemID]); err != nil {
			return nil, err
		}
	}
	for itemID, work := range p.works {
		if err := checkLiveDraining(itemID, false, work); err != nil {
			return nil, err
		}
	}
	var reservedSlots []bool
	drainingCommitted := false
	for _, row := range items {
		if !pausedByItem[row.ItemID] {
			continue
		}
		work := p.works[row.ItemID]
		lane := work.Decision.LaneID
		if lane == "" || documentDesk(lane) {
			continue
		}
		if p.tick.OutLanes[lane] {
			p.pausedBlocked[row.ItemID] = true
			continue
		}
		_, waiting := p.waits[row.ItemID]
		var d Decision
		if err := p.withReader(func(r *store.Reader) error {
			var err error
			d, err = pendingDecisionExcept(r, work, p.at, p.inputs[row.ItemID], p.tick.BriefTemplate, p.policy, p.shut, p.tick.GatesInFlight, p.tick.ownExaminationLane, p.tick.ownExaminationRunID, waiting)
			return err
		}); err != nil {
			return nil, err
		}
		if (d.Action != ActionSettle && d.Action != ActionJudge) || d.WorkflowRelease {
			continue
		}
		if row.State == lifecycleFor(p.rules(), row.Kind).Ready && p.dependencyBlocked(edges[row.ItemID]) && d.Action == ActionJudge {
			continue
		}
		if p.tick.ItemWorktrees && lane == row.ItemID {
			limit := p.runningAgentLimit
			if limit == 0 && p.tick.AvailableLanes != nil {
				limit = ordinaryLaneCount(*p.tick.AvailableLanes)
			}
			if row.Express || len(p.activeOrdinaryAgents) < limit {
				if p.captureStart == nil {
					p.pausedReserved[row.ItemID] = lane
					if !row.Express {
						p.claimOrdinaryAgentSlot(false, false, lane, "paused:"+row.ItemID)
					}
				}
				reservedSlots = append(reservedSlots, row.Express)
			} else {
				p.pausedBlocked[row.ItemID] = true
			}
			continue
		}
		if p.offersLane(lane) {
			continue
		}
		if slot, ok := claimCapacity(row.Express); ok {
			if p.captureStart == nil {
				p.assigned[slot] = true
				p.pausedReserved[row.ItemID] = slot
				if !row.Express {
					p.claimOrdinaryAgentSlot(false, false, slot, "paused:"+row.ItemID)
				}
			}
			reservedSlots = append(reservedSlots, row.Express)
		} else {
			p.pausedBlocked[row.ItemID] = true
			if p.captureStart == nil {
				p.laneShort = true
			}
			if !drainingCommitted {
				drainingCommitted = true
				for _, ds := range drainingUsed {
					if p.captureStart == nil {
						p.assigned[ds.lane] = true
					}
					reservedSlots = append(reservedSlots, ds.express)
				}
			}
		}
	}
	return reservedSlots, nil
}

// planItems decides every item in order with the planner's lane state, and answers the
// decisions and, for each lane a dispatch or retry took, the item that took it.
func (p *planner) planItems(items []itemRow, edges map[string][]itemEdge, faults map[string]ItemFault, works map[string]*pendingWork, inputs map[string]*RunInputs, retries map[string]retryRow, rewriteOwnerHolds, rewriteHolds map[string]string, unshared map[string]bool, hasNodes bool, buildHash string, policy *Policy, shut map[string]bool, tick Pass, root string, def definition.Definition, at time.Time) ([]record.Envelope, map[string]string, error) {
	if hook := planItemsHook.Load(); hook != nil {
		(*hook)()
	}
	claimed := map[string]string{}
	if len(items) > 1 {
		hasConflict := false
		conflictRet := make(map[string]bool, len(items))
		for _, it := range items {
			if p.finished(it.State) || it.Express {
				continue
			}
			if ret := p.returnedEnding(it.ItemID); ret != nil && ret.Cause == RefusalConflict {
				conflictRet[it.ItemID] = true
				hasConflict = true
			}
		}
		if hasConflict {
			in := make([]dispatchorder.Item, len(items))
			waits := map[string][]string{}
			for i, row := range items {
				in[i] = dispatchItemForRow(row, works[row.ItemID], p.finished(row.State), conflictRet[row.ItemID])
				for _, e := range edges[row.ItemID] {
					if e.Kind == item.EdgeKindBlockedBy {
						waits[row.ItemID] = append(waits[row.ItemID], e.Target)
					}
				}
			}
			res := dispatchorder.Promote(in, waits)
			byID := make(map[string]itemRow, len(items))
			for _, row := range items {
				byID[row.ItemID] = row
			}
			reordered := make([]itemRow, 0, len(items))
			for _, id := range res.Order {
				row := byID[id]
				row.Express = res.Express[id]
				reordered = append(reordered, row)
			}
			items = reordered
		}
	}
	p.items = items
	if err := p.withReader(func(r *store.Reader) error {
		var err error
		p.dispatchStop, err = unrelatedstop.Find(context.Background(), r)
		return err
	}); err != nil {
		return nil, nil, readFailure(err)
	}
	p.seedLivePaths(items, works, faults, root)
	p.seedActiveFixers(items, works, faults)
	known, err := deliveryCatalog(root)
	if err != nil {
		return nil, nil, err
	}
	iceboxDocs, err := readIceboxDesignDocs(root, tick.SyncRoadmaps)
	if err != nil {
		return nil, nil, err
	}
	p.iceboxDocs = iceboxDocs
	var iceboxSchema versionSchema
	if len(iceboxDocs) > 0 {
		if err := p.withReader(func(r *store.Reader) error {
			var err error
			iceboxSchema, err = readVersionSchema(r)
			return err
		}); err != nil {
			return nil, nil, readFailure(err)
		}
	}
	p.iceboxSchema = iceboxSchema
	// Ticket-referenced admission (D-FD1, D-FD2): an item whose last run failed, and any
	// lane under a T3-suspended inputs_hash, is held by its fingerprint's ticket.
	var diagState diagnosisState
	if err := p.withReader(func(r *store.Reader) error {
		var err error
		diagState, err = diagnosisLoad(r, p.tick.sessionID)
		return err
	}); err != nil {
		return nil, nil, readFailure(err)
	}
	var diagBaseTip string
	if p.tick.startRefs != nil {
		diagBaseTip = p.tick.startRefs.tip
	} else if root != "" {
		if sha, ok := revParseLooseFast(root, trunkBranchFor(root)); ok {
			diagBaseTip = sha
		}
	}
	p.diagBaseTip, p.diagBuildHash = diagBaseTip, buildHash
	probeCache := tick.DiagnosisProbeCache
	if probeCache == nil {
		probeCache = diagnosisProbeCacheFor("", "")
	}
	liveHolders := map[string]bool{}
	for id, w := range works {
		if w != nil && !w.Done {
			liveHolders[id], liveHolders[w.Decision.LaneID] = true, true
		}
	}
	decisions := make([]record.Envelope, 0, len(items))
	var itemOrder map[string]int
	for idx, item := range items {
		work := works[item.ItemID]
		if !tick.plansItem(item.ItemID, work) {
			continue
		}
		var decision Decision
		ownerOwed := item.State == StateInQueue && item.OwnerOwed != nil
		wait, waiting := p.waits[item.ItemID]
		fault, faulted := faults[item.ItemID]
		var faultRetry *retry
		if faulted && !p.finished(item.State) && (isTransientRetryFault(fault.Reason) || supersededByRetry[fault.Reason]) {
			faultRetry = p.retryFor(item.ItemID)
		}
		var planEval holdlifecycle.EvaluatePlanOutput
		if faulted && !p.finished(item.State) {
			in := holdlifecycle.EvaluatePlanInput{
				ItemID:      item.ItemID,
				Finished:    false,
				FaultReason: fault.Reason,
				FaultRunID:  fault.RunID,
				HoldEnabled: holdEnabled(def, fault.Reason),
			}
			if faultRetry != nil {
				in.HasRetry = true
				in.RetryID = faultRetry.retryID
				in.SupersedesRunID = faultRetry.supersedesRunID
				in.RetryRefusal = faultRetry.refusal
			}
			if work != nil {
				in.HasWork = true
				in.WorkDone = work.Done
				in.WorkHasCandidate = work.Candidate != nil
				in.WorkBoundaryFailed = work.BoundaryFailed
				if work.Decision.RunRequest != nil {
					in.WorkRunID = work.Decision.RunRequest.RunID
				}
			}
			if res, stepErr := holdlifecycle.Step(context.Background(), holdlifecycle.ClassifyFaultState(fault.Reason), holdlifecycle.EventEvaluatePlan, in, holdlifecycle.DefaultHandlers{}); stepErr == nil {
				if out, ok := res.Output.(holdlifecycle.EvaluatePlanOutput); ok {
					planEval = out
				}
			}
		}
		faultSuperseded := faulted && planEval.FaultSuperseded
		faultHeld := faulted && !faultSuperseded && !p.finished(item.State) && holdEnabled(def, fault.Reason)
		workSuperseded := faultSuperseded && planEval.WorkSuperseded
		obsHold, held := p.obstacleHolds[item.ItemID]
		if waiting && (work == nil || work.Done || workSuperseded || faultHeld || (work.Candidate != nil && candidateHeldWait(wait))) {
			decision = p.namedWaitDecision(item.ItemID, wait)
		} else if faultHeld {
			decision = Decision{ItemID: item.ItemID, Action: ActionHold, Reason: fault.Reason, LaneID: fault.LaneID, From: "held"}
			identifyDecision(&decision)
		} else if reason := tick.loopHolds[item.ItemID]; reason != "" && (works[item.ItemID] == nil || works[item.ItemID].Done || workSuperseded) && holdEnabled(def, reason) {
			// The loop will not stage this item (Loop.heldFor), so it is held before any
			// lane is offered: a lane given to it would sit unused for the pass while the
			// next item in order is held as no-lane.
			decision = Decision{ItemID: item.ItemID, Action: ActionHold, Reason: reason, From: "held", Attempt: p.nextAttempt(item.ItemID)}
			identifyDecision(&decision)
		} else if diagDec, heldByDiag := p.diagnosisPreAdmitDecision(diagState, probeCache, item, inputs[item.ItemID], policy, diagBaseTip, buildHash, at, liveHolders, def, work, workSuperseded); heldByDiag {
			decision = diagDec
		} else if work != nil && !work.Done && !workSuperseded {
			// An operator retry targeting this pending candidate's run withdraws it before
			// settlement or gating can proceed.
			if p.lands() && work.Candidate != nil && work.Decision.RunRequest != nil && !work.BoundaryFailed && (!faultHeld || supersededByRetry[fault.Reason]) {
				if retry := p.retryFor(item.ItemID); retry != nil && retry.refusal == "" && retry.supersedesRunID == work.Decision.RunRequest.RunID {
					decision = Decision{ItemID: item.ItemID, Action: ActionHold, Reason: ReasonRetry, LaneID: work.Decision.LaneID, RunRequest: work.Decision.RunRequest, From: "held"}
					identifyDecision(&decision)
					goto decisionReady
				}
			}
			// An already dispatched attempt advances before readiness and retry
			// rules: a terminal record is work to settle, not a retry to authorize.
			// An item already terminal by another route settles it unjudged instead
			// (terminal_item.go); a workflow item is released below on the same fact.
			settled := false
			terminalSettled := false
			if p.finished(item.State) && (work.Decision.Workflow == nil || work.Decision.WorkflowSource == "implicit") {
				if err := p.withReader(func(r *store.Reader) error {
					var err error
					decision, settled, err = terminalSettlementExcept(r, work, at, tick.ownExaminationLane, tick.ownExaminationRunID)
					return err
				}); err != nil {
					return nil, nil, readFailure(err)
				}
				terminalSettled = settled
			}
			if !settled && !work.BoundaryFailed {
				endLive := closedState(def, item.State)
				if !endLive && item.State == StateLanded {
					if err := p.withReader(func(r *store.Reader) error {
						var err error
						endLive, err = operatorFinishedLanding(r, item.ItemID)
						return err
					}); err != nil {
						return nil, nil, readFailure(err)
					}
				}
				if endLive {
					// Do not resume a worker or offer another node while the drain
					// is ending the superseded run.
					decision = work.Decision
					decision.Action, decision.Reason, decision.From, decision.To = ActionHold, ReasonItemAlreadyTerminal, "held", ""
					identifyDecision(&decision)
					settled = true
				}
			}
			var liveFirstSegment bool
			if !settled {
				// The evaluator's retained handoff can be retried if it never
				// launched. A wait bars the next launch, not the live face;
				// treating it as an ordinary hold can stop the loop before it
				// settles the worker's result.
				if len(tick.runFaces) != 0 && (waiting || evaluatorNode(work.Decision)) {
					if err := p.withReader(func(r *store.Reader) error {
						var err error
						liveFirstSegment, err = liveFirstSegmentWorker(r, work, at, tick.runFaces)
						return err
					}); err != nil {
						return nil, nil, readFailure(err)
					}
				}
				if liveFirstSegment {
					decision = work.Decision
					decision.From, decision.To, decision.Action, decision.Reason = "running", "", ActionHold, ReasonRunLive
					identifyDecision(&decision)
				} else {
					if err := p.withReader(func(r *store.Reader) error {
						var err error
						decision, err = pendingDecisionExcept(r, definitionWork(def, work), at, inputs[item.ItemID], tick.BriefTemplate, policy, shut, tick.GatesInFlight, tick.ownExaminationLane, tick.ownExaminationRunID, waiting)
						return err
					}); err != nil {
						return nil, nil, readFailure(err)
					}
					if rc, ok := p.rewriteCalls[item.ItemID]; ok && !waiting && p.lands() && work.Ready {
						decision = p.rewriteCallDecision(item, rc, work)
						goto decisionReady
					}
					if entries := p.pendingLeftUndone[item.ItemID]; len(entries) > 0 && !waiting && p.lands() && (decision.Action == ActionJudge || (isDispatch(decision) && evaluatorNode(decision))) {
						decision = p.leftUndoneDecision(item, work, entries)
						goto decisionReady
					}
				}
			}
			ownerNextNode := ownerOwed && (work.Ready || decision.Action == ActionDispatch || decision.Action == ActionRetry)
			// A dependency added while a step is running blocks after that step:
			// the running or finished step still settles, and only a next dispatch
			// or candidate judgment waits on the dependency.
			lc := lifecycleFor(def, item.Kind)
			depBlocked := item.State == lc.Ready && p.dependencyBlocked(edges[item.ItemID])
			// An item whose live-run failed is repaired forward: a dependent with work in
			// flight keeps it and waits before landing, under its own reason.
			liveHold := item.State == lc.Ready && p.upstreamLiveFailed(edges[item.ItemID])
			depHold := depBlocked && (work.Ready || isDispatch(decision) || decision.Action == ActionJudge)
			// Only work already in flight waits on the repair: a fresh dispatch is governed
			// by the unmet edge (queued) or by the owed proof (OQ-LP2).
			liveHold = liveHold && (work.Ready || decision.Action == ActionJudge)
			depHold = depHold || liveHold
			// An unmapped item seat bars another launch, not settlement of work
			// already started under an earlier policy.
			if err == nil && !ownerNextNode && !depHold && isDispatch(decision) && (!unshared[item.ItemID] || itemIsComment(item.ItemID)) {
				if hold, ok := unmappedSeatHold(policy, item, decision.Attempt); ok {
					decision = hold
				}
			}
			// A node waiting to start whose decision lane has left the rotation (a refused
			// claim took it out) cannot be offered that lane again: it is planned onto a
			// free one, as a released lane is.
			laneOut := work.Ready && !work.Done && tick.OutLanes[work.Decision.LaneID]
			migratePoolLane := p.tick.ItemWorktrees && work.Ready && !work.Done && !work.LaneReleased && isPoolLaneName(work.Decision.LaneID) && !documentDesk(work.Decision.LaneID)
			detachedNode := work.Ready && work.LaneReleased
			// A successor to classification (or a restarted node) may be ready to
			// run without owning its fork. Check before it can take a free lane,
			// just as for a fresh dispatch. Running work and settlement still proceed.
			var fork, forkHolder string
			if err == nil && !depHold && p.lands() && (isDispatch(decision) || decision.Action == ActionJudge) {
				fork = item.Delivery.ActiveFork()
				allowSelf := work.Ready || decision.WorkflowRestart || decision.Action == ActionJudge
				forkHolder, _ = p.forkHeldByItem(fork, item.ItemID, allowSelf)
			}
			if err == nil && !terminalSettled && work.Decision.Workflow != nil && !work.BoundaryFailed {
				// Settle a completed node before holding the next one: its result is
				// already work done, not a new dispatch. An unmet dependency holds the
				// next step below instead of discarding the settled workflow.
				// An answer-and-check workflow runs while its item is blocked on the conflict
				// it answers; that is not a reason to release it.
				conflictLive := work.Decision.BlockConflict != nil && item.State == lc.Blocked && p.conflicts[item.ItemID].WaitingOn == "design"
				invalid := ownerNextNode || (item.State != lc.Ready && !conflictLive) || p.questionState(item).reason != ""
				// The persisted graph, including source digests, owns this attempt.
				// Editing its source does not invalidate or replace an in-flight node, and
				// neither does an edit to the item's block or fence: the owner ruled on
				// 2026-11-17 that such an edit is no fact for the work (audit finding F-07).
				if invalid {
					laneID := decision.LaneID
					if ownerOwed {
						laneID = work.Decision.LaneID
					}
					var leases []LaneLease
					if !(work.LaneReleased && work.Candidate == nil) && (!ownerNextNode || !work.LaneReleased) {
						var leaseErr error
						if err := p.withReader(func(r *store.Reader) error {
							leases, leaseErr = activeLeasesExcept(r, at, []string{laneID}, tick.ownExaminationLane, tick.ownExaminationRunID)
							return leaseErr
						}); err != nil {
							return nil, nil, readFailure(err)
						}
					}
					if len(leases) == 0 {
						keepEnding := false
						if decision.Action == ActionHold && decision.Reason == ReasonItemAlreadyTerminal {
							if err := p.withReader(func(r *store.Reader) error {
								var unfinishedErr error
								keepEnding, unfinishedErr = workHasUnfinishedRun(r, work)
								return unfinishedErr
							}); err != nil {
								return nil, nil, readFailure(err)
							}
						}
						if !keepEnding {
							decision = work.Decision
							decision.From = "running"
							decision.Action, decision.Reason, decision.To = ActionSettle, "workflow-invalidated", "held"
							decision.WorkflowRelease = true
							identifyDecision(&decision)
						}
					} else if ownerNextNode && (decision.Action == ActionDispatch || decision.Action == ActionRetry) {
						decision = work.Decision
						decision.From, decision.To = "running", ""
						decision.Action, decision.Reason = ActionHold, ReasonRunLive
						identifyDecision(&decision)
					}
				}
			}
			if err != nil {
				return nil, nil, readFailure(err)
			}
			if p.pausedBlocked[item.ItemID] && (decision.Action == ActionSettle || decision.Action == ActionJudge) && !decision.WorkflowRelease {
				from := "running"
				if decision.Action == ActionJudge {
					from = "candidate"
				}
				decision.From, decision.To = from, ""
				decision.Action, decision.Reason = ActionHold, ReasonNoLane
				identifyDecision(&decision)
			}
			// Assign a replacement lane only after every hold check (including
			// candidatePathHolder and pausedBlocked) has settled: assigning first
			// would leave the lane marked p.assigned when a later hold converts
			// ActionJudge into ActionHold, starving later items of that free lane.
			if err == nil && (work.LaneReleased || laneOut || migratePoolLane) && !waiting && !ownerNextNode && !depHold && decision.Action != ActionHold && !decision.WorkflowRelease && forkHolder == "" {
				if detachedNode {
					// A released first node has no staged state to resume. Keep the
					// selected request, but stage it fresh on the newly assigned lane.
					decision.WorkflowRestart = false
				}
				isCommand := isCommandDecision(decision) || (decision.Action == ActionJudge && item.JudgeMode != "agent")
				runKey := ""
				if decision.RunRequest != nil {
					runKey = decision.RunRequest.RunID
				}
				exclReason, exclDeferred := "", ""
				if isDispatch(decision) || decision.Action == ActionJudge {
					exclReason, exclDeferred = p.exclusiveStartHold(item.ItemID, item.Exclusive)
				}
				var lane string
				isMechanic := isMechanicDecision(decision, item)
				slotOpen := exclReason == "" && p.agentSlotOpen(item.Express, isMechanic, isCommand, runKey)
				limitFull := exclReason == "" && !slotOpen && (isMechanic || p.runningAgentLimit > 0)
				wtBound, wtMover := false, ""
				if slotOpen && !isCommand {
					wtBound, wtMover = p.worktreeBoundReached(item.ItemID)
				}
				ok := slotOpen && !wtBound
				if ok {
					lane, ok = p.freeLaneForItem(item.ItemID, item.Express)
					if !ok && decision.Action == ActionJudge {
						if itemOrder == nil {
							itemOrder = make(map[string]int, len(items))
							for i, row := range items {
								itemOrder[row.ItemID] = i
							}
						}
						lane, ok = p.freeLaneOverLaterReservation(item.Express, itemOrder, idx)
					}
				}
				if !ok {
					if exclReason != "" {
						decision.Action, decision.Reason, decision.To = ActionHold, exclReason, ""
						decision.DeferredBy = exclDeferred
					} else if wtBound {
						decision.Action, decision.Reason, decision.To = ActionHold, ReasonWorktreeBound, ""
						decision.DeferredBy = wtMover
					} else if limitFull {
						decision.Action, decision.Reason, decision.To = ActionHold, ReasonAgentLimit, ""
						decision.DeferredBy = p.agentSlotDeferredBy(isMechanic)
					} else {
						decision.Action, decision.Reason, decision.To = ActionHold, ReasonNoLane, ""
					}
				} else {
					decision.LaneID = lane
					req := *decision.RunRequest
					req.LaneID = lane
					decision.RunRequest = &req
					if p.captureStart == nil {
						if p.needsNewWorktree(item.ItemID) {
							p.plannedNewWorktrees++
						}
						p.assigned[lane] = true
						p.claimAgentSlot(item.Express, isMechanic, isCommand, lane, runKey)
						p.recordPlannedStart(item.ItemID, item.Exclusive, runKey)
					}
				}
				identifyDecision(&decision)
			}
			if !(work.LaneReleased || laneOut) && decision.Action == ActionJudge && item.JudgeMode == "agent" && !decision.WorkflowRelease && !item.Express && !isExpressLane(decision.LaneID) && !strings.HasPrefix(decision.LaneID, "desk-") && p.pausedReserved[item.ItemID] == "" {
				isCommand := isCommandDecision(decision)
				runKey := "judge:" + item.ItemID
				if decision.RunRequest != nil && decision.RunRequest.RunID != "" {
					runKey = decision.RunRequest.RunID
				}
				isMechanic := isMechanicDecision(decision, item)
				if !p.agentSlotOpen(item.Express, isMechanic, isCommand, runKey) {
					decision.From, decision.To = "candidate", ""
					if isMechanic || p.runningAgentLimit > 0 {
						decision.Action, decision.Reason = ActionHold, ReasonAgentLimit
						decision.DeferredBy = p.agentSlotDeferredBy(isMechanic)
					} else {
						decision.Action, decision.Reason = ActionHold, ReasonNoLane
					}
					identifyDecision(&decision)
				} else {
					p.claimAgentSlot(item.Express, isMechanic, isCommand, decision.LaneID, runKey)
				}
			}
			if depHold && !decision.WorkflowRelease {
				reason := ReasonBlocked
				if liveHold {
					reason = ReasonUpstreamLiveFailed
				}
				decision = Decision{ItemID: item.ItemID, Attempt: decision.Attempt, From: "held", Action: ActionHold, Reason: reason}
				identifyDecision(&decision)
			}
			if forkHolder != "" && (isDispatch(decision) || decision.Action == ActionJudge) {
				decision = Decision{ItemID: item.ItemID, Attempt: decision.Attempt, From: "held", Action: ActionHold, Reason: ReasonForkHeld, DeferredBy: forkHolder}
				identifyDecision(&decision)
			}
			if !(work.LaneReleased || laneOut || migratePoolLane) && (isDispatch(decision) || decision.Action == ActionJudge) && !decision.WorkflowRelease {
				if exclReason, exclDeferred := p.exclusiveStartHold(item.ItemID, item.Exclusive); exclReason != "" {
					from := "running"
					if decision.Action == ActionJudge {
						from = "candidate"
					}
					decision.From, decision.To = from, ""
					decision.Action, decision.Reason, decision.DeferredBy = ActionHold, exclReason, exclDeferred
					identifyDecision(&decision)
				} else {
					runKey := ""
					if decision.RunRequest != nil {
						runKey = decision.RunRequest.RunID
					}
					p.recordPlannedStart(item.ItemID, item.Exclusive, runKey)
				}
			}
			if detachedNode && decision.Action == ActionHold {
				// The recorded lane is historical, not a reservation for the waiting node.
				decision.LaneID = ""
				if decision.RunRequest != nil {
					req := *decision.RunRequest
					req.LaneID = ""
					decision.RunRequest = &req
				}
				identifyDecision(&decision)
			}
			// Keep a live segment's running decision and report the wait separately.
			if waiting && !liveFirstSegment && !decision.liveContinuation && (decision.Action == ActionHold || isDispatch(decision)) {
				if p.maskedWorkers != nil && mayMaskPendingWorker(decision) {
					p.maskedWorkers[item.ItemID] = decision
				}
				decision = p.namedWaitDecision(item.ItemID, wait)
			}
			if p.captureStart == nil && p.lands() && fork != "" && isDispatch(decision) {
				p.forks = append(p.forks, plannedFork{itemID: item.ItemID, fork: fork})
			}
		} else if lc := lifecycleFor(def, item.Kind); p.tick.FullProofPending && item.State == lc.Ready && !IsTrunkFixer(item.ItemID) {
			decision = Decision{ItemID: item.ItemID, Action: ActionHold, Reason: ReasonTrunkProofPending, From: "held", Attempt: p.nextAttempt(item.ItemID)}
			identifyDecision(&decision)
		} else if lc := lifecycleFor(def, item.Kind); item.State == lc.Ready && p.notDue(item) {
			decision = p.decide(item, edges[item.ItemID])
			identifyDecision(&decision)
		} else if ownerOwed {
			decision = Decision{ItemID: item.ItemID, Action: ActionHold, Reason: ReasonOwnerOnlyOwed, From: "held", Attempt: p.nextAttempt(item.ItemID)}
			identifyDecision(&decision)
		} else if held && !lc.IsFinished(item.State) && holdEnabled(def, obsHold.ReasonCode()) && !(item.State == lc.Ready && retries[item.ItemID].SupersedesRunID == obsHold.RunID && p.latest[item.ItemID] == obsHold.RunID) {
			if item.State == lc.Ready && len(p.conditionWaits[item.ItemID]) > 0 {
				if p.isBlocked(item, edges[item.ItemID]) {
					decision = Decision{ItemID: item.ItemID, Action: ActionHold, Reason: ReasonBlocked, From: "held", Attempt: p.nextAttempt(item.ItemID)}
				} else if q := p.questionState(item); q.reason != "" {
					decision = Decision{ItemID: item.ItemID, Action: ActionHold, Reason: q.reason, QuestionID: q.questionID, QuestionRefs: q.questionRefs, DeferredBy: q.deferredBy, From: "held", Attempt: p.nextAttempt(item.ItemID)}
				} else {
					decision = Decision{ItemID: item.ItemID, Action: ActionHold, Reason: ReasonConditionWait, ConditionKeys: conditionKeys(p.conditionWaits[item.ItemID]), From: "held", Attempt: p.nextAttempt(item.ItemID)}
				}
			} else {
				decision = Decision{ItemID: item.ItemID, Action: ActionHold, Reason: obsHold.ReasonCode(), From: "held", Attempt: p.nextAttempt(item.ItemID)}
			}
			identifyDecision(&decision)
		} else if rewriteOwnerHolds[item.ItemID] != "" && !lc.IsFinished(item.State) {
			decision = Decision{ItemID: item.ItemID, Action: ActionHold, Reason: rewriteOwnerHolds[item.ItemID], From: "held", Attempt: p.nextAttempt(item.ItemID)}
			identifyDecision(&decision)
		} else if rewriteHolds[item.ItemID] != "" && !itemIsComment(item.ItemID) && !lc.IsFinished(item.State) {
			decision = Decision{ItemID: item.ItemID, Action: ActionHold, Reason: ReasonAwaitsRewrite, DeferredBy: rewriteHolds[item.ItemID], From: "held", Attempt: p.nextAttempt(item.ItemID)}
			identifyDecision(&decision)
		} else if iceboxReason, iceboxErr := func() (string, error) {
			var reason string
			if err := p.withReader(func(r *store.Reader) error {
				var iErr error
				reason, iErr = checkIceboxHold(r, item, root, lc.Ready, holdEnabled(def, ReasonIcebox), iceboxDocs, iceboxSchema)
				return iErr
			}); err != nil {
				return "", err
			}
			return reason, nil
		}(); iceboxErr != nil {
			return nil, nil, readFailure(iceboxErr)
		} else if iceboxReason != "" {
			decision = Decision{ItemID: item.ItemID, Action: ActionHold, Reason: iceboxReason, From: "held", Attempt: p.nextAttempt(item.ItemID)}
			identifyDecision(&decision)
		} else if unshared[item.ItemID] && !itemIsComment(item.ItemID) && !lc.IsFinished(item.State) {
			// Only an open item needs triage. A cached unshared set (DocPrereqsCache) can
			// predate the landing that retired the item's block, so it is re-read against
			// the item's state here rather than trusted.
			if err := p.withReader(func(r *store.Reader) error {
				decision, err = p.triageDecision(r, item)
				return err
			}); err != nil {
				return nil, nil, err
			}
		} else {
			_, hasSplit := p.splitCalls[item.ItemID]
			_, hasRewrite := p.rewriteCalls[item.ItemID]
			if hold, ok := unmappedSeatHold(policy, item, p.nextAttempt(item.ItemID)); !hasSplit && !hasRewrite && ok && !lc.IsFinished(item.State) {
				decision = hold
				goto decisionReady
			}
			var (
				w                *Workflow
				selected, source string
				loadErr          error
			)
			_, hasSplit = p.splitCalls[item.ItemID]
			if (!hasSplit && !hasRewrite) || !p.lands() || item.State != lc.Ready {
				_ = p.withReader(func(r *store.Reader) error {
					w, selected, source, loadErr = selectWorkflow(r, root, item, tick.WorkflowDefaults, policy)
					return nil
				})
			}
			if loadErr == nil && def.Completes == "landing" {
				var seatExplicit bool
				_ = p.withReader(func(r *store.Reader) error {
					seatExplicit, _ = requestmeta.SeatExplicit(r, item.ItemID)
					return nil
				})
				w = planDelivery(w, selected, item, known, p.unanchored(item), seatExplicit, p.splitPartSkipClassify(item, known))
			}
			if loadErr == nil && workflowHasPlanStage(w) {
				p.workflowHasPlan[item.ItemID] = true
			}
			routed := item
			resumeNode := 0
			retainedGraph := false
			e := p.returnedEnding(item.ItemID)
			if retry := p.retryFor(item.ItemID); retry != nil && retry.refusal == "" {
				c := p.operatorRetryCandidate(item.ItemID, retry.supersedesRunID)
				if c != nil && !c.Available {
					e = nil
				}
				if c != nil && c.Available && c.WorkerSession != nil && c.WorkerSession.Workflow != nil {
					s := c.WorkerSession
					if s.NodeIndex >= 0 && s.NodeIndex < len(s.Workflow.Stages) && s.Workflow.Stages[s.NodeIndex].Access == "write" {
						w, resumeNode, loadErr = s.Workflow, s.NodeIndex, nil
						retainedGraph = true
					}
				}
			}
			if e != nil && e.WorkerSession != nil && policy != nil && (item.Express || !isExpressLane(e.WorkerSession.LaneID)) && p.retainedLaneFreeFor(e.WorkerSession.LaneID, item.ItemID) {
				s := e.WorkerSession
				if s.Workflow != nil && s.NodeIndex >= 0 && s.NodeIndex < len(s.Workflow.Stages) {
					stage := s.Workflow.Stages[s.NodeIndex]
					backend := policy.FirstBackend(item.ItemID, stage.Seat)
					if !p.shut[backend] && workerSessionReason(s, policy.Request(item.ItemID, s.LaneID, attemptRunID(item.ItemID, p.nextAttempt(item.ItemID)), backend)) == "resumed-worker" {
						w, resumeNode, loadErr = s.Workflow, s.NodeIndex, nil
						retainedGraph = true
					}
				} else if s.Workflow == nil && source == "implicit" && w != nil && loadErr == nil && len(w.Stages) > 0 {
					backend := policy.FirstBackend(item.ItemID, w.Stages[0].Seat)
					if !p.shut[backend] && workerSessionReason(s, policy.Request(item.ItemID, s.LaneID, attemptRunID(item.ItemID, p.nextAttempt(item.ItemID)), backend)) == "resumed-worker" {
						resumeNode = 0
						retainedGraph = true
					}
				}
			}
			// The build step runs again on the candidate the verifier or gate read, in a fresh
			// session when the writer's cannot be resumed, and on whatever lane the plan
			// offers: the graph (with any expanded pieces and the inserted work stage) is
			// retained even when the original lane is unavailable.
			if !retainedGraph && (verifyBuildReturn(e) || verifyNoVerdictReturn(e) || pieceScopeReturn(e) || readOnlyBoundaryReturn(e)) && e.WorkerSession.NodeIndex >= 0 && e.WorkerSession.NodeIndex < len(e.WorkerSession.Workflow.Stages) {
				w, resumeNode, loadErr = e.WorkerSession.Workflow, e.WorkerSession.NodeIndex, nil
				retainedGraph = true
			}
			if !retainedGraph && gateBuildReturn(e) {
				if gw, gnode := buildStageForGateReturn(e.WorkerSession.Workflow, e.WorkerSession.NodeIndex); gw != nil {
					w, resumeNode, loadErr = gw, gnode, nil
					retainedGraph = true
				} else if gw, gnode := buildStageForGateReturn(w, -1); gw != nil && loadErr == nil {
					w, resumeNode = gw, gnode
					retainedGraph = true
				}
			}
			if !retainedGraph && conflictBuildReturn(e) {
				if e.WorkerSession != nil {
					if cw, cnode := buildStageForConflictReturn(e.WorkerSession.Workflow, e.WorkerSession.NodeIndex); cw != nil {
						w, resumeNode, loadErr = cw, cnode, nil
						retainedGraph = true
					}
				}
				if !retainedGraph && w != nil && loadErr == nil {
					if cw, cnode := buildStageForConflictReturn(w, -1); cw != nil {
						w, resumeNode = cw, cnode
						retainedGraph = true
					}
				}
			}
			var reused []string
			reusedFrom := 0
			if !retainedGraph && e == nil {
				if conflict, ok := p.conflicts[item.ItemID]; ok && conflict.Status == "answered" && conflict.RunID != "" {
					orig := p.inputDecision(conflict.RunID)
					if orig.Workflow != nil && orig.NodeIndex >= 0 && orig.NodeIndex < len(orig.Workflow.Stages) && conflict.ObjectorHeadSHA != "" {
						w, resumeNode, loadErr = orig.Workflow, orig.NodeIndex, nil
						retainedGraph = true
						if resumeNode > 0 && hasNodes {
							reusedFrom = orig.Attempt
							if reusedFrom == 0 {
								reusedFrom = p.nodeCounts[item.ItemID]
							}
							if reusedFrom > 0 {
								if err := p.withReader(func(r *store.Reader) error {
									outcomes, oErr := workflowOutcomes(r, item.ItemID, reusedFrom)
									if oErr != nil {
										return oErr
									}
									for i := 0; i < resumeNode; i++ {
										st := w.Stages[i]
										if st.Access == "read_only" && (outcomes[st.ID] == "passed" || outcomes[st.ID] == "skipped") {
											reused = append(reused, st.ID)
										}
									}
									return nil
								}); err != nil {
									return nil, nil, readFailure(err)
								}
							}
						}
					} else if orig.Workflow == nil && source == "implicit" && w != nil && loadErr == nil {
						resumeNode = 0
						retainedGraph = true
					}
				}
			}
			if _, retrying := retries[item.ItemID]; retrying && !retainedGraph && w != nil && loadErr == nil && hasNodes {
				reusedFrom = p.nextAttempt(item.ItemID) - 1
				if n := p.nodeCounts[item.ItemID]; n > 0 {
					reusedFrom = n
				}
				if err := p.withReader(func(r *store.Reader) error {
					resumeNode, reused, err = retainedReaders(r, item.ItemID, reusedFrom, w)
					return err
				}); err != nil {
					return nil, nil, readFailure(err)
				}
			}
			donor, hasWholeDonor := p.splitWholeDonor(item.ItemID)
			useSplitDonor := false
			if hasWholeDonor {
				if _, retrying := retries[item.ItemID]; !retrying && e == nil && p.nodeCounts[item.ItemID] == 0 && w != nil && loadErr == nil && !retainedGraph {
					slot := evaluatorSlot(w)
					if slot == "" && source == "split-part" && item.Workflow != "" && item.Workflow != singleWorkerWorkflow {
						if ew, ewErr := loadWorkflowWith(root, item.Workflow, policy, item.WorkflowArgs); ewErr == nil && evaluatorSlot(ew) != "" {
							w = ew
							selected = item.Workflow
							slot = evaluatorSlot(w)
						}
					}
					if slot != "" {
						for idx, stage := range w.Stages {
							if stage.ID == slot {
								resumeNode = idx
								useSplitDonor = true
								break
							}
						}
					}
				}
			}
			if !useSplitDonor {
				if ac, ok := p.amendedSplitCalls[item.ItemID]; ok && !ac.RequiresCandidateChange && ac.Call.DesignRunID != "" && p.latest[item.ItemID] == ac.Call.DesignRunID && e == nil && !retainedGraph {
					var workBase string
					_ = p.withReader(func(r *store.Reader) error {
						if rw, _, wb := reconstructSplitCallWorkflow(r, ac.Call); rw != nil {
							w, loadErr, workBase = rw, nil, wb
						}
						return nil
					})
					if w != nil && loadErr == nil {
						if d, idx, ok := amendedSplitDonor(ac.Call, workBase, w); ok {
							resumeNode = idx
							donor = d
							useSplitDonor = true
						}
					}
				} else if call, ok := p.noSplitCalls[item.ItemID]; ok && call.DesignRunID != "" && p.latest[item.ItemID] == call.DesignRunID && isPreVerifyS1Refusal(p.history.endings[call.RunID]) && e == nil && !retainedGraph {
					var workBase string
					_ = p.withReader(func(r *store.Reader) error {
						if rw, _, wb := reconstructSplitCallWorkflow(r, call); rw != nil {
							w, loadErr, workBase = rw, nil, wb
						}
						return nil
					})
					if w != nil && loadErr == nil {
						if d, idx, ok := amendedSplitDonor(call, workBase, w); ok {
							resumeNode = idx
							donor = d
							useSplitDonor = true
						}
					}
				}
			}
			if e != nil && e.Cause == RefusalVerifyNotDone && e.Replan {
				if w == nil {
					if call, ok := p.noSplitCalls[item.ItemID]; ok && call.RunID == e.RunID {
						_ = p.withReader(func(r *store.Reader) error {
							if rw, _, _ := reconstructSplitCallWorkflow(r, call); rw != nil {
								w, loadErr = rw, nil
							}
							return nil
						})
					} else if ac, ok := p.amendedSplitCalls[item.ItemID]; ok && ac.RequiresCandidateChange && ac.Call.RunID == e.RunID {
						_ = p.withReader(func(r *store.Reader) error {
							if rw, _, _ := reconstructSplitCallWorkflow(r, ac.Call); rw != nil {
								w, loadErr = rw, nil
							}
							return nil
						})
					}
				}
				if w != nil && loadErr == nil {
					for idx, stage := range w.Stages {
						if stage.Seat == "plan" {
							resumeNode = idx
							break
						}
					}
				}
			}
			if w != nil {
				if loadErr == nil {
					routed.Seat = w.Stages[resumeNode].Seat
					if w.Stages[resumeNode].Kind == "command" {
						routed.Command = &w.Stages[resumeNode]
					}
					if e != nil && e.Cause == RefusalVerifyNotDone && e.Replan && routed.Seat != "plan" {
						routed.Seat = "plan"
					}
				}
			} else if e != nil && e.Cause == RefusalVerifyNotDone && e.Replan {
				routed.Seat = "plan"
			}
			hold := ""
			_, hasRetry := retries[item.ItemID]
			obstacleReleased := p.latest[item.ItemID] != "" && p.releasedObstacles[item.ItemID] == p.latest[item.ItemID]
			missingWorktreeReleased := p.latest[item.ItemID] != "" && p.history.missingWorktreeSettled[p.latest[item.ItemID]]
			workflowReleased := p.latest[item.ItemID] != "" && p.history.workflowReleased[p.latest[item.ItemID]]
			if w != nil && hasNodes && !p.finished(item.State) && !hasRetry && !obstacleReleased && !missingWorktreeReleased && !workflowReleased && !p.waitReleased(item.ItemID) {
				if err := p.withReader(func(r *store.Reader) error {
					hold, err = commandNodeHold(r, item.ItemID)
					return err
				}); err != nil {
					return nil, nil, readFailure(err)
				}
			}
			if loadErr == nil && w != nil {
				if scopeErr := w.CheckScopes(nil); scopeErr != nil {
					hold = scopeErr.Error()
				}
			}
			if hold == "" && loadErr == nil && w != nil {
				if gp := p.rules().GraphPolicy; gp != nil && gp.MaxExpandedNodes > 0 && len(w.Stages) > gp.MaxExpandedNodes {
					hold = fmt.Sprintf("%s: %d nodes exceed graph_policy.max_expanded_nodes %d", ReasonWorkflowSizeBudget, len(w.Stages), gp.MaxExpandedNodes)
				}
			}
			if hold != "" {
				decision = Decision{ItemID: item.ItemID, Action: ActionHold, Reason: hold, From: "held", Attempt: p.nextAttempt(item.ItemID), Workflow: w}
				if hold == ReasonRepeatingCall {
					if priors := p.priors[item.ItemID]; len(priors) > 0 && priors[len(priors)-1].Repeated != nil && priors[len(priors)-1].Repeated.RunID != "" {
						decision.SupersedesRunID = priors[len(priors)-1].Repeated.RunID
					} else {
						decision.SupersedesRunID = p.latest[item.ItemID]
					}
				}
				if work := works[item.ItemID]; work != nil && work.Decision.Workflow != nil {
					decision.Workflow = work.Decision.Workflow
					decision.NodeIndex = work.Decision.NodeIndex
					decision.Attempt = work.Decision.Attempt
				}
			} else if loadErr != nil {
				decision = Decision{ItemID: item.ItemID, Action: ActionHold, Reason: ReasonWorkflowInvalid + ": " + strings.SplitN(loadErr.Error(), "\n", 2)[0], From: "held", Attempt: p.nextAttempt(item.ItemID)}
			} else {
				decision = p.decide(routed, edges[item.ItemID])
				conflictWorkflow := false
				if c := decision.BlockConflict; c != nil && c.WaitingOn == "design" && c.TriageVersion == "" && isDispatch(decision) && decision.RunRequest != nil && decision.RunRequest.Backend != "command" {
					cw, cwErr := conflictDesignWorkflow(root, tick.WorkflowDefaults, policy)
					if cwErr != nil {
						decision = Decision{ItemID: item.ItemID, Action: ActionHold, Reason: ReasonWorkflowInvalid + ": " + strings.SplitN(cwErr.Error(), "\n", 2)[0], From: "held", Attempt: p.nextAttempt(item.ItemID)}
						identifyDecision(&decision)
						goto decisionReady
					}
					if cw != nil {
						// The blocked item's own workflow_selections row stays untouched:
						// the conflict's workflow rides the decision, not the selection.
						w, resumeNode, reused, conflictWorkflow = cw, 0, nil, true
					}
				}
				if decision.RunRequest != nil && decision.Returned != nil && decision.Returned.WorkerSession != nil && w != nil && !retainedGraph {
					decision.RunRequest.SessionTurn = false
					decision.RunRequest.ResumePrompt = ""
					decision.SelectSeat = true
					if decision.WorkerSessionReason == "resumed-worker" {
						decision.WorkerSessionReason = "workflow-restarted"
					}
				}
				if decision.BlockConflict == nil && decision.SplitCall == nil && decision.RewriteCall == nil && !decision.FilingRead && decision.RepeatedUnfixed == nil {
					decision.SelectedWorkflow, decision.WorkflowSource = selected, source
				}
				if len(reused) > 0 && (decision.Action == ActionRetry || (decision.ConflictID != "" && decision.Action == ActionDispatch)) {
					decision.ReusedNodes, decision.ReusedAttempt = reused, reusedFrom
				} else if len(reused) > 0 {
					resumeNode = 0
				}
				if w != nil && decision.RunRequest != nil && (decision.BlockConflict == nil || conflictWorkflow) && decision.SplitCall == nil && decision.RewriteCall == nil && !decision.FilingRead && decision.RepeatedUnfixed == nil {
					decision.Workflow = w
					decision.NodeIndex = resumeNode
					if useSplitDonor {
						decision.SplitDonor = donor
						decision.NodeBaseSHA = donor.SHA
					}
					if c := decision.RetryCandidate; c != nil && c.Available {
						if w.Stages[resumeNode].ID == evaluatorSlot(w) {
							if c.HeadSHA != "" {
								decision.NodeBaseSHA = c.HeadSHA
							}
						} else {
							decision.NodeBaseSHA = c.BaseSHA
							if c.WorkerSession != nil && c.WorkerSession.NodeBaseSHA != "" {
								decision.NodeBaseSHA = c.WorkerSession.NodeBaseSHA
							}
						}
					}
					if decision.RunRequest.SessionTurn && decision.Returned != nil && decision.Returned.WorkerSession != nil && decision.Returned.WorkerSession.Workflow != nil {
						decision.NodeBaseSHA = decision.Returned.WorkerSession.NodeBaseSHA
					}
					if conflictWorkflow && decision.BlockConflict != nil && decision.BlockConflict.ObjectorHeadSHA != "" {
						if decision.DesignContinuationHead != "" {
							decision.NodeBaseSHA = decision.DesignContinuationHead
						} else {
							decision.NodeBaseSHA = decision.BlockConflict.ObjectorHeadSHA
						}
					} else if decision.ConflictID != "" && decision.BlockConflict == nil {
						if conflict, ok := p.conflicts[item.ItemID]; ok && conflict.Status == "answered" && conflict.ObjectorHeadSHA != "" {
							resumeHead := conflict.DesignBranchHeadSHA
							if resumeHead == "" {
								resumeHead = conflict.ObjectorHeadSHA
							}
							decision.NodeBaseSHA = resumeHead
						}
					}
					if verifyBuildReturn(decision.Returned) || verifyNoVerdictReturn(decision.Returned) || pieceScopeReturn(decision.Returned) || readOnlyBoundaryReturn(decision.Returned) ||
						(gateBuildReturn(decision.Returned) && !decision.RunRequest.SessionTurn) {
						// Per-node checks measure the repair commit atop the candidate; the
						// whole item still diffs against its own base.
						decision.NodeBaseSHA = decision.Returned.WorkerSession.HeadSHA
					}
					oldRunID := decision.RunRequest.RunID
					request := *decision.RunRequest
					request.RunID += "-n" + strconv.Itoa(resumeNode+1)
					p.renameClaimedAgentSlot(oldRunID, request.RunID)
					if request.SessionTurn && decision.Returned != nil && decision.Returned.Cause == RefusalPlanOutput && p.documentRoot != "" {
						if strings.Contains(decision.Returned.Detail, flawCallFile) {
							outPath := filepath.Join(nodeOutputsDir(p.documentRoot, request.RunID), flawCallFile)
							request.ResumePrompt += "\nWrite a valid `" + flawCallFile + "` file naming flaws from `config/tillr/request-flaws.json` at: " + outPath + " (or omit it if no flaw applies; any other outputs from your previous turn are already preserved). End with RESULT: done.\n"
						} else {
							outPath := filepath.Join(nodeOutputsDir(p.documentRoot, request.RunID), deliveryOutput)
							request.ResumePrompt += "\nWrite the corrected `" + deliveryOutput + "` file at: " + outPath + " (any other outputs from your previous turn, such as `" + quickWayFile + "` or `proposal`, and any commit on this lane are already preserved). End with RESULT: done.\n"
						}
					}
					decision.RunRequest = &request
					if routed.Command != nil {
						decision.RunRequest = commandRequest(*routed.Command, item.ItemID, decision.LaneID, request.RunID)
					} else if w.Stages[resumeNode].TimeoutMS > 0 {
						decision.RunRequest.TimeoutMS = w.Stages[resumeNode].TimeoutMS
					}
				} else if decision.RunRequest != nil && decision.BlockConflict == nil && gateBuildReturn(decision.Returned) && !decision.RunRequest.SessionTurn {
					// Record the refused candidate commit in drain.started even for non-workflow items.
					decision.NodeBaseSHA = decision.Returned.WorkerSession.HeadSHA
				}
			}
			identifyDecision(&decision)
		}
	decisionReady:
		if reason := p.cycleWinnerReason[item.ItemID]; reason != "" {
			decision.CycleResolution = reason
		}
		if decision.Attempt > 0 && decision.PostLandingAttempt == 0 {
			decision.PostLandingAttempt = p.postLandingAttemptFor(item.ItemID, decision.Attempt)
		}
		if decision.RunRequest != nil {
			request := *decision.RunRequest
			stampDecisionRequest(decision, &request)
			decision.RunRequest = &request
		}
		if decision.Action == ActionHold && decision.Reason == ReasonBackendWindow && policy != nil && p.infrastructureClosed == nil {
			if err := p.withReader(func(r *store.Reader) error {
				var err error
				p.infrastructureClosed, err = readInfrastructureClosedFrom(r, p.designHistory)
				return err
			}); err != nil {
				return nil, nil, err
			}
		}
		if err := p.withReader(func(r *store.Reader) error {
			if err := describeBackendHoldWithClosed(r, &decision, policy, at, p.shut, p.infrastructureClosed); err != nil {
				return err
			}
			if (decision.Action == ActionDispatch || decision.Action == ActionRetry) && work != nil && work.Candidate != nil && work.Candidate.HeadSHA != "" {
				if cause, refErr := checkHoldRepeatDigest(r, item.ItemID, work.Candidate.HeadSHA); refErr != nil {
					decision.Action = ActionHold
					decision.RunRequest = nil
					if cause == conflictOwnerHoldCause {
						// The same conflict at the same digest is already held for the owner:
						// keep that hold as it is rather than fault the item.
						decision.Reason = ReasonConflictOwner
					} else {
						decision.Reason = ReasonSettleFailed + ": " + refErr.Error()
					}
				}
			}
			return nil
		}); err != nil {
			return nil, nil, err
		}
		if def.Completes != "landing" && decision.RunRequest != nil && decision.RunRequest.WorkingDir == WorktreeDir {
			request := *decision.RunRequest
			request.WorkingDir = PlainDir
			decision.RunRequest = &request
		}
		if decision.Inputs == nil && decision.RunRequest != nil && (decision.Action == ActionDispatch || decision.Action == ActionRetry) {
			decision.DispatchBuild = buildHash
		}
		if p.captureStart != nil {
			if err := p.captureStart(item, decision); err != nil {
				return nil, nil, err
			}
			continue
		}
		env, err := decisionEnvelope(decision, at)
		if err != nil {
			return nil, nil, err
		}
		decisions = append(decisions, env)
		if decision.Action == ActionDispatch || decision.Action == ActionRetry {
			claimed[decision.LaneID] = decision.ItemID
		} else if reserved := p.pausedReserved[item.ItemID]; reserved != "" && (decision.Action == ActionSettle || decision.Action == ActionJudge) {
			claimed[reserved] = item.ItemID
		}
	}
	return decisions, claimed, nil
}

// planner is one tick's decision state: the tick, the policy, the store's item states and
// the lanes it holds, the clock, and the lanes and capacity already spent by earlier
// items in this tick.
func plannerDocumentKey(root, doc string) string {
	if root != "" && !filepath.IsAbs(doc) {
		doc = filepath.Join(root, doc)
	}
	return filepath.Clean(doc)
}

type planner struct {
	// diagBaseTip and diagBuildHash are the trunk tip and build the lane's diagnosis
	// inputs hash is computed from (set by planItems).
	diagBaseTip, diagBuildHash string
	// dispatchStop is the stop in force when two unrelated items are held by one failure
	// (internal/unrelatedstop); nil when dispatch is open.
	dispatchStop *unrelatedstop.Stop
	// items is every item row of this tick, for reading one design's companion tasks.
	items         []itemRow
	classifyCheck func(checkresult.Observation) checkresult.Result
	// Shadow evaluation shares routing without consuming lanes, desks or forks.
	captureStart     func(itemRow, Decision) error
	workerLanes      map[string]string
	retryLaneWait    map[string]bool // only populated for why, in the final planning round
	maskedWorkers    map[string]Decision
	definition       *definition.Definition
	charterSyncError string
	releaseCutoff    *heavy.ReleaseCutoff
	// An open review batch holds new build dispatches for its document; workers
	// already running settle normally, without being interrupted by intake.
	commentHolds   map[string]string
	needsHelpReady map[string]bool
	documentRoot   string
	attempts       map[string]int
	landedAttempts map[string]int
	// nodeCounts is each item's highest attempt backed by a node run, which an operator retry reuses.
	nodeCounts map[string]int
	// requests holds the ids of filed requests, which have no item block.
	requests map[string]bool
	shut     map[string]bool
	// quotaShut leaves out backends closed by an infrastructure ending: a retry
	// the owner authorized is the one dispatch that may go to one.
	quotaShut            map[string]bool
	infrastructureClosed map[string]backendOutcome
	conflicts            map[string]item.Conflict
	splitCalls           map[string]item.SplitCall
	noSplitCalls         map[string]item.SplitCall
	amendedSplitCalls    map[string]amendedSplitCall
	rewriteCalls         map[string]item.RewriteCall
	answeredRewriteRuns  map[string]bool
	filingReads          map[string]item.FilingRead
	filedRequests        map[string]bool
	workflowHasPlan      map[string]bool
	pendingLeftUndone    map[string][]item.LeftUndoneEntry
	repeatedUnfixed      map[string]verifyRepeatedUnfixed
	splitStatements      map[string]item.SplitStatement
	splitParts           map[string]item.SplitPartMembership
	inputs               map[string]*RunInputs
	inputDecisions       map[string]Decision
	inputDecisionsLoaded map[string]bool
	inputDecisionReader  *store.Reader
	readTx               func(func(*store.Reader) error) error
	works                map[string]*pendingWork
	designHistory        map[string]*pendingWork
	tick                 Pass
	policy               *Policy
	held                 map[string]bool
	deskOwners           map[string]string
	itemStates           map[string]string
	itemFindings         map[string]bool
	history              runHistory
	priors               map[string][]priorRun
	// retries is each item's latest operator authorization, keyed by item; classes is
	// every prior run's attempt class, keyed by run id; latest is each item's latest
	// terminal run id. Together they let decide answer "is this authorization's run one
	// the harness refused?" from the record rather than from the claim alone.
	retries           map[string]retryRow
	classes           map[string]AttemptClass
	latest            map[string]string
	latestFinished    map[string]string
	obstacleHolds     map[string]obstacles.Hold
	releasedObstacles map[string]string
	// conditionWaits is every active outside condition wait, by item. An item with an entry
	// is held before it is offered a lane or a backend (conditionhold.Held).
	conditionWaits map[string][]item.ConditionWait
	// questions answers what each item's design document still asks. It is the planner's
	// only read outside the store, and it is nil-safe: a nil source answers "unknown".
	questions             QuestionSource
	at                    time.Time
	dispatched            int
	assigned              map[string]bool
	runningAgentLimit     int
	exclusiveByID         map[string]bool
	activeExclusiveList   []exclusiveBlocker
	exclusiveBusyList     []exclusiveBlocker
	exclusiveBarrier      string
	activeOrdinaryAgents  map[string]string
	activeExpressAgents   map[string]string
	mechanicMaxConcurrent int
	activeMechanicAgents  map[string]string
	plannedNewWorktrees   int
	pausedBlocked         map[string]bool
	pausedReserved        map[string]string
	// laneShort records that some item asked this plan for a free lane and got none.
	laneShort bool
	// forks includes live leases and unfinished examinations, then adds this plan's
	// own dispatches. Disjoint item fences can still deliver one patch branch.
	forks               []plannedFork
	ignoredCycleHolders map[string]map[string]bool
	cycleWinnerReason   map[string]string
	// livePaths maps each repository file to the item holding it (committed candidate
	// diff, conflict repair or a dispatch this plan made); ownPaths is each item's own set.
	livePaths pathclaims.Live
	// committedBase marks the items whose Source 1 claim is a committed diff, which
	// replaces their declared write_paths claim.
	committedBase map[string]bool
	ownPaths      map[string][]string
	// root is the repository the claims were read from.
	root     string
	unproved map[string]string
	// liveFailed holds the items whose live-run failure is still being repaired: an
	// in-flight dependent waits before landing on them (ReasonUpstreamLiveFailed).
	liveFailed map[string]bool
	// Independent blocked waits take precedence over conflict routing and new launches.
	waits        map[string]item.WaitingOn
	iceboxDocs   map[string]iceboxEntry
	iceboxSchema versionSchema
	activeFixers []activeFixerClaim
}

type activeFixerClaim struct {
	itemID   string
	packages []string
	allowed  []string
}

func (p *planner) designDocumentHolds(items []itemRow, root string, def definition.Definition) map[string]Decision {
	out := map[string]Decision{}
	for _, it := range items {
		lc := lifecycleFor(def, it.Kind)
		if !isDesignItemRow(it) || lc.IsFinished(it.State) {
			continue
		}
		if len(p.iceboxDocs) > 0 && holdEnabled(def, ReasonIcebox) {
			var iceboxReason string
			_ = p.withReader(func(r *store.Reader) error {
				var err error
				iceboxReason, err = checkIceboxHold(r, it, root, lc.Ready, true, p.iceboxDocs, p.iceboxSchema)
				return err
			})
			if iceboxReason != "" {
				out[it.ItemID] = Decision{ItemID: it.ItemID, Action: ActionHold, Reason: iceboxReason, From: "held"}
				continue
			}
		}
		if it.State == lc.Ready {
			qs := p.questionState(it)
			if isQuestionHoldReason(qs.reason) || qs.reason == ReasonQuestionsUnknown || qs.reason == ReasonWaitsOnPieces {
				out[it.ItemID] = Decision{ItemID: it.ItemID, Action: ActionHold, Reason: qs.reason, QuestionID: qs.questionID, QuestionRefs: qs.questionRefs, DeferredBy: qs.deferredBy, From: "held"}
			}
		}
	}
	return out
}

// firstBackend is the policy's first backend for the item.
func (p *planner) firstBackend(row itemRow) string {
	return p.policy.FirstBackend(row.ItemID, row.Seat)
}

// plannedFork is one dispatched item and the fork whose patch branch it delivers, when it
// delivers one.
type plannedFork struct {
	itemID string
	fork   string
	live   bool
}

// A planned hold can describe the next action rather than the current worker.
// Preserve these decisions for Why even when an independent wait masks them.
func mayMaskPendingWorker(d Decision) bool {
	if d.Reason == ReasonRunLive {
		return true
	}
	return (d.Reason == ReasonNoLane || d.Reason == ReasonAgentLimit) && d.From == "running" && d.WorkflowRestart && evaluatorNode(d)
}

func (p *planner) namedWaitDecision(id string, wait item.WaitingOn) Decision {
	return namedWaitHold(p.rules(), p.obstacleHolds[id], id, wait, p.nextAttempt(id))
}

func namedWaitHold(def definition.Definition, hold obstacles.Hold, id string, wait item.WaitingOn, attempt int) Decision {
	d := Decision{ItemID: id, Action: ActionHold, Reason: ReasonBlocked, From: "held", Attempt: attempt}
	if hold.Mover == wait.Waiter && hold.Reason == wait.Reason && holdEnabled(def, hold.ReasonCode()) {
		d.Reason = hold.ReasonCode()
	} else if dep, ok := strings.CutPrefix(wait.Waiter, "item:"); ok && def.Completes == "landing" {
		// Keep the specialized repair holds and their existing release/reporting rules.
		if IsTrunkFixer(dep) {
			d.Reason, d.DeferredBy = ReasonTrunkBroken, dep
		} else if IsDefectItem(dep) {
			d.Reason, d.DeferredBy = ReasonToolingDefect, dep
		} else if testFixHeldWait(wait) || surfacedBlockerHeldWait(wait) {
			d.Reason, d.DeferredBy = ReasonBlocked, dep
		}
	}
	identifyDecision(&d)
	return d
}

func amendedSplitDonor(call item.SplitCall, workBase string, w *Workflow) (*item.SplitDonor, int, bool) {
	baseSHA := call.BaseSHA
	if baseSHA == "" {
		baseSHA = workBase
	}
	if w == nil || call.DonorSHA == "" || baseSHA == "" {
		return nil, 0, false
	}
	slot := evaluatorSlot(w)
	if slot == "" {
		return nil, 0, false
	}
	for idx, stage := range w.Stages {
		if stage.ID == slot {
			return &item.SplitDonor{
				RunID:   call.RunID,
				Ref:     call.DonorRef,
				SHA:     call.DonorSHA,
				BaseSHA: baseSHA,
			}, idx, true
		}
	}
	return nil, 0, false
}

func (p *planner) splitWholeDonor(itemID string) (*item.SplitDonor, bool) {
	mem, isPart := p.splitParts[itemID]
	if !isPart || mem.Part.Takes != item.SplitTakesWhole {
		return nil, false
	}
	st, ok := p.splitStatements[mem.ParentID]
	if !ok || st.Donor == nil || st.Donor.SHA == "" || st.Donor.BaseSHA == "" {
		return nil, false
	}
	return st.Donor, true
}

// decide answers one item's decision. The rules are applied in the order the brief
// fixes, first match wins: the item's own properties, then the tick's configuration,
// then the per-item resource answers. A caller asking "why won't this dispatch" gets the
// answer that would still hold if every resource were free.
//
// Under OQ-GP7, work that a red check does not read may start and run while a fixer is
// open; only landing waits (via path intersection at gate-acquittal time).
func (p *planner) heldBehindReleaseCutoff(item itemRow) string {
	if p.releaseCutoff == nil || p.releaseCutoff.Rank == "" {
		return ""
	}
	if strings.HasPrefix(item.ItemID, "fixer-") ||
		strings.HasPrefix(item.ItemID, DefectItemPrefix) ||
		IsGeneratedRepair(item.ItemID) ||
		IsReleaseStabilizationItem(item.ItemID) {
		return ""
	}
	if item.Express && (item.Rank == "" || item.Rank <= p.releaseCutoff.Rank) {
		return ""
	}
	if item.Rank != "" && item.Rank <= p.releaseCutoff.Rank {
		return ""
	}
	return ReasonHeldBehindReleaseCutoff + " " + p.releaseCutoff.Target
}

func (p *planner) notDue(item itemRow) bool {
	return item.DueAt != nil && *item.DueAt > p.at.UnixMilli()
}

func (p *planner) decide(item itemRow, edges []itemEdge) Decision {
	lc := lifecycleFor(p.rules(), item.Kind)
	decision := Decision{ItemID: item.ItemID, Kind: item.Kind, IntakeSource: item.IntakeSource, Seat: item.Seat}
	if item.State == lc.Ready && p.notDue(item) {
		due := *item.DueAt
		decision.Action = ActionHold
		decision.Reason = ReasonNotDue
		decision.DueAt = &due
		decision.From = "held"
		decision.Attempt = p.nextAttempt(item.ItemID)
		return decision
	}
	conflict, hasConflict := p.conflicts[item.ItemID]
	// An explicit owner disposition (apply/state) can release a blocked item.
	// Historical conflicts do not undo that act or hold terminal items.
	if !p.lands() || (item.State != lc.Blocked && conflict.Status != "answered" && conflict.Status != "question") || (conflict.Status == "question" && item.State != lc.Ready && item.State != lc.Blocked) {
		hasConflict = false
	}
	if hasConflict && conflict.Status != "closed" && conflict.Status != "answered" {
		// A raised conflict the design seat would answer waits behind an unlanded
		// blocked_by dependency: dispatching conflict-answer then only spins.
		if conflict.Status == "raised" && conflict.WaitingOn != "owner" && conflict.WaitingOn != "whale" && p.dependencyBlocked(edges) {
			decision.Action, decision.Reason, decision.From = ActionHold, ReasonBlocked, "held"
			decision.Attempt = p.nextAttempt(item.ItemID)
			return decision
		}
		return p.conflictDecision(item, conflict)
	}
	if sc, ok := p.splitCalls[item.ItemID]; ok && p.lands() && item.State == lc.Ready && !p.dependencyBlocked(edges) {
		return p.splitCallDecision(item, sc)
	}
	if rc, ok := p.rewriteCalls[item.ItemID]; ok && p.lands() && item.State == lc.Ready && !p.dependencyBlocked(edges) {
		return p.rewriteCallDecision(item, rc, nil)
	}
	if ru, ok := p.repeatedUnfixed[item.ItemID]; ok && p.lands() && item.State == lc.Ready && !p.dependencyBlocked(edges) {
		return p.repeatedUnfixedDecision(item, ru)
	}
	if p.needsFilingRead(item, lc.Ready, p.dependencyBlocked(edges)) {
		return p.filingReadDecision(item)
	}
	// Resolve the last run's disposition and any operator retry before testing resources.
	attempt := p.attempt(item)
	retry := p.retryFor(item.ItemID)
	// No item is re-admitted because an input changed: the owner ruled on 2026-11-17 that
	// nothing re-runs because a hash of the block, the workflow, the fence, the backend
	// policy or the tillr build changed without knowing what the change means (audit
	// finding F-01). An item moves on an event that names it: the operator's retry, a
	// design answer for it, or the recovery of a killed run.
	waitReleased := p.waitReleased(item.ItemID)
	if waitReleased {
		// The named blocker landed. Start fresh, not from the run that was held.
		attempt.infrastructureFailure = false
		if p.policy != nil {
			attempt.backend = p.firstBackend(item)
		}
		retry = nil
	} else if acquittedRefusal(p.history.refusals[p.latest[item.ItemID]]) {
		// A released acquittal starts fresh, including one whose dispatch had
		// consumed an owner retry.
		retry = nil
		attempt.infrastructureFailure = false
		if p.policy != nil {
			attempt.backend = p.firstBackend(item)
		}
	}
	// An answered conflict from an obstacle call reopens the obstacle call's session
	// when the session is still on its lane, delivering the design answer as the call result.
	var answeredObstacle *ReturnedEnding
	if hasConflict && conflict.Status == "answered" && conflict.RunID != "" {
		if call := p.history.obstacleCalls[conflict.RunID]; call != nil {
			answeredObstacle = &ReturnedEnding{RunID: conflict.RunID, Cause: RefusalNoOp, Detail: conflict.Text, WorkerSession: call}
		}
	}
	// A gate refusal, a run with no commit, a fence escape and a refused landing go back to
	// the item's worker with their evidence, every time and uncounted (returned.go). An
	// operator's retry and the recovery of an interrupted run are their own moves.
	returned := p.returnedEnding(item.ItemID)
	if returned == nil && answeredObstacle != nil {
		returned = answeredObstacle
	}
	interrupted, restaged := false, false
	if priors := p.priors[item.ItemID]; !waitReleased && len(priors) > 0 {
		interrupted = priors[len(priors)-1].Class == AttemptInterrupted
		restaged = priors[len(priors)-1].Restaged
	}
	if interrupted {
		// Repeat the interrupted execution, not an authorized retry or a
		// re-admission. Preserve its backend.
		attempt = attemptForInterruption(p.priors[item.ItemID])
		retry = nil
	}
	// A run pi ended for a repeating call routes as its settlement recorded: a fresh
	// session or a hold for the operator (repeating_call.go). An operator's
	// retry outranks it.
	var repeated *RepeatedCall
	if priors := p.priors[item.ItemID]; !waitReleased && retry == nil && !interrupted && len(priors) > 0 && priors[len(priors)-1].Class == AttemptRepeating {
		repeated = priors[len(priors)-1].Repeated
	}
	if repeated != nil && repeated.Route != repeatRouteHold {
		attempt.backend = repeated.Backend
	}
	// An operator's retry of a refused verify still repairs the candidate the verifier
	// read, so that one ending outlives the retry that otherwise clears it.
	var retriedVerify *ReturnedEnding
	if retry != nil && !interrupted && repeated == nil && verifyBuildReturn(returned) {
		retriedVerify = returned
	}
	if retry != nil || interrupted || repeated != nil {
		returned = nil
	}
	if returned != nil && p.policy != nil {
		// A returned ending is about the candidate, not the machinery: the next run starts
		// on the item's own backend.
		attempt.backend = p.firstBackend(item)
		attempt.infrastructureFailure = false
	}
	if hasConflict && conflict.Status == "answered" && p.policy != nil {
		attempt.backend = p.firstBackend(item)
		if conflict.ObjectorHeadSHA != "" && conflict.ObjectorSessionID != "" && conflict.ObjectorBackend != "" && policyHasBackend(p.policy, conflict.ObjectorBackend) {
			attempt.backend = conflict.ObjectorBackend
		}
		attempt.infrastructureFailure = false
		decision.ConflictID = conflict.ConflictID
	}
	windowShut := false
	backendWaitStart := ""
	if p.policy != nil && item.Command == nil {
		if retry != nil {
			attempt.backend = p.firstBackend(item)
		}
		if attempt.backend != "" {
			if target, move, ok := resolveStepBackend(p.policy, item.ItemID, item.Seat, attempt.backend, p.shut); ok && move != nil {
				attempt.backend = target
				decision.BackendMove = move
			}
			backendWaitStart = attempt.backend
			shut := p.shut
			if retry != nil && retry.refusal == "" && !p.quotaShut[attempt.backend] {
				shut = p.quotaShut
			}
			if attempt.infrastructureFailure || repeated != nil || interrupted {
				windowShut = shut[attempt.backend]
			} else {
				windowShut = !p.policy.SeatMayStart(item.ItemID, item.Seat, attempt.backend, shut)
			}
		}
	}
	// One planner-level exclusion survives: two items that deliver one fork's patch branch
	// cannot run at once, however disjoint their own fences are, because the second would
	// move a branch the first is still building.
	heldBy, forkHeld := p.forkHeldByItem(item.Delivery.ActiveFork(), item.ItemID, false)
	// The design document is read before the tick's resources, and before the item's attempt
	// history: an item whose design still asks something is not dispatchable whatever else
	// is true, and answering `no-lane` would send an operator looking for a lane to solve a
	// problem a ruling solves. Skip the read for items already decided by an earlier hold
	// (especially finished items, whose design documents never affect readiness).
	var questions questionState
	if !p.isBlocked(item, edges) && !(p.lands() && p.unproved[item.ItemID] != "") && item.State == lc.Ready &&
		!(hasPrerequisite(p.rules(), definition.PrerequisiteDesignQuestions) && !itemIsComment(item.ItemID) && p.commentHolds[plannerDocumentKey(p.documentRoot, item.DesignDoc)] != "") {
		questions = p.questionState(item)
	}
	switch {
	case p.isBlocked(item, edges):
		decision.Action, decision.Reason = ActionHold, ReasonBlocked
	case p.lands() && p.unproved[item.ItemID] != "":
		decision.Action, decision.Reason = ActionHold, p.unproved[item.ItemID]
	case item.State != lc.Ready:
		decision.Action, decision.Reason = ActionHold, ReasonNotReady
	case p.heldBehindReleaseCutoff(item) != "":
		decision.Action, decision.Reason = ActionHold, p.heldBehindReleaseCutoff(item)
	case hasPrerequisite(p.rules(), definition.PrerequisiteDesignQuestions) && !itemIsComment(item.ItemID) && p.commentHolds[plannerDocumentKey(p.documentRoot, item.DesignDoc)] != "":
		decision.Action, decision.Reason = ActionHold, ReasonDesignUnderComment
		decision.DeferredBy = p.commentHolds[plannerDocumentKey(p.documentRoot, item.DesignDoc)]
	case questions.reason != "":
		decision.Action, decision.Reason = ActionHold, questions.reason
		decision.QuestionID = questions.questionID
		decision.QuestionRefs = questions.questionRefs
		if questions.deferredBy != "" {
			decision.DeferredBy = questions.deferredBy
		}
	case len(p.conditionWaits[item.ItemID]) > 0:
		// An outside condition holds the item before any lane or backend is offered; one
		// condition answer releases every waiter (docs/design/tillr-outside-condition-holds.md).
		decision.Action, decision.Reason = ActionHold, ReasonConditionWait
		decision.ConditionKeys = conditionKeys(p.conditionWaits[item.ItemID])
	case retry != nil && retry.refusal != "":
		// The operator claimed this run was the harness's failure and the store says
		// otherwise: the claim is recorded, and the decision names why it does not hold.
		// Refusing here is what keeps a judged candidate from being retried by link.
		decision.Action, decision.Reason = ActionHold, retry.refusal
		decision.RetryID = retry.retryID
		decision.SupersedesRunID = retry.supersedesRunID
	case repeated != nil && repeated.Route == repeatRouteHold:
		// Every backend this chain could reach repeated one identical call: the
		// operator is the mover (holdrules "repeating-call").
		decision.Action, decision.Reason = ActionHold, ReasonRepeatingCall
		decision.SupersedesRunID = repeated.RunID
	case retry == nil && (!interrupted || p.retryHoldReason(item.ItemID) == ReasonJudgeUnreadable) && repeated == nil && (!attempt.infrastructureFailure || p.retryHoldReason(item.ItemID) == ReasonJudgeUnreadable) && returned == nil && p.mayBeARetry(item.ItemID) && decision.ConflictID == "" && !(item.Delivery.ForkRun != "" && item.Delivery.ForkRun == p.latest[item.ItemID]) && holdEnabled(p.rules(), p.retryHoldReason(item.ItemID)):
		decision.Action, decision.Reason = ActionHold, p.retryHoldReason(item.ItemID)
		decision.SupersedesRunID = p.latest[item.ItemID]
		if p.latestFinished[item.ItemID] != "" {
			decision.SupersedesRunID = p.latestFinished[item.ItemID]
		}
		decision.Cause = p.holdCause(item.ItemID, decision.Reason)
		decision.DiagnosisSession = p.tick.sessionID
		decision.DiagnosisInputsHash = diagnosisInputsHash(laneDiagnosisInputs(item, p.policy, p.diagBaseTip, p.diagBuildHash, p.inputs[item.ItemID]))
	case p.lands() && forkHeld:
		decision.Action, decision.Reason = ActionHold, ReasonForkHeld
		decision.DeferredBy = heldBy
	case p.charterSyncError != "":
		decision.Action, decision.Reason, decision.DeferredBy = ActionHold, ReasonCharterSyncFailed, p.charterSyncError
	case item.Command == nil && p.policy == nil:
		decision.Action, decision.Reason = ActionHold, ReasonNoPolicy
	case item.Command == nil && attempt.backend != "" && !policyHasBackend(p.policy, attempt.backend):
		decision.Action, decision.Reason, decision.DeferredBy = ActionHold, backendMissingReason(item.Seat, attempt.backend), attempt.backend
	case windowShut:
		decision.Action, decision.Reason = ActionHold, ReasonBackendWindow
		decision.DeferredBy = backendWaitStart
	case p.tick.MaxDispatches != nil && p.dispatched >= *p.tick.MaxDispatches:
		decision.Action, decision.Reason = ActionHold, ReasonNoLane
	default:
		if exclReason, exclDeferred := p.exclusiveStartHold(item.ItemID, item.Exclusive); exclReason != "" {
			decision.Action, decision.Reason = ActionHold, exclReason
			decision.DeferredBy = exclDeferred
			if retry != nil && p.retryLaneWait != nil {
				p.retryLaneWait[item.ItemID] = true
			}
			break
		}
		if IsTrunkFixer(item.ItemID) || IsDisabledRepair(item.ItemID) {
			if busyBy := p.fixerPackageBusy(item); busyBy != "" {
				decision.Action, decision.Reason = ActionHold, ReasonFixerPackageBusy
				decision.DeferredBy = busyBy
				if retry != nil && p.retryLaneWait != nil {
					p.retryLaneWait[item.ItemID] = true
				}
				break
			}
		}
		if slowID := p.overBudgetThrottle(item); slowID != "" {
			decision.Action, decision.Reason = ActionHold, ReasonOverBudgetThrottle
			decision.DeferredBy = slowID
			break
		}
		if p.dispatchStop != nil && !IsGeneratedItem(item.ItemID) && holdEnabled(p.rules(), ReasonUnrelatedFailureStop) {
			decision.Action, decision.Reason = ActionHold, ReasonUnrelatedFailureStop
			decision.DeferredBy = p.dispatchStop.DefectItem
			break
		}
		isCommand := item.Command != nil
		isMechanic := isMechanicDecision(decision, item)
		runKey := attemptRunID(item.ItemID, p.nextAttempt(item.ItemID))
		slotOpen := p.agentSlotOpen(item.Express, isMechanic, isCommand, runKey)
		limitFull := !slotOpen && (isMechanic || p.runningAgentLimit > 0)
		if slotOpen && !isCommand {
			if wtBound, wtMover := p.worktreeBoundReached(item.ItemID); wtBound {
				decision.Action, decision.Reason = ActionHold, ReasonWorktreeBound
				decision.DeferredBy = wtMover
				break
			}
		}
		var lane string
		var ok bool
		if slotOpen {
			lane, ok = p.freeLaneForItem(item.ItemID, item.Express)
		}
		ownJudgeLane := p.returnedJudgeLane(item.ItemID, returned)
		if ownJudgeLane != "" && (item.Express || !isExpressLane(ownJudgeLane)) {
			ownLaneFree := p.retainedLaneFreeFor(ownJudgeLane, item.ItemID) && !p.tick.OutLanes[ownJudgeLane]
			lane, ok = ownJudgeLane, slotOpen && ownLaneFree
			if !ok {
				if ownLaneFree && limitFull {
					decision.Action, decision.Reason = ActionHold, ReasonAgentLimit
					decision.DeferredBy = p.agentSlotDeferredBy(isMechanic)
				} else {
					decision.Action, decision.Reason = ActionHold, ReasonNoLane
				}
				decision.LaneID, decision.Returned = ownJudgeLane, returned
				if retry != nil && p.retryLaneWait != nil {
					p.retryLaneWait[item.ItemID] = true
				}
				break
			}
		}
		if ownJudgeLane == "" && returned != nil && returned.WorkerSession != nil && (item.Express || !isExpressLane(returned.WorkerSession.LaneID)) && slotOpen && p.retainedLaneFreeFor(returned.WorkerSession.LaneID, item.ItemID) {
			lane = returned.WorkerSession.LaneID
			ok = true
		}
		if doc := deskDocument(item, p.tick.Comments); doc != "" {
			lane = commentDesk(doc)
			if p.held[lane] || p.assigned[lane] {
				decision.Action, decision.Reason = ActionHold, ReasonDocumentDeskBusy
				decision.DeferredBy = p.deskOwners[lane]
				break
			}
			if countDocumentDesks(p.held, p.assigned) >= commentsMaxRunning(p.tick.Comments) {
				decision.Action, decision.Reason = ActionHold, ReasonDeskCapacity
				decision.DeferredBy = doc
				break
			}
			decision.DeskDocument = doc
			if p.captureStart == nil {
				p.deskOwners[lane] = item.ItemID
			}
			ok = true
		} else if !ok && (IsTrunkFixer(item.ItemID) || IsRemoteSyncItem(item.ItemID)) {
			// Retained candidates can occupy every offered lane. One serial
			// repair desk lets repairs proceed without discarding those
			// worktrees or admitting ordinary work.
			lane = "desk-trunk-fixer"
			ok = !p.held[lane] && !p.assigned[lane]
		}
		if !ok {
			if limitFull {
				decision.Action, decision.Reason = ActionHold, ReasonAgentLimit
				decision.DeferredBy = p.agentSlotDeferredBy(isMechanic)
			} else {
				decision.Action, decision.Reason = ActionHold, ReasonNoLane
			}
			if retry != nil && p.retryLaneWait != nil {
				p.retryLaneWait[item.ItemID] = true
			}
			break
		}
		p.assignLane(lane)
		if itemIsComment(item.ItemID) {
			p.borrowExpressSlot(lane)
		}
		if p.captureStart == nil && p.needsNewWorktree(item.ItemID) {
			p.plannedNewWorktrees++
		}
		p.claimAgentSlot(item.Express, isMechanic, isCommand, lane, runKey)
		p.recordPlannedStart(item.ItemID, item.Exclusive, runKey)
		if p.captureStart == nil && (IsTrunkFixer(item.ItemID) || IsDisabledRepair(item.ItemID)) {
			p.activeFixers = append(p.activeFixers, activeFixerClaim{
				itemID:   item.ItemID,
				packages: item.FixerPackages,
				allowed:  item.Allowed,
			})
		}
		if p.captureStart == nil {
			p.forks = append(p.forks, plannedFork{itemID: item.ItemID, fork: item.Delivery.ActiveFork()})
		}
		decision.LaneID = lane
		decision.Inputs = p.inputs[item.ItemID]
		if retry != nil {
			// A retry is a fresh attempt explicitly authorized by an operator.
			decision.Action = ActionRetry
			decision.Reason = ReasonRetry
			decision.RetryID = retry.retryID
			decision.SupersedesRunID = retry.supersedesRunID
			decision.RunRequest = p.requestForItem(item, lane, attempt.backend)
			decision.RetryCandidate = p.operatorRetryCandidate(item.ItemID, retry.supersedesRunID)
			if decision.RetryCandidate != nil && decision.RetryCandidate.CommitsLost {
				decision.Action = ActionHold
				decision.Reason = ReasonCandidateLost + ": " + candidateLostDetail(decision.RetryCandidate.HeadSHA, decision.RetryCandidate.BaseSHA)
				decision.From = "held"
				decision.To = ""
				decision.SelectSeat = false
				decision.RunRequest = nil
				decision.RetryCandidate = nil
				return decision
			}
			if retriedVerify != nil {
				// The build step runs with the findings, and the nodes before it are
				// carried rather than planned again.
				decision.Returned = retriedVerify
			}
			break
		}
		decision.Action = ActionDispatch
		decision.Reason = ReasonReady
		if questions.repairMissingTarget {
			decision.Reason = ReasonDependencyTargetMissing
			decision.QuestionRefs = questions.questionRefs
			decision.DeferredBy = questions.deferredBy
		}
		if attempt.infrastructureFailure && !attempt.quotaRoute {
			decision.InfrastructureFrom = attempt.failedRun
		}
		decision.RunRequest = p.requestForItem(item, lane, attempt.backend)
		if interrupted {
			decision.Reason = "earlier run orphaned by a loop stop"
		}
		if repeated != nil {
			answered := *repeated
			answered.NextBackend = decision.RunRequest.Backend
			decision.RepeatedCall = &answered
			decision.Reason = ReasonRepeatingCallFresh
		}
		if restaged {
			decision.Reason = ReasonRestagedStaleBase
		}
		if returned != nil {
			if ownJudgeLane != "" || (p.tick.ItemWorktrees && returned.Cause == ReasonEvalFailed && !returned.Restart) {
				decision.RetryCandidate = p.retryCandidate(item.ItemID, returned.RunID)
			}
			if returned.Cause == RefusalReportMissing && decision.RetryCandidate == nil {
				// A retry dispatched onto a bare checkout that wrote no report goes back to
				// the kept work the retry superseded, with no further operator command (D-JL38).
				if prior := p.inputDecision(returned.RunID); prior.SupersedesRunID != "" {
					decision.RetryCandidate = p.operatorRetryCandidate(item.ItemID, prior.SupersedesRunID)
				}
			}
			if decision.RetryCandidate != nil && decision.RetryCandidate.CommitsLost {
				decision.Action = ActionHold
				decision.Reason = ReasonCandidateLost + ": " + candidateLostDetail(decision.RetryCandidate.HeadSHA, decision.RetryCandidate.BaseSHA)
				decision.From = "held"
				decision.To = ""
				decision.SelectSeat = false
				decision.RunRequest = nil
				decision.RetryCandidate = nil
				return decision
			}
			decision.Returned = returned
			decision.Reason = ReasonReturned
			if decision.ConflictID != "" && conflict.ObjectorHeadSHA != "" {
				decision.WorkerSessionReason = objectorSessionReason(conflict, decision.RunRequest)
			} else {
				decision.WorkerSessionReason = workerSessionReason(returned.WorkerSession, decision.RunRequest)
			}
			if returned.WorkerSession != nil && lane != returned.WorkerSession.LaneID && !(decision.ConflictID != "" && conflict.ObjectorHeadSHA != "") {
				decision.WorkerSessionReason = "lane-unavailable"
			}
			if decision.WorkerSessionReason == ReasonSessionLost {
				// Recover lost worker session by starting a fresh session with the returned brief.
				decision.RunRequest.SessionTurn = false
				decision.RunRequest.ResumePrompt = ""
			} else if decision.WorkerSessionReason == "resumed-worker" {
				decision.RunRequest.SessionTurn = true
				decision.RunRequest.ResumePrompt = returnedBrief(*returned)
			}
		}
		if decision.ConflictID != "" {
			decision.Reason = ReasonConflictAnswered
			if returned != nil && answeredObstacle != nil && decision.WorkerSessionReason == "resumed-worker" {
				decision.RunRequest.SessionTurn = true
				decision.RunRequest.ResumePrompt = conflict.Text
			} else if conflict.ObjectorHeadSHA != "" {
				reason := objectorSessionReason(conflict, decision.RunRequest)
				decision.WorkerSessionReason = reason
				if reason == "resumed-worker" {
					decision.RunRequest.SessionTurn = true
					decision.RunRequest.ResumePrompt = conflict.Text
				} else {
					decision.RunRequest.SessionTurn = false
					decision.RunRequest.ResumePrompt = ""
				}
			}
		}
	}
	decision.Attempt = p.nextAttempt(item.ItemID)
	decision.PostLandingAttempt = p.nextPostLandingAttempt(item.ItemID)
	decision.From = "held"
	if item.State == StateLanded {
		decision.From = "landed"
	}
	if decision.Action == ActionDispatch || decision.Action == ActionRetry {
		decision.From, decision.To = "queued", "running"
		decision.SelectSeat = !decision.RunRequest.SessionTurn && !interrupted && repeated == nil && (!attempt.infrastructureFailure || retry != nil || decision.ConflictID != "")
	}
	if decision.DeskDocument != "" && decision.RunRequest != nil {
		chosen := pickDesigner(item.Designer, item.Designers, decision.RunRequest)
		previousAdapter := ""
		if chosen != nil && p.policy != nil {
			resolved, err := resolveAdapterPath(p.policy.Root, p.policy.Backends[chosen.Backend].Adapter)
			if err != nil {
				decision.Action = ActionHold
				decision.Reason = ReasonSettleFailed + ": " + err.Error()
				decision.To = ""
				decision.SelectSeat = false
				decision.RunRequest = nil
				return decision
			}
			previousAdapter = resolved
		}
		decision.Designer = chosen
		var holdReason string
		decision.DesignerSessionID, decision.DesignerReason, holdReason = chooseDesignerChecked(chosen, decision.RunRequest, p.at, previousAdapter)
		if holdReason != "" {
			decision.Action = ActionHold
			decision.Reason = holdReason
			decision.From = "held"
			decision.To = ""
			decision.SelectSeat = false
			decision.RunRequest = nil
		}
	}
	if decision.RunRequest != nil {
		stampDecisionRequest(decision, decision.RunRequest)
	}
	identifyDecision(&decision)
	return decision
}

func (d Decision) workflowRef() string {
	if d.SelectedWorkflow != "" {
		return d.SelectedWorkflow
	}
	if d.Workflow != nil && d.Workflow.Name != "" {
		return fmt.Sprintf("%s@v%d", d.Workflow.Name, d.Workflow.Version)
	}
	if d.ItemID != "" {
		return singleWorkerWorkflow
	}
	return ""
}

func stampDecisionRequest(d Decision, req *run.Request) {
	if req == nil {
		return
	}
	if d.Attempt > 0 {
		req.Attempt = d.Attempt
	}
	if d.PostLandingAttempt > 0 {
		req.PostLandingAttempt = d.PostLandingAttempt
	}
	if wf := d.workflowRef(); wf != "" {
		req.Workflow = wf
	}
	if d.Workflow != nil && d.NodeIndex >= 0 && d.NodeIndex < len(d.Workflow.Stages) {
		stage := d.Workflow.Stages[d.NodeIndex]
		if stage.Kind == "command" || stage.Kind == "join" {
			req.Seat = ""
		} else if d.Seat != "" {
			req.Seat = d.Seat
		} else {
			req.Seat = stage.Seat
		}
		if workflow.HasConcurrentWriter(d.Workflow, stage.ID) {
			req.WorkingDir = "nodes/" + nodeKey(stage.ID) + "/worktree"
		} else if strings.HasPrefix(req.WorkingDir, "nodes/") {
			req.WorkingDir = WorktreeDir
		}
		req.NodeID = stage.ID
		req.Node = stage.ID
		return
	}
	if d.Seat != "" {
		req.Seat = d.Seat
	}
	if d.Workflow == nil && req.Node == "" {
		req.Node = "worker"
	}
}

// identifyDecision names the decision's current position, including loop-only holds
// that replace a dispatch after staging refused the item's record.
func identifyDecision(decision *Decision) {
	// A resource deferral does not move an otherwise queued item into held.
	// Pending runs and candidates retain their independently derived positions.
	if decision.Action == ActionHold && decision.From == "held" && (decision.Reason == ReasonNoLane || decision.Reason == ReasonAgentLimit || decision.Reason == ReasonExclusiveBusy || decision.Reason == ReasonExclusiveActive || decision.Reason == ReasonExclusiveWaiting || decision.Reason == ReasonWorktreeBound || decision.Reason == ReasonForkHeld || decision.Reason == ReasonPathHeld || decision.Reason == ReasonFixerPackageBusy || decision.Reason == ReasonDeskCapacity || decision.Reason == ReasonDocumentDeskBusy) {
		decision.From = "queued"
	}
	decision.Position, decision.Transition = decision.From, decision.Action
	if decision.Action == ActionHold {
		decision.Transition = "none"
	}
	decision.TransitionID = "transition-" + decision.ItemID + "-a" + strconv.Itoa(decision.Attempt)
	if decision.Workflow != nil {
		decision.TransitionID += "-n" + strconv.Itoa(decision.NodeIndex+1)
	}
	if req := decision.RunRequest; req != nil {
		// A detached quota retry stages fresh and clears WorkflowRestart. Its run
		// still has its own turn at this attempt/node, including when it settles.
		// A settle names the run it settles: two runs of one node at one attempt reach
		// the same position, and their rows differ in columns.
		if decision.WorkflowRestart || (decision.Workflow != nil && runIDMarker.MatchString(req.RunID)) ||
			(decision.Workflow != nil && decision.Action == ActionSettle && decision.From == "running" && req.RunID != "") {
			decision.TransitionID += "-" + req.RunID
		}
	}
	decision.TransitionID += "-" + decision.From
	if decision.To != "" {
		decision.TransitionID += "-" + decision.To
	}
	decision.DecisionID = "decision-" + strings.TrimPrefix(decision.TransitionID, "transition-")
	// One candidate can be examined on several lanes without starting another
	// attempt. The decision identity must distinguish those resource claims.
	if decision.From == "candidate" && decision.Action != ActionHold {
		decision.DecisionID += "-lane-" + decision.LaneID
	}
	// A paused run resumed on another backend via drain.backend-moved + run.resume
	// settles under the same run_id with a different backend column. Distinguish
	// settlements by backend so the post-resume settle does not collide with the
	// pre-resume settle row.
	if decision.Action == ActionSettle && decision.From == "running" && decision.RunRequest != nil && decision.RunRequest.Backend != "" {
		decision.DecisionID += "-backend-" + decision.RunRequest.Backend
	}
	if decision.Action == ActionHold {
		// A hold is not a transition. Its reason and the names explaining that reason
		// distinguish it from other holds at this position. Hash the JSON array so
		// punctuation in a name cannot make two different payloads share an id.
		fields := []string{decision.Reason, decision.DeferredBy, decision.Seat,
			decision.QuestionID, decision.RetryID, decision.SupersedesRunID}
		if decision.BackendHoldCause != "" {
			fields = append(fields, decision.BackendHoldCause, decision.BackendHoldMover)
		}
		payload, _ := json.Marshal(fields)
		decision.DecisionID += "-" + fmt.Sprintf("%x", sha256.Sum256(payload))
	}
}

// questionState is what the planner learned about one item's design document: the hold the
// document answers with, if any, and the question that hold names.
type questionState struct {
	reason              string
	questionID          string
	questionRefs        []string
	deferredBy          string
	repairMissingTarget bool
}

func isQuestionHoldReason(reason string) bool {
	switch reason {
	case ReasonQuestionOpen,
		ReasonQuestionBlocked,
		ReasonQuestionBlockedExternal,
		ReasonDependencyCycle,
		ReasonDependencyTargetMissing:
		return true
	default:
		return false
	}
}

func (p *planner) depgraphResolver() *depgraph.Resolver {
	return depgraph.NewResolver(p.documentRoot, depgraph.SourceFromQuestionSource(p.questions))
}

func (p *planner) missingTargetRepairAttempted(itemID string) bool {
	for _, prior := range p.priors[itemID] {
		if d := p.inputDecision(prior.RunID); d.Reason == ReasonDependencyTargetMissing {
			return true
		}
	}
	for _, w := range p.designHistory {
		if w != nil && w.Decision.ItemID == itemID && w.Decision.Reason == ReasonDependencyTargetMissing {
			return true
		}
	}
	return false
}

func questionStateFromDepgraph(res depgraph.Result) questionState {
	return questionState{
		reason:       res.Reason,
		questionID:   res.QuestionID,
		questionRefs: res.QuestionRefs,
		deferredBy:   res.DeferredDetail(),
	}
}

// questionState answers what the item's design document still asks, from the questions
// source. Four answers, and the three that hold are kept apart on purpose:
//
//   - the document is in the tree and the index reports an unanswered question: hold
//     `question-open`, naming that question;
//   - the document is in the tree and nothing is open: no hold;
//   - the tree does not hold the document: hold `design-doc-missing`, which is a fact the
//     source read from the tree and not from the tool, so it stays the answer even when the
//     tool is absent;
//   - the source cannot say — the tool is absent, failed, timed out, or the planner was
//     given no source — hold `questions-unknown`. Unknown is never read as "no questions".
//
// An item that names no document at all is not one of the four: it has no document to be
// missing, and its question state is simply not a fact this planner needs.
func (p *planner) questionState(item itemRow) questionState {
	checkDocument := hasPrerequisite(p.rules(), definition.PrerequisiteDesignDocument)
	checkQuestions := hasPrerequisite(p.rules(), definition.PrerequisiteDesignQuestions)
	if (!checkDocument && !checkQuestions) || itemIsComment(item.ItemID) {
		return questionState{}
	}
	if item.DesignDoc == "" {
		// A standalone request names no design document, but it may still record the
		// questions it waits on; those are evaluated, with no document to be missing.
		if checkQuestions && item.QuestionWaits != nil && !isDesignItemRow(item) {
			return p.recordedQuestionState(item)
		}
		return questionState{}
	}
	if p.questions == nil && !checkQuestions {
		return questionState{reason: ReasonDesignDocMissing}
	}
	if p.questions == nil {
		return questionState{reason: ReasonQuestionsUnknown}
	}
	var answer DocumentQuestions
	var err error
	// An item with recorded waits needs the index only for the questions it names, so its
	// own document is read for presence alone.
	recorded := item.QuestionWaits != nil && !isDesignItemRow(item)
	if source, ok := p.questions.(interface {
		DocumentPresence(string) (DocumentQuestions, error)
	}); ok && (!checkQuestions || recorded) {
		answer, err = source.DocumentPresence(item.DesignDoc)
	} else {
		answer, err = p.questions.Document(item.DesignDoc)
	}
	if err != nil {
		// The reason is the report. The error text is the tool's own and would be printed
		// once per item per tick, which is the log spam the decision record replaces.
		if checkQuestions {
			return questionState{reason: ReasonQuestionsUnknown}
		}
		return questionState{reason: ReasonDesignDocMissing}
	}
	if !answer.Present && checkDocument {
		return questionState{reason: ReasonDesignDocMissing}
	}
	if checkQuestions && recorded {
		return p.recordedQuestionState(item)
	}
	if checkQuestions && isDesignItemRow(item) {
		if item.Seat == "design" && p.needsHelpReady[item.ItemID] {
			return questionState{}
		}
		var designUnanswered []Question
		if designSource, ok := p.questions.(interface {
			DesignUnansweredQuestions(string) ([]Question, error)
		}); ok {
			var err error
			designUnanswered, err = designSource.DesignUnansweredQuestions(item.DesignDoc)
			if err != nil {
				return questionState{reason: ReasonQuestionsUnknown}
			}
		}
		res, err := p.depgraphResolver().EvaluateDocument(item.DesignDoc, p.publishedForOthers(item))
		if err != nil {
			return questionState{reason: ReasonQuestionsUnknown}
		}
		switch res.Reason {
		case ReasonDependencyCycle:
			return questionStateFromDepgraph(res)
		case ReasonDependencyTargetMissing:
			if item.Seat == "design" && !p.missingTargetRepairAttempted(item.ItemID) {
				return questionState{
					repairMissingTarget: true,
					questionRefs:        res.QuestionRefs,
					deferredBy:          res.DeferredDetail(),
				}
			}
			return questionStateFromDepgraph(res)
		case "":
			if question, ok := firstUnanswered(withoutQuestions(designUnanswered, p.publishedForOthers(item))); ok {
				return p.openDesignState(item, questionState{reason: ReasonQuestionOpen, questionID: question.ID})
			}
			return p.decidedDesignState(item)
		default:
			return p.openDesignState(item, questionStateFromDepgraph(res))
		}
	}
	if checkQuestions {
		res, err := p.depgraphResolver().EvaluateDocument(item.DesignDoc, p.publishedForOthers(item))
		if err != nil {
			return questionState{reason: ReasonQuestionsUnknown}
		}
		if res.Reason != "" {
			return questionStateFromDepgraph(res)
		}
		if question, ok := firstUnanswered(withoutQuestions(answer.Questions, p.publishedForOthers(item))); ok {
			qRes, err := p.depgraphResolver().EvaluateQuestion(item.DesignDoc, question)
			if err != nil {
				return questionState{reason: ReasonQuestionsUnknown}
			}
			if qRes.Reason != "" {
				return questionStateFromDepgraph(qRes)
			}
			return questionState{reason: ReasonQuestionOpen, questionID: question.ID}
		}
		if isDesignItemRow(item) {
			return p.decidedDesignState(item)
		}
	}
	return questionState{}
}

// decidedDesignState holds a zero-question DECIDED design on `waits-on-pieces` while its
// companion plan is current and at least one companion task `item-<slug>-*` is unfinished.
// Once all companion tasks finish, the hold clears so the design item dispatches its
// completion `plan` pass.
func (p *planner) decidedDesignState(item itemRow) questionState {
	if !p.companionPlanCurrent(item.DesignDoc) {
		return questionState{}
	}
	prefix := "item-" + companionSlug(item.DesignDoc) + "-"
	for _, row := range p.items {
		if row.DesignDoc != item.DesignDoc || row.ItemID == item.ItemID || !strings.HasPrefix(row.ItemID, prefix) || isDesignItemRow(row) {
			continue
		}
		if p.finishedFor(row.Kind, row.State) {
			continue
		}
		return questionState{reason: ReasonWaitsOnPieces}
	}
	return questionState{}
}

// openDesignState decides a routed design that still has an open question from its companion
// plan, so one open question no longer keeps the whole design from planning:
//
//   - the companion plan is absent or not `stage: DECIDED`: no hold, so the item's `plan` run
//     dispatches;
//   - the plan is current and a declared task is unfinished and not itself held on a
//     question: hold `waits-on-pieces`;
//   - the plan is current and every unfinished task is held on a question, or there are none:
//     rest on `question-open`, naming the first open question.
func (p *planner) openDesignState(item itemRow, open questionState) questionState {
	if !p.companionPlanCurrent(item.DesignDoc) {
		return questionState{}
	}
	prefix := "item-" + companionSlug(item.DesignDoc) + "-"
	for _, row := range p.items {
		if row.DesignDoc != item.DesignDoc || row.ItemID == item.ItemID || !strings.HasPrefix(row.ItemID, prefix) || isDesignItemRow(row) {
			continue
		}
		if p.finishedFor(row.Kind, row.State) {
			continue
		}
		if held := p.questionState(row).reason; isQuestionHoldReason(held) || held == ReasonQuestionRemoved {
			continue
		}
		return questionState{reason: ReasonWaitsOnPieces}
	}
	return open
}

var (
	planStagePattern = regexp.MustCompile(`(?m)^stage:\s*["']?([A-Za-z]+)["']?\s*$`)
	slugRunPattern   = regexp.MustCompile(`[^a-z0-9]+`)
)

// companionSlug is the id stem of a design's companion tasks: the design's path without docs/,
// design/ or .md. It mirrors tillr-item's companionSlug, which that module does not export.
func companionSlug(design string) string {
	slug := strings.TrimPrefix(filepath.ToSlash(filepath.Clean(design)), "docs/")
	slug = strings.TrimPrefix(slug, "design/")
	slug = strings.TrimSuffix(slug, ".md")
	return strings.Trim(slugRunPattern.ReplaceAllString(strings.ToLower(slug), "-"), "-")
}

// designSlug is the id stem of a mirrored design item: the design's path without docs/ or .md.
// It mirrors tillr-item's designSlug, which that module does not export.
func designSlug(design string) string {
	slug := strings.TrimPrefix(filepath.ToSlash(filepath.Clean(design)), "docs/")
	slug = strings.TrimSuffix(slug, ".md")
	return strings.Trim(slugRunPattern.ReplaceAllString(strings.ToLower(slug), "-"), "-")
}

// companionPlanCurrent answers whether the design's companion plan `<stem>-plan.md` exists and is
// `stage: DECIDED`. Anything unreadable is not current.
func (p *planner) companionPlanCurrent(design string) bool {
	plan, err := os.ReadFile(plannerDocumentPath(p.documentRoot, strings.TrimSuffix(design, ".md")+"-plan.md"))
	if err != nil {
		return false
	}
	front := string(plan)
	if end := strings.Index(strings.TrimPrefix(front, "---\n"), "\n---"); strings.HasPrefix(front, "---\n") && end >= 0 {
		front = front[:end+4]
	} else {
		return false
	}
	m := planStagePattern.FindStringSubmatch(front)
	return m != nil && m[1] == "DECIDED"
}

// recordedQuestionState holds an item on the questions it recorded it waits on, and on no
// other question in its design document. An empty list holds nothing. A marked reference
// is open while the index reports it unanswered, satisfied once it is answered or ruled in
// the ledger, and `question-removed` when the document no longer has it. An unmarked prose
// reference is open while its heading's section is there and unchanged; a changed section
// holds `awaiting-replan` so nothing dispatches on the edited prose until reconciled.
// An open reference outranks the replan wait. The caller has already read
// the design document's presence.
func (p *planner) recordedQuestionState(it itemRow) questionState {
	refs := it.QuestionWaits.Refs
	if len(refs) == 0 {
		return questionState{}
	}
	docs := map[string]DocumentQuestions{}
	var open, replan []item.QuestionRef
	var activeRefs []depgraph.QuestionRefInput
	for _, ref := range refs {
		if ref.QuestionID == "" {
			text, err := os.ReadFile(plannerDocumentPath(p.documentRoot, ref.DocPath))
			if err != nil {
				return removedQuestion(ref)
			}
			if _, found := item.SectionSHA256(string(text), ref.HeadingSlug); !found {
				return removedQuestion(ref)
			}
			if hash, _ := item.SectionSHA256(string(text), ref.HeadingSlug); ref.SectionSHA256 != "" && hash != ref.SectionSHA256 {
				replan = append(replan, ref)
			} else {
				open = append(open, ref)
			}
			continue
		}
		answer, seen := docs[ref.DocPath]
		if !seen {
			if p.questions == nil {
				return questionState{reason: ReasonQuestionsUnknown}
			}
			var err error
			if answer, err = p.questions.Document(ref.DocPath); err != nil || !answer.Present {
				return questionState{reason: ReasonQuestionsUnknown}
			}
			docs[ref.DocPath] = answer
		}
		state, found := "", false
		for _, q := range answer.Questions {
			if q.ID == ref.QuestionID {
				state, found = q.State, true
				break
			}
		}
		switch {
		case found && state != QuestionAnswered:
			open = append(open, ref)
			activeRefs = append(activeRefs, depgraph.QuestionRefInput{DocPath: ref.DocPath, QuestionID: ref.QuestionID})
		case found || slices.Contains(answer.LedgerIDs, ref.QuestionID) || slices.Contains(answer.AnchorIDs, ref.QuestionID):
			// Answered/ruled marked questions release waiting items without requiring a plan blob-SHA restamp.
		default:
			return removedQuestion(ref)
		}
	}
	if len(activeRefs) > 0 {
		res, err := p.depgraphResolver().EvaluateRefs(activeRefs)
		if err != nil {
			return questionState{reason: ReasonQuestionsUnknown}
		}
		if res.Reason == ReasonDependencyCycle || res.Reason == ReasonDependencyTargetMissing || res.Reason == ReasonQuestionBlocked || res.Reason == ReasonQuestionBlockedExternal {
			return questionStateFromDepgraph(res)
		}
	}
	reason := ReasonQuestionOpen
	if len(open) == 0 {
		if len(replan) == 0 {
			return questionState{}
		}
		open, reason = replan, ReasonAwaitingReplan
	}
	out := questionState{reason: reason}
	for _, ref := range open {
		out.questionRefs = append(out.questionRefs, ref.Canonical())
	}
	out.questionID = open[0].QuestionID
	if out.questionID == "" {
		out.questionID = open[0].HeadingSlug
	}
	return out
}

// removedQuestion holds on `question-removed`, naming the reference that is gone.
func removedQuestion(ref item.QuestionRef) questionState {
	id := ref.QuestionID
	if id == "" {
		id = ref.HeadingSlug
	}
	return questionState{reason: ReasonQuestionRemoved, questionID: id, questionRefs: []string{ref.Canonical()}}
}

func plannerDocumentPath(root, doc string) string {
	if filepath.IsAbs(doc) {
		return doc
	}
	return filepath.Join(root, filepath.FromSlash(doc))
}

// itemFence is the fence the planner compares: the text staging writes to the lane
// (fenceText), parsed by the same parser the escape check reads it with (fenceEntries).
// Reading the derived text rather than the item's raw allowed_paths is what makes a fence
// that names a tillr module and a fence that names that module's pack copy overlap.
func itemFence(allowed []string) []string {
	return fenceEntries(fenceText(allowed))
}

// fenceAdmitsNothing answers whether a fence is unusable: it names no path at all, or it
// names the repository root. The store refuses the root spellings when an item is applied
// (item's checkAllowedPaths calls them a wildcard), but a plan reads a store rather than an
// apply, and a hand-seeded or pre-column row can still carry one. Under the escape check's
// own containment such an entry admits nothing, so a candidate would be refused whatever it
// changed. Both are refused rather than deferred: a fence that would fence nothing is not
// one, and treating it as "overlaps everything" would serialise the whole queue behind one
// blanket.
func fenceAdmitsNothing(fence []string) bool {
	if len(fence) == 0 {
		return true
	}
	for _, entry := range fence {
		switch entry {
		case "", ".", "./", "/", "..", "../":
			return true
		}
	}
	return false
}

// seedLivePaths records, before any item is decided, the files every unfinished item
// already holds: its committed candidate diff (item base to head) and its unresolved
// non-mirror squash-conflict paths. An item parked on an owner, question, fault, closed
// backend, repeating call, broken trunk or blocker, with no live run and no landing in
// progress, holds nothing (D-SPS7).
func (p *planner) seedLivePaths(items []itemRow, works map[string]*pendingWork, faults map[string]ItemFault, root string) {
	p.livePaths = pathclaims.Live{}
	p.ownPaths = map[string][]string{}
	p.committedBase = map[string]bool{}
	p.root = root
	if root == "" {
		return
	}
	for idx, it := range items {
		if p.finished(it.State) {
			continue
		}
		var base, head string
		var reports []string
		work := works[it.ItemID]
		active := work != nil && !work.Done
		_, waiting := p.waits[it.ItemID]
		live := p.movingWork(it.ItemID, work, waiting)
		if work != nil && work.Candidate != nil && active {
			base, head, reports = work.Candidate.BaseSHA, work.Candidate.HeadSHA, work.ConflictPaths
		} else if p.latest[it.ItemID] != "" {
			if e := p.returnedEnding(it.ItemID); e != nil && !e.Restart {
				if ws := e.WorkerSession; ws != nil {
					base, head = ws.BaseSHA, ws.HeadSHA
				}
				if e.Cause == RefusalConflict {
					reports = p.history.endings[p.latest[it.ItemID]].ConflictPaths
				}
			}
		}
		var static []string
		if active {
			static = p.staticClaims(it, work.Decision)
			if base == "" && !work.Ready {
				static = pathclaims.Union(static, p.declaredClaims(it, work.Decision))
			}
		}
		if base == "" && len(reports) == 0 && len(static) == 0 {
			continue
		}
		_, faulted := faults[it.ItemID]
		_, obstructed := p.obstacleHolds[it.ItemID]
		parked := faulted || obstructed || waiting || it.State == lifecycleFor(p.rules(), it.Kind).Blocked || p.tick.loopHolds[it.ItemID] != "" || it.OwnerOwed != nil
		if parked && !live {
			continue
		}
		paths := pathclaims.Union(pathclaims.CandidatePaths(root, base, head, reports), static)
		if len(paths) == 0 {
			continue
		}
		p.ownPaths[it.ItemID] = paths
		p.committedBase[it.ItemID] = base != ""
		p.livePaths.Add(pathclaims.Holder{Item: it.ItemID, Live: live, Order: idx}, paths)
	}
}

func (p *planner) seedActiveFixers(items []itemRow, works map[string]*pendingWork, faults map[string]ItemFault) {
	p.activeFixers = nil
	for _, it := range items {
		if p.finished(it.State) || !(IsTrunkFixer(it.ItemID) || IsDisabledRepair(it.ItemID)) {
			continue
		}
		work := works[it.ItemID]
		_, waiting := p.waits[it.ItemID]
		_, faulted := faults[it.ItemID]
		active := (work != nil && !work.Done && p.movingWork(it.ItemID, work, waiting)) ||
			it.State == StateInProgress ||
			faulted ||
			it.State == StateBlocked
		if active {
			p.activeFixers = append(p.activeFixers, activeFixerClaim{
				itemID:   it.ItemID,
				packages: it.FixerPackages,
				allowed:  it.Allowed,
			})
		}
	}
}

func (p *planner) fixerPackageBusy(row itemRow) string {
	for _, claim := range p.activeFixers {
		if claim.itemID == row.ItemID {
			continue
		}
		if packagesOverlap(row.FixerPackages, claim.packages) || fixer.PathsOverlap(row.Allowed, claim.allowed) {
			return claim.itemID
		}
	}
	return ""
}

func (p *planner) overBudgetThrottle(row itemRow) string {
	if row.Express || IsSlowCheckItem(row.ItemID) || IsGeneratedItem(row.ItemID) || IsTrunkFixer(row.ItemID) || IsDisabledRepair(row.ItemID) {
		return ""
	}
	if len(row.Allowed) == 0 || p.root == "" {
		return ""
	}
	policy, _, err := testbudgets.ReadRepo(p.root)
	if err != nil || !policy.Present || !policy.Drift.ThrottleOverBudgetPackages {
		return ""
	}
	for _, other := range p.items {
		if other.ItemID == row.ItemID || !IsSlowCheckItem(other.ItemID) || p.definition.IsFinished(other.State) {
			continue
		}
		if len(other.Allowed) > 0 && fixer.PathsOverlap(row.Allowed, other.Allowed) {
			return other.ItemID
		}
	}
	return ""
}

func packagesOverlap(a, b []string) bool {
	for _, pa := range a {
		if slices.Contains(b, pa) {
			return true
		}
	}
	return false
}

// movingWork answers whether an item's work is actively moving, so its claim is live: an
// unfinished candidate under gate, judge or landing examination (never one that merely passed
// a gate earlier), or pre-candidate work that is not a ready continuation, orphaned, waiting
// on an item dependency or paused on a backend window. A waiting candidate and a ready
// committed continuation hold their files without being live, so a higher-placed item
// passes them.
func (p *planner) movingWork(itemID string, work *pendingWork, waiting bool) bool {
	if work == nil || work.Done {
		return false
	}
	if work.Candidate != nil {
		return work.Examining || work.Examiner != nil
	}
	return !work.Ready && !work.Orphaned && !waiting && !p.pausedBlocked[itemID] && p.pausedReserved[itemID] == ""
}

// staticClaims is Sources 2 and 3 for one dispatch: the Markdown files a conflict-design
// run answers, or the document a comment, mirrored design or design/docs dispatch edits,
// known from the item before any lane is allocated. A build dispatch claims none.
func (p *planner) staticClaims(it itemRow, d Decision) []string {
	if d.BlockConflict != nil {
		c := d.BlockConflict
		return pathclaims.ConflictDocPaths(p.root, c.BodyRef, it.DesignDoc, docsDocumentPattern.FindAllString(c.Text, -1))
	}
	var splitPaths []string
	if strings.HasPrefix(it.ItemID, "item-part-") {
		if mem, ok := p.splitParts[it.ItemID]; ok {
			splitPaths = pathclaims.SplitPartPaths(p.root, mem.Part.Paths, mem.Part.SharedFiles)
		}
	}
	seat := it.Seat
	if d.Workflow != nil && d.NodeIndex >= 0 && d.NodeIndex < len(d.Workflow.Stages) {
		seat = d.Workflow.Stages[d.NodeIndex].Seat
	}
	mirrored := isDesignItemRow(it)
	return pathclaims.Union(splitPaths, pathclaims.StaticDocPaths(pathclaims.StaticDoc{
		Seat: seat, DocumentIntake: mirrored || item.IsCommentItem(it.ItemID), MirroredDesign: mirrored,
		DesignDoc: it.DesignDoc, BodyRef: it.BodyRef, Allowed: it.Allowed,
	}))
}

func (p *planner) splitPartSkipClassify(it itemRow, known map[string]bool) bool {
	if !strings.HasPrefix(it.ItemID, "item-part-") {
		return false
	}
	mem, ok := p.splitParts[it.ItemID]
	if !ok || len(pathclaims.SplitPartPaths(p.root, mem.Part.Paths, mem.Part.SharedFiles)) == 0 {
		return false
	}
	if known == nil {
		return true
	}
	return p.parentRepoDelivery(mem.ParentID)
}

func (p *planner) parentRepoDelivery(parentID string) bool {
	for _, row := range p.items {
		if row.ItemID == parentID {
			return row.Delivery.Kind == "repo"
		}
	}
	var kind string
	_ = p.withReader(func(r *store.Reader) error {
		d, err := readDelivery(r, parentID)
		if err == nil {
			kind = d.Kind
		}
		return nil
	})
	return kind == "repo"
}

// declaredClaims is Source 4 for one dispatch: the exact files the delivery classifier
// listed, or the dispatched node's own write_scope files. Once an item's run has
// committed, its committed diff replaces this claim (see committedBase).
func (p *planner) declaredClaims(it itemRow, d Decision) []string {
	decl := pathclaims.Declared{Kind: it.Delivery.Kind, ForkActive: it.Delivery.ActiveFork() != "", WritePaths: it.Delivery.WritePaths}
	if d.Workflow != nil && d.NodeIndex >= 0 && d.NodeIndex < len(d.Workflow.Stages) && d.Workflow.Stages[d.NodeIndex].Access == "write" {
		decl.NodeScope = d.Workflow.Stages[d.NodeIndex].WriteScope.Paths
	}
	return pathclaims.DeclaredPaths(p.root, decl)
}

// unanchored answers whether no static source (committed diff, document intake or
// conflict-design target) names a file the item's work edits, so only its classifier can.
func (p *planner) unanchored(it itemRow) bool {
	return p.tick.ClassifyUnanchored && len(p.ownPaths[it.ItemID]) == 0 && len(p.staticClaims(it, Decision{})) == 0
}

// forkHeldBy finds the live or planned holder. A continuing node may reuse its
// own claim but may not take a fork held by another item.
func (p *planner) forkHeldBy(fork, exceptItem string) (string, bool) {
	return p.forkHeldByItem(fork, exceptItem, exceptItem != "")
}

func (p *planner) forkHeldByItem(fork, itemID string, allowSelf bool) (string, bool) {
	if fork == "" {
		return "", false
	}
	for _, planned := range p.forks {
		if planned.fork != fork {
			continue
		}
		if allowSelf && planned.itemID == itemID {
			continue
		}
		if p.ignoredCycleHolders[itemID][planned.itemID] {
			continue
		}
		return planned.itemID, true
	}
	return "", false
}

func detectWaitCycle(decisions []record.Envelope) []string {
	known := make(map[string]bool, len(decisions))
	decoded := make([]Decision, 0, len(decisions))
	order := make([]string, 0, len(decisions))
	for _, env := range decisions {
		var d Decision
		if err := json.Unmarshal(env.Payload, &d); err != nil || d.ItemID == "" {
			continue
		}
		known[d.ItemID] = true
		decoded = append(decoded, d)
		order = append(order, d.ItemID)
	}
	waits := make(map[string][]string)
	for _, d := range decoded {
		if d.Action != ActionHold || d.DeferredBy == "" {
			continue
		}
		for _, part := range strings.Split(d.DeferredBy, ",") {
			target := strings.TrimSpace(part)
			if i := strings.Index(target, " ("); i > 0 {
				target = strings.TrimSpace(target[:i])
			}
			if target != "" && known[target] && target != d.ItemID {
				waits[d.ItemID] = append(waits[d.ItemID], target)
			}
		}
	}
	const (
		unvisited = 0
		visiting  = 1
		visited   = 2
	)
	state := make(map[string]int, len(order))
	var stack []string
	var dfs func(string) []string
	dfs = func(id string) []string {
		state[id] = visiting
		stack = append(stack, id)
		for _, next := range waits[id] {
			switch state[next] {
			case visiting:
				idx := slices.Index(stack, next)
				if idx >= 0 {
					return slices.Clone(stack[idx:])
				}
			case unvisited:
				if cycle := dfs(next); len(cycle) > 0 {
					return cycle
				}
			}
		}
		stack = stack[:len(stack)-1]
		state[id] = visited
		return nil
	}
	for _, id := range order {
		if state[id] == unvisited {
			if cycle := dfs(id); len(cycle) > 0 {
				return cycle
			}
		}
	}
	return nil
}

func resolveWaitCycle(cycle []string, works map[string]*pendingWork, itemOrder map[string]int) (string, string) {
	claimSeqOf := func(id string) int64 {
		if w := works[id]; w != nil && w.claimSeq > 0 {
			return w.claimSeq
		}
		return 0
	}
	winner := cycle[0]
	for _, id := range cycle[1:] {
		sw, si := claimSeqOf(winner), claimSeqOf(id)
		if (si > 0) != (sw > 0) {
			if si > 0 {
				winner = id
			}
			continue
		}
		if si > 0 && sw > 0 && si != sw {
			if si < sw {
				winner = id
			}
			continue
		}
		ow, oi := itemOrder[winner], itemOrder[id]
		if oi != ow {
			if oi < ow {
				winner = id
			}
			continue
		}
		if id < winner {
			winner = id
		}
	}
	sw := claimSeqOf(winner)
	earlierClaim := sw > 0
	if earlierClaim {
		for _, id := range cycle {
			if id == winner {
				continue
			}
			if si := claimSeqOf(id); si == 0 || si <= sw {
				earlierClaim = false
				break
			}
		}
	}
	if earlierClaim {
		return winner, fmt.Sprintf("broke wait cycle (%s): %s held the resource first", strings.Join(cycle, " -> "), winner)
	}
	return winner, fmt.Sprintf("broke wait cycle (%s): %s precedes in queue order", strings.Join(cycle, " -> "), winner)
}

// dependencyBlocked answers whether any scheduling edge on the item is not yet satisfied.
// A target the store does not hold blocks, a blocked_by target closed without landing blocks,
// and an after target is satisfied by any finished state.
func (p *planner) dependencyBlocked(edges []itemEdge) bool {
	for _, edge := range edges {
		state, found := p.itemStates[edge.Target]
		if !found || !edgeSatisfied(p.rules(), edge.Kind, state, p.itemFindings[edge.Target]) {
			return true
		}
	}
	return false
}

func edgesNameAny(edges []itemEdge, set map[string]bool) bool {
	for _, e := range edges {
		if set[e.Target] {
			return true
		}
	}
	return false
}

// upstreamLiveFailed answers whether any of the item's edges names an item whose live-run
// failure is still being repaired, so the dependent holds before landing and releases when
// the forward fix passes live proof.
func (p *planner) upstreamLiveFailed(edges []itemEdge) bool {
	for _, edge := range edges {
		if p.liveFailed[edge.Target] {
			return true
		}
	}
	return false
}

// isBlocked answers whether the item is held by a blocker: its own state says so, or
// something it depends on is not yet satisfied.
func (p *planner) isBlocked(item itemRow, edges []itemEdge) bool {
	return item.State == lifecycleFor(p.rules(), item.Kind).Blocked || p.dependencyBlocked(edges)
}

func (p *planner) waitReleased(itemID string) bool {
	return p.latest[itemID] != "" && p.history.waitReleases[itemID] == p.latest[itemID]
}

// mayBeARetry answers whether dispatching this item could be a retry rather than a first
// dispatch. It is the conservative half of the retry rule: an item that may be one holds
// unless a person authorized the second attempt, so a run nobody asked to repeat never
// spends a second attempt by accident.
//
// Two kinds of evidence, and either one holds the item. A terminal run in the store is the
// direct evidence, now that D-UT19's runs.item_id carries the item→run link: an item with
// any run already recorded has been dispatched, so dispatching it again is a retry. The
// item's state history is the indirect evidence, kept because a run row can be missing
// where a state event is not: an item that has been in progress ran before, and an item
// whose history is not in the log at all is unknown rather than never-run.
//
// The planner handles recorded backend recovery separately: it admits a failed
// run on its own backend, rather than treating machinery failure as judged work.
func (p *planner) mayBeARetry(itemID string) bool {
	if p.waitReleased(itemID) || acquittedRefusal(p.history.refusals[p.latest[itemID]]) {
		return false
	}
	if p.latest[itemID] != "" && p.history.missingWorktreeSettled[p.latest[itemID]] {
		return false
	}
	if p.latest[itemID] != "" && p.history.workflowReleased[p.latest[itemID]] {
		return false
	}
	if p.latest[itemID] != "" && p.releasedObstacles[itemID] == p.latest[itemID] {
		return false
	}
	if ac, ok := p.amendedSplitCalls[itemID]; ok && !ac.RequiresCandidateChange && ac.Call.DesignRunID != "" && p.latest[itemID] == ac.Call.DesignRunID {
		return false
	}
	if call, ok := p.noSplitCalls[itemID]; ok && call.DesignRunID != "" && p.latest[itemID] == call.DesignRunID && isPreVerifyS1Refusal(p.history.endings[call.RunID]) {
		return false
	}
	if p.answeredRewriteRuns[p.latest[itemID]] {
		return false
	}
	if fr, ok := p.filingReads[itemID]; ok && fr.RunID == p.latest[itemID] {
		return false
	}
	if p.history.reopenedAfterRun[itemID] {
		return false
	}
	if latest := p.latest[itemID]; latest != "" &&
		(p.latestFinished[itemID] == "" || p.latestFinished[itemID] == latest) &&
		p.history.refusals[latest] == "" &&
		p.history.gateResults[latest] == "" &&
		p.history.judgeHolds[latest] == "" &&
		p.classes[latest] != AttemptUnjudged {
		for i := range p.priors[itemID] {
			prior := p.priors[itemID][i]
			if prior.RunID == latest && prior.State == run.StateExited && prior.EndCause == run.EndNormalExit && prior.NodeOutcome == "passed" {
				return false
			}
		}
	}
	return len(p.priors[itemID]) > 0 || !p.history.known[itemID] || p.history.ranBefore[itemID]
}

// retryHoldReason answers why a previously run item is held: the outcome of its latest
// terminal run, when the store can name it, and run-link-missing when the history is
// unclassifiable. The four named reasons are the outcomes a person acts on differently — a
// candidate the fence refused, a run that produced no commit, a run a wall cut short, and a
// gate failure — so the hold says which rather than the `not-ready` dead end the retired
// `in-progress` write left behind.
func (p *planner) retryHoldReason(itemID string) string {
	latest := p.latest[itemID]
	if latest == "" {
		return ReasonRunLinkMissing + ": no run record names the item, though its history says it ran"
	}
	if reason := p.history.judgeHolds[latest]; reason != "" {
		return reason
	}
	switch p.history.refusals[latest] {
	case ReasonEvalFailed, ReasonJudgeUnreadable, ReasonJudgeDefectiveMismatch, ReasonJudgeCloseRefused,
		RefusalWordsMissing, RefusalWordsAltered, RefusalIdeaNoOutcome, RefusalDesignZeroOQStageMismatch, RefusalLeftUndoneNotRequest:
		return p.history.refusals[latest]
	case RefusalVerifyNotDone:
		return RefusalVerifyNotDone
	case RefusalVerifyNoVerdict:
		return RefusalVerifyNoVerdict
	case RefusalPlanWrong:
		return RefusalPlanWrong
	case RefusalPlanOutput:
		return RefusalPlanOutput
	case RefusalNodeOutput:
		return ReasonNodeOutputMissing
	case RefusalReportMissing:
		return ReasonReportMissing
	case RefusalFence:
		return ReasonBoundaryScopeEscape
	case RefusalNoOp:
		return ReasonCandidateNoOp
	case RefusalGate:
		return ReasonGateFailed
	case RefusalReverted:
		return ReasonLandingReverted
	case RefusalLiveRun:
		return ReasonLiveRunFailed
	case RefusalLand:
		return ReasonLandRefused
	case RefusalDeliveryOrder:
		return RefusalDeliveryOrder
	case RefusalConflict:
		// A squash conflict goes back to its producer on the latest trunk (returnedReasons,
		// graph rule row 11); it is never counted, so it names itself rather than a hold.
		return RefusalConflict
	}
	// The gate's verdict outranks the attempt class. A run a wall cut short can still have
	// committed, and a committed candidate is judged before its wall status (design
	// D-RW2): once `gate.verdict` exists for the run, `gate-failed` is the hold, because
	// that is the action a person takes.
	classify := p.classifyCheck
	if classify == nil {
		classify = classifyCheck
	}
	if raw := p.history.gateResults[latest]; raw != "" && classify(checkresult.Observation{
		Source: checkresult.ResultWord,
		Word:   raw,
	}).Outcome == checkresult.Fail {
		return ReasonGateFailed
	}
	if p.classes[latest] == AttemptUnjudged {
		return ReasonRunUnjudged
	}
	return p.unclassifiedRunReason(itemID, latest)
}

// holdCause is the cause statement of a post-run hold, read from the latest run's own
// records. Its inputs are the drain.inputs the loop recorded at dispatch, never a new
// computation. It is nil for every hold that is not one of the six post-run reasons.
func (p *planner) holdCause(itemID, reason string) *HoldCause {
	if _, ok := holdcause.Stage(reason); !ok {
		return nil
	}
	latest := p.latest[itemID]
	facts := holdcause.Facts{HoldReason: reason}
	e := p.history.endings[latest]
	facts.Detail = e.Detail
	facts.ConflictPaths = e.ConflictPaths
	for _, c := range e.Checks {
		facts.CheckIDs = append(facts.CheckIDs, c.CheckID)
	}
	for i := range p.priors[itemID] {
		if prior := p.priors[itemID][i]; prior.RunID == latest {
			facts.RunEnding = strings.TrimSuffix(prior.State+", "+prior.EndCause, ", ")
		}
	}
	return holdcause.Build(reason, itemID, latest, holdcause.RawError(reason, facts), p.inputDecision(latest).Inputs)
}

// unclassifiedRunReason is the last fallthrough of retryHoldReason: the run found no
// refusal, gate verdict or landing to name. The reason says what the run's own records
// do say, so the hold is never the bare run-link-missing a person cannot act on.
func (p *planner) unclassifiedRunReason(itemID, latest string) string {
	var found *priorRun
	for i := range p.priors[itemID] {
		if p.priors[itemID][i].RunID == latest {
			found = &p.priors[itemID][i]
		}
	}
	if found == nil {
		return ReasonRunLinkMissing + ": latest run " + latest + " has no run row"
	}
	if !found.Finished {
		return fmt.Sprintf("%s: run %s has no finish record (state %s)", ReasonRunLinkMissing, latest, found.State)
	}
	detail := found.State
	if found.EndCause != "" {
		detail += ", " + found.EndCause
	}
	if found.Node != "" {
		detail += ", node " + found.Node + " " + found.NodeOutcome
	}
	return fmt.Sprintf("%s: latest run %s (%s) recorded no refusal or landing", ReasonRunLinkMissing, latest, detail)
}

// returnedEnding answers the item's latest run's ending when it goes back to the item's
// worker (ReasonReturned), or nil. It is the latest run's hold reason, read the way
// retryHoldReason reads it, for the four outcomes a worker can act on; the refusal's own
// record supplies the evidence.
func (p *planner) returnedEnding(itemID string) *ReturnedEnding {
	latest := p.latest[itemID]
	if latest == "" || !p.mayBeARetry(itemID) {
		return nil
	}
	reason := p.retryHoldReason(itemID)
	cause, ok := returnedReasons[reason]
	e := p.history.endings[latest]
	if reason == ReasonEvalFailed && e.Step == reason && (e.WorkerSession != nil || e.Evidence != "") {
		cause, ok = reason, true
	}
	if !ok {
		return nil
	}
	detail := e.Detail
	if cause == RefusalConflict && detail == "" {
		detail = strings.Join(e.ConflictPaths, "\n")
	}
	if cause == RefusalConflict && e.Restart {
		// The candidate was discarded: no session, lane or work of it carries over.
		return &ReturnedEnding{RunID: latest, Cause: cause, Detail: detail, Restart: true}
	}
	ws := e.WorkerSession
	if cause == RefusalVerifyNotDone && !e.Replan && ws == nil {
		if call, ok := p.noSplitCalls[itemID]; ok && call.RunID == latest {
			_ = p.withReader(func(r *store.Reader) error {
				ws = reconstructSplitCallWorkerSession(r, call)
				return nil
			})
		} else if ac, ok := p.amendedSplitCalls[itemID]; ok && ac.RequiresCandidateChange && ac.Call.RunID == latest {
			_ = p.withReader(func(r *store.Reader) error {
				ws = reconstructSplitCallWorkerSession(r, ac.Call)
				return nil
			})
		}
	}
	return &ReturnedEnding{RunID: latest, Cause: cause, Detail: detail, Checks: e.Checks, WorkerSession: ws, Replan: e.Replan, ScopeEscapes: e.ScopeEscapes, ReadOnlyEscape: e.ReadOnlyEscape}
}

func isPreVerifyS1Refusal(e refusalPayload) bool {
	return e.Step == RefusalVerifyNotDone && e.VerifyFeedback == nil && !e.Replan && e.Detail == preVerifySizeLimitDetail
}

// retry is one item's operator authorization, resolved against the store: which run it
// claims, and why that claim does not hold when it does not.
type retry struct {
	retryID         string
	supersedesRunID string
	// refusal is the hold's reason when the claim cannot be honoured, and "" when the
	// item may be retried.
	refusal string
}

// retryFor answers the item's authorization resolved against the store, or nil when the
// item has none. It is the distinction criterion: the claim names a run, and the record —
// the item's latest terminal run, the gate's `gate.verdict` event, the attempt class —
// decides whether it is retryable. A claim, not a guess.
func (p *planner) retryFor(itemID string) *retry {
	row, ok := p.retries[itemID]
	if !ok {
		return nil
	}
	// A pending build against a design answer takes precedence over any earlier
	// retry. The retry may have been consumed before the run that raised the conflict,
	// such as by the build whose conflict-fix run then needed a design ruling.
	if c, ok := p.conflicts[itemID]; ok && (c.Status == "answered" || c.Status == "closed") {
		if c.Status == "answered" {
			return nil
		}
		// Closed means a build already consumed the answer; preserve the existing
		// retirement of the authorization used by the conflict's raising run.
		if d := p.inputDecision(c.RunID); d.Action == ActionRetry && d.RetryID == row.RetryID {
			return nil
		}
	}
	r := &retry{retryID: row.RetryID, supersedesRunID: row.SupersedesRunID}
	latestMatches := p.latest[itemID] == row.SupersedesRunID ||
		(p.latestFinished[itemID] != "" && p.latestFinished[itemID] == row.SupersedesRunID)
	if e := p.history.endings[row.SupersedesRunID]; !latestMatches && e.Step == ReasonEvalFailed && e.ItemID == itemID {
		// The finished judge is the operator face's latest run, while prior runs
		// track the producer. Only that exact durable judge-to-writer link speaks.
		writer := p.history.judgeWriters[row.SupersedesRunID]
		latestMatches = writer != "" && writer == p.latest[itemID]
	}
	if !latestMatches {
		// The authorization names a run that is no longer the item's latest: it was
		// consumed by the retry it authorized, or a newer run ended after it was written.
		// Either way it no longer speaks, and the item's latest ending routes it, as it
		// would with no authorization at all. Holding the item as `retry-stale` was a
		// one-run allowance per authorization; the owner's ruling of 2026-11-17 removes it.
		return nil
	}
	// The acknowledgment a retry carries is what makes a failed-gate or unjudged run retryable:
	// the operator has named the outcome, and the plan honours that acknowledgment only
	// when it matches the store's own record of the run. Only a run whose gate failed needs
	// a gate-failed acknowledgment.
	judged := p.history.judged[row.SupersedesRunID]
	gateFailed := judged && gateResultFailed(p.history.gateResults[row.SupersedesRunID])
	if gateFailed && row.Acknowledge != RetryAckGateFailed {
		r.refusal = ReasonRetryJudged
		return r
	}
	// The unjudged branch is guarded by `!judged` so a walled run that also reached the
	// gate keeps the gate's verdict authoritative: a run can now be both judged and
	// `AttemptUnjudged`, and demanding `unjudged` here would make every acknowledgment
	// unsatisfiable (design D-RW2).
	if !judged && p.classes[row.SupersedesRunID] == AttemptUnjudged && row.Acknowledge != RetryAckUnjudged {
		r.refusal = ReasonRetryUnjudged
		return r
	}
	return r
}

// indexPriorRuns answers two views of the run history the retry rule needs: every run's
// attempt class keyed by run id, and every item's latest terminal run id. The latest run is
// the last one readPriorRuns answered, which is ordered oldest first.
func indexPriorRuns(priors map[string][]priorRun) (map[string]AttemptClass, map[string]string) {
	classes := map[string]AttemptClass{}
	latest := map[string]string{}
	for itemID, runs := range priors {
		for _, prior := range runs {
			classes[prior.RunID] = prior.Class
		}
		if len(runs) > 0 {
			latest[itemID] = runs[len(runs)-1].RunID
		}
	}
	return classes, latest
}

// freeLane answers the first lane the tick offered that is free, in the tick's order so
// the choice is the caller's preference rather than the store's row order. A lane is
// free when the store does not hold it under a lease that is still live and this tick has
// not already assigned it.
func (p *planner) offersLane(id string) bool {
	if p.tick.ItemWorktrees && id != "" && !isPoolLaneName(id) && !p.tick.OutLanes[id] {
		return true
	}
	if p.tick.AvailableLanes == nil {
		return false
	}
	for _, lane := range *p.tick.AvailableLanes {
		if lane == id {
			return true
		}
	}
	return false
}

func (p *planner) retainedLaneFree(id string) bool {
	return p.offersLane(id) && !p.held[id] && !p.assigned[id]
}

func (p *planner) retainedLaneFreeFor(id, itemID string) bool {
	if p.tick.ItemWorktrees && id != itemID {
		return false
	}
	owner := p.workerLanes[id]
	return p.retainedLaneFree(id) && (owner == "" || owner == itemID)
}

func (p *planner) assignLane(lane string) {
	if p.captureStart == nil {
		p.assigned[lane] = true
		p.dispatched++
	}
}

// borrowExpressSlot spends one idle express slot on a running or newly dispatched comment
// desk, so comment work uses express capacity first. A desk that finds every express slot
// taken still runs (overflow): document desks are bounded only by comments.max_running.
// In item-worktree mode the slot is an entry in the [lanes] express count; with named
// lanes it is an idle express-* lane marked assigned for the pass.
func (p *planner) borrowExpressSlot(desk string) {
	if p.captureStart != nil {
		return
	}
	if p.tick.ItemWorktrees {
		if !p.tick.expressBounded() {
			return
		}
		key := "desk:" + desk
		if p.activeExpressAgents[key] != "" || len(p.activeExpressAgents) >= p.tick.ExpressLimit {
			return
		}
		if p.activeExpressAgents == nil {
			p.activeExpressAgents = map[string]string{}
		}
		p.activeExpressAgents[key] = desk
		return
	}
	if p.tick.AvailableLanes == nil {
		return
	}
	for _, lane := range *p.tick.AvailableLanes {
		if isExpressLane(lane) && !p.assigned[lane] && !p.held[lane] && p.workerLanes[lane] == "" {
			p.assigned[lane] = true
			return
		}
	}
}

func isMechanicDecision(d Decision, row itemRow) bool {
	if d.Seat == item.SeatMechanic || row.Seat == item.SeatMechanic {
		return true
	}
	return d.RunRequest != nil && d.RunRequest.Seat == item.SeatMechanic
}

func (p *planner) agentSlotOpen(express, isMechanic, isCommand bool, runKey string) bool {
	if isMechanic {
		return p.mechanicAgentSlotOpen(isCommand, runKey)
	}
	return p.ordinaryAgentSlotOpen(express, isCommand, runKey)
}

func (p *planner) claimAgentSlot(express, isMechanic, isCommand bool, lane, runKey string) {
	if isMechanic {
		p.claimMechanicAgentSlot(isCommand, lane, runKey)
		return
	}
	p.claimOrdinaryAgentSlot(express, isCommand, lane, runKey)
}

func (p *planner) agentSlotDeferredBy(isMechanic bool) string {
	if isMechanic {
		return activeOrdinaryAgentSummary(p.activeMechanicAgents)
	}
	return activeOrdinaryAgentSummary(p.activeOrdinaryAgents)
}

func (p *planner) mechanicAgentSlotOpen(isCommand bool, runKey string) bool {
	if p.captureStart != nil || isCommand {
		return true
	}
	if runKey != "" && p.activeMechanicAgents[runKey] != "" {
		return true
	}
	limit := p.mechanicMaxConcurrent
	if limit <= 0 {
		limit = int(settings.DefaultMechanicSettings().MaxConcurrent)
	}
	if len(p.activeMechanicAgents) < limit {
		return true
	}
	return false
}

func (p *planner) renameClaimedAgentSlot(oldKey, newKey string) {
	if oldKey == "" || newKey == "" || oldKey == newKey {
		return
	}
	for _, m := range []map[string]string{p.activeMechanicAgents, p.activeOrdinaryAgents, p.activeExpressAgents} {
		if lane, ok := m[oldKey]; ok {
			delete(m, oldKey)
			m[newKey] = lane
		}
	}
}

func (p *planner) claimMechanicAgentSlot(isCommand bool, lane, runKey string) {
	if p.captureStart != nil || isCommand {
		return
	}
	if p.activeMechanicAgents == nil {
		p.activeMechanicAgents = map[string]string{}
	}
	if runKey == "" {
		runKey = "planned:" + lane
	}
	p.activeMechanicAgents[runKey] = lane
}

func (p *planner) ordinaryAgentSlotOpen(express, isCommand bool, runKey string) bool {
	if p.expressCapped(express, isCommand) {
		if runKey != "" && p.activeExpressAgents[runKey] != "" {
			return true
		}
		if len(p.activeExpressAgents) < p.tick.ExpressLimit {
			return true
		}
		p.laneShort = true
		return false
	}
	if p.captureStart != nil || express || isCommand {
		return true
	}
	if runKey != "" && p.activeOrdinaryAgents[runKey] != "" {
		return true
	}
	limit := p.runningAgentLimit
	if p.tick.ItemWorktrees && limit == 0 && p.tick.AvailableLanes != nil {
		limit = ordinaryLaneCount(*p.tick.AvailableLanes)
	}
	if len(p.activeOrdinaryAgents) < limit {
		return true
	}
	p.laneShort = true
	return false
}

// expressCapped reports whether an express start is bounded by [lanes] express: only in
// item-worktree mode, where express work has no express-* directory to bound it.
func (p *planner) expressCapped(express, isCommand bool) bool {
	return express && !isCommand && p.captureStart == nil && p.tick.ItemWorktrees && p.tick.expressBounded()
}

func (p *planner) claimOrdinaryAgentSlot(express, isCommand bool, lane, runKey string) {
	if p.expressCapped(express, isCommand) && !strings.HasPrefix(lane, "desk-") {
		if p.activeExpressAgents == nil {
			p.activeExpressAgents = map[string]string{}
		}
		if runKey == "" {
			runKey = "planned:" + lane
		}
		p.activeExpressAgents[runKey] = lane
		return
	}
	if p.captureStart != nil || express || isCommand || isExpressLane(lane) || strings.HasPrefix(lane, "desk-") {
		return
	}
	if p.activeOrdinaryAgents == nil {
		p.activeOrdinaryAgents = map[string]string{}
	}
	if runKey == "" {
		runKey = "planned:" + lane
	}
	p.activeOrdinaryAgents[runKey] = lane
}

func (p *planner) exclusiveStartHold(itemID string, exclusive bool) (string, string) {
	if p.captureStart != nil || len(p.exclusiveByID) == 0 {
		return "", ""
	}
	if otherExcl := filterExclusiveBlockers(p.activeExclusiveList, itemID); len(otherExcl) > 0 {
		return ReasonExclusiveActive, strings.Join(otherExcl, ", ")
	}
	if p.exclusiveBarrier != "" && p.exclusiveBarrier != itemID {
		return ReasonExclusiveWaiting, p.exclusiveBarrier
	}
	if exclusive {
		if busy := filterExclusiveBlockers(p.exclusiveBusyList, itemID); len(busy) > 0 {
			if p.exclusiveBarrier == "" {
				p.exclusiveBarrier = itemID
			}
			return ReasonExclusiveBusy, strings.Join(busy, ", ")
		}
	}
	return "", ""
}

func (p *planner) recordPlannedStart(itemID string, exclusive bool, runKey string) {
	if p.captureStart != nil || len(p.exclusiveByID) == 0 {
		return
	}
	label := exclusiveRunLabel(runKey, itemID, "", itemID)
	entry := exclusiveBlocker{label: label, itemID: itemID}
	p.exclusiveBusyList = append(p.exclusiveBusyList, entry)
	if exclusive {
		p.activeExclusiveList = append(p.activeExclusiveList, entry)
	}
}

func (p *planner) needsNewWorktree(itemID string) bool {
	if !p.tick.ItemWorktrees || p.tick.WorktreeSnapshot == nil || itemID == "" {
		return false
	}
	if isPoolLaneName(itemID) {
		return false
	}
	if u, ok := p.tick.WorktreeSnapshot.Items[itemID]; ok && u.HasWorktree {
		return false
	}
	if p.assigned[itemID] {
		return false
	}
	return true
}

func (p *planner) worktreeBoundReached(itemID string) (bool, string) {
	if !p.needsNewWorktree(itemID) {
		return false, ""
	}
	snap := p.tick.WorktreeSnapshot
	if snap.Idle > 0 {
		return false, ""
	}
	// Only the disk check refuses a new worktree (Rule 4, OQ-UD2); a count of
	// worktrees never does, so idle-held worktrees do not occupy worker slots.
	if !snap.DiskBoundHolding() {
		return false, ""
	}
	return true, p.worktreeBoundMover()
}

func (p *planner) withReader(fn func(*store.Reader) error) error {
	if p.inputDecisionReader != nil {
		return fn(p.inputDecisionReader)
	}
	if p.readTx != nil {
		return p.readTx(fn)
	}
	return nil
}

func (p *planner) worktreeBoundMover() string {
	if len(p.activeOrdinaryAgents) > 0 {
		return activeOrdinaryAgentSummary(p.activeOrdinaryAgents)
	}
	mover := ""
	_ = p.withReader(func(r *store.Reader) error {
		if rows, err := r.Query(`SELECT lane_id, COALESCE(run_id, '') FROM lanes WHERE state = 'leased'`); err == nil {
			runs := map[string]string{}
			for rows.Next() {
				var lane, runID string
				if err := rows.Scan(&lane, &runID); err == nil && runID != "" {
					runs[runID] = lane
				}
			}
			rows.Close()
			if len(runs) > 0 {
				mover = activeOrdinaryAgentSummary(runs)
				return nil
			}
		}
		if rows, err := r.Query(`SELECT run_id, COALESCE(NULLIF(lane_id, ''), item_id) FROM runs WHERE state = 'running'`); err == nil {
			runs := map[string]string{}
			for rows.Next() {
				var runID, lane string
				if err := rows.Scan(&runID, &lane); err == nil && runID != "" {
					runs[runID] = lane
				}
			}
			rows.Close()
			if len(runs) > 0 {
				mover = activeOrdinaryAgentSummary(runs)
				return nil
			}
		}
		return nil
	})
	if mover != "" {
		return mover
	}
	return "a running node holding a worktree"
}

func (p *planner) itemLane(itemID string) (string, bool) {
	if p.captureStart != nil {
		return "", true
	}
	if itemID == "" || p.assigned[itemID] || p.held[itemID] || p.tick.OutLanes[itemID] {
		return "", false
	}
	if owner := p.workerLanes[itemID]; owner != "" && owner != itemID {
		return "", false
	}
	return itemID, true
}

func (p *planner) freeLaneForItem(itemID string, express bool) (string, bool) {
	if p.tick.ItemWorktrees {
		return p.itemLane(itemID)
	}
	return p.freeLane(express)
}

func (p *planner) freeLane(express ...bool) (string, bool) {
	if p.captureStart != nil {
		return "", true
	}
	if len(express) > 0 && express[0] {
		for _, lane := range *p.tick.AvailableLanes {
			if isExpressLane(lane) && !p.assigned[lane] && !p.held[lane] && p.workerLanes[lane] == "" {
				return lane, true
			}
		}
	}
	for _, lane := range *p.tick.AvailableLanes {
		if strings.HasPrefix(lane, "desk-") || isExpressLane(lane) {
			continue
		}
		if p.assigned[lane] || p.workerLanes[lane] != "" {
			continue
		}
		if p.held[lane] {
			continue
		}
		return lane, true
	}
	p.laneShort = true
	return "", false
}

// freeLaneOverLaterReservation lets a waiting finished candidate take a free lane
// whose worker-lane reservation belongs to an item placed after it in queue order,
// when no unreserved eligible lane is free.
func (p *planner) freeLaneOverLaterReservation(express bool, itemOrder map[string]int, before int) (string, bool) {
	if p.captureStart != nil {
		return "", true
	}
	if p.tick.ItemWorktrees {
		return "", false
	}
	takes := func(lane string) bool {
		if p.assigned[lane] || p.held[lane] {
			return false
		}
		owner := p.workerLanes[lane]
		if owner == "" {
			return true
		}
		pos, ok := itemOrder[owner]
		return ok && pos > before
	}
	if express {
		for _, lane := range *p.tick.AvailableLanes {
			if isExpressLane(lane) && takes(lane) {
				return lane, true
			}
		}
	}
	for _, lane := range *p.tick.AvailableLanes {
		if strings.HasPrefix(lane, "desk-") || isExpressLane(lane) {
			continue
		}
		if takes(lane) {
			return lane, true
		}
	}
	return "", false
}

func (p *planner) requestForItem(item itemRow, laneID, backendName string) *run.Request {
	if item.Command != nil {
		return commandRequest(*item.Command, item.ItemID, laneID, attemptRunID(item.ItemID, p.nextAttempt(item.ItemID)))
	}
	return p.request(item.ItemID, laneID, backendName)
}

// request is the complete run.request a dispatch carries: design §5.6's field list,
// built from the backend the item's attempt resolved to.
func (p *planner) request(itemID, laneID, backendName string) *run.Request {
	return p.policy.Request(itemID, laneID, attemptRunID(itemID, p.nextAttempt(itemID)), backendName)
}

func (p *planner) nextAttempt(id string) int {
	if n := p.attempts[id]; n > 0 {
		return n
	}
	return len(p.priors[id]) + 1
}

func (p *planner) nextPostLandingAttempt(id string) int {
	return p.postLandingAttemptFor(id, p.nextAttempt(id))
}

func (p *planner) postLandingAttemptFor(id string, attempt int) int {
	if attempt <= 0 {
		return 0
	}
	landed := p.landedAttempts[id]
	if landed <= 0 {
		return attempt
	}
	if attempt <= landed {
		return 1
	}
	return attempt - landed
}

func readLandedAttemptsForItems(r *store.Reader, itemIDs []string) (map[string]int, error) {
	out := map[string]int{}
	if len(itemIDs) == 0 {
		return out, nil
	}
	want := make(map[string]bool, len(itemIDs))
	for _, id := range itemIDs {
		want[id] = true
	}
	rows, err := r.Query(`SELECT seq, COALESCE(NULLIF(json_extract(payload, '$.item_id'), ''), CASE WHEN object_type = 'item' THEN object_id ELSE '' END), COALESCE(json_extract(payload, '$.run_id'), '') FROM events WHERE kind = 'land.landing' AND json_valid(payload) AND json_extract(payload, '$.result') = 'landed' ORDER BY seq DESC`)
	if err != nil {
		return nil, err
	}
	type landedRef struct {
		seq   int64
		runID string
	}
	latest := map[string]landedRef{}
	for rows.Next() {
		var seq int64
		var itemID, runID string
		if err := rows.Scan(&seq, &itemID, &runID); err != nil {
			rows.Close()
			return nil, err
		}
		if itemID == "" || !want[itemID] {
			continue
		}
		if _, seen := latest[itemID]; !seen {
			latest[itemID] = landedRef{seq: seq, runID: runID}
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	for itemID, ref := range latest {
		if n := attemptFromRunID(itemID, ref.runID); n > 0 {
			out[itemID] = n
			continue
		}
		var allocAttempt int
		if err := r.QueryRow(`SELECT COALESCE(MAX(CAST(json_extract(payload, '$.attempt') AS INTEGER)), 0) FROM events WHERE kind = ? AND json_valid(payload) AND json_extract(payload, '$.item_id') = ? AND seq < ?`, run.AllocateKind, itemID, ref.seq).Scan(&allocAttempt); err != nil {
			return nil, err
		}
		if allocAttempt > 0 {
			out[itemID] = allocAttempt
		} else {
			out[itemID] = 1
		}
	}
	return out, nil
}

// readAttemptInputs is shared with the shadow seed so it cannot reuse an ordinal
// the legacy planner already considers spent.
func readAttemptInputs(r *store.Reader, hasNodes bool, id string, priors []priorRun, byRun map[string]*pendingWork) (int, int, error) {
	var count int
	if hasNodes {
		// Claiming a node writes node_runs before a run exists. Neither a
		// claim nor its supersession is evidence that an attempt ran.
		if err := r.QueryRow(`SELECT COALESCE(MAX(n.attempt),0) FROM node_runs n
 JOIN runs r ON r.run_id=n.run_id AND r.item_id=n.item_id WHERE n.item_id=?`, id).Scan(&count); err != nil {
			return 0, 0, readFailure(err)
		}
	}
	ids, err := readRunIDs(r, id)
	if err != nil {
		return 0, 0, readFailure(err)
	}
	next, nodeCount := computeAttemptInputs(id, count, priors, ids, byRun)
	return next, nodeCount, nil
}

func computeAttemptInputs(id string, count int, priors []priorRun, ids []string, byRun map[string]*pendingWork) (int, int) {
	// A run that is not a node run (a design run for a block conflict is named
	// run-<item>-a<N>) still holds its ordinal, so the next attempt is past it.
	maxAttempt := count
	for _, prior := range priors {
		if n := attemptFromRunID(id, prior.RunID); n > maxAttempt {
			maxAttempt = n
		}
	}
	for _, runID := range ids {
		// Judged non-node runs can be absent from priors. Also, an inline
		// landing repair's ID encodes its parent's attempt, not the ordinal
		// its dispatch and settlement used. Read that ordinal from its handoff.
		if n := attemptFromRunID(id, runID); n > maxAttempt {
			maxAttempt = n
		}
		if work := byRun[runID]; work != nil && work.Decision.Attempt > maxAttempt {
			maxAttempt = work.Decision.Attempt
		}
	}
	next := maxAttempt + 1
	if count == 0 && len(priors)+1 > next {
		// With no node runs the count of prior runs is the ordinal, as it always was;
		// a run id ordinal can only move it further.
		next = len(priors) + 1
	}
	return next, count
}

func readAllRunIDs(r *store.Reader) (map[string][]string, error) {
	rows, err := r.Query(`SELECT item_id, run_id FROM runs WHERE item_id IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var itemID, runID string
		if err := rows.Scan(&itemID, &runID); err != nil {
			return nil, err
		}
		out[itemID] = append(out[itemID], runID)
	}
	return out, rows.Err()
}

func readAllRunIDsForItems(r *store.Reader, itemIDs []string) (map[string][]string, error) {
	out := map[string][]string{}
	if len(itemIDs) == 0 {
		return out, nil
	}
	const chunk = 400
	for start := 0; start < len(itemIDs); start += chunk {
		end := start + chunk
		if end > len(itemIDs) {
			end = len(itemIDs)
		}
		batch := itemIDs[start:end]
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		rows, err := r.Query(`SELECT item_id, run_id FROM runs WHERE item_id IN (`+placeholders+`)`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var itemID, runID string
			if err := rows.Scan(&itemID, &runID); err != nil {
				rows.Close()
				return nil, err
			}
			out[itemID] = append(out[itemID], runID)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return out, nil
}

func readFinishedRunCountsForItems(r *store.Reader, itemIDs []string) (map[string][]string, map[string]int, error) {
	runIDs := map[string][]string{}
	terminalCounts := map[string]int{}
	if len(itemIDs) == 0 {
		return runIDs, terminalCounts, nil
	}
	const chunk = 400
	for start := 0; start < len(itemIDs); start += chunk {
		end := start + chunk
		if end > len(itemIDs) {
			end = len(itemIDs)
		}
		batch := itemIDs[start:end]
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		rows, err := r.Query(`SELECT item_id, run_id, state FROM runs WHERE item_id IN (`+placeholders+`)`, args...)
		if err != nil {
			return nil, nil, err
		}
		for rows.Next() {
			var itemID, runID, state string
			if err := rows.Scan(&itemID, &runID, &state); err != nil {
				rows.Close()
				return nil, nil, err
			}
			runIDs[itemID] = append(runIDs[itemID], runID)
			if terminalRunStates[state] {
				terminalCounts[itemID]++
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, nil, err
		}
		rows.Close()
	}
	return runIDs, terminalCounts, nil
}

func readOpenRunIDs(r *store.Reader, itemIDs []string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	add := func(id string) {
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	if len(itemIDs) > 0 {
		const chunk = 400
		for start := 0; start < len(itemIDs); start += chunk {
			end := start + chunk
			if end > len(itemIDs) {
				end = len(itemIDs)
			}
			batch := itemIDs[start:end]
			args := make([]any, len(batch))
			for i, id := range batch {
				args[i] = id
			}
			placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
			rows, err := r.Query(`SELECT run_id FROM runs WHERE item_id IN (`+placeholders+`)`, args...)
			if err != nil {
				return nil, err
			}
			for rows.Next() {
				var id string
				if err := rows.Scan(&id); err != nil {
					rows.Close()
					return nil, err
				}
				add(id)
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return nil, err
			}
			rows.Close()

			dRows, err := r.Query(`SELECT run_id FROM dispatches WHERE item_id IN (`+placeholders+`) AND run_id IS NOT NULL AND run_id != ''`, args...)
			if err != nil && !strings.Contains(err.Error(), "no such table: dispatches") {
				return nil, err
			}
			if err == nil {
				for dRows.Next() {
					var id string
					if err := dRows.Scan(&id); err != nil {
						dRows.Close()
						return nil, err
					}
					add(id)
				}
				if err := dRows.Err(); err != nil {
					dRows.Close()
					return nil, err
				}
				dRows.Close()
			}

			for _, evKind := range []string{dispatchStartedKind, nodeAdvancedKind, graphChangedKind} {
				sArgs := make([]any, 0, 1+len(batch))
				sArgs = append(sArgs, evKind)
				sArgs = append(sArgs, args...)
				sRows, err := r.Query(`SELECT object_id FROM events WHERE kind=? AND json_valid(payload) AND json_extract(payload,'$.decision.item_id') IN (`+placeholders+`)`, sArgs...)
				if err != nil {
					return nil, err
				}
				for sRows.Next() {
					var id sql.NullString
					if err := sRows.Scan(&id); err != nil {
						sRows.Close()
						return nil, err
					}
					if id.Valid {
						add(id.String)
					}
				}
				if err := sRows.Err(); err != nil {
					sRows.Close()
					return nil, err
				}
				sRows.Close()
			}

			// Judge refusals and judge requests are recorded on the judge run's object_id,
			// which may not appear in runs, dispatches, or dispatch.started.
			for _, evKind := range []string{RefusalKind, judgeRequestKind} {
				jArgs := make([]any, 0, 1+len(batch))
				jArgs = append(jArgs, evKind)
				jArgs = append(jArgs, args...)
				jRows, err := r.Query(`SELECT object_id FROM events WHERE kind=? AND object_type='run' AND json_valid(payload) AND json_extract(payload,'$.item_id') IN (`+placeholders+`)`, jArgs...)
				if err != nil {
					return nil, err
				}
				for jRows.Next() {
					var id sql.NullString
					if err := jRows.Scan(&id); err != nil {
						jRows.Close()
						return nil, err
					}
					if id.Valid {
						add(id.String)
					}
				}
				if err := jRows.Err(); err != nil {
					jRows.Close()
					return nil, err
				}
				jRows.Close()
			}
		}
	}
	lRows, err := r.Query(`SELECT run_id FROM lanes WHERE run_id IS NOT NULL AND run_id != ''`)
	if err != nil && !strings.Contains(err.Error(), "no such table: lanes") {
		return nil, err
	}
	if err == nil {
		for lRows.Next() {
			var id string
			if err := lRows.Scan(&id); err != nil {
				lRows.Close()
				return nil, err
			}
			add(id)
		}
		if err := lRows.Err(); err != nil {
			lRows.Close()
			return nil, err
		}
		lRows.Close()
	}
	if len(out) > 0 {
		baseRunIDs := append([]string(nil), out...)
		const chunk = 400
		for start := 0; start < len(baseRunIDs); start += chunk {
			end := start + chunk
			if end > len(baseRunIDs) {
				end = len(baseRunIDs)
			}
			batch := baseRunIDs[start:end]
			placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
			for _, evKind := range []string{RefusalKind, judgeRequestKind} {
				wArgs := make([]any, 0, 1+len(batch))
				wArgs = append(wArgs, evKind)
				for _, id := range batch {
					wArgs = append(wArgs, id)
				}
				wRows, err := r.Query(`SELECT object_id FROM events WHERE kind=? AND object_type='run' AND json_valid(payload) AND json_extract(payload,'$.writer_run_id') IN (`+placeholders+`)`, wArgs...)
				if err != nil {
					return nil, err
				}
				for wRows.Next() {
					var id sql.NullString
					if err := wRows.Scan(&id); err != nil {
						wRows.Close()
						return nil, err
					}
					if id.Valid {
						add(id.String)
					}
				}
				if err := wRows.Err(); err != nil {
					wRows.Close()
					return nil, err
				}
				wRows.Close()
			}
		}
	}
	return out, nil
}
func readNodeAttemptMaxes(r *store.Reader) (map[string]int, error) {
	rows, err := r.Query(`SELECT n.item_id, MAX(n.attempt) FROM node_runs n
 JOIN runs r ON r.run_id=n.run_id AND r.item_id=n.item_id GROUP BY n.item_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var itemID string
		var maxAttempt int
		if err := rows.Scan(&itemID, &maxAttempt); err != nil {
			return nil, err
		}
		out[itemID] = maxAttempt
	}
	return out, rows.Err()
}

func readNodeAttemptMaxesForItems(r *store.Reader, itemIDs []string) (map[string]int, error) {
	out := map[string]int{}
	if len(itemIDs) == 0 {
		return out, nil
	}
	const chunk = 400
	for start := 0; start < len(itemIDs); start += chunk {
		end := start + chunk
		if end > len(itemIDs) {
			end = len(itemIDs)
		}
		batch := itemIDs[start:end]
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		rows, err := r.Query(`SELECT n.item_id, MAX(n.attempt) FROM node_runs n
 JOIN runs r ON r.run_id=n.run_id AND r.item_id=n.item_id
 WHERE n.item_id IN (`+placeholders+`) GROUP BY n.item_id`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var itemID string
			var maxAttempt int
			if err := rows.Scan(&itemID, &maxAttempt); err != nil {
				rows.Close()
				return nil, err
			}
			out[itemID] = maxAttempt
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return out, nil
}

func (p *planner) inputDecision(runID string) Decision {
	if runID == "" {
		return Decision{}
	}
	if d, ok := p.inputDecisions[runID]; ok {
		return d
	}
	if (p.inputDecisionReader == nil && p.readTx == nil) || p.inputDecisionsLoaded[runID] {
		return Decision{}
	}
	if p.inputDecisionsLoaded == nil {
		p.inputDecisionsLoaded = map[string]bool{}
	}
	p.inputDecisionsLoaded[runID] = true
	var payload []byte
	if err := p.withReader(func(r *store.Reader) error {
		return r.QueryRow(`SELECT payload FROM events WHERE object_id = ? AND +kind = ? ORDER BY seq DESC LIMIT 1`, runID, inputRecordedKind).Scan(&payload)
	}); err != nil {
		return Decision{}
	}
	var d Decision
	if json.Unmarshal(payload, &d) == nil {
		if p.inputDecisions == nil {
			p.inputDecisions = map[string]Decision{}
		}
		p.inputDecisions[runID] = d
		return d
	}
	return Decision{}
}

// readRunIDs answers every run id the store holds for one item.
func readRunIDs(r *store.Reader, itemID string) ([]string, error) {
	rows, err := r.Query(`SELECT run_id FROM runs WHERE item_id = ?`, itemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// readRequestIDs answers the ids of filed requests, which have no item block.
func readRequestIDs(r *store.Reader) (map[string]bool, error) {
	out := map[string]bool{}
	rows, err := r.Query(`SELECT item_id FROM request_words`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

func readRequestIDsForItems(r *store.Reader, itemIDs []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(itemIDs) == 0 {
		return out, nil
	}
	const chunk = 400
	for start := 0; start < len(itemIDs); start += chunk {
		end := start + chunk
		if end > len(itemIDs) {
			end = len(itemIDs)
		}
		batch := itemIDs[start:end]
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		rows, err := r.Query(`SELECT item_id FROM request_words WHERE item_id IN (`+placeholders+`)`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, err
			}
			out[id] = true
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return out, nil
}
func attemptForInterruption(priors []priorRun) attempt {
	return attempt{backend: priors[len(priors)-1].Backend}
}

func (p *planner) attempt(row itemRow) attempt {
	var a attempt
	if p.policy == nil {
		return a
	}
	priors := p.priors[row.ItemID]
	if len(priors) == 0 || priors[len(priors)-1].Class != AttemptInfrastructure {
		a.backend = p.firstBackend(row)
		return a
	}
	prior := priors[len(priors)-1]
	a.backend, a.failedRun = prior.Backend, prior.RunID
	a.infrastructureFailure = true
	a.quotaRoute = !prior.BackendFailure
	return a
}

// attempt is one item's next dispatch as its run history resolves it.
type attempt struct {
	// backend is the name the request's backend field carries.
	backend string
	// Infrastructure settlement pins the backend and waits on recorded availability.
	infrastructureFailure bool
	// Non-closing infrastructure classifications retain their quota admission path.
	quotaRoute bool
	failedRun  string
}

func policyHasBackend(policy *Policy, backend string) bool {
	_, ok := policy.Backends[backend]
	return ok
}

func backendMissingReason(seat, backend string) string {
	if seat == "" {
		return fmt.Sprintf("%s: backend %s is not in the policy", ReasonBackendMissing, backend)
	}
	return fmt.Sprintf("%s: seat %s needs backend %s, which is not in the policy", ReasonBackendMissing, seat, backend)
}

// checkOverrides refuses a policy whose override map names an item the store does not
// hold. It is the half of the override check that needs the item set; Policy.Check refuses
// the half that does not (an unknown backend name).
func checkOverrides(policy *Policy, items map[string]string) error {
	if policy == nil {
		return nil
	}
	for itemID := range policy.Overrides {
		if _, ok := items[itemID]; !ok {
			return Usagef("the policy overrides item %q, which the store does not hold: a stale override is refused rather than ignored", itemID)
		}
	}
	return nil
}

// stamp is the tick's clock in the compact form the derived ids carry, so a decision and
// the run it requests are traceable to the tick that made them.
func stamp(at time.Time) string { return at.UTC().Format("20060102T150405Z") }

// decisionEnvelope wraps a decision in design §5.1's envelope. The subject is the item,
// so a reader of the record stream can find the decisions about one item without
// decoding every payload.
func decisionEnvelope(decision Decision, at time.Time) (record.Envelope, error) {
	body, err := json.Marshal(decision)
	if err != nil {
		return record.Envelope{}, Internalf("encoding the decision for %q: %v", decision.ItemID, err)
	}
	return record.Envelope{
		RecordVersion: record.SupportedVersion,
		Kind:          DecisionKind,
		ID:            decision.DecisionID,
		Producer:      record.Producer{System: record.System, Utility: Utility, Version: Version},
		CreatedAt:     at,
		Subject:       &record.Subject{Kind: "item", ID: decision.ItemID},
		Payload:       body,
	}, nil
}

// readItems answers every item in the store in the queue's order, which is the order this
// face decides in: ranked items first, by rank, and unranked items last in item_id order —
// the tiebreak that keeps two ticks over one store comparable files, and the rule an
// unranked store keeps from before rank existed.
//
// The rank is the sparse lexical token the capacity queue carries (QUEUE_RANK_DIGITS in
// pi-subagents' src/runs/background/queue-rank.ts): a plain string over lowercase letters
// and digits, which item's RankAlphabet admits and refuses anything else from, so the
// column's BINARY collation and the queue's code-unit comparison put every rank in the same
// place. Its sparseness is the point — a rank may be any length, so a value between two
// existing ones is inserted without renumbering either (`a`, then `am` between `a` and `b`).
//
// The first sort key is the unranked test rather than the rank itself, so an empty rank is
// its own class instead of a token at the start of the alphabet: an unranked item sorts
// after every ranked one whatever its token, and item_id keeps the order total among the
// unranked. Both halves are the query's because both are comparisons on the rows it reads.
const queueOrderSQL = `ORDER BY CASE WHEN item_id LIKE 'fixer-main-%' THEN 0 WHEN item_id LIKE 'item-comments-%' THEN 1 WHEN item_id LIKE 'rewrite-item-%' THEN 2 ELSE 3 END,
		  CASE WHEN item_id LIKE 'item-comments-%' THEN rowid ELSE 0 END,
		  COALESCE(rank, '') = '', COALESCE(rank, ''), item_id`

func itemSelect(r *store.Reader) (string, error) {
	dueCols := "NULL, NULL"
	findingCol := "0"
	kindCol := "''"
	intakeSourceCol := "''"
	if r != nil {
		var hasSchedule bool
		if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('items') WHERE name = 'due_at')`).Scan(&hasSchedule); err != nil {
			return "", readFailure(err)
		}
		if hasSchedule {
			dueCols = "due_at, recur_interval_ms"
		}
		var hasFinding bool
		if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('items') WHERE name = 'finding')`).Scan(&hasFinding); err != nil {
			return "", readFailure(err)
		}
		if hasFinding {
			findingCol = "COALESCE(finding, '') != ''"
		}
		hasKind, err := hasItemsKindColumn(r)
		if err != nil {
			return "", readFailure(err)
		}
		if hasKind {
			kindCol = "COALESCE(kind, '')"
		}
		hasIntakeSource, err := hasItemsColumn(r, "intake_source")
		if err != nil {
			return "", readFailure(err)
		}
		if hasIntakeSource {
			intakeSourceCol = "COALESCE(intake_source, '')"
		}
	}
	return `SELECT item_id, ` + kindCol + `, ` + intakeSourceCol + `, COALESCE(title, ''), state, COALESCE(rank, ''), COALESCE(allowed_paths, ''), COALESCE(design_doc, ''),
	        COALESCE(seat, ''), COALESCE(workflow, ''), COALESCE(judge_mode, ''), COALESCE(express, 0), COALESCE(exclusive, 0), COALESCE(workflow_args, ''), COALESCE(body_ref, ''), ` + dueCols + `, ` + findingCol + ` FROM items `, nil
}

func scanItemRow(scanner interface{ Scan(...any) error }) (itemRow, error) {
	var row itemRow
	var allowed, args string
	var dueAt, recurIntervalMs sql.NullInt64
	if err := scanner.Scan(&row.ItemID, &row.Kind, &row.IntakeSource, &row.Title, &row.State, &row.Rank, &allowed, &row.DesignDoc, &row.Seat, &row.Workflow, &row.JudgeMode, &row.Express, &row.Exclusive, &args, &row.BodyRef, &dueAt, &recurIntervalMs, &row.HasFinding); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return itemRow{}, err
		}
		return itemRow{}, readFailure(err)
	}
	if dueAt.Valid {
		v := dueAt.Int64
		row.DueAt = &v
	}
	if recurIntervalMs.Valid {
		v := recurIntervalMs.Int64
		row.RecurIntervalMs = &v
	}
	if args != "" {
		if err := json.Unmarshal([]byte(args), &row.WorkflowArgs); err != nil {
			return itemRow{}, Internalf("reading item %s's workflow_args %q: %v", row.ItemID, args, err)
		}
	}
	var err error
	if row.Allowed, err = decodeFence(allowed); err != nil {
		return itemRow{}, err
	}
	row.StoredExpress = row.Express
	row.Express = !itemIsComment(row.ItemID) && (row.Express || strings.HasPrefix(row.ItemID, "item-idea-") || IsRemoteSyncItem(row.ItemID))
	return row, nil
}

func applyKindDefaults(row *itemRow, def definition.Definition) {
	if len(def.Kinds) == 0 {
		return
	}
	lc, ok := def.LifecycleFor(row.Kind)
	if !ok {
		return
	}
	row.Express = !itemIsComment(row.ItemID) && (row.StoredExpress || lc.Express || IsRemoteSyncItem(row.ItemID))
	if row.Seat == "" && lc.DefaultSeat != "" {
		row.Seat = lc.DefaultSeat
	}
	row.KindDefaultWorkflow = lc.DefaultWorkflow
}

func readItems(r *store.Reader) ([]itemRow, error) {
	deliveries, err := readDeliveries(r)
	if err != nil {
		return nil, readFailure(err)
	}
	owed, err := ownercriteria.ReadOwnerCriteria(r)
	if err != nil {
		return nil, readFailure(err)
	}
	waits, err := item.ReadQuestionWaits(r)
	if err != nil {
		return nil, readFailure(err)
	}
	fixerPackages, err := readFixerPackages(r)
	if err != nil {
		return nil, readFailure(err)
	}
	query, err := itemSelect(r)
	if err != nil {
		return nil, err
	}
	rows, err := r.Query(query + queueOrderSQL)
	if err != nil {
		return nil, readFailure(err)
	}
	defer rows.Close()
	def, err := definition.ForReader(r)
	if err != nil {
		return nil, readFailure(err)
	}
	items := []itemRow{}
	for rows.Next() {
		row, err := scanItemRow(rows)
		if err != nil {
			return nil, err
		}
		applyKindDefaults(&row, def.Parsed)
		row.OwnerOwed = owed[row.ItemID]
		row.Delivery = deliveries[row.ItemID]
		row.FixerPackages = fixerPackages[row.ItemID]
		if w, ok := waits[row.ItemID]; ok {
			row.QuestionWaits = &w
		}
		items = append(items, row)
	}
	return items, nil
}

func readFixerPackages(r *store.Reader) (map[string][]string, error) {
	out := map[string][]string{}
	if r == nil {
		return out, nil
	}
	rows, err := r.Query(`SELECT item_id, text FROM item_criteria WHERE criterion_id='trunk-green' AND (item_id LIKE 'fixer-main-%' OR item_id LIKE 'repair-disabled-%')`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, text string
		if err := rows.Scan(&id, &text); err != nil {
			return nil, err
		}
		if pkgs := fixer.FixerTargetPackages(text); len(pkgs) > 0 {
			out[id] = pkgs
		}
	}
	return out, rows.Err()
}

func dispatchClass(row itemRow) int {
	switch {
	case IsTrunkFixer(row.ItemID):
		return dispatchorder.ClassFixer
	case itemIsComment(row.ItemID):
		return dispatchorder.ClassComment
	case strings.HasPrefix(row.ItemID, "rewrite-item-"):
		return dispatchorder.ClassRewrite
	case row.Express:
		return dispatchorder.ClassExpress
	default:
		return dispatchorder.ClassOrdinary
	}
}

func readyStepRank(work *pendingWork, finished bool) int {
	if finished || work == nil || work.Done || work.BoundaryFailed || !work.Ready {
		return dispatchorder.StepUnstarted
	}
	d := work.Decision
	if len(d.Parallel) == 0 && d.Workflow != nil && d.NodeIndex >= 0 && d.NodeIndex < len(d.Workflow.Stages) {
		if evaluatorNode(d) || d.Workflow.Stages[d.NodeIndex].ID == "verify" {
			return dispatchorder.StepVerify
		}
	}
	return dispatchorder.StepWork
}

func dispatchItemForRow(row itemRow, work *pendingWork, finished, conflictReturn bool) dispatchorder.Item {
	return dispatchorder.Item{
		ID:             row.ItemID,
		Class:          dispatchClass(row),
		Express:        row.Express,
		Finished:       finished,
		ConflictReturn: conflictReturn,
		ReadyStep:      readyStepRank(work, finished),
	}
}

// promoteBlockers returns items in dispatch order: each item blocking unfinished items,
// through blocked_by edges or item:<id> waits, sits ahead of its waiters and holds their
// express standing while the wait lasts. Stored rank and express are not written.
func promoteBlockers(r *store.Reader, items []itemRow, edges map[string][]itemEdge, def definition.Definition) ([]itemRow, error) {
	return promoteBlockersWithWorks(r, items, edges, nil, def)
}

func promoteBlockersWithWorks(r *store.Reader, items []itemRow, edges map[string][]itemEdge, works map[string]*pendingWork, def definition.Definition) ([]itemRow, error) {
	in := make([]dispatchorder.Item, len(items))
	waits := map[string][]string{}
	for i, row := range items {
		finished := lifecycleFor(def, row.Kind).IsFinished(row.State)
		conflictReturn := false
		if !finished && !row.Express && r != nil {
			var err error
			conflictReturn, err = hasConflictReturnEvidence(r, row.ItemID)
			if err != nil {
				return nil, readFailure(err)
			}
		}
		var work *pendingWork
		if works != nil {
			work = works[row.ItemID]
		}
		in[i] = dispatchItemForRow(row, work, finished, conflictReturn)
		for _, e := range edges[row.ItemID] {
			if e.Kind == item.EdgeKindBlockedBy {
				waits[row.ItemID] = append(waits[row.ItemID], e.Target)
			}
		}
		if row.State == lifecycleFor(def, row.Kind).Blocked {
			waiting, _, err := item.ReadWaitingOn(r, row.ItemID)
			if err != nil {
				return nil, readFailure(err)
			}
			if waiting != nil {
				if dep, ok := strings.CutPrefix(waiting.Waiter, "item:"); ok {
					waits[row.ItemID] = append(waits[row.ItemID], dep)
				}
			}
		}
	}
	res := dispatchorder.Promote(in, waits)
	byID := make(map[string]itemRow, len(items))
	for _, row := range items {
		byID[row.ItemID] = row
	}
	out := make([]itemRow, 0, len(items))
	for _, id := range res.Order {
		row := byID[id]
		row.Express = res.Express[id]
		out = append(out, row)
	}
	return out, nil
}

func hasConflictReturnEvidence(r *store.Reader, itemID string) (bool, error) {
	var runID, runState string
	err := r.QueryRow(`SELECT run_id, COALESCE(state, '') FROM runs WHERE item_id = ? ORDER BY rowid DESC LIMIT 1`, itemID).Scan(&runID, &runState)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if runID != "" {
		var conflictRefusal int
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE kind = ? AND object_type = 'run' AND object_id = ? AND json_extract(payload, '$.step') = ?)`, RefusalKind, runID, RefusalConflict).Scan(&conflictRefusal); err != nil {
			return false, err
		}
		if conflictRefusal != 0 {
			return true, nil
		}
	}
	return false, nil
}

func overrideIDs(policy *Policy) []string {
	if policy == nil || len(policy.Overrides) == 0 {
		return nil
	}
	ids := make([]string, 0, len(policy.Overrides))
	for id := range policy.Overrides {
		if id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

func readOpenItems(r *store.Reader, def definition.Definition, extraIDs ...string) ([]itemRow, error) {
	query, err := itemSelect(r)
	if err != nil {
		return nil, err
	}
	var whereParts []string
	var args []any
	allFinished := def.AllFinished()
	if len(allFinished) > 0 {
		whereParts = append(whereParts, `state NOT IN (`+strings.TrimSuffix(strings.Repeat("?,", len(allFinished)), ",")+`)`)
		for _, s := range allFinished {
			args = append(args, s)
		}
	}
	seenExtra := map[string]bool{}
	var cleanExtra []string
	for _, id := range extraIDs {
		if id != "" && !seenExtra[id] {
			seenExtra[id] = true
			cleanExtra = append(cleanExtra, id)
		}
	}
	whereSQL := ""
	if len(whereParts) > 0 {
		if len(cleanExtra) > 0 {
			whereSQL = `WHERE (` + strings.Join(whereParts, " AND ") + ` OR item_id IN (` + strings.TrimSuffix(strings.Repeat("?,", len(cleanExtra)), ",") + `)) `
			for _, id := range cleanExtra {
				args = append(args, id)
			}
		} else {
			whereSQL = `WHERE ` + strings.Join(whereParts, " AND ") + ` `
		}
	}
	rows, err := r.Query(query+whereSQL+queueOrderSQL, args...)
	if err != nil {
		return nil, readFailure(err)
	}
	defer rows.Close()
	declaredDef, err := definition.ForReader(r)
	if err != nil {
		return nil, readFailure(err)
	}
	items := []itemRow{}
	var itemIDs []string
	for rows.Next() {
		row, err := scanItemRow(rows)
		if err != nil {
			return nil, err
		}
		applyKindDefaults(&row, declaredDef.Parsed)
		items = append(items, row)
		itemIDs = append(itemIDs, row.ItemID)
	}
	if err := rows.Err(); err != nil {
		return nil, readFailure(err)
	}
	if len(itemIDs) == 0 {
		return items, nil
	}
	deliveries, err := readDeliveriesForItems(r, itemIDs)
	if err != nil {
		return nil, readFailure(err)
	}
	owed, err := ownercriteria.ReadOwnerCriteriaForItems(r, itemIDs)
	if err != nil {
		return nil, readFailure(err)
	}
	waits, err := item.ReadQuestionWaits(r)
	if err != nil {
		return nil, readFailure(err)
	}
	fixerPackages, err := readFixerPackages(r)
	if err != nil {
		return nil, readFailure(err)
	}
	for i := range items {
		items[i].OwnerOwed = owed[items[i].ItemID]
		items[i].Delivery = deliveries[items[i].ItemID]
		items[i].FixerPackages = fixerPackages[items[i].ItemID]
		if w, ok := waits[items[i].ItemID]; ok {
			items[i].QuestionWaits = &w
		}
	}
	return items, nil
}

func readMissingItemStates(r *store.Reader, states map[string]string, candidateIDs []string) error {
	return readMissingItemStatesAndFindings(r, states, nil, candidateIDs)
}

func readMissingItemStatesAndFindings(r *store.Reader, states map[string]string, findings map[string]bool, candidateIDs []string) error {
	var missing []string
	seen := map[string]bool{}
	for _, id := range candidateIDs {
		if id == "" || seen[id] {
			continue
		}
		if _, ok := states[id]; ok {
			continue
		}
		seen[id] = true
		missing = append(missing, id)
	}
	if len(missing) == 0 {
		return nil
	}
	findingCol := "0"
	if findings != nil {
		var hasFinding bool
		if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('items') WHERE name = 'finding')`).Scan(&hasFinding); err != nil {
			return readFailure(err)
		}
		if hasFinding {
			findingCol = "COALESCE(finding, '') != ''"
		}
	}
	const chunk = 400
	for start := 0; start < len(missing); start += chunk {
		end := start + chunk
		if end > len(missing) {
			end = len(missing)
		}
		batch := missing[start:end]
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		rows, err := r.Query(`SELECT item_id, state, `+findingCol+` FROM items WHERE item_id IN (`+placeholders+`)`, args...)
		if err != nil {
			return readFailure(err)
		}
		for rows.Next() {
			var id, state string
			var hasFinding bool
			if err := rows.Scan(&id, &state, &hasFinding); err != nil {
				rows.Close()
				return readFailure(err)
			}
			states[id] = state
			if findings != nil && hasFinding {
				findings[id] = true
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return readFailure(err)
		}
		rows.Close()
	}
	return nil
}

func readItemByID(r *store.Reader, id string) (itemRow, bool, error) {
	query, err := itemSelect(r)
	if err != nil {
		return itemRow{}, false, err
	}
	def, err := definition.ForReader(r)
	if err != nil {
		return itemRow{}, false, err
	}
	row, err := scanItemRow(r.QueryRow(query+`WHERE item_id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return itemRow{}, false, nil
	}
	if err != nil {
		return itemRow{}, false, err
	}
	applyKindDefaults(&row, def.Parsed)
	row.OwnerOwed, err = ownercriteria.ReadOwnerCriteriaForItem(r, id)
	if err != nil {
		return itemRow{}, false, readFailure(err)
	}
	row.Delivery, err = readDelivery(r, id)
	if err != nil {
		return itemRow{}, false, readFailure(err)
	}
	return row, true, nil
}

// decodeFence reads allowed_paths out of its column. The column is item's: a JSON list,
// empty when the item names none (item's encodeAllowedPaths), so the planner reads it the
// same way item's own decoder does. A malformed value is a defect in the store rather than
// a missing fence, so it is refused instead of read as one.
func decodeFence(stored string) ([]string, error) {
	if stored == "" {
		return nil, nil
	}
	var paths []string
	if err := json.Unmarshal([]byte(stored), &paths); err != nil {
		return nil, Internalf("reading an item's allowed_paths %q: %v", stored, err)
	}
	return paths, nil
}

// unmappedSeatHold checks the item's explicit seat before it can take a lane.
// It is computed from the active policy each pass, not stored as an item fault.
func unmappedSeatHold(policy *Policy, it itemRow, attempt int) (Decision, bool) {
	if policy == nil || it.Seat == "" || len(policy.SeatList(it.Seat)) != 0 {
		return Decision{}, false
	}
	detail := fmt.Sprintf("seat %q is not mapped; %s", it.Seat, policy.SeatDeclaration())
	d := Decision{ItemID: it.ItemID, Seat: it.Seat, Action: ActionHold, From: "held", Attempt: attempt,
		Reason: ReasonSeatUnmapped + ": " + detail}
	identifyDecision(&d)
	return d, true
}

const edgeKindReplaces = "replaces"

type itemEdge struct {
	Target string
	Kind   string
}

func buildReplacesMap(edges map[string][]itemEdge) map[string]string {
	replaces := map[string]string{}
	for itemID, itemEdges := range edges {
		for _, e := range itemEdges {
			if e.Kind == edgeKindReplaces && e.Target != "" {
				if existing, ok := replaces[e.Target]; !ok || itemID > existing {
					replaces[e.Target] = itemID
				}
			}
		}
	}
	return replaces
}

func readReplacesMap(r *store.Reader) (map[string]string, error) {
	hasEdges, err := tableExists(r, "item_edges")
	if err != nil || !hasEdges {
		return nil, err
	}
	var hasKind bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('item_edges') WHERE name = 'kind')`).Scan(&hasKind); err != nil {
		return nil, readFailure(err)
	}
	if !hasKind {
		return nil, nil
	}
	rows, err := r.Query(`SELECT item_id, blocked_by FROM item_edges WHERE kind = ? ORDER BY item_id ASC`, edgeKindReplaces)
	if err != nil {
		return nil, readFailure(err)
	}
	defer rows.Close()
	replaces := map[string]string{}
	for rows.Next() {
		var itemID, target string
		if err := rows.Scan(&itemID, &target); err != nil {
			return nil, readFailure(err)
		}
		if target != "" {
			replaces[target] = itemID
		}
	}
	if err := rows.Err(); err != nil {
		return nil, readFailure(err)
	}
	return replaces, nil
}

func resolveReplacedTarget(def definition.Definition, states map[string]string, findings map[string]bool, replaces map[string]string, target string) string {
	if len(replaces) == 0 {
		return target
	}
	cur := target
	visited := map[string]bool{cur: true}
	for {
		state, found := states[cur]
		if !found || !closedState(def, state) || edgeSatisfied(def, item.EdgeKindBlockedBy, state, findings[cur]) {
			return cur
		}
		next, ok := replaces[cur]
		if !ok || next == "" || visited[next] {
			return cur
		}
		visited[next] = true
		cur = next
	}
}

func resolveReplacedEdges(def definition.Definition, states map[string]string, findings map[string]bool, replaces map[string]string, edges map[string][]itemEdge) map[string][]itemEdge {
	if len(replaces) == 0 {
		return edges
	}
	out := make(map[string][]itemEdge, len(edges))
	for id, blockers := range edges {
		resolved := make([]itemEdge, len(blockers))
		for i, e := range blockers {
			if e.Kind != edgeKindReplaces {
				e.Target = resolveReplacedTarget(def, states, findings, replaces, e.Target)
			}
			resolved[i] = e
		}
		out[id] = resolved
	}
	return out
}

// readEdges answers every scheduling edge in the store, keyed by the dependent item.
func readEdges(r *store.Reader) (map[string][]itemEdge, error) {
	query := `SELECT item_id, blocked_by, COALESCE(NULLIF(kind, ''), '` + item.EdgeKindBlockedBy + `') FROM item_edges WHERE COALESCE(NULLIF(kind, ''), '` + item.EdgeKindBlockedBy + `') != 'derived_from' ORDER BY item_id, blocked_by`
	rows, err := r.Query(query)
	if err != nil {
		return nil, readFailure(err)
	}
	defer rows.Close()
	edges := map[string][]itemEdge{}
	for rows.Next() {
		var itemID string
		var edge itemEdge
		if err := rows.Scan(&itemID, &edge.Target, &edge.Kind); err != nil {
			return nil, readFailure(err)
		}
		edges[itemID] = append(edges[itemID], edge)
	}
	if err := rows.Err(); err != nil {
		return nil, readFailure(err)
	}
	return edges, nil
}

func readEdgesForItems(r *store.Reader, itemIDs []string) (map[string][]itemEdge, error) {
	edges := map[string][]itemEdge{}
	if len(itemIDs) == 0 {
		return edges, nil
	}
	const chunk = 400
	for start := 0; start < len(itemIDs); start += chunk {
		end := start + chunk
		if end > len(itemIDs) {
			end = len(itemIDs)
		}
		batch := itemIDs[start:end]
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		query := `SELECT item_id, blocked_by, COALESCE(NULLIF(kind, ''), '` + item.EdgeKindBlockedBy + `') FROM item_edges WHERE item_id IN (` + placeholders + `) AND COALESCE(NULLIF(kind, ''), '` + item.EdgeKindBlockedBy + `') != 'derived_from' ORDER BY item_id, blocked_by`
		rows, err := r.Query(query, args...)
		if err != nil {
			return nil, readFailure(err)
		}
		for rows.Next() {
			var itemID string
			var edge itemEdge
			if err := rows.Scan(&itemID, &edge.Target, &edge.Kind); err != nil {
				rows.Close()
				return nil, readFailure(err)
			}
			edges[itemID] = append(edges[itemID], edge)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, readFailure(err)
		}
		rows.Close()
	}
	return edges, nil
}
func readItemEdges(r *store.Reader, itemID string) ([]itemEdge, error) {
	query := `SELECT blocked_by, COALESCE(NULLIF(kind, ''), '` + item.EdgeKindBlockedBy + `') FROM item_edges WHERE item_id = ? AND COALESCE(NULLIF(kind, ''), '` + item.EdgeKindBlockedBy + `') != 'derived_from' ORDER BY blocked_by`
	rows, err := r.Query(query, itemID)
	if err != nil {
		return nil, readFailure(err)
	}
	defer rows.Close()
	var edges []itemEdge
	for rows.Next() {
		var edge itemEdge
		if err := rows.Scan(&edge.Target, &edge.Kind); err != nil {
			return nil, readFailure(err)
		}
		edges = append(edges, edge)
	}
	if err := rows.Err(); err != nil {
		return nil, readFailure(err)
	}
	return edges, nil
}

// readLanes answers the lanes the store holds under a live lease, keyed by lane id, at
// the tick's clock. A lane the store does not hold has no lease, which is why the map is
// read rather than required to be complete.
//
// A lease at or before now has expired, and the lane is not held (design §5.5): the same
// rule `run`'s reaper acts on, read here because `plan` is a pure function that writes
// nothing and must answer about the lane it would find after the reap. `once` reaps
// before it plans for that reason, and the two cannot disagree about which lanes are
// expired because they compare the same column against the same clock.
func readLanes(r *store.Reader, now time.Time) (map[string]bool, error) {
	return readLanesWithRuns(r, now, nil)
}

func readLanesWithRuns(r *store.Reader, now time.Time, runs *map[string]string) (map[string]bool, error) {
	query := `SELECT lane_id, state, leased_until FROM lanes`
	if runs != nil {
		query = `SELECT lane_id, state, leased_until, run_id FROM lanes`
		*runs = map[string]string{}
	}
	rows, err := r.Query(query)
	if err != nil {
		return nil, readFailure(err)
	}
	defer rows.Close()
	held := map[string]bool{}
	for rows.Next() {
		var (
			laneID      string
			state       string
			leasedUntil sql.NullInt64
		)
		var runID sql.NullString
		dest := []any{&laneID, &state, &leasedUntil}
		if runs != nil {
			dest = append(dest, &runID)
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, readFailure(err)
		}
		// A leased lane with no expiry cannot be judged by the clock, so it is held: an
		// operator releases it by hand, which is the one answer that does not need a
		// clock.
		held[laneID] = state == LaneStateLeased && (!leasedUntil.Valid || leasedUntil.Int64 > now.UnixMilli())
		if runs != nil && held[laneID] {
			(*runs)[laneID] = runID.String
		}
	}
	if err := rows.Err(); err != nil {
		return nil, readFailure(err)
	}
	return held, nil
}

// LaneLease is one lane the store holds under a live lease at a tick's clock. A lease
// with no expiry is a different fact from a finite one: no clock will free it, so it is
// held until an operator releases the lane.
//
// It is the stop check's read and not the planner's: the planner only needs to know
// whether a lane is free, while the stop check needs to tell a lane waiting on the clock
// from a lane waiting on a person.
type LaneLease struct {
	LaneID      string
	RunID       string
	LeasedUntil *time.Time
}

// activeLeases answers the leases the store holds on the given lanes at now, in lane-id
// order so two reads over one store answer the same sequence. A lease at or before now is
// expired and not returned: the caller reads this after the reap, and a lease the reap
// left behind is one a clock can still free.
//
// Only the lanes the loop offers are read. A lane outside that list cannot make an item
// wait, so a lease on it is not a reason to hold the loop: releasing it would not let the
// loop dispatch anything it could not already dispatch.
func activeLeases(r *store.Reader, now time.Time, lanes []string) ([]LaneLease, error) {
	return activeLeasesExcept(r, now, lanes, "", "")
}

type rawLaneRow struct {
	laneID      string
	state       string
	runID       sql.NullString
	leasedUntil sql.NullInt64
}

func readRawLanes(r *store.Reader) ([]rawLaneRow, error) {
	rows, err := r.Query(`SELECT lane_id, state, run_id, leased_until FROM lanes ORDER BY lane_id`)
	if err != nil {
		return nil, readFailure(err)
	}
	defer rows.Close()
	var out []rawLaneRow
	for rows.Next() {
		var row rawLaneRow
		if err := rows.Scan(&row.laneID, &row.state, &row.runID, &row.leasedUntil); err != nil {
			return nil, readFailure(err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, readFailure(err)
	}
	return out, nil
}

func activeLeasesFromRows(raw []rawLaneRow, now time.Time, lanes []string, exceptLane, exceptRunID string) []LaneLease {
	offered := make(map[string]bool, len(lanes))
	for _, lane := range lanes {
		offered[lane] = true
	}
	leases := []LaneLease{}
	for _, row := range raw {
		if !offered[row.laneID] || row.state != LaneStateLeased {
			continue
		}
		if !row.leasedUntil.Valid {
			if exceptLane != "" && row.laneID == exceptLane && row.runID.Valid && row.runID.String == exceptRunID {
				continue
			}
			leases = append(leases, LaneLease{LaneID: row.laneID, RunID: row.runID.String})
			continue
		}
		until := time.UnixMilli(row.leasedUntil.Int64).UTC()
		if until.After(now) {
			leases = append(leases, LaneLease{LaneID: row.laneID, RunID: row.runID.String, LeasedUntil: &until})
		}
	}
	return leases
}

func activeLeasesExcept(r *store.Reader, now time.Time, lanes []string, exceptLane, exceptRunID string) ([]LaneLease, error) {
	rows, err := readRawLanes(r)
	if err != nil {
		return nil, err
	}
	return activeLeasesFromRows(rows, now, lanes, exceptLane, exceptRunID), nil
}

// runHistory is what the event log says about items' prior runs: whether an item's history
// is known at all, whether it has ever been in progress, and what the loop recorded about a
// run's outcome.
type runHistory struct {
	known     map[string]bool
	ranBefore map[string]bool
	// verdictsWithdrawnSeq tracks the latest VerdictsWithdrawnKind event seq per item.
	verdictsWithdrawnSeq map[string]int64
	// reopenedAfterRun is true when an item's verdicts were withdrawn (reopened) after its latest run allocation or terminal event seq.
	reopenedAfterRun map[string]bool
	// waitReleases binds the last fulfilled named wait to the run it answered.
	waitReleases map[string]string
	// judged is every run the gate answered a `gate.verdict` for. It is the evidence a
	// retry claim is checked against: a candidate refused at the fence exits 0 and was
	// judged by nobody, while a candidate the gate judged carries the event whether it
	// passed or failed.
	judged map[string]bool
	// refusals is every run a `drain.refusal` event names, keyed by run id, valued by the
	// step that refused it (`fence` or `no-op`). It is what tells a fence refusal and a
	// candidate with no commit apart from an ordinary answered run, whose own record says
	// neither.
	refusals map[string]string
	// Judge holds gate item progress without classifying its writer as failed.
	judgeHolds map[string]string
	// gateResults is every run the gate answered, keyed by run id, valued by the gate's own
	// `result` (`pass`, `fail`, `error`). `judged` says the gate ran; this says what it
	// said, which is the difference between a hold for a red gate and one for a land that
	// declined a passing candidate.
	gateResults map[string]string
	// endings is every refusal's own record, keyed by run id: its detail, its failing
	// checks and its evidence key. A returned ending is built from it.
	endings                map[string]refusalPayload
	obstacleCalls          map[string]*WorkerSession
	judgeWriters           map[string]string
	obstacleEndings        map[string]obstacles.Hold
	missingWorktreeSettled map[string]bool
	workflowReleased       map[string]bool
}

// readRunHistory reads the item-object events and answers, per item, whether its history
// is known and whether it has ever been in progress.
//
// Item-object state writes are recognized by the state in their payload, regardless of
// kind. Other evidence (including a wait release without a state) is folded by kind.
func readRunHistory(r *store.Reader) (runHistory, error) {
	events, err := r.EventsOfKind(0, GateVerdictKind, LegacyGateVerdictKind, RefusalKind, callOffered, obstacles.HeldKind, item.WaitReleasedKind, item.VerdictsWithdrawnKind, missingWorktreeSettledKind, workflowReleasedKind)
	if err != nil {
		return runHistory{}, readFailure(err)
	}
	history, err := foldRunHistoryEvents(r, events)
	if err != nil {
		return runHistory{}, err
	}
	if err := readItemStateHistory(r, &history); err != nil {
		return history, readFailure(err)
	}
	return history, nil
}

func readRunHistoryForItems(r *store.Reader, itemIDs, runIDs []string) (runHistory, error) {
	objectIDs := make([]string, 0, len(itemIDs)+len(runIDs))
	objectIDs = append(objectIDs, itemIDs...)
	objectIDs = append(objectIDs, runIDs...)
	events, err := r.EventsForObjects(0, objectIDs, GateVerdictKind, LegacyGateVerdictKind, RefusalKind, obstacles.HeldKind, item.WaitReleasedKind, item.VerdictsWithdrawnKind, missingWorktreeSettledKind, workflowReleasedKind)
	if err != nil {
		return runHistory{}, readFailure(err)
	}
	if len(runIDs) > 0 {
		const chunk = 400
		for start := 0; start < len(runIDs); start += chunk {
			end := start + chunk
			if end > len(runIDs) {
				end = len(runIDs)
			}
			batch := runIDs[start:end]
			args := make([]any, 0, len(batch)+1)
			args = append(args, callOffered)
			for _, id := range batch {
				args = append(args, id)
			}
			placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
			rows, err := r.Query(`SELECT seq, ts, kind, object_type, object_id, revision, payload FROM events WHERE kind=? AND json_valid(payload) AND json_extract(payload,'$.run_id') IN (`+placeholders+`) ORDER BY seq`, args...)
			if err != nil {
				return runHistory{}, readFailure(err)
			}
			for rows.Next() {
				var (
					seq        int64
					ts         int64
					kind       string
					objectType sql.NullString
					objectID   sql.NullString
					revision   sql.NullInt64
					payload    string
				)
				if err := rows.Scan(&seq, &ts, &kind, &objectType, &objectID, &revision, &payload); err != nil {
					rows.Close()
					return runHistory{}, readFailure(err)
				}
				e := event.Event{
					Seq:     seq,
					Kind:    kind,
					Payload: json.RawMessage(payload),
					At:      time.UnixMilli(ts).UTC(),
				}
				if objectType.Valid {
					e.ObjectType = objectType.String
				}
				if objectID.Valid {
					id := objectID.String
					e.ObjectID = &id
				}
				if revision.Valid {
					rev := revision.Int64
					e.Revision = &rev
				}
				events = append(events, e)
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return runHistory{}, readFailure(err)
			}
			rows.Close()
		}
	}
	history, err := foldRunHistoryEvents(r, events)
	if err != nil {
		return runHistory{}, err
	}
	if err := readItemStateHistoryForItems(r, itemIDs, &history); err != nil {
		return history, readFailure(err)
	}
	return history, nil
}

func foldRunHistoryEvents(r *store.Reader, events []event.Event) (runHistory, error) {
	history := runHistory{
		known: map[string]bool{}, ranBefore: map[string]bool{}, judged: map[string]bool{}, waitReleases: map[string]string{},
		verdictsWithdrawnSeq: map[string]int64{}, reopenedAfterRun: map[string]bool{},
		refusals: map[string]string{}, judgeHolds: map[string]string{}, gateResults: map[string]string{},
		endings: map[string]refusalPayload{}, obstacleCalls: map[string]*WorkerSession{}, judgeWriters: map[string]string{}, obstacleEndings: map[string]obstacles.Hold{},
		missingWorktreeSettled: map[string]bool{},
		workflowReleased:       map[string]bool{},
	}
	var obstacleRunIDs []string
	obstacleSeen := map[string]bool{}
	for _, e := range events {
		if e.Kind == callOffered && e.ObjectType == "call" {
			var call landingCall
			if err := json.Unmarshal(e.Payload, &call); err == nil && call.Tool == "obstacle" && call.RunID != "" && call.SessionID != "" {
				if !obstacleSeen[call.RunID] {
					obstacleSeen[call.RunID] = true
					obstacleRunIDs = append(obstacleRunIDs, call.RunID)
				}
				history.obstacleCalls[call.RunID] = &WorkerSession{
					RunID:     call.RunID,
					SessionID: call.SessionID,
					LaneDir:   filepath.Dir(call.RunLog),
					LaneID:    filepath.Base(filepath.Dir(call.RunLog)),
					BaseSHA:   call.Base,
					HeadSHA:   call.Base,
				}
			}
			continue
		}
		if e.Kind == obstacles.HeldKind {
			var h obstacles.Hold
			if err := json.Unmarshal(e.Payload, &h); err != nil {
				return history, err
			}
			if h.RunID != "" {
				history.obstacleEndings[h.RunID] = h
			}
		}
		if e.Kind == missingWorktreeSettledKind && e.ObjectType == "run" && e.ObjectID != nil {
			history.missingWorktreeSettled[*e.ObjectID] = true
			continue
		}
		if e.Kind == workflowReleasedKind && e.ObjectType == "run" && e.ObjectID != nil {
			history.workflowReleased[*e.ObjectID] = true
			continue
		}
		if (e.Kind == GateVerdictKind || e.Kind == LegacyGateVerdictKind) && e.ObjectType == "run" && e.ObjectID != nil {
			history.judged[*e.ObjectID] = true
			var payload struct {
				Result string `json:"result"`
			}
			if err := json.Unmarshal(e.Payload, &payload); err == nil && payload.Result != "" {
				history.gateResults[*e.ObjectID] = payload.Result
			}
			continue
		}
		if e.Kind == RefusalKind && e.ObjectType == "run" && e.ObjectID != nil {
			var payload struct {
				refusalPayload
				WriterRunID string `json:"writer_run_id"`
			}
			if err := json.Unmarshal(e.Payload, &payload); err == nil && payload.Step != "" && payload.Step != "judge-grant-absent" {
				history.refusals[*e.ObjectID] = payload.Step
				history.endings[*e.ObjectID] = payload.refusalPayload
				if payload.WriterRunID != "" {
					history.judgeWriters[*e.ObjectID] = payload.WriterRunID
					history.judgeHolds[payload.WriterRunID] = payload.Step
					if payload.WorkerSession != nil || payload.Evidence != "" {
						history.endings[payload.WriterRunID] = payload.refusalPayload
					}
				}
			}
			continue
		}
		if e.ObjectType != "item" || e.ObjectID == nil {
			continue
		}
		if e.Kind == item.WaitReleasedKind {
			var release struct {
				RunID string `json:"run_id"`
			}
			if err := json.Unmarshal(e.Payload, &release); err != nil {
				return history, readFailure(err)
			}
			history.waitReleases[*e.ObjectID] = release.RunID
			continue
		}
		if e.Kind == item.VerdictsWithdrawnKind {
			history.verdictsWithdrawnSeq[*e.ObjectID] = e.Seq
			continue
		}
	}
	if len(obstacleRunIDs) > 0 {
		if err := populateObstacleCallBackends(r, obstacleRunIDs, history.obstacleCalls); err != nil {
			return history, readFailure(err)
		}
	}
	return history, nil
}

func populateObstacleCallBackends(r *store.Reader, runIDs []string, calls map[string]*WorkerSession) error {
	const chunk = 500
	for start := 0; start < len(runIDs); start += chunk {
		end := start + chunk
		if end > len(runIDs) {
			end = len(runIDs)
		}
		batch := runIDs[start:end]
		args := make([]any, 0, len(batch)+1)
		args = append(args, dispatchStartedKind)
		for _, id := range batch {
			args = append(args, id)
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		rows, err := r.Query(`SELECT object_id, json_extract(payload,'$.decision.run_request') FROM events WHERE kind=? AND object_type='run' AND object_id IN (`+placeholders+`) ORDER BY seq`, args...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var runID string
			var reqJSON []byte
			if err := rows.Scan(&runID, &reqJSON); err != nil {
				rows.Close()
				return err
			}
			if len(reqJSON) == 0 {
				continue
			}
			var req run.Request
			if json.Unmarshal(reqJSON, &req) == nil {
				if ws := calls[runID]; ws != nil {
					ws.Backend = req.Backend
					ws.Route = req.Route()
				}
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
	}
	return nil
}

func latestItemRunEventSeqs(r *store.Reader, itemIDs []string) (map[string]int64, error) {
	if len(itemIDs) == 0 {
		return nil, nil
	}
	seqs := make(map[string]int64, len(itemIDs))
	const chunk = 400
	for start := 0; start < len(itemIDs); start += chunk {
		end := start + chunk
		if end > len(itemIDs) {
			end = len(itemIDs)
		}
		batch := itemIDs[start:end]
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")

		args := make([]any, 0, len(batch)+2)
		args = append(args, run.AllocateKind, run.FinishKind)
		for _, id := range batch {
			args = append(args, id)
		}
		rows, err := r.Query(`SELECT json_extract(payload, '$.item_id'), MAX(seq)
 FROM events
 WHERE kind IN (?, ?)
  AND json_valid(payload)
  AND json_extract(payload, '$.item_id') IN (`+placeholders+`)
 GROUP BY json_extract(payload, '$.item_id')`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var itemID string
			var seq int64
			if err := rows.Scan(&itemID, &seq); err != nil {
				rows.Close()
				return nil, err
			}
			if seq > seqs[itemID] {
				seqs[itemID] = seq
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()

		runArgs := make([]any, len(batch))
		for i, id := range batch {
			runArgs[i] = id
		}
		rRows, err := r.Query(`SELECT item_id, COALESCE(MAX(event_seq), 0)
 FROM runs
 WHERE item_id IN (`+placeholders+`)
 GROUP BY item_id`, runArgs...)
		if err != nil {
			if strings.Contains(err.Error(), "no such table: runs") {
				continue
			}
			return nil, err
		}
		for rRows.Next() {
			var itemID string
			var seq int64
			if err := rRows.Scan(&itemID, &seq); err != nil {
				rRows.Close()
				return nil, err
			}
			if seq > seqs[itemID] {
				seqs[itemID] = seq
			}
		}
		if err := rRows.Err(); err != nil {
			rRows.Close()
			return nil, err
		}
		rRows.Close()
	}
	return seqs, nil
}

func readItemStateHistory(r *store.Reader, history *runHistory) error {
	withdrawnIDs := make([]string, 0, len(history.verdictsWithdrawnSeq))
	for id, wSeq := range history.verdictsWithdrawnSeq {
		if wSeq > 0 {
			withdrawnIDs = append(withdrawnIDs, id)
		}
	}
	runSeqs, err := latestItemRunEventSeqs(r, withdrawnIDs)
	if err != nil {
		return err
	}
	for _, id := range withdrawnIDs {
		if history.verdictsWithdrawnSeq[id] > runSeqs[id] {
			history.reopenedAfterRun[id] = true
		}
	}

	rows, err := r.Query(`SELECT object_id,
 MAX(CASE WHEN json_extract(payload, '$.state') = ? THEN seq ELSE 0 END)
 FROM events
 WHERE object_id IN (SELECT item_id FROM items)
  AND object_type = 'item'
  AND json_valid(payload)
  AND json_type(payload, '$.state') = 'text'
  AND json_extract(payload, '$.state') <> ''
 GROUP BY object_id`, StateInProgress)
	if err != nil {
		if strings.Contains(err.Error(), "no such table: items") {
			events, selErr := r.EventsSelected(0, store.EventSelection{ObjectTypes: []string{"item"}})
			if selErr != nil {
				return selErr
			}
			for _, e := range events {
				if e.ObjectType != "item" || e.ObjectID == nil {
					continue
				}
				var payload struct {
					State string `json:"state"`
				}
				if json.Unmarshal(e.Payload, &payload) != nil || payload.State == "" {
					continue
				}
				history.known[*e.ObjectID] = true
				if payload.State == StateInProgress {
					history.ranBefore[*e.ObjectID] = true
				}
			}
			return nil
		}
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var itemID string
		var ranSeq int64
		if err := rows.Scan(&itemID, &ranSeq); err != nil {
			return err
		}
		history.known[itemID] = true
		if ranSeq != 0 {
			history.ranBefore[itemID] = true
		}
	}
	return rows.Err()
}

func readItemStateHistoryForItems(r *store.Reader, itemIDs []string, history *runHistory) error {
	if len(itemIDs) == 0 {
		return nil
	}
	var withdrawnIDs []string
	for _, id := range itemIDs {
		if history.verdictsWithdrawnSeq[id] > 0 {
			withdrawnIDs = append(withdrawnIDs, id)
		}
	}
	runSeqs, err := latestItemRunEventSeqs(r, withdrawnIDs)
	if err != nil {
		return err
	}
	for _, id := range withdrawnIDs {
		if history.verdictsWithdrawnSeq[id] > runSeqs[id] {
			history.reopenedAfterRun[id] = true
		}
	}

	const chunk = 400
	for start := 0; start < len(itemIDs); start += chunk {
		end := start + chunk
		if end > len(itemIDs) {
			end = len(itemIDs)
		}
		batch := itemIDs[start:end]
		args := make([]any, 0, len(batch)+1)
		args = append(args, StateInProgress)
		for _, id := range batch {
			args = append(args, id)
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		rows, err := r.Query(`SELECT object_id,
 MAX(CASE WHEN json_extract(payload, '$.state') = ? THEN seq ELSE 0 END)
 FROM events
 WHERE object_id IN (`+placeholders+`)
  AND object_type = 'item'
  AND json_valid(payload)
  AND json_type(payload, '$.state') = 'text'
  AND json_extract(payload, '$.state') <> ''
 GROUP BY object_id`, args...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id string
			var ranSeq int64
			if err := rows.Scan(&id, &ranSeq); err != nil {
				rows.Close()
				return err
			}
			history.known[id] = true
			if ranSeq != 0 {
				history.ranBefore[id] = true
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
	}
	return nil
}

// publishedForOthers answers the ids of the questions published in the item's design
// document for other items' open conflicts. Each holds only the item it was published for.
func (p *planner) publishedForOthers(row itemRow) []string {
	var ids []string
	for itemID, c := range p.conflicts {
		file, id, _ := strings.Cut(c.QuestionRef, "#")
		if itemID != row.ItemID && c.Status == "question" && file == row.DesignDoc && id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

func candidateLostDetail(head, base string) string {
	return fmt.Sprintf("candidate commits unreadable (head %s, base %s)", head, base)
}

// pickDesigner answers the saved designer whose backend and route match the request,
// else the document's latest one (which chooseDesigner then reports as seat-changed).
func pickDesigner(latest *lastDesigner, saved []*lastDesigner, req *run.Request) *lastDesigner {
	for _, d := range saved {
		if d.Backend == req.Backend && d.Model == req.Route() {
			return d
		}
	}
	return latest
}

// checkHoldRepeatDigest answers the cause of the first active hold that already records headSHA
// as its input digest, with the refusal naming it; a duplicate conflict-owner hold is
// idempotent, so callers keep the existing hold instead of treating the refusal as a fault.
func checkHoldRepeatDigest(r *store.Reader, itemID, headSHA string) (string, error) {
	for _, cause := range []string{item.HoldCauseConflictOwner, item.HoldCauseConflictDesign, item.HoldCauseGateStall} {
		if err := item.CheckRepeatInputDigest(r, itemID, cause, headSHA); err != nil {
			return cause, err
		}
	}
	return "", nil
}

// conflictOwnerHoldCause names the hold cause that plan code cannot spell through item, which a
// loop variable shadows there.
const conflictOwnerHoldCause = item.HoldCauseConflictOwner

func laneDiagnosisInputs(it itemRow, pol *Policy, baseTip, buildHash string, in *RunInputs) DiagnosisInputs {
	var model, provider string
	if pol != nil {
		if name, ok := seatCurrentBackend(pol, it.ItemID, it.Seat); ok {
			b := pol.Backends[name]
			model = b.Model
			if model == "" && len(b.Models) > 0 {
				model = b.Models[0]
			}
			if model == "" {
				model = name
			}
			provider = b.Adapter
			if provider == "" {
				provider = name
			}
		}
	}
	gateID := buildHash
	if gateID == "" && in != nil {
		gateID = in.TillrBuild
	}
	return DiagnosisInputs{
		Model:        model,
		Provider:     provider,
		BaseTip:      baseTip,
		GateIdentity: gateID,
	}
}

func laneProbeSpec(it itemRow, pol *Policy, laneIn DiagnosisInputs, ih, root string, getEnv func(string) string) DiagnosisProbeSpec {
	var tools []string
	model := laneIn.Model
	if pol != nil {
		if name, ok := seatCurrentBackend(pol, it.ItemID, it.Seat); ok {
			b := pol.Backends[name]
			model = b.Model
			if model == "" && len(b.Models) > 0 {
				model = b.Models[0]
			}
			if b.Adapter != "" {
				tools = append(tools, b.Adapter)
			}
			if len(b.Quota) > 0 && b.Quota[0] != "" {
				tools = append(tools, b.Quota[0])
			}
			if len(b.Probe) > 0 && b.Probe[0] != "" {
				tools = append(tools, b.Probe[0])
			}
		}
	}
	var hasEnv func(string) bool
	if getEnv != nil {
		hasEnv = func(k string) bool { return getEnv(k) != "" }
	}
	return DiagnosisProbeSpec{
		InputsHash:   ih,
		Model:        model,
		Provider:     laneIn.Provider,
		EnvKeys:      laneIn.EnvKeys,
		Tools:        tools,
		BaseTip:      laneIn.BaseTip,
		GateIdentity: laneIn.GateIdentity,
		Root:         root,
		HasEnv:       hasEnv,
	}
}

func (p *planner) diagnosisPreAdmitDecision(diagState diagnosisState, probeCache *DiagnosisProbeCache, item itemRow, in *RunInputs, policy *Policy, baseTip, buildHash string, at time.Time, liveHolders map[string]bool, def definition.Definition, work *pendingWork, workSuperseded bool) (Decision, bool) {
	if p.finished(item.State) || (work != nil && !work.Done && !workSuperseded) {
		return Decision{}, false
	}
	laneIn := laneDiagnosisInputs(item, policy, baseTip, buildHash, in)
	ih := diagnosisInputsHash(laneIn)
	hold := diagnosisHold(diagState, item.ItemID, in, laneIn, at, liveHolders)
	probesActive := p.tick.EnableTier1Probes || p.tick.DiagnosisProbe != nil
	if !hold.Admit {
		if hold.Reason == ReasonDiagnosisFleetSuspended && probesActive && item.Command == nil && policy != nil {
			spec := laneProbeSpec(item, policy, laneIn, ih, p.root, p.tick.GetEnv)
			if res, ran := diagnosisT3Probe(probeCache, spec, hold.TicketRef, p.tick.DiagnosisProbe); ran && !res.Passed && holdEnabled(def, ReasonDiagnosisTicketHeld) {
				d := Decision{
					ItemID:                item.ItemID,
					Action:                ActionHold,
					Reason:                ReasonDiagnosisTicketHeld,
					DeferredBy:            res.Fingerprint,
					From:                  "held",
					Attempt:               p.nextAttempt(item.ItemID),
					DiagnosisSession:      p.tick.sessionID,
					DiagnosisInputsHash:   ih,
					DiagnosisProbeFailure: &res,
				}
				identifyDecision(&d)
				return d, true
			}
		}
		if holdEnabled(def, hold.Reason) {
			d := Decision{ItemID: item.ItemID, Action: ActionHold, Reason: hold.Reason, DeferredBy: hold.TicketRef, From: "held", Attempt: p.nextAttempt(item.ItemID)}
			identifyDecision(&d)
			return d, true
		}
		return Decision{}, false
	}
	if !probesActive || item.Command != nil || policy == nil || !holdEnabled(def, ReasonDiagnosisTicketHeld) {
		return Decision{}, false
	}
	if item.State != StateInQueue && item.State != StateInProgress {
		return Decision{}, false
	}
	if name, ok := seatCurrentBackend(policy, item.ItemID, item.Seat); ok {
		if !policyHasBackend(policy, name) {
			return Decision{}, false
		}
	}
	spec := laneProbeSpec(item, policy, laneIn, ih, p.root, p.tick.GetEnv)
	if res := diagnosisPreAdmitProbe(probeCache, spec, p.tick.DiagnosisProbe); !res.Passed {
		d := Decision{
			ItemID:                item.ItemID,
			Action:                ActionHold,
			Reason:                ReasonDiagnosisTicketHeld,
			DeferredBy:            res.Fingerprint,
			From:                  "held",
			Attempt:               p.nextAttempt(item.ItemID),
			DiagnosisSession:      p.tick.sessionID,
			DiagnosisInputsHash:   ih,
			DiagnosisProbeFailure: &res,
		}
		identifyDecision(&d)
		return d, true
	}
	return Decision{}, false
}
