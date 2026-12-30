package drain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/bgactors"
	"github.com/mschulkind-oss/tillr-drain/internal/earlycut"
	"github.com/mschulkind-oss/tillr-drain/internal/heavyproof"
	"github.com/mschulkind-oss/tillr-drain/internal/stager"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/docquestions"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

type ownerQuestionRefusalError struct {
	Step   string
	Detail string
}

func (e ownerQuestionRefusalError) Error() string { return e.Detail }

var vantageQuestionDirectiveRe = regexp.MustCompile(`<!--\s*vantage:\s*question\b[^>]*\bid=["']?([A-Za-z0-9_-]+)["']?`)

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

// configuredDefinition is readDefinition extended with the repository's [sync] design_dirs
// (as "<dir>/**/*.md") and [sync] roadmaps (as exact paths) when the declaration is the
// built-in git-lean charter, so an owner-question commit inside a configured design
// directory or roadmap is a document path rather than a non-document change.
func (l *Loop) configuredDefinition(ctx context.Context) (definition.Definition, error) {
	def, err := l.readDefinition(ctx)
	if err != nil {
		return def, err
	}
	return l.withSyncDocumentPaths(def)
}

// withSyncDocumentPaths extends def's document_paths with the configured sync paths only
// when def is exactly the embedded git-lean charter. A custom declaration, even one named
// git-lean, keeps its own document_paths boundary.
func (l *Loop) withSyncDocumentPaths(def definition.Definition) (definition.Definition, error) {
	if l.cfg.Root == "" || !isBuiltinGitLean(def) {
		return def, nil
	}
	cfg, err := settings.ReadWithOverlay(l.cfg.Root)
	if err != nil {
		return definition.Definition{}, err
	}
	patterns := append([]string(nil), def.DocumentPaths...)
	add := func(pat string) {
		for _, have := range patterns {
			if have == pat {
				return
			}
		}
		patterns = append(patterns, pat)
	}
	for _, dir := range cfg.Sync.EffectiveDesignDirs() {
		if clean := strings.Trim(path.Clean(strings.TrimSpace(filepath.ToSlash(dir))), "/"); clean != "" && clean != "." {
			add(globLiteral(clean) + "/**/*.md")
		}
	}
	for _, roadmap := range cfg.Sync.Roadmaps {
		if clean := path.Clean(strings.TrimSpace(filepath.ToSlash(roadmap))); clean != "" && clean != "." {
			add(globLiteral(clean))
		}
	}
	def.DocumentPaths = patterns
	return def, nil
}

// isBuiltinGitLean reports whether def is byte-for-byte the embedded git-lean charter.
func isBuiltinGitLean(def definition.Definition) bool {
	if def.Name != definition.GitLeanName {
		return false
	}
	builtin, err := definition.GitLean()
	if err != nil {
		return false
	}
	return reflect.DeepEqual(def, builtin)
}

// globLiteral escapes path.Match metacharacters so a configured directory or roadmap name
// matches itself literally rather than as a pattern.
func globLiteral(s string) string {
	var b strings.Builder
	for _, r := range s {
		if strings.ContainsRune(`*?[]\`, r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

func isDesignDocMarkdownPath(p string) bool {
	clean := path.Clean(strings.TrimSpace(filepath.ToSlash(p)))
	return strings.HasPrefix(clean, "docs/design/") && strings.HasSuffix(clean, ".md")
}

func (l *Loop) ownerQuestionDefinition(ctx context.Context, d Decision) (definition.Definition, error) {
	def, err := l.configuredDefinition(ctx)
	if err != nil {
		return definition.Definition{}, err
	}
	var recorded stager.StagedItem
	if l.cfg.Store != "" && d.ItemID != "" {
		if itemRec, readErr := readStagedItem(ctx, l.cfg.Store, l.cfg.Root, d.ItemID); readErr == nil {
			recorded = itemRec
		}
	}
	if recorded.ItemID == "" {
		recorded.ItemID = d.ItemID
	}
	if recorded.BodyRef == "" && d.BlockConflict != nil {
		recorded.BodyRef = d.BlockConflict.BodyRef
	}
	var candidates []string
	if d.BlockConflict != nil {
		candidates = append(candidates, blockConflictPaths(recorded, *d.BlockConflict)...)
	}
	if recorded.DesignDoc != "" {
		candidates = append(candidates, recorded.DesignDoc)
	}
	if recorded.BodyRef != "" {
		file, _, _ := strings.Cut(recorded.BodyRef, "#")
		if file != "" {
			candidates = append(candidates, file)
		}
	}
	candidates = append(candidates, recorded.AllowedPaths...)
	patterns := append([]string(nil), def.DocumentPaths...)
	addPattern := func(pat string) {
		for _, have := range patterns {
			if have == pat {
				return
			}
		}
		patterns = append(patterns, pat)
	}
	for _, raw := range candidates {
		clean := path.Clean(strings.TrimSpace(filepath.ToSlash(raw)))
		if clean == "." || clean == "" {
			continue
		}
		if clean == "docs" || clean == "docs/design" {
			addPattern("docs/design/**/*.md")
			continue
		}
		if isDesignDocMarkdownPath(clean) {
			if !def.MatchesDocumentPath(clean) {
				addPattern(clean)
			}
			if !strings.HasSuffix(clean, "-plan.md") {
				plan := strings.TrimSuffix(clean, ".md") + "-plan.md"
				if !def.MatchesDocumentPath(plan) {
					addPattern(plan)
				}
			}
		}
	}
	def.DocumentPaths = patterns
	return def, nil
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
		if id := findOpenVantageQuestionInDoc(p, []byte(raw)); id != "" {
			qFile, qID = p, id
			break
		}
	}
	return qFile, qID, changedDocs, nonDocChanged, nil
}

func findOpenVantageQuestionInDoc(relPath string, raw []byte) string {
	info := docquestions.ParseDocument(relPath, raw, docquestions.DefaultStages())
	for _, q := range info.Questions {
		if q.ID != "" && q.State != docquestions.QuestionAnswered {
			return q.ID
		}
	}
	return ""
}

// errOwnerQuestionOutsideDocs is returned when the conflict's document lies outside
// document_paths. An early cut may hold only document_paths (D-EL3), so no question is
// written and the conflict is held on the board for the owner instead of failing the fence.
var errOwnerQuestionOutsideDocs = errors.New("owner question target is outside document_paths")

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
	def, err := l.configuredDefinition(ctx)
	if err != nil {
		return false, err
	}
	if !def.MatchesDocumentPath(file) {
		l.reportf("loop: %s owner question target %s is outside document_paths; the question stays on the board for the owner\n", c.ItemID, file)
		return false, errOwnerQuestionOutsideDocs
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
	if errors.Is(err, item.ErrOwnerQuestionNoBlock) {
		// A companion-plan task passes the block check above but has no directive
		// block, and a plan may hold no question. Leave the report on the board
		// rather than hold the item as settle-failed.
		l.reportf("loop: %s is a companion-plan task with no directive block in %s; its owner question stays on the board\n", c.ItemID, file)
		return false, nil
	}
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
	l.heavyState.DetachedPoolMu.Lock()
	lease, ok := l.heavyState.CutWorktrees[lane]
	l.heavyState.DetachedPoolMu.Unlock()
	if ok && lease.Path != "" {
		return lease.Path
	}
	return filepath.Join(l.laneDirPath(lane), "cut-worktree")
}

func (l *Loop) prepareCutWorktree(ctx context.Context, lane, cutSHA string) (string, error) {
	if l.cfg.Root == "" {
		return l.laneTarget(lane), nil
	}
	l.cleanupCutWorktree(ctx, lane)
	cutWT, release, err := l.acquireDetachedWorktree(ctx, cutSHA)
	if err != nil {
		return "", err
	}
	l.heavyState.DetachedPoolMu.Lock()
	if l.heavyState.CutWorktrees == nil {
		l.heavyState.CutWorktrees = map[string]heavyproof.CutWorktreeLease{}
	}
	l.heavyState.CutWorktrees[lane] = heavyproof.CutWorktreeLease{Path: cutWT, Release: release}
	l.heavyState.DetachedPoolMu.Unlock()
	return cutWT, nil
}

func (l *Loop) cleanupCutWorktree(ctx context.Context, lane string) {
	if l.cfg.Root == "" {
		return
	}
	l.heavyState.DetachedPoolMu.Lock()
	lease, ok := l.heavyState.CutWorktrees[lane]
	if ok {
		delete(l.heavyState.CutWorktrees, lane)
	}
	l.heavyState.DetachedPoolMu.Unlock()
	if ok && lease.Release != nil {
		lease.Release()
	}
	legacyWT := filepath.Join(l.laneDirPath(lane), "cut-worktree")
	if _, err := os.Stat(legacyWT); err == nil {
		_, _ = l.git(ctx, l.cfg.Root, "worktree", "remove", "--force", legacyWT)
		_ = os.RemoveAll(legacyWT)
		_, _ = l.git(ctx, l.cfg.Root, "worktree", "prune")
	}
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
	def, err := l.ownerQuestionDefinition(ctx, d)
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
		l.recordEarlyCutGraph(ctx, d.ItemID, request.RunID, "empty", "")
		return laneOutcome{stop: l.releaseItemLaneWithoutReset(ctx, lane, d, request.RunID, branchHead)}
	case earlycut.OutcomeCut:
		cutWT, err := l.prepareCutWorktree(ctx, lane, cutRes.Commit)
		if err != nil {
			return laneOutcome{err: err}
		}

		l.recordEarlyCutGraph(ctx, d.ItemID, request.RunID, "cut", cutRes.Commit)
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

// recordEarlyCutGraph projects an owner question's cut, early landing and conflicts onto
// the item graph (rows 13, 23 to 25). The graph is a projection of the loop, so a
// refusal is dropped and never fails it.
func (l *Loop) recordEarlyCutGraph(ctx context.Context, itemID, runID, outcome, evidence string) {
	w := l.graphWriter()
	switch outcome {
	case "landed":
		_ = w.EarlyLanded(ctx, itemID, runID)
	case "conflict":
		_ = w.EarlyConflict(ctx, itemID, runID, evidence)
	case "refused":
		_ = w.EarlyRefused(ctx, itemID, runID, evidence)
	case "reverted":
		_ = w.EarlyReverted(ctx, itemID, runID, evidence)
	default:
		_ = w.EarlyCut(ctx, itemID, runID, outcome, evidence)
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
	c.Mover = ""
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := refuseTerminalItem(tx.Reader(), c.ItemID, "owner-question-empty-cut"); err != nil {
			return err
		}
		return recordConflictWithRecovery(tx, c, l.cfg.Now().UTC())
	})
}

func (l *Loop) handleEarlyCutConflict(ctx context.Context, d Decision, request run.Request, lane, target, branchHead, trunkTip string, conflictPaths []string) laneOutcome {
	l.recordEarlyCutGraph(ctx, d.ItemID, request.RunID, "conflict", strings.Join(conflictPaths, ", "))
	if d.BlockConflict != nil && d.BlockConflict.QuestionRef == "" && l.itemHasRunningWriter(ctx, d.ItemID) {
		l.queueEarlyCutRepair(ctx, bgactors.EarlyCutRepair{
			Kind:          bgactors.EarlyCutRepairConflict,
			ItemID:        d.ItemID,
			LaneID:        lane,
			RunID:         request.RunID,
			ConflictID:    d.ConflictID,
			BranchHead:    branchHead,
			TrunkTip:      trunkTip,
			ConflictPaths: append([]string(nil), conflictPaths...),
		})
		return laneOutcome{}
	}
	return l.applyEarlyCutConflict(ctx, d, request, lane, target, branchHead, trunkTip, conflictPaths)
}

func (l *Loop) applyEarlyCutConflict(ctx context.Context, d Decision, request run.Request, lane, target, branchHead, trunkTip string, conflictPaths []string) laneOutcome {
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
	l.recordEarlyCutGraph(ctx, candidate.ItemID, candidate.RunID, "refused", detail)
	if candidate.BlockConflict.QuestionRef == "" && l.itemHasRunningWriter(ctx, candidate.ItemID) {
		l.queueEarlyCutRepair(ctx, bgactors.EarlyCutRepair{
			Kind:       bgactors.EarlyCutRepairGateRefusal,
			ItemID:     candidate.ItemID,
			LaneID:     candidate.LaneID,
			RunID:      candidate.RunID,
			ConflictID: candidate.BlockConflict.ConflictID,
			BranchHead: candidate.BlockConflict.DesignBranchHeadSHA,
			Detail:     detail,
		})
		return nil
	}
	return l.applyEarlyCutGateRefusal(ctx, candidate.ItemID, candidate.RunID, *candidate.BlockConflict, detail)
}

func (l *Loop) applyEarlyCutGateRefusal(ctx context.Context, itemID, runID string, bc item.Conflict, detail string) error {
	c := bc
	c.Status = "raised"
	c.WaitingOn = "design"
	c.DesignRunID = runID
	c.QuestionRef = ""
	c.QuestionHead = ""
	c.QuestionRunID = ""
	if detail != "" {
		c.Text += "\n\nCut gate refusal:\n" + detail
	}
	return l.saveBlockConflict(ctx, c)
}

func isOwnerObstacleReport(log string) bool {
	if reportFooter(log) != "blocked" {
		return false
	}
	obs := parseObstacle(log)
	return obs.Kind == ObstacleOwner && obs.Problem == ""
}

func (l *Loop) settleWorkflowOwnerQuestion(ctx context.Context, d Decision, rec run.Record, target, nodeBase, base, head, log string, result *LoopResult) (bool, error) {
	if d.BlockConflict == nil || d.RunRequest == nil || !isConflictAnswerNode(d, "answer") || designNextActor(log) != DesignNextOwner {
		return false, nil
	}
	if l.nonLanding || l.cfg.Root == "" {
		return false, nil
	}
	commitBase := nodeBase
	if commitBase == "" || commitBase == base {
		commitBase = l.conflictAnswerSettlementBase(ctx, d, target, base, head)
	}
	noNewCommit := head == "" || commitBase == "" || head == base || head == commitBase ||
		(d.DesignContinuationHead != "" && head == d.DesignContinuationHead) ||
		(d.BlockConflict.ObjectorHeadSHA != "" && !conflictAnswerSkipsObjectorHead(d) && head == d.BlockConflict.ObjectorHeadSHA)
	qFile := ""
	if !noNewCommit {
		def, err := l.ownerQuestionDefinition(ctx, d)
		if err != nil {
			return true, err
		}
		committedFile, committedID, _, nonDocChanged, err := l.findCommittedOwnerQuestion(ctx, target, commitBase, head, def)
		if err != nil {
			return true, err
		}
		if len(nonDocChanged) > 0 {
			_ = l.nodeOutcome(ctx, d, "refused")
			c := Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: rec.RunID, Worktree: target, BaseSHA: commitBase, HeadSHA: head, Request: d.RunRequest, Seat: d.Seat, RefusalDetail: fmt.Sprintf("owner question commit modified non-document_paths: %s", strings.Join(nonDocChanged, ", "))}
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
		if errors.Is(prepErr, errOwnerQuestionOutsideDocs) {
			return false, nil
		}
		if prepErr != nil {
			var refErr ownerQuestionRefusalError
			if errors.As(prepErr, &refErr) {
				if refErr.Step == RefusalNodeOutput && isOwnerObstacleReport(log) {
					return false, nil
				}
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
		} else if !noNewCommit {
			if isOwnerObstacleReport(log) {
				return false, nil
			}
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

func isDesignDeliverableWorkflow(wf *Workflow) bool {
	if wf == nil {
		return false
	}
	switch wf.Name {
	case "scouted-design", "design-from-scouts", "doc-triage":
		return true
	default:
		return false
	}
}

func (l *Loop) itemSeat(ctx context.Context, itemID string) string {
	if l.cfg.Store == "" || itemID == "" {
		return ""
	}
	var seat string
	_ = l.readStore(ctx, func(r *store.Reader) error {
		_ = r.QueryRow(`SELECT COALESCE(seat, '') FROM items WHERE item_id = ?`, itemID).Scan(&seat)
		return nil
	})
	return seat
}

func (l *Loop) itemHasRunningWriter(ctx context.Context, itemID string) bool {
	if l.cfg.Store == "" || itemID == "" {
		return false
	}
	var running bool
	_ = l.readStore(ctx, func(r *store.Reader) error {
		err := r.QueryRow(`
			SELECT EXISTS(
				SELECT 1 FROM runs r
				LEFT JOIN node_runs nr ON nr.run_id = r.run_id
				WHERE r.item_id = ?
				  AND r.state NOT IN (?, ?, ?)
				  AND COALESCE(nr.seat, '') NOT IN ('scout', 'review')
			)`, itemID, run.StateExited, run.StateFailedToStart, run.StateTimedOut).Scan(&running)
		if err != nil && strings.Contains(err.Error(), "no such table") {
			return nil
		}
		return err
	})
	return running
}

func (l *Loop) latestItemConflict(ctx context.Context, itemID string) (item.Conflict, bool) {
	if l.cfg.Store == "" || itemID == "" {
		return item.Conflict{}, false
	}
	var c item.Conflict
	var found bool
	_ = l.readStore(ctx, func(r *store.Reader) error {
		var raw []byte
		if err := r.QueryRow(`SELECT payload FROM events WHERE kind = ? AND object_type = 'item' AND object_id = ? ORDER BY seq DESC LIMIT 1`, item.ConflictKind, itemID).Scan(&raw); err != nil {
			return nil
		}
		if err := json.Unmarshal(raw, &c); err == nil {
			found = true
		}
		return nil
	})
	return c, found
}

func (l *Loop) earlyCutPaths(ctx context.Context, req bgactors.EarlyCutRequest) ([]string, bool) {
	if l.nonLanding || l.cfg.Root == "" || req.BranchHead == "" || req.TriggerBase == "" || req.BranchHead == req.TriggerBase {
		return nil, false
	}
	target := l.laneTarget(req.LaneID)
	if target == "" {
		return nil, false
	}
	def, err := l.configuredDefinition(ctx)
	if err != nil {
		l.reportf("loop: early cut %s: reading definition: %v\n", req.ItemID, err)
		return nil, false
	}
	sel, err := earlycut.SelectPaths(ctx, target, def, req.TriggerBase, req.BranchHead, nil)
	if err != nil {
		l.reportf("loop: early cut %s: selecting paths: %v\n", req.ItemID, err)
		return nil, false
	}
	if sel.Outcome != earlycut.OutcomeSelected || len(sel.Paths) == 0 {
		return nil, false
	}
	return sel.Paths, true
}

func (l *Loop) queueAsyncEarlyCut(ctx context.Context, req bgactors.EarlyCutRequest) {
	paths, ok := l.earlyCutPaths(ctx, req)
	if !ok {
		return
	}
	req.Paths = paths
	if l.cfg.Store != "" {
		_ = l.graphWriter().ScheduleDesignAnswerCut(ctx, req.ItemID, req.DesignRunID, paths)
	}
	if l.actors.EnqueueEarlyCut(req) {
		go l.runAsyncEarlyCutLoop(ctx, req)
	}
}

func (l *Loop) runAsyncEarlyCutLoop(ctx context.Context, req bgactors.EarlyCutRequest) {
	defer l.actors.FinishEarlyCut(req.ItemID)
	for {
		l.executeAsyncEarlyCut(ctx, req)
		next, ok := l.actors.NextEarlyCut(req.ItemID)
		if !ok {
			return
		}
		req = next
	}
}

func (l *Loop) executeAsyncEarlyCut(ctx context.Context, req bgactors.EarlyCutRequest) {
	if ctx.Err() != nil {
		return
	}
	if err := l.checkItemTerminal(ctx, req.ItemID, "early-cut"); err != nil {
		return
	}
	target := l.laneTarget(req.LaneID)
	repo := l.cfg.Root
	if repo == "" {
		repo = target
	}
	def, err := l.configuredDefinition(ctx)
	if err != nil {
		l.reportf("loop: early cut %s: %v\n", req.ItemID, err)
		return
	}
	branchHead := req.BranchHead
	if latest, ok := l.latestItemConflict(ctx, req.ItemID); ok && latest.DesignBranchHeadSHA != "" {
		branchHead = latest.DesignBranchHeadSHA
	}
	lastTakeIn := req.LastTakeIn
	if lastTakeIn == "" {
		lastTakeIn = l.settleBase(req.LaneID, req.TriggerBase)
	}
	if err := l.ensureCommitInRoot(ctx, target, lastTakeIn); err != nil {
		l.reportf("loop: early cut %s: %v\n", req.ItemID, err)
		return
	}
	if err := l.ensureCommitInRoot(ctx, target, branchHead); err != nil {
		l.reportf("loop: early cut %s: %v\n", req.ItemID, err)
		return
	}
	trunkTip, err := l.revParse(ctx, repo, l.trunkRef())
	if err != nil {
		l.reportf("loop: early cut %s: %v\n", req.ItemID, err)
		return
	}
	cutRes, err := earlycut.BuildCut(ctx, repo, def, lastTakeIn, branchHead, trunkTip, req.Paths, "docs: cut design answer for "+req.ItemID)
	if err != nil {
		l.reportf("loop: early cut %s: %v\n", req.ItemID, err)
		return
	}
	switch cutRes.Outcome {
	case earlycut.OutcomeEmpty:
		l.recordEarlyCutGraph(ctx, req.ItemID, req.DesignRunID, "empty", "")
		return
	case earlycut.OutcomeConflict:
		bc := l.earlyCutConflictSnapshot(ctx, req, branchHead, lastTakeIn, "", trunkTip)
		_ = l.handleEarlyCutConflict(ctx, Decision{ItemID: req.ItemID, LaneID: req.LaneID, ConflictID: bc.ConflictID, BlockConflict: bc}, run.Request{RunID: req.DesignRunID, ItemID: req.ItemID, LaneID: req.LaneID}, req.LaneID, target, branchHead, trunkTip, cutRes.ConflictPaths)
		return
	case earlycut.OutcomeCut:
		l.recordEarlyCutGraph(ctx, req.ItemID, req.DesignRunID, "cut", cutRes.Commit)
		cutWT, err := l.prepareCutWorktree(ctx, req.LaneID, cutRes.Commit)
		if err != nil {
			l.reportf("loop: early cut %s: prepare worktree: %v\n", req.ItemID, err)
			return
		}
		defer l.cleanupCutWorktree(ctx, req.LaneID)
		bc := l.earlyCutConflictSnapshot(ctx, req, branchHead, lastTakeIn, cutRes.Commit, trunkTip)
		cutCand := Candidate{
			ItemID:        req.ItemID,
			LaneID:        req.LaneID,
			RunID:         req.DesignRunID,
			TickID:        req.TickID,
			Worktree:      cutWT,
			BaseSHA:       trunkTip,
			HeadSHA:       cutRes.Commit,
			LandingKind:   "early",
			Request:       &run.Request{RunID: req.DesignRunID, ItemID: req.ItemID, LaneID: req.LaneID},
			Seat:          "design",
			BlockConflict: bc,
		}
		var result LoopResult
		_, _, verifyErr := l.verify(ctx, &cutCand, &result, nil)
		if verifyErr != nil && asItemTerminal(verifyErr) == nil && !errors.Is(verifyErr, context.Canceled) {
			l.reportf("loop: early cut %s: %v\n", req.ItemID, verifyErr)
		}
		l.actors.SignalPass()
	}
}

func (l *Loop) earlyCutConflictSnapshot(ctx context.Context, req bgactors.EarlyCutRequest, branchHead, lastTakeIn, cutSHA, trunkTip string) *item.Conflict {
	var bc item.Conflict
	if existing, ok := l.latestItemConflict(ctx, req.ItemID); ok {
		bc = existing
	} else {
		conflictID := req.ConflictID
		if conflictID == "" {
			conflictID = "early-cut-" + req.DesignRunID
		}
		bc = item.Conflict{
			ConflictID: conflictID,
			ItemID:     req.ItemID,
			RunID:      req.DesignRunID,
		}
	}
	bc.DesignRunID = req.DesignRunID
	bc.DesignBranchHeadSHA = branchHead
	bc.LastTakeInSHA = lastTakeIn
	bc.CutSHA = cutSHA
	bc.CutTrunkSHA = trunkTip
	return &bc
}

func (l *Loop) handleEarlyCutRevert(ctx context.Context, of landingOf, landing, revertCommit string, ids []string, detail string) error {
	var pulledPaths []string
	if l.cfg.Root != "" && landing != "" {
		if out, err := l.git(ctx, l.cfg.Root, "diff-tree", "--no-commit-id", "--name-only", "-r", landing+"^.."+landing); err == nil {
			for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
				if p := strings.TrimSpace(line); p != "" {
					pulledPaths = append(pulledPaths, p)
				}
			}
		}
	}
	branchHead := ""
	conflictID := ""
	if c, ok := l.latestItemConflict(ctx, of.ItemID); ok {
		branchHead = c.DesignBranchHeadSHA
		conflictID = c.ConflictID
	}
	lane := ""
	if l.cfg.Store != "" && of.RunID != "" {
		_ = l.readStore(ctx, func(r *store.Reader) error {
			_ = r.QueryRow(`SELECT COALESCE(lane_id, '') FROM runs WHERE run_id = ?`, of.RunID).Scan(&lane)
			return nil
		})
	}
	if lane == "" {
		lane = of.ItemID
	}
	repair := bgactors.EarlyCutRepair{
		Kind:         bgactors.EarlyCutRepairRevert,
		ItemID:       of.ItemID,
		LaneID:       lane,
		RunID:        of.RunID,
		ConflictID:   conflictID,
		BranchHead:   branchHead,
		PulledPaths:  pulledPaths,
		RevertCommit: revertCommit,
		RevertedSHA:  landing,
		Detail:       detail,
	}
	l.recordEarlyCutGraph(ctx, of.ItemID, of.RunID, "reverted", detail)
	if l.itemHasRunningWriter(ctx, of.ItemID) {
		l.queueEarlyCutRepair(ctx, repair)
		return nil
	}
	return l.applyEarlyCutRevertRepair(ctx, repair)
}

func (l *Loop) applyEarlyCutRevertRepair(ctx context.Context, repair bgactors.EarlyCutRepair) error {
	target := l.laneTarget(repair.LaneID)
	if target != "" && repair.BranchHead != "" && len(repair.PulledPaths) > 0 {
		if _, err := os.Stat(target); err == nil {
			_ = l.ensureCommitInTarget(ctx, target, repair.BranchHead)
			if err := earlycut.RestoreRevertedDocuments(ctx, target, repair.BranchHead, repair.PulledPaths); err != nil {
				l.reportf("loop: restore reverted documents for %s from %s: %v\n", repair.ItemID, shortSHA(repair.BranchHead), err)
			}
		}
	}
	c, ok := l.latestItemConflict(ctx, repair.ItemID)
	if !ok {
		conflictID := repair.ConflictID
		if conflictID == "" {
			conflictID = "early-cut-revert-" + repair.RunID
		}
		c = item.Conflict{
			ConflictID: conflictID,
			ItemID:     repair.ItemID,
			RunID:      repair.RunID,
		}
	}
	c.Status = "raised"
	c.WaitingOn = "design"
	c.DesignRunID = repair.RunID
	if repair.BranchHead != "" {
		c.DesignBranchHeadSHA = repair.BranchHead
	}
	c.QuestionRef = ""
	c.QuestionHead = ""
	c.QuestionRunID = ""
	c.Text += fmt.Sprintf("\n\nEarly landing %s was reverted by %s.\n%s\nRestored pulled documents from %s via RestoreRevertedDocuments: %s.\nFix the documents on the item branch before cutting again.",
		shortSHA(repair.RevertedSHA), shortSHA(repair.RevertCommit), repair.Detail, shortSHA(repair.BranchHead), strings.Join(repair.PulledPaths, ", "))
	return l.saveBlockConflict(ctx, c)
}

// earlyCutRepairQueuedPayload is the event payload tillr-view reads to show a cut repair waiting
// on a running writer.
type earlyCutRepairQueuedPayload struct {
	Kind          string   `json:"kind"`
	ItemID        string   `json:"item_id"`
	LaneID        string   `json:"lane_id,omitempty"`
	RunID         string   `json:"run_id,omitempty"`
	ConflictID    string   `json:"conflict_id,omitempty"`
	BranchHead    string   `json:"branch_head,omitempty"`
	TrunkTip      string   `json:"trunk_tip,omitempty"`
	Detail        string   `json:"detail,omitempty"`
	ConflictPaths []string `json:"conflict_paths,omitempty"`
	PulledPaths   []string `json:"pulled_paths,omitempty"`
	RevertCommit  string   `json:"revert_commit,omitempty"`
	RevertedSHA   string   `json:"reverted_sha,omitempty"`
}

// queueEarlyCutRepair holds a repair until the item's writer ends and records that it waits.
func (l *Loop) queueEarlyCutRepair(ctx context.Context, r bgactors.EarlyCutRepair) {
	l.actors.QueueEarlyCutRepair(r)
	if l.cfg.Store == "" {
		return
	}
	err := appendJudgment(ctx, l.cfg.Store, earlyCutRepairQueuedKind, "item", r.ItemID, earlyCutRepairQueuedPayload{
		Kind: string(r.Kind), ItemID: r.ItemID, LaneID: r.LaneID, RunID: r.RunID, ConflictID: r.ConflictID,
		BranchHead: r.BranchHead, TrunkTip: r.TrunkTip, Detail: r.Detail, ConflictPaths: r.ConflictPaths,
		PulledPaths: r.PulledPaths, RevertCommit: r.RevertCommit, RevertedSHA: r.RevertedSHA,
	}, l.cfg.Now().UTC())
	if err != nil {
		l.reportf("loop: record queued early cut repair %s: %v\n", r.ItemID, err)
	}
}

// clearEarlyCutRepairs records that the waiting repairs for itemID were drained.
func (l *Loop) clearEarlyCutRepairs(ctx context.Context, itemID string, drained []bgactors.EarlyCutRepair) {
	if len(drained) == 0 || l.cfg.Store == "" {
		return
	}
	payload := map[string]any{"item_id": itemID, "repairs": len(drained)}
	if err := appendJudgment(ctx, l.cfg.Store, earlyCutRepairClearedKind, "item", itemID, payload, l.cfg.Now().UTC()); err != nil {
		l.reportf("loop: record cleared early cut repairs %s: %v\n", itemID, err)
	}
}

func (l *Loop) flushPendingEarlyCutRepairs(ctx context.Context) {
	for _, itemID := range l.actors.ItemsWithEarlyCutRepairs() {
		if l.itemHasRunningWriter(ctx, itemID) {
			continue
		}
		_, ended, err := l.terminalItemState(ctx, itemID)
		if err == nil && ended {
			l.clearEarlyCutRepairs(ctx, itemID, l.actors.DrainEarlyCutRepairs(itemID))
			continue
		}
		repairs := l.actors.DrainEarlyCutRepairs(itemID)
		l.clearEarlyCutRepairs(ctx, itemID, repairs)
		for _, r := range repairs {
			switch r.Kind {
			case bgactors.EarlyCutRepairGateRefusal:
				c, ok := l.latestItemConflict(ctx, r.ItemID)
				if !ok {
					c = item.Conflict{ConflictID: r.ConflictID, ItemID: r.ItemID, RunID: r.RunID, DesignBranchHeadSHA: r.BranchHead}
				}
				if err := l.applyEarlyCutGateRefusal(ctx, r.ItemID, r.RunID, c, r.Detail); err != nil {
					l.reportf("loop: flush early cut gate refusal %s: %v\n", r.ItemID, err)
				}
			case bgactors.EarlyCutRepairConflict:
				c, ok := l.latestItemConflict(ctx, r.ItemID)
				if !ok {
					c = item.Conflict{ConflictID: r.ConflictID, ItemID: r.ItemID, RunID: r.RunID, DesignBranchHeadSHA: r.BranchHead}
				}
				d := Decision{ItemID: r.ItemID, LaneID: r.LaneID, ConflictID: c.ConflictID, BlockConflict: &c}
				res := l.applyEarlyCutConflict(ctx, d, run.Request{RunID: r.RunID, ItemID: r.ItemID, LaneID: r.LaneID}, r.LaneID, l.laneTarget(r.LaneID), r.BranchHead, r.TrunkTip, r.ConflictPaths)
				if res.err != nil {
					l.reportf("loop: flush early cut conflict %s: %v\n", r.ItemID, res.err)
				}
			case bgactors.EarlyCutRepairRevert:
				if err := l.applyEarlyCutRevertRepair(ctx, r); err != nil {
					l.reportf("loop: flush early cut revert %s: %v\n", r.ItemID, err)
				}
			}
		}
		if len(repairs) > 0 {
			l.actors.SignalPass()
		}
	}
}

const ownerRecoverySlot = "owner"

func recordConflictWithRecovery(tx *store.Tx, c item.Conflict, at time.Time) error {
	if c.Status == "question" && c.WaitingOn == "owner" {
		return publishRecoveryOwnerQuestion(tx, c, true, at)
	}
	return item.RecordConflict(tx, c, at)
}

func prepareRecoveryOwnerEpisode(tx *store.Tx, c item.Conflict, at time.Time) (string, error) {
	r := tx.Reader()
	var id string
	err := r.QueryRow(`SELECT episode_id FROM recovery_episodes WHERE item_id=? AND state='awaiting' AND consumed_at=0 AND owner_conflict_id=''
 ORDER BY admission_seq DESC LIMIT 1`, c.ItemID).Scan(&id)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if id != "" {
		return id, nil
	}
	gen, _, err := recoveryItemLifetime(r, c.ItemID)
	if err != nil {
		return "", err
	}
	root, err := recoveryRoot(r, c.ItemID)
	if err != nil {
		return "", err
	}
	key, _ := json.Marshal([]string{c.ConflictID, c.QuestionRef, c.QuestionRunID, c.QuestionHead})
	id = episodeIdentity(c.ItemID, gen, string(key), ownerRecoverySlot)
	_, err = tx.Exec(`INSERT INTO recovery_episodes(episode_id,root_id,item_id,generation,slot,cause,state,action_count,created_at,updated_at)
 VALUES(?,?,?,?,?,'owner-question','awaiting',1,?,?) ON CONFLICT(episode_id) DO NOTHING`, id, root, c.ItemID, gen, ownerRecoverySlot, at.UnixMilli(), at.UnixMilli())
	if err != nil {
		return "", err
	}
	return id, nil
}

// publishPilotRecoveryOwnerQuestion publishes the forced designer's actionable
// queue question without inventing a Vantage document reference.
func publishPilotRecoveryOwnerQuestion(tx *store.Tx, itemID, episodeID, runID, head, question string, at time.Time) error {
	return publishRecoveryOwnerQuestion(tx, item.Conflict{ItemID: itemID, ConflictID: episodeID, RunID: runID, Text: fmt.Sprintf("Pilot recovery %s, designer %s: %s", episodeID, runID, question), Status: "owner", WaitingOn: "owner", ObstacleKind: "owner", Mover: "owner", QuestionRunID: runID, QuestionHead: head}, true, at)
}

func publishRecoveryOwnerQuestion(tx *store.Tx, c item.Conflict, blocking bool, at time.Time) error {
	if !blocking {
		return batchRecoveryOwnerQuestion(tx, c, at)
	}
	var existing bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM recovery_episodes WHERE item_id=? AND owner_conflict_id=? AND owner_question_ref=? AND owner_conflict_id!='')`, c.ItemID, c.ConflictID, c.QuestionRef).Scan(&existing); err != nil {
		return err
	}
	if existing {
		return nil
	}
	// A newer question supersedes an earlier obligation for the same item, not a different item's wait.
	if _, err := tx.Exec(`UPDATE owner_notification_obligations SET state='cancelled', updated_at=? WHERE item_id=? AND blocking=1 AND state IN ('pending','failed')`, at.UnixMilli(), c.ItemID); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE recovery_episodes SET state='settled',outcome='owner-superseded',consumed_at=?,updated_at=?
 WHERE item_id=? AND owner_conflict_id!='' AND consumed_at=0`, at.UnixMilli(), at.UnixMilli(), c.ItemID); err != nil {
		return err
	}
	id, err := prepareRecoveryOwnerEpisode(tx, c, at)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE recovery_episodes SET owner_conflict_id=?,owner_question_ref=?,updated_at=? WHERE episode_id=?`, c.ConflictID, c.QuestionRef, at.UnixMilli(), id); err != nil {
		return err
	}
	if err := appendEpisodeEvent(tx, recoveryEpisodeKind, id, c.ItemID, "owner-publication", at); err != nil {
		return err
	}
	refused, err := attemptOwnerPublication(tx, c, at)
	if err != nil {
		return err
	}
	if refused == nil {
		return recordOwnerObligation(tx, id, c, blocking, at)
	}
	payload, err := json.Marshal(c)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE recovery_episodes SET reentry_evidence=? WHERE episode_id=?`, string(payload), id); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO owner_notification_obligations(episode_id,item_id,conflict_id,question_ref,blocking,state,last_error,created_at,updated_at)
 VALUES(?,?,?,?,?,'pending',?,?,?)`, id, c.ItemID, c.ConflictID, c.QuestionRef, blocking, refused.Error(), at.UnixMilli(), at.UnixMilli()); err != nil {
		return err
	}
	_, err = item.RecordHold(tx, item.HoldRecord{ItemID: c.ItemID, Cause: item.HoldCauseConflictOwner, AuthorizedMover: "drain", ReleasePredicate: "owner-publication", InputDigest: id}, at)
	return err
}

// A batch is informational: it neither changes the item's conflict nor supersedes
// an existing blocking obligation.
func batchRecoveryOwnerQuestion(tx *store.Tx, c item.Conflict, at time.Time) error {
	r := tx.Reader()
	gen, _, err := recoveryItemLifetime(r, c.ItemID)
	if err != nil {
		return err
	}
	root, err := recoveryRoot(r, c.ItemID)
	if err != nil {
		return err
	}
	key, _ := json.Marshal([]string{c.ConflictID, c.QuestionRef, c.QuestionRunID, c.QuestionHead})
	id := episodeIdentity(c.ItemID, gen, string(key), "owner-batched")
	res, err := tx.Exec(`INSERT INTO recovery_episodes(episode_id,root_id,item_id,generation,slot,cause,state,outcome,owner_question_ref,action_count,created_at,updated_at,consumed_at)
 VALUES(?,?,?,?,'owner-batched','owner-question','settled','owner-batched',?,1,?,?,?) ON CONFLICT(episode_id) DO NOTHING`, id, root, c.ItemID, gen, c.QuestionRef, at.UnixMilli(), at.UnixMilli(), at.UnixMilli())
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 0 {
		return err
	}
	if err := appendEpisodeEvent(tx, recoveryEpisodeKind, id, c.ItemID, "owner-batched", at); err != nil {
		return err
	}
	return recordOwnerObligation(tx, id, c, false, at)
}

func attemptOwnerPublication(tx *store.Tx, c item.Conflict, at time.Time) (refused, err error) {
	if _, err = tx.Exec(`SAVEPOINT owner_publication`); err != nil {
		return nil, err
	}
	refused = item.RecordConflict(tx, c, at)
	if refused != nil {
		if _, err = tx.Exec(`ROLLBACK TO SAVEPOINT owner_publication`); err != nil {
			return nil, err
		}
	}
	_, err = tx.Exec(`RELEASE SAVEPOINT owner_publication`)
	return refused, err
}

func recordOwnerObligation(tx *store.Tx, id string, c item.Conflict, blocking bool, at time.Time) error {
	state, seq := "batched", int64(0)
	if blocking {
		state = "pending"
		payload, err := json.Marshal(map[string]string{"episode_id": id, "item_id": c.ItemID, "question_ref": c.QuestionRef, "conflict_id": c.ConflictID})
		if err != nil {
			return err
		}
		seq, err = tx.Append(event.Event{Kind: ownerNotificationPendingKind, ObjectType: "item", ObjectID: &c.ItemID, Payload: payload, At: at})
		if err != nil {
			return err
		}
	}
	_, err := tx.Exec(`INSERT INTO owner_notification_obligations(episode_id,item_id,conflict_id,question_ref,blocking,state,event_seq,created_at,updated_at)
 VALUES(?,?,?,?,?,?,?,?,?) ON CONFLICT(episode_id) DO UPDATE SET state=excluded.state,event_seq=excluded.event_seq,last_error='',updated_at=excluded.updated_at`, id, c.ItemID, c.ConflictID, c.QuestionRef, blocking, state, seq, at.UnixMilli(), at.UnixMilli())
	return err
}

type ownerReconciliation struct {
	id, itemID, evidence string
	blocking             bool
	seq, attempts        int64
}

func pendingOwnerFailures(r *store.Reader) ([]ownerReconciliation, error) {
	rows, err := r.Query(`SELECT n.episode_id,n.item_id,e.reentry_evidence,n.blocking,n.event_seq,n.attempts
 FROM owner_notification_obligations n JOIN recovery_episodes e USING(episode_id)
 WHERE n.state='pending' AND n.last_error!='' ORDER BY n.created_at,n.episode_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ownerReconciliation
	for rows.Next() {
		var o ownerReconciliation
		if err := rows.Scan(&o.id, &o.itemID, &o.evidence, &o.blocking, &o.seq, &o.attempts); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

func reconcileRecoveryOwnerNotifications(tx *store.Tx, at time.Time) error {
	pending, err := pendingOwnerFailures(tx.Reader())
	if err != nil {
		return err
	}
	for _, o := range pending {
		res, err := tx.Exec(`UPDATE owner_notification_obligations SET reconcile_retries=1,updated_at=? WHERE episode_id=? AND reconcile_retries<1`, at.UnixMilli(), o.id)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if o.seq != 0 {
			if o.attempts >= 2 {
				if err := failOwnerRecovery(tx, o, "owner-delivery-failed", at); err != nil {
					return err
				}
			}
			continue
		}
		if n != 1 {
			continue
		}
		if err := retryOwnerPublication(tx, o, at); err != nil {
			return err
		}
	}
	return nil
}

func retryOwnerPublication(tx *store.Tx, o ownerReconciliation, at time.Time) error {
	var c item.Conflict
	if err := json.Unmarshal([]byte(o.evidence), &c); err != nil {
		return err
	}
	refused, err := attemptOwnerPublication(tx, c, at)
	if err != nil {
		return err
	}
	if refused != nil {
		if _, err := tx.Exec(`UPDATE owner_notification_obligations SET last_error=? WHERE episode_id=?`, refused.Error(), o.id); err != nil {
			return err
		}
		return failOwnerRecovery(tx, o, "owner-publication-failed", at)
	}
	var holdID string
	err = tx.QueryRow(`SELECT hold_id FROM holds WHERE item_id=? AND cause=? AND state='active' AND release_predicate='owner-publication' AND input_digest=?`, c.ItemID, item.HoldCauseConflictOwner, o.id).Scan(&holdID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if holdID != "" {
		if err := item.ClearHold(tx, holdID, "drain", "", at); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`UPDATE recovery_episodes SET reentry_evidence='' WHERE episode_id=?`, o.id); err != nil {
		return err
	}
	return recordOwnerObligation(tx, o.id, c, o.blocking, at)
}

func failOwnerRecovery(tx *store.Tx, o ownerReconciliation, outcome string, at time.Time) error {
	if _, err := tx.Exec(`UPDATE owner_notification_obligations SET state='failed',updated_at=? WHERE episode_id=? AND state='pending'`, at.UnixMilli(), o.id); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE recovery_episodes SET state='failed',outcome=?,failed_requirement=?,updated_at=? WHERE episode_id=? AND state='awaiting' AND consumed_at=0`, outcome, outcome, at.UnixMilli(), o.id); err != nil {
		return err
	}
	if err := appendEpisodeEvent(tx, ownerNotificationFailedKind, o.id, o.itemID, outcome, at); err != nil {
		return err
	}
	return episodeAlert(tx, "owner-delivery:"+o.id, o.itemID, outcome, at)
}

// matchingRecoveryOwnerAnswer allows pre-C3 publications but never binds to a former question.
func matchingRecoveryOwnerAnswer(r *store.Reader, c item.Conflict) (id string, ok bool, err error) {
	var exists bool
	if err = r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='recovery_episodes')`).Scan(&exists); err != nil || !exists {
		return "", !exists, err
	}
	var conflict, ref, state, outcome string
	var consumed int64
	err = r.QueryRow(`SELECT episode_id,owner_conflict_id,owner_question_ref,state,outcome,consumed_at FROM recovery_episodes
 WHERE item_id=? AND owner_conflict_id!='' ORDER BY created_at DESC, rowid DESC LIMIT 1`, c.ItemID).Scan(&id, &conflict, &ref, &state, &outcome, &consumed)
	if errors.Is(err, sql.ErrNoRows) {
		return "", true, nil
	}
	if err != nil {
		return "", false, err
	}
	return id, consumed == 0 && conflict == c.ConflictID && ref == c.QuestionRef && (state == "awaiting" || outcome == "owner-delivery-failed"), nil
}

func consumeRecoveryOwnerAnswer(tx *store.Tx, c item.Conflict, answer string, at time.Time) (bool, error) {
	id, ok, err := matchingRecoveryOwnerAnswer(tx.Reader(), c)
	if err != nil || !ok || id == "" {
		return ok, err
	}
	res, err := tx.Exec(`UPDATE recovery_episodes SET state='settled',outcome='owner-answered',failed_requirement='',reentry_evidence=?,consumed_at=?,updated_at=?
 WHERE episode_id=? AND consumed_at=0 AND owner_conflict_id=? AND owner_question_ref=?
 AND (state='awaiting' OR outcome='owner-delivery-failed')`, answer, at.UnixMilli(), at.UnixMilli(), id, c.ConflictID, c.QuestionRef)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil || n != 1 {
		return false, err
	}
	if _, err := tx.Exec(`UPDATE owner_notification_obligations SET state='cancelled',updated_at=? WHERE episode_id=? AND state IN ('pending','batched')`, at.UnixMilli(), id); err != nil {
		return false, err
	}
	return true, appendEpisodeEvent(tx, recoveryEpisodeKind, id, c.ItemID, "owner-answered", at)
}
