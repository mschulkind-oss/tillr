package lanepool

import (
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// TestItemAsOfOrdersCriteriaNaturallyLikeStoredFields files one item whose criteria arrive
// out of order, then checks ItemAsOf returns them in c<N> order (c1, c2, c10, c16) and hashes
// to the same ItemBlockHash as ReadStoredBlockFields, which orders by the same natural SQL.
func TestItemAsOfOrdersCriteriaNaturallyLikeStoredFields(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	const id = "item-asof-order"
	filed := []string{"c16", "c10", "c2", "c1"}
	type crit struct {
		ID   string `json:"criterion_id"`
		Text string `json:"text"`
	}
	var payloadCriteria []crit
	for _, c := range filed {
		payloadCriteria = append(payloadCriteria, crit{ID: c, Text: "text " + c})
	}
	payload, err := json.Marshal(map[string]any{"title": "Order", "body_ref": "", "criteria": payloadCriteria})
	if err != nil {
		t.Fatal(err)
	}
	objectID := id
	var seq int64
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, seat, express, updated_at) VALUES(?, 'Order', 'in-queue', 'build', 0, 1)`, id); err != nil {
			return err
		}
		for _, c := range filed {
			if _, err := tx.Exec(`INSERT INTO item_criteria(item_id, criterion_id, text, state) VALUES(?, ?, ?, '')`, id, c, "text "+c); err != nil {
				return err
			}
		}
		seq, err = tx.Append(event.Event{Kind: item.AddKind, ObjectType: "item", ObjectID: &objectID, Payload: payload})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	want := [][2]string{{"c1", "text c1"}, {"c2", "text c2"}, {"c10", "text c10"}, {"c16", "text c16"}}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		asOf, _, found, err := ItemAsOf(r, id, seq+1)
		if err != nil || !found {
			t.Fatalf("ItemAsOf found=%v err=%v", found, err)
		}
		if !reflect.DeepEqual(asOf.Criteria, want) {
			t.Fatalf("ItemAsOf criteria = %v, want %v", asOf.Criteria, want)
		}
		stored, err := runhistory.ReadStoredBlockFields(r, id)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(stored.Criteria, want) {
			t.Fatalf("ReadStoredBlockFields criteria = %v, want %v", stored.Criteria, want)
		}
		storedFields := runhistory.BlockFields{Title: stored.Title, BodyRef: stored.BodyRef, Criteria: stored.Criteria}
		hashAsOf, err := runhistory.ItemBlockHash(asOf, "")
		if err != nil {
			return err
		}
		hashStored, err := runhistory.ItemBlockHash(storedFields, "")
		if err != nil {
			return err
		}
		if hashAsOf != hashStored {
			t.Fatalf("ItemBlockHash parity broken: ItemAsOf=%s ReadStoredBlockFields=%s", hashAsOf, hashStored)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
