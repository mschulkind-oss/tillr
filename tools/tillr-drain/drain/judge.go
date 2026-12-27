package drain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/criterionsupersession"
	"github.com/mschulkind-oss/tillr-drain/internal/joinmerge"
	internalplanner "github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-drain/internal/shimbypass"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	judgeRequestKind = "drain.judge.request"
	judgeReceiptFile = "judge.json"
	evalOutputFile   = "eval.output"
)

var (
	errJudgeBackendHeld = errors.New("judge settlement waits for an open review backend")
	errJudgePaused      = errors.New("judge run paused; resumes when a lane frees")
)

func checkCarriedJudgePreservesTree(ctx context.Context, repo string, receipt *JudgeReceipt, targetBase, candidateHead string) (bool, error) {
	if repo == "" || receipt == nil || receipt.Options.Head == "" || targetBase == "" || candidateHead == "" {
		return false, nil
	}
	judgedBase := receipt.JudgedBase
	if judgedBase == "" {
		inferred, ok, err := joinmerge.InferPreUpgradeJudgedBase(ctx, repo, receipt.Options.Head, targetBase)
		if err != nil || !ok {
			return false, err
		}
		judgedBase = inferred
	}
	return joinmerge.RebasePreservesTree(ctx, repo, judgedBase, receipt.Options.Head, targetBase, candidateHead)
}

func bindSavedJudge(ctx context.Context, r *store.Reader, repo string, c Candidate, receipt *JudgeReceipt, options *item.JudgeOptions) error {
	if options.EvaluatedDigest != "" || c.EvaluatedDigest != "" {
		if options.ItemID != c.ItemID || options.EvaluatedDigest != c.EvaluatedDigest || receipt.Request.ItemID != c.ItemID {
			return item.Rejectionf("evaluator-binding", c.ItemID, "saved judgment belongs to a different item or candidate")
		}
		return nil
	}
	head := c.HeadSHA
	if c.WorkerHeadSHA != "" {
		head = c.WorkerHeadSHA
	}
	if options.ItemID != c.ItemID || receipt.Request.ItemID != c.ItemID {
		return item.Rejectionf("evaluator-binding", c.ItemID, "saved judgment belongs to a different item or candidate")
	}
	if options.Head != head {
		if c.RebasedFromHead == "" || options.Head != c.RebasedFromHead {
			return item.Rejectionf("evaluator-candidate", c.ItemID, "saved judgment belongs to a different item or candidate")
		}
		preserves, err := checkCarriedJudgePreservesTree(ctx, repo, receipt, c.BaseSHA, head)
		if err != nil {
			return err
		}
		if !preserves {
			return item.Rejectionf("evaluator-candidate", c.ItemID, "saved judgment belongs to a different candidate")
		}
	}
	if options.EvaluatorBinding != (item.EvaluatorBinding{}) || !receipt.Legacy {
		return nil // Intake checks the supplied binding against the persisted graph.
	}
	binding, err := item.ReadEvaluatorBinding(r, c.ItemID)
	if err != nil {
		return err
	}
	node := receipt.Request.NodeID
	if node == "" {
		_, _, graph, err := item.ReadWorkflowSelection(r, c.ItemID)
		if err != nil {
			return err
		}
		node = compatibilityReviewSlot(graph)
	}
	if node != binding.EvaluatorNode {
		return item.Rejectionf("evaluator-binding", c.ItemID, "legacy receipt does not match workflow %q evaluator %q", binding.Workflow, binding.EvaluatorNode)
	}
	options.EvaluatorBinding = binding
	return nil
}

func (l *Loop) judgeCandidate(ctx context.Context, c Candidate, result *LoopResult) (Candidate, bool, error) {
	allowSettledGate := false
	if procSteps, isProc := l.cfg.Steps.(*ProcessSteps); isProc && procSteps.hasSettledDetachedGate(c) {
		allowSettledGate = true
	}
	if !allowSettledGate {
		if pending, err := l.runDispatchHeld(ctx); pending || err != nil {
			if err != nil {
				return c, false, err
			}
			return c, false, errRestartPending
		}
	}
	var mode, compatibilityNode string
	db, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return c, false, err
	}
	err = db.ReadTx(ctx, func(r *store.Reader) error {
		row, found, err := readItemByID(r, c.ItemID)
		if err != nil {
			return err
		}
		if found {
			mode = row.JudgeMode
		}
		_, _, graph, err := item.ReadWorkflowSelection(r, c.ItemID)
		compatibilityNode = compatibilityReviewSlot(graph)
		if compatibilityNode != "" {
			mode = "agent"
		}
		return err
	})
	db.Close()
	if err != nil {
		return c, false, err
	}
	receiptPath := filepath.Join(RunDir(l.cfg.Root, c.RunID), judgeReceiptFile)
	if mode != "agent" && c.Evaluator == nil && c.Judge == nil {
		if _, err := os.Stat(receiptPath); os.IsNotExist(err) {
			return c, true, nil
		} else if err != nil {
			return c, false, err
		}
	}
	if !allowSettledGate {
		if pending, err := l.runDispatchHeld(ctx); pending || err != nil {
			if err != nil {
				return c, false, err
			}
			return c, false, errRestartPending
		}
	}
	receipt := c.Judge
	if receipt == nil {
		raw, readErr := os.ReadFile(receiptPath)
		if readErr == nil {
			receipt = &JudgeReceipt{}
			if err = json.Unmarshal(raw, receipt); err != nil {
				return c, false, err
			}
		} else if !os.IsNotExist(readErr) {
			return c, false, readErr
		}
	}
	var binding item.EvaluatorBinding
	if err := l.readStore(ctx, func(r *store.Reader) error {
		var err error
		binding, err = item.ReadEvaluatorBinding(r, c.ItemID)
		return err
	}); err != nil {
		return c, false, l.holdJudge(ctx, c, judgeRunID(c.RunID), ReasonJudgeUnreadable, err.Error(), result)
	}
	if c.Evaluator != nil && (c.Evaluator.NodeID != binding.EvaluatorNode || c.Workflow != binding.Workflow) {
		return c, false, l.holdJudge(ctx, c, c.Evaluator.RunID, ReasonJudgeUnreadable, "workflow evaluator does not match its persisted selection", result)
	}
	if receipt == nil && c.Evaluator == nil && compatibilityNode != binding.EvaluatorNode {
		detail := fmt.Sprintf("workflow %q must dispatch its evaluator %q; no compatibility review is selected", binding.Workflow, binding.EvaluatorNode)
		return c, false, l.holdJudge(ctx, c, judgeRunID(c.RunID), ReasonJudgeUnreadable, detail, result)
	}
	buildHash, err := l.build.Hash()
	if err != nil {
		return c, false, err
	}
	var replacementRequest *run.Request
	var replacementSession string
	var resumedRequest *run.Request
	workerHead := c.HeadSHA
	if c.WorkerHeadSHA != "" {
		workerHead = c.WorkerHeadSHA
	}
	// A landing candidate carries its workflow evaluator's receipt without its
	// non-serialized Evaluator request. Restore that identity when re-judging or
	// recovering an explicit workflow evaluator so a not-done verdict takes the
	// verify-not-done path back to the builder rather than holding as eval-failed.
	restoreWorkflowEvaluator := func(r *JudgeReceipt, req *run.Request) {
		if r != nil {
			if len(c.Writers) == 0 {
				c.Writers = r.Writers
			}
			if len(c.Producers) == 0 {
				c.Producers = r.Producers
			}
			if len(c.EvaluatorInputs) == 0 {
				c.EvaluatorInputs = r.Inputs
			}
			if c.EvaluatorTask == "" {
				c.EvaluatorTask = r.EvaluatorTask
			}
		}
		if c.Evaluator == nil && req != nil && compatibilityNode != binding.EvaluatorNode && req.NodeID == binding.EvaluatorNode && req.Workflow == binding.Workflow {
			evalReq := *req
			c.Evaluator = &evalReq
			if c.Workflow == "" {
				c.Workflow = evalReq.Workflow
			}
		}
	}
	carriedOver := false
	if receipt != nil && c.RebasedFromHead != "" && receipt.Options.ItemID == c.ItemID && receipt.Options.Head == c.RebasedFromHead && receipt.Options.Head != workerHead {
		var diskReceipt *JudgeReceipt
		if c.Judge != nil {
			if raw, readErr := os.ReadFile(receiptPath); readErr == nil {
				var decoded JudgeReceipt
				if err := json.Unmarshal(raw, &decoded); err != nil {
					return c, false, err
				}
				if decoded.Options.ItemID == c.ItemID && decoded.Options.Head == workerHead {
					diskReceipt = &decoded
				}
			} else if !os.IsNotExist(readErr) {
				return c, false, readErr
			}
		}
		if diskReceipt != nil {
			receipt = diskReceipt
			c.Judge = diskReceipt
		} else {
			needFresh := len(receipt.Raw) == 0
			if !needFresh && !l.nonLanding {
				repo := l.cfg.Root
				if repo == "" {
					repo = c.Worktree
				}
				judgedBase := receipt.JudgedBase
				if judgedBase == "" {
					inferred, ok, err := joinmerge.InferPreUpgradeJudgedBase(ctx, repo, receipt.Options.Head, c.BaseSHA)
					if err != nil {
						return c, false, err
					}
					if ok {
						judgedBase = inferred
					} else {
						needFresh = true
					}
				}
				if !needFresh {
					preserves, err := joinmerge.RebasePreservesTree(ctx, repo, judgedBase, receipt.Options.Head, c.BaseSHA, workerHead)
					if err != nil {
						return c, false, err
					}
					if preserves {
						carriedOver = true
					} else {
						needFresh = true
					}
				}
			}
			if needFresh {
				if c.Evaluator == nil {
					open, err := l.recordedBackendOpen(ctx, receipt.Request.Backend)
					if err != nil {
						return c, false, err
					}
					if !open {
						return c, false, fmt.Errorf("%w: backend %s", errJudgeBackendHeld, receipt.Request.Backend)
					}
				}
				req := receipt.Request
				nextID, err := l.nextUnusedJudgeRunID(ctx, req.RunID, "fresh")
				if err != nil {
					return c, false, err
				}
				req.RunID = nextID
				req = l.refreshJudgeRequest(req)
				req.SessionTurn, req.ResumePrompt = false, ""
				restoreWorkflowEvaluator(receipt, &req)
				replacementRequest = &req
				receipt = nil
				c.Judge = nil
				l.reportf("loop: re-judging %s after pre-gate rebase onto %s (previous judgment was for %s)\n",
					c.ItemID, shortSHA(c.BaseSHA), shortSHA(c.RebasedFromHead))
			}
		}
	}
	if receipt != nil {
		restoreWorkflowEvaluator(receipt, &receipt.Request)
	}
	if receipt != nil && len(receipt.Raw) == 0 {
		var rec *run.Record
		db, err := store.OpenRead(ctx, l.cfg.Store)
		if err != nil {
			return c, false, err
		}
		err = db.ReadTx(ctx, func(r *store.Reader) error {
			var err error
			rec, err = activeJudgeTerminalRecord(r, receipt.Request.RunID)
			return err
		})
		db.Close()
		if err != nil {
			return c, false, err
		}
		var liveFaces []*runFaceOwner
		if rec == nil && l.cfg.Restart != nil {
			here, err := l.currentLoopOwner()
			if err != nil {
				return c, false, err
			}
			liveFaces, err = liveRunFaces(l.cfg.Store, receipt.Request.RunID, here)
			if err != nil {
				return c, false, err
			}
			if len(liveFaces) == 0 {
				db, err := store.OpenRead(ctx, l.cfg.Store)
				if err != nil {
					return c, false, err
				}
				err = db.ReadTx(ctx, func(r *store.Reader) error {
					var err error
					rec, err = activeJudgeTerminalRecord(r, receipt.Request.RunID)
					return err
				})
				db.Close()
				if err != nil {
					return c, false, err
				}
			}
		}
		evalPath := l.judgeEvalOutputPath(c.LaneID, receipt.Request.RunID)
		_, evalStatErr := os.Stat(evalPath)
		evalMissing := os.IsNotExist(evalStatErr)
		if evalStatErr != nil && !evalMissing {
			return c, false, evalStatErr
		}
		quotaRefusal := rec != nil && judgeQuotaRefusal(*rec)
		if evalMissing && rec != nil && (quotaRefusal || judgeBackendFailure(c, *rec, logTail(rec.ArtifactRefs))) {
			if quotaRefusal {
				if err := l.recordBackendWindow(ctx, *rec); err != nil {
					return c, false, err
				}
			} else if err := l.holdJudgeInfrastructure(ctx, c, receipt, *rec, logTail(rec.ArtifactRefs)); err != nil {
				return c, false, err
			}
			req := receipt.Request
			req.RunID = markRunID(req.RunID, "restart")
			req, move, open, err := l.resolveJudgeRequest(ctx, req)
			if err != nil {
				return c, false, err
			}
			if !open {
				return c, false, fmt.Errorf("%w: backend %s", errJudgeBackendHeld, req.Backend)
			}
			if move != nil {
				if err := recordBackendMove(ctx, l.cfg.Store, *move, l.cfg.Now().UTC()); err != nil {
					return c, false, err
				}
			}
			req.SessionTurn, req.ResumePrompt = false, ""
			if !quotaRefusal && move == nil && receipt.JudgeSession != "" && canResumeInfrastructure(rec, &req) {
				replacementSession = receipt.JudgeSession
				req.SessionTurn = true
				req.ResumePrompt = "The backend has recovered. Continue reviewing the same candidate and write the verdict."
			}
			replacementRequest = &req
			receipt = nil
		} else if evalMissing && rec != nil && rec.State == run.StatePaused && (rec.EndCause == run.EndRestart || rec.EndCause == "") && !quotaRefusal {
			req, move, open, err := l.resolveJudgeRequest(ctx, receipt.Request)
			if err != nil {
				return c, false, err
			}
			prepareJudgeRequestAccessAndGroup(&req)
			if c.Evaluator == nil && !open {
				return c, false, fmt.Errorf("%w: backend %s", errJudgeBackendHeld, req.Backend)
			}
			if move != nil {
				if err := recordBackendMove(ctx, l.cfg.Store, *move, l.cfg.Now().UTC()); err != nil {
					return c, false, err
				}
			}
			if len(c.Writers) == 0 {
				c.Writers = receipt.Writers
			}
			if len(c.Producers) == 0 {
				c.Producers = receipt.Producers
			}
			if len(c.EvaluatorInputs) == 0 {
				c.EvaluatorInputs = receipt.Inputs
			}
			if c.EvaluatorTask == "" {
				c.EvaluatorTask = receipt.EvaluatorTask
			}
			judgeSession := receipt.JudgeSession
			if judgeSession == "" {
				judgeSession = judgeSessionFromActor(receipt.Options.Actor)
			}
			if !l.nonLanding {
				if detail := l.laneTipMismatch(ctx, c); detail != "" {
					return c, false, l.holdJudge(ctx, c, receipt.Request.RunID, ReasonJudgeUnreadable, detail, result)
				}
			}
			receipt.Request = req
			if err := l.stageJudge(ctx, c, receipt, judgeSession); err != nil {
				return c, false, err
			}
			req = receipt.Request
			req.Resume = true
			req.SessionTurn, req.ResumePrompt, req.FreshSession = false, "", move != nil
			if move != nil {
				req.ResumePrompt = fmt.Sprintf("The earlier judge session ran on %s, and the active profile moved seat %s to %s. Continue reviewing the same candidate in a fresh session and write the verdict.", move.FromBackend, move.Seat, move.ToBackend)
			}
			resumedRequest = &req
		} else if evalMissing && rec != nil && ClassifyAttempt(*rec, logTail(rec.ArtifactRefs)) == AttemptInterrupted {
			req := receipt.Request
			req.RunID = markRunID(req.RunID, "interrupted")
			req, move, open, err := l.resolveJudgeRequest(ctx, req)
			if err != nil {
				return c, false, err
			}
			if c.Evaluator == nil && !open {
				return c, false, fmt.Errorf("%w: backend %s", errJudgeBackendHeld, req.Backend)
			}
			if move != nil {
				if err := recordBackendMove(ctx, l.cfg.Store, *move, l.cfg.Now().UTC()); err != nil {
					return c, false, err
				}
			}
			replacementRequest = &req
			receipt = nil
		} else if l.cfg.Restart != nil {
			// A finished judge's output is retained, and a live judge or re-judgment
			// run continues across restarts so the new loop adopts its terminal record
			// and verdict. Only an interrupted or vanished session is repeated, never
			// translated into a failure or a spent attempt.
			missing := rec == nil && receipt.Build == buildHash && len(liveFaces) == 0
			interrupted := receipt.Build != buildHash && ((rec == nil && len(liveFaces) == 0) || (rec != nil && rec.State != run.StatePaused && (rec.EndCause == run.EndSignal || rec.EndCause == run.EndLeaseReclaimed || rec.EndCause == run.EndRestart)))
			if interrupted || missing {
				if err := l.interruptBuildRun(receipt.Request.RunID); err != nil {
					return c, false, err
				}
				_, err := restartWork(ctx, l, func(child context.Context) (struct{}, error) {
					return struct{}{}, l.awaitBuildReader(child, receipt.Request.RunID)
				})
				if err != nil {
					return c, false, err
				}
				req := receipt.Request
				if !missing {
					req.RunID = markRunID(req.RunID, "restart")
				}
				req, move, _, err := l.resolveJudgeRequest(ctx, req)
				if err != nil {
					return c, false, err
				}
				if move != nil {
					if err := recordBackendMove(ctx, l.cfg.Store, *move, l.cfg.Now().UTC()); err != nil {
						return c, false, err
					}
				}
				replacementRequest = &req
				receipt = nil
			}
		}
	}
	handedOffGroup := ""
	restoreJudgeLease := func() {
		if handedOffGroup != "" && !l.isRestartReplaced() {
			_ = l.restorePostGateLaneLease(context.WithoutCancel(ctx), c, handedOffGroup)
			handedOffGroup = ""
		}
	}
	defer restoreJudgeLease()
	seenErrors := map[string]bool{}
	// selfJudgeRetried is true once this judge lineage has spent its one retry after a
	// refusal for self-judging; it is persisted on every receipt the lineage writes.
	selfJudgeRetried := receipt != nil && receipt.SelfJudgeRetried
	for {
		var executionError error
		var judgeRec run.Record
		var judgeLog string
		resumedRun := false
		if resumedRequest != nil {
			resumedRun = true
			req := *resumedRequest
			resumedRequest = nil
			prepareJudgeRequestAccessAndGroup(&req)
			if req.ReadOnlyGroup != "" {
				handedOff, hErr := l.handoffPostGateLaneLease(ctx, c, req.ReadOnlyGroup)
				if hErr != nil {
					return c, false, hErr
				}
				if handedOff {
					handedOffGroup = req.ReadOnlyGroup
				}
			}
			rec, log, runErr := l.runRestartable(ctx, req)
			if errors.Is(runErr, errRestartPending) {
				handedOffGroup = ""
				return c, false, runErr
			}
			if runErr != nil {
				if ctx.Err() != nil {
					return c, false, ctx.Err()
				}
				executionError = runErr
			}
			judgeRec, judgeLog = rec, log
			l.countSpend(result, rec)
		} else if receipt == nil {
			req := c.Evaluator
			fromReplacement := replacementRequest != nil
			if fromReplacement {
				req = replacementRequest
				replacementRequest = nil
			}
			if req == nil {
				policy := l.currentPolicy()
				if policy == nil {
					return c, false, l.holdJudge(ctx, c, judgeRunID(c.RunID), ReasonJudgeUnreadable, "agent judge requires the review seat", result)
				}
				seat := policy.SeatList("review")
				if len(seat) == 0 {
					return c, false, l.holdJudge(ctx, c, judgeRunID(c.RunID), ReasonJudgeUnreadable, "agent judge requires the review seat", result)
				}
				req = policy.Request(c.ItemID, c.LaneID, judgeRunID(c.RunID), seat[0])
				if req != nil {
					req.Seat = "review"
					req.Workflow = binding.Workflow
					req.NodeID = binding.EvaluatorNode
					req.Node = "judge"
					if c.Request != nil && c.Request.Attempt > 0 {
						req.Attempt = c.Request.Attempt
					} else if attempt := attemptFromRunID(c.ItemID, c.RunID); attempt > 0 {
						req.Attempt = attempt
					}
				}
			}
			if req == nil {
				return c, false, Usagef("cannot build review request")
			}
			// Legacy compatibility requests did not stamp a graph node on the
			// transport. Do not similarly adopt a different explicit evaluator.
			if req.NodeID == "" && compatibilityNode == binding.EvaluatorNode {
				req.NodeID, req.Workflow = binding.EvaluatorNode, binding.Workflow
			}
			if req.NodeID != binding.EvaluatorNode || req.Workflow != binding.Workflow {
				detail := fmt.Sprintf("review request does not match workflow %q evaluator %q", binding.Workflow, binding.EvaluatorNode)
				return c, false, l.holdJudge(ctx, c, req.RunID, ReasonJudgeUnreadable, detail, result)
			}
			session, _ := os.ReadFile(filepath.Join(l.laneDirPath(c.LaneID), SessionIDFile))
			judgeSession := replacementSession
			replacementSession = ""
			if judgeSession == "" {
				judgeSession, err = NewSessionID()
				if err != nil {
					return c, false, err
				}
			}
			var head, tree string
			if !l.nonLanding {
				head = c.HeadSHA
				if c.WorkerHeadSHA != "" {
					head = c.WorkerHeadSHA
				}
				tree, err = l.revParse(ctx, c.Worktree, head+"^{tree}")
				if err != nil {
					return c, false, err
				}
				// The verifier reads the recorded head's diff. A lane tip beyond it holds
				// finished work the verifier would never see (an empty diff when the
				// recorded head is the base), so refuse and name both commits.
				if detail := l.laneTipMismatch(ctx, c); detail != "" {
					return c, false, l.holdJudge(ctx, c, req.RunID, ReasonJudgeUnreadable, detail, result)
				}
			}
			if c.Evaluator == nil && !fromReplacement {
				selected, open, err := l.selectReviewDispatch(ctx, *req)
				if err != nil {
					return c, false, err
				}
				if !open {
					return c, false, fmt.Errorf("%w: backend %s", errJudgeBackendHeld, req.Backend)
				}
				req = &selected
			}
			prepareJudgeRequestAccessAndGroup(req)
			var amendmentID string
			var editRevision int
			if l.cfg.Store != "" {
				if aerr := l.readStore(ctx, func(r *store.Reader) error {
					var rerr error
					amendmentID, rerr = item.LatestAmendmentID(r, c.ItemID)
					if rerr != nil {
						return rerr
					}
					editRevision, rerr = item.CurrentEditRevision(r, c.ItemID)
					return rerr
				}); aerr != nil {
					return c, false, aerr
				}
			}
			opts := item.JudgeOptions{
				ItemID:           c.ItemID,
				Head:             head,
				Tree:             tree,
				EvaluatedDigest:  c.EvaluatedDigest,
				ArtifactLocators: c.ArtifactLocators,
				WorkPaths:        c.WorkPaths,
				Actor:            "run=" + req.RunID + ";session=" + judgeSession + ";route=" + req.Route(),
				JudgedActor:      "run=" + c.RunID + ";session=" + strings.TrimSpace(string(session)),
				EvaluatorBinding: binding,
				AmendmentID:      amendmentID,
				EditRevision:     editRevision,
				At:               l.cfg.Now(),
			}
			opts.RecordedShimBypasses = shimbypass.Distinct(l.shimBypassesFor(c))
			receipt = &JudgeReceipt{Build: buildHash, JudgedBase: c.BaseSHA, Request: *req, JudgeSession: judgeSession, Options: opts}
			receipt.Writers, receipt.Inputs, receipt.Producers = c.Writers, c.EvaluatorInputs, c.Producers
			receipt.EvaluatorTask = c.EvaluatorTask
			receipt.SelfJudgeRetried = selfJudgeRetried
			judged := c.Writers
			if len(judged) == 0 {
				judged = c.Producers
			}
			if len(judged) > 0 {
				var runs, sessions []string
				for _, writer := range judged {
					runs = append(runs, writer.RunID)
					sessions = append(sessions, writer.SessionID)
				}
				receipt.Options.JudgedActor = "run=" + strings.Join(runs, ",") + ";session=" + strings.Join(sessions, ",")
			} else if c.SplitDonorRunID != "" {
				receipt.Options.JudgedActor = "run=" + c.SplitDonorRunID
			} else if c.Evaluator != nil {
				// An evaluator candidate's run is its judge's own run, which must never be
				// named as the author of the work: name the item's latest writing agent run.
				author, authorSession, aerr := l.latestWritingAgentRun(ctx, c.ItemID, binding.EvaluatorNode, c.RunID)
				if aerr != nil {
					return c, false, aerr
				}
				if author == "" {
					return c, false, l.holdJudge(ctx, c, req.RunID, ReasonJudgeUnreadable, "workflow evaluator has no recorded writer, producer, split donor, or writing agent run to judge", result)
				}
				receipt.Options.JudgedActor = "run=" + author
				if authorSession != "" {
					receipt.Options.JudgedActor += ";session=" + authorSession
				}
			}
			if err := l.stageJudge(ctx, c, receipt, judgeSession); err != nil {
				return c, false, err
			}
			*req = receipt.Request
			if err := writeJudgeReceipt(receiptPath, receipt); err != nil {
				return c, false, err
			}
			if err := waitJudgeStoreBusy(ctx, func() error {
				return appendJudgment(ctx, l.cfg.Store, judgeRequestKind, "run", req.RunID, map[string]any{"item_id": c.ItemID, "writer_run_id": judgeWriterRun(c), "seat": "review", "request": req}, l.cfg.Now())
			}); err != nil {
				return c, false, err
			}
			if req.ReadOnlyGroup != "" {
				handedOff, hErr := l.handoffPostGateLaneLease(ctx, c, req.ReadOnlyGroup)
				if hErr != nil {
					return c, false, hErr
				}
				if handedOff {
					handedOffGroup = req.ReadOnlyGroup
				}
			}
			rec, log, runErr := l.runRestartable(ctx, *req)
			if errors.Is(runErr, errRestartPending) {
				handedOffGroup = ""
				return c, false, runErr
			}
			if runErr != nil {
				if ctx.Err() != nil {
					return c, false, ctx.Err()
				}
				executionError = runErr
			}
			judgeRec, judgeLog = rec, log
			l.countSpend(result, rec)
		} else if len(receipt.Raw) == 0 {
			rec, waitErr := restartWork(ctx, l, func(child context.Context) (run.Record, error) {
				return l.awaitJudgeRecord(child, receipt.Request.RunID)
			})
			if errors.Is(waitErr, errRestartPending) || ctx.Err() != nil {
				return c, false, waitErr
			}
			if waitErr != nil {
				executionError = waitErr
			} else {
				judgeRec, judgeLog = rec, logTail(rec.ArtifactRefs)
				l.countSpend(result, rec)
			}
		}
		if err := waitJudgeStoreBusy(ctx, func() error {
			return RecordBackendOutcomes(ctx, l.cfg.Store)
		}); err != nil {
			return c, false, err
		}
		if len(receipt.Raw) == 0 {
			sessionDir := run.DurableDir(l.laneDirPath(c.LaneID), receipt.Request.RunID)
			if receipt.Request.ReadOnlyGroup != "" {
				sessionDir = run.NodeDir(l.laneDirPath(c.LaneID), receipt.Request.RunID)
			}
			if id, readErr := ReadSessionID(sessionDir); readErr == nil && id != "" {
				receipt.JudgeSession = id
			}
		}
		if !l.nonLanding {
			if err := CheckTrunkWorktree(ctx, l.cfg.Root); err != nil {
				return c, false, err
			}
		}
		if l.nonLanding && receipt != nil && receipt.Request.RunID != "" {
			target := l.plainLaneWorkingTarget(c.LaneID, receipt.Request.WorkingDir)
			violations, restored, pErr := l.checkPlainReadOnlyTarget(ctx, receipt.Request.RunID, target)
			if pErr != nil {
				return c, false, pErr
			}
			if len(violations) > 0 {
				detail := fmt.Sprintf("%s: evaluator %s violated its read_only worktree boundary (%s)", ScopeEscape, receipt.Request.NodeID, violations[0].Detail)
				if !restored {
					detail += " (restore failed)"
				}
				c.RefusalDetail = detail
				if rErr := l.refuse(ctx, c, result, RefusalFence); rErr != nil {
					return c, false, rErr
				}
				return c, false, nil
			}
		}
		if !l.nonLanding {
			head, err := l.revParse(ctx, c.Worktree, "HEAD")
			if err != nil {
				return c, false, err
			}
			dirty, err := l.git(ctx, c.Worktree, "status", "--porcelain", "--untracked-files=all")
			if err != nil {
				return c, false, err
			}
			if head != c.HeadSHA || strings.TrimSpace(dirty) != "" {
				evidence, _ := l.git(ctx, c.Worktree, "diff", c.HeadSHA)
				dir := run.DurableDir(l.laneDirPath(c.LaneID), receipt.Request.RunID)
				if err := os.WriteFile(filepath.Join(dir, "worktree-change.patch"), []byte(evidence), 0644); err != nil {
					return c, false, err
				}
				if _, err := l.git(ctx, c.Worktree, "reset", "--hard", c.HeadSHA); err != nil {
					return c, false, err
				}
				if _, err := l.git(ctx, c.Worktree, "clean", "-fd"); err != nil {
					return c, false, err
				}
				return c, false, l.holdJudge(ctx, c, receipt.Request.RunID, ReasonJudgeUnreadable, "read-only judge changed the worker's candidate", result)
			}
		}
		outputPath := l.judgeEvalOutputPath(c.LaneID, receipt.Request.RunID)
		if len(receipt.Raw) == 0 && judgeRec.RunID != "" && ClassifyAttempt(judgeRec, judgeLog) == AttemptInterrupted && ctx.Err() == nil {
			_, evalStatErr := os.Stat(outputPath)
			evalMissing := os.IsNotExist(evalStatErr)
			if evalStatErr != nil && !evalMissing {
				return c, false, evalStatErr
			}
			if evalMissing {
				if pending, err := l.runDispatchHeld(ctx); err != nil {
					return c, false, err
				} else if pending {
					return c, false, errRestartPending
				}
				if c.Evaluator == nil {
					open, err := l.recordedBackendOpen(ctx, receipt.Request.Backend)
					if err != nil {
						return c, false, err
					}
					if !open {
						return c, false, fmt.Errorf("%w: backend %s", errJudgeBackendHeld, receipt.Request.Backend)
					}
				}
				req := receipt.Request
				req.RunID = markRunID(req.RunID, "interrupted")
				req = l.refreshJudgeRequest(req)
				replacementRequest = &req
				receipt = nil
				continue
			}
		}
		// A judge that resumed a session the harness no longer has exits with the harness's
		// missing-session diagnostic and writes no verdict. The session is gone, not the verdict:
		// retry once as a fresh judge with the full brief instead of refusing the candidate as
		// verify-no-verdict. A fresh run has a new session id, so its own ending cannot repeat
		// this branch: the retry is never resumed.
		if judgeRec.RunID != "" && (resumedRun || receipt.Request.Resume || receipt.Request.SessionTurn) &&
			judgeRec.State == run.StateExited && internalplanner.IsMissingSessionFailure(judgeRec, judgeLog) && ctx.Err() == nil {
			if c.Evaluator == nil {
				open, err := l.recordedBackendOpen(ctx, receipt.Request.Backend)
				if err != nil {
					return c, false, err
				}
				if !open {
					return c, false, fmt.Errorf("%w: backend %s", errJudgeBackendHeld, receipt.Request.Backend)
				}
			}
			req := receipt.Request
			nextID, err := l.nextUnusedJudgeRunID(ctx, req.RunID, "fresh")
			if err != nil {
				return c, false, err
			}
			req.RunID = nextID
			req = l.refreshJudgeRequest(req)
			req.Resume, req.SessionTurn, req.ResumePrompt, req.FreshSession = false, false, "", false
			replacementRequest = &req
			receipt = nil
			c.Judge = nil
			l.reportf("loop: re-judging %s in a fresh session; the resumed judge session is gone\n", c.ItemID)
			continue
		}
		if len(receipt.Raw) == 0 && judgeQuotaRefusal(judgeRec) {
			if _, err := os.Lstat(outputPath); os.IsNotExist(err) {
				if err := l.recordBackendWindow(ctx, judgeRec); err != nil {
					return c, false, err
				}
				return c, false, fmt.Errorf("%w: backend %s", errJudgeBackendHeld, judgeRec.Backend)
			}
		}
		if len(receipt.Raw) == 0 && judgeRec.RunID != "" && judgeBackendFailure(c, judgeRec, judgeLog) {
			if _, err := os.Lstat(outputPath); os.IsNotExist(err) {
				l.countInfrastructureFailure(result, c.ItemID)
				if err := l.holdJudgeInfrastructure(ctx, c, receipt, judgeRec, judgeLog); err != nil {
					return c, false, err
				}
				return c, false, fmt.Errorf("%w: backend %s", errJudgeBackendHeld, judgeRec.Backend)
			}
		}
		if len(receipt.Raw) == 0 && judgeRec.State == run.StatePaused && judgeRec.EndCause == run.EndRestart && !judgeQuotaRefusal(judgeRec) {
			if _, err := os.Lstat(outputPath); os.IsNotExist(err) {
				if err := writeJudgeReceipt(receiptPath, receipt); err != nil {
					return c, false, err
				}
				return c, false, errJudgePaused
			}
		}
		if executionError != nil {
			if ctx.Err() == nil && isStoreBusyError(executionError) {
				timer := time.NewTimer(50 * time.Millisecond)
				select {
				case <-ctx.Done():
					timer.Stop()
					return c, false, ctx.Err()
				case <-timer.C:
				}
				req := receipt.Request
				req.RunID = markRunID(req.RunID, "interrupted")
				req = l.refreshJudgeRequest(req)
				replacementRequest = &req
				receipt = nil
				continue
			}
			return c, false, l.holdJudge(ctx, c, receipt.Request.RunID, ReasonJudgeUnreadable, executionError.Error(), result)
		}
		if l.nonLanding {
			if receipt.Options.ItemID != c.ItemID || receipt.Options.EvaluatedDigest != c.EvaluatedDigest {
				return c, false, l.holdJudge(ctx, c, receipt.Request.RunID, ReasonJudgeUnreadable, "saved judgment belongs to a different candidate digest", result)
			}
		} else if carriedOver {
			if receipt.Options.ItemID != c.ItemID {
				return c, false, l.holdJudge(ctx, c, receipt.Request.RunID, ReasonJudgeUnreadable, "saved judgment belongs to a different candidate", result)
			}
			repo := l.cfg.Root
			if repo == "" {
				repo = c.Worktree
			}
			h0Tree, err := l.revParse(ctx, repo, receipt.Options.Head+"^{tree}")
			if err != nil {
				return c, false, err
			}
			if receipt.Options.Tree != h0Tree {
				return c, false, l.holdJudge(ctx, c, receipt.Request.RunID, ReasonJudgeUnreadable, "saved judgment belongs to a different candidate tree", result)
			}
		} else {
			workerHead := c.HeadSHA
			if c.WorkerHeadSHA != "" {
				workerHead = c.WorkerHeadSHA
			}
			if receipt.Options.Head != workerHead || receipt.Options.ItemID != c.ItemID {
				return c, false, l.holdJudge(ctx, c, receipt.Request.RunID, ReasonJudgeUnreadable, "saved judgment belongs to a different candidate", result)
			}
			workerTree, err := l.revParse(ctx, c.Worktree, workerHead+"^{tree}")
			if err != nil {
				return c, false, err
			}
			if receipt.Options.Tree != workerTree {
				return c, false, l.holdJudge(ctx, c, receipt.Request.RunID, ReasonJudgeUnreadable, "saved judgment belongs to a different candidate tree", result)
			}
		}
		if len(receipt.Raw) == 0 {
			receipt.Raw, err = os.ReadFile(outputPath)
			if err != nil {
				_, entryErr := os.Lstat(outputPath)
				if c.Evaluator != nil && os.IsNotExist(err) && os.IsNotExist(entryErr) && ((judgeRec.State == run.StateExited && judgeRec.ExitCode != nil) || judgeRec.State == run.StateTimedOut) {
					var detail string
					var preflight bool
					if judgeRec.State == run.StateTimedOut {
						detail = fmt.Sprintf("verify run %s timed out and wrote no verdict", receipt.Request.RunID)
						if judgeRec.EndCause != "" {
							detail = fmt.Sprintf("verify run %s timed out (%s) and wrote no verdict", receipt.Request.RunID, judgeRec.EndCause)
						}
					} else {
						detail = fmt.Sprintf("verify run %s exited with code %d and wrote no verdict", receipt.Request.RunID, *judgeRec.ExitCode)
						preflight = ClassifyAttempt(judgeRec, judgeLog) == AttemptRefused
						if preflight {
							words, _ := RecordAdapterRefusal(judgeRec, judgeLog)
							detail += ": " + words
						}
					}
					c.RefusalDetail = detail
					return c, false, l.recordMissingVerify(ctx, c, receipt.Request.RunID, preflight)
				}
				if os.IsNotExist(err) && os.IsNotExist(entryErr) && ClassifyAttempt(judgeRec, judgeLog) == AttemptRefused {
					words, _ := RecordAdapterRefusal(judgeRec, judgeLog)
					faultCandidate := c
					faultCandidate.RunID = receipt.Request.RunID
					if err := l.holdItemFault(ctx, faultCandidate, ReasonAdapterRefused, words); err != nil {
						return c, false, err
					}
					return c, false, nil
				}
				return c, false, l.holdJudge(ctx, c, receipt.Request.RunID, ReasonJudgeUnreadable, err.Error(), result)
			}
		}
		if err := waitJudgeStoreBusy(ctx, func() error {
			var openErr error
			db, openErr = store.OpenRead(ctx, l.cfg.Store)
			return openErr
		}); err != nil {
			return c, false, err
		}
		var checked item.JudgeResult
		c.Judge = receipt
		options := receipt.Options
		options.At = l.cfg.Now()
		repo := l.cfg.Root
		if repo == "" {
			repo = c.Worktree
		}
		err = db.ReadTx(ctx, func(r *store.Reader) error {
			if err := bindSavedJudge(ctx, r, repo, c, receipt, &options); err != nil {
				return err
			}
			var err error
			checked, err = item.CheckJudge(ctx, r, receipt.Raw, options)
			if err != nil {
				return err
			}
			return l.checkJudgeScope(c, checked.Output.Verdicts)
		})
		db.Close()
		if err == nil {
			receipt.Options.EvaluatorBinding = options.EvaluatorBinding
			if err := writeJudgeReceipt(receiptPath, receipt); err != nil {
				return c, false, err
			}
			if checked.Outcome != "pass" {
				// CheckJudge owns precedence. Select the first entry of that kind,
				// not the first failing entry, which may describe a lesser outcome.
				for _, entry := range checked.Output.Verdicts {
					if entry.Verdict == checked.Outcome {
						return c, false, l.settleJudgeFailure(ctx, c, entry, checked.Output, options, result)
					}
				}
				return c, false, Internalf("checked judge outcome %q has no matching entry", checked.Outcome)
			}
			if !l.nonLanding && receipt.Request.RunID != "" && receipt.Options.Head != "" {
				pinRepo := repo
				if c.Worktree != "" && filepath.Clean(c.Worktree) != filepath.Clean(l.lanePath(c.LaneID)) {
					pinRepo = c.Worktree
				}
				if err := writeRunPin(ctx, l.git, pinRepo, receipt.Request.RunID, receipt.Options.Head, false); err != nil {
					return c, false, err
				}
			}
			c.Judge = receipt
			if carriedOver {
				c.RebasedFromHead = receipt.Options.Head
				l.reportf("loop: carrying verifier judgment for %s (%s) across rebase onto %s (judged at %s)\n",
					c.ItemID, receipt.Request.RunID, shortSHA(c.BaseSHA), shortSHA(receipt.Options.Head))
			} else {
				c.RebasedFromHead = ""
			}
			return c, true, nil
		}
		if isAmendmentStaleError(err) || isEditStaleError(err) || l.supersessionStale(ctx, c.ItemID, receipt.Raw, err) {
			l.reportf("loop: %s judge verdict stale (%s); re-judging\n", c.ItemID, err.Error())
			_ = os.Remove(receiptPath)
			prevReq := receipt.Request
			prevReq.RunID = markRunID(prevReq.RunID, "amended")
			prevReq.Resume = false
			prevReq.ResumePrompt = ""
			prevReq.SessionTurn = false
			prevReq.FreshSession = true
			replacementRequest = &prevReq
			receipt = nil
			c.Judge = nil
			resumedRequest = nil
			continue
		}
		if isSelfJudgingError(err) && !selfJudgeRetried {
			// The refused judge shared a run or session with the work it judged. Discard
			// its verdict and judge the same candidate once more under a distinct run in a
			// fresh session. The spent retry is persisted on the refused receipt before the
			// retry is dispatched, so a loop restart cannot grant a second one.
			refusal := err.Error()
			selfJudgeRetried = true
			receipt.SelfJudgeRetried = true
			if werr := writeJudgeReceipt(receiptPath, receipt); werr != nil {
				return c, false, werr
			}
			retryID, rerr := l.nextUnusedJudgeRunID(ctx, receipt.Request.RunID, "rejudge")
			if rerr != nil {
				return c, false, rerr
			}
			l.reportf("loop: %s judge verdict refused for self-judging (%s); re-judging once as %s in a fresh session\n", c.ItemID, refusal, retryID)
			prevReq := receipt.Request
			prevReq.RunID = retryID
			prevReq.Resume = false
			prevReq.ResumePrompt = ""
			prevReq.SessionTurn = false
			prevReq.FreshSession = true
			replacementRequest = &prevReq
			receipt = nil
			c.Judge = nil
			resumedRequest = nil
			continue
		}
		if !isJudgeFormRejection(err) || seenErrors[err.Error()] {
			return c, false, l.holdJudge(ctx, c, receipt.Request.RunID, ReasonJudgeUnreadable, err.Error(), result)
		}
		seenErrors[err.Error()] = true
		judgeSession := receipt.JudgeSession
		if judgeSession == "" {
			judgeSession = judgeSessionFromActor(receipt.Options.Actor)
		}
		if judgeSession == "" {
			return c, false, l.holdJudge(ctx, c, receipt.Request.RunID, ReasonJudgeUnreadable, err.Error(), result)
		}
		l.reportf("loop: %s judge verdict refused (%s); resuming judge session %s\n", c.ItemID, err.Error(), receipt.Request.RunID)
		if !l.nonLanding {
			if detail := l.laneTipMismatch(ctx, c); detail != "" {
				return c, false, l.holdJudge(ctx, c, receipt.Request.RunID, ReasonJudgeUnreadable, detail, result)
			}
		}
		receipt.Raw = nil
		prepareJudgeRequestAccessAndGroup(&receipt.Request)
		if err := l.stageJudge(ctx, c, receipt, judgeSession); err != nil {
			return c, false, err
		}
		resumed := receipt.Request
		resumed.Resume = true
		resumed.ResumePrompt = fmt.Sprintf(
			"Your verdict file %s was refused by the validator:\n\n%s\n\nFix the verdict file and rewrite %s, then return RESULT: done. Do not edit, stage, or commit anything in the worktree.",
			outputPath, err.Error(), outputPath,
		)
		resumedRequest = &resumed
	}
}

// defectiveCandidateEvidence finds a defective entry backed by the candidate rather
// than by a citation to the request. Check each entry separately: a premise citation
// for one criterion cannot justify another criterion's defective verdict.
func (l *Loop) defectiveCandidateEvidence(ctx context.Context, c Candidate, verdicts []item.JudgeEntry) (criterion, locator string, err error) {
	var changed map[string]bool
	for _, v := range verdicts {
		if v.Verdict != item.VerdictDefective {
			continue
		}
		premise := false
		for _, cite := range v.Evidence {
			premise = premise || cite == "request:words" || cite == "criterion:"+v.CriterionID
		}
		if premise {
			continue
		}
		for _, cite := range v.Evidence {
			if ref, ok := strings.CutPrefix(cite, "diff:"); ok {
				path, _, _ := strings.Cut(ref, ":")
				if filepath.Base(path) == "candidate.diff" {
					return v.CriterionID, cite, nil
				}
			}
		}
		if changed == nil {
			changed = map[string]bool{}
			if l.nonLanding {
				for _, p := range c.WorkPaths {
					changed[p] = true
				}
			} else {
				// Use the same base and judged head as the staged diff. Include both
				// sides of a rename and use NUL separators so Git does not quote paths.
				out, err := l.git(ctx, c.Worktree, "diff", "--name-only", "--no-renames", "-z", c.BaseSHA, c.Judge.Options.Head, "--")
				if err != nil {
					return "", "", err
				}
				for _, path := range strings.Split(strings.TrimSuffix(out, "\x00"), "\x00") {
					if path != "" {
						changed[path] = true
					}
				}
			}
		}
		for _, cite := range v.Evidence {
			path := strings.TrimPrefix(strings.TrimPrefix(cite, "file:"), "path:")
			path = strings.TrimPrefix(path, "./")
			name, _, _ := strings.Cut(path, ":") // also accept a line or line range
			if changed[path] || changed[name] {
				return v.CriterionID, cite, nil
			}
		}
	}
	return "", "", nil
}

// settleJudgeFailure routes a checked ruling without running the gate or landing.
// Defective intake and closure share a transaction: neither can survive alone.
func (l *Loop) settleJudgeFailure(ctx context.Context, c Candidate, entry item.JudgeEntry, output item.JudgeOutput, options item.JudgeOptions, result *LoopResult) error {
	verdicts := output.Verdicts
	for _, v := range verdicts {
		if v.Verdict == item.VerdictNotDone {
			c.UnmetCriteria = append(c.UnmetCriteria, v.CriterionID)
		}
	}
	if c.Evaluator != nil && entry.Verdict == item.VerdictNotDone {
		var findings []item.JudgeEntry
		for _, v := range verdicts {
			if v.Verdict == item.VerdictNotDone {
				findings = append(findings, v)
			}
		}
		snapshotKey := options.Tree
		if l.nonLanding {
			snapshotKey = options.EvaluatedDigest
		}
		c.VerifyFeedback = l.checkedVerifyFeedback(ctx, c, snapshotKey, output)
		if c.NoChange != nil && c.NoChange.NodeID == "plan" {
			c.VerifyReplan = true
		}
		for _, v := range findings {
			// The verifier's words go to the builder as written. Only a reason that begins
			// plan-wrong: sends the item back to the plan step.
			if strings.HasPrefix(strings.ToLower(strings.TrimSpace(v.Reason)), PlanWrongPrefix) {
				c.VerifyReplan = true
			}
		}
		return l.refuse(ctx, c, result, RefusalVerifyNotDone)
	}
	reason := ReasonEvalFailed
	if entry.Verdict == item.VerdictNotDone {
		words, err := requestWordsFor(ctx, l.cfg.Store, c.ItemID)
		if err != nil {
			return err
		}
		var findings []item.JudgeEntry
		for _, v := range verdicts {
			if v.Verdict == item.VerdictNotDone {
				findings = append(findings, v)
			}
		}
		detail := entry.Reason
		if words != nil || len(findings) > 1 {
			item.SortCriteria(findings, func(v item.JudgeEntry) string { return v.CriterionID })
			var lines []string
			for _, v := range findings {
				lines = append(lines, v.CriterionID+": "+v.Reason)
			}
			detail = strings.Join(lines, "\n")
		}
		if words != nil {
			writer := judgeWriterRun(c)
			var checks []EndingCheck
			for _, v := range findings {
				checks = append(checks, EndingCheck{CheckID: v.CriterionID, Digest: evidenceDigest(c.HeadSHA+"\n"+v.Reason, writer)})
			}
			c.RefusalDetail = detail
			c.EvidenceKey = endingKey(ReasonEvalFailed, checks, "", writer)
		}
		c.VerifyFeedback = judgeRefusalFindings(findings, output)
		return l.holdJudge(ctx, c, c.Judge.Request.RunID, ReasonEvalFailed, detail, result)
	}
	if entry.Verdict == item.VerdictBlocked || entry.Verdict == item.VerdictDefective {
		var waiting item.WaitingOn
		if entry.Verdict == item.VerdictBlocked {
			if err := json.Unmarshal(entry.WaitingOn, &waiting); err != nil {
				return l.holdJudge(ctx, c, c.Judge.Request.RunID, ReasonJudgeUnreadable, "invalid blocked waiting_on: "+err.Error(), result)
			}
			waiting.Reason = entry.Reason
			reason = ReasonJudgeBlocked
		} else {
			reason = ReasonJudgeDefective
			criterion, cite, err := l.defectiveCandidateEvidence(ctx, c, verdicts)
			if err != nil {
				return err
			}
			if cite != "" {
				judge := c.Judge.Request.RunID
				detail := fmt.Sprintf("verifier run %s called %s defective but cited candidate evidence %q without citing a fault in the request; candidate faults are not-done", judge, criterion, cite)
				return l.holdJudge(ctx, c, judge, ReasonJudgeDefectiveMismatch, detail, result)
			}
		}
		db, err := store.Open(ctx, l.cfg.Store, true)
		if err != nil {
			return err
		}
		closeRefused := false
		hookEvent, hookState := "", ""
		err = db.WriteTx(ctx, func(tx *store.Tx) error {
			if entry.Verdict == item.VerdictBlocked {
				// The item may have reached a terminal state by another route while this
				// run was judged; a blocked move out of it needs a reason the drain lacks.
				if err := refuseTerminalItem(tx.Reader(), c.ItemID, "judge"); err != nil {
					return err
				}
				blockedState := StateBlocked
				if rec, defErr := definition.ForReader(tx.Reader()); defErr == nil && rec.Parsed.Blocked != "" {
					blockedState = rec.Parsed.Blocked
				}
				_, err := item.SetState(ctx, tx, c.ItemID, blockedState, options.At, waiting)
				if err == nil {
					hookEvent, hookState = LifecycleHookBlocked, blockedState
				}
				return err
			}
			if err := refuseTerminalItem(tx.Reader(), c.ItemID, "judge-defective"); err != nil {
				return err
			}
			if _, err := item.RecordJudge(ctx, tx, c.Judge.Raw, options); err != nil {
				return err
			}
			_, err := item.Close(ctx, tx, c.ItemID, "defective: "+entry.CriterionID+": "+entry.Reason, options.Actor, options.At)
			if err != nil {
				_, closeRefused = item.RejectionOf(err)
				return err
			}
			hookEvent, hookState = LifecycleHookClose, "closed"
			return routeDefectiveToDesign(ctx, tx, c, entry, options)
		})
		db.Close()
		if err != nil {
			if closeRefused {
				judge := c.Judge.Request.RunID
				detail := fmt.Sprintf("verifier run %s: close after defective verdict refused: %v", judge, err)
				return l.holdJudge(ctx, c, judge, ReasonJudgeCloseRefused, detail, result)
			}
			if _, rejected := item.RejectionOf(err); rejected {
				return l.holdJudge(ctx, c, c.Judge.Request.RunID, ReasonJudgeUnreadable, err.Error(), result)
			}
			return err
		}
		if hookEvent != "" {
			l.runLifecycleHooks(context.WithoutCancel(ctx), hookEvent, c.ItemID, hookState, "")
		}
	}
	if reason == ReasonJudgeBlocked {
		c.VerifyFeedback = judgeRefusalFindings(verdicts, output)
	}
	return l.holdJudge(ctx, c, c.Judge.Request.RunID, reason, entry.Reason, result)
}

// Compatibility and blocked refusals carry classifications for display only.
// They do not participate in planned verify feedback, snapshots, or repeat detection.
// Defective dispositions record their findings via RecordJudge instead.
func judgeRefusalFindings(verdicts []item.JudgeEntry, output item.JudgeOutput) *verifyFeedback {
	var records []verifyFindingRecord
	for _, v := range verdicts {
		if v.Verdict == item.VerdictNotDone && len(v.Findings) != 0 {
			records = append(records, verifyFindingRecord{Criterion: v.CriterionID, Reason: v.Reason, Findings: v.Findings})
		}
	}
	if len(records) == 0 && len(output.EarlierFindingFates) == 0 && output.Examined == nil {
		return nil
	}
	item.SortCriteria(records, func(r verifyFindingRecord) string { return r.Criterion })
	return &verifyFeedback{Findings: records, EarlierFindingFates: output.EarlierFindingFates, Examined: output.Examined}
}

func writeJudgeReceipt(path string, receipt *JudgeReceipt) error {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	raw, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	if err := os.WriteFile(path+".new", raw, 0644); err != nil {
		return err
	}
	return os.Rename(path+".new", path)
}

// judgeRefusalHistory is item-wide, but only the latest refusal is current. A
// later judge's verdict supersedes earlier findings after it has examined the
// whole candidate, so carrying every historical rejection forward ratchets the
// scope of retries. Gate and verifier infrastructure failures are not findings.
func judgeRefusalHistory(r *store.Reader, itemID string) (string, error) {
	rows, err := r.Query(`SELECT e.object_id, COALESCE((SELECT group_concat(json_extract(value,'$.criterion') || ': ' || json_extract(value,'$.reason'), char(10))
 FROM json_each(e.payload,'$.verify_feedback.findings') WHERE json_extract(e.payload,'$.step')=?), json_extract(e.payload,'$.detail'))
 FROM events e
 WHERE e.kind=? AND e.object_type='run' AND json_valid(e.payload)
   AND json_extract(e.payload,'$.item_id')=? AND json_extract(e.payload,'$.step') IN (?,?)
   AND COALESCE(json_extract(e.payload,'$.detail'),'')<>''
 ORDER BY e.seq DESC LIMIT 1`,
		RefusalVerifyNotDone, RefusalKind, itemID, RefusalVerifyNotDone, ReasonEvalFailed)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var history strings.Builder
	count := 0
	for rows.Next() {
		var runID, detail string
		if err := rows.Scan(&runID, &detail); err != nil {
			return "", err
		}
		// JSON quoting preserves complete multiline findings as data, not headings.
		// Escape brace pairs so a finding cannot look like an unfilled template to preflight.
		quoted, err := json.Marshal(detail)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&history, "- run %s: %s\n", runID, strings.ReplaceAll(string(quoted), "{{", `\u007b\u007b`))
		count++
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	if count < 1 {
		return "", nil
	}
	return `
## Prior judge findings for this retry

This is the latest prior verdict, and it supersedes older refusal details. Verify every
finding below, including its applicable prior fates, and check regressions introduced by
the repair. A finding may remain blocking only while it is unaddressed, an explicit item
criterion remains unmet, or the repair regressed existing behavior. Do not reject a retry
for a newly invented speculative edge case outside the request, criteria, design, and
changed behavior. Report such out-of-scope concerns as proposed follow-ups, not refusals.
If all prior findings are fixed and no explicit criterion or regression is broken, pass.
State every remaining blocking finding at once, including multiple findings under one criterion.

Findings from the latest prior run (JSON-quoted text):
` + history.String(), nil
}

// laneTipMismatch names the lane tip and the recorded candidate head when they differ, or
// returns "" when they match or either is unknown. A verifier restaged on the recorded head
// would never see the commits above it, and an empty diff when that head is the base.
func (l *Loop) laneTipMismatch(ctx context.Context, c Candidate) string {
	tip, err := l.revParse(ctx, c.Worktree, "HEAD")
	if err != nil || c.HeadSHA == "" || tip == c.HeadSHA {
		return ""
	}
	return fmt.Sprintf("the lane tip %s differs from the recorded candidate head %s (base %s); the verifier would not receive the lane's commits", tip, c.HeadSHA, c.BaseSHA)
}

// shimBypassesFor reads the shim bypasses recorded by the candidate's runs.
func (l *Loop) shimBypassesFor(c Candidate) []shimbypass.Bypass {
	ids := []string{c.RunID}
	for _, w := range c.Writers {
		ids = append(ids, w.RunID)
	}
	for _, w := range c.Producers {
		ids = append(ids, w.RunID)
	}
	return shimbypass.Read(func(id string) string { return RunDir(l.cfg.Root, id) }, ids)
}

func (l *Loop) stageJudge(ctx context.Context, c Candidate, receipt *JudgeReceipt, session string) error {
	dir := run.DurableDir(l.laneDirPath(c.LaneID), receipt.Request.RunID)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	if l.nonLanding {
		if err := l.snapshotPlainTargetBefore(ctx, receipt.Request.RunID, l.plainLaneWorkingTarget(c.LaneID, receipt.Request.WorkingDir), true); err != nil {
			return err
		}
	}
	var diff, changedPaths string
	var err error
	if !l.nonLanding {
		diff, err = l.git(ctx, c.Worktree, "diff", c.BaseSHA, receipt.Options.Head)
		if err != nil {
			return err
		}
	}
	diffPath := filepath.Join(dir, "candidate.diff")
	if err := os.WriteFile(diffPath, []byte(diff), 0644); err != nil {
		return err
	}
	if !l.nonLanding {
		changedPaths, err = l.git(ctx, c.Worktree, "diff", "--no-renames", "--name-only", c.BaseSHA, receipt.Options.Head, "--")
		if err != nil {
			return err
		}
	}
	changedPaths = strings.TrimSpace(changedPaths)
	if changedPaths == "" {
		changedPaths = "(none)"
	}
	var criteria strings.Builder
	var history string
	var trunkRepair bool
	var splitInfo *item.SplitPartInfo
	var recordedGaps []item.RecordedSplitGap
	var amendmentGaps []item.RecordedAmendmentGap
	var replaced map[string][]item.CriterionSupersession
	db, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return err
	}
	err = db.ReadTx(ctx, func(r *store.Reader) error {
		var trErr error
		trunkRepair, trErr = isTrunkRepairItem(r, c.ItemID)
		if trErr != nil {
			return trErr
		}
		rows, err := r.Query(`SELECT criterion_id,text,claim_class FROM item_criteria WHERE item_id=? ORDER BY `+itemmeta.CriterionOrderSQL("criterion_id"), c.ItemID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, text, class string
			if err := rows.Scan(&id, &text, &class); err != nil {
				return err
			}
			fmt.Fprintf(&criteria, "- %s: %s (claim_class=%s, criterion_hash=%s)\n", id, text, class, item.CriterionHash(text))
		}
		if err := rows.Err(); err != nil {
			return err
		}
		history, err = judgeRefusalHistory(r, c.ItemID)
		if err != nil {
			return err
		}
		replaced, err = item.CriterionSupersessionsOf(r, c.ItemID)
		if err != nil {
			return err
		}
		splitInfo, err = item.SplitPartContext(r, c.ItemID)
		if err != nil {
			return err
		}
		recordedGaps, err = item.SplitGapsForSibling(r, c.ItemID)
		if err != nil {
			return err
		}
		amendmentGaps, err = item.AmendmentGapsForFollowup(r, c.ItemID)
		return err
	})
	db.Close()
	if err != nil {
		return err
	}
	output := filepath.Join(dir, evalOutputFile)
	candDir := filepath.Join(dir, "cand")
	var brief string
	if l.nonLanding {
		workList := strings.Join(receipt.Options.WorkPaths, "\n")
		if strings.TrimSpace(workList) == "" {
			workList = "(none)"
		}
		artList := strings.Join(receipt.Options.ArtifactLocators, "\n")
		if strings.TrimSpace(artList) == "" {
			artList = "(none)"
		}
		brief = fmt.Sprintf(`# Judge candidate

## Header
Item: %s; run: %s; seat: review; target: %s

## Task
Act as an independent read-only judge. Do not edit the working directory or write the store.
Write your JSON verdict to %s. The object has evaluated_digest=%q,
outcome (pass or fail), and verdicts covering every criterion below. Each entry has
criterion_id, criterion_hash, verdict (done, not-done, blocked, defective), claim_class,
reason, and evidence (non-empty single-token locator strings with no spaces, e.g.
artifact:<node>/<name>, work:<rel_path>, node:<id>, or cmd:<name>; put full command
lines, arguments, and results in reason).

Use this exact JSON shape (unknown keys such as "criteria", "evaluated_head", or "evaluated_tree" are rejected by the validator):

`+"```json\n"+`{
  "evaluated_digest": %q,
  "outcome": "pass",
  "verdicts": [
    {
      "criterion_id": "<criterion_id>",
      "criterion_hash": "<criterion_hash>",
      "verdict": "done",
      "claim_class": "<claim_class>",
      "reason": "<reason>",
      "evidence": ["artifact:<node>/<name>"]
    }
  ]
}
`+"```\n"+`
A verdict of defective means the request itself is wrong or impossible; it closes the item.
Quote the faulty words in reason and cite request:words (saved request) or criterion:<id>
(the criterion judged). A fault in the candidate is not-done, not defective.

Each not-done entry must include a non-empty findings array, with one object for each
finding: kind (gap, regression, or unasked-change), case (one sentence), and paths
(file:<rel-path> or file:<rel-path>:<line> locators).

A blocked entry also needs waiting_on
with waiter (owner, design, plan, or item:<id> for a stored item). Its reason explains
why that waiter must act. Do not include actor, judged_actor, criteria, or any other
unlisted key; unknown fields and duplicate keys are rejected.
Pass requires every criterion done. Return RESULT: done after writing the file.

## Scope and boundaries
Do not modify the working directory, store, or host files. The verdict file above is your only deliverable.

## Seats
These are seats tillr runs as nodes; a worker cannot start one.

%s

## Settled decisions
The item criteria are the bar; do not lower it.

## Facts carried
Evaluated digest: %s

Accepted artifacts (artifact:<node>/<name>):
%s

Working directory entries (work:<rel_path>):
%s

## Criteria
%s
`, c.ItemID, receipt.Request.RunID, c.Worktree, output, receipt.Options.EvaluatedDigest, receipt.Options.EvaluatedDigest, seatLines(l.currentPolicy()), receipt.Options.EvaluatedDigest, artList, workList, criteria.String())
	} else {
		brief = fmt.Sprintf(`# Judge candidate

## Header
Item: %s; run: %s; seat: review; target: %s

## Task
Act as an independent read-only judge. Do not commit, edit the worktree, or write the store.
Write your JSON verdict to %s. The object has evaluated_head=%q, evaluated_tree=%q,
outcome (pass or fail), and verdicts covering every criterion below. Each entry has
criterion_id, criterion_hash, verdict (done, not-done, blocked, defective), claim_class,
reason, and evidence (non-empty single-token locator strings with no spaces, e.g.
commit:<sha>, diff:candidate.diff, file:path/to/changed.go:42, node:<id>, or for your own
checks, cmd:go-test-tillr-run or test:TestExecRecordsQuickOutChoice; put full command
lines, arguments, and results in reason).

Use this exact JSON shape (unknown keys such as "criteria" are rejected by the validator):

`+"```json\n"+`{
  "evaluated_head": %q,
  "evaluated_tree": %q,
  "outcome": "pass",
  "verdicts": [
    {
      "criterion_id": "<criterion_id>",
      "criterion_hash": "<criterion_hash>",
      "verdict": "done",
      "claim_class": "<claim_class>",
      "reason": "<reason>",
      "evidence": ["diff:candidate.diff"]
    }
  ]
}
`+"```\n"+`
A verdict of defective means the request itself is wrong or impossible; it closes the item.
Example: the request requires incompatible outcomes for the same input.
Quote the faulty words in reason and cite request:words (saved request) or criterion:<id>
(the criterion judged). Candidate evidence alone cannot justify closing the item.
A fault in the candidate is not-done, not defective.
Example: the request is valid but the candidate drops input on error.

Each not-done entry must include a non-empty findings array, with one object for each
finding: kind (gap, regression, or unasked-change), case (one sentence), and paths
(file:<repo-relative-path> or file:<repo-relative-path>:<line> locators) identifying
the files that implement the case.
A gap means the named case behaves as on the base, without meeting the request and
without becoming worse. A regression means the named case behaves worse than on the
base, or something that passes on the base fails. An unasked-change changes something
no criterion needs.
Give evidence for each classification in reason and evidence; for a gap, compare the
named case with the base and show it behaves the same. If a finding cannot be classified,
report it as a regression.

On a not-done verdict, also state at the top level of the verdict object:
- examined: {"whole": true} when you examined the whole candidate, or {"whole": false,
  "unexamined_paths": ["file:<repo-relative-path>"]} listing any candidate paths you
  did not examine.
- earlier_finding_fates: when earlier verifier refusals are shown below, one object per
  finding returned by the previous verdict with criterion_id (optional), finding (the
  finding text), paths (optional file:<repo-relative-path>[:line] locators), and fate
  ("fixed" or "not-fixed").

A blocked entry also needs waiting_on
with waiter (owner, design, plan, or item:<id> for a stored item). Its reason explains
why that waiter must act. Do not include actor, judged_actor, criteria, or any other
unlisted key; unknown fields and duplicate keys are rejected.
Pass requires every criterion done. Return RESULT: done after writing the file.

## Scope and boundaries
Do not modify the worktree, store, or refs. If a check writes files or needs a checkout
where Git commands work, create an independent local clone of evaluated_head under your
scratch directory (%s):
  git clone --shared --no-checkout . "%s" && git -C "%s" checkout --detach %s
Do not export GIT_DIR or GIT_WORK_TREE (for example around a git archive copy): child
processes such as git init inherit them and can write core.worktree into the trunk
repository's .git/config. Targeted test selection (go test ./pkg -run '^TestName$',
and tillr-gate shards only when granted) governs scratch clones too; never run
unsharded whole-package go test inside a cloned repository module. The verdict file
above is your only deliverable.

## Seats
These are seats tillr runs as nodes; a worker cannot start one.

%s

## Settled decisions
The item criteria are the bar; do not lower it.

## Facts carried
Read the exact candidate diff from this retained artifact:
%s

Changed paths (%s..%s):
%s

## Method
Name any changed path that the item's words do not account for.
Use the diff and candidate tree to judge the candidate commit. A refusal must rest on
the item's words or criteria or a regression this change introduces in existing behavior.
For each refusal, name the applicable words or criterion, or explain what worked before
and how the change breaks it.
Report defects outside that scope as proposed follow-ups, not refusals. In the relevant
criterion's reason, label them "Proposed follow-up:" and keep them separate from the
verdict justification; they do not change the verdict or outcome. If only the owner can
decide whether a finding is in scope, use a blocked verdict with waiter owner and state
the question and options.

Do not read or judge a worker's summary, report, or account of tests.
A finding must concern the change or the item, not the worker's account of either.
If an older standard criterion asks for a test inventory in a worker report, verify
that criterion's checks directly; do not assess the inventory.

## Criteria
%s

## Verification commands
Run the checks you need yourself against the candidate using named tests (the specific
package and targeted -run pattern) that cover the change. Do not run a whole module
suite in a lane or call go test ./... on a whole suite directly; leave whole-suite
runs to the landing gate. Do not start a test in the background and wait on it. Give
your verdict from the commands you ran, and for each check you use as evidence, record
your own command and result in the verdict.

## Report shape
Write the verdict file, then report RESULT: done.

## Stop conditions
Never change the worker's candidate.
`, c.ItemID, receipt.Request.RunID, c.Worktree, output, receipt.Options.Head, receipt.Options.Tree, receipt.Options.Head, receipt.Options.Tree, candDir, candDir, candDir, receipt.Options.Head, seatLines(l.currentPolicy()), diffPath, c.BaseSHA, receipt.Options.Head, changedPaths, criteria.String())
	}
	brief += history
	brief += criterionsupersession.Format(replaced)
	brief += shimbypass.Section(l.shimBypassesFor(c))
	if len(receipt.Writers) == 0 {
		for _, producer := range receipt.Producers {
			brief += fmt.Sprintf("\nRead-only producer: node:%s\n", producer.NodeID)
		}
	}
	for _, writer := range receipt.Writers {
		brief += fmt.Sprintf("\nWriting node: node:%s\n", writer.NodeID)
	}
	for _, name := range sortedNames(receipt.Inputs) {
		brief += fmt.Sprintf("\nInput %s: %s\n", name, receipt.Inputs[name])
	}
	if receipt.EvaluatorTask != "" {
		brief += "\n## Evaluator task\n\n" + receipt.EvaluatorTask + "\n"
	}
	if c.NoChange != nil {
		if c.NoChange.NodeID != "" {
			brief += fmt.Sprintf("\n## No-change finding\n\nNode `node:%s` (run `%s`) reported `no_change` at `evaluated_head=%s`:\n- Cause: %s\n- Evidence: %s\n- Why no change: %s\n\nIndependently reproduce and check this claim at `evaluated_head` (%s) against the item's words and every criterion. Do not cite worker reports or `no-change.json` as evidence. Mark criteria `done` (citing `node:%s` and your own reproduction evidence) only when no repository change is needed, `blocked` waiting on `owner` if leaving the trunk unchanged is an unruled owner-only choice, or `not-done` if work is still owed.\n",
				c.NoChange.NodeID, c.NoChange.RunID, c.BaseSHA, c.NoChange.Cause, c.NoChange.Evidence, c.NoChange.WhyNoChange, c.BaseSHA, c.NoChange.NodeID)
		} else {
			brief += fmt.Sprintf("\n## No-change finding\n\nRun `%s` reported `no_change` at `evaluated_head=%s`:\n- Cause: %s\n- Evidence: %s\n- Why no change: %s\n\nIndependently reproduce and check this claim at `evaluated_head` (%s) against the item's words and every criterion. Do not cite worker reports or `no-change.json` as evidence.\n",
				c.NoChange.RunID, c.BaseSHA, c.NoChange.Cause, c.NoChange.Evidence, c.NoChange.WhyNoChange, c.BaseSHA)
		}
	}
	brief += fmt.Sprintf("\nEvaluator: run=%s; backend=%s; route=%s\n", receipt.Request.RunID, receipt.Request.Backend, receipt.Request.Route())
	if l.cfg.Store != "" {
		guidance, err := itemGuidanceBrief(ctx, l.cfg.Store, c.ItemID, c.Worktree)
		if err != nil {
			return err
		}
		brief += guidance
	}
	if splitInfo != nil {
		brief += splitPartJudgeBrief(splitInfo)
	}
	brief += splitGapsBrief(recordedGaps)
	brief += formatAmendmentGapsBrief(amendmentGaps)
	if !l.nonLanding && trunkRepair {
		brief += "\n" + trunkRepairVerifyRule + "\n"
	}
	// A filed request's criteria judge the work against its words, so the judge reads them
	// too, in the same byte-counted suffix the worker's brief ends with.
	words, err := requestWordsFor(ctx, l.cfg.Store, c.ItemID)
	if err != nil {
		return err
	}
	if words != nil {
		var ams []item.Amendment
		var reps map[string][]item.CriterionReplacement
		var lu []item.LeftUndoneEntry
		if l.cfg.Store != "" {
			if aerr := l.readStore(ctx, func(r *store.Reader) error {
				var rerr error
				ams, rerr = item.Amendments(r, c.ItemID)
				if rerr != nil {
					return rerr
				}
				reps, rerr = criterionReplacementsFor(r, c.ItemID)
				if rerr != nil {
					return rerr
				}
				lu, rerr = item.LeftUndoneEntries(r, c.ItemID)
				return rerr
			}); aerr != nil {
				return aerr
			}
		}
		brief += formatVerifierAmendmentBody(ams, reps)
		brief += formatVerifierLeftUndoneBody(lu)
		brief += requestWordsSuffix(words)
	}
	artifactDir := dir
	if receipt.Request.ReadOnlyGroup != "" {
		artifactDir = run.NodeDir(l.laneDirPath(c.LaneID), receipt.Request.RunID)
		if err := os.MkdirAll(artifactDir, 0755); err != nil {
			return err
		}
	}
	braceCount := strconv.Itoa(braceLiteralCount(brief)) + "\n"
	if err := os.WriteFile(filepath.Join(artifactDir, BriefFile), []byte(brief), 0644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(artifactDir, "brief-kind"), []byte("bespoke\n"), 0644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(artifactDir, braceLiteralsFile), []byte(braceCount), 0644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(artifactDir, endingCapabilityFile), []byte(run.EndingFooter+"\n"), 0644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(artifactDir, SessionIDFile), []byte(session+"\n"), 0644); err != nil {
		return err
	}
	receipt.Request.Command = setRequestBrief(receipt.Request.Command, filepath.Join(artifactDir, BriefFile))
	return nil
}

func prepareJudgeRequestAccessAndGroup(req *run.Request) {
	if req == nil {
		return
	}
	req.Access = run.AccessReadOnly
	if req.ItemID != "" && req.NodeID != "" && req.RunID != "" {
		req.ReadOnlyGroup = req.RunID
	}
}

func splitPartJudgeBrief(info *item.SplitPartInfo) string {
	var b strings.Builder
	fmt.Fprintf(&b, "\n## Split part verification\n\n")
	fmt.Fprintf(&b, "- Parent item: %s\n", info.ParentID)
	fmt.Fprintf(&b, "- This part: %s — %s\n", info.Part.Label, info.Part.Share)

	sibLabels := make([]string, 0, len(info.Siblings))
	for label := range info.Siblings {
		sibLabels = append(sibLabels, label)
	}
	sort.Strings(sibLabels)

	leftLabels := make([]string, 0, len(info.Part.Leaves))
	for label := range info.Part.Leaves {
		leftLabels = append(leftLabels, label)
	}
	sort.Strings(leftLabels)
	if len(leftLabels) > 0 {
		b.WriteString("\n### Cases left to siblings\n")
		for _, label := range leftLabels {
			sibID := info.Siblings[label].ItemID
			fmt.Fprintf(&b, "- %s (%s): %s\n", label, sibID, info.Part.Leaves[label])
		}
	}

	if len(sibLabels) > 0 {
		b.WriteString("\n### Sibling parts\n")
		for _, label := range sibLabels {
			sib := info.Siblings[label]
			fmt.Fprintf(&b, "- %s (%s, %s): %s\n", sib.Label, sib.ItemID, sib.Title, sib.Share)
		}
	}

	if info.Donor != nil {
		b.WriteString("\n### Donor and carving instructions\n")
		fmt.Fprintf(&b, "- Donor: %s\n", formatSplitDonorLine(info.Donor))
		switch info.Part.Takes {
		case item.SplitTakesWhole:
			b.WriteString("- Instructed to take: the donor candidate whole\n")
		case item.SplitTakesNamed:
			b.WriteString("- Instructed to take: named paths from the donor\n")
			for _, p := range info.Part.Paths {
				fmt.Fprintf(&b, "  - path: %s\n", p)
			}
			for _, p := range info.Part.SharedFiles {
				fmt.Fprintf(&b, "  - shared_file: %s\n", p)
			}
		default:
			b.WriteString("- Instructed to take: nothing from the donor\n")
		}
		if len(info.Part.InheritedFindings) > 0 {
			b.WriteString("- Inherited findings from the refused candidate (word for word):\n")
			for _, f := range info.Part.InheritedFindings {
				fmt.Fprintf(&b, "  - %s\n", f)
			}
		}
		b.WriteString("- No verdict or gate result is inherited from the donor (D-SP8); verify this part on its own tree against its own words and criteria.\n")
		if info.Part.Takes == item.SplitTakesNamed {
			b.WriteString("- For this carving run, inspect both the donor and the part's diff to judge whether only what the share needs was changed.\n")
		}
	}

	b.WriteString(`
### Rule P6: gaps vs. regressions
Do not refuse this part for a case its words leave to a sibling or for another gap in the parent's request that this part does not handle.
If you find such a gap in another case of the parent's request, record it in the top-level "sibling_gaps" array (omit "sibling_gaps" when none):
  "sibling_gaps": [{"sibling": "<label>", "case": "<one sentence>", "paths": ["file:<path>"], "evidence": ["diff:candidate.diff"]}]
and mark this part's criteria done if its own share is met.
DO refuse (not-done) for any regression, unasked-change, missing test, or unmet part of this part's own share.
`)
	return b.String()
}

func splitGapsBrief(gaps []item.RecordedSplitGap) string {
	if len(gaps) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n## Recorded gaps from sibling parts\n\n")
	b.WriteString("Verify that each gap recorded by a sibling part is addressed:\n")
	for _, g := range gaps {
		fmt.Fprintf(&b, "- From part %s (%s): %s (paths: %s; evidence: %s)\n",
			g.FromPartLabel, g.FromPartID, g.Case, strings.Join(g.Paths, ", "), strings.Join(g.Evidence, ", "))
	}
	return b.String()
}

func (l *Loop) judgeEvalOutputPath(laneID, runID string) string {
	scratchPath := filepath.Join(run.DurableDir(l.laneDirPath(laneID), runID), evalOutputFile)
	if _, err := os.Stat(scratchPath); os.IsNotExist(err) {
		runPath := filepath.Join(RunDir(l.cfg.Root, runID), evalOutputFile)
		if _, rErr := os.Stat(runPath); rErr == nil {
			return runPath
		}
	}
	return scratchPath
}

func judgeQuotaRefusal(rec run.Record) bool {
	_, _, _, refused := refusedWindow(rec)
	return rec.Backend != "command" && refused
}

// An exited workflow evaluator is judged from its verdict file, not its
// process footer. A failed start has no possible verdict and closes the backend.
func judgeBackendFailure(c Candidate, rec run.Record, log string) bool {
	return rec.Backend != "command" && (c.Evaluator == nil || rec.State == run.StateFailedToStart) && isBackendFailure(rec, log)
}

func isStoreBusyDetail(msg string) bool {
	for _, words := range []string{"locking protocol", "database is locked", "SQLITE_BUSY"} {
		if strings.Contains(msg, words) {
			return true
		}
	}
	return false
}

func isStoreTimeoutError(err error) bool {
	if err == nil || !errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "store:") || strings.Contains(msg, "identifying dirty run ")
}

func isStoreBusyError(err error) bool {
	if err == nil {
		return false
	}
	var preserveBusy *preserveStoreBusyError
	if errors.As(err, &preserveBusy) {
		return true
	}
	if store.IsBusy(err) || isStoreTimeoutError(err) {
		return true
	}
	return isStoreBusyDetail(err.Error())
}

func waitJudgeStoreBusy(ctx context.Context, op func() error) error {
	wait := 50 * time.Millisecond
	const maxWait = 500 * time.Millisecond
	for {
		err := op()
		if err == nil || !isStoreBusyError(err) || ctx.Err() != nil {
			return err
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return err
		case <-timer.C:
		}
		if wait < maxWait {
			wait *= 2
			if wait > maxWait {
				wait = maxWait
			}
		}
	}
}

func (l *Loop) holdJudgeInfrastructure(ctx context.Context, c Candidate, receipt *JudgeReceipt, rec run.Record, log string) error {
	d := Decision{ItemID: c.ItemID, LaneID: c.LaneID, Seat: "review", RunRequest: &receipt.Request}
	_, err := l.recordInfrastructureFailure(ctx, d, rec, log)
	return err
}

func (l *Loop) holdJudge(ctx context.Context, c Candidate, judgeID, reason, detail string, result *LoopResult) error {
	l.mu.Lock()
	result.Rejected++
	if result.RefusedSteps == nil {
		result.RefusedSteps = map[string]int{}
	}
	result.RefusedSteps[reason]++
	l.mu.Unlock()
	writer := judgeWriterRun(c)
	c.RunID = writer
	payload := struct {
		refusalPayload
		WriterRunID string `json:"writer_run_id"`
	}{refusalPayload: refusalPayload{ItemID: c.ItemID, LaneID: c.LaneID, TickID: c.TickID, Step: reason, Detail: detail, Evidence: c.EvidenceKey, BaseSHA: c.BaseSHA, HeadSHA: c.HeadSHA}, WriterRunID: writer}
	if reason == ReasonEvalFailed || reason == ReasonJudgeBlocked {
		payload.VerifyFeedback = c.VerifyFeedback
		payload.UnmetCriteria = c.UnmetCriteria
	}
	payload.RefusalCauses = computeRefusalCauses(payload.refusalPayload)
	l.attachRepairedChecks(ctx, &payload.refusalPayload)
	if reason == ReasonEvalFailed {
		var err error
		if c.EvidenceKey != "" {
			payload.WorkerSession, err = l.captureWorkerSession(ctx, c)
		} else {
			payload.WorkerSession, err = l.captureJudgeLandingSession(ctx, c)
		}
		if err != nil {
			return err
		}
	}
	repeated, err := l.landingRefusalRepeats(ctx, c, payload.refusalPayload)
	if err != nil {
		return err
	}
	at := l.cfg.Now()
	var landingAnswer *landingAnswerPublication
	writeErr := appendJudgmentThen(ctx, l.cfg.Store, RefusalKind, "run", judgeID, payload, at, func(tx *store.Tx) error {
		if repeated {
			return nil
		}
		// A judge's refusal carries no checks, so it quotes no file.
		var err error
		landingAnswer, err = l.answerLandingRefusal(tx, c, payload.refusalPayload, refusalEvidence{}, at)
		return err
	})
	if writeErr != nil {
		return writeErr
	}
	return publishLandingAnswer(landingAnswer)
}
func judgeFailureDetail(r *store.Reader, id, reason string) (string, error) {
	rows, err := r.Query(`SELECT COALESCE(json_extract(payload,'$.detail'),'') FROM events
 WHERE kind='drain.refusal' AND json_valid(payload) AND json_extract(payload,'$.item_id')=?
 AND json_extract(payload,'$.step')=? ORDER BY seq DESC LIMIT 1`, id, reason)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	if rows.Next() {
		var detail string
		err := rows.Scan(&detail)
		return detail, err
	}
	return "", rows.Err()
}

func (l *Loop) recordLandedJudge(ctx context.Context, c Candidate) error {
	receipt := c.Judge
	db, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer db.Close()
	repo := l.cfg.Root
	if repo == "" {
		repo = c.Worktree
	}
	options := receipt.Options
	options.At = l.cfg.Now()
	return db.WriteTx(ctx, func(tx *store.Tx) error {
		if err := bindSavedJudge(ctx, tx.Reader(), repo, c, receipt, &options); err != nil {
			return err
		}
		// An item another path finished (closed, resolved) is settled as terminal;
		// moving it to landed needs a reopen the drain does not own.
		if err := refuseTerminalItem(tx.Reader(), c.ItemID, StateLanded); err != nil {
			return err
		}
		if _, err := item.RecordJudge(ctx, tx, receipt.Raw, options); err != nil {
			return err
		}
		if _, err := item.SetState(ctx, tx, c.ItemID, StateLanded, l.cfg.Now()); err != nil {
			return err
		}
		return endItemUnfinishedRunsInTx(ctx, tx, c.ItemID, c.RunID, l.cfg.Now().UTC())
	})
}

// Reject the old report-only finding protocol and report citations as verifier-form
// errors. Recheck the same candidate, rather than treating an unchecked criterion
// as passed or sending the worker back to edit prose.
func (l *Loop) checkJudgeScope(c Candidate, entries []item.JudgeEntry) error {
	artifacts := map[string]bool{}
	runIDs := []string{c.RunID}
	if c.Judge != nil {
		for _, writer := range c.Judge.Writers {
			runIDs = append(runIDs, writer.RunID)
		}
		for _, producer := range c.Judge.Producers {
			runIDs = append(runIDs, producer.RunID)
		}
	}
	for _, runID := range runIDs {
		artifacts[filepath.Join(RunDir(l.cfg.Root, runID), "node-report.md")] = true
		artifacts[filepath.Join(RunDir(l.cfg.Root, runID), noChangeFile)] = true
		artifacts[filepath.Join(RunDir(l.cfg.Root, runID), landingOfferFile)] = true
		scratch := run.DurableDir(l.laneDirPath(c.LaneID), runID)
		artifacts[filepath.Join(scratch, "report.md")] = true
		artifacts[filepath.Join(scratch, landingOfferFile)] = true
		artifacts[filepath.Join(scratch, noChangeFile)] = true
	}
	for _, entry := range entries {
		outside := strings.HasPrefix(strings.ToLower(strings.TrimSpace(entry.Reason)), "report-only:")
		for _, evidence := range entry.Evidence {
			ref := strings.TrimPrefix(strings.TrimPrefix(evidence, "file:"), "path:")
			path, _, _ := strings.Cut(ref, ":")
			path, _, _ = strings.Cut(path, "#")
			path = filepath.Clean(path)
			outside = outside || strings.HasPrefix(ref, "report:") || artifacts[path] ||
				filepath.Base(path) == noChangeFile ||
				(!filepath.IsAbs(path) && artifacts[filepath.Join(c.Worktree, path)])
		}
		if outside {
			return item.Rejectionf("judge-scope", c.ItemID, "criterion %s uses a worker summary or report outside the scope of judgment; verify the change against the item yourself", entry.CriterionID)
		}
	}
	return nil
}

func isAmendmentStaleError(err error) bool {
	rej, ok := item.RejectionOf(err)
	return ok && rej.Rule == "amendment-stale"
}

func isEditStaleError(err error) bool {
	rej, ok := item.RejectionOf(err)
	return ok && rej.Rule == "edit-stale"
}

// isSelfJudgingError reports whether a verdict was refused because its actor shares a
// run or session with the work it judges (checkIndependence and checkLiveRunAgentIndependence).
func isSelfJudgingError(err error) bool {
	rej, ok := item.RejectionOf(err)
	return ok && rej.Rule == "self-judging"
}

func isJudgeFormRejection(err error) bool {
	rej, ok := item.RejectionOf(err)
	if !ok {
		return false
	}
	switch rej.Rule {
	case "judge-scope",
		"judge-output",
		"actor-in-output",
		"evaluated-head",
		"evaluated-tree",
		"evaluated-digest",
		"judge-outcome",
		"criterion-unknown",
		"criterion-duplicate",
		"criterion-missing",
		"criterion-hash",
		"claim-class-mismatch",
		"verdict-value",
		"verdict-reason",
		"verdict-evidence",
		"outcome-pass",
		"sibling-gaps-not-part",
		"sibling-gap-self",
		"sibling-gap-unknown":
		return true
	default:
		return false
	}
}

func (l *Loop) refreshJudgeRequest(req run.Request) run.Request {
	if fresh, ok := refreshRestartRequest(l.currentPolicy(), Decision{}, &req); ok {
		return *fresh
	}
	return req
}

func (l *Loop) resolveJudgeRequest(ctx context.Context, req run.Request) (run.Request, *BackendMove, bool, error) {
	pol := l.currentPolicy()
	seat := req.Seat
	if seat == "" {
		seat = "review"
	}
	openOld := false
	if pol == nil || policyHasBackend(pol, req.Backend) {
		var err error
		openOld, err = l.recordedBackendOpen(ctx, req.Backend)
		if err != nil {
			return req, nil, false, err
		}
	}
	if pol == nil {
		return req, nil, openOld, nil
	}
	shut := map[string]bool{req.Backend: !openOld}
	target, move, ok := resolveStepBackend(pol, req.ItemID, seat, req.Backend, shut)
	if !ok {
		return req, nil, false, nil
	}
	if move != nil {
		openNew, err := l.recordedBackendOpen(ctx, target)
		if err != nil {
			return req, move, false, err
		}
		if !openNew {
			return req, move, false, nil
		}
		if fresh, rebuilt := refreshRestartRequestForBackend(pol, Decision{}, &req, target); rebuilt {
			req = *fresh
		}
		move.RunID = req.RunID
		move.NodeID = req.NodeID
		return req, move, true, nil
	}
	return l.refreshJudgeRequest(req), nil, openOld, nil
}

// nextUnusedJudgeRunID advances id with markRunID(id, kind) until the resulting
// run ID has no recorded run row in the store, so a re-judgment does not reuse an
// already-ended run's ID or directory.
func (l *Loop) nextUnusedJudgeRunID(ctx context.Context, id, kind string) (string, error) {
	candidate := markRunID(id, kind)
	if l.cfg.Store == "" {
		return candidate, nil
	}
	err := l.readStore(ctx, func(r *store.Reader) error {
		for {
			var used int
			if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM runs WHERE run_id = ? UNION SELECT 1 FROM read_only_runs WHERE run_id = ?)`, candidate, candidate).Scan(&used); err != nil {
				return err
			}
			if used == 0 {
				return nil
			}
			candidate = markRunID(candidate, kind)
		}
	})
	return candidate, err
}

// latestWritingAgentRun names the item's most recent run whose workflow stage writes as an
// agent, the author a workflow evaluator's verdict judges. It skips the evaluator's node,
// the candidate's own (judge) run, and any run whose started record is not a writing agent
// stage. It returns an empty run when the item has none.
func (l *Loop) latestWritingAgentRun(ctx context.Context, itemID, evaluatorNode, judgeRun string) (runID, sessionID string, err error) {
	if l.cfg.Store == "" {
		return "", "", nil
	}
	err = l.readStore(ctx, func(r *store.Reader) error {
		var hasNodes bool
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='node_runs')`).Scan(&hasNodes); err != nil || !hasNodes {
			return err
		}
		rows, err := r.Query(`SELECT node_id, run_id FROM node_runs WHERE item_id=? AND outcome NOT IN ('running','skipped') ORDER BY attempt DESC, rowid DESC LIMIT 32`, itemID)
		if err != nil {
			return err
		}
		var candidates []string
		for rows.Next() {
			var nodeID, rid string
			if err := rows.Scan(&nodeID, &rid); err != nil {
				rows.Close()
				return err
			}
			if rid == "" || rid == judgeRun || nodeID == evaluatorNode {
				continue
			}
			candidates = append(candidates, rid)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		for _, rid := range candidates {
			_, d, _, ok, err := readStartedWorkForRun(r, rid)
			if err != nil {
				return err
			}
			if !ok || d.Workflow == nil || d.NodeIndex < 0 || d.NodeIndex >= len(d.Workflow.Stages) {
				continue
			}
			st := d.Workflow.Stages[d.NodeIndex]
			if st.Access == "write" && (st.Kind == "" || st.Kind == "agent") {
				runID = rid
				return nil
			}
		}
		return nil
	})
	if err != nil || runID == "" {
		return "", "", err
	}
	sessionID, _ = ReadSessionID(RunDir(l.cfg.Root, runID))
	return runID, sessionID, nil
}

func judgeSessionFromActor(actor string) string {
	for _, part := range strings.Split(actor, ";") {
		if after, ok := strings.CutPrefix(part, "session="); ok {
			return strings.TrimSpace(after)
		}
	}
	return ""
}

// supersessionStale reports whether a criterion-hash rejection names a text a supersession
// has since replaced, so the verdict is discarded and the item judged again on the new text.
func (l *Loop) supersessionStale(ctx context.Context, itemID string, raw []byte, err error) bool {
	if rej, ok := item.RejectionOf(err); !ok || rej.Rule != "criterion-hash" || l.cfg.Store == "" {
		return false
	}
	var history map[string][]item.CriterionSupersession
	if l.readStore(ctx, func(r *store.Reader) error {
		var rerr error
		history, rerr = item.CriterionSupersessionsOf(r, itemID)
		return rerr
	}) != nil {
		return false
	}
	return criterionsupersession.VerdictStale(raw, history)
}

// routeDefectiveToDesign hands a defective close to the design seat rather than the owner: the
// item is reopened and raised as a conflict waiting on design, carrying the verdict's reason and
// the criterion's frozen text, so the design seat can supersede the criterion and return the
// item to the queue.
func routeDefectiveToDesign(ctx context.Context, tx *store.Tx, c Candidate, entry item.JudgeEntry, options item.JudgeOptions) error {
	var frozen string
	if err := tx.Reader().QueryRow(`SELECT text FROM item_criteria WHERE item_id=? AND criterion_id=?`, c.ItemID, entry.CriterionID).Scan(&frozen); err != nil {
		return err
	}
	reason := "judge found " + entry.CriterionID + " defective; reopening to supersede it"
	if _, err := item.Reopen(ctx, tx, c.ItemID, reason, options.Actor, options.At); err != nil {
		return err
	}
	text := fmt.Sprintf("The judge closed this item as defective on criterion %s.\n\nVerdict reason: %s\n\nFrozen criterion text: %s\n\nSupersede the criterion with replacement text and a reason (tillr item supersede), then return the item to the queue. The owner is not asked.", entry.CriterionID, entry.Reason, frozen)
	var bodyRef string
	if err := tx.Reader().QueryRow(`SELECT COALESCE(body_ref, '') FROM items WHERE item_id=?`, c.ItemID).Scan(&bodyRef); err != nil {
		return err
	}
	return item.RecordConflict(tx, item.Conflict{
		ConflictID: "conflict-" + c.Judge.Request.RunID, ItemID: c.ItemID, RunID: c.Judge.Request.RunID,
		BodyRef: bodyRef, Text: text, Status: "raised", WaitingOn: "design", BlockedCriteria: []string{entry.CriterionID},
	}, options.At)
}
