package item_test

import (
	"context"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func TestResolvedElsewhereDependencyWaitReleaseRequiresProof(t *testing.T) {
	for _, tc := range []struct {
		name          string
		beforeWait    string
		resolvesVia   string
		closeReason   string
		wantState     string
		wantWaitingOn bool
	}{
		{
			name:        "proven external resolution releases an existing waiter",
			resolvesVia: "commit:" + eocSHA,
			wantState:   "in-queue",
		},
		{
			name:          "proven external resolution prevents a later stale wait",
			beforeWait:    "resolved-elsewhere",
			resolvesVia:   "commit:" + eocSHA,
			wantState:     "in-queue",
			wantWaitingOn: false,
		},
		{
			name:          "unresolved blocker holds waiter",
			resolvesVia:   "",
			wantState:     "blocked",
			wantWaitingOn: true,
		},
		{
			name:        "resolved-elsewhere close prevents a later stale wait",
			beforeWait:  "closed",
			closeReason: "resolved-elsewhere",
			wantState:   "in-queue",
		},
		{
			name:          "unproved resolution holds waiter",
			beforeWait:    "resolved-elsewhere",
			resolvesVia:   "unknown:proof",
			wantState:     "blocked",
			wantWaitingOn: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := syncStore(t)
			defer s.Close()
			runSync(t, s, "", doc("docs/api.md", proseBlock))
			ctx := context.Background()
			const blockerID = "item-blocker"
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at,seat) VALUES(?,?,'in-queue',?,'build')`,
					blockerID, "Blocker", syncAt.UnixMilli()); err != nil {
					return err
				}
				if tc.beforeWait != "" {
					if _, err := tx.Exec(`UPDATE items SET state=?, resolves_via=?, close_reason=? WHERE item_id=?`, tc.beforeWait, tc.resolvesVia, tc.closeReason, blockerID); err != nil {
						return err
					}
				}
				if tc.beforeWait == "" {
					_, err := item.SetState(ctx, tx, "item-read-api", "blocked", syncAt, item.WaitingOn{
						Waiter: "item:" + blockerID,
						Reason: "needs the upstream item",
					})
					return err
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}

			if tc.beforeWait == "" && tc.resolvesVia != "" {
				if err := s.WriteTx(ctx, func(tx *store.Tx) error {
					_, err := item.SetStateWithReceipt(ctx, tx, blockerID, "resolved-elsewhere", syncAt, item.MoveReceipt{
						Reason: "landed externally", By: "tillr-drain/origin-reconcile", ResolvesVia: tc.resolvesVia,
					})
					return err
				}); err != nil {
					t.Fatal(err)
				}
			} else if tc.beforeWait != "" {
				if err := s.WriteTx(ctx, func(tx *store.Tx) error {
					_, err := item.SetState(ctx, tx, "item-read-api", "blocked", syncAt, item.WaitingOn{
						Waiter: "item:" + blockerID,
						Reason: "needs the upstream item",
					})
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}

			if got := column(t, s, `SELECT state FROM items WHERE item_id='item-read-api'`); got != tc.wantState {
				t.Fatalf("dependent state = %q, want %q", got, tc.wantState)
			}
			if err := s.ReadTx(ctx, func(r *store.Reader) error {
				waiting, _, err := item.ReadWaitingOn(r, "item-read-api")
				if err != nil {
					return err
				}
				if (waiting != nil) != tc.wantWaitingOn {
					t.Fatalf("waiting_on = %+v, want present=%v", waiting, tc.wantWaitingOn)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
