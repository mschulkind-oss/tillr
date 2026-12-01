package drain

import (
	"context"

	"github.com/mschulkind-oss/tillr-drain/internal/designsettle"
)

func (l *Loop) validateDesignZeroOQStage(ctx context.Context, c Candidate) (string, error) {
	return designsettle.ValidateZeroOQStage(ctx, c.ItemID, c.Seat, c.Worktree, c.BaseSHA, c.HeadSHA, l.cfg.QuestionsCmd, nil, l.git)
}

func (l *Loop) validateCompanionPlans(ctx context.Context, c Candidate) (string, error) {
	return designsettle.ValidateCompanionPlans(ctx, c.Worktree, c.BaseSHA, c.HeadSHA, l.git)
}
