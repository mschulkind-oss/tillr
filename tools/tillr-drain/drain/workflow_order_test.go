package drain

import (
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func TestWorkflowOrderOpenOwnerQuestionWinsOverUnreadNodeAnswer(t *testing.T) {
	t.Run("published owner question", func(t *testing.T) {
		f, l, _ := legacyUnreadReader(t)
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`UPDATE node_runs SET outcome='failed' WHERE item_id='item-a' AND node_id='scout2'`); err != nil {
				return err
			}
			return item.RecordConflict(tx, item.Conflict{
				ConflictID:    "conflict-owner-question",
				ItemID:        "item-a",
				RunID:         "run-item-a-a1-n2",
				Text:          "Which delivery mode should the owner choose?",
				Status:        "question",
				WaitingOn:     "owner",
				QuestionRef:   "docs/design/delivery.md#OQ-1",
				QuestionHead:  "question-head",
				QuestionRunID: "question-run",
			}, l.cfg.Now())
		})

		got := decisionFor(t, l, "item-a").decision
		if got.Action != ActionHold || got.Reason != ReasonQuestionOpen {
			t.Fatalf("decision = %s %q, want hold %q", got.Action, got.Reason, ReasonQuestionOpen)
		}
		if got.QuestionID != "OQ-1" || got.Seat != "owner" {
			t.Fatalf("decision does not name the question and owner: %+v", got)
		}
		if strings.HasPrefix(got.Reason, ReasonNodeAnswerUnread) {
			t.Fatalf("open owner question was misclassified as unread node answer: %+v", got)
		}
	})

	t.Run("unread node answer", func(t *testing.T) {
		f, _, _ := legacyUnreadReader(t)
		var hold string
		fixtureRead(t, f, func(r *store.Reader) error {
			var err error
			hold, err = commandNodeHold(r, "item-a")
			return err
		})
		if hold != ReasonNodeAnswerUnread+": scout2" {
			t.Fatalf("commandNodeHold = %q, want %q", hold, ReasonNodeAnswerUnread+": scout2")
		}
	})
}
