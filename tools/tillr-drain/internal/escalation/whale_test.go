package escalation

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func TestRouteEscalation(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   Input
		want Route
	}{
		{"whale active", Input{Whale: true}, Route{"whale", "whale", "whale"}},
		{"no whale falls through", Input{}, Route{"owner", "owner", "owner"}},
		{"owner-only skips an active whale", Input{OwnerOnly: true, Whale: true}, Route{"owner", "owner", "owner"}},
	} {
		if got := RouteEscalation(tc.in); got != tc.want {
			t.Errorf("%s: got %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

func openTestStore(t *testing.T) (context.Context, string, *store.Store) {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return ctx, path, s
}

func TestWhaleActiveReadsForegroundDelivery(t *testing.T) {
	ctx, path, s := openTestStore(t)
	if active, err := WhaleActive(ctx, path); err != nil || active {
		t.Fatalf("empty store: active=%v err=%v", active, err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`CREATE TABLE IF NOT EXISTS foreground_delivery(waiting_since INTEGER)`)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO foreground_delivery(waiting_since) VALUES (NULL)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if active, err := WhaleActive(ctx, path); err != nil || active {
		t.Fatalf("detached row: active=%v err=%v", active, err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE foreground_delivery SET waiting_since = 1`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if active, err := WhaleActive(ctx, path); err != nil || !active {
		t.Fatalf("waiting row: active=%v err=%v", active, err)
	}
}

func TestPromoteWhaleBoundPromotesOnlyAfterBound(t *testing.T) {
	ctx, path, s := openTestStore(t)
	start := time.UnixMilli(1_000_000)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec("INSERT INTO items(item_id,title,state,updated_at) VALUES('item-w','Work','in-queue',1)"); err != nil {
			return err
		}
		return item.RecordConflict(tx, item.Conflict{ConflictID: "c", ItemID: "item-w", RunID: "r", Text: "needs a whale", WaitingOn: "whale", Status: "whale", Mover: "whale"}, start)
	}); err != nil {
		t.Fatal(err)
	}
	if got, err := PromoteWhaleBound(ctx, path, start.Add(WhaleEscalationBound-time.Minute), 0); err != nil || len(got) != 0 {
		t.Fatalf("before bound: %v %v", got, err)
	}
	got, err := PromoteWhaleBound(ctx, path, start.Add(WhaleEscalationBound), 0)
	if err != nil || len(got) != 1 || got[0] != "item-w" {
		t.Fatalf("at bound: %v %v", got, err)
	}
	r, err := store.OpenRead(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	var conflicts map[string]item.Conflict
	if err := r.ReadTx(ctx, func(tx *store.Reader) (err error) {
		conflicts, err = item.ReadConflicts(tx)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if c := conflicts["item-w"]; c.Status != "owner" || c.WaitingOn != "owner" || c.Mover != "owner" {
		t.Fatalf("promoted conflict = %+v", c)
	}
	if got, err := PromoteWhaleBound(ctx, path, start.Add(2*WhaleEscalationBound), 0); err != nil || len(got) != 0 {
		t.Fatalf("second promotion: %v %v", got, err)
	}
}
