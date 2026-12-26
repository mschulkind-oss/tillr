package item_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

const syncDesignTopicID = "item-design-design-topic"

// syncDesignTopicDocs returns the roadmap and one design document at the given stage.
func syncDesignTopicDocs(stage string) []item.SyncDocument {
	return []item.SyncDocument{
		doc("docs/roadmap.md", "# Roadmap\n- [Topic](design/topic.md)\n"),
		doc("docs/design/topic.md", "---\ntitle: Topic\nstage: "+stage+"\n---\n# Topic\n"),
	}
}

// syncDesignTopicAt syncs the topic at one stage and returns its docs for the next sync.
func syncDesignTopicAt(t *testing.T, s *store.Store, stage string, at time.Time) {
	t.Helper()
	idx := indexForStages(
		map[string]string{"DESIGN": "open", "DECIDED": "ready", "BUILT": "built"},
		map[string]string{"docs/design/topic.md": stage},
	)
	syncWithIndex(t, s, idx, at, syncDesignTopicDocs(stage)...)
}

// editOpenItemCriterion changes the one non-standard criterion of an open item through the
// same audited edit the tillr-item edit face runs (--criterion replaces non-standard criteria).
func editOpenItemCriterion(t *testing.T, s *store.Store, id, text string, at time.Time) {
	t.Helper()
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.EditItem(context.Background(), tx, item.EditItemInput{
			ItemID:   id,
			By:       "operator",
			Reason:   "correct the generated criterion",
			At:       at,
			Criteria: &[]string{text},
		})
		return err
	}); err != nil {
		t.Fatalf("edit criterion of %s: %v", id, err)
	}
}

func syncDesignC1Text(t *testing.T, s *store.Store, id string) string {
	t.Helper()
	return column(t, s, `SELECT text FROM item_criteria WHERE item_id=? AND criterion_id='c1'`, id)
}

// A criterion edited on an open sync-design item keeps its edited text through a later sync
// that changes the item's seat. The seat change is the path that used to put the generated
// text back, including when the edited text itself reads like a generated criterion.
func TestEditedSyncDesignCriterionSurvivesSeatChange(t *testing.T) {
	for _, edited := range []string{
		"Ship the topic behind its flag",
		"Verify the topic is shipped",
	} {
		t.Run(edited, func(t *testing.T) {
			s := syncStore(t)
			syncDesignTopicAt(t, s, "DESIGN", syncAt)
			if got := column(t, s, `SELECT seat FROM items WHERE item_id=?`, syncDesignTopicID); got != "design" {
				t.Fatalf("seat = %q, want design before the edit", got)
			}
			editOpenItemCriterion(t, s, syncDesignTopicID, edited, syncAt.Add(time.Minute))

			// DECIDED changes the seat from design to plan.
			syncDesignTopicAt(t, s, "DECIDED", syncAt.Add(2*time.Minute))
			if got := column(t, s, `SELECT seat FROM items WHERE item_id=?`, syncDesignTopicID); got != "plan" {
				t.Fatalf("seat = %q, want plan after the stage change", got)
			}
			if got := syncDesignC1Text(t, s, syncDesignTopicID); got != edited {
				t.Fatalf("c1 = %q after seat-changing sync, want the edited %q kept", got, edited)
			}
		})
	}
}

// An edited criterion stays through a sync that reopens the item after an operator-visible
// close by sync, the path that refreshes criteria of finished design items.
func TestEditedSyncDesignCriterionSurvivesReopen(t *testing.T) {
	s := syncStore(t)
	syncDesignTopicAt(t, s, "DESIGN", syncAt)
	const edited = "Verify the topic is shipped"
	editOpenItemCriterion(t, s, syncDesignTopicID, edited, syncAt.Add(time.Minute))
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.Close(context.Background(), tx, syncDesignTopicID, "design no longer routed by mirrored roadmap", "tillr-item/sync", syncAt.Add(2*time.Minute))
		return err
	}); err != nil {
		t.Fatalf("close: %v", err)
	}

	syncDesignTopicAt(t, s, "DESIGN", syncAt.Add(3*time.Minute))
	if got := column(t, s, `SELECT state FROM items WHERE item_id=?`, syncDesignTopicID); got == "closed" {
		t.Fatalf("state = %q, want the item reopened by sync", got)
	}
	if got := syncDesignC1Text(t, s, syncDesignTopicID); got != edited {
		t.Fatalf("c1 = %q after reopen, want the edited %q kept", got, edited)
	}
}

// The edit is recorded in the item's edit history with the old generated text and the new text.
func TestEditedSyncDesignCriterionIsInEditHistory(t *testing.T) {
	s := syncStore(t)
	syncDesignTopicAt(t, s, "DESIGN", syncAt)
	oldText := syncDesignC1Text(t, s, syncDesignTopicID)
	const newText = "Ship the topic behind its flag"
	editOpenItemCriterion(t, s, syncDesignTopicID, newText, syncAt.Add(time.Minute))

	var history []item.EditHistoryEntry
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var err error
		history, err = item.EditHistory(r, syncDesignTopicID)
		return err
	}); err != nil {
		t.Fatalf("edit history: %v", err)
	}
	if len(history) != 1 {
		t.Fatalf("edit history has %d entries, want 1", len(history))
	}
	if got := history[0].Before.Criteria; len(got) != 1 || got[0].Text != oldText {
		t.Fatalf("before criteria = %+v, want the generated %q", got, oldText)
	}
	if got := history[0].After.Criteria; len(got) != 1 || got[0].Text != newText {
		t.Fatalf("after criteria = %+v, want %q", got, newText)
	}
}

// Sync still refreshes the generated criterion of a sync-design item nobody edited.
func TestUneditedSyncDesignCriterionStillRefreshesOnSeatChange(t *testing.T) {
	s := syncStore(t)
	syncDesignTopicAt(t, s, "DESIGN", syncAt)
	syncDesignTopicAt(t, s, "DECIDED", syncAt.Add(time.Minute))
	if got := syncDesignC1Text(t, s, syncDesignTopicID); !strings.HasPrefix(got, "Author the companion ") {
		t.Fatalf("c1 = %q after seat change, want the generated plan criterion", got)
	}
}

// Each not-a-request refusal on a sync-design item names the criterion edit route, and the
// refusal for an item declared by a document block keeps its existing wording.
func TestNotARequestRefusalsOnSyncDesignNameTheCriterionEditRoute(t *testing.T) {
	s := syncStore(t)
	syncDesignTopicAt(t, s, "DESIGN", syncAt)
	const route = "tillr-item edit --item " + syncDesignTopicID + " --criterion"

	_, err := call(t, s, item.RewriteCallInput{ItemID: syncDesignTopicID, Caller: "operator", Flaws: []string{"F1"}, Evidence: "x", At: triageAt})
	wantRule(t, err, "not-a-request")
	if err == nil || !strings.Contains(err.Error(), route) {
		t.Fatalf("amendment refusal = %v, want it to name %q", err, route)
	}

	newWords := "New words"
	err = s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.EditItem(context.Background(), tx, item.EditItemInput{
			ItemID: syncDesignTopicID, By: "operator", At: syncAt.Add(time.Minute),
			RequestWords: &newWords,
		})
		return err
	})
	wantRule(t, err, "not-a-request")
	if err == nil || !strings.Contains(err.Error(), route) {
		t.Fatalf("edit refusal = %v, want it to name %q", err, route)
	}

	if err := write(t, s, func(ctx context.Context, tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, updated_at) VALUES ('item-doc', 'Doc item', 'in-queue', 1000)`); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_, err = call(t, s, item.RewriteCallInput{ItemID: "item-doc", Caller: "operator", Flaws: []string{"F1"}, Evidence: "x", At: triageAt})
	wantRule(t, err, "not-a-request")
	if err == nil || strings.Contains(err.Error(), "tillr-item edit") || !strings.Contains(err.Error(), "keeps its existing path") {
		t.Fatalf("block-declared refusal = %v, want the unchanged wording with no edit route", err)
	}
}
