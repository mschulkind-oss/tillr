package drain

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func judgeWriterRun(c Candidate) string {
	writers := c.Writers
	if len(writers) == 0 {
		writers = c.Producers
	}
	if c.Judge != nil {
		// The receipt wins only when it names someone; an empty one must not
		// erase the writers the candidate carries.
		receipt := c.Judge.Writers
		if len(receipt) == 0 {
			receipt = c.Judge.Producers
		}
		if len(receipt) > 0 {
			writers = receipt
		}
	}
	if len(writers) > 0 {
		return writers[len(writers)-1].RunID
	}
	if c.WorkerSession != nil && c.WorkerSession.RunID != "" {
		return c.WorkerSession.RunID
	}
	if c.SplitDonorRunID != "" {
		return c.SplitDonorRunID
	}
	return c.RunID
}

func evaluatorNode(d Decision) bool {
	return evaluatorSlot(d.Workflow) != "" && d.Workflow.Stages[d.NodeIndex].ID == evaluatorSlot(d.Workflow)
}

func (l *Loop) evaluatorCandidate(ctx context.Context, d Decision) (Candidate, error) {
	req := *d.RunRequest
	req.NodeID = d.Workflow.Stages[d.NodeIndex].ID
	stampDecisionRequest(d, &req)
	c := Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: d.RunRequest.RunID, Worktree: l.laneTarget(d.LaneID), BaseSHA: l.laneBase(d.LaneID), BaseRef: l.lanePatchRef(d.LaneID), Workflow: d.WorkflowRef(), Evaluator: &req}
	if d.SplitDonor != nil {
		c.SplitDonorRunID = d.SplitDonor.RunID
		if c.SplitDonorRunID == "" {
			c.SplitDonorRunID = "donor:" + d.SplitDonor.SHA
		}
	}
	var err error
	if l.nonLanding {
		c.Worktree = l.plainWorkingTarget(d)
		c.BaseSHA = ""
		c.HeadSHA = ""
	} else {
		c.HeadSHA = d.NodeBaseSHA
		if c.HeadSHA == "" {
			c.HeadSHA, err = l.revParse(ctx, c.Worktree, "HEAD")
			if err != nil {
				return c, err
			}
		}
	}
	inputs, err := l.nodeInputPaths(ctx, d)
	if err != nil {
		return c, err
	}
	c.EvaluatorInputs = evaluatorInputFiles(inputs)
	c.EvaluatorTask = d.Workflow.Stages[d.NodeIndex].Prompt
	type digestArtifact struct {
		nodeID, name, typ, sha256 string
	}
	var artifacts []digestArtifact
	db, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return c, err
	}
	var missingSessionDetail string
	err = db.ReadTx(ctx, func(r *store.Reader) error {
		_, history, err := readPendingHistory(r)
		if err != nil {
			return err
		}
		rows, err := effectiveNodeRuns(r, d.ItemID, d.Attempt)
		if err != nil {
			return err
		}
		quickRefused, err := attemptPlanQuickRefused(r, d.ItemID, d.Attempt)
		if err != nil {
			return err
		}
		for _, n := range rows {
			if n.Outcome != "passed" && n.Outcome != "handled-fail" {
				continue
			}
			node, id := n.NodeID, n.RunID
			if l.nonLanding {
				sourceAttempt, err := nodeSourceAttempt(r, d.ItemID, d.Attempt, node)
				if err != nil {
					return err
				}
				artRows, err := r.Query(`SELECT node_id, name, type, sha256 FROM node_artifacts WHERE item_id=? AND attempt=? AND node_id=? AND run_id=?`, d.ItemID, sourceAttempt, node, id)
				if err != nil {
					return err
				}
				for artRows.Next() {
					var a digestArtifact
					if err := artRows.Scan(&a.nodeID, &a.name, &a.typ, &a.sha256); err != nil {
						artRows.Close()
						return err
					}
					artifacts = append(artifacts, a)
				}
				if err := artRows.Err(); err != nil {
					artRows.Close()
					return err
				}
				artRows.Close()
			}
			writing := false
			var producer WorkflowStage
			for _, stage := range d.Workflow.Stages {
				if stage.ID == node {
					producer = stage
					writing = stage.Access == "write" || (quickRefused && planAllowsQuickWay(stage))
					break
				}
			}
			if node == evaluatorSlot(d.Workflow) || producer.Kind != "agent" {
				continue
			}
			work := history[id]
			if work == nil || work.Decision.RunRequest == nil {
				return fmt.Errorf("writer %s has no recorded request", id)
			}
			raw, err := os.ReadFile(filepath.Join(RunDir(l.cfg.Root, id), SessionIDFile))
			if err != nil || strings.TrimSpace(string(raw)) == "" {
				missingSessionDetail = fmt.Sprintf("missing producer session ID for %s in %s (%v)", id, RunDir(l.cfg.Root, id), err)
				return nil
			}
			req := work.Decision.RunRequest
			identity := JudgeWriter{NodeID: node, RunID: id, SessionID: strings.TrimSpace(string(raw)), Backend: req.Backend, Route: req.Route()}
			c.Producers = append(c.Producers, identity)
			c.EvaluatorTask += fmt.Sprintf("\nNode %s: seat=%s; access=%s; prompt=%s", node, producer.Seat, producer.Access, producer.Prompt)
			if writing {
				c.Writers = append(c.Writers, identity)
			}
		}
		nc, err := attemptNoChangeFinding(r, d.ItemID, d.Attempt)
		if err != nil {
			return err
		}
		if nc != nil {
			c.NoChange = nc
			if !l.nonLanding {
				if c.BaseSHA == "" {
					c.BaseSHA = nc.BaseSHA
				}
				c.HeadSHA = c.BaseSHA
			}
		}
		return nil
	})
	db.Close()
	if err != nil {
		return c, err
	}
	if missingSessionDetail != "" {
		return c, l.candidateRecordIncomplete(ctx, c, missingSessionDetail)
	}
	if l.nonLanding {
		sort.Slice(artifacts, func(i, j int) bool {
			if artifacts[i].nodeID != artifacts[j].nodeID {
				return artifacts[i].nodeID < artifacts[j].nodeID
			}
			return artifacts[i].name < artifacts[j].name
		})
		c.ArtifactLocators = make([]string, 0, len(artifacts))
		var manifest bytes.Buffer
		for _, a := range artifacts {
			fmt.Fprintf(&manifest, "artifact\t%s\t%s\t%s\t%s\n", a.nodeID, a.name, a.typ, a.sha256)
			c.ArtifactLocators = append(c.ArtifactLocators, a.nodeID+"/"+a.name)
		}
		c.WorkPaths = []string{}
		if c.Worktree != "" {
			snap, snapErr := SnapshotPlainDir(ctx, c.Worktree)
			if snapErr != nil {
				return c, snapErr
			}
			var workEntries []PlainEntry
			for _, tree := range snap.Trees {
				workEntries = append(workEntries, tree.Entries...)
			}
			sort.Slice(workEntries, func(i, j int) bool {
				return workEntries[i].Path < workEntries[j].Path
			})
			for _, entry := range workEntries {
				switch entry.Kind {
				case "regular":
					fmt.Fprintf(&manifest, "work\t%s\t%04o\t%s\n", entry.Path, entry.Mode, entry.SHA256)
					c.WorkPaths = append(c.WorkPaths, entry.Path)
				case "symlink":
					fmt.Fprintf(&manifest, "work\t%s\t%04o\t%s\n", entry.Path, entry.Mode, entry.LinkTarget)
					c.WorkPaths = append(c.WorkPaths, entry.Path)
				}
			}
		}
		sum := sha256.Sum256(manifest.Bytes())
		c.EvaluatedDigest = fmt.Sprintf("sha256:%x", sum)
	}
	return c, nil
}

// attachWorkflowCandidateWriters reconstructs the writer identities from the durable
// workflow run rows. A completed workflow evaluator can legitimately be carried by
// its report/ending without a judge.json receipt (notably compatibility workflows),
// but its candidate still has to answer the landing call offered by the original
// writer. Reconstruct this at every gate/land handoff so candidates recorded before
// an upgrade are repaired too.
func (l *Loop) attachWorkflowCandidateWriters(ctx context.Context, d Decision, c *Candidate) error {
	if c == nil || d.Workflow == nil || d.ItemID == "" || (len(c.Writers) > 0 && len(c.Producers) > 0) {
		return nil
	}
	db, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return err
	}
	defer db.Close()
	return db.ReadTx(ctx, func(r *store.Reader) error {
		_, history, err := readPendingHistory(r)
		if err != nil {
			return err
		}
		rows, err := effectiveNodeRuns(r, d.ItemID, d.Attempt)
		if err != nil {
			return err
		}
		producerRuns := make(map[string]bool, len(c.Producers))
		writerRuns := make(map[string]bool, len(c.Writers))
		for _, producer := range c.Producers {
			producerRuns[producer.RunID] = true
		}
		for _, writer := range c.Writers {
			writerRuns[writer.RunID] = true
		}
		for _, n := range rows {
			if n.Outcome != "passed" && n.Outcome != "handled-fail" {
				continue
			}
			var stage *WorkflowStage
			for i := range d.Workflow.Stages {
				if d.Workflow.Stages[i].ID == n.NodeID {
					stage = &d.Workflow.Stages[i]
					break
				}
			}
			if stage == nil || stage.Kind != "agent" || stage.ID == evaluatorSlot(d.Workflow) {
				continue
			}
			w := history[n.RunID]
			if w == nil || w.Decision.RunRequest == nil {
				continue
			}
			req := w.Decision.RunRequest
			identity := JudgeWriter{NodeID: n.NodeID, RunID: n.RunID, Backend: req.Backend, Route: req.Route()}
			if raw, readErr := os.ReadFile(filepath.Join(RunDir(l.cfg.Root, n.RunID), SessionIDFile)); readErr == nil {
				identity.SessionID = strings.TrimSpace(string(raw))
			}
			if !producerRuns[n.RunID] {
				c.Producers = append(c.Producers, identity)
				producerRuns[n.RunID] = true
			}
			if stage.Access == "write" && !writerRuns[n.RunID] {
				c.Writers = append(c.Writers, identity)
				writerRuns[n.RunID] = true
			}
		}
		return nil
	})
}

func (l *Loop) settleEvaluator(ctx context.Context, d Decision, rec run.Record, base string, result *LoopResult) (bool, error) {
	db, e := store.OpenRead(ctx, l.cfg.Store)
	if e != nil {
		return true, e
	}
	var outcome string
	var refused bool
	var nonQuotaPaused bool
	e = db.ReadTx(ctx, func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT outcome FROM node_runs WHERE run_id=?`, d.RunRequest.RunID).Scan(&outcome); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE kind=? AND object_type='run' AND object_id=? AND json_extract(payload,'$.step') IN (?, ?))`, RefusalKind, d.RunRequest.RunID, RefusalVerifyNotDone, RefusalGate).Scan(&refused); err != nil {
			return err
		}
		var pauseErr error
		_, nonQuotaPaused, pauseErr = pausedRunNonQuota(r, d.RunRequest.RunID)
		return pauseErr
	})
	db.Close()
	if e != nil {
		return true, e
	}
	if outcome == "evaluated-fail" && nonQuotaPaused && !refused {
		if err := l.nodeOutcome(ctx, d, "running"); err != nil {
			return true, err
		}
		outcome = "running"
	}
	// A checked refusal is durable before cleanup and examination. Replaying it
	// must not recheck the lane after cleanup has started.
	if outcome == "evaluated-fail" || refused {
		return true, l.finishEvaluatorHold(ctx, d, Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: d.RunRequest.RunID, HeadSHA: d.NodeBaseSHA})
	}
	c, err := l.evaluatorCandidate(ctx, d)
	if err != nil {
		return true, err
	}
	if outcome != "passed" {
		if handled, conflictErr := l.preVerifyEvaluatorConflictCheck(ctx, d, c, result); conflictErr != nil {
			return true, conflictErr
		} else if handled {
			return true, nil
		}
		var accepted bool
		c, accepted, err = l.judgeCandidate(ctx, c, result)
		if errors.Is(err, errJudgeBackendHeld) || errors.Is(err, errJudgePaused) {
			return true, err
		}
		if err != nil {
			return true, err
		}
		if !accepted {
			// The judge step has already recorded its own hold reason. Do not replace it
			// with a generic failed-node hold or follow a workflow fail edge.
			return true, l.finishEvaluatorHold(ctx, d, c)
		}
		artifacts, outputErr := checkNodeOutputs(l.cfg.Root, d)
		if outputErr != nil {
			if err := l.nodeOutcome(ctx, d, "failed"); err != nil {
				return true, err
			}
			c.RefusalDetail = outputErr.Error()
			if err := l.refuse(ctx, c, result, RefusalNodeOutput); err != nil {
				return true, err
			}
			if stop := l.abandon(ctx, d.LaneID, rec.RunID, c.HeadSHA, outputErr.Error()); stop != "" {
				return true, retainedAfter(d.LaneID, stop)
			}
			return true, l.markExamined(ctx, d)
		}
		if err := l.acceptNodeOutputs(ctx, d, artifacts); err != nil {
			return true, err
		}
	}
	if c.NoChange != nil {
		refusedStamp, stampCand, err := l.stampMirroredDesignBuiltOnNoChange(ctx, d, c, result)
		if err != nil {
			return true, err
		}
		if refusedStamp {
			return true, l.finishEvaluatorHold(ctx, d, stampCand)
		}
		if err := l.completeNoChangeExit(ctx, d, c); err != nil {
			return true, err
		}
		if stop := l.abandon(ctx, d.LaneID, "", ""); stop != "" {
			return true, Externalf("lane %s cleanup failed: %s", d.LaneID, stop)
		}
		return true, l.markExamined(ctx, d)
	}
	if rec.State == run.StatePaused {
		if err := l.readStore(ctx, func(r *store.Reader) error {
			fresh, readErr := terminalRecord(r, d.RunRequest.RunID)
			if readErr == nil && fresh != nil {
				rec = *fresh
			}
			return readErr
		}); err != nil {
			return true, err
		}
	}
	next, err := l.nextWorkflowNode(ctx, d)
	if err != nil {
		return true, err
	}
	if next >= 0 {
		return true, l.advanceNode(ctx, d, c.BaseSHA, "")
	}
	if l.nonLanding {
		s, err := store.Open(ctx, l.cfg.Store, true)
		if err != nil {
			return true, err
		}
		done := false
		err = s.WriteTx(ctx, func(tx *store.Tx) error {
			outcomes, err := workflowOutcomes(tx.Reader(), d.ItemID, d.Attempt)
			if err != nil {
				return err
			}
			done, err = workflowAttemptDone(tx.Reader(), d.Workflow, d.ItemID, d.Attempt, outcomes)
			if err != nil || !done {
				return err
			}
			for i, stage := range d.Workflow.Stages {
				if outcomes[stage.ID] == "" {
					if _, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES(?,?,?,?, 'skipped') ON CONFLICT(item_id,attempt,node_id) DO NOTHING`, d.ItemID, d.Attempt, stage.ID, attemptRunID(d.ItemID, d.Attempt)+"-n"+strconv.Itoa(i+1)); err != nil {
						return err
					}
				}
			}
			return nil
		})
		s.Close()
		if err != nil {
			return true, err
		}
		if !done {
			if err := l.nodeOutcome(ctx, d, "failed"); err != nil {
				return true, err
			}
			if stop := l.abandon(ctx, d.LaneID, rec.RunID, "", "workflow exit has unpassed required nodes"); stop != "" {
				return true, retainedAfter(d.LaneID, stop)
			}
			return true, l.markExamined(ctx, d)
		}
		outcome := l.settleHook(ctx, d, result)
		return true, outcome.err
	}
	return l.finishWorkflow(ctx, d, rec, c.BaseSHA, c.HeadSHA, result)
}

func (l *Loop) preVerifyEvaluatorConflictCheck(ctx context.Context, d Decision, c Candidate, result *LoopResult) (bool, error) {
	if l.cfg.Root == "" || c.NoChange != nil || !candidateUsesTrunkSquash(c) {
		return false, nil
	}
	tip, err := l.revParse(ctx, l.cfg.Root, l.trunkRef())
	if err != nil {
		return false, err
	}
	conflicts, err := l.checkTrunkSquashConflict(ctx, tip, c)
	if err != nil {
		return false, err
	}
	if len(conflicts) == 0 {
		return false, nil
	}
	l.reportf("loop: %s does not apply to trunk %s before verify (%s); sending to conflict repair\n",
		c.ItemID, shortSHA(tip), strings.Join(conflictPaths(conflicts), ", "))
	conflictCand := c
	if writerRun := judgeWriterRun(c); writerRun != "" && writerRun != c.RunID {
		var hasRunRow bool
		if readErr := l.readStore(ctx, func(r *store.Reader) error {
			return r.QueryRow(`SELECT EXISTS(SELECT 1 FROM runs WHERE run_id=?)`, c.RunID).Scan(&hasRunRow)
		}); readErr == nil && !hasRunRow {
			conflictCand.RunID = writerRun
		}
	}
	stop, landed, cfErr := l.conflictFix(ctx, conflictCand, LandOutcome{Result: LandSquashConflict, ConflictPaths: conflicts}, result, &PassTiming{})
	if cfErr != nil {
		return true, cfErr
	}
	if stop != "" {
		return true, Externalf("evaluator pre-verify conflict repair stopped: %s", stop)
	}
	if landed {
		if stop := l.abandon(ctx, d.LaneID, "", ""); stop != "" {
			return true, Externalf("evaluator lane cleanup failed: %s", stop)
		}
		return true, l.markExamined(ctx, d)
	}
	if stop := l.abandon(ctx, d.LaneID, conflictCand.RunID, c.HeadSHA); stop != "" {
		return true, Externalf("evaluator lane cleanup failed: %s", stop)
	}
	return true, l.markExamined(ctx, d)
}

func (l *Loop) finishEvaluatorHold(ctx context.Context, d Decision, c Candidate) error {
	if err := l.nodeOutcome(ctx, d, "evaluated-fail"); err != nil {
		return err
	}
	if stop := l.abandon(ctx, d.LaneID, c.RunID, c.HeadSHA); stop != "" {
		return Externalf("evaluator lane cleanup failed: %s", stop)
	}
	return l.markExamined(ctx, d)
}

// Carry the already checked receipt, not a second verdict reader, into admission.
// A later read-only node may be the graph's last node, so use the stored node run.
func (l *Loop) attachWorkflowJudge(ctx context.Context, d Decision, c *Candidate) error {
	id := evaluatorSlot(d.Workflow)
	if id == "" {
		return nil
	}
	db, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return err
	}
	defer db.Close()
	var runID, outcome string
	err = db.ReadTx(ctx, func(r *store.Reader) error {
		source, err := nodeSourceAttempt(r, d.ItemID, d.Attempt, id)
		if err != nil {
			return err
		}
		err = r.QueryRow(`SELECT run_id, outcome FROM node_runs WHERE item_id=? AND attempt=? AND node_id=?`, d.ItemID, source, id).Scan(&runID, &outcome)
		if errors.Is(err, sql.ErrNoRows) {
			outcome = "skipped"
			return nil
		}
		return err
	})
	if err != nil {
		return err
	}
	if outcome == "skipped" {
		return nil
	}
	raw, err := os.ReadFile(filepath.Join(RunDir(l.cfg.Root, runID), judgeReceiptFile))
	if err != nil {
		return err
	}
	receipt := &JudgeReceipt{}
	if err := json.Unmarshal(raw, receipt); err != nil {
		return err
	}
	c.Judge = receipt
	return nil
}
