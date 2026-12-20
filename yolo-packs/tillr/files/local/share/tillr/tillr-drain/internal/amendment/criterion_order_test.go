package amendment

import (
	"context"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// TestCriterionReplacementsForItemOrdersNaturally checks that replacements for c1, c2, c10 and
// c16 come back in numeric order, not lexical order (where c10 would sort before c2).
func TestCriterionReplacementsForItemOrdersNaturally(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _, itemID := openObstacleTestStore(t)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS request_criterion_replacements (
			amendment_id TEXT NOT NULL, item_id TEXT NOT NULL, criterion_id TEXT NOT NULL, action TEXT NOT NULL,
			old_text TEXT NOT NULL, new_text TEXT NOT NULL DEFAULT '', followup_id TEXT NOT NULL DEFAULT '', reason TEXT NOT NULL,
			PRIMARY KEY(amendment_id, criterion_id))`); err != nil {
			return err
		}
		for _, id := range []string{"c16", "c10", "c2", "c1"} {
			if _, err := tx.Exec(`INSERT INTO request_criterion_replacements(amendment_id, item_id, criterion_id, action, old_text, new_text, reason)
				VALUES ('amend-order', ?, ?, 'replace', 'old', 'new', 'F')`, itemID, id); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	var got []string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		reps, err := CriterionReplacementsForItem(r, itemID)
		if err != nil {
			return err
		}
		for _, c := range reps["amend-order"] {
			got = append(got, c.CriterionID)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	want := []string{"c1", "c2", "c10", "c16"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("CriterionReplacementsForItem order = %v, want %v", got, want)
	}
}

// TestAnswerTextOrdersCriteriaNaturally checks that the criteria listed in an amendment answer
// follow natural c<N> order: c1, c2, c10, c16.
func TestAnswerTextOrdersCriteriaNaturally(t *testing.T) {
	t.Parallel()
	am := item.Amendment{
		AmendmentID: "amend-text",
		Seq:         1,
		Statement: item.AmendmentStatement{
			Criteria: map[string]item.AmendmentCriterion{
				"c16": {Action: item.AmendActionReplace, NewText: "sixteen"},
				"c10": {Action: item.AmendActionReplace, NewText: "ten"},
				"c2":  {Action: item.AmendActionReplace, NewText: "two"},
				"c1":  {Action: item.AmendActionReplace, NewText: "one"},
			},
		},
	}
	text := AnswerText(am)
	idx := []int{}
	for _, id := range []string{"- c1 ", "- c2 ", "- c10 ", "- c16 "} {
		i := strings.Index(text, id)
		if i < 0 {
			t.Fatalf("answer text missing %q:\n%s", id, text)
		}
		idx = append(idx, i)
	}
	for i := 1; i < len(idx); i++ {
		if idx[i] <= idx[i-1] {
			t.Fatalf("criteria out of natural order in answer text:\n%s", text)
		}
	}
}
