package drain

import (
	"context"

	"github.com/mschulkind-oss/tillr-drain/internal/nodeanswer"
	"github.com/mschulkind-oss/tillr/store"
)

const nodeAnswerConsumedKind = nodeanswer.ConsumedKind

func (l *Loop) consumeUnreadNodeAnswers(ctx context.Context, s *store.Store) (int, error) {
	rules := nodeanswer.Rules{Finished: itemFinished, Hold: unreadAnswerHold, AuthorizeRetry: l.authorizeNodeAnswerRetry}
	return nodeanswer.ConsumeUnread(ctx, s, l.cfg.Now, rules, func(itemID string, err error) {
		l.reportf("loop: consuming %s's recorded node answer failed; other items continue: %v\n", itemID, err)
	})
}

func (l *Loop) authorizeNodeAnswerRetry(ctx context.Context, tx *store.Tx, itemID, runID string) error {
	_, err := AuthorizeRetry(ctx, tx, RetryRequest{
		ItemID: itemID, RunID: runID, By: "drain:auto-node-answer",
		Why: "automatic consumption of a recorded node answer", At: l.cfg.Now(),
	})
	return err
}

func itemFinished(r *store.Reader, itemID string) (bool, error) {
	err := refuseTerminalItem(r, itemID, "consume node answer")
	if asItemTerminal(err) != nil {
		return true, nil
	}
	return false, err
}
