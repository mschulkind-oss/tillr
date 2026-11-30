package drain

import (
	"context"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/triage"
)

// generatedBlockKey is the obstacle a blocked report stands for: the trunk tip it was
// reported against and the obstacle kind it named ("none" for prose). A changed trunk is
// a changed obstacle, so a repair blocked again after the trunk moved is not a repeat.
// An unreadable trunk keys nothing, and so repeats nothing.
func (l *Loop) generatedBlockKey(ctx context.Context, o Obstacle) string {
	tip, err := l.git(ctx, l.cfg.Root, "rev-parse", l.trunkRef()+"^{commit}")
	tip = strings.TrimSpace(tip)
	if err != nil {
		return ""
	}
	return triage.GeneratedBlockKey(tip, o)
}

// generatedBlockRepeat records this run's blocked ending and answers the earlier run of
// the same item whose ending it repeats, or "" when none does.
func (l *Loop) generatedBlockRepeat(ctx context.Context, itemID, runID string, o Obstacle) (string, string, error) {
	tip, err := l.git(ctx, l.cfg.Root, "rev-parse", l.trunkRef()+"^{commit}")
	tip = strings.TrimSpace(tip)
	if err != nil {
		return "", "", nil
	}
	return triage.GeneratedBlockRepeat(ctx, l.cfg.Store, tip, itemID, runID, o, l.cfg.Now())
}
