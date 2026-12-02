package drain

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/earlycut"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

type ownerQuestionRefusalError struct {
	Step   string
	Detail string
}

func (e ownerQuestionRefusalError) Error() string { return e.Detail }

var vantageQuestionDirectiveRe = regexp.MustCompile(`<!--\s*vantage:\s*question\b[^>]*\bid=([A-Za-z0-9_-]+)`)

func (l *Loop) readDefinition(ctx context.Context) (definition.Definition, error) {
	if l.cfg.Store == "" {
		return defaultDefinition(), nil
	}
	d := defaultDefinition()
	err := l.readStore(ctx, func(r *store.Reader) error {
		declared, err := definition.ForReader(r)
		if err == nil && declared.Parsed.Name != "" {
			d = declared.Parsed
		}
		return err
	})
	return d, err
}

func findVantageQuestionInContent(raw []byte) string {
	fence := false
	for _, line := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			fence = !fence
			continue
		}
		if fence {
			continue
		}
		if m := vantageQuestionDirectiveRe.FindStringSubmatch(line); m != nil {
			return m[1]
		}
	}
	return ""
}

func (l *Loop) findCommittedOwnerQuestion(ctx context.Context, target, triggerBase, headSHA string, def definition.Definition) (qFile, qID string, changedDocs, nonDocChanged []string, err error) {
	if triggerBase == "" || headSHA == "" || triggerBase == headSHA {
		return "", "", nil, nil, nil
	}
	out, err := l.git(ctx, target, "diff-tree", "-r", "--name-only", "--no-renames", "-z", triggerBase, headSHA)
	if err != nil {
		return "", "", nil, nil, err
	}
	for _, p := range strings.Split(out, "\x00") {
		if p == "" {
			continue
		}
		if def.MatchesDocumentPath(p) {
			changedDocs = append(changedDocs, p)
		} else {
			nonDocChanged = append(nonDocChanged, p)
		}
	}
	for _, p := range changedDocs {
		raw, readErr := l.fileAt(ctx, target, headSHA, p)
		if readErr != nil {
			continue
		}
		if id := findVantageQuestionInContent([]byte(raw)); id != "" {
			qFile, qID = p, id
			break
		}
	}
	return qFile, qID, changedDocs, nonDocChanged, nil
}

// prepareOwnerQuestion authors only the document part of a design settlement. The
// cut candidate still gates, lands, and syncs this commit. No conflict is answered
// until that landing succeeds or ends empty.
func (l *Loop) prepareOwnerQuestion(ctx context.Context, d *Decision, report string) (bool, error) {
	if d.BlockConflict == nil || designNextActor(report) != DesignNextOwner {
		return false, nil
	}
	if _, ok := item.OwnerDecision(report); !ok {
		return false, nil
	}
	c := *d.BlockConflict
	file, _, _ := strings.Cut(c.BodyRef, "#")
	if file == "" {
		l.reportf("loop: %s has no document for its owner question\n", c.ItemID)
		return false, nil
	}
	def, err := l.readDefinition(ctx)
	if err != nil {
		return false, err
	}
	if !def.MatchesDocumentPath(file) {
		return false, ownerQuestionRefusalError{
			Step:   RefusalFence,
			Detail: fmt.Sprintf("owner question target %q is outside document_paths", file),
		}
	}
	target := l.laneTarget(d.LaneID)
	paths, err := l.uncommittedPaths(ctx, target)
	if err != nil {
		return false, err
	}
	for _, dirty := range paths {
		if dirty != file {
			return false, fmt.Errorf("owner question settlement for %s has uncommitted work outside its document: %s", c.ItemID, strings.Join(paths, ", "))
		}
	}
	// Triage may have just created the named document and its item block. That
	// declaration and the question are committed together, then validated by
	// the existing triage admission and design gate.
	if err := commandPath(target, file); err != nil {
		return false, err
	}
	path := filepath.Join(target, file)
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return false, ownerQuestionRefusalError{
			Step:   RefusalNodeOutput,
			Detail: missingOutputDetail(fmt.Sprintf("owner question document %s does not exist", file)),
		}
	}
	if err != nil {
		return false, err
	}
	blockID := c.ItemID
	if original := item.ProseRewriteOriginal(blockID); original != "" {
		blockID = original
	}
	if !item.DefinitionBlockExists(file, blockID, raw) {
		return false, ownerQuestionRefusalError{
			Step:   RefusalNodeOutput,
			Detail: missingOutputDetail(fmt.Sprintf("owner question block %s missing in %s", blockID, file)),
		}
	}
	body, id, err := item.OwnerQuestion(string(raw), blockID, d.RunRequest.RunID, report, l.cfg.Now())
	if err != nil {
		return false, err
	}
	if body != string(raw) || len(paths) > 0 {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			return false, err
		}
		if _, err := l.git(ctx, target, "add", "--", file); err != nil {
			return false, err
		}
		if _, err := l.git(ctx, target, "commit", "-m", "docs: record an owner decision in its item document"); err != nil {
			return false, err
		}
	}
	decorateOwnerQuestion(d, report, file, id)
	if head, err := l.revParse(ctx, target, "HEAD"); err == nil && head != "" {
		d.BlockConflict.DesignBranchHeadSHA = head
	}
	l.reportf("loop: %s owner question %s written in %s; cutting document candidate for the design gate\n", c.ItemID, id, file)
	return true, nil
}

// A process can die after git commit and before candidate-ready. The committed
// origin marker recovers exactly that artifact and its report provenance, including
// for command runs whose changed HEAD no longer matches the no-commit branch.
func (l *Loop) recoverOwnerQuestion(ctx context.Context, d *Decision, report string) (bool, error) {
	if d.BlockConflict == nil || d.RunRequest == nil {
		return false, nil
	}
	file, _, _ := strings.Cut(d.BlockConflict.BodyRef, "#")
	if file == "" {
		return false, nil
	}
	target := l.laneTarget(d.LaneID)
	head, err := l.revParse(ctx, target, "HEAD")
	if err != nil {
		return false, err
	}
	raw, err := l.fileAt(ctx, target, head, file)
	if err != nil {
		return false, err
	}
	blockID := d.ItemID
	if original := item.ProseRewriteOriginal(blockID); original != "" {
		blockID = original
	}
	id := item.OwnerQuestionID(raw, blockID, d.RunRequest.RunID)
	if id == "" {
		return false, nil
	}
	decorateOwnerQuestion(d, report, file, id)
	return true, nil
}

func (l *Loop) cutWorktreePath(lane string) string {
	return filepath.Join(l.laneDirPath(lane), "cut-worktree")
}

func (l *Loop) prepareCutWorktree(ctx context.Context, lane, cutSHA string) (string, error) {
	if l.cfg.Root == "" {
		return l.laneTarget(lane), nil
	}
	cutWT := l.cutWorktreePath(lane)
	l.cleanupCutWorktree(ctx, lane)
	if err := os.MkdirAll(filepath.Dir(cutWT), 0o755); err != nil {
		return "", err
	}
	if _, err := l.git(ctx, l.cfg.Root, "worktree", "add", "--detach", cutWT, cutSHA); err != nil {
		return "", err
	}
	return cutWT, nil
}

func (l *Loop) cleanupCutWorktree(ctx context.Context, lane string) {
	if l.cfg.Root == "" {
		return
	}
	cutWT := l.cutWorktreePath(lane)
	_, _ = l.git(ctx, l.cfg.Root, "worktree", "remove", "--force", cutWT)
	_ = os.RemoveAll(cutWT)
	_, _ = l.git(ctx, l.cfg.Root, "worktree", "prune")
}

func (l *Loop) ensureCommitInRoot(ctx context.Context, target, sha string) error {
	if l.cfg.Root == "" || target == "" || sha == "" {
		return nil
	}
	if _, err := l.git(ctx, l.cfg.Root, "cat-file", "-e", sha+"^{commit}"); err == nil {
		return nil
	}
	_, err := l.git(ctx, l.cfg.Root, "fetch", target, sha)
	return err
}

func (l *Loop) settleOwnerQuestionCut(ctx context.Context, d Decision, request run.Request, lane, tick, mainSHA, nodeBase, branchHead, qFile string, result *LoopResult, timing *PassTiming, deferJudge bool, prepared *bool) laneOutcome {
	target := l.laneTarget(lane)
	def, err := l.readDefinition(ctx)
	if err != nil {
		return laneOutcome{err: err}
	}
	lastTakeIn := d.BlockConflict.LastTakeInSHA
	if lastTakeIn == "" {
		lastTakeIn = l.settleBase(lane, mainSHA)
	}
	triggerBase := nodeBase
	if triggerBase == "" {
		triggerBase = lastTakeIn
	}
	var explicit []string
	if qFile != "" {
		explicit = []string{qFile}
	}
	sel, err := earlycut.SelectPaths(ctx, target, def, triggerBase, branchHead, explicit)
	if err != nil {
		return laneOutcome{err: err}
	}
	if sel.Outcome == earlycut.OutcomeRefusedByCheck {
		c := Candidate{
			ItemID: d.ItemID, LaneID: lane, RunID: request.RunID, TickID: tick,
			Worktree: target, BaseSHA: lastTakeIn, HeadSHA: branchHead,
			Request: &request, Seat: d.Seat,
			RefusalDetail: fmt.Sprintf("owner question path(s) outside document_paths: %s", strings.Join(sel.Refused, ", ")),
		}
		if err := l.refuse(ctx, c, result, RefusalFence); err != nil {
			return laneOutcome{err: err}
		}
		return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, branchHead, c.RefusalDetail)}
	}
	if sel.Outcome == earlycut.OutcomeNoDocuments {
		c := Candidate{
			ItemID: d.ItemID, LaneID: lane, RunID: request.RunID, TickID: tick,
			Worktree: target, BaseSHA: lastTakeIn, HeadSHA: branchHead,
			Request: &request, Seat: d.Seat,
			RefusalDetail: missingOutputDetail("no document_paths changed or named for owner question"),
		}
		if err := l.refuse(ctx, c, result, RefusalNodeOutput); err != nil {
			return laneOutcome{err: err}
		}
		return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, branchHead, c.RefusalDetail)}
	}
	repo := l.cfg.Root
	if repo == "" {
		repo = target
	}
	if err := l.ensureCommitInRoot(ctx, target, lastTakeIn); err != nil {
		return laneOutcome{err: err}
	}
	if err := l.ensureCommitInRoot(ctx, target, branchHead); err != nil {
		return laneOutcome{err: err}
	}
	trunkTip, err := l.revParse(ctx, repo, l.trunkRef())
	if err != nil {
		return laneOutcome{err: err}
	}
	cutRes, err := earlycut.BuildCut(ctx, repo, def, lastTakeIn, branchHead, trunkTip, sel.Paths, "docs: cut owner question for "+d.ItemID)
	if err != nil {
		return laneOutcome{err: err}
	}
	switch cutRes.Outcome {
	case earlycut.OutcomeConflict:
		return l.handleEarlyCutConflict(ctx, d, request, lane, target, branchHead, trunkTip, cutRes.ConflictPaths)
	case earlycut.OutcomeEmpty:
		if err := l.recordOwnerQuestionEmptyCut(ctx, d, request, trunkTip, branchHead); err != nil {
			return laneOutcome{err: err}
		}
		return laneOutcome{stop: l.releaseItemLaneWithoutReset(ctx, lane, d, request.RunID, branchHead)}
	case earlycut.OutcomeCut:
		cutWT, err := l.prepareCutWorktree(ctx, lane, cutRes.Commit)
		if err != nil {
			return laneOutcome{err: err}
		}

		bc := copyBlockConflict(d.BlockConflict, d.ConflictID)
		bc.DesignRunID = request.RunID
		bc.DesignBranchHeadSHA = branchHead
		bc.CutSHA = cutRes.Commit
		bc.CutTrunkSHA = trunkTip
		if bc.LastTakeInSHA == "" {
			bc.LastTakeInSHA = lastTakeIn
		}
		cutCand := Candidate{
			ItemID:        d.ItemID,
			LaneID:        lane,
			RunID:         request.RunID,
			TickID:        tick,
			Worktree:      cutWT,
			BaseSHA:       trunkTip,
			HeadSHA:       cutRes.Commit,
			LandingKind:   "early",
			Request:       &request,
			Seat:          "design",
			BlockConflict: bc,
		}
		if deferJudge {
			if branchHead != "" {
				if err := l.pinLane(ctx, lane, d.ItemID, request.RunID, branchHead); err != nil {
					l.cleanupCutWorktree(ctx, lane)
					return laneOutcome{err: err}
				}
			}
			if err := appendJudgmentThen(ctx, l.cfg.Store, candidateReadyKind, "run", request.RunID, cutCand, l.cfg.Now(), func(tx *store.Tx) error {
				return nil
			}); err != nil {
				l.cleanupCutWorktree(ctx, lane)
				return laneOutcome{err: err}
			}
			if prepared != nil {
				*prepared = true
			}
			return laneOutcome{}
		}
		defer l.cleanupCutWorktree(ctx, lane)
		stop, landed, err := l.verify(ctx, &cutCand, result, timing)
		if err != nil {
			if errors.Is(err, errCandidateLaneReleased) || errors.Is(err, errTrunkRewritten) || errors.Is(err, errItemFaultHeld) || asItemTerminal(err) != nil {
				return laneOutcome{stop: stop}
			}
			return laneOutcome{err: err}
		}
		if stop != "" {
			return laneOutcome{stop: stop}
		}
		if landed {
			l.reportRefSweepFailure(l.prunePreservedWork(ctx))
			return laneOutcome{stop: l.releaseItemLaneWithoutReset(ctx, lane, d, request.RunID, branchHead)}
		}
		return laneOutcome{stop: l.releaseItemLaneWithoutReset(ctx, lane, d, request.RunID, branchHead)}
	default:
		return laneOutcome{err: fmt.Errorf("unexpected cut outcome %q", cutRes.Outcome)}
	}
}

func (l *Loop) releaseItemLaneWithoutReset(ctx context.Context, lane string, d Decision, runID, headSHA string) string {
	if l.nonLanding {
		return ""
	}
	if !l.cfg.ItemWorktrees && (d.BlockConflict == nil || d.BlockConflict.ObjectorHeadSHA == "") {
		return l.abandon(ctx, lane, "", "")
	}
	if headSHA != "" {
		_ = l.pinLane(ctx, lane, d.ItemID, runID, headSHA)
	}
	return ""
}

func (l *Loop) recordOwnerQuestionEmptyCut(ctx context.Context, d Decision, request run.Request, trunkTip, branchHead string) error {
	c := *d.BlockConflict
	c.DesignRunID = request.RunID
	c.DesignBranchHeadSHA = branchHead
	c.CutTrunkSHA = trunkTip
	c.QuestionHead = trunkTip
	c.AnswerHead = ""
	c.AnswerDetail = ""
	c.Status = "question"
	c.WaitingOn = "owner"
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := refuseTerminalItem(tx.Reader(), c.ItemID, "owner-question-empty-cut"); err != nil {
			return err
		}
		return item.RecordConflict(tx, c, l.cfg.Now().UTC())
	})
}

func (l *Loop) handleEarlyCutConflict(ctx context.Context, d Decision, request run.Request, lane, target, branchHead, trunkTip string, conflictPaths []string) laneOutcome {
	var recordedHeads []string
	if d.BlockConflict != nil {
		if d.BlockConflict.ObjectorHeadSHA != "" {
			recordedHeads = append(recordedHeads, d.BlockConflict.ObjectorHeadSHA)
		}
		if branchHead != "" && branchHead != d.BlockConflict.ObjectorHeadSHA {
			recordedHeads = append(recordedHeads, branchHead)
		}
	}
	if err := l.ensureCommitInTarget(ctx, target, trunkTip); err != nil {
		return laneOutcome{err: err}
	}
	mergeRes, err := earlycut.TakeInMerge(ctx, target, trunkTip, recordedHeads)
	if err != nil {
		return laneOutcome{err: err}
	}
	newHead := branchHead
	if mergeRes.Outcome == earlycut.OutcomeMerged {
		if h, hErr := l.revParse(ctx, target, "HEAD"); hErr == nil && h != "" {
			newHead = h
		}
	}
	c := *d.BlockConflict
	c.Status = "raised"
	c.WaitingOn = "design"
	c.DesignRunID = request.RunID
	c.QuestionRef = ""
	c.QuestionHead = ""
	c.QuestionRunID = ""
	c.DesignBranchHeadSHA = newHead
	if mergeRes.Outcome == earlycut.OutcomeMerged {
		c.LastTakeInSHA = trunkTip
	}
	allConflicts := append([]string(nil), conflictPaths...)
	if len(mergeRes.ConflictPaths) > 0 {
		allConflicts = mergeRes.ConflictPaths
	}
	c.Text += fmt.Sprintf("\n\nEarly-cut conflict against trunk %s on: %s. Reconcile these paths on the item branch (merging trunk %s) before cutting again.", shortSHA(trunkTip), strings.Join(allConflicts, ", "), shortSHA(trunkTip))
	if err := l.saveBlockConflict(ctx, c); err != nil {
		return laneOutcome{err: err}
	}
	if err := l.pinLane(ctx, lane, d.ItemID, request.RunID, newHead); err != nil {
		return laneOutcome{err: err}
	}
	return laneOutcome{}
}

func (l *Loop) ensureCommitInTarget(ctx context.Context, target, sha string) error {
	if l.cfg.Root == "" || target == "" || sha == "" {
		return nil
	}
	if _, err := l.git(ctx, target, "cat-file", "-e", sha+"^{commit}"); err == nil {
		return nil
	}
	_, err := l.git(ctx, target, "fetch", l.cfg.Root, sha)
	return err
}

func (l *Loop) handleEarlyCutGateRefusal(ctx context.Context, candidate Candidate, detail string) error {
	if candidate.BlockConflict == nil {
		return nil
	}
	if detail == "" && l.cfg.Store != "" && candidate.RunID != "" {
		_ = l.readStore(ctx, func(r *store.Reader) error {
			_, refusal, err := designOutcome(r, candidate.RunID, "", "")
			if err == nil && refusal.Detail != "" {
				detail = refusal.Detail
			}
			return nil
		})
	}
	c := *candidate.BlockConflict
	c.Status = "raised"
	c.WaitingOn = "design"
	c.DesignRunID = candidate.RunID
	c.QuestionRef = ""
	c.QuestionHead = ""
	c.QuestionRunID = ""
	if detail != "" {
		c.Text += "\n\nCut gate refusal:\n" + detail
	}
	return l.saveBlockConflict(ctx, c)
}

func (l *Loop) settleWorkflowOwnerQuestion(ctx context.Context, d Decision, rec run.Record, target, nodeBase, base, head, log string, result *LoopResult) (bool, error) {
	if d.BlockConflict == nil || d.RunRequest == nil || !isConflictAnswerNode(d, "answer") || designNextActor(log) != DesignNextOwner {
		return false, nil
	}
	if l.nonLanding || l.cfg.Root == "" {
		return false, nil
	}
	qFile := ""
	if head != "" && nodeBase != "" && head != nodeBase {
		def, err := l.readDefinition(ctx)
		if err != nil {
			return true, err
		}
		committedFile, committedID, _, nonDocChanged, err := l.findCommittedOwnerQuestion(ctx, target, nodeBase, head, def)
		if err != nil {
			return true, err
		}
		if len(nonDocChanged) > 0 {
			_ = l.nodeOutcome(ctx, d, "refused")
			c := Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: rec.RunID, Worktree: target, BaseSHA: nodeBase, HeadSHA: head, Request: d.RunRequest, Seat: d.Seat, RefusalDetail: fmt.Sprintf("owner question commit modified non-document_paths: %s", strings.Join(nonDocChanged, ", "))}
			if err := l.refuse(ctx, c, result, RefusalFence); err != nil {
				return true, err
			}
			if stop := l.abandon(ctx, d.LaneID, rec.RunID, head, c.RefusalDetail); stop != "" {
				return true, retainedAfter(d.LaneID, stop)
			}
			return true, l.markExamined(ctx, d)
		}
		if committedFile != "" && committedID != "" {
			decorateOwnerQuestion(&d, log, committedFile, committedID)
			d.BlockConflict.DesignBranchHeadSHA = head
			qFile = committedFile
		}
	}
	if qFile == "" {
		written, prepErr := l.prepareOwnerQuestion(ctx, &d, log)
		if prepErr != nil {
			var refErr ownerQuestionRefusalError
			if errors.As(prepErr, &refErr) {
				_ = l.nodeOutcome(ctx, d, "refused")
				c := Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: rec.RunID, Worktree: target, BaseSHA: nodeBase, HeadSHA: head, Request: d.RunRequest, Seat: d.Seat, RefusalDetail: refErr.Detail}
				if err := l.refuse(ctx, c, result, refErr.Step); err != nil {
					return true, err
				}
				if stop := l.abandon(ctx, d.LaneID, rec.RunID, head, refErr.Detail); stop != "" {
					return true, retainedAfter(d.LaneID, stop)
				}
				return true, l.markExamined(ctx, d)
			}
			return true, prepErr
		}
		if written {
			qFile, _, _ = strings.Cut(d.BlockConflict.QuestionRef, "#")
			head = l.headOf(ctx, d.LaneID)
		} else if head != "" && nodeBase != "" && head != nodeBase {
			_ = l.nodeOutcome(ctx, d, "failed")
			detail := missingOutputDetail("NEXT-ACTOR: owner without a vantage question anchor in any changed document_paths file")
			c := Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: rec.RunID, Worktree: target, BaseSHA: nodeBase, HeadSHA: head, Request: d.RunRequest, Seat: d.Seat, RefusalDetail: detail}
			if err := l.refuse(ctx, c, result, RefusalNodeOutput); err != nil {
				return true, err
			}
			if stop := l.abandon(ctx, d.LaneID, rec.RunID, head, detail); stop != "" {
				return true, retainedAfter(d.LaneID, stop)
			}
			return true, l.markExamined(ctx, d)
		} else {
			return false, nil
		}
	}
	_ = l.nodeOutcome(ctx, d, "blocked")
	outcome := l.settleOwnerQuestionCut(ctx, d, *d.RunRequest, d.LaneID, "", base, nodeBase, head, qFile, result, nil, false, nil)
	if outcome.err != nil {
		return true, outcome.err
	}
	if outcome.stop != "" {
		return true, retainedAfter(d.LaneID, outcome.stop)
	}
	return true, l.markExamined(ctx, d)
}
