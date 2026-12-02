package item_test

import (
	"context"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr/store"
)

func TestContractItemBuilder(t *testing.T) {
	ctx := context.Background()
	s, err := store.InitFixture(ctx, filepath.Join(scratch(t), "builder.sqlite3"))
	if err != nil {
		t.Fatalf("InitFixture: %v", err)
	}
	defer s.Close()

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return item.SeedItems(tx,
			item.SeedItem{
				ItemID:       "item-ready",
				Title:        "Ready item",
				State:        itemmeta.StateInQueue,
				Rank:         "a",
				Seat:         item.SeatBuild,
				AllowedPaths: []string{"tools/a/"},
				Express:      true,
				Criteria: []item.SeedCriterion{
					{CriterionID: "c1", Text: "passes", State: "pending", ClaimClass: item.ClaimVerification},
				},
				UpdatedAt: 1000,
			},
			item.SeedItem{
				ItemID:          "item-blocked",
				Title:           "Blocked item",
				State:           itemmeta.StateBlocked,
				WaitingOn:       &item.WaitingOn{Waiter: "item:item-ready", Reason: "waiting on ready", Source: "state"},
				UnderlyingState: itemmeta.StateInQueue,
				BlockedBy:       []string{"item-ready"},
				UpdatedAt:       2000,
			},
			item.SeedItem{
				ItemID:    "item-after",
				Title:     "After item",
				State:     itemmeta.StateInQueue,
				After:     []string{"item-ready"},
				UpdatedAt: 3000,
			},
		)
	}); err != nil {
		t.Fatalf("SeedItems: %v", err)
	}

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		w, underlying, err := item.ReadWaitingOn(r, "item-blocked")
		if err != nil {
			return err
		}
		if w == nil || w.Waiter != "item:item-ready" || w.Reason != "waiting on ready" || w.Source != "state" || underlying != itemmeta.StateInQueue {
			t.Fatalf("ReadWaitingOn = (%+v, %q), want item:item-ready/state/in-queue", w, underlying)
		}

		allBlocked, err := itemmeta.ReadBlockedWaitingOn(r)
		if err != nil {
			return err
		}
		if len(allBlocked) != 1 || allBlocked["item-blocked"].Waiter != "item:item-ready" {
			t.Fatalf("ReadBlockedWaitingOn = %+v", allBlocked)
		}

		batch, err := itemmeta.ReadBlockedWaitingOnForItems(r, []string{"item-blocked", "item-ready"})
		if err != nil {
			return err
		}
		if len(batch) != 1 || batch["item-blocked"].Reason != "waiting on ready" {
			t.Fatalf("ReadBlockedWaitingOnForItems = %+v", batch)
		}

		var count int
		if err := r.QueryRow(`SELECT COUNT(*) FROM item_edges WHERE item_id='item-after' AND blocked_by='item-ready' AND kind=?`, item.EdgeKindAfter).Scan(&count); err != nil {
			return err
		}
		if count != 1 {
			t.Fatalf("after edge count = %d, want 1", count)
		}
		return nil
	}); err != nil {
		t.Fatalf("ReadTx: %v", err)
	}
}

func TestContractWaitingOnFields(t *testing.T) {
	rt := reflect.TypeOf(item.WaitingOn{})
	var got []string
	for i := 0; i < rt.NumField(); i++ {
		tag := strings.Split(rt.Field(i).Tag.Get("json"), ",")[0]
		if tag != "" && tag != "-" {
			got = append(got, tag)
		}
	}
	sort.Strings(got)
	want := []string{"reason", "source", "waiter"}
	if !slices.Equal(got, want) {
		t.Fatalf("WaitingOn JSON fields = %v, want %v (update contract/records/stored-wait.json and consumers if a field was added)", got, want)
	}
}
