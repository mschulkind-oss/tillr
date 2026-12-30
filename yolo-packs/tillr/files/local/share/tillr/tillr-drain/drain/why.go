package drain

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/alarms"
	"github.com/mschulkind-oss/tillr-drain/faults"
	pilotfaults "github.com/mschulkind-oss/tillr-drain/faults"
	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/internal/bgactors"
	"github.com/mschulkind-oss/tillr-drain/internal/capacity"
	"github.com/mschulkind-oss/tillr-drain/internal/cutoffsplit"
	"github.com/mschulkind-oss/tillr-drain/internal/depgraph"
	"github.com/mschulkind-oss/tillr-drain/internal/docintake"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/escalation"
	"github.com/mschulkind-oss/tillr-drain/internal/holdcause"
	"github.com/mschulkind-oss/tillr-drain/internal/holdlifecycle"
	"github.com/mschulkind-oss/tillr-drain/internal/invariants"
	internalplanner "github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-drain/internal/questionwhy"
	"github.com/mschulkind-oss/tillr-drain/internal/readystephold"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/settleddecisions"
	"github.com/mschulkind-oss/tillr-drain/internal/splitclosing"
	"github.com/mschulkind-oss/tillr-drain/lanestate"
	"github.com/mschulkind-oss/tillr-drain/obstacles"
	"github.com/mschulkind-oss/tillr-drain/restart"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/handaction"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/statepartition"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watchlinks"
)

func Why(r *store.Reader, tick Pass, policy *Policy, questions QuestionSource) (WhyAnswer, error) {
	return why(r, tick, policy, questions, "")
}

func consumerFaultEscalated(r *store.Reader, fault ItemFault) (bool, error) {
	objectID := fmt.Sprintf("consumer-item-fault:%s:%s:%s", fault.ItemID, fault.Reason, fault.RunID)
	var count int
	err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND object_type='invariant' AND object_id=?`, invariants.AlertKind, objectID).Scan(&count)
	return count > 0, err
}

// WhyDocPrereqInputs holds the store state needed to compute document-sharing
// prerequisites outside any SQLite read transaction.
type WhyDocPrereqInputs struct {
	needed     bool
	syncState  item.SyncStoreState
	intakes    map[string]ideaIntakeResult
	itemStates map[string]string
}

// ReadWhyDocPrereqInputs snapshots the store tables needed for document
// prerequisites so `why` can release its ReadTx before reading docs/ from disk.
func ReadWhyDocPrereqInputs(r *store.Reader) (WhyDocPrereqInputs, error) {
	declared, err := definition.ForReader(r)
	if err != nil {
		return WhyDocPrereqInputs{}, readFailure(err)
	}
	if !hasPrerequisite(declared.Parsed, definition.PrerequisiteDesignDocument) || declared.Parsed.Completes != "landing" {
		return WhyDocPrereqInputs{}, nil
	}
	syncState, err := item.ReadSyncStoreState(r)
	if err != nil {
		return WhyDocPrereqInputs{}, err
	}
	intakes, err := readAllIdeaIntakes(r)
	if err != nil {
		return WhyDocPrereqInputs{}, readFailure(err)
	}
	rows, err := readItems(r)
	if err != nil {
		return WhyDocPrereqInputs{}, err
	}
	itemStates := make(map[string]string, len(rows))
	for _, row := range rows {
		itemStates[row.ItemID] = row.State
	}
	return WhyDocPrereqInputs{
		needed:     true,
		syncState:  syncState,
		intakes:    intakes,
		itemStates: itemStates,
	}, nil
}

// PopulateWhyDocPrereqs computes document-sharing prerequisites from snapshotted
// store inputs outside any SQLite read transaction and attaches them to tick.
func PopulateWhyDocPrereqs(root string, tick *Pass, in WhyDocPrereqInputs) error {
	if tick == nil || !in.needed || root == "" {
		return nil
	}
	unshared, rewriteHolds, rewriteOwnerHolds, err := documentPrerequisitesFromInputs(root, in.syncState, in.intakes, in.itemStates)
	if err != nil {
		return err
	}
	tick.DocPrereqs = &bgactors.DocPrereqsCache{
		Valid:             true,
		Unshared:          unshared,
		RewriteHolds:      rewriteHolds,
		RewriteOwnerHolds: rewriteOwnerHolds,
	}
	return nil
}

// whyUnblockCommand reduces a hold to one copy-and-run command. It deliberately
// covers only holds whose next write is mechanically knowable from the row; owner
// decisions and external repairs remain named in Mover.
func whyUnblockCommand(r *store.Reader, row WhyRow, storePath string, answeredObstacles int) string {
	q := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
	storeArg := ""
	if storePath != "" {
		storeArg = " --store " + q(storePath)
	}

	// Prefer an already sequence-bound fault command. Its fault event sequence is the
	// important part; dropping the prose around it would lose no safety.
	if start := strings.Index(row.Mover, "tillr drain "); start >= 0 {
		cmd := strings.TrimSpace(row.Mover[start:])
		if end := strings.IndexAny(cmd, ";\n"); end >= 0 {
			cmd = strings.TrimSpace(cmd[:end])
		}
		if !strings.Contains(cmd, "<") && !strings.Contains(cmd, ">") {
			return cmd
		}
	}

	switch {
	case strings.HasPrefix(row.Reason, ReasonRetryCircuitBreaker):
		var runID string
		if err := r.QueryRow(`SELECT run_id FROM runs WHERE item_id = ? AND state IN (?, ?, ?)
			ORDER BY started_at DESC, event_seq DESC, rowid DESC LIMIT 1`, row.ItemID,
			run.StateExited, run.StateFailedToStart, run.StateTimedOut).Scan(&runID); err != nil || runID == "" {
			return ""
		}
		cmd, err := acceptedBuildRetryCommand(r, row.ItemID, runID)
		if err != nil || cmd == "" {
			return ""
		}
		cmd = strings.NewReplacer("--by <who>", "--by operator", "--why <reason>", "--why 'retry circuit breaker after review'").Replace(cmd)
		if storeArg != "" && !strings.Contains(cmd, " --store ") {
			cmd = strings.Replace(cmd, " --item ", storeArg+" --item ", 1)
		}
		cmd += " --reset-attempts"
		if strings.Contains(row.Why, "tokens in generation") {
			cmd += fmt.Sprintf(" --raise-token-ceiling %d", runhistory.DefaultCircuitBreakerMaxTokens*2)
		}
		return cmd
	case row.Reason == ReasonSettleFailed:
		conflicts, err := item.ReadConflictsForItems(r, []string{row.ItemID})
		if err != nil {
			return ""
		}
		c, ok := conflicts[row.ItemID]
		if !ok {
			return ""
		}
		cmd, err := acceptedConflictRetryCommand(r, row.ItemID, c)
		if err != nil || cmd == "" {
			return ""
		}
		cmd = strings.NewReplacer("--by <who>", "--by operator", "--why <what changed>", "--why 'resolve drain diagnosis hold'", "--why <reason>", "--why 'resolve drain diagnosis hold'").Replace(cmd)
		if storeArg != "" && !strings.Contains(cmd, " --store ") {
			cmd = strings.Replace(cmd, " --item ", storeArg+" --item ", 1)
		}
		return cmd
	case row.Reason == ReasonConflictWhale || row.Reason == ReasonConflictOwner:
		conflicts, err := item.ReadConflictsForItems(r, []string{row.ItemID})
		if err != nil {
			return ""
		}
		cmd, err := acceptedConflictRetryCommand(r, row.ItemID, conflicts[row.ItemID])
		if err != nil || cmd == "" {
			return ""
		}
		cmd = strings.NewReplacer("--by <who>", "--by operator", "--why <reason>", "--why 'resolve reviewed conflict hold'").Replace(cmd)
		if storeArg != "" && !strings.Contains(cmd, " --store ") {
			cmd = strings.Replace(cmd, " --item ", storeArg+" --item ", 1)
		}
		return cmd
	case row.Reason == "lane-holds-unlanded-change":
		return fmt.Sprintf("tillr drain set-aside%s --item %s --why 'preserve unlanded candidate and reset lane'", storeArg, q(row.ItemID))
	case answeredObstacles > 0 && row.State == StateBlocked:
		return fmt.Sprintf("tillr item state%s --item %s --state in-queue --reason 'answered obstacles reviewed' --by operator", storeArg, q(row.ItemID))
	}
	return ""
}

// WhyForItem includes a named landed item without adding landed history to the
// queue-wide report. When itemID is non-empty, it scopes event reads to the
// named item, its dependencies and split family, the supplied blocker roots,
// and active lanes. It falls back to the full queue only when a runnable
// named item could lose a lane to an unscoped higher-priority item.
func WhyForItem(r *store.Reader, tick Pass, policy *Policy, questions QuestionSource, itemID string, rootIDs ...string) (WhyAnswer, error) {
	return whyInternal(r, tick, policy, questions, itemID, itemID != "", rootIDs...)
}

func why(r *store.Reader, tick Pass, policy *Policy, questions QuestionSource, namedItem string) (WhyAnswer, error) {
	return whyInternal(r, tick, policy, questions, namedItem, namedItem != "")
}

func readScopedItemsForWhy(r *store.Reader, def definition.Definition, namedItem string, policy *Policy, rootIDs ...string) ([]itemRow, map[string]int, int, error) {
	allFinished := def.AllFinished()
	activeStates := drainmodel.ActiveItemStates(def.AllStates(), allFinished)
	var placeArgs []any
	placeQuery := `SELECT item_id, rank, state FROM items`
	if len(activeStates) > 0 {
		placeQuery += ` WHERE state IN (` + strings.TrimSuffix(strings.Repeat("?,", len(activeStates)), ",") + `)`
		for _, state := range activeStates {
			placeArgs = append(placeArgs, state)
		}
	} else if len(allFinished) > 0 {
		placeQuery += ` WHERE state NOT IN (` + strings.TrimSuffix(strings.Repeat("?,", len(allFinished)), ",") + `)`
		for _, state := range allFinished {
			placeArgs = append(placeArgs, state)
		}
	}
	placeQuery += ` ORDER BY CASE WHEN rank='' THEN 1 ELSE 0 END, rank, item_id`
	placeRows, err := r.Query(placeQuery, placeArgs...)
	if err != nil {
		return nil, nil, 0, readFailure(err)
	}
	places := map[string]int{}
	totalOpen := 0
	for placeRows.Next() {
		var id, rank, state string
		if err := placeRows.Scan(&id, &rank, &state); err != nil {
			placeRows.Close()
			return nil, nil, 0, readFailure(err)
		}
		totalOpen++
		if item.InOrder(state) {
			places[id] = len(places) + 1
		}
	}
	if err := placeRows.Err(); err != nil {
		placeRows.Close()
		return nil, nil, 0, readFailure(err)
	}
	placeRows.Close()

	seen := map[string]bool{}
	var scopeIDs []string
	add := func(id string) {
		if id != "" && !seen[id] {
			seen[id] = true
			scopeIDs = append(scopeIDs, id)
		}
	}
	add(namedItem)
	for _, id := range rootIDs {
		add(id)
	}
	for _, id := range overrideIDs(policy) {
		add(id)
	}

	// Design-item roll-up: if namedItem is a design item, include all items sharing its design_doc.
	var namedDesignDoc, namedKind string
	if dErr := r.QueryRow(`SELECT COALESCE(design_doc, ''), COALESCE(kind, '') FROM items WHERE item_id = ?`, namedItem).Scan(&namedDesignDoc, &namedKind); dErr == nil && namedDesignDoc != "" && (namedKind == "design" || strings.HasPrefix(namedItem, "item-design-")) {
		if dRows, qErr := r.Query(`SELECT item_id FROM items WHERE design_doc = ?`, namedDesignDoc); qErr == nil {
			for dRows.Next() {
				var id string
				if err := dRows.Scan(&id); err != nil {
					dRows.Close()
					return nil, nil, 0, readFailure(err)
				}
				add(id)
			}
			if err := dRows.Err(); err != nil {
				dRows.Close()
				return nil, nil, 0, readFailure(err)
			}
			dRows.Close()
		}
	}

	// Deferred follow-up items linked to namedItem.
	if defSummaries, dErr := readDeferralSummaries(r, []string{namedItem}); dErr == nil {
		if sum := defSummaries[namedItem]; sum != nil {
			for _, c := range sum.Cases {
				add(c.FollowupID)
			}
		}
	}

	// Direct edges touching namedItem (blockers, dependents, split links).
	edgeQuery := `SELECT item_id, blocked_by FROM item_edges WHERE item_id = ? OR blocked_by = ?`
	var hasKind bool
	if kErr := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('item_edges') WHERE name = 'kind')`).Scan(&hasKind); kErr != nil {
		return nil, nil, 0, readFailure(kErr)
	}
	if hasKind {
		edgeQuery = `SELECT item_id, blocked_by FROM item_edges WHERE (item_id = ? OR blocked_by = ?) AND COALESCE(NULLIF(kind, ''), '` + item.EdgeKindBlockedBy + `') != '` + item.EdgeKindDerivedFrom + `'`
	}
	edgeRows, err := r.Query(edgeQuery, namedItem, namedItem)
	if err != nil && !strings.Contains(err.Error(), "no such table: item_edges") {
		return nil, nil, 0, readFailure(err)
	}
	if err == nil {
		for edgeRows.Next() {
			var fromID, toID string
			if err := edgeRows.Scan(&fromID, &toID); err != nil {
				edgeRows.Close()
				return nil, nil, 0, readFailure(err)
			}
			add(fromID)
			add(toID)
		}
		if err := edgeRows.Err(); err != nil {
			edgeRows.Close()
			return nil, nil, 0, readFailure(err)
		}
		edgeRows.Close()
	}

	// Split family: if namedItem is a split parent or part, include parent + all parts.
	if splits, err := item.ReadSplitsForItems(r, scopeIDs); err == nil {
		for parentID, st := range splits {
			add(parentID)
			for _, p := range st.Parts {
				add(item.StoredSplitPartID(parentID, p))
			}
		}
	}
	if strings.HasPrefix(namedItem, "item-part-") {
		allSplits, err := item.ReadAllSplits(r)
		if err == nil {
			for parentID, st := range allSplits {
				matched := false
				for _, p := range st.Parts {
					if item.StoredSplitPartID(parentID, p) == namedItem {
						matched = true
						break
					}
				}
				if matched {
					add(parentID)
					for _, p := range st.Parts {
						add(item.StoredSplitPartID(parentID, p))
					}
				}
			}
		}
	}

	// Active leased lanes and unsettled read-only runs so lane occupancy and holds stay exact.
	laneRows, err := r.Query(`SELECT lane_id, COALESCE(run_id, '') FROM lanes WHERE state = 'leased'`)
	if err != nil && !strings.Contains(err.Error(), "no such table: lanes") {
		return nil, nil, 0, readFailure(err)
	}
	var leasedRunIDs []string
	if err == nil {
		for laneRows.Next() {
			var laneID, runID string
			if err := laneRows.Scan(&laneID, &runID); err != nil {
				laneRows.Close()
				return nil, nil, 0, readFailure(err)
			}
			if runID != "" {
				leasedRunIDs = append(leasedRunIDs, runID)
			}
			if laneID != "" && !strings.HasPrefix(laneID, "lane-") && !strings.HasPrefix(laneID, "express-") && !strings.HasPrefix(laneID, "desk-") {
				add(laneID)
			}
		}
		if err := laneRows.Err(); err != nil {
			laneRows.Close()
			return nil, nil, 0, readFailure(err)
		}
		laneRows.Close()
	}
	if len(leasedRunIDs) > 0 {
		const chunk = 400
		for start := 0; start < len(leasedRunIDs); start += chunk {
			end := start + chunk
			if end > len(leasedRunIDs) {
				end = len(leasedRunIDs)
			}
			batch := leasedRunIDs[start:end]
			args := make([]any, len(batch))
			for i, id := range batch {
				args[i] = id
			}
			ph := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
			rRows, rErr := r.Query(`SELECT DISTINCT item_id FROM runs WHERE run_id IN (`+ph+`)`, args...)
			if rErr != nil && !strings.Contains(rErr.Error(), "no such table: runs") {
				return nil, nil, 0, readFailure(rErr)
			}
			if rErr == nil {
				for rRows.Next() {
					// A run row whose item_id is NULL belongs to no item; it attributes nothing.
					var id sql.NullString
					if err := rRows.Scan(&id); err != nil {
						rRows.Close()
						return nil, nil, 0, readFailure(err)
					}
					if id.Valid {
						add(id.String)
					}
				}
				if err := rRows.Err(); err != nil {
					rRows.Close()
					return nil, nil, 0, readFailure(err)
				}
				rRows.Close()
			}
		}
	}
	if roByLease, err := runhistory.ReadUnsettledReadOnlyRuns(r); err == nil {
		for _, members := range roByLease {
			for _, m := range members {
				add(m.ItemID)
			}
		}
	}

	// Condition-wait siblings sharing a condition key with namedItem.
	if condWaits, err := readConditionWaits(r); err == nil && len(condWaits[namedItem]) > 0 {
		keys := map[string]bool{}
		for _, cw := range condWaits[namedItem] {
			keys[cw.ConditionKey] = true
		}
		for itemID, waits := range condWaits {
			for _, cw := range waits {
				if keys[cw.ConditionKey] {
					add(itemID)
					break
				}
			}
		}
	}

	items, err := readItemsByIDs(r, def, scopeIDs...)
	if err != nil {
		return nil, nil, 0, err
	}
	return items, places, totalOpen, nil
}

// pendingOccupiesLane reports whether unfinished work still takes its lane for dispatch.
// Under item worktrees a lane is occupied only while the item's worktree is on disk, so a
// kept candidate whose checkout is gone holds no capacity. Other modes keep the lane held.
func pendingOccupiesLane(tick Pass, w *pendingWork) bool {
	if !tick.ItemWorktrees || tick.WorktreeSnapshot == nil {
		return true
	}
	u, ok := tick.WorktreeSnapshot.Items[w.Decision.ItemID]
	return ok && u.HasWorktree
}

// reservationHolders names the items whose unfinished work holds lane's reservation, so a
// reserved count can be traced without reading why --json. A busy lane with no unfinished
// work is named by the lane itself, since item-worktree lanes are named for their item.
func reservationHolders(works map[string]*pendingWork, tick Pass, lane string, idle map[string]bool) []string {
	var ids []string
	for id, w := range works {
		if !idle[id] && !w.Done && !w.LaneReleased && w.Decision.LaneID == lane && pendingOccupiesLane(tick, w) {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return []string{lane}
	}
	return ids
}

// idlePendingWork names the items whose unfinished work holds no lane, using
// the same reservation rules as the planner without changing checkout state.
func idlePendingWork(r *store.Reader, works map[string]*pendingWork, leasedLanes map[string]bool, tick Pass) (map[string]bool, error) {
	var ids []string
	for _, w := range works {
		if !w.Done && !w.LaneReleased && !w.Examining && w.Examiner == nil {
			ids = append(ids, w.Decision.ItemID)
		}
	}
	holds, err := faults.ReadForItems(r, ids, nil)
	if err != nil {
		return nil, readFailure(err)
	}
	idle := map[string]bool{}
	for id, w := range works {
		if w.Done || w.LaneReleased {
			continue
		}
		if tick.ItemWorktrees && !leasedLanes[w.Decision.LaneID] {
			paused, err := internalplanner.UnleasedWorkflowPausedByDispatchScope(r, w, tick.LiveRunIDs)
			if err != nil {
				return nil, readFailure(err)
			}
			if paused {
				idle[id] = true
				continue
			}
		}
		if w.Examining || w.Examiner != nil {
			continue
		}
		runID := ""
		if w.Decision.RunRequest != nil {
			runID = w.Decision.RunRequest.RunID
		}
		abandoned, err := lanestate.AbandonedPendingWork(r, w.Decision.ItemID, runID, w.Candidate != nil, holds[w.Decision.ItemID].Reason)
		if err != nil {
			return nil, readFailure(err)
		}
		idle[id] = abandoned
	}
	return idle, nil
}

func whyInternal(r *store.Reader, tick Pass, policy *Policy, questions QuestionSource, namedItem string, scoped bool, rootIDs ...string) (WhyAnswer, error) {
	answer := WhyAnswer{Rows: []WhyRow{}, Summary: WhySummary{Held: map[string]int{}, BucketCounts: map[string]int{}}, Worktrees: tick.WorktreeSnapshot}
	if entries, err := item.ReadSyncSkippedRoadmapEntries(r); err != nil {
		return answer, readFailure(err)
	} else {
		answer.SkippedRoadmapEntries = entries
	}
	head, err := r.EventHeadSeq()
	if err != nil {
		return answer, readFailure(err)
	}
	answer.EventHeadSeq = head
	var rm heavy.CutoffState
	if err := heavy.ReadCutoffFromReader(r, &rm); err != nil {
		return answer, readFailure(err)
	}
	if rm.Cutoff != nil {
		answer.Cutoff = &rm
	}
	belowCutoff, cutoffActive, err := BelowMilestoneCutoffIDs(r)
	if err != nil {
		return answer, readFailure(err)
	}
	if cutoffActive {
		answer.Summary.AboveCutoff = &cutoffsplit.AboveCounts{}
		answer.Summary.BelowCutoff = &cutoffsplit.BelowCounts{}
	}
	declared, err := definition.ForReader(r)
	if err != nil {
		return answer, readFailure(err)
	}
	answer.Definition = declared.Name
	def := declared.Parsed
	trunkHistory, err := readTrunkHistory(r)
	if err != nil {
		return answer, readFailure(err)
	}
	trunkRewriteHold := trunkHistory.Lost != "" && holdEnabled(def, ReasonTrunkRewritten)
	trunkRewriteReason := rewriteReason(r, trunkHistory)
	var items []itemRow
	var precomputedPlaces map[string]int
	var totalOpen int
	if scoped && namedItem != "" {
		items, precomputedPlaces, totalOpen, err = readScopedItemsForWhy(r, def, namedItem, policy, rootIDs...)
		if err != nil {
			return answer, err
		}
	} else {
		extraIDs := append(overrideIDs(policy), rootIDs...)
		if namedItem != "" {
			extraIDs = append(extraIDs, namedItem)
		}
		items, err = readOpenItems(r, def, extraIDs...)
		if err != nil {
			return answer, err
		}
	}
	openItemIDs := make([]string, len(items))
	for i, it := range items {
		openItemIDs[i] = it.ItemID
	}
	part, err := statepartition.PartitionSnapshotForItems(r, openItemIDs)
	if err != nil {
		return answer, readFailure(err)
	}
	blast, err := statepartition.AssessSnapshotForItems(r, openItemIDs)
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
	if tick.StorePath != "" {
		live, _, lErr := liveRunProcessIDs(tick.StorePath)
		if lErr != nil {
			return answer, readFailure(lErr)
		}
		tick.LiveRunIDs = live
	}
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
			id := item.StoredSplitPartID(parentID, p)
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
	idle, err := idlePendingWork(r, works, busy, tick)
	if err != nil {
		return answer, err
	}
	for id, work := range works {
		if !idle[id] && !work.Done && !work.LaneReleased && pendingOccupiesLane(tick, work) {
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
	envs, err := planWithDetails(context.Background(), r, tick, policy, questions, def, &details)
	if err != nil {
		return answer, err
	}
	if scoped && namedItem != "" && totalOpen > len(items) {
		for _, env := range envs {
			var d Decision
			if err := json.Unmarshal(env.Payload, &d); err == nil && d.ItemID == namedItem {
				if d.Action == ActionDispatch {
					freeLanes := 0
					for _, lane := range offered {
						if !busy[lane] {
							freeLanes++
						}
					}
					if freeLanes <= totalOpen-len(items) {
						return whyInternal(r, tick, policy, questions, namedItem, false, rootIDs...)
					}
				}
				break
			}
		}
	}
	conditionWaits, err := readConditionWaits(r)
	if err != nil {
		return answer, readFailure(err)
	}
	var conditionMeta map[string]ConditionMeta
	if len(conditionWaits) > 0 {
		conditionMeta, err = readConditionMeta(r)
		if err != nil {
			return answer, readFailure(err)
		}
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
					answer.Summary.ReservedHolders = append(answer.Summary.ReservedHolders, reservationHolders(works, tick, lane, idle)...)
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
			answer.Summary.ReservedHolders = append(answer.Summary.ReservedHolders, reservationHolders(works, tick, lane, idle)...)
		}
	}
	sort.Strings(answer.Summary.ReservedHolders)
	places := precomputedPlaces
	if places == nil {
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
		places = map[string]int{}
		for _, it := range ordered {
			if item.InOrder(it.State) {
				places[it.ItemID] = len(places) + 1
			}
		}
	}
	itemFaults := details.Faults
	obstacleHolds := details.ObstacleHolds
	landedItems, err := obstacles.LandedItemsFor(r, openItemIDs)
	if err != nil {
		return answer, readFailure(err)
	}
	pressure, err := pilotfaults.ReadPilotPressure(r)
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
		if lifecycleFor(def, it.Kind).IsFinished(it.State) && it.ItemID != namedItem && !slices.Contains(rootIDs, it.ItemID) {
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
			offerRetrying := liveWorkerRetryingOfferCheck(work, d, liveWorkers, tick.LaneRoot)
			if stuck, err := stuckRunReason(r, d.RunRequest.RunID, at, offerRetrying); err != nil {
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
		eligibleTrunkRewrite := d.Action == ActionDispatch || d.Action == ActionRetry ||
			(d.Action == ActionHold && (d.Reason == ReasonNoLane || isAgentCapacityReason(d.Reason) || d.Reason == ReasonWorktreeBound))
		finished := slices.Contains(def.AllFinished(), it.State)
		if trunkRewriteHold && eligibleTrunkRewrite && !finished && d.From != "running" && d.From != "candidate" {
			d.Action = ActionHold
			d.Reason = trunkRewriteReason
			d.From = "held"
			d.To = ""
			d.DeferredBy = ""
			d.LaneID = ""
			d.RunRequest = nil
			d.Parallel = nil
			identifyDecision(&d)
		}
		quarantineReason := ""
		quarantineAdmission := false
		if blast.HasFaults() && !blast.AllowsItem(it.ItemID) {
			quarantineReason = blast.RefusalReason(it.ItemID)
			if d.Action == ActionDispatch || d.Action == ActionRetry {
				quarantineAdmission = true
				d.Action = ActionHold
				d.Reason = ReasonBlocked
				d.From = "held"
				d.To = ""
				d.LaneID = ""
				d.RunRequest = nil
				d.Parallel = nil
				identifyDecision(&d)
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
		row := WhyRow{Place: places[it.ItemID], ItemID: it.ItemID, Kind: it.Kind, Title: it.Title, RoadmapMilestone: it.RoadmapMilestone, FiledBy: requestFilers[it.ItemID], State: it.State, Position: d.Position, Reason: d.Reason, Why: d.Reason, Class: class, Where: where, Mover: mover, Since: "current plan", ClassSource: "planner", WaitingOn: []string{}, Decision: planned}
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
			row.SetTableReason(row.Why)
		}
		if (d.Reason == ReasonConditionWait || d.Reason == ReasonConditionWaitProbed || d.Reason == ReasonConditionProbeFailed) && len(d.ConditionKeys) > 0 {
			row.Why = d.Reason + ": " + strings.Join(d.ConditionKeys, ", ")
			row.SetTableReason(row.Why)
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
			row.SetTableReason(row.Why)
			if d.Action != ActionHold && d.From != "running" && d.From != "candidate" {
				row.Mover = "the design seat"
			}
		}
		if d.Reason == ReasonRewriteCallDesign {
			row.Why = rewriteCallWhyText(d.RewriteCall)
			row.SetTableReason(row.Why)
			row.Mover = "design"
		}
		if d.Reason == ReasonLeftUndoneDesign {
			row.Why = leftUndoneWhyText(d.LeftUndone)
			row.SetTableReason(row.Why)
			row.Mover = "design"
		}
		if d.Reason == ReasonVerifyRepeatedUnfixed && d.RepeatedUnfixed != nil {
			row.Why = repeatedUnfixedWhyText(*d.RepeatedUnfixed)
			row.SetTableReason(row.Why)
			row.Mover = "design"
		}
		if d.Reason == ReasonFilingRead || (d.Reason == ReasonRunLive && (d.FilingRead || (d.RunRequest != nil && d.RunRequest.NodeID == ReasonFilingRead))) {
			row.Why = "being read"
			row.SetTableReason(row.Why)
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
			if fault.ClearKind == "item" && fault.ClearItem != "" {
				row.Why += "; investigation " + fault.ClearItem
			}
			if fault.AdmissionError != "" {
				row.Why += "; last admission error: " + fault.AdmissionError
			}
			if it.State == lc.Blocked && waiting != nil && waiting.Waiter != "" {
				if !slices.Contains(row.WaitingOn, waiting.Waiter) {
					row.WaitingOn = append(row.WaitingOn, waiting.Waiter)
				}
				if waiting.Reason != "" {
					row.Why += "; also blocked on " + waiting.Waiter + ": " + waiting.Reason
				} else {
					row.Why += "; also blocked on " + waiting.Waiter
				}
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
		case (d.Reason == ReasonDeskCapacity || d.Reason == ReasonDocumentDeskBusy || d.Reason == ReasonForkHeld || d.Reason == ReasonPathHeld || d.Reason == ReasonTrunkBroken || d.Reason == ReasonFixerPackageBusy || d.Reason == "awaits-rewrite") && d.DeferredBy != "":
			row.WaitingOn = append(row.WaitingOn, d.DeferredBy)
		case (d.Reason == ReasonDiagnosisTicketHeld || d.Reason == ReasonDiagnosisFleetSuspended) && d.DeferredBy != "":
			row.WaitingOn = append(row.WaitingOn, "diagnosis ticket "+d.DeferredBy)
			row.Why = "blocked by diagnosis ticket " + d.DeferredBy
			row.SetTableReason(row.Why)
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
			row.SetTableReason(row.Why)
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
			row.SetTableReason(exp.TableReason)
			row.Mover = exp.Mover
		case isAgentCapacityReason(d.Reason):
			runs := splitDeferredRuns(d.DeferredBy)
			if excluded := refusedLaneWaits(configured, it.Express, refused); d.Reason == ReasonAgentLimit && len(excluded) != 0 {
				row.SetTableReason("waiting for lane capacity (lanes out of rotation)")
				row.WaitingOn = append(runs, excluded...)
				row.Why = row.TableReason() + ": " + strings.Join(row.WaitingOn, "; ")
				break
			}
			row.WaitingOn = append(row.WaitingOn, runs...)
			if details.RetryLaneWait[it.ItemID] {
				exp := explainHoldRetryStatus(holdlifecycle.StateRetryAuthorized, d, work, true)
				row.Why = exp.Why
				row.SetTableReason(exp.TableReason)
				if d.CapHold != "" {
					row.Why += " (" + d.CapHold + ")"
					row.SetTableReason(exp.TableReason + " (" + d.CapHold + ")")
				}
				if len(row.WaitingOn) > 0 {
					row.Why += ": " + strings.Join(row.WaitingOn, "; ")
				}
			} else if works[it.ItemID] != nil && !works[it.ItemID].Done && !works[it.ItemID].LaneReleased && works[it.ItemID].Candidate != nil {
				if d.CapHold != "" {
					row.Why += ": " + d.CapHold + " (waiting for agent slot to judge)"
					row.SetTableReason(d.Reason + ": " + d.CapHold)
				} else {
					row.Why += ": waiting for an ordinary agent slot to judge"
				}
				ownLaneReason = "candidate awaits judge slot"
			} else if d.CapHold != "" {
				row.Why = d.Reason + ": " + d.CapHold
				row.SetTableReason(d.Reason + ": " + d.CapHold)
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
			row.SetTableReason(exp.TableReason)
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
			if tick.ItemWorktrees {
				if excluded := refusedLaneWaits([]string{it.ItemID}, it.Express, refused); len(excluded) != 0 {
					row.SetTableReason("waiting for its worktree (out of rotation)")
					row.WaitingOn = excluded
					row.Why = row.TableReason() + ": " + excluded[0]
					break
				}
			}
			if excluded := refusedLaneWaits(configured, it.Express, refused); len(excluded) != 0 {
				row.SetTableReason("waiting for lane capacity (lanes out of rotation)")
				row.WaitingOn = append(laneWaitHolders(offered, it.Express, busy, works, leases, assigned, details.WorkerLanes), excluded...)
				row.Why = row.TableReason() + ": " + strings.Join(row.WaitingOn, "; ")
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
				if err := splitWait(r, &row, it.ItemID, required, states, closeReasons, findings, def); err != nil {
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
		if c := d.BlockConflict; c != nil && d.Reason == ReasonConflictWhale && c.TriageVersion == "" && strings.TrimSpace(c.Text) != "" {
			row.Why += ": " + c.Text
			if c.BodyRef == "" && it.DesignDoc == "" && c.DesignRunID != "" && !strings.HasPrefix(c.ConflictID, escalation.NoSplitConflictPrefix) {
				row.Why += ": no document exists; record the missing home in the owning design or filed request"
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
				if row.Mover == "owner" || row.Mover == "the owner" || strings.HasPrefix(row.Mover, "owner;") || strings.HasPrefix(row.Mover, "the owner;") || d.Reason == ReasonNoPolicy || strings.HasPrefix(d.Reason, ReasonTrunkRewritten) {
					actor = "owner"
				}
				if d.Reason == ReasonConflictOwner || d.Reason == ReasonConflictWhale {
					c := conflicts[it.ItemID]
					isReq, _ := isFiledRequest(r, it.ItemID)
					hasLanded := landedItems[it.ItemID]
					switch {
					case IsGeneratedItem(it.ItemID):
						// A generated item never has a document, so it is never triaged for one: it
						// reaches the owner only by the loop's written question or an objection naming
						// him (reportedBlock). Show that question, not triage wording.
						actor = "drain"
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
						if actor == "operator" || actor == "whale" {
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
					case strings.HasPrefix(c.ConflictID, escalation.NoSplitConflictPrefix), c.BodyRef == "" && it.DesignDoc != "":
						// A conflict without a body reference does not mean the item has no document.
						// The reason already carries the conflict's text; name the move that clears it.
						actor = "drain"
						row.Mover = "resolve the conflict in " + it.DesignDoc
						if strings.HasPrefix(c.ConflictID, escalation.NoSplitConflictPrefix) {
							intakeSource, err := itemIntakeSource(r, it.ItemID)
							if err != nil {
								return answer, readFailure(err)
							}
							row.Mover = escalation.NoSplitFenceFix(intakeSource)
						}
						cmd, cmdErr := acceptedConflictRetryCommand(r, it.ItemID, c)
						if cmdErr != nil {
							row.Mover += "; lookup error: " + cmdErr.Error()
						} else if cmd != "" {
							row.Mover += ", then " + cmd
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
				if d.Reason == ReasonRunUnjudged {
					runID, whyDetail, moverAction, holdErr := runUnjudgedHold(r, it.ItemID, d.SupersedesRunID)
					actor = "operator"
					if runID != "" {
						row.WaitingOn = append(row.WaitingOn, runID)
					}
					if holdErr != nil {
						row.Why += "; lookup error: " + holdErr.Error()
						row.Mover = "lookup error: " + holdErr.Error()
					} else {
						if row.Why == ReasonRunUnjudged {
							row.Why = ReasonRunUnjudged + ": " + whyDetail
						} else {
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
		if cutoffActive {
			cutoffsplit.Add(answer.Summary.AboveCutoff, answer.Summary.BelowCutoff, it.ItemID,
				cutoffsplit.Classify(belowCutoff[it.ItemID], d.Action == ActionHold, d.Reason, d.From == "running", declined))
		}
		if declined {
			row.SetTableReason("")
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
			if row.RawTableReason() != "" {
				row.SetTableReason(row.RawTableReason() + "; " + note)
			} else if row.Reason != "" {
				row.SetTableReason(row.Reason + "; " + note)
			} else {
				row.SetTableReason(note)
			}
			if row.Why != "" {
				row.Why += "; " + note
			} else {
				row.Why = note
			}
		}
		if namedItem != "" {
			var filedAt sql.NullInt64
			if err := r.QueryRow(`SELECT MIN(ts) FROM events WHERE object_type='item' AND object_id=? AND kind=?`, it.ItemID, item.RecordKind).Scan(&filedAt); err != nil {
				return answer, readFailure(err)
			}
			if filedAt.Valid {
				now, _ := tick.At()
				seconds := max(int64(0), (now.UnixMilli()-filedAt.Int64)/1000)
				row.AgeSeconds = &seconds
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
		if pressure.AdmittedBroken != 0 || pressure.Parked != 0 {
			row.PilotPressure = &pressure
			if d.Reason == pilotfaults.PilotCordHold {
				row.Why = pressure.String()
				row.SetTableReason(row.Why)
			}
		}
		applyQuestionHoldState(tick.LiveQuestions, questions, it, d, waiting, &row)
		if it.DesignDoc != "" && len(noticesByDoc[it.DesignDoc]) > 0 {
			row.DependencyNotices = noticesByDoc[it.DesignDoc]
		}
		row.StatusBucket = part.Of(it.ItemID)
		if quarantineReason != "" {
			roots := blast.QuarantineRoots(it.ItemID)
			if quarantineAdmission {
				oldBucket := row.StatusBucket
				if oldBucket != statepartition.BucketInvalid {
					row.StatusBucket = statepartition.BucketHeld
					if answer.Summary.BucketCounts[oldBucket] > 0 {
						answer.Summary.BucketCounts[oldBucket]--
					}
					answer.Summary.BucketCounts[statepartition.BucketHeld]++
				}
				row.Why = quarantineReason
				row.Reason = ReasonBlocked
				row.SetTableReason(quarantineReason)
				if len(roots) > 0 {
					row.Mover = "drain; reconcile the active faulty root: " + strings.Join(roots, ", ")
				}
			} else if len(roots) > 0 && !(len(roots) == 1 && roots[0] == it.ItemID) {
				row.Why += "; " + quarantineReason
				row.SetTableReason(quarantineReason)
			}
		}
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
		row.UnblockCommand = whyUnblockCommand(r, row, tick.StorePath, answerCounts[it.ItemID])
		if row.Reason == ReasonSettleFailed && row.UnblockCommand != "" && !strings.Contains(row.Mover, "tillr drain retry") {
			row.Mover += "; then " + row.UnblockCommand
		}
		if belowCutoff[it.ItemID] {
			markWhyRowBehindCutoff(&row)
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
		if fault, held := itemFaults[it.ItemID]; held && d.Action == ActionHold && d.Reason == fault.Reason {
			if escalated, err := consumerFaultEscalated(r, fault); err != nil {
				return answer, err
			} else if escalated {
				row.Mover = "operator; inspect the consumer escalation: consumer repositories do not file drain-hold code items (D-OD8)"
			}
		}
		answer.Rows = append(answer.Rows, row)
	}
	var condConfigs map[string]settings.Condition
	if len(condInputs) > 0 && tick.Root != "" {
		if cfg, cfgErr := settings.Read(tick.Root); cfgErr == nil {
			condConfigs = cfg.Conditions
		}
	}
	answer.Conditions = buildConditionGroupsWithMeta(condInputs, tick.StorePath, condConfigs, conditionMeta)
	decorateSplitParents(&answer, splits, states, closeReasons, findings, splitStates, def)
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
	if cutoffActive {
		answer.Summary.Goal = releaseGoal(rm, answer.Summary.AboveCutoff, answer.Rows)
		if answer.Summary.AboveCutoff != nil {
			answer.Summary.CutoffBanner = answer.Summary.AboveCutoff.Banner()
		}
	}
	if capSummary, ok, err := capacity.ReadLast(context.Background(), r.StorePath()); err == nil && ok {
		if capSummary.LaneCap > 0 {
			answer.Summary.EffectiveLaneCap = capSummary.LaneCap
		}
		answer.Summary.AIMDState = capSummary.AIMDState
	}
	answer.NoOrderedWork = evaluateNoOrderedWork(answer.Summary, answer.Rows)
	hosted, err := ReadHostedCIStatus(context.Background(), r, tick.Root)
	if err != nil {
		return answer, readFailure(err)
	}
	answer.HostedCI = hosted
	return answer, nil
}

func markWhyRowBehindCutoff(row *WhyRow) {
	if row == nil {
		return
	}
	row.BehindCutoff = true
	for _, value := range []*string{&row.Reason, &row.Why} {
		if !strings.Contains(*value, "behind-cutoff") {
			if *value != "" {
				*value += "; "
			}
			*value += "[behind-cutoff]"
		}
	}
	if !strings.Contains(row.TableReason(), "behind-cutoff") {
		tableReason := row.TableReason()
		if tableReason != "" {
			tableReason += "; "
		}
		row.SetTableReason(tableReason + "[behind-cutoff]")
	}
}

// releaseGoal states the active milestone cutoff for the summary banner. Capacity waits keep
// the cutoff unreached without turning into broken holds; genuine holds or blocks stall it and
// name the first stuck item or the blocked count.
func releaseGoal(rm heavy.CutoffState, above *cutoffsplit.AboveCounts, rows []WhyRow) *WhyGoal {
	if rm.Cutoff == nil || above == nil {
		return nil
	}
	g := WhyGoal{Cutoff: rm.Cutoff.Target, State: "reached", ReadyAboveCutoff: above.Ready}
	switch {
	case above.Running > 0 || above.Ready > 0:
		g.State = "progressing"
	case above.CapacityWait > 0:
		g.State = "waiting for capacity"
	case above.StuckHeld > 0 || above.Blocked > 0:
		g.State = "stalled"
		if top := above.TopStuck(1); len(top) > 0 {
			reason := ""
			for _, row := range rows {
				if row.ItemID == top[0] {
					reason = row.Reason
					break
				}
			}
			g.PrimaryBlocker = top[0] + " held by " + reason
		} else {
			g.PrimaryBlocker = fmt.Sprintf("%d blocked above cutoff", above.Blocked)
		}
	}
	return &g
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
		if owner == nil || *owner != loop.Owner {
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
		blockers = append(blockers, activeRestartBlocker{Name: name, StartedAt: startedAt})
	}
	rows, err := r.Query(`SELECT COALESCE(object_id, ''), ts, payload FROM events WHERE kind = ? AND ts >= ? ORDER BY seq ASC`, HeavyProgressKind, loop.StartedAt)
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
				activeProofs[trunkID] = activeRestartBlocker{Name: name, StartedAt: time.UnixMilli(ts).UTC()}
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
		if !blockers[i].StartedAt.Equal(blockers[j].StartedAt) {
			return blockers[i].StartedAt.Before(blockers[j].StartedAt)
		}
		return blockers[i].Name < blockers[j].Name
	})
	return blockers, nil
}

// sameExecutable returns false on unreadable images so the caller can fall
// back to the installed timestamp.
func sameExecutable(running, installed string, installedInfo os.FileInfo) bool {
	image, err := os.Stat(running)
	if err != nil {
		return false
	}
	if os.SameFile(image, installedInfo) {
		return true
	}
	if image.Size() != installedInfo.Size() {
		return false
	}
	digest := func(path string) (sum [sha256.Size]byte, err error) {
		f, err := os.Open(path)
		if err != nil {
			return sum, err
		}
		defer f.Close()
		h := sha256.New()
		if _, err := io.Copy(h, f); err != nil {
			return sum, err
		}
		h.Sum(sum[:0])
		return sum, nil
	}
	a, err := digest(running)
	if err != nil {
		return false
	}
	b, err := digest(installed)
	return err == nil && a == b
}

func staleLoopBuild(r *store.Reader, root, storePath string, loop *liveLoopSession, works map[string]*pendingWork) (*alarms.Alarm, string, error) {
	if loop == nil {
		return nil, "", nil
	}
	here, err := currentLoopOwner()
	if err != nil || loop.Owner.Domain != here.Domain || loop.Owner.UID != here.UID {
		return nil, "", nil // The recorded PID does not identify a process we can inspect here.
	}
	started := time.UnixMilli(loop.StartedAt).UTC()
	installed, err := os.Stat("/proc/self/exe")
	if err != nil || !installed.ModTime().After(started) {
		return nil, "", nil
	}
	if sameExecutable(fmt.Sprintf("/proc/%d/exe", loop.Owner.PID), "/proc/self/exe", installed) {
		return nil, "", nil // A changed timestamp alone does not make the running build stale.
	}
	if dead, err := ownerDead(&loop.Owner, here); err != nil || dead {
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
		if b.StartedAt.After(req.At) {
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
		row.SetTableReason(row.Why)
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
			// Keep pass-overs in structured history, not in the live worker's status.
			if row.Reason == ReasonRunLive {
				continue
			}
			if summary := formatReadyStepTransitionsSummary(row.ReadyStepTransitions); summary != "" {
				note := "recent pass-overs: " + summary
				if row.Why != "" {
					row.Why += "; " + note
				} else {
					row.Why = note
				}
				base := row.TableReason()
				if base != "" {
					row.SetTableReason(base + "; " + note)
				} else {
					row.SetTableReason(note)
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
			row.SetTableReason(base + "; " + suffix)
		} else {
			row.SetTableReason(suffix)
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
		row.SetTableReason(ReasonForkHeld + ": " + what)
		row.Mover = mover
	}
}

// applyQuestionHolds names the exact questions a task waits on, not only the first, and
// rolls a partly built design's tasks up on its own item (Section 5.2 of the per-step
// question holds design). It also populates structured blocker chains, cycle paths, and
// missing targets for D-DDQ5. Other rows are left as they are.
func applyQuestionHolds(r *store.Reader, root string, questions QuestionSource, it itemRow, d Decision, row *WhyRow) error {
	if err := applyRecoveryWhy(r, it.ItemID, row); err != nil {
		return err
	}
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
		row.SetTableReason(row.Why)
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
		ReasonBackendCapped,
		ReasonSeatCapped,
		ReasonWorkCapped,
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
	return strings.HasPrefix(reason, ReasonBackendMissing+": ")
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
				row.SetTableReason(row.Why)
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
				row.SetTableReason(row.Why)
			} else if row.State == StateLanded && sum.Summary != "" {
				row.Why = sum.Summary
				row.SetTableReason(sum.Summary)
			}
		}
	}
}

func liveWorkerRetryingOfferCheck(work *pendingWork, d Decision, liveWorkers []reportedWorker, laneRoot string) bool {
	if work == nil || len(liveWorkers) == 0 {
		return false
	}
	live := make(map[string]bool, len(liveWorkers))
	for _, worker := range liveWorkers {
		live[worker.id] = true
	}
	for _, node := range parallelNodes(d) {
		if node.RunRequest == nil || !live[node.RunRequest.RunID] || strings.TrimSpace(node.RunRequest.WorkingDir) == "" {
			continue
		}
		laneDir := offerCheckLaneDir(laneRoot, node.LaneID, node.RunRequest.WorkingDir)
		if run.OfferCheckRunning(run.DurableDir(laneDir, node.RunRequest.RunID)) {
			return true
		}
	}
	return false
}

// offerCheckLaneDir resolves the lane directory a run's durable dir sits under. A WorkingDir
// relative to the lane ("worktree") has no parent of its own, so the lane root and lane ID name it.
func offerCheckLaneDir(laneRoot, laneID, workingDir string) string {
	if filepath.IsAbs(workingDir) || laneRoot == "" {
		return filepath.Dir(workingDir)
	}
	return filepath.Join(laneRoot, laneID)
}

func stuckRunReason(r *store.Reader, runID string, at time.Time, offerRetrying bool) (string, error) {
	if runID == "" {
		return "", nil
	}
	rows, err := r.Query(`SELECT kind, payload FROM events
WHERE object_type = 'run' AND object_id = ? AND kind IN (?, ?) ORDER BY seq`,
		runID, run.EndingCallFailedKind, run.RepromptKind)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var (
		endingFailed bool
		reprompts    int
	)
	for rows.Next() {
		var kind string
		var raw []byte
		if err := rows.Scan(&kind, &raw); err != nil {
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
		}
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	if endingFailed && !offerRetrying {
		return ReasonRunEndingCallFailed, nil
	}
	if reprompts >= 3 {
		return ReasonRunReprompted, nil
	}
	return "", nil
}

// LoopHandlerRegistry binds every drain:* HandlerID in holdrules.Rules to the live
// function Loop.Pass or the planner runs for it. Every value is a function value, so
// an ID with no code behind it cannot be registered.
func LoopHandlerRegistry() map[string]escalation.LoopHandler {
	h := func(doc string, fn any) escalation.LoopHandler { return escalation.LoopHandler{Doc: doc, Fn: fn} }
	return map[string]escalation.LoopHandler{
		"drain:scheduleCapacity":            h("re-evaluate lane, desk, worktree and exclusivity availability on the next pass", (*planner).FreeLaneForItem),
		"drain:dispatchReady":               h("stage and launch the next dispatch for a ready item", (*Loop).stageDispatches),
		"drain:dispatchConflictFix":         h("dispatch the conflict repair on the retained candidate", (*Loop).conflictFix),
		"drain:dispatchFilingRead":          h("settle the pre-worker filing flaw reader", (*Loop).settleFilingReadRun),
		"drain:awaitDependency":             h("hold the named wait until its linked item lands or closes", namedWaitHold),
		"drain:reconcileReplan":             h("reconcile ready-step holds when an answered question invalidates a plan", (*Loop).reconcileReadyStepHolds),
		"drain:probeBackend":                h("probe a closed backend and reopen it", (*Loop).startClosedProbeActor),
		"drain:failoverBackend":             h("resolve the step onto an open backend", resolveStepBackend),
		"drain:waitBackendWindow":           h("record the backend window so the item resumes at its reset", (*Loop).recordBackendWindow),
		"drain:requeueGate":                 h("recover a stalled gate and gate the retained candidate again", (*Loop).attemptGateRecovery),
		"drain:settleGateReplay":            h("run the post-verdict trunk replay and settle it", (*Loop).runReplay),
		"drain:settleTerminalRun":           h("settle a run whose item is already terminal", (*Loop).settleTerminalItem),
		"drain:reapLaneChildren":            h("re-check recorded lane child processes", (*Loop).recheckLaneChildren),
		"drain:waitUntilDue":                h("hold until the item's due time", (*planner).NotDue),
		"drain:probeCondition":              h("run declared condition probes while waiters > 0 and clear answered conditions", (*Loop).probeConditions),
		"drain:waitTrunkGreen":              h("refresh lane trunk-green proof", (*Loop).refreshLanesTrunkGreen),
		"drain:proveTrunkOrFileFixer":       h("file the express trunk fixer", (*Loop).fileTrunkFixer),
		"drain:awaitPriorRun":               h("reconcile the earlier loop's run before admission", (*Loop).reconcileBeforeAdmission),
		"drain:waitPolicyOrEscalateWhale":   h("route an unmapped seat up the escalation ladder", (*Loop).routeEscalation),
		"drain:recoverStaging":              h("begin lane staging again", (*Loop).beginLaneStaging),
		"drain:restartFreshOrFileDefect":    h("restart the workflow node in a fresh session", (*Loop).restartWorkflowNode),
		"drain:recoverInfrastructureRepeat": h("clear the infrastructure-repeat hold once its backend recovers on a qualifying probe or run", (*Loop).releaseRecoveredInfrastructureRepeatFaults),
		"drain:rejudgeOrFileDefect":         h("recover the judge handoff", (*Loop).recoverJudgeHandoff),
		"drain:recoverOrFileDefect":         h("recover a cleared settle fault candidate", (*Loop).recoverClearedSettleFaultCandidates),
		"drain:whaleBoundPromote":           h("promote a whale-held conflict to the owner after the bound", escalation.PromoteWhaleBound),
	}
}

// SeatHandlerRegistry binds every seat:* HandlerID to its live dispatch builder.
func SeatHandlerRegistry() map[string]escalation.SeatHandler {
	return map[string]escalation.SeatHandler{
		"seat:worker":      {Doc: "stage the worker session that repairs the candidate", Fn: (*Loop).stageWorkerSession},
		"seat:designer":    {Doc: "stage the design run that amends the spec", Fn: (*Loop).stageAssignedRun},
		"seat:reviewer":    {Doc: "stage the assigned review run for the current candidate", Fn: (*Loop).stageAssignedRun},
		"seat:live-runner": {Doc: "launch the inline command run that records owed live proof", Fn: (*Loop).stageAndLaunchInline},
	}
}

func domainPolicyRegistryBindings() (map[string]bool, map[string]bool) {
	loop := map[string]bool{}
	for id, handler := range LoopHandlerRegistry() {
		loop[id] = handler.Bound()
	}
	seats := map[string]bool{}
	for id, handler := range SeatHandlerRegistry() {
		seats[id] = handler.Bound()
	}
	return loop, seats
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

// questionStateReader is the optional stage-role and unanswered-question inspection a
// QuestionSource may offer beyond Document. The production sources offer it.
type questionStateReader interface {
	StageRole(path string) (string, error)
	DesignUnansweredQuestions(path string) ([]docintake.Question, error)
}

// applyQuestionHoldState tells a question hold whose Vantage OQs are still open from a stale
// hold on an already-DECIDED design document whose OQs are settled (D-WMS3 of the why
// milestone and stale-hold design). It sets QuestionHoldState and the human annotations only;
// the planner's Reason, Class, ClassSource and WaitingOn are never changed. liveSource is
// preferred over questions when set. Icebox holds, diagnostic holds, unmarked prose waits and
// anything it cannot read stay unclassified.
func applyQuestionHoldState(liveSource, questions QuestionSource, it itemRow, d Decision, waiting *item.WaitingOn, row *WhyRow) {
	if row == nil || d.Action != ActionHold {
		return
	}
	switch d.Reason {
	case ReasonIcebox, ReasonDesignDocMissing, ReasonQuestionsUnknown, ReasonQuestionRemoved:
		return
	}
	if strings.HasPrefix(d.Reason, "icebox: ") || (waiting != nil && waiting.Reason == ReasonIcebox) {
		return
	}
	src := liveSource
	if src == nil {
		src = questions
	}
	if src == nil {
		return
	}
	switch {
	case isQuestionHoldReason(d.Reason):
		if !isDesignItemRow(it) && it.QuestionWaits != nil && proseOnlyQuestionRefs(d.QuestionRefs, it.QuestionWaits) {
			return
		}
		decided, hasLive, ok := docDecidedZeroOQs(src, it)
		switch {
		case ok && decided:
			markStaleDecided(row, d, waiting, it)
		case (ok && hasLive) || d.QuestionID != "" || hasMarkedQuestionRef(d.QuestionRefs, it.QuestionWaits):
			row.QuestionHoldState = QuestionHoldLiveOpenOQ
		}
	case d.Reason == ReasonBlocked && waiting != nil && waiting.Waiter == "owner" && waiting.Reason != ReasonIcebox && it.DesignDoc != "":
		decided, hasLive, ok := docDecidedZeroOQs(src, it)
		switch {
		case ok && decided:
			markStaleDecided(row, d, waiting, it)
		case ok && hasLive:
			row.QuestionHoldState = QuestionHoldLiveOpenOQ
			row.SetTableReason(row.TableReason() + " [live open OQ]")
		}
	}
}

func isQuestionHoldReason(reason string) bool {
	return reason == ReasonQuestionOpen || reason == ReasonQuestionBlocked || reason == ReasonQuestionBlockedExternal
}

// markStaleDecided annotates a stale DECIDED hold. The machine reason and class are kept; a
// persisted owner hold gets a mover that keeps the "owner" prefix and names the release path.
func markStaleDecided(row *WhyRow, d Decision, waiting *item.WaitingOn, it itemRow) {
	row.QuestionHoldState = QuestionHoldStaleDecided
	row.SetTableReason(row.TableReason() + " [stale hold: DECIDED, OQs settled]")
	row.Why += " (stale hold: design doc is DECIDED with all OQs settled)"
	if d.Reason == ReasonBlocked && waiting != nil {
		if waiting.Source == item.DesignAuditWaitSource {
			row.Mover = "owner (stale hold: run tillr-item sync to release)"
		} else {
			row.Mover = "owner (stale hold: doc is DECIDED with settled OQs; clear with tillr-item state " + it.ItemID + " in-queue)"
		}
	}
}

// docDecidedZeroOQs reads the item's design document. decided means it is DECIDED with no open
// own or dependency-fragment OQ and no open recorded task wait. hasLive means an OQ is open.
// ok is false when the document or any recorded ref cannot be read, so nothing is called stale.
func docDecidedZeroOQs(src QuestionSource, it itemRow) (decided, hasLive, ok bool) {
	if src == nil || it.DesignDoc == "" {
		return false, false, false
	}
	present, err := src.Document(it.DesignDoc)
	if err != nil || !present.Present {
		return false, false, false
	}
	role := ""
	var unanswered []docintake.Question
	if insp, isInsp := src.(questionStateReader); isInsp {
		if role, err = insp.StageRole(it.DesignDoc); err != nil {
			return false, false, false
		}
		if unanswered, err = insp.DesignUnansweredQuestions(it.DesignDoc); err != nil {
			return false, false, false
		}
	} else {
		for _, q := range present.Questions {
			if q.State != docintake.QuestionAnswered {
				unanswered = append(unanswered, q)
			}
		}
	}
	recordedOpen, recordedOK := recordedOpenQuestion(src, it.QuestionWaits)
	if !recordedOK {
		return false, false, false
	}
	hasLive = len(unanswered) > 0 || recordedOpen
	decided = role == docintake.StageRoleReady && !hasLive
	return decided, hasLive, true
}

// recordedOpenQuestion reports whether a task's marked question refs still name an open
// question in the document they cite. A question settled in the ledger or an anchor is closed.
// ok is false when a ref's document cannot be read.
func recordedOpenQuestion(src QuestionSource, waits *item.QuestionWaits) (open, ok bool) {
	if waits == nil {
		return false, true
	}
	for _, ref := range waits.Refs {
		if ref.QuestionID == "" {
			continue
		}
		present, err := src.Document(ref.DocPath)
		if err != nil {
			return false, false
		}
		if !present.Present || questionIDListed(present.LedgerIDs, ref.QuestionID) || questionIDListed(present.AnchorIDs, ref.QuestionID) {
			continue
		}
		for _, q := range present.Questions {
			if q.ID == ref.QuestionID && q.State != docintake.QuestionAnswered {
				return true, true
			}
		}
	}
	return false, true
}

// proseOnlyQuestionRefs reports whether every planner question ref is an unmarked prose wait,
// which OQ-PSH1 keeps active and which is never a stale Vantage OQ hold.
func proseOnlyQuestionRefs(refs []string, waits *item.QuestionWaits) bool {
	if waits == nil || len(refs) == 0 {
		return false
	}
	byCanonical := questionRefsByCanonical(waits)
	for _, c := range refs {
		if w, matched := byCanonical[c]; !matched || w.QuestionID != "" {
			return false
		}
	}
	return true
}

// hasMarkedQuestionRef reports whether a planner question ref is a marked Vantage question, or
// one the item's recorded waits do not list as an unmarked prose section.
func hasMarkedQuestionRef(refs []string, waits *item.QuestionWaits) bool {
	if len(refs) == 0 {
		return false
	}
	if waits == nil {
		return true
	}
	byCanonical := questionRefsByCanonical(waits)
	for _, c := range refs {
		if w, matched := byCanonical[c]; !matched || w.QuestionID != "" {
			return true
		}
	}
	return false
}

func questionRefsByCanonical(waits *item.QuestionWaits) map[string]item.QuestionRef {
	byCanonical := make(map[string]item.QuestionRef, len(waits.Refs))
	for _, w := range waits.Refs {
		byCanonical[w.Canonical()] = w
	}
	return byCanonical
}

func questionIDListed(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}
