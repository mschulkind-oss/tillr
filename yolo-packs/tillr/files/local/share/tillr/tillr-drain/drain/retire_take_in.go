// Architecture and invariants: docs/design/retire-block-after-trunk-take-in.md
package drain

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/earlycut"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// takeInConflict is a trunk take-in that git could not merge. The lane is back on the
// worker head, and the candidate goes to conflict repair.
type takeInConflict struct {
	ItemID, Tip string
	Reports     []string
}

func (e *takeInConflict) Error() string {
	return fmt.Sprintf("taking trunk %s into %s before retiring its block conflicts in %s",
		shortSHA(e.Tip), e.ItemID, strings.Join(conflictPaths(e.Reports), ", "))
}

// retirementBlockRef answers the item's body_ref and whether a missing document block is a
// fault for it. Filed requests, design and graduation items, companion-plan tasks and items
// whose block was already retired have no block to find.
func (l *Loop) retirementBlockRef(ctx context.Context, candidate Candidate) (bodyRef string, required bool, err error) {
	if l.cfg.Store == "" {
		return "", false, nil
	}
	var isRequest, alreadyRetired bool
	err = l.readStore(ctx, func(r *store.Reader) error {
		err := r.QueryRow(`SELECT COALESCE(body_ref, '') FROM items WHERE item_id = ?`, candidate.ItemID).Scan(&bodyRef)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if isRequest, err = isFiledRequest(r, candidate.ItemID); err != nil {
			return err
		}
		return r.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE kind = ? AND json_extract(payload, '$.item_id') = ?)`, candidateRetirementKind, candidate.ItemID).Scan(&alreadyRetired)
	})
	if err != nil {
		return "", false, err
	}
	bodyDoc, _, _ := strings.Cut(bodyRef, "#")
	isCompanionPlanTask := strings.HasSuffix(filepath.ToSlash(filepath.Clean(bodyDoc)), "-plan.md")
	required = bodyRef != "" && !isRequest && !alreadyRetired && !isCompanionPlanTask &&
		!isDesignItemWithSource(candidate.Kind, candidate.IntakeSource, candidate.ItemID) &&
		!strings.HasPrefix(candidate.ItemID, "item-graduate-")
	return bodyRef, required, nil
}

// blockAtCommit answers whether doc holds the item's block at commit. An absent document
// holds none; a failed read stays an error.
func (l *Loop) blockAtCommit(ctx context.Context, commit, doc, itemID string) (bool, error) {
	listed, err := l.git(ctx, l.cfg.Root, "ls-tree", "--full-tree", "--name-only", commit, "--", doc)
	if err != nil || strings.TrimSpace(listed) == "" {
		return false, err
	}
	text, err := l.git(ctx, l.cfg.Root, "show", commit+":"+doc)
	if err != nil {
		return false, err
	}
	_, found := item.RetireItemBlock(text, itemID)
	return found, nil
}

// staleBaseTip answers the trunk tip to take in before retirement, or "" when the
// candidate's missing block (if any) is not explained by a base older than the block
// (D-RBT1). A worker that deleted its block, a head already holding the tip, and a
// candidate trunk repair already rebased all answer "".
func (l *Loop) staleBaseTip(ctx context.Context, candidate Candidate) (string, error) {
	if l.cfg.Root == "" || l.cfg.Store == "" || candidate.LandingKind == "early" ||
		candidate.RebasedFromHead != "" || !candidateUsesTrunkSquash(candidate) {
		return "", nil
	}
	bodyRef, required, err := l.retirementBlockRef(ctx, candidate)
	if err != nil || !required {
		return "", err
	}
	docs, err := item.ReadSyncDocuments(candidate.Worktree)
	if err != nil {
		return "", Externalf("reading candidate documents for retirement: %v", err)
	}
	for _, doc := range docs {
		if _, present := item.RetireItemBlock(string(doc.Content), candidate.ItemID); present {
			return "", nil
		}
	}
	file, _, _ := strings.Cut(bodyRef, "#")
	file = path.Clean(filepath.ToSlash(strings.TrimSpace(file)))
	if file == "." || path.IsAbs(file) || strings.HasPrefix(file, "../") {
		return "", nil
	}
	tip, err := l.revParse(ctx, l.cfg.Root, l.trunkRef())
	if err != nil {
		return "", err
	}
	if atTip, err := l.blockAtCommit(ctx, tip, file, candidate.ItemID); err != nil || !atTip {
		return "", err
	}
	if atBase, err := l.blockAtCommit(ctx, candidate.BaseSHA, file, candidate.ItemID); err != nil || atBase {
		return "", err
	}
	if !l.isCommitAncestor(ctx, l.cfg.Root, candidate.BaseSHA, tip) ||
		l.isCommitAncestor(ctx, candidate.Worktree, candidate.HeadSHA, tip) ||
		l.isCommitAncestor(ctx, candidate.Worktree, tip, candidate.HeadSHA) {
		return "", ctx.Err()
	}
	return tip, nil
}

// takeInTrunkForRetirement merges tip into the candidate, never rebasing it, and moves the
// candidate's base to tip (D-RBT2). The intent is recorded before the merge, so a restarted
// loop recognizes the merge commit as its own (recoverTakeIn).
func (l *Loop) takeInTrunkForRetirement(ctx context.Context, candidate Candidate, tip string) (Candidate, error) {
	worker := candidate.HeadSHA
	if err := l.restoreCandidateLane(ctx, candidate, worker); err != nil {
		return candidate, err
	}
	intent := candidate
	intent.TakeInHeadSHA, intent.TakeInTipSHA = worker, tip
	if err := l.recordCandidateBinding(ctx, candidatePreparedKind, intent); err != nil {
		return candidate, err
	}
	var merged earlycut.MergeResult
	if err := l.withLaneIndexLock(ctx, candidate, func() error {
		var err error
		merged, err = earlycut.TakeInMerge(ctx, candidate.Worktree, tip, []string{worker})
		return err
	}); err != nil {
		if ctx.Err() != nil {
			return candidate, ctx.Err()
		}
		return candidate, Externalf("taking trunk %s into %s: %v", shortSHA(tip), candidate.ItemID, err)
	}
	if merged.Outcome == earlycut.OutcomeConflict {
		conflict := &takeInConflict{ItemID: candidate.ItemID, Tip: tip}
		for _, p := range append(merged.ConflictPaths, merged.MirrorPaths...) {
			conflict.Reports = append(conflict.Reports, "CONFLICT (content): Merge conflict in "+p)
		}
		// Nothing was merged, so the intent must not describe the lane repair works in.
		if err := l.recordCandidateBinding(ctx, candidatePreparedKind, candidate); err != nil {
			return candidate, err
		}
		return candidate, conflict
	}
	taken, err := l.recoverTakeIn(ctx, intent)
	if err != nil {
		return candidate, err
	}
	if taken.BaseSHA != tip {
		return candidate, Externalf("taking trunk %s into %s left the lane on its worker head", shortSHA(tip), candidate.ItemID)
	}
	if err := l.recordMirrorRebasedCandidate(ctx, taken); err != nil {
		return candidate, err
	}
	l.reportf("loop: took trunk %s into %s before retirement: its document block landed after base %s\n",
		shortSHA(tip), candidate.ItemID, shortSHA(candidate.BaseSHA))
	return taken, nil
}

// recoverTakeIn reads the lane against a recorded take-in intent. A lane still on the worker
// head never merged, so the intent is dropped; a commit with exactly the recorded worker
// head and tip as parents is the take-in. It only reads: the caller records a moved base.
func (l *Loop) recoverTakeIn(ctx context.Context, candidate Candidate) (Candidate, error) {
	head, err := l.revParse(ctx, candidate.Worktree, "HEAD")
	if err != nil {
		return candidate, err
	}
	if head == candidate.TakeInHeadSHA {
		candidate.ClearTakeIn()
		return candidate, nil
	}
	line, err := l.git(ctx, candidate.Worktree, "rev-list", "--parents", "-n", "1", head)
	if err != nil {
		return candidate, err
	}
	if f := strings.Fields(line); len(f) != 3 || f[1] != candidate.TakeInHeadSHA || f[2] != candidate.TakeInTipSHA {
		return candidate, Externalf("candidate %s HEAD %s is not the recorded take-in of trunk %s into %s",
			candidate.ItemID, shortSHA(head), shortSHA(candidate.TakeInTipSHA), shortSHA(candidate.TakeInHeadSHA))
	}
	candidate.BaseSHA, candidate.HeadSHA = candidate.TakeInTipSHA, head
	candidate.RebasedFromHead = candidate.TakeInHeadSHA
	return candidate, nil
}
