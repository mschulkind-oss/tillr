package drain

import (
	"context"
	"os"
	"path/filepath"

	"github.com/mschulkind-oss/tillr-drain/internal/designsettle"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
)

type (
	commentOutcome      = designsettle.CommentOutcome
	commentReplySummary = designsettle.CommentReplySummary
	needsHelpSpec       = designsettle.NeedsHelpSpec
)

func (l *Loop) validateDesignZeroOQStage(ctx context.Context, c Candidate) (string, error) {
	return designsettle.ValidateZeroOQStage(ctx, c.ItemID, c.Seat, c.Worktree, c.BaseSHA, c.HeadSHA, l.cfg.QuestionsCmd, nil, l.git)
}

func (l *Loop) validateCompanionPlans(ctx context.Context, c Candidate, trunkTip string) (string, error) {
	return designsettle.ValidateCompanionPlans(ctx, c.Worktree, c.BaseSHA, c.HeadSHA, trunkTip, l.cfg.Store, l.git)
}

func (l *Loop) validateCommentSettlement(ctx context.Context, rootDir, docPath, headSHA string, replies []commentReplySummary, durableDir string) (commentOutcome, string, error) {
	return designsettle.ValidateCommentSettlement(ctx, rootDir, docPath, headSHA, replies, durableDir, l.cfg.QuestionsCmd, nil, l.git)
}

func needsHelpItemID(docPath, questionID, kind string) string {
	return designsettle.NeedsHelpItemID(docPath, questionID, kind)
}

func designItemIDForDoc(docPath string) string {
	return designsettle.DesignItemID(docPath)
}

func (l *Loop) stampOrClearDesignAuditCandidate(ctx context.Context, c Candidate) (string, bool, error) {
	if item.IsCommentItem(c.ItemID) && c.LaneID != "" && c.RunID != "" {
		if _, err := os.Stat(filepath.Join(run.DurableDir(l.laneDirPath(c.LaneID), c.RunID), "needs_help.json")); err == nil {
			return c.HeadSHA, false, nil
		}
	}
	return designsettle.SettleDesignAuditCandidate(ctx, designsettle.DesignAuditCandidateInput{
		ItemID: c.ItemID, Seat: c.Seat, Worktree: c.Worktree, BaseSHA: c.BaseSHA, HeadSHA: c.HeadSHA, Git: l.git,
	})
}
