package drain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// WorkerSession records the lane and harness handle a refused worker left. Each
// returned turn has a new run id, so its ending remains a separate chain record.
type WorkerSession struct {
	RunID       string    `json:"run_id,omitempty"`
	SessionID   string    `json:"session_id"`
	LaneDir     string    `json:"lane_dir"`
	LaneID      string    `json:"lane_id"`
	BaseSHA     string    `json:"base_sha"`
	HeadSHA     string    `json:"head_sha,omitempty"`
	Backend     string    `json:"backend"`
	Route       string    `json:"route,omitempty"`
	Workflow    *Workflow `json:"workflow,omitempty"`
	NodeIndex   int       `json:"node_index,omitempty"`
	NodeBaseSHA string    `json:"node_base_sha,omitempty"`
	Attempt     int       `json:"attempt,omitempty"`
}

// verifyBuildReturn reports whether an ending sends the item to its build step on the
// candidate a verifier read: a verify-not-done whose findings did not say the plan was wrong.
func verifyBuildReturn(e *ReturnedEnding) bool {
	return e != nil && e.Cause == RefusalVerifyNotDone && !e.Replan && e.WorkerSession != nil && e.WorkerSession.Workflow != nil
}

func verifyNoVerdictReturn(e *ReturnedEnding) bool {
	return e != nil && e.Cause == RefusalVerifyNoVerdict && e.WorkerSession != nil && e.WorkerSession.Workflow != nil
}

// gateBuildReturn reports whether a gate refusal carries a candidate commit that a fresh
// build run can stage on when the worker's session cannot be resumed.
func gateBuildReturn(e *ReturnedEnding) bool {
	return e != nil && e.Cause == RefusalGate && e.WorkerSession != nil && e.WorkerSession.BaseSHA != "" && e.WorkerSession.HeadSHA != ""
}

// conflictBuildReturn reports whether a squash-conflict ending sends the item to its
// build stage for in-place conflict repair on the current trunk (D-TCC2). A second
// identical conflict sets Restart and restarts from plan instead (D-JL12).
func conflictBuildReturn(e *ReturnedEnding) bool {
	return e != nil && e.Cause == RefusalConflict && !e.Restart
}

func workerSessionReason(s *WorkerSession, req *run.Request) string {
	if s == nil || s.SessionID == "" {
		return "no-worker-session"
	}
	id, err := ReadSessionID(s.LaneDir)
	if err != nil || id != s.SessionID {
		return ReasonSessionLost
	}
	if s.Backend != req.Backend || s.Route != req.Route() {
		return "seat-changed"
	}
	if len(req.Command) > 0 {
		body, err := os.ReadFile(filepath.Join(filepath.Dir(req.Command[0]), "pause-kind"))
		if err == nil {
			switch strings.TrimSpace(string(body)) {
			case run.PauseAtGap, run.PauseWhereItStands:
				return "resumed-worker"
			}
		}
		return "cannot-resume"
	}
	return "cannot-resume"
}

func objectorSessionReason(c item.Conflict, req *run.Request) string {
	if c.ObjectorSessionID == "" {
		return "no-worker-session"
	}
	if req == nil || c.ObjectorBackend != req.Backend || c.ObjectorRoute != req.Route() {
		return "seat-changed"
	}
	if len(req.Command) > 0 {
		body, err := os.ReadFile(filepath.Join(filepath.Dir(req.Command[0]), "pause-kind"))
		if err == nil {
			switch strings.TrimSpace(string(body)) {
			case run.PauseAtGap, run.PauseWhereItStands:
				return "resumed-worker"
			}
		}
		return "cannot-resume"
	}
	return "cannot-resume"
}

// captureWorkerSession snapshots a worker while its lane still belongs to the run.
func (l *Loop) captureWorkerSession(ctx context.Context, c Candidate) (*WorkerSession, error) {
	return l.captureSession(ctx, c, false)
}

// capturePlanSession snapshots a planner or classifier session while its lane still belongs to the run.
func (l *Loop) capturePlanSession(ctx context.Context, c Candidate) (*WorkerSession, error) {
	return l.captureSession(ctx, c, true)
}

// readStartedWorkForRun finds the latest drain.started event for runID, whether
// runID was the primary dispatch (object_id = runID) or a parallel sibling
// recorded under decision.parallel of the primary dispatch.
func readStartedWorkForRun(r *store.Reader, runID string) (int64, Decision, pendingWork, bool, error) {
	if runID == "" {
		return 0, Decision{}, pendingWork{}, false, nil
	}
	var seq int64
	var raw []byte
	err := r.QueryRow(`SELECT seq, payload FROM events WHERE kind=? AND object_type='run' AND object_id=? ORDER BY seq DESC LIMIT 1`, dispatchStartedKind, runID).Scan(&seq, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		err = r.QueryRow(`SELECT seq, payload FROM events WHERE kind=? AND object_type='run' AND json_type(payload, '$.decision.parallel')='array' AND EXISTS (SELECT 1 FROM json_each(payload, '$.decision.parallel') WHERE json_extract(value, '$.run_request.run_id')=?) ORDER BY seq DESC LIMIT 1`, dispatchStartedKind, runID).Scan(&seq, &raw)
	}
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, Decision{}, pendingWork{}, false, nil
		}
		return 0, Decision{}, pendingWork{}, false, err
	}
	var w pendingWork
	if err := json.Unmarshal(raw, &w); err != nil {
		return 0, Decision{}, pendingWork{}, false, err
	}
	if w.Decision.RunRequest != nil && w.Decision.RunRequest.RunID == runID {
		return seq, w.Decision, w, true, nil
	}
	for _, p := range w.Decision.Parallel {
		if p.RunRequest != nil && p.RunRequest.RunID == runID {
			return seq, p, w, true, nil
		}
	}
	return seq, w.Decision, w, true, nil
}

func (l *Loop) startedDecision(ctx context.Context, runID string) (Decision, bool, error) {
	if runID == "" {
		return Decision{}, false, nil
	}
	var decision Decision
	found := false
	err := l.readStore(ctx, func(r *store.Reader) error {
		_, d, _, ok, err := readStartedWorkForRun(r, runID)
		if err != nil || !ok {
			return err
		}
		decision, found = d, true
		return nil
	})
	return decision, found, err
}

// buildStageForGateReturn picks the build stage to run on a refused candidate when a gate
// refusal cannot resume its worker session: an unscoped build stage if the graph already
// has one (including planned-build's work stage after plan took do-it-now), a new unscoped
// work stage before the evaluator when pieces were expanded, or the writing stage on a
// workflow without an evaluator.
func buildStageForGateReturn(w *Workflow, currentIndex int) (*Workflow, int) {
	return buildStageForReturn(w, currentIndex, "the gate's refusal")
}

// buildStageForConflictReturn picks the build stage to run on a conflicted candidate when
// a first squash conflict cannot resume its worker session (D-TCC2). It never selects a
// read-only plan stage when a build stage or evaluator exists.
func buildStageForConflictReturn(w *Workflow, currentIndex int) (*Workflow, int) {
	return buildStageForReturn(w, currentIndex, "the squash conflict")
}

func buildStageForReturn(w *Workflow, currentIndex int, findings string) (*Workflow, int) {
	if w == nil || len(w.Stages) == 0 {
		return nil, 0
	}
	raw, err := json.Marshal(w)
	if err != nil {
		return nil, 0
	}
	var cp Workflow
	if err := json.Unmarshal(raw, &cp); err != nil {
		return nil, 0
	}
	isUnscopedBuild := func(s WorkflowStage) bool {
		return s.Kind == "agent" && s.Access == "write" && (s.Seat == "build" || s.Seat == "") && s.WriteScope.Paths == nil
	}
	if currentIndex >= 0 && currentIndex < len(cp.Stages) && isUnscopedBuild(cp.Stages[currentIndex]) {
		return &cp, currentIndex
	}
	for i, s := range cp.Stages {
		if isUnscopedBuild(s) {
			return &cp, i
		}
	}
	if slot := evaluatorSlot(&cp); slot != "" {
		for i, s := range cp.Stages {
			if s.ID == slot {
				insertRepairWorkStage(&cp, i, findings)
				return &cp, i
			}
		}
	}
	if currentIndex >= 0 && currentIndex < len(cp.Stages) && cp.Stages[currentIndex].Access == "write" {
		return &cp, currentIndex
	}
	for i := len(cp.Stages) - 1; i >= 0; i-- {
		if cp.Stages[i].Access == "write" {
			return &cp, i
		}
	}
	return nil, 0
}

// gateBuildSession captures the worker session for a gate refusal, and when no resumable
// session exists (for example after a replay released the lane, a plan do-it-now run, or a
// conflict-repair run whose dispatch carries no workflow graph), still records the refused
// candidate commit and the build step that will repair it.
func (l *Loop) gateBuildSession(ctx context.Context, c Candidate) (*WorkerSession, error) {
	s, err := l.captureWorkerSession(ctx, c)
	if err != nil {
		return nil, err
	}
	writerID := c.RunID
	if c.Evaluator != nil || len(c.Writers) > 0 {
		writerID = judgeWriterRun(c)
	}
	if s != nil {
		if s.Workflow == nil && isConflictFixRun(writerID) {
			orig, found, err := l.startedDecision(ctx, conflictFixOriginal(writerID))
			if err != nil {
				return nil, err
			}
			if found && orig.Workflow != nil {
				if gw, gnode := buildStageForGateReturn(orig.Workflow, orig.NodeIndex); gw != nil {
					s.Workflow, s.NodeIndex = gw, gnode
					if orig.Attempt > 0 {
						s.Attempt = orig.Attempt
					}
				}
			}
		}
		return s, nil
	}
	head := c.WorkerHeadSHA
	if head == "" {
		head = c.HeadSHA
	}
	if head == "" && !c.laneReleasedForReplay() {
		head = l.headOf(ctx, c.LaneID)
	}
	if head == "" {
		return nil, nil
	}
	base := c.BaseSHA
	if base == "" && !c.laneReleasedForReplay() {
		base = l.laneBase(c.LaneID)
	}
	if base == "" {
		dir := RunDir(l.cfg.Root, c.RunID)
		for _, name := range []string{ItemBaseSHAFile, BaseSHAFile} {
			if raw, readErr := os.ReadFile(filepath.Join(dir, name)); readErr == nil && strings.TrimSpace(string(raw)) != "" {
				base = strings.TrimSpace(string(raw))
				break
			}
		}
	}
	if base == "" {
		return nil, nil
	}
	decision, found, err := l.startedDecision(ctx, writerID)
	if err != nil {
		return nil, err
	}
	if found && (decision.BlockConflict != nil || decision.DeskDocument != "") {
		return nil, nil
	}
	wf := decision.Workflow
	nodeIndex := decision.NodeIndex
	attempt := decision.Attempt
	if wf == nil && isConflictFixRun(writerID) {
		orig, origFound, err := l.startedDecision(ctx, conflictFixOriginal(writerID))
		if err != nil {
			return nil, err
		}
		if origFound {
			if orig.BlockConflict != nil || orig.DeskDocument != "" {
				return nil, nil
			}
			wf = orig.Workflow
			nodeIndex = orig.NodeIndex
			if orig.Attempt > 0 {
				attempt = orig.Attempt
			}
		}
	}
	session := &WorkerSession{
		RunID:       c.RunID,
		LaneDir:     l.laneDirPath(c.LaneID),
		LaneID:      c.LaneID,
		BaseSHA:     base,
		HeadSHA:     head,
		NodeBaseSHA: head,
		Attempt:     attempt,
	}
	if wf != nil {
		if gw, gnode := buildStageForGateReturn(wf, nodeIndex); gw != nil {
			session.Workflow, session.NodeIndex = gw, gnode
		}
	}
	return session, nil
}

func (l *Loop) candidateRecordIncomplete(ctx context.Context, c Candidate, detail string) error {
	if l.cfg.Store != "" && c.ItemID != "" {
		if err := l.holdItemFault(ctx, c, ReasonCandidateRecordIncomplete, detail); err != nil {
			return err
		}
		return fmt.Errorf("%w: %s", errItemFaultHeld, detail)
	}
	return fmt.Errorf("%s: %s", ReasonCandidateRecordIncomplete, detail)
}

func (l *Loop) captureSession(ctx context.Context, c Candidate, allowClassification bool) (*WorkerSession, error) {
	if c.laneReleasedForReplay() || l.nonLanding {
		return nil, nil
	}
	writerID := c.RunID
	if c.Evaluator != nil || len(c.Writers) > 0 {
		writerID = judgeWriterRun(c)
	}
	db, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	var req *run.Request
	var decision Decision
	err = db.ReadTx(ctx, func(r *store.Reader) error {
		_, d, _, ok, err := readStartedWorkForRun(r, writerID)
		if err != nil || !ok {
			return err
		}
		var writingNode, planNode bool
		if d.Workflow != nil && d.NodeIndex >= 0 && d.NodeIndex < len(d.Workflow.Stages) {
			stage := d.Workflow.Stages[d.NodeIndex]
			writingNode = stage.Access == "write"
			planNode = allowClassification && classificationNode(stage)
		}
		eligible := d.Seat == "" || d.Seat == "build" || ((writingNode || planNode) && d.BlockConflict == nil && d.DeskDocument == "")
		if d.RunRequest != nil && d.RunRequest.RunID == writerID && eligible {
			req = d.RunRequest
			decision = d
		}
		return nil
	})
	if err != nil || req == nil {
		return nil, err
	}
	session, err := ReadSessionID(RunDir(l.cfg.Root, writerID))
	if err != nil || session == "" {
		return nil, l.candidateRecordIncomplete(ctx, c, fmt.Sprintf("missing worker session ID in %s (%v)", RunDir(l.cfg.Root, writerID), err))
	}
	baseRaw, err := os.ReadFile(filepath.Join(l.laneDirPath(c.LaneID), ItemBaseSHAFile))
	if err != nil || strings.TrimSpace(string(baseRaw)) == "" {
		return nil, l.candidateRecordIncomplete(ctx, c, fmt.Sprintf("missing whole-item base in %s (%v)", filepath.Join(l.laneDirPath(c.LaneID), ItemBaseSHAFile), err))
	}
	base := strings.TrimSpace(string(baseRaw))
	if c.Evaluator != nil || len(c.Writers) > 0 {
		if err := os.WriteFile(filepath.Join(l.laneDirPath(c.LaneID), SessionIDFile), []byte(session+"\n"), 0644); err != nil {
			return nil, err
		}
		capability, err := stagedEndingCapability(RunDir(l.cfg.Root, writerID))
		if err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(l.laneDirPath(c.LaneID), endingCapabilityFile), []byte(capability+"\n"), 0644); err != nil {
			return nil, err
		}
	}
	head := c.WorkerHeadSHA
	if head == "" {
		head = c.HeadSHA
	}
	if head == "" {
		return nil, l.candidateRecordIncomplete(ctx, c, fmt.Sprintf("missing worker head on candidate %s", c.RunID))
	}
	nodeBase := decision.NodeBaseSHA
	if !l.nonLanding && nodeBase != "" {
		target := c.Worktree
		if target == "" {
			target = l.laneTarget(c.LaneID)
		}
		nodeBase = l.nodeBaseOnCandidate(ctx, target, base, head, nodeBase)
	}
	return &WorkerSession{RunID: req.RunID, SessionID: session, LaneDir: l.laneDirPath(c.LaneID), LaneID: c.LaneID, BaseSHA: base, HeadSHA: head, Backend: req.Backend, Route: req.Route(), Workflow: decision.Workflow, NodeIndex: decision.NodeIndex, NodeBaseSHA: nodeBase, Attempt: decision.Attempt}, nil
}

// captureLandedWorkerSession uses the run's immutable staging copies. A held
// candidate can be moved to another lane before landing; that lane's current
// session is not evidence of the worker that produced it.
func (l *Loop) captureLandedWorkerSession(ctx context.Context, c Candidate) (*WorkerSession, error) {
	writerID := judgeWriterRun(c)
	dir := RunDir(l.cfg.Root, writerID)
	id, err := ReadSessionID(dir)
	if err != nil || id == "" {
		return nil, l.candidateRecordIncomplete(ctx, c, fmt.Sprintf("missing worker session ID in %s (%v)", dir, err))
	}
	rawBase, err := os.ReadFile(filepath.Join(dir, ItemBaseSHAFile))
	if err != nil || strings.TrimSpace(string(rawBase)) == "" {
		return nil, l.candidateRecordIncomplete(ctx, c, fmt.Sprintf("missing whole-item base in %s (%v)", filepath.Join(dir, ItemBaseSHAFile), err))
	}
	base := strings.TrimSpace(string(rawBase))
	var decision Decision
	err = l.readStore(ctx, func(r *store.Reader) error {
		_, d, _, ok, err := readStartedWorkForRun(r, writerID)
		if err != nil || !ok {
			return err
		}
		decision = d
		return nil
	})
	if err != nil {
		return nil, err
	}
	if decision.RunRequest == nil || decision.RunRequest.RunID != writerID {
		return nil, l.candidateRecordIncomplete(ctx, c, fmt.Sprintf("missing dispatch record for %s", writerID))
	}
	req := decision.RunRequest
	head := c.WorkerHeadSHA
	if head == "" {
		head = c.HeadSHA
	}
	if head == "" {
		return nil, l.candidateRecordIncomplete(ctx, c, fmt.Sprintf("missing worker head on candidate %s", c.RunID))
	}
	nodeBase := decision.NodeBaseSHA
	if !l.nonLanding && nodeBase != "" && c.Worktree != "" {
		itemBase := c.BaseSHA
		if itemBase == "" {
			itemBase = base
		}
		nodeBase = l.nodeBaseOnCandidate(ctx, c.Worktree, itemBase, head, nodeBase)
	}
	return &WorkerSession{RunID: req.RunID, SessionID: id, LaneDir: l.laneDirPath(req.LaneID), LaneID: req.LaneID, BaseSHA: base, HeadSHA: head, Backend: req.Backend, Route: req.Route(), Workflow: decision.Workflow, NodeIndex: decision.NodeIndex, NodeBaseSHA: nodeBase, Attempt: decision.Attempt}, nil
}

// landedWorkerSession reads the snapshot made before the landing released its lane.
func (l *Loop) landedWorkerSession(ctx context.Context, runID string) (*WorkerSession, error) {
	var candidate Candidate
	err := l.readStore(ctx, func(r *store.Reader) error {
		var raw []byte
		if err := r.QueryRow(`SELECT payload FROM events WHERE kind=? AND object_type='run' AND object_id=? ORDER BY seq DESC LIMIT 1`, candidateGatedKind, runID).Scan(&raw); err != nil {
			return err
		}
		return json.Unmarshal(raw, &candidate)
	})
	if err != nil {
		return nil, err
	}
	if candidate.WorkerSession == nil {
		return nil, fmt.Errorf("candidate.gated for %s has no worker_session", runID)
	}
	return candidate.WorkerSession, nil
}

// retainedWorkerSession reports whether the refusal still needs its checkout.
// A triage hold keeps the session in the refusal for retry, but not the lane:
// the authorizing retry stages the returned session's head on an available lane.
func (l *Loop) retainedWorkerSession(ctx context.Context, runID string) (*WorkerSession, error) {
	db, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	var session *WorkerSession
	var triaged bool
	err = db.ReadTx(ctx, func(r *store.Reader) error {
		startedSeq, _, _, startedFound, err := readStartedWorkForRun(r, runID)
		if err != nil {
			return err
		}
		var raw []byte
		// A judge refusal belongs to the judge run. Read its writer link only
		// after this writer was dispatched, not across the board's history.
		if startedFound {
			err = r.QueryRow(`SELECT payload FROM (
 SELECT seq,payload FROM events WHERE kind=? AND object_type='run' AND object_id=?
 UNION ALL
 SELECT seq,payload FROM events WHERE kind=? AND object_type='run' AND object_id<>?
   AND seq > ?
   AND json_extract(payload,'$.writer_run_id')=? AND json_type(payload,'$.worker_session')='object'
) ORDER BY seq DESC LIMIT 1`, RefusalKind, runID, RefusalKind, runID, startedSeq, runID).Scan(&raw)
		} else {
			err = r.QueryRow(`SELECT payload FROM events WHERE kind=? AND object_type='run' AND object_id=? ORDER BY seq DESC LIMIT 1`, RefusalKind, runID).Scan(&raw)
		}
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return err
		}
		var p refusalPayload
		if err := json.Unmarshal(raw, &p); err != nil {
			return err
		}
		session = p.WorkerSession
		if session == nil {
			if p.Step == RefusalGate && p.DesignHeadSHA == "" {
				if decision, found, err := l.startedDecision(ctx, runID); err != nil || !found || (decision.BlockConflict == nil && decision.DeskDocument == "") {
					return fmt.Errorf("refusal for %s has no worker_session", runID)
				}
			}
			return nil
		}
		if p.Step == RefusalGate && session.SessionID == "" {
			// No resumable session is held on the lane; the refused candidate is pinned
			// for fresh staging on whichever lane the next run receives.
			session = nil
			return nil
		}
		if p.Step != RefusalVerifyNotDone {
			return nil
		}
		// Use the recorded hold, not the current fault: an operator may have
		// authorized retry between the hold and settlement (or its replay).
		return r.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE kind=? AND object_type='item' AND object_id=?
 AND json_extract(payload,'$.run_id')=? AND json_extract(payload,'$.reason')=?)`, itemFaultKind, p.ItemID, runID, reasonVerifyTriage).Scan(&triaged)
	})
	if err != nil || !triaged {
		return session, err
	}
	head, err := l.revParse(ctx, l.lanePinRepository(session.LaneID), pinRef(runID)+"^{commit}")
	if err != nil {
		return nil, err
	}
	if head != session.HeadSHA {
		return nil, Externalf("triage pin for %s names %s, want %s", runID, head, session.HeadSHA)
	}
	return nil, nil
}

func nodeSourceAttempt(r *store.Reader, itemID string, attempt int, node string) (int, error) {
	source := attempt
	err := r.QueryRow(`SELECT source_attempt FROM node_reused WHERE item_id=? AND attempt=? AND node_id=?`, itemID, attempt, node).Scan(&source)
	if errors.Is(err, sql.ErrNoRows) {
		return attempt, nil
	}
	return source, err
}

type workflowNodeRow struct{ NodeID, RunID, Outcome string }

func effectiveNodeRuns(r *store.Reader, itemID string, attempt int) ([]workflowNodeRow, error) {
	query := `SELECT node_id,run_id,outcome,rowid AS position FROM node_runs WHERE item_id=? AND attempt=?` +
		` UNION ALL SELECT n.node_id,n.run_id,n.outcome,n.rowid AS position FROM node_runs n JOIN node_reused x ON x.item_id=n.item_id AND x.source_attempt=n.attempt AND x.node_id=n.node_id WHERE x.item_id=? AND x.attempt=?`
	rows, err := r.Query(query+` ORDER BY position`, itemID, attempt, itemID, attempt)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []workflowNodeRow{}
	for rows.Next() {
		var n workflowNodeRow
		var position int64
		if err := rows.Scan(&n.NodeID, &n.RunID, &n.Outcome, &position); err != nil {
			return nil, err
		}
		result = append(result, n)
	}
	return result, rows.Err()
}

// Reuse references to accepted predecessor records, never synthetic runs or
// copied terminal records. The one exception is a predecessor no earlier attempt ran: it is
// recorded as passed in this attempt, with no run of its own, so it is not dispatched. The writer and its successors are judged again.
func carryReturnedNodeInputs(tx *store.Tx, d Decision) error {
	var old *WorkerSession
	if c := d.RetryCandidate; c != nil && c.Available {
		old = c.WorkerSession
	} else if d.Returned != nil && d.RunRequest != nil && (d.RunRequest.SessionTurn || d.WorkerSessionReason == "resume-failed" || verifyBuildReturn(d.Returned) || verifyNoVerdictReturn(d.Returned) || gateBuildReturn(d.Returned) || conflictBuildReturn(d.Returned) || pieceScopeReturn(d.Returned) || readOnlyBoundaryReturn(d.Returned)) {
		old = d.Returned.WorkerSession
	}
	if d.RunRequest == nil || d.Workflow == nil || (old == nil && !conflictBuildReturn(d.Returned)) {
		return nil
	}
	fromAttempt := 0
	if old != nil {
		fromAttempt = old.Attempt
	}
	for i := 0; i < d.NodeIndex; i++ {
		id := d.Workflow.Stages[i].ID
		source, ok, err := returnedNodeSource(tx.Reader(), d.ItemID, fromAttempt, d.Attempt, id)
		if err != nil {
			return err
		}
		if !ok {
			// No earlier attempt ran this predecessor (the graph gained it after the
			// returned attempt). The resumed node is past it, so it is accounted for in
			// this attempt rather than dispatched after the resumed writer, where its
			// staging would reset the lane to the base and drop the writer's commit.
			if _, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES(?,?,?,?, 'passed') ON CONFLICT(item_id,attempt,node_id) DO NOTHING`, d.ItemID, d.Attempt, id, workflowNodeRunID(d, i)); err != nil {
				return err
			}
			continue
		}
		if _, err := tx.Exec(`INSERT INTO node_reused(item_id,attempt,node_id,source_attempt) VALUES(?,?,?,?) ON CONFLICT(item_id,attempt,node_id) DO NOTHING`, d.ItemID, d.Attempt, id, source); err != nil {
			return err
		}
	}
	return nil
}

// returnedNodeSource answers the attempt whose run of node a returned resume reuses: the
// returned session's attempt, or the attempt that one reused the node from, provided a run
// of the node is recorded there. A session recorded without an attempt, or a reuse that
// names an attempt where the node never ran, falls back to the latest earlier attempt in
// which the node passed. Reusing an attempt with no run of the node would leave the node
// without an outcome, so the workflow would dispatch it again after the resumed writer,
// and a first node's staging resets the lane to the base, away from the offered commit.
// ok is false when no earlier attempt ran the node.
func returnedNodeSource(r *store.Reader, itemID string, from, before int, node string) (int, bool, error) {
	if from > 0 {
		source, err := nodeSourceAttempt(r, itemID, from, node)
		if err != nil {
			return 0, false, err
		}
		var ran bool
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM node_runs WHERE item_id=? AND attempt=? AND node_id=?)`, itemID, source, node).Scan(&ran); err != nil {
			return 0, false, err
		}
		if ran {
			return source, true, nil
		}
	}
	var source int
	err := r.QueryRow(`SELECT attempt FROM node_runs WHERE item_id=? AND node_id=? AND outcome='passed' AND attempt<? ORDER BY attempt DESC LIMIT 1`, itemID, node, before).Scan(&source)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return source, true, nil
}

// headJudged reports whether the lane's head was already answered by a gate verdict
// (bound to its tree) or an item verdict (evaluated at it).
func (l *Loop) headJudged(ctx context.Context, itemID, target, headSHA string) (bool, error) {
	if l.cfg.Store == "" {
		return false, nil
	}
	tree, err := l.revParse(ctx, target, headSHA+"^{tree}")
	if err != nil {
		return false, err
	}
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return false, err
	}
	defer s.Close()
	var judged bool
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		judged, err = runhistory.HeadJudged(r, itemID, headSHA, tree)
		return err
	})
	return judged, err
}

// judgedCandidateReturn identifies a retained candidate, not merely a resumed conversation.
func judgedCandidateReturn(d Decision) *WorkerSession {
	if c := d.RetryCandidate; c != nil && c.Available && c.Cause == ReasonEvalFailed {
		return &WorkerSession{RunID: c.RunID, BaseSHA: c.BaseSHA, HeadSHA: c.HeadSHA}
	}
	if d.Returned == nil || d.Returned.Cause != ReasonEvalFailed || d.WorkerSessionReason != "resumed-worker" {
		return nil
	}
	s := d.Returned.WorkerSession
	if s == nil || s.HeadSHA == "" || s.HeadSHA == s.BaseSHA {
		return nil
	}
	return s
}

func (l *Loop) stageWorkerSession(d *Decision, spec *StageSpec) error {
	if d.Returned == nil {
		return nil
	}
	s := d.Returned.WorkerSession
	if d.WorkerSessionReason != "resumed-worker" || s == nil {
		return nil
	}
	// Missing handles are selected fresh by the planner. If the handle changes
	// after the claim, refuse staging so re-planning can choose the fresh path,
	// rather than opening the wrong session.
	session, err := ReadSessionID(l.laneDirPath(d.LaneID))
	if err != nil {
		return err
	}
	if session != s.SessionID {
		return Externalf("retained worker session %s disappeared from lane %s before staging", s.SessionID, d.LaneID)
	}
	// A landed lane was released and reset; a revert or squash-conflict return
	// continues the conversation on the current trunk, not the now-stale checkout
	// of the earlier candidate.
	if d.Returned.Cause != RefusalReverted && d.Returned.Cause != RefusalLiveRun && d.Returned.Cause != RefusalConflict && !(d.ConflictID != "" && spec.KeptHeadSHA != "") {
		spec.Continue = true
		spec.BaseSHA = s.BaseSHA
		if judgedCandidateReturn(*d) != nil || verifyBuildReturn(d.Returned) || verifyNoVerdictReturn(d.Returned) {
			spec.KeptItemBaseSHA = s.BaseSHA
		}
	}
	spec.SessionID = s.SessionID
	if d.Returned.Cause == RefusalReverted && (d.Workflow == nil || isSingleWorkerWorkflow(d.Workflow)) && s.HeadSHA != "" && s.HeadSHA != spec.BaseSHA {
		// The revert answers the worker's open call, so the worker keeps its own
		// branch: the item's worktree is cut at the reverted candidate (from its
		// pins when idle collection removed the directory) and the offer boundary
		// is the post-revert trunk tip, which the repaired commit must sit on. A workflow
		// node is cut on the trunk instead: its checkout is the node's own.
		if _, err := l.revParse(context.Background(), l.cfg.Root, s.HeadSHA+"^{commit}"); err == nil {
			spec.KeptHeadSHA, spec.KeptItemBaseSHA = s.HeadSHA, spec.BaseSHA
		}
	}
	if d.Returned.Cause == RefusalPlanOutput && d.Returned.RunID != "" && d.RunRequest != nil {
		skipFile := deliveryOutput
		if strings.Contains(d.Returned.Detail, flawCallFile) {
			skipFile = flawCallFile
		}
		if err := copyPreservedPlanOutputs(nodeOutputsDir(l.cfg.Root, d.Returned.RunID), nodeOutputsDir(l.cfg.Root, d.RunRequest.RunID), skipFile); err != nil {
			return err
		}
	}
	return nil
}

// copyPreservedPlanOutputs carries regular non-invalid files (such as do-it-now or
// proposal) into a resumed planner turn's output directory so finished work is kept.
func copyPreservedPlanOutputs(srcDir, dstDir, skipFile string) error {
	entries, err := os.ReadDir(srcDir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == skipFile {
			continue
		}
		src := filepath.Join(srcDir, name)
		info, err := os.Lstat(src)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			continue
		}
		dst := filepath.Join(dstDir, name)
		if _, err := os.Lstat(dst); err == nil {
			continue
		} else if !os.IsNotExist(err) {
			return err
		}
		raw, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(dstDir, 0755); err != nil {
			return err
		}
		if err := os.WriteFile(dst, raw, 0644); err != nil {
			return err
		}
	}
	return nil
}

const goPackageVerdictsPriorFile = "gate.go-packages.prior-run"

// conflictReturnMarkers computes three-way merge conflict markers between the current
// trunk and the pinned conflicted candidate so an in-place conflict-repair build stage
// receives conflict-markers.txt alongside the pinned ref.
func (l *Loop) conflictReturnMarkers(ctx context.Context, e *ReturnedEnding) string {
	if e == nil || e.RunID == "" || l.cfg.Root == "" {
		return ""
	}
	trunk, err := l.revParse(ctx, l.cfg.Root, l.trunkRef())
	if err != nil || trunk == "" {
		return ""
	}
	head := ""
	if rev, revErr := l.revParse(ctx, l.cfg.Root, pinRef(e.RunID)); revErr == nil && rev != "" {
		head = rev
	} else if e.WorkerSession != nil && e.WorkerSession.HeadSHA != "" {
		head = e.WorkerSession.HeadSHA
	}
	if head == "" {
		return ""
	}
	base := ""
	if e.WorkerSession != nil && e.WorkerSession.BaseSHA != "" {
		base = e.WorkerSession.BaseSHA
	} else {
		dir := RunDir(l.cfg.Root, e.RunID)
		for _, name := range []string{ItemBaseSHAFile, BaseSHAFile} {
			if raw, readErr := os.ReadFile(filepath.Join(dir, name)); readErr == nil && strings.TrimSpace(string(raw)) != "" {
				base = strings.TrimSpace(string(raw))
				break
			}
		}
	}
	if base == "" {
		if mb, mbErr := l.git(ctx, l.cfg.Root, "merge-base", trunk, head); mbErr == nil {
			base = strings.TrimSpace(mb)
		}
	}
	if base == "" {
		return ""
	}
	tree, mergeReports, err := l.mergeTree(ctx, l.cfg.Root, base, trunk, head)
	if err != nil || tree == "" || len(mergeReports) == 0 {
		return ""
	}
	hasManifest, _ := l.hasPackManifest(ctx, l.cfg.Root, trunk)
	markers, err := l.conflictMarkersFromTree(ctx, l.cfg.Root, tree, mergeReports, hasManifest)
	if err != nil {
		return ""
	}
	return markers
}

// conflictRepairPriorRunID returns the conflicted predecessor run ID when candidate is a
// ReasonReturned conflict-repair run (Cause == RefusalConflict && !Restart), or ""
// otherwise.
func (l *Loop) conflictRepairPriorRunID(ctx context.Context, candidate Candidate) string {
	if l.cfg.Store == "" || candidate.RunID == "" || candidate.ItemID == "" {
		return ""
	}
	d, found, err := l.startedDecision(ctx, candidate.RunID)
	if err != nil || !found {
		return ""
	}
	if d.Reason == ReasonReturned && conflictBuildReturn(d.Returned) && d.Returned.RunID != "" {
		return d.Returned.RunID
	}
	if d.Attempt <= 0 {
		return ""
	}
	var runIDs []string
	err = l.readStore(ctx, func(r *store.Reader) error {
		rows, qErr := r.Query(`SELECT run_id FROM node_runs WHERE item_id=? AND attempt=?`, candidate.ItemID, d.Attempt)
		if qErr != nil {
			return qErr
		}
		defer rows.Close()
		for rows.Next() {
			var rid string
			if scanErr := rows.Scan(&rid); scanErr != nil {
				return scanErr
			}
			if rid != "" && rid != candidate.RunID {
				runIDs = append(runIDs, rid)
			}
		}
		return rows.Err()
	})
	if err != nil {
		return ""
	}
	for _, rid := range runIDs {
		nd, nFound, nErr := l.startedDecision(ctx, rid)
		if nErr == nil && nFound && nd.Reason == ReasonReturned && conflictBuildReturn(nd.Returned) && nd.Returned.RunID != "" {
			return nd.Returned.RunID
		}
	}
	return ""
}

func (l *Loop) writeConflictRepairPriorRun(ctx context.Context, candidate Candidate) {
	if l.cfg.Root == "" || candidate.RunID == "" {
		return
	}
	priorRunID := l.conflictRepairPriorRunID(ctx, candidate)
	if priorRunID == "" {
		return
	}
	runDir := RunDir(l.cfg.Root, candidate.RunID)
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		return
	}
	_ = os.WriteFile(filepath.Join(runDir, goPackageVerdictsPriorFile), []byte(priorRunID+"\n"), 0o644)
}
