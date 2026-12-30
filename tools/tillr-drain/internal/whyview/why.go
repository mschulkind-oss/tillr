package whyview

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/alarms"
	"github.com/mschulkind-oss/tillr-drain/faults"
	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr-drain/hostedci"
	"github.com/mschulkind-oss/tillr-drain/internal/amendment"
	"github.com/mschulkind-oss/tillr-drain/internal/conditionhold"
	"github.com/mschulkind-oss/tillr-drain/internal/cutoffsplit"
	"github.com/mschulkind-oss/tillr-drain/internal/docintake"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/escalation"
	"github.com/mschulkind-oss/tillr-drain/internal/holdcause"
	"github.com/mschulkind-oss/tillr-drain/internal/holdlifecycle"
	"github.com/mschulkind-oss/tillr-drain/internal/noorderedwork"
	"github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-drain/internal/procguard"
	"github.com/mschulkind-oss/tillr-drain/internal/readystephold"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-drain/internal/worktreebudget"
	"github.com/mschulkind-oss/tillr-drain/presence"
	drainstop "github.com/mschulkind-oss/tillr-drain/stop"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-item/rollup"
	"github.com/mschulkind-oss/tillr/handaction"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watchlinks"
)

const (
	WhyRunAwaitsRecovery = "run-awaits-recovery"
	WhyDispatchDeclined  = "dispatch-declined"
)

// WhySplitHeldPart describes a held part surfaced on its split parent's row.
type WhySplitHeldPart struct {
	ItemID string `json:"item_id"`
	Label  string `json:"label"`
	Reason string `json:"reason"`
	Mover  string `json:"mover"`
}

// WhySplitParent summarizes a split parent's parts in one queue row.
type WhySplitParent struct {
	TotalParts      int                `json:"total_parts"`
	RequiredParts   int                `json:"required_parts"`
	RequiredLanded  int                `json:"required_landed"`
	Landed          int                `json:"landed"`
	Working         int                `json:"working"`
	Held            int                `json:"held"`
	Queued          int                `json:"queued"`
	Closed          int                `json:"closed"`
	ProgressSummary string             `json:"progress_summary"`
	HeldParts       []WhySplitHeldPart `json:"held_parts,omitempty"`
}

// WhySplitPart identifies the split parent and part label of an ordinary part row.
type WhySplitPart struct {
	ParentID    string `json:"parent_id"`
	ParentTitle string `json:"parent_title"`
	PartLabel   string `json:"part_label"`
	Required    bool   `json:"required"`
}

// WhyReadyStepHold surfaces the active ready_step_holds projection row for a
// ready-step item alongside its hold start time and elapsed duration.
type WhyReadyStepHold struct {
	RunID          string   `json:"run_id,omitempty"`
	Node           string   `json:"node,omitempty"`
	Seat           string   `json:"seat,omitempty"`
	Reason         string   `json:"reason"`
	DeferredBy     string   `json:"deferred_by,omitempty"`
	ContendedPaths []string `json:"contended_paths,omitempty"`
	FirstHeldAt    int64    `json:"first_held_at"`
	HeldSince      string   `json:"held_since,omitempty"`
	Duration       string   `json:"duration,omitempty"`
	DurationMS     int64    `json:"duration_ms,omitempty"`
	LastPassID     string   `json:"last_pass_id,omitempty"`
}

// WhyRow decorates a planner decision with references a human can follow. For a
// lost worker, Why reports the observed hold instead of the planner's run-live
// assumption. The presentation fields do not decide readiness.
type WhyRow struct {
	PilotPressure      *faults.PilotPressure `json:"pilot_pressure,omitempty"`
	EpisodeID          string                `json:"episode_id,omitempty"`
	EpisodeOutcome     string                `json:"episode_outcome,omitempty"`
	OwnerBlocking      *bool                 `json:"owner_blocking,omitempty"`
	OwnerDeliveryState string                `json:"owner_delivery_state,omitempty"`

	AgeSeconds       *int64               `json:"age_seconds,omitempty"`
	Place            int                  `json:"place,omitempty"`
	ItemID           string               `json:"item_id"`
	Kind             string               `json:"kind,omitempty"`
	Title            string               `json:"title"`
	RoadmapMilestone string               `json:"roadmap_milestone,omitempty"`
	FiledBy          string               `json:"filed_by,omitempty"`
	RequestWords     string               `json:"request_words,omitempty"`
	CitedDecisions   []item.CitedDecision `json:"cited_decisions,omitempty"`
	ConflictRunID    string               `json:"conflict_run_id,omitempty"`
	ConflictEvidence string               `json:"conflict_evidence,omitempty"`
	State            string               `json:"state"`
	StatusBucket     string               `json:"status_bucket,omitempty"`
	Position         string               `json:"position"`
	Reason           string               `json:"reason"`
	Why              string               `json:"why"`
	Class            string               `json:"class"`
	// BehindCutoff makes cutoff membership explicit even when another hold reason wins.
	BehindCutoff    bool                     `json:"behind_cutoff,omitempty"`
	Where           string                   `json:"where"`
	Mover           string                   `json:"mover"`
	UnblockCommand  string                   `json:"unblock_command,omitempty"`
	Since           string                   `json:"since"`
	ClassSource     string                   `json:"class_source"`
	WaitingOn       []string                 `json:"waiting_on"`
	Decision        planner.Decision         `json:"decision"`
	LaneStatus      string                   `json:"lane_status,omitempty"`
	LaneReason      string                   `json:"lane_reason,omitempty"`
	Refusals        map[string]int           `json:"refusals,omitempty"`
	Landing         *item.LandingReference   `json:"landing,omitempty"`
	LinkedAlerts    []watchlinks.LinkedAlert `json:"linked_alerts,omitempty"`
	SplitParent     *WhySplitParent          `json:"split_parent,omitempty"`
	SplitPart       *WhySplitPart            `json:"split_part,omitempty"`
	DeferralSummary *item.DeferralSummary    `json:"deferral_summary,omitempty"`
	DeferredOrigin  *item.DeferralOrigin     `json:"deferred_origin,omitempty"`
	// QuestionHolds names every open question a held task waits on, with each question's
	// title and the planner's dependency reason; Rollup counts a partly built design's tasks.
	QuestionHolds     []rollup.Question                `json:"question_holds,omitempty"`
	BlockedOn         []rollup.BlockerDetail           `json:"blocked_on,omitempty"`
	ConditionWaits    []conditionhold.ConditionWaitRef `json:"condition_waits,omitempty"`
	CyclePath         []string                         `json:"cycle_path,omitempty"`
	MissingTarget     string                           `json:"missing_target,omitempty"`
	DependencyNotices []item.DocumentChangeNotice      `json:"dependency_notices,omitempty"`
	Rollup            *rollup.Design                   `json:"rollup,omitempty"`
	// Spend is what the item's runs have spent: totals plus the parent and child shares and
	// the parent sessions' read and non-check shell call counts. Absent when the item has
	// no run.
	Spend                *runhistory.ItemSpend      `json:"spend,omitempty"`
	ReadyStepHold        *WhyReadyStepHold          `json:"ready_step_hold,omitempty"`
	ReadyStepTransitions []readystephold.Transition `json:"ready_step_transitions,omitempty"`
	// Cause is a post-run hold's cause statement; CauseNote says so when such a hold
	// carries none (a hold recorded before cause statements existed).
	Cause     *holdcause.Statement `json:"cause,omitempty"`
	CauseNote string               `json:"cause_note,omitempty"`
	// QuestionHoldState separates a question hold whose Vantage OQs are still open from a
	// stale hold on an already-DECIDED document whose OQs are settled. Empty for other rows.
	QuestionHoldState string `json:"question_hold_state,omitempty"`
	tableReason       string
}

// Question hold states for WhyRow.QuestionHoldState.
const (
	QuestionHoldLiveOpenOQ   = "live-open-oq"
	QuestionHoldStaleDecided = "stale-decided-hold"
)

// CauseLine is the one-line cause of a post-run hold for the human table, or "" for a
// row that is not one.
func (row WhyRow) CauseLine() string {
	if row.Cause != nil {
		return "cause: stage " + row.Cause.Stage + ": " + row.Cause.Error
	}
	if row.CauseNote != "" {
		return "cause: " + row.CauseNote
	}
	return ""
}

// TableReason is the short reason for the human-readable queue table. The
// machine-readable reason code remains unchanged.
func (row WhyRow) TableReason() string {
	if row.tableReason != "" {
		return row.tableReason
	}
	return row.Reason
}

// SetTableReason sets the human-readable short reason for the queue table.
func (row *WhyRow) SetTableReason(s string) {
	row.tableReason = s
}

// RawTableReason returns the raw overridden table reason before falling back to Reason.
func (row WhyRow) RawTableReason() string {
	return row.tableReason
}

type WhySummary struct {
	Alarms        []alarms.Alarm `json:"alarms,omitempty"`
	LanesBusy     int            `json:"lanes_busy"`
	LanesReserved int            `json:"lanes_reserved"`
	// ReservedHolders names the item behind each reserved lane, sorted.
	ReservedHolders  []string       `json:"reserved_holders,omitempty"`
	LanesWorkers     int            `json:"lanes_workers"`
	LanesExamining   int            `json:"lanes_examining"`
	LanesOffered     int            `json:"lanes_offered"`
	EffectiveLaneCap int            `json:"effective_lane_cap,omitempty"`
	AIMDState        string         `json:"aimd_state,omitempty"`
	Running          int            `json:"running"`
	CouldRun         int            `json:"could_run"`
	NotDue           int            `json:"not_due"`
	Held             map[string]int `json:"held"`
	OwnerWaiting     int            `json:"owner_waiting"`
	DrainNext        int            `json:"drain_next"`
	DesignNext       int            `json:"design_next"`
	// HandActions counts the operator hand actions recorded in the current UTC day, by
	// kind number "1" to "7"; a kind with none is absent.
	HandActions  map[string]int `json:"hand_actions"`
	BucketCounts map[string]int `json:"bucket_counts,omitempty"`
	// AboveCutoff and BelowCutoff split the planned items around an active milestone cutoff. They
	// are nil when no cutoff is active, so the summary keeps its existing shape.
	AboveCutoff *cutoffsplit.AboveCounts `json:"above_cutoff,omitempty"`
	BelowCutoff *cutoffsplit.BelowCounts `json:"below_cutoff,omitempty"`
	// CutoffBanner is the Cutoff NOT reached line, set only while stuck holds remain above an
	// active cutoff. It is produced by cutoffsplit.AboveCounts.Banner, the same text the Line uses.
	CutoffBanner string `json:"cutoff_banner,omitempty"`
	// Goal states the active milestone cutoff in one line: whether the drain progresses toward it
	// and, while nothing is ready above it, the blocker. It is nil when no cutoff is active.
	Goal *WhyGoal `json:"goal,omitempty"`
}

// WhyGoal is the milestone cutoff the drain is working toward. State is "progressing" while an
// item runs or is ready above the cutoff, "stalled" while only stuck holds remain there, and
// "reached" when nothing is left above it. PrimaryBlocker is set only when stalled.
type WhyGoal struct {
	Cutoff           string `json:"cutoff"`
	State            string `json:"state"`
	ReadyAboveCutoff int    `json:"ready_above_cutoff"`
	PrimaryBlocker   string `json:"primary_blocker,omitempty"`
}

// Line is the one-line goal banner for the human summary.
func (g WhyGoal) Line() string {
	line := fmt.Sprintf("goal: milestone cutoff %s is %s; ready above cutoff %d", g.Cutoff, g.State, g.ReadyAboveCutoff)
	if g.PrimaryBlocker != "" {
		line += "; primary blocker: " + g.PrimaryBlocker
	}
	return line
}

// String prints a deterministic single-line summary, including every held reason.
func (s WhySummary) String() string {
	keys := make([]string, 0, len(s.Held))
	for reason := range s.Held {
		keys = append(keys, reason)
	}
	sort.Strings(keys)
	counts := []string{}
	for _, reason := range keys {
		counts = append(counts, fmt.Sprintf("%s=%d", reason, s.Held[reason]))
	}
	notDueClause := ""
	if s.NotDue > 0 {
		notDueClause = fmt.Sprintf("; not-due %d", s.NotDue)
	}
	reserved := fmt.Sprintf("%d", s.LanesReserved)
	if s.LanesReserved > 0 && len(s.ReservedHolders) > 0 {
		reserved += " (held by " + strings.Join(s.ReservedHolders, ", ") + ")"
	}
	aimdClause := ""
	if s.EffectiveLaneCap > 0 && s.EffectiveLaneCap < s.LanesOffered {
		if s.AIMDState != "" {
			aimdClause = fmt.Sprintf("; aimd cap %d (%s)", s.EffectiveLaneCap, s.AIMDState)
		} else {
			aimdClause = fmt.Sprintf("; aimd cap %d", s.EffectiveLaneCap)
		}
	}
	line := fmt.Sprintf("summary: lanes %d/%d busy%s; reserved %s; workers %d; examining %d; running %d; could run now %d%s; owner-waiting %d; next [drain=%d, design seat=%d]; held [%s]; operator hand actions today [%s]", s.LanesBusy, s.LanesOffered, aimdClause, reserved, s.LanesWorkers, s.LanesExamining, s.Running, s.CouldRun, notDueClause, s.OwnerWaiting, s.DrainNext, s.DesignNext, strings.Join(counts, ", "), s.handActionsLine())
	if s.Goal != nil {
		line = s.Goal.Line() + "\n" + line
	}
	if s.AboveCutoff != nil && s.BelowCutoff != nil {
		line += fmt.Sprintf("\ncutoff split: above cutoff [running %d, ready %d, capacity wait %d, stuck %d, blocked %d]; below cutoff [held %d]", s.AboveCutoff.Running, s.AboveCutoff.Ready, s.AboveCutoff.CapacityWait, s.AboveCutoff.StuckHeld, s.AboveCutoff.Blocked, s.BelowCutoff.Held)
		if banner := s.AboveCutoff.Banner(); banner != "" {
			line += "\n" + banner
		}
	}
	return line
}

// handActionsLine names each kind with a recorded hand action today, or "none".
func (s WhySummary) handActionsLine() string {
	c := handaction.Counts{}
	for key, n := range s.HandActions {
		if kind, err := handaction.Parse(key); err == nil && kind != 0 {
			c[kind] = n
		}
	}
	return c.Summary()
}

type WhyAnswer struct {
	Alarms          []alarms.Alarm                    `json:"alarms,omitempty"`
	Definition      string                            `json:"definition"`
	EventHeadSeq    int64                             `json:"event_head_seq"`
	Lanes           []string                          `json:"lanes"`
	LanesSource     string                            `json:"lanes_source,omitempty"`
	Worktrees       *worktreebudget.Snapshot          `json:"worktrees,omitempty"`
	ProcessPriority *procguard.ProcessPrioritySummary `json:"process_priority,omitempty"`
	// DispatchStopLine is the one line that says new dispatch is stopped by a failure that
	// holds two unrelated items, why, and which defect item releases it; empty when open.
	DispatchStopLine string `json:"dispatch_stop_line,omitempty"`
	// Draining lists the lanes above the offered count that still hold work, each with the
	// item it holds. The loop serves them until that work lands or is released.
	Draining   []drainmodel.DrainingLane          `json:"draining,omitempty"`
	Rows       []WhyRow                           `json:"rows"`
	Conditions []conditionhold.ConditionHoldGroup `json:"conditions,omitempty"`
	Summary    WhySummary                         `json:"summary"`
	// Trunk and TrunkLine are set only when the trunk is unproved: TrunkLine is the one line
	// that says so, for how long, and which check is failing.
	Trunk     *heavy.HeavyStatus `json:"trunk,omitempty"`
	TrunkLine string             `json:"trunk_line,omitempty"`
	// LoopRestartLine is set when a newer build is installed and the live loop is waiting
	// its normal turn behind a gate or proof that was already running when the build landed.
	LoopRestartLine string `json:"loop_restart_line,omitempty"`
	// QuestionsIndexLine is set when question holds were read from an index saved at an
	// older trunk commit rather than the current trunk tip.
	QuestionsIndexLine string `json:"questions_index_line,omitempty"`
	// QuestionsIndex is set exactly when question holds were read from an index saved at an older
	// trunk commit; its Stale flag is the machine form of QuestionsIndexLine.
	QuestionsIndex *QuestionsIndexStatus `json:"questions_index,omitempty"`
	// OmittedDetails explicitly names optional read work the bounded why path skipped.
	OmittedDetails []string `json:"omitted_details,omitempty"`
	// NoOrderedWork is set when all lanes are idle and no ready ordered work remains
	// (OQ-OD2 Option A), summarizing the open questions and owner holds blocking progress.
	NoOrderedWork         *noorderedwork.Status          `json:"no_ordered_work,omitempty"`
	DependencyNotices     []item.DocumentChangeNotice    `json:"dependency_notices,omitempty"`
	SkippedRoadmapEntries []item.SyncSkippedRoadmapEntry `json:"skipped_roadmap_entries,omitempty"`
	Cutoff                *heavy.CutoffState             `json:"cutoff,omitempty"`
	// HostedCI is each hosted CI target's latest completed run, in-flight commit count
	// and active probe error, read-only; absent when no [ci] target is configured and no
	// CI event exists.
	HostedCI []hostedci.Target `json:"hosted_ci,omitempty"`
}

// QuestionsIndexStatus names the trunk commit a saved questions index was read at, and the
// current trunk. Stale is true when the two differ.
type QuestionsIndexStatus struct {
	SavedTrunk string `json:"saved_trunk"`
	Trunk      string `json:"trunk"`
	Stale      bool   `json:"stale"`
}

// Line is the staleness warning for the human output, or "" when the index is current.
func (q QuestionsIndexStatus) Line() string {
	if !q.Stale {
		return ""
	}
	return fmt.Sprintf("warning: question holds are stale: read from an index saved at an older trunk commit %s (trunk is %s)", q.SavedTrunk, q.Trunk)
}

func EvaluateNoOrderedWork(summary WhySummary, rows []WhyRow) *noorderedwork.Status {
	in := make([]noorderedwork.RowInput, len(rows))
	for i, row := range rows {
		designDoc := ""
		if row.Rollup != nil {
			designDoc = row.Rollup.Design
		}
		in[i] = noorderedwork.RowInput{
			ItemID:        row.ItemID,
			DesignDoc:     designDoc,
			Class:         row.Class,
			Why:           row.Why,
			Mover:         row.Mover,
			WaitingOn:     row.WaitingOn,
			QuestionHolds: row.QuestionHolds,
		}
	}
	st := noorderedwork.Evaluate(noorderedwork.SummaryInput{
		LanesBusy:  summary.LanesBusy,
		Running:    summary.Running,
		CouldRun:   summary.CouldRun,
		NotDue:     summary.NotDue,
		DrainNext:  summary.DrainNext,
		DesignNext: summary.DesignNext,
	}, in)
	if !st.Idle {
		return nil
	}
	return &st
}

func WhyPresentation(d planner.Decision) (class, where, mover string) {
	if d.Reason == WhyRunAwaitsRecovery {
		return "waits on work", "lane", "the loop reconciles the ended run and runs the step again on the next pass; nothing is needed from the operator"
	}
	if strings.HasPrefix(d.Reason, "prose-criteria-count: ") {
		return "needs you", "queue", "the owner; reconcile the original criteria"
	}
	if strings.HasPrefix(d.Reason, drainmodel.ReasonRedCap+": ") {
		return "waits on work", "land", "the heavy runner; prove trunk or file its fixer"
	}
	if d.Action == drainmodel.ActionHold && (d.Reason == drainmodel.ReasonBackendClosed || d.Reason == drainmodel.ReasonBackendWindow || strings.HasPrefix(d.Reason, drainmodel.ReasonBackendMissing)) {
		rule := holdrules.For(d.Reason)
		return rule.Class, rule.Where, rule.Mover
	}
	where = "queue"
	if c := d.BlockConflict; c != nil && c.TriageVersion != "" && c.WaitingOn == "design" {
		if d.From == "running" || d.From == "candidate" {
			return "moving", "lane", "triage on the design seat"
		}
		return "waits on work", where, "triage on the design seat"
	}
	if d.From == "running" || d.From == "candidate" {
		where = "lane"
		if d.From == "candidate" {
			where = "gate"
		}
		return "moving", where, "the next pass"
	}
	if d.Action != drainmodel.ActionHold {
		return "ready", where, "the next pass"
	}
	if strings.HasPrefix(d.Reason, "node-failed: ") {
		return "needs you", "lane", "inspect the named node and authorize a retry"
	}
	if strings.HasPrefix(d.Reason, drainmodel.ReasonStagingFailed+": ") {
		lane := strings.TrimPrefix(d.Reason, drainmodel.ReasonStagingFailed+": ")
		return "needs you", "lane", "correct the reported staging cause on " + lane + "; then tillr drain retry or clear the lane condition"
	}
	switch d.Reason {
	case "awaits-rewrite":
		return "waits on work", where, "the prose rewrite to land"
	case drainmodel.ReasonBlocked:
		return "waits on work", where, "the owner; clear the item's blocked state"
	case drainmodel.ReasonDeskCapacity, drainmodel.ReasonDocumentDeskBusy:
		return "waits on work", "desk", d.DeferredBy
	case drainmodel.ReasonForkHeld, drainmodel.ReasonPathHeld, drainmodel.ReasonFixerPackageBusy:
		return "waits on work", where, d.DeferredBy
	case drainmodel.ReasonNoLane:
		return "waits on work", where, "the next pass"
	case drainmodel.ReasonAgentLimit:
		return "waits on work", where, "a running ordinary agent to finish"
	case drainmodel.ReasonBackendCapped:
		return "waits on work", where, "a run on the capped backend to finish, or a higher cap"
	case drainmodel.ReasonSeatCapped:
		return "waits on work", where, "a run in the capped seat to finish, or a higher cap"
	case drainmodel.ReasonWorkCapped:
		return "waits on work", where, "active work of the capped kind to finish, or a higher cap"
	case drainmodel.ReasonExclusiveBusy:
		return "waits on work", where, "running work to finish so the exclusive item can run solo"
	case drainmodel.ReasonExclusiveActive:
		return "waits on work", where, "the running exclusive item to finish"
	case drainmodel.ReasonExclusiveWaiting:
		return "waits on work", where, "an earlier exclusive item waiting for idle capacity"
	case drainmodel.ReasonWorktreeBound:
		mover := "the worktree disk check (disk budget reached): a running node holding a worktree to finish"
		if d.DeferredBy != "" {
			mover = d.DeferredBy
		}
		return "waits on work", where, mover
	case drainmodel.ReasonTrunkBroken:
		return "waits on work", "trunk", "the trunk fixer"
	case drainmodel.ReasonTrunkUnproved, drainmodel.ReasonTrunkProofPending:
		return "waits on work", "trunk", "the heavy runner; prove the trunk"
	case drainmodel.ReasonRepairStagingFailed:
		return "needs you", "land", "correct the reported staging cause"
	case drainmodel.ReasonJudgeUnreadable:
		return "needs a cause", "judge", "inspect the judge run"
	case runhistory.ReasonEvalFailed:
		return "waits on work", "judge", "amend the candidate against the judge's reason"
	case drainmodel.ReasonGateFailed, drainmodel.ReasonRetryJudged:
		return "needs you", "gate", "inspect the verdict; tillr drain retry --help"
	case runhistory.RefusalWordsMissing, runhistory.RefusalWordsAltered, runhistory.RefusalIdeaNoOutcome:
		return "needs a cause", "fence", "inspect the idea outcome and authorize a retry"
	case runhistory.RefusalDesignZeroOQStageMismatch:
		return "waits on work", "design", "add an unanswered question directive or set status: accepted and stage: DECIDED"
	case runhistory.RefusalLeftUndoneInvalid:
		return "waits on work", "worker", "fix the rejected left_undone entry (a filer criterion_id or a verbatim quote from the saved words) and call land again"
	case runhistory.RefusalLeftUndoneNotRequest:
		return "waits on work", "worker", "complete remaining criteria on the partial commit or report obstacle(kind: \"definition\")"
	case drainmodel.ReasonBoundaryScopeEscape:
		// Nothing in the loop acts on a boundary report, and a no-split answer leaves a
		// cohesive candidate the item's fence cannot hold, so the hold names the owner
		// and two commands that move it: widen the fence, or authorize another attempt.
		return "needs you", "fence", "owner; widen the item's allowed_paths to cover the whole change (tillr item apply), then tillr drain retry --item " + d.ItemID + "; or close the item"
	case drainmodel.StopHostBoundaryViolation:
		rule := holdrules.For(d.Reason)
		return rule.Class, rule.Where, rule.Mover
	case drainmodel.ReasonInfraExhausted:
		return "waits on work", "backend", "a successful tillr-drain probe-backend or a non-infrastructure run"
	case drainmodel.ReasonCommandFault:
		return "needs a cause", "lane", "repair the command process and authorize a retry"
	case drainmodel.ReasonQuestionRemoved:
		rule := holdrules.For(d.Reason)
		return rule.Class, rule.Where, rule.Mover
	case drainmodel.ReasonQuestionOpen:
		return "needs you", where, "answer the design question"
	case drainmodel.ReasonQuestionsUnknown:
		return "needs a cause", where, "restore the Vantage index command (--questions-cmd)"
	case drainmodel.ReasonDesignDocMissing:
		return "needs you", where, "restore the item's design document"
	case drainmodel.ReasonNoPolicy:
		return "needs you", where, "supply the loop's --policy file"
	case drainmodel.ReasonCharterSyncFailed:
		return "needs you", where, "owner; fix config/tillr/charter.json on trunk"
	case drainmodel.ReasonNoFence:
		return "needs you", where, "tillr item apply: give the item allowed_paths"
	case drainmodel.ReasonNotReady:
		return "needs you", where, "tillr item state: put the item in-queue"
	case drainmodel.ReasonConflictOwner:
		return "needs you", where, "the owner"
	case drainmodel.ReasonConflictWhale:
		return "waits on work", where, "whale"
	case drainmodel.ReasonConflictDesign:
		return "waits on work", where, "design"
	case docintake.ReasonSplitCallDesign, amendment.ReasonRewriteCallDesign, amendment.ReasonLeftUndoneDesign, drainmodel.ReasonVerifyRepeatedUnfixed:
		return "waits on work", where, "design"
	case amendment.ReasonFilingRead:
		return "waits on work", where, item.SeatScout
	default:
		// A reason with a recorded rule and no case above is shown by that rule. Only a
		// reason with no rule at all is a run to diagnose.
		if rule := holdrules.For(d.Reason); rule != holdrules.Unknown {
			return rule.Class, rule.Where, rule.Mover
		}
		return "needs a cause", "lane", "diagnose the run; tillr drain retry --help"
	}
}

func SplitDeferredRuns(deferredBy string) []string {
	if strings.TrimSpace(deferredBy) == "" {
		return nil
	}
	parts := strings.Split(deferredBy, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// CandidateWaitingFor describes what an idle candidate is waiting for when nothing
// is currently acting on it, so drain why does not name the finished run as mover.
func CandidateWaitingFor(work *planner.PendingWork, d planner.Decision, judgeMode string) string {
	blockAnswer := d.BlockConflict != nil && d.BlockConflict.TriageVersion == ""
	if work != nil && work.Candidate != nil && work.Candidate.BlockConflict != nil && work.Candidate.BlockConflict.TriageVersion == "" {
		blockAnswer = true
	}
	if work != nil {
		switch {
		case work.Candidate != nil && work.Candidate.NoChange != nil:
			return "waiting for no-change verification"
		case work.RepairHold != nil || (work.ConflictTrunkSHA != "" && (work.Candidate == nil || work.Candidate.BaseRef == "")):
			return "waiting for conflict repair"
		case work.Gated:
			if blockAnswer {
				return "waiting for landing and block-answer recording"
			}
			return "waiting for landing"
		case work.Candidate != nil && (work.Examining || work.Examiner != nil):
			// The gate and examiner schedulers both skip a candidate that still carries an
			// examination claim, so it is not waiting for the gate: its claim must be released.
			return "held: examiner claim recorded on candidate with no gate pickup; release the stale examination claim"
		}
	}
	if blockAnswer {
		return "waiting for gate and block-answer recording"
	}
	if judgeMode == "agent" {
		return "waiting for judge"
	}
	return "waiting for gate"
}

func NextActorAction(mover string) string {
	for _, prefix := range []string{"the owner; ", "owner; ", "the operator; ", "operator; ", "operator: ", "design seat; ", "drain; "} {
		mover = strings.TrimPrefix(mover, prefix)
	}
	switch mover {
	case "owner", "the owner", "operator", "the operator":
		return "resolve the recorded hold"
	case "plan", "design":
		return "resolve the recorded planning hold"
	default:
		return mover
	}
}

func FormatShortDuration(ms int64) string {
	const (
		dayMs  = 24 * 60 * 60 * 1000
		hourMs = 60 * 60 * 1000
		minMs  = 60 * 1000
		secMs  = 1000
	)
	switch {
	case ms%dayMs == 0:
		return fmt.Sprintf("%dd", ms/dayMs)
	case ms%hourMs == 0:
		return fmt.Sprintf("%dh", ms/hourMs)
	case ms%minMs == 0:
		return fmt.Sprintf("%dm", ms/minMs)
	case ms%secMs == 0:
		return fmt.Sprintf("%ds", ms/secMs)
	default:
		return fmt.Sprintf("%dms", ms)
	}
}

// LoopOwnerQuestion is the last question the loop wrote into a conflict for the owner
// to answer.
func LoopOwnerQuestion(text string) string {
	i := strings.LastIndex(text, "Question for the owner")
	if i < 0 {
		return ""
	}
	q := text[i:]
	if end := strings.Index(q, "\n\n"); end >= 0 {
		q = q[:end]
	}
	return strings.TrimSpace(q)
}

// SegmentPredatesReplacement checks whether a segment started before a replacement loop session.
// Session ordering is not evidence of a takeover or a decision not to take
// over. ended_at is when the old session was observed to end, possibly later.
func SegmentPredatesReplacement(r *store.Reader, current *LiveLoopSession, dispatchID string, segmentStartedAt int64) (bool, error) {
	if current == nil || current.ID == dispatchID || segmentStartedAt == 0 || segmentStartedAt >= current.StartedAt {
		return false, nil
	}
	var prior bool
	err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM drain_sessions WHERE session_id = ? AND started_at <= ? AND ended_at IS NOT NULL)`, dispatchID, segmentStartedAt).Scan(&prior)
	return prior, err
}

// ConfirmedReplacement checks whether a locally observed prior segment was
// confirmed replaced by the current loop session.
// With a locally observed prior segment, distinct local process identities
// distinguish its owner from the replacement, even if the replacement recorded
// the old session's end after starting. For the same process identity, require
// the closed-before-open session boundary of an in-place exec.
func ConfirmedReplacement(segmentOwner *procguard.LoopOwner, endedAt sql.NullInt64, current *LiveLoopSession) bool {
	return segmentOwner != nil && current != nil && endedAt.Valid &&
		segmentOwner.Domain == current.Owner.Domain && segmentOwner.UID == current.Owner.UID &&
		(*segmentOwner != current.Owner || endedAt.Int64 <= current.StartedAt)
}

type LiveLoopSession struct {
	ID              string
	StartedAt       int64
	Lanes           []string
	Owner           procguard.LoopOwner
	ProcessPriority *procguard.ProcessPrioritySummary
}

type ActiveRestartBlocker struct {
	Name      string
	StartedAt time.Time
}

func JoinRestartBlockerNames(blockers []ActiveRestartBlocker) string {
	names := make([]string, len(blockers))
	for i, b := range blockers {
		names[i] = b.Name
	}
	return strings.Join(names, ", ")
}

func RestartCommand(storePath string) string {
	if storePath == "" {
		return "tillr drain restart"
	}
	if strings.IndexFunc(storePath, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("_@%+=:,./-", r))
	}) == -1 {
		return "tillr drain restart --store " + storePath
	}
	return "tillr drain restart --store '" + strings.ReplaceAll(storePath, "'", "'\"'\"'") + "'"
}

// ErrLoopPresenceUnknown is returned when LiveLoopLanes or LiveLoopProcessPriority
// cannot check whether a recorded loop session's process is still live.
var ErrLoopPresenceUnknown = errors.New("loop presence unknown")

// LiveLoopLanes returns the lane set recorded by a currently live loop session for
// storePath, if any.
func LiveLoopLanes(r *store.Reader, storePath string, now time.Time) ([]string, bool, error) {
	s, err := FindLiveLoopSession(r, storePath, now)
	if s == nil {
		return nil, false, err
	}
	return s.Lanes, true, nil
}

// LiveLoopProcessPriority returns the process priority summary recorded by a currently
// live loop session for storePath, if any.
func LiveLoopProcessPriority(r *store.Reader, storePath string, now time.Time) (*procguard.ProcessPrioritySummary, bool, error) {
	s, err := FindLiveLoopSession(r, storePath, now)
	if s == nil || s.ProcessPriority == nil {
		return nil, false, err
	}
	return s.ProcessPriority, true, nil
}

func FindLiveLoopSession(r *store.Reader, storePath string, now time.Time) (*LiveLoopSession, error) {
	rows, err := r.Query(`SELECT session_id, started_at, loop_owner, next_pass_at, COALESCE(lanes, ''), COALESCE(process_priority, '') FROM drain_sessions WHERE ended_at IS NULL AND loop_owner IS NOT NULL ORDER BY started_at DESC, rowid DESC`)
	if err != nil {
		return nil, storelog.ReadFailure(err)
	}
	type candidate struct {
		id          string
		startedAt   int64
		ownerRaw    string
		nextPassAt  int64
		lanesRaw    string
		priorityRaw string
	}
	var candidates []candidate
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.id, &c.startedAt, &c.ownerRaw, &c.nextPassAt, &c.lanesRaw, &c.priorityRaw); err != nil {
			rows.Close()
			return nil, storelog.ReadFailure(err)
		}
		candidates = append(candidates, c)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, storelog.ReadFailure(err)
	}
	rows.Close()

	here, hereErr := procguard.CurrentLoopOwner()
	identity, idErr := procguard.ProcessStoreIdentity(storePath)
	for _, c := range candidates {
		if c.lanesRaw == "" {
			continue
		}
		var lanes []string
		if err := json.Unmarshal([]byte(c.lanesRaw), &lanes); err != nil {
			return nil, storelog.ReadFailure(fmt.Errorf("decode drain_sessions.lanes for %s: %w", c.id, err))
		}
		if lanes == nil {
			continue
		}
		var owner procguard.LoopOwner
		if err := json.Unmarshal([]byte(c.ownerRaw), &owner); err != nil {
			return nil, storelog.ReadFailure(fmt.Errorf("decode drain_sessions.loop_owner for %s: %w", c.id, err))
		}
		var procPriority *procguard.ProcessPrioritySummary
		if c.priorityRaw != "" {
			var parsed procguard.ProcessPrioritySummary
			if err := json.Unmarshal([]byte(c.priorityRaw), &parsed); err != nil {
				return nil, storelog.ReadFailure(fmt.Errorf("decode drain_sessions.process_priority for %s: %w", c.id, err))
			}
			if parsed.Mechanism != "" {
				procPriority = &parsed
			}
		}
		session := &LiveLoopSession{ID: c.id, StartedAt: c.startedAt, Lanes: lanes, Owner: owner, ProcessPriority: procPriority}
		if hereErr != nil {
			return nil, fmt.Errorf("%w: %v", ErrLoopPresenceUnknown, hereErr)
		}
		if owner.Domain == here.Domain && owner.UID == here.UID {
			dead, err := procguard.OwnerDead(&owner, here)
			if err != nil {
				return nil, fmt.Errorf("%w: %v", ErrLoopPresenceUnknown, err)
			}
			if !dead {
				return session, nil
			}
			continue
		}
		if !presence.SameBoot(owner.Domain, here.Domain) {
			// A session recorded before this boot cannot be live, whatever its grace.
			continue
		}
		if idErr != nil {
			return nil, fmt.Errorf("%w: %v", ErrLoopPresenceUnknown, idErr)
		}
		if identity != "" {
			state, err := procguard.OpenForWriting(procguard.LoopPresencePath(identity, owner))
			if err != nil {
				return nil, fmt.Errorf("%w: %v", ErrLoopPresenceUnknown, err)
			}
			if state == procguard.StreamWritten {
				return session, nil
			}
			if state == procguard.StreamUnwritten {
				continue
			}
		}
		if now.UnixMilli() <= c.nextPassAt+drainstop.SessionGrace.Milliseconds() {
			return session, nil
		}
	}
	return nil, nil
}

// LaneWaitHolders names the holders in offer order, excluding desks and
// express lanes an ordinary item cannot take (the same eligibility as freeLane).
func LaneWaitHolders(offered []string, express bool, busy map[string]bool, works map[string]*planner.PendingWork, leases []planner.LaneLease, assigned, reserved map[string]string) []string {
	var waits []string
	seen := map[string]bool{}
	for _, lane := range offered {
		if seen[lane] || strings.HasPrefix(lane, "desk-") || (!express && drainmodel.IsExpressLane(lane)) {
			continue
		}
		seen[lane] = true
		var holders []string
		if busy[lane] {
			for id, work := range works {
				if work.Done || work.LaneReleased || work.Decision.LaneID != lane {
					continue
				}
				holder := "unfinished work for " + id
				if req := work.Decision.RunRequest; req != nil && req.RunID != "" {
					holder += " (run " + req.RunID + ")"
				}
				holders = append(holders, holder)
			}
			sort.Strings(holders)
			for _, lease := range leases {
				if lease.LaneID != lane {
					continue
				}
				// A lease with no expiry can be an examination or an unbounded run.
				holder := "active lease"
				if lease.LeasedUntil != nil {
					holder = "run lease"
				}
				if lease.RunID != "" {
					holder += " for " + lease.RunID
				}
				holders = append(holders, holder)
			}
		}
		if id := assigned[lane]; id != "" {
			holders = append(holders, "earlier planned item "+id)
		} else if id := reserved[lane]; id != "" {
			holders = append(holders, "reserved for "+id)
		}
		if len(holders) == 0 {
			waits = append(waits, lane+" is unavailable in this plan")
		} else {
			waits = append(waits, lane+" held by "+strings.Join(holders, " and "))
		}
	}
	return waits
}

// RouteBoundaryNoSplit presents a boundary-scope-escape hold whose design answer was
// SPLIT-ANSWER: no-split as a whale hold. ok is false for any other hold.
func RouteBoundaryNoSplit(r *store.Reader, d planner.Decision, noSplit map[string]item.SplitCall) (class, where, mover string, ok bool, err error) {
	if d.Reason != drainmodel.ReasonBoundaryScopeEscape {
		return "", "", "", false, nil
	}
	if _, answered := noSplit[d.ItemID]; !answered {
		return "", "", "", false, nil
	}
	intakeSource, err := ItemIntakeSource(r, d.ItemID)
	if err != nil {
		return "", "", "", false, err
	}
	class, where, mover = escalation.BoundaryNoSplitPresentation(d.ItemID, intakeSource)
	return class, where, mover, true, nil
}

func ExplainHoldRetryStatus(state holdlifecycle.State, d planner.Decision, work *planner.PendingWork, retryLaneWait bool) holdlifecycle.ExplainStatusOutput {
	in := holdlifecycle.ExplainStatusInput{
		ItemID:          d.ItemID,
		Action:          d.Action,
		Reason:          d.Reason,
		RetryID:         d.RetryID,
		SupersedesRunID: d.SupersedesRunID,
		LaneID:          d.LaneID,
		RetryLaneWait:   retryLaneWait,
	}
	if work != nil {
		in.HasWork = true
		in.WorkDone = work.Done
		in.WorkHasCandidate = work.Candidate != nil
		if work.Decision.RunRequest != nil {
			in.WorkRunID = work.Decision.RunRequest.RunID
		}
	}
	res, err := holdlifecycle.Step(context.Background(), state, holdlifecycle.EventExplainStatus, in, holdlifecycle.DefaultHandlers{})
	if err != nil {
		return holdlifecycle.ExplainStatusOutput{}
	}
	out, _ := res.Output.(holdlifecycle.ExplainStatusOutput)
	return out
}

// ItemIntakeSource reads an item's intake_source ("" when the item or column is absent).
func ItemIntakeSource(r *store.Reader, itemID string) (string, error) {
	var src string
	err := r.QueryRow(`SELECT COALESCE(intake_source, '') FROM items WHERE item_id = ?`, itemID).Scan(&src)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return src, nil
}
