package item_test

import (
	"context"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

const eocSHA = "1234567890abcdef1234567890abcdef12345678"

// eocLink records one active inbound external ticket link on itemID.
func eocLink(t *testing.T, s *store.Store, itemID string) {
	t.Helper()
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO external_ticket_links(link_id,item_id,bridge_name,direction,external_id,reply_to_id,active,created_at,updated_at)
			VALUES(?,?,'eoc-bridge','inbound','EXT-42','',1,?,?)`, "link-"+itemID, itemID, syncAt.UnixMilli(), syncAt.UnixMilli())
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func eocResolve(t *testing.T, s *store.Store, itemID, resolvesVia string) {
	t.Helper()
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.SetStateWithReceipt(context.Background(), tx, itemID, "resolved-elsewhere", syncAt, item.MoveReceipt{
			Reason: "landed upstream", By: "tillr-drain/origin-reconcile", ResolvesVia: resolvesVia,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestResolvedElsewhereCommitWritesOneResolvedOutboxRow(t *testing.T) {
	s := syncStore(t)
	defer s.Close()
	runSync(t, s, "", doc("docs/api.md", proseBlock))
	eocLink(t, s, "item-read-api")
	eocResolve(t, s, "item-read-api", "commit:"+eocSHA)
	// D-ETB14: per-link key is tillr:<action>:<digest32>, no internal item ID in the key.
	key := "tillr:resolved:12a5ce78d71c2339ee8de2b2ff67694a"
	if n := count(t, s, `SELECT COUNT(*) FROM external_ticket_outbox WHERE idempotency_key=?`, key); n != 1 {
		t.Fatalf("resolved rows = %d, want 1", n)
	}
	if got := column(t, s, `SELECT json_extract(payload_json,'$.commit_sha') FROM external_ticket_outbox WHERE idempotency_key=?`, key); got != eocSHA {
		t.Fatalf("commit_sha = %q, want %q", got, eocSHA)
	}
	if got := column(t, s, `SELECT json_extract(payload_json,'$.status') FROM external_ticket_outbox WHERE idempotency_key=?`, key); got != "resolved" {
		t.Fatalf("status = %q, want resolved", got)
	}
	if got := column(t, s, `SELECT json_extract(payload_json,'$.comment') FROM external_ticket_outbox WHERE idempotency_key=?`, key); !strings.Contains(got, "(external origin commit)") {
		t.Fatalf("comment = %q", got)
	}
	// Repeating the transition writes no second row.
	eocResolve(t, s, "item-read-api", "commit:"+eocSHA)
	if n := count(t, s, `SELECT COUNT(*) FROM external_ticket_outbox`); n != 1 {
		t.Fatalf("outbox rows after repeat = %d, want 1", n)
	}
}

func TestResolvedElsewhereReleasesItemWaiter(t *testing.T) {
	for _, tc := range []struct {
		name, resolves string
		released       bool
	}{
		{"commit", "commit:" + eocSHA, true},
		{"doc", "doc:docs/api.md", true},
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
				_, err := item.SetState(ctx, tx, "item-read-api", "blocked", syncAt, item.WaitingOn{Waiter: "item:item-blocker", Reason: "needs blocker"})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			eocResolve(t, s, "item-blocker", tc.resolves)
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
