package drain

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/flowgraph"
	"github.com/mschulkind-oss/tillr-drain/internal/gateland"
	internalplanner "github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-drain/internal/stagelaunch"
	"github.com/mschulkind-oss/tillr-drain/internal/ticketbridge"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

type stageableRun struct {
	itemID string
	runID  string
	work   *pendingWork
}

func workStageLaunchEligibility(work *pendingWork) stagelaunch.Eligibility {
	if work == nil {
		return stagelaunch.Eligibility{}
	}
	runID := ""
	if work.Decision.RunRequest != nil {
		runID = work.Decision.RunRequest.RunID
	}
	return stagelaunch.Eligibility{
		Done:         work.Done,
		Ready:        work.Ready,
		Staged:       work.Staged,
		HasCandidate: work.Candidate != nil,
		Examining:    work.Examining,
		HasExaminer:  work.Examiner != nil,
		LaneReleased: work.LaneReleased,
		RunID:        runID,
		IsDispatch:   isDispatch(work.Decision),
	}
}

func decisionRunIDs(d Decision) []string {
	nodes := parallelNodes(d)
	ids := make([]string, 0, len(nodes))
	for _, node := range nodes {
		if node.RunRequest != nil && node.RunRequest.RunID != "" {
			ids = append(ids, node.RunRequest.RunID)
		}
	}
	return ids
}

// decisionRunRecordsExist reports whether every node in parallelNodes(d)
// already has a runs row. A restarted parallel group keeps already-finished
// nodes[0] as d.RunRequest.RunID while assigning -restart IDs to interrupted
// sibling readers; as long as any sibling lacks a runs row, the group still
// needs to stage and launch.
func decisionRunRecordsExist(r *store.Reader, d Decision) (bool, error) {
	ids := decisionRunIDs(d)
	if len(ids) == 0 {
		return false, nil
	}
	for _, id := range ids {
		exists, err := stagelaunch.RunRecordExists(r, id)
		if err != nil {
			return false, err
		}
		if !exists {
			return false, nil
		}
	}
	return true, nil
}

func decisionAllIn(d Decision, set map[string]bool) bool {
	ids := decisionRunIDs(d)
	if len(ids) == 0 {
		return false
	}
	for _, id := range ids {
		if !set[id] {
			return false
		}
	}
	return true
}

func (l *Loop) decisionAlreadyLaunched(d Decision) bool {
	return decisionAllIn(d, l.stageLaunch.LaunchedRuns)
}

func (l *Loop) markDecisionLaunched(d Decision) {
	for _, id := range decisionRunIDs(d) {
		l.stageLaunch.MarkLaunched(id)
	}
}

func isWorkStageEligible(work *pendingWork) bool {
	return stagelaunch.IsStageEligible(workStageLaunchEligibility(work))
}

func (l *Loop) signalStageWake() {
	l.mu.Lock()
	ch := l.stageLaunch.Stage.Wake
	l.mu.Unlock()
	gateland.SignalWake(ch)
}

func (l *Loop) isStageCoordinatorActive() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.stageLaunch.Stage.Active
}

func (l *Loop) queueStageHandoff(runID string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.stageLaunch.Stage.Active {
		return false
	}
	l.scale.probeToStage.enqueue(runID)
	return true
}

// startStageCoordinator runs Step 1 (worktree staging) outside the scheduling
// pass, woken by run.assigned / resync relay notifications and reconciled on
// StorePollInterval (15s default) when notifications are absent or disabled.
func (l *Loop) startStageCoordinator(ctx context.Context, result *LoopResult) func() {
	coordCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})

	l.mu.Lock()
	l.stageLaunch.Ensure()
	l.stageLaunch.Stage.Active = true
	l.mu.Unlock()

	go func() {
		defer close(done)
		defer func() {
			l.mu.Lock()
			l.stageLaunch.Stage.Active = false
			l.scale.probeToStage = nil
			l.mu.Unlock()
		}()
		l.runStageCoordinator(coordCtx, result)
	}()

	return func() {
		cancel()
		<-done
		l.stageLaunch.StageWG.Wait()
	}
}

func (l *Loop) runStageCoordinator(ctx context.Context, result *LoopResult) {
	wait := l.cfg.StorePollInterval
	if wait <= 0 {
		wait = DefaultFallbackPollInterval
	}
	gateland.RunLoopWithSource(ctx, wait, l.coordinatorFallbackTimer(l.stageLaunch.Stage.Timer), func() <-chan struct{} {
		l.mu.Lock()
		ch := l.stageLaunch.Stage.Wake
		l.mu.Unlock()
		return ch
	}, func(fromFallback bool) {
		if l.idleFallbackUnchanged(ctx, false) {
			return
		}
		l.scanAndStage(ctx, result)
	}, func(fromFallback bool) bool {
		return !l.idleFallbackUnchanged(ctx, false)
	})
}

func (l *Loop) scanAndStage(ctx context.Context, result *LoopResult) {
	for {
		if ctx.Err() != nil || l.ownerMigrationItem != "" || l.isRestartReplaced() {
			return
		}
		if stopped, err := l.stopRequested(ctx); stopped || err != nil {
			return
		}
		l.mu.Lock()
		genBefore := l.stageLaunch.StageGen
		handoffs := maps.Clone(l.scale.probeToStage)
		l.mu.Unlock()

		candidates, err := l.findStageableRuns(ctx)
		if err != nil {
			return
		}
		l.mu.Lock()
		if ctx.Err() != nil {
			l.mu.Unlock()
			return
		}
		// If a runCoordinatedStage goroutine finished while findStageableRuns
		// was reading the store, its drain.staged or cancelStaging commit may
		// postdate that ReadTx snapshot. Re-scan with a fresh snapshot rather
		// than launching a duplicate stage for the same run.
		if l.stageLaunch.StageGen != genBefore {
			l.mu.Unlock()
			continue
		}
		l.stageLaunch.Ensure()
		for _, c := range candidates {
			if l.stageLaunch.HasRun(c.runID) || l.decisionAlreadyLaunched(c.work.Decision) || l.active[c.runID] || l.activeBrackets[c.runID] {
				continue
			}
			l.stageLaunch.Stage.MarkStart(c.itemID, c.runID)
			l.stageLaunch.MarkOffered(c.itemID)
			l.stageLaunch.StageWG.Add(1)
			go l.runCoordinatedStage(ctx, c.itemID, c.runID, c.work, result)
		}
		l.scale.probeToStage.scanned(handoffs)
		l.mu.Unlock()
		return
	}
}

func (l *Loop) findStageableRuns(ctx context.Context) ([]stageableRun, error) {
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return nil, err
	}
	defer s.Close()

	var found []stageableRun
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		works, err := readPending(r)
		if err != nil {
			return err
		}
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		l.mu.Lock()
		skip := make(map[string]bool, l.stageLaunch.RunCount()+len(l.active)+len(l.activeBrackets))
		for id := range l.stageLaunch.Stage.Runs {
			skip[id] = true
		}
		for id := range l.stageLaunch.Launch.Runs {
			skip[id] = true
		}
		for id := range l.active {
			skip[id] = true
		}
		for id := range l.activeBrackets {
			skip[id] = true
		}
		launched := maps.Clone(l.stageLaunch.LaunchedRuns)
		l.mu.Unlock()

		for itemID, work := range works {
			if _, faulted := faults[itemID]; faulted {
				continue
			}
			if !isWorkStageEligible(work) {
				continue
			}
			runID := work.Decision.RunRequest.RunID
			if skip[runID] || decisionAllIn(work.Decision, launched) {
				continue
			}
			paused, err := pausedPendingWork(r, work)
			if err != nil {
				return err
			}
			if paused {
				continue
			}
			exists, err := decisionRunRecordsExist(r, work.Decision)
			if err != nil {
				return err
			}
			if exists {
				continue
			}
			found = append(found, stageableRun{itemID: itemID, runID: runID, work: work})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(found, func(i, j int) bool {
		if found[i].itemID != found[j].itemID {
			return found[i].itemID < found[j].itemID
		}
		return found[i].runID < found[j].runID
	})
	return found, nil
}

func (l *Loop) runCoordinatedStage(ctx context.Context, itemID, runID string, work *pendingWork, result *LoopResult) {
	defer l.stageLaunch.StageWG.Done()
	defer func() {
		l.mu.Lock()
		l.stageLaunch.Stage.MarkDone(itemID, runID)
		l.stageLaunch.StageGen++
		l.mu.Unlock()
		l.signalPassWake()
	}()

	stageCtx, startHandoff := l.beginStartHandoff(ctx, work.Decision)
	stageTimeoutCtx, cancelStage := context.WithTimeout(stageCtx, 5*time.Minute)
	ready, cancelled, err := l.stageAssignedRun(stageTimeoutCtx, work.Decision, work.BaseSHA, l.cfg.Now().UTC(), result)
	cancelStage()
	if ready != nil {
		startHandoff.setDecision(*ready)
	}
	finishStartHandoff(stageCtx)
	if err != nil {
		l.cancelDecisionProbes(work.Decision)
		l.reportStageLaunchError(ctx, work.Decision, err)
		return
	}
	if cancelled || ready == nil {
		l.cancelDecisionProbes(work.Decision)
		return
	}
	l.mu.Lock()
	if l.stageLaunch.Launch.Active && !l.stageLaunch.Launch.Runs[runID] && !l.decisionAlreadyLaunched(*ready) {
		l.scale.probeToLaunch.enqueue(runID)
	}
	l.mu.Unlock()
	l.signalLaunchWake()
}

// stageAssignedRun performs Step 1 for one assigned run: acquires the
// worktree's non-blocking stage lock, prepares the checkout and parallel nodes
// without holding the scheduling lock or restartMechanical, renders the
// run.request file, and commits drain.staged guarded by unlaunched/unstaged.
func (l *Loop) stageAssignedRun(ctx context.Context, d Decision, base string, at time.Time, result *LoopResult) (*Decision, bool, error) {
	if l.cfg.LaneRoot == "" {
		return nil, false, Usagef("stageAssignedRun requires LaneRoot")
	}
	unlockLock, acquired, lockErr := stagelaunch.AcquireStageLock(l.lanePath(d.LaneID))
	if lockErr != nil {
		if store.IsBusy(lockErr) {
			return nil, false, lockErr
		}
		if !stoppedByOperator(ctx, lockErr) && ctx.Err() == nil && !isStoreReadFailure(lockErr) && l.cfg.Store != "" {
			holdErr := l.holdStageFailed(ctx, d, "stage lock", lockErr)
			if retractErr := l.cancelStagingIfNotReplaced(ctx, d); retractErr != nil {
				return nil, false, errors.Join(holdErr, fmt.Errorf("cancel staging: %w", retractErr))
			}
			if holdErr != nil {
				return nil, false, holdErr
			}
			return nil, true, nil
		}
		return nil, false, lockErr
	}
	if !acquired {
		// Another worker/process holds <worktree>.stage.lock; let it finish
		// without retracting the assignment.
		return nil, false, nil
	}
	defer unlockLock()

	end := l.beginLaneStaging(d.LaneID)
	defer end()

	endStop1 := timeHandoffPhase(ctx, "check_stop_requested")
	stopErr := l.checkStopRequested(ctx)
	endStop1()
	if stopErr != nil {
		if !l.isRestartReplaced() {
			if retractErr := l.cancelStaging(context.WithoutCancel(ctx), d); retractErr != nil {
				return nil, false, errors.Join(stopErr, fmt.Errorf("cancel staging: %w", retractErr))
			}
		}
		return nil, false, stopErr
	}

	l.mu.Lock()
	l.laneRefusedNow = false
	l.mu.Unlock()

	staged, refused, err := l.prepareClaimedStage(ctx, &d, &base, result)
	if refused {
		return nil, false, err
	}
	if err != nil {
		if l.isRestartReplaced() {
			return nil, false, errRestartPending
		}
		if store.IsBusy(err) {
			return nil, false, err
		}
		if !stoppedByOperator(ctx, err) && ctx.Err() == nil && !isStoreReadFailure(err) && l.cfg.Store != "" {
			holdErr := l.holdStageFailed(ctx, d, "stage", err)
			if retractErr := l.cancelStagingIfNotReplaced(ctx, d); retractErr != nil {
				return nil, false, errors.Join(holdErr, fmt.Errorf("cancel staging: %w", retractErr))
			}
			if holdErr != nil {
				return nil, false, holdErr
			}
			return nil, true, nil
		}
		if retractErr := l.cancelStagingIfNotReplaced(ctx, d); retractErr != nil {
			err = errors.Join(err, fmt.Errorf("cancel staging: %w", retractErr))
		}
		return nil, false, err
	}
	if len(staged) == 0 {
		if retractErr := l.cancelStagingIfNotReplaced(ctx, d); retractErr != nil {
			return nil, false, fmt.Errorf("cancel staging: %w", retractErr)
		}
		return nil, true, nil
	}

	endParallel := timeHandoffPhase(ctx, "stage_parallel")
	ready, err := l.stageParallel(ctx, staged[0], base)
	endParallel()
	if err != nil {
		if l.isRestartReplaced() {
			return nil, false, errRestartPending
		}
		if store.IsBusy(err) {
			return nil, false, err
		}
		if stoppedByOperator(ctx, err) || ctx.Err() != nil {
			if retractErr := l.cancelStagingIfNotReplaced(ctx, d); retractErr != nil {
				err = errors.Join(err, fmt.Errorf("cancel staging: %w", retractErr))
			}
			return nil, false, err
		}
		holdErr := l.holdStageFailed(ctx, d, "stage parallel", err)
		if retractErr := l.cancelStagingIfNotReplaced(ctx, d); retractErr != nil {
			return nil, false, errors.Join(holdErr, fmt.Errorf("cancel staging: %w", retractErr))
		}
		if holdErr != nil {
			return nil, false, holdErr
		}
		return nil, true, nil
	}

	endRender := timeHandoffPhase(ctx, "render_staged_request")
	requestPath, reqErr := l.renderStagedRequest(ready, at)
	endRender()
	if reqErr != nil {
		if l.isRestartReplaced() {
			return nil, false, errRestartPending
		}
		if store.IsBusy(reqErr) {
			return nil, false, reqErr
		}
		holdErr := l.holdStageFailed(ctx, d, "render run request", reqErr)
		if retractErr := l.cancelStagingIfNotReplaced(ctx, d); retractErr != nil {
			return nil, false, errors.Join(holdErr, fmt.Errorf("cancel staging: %w", retractErr))
		}
		if holdErr != nil {
			return nil, false, holdErr
		}
		return nil, true, nil
	}

	endStop2 := timeHandoffPhase(ctx, "check_stop_requested")
	stopErr = l.checkStopRequested(ctx)
	endStop2()
	if stopErr != nil {
		if retractErr := l.cancelStagingIfNotReplaced(ctx, d); retractErr != nil {
			return nil, false, errors.Join(stopErr, fmt.Errorf("cancel staging: %w", retractErr))
		}
		return nil, false, stopErr
	}
	if l.isRestartReplaced() {
		return nil, false, errRestartPending
	}
	if pending, err := l.runDispatchHeld(ctx); err != nil {
		return nil, false, err
	} else if pending {
		return nil, false, errRestartPending
	}

	if ready.BreakerRetryRunID != "" && ready.BlockConflict == nil && ready.BreakerBinding.BaseSHA != "" {
		base = ready.BreakerBinding.BaseSHA
	}

	committed, err := l.recordDispatchStaged(ctx, ready, base, requestPath, at)
	if err != nil {
		if errors.Is(err, errRestartPending) || stoppedByOperator(ctx, err) || ctx.Err() != nil || isStoreReadFailure(err) || store.IsBusy(err) || l.cfg.Store == "" {
			return nil, false, err
		}
		holdErr := l.holdStageFailed(ctx, ready, "record staged", err)
		if retractErr := l.cancelStagingIfNotReplaced(ctx, ready); retractErr != nil {
			return nil, false, errors.Join(holdErr, fmt.Errorf("cancel staging: %w", retractErr))
		}
		if holdErr != nil {
			return nil, false, holdErr
		}
		return nil, true, nil
	}
	if !committed {
		return nil, false, nil
	}
	return &ready, false, nil
}

func (l *Loop) cancelStagingIfNotReplaced(ctx context.Context, d Decision) error {
	return l.retractStagingClaim(context.WithoutCancel(ctx), d, true)
}

// setRequestBrief sets or replaces --brief on an adapter argv, inserting before
// any "--" harness-arguments separator so the adapter (not the harness) reads it.
func setRequestBrief(command []string, briefPath string) []string {
	if len(command) == 0 || briefPath == "" {
		return command
	}
	if abs, err := filepath.Abs(briefPath); err == nil {
		briefPath = abs
	}
	argv := make([]string, 0, len(command)+2)
	argv = append(argv, command[0])
	dashDash := -1
	for i := 1; i < len(command); i++ {
		if command[i] == "--" {
			dashDash = i
			break
		}
		if command[i] == "--brief" && i+1 < len(command) {
			i++
			continue
		}
		if strings.HasPrefix(command[i], "--brief=") {
			continue
		}
		argv = append(argv, command[i])
	}
	argv = append(argv, "--brief", briefPath)
	if dashDash >= 0 {
		argv = append(argv, command[dashDash:]...)
	}
	return argv
}

func pinRequestBriefToLane(req *run.Request, laneDir string) {
	if req == nil || req.Backend == "command" || laneDir == "" {
		return
	}
	req.Command = setRequestBrief(req.Command, filepath.Join(laneDir, BriefFile))
}

// ensureRequestBrief ensures a non-command request carries an absolute --brief
// path rooted at the item's lane directory (or node directory), replacing any
// relative --brief path that would break when worktree is a symlink to a warm
// pool slot.
func ensureRequestBrief(laneRoot string, req *run.Request) {
	if req == nil || req.Backend == "command" || len(req.Command) == 0 || laneRoot == "" {
		return
	}
	absLaneRoot := laneRoot
	if abs, err := filepath.Abs(laneRoot); err == nil {
		absLaneRoot = abs
	}
	laneID := req.LaneID
	if laneID == "" {
		laneID = "lane_" + req.RunID
	}
	laneDir := filepath.Join(absLaneRoot, laneID)
	workDir := filepath.Join(laneDir, req.WorkingDir)
	artifactDir := laneDir
	if strings.HasPrefix(req.WorkingDir, "nodes/") {
		artifactDir = filepath.Dir(workDir)
	} else if req.ReadOnlyGroup != "" {
		artifactDir = run.NodeDir(laneDir, req.RunID)
	}
	for i := 1; i < len(req.Command); i++ {
		arg := req.Command[i]
		if arg == "--" {
			break
		}
		var brief string
		switch {
		case arg == "--brief" && i+1 < len(req.Command):
			brief = req.Command[i+1]
		case strings.HasPrefix(arg, "--brief="):
			brief = strings.TrimPrefix(arg, "--brief=")
		default:
			continue
		}
		if brief == "" {
			continue
		}
		if filepath.IsAbs(brief) {
			return
		}
		req.Command = setRequestBrief(req.Command, filepath.Join(workDir, brief))
		return
	}
	req.Command = setRequestBrief(req.Command, filepath.Join(artifactDir, BriefFile))
}

func (l *Loop) renderStagedRequest(d Decision, at time.Time) (string, error) {
	if l.cfg.LaneRoot == "" || d.RunRequest == nil || d.RunRequest.RunID == "" || d.RunRequest.Backend == "" || len(d.RunRequest.Command) == 0 {
		return "", nil
	}
	req := *d.RunRequest
	stampDecisionRequest(d, &req)
	ensureRequestBrief(l.cfg.LaneRoot, &req)
	env, err := requestEnvelope(Decision{ItemID: d.ItemID, RunRequest: &req}, at.UTC())
	if err != nil {
		return "", err
	}
	body, err := record.Encode(env)
	if err != nil {
		return "", Internalf("encoding the run.request record: %v", err)
	}
	requests := filepath.Join(l.cfg.LaneRoot, ".requests")
	if err := os.MkdirAll(requests, 0o755); err != nil {
		return "", Externalf("creating the request directory %s: %v", requests, err)
	}
	input := filepath.Join(requests, req.RunID+".request.json")
	if err := writeFileAtomic(input, body, 0o644); err != nil {
		return "", Externalf("writing %s: %v", input, err)
	}
	return input, nil
}

func (l *Loop) stagedNodeSessionBindings(d Decision, at time.Time) ([]flowgraph.NodeSessionBinding, error) {
	var bindings []flowgraph.NodeSessionBinding
	for _, node := range parallelNodes(d) {
		nodeID, seat, ok := nodeSessionDecisionIdentity(&node)
		if !ok || node.RunRequest == nil || node.ItemID == "" || node.RunRequest.Backend == "command" {
			continue
		}
		metaDir := l.nodeMetaDir(node)
		sessionID, err := ReadSessionID(metaDir)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("reading staged node session %s: %w", node.RunRequest.RunID, err)
		}
		if sessionID == "" {
			// A successful staging adapter may be responsible for no session file,
			// notably command or fixture stagers. Bind node continuity only when
			// staging actually published a session handle.
			continue
		}
		bindings = append(bindings, flowgraph.NodeSessionBinding{
			ItemID: node.ItemID, NodeID: nodeID, Seat: seat,
			Backend: node.RunRequest.Backend, Route: node.RunRequest.Route(), SessionID: sessionID,
			LastRunID: node.RunRequest.RunID, TranscriptLocator: filepath.Join(metaDir, node.RunRequest.RunID+".log"),
			UpdatedAt: at.UTC().UnixMilli(),
		})
	}
	return bindings, nil
}

// recordDispatchStaged commits drain.staged in one short WriteTx guarded by
// run_id still being unstaged and unlaunched. Post-commit, store.WriteTx
// publishes run.staged on the notification relay.
func (l *Loop) recordDispatchStaged(ctx context.Context, d Decision, base, requestPath string, at time.Time) (bool, error) {
	if l.cfg.Store == "" || d.RunRequest == nil || d.RunRequest.RunID == "" {
		return true, nil
	}
	if l.isRestartReplaced() {
		return false, errRestartPending
	}
	// Opening the store and reading staged session bindings happen before the barrier; each
	// WriteTx attempt below is the only work admitted under restartMechanical (D-SN2).
	s, err := store.Open(ctx, l.cfg.Store, true, l.sessionOptions...)
	if err != nil {
		return false, err
	}
	defer s.Close()

	bindings, err := l.stagedNodeSessionBindings(d, at)
	if err != nil {
		return false, err
	}
	retryDelays := []time.Duration{100 * time.Millisecond, 250 * time.Millisecond}
	for attempt := 0; ; attempt++ {
		committed := false
		err = l.withRestartCommit(ctx, func(txCtx context.Context) error {
			return s.WriteTx(txCtx, func(tx *store.Tx) error {
				works, err := readPending(tx.Reader())
				if err != nil {
					return err
				}
				work := works[d.ItemID]
				if !isWorkStageEligible(work) || work.Decision.RunRequest.RunID != d.RunRequest.RunID {
					return nil
				}
				faults, err := ReadItemFaults(tx.Reader())
				if err != nil {
					return err
				}
				if _, faulted := faults[d.ItemID]; faulted {
					return nil
				}
				exists, err := decisionRunRecordsExist(tx.Reader(), d)
				if err != nil {
					return err
				}
				if exists {
					return nil
				}
				if d.BreakerRetryRunID != "" {
					reason, err := internalplanner.CheckBreakerRetry(tx.Reader(), d.ItemID, d.BreakerRetryRunID, d.BreakerBinding)
					if err != nil {
						return err
					}
					if reason != "" {
						return retractClaim(tx, d, at, true)
					}
					spend := internalplanner.BreakerRetrySpent{MechanicRunID: d.BreakerRetryRunID, RetryRunID: d.RunRequest.RunID}
					if err := appendEffectOn(tx, internalplanner.BreakerRetrySpentKind, "item", d.ItemID, spend, at.UTC()); err != nil {
						return err
					}
				}
				payload := dispatchStaged{
					RunID:        d.RunRequest.RunID,
					ItemID:       d.ItemID,
					LaneID:       d.LaneID,
					WorktreePath: l.laneTarget(d.LaneID),
					BaseSHA:      base,
					RequestPath:  requestPath,
					Decision:     d,
				}
				if err := appendEffect(tx, dispatchStagedKind, d.RunRequest.RunID, payload, at.UTC()); err != nil {
					return err
				}
				if err := ticketbridge.EnqueueInProgress(tx, l.cfg.Root, d.ItemID, at); err != nil {
					return err
				}
				for _, binding := range bindings {
					if err := flowgraph.WriteNodeSession(tx, binding); err != nil {
						return err
					}
				}
				committed = true
				return nil
			})
		})
		if err == nil || !store.IsBusy(err) || ctx.Err() != nil || attempt >= len(retryDelays) {
			return committed, err
		}
		if !waitFor(ctx, retryDelays[attempt]) {
			return false, ctx.Err()
		}
	}
}

// stageAndLaunchClaimed runs Step 1 (stageAssignedRun) followed by Step 2
// (launchStagedRun) for an already recorded assignment. Live loops run the two
// steps in their own coordinators (start_stage.go and start_coordinator.go);
// this helper composes them for direct unit tests.
func (l *Loop) stageAndLaunchClaimed(ctx context.Context, d Decision, base string, at time.Time, result *LoopResult) error {
	ready, _, err := l.stageAssignedRun(ctx, d, base, at, result)
	if err != nil || ready == nil {
		return err
	}
	return l.launchStagedRun(ctx, *ready, at, nil, result)
}

// stageInlineWithoutOwningPass gives a multi-item inline pass the same ownership
// boundary as the stage coordinator: claiming the stage is serial, while the
// potentially slow filesystem work is not. A completion merges the dispatch count
// and reports any failure on the pass that next owns the queue.
func (l *Loop) stageInlineWithoutOwningPass(ctx context.Context, d Decision, base string, at time.Time, watch *laneWatch) {
	l.mu.Lock()
	l.stageLaunch.Ensure()
	l.stageLaunch.Stage.MarkStart(d.ItemID, d.RunRequest.RunID)
	l.stageLaunch.MarkOffered(d.ItemID)
	l.mu.Unlock()
	l.workers.Add(1)
	go func() {
		defer l.workers.Done()
		local := &LoopResult{}
		cancelled, err := l.stageAndLaunchInline(ctx, d, base, at, watch, local)
		if err != nil || cancelled {
			l.cancelDecisionProbes(d)
		}
		if err != nil && !stoppedByOperator(ctx, err) && ctx.Err() == nil &&
			!errors.Is(err, errRestartPending) && !isStoreReadFailure(err) &&
			!isStoreBusyError(err) && !isStoreSchemaNewerError(err) {
			if holdErr := l.holdStageFailed(context.WithoutCancel(ctx), d, "stage", err); holdErr == nil {
				_ = l.cancelStagingIfNotReplaced(context.WithoutCancel(ctx), d)
				err = nil
			} else {
				err = holdErr
			}
		}
		l.mu.Lock()
		l.stageLaunch.Stage.MarkDone(d.ItemID, d.RunRequest.RunID)
		l.mu.Unlock()
		l.sendCompletion(context.WithoutCancel(ctx), runCompletion{
			itemID:  d.ItemID,
			step:    "start",
			outcome: laneOutcome{err: err},
			result:  local,
		})
		l.signalPassWake()
	}()
}

// stageAndLaunchInline runs Step 1 and Step 2 when a caller invokes pass()
// directly without starting Loop.Run's outside-pass coordinators.
func (l *Loop) stageAndLaunchInline(ctx context.Context, d Decision, base string, at time.Time, watch *laneWatch, result *LoopResult) (bool, error) {
	startCtx, startHandoff := l.beginStartHandoff(ctx, d)
	ready, cancelled, err := l.stageAssignedRun(startCtx, d, base, at, result)
	if errors.Is(err, errRestartPending) {
		finishStartHandoff(startCtx)
		return false, nil
	}
	if err != nil || ready == nil {
		finishStartHandoff(startCtx)
		return cancelled, err
	}
	startHandoff.setDecision(*ready)
	if err := l.launchStagedRun(withStartHandoff(ctx, startHandoff), *ready, at, watch, result); err != nil {
		finishStartHandoff(startCtx)
		if errors.Is(err, errRestartPending) {
			return false, nil
		}
		if !stoppedByOperator(ctx, err) && ctx.Err() == nil && !isStoreReadFailure(err) && !store.IsBusy(err) && l.cfg.Store != "" {
			holdErr := l.holdStageFailed(ctx, *ready, "launch", err)
			if retractErr := l.cancelStagingIfNotReplaced(ctx, *ready); retractErr != nil {
				return false, errors.Join(holdErr, fmt.Errorf("cancel staging: %w", retractErr))
			}
			if holdErr != nil {
				return false, holdErr
			}
			return true, nil
		}
		return false, err
	}
	return false, nil
}

// Sample epochs before the store: if a sibling starts or finishes in between,
// the run's boundary drops it rather than attributing those writes to this run.
func (l *Loop) watchClaimedSiblings(ctx context.Context, target string) (*laneWatch, error) {
	watch := &laneWatch{epochs: l.idleLaneEpochs()}
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		busy, err := readLanes(r, l.cfg.Now())
		if err != nil {
			return err
		}
		works, err := readPending(r)
		if err != nil {
			return err
		}
		for _, work := range works {
			if !work.Done && !work.LaneReleased {
				busy[work.Decision.LaneID] = true
			}
		}
		for _, lane := range l.cfg.Lanes {
			if _, idle := watch.epochs[lane]; !idle || lane == target || busy[lane] {
				continue
			}
			if l.hasLaneCondition(lane, "") {
				if _, err := os.Stat(l.lanePath(lane)); os.IsNotExist(err) {
					continue
				}
			}
			watch.lanes = append(watch.lanes, lane)
		}
		return nil
	})
	return watch, err
}
