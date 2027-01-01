// Architecture and invariants: docs/reference/tillr-drain-successor.md
package planner

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	faultsPkg "github.com/mschulkind-oss/tillr-drain/faults"
	pilotfaults "github.com/mschulkind-oss/tillr-drain/faults"
	"github.com/mschulkind-oss/tillr-drain/fixer"
	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/internal/amendment"
	"github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr-drain/internal/conditionhold"
	"github.com/mschulkind-oss/tillr-drain/internal/depgraph"
	"github.com/mschulkind-oss/tillr-drain/internal/desk"
	"github.com/mschulkind-oss/tillr-drain/internal/diagnosis"
	"github.com/mschulkind-oss/tillr-drain/internal/dispatchorder"
	"github.com/mschulkind-oss/tillr-drain/internal/docintake"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/flowgraph"
	"github.com/mschulkind-oss/tillr-drain/internal/gatespans"
	"github.com/mschulkind-oss/tillr-drain/internal/holdcause"
	"github.com/mschulkind-oss/tillr-drain/internal/holdlifecycle"
	"github.com/mschulkind-oss/tillr-drain/internal/lanepool"
	"github.com/mschulkind-oss/tillr-drain/internal/liverun"
	"github.com/mschulkind-oss/tillr-drain/internal/outsidework"
	"github.com/mschulkind-oss/tillr-drain/internal/pathclaims"
	"github.com/mschulkind-oss/tillr-drain/internal/pendingprojection"
	policyPkg "github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/runrecovery"
	"github.com/mschulkind-oss/tillr-drain/internal/runtimeconfig"
	"github.com/mschulkind-oss/tillr-drain/internal/stager"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-drain/internal/triage"
	"github.com/mschulkind-oss/tillr-drain/internal/trunkland"
	"github.com/mschulkind-oss/tillr-drain/internal/unrelatedstop"
	"github.com/mschulkind-oss/tillr-drain/lanestate"
	"github.com/mschulkind-oss/tillr-drain/obstacles"
	"github.com/mschulkind-oss/tillr-drain/ownercriteria"
	"github.com/mschulkind-oss/tillr-drain/readiness"
	"github.com/mschulkind-oss/tillr-drain/workflow"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/cutoffadmission"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/testbudgets"
	"github.com/mschulkind-oss/tillr/tlog"
)

// refreshCommandStages re-resolves command_ref stages and preconditions against
// the live root config/tillr/commands.json so retained workflow snapshots pick up
// updated command argvs without requiring items to be re-synced.
func refreshCommandStages(root string, w *flowgraph.Workflow) *flowgraph.Workflow {
	if root == "" || w == nil {
		return w
	}
	needsRefresh := false
	for _, st := range w.Stages {
		if (st.Kind == "command" && st.CommandRef != "") || (st.Precondition != nil && st.Precondition.CommandRef != "") {
			needsRefresh = true
			break
		}
	}
	if !needsRefresh {
		return w
	}
	copied := *w
	copied.Stages = append([]flowgraph.WorkflowStage(nil), w.Stages...)
	for i := range copied.Stages {
		st := copied.Stages[i]
		if st.Kind == "command" && st.CommandRef != "" {
			if err := workflow.ResolveCommand(root, &st); err == nil {
				copied.Stages[i] = st
			}
		}
		if st.Precondition != nil && st.Precondition.CommandRef != "" {
			pre := *st.Precondition
			if err := workflow.ResolvePrecondition(root, &pre); err == nil {
				copied.Stages[i].Precondition = &pre
			}
		}
	}
	return &copied
}

// Plan computes one tick's decisions for items that can participate, in queue order,
// and nothing written. It keeps scalar state facts for inert terminal items without evaluating them.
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
func Plan(r *store.Reader, tick Pass, policy *policyPkg.Policy, questions docintake.QuestionSource) ([]record.Envelope, error) {
	tick.Profile.begin()
	defer tick.Profile.finish()
	start := time.Now()
	d, err := definition.ForReader(r)
	if tick.Profile != nil {
		tick.Profile.observeReader(r)
		tick.Profile.addSeam("sqlite_store", time.Since(start), 0)
		tick.Profile.mu.Lock()
		tick.Profile.Counters.StoreReadBoundaries++
		tick.Profile.mu.Unlock()
	}
	if err != nil {
		return nil, storelog.ReadFailure(err)
	}
	return planDefinition(r, tick, policy, questions, d.Parsed)
}

// planDefinitionCalls is an optional test hook counting planDefinition invocations.
var planDefinitionCalls atomic.Pointer[atomic.Int64]

// planItemsHook is an optional test hook called during planItems computation,
// outside any ReadTx.
var planItemsHook atomic.Pointer[func()]

// readRebaseConflictObjectors identifies answered conflicts whose stored objector head is
// spent (SpentConflictHead, D-SCH1). The history outlives a later closed->answered
// rollback, so these records must not repin the same base on a subsequent plan.
func readRebaseConflictObjectors(r *store.Reader, conflicts map[string]item.Conflict) (map[string]bool, error) {
	out := map[string]bool{}
	for itemID, conflict := range conflicts {
		if conflict.ObjectorHeadSHA == "" || conflict.ConflictID == "" {
			continue
		}
		spent, err := SpentConflictHead(r, itemID, conflict, conflict.ObjectorHeadSHA)
		if err != nil {
			return nil, err
		}
		if spent {
			out[itemID] = true
		}
	}
	return out, nil
}

func planDefinition(r *store.Reader, tick Pass, policy *policyPkg.Policy, questions docintake.QuestionSource, def definition.Definition) ([]record.Envelope, error) {
	tick.Profile.begin()
	defer tick.Profile.finish()
	if counter := planDefinitionCalls.Load(); counter != nil {
		counter.Add(1)
	}
	return planWithDetails(context.Background(), r, tick, policy, questions, def, nil)
}

func planDefinitionWith(ctx context.Context, readTx func(func(*store.Reader) error) error, singleReader *store.Reader, tick Pass, policy *policyPkg.Policy, questions docintake.QuestionSource, def definition.Definition) ([]record.Envelope, error) {
	tick.Profile.begin()
	defer tick.Profile.finish()
	if counter := planDefinitionCalls.Load(); counter != nil {
		counter.Add(1)
	}
	return planWithDetailsWith(ctx, readTx, singleReader, tick, policy, questions, def, nil)
}

// planDetails supplies read faces with facts that are not part of the decisions.
// A no-lane decision alone does not say whether it is an unspent retry waiting
// for capacity, a continuation waiting for its own lane, or a dispatch cap.
type planDetails struct {
	NextOrdinals        map[string]int
	RetryLaneWait       map[string]bool
	WorkerLanes         map[string]string
	MaskedWorkers       map[string]Decision
	Works               map[string]*PendingWork
	DesignHistory       map[string]*PendingWork
	Conflicts           map[string]item.Conflict
	Faults              map[string]runhistory.ItemFault
	ObstacleHolds       map[string]obstacles.Hold
	Items               []ItemRow
	ItemIDs             []string
	RunIDs              []string
	Edges               map[string][]itemEdge
	Splits              map[string]item.SplitStatement
	PendingSplitCalls   map[string]item.SplitCall
	NoSplitCalls        map[string]item.SplitCall
	amendedSplitCalls   map[string]amendment.AmendedSplitCall
	PendingRewriteCalls map[string]item.RewriteCall
	answeredRewriteRuns map[string]bool
	pendingLeftUndone   map[string][]item.LeftUndoneEntry
	repeatedUnfixed     map[string]VerifyRepeatedUnfixed
	IceboxDocs          map[string]docintake.IceboxEntry
	DesignDocHolds      map[string]Decision
}

func planWithDetails(ctx context.Context, r *store.Reader, tick Pass, policy *policyPkg.Policy, questions docintake.QuestionSource, def definition.Definition, details *planDetails) ([]record.Envelope, error) {
	return planWithDetailsWith(ctx, func(fn func(*store.Reader) error) error { return fn(r) }, r, tick, policy, questions, def, details)
}

// CapBaselines is the policy file's three cap maps as the store resolver takes them. A nil
// policy has no baselines.
func CapBaselines(p *policyPkg.Policy) runtimeconfig.CapBaselines {
	if p == nil {
		return runtimeconfig.CapBaselines{}
	}
	return runtimeconfig.CapBaselines{Backend: p.BackendCaps, Seat: p.SeatCaps, Work: p.WorkCaps}
}

func planWithDetailsWith(ctx context.Context, readTx func(func(*store.Reader) error) error, singleReader *store.Reader, tick Pass, policy *policyPkg.Policy, questions docintake.QuestionSource, def definition.Definition, details *planDetails) ([]record.Envelope, error) {
	tick.Profile.begin()
	defer tick.Profile.finish()
	questions = tick.Profile.wrapQuestions(questions)
	readTx = tick.Profile.wrapReadTx(readTx)
	if err := tick.Check(); err != nil {
		return nil, err
	}
	at, err := tick.At()
	if err != nil {
		return nil, err
	}
	if tick.PassSubphase != nil {
		tick.PassSubphase(PassSnapshotLoad)
	}
	var shut, quotaShut map[string]bool
	var items []ItemRow
	var boardStates map[string]string
	var boardFindings map[string]bool
	var openItemIDs, openRunIDs []string
	needsHelpReady := map[string]bool{}
	var works, designHistory map[string]*PendingWork
	var edges map[string][]itemEdge
	var lanes map[string]bool
	var unlaunchedLanes map[string]bool
	var blockedWaits map[string]item.WaitingOn
	if err := readTx(func(r *store.Reader) error {
		var err error
		quotaShut, err = policyPkg.ReadQuotaOnlyShut(r, at, policy)
		if err != nil {
			return storelog.ReadFailure(err)
		}
		shut, err = withInfrastructureClosed(r, quotaShut, nil)
		if err != nil {
			return storelog.ReadFailure(err)
		}
		// Read items and their pending runs in one snapshot. An examination can
		// mark a run done and block its item on the owner in the same write.
		// Pairing the old queued item with the finished run would dispatch it again.
		if details != nil && details.Items != nil {
			items = details.Items
		} else {
			items, boardStates, boardFindings, err = readPlanningItems(r, def)
			if err != nil {
				return err
			}
		}
		if details != nil && details.ItemIDs != nil {
			openItemIDs = details.ItemIDs
		} else {
			openItemIDs = make([]string, 0, len(items))
			for _, it := range items {
				if !docintake.FinishedState(def, it.State) {
					openItemIDs = append(openItemIDs, it.ItemID)
				}
			}
		}
		if details != nil && details.RunIDs != nil {
			openRunIDs = details.RunIDs
		} else {
			openRunIDs, err = readOpenRunIDs(r, openItemIDs)
			if err != nil {
				return storelog.ReadFailure(err)
			}
		}
		if details != nil && details.Works != nil && details.DesignHistory != nil {
			works, designHistory = details.Works, details.DesignHistory
		} else if cached, ok, err := ReadPendingHistoryStateIfCached(r); err != nil {
			return storelog.ReadFailure(err)
		} else if ok {
			works, designHistory = cached.Works, cached.ByRun
		} else {
			pendingItemIDs := slices.Clone(openItemIDs)
			for _, it := range items {
				if docintake.FinishedState(def, it.State) {
					pendingItemIDs = append(pendingItemIDs, it.ItemID)
				}
			}
			works, designHistory, err = ReadPendingHistoryForItems(r, pendingItemIDs, openRunIDs)
			if err != nil {
				return storelog.ReadFailure(err)
			}
		}
		var blockedIDs []string
		for i := range items {
			if items[i].State == lifecycleFor(def, items[i].Kind).Blocked {
				blockedIDs = append(blockedIDs, items[i].ItemID)
			}
		}
		blockedWaits, err = readBlockedWaitingOnForItems(r, blockedIDs)
		if err != nil {
			return err
		}
		if tick.ObserveQueue != nil {
			return tick.ObserveQueue(r, blockedWaits)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if tick.PassSubphase != nil {
		tick.PassSubphase(PassFrontierReadiness)
	}
	tick.Profile.setCounts(len(items), len(openItemIDs), -1)
	if err := readTx(func(r *store.Reader) error {
		var err error
		designerByDoc := map[string]*desk.LastDesigner{}
		designersByDoc := map[string][]*desk.LastDesigner{}
		for i := range items {
			if !tick.PlansItem(items[i].ItemID, works[items[i].ItemID]) {
				continue
			}
			if doc := deskDocument(items[i], tick.Comments); doc != "" {
				d, ok := designerByDoc[doc]
				if !ok {
					d, err = desk.ReadDesigner(r, doc)
					if err != nil {
						return storelog.ReadFailure(err)
					}
					designerByDoc[doc] = d
				}
				items[i].Designer = d
				ds, ok := designersByDoc[doc]
				if !ok {
					ds, err = desk.ReadDesignersFor(r, doc)
					if err != nil {
						return storelog.ReadFailure(err)
					}
					designersByDoc[doc] = ds
				}
				items[i].Designers = ds
			}
		}
		if details != nil && details.Edges != nil {
			edges = details.Edges
		} else {
			edges, err = readEdgesForItems(r, openItemIDs)
			if err != nil {
				return err
			}
		}
		if details == nil || details.Items == nil {
			// A caller that supplies its items has ordered them already.
			items, err = promoteBlockersWithWorksAndWaits(r, items, edges, works, def, blockedWaits)
			if err != nil {
				return err
			}
		}
		var laneRuns map[string]string
		lanes, err = readLanesWithRuns(r, at, &laneRuns)
		if err != nil {
			return err
		}
		unlaunchedLanes, err = unlaunchedStageFailedLanes(r, laneRuns, works)
		return err
	}); err != nil {
		return nil, err
	}

	if tick.PassSubphase != nil {
		tick.PassSubphase(PassSnapshotLoad)
	}
	var history runHistory
	latestFinished := map[string]string{}
	var priors map[string][]policyPkg.PriorRun
	var retries map[string]runhistory.RetryRow
	retryFromNodes := map[string]map[string]runhistory.RetryFromNodePayload{}
	if err := readTx(func(r *store.Reader) error {
		var err error
		history, err = readRunHistoryForItems(r, openItemIDs, openRunIDs)
		if err != nil {
			return err
		}
		priors, err = ReadPriorRunsWithOutcomesForItems(r, openItemIDs, openRunIDs, designHistory, latestFinished)
		if err != nil {
			return err
		}
		retries, err = runhistory.ReadRetriesForItems(r, openItemIDs)
		if err != nil {
			return err
		}
		for itemID := range retries {
			m, err := runhistory.ReadRetryFromNode(r, itemID)
			if err != nil {
				return err
			}
			if len(m) > 0 {
				retryFromNodes[itemID] = m
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	classes, latest := indexPriorRuns(priors)
	// Acquitted executions still count toward run ids, but not the failure walk.
	// Keep their ordinal history intact and remove them only from attempt policy.
	attemptPriors := map[string][]policyPkg.PriorRun{}
	for id, runs := range priors {
		for _, prior := range runs {
			if !triage.AcquittedRefusal(history.Refusals[prior.RunID], trunkland.RefusalTrunkAlreadyRed) {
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
	case *docintake.VantageQuestions:
		root = source.Root
	case interface{ RootDir() string }:
		root = source.RootDir()
	}
	if root == "" {
		root = tick.Root
	}
	unshared := map[string]bool{}
	rewriteHolds, rewriteOwnerHolds := map[string]string{}, map[string]string{}
	if docintake.HasPrerequisite(def, definition.PrerequisiteDesignDocument) && def.Completes == "landing" {
		if tick.DocPrereqs != nil && tick.DocPrereqs.Valid {
			if tick.DocPrereqs.Unshared != nil {
				unshared = tick.DocPrereqs.Unshared
			}
			if tick.DocPrereqs.RewriteHolds != nil {
				rewriteHolds = tick.DocPrereqs.RewriteHolds
			}
			if tick.DocPrereqs.RewriteOwnerHolds != nil {
				rewriteOwnerHolds = tick.DocPrereqs.RewriteOwnerHolds
			}
		} else if singleReader == nil {
			var syncState item.SyncStoreState
			var intakes map[string]docintake.IdeaIntakeResult
			itemStates := make(map[string]string, len(items))
			for _, it := range items {
				itemStates[it.ItemID] = it.State
			}
			if err := readTx(func(r *store.Reader) error {
				var rErr error
				syncState, rErr = item.ReadSyncStoreState(r)
				if rErr != nil {
					return rErr
				}
				intakes, rErr = docintake.ReadAllIdeaIntakes(r)
				return rErr
			}); err != nil {
				return nil, err
			}
			unshared, rewriteHolds, rewriteOwnerHolds, err = docintake.DocumentPrerequisitesFromInputs(root, syncState, intakes, itemStates, triage.IsGeneratedItem)
			if err != nil {
				return nil, err
			}
		} else {
			if err := readTx(func(r *store.Reader) error {
				if details != nil && len(details.ItemIDs) > 0 {
					unshared, rewriteHolds, rewriteOwnerHolds, err = docintake.DocumentPrerequisitesForItems(r, root, tick.ProseRewrite, questions, triage.IsGeneratedItem, details.ItemIDs)
				} else {
					unshared, rewriteHolds, rewriteOwnerHolds, err = docintake.DocumentPrerequisites(r, root, tick.ProseRewrite, questions, triage.IsGeneratedItem)
				}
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
	if vq, ok := questions.(*docintake.VantageQuestions); ok && vq != nil && vq.Context != nil {
		planCtx = vq.Context
	}
	readyRows := make([]ItemRow, 0)
	for _, row := range items {
		if !tick.PlansItem(row.ItemID, works[row.ItemID]) || row.State != lifecycleFor(def, row.Kind).Ready || (!desk.ItemIsComment(row.ItemID) && unshared[row.ItemID]) {
			continue
		}
		readyRows = append(readyRows, row)
	}
	storedFields := make(map[string]runhistory.StoredBlockFields, len(readyRows))
	if len(readyRows) > 0 {
		readyIDs := make([]string, len(readyRows))
		for i, row := range readyRows {
			readyIDs[i] = row.ItemID
		}
		if err := readTx(func(r *store.Reader) error {
			var fErr error
			storedFields, fErr = readStoredBlockFieldsForItems(r, readyIDs)
			return fErr
		}); err != nil {
			return nil, err
		}
	}
	inputs, err := computeRunInputsBatch(planCtx, readyRows, storedFields, policy, root, buildHash)
	if err != nil {
		if runhistory.IsGatherMiss(err) {
			return nil, err
		}
		return nil, storelog.ReadFailure(err)
	}

	if tick.PassSubphase != nil {
		tick.PassSubphase(PassFrontierReadiness)
	}
	states := maps.Clone(boardStates)
	if states == nil {
		states = make(map[string]string, len(items))
	}
	itemFindings := maps.Clone(boardFindings)
	if itemFindings == nil {
		itemFindings = make(map[string]bool, len(items))
	}
	for _, itemRow := range items {
		states[itemRow.ItemID] = itemRow.State
		if itemRow.HasFinding || item.IsResolvedElsewhereClose(itemRow.State, itemRow.CloseReason) {
			itemFindings[itemRow.ItemID] = true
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
		if tick.PlansItem(id, works[id]) && !docintake.FinishedState(def, states[id]) {
			plannedEdges[id] = blockers
		}
	}
	var green string
	if def.Completes == "landing" && root != "" {
		gatePolicy, _, e := drainmodel.ReadGatePolicy(root)
		if e != nil {
			return nil, e
		}
		// The planner needs green to prove landed dependencies. The loop can
		// reuse that observation to select fresh starts' bases.
		if lanepool.HasLandedBlocker(states, plannedEdges) {
			gitCtx := context.Background()
			if tick.StartRefs != nil && len(tick.StartRefs.GitEnv) > 0 {
				gitCtx = heavy.WithGitEnv(gitCtx, tick.StartRefs.GitEnv)
			}
			if tick.PassSubphase != nil {
				tick.PassSubphase(PassGitWorktreeProbes)
			}
			tick.Profile.addGit(func() {
				if tick.StartRefs != nil {
					green, err = tick.StartRefs.Proved(gitCtx, root, gatePolicy.LaneBase)
				} else {
					green, err = lanepool.ProvedLaneBase(gitCtx, root, gatePolicy.LaneBase)
				}
			})
			if err != nil {
				return nil, err
			}
			if tick.PassSubphase != nil {
				tick.PassSubphase(PassFrontierReadiness)
			}
		}
	}
	unproved := map[string]string{}
	if def.Completes == "landing" {
		if tick.StartRefs != nil && tick.StartRefs.PurePass {
			if err := readTx(func(r *store.Reader) error {
				unproved, err = lanepool.UnprovedBlockersPure(r, green, tick.StartRefs.UnprovedSet, states, plannedEdges)
				return err
			}); err != nil {
				return nil, err
			}
		} else {
			var commits map[string]lanepool.LandedBlockerCommit
			if err := readTx(func(r *store.Reader) error {
				commits, err = lanepool.ReadLandedBlockerCommits(r, states, plannedEdges)
				return err
			}); err != nil {
				return nil, err
			}
			tip := trunkBranchFor(root)
			gitCtx := context.Background()
			if tick.StartRefs != nil {
				tip = tick.StartRefs.Tip
				if len(tick.StartRefs.GitEnv) > 0 {
					gitCtx = heavy.WithGitEnv(gitCtx, tick.StartRefs.GitEnv)
				}
			}
			if tick.PassSubphase != nil {
				tick.PassSubphase(PassGitWorktreeProbes)
			}
			tick.Profile.addGit(func() {
				unproved, err = lanepool.UnprovedBlockersFromCommits(gitCtx, root, green, tip, states, plannedEdges, commits)
			})
			if err != nil {
				return nil, err
			}
			if tick.PassSubphase != nil {
				tick.PassSubphase(PassFrontierReadiness)
			}
		}
	}
	var liveFailed map[string]bool
	if def.Completes == "landing" {
		if err := readTx(func(r *store.Reader) error {
			var err error
			liveFailed, err = liverun.FailedItemSet(r, states)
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
			owed, err := liverun.OwedItemSet(r)
			if err != nil {
				return err
			}
			holds, _ = lanepool.LiveProofBlockersPure(owed, states, plannedEdges)
			return nil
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
	if tick.PassSubphase != nil {
		tick.PassSubphase(PassConflictHoldProjection)
	}
	var forks []plannedFork
	var deskOwners map[string]string
	var conflicts map[string]item.Conflict
	var rawConflicts map[string]item.Conflict
	var rebaseConflictObjectors map[string]bool
	var supersededPostGate map[string]bool
	var splitCalls, noSplitCalls map[string]item.SplitCall
	var amendedSplitCalls map[string]amendment.AmendedSplitCall
	var rewriteCalls map[string]item.RewriteCall
	var answeredRewriteRuns map[string]bool
	var filingReads map[string]item.FilingRead
	var filedRequests map[string]bool
	var filedRequestWords map[string]string
	var pendingLeftUndone map[string][]item.LeftUndoneEntry
	var repeatedUnfixed map[string]VerifyRepeatedUnfixed
	var breakerTriages map[string]BreakerTriage
	var breakerInvalid map[string][]BreakerInvalid
	var circuitBreakers map[string]runhistory.CircuitBreakerState
	var auxiliaryAttempts map[string]map[string]int
	var splits map[string]item.SplitStatement
	leasedLanes := maps.Clone(lanes)
	if err := readTx(func(r *store.Reader) error {
		var err error
		forks, err = liveForksForItems(r, at, works, items)
		if err != nil {
			return storelog.ReadFailure(err)
		}
		deskOwners, err = desk.ReadDeskOwners(r, lanes)
		if err != nil {
			return storelog.ReadFailure(err)
		}
		// A terminal run released its lease, but its candidate still occupies the
		// worktree until settlement and judgment have accounted for it.
		var workItemIDs []string
		for _, work := range works {
			if !work.Done && !work.LaneReleased && !work.LaneBusyByOther {
				workItemIDs = append(workItemIDs, work.Decision.ItemID)
			}
		}
		holds, err := faultsPkg.ReadForItems(r, workItemIDs, nil)
		if err != nil {
			return storelog.ReadFailure(err)
		}
		for _, work := range works {
			if work.Done || work.LaneReleased || work.LaneBusyByOther {
				continue
			}
			runID := ""
			if work.Decision.RunRequest != nil {
				runID = work.Decision.RunRequest.RunID
			}
			abandoned, err := lanestate.AbandonedPendingWork(r, work.Decision.ItemID, runID, work.Candidate != nil, holds[work.Decision.ItemID].Reason)
			if err != nil {
				return storelog.ReadFailure(err)
			}
			if abandoned && (work.Examining || work.Examiner != nil) && !leasedLanes[work.Decision.LaneID] {
				abandoned = false
			}
			if abandoned || unleasedKeptWithoutWorktree(tick, work, leasedLanes[work.Decision.LaneID]) {
				continue
			}
			// An item directory can stay kept without reserving a reusable pool checkout.
			if tick.ItemWorktrees && !leasedLanes[work.Decision.LaneID] {
				paused, err := UnleasedWorkflowPausedByDispatchScope(r, work, tick.LiveRunIDs)
				if err != nil {
					return err
				}
				if paused {
					continue
				}
			}
			lanes[work.Decision.LaneID] = true
			deskOwners[work.Decision.LaneID] = work.Decision.ItemID
		}
		if details != nil && details.Conflicts != nil {
			conflicts = details.Conflicts
		} else {
			conflicts, err = item.ReadConflictsForItems(r, openItemIDs)
			if err != nil {
				return storelog.ReadFailure(err)
			}
		}
		rawConflicts = conflicts
		conflicts, supersededPostGate, err = filterSupersededPostGateConflicts(r, conflicts)
		if err != nil {
			return storelog.ReadFailure(err)
		}
		rebaseConflictObjectors, err = readRebaseConflictObjectors(r, conflicts)
		if err != nil {
			return storelog.ReadFailure(err)
		}
		if details != nil && details.PendingSplitCalls != nil && details.NoSplitCalls != nil {
			splitCalls, noSplitCalls = details.PendingSplitCalls, details.NoSplitCalls
		} else {
			splitCalls, noSplitCalls, err = docintake.ReadSplitCallsForPlannerForItems(r, openItemIDs)
			if err != nil {
				return storelog.ReadFailure(err)
			}
		}
		if details != nil && details.amendedSplitCalls != nil {
			amendedSplitCalls = details.amendedSplitCalls
		} else {
			amendedSplitCalls, err = amendment.ReadAmendedSplitCallsForPlanner(r, openItemIDs)
			if err != nil {
				return storelog.ReadFailure(err)
			}
		}
		if details != nil && details.PendingRewriteCalls != nil {
			rewriteCalls = details.PendingRewriteCalls
		} else {
			rewriteCalls, _, err = amendment.ReadRewriteCallsForItems(r, openItemIDs)
			if err != nil {
				return storelog.ReadFailure(err)
			}
		}
		if details != nil && details.answeredRewriteRuns != nil {
			answeredRewriteRuns = details.answeredRewriteRuns
		} else {
			answeredRewriteRuns, err = amendment.ReadAnsweredRewriteRunsForItems(r, openItemIDs)
			if err != nil {
				return storelog.ReadFailure(err)
			}
		}
		filingReads, err = item.ReadFilingReadsForItems(r, openItemIDs)
		if err != nil {
			return storelog.ReadFailure(err)
		}
		filedRequests, err = item.ReadFiledRequestsForItems(r, openItemIDs)
		if err != nil {
			return storelog.ReadFailure(err)
		}
		if len(filedRequests) > 0 {
			filedRequestWords, err = readFiledRequestWordsForItems(r, openItemIDs)
			if err != nil {
				return storelog.ReadFailure(err)
			}
		}
		if details != nil && details.pendingLeftUndone != nil {
			pendingLeftUndone = details.pendingLeftUndone
		} else {
			pendingLeftUndone, err = readPendingLeftUndoneForItems(r, openItemIDs)
			if err != nil {
				return storelog.ReadFailure(err)
			}
		}
		if details != nil && details.repeatedUnfixed != nil {
			repeatedUnfixed = details.repeatedUnfixed
		} else {
			repeatedUnfixed, err = readPendingVerifyRepeatedUnfixedForItems(r, openItemIDs)
			if err != nil {
				return storelog.ReadFailure(err)
			}
		}
		circuitBreakers, err = runhistory.ReadCircuitBreakerStatesForItems(r, openItemIDs)
		if err != nil {
			return storelog.ReadFailure(err)
		}
		breakerTriages, breakerInvalid, err = ReadBreakerLedgerForItems(r, openItemIDs)
		if err != nil {
			return storelog.ReadFailure(err)
		}
		auxiliaryAttempts, err = readAuxiliaryAttemptCounts(r, openItemIDs)
		if err != nil {
			return storelog.ReadFailure(err)
		}
		if details != nil && details.Splits != nil {
			splits = details.Splits
		} else {
			splits, err = item.ReadSplitsForItems(r, openItemIDs)
			if err != nil {
				return storelog.ReadFailure(err)
			}
		}
		return readSplitPartStates(r, states, splits)
	}); err != nil {
		return nil, err
	}
	splitParts := item.SplitPartIndex(splits)
	for itemID, call := range noSplitCalls {
		if call.DesignRunID != "" && latest[itemID] == call.DesignRunID && call.RunID != "" && !isPreVerifyS1Refusal(history.Endings[call.RunID]) {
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
	var splitCallAttempts map[string]map[int]bool
	if err := readTx(func(r *store.Reader) error {
		for i := range items {
			row := items[i]
			lc := lifecycleFor(def, row.Kind)
			if row.State != lc.Blocked {
				continue
			}
			var waiting *item.WaitingOn
			if w, ok := blockedWaits[row.ItemID]; ok {
				wCopy := w
				waiting = &wCopy
			}
			if rawConflicts[row.ItemID].HasIndependentWait(waiting) {
				waits[row.ItemID] = *waiting
			} else if supersededPostGate[row.ItemID] {
				items[i].State = lc.Ready
			}
		}
		if tick.AvailableLanes == nil {
			rows, err := r.Query(`SELECT lane_id FROM lanes ORDER BY lane_id`)
			if err != nil {
				return storelog.ReadFailure(err)
			}
			var offered []string
			for rows.Next() {
				var id string
				if err := rows.Scan(&id); err != nil {
					rows.Close()
					return storelog.ReadFailure(err)
				}
				offered = append(offered, id)
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return storelog.ReadFailure(err)
			}
			rows.Close()
			tick.AvailableLanes = &offered
		}
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='node_runs')`).Scan(&hasNodes); err != nil {
			return storelog.ReadFailure(err)
		}
		var err error
		requests, err = readRequestIDsForItems(r, openItemIDs)
		if err != nil {
			return storelog.ReadFailure(err)
		}
		runIDsByItem, err = readAllRunIDsForItems(r, openItemIDs)
		if err != nil {
			return storelog.ReadFailure(err)
		}
		landedAttempts, err = readLandedAttemptsForItems(r, openItemIDs)
		if err != nil {
			return storelog.ReadFailure(err)
		}
		splitCallAttempts, err = readSplitCallDesignAttempts(r, openItemIDs)
		if err != nil {
			return storelog.ReadFailure(err)
		}
		if details == nil || details.ItemIDs == nil {
			for _, row := range items {
				if lifecycleFor(def, row.Kind).IsFinished(row.State) && tick.PlansItem(row.ItemID, works[row.ItemID]) {
					finishedIDs = append(finishedIDs, row.ItemID)
				}
			}
		}
		finishedRunIDs, finishedTerminalCounts, err = readFinishedRunCountsForItems(r, finishedIDs)
		if err != nil {
			return storelog.ReadFailure(err)
		}
		if hasNodes {
			nodeItems := openItemIDs
			if len(finishedIDs) > 0 {
				nodeItems = append(append([]string(nil), openItemIDs...), finishedIDs...)
			}
			nodeMaxByItem, err = readNodeAttemptMaxesForItems(r, nodeItems)
			if err != nil {
				return storelog.ReadFailure(err)
			}
		}
		var hasNeedsHelp bool
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='comment_needs_help')`).Scan(&hasNeedsHelp); err != nil {
			return storelog.ReadFailure(err)
		}
		if hasNeedsHelp {
			rows, err := r.Query(`SELECT DISTINCT design_item_id FROM comment_needs_help WHERE status = 'done'`)
			if err != nil {
				return storelog.ReadFailure(err)
			}
			defer rows.Close()
			for rows.Next() {
				var id string
				if err := rows.Scan(&id); err != nil {
					return storelog.ReadFailure(err)
				}
				needsHelpReady[id] = true
			}
			if err := rows.Err(); err != nil {
				return storelog.ReadFailure(err)
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if tick.PassSubphase != nil {
		tick.PassSubphase(PassDecisionPlanning)
	}
	commentHolds := map[string]string{}
	for _, row := range items {
		if docintake.HasPrerequisite(def, definition.PrerequisiteDesignQuestions) && item.IsCommentItem(row.ItemID) && !docintake.FinishedState(def, row.State) {
			commentHolds[plannerDocumentKey(root, row.DesignDoc)] = row.ItemID
		}
	}
	attempts, nodeCounts := map[string]int{}, map[string]int{}
	for _, row := range items {
		if !tick.PlansItem(row.ItemID, works[row.ItemID]) {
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
		details.NextOrdinals = attempts
	}
	var faults map[string]runhistory.ItemFault
	var recoveryGrants map[string]runhistory.RunRecoveryGrant
	var obstacleHolds map[string]obstacles.Hold
	var releasedObstacles map[string]string
	var conditionWaits map[string][]item.ConditionWait
	var conditionMeta map[string]conditionhold.ConditionMeta
	var initialActiveOrdinary map[string]string
	var initialActiveJudge map[string]string
	var initialActiveMechanic map[string]string
	var initialActiveExpress map[string]string
	var initialOcc OccupancySnapshot
	var backendCaps, seatCaps, workCaps map[string]int
	var initialActiveExcl, initialExclBusy []ExclusiveBlocker
	var charterSyncError string
	var cutoffState heavy.CutoffState
	var cutoffAdmitted map[string]bool
	var dispatchScopeActive bool
	var dispatchSources []string
	var dispatchRules runtimeconfig.ResolvedDispatchScopeRules
	var pilot *runtimeconfig.DispatchPilot
	var admittedByDispatchScope map[string]bool
	var dispatchRoadmaps []string
	var dispatchRoadmapLinks map[string][]string
	var dispatchUnpaused []string
	var followups map[string][]string
	exclByID := ExclusiveByIDFromRows(items)
	if err := readTx(func(r *store.Reader) error {
		var err error
		faults, err = runhistory.ReadItemFaultsForItems(r, openItemIDs, openRunIDs)
		if err != nil {
			return storelog.ReadFailure(err)
		}
		recoveryGrants, err = runhistory.ReadRunRecoveryGrants(r, openItemIDs)
		if err != nil {
			return storelog.ReadFailure(err)
		}
		obstacleHolds, releasedObstacles, err = triage.ReadObstacleHoldsForItems(r, openItemIDs, openRunIDs)
		if err != nil {
			return storelog.ReadFailure(err)
		}
		conditionWaits, err = conditionhold.Load(r)
		if err != nil {
			return storelog.ReadFailure(err)
		}
		if len(conditionWaits) > 0 {
			conditionMeta, err = conditionhold.LoadMeta(r)
			if err != nil {
				return storelog.ReadFailure(err)
			}
		}
		if err := heavy.ReadCutoffFromReader(r, &cutoffState); err != nil {
			return storelog.ReadFailure(err)
		}
		cutoffAdmitted, err = MilestoneAdmittedSet(r, cutoffState.Cutoff)
		if err != nil {
			return err
		}
		pilot, err = runtimeconfig.ReadDispatchPilotFromReader(r)
		if err != nil {
			return storelog.ReadFailure(err)
		}
		if pilot != nil {
			dispatchScopeActive, _, _ = runtimeconfig.EffectiveDispatchScope(nil, false, nil, nil, pilot)
			admittedByDispatchScope, err = pilotDispatchAdmitted(r, pilot, cutoffState.Cutoff, cutoffAdmitted)
			if err != nil {
				return storelog.ReadFailure(err)
			}
		} else {
			storedSources, sourcesSet, err := runtimeconfig.ReadDispatchIntakeSourcesPresenceFromReader(r)
			if err != nil {
				return storelog.ReadFailure(err)
			}
			dispatchRoadmaps, err = runtimeconfig.ReadDispatchRoadmapFocusFromReader(r)
			if err != nil {
				return storelog.ReadFailure(err)
			}
			dispatchRoadmapLinks, err = item.ReadRoadmapLinks(r)
			if err != nil {
				return storelog.ReadFailure(err)
			}
			storedRules, err := runtimeconfig.ReadDispatchScopeRulesFromReader(r)
			if err != nil {
				return storelog.ReadFailure(err)
			}
			dispatchScopeActive, dispatchSources, dispatchRules = runtimeconfig.EffectiveDispatchScope(storedSources, sourcesSet, dispatchRoadmaps, storedRules, nil)
			if dispatchScopeActive {
				dispatchUnpaused, err = runtimeconfig.ReadDispatchScopeUnpausedFromReader(r)
				if err != nil {
					return storelog.ReadFailure(err)
				}
				followups, err = readFollowupTargets(r)
				if err != nil {
					return err
				}
			}
		}
		_ = r.QueryRow(`SELECT value FROM meta WHERE key = ?`, item.CharterSyncErrorMetaKey).Scan(&charterSyncError)
		return nil
	}); err != nil {
		return nil, err
	}
	if err := readTx(func(r *store.Reader) error {
		resolved, err := runtimeconfig.ResolveCapsFromReader(r, CapBaselines(policy))
		if err != nil {
			return storelog.ReadFailure(err)
		}
		backendCaps, seatCaps = resolved.EnforcedBackendSeatCaps()
		workCaps = resolved.EnforcedWorkCaps()
		if tick.BackendCaps != nil {
			backendCaps = tick.BackendCaps
		}
		if tick.SeatCaps != nil {
			seatCaps = tick.SeatCaps
		}
		if tick.WorkCaps != nil {
			workCaps = tick.WorkCaps
		}
		if tick.ItemWorktrees && !tick.ExpressLimitSet && tick.ExpressLimit == 0 {
			if ov, found, ovErr := runtimeconfig.ReadExpressOverrideFromReader(r); ovErr != nil {
				return storelog.ReadFailure(ovErr)
			} else if found {
				ordCount := 0
				if tick.AvailableLanes != nil {
					ordCount = ordinaryLaneCount(*tick.AvailableLanes)
				}
				tick.ExpressLimit, tick.ExpressLimitSet = runtimeconfig.ResolveExpressLimit(ordCount, 0, ov, true)
			}
		}
		initialOcc, err = CollectOccupancySnapshot(r, at, works, designHistory, ExpressByIDFromRows(items), tick.ItemWorktrees, tick.ExtraActiveRuns, tick.LiveRunIDs)
		if err != nil {
			return err
		}
		initialActiveOrdinary = initialOcc.Ordinary
		initialActiveJudge = make(map[string]string)
		for runID, active := range initialOcc.Runs {
			if active.Judge {
				initialActiveJudge[runID] = active.LaneID
			}
		}
		initialActiveMechanic = initialOcc.Mechanic
		if tick.ItemWorktrees && tick.ExpressBounded() {
			initialActiveExpress = initialOcc.Express
		}
		initialActiveExcl, initialExclBusy, err = CollectExclusiveState(r, at, works, designHistory, exclByID, tick)
		if err != nil {
			return storelog.ReadFailure(err)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if details != nil {
		details.Faults = faults
		details.ObstacleHolds = obstacleHolds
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
		maskedWorkers = details.MaskedWorkers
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
	var dispatchScopeSet map[string]bool
	var dispatchUnpausedSet map[string]bool
	if dispatchScopeActive && pilot == nil {
		dispatchScopeSet = make(map[string]bool, len(dispatchSources))
		for _, src := range dispatchSources {
			dispatchScopeSet[src] = true
		}
		if len(dispatchUnpaused) > 0 {
			dispatchUnpausedSet = make(map[string]bool, len(dispatchUnpaused))
			for _, id := range dispatchUnpaused {
				dispatchUnpausedSet[id] = true
			}
		}
		admittedByDispatchScope = computeDispatchScopeAdmitted(def, items, states, dispatchScopeActive, dispatchScopeSet, ExpandDispatchRoadmapSet(dispatchRoadmaps, dispatchRoadmapLinks), dispatchUnpausedSet, dispatchRules, edges, splitParts, followups)
	}
	if tick.ObserveDispatchScope != nil {
		tick.ObserveDispatchScope(admittedByDispatchScope)
	}
	var conditionConfigs map[string]settings.Condition
	if len(conditionWaits) > 0 && root != "" {
		if cfg, cfgErr := settings.Read(root); cfgErr == nil {
			conditionConfigs = cfg.Conditions
		}
	}
	known, err := boundary.DeliveryCatalog(root)
	if err != nil {
		return nil, err
	}
	iceboxDocs, err := docintake.ReadIceboxDesignDocs(root, tick.SyncRoadmaps)
	if err != nil {
		return nil, err
	}
	var diagBaseTip string
	if tick.StartRefs != nil {
		diagBaseTip = tick.StartRefs.Tip
	} else if root != "" {
		if sha, ok := boundary.RevParseLooseFast(root, trunkBranchFor(root)); ok {
			diagBaseTip = sha
		}
	}
	preloaded := passPreloaded{
		known:       known,
		iceboxDocs:  iceboxDocs,
		diagBaseTip: diagBaseTip,
	}
	type deferredWorkflow struct {
		id   string
		load func() (*flowgraph.Workflow, string, string, error)
	}
	var deferredWorkflows []deferredWorkflow
	if err := readTx(func(r *store.Reader) error {
		var err error
		preloaded.ownerPublicationHolds, err = ownerPublicationHolds(r)
		if err != nil {
			return storelog.ReadFailure(err)
		}
		if pilot == nil {
			preloaded.dispatchStop, err = unrelatedstop.Find(context.Background(), r)
			if err != nil {
				return storelog.ReadFailure(err)
			}
		} else {
			preloaded.pilotPressure, err = pilotfaults.ReadPilotPressure(r)
			if err != nil {
				return storelog.ReadFailure(err)
			}
			preloaded.pilotRungs = make(map[string]PilotRung)
			for _, row := range items {
				if !admittedByDispatchScope[row.ItemID] {
					continue
				}
				rung, err := ReadPilotRung(r, row)
				if err != nil {
					return storelog.ReadFailure(err)
				}
				if rung.EpisodeID != "" {
					preloaded.pilotRungs[row.ItemID] = rung
				}
			}
		}
		if len(iceboxDocs) > 0 {
			preloaded.iceboxSchema, err = docintake.ReadVersionSchema(r)
			if err != nil {
				return storelog.ReadFailure(err)
			}
			if docintake.HoldEnabled(def, docintake.ReasonIcebox) && len(readyRows) > 0 {
				preloaded.iceboxHolds = make(map[string]string, len(readyRows))
				for _, row := range readyRows {
					lc := lifecycleFor(def, row.Kind)
					reason, iErr := docintake.CheckIceboxHold(r, row.ItemID, row.State, row.DesignDoc, root, lc.Ready, true, iceboxDocs, preloaded.iceboxSchema)
					if iErr != nil {
						return storelog.ReadFailure(iErr)
					}
					if reason != "" {
						preloaded.iceboxHolds[row.ItemID] = reason
					}
				}
			}
		}
		preloaded.diagState, err = diagnosis.Load(r, tick.SessionID)
		if err != nil {
			return storelog.ReadFailure(err)
		}
		if len(openRunIDs) > 0 {
			activeDecisionRunIDs, err := filterActiveRunIDs(r, openRunIDs)
			if err != nil {
				return err
			}
			if err := readInputDecisionsForRuns(r, activeDecisionRunIDs, inputDecisions, inputDecisionsLoaded); err != nil {
				return err
			}
		}
		if def.Completes == "landing" && len(openItemIDs) > 0 {
			preloaded.seatExplicit, preloaded.filedBy, err = readRequestMetaForItems(r, openItemIDs)
			if err != nil {
				return storelog.ReadFailure(err)
			}
		}
		if hasNodes && commandNodeHoldFn != nil && len(openItemIDs) > 0 {
			candidates, cErr := readCommandNodeHoldCandidates(r, openItemIDs)
			if cErr != nil {
				return cErr
			}
			if len(candidates) > 0 {
				preloaded.commandNodeHolds = make(map[string]CommandNodeHold, len(candidates))
				for _, id := range candidates {
					hold, hErr := commandNodeHoldFn(r, id)
					if hErr != nil {
						return storelog.ReadFailure(hErr)
					}
					if hold.Reason != "" {
						preloaded.commandNodeHolds[id] = hold
					}
				}
			}
		}
		if selectWorkflowDeferredFn != nil {
			for _, row := range items {
				lc := lifecycleFor(def, row.Kind)
				if lc.IsFinished(row.State) || !tick.PlansItem(row.ItemID, works[row.ItemID]) {
					continue
				}
				if _, waiting := waits[row.ItemID]; waiting {
					continue
				}
				_, hasSplit := splitCalls[row.ItemID]
				_, hasRewrite := rewriteCalls[row.ItemID]
				if (hasSplit || hasRewrite) && def.Completes == "landing" && row.State == lc.Ready {
					continue
				}
				deferredWorkflows = append(deferredWorkflows, deferredWorkflow{id: row.ItemID, load: selectWorkflowDeferredFn(r, root, row, tick.WorkflowDefaults, policy)})
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	// Workflow files are loaded after the read transaction so the read fence is not held
	// across one file parse per item; only the stored selection lookup needs the reader.
	if len(deferredWorkflows) > 0 {
		preloaded.workflows = make(map[string]preloadedWorkflow, len(deferredWorkflows))
		for _, d := range deferredWorkflows {
			w, sel, src, lErr := d.load()
			preloaded.workflows[d.id] = preloadedWorkflow{w: w, selected: sel, source: src, err: lErr}
		}
	}
	cycleBreaks := 0
	verdicts := map[string]string{}
	for {
		clear(maskedWorkers)
		owners := make(map[string]string, len(deskOwners))
		for lane, owner := range deskOwners {
			owners[lane] = owner
		}
		p := &planner{
			Definition:              &def,
			charterSyncError:        charterSyncError,
			commentHolds:            commentHolds,
			needsHelpReady:          needsHelpReady,
			DocumentRoot:            root,
			Conflicts:               conflicts,
			rebaseConflictObjectors: rebaseConflictObjectors,
			splitCalls:              splitCalls,
			NoSplitCalls:            noSplitCalls,
			amendedSplitCalls:       amendedSplitCalls,
			rewriteCalls:            rewriteCalls,
			answeredRewriteRuns:     answeredRewriteRuns,
			FilingReads:             filingReads,
			FiledRequests:           filedRequests,
			FiledRequestWords:       filedRequestWords,
			WorkflowHasPlan:         map[string]bool{},
			pendingLeftUndone:       pendingLeftUndone,
			repeatedUnfixed:         repeatedUnfixed,
			circuitBreakers:         circuitBreakers,
			breakerTriages:          breakerTriages,
			breakerInvalid:          breakerInvalid,
			auxiliaryAttempts:       auxiliaryAttempts,
			splitStatements:         splits,
			SplitParts:              splitParts,
			Shut:                    shut,
			quotaShut:               quotaShut,
			reopenSlots:             maps.Clone(tick.ReopenGate),
			forks:                   append([]plannedFork(nil), forks...),
			Tick:                    tick, Policy: policy, Held: lanes, unlaunchedLanes: unlaunchedLanes, deskOwners: owners, ItemStates: states, itemFindings: itemFindings, History: history,
			Priors: attemptPriors, Retries: retries, RetryFromNodes: retryFromNodes, recoveryGrants: recoveryGrants, Classes: classes, Latest: latest, LatestFinished: latestFinished,
			ObstacleHolds: obstacleHolds, releasedObstacles: releasedObstacles, Questions: questions, conditionWaits: conditionWaits, conditionMeta: conditionMeta, conditionConfigs: conditionConfigs,
			waits: waits, MaskedWorkers: maskedWorkers,
			At: at, Assigned: map[string]bool{}, RunningAgentLimit: runningAgentLimit, ActiveOrdinaryAgents: maps.Clone(initialActiveOrdinary), ActiveExpressAgents: maps.Clone(initialActiveExpress), activeJudgeAgents: maps.Clone(initialActiveJudge),
			mechanicMaxConcurrent: mechanicMaxConcurrent, activeMechanicAgents: maps.Clone(initialActiveMechanic),
			backendCaps: maps.Clone(backendCaps), seatCaps: maps.Clone(seatCaps), workCaps: maps.Clone(workCaps),
			activeByBackend: maps.Clone(initialOcc.ByBackend), activeBySeat: maps.Clone(initialOcc.BySeat), activeRuns: maps.Clone(initialOcc.Runs),
			exclusiveByID: exclByID, activeExclusiveList: slices.Clone(initialActiveExcl), exclusiveBusyList: slices.Clone(initialExclBusy),
			unproved:                unproved,
			liveFailed:              liveFailed,
			milestoneCutoff:         cutoffState.Cutoff,
			milestoneCutoffAdmitted: cutoffAdmitted,
			dispatchScopeActive:     dispatchScopeActive,
			dispatchIntakeSources:   dispatchScopeSet,
			admittedByDispatchScope: admittedByDispatchScope,
			dispatchPilot:           pilot != nil,
			DesignHistory:           designHistory, inputs: inputs, InputDecisions: inputDecisions, InputDecisionsLoaded: inputDecisionsLoaded, InputDecisionReader: singleReader, readTx: readTx, Works: works, Attempts: attempts, LandedAttempts: landedAttempts, SplitCallAttempts: splitCallAttempts, nodeCounts: nodeCounts, requests: requests,
			ignoredCycleHolders: ignoredCycleHolders, cycleWinnerReason: cycleWinnerReason,
			depgraphEvalCache: map[string]depgraph.Result{},
			backendHoldCache:  map[string]cachedBackendHold{},
		}
		if details != nil {
			p.RetryLaneWait = make(map[string]bool)
		}
		// Release lanes held only by candidate-less pending work that is superseded by an
		// active drain.retry authorization, so the retry can re-claim them.
		supersededWork := map[string]bool{}
		for _, it := range items {
			work := works[it.ItemID]
			if work == nil || work.Done {
				continue
			}
			_, _, _, workSuperseded, stepErr := p.evalItemFaultAndWorkSuperseded(it, faults, work, def)
			if stepErr != nil {
				return nil, stepErr
			}
			if workSuperseded {
				supersededWork[it.ItemID] = true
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
					delete(p.Held, lane)
					delete(p.deskOwners, lane)
				}
			}
		}
		p.reserveWorkerLanes(items, released)
		if _, err := p.reserveDrainingWork(items, edges); err != nil {
			return nil, storelog.ReadFailure(err)
		}
		// Live comment desks borrow idle express capacity after the real express
		// agents (collectActiveExpressAgents) are counted, so express work keeps its slots.
		// An idle desk still owns its lane lease, but no longer spends pool capacity.
		for _, lane := range slices.Sorted(maps.Keys(p.documentDeskLanes())) {
			if desk.ItemIsComment(p.deskOwners[lane]) {
				p.borrowExpressSlot(lane)
			}
		}
		decisions, claimed, err := p.planItems(ctx, items, edges, faults, works, inputs, retries, rewriteOwnerHolds, rewriteHolds, unshared, hasNodes, buildHash, policy, shut, tick, root, def, at, &preloaded)
		if err != nil {
			return nil, err
		}
		recordPlanRevisions(ctx, verdicts, decisions)
		unused := false
		for lane, owner := range p.WorkerLanes {
			if claimed[lane] != owner {
				released[lane] = true
				unused = true
			}
		}
		if unused && p.LaneShort {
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
		if singleReader != nil {
			if err := applyNodeSessionBindings(singleReader, p.DocumentRoot, decisions); err != nil {
				return nil, storelog.ReadFailure(err)
			}
		} else {
			if err := readTx(func(reader *store.Reader) error { return applyNodeSessionBindings(reader, p.DocumentRoot, decisions) }); err != nil {
				return nil, storelog.ReadFailure(err)
			}
		}
		if tick.CheckQueuedPlan != nil {
			var queued []string
			// Use the final pass's remaining lane availability, not the lanes it
			// started with: earlier decisions may have legitimately spent them.
			for _, row := range p.Items {
				lc := lifecycleFor(def, row.Kind)
				if row.State != lc.Ready || lc.IsFinished(row.State) || !tick.PlansItem(row.ItemID, works[row.ItemID]) {
					continue
				}
				if _, free := p.freeLaneForItem(row.ItemID, row.Express); free {
					queued = append(queued, row.ItemID)
				}
			}
			if err := tick.CheckQueuedPlan(queued, decisions); err != nil {
				return nil, err
			}
		}
		tick.Profile.setCounts(-1, -1, len(decisions))
		if details != nil {
			details.RetryLaneWait = p.RetryLaneWait
			details.WorkerLanes = p.WorkerLanes
			details.IceboxDocs = p.IceboxDocs
			details.DesignDocHolds = p.designDocumentHolds(items, root, def)
		}
		tlog.Event(ctx, tlog.DrainPlan, tlog.Debug, "plan.ledger", tlog.Int("items", len(items)), tlog.Int("decisions", len(decisions)), tlog.Int("cycle_breaks", cycleBreaks))
		return decisions, nil
	}
}

func (p *planner) reserveWorkerLanes(items []ItemRow, released map[string]bool) {
	p.WorkerLanes = map[string]string{}
	for _, row := range items {
		if row.State != lifecycleFor(p.rules(), row.Kind).Ready {
			continue
		}
		if c, ok := p.Conflicts[row.ItemID]; ok && c.Status != "answered" {
			continue
		}
		if _, ok := p.splitCalls[row.ItemID]; ok {
			continue
		}
		if _, ok := p.rewriteCalls[row.ItemID]; ok {
			continue
		}
		if lane := p.returnedJudgeLane(row.ItemID, p.returnedEnding(row.ItemID)); lane != "" && !released[lane] && (row.Express || !drainmodel.IsExpressLane(lane)) {
			p.WorkerLanes[lane] = row.ItemID
			continue
		}
		if e := p.returnedEnding(row.ItemID); e != nil && e.WorkerSession != nil && !drainmodel.IsExpressLane(e.WorkerSession.LaneID) && (!p.Tick.ItemWorktrees || e.WorkerSession.LaneID == row.ItemID) && !released[e.WorkerSession.LaneID] && p.retainedLaneFree(e.WorkerSession.LaneID) {
			// Several reverted landings can name the same recycled lane. Only
			// the item whose handle remains there can reserve that checkout.
			id, err := drainmodel.ReadSessionID(e.WorkerSession.LaneDir)
			if err == nil && id != "" && id == e.WorkerSession.SessionID {
				p.WorkerLanes[e.WorkerSession.LaneID] = row.ItemID
			} else if (verifyBuildReturn(e) || pieceScopeReturn(e) || readOnlyBoundaryReturn(e)) && e.WorkerSession.SessionID == "" {
				// A build stage with no session of its own still holds the candidate.
				p.WorkerLanes[e.WorkerSession.LaneID] = row.ItemID
			}
		}
	}
	for _, row := range items {
		if row.State != lifecycleFor(p.rules(), row.Kind).Blocked || p.waits[row.ItemID].Waiter != "" {
			continue
		}
		c := p.Conflicts[row.ItemID]
		if origin := designContinuationWork(c, p.DesignHistory[c.DesignRunID]); origin != nil && !drainmodel.IsExpressLane(origin.Decision.LaneID) && (!p.Tick.ItemWorktrees || origin.Decision.LaneID == row.ItemID) && !released[origin.Decision.LaneID] {
			p.WorkerLanes[origin.Decision.LaneID] = row.ItemID
		}
	}
}

// DesignContinuationReservationCandidates narrows the live claim recheck to
// blocked items other than the item being claimed.
func DesignContinuationReservationCandidates(items []ItemRow, claimingID string) []string {
	var ids []string
	for _, row := range items {
		if row.ItemID != claimingID && row.State == drainmodel.StateBlocked {
			ids = append(ids, row.ItemID)
		}
	}
	return ids
}

// ReservesDesignContinuationLane checks the retained lane before the caller
// reads the live wait to confirm that the reservation still applies.
func ReservesDesignContinuationLane(c item.Conflict, work *PendingWork, laneID string) bool {
	origin := designContinuationWork(c, work)
	return origin != nil && !drainmodel.IsExpressLane(laneID) && origin.Decision.LaneID == laneID
}

func (p *planner) reserveDrainingWork(items []ItemRow, edges map[string][]itemEdge) ([]bool, error) {
	p.pausedBlocked = map[string]bool{}
	p.pausedReserved = map[string]string{}
	if p.Tick.AvailableLanes == nil || p.Tick.ExamineItem != "" {
		return nil, nil
	}
	pausedByItem := map[string]bool{}
	var pausedOfferedLanes []string
	if err := p.withReader(func(r *store.Reader) error {
		for _, row := range items {
			work := p.Works[row.ItemID]
			if work == nil || work.Done || work.LaneReleased {
				continue
			}
			var paused bool
			if pausedPendingWorkFn != nil {
				var err error
				paused, err = pausedPendingWorkFn(r, work)
				if err != nil {
					return err
				}
			}
			var ownLeases []LaneLease
			if paused {
				var err error
				ownLeases, err = activeLeases(r, p.At, []string{work.Decision.LaneID})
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
					p.LaneShort = true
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
	capacityUsed := maps.Clone(p.Assigned)
	if capacityUsed == nil {
		capacityUsed = map[string]bool{}
	}
	claimCapacity := func(express bool) (string, bool) {
		if express {
			for _, lane := range *p.Tick.AvailableLanes {
				if drainmodel.IsExpressLane(lane) && !capacityUsed[lane] && !p.Held[lane] {
					capacityUsed[lane] = true
					return lane, true
				}
			}
		}
		for _, lane := range *p.Tick.AvailableLanes {
			if !strings.HasPrefix(lane, "desk-") && !drainmodel.IsExpressLane(lane) && !capacityUsed[lane] && !p.Held[lane] {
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
	checkLiveDraining := func(itemID string, express bool, work *PendingWork) error {
		if work == nil || work.Done || work.LaneReleased || seenWork[itemID] {
			return nil
		}
		seenWork[itemID] = true
		lane := work.Decision.LaneID
		if lane == "" || p.offersLane(lane) || desk.DocumentDesk(lane) || p.Tick.OutLanes[lane] {
			return nil
		}
		var live bool
		if err := p.withReader(func(r *store.Reader) error {
			var err error
			live, err = liveDrainingWorker(r, work, p.At)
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
		if err := checkLiveDraining(row.ItemID, row.Express, p.Works[row.ItemID]); err != nil {
			return nil, err
		}
	}
	for itemID, work := range p.Works {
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
		work := p.Works[row.ItemID]
		lane := work.Decision.LaneID
		if lane == "" || desk.DocumentDesk(lane) {
			continue
		}
		if p.Tick.OutLanes[lane] {
			p.pausedBlocked[row.ItemID] = true
			continue
		}
		_, waiting := p.waits[row.ItemID]
		pausedWork := *work
		pausedWork.CutoffHold = p.pendingCutoffHold(row)
		var d Decision
		if err := p.withReader(func(r *store.Reader) error {
			var err error
			d, err = pendingDecisionExcept(r, &pausedWork, p.At, p.inputs[row.ItemID], p.Tick.BriefTemplate, p.Policy, p.Shut, p.Tick.GatesInFlight, p.Tick.OwnExaminationLane, p.Tick.OwnExaminationRunID, waiting)
			return err
		}); err != nil {
			return nil, err
		}
		if (d.Action != runhistory.ActionSettle && d.Action != runhistory.ActionJudge) || d.WorkflowRelease {
			continue
		}
		if row.State == lifecycleFor(p.rules(), row.Kind).Ready && p.dependencyBlocked(edges[row.ItemID]) && d.Action == runhistory.ActionJudge {
			continue
		}
		if p.Tick.ItemWorktrees && lane == row.ItemID {
			limit := p.RunningAgentLimit
			if limit == 0 && p.Tick.AvailableLanes != nil {
				limit = ordinaryLaneCount(*p.Tick.AvailableLanes)
			}
			reserved := p.ordinaryAgentSlotReservedForLane(lane)
			if row.Express || reserved || len(p.ActiveOrdinaryAgents) < limit {
				if p.captureStart == nil {
					p.pausedReserved[row.ItemID] = lane
					if !row.Express && !reserved {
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
				p.Assigned[slot] = true
				p.pausedReserved[row.ItemID] = slot
				if !row.Express {
					p.claimOrdinaryAgentSlot(false, false, slot, "paused:"+row.ItemID)
				}
			}
			reservedSlots = append(reservedSlots, row.Express)
		} else {
			p.pausedBlocked[row.ItemID] = true
			if p.captureStart == nil {
				p.LaneShort = true
			}
			if !drainingCommitted {
				drainingCommitted = true
				for _, ds := range drainingUsed {
					if p.captureStart == nil {
						p.Assigned[ds.lane] = true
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
func (p *planner) evalItemFaultAndWorkSuperseded(it ItemRow, faults map[string]runhistory.ItemFault, work *PendingWork, def definition.Definition) (fault runhistory.ItemFault, faultSuperseded, faultHeld, workSuperseded bool, err error) {
	fault, faulted := faults[it.ItemID]
	var faultRetry *retry
	if faulted && !p.finished(it.State) && (isTransientRetryFault(fault.Reason) || supersededByRetry[fault.Reason]) {
		faultRetry = p.retryFor(it.ItemID)
	}
	var planEval holdlifecycle.EvaluatePlanOutput
	if faulted && !p.finished(it.State) {
		in := holdlifecycle.EvaluatePlanInput{
			ItemID:      it.ItemID,
			Finished:    false,
			FaultReason: fault.Reason,
			FaultRunID:  fault.RunID,
			HoldEnabled: docintake.HoldEnabled(def, fault.Reason),
		}
		if faultRetry != nil {
			in.HasRetry = true
			in.RetryID = faultRetry.retryID
			in.SupersedesRunID = faultRetry.SupersedesRunID
			in.RetryRefusal = faultRetry.Refusal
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
		state := holdlifecycle.ClassifyFaultState(fault.Reason)
		var res holdlifecycle.TransitionResult
		var stepErr error
		switch state {
		case holdlifecycle.StateTransientFaultHeld:
			res, stepErr = holdlifecycle.Step(context.Background(), holdlifecycle.StateTransientFaultHeld, holdlifecycle.EventEvaluatePlan, in, holdlifecycle.DefaultHandlers{})
		case holdlifecycle.StateCandidateFaultHeld:
			res, stepErr = holdlifecycle.Step(context.Background(), holdlifecycle.StateCandidateFaultHeld, holdlifecycle.EventEvaluatePlan, in, holdlifecycle.DefaultHandlers{})
		default:
			res, stepErr = holdlifecycle.Step(context.Background(), state, holdlifecycle.EventEvaluatePlan, in, holdlifecycle.DefaultHandlers{})
		}
		if stepErr != nil {
			return fault, false, false, false, fmt.Errorf("planning %s: evaluating fault lifecycle: %w", it.ItemID, stepErr)
		}
		out, ok := res.Output.(holdlifecycle.EvaluatePlanOutput)
		if !ok {
			return fault, false, false, false, fmt.Errorf("planning %s: evaluating fault lifecycle returned output type %T", it.ItemID, res.Output)
		}
		planEval = out
	}
	faultSuperseded = faulted && planEval.FaultSuperseded
	faultHeld = faulted && !faultSuperseded && !p.finished(it.State) && docintake.HoldEnabled(def, fault.Reason)
	if faultHeld {
		switch runrecovery.InvestigationFault(fault.Reason) {
		case runrecovery.StateRunLinkMissingHeld, runrecovery.StateRunUnjudgedHeld, runrecovery.StateRepeatingCallHeld:
			if r := p.retryFor(it.ItemID); r != nil && r.Refusal == "" && (fault.RunID == "" || fault.RunID == r.SupersedesRunID) {
				faultSuperseded = true
				faultHeld = false
			}
		}
	}
	workSuperseded = faultSuperseded && planEval.WorkSuperseded
	if !workSuperseded && !faultHeld && work != nil && !work.Done && work.Ready && work.Candidate == nil && !p.finished(it.State) {
		if retry := p.retryFor(it.ItemID); retry != nil && retry.Refusal == "" {
			workSuperseded = true
		}
	}
	return fault, faultSuperseded, faultHeld, workSuperseded, nil
}

func (p *planner) planItems(ctx context.Context, items []ItemRow, edges map[string][]itemEdge, faults map[string]runhistory.ItemFault, works map[string]*PendingWork, inputs map[string]*runhistory.RunInputs, retries map[string]runhistory.RetryRow, rewriteOwnerHolds, rewriteHolds map[string]string, unshared map[string]bool, hasNodes bool, buildHash string, policy *policyPkg.Policy, shut map[string]bool, tick Pass, root string, def definition.Definition, at time.Time, pre *passPreloaded) ([]record.Envelope, map[string]string, error) {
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
			if ret := p.returnedEnding(it.ItemID); ret != nil && ret.Cause == runhistory.RefusalConflict {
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
				if retry := p.retryFor(row.ItemID); retry != nil && retry.Refusal == "" {
					// A superseding drain retry withdraws the fault's own clearing edge only; other blockers stay.
					if f, ok := faults[row.ItemID]; ok && f.ClearKind == "item" {
						waits[row.ItemID] = slices.DeleteFunc(waits[row.ItemID], func(t string) bool { return t == f.ClearItem })
					}
				}
			}
			res := dispatchorder.Promote(in, waits)
			byID := make(map[string]ItemRow, len(items))
			for _, row := range items {
				byID[row.ItemID] = row
			}
			reordered := make([]ItemRow, 0, len(items))
			for _, id := range res.Order {
				row := byID[id]
				row.Express = res.Express[id]
				reordered = append(reordered, row)
			}
			items = reordered
		}
	}
	p.Items = items
	var err error
	p.dispatchStop = pre.dispatchStop
	p.seedLivePaths(items, works, faults, root)
	p.seedActiveFixers(items, works, faults)
	known := pre.known
	iceboxDocs := pre.iceboxDocs
	p.IceboxDocs = iceboxDocs
	p.iceboxSchema = pre.iceboxSchema
	// Ticket-referenced admission (D-FD1, D-FD2): an item whose last run failed, and any
	// lane under a T3-suspended inputs_hash, is held by its fingerprint's ticket.
	diagState := pre.diagState
	diagBaseTip := pre.diagBaseTip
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
	decided := make([]int, 0, len(items))
	var itemOrder map[string]int
	disjoint := p.newSoftDisjoint(items, edges, faults, works, pre)
	for idx, item := range disjoint.order() {
		work := works[item.ItemID]
		if !tick.PlansItem(item.ItemID, work) {
			continue
		}
		var decision Decision
		ownerOwed := item.State == drainmodel.StateInQueue && item.OwnerOwed != nil
		wait, waiting := p.waits[item.ItemID]
		fault, faultSuperseded, faultHeld, workSuperseded, stepErr := p.evalItemFaultAndWorkSuperseded(item, faults, work, def)
		if stepErr != nil {
			return nil, nil, stepErr
		}
		if faultSuperseded && fault.ClearKind == "item" && fault.ClearItem != "" {
			// A superseding retry withdraws only the fault's own clearing edge; other blockers stay.
			edges[item.ItemID] = slices.DeleteFunc(slices.Clone(edges[item.ItemID]), func(e itemEdge) bool {
				return e.Target == fault.ClearItem && (e.Kind == "" || e.Kind == "blocked_by")
			})
		}
		obsHold, held := p.ObstacleHolds[item.ItemID]
		if held && item.State == lifecycleFor(def, item.Kind).Ready {
			// A retry names the held run, not the position of its settlement in the
			// event log. Attempt history may have been reset while that run settled.
			retry := p.retryFor(item.ItemID)
			held = retry == nil || retry.SupersedesRunID != obsHold.RunID
		}
		faultDecision := func() Decision {
			d := Decision{ItemID: item.ItemID, Action: drainmodel.ActionHold, Reason: fault.Reason, LaneID: fault.LaneID, From: "held", SupersedesRunID: fault.RunID}
			breakerFault := fault.Reason == drainmodel.ReasonRetryCircuitBreaker
			if breakerFault && fault.Detail != "" {
				d.Reason = fault.Detail
			}
			if conflict, ok := p.Conflicts[item.ItemID]; ok && (conflict.DesignRunID == fault.RunID || (breakerFault && conflict.RunID == fault.RunID)) {
				d.ConflictID, d.BlockConflict = conflict.ConflictID, &conflict
			}
			identifyDecision(&d)
			return d
		}
		pilotDeferredBy := ""
		if len(pre.pilotPressure.Cords) > 0 && (work == nil || work.Done) && !lifecycleFor(def, item.Kind).IsFinished(item.State) && p.admittedByDispatchScope[item.ItemID] {
			if err := p.withReader(func(r *store.Reader) error {
				blocking, err := PilotCordBlocks(r, pre.pilotPressure, item)
				if len(blocking) > 0 {
					pilotDeferredBy = blocking[0].Affected[0]
				}
				return err
			}); err != nil {
				return nil, nil, err
			}
		}

		if faultHeld && fault.ClearKind == "item" && fault.ClearItem != "" {
			// An admitted fault holds the item under its own reason, ahead of the blocked_by edge to
			// its investigation; the fault reason is never replaced by a generic blocked (statemap-liveness section 8.6).
			decision = faultDecision()
		} else if pre.ownerPublicationHolds[item.ItemID] && (work == nil || work.Done || workSuperseded) {
			decision = Decision{ItemID: item.ItemID, Action: drainmodel.ActionHold, Reason: runhistory.ReasonSettleFailed, From: "held"}
			identifyDecision(&decision)
		} else if waiting && (work == nil || work.Done || workSuperseded || faultHeld || (work.Candidate != nil && candidateHeldWait(wait))) {
			decision = p.namedWaitDecision(item.ItemID, wait)
		} else if faultHeld {
			decision = faultDecision()
		} else if reason := tick.LoopHolds[item.ItemID]; reason != "" && (works[item.ItemID] == nil || works[item.ItemID].Done || workSuperseded) && docintake.HoldEnabled(def, reason) {
			// The loop will not stage this item (Loop.heldFor), so it is held before any
			// lane is offered: a lane given to it would sit unused for the pass while the
			// next item in order is held as no-lane.
			decision = Decision{ItemID: item.ItemID, Action: drainmodel.ActionHold, Reason: reason, From: "held", Attempt: p.nextAttempt(item.ItemID)}
			identifyDecision(&decision)
		} else if diagDec, heldByDiag := p.diagnosisPreAdmitDecision(diagState, probeCache, item, inputs[item.ItemID], policy, diagBaseTip, buildHash, at, liveHolders, def, work, workSuperseded); heldByDiag {
			decision = diagDec
		} else if work != nil && !work.Done && !workSuperseded {
			// An operator retry targeting this pending candidate's run withdraws it before
			// settlement or gating can proceed.
			if p.lands() && work.Candidate != nil && work.Decision.RunRequest != nil && !work.BoundaryFailed && (!faultHeld || supersededByRetry[fault.Reason]) {
				if retry := p.retryFor(item.ItemID); retry != nil && retry.Refusal == "" && retry.SupersedesRunID == work.Decision.RunRequest.RunID {
					decision = Decision{ItemID: item.ItemID, Action: drainmodel.ActionHold, Reason: drainmodel.ReasonRetry, LaneID: work.Decision.LaneID, RunRequest: work.Decision.RunRequest, From: "held"}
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
					decision, settled, err = terminalSettlementExcept(r, work, at, tick.OwnExaminationLane, tick.OwnExaminationRunID)
					return err
				}); err != nil {
					return nil, nil, storelog.ReadFailure(err)
				}
				terminalSettled = settled
			}
			if !settled && !work.BoundaryFailed {
				endLive := docintake.ClosedState(def, item.State)
				if !endLive && item.State == drainmodel.StateLanded {
					if err := p.withReader(func(r *store.Reader) error {
						var err error
						endLive, err = operatorFinishedLanding(r, item.ItemID)
						return err
					}); err != nil {
						return nil, nil, storelog.ReadFailure(err)
					}
				}
				if endLive {
					// Do not resume a worker or offer another node while the drain
					// is ending the superseded run.
					decision = work.Decision
					decision.Action, decision.Reason, decision.From, decision.To = drainmodel.ActionHold, ReasonItemAlreadyTerminal, "held", ""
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
				if len(tick.RunFaces) != 0 && (waiting || evaluatorNode(work.Decision)) {
					if err := p.withReader(func(r *store.Reader) error {
						var err error
						liveFirstSegment, err = liveFirstSegmentWorker(r, work, at, tick.RunFaces)
						return err
					}); err != nil {
						return nil, nil, storelog.ReadFailure(err)
					}
				}
				if liveFirstSegment {
					decision = work.Decision
					decision.From, decision.To, decision.Action, decision.Reason = "running", "", drainmodel.ActionHold, drainmodel.ReasonRunLive
					identifyDecision(&decision)
				} else {
					if err := p.withReader(func(r *store.Reader) error {
						var err error
						pendingDef := definitionWork(def, work)
						pendingDef.CutoffHold = p.pendingCutoffHold(item)
						decision, err = pendingDecisionExcept(r, pendingDef, at, inputs[item.ItemID], tick.BriefTemplate, policy, shut, tick.GatesInFlight, tick.OwnExaminationLane, tick.OwnExaminationRunID, waiting)
						return err
					}); err != nil {
						return nil, nil, storelog.ReadFailure(err)
					}
					// A conflict owns its wait, so waiting alone misses an escalation block.
					// Neither review answers it. Let the workflow settle or release below.
					conflictWait := p.Conflicts[item.ItemID].WaitingOn
					escalationBlocked := item.State == lifecycleFor(def, item.Kind).Blocked && (conflictWait == "owner" || conflictWait == "whale")
					canReview := !waiting && !escalationBlocked && p.lands() && p.heldByDispatchScope(item) == ""
					if rc, ok := p.rewriteCalls[item.ItemID]; ok && canReview && work.Ready {
						decision = p.rewriteCallDecision(item, rc, work)
						if policyPkg.IsDispatchAction(decision.Action) {
							if blockedBackend, held := p.reopenGateHoldForDecision(decision); held {
								decision.Action, decision.Reason, decision.To = drainmodel.ActionHold, drainmodel.ReasonAgentLimit, ""
								decision.DeferredBy = "reopen-probe:" + blockedBackend
								decision.RunRequest = nil
								decision.Parallel = nil
								identifyDecision(&decision)
							} else {
								p.claimReopenProbesForDecision(decision)
							}
						}
						goto decisionReady
					}
					entries := p.pendingLeftUndone[item.ItemID]
					// Without a workflow there is nothing to release below. Keep the
					// candidate for design review rather than judging it before the owner answers.
					if escalationBlocked && len(entries) > 0 && decision.Action == runhistory.ActionJudge && work.Decision.Workflow == nil {
						decision.To, decision.Action, decision.Reason = "", drainmodel.ActionHold, runhistory.ReasonSettleFailed
						identifyDecision(&decision)
					}
					if len(entries) > 0 && canReview && (decision.Action == runhistory.ActionJudge || (policyPkg.IsDispatchAction((decision).Action) && (evaluatorNode(decision) || judgeStageNext(decision)))) {
						decision = p.leftUndoneDecision(item, work, entries)
						if policyPkg.IsDispatchAction(decision.Action) {
							if blockedBackend, held := p.reopenGateHoldForDecision(decision); held {
								decision.Action, decision.Reason, decision.To = drainmodel.ActionHold, drainmodel.ReasonAgentLimit, ""
								decision.DeferredBy = "reopen-probe:" + blockedBackend
								decision.RunRequest = nil
								decision.Parallel = nil
								identifyDecision(&decision)
							} else {
								p.claimReopenProbesForDecision(decision)
							}
						}
						goto decisionReady
					}
				}
			}
			ownerNextNode := ownerOwed && (work.Ready || decision.Action == drainmodel.ActionDispatch || decision.Action == drainmodel.ActionRetry)
			// A dependency added while a step is running blocks after that step:
			// the running or finished step still settles, and only a next dispatch
			// or candidate judgment waits on the dependency.
			lc := lifecycleFor(def, item.Kind)
			depBlocked := item.State == lc.Ready && p.dependencyBlocked(edges[item.ItemID])
			// An item whose live-run failed is repaired forward: a dependent with work in
			// flight keeps it and waits before landing, under its own reason.
			liveHold := item.State == lc.Ready && p.upstreamLiveFailed(edges[item.ItemID])
			depHold := depBlocked && (work.Ready || policyPkg.IsDispatchAction((decision).Action) || decision.Action == runhistory.ActionJudge)
			// Only work already in flight waits on the repair: a fresh dispatch is governed
			// by the unmet edge (queued) or by the owed proof (OQ-LP2).
			liveHold = liveHold && (work.Ready || decision.Action == runhistory.ActionJudge)
			depHold = depHold || liveHold
			// An unmapped item seat bars another launch, not settlement of work
			// already started under an earlier policy.
			if err == nil && !ownerNextNode && !depHold && policyPkg.IsDispatchAction((decision).Action) && (!unshared[item.ItemID] || desk.ItemIsComment(item.ItemID)) {
				if hold, ok := unmappedSeatHold(policy, item, decision.Attempt); ok {
					decision = hold
				}
			}
			// A node waiting to start whose decision lane has left the rotation (a refused
			// claim took it out) cannot be offered that lane again: it is planned onto a
			// free one, as a released lane is.
			laneOut := work.Ready && !work.Done && tick.OutLanes[work.Decision.LaneID]
			migratePoolLane := p.Tick.ItemWorktrees && work.Ready && !work.Done && !work.LaneReleased && drainmodel.IsPoolLaneName(work.Decision.LaneID) && !desk.DocumentDesk(work.Decision.LaneID)
			detachedNode := work.Ready && work.LaneReleased
			// A successor to classification (or a restarted node) may be ready to
			// run without owning its fork. Check before it can take a free lane,
			// just as for a fresh dispatch. Running work and settlement still proceed.
			var fork, forkHolder string
			if err == nil && !depHold && p.lands() && (policyPkg.IsDispatchAction((decision).Action) || decision.Action == runhistory.ActionJudge) {
				fork = item.Delivery.ActiveFork()
				allowSelf := work.Ready || decision.WorkflowRestart || decision.Action == runhistory.ActionJudge
				forkHolder, _ = p.forkHeldByItem(fork, item.ItemID, allowSelf)
			}
			if err == nil && !terminalSettled && work.Decision.Workflow != nil && !work.BoundaryFailed {
				// Settle a completed node before holding the next one: its result is
				// already work done, not a new dispatch. An unmet dependency holds the
				// next step below instead of discarding the settled workflow.
				// An answer-and-check workflow runs while its item is blocked on the conflict
				// it answers; that is not a reason to release it.
				conflictLive := work.Decision.BlockConflict != nil && item.State == lc.Blocked && p.Conflicts[item.ItemID].WaitingOn == "design"
				invalid := ownerNextNode || (item.State != lc.Ready && !conflictLive) || p.questionState(item).Reason != ""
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
							leases, leaseErr = activeLeasesExcept(r, at, []string{laneID}, tick.OwnExaminationLane, tick.OwnExaminationRunID)
							return leaseErr
						}); err != nil {
							return nil, nil, storelog.ReadFailure(err)
						}
					}
					if len(leases) == 0 {
						keepEnding := false
						if decision.Action == drainmodel.ActionHold && decision.Reason == ReasonItemAlreadyTerminal {
							if err := p.withReader(func(r *store.Reader) error {
								var unfinishedErr error
								keepEnding, unfinishedErr = workHasUnfinishedRun(r, work)
								return unfinishedErr
							}); err != nil {
								return nil, nil, storelog.ReadFailure(err)
							}
						}
						if !keepEnding {
							decision = work.Decision
							decision.From = "running"
							decision.Action, decision.Reason, decision.To = runhistory.ActionSettle, "workflow-invalidated", "held"
							decision.WorkflowRelease = true
							identifyDecision(&decision)
						}
					} else if ownerNextNode && (decision.Action == drainmodel.ActionDispatch || decision.Action == drainmodel.ActionRetry) {
						decision = work.Decision
						decision.From, decision.To = "running", ""
						decision.Action, decision.Reason = drainmodel.ActionHold, drainmodel.ReasonRunLive
						identifyDecision(&decision)
					}
				}
			}
			if err != nil {
				return nil, nil, storelog.ReadFailure(err)
			}
			if p.pausedBlocked[item.ItemID] && (decision.Action == runhistory.ActionSettle || decision.Action == runhistory.ActionJudge) && !decision.WorkflowRelease {
				from := "running"
				if decision.Action == runhistory.ActionJudge {
					from = "candidate"
				}
				decision.From, decision.To = from, ""
				decision.Action, decision.Reason = drainmodel.ActionHold, drainmodel.ReasonNoLane
				identifyDecision(&decision)
			}
			if policyPkg.IsDispatchAction(decision.Action) {
				if blockedBackend, held := p.reopenGateHoldForDecision(decision); held {
					decision.Action, decision.Reason, decision.To = drainmodel.ActionHold, drainmodel.ReasonAgentLimit, ""
					decision.DeferredBy = "reopen-probe:" + blockedBackend
					decision.RunRequest = nil
					decision.Parallel = nil
					identifyDecision(&decision)
				}
			}
			if decision.Action == runhistory.ActionJudge && work.Candidate != nil {
				if err := p.withReader(func(r *store.Reader) error {
					exhausted, err := gateNoVerdictExhausted(r, work.Candidate)
					if err != nil {
						return err
					}
					if exhausted {
						decision.Action, decision.Reason, decision.From, decision.To = drainmodel.ActionHold, gatespans.ReasonGateNoVerdict, "candidate", ""
						// The candidate is parked until an explicit re-gate or a changed
						// binding. Do not retain its former lane on the hold decision:
						// later passes would otherwise reclaim and release that lane.
						decision.LaneID = ""
						identifyDecision(&decision)
					}
					return nil
				}); err != nil {
					return nil, nil, storelog.ReadFailure(err)
				}
			}
			// Assign a replacement lane only after every hold check (including
			// candidatePathHolder and pausedBlocked) has settled: assigning first
			// would leave the lane marked p.assigned when a later hold converts
			// ActionJudge into ActionHold, starving later items of that free lane.
			if err == nil && (work.LaneReleased || laneOut || migratePoolLane) && !waiting && !ownerNextNode && !depHold && decision.Action != drainmodel.ActionHold && !decision.WorkflowRelease && forkHolder == "" {
				if detachedNode {
					// A released first node has no staged state to resume. Keep the
					// selected request, but stage it fresh on the newly assigned lane.
					decision.WorkflowRestart = false
				}
				isCommand := IsCommandDecision(decision) || (decision.Action == runhistory.ActionJudge && item.JudgeMode != "agent")
				runKey := ""
				if decision.RunRequest != nil {
					runKey = decision.RunRequest.RunID
				}
				exclReason, exclDeferred := "", ""
				if policyPkg.IsDispatchAction((decision).Action) || decision.Action == runhistory.ActionJudge {
					exclReason, exclDeferred = p.exclusiveStartHold(item.ItemID, item.Exclusive)
				}
				var lane string
				isMechanic := isMechanicDecision(decision, item)
				decBackend, decSeat := decisionBackendAndSeat(decision, item.Seat)
				isJudge := decision.Action == runhistory.ActionJudge && item.JudgeMode == "agent"
				if isJudge && runKey == "" {
					runKey = "judge:" + item.ItemID
				}
				slotOpen := exclReason == ""
				if slotOpen && isJudge {
					slotOpen = p.judgeAgentSlotOpen(isCommand, runKey, decBackend, decSeat, DecisionWorkClaim(decision, item.ItemID, isMechanic))
				} else if slotOpen {
					slotOpen = p.agentSlotOpenFor(item.Express, isMechanic, isCommand, runKey, decBackend, decSeat, DecisionWorkClaim(decision, item.ItemID, isMechanic))
				}
				limitFull := exclReason == "" && !slotOpen && (isMechanic || p.RunningAgentLimit > 0 || p.lastCapHold != "")
				wtBound, wtMover := false, ""
				if slotOpen && !isCommand {
					wtBound, wtMover = p.worktreeBoundReached(item.ItemID)
				}
				ok := slotOpen && !wtBound
				if ok {
					lane, ok = p.freeLaneForItem(item.ItemID, item.Express)
					if !ok && decision.Action == runhistory.ActionJudge {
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
						decision.Action, decision.Reason, decision.To = drainmodel.ActionHold, exclReason, ""
						decision.DeferredBy = exclDeferred
					} else if wtBound {
						decision.Action, decision.Reason, decision.To = drainmodel.ActionHold, drainmodel.ReasonWorktreeBound, ""
						decision.DeferredBy = wtMover
					} else if limitFull {
						decision.Action, decision.Reason, decision.To = drainmodel.ActionHold, p.capHoldReason(), ""
						decision.DeferredBy = p.agentSlotDeferredBy(isMechanic)
						decision.CapHold = p.lastCapHold
					} else {
						decision.Action, decision.Reason, decision.To = drainmodel.ActionHold, drainmodel.ReasonNoLane, ""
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
						p.Assigned[lane] = true
						if isJudge {
							p.claimJudgeAgentSlot(lane, runKey, decBackend, decSeat, DecisionWorkClaim(decision, item.ItemID, isMechanic))
						} else {
							p.claimAgentSlotFor(item.Express, isMechanic, isCommand, lane, runKey, decBackend, decSeat, DecisionWorkClaim(decision, item.ItemID, isMechanic))
						}
						p.recordPlannedStart(item.ItemID, item.Exclusive, runKey)
					}
				}
				identifyDecision(&decision)
			}
			if !(work.LaneReleased || laneOut) && decision.Action == runhistory.ActionJudge && item.JudgeMode == "agent" && !decision.WorkflowRelease && !item.Express && !drainmodel.IsExpressLane(decision.LaneID) && !strings.HasPrefix(decision.LaneID, "desk-") && p.pausedReserved[item.ItemID] == "" {
				isCommand := IsCommandDecision(decision)
				runKey := "judge:" + item.ItemID
				if decision.RunRequest != nil && decision.RunRequest.RunID != "" {
					runKey = decision.RunRequest.RunID
				}
				isMechanic := isMechanicDecision(decision, item)
				decBackend, decSeat := decisionBackendAndSeat(decision, item.Seat)
				if !p.judgeAgentSlotOpen(isCommand, runKey, decBackend, decSeat, DecisionWorkClaim(decision, item.ItemID, isMechanic)) {
					decision.From, decision.To = "candidate", ""
					if isMechanic || p.RunningAgentLimit > 0 || p.lastCapHold != "" {
						decision.Action, decision.Reason = drainmodel.ActionHold, p.capHoldReason()
						decision.DeferredBy = p.agentSlotDeferredBy(isMechanic)
						decision.CapHold = p.lastCapHold
					} else {
						decision.Action, decision.Reason = drainmodel.ActionHold, drainmodel.ReasonNoLane
					}
					identifyDecision(&decision)
				} else if p.activeJudgeAgents[runKey] == "" {
					p.claimJudgeAgentSlot(decision.LaneID, runKey, decBackend, decSeat, DecisionWorkClaim(decision, item.ItemID, isMechanic))
				}
			}
			if depHold && !decision.WorkflowRelease {
				reason := drainmodel.ReasonBlocked
				if liveHold {
					reason = drainmodel.ReasonUpstreamLiveFailed
				}
				decision = Decision{ItemID: item.ItemID, Attempt: decision.Attempt, From: "held", Action: drainmodel.ActionHold, Reason: reason}
				identifyDecision(&decision)
			}
			if forkHolder != "" && (policyPkg.IsDispatchAction((decision).Action) || decision.Action == runhistory.ActionJudge) {
				decision = Decision{ItemID: item.ItemID, Attempt: decision.Attempt, From: "held", Action: drainmodel.ActionHold, Reason: drainmodel.ReasonForkHeld, DeferredBy: forkHolder}
				identifyDecision(&decision)
			}
			if !(work.LaneReleased || laneOut || migratePoolLane) && (policyPkg.IsDispatchAction((decision).Action) || decision.Action == runhistory.ActionJudge) && !decision.WorkflowRelease {
				if exclReason, exclDeferred := p.exclusiveStartHold(item.ItemID, item.Exclusive); exclReason != "" {
					from := "running"
					if decision.Action == runhistory.ActionJudge {
						from = "candidate"
					}
					decision.From, decision.To = from, ""
					decision.Action, decision.Reason, decision.DeferredBy = drainmodel.ActionHold, exclReason, exclDeferred
					identifyDecision(&decision)
				} else {
					runKey := ""
					if decision.RunRequest != nil {
						runKey = decision.RunRequest.RunID
					}
					p.recordPlannedStart(item.ItemID, item.Exclusive, runKey)
				}
			}
			if detachedNode && decision.Action == drainmodel.ActionHold {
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
			if waiting && !liveFirstSegment && !decision.LiveContinuation && (decision.Action == drainmodel.ActionHold || policyPkg.IsDispatchAction((decision).Action)) {
				if p.MaskedWorkers != nil && mayMaskPendingWorker(decision) {
					p.MaskedWorkers[item.ItemID] = decision
				}
				decision = p.namedWaitDecision(item.ItemID, wait)
			}
			if p.captureStart == nil && p.lands() && fork != "" && policyPkg.IsDispatchAction((decision).Action) {
				p.forks = append(p.forks, plannedFork{ItemID: item.ItemID, Fork: fork})
			}
			if policyPkg.IsDispatchAction(decision.Action) {
				p.claimReopenProbesForDecision(decision)
			}
		} else if lc := lifecycleFor(def, item.Kind); item.State == lc.Ready && p.notDue(item) {
			decision = p.decide(item, edges[item.ItemID])
			if p.runRecoveryErr != nil {
				return nil, nil, p.runRecoveryErr
			}
			identifyDecision(&decision)
		} else if ownerOwed && !p.isBlocked(item, edges[item.ItemID]) {
			decision = Decision{ItemID: item.ItemID, Action: drainmodel.ActionHold, Reason: drainmodel.ReasonOwnerOnlyOwed, From: "held", Attempt: p.nextAttempt(item.ItemID)}
			identifyDecision(&decision)
		} else if held && !lc.IsFinished(item.State) && docintake.HoldEnabled(def, obsHold.ReasonCode()) {
			if item.State == lc.Ready && len(p.conditionWaits[item.ItemID]) > 0 {
				if p.isBlocked(item, edges[item.ItemID]) {
					decision = Decision{ItemID: item.ItemID, Action: drainmodel.ActionHold, Reason: drainmodel.ReasonBlocked, From: "held", Attempt: p.nextAttempt(item.ItemID)}
				} else if q := p.questionState(item); q.Reason != "" {
					decision = Decision{ItemID: item.ItemID, Action: drainmodel.ActionHold, Reason: q.Reason, QuestionID: q.questionID, QuestionRefs: q.questionRefs, DeferredBy: q.deferredBy, From: "held", Attempt: p.nextAttempt(item.ItemID)}
				} else {
					decision = Decision{ItemID: item.ItemID, Action: drainmodel.ActionHold, Reason: p.conditionHoldReason(item.ItemID), ConditionKeys: conditionhold.Keys(p.conditionWaits[item.ItemID]), From: "held", Attempt: p.nextAttempt(item.ItemID)}
				}
			} else {
				decision = Decision{ItemID: item.ItemID, Action: drainmodel.ActionHold, Reason: obsHold.ReasonCode(), From: "held", Attempt: p.nextAttempt(item.ItemID)}
			}
			identifyDecision(&decision)
		} else if rewriteOwnerHolds[item.ItemID] != "" && !lc.IsFinished(item.State) {
			decision = Decision{ItemID: item.ItemID, Action: drainmodel.ActionHold, Reason: rewriteOwnerHolds[item.ItemID], From: "held", Attempt: p.nextAttempt(item.ItemID)}
			identifyDecision(&decision)
		} else if rewriteHolds[item.ItemID] != "" && !desk.ItemIsComment(item.ItemID) && !lc.IsFinished(item.State) {
			decision = Decision{ItemID: item.ItemID, Action: drainmodel.ActionHold, Reason: docintake.ReasonAwaitsRewrite, DeferredBy: rewriteHolds[item.ItemID], From: "held", Attempt: p.nextAttempt(item.ItemID)}
			identifyDecision(&decision)
		} else if iceboxReason := pre.iceboxHolds[item.ItemID]; iceboxReason != "" && item.State == lc.Ready {
			decision = Decision{ItemID: item.ItemID, Action: drainmodel.ActionHold, Reason: iceboxReason, From: "held", Attempt: p.nextAttempt(item.ItemID)}
			identifyDecision(&decision)
		} else if pilotDeferredBy != "" {
			decision = Decision{ItemID: item.ItemID, Action: drainmodel.ActionHold, Reason: pilotfaults.PilotCordHold, DeferredBy: pilotDeferredBy, From: "held"}
			identifyDecision(&decision)
		} else if unshared[item.ItemID] && !desk.ItemIsComment(item.ItemID) && !lc.IsFinished(item.State) {
			// Only an open item needs triage. A cached unshared set (DocPrereqsCache) can
			// predate the landing that retired the item's block, so it is re-read against
			// the item's state here rather than trusted.
			var err error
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
				w                *flowgraph.Workflow
				selected, source string
				loadErr          error
			)
			_, hasSplit = p.splitCalls[item.ItemID]
			if !lc.IsFinished(item.State) && ((!hasSplit && !hasRewrite) || !p.lands() || item.State != lc.Ready) {
				if cached, ok := pre.workflows[item.ItemID]; ok {
					w, selected, source, loadErr = cached.w, cached.selected, cached.source, cached.err
				} else if selectWorkflowFn != nil {
					_ = p.withReader(func(r *store.Reader) error {
						w, selected, source, loadErr = selectWorkflow(r, root, item, tick.WorkflowDefaults, policy)
						return nil
					})
				}
			}
			rung := pre.pilotRungs[item.ItemID]
			pilotFresh := work == nil || work.Done
			forcedPilot := pilotFresh && rung.Next == "design"
			workSeat := item.Seat
			if pilotFresh && rung.Next == "tricky" {
				workSeat = "tricky"
			}
			if pilotFresh && rung.EpisodeID != "" && rung.Next == "" && !lc.IsFinished(item.State) {
				decision = Decision{ItemID: item.ItemID, Action: drainmodel.ActionHold, Reason: PilotRungSpent, From: "held"}
				identifyDecision(&decision)
				goto decisionReady
			}
			if !lc.IsFinished(item.State) && loadErr == nil && def.Completes == "landing" {
				seatExplicit := pre.seatExplicit[item.ItemID]
				filedBy := pre.filedBy[item.ItemID]
				fp := p.evaluateBuildFastPath(item, w, selected, source, known, len(edges[item.ItemID]) > 0, filedBy)
				if fp.collapseToSingleWorker {
					w, selected, source = fastPathSingleWorkerWorkflow(w, selected, source, tick.DefaultNodeTimeoutMS)
				}
				beforeDeliverySeat := singleWorkerWorkSeat(w)
				w = boundary.PlanDeliveryWithPrincipleZero(w, selected, item.ItemID, item.Seat, item.Delivery, known, triage.IsGeneratedRepair, flowgraph.SingleWorkerWorkflow, flowgraph.EvaluatorSlot, p.unanchored(item), seatExplicit, p.splitPartSkipClassify(item, known) || fp.skipClassify, boundary.PrincipleZeroMeta{
					Title:            item.Title,
					Category:         item.Category,
					IntakeSource:     item.IntakeSource,
					RoadmapMilestone: item.RoadmapMilestone,
					TrunkRepair:      item.TrunkRepair,
					FiledBy:          filedBy,
					Roadmaps:         boundary.PrincipleZeroRoadmaps(root),
				})
				// A fresh delivery decision may deliberately promote single-worker work to design.
				if seat := singleWorkerWorkSeat(w); seat != "" && seat != beforeDeliverySeat {
					workSeat = seat
				}
			}
			if forcedPilot {
				w, selected, source, loadErr = pilotDesignGraph(), PilotDesignWorkflow+"@v1", "pilot-rung", nil
				workSeat = "design"
			} else if pilotFresh && rung.Next == "tricky" && w != nil {
				clone := *w
				clone.Stages = append([]flowgraph.WorkflowStage(nil), w.Stages...)
				for i := range clone.Stages {
					if clone.Stages[i].Seat == "build" {
						clone.Stages[i].Seat = "tricky"
					}
				}
				w = &clone
			}
			if loadErr == nil && workflowHasPlanStage(w) {
				p.WorkflowHasPlan[item.ItemID] = true
			}
			routed := item
			resumeNode := 0
			retainedGraph := false
			retainedFrom := 0
			var reused []string
			selectedW := w
			reusedFrom := 0
			e := p.returnedEnding(item.ItemID)
			restagedRetry := false
			if retry := p.retryFor(item.ItemID); retry != nil && retry.Refusal == "" {
				if row, ok := retries[item.ItemID]; ok && row.RequestedBy == "drain:restage-stale-base" {
					restagedRetry = true
				} else if retry.SupersedesRunID != "" {
					if err := p.withReader(func(r *store.Reader) error {
						var exists int
						qErr := r.QueryRow(`SELECT 1 FROM events WHERE kind='drain.restage-done' AND object_id=? LIMIT 1`, retry.SupersedesRunID).Scan(&exists)
						if qErr != nil && !errors.Is(qErr, sql.ErrNoRows) {
							return qErr
						}
						restagedRetry = exists == 1
						return nil
					}); err != nil {
						return nil, nil, storelog.ReadFailure(err)
					}
				}
			}
			if forcedPilot || restagedRetry || (p.hasRecoveryGrant(item.ItemID) && p.retryFor(item.ItemID) == nil) {
				e = nil
			}
			if retry := p.retryFor(item.ItemID); !forcedPilot && !restagedRetry && retry != nil && retry.Refusal == "" && loadErr == nil {
				c := withRetryOrigin(p.operatorRetryCandidate(item.ItemID, retry.SupersedesRunID), RetryOriginOperator)
				if c != nil && !c.Available {
					e = nil
				}
				if c != nil && c.Available && c.WorkerSession != nil && c.WorkerSession.Workflow != nil {
					s := c.WorkerSession
					if s.NodeIndex >= 0 && s.NodeIndex < len(s.Workflow.Stages) && s.Workflow.Stages[s.NodeIndex].Access == "write" {
						rw, ok, rErr := rebindRetainedWorkSeat(s.Workflow, selectedW, workSeat, policy)
						if rErr != nil {
							loadErr, retainedGraph = rErr, true
						} else if ok {
							w, resumeNode, loadErr = rw, s.NodeIndex, nil
							retainedGraph = true
							retainedFrom = s.Attempt
						}
					}
				}
			}
			if loadErr == nil && e != nil && e.WorkerSession != nil && policy != nil && (item.Express || !drainmodel.IsExpressLane(e.WorkerSession.LaneID)) && p.retainedLaneFreeFor(e.WorkerSession.LaneID, item.ItemID) {
				s := e.WorkerSession
				if s.Workflow != nil && s.NodeIndex >= 0 && s.NodeIndex < len(s.Workflow.Stages) {
					// The item's seat wins over the seat and workflow the retained graph was first dispatched on.
					rw, ok, rErr := rebindRetainedWorkSeat(s.Workflow, selectedW, workSeat, policy)
					if rErr != nil {
						loadErr, retainedGraph = rErr, true
					} else if ok {
						stage := rw.Stages[s.NodeIndex]
						backend := policy.FirstBackend(item.ItemID, stage.Seat)
						if !p.Shut[backend] && workerSessionReason(s, policy.Request(item.ItemID, s.LaneID, drainmodel.AttemptRunID(item.ItemID, p.nextAttempt(item.ItemID)), backend)) == "resumed-worker" {
							w, resumeNode, loadErr = rw, s.NodeIndex, nil
							retainedGraph = true
						}
					}
				} else if s.Workflow == nil && source == "implicit" && w != nil && loadErr == nil && len(w.Stages) > 0 {
					backend := policy.FirstBackend(item.ItemID, w.Stages[0].Seat)
					if !p.Shut[backend] && workerSessionReason(s, policy.Request(item.ItemID, s.LaneID, drainmodel.AttemptRunID(item.ItemID, p.nextAttempt(item.ItemID)), backend)) == "resumed-worker" {
						resumeNode = 0
						retainedGraph = true
					}
				}
			}
			adoptReturn := func(graph *flowgraph.Workflow, node int) {
				rw, ok, err := rebindRetainedWorkSeat(graph, selectedW, workSeat, policy)
				if err != nil {
					loadErr, retainedGraph = err, true
				} else if ok {
					w, resumeNode, retainedGraph = rw, node, true
				}
			}
			// These returns can retry on a fresh lane, but only on a compatible graph.
			if !retainedGraph && loadErr == nil && e != nil && e.WorkerSession != nil {
				s := e.WorkerSession
				if s.Workflow != nil && s.NodeIndex >= 0 && s.NodeIndex < len(s.Workflow.Stages) &&
					(verifyBuildReturn(e) || verifyNoVerdictReturn(e) || pieceScopeReturn(e) || readOnlyBoundaryReturn(e) ||
						(e.Cause == runhistory.RefusalNoOp && s.Workflow.Stages[s.NodeIndex].Access == "write")) {
					adoptReturn(s.Workflow, s.NodeIndex)
				}
				if !retainedGraph && gateBuildReturn(e) {
					adoptReturn(buildStageForGateReturn(s.Workflow, s.NodeIndex))
					if !retainedGraph {
						adoptReturn(buildStageForGateReturn(w, -1))
					}
				}
			}
			if !retainedGraph && loadErr == nil && conflictBuildReturn(e) {
				if e.WorkerSession != nil {
					if cw, cnode := buildStageForConflictReturn(e.WorkerSession.Workflow, e.WorkerSession.NodeIndex); cw != nil {
						rw, ok, rErr := rebindRetainedWorkSeat(cw, selectedW, workSeat, policy)
						if rErr != nil {
							loadErr, retainedGraph = rErr, true
						} else if ok {
							w, resumeNode, loadErr = rw, cnode, nil
							retainedGraph = true
						}
					}
				}
				if !retainedGraph && w != nil && loadErr == nil {
					if cw, cnode := buildStageForConflictReturn(w, -1); cw != nil {
						w, resumeNode = cw, cnode
						retainedGraph = true
					}
				}
			}
			if !forcedPilot && !retainedGraph && loadErr == nil && e == nil {
				if conflict, ok := p.Conflicts[item.ItemID]; ok && conflict.Status == "answered" && conflict.RunID != "" {
					orig := p.inputDecision(conflict.RunID)
					if orig.Workflow != nil && orig.NodeIndex >= 0 && orig.NodeIndex < len(orig.Workflow.Stages) && conflict.ObjectorHeadSHA != "" {
						rw, ok, rErr := rebindRetainedWorkSeat(orig.Workflow, selectedW, workSeat, policy)
						if rErr != nil {
							loadErr, retainedGraph = rErr, true
						} else if ok {
							w, resumeNode, loadErr = rw, orig.NodeIndex, nil
							if idx, ok := producingWriteStage(rw, orig.NodeIndex); ok {
								resumeNode = idx
							}
							retainedGraph = true
						}
						if retainedGraph && resumeNode > 0 && hasNodes {
							reusedFrom = orig.Attempt
							if reusedFrom == 0 {
								reusedFrom = p.nodeCounts[item.ItemID]
							}
							if reusedFrom > 0 {
								if err := p.withReader(func(r *store.Reader) error {
									outcomes, oErr := flowgraph.WorkflowOutcomes(r, item.ItemID, reusedFrom)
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
									return nil, nil, storelog.ReadFailure(err)
								}
							}
						}
					} else if orig.Workflow == nil && source == "implicit" && w != nil && loadErr == nil {
						resumeNode = 0
						retainedGraph = true
					}
				}
			}
			if retainedGraph && resumeNode > 0 && w != nil && loadErr == nil && hasNodes {
				fromAttempt := reusedFrom
				if fromAttempt == 0 {
					fromAttempt = retainedFrom
				}
				if fromAttempt == 0 && e != nil && e.WorkerSession != nil {
					fromAttempt = e.WorkerSession.Attempt
				}
				var inputsOK bool
				if err := p.withReader(func(r *store.Reader) error {
					var rErr error
					inputsOK, rErr = flowgraph.StageRequiredInputsPresent(r, item.ItemID, fromAttempt, p.nextAttempt(item.ItemID), w, resumeNode)
					return rErr
				}); err != nil {
					return nil, nil, storelog.ReadFailure(err)
				}
				if !inputsOK {
					w = selectedW
					retainedGraph = false
					resumeNode = 0
					reused = nil
					reusedFrom = 0
					e = nil
				}
			}
			if _, retrying := retries[item.ItemID]; retrying && !restagedRetry && !retainedGraph && w != nil && loadErr == nil && hasNodes {
				reusedFrom = p.nextAttempt(item.ItemID) - 1
				if n := p.nodeCounts[item.ItemID]; n > 0 {
					reusedFrom = n
				}
				if err := p.withReader(func(r *store.Reader) error {
					resumeNode, reused, err = flowgraph.RetainedReaders(r, item.ItemID, reusedFrom, w)
					return err
				}); err != nil {
					return nil, nil, storelog.ReadFailure(err)
				}
			}
			donor, hasWholeDonor := p.splitWholeDonor(item.ItemID)
			useSplitDonor := false
			splitReusedAttempt := 0
			splitCallRunID := ""
			if hasWholeDonor {
				if _, retrying := retries[item.ItemID]; !retrying && e == nil && p.nodeCounts[item.ItemID] == 0 && w != nil && loadErr == nil && !retainedGraph {
					slot := flowgraph.EvaluatorSlot(w)
					if slot == "" && source == "split-part" && item.Workflow != "" && item.Workflow != flowgraph.SingleWorkerWorkflow {
						if ew, ewErr := flowgraph.LoadWorkflowWith(root, item.Workflow, policy, item.WorkflowArgs); ewErr == nil && flowgraph.EvaluatorSlot(ew) != "" {
							w = ew
							selected = item.Workflow
							slot = flowgraph.EvaluatorSlot(w)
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
			if !useSplitDonor && loadErr == nil {
				if ac, ok := p.amendedSplitCalls[item.ItemID]; ok && ac.Call.DesignRunID != "" && ((!ac.RequiresCandidateChange && p.Latest[item.ItemID] == ac.Call.DesignRunID && e == nil) || (ac.RequiresCandidateChange && ac.Call.RunID != "" && p.Latest[item.ItemID] == ac.Call.RunID && e != nil)) && !retainedGraph {
					var workBase string
					_ = p.withReader(func(r *store.Reader) error {
						if rw, _, wb := reconstructSplitCallWorkflow(r, ac.Call); rw != nil {
							w, loadErr, workBase = rw, nil, wb
						}
						return nil
					})
					if w != nil && loadErr == nil {
						if d, idx, ok := amendedSplitDonor(ac.Call, workBase, w); ok {
							if !ac.RequiresCandidateChange {
								resumeNode = idx
								splitCallRunID = ac.Call.RunID
							}
							donor = d
							useSplitDonor = true
						}
					}
				} else if call, ok := p.NoSplitCalls[item.ItemID]; ok && call.DesignRunID != "" && p.Latest[item.ItemID] == call.DesignRunID && isPreVerifyS1Refusal(p.History.Endings[call.RunID]) && e == nil && !retainedGraph {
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
							splitCallRunID = call.RunID
						}
					}
				}
			}
			if useSplitDonor && resumeNode > 0 && splitCallRunID != "" && w != nil && loadErr == nil {
				var inputsOK bool
				var callAttempt int
				if err := p.withReader(func(r *store.Reader) error {
					var rErr error
					callAttempt, inputsOK, rErr = resolveSplitCallReuseAttempt(r, item.ItemID, splitCallRunID, p.nodeCounts[item.ItemID], p.nextAttempt(item.ItemID), w, resumeNode)
					return rErr
				}); err != nil {
					return nil, nil, storelog.ReadFailure(err)
				}
				if !inputsOK {
					resumeNode = 0
					useSplitDonor = false
					donor = nil
				} else if callAttempt > 0 {
					splitReusedAttempt = callAttempt
				}
			}
			if e != nil && e.Cause == runhistory.RefusalVerifyNotDone && e.Replan && loadErr == nil {
				if w == nil {
					if call, ok := p.NoSplitCalls[item.ItemID]; ok && call.RunID == e.RunID {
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
			if w != nil && loadErr == nil {
				// A retained snapshot keeps the seat it was first dispatched on; the item's seat wins.
				if rw, rErr := rebindItemWorkSeat(w, workSeat, policy); rErr != nil {
					loadErr = rErr
				} else {
					w = rw
				}
			}
			var retryFromNode *runhistory.RetryFromNodePayload
			if w != nil && loadErr == nil && !restagedRetry {
				if r := p.retryFor(item.ItemID); r != nil {
					if fn, ok := p.RetryFromNodes[item.ItemID][r.retryID]; ok && fn.FromNode != "" {
						for idx, st := range w.Stages {
							if st.ID == fn.FromNode {
								resumeNode = idx
								reused = append([]string(nil), fn.ReusedNodes...)
								reusedFrom = fn.SourceAttempt
								fnCopy := fn
								retryFromNode = &fnCopy
								break
							}
						}
					}
				}
			}
			if w != nil {
				if loadErr == nil {
					w = refreshCommandStages(root, w)
					if pilotFresh && rung.Next == "tricky" {
						w = rebindCurrentBuilderSeat(w, resumeNode, "build", "tricky")
					}
					routed.Seat = w.Stages[resumeNode].Seat
					if w.Stages[resumeNode].Kind == "command" {
						routed.Command = &w.Stages[resumeNode]
					}
					if e != nil && e.Cause == runhistory.RefusalVerifyNotDone && e.Replan && routed.Seat != "plan" {
						routed.Seat = "plan"
					}
				}
			} else if e != nil && e.Cause == runhistory.RefusalVerifyNotDone && e.Replan {
				routed.Seat = "plan"
			}
			if cb, ok := p.circuitBreakers[item.ItemID]; ok {
				if promotedSeat := convergingBuilderSeat(policy, routed.Seat, cb); promotedSeat != "" {
					w = rebindCurrentBuilderSeat(w, resumeNode, routed.Seat, promotedSeat)
					routed.Seat = promotedSeat
				}
			}
			hold := ""
			_, hasRetry := retries[item.ItemID]
			obstacleReleased := p.Latest[item.ItemID] != "" && p.releasedObstacles[item.ItemID] == p.Latest[item.ItemID]
			missingWorktreeReleased := p.Latest[item.ItemID] != "" && p.History.missingWorktreeSettled[p.Latest[item.ItemID]]
			workflowReleased := p.Latest[item.ItemID] != "" && p.History.workflowReleased[p.Latest[item.ItemID]]
			if w != nil && hasNodes && !p.finished(item.State) && !hasRetry && !obstacleReleased && !missingWorktreeReleased && !workflowReleased && !p.waitReleased(item.ItemID) && !p.hasRecoveryGrant(item.ItemID) {
				hold = pre.commandNodeHolds[item.ItemID].Reason
			}
			if loadErr == nil && w != nil {
				if scopeErr := w.CheckScopes(nil); scopeErr != nil {
					hold = scopeErr.Error()
				}
			}
			if hold == "" && loadErr == nil && w != nil {
				if gp := p.rules().GraphPolicy; gp != nil && gp.MaxExpandedNodes > 0 && len(w.Stages) > gp.MaxExpandedNodes {
					hold = fmt.Sprintf("%s: %d nodes exceed graph_policy.max_expanded_nodes %d", drainmodel.ReasonWorkflowSizeBudget, len(w.Stages), gp.MaxExpandedNodes)
				}
			}
			if hold != "" {
				decision = Decision{ItemID: item.ItemID, Action: drainmodel.ActionHold, Reason: hold, From: "held", Attempt: p.nextAttempt(item.ItemID), Workflow: w}
				if hold == drainmodel.ReasonRunUnjudged {
					decision.SupersedesRunID = pre.commandNodeHolds[item.ItemID].RunID
				} else if hold == runhistory.ReasonRepeatingCall {
					if priors := p.Priors[item.ItemID]; len(priors) > 0 && priors[len(priors)-1].Repeated != nil && priors[len(priors)-1].Repeated.RunID != "" {
						decision.SupersedesRunID = priors[len(priors)-1].Repeated.RunID
					} else {
						decision.SupersedesRunID = p.Latest[item.ItemID]
					}
				}
				if work := works[item.ItemID]; work != nil && work.Decision.Workflow != nil {
					decision.Workflow = work.Decision.Workflow
					decision.NodeIndex = work.Decision.NodeIndex
					decision.Attempt = work.Decision.Attempt
				}
			} else if loadErr != nil {
				decision = Decision{ItemID: item.ItemID, Action: drainmodel.ActionHold, Reason: docintake.ReasonWorkflowInvalid + ": " + strings.SplitN(loadErr.Error(), "\n", 2)[0], From: "held", Attempt: p.nextAttempt(item.ItemID)}
			} else {
				decision = p.decide(routed, edges[item.ItemID])
				if p.runRecoveryErr != nil {
					return nil, nil, p.runRecoveryErr
				}
				if !decision.BreakerTriage && policyPkg.IsDispatchAction(decision.Action) {
					if t, _ := p.breakerRetry(item.ItemID); t.Retry != nil {
						decision.BreakerRetryBrief = t.RetryBrief()
						decision.BreakerRetryRunID = t.RunID
						decision.BreakerBinding = &t.Retry.Binding
						resumeNode, reused = 0, nil
						if decision.BlockConflict == nil {
							decision.Returned, decision.RetryCandidate = nil, nil
							decision.NodeBaseSHA = t.Retry.Binding.HeadSHA
							if w != nil && t.Retry.Binding.HeadSHA != "" {
								reusedFrom = drainmodel.AttemptFromRunID(item.ItemID, t.Retry.Binding.RunID)
								for i, stage := range w.Stages {
									if stage.Access == "write" {
										resumeNode = i
										break
									}
								}
								decision.ReusedAttempt = reusedFrom
								useSplitDonor = false
							}
						}
						if req := decision.RunRequest; req != nil {
							req.Resume, req.SessionTurn, req.ResumePrompt = false, false, ""
							req.FreshSession = true
							decision.WorkerSessionReason = ""
						}
					}
				}
				if p.runRecoveryErr != nil {
					return nil, nil, p.runRecoveryErr
				}
				conflictWorkflow := false
				if c := decision.BlockConflict; c != nil && c.WaitingOn == "design" && c.TriageVersion == "" && policyPkg.IsDispatchAction((decision).Action) && decision.RunRequest != nil && decision.RunRequest.Backend != "command" {
					cw, cwErr := conflictDesignWorkflow(root, tick.WorkflowDefaults, policy)
					if cwErr != nil {
						decision = Decision{ItemID: item.ItemID, Action: drainmodel.ActionHold, Reason: docintake.ReasonWorkflowInvalid + ": " + strings.SplitN(cwErr.Error(), "\n", 2)[0], From: "held", Attempt: p.nextAttempt(item.ItemID)}
						identifyDecision(&decision)
						goto decisionReady
					}
					if cw != nil {
						// The blocked item's own workflow_selections row stays untouched:
						// the conflict's workflow rides the decision, not the selection.
						w, resumeNode, reused, conflictWorkflow = cw, 0, nil, true
						originRunID := ""
						if retry := p.retryFor(item.ItemID); retry != nil {
							originRunID = retry.SupersedesRunID
						} else if decision.BlockConflict != nil && decision.BlockConflict.Status == "awaiting" {
							originRunID = decision.BlockConflict.DesignRunID
						}
						origin := p.inputDecision(originRunID)
						if origin.Workflow != nil && origin.Workflow.Name == "conflict-answer" &&
							origin.NodeIndex > 0 && origin.NodeIndex < len(origin.Workflow.Stages) && origin.AnswerRunID != "" {
							// A check-run obstacle retries the audit of the committed answer;
							// it is not an authorization to ask design for a new answer.
							w, resumeNode = origin.Workflow, origin.NodeIndex
							decision.AnswerRunID = origin.AnswerRunID
							decision.RetryCandidate = withRetryOrigin(p.operatorRetryCandidate(item.ItemID, originRunID), RetryOriginOperator)
							if decision.RetryCandidate != nil && decision.RetryCandidate.Available {
								decision.NodeBaseSHA = decision.RetryCandidate.HeadSHA
							}
						}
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
				if decision.BlockConflict == nil && decision.SplitCall == nil && decision.RewriteCall == nil && !decision.FilingRead && decision.RepeatedUnfixed == nil && !decision.BreakerTriage {
					decision.SelectedWorkflow, decision.WorkflowSource = selected, source
				}
				if decision.Action == drainmodel.ActionRetry && decision.BlockConflict == nil && w != nil && retryFromNode != nil {
					if retryFromNode.HeadSHA != "" && decision.NodeBaseSHA == "" {
						decision.NodeBaseSHA = retryFromNode.HeadSHA
					}
				}
				if len(reused) > 0 && (decision.Action == drainmodel.ActionRetry || (decision.ConflictID != "" && decision.Action == drainmodel.ActionDispatch)) {
					decision.ReusedNodes, decision.ReusedAttempt = reused, reusedFrom
				} else if len(reused) > 0 {
					resumeNode = 0
				}
				if w != nil && decision.RunRequest != nil && (decision.BlockConflict == nil || conflictWorkflow) && decision.SplitCall == nil && decision.RewriteCall == nil && !decision.FilingRead && decision.RepeatedUnfixed == nil && !decision.BreakerTriage {
					if !conflictWorkflow {
						decision.ItemTimeoutMS = item.TimeoutMS
					}
					decision.Workflow = w
					decision.NodeIndex = resumeNode
					if useSplitDonor {
						decision.SplitDonor = donor
						decision.NodeBaseSHA = donor.SHA
					}
					if splitReusedAttempt > 0 {
						decision.ReusedAttempt = splitReusedAttempt
					}
					if c := decision.RetryCandidate; c != nil && c.Available && !useSplitDonor {
						if w.Stages[resumeNode].ID == flowgraph.EvaluatorSlot(w) {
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
					if useSplitDonor && donor != nil && decision.Returned != nil && decision.Returned.WorkerSession != nil {
						decision.Returned.WorkerSession.HeadSHA = donor.SHA
						decision.Returned.WorkerSession.NodeBaseSHA = donor.SHA
					}
					if decision.RunRequest.SessionTurn && decision.Returned != nil && decision.Returned.WorkerSession != nil && decision.Returned.WorkerSession.Workflow != nil {
						if !useSplitDonor {
							decision.NodeBaseSHA = decision.Returned.WorkerSession.NodeBaseSHA
						}
					}
					if ac, ok := p.amendedSplitCalls[item.ItemID]; ok && ac.RequiresCandidateChange && ac.Call.DesignRunID != "" && ac.Call.DonorSHA != "" && ac.Call.DonorRef == "refs/tillr/runs/"+ac.Call.DesignRunID {
						decision.SplitDonor = amendedDesignDonor(ac.Call)
						decision.NodeBaseSHA = ac.Call.DonorSHA
						if decision.Returned != nil && decision.Returned.WorkerSession != nil {
							decision.Returned.WorkerSession.HeadSHA = ac.Call.DonorSHA
							decision.Returned.WorkerSession.NodeBaseSHA = ac.Call.DonorSHA
						}
					}
					if conflictWorkflow && decision.BlockConflict != nil {
						freshPoolAnswer := drainmodel.IsPoolLaneName(decision.LaneID) && decision.BlockConflict.ObjectorHeadSHA != "" && decision.NodeIndex == 0 && decision.DesignContinuationHead == ""
						if freshPoolAnswer || conflictAnswerSkipsObjectorHead(decision) ||
							p.History.Refusals[p.Latest[item.ItemID]] == runhistory.RefusalConflict || priorConflictDesignEndedOnTrunk(p, item.ItemID, decision.BlockConflict, e) {
							decision.ConflictAnswerOnTrunk = true
						}
					}
					if conflictWorkflow && decision.BlockConflict != nil && decision.BlockConflict.ObjectorHeadSHA != "" && decision.NodeIndex == 0 {
						if decision.DesignContinuationHead != "" {
							decision.NodeBaseSHA = decision.DesignContinuationHead
						} else if conflictAnswerSkipsObjectorHead(decision) || decision.BlockConflict.TriageVersion != "" {
							decision.NodeBaseSHA = ""
						} else {
							decision.NodeBaseSHA = decision.BlockConflict.ObjectorHeadSHA
						}
					} else if decision.ConflictID != "" && decision.BlockConflict == nil {
						// A conflict-answered producer resumes on the conflict record's head only
						// until its dispatch actually reaches staging. If that staging rebase
						// conflicts, the drain has already preserved the old head and reset the
						// lane. Reusing the same objector head here would restore the conflict on
						// every planner pass. An empty base asks applyPlan to use current trunk.
						if decision.Returned != nil && decision.Returned.Cause == runhistory.RefusalConflict {
							decision.NodeBaseSHA = ""
						} else if conflict, ok := p.Conflicts[item.ItemID]; ok && conflict.Status == "answered" && conflict.ObjectorHeadSHA != "" {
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
						staleConflictObjector := conflictWorkflow && decision.BlockConflict != nil &&
							decision.Returned.WorkerSession != nil &&
							decision.Returned.WorkerSession.HeadSHA == decision.BlockConflict.ObjectorHeadSHA &&
							(decision.BlockConflict.TriageVersion != "" || conflictAnswerSkipsObjectorHead(decision))
						if !staleConflictObjector {
							decision.NodeBaseSHA = decision.Returned.WorkerSession.HeadSHA
						}
					}
					// A spent stored head is not replayed on the answer's own dispatch (D-SCH2).
					// A later verify or gate return keeps the worker's latest commit as base.
					if decision.ConflictID != "" && p.rebaseConflictObjectors[item.ItemID] {
						decision.NodeBaseSHA = ""
						decision.ConflictAnswerOnTrunk = true
					}
					oldRunID := decision.RunRequest.RunID
					request := *decision.RunRequest
					request.RunID += "-n" + strconv.Itoa(resumeNode+1)
					p.renameClaimedAgentSlot(oldRunID, request.RunID)
					if request.SessionTurn && decision.Returned != nil && (decision.Returned.Cause == runhistory.RefusalPlanOutput || decision.Returned.Cause == runhistory.RefusalClassifyNoDecision) && p.DocumentRoot != "" {
						if strings.Contains(decision.Returned.Detail, amendment.FlawCallFile) {
							outPath := filepath.Join(nodeOutputsDir(p.DocumentRoot, request.RunID), amendment.FlawCallFile)
							request.ResumePrompt += "\nWrite a valid `" + amendment.FlawCallFile + "` file naming flaws from `config/tillr/request-flaws.json` at: " + outPath + " (or omit it if no flaw applies; any other outputs from your previous turn are already preserved). End with RESULT: done.\n"
						} else {
							outPath := filepath.Join(nodeOutputsDir(p.DocumentRoot, request.RunID), boundary.DeliveryOutput)
							request.ResumePrompt += "\nWrite the corrected `" + boundary.DeliveryOutput + "` file at: " + outPath + " (any other outputs from your previous turn, such as `" + QuickWayFile + "` or `proposal`, and any commit on this lane are already preserved). End with RESULT: done.\n"
						}
					}
					decision.RunRequest = &request
					if routed.Command != nil {
						decision.RunRequest = commandRequest(*routed.Command, item.ItemID, decision.LaneID, request.RunID)
					} else {
						policyTimeoutMS := decision.RunRequest.TimeoutMS
						if policy != nil {
							if backend, ok := policy.Backends[decision.RunRequest.Backend]; ok {
								policyTimeoutMS = backend.TimeoutSeconds * 1000
							}
						}
						stage := w.Stages[resumeNode]
						if selected == flowgraph.SingleWorkerWorkflow && len(w.Stages) == 1 && stage.TimeoutMS <= 0 && stage.Seat == "build" {
							stage.TimeoutMS = tick.DefaultNodeTimeoutMS
							if stage.TimeoutMS <= 0 {
								stage.TimeoutMS = DefaultNodeTimeoutMS
							}
						}
						if ms := ResolveStageTimeoutMS(stage, policyTimeoutMS, tick.DefaultNodeTimeoutMS); ms > 0 {
							if w.Stages[resumeNode].TimeoutMS != ms {
								resolved := *w
								resolved.Stages = append([]flowgraph.WorkflowStage(nil), w.Stages...)
								resolved.Stages[resumeNode].TimeoutMS = ms
								decision.Workflow = &resolved
							}
						}
						// The graph above keeps the workflow's timeout; only the request takes the item's.
						if ms := ResolveStageTimeoutMS(decision.WithItemTimeout(stage), policyTimeoutMS, tick.DefaultNodeTimeoutMS); ms > 0 {
							decision.RunRequest.ApplyTimeoutMS(ms)
						}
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
		if decision.Attempt > 0 && decision.PostLandingAttempt == 0 && decision.SplitCall == nil {
			decision.PostLandingAttempt = p.postLandingAttemptFor(item.ItemID, decision.Attempt)
		}
		if decision.RunRequest != nil {
			request := *decision.RunRequest
			StampDecisionRequest(decision, &request)
			decision.RunRequest = &request
		}
		if decision.Action == drainmodel.ActionHold && decision.Reason == drainmodel.ReasonBackendWindow && policy != nil && p.infrastructureClosed == nil {
			if err := p.withReader(func(r *store.Reader) error {
				var err error
				p.infrastructureClosed, err = ReadInfrastructureClosedFrom(r, p.DesignHistory)
				return err
			}); err != nil {
				return nil, nil, err
			}
		}
		needDescribeBackend := decision.Action == drainmodel.ActionHold && decision.Reason == drainmodel.ReasonBackendWindow && policy != nil
		needCheckRepeatDigest := (decision.Action == drainmodel.ActionDispatch || decision.Action == drainmodel.ActionRetry) && work != nil && work.Candidate != nil && work.Candidate.HeadSHA != ""
		var backendCacheKey string
		if needDescribeBackend && len(decision.Parallel) == 0 {
			start := policy.FirstBackend(decision.ItemID, decision.Seat)
			if decision.RunRequest != nil {
				start = decision.RunRequest.Backend
			}
			if decision.DeferredBy != "" {
				start = decision.DeferredBy
			}
			backendCacheKey = start
			if cached, ok := p.backendHoldCache[start]; ok {
				decision.DeferredBy = start
				decision.Reason = cached.reason
				decision.BackendHoldCause = cached.cause
				decision.BackendHoldMover = cached.mover
				identifyDecision(&decision)
				needDescribeBackend = false
			}
		}
		if needDescribeBackend || needCheckRepeatDigest {
			if err := p.withReader(func(r *store.Reader) error {
				if needDescribeBackend {
					if err := DescribeBackendHoldWithClosed(r, &decision, policy, at, p.Shut, p.infrastructureClosed); err != nil {
						return err
					}
					if len(decision.Parallel) == 0 && p.backendHoldCache != nil {
						p.backendHoldCache[backendCacheKey] = cachedBackendHold{
							reason: decision.Reason,
							cause:  decision.BackendHoldCause,
							mover:  decision.BackendHoldMover,
						}
					}
				}
				if needCheckRepeatDigest {
					if cause, refErr := checkHoldRepeatDigest(r, item.ItemID, work.Candidate.HeadSHA); refErr != nil {
						decision.Action = drainmodel.ActionHold
						decision.RunRequest = nil
						if cause == conflictOwnerHoldCause {
							// Preserve the repeat condition as a typed drain-handled settlement hold.
							decision.Reason = runhistory.ReasonSettleFailed
						} else {
							decision.Reason = runhistory.ReasonSettleFailed + ": " + refErr.Error()
						}
					}
				}
				return nil
			}); err != nil {
				return nil, nil, err
			}
		}
		if def.Completes != "landing" && decision.RunRequest != nil && decision.RunRequest.WorkingDir == stager.WorktreeDir {
			request := *decision.RunRequest
			request.WorkingDir = stager.PlainDir
			decision.RunRequest = &request
		}
		if decision.Inputs == nil && decision.RunRequest != nil && (decision.Action == drainmodel.ActionDispatch || decision.Action == drainmodel.ActionRetry) {
			decision.DispatchBuild = buildHash
		}
		if p.captureStart != nil {
			if err := p.captureStart(item, decision); err != nil {
				return nil, nil, err
			}
			continue
		}
		if decision.Action == drainmodel.ActionHold && decision.RetryID != "" && holdlifecycle.ClassifyFaultState(decision.Reason) == holdlifecycle.StateRetryRefused {
			res, err := holdlifecycle.Step(context.Background(), holdlifecycle.StateUnheld, holdlifecycle.EventEvaluatePlan, holdlifecycle.EvaluatePlanInput{
				ItemID: decision.ItemID, HasRetry: true, RetryID: decision.RetryID,
				SupersedesRunID: decision.SupersedesRunID, RetryRefusal: decision.Reason,
			}, holdlifecycle.DefaultHandlers{})
			if err != nil {
				return nil, nil, fmt.Errorf("planning %s: evaluating refused retry: %w", decision.ItemID, err)
			}
			out := res.Output.(holdlifecycle.EvaluatePlanOutput)
			decision.Action, decision.Reason = out.Action, out.Reason
		}
		if decision.Action == drainmodel.ActionDispatch || decision.Action == drainmodel.ActionRetry {
			if err := CheckDecisionSeatFit(policy, decision, item.Allowed); err != nil {
				decision = Decision{ItemID: item.ItemID, Action: drainmodel.ActionHold, Reason: drainmodel.ReasonSeatContract + ": " + err.Error(), From: decision.From, Attempt: decision.Attempt}
				identifyDecision(&decision)
			}
		}

		disjoint.note(idx, &decision)
		env, err := decisionEnvelope(decision, at)
		if err != nil {
			return nil, nil, err
		}
		if tick.ObserveRefusedRetryVersion != nil && decision.RetryRequestedAt != 0 {
			tick.ObserveRefusedRetryVersion(env.ID, decision.RetryRequestedAt)
		}
		emitPlanCandidate(ctx, decision)
		decisions = append(decisions, env)
		decided = append(decided, idx)
		if decision.Action == drainmodel.ActionDispatch || decision.Action == drainmodel.ActionRetry {
			claimed[decision.LaneID] = decision.ItemID
		} else if reserved := p.pausedReserved[item.ItemID]; reserved != "" && (decision.Action == runhistory.ActionSettle || decision.Action == runhistory.ActionJudge) {
			claimed[reserved] = item.ItemID
		}
	}
	return disjoint.inQueueOrder(decisions, decided), claimed, nil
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

// priorConflictDesignEndedOnTrunk reports a conflict-design answer that must be
// restaged on current trunk after its latest design run hit an OBSTACLE: trunk.
// The original worker run is deliberately excluded: its ending describes the
// conflict being answered, not the answer run's stale-base obstacle.
func priorConflictDesignEndedOnTrunk(p *Planner, itemID string, c *item.Conflict, returned *ReturnedEnding) bool {
	if c == nil {
		return false
	}
	latest := p.Latest[itemID]
	if latest == "" || latest == c.RunID {
		return false
	}
	trunkObstacle := func(cause, detail string) bool {
		return cause == runhistory.RefusalNoOp && strings.Contains(detail, "OBSTACLE: trunk")
	}
	if returned != nil && (returned.RunID == "" || returned.RunID == latest) && trunkObstacle(returned.Cause, returned.Detail) {
		return true
	}
	if ending := p.History.Endings[latest]; trunkObstacle(ending.Step, ending.Detail) {
		return true
	}
	return p.History.ObstacleEndings[latest].Kind == "trunk"
}

type preloadedWorkflow struct {
	w        *flowgraph.Workflow
	selected string
	source   string
	err      error
}

type passPreloaded struct {
	pilotPressure    pilotfaults.PilotPressure
	pilotRungs       map[string]PilotRung
	dispatchStop     *unrelatedstop.Stop
	known            map[string]bool
	iceboxDocs       map[string]docintake.IceboxEntry
	iceboxSchema     docintake.VersionSchema
	iceboxHolds      map[string]string
	diagState        diagnosis.State
	diagBaseTip      string
	seatExplicit     map[string]bool
	filedBy          map[string]string
	workflows        map[string]preloadedWorkflow
	commandNodeHolds map[string]CommandNodeHold

	ownerPublicationHolds map[string]bool
}

type cachedBackendHold struct {
	reason string
	cause  string
	mover  string
}

type planner = Planner

type Planner struct {
	depgraphEvalCache map[string]depgraph.Result
	backendHoldCache  map[string]cachedBackendHold
	// diagBaseTip and diagBuildHash are the trunk tip and build the lane's diagnosis
	// inputs hash is computed from (set by planItems).
	diagBaseTip, diagBuildHash string
	// dispatchStop is the stop in force when two unrelated items are held by one failure
	// (internal/unrelatedstop); nil when dispatch is open.
	dispatchStop *unrelatedstop.Stop
	// items is every item row of this tick, for reading one design's companion tasks.
	Items         []ItemRow
	ClassifyCheck func(checkresult.Observation) checkresult.Result
	// Shadow evaluation shares routing without consuming lanes, desks or forks.
	captureStart            func(ItemRow, Decision) error
	WorkerLanes             map[string]string
	RetryLaneWait           map[string]bool // only populated for why, in the final planning round
	MaskedWorkers           map[string]Decision
	Definition              *definition.Definition
	charterSyncError        string
	milestoneCutoff         *heavy.MilestoneCutoff
	milestoneCutoffAdmitted map[string]bool
	dispatchScopeActive     bool
	dispatchIntakeSources   map[string]bool
	admittedByDispatchScope map[string]bool
	dispatchPilot           bool
	// An open review batch holds new build dispatches for its document; workers
	// already running settle normally, without being interrupted by intake.
	commentHolds   map[string]string
	needsHelpReady map[string]bool
	DocumentRoot   string
	Attempts       map[string]int
	LandedAttempts map[string]int
	// SplitCallAttempts records design split-call ordinals that do not represent a build attempt.
	SplitCallAttempts map[string]map[int]bool
	// nodeCounts is each item's highest attempt backed by a node run, which an operator retry reuses.
	nodeCounts map[string]int
	// requests holds the ids of filed requests, which have no item block.
	requests map[string]bool
	Shut     map[string]bool
	// quotaShut leaves out backends closed by an infrastructure ending: a retry
	// the owner authorized is the one dispatch that may go to one.
	quotaShut               map[string]bool
	reopenSlots             map[string]int
	infrastructureClosed    map[string]policyPkg.BackendOutcome
	Conflicts               map[string]item.Conflict
	rebaseConflictObjectors map[string]bool
	splitCalls              map[string]item.SplitCall
	NoSplitCalls            map[string]item.SplitCall
	amendedSplitCalls       map[string]amendment.AmendedSplitCall
	rewriteCalls            map[string]item.RewriteCall
	answeredRewriteRuns     map[string]bool
	FilingReads             map[string]item.FilingRead
	FiledRequests           map[string]bool
	FiledRequestWords       map[string]string
	WorkflowHasPlan         map[string]bool
	pendingLeftUndone       map[string][]item.LeftUndoneEntry
	repeatedUnfixed         map[string]VerifyRepeatedUnfixed
	breakerTriages          map[string]BreakerTriage
	breakerInvalid          map[string][]BreakerInvalid
	circuitBreakers         map[string]runhistory.CircuitBreakerState
	auxiliaryAttempts       map[string]map[string]int
	splitStatements         map[string]item.SplitStatement
	SplitParts              map[string]item.SplitPartMembership
	inputs                  map[string]*runhistory.RunInputs
	InputDecisions          map[string]Decision
	InputDecisionsLoaded    map[string]bool
	InputDecisionReader     *store.Reader
	readTx                  func(func(*store.Reader) error) error
	Works                   map[string]*PendingWork
	DesignHistory           map[string]*PendingWork
	Tick                    Pass
	Policy                  *policyPkg.Policy
	Held                    map[string]bool
	// unlaunchedLanes are held lanes whose lease is an unlaunched stage-failed claim; they
	// occupy no pool berth (see documentDeskCount).
	unlaunchedLanes map[string]bool
	deskOwners      map[string]string
	ItemStates      map[string]string
	itemFindings    map[string]bool
	History         runHistory
	Priors          map[string][]policyPkg.PriorRun
	// retries is each item's latest operator authorization, keyed by item; classes is
	// every prior run's attempt class, keyed by run id; latest is each item's latest
	// terminal run id. Together they let decide answer "is this authorization's run one
	// the harness refused?" from the record rather than from the claim alone.
	Retries           map[string]runhistory.RetryRow
	RetryFromNodes    map[string]map[string]runhistory.RetryFromNodePayload
	Classes           map[string]policyPkg.AttemptClass
	Latest            map[string]string
	LatestFinished    map[string]string
	recoveryGrants    map[string]runhistory.RunRecoveryGrant
	ObstacleHolds     map[string]obstacles.Hold
	releasedObstacles map[string]string
	// conditionWaits is every active outside condition wait, by item. An item with an entry
	// is held before it is offered a lane or a backend (conditionhold.Held).
	conditionWaits   map[string][]item.ConditionWait
	conditionMeta    map[string]conditionhold.ConditionMeta
	conditionConfigs map[string]settings.Condition
	// questions answers what each item's design document still asks. It is the planner's
	// only read outside the store, and it is nil-safe: a nil source answers "unknown".
	Questions             docintake.QuestionSource
	At                    time.Time
	Dispatched            int
	Assigned              map[string]bool
	RunningAgentLimit     int
	exclusiveByID         map[string]bool
	activeExclusiveList   []ExclusiveBlocker
	exclusiveBusyList     []ExclusiveBlocker
	exclusiveBarrier      string
	ActiveOrdinaryAgents  map[string]string
	ActiveExpressAgents   map[string]string
	activeJudgeAgents     map[string]string
	mechanicMaxConcurrent int
	activeMechanicAgents  map[string]string
	backendCaps           map[string]int
	seatCaps              map[string]int
	workCaps              map[string]int
	activeByBackend       map[string]int
	activeBySeat          map[string]int
	activeRuns            map[string]ActiveRun
	runRecoveryErr        error
	lastCapHold           string
	lastCapDeferred       string
	// lastCapReason names which cap produced lastCapHold: backend-capped or seat-capped.
	// Empty means a lane or pool count held the claim, so agent-limit applies.
	lastCapReason       string
	plannedNewWorktrees int
	pausedBlocked       map[string]bool
	pausedReserved      map[string]string
	// laneShort records that some item asked this plan for a free lane and got none.
	LaneShort bool
	// forks includes live leases and unfinished examinations, then adds this plan's
	// own dispatches. Disjoint item fences can still deliver one patch branch.
	forks               []plannedFork
	ignoredCycleHolders map[string]map[string]bool
	cycleWinnerReason   map[string]string
	// livePaths maps each repository file to the item holding it (committed candidate
	// diff, conflict repair or a dispatch this plan made); ownPaths is each item's own set.
	LivePaths pathclaims.Live
	// committedBase marks the items whose Source 1 claim is a committed diff, which
	// replaces their declared write_paths claim.
	committedBase map[string]bool
	OwnPaths      map[string][]string
	// root is the repository the claims were read from.
	Root     string
	unproved map[string]string
	// liveFailed holds the items whose live-run failure is still being repaired: an
	// in-flight dependent waits before landing on them (ReasonUpstreamLiveFailed).
	liveFailed map[string]bool
	// Independent blocked waits take precedence over conflict routing and new launches.
	waits        map[string]item.WaitingOn
	IceboxDocs   map[string]docintake.IceboxEntry
	iceboxSchema docintake.VersionSchema
	activeFixers []activeFixerClaim
}

type activeFixerClaim struct {
	itemID   string
	packages []string
	allowed  []string
}

func (p *planner) designDocumentHolds(items []ItemRow, root string, def definition.Definition) map[string]Decision {
	out := map[string]Decision{}
	for _, it := range items {
		lc := lifecycleFor(def, it.Kind)
		if !isDesignItemRow(it) || lc.IsFinished(it.State) {
			continue
		}
		if len(p.IceboxDocs) > 0 && docintake.HoldEnabled(def, docintake.ReasonIcebox) {
			var iceboxReason string
			_ = p.withReader(func(r *store.Reader) error {
				var err error
				iceboxReason, err = docintake.CheckIceboxHold(r, it.ItemID, it.State, it.DesignDoc, root, lc.Ready, true, p.IceboxDocs, p.iceboxSchema)
				return err
			})
			if iceboxReason != "" {
				out[it.ItemID] = Decision{ItemID: it.ItemID, Action: drainmodel.ActionHold, Reason: iceboxReason, From: "held"}
				continue
			}
		}
		if it.State == lc.Ready {
			qs := p.questionState(it)
			if isQuestionHoldReason(qs.Reason) || qs.Reason == drainmodel.ReasonQuestionsUnknown || qs.Reason == drainmodel.ReasonWaitsOnPieces {
				out[it.ItemID] = Decision{ItemID: it.ItemID, Action: drainmodel.ActionHold, Reason: qs.Reason, QuestionID: qs.questionID, QuestionRefs: qs.questionRefs, DeferredBy: qs.deferredBy, From: "held"}
			}
		}
	}
	return out
}

// firstBackend is the policy's first backend for the item.
func (p *planner) firstBackend(row ItemRow) string {
	return p.Policy.FirstBackend(row.ItemID, row.Seat)
}

// plannedFork is one dispatched item and the fork whose patch branch it delivers, when it
// delivers one.
type plannedFork = PlannedFork

type PlannedFork struct {
	ItemID string
	Fork   string
	Live   bool
}

// A planned hold can describe the next action rather than the current worker.
// Preserve these decisions for Why even when an independent wait masks them.
func mayMaskPendingWorker(d Decision) bool {
	if d.Reason == drainmodel.ReasonRunLive {
		return true
	}
	return (d.Reason == drainmodel.ReasonNoLane || drainmodel.IsAgentCapacityReason(d.Reason)) && d.From == "running" && d.WorkflowRestart && evaluatorNode(d)
}

func (p *planner) namedWaitDecision(id string, wait item.WaitingOn) Decision {
	return namedWaitHold(p.rules(), p.ObstacleHolds[id], id, wait, p.nextAttempt(id))
}

func namedWaitHold(def definition.Definition, hold obstacles.Hold, id string, wait item.WaitingOn, attempt int) Decision {
	d := Decision{ItemID: id, Action: drainmodel.ActionHold, Reason: drainmodel.ReasonBlocked, From: "held", Attempt: attempt}
	if hold.Mover == wait.Waiter && hold.Reason == wait.Reason && docintake.HoldEnabled(def, hold.ReasonCode()) {
		d.Reason = hold.ReasonCode()
	} else if dep, ok := strings.CutPrefix(wait.Waiter, "item:"); ok && def.Completes == "landing" {
		// Keep the specialized repair holds and their existing release/reporting rules.
		if drainmodel.IsTrunkFixer(dep) {
			d.Reason, d.DeferredBy = drainmodel.ReasonTrunkBroken, dep
		} else if drainmodel.IsDefectItem(dep) {
			d.Reason, d.DeferredBy = drainmodel.ReasonToolingDefect, dep
		} else if testFixHeldWait(wait) || outsidework.SurfacedBlockerHeldWait(wait) {
			d.Reason, d.DeferredBy = drainmodel.ReasonBlocked, dep
		}
	}
	identifyDecision(&d)
	return d
}

func amendedDesignDonor(call item.SplitCall) *item.SplitDonor {
	return &item.SplitDonor{RunID: call.RunID, Ref: call.DonorRef, SHA: call.DonorSHA, BaseSHA: call.BaseSHA}
}

func resolveSplitCallReuseAttempt(r *store.Reader, itemID, callRunID string, fallbackAttempt, nextAttempt int, w *flowgraph.Workflow, resumeNode int) (int, bool, error) {
	callAttempt := fallbackAttempt
	var found int
	err := r.QueryRow(`SELECT attempt FROM node_runs WHERE item_id=? AND run_id=? LIMIT 1`, itemID, callRunID).Scan(&found)
	if err == nil && found > 0 {
		callAttempt = found
	} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, false, err
	}
	inputsOK, err := flowgraph.StageRequiredInputsPresent(r, itemID, callAttempt, nextAttempt, w, resumeNode)
	if err != nil {
		return 0, false, err
	}
	return callAttempt, inputsOK, nil
}

func amendedSplitDonor(call item.SplitCall, workBase string, w *flowgraph.Workflow) (*item.SplitDonor, int, bool) {
	baseSHA := call.BaseSHA
	if baseSHA == "" {
		baseSHA = workBase
	}
	if w == nil || call.DonorSHA == "" || baseSHA == "" {
		return nil, 0, false
	}
	slot := flowgraph.EvaluatorSlot(w)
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
	mem, isPart := p.SplitParts[itemID]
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
func (p *planner) heldBehindMilestoneCutoff(item ItemRow) string {
	return milestoneCutoffHold(p.milestoneCutoff, item, p.milestoneCutoffAdmitted[item.ItemID])
}

// pendingCutoffHold is the cutoff hold the pass's pending decisions use for item, decided from
// the cutoff and membership this pass already loaded, so they read no store state per item.
func (p *planner) pendingCutoffHold(item ItemRow) *string {
	hold := heldBehindCutoffSnapshot(p.milestoneCutoff, p.milestoneCutoffAdmitted, item)
	return &hold
}

// MilestoneAdmittedSet returns the shared milestone membership and graph-admission fixed point.
func MilestoneAdmittedSet(r *store.Reader, cutoff *heavy.MilestoneCutoff) (map[string]bool, error) {
	admitted, err := readiness.MilestoneAdmittedSet(r, cutoff)
	if err != nil {
		return nil, storelog.ReadFailure(err)
	}
	return admitted, nil
}

// MilestoneCutoffHold answers the hold reason for an item that may not run past cutoff, or
// "" when it may. The decision is cutoffadmission.Decide, the one predicate every reader of a
// cutoff calls. A milestone item's membership is not known here, so it counts as outside;
// callers that know it (the planner) use milestoneCutoffHold directly.
func MilestoneCutoffHold(cutoff *heavy.MilestoneCutoff, item ItemRow) string {
	return milestoneCutoffHold(cutoff, item, false)
}

// MilestoneCutoffHoldWithMembership is MilestoneCutoffHold for a caller that has already
// decided the item's milestone membership (member is true when the item is inside the
// milestone cutoff's membership).
func MilestoneCutoffHoldWithMembership(cutoff *heavy.MilestoneCutoff, item ItemRow, member bool) string {
	return milestoneCutoffHold(cutoff, item, member)
}

func milestoneCutoffHold(cutoff *heavy.MilestoneCutoff, item ItemRow, admitted bool) string {
	v := cutoffadmission.Decide(cutoff, cutoffadmission.Subject{
		ItemID:       item.ItemID,
		IntakeSource: item.IntakeSource,
		RepairKind:   item.RepairKind,
		Express:      item.Express,
		Rank:         item.Rank,
	}, admitted)
	if !v.Held {
		return ""
	}
	reason := drainmodel.ReasonHeldBehindMilestoneCutoff + " " + cutoff.Target
	if v.Missing != "" {
		reason += " (" + v.Missing + ")"
	}
	return reason
}

// HeldBehindMilestoneCutoffByID evaluates the stored milestone cutoff for one item with the same
// predicate as the planner. It is the dispatch gate for pending continuations, which bypass
// fresh planning (and so survive a loop restart unchecked) unless this is consulted.
func HeldBehindMilestoneCutoffByID(r *store.Reader, itemID string) (string, error) {
	if r == nil || itemID == "" {
		return "", nil
	}
	var state heavy.CutoffState
	if err := heavy.ReadCutoffFromReader(r, &state); err != nil {
		return "", storelog.ReadFailure(err)
	}
	if state.Cutoff == nil || state.Cutoff.Rank == "" {
		return "", nil
	}
	items, err := readItemFacts(r, "WHERE item_id = ? ", itemID)
	if err != nil {
		return "", err
	}
	admitted, err := MilestoneAdmittedSet(r, state.Cutoff)
	if err != nil {
		return "", err
	}
	for _, it := range items {
		if it.ItemID == itemID {
			return heldBehindCutoffSnapshot(state.Cutoff, admitted, it), nil
		}
	}
	return "", nil
}

// heldBehindCutoffSnapshot is the hold HeldBehindMilestoneCutoffByID answers for item, given the
// cutoff and the membership already loaded: an admitted item, or any item with no cutoff, is
// not held.
func heldBehindCutoffSnapshot(cutoff *heavy.MilestoneCutoff, admitted map[string]bool, item ItemRow) string {
	if cutoff == nil || cutoff.Rank == "" || admitted[item.ItemID] {
		return ""
	}
	return MilestoneCutoffHold(cutoff, item)
}

// BelowMilestoneCutoffIDs returns the IDs of the items the active milestone cutoff holds behind it,
// by the same predicate the planner uses. active is false when no cutoff is set. Membership is
// decided here, not by the hold reason the planner reports, so the why summary and the
// cutoff-stalled telemetry split items the same way.
func BelowMilestoneCutoffIDs(r *store.Reader) (below map[string]bool, active bool, err error) {
	var state heavy.CutoffState
	if err := heavy.ReadCutoffFromReader(r, &state); err != nil {
		return nil, false, storelog.ReadFailure(err)
	}
	if state.Cutoff == nil || state.Cutoff.Rank == "" {
		return nil, false, nil
	}
	items, err := readItemFacts(r, "")
	if err != nil {
		return nil, false, err
	}
	admitted, err := MilestoneAdmittedSet(r, state.Cutoff)
	if err != nil {
		return nil, false, err
	}
	below = map[string]bool{}
	for _, it := range items {
		if !admitted[it.ItemID] && MilestoneCutoffHold(state.Cutoff, it) != "" {
			below[it.ItemID] = true
		}
	}
	return below, true, nil
}

func effectiveItemIntakeSource(item ItemRow) string {
	if item.IntakeSource != "" {
		return item.IntakeSource
	}
	switch {
	case desk.ItemIsComment(item.ItemID):
		return definition.IntakeSourceComment
	case strings.HasPrefix(item.ItemID, "item-idea-"):
		return definition.IntakeSourceIdea
	case strings.HasPrefix(item.ItemID, "item-request-"):
		return definition.IntakeSourceRequest
	case strings.HasPrefix(item.ItemID, "doc-triage-"):
		return definition.IntakeSourceDocTriage
	case strings.HasPrefix(item.ItemID, "item-design-"):
		return definition.IntakeSourceSyncDesign
	case triage.IsGeneratedRepair(item.ItemID) || strings.HasPrefix(item.ItemID, "fixer-") || strings.HasPrefix(item.ItemID, drainmodel.DefectItemPrefix):
		return definition.IntakeSourceGenerated
	case item.DesignDoc != "":
		return definition.IntakeSourceSyncPlan
	default:
		return ""
	}
}

func isMandatoryDispatchScopeRepair(it ItemRow) bool {
	return it.TrunkRepair || drainmodel.IsTrunkFixer(it.ItemID)
}

func isSafetyRepairItem(it ItemRow) bool {
	if it.TrunkRepair {
		return true
	}
	if drainmodel.IsSlowCheckItem(it.ItemID) || drainmodel.IsHeavyRepairItem(it.ItemID) {
		return false
	}
	return drainmodel.IsTrunkFixer(it.ItemID) ||
		drainmodel.IsDefectItem(it.ItemID) ||
		drainmodel.IsFlakyRepairItem(it.ItemID) ||
		drainmodel.IsRemoteSyncItem(it.ItemID) ||
		drainmodel.IsReleaseStabilizationItem(it.ItemID)
}

func readFollowupTargets(r *store.Reader) (map[string][]string, error) {
	hasFollowups, err := runhistory.TableExists(r, "item_followups")
	if err != nil {
		return nil, storelog.ReadFailure(err)
	}
	if !hasFollowups {
		return nil, nil
	}
	rows, err := r.Query(`SELECT source_item_id, target_item_id FROM item_followups WHERE target_item_id IS NOT NULL AND target_item_id != '' ORDER BY source_item_id, target_item_id`)
	if err != nil {
		return nil, storelog.ReadFailure(err)
	}
	defer rows.Close()
	out := make(map[string][]string)
	for rows.Next() {
		var srcID, targetID string
		if err := rows.Scan(&srcID, &targetID); err != nil {
			return nil, storelog.ReadFailure(err)
		}
		out[srcID] = append(out[srcID], targetID)
	}
	if err := rows.Err(); err != nil {
		return nil, storelog.ReadFailure(err)
	}
	return out, nil
}

func computeDispatchScopeAdmitted(
	def definition.Definition,
	items []ItemRow,
	states map[string]string,
	scopeActive bool,
	dispatchScopeSet map[string]bool,
	roadmapSet map[string]bool,
	unpausedSet map[string]bool,
	rules runtimeconfig.ResolvedDispatchScopeRules,
	edges map[string][]itemEdge,
	splitParts map[string]item.SplitPartMembership,
	followups map[string][]string,
) map[string]bool {
	if !scopeActive {
		return nil
	}
	admitted := make(map[string]bool)
	var queue []string
	admit := func(id string) {
		if id == "" || admitted[id] {
			return
		}
		state, ok := states[id]
		if !ok || docintake.FinishedState(def, state) {
			return
		}
		admitted[id] = true
		queue = append(queue, id)
	}

	splitChildren := make(map[string][]string)
	for childID, membership := range splitParts {
		splitChildren[membership.ParentID] = append(splitChildren[membership.ParentID], childID)
	}
	syncPlanByDesignDoc := make(map[string][]string)
	byID := make(map[string]ItemRow, len(items))
	for _, it := range items {
		byID[it.ItemID] = it
		if effectiveItemIntakeSource(it) == definition.IntakeSourceSyncPlan && it.DesignDoc != "" {
			key := filepath.ToSlash(filepath.Clean(it.DesignDoc))
			syncPlanByDesignDoc[key] = append(syncPlanByDesignDoc[key], it.ItemID)
		}
	}

	for _, it := range items {
		if docintake.FinishedState(def, it.State) {
			if unpausedSet[it.ItemID] && rules.Followups && it.DesignDoc != "" && (effectiveItemIntakeSource(it) == definition.IntakeSourceSyncDesign || strings.HasPrefix(it.ItemID, "item-design-")) {
				for _, childID := range syncPlanByDesignDoc[filepath.ToSlash(filepath.Clean(it.DesignDoc))] {
					admit(childID)
				}
			}
			continue
		}
		if unpausedSet[it.ItemID] {
			admit(it.ItemID)
			continue
		}
		if roadmapSet[it.RoadmapFile] {
			admit(it.ItemID)
			continue
		}
		// A scoped pool must not park the repair work that can unblock itself or
		// restore trunk. These are emergency admissions, not optional pool rules.
		if isMandatoryDispatchScopeRepair(it) {
			admit(it.ItemID)
			continue
		}
		if rules.SafetyRepairs && isSafetyRepairItem(it) {
			admit(it.ItemID)
			continue
		}
		// An item of a roadmap outside an active focus is never seeded by its intake source,
		// even when that source is in the sources list: the focus pauses other roadmaps.
		otherRoadmap := len(roadmapSet) > 0 && it.RoadmapFile != "" && !roadmapSet[it.RoadmapFile]
		if src := effectiveItemIntakeSource(it); src != "" && dispatchScopeSet[src] && !otherRoadmap {
			admit(it.ItemID)
		}
	}

	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]

		if rules.UpstreamDeps {
			for _, edge := range edges[cur] {
				if edge.Kind == "" || edge.Kind == item.EdgeKindBlockedBy || edge.Kind == item.EdgeKindAfter {
					admit(edge.Target)
				}
			}
		}
		if rules.SplitChildren {
			for _, childID := range splitChildren[cur] {
				admit(childID)
			}
		}
		if rules.Followups {
			for _, targetID := range followups[cur] {
				admit(targetID)
			}
			if curItem, ok := byID[cur]; ok && curItem.DesignDoc != "" && (effectiveItemIntakeSource(curItem) == definition.IntakeSourceSyncDesign || strings.HasPrefix(cur, "item-design-")) {
				for _, childID := range syncPlanByDesignDoc[filepath.ToSlash(filepath.Clean(curItem.DesignDoc))] {
					admit(childID)
				}
			}
		}
	}
	return admitted
}

// dispatchRoadmapSet indexes the roadmap paths of an active dispatch_roadmap_focus; nil when
// no focus is set, so no item is admitted by the focus.
func dispatchScopeHoldReason(item ItemRow) string {
	src := effectiveItemIntakeSource(item)
	if src == "" {
		return drainmodel.ReasonIntakeSourcePaused
	}
	return drainmodel.ReasonIntakeSourcePaused + ": " + src
}

// HeldByDispatchScope evaluates the active dispatch_intake_sources filter (and any
// manual per-item unpauses) for a single item inside an open read transaction.
func HeldByDispatchScope(r *store.Reader, itemID string) (string, error) {
	if r == nil || itemID == "" {
		return "", nil
	}
	pilot, err := runtimeconfig.ReadDispatchPilotFromReader(r)
	if err != nil {
		return "", storelog.ReadFailure(err)
	}
	if pilot != nil {
		reason, err := pilotDispatchHold(r, pilot, itemID)
		if err != nil {
			return "", storelog.ReadFailure(err)
		}
		return reason, nil
	}
	storedSources, sourcesSet, err := runtimeconfig.ReadDispatchIntakeSourcesPresenceFromReader(r)
	if err != nil {
		return "", storelog.ReadFailure(err)
	}
	dispatchRoadmaps, err := runtimeconfig.ReadDispatchRoadmapFocusFromReader(r)
	if err != nil {
		return "", storelog.ReadFailure(err)
	}
	dispatchRoadmapLinks, err := item.ReadRoadmapLinks(r)
	if err != nil {
		return "", storelog.ReadFailure(err)
	}
	storedRules, err := runtimeconfig.ReadDispatchScopeRulesFromReader(r)
	if err != nil {
		return "", storelog.ReadFailure(err)
	}
	scopeActive, dispatchSources, rules := runtimeconfig.EffectiveDispatchScope(storedSources, sourcesSet, dispatchRoadmaps, storedRules, nil)
	if !scopeActive {
		return "", nil
	}
	dispatchUnpaused, err := runtimeconfig.ReadDispatchScopeUnpausedFromReader(r)
	if err != nil {
		return "", storelog.ReadFailure(err)
	}
	declared, err := definition.ForReader(r)
	if err != nil {
		return "", storelog.ReadFailure(err)
	}
	def := declared.Parsed
	items, err := readItemFacts(r, "")
	if err != nil {
		return "", err
	}
	states := make(map[string]string, len(items))
	openItemIDs := make([]string, 0, len(items))
	var target ItemRow
	found := false
	for _, it := range items {
		states[it.ItemID] = it.State
		openItemIDs = append(openItemIDs, it.ItemID)
		if it.ItemID == itemID {
			target = it
			found = true
		}
	}
	if !found {
		return "", nil
	}
	if lc := lifecycleFor(def, target.Kind); lc.IsFinished(target.State) {
		return "", nil
	}
	edges, err := ReadEdges(r)
	if err != nil {
		return "", err
	}
	splits, err := item.ReadSplitsForItems(r, openItemIDs)
	if err != nil {
		return "", storelog.ReadFailure(err)
	}
	splitParts := item.SplitPartIndex(splits)
	followups, err := readFollowupTargets(r)
	if err != nil {
		return "", err
	}
	dispatchScopeSet := make(map[string]bool, len(dispatchSources))
	for _, src := range dispatchSources {
		dispatchScopeSet[src] = true
	}
	var unpausedSet map[string]bool
	if len(dispatchUnpaused) > 0 {
		unpausedSet = make(map[string]bool, len(dispatchUnpaused))
		for _, id := range dispatchUnpaused {
			unpausedSet[id] = true
		}
	}
	admitted := computeDispatchScopeAdmitted(def, items, states, scopeActive, dispatchScopeSet, ExpandDispatchRoadmapSet(dispatchRoadmaps, dispatchRoadmapLinks), unpausedSet, rules, edges, splitParts, followups)
	if admitted[itemID] {
		return "", nil
	}
	return dispatchScopeHoldReason(target), nil
}

func (p *planner) heldByDispatchScope(item ItemRow) string {
	if !p.dispatchScopeActive {
		return ""
	}
	if p.admittedByDispatchScope[item.ItemID] {
		return ""
	}
	if p.dispatchPilot {
		return pilotScopeHold
	}
	return dispatchScopeHoldReason(item)
}

func (p *planner) notDue(item ItemRow) bool {
	return item.DueAt != nil && *item.DueAt > p.At.UnixMilli()
}

func (p *planner) circuitBreakerTripped(item ItemRow) bool {
	cb, ok := p.circuitBreakers[item.ItemID]
	if !ok {
		return false
	}
	if cb.Tripped {
		return true
	}
	return cb.AttemptEscalationPending && convergingBuilderSeat(p.Policy, "build", cb) == ""
}

func (p *planner) circuitBreakerReason(itemID string) string {
	cb := p.circuitBreakers[itemID]
	if cb.Tripped {
		return cb.Reason()
	}
	return cb.AttemptCeilingReason()
}

const AuxiliaryAttemptKind = "drain.auxiliary-attempt"

// AuxiliaryFailureCount returns failures since the latest explicit retry for one
// stable auxiliary fingerprint. Amendment/call identity changes the fingerprint.
func (p *planner) AuxiliaryFailureCount(itemID, family, fingerprint, outcome string) int {
	return p.auxiliaryAttempts[itemID][family+"\x00"+fingerprint+"\x00"+outcome]
}

func (p *planner) AuxiliaryCapReached(itemID, family, fingerprint, outcome string, ceiling int) bool {
	return ceiling > 0 && p.AuxiliaryFailureCount(itemID, family, fingerprint, outcome) >= ceiling
}

func readAuxiliaryAttemptCounts(r *store.Reader, itemIDs []string) (map[string]map[string]int, error) {
	out := make(map[string]map[string]int, len(itemIDs))
	if len(itemIDs) == 0 {
		return out, nil
	}
	want := make(map[string]bool, len(itemIDs))
	for _, id := range itemIDs {
		want[id] = true
		out[id] = map[string]int{}
	}
	const chunk = 400
	for start := 0; start < len(itemIDs); start += chunk {
		end := min(start+chunk, len(itemIDs))
		batch := itemIDs[start:end]
		args := make([]any, 0, len(batch)+2)
		args = append(args, AuxiliaryAttemptKind)
		for _, id := range batch {
			args = append(args, id)
		}
		args = append(args, runhistory.RunRecoveryGrantKind)
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		rows, err := r.Query(`SELECT e.object_id, e.payload FROM events e
 WHERE e.kind=? AND e.object_id IN (`+placeholders+`) AND json_valid(e.payload)
 AND e.seq > COALESCE((SELECT MAX(reset.seq) FROM events reset
   WHERE reset.object_type='item' AND reset.object_id=e.object_id
     AND (reset.kind IN ('drain.retry', ?) OR (reset.kind='drain.retry.design'
       AND COALESCE(json_extract(reset.payload,'$.requested_by'),'')<>'design'))),0)
 ORDER BY e.seq`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var itemID, raw string
			if err := rows.Scan(&itemID, &raw); err != nil {
				rows.Close()
				return nil, err
			}
			if !want[itemID] {
				continue
			}
			var a struct {
				Family      string `json:"family"`
				Fingerprint string `json:"fingerprint"`
				Outcome     string `json:"outcome"`
			}
			if err := json.Unmarshal([]byte(raw), &a); err != nil {
				rows.Close()
				return nil, err
			}
			out[itemID][a.Family+"\x00"+a.Fingerprint+"\x00"+a.Outcome]++
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return out, nil
}

func (p *planner) decide(item ItemRow, edges []itemEdge) Decision {
	lc := lifecycleFor(p.rules(), item.Kind)
	decision := Decision{ItemID: item.ItemID, Kind: item.Kind, IntakeSource: item.IntakeSource, Seat: item.Seat}
	if item.State == lc.Ready && p.notDue(item) {
		due := *item.DueAt
		decision.Action = drainmodel.ActionHold
		decision.Reason = drainmodel.ReasonNotDue
		decision.DueAt = &due
		decision.From = "held"
		decision.Attempt = p.nextAttempt(item.ItemID)
		return decision
	}
	if !lc.IsFinished(item.State) {
		if scopeHold := p.heldByDispatchScope(item); scopeHold != "" {
			decision.Action = drainmodel.ActionHold
			decision.Reason = scopeHold
			decision.From = "held"
			decision.Attempt = p.nextAttempt(item.ItemID)
			return decision
		}
	}
	conflict, hasConflict := p.Conflicts[item.ItemID]
	// An explicit owner disposition (apply/state) can release a blocked item.
	// Historical conflicts do not undo that act or hold terminal items.
	if !p.lands() || (item.State != lc.Blocked && conflict.Status != "answered" && conflict.Status != "question") || (conflict.Status == "question" && item.State != lc.Ready && item.State != lc.Blocked) {
		hasConflict = false
	}
	if hasConflict && conflict.Status != "closed" && conflict.Status != "answered" {
		if p.retryFor(item.ItemID) == nil && p.circuitBreakerTripped(item) {
			if brief := p.BreakerRetryBrief(item.ItemID); brief != "" && conflict.Status == "raised" && conflict.WaitingOn == "design" {
				decision := p.conflictDecision(item, conflict)
				decision.BreakerRetryBrief = brief
				return decision
			}
			decision := p.BreakerTriageDecision(item, p.circuitBreakerReason(item.ItemID), false)
			if !decision.BreakerTriage {
				decision.ConflictID, decision.BlockConflict = conflict.ConflictID, &conflict
			}
			return decision
		}
		// A raised conflict the design seat would answer waits behind an unlanded
		// blocked_by dependency: dispatching conflict-answer then only spins.
		if conflict.Status == "raised" && conflict.WaitingOn != "owner" && conflict.WaitingOn != "whale" && p.dependencyBlocked(edges) {
			decision.Action, decision.Reason, decision.From = drainmodel.ActionHold, drainmodel.ReasonBlocked, "held"
			decision.Attempt = p.nextAttempt(item.ItemID)
			return decision
		}
		if conflict.Status != "question" && len(p.conditionWaits[item.ItemID]) > 0 {
			decision.Action, decision.Reason, decision.From = drainmodel.ActionHold, p.conditionHoldReason(item.ItemID), "held"
			decision.Attempt = p.nextAttempt(item.ItemID)
			decision.ConflictID, decision.BlockConflict = conflict.ConflictID, &conflict
			decision.ConditionKeys = conditionhold.Keys(p.conditionWaits[item.ItemID])
			return decision
		}
		if cutoff := p.heldBehindMilestoneCutoff(item); cutoff != "" {
			decision.Action, decision.Reason, decision.From = drainmodel.ActionHold, cutoff, "held"
			decision.Attempt = p.nextAttempt(item.ItemID)
			return decision
		}
		return p.conflictDecision(item, conflict)
	}
	// These design and filing runs dispatch before the switch below, so they must honor the
	// milestone cutoff here: claimDispatch declines any dispatch the cutoff holds, and a planned
	// dispatch it declines is replanned every pass. An active outside condition wait bars every
	// new design or filing launch too: those calls fall through to the switch below, which holds
	// the item on its question state first, then the condition.
	launchBarred := p.heldBehindMilestoneCutoff(item) != "" || len(p.conditionWaits[item.ItemID]) > 0
	if sc, ok := p.splitCalls[item.ItemID]; ok && p.lands() && item.State == lc.Ready && !p.dependencyBlocked(edges) && !launchBarred {
		return p.splitCallDecision(item, sc)
	}
	if rc, ok := p.rewriteCalls[item.ItemID]; ok && p.lands() && item.State == lc.Ready && !p.dependencyBlocked(edges) && !launchBarred {
		return p.rewriteCallDecision(item, rc, nil)
	}
	if ru, ok := p.repeatedUnfixed[item.ItemID]; ok && p.lands() && item.State == lc.Ready && !p.dependencyBlocked(edges) && !launchBarred {
		return p.repeatedUnfixedDecision(item, ru)
	}
	if !launchBarred && p.needsFilingRead(item, lc.Ready, p.dependencyBlocked(edges)) {
		return p.filingReadDecision(item)
	}
	breakerRetry := p.BreakerRetryBrief(item.ItemID)
	// Resolve the last run's disposition and any operator retry before testing resources.
	attempt := p.attempt(item)
	retry := p.retryFor(item.ItemID)
	// No item is re-admitted because an input changed: the owner ruled on 2026-11-17 that
	// nothing re-runs because a hash of the block, the workflow, the fence, the backend
	// policy or the tillr build changed without knowing what the change means (audit
	// finding F-01). An item moves on an event that names it: the operator's retry, a
	// design answer for it, or the recovery of a killed run.
	recoveryGranted := p.hasRecoveryGrant(item.ItemID) && retry == nil
	waitReleased := p.waitReleased(item.ItemID)
	triageLatest := p.isBreakerTriageRun(item.ItemID, p.Latest[item.ItemID])
	if waitReleased || recoveryGranted {
		// The named blocker landed. Start fresh, not from the run that was held.
		attempt.infrastructureFailure = false
		if p.Policy != nil {
			attempt.backend = p.firstBackend(item)
		}
		retry = nil
	} else if triageLatest {
		// A settled read-only breaker-triage run is not a worker attempt. Once the
		// breaker generation resets, dispatch starts on the item's own backend rather
		// than inheriting the mechanic's failure state or backend.
		attempt.infrastructureFailure = false
		if p.Policy != nil {
			attempt.backend = p.firstBackend(item)
		}
	} else if triage.AcquittedRefusal(p.History.Refusals[p.Latest[item.ItemID]], trunkland.RefusalTrunkAlreadyRed) {
		// A released acquittal starts fresh, including one whose dispatch had
		// consumed an owner retry.
		retry = nil
		attempt.infrastructureFailure = false
		if p.Policy != nil {
			attempt.backend = p.firstBackend(item)
		}
	}
	// An answered conflict from an obstacle call reopens the obstacle call's session
	// when the session is still on its lane, delivering the design answer as the call result.
	var answeredObstacle *ReturnedEnding
	if hasConflict && conflict.Status == "answered" && conflict.RunID != "" {
		if call := p.History.ObstacleCalls[conflict.RunID]; call != nil {
			answeredObstacle = &ReturnedEnding{RunID: conflict.RunID, Cause: runhistory.RefusalNoOp, Detail: conflict.Text, WorkerSession: call}
		}
	}
	// A gate refusal, a run with no commit, a fence escape and a refused landing go back to
	// the item's worker with their evidence, every time and uncounted (returned.go). An
	// operator's retry and the recovery of an interrupted run are their own moves.
	returned := p.returnedEnding(item.ItemID)
	// resumedAttempt is the returned run's attempt when this dispatch resumes its worker
	// session (a parked land call answered): the resume continues that attempt.
	resumedAttempt := 0
	if returned == nil && answeredObstacle != nil {
		returned = answeredObstacle
	}
	interrupted, restaged := false, false
	if priors := p.Priors[item.ItemID]; !waitReleased && !recoveryGranted && !triageLatest && len(priors) > 0 {
		interrupted = priors[len(priors)-1].Class == policyPkg.AttemptInterrupted
		restaged = priors[len(priors)-1].Restaged
	}
	if interrupted {
		// Repeat the interrupted execution, not an authorized retry or a
		// re-admission. Preserve its backend.
		attempt = attemptForInterruption(p.Priors[item.ItemID])
		retry = nil
	}
	// A run pi ended for a repeating call routes as its settlement recorded: a fresh
	// session or a hold for the operator (repeating_call.go). An operator's
	// retry outranks it.
	var repeated *runhistory.RepeatedCall
	if priors := p.Priors[item.ItemID]; !waitReleased && !recoveryGranted && !triageLatest && retry == nil && !interrupted && len(priors) > 0 && priors[len(priors)-1].Class == policyPkg.AttemptRepeating {
		repeated = priors[len(priors)-1].Repeated
	}
	var repeatedDisposition runRecoveryDisposition
	if repeated != nil {
		var ok bool
		repeatedDisposition, ok = p.routeRunRecovery(item.ItemID, runrecovery.EventEvaluateRepeating, runrecovery.EvaluateRepeatingInput{
			RecordedRoute: repeated.Route,
		})
		if !ok {
			return decision
		}
		if repeatedDisposition.action != drainmodel.ActionHold && repeatedDisposition.action != runhistory.RepeatActionFreshAttempt {
			p.runRecoveryErr = fmt.Errorf("planning %s: run-recovery evaluate_repeating returned action %q", item.ItemID, repeatedDisposition.action)
			return decision
		}
		if repeatedDisposition.action == runhistory.RepeatActionFreshAttempt {
			attempt.backend = repeated.Backend
		}
	}
	// An operator's retry still repairs the latest verifier or judge refusal's
	// candidate, so its findings outlive the retry that otherwise clears the ending.
	var retriedVerify *ReturnedEnding
	if retry != nil && !interrupted && repeated == nil && returned != nil &&
		(verifyBuildReturn(returned) || returned.Cause == runhistory.ReasonEvalFailed) {
		retriedVerify = returned
	}
	if retry != nil || recoveryGranted || interrupted || repeated != nil {
		returned = nil
	}
	if returned != nil && p.Policy != nil {
		// A returned ending is about the candidate, not the machinery: the next run starts
		// on the item's own backend.
		attempt.backend = p.firstBackend(item)
		attempt.infrastructureFailure = false
	}
	if hasConflict && conflict.Status == "answered" && p.Policy != nil {
		attempt.backend = p.firstBackend(item)
		if conflict.ObjectorHeadSHA != "" && conflict.ObjectorSessionID != "" && conflict.ObjectorBackend != "" && policyHasBackend(p.Policy, conflict.ObjectorBackend) {
			attempt.backend = conflict.ObjectorBackend
		}
		attempt.infrastructureFailure = false
		decision.ConflictID = conflict.ConflictID
	}
	if breakerRetry != "" && retry == nil {
		returned, repeated = nil, nil
		interrupted, restaged = false, false
		attempt.infrastructureFailure = false
		if p.Policy != nil {
			attempt.backend = p.firstBackend(item)
		}
	}
	windowShut := false
	interruptedRoutingFailed := false
	backendWaitStart := ""
	if p.Policy != nil && item.Command == nil {
		if retry != nil {
			attempt.backend = p.firstBackend(item)
		}
		if attempt.backend != "" {
			var target string
			var move *policyPkg.BackendMove
			var ok bool
			if interrupted {
				target, move, ok = policyPkg.ResolveInterruptedBackend(p.Policy, item.ItemID, item.Seat, attempt.backend, p.Shut)
			} else {
				target, move, ok = policyPkg.ResolveStepBackend(p.Policy, item.ItemID, item.Seat, attempt.backend, p.Shut)
			}
			if !ok {
				interruptedRoutingFailed = interrupted
			} else if move != nil {
				attempt.backend = target
				decision.BackendMove = move
			}
			backendWaitStart = attempt.backend
			shut := p.Shut
			if retry != nil && retry.Refusal == "" && !p.quotaShut[attempt.backend] {
				shut = p.quotaShut
			}
			if attempt.infrastructureFailure || repeated != nil || (interrupted && decision.BackendMove == nil) {
				windowShut = shut[attempt.backend]
			} else {
				windowShut = !p.Policy.SeatMayStart(item.ItemID, item.Seat, attempt.backend, shut)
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
		p.heldByDispatchScope(item) == "" &&
		!(docintake.HasPrerequisite(p.rules(), definition.PrerequisiteDesignQuestions) && !desk.ItemIsComment(item.ItemID) && p.commentHolds[plannerDocumentKey(p.DocumentRoot, item.DesignDoc)] != "") {
		questions = p.questionState(item)
	}
	breakerHolds := func() bool {
		if retry != nil || breakerRetry != "" {
			return false
		}
		tripped := p.circuitBreakerTripped(item)
		if tripped {
			return true // BreakerTriageDecision routes the tripped breaker.
		}
		if p.LatestFinished[item.ItemID] == "" {
			return false
		}
		_, ok := p.routeRunRecovery(item.ItemID, runrecovery.EventEvaluateBreaker, runrecovery.EvaluateBreakerInput{})
		return !ok
	}

	switch {
	case p.isBlocked(item, edges):
		decision.Action, decision.Reason = drainmodel.ActionHold, drainmodel.ReasonBlocked
	case p.lands() && p.unproved[item.ItemID] != "":
		decision.Action, decision.Reason = drainmodel.ActionHold, p.unproved[item.ItemID]
	case item.State != lc.Ready:
		decision.Action, decision.Reason = drainmodel.ActionHold, drainmodel.ReasonNotReady
	case p.heldByDispatchScope(item) != "":
		decision.Action, decision.Reason = drainmodel.ActionHold, p.heldByDispatchScope(item)
	case p.heldBehindMilestoneCutoff(item) != "":
		decision.Action, decision.Reason = drainmodel.ActionHold, p.heldBehindMilestoneCutoff(item)
	case docintake.HasPrerequisite(p.rules(), definition.PrerequisiteDesignQuestions) && !desk.ItemIsComment(item.ItemID) && p.commentHolds[plannerDocumentKey(p.DocumentRoot, item.DesignDoc)] != "":
		decision.Action, decision.Reason = drainmodel.ActionHold, docintake.ReasonDesignUnderComment
		decision.DeferredBy = p.commentHolds[plannerDocumentKey(p.DocumentRoot, item.DesignDoc)]
	case questions.Reason != "":
		decision.Action, decision.Reason = drainmodel.ActionHold, questions.Reason
		decision.QuestionID = questions.questionID
		decision.QuestionRefs = questions.questionRefs
		if questions.deferredBy != "" {
			decision.DeferredBy = questions.deferredBy
		}
	case len(p.conditionWaits[item.ItemID]) > 0:
		// An outside condition holds the item before any lane or backend is offered; one
		// condition answer releases every waiter (docs/design/tillr-outside-condition-holds.md).
		decision.Action, decision.Reason = drainmodel.ActionHold, p.conditionHoldReason(item.ItemID)
		decision.ConditionKeys = conditionhold.Keys(p.conditionWaits[item.ItemID])
	case retry != nil && retry.Refusal != "":
		// The operator claimed this run was the harness's failure and the store says
		// otherwise: the claim is recorded, and the decision names why it does not hold.
		// Refusing here is what keeps a judged candidate from being retried by link.
		decision.Action, decision.Reason = drainmodel.ActionHold, retry.Refusal
		decision.RetryID = retry.retryID
		decision.SupersedesRunID = retry.SupersedesRunID
		decision.RetryRequestedAt = retry.requestedAt
	case repeated != nil && repeatedDisposition.action == drainmodel.ActionHold:
		// Every backend this chain could reach repeated one identical call: the
		// operator is the mover (holdrules "repeating-call").
		decision.Action, decision.Reason = repeatedDisposition.action, repeatedDisposition.reason
		decision.SupersedesRunID = repeated.RunID
	case breakerHolds():
		if p.runRecoveryErr != nil {
			return decision
		}
		return p.BreakerTriageDecision(item, p.circuitBreakerReason(item.ItemID), !hasConflict)
	case retry == nil && !recoveryGranted && breakerRetry == "" && (!interrupted || p.retryHoldReason(item.ItemID) == drainmodel.ReasonJudgeUnreadable) && repeated == nil && (!attempt.infrastructureFailure || p.retryHoldReason(item.ItemID) == drainmodel.ReasonJudgeUnreadable) && returned == nil && p.mayBeARetry(item.ItemID) && decision.ConflictID == "" && !(item.Delivery.ForkRun != "" && item.Delivery.ForkRun == p.Latest[item.ItemID]) && docintake.HoldEnabled(p.rules(), p.retryHoldReason(item.ItemID)):
		decision.Action, decision.Reason = drainmodel.ActionHold, p.retryHoldReason(item.ItemID)
		decision.SupersedesRunID = p.Latest[item.ItemID]
		if p.LatestFinished[item.ItemID] != "" {
			decision.SupersedesRunID = p.LatestFinished[item.ItemID]
		}
		decision.Cause = p.holdCause(item.ItemID, decision.Reason)
		decision.DiagnosisSession = p.Tick.SessionID
		decision.DiagnosisInputsHash = diagnosis.ComputeInputsHash(laneDiagnosisInputs(item, p.Policy, p.diagBaseTip, p.diagBuildHash, p.inputs[item.ItemID]))
	case p.lands() && forkHeld:
		decision.Action, decision.Reason = drainmodel.ActionHold, drainmodel.ReasonForkHeld
		decision.DeferredBy = heldBy
	case p.charterSyncError != "":
		decision.Action, decision.Reason, decision.DeferredBy = drainmodel.ActionHold, drainmodel.ReasonCharterSyncFailed, p.charterSyncError
	case item.Command == nil && p.Policy == nil:
		decision.Action, decision.Reason = drainmodel.ActionHold, drainmodel.ReasonNoPolicy
	case interruptedRoutingFailed:
		decision.Action, decision.Reason, decision.DeferredBy = drainmodel.ActionHold, backendMissingReason(item.Seat, attempt.backend), attempt.backend
	case item.Command == nil && attempt.backend != "" && !policyHasBackend(p.Policy, attempt.backend):
		decision.Action, decision.Reason, decision.DeferredBy = drainmodel.ActionHold, backendMissingReason(item.Seat, attempt.backend), attempt.backend
	case windowShut:
		decision.Action, decision.Reason = drainmodel.ActionHold, drainmodel.ReasonBackendWindow
		decision.DeferredBy = backendWaitStart
	case p.Tick.MaxDispatches != nil && p.Dispatched >= *p.Tick.MaxDispatches:
		decision.Action, decision.Reason = drainmodel.ActionHold, drainmodel.ReasonNoLane
	default:
		if exclReason, exclDeferred := p.exclusiveStartHold(item.ItemID, item.Exclusive); exclReason != "" {
			decision.Action, decision.Reason = drainmodel.ActionHold, exclReason
			decision.DeferredBy = exclDeferred
			if retry != nil && p.RetryLaneWait != nil {
				p.RetryLaneWait[item.ItemID] = true
			}
			break
		}
		if drainmodel.IsTrunkFixer(item.ItemID) || drainmodel.IsDisabledRepair(item.ItemID) {
			if busyBy := p.fixerPackageBusy(item); busyBy != "" {
				decision.Action, decision.Reason = drainmodel.ActionHold, drainmodel.ReasonFixerPackageBusy
				decision.DeferredBy = busyBy
				if retry != nil && p.RetryLaneWait != nil {
					p.RetryLaneWait[item.ItemID] = true
				}
				break
			}
		}
		if slowID := p.overBudgetThrottle(item); slowID != "" {
			decision.Action, decision.Reason = drainmodel.ActionHold, drainmodel.ReasonOverBudgetThrottle
			decision.DeferredBy = slowID
			break
		}
		if p.dispatchStop != nil && !triage.IsGeneratedItem(item.ItemID) && docintake.HoldEnabled(p.rules(), drainmodel.ReasonUnrelatedFailureStop) {
			decision.Action, decision.Reason = drainmodel.ActionHold, drainmodel.ReasonUnrelatedFailureStop
			decision.DeferredBy = p.dispatchStop.DefectItem
			break
		}
		isCommand := item.Command != nil
		if !isCommand && p.reopenGateHeld(attempt.backend) {
			decision.Action, decision.Reason = drainmodel.ActionHold, drainmodel.ReasonAgentLimit
			decision.DeferredBy = "reopen-probe:" + attempt.backend
			if retry != nil && p.RetryLaneWait != nil {
				p.RetryLaneWait[item.ItemID] = true
			}
			break
		}
		isMechanic := isMechanicDecision(decision, item)
		runKey := drainmodel.AttemptRunID(item.ItemID, p.nextAttempt(item.ItemID))
		slotOpen := p.agentSlotOpenFor(item.Express, isMechanic, isCommand, runKey, attempt.backend, item.Seat, DecisionWorkClaim(decision, item.ItemID, isMechanic))
		limitFull := !slotOpen && (isMechanic || p.RunningAgentLimit > 0 || p.lastCapHold != "")
		if slotOpen && !isCommand {
			if wtBound, wtMover := p.worktreeBoundReached(item.ItemID); wtBound {
				decision.Action, decision.Reason = drainmodel.ActionHold, drainmodel.ReasonWorktreeBound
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
		if ownJudgeLane != "" && (item.Express || !drainmodel.IsExpressLane(ownJudgeLane)) {
			ownLaneFree := p.retainedLaneFreeFor(ownJudgeLane, item.ItemID) && !p.Tick.OutLanes[ownJudgeLane]
			lane, ok = ownJudgeLane, slotOpen && ownLaneFree
			if !ok {
				if ownLaneFree && limitFull {
					decision.Action, decision.Reason = drainmodel.ActionHold, p.capHoldReason()
					decision.DeferredBy = p.agentSlotDeferredBy(isMechanic)
					decision.CapHold = p.lastCapHold
				} else {
					decision.Action, decision.Reason = drainmodel.ActionHold, drainmodel.ReasonNoLane
				}
				decision.LaneID, decision.Returned = ownJudgeLane, returned
				if retry != nil && p.RetryLaneWait != nil {
					p.RetryLaneWait[item.ItemID] = true
				}
				break
			}
		}
		if ownJudgeLane == "" && returned != nil && returned.WorkerSession != nil && (item.Express || !drainmodel.IsExpressLane(returned.WorkerSession.LaneID)) && slotOpen && p.retainedLaneFreeFor(returned.WorkerSession.LaneID, item.ItemID) {
			lane = returned.WorkerSession.LaneID
			ok = true
		}
		if doc := deskDocument(item, p.Tick.Comments); doc != "" {
			if !isCommand && !p.capCheckOpen(attempt.backend, item.Seat, runKey, DecisionWorkClaim(decision, item.ItemID, isMechanic)) {
				decision.Action, decision.Reason = drainmodel.ActionHold, p.capHoldReason()
				decision.DeferredBy = p.lastCapDeferred
				decision.CapHold = p.lastCapHold
				break
			}
			lane = desk.CommentDesk(doc)
			if p.Held[lane] || p.Assigned[lane] {
				decision.Action, decision.Reason = drainmodel.ActionHold, drainmodel.ReasonDocumentDeskBusy
				decision.DeferredBy = p.deskOwners[lane]
				break
			}
			// Desks count toward the ordinary pool. Past ordinary_lanes, a desk may only
			// overflow into an idle express slot (desk + ordinary <= ordinary + express).
			desks := p.documentDeskCount()
			overOrdinary := len(p.ActiveOrdinaryAgents)+int(desks) >= p.ordinaryAgentLimit()
			if desks >= commentsMaxRunning(p.Tick.Comments, p.RunningAgentLimit) || (overOrdinary && !p.deskExpressOverflowOpen(desk.CommentDesk(doc))) {
				decision.Action, decision.Reason = drainmodel.ActionHold, drainmodel.ReasonDeskCapacity
				decision.DeferredBy = doc
				break
			}
			decision.DeskDocument = doc
			if p.captureStart == nil {
				p.deskOwners[lane] = item.ItemID
			}
			ok = true
		} else if !ok && (drainmodel.IsTrunkFixer(item.ItemID) || drainmodel.IsRemoteSyncItem(item.ItemID)) {
			// Retained candidates can occupy every offered lane. One serial
			// repair desk lets repairs proceed without discarding those
			// worktrees or admitting ordinary work.
			if !isCommand && !p.capCheckOpen(attempt.backend, item.Seat, runKey, DecisionWorkClaim(decision, item.ItemID, isMechanic)) {
				limitFull = true
			} else {
				lane = "desk-trunk-fixer"
				ok = !p.Held[lane] && !p.Assigned[lane]
			}
		}
		if !ok {
			if limitFull {
				decision.Action, decision.Reason = drainmodel.ActionHold, p.capHoldReason()
				decision.DeferredBy = p.agentSlotDeferredBy(isMechanic)
				decision.CapHold = p.lastCapHold
			} else {
				decision.Action, decision.Reason = drainmodel.ActionHold, drainmodel.ReasonNoLane
			}
			if retry != nil && p.RetryLaneWait != nil {
				p.RetryLaneWait[item.ItemID] = true
			}
			break
		}
		p.assignLane(lane)
		if desk.ItemIsComment(item.ItemID) {
			p.borrowExpressSlot(lane)
		}
		if p.captureStart == nil && p.needsNewWorktree(item.ItemID) {
			p.plannedNewWorktrees++
		}
		p.claimAgentSlotFor(item.Express, isMechanic, isCommand, lane, runKey, attempt.backend, item.Seat, DecisionWorkClaim(decision, item.ItemID, isMechanic))
		if !isCommand {
			p.claimReopenProbe(attempt.backend)
		}
		p.recordPlannedStart(item.ItemID, item.Exclusive, runKey)
		if p.captureStart == nil && (drainmodel.IsTrunkFixer(item.ItemID) || drainmodel.IsDisabledRepair(item.ItemID)) {
			p.activeFixers = append(p.activeFixers, activeFixerClaim{
				itemID:   item.ItemID,
				packages: item.FixerPackages,
				allowed:  item.Allowed,
			})
		}
		if p.captureStart == nil {
			p.forks = append(p.forks, plannedFork{ItemID: item.ItemID, Fork: item.Delivery.ActiveFork()})
		}
		decision.LaneID = lane
		decision.Inputs = p.inputs[item.ItemID]
		if retry != nil {
			// A retry is a fresh attempt explicitly authorized by an operator.
			decision.Action = drainmodel.ActionRetry
			decision.Reason = drainmodel.ReasonRetry
			decision.RetryID = retry.retryID
			decision.SupersedesRunID = retry.SupersedesRunID
			decision.RunRequest = p.requestForItem(item, lane, attempt.backend)
			decision.RetryCandidate = withRetryOrigin(p.operatorRetryCandidate(item.ItemID, retry.SupersedesRunID), RetryOriginOperator)
			if decision.RetryCandidate != nil && decision.RetryCandidate.CommitsLost {
				decision.Action = drainmodel.ActionHold
				decision.Reason = drainmodel.ReasonCandidateLost + ": " + candidateLostDetail(decision.RetryCandidate.HeadSHA, decision.RetryCandidate.BaseSHA)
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
		decision.Action = drainmodel.ActionDispatch
		decision.Reason = drainmodel.ReasonReady
		if recoveryGranted {
			grant := p.recoveryGrants[item.ItemID]
			decision.Reason = "fresh attempt after run investigation " + grant.InvestigationID
			decision.SupersedesRunID = grant.RunID
		}
		decision.BreakerRetryBrief = breakerRetry
		if questions.repairMissingTarget {
			decision.Reason = drainmodel.ReasonDependencyTargetMissing
			decision.QuestionRefs = questions.questionRefs
			decision.DeferredBy = questions.deferredBy
		}
		if attempt.infrastructureFailure && !attempt.quotaRoute {
			decision.InfrastructureFrom = attempt.failedRun
		}
		decision.RunRequest = p.requestForItem(item, lane, attempt.backend)
		if recoveryGranted {
			decision.RunRequest.FreshSession = true
		}
		if interrupted {
			decision.Reason = "earlier run orphaned by a loop stop"
		}
		if repeated != nil {
			answered := *repeated
			answered.NextBackend = decision.RunRequest.Backend
			decision.RepeatedCall = &answered
			decision.Reason = runhistory.ReasonRepeatingCallFresh
		}
		if restaged {
			decision.Reason = lanepool.ReasonRestagedStaleBase
		}
		if returned != nil {
			if ownJudgeLane != "" || (p.Tick.ItemWorktrees && returned.Cause == runhistory.ReasonEvalFailed && !returned.Restart) {
				decision.RetryCandidate = withRetryOrigin(p.retryCandidate(item.ItemID, returned.RunID), RetryOriginAutomatic)
			}
			if returned.Cause == runhistory.RefusalReportMissing && decision.RetryCandidate == nil {
				// A retry dispatched onto a bare checkout that wrote no report goes back to
				// the kept work the retry superseded, with no further operator command (D-JL38).
				if prior := p.inputDecision(returned.RunID); prior.SupersedesRunID != "" {
					decision.RetryCandidate = withRetryOrigin(p.operatorRetryCandidate(item.ItemID, prior.SupersedesRunID), RetryOriginOperator)
				}
			}
			if decision.RetryCandidate != nil && decision.RetryCandidate.CommitsLost {
				decision.Action = drainmodel.ActionHold
				decision.Reason = drainmodel.ReasonCandidateLost + ": " + candidateLostDetail(decision.RetryCandidate.HeadSHA, decision.RetryCandidate.BaseSHA)
				decision.From = "held"
				decision.To = ""
				decision.SelectSeat = false
				decision.RunRequest = nil
				decision.RetryCandidate = nil
				return decision
			}
			decision.Returned = returned
			decision.Reason = drainmodel.ReasonReturned
			if decision.ConflictID != "" && conflict.ObjectorHeadSHA != "" {
				decision.WorkerSessionReason = flowgraph.ObjectorSessionReason(conflict, decision.RunRequest)
			} else {
				decision.WorkerSessionReason = workerSessionReason(returned.WorkerSession, decision.RunRequest)
			}
			if returned.WorkerSession != nil && lane != returned.WorkerSession.LaneID && !(decision.ConflictID != "" && conflict.ObjectorHeadSHA != "") {
				decision.WorkerSessionReason = "lane-unavailable"
			}
			if returned.WorkerSession != nil && decision.RunRequest != nil && p.MechanicResetSince(item.ItemID, returned.WorkerSession.Attempt) {
				// A mechanic retry_with_brief reset the worktree after this session ran. Start a
				// fresh session so the worker reads the diagnosis instead of resuming its rejected work.
				decision.WorkerSessionReason = "mechanic-reset"
				decision.RunRequest.SessionTurn = false
				decision.RunRequest.ResumePrompt = ""
				decision.RunRequest.FreshSession = true
			} else if decision.WorkerSessionReason == drainmodel.ReasonSessionLost {
				// Recover lost worker session by starting a fresh session with the returned brief.
				decision.RunRequest.SessionTurn = false
				decision.RunRequest.ResumePrompt = ""
			} else if decision.WorkerSessionReason == "resumed-worker" {
				decision.RunRequest.SessionTurn = true
				decision.RunRequest.ResumePrompt = returnedBrief(*returned)
				if decision.ConflictID == "" {
					if attempt, ok := p.parkedLandAttempt(item.ItemID, *returned); ok {
						decision.RunRequest.RunID = drainmodel.ResumedRunID(item.ItemID, returned.RunID)
						resumedAttempt = attempt
					}
				}
			}
		}
		if decision.ConflictID != "" {
			decision.Reason = triage.ReasonConflictAnswered
			if returned != nil && answeredObstacle != nil && conflictAnswerRecordsAmendment(conflict) {
				// An amendment replaces the request the parked build session was working from.
				// Deliver the answer in a fresh build brief instead of reopening that session
				// with a design-seat continuation prompt.
				decision.WorkerSessionReason = "amendment-restart"
				decision.RunRequest.SessionTurn = false
				decision.RunRequest.ResumePrompt = ""
				decision.RunRequest.FreshSession = true
			} else if returned != nil && answeredObstacle != nil && decision.WorkerSessionReason == "resumed-worker" {
				decision.RunRequest.SessionTurn = true
				decision.RunRequest.ResumePrompt = designAnswerResumePrompt(conflict)
			} else if conflict.ObjectorHeadSHA != "" {
				reason := flowgraph.ObjectorSessionReason(conflict, decision.RunRequest)
				decision.WorkerSessionReason = reason
				if reason == "resumed-worker" {
					decision.RunRequest.SessionTurn = true
					decision.RunRequest.ResumePrompt = designAnswerResumePrompt(conflict)
				} else {
					decision.RunRequest.SessionTurn = false
					decision.RunRequest.ResumePrompt = ""
				}
			}
		}
	}
	decision.Attempt = p.nextAttempt(item.ItemID)
	decision.PostLandingAttempt = p.nextPostLandingAttempt(item.ItemID)
	if resumedAttempt > 0 {
		decision.Attempt = resumedAttempt
		decision.PostLandingAttempt = p.postLandingAttemptFor(item.ItemID, resumedAttempt)
	}
	decision.From = "held"
	if item.State == drainmodel.StateLanded {
		decision.From = "landed"
	}
	if decision.Action == drainmodel.ActionDispatch || decision.Action == drainmodel.ActionRetry {
		decision.From, decision.To = "queued", "running"
		decision.SelectSeat = !decision.RunRequest.SessionTurn && (!interrupted || decision.BackendMove != nil) && repeated == nil && (!attempt.infrastructureFailure || retry != nil || decision.ConflictID != "")
	}
	if decision.DeskDocument != "" && decision.RunRequest != nil {
		chosen := pickDesigner(item.Designer, item.Designers, decision.RunRequest)
		previousAdapter := ""
		if chosen != nil && p.Policy != nil {
			resolved, err := policyPkg.ResolveAdapterPath(p.Policy.Root, p.Policy.Backends[chosen.Backend].Adapter)
			if err != nil {
				decision.Action = drainmodel.ActionHold
				decision.Reason = runhistory.ReasonSettleFailed + ": " + err.Error()
				decision.To = ""
				decision.SelectSeat = false
				decision.RunRequest = nil
				return decision
			}
			previousAdapter = resolved
		}
		decision.Designer = chosen
		var holdReason string
		decision.DesignerSessionID, decision.DesignerReason, holdReason = desk.ChooseDesignerChecked(chosen, decision.RunRequest, p.At, previousAdapter)
		if holdReason != "" {
			decision.Action = drainmodel.ActionHold
			decision.Reason = holdReason
			decision.From = "held"
			decision.To = ""
			decision.SelectSeat = false
			decision.RunRequest = nil
		}
	}
	if decision.RunRequest != nil {
		StampDecisionRequest(decision, decision.RunRequest)
	}
	identifyDecision(&decision)
	return decision
}

// identifyDecision names the decision's current position, including loop-only holds
// that replace a dispatch after staging refused the item's record.
func identifyDecision(decision *Decision) {
	// A resource deferral does not move an otherwise queued item into held.
	// Pending runs and candidates retain their independently derived positions.
	if decision.Action == drainmodel.ActionHold && decision.From == "held" && (decision.Reason == drainmodel.ReasonNoLane || drainmodel.IsAgentCapacityReason(decision.Reason) || decision.Reason == drainmodel.ReasonExclusiveBusy || decision.Reason == drainmodel.ReasonExclusiveActive || decision.Reason == drainmodel.ReasonExclusiveWaiting || decision.Reason == drainmodel.ReasonWorktreeBound || decision.Reason == drainmodel.ReasonForkHeld || decision.Reason == drainmodel.ReasonPathHeld || decision.Reason == drainmodel.ReasonFixerPackageBusy || decision.Reason == drainmodel.ReasonDeskCapacity || decision.Reason == drainmodel.ReasonDocumentDeskBusy) {
		decision.From = "queued"
	}
	decision.Position, decision.Transition = decision.From, decision.Action
	if decision.Action == drainmodel.ActionHold {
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
		// A resumed run shares its returned run's attempt and node, so its identity names the run too.
		if decision.WorkflowRestart || (decision.Workflow != nil && (drainmodel.RunIDMarker.MatchString(req.RunID) || drainmodel.IsResumedRunID(req.RunID))) ||
			(decision.Workflow != nil && decision.Action == runhistory.ActionSettle && decision.From == "running" && req.RunID != "") {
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
	if decision.From == "candidate" && decision.Action != drainmodel.ActionHold {
		decision.DecisionID += "-lane-" + decision.LaneID
	}
	// A paused run resumed on another backend via drain.backend-moved + run.resume
	// settles under the same run_id with a different backend column. Distinguish
	// settlements by backend so the post-resume settle does not collide with the
	// pre-resume settle row.
	if decision.Action == runhistory.ActionSettle && decision.From == "running" && decision.RunRequest != nil && decision.RunRequest.Backend != "" {
		decision.DecisionID += "-backend-" + decision.RunRequest.Backend
	}
	if decision.Action == drainmodel.ActionHold {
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
	Reason              string
	questionID          string
	questionRefs        []string
	deferredBy          string
	repairMissingTarget bool
}

func isQuestionHoldReason(reason string) bool {
	switch reason {
	case drainmodel.ReasonQuestionOpen,
		drainmodel.ReasonQuestionBlocked,
		drainmodel.ReasonQuestionBlockedExternal,
		drainmodel.ReasonDependencyCycle,
		drainmodel.ReasonDependencyTargetMissing:
		return true
	default:
		return false
	}
}

func (p *planner) evaluateDocumentCached(doc string, published []string) (depgraph.Result, error) {
	if len(published) == 0 && p.depgraphEvalCache != nil {
		if res, ok := p.depgraphEvalCache[doc]; ok {
			return res, nil
		}
		res, err := p.depgraphResolver().EvaluateDocument(doc, published)
		if err != nil {
			return depgraph.Result{}, err
		}
		p.depgraphEvalCache[doc] = res
		return res, nil
	}
	return p.depgraphResolver().EvaluateDocument(doc, published)
}

func (p *planner) depgraphResolver() *depgraph.Resolver {
	return depgraph.NewResolver(p.DocumentRoot, depgraph.SourceFromQuestionSource(p.Questions))
}

func (p *planner) missingTargetRepairAttempted(itemID string) bool {
	for _, prior := range p.Priors[itemID] {
		if d := p.inputDecision(prior.RunID); d.Reason == drainmodel.ReasonDependencyTargetMissing {
			return true
		}
	}
	for _, w := range p.DesignHistory {
		if w != nil && w.Decision.ItemID == itemID && w.Decision.Reason == drainmodel.ReasonDependencyTargetMissing {
			return true
		}
	}
	return false
}

func questionStateFromDepgraph(res depgraph.Result) questionState {
	return questionState{
		Reason:       res.Reason,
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
func (p *planner) questionState(item ItemRow) questionState {
	checkDocument := docintake.HasPrerequisite(p.rules(), definition.PrerequisiteDesignDocument)
	checkQuestions := docintake.HasPrerequisite(p.rules(), definition.PrerequisiteDesignQuestions)
	if (!checkDocument && !checkQuestions) || desk.ItemIsComment(item.ItemID) {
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
	if p.Questions == nil && !checkQuestions {
		return questionState{Reason: drainmodel.ReasonDesignDocMissing}
	}
	if p.Questions == nil {
		return questionState{Reason: drainmodel.ReasonQuestionsUnknown}
	}
	var answer docintake.DocumentQuestions
	var err error
	// An item with recorded waits needs the index only for the questions it names, so its
	// own document is read for presence alone.
	recorded := item.QuestionWaits != nil && !isDesignItemRow(item)
	if source, ok := p.Questions.(interface {
		DocumentPresence(string) (docintake.DocumentQuestions, error)
	}); ok && (!checkQuestions || recorded) {
		answer, err = source.DocumentPresence(item.DesignDoc)
	} else {
		answer, err = p.Questions.Document(item.DesignDoc)
	}
	if err != nil {
		// The reason is the report. The error text is the tool's own and would be printed
		// once per item per tick, which is the log spam the decision record replaces.
		if checkQuestions {
			return questionState{Reason: drainmodel.ReasonQuestionsUnknown}
		}
		return questionState{Reason: drainmodel.ReasonDesignDocMissing}
	}
	if !answer.Present && checkDocument {
		return questionState{Reason: drainmodel.ReasonDesignDocMissing}
	}
	if checkQuestions && recorded {
		return p.recordedQuestionState(item)
	}
	if checkQuestions && isDesignItemRow(item) {
		if item.Seat == "design" && p.needsHelpReady[item.ItemID] {
			return questionState{}
		}
		var designUnanswered []docintake.Question
		if designSource, ok := p.Questions.(interface {
			DesignUnansweredQuestions(string) ([]docintake.Question, error)
		}); ok {
			var err error
			designUnanswered, err = designSource.DesignUnansweredQuestions(item.DesignDoc)
			if err != nil {
				return questionState{Reason: drainmodel.ReasonQuestionsUnknown}
			}
		}
		res, err := p.evaluateDocumentCached(item.DesignDoc, p.publishedForOthers(item))
		if err != nil {
			return questionState{Reason: drainmodel.ReasonQuestionsUnknown}
		}
		switch res.Reason {
		case drainmodel.ReasonDependencyCycle:
			return questionStateFromDepgraph(res)
		case drainmodel.ReasonDependencyTargetMissing:
			if item.Seat == "design" && !p.missingTargetRepairAttempted(item.ItemID) {
				return questionState{
					repairMissingTarget: true,
					questionRefs:        res.QuestionRefs,
					deferredBy:          res.DeferredDetail(),
				}
			}
			return questionStateFromDepgraph(res)
		case "":
			if question, ok := docintake.FirstUnanswered(docintake.WithoutQuestions(designUnanswered, p.publishedForOthers(item))); ok {
				return p.openDesignState(item, questionState{Reason: drainmodel.ReasonQuestionOpen, questionID: question.ID})
			}
			return p.decidedDesignState(item)
		default:
			return p.openDesignState(item, questionStateFromDepgraph(res))
		}
	}
	if checkQuestions {
		res, err := p.evaluateDocumentCached(item.DesignDoc, p.publishedForOthers(item))
		if err != nil {
			return questionState{Reason: drainmodel.ReasonQuestionsUnknown}
		}
		if res.Reason != "" {
			return questionStateFromDepgraph(res)
		}
		if question, ok := docintake.FirstUnanswered(docintake.WithoutQuestions(answer.Questions, p.publishedForOthers(item))); ok {
			qRes, err := p.depgraphResolver().EvaluateQuestion(item.DesignDoc, question)
			if err != nil {
				return questionState{Reason: drainmodel.ReasonQuestionsUnknown}
			}
			if qRes.Reason != "" {
				return questionStateFromDepgraph(qRes)
			}
			return questionState{Reason: drainmodel.ReasonQuestionOpen, questionID: question.ID}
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
func (p *planner) decidedDesignState(item ItemRow) questionState {
	if !p.companionPlanCurrent(item.DesignDoc) {
		return questionState{}
	}
	prefix := "item-" + companionSlug(item.DesignDoc) + "-"
	for _, row := range p.Items {
		if row.DesignDoc != item.DesignDoc || row.ItemID == item.ItemID || !strings.HasPrefix(row.ItemID, prefix) || isDesignItemRow(row) {
			continue
		}
		if p.finishedFor(row.Kind, row.State) {
			continue
		}
		return questionState{Reason: drainmodel.ReasonWaitsOnPieces}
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
func (p *planner) openDesignState(item ItemRow, open questionState) questionState {
	if !p.companionPlanCurrent(item.DesignDoc) {
		return questionState{}
	}
	prefix := "item-" + companionSlug(item.DesignDoc) + "-"
	for _, row := range p.Items {
		if row.DesignDoc != item.DesignDoc || row.ItemID == item.ItemID || !strings.HasPrefix(row.ItemID, prefix) || isDesignItemRow(row) {
			continue
		}
		if p.finishedFor(row.Kind, row.State) {
			continue
		}
		if held := p.questionState(row).Reason; isQuestionHoldReason(held) || held == drainmodel.ReasonQuestionRemoved {
			continue
		}
		return questionState{Reason: drainmodel.ReasonWaitsOnPieces}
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
	plan, err := os.ReadFile(plannerDocumentPath(p.DocumentRoot, strings.TrimSuffix(design, ".md")+"-plan.md"))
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
func (p *planner) recordedQuestionState(it ItemRow) questionState {
	refs := it.QuestionWaits.Refs
	if len(refs) == 0 {
		return questionState{}
	}
	docs := map[string]docintake.DocumentQuestions{}
	var open, replan []item.QuestionRef
	var activeRefs []depgraph.QuestionRefInput
	for _, ref := range refs {
		if ref.QuestionID == "" {
			text, err := os.ReadFile(plannerDocumentPath(p.DocumentRoot, ref.DocPath))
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
			if p.Questions == nil {
				return questionState{Reason: drainmodel.ReasonQuestionsUnknown}
			}
			var err error
			if answer, err = p.Questions.Document(ref.DocPath); err != nil || !answer.Present {
				return questionState{Reason: drainmodel.ReasonQuestionsUnknown}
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
		case found && state != docintake.QuestionAnswered:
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
			return questionState{Reason: drainmodel.ReasonQuestionsUnknown}
		}
		if res.Reason == drainmodel.ReasonDependencyCycle || res.Reason == drainmodel.ReasonDependencyTargetMissing || res.Reason == drainmodel.ReasonQuestionBlocked || res.Reason == drainmodel.ReasonQuestionBlockedExternal {
			return questionStateFromDepgraph(res)
		}
	}
	reason := drainmodel.ReasonQuestionOpen
	if len(open) == 0 {
		if len(replan) == 0 {
			return questionState{}
		}
		open, reason = replan, drainmodel.ReasonAwaitingReplan
	}
	out := questionState{Reason: reason}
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
	return questionState{Reason: drainmodel.ReasonQuestionRemoved, questionID: id, questionRefs: []string{ref.Canonical()}}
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
	return fenceEntries(stager.FenceText(allowed))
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
func (p *planner) seedLivePaths(items []ItemRow, works map[string]*PendingWork, faults map[string]runhistory.ItemFault, root string) {
	p.LivePaths = pathclaims.Live{}
	p.OwnPaths = map[string][]string{}
	p.committedBase = map[string]bool{}
	p.Root = root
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
		} else if p.Latest[it.ItemID] != "" {
			if e := p.returnedEnding(it.ItemID); e != nil && !e.Restart {
				if ws := e.WorkerSession; ws != nil {
					base, head = ws.BaseSHA, ws.HeadSHA
				}
				if e.Cause == runhistory.RefusalConflict {
					reports = p.History.Endings[p.Latest[it.ItemID]].ConflictPaths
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
		_, obstructed := p.ObstacleHolds[it.ItemID]
		parked := faulted || obstructed || waiting || it.State == lifecycleFor(p.rules(), it.Kind).Blocked || p.Tick.LoopHolds[it.ItemID] != "" || it.OwnerOwed != nil
		if parked && !live {
			continue
		}
		paths := pathclaims.Union(pathclaims.CandidatePaths(root, base, head, reports), static)
		if len(paths) == 0 {
			continue
		}
		p.OwnPaths[it.ItemID] = paths
		p.committedBase[it.ItemID] = base != ""
		p.LivePaths.Add(pathclaims.Holder{Item: it.ItemID, Live: live, Order: idx}, paths)
	}
}

func (p *planner) seedActiveFixers(items []ItemRow, works map[string]*PendingWork, faults map[string]runhistory.ItemFault) {
	p.activeFixers = nil
	for _, it := range items {
		if p.finished(it.State) || !(drainmodel.IsTrunkFixer(it.ItemID) || drainmodel.IsDisabledRepair(it.ItemID)) {
			continue
		}
		_, faulted := faults[it.ItemID]
		if it.State == drainmodel.StateBlocked || faulted {
			continue
		}
		work := works[it.ItemID]
		_, waiting := p.waits[it.ItemID]
		active := (work != nil && !work.Done && p.movingWork(it.ItemID, work, waiting)) ||
			it.State == drainmodel.StateInProgress
		if active {
			p.activeFixers = append(p.activeFixers, activeFixerClaim{
				itemID:   it.ItemID,
				packages: it.FixerPackages,
				allowed:  it.Allowed,
			})
		}
	}
}

func (p *planner) fixerPackageBusy(row ItemRow) string {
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

func (p *planner) overBudgetThrottle(row ItemRow) string {
	if row.Express || drainmodel.IsSlowCheckItem(row.ItemID) || triage.IsGeneratedItem(row.ItemID) || drainmodel.IsTrunkFixer(row.ItemID) || drainmodel.IsDisabledRepair(row.ItemID) {
		return ""
	}
	if len(row.Allowed) == 0 || p.Root == "" {
		return ""
	}
	policy, _, err := testbudgets.ReadRepo(p.Root)
	if err != nil || !policy.Present || !policy.Drift.ThrottleOverBudgetPackages {
		return ""
	}
	for _, other := range p.Items {
		if other.ItemID == row.ItemID || !drainmodel.IsSlowCheckItem(other.ItemID) || p.Definition.IsFinished(other.State) {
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
func (p *planner) movingWork(itemID string, work *PendingWork, waiting bool) bool {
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
func (p *planner) staticClaims(it ItemRow, d Decision) []string {
	if d.BlockConflict != nil {
		c := d.BlockConflict
		return pathclaims.ConflictDocPaths(p.Root, c.BodyRef, it.DesignDoc, stager.DocsDocumentPattern.FindAllString(c.Text, -1))
	}
	var splitPaths []string
	if strings.HasPrefix(it.ItemID, "item-part-") {
		if mem, ok := p.SplitParts[it.ItemID]; ok {
			splitPaths = pathclaims.SplitPartPaths(p.Root, mem.Part.Paths, mem.Part.SharedFiles)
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

func (p *planner) splitPartSkipClassify(it ItemRow, known map[string]bool) bool {
	if !strings.HasPrefix(it.ItemID, "item-part-") {
		return false
	}
	mem, ok := p.SplitParts[it.ItemID]
	if !ok || len(pathclaims.SplitPartPaths(p.Root, mem.Part.Paths, mem.Part.SharedFiles)) == 0 {
		return false
	}
	if known == nil {
		return true
	}
	return p.parentRepoDelivery(mem.ParentID)
}

func (p *planner) parentRepoDelivery(parentID string) bool {
	for _, row := range p.Items {
		if row.ItemID == parentID {
			return row.Delivery.Kind == "repo"
		}
	}
	var kind string
	_ = p.withReader(func(r *store.Reader) error {
		d, err := boundary.ReadDelivery(r, parentID)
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
func (p *planner) declaredClaims(it ItemRow, d Decision) []string {
	decl := pathclaims.Declared{Kind: it.Delivery.Kind, ForkActive: it.Delivery.ActiveFork() != "", WritePaths: it.Delivery.WritePaths}
	if d.Workflow != nil && d.NodeIndex >= 0 && d.NodeIndex < len(d.Workflow.Stages) && d.Workflow.Stages[d.NodeIndex].Access == "write" {
		decl.NodeScope = d.Workflow.Stages[d.NodeIndex].WriteScope.Paths
	}
	return pathclaims.DeclaredPaths(p.Root, decl)
}

// unanchored answers whether no static source (committed diff, document intake or
// conflict-design target) names a file the item's work edits, so only its classifier can.
func (p *planner) unanchored(it ItemRow) bool {
	if !p.Tick.ClassifyUnanchored || len(p.OwnPaths[it.ItemID]) != 0 {
		return false
	}
	withoutDelivery := it
	withoutDelivery.Delivery = boundary.DeliveryDecision{}
	return len(p.staticClaims(withoutDelivery, Decision{})) == 0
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
		if planned.Fork != fork {
			continue
		}
		if allowSelf && planned.ItemID == itemID {
			continue
		}
		if p.ignoredCycleHolders[itemID][planned.ItemID] {
			continue
		}
		return planned.ItemID, true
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
		if d.Action != drainmodel.ActionHold || d.DeferredBy == "" {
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

func resolveWaitCycle(cycle []string, works map[string]*PendingWork, itemOrder map[string]int) (string, string) {
	claimSeqOf := func(id string) int64 {
		if w := works[id]; w != nil && w.ClaimSeq > 0 {
			return w.ClaimSeq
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
		state, found := p.ItemStates[edge.Target]
		if !found || !docintake.EdgeSatisfied(p.rules(), edge.Kind, state, p.itemFindings[edge.Target]) {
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
func (p *planner) isBlocked(item ItemRow, edges []itemEdge) bool {
	return item.State == lifecycleFor(p.rules(), item.Kind).Blocked || p.dependencyBlocked(edges)
}

func (p *planner) waitReleased(itemID string) bool {
	return p.Latest[itemID] != "" && p.History.waitReleases[itemID] == p.Latest[itemID]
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
	if p.waitReleased(itemID) || triage.AcquittedRefusal(p.History.Refusals[p.Latest[itemID]], trunkland.RefusalTrunkAlreadyRed) {
		return false
	}
	if p.Latest[itemID] != "" && p.History.missingWorktreeSettled[p.Latest[itemID]] {
		return false
	}
	if p.Latest[itemID] != "" && p.History.workflowReleased[p.Latest[itemID]] {
		return false
	}
	if p.Latest[itemID] != "" && p.releasedObstacles[itemID] == p.Latest[itemID] {
		return false
	}
	if ac, ok := p.amendedSplitCalls[itemID]; ok && !ac.RequiresCandidateChange && ac.Call.DesignRunID != "" && p.Latest[itemID] == ac.Call.DesignRunID {
		return false
	}
	if call, ok := p.NoSplitCalls[itemID]; ok && call.DesignRunID != "" && p.Latest[itemID] == call.DesignRunID && isPreVerifyS1Refusal(p.History.Endings[call.RunID]) {
		return false
	}
	if p.answeredRewriteRuns[p.Latest[itemID]] {
		return false
	}
	if fr, ok := p.FilingReads[itemID]; ok && fr.RunID == p.Latest[itemID] {
		return false
	}
	if p.isBreakerTriageRun(itemID, p.Latest[itemID]) {
		return false
	}
	if p.History.ReopenedAfterRun[itemID] {
		return false
	}
	if latest := p.Latest[itemID]; latest != "" &&
		(p.LatestFinished[itemID] == "" || p.LatestFinished[itemID] == latest) &&
		p.History.Refusals[latest] == "" &&
		p.History.GateResults[latest] == "" &&
		p.History.judgeHolds[latest] == "" &&
		p.Classes[latest] != policyPkg.AttemptUnjudged {
		for i := range p.Priors[itemID] {
			prior := p.Priors[itemID][i]
			if prior.RunID == latest && prior.State == run.StateExited && prior.EndCause == run.EndNormalExit && prior.NodeOutcome == "passed" {
				return false
			}
		}
	}
	return len(p.Priors[itemID]) > 0 || !p.History.Known[itemID] || p.History.RanBefore[itemID]
}

// retryHoldReason answers why a previously run item is held: the outcome of its latest
// terminal run, when the store can name it, and run-link-missing when the history is
// unclassifiable. The four named reasons are the outcomes a person acts on differently — a
// candidate the fence refused, a run that produced no commit, a run a wall cut short, and a
// gate failure — so the hold says which rather than the `not-ready` dead end the retired
// `in-progress` write left behind.
func (p *planner) retryHoldReason(itemID string) string {
	latest := p.Latest[itemID]
	if latest == "" {
		return p.runRecoveryReason(itemID, runrecovery.EvaluateRunInput{
			MissingRun: true,
			Detail:     drainmodel.ReasonRunLinkMissing + ": no run record names the item, though its history says it ran",
		})
	}
	if reason := p.History.judgeHolds[latest]; reason != "" {
		return reason
	}
	switch p.History.Refusals[latest] {
	case runhistory.ReasonEvalFailed, drainmodel.ReasonJudgeUnreadable, drainmodel.ReasonJudgeDefectiveMismatch, drainmodel.ReasonJudgeCloseRefused,
		runhistory.RefusalWordsMissing, runhistory.RefusalWordsAltered, runhistory.RefusalIdeaNoOutcome, runhistory.RefusalDesignZeroOQStageMismatch, runhistory.RefusalLeftUndoneNotRequest, runhistory.RefusalLeftUndoneInvalid:
		return p.History.Refusals[latest]
	case runhistory.RefusalVerifyNotDone:
		return runhistory.RefusalVerifyNotDone
	case runhistory.RefusalVerifyNoVerdict:
		return runhistory.RefusalVerifyNoVerdict
	case runhistory.RefusalPlanWrong:
		return runhistory.RefusalPlanWrong
	case runhistory.RefusalPlanOutput:
		return runhistory.RefusalPlanOutput
	case runhistory.RefusalClassifyNoDecision:
		return runhistory.RefusalClassifyNoDecision
	case runhistory.RefusalNodeOutput:
		return docintake.ReasonNodeOutputMissing
	case runhistory.RefusalReportMissing:
		return docintake.ReasonReportMissing
	case runhistory.RefusalFence:
		// A plan-task-invalid refusal is a plan validation finding: the plan step runs again
		// (RefusalPlanWrong), never a boundary-scope-escape hold.
		if drainmodel.IsPlanTaskInvalidRefusal(p.History.Endings[latest].Detail) {
			return runhistory.RefusalPlanWrong
		}
		return drainmodel.ReasonBoundaryScopeEscape
	case runhistory.RefusalNoOp:
		return drainmodel.ReasonCandidateNoOp
	case runhistory.RefusalGate:
		return drainmodel.ReasonGateFailed
	case runhistory.RefusalReverted:
		return runhistory.ReasonLandingReverted
	case runhistory.RefusalLiveRun:
		return runhistory.ReasonLiveRunFailed
	case runhistory.RefusalLand:
		return drainmodel.ReasonLandRefused
	case drainmodel.RefusalDeliveryOrder:
		return drainmodel.RefusalDeliveryOrder
	case runhistory.RefusalConflict:
		// A squash conflict goes back to its producer on the latest trunk (returnedReasons,
		// graph rule row 11); it is never counted, so it names itself rather than a hold.
		return runhistory.RefusalConflict
	}
	// The gate's verdict outranks the attempt class. A run a wall cut short can still have
	// committed, and a committed candidate is judged before its wall status (design
	// D-RW2): once `gate.verdict` exists for the run, `gate-failed` is the hold, because
	// that is the action a person takes.
	classify := p.ClassifyCheck
	if classify == nil {
		classify = checkresult.Classify
	}
	if raw := p.History.GateResults[latest]; raw != "" && classify(checkresult.Observation{
		Source: checkresult.ResultWord,
		Word:   raw,
	}).Outcome == checkresult.Fail {
		return drainmodel.ReasonGateFailed
	}
	if p.Classes[latest] == policyPkg.AttemptUnjudged {
		interrupted := false
		if priors := p.Priors[itemID]; len(priors) > 0 {
			interrupted = priors[len(priors)-1].Class == policyPkg.AttemptInterrupted
		}
		return p.runRecoveryReason(itemID, runrecovery.EvaluateRunInput{
			Unjudged:    true,
			Interrupted: interrupted,
		})
	}
	return p.unclassifiedRunReason(itemID, latest)
}

// holdCause is the cause statement of a post-run hold, read from the latest run's own
// records. Its inputs are the drain.inputs the loop recorded at dispatch, never a new
// computation. It is nil for every hold that is not one of the six post-run reasons.
func (p *planner) holdCause(itemID, reason string) *holdcause.Statement {
	if _, ok := holdcause.Stage(reason); !ok {
		return nil
	}
	latest := p.Latest[itemID]
	facts := holdcause.Facts{HoldReason: reason}
	e := p.History.Endings[latest]
	facts.Detail = e.Detail
	facts.ConflictPaths = e.ConflictPaths
	for _, c := range e.Checks {
		facts.CheckIDs = append(facts.CheckIDs, c.CheckID)
	}
	for i := range p.Priors[itemID] {
		if prior := p.Priors[itemID][i]; prior.RunID == latest {
			facts.RunEnding = strings.TrimSuffix(prior.State+", "+prior.EndCause, ", ")
		}
	}
	return holdcause.Build(reason, itemID, latest, holdcause.RawError(reason, facts), p.inputDecision(latest).Inputs)
}

// unclassifiedRunReason is the last fallthrough of retryHoldReason: the run found no
// refusal, gate verdict or landing to name. The reason says what the run's own records
// do say, so the hold is never the bare run-link-missing a person cannot act on.
func (p *planner) unclassifiedRunReason(itemID, latest string) string {
	var found *policyPkg.PriorRun
	for i := range p.Priors[itemID] {
		if p.Priors[itemID][i].RunID == latest {
			found = &p.Priors[itemID][i]
		}
	}
	if found == nil {
		return p.runRecoveryReason(itemID, runrecovery.EvaluateRunInput{
			MissingRun: true,
			Detail:     drainmodel.ReasonRunLinkMissing + ": latest run " + latest + " has no run row",
		})
	}
	if !found.Finished {
		return p.runRecoveryReason(itemID, runrecovery.EvaluateRunInput{
			MissingFinish: true,
			Detail:        fmt.Sprintf("%s: run %s has no finish record (state %s)", drainmodel.ReasonRunLinkMissing, latest, found.State),
		})
	}
	detail := found.State
	if found.EndCause != "" {
		detail += ", " + found.EndCause
	}
	if found.Node != "" {
		detail += ", node " + found.Node + " " + found.NodeOutcome
	}
	return p.runRecoveryReason(itemID, runrecovery.EvaluateRunInput{
		NoOutcome: true,
		Detail:    fmt.Sprintf("%s: latest run %s (%s) recorded no refusal or landing", drainmodel.ReasonRunLinkMissing, latest, detail),
	})
}

// returnedEnding answers the item's latest run's ending when it goes back to the item's
// worker (ReasonReturned), or nil. It is the latest run's hold reason, read the way
// retryHoldReason reads it, for the four outcomes a worker can act on; the refusal's own
// record supplies the evidence.
// producingWriteStage returns the nearest writing stage before a read-only stage (a judge
// reviewing what a work stage wrote). A conflict answer that settles an obstacle the judge
// raised resumes that producing stage, never the judge itself.
func producingWriteStage(w *flowgraph.Workflow, idx int) (int, bool) {
	if w == nil || idx < 0 || idx >= len(w.Stages) || w.Stages[idx].Access != "read_only" {
		return 0, false
	}
	for i := idx - 1; i >= 0; i-- {
		if w.Stages[i].Access == "write" {
			return i, true
		}
	}
	return 0, false
}

func (p *planner) returnedEnding(itemID string) *ReturnedEnding {
	latest := p.Latest[itemID]
	recovered := latest == ""
	if recovered {
		latest = p.History.recoveredGateRefusalByItem[itemID]
	}
	if latest == "" || (!recovered && !p.mayBeARetry(itemID)) {
		return nil
	}
	reason := p.retryHoldReason(itemID)
	if recovered {
		reason = p.History.Refusals[latest]
	}
	cause, ok := runhistory.ReturnedReasons[reason]
	if recovered && reason == runhistory.RefusalGate {
		cause, ok = runhistory.RefusalGate, true
	}
	e := p.History.Endings[latest]
	if reason == runhistory.ReasonEvalFailed && e.Step == reason && (e.WorkerSession != nil || e.Evidence != "") {
		cause, ok = reason, true
	}
	if !ok {
		return nil
	}
	detail := e.Detail
	if cause == runhistory.RefusalConflict && detail == "" {
		detail = strings.Join(e.ConflictPaths, "\n")
	}
	if cause == runhistory.RefusalConflict && e.Restart {
		// The candidate was discarded: no session, lane or work of it carries over.
		return &ReturnedEnding{RunID: latest, Cause: cause, Detail: detail, Restart: true}
	}
	ws := e.WorkerSession
	if (cause == runhistory.RefusalVerifyNotDone || cause == runhistory.RefusalGate) && !e.Replan && ws == nil {
		if call, ok := p.NoSplitCalls[itemID]; ok && call.RunID == latest {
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

func isPreVerifyS1Refusal(e RefusalPayload) bool {
	return e.Step == runhistory.RefusalVerifyNotDone && e.VerifyFeedback == nil && !e.Replan && e.Detail == preVerifySizeLimitDetail
}

// retry is one item's operator authorization, resolved against the store: which run it
// claims, and why that claim does not hold when it does not.
type retry struct {
	retryID         string
	SupersedesRunID string
	// requestedAt is the authorization instance's version in ms.
	requestedAt int64
	// refusal is the hold's reason when the claim cannot be honoured, and "" when the
	// item may be retried.
	Refusal string
}

// retryFor answers the item's authorization resolved against the store, or nil when the
// item has none. It is the distinction criterion: the claim names a run, and the record —
// the item's latest terminal run, the gate's `gate.verdict` event, the attempt class —
// decides whether it is retryable. A claim, not a guess.
func (p *planner) retryFor(itemID string) *retry {
	row, ok := p.Retries[itemID]
	if !ok {
		return nil
	}
	// A pending build against a design answer takes precedence over any earlier
	// retry. The retry may have been consumed before the run that raised the conflict,
	// such as by the build whose conflict-fix run then needed a design ruling.
	if c, ok := p.Conflicts[itemID]; ok && (c.Status == "answered" || c.Status == "closed") {
		if c.Status == "answered" {
			return nil
		}
		// Closed means a build already consumed the answer; preserve the existing
		// retirement of the authorization used by the conflict's raising run.
		if d := p.inputDecision(c.RunID); d.Action == drainmodel.ActionRetry && d.RetryID == row.RetryID {
			return nil
		}
	}
	r := &retry{retryID: row.RetryID, SupersedesRunID: row.SupersedesRunID, requestedAt: row.RequestedAt.UnixMilli()}
	latestMatches := p.Latest[itemID] == row.SupersedesRunID ||
		(p.LatestFinished[itemID] != "" && p.LatestFinished[itemID] == row.SupersedesRunID)
	if e := p.History.Endings[row.SupersedesRunID]; !latestMatches && e.Step == runhistory.ReasonEvalFailed && e.ItemID == itemID {
		// The finished judge is the operator face's latest run, while prior runs
		// track the producer. Only that exact durable judge-to-writer link speaks.
		writer := p.History.JudgeWriters[row.SupersedesRunID]
		latestMatches = writer != "" && writer == p.Latest[itemID]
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
	judged := p.History.Judged[row.SupersedesRunID]
	gateFailed := judged && runhistory.GateResultFailed(p.History.GateResults[row.SupersedesRunID])
	if gateFailed && row.Acknowledge != runhistory.RetryAckGateFailed {
		r.Refusal = drainmodel.ReasonRetryJudged
		return r
	}
	// The unjudged branch is guarded by `!judged` so a walled run that also reached the
	// gate keeps the gate's verdict authoritative: a run can now be both judged and
	// `AttemptUnjudged`, and demanding `unjudged` here would make every acknowledgment
	// unsatisfiable (design D-RW2).
	if !judged && p.Classes[row.SupersedesRunID] == policyPkg.AttemptUnjudged && row.Acknowledge != runhistory.RetryAckUnjudged {
		r.Refusal = drainmodel.ReasonRetryUnjudged
		return r
	}
	return r
}

// indexPriorRuns answers two views of the run history the retry rule needs: every run's
// attempt class keyed by run id, and every item's latest terminal run id. The latest run is
// the last one readPriorRuns answered, which is ordered oldest first.
func indexPriorRuns(priors map[string][]policyPkg.PriorRun) (map[string]policyPkg.AttemptClass, map[string]string) {
	classes := map[string]policyPkg.AttemptClass{}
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
	if p.Tick.ItemWorktrees && id != "" && !drainmodel.IsPoolLaneName(id) && !p.Tick.OutLanes[id] {
		return true
	}
	if p.Tick.AvailableLanes == nil {
		return false
	}
	for _, lane := range *p.Tick.AvailableLanes {
		if lane == id {
			return true
		}
	}
	return false
}

func (p *planner) retainedLaneFree(id string) bool {
	return p.offersLane(id) && !p.Held[id] && !p.Assigned[id]
}

func (p *planner) retainedLaneFreeFor(id, itemID string) bool {
	if p.Tick.ItemWorktrees && id != itemID {
		return false
	}
	owner := p.WorkerLanes[id]
	return p.retainedLaneFree(id) && (owner == "" || owner == itemID)
}

func (p *planner) assignLane(lane string) {
	if p.captureStart == nil {
		p.Assigned[lane] = true
		p.Dispatched++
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
	if p.Tick.ItemWorktrees {
		if !p.Tick.ExpressBounded() {
			return
		}
		key := "desk:" + desk
		if p.ActiveExpressAgents[key] != "" || len(p.ActiveExpressAgents) >= p.Tick.ExpressLimit {
			return
		}
		if p.ActiveExpressAgents == nil {
			p.ActiveExpressAgents = map[string]string{}
		}
		p.ActiveExpressAgents[key] = desk
		return
	}
	if p.Tick.AvailableLanes == nil {
		return
	}
	for _, lane := range *p.Tick.AvailableLanes {
		if drainmodel.IsExpressLane(lane) && !p.Assigned[lane] && !p.Held[lane] && p.WorkerLanes[lane] == "" {
			p.Assigned[lane] = true
			return
		}
	}
}

// deskExpressOverflowOpen reports whether a desk past ordinary_lanes can still borrow an
// express slot, mirroring borrowExpressSlot: an unbounded express pool always has room.
func (p *planner) deskExpressOverflowOpen(desk string) bool {
	if p.Tick.ItemWorktrees {
		if !p.Tick.ExpressBounded() {
			return true
		}
		return p.ActiveExpressAgents["desk:"+desk] != "" || len(p.ActiveExpressAgents) < p.Tick.ExpressLimit
	}
	if p.Tick.AvailableLanes == nil {
		return false
	}
	for _, lane := range *p.Tick.AvailableLanes {
		if drainmodel.IsExpressLane(lane) && !p.Assigned[lane] && !p.Held[lane] && p.WorkerLanes[lane] == "" {
			return true
		}
	}
	return false
}

func isMechanicDecision(d Decision, row ItemRow) bool {
	if d.Seat == item.SeatMechanic || row.Seat == item.SeatMechanic {
		return true
	}
	return d.RunRequest != nil && d.RunRequest.Seat == item.SeatMechanic
}

func decisionBackendAndSeat(d Decision, fallbackSeat string) (string, string) {
	backend, seat := "", d.Seat
	if seat == "" {
		seat = fallbackSeat
	}
	if d.RunRequest != nil {
		backend = d.RunRequest.Backend
		if d.RunRequest.Seat != "" {
			seat = d.RunRequest.Seat
		}
	}
	return backend, seat
}

func (p *planner) deferredRunsForBackend(backend string) string {
	var runs []string
	for _, r := range p.activeRuns {
		if r.Backend == backend && r.RunID != "" {
			runs = append(runs, r.RunID)
		}
	}
	sort.Strings(runs)
	return strings.Join(runs, ", ")
}

func (p *planner) deferredRunsForSeat(seat string) string {
	var runs []string
	for _, r := range p.activeRuns {
		if r.Seat == seat && r.RunID != "" {
			runs = append(runs, r.RunID)
		}
	}
	sort.Strings(runs)
	return strings.Join(runs, ", ")
}

func (p *planner) capCheckOpen(backend, seat, runKey string, work WorkClaim) bool {
	if p.captureStart != nil {
		return true
	}
	if runKey != "" {
		if _, exists := p.activeRuns[runKey]; exists {
			return true
		}
	}
	// A zero cap is a pause: any key present in the map is capped, so a zero holds every
	// new claim on it while its active runs finish.
	if cap, capped := p.backendCaps[backend]; backend != "" && capped && p.activeByBackend[backend] >= cap {
		p.lastCapHold = fmt.Sprintf("backend cap %s (%d/%d)", backend, p.activeByBackend[backend], cap)
		p.lastCapDeferred = p.deferredRunsForBackend(backend)
		p.lastCapReason = drainmodel.ReasonBackendCapped
		return false
	}
	if cap, capped := p.seatCaps[seat]; seat != "" && capped && p.activeBySeat[seat] >= cap {
		p.lastCapHold = fmt.Sprintf("seat cap %s (%d/%d)", seat, p.activeBySeat[seat], cap)
		p.lastCapDeferred = p.deferredRunsForSeat(seat)
		p.lastCapReason = drainmodel.ReasonSeatCapped
		return false
	}
	if hold := WorkCapHoldFor(p.workCaps, p.activeRuns, work); hold.Reason != "" {
		p.lastCapHold = hold.Text
		p.lastCapDeferred = hold.Runs
		p.lastCapReason = hold.Reason
		return false
	}
	return true
}

func (p *planner) claimCapSlot(backend, seat, lane, pool, runKey string, work WorkClaim) {
	if p.captureStart != nil {
		return
	}
	if runKey == "" {
		runKey = "planned:" + lane
	}
	if _, exists := p.activeRuns[runKey]; exists {
		return
	}
	if p.activeRuns == nil {
		p.activeRuns = map[string]ActiveRun{}
	}
	if p.activeByBackend == nil {
		p.activeByBackend = map[string]int{}
	}
	if p.activeBySeat == nil {
		p.activeBySeat = map[string]int{}
	}
	p.activeRuns[runKey] = ActiveRun{
		RunID:    runKey,
		LaneID:   lane,
		ItemID:   work.ItemID,
		Backend:  backend,
		Seat:     seat,
		Pool:     pool,
		WorkKeys: work.Keys,
	}
	if backend != "" {
		p.activeByBackend[backend]++
	}
	if seat != "" {
		p.activeBySeat[seat]++
	}
}

func (p *planner) agentSlotOpen(express, isMechanic, isCommand bool, runKey string) bool {
	return p.agentSlotOpenFor(express, isMechanic, isCommand, runKey, "", "", WorkClaim{})
}

func (p *planner) agentSlotOpenFor(express, isMechanic, isCommand bool, runKey, backend, seat string, work WorkClaim) bool {
	return p.agentSlotOpenForLane(express, isMechanic, isCommand, runKey, backend, seat, "", work)
}

// capHoldReason is the reason for the hold just recorded: the cap that refused the claim, or
// agent-limit when a lane or pool count did.
func (p *planner) capHoldReason() string {
	if p.lastCapReason != "" {
		return p.lastCapReason
	}
	return drainmodel.ReasonAgentLimit
}

func (p *planner) agentSlotOpenForLane(express, isMechanic, isCommand bool, runKey, backend, seat, lane string, work WorkClaim) bool {
	p.lastCapHold = ""
	p.lastCapReason = ""
	p.lastCapDeferred = ""
	var poolOpen bool
	if isMechanic {
		poolOpen = p.mechanicAgentSlotOpen(isCommand, runKey)
	} else {
		laneShort := p.LaneShort
		poolOpen = p.ordinaryAgentSlotOpen(express, isCommand, runKey)
		if !poolOpen && !express && lane != "" && p.ordinaryAgentSlotReservedForLane(lane) {
			poolOpen = true
			p.LaneShort = laneShort
			p.lastCapHold = ""
			p.lastCapReason = ""
		}
	}
	if !poolOpen {
		return false
	}
	if isCommand {
		return true
	}
	capRunKey := runKey
	if capRunKey == "" || p.activeRuns[capRunKey].RunID == "" {
		for existingKey, active := range p.activeRuns {
			if active.LaneID == lane && lane != "" {
				capRunKey = existingKey
				break
			}
		}
	}
	return p.capCheckOpen(backend, seat, capRunKey, work)
}

func (p *planner) ordinaryAgentSlotReservedForLane(lane string) bool {
	if lane == "" {
		return false
	}
	for _, reservedLane := range p.ActiveOrdinaryAgents {
		if reservedLane == lane {
			return true
		}
	}
	return false
}

func (p *planner) claimAgentSlot(express, isMechanic, isCommand bool, lane, runKey string) {
	p.claimAgentSlotFor(express, isMechanic, isCommand, lane, runKey, "", "", WorkClaim{})
}

func (p *planner) claimAgentSlotFor(express, isMechanic, isCommand bool, lane, runKey, backend, seat string, work WorkClaim) {
	if isMechanic {
		p.claimMechanicAgentSlot(isCommand, lane, runKey)
	} else {
		p.claimOrdinaryAgentSlot(express, isCommand, lane, runKey)
	}
	if !isCommand {
		pool := "ordinary"
		if isMechanic {
			pool = "mechanic"
		} else if express || drainmodel.IsExpressLane(lane) {
			pool = "express"
		} else if strings.HasPrefix(lane, "desk-") {
			pool = "desk"
		}
		p.claimCapSlot(backend, seat, lane, pool, runKey, work)
	}
}

func (p *planner) decisionProbeBackends(d Decision) []string {
	nodes := ParallelNodes(d)
	var backends []string
	for _, n := range nodes {
		if CommandStage(n) || n.RunRequest == nil {
			continue
		}
		if n.RunRequest.RunID != "" {
			if _, finished := p.Classes[n.RunRequest.RunID]; finished {
				continue
			}
		}
		b := n.RunRequest.Backend
		if b != "" && b != "command" {
			backends = append(backends, b)
		}
	}
	return backends
}

func (p *planner) reopenGateHoldForDecision(d Decision) (string, bool) {
	if len(p.reopenSlots) == 0 {
		return "", false
	}
	counts := map[string]int{}
	for _, b := range p.decisionProbeBackends(d) {
		counts[b]++
		if slots, gated := p.reopenSlots[b]; gated && counts[b] > slots {
			return b, true
		}
	}
	return "", false
}

func (p *planner) claimReopenProbesForDecision(d Decision) {
	if p.captureStart != nil || len(p.reopenSlots) == 0 {
		return
	}
	for _, b := range p.decisionProbeBackends(d) {
		if slots, gated := p.reopenSlots[b]; gated && slots > 0 {
			p.reopenSlots[b] = slots - 1
		}
	}
}

func (p *planner) reopenGateHeld(backend string) bool {
	if backend == "" || len(p.reopenSlots) == 0 {
		return false
	}
	slots, gated := p.reopenSlots[backend]
	return gated && slots <= 0
}

func (p *planner) claimReopenProbe(backend string) {
	if p.captureStart != nil || backend == "" || len(p.reopenSlots) == 0 {
		return
	}
	if slots, gated := p.reopenSlots[backend]; gated && slots > 0 {
		p.reopenSlots[backend] = slots - 1
	}
}

func (p *planner) agentSlotDeferredBy(isMechanic bool) string {
	if p.lastCapDeferred != "" {
		return p.lastCapDeferred
	}
	if isMechanic {
		return runhistory.ActiveOrdinaryAgentSummary(p.activeMechanicAgents)
	}
	return runhistory.ActiveOrdinaryAgentSummary(p.ActiveOrdinaryAgents)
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
	p.lastCapHold = fmt.Sprintf("mechanic pool cap (%d/%d)", len(p.activeMechanicAgents), limit)
	return false
}

func (p *planner) renameClaimedAgentSlot(oldKey, newKey string) {
	if oldKey == "" || newKey == "" || oldKey == newKey {
		return
	}
	for _, m := range []map[string]string{p.activeMechanicAgents, p.ActiveOrdinaryAgents, p.ActiveExpressAgents} {
		if lane, ok := m[oldKey]; ok {
			delete(m, oldKey)
			m[newKey] = lane
		}
	}
	if ar, ok := p.activeRuns[oldKey]; ok {
		delete(p.activeRuns, oldKey)
		ar.RunID = newKey
		p.activeRuns[newKey] = ar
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

func (p *planner) ordinaryAgentLimit() int {
	limit := p.RunningAgentLimit
	if p.Tick.ItemWorktrees && limit == 0 && p.Tick.AvailableLanes != nil {
		limit = ordinaryLaneCount(*p.Tick.AvailableLanes)
	}
	return limit
}

func (p *planner) ordinaryAgentSlotOpen(express, isCommand bool, runKey string) bool {
	if p.expressCapped(express, isCommand) {
		if runKey != "" && p.ActiveExpressAgents[runKey] != "" {
			return true
		}
		if p.Tick.ExpressLimit > 0 {
			if len(p.ActiveExpressAgents) < p.Tick.ExpressLimit {
				return true
			}
			// Express capacity is bonus capacity on top of ordinary_lanes (OQ-QB3):
			// when ordinary lanes have idle slots, allow express work to use them
			// up to ordinaryLimit + ExpressLimit combined.
			if len(p.ActiveOrdinaryAgents)+len(p.ActiveExpressAgents) < p.ordinaryAgentLimit()+p.Tick.ExpressLimit {
				return true
			}
		}
		p.LaneShort = true
		p.lastCapHold = fmt.Sprintf("express pool cap (%d/%d)", len(p.ActiveExpressAgents), p.Tick.ExpressLimit)
		p.lastCapDeferred = runhistory.ActiveOrdinaryAgentSummary(p.ActiveExpressAgents)
		return false
	}
	if p.captureStart != nil || express || isCommand {
		return true
	}
	if runKey != "" && p.ActiveOrdinaryAgents[runKey] != "" {
		return true
	}
	limit := p.ordinaryAgentLimit()
	busy := len(p.ActiveOrdinaryAgents) - p.activeOrdinaryJudges() + int(p.documentDeskCount())
	if busy < limit {
		return true
	}
	p.LaneShort = true
	if limit > 0 {
		p.lastCapHold = fmt.Sprintf("ordinary pool cap (%d/%d)", busy, limit)
	}
	return false
}

// expressCapped reports whether an express start is bounded by [lanes] express: only in
// item-worktree mode, where express work has no express-* directory to bound it.
func (p *planner) expressCapped(express, isCommand bool) bool {
	return express && !isCommand && p.captureStart == nil && p.Tick.ItemWorktrees && p.Tick.ExpressBounded()
}

func (p *planner) activeOrdinaryJudges() int {
	count := 0
	for runKey := range p.ActiveOrdinaryAgents {
		if p.activeJudgeAgents[runKey] != "" {
			count++
		}
	}
	return count
}

func (p *planner) judgeAgentSlotOpen(isCommand bool, runKey, backend, seat string, work WorkClaim) bool {
	p.lastCapHold = ""
	p.lastCapReason = ""
	p.lastCapDeferred = ""
	if isCommand {
		return true
	}
	if runKey == "" || p.activeJudgeAgents[runKey] == "" {
		if len(p.activeJudgeAgents) >= 1 {
			p.lastCapHold = "judge pool cap (1/1)"
			p.lastCapDeferred = runhistory.ActiveOrdinaryAgentSummary(p.activeJudgeAgents)
			return false
		}
	}
	return p.capCheckOpen(backend, seat, runKey, work)
}

func (p *planner) claimJudgeAgentSlot(lane, runKey, backend, seat string, work WorkClaim) {
	if p.captureStart != nil || runKey == "" {
		return
	}
	if p.activeJudgeAgents == nil {
		p.activeJudgeAgents = map[string]string{}
	}
	p.activeJudgeAgents[runKey] = lane
	p.claimCapSlot(backend, seat, lane, "ordinary", runKey, work)
}

func (p *planner) claimOrdinaryAgentSlot(express, isCommand bool, lane, runKey string) {
	if p.expressCapped(express, isCommand) && !strings.HasPrefix(lane, "desk-") {
		if p.ActiveExpressAgents == nil {
			p.ActiveExpressAgents = map[string]string{}
		}
		if runKey == "" {
			runKey = "planned:" + lane
		}
		p.ActiveExpressAgents[runKey] = lane
		return
	}
	if p.captureStart != nil || express || isCommand || drainmodel.IsExpressLane(lane) || strings.HasPrefix(lane, "desk-") {
		return
	}
	if p.ActiveOrdinaryAgents == nil {
		p.ActiveOrdinaryAgents = map[string]string{}
	}
	if runKey == "" {
		runKey = "planned:" + lane
	}
	p.ActiveOrdinaryAgents[runKey] = lane
}

func (p *planner) exclusiveStartHold(itemID string, exclusive bool) (string, string) {
	if p.captureStart != nil || len(p.exclusiveByID) == 0 {
		return "", ""
	}
	if otherExcl := FilterExclusiveBlockers(p.activeExclusiveList, itemID); len(otherExcl) > 0 {
		return drainmodel.ReasonExclusiveActive, strings.Join(otherExcl, ", ")
	}
	if p.exclusiveBarrier != "" && p.exclusiveBarrier != itemID {
		return drainmodel.ReasonExclusiveWaiting, p.exclusiveBarrier
	}
	if exclusive {
		if busy := FilterExclusiveBlockers(p.exclusiveBusyList, itemID); len(busy) > 0 {
			if p.exclusiveBarrier == "" {
				p.exclusiveBarrier = itemID
			}
			return drainmodel.ReasonExclusiveBusy, strings.Join(busy, ", ")
		}
	}
	return "", ""
}

func (p *planner) recordPlannedStart(itemID string, exclusive bool, runKey string) {
	if p.captureStart != nil || len(p.exclusiveByID) == 0 {
		return
	}
	label := ExclusiveRunLabel(runKey, itemID, "", itemID)
	entry := ExclusiveBlocker{Label: label, ItemID: itemID}
	p.exclusiveBusyList = append(p.exclusiveBusyList, entry)
	if exclusive {
		p.activeExclusiveList = append(p.activeExclusiveList, entry)
	}
}

// unleasedKeptWithoutWorktree reports a kept candidate that holds no live lease and whose
// item worktree is gone. Under item worktrees such a reservation protects no checkout, so it
// does not hold its lane for dispatch. Without a snapshot the lane stays held.
func unleasedKeptWithoutWorktree(tick Pass, work *PendingWork, leased bool) bool {
	if !tick.ItemWorktrees || tick.WorktreeSnapshot == nil || work.Candidate == nil || work.LaneKeepReason == "" || leased {
		return false
	}
	u, ok := tick.WorktreeSnapshot.Items[work.Decision.ItemID]
	return !ok || !u.HasWorktree
}

func (p *planner) needsNewWorktree(itemID string) bool {
	if !p.Tick.ItemWorktrees || p.Tick.WorktreeSnapshot == nil || itemID == "" {
		return false
	}
	if drainmodel.IsPoolLaneName(itemID) {
		return false
	}
	if u, ok := p.Tick.WorktreeSnapshot.Items[itemID]; ok && u.HasWorktree {
		return false
	}
	if p.Assigned[itemID] {
		return false
	}
	return true
}

func (p *planner) worktreeBoundReached(itemID string) (bool, string) {
	if !p.needsNewWorktree(itemID) {
		return false, ""
	}
	snap := p.Tick.WorktreeSnapshot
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
	if p.InputDecisionReader != nil {
		return fn(p.InputDecisionReader)
	}
	if p.readTx != nil {
		return p.readTx(fn)
	}
	return nil
}

func (p *planner) worktreeBoundMover() string {
	if len(p.ActiveOrdinaryAgents) > 0 {
		return runhistory.ActiveOrdinaryAgentSummary(p.ActiveOrdinaryAgents)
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
				mover = runhistory.ActiveOrdinaryAgentSummary(runs)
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
				mover = runhistory.ActiveOrdinaryAgentSummary(runs)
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
	if itemID == "" || p.Assigned[itemID] || p.Held[itemID] || p.Tick.OutLanes[itemID] {
		return "", false
	}
	if owner := p.WorkerLanes[itemID]; owner != "" && owner != itemID {
		return "", false
	}
	return itemID, true
}

func (p *planner) freeLaneForItem(itemID string, express bool) (string, bool) {
	if p.Tick.ItemWorktrees {
		return p.itemLane(itemID)
	}
	return p.freeLane(express)
}

func (p *planner) freeLane(express ...bool) (string, bool) {
	if p.captureStart != nil {
		return "", true
	}
	if len(express) > 0 && express[0] {
		for _, lane := range *p.Tick.AvailableLanes {
			if drainmodel.IsExpressLane(lane) && !p.Assigned[lane] && !p.Held[lane] && p.WorkerLanes[lane] == "" {
				return lane, true
			}
		}
	}
	for _, lane := range *p.Tick.AvailableLanes {
		if strings.HasPrefix(lane, "desk-") || drainmodel.IsExpressLane(lane) {
			continue
		}
		if p.Assigned[lane] || p.WorkerLanes[lane] != "" {
			continue
		}
		if p.Held[lane] {
			continue
		}
		return lane, true
	}
	p.LaneShort = true
	return "", false
}

// freeLaneOverLaterReservation lets a waiting finished candidate take a free lane
// whose worker-lane reservation belongs to an item placed after it in queue order,
// when no unreserved eligible lane is free.
func (p *planner) freeLaneOverLaterReservation(express bool, itemOrder map[string]int, before int) (string, bool) {
	if p.captureStart != nil {
		return "", true
	}
	if p.Tick.ItemWorktrees {
		return "", false
	}
	takes := func(lane string) bool {
		if p.Assigned[lane] || p.Held[lane] {
			return false
		}
		owner := p.WorkerLanes[lane]
		if owner == "" {
			return true
		}
		pos, ok := itemOrder[owner]
		return ok && pos > before
	}
	if express {
		for _, lane := range *p.Tick.AvailableLanes {
			if drainmodel.IsExpressLane(lane) && takes(lane) {
				return lane, true
			}
		}
	}
	for _, lane := range *p.Tick.AvailableLanes {
		if strings.HasPrefix(lane, "desk-") || drainmodel.IsExpressLane(lane) {
			continue
		}
		if takes(lane) {
			return lane, true
		}
	}
	return "", false
}

func (p *planner) requestForItem(item ItemRow, laneID, backendName string) *run.Request {
	if item.Command != nil {
		return commandRequest(*item.Command, item.ItemID, laneID, drainmodel.AttemptRunID(item.ItemID, p.nextAttempt(item.ItemID)))
	}
	return p.request(item.ItemID, laneID, backendName)
}

// request is the complete run.request a dispatch carries: design §5.6's field list,
// built from the backend the item's attempt resolved to.
func (p *planner) request(itemID, laneID, backendName string) *run.Request {
	return p.Policy.Request(itemID, laneID, drainmodel.AttemptRunID(itemID, p.nextAttempt(itemID)), backendName)
}

func (p *planner) nextAttempt(id string) int {
	if n := p.Attempts[id]; n > 0 {
		return n
	}
	return freshPriorCount(p.Priors[id]) + 1
}

// freshPriorCount counts the priors that opened an attempt. A resumed run shares its
// returned run's attempt, so it is not counted.
func freshPriorCount(priors []policyPkg.PriorRun) int {
	n := 0
	for _, prior := range priors {
		if !drainmodel.IsResumedRunID(prior.RunID) {
			n++
		}
	}
	return n
}

func (p *planner) nextPostLandingAttempt(id string) int {
	return p.postLandingAttemptFor(id, p.nextAttempt(id))
}

func (p *planner) postLandingAttemptFor(id string, attempt int) int {
	if attempt <= 0 {
		return 0
	}
	landed := p.LandedAttempts[id]
	result := attempt
	if landed > 0 {
		if attempt <= landed {
			return 1
		}
		result = attempt - landed
	}
	for ordinal := range p.SplitCallAttempts[id] {
		if ordinal > landed && ordinal < attempt {
			result--
		}
	}
	if result < 1 {
		return 1
	}
	return result
}

func readSplitCallDesignAttempts(r *store.Reader, itemIDs []string) (map[string]map[int]bool, error) {
	out := map[string]map[int]bool{}
	if len(itemIDs) == 0 {
		return out, nil
	}
	const chunk = 400
	for start := 0; start < len(itemIDs); start += chunk {
		end := min(start+chunk, len(itemIDs))
		batch := itemIDs[start:end]
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		rows, err := r.Query(`SELECT item_id, design_run_id FROM split_calls
			WHERE item_id IN (`+strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")+`)
			AND design_run_id <> ''`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var itemID, runID string
			if err := rows.Scan(&itemID, &runID); err != nil {
				rows.Close()
				return nil, err
			}
			if attempt := drainmodel.AttemptFromRunID(itemID, runID); attempt > 0 {
				if out[itemID] == nil {
					out[itemID] = map[int]bool{}
				}
				out[itemID][attempt] = true
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	for start := 0; start < len(itemIDs); start += chunk {
		end := min(start+chunk, len(itemIDs))
		batch := itemIDs[start:end]
		args := make([]any, 0, len(batch)+1)
		args = append(args, AuxiliaryAttemptKind)
		for _, id := range batch {
			args = append(args, id)
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		rows, err := r.Query(`SELECT object_id, json_extract(payload,'$.run_id') FROM events
			WHERE kind=? AND object_id IN (`+placeholders+`) AND json_valid(payload) AND json_extract(payload,'$.family')='split-call'
			AND COALESCE(json_extract(payload,'$.run_id'),'') <> ''`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var itemID, runID string
			if err := rows.Scan(&itemID, &runID); err != nil {
				rows.Close()
				return nil, err
			}
			if attempt := drainmodel.AttemptFromRunID(itemID, runID); attempt > 0 {
				if out[itemID] == nil {
					out[itemID] = map[int]bool{}
				}
				out[itemID][attempt] = true
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return out, nil
}

func readLandedAttemptsForItems(r *store.Reader, itemIDs []string) (map[string]int, error) {
	out := map[string]int{}
	if len(itemIDs) == 0 {
		return out, nil
	}
	type landedRef struct {
		seq   int64
		runID string
	}
	latest := map[string]landedRef{}
	const chunk = 400
	for start := 0; start < len(itemIDs); start += chunk {
		end := min(start+chunk, len(itemIDs))
		batch := itemIDs[start:end]
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		values := strings.TrimSuffix(strings.Repeat("(?),", len(batch)), ",")
		rows, err := r.Query(`WITH want(id) AS (VALUES `+values+`)
			SELECT e.seq, want.id, COALESCE(json_extract(e.payload, '$.run_id'), '')
			FROM want
			CROSS JOIN events e ON e.kind = 'land.landing'
			  AND json_valid(e.payload)
			  AND json_extract(e.payload, '$.result') = 'landed'
			  AND COALESCE(NULLIF(json_extract(e.payload, '$.item_id'), ''), CASE WHEN e.object_type = 'item' THEN e.object_id ELSE '' END) = want.id
			ORDER BY e.seq DESC`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var seq int64
			var itemID, runID string
			if err := rows.Scan(&seq, &itemID, &runID); err != nil {
				rows.Close()
				return nil, err
			}
			if prev, seen := latest[itemID]; !seen || seq > prev.seq {
				latest[itemID] = landedRef{seq: seq, runID: runID}
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}

	for itemID, ref := range latest {
		if n := drainmodel.AttemptFromRunID(itemID, ref.runID); n > 0 {
			out[itemID] = n
			continue
		}
		var allocAttempt int
		if err := r.QueryRow(`SELECT COALESCE(MAX(CAST(json_extract(payload, '$.attempt') AS INTEGER)), 0) FROM events WHERE kind = 'run.allocate' AND json_valid(payload) AND json_extract(payload, '$.item_id') = ? AND seq < ?`, itemID, ref.seq).Scan(&allocAttempt); err != nil {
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
func readAttemptInputs(r *store.Reader, hasNodes bool, id string, priors []policyPkg.PriorRun, byRun map[string]*PendingWork) (int, int, error) {
	var count int
	if hasNodes {
		// Claiming a node writes node_runs before a run exists. Neither a
		// claim nor its supersession is evidence that an attempt ran.
		if err := r.QueryRow(`SELECT COALESCE(MAX(n.attempt),0) FROM node_runs n
 JOIN runs r ON r.run_id=n.run_id AND r.item_id=n.item_id WHERE n.item_id=?`, id).Scan(&count); err != nil {
			return 0, 0, storelog.ReadFailure(err)
		}
	}
	ids, err := readRunIDs(r, id)
	if err != nil {
		return 0, 0, storelog.ReadFailure(err)
	}
	next, nodeCount := computeAttemptInputs(id, count, priors, ids, byRun)
	return next, nodeCount, nil
}

func computeAttemptInputs(id string, count int, priors []policyPkg.PriorRun, ids []string, byRun map[string]*PendingWork) (int, int) {
	// Run ordinals identify executions; the pilot rung is independent and comes
	// from committed, attributable rejections in ReadPilotRung.
	// A run that is not a node run (a design run for a block conflict is named
	// run-<item>-a<N>) still holds its ordinal, so the next attempt is past it.
	maxAttempt := count
	for _, prior := range priors {
		if n := drainmodel.AttemptFromRunID(id, prior.RunID); n > maxAttempt {
			maxAttempt = n
		}
	}
	for _, runID := range ids {
		// Judged non-node runs can be absent from priors. Also, an inline
		// landing repair's ID encodes its parent's attempt, not the ordinal
		// its dispatch and settlement used. Read that ordinal from its handoff.
		if n := drainmodel.AttemptFromRunID(id, runID); n > maxAttempt {
			maxAttempt = n
		}
		if work := byRun[runID]; work != nil && work.Decision.Attempt > maxAttempt {
			maxAttempt = work.Decision.Attempt
		}
	}
	next := maxAttempt + 1
	if count == 0 && freshPriorCount(priors)+1 > next {
		// With no node runs the count of prior runs is the ordinal, as it always was;
		// a run id ordinal can only move it further. A resumed run adds no ordinal.
		next = freshPriorCount(priors) + 1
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
			if runhistory.TerminalRunStates[state] {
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
	return readScopedRunIDs(r, itemIDs, false)
}

func readScopedRunIDs(r *store.Reader, itemIDs []string, dispatchOnly bool) ([]string, error) {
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

			values := strings.TrimSuffix(strings.Repeat("(?),", len(batch)), ",")
			for _, kindLiteral := range []string{`'drain.started'`, `'drain.node-advanced'`, `'drain.graph-changed'`} {
				sRows, err := r.Query(`WITH want(id) AS (VALUES `+values+`)
					SELECT e.object_id FROM want
					CROSS JOIN events e ON e.kind=`+kindLiteral+` AND json_valid(e.payload) AND json_extract(e.payload,'$.decision.item_id') = want.id`, args...)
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

			if dispatchOnly {
				continue
			}
			// Judge refusals and judge requests are recorded on the judge run's object_id,
			// which may not appear in runs, dispatches, or dispatch.started.
			jRefRows, err := r.Query(`WITH want(id) AS (VALUES `+values+`)
				SELECT e.object_id FROM want
				CROSS JOIN events e ON e.kind='drain.refusal' AND json_valid(e.payload) AND json_extract(e.payload,'$.item_id') = want.id
				WHERE e.object_type='run'`, args...)
			if err != nil {
				return nil, err
			}
			for jRefRows.Next() {
				var id sql.NullString
				if err := jRefRows.Scan(&id); err != nil {
					jRefRows.Close()
					return nil, err
				}
				if id.Valid {
					add(id.String)
				}
			}
			if err := jRefRows.Err(); err != nil {
				jRefRows.Close()
				return nil, err
			}
			jRefRows.Close()

			jRows, err := r.Query(`WITH want(id) AS (VALUES `+values+`)
				SELECT e.object_id FROM want
				CROSS JOIN events e ON e.kind='drain.judge.request' AND json_valid(e.payload) AND json_extract(e.payload,'$.item_id') = want.id
				WHERE e.object_type='run'`, args...)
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
	if dispatchOnly {
		return out, nil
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
			wBatchArgs := make([]any, len(batch))
			for i, id := range batch {
				wBatchArgs[i] = id
			}
			values := strings.TrimSuffix(strings.Repeat("(?),", len(batch)), ",")
			// Refusals with item_id were already matched above via events_drain_refusal_item.
			// Probe only item_id-less refusals (NULL or '') via events_drain_refusal_writer.
			wRefRows, err := r.Query(`WITH want(id) AS (VALUES `+values+`)
				SELECT e.object_id FROM want
				CROSS JOIN events e ON e.kind='drain.refusal' AND json_valid(e.payload) AND json_extract(e.payload,'$.writer_run_id') = want.id
				WHERE e.object_type='run' AND COALESCE(json_extract(e.payload,'$.item_id'), '') = ''`, wBatchArgs...)
			if err != nil {
				return nil, err
			}
			for wRefRows.Next() {
				var id sql.NullString
				if err := wRefRows.Scan(&id); err != nil {
					wRefRows.Close()
					return nil, err
				}
				if id.Valid {
					add(id.String)
				}
			}
			if err := wRefRows.Err(); err != nil {
				wRefRows.Close()
				return nil, err
			}
			wRefRows.Close()

			wRows, err := r.Query(`WITH want(id) AS (VALUES `+values+`)
				SELECT e.object_id FROM want
				CROSS JOIN events e ON e.kind='drain.judge.request' AND json_valid(e.payload) AND json_extract(e.payload,'$.writer_run_id') = want.id
				WHERE e.object_type='run'`, wBatchArgs...)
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
	return out, nil
}

// filterActiveRunIDs removes terminal runs from a candidate run-ID list so
// readInputDecisionsForRuns only batch-preloads active runs; terminal runs still
// fall back lazily in planner.inputDecision when explicitly requested.
func filterActiveRunIDs(r *store.Reader, runIDs []string) ([]string, error) {
	if r == nil || len(runIDs) == 0 {
		return nil, nil
	}
	terminal := make(map[string]bool, len(runIDs))
	const chunk = 400
	for start := 0; start < len(runIDs); start += chunk {
		end := min(start+chunk, len(runIDs))
		batch := runIDs[start:end]
		args := make([]any, 0, len(batch)+3)
		args = append(args, run.StateExited, run.StateFailedToStart, run.StateTimedOut)
		for _, id := range batch {
			args = append(args, id)
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		rows, err := r.Query(`SELECT run_id FROM runs WHERE state IN (?,?,?) AND run_id IN (`+placeholders+`)`, args...)
		if err != nil {
			return nil, storelog.ReadFailure(err)
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, storelog.ReadFailure(err)
			}
			terminal[id] = true
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, storelog.ReadFailure(err)
		}
		rows.Close()
	}
	active := make([]string, 0, len(runIDs))
	for _, id := range runIDs {
		if id != "" && !terminal[id] {
			active = append(active, id)
		}
	}
	return active, nil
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
	if d, ok := p.InputDecisions[runID]; ok {
		return d
	}
	if (p.InputDecisionReader == nil && p.readTx == nil) || p.InputDecisionsLoaded[runID] {
		return Decision{}
	}
	if p.InputDecisionsLoaded == nil {
		p.InputDecisionsLoaded = map[string]bool{}
	}
	p.InputDecisionsLoaded[runID] = true
	var payload []byte
	var d Decision
	if err := p.withReader(func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT payload FROM events WHERE object_id = ? AND +kind = ? ORDER BY seq DESC LIMIT 1`, runID, runhistory.InputRecordedKind).Scan(&payload); err != nil {
			return err
		}
		if err := json.Unmarshal(payload, &d); err != nil {
			return err
		}
		return HydrateDecision(r, &d)
	}); err != nil {
		return Decision{}
	}
	if p.InputDecisions == nil {
		p.InputDecisions = map[string]Decision{}
	}
	p.InputDecisions[runID] = d
	return d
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

func readFiledRequestWordsForItems(r *store.Reader, itemIDs []string) (map[string]string, error) {
	out := map[string]string{}
	if len(itemIDs) == 0 {
		return out, nil
	}
	var present int
	if err := r.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name='request_words'`).Scan(&present); err != nil || present == 0 {
		return out, err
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
		rows, err := r.Query(`SELECT item_id, words FROM request_words WHERE item_id IN (`+placeholders+`)`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id string
			var raw []byte
			if err := rows.Scan(&id, &raw); err != nil {
				rows.Close()
				return nil, err
			}
			out[id] = string(raw)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return out, nil
}
func attemptForInterruption(priors []policyPkg.PriorRun) attempt {
	return attempt{backend: priors[len(priors)-1].Backend}
}

func (p *planner) attempt(row ItemRow) attempt {
	var a attempt
	if p.Policy == nil {
		return a
	}
	priors := p.Priors[row.ItemID]
	if len(priors) == 0 || priors[len(priors)-1].Class != policyPkg.AttemptInfrastructure {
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

func backendMissingReason(seat, backend string) string {
	if seat == "" {
		return fmt.Sprintf("%s: backend %s is not in the policy", drainmodel.ReasonBackendMissing, backend)
	}
	return fmt.Sprintf("%s: seat %s needs backend %s, which is not in the policy", drainmodel.ReasonBackendMissing, seat, backend)
}

// checkOverrides refuses a policy whose override map names an item the store does not
// hold. It is the half of the override check that needs the item set; Policy.Check refuses
// the half that does not (an unknown backend name).
func checkOverrides(policy *policyPkg.Policy, items map[string]string) error {
	if policy == nil {
		return nil
	}
	for itemID := range policy.Overrides {
		if _, ok := items[itemID]; !ok {
			return drainmodel.Usagef("the policy overrides item %q, which the store does not hold: a stale override is refused rather than ignored", itemID)
		}
	}
	return nil
}

func nodeSessionIdentity(d *Decision) (itemID, nodeID, seat, backend, route string, ok bool) {
	if d == nil || d.RunRequest == nil || d.RunRequest.Backend == "command" {
		return "", "", "", "", "", false
	}
	nodeID = d.RunRequest.NodeID
	if d.Workflow != nil && d.NodeIndex >= 0 && d.NodeIndex < len(d.Workflow.Stages) {
		nodeID = d.Workflow.Stages[d.NodeIndex].ID
	}
	seat = d.Seat
	if seat == "" {
		seat = d.RunRequest.Seat
	}
	if d.ItemID == "" || nodeID == "" || seat == "" || d.RunRequest.Backend == "" {
		return "", "", "", "", "", false
	}
	return d.ItemID, nodeID, seat, d.RunRequest.Backend, d.RunRequest.Route(), true
}

func bindNodeSession(r *store.Reader, root string, d *Decision) error {
	itemID, nodeID, seat, backend, route, ok := nodeSessionIdentity(d)
	if !ok {
		return nil
	}
	// Authorized retries start a fresh attempt. An in-flight same-run Resume
	// continues its own session. Neither may reuse an earlier graph binding.
	if d.Action == drainmodel.ActionRetry || d.BreakerRetryBrief != "" || d.RunRequest.FreshSession || d.RunRequest.Resume {
		return nil
	}
	if d.Returned != nil && d.WorkerSessionReason != "resumed-worker" {
		return nil
	}
	binding, err := flowgraph.ReadNodeSession(r, itemID, nodeID, seat, backend, route)
	if err != nil {
		return err
	}
	if binding != nil {
		amended, err := flowgraph.AmendedSince(r, binding)
		if err != nil {
			return err
		}
		if amended {
			// The bound session judged or built against criteria an amendment has since
			// replaced; it must start fresh on the amended brief.
			return nil
		}
		d.NodeSession = binding
		d.RunRequest.SessionTurn = true
		if d.RunRequest.ResumePrompt == "" {
			d.RunRequest.ResumePrompt = nodeSessionDeltaPrompt(root, d, binding)
		}
		if seat == "design" {
			d.RunRequest.ResumePrompt = flowgraph.AppendConflictContinuationPayload(d.RunRequest.ResumePrompt, root, d.RunRequest.RunID, d.BlockConflict)
		}
		return nil
	}
	prior, err := flowgraph.ReadPriorNodeSession(r, itemID, nodeID, seat, backend, route)
	if err != nil {
		return err
	}
	if prior != nil {
		d.SessionHandoff = fmt.Sprintf("Compact handoff from the prior %s route: continue node %s from run %s. Review the current checkout, the new brief's requirements, and report %s before proceeding.", prior.Route, nodeID, prior.LastRunID, prior.TranscriptLocator)
		if d.RunRequest.ResumePrompt == "" {
			d.RunRequest.ResumePrompt = d.SessionHandoff
		}
	}
	return nil
}

func nodeSessionDeltaPrompt(root string, d *Decision, binding *flowgraph.NodeSessionBinding) string {
	prompt := "Continue the same attempt for node " + binding.NodeID + " in this session from your prior run " + binding.LastRunID + ". Review only the current delta before acting."
	if d.Returned != nil {
		prompt += " Prior verdict: " + strings.TrimSpace(d.Returned.Detail)
	} else if excerpt := readContinuationReportExcerpt(d.PreviousReport, 4096); excerpt != "" {
		prompt += "\n\nNew input from prior node report:\n\n" + excerpt
	}
	prompt += " Inspect the current checkout and changed requirements; do not replay the original brief."
	if root != "" && d.RunRequest != nil && d.RunRequest.RunID != "" && d.Workflow != nil && d.NodeIndex >= 0 && d.NodeIndex < len(d.Workflow.Stages) {
		prompt += "\n" + flowgraph.ContinuationOutputsNotice(nodeOutputsDir(root, d.RunRequest.RunID), binding.LastRunID, d.Workflow.Stages[d.NodeIndex])
	}
	return prompt
}

func readContinuationReportExcerpt(path string, maxBytes int) string {
	if path == "" || maxBytes <= 0 {
		return ""
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	truncated := len(raw) > maxBytes
	if truncated {
		raw = raw[:maxBytes]
	}
	text := strings.TrimSpace(string(raw))
	if text == "" {
		return ""
	}
	if truncated {
		text += "\n...[truncated]"
	}
	return text
}

func applyNodeSessionBindings(r *store.Reader, root string, envelopes []record.Envelope) error {
	for i := range envelopes {
		var d Decision
		if err := json.Unmarshal(envelopes[i].Payload, &d); err != nil {
			return err
		}
		if err := bindNodeSession(r, root, &d); err != nil {
			return err
		}
		for j := range d.Parallel {
			if err := bindNodeSession(r, root, &d.Parallel[j]); err != nil {
				return err
			}
		}
		body, err := json.Marshal(d)
		if err != nil {
			return err
		}
		envelopes[i].Payload = body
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
		return record.Envelope{}, drainmodel.Internalf("encoding the decision for %q: %v", decision.ItemID, err)
	}
	return record.Envelope{
		RecordVersion: record.SupportedVersion,
		Kind:          drainmodel.DecisionKind,
		ID:            decision.DecisionID,
		Producer:      record.Producer{System: record.System, Utility: drainmodel.Utility, Version: drainmodel.Version},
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
	closeReasonCol := "''"
	kindCol := "''"
	intakeSourceCol := "''"
	repairKindCol := "''"
	categoryCol := "''"
	milestoneCol := "''"
	trunkRepairCol := "0"
	roadmapFileCol := "''"
	timeoutCol := "0"
	if r != nil {
		if hasTimeout, err := hasItemsColumn(r, "timeout_ms"); err != nil {
			return "", storelog.ReadFailure(err)
		} else if hasTimeout {
			timeoutCol = "COALESCE(timeout_ms, 0)"
		}
		var hasSchedule bool
		if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('items') WHERE name = 'due_at')`).Scan(&hasSchedule); err != nil {
			return "", storelog.ReadFailure(err)
		}
		if hasSchedule {
			dueCols = "due_at, recur_interval_ms"
		}
		var hasFinding bool
		if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('items') WHERE name = 'finding')`).Scan(&hasFinding); err != nil {
			return "", storelog.ReadFailure(err)
		}
		if hasFinding {
			findingCol = "COALESCE(finding, '') != ''"
		}
		if hasCloseReason, err := hasItemsColumn(r, "close_reason"); err != nil {
			return "", err
		} else if hasCloseReason {
			closeReasonCol = "COALESCE(close_reason, '')"
		}
		hasKind, err := hasItemsKindColumn(r)
		if err != nil {
			return "", storelog.ReadFailure(err)
		}
		if hasKind {
			kindCol = "COALESCE(kind, '')"
		}
		hasIntakeSource, err := hasItemsColumn(r, "intake_source")
		if err != nil {
			return "", storelog.ReadFailure(err)
		}
		if hasIntakeSource {
			intakeSourceCol = "COALESCE(intake_source, '')"
		}
		if hasRepairKind, err := hasItemsColumn(r, "repair_kind"); err != nil {
			return "", storelog.ReadFailure(err)
		} else if hasRepairKind {
			repairKindCol = "COALESCE(repair_kind, '')"
		}
		if hasCat, err := hasItemsColumn(r, "category"); err != nil {
			return "", storelog.ReadFailure(err)
		} else if hasCat {
			categoryCol = "COALESCE(category, '')"
		}
		if hasMS, err := hasItemsColumn(r, "roadmap_milestone"); err != nil {
			return "", storelog.ReadFailure(err)
		} else if hasMS {
			milestoneCol = "COALESCE(roadmap_milestone, '')"
		}
		if hasTR, err := hasItemsColumn(r, "trunk_repair"); err != nil {
			return "", storelog.ReadFailure(err)
		} else if hasTR {
			trunkRepairCol = "COALESCE(trunk_repair, 0)"
		}
		if hasRF, err := hasItemsColumn(r, "roadmap_file"); err != nil {
			return "", storelog.ReadFailure(err)
		} else if hasRF {
			roadmapFileCol = "COALESCE(roadmap_file, '')"
		}
	}
	return `SELECT item_id, ` + kindCol + `, ` + intakeSourceCol + `, ` + repairKindCol + `, ` + categoryCol + `, ` + milestoneCol + `, ` + trunkRepairCol + `, COALESCE(title, ''), state, ` + closeReasonCol + `, COALESCE(rank, ''), COALESCE(allowed_paths, ''), COALESCE(design_doc, ''),
	        COALESCE(seat, ''), COALESCE(workflow, ''), COALESCE(judge_mode, ''), COALESCE(express, 0), COALESCE(exclusive, 0), COALESCE(workflow_args, ''), COALESCE(body_ref, ''), ` + dueCols + `, ` + findingCol + `, ` + roadmapFileCol + `, ` + timeoutCol + ` FROM items `, nil
}

func scanItemRow(scanner interface{ Scan(...any) error }) (ItemRow, error) {
	var row ItemRow
	var allowed, args string
	var dueAt, recurIntervalMs sql.NullInt64
	if err := scanner.Scan(&row.ItemID, &row.Kind, &row.IntakeSource, &row.RepairKind, &row.Category, &row.RoadmapMilestone, &row.TrunkRepair, &row.Title, &row.State, &row.CloseReason, &row.Rank, &allowed, &row.DesignDoc, &row.Seat, &row.Workflow, &row.JudgeMode, &row.Express, &row.Exclusive, &args, &row.BodyRef, &dueAt, &recurIntervalMs, &row.HasFinding, &row.RoadmapFile, &row.TimeoutMS); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ItemRow{}, err
		}
		return ItemRow{}, storelog.ReadFailure(err)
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
			return ItemRow{}, drainmodel.Internalf("reading item %s's workflow_args %q: %v", row.ItemID, args, err)
		}
	}
	var err error
	if row.Allowed, err = decodeFence(allowed); err != nil {
		return ItemRow{}, err
	}
	row.StoredExpress = row.Express
	row.Express = scannedExpress(row.ItemID, row.Express)
	return row, nil
}

// scannedExpress is an item's express flag before its kind's default: the stored flag, or an
// ID class that is express by construction. A comment is never express.
func scannedExpress(itemID string, stored bool) bool {
	return !desk.ItemIsComment(itemID) && (stored || strings.HasPrefix(itemID, "item-idea-") || drainmodel.IsRemoteSyncItem(itemID))
}

// itemFactSelect projects the columns the milestone-cutoff and dispatch-scope predicates decide
// from. It omits body, allowed_paths (so no fence is decoded), criteria, runs and deliveries,
// which readItems hydrates for every row. Optional columns default as itemSelect defaults them.
func itemFactSelect(r *store.Reader) (string, error) {
	kindCol, intakeSourceCol, repairKindCol, trunkRepairCol, roadmapFileCol := "''", "''", "''", "0", "''"
	hasKind, err := hasItemsKindColumn(r)
	if err != nil {
		return "", storelog.ReadFailure(err)
	}
	if hasKind {
		kindCol = "COALESCE(kind, '')"
	}
	if hasIntakeSource, err := hasItemsColumn(r, "intake_source"); err != nil {
		return "", storelog.ReadFailure(err)
	} else if hasIntakeSource {
		intakeSourceCol = "COALESCE(intake_source, '')"
	}
	if hasRepairKind, err := hasItemsColumn(r, "repair_kind"); err != nil {
		return "", storelog.ReadFailure(err)
	} else if hasRepairKind {
		repairKindCol = "COALESCE(repair_kind, '')"
	}
	if hasTR, err := hasItemsColumn(r, "trunk_repair"); err != nil {
		return "", storelog.ReadFailure(err)
	} else if hasTR {
		trunkRepairCol = "COALESCE(trunk_repair, 0)"
	}
	if hasRF, err := hasItemsColumn(r, "roadmap_file"); err != nil {
		return "", storelog.ReadFailure(err)
	} else if hasRF {
		roadmapFileCol = "COALESCE(roadmap_file, '')"
	}
	return `SELECT item_id, ` + kindCol + `, ` + intakeSourceCol + `, ` + repairKindCol + `, ` + trunkRepairCol + `, ` + roadmapFileCol + `, state, COALESCE(rank, ''), COALESCE(express, 0), COALESCE(exclusive, 0), COALESCE(design_doc, '') FROM items `, nil
}

// ReadItemFacts reads lightweight scalar item facts in queue order without decoding allowed_paths fences.
func ReadItemFacts(r *store.Reader) ([]ItemRow, error) {
	return readItemFacts(r, "")
}

// readItemFacts reads the item facts itemFactSelect projects for the rows where selects, in the
// queue order readItems uses. where is "" for every item, or a WHERE clause over items with its
// arguments.
func readItemFacts(r *store.Reader, where string, args ...any) ([]ItemRow, error) {
	query, err := itemFactSelect(r)
	if err != nil {
		return nil, err
	}
	def, err := definition.ForReader(r)
	if err != nil {
		return nil, storelog.ReadFailure(err)
	}
	rows, err := r.Query(query+where+queueOrderSQL, args...)
	if err != nil {
		return nil, storelog.ReadFailure(err)
	}
	defer rows.Close()
	items := []ItemRow{}
	for rows.Next() {
		row, err := scanItemFact(rows, def.Parsed)
		if err != nil {
			return nil, err
		}
		items = append(items, row)
	}
	if err := rows.Err(); err != nil {
		return nil, storelog.ReadFailure(err)
	}
	return items, nil
}

func scanItemFact(scanner interface{ Scan(...any) error }, def definition.Definition) (ItemRow, error) {
	var row ItemRow
	var express bool
	if err := scanner.Scan(&row.ItemID, &row.Kind, &row.IntakeSource, &row.RepairKind, &row.TrunkRepair, &row.RoadmapFile, &row.State, &row.Rank, &express, &row.Exclusive, &row.DesignDoc); err != nil {
		return ItemRow{}, storelog.ReadFailure(err)
	}
	row.StoredExpress = express
	row.Express = scannedExpress(row.ItemID, express)
	applyKindDefaults(&row, def)
	return row, nil
}

func applyKindDefaults(row *ItemRow, def definition.Definition) {
	if len(def.Kinds) == 0 {
		return
	}
	lc, ok := def.LifecycleFor(row.Kind)
	if !ok {
		return
	}
	row.Express = !desk.ItemIsComment(row.ItemID) && (row.StoredExpress || lc.Express || drainmodel.IsRemoteSyncItem(row.ItemID))
	if row.Seat == "" && lc.DefaultSeat != "" {
		row.Seat = lc.DefaultSeat
	}
	row.KindDefaultWorkflow = lc.DefaultWorkflow
}

type planningItemState struct {
	state                    string
	hasFinding, keepTerminal bool
}

// readPlanningItems retains a scalar state fact for every item, but hydrates full
// item metadata only for rows that can still participate in a planning pass.
// Terminal rows with active work, recurrence, or a repair flag remain evaluated.
func readPlanningItems(r *store.Reader, def definition.Definition) ([]ItemRow, map[string]string, map[string]bool, error) {
	facts, err := readPlanningItemStates(r)
	if err != nil {
		return nil, nil, nil, err
	}
	states := make(map[string]string, len(facts))
	findings := make(map[string]bool, len(facts))
	ids := make([]string, 0, len(facts))
	for id, fact := range facts {
		states[id] = fact.state
		if fact.hasFinding {
			findings[id] = true
		}
		if !docintake.FinishedState(def, fact.state) || fact.keepTerminal {
			ids = append(ids, id)
		}
	}
	items, err := readItemsByIDs(r, def, ids...)
	if err != nil {
		return nil, nil, nil, err
	}
	return items, states, findings, nil
}

func readPlanningItemStates(r *store.Reader) (map[string]planningItemState, error) {
	findingCol := "0"
	if hasFinding, err := hasItemsColumn(r, "finding"); err != nil {
		return nil, err
	} else if hasFinding {
		findingCol = `COALESCE(finding, '') != ''`
	}
	if hasCloseReason, err := hasItemsColumn(r, "close_reason"); err != nil {
		return nil, err
	} else if hasCloseReason {
		resolved := `(state = 'closed' AND TRIM(COALESCE(close_reason, '')) IN ('resolved-elsewhere', 'resolved elsewhere'))`
		if findingCol == "0" {
			findingCol = resolved
		} else {
			findingCol = `(` + findingCol + ` OR ` + resolved + `)`
		}
	}
	out := map[string]planningItemState{}
	collect := func(query string) error {
		rows, err := r.Query(query)
		if err != nil {
			return storelog.ReadFailure(err)
		}
		defer rows.Close()
		for rows.Next() {
			var id, state string
			var finding, keep bool
			if err := rows.Scan(&id, &state, &finding, &keep); err != nil {
				return storelog.ReadFailure(err)
			}
			out[id] = planningItemState{state: state, hasFinding: finding, keepTerminal: keep}
		}
		return rows.Err()
	}
	if err := collect(`SELECT item_id, state, ` + findingCol + `, 0 FROM items WHERE state NOT IN ('landed', 'closed', 'resolved-elsewhere')`); err != nil {
		return nil, err
	}
	if err := collect(`SELECT item_id, state, ` + findingCol + `, 1 FROM items WHERE state IN ('landed', 'closed', 'resolved-elsewhere') AND (recur_interval_ms IS NOT NULL OR trunk_repair != 0)`); err != nil {
		return nil, err
	}
	claimed, err := pendingprojection.OutstandingItems(r)
	if err != nil {
		return nil, storelog.ReadFailure(err)
	}
	for _, id := range claimed {
		fact, ok := out[id]
		if !ok {
			err := r.QueryRow(`SELECT state, `+findingCol+` FROM items WHERE item_id=?`, id).Scan(&fact.state, &fact.hasFinding)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return nil, storelog.ReadFailure(err)
			}
		}
		fact.keepTerminal = true
		out[id] = fact
	}
	if hasRuns, err := runhistory.TableExists(r, "runs"); err != nil {
		return nil, storelog.ReadFailure(err)
	} else if hasRuns {
		qualifiedFindingCol := strings.ReplaceAll(findingCol, "COALESCE(finding", "COALESCE(i.finding")
		qualifiedFindingCol = strings.ReplaceAll(qualifiedFindingCol, "state = 'closed'", "i.state = 'closed'")
		qualifiedFindingCol = strings.ReplaceAll(qualifiedFindingCol, "COALESCE(close_reason", "COALESCE(i.close_reason")
		query := `WITH live_runs AS (
			SELECT item_id FROM runs
			WHERE state IN ('` + run.StateRunning + `','` + run.StatePaused + `','` + run.StateInterrupted + `')
		) SELECT i.item_id, i.state, ` + qualifiedFindingCol + `, 1
			FROM live_runs ru JOIN items i ON i.item_id = ru.item_id
			WHERE i.state IN ('landed', 'closed', 'resolved-elsewhere')`
		if err := collect(query); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func readItems(r *store.Reader) ([]ItemRow, error) {
	deliveries, err := boundary.ReadDeliveries(r)
	if err != nil {
		return nil, storelog.ReadFailure(err)
	}
	owed, err := ownercriteria.ReadOwnerCriteria(r)
	if err != nil {
		return nil, storelog.ReadFailure(err)
	}
	waits, err := item.ReadQuestionWaits(r)
	if err != nil {
		return nil, storelog.ReadFailure(err)
	}
	fixerPackages, err := readFixerPackages(r)
	if err != nil {
		return nil, storelog.ReadFailure(err)
	}
	query, err := itemSelect(r)
	if err != nil {
		return nil, err
	}
	rows, err := r.Query(query + queueOrderSQL)
	if err != nil {
		return nil, storelog.ReadFailure(err)
	}
	defer rows.Close()
	def, err := definition.ForReader(r)
	if err != nil {
		return nil, storelog.ReadFailure(err)
	}
	items := []ItemRow{}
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

func readFixerPackagesForItems(r *store.Reader, itemIDs []string) (map[string][]string, error) {
	out := map[string][]string{}
	if r == nil || len(itemIDs) == 0 {
		return out, nil
	}
	const chunk = 400
	for start := 0; start < len(itemIDs); start += chunk {
		end := start + chunk
		if end > len(itemIDs) {
			end = len(itemIDs)
		}
		batch := itemIDs[start:end]
		args := make([]any, 0, len(batch))
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		for _, id := range batch {
			args = append(args, id)
		}
		rows, err := r.Query(`SELECT item_id, text FROM item_criteria WHERE criterion_id='trunk-green' AND item_id IN (`+placeholders+`)`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id, text string
			if err := rows.Scan(&id, &text); err != nil {
				rows.Close()
				return nil, err
			}
			if pkgs := fixer.FixerTargetPackages(text); len(pkgs) > 0 {
				out[id] = pkgs
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return out, nil
}

func dispatchClass(row ItemRow) int {
	switch {
	case drainmodel.IsTrunkFixer(row.ItemID):
		return dispatchorder.ClassFixer
	case desk.ItemIsComment(row.ItemID):
		return dispatchorder.ClassComment
	case strings.HasPrefix(row.ItemID, "rewrite-item-"):
		return dispatchorder.ClassRewrite
	case row.Express:
		return dispatchorder.ClassExpress
	default:
		return dispatchorder.ClassOrdinary
	}
}

func readyStepRank(work *PendingWork, finished bool) int {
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

func dispatchItemForRow(row ItemRow, work *PendingWork, finished, conflictReturn bool) dispatchorder.Item {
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
func promoteBlockers(r *store.Reader, items []ItemRow, edges map[string][]itemEdge, def definition.Definition) ([]ItemRow, error) {
	return promoteBlockersWithWorks(r, items, edges, nil, def)
}

func promoteBlockersWithWorks(r *store.Reader, items []ItemRow, edges map[string][]itemEdge, works map[string]*PendingWork, def definition.Definition) ([]ItemRow, error) {
	return promoteBlockersWithWorksAndWaits(r, items, edges, works, def, nil)
}

func promoteBlockersWithWorksAndWaits(r *store.Reader, items []ItemRow, edges map[string][]itemEdge, works map[string]*PendingWork, def definition.Definition, blockedWaits map[string]item.WaitingOn) ([]ItemRow, error) {
	var conflictCandidateIDs []string
	var blockedIDs []string
	if r != nil {
		for _, row := range items {
			lc := lifecycleFor(def, row.Kind)
			if !lc.IsFinished(row.State) && !row.Express {
				conflictCandidateIDs = append(conflictCandidateIDs, row.ItemID)
			}
			if blockedWaits == nil && row.State == lc.Blocked {
				blockedIDs = append(blockedIDs, row.ItemID)
			}
		}
	}
	conflictEvidence, err := readConflictReturnEvidenceForItems(r, conflictCandidateIDs)
	if err != nil {
		return nil, err
	}
	if blockedWaits == nil {
		blockedWaits, err = readBlockedWaitingOnForItems(r, blockedIDs)
		if err != nil {
			return nil, err
		}
	}
	in := make([]dispatchorder.Item, len(items))
	waits := map[string][]string{}
	for i, row := range items {
		lc := lifecycleFor(def, row.Kind)
		finished := lc.IsFinished(row.State)
		conflictReturn := conflictEvidence[row.ItemID]
		var work *PendingWork
		if works != nil {
			work = works[row.ItemID]
		}
		in[i] = dispatchItemForRow(row, work, finished, conflictReturn)
		for _, e := range edges[row.ItemID] {
			if e.Kind == item.EdgeKindBlockedBy {
				waits[row.ItemID] = append(waits[row.ItemID], e.Target)
			}
		}
		if row.State == lc.Blocked {
			if waiting, ok := blockedWaits[row.ItemID]; ok {
				if dep, ok := strings.CutPrefix(waiting.Waiter, "item:"); ok {
					waits[row.ItemID] = append(waits[row.ItemID], dep)
				}
			}
		}
	}
	res := dispatchorder.Promote(in, waits)
	byID := make(map[string]ItemRow, len(items))
	for _, row := range items {
		byID[row.ItemID] = row
	}
	out := make([]ItemRow, 0, len(items))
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
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE kind = ? AND object_type = 'run' AND object_id = ? AND json_extract(payload, '$.step') = ?)`, storelog.RefusalKind, runID, runhistory.RefusalConflict).Scan(&conflictRefusal); err != nil {
			return false, err
		}
		if conflictRefusal != 0 {
			return true, nil
		}
	}
	return false, nil
}

func overrideIDs(policy *policyPkg.Policy) []string {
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

func readOpenItems(r *store.Reader, def definition.Definition, extraIDs ...string) ([]ItemRow, error) {
	query, err := itemSelect(r)
	if err != nil {
		return nil, err
	}
	var whereParts []string
	var args []any
	allFinished := def.AllFinished()
	activeStates := drainmodel.ActiveItemStates(def.AllStates(), allFinished)
	if len(activeStates) > 0 {
		whereParts = append(whereParts, `state IN (`+strings.TrimSuffix(strings.Repeat("?,", len(activeStates)), ",")+`)`)
		for _, state := range activeStates {
			args = append(args, state)
		}
	} else if len(allFinished) > 0 {
		whereParts = append(whereParts, `state NOT IN (`+strings.TrimSuffix(strings.Repeat("?,", len(allFinished)), ",")+`)`)
		for _, state := range allFinished {
			args = append(args, state)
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
		return nil, storelog.ReadFailure(err)
	}
	defer rows.Close()
	declaredDef, err := definition.ForReader(r)
	if err != nil {
		return nil, storelog.ReadFailure(err)
	}
	items := []ItemRow{}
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
		return nil, storelog.ReadFailure(err)
	}
	return hydrateItemRows(r, items, itemIDs)
}

func readItemsByIDs(r *store.Reader, def definition.Definition, ids ...string) ([]ItemRow, error) {
	seen := make(map[string]bool, len(ids))
	clean := make([]string, 0, len(ids))
	for _, id := range ids {
		if id != "" && !seen[id] {
			seen[id] = true
			clean = append(clean, id)
		}
	}
	if len(clean) == 0 {
		return []ItemRow{}, nil
	}
	query, err := itemSelect(r)
	if err != nil {
		return nil, err
	}
	declaredDef, err := definition.ForReader(r)
	if err != nil {
		return nil, storelog.ReadFailure(err)
	}
	items := make([]ItemRow, 0, len(clean))
	itemIDs := make([]string, 0, len(clean))
	const chunk = 400
	for start := 0; start < len(clean); start += chunk {
		end := start + chunk
		if end > len(clean) {
			end = len(clean)
		}
		batch := clean[start:end]
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		whereSQL := `WHERE item_id IN (` + strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",") + `) `
		rows, err := r.Query(query+whereSQL+queueOrderSQL, args...)
		if err != nil {
			return nil, storelog.ReadFailure(err)
		}
		for rows.Next() {
			row, err := scanItemRow(rows)
			if err != nil {
				rows.Close()
				return nil, err
			}
			applyKindDefaults(&row, declaredDef.Parsed)
			items = append(items, row)
			itemIDs = append(itemIDs, row.ItemID)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, storelog.ReadFailure(err)
		}
		rows.Close()
	}
	if len(clean) > chunk {
		sort.Slice(items, func(i, j int) bool {
			a, b := items[i], items[j]
			if (a.Rank == "") != (b.Rank == "") {
				return b.Rank == ""
			}
			if a.Rank != b.Rank {
				return a.Rank < b.Rank
			}
			return a.ItemID < b.ItemID
		})
	}
	return hydrateItemRows(r, items, itemIDs)
}

func hydrateItemRows(r *store.Reader, items []ItemRow, itemIDs []string) ([]ItemRow, error) {
	if len(itemIDs) == 0 {
		return items, nil
	}
	deliveries, err := boundary.ReadDeliveriesForItems(r, itemIDs)
	if err != nil {
		return nil, storelog.ReadFailure(err)
	}
	owed, err := ownercriteria.ReadOwnerCriteriaForItems(r, itemIDs)
	if err != nil {
		return nil, storelog.ReadFailure(err)
	}
	waits, err := item.ReadQuestionWaitsForItems(r, itemIDs)
	if err != nil {
		return nil, storelog.ReadFailure(err)
	}
	fixerPackages, err := readFixerPackagesForItems(r, itemIDs)
	if err != nil {
		return nil, storelog.ReadFailure(err)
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

// readSplitPartStates adds the states of split parts not already in states, such as
// finished parts that the open-item read leaves out.
func readSplitPartStates(r *store.Reader, states map[string]string, splits map[string]item.SplitStatement) error {
	var partIDs []string
	for parentID, st := range splits {
		for _, p := range st.Parts {
			partIDs = append(partIDs, item.StoredSplitPartID(parentID, p))
		}
	}
	return readMissingItemStates(r, states, partIDs)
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
		var hasFinding, hasCloseReason bool
		if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('items') WHERE name = 'finding')`).Scan(&hasFinding); err != nil {
			return storelog.ReadFailure(err)
		}
		if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('items') WHERE name = 'close_reason')`).Scan(&hasCloseReason); err != nil {
			return storelog.ReadFailure(err)
		}
		if hasFinding {
			findingCol = "COALESCE(finding, '') != ''"
		}
		if hasCloseReason {
			resolvedClose := "(state = 'closed' AND TRIM(COALESCE(close_reason, '')) IN ('resolved-elsewhere', 'resolved elsewhere'))"
			if hasFinding {
				findingCol = "(" + findingCol + " OR " + resolvedClose + ")"
			} else {
				findingCol = resolvedClose
			}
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
			return storelog.ReadFailure(err)
		}
		for rows.Next() {
			var id, state string
			var hasFinding bool
			if err := rows.Scan(&id, &state, &hasFinding); err != nil {
				rows.Close()
				return storelog.ReadFailure(err)
			}
			states[id] = state
			if findings != nil && hasFinding {
				findings[id] = true
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return storelog.ReadFailure(err)
		}
		rows.Close()
	}
	return nil
}

func readItemByID(r *store.Reader, id string) (ItemRow, bool, error) {
	query, err := itemSelect(r)
	if err != nil {
		return ItemRow{}, false, err
	}
	def, err := definition.ForReader(r)
	if err != nil {
		return ItemRow{}, false, err
	}
	row, err := scanItemRow(r.QueryRow(query+`WHERE item_id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return ItemRow{}, false, nil
	}
	if err != nil {
		return ItemRow{}, false, err
	}
	applyKindDefaults(&row, def.Parsed)
	row.OwnerOwed, err = ownercriteria.ReadOwnerCriteriaForItem(r, id)
	if err != nil {
		return ItemRow{}, false, storelog.ReadFailure(err)
	}
	row.Delivery, err = boundary.ReadDelivery(r, id)
	if err != nil {
		return ItemRow{}, false, storelog.ReadFailure(err)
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
		return nil, drainmodel.Internalf("reading an item's allowed_paths %q: %v", stored, err)
	}
	return paths, nil
}

// unmappedSeatHold checks the item's explicit seat before it can take a lane.
// It is computed from the active policy each pass, not stored as an item fault.
func unmappedSeatHold(policy *policyPkg.Policy, it ItemRow, attempt int) (Decision, bool) {
	if policy == nil || it.Seat == "" || len(policy.SeatList(it.Seat)) != 0 {
		return Decision{}, false
	}
	detail := fmt.Sprintf("seat %q is not mapped; %s", it.Seat, policy.SeatDeclaration())
	d := Decision{ItemID: it.ItemID, Seat: it.Seat, Action: drainmodel.ActionHold, From: "held", Attempt: attempt,
		Reason: drainmodel.ReasonSeatUnmapped + ": " + detail}
	identifyDecision(&d)
	return d, true
}

const edgeKindReplaces = "replaces"

type itemEdge = lanepool.ItemEdge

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
	hasEdges, err := runhistory.TableExists(r, "item_edges")
	if err != nil || !hasEdges {
		return nil, err
	}
	var hasKind bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('item_edges') WHERE name = 'kind')`).Scan(&hasKind); err != nil {
		return nil, storelog.ReadFailure(err)
	}
	if !hasKind {
		return nil, nil
	}
	rows, err := r.Query(`SELECT item_id, blocked_by FROM item_edges WHERE kind = ? ORDER BY item_id ASC`, edgeKindReplaces)
	if err != nil {
		return nil, storelog.ReadFailure(err)
	}
	defer rows.Close()
	replaces := map[string]string{}
	for rows.Next() {
		var itemID, target string
		if err := rows.Scan(&itemID, &target); err != nil {
			return nil, storelog.ReadFailure(err)
		}
		if target != "" {
			replaces[target] = itemID
		}
	}
	if err := rows.Err(); err != nil {
		return nil, storelog.ReadFailure(err)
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
		if !found || !docintake.ClosedState(def, state) || docintake.EdgeSatisfied(def, item.EdgeKindBlockedBy, state, findings[cur]) {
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
		return nil, storelog.ReadFailure(err)
	}
	defer rows.Close()
	edges := map[string][]itemEdge{}
	for rows.Next() {
		var itemID string
		var edge itemEdge
		if err := rows.Scan(&itemID, &edge.Target, &edge.Kind); err != nil {
			return nil, storelog.ReadFailure(err)
		}
		edges[itemID] = append(edges[itemID], edge)
	}
	if err := rows.Err(); err != nil {
		return nil, storelog.ReadFailure(err)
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
			return nil, storelog.ReadFailure(err)
		}
		for rows.Next() {
			var itemID string
			var edge itemEdge
			if err := rows.Scan(&itemID, &edge.Target, &edge.Kind); err != nil {
				rows.Close()
				return nil, storelog.ReadFailure(err)
			}
			edges[itemID] = append(edges[itemID], edge)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, storelog.ReadFailure(err)
		}
		rows.Close()
	}
	return edges, nil
}
func readItemEdges(r *store.Reader, itemID string) ([]itemEdge, error) {
	query := `SELECT blocked_by, COALESCE(NULLIF(kind, ''), '` + item.EdgeKindBlockedBy + `') FROM item_edges WHERE item_id = ? AND COALESCE(NULLIF(kind, ''), '` + item.EdgeKindBlockedBy + `') != 'derived_from' ORDER BY blocked_by`
	rows, err := r.Query(query, itemID)
	if err != nil {
		return nil, storelog.ReadFailure(err)
	}
	defer rows.Close()
	var edges []itemEdge
	for rows.Next() {
		var edge itemEdge
		if err := rows.Scan(&edge.Target, &edge.Kind); err != nil {
			return nil, storelog.ReadFailure(err)
		}
		edges = append(edges, edge)
	}
	if err := rows.Err(); err != nil {
		return nil, storelog.ReadFailure(err)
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
		return nil, storelog.ReadFailure(err)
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
			return nil, storelog.ReadFailure(err)
		}
		// A leased lane with no expiry cannot be judged by the clock, so it is held: an
		// operator releases it by hand, which is the one answer that does not need a
		// clock.
		held[laneID] = state == drainmodel.LaneStateLeased && (!leasedUntil.Valid || leasedUntil.Int64 > now.UnixMilli())
		if runs != nil && held[laneID] {
			(*runs)[laneID] = runID.String
		}
	}
	if err := rows.Err(); err != nil {
		return nil, storelog.ReadFailure(err)
	}
	return held, nil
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

func activeLeasesFromRows(raw []RawLaneRow, now time.Time, lanes []string, exceptLane, exceptRunID string) []LaneLease {
	offered := make(map[string]bool, len(lanes))
	for _, lane := range lanes {
		offered[lane] = true
	}
	leases := []LaneLease{}
	for _, row := range raw {
		if !offered[row.LaneID] || row.State != drainmodel.LaneStateLeased {
			continue
		}
		if !row.LeasedUntil.Valid {
			if exceptLane != "" && row.LaneID == exceptLane && row.RunID.Valid && row.RunID.String == exceptRunID {
				continue
			}
			leases = append(leases, LaneLease{LaneID: row.LaneID, RunID: row.RunID.String})
			continue
		}
		until := time.UnixMilli(row.LeasedUntil.Int64).UTC()
		if until.After(now) {
			leases = append(leases, LaneLease{LaneID: row.LaneID, RunID: row.RunID.String, LeasedUntil: &until})
		}
	}
	return leases
}

func activeLeasesExcept(r *store.Reader, now time.Time, lanes []string, exceptLane, exceptRunID string) ([]LaneLease, error) {
	rows, err := ReadRawLanes(r)
	if err != nil {
		return nil, err
	}
	return activeLeasesFromRows(rows, now, lanes, exceptLane, exceptRunID), nil
}

// runHistory is what the event log says about items' prior runs: whether an item's history
// is known at all, whether it has ever been in progress, and what the loop recorded about a
// run's outcome.
type runHistory struct {
	Known                      map[string]bool
	RanBefore                  map[string]bool
	verdictsWithdrawnSeq       map[string]int64
	ReopenedAfterRun           map[string]bool
	waitReleases               map[string]string
	Judged                     map[string]bool
	Refusals                   map[string]string
	recoveredGateRefusalByItem map[string]string
	judgeHolds                 map[string]string
	GateResults                map[string]string
	Endings                    map[string]RefusalPayload
	ObstacleCalls              map[string]*flowgraph.WorkerSession
	JudgeWriters               map[string]string
	ObstacleEndings            map[string]obstacles.Hold
	missingWorktreeSettled     map[string]bool
	workflowReleased           map[string]bool
	// parkedLandRuns are the returned runs whose land call the loop answered and has not
	// yet delivered or closed: the resume of such a run continues its attempt.
	parkedLandRuns map[string]bool
}

// readRunHistory reads the item-object events and answers, per item, whether its history
// is known and whether it has ever been in progress.
//
// Item-object state writes are recognized by the state in their payload, regardless of
// kind. Other evidence (including a wait release without a state) is folded by kind.
func readRunHistory(r *store.Reader) (runHistory, error) {
	events, err := r.EventsOfKind(0, storelog.GateVerdictKind, storelog.LegacyGateVerdictKind, storelog.RefusalKind, callOfferedKind, obstacles.HeldKind, item.WaitReleasedKind, item.VerdictsWithdrawnKind, lanepool.MissingWorktreeSettledKind, stager.WorkflowReleasedKind)
	if err != nil {
		return runHistory{}, storelog.ReadFailure(err)
	}
	history, err := foldRunHistoryEvents(r, events)
	if err != nil {
		return runHistory{}, err
	}
	if err := readItemStateHistory(r, &history); err != nil {
		return history, storelog.ReadFailure(err)
	}
	return history, nil
}

func readRunHistoryForItems(r *store.Reader, itemIDs, runIDs []string) (runHistory, error) {
	objectIDs := make([]string, 0, len(itemIDs)+len(runIDs))
	objectIDs = append(objectIDs, itemIDs...)
	objectIDs = append(objectIDs, runIDs...)
	events, err := r.EventsForObjects(0, objectIDs, storelog.GateVerdictKind, storelog.LegacyGateVerdictKind, storelog.RefusalKind, obstacles.HeldKind, item.WaitReleasedKind, item.VerdictsWithdrawnKind, lanepool.MissingWorktreeSettledKind, stager.WorkflowReleasedKind)
	if err != nil {
		return runHistory{}, storelog.ReadFailure(err)
	}
	if len(runIDs) > 0 {
		const chunk = 400
		for start := 0; start < len(runIDs); start += chunk {
			end := start + chunk
			if end > len(runIDs) {
				end = len(runIDs)
			}
			batch := runIDs[start:end]
			args := make([]any, len(batch))
			for i, id := range batch {
				args[i] = id
			}
			values := strings.TrimSuffix(strings.Repeat("(?),", len(batch)), ",")
			rows, err := r.Query(`WITH want(id) AS (VALUES `+values+`)
				SELECT e.seq, e.ts, e.kind, e.object_type, e.object_id, e.revision, e.payload
				FROM want
				CROSS JOIN events e ON e.kind='call.offered' AND json_valid(e.payload) AND json_extract(e.payload,'$.run_id') = want.id
				ORDER BY e.seq`, args...)
			if err != nil {
				return runHistory{}, storelog.ReadFailure(err)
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
					return runHistory{}, storelog.ReadFailure(err)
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
				return runHistory{}, storelog.ReadFailure(err)
			}
			rows.Close()
		}
	}
	history, err := foldRunHistoryEvents(r, events)
	if err != nil {
		return runHistory{}, err
	}
	if err := readItemStateHistoryForItems(r, itemIDs, &history); err != nil {
		return history, storelog.ReadFailure(err)
	}
	return history, nil
}

func foldRunHistoryEvents(r *store.Reader, events []event.Event) (runHistory, error) {
	history := runHistory{
		Known: map[string]bool{}, RanBefore: map[string]bool{}, Judged: map[string]bool{}, waitReleases: map[string]string{},
		verdictsWithdrawnSeq: map[string]int64{}, ReopenedAfterRun: map[string]bool{},
		Refusals: map[string]string{}, recoveredGateRefusalByItem: map[string]string{}, judgeHolds: map[string]string{}, GateResults: map[string]string{},
		Endings: map[string]RefusalPayload{}, ObstacleCalls: map[string]*flowgraph.WorkerSession{}, JudgeWriters: map[string]string{}, ObstacleEndings: map[string]obstacles.Hold{},
		missingWorktreeSettled: map[string]bool{},
		workflowReleased:       map[string]bool{},
		parkedLandRuns:         map[string]bool{},
	}
	var obstacleRunIDs []string
	obstacleSeen := map[string]bool{}
	landOffers := map[string]string{}
	for _, e := range events {
		if e.Kind == callOfferedKind && e.ObjectType == "call" {
			if e.ObjectID != nil {
				var land struct {
					Tool  string `json:"tool"`
					RunID string `json:"run_id"`
				}
				if err := json.Unmarshal(e.Payload, &land); err == nil && land.Tool == "land" && land.RunID != "" {
					landOffers[*e.ObjectID] = land.RunID
				}
			}
			var call struct {
				Tool      string `json:"tool"`
				RunID     string `json:"run_id"`
				SessionID string `json:"session_id"`
				RunLog    string `json:"run_log"`
				Base      string `json:"base"`
			}
			if err := json.Unmarshal(e.Payload, &call); err == nil && call.Tool == "obstacle" && call.RunID != "" && call.SessionID != "" {
				if !obstacleSeen[call.RunID] {
					obstacleSeen[call.RunID] = true
					obstacleRunIDs = append(obstacleRunIDs, call.RunID)
				}
				history.ObstacleCalls[call.RunID] = &flowgraph.WorkerSession{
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
				history.ObstacleEndings[h.RunID] = h
			}
		}
		if e.Kind == lanepool.MissingWorktreeSettledKind && e.ObjectType == "run" && e.ObjectID != nil {
			history.missingWorktreeSettled[*e.ObjectID] = true
			continue
		}
		if e.Kind == stager.WorkflowReleasedKind && e.ObjectType == "run" && e.ObjectID != nil {
			history.workflowReleased[*e.ObjectID] = true
			continue
		}
		if (e.Kind == storelog.GateVerdictKind || e.Kind == storelog.LegacyGateVerdictKind) && e.ObjectType == "run" && e.ObjectID != nil {
			history.Judged[*e.ObjectID] = true
			var payload struct {
				Result string `json:"result"`
			}
			if err := json.Unmarshal(e.Payload, &payload); err == nil && payload.Result != "" {
				history.GateResults[*e.ObjectID] = payload.Result
			}
			continue
		}
		if e.Kind == storelog.RefusalKind && e.ObjectType == "run" && e.ObjectID != nil {
			var payload struct {
				RefusalPayload
				WriterRunID string `json:"writer_run_id"`
			}
			if err := json.Unmarshal(e.Payload, &payload); err == nil && payload.Step != "" && payload.Step != "judge-grant-absent" {
				history.Refusals[*e.ObjectID] = payload.Step
				history.Endings[*e.ObjectID] = payload.RefusalPayload
				if payload.ItemID != "" && payload.Step == runhistory.RefusalGate && payload.WorkerSession != nil {
					history.recoveredGateRefusalByItem[payload.ItemID] = *e.ObjectID
				}
				if payload.WriterRunID != "" {
					history.JudgeWriters[*e.ObjectID] = payload.WriterRunID
					holdReason := payload.Step
					if holdReason == runhistory.RefusalGate {
						holdReason = drainmodel.ReasonGateFailed
					}
					history.judgeHolds[payload.WriterRunID] = holdReason
					if payload.WorkerSession != nil || payload.Evidence != "" {
						history.Endings[payload.WriterRunID] = payload.RefusalPayload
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
				return history, storelog.ReadFailure(err)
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
		if err := populateObstacleCallBackends(r, obstacleRunIDs, history.ObstacleCalls); err != nil {
			return history, storelog.ReadFailure(err)
		}
	}
	if err := foldParkedLandRuns(r, &history, landOffers); err != nil {
		return history, storelog.ReadFailure(err)
	}
	return history, nil
}

const (
	callAnsweredKind  = "call.answered"
	callDeliveredKind = "call.delivered"
	callClosedKind    = "call.closed"
)

// foldParkedLandRuns records, in history, the runs that parked on a land call the loop
// answered and has not delivered or closed. offers maps each land call's id to its run id.
func foldParkedLandRuns(r *store.Reader, history *runHistory, offers map[string]string) error {
	if len(offers) == 0 {
		return nil
	}
	callIDs := make([]string, 0, len(offers))
	for id := range offers {
		callIDs = append(callIDs, id)
	}
	raw, err := json.Marshal(callIDs)
	if err != nil {
		return err
	}
	rows, err := r.Query(`SELECT object_id, kind FROM events WHERE object_type='call' AND kind IN (?,?,?) AND object_id IN (SELECT value FROM json_each(?))`, callAnsweredKind, callDeliveredKind, callClosedKind, string(raw))
	if err != nil {
		return err
	}
	defer rows.Close()
	answered := map[string]bool{}
	settled := map[string]bool{}
	for rows.Next() {
		var id sql.NullString
		var kind string
		if err := rows.Scan(&id, &kind); err != nil {
			return err
		}
		if !id.Valid {
			continue
		}
		if kind == callAnsweredKind {
			answered[id.String] = true
		} else {
			settled[id.String] = true
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for run := range parkedLandRunsFor(offers, answered, settled) {
		history.parkedLandRuns[run] = true
	}
	return nil
}

// parkedLandRunsFor is the set of runs whose land call is answered and not yet delivered
// or closed: the same condition returnedLandingAnswer reads in the drain.
func parkedLandRunsFor(offers map[string]string, answered, settled map[string]bool) map[string]bool {
	out := map[string]bool{}
	for callID, runID := range offers {
		if answered[callID] && !settled[callID] {
			out[runID] = true
		}
	}
	return out
}

// parkedLandAttempt returns the attempt whose answered land call is being resumed.
// A verifier refusal names the verifier as the returned run but carries the writer's
// worker session, so the writer session is the authoritative attempt source.
func (p *planner) parkedLandAttempt(itemID string, returned ReturnedEnding) (int, bool) {
	callRunID := returned.RunID
	attempt := 0
	if returned.WorkerSession != nil {
		if returned.WorkerSession.RunID != "" {
			callRunID = returned.WorkerSession.RunID
		}
		attempt = returned.WorkerSession.Attempt
	}
	if !p.History.parkedLandRuns[callRunID] {
		return 0, false
	}
	if attempt <= 0 {
		attempt = drainmodel.AttemptFromRunID(itemID, callRunID)
	}
	if attempt <= 0 {
		return 0, false
	}
	return attempt, true
}

func populateObstacleCallBackends(r *store.Reader, runIDs []string, calls map[string]*flowgraph.WorkerSession) error {
	const chunk = 500
	for start := 0; start < len(runIDs); start += chunk {
		end := start + chunk
		if end > len(runIDs) {
			end = len(runIDs)
		}
		batch := runIDs[start:end]
		args := make([]any, 0, len(batch)+1)
		args = append(args, runhistory.DispatchStartedKind)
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

		runArgs := make([]any, len(batch))
		for i, id := range batch {
			runArgs[i] = id
		}
		values := strings.TrimSuffix(strings.Repeat("(?),", len(batch)), ",")
		for _, kindLiteral := range []string{`'run.allocate'`, `'run.finish'`} {
			rows, err := r.Query(`WITH want(id) AS (VALUES `+values+`)
				SELECT want.id, MAX(e.seq)
				FROM want
				CROSS JOIN events e ON e.kind = `+kindLiteral+`
				  AND json_valid(e.payload)
				  AND json_extract(e.payload, '$.item_id') = want.id
				GROUP BY want.id`, runArgs...)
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
			history.ReopenedAfterRun[id] = true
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
 GROUP BY object_id`, drainmodel.StateInProgress)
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
				history.Known[*e.ObjectID] = true
				if payload.State == drainmodel.StateInProgress {
					history.RanBefore[*e.ObjectID] = true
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
		history.Known[itemID] = true
		if ranSeq != 0 {
			history.RanBefore[itemID] = true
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
			history.ReopenedAfterRun[id] = true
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
		args = append(args, drainmodel.StateInProgress)
		for _, id := range batch {
			args = append(args, id)
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		rows, err := r.Query(`SELECT object_id,
 MAX(CASE WHEN json_extract(payload, '$.state') = ? THEN seq ELSE 0 END)
 FROM events
 WHERE object_id IN (`+placeholders+`)
  AND kind IN ('item.add', 'item.update')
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
			history.Known[id] = true
			if ranSeq != 0 {
				history.RanBefore[id] = true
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
func (p *planner) publishedForOthers(row ItemRow) []string {
	var ids []string
	for itemID, c := range p.Conflicts {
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
func pickDesigner(latest *desk.LastDesigner, saved []*desk.LastDesigner, req *run.Request) *desk.LastDesigner {
	for _, d := range saved {
		if d.Backend == req.Backend && d.Model == req.Route() {
			return d
		}
	}
	return latest
}

// checkHoldRepeatDigest answers the cause of the first active hold that already records headSHA
// as its input digest, with the refusal naming it. A duplicate legacy owner hold remains
// idempotent, while new decisions route to the whale.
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

func laneDiagnosisInputs(it ItemRow, pol *policyPkg.Policy, baseTip, buildHash string, in *runhistory.RunInputs) diagnosis.Inputs {
	var model, provider string
	if pol != nil {
		if name, ok := policyPkg.SeatCurrentBackend(pol, it.ItemID, it.Seat); ok {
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
	return diagnosis.Inputs{
		Model:        model,
		Provider:     provider,
		BaseTip:      baseTip,
		GateIdentity: gateID,
	}
}

func laneProbeSpec(it ItemRow, pol *policyPkg.Policy, laneIn diagnosis.Inputs, ih, root string, getEnv func(string) string) diagnosis.ProbeSpec {
	var tools []string
	model := laneIn.Model
	if pol != nil {
		if name, ok := policyPkg.SeatCurrentBackend(pol, it.ItemID, it.Seat); ok {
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
	return diagnosis.ProbeSpec{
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

func (p *planner) diagnosisPreAdmitDecision(diagState diagnosis.State, probeCache *diagnosis.ProbeCache, item ItemRow, in *runhistory.RunInputs, policy *policyPkg.Policy, baseTip, buildHash string, at time.Time, liveHolders map[string]bool, def definition.Definition, work *PendingWork, workSuperseded bool) (Decision, bool) {
	if p.finished(item.State) || (work != nil && !work.Done && !workSuperseded) {
		return Decision{}, false
	}
	laneIn := laneDiagnosisInputs(item, policy, baseTip, buildHash, in)
	ih := diagnosis.ComputeInputsHash(laneIn)
	hold := diagnosisHold(diagState, item.ItemID, in, laneIn, at, liveHolders)
	probesActive := p.Tick.EnableTier1Probes || p.Tick.DiagnosisProbe != nil
	if !hold.Admit {
		if hold.Reason == drainmodel.ReasonDiagnosisFleetSuspended && probesActive && item.Command == nil && policy != nil {
			spec := laneProbeSpec(item, policy, laneIn, ih, p.Root, p.Tick.GetEnv)
			if res, ran := probeCache.CheckOnT3(hold.TicketRef, spec, p.Tick.DiagnosisProbe); ran && !res.Passed && docintake.HoldEnabled(def, drainmodel.ReasonDiagnosisTicketHeld) {
				d := Decision{
					ItemID:                item.ItemID,
					Action:                drainmodel.ActionHold,
					Reason:                drainmodel.ReasonDiagnosisTicketHeld,
					DeferredBy:            res.Fingerprint,
					From:                  "held",
					Attempt:               p.nextAttempt(item.ItemID),
					DiagnosisSession:      p.Tick.SessionID,
					DiagnosisInputsHash:   ih,
					DiagnosisProbeFailure: &res,
				}
				identifyDecision(&d)
				return d, true
			}
		}
		if docintake.HoldEnabled(def, hold.Reason) {
			d := Decision{ItemID: item.ItemID, Action: drainmodel.ActionHold, Reason: hold.Reason, DeferredBy: hold.TicketRef, From: "held", Attempt: p.nextAttempt(item.ItemID)}
			identifyDecision(&d)
			return d, true
		}
		return Decision{}, false
	}
	if !probesActive || item.Command != nil || policy == nil || !docintake.HoldEnabled(def, drainmodel.ReasonDiagnosisTicketHeld) {
		return Decision{}, false
	}
	if item.State != drainmodel.StateInQueue && item.State != drainmodel.StateInProgress {
		return Decision{}, false
	}
	if name, ok := policyPkg.SeatCurrentBackend(policy, item.ItemID, item.Seat); ok {
		if !policyHasBackend(policy, name) {
			return Decision{}, false
		}
	}
	spec := laneProbeSpec(item, policy, laneIn, ih, p.Root, p.Tick.GetEnv)
	if res := probeCache.CheckUnseen(spec, p.Tick.DiagnosisProbe); !res.Passed {
		d := Decision{
			ItemID:                item.ItemID,
			Action:                drainmodel.ActionHold,
			Reason:                drainmodel.ReasonDiagnosisTicketHeld,
			DeferredBy:            res.Fingerprint,
			From:                  "held",
			Attempt:               p.nextAttempt(item.ItemID),
			DiagnosisSession:      p.Tick.SessionID,
			DiagnosisInputsHash:   ih,
			DiagnosisProbeFailure: &res,
		}
		identifyDecision(&d)
		return d, true
	}
	return Decision{}, false
}

func (p *planner) conditionHoldReason(itemID string) string {
	return conditionhold.HoldReason(p.conditionWaits[itemID], p.conditionConfigs, p.conditionMeta)
}

// judgeStageNext reports whether a dispatch decision is the judge stage (the review seat) of
// its workflow. A work-then-judge workflow declares no evaluator slot, so a parked left_undone
// must route to design before that judge runs.
func judgeStageNext(d Decision) bool {
	w := d.Workflow
	if w == nil || d.NodeIndex < 0 || d.NodeIndex >= len(w.Stages) {
		return false
	}
	stage := w.Stages[d.NodeIndex]
	return stage.Kind == "agent" && stage.Seat == "review"
}

// designAnswerResumePrompt is the brief a worker resumed after a non-amending design answer gets.
//
// c.Text is the worker's obstacle together with the design seat's prompt, so it is never the
// resume prompt: once the design seat has answered, that prompt is superseded. With no answer
// detail, the recorded design answer stands in, else a pointer to the answering design run.
func designAnswerResumePrompt(c item.Conflict) string {
	answer := strings.TrimSpace(c.AnswerDetail)
	if answer == "" {
		answer = strings.TrimSpace(c.DesignAnswer)
	}
	if answer == "" {
		answer = "The design answer is recorded on the conflict record for design run " + c.DesignRunID + "."
	}
	return "The design seat answered your obstacle. Continue the same attempt from this answer, preserving existing work.\n\n" + answer
}

// conflictAnswerRecordsAmendment identifies the canonical answer text written by
// internal/amendment.AnswerText. A session that predates that amendment cannot safely
// continue against the replaced request text.
func conflictAnswerRecordsAmendment(c item.Conflict) bool {
	return strings.HasPrefix(strings.TrimSpace(c.AnswerDetail), "Recorded amendment ")
}

// recordPlanRevisions emits plan.revision for each item whose verdict differs from the one
// the previous planning attempt in this tick reached.
func recordPlanRevisions(ctx context.Context, verdicts map[string]string, decisions []record.Envelope) {
	if !tlog.Enabled(tlog.DrainPlan, tlog.Debug) {
		return
	}
	for _, env := range decisions {
		var d Decision
		if err := json.Unmarshal(env.Payload, &d); err != nil {
			continue
		}
		verdict := d.Action + "/" + d.Reason
		if prev, ok := verdicts[d.ItemID]; ok && prev != verdict {
			tlog.Event(ctx, tlog.DrainPlan, tlog.Debug, "plan.revision",
				tlog.Str("item_id", d.ItemID), tlog.Str("from_verdict", prev), tlog.Str("to_verdict", verdict))
		}
		verdicts[d.ItemID] = verdict
	}
}

// emitPlanCandidate records the decision an item received at the point it was decided.
func emitPlanCandidate(ctx context.Context, decision Decision) {
	tlog.Event(ctx, tlog.DrainPlan, tlog.Debug, "plan.candidate",
		tlog.Str("item_id", decision.ItemID), tlog.Str("decision_id", decision.DecisionID),
		tlog.Str("from", decision.From), tlog.Str("action", decision.Action),
		tlog.Str("reason", decision.Reason), tlog.Str("lane_id", decision.LaneID))
}

// CheckDecisionSeatFit is shared by planning and the transactional dispatch claim.
func CheckDecisionSeatFit(policy *policyPkg.Policy, d Decision, allowed []string) error {
	if d.Workflow == nil || d.NodeIndex < 0 || d.NodeIndex >= len(d.Workflow.Stages) {
		return nil
	}
	nodes := []int{d.NodeIndex}
	for _, member := range d.Parallel {
		nodes = append(nodes, member.NodeIndex)
	}
	for _, index := range nodes {
		if index < 0 || index >= len(d.Workflow.Stages) {
			return fmt.Errorf("parallel node index %d leaves the workflow", index)
		}
		stage := d.Workflow.Stages[index]
		if stage.Kind != "agent" {
			continue
		}
		if d.Workflow.Name == "planned-build" && policy != nil && policy.SeatContracts[stage.Seat].Version > 0 && (stage.Seat == "build" || stage.Seat == "tricky") && stage.SeatFit == nil {
			return fmt.Errorf("%s: planned %s work needs a seat_fit declaration", stage.ID, stage.Seat)
		}

		paths := stage.WriteScope.Paths
		if paths == nil && stage.Access == "write" {
			paths = allowed
		}
		if stage.SeatFit != nil && stage.Access == "write" && len(allowed) != 0 {
			bounded := flowgraph.Workflow{Stages: []flowgraph.WorkflowStage{stage}}
			if err := bounded.CheckScopes(allowed); err != nil {
				return err
			}
		}

		inputs := 1 // the item brief
		for _, edge := range d.Workflow.Edges {
			if edge.To == stage.ID && edge.ToInput != "" {
				inputs++
			}
		}
		if err := policy.CheckSeatFit(stage.Seat, stage.Access, inputs, paths, stage.SeatFit); err != nil {
			return fmt.Errorf("%s: %w", stage.ID, err)
		}
	}
	return nil
}
