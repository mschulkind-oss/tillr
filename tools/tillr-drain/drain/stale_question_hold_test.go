package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/vantage"

	"github.com/mschulkind-oss/tillr-drain/internal/bgactors"
)

// questionIndexJSON is the index a vantage tool prints for one design document with the
// given questions, in the shape the planner reads.
func questionIndexJSON(t *testing.T, state string) []byte {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"tool": "vantage-check", "toolVersion": "0.11.0", "version": 3,
		"index": map[string]any{"refused": false, "documents": []map[string]any{{
			"path":      "docs/design/open.md",
			"questions": []map[string]any{{"id": "OQ-1", "state": state, "title": "OQ-1: which way?", "line": 12}},
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// questionIndexCommand is an index command that prints raw, so a pass reads the tree at its
// own tip through the same command the loop runs.
func questionIndexCommand(t *testing.T, raw []byte) []string {
	t.Helper()
	script := filepath.Join(t.TempDir(), "index.sh")
	body := "#!/bin/sh\ncat <<'EOF'\n" + string(raw) + "\nEOF\n"
	if err := writeForkSafe(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return []string{script}
}

// openQuestionWaitFixture gives item-a a design document that carries OQ-1 and a recorded
// explicit wait on it, the shape a landed owner question takes in the store.
func openQuestionWaitFixture(t *testing.T, others ...string) (refusalLoopFixture, *Loop) {
	t.Helper()
	f, l := passFixture(t, append([]string{"item-a"}, others...)...)
	if err := os.MkdirAll(filepath.Join(f.root, "docs/design"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.root, "docs/design/open.md"), []byte("# Open\n\n## Open questions\n\nWhich way?\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d, err := definition.GitLean()
	if err != nil {
		t.Fatal(err)
	}
	d.Prerequisites = []string{definition.PrerequisiteDesignDocument, definition.PrerequisiteDesignQuestions}
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(context.Background(), f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := definition.Set(context.Background(), s, raw); err != nil {
		t.Fatal(err)
	}
	s.Close()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET design_doc = 'docs/design/open.md', state = 'in-queue' WHERE item_id = 'item-a'`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO item_question_waits(item_id, ref_key, doc_path, question_id, heading_slug, quoted_question, section_sha256, source) VALUES('item-a', 'docs/design/open.md#OQ-1', 'docs/design/open.md', 'OQ-1', '', '', '', 'plan')`)
		return err
	})
	return f, l
}

// A pass at a newer trunk commit than the index it has in memory must not dispatch an item
// whose recorded wait is on a question open at that commit: the tip is read, the open question
// holds the item, and the older index that lacks it never answers.
func TestPassHoldsWaitingItemOnQuestionLandedSinceOlderIndex(t *testing.T) {
	_, l := openQuestionWaitFixture(t)
	// The older index, read at old-tip, has the question settled: it would dispatch.
	older := vantage.Preloaded(l.cfg.Root, vantage.ParseIndex(questionIndexJSON(t, "answered"), "vantage-check"))
	l.actors.SetLastGoodIndex(bgactors.IndexSnapshot{Questions: older, TrunkSHA: "old-tip", ReadAt: l.cfg.Now()})
	l.cfg.QuestionsCmd = questionIndexCommand(t, questionIndexJSON(t, "open"))
	l.mu.Lock()
	l.syncedSHA = "new-tip"
	l.mu.Unlock()
	l.resetPassQuestions(context.Background())

	got := decisionFor(t, l, "item-a").decision
	if got.Action != ActionHold || got.Reason != ReasonQuestionOpen || got.QuestionID != "OQ-1" {
		t.Fatalf("the pass at new-tip decides %q / %q / %q, want hold / %s / OQ-1", got.Action, got.Reason, got.QuestionID, ReasonQuestionOpen)
	}
}

// While the refresh at the pass's own tip has not landed and the index command hangs, the
// waiting item is held on questions-unknown, never dispatched on the older index.
func TestPassHoldsWaitingItemWhileTipRefreshHangs(t *testing.T) {
	_, l := openQuestionWaitFixture(t)
	older := vantage.Preloaded(l.cfg.Root, vantage.ParseIndex(questionIndexJSON(t, "answered"), "vantage-check"))
	l.actors.SetLastGoodIndex(bgactors.IndexSnapshot{Questions: older, TrunkSHA: "old-tip", ReadAt: l.cfg.Now()})
	cmd, started := hangingIndexCommand(t)
	l.cfg.QuestionsCmd = cmd
	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		waitForCondition(t, "the refresh to end", func() bool { _, running := l.actors.IndexRefreshSince(); return !running })
	}()
	l.mu.Lock()
	l.syncedSHA = "new-tip"
	l.mu.Unlock()
	l.resetPassQuestions(ctx)
	l.startIndexRefresh(ctx, "new-tip")
	waitForCondition(t, "the index command to start", func() bool { _, err := os.Stat(started); return err == nil })

	got := decisionFor(t, l, "item-a").decision
	if got.Action != ActionHold || got.Reason != ReasonQuestionsUnknown {
		t.Fatalf("the hung pass decides %q / %q, want hold / %s", got.Action, got.Reason, ReasonQuestionsUnknown)
	}
}
