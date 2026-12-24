package splitclosing

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func TestSupersededEvidenceRefusesOwnParts(t *testing.T) {
	ctx := t.Context()
	s, err := store.InitFixture(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const readable = "item-part-build-cache"
	legacy := item.SplitPartID("parent", "old")
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := item.SeedItems(tx,
			item.SeedItem{ItemID: "parent", Title: "Parent", State: "blocked", WaitingOn: &item.WaitingOn{Source: item.SplitWaitSource}},
			item.SeedItem{ItemID: readable, Title: "Build cache", State: "landed"},
			item.SeedItem{ItemID: legacy, Title: "Old part", State: "landed"},
			item.SeedItem{ItemID: "outside", Title: "Outside", State: "landed"},
		); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO item_criteria(item_id, criterion_id, text, state, claim_class) VALUES ('parent', 'c1', 'It works', 'open', 'behavior')`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO item_splits VALUES ('parent', '{"parts":[{"label":"new","item_id":"item-part-build-cache","required":true},{"label":"old","required":true}]}')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	st := State{Finding: &FindingPayload{Findings: []FindingEntry{{CriterionID: "c1", Reason: "gap"}}}}
	sup := &supersededOutcomeOutput{Outcome: "superseded", SupersededCriteria: []string{"c1"}}
	for id, refused := range map[string]bool{readable: true, legacy: true, "outside": false} {
		err := s.ReadTx(ctx, func(r *store.Reader) error {
			_, err := validateSupersededStore(r, "parent", st, sup, []string{"item:" + id})
			return err
		})
		if refused && (err == nil || !strings.Contains(err.Error(), "one of its own parts")) {
			t.Errorf("evidence item:%s: err = %v, want own-part refusal", id, err)
		}
		if !refused && err != nil {
			t.Errorf("evidence item:%s: %v", id, err)
		}
	}
}
