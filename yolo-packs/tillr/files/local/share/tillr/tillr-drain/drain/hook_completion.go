package drain

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/setupcheck"
	"github.com/mschulkind-oss/tillr/store"
)

type completionFault struct{ reason, detail string }

func (e *completionFault) Error() string { return e.reason + ": " + e.detail }

type completeItemAnswer struct {
	Complete    *bool  `json:"complete,omitempty"`
	State       string `json:"state"`
	Reason      string `json:"reason"`
	ResolvesVia string `json:"resolves_via,omitempty"`
}

func (a completeItemAnswer) isDecline() bool {
	return a.Complete != nil && !*a.Complete &&
		strings.TrimSpace(a.State) == "" &&
		strings.TrimSpace(a.ResolvesVia) == "" &&
		strings.TrimSpace(a.Reason) != ""
}

func parseCompleteItemAnswer(out []byte) (completeItemAnswer, error) {
	var answer completeItemAnswer
	decoder := json.NewDecoder(bytes.NewReader(out))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&answer); err != nil {
		return completeItemAnswer{}, err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return completeItemAnswer{}, fmt.Errorf("hook must print exactly one JSON object")
	}
	return answer, nil
}

type completionSteps interface {
	CompleteItem(context.Context, string, string, string, definition.Definition) (bool, error)
}

type evaluatorCompletionSteps interface {
	RunCompleteItemHook(context.Context, string, string, string, definition.Definition) (completeItemAnswer, bool, error)
}

// ConfigureNonLanding is called when a definition completes without landing.
func (s *ProcessSteps) ConfigureNonLanding() {
	s.nonLanding = true
}

// RunCompleteItemHook executes the definition's complete-item hook outside any
// store transaction and returns its parsed answer without moving the item.
func (s *ProcessSteps) RunCompleteItemHook(ctx context.Context, itemID, runID, artifactDir string, d definition.Definition) (completeItemAnswer, bool, error) {
	fault := func(err error) (completeItemAnswer, bool, error) {
		return completeItemAnswer{}, false, &completionFault{ReasonCompleteItemFault, err.Error()}
	}
	if d.Hooks == nil || !slices.Contains(d.Hooks.Names, "complete-item") {
		return fault(fmt.Errorf("definition %s has no complete-item hook", d.Name))
	}
	// Paths are caller-relative until the hook changes directories. Pass absolute
	// paths so the hook and the state utility address the same root and store.
	root, err := filepath.Abs(s.Root)
	if err != nil {
		return fault(err)
	}
	db, err := filepath.Abs(s.Store)
	if err != nil {
		return fault(err)
	}
	if artifactDir == "" {
		artifactDir = RunDir(root, runID)
	}
	absArtifactDir, err := filepath.Abs(artifactDir)
	if err != nil {
		return fault(err)
	}
	resolvedHooks := setupcheck.ResolveHookArgv(s.CharterDir, d.Hooks)
	argv := append(append([]string{}, resolvedHooks.Argv...), "complete-item", "--item", itemID, "--run", runID, "--store", db, "--root", root, "--artifact-dir", absArtifactDir)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = root
	childSpec(append(withoutProcessEnv(s.baseEnv(), "TILLR_NON_LANDING"), "TILLR_NON_LANDING=1"), s.LaneRoot).Apply(cmd)
	var stderr stderrTail
	cmd.Stderr = &stderr
	started := time.Now().UnixMilli()
	out, err := cmd.Output()
	if spanErr := s.recordStep(runID, stepSpan("complete-item", argv, cmd, started, stderr.String())); spanErr != nil {
		return completeItemAnswer{}, false, spanErr
	}
	if ctx.Err() != nil {
		return completeItemAnswer{}, false, ctx.Err()
	}
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			if exit.ExitCode() == 1 && len(bytes.TrimSpace(out)) > 0 {
				if answer, parseErr := parseCompleteItemAnswer(out); parseErr == nil && answer.isDecline() {
					return answer, false, nil
				}
			}
			detail := fmt.Sprintf("complete-item hook %s exited %d", d.Hooks.Argv[0], exit.ExitCode())
			if msg := strings.TrimSpace(stderr.String()); msg != "" {
				detail += ": " + msg
			}
			return fault(errors.New(detail))
		}
		detail := fmt.Sprintf("complete-item hook %s failed: %v", d.Hooks.Argv[0], err)
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			detail += ": " + msg
		}
		return fault(errors.New(detail))
	}
	answer, err := parseCompleteItemAnswer(out)
	if err != nil {
		return fault(fmt.Errorf("complete-item hook %s answer: %w", d.Hooks.Argv[0], err))
	}
	if answer.Complete != nil && !*answer.Complete {
		if !answer.isDecline() {
			return fault(fmt.Errorf("complete-item hook %s declined answer must name a nonblank reason and no state or resolves_via", d.Hooks.Argv[0]))
		}
		return answer, false, nil
	}
	if strings.TrimSpace(answer.State) == "" || strings.TrimSpace(answer.Reason) == "" {
		return fault(fmt.Errorf("complete-item hook %s must name a state and a nonblank reason", d.Hooks.Argv[0]))
	}
	return answer, true, nil
}

// CompleteItem calls the definition outside any store transaction. The state
// subprocess alone checks verdict receipts and moves the item in one write.
func (s *ProcessSteps) CompleteItem(ctx context.Context, itemID, runID, artifactDir string, d definition.Definition) (bool, error) {
	fault := func(err error) (bool, error) { return false, &completionFault{ReasonCompleteItemFault, err.Error()} }
	answer, done, err := s.RunCompleteItemHook(ctx, itemID, runID, artifactDir, d)
	if err != nil || !done {
		return done, err
	}
	if !d.IsFinished(answer.State) || strings.TrimSpace(answer.Reason) == "" {
		return fault(fmt.Errorf("complete-item hook %s must name a finished state and a nonblank reason", d.Hooks.Argv[0]))
	}
	args := []string{"--reason", answer.Reason, "--by", "definition:" + d.Name}
	if answer.Complete == nil || !*answer.Complete {
		args = append([]string{"--require-verdicts"}, args...)
	}
	if answer.ResolvesVia != "" {
		args = append(args, "--resolves-via", answer.ResolvesVia)
	}
	if err := s.itemState(ctx, itemID, runID, answer.State, args); err != nil {
		var rejection *completionFault
		if errors.As(err, &rejection) {
			return false, err
		}
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		return fault(err)
	}
	return true, nil
}

// settleHookGroup settles an ended non-landing parallel group once, without
// Git boundary or candidate policy. Each run gets its spend receipt, reader
// outputs are validated and recorded as node_artifacts, and the workflow
// advances to any ready downstream node; complete-item runs only when no
// downstream node remains.
func (l *Loop) settleHookGroup(ctx context.Context, work *pendingWork, result *LoopResult, timing *PassTiming, watched []string) laneOutcome {
	d := work.Decision
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return laneOutcome{err: err}
	}
	nodes := parallelNodes(d)
	recs := make([]run.Record, len(nodes))
	logs := make([]string, len(nodes))
	var spend []run.Record
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		for i, node := range nodes {
			rec, err := terminalRecord(r, node.RunRequest.RunID)
			if err != nil {
				return err
			}
			if rec == nil {
				return fmt.Errorf("parallel node %s has no terminal record", node.RunRequest.RunID)
			}
			recs[i] = *rec
			logs[i] = logTail(rec.ArtifactRefs)
		}
		if d.RunRequest != nil && d.RunRequest.ReadOnlyGroup != "" {
			rows, err := r.Query(`SELECT run_id FROM read_only_runs WHERE group_id=?`, d.RunRequest.ReadOnlyGroup)
			if err != nil {
				return err
			}
			var ids []string
			for rows.Next() {
				var id string
				if err = rows.Scan(&id); err != nil {
					rows.Close()
					return err
				}
				ids = append(ids, id)
			}
			err = rows.Err()
			rows.Close()
			if err != nil {
				return err
			}
			for _, id := range ids {
				rec, err := terminalRecord(r, id)
				if err != nil {
					return err
				}
				if rec != nil {
					spend = append(spend, *rec)
				}
			}
		}
		return nil
	})
	s.Close()
	if err != nil {
		return laneOutcome{err: err}
	}
	if len(spend) == 0 {
		spend = recs
	}
	for _, rec := range spend {
		if err := l.recordSettlementSpend(ctx, timing.TickID, work.LoopID, rec); err != nil {
			return laneOutcome{err: err}
		}
		l.countSettledSpend(result, rec, work.LoopID)
	}
	if handled, outcome := l.checkHookGroupReadOnlyBoundary(ctx, d, nodes, result); handled {
		return outcome
	}
	failed, retry, infraRetry := false, false, false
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
		retry = retry || strings.HasPrefix(outcome, "workflow-node-")
		infraRetry = infraRetry || outcome == "workflow-node-restart"
		failed = failed || outcome == "failed" || outcome == "fault" || outcome == "blocked" || outcome == "unjudged" || outcome == "refused"
	}
	if handled, outcome := l.checkHookGroupReadOnlyBoundary(ctx, d, nodes, result); handled {
		return outcome
	}
	if failed {
		if stop := l.abandon(ctx, d.LaneID, d.RunRequest.RunID, "", "read-only nodes failed"); stop != "" {
			return laneOutcome{err: retainedAfter(d.LaneID, stop)}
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
	next, err := l.nextWorkflowNode(ctx, d)
	if err != nil {
		return laneOutcome{err: err}
	}
	if next >= 0 {
		return laneOutcome{err: l.advanceNode(ctx, d, work.BaseSHA, filepath.Join(RunDir(l.cfg.Root, d.RunRequest.RunID), "node-report.md"))}
	}
	outcome := l.settleHook(ctx, d, result)
	if terminal := asItemTerminal(outcome.err); terminal != nil {
		outcome.err = l.settleTerminalItem(ctx, work, terminal)
	} else if outcome.err == nil && outcome.stop == "" {
		outcome.err = l.markExamined(ctx, d)
	}
	return outcome
}

func (l *Loop) checkHookGroupReadOnlyBoundary(ctx context.Context, d Decision, nodes []Decision, result *LoopResult) (bool, laneOutcome) {
	if !l.nonLanding || d.RunRequest == nil || len(nodes) == 0 || isParallelWriterDecision(nodes[0]) {
		return false, laneOutcome{}
	}
	target := l.plainWorkingTarget(d)
	violations, restored, err := l.checkPlainReadOnlyTarget(ctx, d.RunRequest.RunID, target)
	if err != nil {
		return true, laneOutcome{err: err}
	}
	if len(violations) == 0 {
		return false, laneOutcome{}
	}
	for _, node := range nodes {
		if err := l.nodeOutcome(ctx, node, "refused"); err != nil {
			return true, laneOutcome{err: err}
		}
	}
	detail := fmt.Sprintf("%s: parallel read_only group violated its worktree boundary (%s)", ScopeEscape, violations[0].Detail)
	if !restored {
		detail += " (restore failed)"
	}
	c := Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: d.RunRequest.RunID, Worktree: target, RefusalDetail: detail}
	if err := l.refuse(ctx, c, result, RefusalFence); err != nil {
		return true, laneOutcome{err: err}
	}
	if stop := l.abandon(ctx, d.LaneID, d.RunRequest.RunID, "", detail); stop != "" {
		return true, laneOutcome{err: retainedAfter(d.LaneID, stop)}
	}
	return true, laneOutcome{err: l.markExamined(ctx, d)}
}

func (l *Loop) isReadOnlyHookStage(d Decision) bool {
	if d.Workflow == nil {
		return false
	}
	if !l.nonLanding && workflowCandidatePolicy(d.Workflow) != "no_commit" {
		return false
	}
	if d.NodeIndex >= 0 && d.NodeIndex < len(d.Workflow.Stages) && d.Workflow.Stages[d.NodeIndex].Access == "read_only" {
		return true
	}
	return d.RunRequest != nil && d.RunRequest.Access == "read_only"
}

func (l *Loop) declineHook(ctx context.Context, d Decision, result *LoopResult, detail string) laneOutcome {
	c := Candidate{ItemID: d.ItemID, RunID: d.RunRequest.RunID, LaneID: d.LaneID}
	if l.isReadOnlyHookStage(d) {
		if strings.TrimSpace(detail) == "" {
			detail = "complete-item returned complete: false"
		}
		return laneOutcome{err: l.holdItemFault(ctx, c, ReasonCompleteItemDeclined, detail)}
	}
	// A negative hook answer follows the existing no-candidate refusal rule,
	// without calling a candidate program or cleaning a Git worktree.
	return laneOutcome{err: l.refuse(ctx, c, result, RefusalNoOp)}
}

func (l *Loop) settleHook(ctx context.Context, d Decision, result *LoopResult) laneOutcome {
	// Recovery reads the item before invoking the hook: a committed finished move
	// is the durable completion receipt even if the loop never wrote its records.
	if err := l.checkItemTerminal(ctx, d.ItemID, "complete-item"); err != nil {
		return laneOutcome{err: err}
	}
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return laneOutcome{err: err}
	}
	var declared definition.Definition
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		rec, err := definition.ForReader(r)
		if err == nil {
			declared = rec.Parsed
		}
		return err
	})
	s.Close()
	if err != nil {
		return laneOutcome{err: err}
	}
	steps, ok := l.cfg.Steps.(completionSteps)
	if !ok {
		return laneOutcome{err: Usagef("hook completion requires a complete-item step")}
	}
	artifactDir := l.laneDirPath(d.LaneID)
	if d.RunRequest != nil && d.RunRequest.ReadOnlyGroup != "" {
		artifactDir = run.NodeDir(artifactDir, d.RunRequest.RunID)
	}
	if slot := evaluatorSlot(d.Workflow); slot != "" {
		if hookSteps, ok := l.cfg.Steps.(evaluatorCompletionSteps); ok {
			return l.settleHookWithEvaluator(ctx, d, slot, artifactDir, declared, hookSteps, result)
		}
	}
	if hookSteps, ok := l.cfg.Steps.(evaluatorCompletionSteps); ok && l.isReadOnlyHookStage(d) {
		answer, done, err := hookSteps.RunCompleteItemHook(ctx, d.ItemID, d.RunRequest.RunID, artifactDir, declared)
		if err != nil {
			var fault *completionFault
			if !errors.As(err, &fault) {
				return laneOutcome{err: err}
			}
			c := Candidate{ItemID: d.ItemID, RunID: d.RunRequest.RunID, LaneID: d.LaneID}
			return laneOutcome{err: l.holdItemFault(ctx, c, fault.reason, fault.detail)}
		}
		if !done {
			return l.declineHook(ctx, d, result, answer.Reason)
		}
		return l.applyHookCompletion(ctx, d, declared, answer, nil)
	}
	done, err := steps.CompleteItem(ctx, d.ItemID, d.RunRequest.RunID, artifactDir, declared)
	if err != nil {
		var fault *completionFault
		if !errors.As(err, &fault) {
			return laneOutcome{err: err}
		}
		c := Candidate{ItemID: d.ItemID, RunID: d.RunRequest.RunID, LaneID: d.LaneID}
		return laneOutcome{err: l.holdItemFault(ctx, c, fault.reason, fault.detail)}
	}
	if !done {
		return l.declineHook(ctx, d, result, "")
	}
	l.signalCIWatchWake()
	return laneOutcome{}
}

func (l *Loop) settleHookWithEvaluator(ctx context.Context, d Decision, slot, artifactDir string, declared definition.Definition, hookSteps evaluatorCompletionSteps, result *LoopResult) laneOutcome {
	var evalRunID, evalOutcome string
	if err := l.readStore(ctx, func(r *store.Reader) error {
		source, err := nodeSourceAttempt(r, d.ItemID, d.Attempt, slot)
		if err != nil {
			return err
		}
		err = r.QueryRow(`SELECT run_id, outcome FROM node_runs WHERE item_id=? AND attempt=? AND node_id=?`, d.ItemID, source, slot).Scan(&evalRunID, &evalOutcome)
		if errors.Is(err, sql.ErrNoRows) {
			evalOutcome = "skipped"
			return nil
		}
		return err
	}); err != nil {
		return laneOutcome{err: err}
	}
	var receipt *JudgeReceipt
	if evalOutcome != "skipped" && evalRunID != "" {
		raw, err := os.ReadFile(filepath.Join(RunDir(l.cfg.Root, evalRunID), judgeReceiptFile))
		if err != nil {
			c := Candidate{ItemID: d.ItemID, RunID: d.RunRequest.RunID, LaneID: d.LaneID}
			return laneOutcome{err: l.holdItemFault(ctx, c, ReasonCompleteItemFault, fmt.Sprintf("reading evaluator receipt %s: %v", evalRunID, err))}
		}
		receipt = &JudgeReceipt{}
		if err := json.Unmarshal(raw, receipt); err != nil {
			c := Candidate{ItemID: d.ItemID, RunID: d.RunRequest.RunID, LaneID: d.LaneID}
			return laneOutcome{err: l.holdItemFault(ctx, c, ReasonCompleteItemFault, fmt.Sprintf("decoding evaluator receipt %s: %v", evalRunID, err))}
		}
	}
	answer, done, err := hookSteps.RunCompleteItemHook(ctx, d.ItemID, d.RunRequest.RunID, artifactDir, declared)
	if err != nil {
		var fault *completionFault
		if !errors.As(err, &fault) {
			return laneOutcome{err: err}
		}
		c := Candidate{ItemID: d.ItemID, RunID: d.RunRequest.RunID, LaneID: d.LaneID}
		return laneOutcome{err: l.holdItemFault(ctx, c, fault.reason, fault.detail)}
	}
	if !done {
		return l.declineHook(ctx, d, result, answer.Reason)
	}
	return l.applyHookCompletion(ctx, d, declared, answer, receipt)
}

func (l *Loop) applyHookCompletion(ctx context.Context, d Decision, declared definition.Definition, answer completeItemAnswer, receipt *JudgeReceipt) laneOutcome {
	db, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return laneOutcome{err: err}
	}
	err = db.WriteTx(ctx, func(tx *store.Tx) error {
		now := l.cfg.Now()
		if err := refuseTerminalItem(tx.Reader(), d.ItemID, "complete-item"); err != nil {
			return err
		}
		if receipt != nil {
			opts := receipt.Options
			opts.At = now
			if _, err := item.RecordJudge(ctx, tx, receipt.Raw, opts); err != nil {
				return err
			}
		}
		_, kind, _ := readItemStateAndKind(tx.Reader(), d.ItemID)
		requireVerdicts := lifecycleFor(declared, kind).IsFinished(answer.State) && (answer.Complete == nil || !*answer.Complete)
		_, err := item.SetStateWithReceipt(ctx, tx, d.ItemID, answer.State, now, item.MoveReceipt{
			Reason:          answer.Reason,
			By:              "definition:" + declared.Name,
			ResolvesVia:     answer.ResolvesVia,
			RequireVerdicts: requireVerdicts,
		})
		return err
	})
	db.Close()
	if err != nil {
		if rej, ok := item.RejectionOf(err); ok {
			reason := ReasonCompleteItemFault
			if rej.Rule == ReasonCriteriaUnjudged {
				reason = ReasonCriteriaUnjudged
			}
			c := Candidate{ItemID: d.ItemID, RunID: d.RunRequest.RunID, LaneID: d.LaneID}
			return laneOutcome{err: l.holdItemFault(ctx, c, reason, rej.Error())}
		}
		return laneOutcome{err: err}
	}
	l.signalCIWatchWake()
	switch answer.State {
	case "closed":
		l.runLifecycleHooks(context.WithoutCancel(ctx), LifecycleHookClose, d.ItemID, answer.State, "")
	case StateBlocked:
		l.runLifecycleHooks(context.WithoutCancel(ctx), LifecycleHookBlocked, d.ItemID, answer.State, "")
	}
	return laneOutcome{}
}
