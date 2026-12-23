package drain

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/vantage"

	"github.com/mschulkind-oss/tillr-drain/internal/bgactors"
)

// An index read at an older trunk commit must not answer a pass planning at a newer one:
// the question that landed since is absent from it, so the pass would dispatch work the
// open question holds. The pass source refuses instead, until a refresh at that commit.
func TestPassNeverAnswersFromAnOlderTipIndex(t *testing.T) {
	_, l := passFixture(t, "item-a")
	older := vantage.Preloaded(l.cfg.Root, vantage.IndexError(errors.New("older index")))
	l.actors.SetLastGoodIndex(bgactors.IndexSnapshot{Questions: older, TrunkSHA: "old-tip", ReadAt: l.cfg.Now()})

	if got := l.lastGoodAtTip("new-tip")(); got != nil {
		t.Fatalf("a pass at new-tip answered from the index read at old-tip: %p", got)
	}
	if got := l.lastGoodAtTip("")(); got != nil {
		t.Fatal("a pass with no synced trunk answered from a stale index")
	}
	if got := l.lastGoodAtTip("old-tip")(); got != older {
		t.Fatal("a pass at the tip the index was read at must still use it")
	}
}

// A recorded question wait on an item with no design document still needs the index: the
// pre-pass refresh must start one at the synced trunk commit. Without that, a newly landed
// open question is never read and the waiting item dispatches on an older answer.
func TestRecordedWaitsStartAnIndexRefreshAtTheSyncedTip(t *testing.T) {
	f, l := passFixture(t, "request-a")
	cmd, started := hangingIndexCommand(t)
	l.cfg.QuestionsCmd = cmd
	l.cfg.Store = f.storePath
	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		waitForCondition(t, "the refresh to end", func() bool { _, running := l.actors.IndexRefreshSince(); return !running })
	}()

	d, err := definition.GitLean()
	if err != nil {
		t.Fatal(err)
	}
	d.Prerequisites = []string{definition.PrerequisiteDesignDocument, definition.PrerequisiteDesignQuestions}
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(ctx, f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := definition.Set(ctx, s, raw); err != nil {
		t.Fatal(err)
	}
	s.Close()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO item_question_waits(item_id, ref_key, doc_path, question_id, heading_slug, quoted_question, section_sha256, source) VALUES('request-a', 'docs/d.md#OQ-1', 'docs/d.md', 'OQ-1', '', '', '', 'plan')`)
		return err
	})

	// An older index exists, read at a trunk commit before the synced tip.
	older := vantage.Preloaded(l.cfg.Root, vantage.IndexError(errors.New("older index")))
	l.actors.SetLastGoodIndex(bgactors.IndexSnapshot{Questions: older, TrunkSHA: "old-tip", ReadAt: l.cfg.Now()})
	l.actors.Active.Store(true)
	l.mu.Lock()
	l.syncedSHA = "new-tip"
	l.mu.Unlock()

	if _, err := l.refreshSyncPlannerCaches(ctx); err != nil {
		t.Fatal(err)
	}
	waitForCondition(t, "the index command to start for the recorded wait", func() bool { _, err := os.Stat(started); return err == nil })
}
