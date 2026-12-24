package retiretaking

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/earlycut"
	"github.com/mschulkind-oss/tillr-drain/internal/judgesettle"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

type Candidate = judgesettle.Candidate

// Conflict is a trunk take-in that git could not merge.
type Conflict struct {
	ItemID, Tip string
	Reports     []string
}

func (e *Conflict) Error() string {
	return fmt.Sprintf("taking trunk %s into %s before retiring its block conflicts in %s",
		boundary.ShortSHA(e.Tip), e.ItemID, strings.Join(runhistory.ConflictPaths(e.Reports), ", "))
}

// BlockRef answers the item's body_ref and whether a missing document block is a fault.
func BlockRef(
	storePath, retirementKind string,
	candidate Candidate,
	readStore func(func(*store.Reader) error) error,
	isRequest func(*store.Reader, string) (bool, error),
	isDesignItem func(string, string, string) bool,
) (bodyRef string, required bool, err error) {
	if storePath == "" {
		return "", false, nil
	}
	var filedRequest, alreadyRetired bool
	err = readStore(func(r *store.Reader) error {
		err := r.QueryRow(`SELECT COALESCE(body_ref, '') FROM items WHERE item_id = ?`, candidate.ItemID).Scan(&bodyRef)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if filedRequest, err = isRequest(r, candidate.ItemID); err != nil {
			return err
		}
		return r.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE kind = ? AND json_extract(payload, '$.item_id') = ?)`, retirementKind, candidate.ItemID).Scan(&alreadyRetired)
	})
	if err != nil {
		return "", false, err
	}
	bodyDoc, _, _ := strings.Cut(bodyRef, "#")
	companionPlan := strings.HasSuffix(filepath.ToSlash(filepath.Clean(bodyDoc)), "-plan.md")
	required = bodyRef != "" && !filedRequest && !alreadyRetired && !companionPlan &&
		!isDesignItem(candidate.Kind, candidate.IntakeSource, candidate.ItemID) &&
		!strings.HasPrefix(candidate.ItemID, "item-graduate-")
	return bodyRef, required, nil
}

// BlockAtCommit answers whether doc holds itemID's block at commit.
func BlockAtCommit(ctx context.Context, commit, doc, itemID string, git func(context.Context, string, ...string) (string, error)) (bool, error) {
	listed, err := git(ctx, "ls-tree", "--full-tree", "--name-only", commit, "--", doc)
	if err != nil || strings.TrimSpace(listed) == "" {
		return false, err
	}
	text, err := git(ctx, "show", commit+":"+doc)
	if err != nil {
		return false, err
	}
	_, found := item.RetireItemBlock(text, itemID)
	return found, nil
}

// StaleBaseOps supplies the Loop-bound Git and store observations used by StaleBaseTip.
type StaleBaseOps struct {
	BlockRef        func(context.Context, Candidate) (string, bool, error)
	BlockAtCommit   func(context.Context, string, string, string) (bool, error)
	RevParseTrunk   func(context.Context) (string, error)
	IsTrunkAncestor func(context.Context, string, string) bool
	IsLaneAncestor  func(context.Context, Candidate, string, string) bool
	UsesTrunkSquash func(Candidate) bool
}

// StaleBaseTip answers the trunk tip to take in before retirement, if one is required.
func StaleBaseTip(ctx context.Context, candidate Candidate, ops StaleBaseOps) (string, error) {
	if candidate.LandingKind == "early" || candidate.RebasedFromHead != "" || !ops.UsesTrunkSquash(candidate) {
		return "", nil
	}
	bodyRef, required, err := ops.BlockRef(ctx, candidate)
	if err != nil || !required {
		return "", err
	}
	docs, err := item.ReadSyncDocuments(candidate.Worktree)
	if err != nil {
		return "", drainmodel.Externalf("reading candidate documents for retirement: %v", err)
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
	tip, err := ops.RevParseTrunk(ctx)
	if err != nil {
		return "", err
	}
	if atTip, err := ops.BlockAtCommit(ctx, tip, file, candidate.ItemID); err != nil || !atTip {
		return "", err
	}
	if atBase, err := ops.BlockAtCommit(ctx, candidate.BaseSHA, file, candidate.ItemID); err != nil || atBase {
		return "", err
	}
	if !ops.IsTrunkAncestor(ctx, candidate.BaseSHA, tip) ||
		ops.IsLaneAncestor(ctx, candidate, candidate.HeadSHA, tip) ||
		ops.IsLaneAncestor(ctx, candidate, tip, candidate.HeadSHA) {
		return "", ctx.Err()
	}
	return tip, nil
}

// TakeInOps supplies Loop-bound effects used by TakeInTrunk.
type TakeInOps struct {
	Restore        func(context.Context, Candidate, string) error
	RecordBinding  func(context.Context, Candidate) error
	WithLaneLock   func(context.Context, Candidate, func() error) error
	Recover        func(context.Context, Candidate) (Candidate, error)
	RecordMirrored func(context.Context, Candidate) error
	Report         func(string, ...any)
}

// TakeInTrunk merges tip into the candidate without rebasing it and returns the moved base.
func TakeInTrunk(ctx context.Context, candidate Candidate, tip string, ops TakeInOps) (Candidate, error) {
	worker := candidate.HeadSHA
	if err := ops.Restore(ctx, candidate, worker); err != nil {
		return candidate, err
	}
	intent := candidate
	intent.TakeInHeadSHA, intent.TakeInTipSHA = worker, tip
	if err := ops.RecordBinding(ctx, intent); err != nil {
		return candidate, err
	}
	var merged earlycut.MergeResult
	if err := ops.WithLaneLock(ctx, candidate, func() error {
		var err error
		merged, err = earlycut.TakeInMerge(ctx, candidate.Worktree, tip, []string{worker})
		return err
	}); err != nil {
		if ctx.Err() != nil {
			return candidate, ctx.Err()
		}
		return candidate, drainmodel.Externalf("taking trunk %s into %s: %v", boundary.ShortSHA(tip), candidate.ItemID, err)
	}
	if merged.Outcome == earlycut.OutcomeConflict {
		conflict := &Conflict{ItemID: candidate.ItemID, Tip: tip}
		for _, p := range append(merged.ConflictPaths, merged.MirrorPaths...) {
			conflict.Reports = append(conflict.Reports, "CONFLICT (content): Merge conflict in "+p)
		}
		if err := ops.RecordBinding(ctx, candidate); err != nil {
			return candidate, err
		}
		return candidate, conflict
	}
	taken, err := ops.Recover(ctx, intent)
	if err != nil {
		return candidate, err
	}
	if taken.BaseSHA != tip {
		return candidate, drainmodel.Externalf("taking trunk %s into %s left the lane on its worker head", boundary.ShortSHA(tip), candidate.ItemID)
	}
	if err := ops.RecordMirrored(ctx, taken); err != nil {
		return candidate, err
	}
	ops.Report("loop: took trunk %s into %s before retirement: its document block landed after base %s\n",
		boundary.ShortSHA(tip), candidate.ItemID, boundary.ShortSHA(candidate.BaseSHA))
	return taken, nil
}

// Recover reads a lane against a recorded take-in intent.
func Recover(candidate Candidate, head string, parents []string) (Candidate, error) {
	if head == candidate.TakeInHeadSHA {
		candidate.ClearTakeIn()
		return candidate, nil
	}
	if len(parents) != 3 || parents[1] != candidate.TakeInHeadSHA || parents[2] != candidate.TakeInTipSHA {
		return candidate, drainmodel.Externalf("candidate %s HEAD %s is not the recorded take-in of trunk %s into %s",
			candidate.ItemID, boundary.ShortSHA(head), boundary.ShortSHA(candidate.TakeInTipSHA), boundary.ShortSHA(candidate.TakeInHeadSHA))
	}
	candidate.BaseSHA, candidate.HeadSHA = candidate.TakeInTipSHA, head
	candidate.RebasedFromHead = candidate.TakeInHeadSHA
	return candidate, nil
}
