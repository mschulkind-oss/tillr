package drain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/mschulkind-oss/tillr-drain/internal/holdcause"
	"github.com/mschulkind-oss/tillr-drain/internal/questionwhy"
	"github.com/mschulkind-oss/tillr/handaction"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/alarms"
	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr-drain/internal/depgraph"
	"github.com/mschulkind-oss/tillr-drain/internal/escalation"
	"github.com/mschulkind-oss/tillr-drain/internal/holdalert"
	"github.com/mschulkind-oss/tillr-drain/internal/holdlifecycle"
	"github.com/mschulkind-oss/tillr-drain/internal/noorderedwork"
	"github.com/mschulkind-oss/tillr-drain/internal/readystephold"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/settleddecisions"
	"github.com/mschulkind-oss/tillr-drain/internal/splitclosing"
	"github.com/mschulkind-oss/tillr-drain/internal/worktreebudget"
	"github.com/mschulkind-oss/tillr-drain/obstacles"
	"github.com/mschulkind-oss/tillr-drain/presence"
	"github.com/mschulkind-oss/tillr-drain/restart"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-item/rollup"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/statepartition"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watchlinks"
)

const (
	whyRunAwaitsRecovery = "run-awaits-recovery"
	whyDispatchDeclined  = "dispatch-declined"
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
	Place            int                      `json:"place,omitempty"`
	ItemID           string                   `json:"item_id"`
	Kind             string                   `json:"kind,omitempty"`
	Title            string                   `json:"title"`
	FiledBy          string                   `json:"filed_by,omitempty"`
	RequestWords     string                   `json:"request_words,omitempty"`
	CitedDecisions   []item.CitedDecision     `json:"cited_decisions,omitempty"`
	ConflictRunID    string                   `json:"conflict_run_id,omitempty"`
	ConflictEvidence string                   `json:"conflict_evidence,omitempty"`
	State            string                   `json:"state"`
	StatusBucket     string                   `json:"status_bucket,omitempty"`
	Position         string                   `json:"position"`
	Reason           string                   `json:"reason"`
	Why              string                   `json:"why"`
	Class            string                   `json:"class"`
	Where            string                   `json:"where"`
	Mover            string                   `json:"mover"`
	Since            string                   `json:"since"`
	ClassSource      string                   `json:"class_source"`
	WaitingOn        []string                 `json:"waiting_on"`
	Decision         Decision                 `json:"decision"`
	LaneStatus       string                   `json:"lane_status,omitempty"`
	LaneReason       string                   `json:"lane_reason,omitempty"`
	Refusals         map[string]int           `json:"refusals,omitempty"`
	Landing          *item.LandingReference   `json:"landing,omitempty"`
	LinkedAlerts     []watchlinks.LinkedAlert `json:"linked_alerts,omitempty"`
	SplitParent      *WhySplitParent          `json:"split_parent,omitempty"`
	SplitPart        *WhySplitPart            `json:"split_part,omitempty"`
	DeferralSummary  *item.DeferralSummary    `json:"deferral_summary,omitempty"`
	DeferredOrigin   *item.DeferralOrigin     `json:"deferred_origin,omitempty"`
	// QuestionHolds names every open question a held task waits on, with each question's
	// title and the planner's dependency reason; Rollup counts a partly built design's tasks.
	QuestionHolds     []rollup.Question           `json:"question_holds,omitempty"`
	BlockedOn         []rollup.BlockerDetail      `json:"blocked_on,omitempty"`
	ConditionWaits    []ConditionWaitRef          `json:"condition_waits,omitempty"`
	CyclePath         []string                    `json:"cycle_path,omitempty"`
	MissingTarget     string                      `json:"missing_target,omitempty"`
	DependencyNotices []item.DocumentChangeNotice `json:"dependency_notices,omitempty"`
	Rollup            *rollup.Design              `json:"rollup,omitempty"`
	// Spend is what the item's runs have spent: totals plus the parent and child shares and
	// the parent sessions' read and non-check shell call counts. Absent when the item has
	// no run.
	Spend                *runhistory.ItemSpend      `json:"spend,omitempty"`
	ReadyStepHold        *WhyReadyStepHold          `json:"ready_step_hold,omitempty"`
	ReadyStepTransitions []readystephold.Transition `json:"ready_step_transitions,omitempty"`
	// Cause is a post-run hold's cause statement; CauseNote says so when such a hold
	// carries none (a hold recorded before cause statements existed).
	Cause       *HoldCause `json:"cause,omitempty"`
	CauseNote   string     `json:"cause_note,omitempty"`
	tableReason string
}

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

type WhySummary struct {
	Alarms         []alarms.Alarm `json:"alarms,omitempty"`
	LanesBusy      int            `json:"lanes_busy"`
	LanesReserved  int            `json:"lanes_reserved"`
	LanesWorkers   int            `json:"lanes_workers"`
	LanesExamining int            `json:"lanes_examining"`
	LanesOffered   int            `json:"lanes_offered"`
	Running        int            `json:"running"`
	CouldRun       int            `json:"could_run"`
	NotDue         int            `json:"not_due"`
	Held           map[string]int `json:"held"`
	OwnerWaiting   int            `json:"owner_waiting"`
	DrainNext      int            `json:"drain_next"`
	DesignNext     int            `json:"design_next"`
	// HandActions counts the operator hand actions recorded in the current UTC day, by
	// kind number "1" to "7"; a kind with none is absent.
	HandActions  map[string]int `json:"hand_actions"`
	BucketCounts map[string]int `json:"bucket_counts,omitempty"`
}

type WhyAnswer struct {
	Alarms          []alarms.Alarm           `json:"alarms,omitempty"`
	Definition      string                   `json:"definition"`
	EventHeadSeq    int64                    `json:"event_head_seq"`
	Lanes           []string                 `json:"lanes"`
	LanesSource     string                   `json:"lanes_source,omitempty"`
	Worktrees       *worktreebudget.Snapshot `json:"worktrees,omitempty"`
	ProcessPriority *ProcessPrioritySummary  `json:"process_priority,omitempty"`
	// DispatchStopLine is the one line that says new dispatch is stopped by a failure that
	// holds two unrelated items, why, and which defect item releases it; empty when open.
	DispatchStopLine string `json:"dispatch_stop_line,omitempty"`
	// Draining lists the lanes above the offered count that still hold work, each with the
	// item it holds. The loop serves them until that work lands or is released.
	Draining   []DrainingLane       `json:"draining,omitempty"`
	Rows       []WhyRow             `json:"rows"`
	Conditions []ConditionHoldGroup `json:"conditions,omitempty"`
	Summary    WhySummary           `json:"summary"`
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
	// NoOrderedWork is set when all lanes are idle and no ready ordered work remains
	// (OQ-OD2 Option A), summarizing the open questions and owner holds blocking progress.
	NoOrderedWork     *NoOrderedWorkStatus        `json:"no_ordered_work,omitempty"`
	DependencyNotices []item.DocumentChangeNotice `json:"dependency_notices,omitempty"`
	ReleaseMode       *heavy.ReleaseModeState     `json:"release_mode,omitempty"`
	// HostedCI is each hosted CI target's latest completed run, in-flight commit count
	// and active probe error, read-only; absent when no [ci] target is configured and no
	// CI event exists.
	HostedCI []HostedCITarget `json:"hosted_ci,omitempty"`
}

// Why runs Plan once, in the caller's pinned read transaction. Capacity is consumed
// in queue order exactly as it would be by the next pass, never independently per row.
func Why(r *store.Reader, tick Pass, policy *Policy, questions QuestionSource) (WhyAnswer, error) {
	return why(r, tick, policy, questions, "")
}

// WhyForItem includes a named landed item without adding landed history to the
// queue-wide report. The plan still considers the full queue for lane placement.
func WhyForItem(r *store.Reader, tick Pass, policy *Policy, questions QuestionSource, itemID string) (WhyAnswer, error) {
	return why(r, tick, policy, questions, itemID)
}

func why(r *store.Reader, tick Pass, policy *Policy, questions QuestionSource, namedItem string) (WhyAnswer, error) {
	answer := WhyAnswer{Rows: []WhyRow{}, Summary: WhySummary{Held: map[string]int{}, BucketCounts: map[string]int{}}, Worktrees: tick.WorktreeSnapshot}
	head, err := r.EventHeadSeq()
	if err != nil {
		return answer, readFailure(err)
	}
	answer.EventHeadSeq = head
	var rm heavy.ReleaseModeState
	if err := heavy.ReadReleaseModeFromReader(r, &rm); err != nil {
		return answer, readFailure(err)
	}
	if rm.Enabled || rm.Cutoff != nil {
		answer.ReleaseMode = &rm
	}
	declared, err := definition.ForReader(r)
	if err != nil {
		return answer, readFailure(err)
	}
	answer.Definition = declared.Name
	def := declared.Parsed
	extraIDs := overrideIDs(policy)
	if namedItem != "" {
		extraIDs = append(extraIDs, namedItem)
	}
	items, err := readOpenItems(r, def, extraIDs...)
	if err != nil {
		return answer, err
	}
	openItemIDs := make([]string, len(items))
	for i, it := range items {
		openItemIDs[i] = it.ItemID
	}
	part, err := statepartition.PartitionSnapshotForItems(r, openItemIDs)
	if err != nil {
		return answer, readFailure(err)
	}
	for _, pl := range part.Placements {
		answer.Summary.BucketCounts[pl.Bucket]++
	}
	requestFilers, err := item.RequestFilersForItems(r, openItemIDs)
	if err != nil {
		return answer, err
	}
	openRunIDs, err := readOpenRunIDs(r, openItemIDs)
	if err != nil {
		return answer, readFailure(err)
	}
	spends, err := runhistory.ReadItemSpends(r, openItemIDs)
	if err != nil {
		return answer, readFailure(err)
	}
	noticesByDoc, allNotices, err := readUnacknowledgedDependencyNotices(r)
	if err != nil {
		return answer, readFailure(err)
	}
	answer.DependencyNotices = allNotices
	if err != nil {
		return answer, err
	}
	readyHolds, err := readystephold.ReadHoldsForItems(r, openItemIDs)
	if err != nil {
		return answer, readFailure(err)
	}
	readyTransitions, err := readystephold.ReadRecentTransitionsForItems(r, openItemIDs, 20)
	if err != nil {
		return answer, readFailure(err)
	}
	refusals, err := readWhyRefusalsForItems(r, openItemIDs, openRunIDs)
	if err != nil {
		return answer, readFailure(err)
	}
	declines, err := readDispatchDeclinesForItems(r, openItemIDs)
	if err != nil {
		return answer, readFailure(err)
	}
	works, designHistory, err := readPendingHistoryForItems(r, openItemIDs, openRunIDs)
	if err != nil {
		return answer, err
	}
	liveRuns, runFaces, err := observeFirstSegmentFaces(r, tick.StorePath, tick, works)
	if err != nil {
		return answer, err
	}
	tick.RunFaces = runFaces
	answerCounts, err := answeredObstacleCountsForItems(r, openItemIDs)
	if err != nil {
		return WhyAnswer{}, err
	}
	conflicts, err := item.ReadConflictsForItems(r, openItemIDs)
	if err != nil {
		return answer, err
	}
	pendingSplitCalls, noSplitCalls, err := readSplitCallsForPlannerForItems(r, openItemIDs)
	if err != nil {
		return answer, readFailure(err)
	}
	pendingRewriteCalls, _, err := readRewriteCallsForItems(r, openItemIDs)
	if err != nil {
		return answer, readFailure(err)
	}
	deferralSummaries, err := readDeferralSummaries(r, openItemIDs)
	if err != nil {
		return answer, readFailure(err)
	}
	deferralOrigins, err := readDeferralOrigins(r, openItemIDs)
	if err != nil {
		return answer, readFailure(err)
	}
	edges, err := readEdgesForItems(r, openItemIDs)
	if err != nil {
		return answer, err
	}
	items, err = promoteBlockersWithWorks(r, items, edges, works, def)
	if err != nil {
		return answer, err
	}
	splits, err := item.ReadSplitsForItems(r, openItemIDs)
	if err != nil {
		return answer, readFailure(err)
	}
	partIndex := item.SplitPartIndex(splits)
	splitStates := make(map[string]splitclosing.State, len(splits))
	for parentID := range splits {
		cst, err := splitclosing.ReadState(r, parentID)
		if err != nil {
			return answer, readFailure(err)
		}
		splitStates[parentID] = cst
	}
	states := map[string]string{}
	findings := map[string]bool{}
	for _, it := range items {
		states[it.ItemID] = it.State
		if it.HasFinding {
			findings[it.ItemID] = true
		}
	}
	var splitPartIDs []string
	var extraStateIDs []string
	for parentID, st := range splits {
		for _, p := range st.Parts {
			id := item.SplitPartID(parentID, p.Label)
			splitPartIDs = append(splitPartIDs, id)
			extraStateIDs = append(extraStateIDs, id)
		}
	}
	for _, itemEdges := range edges {
		for _, edge := range itemEdges {
			extraStateIDs = append(extraStateIDs, edge.Target)
		}
	}
	if err := readMissingItemStatesAndFindings(r, states, findings, extraStateIDs); err != nil {
		return answer, err
	}
	replaces, err := readReplacesMap(r)
	if err != nil {
		return answer, err
	}
	if len(replaces) > 0 {
		var repIDs []string
		for _, repID := range replaces {
			if _, ok := states[repID]; !ok {
				repIDs = append(repIDs, repID)
			}
		}
		if len(repIDs) > 0 {
			if err := readMissingItemStatesAndFindings(r, states, findings, repIDs); err != nil {
				return answer, err
			}
		}
		edges = resolveReplacedEdges(def, states, findings, replaces, edges)
	}
	titles := map[string]string{}
	if len(splits) > 0 {
		titleIDs := make([]string, 0, len(splits)+len(openItemIDs))
		titleIDs = append(titleIDs, openItemIDs...)
		for parentID := range splits {
			titleIDs = append(titleIDs, parentID)
		}
		titles, err = readItemTitlesFor(r, titleIDs)
		if err != nil {
			return answer, readFailure(err)
		}
	}
	closeReasons := map[string]string{}
	reasonIDs := make([]string, 0, len(openItemIDs)+len(splitPartIDs))
	reasonIDs = append(reasonIDs, openItemIDs...)
	reasonIDs = append(reasonIDs, splitPartIDs...)
	if len(reasonIDs) > 0 {
		const chunk = 400
		for start := 0; start < len(reasonIDs); start += chunk {
			end := start + chunk
			if end > len(reasonIDs) {
				end = len(reasonIDs)
			}
			batch := reasonIDs[start:end]
			args := make([]any, len(batch))
			for i, id := range batch {
				args[i] = id
			}
			placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
			crRows, crErr := r.Query(`SELECT item_id, close_reason FROM items WHERE item_id IN (`+placeholders+`) AND close_reason != ''`, args...)
			if crErr != nil {
				if !strings.Contains(crErr.Error(), "no such column: close_reason") {
					return answer, readFailure(crErr)
				}
				break
			}
			for crRows.Next() {
				var id, cr string
				if scanErr := crRows.Scan(&id, &cr); scanErr != nil {
					crRows.Close()
					return answer, readFailure(scanErr)
				}
				closeReasons[id] = cr
			}
			if crErr := crRows.Err(); crErr != nil {
				crRows.Close()
				return answer, readFailure(crErr)
			}
			crRows.Close()
		}
	}
	at, err := tick.At()
	if err != nil {
		return answer, err
	}
	windows, err := readBackendWindows(r, at)
	if err != nil {
		return answer, readFailure(err)
	}
	busy, err := readLanes(r, at)
	if err != nil {
		return answer, err
	}
	for _, work := range works {
		if !work.Done && !work.LaneReleased {
			busy[work.Decision.LaneID] = true
		}
	}
	var offered []string
	if tick.AvailableLanes != nil {
		offered = *tick.AvailableLanes
	} else {
		rows, err := r.Query(`SELECT lane_id FROM lanes ORDER BY lane_id`)
		if err != nil {
			return answer, readFailure(err)
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return answer, readFailure(err)
			}
			offered = append(offered, id)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return answer, readFailure(err)
		}
	}
	configured := offered
	tick.AvailableLanes = &configured
	// Match the fresh-start planner: an idle store row is not an offer if
	// the last rotation event was a refusal.
	refused, err := shadowRotation(r, &tick)
	if err != nil {
		return answer, readFailure(err)
	}
	offered = *tick.AvailableLanes
	answer.Lanes = offered
	answer.Draining = drainingLanes(works, configured)
	details := planDetails{
		MaskedWorkers:       make(map[string]Decision),
		Works:               works,
		DesignHistory:       designHistory,
		Conflicts:           conflicts,
		Items:               items,
		ItemIDs:             openItemIDs,
		RunIDs:              openRunIDs,
		Edges:               edges,
		Splits:              splits,
		PendingSplitCalls:   pendingSplitCalls,
		NoSplitCalls:        noSplitCalls,
		PendingRewriteCalls: pendingRewriteCalls,
	}
	envs, err := planWithDetails(r, tick, policy, questions, def, &details)
	if err != nil {
		return answer, err
	}
	conditionWaits, err := readConditionWaits(r)
	if err != nil {
		return answer, readFailure(err)
	}
	var condInputs []conditionRowInput
	leaseLanes := append([]string(nil), offered...)
	for lane, isBusy := range busy {
		if isBusy && !documentDesk(lane) {
			leaseLanes = append(leaseLanes, lane)
		}
	}
	leases, err := activeLeases(r, at, leaseLanes)
	if err != nil {
		return answer, err
	}
	workers, examining := map[string]bool{}, map[string]bool{}
	for _, lease := range leases {
		if lease.LeasedUntil != nil {
			workers[lease.LaneID] = true
		} else {
			examining[lease.LaneID] = true
		}
	}
	seen := map[string]bool{}
	for _, lane := range offered {
		if !seen[lane] {
			answer.Summary.LanesOffered++
			if busy[lane] {
				answer.Summary.LanesBusy++
				if workers[lane] {
					answer.Summary.LanesWorkers++
				} else if examining[lane] {
					answer.Summary.LanesExamining++
				} else {
					answer.Summary.LanesReserved++
				}
			}
			seen[lane] = true
		}
	}
	for lane, isBusy := range busy {
		if !isBusy || seen[lane] || documentDesk(lane) {
			continue
		}
		seen[lane] = true
		answer.Summary.LanesBusy++
		if workers[lane] {
			answer.Summary.LanesWorkers++
		} else if examining[lane] {
			answer.Summary.LanesExamining++
		} else {
			answer.Summary.LanesReserved++
		}
	}
	// The planner promotes repair work independently of the owner's order.
	// Places describe keys, not that dispatch preference.
	ordered := append([]itemRow(nil), items...)
	sort.Slice(ordered, func(i, j int) bool {
		a, b := ordered[i], ordered[j]
		if (a.Rank == "") != (b.Rank == "") {
			return b.Rank == ""
		}
		if a.Rank != b.Rank {
			return a.Rank < b.Rank
		}
		return a.ItemID < b.ItemID
	})
	places := map[string]int{}
	for _, it := range ordered {
		if item.InOrder(it.State) {
			places[it.ItemID] = len(places) + 1
		}
	}
	itemFaults := details.Faults
	obstacleHolds := details.ObstacleHolds
	landedItems, err := obstacles.LandedItemsFor(r, openItemIDs)
	if err != nil {
		return answer, readFailure(err)
	}
	assigned := map[string]string{}
	var runningLoop *liveLoopSession
	var lookedForLoop bool
	itemsByID := make(map[string]itemRow, len(items))
	for _, it := range items {
		itemsByID[it.ItemID] = it
	}
	for _, env := range envs {
		var d Decision
		if err := json.Unmarshal(env.Payload, &d); err != nil {
			return answer, Internalf("reading planner decision: %v", err)
		}
		// Join by item ID: the planner's slice is filtered and ordered
		// differently from items, so position says nothing about identity.
		it, ok := itemsByID[d.ItemID]
		if !ok {
			continue
		}
		if lifecycleFor(def, it.Kind).IsFinished(it.State) && it.ItemID != namedItem {
			continue
		}
		// Some holds are planned with the next dispatch ordinal. Explain the
		// attempt that actually ran instead, including when an independent wait
		// masks a running replacement's decision. A continuation's persisted
		// decision and any planned dispatch keep their own attempt and run ID.
		next := details.NextOrdinals[it.ItemID]
		work := works[it.ItemID]
		if d.Action == ActionHold && !details.RetryLaneWait[it.ItemID] && d.RunRequest == nil && next > 1 && d.Attempt == next &&
			(work == nil || work.Done || work.Decision.Attempt != d.Attempt) {
			d.Attempt = next - 1
			identifyDecision(&d)
		}
		var observation workerObservation
		var liveWorkers []reportedWorker
		// A wait on the next dispatch, or the evaluator's retained handoff,
		// can hide a worker that the local process scan cannot inspect.
		pending, masked := details.MaskedWorkers[it.ItemID]
		if !masked {
			pending = d
		}
		if mayMaskPendingWorker(pending) && tick.StorePath != "" {
			observation, err = observeWorkers(r, tick.StorePath, work, &liveRuns, &runFaces)
			if err != nil {
				return answer, err
			}
			if (masked || pending.Reason != ReasonRunLive) && (observation.foreign || observation.faces != nil) &&
				!work.Done && !work.LaneReleased && !work.BoundaryFailed && pending.LaneID == work.Decision.LaneID {
				liveWorkers, err = reportLiveWorkers(r, work, work.Decision, at, observation.faces)
				if err != nil {
					return answer, err
				}
				if len(liveWorkers) != 0 {
					d = work.Decision
					d.From, d.To, d.Action, d.Reason = "running", "", ActionHold, ReasonRunLive
					identifyDecision(&d)
				}
			}
			if !masked && d.Reason == ReasonRunLive && observation.endedAt.Valid && observation.live != nil && !slices.ContainsFunc(parallelNodes(work.Decision), func(node Decision) bool {
				return observation.live[node.RunRequest.RunID]
			}) {
				d.From, d.Reason = "held", whyRunAwaitsRecovery
				identifyDecision(&d)
			}
		}
		if len(liveWorkers) == 0 && d.Reason == ReasonRunLive && d.RunRequest != nil && d.LaneID != "" && work != nil && !work.Examining && work.Examiner == nil && !work.Ready {
			liveWorkers, err = reportLiveWorkers(r, work, d, at, observation.faces)
			if err != nil {
				return answer, err
			}
		}
		if d.Reason == ReasonRunLive && len(liveWorkers) == 0 && d.RunRequest != nil {
			// A run with a final gate verdict, or a terminal run record with no open
			// continuation, and no live worker process never reports run-live.
			judged, err := runJudged(r, d.RunRequest.RunID)
			if err != nil {
				return answer, err
			}
			var finished bool
			if !judged {
				rec, err := terminalRecord(r, d.RunRequest.RunID)
				if err != nil {
					return answer, err
				}
				if rec != nil && !d.LiveContinuation {
					openResume := false
					if work != nil {
						if seg, ok := work.Resumes[d.RunRequest.RunID]; ok {
							openResume, err = liveContinuation(r, seg, d, at)
							if err != nil {
								return answer, err
							}
						}
					}
					finished = !openResume
				}
			}
			if judged || finished {
				if judged && work != nil && work.Candidate != nil && (work.Examining || work.Examiner != nil) {
					d.From, d.Reason = "candidate", ReasonGateReplay
				} else {
					d.From, d.Reason = "held", whyRunAwaitsRecovery
				}
				identifyDecision(&d)
			}
		}
		if d.Reason == ReasonRunLive && d.RunRequest != nil {
			if stuck, err := stuckRunReason(r, d.RunRequest.RunID, at); err != nil {
				return answer, err
			} else if stuck != "" {
				d.From, d.Reason = "held", stuck
				identifyDecision(&d)
			}
		}
		examinerDead := false
		if d.Reason == ReasonGateReplay && work != nil && tick.StorePath != "" {
			examiner := work.Examiner
			if examiner == nil && work.Examining {
				examiner = work.Owner
			}
			if examiner != nil {
				if here, hereErr := currentLoopOwner(); hereErr == nil && examiner.Domain == here.Domain && examiner.UID == here.UID {
					if dead, deadErr := ownerDead(examiner, here); deadErr == nil && dead {
						examinerDead = true
						d.From = "held"
						identifyDecision(&d)
					}
				}
			}
		}
		planned := d
		lc := lifecycleFor(def, it.Kind)
		var waiting *item.WaitingOn
		if it.State == lc.Blocked {
			waiting, _, err = item.ReadWaitingOn(r, it.ItemID)
			if err != nil {
				return answer, err
			}
			// Settling a run that already started does not make the item dispatchable.
			// Keep the actual decision, but show what holds its next dispatch.
			if d.Action != ActionHold && conflicts[it.ItemID].HasIndependentWait(waiting) {
				d = namedWaitHold(def, obstacleHolds[it.ItemID], it.ItemID, *waiting, d.Attempt)
			}
		}
		if d.Action == ActionHold && it.State == lc.Blocked && waiting != nil && waiting.Reason == ReasonIcebox {
			d.Reason = ReasonIcebox
			if entry, ok := details.IceboxDocs[plannerDocumentKey(tick.Root, it.DesignDoc)]; ok {
				d.Reason = fmt.Sprintf("icebox: %q in %s", entry.Title, entry.Roadmap)
			}
			d.DeferredBy = ""
			d.From = "held"
		} else if d.Action == ActionHold && isDesignItemRow(it) && isLoopWideHold(d.Reason) {
			if docHold, ok := details.DesignDocHolds[it.ItemID]; ok {
				d.Reason = docHold.Reason
				d.QuestionID = docHold.QuestionID
				d.QuestionRefs = docHold.QuestionRefs
				d.DeferredBy = ""
				d.From = "held"
			}
		}
		class, where, mover := whyPresentation(d)
		if c, w, m, ok, err := routeBoundaryNoSplit(r, d, details.NoSplitCalls); err != nil {
			return answer, err
		} else if ok {
			class, where, mover = c, w, m
		}
		row := WhyRow{Place: places[it.ItemID], ItemID: it.ItemID, Kind: it.Kind, Title: it.Title, FiledBy: requestFilers[it.ItemID], State: it.State, Position: d.Position, Reason: d.Reason, Why: d.Reason, Class: class, Where: where, Mover: mover, Since: "current plan", ClassSource: "planner", WaitingOn: []string{}, Decision: planned}
		if _, post := holdcause.Stage(d.Reason); post && d.Action == ActionHold {
			if row.Cause = d.Cause; row.Cause == nil {
				row.CauseNote = "no cause statement"
			}
		}
		if d.Reason == ReasonNotDue && d.DueAt != nil {
			detail := "due " + time.UnixMilli(*d.DueAt).UTC().Format(time.RFC3339)
			if it.RecurIntervalMs != nil {
				detail += " · every " + formatShortDuration(*it.RecurIntervalMs)
			}
			row.Why = ReasonNotDue + ": " + detail
			row.tableReason = row.Why
		}
		if d.Reason == ReasonConditionWait && len(d.ConditionKeys) > 0 {
			row.Why = ReasonConditionWait + ": " + strings.Join(d.ConditionKeys, ", ")
			row.tableReason = row.Why
		}
		if d.Reason == ReasonIcebox || strings.HasPrefix(d.Reason, "icebox: ") {
			if entry, ok := details.IceboxDocs[plannerDocumentKey(tick.Root, it.DesignDoc)]; ok {
				row.Mover = fmt.Sprintf("owner; move %q out of the Icebox in %s", entry.Title, entry.Roadmap)
			} else if title, roadmap, ok := parseIceboxReason(d.Reason); ok {
				row.Mover = fmt.Sprintf("owner; move %q out of the Icebox in %s", title, roadmap)
			}
		}
		if m, ok := partIndex[it.ItemID]; ok {
			req := m.Part.Required != nil && *m.Part.Required
			row.SplitPart = &WhySplitPart{
				ParentID:    m.ParentID,
				ParentTitle: titles[m.ParentID],
				PartLabel:   m.Label,
				Required:    req,
			}
		}
		if d.Reason == ReasonSplitCallDesign {
			row.Why = splitCallWhyText(d.SplitCall)
			row.tableReason = row.Why
			if d.Action != ActionHold && d.From != "running" && d.From != "candidate" {
				row.Mover = "the design seat"
			}
		}
		if d.Reason == ReasonRewriteCallDesign {
			row.Why = rewriteCallWhyText(d.RewriteCall)
			row.tableReason = row.Why
			row.Mover = "design"
		}
		if d.Reason == ReasonLeftUndoneDesign {
			row.Why = leftUndoneWhyText(d.LeftUndone)
			row.tableReason = row.Why
			row.Mover = "design"
		}
		if d.Reason == ReasonVerifyRepeatedUnfixed && d.RepeatedUnfixed != nil {
			row.Why = repeatedUnfixedWhyText(*d.RepeatedUnfixed)
			row.tableReason = row.Why
			row.Mover = "design"
		}
		if d.Reason == ReasonFilingRead || (d.Reason == ReasonRunLive && (d.FilingRead || (d.RunRequest != nil && d.RunRequest.NodeID == ReasonFilingRead))) {
			row.Why = "being read"
			row.tableReason = row.Why
			if d.Reason == ReasonFilingRead {
				row.Mover = item.SeatScout
			}
		}
		if d.Reason == ReasonGateReplay && examinerDead {
			row.Class = "waits on the loop"
			row.Where = "gate"
			row.Why = ReasonGateReplay + ": examiner process ended before replay finished"
			row.Mover = "reconcile the ended examiner's candidate replay"
		}
		// Use the recorded fault for both its detail and its sequence-bound mover.
		if fault, held := itemFaults[it.ItemID]; held && d.Action == ActionHold && d.Reason == fault.Reason {
			if fault.Reason == ReasonPreserveFailed && tick.StorePath != "" {
				row.Mover += "; then " + fault.ClearCommand(tick.StorePath)
			} else if fault.Reason == ReasonDecisionCollision && tick.StorePath != "" {
				row.Mover = "drain; fix the drain defect, then " + fault.ClearCommand(tick.StorePath)
			} else {
				row.Mover = fault.CompleteMover(row.Mover, tick.StorePath)
			}
			if fault.Detail != "" {
				detail := fault.Detail
				if (fault.Reason == ReasonPreserveFailed || fault.Reason == ReasonDecisionCollision) && tick.StorePath != "" {
					detail = faultClearDetail(fault, tick.StorePath)
				}
				row.Why += ": " + detail
			}
			if fault.Reason == ReasonStageFailed && fault.RunID != "" {
				row.Why += "; run " + fault.RunID
			}
		}
		if obsHold, held := obstacleHolds[it.ItemID]; held && d.Action == ActionHold && d.Reason == obsHold.ReasonCode() {
			row.Why = obsHold.WhyText()
			row.Mover = obsHold.Action
		}
		switch d.Reason {
		case ReasonEvalFailed, ReasonJudgeUnreadable, ReasonJudgeDefectiveMismatch, ReasonJudgeCloseRefused:
			detail, err := judgeFailureDetail(r, it.ItemID, d.Reason)
			if err != nil {
				return answer, err
			}
			if detail != "" {
				row.Why += ": " + detail
			}
		}
		liveWorker := len(liveWorkers) != 0
		var closedBlockers []string
		ownLaneReason := ""
		switch {
		case liveWorker:
			// The item's own run is doing the work, not blocking it.
		case d.Reason == ReasonQuestionRemoved:
			ref := conflicts[it.ItemID].QuestionRef
			row.WaitingOn = append(row.WaitingOn, ref)
			row.Why += ": " + ref + ": the question was removed without a ruling"
			row.Mover = "restore " + ref + " under the item's block and land it"
		case d.Reason == ReasonQuestionOpen && d.QuestionID != "":
			row.WaitingOn = append(row.WaitingOn, d.QuestionID)
		case (d.Reason == ReasonBackendClosed || strings.HasPrefix(d.Reason, ReasonBackendMissing) || d.BackendHoldCause != "") && d.DeferredBy != "":
			row.WaitingOn = append(row.WaitingOn, d.DeferredBy)
		case (d.Reason == ReasonDeskCapacity || d.Reason == ReasonDocumentDeskBusy || d.Reason == ReasonForkHeld || d.Reason == ReasonPathHeld || d.Reason == ReasonTrunkBroken || d.Reason == ReasonFixerPackageBusy || d.Reason == "awaits-rewrite" || strings.HasPrefix(d.Reason, ReasonRedCap+": ")) && d.DeferredBy != "":
			row.WaitingOn = append(row.WaitingOn, d.DeferredBy)
		case (d.Reason == ReasonDiagnosisTicketHeld || d.Reason == ReasonDiagnosisFleetSuspended) && d.DeferredBy != "":
			row.WaitingOn = append(row.WaitingOn, "diagnosis ticket "+d.DeferredBy)
			row.Why = "blocked by diagnosis ticket " + d.DeferredBy
			row.tableReason = row.Why
			row.Mover = "clear diagnosis ticket " + d.DeferredBy
		case d.Reason == ReasonOwnerOnlyOwed && it.OwnerOwed != nil:
			row.Why, row.Mover = it.OwnerOwed.Explanation(), it.OwnerOwed.Mover()
		case d.Reason == ReasonBlocked:
			var waitingLabels []string
			for _, edge := range edges[it.ItemID] {
				if !edgeSatisfied(def, edge.Kind, states[edge.Target], findings[edge.Target]) {
					row.WaitingOn = append(row.WaitingOn, edge.Target)
					waitingLabels = append(waitingLabels, edge.Target+" ("+edge.Kind+")")
					if edge.Kind != item.EdgeKindAfter && closedState(def, states[edge.Target]) {
						closedBlockers = append(closedBlockers, edge.Target)
					}
				}
			}
			if len(row.WaitingOn) > 0 {
				row.Why += ": waiting on " + strings.Join(waitingLabels, ", ")
				if len(closedBlockers) > 0 {
					row.Why += "; " + strings.Join(closedBlockers, ", ") + " closed without landing"
				}
			}
		case d.Reason == ReasonConflictDesign && d.DeferredBy != "":
			rec, err := terminalRecord(r, d.DeferredBy)
			if err != nil {
				return answer, err
			}
			exit := ""
			if rec != nil && rec.ExitCode != nil {
				exit = fmt.Sprintf(" (exit %d)", *rec.ExitCode)
			}
			row.Why = "design run " + d.DeferredBy + " was interrupted" + exit + " without answering"
			row.tableReason = row.Why
			if slices.ContainsFunc(offered, func(lane string) bool {
				return !tick.OutLanes[lane] && !strings.HasPrefix(lane, "desk-") && (it.Express || !isExpressLane(lane))
			}) {
				row.Mover = "restart design when an eligible lane is free"
			} else {
				row.Class = "needs you"
				row.Mover = "offer an eligible lane with --lanes so drain can restart design"
			}
		case d.Action == ActionHold && (d.Reason == ReasonConflictDesign || d.Reason == ReasonConflictOwner || d.Reason == ReasonConflictWhale) && d.ConflictID != "":
			row.WaitingOn = append(row.WaitingOn, d.ConflictID)
			if (d.Reason == ReasonConflictOwner || d.Reason == ReasonConflictWhale) && d.DeferredBy != "" {
				row.WaitingOn = append(row.WaitingOn, "design run "+d.DeferredBy)
			}
		case d.Action == ActionRetry && d.RetryID != "" && (work == nil || work.Done || (work.Candidate == nil && work.Decision.RunRequest != nil && work.Decision.RunRequest.RunID == d.SupersedesRunID)):
			exp := explainHoldRetryStatus(holdlifecycle.StateRetryAuthorized, d, work, details.RetryLaneWait[it.ItemID])
			row.Why = exp.Why
			row.tableReason = exp.TableReason
			row.Mover = exp.Mover
		case d.Reason == ReasonAgentLimit:
			runs := splitDeferredRuns(d.DeferredBy)
			if excluded := refusedLaneWaits(configured, it.Express, refused); len(excluded) != 0 {
				row.tableReason = "waiting for lane capacity (lanes out of rotation)"
				row.WaitingOn = append(runs, excluded...)
				row.Why = row.tableReason + ": " + strings.Join(row.WaitingOn, "; ")
				break
			}
			row.WaitingOn = append(row.WaitingOn, runs...)
			if details.RetryLaneWait[it.ItemID] {
				exp := explainHoldRetryStatus(holdlifecycle.StateRetryAuthorized, d, work, true)
				row.Why = exp.Why
				row.tableReason = exp.TableReason
				if len(row.WaitingOn) > 0 {
					row.Why += ": " + strings.Join(row.WaitingOn, "; ")
				}
			} else if works[it.ItemID] != nil && !works[it.ItemID].Done && !works[it.ItemID].LaneReleased && works[it.ItemID].Candidate != nil {
				row.Why += ": waiting for an ordinary agent slot to judge"
				ownLaneReason = "candidate awaits judge slot"
			}
		case d.Reason == ReasonExclusiveBusy || d.Reason == ReasonExclusiveActive || d.Reason == ReasonExclusiveWaiting:
			runs := splitDeferredRuns(d.DeferredBy)
			row.WaitingOn = append(row.WaitingOn, runs...)
			if len(row.WaitingOn) > 0 {
				row.Why = d.Reason + ": " + strings.Join(row.WaitingOn, "; ")
			}
		case d.Reason == ReasonWorktreeBound:
			runs := splitDeferredRuns(d.DeferredBy)
			row.WaitingOn = append(row.WaitingOn, runs...)
			if len(runs) > 0 {
				row.Mover = strings.Join(runs, ", ")
			}
		case d.Reason == ReasonNoLane && details.RetryLaneWait[it.ItemID]:
			lanes, laneLeases := offered, leases
			if d.LaneID != "" {
				lanes = []string{d.LaneID} // a retained candidate needs its own lane
				if !slices.Contains(offered, d.LaneID) {
					laneLeases, err = activeLeases(r, at, lanes)
					if err != nil {
						return answer, err
					}
				}
			}
			exp := explainHoldRetryStatus(holdlifecycle.StateRetryAuthorized, d, work, true)
			row.Why = exp.Why
			row.tableReason = exp.TableReason
			row.WaitingOn = laneWaitHolders(lanes, it.Express, busy, works, laneLeases, assigned, details.WorkerLanes)
			if len(row.WaitingOn) == 0 {
				row.Why += ": no eligible lanes offered"
				row.WaitingOn = append(row.WaitingOn, "offer an eligible lane with --lanes")
			} else {
				row.Why += ": " + strings.Join(row.WaitingOn, "; ")
			}
		case d.Reason == ReasonNoLane && d.Returned != nil && d.Returned.Cause == ReasonEvalFailed && d.LaneID != "":
			row.WaitingOn = append(row.WaitingOn, d.LaneID)
			row.Why += ": own lane " + d.LaneID + " holds the offered commit; waiting for that lane to become available"
		case d.Reason == ReasonNoLane && works[it.ItemID] != nil && !works[it.ItemID].Done && !works[it.ItemID].LaneReleased && d.LaneID != "":
			ownLeases, leaseErr := activeLeases(r, at, []string{d.LaneID})
			if leaseErr != nil {
				return answer, leaseErr
			}
			paused, pauseErr := pausedPendingWork(r, works[it.ItemID])
			if pauseErr != nil {
				return answer, pauseErr
			}
			if paused && (works[it.ItemID].LaneBusyByOther || (works[it.ItemID].ReopenedPausedJudge && len(ownLeases) > 0)) {
				row.WaitingOn = append(row.WaitingOn, d.LaneID)
			} else if paused && len(ownLeases) == 0 && !tick.OutLanes[d.LaneID] && !documentDesk(d.LaneID) {
				for _, lane := range offered {
					if lane == d.LaneID {
						continue
					}
					if busy[lane] || assigned[lane] != "" {
						row.WaitingOn = append(row.WaitingOn, lane)
					}
				}
				var extraLanes []string
				for _, work := range works {
					if work == nil || work.Done || work.LaneReleased {
						continue
					}
					lane := work.Decision.LaneID
					if lane == "" || lane == d.LaneID || slices.Contains(offered, lane) || documentDesk(lane) || tick.OutLanes[lane] {
						continue
					}
					live, liveErr := liveDrainingWorker(r, work, at)
					if liveErr != nil {
						return answer, liveErr
					}
					if live && !slices.Contains(extraLanes, lane) {
						extraLanes = append(extraLanes, lane)
					}
				}
				slices.Sort(extraLanes)
				row.WaitingOn = append(row.WaitingOn, extraLanes...)
				if len(row.WaitingOn) == 0 {
					row.WaitingOn = append(row.WaitingOn, "offer a lane with --lanes")
				}
				row.Why += ": paused on " + d.LaneID + ", waiting for a lane to free"
				break
			}
			// Work that still holds its lane continues only in that worktree: it is held
			// behind that lane's lease (its run, or its examination), not by the others.
			row.WaitingOn = append(row.WaitingOn, d.LaneID)
			if !paused {
				if len(ownLeases) > 0 && ownLeases[0].RunID != "" {
					holder := ownLeases[0].RunID
					isJudge, judgeErr := isJudgeRunForItem(r, holder, it.ItemID, d.LaneID)
					if judgeErr != nil {
						return answer, judgeErr
					}
					var waitDetail string
					switch {
					case isJudge && works[it.ItemID].Candidate != nil && works[it.ItemID].Candidate.RebasedFromHead != "":
						waitDetail = fmt.Sprintf("re-judgment run %s holds %s", holder, d.LaneID)
						ownLaneReason = "candidate awaits re-judgment"
					case isJudge:
						waitDetail = fmt.Sprintf("judge run %s holds %s", holder, d.LaneID)
						ownLaneReason = "candidate awaits judge"
					case works[it.ItemID].Decision.RunRequest != nil && holder == works[it.ItemID].Decision.RunRequest.RunID:
						waitDetail = fmt.Sprintf("examination lease %s holds %s", holder, d.LaneID)
						ownLaneReason = "candidate awaits examination"
					default:
						waitDetail = fmt.Sprintf("run %s holds %s", holder, d.LaneID)
						ownLaneReason = "lane leased by " + holder
					}
					row.Why += ": " + waitDetail
				} else if works[it.ItemID].Candidate != nil {
					if works[it.ItemID].LaneBusyByOther {
						row.Why += ": " + d.LaneID + " is busy with another run"
						ownLaneReason = "waiting for " + d.LaneID + " to free"
					} else {
						row.Why += ": waiting for an ordinary agent slot to judge"
						ownLaneReason = "candidate awaits judge slot"
					}
				}
			}
			if !documentDesk(d.LaneID) && !slices.Contains(configured, d.LaneID) && d.LaneID != it.ItemID {
				// The lane is above the loop's count: the loop keeps serving it until this
				// work lands or is released, and offers it nothing new (drainingLanes).
				sep := ": "
				if strings.Contains(row.Why, ":") {
					sep = "; "
				}
				row.Why += sep + "lane " + d.LaneID + " is draining: above the loop's lane count, it finishes " + it.ItemID + " and takes nothing new"
			}
		case d.Reason == ReasonNoLane:
			if excluded := refusedLaneWaits(configured, it.Express, refused); len(excluded) != 0 {
				row.tableReason = "waiting for lane capacity (lanes out of rotation)"
				row.WaitingOn = append(laneWaitHolders(offered, it.Express, busy, works, leases, assigned, details.WorkerLanes), excluded...)
				row.Why = row.tableReason + ": " + strings.Join(row.WaitingOn, "; ")
				break
			}
			for _, lane := range offered {
				if busy[lane] || assigned[lane] != "" {
					row.WaitingOn = append(row.WaitingOn, lane)
				}
			}
			if len(row.WaitingOn) == 0 {
				row.WaitingOn = append(row.WaitingOn, "offer a lane with --lanes")
			}
		case d.RunRequest != nil && d.From == "running":
			row.WaitingOn = append(row.WaitingOn, d.RunRequest.RunID)
		case d.From == "candidate" && d.Reason != ReasonGateReplay:
			row.WaitingOn = append(row.WaitingOn, candidateWaitingFor(work, d, it.JudgeMode))
		case (d.Reason == ReasonRetryJudged || d.Reason == ReasonRetryUnjudged) && d.SupersedesRunID != "":
			exp := explainHoldRetryStatus(holdlifecycle.StateRetryRefused, d, work, false)
			if exp.WaitingOnRunID != "" {
				row.WaitingOn = append(row.WaitingOn, exp.WaitingOnRunID)
			}
		}
		if d.Reason == ReasonBackendWindow && d.ConflictID != "" && policy != nil && d.BackendHoldCause == "" {
			seat := d.Seat
			for _, name := range policy.SeatList(seat) {
				if reset, shut := windows[name]; shut {
					row.WaitingOn = append(row.WaitingOn, name+" reopens "+reset.Format(time.RFC3339))
				}
			}
			row.Why += ": seat " + seat + "; " + strings.Join(row.WaitingOn, ", ")
		}
		if len(row.WaitingOn) > 0 && d.Reason != ReasonQuestionRemoved {
			row.Mover = strings.Join(row.WaitingOn, ", ")
		}
		if d.BackendHoldCause != "" {
			row.Why += ": " + d.DeferredBy + ": " + d.BackendHoldCause
			row.Mover = d.BackendHoldMover
		}
		if liveWorker {
			locations, movers := []string{}, []string{}
			for _, worker := range liveWorkers {
				location := worker.id + " on " + d.LaneID
				movers = append(movers, "worker "+location)
				if worker.resumed {
					location += " (resumed)"
				}
				locations = append(locations, location)
			}
			row.Why += ": " + strings.Join(locations, ", ")
			row.Mover = strings.Join(movers, ", ")
			if observation.foreign {
				if len(d.Parallel) != 0 {
					row.Mover = "reader group on " + d.LaneID + " (individual processes are not observable here)"
					row.Why = d.Reason + ": unsettled reader claims: " + strings.Join(locations, ", ") + "; individual processes are not observable here"
				} else {
					row.Why += "; worker process is not observable here"
					row.Mover += " (worker process is not observable here)"
				}
			}
			if conflicts[it.ItemID].HasIndependentWait(waiting) {
				next := "; next dispatch waits on " + waiting.Waiter + ": " + waiting.Reason
				row.Why += next
				row.Mover += next // The queue-wide CLI table only shows the mover.
			}
			// Unbounded worker and examination leases have the same shape.
			// Here the pending work identifies the worker as the holder.
			if examining[d.LaneID] {
				delete(examining, d.LaneID)
				answer.Summary.LanesExamining--
				answer.Summary.LanesWorkers++
			}
			if tick.StorePath != "" && work.LoopID != "" {
				var presenceErr error
				if !lookedForLoop {
					runningLoop, err = findLiveLoopSession(r, tick.StorePath, at)
					if err != nil {
						if errors.Is(err, ErrLoopPresenceUnknown) {
							presenceErr = err
						} else {
							return answer, err
						}
					}
					lookedForLoop = true
				}
				var earlierRuns []string
				for _, worker := range liveWorkers {
					predates, err := segmentPredatesReplacement(r, runningLoop, work.LoopID, worker.startedAt)
					if err != nil {
						return answer, err
					}
					if predates {
						earlierRuns = append(earlierRuns, worker.id)
					}
				}
				if presenceErr != nil {
					row.Why += "; " + presenceErr.Error()
				} else if len(earlierRuns) != 0 {
					timing := "; worker dispatch or resume precedes the current loop: " + strings.Join(earlierRuns, ", ")
					next := "; drain waits for its recorded finish"
					if len(earlierRuns) > 1 {
						next = "; drain acts on recorded worker finishes"
					}
					if observation.foreign && len(d.Parallel) != 0 {
						timing = "; reader allocations precede the current loop"
						next = "; drain acts on recorded worker finishes"
					}
					continuation := "; timing does not establish takeover"
					if observation.faces != nil {
						continuation = "; the observed worker continues executing its recorded segment; timing does not establish historical takeover"
						if confirmedReplacement(work.Owner, observation.endedAt, runningLoop) {
							continuation = "; the worker continues executing; the replacement loop does not take over that execution"
						}
					}
					why := timing + continuation + next
					row.Why += why
					row.Mover += why // The queue-wide CLI table has no separate explanation column.
				}
			}
		}
		if len(closedBlockers) > 0 {
			allDefectiveSibling := false
			if partMem, isPart := partIndex[it.ItemID]; isPart {
				allDefectiveSibling = true
				for _, b := range closedBlockers {
					bMem, ok := partIndex[b]
					if !ok || bMem.ParentID != partMem.ParentID || bMem.Part.Required == nil || !*bMem.Part.Required || len(bMem.Part.ReplacedBy) > 0 || !item.IsDefectiveClose(states[b], closeReasons[b]) {
						allDefectiveSibling = false
						break
					}
				}
				if allDefectiveSibling {
					cst := splitStates[partMem.ParentID]
					if cst.Held != nil {
						row.Class, row.Mover = splitClosingHoldPresentation(cst.Held)
						row.Why = cst.Held.Reason
					} else {
						row.Class = "waits on work"
						row.Mover = "design"
						row.Why = "waiting on design seat to replace defective required part (" + strings.Join(closedBlockers, ", ") + ")"
					}
				}
			}
			if !allDefectiveSibling {
				row.Class = "needs you"
				row.Mover = "remove the dependency or reopen the closed item (" + strings.Join(row.WaitingOn, ", ") + ")"
			}
		}
		if d.Reason == ReasonBlocked || d.Reason == ReasonToolingDefect {
			if waiting != nil && waiting.Source == item.SplitWaitSource {
				required, err := item.SplitRequiredParts(r, it.ItemID)
				if err != nil {
					return WhyAnswer{}, readFailure(err)
				}
				if err := splitWait(r, &row, it.ItemID, required, states, def); err != nil {
					return WhyAnswer{}, readFailure(err)
				}
			} else if waiting != nil && waiting.Waiter != "" {
				row.Class, row.Mover, row.Why = "waits on work", waiting.Waiter, waiting.Reason
				row.ClassSource = "store"
				if surfacedBlockerHeldWait(*waiting) {
					if depID, ok := strings.CutPrefix(waiting.Waiter, "item:"); ok && depID != "" {
						row.Mover = depID
						row.Why = waiting.Reason + " (waiting on " + depID + ")"
					}
				}
				if !slices.Contains(row.WaitingOn, waiting.Waiter) {
					row.WaitingOn = append(row.WaitingOn, waiting.Waiter)
				}
				if depID, ok := strings.CutPrefix(waiting.Waiter, "item:"); ok {
					if _, known := states[depID]; !known {
						if err := readMissingItemStates(r, states, []string{depID}); err != nil {
							return answer, err
						}
					}
				}
				if waiting.Waiter == "owner" {
					row.Class = "needs you"
				} else if depID, ok := strings.CutPrefix(waiting.Waiter, "item:"); ok {
					depID = resolveReplacedTarget(def, states, findings, replaces, depID)
					if closedState(def, states[depID]) {
						row.Class = "needs you"
						row.Why = depID + " closed without landing"
						if strings.TrimSpace(waiting.Reason) != "" {
							row.Why += ": " + waiting.Reason
						}
						row.Mover = "remove the dependency or reopen the closed item (" + depID + ")"
						if testFixHeldWait(*waiting) {
							cmd, cmdErr := testFixClosedRetryCommand(r, it.ItemID, work)
							if cmdErr != nil {
								row.Why += "; lookup error: " + cmdErr.Error()
							} else if cmd != "" {
								row.Mover = cmd
							}
						}
					} else if testFixHeldWait(*waiting) && finishedState(def, states[depID]) && states[depID] != StateLanded {
						row.Class = "needs you"
						row.Why = depID + " finished without landing (" + states[depID] + ")"
						if strings.TrimSpace(waiting.Reason) != "" {
							row.Why += ": " + waiting.Reason
						}
						cmd, cmdErr := testFixClosedRetryCommand(r, it.ItemID, work)
						if cmdErr != nil {
							row.Why += "; lookup error: " + cmdErr.Error()
							row.Mover = "remove the dependency or reopen the closed item (" + depID + "); lookup error: " + cmdErr.Error()
						} else if cmd != "" {
							row.Mover = cmd
						} else {
							row.Mover = "remove the dependency or reopen the closed item (" + depID + ")"
						}
					} else if len(closedBlockers) > 0 {
						row.Why += "; " + strings.Join(closedBlockers, ", ") + " closed without landing"
					}
				} else if len(closedBlockers) > 0 {
					row.Why += "; " + strings.Join(closedBlockers, ", ") + " closed without landing"
				}
			}
		}
		if d.Action == ActionHold && (d.Reason == ReasonConflictDesign || d.Reason == ReasonConflictOwner || d.Reason == ReasonConflictWhale) && d.BlockConflict != nil {
			row.Mover += "; " + d.BlockConflict.WaitingOn
		}
		if work := works[it.ItemID]; d.Reason == ReasonRepairStagingFailed && work != nil && work.RepairHold != nil {
			row.Why = d.Reason + ": " + work.RepairHold.Cause
			row.Mover = work.RepairHold.NextAction
		}
		if c := d.BlockConflict; c != nil && c.TriageVersion != "" {
			row.Why += ": " + c.Text
			if c.WaitingOn == "owner" {
				if landedItems[it.ItemID] {
					row.Mover = "the owner; answer the conflict"
				} else {
					row.Mover = "the owner; close the item or answer the conflict"
				}
			} else {
				row.Mover = "triage on the design seat"
			}
		}
		if work != nil && !work.Done && d.Action == ActionHold && !liveWorker {
			row.LaneStatus = "kept"
			if work.LaneReleased {
				row.LaneStatus = "released"
			} else {
				row.LaneReason = work.LaneKeepReason
				if row.LaneReason == "" {
					row.LaneReason = candidateKeepReason(work, d.Reason)
				}
				if row.LaneReason != "" && d.Reason == ReasonDecisionCollision && work.Candidate == nil && work.Decision.RunRequest != nil {
					row.LaneReason = fmt.Sprintf("%s still owns %s: %s", work.Decision.RunRequest.RunID, work.Decision.LaneID, row.LaneReason)
				}
				if row.LaneReason == "" && ownLaneReason != "" {
					row.LaneReason = ownLaneReason
				}
				if row.LaneReason == "" {
					row.LaneReason = "candidate awaits pin verification and lane release"
				}
			}
			row.Why += "; lane " + row.LaneStatus
			if row.LaneReason != "" {
				row.Why += ": " + row.LaneReason
			}
		}
		if (d.Reason == ReasonTrunkBroken || d.Reason == ReasonFixerPackageBusy) && d.DeferredBy != "" {
			detail, owner, err := TrunkFixerWait(r, d.DeferredBy)
			if err != nil {
				return answer, err
			}
			row.Why += ": " + detail
			row.Mover = detail
			if owner {
				row.Class = "needs you"
			}
		}
		if d.Workflow != nil {
			if liveWorker && len(d.Parallel) != 0 && observation.faces != nil {
				if len(liveWorkers) == 1 {
					row.Where += " / node " + liveWorkers[0].nodeID
				}
			} else {
				row.Where += " / node " + d.Workflow.Stages[d.NodeIndex].ID
			}
			outcomes, err := workflowOutcomes(r, d.ItemID, d.Attempt)
			if err != nil {
				return answer, err
			}
			passed := 0
			for _, outcome := range outcomes {
				if outcome == "passed" {
					passed++
				}
			}
			row.Why += fmt.Sprintf("; %d/%d nodes passed", passed, len(d.Workflow.Stages))
		}
		if planned.Action == ActionDispatch || planned.Action == ActionRetry {
			assigned[planned.LaneID] = planned.ItemID
		}
		if it.State == "closed" || it.State == "resolved-elsewhere" || it.State == StateLanded {
			row.Class, row.Mover = "done", "no further work: "+it.State
		}
		if it.State == StateLanded {
			row.Landing, err = item.CurrentLanding(r, it.ItemID)
			if err != nil {
				return answer, readFailure(err)
			}
		}
		if d.Action == ActionHold && row.Class != "done" {
			if d.Reason == ReasonQuestionOpen && d.QuestionID != "" {
				row.Mover = "owner; answer " + it.DesignDoc + "#" + d.QuestionID
				if questions != nil {
					if doc, err := questions.Document(it.DesignDoc); err == nil {
						for _, q := range doc.Questions {
							if q.ID == d.QuestionID && q.Title != "" {
								row.Why += ": " + q.Title
							}
						}
					}
				}
				answer.Summary.OwnerWaiting++
			} else if obsHold, held := obstacleHolds[it.ItemID]; held && d.Reason == obsHold.ReasonCode() {
				row.Mover = obsHold.MoverText()
				switch obsHold.Mover {
				case "owner":
					row.Class = "needs you"
					answer.Summary.OwnerWaiting++
				case "design seat":
					row.Class = "waits on work"
					answer.Summary.DesignNext++
				default:
					row.Class = "waits on work"
					answer.Summary.DrainNext++
				}
			} else if d.Reason == ReasonNotDue {
				// Not-due items wait on the clock and are counted only in Summary.NotDue.
			} else if row.Class == "parked" {
				// Parked items count in neither drain nor owner-waiting.
			} else if d.Reason == ReasonOwnerOnlyOwed || (row.ClassSource == "store" && row.Mover == "owner") {
				answer.Summary.OwnerWaiting++
			} else if liveWorker {
				// The worker has the next move, not drain.
			} else if ((d.Reason == ReasonForkHeld || d.Reason == ReasonPathHeld || d.Reason == ReasonFixerPackageBusy) && d.DeferredBy != "") || (d.Reason == ReasonWorktreeBound && d.DeferredBy != "") || (row.ClassSource == "store" && row.Class == "waits on work" && row.Mover != "plan" && row.Mover != "design") {
				// A fork holder or named waiter is the mover, not the drain.
				// Planning waits still use their existing design-seat action below.
			} else {
				actor := "drain"
				if d.Reason == ReasonConflictDesign || d.Reason == ReasonDeskCapacity || d.Reason == ReasonDocumentDeskBusy || d.Reason == ReasonSplitCallDesign || d.Reason == ReasonRewriteCallDesign {
					actor = "design seat"
				}
				if row.Mover == "plan" || row.Mover == "design" || strings.Contains(row.Mover, "design seat") {
					actor = "design seat"
				}
				if row.Mover == "owner" || row.Mover == "the owner" || strings.HasPrefix(row.Mover, "owner;") || strings.HasPrefix(row.Mover, "the owner;") || d.Reason == ReasonNoPolicy {
					actor = "owner"
				}
				if d.Reason == ReasonConflictOwner {
					c := conflicts[it.ItemID]
					isReq, _ := isFiledRequest(r, it.ItemID)
					hasLanded := landedItems[it.ItemID]
					switch {
					case IsGeneratedItem(it.ItemID):
						// A generated item never has a document, so it is never triaged for one: it
						// reaches the owner only by the loop's written question or an objection naming
						// him (reportedBlock). Show that question, not triage wording.
						actor = "owner"
						if q := loopOwnerQuestion(c.Text); q != "" {
							if hasLanded {
								q = obstacles.StripCloseRemedy(q)
							}
							row.Why += ": " + q
						} else {
							row.Why += ": run " + c.RunID + "'s report names the owner as its next actor (conflict " + c.ConflictID + ")"
						}
						if hasLanded {
							cmd, cmdErr := acceptedConflictRetryCommand(r, it.ItemID, c)
							if cmdErr != nil {
								row.Why += "; lookup error: " + cmdErr.Error()
								row.Mover = "answer conflict " + c.ConflictID + "; lookup error: " + cmdErr.Error()
							} else if cmd != "" {
								row.Mover = "answer conflict " + c.ConflictID + " with " + cmd
							} else {
								row.Mover = "answer conflict " + c.ConflictID
							}
						} else {
							row.Mover = "answer conflict " + c.ConflictID + ", or close the item (tillr item close --item " + it.ItemID + ")"
						}
					case len(c.CitedDecisions) > 0 && !IsGeneratedItem(it.ItemID):
						actor = c.Mover
						if actor == "operator" {
							actor = "drain"
						} else if actor != "drain" && actor != "owner" {
							actor = "owner"
						}
						reqWordsBytes, _ := item.RequestWords(r, it.ItemID)
						reqWords := strings.ToValidUTF8(string(reqWordsBytes), "\uFFFD")
						filedBy := c.FiledBy
						if filedBy == "" {
							filedBy, _ = item.RequestFiler(r, it.ItemID)
						}
						obs := parseObstacle(workerConflictReport(c.Text))
						evidence := strings.TrimSpace(obs.Field("EVIDENCE"))
						if evidence == "" {
							evidence = firstParagraph(c.Text)
						}
						cmd, cmdErr := acceptedConflictRetryCommand(r, it.ItemID, c)
						if cmdErr != nil {
							row.Why += "; lookup error: " + cmdErr.Error()
							row.Mover = "lookup error: " + cmdErr.Error()
							break
						}
						infos := make([]settleddecisions.CitedInfo, 0, len(c.CitedDecisions))
						for _, cd := range c.CitedDecisions {
							infos = append(infos, settleddecisions.CitedInfo{
								ID:             cd.ID,
								Authority:      cd.Authority,
								Source:         cd.Source,
								Summary:        cd.Summary,
								NamedInRequest: cd.NamedInRequest,
							})
						}
						whyDetail, moverAction := settleddecisions.FormatConflict(settleddecisions.ConflictFormatInput{
							ItemID:       it.ItemID,
							FiledBy:      filedBy,
							RequestWords: reqWords,
							BodyRef:      c.BodyRef,
							RunID:        c.RunID,
							Actor:        actor,
							Evidence:     evidence,
							RetryCmd:     cmd,
							HasLanded:    hasLanded,
							Decisions:    infos,
						})
						row.Why = whyDetail
						row.Mover = moverAction
						row.FiledBy = filedBy
						row.RequestWords = reqWords
						row.CitedDecisions = c.CitedDecisions
						row.ConflictRunID = c.RunID
						row.ConflictEvidence = evidence
					case isReq:
						cmd, cmdErr := acceptedConflictRetryCommand(r, it.ItemID, c)
						if obs := parseObstacle(workerConflictReport(c.Text)); obs.Kind == ObstacleOwner && obs.Field("QUESTION") != "" {
							actor = "owner"
							row.Why += ": " + collapseSingleLine(obs.Field("QUESTION"))
							if cmdErr != nil {
								row.Why += "; lookup error: " + cmdErr.Error()
								row.Mover = "lookup error: " + cmdErr.Error()
							} else if hasLanded {
								row.Mover = "answer with " + cmd
							} else {
								row.Mover = "answer with " + cmd + ", or close the item (tillr item close --item " + it.ItemID + ")"
							}
						} else {
							actor = "drain"
							para := firstParagraph(c.Text)
							if hasLanded {
								para = obstacles.StripCloseRemedy(para)
							}
							row.Why += ": " + para
							if cmdErr != nil {
								row.Why += "; lookup error: " + cmdErr.Error()
								row.Mover = "lookup error: " + cmdErr.Error()
							} else if hasLanded {
								row.Mover = "deliver a revised instruction with " + cmd
							} else {
								row.Mover = "deliver a revised instruction with " + cmd + ", or close the item (tillr item close --item " + it.ItemID + ")"
							}
						}
					case c.BodyRef == "":
						actor, row.Why = "drain", row.Why+": no document exists; name or triage one for "+it.ItemID
						row.Mover = "name or triage the item's document"
					case strings.Contains(strings.ToLower(ownerReport(c)), "stale") || strings.Contains(strings.ToLower(ownerReport(c)), "restage"):
						actor, row.Mover = "drain", "repair the staging fault; no owner choice was reported"
					default:
						if _, ok := item.OwnerDecision(ownerReport(c)); ok {
							actor, row.Mover = "drain", "convert the decision into a gated document question (--migrate-owner-questions)"
						} else {
							actor, row.Mover = "drain", "request the design seat's question and alternatives, or resolve the recorded hold"
						}
					}
				}
				if strings.HasPrefix(d.Reason, ReasonRunLinkMissing) {
					runID, whyDetail, moverAction, holdErr := runLinkMissingHold(r, it.ItemID, d.SupersedesRunID)
					actor = "operator"
					if runID != "" {
						row.WaitingOn = append(row.WaitingOn, runID)
					}
					if holdErr != nil {
						row.Why += "; lookup error: " + holdErr.Error()
						row.Mover = "lookup error: " + holdErr.Error()
					} else {
						if row.Why == ReasonRunLinkMissing {
							row.Why = ReasonRunLinkMissing + ": " + whyDetail
						} else {
							// The planner already named what it found; the retry command follows it.
							row.Why += "; " + whyDetail
						}
						row.Mover = moverAction
					}
				}
				if d.Reason == ReasonRewriteCallDesign {
					row.Mover = "design"
				} else if d.Reason == ReasonQuestionRemoved {
					row.Mover = actor + "; " + row.Mover
				} else if !details.RetryLaneWait[it.ItemID] || d.Reason != ReasonNoLane {
					row.Mover = actor + "; " + nextActorAction(row.Mover)
				}
				switch actor {
				case "owner":
					row.Class = "needs you"
					answer.Summary.OwnerWaiting++
				case "drain":
					answer.Summary.DrainNext++
				case "design seat":
					answer.Summary.DesignNext++
				}
			}
			if landedItems[it.ItemID] {
				row.Why = obstacles.StripCloseRemedy(row.Why)
				row.Mover = obstacles.StripCloseRemedy(row.Mover)
			}
		}
		// Keep the planner's decision for inspection. The loop's observation
		// describes the last claim of this offer; it does not veto a new claim.
		decline := declines[it.ItemID]
		declinedRunID := ""
		if d.RunRequest != nil {
			declinedRunID = d.RunRequest.RunID
		}
		declined, err := decline.AppliesTo(r, d.Action, d.DecisionID, d.LaneID, declinedRunID)
		if err != nil {
			return answer, readFailure(err)
		}
		if declined {
			row.tableReason = ""
			row.Reason, row.Class, row.ClassSource = whyDispatchDeclined, "waits on work", "loop"
			row.Why = "last dispatch on " + decline.LaneID + " declined: " + collapseSingleLine(decline.Reason)
			row.Since = "last dispatch refusal"
			row.Mover = decline.WaitingOn
			row.WaitingOn = []string{decline.WaitingOn}
			answer.Summary.Held[row.Reason]++
		} else if d.From == "running" {
			answer.Summary.Running++
		} else if d.Action != ActionHold {
			answer.Summary.CouldRun++
		} else if d.Reason == ReasonNotDue {
			answer.Summary.NotDue++
		} else {
			answer.Summary.Held[d.Reason]++
		}
		if c := conflicts[it.ItemID]; (d.Reason == ReasonConflictOwner || d.Reason == ReasonConflictWhale) && len(c.CitedDecisions) == 0 && strings.Contains(c.Text, repeatedObstacleMarker) {
			actor := c.WaitingOn
			if actor == "" {
				actor = repeatedObstacleActor(c)
			}
			row.Why = collapseSingleLine(c.Text)
			row.Mover = actor + "; resolve the recorded hold"
			cmd, cmdErr := acceptedConflictRetryCommand(r, it.ItemID, c)
			if cmdErr != nil {
				row.Why += "; lookup error: " + cmdErr.Error()
				row.Mover = actor + "; lookup error: " + cmdErr.Error()
			} else if cmd != "" {
				row.Mover = actor + "; answer with " + cmd
			}
			row.Mover += "; " + row.Why
		}
		if count := answerCounts[it.ItemID]; count > 0 {
			row.Mover += fmt.Sprintf("; answered obstacles: %d", count)
		}
		if steps := refusals[it.ItemID]; len(steps) > 0 {
			row.Refusals = steps
			row.Why += "; refusals: " + refusalStepsWords(steps)
		}
		if ns, ok := noSplitCalls[it.ItemID]; ok && ns.NoSplit != nil && ns.NoSplit.Reason != "" && d.Reason != ReasonSplitCallDesign {
			note := "no split: " + collapseSingleLine(ns.NoSplit.Reason)
			if row.tableReason != "" {
				row.tableReason += "; " + note
			} else if row.Reason != "" {
				row.tableReason = row.Reason + "; " + note
			} else {
				row.tableReason = note
			}
			if row.Why != "" {
				row.Why += "; " + note
			} else {
				row.Why = note
			}
		}
		row.Spend = spends[it.ItemID]
		linkedAlerts, err := watchlinks.LinkedAlertsForItem(r, it.ItemID)
		if err != nil {
			return answer, readFailure(err)
		}
		if len(linkedAlerts) > 0 {
			row.LinkedAlerts = linkedAlerts
		}
		if err := applyQuestionHolds(r, tick.Root, questions, it, d, &row); err != nil {
			return answer, readFailure(err)
		}
		if it.DesignDoc != "" && len(noticesByDoc[it.DesignDoc]) > 0 {
			row.DependencyNotices = noticesByDoc[it.DesignDoc]
		}
		row.StatusBucket = part.Of(it.ItemID)
		if row.StatusBucket == statepartition.BucketInvalid {
			for _, f := range part.Faults {
				if f.ItemID == it.ItemID {
					if row.Why != "" {
						row.Why += "; " + f.Reason
					} else {
						row.Why = f.Reason
					}
					break
				}
			}
		}
		if waits := conditionWaits[it.ItemID]; len(waits) > 0 {
			row.ConditionWaits = conditionWaitRefs(waits)
			condInputs = append(condInputs, conditionRowInput{
				ItemID:   it.ItemID,
				Place:    places[it.ItemID],
				Document: it.DesignDoc,
				Waits:    waits,
			})
		}
		answer.Rows = append(answer.Rows, row)
	}
	condRule := holdrules.For(ReasonConditionWait)
	answer.Conditions = buildConditionGroups(condInputs, tick.StorePath, ReasonConditionWait, condRule.Class, condRule.Mover)
	decorateSplitParents(&answer, splits, states, closeReasons, splitStates, def)
	decorateDeferrals(&answer, deferralSummaries, deferralOrigins)
	decorateForkHolds(&answer, items, works)
	decoratePathHolds(&answer)
	decorateReadyStepHolds(&answer, readyHolds, readyTransitions, at)
	current := make([]alarms.Hold, 0, len(answer.Rows))
	for _, row := range answer.Rows {
		d := row.Decision
		current = append(current, alarms.Hold{Item: row.ItemID, Lane: d.LaneID, Reason: row.Reason, Backends: d.DeferredBy, Judge: d.Seat == "review" && d.From == "candidate"})
	}
	answer.Alarms, err = alarms.Read(r, at, alarmPolicy(policy, time.Time{}), current...)
	if err != nil {
		return answer, readFailure(err)
	}
	if tick.StorePath != "" {
		if sideFallbacks, sideErr := alarms.ReadSideDutyFallbacks(tick.StorePath); sideErr == nil {
			answer.Alarms = append(answer.Alarms, sideFallbacks...)
		}
		if !lookedForLoop {
			runningLoop, err = findLiveLoopSession(r, tick.StorePath, at)
			if err != nil && !errors.Is(err, ErrLoopPresenceUnknown) {
				return answer, err
			}
		}
		alarm, restartLine, err := staleLoopBuild(r, tick.Root, tick.StorePath, runningLoop, works)
		if err != nil {
			return answer, err
		}
		if alarm != nil {
			answer.Alarms = append(answer.Alarms, *alarm)
		}
		answer.LoopRestartLine = restartLine
	}
	answer.Summary.Alarms = answer.Alarms
	hand, err := handaction.CountDay(r, at)
	if err != nil {
		return answer, readFailure(err)
	}
	answer.Summary.HandActions = map[string]int{}
	for kind, n := range hand {
		answer.Summary.HandActions[strconv.Itoa(int(kind))] = n
	}
	answer.NoOrderedWork = evaluateNoOrderedWork(answer.Summary, answer.Rows)
	hosted, err := ReadHostedCIStatus(context.Background(), r, tick.Root)
	if err != nil {
		return answer, readFailure(err)
	}
	answer.HostedCI = hosted
	return answer, nil
}

func evaluateNoOrderedWork(summary WhySummary, rows []WhyRow) *NoOrderedWorkStatus {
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

type workerObservation struct {
	endedAt sql.NullInt64
	foreign bool
	live    map[string]bool
	faces   map[string]bool
}

// Check the same process markers as the reaper. Do not infer absence while a
// session could still be launching, but for shared claims require an actual
// run face before naming a particular reader as the worker.
func observeWorkers(r *store.Reader, path string, work *pendingWork, live, faces *map[string]bool) (workerObservation, error) {
	var obs workerObservation
	if work == nil || work.Owner == nil || work.Examining || work.Examiner != nil || work.Ready || work.LoopID == "" {
		return obs, nil
	}
	err := r.QueryRow(`SELECT (SELECT ended_at FROM drain_sessions WHERE session_id = ?)`, work.LoopID).Scan(&obs.endedAt)
	if err != nil || (!obs.endedAt.Valid && len(work.Decision.Parallel) == 0) {
		return obs, err
	}
	here, err := currentLoopOwner()
	if err != nil {
		return obs, err
	}
	obs.foreign = work.Owner.Domain != here.Domain || work.Owner.UID != here.UID
	if !obs.foreign {
		if *live == nil {
			*live, *faces, err = liveRunProcessIDs(path)
			if err != nil {
				return obs, err
			}
		}
		obs.live, obs.faces = *live, *faces
	}
	return obs, nil
}

func whyPresentation(d Decision) (class, where, mover string) {
	if d.Reason == whyRunAwaitsRecovery {
		return "waits on work", "lane", "the loop reconciles the ended run and runs the step again on the next pass; nothing is needed from the operator"
	}
	if strings.HasPrefix(d.Reason, "prose-criteria-count: ") {
		return "needs you", "queue", "the owner; reconcile the original criteria"
	}
	if strings.HasPrefix(d.Reason, ReasonRedCap+": ") {
		return "waits on work", "land", "the heavy runner; prove trunk or file its fixer"
	}
	if d.Action == ActionHold && (d.Reason == ReasonBackendClosed || d.Reason == ReasonBackendWindow || strings.HasPrefix(d.Reason, ReasonBackendMissing)) {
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
	if d.Action != ActionHold {
		return "ready", where, "the next pass"
	}
	if strings.HasPrefix(d.Reason, "node-failed: ") {
		return "needs you", "lane", "inspect the named node and authorize a retry"
	}
	if strings.HasPrefix(d.Reason, ReasonStagingFailed+": ") {
		lane := strings.TrimPrefix(d.Reason, ReasonStagingFailed+": ")
		return "needs you", "lane", "correct the reported staging cause on " + lane + "; then tillr drain retry or clear the lane condition"
	}
	switch d.Reason {
	case "awaits-rewrite":
		return "waits on work", where, "the prose rewrite to land"
	case ReasonBlocked:
		return "waits on work", where, "the owner; clear the item's blocked state"
	case ReasonDeskCapacity, ReasonDocumentDeskBusy:
		return "waits on work", "desk", d.DeferredBy
	case ReasonForkHeld, ReasonPathHeld, ReasonFixerPackageBusy:
		return "waits on work", where, d.DeferredBy
	case ReasonNoLane:
		return "waits on work", where, "the next pass"
	case ReasonAgentLimit:
		return "waits on work", where, "a running ordinary agent to finish"
	case ReasonExclusiveBusy:
		return "waits on work", where, "running work to finish so the exclusive item can run solo"
	case ReasonExclusiveActive:
		return "waits on work", where, "the running exclusive item to finish"
	case ReasonExclusiveWaiting:
		return "waits on work", where, "an earlier exclusive item waiting for idle capacity"
	case ReasonWorktreeBound:
		mover := "the worktree disk check (disk budget reached): a running node holding a worktree to finish"
		if d.DeferredBy != "" {
			mover = d.DeferredBy
		}
		return "waits on work", where, mover
	case ReasonTrunkBroken:
		return "waits on work", "trunk", "the trunk fixer"
	case ReasonTrunkUnproved, ReasonTrunkProofPending:
		return "waits on work", "trunk", "the heavy runner; prove the trunk"
	case ReasonRepairStagingFailed:
		return "needs you", "land", "correct the reported staging cause"
	case ReasonJudgeUnreadable:
		return "needs a cause", "judge", "inspect the judge run"
	case ReasonEvalFailed:
		return "waits on work", "judge", "amend the candidate against the judge's reason"
	case ReasonGateFailed, ReasonRetryJudged:
		return "needs you", "gate", "inspect the verdict; tillr drain retry --help"
	case RefusalWordsMissing, RefusalWordsAltered, RefusalIdeaNoOutcome:
		return "needs a cause", "fence", "inspect the idea outcome and authorize a retry"
	case RefusalDesignZeroOQStageMismatch:
		return "waits on work", "design", "add an unanswered question directive or set status: accepted and stage: DECIDED"
	case RefusalLeftUndoneNotRequest:
		return "waits on work", "worker", "complete remaining criteria on the partial commit or report obstacle(kind: \"definition\")"
	case ReasonBoundaryScopeEscape:
		// Nothing in the loop acts on a boundary report, and a no-split answer leaves a
		// cohesive candidate the item's fence cannot hold, so the hold names the owner
		// and two commands that move it: widen the fence, or authorize another attempt.
		return "needs you", "fence", "owner; widen the item's allowed_paths to cover the whole change (tillr item apply), then tillr drain retry --item " + d.ItemID + "; or close the item"
	case StopHostBoundaryViolation:
		rule := holdrules.For(d.Reason)
		return rule.Class, rule.Where, rule.Mover
	case ReasonInfraExhausted:
		return "waits on work", "backend", "a successful tillr-drain probe-backend or a non-infrastructure run"
	case ReasonCommandFault:
		return "needs a cause", "lane", "repair the command process and authorize a retry"
	case ReasonQuestionRemoved:
		rule := holdrules.For(d.Reason)
		return rule.Class, rule.Where, rule.Mover
	case ReasonQuestionOpen:
		return "needs you", where, "answer the design question"
	case ReasonQuestionsUnknown:
		return "needs a cause", where, "restore the Vantage index command (--questions-cmd)"
	case ReasonDesignDocMissing:
		return "needs you", where, "restore the item's design document"
	case ReasonNoPolicy:
		return "needs you", where, "supply the loop's --policy file"
	case ReasonCharterSyncFailed:
		return "needs you", where, "owner; fix config/tillr/charter.json on trunk"
	case ReasonNoFence:
		return "needs you", where, "tillr item apply: give the item allowed_paths"
	case ReasonNotReady:
		return "needs you", where, "tillr item state: put the item in-queue"
	case ReasonConflictOwner:
		return "needs you", where, "the owner"
	case ReasonConflictWhale:
		return "waits on work", where, "whale"
	case ReasonConflictDesign:
		return "waits on work", where, "design"
	case ReasonSplitCallDesign, ReasonRewriteCallDesign, ReasonLeftUndoneDesign, ReasonVerifyRepeatedUnfixed:
		return "waits on work", where, "design"
	case ReasonFilingRead:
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

func splitDeferredRuns(deferredBy string) []string {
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

// candidateWaitingFor describes what an idle candidate is waiting for when nothing
// is currently acting on it, so drain why does not name the finished run as mover.
func candidateWaitingFor(work *pendingWork, d Decision, judgeMode string) string {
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

func nextActorAction(mover string) string {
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
	return fmt.Sprintf("summary: lanes %d/%d busy; reserved %d; workers %d; examining %d; running %d; could run now %d%s; owner-waiting %d; next [drain=%d, design seat=%d]; held [%s]; operator hand actions today [%s]", s.LanesBusy, s.LanesOffered, s.LanesReserved, s.LanesWorkers, s.LanesExamining, s.Running, s.CouldRun, notDueClause, s.OwnerWaiting, s.DrainNext, s.DesignNext, strings.Join(counts, ", "), s.handActionsLine())
}

func formatShortDuration(ms int64) string {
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

// loopOwnerQuestion is the last question the loop wrote into a conflict for the owner
// (generatedQuestion, generatedRepeatQuestion): the paragraph that starts with
// "Question for the owner". Empty when the conflict carries none.
func loopOwnerQuestion(text string) string {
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

type reportedWorker struct {
	id        string
	nodeID    string
	startedAt int64
	resumed   bool
}

// Report each actual worker without changing the planner's primary request,
// which identifies the pending group for dispatch and settlement. A sibling
// can keep the group's lease even if other claimed readers never started.
func reportLiveWorkers(r *store.Reader, work *pendingWork, d Decision, at time.Time, survivingRuns map[string]bool) ([]reportedWorker, error) {
	var workers []reportedWorker
	for _, node := range parallelNodes(d) {
		req := node.RunRequest
		if req == nil || (survivingRuns != nil && !survivingRuns[req.RunID]) {
			continue
		}
		segment := work.Resumes[req.RunID]
		continued, err := liveContinuation(r, segment, node, at)
		if err != nil {
			return nil, err
		}
		if continued {
			workers = append(workers, reportedWorker{id: req.RunID, nodeID: req.NodeID, resumed: true, startedAt: segment.At.UnixMilli()})
			continue
		}
		leased, err := activeWorkerLease(r, req, node.LaneID, at)
		if err != nil {
			return nil, err
		}
		if !leased {
			continue
		}
		rec, err := terminalRecord(r, req.RunID)
		if err != nil {
			return nil, err
		}
		if rec != nil {
			continue
		}
		worker := reportedWorker{id: req.RunID, nodeID: req.NodeID}
		if work.LoopID != "" {
			// Each reader has its own allocation, including readers replaced
			// under a new build while the group keeps the same lane lease.
			err := r.QueryRow(`SELECT COALESCE((SELECT ts FROM events WHERE kind = ? AND object_type = 'lane' AND object_id = ?
			 AND json_extract(payload, '$.run_id') = ? ORDER BY seq DESC LIMIT 1), 0)`,
				run.AllocateKind, node.LaneID, req.RunID).Scan(&worker.startedAt)
			if err != nil {
				return nil, err
			}
		}
		workers = append(workers, worker)
	}
	return workers, nil
}

// Session ordering is not evidence of a takeover or a decision not to take
// over. ended_at is when the old session was observed to end, possibly later.
func segmentPredatesReplacement(r *store.Reader, current *liveLoopSession, dispatchID string, segmentStartedAt int64) (bool, error) {
	if current == nil || current.id == dispatchID || segmentStartedAt == 0 || segmentStartedAt >= current.startedAt {
		return false, nil
	}
	var prior bool
	err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM drain_sessions WHERE session_id = ? AND started_at <= ? AND ended_at IS NOT NULL)`, dispatchID, segmentStartedAt).Scan(&prior)
	return prior, err
}

// With a locally observed prior segment, distinct local process identities
// distinguish its owner from the replacement, even if the replacement recorded
// the old session's end after starting. For the same process identity, require
// the closed-before-open session boundary of an in-place exec.
func confirmedReplacement(segmentOwner *LoopOwner, endedAt sql.NullInt64, current *liveLoopSession) bool {
	return segmentOwner != nil && current != nil && endedAt.Valid &&
		segmentOwner.Domain == current.owner.Domain && segmentOwner.UID == current.owner.UID &&
		(*segmentOwner != current.owner || endedAt.Int64 <= current.startedAt)
}

type liveLoopSession struct {
	id              string
	startedAt       int64
	lanes           []string
	owner           LoopOwner
	processPriority *ProcessPrioritySummary
}

type activeRestartBlocker struct {
	name      string
	startedAt time.Time
}

func activeCandidateGateStart(root, storePath, worktree, runID string) (time.Time, bool) {
	if runID == "" {
		return time.Time{}, false
	}
	dir := detachedGateDir(root, storePath, worktree, runID)
	if root == "" && storePath != "" && filepath.Base(filepath.Dir(storePath)) == TillrDir {
		loopDir := RunDir(filepath.Dir(filepath.Dir(storePath)), runID)
		if _, ok := readDetachedGateFace(loopDir); ok {
			dir = loopDir
		}
	}
	if d, ok := readDetachedGateDone(dir); ok && d.RunID == runID {
		return time.Time{}, false
	}
	face, ok := readDetachedGateFace(dir)
	if !ok || face.RunID != runID || face.StartedAtMS <= 0 {
		return time.Time{}, false
	}
	running, err := heavySupervisorRunning(face.PID, face.StartTicks)
	if err != nil || !running {
		return time.Time{}, false
	}
	return time.UnixMilli(face.StartedAtMS).UTC(), true
}

func activeRestartBlockers(r *store.Reader, root, storePath string, loop *liveLoopSession, works map[string]*pendingWork) ([]activeRestartBlocker, error) {
	var blockers []activeRestartBlocker
	for _, work := range works {
		if work == nil || work.Done || work.Decision.RunRequest == nil {
			continue
		}
		owner := work.Examiner
		if work.Examining && owner == nil {
			owner = work.Owner
		}
		if owner == nil || *owner != loop.owner {
			continue
		}
		runID := work.Decision.RunRequest.RunID
		worktree := ""
		if work.Candidate != nil {
			worktree = work.Candidate.Worktree
		}
		startedAt, ok := activeCandidateGateStart(root, storePath, worktree, runID)
		if !ok {
			continue
		}
		name := fmt.Sprintf("gate %s (%s)", work.Decision.ItemID, runID)
		if work.Decision.LaneID != "" {
			name = fmt.Sprintf("gate %s on %s (%s)", work.Decision.ItemID, work.Decision.LaneID, runID)
		}
		blockers = append(blockers, activeRestartBlocker{name: name, startedAt: startedAt})
	}
	rows, err := r.Query(`SELECT COALESCE(object_id, ''), ts, payload FROM events WHERE kind = ? AND ts >= ? ORDER BY seq ASC`, HeavyProgressKind, loop.startedAt)
	if err != nil {
		if !strings.Contains(err.Error(), "no such table") {
			return nil, readFailure(err)
		}
	} else {
		activeProofs := map[string]activeRestartBlocker{}
		for rows.Next() {
			var trunkID string
			var ts int64
			var payload []byte
			if err := rows.Scan(&trunkID, &ts, &payload); err != nil {
				rows.Close()
				return nil, readFailure(err)
			}
			var fact HeavyProgressFact
			if err := json.Unmarshal(payload, &fact); err != nil {
				continue
			}
			if trunkID == "" {
				trunkID = settings.DefaultTrunkBranch
			}
			switch fact.Phase {
			case "started":
				name := "trunk proof"
				if fact.TipSHA != "" {
					name = fmt.Sprintf("trunk proof at %s", shortSHA(fact.TipSHA))
				}
				activeProofs[trunkID] = activeRestartBlocker{name: name, startedAt: time.UnixMilli(ts).UTC()}
			case "ended":
				delete(activeProofs, trunkID)
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, readFailure(err)
		}
		rows.Close()
		for _, proof := range activeProofs {
			blockers = append(blockers, proof)
		}
	}
	sort.Slice(blockers, func(i, j int) bool {
		if !blockers[i].startedAt.Equal(blockers[j].startedAt) {
			return blockers[i].startedAt.Before(blockers[j].startedAt)
		}
		return blockers[i].name < blockers[j].name
	})
	return blockers, nil
}

func joinRestartBlockerNames(blockers []activeRestartBlocker) string {
	names := make([]string, len(blockers))
	for i, b := range blockers {
		names[i] = b.name
	}
	return strings.Join(names, ", ")
}

func restartCommand(storePath string) string {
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

// staleLoopBuild compares the loop session's start with the mtime of the
// executable serving why. This is the installed build the operator invoked;
// resolving it again through the launcher could itself build a different one.
// When no restart request is pending, why reports the alarm with the restart
// command. When a restart request is pending, why reports a status line while
// waiting behind a gate or proof that was already running when the request was
// filed; if a gate or proof started after the request is running, the alarm
// stands and names it.
func staleLoopBuild(r *store.Reader, root, storePath string, loop *liveLoopSession, works map[string]*pendingWork) (*alarms.Alarm, string, error) {
	if loop == nil {
		return nil, "", nil
	}
	here, err := currentLoopOwner()
	if err != nil || loop.owner.Domain != here.Domain || loop.owner.UID != here.UID {
		return nil, "", nil // The recorded PID does not identify a process we can inspect here.
	}
	started := time.UnixMilli(loop.startedAt).UTC()
	installed, err := os.Stat("/proc/self/exe")
	if err != nil || !installed.ModTime().After(started) {
		return nil, "", nil
	}
	image, err := os.Stat(fmt.Sprintf("/proc/%d/exe", loop.owner.PID))
	if err != nil || os.SameFile(image, installed) {
		return nil, "", nil // A changed timestamp alone does not make the running build stale.
	}
	if dead, err := ownerDead(&loop.owner, here); err != nil || dead {
		return nil, "", nil // Recheck identity after reading the process's executable.
	}
	installedAt := installed.ModTime().UTC()
	builtAt := installedAt.Format(time.RFC3339Nano)
	restartState, err := restart.ReadState(r, restart.RoleDrain)
	if err != nil {
		return nil, "", readFailure(err)
	}
	if len(restartState.Pending) == 0 {
		return &alarms.Alarm{
			Kind: "stale-loop-build", Backend: "drain", Since: builtAt,
			Cause:   fmt.Sprintf("loop started at %s; installed tillr-drain was built at %s; no restart requested", started.Format(time.RFC3339Nano), builtAt),
			Clears:  "the running loop uses the installed build",
			Command: restartCommand(storePath),
		}, "", nil
	}
	req := restartState.Pending[len(restartState.Pending)-1]
	blockers, err := activeRestartBlockers(r, root, storePath, loop, works)
	if err != nil {
		return nil, "", err
	}
	var starving, waiting []activeRestartBlocker
	for _, b := range blockers {
		if b.startedAt.After(req.At) {
			starving = append(starving, b)
		} else {
			waiting = append(waiting, b)
		}
	}
	if len(starving) > 0 {
		return &alarms.Alarm{
			Kind: "stale-loop-build", Backend: "drain", Since: builtAt,
			Cause:   fmt.Sprintf("loop started at %s; installed tillr-drain was built at %s; restart starved by %s", started.Format(time.RFC3339Nano), builtAt, joinRestartBlockerNames(starving)),
			Clears:  "the running loop uses the installed build",
			Command: "no automatic restart",
		}, "", nil
	}
	if len(waiting) > 0 {
		line := fmt.Sprintf("loop restart: waiting for %s (loop started at %s; installed tillr-drain was built at %s)", joinRestartBlockerNames(waiting), started.Format(time.RFC3339Nano), builtAt)
		return nil, line, nil
	}
	return &alarms.Alarm{
		Kind: "stale-loop-build", Backend: "drain", Since: builtAt,
		Cause:   fmt.Sprintf("loop started at %s; installed tillr-drain was built at %s", started.Format(time.RFC3339Nano), builtAt),
		Clears:  "the running loop uses the installed build",
		Command: "no automatic restart",
	}, "", nil
}

// ErrLoopPresenceUnknown is returned when LiveLoopLanes or LiveLoopProcessPriority
// cannot check whether a recorded loop session's process is still live.
var ErrLoopPresenceUnknown = errors.New("loop presence unknown")

// LiveLoopLanes returns the lane set recorded by a currently live loop session for
// storePath, if any.
func LiveLoopLanes(r *store.Reader, storePath string, now time.Time) ([]string, bool, error) {
	s, err := findLiveLoopSession(r, storePath, now)
	if s == nil {
		return nil, false, err
	}
	return s.lanes, true, nil
}

// LiveLoopProcessPriority returns the process priority summary recorded by a currently
// live loop session for storePath, if any.
func LiveLoopProcessPriority(r *store.Reader, storePath string, now time.Time) (*ProcessPrioritySummary, bool, error) {
	s, err := findLiveLoopSession(r, storePath, now)
	if s == nil || s.processPriority == nil {
		return nil, false, err
	}
	return s.processPriority, true, nil
}

func findLiveLoopSession(r *store.Reader, storePath string, now time.Time) (*liveLoopSession, error) {
	rows, err := r.Query(`SELECT session_id, started_at, loop_owner, next_pass_at, COALESCE(lanes, ''), COALESCE(process_priority, '') FROM drain_sessions WHERE ended_at IS NULL AND loop_owner IS NOT NULL ORDER BY started_at DESC, rowid DESC`)
	if err != nil {
		return nil, readFailure(err)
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
			return nil, readFailure(err)
		}
		candidates = append(candidates, c)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, readFailure(err)
	}
	rows.Close()

	here, hereErr := currentLoopOwner()
	identity, idErr := processStoreIdentity(storePath)
	for _, c := range candidates {
		if c.lanesRaw == "" {
			continue
		}
		var lanes []string
		if err := json.Unmarshal([]byte(c.lanesRaw), &lanes); err != nil {
			return nil, readFailure(fmt.Errorf("decode drain_sessions.lanes for %s: %w", c.id, err))
		}
		if lanes == nil {
			continue
		}
		var owner LoopOwner
		if err := json.Unmarshal([]byte(c.ownerRaw), &owner); err != nil {
			return nil, readFailure(fmt.Errorf("decode drain_sessions.loop_owner for %s: %w", c.id, err))
		}
		var procPriority *ProcessPrioritySummary
		if c.priorityRaw != "" {
			var parsed ProcessPrioritySummary
			if err := json.Unmarshal([]byte(c.priorityRaw), &parsed); err != nil {
				return nil, readFailure(fmt.Errorf("decode drain_sessions.process_priority for %s: %w", c.id, err))
			}
			if parsed.Mechanism != "" {
				procPriority = &parsed
			}
		}
		session := &liveLoopSession{id: c.id, startedAt: c.startedAt, lanes: lanes, owner: owner, processPriority: procPriority}
		if hereErr != nil {
			return nil, fmt.Errorf("%w: %v", ErrLoopPresenceUnknown, hereErr)
		}
		if owner.Domain == here.Domain && owner.UID == here.UID {
			dead, err := ownerDead(&owner, here)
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
			state, err := openForWriting(loopPresencePath(identity, owner))
			if err != nil {
				return nil, fmt.Errorf("%w: %v", ErrLoopPresenceUnknown, err)
			}
			if state == streamWritten {
				return session, nil
			}
			if state == streamUnwritten {
				continue
			}
		}
		if now.UnixMilli() <= c.nextPassAt+SessionGrace.Milliseconds() {
			return session, nil
		}
	}
	return nil, nil
}

// laneWaitHolders names the holders in offer order, excluding desks and
// express lanes an ordinary item cannot take (the same eligibility as freeLane).
func laneWaitHolders(offered []string, express bool, busy map[string]bool, works map[string]*pendingWork, leases []LaneLease, assigned, reserved map[string]string) []string {
	var waits []string
	seen := map[string]bool{}
	for _, lane := range offered {
		if seen[lane] || strings.HasPrefix(lane, "desk-") || (!express && isExpressLane(lane)) {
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

func refusedLaneWaits(configured []string, express bool, refused map[string]laneRefusal) []string {
	var waits []string
	for _, lane := range configured {
		refusal, ok := refused[lane]
		if !ok || strings.HasPrefix(lane, "desk-") || (!express && isExpressLane(lane)) {
			continue
		}
		wait := lane + " out of rotation (" + refusal.Reason + ")"
		if refusal.Detail != "" {
			wait += ": " + refusal.Detail
		}
		waits = append(waits, wait)
	}
	return waits
}

// acceptedConflictRetryCommand returns the exact `tillr drain retry` invocation
// accepted for a conflict-owner hold: when the conflict names a design run
// (`c.DesignRunID != ""`), `authorizeDesignRetry` expects `--run <c.DesignRunID>`
// with no `--acknowledge`; otherwise `AuthorizeRetry` expects the build retry
// command for `c.RunID` (including `--acknowledge` when the run was judged or unjudged).
func acceptedConflictRetryCommand(r *store.Reader, itemID string, c item.Conflict) (string, error) {
	if c.DesignRunID != "" {
		return retryCommand(itemID, c.DesignRunID, ""), nil
	}
	if c.RunID == "" {
		return "", nil
	}
	return acceptedBuildRetryCommand(r, itemID, c.RunID)
}

// testFixClosedRetryCommand returns the exact `tillr drain retry` invocation that
// releases a test-fix-open hold after its named fix item closed without landing.
func testFixClosedRetryCommand(r *store.Reader, itemID string, work *pendingWork) (string, error) {
	var runID string
	err := r.QueryRow(
		`SELECT run_id FROM runs WHERE item_id = ? AND state IN (?, ?, ?)
		  ORDER BY started_at DESC, event_seq DESC, rowid DESC LIMIT 1`,
		itemID, run.StateExited, run.StateFailedToStart, run.StateTimedOut,
	).Scan(&runID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", readFailure(err)
	}
	if runID == "" && work != nil && work.Decision.RunRequest != nil {
		runID = work.Decision.RunRequest.RunID
	}
	if runID == "" {
		return "", nil
	}
	return acceptedBuildRetryCommand(r, itemID, runID)
}

func shadowRotation(r *store.Reader, tick *Pass) (map[string]laneRefusal, error) {
	lanes := make([]string, 0, len(*tick.AvailableLanes))
	refused := map[string]laneRefusal{}
	out := make(map[string]bool, len(tick.OutLanes))
	maps.Copy(out, tick.OutLanes)
	tick.OutLanes = out
	if tick.ItemWorktrees {
		seenLane := map[string]bool{}
		var checkLanes []string
		addLane := func(id string) {
			if id != "" && !seenLane[id] {
				seenLane[id] = true
				checkLanes = append(checkLanes, id)
			}
		}
		for _, lane := range *tick.AvailableLanes {
			addLane(lane)
		}
		lRows, lErr := r.Query(`SELECT lane_id FROM lanes`)
		if lErr == nil {
			for lRows.Next() {
				var id string
				if err := lRows.Scan(&id); err != nil {
					lRows.Close()
					return nil, err
				}
				addLane(id)
			}
			if err := lRows.Err(); err != nil {
				lRows.Close()
				return nil, err
			}
			lRows.Close()
		}
		refusedSet := map[string]bool{}
		if len(checkLanes) > 0 {
			events, err := r.EventsForObjects(0, checkLanes, laneRefusedKind, laneRestoredKind)
			if err != nil {
				return nil, err
			}
			latestByLane := map[string]struct {
				kind    string
				payload []byte
			}{}
			for _, e := range events {
				if e.ObjectType != "lane" || e.ObjectID == nil {
					continue
				}
				latestByLane[*e.ObjectID] = struct {
					kind    string
					payload []byte
				}{kind: e.Kind, payload: e.Payload}
			}
			for lane, ev := range latestByLane {
				if ev.kind == laneRefusedKind {
					var refusal laneRefusal
					if err := json.Unmarshal(ev.payload, &refusal); err != nil {
						return nil, err
					}
					tick.OutLanes[lane] = true
					refused[lane] = refusal
					refusedSet[lane] = true
				}
			}
		}
		for _, lane := range *tick.AvailableLanes {
			if !refusedSet[lane] {
				lanes = append(lanes, lane)
			}
		}
		tick.AvailableLanes = &lanes
		return refused, nil
	}
	for _, lane := range *tick.AvailableLanes {
		var kind string
		var payload []byte
		err := r.QueryRow(`SELECT kind, payload FROM events WHERE object_type='lane' AND object_id=? AND kind IN (?, ?) ORDER BY seq DESC LIMIT 1`, lane, laneRefusedKind, laneRestoredKind).Scan(&kind, &payload)
		if err != nil && err != sql.ErrNoRows {
			return nil, err
		}
		if kind == laneRefusedKind {
			var refusal laneRefusal
			if err := json.Unmarshal(payload, &refusal); err != nil {
				return nil, err
			}
			tick.OutLanes[lane] = true
			refused[lane] = refusal
		} else {
			lanes = append(lanes, lane)
		}
	}
	tick.AvailableLanes = &lanes
	return refused, nil
}

// decoratePathHolds names the holding item (already the mover) and the contended files
// on every shared-path-held row.
func decoratePathHolds(answer *WhyAnswer) {
	for i := range answer.Rows {
		row := &answer.Rows[i]
		d := row.Decision
		if row.Reason != ReasonPathHeld || d.DeferredBy == "" || len(d.ContendedPaths) == 0 {
			continue
		}
		what := fmt.Sprintf("%s holds %s", d.DeferredBy, strings.Join(d.ContendedPaths, ", "))
		row.Why = ReasonPathHeld + ": " + what
		row.tableReason = row.Why
	}
}

func formatReadyStepTransitionsSummary(transitions []readystephold.Transition) string {
	if len(transitions) == 0 {
		return ""
	}
	parts := make([]string, 0, len(transitions))
	for _, tr := range transitions {
		entry := tr.Reason
		if tr.DeferredBy != "" {
			entry += "(" + tr.DeferredBy + ")"
		}
		parts = append(parts, entry)
	}
	return strings.Join(parts, " -> ")
}

func decorateReadyStepHolds(answer *WhyAnswer, holds map[string]readystephold.Hold, transitions map[string][]readystephold.Transition, at time.Time) {
	for i := range answer.Rows {
		row := &answer.Rows[i]
		if trs := transitions[row.ItemID]; len(trs) > 0 {
			row.ReadyStepTransitions = trs
		}
		hold, ok := holds[row.ItemID]
		if !ok {
			if summary := formatReadyStepTransitionsSummary(row.ReadyStepTransitions); summary != "" {
				note := "recent pass-overs: " + summary
				if row.Why != "" {
					row.Why += "; " + note
				} else {
					row.Why = note
				}
				base := row.TableReason()
				if base != "" {
					row.tableReason = base + "; " + note
				} else {
					row.tableReason = note
				}
			}
			continue
		}
		firstHeldTime := time.UnixMilli(hold.FirstHeldAt).UTC()
		dur := at.Sub(firstHeldTime)
		if dur < 0 {
			dur = 0
		}
		heldSince := firstHeldTime.Format(time.RFC3339)
		durationText := dur.Round(time.Second).String()
		row.ReadyStepHold = &WhyReadyStepHold{
			RunID:          hold.RunID,
			Node:           hold.Node,
			Seat:           hold.Seat,
			Reason:         hold.Reason,
			DeferredBy:     hold.DeferredBy,
			ContendedPaths: hold.ContendedPaths,
			FirstHeldAt:    hold.FirstHeldAt,
			HeldSince:      heldSince,
			Duration:       durationText,
			DurationMS:     dur.Milliseconds(),
			LastPassID:     hold.LastPassID,
		}
		if row.Since == "" || row.Since == "current plan" {
			row.Since = heldSince
		}
		var notes []string
		if hold.Reason != "" && hold.Reason != row.Reason {
			notes = append(notes, "recorded pass-over: "+hold.Reason)
		}
		if hold.DeferredBy != "" && !strings.Contains(row.TableReason(), hold.DeferredBy) {
			if len(hold.ContendedPaths) > 0 {
				notes = append(notes, fmt.Sprintf("%s holds %s", hold.DeferredBy, strings.Join(hold.ContendedPaths, ", ")))
			} else {
				notes = append(notes, "held by "+hold.DeferredBy)
			}
		} else if len(hold.ContendedPaths) > 0 && !strings.Contains(row.TableReason(), hold.ContendedPaths[0]) {
			notes = append(notes, "paths: "+strings.Join(hold.ContendedPaths, ", "))
		}
		notes = append(notes, fmt.Sprintf("held %s since %s", durationText, heldSince))
		if summary := formatReadyStepTransitionsSummary(row.ReadyStepTransitions); summary != "" {
			notes = append(notes, "pass-overs: "+summary)
		}
		suffix := strings.Join(notes, "; ")
		if row.Why != "" {
			row.Why += "; " + suffix
		} else {
			row.Why = suffix
		}
		base := row.TableReason()
		if base != "" {
			row.tableReason = base + "; " + suffix
		} else {
			row.tableReason = suffix
		}
	}
}

// decorateForkHolds ensures every fork-held row names what holds the fork and
// who can release it (landing principle 13), rather than showing a bare item ID.
func decorateForkHolds(answer *WhyAnswer, items []itemRow, works map[string]*pendingWork) {
	hasForkHold := false
	for _, row := range answer.Rows {
		if row.Reason == ReasonForkHeld && row.Decision.DeferredBy != "" {
			hasForkHold = true
			break
		}
	}
	if !hasForkHold {
		return
	}
	forkByItem := make(map[string]string, len(items))
	for _, it := range items {
		if f := it.Delivery.ActiveFork(); f != "" {
			forkByItem[it.ItemID] = f
		}
	}
	rowByItem := make(map[string]WhyRow, len(answer.Rows))
	for _, row := range answer.Rows {
		rowByItem[row.ItemID] = row
	}
	for i := range answer.Rows {
		row := &answer.Rows[i]
		if row.Reason != ReasonForkHeld || row.Decision.DeferredBy == "" {
			continue
		}
		holderID := row.Decision.DeferredBy
		fork := forkByItem[row.ItemID]
		if fork == "" {
			fork = forkByItem[holderID]
		}
		forkLabel := "fork"
		if fork != "" {
			forkLabel = "fork " + fork
		}
		holder, hasHolder := rowByItem[holderID]
		var what, mover string
		switch {
		case hasHolder && (holder.Class == "running" || holder.Decision.From == "running"):
			runID := ""
			if holder.Decision.RunRequest != nil {
				runID = holder.Decision.RunRequest.RunID
			}
			if runID == "" && works[holderID] != nil && works[holderID].Decision.RunRequest != nil {
				runID = works[holderID].Decision.RunRequest.RunID
			}
			laneID := holder.Decision.LaneID
			if laneID == "" && works[holderID] != nil {
				laneID = works[holderID].Decision.LaneID
			}
			switch {
			case runID != "" && laneID != "":
				what = fmt.Sprintf("%s held by %s (live run %s on %s)", forkLabel, holderID, runID, laneID)
				mover = fmt.Sprintf("live run %s on %s finishing", runID, holderID)
			case runID != "":
				what = fmt.Sprintf("%s held by %s (live run %s)", forkLabel, holderID, runID)
				mover = fmt.Sprintf("live run %s on %s finishing", runID, holderID)
			default:
				what = fmt.Sprintf("%s held by %s (live run)", forkLabel, holderID)
				mover = fmt.Sprintf("live run on %s finishing", holderID)
			}
		case hasHolder && holder.Decision.Action != ActionHold:
			detail := holder.Why
			if detail == "" {
				detail = string(holder.Decision.Action)
			}
			what = fmt.Sprintf("%s held by %s (%s)", forkLabel, holderID, detail)
			if holder.Mover != "" {
				mover = fmt.Sprintf("drain; %s (%s)", holderID, holder.Mover)
			} else {
				mover = fmt.Sprintf("drain; finish %s", holderID)
			}
		case hasHolder:
			holderWork := works[holderID]
			if holderWork != nil && (holderWork.BoundaryFailed || holderWork.LaneKeepReason != "") {
				keep := holder.LaneReason
				if keep == "" {
					keep = holderWork.LaneKeepReason
				}
				if keep == "" {
					keep = "boundary violation needs inspection"
				}
				what = fmt.Sprintf("%s held by %s (lane kept: %s)", forkLabel, holderID, keep)
				if laneID := holderWork.Decision.LaneID; laneID != "" {
					mover = fmt.Sprintf("drain; inspect %s on %s (%s) to release %s", laneID, holderID, keep, forkLabel)
				} else {
					mover = fmt.Sprintf("drain; inspect %s (%s) to release %s", holderID, keep, forkLabel)
				}
				break
			}
			detail := holder.Why
			if detail == "" {
				detail = holder.Reason
			}
			what = fmt.Sprintf("%s held by %s (%s)", forkLabel, holderID, detail)
			if holder.Mover != "" {
				mover = fmt.Sprintf("%s (to release %s)", holder.Mover, holderID)
			} else {
				mover = fmt.Sprintf("drain; release %s", holderID)
			}
		default:
			what = fmt.Sprintf("%s held by %s", forkLabel, holderID)
			mover = fmt.Sprintf("drain; inspect %s to release %s", holderID, forkLabel)
		}
		if suffix, ok := strings.CutPrefix(row.Why, ReasonForkHeld); ok {
			row.Why = ReasonForkHeld + ": " + what + suffix
		} else {
			row.Why = ReasonForkHeld + ": " + what
		}
		row.tableReason = ReasonForkHeld + ": " + what
		row.Mover = mover
	}
}

// applyQuestionHolds names the exact questions a task waits on, not only the first, and
// rolls a partly built design's tasks up on its own item (Section 5.2 of the per-step
// question holds design). It also populates structured blocker chains, cycle paths, and
// missing targets for D-DDQ5. Other rows are left as they are.
func applyQuestionHolds(r *store.Reader, root string, questions QuestionSource, it itemRow, d Decision, row *WhyRow) error {
	if d.Action != ActionHold && d.Reason != ReasonDependencyTargetMissing {
		return nil
	}
	switch {
	case d.Reason == ReasonQuestionBlocked || d.Reason == ReasonQuestionBlockedExternal || d.Reason == ReasonDependencyCycle || d.Reason == ReasonDependencyTargetMissing:
		if questions == nil {
			return nil
		}
		resolver := depgraph.NewResolver(root, depgraph.SourceFromQuestionSource(questions))
		var res depgraph.Result
		var err error
		if !isDesignItemRow(it) && it.QuestionWaits != nil && len(it.QuestionWaits.Refs) > 0 {
			var activeRefs []depgraph.QuestionRefInput
			for _, ref := range it.QuestionWaits.Refs {
				if ref.QuestionID != "" {
					activeRefs = append(activeRefs, depgraph.QuestionRefInput{
						DocPath:    ref.DocPath,
						QuestionID: ref.QuestionID,
					})
				}
			}
			if len(activeRefs) > 0 {
				res, err = resolver.EvaluateRefs(activeRefs)
			}
		} else if it.DesignDoc != "" {
			res, err = resolver.EvaluateDocument(it.DesignDoc, nil)
		}
		if err != nil || res.Reason == "" {
			return err
		}
		row.Why = res.Reason + ": " + res.Why
		row.tableReason = row.Why
		row.Mover = res.Mover
		row.CyclePath = res.CyclePath
		row.MissingTarget = res.MissingTarget
		switch res.Reason {
		case ReasonQuestionBlocked:
			row.WaitingOn = append([]string(nil), res.TargetChain...)
			for _, ext := range res.ExternalNames {
				row.WaitingOn = append(row.WaitingOn, "external: "+ext)
			}
		case ReasonQuestionBlockedExternal:
			row.WaitingOn = append([]string(nil), res.ExternalNames...)
		case ReasonDependencyCycle:
			row.WaitingOn = append([]string(nil), res.CyclePath...)
		case ReasonDependencyTargetMissing:
			if res.MissingTarget != "" {
				row.WaitingOn = []string{res.MissingTarget}
			}
		}
		if len(res.QuestionRefs) > 0 {
			holds := questionwhy.Holds(questions, res.QuestionRefs, it.QuestionWaits)
			for i := range holds {
				holds[i].CyclePath = res.CyclePath
				holds[i].MissingTarget = res.MissingTarget
				row.BlockedOn = append(row.BlockedOn, holds[i].BlockedOn...)
			}
			row.QuestionHolds = holds
		}
	case d.Reason == ReasonQuestionOpen && len(d.QuestionRefs) > 0 && !isDesignItemRow(it):
		holds := questionwhy.Holds(questions, d.QuestionRefs, it.QuestionWaits)
		waitingOn, why, mover := questionwhy.Task(holds)
		row.QuestionHolds, row.WaitingOn, row.Mover = holds, waitingOn, mover
		row.Why = ReasonQuestionOpen + ": " + why
		for _, h := range holds {
			row.BlockedOn = append(row.BlockedOn, h.BlockedOn...)
		}
	case (d.Reason == ReasonQuestionOpen || d.Reason == ReasonWaitsOnPieces) && isDesignItemRow(it) && it.DesignDoc != "":
		design, err := questionwhy.ReadRollup(r, questions, it.DesignDoc)
		if err != nil || design.Total == 0 {
			return err
		}
		row.Rollup = &design
		waitingOn, why := questionwhy.Parent(design)
		row.Why = d.Reason + ": " + why
		if d.Reason == ReasonQuestionOpen && len(waitingOn) > 0 {
			var refs []string
			for _, t := range design.Tasks {
				for _, q := range t.Questions {
					if !slices.Contains(refs, q.Ref) {
						refs = append(refs, q.Ref)
					}
				}
			}
			row.WaitingOn, row.Mover = waitingOn, "owner; answer "+strings.Join(refs, ", ")
		} else if d.Reason == ReasonWaitsOnPieces {
			var unfinished []string
			for _, t := range design.Tasks {
				if t.State != "landed" {
					unfinished = append(unfinished, t.ItemID)
				}
			}
			if len(unfinished) > 0 {
				row.Mover = "drain; finish " + strings.Join(unfinished, ", ")
			}
		}
	}
	return nil
}

func readUnacknowledgedDependencyNotices(r *store.Reader) (map[string][]item.DocumentChangeNotice, []item.DocumentChangeNotice, error) {
	var present int
	if err := r.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name='document_change_notices'`).Scan(&present); err != nil {
		return nil, nil, err
	}
	if present == 0 {
		return nil, nil, nil
	}
	all, err := item.AllUnacknowledgedNotices(r)
	if err != nil {
		return nil, nil, err
	}
	byDoc := map[string][]item.DocumentChangeNotice{}
	for _, n := range all {
		byDoc[n.DependentDoc] = append(byDoc[n.DependentDoc], n)
	}
	return byDoc, all, nil
}

func isLoopWideHold(reason string) bool {
	switch reason {
	case ReasonTrunkBroken,
		ReasonTrunkUnproved,
		ReasonTrunkProofPending,
		ReasonObstacleTrunk,
		ReasonNoPolicy,
		ReasonCharterSyncFailed,
		ReasonNoLane,
		ReasonAgentLimit,
		ReasonDeskCapacity,
		ReasonDocumentDeskBusy,
		ReasonWorktreeBound,
		ReasonExclusiveActive,
		ReasonExclusiveWaiting,
		ReasonExclusiveBusy,
		ReasonBackendClosed,
		ReasonBackendWindow,
		ReasonBackendMissing:
		return true
	}
	return strings.HasPrefix(reason, ReasonRedCap+": ") || strings.HasPrefix(reason, ReasonBackendMissing+": ")
}

func parseIceboxReason(reason string) (title, roadmap string, ok bool) {
	rest, has := strings.CutPrefix(reason, `icebox: "`)
	if !has {
		return "", "", false
	}
	idx := strings.LastIndex(rest, `" in `)
	if idx < 0 {
		return "", "", false
	}
	return rest[:idx], rest[idx+len(`" in `):], true
}

func decorateDeferrals(answer *WhyAnswer, summaries map[string]*item.DeferralSummary, origins map[string]*item.DeferralOrigin) {
	if len(summaries) == 0 && len(origins) == 0 {
		return
	}
	for i := range answer.Rows {
		row := &answer.Rows[i]
		if orig, ok := origins[row.ItemID]; ok {
			row.DeferredOrigin = orig
			if orig.NeedsOwner {
				row.Class = "needs you"
				row.Mover = "owner; deferred follow-up closed without owner release"
				row.Why = fmt.Sprintf("deferred follow-up closed without owner release (from %s: %s)", orig.OriginItemID, orig.CaseText)
				row.tableReason = row.Why
			}
		}
		if sum, ok := summaries[row.ItemID]; ok {
			row.DeferralSummary = sum
			if sum.NeedsOwner {
				var ids []string
				for _, c := range sum.Cases {
					if c.NeedsOwner {
						ids = append(ids, c.FollowupID)
					}
				}
				row.Class = "needs you"
				row.Mover = "owner; deferred follow-up closed without owner release: " + strings.Join(ids, ", ")
				row.Why = "deferred follow-up closed without owner release: " + strings.Join(ids, ", ")
				row.tableReason = row.Why
			} else if row.State == StateLanded && sum.Summary != "" {
				row.Why = sum.Summary
				row.tableReason = sum.Summary
			}
		}
	}
}

func stuckRunReason(r *store.Reader, runID string, at time.Time) (string, error) {
	if runID == "" {
		return "", nil
	}
	rows, err := r.Query(`SELECT kind, ts, payload FROM events
WHERE object_type = 'run' AND object_id = ? AND kind IN (?, ?, ?, ?) ORDER BY seq`,
		runID, run.EndingCallFailedKind, run.RepromptKind, holdalert.RunCommittedKind, holdalert.RunCommittedClearedKind)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var (
		endingFailed bool
		reprompts    int
		committed    bool
		commitAtMS   int64
	)
	for rows.Next() {
		var kind string
		var tsMS int64
		var raw []byte
		if err := rows.Scan(&kind, &tsMS, &raw); err != nil {
			return "", err
		}
		switch kind {
		case run.EndingCallFailedKind:
			endingFailed = true
		case run.RepromptKind:
			var p struct {
				Count int `json:"count"`
			}
			if json.Unmarshal(raw, &p) == nil && p.Count > reprompts {
				reprompts = p.Count
			} else {
				reprompts++
			}
		case holdalert.RunCommittedKind:
			committed = true
			commitAtMS = tsMS
		case holdalert.RunCommittedClearedKind:
			committed = false
			commitAtMS = 0
		}
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	if endingFailed {
		return ReasonRunEndingCallFailed, nil
	}
	if reprompts >= 3 {
		return ReasonRunReprompted, nil
	}
	if committed && commitAtMS > 0 && at.Sub(time.UnixMilli(commitAtMS)) >= holdalert.CommittedGrace {
		return ReasonRunCommittedNotEnded, nil
	}
	return "", nil
}

// LoopHandlerRegistry binds every drain:* HandlerID in holdrules.Rules to the live
// function Loop.Pass or the planner runs for it. Every value is a function value, so
// an ID with no code behind it cannot be registered.
func LoopHandlerRegistry() map[string]escalation.LoopHandler {
	h := func(doc string, fn any) escalation.LoopHandler { return escalation.LoopHandler{Doc: doc, Fn: fn} }
	return map[string]escalation.LoopHandler{
		"drain:scheduleCapacity":          h("re-evaluate lane, desk, worktree and exclusivity availability on the next pass", (*planner).FreeLaneForItem),
		"drain:dispatchReady":             h("stage and launch the next dispatch for a ready item", (*Loop).stageDispatches),
		"drain:dispatchConflictFix":       h("dispatch the conflict repair on the retained candidate", (*Loop).conflictFix),
		"drain:dispatchFilingRead":        h("settle the pre-worker filing flaw reader", (*Loop).settleFilingReadRun),
		"drain:awaitDependency":           h("hold the named wait until its linked item lands or closes", namedWaitHold),
		"drain:reconcileReplan":           h("reconcile ready-step holds when an answered question invalidates a plan", (*Loop).reconcileReadyStepHolds),
		"drain:probeBackend":              h("probe a closed backend and reopen it", (*Loop).startClosedProbeActor),
		"drain:failoverBackend":           h("resolve the step onto an open backend", resolveStepBackend),
		"drain:waitBackendWindow":         h("record the backend window so the item resumes at its reset", (*Loop).recordBackendWindow),
		"drain:requeueGate":               h("recover a stalled gate and gate the retained candidate again", (*Loop).attemptGateRecovery),
		"drain:settleGateReplay":          h("run the post-verdict trunk replay and settle it", (*Loop).runReplay),
		"drain:settleTerminalRun":         h("settle a run whose item is already terminal", (*Loop).settleTerminalItem),
		"drain:reapLaneChildren":          h("re-check recorded lane child processes", (*Loop).recheckLaneChildren),
		"drain:waitUntilDue":              h("hold until the item's due time", (*planner).NotDue),
		"drain:waitTrunkGreen":            h("refresh lane trunk-green proof", (*Loop).refreshLanesTrunkGreen),
		"drain:proveTrunkOrFileFixer":     h("file the express trunk fixer", (*Loop).fileTrunkFixer),
		"drain:awaitPriorRun":             h("reconcile the earlier loop's run before admission", (*Loop).reconcileBeforeAdmission),
		"drain:waitPolicyOrEscalateWhale": h("route an unmapped seat up the escalation ladder", (*Loop).routeEscalation),
		"drain:recoverStaging":            h("begin lane staging again", (*Loop).beginLaneStaging),
		"drain:restartFreshOrFileDefect":  h("restart the workflow node in a fresh session", (*Loop).restartWorkflowNode),
		"drain:failoverOrFileDefect":      h("file a deduplicated defect item", (*Loop).fileDefectItem),
		"drain:rejudgeOrFileDefect":       h("recover the judge handoff", (*Loop).recoverJudgeHandoff),
		"drain:recoverOrFileDefect":       h("recover a cleared settle fault candidate", (*Loop).recoverClearedSettleFaultCandidates),
		"drain:whaleBoundPromote":         h("promote a whale-held conflict to the owner after the bound", escalation.PromoteWhaleBound),
	}
}

// SeatHandlerRegistry binds every seat:* HandlerID to its live dispatch builder.
func SeatHandlerRegistry() map[string]escalation.SeatHandler {
	return map[string]escalation.SeatHandler{
		"seat:worker":      {Doc: "stage the worker session that repairs the candidate", Fn: (*Loop).stageWorkerSession},
		"seat:designer":    {Doc: "stage the design run that amends the spec", Fn: (*Loop).stageAssignedRun},
		"seat:live-runner": {Doc: "launch the inline command run that records owed live proof", Fn: (*Loop).stageAndLaunchInline},
	}
}

// ItemStateHandlers binds every non-terminal item state of the landing lifecycle
// to the live code that moves an item out of it.
func ItemStateHandlers() map[string]escalation.HandlerRef {
	return map[string]escalation.HandlerRef{
		"not-started": {Doc: "sync the definition so the item can be queued", Fn: (*Loop).settleDefinitionHolds},
		"in-queue":    {Doc: "stage and launch the next dispatch", Fn: (*Loop).stageDispatches},
		"blocked":     {Doc: "the active conflict or hold handler; escalation climbs the ladder", Fn: (*Loop).routeEscalation},
	}
}

// ConflictStateHandlers binds every non-terminal item.Conflict status to the live code
// that moves a conflict out of it.
func ConflictStateHandlers() map[string]escalation.HandlerRef {
	return map[string]escalation.HandlerRef{
		"raised":   {Doc: "stage the design run that answers the conflict", Fn: (*Loop).stageAssignedRun},
		"awaiting": {Doc: "settle a design run that ended without an answer", Fn: (*Loop).settleUnansweredDesignRuns},
		"whale":    {Doc: "promote to the owner when the whale does not act within the bound", Fn: escalation.PromoteWhaleBound},
		"owner":    {Doc: "recover and settle the owner question", Fn: (*Loop).recoverOwnerQuestion},
		"question": {Doc: "migrate the owner question onto the published question", Fn: (*Loop).migrateOwnerQuestions},
		"answered": {Doc: "sync the answer block back onto the item", Fn: (*Loop).syncAnswerBlock},
	}
}

// routeBoundaryNoSplit presents a boundary-scope-escape hold whose design answer was
// SPLIT-ANSWER: no-split on the unified ladder: the whale when one is attached, the
// owner otherwise. ok is false for any other hold.
func routeBoundaryNoSplit(r *store.Reader, d Decision, noSplit map[string]item.SplitCall) (class, where, mover string, ok bool, err error) {
	if d.Reason != ReasonBoundaryScopeEscape {
		return "", "", "", false, nil
	}
	if _, answered := noSplit[d.ItemID]; !answered {
		return "", "", "", false, nil
	}
	whale, err := escalation.WhaleActiveInReader(r)
	if err != nil {
		return "", "", "", false, err
	}
	class, where, mover = escalation.BoundaryNoSplitPresentation(escalation.RouteEscalation(escalation.Input{Whale: whale}), d.ItemID)
	return class, where, mover, true, nil
}

func explainHoldRetryStatus(state holdlifecycle.State, d Decision, work *pendingWork, retryLaneWait bool) holdlifecycle.ExplainStatusOutput {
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
