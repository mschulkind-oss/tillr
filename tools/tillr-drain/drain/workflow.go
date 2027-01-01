package drain

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/bgactors"
	"github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr-drain/internal/checkloop"
	"github.com/mschulkind-oss/tillr-drain/internal/conflictcheck"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/flowgraph"
	"github.com/mschulkind-oss/tillr-drain/internal/graphpolicy"
	"github.com/mschulkind-oss/tillr-drain/internal/graphwire"
	"github.com/mschulkind-oss/tillr-drain/internal/joinmerge"
	"github.com/mschulkind-oss/tillr-drain/internal/leftundonequote"
	internalplanner "github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-drain/internal/statedending"
	"github.com/mschulkind-oss/tillr-drain/internal/triage"
	"github.com/mschulkind-oss/tillr-drain/internal/trunkgreen"
	"github.com/mschulkind-oss/tillr-drain/workflow"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/graphstore"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

func init() {
	if err := event.Register(joinConflictKind, Utility); err != nil {
		panic(err)
	}
}

const (
	// WorkflowRules lists the loader's refusal names; the command prints them in help.
	WorkflowRules = workflow.WorkflowRules
	// ReasonNodeScopeOutsideFence is the refusal reason when a stage's write_scope leaves its fence.
	ReasonNodeScopeOutsideFence = workflow.ReasonNodeScopeOutsideFence
	workflowCheckPathPrefix     = workflow.WorkflowCheckPathPrefix
)

// Only a loop restart continues a writer's existing candidate. Failover and
// other node retries still restart at the node boundary.
func isConflictAnswerWorkflow(d Decision) bool {
	return d.BlockConflict != nil && d.Workflow != nil && d.Workflow.Name == "conflict-answer"
}

func restartWriter(d Decision) bool {
	if !d.WorkflowRestart || d.Workflow == nil {
		return false
	}
	_, _, cause := splitRunID(d.RunRequest.RunID)
	node := d.Workflow.Stages[d.NodeIndex]
	return cause == "restart" && node.Kind == "agent" && node.Access == "write"
}

func (l *Loop) committedRestartBases(ctx context.Context, lane, nodeBase string) (itemBase, scopeBase string, err error) {
	// Prefer the live item boundary: a successful rebase updates the lane's
	// metadata, not the original run's archive.
	base := l.laneBase(lane)
	if base == "" {
		base = nodeBase
	}
	target := l.laneTarget(lane)
	head, err := l.revParse(ctx, target, "HEAD")
	if err != nil || base == "" || base == head {
		return "", nodeBase, err
	}
	ok, err := containsCommit(ctx, target, base, head)
	if err != nil || !ok {
		return "", nodeBase, err
	}
	if nodeBase != "" && base != nodeBase {
		// A node that started from the old trunk must not count the new
		// trunk's changes against its own fence after a rebase.
		onTrunk, err := containsCommit(ctx, target, nodeBase, base)
		if err != nil {
			return "", nodeBase, err
		}
		if onTrunk {
			return base, base, nil
		}
		ok, err := containsCommit(ctx, target, nodeBase, head)
		if err != nil || !ok {
			return "", nodeBase, err
		}
	}
	return base, nodeBase, nil
}

// stagedNodeRun retains proof of staging across repeated restart dispatches.
// Archives cover a crash after staging but before recordStagedNode; an unstaged
// first claim owns no preexisting lane contents.
func (l *Loop) stagedNodeRun(d Decision) (string, error) {
	if d.NodeStartRunID != "" {
		return d.NodeStartRunID, nil
	}
	check := func(id string) (bool, error) {
		if id == "" {
			return false, nil
		}
		_, err := os.Stat(filepath.Join(RunDir(l.cfg.Root, id), BaseSHAFile))
		if err == nil {
			return true, nil
		}
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	runID := d.RunRequest.RunID
	if ok, err := check(runID); err != nil || ok {
		if ok {
			return runID, nil
		}
		return "", err
	}
	base, turns, kind := splitRunID(runID)
	if turns == 0 {
		return "", nil
	}
	stems := []string{base}
	if bounded := boundRunIDBase(base); bounded != base {
		stems = append(stems, bounded)
	}
	if d.Workflow != nil && d.ItemID != "" && d.Attempt > 0 {
		nodeStem := boundRunIDBase(attemptRunID(d.ItemID, d.Attempt) + "-n" + strconv.Itoa(d.NodeIndex+1))
		if !slices.Contains(stems, nodeStem) {
			stems = append(stems, nodeStem)
		}
	}
	if turns <= 64 {
		for n := turns - 1; n >= 1; n-- {
			for _, stem := range stems {
				cand := markRunIDTurns(stem, kind, n)
				if ok, err := check(cand); err != nil || ok {
					if ok {
						return cand, nil
					}
					return "", err
				}
				for _, other := range runIDContinuationKinds {
					if other == kind {
						continue
					}
					alt := markRunIDTurns(stem, other, n)
					if ok, err := check(alt); err != nil || ok {
						if ok {
							return alt, nil
						}
						return "", err
					}
				}
			}
		}
	} else {
		entries, err := os.ReadDir(LoopDir(l.cfg.Root))
		if err != nil && !os.IsNotExist(err) {
			return "", err
		}
		type priorCandidate struct {
			id    string
			turns int
			same  bool
		}
		var priors []priorCandidate
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			eb, et, ek := splitRunID(entry.Name())
			if et >= 1 && et < turns && slices.Contains(stems, eb) {
				priors = append(priors, priorCandidate{id: entry.Name(), turns: et, same: ek == kind})
			}
		}
		sort.Slice(priors, func(i, j int) bool {
			if priors[i].turns != priors[j].turns {
				return priors[i].turns > priors[j].turns
			}
			if priors[i].same != priors[j].same {
				return priors[i].same
			}
			return priors[i].id < priors[j].id
		})
		for _, p := range priors {
			if ok, err := check(p.id); err != nil || ok {
				if ok {
					return p.id, nil
				}
				return "", err
			}
		}
	}
	for _, stem := range stems {
		if ok, err := check(stem); err != nil || ok {
			if ok {
				return stem, nil
			}
			return "", err
		}
	}
	return "", nil
}

// recordStagedNode retains proof that this node was staged. The first node's
// base names the actual target, including a fork checkout staging materialized.
// The archived base also covers a crash between staging and this write; no
// worker starts before this write.
func (l *Loop) recordStagedNode(ctx context.Context, d Decision) error {
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		works, err := readPending(tx.Reader())
		if err != nil {
			return err
		}
		work := works[d.ItemID]
		if work == nil || work.Done || work.Decision.RunRequest.RunID != d.RunRequest.RunID {
			return fmt.Errorf("workflow staging lost its claim for %s", d.RunRequest.RunID)
		}
		// The pending state is shared with concurrent plan reads, so the staged decision goes on a
		// copy instead of the shared record.
		staged := *work
		staged.Decision = d
		if !l.nonLanding && d.LaneID != "" {
			if stagedBase := l.laneBase(d.LaneID); stagedBase != "" {
				staged.BaseSHA = stagedBase
			}
		}
		return appendEffect(tx, dispatchStartedKind, d.RunRequest.RunID, &staged, l.cfg.Now().UTC())
	})
}

func startNode(tx *store.Tx, d Decision) error {
	if d.Workflow == nil {
		return nil
	}
	if err := flowgraph.StartNode(tx, d.ItemID, d.Attempt, d.Workflow.Stages[d.NodeIndex].ID, d.RunRequest.RunID, d.Seat, d.RunRequest.Route()); err != nil {
		return err
	}
	if drainmodel.IsResumedRunID(d.RunRequest.RunID) {
		// A resumed node reruns the stages after it: their settled rows came from the
		// returned run's output, which the resumed turn replaces.
		for _, stage := range d.Workflow.Stages[d.NodeIndex+1:] {
			if _, err := tx.Exec(`DELETE FROM node_runs WHERE item_id=? AND attempt=? AND node_id=?`, d.ItemID, d.Attempt, stage.ID); err != nil {
				return err
			}
			if _, err := tx.Exec(`DELETE FROM node_artifacts WHERE item_id=? AND attempt=? AND node_id=?`, d.ItemID, d.Attempt, stage.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

func (l *Loop) nodeOutcome(ctx context.Context, d Decision, outcome string) error {
	return l.nodeOutcomeWith(ctx, d, outcome, nil)
}

func (l *Loop) nodeOutcomeWith(ctx context.Context, d Decision, outcome string, before func(*store.Tx) error) error {
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	var graphKind graphstore.Kind
	var graphEnding graphstore.Ending
	var graphRecorded bool
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		if before != nil {
			if err := before(tx); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`UPDATE node_runs SET outcome=? WHERE run_id=?`, outcome, d.RunRequest.RunID); err != nil {
			return err
		}
		if d.Workflow != nil && d.NodeIndex >= 0 && d.NodeIndex < len(d.Workflow.Stages) {
			stage := d.Workflow.Stages[d.NodeIndex]
			kind := statedending.NodeKindForStage(stage.Kind, stage.Seat, stage.Access, stage.ID)
			ending, ok := statedending.EndingForOutcome(kind, outcome)
			if ok {
				if err := statedending.RecordEndingTx(tx, d.ItemID, d.Attempt, stage.ID, d.RunRequest.RunID, kind, ending, "drain:"+outcome, l.cfg.Now()); err != nil {
					return err
				}
				graphKind, graphEnding, graphRecorded = kind, ending, true
			}
		}
		return nil
	})
	if err == nil && graphRecorded {
		l.recordGraphEnding(ctx, d, d.RunRequest.RunID, graphKind, graphEnding)
	}
	return err
}

// recordGraphEnding writes the stage's ending to the item graph through graphstore
// (the Section 4.3 checks apply) and then applies the policy function. The legacy
// node_endings row stays the projection the views read until their cutover, so a graph
// refusal is not a drain failure: it is dropped here and the graph keeps its revision.
func (l *Loop) recordGraphEnding(ctx context.Context, d Decision, runID string, kind graphstore.Kind, ending graphstore.Ending) {
	stage := d.Workflow.Stages[d.NodeIndex]
	w := l.graphWriter()
	s := graphwire.Stage{ItemID: d.ItemID, Attempt: d.Attempt, StageID: stage.ID, RunID: runID, Kind: kind, Seat: stage.Seat, Write: stage.Access == "write"}
	if _, err := w.ReadGraph(ctx, d.ItemID); errors.Is(err, graphstore.ErrNoSuchItem) {
		_, _ = w.ImportLegacyRuns(ctx, d.ItemID, runID)
	}
	if err := w.Record(ctx, s, ending); err == nil {
		_, _ = w.Apply(ctx, d.ItemID, graphpolicy.Facts{})
	}
}

// graphWriter is the graph writer for every policy-evaluation path. It carries the
// declared foreign hook, if any, so no path falls back to the native table silently.
func (l *Loop) graphWriter() graphwire.Writer {
	return graphwire.Writer{Path: l.cfg.Store, Foreign: l.graphPolicyInvoke(), Report: l.reportGraphPolicy}
}

// reportGraphPolicy surfaces a foreign policy's waits and any fault (mover tooling).
// The native policy stays silent, as it always has.
func (l *Loop) reportGraphPolicy(itemID string, waits []graphpolicy.Wait, err error) {
	if l.graphPolicyInvoke() == nil || l.cfg.Report == nil {
		return
	}
	if err != nil {
		fmt.Fprintf(l.cfg.Report, "graph-policy fault on %s (mover tooling): %v\n", itemID, err)
		return
	}
	for _, w := range waits {
		fmt.Fprintf(l.cfg.Report, "graph-policy wait on %s: reason=%s mover=%s node=%s\n", itemID, w.Reason, w.Mover, w.Node)
	}
}

// graphPolicyInvoke returns the declared foreign policy invoker, or nil for the native policy.
func (l *Loop) graphPolicyInvoke() func(context.Context, []byte) ([]byte, error) {
	if p, ok := l.cfg.Steps.(interface {
		GraphPolicyInvoke() func(context.Context, []byte) ([]byte, error)
	}); ok {
		return p.GraphPolicyInvoke()
	}
	return nil
}

// forgetNodeSession ends the node's durable conversation on its exact route. A
// tooling obstacle leaves that conversation holding a prompt about a verdict path the
// tooling has since refused, so the next run must start fresh instead of resuming it.
func (l *Loop) forgetNodeSession(ctx context.Context, d Decision) error {
	nodeID, seat, ok := nodeSessionDecisionIdentity(&d)
	if !ok || d.ItemID == "" || d.RunRequest == nil || l.cfg.Store == "" {
		return nil
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		return flowgraph.DeleteNodeSession(tx, d.ItemID, nodeID, seat, d.RunRequest.Backend, d.RunRequest.Route())
	})
}

func (l *Loop) recordNodeEnding(ctx context.Context, d Decision, runID string, kind graphstore.Kind, ending graphstore.Ending, source string) error {
	if d.Workflow == nil || d.NodeIndex < 0 || d.NodeIndex >= len(d.Workflow.Stages) {
		return nil
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	stage := d.Workflow.Stages[d.NodeIndex]
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		return statedending.RecordEndingTx(tx, d.ItemID, d.Attempt, stage.ID, runID, kind, ending, source, l.cfg.Now())
	})
	if err == nil {
		l.recordGraphEnding(ctx, d, runID, kind, ending)
	}
	return err
}

func (l *Loop) recordNodeException(ctx context.Context, d Decision, rec run.Record, kind, observation string) error {
	if d.Workflow == nil || d.NodeIndex < 0 || d.NodeIndex >= len(d.Workflow.Stages) {
		return nil
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	stage := d.Workflow.Stages[d.NodeIndex]
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		return statedending.RecordExceptionTx(tx, d.ItemID, d.Attempt, stage.ID, rec.RunID, kind, observation, l.cfg.Now())
	})
}

func clearBreakerRetry(d *Decision) {
	d.BreakerRetryRunID = ""
	d.BreakerBinding = nil
	d.BreakerRetryBrief = ""
}

// Old successor snapshots can carry an ancestor's one-shot authorization.
// Only a passed spender on the persisted parent chain proves inheritance.
func clearInheritedBreakerRetry(r *store.Reader, d *Decision) error {
	if d.RunRequest == nil || d.Workflow == nil || d.NodeIndex <= 0 || d.NodeIndex >= len(d.Workflow.Stages) {
		return nil
	}
	var inherited bool
	err := r.QueryRow(`WITH RECURSIVE ancestry(run_id) AS (
		SELECT ?1
		UNION
		SELECT json_extract(advance.payload, '$.parent_run_id')
		FROM ancestry a JOIN events advance ON advance.seq = (
			SELECT seq FROM events WHERE kind = ?2 AND object_type = 'run' AND object_id = a.run_id
			ORDER BY seq DESC LIMIT 1
		)
		WHERE json_extract(advance.payload, '$.decision.item_id') = ?3
			AND json_extract(advance.payload, '$.decision.attempt') = ?4
			AND json_extract(advance.payload, '$.parent_run_id') <> ''
	)
	SELECT EXISTS (
		SELECT 1 FROM events e JOIN node_runs n
			ON n.item_id = e.object_id AND n.run_id = json_extract(e.payload, '$.retry_run_id')
		JOIN ancestry a ON a.run_id = n.run_id AND a.run_id <> ?1
		WHERE e.kind = ?5 AND e.object_id = ?3 AND json_extract(e.payload, '$.mechanic_run_id') = ?6
			AND n.attempt = ?4 AND n.node_id <> ?7 AND n.outcome = 'passed'
	)`, d.RunRequest.RunID, nodeAdvancedKind, d.ItemID, d.Attempt,
		internalplanner.BreakerRetrySpentKind, d.BreakerRetryRunID, d.Workflow.Stages[d.NodeIndex].ID).Scan(&inherited)
	if err == nil && inherited {
		clearBreakerRetry(d)
	}
	return err
}

// advanceNode retains the lane and base while replacing the current pending run.
// The scheduler dispatches it on the next pass, only after settlement releases its
// examination lease. It never resets the worktree between nodes.
func (l *Loop) advanceNode(ctx context.Context, d Decision, base, report string) error {
	if inParallelGroupMember(ctx) {
		// The parallel writer group owns its single advance (D-PWS1).
		return nil
	}
	next := d
	next.Parallel = nil
	// Continuation state belongs to the node that produced it, not to its successor.
	next.DesignContinuationFrom = ""
	next.DesignContinuationHead = ""
	next.DesignerSessionID = ""
	if next.RunRequest != nil {
		next.RunRequest.Resume = false
		next.RunRequest.SessionTurn = false
		next.RunRequest.ResumePrompt = ""
	}
	// Successors normally keep the repaired checkout, not the return dispatch mode.
	next.Returned = nil
	next.RetryCandidate = nil
	next.RepeatedCall = nil
	clearBreakerRetry(&next)
	next.WorkerSessionReason = ""
	// The durable binding remains in node_sessions; only the decision's selected
	// handle belongs to the finished node and must not leak into its successor.
	next.NodeSession = nil
	next.SessionHandoff = ""
	if d.BlockConflict == nil {
		next.ConflictID = ""
	}
	if isConflictAnswerNode(d, "answer") && d.RunRequest != nil {
		// The answer's committed head is the check's candidate, so the answer's continuation
		// head must not reset the checkout before the check inspects HEAD (stage.go).
		next.DesignContinuationFrom = ""
		next.DesignContinuationHead = ""
		next.AnswerRunID = d.RunRequest.RunID
	}
	if classificationNode(d.Workflow.Stages[d.NodeIndex]) {
		delivery, err := l.recordedDelivery(ctx, d.ItemID)
		if err != nil {
			return err
		}
		next.Workflow = workflowForDelivery(d.Workflow, delivery)
		next.Workflow, err = l.applyPrincipleZeroOnClassify(ctx, next.Workflow, d.ItemID, delivery)
		if err != nil {
			return err
		}
	}
	index, err := l.nextWorkflowNode(ctx, next)
	if err != nil {
		return err
	}
	if index < 0 {
		return fmt.Errorf("workflow-next-node: no ready successor")
	}
	next.NodeIndex = index
	next.PreviousReport = report
	if classificationNode(d.Workflow.Stages[d.NodeIndex]) {
		next.NodeBaseSHA = ""
	} else if !l.nonLanding {
		head, err := l.revParse(ctx, l.laneTarget(d.LaneID), "HEAD")
		if err != nil {
			return err
		}
		next.NodeBaseSHA = head
	}
	next.NodeStartRunID = ""
	next.WorkflowRestart = false
	next.UnreadFooter = ""
	next.UnreadReportRestart = false
	next.ClassifyRetried = false
	next.ClassifyRetry = ""
	next.OrphanedRestart = false
	next.OrphanedRepeat = false
	next.NodeInfraFailures = 0
	next.InfrastructureFrom = ""
	next.WorkflowRelease = false
	next.FreshNodeStage = false
	next.FilingRead = false
	// The kept readers were recorded at the attempt's claim; a later node continues the
	// lane, so it is no fresh retry start.
	next.ReusedNodes, next.ReusedAttempt = nil, 0
	stage := next.Workflow.Stages[next.NodeIndex]
	next.Seat = stage.Seat
	next.Action, next.Reason = ActionDispatch, "workflow-next-node"
	next.From, next.To = "running", "running"
	runID := workflowNodeRunID(next, next.NodeIndex)
	if drainmodel.IsResumedRunID(d.RunRequest.RunID) {
		// The stages after a resumed node rerun in the same attempt; the first run of
		// each already owns its plain node id, so the rerun takes the resume's.
		runID = drainmodel.ResumedNodeRunID(d.RunRequest.RunID, runID)
	}
	if stage.Kind == "command" || stage.Kind == "join" {
		next.RunRequest = commandRequest(stage, d.ItemID, d.LaneID, runID)
	} else {
		judgeBackend := l.cfg.Policy.FirstBackend(d.ItemID, stage.Seat)
		if isCompetitionJudgeNode(StageSpec{Node: &stage}) {
			if err := l.checkCompetitionJudgeOverlap(ctx, next, judgeBackend); err != nil {
				return err
			}
		}
		next.RunRequest = l.cfg.Policy.Request(d.ItemID, d.LaneID, runID, judgeBackend)
		if ms := resolveStageTimeoutMS(next.WithItemTimeout(stage), next.RunRequest.TimeoutMS, l.cfg.DefaultNodeTimeoutMS); ms > 0 {
			next.RunRequest.ApplyTimeoutMS(ms)
		}
	}
	if next.RunRequest == nil {
		return fmt.Errorf("workflow seat %s cannot build a request", stage.Seat)
	}
	next.RunRequest.NodeID = stage.ID
	// The finished node's pinned designer session belongs to the harness that created it;
	// a successor on another backend starts fresh from the handoff instead of resuming it.
	if next.DesignerSessionID != "" && d.RunRequest != nil && d.RunRequest.Backend != next.RunRequest.Backend {
		next.DesignerSessionID = ""
	}
	next.RunRequest.WorkingDir = d.RunRequest.WorkingDir
	stampDecisionRequest(next, next.RunRequest)
	identifyDecision(&next)
	if err := l.ensureRunReleased(ctx, releaseRunRequest{
		ItemID: d.ItemID,
		RunID:  d.RunRequest.RunID,
		NodeID: d.Workflow.Stages[d.NodeIndex].ID,
		LaneID: d.LaneID,
	}); err != nil {
		if isRunReleaseFailed(err) {
			return nil
		}
		return err
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	owner, err := l.currentLoopOwner()
	if err != nil {
		return err
	}
	var released bool
	var passedKind graphstore.Kind
	var passedEnding graphstore.Ending
	at := l.cfg.Now().UTC()
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		blocked, err := itemDependencyBlocked(tx.Reader(), d.ItemID)
		if err != nil {
			return err
		}
		nextBase := base
		finishedStage := d.Workflow.Stages[d.NodeIndex]
		kind, ending := passedEndingFor(finishedStage)
		if err := statedending.RecordEndingTx(tx, d.ItemID, d.Attempt, finishedStage.ID, d.RunRequest.RunID, kind, ending, "drain:passed", at); err != nil {
			return err
		}
		passedKind, passedEnding = kind, ending
		// A read-only stage that left nothing committed holds no lane: the successor
		// restages on the current trunk tip when it next dispatches, whether or not it
		// is held on a dependency. The first writing stage's base is cut from that tip.
		uncommitted := finishedStage.Access == "read_only" && (classificationNode(finishedStage) || next.NodeBaseSHA == base)
		if (blocked && l.nonLanding) || (uncommitted && !l.nonLanding) {
			released = true
			if classificationNode(finishedStage) || (finishedStage.Access == "read_only" && (!l.nonLanding || d.NodeIndex == 0)) {
				nextBase = ""
				next.NodeBaseSHA = ""
				next.FreshNodeStage = true
			}
		}
		return appendEffect(tx, nodeAdvancedKind, next.RunRequest.RunID, pendingWork{Decision: next, BaseSHA: nextBase, Ready: true, LaneReleased: released, ParentRunID: d.RunRequest.RunID, Owner: owner, Examining: true}, at)
	})
	if err == nil {
		l.recordGraphEnding(ctx, d, d.RunRequest.RunID, passedKind, passedEnding)
	}
	if err == nil && released {
		l.signalPassWake()
	}
	return err
}

// passedEndingFor is the graph kind and ending that a settled stage records when it passes.
func passedEndingFor(stage WorkflowStage) (graphstore.Kind, graphstore.Ending) {
	kind := statedending.NodeKindForStage(stage.Kind, stage.Seat, stage.Access, stage.ID)
	ending := graphstore.Ending{Cause: "submitted"}
	switch kind {
	case graphstore.KindCommand, graphstore.KindJudge, graphstore.KindGateRun:
		ending = graphstore.Ending{Cause: "pass"}
	case graphstore.KindJoin:
		ending = graphstore.Ending{Cause: "joined"}
	}
	return kind, ending
}

// releaseMemberRun releases one parallel writer's own run lease. The group's single examination
// releases only the primary run, so each member releases its own here (D-PWS1).
func (l *Loop) releaseMemberRun(ctx context.Context, d Decision) error {
	err := l.ensureRunReleased(ctx, releaseRunRequest{
		ItemID: d.ItemID,
		RunID:  d.RunRequest.RunID,
		NodeID: d.Workflow.Stages[d.NodeIndex].ID,
		LaneID: d.LaneID,
	})
	if err != nil && isRunReleaseFailed(err) {
		return nil
	}
	return err
}

// recordParallelMemberEnding records a sibling writer's ending in the table and the item graph,
// then releases its run. The group transition records the primary's ending; each sibling's
// ending stays its own, as on base (D-PWS1).
func (l *Loop) recordParallelMemberEnding(ctx context.Context, d Decision) error {
	if err := l.releaseMemberRun(ctx, d); err != nil {
		return err
	}
	stage := d.Workflow.Stages[d.NodeIndex]
	kind, ending := passedEndingFor(stage)
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	at := l.cfg.Now().UTC()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return statedending.RecordEndingTx(tx, d.ItemID, d.Attempt, stage.ID, d.RunRequest.RunID, kind, ending, "drain:passed", at)
	}); err != nil {
		return err
	}
	l.recordGraphEnding(ctx, d, d.RunRequest.RunID, kind, ending)
	return nil
}

func itemDependencyBlocked(r *store.Reader, itemID string) (bool, error) {
	hasEdges, err := tableExists(r, "item_edges")
	if err != nil || !hasEdges {
		return false, err
	}
	declared, err := definition.ForReader(r)
	if err != nil {
		return false, err
	}
	findingCol := "0"
	var hasFindingCol bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('items') WHERE name = 'finding')`).Scan(&hasFindingCol); err != nil {
		return false, err
	}
	if hasFindingCol {
		findingCol = "COALESCE(i.finding, '') != ''"
	}
	query := `SELECT e.blocked_by, COALESCE(i.state, ''), COALESCE(NULLIF(e.kind, ''), '` + item.EdgeKindBlockedBy + `'), ` + findingCol + ` FROM item_edges e LEFT JOIN items i ON i.item_id = e.blocked_by WHERE e.item_id = ? AND COALESCE(NULLIF(e.kind, ''), '` + item.EdgeKindBlockedBy + `') != 'derived_from'`
	rows, err := r.Query(query, itemID)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	type depRow struct {
		target, state, kind string
		hasFinding          bool
	}
	var deps []depRow
	for rows.Next() {
		var dep depRow
		if err := rows.Scan(&dep.target, &dep.state, &dep.kind, &dep.hasFinding); err != nil {
			return false, err
		}
		deps = append(deps, dep)
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	for _, dep := range deps {
		if dep.state == "" {
			return true, nil
		}
		if edgeSatisfied(declared.Parsed, dep.kind, dep.state, dep.hasFinding) {
			continue
		}
		if closedState(declared.Parsed, dep.state) {
			rep, rerr := resolveBlockerReplacement(r, declared.Parsed, dep.target)
			if rerr != nil {
				return false, rerr
			}
			if rep != dep.target {
				var repState string
				var repFinding bool
				repQuery := `SELECT state, 0 FROM items WHERE item_id = ?`
				if hasFindingCol {
					repQuery = `SELECT state, COALESCE(finding, '') != '' FROM items WHERE item_id = ?`
				}
				if err := r.QueryRow(repQuery, rep).Scan(&repState, &repFinding); err == nil && edgeSatisfied(declared.Parsed, dep.kind, repState, repFinding) {
					continue
				}
			}
		}
		return true, nil
	}
	return false, nil
}

const (
	quickWayFile         = "do-it-now"
	planQuickWayKind     = "drain.plan-quick"
	planQuickRefusedKind = "drain.plan-quick-refused"
	noChangeFile         = "no-change.json"
	noChangeKind         = "drain.no-change"
)

func (l *Loop) allowsNoChangeDecision(d Decision) bool {
	if d.Seat == "verify" {
		return false
	}
	var stage *WorkflowStage
	if d.Workflow != nil {
		if d.NodeIndex < 0 || d.NodeIndex >= len(d.Workflow.Stages) {
			return false
		}
		stage = &d.Workflow.Stages[d.NodeIndex]
	}
	isFork := l.laneForkTarget(d.LaneID) != ""
	return allowsSingleWorkerNoChange(d.Workflow, stage, d.SelectedWorkflow, d.ItemID, isFork, d.BlockConflict, nil, d.DeskDocument) ||
		allowsPlanNoChange(d.Workflow, stage, d.ItemID, isFork, d.BlockConflict, nil, d.DeskDocument)
}

func (l *Loop) settleNoChangeNode(ctx context.Context, d Decision, rec run.Record, base string, finding landingOfferFinding, artifacts []nodeArtifact) error {
	stage := d.Workflow.Stages[d.NodeIndex]
	record := noChangeRecord{
		ItemID:      d.ItemID,
		Attempt:     d.Attempt,
		NodeID:      stage.ID,
		RunID:       rec.RunID,
		BaseSHA:     base,
		Cause:       strings.TrimSpace(finding.Cause),
		Evidence:    strings.TrimSpace(finding.Evidence),
		WhyNoChange: strings.TrimSpace(finding.WhyNoChange),
	}
	scratchDir := run.DurableDir(l.laneDirPath(d.LaneID), rec.RunID)
	if err := writeLandingArtifact(scratchDir, noChangeFile, record); err != nil {
		return err
	}
	runDir := RunDir(l.cfg.Root, rec.RunID)
	if err := os.MkdirAll(runDir, 0755); err != nil {
		return err
	}
	if err := writeLandingArtifact(runDir, noChangeFile, record); err != nil {
		return err
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		seen, err := judgmentSeen(tx, noChangeKind, "run", rec.RunID)
		if err != nil {
			return err
		}
		if seen == 0 {
			if err := appendEffect(tx, noChangeKind, rec.RunID, map[string]any{
				"item_id":  record.ItemID,
				"attempt":  record.Attempt,
				"node_id":  record.NodeID,
				"run_id":   record.RunID,
				"base_sha": record.BaseSHA,
				"finding": landingOfferFinding{
					Cause:       record.Cause,
					Evidence:    record.Evidence,
					WhyNoChange: record.WhyNoChange,
				},
			}, l.cfg.Now().UTC()); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`UPDATE node_runs SET outcome='passed' WHERE run_id=?`, rec.RunID); err != nil {
			return err
		}
		for _, a := range artifacts {
			if _, err := tx.Exec(
				`INSERT INTO node_artifacts(item_id,attempt,node_id,run_id,name,type,sha256,location) VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(item_id,attempt,node_id,name) DO NOTHING`,
				d.ItemID, d.Attempt, stage.ID, rec.RunID, a.Name, a.Type, a.SHA256, a.Location,
			); err != nil {
				return err
			}
		}
		if stage.ID == "plan" {
			for i, st := range d.Workflow.Stages {
				if st.ID == "work" {
					if _, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES(?,?,?,?, 'skipped') ON CONFLICT(item_id,attempt,node_id) DO NOTHING`, d.ItemID, d.Attempt, st.ID, attemptRunID(d.ItemID, d.Attempt)+"-n"+strconv.Itoa(i+1)); err != nil {
						return err
					}
					break
				}
			}
		}
		return nil
	})
}

func checkNoChangePlanOutputs(root string, d Decision) ([]nodeArtifact, error) {
	stage := d.Workflow.Stages[d.NodeIndex]
	if _, hasDelivery := stage.Outputs[deliveryOutput]; hasDelivery && classificationNode(stage) {
		w := *d.Workflow
		w.Stages = append([]WorkflowStage(nil), d.Workflow.Stages...)
		outputs := map[string]string{}
		for name, typ := range stage.Outputs {
			if name != deliveryOutput {
				outputs[name] = typ
			}
		}
		w.Stages[d.NodeIndex].Outputs = outputs
		d.Workflow = &w
	}
	return checkNodeOutputs(root, d)
}

func planAllowsQuickWay(stage WorkflowStage) bool {
	return (stage.Kind == "" || stage.Kind == "agent") && stage.Seat == "plan" && stage.Access != "read_only" && !(stage.ID == "classify" && classificationNode(stage))
}

func planTookQuickWay(root string, d Decision) (bool, error) {
	if d.Workflow == nil || d.NodeIndex < 0 || d.NodeIndex >= len(d.Workflow.Stages) {
		return false, nil
	}
	stage := d.Workflow.Stages[d.NodeIndex]
	if !planAllowsQuickWay(stage) {
		return false, nil
	}
	path := filepath.Join(nodeOutputsDir(root, d.RunRequest.RunID), quickWayFile)
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() {
		return false, fmt.Errorf("plan-quick-invalid: %s is not a regular file", quickWayFile)
	}
	return true, nil
}

func (l *Loop) settleQuickWay(ctx context.Context, d Decision) error {
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		var alreadyQuick int
		if err := tx.QueryRow(`SELECT quick_way FROM node_runs WHERE run_id=?`, d.RunRequest.RunID).Scan(&alreadyQuick); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if _, err := tx.Exec(`UPDATE node_runs SET outcome='passed', quick_way=1 WHERE run_id=?`, d.RunRequest.RunID); err != nil {
			return err
		}
		outcomes, err := workflowOutcomes(tx.Reader(), d.ItemID, d.Attempt)
		if err != nil {
			return err
		}
		for i, stage := range d.Workflow.Stages {
			if outcomes[stage.ID] == "" {
				if _, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES(?,?,?,?, 'skipped') ON CONFLICT(item_id,attempt,node_id) DO NOTHING`, d.ItemID, d.Attempt, stage.ID, attemptRunID(d.ItemID, d.Attempt)+"-n"+strconv.Itoa(i+1)); err != nil {
					return err
				}
			}
		}
		if alreadyQuick == 0 {
			stage := d.Workflow.Stages[d.NodeIndex]
			if err := appendEffect(tx, planQuickWayKind, d.RunRequest.RunID, map[string]any{
				"item_id": d.ItemID,
				"attempt": d.Attempt,
				"node_id": stage.ID,
				"run_id":  d.RunRequest.RunID,
			}, l.cfg.Now().UTC()); err != nil {
				return err
			}
		}
		return nil
	})
}

func (l *Loop) settleQuickWayRefused(ctx context.Context, d Decision, size candidateSize) error {
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE node_runs SET outcome='passed', quick_way=0 WHERE run_id=?`, d.RunRequest.RunID); err != nil {
			return err
		}
		if slot := evaluatorSlot(d.Workflow); slot != "" {
			outcomes, err := workflowOutcomes(tx.Reader(), d.ItemID, d.Attempt)
			if err != nil {
				return err
			}
			for i, stage := range d.Workflow.Stages {
				if outcomes[stage.ID] == "" && stage.ID != slot {
					if _, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES(?,?,?,?, 'skipped') ON CONFLICT(item_id,attempt,node_id) DO NOTHING`, d.ItemID, d.Attempt, stage.ID, attemptRunID(d.ItemID, d.Attempt)+"-n"+strconv.Itoa(i+1)); err != nil {
						return err
					}
				}
			}
		}
		seen, err := judgmentSeen(tx, planQuickRefusedKind, "run", d.RunRequest.RunID)
		if err != nil {
			return err
		}
		if seen == 0 {
			stage := d.Workflow.Stages[d.NodeIndex]
			if err := appendEffect(tx, planQuickRefusedKind, d.RunRequest.RunID, map[string]any{
				"item_id":        d.ItemID,
				"attempt":        d.Attempt,
				"node_id":        stage.ID,
				"run_id":         d.RunRequest.RunID,
				"candidate_size": size,
			}, l.cfg.Now().UTC()); err != nil {
				return err
			}
		}
		return nil
	})
}

// completedReadOnlyArtifacts reports whether d is a read-only, artifact-producing
// agent workflow node whose declared outputs are present and valid after an exit-0
// or budget-exhausted run. Such nodes produce no git commit, so a valid artifact
// (for example classify's artifacts/delivery) completes the node and must not enter
// the uncommitted-work wall continuation or be held as run-unjudged.
func (l *Loop) completedReadOnlyArtifacts(d Decision, rec run.Record, log string) bool {
	if d.Workflow == nil || d.NodeIndex < 0 || d.NodeIndex >= len(d.Workflow.Stages) || d.RunRequest == nil {
		return false
	}
	stage := d.Workflow.Stages[d.NodeIndex]
	if stage.Kind != "agent" || stage.Access != "read_only" || len(stage.Outputs) == 0 {
		return false
	}
	footer := reportFooter(log)
	if footer == "blocked" || footer == "failed" {
		return false
	}
	exitedOK := rec.State == run.StateExited && rec.ExitCode != nil && *rec.ExitCode == 0 &&
		rec.EndCause != run.EndProviderError && rec.EndCause != run.EndAdapterFault && rec.EndCause != run.EndRepeatingCall
	budgetExhausted := rec.EndCause == run.EndBudgetExhausted && (rec.State == run.StateExited || rec.State == run.StateTimedOut)
	if !exitedOK && !budgetExhausted {
		return false
	}
	arts, err := checkNodeOutputs(l.cfg.Root, d)
	if err != nil || len(arts) == 0 {
		return false
	}
	if classificationNode(stage) {
		if _, err := classifyDelivery(l.cfg.Root, arts, false); err != nil {
			return false
		}
	}
	return true
}

func settlesFiledRequestConflictNoCommit(d Decision) bool {
	return d.BlockConflict != nil && d.BlockConflict.TriageVersion == "" && d.BlockConflict.BodyRef == "" && d.RunRequest != nil
}

func (l *Loop) settleNode(ctx context.Context, d Decision, rec run.Record, log, base string, result *LoopResult, offered bool) (bool, error) {
	return l.settleNodeFormat(ctx, d, rec, log, base, result, offered, nil)
}

// classifyOutputFaultNode is the read-only classify seat only. boundary.ClassificationNode also
// matches read-only plan-seat stages that declare a delivery output; those keep their existing
// blocked routing.
func classifyOutputFaultNode(stage WorkflowStage) bool {
	return classificationNode(stage) && stage.Seat == "classify"
}

// Reasons a classify restart carries into its brief (Decision.ClassifyRetry).
const (
	classifyRetryOutputWrite   = "output-write"
	classifyRetryInvalidPrefix = "invalid-obstacle: "
)

// probeOutputDirWritable creates the directory and a temporary file inside it, then removes the
// file, so a read-only or unwritable output directory is caught before a retry.
func probeOutputDirWritable(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".write-probe-*")
	if err != nil {
		return err
	}
	name := f.Name()
	if err := f.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	return os.Remove(name)
}

// classifyDeliveryWritten answers whether the classify node left its declared delivery file.
func classifyDeliveryWritten(dir string) bool {
	info, err := os.Lstat(filepath.Join(dir, boundary.DeliveryOutput))
	return err == nil && info.Mode().IsRegular()
}

// settleClassifyFault settles a blocked classify node that names a declared-output write
// failure, or an invalid obstacle, as a mechanical runtime fault (D-COR2). A verified-writable
// output directory gets one restart with a notice; a failed probe or a repeat holds the item for
// whale as an infrastructure repeat. It never records an owner obstacle. A valid obstacle that is
// not an output fault, with a delivery file or a writable directory, keeps its existing routing.
func (l *Loop) settleClassifyFault(ctx context.Context, d Decision, base string, rec run.Record, log string, result *LoopResult) (bool, error) {
	if classifyDecisionAttempt(d, rec, log) == AttemptInfrastructure {
		return false, nil
	}
	dir := nodeOutputsDir(l.cfg.Root, rec.RunID)
	obs := parseObstacle(log)
	writeFault := triage.IsClassifyOutputWrite(obs)
	malformed := !writeFault && obs.Problem != ""
	if !writeFault && !malformed && classifyDeliveryWritten(dir) {
		return false, nil
	}
	probeErr := probeOutputDirWritable(dir)
	if !writeFault && !malformed && probeErr == nil {
		return false, nil
	}
	if probeErr == nil && !d.ClassifyRetried {
		d.ClassifyRetried = true
		d.ClassifyRetry = classifyRetryOutputWrite
		preserve := "classify output write fault"
		if !writeFault {
			d.ClassifyRetry = classifyRetryInvalidPrefix + obs.Problem
			preserve = "classify obstacle invalid"
		}
		d.UnreadFooter = ""
		d.UnreadReportRestart = false
		return true, l.restartWorkflowNode(ctx, d, base, rec, "restart", preserve)
	}
	detail := "classify output write fault repeated after one verified retry"
	switch {
	case probeErr != nil:
		detail = "classify output directory is not writable: " + probeErr.Error()
	case !writeFault:
		detail = "classify report malformed after one restart: " + obs.Problem
	}
	if err := l.nodeOutcome(ctx, d, "fault"); err != nil {
		return true, err
	}
	if err := l.holdItemFault(ctx, Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: rec.RunID}, ReasonInfrastructureRepeat, detail); err != nil {
		return true, err
	}
	if stop := l.abandon(ctx, d.LaneID, rec.RunID, l.headOf(ctx, d.LaneID), ReasonInfrastructureRepeat); stop != "" {
		return true, retainedAfter(d.LaneID, stop)
	}
	return true, l.markExamined(ctx, d)
}

// classifyRetryNotice is the one-time restart notice for a classify node. It names the restarted
// run's own output directory and delivery file, so the scout writes where the directory was
// verified writable.
func classifyRetryNotice(root, runID, reason string) string {
	if reason == classifyRetryOutputWrite {
		dir := nodeOutputsDir(root, runID)
		return "The earlier classify run could not write its declared delivery file. Its output directory was verified writable by a create-and-remove probe, so this is a mechanical fault and this run gets one retry. Write the declared delivery file at `" +
			filepath.Join(dir, boundary.DeliveryOutput) + "` (this run's TILLR_OUTPUTS_DIR is `" + dir + "`)."
	}
	problem := strings.TrimPrefix(reason, classifyRetryInvalidPrefix)
	return "The earlier classify run ended with an invalid obstacle: " + problem + ". The obstacle kinds are closed: " + triage.ClosedKindsText() +
		". Any other kind is rejected. This is the one restart for an invalid obstacle."
}

func (l *Loop) settleNodeFormat(ctx context.Context, d Decision, rec run.Record, log, base string, result *LoopResult, offered bool, formatResumePrompt *string) (bool, error) {
	if evaluatorNode(d) {
		return l.settleEvaluator(ctx, d, rec, base, result)
	}
	if joinStage(d) {
		return l.settleJoinStage(ctx, d, rec, base, result)
	}
	stage := d.Workflow.Stages[d.NodeIndex]
	quickWay, err := planTookQuickWay(l.cfg.Root, d)
	if err != nil {
		return true, err
	}
	preconditionRan := stage.Precondition != nil && d.RunRequest != nil && rec.RunID == d.RunRequest.RunID+"-pre"
	effectiveAccess := stage.Access
	if quickWay {
		effectiveAccess = "write"
	}
	if preconditionRan {
		effectiveAccess = "read_only"
	}
	if stage.Kind == "command" {
		if handled, err := l.replayCommandHold(ctx, d); handled || err != nil {
			return true, err
		}
	}
	if !l.nonLanding && d.LaneID != "" && d.RunRequest != nil && !strings.HasPrefix(d.RunRequest.WorkingDir, "nodes/") {
		rb, hasReceipt, _ := trunkgreen.ReadRebasedBase(run.DurableDir(l.laneDirPath(d.LaneID), rec.RunID))
		hasReceipt = hasReceipt && rb.EffectiveBaseSHA != ""
		mainSHA, _ := l.revParse(ctx, l.cfg.Root, l.trunkRef())
		clean, err := l.cleanStaleItemBase(ctx, d.LaneID, d.RunRequest.WorkingDir, mainSHA)
		if err != nil {
			return true, err
		}
		blocked, err := l.unpreservedStaleItemBase(ctx, d.LaneID, d.RunRequest.WorkingDir, mainSHA)
		if err != nil {
			return true, err
		}
		if hasReceipt || clean || blocked != "" {
			_, err := l.settleRebasedBaseForRecovery(ctx, d.LaneID, d.ItemID, rec.RunID, d.RunRequest.WorkingDir, mainSHA, l.cfg.Now().UTC())
			if errors.Is(err, errStaleItemBaseRecovered) {
				// The lane is back on trunk with no candidate: retire the run without a settle fault.
				if err := l.nodeOutcome(ctx, d, "unjudged"); err != nil {
					return true, err
				}
				if stop := l.abandonFromBase(ctx, d.LaneID, rec.RunID, "", mainSHA, "stale item base recovered on a clean lane with no candidate"); stop != "" {
					return true, retainedAfter(d.LaneID, stop)
				}
				return true, l.markExamined(ctx, d)
			}
			if err != nil {
				return true, err
			}
		}
	}
	stagedBase := l.laneBase(d.LaneID)
	if stagedBase != "" {
		base = stagedBase
	}
	target := l.nodeTarget(d)
	if l.nonLanding {
		target = l.plainWorkingTarget(d)
		if effectiveAccess == "read_only" {
			violations, restored, err := l.checkPlainReadOnlyTarget(ctx, rec.RunID, target)
			if err != nil {
				return true, err
			}
			if len(violations) > 0 {
				if err := l.nodeOutcome(ctx, d, "refused"); err != nil {
					return true, err
				}
				detail := fmt.Sprintf("%s: node %s violated its read_only worktree boundary (%s)", ScopeEscape, stage.ID, violations[0].Detail)
				if !restored {
					detail += " (restore failed)"
				}
				c := Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: rec.RunID, Worktree: target, BaseSHA: base, RefusalDetail: detail}
				if err := l.refuse(ctx, c, result, RefusalFence); err != nil {
					return true, err
				}
				if stop := l.abandon(ctx, d.LaneID, rec.RunID, "", "workflow node violated its worktree boundary: "+stage.ID); stop != "" {
					return true, retainedAfter(d.LaneID, stop)
				}
				return true, l.markExamined(ctx, d)
			}
		} else if effectiveAccess == "write" {
			detail, err := l.checkPlainWriteTarget(ctx, rec.RunID, target, stage.WriteScope.Paths)
			if err != nil {
				return true, err
			}
			if detail != "" {
				if err := l.nodeOutcome(ctx, d, "refused"); err != nil {
					return true, err
				}
				refDetail := "node " + stage.ID + ": " + detail
				c := Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: rec.RunID, Worktree: target, BaseSHA: base, RefusalDetail: refDetail}
				if err := l.refuse(ctx, c, result, RefusalFence); err != nil {
					return true, err
				}
				if stop := l.abandon(ctx, d.LaneID, rec.RunID, "", refDetail); stop != "" {
					return true, retainedAfter(d.LaneID, stop)
				}
				return true, l.markExamined(ctx, d)
			}
		}
	}
	var head, nodeBase, dirty string
	if !l.nonLanding {
		head, err = l.revParse(ctx, target, "HEAD")
		if err != nil {
			return true, err
		}
		if _, err := os.Stat(l.graphExitReadPath(d.LaneID, rec.RunID)); err == nil {
			if head != base {
				return true, Externalf("recorded no-commit graph head changed: %s", d.ItemID)
			}
			c := Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: rec.RunID, BaseSHA: base, HeadSHA: head, Worktree: target}
			return true, l.settleGraphExit(ctx, d, c)
		} else if !os.IsNotExist(err) {
			return true, err
		}
		nodeBase = d.NodeBaseSHA
		if !l.nonLanding && d.LaneID != "" && !strings.HasPrefix(d.RunRequest.WorkingDir, "nodes/") {
			if rb, ok, _ := trunkgreen.ReadRebasedBase(run.DurableDir(l.laneDirPath(d.LaneID), rec.RunID)); ok && rb.EffectiveBaseSHA != "" {
				if laneNodeBase := l.laneFile(d.LaneID, BaseSHAFile); laneNodeBase != "" {
					nodeBase = laneNodeBase
				}
			}
		}
		if nodeBase == "" {
			nodeBase = l.laneBase(d.LaneID)
			if nodeBase == "" {
				nodeBase = base
			}
		}
		if isConflictAnswerNode(d, "answer") {
			nodeBase = l.conflictAnswerDiffBase(ctx, target, base, nodeBase, head)
		}
		dirty, err = l.git(ctx, target, "status", "--porcelain", "--untracked-files=all")
		if err != nil {
			return true, err
		}
		uncleanNoChange := plannedWritePiece(stage) && head == nodeBase && reportFooter(log) == "done" && strings.TrimSpace(dirty) != ""
		if isConflictAnswerNode(d, "check") && (head != nodeBase || strings.TrimSpace(dirty) != "") {
			_, _ = l.git(ctx, target, "reset", "--hard", nodeBase)
			_, _ = l.git(ctx, target, "clean", "-fd")
			if strings.Contains(rec.RunID, "-readonly-reset") || d.Reason == "workflow-node-readonly-reset" {
				detail := "node " + stage.ID + " violated its read_only worktree boundary twice"
				if err := l.nodeOutcome(ctx, d, "refused"); err != nil {
					return true, err
				}
				if err := l.holdItemFault(ctx, Candidate{ItemID: d.ItemID, RunID: rec.RunID, LaneID: d.LaneID, BaseSHA: base, HeadSHA: nodeBase}, ReasonSettleFailed, detail); err != nil {
					return true, err
				}
				if stop := l.abandon(ctx, d.LaneID, rec.RunID, nodeBase, detail); stop != "" {
					return true, retainedAfter(d.LaneID, stop)
				}
				return true, l.markExamined(ctx, d)
			}
			return true, l.recordWorkflowRestart(ctx, d, base, rec, "readonly-reset", "", false)
		}
		if stage.Kind == "agent" && !preconditionRan && effectiveAccess == "read_only" && (head != nodeBase || strings.TrimSpace(dirty) != "") {
			return true, l.settleReadOnlyBoundaryViolation(ctx, d, stage, rec, target, base, nodeBase, head, dirty, result)
		}
		if (effectiveAccess == "read_only" && head != nodeBase) || ((effectiveAccess == "read_only" || stage.Kind == "command" || preconditionRan) && strings.TrimSpace(dirty) != "") || uncleanNoChange {
			if err := l.nodeOutcome(ctx, d, "refused"); err != nil {
				return true, err
			}
			detail := "node " + stage.ID + " violated its " + effectiveAccess + " worktree boundary"
			if uncleanNoChange {
				detail = "node " + stage.ID + " reported done without a commit but left uncommitted changes"
			}
			c := Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: rec.RunID, Worktree: target, BaseSHA: base, HeadSHA: head, RefusalDetail: detail}
			if err := l.refuse(ctx, c, result, RefusalFence); err != nil {
				return true, err
			}
			if stop := l.abandon(ctx, d.LaneID, rec.RunID, head, "workflow node violated its worktree boundary: "+stage.ID); stop != "" {
				return true, retainedAfter(d.LaneID, stop)
			}
			return true, l.markExamined(ctx, d)
		}
	}
	if preconditionRan {
		if rec.State != run.StateExited || rec.ExitCode == nil || (*rec.ExitCode != 1 && *rec.ExitCode != 77) {
			if err := l.nodeOutcomeWith(ctx, d, "fault", func(tx *store.Tx) error { return l.recordCommandPreflight(tx, d, target, preconditionRan) }); err != nil {
				return true, err
			}
			if stop := l.abandon(ctx, d.LaneID, rec.RunID, head, "command node machinery failed: "+stage.ID); stop != "" {
				return true, retainedAfter(d.LaneID, stop)
			}
			return true, l.markExamined(ctx, d)
		}
		if *rec.ExitCode == 77 {
			return l.settleSkippedNode(ctx, d, rec, base, head, result)
		}
	} else if stage.Kind == "command" {
		if rec.State != run.StateExited || rec.ExitCode == nil || (*rec.ExitCode != 0 && *rec.ExitCode != 1 && !(stage.Skippable && *rec.ExitCode == 77)) {
			if err := l.nodeOutcomeWith(ctx, d, "fault", func(tx *store.Tx) error { return l.recordCommandPreflight(tx, d, target, preconditionRan) }); err != nil {
				return true, err
			}
			if stop := l.abandon(ctx, d.LaneID, rec.RunID, head, "command node machinery failed: "+stage.ID); stop != "" {
				return true, retainedAfter(d.LaneID, stop)
			}
			return true, l.markExamined(ctx, d)
		}
		if stage.Skippable && *rec.ExitCode == 77 {
			return l.settleSkippedNode(ctx, d, rec, base, head, result)
		}
	}
	footer := reportFooter(log)
	var offeredFinding *landingOfferFinding
	if offered {
		if obs, isObstacle, obsErr := l.offeredObstacle(ctx, rec.RunID); obsErr != nil {
			return true, obsErr
		} else if isObstacle {
			offered = false
			footer = "blocked"
			log = formatObstacleReport(obs)
		} else if nc, isNoChange, ncErr := l.offeredNoChange(ctx, rec.RunID); ncErr != nil {
			return true, ncErr
		} else if isNoChange {
			footer = "no_change"
			offeredFinding = &nc
		} else {
			footer = "done"
		}
	}
	var leftUndone []item.LeftUndoneEntryInput
	if offered {
		if lu, luErr := l.offeredLeftUndone(ctx, rec.RunID); luErr != nil {
			return true, luErr
		} else {
			leftUndone = lu
		}
	} else if footer == "done" {
		if lu, found, luErr := parseLeftUndoneBlock(log); luErr != nil {
			if err := l.nodeOutcome(ctx, d, "failed"); err != nil {
				return true, err
			}
			detail := fmt.Sprintf("LEFT-UNDONE schema is invalid: %s", luErr)
			c := Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: rec.RunID, Worktree: target, BaseSHA: base, HeadSHA: head, RefusalDetail: detail}
			if err := l.refuse(ctx, c, result, RefusalLeftUndoneInvalid); err != nil {
				return true, err
			}
			if stop := l.abandon(ctx, d.LaneID, rec.RunID, head, luErr.Error()); stop != "" {
				return true, retainedAfter(d.LaneID, stop)
			}
			return true, l.markExamined(ctx, d)
		} else if found {
			leftUndone = lu
		}
	}
	if !l.nonLanding && effectiveAccess == "write" && len(leftUndone) > 0 && formatResumePrompt != nil && !offered && stage.Kind == "agent" {
		reprompt, err := leftundonequote.Reprompt(ctx, l.cfg.Store, d.ItemID, leftUndone)
		if err != nil {
			return true, err
		}
		if reprompt != "" {
			if !rec.Resumed && d.RunRequest != nil {
				rec.Resumed, err = l.continuationStarted(ctx, *d.RunRequest)
				if err != nil {
					return true, err
				}
			}
			if !rec.Resumed {
				*formatResumePrompt = reprompt
				return true, nil
			}
		}
	}
	if !l.nonLanding && effectiveAccess == "write" && head == nodeBase && len(leftUndone) > 0 {
		var validationErr error
		if err := l.readStore(ctx, func(r *store.Reader) error {
			validationErr = item.ValidateLeftUndoneEntries(r, d.ItemID, leftUndone)
			return nil
		}); err != nil {
			return true, err
		}
		if validationErr != nil {
			if !isStatementRejection(validationErr) {
				return true, validationErr
			}
			step, detail := leftUndoneRecordRefusal(validationErr)
			c := Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: rec.RunID, Worktree: target, BaseSHA: base, HeadSHA: head, RefusalDetail: detail}
			if err := l.nodeOutcome(ctx, d, "failed"); err != nil {
				return true, err
			}
			if err := l.refuse(ctx, c, result, step); err != nil {
				return true, err
			}
			return true, l.markExamined(ctx, d)
		}
		crit, ev := leftUndoneAsObstacle(leftUndone)
		obs := Obstacle{Kind: ObstacleDefinition, Fields: map[string]string{"CRITERIA": crit, "EVIDENCE": ev}}
		if err := l.reportedBlock(ctx, d, formatObstacleReport(obs)); err != nil {
			return true, err
		}
		if err := l.nodeOutcome(ctx, d, "blocked"); err != nil {
			return true, err
		}
		if stop := l.abandonFromBase(ctx, d.LaneID, rec.RunID, head, base, "left-undone list without commit"); stop != "" {
			return true, retainedAfter(d.LaneID, stop)
		}
		return true, l.markExamined(ctx, d)
	}
	noChangeAllowed := footer == "no_change" && l.allowsNoChangeDecision(d)
	if footer == "no_change" && !noChangeAllowed && (d.BlockConflict != nil || d.Seat == "verify" || stage.Seat == "verify") {
		if err := l.nodeOutcome(ctx, d, "refused"); err != nil {
			return true, err
		}
		detail := fmt.Sprintf("node %s reported no_change without authority to finish the item", stage.ID)
		c := Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: rec.RunID, Worktree: target, BaseSHA: base, HeadSHA: head, Seat: d.Seat, BlockConflict: d.BlockConflict, RefusalDetail: detail}
		if err := l.refuse(ctx, c, result, RefusalNoOp); err != nil {
			return true, err
		}
		if stop := l.abandon(ctx, d.LaneID, rec.RunID, head, detail); stop != "" {
			return true, retainedAfter(d.LaneID, stop)
		}
		return true, l.markExamined(ctx, d)
	}
	artifactsCompleted := !offered && !noChangeAllowed && l.completedReadOnlyArtifacts(d, rec, log)
	if artifactsCompleted && !readableFooter(footer) {
		footer = "done"
	}
	if _, objected := statedending.ObjectionFromRecord(rec); stage.Kind == "agent" && !offered && !artifactsCompleted && footer != "blocked" && !objected && (agentReportMissing(rec) || (effectiveAccess == "write" && !l.nonLanding && rec.Backend != "command" && l.bareRetryOverKeptWork(ctx, d, head, nodeBase, base))) {
		// An exit-zero agent run with no report is a refusal to its builder, never a read
		// of the raw log and never a settle-failed fault (D-JL38).
		if classifyDecisionAttempt(d, rec, log) != AttemptInfrastructure {
			if isConflictAnswerNode(d, "check") {
				return true, l.settleConflictCheckNoVerdict(ctx, d, rec, base, target, head, footer, log, result)
			}
			return true, l.refuseReportMissing(ctx, d, rec, target, base, nodeBase, head, result)
		}
	}
	if classifyOutputFaultNode(stage) && footer == "blocked" {
		if handled, err := l.settleClassifyFault(ctx, d, base, rec, log, result); handled || err != nil {
			return true, err
		}
	}
	if stage.Kind == "agent" {
		if ClassifyAttempt(rec, log) == AttemptUnjudged && !artifactsCompleted {
			if offered {
				return true, l.restartInterruptedNode(ctx, d, base, rec)
			}
			if exKind, exObs, ok := statedending.IsExceptionRun(rec); ok {
				_ = l.recordNodeException(ctx, d, rec, exKind, exObs)
			} else {
				_ = l.recordNodeException(ctx, d, rec, statedending.ExceptionStalled, "unjudged")
			}
			return true, Externalf("unjudged workflow node requires continuation or inspection")
		}
		if rec.EndCause == run.EndRepeatingCall && !offered {
			return true, l.restartRepeatingNode(ctx, d, base, rec)
		}
		if !offered && ClassifyAttempt(rec, log) == AttemptInterrupted {
			return true, l.restartInterruptedNode(ctx, d, base, rec)
		}
		if !offered {
			empty, err := l.emptyQuotaRefusal(d, rec, stagedBase, head, dirty)
			if err != nil {
				return true, err
			}
			if empty {
				if err := l.recordBackendWindow(ctx, rec); err != nil {
					return true, err
				}
				d.UnreadFooter = ""
				d.UnreadReportRestart = false
				return true, l.recordWorkflowRestart(ctx, d, base, rec, "fresh", "", true)
			}
		}
		if !offered && ClassifyAttempt(rec, log) == AttemptRefused {
			stop, err := l.holdAdapterRefusal(ctx, d.LaneID, *d.RunRequest, rec, log)
			if err != nil {
				return true, err
			}
			if stop != "" {
				return true, retainedAfter(d.LaneID, stop)
			}
			return true, l.markExamined(ctx, d)
		}
		class := AttemptAnswered
		if !offered {
			class = classifyDecisionAttempt(d, rec, log)
		}
		if class == AttemptInfrastructure {
			diagnostic, diagErr := runOutputTail(RunDir(l.cfg.Root, rec.RunID))
			if diagErr != nil {
				return true, diagErr
			}
			if fault := ReclassifyStoreFault(class, diagnostic); fault != class {
				if err := l.saveInterruptedOutcome(ctx, rec); err != nil {
					return true, err
				}
				class = fault
			}
		}
		if class == AttemptInfrastructure {
			return true, l.holdFailedWorkflowNode(ctx, d, base, rec, result)
		}
		if info, tooling := singleWorkerToolingObjection(d, rec); tooling {
			if err := l.holdSingleWorkerToolingObjection(ctx, d, log, info); err != nil {
				return true, err
			}
			if err := l.nodeOutcome(ctx, d, "blocked"); err != nil {
				return true, err
			}
			if stop := l.abandonFromBase(ctx, d.LaneID, rec.RunID, head, base, "tooling objection held as obstacle-tooling"); stop != "" {
				return true, retainedAfter(d.LaneID, stop)
			}
			return true, l.markExamined(ctx, d)
		}
		if !offered && d.BlockConflict == nil && d.RunRequest != nil && workerContract(d, *d.RunRequest) && effectiveAccess == "write" {
			if info, objected := statedending.ObjectionFromRecord(rec); objected {
				if stale, err := l.staleBlockedReport(ctx, d); err != nil {
					return true, err
				} else if stale {
					if err := l.nodeOutcome(ctx, d, "blocked"); err != nil {
						return true, err
					}
					if stop := l.abandonFromBase(ctx, d.LaneID, rec.RunID, head, base, "reported objection on a stale base"); stop != "" {
						return true, retainedAfter(d.LaneID, stop)
					}
					return true, l.markExamined(ctx, d)
				}
				obs := statedObstacle(log, info)
				if obs.Problem == "" {
					if outcome, handled := l.routeObstacle(ctx, d, *d.RunRequest, d.LaneID, "", base, obs, result); handled {
						if outcome.err != nil {
							return true, outcome.err
						}
						name := "blocked"
						if outcome.refused {
							name = "refused"
						}
						if err := l.nodeOutcome(ctx, d, name); err != nil {
							return true, err
						}
						if outcome.stop != "" {
							return true, retainedAfter(d.LaneID, outcome.stop)
						}
						return true, l.markExamined(ctx, d)
					}
				}
				if err := l.nodeOutcome(ctx, d, "blocked"); err != nil {
					return true, err
				}
				if err := l.reportedBlock(ctx, d, formatObstacleReport(obs)); err != nil {
					return true, err
				}
				if stop := l.abandonFromBase(ctx, d.LaneID, rec.RunID, head, base, "reported stated objection"); stop != "" {
					return true, retainedAfter(d.LaneID, stop)
				}
				return true, l.markExamined(ctx, d)
			}
		}
		if rec.State == run.StateExited && !readableFooter(footer) && !noChangeAllowed && !(d.WorkflowSource == "implicit" && effectiveAccess == "write" && !l.nonLanding && strings.TrimSpace(dirty) != "") {
			if isConflictAnswerNode(d, "check") {
				return true, l.settleConflictCheckNoVerdict(ctx, d, rec, base, target, head, footer, log, result)
			}
			repeats, err := l.unreadReportRepeats(ctx, d, rec)
			if err != nil {
				return true, err
			}
			if repeats {
				// The one restart this node gets for an unreadable report already ran, and
				// it left none again: the node is refused, not restarted without end.
				target := l.nodeTarget(d)
				detail := reportMissingDetail(stage.ID, rec.RunID)
				c := Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: rec.RunID, Worktree: target, BaseSHA: nodeBase, HeadSHA: head, RefusalDetail: detail}
				if err := l.nodeOutcome(ctx, d, "refused"); err != nil {
					return true, err
				}
				if err := l.refuse(ctx, c, result, RefusalReportMissing); err != nil {
					return true, err
				}
				if stop := l.abandon(ctx, d.LaneID, rec.RunID, head, detail); stop != "" {
					return true, retainedAfter(d.LaneID, stop)
				}
				return true, l.markExamined(ctx, d)
			}
			return true, l.restartUnreadWorkflowNode(ctx, d, base, rec, footer)
		}
	}
	if rec.State == run.StateExited && rec.EndCause == run.EndNormalExit {
		if raw, rErr := os.ReadFile(filepath.Join(run.DurableDir(l.laneDirPath(d.LaneID), rec.RunID), landingOfferFile)); rErr == nil {
			var offer landingOffer
			if json.Unmarshal(raw, &offer) == nil && offer.Tool == "surface_work" {
				return false, nil
			}
		}
	}
	if d.WorkflowSource == "implicit" && !offered && footer != "blocked" && effectiveAccess == "write" && !l.nonLanding &&
		!item.IsCommentItem(d.ItemID) && (stage.Seat == "" || stage.Seat == "build") &&
		head == nodeBase && strings.TrimSpace(dirty) != "" &&
		rec.State == run.StateExited && rec.EndCause == run.EndNormalExit &&
		classifyDecisionAttempt(d, rec, log) == AttemptAnswered {
		return false, nil
	}
	if pilotDesignDecision(d) {
		_, outputErr := checkNodeOutputs(l.cfg.Root, d)
		if outputErr == nil && footer == "done" {
			handled, err := l.settleDesignSpikeRequest(ctx, d, rec, log, base, head, nodeBase, dirty, offered)
			if handled {
				return true, err
			}
			outputErr = err
		}

		at := l.cfg.Now().UTC()
		s, err := store.Open(ctx, l.cfg.Store, true)
		if err != nil {
			return true, err
		}
		defer s.Close()
		clean := footer == "done" && outputErr == nil && head == nodeBase && strings.TrimSpace(dirty) == "" && !offered
		if err := l.writeTx(ctx, s, func(tx *store.Tx) error { return l.finishPilotDesign(ctx, tx, d, log, head, clean, at) }); err != nil {
			return true, err
		}
		if err := l.nodeOutcome(ctx, d, "passed"); err != nil {
			return true, err
		}
		if stop := l.abandonFromBase(ctx, d.LaneID, rec.RunID, head, l.settleBase(d.LaneID, base), "pilot designer disposition recorded"); stop != "" {
			return true, retainedAfter(d.LaneID, stop)
		}
		return true, l.markExamined(ctx, d)
	}

	if !l.nonLanding && effectiveAccess == "write" {
		if nodeBase != "" && head != "" && target != "" && nodeBase != head {
			if onHead, ancErr := containsCommit(ctx, target, nodeBase, head); ancErr == nil && !onHead {
				if base != "" {
					if baseOnHead, bErr := containsCommit(ctx, target, base, head); bErr == nil && baseOnHead {
						nodeBase = base
					} else if diffBase, dbErr := l.fenceDiffBase(ctx, Candidate{Worktree: target, BaseSHA: nodeBase, HeadSHA: head}); dbErr == nil && diffBase != "" {
						nodeBase = diffBase
					}
				} else if diffBase, dbErr := l.fenceDiffBase(ctx, Candidate{Worktree: target, BaseSHA: nodeBase, HeadSHA: head}); dbErr == nil && diffBase != "" {
					nodeBase = diffBase
				}
			}
		}
		seat := stage.Seat
		if seat == "" {
			seat = d.Seat
		}
		if seat == "" {
			seat = rec.Seat
		}
		c := Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: rec.RunID, Worktree: target, BaseSHA: nodeBase, HeadSHA: head, Seat: seat, BlockConflict: d.BlockConflict}
		blocked := stage.Kind == "agent" && footer == "blocked" && parseObstacle(log).Problem == ""
		// Contracted writers are held to their staged fence, including when it
		// was inherited from the item rather than repeated in the workflow.
		contracted := stage.SeatFit != nil
		var scopeFile string
		if stage.WriteScope.Paths != nil || isConflictAnswerNode(d, "answer") || contracted && effectiveAccess == "write" {
			scopeFile = filepath.Join(l.nodeMetaDir(d), FenceFile)
		}
		escape, escaped, err := l.changeFenceEscape(ctx, c, scopeFile, blocked, contracted)
		if err != nil {
			return true, err
		}
		c.OutsideFencePaths = escaped
		if escape != "" && scopeFile != "" && len(escaped) > 0 && stage.Kind == "agent" {
			// A piece that wrote outside its own write_scope but inside its item's goes
			// back to the builder, or to the plan step as a wrong plan (verify_return.go).
			inside, err := l.insideItemScope(d.LaneID, escaped)
			if err != nil {
				return true, err
			}
			replan := pieceScopeReturnTo(d, stage) && planStepReachable(d)
			if inside && (replan || !pieceScopeReturnTo(d, stage)) {
				if err := l.nodeOutcome(ctx, d, "refused"); err != nil {
					return true, err
				}
				c.BaseSHA = base
				c.RefusalDetail = "node " + stage.ID + ": " + pieceScopeDetail(stage, scopeFile, escaped, replan)
				step := RefusalPlanWrong
				if !replan {
					step = RefusalFence
					c.PieceScope = &pieceScopeEscape{Paths: escaped, Session: &WorkerSession{
						RunID: rec.RunID, LaneDir: l.laneDirPath(d.LaneID), LaneID: d.LaneID,
						BaseSHA: base, HeadSHA: nodeBase, NodeBaseSHA: nodeBase,
						Workflow: d.Workflow, NodeIndex: d.NodeIndex, Attempt: d.Attempt,
					}}
				}
				if err := l.refuse(ctx, c, result, step); err != nil {
					return true, err
				}
				l.reportf("loop: %s\n", c.RefusalDetail)
				if stop := l.abandon(ctx, d.LaneID, rec.RunID, head, c.RefusalDetail); stop != "" {
					return true, retainedAfter(d.LaneID, stop)
				}
				return true, l.markExamined(ctx, d)
			}
		}
		if escape != "" {
			c.BaseSHA = base
			c.RefusalDetail = "node " + stage.ID + ": " + escape
			if err := l.nodeOutcome(ctx, d, "refused"); err != nil {
				return true, err
			}
			step := RefusalFence
			if stage.Kind == "agent" {
				// A fence violation the piece rule above did not take (a deny-listed path,
				// a path outside the item's scope, a dirty worktree) is still the
				// builder's to repair: the first returns to the builder naming the paths
				// and the rule, a repeat goes to the plan step as a wrong plan.
				paths, err := l.nodeChangedPaths(ctx, target, nodeBase, head)
				if err != nil {
					return true, err
				}
				replan := pieceScopeReturnTo(d, stage) && planStepReachable(d)
				if len(paths) > 0 {
					// A repeat with no plan step to go back to keeps the first refusal's words,
					// so both endings carry one evidence key and the identical-repeat rule
					// routes it, instead of a hold on a key that differs only in its wording.
					c.RefusalDetail = "node " + stage.ID + ": " + fenceReturnDetail(escape, replan)
					if replan {
						step = RefusalPlanWrong
					} else if !pieceScopeReturnTo(d, stage) {
						ws := &WorkerSession{
							RunID: rec.RunID, LaneDir: l.laneDirPath(d.LaneID), LaneID: d.LaneID,
							BaseSHA: base, HeadSHA: nodeBase, NodeBaseSHA: nodeBase,
							Workflow: d.Workflow, NodeIndex: d.NodeIndex, Attempt: d.Attempt,
						}
						if d.WorkflowSource == "implicit" {
							if captured, capErr := l.captureWorkerSession(ctx, c); capErr == nil && captured != nil {
								ws = captured
								ws.HeadSHA = nodeBase
								ws.NodeBaseSHA = nodeBase
								ws.Workflow = d.Workflow
								ws.NodeIndex = d.NodeIndex
								ws.Attempt = d.Attempt
							}
						}
						c.PieceScope = &pieceScopeEscape{Paths: paths, Session: ws}
					}
				}
			}
			if head != "" && head != nodeBase {
				// A node that committed made a candidate, though the fence refused it before the judge counted it.
				l.mu.Lock()
				result.Candidates++
				l.mu.Unlock()
			}
			if err := l.refuse(ctx, c, result, step); err != nil {
				return true, err
			}
			l.reportf("loop: %s\n", c.RefusalDetail)
			if stop := l.abandon(ctx, d.LaneID, rec.RunID, head, c.RefusalDetail); stop != "" {
				return true, retainedAfter(d.LaneID, stop)
			}
			return true, l.markExamined(ctx, d)
		}
	}
	if stage.Kind == "agent" {
		{
			// Any writing stage of a graph with a plan step, a first-pass build worker
			// included, can report that the plan's task or write_scope does not fit.
			if why, wrong := l.builderPlanWrong(d, stage, footer, log); wrong {
				// The build step cannot meet the findings within the plan: the plan step runs
				// again, with the builder's explanation and the findings it was given.
				if err := l.nodeOutcome(ctx, d, "refused"); err != nil {
					return true, err
				}
				if d.Returned != nil && strings.TrimSpace(d.Returned.Detail) != "" {
					why += "\n\nThe findings this build step was given:\n" + strings.TrimSpace(d.Returned.Detail)
				}
				c := Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: rec.RunID, Worktree: target, BaseSHA: base, HeadSHA: head, RefusalDetail: why}
				if err := l.refuse(ctx, c, result, RefusalPlanWrong); err != nil {
					return true, err
				}
				if stop := l.abandon(ctx, d.LaneID, rec.RunID, head, "build step reported plan-wrong: "+stage.ID); stop != "" {
					return true, retainedAfter(d.LaneID, stop)
				}
				return true, l.markExamined(ctx, d)
			}
		}
		if handled, err := l.settleWorkflowOwnerQuestion(ctx, d, rec, target, nodeBase, base, head, log, result); handled || err != nil {
			return true, err
		}
		if footer != "done" && footer != "failed" && !noChangeAllowed {
			if isConflictAnswerNode(d, "check") {
				return true, l.settleConflictCheckNoVerdict(ctx, d, rec, base, target, head, footer, log, result)
			}
			if footer == "blocked" || footer == "trunk-broken" {
				if d.WorkflowSource == "implicit" || (d.Workflow != nil && d.Workflow.Name == "single-worker") {
					return false, nil
				}
				if writer, finding := missingCandidateFinding(d, base, head, dirty, log); writer >= 0 {
					ready, err := l.canReturnMissingCandidate(ctx, d, writer)
					if err != nil {
						return true, err
					}
					if ready {
						if err := l.nodeOutcome(ctx, d, missingCandidateOutcome); err != nil {
							return true, err
						}
						return true, l.returnMissingCandidate(ctx, d, writer, base, finding)
					}
				}
				if err := l.reportedBlock(ctx, d, log); err != nil {
					return true, err
				}
			}
			if err := l.nodeOutcome(ctx, d, "blocked"); err != nil {
				return true, err
			}
			if stop := l.abandonFromBase(ctx, d.LaneID, rec.RunID, head, l.settleBase(d.LaneID, base), "workflow node ended with "+footer); stop != "" {
				return true, retainedAfter(d.LaneID, stop)
			}
			return true, l.markExamined(ctx, d)
		}
	}
	failedCommand := (stage.Kind == "command" || preconditionRan) && rec.ExitCode != nil && *rec.ExitCode == 1
	if (d.WorkflowSource == "implicit" || (d.Workflow != nil && d.Workflow.Name == "single-worker")) && stage.Kind == "agent" && footer == "failed" && !failedCommand {
		return false, nil
	}
	var judgeReport string
	if isWorkThenJudgeWorkflow(d.Workflow) && stage.Kind == "agent" && stage.ID == "judge" {
		judgeReport = l.readRunReport(rec)
	}
	judgeRejected := isWorkThenJudgeRejected(d, stage, rec, judgeReport, log, footer, failedCommand)
	failedCheckHasContradiction := false
	if isConflictAnswerNode(d, "check") && stage.Kind == "agent" && footer == "failed" {
		_, verdictOutputErr := checkNodeOutputs(l.cfg.Root, d)
		checkBase := l.conflictAnswerSettlementBase(ctx, d, target, base, head)
		checkBase = l.workerForkPoint(ctx, Candidate{Worktree: target, BaseSHA: checkBase, HeadSHA: head})
		verdict, verdictErr := l.validateConflictCheckVerdict(ctx, target, checkBase, head, rec.RunID, verdictOutputErr)
		failedCheckHasContradiction = verdictErr == nil && verdict.Verdict == conflictcheck.OutcomeContradiction
	}
	if isConflictAnswerNode(d, "check") && stage.Kind == "agent" && footer == "failed" && !failedCheckHasContradiction {
		return true, l.settleConflictCheckNoVerdict(ctx, d, rec, base, target, head, footer, log, result)
	}
	if !failedCheckHasContradiction && (failedCommand || (stage.Kind == "agent" && (footer == "failed" || judgeRejected))) {
		if err := l.nodeOutcome(ctx, d, "failed"); err != nil {
			return true, err
		}
		{
			for _, edge := range d.Workflow.Edges {
				if edge.From == stage.ID && edge.WhenOutcome == "fail" {
					if err := l.nodeOutcome(ctx, d, "handled-fail"); err != nil {
						return true, err
					}
					next, err := l.nextWorkflowNode(ctx, d)
					if err != nil {
						return true, err
					}
					if next >= 0 {
						return true, l.advanceNode(ctx, d, base, "")
					}
					if err := l.nodeOutcome(ctx, d, "failed"); err != nil {
						return true, err
					}
					break
				}
			}
		}
		if isWorkThenJudgeNormalFailure(d, stage, rec, failedCommand) || judgeRejected {
			detail := workThenJudgeFailureDetail(judgeReport, log, stage.ID)
			c := Candidate{
				ItemID:        d.ItemID,
				LaneID:        d.LaneID,
				RunID:         rec.RunID,
				Worktree:      target,
				BaseSHA:       l.settleBase(d.LaneID, base),
				HeadSHA:       head,
				Workflow:      d.WorkflowRef(),
				RefusalDetail: detail,
			}
			if err := l.refuse(ctx, c, result, RefusalVerifyNotDone); err != nil {
				return true, err
			}
		}
		if stop := l.abandonFromBase(ctx, d.LaneID, rec.RunID, head, l.settleBase(d.LaneID, base), "workflow node ended with "+footer); stop != "" {
			return true, retainedAfter(d.LaneID, stop)
		}
		return true, l.markExamined(ctx, d)
	}
	if noChangeAllowed {
		if allowsPlanNoChange(d.Workflow, &stage, d.ItemID, l.laneForkTarget(d.LaneID) != "", d.BlockConflict, nil, d.DeskDocument) {
			if !l.nonLanding && (head != base || head != nodeBase || strings.TrimSpace(dirty) != "") {
				if err := l.nodeOutcome(ctx, d, "refused"); err != nil {
					return true, err
				}
				detail := fmt.Sprintf("node %s reported no_change without a clean worktree at base", stage.ID)
				c := Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: rec.RunID, Worktree: target, BaseSHA: base, HeadSHA: head, RefusalDetail: detail}
				if err := l.refuse(ctx, c, result, RefusalFence); err != nil {
					return true, err
				}
				if stop := l.abandon(ctx, d.LaneID, rec.RunID, head, detail); stop != "" {
					return true, retainedAfter(d.LaneID, stop)
				}
				return true, l.markExamined(ctx, d)
			}
			var finding landingOfferFinding
			var findingErr string
			var artifacts []nodeArtifact
			if offeredFinding != nil {
				finding = *offeredFinding
			} else {
				finding, findingErr = parseNoChangeFinding(log)
			}
			if findingErr == "" && quickWay {
				findingErr = fmt.Sprintf("no_change-conflict: %s cannot both record quick way and report no_change", stage.ID)
			}
			if findingErr == "" {
				var outErr error
				artifacts, outErr = checkNoChangePlanOutputs(l.cfg.Root, d)
				if outErr != nil {
					findingErr = outErr.Error()
				} else {
					for _, a := range artifacts {
						if a.Type == "graph.proposal" {
							findingErr = fmt.Sprintf("no_change-conflict: %s cannot both propose a graph replacement and report no_change", stage.ID)
							break
						}
					}
				}
			}
			if findingErr != "" {
				if err := l.nodeOutcome(ctx, d, "failed"); err != nil {
					return true, err
				}
				c := Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: rec.RunID, Worktree: target, BaseSHA: base, HeadSHA: head, RefusalDetail: findingErr}
				if err := l.refuse(ctx, c, result, RefusalNodeOutput); err != nil {
					return true, err
				}
				if stop := l.abandon(ctx, d.LaneID, rec.RunID, head, findingErr); stop != "" {
					return true, retainedAfter(d.LaneID, stop)
				}
				return true, l.markExamined(ctx, d)
			}
			if err := l.settleNoChangeNode(ctx, d, rec, base, finding, artifacts); err != nil {
				return true, err
			}
			report := []byte(log)
			for _, ref := range rec.ArtifactRefs {
				if ref.Kind == "report" {
					report, err = os.ReadFile(ref.Ref)
					if err != nil {
						return true, err
					}
					break
				}
			}
			dir := RunDir(l.cfg.Root, rec.RunID)
			if err := os.MkdirAll(dir, 0755); err != nil {
				return true, err
			}
			path := filepath.Join(dir, "node-report.md")
			if err := os.WriteFile(path, report, 0644); err != nil {
				return true, err
			}
			return true, l.advanceNode(ctx, d, base, path)
		}
		if err := l.nodeOutcome(ctx, d, "passed"); err != nil {
			return true, err
		}
		if err := l.acknowledgeDependencyNotices(ctx, d, rec.RunID, l.nowTimeUTC()); err != nil {
			return true, err
		}
		return false, nil
	}
	if !l.nonLanding && isConflictAnswerNode(d, "answer") && stage.Kind == "agent" {
		_, auditedHead, auditErr := l.conflictAnswerCheckAudit(ctx, d.ItemID)
		if auditErr != nil {
			return true, auditErr
		}
		noNewCommit := head == base || head == nodeBase || conflictAnswerAuditedNoOp(d, head, auditedHead) || (d.BlockConflict != nil && d.BlockConflict.ObjectorHeadSHA != "" && !conflictAnswerSkipsObjectorHead(d) && head == d.BlockConflict.ObjectorHeadSHA)
		if noNewCommit {
			if settlesFiledRequestConflictNoCommit(d) {
				if outcome, handled := l.settleFiledRequestConflictNoCommit(ctx, d, *d.RunRequest, d.LaneID, head, base, log, l.cfg.Now().UTC()); handled {
					if outcome.err != nil {
						return true, outcome.err
					}
					if err := l.nodeOutcome(ctx, d, "blocked"); err != nil {
						return true, err
					}
					return true, l.markExamined(ctx, d)
				}
			}
			if err := l.reportedBlock(ctx, d, log); err != nil {
				return true, err
			}
			if err := l.nodeOutcome(ctx, d, "blocked"); err != nil {
				return true, err
			}
			if stop := l.abandonFromBase(ctx, d.LaneID, rec.RunID, head, l.settleBase(d.LaneID, base), "answer ended without a commit"); stop != "" {
				return true, retainedAfter(d.LaneID, stop)
			}
			return true, l.markExamined(ctx, d)
		}
	}
	artifacts, outputErr := checkNodeOutputs(l.cfg.Root, d)
	if outputErr == nil && stage.Seat == "design" && stage.SeatFit != nil && stage.SeatFit.Output == "design-or-spike" && footer == "done" {
		handled, err := l.settleDesignSpikeRequest(ctx, d, rec, log, base, head, nodeBase, dirty, offered)
		if handled {
			return true, err
		}
		outputErr = err
	}

	var delivery *deliveryDecision
	if outputErr == nil && classificationNode(stage) {
		delivery, outputErr = classifyDelivery(l.cfg.Root, artifacts, quickWay)
	}
	if outputErr == nil && quickWay {
		for _, a := range artifacts {
			if a.Type == "graph.proposal" {
				outputErr = fmt.Errorf("plan-quick-conflict: %s cannot both record quick way and propose a graph replacement", stage.ID)
				break
			}
		}
	}
	var plannerFlaw *plannerFlawCall
	if outputErr == nil && stage.Seat == "plan" && d.RunRequest != nil {
		flawPath := filepath.Join(nodeOutputsDir(l.cfg.Root, d.RunRequest.RunID), flawCallFile)
		if raw, err := os.ReadFile(flawPath); err == nil {
			if quickWay {
				outputErr = plannerFlawCallError{Err: fmt.Errorf("plan-quick-conflict: %s cannot both record quick way and report flaws in %s", stage.ID, flawCallFile)}
			} else {
				parsed, flawErr := parsePlannerFlawCall(raw)
				if flawErr != nil {
					outputErr = flawErr
				} else {
					plannerFlaw = &parsed
				}
			}
		} else if !os.IsNotExist(err) {
			outputErr = plannerFlawCallError{Err: err}
		}
	}
	if isConflictAnswerNode(d, "check") {
		checkBase := l.conflictAnswerSettlementBase(ctx, d, target, base, head)
		checkBase = l.workerForkPoint(ctx, Candidate{Worktree: target, BaseSHA: checkBase, HeadSHA: head})
		verdict, verdictErr := l.validateConflictCheckVerdict(ctx, target, checkBase, head, rec.RunID, outputErr)
		if verdictErr != nil {
			if !rec.Resumed && d.RunRequest != nil {
				var cErr error
				rec.Resumed, cErr = l.continuationStarted(ctx, *d.RunRequest)
				if cErr != nil {
					return true, cErr
				}
			}
			if formatResumePrompt != nil && !offered && stage.Kind == "agent" && !rec.Resumed {
				*formatResumePrompt = malformedConflictVerdictPrompt(filepath.Join(nodeOutputsDir(l.cfg.Root, rec.RunID), "verdict"), verdictErr)
				return true, nil
			}
			detail := "node " + stage.ID + ": " + verdictErr.Error()
			if err := l.nodeOutcome(ctx, d, "failed"); err != nil {
				return true, err
			}
			cand := Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: rec.RunID, Worktree: target, BaseSHA: base, HeadSHA: head}
			if err := l.holdJudge(ctx, cand, rec.RunID, ReasonJudgeUnreadable, detail, result); err != nil {
				return true, err
			}
			if err := l.holdItemFault(ctx, cand, ReasonJudgeUnreadable, detail); err != nil {
				return true, err
			}
			if stop := l.abandon(ctx, d.LaneID, rec.RunID, head, detail); stop != "" {
				return true, retainedAfter(d.LaneID, stop)
			}
			return true, l.markExamined(ctx, d)
		}
		if verdict.Verdict == conflictcheck.OutcomeContradiction {
			applied, fixupHead, fixErr := l.tryApplyConflictCorrections(ctx, d, rec, target, checkBase, head, verdict)
			if fixErr != nil {
				return true, fixErr
			}
			if !applied {
				return true, l.settleConflictAnswerContradiction(ctx, d, rec, base, head, verdict.Contradictions, false)
			}
			head = fixupHead
		}
	}
	if outputErr != nil {
		if formatResumePrompt != nil && !offered && stage.Kind == "agent" && stage.Seat == "design" && !rec.Resumed && d.RunRequest != nil {
			started, cErr := l.continuationStarted(ctx, *d.RunRequest)
			if cErr != nil {
				return true, cErr
			}
			if !started {
				*formatResumePrompt = fmt.Sprintf("Your previous turn exited 0 without writing the required structured output (%v). Write the required output file(s) to %s now, then finish with RESULT: done.", outputErr, nodeOutputsDir(l.cfg.Root, rec.RunID))
				return true, nil
			}
		}
		if stage.Seat == "design" {
			return true, l.holdInvalidDesignOutput(ctx, d, rec, target, base, head, outputErr.Error())
		}
		if err := l.nodeOutcome(ctx, d, "failed"); err != nil {
			return true, err
		}
		refusalStep := RefusalNodeOutput
		var parseErr deliveryParseError
		var noDecision *boundary.NoDecisionError
		var flawErr plannerFlawCallError
		if errors.As(outputErr, &noDecision) && classificationNode(stage) {
			refusalStep = RefusalClassifyNoDecision
		} else if (errors.As(outputErr, &parseErr) && classificationNode(stage)) || errors.As(outputErr, &flawErr) {
			refusalStep = RefusalPlanOutput
		}
		c := Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: rec.RunID, Worktree: target, BaseSHA: base, HeadSHA: head, RefusalDetail: outputErr.Error()}
		if err := l.refuse(ctx, c, result, refusalStep); err != nil {
			return true, err
		}
		if stop := l.abandon(ctx, d.LaneID, rec.RunID, head, outputErr.Error()); stop != "" {
			return true, retainedAfter(d.LaneID, stop)
		}
		return true, l.markExamined(ctx, d)
	}
	if delivery != nil && delivery.Kind == "no-change" {
		if !l.nonLanding && (head != base || head != nodeBase || strings.TrimSpace(dirty) != "") {
			detail := fmt.Sprintf("node %s reported no_change without a clean worktree at base", stage.ID)
			c := Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: rec.RunID, Worktree: target, BaseSHA: base, HeadSHA: head, RefusalDetail: detail}
			if err := l.nodeOutcome(ctx, d, "refused"); err != nil {
				return true, err
			}
			if err := l.refuse(ctx, c, result, RefusalFence); err != nil {
				return true, err
			}
			if stop := l.abandon(ctx, d.LaneID, rec.RunID, head, detail); stop != "" {
				return true, retainedAfter(d.LaneID, stop)
			}
			return true, l.markExamined(ctx, d)
		}
		if err := l.acceptNodeSettlementWithExtras(ctx, &d, artifacts, delivery, plannerFlaw); err != nil {
			return true, err
		}
		finding := landingOfferFinding{
			Cause:       "classify reported no repository change: " + strings.TrimSpace(delivery.Explanation),
			Evidence:    strings.TrimSpace(delivery.Evidence),
			WhyNoChange: strings.TrimSpace(delivery.Explanation),
		}
		prepared := false
		outcome := l.settleSingleWorkerNoChange(ctx, d, *d.RunRequest, d.LaneID, "", target, base, finding, l.cfg.Now().UTC(), false, &prepared, result)
		if outcome.err != nil {
			return true, outcome.err
		}
		if outcome.stop != "" {
			return true, retainedAfter(d.LaneID, outcome.stop)
		}
		return true, l.markExamined(ctx, d)
	}
	// An offer is examined by the full candidate gate, not the format-only continuation probe.
	if !offered && !l.nonLanding && effectiveAccess == "write" && l.lanePatchRef(d.LaneID) == "" && head != "" && head != nodeBase && strings.TrimSpace(dirty) == "" {
		unformatted, err := l.unformattedRepoFiles(ctx, target)
		if err != nil {
			return true, err
		}
		if len(unformatted) > 0 {
			if !rec.Resumed && d.RunRequest != nil {
				rec.Resumed, err = l.continuationStarted(ctx, *d.RunRequest)
				if err != nil {
					return true, err
				}
			}
			if formatResumePrompt != nil && !offered && stage.Kind == "agent" && !rec.Resumed && eligibleFormatContinuation(rec) {
				*formatResumePrompt = unformattedContinuationPrompt(unformatted)
				return true, nil
			}
			detail := "node " + stage.ID + ": " + unformattedRefusalDetail(unformatted)
			c := Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: rec.RunID, Worktree: target, BaseSHA: base, HeadSHA: head, RefusalDetail: detail, FailingChecks: []string{"format"}, RequiredFailures: []EndingCheck{{CheckID: "format", Paths: unformatted}}}
			if err := l.nodeOutcome(ctx, d, "refused"); err != nil {
				return true, err
			}
			if err := l.refuse(ctx, c, result, RefusalGate); err != nil {
				return true, err
			}
			if stop := l.abandon(ctx, d.LaneID, rec.RunID, head, detail); stop != "" {
				return true, retainedAfter(d.LaneID, stop)
			}
			return true, l.markExamined(ctx, d)
		}
	}
	if handled, err := l.settleStageCheckLoop(ctx, d, rec, stage, base, target, head, log, result); handled || err != nil {
		return true, err
	}
	if !l.nonLanding && effectiveAccess == "write" && head != "" && isParallelWriterDecision(d) {
		// Pin before passed (D-PWS2): a passed parallel writer always has a NodePinRef, including
		// a zero-change one at nodeBase, so runJoinStage can tell it from a missing pin.
		if err := l.pinNodeCommit(ctx, d.LaneID, d.ItemID, stage.ID, rec.RunID, head); err != nil {
			return true, err
		}
	}
	if !l.nonLanding && isConflictAnswerNode(d, "answer") {
		if held, err := l.validateConflictAnswerOutput(ctx, d, rec, target, base, head); held || err != nil {
			return true, err
		}
	}
	if err := l.acceptNodeSettlementWithExtras(ctx, &d, artifacts, delivery, plannerFlaw); err != nil {
		var flawErr plannerFlawCallError
		if errors.As(err, &flawErr) {
			if oErr := l.nodeOutcome(ctx, d, "failed"); oErr != nil {
				return true, oErr
			}
			c := Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: rec.RunID, Worktree: target, BaseSHA: base, HeadSHA: head, RefusalDetail: err.Error()}
			if rErr := l.refuse(ctx, c, result, RefusalPlanOutput); rErr != nil {
				return true, rErr
			}
			if stop := l.abandon(ctx, d.LaneID, rec.RunID, head, err.Error()); stop != "" {
				return true, retainedAfter(d.LaneID, stop)
			}
			return true, l.markExamined(ctx, d)
		}
		return true, err
	}

	if !l.nonLanding && effectiveAccess == "write" && head != "" && head != nodeBase && !isParallelWriterDecision(d) {
		if err := l.pinLane(ctx, d.LaneID, d.ItemID, rec.RunID, head); err != nil {
			return true, err
		}
	}
	if !l.nonLanding && effectiveAccess == "write" && head != "" && head != nodeBase {
		if len(leftUndone) > 0 {
			s, err := store.Open(ctx, l.cfg.Store, true)
			if err != nil {
				return true, err
			}
			luErr := s.WriteTx(ctx, func(tx *store.Tx) error {
				_, err := item.RecordLeftUndone(ctx, tx, item.LeftUndoneInput{
					ItemID:  d.ItemID,
					RunID:   rec.RunID,
					HeadSHA: head,
					Entries: leftUndone,
					At:      l.cfg.Now().UTC(),
				})
				return err
			})
			s.Close()
			if luErr != nil {
				if err := l.nodeOutcome(ctx, d, "failed"); err != nil {
					return true, err
				}
				step, detail := leftUndoneRecordRefusal(luErr)
				if offered {
					step, detail, err = parkedLeftUndoneRefusal(ctx, l.cfg.Store, d.ItemID, leftUndone, luErr)
					if err != nil {
						return true, err
					}
				}
				c := Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: rec.RunID, Worktree: target, BaseSHA: base, HeadSHA: head, Request: d.RunRequest, Seat: d.Seat, Workflow: d.WorkflowRef(), RefusalDetail: detail}
				if err := l.refuse(ctx, c, result, step); err != nil {
					return true, err
				}
				if stop := l.abandon(ctx, d.LaneID, rec.RunID, head, detail); stop != "" {
					return true, retainedAfter(d.LaneID, stop)
				}
				return true, l.markExamined(ctx, d)
			}
		}
	}
	if !l.nonLanding && isConflictAnswerNode(d, "answer") {
		if handled, err := l.settleConflictAnswerMechanical(ctx, d, rec, target, base, head, result); handled || err != nil {
			return true, err
		}
	}
	if quickWay {
		var quickSize *candidateSize
		if !l.nonLanding {
			size, err := l.measureCandidateSize(ctx, Candidate{
				Worktree: target,
				BaseSHA:  base,
				HeadSHA:  head,
				BaseRef:  l.lanePatchRef(d.LaneID),
			})
			if err != nil {
				return true, err
			}
			quickSize = &size
		}
		if quickSize != nil && s1Holds(*quickSize) {
			if err := l.settleQuickWayRefused(ctx, d, *quickSize); err != nil {
				return true, err
			}
		} else {
			if err := l.settleQuickWay(ctx, d); err != nil {
				return true, err
			}
			if l.nonLanding {
				outcome := l.settleHook(ctx, d, result)
				return true, outcome.err
			}
			return false, nil
		}
	}
	if !l.nonLanding && effectiveAccess == "write" && head != "" && head != nodeBase && !isParallelWriterDecision(d) && lastWriterBeforeEvaluator(d) {
		// Pre-verify: an unjudged candidate over the S1 limit, or an item at the attempt limit, goes to design, not verify.
		if handled, err := l.preVerifySizeGate(ctx, d, rec.RunID, target, base, head, result); handled || err != nil {
			return true, err
		}
	}
	if inParallelGroupMember(ctx) {
		// The group's settlement routes the next node after every member is pinned (D-PWS1).
		return true, nil
	}
	next, err := l.nextWorkflowNode(ctx, d)
	if err != nil {
		return true, err
	}
	if !l.nonLanding && effectiveAccess == "write" && head != "" && head != base && next >= 0 && d.Workflow != nil && d.Workflow.Stages[next].Access == "read_only" {
		seat := stage.Seat
		if seat == "" {
			seat = d.Seat
		}
		if handled, err := l.settleBoundaryCandidate(ctx, d, Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: rec.RunID, Worktree: target, BaseSHA: base, HeadSHA: head, Seat: seat}, result); handled || err != nil {
			return true, err
		}
	}
	if next < 0 {
		if l.nonLanding {
			outcome := l.settleHook(ctx, d, result)
			return true, outcome.err
		}
		if isParallelWriterDecision(d) {
			// A concurrent writer is never the last node: sibling writers remain.
			return true, l.markExamined(ctx, d)
		}
		return l.finishWorkflow(ctx, d, rec, base, head, result)
	}
	// Preserve the full extracted report before staging overwrites the lane's report.
	report := []byte(log)
	for _, ref := range rec.ArtifactRefs {
		if ref.Kind == "report" {
			report, err = os.ReadFile(ref.Ref)
			if err != nil {
				return true, err
			}
			break
		}
	}
	dir := RunDir(l.cfg.Root, rec.RunID)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return true, err
	}
	path := filepath.Join(dir, "node-report.md")
	if err := os.WriteFile(path, report, 0644); err != nil {
		return true, err
	}
	if stage.Kind == "agent" && stage.Seat == item.SeatScout {
		anchorSHA := base
		if anchorSHA == "" {
			anchorSHA = nodeBase
		}
		if anchorSHA == "" {
			anchorSHA = head
		}
		l.persistScoutSlice(d.ItemID, rec.RunID, anchorSHA, string(report))
	}
	if !l.nonLanding && d.BlockConflict == nil && stage.Kind == "agent" && stage.Seat == "design" && !isDesignDeliverableWorkflow(d.Workflow) && head != "" && nodeBase != "" && head != nodeBase {
		if l.itemSeat(ctx, d.ItemID) != "design" {
			l.queueAsyncEarlyCut(ctx, bgactors.EarlyCutRequest{
				ItemID:      d.ItemID,
				LaneID:      d.LaneID,
				RunID:       rec.RunID,
				BranchHead:  head,
				LastTakeIn:  l.settleBase(d.LaneID, base),
				TriggerBase: nodeBase,
				DesignRunID: rec.RunID,
			})
		}
	}
	return true, l.advanceNode(ctx, d, base, path)
}

func (l *Loop) settleStageCheckLoop(ctx context.Context, d Decision, rec run.Record, stage WorkflowStage, base, target, head, log string, result *LoopResult) (bool, error) {
	digest := head
	if digest == "" {
		sum := sha256.Sum256([]byte(log))
		digest = fmt.Sprintf("%x", sum)
	}
	writer := stage.Seat
	if writer == "" {
		writer = d.Seat
	}
	request, active, err := checkloop.RequestFor(stage, d.Workflow.Stages, writer, digest)
	if err != nil || !active {
		return active, err
	}
	hooks := l.cfg.CheckLoopHooks
	if hooks.Root == "" {
		hooks.Root = l.cfg.Root
	}
	got, err := checkloop.RunRecorded(ctx, checkloop.TransitionWriter{Store: l.cfg.Store, Now: l.cfg.Now}, hooks, checkloop.RecordedRequest{
		ItemID:  d.ItemID,
		RunID:   rec.RunID,
		Request: request,
	})
	if err != nil {
		return true, err
	}
	candidate := Candidate{ItemID: d.ItemID, RunID: rec.RunID, LaneID: d.LaneID, BaseSHA: base, HeadSHA: head, WorkerHeadSHA: head, Worktree: target, Request: d.RunRequest, Seat: writer, Workflow: d.WorkflowRef()}
	switch got.Outcome {
	case checkloop.OutcomePass:
		return false, nil
	case checkloop.OutcomeFindings:
		if err := l.nodeOutcome(ctx, d, "refused"); err != nil {
			return true, err
		}
		candidate.WorkerSession = l.checkLoopWriterSession(d, rec, candidate, got.Batches)
		candidate.RefusalDetail = checkLoopFindingDetail(got)
		if err := l.refuse(ctx, candidate, result, RefusalVerifyNotDone); err != nil {
			return true, err
		}
		if stop := l.abandon(ctx, d.LaneID, rec.RunID, head, candidate.RefusalDetail); stop != "" {
			return true, retainedAfter(d.LaneID, stop)
		}
		return true, l.markExamined(ctx, d)
	default:
		reason, ok := checkloop.HoldReason(got.Outcome)
		if !ok {
			return true, fmt.Errorf("checkloop: unsupported outcome %q", got.Outcome)
		}
		detail := fmt.Sprintf("checkloop %s: %s", stage.ID, got.Outcome)
		if got.Err != nil {
			detail += ": " + got.Err.Error()
		}
		if err := l.nodeOutcome(ctx, d, "fault"); err != nil {
			return true, err
		}
		if err := l.holdItemFault(ctx, candidate, reason, detail); err != nil {
			return true, err
		}
		l.mu.Lock()
		if result.RefusedSteps != nil {
			result.RefusedSteps[reason]++
		}
		l.mu.Unlock()
		if stop := l.abandon(ctx, d.LaneID, rec.RunID, head, detail); stop != "" {
			return true, retainedAfter(d.LaneID, stop)
		}
		return true, l.markExamined(ctx, d)
	}
}

func (l *Loop) checkLoopWriterSession(d Decision, rec run.Record, c Candidate, batches []checkloop.Batch) *WorkerSession {
	index := d.NodeIndex
	actor := d.Workflow.Stages[index].Seat
	if len(batches) > 0 && batches[0].Actor != "" {
		actor = batches[0].Actor
	}
	for i := len(d.Workflow.Stages) - 1; i >= 0; i-- {
		stage := d.Workflow.Stages[i]
		if stage.Access == "write" && (stage.Seat == actor || actor == "") {
			index = i
			break
		}
	}
	session := &WorkerSession{LaneDir: l.laneDirPath(d.LaneID), LaneID: d.LaneID, BaseSHA: c.BaseSHA, HeadSHA: c.HeadSHA, Workflow: d.Workflow, NodeIndex: index, NodeBaseSHA: c.BaseSHA, Attempt: d.Attempt}
	if index == d.NodeIndex {
		session.RunID = rec.RunID
		session.SessionID, _ = ReadSessionID(RunDir(l.cfg.Root, rec.RunID))
		if session.SessionID == "" {
			session.SessionID, _ = ReadSessionID(l.laneDirPath(d.LaneID))
		}
		if d.RunRequest != nil {
			session.Backend, session.Route = d.RunRequest.Backend, d.RunRequest.Route()
		}
	}
	return session
}

func checkLoopFindingDetail(result checkloop.Result) string {
	var out strings.Builder
	for _, batch := range result.Batches {
		if out.Len() > 0 {
			out.WriteString("\n\n")
		}
		fmt.Fprintf(&out, "Repair actor: %s\n", batch.Actor)
		for _, finding := range batch.Findings {
			fmt.Fprintf(&out, "- [%s] %s\n", finding.Key, finding.Text)
		}
	}
	if out.Len() == 0 {
		for _, finding := range result.Findings {
			fmt.Fprintf(&out, "- [%s] %s\n", finding.Key, finding.Text)
		}
	}
	return strings.TrimSpace(out.String())
}

func (l *Loop) settleSkippedNode(ctx context.Context, d Decision, rec run.Record, base, head string, result *LoopResult) (bool, error) {
	if err := l.nodeOutcome(ctx, d, "skipped"); err != nil {
		return true, err
	}
	if inParallelGroupMember(ctx) {
		return true, nil
	}
	next, err := l.nextWorkflowNode(ctx, d)
	if err != nil {
		return true, err
	}
	if next < 0 {
		if l.nonLanding {
			outcome := l.settleHook(ctx, d, result)
			return true, outcome.err
		}
		if isParallelWriterDecision(d) {
			return true, l.markExamined(ctx, d)
		}
		return l.finishWorkflow(ctx, d, rec, base, head, result)
	}
	return true, l.advanceNode(ctx, d, base, "")
}

func (l *Loop) runJoinStage(ctx context.Context, d Decision, at time.Time, result *LoopResult) (run.Record, string, error) {
	joinStage := d.Workflow.Stages[d.NodeIndex]
	primaryWT := l.laneTarget(d.LaneID)
	repo := l.lanePinRepository(d.LaneID)

	base, err := l.revParse(ctx, primaryWT, "HEAD")
	if err != nil {
		return run.Record{}, "", err
	}

	incomingWriters := map[string]bool{}
	for _, e := range d.Workflow.Edges {
		if e.To == joinStage.ID && e.WhenOutcome != "fail" {
			incomingWriters[e.From] = true
		}
	}
	var siblings []WorkflowStage
	var siblingScopes []WorkflowScope
	for _, s := range d.Workflow.Stages {
		if incomingWriters[s.ID] && s.Access == "write" && s.Kind != "join" {
			siblings = append(siblings, s)
			siblingScopes = append(siblingScopes, s.WriteScope)
		}
	}

	var outcomes map[string]string
	if err := l.readStore(ctx, func(r *store.Reader) error {
		var err error
		outcomes, err = workflowOutcomes(r, d.ItemID, d.Attempt)
		return err
	}); err != nil {
		return run.Record{}, "", err
	}

	var changed []joinmerge.SiblingCommit
	for _, s := range siblings {
		if outcome := outcomes[s.ID]; outcome == "skipped" || outcome == "handled-fail" {
			// A skipped or handled-fail writer never passed, so it has no pin to join (D-PWS3).
			continue
		}
		pinRef := nodePinRef(d.ItemID, s.ID)
		headSHA, pErr := l.git(ctx, repo, "rev-parse", "--verify", pinRef+"^{commit}")
		if pErr != nil {
			// Fail before any mutation: a silent skip would drop a writer and land partial work (D-PWS3).
			return run.Record{}, "", fmt.Errorf("join %s on %s: writer %s has no resolvable pin %s: %w", d.ItemID, joinStage.ID, s.ID, pinRef, pErr)
		}
		headSHA = strings.TrimSpace(headSHA)
		if headSHA == "" || headSHA == base {
			continue
		}
		treeSHA, err := l.revParse(ctx, repo, headSHA+"^{tree}")
		if err != nil {
			return run.Record{}, "", err
		}
		metaRaw, err := l.git(ctx, repo, "log", "-1", "--format=%s%x00%B%x00%aI", headSHA)
		if err != nil {
			return run.Record{}, "", err
		}
		parts := strings.SplitN(metaRaw, "\x00", 3)
		var subj, msg, adate string
		if len(parts) > 0 {
			subj = parts[0]
		}
		if len(parts) > 1 {
			msg = parts[1]
		}
		if len(parts) > 2 {
			adate = strings.TrimSpace(parts[2])
		}
		changed = append(changed, joinmerge.SiblingCommit{
			NodeID:     s.ID,
			PinRef:     pinRef,
			HeadSHA:    headSHA,
			TreeSHA:    treeSHA,
			Subject:    subj,
			Message:    msg,
			AuthorDate: adate,
		})
	}

	cleanupNodes := func() {
		l.cleanupParallelNodeCheckouts(ctx, d.LaneID, d.ItemID, siblings)
	}

	var joinLog string
	if len(changed) == 0 {
		cleanupNodes()
		joinLog = "join: 0 changed writers; staying at " + base + "\nRESULT: done\n"
	} else if len(changed) == 1 {
		if _, err := l.git(ctx, primaryWT, "reset", "--hard", changed[0].HeadSHA); err != nil {
			return run.Record{}, "", err
		}
		if err := writeItemPin(ctx, l.git, repo, d.ItemID, changed[0].HeadSHA); err != nil {
			return run.Record{}, "", err
		}
		cleanupNodes()
		joinLog = fmt.Sprintf("join: fast-forwarded 1 changed writer (%s -> %s)\nRESULT: done\n", changed[0].NodeID, changed[0].HeadSHA)
	} else {
		mergeRes, err := joinmerge.FoldSiblingCommits(ctx, primaryWT, base, changed)
		if err != nil {
			return run.Record{}, "", err
		}
		if mergeRes.Clean {
			finalTree := mergeRes.TreeSHA
			hasManifest, mErr := l.hasPackManifest(ctx, primaryWT, base)
			if mErr != nil {
				return run.Record{}, "", mErr
			}
			if hasManifest {
				tmpCommit, err := joinmerge.CommitTreeWithRepoIdentity(ctx, primaryWT, mergeRes.TreeSHA, base, changed[0].AuthorDate, "join: temporary merge tree", l.git)
				if err != nil {
					return run.Record{}, "", err
				}
				if _, err := l.git(ctx, primaryWT, "reset", "--hard", tmpCommit); err != nil {
					return run.Record{}, "", err
				}
				if _, err := boundary.StagePackMirror(ctx, primaryWT, base, tmpCommit, d.ItemID, l.git); err != nil {
					_, _ = l.git(ctx, primaryWT, "reset", "--hard", base)
					return run.Record{}, "", &packSyncError{Err: err}
				}
				wtTree, err := l.git(ctx, primaryWT, "write-tree")
				if err != nil {
					_, _ = l.git(ctx, primaryWT, "reset", "--hard", base)
					return run.Record{}, "", err
				}
				finalTree = strings.TrimSpace(wtTree)
			}
			msg := joinmerge.CombinedCommitMessage(changed)
			joinedSHA, err := joinmerge.CommitTreeWithRepoIdentity(ctx, primaryWT, finalTree, base, changed[0].AuthorDate, msg, l.git)
			if err != nil {
				return run.Record{}, "", err
			}
			if _, err := l.git(ctx, primaryWT, "reset", "--hard", joinedSHA); err != nil {
				return run.Record{}, "", err
			}
			if err := writeItemPin(ctx, l.git, repo, d.ItemID, joinedSHA); err != nil {
				return run.Record{}, "", err
			}
			cleanupNodes()
			joinLog = fmt.Sprintf("join: merged %d changed writers into %s\nRESULT: done\n", len(changed), joinedSHA)
		} else {
			cleanupNodes()
			if err := l.handleJoinConflict(ctx, d, joinStage.ID, base, changed, siblingScopes, mergeRes, at); err != nil {
				return run.Record{}, "", err
			}
			joinLog = fmt.Sprintf("join: conflict across %d writers on %s\n", len(changed), strings.Join(mergeRes.ConflictingPaths, ", "))
		}
	}

	code := 0
	ts := at.UTC().Format(time.RFC3339)
	rec := run.Record{
		RunID:        d.RunRequest.RunID,
		ItemID:       d.ItemID,
		LaneID:       d.LaneID,
		Backend:      "command",
		State:        run.StateExited,
		ExitCode:     &code,
		EndCause:     run.EndNormalExit,
		StartedAt:    ts,
		FinishedAt:   ts,
		ArtifactRefs: []run.ArtifactRef{},
	}
	if err := l.recordSyntheticRun(ctx, rec, at); err != nil {
		return run.Record{}, "", err
	}
	return rec, joinLog, nil
}

func (l *Loop) cleanupParallelNodeCheckouts(ctx context.Context, laneID, itemID string, siblings []WorkflowStage) {
	laneDir := l.laneDirPath(laneID)
	scope := laneRootScope(l.cfg.LaneRoot)
	for _, s := range siblings {
		nd := nodeDir(l.cfg.LaneRoot, itemID, s.ID)
		if laneDir != filepath.Join(l.cfg.LaneRoot, itemID) {
			nd = filepath.Join(laneDir, "nodes", nodeKey(s.ID))
		}
		_ = os.RemoveAll(nd)
		branch := nodeLaneBranch(scope, itemID, s.ID)
		_, _ = l.git(ctx, l.cfg.Root, "update-ref", "-d", "refs/heads/"+branch)
	}
	_, _ = l.git(ctx, l.cfg.Root, "worktree", "prune")
}

func (l *Loop) handleJoinConflict(ctx context.Context, d Decision, joinID, base string, changed []joinmerge.SiblingCommit, scopes []WorkflowScope, mergeRes joinmerge.MergeResult, at time.Time) error {
	prompt := joinmerge.FormatReconcilePrompt(ctx, l.cfg.Root, base, changed, mergeRes.ConflictingPaths, l.git)
	unionScope := workflow.UnionWriteScopes(scopes)
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()

	return s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE node_runs SET outcome='handled-fail' WHERE run_id=?`, d.RunRequest.RunID); err != nil {
			return err
		}
		var existingSeq int64
		err := tx.Reader().QueryRow(
			`SELECT seq FROM events WHERE kind=? AND json_valid(payload) AND json_extract(payload,'$.item_id')=? AND json_extract(payload,'$.conflict_key')=? LIMIT 1`,
			joinConflictKind, d.ItemID, mergeRes.ConflictKey,
		).Scan(&existingSeq)
		if err != nil && err != sql.ErrNoRows {
			return err
		}
		if err == nil {
			conflict := item.Conflict{
				ConflictID: "conflict-" + d.RunRequest.RunID,
				ItemID:     d.ItemID,
				RunID:      d.RunRequest.RunID,
				Status:     "raised",
				WaitingOn:  "design",
				Text:       "repeated identical join conflict (" + mergeRes.ConflictKey + ") on " + strings.Join(mergeRes.ConflictingPaths, ", "),
			}
			return item.RecordConflict(tx, conflict, at.UTC())
		}

		recPayload := joinmerge.JoinConflictRecord{
			ItemID:           d.ItemID,
			Attempt:          d.Attempt,
			JoinNodeID:       joinID,
			ConflictKey:      mergeRes.ConflictKey,
			BaseSHA:          base,
			ConflictingPaths: mergeRes.ConflictingPaths,
		}
		if err := appendEffect(tx, joinConflictKind, d.RunRequest.RunID, recPayload, at.UTC()); err != nil {
			return err
		}

		beforeJSON, _ := json.Marshal(d.Workflow)
		nextWF, reconcileID := workflow.SpliceReconcileStage(d.Workflow, joinID, prompt, unionScope)
		afterJSON, _ := json.Marshal(nextWF)
		if _, err := tx.Exec(
			`INSERT INTO graph_revisions(item_id,attempt,proposing_run,proposing_node,target,workflow,rule,detail,before_graph,after_graph,before_nodes,after_nodes,recorded_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			d.ItemID, d.Attempt, d.RunRequest.RunID, joinID, reconcileID, "", "join-conflict-reconcile", strings.Join(mergeRes.ConflictingPaths, ", "),
			string(beforeJSON), string(afterJSON), len(d.Workflow.Stages), len(nextWF.Stages), at.UTC().UnixMilli(),
		); err != nil {
			return err
		}
		nextDec := d
		nextDec.Workflow = nextWF
		nextDec.Workflow.Revision++
		work := &pendingWork{Decision: nextDec, BaseSHA: base, LoopID: l.currentSessionID()}
		return appendEffect(tx, graphChangedKind, d.RunRequest.RunID, work, at.UTC())
	})
}

func (l *Loop) recordSyntheticRun(ctx context.Context, rec run.Record, at time.Time) error {
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := run.Apply(ctx, tx, record.Envelope{
			RecordVersion: 1,
			Kind:          run.RecordKind,
			ID:            rec.RunID,
			CreatedAt:     at.UTC(),
			Payload:       raw,
		})
		return err
	})
}

func (l *Loop) settleJoinStage(ctx context.Context, d Decision, rec run.Record, base string, result *LoopResult) (bool, error) {
	var outcome string
	var hasDesignConflict bool
	var latestWF *Workflow
	if err := l.readStore(ctx, func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT outcome FROM node_runs WHERE run_id=?`, d.RunRequest.RunID).Scan(&outcome); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var cnt int
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind='item.conflict' AND json_extract(payload,'$.conflict_id')=?`, "conflict-"+d.RunRequest.RunID).Scan(&cnt); err != nil {
			return err
		}
		hasDesignConflict = cnt > 0
		if works, err := readPending(r); err == nil {
			if w := works[d.ItemID]; w != nil && w.Decision.Workflow != nil {
				latestWF = w.Decision.Workflow
			}
		}
		return nil
	}); err != nil {
		return true, err
	}
	if latestWF != nil {
		d.Workflow = latestWF
	}
	if hasDesignConflict {
		if stop := l.abandon(ctx, d.LaneID, d.RunRequest.RunID, base, "repeated join conflict"); stop != "" {
			return true, retainedAfter(d.LaneID, stop)
		}
		return true, l.markExamined(ctx, d)
	}
	if outcome != "handled-fail" {
		if err := l.nodeOutcome(ctx, d, "passed"); err != nil {
			return true, err
		}
	}
	next, err := l.nextWorkflowNode(ctx, d)
	if err != nil {
		return true, err
	}
	primaryWT := l.laneTarget(d.LaneID)
	head, err := l.revParse(ctx, primaryWT, "HEAD")
	if err != nil {
		return true, err
	}
	if slot := evaluatorSlot(d.Workflow); next >= 0 && slot != "" && d.Workflow.Stages[next].ID == slot && head != "" && head != base {
		// The joined candidate is an unjudged candidate headed to verify: apply the S1 gate too.
		if handled, err := l.preVerifySizeGate(ctx, d, rec.RunID, primaryWT, base, head, result); handled || err != nil {
			return true, err
		}
	}
	if next >= 0 && d.Workflow != nil && d.Workflow.Stages[next].Access == "read_only" && head != "" && head != base {
		if handled, err := l.settleBoundaryCandidate(ctx, d, Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: rec.RunID, Worktree: primaryWT, BaseSHA: base, HeadSHA: head, Seat: d.Seat}, result); handled || err != nil {
			return true, err
		}
	}
	if next < 0 {
		return l.finishWorkflow(ctx, d, rec, base, head, result)
	}
	return true, l.advanceNode(ctx, d, base, "")
}

func isConflictAnswerNode(d Decision, nodeID string) bool {
	return d.BlockConflict != nil && d.Workflow != nil && d.Workflow.Name == "conflict-answer" &&
		d.NodeIndex >= 0 && d.NodeIndex < len(d.Workflow.Stages) && d.Workflow.Stages[d.NodeIndex].ID == nodeID
}

// conflictAnswerDiffBase returns the actual starting base for a conflict-answer@v1
// node's diff and write_scope checks. When the worktree started on base rather than a
// stale objector_head_sha (either because objectorOrNodeBase is not an ancestor of head
// or because base has already advanced past objectorOrNodeBase), it returns base so
// unrelated trunk commits are not swept into the diff.
func (l *Loop) conflictAnswerDiffBase(ctx context.Context, target, base, objectorOrNodeBase, head string) string {
	if objectorOrNodeBase == "" || base == "" || objectorOrNodeBase == base || target == "" || head == "" {
		if objectorOrNodeBase != "" {
			return objectorOrNodeBase
		}
		return base
	}
	baseOnHead, err := containsCommit(ctx, target, base, head)
	if err != nil || !baseOnHead {
		return objectorOrNodeBase
	}
	nodeOnHead, err := containsCommit(ctx, target, objectorOrNodeBase, head)
	if err != nil || !nodeOnHead {
		return base
	}
	nodeBehindBase, err := containsCommit(ctx, target, objectorOrNodeBase, base)
	if err == nil && nodeBehindBase {
		return base
	}
	baseBehindNode, err := containsCommit(ctx, target, base, objectorOrNodeBase)
	if err == nil && !baseBehindNode {
		// Both histories are in the merged head, but the staged base is not on
		// the stale resumed-node line. The merge introduced base and should not
		// make unrelated trunk files part of this node's write_scope.
		return base
	}
	return objectorOrNodeBase
}

func (l *Loop) conflictAnswerSettlementBase(ctx context.Context, d Decision, target, base, head string) string {
	if d.DesignContinuationHead != "" && target != "" && head != "" {
		if onHead, err := containsCommit(ctx, target, d.DesignContinuationHead, head); err == nil && onHead {
			return l.conflictAnswerDiffBase(ctx, target, base, d.DesignContinuationHead, head)
		}
	}
	if d.BlockConflict != nil && d.BlockConflict.TriageVersion == "" && d.BlockConflict.ObjectorHeadSHA != "" && !conflictAnswerSkipsObjectorHead(d) {
		if target != "" && head != "" {
			if onHead, err := containsCommit(ctx, target, d.BlockConflict.ObjectorHeadSHA, head); err != nil || !onHead {
				return base
			}
		}
		return l.conflictAnswerDiffBase(ctx, target, base, d.BlockConflict.ObjectorHeadSHA, head)
	}
	return base
}

func (l *Loop) tryApplyConflictCorrections(ctx context.Context, d Decision, rec run.Record, target, base, head string, verdict conflictcheck.Verdict) (bool, string, error) {
	if l.nonLanding || len(verdict.Corrections) == 0 {
		return false, "", nil
	}
	changedRaw, err := l.git(ctx, target, "diff", "--name-only", base+".."+head)
	if err != nil {
		return false, "", err
	}
	var changed []string
	for _, line := range strings.Split(strings.TrimSpace(changedRaw), "\n") {
		if p := strings.TrimSpace(line); p != "" {
			changed = append(changed, p)
		}
	}
	diffText, err := l.git(ctx, target, "diff", base+".."+head)
	if err != nil {
		return false, "", err
	}
	modified, err := conflictcheck.ApplyCorrections(target, verdict, conflictcheck.CorrectionInputs{
		ChangedFiles: changed,
		DiffText:     diffText,
		ReadFile:     conflictcheck.RootReadFile(target),
		SymbolExists: conflictcheck.RootSymbolExists(target),
	})
	if err != nil {
		l.reportf("loop: %s conflict check corrections rejected (%v); returning to design\n", d.ItemID, err)
		return false, "", nil
	}
	if len(modified) == 0 {
		return false, "", nil
	}
	addArgs := append([]string{"add", "--"}, modified...)
	if _, err := l.git(ctx, target, addArgs...); err != nil {
		return false, "", err
	}
	if _, err := l.git(ctx, target, "commit", "-m", "fixup! conflict-answer mechanical symbol correction"); err != nil {
		return false, "", err
	}
	fixupHead, err := l.revParse(ctx, target, "HEAD")
	if err != nil {
		return false, "", err
	}
	if err := l.pinLane(ctx, d.LaneID, d.ItemID, rec.RunID, fixupHead); err != nil {
		return false, "", err
	}
	l.reportf("loop: %s applied %d mechanical conflict check correction(s) at %s\n", d.ItemID, len(verdict.Corrections), shortSHA(fixupHead))
	return true, fixupHead, nil
}

// settleConflictCheckNoVerdict settles a conflict-answer@v1 check node that ended without a
// verdict: RESULT: blocked (such as OBSTACLE: tooling), RESULT: trunk-broken, RESULT: failed, or no
// readable report. Answer's committed candidate is kept on every path. The first such exit
// restarts check once in a fresh session against that candidate. A repeat holds the item on
// ReasonJudgeUnreadable. It never reaches reportedBlock, which would reset the conflict to an empty
// design run and restart answer from clean trunk (D-CACB2, D-CACB3).
func (l *Loop) settleConflictCheckNoVerdict(ctx context.Context, d Decision, rec run.Record, base, target, head, footer, log string, result *LoopResult) error {
	stage := d.Workflow.Stages[d.NodeIndex]
	state := "RESULT: " + footer
	if footer == "" {
		state = "no readable report"
	}
	detail := "node " + stage.ID + " exited without a verdict (" + state + ")"
	if obs := parseObstacle(log); obs.Problem == "" && obs.Kind != "" {
		detail += ": " + strings.Join(strings.Fields(formatObstacleReport(obs)), " ")
	}
	if strings.Contains(rec.RunID, "-check-blocked") || d.Reason == "workflow-node-check-blocked" {
		if err := l.nodeOutcome(ctx, d, "failed"); err != nil {
			return err
		}
		cand := Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: rec.RunID, Worktree: target, BaseSHA: base, HeadSHA: head}
		if err := l.holdJudge(ctx, cand, rec.RunID, ReasonJudgeUnreadable, detail, result); err != nil {
			return err
		}
		if err := l.holdItemFault(ctx, cand, ReasonJudgeUnreadable, detail); err != nil {
			return err
		}
		if stop := l.abandon(ctx, d.LaneID, rec.RunID, head, detail); stop != "" {
			return retainedAfter(d.LaneID, stop)
		}
		return l.markExamined(ctx, d)
	}
	// First non-verdict exit: one fresh check session against answer's preserved candidate.
	req := *d.RunRequest
	req.FreshSession = true
	d.RunRequest = &req
	d.UnreadFooter, d.UnreadReportRestart = "", false
	return l.recordWorkflowRestart(ctx, d, base, rec, "check-blocked", detail, false)
}

func (l *Loop) validateConflictCheckVerdict(ctx context.Context, target, base, head, runID string, outputErr error) (conflictcheck.Verdict, error) {
	if outputErr != nil {
		return conflictcheck.Verdict{}, outputErr
	}
	base = l.workerForkPoint(ctx, Candidate{Worktree: target, BaseSHA: base, HeadSHA: head})
	verdictPath := filepath.Join(nodeOutputsDir(l.cfg.Root, runID), "verdict")
	raw, err := os.ReadFile(verdictPath)
	if err != nil {
		return conflictcheck.Verdict{}, err
	}
	if l.nonLanding {
		return conflictcheck.ValidateVerdict(raw, conflictcheck.Inputs{})
	}
	changedRaw, err := l.git(ctx, target, "diff", "--name-only", base+".."+head)
	if err != nil {
		return conflictcheck.Verdict{}, err
	}
	var changed []string
	for _, line := range strings.Split(strings.TrimSpace(changedRaw), "\n") {
		if p := strings.TrimSpace(line); p != "" {
			changed = append(changed, p)
		}
	}
	diffText, err := l.git(ctx, target, "diff", base+".."+head)
	if err != nil {
		return conflictcheck.Verdict{}, err
	}
	return conflictcheck.ValidateVerdict(raw, conflictcheck.Inputs{
		ChangedFiles:          changed,
		DiffCitesCodeOrConfig: conflictcheck.DiffCitesCodeOrConfig(diffText),
		Exists:                conflictcheck.RootExists(target),
	})
}

func (l *Loop) holdInvalidDesignOutput(ctx context.Context, d Decision, rec run.Record, target, base, head, detail string) error {
	if err := l.captureDesignStatements(d.LaneID, rec.RunID); err != nil {
		return err
	}
	if !l.nonLanding && head != "" && d.LaneID != "" {
		if err := l.pinLane(ctx, d.LaneID, d.ItemID, rec.RunID, head); err != nil {
			return err
		}
	}
	c := Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: rec.RunID, BaseSHA: base, HeadSHA: head, Worktree: target}
	if err := l.holdItemFault(ctx, c, ReasonSettleFailed, detail); err != nil {
		return err
	}
	if d.Workflow != nil {
		if err := l.nodeOutcome(ctx, d, "fault"); err != nil {
			return err
		}
	}
	return l.markExamined(ctx, d)
}

func (l *Loop) validateConflictAnswerOutput(ctx context.Context, d Decision, rec run.Record, target, base, head string) (bool, error) {
	if d.BlockConflict.TriageVersion != "" || d.BlockConflict.BodyRef != "" {
		return false, nil
	}
	if err := l.captureDesignStatements(d.LaneID, rec.RunID); err != nil {
		return true, err
	}
	amendRaw, splitRaw := l.readRewriteAnswerFiles(d.LaneID, rec.RunID)
	var valErr error
	if len(amendRaw) > 0 && len(splitRaw) > 0 {
		return true, l.holdInvalidDesignOutput(ctx, d, rec, target, base, head, "submit either an amendment or a split, not both")
	}
	switch ans := parseRewriteDesignAnswer(amendRaw, splitRaw, ""); ans.Kind {
	case amendmentSettleAmended:
		valErr = validateObstacleAmendment(ctx, l.cfg.Store, item.AmendmentInput{ItemID: d.ItemID, DesignRunID: rec.RunID, Statement: ans.Raw, At: l.cfg.Now().UTC()})
	case amendmentSettleSplit:
		valErr = validateObstacleSplit(ctx, l.cfg.Store, d.ItemID, ans.Raw, l.cfg.Now().UTC())
	}
	if valErr == nil {
		return false, nil
	}
	if !isStatementRejection(valErr) {
		return true, valErr
	}
	return true, l.holdInvalidDesignOutput(ctx, d, rec, target, base, head, valErr.Error())
}

func (l *Loop) settleConflictAnswerMechanical(ctx context.Context, d Decision, rec run.Record, target, base, head string, result *LoopResult) (bool, error) {
	triage := d.BlockConflict.TriageVersion != ""
	ref, err := l.blockReference(ctx, d.ItemID)
	if err != nil {
		return true, err
	}
	candBase := l.conflictAnswerSettlementBase(ctx, d, target, base, head)
	cand := Candidate{
		ItemID:                d.ItemID,
		LaneID:                d.LaneID,
		RunID:                 rec.RunID,
		Worktree:              target,
		BaseSHA:               candBase,
		HeadSHA:               head,
		Request:               d.RunRequest,
		Seat:                  d.Seat,
		BlockConflict:         copyBlockConflict(d.BlockConflict, d.ConflictID),
		ConflictAnswerOnTrunk: conflictAnswerSkipsObjectorHead(d),
	}
	if !triage && ref != "" {
		exists, _, err := l.designBlockAnswer(ctx, cand, ref)
		if err != nil {
			return true, err
		}
		if designReadingOf(true, exists, true, "") == designBlockRemoved {
			if err := l.pinLane(ctx, d.LaneID, d.ItemID, rec.RunID, head); err != nil {
				return true, err
			}
			if err := l.settleDesignStatement(ctx, *d.BlockConflict, rec.RunID, d.NodeBaseSHA, designCauseBlockRemoved, "removed its item block", func(c *item.Conflict) {
				c.Status, c.WaitingOn, c.DesignRunID = "raised", "design", ""
				c.Text += "\n\nDesign run " + rec.RunID + " removed or renamed its item block " + ref + " in commit " + shortSHA(head) + " (pinned at refs/tillr/runs/" + rec.RunID + "). An answer keeps the block's directive and item id; the design seat is dispatched again."
				l.reportf("loop: %s conflict %s is raised again for the design seat: design run %s removed its item block\n", c.ItemID, c.ConflictID, rec.RunID)
			}); err != nil {
				return true, err
			}
			if err := l.nodeOutcome(ctx, d, "refused"); err != nil {
				return true, err
			}
			if stop := l.abandon(ctx, d.LaneID, rec.RunID, head, "removed its item block"); stop != "" {
				return true, retainedAfter(d.LaneID, stop)
			}
			return true, l.markExamined(ctx, d)
		}
	}
	if l.cfg.Steps != nil {
		gate, err := l.runStepsGate(ctx, cand)
		if err != nil {
			return true, err
		}
		if gate.Outcome == GateFailed {
			detail := strings.TrimSpace(gate.ErrorDetail)
			if detail == "" && len(gate.FailingChecks) > 0 {
				detail = "fast document checks failed: " + strings.Join(gate.FailingChecks, ", ")
			}
			if detail == "" {
				detail = "fast document checks failed"
			}
			cand.RefusalDetail = detail
			if err := l.nodeOutcome(ctx, d, "refused"); err != nil {
				return true, err
			}
			if err := l.refuse(ctx, cand, result, RefusalGate); err != nil {
				return true, err
			}
			if stop := l.abandon(ctx, d.LaneID, rec.RunID, head, detail); stop != "" {
				return true, retainedAfter(d.LaneID, stop)
			}
			return true, l.markExamined(ctx, d)
		}
	}
	contradictions, err := l.conflictAnswerPreCheck(ctx, target, candBase, head)
	if err != nil {
		return true, err
	}
	if len(contradictions) > 0 {
		return true, l.settleConflictAnswerContradiction(ctx, d, rec, base, head, contradictions, true)
	}
	return false, nil
}

// conflictAnswerPreCheck runs the zero-cost path and symbol linter over the answer's
// added docs/ lines (candBase..head) against the candidate worktree. Zero findings
// pass the answer on to the LLM check node unchanged.
func (l *Loop) conflictAnswerPreCheck(ctx context.Context, target, candBase, head string) ([]conflictcheck.Contradiction, error) {
	if candBase == "" || head == "" || candBase == head {
		return nil, nil
	}
	diff, err := l.git(ctx, target, "diff", candBase+".."+head)
	if err != nil {
		return nil, err
	}
	return conflictcheck.LintAnswerDiff(diff, conflictcheck.RootLintInputs(target)), nil
}

// settleConflictAnswerContradiction settles tree contradictions found in an answer. The
// check node passes precheck false and cites its own run; the deterministic pre-check that
// runs before check passes precheck true and cites the answer run itself, pinned at head.
func (l *Loop) settleConflictAnswerContradiction(ctx context.Context, d Decision, rec run.Record, base, head string, contradictions []conflictcheck.Contradiction, precheck bool) error {
	answerRunID := workflowNodeRunID(d, 0)
	finder := "Check run " + rec.RunID
	if precheck {
		answerRunID = rec.RunID
		finder = "Deterministic path/symbol pre-check"
	}
	mark := designUnanswered{
		ConflictID:     d.BlockConflict.ConflictID,
		ItemID:         d.ItemID,
		RunID:          answerRunID,
		Outcome:        "check found contradictions",
		Changes:        []string{},
		Reraised:       true,
		BaseSHA:        base,
		Contradictions: contradictions,
	}
	mark.Cause, mark.Key = designEndingKey(designEndingFacts{
		Step:           designCauseAnswerContradiction,
		ConflictID:     d.BlockConflict.ConflictID,
		RunID:          answerRunID,
		Contradictions: contradictions,
	})
	digest, err := l.conflictAnswerInputDigest(ctx, *d.BlockConflict, base, mark.Key)
	if err != nil {
		return err
	}
	mark.InputDigest = digest
	marks, err := l.readItemDesignMarks(ctx, d.ItemID)
	if err != nil {
		return err
	}
	c := *d.BlockConflict
	c.Text += "\n\n" + finder + " found tree contradictions in " + answerRunID + ":\n\n" + conflictcheck.FormatContradictions(contradictions)
	conflictMarks := conflictDesignMarks(marks, c.ConflictID)
	if earlier, repeat := designRepeatOf(conflictMarks, mark); repeat {
		l.routeDesignRepeat(ctx, &c, &mark, earlier)
	} else if spent := reraiseAllowanceSpent(conflictMarks, mark); spent >= contradictionCycleCeiling {
		l.routeDesignCycleCeiling(ctx, &c, &mark, spent, l.itemSpendText(ctx, c.ItemID))
	} else {
		c.Status, c.WaitingOn, c.DesignRunID, c.Mover = "raised", "design", answerRunID, ""
	}
	if err := l.saveDesignEnding(ctx, c, mark); err != nil {
		return err
	}
	if err := l.nodeOutcome(ctx, d, "failed"); err != nil {
		return err
	}
	if stop := l.abandonFromBase(ctx, d.LaneID, rec.RunID, head, l.settleBase(d.LaneID, base), "conflict check found contradictions"); stop != "" {
		return retainedAfter(d.LaneID, stop)
	}
	return l.markExamined(ctx, d)
}

func (l *Loop) plainLaneWorkingTarget(laneID, workingDir string) string {
	if workingDir != "" && !filepath.IsAbs(workingDir) && !strings.Contains(workingDir, "..") {
		return filepath.Join(l.laneDirPath(laneID), workingDir)
	}
	return filepath.Join(l.laneDirPath(laneID), PlainDir)
}

func (l *Loop) plainWorkingTarget(d Decision) string {
	if d.RunRequest != nil {
		return l.plainLaneWorkingTarget(d.LaneID, d.RunRequest.WorkingDir)
	}
	return l.plainLaneWorkingTarget(d.LaneID, PlainDir)
}

func (l *Loop) snapshotPlainTargetBefore(ctx context.Context, runID, targetDir string, backup bool) error {
	if !l.nonLanding || l.cfg.Root == "" || runID == "" || targetDir == "" {
		return nil
	}
	runDir := RunDir(l.cfg.Root, runID)
	snapPath := filepath.Join(runDir, "target_before.json")
	if _, err := os.Stat(snapPath); err == nil {
		return nil
	}
	var backupDir string
	if backup {
		backupDir = filepath.Join(runDir, "target_backup")
	}
	snap, err := SnapshotPlainDirWithBackup(ctx, targetDir, backupDir)
	if err != nil {
		return err
	}
	return writePlainBoundaryFile(l.cfg.Root, runID, "target_before.json", snap)
}

func (l *Loop) readPlainTargetBefore(runID string) (*PlainBoundary, bool, error) {
	if l.cfg.Root == "" || runID == "" {
		return nil, false, nil
	}
	snapPath := filepath.Join(RunDir(l.cfg.Root, runID), "target_before.json")
	raw, err := os.ReadFile(snapPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	var before PlainBoundary
	if err := json.Unmarshal(raw, &before); err != nil {
		return nil, false, err
	}
	return &before, true, nil
}

func (l *Loop) checkPlainReadOnlyTarget(ctx context.Context, runID, targetDir string) ([]Violation, bool, error) {
	before, ok, err := l.readPlainTargetBefore(runID)
	if err != nil || !ok {
		return nil, false, err
	}
	after, err := SnapshotPlainDir(ctx, targetDir)
	if err != nil {
		return nil, false, err
	}
	violations, err := ComparePlain(before, after)
	if err != nil || len(violations) == 0 {
		return violations, true, err
	}
	backupDir := filepath.Join(RunDir(l.cfg.Root, runID), "target_backup")
	if _, statErr := os.Stat(backupDir); os.IsNotExist(statErr) {
		backupDir = ""
	}
	if rErr := RestorePlainDir(before, backupDir, targetDir); rErr != nil {
		return violations, false, rErr
	}
	return violations, true, nil
}

func (l *Loop) checkPlainWriteTarget(ctx context.Context, runID, targetDir string, writeScope []string) (string, error) {
	before, ok, err := l.readPlainTargetBefore(runID)
	if err != nil || !ok {
		return "", err
	}
	after, err := SnapshotPlainDir(ctx, targetDir)
	if err != nil {
		return "", err
	}
	return CheckPlainWriteScope(before, after, targetDir, writeScope, l.cfg.Root)
}

// preVerifySizeGate measures an unjudged candidate headed to verify (a write node's
// head or a joined head) against S1. When the signal holds and no no-split answer
// covers it, the donor is pinned, the lane is released, and the refusal routes to
// design before verify. It reports handled=true when the candidate was refused.
func (l *Loop) preVerifySizeGate(ctx context.Context, d Decision, runID, worktree, base, head string, result *LoopResult) (bool, error) {
	cand := Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: runID, Worktree: worktree, BaseSHA: base, HeadSHA: head, BaseRef: l.lanePatchRef(d.LaneID),
		RefusalDetail: preVerifySizeLimitDetail}
	if s1Base, err := l.fenceDiffBase(ctx, cand); err == nil && s1Base != "" {
		cand.BaseSHA = s1Base
	}
	size, sizeErr := l.measureCandidateSize(ctx, cand)
	if sizeErr != nil {
		return false, nil
	}
	if _, held, err := l.verifierSplitSignalFor(ctx, cand.ItemID, size, ""); err != nil {
		return false, err
	} else if !held {
		return false, nil
	}
	call, err := l.verifierSplitCall(ctx, cand, &size, nil, l.cfg.Now().UTC())
	if err != nil {
		return true, err
	}
	if call == nil {
		return false, nil
	}
	if err := l.nodeOutcome(ctx, d, "refused"); err != nil {
		return true, err
	}
	if err := l.refuse(ctx, cand, result, RefusalVerifyNotDone); err != nil {
		return true, err
	}
	if stop := l.abandon(ctx, d.LaneID, runID, head, cand.RefusalDetail); stop != "" {
		return true, retainedAfter(d.LaneID, stop)
	}
	return true, l.markExamined(ctx, d)
}

const preVerifySizeLimitDetail = "candidate is over the size limit before verify"

// lastWriterBeforeEvaluator reports whether the node that just settled is the last
// write node ahead of the workflow's evaluator, so the next step is verify.
func lastWriterBeforeEvaluator(d Decision) bool {
	slot := evaluatorSlot(d.Workflow)
	if slot == "" || d.NodeIndex < 0 || d.NodeIndex >= len(d.Workflow.Stages) || d.Workflow.Stages[d.NodeIndex].ID == slot {
		return false
	}
	seenEvaluator := false
	for _, stage := range d.Workflow.Stages[d.NodeIndex+1:] {
		if stage.ID == slot {
			seenEvaluator = true
		} else if !seenEvaluator && stage.Access == "write" {
			return false
		}
	}
	return seenEvaluator
}

func isWorkThenJudgeWorkflow(w *Workflow) bool {
	return w != nil && (w.Name == "work-then-judge" || w.Name == "work-then-judge-long")
}

func isWorkThenJudgeNormalFailure(d Decision, stage WorkflowStage, rec run.Record, failedCommand bool) bool {
	if failedCommand || !isWorkThenJudgeWorkflow(d.Workflow) || stage.Kind != "agent" || stage.ID != "judge" {
		return false
	}
	return rec.State == run.StateExited && rec.ExitCode != nil && *rec.ExitCode == 0 &&
		(rec.EndCause == "" || rec.EndCause == run.EndNormalExit)
}

func isWorkThenJudgeRejected(d Decision, stage WorkflowStage, rec run.Record, report, log, footer string, failedCommand bool) bool {
	if failedCommand || !isWorkThenJudgeWorkflow(d.Workflow) || stage.Kind != "agent" || stage.ID != "judge" {
		return false
	}
	if footer == "failed" {
		return isWorkThenJudgeNormalFailure(d, stage, rec, failedCommand)
	}
	if footer == "done" || footer == "no_change" {
		if rec.StatedEnding != nil && rec.StatedEnding.Cause == "fail" {
			return true
		}
		return run.HasNonPassingVerdict(report) || run.HasNonPassingVerdict(log)
	}
	return false
}

func workThenJudgeFailureDetail(report, log, stageID string) string {
	text := strings.TrimSpace(report)
	if text == "" {
		text = strings.TrimSpace(log)
	}
	if strings.HasPrefix(text, "# run report") {
		if _, body, ok := strings.Cut(text, "\n---\n"); ok {
			if trimmed := strings.TrimSpace(body); trimmed != "" {
				return trimmed
			}
		}
	}
	if text != "" {
		return text
	}
	return "node " + stageID + " failed"
}

const (
	auxiliaryAttemptKind = internalplanner.AuxiliaryAttemptKind
	auxSplitCall         = "split-call"
	auxRewriteCall       = "rewrite-call"
	auxFilingRead        = "filing-read"
	auxRepeatedUnfixed   = "repeated-unfixed"
	auxOutcomeFailure    = "failure"
	auxOutcomeMalformed  = "malformed"
	auxOutcomeEscalation = "escalation"
	auxRetryCeilingText  = " exceeded its conservative retry ceiling"
)

type auxiliaryAttempt struct {
	Family      string `json:"family"`
	Fingerprint string `json:"fingerprint"`
	Outcome     string `json:"outcome"`
	RunID       string `json:"run_id,omitempty"`
	Detail      string `json:"detail,omitempty"`
}

func auxiliaryHash(parts ...string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(parts, "\x00"))))
}

func splitCallFingerprint(sc item.SplitCall) string {
	if sc.CallID != 0 {
		return auxiliaryHash("split", fmt.Sprint(sc.CallID), sc.DonorSHA)
	}
	return auxiliaryHash("split", sc.RunID, sc.DonorSHA)
}

func rewriteCallFingerprint(rc item.RewriteCall) string {
	return auxiliaryHash("rewrite", rc.CallID, rc.Caller, rc.Evidence, strings.Join(rc.Flaws, "\x00"))
}

func filingReadFingerprint(row itemRow, words string) string {
	return auxiliaryHash("filing-read", row.Title, words)
}

func repeatedUnfixedFingerprint(ru verifyRepeatedUnfixed) string {
	type criterionFate struct {
		Criterion string `json:"criterion"`
		Finding   string `json:"finding,omitempty"`
	}
	fates := make([]criterionFate, 0, len(ru.NotFixedFates))
	for _, fate := range ru.NotFixedFates {
		fates = append(fates, criterionFate{Criterion: fate.CriterionID, Finding: fate.Finding})
	}
	raw, _ := json.Marshal(struct {
		Finding string          `json:"finding"`
		Fates   []criterionFate `json:"not_fixed_fates,omitempty"`
	}{strings.TrimSpace(ru.RepeatedFinding), fates})
	return auxiliaryHash("repeated-unfixed", string(raw))
}

func (l *Loop) recordAuxiliaryAttempt(ctx context.Context, itemID, family, fingerprint, outcome, runID, detail string, at time.Time) error {
	if fingerprint == "" {
		fingerprint = auxiliaryHash(family, itemID)
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		return appendEffect(tx, auxiliaryAttemptKind, itemID, auxiliaryAttempt{
			Family: family, Fingerprint: fingerprint, Outcome: outcome, RunID: runID, Detail: detail,
		}, at)
	})
}

func auxiliaryCapHold(p *planner, row itemRow, family, fingerprint string, limits ...string) Decision {
	if p.BreakerRetryBrief(row.ItemID) != "" {
		return Decision{}
	}
	for _, limit := range limits {
		details := strings.SplitN(limit, "=", 2)
		if len(details) != 2 {
			continue
		}
		var ceiling int
		_, _ = fmt.Sscan(details[1], &ceiling)
		if p.AuxiliaryCapReached(row.ItemID, family, fingerprint, details[0], ceiling) {
			d := p.BreakerTriageDecision(row, ReasonRetryCircuitBreaker+": "+family+auxRetryCeilingText, false)
			if d.Action == ActionHold {
				d.Seat = "whale"
				d.From = "held"
				d.AuxiliaryFingerprint = fingerprint
				identifyDecision(&d)
			}
			return d
		}
	}
	return Decision{}
}
