package item_test

import (
	"context"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// A dependent waiting on an alias that resolved elsewhere through `item:<bottom>` is released
// when the bottom item is proven resolved-elsewhere, and stays held while the bottom is unproven.
func TestResolvedElsewhereAliasChainReleasesWaiter(t *testing.T) {
	for _, tc := range []struct {
		name          string
		storedVia     string
		bottomVia     string
		wantDependent string
	}{
		{name: "proven bottom releases the alias waiter", bottomVia: "commit:" + eocSHA, wantDependent: "in-queue"},
		{name: "unproven bottom holds the alias waiter", bottomVia: "item:item-open", wantDependent: "blocked"},
		{name: "stored whitespace after item: still releases the alias waiter", storedVia: "item: item-bottom", bottomVia: "commit:" + eocSHA, wantDependent: "in-queue"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := syncStore(t)
			defer s.Close()
			runSync(t, s, "", doc("docs/api.md", proseBlock))
			ctx := context.Background()
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				for _, id := range []string{"item-alias", "item-bottom", "item-open"} {
					if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at,seat) VALUES(?,?,'in-queue',?,'build')`,
						id, id, syncAt.UnixMilli()); err != nil {
						return err
					}
				}
				_, err := item.SetState(ctx, tx, "item-read-api", "blocked", syncAt, item.WaitingOn{
					Waiter: "item:item-alias",
					Reason: "needs the alias",
				})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				_, err := item.SetStateWithReceipt(ctx, tx, "item-alias", "resolved-elsewhere", syncAt, item.MoveReceipt{
					Reason: "resolved via bottom", By: "tillr-drain/origin-reconcile", ResolvesVia: "item:item-bottom",
				})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if tc.storedVia != "" {
				// The receipt validator refuses a spaced pointer, so a row carrying one is written
				// past it; alias discovery must read it the way the proof checker does.
				if err := s.WriteTx(ctx, func(tx *store.Tx) error {
					_, err := tx.Exec(`UPDATE items SET resolves_via=? WHERE item_id='item-alias'`, tc.storedVia)
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			if got := column(t, s, `SELECT state FROM items WHERE item_id='item-read-api'`); got != "blocked" {
				t.Fatalf("dependent before bottom resolves = %q, want blocked", got)
			}
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				_, err := item.SetStateWithReceipt(ctx, tx, "item-bottom", "resolved-elsewhere", syncAt.Add(time.Minute), item.MoveReceipt{
					Reason: "landed externally", By: "tillr-drain/origin-reconcile", ResolvesVia: tc.bottomVia,
				})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if got := column(t, s, `SELECT state FROM items WHERE item_id='item-read-api'`); got != tc.wantDependent {
				t.Fatalf("dependent state = %q, want %q", got, tc.wantDependent)
			}
		})
	}
}
