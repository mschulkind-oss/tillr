package item_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// A worker-obstacle wait is the only wait of an item that otherwise waits on nothing; the
// reader answers exactly that one reference (not a whole-document hold), and a later sync
// of the companion plan, which replaces only source = 'plan' rows, leaves it in place.
func TestWorkerObstacleWaitSurvivesSyncAndIsTheOnlyRef(t *testing.T) {
	s := syncStore(t)
	idx := companionIndex(map[string]string{"docs/design/foo.md": "DESIGN", "docs/design/foo-plan.md": "DECIDED"})
	docs := []item.SyncDocument{
		doc("docs/roadmap.md", companionRoadmap),
		doc("docs/design/foo.md", companionDesign),
		doc("docs/design/foo-plan.md", companionPlanDoc("DECIDED", companionTasks)),
	}
	syncWithIndex(t, s, idx, syncAt, docs...)

	at := syncAt.Add(time.Second)
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		return item.WriteWorkerObstacleWait(context.Background(), tx, "item-foo-t1", item.QuestionRef{
			Key: "docs/design/foo.md#OQ-F1", DocPath: "docs/design/foo.md", QuestionID: "OQ-F1",
		}, "needs the storage format", at)
	}); err != nil {
		t.Fatal(err)
	}
	if got := column(t, s, `SELECT source FROM item_question_waits WHERE item_id='item-foo-t1' AND ref_key='docs/design/foo.md#OQ-F1'`); got != "worker-obstacle" {
		t.Fatalf("source = %q", got)
	}

	changed := strings.Replace(companionTasks, "picks the storage format", "picks the on-disk format", 1)
	docs[2] = doc("docs/design/foo-plan.md", companionPlanDoc("DECIDED", changed))
	syncWithIndex(t, s, idx, syncAt.Add(time.Minute), docs...)

	var waits map[string]item.QuestionWaits
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var err error
		waits, err = item.ReadQuestionWaits(r)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	w, ok := waits["item-foo-t1"]
	if !ok || len(w.Refs) != 1 || w.Refs[0].Canonical() != "docs/design/foo.md#OQ-F1" || w.Refs[0].Reason != "needs the storage format" {
		t.Fatalf("t1 waits after sync = %+v present=%v", w, ok)
	}
	// Writing the same reference again is an update, not a second row.
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		return item.WriteWorkerObstacleWait(context.Background(), tx, "item-foo-t1", item.QuestionRef{
			Key: "docs/design/foo.md#OQ-F1", DocPath: "docs/design/foo.md", QuestionID: "OQ-F1",
		}, "still needs it", at.Add(time.Second))
	}); err != nil {
		t.Fatal(err)
	}
	if n := count(t, s, `SELECT count(*) FROM item_question_waits WHERE item_id='item-foo-t1' AND source='worker-obstacle'`); n != 1 {
		t.Fatalf("worker-obstacle rows = %d", n)
	}
}
