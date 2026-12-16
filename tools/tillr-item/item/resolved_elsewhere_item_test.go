package item_test

import (
	"context"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// TestResolvedElsewhereItemReleasesItemWaiterOnlyWhenChainFulfils resolves a blocker with
// `item:<target>` and checks whether its waiter is released. Targets and intermediate items are
// set directly, so each case states its chain exactly.
func TestResolvedElsewhereItemReleasesItemWaiterOnlyWhenChainFulfils(t *testing.T) {
	for _, tc := range []struct {
		name string
		// chain sets each named item's state and resolves_via before the blocker resolves.
		chain    map[string][2]string
		resolves string
		released bool
	}{
		{"landed target", map[string][2]string{"item-target": {"landed", ""}}, "item:item-target", true},
		{"commit-resolved target", map[string][2]string{"item-target": {"resolved-elsewhere", "commit:" + eocSHA}}, "item:item-target", true},
		{"transitive landed target", map[string][2]string{
			"item-mid":    {"resolved-elsewhere", "item:item-target"},
			"item-target": {"landed", ""},
		}, "item:item-mid", true},
		{"self cycle", map[string][2]string{"item-target": {"resolved-elsewhere", "item:item-target"}}, "item:item-target", false},
		{"two-item cycle", map[string][2]string{
			"item-mid":    {"resolved-elsewhere", "item:item-target"},
			"item-target": {"resolved-elsewhere", "item:item-mid"},
		}, "item:item-mid", false},
		{"in-queue target", map[string][2]string{"item-target": {"in-queue", ""}}, "item:item-target", false},
		{"closed target", map[string][2]string{"item-target": {"closed", ""}}, "item:item-target", false},
		{"doc-resolved target", map[string][2]string{"item-target": {"resolved-elsewhere", "doc:docs/api.md"}}, "item:item-target", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := syncStore(t)
			defer s.Close()
			runSync(t, s, "", doc("docs/api.md", proseBlock))
			ctx := context.Background()
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at,seat) VALUES('item-blocker','Blocker','in-queue',?,'build')`, syncAt.UnixMilli()); err != nil {
					return err
				}
				for id, sv := range tc.chain {
					if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at,seat) VALUES(?,?,'in-queue',?,'build')`, id, id, syncAt.UnixMilli()); err != nil {
						return err
					}
					if _, err := tx.Exec(`UPDATE items SET state=?, resolves_via=? WHERE item_id=?`, sv[0], sv[1], id); err != nil {
						return err
					}
				}
				_, err := item.SetState(ctx, tx, "item-read-api", "blocked", syncAt, item.WaitingOn{Waiter: "item:item-blocker", Reason: "needs blocker"})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				_, err := item.SetStateWithReceipt(ctx, tx, "item-blocker", "resolved-elsewhere", syncAt, item.MoveReceipt{
					Reason: "landed upstream", By: "tillr-drain/origin-reconcile", ResolvesVia: tc.resolves,
				})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			want := "blocked"
			if tc.released {
				want = "in-queue"
			}
			if got := column(t, s, `SELECT state FROM items WHERE item_id='item-read-api'`); got != want {
				t.Fatalf("item-read-api state = %q, want %q", got, want)
			}
		})
	}
}
