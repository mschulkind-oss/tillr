package drain

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/mschulkind-oss/tillr-drain/workflow"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// dispatchQuotaOpen checks only requests this dispatch will start. Retained
// parallel groups keep completed results; those backends cannot block a retry.
func dispatchQuotaOpen(r *store.Reader, d Decision, shut map[string]bool, policy *Policy) (bool, error) {
	for _, node := range parallelNodes(d) {
		if node.RunRequest == nil || node.RunRequest.Backend == "command" {
			continue
		}
		if len(d.Parallel) > 0 {
			rec, err := terminalRecord(r, node.RunRequest.RunID)
			if err != nil {
				return false, err
			}
			if rec != nil {
				continue
			}
		}
		if usesSeatShares(policy, node) {
			// The proposed backend is only a preview; a previous draw is binding.
			saved, err := waitingSeatBackend(r, node.RunRequest.RunID, node.Seat, policy.SeatList(node.Seat))
			if err != nil || shut[saved] {
				return false, err
			}
			continue
		}
		if shut[node.RunRequest.Backend] {
			return false, nil
		}
	}
	return true, nil
}

// claimParallel chooses the ready readers from the same store transaction as the
// item's claim. A writer always keeps the lane to itself. rotation is the rotationLanes
// snapshot the caller took before opening tx: taking laneMu under the open write deadlocks
// with a lane refusal recording its event.
func (l *Loop) claimParallel(tx *store.Tx, d *Decision, rotation []string) error {
	return l.claimParallelFrom(tx, d, rotation, nil)
}

func (l *Loop) claimParallelFrom(tx *store.Tx, d *Decision, rotation []string, byRun map[string]*pendingWork) error {
	return l.claimParallelWithShut(tx, d, rotation, byRun, nil)
}

func (l *Loop) claimParallelWithShut(tx *store.Tx, d *Decision, rotation []string, byRun map[string]*pendingWork, shut map[string]bool) error {
	return l.claimParallelWithWorks(tx, d, rotation, nil, byRun, shut)
}

func (l *Loop) claimParallelWithWorks(tx *store.Tx, d *Decision, rotation []string, works, byRun map[string]*pendingWork, shut map[string]bool) error {
	if d.Workflow == nil || evaluatorNode(*d) || len(d.Parallel) > 0 {
		return nil
	}
	primaryStage := d.Workflow.Stages[d.NodeIndex]
	parallelWriter := workflow.HasConcurrentWriter(d.Workflow, primaryStage.ID)
	if primaryStage.Access != "read_only" && !parallelWriter {
		return nil
	}
	outcomes, err := workflowOutcomes(tx.Reader(), d.ItemID, d.Attempt)
	if err != nil {
		return err
	}
	limit := d.Workflow.MaxParallel
	if limit == 0 {
		limit = 4
	}
	expressByID, err := readExpressByID(tx.Reader())
	if err != nil {
		return err
	}
	ordinary := !expressByID[d.ItemID] && !isExpressLane(d.LaneID) && !strings.HasPrefix(d.LaneID, "desk-")
	agentBudget := limit
	if ordinary {
		if works == nil {
			works, byRun, err = readPendingHistory(tx.Reader())
			if err != nil {
				return err
			}
		}
		active, err := collectActiveOrdinaryAgents(tx.Reader(), l.cfg.Now().UTC(), works, byRun, expressByID)
		if err != nil {
			return err
		}
		used := len(active)
		if d.Workflow.Stages[d.NodeIndex].Kind != "command" && (d.RunRequest == nil || active[d.RunRequest.RunID] == "") {
			used++
		}
		agentBudget = max(0, l.effectiveOrdinaryLaneLimit(rotation)-used)
	}
	indices := []int{d.NodeIndex}
	candidates := []int{}
	if shut == nil {
		shut, err = readQuotaShutBackendsFrom(tx.Reader(), l.cfg.Now(), l.currentPolicy(), byRun)
		if err != nil {
			return err
		}
	}
	for i, s := range d.Workflow.Stages {
		if i == d.NodeIndex || s.ID == evaluatorSlot(d.Workflow) || outcomes[s.ID] != "" {
			continue
		}
		if parallelWriter {
			if s.Access != "write" || s.Kind == "join" || !workflow.HasConcurrentWriter(d.Workflow, s.ID) {
				continue
			}
		} else if s.Access != "read_only" {
			continue
		}
		ready, incoming, followed := true, false, false
		for _, e := range d.Workflow.Edges {
			if e.To != s.ID {
				continue
			}
			incoming = true
			value := outcomes[e.From]
			if value == "" || value == "running" {
				ready = false
			}
			match := value == "passed"
			if e.WhenOutcome == "fail" {
				match = value == "handled-fail"
			}
			for _, id := range e.RequiresPassed {
				match = match && outcomes[id] == "passed"
				if outcomes[id] == "" || outcomes[id] == "running" {
					ready = false
				}
			}
			followed = followed || match
		}
		if ready && (!incoming || followed) {
			if s.Kind == "agent" {
				backend := l.cfg.Policy.FirstBackend(d.ItemID, s.Seat)
				if !l.cfg.Policy.SeatMayStart(d.ItemID, s.Seat, backend, shut) {
					continue
				}
			}
			candidates = append(candidates, i)
		}
	}
	sort.Slice(candidates, func(i, j int) bool { return d.Workflow.Stages[candidates[i]].ID < d.Workflow.Stages[candidates[j]].ID })
	for _, i := range candidates {
		if len(indices) >= limit {
			break
		}
		if ordinary && d.Workflow.Stages[i].Kind != "command" {
			if agentBudget <= 0 {
				continue
			}
			agentBudget--
		}
		indices = append(indices, i)
	}
	if len(indices) < 2 {
		return nil
	}
	group := d.RunRequest.RunID
	room, err := l.parallelCapRoom(tx.Reader(), *d, works, byRun, expressByID)
	if err != nil {
		return err
	}
	usedBySeat := map[string]map[string]int{}
	if primaryStage.CopiesOf != "" {
		rows, qErr := tx.Query(`SELECT n.node_id, COALESCE(n.seat,''), rn.backend FROM node_runs n JOIN runs rn ON rn.run_id=n.run_id WHERE n.item_id=? AND n.attempt=?`, d.ItemID, d.Attempt)
		if qErr == nil {
			byID := map[string]WorkflowStage{}
			for _, st := range d.Workflow.Stages {
				byID[st.ID] = st
			}
			for rows.Next() {
				var nid, seat, backend string
				if rows.Scan(&nid, &seat, &backend) == nil && backend != "" {
					if st, ok := byID[nid]; ok && st.CopiesOf == primaryStage.CopiesOf {
						if usedBySeat[seat] == nil {
							usedBySeat[seat] = map[string]int{}
						}
						usedBySeat[seat][backend]++
					}
				}
			}
			rows.Close()
		}
	}
	if primaryStage.Kind == "agent" && d.RunRequest != nil && d.RunRequest.Backend != "" && isCompetitionEntrantStage(primaryStage) {
		if len(l.cfg.Policy.SeatList(primaryStage.Seat)) > 1 {
			drawn := l.cfg.Policy.DrawSeatBackendWithoutReplacement(d.ItemID, primaryStage.Seat, usedBySeat[primaryStage.Seat], shut)
			if drawn != "" && drawn != d.RunRequest.Backend {
				origWorkingDir := d.RunRequest.WorkingDir
				origCorrelationID := d.RunRequest.CorrelationID
				d.RunRequest = l.cfg.Policy.Request(d.ItemID, d.LaneID, d.RunRequest.RunID, drawn)
				if origWorkingDir != "" {
					d.RunRequest.WorkingDir = origWorkingDir
				}
				if origCorrelationID != "" {
					d.RunRequest.CorrelationID = origCorrelationID
				}
			}
			d.SelectSeat = false
		}
		if usedBySeat[primaryStage.Seat] == nil {
			usedBySeat[primaryStage.Seat] = map[string]int{}
		}
		usedBySeat[primaryStage.Seat][d.RunRequest.Backend]++
	}
	for _, i := range indices {
		node := *d
		node.Parallel = nil
		node.NodeIndex = i
		stage := d.Workflow.Stages[i]
		node.Seat = stage.Seat
		if i != d.NodeIndex {
			useWithoutReplacement := isCompetitionEntrantStage(stage) && len(l.cfg.Policy.SeatList(stage.Seat)) > 1
			node.SelectSeat = !useWithoutReplacement
			id := attemptRunID(d.ItemID, d.Attempt) + "-n" + strconv.Itoa(i+1)
			if stage.Kind == "command" {
				node.RunRequest = commandRequest(stage, d.ItemID, d.LaneID, id)
				refreshDecisionCommandStage(l.cfg.Root, &node)
			} else {
				var name string
				if useWithoutReplacement {
					name = l.cfg.Policy.DrawSeatBackendWithoutReplacement(d.ItemID, stage.Seat, usedBySeat[stage.Seat], shut)
					if usedBySeat[stage.Seat] == nil {
						usedBySeat[stage.Seat] = map[string]int{}
					}
					usedBySeat[stage.Seat][name]++
				} else {
					name = l.cfg.Policy.FirstBackend(d.ItemID, stage.Seat)
				}
				node.RunRequest = l.cfg.Policy.Request(d.ItemID, d.LaneID, id, name)
			}
		} else {
			req := *node.RunRequest
			node.RunRequest = &req
		}
		if node.RunRequest == nil {
			return fmt.Errorf("parallel node %s has no backend", stage.ID)
		}
		node.RunRequest.WorkingDir = d.RunRequest.WorkingDir
		node.RunRequest.NodeID = stage.ID
		if ms := resolveStageTimeoutMS(node.WithItemTimeout(stage), node.RunRequest.TimeoutMS, l.cfg.DefaultNodeTimeoutMS); ms > 0 {
			node.RunRequest.ApplyTimeoutMS(ms)
		}
		node.RunRequest.ReadOnlyGroup = group
		if stage.Access == run.AccessReadOnly || stage.Access == run.AccessWrite {
			node.RunRequest.Access = stage.Access
		}
		node.RunRequest.CorrelationID = d.RunRequest.CorrelationID
		stampDecisionRequest(node, node.RunRequest)
		if i != d.NodeIndex && room != nil {
			// A child the backend or seat cap has no room for is left out of this group. Its
			// node stays ready, so a later pass starts it once an active run finishes.
			seat := node.RunRequest.Seat
			if seat == "" {
				seat = node.Seat
			}
			if seat == "" {
				seat = d.Seat
			}
			if !room.Fits(node.RunRequest.Backend, seat) {
				continue
			}
			room.Claim(node.RunRequest.Backend, seat)
		}
		if i == d.NodeIndex {
			d.RunRequest = node.RunRequest
		} else {
			d.Parallel = append(d.Parallel, node)
		}
	}
	return nil
}

func (l *Loop) stageParallel(ctx context.Context, d Decision, base string) (Decision, error) {
	if len(d.Parallel) == 0 {
		return d, nil
	}
	// The primary stager already prepared the one worktree and lane base. Copy its
	// metadata before staging siblings; adapters never read the shared lane brief.
	lane := l.laneDirPath(d.LaneID)
	if stagedBase := l.laneBase(d.LaneID); stagedBase != "" {
		base = stagedBase
	}
	if !d.WorkflowRestart && !isParallelWriterDecision(d) {
		dir := run.NodeDir(lane, d.RunRequest.RunID)
		if err := os.MkdirAll(dir, 0755); err != nil {
			return d, err
		}
		names := []string{BriefFile, SessionIDFile, endingCapabilityFile}
		if !l.nonLanding {
			names = append(names, FenceFile, BaseSHAFile)
		}
		for _, name := range names {
			body, err := os.ReadFile(filepath.Join(lane, name))
			if err != nil {
				return d, err
			}
			if err = os.WriteFile(filepath.Join(dir, name), body, 0644); err != nil {
				return d, err
			}
		}
		if body, err := os.ReadFile(filepath.Join(lane, braceLiteralsFile)); err == nil {
			if err = os.WriteFile(filepath.Join(dir, braceLiteralsFile), body, 0644); err != nil {
				return d, err
			}
		} else if !os.IsNotExist(err) {
			return d, err
		}
	}
	nodes := parallelNodes(d)
	for i, node := range nodes {
		if i == 0 && !d.WorkflowRestart {
			continue
		}
		s, err := store.OpenRead(ctx, l.cfg.Store)
		if err != nil {
			return d, err
		}
		var finished, paused bool
		err = s.ReadTx(ctx, func(r *store.Reader) error {
			rec, e := terminalRecord(r, node.RunRequest.RunID)
			finished = rec != nil
			paused = rec != nil && rec.State == run.StatePaused && rec.EndCause == run.EndRestart
			return e
		})
		s.Close()
		if err != nil {
			return d, err
		}
		if paused {
			req := *node.RunRequest
			req.Resume = true
			req.SessionTurn, req.ResumePrompt, req.FreshSession = false, "", false
			node.RunRequest = &req
			nodes[i] = node
			continue
		}
		if finished {
			continue
		}
		node.NodeBaseSHA = d.NodeBaseSHA
		paths, err := l.nodeInputPaths(ctx, node)
		if err != nil {
			return d, err
		}
		spec := StageSpec{Policy: l.currentPolicy(), Continue: true, Isolated: !isParallelWriterDecision(node), Node: &node.Workflow.Stages[node.NodeIndex], InputPaths: paths, LaneID: node.LaneID, ItemID: node.ItemID, RunID: node.RunRequest.RunID, Backend: node.RunRequest.Backend, BaseSHA: base, ItemBaseSHA: base, WorkingDir: node.RunRequest.WorkingDir, TimeoutMS: node.RunRequest.TimeoutMS, UnreadFooter: node.UnreadFooter}
		if workflowProposalOnlyPredecessors(node.Workflow, node.NodeIndex) {
			reportPath, reportText, reportErr := l.proposalPredecessorReport(ctx, node)
			if reportErr != nil {
				return d, reportErr
			}
			spec.PreviousReport = reportPath
			spec.PreviousReportText = reportText
		}
		if err := l.stageInfrastructureSession(ctx, &node, &spec); err != nil {
			return d, err
		}
		if err = l.stageLane(ctx, spec); err != nil {
			return d, err
		}
		node.NodeStartRunID = node.RunRequest.RunID
		nodes[i] = node
	}
	d = nodes[0]
	d.Parallel = nodes[1:]
	for _, node := range parallelNodes(d) {
		if node.Workflow.Stages[node.NodeIndex].Kind == "agent" {
			briefPath := filepath.Join(run.NodeDir(lane, node.RunRequest.RunID), BriefFile)
			if isParallelWriterDecision(node) {
				briefPath = filepath.Join(l.nodeMetaDir(node), BriefFile)
			}
			node.RunRequest.Command = setRequestBrief(node.RunRequest.Command, briefPath)
		}
	}
	return d, l.recordStagedNode(ctx, d)
}

// runParallel keeps one outside-boundary bracket around all readers. No sibling
// completion can blame a still-running reader or release the item's lane early.
// bracket registers a replacement of the group's primary reader as an active bracket
// that the caller ends together with the group's own.
func (l *Loop) runParallel(ctx context.Context, d Decision, result *LoopResult, timing *PassTiming, watched []string, bracket func(runID string)) error {
	nodes := parallelNodes(d)
	if l.nonLanding && len(nodes) > 0 && d.RunRequest != nil && !isParallelWriterDecision(nodes[0]) {
		if err := l.snapshotPlainTargetBefore(ctx, d.RunRequest.RunID, l.plainWorkingTarget(d), true); err != nil {
			return err
		}
	}
	type readerCompletion struct {
		index  int
		node   Decision
		reason string
		result LoopResult
		err    error
	}
	completions := make(chan readerCompletion, len(nodes))
	var wg sync.WaitGroup
	defer wg.Wait()
	launch := func(i int) {
		node := nodes[i]
		group := nodes[0]
		group.Parallel = append([]Decision(nil), nodes[1:]...)
		wg.Add(1)
		go func() {
			defer wg.Done()
			c := readerCompletion{index: i, node: node}
			defer func() { completions <- c }()
			var rec *run.Record
			c.err = l.readStore(ctx, func(r *store.Reader) error {
				var err error
				rec, err = terminalRecord(r, node.RunRequest.RunID)
				return err
			})
			if c.err != nil {
				if node.RunRequest != nil && node.RunRequest.Backend != "" && node.RunRequest.Backend != "command" {
					l.scale.reopenRamp.CancelProbe(node.RunRequest.Backend, node.RunRequest.RunID)
				}
				return
			}
			if rec == nil {
				if node.BuildRestartFrom != "" {
					if c.err = l.awaitBuildReader(ctx, node.BuildRestartFrom); c.err != nil {
						if node.RunRequest != nil && node.RunRequest.Backend != "" && node.RunRequest.Backend != "command" {
							l.scale.reopenRamp.CancelProbe(node.RunRequest.Backend, node.RunRequest.RunID)
						}
						return
					}
				}
				req := *node.RunRequest
				stampDecisionRequest(node, &req)
				if req.Backend != "" && req.Backend != "command" {
					l.scale.reopenRamp.MarkProbeRunning(req.Backend, req.RunID, l.cfg.Now().UTC())
				}
				finished, _, err := l.runRestartable(ctx, req)
				if req.Backend != "" && req.Backend != "command" {
					clean := err == nil && finished.State == run.StateExited && finished.ExitCode != nil && *finished.ExitCode == 0
					l.scale.reopenRamp.ObserveProbeFinished(req.Backend, req.RunID, clean)
				}
				c.err = err
				if err != nil {
					return
				}
				rec = &finished
			} else if node.RunRequest != nil && node.RunRequest.Backend != "" && node.RunRequest.Backend != "command" {
				clean := rec.State == run.StateExited && rec.ExitCode != nil && *rec.ExitCode == 0
				l.scale.reopenRamp.ObserveProbeFinished(node.RunRequest.Backend, node.RunRequest.RunID, clean)
			}
			// Hook groups retain their completion policy; their final hook is collective.
			if l.nonLanding || isParallelWriterDecision(node) {
				return
			}
			var outcome string
			c.err = l.readStore(ctx, func(r *store.Reader) error {
				return r.QueryRow(`SELECT outcome FROM node_runs WHERE run_id=?`, node.RunRequest.RunID).Scan(&outcome)
			})
			if c.err != nil || (outcome != "running" && outcome != "interrupted") {
				return
			}
			log := logTail(rec.ArtifactRefs)
			// An adapter refusal can release a lane. Leave that group-level disposition
			// behind the collective boundary, even though the reader has already ended.
			class := ClassifyAttempt(*rec, log)
			if class == AttemptRefused || class == AttemptInterrupted || (rec.State != run.StatePaused && (rec.EndCause == run.EndSignal || rec.EndCause == run.EndLeaseReclaimed || rec.EndCause == run.EndRestart)) {
				return
			}
			c.err = l.recordSettlementSpend(ctx, timing.TickID, l.sessionID, *rec)
			if c.err != nil {
				return
			}
			l.countSettledSpend(&c.result, *rec, l.sessionID)
			work := &pendingWork{Decision: group, BaseSHA: group.NodeBaseSHA, LoopID: l.sessionID}
			updated, _, _, ending, settled := l.settleParallelReader(ctx, work, node, *rec, log, &c.result, timing, watched)
			c.err = settled.err
			if settled.stop != "" {
				c.err = retainedAfter(node.LaneID, settled.stop)
			}
			if strings.HasPrefix(ending, "workflow-node-") {
				c.node, c.reason = updated, ending
			}
		}()
	}
	for i := range nodes {
		launch(i)
	}
	pending := len(nodes)
	var firstErr error
	held := false
	for pending > 0 {
		c := <-completions
		pending--
		mergeExamination(result, &c.result)
		if c.err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("reader %s: %w", c.node.RunRequest.RunID, c.err)
			}
			continue
		}
		if c.reason == "" || firstErr != nil {
			continue
		}
		if faulted, err := l.itemHasOpenFault(ctx, d.ItemID); err != nil {
			firstErr = err
			continue
		} else if faulted {
			// An open fault holds the item: no replacement is claimed or launched
			// under it, and clearing the fault restarts the node from its record.
			continue
		}
		updated, claimed, err := l.claimParallelReplacement(ctx, nodes, c.index, c.node)
		if err != nil {
			firstErr = err
			continue
		}
		if !claimed && updated[c.index].RunRequest.RunID == nodes[c.index].RunRequest.RunID {
			// Refused under an open fault or a running examination: nothing was written.
			continue
		}
		nodes = updated
		if c.index == 0 {
			// The pending dispatch now names the replacement; keep it inside the bracket
			// so the examination coordinator cannot settle it while readers still run.
			bracket(nodes[0].RunRequest.RunID)
		}
		if !claimed {
			held = true
			continue
		}
		if err = l.stageParallelReplacement(ctx, nodes, c.index); err != nil {
			firstErr = err
			continue
		}
		launch(c.index)
		pending++
	}
	if firstErr != nil {
		return firstErr
	}
	if held {
		work := &pendingWork{Decision: d, BaseSHA: d.NodeBaseSHA, LoopID: l.sessionID}
		return l.advanceParallelRetry(ctx, work, nodes, "workflow-node-restart")
	}
	return nil
}

func parallelTerminal(r *store.Reader, d Decision) (bool, error) {
	for _, node := range parallelNodes(d) {
		rec, err := terminalRecord(r, node.RunRequest.RunID)
		if err != nil || rec == nil {
			return false, err
		}
	}
	return true, nil
}

func (l *Loop) settleParallel(ctx context.Context, work *pendingWork, result *LoopResult, timing *PassTiming, watched []string) laneOutcome {
	if l.nonLanding {
		return l.settleHookGroup(ctx, work, result, timing, watched)
	}
	if isParallelWriterDecision(work.Decision) {
		return l.settleParallelWriters(ctx, work, result, timing, watched)
	}
	if err := RecordBackendOutcomes(ctx, l.cfg.Store); err != nil {
		return laneOutcome{err: err}
	}
	d := work.Decision
	if stagedBase := l.laneBase(d.LaneID); stagedBase != "" {
		copy := *work
		copy.BaseSHA = stagedBase
		work = &copy
	}
	nodes := parallelNodes(d)
	target := l.laneTarget(d.LaneID)
	if l.laneWorktreeMissing(d.LaneID) {
		settled, err := l.settleMissingWorktreePreservation(ctx, d.LaneID, d.RunRequest.RunID, "lane worktree missing at settlement")
		if err != nil {
			return laneOutcome{err: err}
		}
		l.reportf("loop: %s lane worktree %s no longer exists (work kept: %t: %s); settling without preservation fault\n", d.RunRequest.RunID, target, settled.WorkKept, settled.Reason)
		if d.Workflow != nil {
			if err := l.nodeOutcome(ctx, d, "unjudged"); err != nil {
				return laneOutcome{err: err}
			}
		}
		if stop := l.abandonFromBase(ctx, d.LaneID, d.RunRequest.RunID, "", l.settleBase(d.LaneID, work.BaseSHA), settled.Reason); stop != "" {
			return laneOutcome{stop: stop}
		}
		return laneOutcome{err: l.markExamined(ctx, d)}
	}
	head, err := l.revParse(ctx, target, "HEAD")
	if err != nil {
		return laneOutcome{err: err}
	}
	dirty, err := l.git(ctx, target, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return laneOutcome{err: err}
	}
	recs := make([]run.Record, len(nodes))
	logs := make([]string, len(nodes))
	spend := []run.Record{}
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return laneOutcome{err: err}
	}
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		for i, node := range nodes {
			rec, e := terminalRecord(r, node.RunRequest.RunID)
			if e != nil {
				return e
			}
			if rec == nil {
				return fmt.Errorf("parallel node %s has no terminal record", node.RunRequest.RunID)
			}
			recs[i] = *rec
			logs[i] = logTail(rec.ArtifactRefs)
		}
		rows, e := r.Query(`SELECT run_id FROM read_only_runs WHERE group_id=?`, d.RunRequest.ReadOnlyGroup)
		if e != nil {
			return e
		}
		var ids []string
		for rows.Next() {
			var id string
			if e = rows.Scan(&id); e != nil {
				rows.Close()
				return e
			}
			ids = append(ids, id)
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			return e
		}
		for _, id := range ids {
			rec, e := terminalRecord(r, id)
			if e != nil {
				return e
			}
			if rec != nil {
				spend = append(spend, *rec)
			}
		}
		return nil
	})
	s.Close()
	if err != nil {
		return laneOutcome{err: err}
	}
	for _, rec := range spend {
		if err = l.recordSettlementSpend(ctx, timing.TickID, work.LoopID, rec); err != nil {
			return laneOutcome{err: err}
		}
		l.countSettledSpend(result, rec, work.LoopID)
	}
	if head != d.NodeBaseSHA || strings.TrimSpace(dirty) != "" {
		return laneOutcome{err: l.refuseParallelBoundary(ctx, d, work.BaseSHA, head, result, false)}
	}
	failed, retry, infraRetry := false, false, false
	var missingChecks []int
	for i, node := range nodes {
		var outcome string
		if err := l.readStore(ctx, func(r *store.Reader) error {
			return r.QueryRow(`SELECT outcome FROM node_runs WHERE run_id=?`, node.RunRequest.RunID).Scan(&outcome)
		}); err != nil {
			return laneOutcome{err: err}
		}
		if outcome == "running" || outcome == "interrupted" || (outcome == "unjudged" && ClassifyAttempt(recs[i], logs[i]) != AttemptUnjudged && recs[i].State != run.StatePaused) {
			updated, rec, log, ending, settled := l.settleParallelReader(ctx, work, node, recs[i], logs[i], result, timing, watched)
			if settled.err != nil || settled.stop != "" || ending == "" {
				return settled
			}
			nodes[i], recs[i], logs[i], outcome = updated, rec, log, ending
		}
		if outcome == missingCandidateOutcome {
			missingChecks = append(missingChecks, i)
		}
		retry = retry || strings.HasPrefix(outcome, "workflow-node-")
		infraRetry = infraRetry || outcome == "workflow-node-restart"
		failed = failed || outcome == "failed" || outcome == "fault" || outcome == "blocked" || outcome == "unjudged" || outcome == "refused"
	}
	finalHead, err := l.revParse(ctx, target, "HEAD")
	if err != nil {
		return laneOutcome{err: err}
	}
	finalDirty, err := l.git(ctx, target, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return laneOutcome{err: err}
	}
	if finalHead != d.NodeBaseSHA || strings.TrimSpace(finalDirty) != "" {
		return laneOutcome{err: l.refuseParallelBoundary(ctx, d, work.BaseSHA, finalHead, result, false)}
	}
	if failed {
		if stop := l.abandonFromBase(ctx, d.LaneID, d.RunRequest.RunID, head, l.settleBase(d.LaneID, work.BaseSHA), "read-only nodes failed"); stop != "" {
			return laneOutcome{stop: stop}
		}
		return laneOutcome{err: l.markExamined(ctx, d)}
	}
	if retry {
		reason := "workflow-node-interrupted"
		if infraRetry {
			reason = "workflow-node-restart"
		}
		return laneOutcome{err: l.advanceParallelRetry(ctx, work, nodes, reason)}
	}
	for _, i := range missingChecks {
		node := nodes[i]
		writer, finding := missingCandidateFinding(node, work.BaseSHA, head, dirty, logs[i])
		if writer >= 0 {
			ready, err := l.canReturnMissingCandidate(ctx, d, writer)
			if err != nil {
				return laneOutcome{err: err}
			}
			if ready {
				return laneOutcome{err: l.returnMissingCandidate(ctx, d, writer, work.BaseSHA, finding)}
			}
		}
		if err := l.reportedBlock(ctx, node, logs[i]); err != nil {
			return laneOutcome{err: err}
		}
		if err := l.nodeOutcome(ctx, node, "blocked"); err != nil {
			return laneOutcome{err: err}
		}
		if stop := l.abandonFromBase(ctx, d.LaneID, d.RunRequest.RunID, head, l.settleBase(d.LaneID, work.BaseSHA), "read-only nodes failed"); stop != "" {
			return laneOutcome{stop: stop}
		}
		return laneOutcome{err: l.markExamined(ctx, d)}
	}
	next, err := l.nextWorkflowNode(ctx, d)
	if err != nil {
		return laneOutcome{err: err}
	}
	if next >= 0 {
		return laneOutcome{err: l.advanceNode(ctx, d, work.BaseSHA, filepath.Join(RunDir(l.cfg.Root, d.RunRequest.RunID), "node-report.md"))}
	}
	handled, err := l.finishWorkflow(ctx, d, recs[0], work.BaseSHA, head, result)
	if err != nil || handled {
		return laneOutcome{err: err}
	}
	primary := d
	primary.Parallel = nil
	return l.settle(ctx, primary, recs[0], logs[0], work.BaseSHA, d.RunRequest.CorrelationID, l.cfg.Now(), result, timing, nil, true)
}

// settleParallelReader records one reader's answer without advancing or releasing
// the group. Only the collective settlement can inspect the lane boundary.
func (l *Loop) settleParallelReader(ctx context.Context, work *pendingWork, node Decision, rec run.Record, log string, result *LoopResult, timing *PassTiming, watched []string) (Decision, run.Record, string, string, laneOutcome) {
	d := work.Decision
	target, head := l.laneTarget(d.LaneID), d.NodeBaseSHA
	if l.nonLanding {
		target = l.plainWorkingTarget(d)
	}
	var err error
	stage := node.Workflow.Stages[node.NodeIndex]
	if stage.Kind == "agent" {
		if obs, isObstacle, obsErr := l.offeredObstacle(ctx, rec.RunID); obsErr != nil {
			return node, rec, log, "", laneOutcome{err: obsErr}
		} else if isObstacle {
			log = formatObstacleReport(obs)
		}
	}
	artifactsCompleted := l.completedReadOnlyArtifacts(node, rec, log)
	if stage.Kind == "agent" && ((ClassifyAttempt(rec, log) == AttemptUnjudged && !artifactsCompleted) || rec.State == run.StatePaused) {
		resumed, resumedLog, stop, e := l.resumeAfterWall(ctx, node.LaneID, *node.RunRequest, l.lanePath(node.LaneID), rec, timing.TickID, l.cfg.Now(), result, watched)
		if e != nil || stop != "" {
			return node, rec, log, "", laneOutcome{err: e, stop: stop}
		}
		if resumed.State == run.StatePaused {
			// Another replacement (or an operator pause) interrupted the
			// continued segment. The group is still pending, not unjudged.
			return node, rec, log, "", laneOutcome{}
		}
		if resumed.RunID == "" || (ClassifyAttempt(resumed, resumedLog) == AttemptUnjudged && !l.completedReadOnlyArtifacts(node, resumed, resumedLog)) {
			if err = l.nodeOutcome(ctx, node, "unjudged"); err != nil {
				return node, rec, log, "", laneOutcome{err: err}
			}
			return node, rec, log, "unjudged", laneOutcome{}
		}
		rec, log = resumed, resumedLog
		artifactsCompleted = l.completedReadOnlyArtifacts(node, rec, log)
	}
	dir := RunDir(l.cfg.Root, rec.RunID)
	if err = os.MkdirAll(dir, 0755); err != nil {
		return node, rec, log, "", laneOutcome{err: err}
	}
	if err = os.WriteFile(filepath.Join(dir, "node-report.md"), []byte(log), 0644); err != nil {
		return node, rec, log, "", laneOutcome{err: err}
	}
	outcome := "passed"
	workFailure := false
	if stage.Kind == "command" {
		if rec.State != run.StateExited || rec.ExitCode == nil || (*rec.ExitCode != 0 && *rec.ExitCode != 1) {
			outcome = "fault"
		} else if *rec.ExitCode == 1 {
			outcome = "failed"
			workFailure = true
		}
	} else {
		class := ClassifyAttempt(rec, log)
		diagnostic, e := runOutputTail(dir)
		if e != nil {
			return node, rec, log, "", laneOutcome{err: e}
		}
		if fault := ReclassifyStoreFault(class, diagnostic); fault != class {
			// tillr-run's own store error is the store's fault, not the backend's.
			if e = l.saveInterruptedOutcome(ctx, rec); e != nil {
				return node, rec, log, "", laneOutcome{err: e}
			}
			class = fault
		}
		footer := reportFooter(log)
		if artifactsCompleted && !readableFooter(footer) {
			footer = "done"
		}
		switch {
		case class == AttemptInterrupted:
			updated, ok, e := l.parallelInterrupted(node, rec)
			if e != nil {
				return node, rec, log, "", laneOutcome{err: e}
			}
			if ok {
				return updated, rec, log, "workflow-node-interrupted", laneOutcome{}
			}
			outcome = "fault"
		case class == AttemptRefused:
			stop, e := l.holdAdapterRefusal(ctx, node.LaneID, *node.RunRequest, rec, log)
			if e == nil && stop == "" {
				e = l.markExamined(ctx, d)
			}
			return node, rec, log, "", laneOutcome{stop: stop, err: e}
		case class == AttemptInfrastructure:
			updated, ok, e := l.holdFailedParallelNode(ctx, node, rec, log, result)
			if e != nil {
				return node, rec, log, "", laneOutcome{err: e}
			}
			if ok {
				return updated, rec, log, "workflow-node-restart", laneOutcome{}
			}
			outcome = "fault"
		case !readableFooter(footer):
			// No footer, or one naming no ending, is no answer: this reader alone runs
			// again and its finished siblings are kept, without counting a normal exit
			// as an infrastructure failure.
			repeats, e := l.unreadReportRepeats(ctx, node, rec)
			if e != nil {
				return node, rec, log, "", laneOutcome{err: e}
			}
			if repeats {
				// The restart this reader already had left no report again: it ends
				// refused, without a replacement, and the collective settlement releases
				// the lane.
				outcome = "refused"
				detail := reportMissingDetail(stage.ID, rec.RunID)
				c := Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: rec.RunID, Worktree: target, BaseSHA: work.BaseSHA, HeadSHA: head, RefusalDetail: detail}
				if err = l.refuse(ctx, c, result, RefusalReportMissing); err != nil {
					return node, rec, log, "", laneOutcome{err: err}
				}
				break
			}
			updated, ok, e := l.restartUnreadParallelNode(node, rec, footer)
			if e != nil {
				return node, rec, log, "", laneOutcome{err: e}
			}
			if ok {
				return updated, rec, log, "workflow-node-restart", laneOutcome{}
			}
			outcome = "fault"
		case footer == "failed":
			outcome = "failed"
			workFailure = true
		case footer != "done":
			outcome = "blocked"
			if footer == "blocked" {
				if !l.nonLanding {
					if writer, _ := missingCandidateFinding(node, work.BaseSHA, head, "", log); writer >= 0 {
						outcome = missingCandidateOutcome
						break
					}
				}
				if err = l.reportedBlock(ctx, node, log); err != nil {
					return node, rec, log, "", laneOutcome{err: err}
				}
			}
		}
	}
	if outcome == "passed" {
		artifacts, e := checkNodeOutputs(l.cfg.Root, node)
		if e != nil {
			outcome = "failed"
			c := Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: rec.RunID, Worktree: target, BaseSHA: work.BaseSHA, HeadSHA: head, RefusalDetail: e.Error()}
			if err = l.refuse(ctx, c, result, RefusalNodeOutput); err != nil {
				return node, rec, log, "", laneOutcome{err: err}
			}
		} else if err = l.acceptNodeOutputs(ctx, node, artifacts); err != nil {
			return node, rec, log, "", laneOutcome{err: err}
		}
	}
	if workFailure {
		for _, edge := range d.Workflow.Edges {
			if edge.From == stage.ID && edge.WhenOutcome == "fail" {
				outcome = "handled-fail"
				break
			}
		}
	}
	if outcome != "passed" {
		if err = l.nodeOutcome(ctx, node, outcome); err != nil {
			return node, rec, log, "", laneOutcome{err: err}
		}
	}
	return node, rec, log, outcome, laneOutcome{}
}

func isParallelWriterDecision(d Decision) bool {
	if d.Workflow == nil || d.NodeIndex < 0 || d.NodeIndex >= len(d.Workflow.Stages) {
		return false
	}
	return workflow.HasConcurrentWriter(d.Workflow, d.Workflow.Stages[d.NodeIndex].ID)
}

func (l *Loop) nodeTarget(d Decision) string {
	if d.RunRequest != nil && strings.HasPrefix(d.RunRequest.WorkingDir, "nodes/") && !strings.Contains(d.RunRequest.WorkingDir, "..") {
		return filepath.Join(l.laneDirPath(d.LaneID), d.RunRequest.WorkingDir)
	}
	return l.laneTarget(d.LaneID)
}

func (l *Loop) nodeMetaDir(d Decision) string {
	if d.RunRequest != nil && strings.HasPrefix(d.RunRequest.WorkingDir, "nodes/") && !strings.Contains(d.RunRequest.WorkingDir, "..") {
		return filepath.Dir(l.nodeTarget(d))
	}
	return l.laneDirPath(d.LaneID)
}

func (l *Loop) pinNodeCommit(ctx context.Context, lane, itemID, nodeID, runID, sha string) error {
	repo := l.lanePinRepository(lane)
	if err := writeRunPin(ctx, l.git, repo, runID, sha, false); err != nil {
		return err
	}
	return writeNodePin(ctx, l.git, repo, itemID, nodeID, sha)
}

// parallelMemberKey marks a settlement context as one member of a parallel writer group.
type parallelMemberKey struct{}

// groupMemberContext returns ctx marked as one member's settlement (D-PWS1). While it is set,
// markExamined, advanceNode, and finishWorkflow are no-ops, so every early exit inside a member
// settles only that member. settleParallelWriters makes the group's single transition after the
// last member settles, with the unmarked context.
func groupMemberContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, parallelMemberKey{}, true)
}

// inParallelGroupMember reports whether ctx settles a member of a parallel writer group.
func inParallelGroupMember(ctx context.Context) bool {
	member, _ := ctx.Value(parallelMemberKey{}).(bool)
	return member
}

func (l *Loop) settleParallelWriters(ctx context.Context, work *pendingWork, result *LoopResult, timing *PassTiming, watched []string) laneOutcome {
	d := work.Decision
	if stagedBase := l.laneBase(d.LaneID); stagedBase != "" {
		copy := *work
		copy.BaseSHA = stagedBase
		work = &copy
	}
	nodes := parallelNodes(d)
	recs := make([]run.Record, len(nodes))
	logs := make([]string, len(nodes))
	var spend []run.Record

	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return laneOutcome{err: err}
	}
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		for i, node := range nodes {
			rec, e := terminalRecord(r, node.RunRequest.RunID)
			if e != nil {
				return e
			}
			if rec == nil {
				return fmt.Errorf("parallel writer %s has no terminal record", node.RunRequest.RunID)
			}
			recs[i] = *rec
			logs[i] = logTail(rec.ArtifactRefs)
		}
		rows, e := r.Query(`SELECT run_id FROM read_only_runs WHERE group_id=?`, d.RunRequest.ReadOnlyGroup)
		if e != nil {
			return e
		}
		var ids []string
		for rows.Next() {
			var id string
			if e = rows.Scan(&id); e != nil {
				rows.Close()
				return e
			}
			ids = append(ids, id)
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			return e
		}
		for _, id := range ids {
			rec, e := terminalRecord(r, id)
			if e != nil {
				return e
			}
			if rec != nil {
				spend = append(spend, *rec)
			}
		}
		return nil
	})
	s.Close()
	if err != nil {
		return laneOutcome{err: err}
	}
	for _, rec := range spend {
		if err = l.recordSettlementSpend(ctx, timing.TickID, work.LoopID, rec); err != nil {
			return laneOutcome{err: err}
		}
		l.countSettledSpend(result, rec, work.LoopID)
	}

	var firstErr error
	for i, node := range nodes {
		offered := false
		_, sErr := l.settleNode(groupMemberContext(ctx), node, recs[i], logs[i], work.BaseSHA, result, offered)
		if sErr != nil && firstErr == nil {
			firstErr = sErr
		}
	}
	if firstErr != nil {
		return laneOutcome{err: firstErr}
	}

	outcomes := make([]string, len(nodes))
	if err := l.readStore(ctx, func(r *store.Reader) error {
		for i, node := range nodes {
			if err := r.QueryRow(`SELECT outcome FROM node_runs WHERE run_id=?`, node.RunRequest.RunID).Scan(&outcomes[i]); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return laneOutcome{err: err}
	}
	allPassed := true
	for i, node := range nodes {
		if outcomes[i] != "passed" {
			allPassed = false
		}
		if i == 0 {
			// The primary's ending and run release belong to the group transition below.
			continue
		}
		// Each sibling records its own ending when it passed or handled its failure, as on
		// base, and releases its run either way. The group owns the lane lease, not these.
		if outcomes[i] == "passed" || outcomes[i] == "handled-fail" {
			if err := l.recordParallelMemberEnding(ctx, node); err != nil {
				return laneOutcome{err: err}
			}
		} else if err := l.releaseMemberRun(ctx, node); err != nil {
			return laneOutcome{err: err}
		}
	}
	if !allPassed {
		return laneOutcome{err: l.markExamined(ctx, d)}
	}

	next, err := l.nextWorkflowNode(ctx, d)
	if err != nil {
		return laneOutcome{err: err}
	}
	if next >= 0 {
		return laneOutcome{err: l.advanceNode(ctx, d, work.BaseSHA, filepath.Join(RunDir(l.cfg.Root, d.RunRequest.RunID), "node-report.md"))}
	}
	primaryTarget := l.laneTarget(d.LaneID)
	head, err := l.revParse(ctx, primaryTarget, "HEAD")
	if err != nil {
		return laneOutcome{err: err}
	}
	_, err = l.finishWorkflow(ctx, d, recs[0], work.BaseSHA, head, result)
	return laneOutcome{err: err}
}

func isCompetitionEntrantStage(stage WorkflowStage) bool {
	return stage.CopiesOf != "" || hasBundleOutput(&stage)
}
